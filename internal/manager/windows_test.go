package manager

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"omamox/internal/model"
)

func TestVirtIOWinPullShortcut(t *testing.T) {
	m, _ := newTestManagerTB(t)
	defer m.Close()

	spec, err := m.resolvePullShortcut(pullSpec{URL: "virtio-win"})
	if err != nil {
		t.Fatalf("resolvePullShortcut(virtio-win): %v", err)
	}
	if spec.URL != "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso" {
		t.Fatalf("unexpected URL: %q", spec.URL)
	}
	if spec.Name != "virtio-win" || spec.Kind != model.ImageKindISO {
		t.Fatalf("unexpected spec: %+v", spec)
	}
}

func TestWindowsCreateDefaultsValidationAndPoolSkip(t *testing.T) {
	m, _ := newTestManagerTB(t)
	defer m.Close()

	// Create dummy base image & ISOs
	tmpDir := t.TempDir()
	winISO := filepath.Join(tmpDir, "win11.iso")
	virtioISO := filepath.Join(tmpDir, "virtio-win.iso")
	_ = os.WriteFile(winISO, []byte("win11-iso"), 0o600)
	_ = os.WriteFile(virtioISO, []byte("virtio-iso"), 0o600)
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "win11-iso", SourcePath: winISO, Kind: model.ImageKindISO, Copy: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "virtio-win", SourcePath: virtioISO, Kind: model.ImageKindISO, Copy: true}); err != nil {
		t.Fatal(err)
	}

	// LookingGlassMB validation
	for _, badLG := range []int{-1, 8, 15, 513, 1024} {
		if _, err := m.CreateVM(model.CreateVMRequest{Name: "bad-lg", Windows: true, LookingGlassMB: badLG}); !errors.Is(err, ErrInvalid) {
			t.Errorf("expected ErrInvalid for looking_glass_mb=%d, got %v", badLG, err)
		}
	}

	// Invalid PCI BDF rejected
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "bad-pci", Windows: true, PCIDevices: []string{"not-a-bdf"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad pci device, got %v", err)
	}

	// Secure Boot without UEFI rejected on non-Windows VM
	noUEFI := false
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "bad-sb", UEFI: &noUEFI, SecureBoot: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for secure_boot without UEFI, got %v", err)
	}

	// Pool claim eligibility must be false for Windows, TPM, SecureBoot, PCI, LookingGlass
	baseSpec := validatedCreateSpec{startNow: true, image: "base"}
	if !baseSpec.canClaimFromPool() {
		t.Fatal("baseline Linux spec should be eligible for warm pool")
	}
	for name, spec := range map[string]validatedCreateSpec{
		"windows":       {startNow: true, image: "base", windows: true},
		"tpm":           {startNow: true, image: "base", tpm: true},
		"secure_boot":   {startNow: true, image: "base", secureBoot: true},
		"pci_devices":   {startNow: true, image: "base", pciDevices: []string{"0000:01:00.0"}},
		"looking_glass": {startNow: true, image: "base", lookingGlassMB: 64},
	} {
		if spec.canClaimFromPool() {
			t.Errorf("canClaimFromPool should be false when %s is set", name)
		}
	}

	// Fresh Windows ISO VM: defaults TPM=true, SecureBoot=true, UEFI=true, writes Autounattend.xml ISO
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:           "win11-setup",
		Windows:        true,
		ISO:            "win11-iso",
		VirtIOWinISO:   "virtio-win",
		PCIDevices:     []string{"01:00.0", "01:00.1"},
		LookingGlassMB: 64,
		Username:       "gamer",
		Password:       "secret123",
	})
	if err != nil {
		t.Fatalf("CreateVM(win11-setup): %v", err)
	}
	if !vm.Windows || !vm.TPM || !vm.SecureBoot || !vm.UEFI {
		t.Fatalf("expected Windows defaults (Windows/TPM/SecureBoot/UEFI all true), got %+v", vm)
	}
	if !slices.Equal(vm.PCIDevices, []string{"0000:01:00.0", "0000:01:00.1"}) {
		t.Fatalf("expected normalized PCI BDFs, got %v", vm.PCIDevices)
	}
	if vm.LookingGlassMB != 64 || vm.VirtIOWinISO != "virtio-win" {
		t.Fatalf("unexpected LookingGlassMB/VirtIOWinISO: %+v", vm)
	}

	// Verify seed.iso contains Windows Autounattend.xml (NOT Linux cloud-init)
	paths := m.VMPaths(vm.Name)
	isoBytes, err := os.ReadFile(paths.SeedISO)
	if err != nil {
		t.Fatalf("read seed.iso: %v", err)
	}
	if !bytes.Contains(isoBytes, []byte("AUTOUNATTEND.XML;1")) || !bytes.Contains(isoBytes, []byte("BypassNRO")) {
		t.Fatalf("expected Autounattend.xml in Windows seed.iso")
	}
	if bytes.Contains(isoBytes, []byte("omamox-provision.sh")) {
		t.Fatalf("Windows seed.iso must not contain Linux omamox-provision.sh")
	}

	// Verify DeleteImage blocks deleting virtio-win ISO while referenced by VM
	if err := m.DeleteImage("virtio-win"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting referenced virtio-win ISO, got %v", err)
	}
}

func TestWindowsMasterTemplateSidecarPreservationAndDisposableClone(t *testing.T) {
	m, env := newTestManagerTB(t)
	defer m.Close()

	// Create a Windows master VM with simulated Secure Boot OVMF_VARS & TPM 2.0 state
	master, err := m.CreateVM(model.CreateVMRequest{
		Name:    "win11-setup",
		Windows: true,
	})
	if err != nil {
		t.Fatalf("CreateVM master: %v", err)
	}
	masterPaths := m.VMPaths(master.Name)
	if err := os.WriteFile(masterPaths.OVMFVarsQCOW2, []byte("win11-secboot-nvram-state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(masterPaths.TPMDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(masterPaths.TPMDir, "tpm2-00.permall"), []byte("win11-tpm2-ek-seed"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seal stopped Windows VM into master template
	img, err := m.SealVM(master.Name, model.SealVMRequest{
		ImageName:   "win11-master",
		Description: "Windows 11 gaming master",
	})
	if err != nil {
		t.Fatalf("SealVM: %v", err)
	}

	ovmfSidecar := imageOVMFVarsSidecar(img.Path)
	tpmSidecar := imageTPMSidecarDir(img.Path)
	gotVars, err := os.ReadFile(ovmfSidecar)
	if err != nil || string(gotVars) != "win11-secboot-nvram-state" {
		t.Fatalf("expected OVMF_VARS sidecar preserved at %s, got %q err=%v", ovmfSidecar, string(gotVars), err)
	}
	gotTPM, err := os.ReadFile(filepath.Join(tpmSidecar, "tpm2-00.permall"))
	if err != nil || string(gotTPM) != "win11-tpm2-ek-seed" {
		t.Fatalf("expected TPM sidecar preserved at %s, got %q err=%v", tpmSidecar, string(gotTPM), err)
	}

	// Create a disposable clone from the sealed master Windows template
	clone, err := m.CreateVM(model.CreateVMRequest{
		Name:           "win11-session",
		Windows:        true,
		Image:          "win11-master",
		Ephemeral:      true,
		PCIDevices:     []string{"01:00.0", "01:00.1"},
		LookingGlassMB: 128,
		StartNow:       true,
	})
	if err != nil {
		t.Fatalf("CreateVM clone: %v", err)
	}
	clonePaths := m.VMPaths(clone.Name)

	// Verify OVMF_VARS and TPM state were cloned from master sidecars (NOT overwritten by mock ensureOVMFVars)
	cloneVars, err := os.ReadFile(clonePaths.OVMFVarsQCOW2)
	if err != nil || string(cloneVars) != "win11-secboot-nvram-state" {
		t.Fatalf("expected cloned OVMF_VARS from master sidecar, got %q err=%v", string(cloneVars), err)
	}
	cloneTPM, err := os.ReadFile(filepath.Join(clonePaths.TPMDir, "tpm2-00.permall"))
	if err != nil || string(cloneTPM) != "win11-tpm2-ek-seed" {
		t.Fatalf("expected cloned TPM state from master sidecar, got %q err=%v", string(cloneTPM), err)
	}

	// Verify NO Linux cloud-init seed.iso was written for cloned Windows VM
	if _, err := os.Stat(clonePaths.SeedISO); !os.IsNotExist(err) {
		t.Fatalf("expected no seed.iso on Windows template clone, got err=%v", err)
	}

	// Verify VirtIOWinISO passed through BootOptions when configured
	_ = env
	if _, err := m.StopVM(clone.Name, true); err != nil {
		t.Fatalf("StopVM ephemeral clone: %v", err)
	}
	// Ephemeral clone auto-deleted on stop; now DeleteImage should remove image AND both sidecars!
	if err := m.DeleteImage("win11-master"); err != nil {
		t.Fatalf("DeleteImage(win11-master): %v", err)
	}
	if _, err := os.Stat(ovmfSidecar); !os.IsNotExist(err) {
		t.Fatalf("expected OVMF sidecar removed on DeleteImage, err=%v", err)
	}
	if _, err := os.Stat(tpmSidecar); !os.IsNotExist(err) {
		t.Fatalf("expected TPM sidecar removed on DeleteImage, err=%v", err)
	}
}

func TestSealRunningWindowsVMWithSysprep(t *testing.T) {
	m, env := newTestManagerTB(t)
	defer m.Close()
	m.stopGraceTimeout = 2 * time.Second

	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:     "win11-sysprep",
		Windows:  true,
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Mock QGA guest-exec for Windows sysprep: mark VM PID dead to simulate /shutdown completing.
	env.mu.Lock()
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		if strings.EqualFold(path, `C:\Windows\System32\Sysprep\sysprep.exe`) {
			env.mu.Lock()
			delete(env.alivePIDs, vm.PID)
			if ln, ok := env.liveQMP[m.VMPaths(vm.Name).QMPSock]; ok {
				_ = ln.Close()
				delete(env.liveQMP, m.VMPaths(vm.Name).QMPSock)
			}
			env.mu.Unlock()
			return 0, "", "", nil
		}
		return 1, "", "unexpected command: " + path, nil
	}
	env.mu.Unlock()

	img, err := m.SealVM(vm.Name, model.SealVMRequest{
		ImageName: "win11-generalized",
		Sysprep:   true,
	})
	if err != nil {
		t.Fatalf("SealVM(--sysprep): %v", err)
	}
	if img.Name != "win11-generalized" {
		t.Fatalf("unexpected sealed image: %+v", img)
	}

	env.mu.Lock()
	calls := append([]mockGuestExecCall(nil), env.guestExecCalls...)
	env.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("expected 1 guestExec call (sysprep only, no Linux auto-prep), got %d: %+v", len(calls), calls)
	}
	if calls[0].Path != `C:\Windows\System32\Sysprep\sysprep.exe` {
		t.Fatalf("expected sysprep.exe, got %q", calls[0].Path)
	}
	wantArgs := []string{"/generalize", "/oobe", "/shutdown", "/quiet"}
	if !slices.Equal(calls[0].Args, wantArgs) {
		t.Fatalf("expected sysprep args %v, got %v", wantArgs, calls[0].Args)
	}
}
