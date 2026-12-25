package qemu

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"omamox/internal/model"
)

func startMockQMPServer(t *testing.T) (string, func() []string, func()) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}

	var mu sync.Mutex
	var cmds []string
	state := "running"

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}` + "\n"))
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var req struct {
						Execute   string            `json:"execute"`
						Arguments map[string]string `json:"arguments"`
					}
					if err := json.Unmarshal(line, &req); err != nil {
						return
					}
					mu.Lock()
					cmds = append(cmds, req.Execute)
					curState := state
					switch req.Execute {
					case "stop":
						state = "paused"
					case "cont":
						state = "running"
					}
					mu.Unlock()

					switch req.Execute {
					case "qmp_capabilities":
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					case "query-status":
						// Send an async event first to ensure QMPClient skips events cleanly
						_, _ = c.Write([]byte(`{"event":"RTC_CHANGE","data":{"offset":0}}` + "\n"))
						resp := `{"return":{"running":true,"status":"` + curState + `"}}` + "\n"
						_, _ = c.Write([]byte(resp))
					case "human-monitor-command":
						hmp := req.Arguments["command-line"]
						if strings.Contains(hmp, "missing") {
							_, _ = c.Write([]byte(`{"return":"Could not find snapshot 'missing'\n"}` + "\n"))
						} else if strings.Contains(hmp, "rawpflash") {
							_, _ = c.Write([]byte(`{"return":"Device 'pflash1' is writable but does not support snapshots\n"}` + "\n"))
						} else {
							_, _ = c.Write([]byte(`{"return":""}` + "\n"))
						}
					default:
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				}
			}(conn)
		}
	}()

	getCmds := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), cmds...)
	}
	return sock, getCmds, func() { _ = ln.Close() }
}

func TestQMPClientLifecycleAndSnapshots(t *testing.T) {
	sock, getCmds, cleanup := startMockQMPServer(t)
	defer cleanup()

	c, err := DialQMP(sock, 2*time.Second)
	if err != nil {
		t.Fatalf("DialQMP: %v", err)
	}
	defer c.Close()

	st, err := c.Status()
	if err != nil || st != "running" {
		t.Fatalf("Status: %q %v", st, err)
	}
	if err := c.Pause(); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if st, err := c.Status(); err != nil || st != "paused" {
		t.Fatalf("expected paused after Pause, got %q %v", st, err)
	}
	if err := c.Resume(); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := c.SaveVM("snap1"); err != nil {
		t.Fatalf("SaveVM: %v", err)
	}
	if err := c.SaveVM("rawpflash"); err == nil || !strings.Contains(err.Error(), "pflash1") {
		t.Fatalf("expected SaveVM to treat non-empty HMP warning as error, got %v", err)
	}
	if err := c.LoadVM("snap1"); err != nil {
		t.Fatalf("LoadVM: %v", err)
	}
	if err := c.LoadVM("missing"); err == nil {
		t.Fatalf("expected error loading missing snapshot")
	}
	if err := c.DelVM("snap1"); err != nil {
		t.Fatalf("DelVM: %v", err)
	}
	if err := c.SystemReset(); err != nil {
		t.Fatalf("SystemReset: %v", err)
	}
	if err := c.SystemPowerdown(); err != nil {
		t.Fatalf("SystemPowerdown: %v", err)
	}
	if err := c.Quit(); err != nil {
		t.Fatalf("Quit: %v", err)
	}

	cmds := getCmds()
	if len(cmds) < 9 {
		t.Fatalf("expected recorded QMP commands, got %v", cmds)
	}
}

func TestQueryGuestIPs(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rd := bufio.NewReader(conn)

		// Read guest-sync-delimited (may start with 0xff)
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimLeft(string(line), "\xff")
		var syncReq struct {
			Execute   string `json:"execute"`
			Arguments struct {
				ID int64 `json:"id"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(trimmed), &syncReq); err != nil || syncReq.Execute != "guest-sync-delimited" {
			return
		}
		// Simulate stale pre-sync garbage followed by 0xff + matching sync reply
		_, _ = conn.Write([]byte("{\"return\":\"stale-garbage\"}\n"))
		syncReply, _ := json.Marshal(map[string]int64{"return": syncReq.Arguments.ID})
		_, _ = conn.Write(append([]byte{0xff}, append(syncReply, '\n')...))

		// Now read guest-network-get-interfaces
		if _, err := rd.ReadBytes('\n'); err != nil {
			return
		}
		_, _ = conn.Write([]byte(`{"return":[{"name":"lo","ip-addresses":[{"ip-address":"127.0.0.1","ip-address-type":"ipv4"}]},{"name":"tailscale0","ip-addresses":[{"ip-address":"100.89.10.2","ip-address-type":"ipv4"}]},{"name":"enp0s3","ip-addresses":[{"ip-address":"10.0.2.15","ip-address-type":"ipv4"},{"ip-address":"169.254.10.1","ip-address-type":"ipv4"},{"ip-address":"0.0.0.0","ip-address-type":"ipv4"},{"ip-address":"224.0.0.1","ip-address-type":"ipv4"},{"ip-address":"10.0.2.15\nProxyCommand id","ip-address-type":"ipv4"},{"ip-address":"fe80::1","ip-address-type":"ipv6"}]}]}` + "\n"))
	}()

	ips := QueryGuestIPs(sock, time.Second)
	if len(ips) != 2 || ips[0] != "10.0.2.15" || ips[1] != "100.89.10.2" {
		t.Fatalf("unexpected guest IPs (expected LAN IP first, Tailscale IP second, invalid filtered): %v", ips)
	}
	if got := FindTailscaleIP(ips); got != "100.89.10.2" {
		t.Fatalf("FindTailscaleIP got %q, want 100.89.10.2", got)
	}
}

func TestGuestShutdownAndSetTime(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga-ctrl.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu             sync.Mutex
		shutdownModes  []string
		setTimeVal     int64
		failNextShutdn bool
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-shutdown":
						var a struct {
							Mode string `json:"mode"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						shutdownModes = append(shutdownModes, a.Mode)
						shouldFail := failNextShutdn
						failNextShutdn = false
						mu.Unlock()
						if shouldFail {
							_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"shutdown disabled"}}` + "\n"))
						} else {
							// Simulate QGA success-response:false (close without JSON reply)
							return
						}
					case "guest-set-time":
						var a struct {
							Time int64 `json:"time"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						setTimeVal = a.Time
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				}
			}(conn)
		}
	}()

	if err := GuestShutdown(sock, "powerdown", time.Second); err != nil {
		t.Fatalf("GuestShutdown powerdown: %v", err)
	}
	if err := GuestShutdown(sock, "reboot", time.Second); err != nil {
		t.Fatalf("GuestShutdown reboot: %v", err)
	}
	if err := GuestShutdown(sock, "invalid-mode", time.Second); err == nil {
		t.Fatalf("expected error for invalid shutdown mode")
	}

	mu.Lock()
	failNextShutdn = true
	mu.Unlock()
	if err := GuestShutdown(sock, "powerdown", time.Second); err == nil || !strings.Contains(err.Error(), "shutdown disabled") {
		t.Fatalf("expected error from QGA error reply, got %v", err)
	}

	if err := GuestSetTime(sock, time.Second); err != nil {
		t.Fatalf("GuestSetTime: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(shutdownModes) != 3 || shutdownModes[0] != "powerdown" || shutdownModes[1] != "reboot" {
		t.Fatalf("unexpected shutdown modes: %v", shutdownModes)
	}
	if setTimeVal <= 0 {
		t.Fatalf("expected positive UTC nanoseconds in guest-set-time, got %d", setTimeVal)
	}
}

func TestGuestPingAndGuestExec(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu          sync.Mutex
		gotPath     string
		gotArgs     []string
		gotStdin    string
		statusPolls int
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						// Emit stale junk before 0xff sentinel to verify framing resync
						_, _ = c.Write([]byte("{\"return\":\"stale\"}\n"))
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-ping":
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					case "guest-exec":
						var a struct {
							Path          string   `json:"path"`
							Arg           []string `json:"arg"`
							InputData     string   `json:"input-data"`
							CaptureOutput bool     `json:"capture-output"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						decoded, _ := base64.StdEncoding.DecodeString(a.InputData)
						mu.Lock()
						gotPath = a.Path
						gotArgs = a.Arg
						gotStdin = string(decoded)
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{"pid":4242}}` + "\n"))
					case "guest-exec-status":
						mu.Lock()
						statusPolls++
						n := statusPolls
						mu.Unlock()
						if n < 3 {
							_, _ = c.Write([]byte(`{"return":{"exited":false}}` + "\n"))
						} else {
							outB64 := base64.StdEncoding.EncodeToString([]byte("provisioned ok\n"))
							errB64 := base64.StdEncoding.EncodeToString([]byte("minor warn\n"))
							resp, _ := json.Marshal(map[string]any{
								"return": map[string]any{
									"exited":   true,
									"exitcode": 0,
									"out-data": outB64,
									"err-data": errB64,
								},
							})
							_, _ = c.Write(append(resp, '\n'))
						}
					}
				}
			}(conn)
		}
	}()

	if err := GuestPing(sock, time.Second); err != nil {
		t.Fatalf("GuestPing: %v", err)
	}

	code, stdout, stderr, err := GuestExec(sock, "/bin/bash", []string{"-c", "OMAMOX_FORCE_PROVISION=1 bash -s"}, []byte("echo hi\n"), 3*time.Second)
	if err != nil {
		t.Fatalf("GuestExec: %v", err)
	}
	if code != 0 || stdout != "provisioned ok\n" || stderr != "minor warn\n" {
		t.Fatalf("unexpected GuestExec result: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/bin/bash" || len(gotArgs) != 2 || gotArgs[1] != "OMAMOX_FORCE_PROVISION=1 bash -s" || gotStdin != "echo hi\n" || statusPolls != 3 {
		t.Fatalf("unexpected guest-exec server observations: path=%q args=%v stdin=%q polls=%d", gotPath, gotArgs, gotStdin, statusPolls)
	}
}

func TestBuildArgsRuntimeNameForceProvisionAndGoldenFastbootPrep(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	vm := &model.VM{
		Name:        "claimed-dev",
		RuntimeName: "_pool-1a2b3c",
		Mode:        model.ModeTiny,
		VCPUs:       2,
		MemoryMB:    2048,
	}
	joined := strings.Join(BuildArgsWithBoot(vm, paths, BootOptions{}, Capabilities{KVM: true}), " ")
	if !strings.Contains(joined, "-name omamox-_pool-1a2b3c") {
		t.Fatalf("expected BuildArgsWithBoot to use EffectiveRuntimeName, got:\n%s", joined)
	}

	script := BuildProvisionScript(ProvisionOptions{
		InstanceID:        "0123456789abcdef0123456789abcdef",
		Hostname:          "claimed-dev",
		Mode:              model.ModeTiny,
		PasswordlessLogin: true,
		Tailscale:         true,
		TailscaleAuthKey:  "tskey-auth-12345678",
	})
	for _, want := range []string{
		`flock -w 60 9`,
		`/run/lock/omamox-provision.lock`,
		`VM_INSTANCE_ID='0123456789abcdef0123456789abcdef'`,
		`FORCE_PROVISION="${OMAMOX_FORCE_PROVISION:-0}"`,
		`if [ "$IDENTITY_CHANGED" = "true" ]; then`,
		`ssh-keygen -A`,
		`rm -f /var/lib/tailscale/tailscaled.state`,
		`systemctl start --no-block sshd.service`,
		`systemctl start --no-block qemu-guest-agent.service`,
		`/usr/local/bin/omamox-tailscale-enroll`,
		`--timeout=30s`,
		`/var/lib/omamox-instance-id`,
		`touch /run/omamox-ready`,
		`if [ -f "$0" ]; then`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("BuildProvisionScript missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "systemctl enable --now sshd.service") || strings.Contains(script, "systemctl enable --now qemu-guest-agent.service") {
		t.Fatalf("BuildProvisionScript must never synchronously run systemctl enable --now inside omamox-firstboot.service:\n%s", script)
	}

	prep := GoldenImagePrepScript()
	for _, want := range []string{
		"TimeoutStartSec=90",
		"omamox-tailscale.service",
		"After=network-online.target omamox-firstboot.service",
		"Wants=network-online.target",
		"/usr/local/bin/omamox-tailscale-enroll",
		"sudo systemctl enable omamox-firstboot.service omamox-tailscale.service qemu-guest-agent.service sshd.service",
		"sudo systemctl stop tailscaled.service",
		"/var/lib/tailscale/tailscaled.state",
		"/var/lib/omamox-instance-id",
		"systemctl mask NetworkManager-wait-online.service systemd-networkd-wait-online.service",
		"/boot/limine.conf",
		"timeout: 0",
		"/boot/loader/loader.conf",
		"timeout 0",
		`COMPRESSION="lz4"`,
		"/etc/mkinitcpio.conf.d/99-omamox-fastboot.conf",
		"mkinitcpio -P",
		"truncate -s 0 /etc/machine-id",
	} {
		if !strings.Contains(prep, want) {
			t.Fatalf("GoldenImagePrepScript missing %q:\n%s", want, prep)
		}
	}
}

func TestBuildArgsUEFISharesNetworkingAndModes(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	if err := os.MkdirAll(paths.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.OVMFVarsQCOW2, []byte("vars-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SeedISO, []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}

	vm := &model.VM{
		Name:        "devbox",
		Mode:        model.ModeTiny,
		TinyMode:    true,
		VCPUs:       4,
		MemoryMB:    4096,
		UEFI:        true,
		MachineType: "pc-q35-11.2",
		MACAddress:  "52:54:00:aa:bb:cc",
		NetworkMode: "user",
		SSHPort:     22205,
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80},
		},
		Shares: []model.ShareMount{
			{Tag: "code", HostPath: "/home/user/code", ReadOnly: false},
			{Tag: "rodata", HostPath: "/srv/data", ReadOnly: true},
		},
	}
	caps := Capabilities{
		KVM:          true,
		OVMFCodePath: "/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		OVMFVarsPath: "/usr/share/edk2/x64/OVMF_VARS.4m.fd",
	}

	args := BuildArgs(vm, paths, "/tmp/omarchy.iso", caps)
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"-name omamox-devbox",
		"-no-user-config",
		"-machine pc-q35-11.2",
		"-rtc base=utc,clock=host",
		"-device virtio-rng-pci",
		"-device virtio-balloon-pci",
		"-enable-kvm -cpu host",
		"if=pflash,format=raw,readonly=on,file=/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		"if=pflash,format=qcow2,file=" + paths.OVMFVarsQCOW2,
		"format=qcow2,cache=writeback,discard=unmap,detect-zeroes=unmap",
		"-cdrom /tmp/omarchy.iso",
		"-boot order=dc,menu=on",
		"if=virtio,format=raw,readonly=on,file=" + paths.SeedISO,
		"hostfwd=tcp:127.0.0.1:22205-:22,hostfwd=tcp:127.0.0.1:8080-:80",
		"-device virtio-net-pci,netdev=net0,mac=52:54:00:aa:bb:cc",
		"local,path=/home/user/code,mount_tag=code,security_model=mapped-xattr",
		"local,path=/srv/data,mount_tag=rodata,security_model=mapped-xattr,readonly=on",
		"-vnc unix:" + paths.VNCSock,
		"-qmp unix:" + paths.QMPSock,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildArgs missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "if=virtio,media=cdrom") {
		t.Fatalf("BuildArgs must not use unsupported if=virtio,media=cdrom:\n%s", joined)
	}

	// Test direct-kernel fast boot + disk-boot menu=off
	fastArgs := BuildArgsWithBoot(vm, paths, BootOptions{
		KernelPath: "/boot/vmlinuz-linux",
		InitrdPath: "/boot/initramfs-linux.img",
		KernelArgs: "root=/dev/vda2 rw",
	}, caps)
	fastJoined := strings.Join(fastArgs, " ")
	for _, want := range []string{
		"-boot menu=off,strict=on",
		"-kernel /boot/vmlinuz-linux",
		"-initrd /boot/initramfs-linux.img",
		"-append root=/dev/vda2 rw omarchy.tiny quiet",
	} {
		if !strings.Contains(fastJoined, want) {
			t.Fatalf("BuildArgsWithBoot missing %q in:\n%s", want, fastJoined)
		}
	}

	// Full mode direct-kernel must NOT append omarchy.tiny
	fullVM := *vm
	fullVM.Mode = model.ModeFull
	fullVM.TinyMode = false
	fullFast := strings.Join(BuildArgsWithBoot(&fullVM, paths, BootOptions{
		KernelPath: "/boot/vmlinuz-linux",
		KernelArgs: "root=/dev/vda2 rw",
	}, caps), " ")
	if strings.Contains(fullFast, "omarchy.tiny") || !strings.Contains(fullFast, "-append root=/dev/vda2 rw quiet") {
		t.Fatalf("full mode direct-kernel args unexpected:\n%s", fullFast)
	}

	// Test TCG fallback + bridge mode + non-UEFI
	vmBridge := &model.VM{
		Name:        "fullbox",
		Mode:        model.ModeFull,
		TinyMode:    false,
		VCPUs:       2,
		MemoryMB:    2048,
		UEFI:        false,
		NetworkMode: "bridge",
		BridgeName:  "omamox0",
	}
	args2 := BuildArgs(vmBridge, paths, "", Capabilities{KVM: false})
	joined2 := strings.Join(args2, " ")
	if !strings.Contains(joined2, "-accel tcg -cpu max") {
		t.Fatalf("expected TCG fallback in %s", joined2)
	}
	if !strings.Contains(joined2, "-netdev bridge,id=net0,br=omamox0") {
		t.Fatalf("expected bridge netdev in %s", joined2)
	}
	if strings.Contains(joined2, "if=pflash") {
		t.Fatalf("did not expect pflash when UEFI=false")
	}
}

func TestProvisionScriptTinyVsFullAndPasswordless(t *testing.T) {
	tinyScript := buildProvisionScript(ProvisionOptions{
		Hostname:          "tinyvm",
		Username:          "omarchy",
		Password:          "p@ss'$word!",
		SSHPublicKeys:     []string{"ssh-ed25519 AAAAmanaged omamox", "ssh-ed25519 AAAAuser me"},
		Mode:              model.ModeTiny,
		PasswordlessLogin: true,
		Shares:            []model.ShareMount{{Tag: "work", HostPath: "/tmp/work"}},
	})
	for _, want := range []string{
		"VM_TINY=true",
		"VM_AUTOLOGIN=true",
		`VM_PASS='p@ss'\''$word!'`,
		`if [ "$FIRST_BOOT" = "true" ] && [ -n "$VM_PASS" ]; then`,
		"/var/lib/omamox-seed.sha256",
		"ssh-ed25519 AAAAmanaged omamox",
		"ssh-ed25519 AAAAuser me",
		`: > "$USER_HOME/.local/state/omarchy/tiny"`,
		`chown -R "$VM_USER:$VM_USER" "$USER_HOME/.local"`,
		`systemctl is-active -q sshd.service 2>/dev/null || systemctl start --no-block sshd.service`,
		`omarchy-system-login "$VM_USER" --autologin`,
		`user = "greeter"`,
		`SERIAL_DROPIN=/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf`,
		`mkdir -p '/mnt/work'`,
	} {
		if !strings.Contains(tinyScript, want) {
			t.Fatalf("tiny provision script missing %q:\n%s", want, tinyScript)
		}
	}

	fullScript := buildProvisionScript(ProvisionOptions{
		Hostname:          "fullvm",
		Username:          "dhh",
		Mode:              model.ModeFull,
		PasswordlessLogin: false,
	})
	for _, want := range []string{
		"VM_TINY=false",
		"VM_AUTOLOGIN=false",
		`rm -f "$USER_HOME/.local/state/omarchy/tiny"`,
	} {
		if !strings.Contains(fullScript, want) {
			t.Fatalf("full provision script missing %q:\n%s", want, fullScript)
		}
	}

	// Verify WriteSeedISO includes both keys in user-data & omamox-provision.sh
	isoPath := filepath.Join(t.TempDir(), "seed.iso")
	if err := WriteSeedISO(isoPath, ProvisionOptions{
		Hostname:          "seedcheck",
		Username:          "omarchy",
		Password:          "secret123",
		SSHPublicKeys:     []string{"ssh-ed25519 AAAAmanaged omamox"},
		Mode:              model.ModeFull,
		PasswordlessLogin: true,
	}); err != nil {
		t.Fatalf("WriteSeedISO: %v", err)
	}
	raw, err := os.ReadFile(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	for _, want := range []string{
		"CIDATA",
		"instance-id: omamox-seedcheck",
		"ssh-ed25519 AAAAmanaged omamox",
		"VM_TINY=false",
		"VM_AUTOLOGIN=true",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("seed.iso missing %q", want)
		}
	}
}

func TestVMProcessAliveRejectsNonQEMUAndTailFileBounded(t *testing.T) {
	// Current Go test PID is alive, but is NOT a QEMU process for "demo"
	if VMProcessAlive(os.Getpid(), "demo") {
		t.Fatalf("VMProcessAlive must reject non-QEMU PID (PID reuse defense)")
	}

	// Verify TailFile reads bounded tail of a >300 KiB log file cleanly
	logPath := filepath.Join(t.TempDir(), "big.log")
	var b strings.Builder
	for i := 0; i < 6000; i++ {
		b.WriteString("log line padding 0123456789abcdef0123456789abcdef\n")
	}
	b.WriteString("FINAL-LINE-1\nFINAL-LINE-2\n")
	if err := os.WriteFile(logPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := TailFile(logPath, 2)
	if got != "FINAL-LINE-1\nFINAL-LINE-2" {
		t.Fatalf("unexpected TailFile output: %q", got)
	}
}

func TestCopyFileReflinkOrFallbackAndOVMFCache(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	payload := []byte(strings.Repeat("omamox-fast-copy-", 1024))
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CopyFile(src, dst); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if st, err := os.Stat(dst); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected CopyFile destination mode 0600, got %v err=%v", st, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("CopyFile content mismatch: err=%v len=%d", err, len(got))
	}

	// LaunchWithBoot must fail clearly when UEFI=true and OVMF is missing (no silent BIOS fallback)
	uefiPaths := ResolveVMPaths(filepath.Join(dir, "uefi-data"), filepath.Join(dir, "uefi-run"))
	if _, err := LaunchWithBoot(&model.VM{Name: "uefi-fail", UEFI: true}, uefiPaths, BootOptions{}, Capabilities{
		QEMUBinary: "/usr/bin/qemu-system-x86_64",
	}); err == nil || !strings.Contains(err.Error(), "OVMF") {
		t.Fatalf("expected clear OVMF error when UEFI=true without OVMF firmware, got %v", err)
	}

	// parseDefaultQ35Machine extracts concrete versioned pc-q35-X.Y machine type
	helpOut := "Supported machines are:\npc-q35-11.2          Standard PC (Q35 + ICH9, 2009)\nq35                  Standard PC (Q35 + ICH9, 2009) (alias of pc-q35-11.2)\n"
	if got := parseDefaultQ35Machine(helpOut); got != "pc-q35-11.2" {
		t.Fatalf("parseDefaultQ35Machine = %q, want pc-q35-11.2", got)
	}
	if got := parseDefaultQ35Machine("no q35 here"); got != "q35" {
		t.Fatalf("parseDefaultQ35Machine fallback = %q, want q35", got)
	}

	// EnsureOVMFVars copies raw fallback cleanly when qemu-img is absent
	paths := ResolveVMPaths(filepath.Join(dir, "vmdata"), filepath.Join(dir, "vmrun"))
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	caps := Capabilities{OVMFVarsPath: src}
	if err := EnsureOVMFVars(paths, caps, filepath.Join(dir, "cache")); err != nil {
		t.Fatalf("EnsureOVMFVars: %v", err)
	}
	if !fileExists(paths.OVMFVars) {
		t.Fatalf("expected OVMF_VARS fallback file at %s", paths.OVMFVars)
	}
}

func TestTailscaleDetectionIPsTagsAndProvisioning(t *testing.T) {
	// 1. parseTailscaleStatusJSON
	st := parseTailscaleStatusJSON([]byte(`{
		"BackendState": "Running",
		"TailscaleIPs": ["100.89.97.110", "fd7a:115c:a1e0::1"],
		"MagicDNSSuffix": "tail32f559.ts.net.",
		"Self": {"DNSName": "host.tail32f559.ts.net.", "Online": true}
	}`))
	if !st.Connected || st.IP != "100.89.97.110" || st.Tailnet != "tail32f559.ts.net" {
		t.Fatalf("unexpected parsed HostTailscaleStatus: %+v", st)
	}

	// Fallback to Self.DNSName when MagicDNSSuffix omitted
	stFallback := parseTailscaleStatusJSON([]byte(`{
		"BackendState": "Running",
		"Self": {"DNSName": "box.tailabc123.ts.net.", "TailscaleIPs": ["100.64.1.2"], "Online": true}
	}`))
	if !stFallback.Connected || stFallback.IP != "100.64.1.2" || stFallback.Tailnet != "tailabc123.ts.net" {
		t.Fatalf("unexpected fallback HostTailscaleStatus: %+v", stFallback)
	}

	stStopped := parseTailscaleStatusJSON([]byte(`{"BackendState":"Stopped"}`))
	if stStopped.Connected {
		t.Fatalf("expected Connected=false when BackendState=Stopped")
	}

	// 2. IsTailscaleIP / FindTailscaleIP (100.64.0.0/10)
	for _, yes := range []string{"100.64.0.1", "100.89.97.110", "100.127.255.254"} {
		if !IsTailscaleIP(yes) {
			t.Errorf("expected IsTailscaleIP(%q)=true", yes)
		}
	}
	for _, no := range []string{"100.63.255.255", "100.128.0.1", "10.0.2.15", "192.168.1.1", "fd7a::1", "not-an-ip"} {
		if IsTailscaleIP(no) {
			t.Errorf("expected IsTailscaleIP(%q)=false", no)
		}
	}
	if got := FindTailscaleIP([]string{"10.0.2.15", "100.100.5.6", "100.64.0.2"}); got != "100.100.5.6" {
		t.Fatalf("FindTailscaleIP got %q, want 100.100.5.6", got)
	}

	// 3. Tag validation
	for _, valid := range []string{"", "tag:omarchy", "tag:omarchy,tag:dev-1.prod"} {
		if _, err := ValidateTailscaleTags(valid); err != nil {
			t.Errorf("ValidateTailscaleTags(%q) unexpected error: %v", valid, err)
		}
	}
	for _, invalid := range []string{"omarchy", "tag:", "tag:-bad", "tag:a;id", "tag:ok,bad", "tag:a tag:b", "tag:a,$(whoami)"} {
		if _, err := ValidateTailscaleTags(invalid); err == nil {
			t.Errorf("ValidateTailscaleTags(%q) expected error, got nil", invalid)
		}
	}

	// 4. Provision script & seed.iso generation
	script := buildProvisionScript(ProvisionOptions{
		Hostname:         "ts-dev",
		Username:         "omarchy",
		Mode:             model.ModeTiny,
		Tailscale:        true,
		TailscaleAuthKey: "tskey-auth-k123456'quote-9999",
		TailscaleSSH:     true,
		TailscaleTags:    "tag:omarchy,tag:dev",
	})
	for _, want := range []string{
		"VM_TS_ENABLE=true",
		`VM_TS_AUTHKEY='tskey-auth-k123456'\''quote-9999'`,
		"VM_TS_SSH=true",
		"VM_TS_TAGS='tag:omarchy,tag:dev'",
		"/var/lib/omamox-tailscale-joined",
		"pacman -S --needed --noconfirm tailscale",
		"tailscaled.service",
		`--timeout=30s --auth-key="$VM_TS_AUTHKEY" --hostname="$VM_HOST" --operator="$VM_USER" --accept-routes`,
		`TS_ARGS+=(--ssh)`,
		`TS_ARGS+=(--advertise-tags="$VM_TS_TAGS")`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("tailscale provision script missing %q:\n%s", want, script)
		}
	}

	// Disabled Tailscale must NOT embed auth key
	disabledScript := buildProvisionScript(ProvisionOptions{
		Hostname:         "no-ts",
		Username:         "omarchy",
		Mode:             model.ModeTiny,
		Tailscale:        false,
		TailscaleAuthKey: "tskey-auth-should-not-appear",
	})
	if strings.Contains(disabledScript, "tskey-auth-should-not-appear") || !strings.Contains(disabledScript, "VM_TS_ENABLE=false") {
		t.Fatalf("disabled tailscale script leaked key or had wrong flag:\n%s", disabledScript)
	}

	// WriteSeedISO rejects invalid tags
	isoPath := filepath.Join(t.TempDir(), "bad-tags.iso")
	if err := WriteSeedISO(isoPath, ProvisionOptions{
		Hostname:         "bad",
		Tailscale:        true,
		TailscaleAuthKey: "tskey-auth-validkey1234",
		TailscaleTags:    "tag:ok;rm -rf /",
	}); err == nil {
		t.Fatalf("expected WriteSeedISO to reject invalid TailscaleTags")
	}

	// GoldenImagePrepScript includes tailscale and clears marker
	prep := GoldenImagePrepScript()
	if !strings.Contains(prep, "pacman -S --needed --noconfirm qemu-guest-agent openssh tailscale") {
		t.Fatalf("GoldenImagePrepScript missing tailscale package:\n%s", prep)
	}
	if !strings.Contains(prep, "/var/lib/omamox-tailscale-joined") {
		t.Fatalf("GoldenImagePrepScript missing /var/lib/omamox-tailscale-joined cleanup:\n%s", prep)
	}
}

func TestMergeSnapshotMetadata(t *testing.T) {
	ts := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	diskSnaps := []model.Snapshot{
		{Name: "offline-disk", ID: "1", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-uefi", ID: "2", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-on-disk", ID: "3", VMSize: "1.5 GiB", HasRAM: true, CreatedAt: ts},
	}
	varsSnaps := []model.Snapshot{
		{Name: "offline-disk", ID: "1", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-uefi", ID: "2", VMSize: "512.0 MiB", HasRAM: true, CreatedAt: ts},
		{Name: "live-on-disk", ID: "3", VMSize: "64.0 MiB", HasRAM: true, CreatedAt: ts},
		{Name: "vars-only-orphan", ID: "4", VMSize: "256.0 MiB", HasRAM: true, CreatedAt: ts},
	}

	merged := MergeSnapshotMetadata(diskSnaps, varsSnaps)
	if len(merged) != 3 {
		t.Fatalf("expected 3 snapshots (orphans ignored), got %d: %+v", len(merged), merged)
	}
	if merged[0].HasRAM || merged[0].VMSize != "0 B" {
		t.Fatalf("offline-disk should remain disk-only, got %+v", merged[0])
	}
	if !merged[1].HasRAM || merged[1].VMSize != "512.0 MiB" {
		t.Fatalf("live-uefi should merge RAM state from OVMF_VARS.qcow2, got %+v", merged[1])
	}
	if !merged[2].HasRAM || merged[2].VMSize != "1.5 GiB" {
		t.Fatalf("live-on-disk should keep primary disk RAM size, got %+v", merged[2])
	}
	// Verify original primary slice was not mutated in place
	if diskSnaps[1].HasRAM || diskSnaps[1].VMSize != "0 B" {
		t.Fatalf("MergeSnapshotMetadata mutated input primary slice: %+v", diskSnaps[1])
	}
}

func BenchmarkBuildArgs(b *testing.B) {
	dir := b.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	_ = os.MkdirAll(paths.DataDir, 0o700)
	_ = os.WriteFile(paths.OVMFVarsQCOW2, []byte("vars"), 0o644)
	_ = os.WriteFile(paths.SeedISO, []byte("seed"), 0o600)
	vm := &model.VM{
		Name:        "bench",
		Mode:        model.ModeTiny,
		TinyMode:    true,
		VCPUs:       2,
		MemoryMB:    2048,
		UEFI:        true,
		NetworkMode: "user",
		SSHPort:     22200,
	}
	caps := Capabilities{KVM: true, OVMFCodePath: "/usr/share/edk2/x64/OVMF_CODE.4m.fd"}
	boot := BootOptions{KernelPath: "/boot/vmlinuz-linux", InitrdPath: "/boot/initramfs.img", KernelArgs: "root=/dev/vda2 rw"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BuildArgsWithBoot(vm, paths, boot, caps)
	}
}

func BenchmarkDetectCached(b *testing.B) {
	_ = Detect() // warm cache
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Detect()
	}
}

func BenchmarkCopyFile(b *testing.B) {
	dir := b.TempDir()
	src := filepath.Join(dir, "template.bin")
	// 1 MiB template (representative of OVMF_VARS / small qcow2 overlay)
	if err := os.WriteFile(src, make([]byte, 1<<20), 0o644); err != nil {
		b.Fatal(err)
	}
	dst := filepath.Join(dir, "copy.bin")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := CopyFile(src, dst); err != nil {
			b.Fatal(err)
		}
	}
}
