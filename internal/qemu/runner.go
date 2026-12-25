package qemu

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/iso9660"
	"omamox/internal/model"
	"omamox/internal/sshkeys"
)

const ioctlFICLONE = 0x40049409

var ovmfCacheMu sync.Mutex

// BootOptions configures optional fast-boot and installer overrides when building QEMU args or launching a VM.
type BootOptions struct {
	ISOPath      string
	KernelPath   string
	InitrdPath   string
	KernelArgs   string
	BootSnapshot string
	CacheDir     string
}

// VMPaths groups all filesystem and socket paths for a single VM instance.
type VMPaths struct {
	DataDir       string
	RunDir        string
	Disk          string
	SeedISO       string
	OVMFVars      string
	OVMFVarsQCOW2 string
	QMPSock       string
	VNCSock       string
	SerialSock    string
	QGASock       string
	PIDFile       string
	LogFile       string
}

// ResolveVMPaths computes deterministic disk and runtime socket paths for a VM.
func ResolveVMPaths(dataDir, runDir string) VMPaths {
	return VMPaths{
		DataDir:       dataDir,
		RunDir:        runDir,
		Disk:          filepath.Join(dataDir, "disk.qcow2"),
		SeedISO:       filepath.Join(dataDir, "seed.iso"),
		OVMFVars:      filepath.Join(dataDir, "OVMF_VARS.fd"),
		OVMFVarsQCOW2: filepath.Join(dataDir, "OVMF_VARS.qcow2"),
		QMPSock:       filepath.Join(runDir, "qmp.sock"),
		VNCSock:       filepath.Join(runDir, "vnc.sock"),
		SerialSock:    filepath.Join(runDir, "serial.sock"),
		QGASock:       filepath.Join(runDir, "qga.sock"),
		PIDFile:       filepath.Join(runDir, "qemu.pid"),
		LogFile:       filepath.Join(dataDir, "qemu.log"),
	}
}

var validTailscaleTagsRe = regexp.MustCompile(`^tag:[a-zA-Z0-9][a-zA-Z0-9._-]*(,tag:[a-zA-Z0-9][a-zA-Z0-9._-]*)*$`)

// ValidateTailscaleTags validates a comma-separated list of Tailscale ACL tags (e.g. "tag:omarchy,tag:dev").
// An empty string is valid and represents no tags.
func ValidateTailscaleTags(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !validTailscaleTagsRe.MatchString(trimmed) {
		return "", fmt.Errorf("invalid tailscale tags %q (expected comma-separated tag:<name>, e.g. tag:omarchy,tag:dev)", raw)
	}
	return trimmed, nil
}

// ProvisionOptions controls the NoCloud CIDATA seed image built for a VM.
type ProvisionOptions struct {
	Hostname          string
	Username          string
	Password          string
	SSHPublicKey      string
	SSHPublicKeys     []string
	Mode              string // "tiny" or "full"
	TinyMode          bool
	PasswordlessLogin bool
	Shares            []model.ShareMount
	Tailscale         bool
	TailscaleAuthKey  string
	TailscaleSSH      bool
	TailscaleTags     string
}

func effectiveTinyMode(opts ProvisionOptions) bool {
	if opts.Mode != "" {
		return strings.EqualFold(strings.TrimSpace(opts.Mode), model.ModeTiny)
	}
	return opts.TinyMode
}

func collectSSHKeys(opts ProvisionOptions) []string {
	all := make([]string, 0, len(opts.SSHPublicKeys)+1)
	all = append(all, opts.SSHPublicKeys...)
	all = append(all, opts.SSHPublicKey)
	return sshkeys.MergeAuthorizedKeys(all...)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// escapeQEMUOpt escapes commas in QEMU comma-delimited option values (`file=...`, `path=...`).
func escapeQEMUOpt(s string) string {
	return strings.ReplaceAll(s, ",", ",,")
}

// WriteSeedISO generates a pure-Go NoCloud CIDATA ISO containing both standard
// cloud-init files (meta-data, user-data) and an omamox-provision.sh fallback
// for golden Omarchy images without cloud-init installed.
func WriteSeedISO(destPath string, opts ProvisionOptions) error {
	if opts.Username == "" {
		opts.Username = "omarchy"
	}
	tags, err := ValidateTailscaleTags(opts.TailscaleTags)
	if err != nil {
		return err
	}
	opts.TailscaleTags = tags

	metaData := fmt.Sprintf("instance-id: omamox-%s\nlocal-hostname: %s\n", opts.Hostname, opts.Hostname)
	userData := buildCloudInitUserData(opts)
	script := buildProvisionScript(opts)

	return iso9660.WriteFile(destPath, "CIDATA", []iso9660.File{
		{Name: "meta-data", Data: []byte(metaData)},
		{Name: "user-data", Data: []byte(userData)},
		{Name: "omamox-provision.sh", Data: []byte(script)},
	})
}

func buildCloudInitUserData(opts ProvisionOptions) string {
	var b strings.Builder
	b.WriteString("#cloud-config\n")
	b.WriteString(fmt.Sprintf("hostname: %q\n", opts.Hostname))
	b.WriteString("manage_etc_hosts: true\n")
	b.WriteString("ssh_pwauth: true\n")
	b.WriteString("users:\n")
	b.WriteString(fmt.Sprintf("  - name: %q\n", opts.Username))
	b.WriteString("    groups: [wheel, video, input, audio]\n")
	b.WriteString("    shell: /bin/bash\n")
	b.WriteString("    sudo: ALL=(ALL) NOPASSWD:ALL\n")
	b.WriteString("    lock_passwd: false\n")
	if keys := collectSSHKeys(opts); len(keys) > 0 {
		b.WriteString("    ssh_authorized_keys:\n")
		for _, key := range keys {
			b.WriteString(fmt.Sprintf("      - %q\n", key))
		}
	}
	if opts.Password != "" {
		b.WriteString("chpasswd:\n")
		b.WriteString("  expire: false\n")
		b.WriteString("  users:\n")
		b.WriteString(fmt.Sprintf("    - name: %q\n", opts.Username))
		b.WriteString(fmt.Sprintf("      password: %q\n", opts.Password))
		b.WriteString("      type: text\n")
	}
	b.WriteString("runcmd:\n")
	b.WriteString("  - [bash, -c, \"mkdir -p /mnt/cidata && mount -o ro LABEL=CIDATA /mnt/cidata 2>/dev/null || true; if [ -f /mnt/cidata/omamox-provision.sh ]; then bash /mnt/cidata/omamox-provision.sh; fi; umount /mnt/cidata 2>/dev/null || true\"]\n")
	return b.String()
}

// BuildProvisionScript renders the Omamox provisioning bash script for opts.
// Used both inside CIDATA seed ISOs and piped directly into qemu-guest-agent
// guest-exec with OMAMOX_FORCE_PROVISION=1 when claiming a warm standby VM.
func BuildProvisionScript(opts ProvisionOptions) string {
	if opts.Username == "" {
		opts.Username = "omarchy"
	}
	if tags, err := ValidateTailscaleTags(opts.TailscaleTags); err == nil {
		opts.TailscaleTags = tags
	} else {
		opts.TailscaleTags = ""
	}
	return buildProvisionScript(opts)
}

func buildProvisionScript(opts ProvisionOptions) string {
	tiny := effectiveTinyMode(opts)
	keys := collectSSHKeys(opts)

	var b strings.Builder
	b.WriteString("#!/bin/bash\n")
	b.WriteString("set -euo pipefail\n\n")
	b.WriteString("# Omamox first-boot provisioning for Omarchy Tiny / Full Omarchy\n")
	tsEnable := opts.Tailscale && strings.TrimSpace(opts.TailscaleAuthKey) != ""
	tsKey := ""
	tsTags := ""
	tsSSH := false
	if tsEnable {
		tsKey = strings.TrimSpace(opts.TailscaleAuthKey)
		tsSSH = opts.TailscaleSSH
		if validated, err := ValidateTailscaleTags(opts.TailscaleTags); err == nil {
			tsTags = validated
		}
	}

	b.WriteString(fmt.Sprintf("VM_HOST=%s\n", shellSingleQuote(opts.Hostname)))
	b.WriteString(fmt.Sprintf("VM_USER=%s\n", shellSingleQuote(opts.Username)))
	b.WriteString(fmt.Sprintf("VM_PASS=%s\n", shellSingleQuote(opts.Password)))
	b.WriteString(fmt.Sprintf("VM_TINY=%t\n", tiny))
	b.WriteString(fmt.Sprintf("VM_AUTOLOGIN=%t\n", opts.PasswordlessLogin))
	b.WriteString(fmt.Sprintf("VM_TS_ENABLE=%t\n", tsEnable))
	b.WriteString(fmt.Sprintf("VM_TS_AUTHKEY=%s\n", shellSingleQuote(tsKey)))
	b.WriteString(fmt.Sprintf("VM_TS_SSH=%t\n", tsSSH))
	b.WriteString(fmt.Sprintf("VM_TS_TAGS=%s\n\n", shellSingleQuote(tsTags)))

	b.WriteString(`# Skip re-provisioning on subsequent reboots unless forced (warm pool claim) or the seed ISO was updated
SEED_HASH=""
if [ -f "$0" ]; then
  SEED_HASH=$(sha256sum "$0" 2>/dev/null | awk '{print $1}' || true)
fi
FORCE_PROVISION="${OMAMOX_FORCE_PROVISION:-0}"
FIRST_BOOT=false
if [ "$FORCE_PROVISION" = "1" ] || [ ! -f /var/lib/omamox-provisioned ]; then
  FIRST_BOOT=true
elif [ -n "$SEED_HASH" ] && [ -f /var/lib/omamox-seed.sha256 ] && [ "$(cat /var/lib/omamox-seed.sha256 2>/dev/null || true)" = "$SEED_HASH" ]; then
  exit 0
fi

# 1. Hostname
hostnamectl set-hostname "$VM_HOST" 2>/dev/null || echo "$VM_HOST" > /etc/hostname
if [ -f /etc/hosts ] && grep -q '^127\.0\.1\.1' /etc/hosts; then
  sed -i -E "s/^127\.0\.1\.1.*/127.0.1.1\t$VM_HOST/" /etc/hosts 2>/dev/null || true
fi

# 2. Ensure user exists with sudo + desktop groups (initial password applied only on first boot)
if ! id "$VM_USER" >/dev/null 2>&1; then
  useradd -m -G wheel,video,input,audio -s /bin/bash "$VM_USER"
fi
if [ "$FIRST_BOOT" = "true" ] && [ -n "$VM_PASS" ]; then
  printf '%s:%s\n' "$VM_USER" "$VM_PASS" | chpasswd
  passwd -u "$VM_USER" 2>/dev/null || true
fi
mkdir -p /etc/sudoers.d
echo "$VM_USER ALL=(ALL) NOPASSWD: ALL" > "/etc/sudoers.d/90-omamox-$VM_USER"
chmod 0440 "/etc/sudoers.d/90-omamox-$VM_USER"

# 3. SSH keys & sshd
USER_HOME=$(getent passwd "$VM_USER" | cut -d: -f6)
`)
	if len(keys) > 0 {
		b.WriteString(`if [ -n "$USER_HOME" ]; then
  mkdir -p "$USER_HOME/.ssh"
`)
		for _, key := range keys {
			qk := shellSingleQuote(key)
			b.WriteString(fmt.Sprintf("  grep -qxF %s \"$USER_HOME/.ssh/authorized_keys\" 2>/dev/null || printf '%%s\\n' %s >> \"$USER_HOME/.ssh/authorized_keys\"\n", qk, qk))
		}
		b.WriteString(`  chown -R "$VM_USER:$VM_USER" "$USER_HOME/.ssh"
  chmod 700 "$USER_HOME/.ssh"
  chmod 600 "$USER_HOME/.ssh/authorized_keys"
fi
`)
	}
	b.WriteString(`systemctl is-active -q sshd.service 2>/dev/null || systemctl enable --now sshd.service 2>/dev/null || true
systemctl is-active -q qemu-guest-agent.service 2>/dev/null || systemctl enable --now qemu-guest-agent.service 2>/dev/null || true

# Include Omarchy bin directories in PATH when invoked from systemd
export PATH="$PATH:/usr/local/bin"
if [ -n "$USER_HOME" ] && [ -d "$USER_HOME/.local/share/omarchy/bin" ]; then
  export PATH="$USER_HOME/.local/share/omarchy/bin:$PATH"
fi

# 4. Configure Omarchy mode (tiny vs full)
if [ "$VM_TINY" = "true" ] && [ -n "$USER_HOME" ]; then
  mkdir -p "$USER_HOME/.local/state/omarchy"
  : > "$USER_HOME/.local/state/omarchy/tiny"
  chown -R "$VM_USER:$VM_USER" "$USER_HOME/.local"
elif [ -n "$USER_HOME" ]; then
  rm -f "$USER_HOME/.local/state/omarchy/tiny"
fi

# 5. Passwordless login (default ON for Omamox instances)
SERIAL_DROPIN=/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf
if [ "$VM_AUTOLOGIN" = "true" ]; then
  if command -v omarchy-system-login >/dev/null 2>&1; then
    omarchy-system-login "$VM_USER" --autologin || true
  elif [ -d /etc/greetd ]; then
    cat > /etc/greetd/config.toml <<EOF
[terminal]
vt = 1

[initial_session]
command = "uwsm start hyprland-uwsm.desktop"
user = "$VM_USER"

[default_session]
command = "agreety --cmd 'uwsm start hyprland-uwsm.desktop'"
user = "greeter"
EOF
  fi
  # Also allow passwordless serial console login for omamox console / Web Terminal
  mkdir -p /etc/systemd/system/serial-getty@ttyS0.service.d
  NEW_DROPIN="[Service]
ExecStart=
ExecStart=-/sbin/agetty -o '-p -f -- \\u' --keep-baud 115200,57600,38400,9600 --autologin $VM_USER - \$TERM"
  if [ ! -f "$SERIAL_DROPIN" ] || [ "$(cat "$SERIAL_DROPIN" 2>/dev/null || true)" != "$NEW_DROPIN" ]; then
    printf '%s\n' "$NEW_DROPIN" > "$SERIAL_DROPIN"
    systemctl daemon-reload 2>/dev/null || true
  fi
else
  if command -v omarchy-system-login >/dev/null 2>&1; then
    omarchy-system-login "$VM_USER" || true
  fi
  if [ -f "$SERIAL_DROPIN" ]; then
    rm -f "$SERIAL_DROPIN"
    systemctl daemon-reload 2>/dev/null || true
  fi
fi
`)

	if len(opts.Shares) > 0 {
		b.WriteString("\n# 6. Mount 9p shared host folders\n")
		for _, sh := range opts.Shares {
			mountPoint := "/mnt/" + sh.Tag
			qMount := shellSingleQuote(mountPoint)
			matchPrefix := sh.Tag + " " + mountPoint + " 9p"
			fstabEntry := matchPrefix + " trans=virtio,version=9p2000.L,nofail 0 0"
			b.WriteString(fmt.Sprintf("mkdir -p %s\n", qMount))
			b.WriteString(fmt.Sprintf("grep -qF %s /etc/fstab || printf '%%s\\n' %s >> /etc/fstab\n", shellSingleQuote(matchPrefix), shellSingleQuote(fstabEntry)))
			b.WriteString(fmt.Sprintf("mount %s 2>/dev/null || true\n", qMount))
		}
	}

	b.WriteString(`
# 7. Tailscale automatic Tailnet enrollment (first boot or forced warm claim)
omamox_tailscale_join() {
  if ! command -v tailscale >/dev/null 2>&1; then
    pacman -S --needed --noconfirm tailscale || true
  fi
  if command -v tailscale >/dev/null 2>&1; then
    systemctl is-active -q tailscaled.service 2>/dev/null || systemctl enable --now tailscaled.service 2>/dev/null || true
    for _ in 1 2 3 4 5; do
      [ -S /run/tailscale/tailscaled.sock ] && break
      sleep 0.5
    done
    TS_ARGS=(--auth-key="$VM_TS_AUTHKEY" --hostname="$VM_HOST" --operator="$VM_USER" --accept-routes)
    if [ "$VM_TS_SSH" = "true" ]; then
      TS_ARGS+=(--ssh)
    fi
    if [ -n "$VM_TS_TAGS" ]; then
      TS_ARGS+=(--advertise-tags="$VM_TS_TAGS")
    fi
    if tailscale up "${TS_ARGS[@]}"; then
      mkdir -p /var/lib
      touch /var/lib/omamox-tailscale-joined
    fi
  fi
}

if [ "$VM_TS_ENABLE" = "true" ] && [ -n "$VM_TS_AUTHKEY" ] && [ ! -f /var/lib/omamox-tailscale-joined ]; then
  if [ "$FORCE_PROVISION" = "1" ]; then
    omamox_tailscale_join >/var/log/omamox-tailscale.log 2>&1 </dev/null &
  else
    omamox_tailscale_join
  fi
fi

# Record provisioning marker & seed hash, and restart greetd on first boot / warm claim
`)
	b.WriteString("mkdir -p /var/lib\n")
	b.WriteString("if [ -n \"$SEED_HASH\" ]; then printf '%s\\n' \"$SEED_HASH\" > /var/lib/omamox-seed.sha256; fi\n")
	b.WriteString("if [ \"$FIRST_BOOT\" = \"true\" ]; then\n")
	b.WriteString("  touch /var/lib/omamox-provisioned\n")
	b.WriteString("  if [ \"$VM_AUTOLOGIN\" = \"true\" ] || [ \"$FORCE_PROVISION\" = \"1\" ]; then\n")
	b.WriteString("    systemctl restart --no-block greetd.service 2>/dev/null || systemctl restart greetd.service 2>/dev/null || true\n")
	b.WriteString("  fi\n")
	b.WriteString("fi\n")
	return b.String()
}

// BuildArgs constructs the QEMU command line tailored for fast-booting Omarchy instances.
func BuildArgs(vm *model.VM, paths VMPaths, isoPath string, caps Capabilities) []string {
	return BuildArgsWithBoot(vm, paths, BootOptions{
		ISOPath:      isoPath,
		BootSnapshot: vm.BootSnapshot,
	}, caps)
}

// BuildArgsWithBoot constructs the QEMU command line with optional direct-kernel fast boot
// and warm-snapshot resume flags.
func BuildArgsWithBoot(vm *model.VM, paths VMPaths, boot BootOptions, caps Capabilities) []string {
	args := []string{
		"-name", "omamox-" + vm.EffectiveRuntimeName(),
		"-no-user-config",
		"-machine", "q35",
		"-smp", fmt.Sprintf("%d", max(vm.VCPUs, 1)),
		"-m", fmt.Sprintf("%dM", max(vm.MemoryMB, 512)),
		"-rtc", "base=utc,clock=host",
		"-device", "virtio-rng-pci",
		"-device", "virtio-balloon-pci",
	}

	if caps.KVM {
		args = append(args, "-enable-kvm", "-cpu", "host")
	} else {
		args = append(args, "-accel", "tcg", "-cpu", "max")
	}

	// UEFI firmware (OVMF) if requested and available.
	// Prefer qcow2 OVMF_VARS so QEMU live snapshots (savevm) succeed on UEFI VMs.
	if vm.UEFI && caps.OVMFCodePath != "" {
		varsFormat, varsPath := "", ""
		switch {
		case paths.OVMFVarsQCOW2 != "" && fileExists(paths.OVMFVarsQCOW2):
			varsFormat, varsPath = "qcow2", paths.OVMFVarsQCOW2
		case fileExists(paths.OVMFVars):
			varsFormat, varsPath = "raw", paths.OVMFVars
		}
		if varsPath != "" {
			args = append(args,
				"-drive", fmt.Sprintf("if=pflash,format=raw,readonly=on,file=%s", escapeQEMUOpt(caps.OVMFCodePath)),
				"-drive", fmt.Sprintf("if=pflash,format=%s,file=%s", varsFormat, escapeQEMUOpt(varsPath)),
			)
		}
	}

	// Primary virtio disk (qcow2 with writeback cache for fast boot & first-boot I/O)
	args = append(args,
		"-drive", fmt.Sprintf("if=virtio,file=%s,format=qcow2,cache=writeback,discard=unmap,detect-zeroes=unmap", escapeQEMUOpt(paths.Disk)),
	)

	// Optional installer ISO vs fast disk boot
	if boot.ISOPath != "" {
		args = append(args, "-cdrom", boot.ISOPath)
		if vm.Image == "" {
			// Boot installer first when starting from a blank disk
			args = append(args, "-boot", "order=dc,menu=on")
		} else {
			args = append(args, "-boot", "menu=off,strict=on")
		}
	} else {
		args = append(args, "-boot", "menu=off,strict=on")
	}

	// Optional direct-kernel fast boot (bypasses UEFI/bootloader delay)
	if boot.KernelPath != "" {
		args = append(args, "-kernel", boot.KernelPath)
		if boot.InitrdPath != "" {
			args = append(args, "-initrd", boot.InitrdPath)
		}
		kargs := buildKernelArgs(boot.KernelArgs, vm.Mode == model.ModeTiny || (vm.Mode == "" && vm.TinyMode))
		if kargs != "" {
			args = append(args, "-append", kargs)
		}
	}

	// Optional warm-snapshot resume (-loadvm <snap>) for sub-second desktop startup
	snap := strings.TrimSpace(boot.BootSnapshot)
	if snap == "" {
		snap = strings.TrimSpace(vm.BootSnapshot)
	}
	if snap != "" {
		args = append(args, "-loadvm", snap)
	}

	// NoCloud seed ISO (read-only raw virtio block device; LABEL=CIDATA & cloud-init NoCloud detect it cleanly)
	if fileExists(paths.SeedISO) {
		args = append(args,
			"-drive", fmt.Sprintf("if=virtio,format=raw,readonly=on,file=%s", escapeQEMUOpt(paths.SeedISO)),
		)
	}

	// Wayland/Hyprland friendly display + headless VNC on Unix socket (served to Web UI)
	args = append(args,
		"-device", "virtio-vga",
		"-display", "none",
		"-vnc", fmt.Sprintf("unix:%s", paths.VNCSock),
		// Absolute USB pointer prevents cursor drift in browser VNC
		"-device", "qemu-xhci",
		"-device", "usb-tablet",
		"-device", "usb-kbd",
	)

	// Networking
	if vm.NetworkMode == "bridge" && vm.BridgeName != "" {
		args = append(args,
			"-netdev", fmt.Sprintf("bridge,id=net0,br=%s", vm.BridgeName),
			"-device", "virtio-net-pci,netdev=net0",
		)
	} else {
		netdev := "user,id=net0"
		if vm.SSHPort > 0 {
			netdev += fmt.Sprintf(",hostfwd=tcp:127.0.0.1:%d-:22", vm.SSHPort)
		}
		for _, pf := range vm.PortForwards {
			proto := pf.Protocol
			if proto == "" {
				proto = "tcp"
			}
			hostIP := pf.HostIP
			if hostIP == "" {
				hostIP = "127.0.0.1"
			}
			if pf.HostPort > 0 && pf.GuestPort > 0 {
				netdev += fmt.Sprintf(",hostfwd=%s:%s:%d-:%d", proto, hostIP, pf.HostPort, pf.GuestPort)
			}
		}
		args = append(args,
			"-netdev", netdev,
			"-device", "virtio-net-pci,netdev=net0",
		)
	}

	// Optional 9p shared host folders
	for _, sh := range vm.Shares {
		if sh.Tag == "" || sh.HostPath == "" {
			continue
		}
		opt := fmt.Sprintf("local,path=%s,mount_tag=%s,security_model=mapped-xattr", escapeQEMUOpt(sh.HostPath), escapeQEMUOpt(sh.Tag))
		if sh.ReadOnly {
			opt += ",readonly=on"
		}
		args = append(args, "-virtfs", opt)
	}

	// Control, serial console, and guest agent sockets
	args = append(args,
		"-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", paths.QMPSock),
		"-chardev", fmt.Sprintf("socket,id=serial0,path=%s,server=on,wait=off", paths.SerialSock),
		"-serial", "chardev:serial0",
		"-device", "virtio-serial-pci",
		"-chardev", fmt.Sprintf("socket,id=qga0,path=%s,server=on,wait=off", paths.QGASock),
		"-device", "virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		"-pidfile", paths.PIDFile,
	)

	return args
}

func buildKernelArgs(base string, tiny bool) string {
	fields := strings.Fields(base)
	has := func(tok string) bool {
		for _, f := range fields {
			if f == tok {
				return true
			}
		}
		return false
	}
	if tiny && !has("omarchy.tiny") {
		fields = append(fields, "omarchy.tiny")
	}
	if !has("quiet") {
		fields = append(fields, "quiet")
	}
	return strings.Join(fields, " ")
}

// EnsureOVMFVars provisions per-VM OVMF_VARS.qcow2 (converting and caching the template once in
// cacheDir, then cloning via FICLONE reflink CopyFile) so UEFI VMs boot fast and support live savevm.
func EnsureOVMFVars(paths VMPaths, caps Capabilities, cacheDir string) error {
	if caps.OVMFVarsPath == "" || fileExists(paths.OVMFVarsQCOW2) || fileExists(paths.OVMFVars) {
		return nil
	}

	if caps.QEMUImgBinary != "" && paths.OVMFVarsQCOW2 != "" {
		if cacheDir != "" {
			cached := filepath.Join(cacheDir, "OVMF_VARS.qcow2")
			ovmfCacheMu.Lock()
			if !fileExists(cached) {
				if err := os.MkdirAll(cacheDir, 0o755); err == nil {
					tmp := filepath.Join(cacheDir, fmt.Sprintf(".OVMF_VARS.%d.qcow2.tmp", time.Now().UnixNano()))
					if err := ConvertRawToQCOW2(caps.OVMFVarsPath, tmp); err == nil {
						if err := os.Rename(tmp, cached); err != nil {
							_ = os.Remove(tmp)
						}
					} else {
						_ = os.Remove(tmp)
					}
				}
			}
			haveCached := fileExists(cached)
			ovmfCacheMu.Unlock()

			if haveCached {
				if err := CopyFile(cached, paths.OVMFVarsQCOW2); err == nil {
					return nil
				}
			}
		}
		if err := ConvertRawToQCOW2(caps.OVMFVarsPath, paths.OVMFVarsQCOW2); err == nil {
			return nil
		}
	}

	if err := CopyFile(caps.OVMFVarsPath, paths.OVMFVars); err != nil {
		return fmt.Errorf("copy OVMF_VARS: %w", err)
	}
	return nil
}

// Launch starts a QEMU process detached from the daemon process group so VMs survive daemon restarts.
func Launch(vm *model.VM, paths VMPaths, isoPath string, caps Capabilities) (int, error) {
	return LaunchWithBoot(vm, paths, BootOptions{
		ISOPath:      isoPath,
		BootSnapshot: vm.BootSnapshot,
	}, caps)
}

// LaunchWithBoot starts a detached QEMU process with optional fast-boot and OVMF cache settings.
func LaunchWithBoot(vm *model.VM, paths VMPaths, boot BootOptions, caps Capabilities) (int, error) {
	if caps.QEMUBinary == "" {
		return 0, fmt.Errorf("qemu-system-x86_64 not found (install with: sudo pacman -S qemu-full edk2-ovmf)")
	}
	if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		return 0, err
	}

	if vm.UEFI {
		if err := EnsureOVMFVars(paths, caps, boot.CacheDir); err != nil {
			return 0, err
		}
	}

	// Clean stale runtime sockets
	for _, s := range []string{paths.QMPSock, paths.VNCSock, paths.SerialSock, paths.QGASock, paths.PIDFile} {
		_ = os.Remove(s)
	}

	logFile, err := os.OpenFile(paths.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer logFile.Close()

	args := BuildArgsWithBoot(vm, paths, boot, caps)
	fmt.Fprintf(logFile, "\n=== omamox launch %s ===\n%s %s\n", time.Now().Format(time.RFC3339), caps.QEMUBinary, strings.Join(args, " "))

	cmd := exec.Command(caps.QEMUBinary, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true, // Detach so VM survives omamox daemon restarts
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start qemu: %w", err)
	}

	// Reap zombie asynchronously if daemon stays alive
	go func() { _ = cmd.Wait() }()

	// Fast progressive QMP readiness backoff (10ms -> 20ms -> 30ms -> 50ms cap)
	deadline := time.Now().Add(4 * time.Second)
	backoff := 10 * time.Millisecond
	for time.Now().Before(deadline) {
		if !ProcessAlive(cmd.Process.Pid) {
			tail := TailFile(paths.LogFile, 12)
			return 0, fmt.Errorf("qemu exited immediately:\n%s", tail)
		}
		if c, err := DialQMP(paths.QMPSock, 200*time.Millisecond); err == nil {
			c.Close()
			return cmd.Process.Pid, nil
		}
		time.Sleep(backoff)
		backoff = min(backoff+10*time.Millisecond, 50*time.Millisecond)
	}

	return cmd.Process.Pid, nil
}

// ProcessAlive checks whether a PID is currently running.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// VMProcessAlive checks whether pid is running AND actually belongs to the QEMU
// process for vmName (defending against PID reuse after daemon restart or crash).
func VMProcessAlive(pid int, vmName string) bool {
	if !ProcessAlive(pid) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	args := strings.Split(string(cmdline), "\x00")
	hasQEMU := false
	hasName := false
	wantName := "omamox-" + vmName
	for _, a := range args {
		if strings.Contains(a, "qemu-system") {
			hasQEMU = true
		}
		if a == wantName {
			hasName = true
		}
	}
	return hasQEMU && hasName
}

// ReadPIDFile reads an integer PID from QEMU's pidfile, returning 0 on error.
func ReadPIDFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// CopyFile copies src to dst atomically, attempting an O(1) Btrfs/XFS FICLONE
// reflink first before transparently falling back to io.Copy.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), ioctlFICLONE, in.Fd())
	if errno != 0 {
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

const maxTailReadBytes = 256 * 1024

// TailFile returns up to the last n lines of a text file, seeking from EOF
// (bounded to the last 256 KiB) so arbitrarily large logs cannot exhaust memory.
func TailFile(path string, n int) string {
	if n <= 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	size := st.Size()
	offset := int64(0)
	if size > maxTailReadBytes {
		offset = size - maxTailReadBytes
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTailReadBytes))
	if err != nil {
		return ""
	}
	text := string(b)
	if offset > 0 {
		// Drop the potentially truncated first partial line
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// GoldenImagePrepScript returns a copy-paste snippet to run once inside a freshly
// installed Omarchy VM before sealing it as a golden Omamox Tiny template.
func GoldenImagePrepScript() string {
	return `#!/bin/bash
# Run once inside an Omarchy VM before sealing it with: omamox image seal <vm> base
set -euo pipefail

sudo pacman -S --needed --noconfirm qemu-guest-agent openssh tailscale

cat <<'EOF' | sudo tee /usr/local/bin/omamox-firstboot >/dev/null
#!/bin/bash
set -euo pipefail
mkdir -p /mnt/cidata
if mount -o ro LABEL=CIDATA /mnt/cidata 2>/dev/null; then
  trap 'umount /mnt/cidata 2>/dev/null || true' EXIT
  if [ -f /mnt/cidata/omamox-provision.sh ]; then
    bash /mnt/cidata/omamox-provision.sh
  fi
fi
EOF
sudo chmod +x /usr/local/bin/omamox-firstboot

cat <<'EOF' | sudo tee /etc/systemd/system/omamox-firstboot.service >/dev/null
[Unit]
Description=Omamox NoCloud Provisioning
After=local-fs.target
Before=greetd.service sshd.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/omamox-firstboot

[Install]
WantedBy=multi-user.target
EOF

sudo systemctl daemon-reload
sudo systemctl enable omamox-firstboot.service qemu-guest-agent.service sshd.service

# Fast-boot optimizations (2-3x faster cold boots & standby pool refills)
sudo systemctl mask NetworkManager-wait-online.service systemd-networkd-wait-online.service 2>/dev/null || true

if [ -f /boot/limine.conf ]; then
  sudo sed -i -E 's/^[[:space:]]*timeout:.*/timeout: 0/' /boot/limine.conf || true
fi
if [ -f /boot/loader/loader.conf ]; then
  if grep -qE '^[[:space:]]*timeout[[:space:]]' /boot/loader/loader.conf; then
    sudo sed -i -E 's/^[[:space:]]*timeout[[:space:]]+.*/timeout 0/' /boot/loader/loader.conf || true
  else
    echo 'timeout 0' | sudo tee -a /boot/loader/loader.conf >/dev/null
  fi
fi

if command -v lz4 >/dev/null 2>&1 && command -v mkinitcpio >/dev/null 2>&1; then
  sudo mkdir -p /etc/mkinitcpio.conf.d
  echo 'COMPRESSION="lz4"' | sudo tee /etc/mkinitcpio.conf.d/99-omamox-fastboot.conf >/dev/null
  sudo mkinitcpio -P || true
fi

# Reset instance identity so every clone & warm standby generates unique SSH host keys and machine-id
sudo rm -f /var/lib/omamox-provisioned /var/lib/omamox-seed.sha256 /var/lib/omamox-tailscale-joined /etc/ssh/ssh_host_*
sudo truncate -s 0 /etc/machine-id
echo "Ready! Power off this VM, then run: omamox image seal <vm-name> base"
`
}
