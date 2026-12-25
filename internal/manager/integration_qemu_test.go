package manager

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
)

func TestRealQEMULifecycleSnapshotsCloneExport(t *testing.T) {
	if os.Getenv("OMAMOX_QEMU_INTEGRATION") != "1" {
		t.Skip("set OMAMOX_QEMU_INTEGRATION=1 to run real QEMU integration test")
	}

	caps := qemu.Detect()
	if caps.QEMUBinary == "" || caps.QEMUImgBinary == "" {
		t.Skip("qemu-system-x86_64 and qemu-img are required")
	}
	if caps.OVMFCodePath == "" || caps.OVMFVarsPath == "" {
		t.Skip("OVMF UEFI firmware files are required")
	}

	// Short temp dir keeps Unix socket paths well below Linux's 108-byte sun_path limit.
	root, err := os.MkdirTemp("", "omx-it-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	cfg := config.Config{
		DataDir:    filepath.Join(root, "data"),
		RuntimeDir: filepath.Join(root, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(root, "run", "omamoxd.sock"),
	}

	ops := defaultBackendOps()
	// Avoid mutating the developer's real ~/.ssh/config during tests.
	ops.ensureSSHInclude = func(string) error { return nil }

	m, err := newWithOps(cfg, ops)
	if err != nil {
		_ = os.RemoveAll(root)
		t.Fatalf("newWithOps: %v", err)
	}
	t.Cleanup(func() {
		_ = m.StopAllVMs()
		m.Close()
		_ = os.RemoveAll(root)
	})

	// 1. Create and boot a tiny UEFI VM (1 vCPU, 512 MiB RAM, 4 GiB thin qcow2).
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:     "it-uefi",
		VCPUs:    1,
		MemoryMB: 512,
		DiskGB:   4,
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM(StartNow): %v", err)
	}
	if vm.State != model.StateRunning || vm.PID <= 0 {
		t.Fatalf("expected running VM with valid PID, got state=%s pid=%d", vm.State, vm.PID)
	}

	paths := m.VMPaths(vm.Name)

	// 2. Verify seed.iso Rock Ridge metadata with bsdtar (zero warnings on stderr).
	verifySeedISOWithBSDTar(t, paths.SeedISO)

	// 3. Live UEFI savevm -> HasRAM: true, duplicate name -> ErrExists.
	snap1, err := m.CreateSnapshot(vm.Name, "live-uefi")
	if err != nil {
		t.Fatalf("CreateSnapshot(live-uefi): %v", err)
	}
	if !snap1.HasRAM {
		t.Fatalf("expected live UEFI snapshot HasRAM=true, got %+v", snap1)
	}
	if _, err := m.CreateSnapshot(vm.Name, "live-uefi"); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists for duplicate snapshot name, got %v", err)
	}

	// 4. Live loadvm restore.
	if err := m.RestoreSnapshot(vm.Name, "live-uefi"); err != nil {
		t.Fatalf("RestoreSnapshot(live-uefi): %v", err)
	}
	afterRestore, err := m.GetVM(vm.Name)
	if err != nil || afterRestore.State != model.StateRunning {
		t.Fatalf("expected VM still running after live restore, got vm=%+v err=%v", afterRestore, err)
	}

	// 5. Multi-disk delvm: create a second live snapshot, delete it, verify removed from BOTH disk & OVMF vars.
	if _, err := m.CreateSnapshot(vm.Name, "live-temp"); err != nil {
		t.Fatalf("CreateSnapshot(live-temp): %v", err)
	}
	if err := m.DeleteSnapshot(vm.Name, "live-temp"); err != nil {
		t.Fatalf("DeleteSnapshot(live-temp): %v", err)
	}

	// Stop VM cleanly so offline snapshot inspection, clone-from-snapshot, and export can run.
	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}

	for _, imgPath := range []string{paths.Disk, paths.OVMFVarsQCOW2} {
		snaps, err := qemu.ListDiskSnapshots(imgPath)
		if err != nil {
			t.Fatalf("ListDiskSnapshots(%s): %v", imgPath, err)
		}
		var sawLive, sawDeleted bool
		for _, s := range snaps {
			if s.Name == "live-uefi" {
				sawLive = true
			}
			if s.Name == "live-temp" {
				sawDeleted = true
			}
		}
		if sawDeleted {
			t.Fatalf("deleted snapshot live-temp still present in %s: %+v", imgPath, snaps)
		}
		if !sawLive {
			t.Fatalf("expected snapshot live-uefi retained in %s: %+v", imgPath, snaps)
		}
	}

	// 6. Offline snapshot branch via CloneVM(@snap).
	branch, err := m.CloneVM(vm.Name, model.CloneVMRequest{
		TargetName: "it-branch",
		Snapshot:   "live-uefi",
		StartNow:   false,
	})
	if err != nil {
		t.Fatalf("CloneVM(@live-uefi): %v", err)
	}
	if branch.InstanceID == vm.InstanceID || branch.MACAddress == vm.MACAddress || branch.SSHPort == vm.SSHPort {
		t.Fatalf("branch VM did not receive fresh identity: src=%+v branch=%+v", vm, branch)
	}
	branchPaths := m.VMPaths(branch.Name)
	if info, err := qemu.InspectDisk(branchPaths.Disk); err != nil || info.Format != "qcow2" {
		t.Fatalf("expected valid qcow2 disk on branched VM, got info=%+v err=%v", info, err)
	}
	if info, err := qemu.InspectDisk(branchPaths.OVMFVarsQCOW2); err != nil || info.Format != "qcow2" {
		t.Fatalf("expected valid branched qcow2 OVMF_VARS on branched VM, got info=%+v err=%v", info, err)
	}
	if varsSnaps, err := qemu.ListDiskSnapshots(branchPaths.OVMFVarsQCOW2); err != nil || len(varsSnaps) != 0 {
		t.Fatalf("expected clean branched OVMF_VARS.qcow2 with 0 leftover snapshots, got %+v err=%v", varsSnaps, err)
	}
	verifySeedISOWithBSDTar(t, branchPaths.SeedISO)

	// 7. Portable ExportVM + ImportVM round-trip.
	archivePath, err := m.ExportVM(branch.Name, "")
	if err != nil {
		t.Fatalf("ExportVM: %v", err)
	}
	fi, err := os.Stat(archivePath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", archivePath, err)
	}
	if fi.Size() <= 0 || fi.Size() > 50*1024*1024 {
		t.Fatalf("unexpected export archive size %d bytes (expected lightweight <50 MiB)", fi.Size())
	}

	imported, err := m.ImportVM(archivePath, "it-imported")
	if err != nil {
		t.Fatalf("ImportVM: %v", err)
	}
	if imported.Name != "it-imported" || imported.InstanceID == branch.InstanceID || imported.MACAddress == branch.MACAddress {
		t.Fatalf("unexpected imported VM identity: %+v", imported)
	}
	impPaths := m.VMPaths(imported.Name)
	if info, err := qemu.InspectDisk(impPaths.Disk); err != nil || info.Format != "qcow2" {
		t.Fatalf("expected valid qcow2 disk on imported VM, got info=%+v err=%v", info, err)
	}
	verifySeedISOWithBSDTar(t, impPaths.SeedISO)
}

func verifySeedISOWithBSDTar(t *testing.T, isoPath string) {
	t.Helper()
	bsdtarBin, err := exec.LookPath("bsdtar")
	if err != nil {
		return
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bsdtarBin, "tf", isoPath)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("bsdtar tf %s failed: %v (stderr=%q)", isoPath, err, stderr.String())
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("bsdtar tf %s emitted warnings: %q", isoPath, stderr.String())
	}
	names := make(map[string]bool)
	for _, f := range strings.Fields(stdout.String()) {
		names[strings.TrimPrefix(f, "./")] = true
	}
	for _, want := range []string{"meta-data", "user-data", "omamox-provision.sh"} {
		if !names[want] {
			t.Fatalf("bsdtar tf %s missing %q; got %q", isoPath, want, stdout.String())
		}
	}
}
