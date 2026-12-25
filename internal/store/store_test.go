package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"omamox/internal/model"
)

func TestStoreVMLifecycleAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file not created: %v", err)
	}

	vm := &model.VM{
		Name:              "alpha",
		Mode:              model.ModeTiny,
		TinyMode:          true,
		Preset:            "small",
		VCPUs:             2,
		MemoryMB:          2048,
		DiskGB:            30,
		SSHPort:           22200,
		PortForwards:      []model.PortForward{{Protocol: "tcp", HostPort: 8080, GuestPort: 80}},
		Shares:            []model.ShareMount{{Tag: "work", HostPath: "/tmp"}},
		Username:          "omarchy",
		PasswordlessLogin: true,
		State:             model.StateStopped,
		CreatedAt:         time.Now().UTC(),
	}
	if err := s.CreateVM(vm); err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	if err := s.CreateVM(vm); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists on duplicate CreateVM, got %v", err)
	}

	// Mutating original should not affect stored copy
	vm.PortForwards[0].HostPort = 9999
	got, err := s.GetVM("alpha")
	if err != nil {
		t.Fatalf("GetVM: %v", err)
	}
	if got.PortForwards[0].HostPort != 8080 {
		t.Fatalf("store did not clone slices: got port %d", got.PortForwards[0].HostPort)
	}

	// Add second VM in full mode and verify sorted ListVMs
	if err := s.CreateVM(&model.VM{Name: "beta", Mode: model.ModeFull, SSHPort: 22201}); err != nil {
		t.Fatalf("CreateVM beta: %v", err)
	}
	vms := s.ListVMs()
	if len(vms) != 2 || vms[0].Name != "alpha" || vms[1].Name != "beta" {
		t.Fatalf("unexpected ListVMs: %+v", vms)
	}
	if !vms[0].TinyMode || vms[1].TinyMode {
		t.Fatalf("expected alpha TinyMode=true, beta TinyMode=false; got %v, %v", vms[0].TinyMode, vms[1].TinyMode)
	}

	// Verify UsedSSHPorts tracks both SSHPort and PortForwards
	used := s.UsedSSHPorts()
	for _, p := range []int{22200, 22201, 8080} {
		if !used[p] {
			t.Fatalf("expected port %d to be marked used", p)
		}
	}

	// UpdateVM
	updated, err := s.UpdateVM("alpha", func(v *model.VM) error {
		v.Notes = "updated"
		return nil
	})
	if err != nil || updated.Notes != "updated" {
		t.Fatalf("UpdateVM failed: %v %+v", err, updated)
	}

	// Reload from disk and verify persistence
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	reloaded, err := s2.GetVM("alpha")
	if err != nil || reloaded.Notes != "updated" || reloaded.Mode != model.ModeTiny {
		t.Fatalf("reloaded VM mismatch: %v %+v", err, reloaded)
	}

	// DeleteVM
	if err := s2.DeleteVM("alpha"); err != nil {
		t.Fatalf("DeleteVM: %v", err)
	}
	if _, err := s2.GetVM("alpha"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestStoreLegacyModeNormalization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	raw := `{"version":1,"vms":{"legacy-tiny":{"name":"legacy-tiny","tiny_mode":true},"legacy-full":{"name":"legacy-full","tiny_mode":false}},"images":{}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	vt, err := s.GetVM("legacy-tiny")
	if err != nil || vt.Mode != model.ModeTiny || !vt.TinyMode {
		t.Fatalf("legacy tiny normalization failed: %+v %v", vt, err)
	}
	vf, err := s.GetVM("legacy-full")
	if err != nil || vf.Mode != model.ModeFull || vf.TinyMode {
		t.Fatalf("legacy full normalization failed: %+v %v", vf, err)
	}
}

func TestStoreImages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	img := &model.Image{Name: "base", Kind: model.ImageKindBase, Format: "qcow2", Path: "/tmp/base.qcow2", TinyReady: true}
	if err := s.PutImage(img); err != nil {
		t.Fatalf("PutImage: %v", err)
	}
	got, err := s.GetImage("base")
	if err != nil || got.Format != "qcow2" || !got.TinyReady {
		t.Fatalf("GetImage mismatch: %+v %v", got, err)
	}
	if len(s.ListImages()) != 1 {
		t.Fatalf("expected 1 image")
	}
	if err := s.DeleteImage("base"); err != nil {
		t.Fatalf("DeleteImage: %v", err)
	}
	if _, err := s.GetImage("base"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestStoreRenameVM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateVM(&model.VM{
		Name:        "_pool-abcdef",
		RuntimeName: "_pool-abcdef",
		PoolStandby: true,
		PoolReady:   true,
		Mode:        model.ModeTiny,
		State:       model.StatePaused,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateVM(&model.VM{Name: "taken", Mode: model.ModeTiny}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RenameVM("missing", "newname", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := s.RenameVM("_pool-abcdef", "taken", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists, got %v", err)
	}

	claimed, err := s.RenameVM("_pool-abcdef", "dev1", func(v *model.VM) error {
		v.PoolStandby = false
		v.PoolReady = false
		v.ClaimedFromPool = true
		v.State = model.StateRunning
		return nil
	})
	if err != nil {
		t.Fatalf("RenameVM: %v", err)
	}
	if claimed.Name != "dev1" || claimed.RuntimeName != "_pool-abcdef" || claimed.EffectiveRuntimeName() != "_pool-abcdef" || !claimed.ClaimedFromPool || claimed.PoolStandby {
		t.Fatalf("unexpected claimed VM: %+v", claimed)
	}
	if _, err := s.GetVM("_pool-abcdef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected old standby name removed, got %v", err)
	}

	// Verify persistence across reopen
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := s2.GetVM("dev1")
	if err != nil || reloaded.RuntimeName != "_pool-abcdef" || !reloaded.ClaimedFromPool {
		t.Fatalf("reloaded renamed VM mismatch: %+v err=%v", reloaded, err)
	}
}
