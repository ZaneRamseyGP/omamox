package qemu

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"omamox/internal/model"
)

const (
	// DefaultIsolatedSlice is the aggregate systemd slice for isolated root-managed VMs.
	DefaultIsolatedSlice = "omamox-vms.slice"
	// DefaultIsolatedMemOverheadMB is added to vm.MemoryMB for per-VM MemoryMax= so
	// QEMU/KVM/virtio metadata fits cleanly while capping runaway memory growth.
	DefaultIsolatedMemOverheadMB = 2048
	// DefaultIsolatedTasksMax caps per-VM threads/processes in systemd.
	DefaultIsolatedTasksMax = 512

	isolatedUIDMin = 60100
	isolatedUIDMax = 60999
)

var (
	isolatedUserMu     sync.Mutex
	parsedDenyCIDRs    []*net.IPNet
	parsedDenyCIDRInit sync.Once
)

// isolatedBaseDenyCIDRs blocks loopback, RFC1918, CGNAT/Tailscale, link-local,
// documentation/benchmarking, multicast, reserved, ULA, and IPv4-mapped IPv6 ranges.
var isolatedBaseDenyCIDRs = []string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"::/128",
	"::1/128",
	"::ffff:0:0/96",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001:db8::/32",
	"fc00::/7",
	"fe80::/10",
	"fec0::/10",
	"ff00::/8",
}

// IsIPAllowedByIsolation reports whether ip is reachable from an --isolate-network VM
// under the base IPAddressDeny / IPAddressAllow rules (allowing 127.0.0.53 and public IPs).
func IsIPAllowedByIsolation(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 != nil && ip4.Equal(net.IPv4(127, 0, 0, 53)) {
		return true
	}
	parsedDenyCIDRInit.Do(func() {
		for _, raw := range isolatedBaseDenyCIDRs {
			if _, ipNet, err := net.ParseCIDR(raw); err == nil {
				parsedDenyCIDRs = append(parsedDenyCIDRs, ipNet)
			}
		}
	})
	for _, cidr := range parsedDenyCIDRs {
		cidrIsV4 := cidr.IP.To4() != nil && len(cidr.Mask) == net.IPv4len
		if ip4 != nil {
			if cidrIsV4 && cidr.Contains(ip4) {
				return false
			}
		} else {
			if !cidrIsV4 && cidr.Contains(ip) {
				return false
			}
		}
	}
	return true
}

// IsolatedLaunchOptions configures hardened transient systemd service sandboxing
// for root-launched isolated VMs.
type IsolatedLaunchOptions struct {
	IsRoot        bool
	UnitName      string
	User          string
	Group         string
	Slice         string
	MemoryMaxMB   int
	TasksMax      int
	DataDir       string
	RunDir        string
	ImagesDir     string
	KeysDir       string
	DaemonSock    string
	LogFile       string
	ReadOnlyPaths []string
}

func sanitizeSystemdToken(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "vm"
	}
	return s
}

// IsolatedVMUserName returns a deterministic, valid Linux username (<=32 chars)
// for a per-VM unprivileged QEMU account.
func IsolatedVMUserName(runtimeName string) string {
	clean := sanitizeSystemdToken(runtimeName)
	cand := "omx-" + clean
	if len(cand) <= 32 && clean == strings.ToLower(strings.TrimSpace(runtimeName)) {
		return cand
	}
	sum := sha256.Sum256([]byte(runtimeName))
	suffix := hex.EncodeToString(sum[:4])
	prefix := clean
	if len(prefix) > 19 {
		prefix = strings.TrimRight(prefix[:19], "-")
	}
	if prefix == "" {
		prefix = "vm"
	}
	return fmt.Sprintf("omx-%s-%s", prefix, suffix)
}

// IsolatedVMUnitName returns the transient systemd service unit name for a VM.
func IsolatedVMUnitName(runtimeName string) string {
	clean := sanitizeSystemdToken(runtimeName)
	if len(clean) > 48 {
		sum := sha256.Sum256([]byte(runtimeName))
		clean = strings.TrimRight(clean[:39], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return "omamox-vm-" + clean + ".service"
}

// EnsureIsolatedVMUser ensures a dedicated unprivileged Linux user/group exists for runtimeName,
// allocating a free UID/GID in 60100..60999 when creating it.
func EnsureIsolatedVMUser(runtimeName string) (username string, uid, gid int, err error) {
	if os.Geteuid() != 0 {
		return "", 0, 0, errors.New("per-VM privilege drop requires running omamoxd as root")
	}

	isolatedUserMu.Lock()
	defer isolatedUserMu.Unlock()

	username = IsolatedVMUserName(runtimeName)
	if u, lookupErr := user.Lookup(username); lookupErr == nil {
		uid, err = strconv.Atoi(u.Uid)
		if err != nil {
			return "", 0, 0, fmt.Errorf("parse uid for %s: %w", username, err)
		}
		gid, err = strconv.Atoi(u.Gid)
		if err != nil {
			return "", 0, 0, fmt.Errorf("parse gid for %s: %w", username, err)
		}
		return username, uid, gid, nil
	}

	groupaddBin, err := exec.LookPath("groupadd")
	if err != nil {
		return "", 0, 0, fmt.Errorf("groupadd not found in PATH (needed for per-VM privilege drop): %w", err)
	}
	useraddBin, err := exec.LookPath("useradd")
	if err != nil {
		return "", 0, 0, fmt.Errorf("useradd not found in PATH (needed for per-VM privilege drop): %w", err)
	}

	allocID, err := allocateFreeIsolatedUID()
	if err != nil {
		return "", 0, 0, err
	}

	nologin := "/usr/sbin/nologin"
	if !fileExists(nologin) {
		if fileExists("/sbin/nologin") {
			nologin = "/sbin/nologin"
		} else {
			nologin = "/bin/false"
		}
	}

	if _, grpErr := user.LookupGroup(username); grpErr != nil {
		if out, err := exec.Command(groupaddBin, "-g", strconv.Itoa(allocID), username).CombinedOutput(); err != nil {
			return "", 0, 0, fmt.Errorf("groupadd %s (gid %d): %s (%w)", username, allocID, strings.TrimSpace(string(out)), err)
		}
	}

	if out, err := exec.Command(
		useraddBin,
		"-M",
		"-d", "/nonexistent",
		"-s", nologin,
		"-u", strconv.Itoa(allocID),
		"-g", username,
		username,
	).CombinedOutput(); err != nil {
		_ = exec.Command("groupdel", username).Run()
		return "", 0, 0, fmt.Errorf("useradd %s (uid %d): %s (%w)", username, allocID, strings.TrimSpace(string(out)), err)
	}
	return username, allocID, allocID, nil
}

// CleanupIsolatedVMUser removes the dedicated per-VM Linux user/group when no processes remain.
func CleanupIsolatedVMUser(runtimeName string) {
	if os.Geteuid() != 0 || strings.TrimSpace(runtimeName) == "" {
		return
	}
	isolatedUserMu.Lock()
	defer isolatedUserMu.Unlock()

	username := IsolatedVMUserName(runtimeName)
	u, err := user.Lookup(username)
	if err != nil {
		return
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil || uid < isolatedUIDMin || uid > isolatedUIDMax {
		return
	}
	if uidHasRunningProcs(uint32(uid)) {
		return
	}
	if userdelBin, err := exec.LookPath("userdel"); err == nil {
		_ = exec.Command(userdelBin, username).Run()
	}
	if groupdelBin, err := exec.LookPath("groupdel"); err == nil {
		_ = exec.Command(groupdelBin, username).Run()
	}
}

func allocateFreeIsolatedUID() (int, error) {
	used := make(map[int]struct{})
	for _, path := range []string{"/etc/passwd", "/etc/group"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			parts := strings.Split(sc.Text(), ":")
			if len(parts) > 2 {
				if id, err := strconv.Atoi(parts[2]); err == nil {
					used[id] = struct{}{}
				}
			}
		}
		_ = f.Close()
	}
	for id := isolatedUIDMin; id <= isolatedUIDMax; id++ {
		if _, taken := used[id]; !taken {
			return id, nil
		}
	}
	return 0, fmt.Errorf("no free isolated VM UID/GID available in %d..%d", isolatedUIDMin, isolatedUIDMax)
}

func uidHasRunningProcs(uid uint32) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == uid {
			return true
		}
	}
	return false
}

// PrepareIsolatedVMPaths sets traverse-only permissions on parent VM directories,
// read-only permissions on shared base images, and per-VM UID ownership on the VM's
// own data/runtime directories (keeping bootstrap.json root-only).
func PrepareIsolatedVMPaths(paths VMPaths, uid, gid int, imagesDir string, extraROPaths ...string) error {
	// Ensure parent directories are traversable (0711) without exposing sibling listings.
	for _, parent := range []string{
		filepath.Dir(paths.DataDir),
		filepath.Dir(filepath.Dir(paths.DataDir)),
		filepath.Dir(paths.RunDir),
		filepath.Dir(filepath.Dir(paths.RunDir)),
	} {
		if parent == "" || parent == "/" || parent == "." {
			continue
		}
		if st, err := os.Stat(parent); err == nil && st.IsDir() {
			if st.Mode().Perm()&0o011 != 0o011 {
				_ = os.Chmod(parent, st.Mode().Perm()|0o011)
			}
		}
	}

	// Base image backing files must be readable by unprivileged per-VM QEMU processes.
	if imagesDir != "" {
		if st, err := os.Stat(imagesDir); err == nil && st.IsDir() {
			_ = os.Chmod(imagesDir, 0o755)
			if entries, err := os.ReadDir(imagesDir); err == nil {
				for _, e := range entries {
					if e.IsDir() {
						continue
					}
					p := filepath.Join(imagesDir, e.Name())
					if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o004 == 0 {
						_ = os.Chmod(p, fi.Mode().Perm()|0o444)
					}
				}
			}
		}
	}
	for _, ro := range extraROPaths {
		ro = strings.TrimSpace(ro)
		if ro == "" {
			continue
		}
		if fi, err := os.Stat(ro); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o004 == 0 {
			_ = os.Chmod(ro, fi.Mode().Perm()|0o444)
		}
	}

	for _, dir := range []string{paths.DataDir, paths.RunDir} {
		if err := os.Chown(dir, uid, gid); err != nil {
			return fmt.Errorf("chown %s to %d:%d: %w", dir, uid, gid, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("chmod %s: %w", dir, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			// Keep bootstrap.json strictly root-only so QEMU cannot read bootstrap secrets.
			if p == paths.BootstrapFile {
				_ = os.Chown(p, 0, 0)
				_ = os.Chmod(p, 0o600)
				continue
			}
			_ = filepath.Walk(p, func(wp string, _ os.FileInfo, werr error) error {
				if werr == nil {
					_ = os.Chown(wp, uid, gid)
				}
				return nil
			})
		}
	}
	return nil
}

func buildIsolatedDenyList(hostIPs []string) []string {
	seen := make(map[string]struct{}, len(isolatedBaseDenyCIDRs)+len(hostIPs))
	deny := make([]string, 0, len(isolatedBaseDenyCIDRs)+len(hostIPs))
	addEntry := func(entry string) {
		if entry == "" {
			return
		}
		if _, ok := seen[entry]; !ok {
			seen[entry] = struct{}{}
			deny = append(deny, entry)
		}
	}
	for _, cidr := range isolatedBaseDenyCIDRs {
		addEntry(cidr)
	}
	for _, raw := range hostIPs {
		raw = strings.TrimSpace(raw)
		if strings.Contains(raw, "/") {
			if ip, ipNet, parseErr := net.ParseCIDR(raw); parseErr == nil {
				addEntry(hostIPNetToCIDR(ip, ipNet.Mask))
			}
			continue
		}
		addEntry(hostIPToCIDR(net.ParseIP(raw)))
	}
	return deny
}

// BuildIsolatedLaunchCommand wraps a QEMU launch inside a transient system systemd scope
// with cgroup BPF IPAddressDeny + per-VM memory/task limits.
// Fails closed when isRoot is false because systemd user managers do not enforce IPAddressDeny.
func BuildIsolatedLaunchCommand(vm *model.VM, qemuBin string, qemuArgs []string, hostIPs []string, isRoot bool) (bin string, args []string, err error) {
	if !isRoot {
		return "", nil, errors.New("systemd BPF IPAddressDeny requires running omamoxd as root (system systemd manager); user managers ignore IP firewalling")
	}

	deny := buildIsolatedDenyList(hostIPs)
	memMaxMB := max(vm.MemoryMB, 512) + DefaultIsolatedMemOverheadMB

	args = make([]string, 0, 20+len(qemuArgs))
	desc := "Omamox isolated VM"
	if name := vm.EffectiveRuntimeName(); name != "" {
		desc += " " + name
	}
	args = append(args,
		"--scope",
		"--quiet",
		"--collect",
		"--description="+desc,
		"-p", "Slice="+DefaultIsolatedSlice,
		"-p", fmt.Sprintf("MemoryMax=%dM", memMaxMB),
		"-p", "MemorySwapMax=0",
		"-p", fmt.Sprintf("TasksMax=%d", DefaultIsolatedTasksMax),
		"-p", "IPAddressDeny="+strings.Join(deny, " "),
		"-p", "IPAddressAllow=127.0.0.53/32",
		"--",
		qemuBin,
	)
	args = append(args, qemuArgs...)
	return "systemd-run", args, nil
}

// BuildHardenedIsolatedLaunchCommand wraps QEMU inside a transient system systemd service
// with a dedicated per-VM unprivileged user, full systemd filesystem/device/syscall/socket
// hardening, per-VM + aggregate slice cgroup limits, and cgroup v2 BPF IPAddressDeny.
func BuildHardenedIsolatedLaunchCommand(vm *model.VM, qemuBin string, qemuArgs []string, hostIPs []string, opts IsolatedLaunchOptions) (bin string, args []string, err error) {
	if !opts.IsRoot {
		return "", nil, errors.New("systemd BPF IPAddressDeny requires running omamoxd as root (system systemd manager); user managers ignore IP firewalling")
	}
	if strings.TrimSpace(opts.User) == "" {
		return "", nil, errors.New("isolated VM privilege drop requires a non-empty unprivileged user")
	}
	group := strings.TrimSpace(opts.Group)
	if group == "" {
		group = opts.User
	}
	slice := strings.TrimSpace(opts.Slice)
	if slice == "" {
		slice = DefaultIsolatedSlice
	}
	memMaxMB := opts.MemoryMaxMB
	if memMaxMB <= 0 {
		memMaxMB = max(vm.MemoryMB, 512) + DefaultIsolatedMemOverheadMB
	}
	tasksMax := opts.TasksMax
	if tasksMax <= 0 {
		tasksMax = DefaultIsolatedTasksMax
	}

	deny := buildIsolatedDenyList(hostIPs)
	desc := "Omamox isolated VM"
	if name := vm.EffectiveRuntimeName(); name != "" {
		desc += " " + name
	}

	args = make([]string, 0, 72+len(qemuArgs))
	if strings.TrimSpace(opts.UnitName) != "" {
		args = append(args, "--unit="+strings.TrimSpace(opts.UnitName))
	}
	args = append(args,
		"--quiet",
		"--collect",
		"--description="+desc,
		"-p", "Type=exec",
		"-p", "User="+opts.User,
		"-p", "Group="+group,
		"-p", "SupplementaryGroups=kvm",
		"-p", "Slice="+slice,
		"-p", fmt.Sprintf("MemoryMax=%dM", memMaxMB),
		"-p", "MemorySwapMax=0",
		"-p", fmt.Sprintf("TasksMax=%d", tasksMax),
		"-p", "LimitCORE=0",
		"-p", "NoNewPrivileges=yes",
		"-p", "CapabilityBoundingSet=",
		"-p", "AmbientCapabilities=",
		"-p", "PrivateTmp=yes",
		"-p", "ProtectSystem=strict",
		"-p", "ProtectHome=tmpfs",
		"-p", "DevicePolicy=closed",
		"-p", "DeviceAllow=/dev/kvm rw",
		"-p", "PrivateIPC=yes",
		"-p", "ProtectKernelTunables=yes",
		"-p", "ProtectKernelModules=yes",
		"-p", "ProtectKernelLogs=yes",
		"-p", "ProtectControlGroups=yes",
		"-p", "ProtectClock=yes",
		"-p", "ProtectHostname=yes",
		"-p", "RestrictNamespaces=yes",
		"-p", "RestrictSUIDSGID=yes",
		"-p", "RestrictRealtime=yes",
		"-p", "LockPersonality=yes",
		"-p", "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6",
		"-p", "SocketBindDeny=ipv4:tcp",
		"-p", "SocketBindDeny=ipv6:tcp",
		"-p", "IPAddressDeny="+strings.Join(deny, " "),
		"-p", "IPAddressAllow=127.0.0.53/32",
	)
	if opts.LogFile != "" {
		args = append(args,
			"-p", "StandardOutput=append:"+opts.LogFile,
			"-p", "StandardError=append:"+opts.LogFile,
		)
	}
	if opts.DataDir != "" {
		args = append(args, "-p", "BindPaths="+opts.DataDir, "-p", "ReadWritePaths="+opts.DataDir)
	}
	if opts.RunDir != "" {
		args = append(args, "-p", "BindPaths="+opts.RunDir, "-p", "ReadWritePaths="+opts.RunDir)
	}
	if opts.ImagesDir != "" {
		args = append(args, "-p", "BindReadOnlyPaths="+opts.ImagesDir)
	}
	for _, p := range opts.ReadOnlyPaths {
		if p = strings.TrimSpace(p); p != "" {
			args = append(args, "-p", "BindReadOnlyPaths="+p)
		}
	}
	if opts.KeysDir != "" {
		args = append(args, "-p", "InaccessiblePaths="+opts.KeysDir)
	}
	if opts.DaemonSock != "" {
		args = append(args, "-p", "InaccessiblePaths="+opts.DaemonSock)
	}
	args = append(args, "--", qemuBin)
	args = append(args, qemuArgs...)
	return "systemd-run", args, nil
}
