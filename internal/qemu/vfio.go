package qemu

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"omamox/internal/model"
)

const defaultSysfsPCIDir = "/sys/bus/pci/devices"

var validPCIBDFRe = regexp.MustCompile(`^([0-9a-f]{4}:)?[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)

// DetectHostGPUs scans /sys/bus/pci/devices for VGA/3D graphics controllers,
// their IOMMU groups, driver bindings, companion HDMI audio functions, and VFIO readiness.
func DetectHostGPUs() []model.HostGPU {
	return DetectHostGPUsFromSysfs(defaultSysfsPCIDir)
}

// DetectHostGPUsFromSysfs scans a sysfs PCI devices directory (testable alternative to /sys/bus/pci/devices).
func DetectHostGPUsFromSysfs(sysfsPCIDir string) []model.HostGPU {
	entries, err := os.ReadDir(sysfsPCIDir)
	if err != nil {
		return nil
	}

	type pciEntry struct {
		bdf        string
		class      string
		vendorID   string
		deviceID   string
		iommuGroup string
		driver     string
	}

	var gpus []pciEntry
	var audios []pciEntry

	for _, e := range entries {
		bdf := strings.ToLower(strings.TrimSpace(e.Name()))
		if !validPCIBDFRe.MatchString(bdf) {
			continue
		}
		devDir := filepath.Join(sysfsPCIDir, e.Name())
		class := strings.ToLower(readTrimmedFile(filepath.Join(devDir, "class")))
		isGPU := strings.HasPrefix(class, "0x0300") || strings.HasPrefix(class, "0x0302")
		isAudio := strings.HasPrefix(class, "0x0403")
		if !isGPU && !isAudio {
			continue
		}

		rec := pciEntry{
			bdf:        bdf,
			class:      class,
			vendorID:   strings.ToLower(readTrimmedFile(filepath.Join(devDir, "vendor"))),
			deviceID:   strings.ToLower(readTrimmedFile(filepath.Join(devDir, "device"))),
			iommuGroup: readSymlinkBase(filepath.Join(devDir, "iommu_group")),
			driver:     readSymlinkBase(filepath.Join(devDir, "driver")),
		}
		if isGPU {
			gpus = append(gpus, rec)
		} else {
			audios = append(audios, rec)
		}
	}

	sort.Slice(gpus, func(i, j int) bool { return gpus[i].bdf < gpus[j].bdf })
	sort.Slice(audios, func(i, j int) bool { return audios[i].bdf < audios[j].bdf })

	out := make([]model.HostGPU, 0, len(gpus))
	for _, g := range gpus {
		var audioBDFs []string
		for _, a := range audios {
			if (g.iommuGroup != "" && a.iommuGroup == g.iommuGroup) ||
				(g.iommuGroup == "" && pciSlot(a.bdf) == pciSlot(g.bdf)) {
				audioBDFs = append(audioBDFs, a.bdf)
			}
		}
		out = append(out, model.HostGPU{
			BDF:        g.bdf,
			VendorID:   g.vendorID,
			DeviceID:   g.deviceID,
			Vendor:     pciVendorName(g.vendorID),
			IOMMUGroup: g.iommuGroup,
			Driver:     g.driver,
			AudioBDFs:  audioBDFs,
			VFIOReady:  g.driver == "vfio-pci",
		})
	}
	return out
}

func pciVendorName(vendorID string) string {
	switch strings.ToLower(strings.TrimSpace(vendorID)) {
	case "0x10de":
		return "NVIDIA"
	case "0x1002":
		return "AMD"
	case "0x8086":
		return "Intel"
	default:
		return ""
	}
}

// pciSlot returns the domain:bus:slot prefix before ".func" (e.g. "0000:01:00.0" -> "0000:01:00").
func pciSlot(bdf string) string {
	slot, _, ok := strings.Cut(bdf, ".")
	if !ok {
		return bdf
	}
	return slot
}

func readTrimmedFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readSymlinkBase(path string) string {
	target, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// ValidatePCIDevices validates, normalizes (e.g. "01:00.0" -> "0000:01:00.0"),
// and deduplicates a list of PCI BDF addresses.
func ValidatePCIDevices(devs []string) ([]string, error) {
	if len(devs) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(devs))
	out := make([]string, 0, len(devs))
	for _, raw := range devs {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm == "" || !validPCIBDFRe.MatchString(norm) {
			return nil, fmt.Errorf("invalid PCI device BDF %q (expected e.g. 01:00.0 or 0000:01:00.0)", raw)
		}
		if strings.Count(norm, ":") == 1 {
			norm = "0000:" + norm
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// CheckVFIOBound verifies that a PCI BDF is currently bound to the vfio-pci kernel driver.
func CheckVFIOBound(bdf string) error {
	return CheckVFIOBoundInSysfs(defaultSysfsPCIDir, bdf)
}

// CheckVFIOBoundInSysfs verifies that bdf and all non-bridge devices in its IOMMU group
// are currently bound to the vfio-pci kernel driver.
func CheckVFIOBoundInSysfs(sysfsPCIDir, bdf string) error {
	normList, err := ValidatePCIDevices([]string{bdf})
	if err != nil {
		return err
	}
	norm := normList[0]
	devDir := filepath.Join(sysfsPCIDir, norm)
	if _, err := os.Stat(devDir); err != nil {
		return fmt.Errorf("PCI device %s not found in %s", norm, sysfsPCIDir)
	}
	if err := checkSinglePCIDeviceVFIO(devDir, norm, ""); err != nil {
		return err
	}

	iommuGroup := readSymlinkBase(filepath.Join(devDir, "iommu_group"))
	if iommuGroup == "" {
		return nil
	}
	entries, err := os.ReadDir(sysfsPCIDir)
	if err != nil {
		return nil
	}
	var peers []string
	for _, e := range entries {
		peerBDF := strings.ToLower(strings.TrimSpace(e.Name()))
		if peerBDF == norm || !validPCIBDFRe.MatchString(peerBDF) {
			continue
		}
		peerDir := filepath.Join(sysfsPCIDir, e.Name())
		if readSymlinkBase(filepath.Join(peerDir, "iommu_group")) != iommuGroup {
			continue
		}
		// PCI bridges (base class 0x06) stay bound to host bridge drivers (e.g. pcieport).
		class := strings.ToLower(readTrimmedFile(filepath.Join(peerDir, "class")))
		if strings.HasPrefix(class, "0x06") {
			continue
		}
		peers = append(peers, e.Name())
	}
	sort.Strings(peers)
	for _, peer := range peers {
		peerDir := filepath.Join(sysfsPCIDir, peer)
		if err := checkSinglePCIDeviceVFIO(peerDir, strings.ToLower(peer), fmt.Sprintf("IOMMU group %s companion ", iommuGroup)); err != nil {
			return err
		}
	}
	return nil
}

func checkSinglePCIDeviceVFIO(devDir, bdf, prefix string) error {
	driver := readSymlinkBase(filepath.Join(devDir, "driver"))
	if driver == "vfio-pci" {
		return nil
	}
	vid := strings.TrimPrefix(strings.ToLower(readTrimmedFile(filepath.Join(devDir, "vendor"))), "0x")
	did := strings.TrimPrefix(strings.ToLower(readTrimmedFile(filepath.Join(devDir, "device"))), "0x")
	idHint := ""
	if vid != "" && did != "" {
		idHint = fmt.Sprintf(" or boot with kernel param vfio-pci.ids=%s:%s", vid, did)
	}
	if driver == "" {
		return fmt.Errorf("%sPCI device %s is not bound to vfio-pci (no driver bound); bind it with `sudo driverctl set-override %s vfio-pci`%s", prefix, bdf, bdf, idHint)
	}
	return fmt.Errorf("%sPCI device %s is bound to %q instead of vfio-pci; unbind it or run `sudo driverctl set-override %s vfio-pci`%s", prefix, bdf, driver, bdf, idHint)
}

// LookingGlassSHMPath returns the /dev/shm file path for a VM's Looking Glass IVSHMEM framebuffer.
func LookingGlassSHMPath(runtimeName string) string {
	return "/dev/shm/omamox-lg-" + runtimeName
}

// EnsureLookingGlassSHM creates and sizes the /dev/shm IVSHMEM file for Looking Glass
// with O_NOFOLLOW, mode 0600, and ownership verification.
func EnsureLookingGlassSHM(runtimeName string, sizeMB int) (string, error) {
	if runtimeName == "" || sizeMB <= 0 {
		return "", errors.New("invalid Looking Glass shm parameters")
	}
	shmPath := LookingGlassSHMPath(runtimeName)
	if err := prepareLookingGlassSHM(shmPath, sizeMB); err != nil {
		return "", err
	}
	return shmPath, nil
}

func prepareLookingGlassSHM(shmPath string, sizeMB int) error {
	f, err := os.OpenFile(shmPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("create Looking Glass shm %s: %w", shmPath, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat Looking Glass shm %s: %w", shmPath, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("Looking Glass shm %s is not a regular file", shmPath)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		euid := uint32(os.Geteuid())
		if st.Uid != euid {
			_ = f.Close()
			return fmt.Errorf("Looking Glass shm %s is owned by uid %d, expected %d", shmPath, st.Uid, euid)
		}
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod Looking Glass shm %s: %w", shmPath, err)
	}
	if err := f.Truncate(int64(sizeMB) * 1024 * 1024); err != nil {
		_ = f.Close()
		_ = os.Remove(shmPath)
		return fmt.Errorf("size Looking Glass shm %s (%dM): %w", shmPath, sizeMB, err)
	}
	return f.Close()
}

// CleanupLookingGlassSHM removes a VM's /dev/shm Looking Glass IVSHMEM file if present.
func CleanupLookingGlassSHM(runtimeName string) {
	if strings.TrimSpace(runtimeName) == "" {
		return
	}
	_ = os.Remove(LookingGlassSHMPath(runtimeName))
}

// StartTPM starts a daemonized swtpm TPM 2.0 emulator for the given VM paths.
func StartTPM(paths VMPaths) error {
	swtpmBin, err := exec.LookPath("swtpm")
	if err != nil {
		return errors.New("swtpm not found in PATH (install with: sudo pacman -S swtpm)")
	}
	if err := os.MkdirAll(paths.TPMDir, 0o700); err != nil {
		return fmt.Errorf("create TPM state dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.TPMSock), 0o700); err != nil {
		return fmt.Errorf("create TPM socket dir: %w", err)
	}

	// Clean any stale swtpm instance for this VM before launching a new one.
	StopTPM(paths)

	cmd := exec.Command(
		swtpmBin,
		"socket",
		"--tpmstate", "dir="+paths.TPMDir,
		"--ctrl", "type=unixio,path="+paths.TPMSock,
		"--tpm2",
		"--pid", "file="+paths.TPMPIDFile,
		"--daemon",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("start swtpm: %s (%w)", msg, err)
		}
		return fmt.Errorf("start swtpm: %w", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(paths.TPMSock); err == nil {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	StopTPM(paths)
	return fmt.Errorf("swtpm started but control socket %s did not appear in time", paths.TPMSock)
}

// StopTPM stops any running swtpm emulator for the VM and cleans up its runtime socket & PID file.
func StopTPM(paths VMPaths) {
	if paths.TPMPIDFile != "" {
		if pid := ReadPIDFile(paths.TPMPIDFile); pid > 0 && swtpmProcessAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			deadline := time.Now().Add(1500 * time.Millisecond)
			for time.Now().Before(deadline) && swtpmProcessAlive(pid) {
				time.Sleep(50 * time.Millisecond)
			}
			if swtpmProcessAlive(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		_ = os.Remove(paths.TPMPIDFile)
	}
	if paths.TPMSock != "" {
		_ = os.Remove(paths.TPMSock)
	}
}

func swtpmProcessAlive(pid int) bool {
	if !ProcessAlive(pid) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	return strings.Contains(string(cmdline), "swtpm")
}
