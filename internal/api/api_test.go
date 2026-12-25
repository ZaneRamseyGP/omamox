package api

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"omamox/internal/config"
	"omamox/internal/manager"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/sshkeys"
	"omamox/internal/ws"
)

var _ Backend = (*manager.Manager)(nil)

// mockBackend is an in-memory Backend implementation for deterministic API & WS testing.
type mockBackend struct {
	mu      sync.Mutex
	cfg     config.Config
	vms     map[string]*model.VM
	images  map[string]*model.Image
	snaps   map[string][]model.Snapshot
	subs             map[chan model.Event]struct{}
	vmPaths          map[string]qemu.VMPaths
	gliffUnavailable bool
	authKeys         []model.AuthorizedSSHKey
	tailscale        model.TailscaleConfig
	pool             model.PoolStatus
}

func newMockBackend(tmpDir string) *mockBackend {
	cfg := config.Config{
		DataDir:    filepath.Join(tmpDir, "data"),
		RuntimeDir: filepath.Join(tmpDir, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(tmpDir, "run", "omamoxd.sock"),
	}
	return &mockBackend{
		cfg:     cfg,
		vms:     map[string]*model.VM{},
		images:  map[string]*model.Image{},
		snaps:   map[string][]model.Snapshot{},
		subs:    map[chan model.Event]struct{}{},
		vmPaths: map[string]qemu.VMPaths{},
		tailscale: model.TailscaleConfig{
			TailscaleSSH:    true,
			HostTailnet:     "tailtest.ts.net",
			HostTailscaleIP: "100.64.0.1",
			HostConnected:   true,
		},
		pool: model.PoolStatus{
			Target:   0,
			Image:    "base",
			Mode:     model.ModeTiny,
			Preset:   "small",
			Standbys: []model.PoolStandbyInfo{},
		},
	}
}

func (m *mockBackend) emit(ev model.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (m *mockBackend) Config() config.Config { return m.cfg }

func (m *mockBackend) Subscribe() (<-chan model.Event, func()) {
	ch := make(chan model.Event, 16)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
}

func (m *mockBackend) HostInfo() model.HostInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return model.HostInfo{
		Hostname:    "test-host",
		KVM:         true,
		CPUCores:    8,
		TotalVMs:    len(m.vms),
		TotalImages: len(m.images),
	}
}

func (m *mockBackend) Doctor() []model.DoctorCheck {
	return []model.DoctorCheck{{Name: "kvm", OK: true, Detail: "/dev/kvm accessible"}}
}

func (m *mockBackend) Presets() []model.Preset { return config.Presets() }

func (m *mockBackend) SSHKeyInfo() model.SSHKeyInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]model.AuthorizedSSHKey, len(m.authKeys))
	copy(keys, m.authKeys)
	return model.SSHKeyInfo{
		PublicKey:      "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest omamox@test",
		Fingerprint:    "SHA256:testfingerprint",
		PrivateKeyPath: filepath.Join(m.cfg.DataDir, "keys", "id_ed25519"),
		SSHConfigPath:  filepath.Join(m.cfg.DataDir, "ssh_config"),
		AuthorizedKeys: keys,
	}
}

func (m *mockBackend) ListAuthorizedSSHKeys() []model.AuthorizedSSHKey {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]model.AuthorizedSSHKey, len(m.authKeys))
	copy(keys, m.authKeys)
	return keys
}

func (m *mockBackend) AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
	kt, canon, fp, comment, err := sshkeys.ParsePublicKey(strings.TrimSpace(req.PublicKey))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", manager.ErrInvalid, err)
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = comment
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.authKeys {
		if k.Fingerprint == fp {
			return []model.AuthorizedSSHKey{}, nil
		}
	}
	entry := model.AuthorizedSSHKey{
		ID:          fmt.Sprintf("key-%d", len(m.authKeys)+1),
		Label:       label,
		KeyType:     kt,
		PublicKey:   canon,
		Fingerprint: fp,
		AddedAt:     time.Now().UTC(),
	}
	m.authKeys = append(m.authKeys, entry)
	return []model.AuthorizedSSHKey{entry}, nil
}

func (m *mockBackend) DeleteAuthorizedSSHKey(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, k := range m.authKeys {
		if k.ID == id || k.Label == id {
			m.authKeys = append(m.authKeys[:i], m.authKeys[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("%w: authorized ssh key %q not found", manager.ErrNotFound, id)
}

func (m *mockBackend) TailscaleStatus() model.TailscaleConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tailscale
}

func (m *mockBackend) SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
	if _, err := qemu.ValidateTailscaleTags(req.DefaultTags); err != nil {
		return model.TailscaleConfig{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if k := strings.TrimSpace(req.AuthKey); k != "" {
		m.tailscale.Configured = true
		if len(k) > 4 {
			m.tailscale.KeyHint = "tskey-auth-..." + k[len(k)-4:]
		} else {
			m.tailscale.KeyHint = "****"
		}
	}
	m.tailscale.DefaultTags = strings.TrimSpace(req.DefaultTags)
	if req.TailscaleSSH != nil {
		m.tailscale.TailscaleSSH = *req.TailscaleSSH
	}
	return m.tailscale, nil
}

func (m *mockBackend) ClearTailscaleKey() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tailscale.Configured = false
	m.tailscale.KeyHint = ""
	return nil
}

func (m *mockBackend) PoolStatus() model.PoolStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.pool
	st.Standbys = append([]model.PoolStandbyInfo{}, m.pool.Standbys...)
	return st
}

func (m *mockBackend) SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error) {
	m.mu.Lock()
	if req.Target != nil {
		if *req.Target < 0 || *req.Target > 5 {
			m.mu.Unlock()
			return model.PoolStatus{}, fmt.Errorf("%w: target out of range", manager.ErrInvalid)
		}
		m.pool.Target = *req.Target
	}
	if req.Image != nil {
		m.pool.Image = *req.Image
	}
	if req.Mode != nil {
		m.pool.Mode = *req.Mode
	}
	if req.Preset != nil {
		m.pool.Preset = *req.Preset
	}
	st := m.pool
	st.Standbys = append([]model.PoolStandbyInfo{}, m.pool.Standbys...)
	m.mu.Unlock()
	m.emit(model.Event{Type: "pool.updated", Timestamp: time.Now().UTC(), Payload: st})
	return st, nil
}

func (m *mockBackend) DrainPool() (model.PoolStatus, error) {
	m.mu.Lock()
	m.pool.Target = 0
	m.pool.Ready = 0
	m.pool.Warming = 0
	m.pool.Standbys = []model.PoolStandbyInfo{}
	st := m.pool
	m.mu.Unlock()
	m.emit(model.Event{Type: "pool.updated", Timestamp: time.Now().UTC(), Payload: st})
	return st, nil
}

func (m *mockBackend) ListVMs() []*model.VM {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.VM, 0, len(m.vms))
	for _, vm := range m.vms {
		cp := *vm
		out = append(out, &cp)
	}
	return out
}

func (m *mockBackend) GetVM(name string) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) CreateVM(req model.CreateVMRequest) (*model.VM, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	m.mu.Lock()
	if _, exists := m.vms[req.Name]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("vm %q already exists", req.Name)
	}
	mode := req.Mode
	if mode == "" {
		mode = "tiny"
	}
	pwless := true
	if req.PasswordlessLogin != nil {
		pwless = *req.PasswordlessLogin
	}
	state := model.StateStopped
	if req.StartNow {
		state = model.StateRunning
	}
	vm := &model.VM{
		Name:              req.Name,
		Mode:              mode,
		TinyMode:          mode == "tiny",
		Preset:            "small",
		VCPUs:             2,
		MemoryMB:          2048,
		DiskGB:            30,
		Username:          "omarchy",
		PasswordlessLogin: pwless,
		SSHPort:           22201,
		State:             state,
		CreatedAt:         time.Now().UTC(),
	}
	m.vms[req.Name] = vm
	cp := *vm
	m.mu.Unlock()
	m.emit(model.Event{Type: "vm.updated", VM: req.Name, Timestamp: time.Now().UTC(), Payload: &cp})
	return &cp, nil
}

func (m *mockBackend) UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	if req.Notes != nil {
		vm.Notes = *req.Notes
	}
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) DeleteVM(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return fmt.Errorf("vm %q not found", name)
	}
	delete(m.vms, name)
	return nil
}

func (m *mockBackend) StartVM(name string) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	vm.State = model.StateRunning
	now := time.Now().UTC()
	vm.StartedAt = &now
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) StopVM(name string, force bool) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	vm.State = model.StateStopped
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) RestartVM(name string) (*model.VM, error) { return m.StartVM(name) }

func (m *mockBackend) PauseVM(name string) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	vm.State = model.StatePaused
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) ResumeVM(name string) (*model.VM, error) { return m.StartVM(name) }

func (m *mockBackend) CloneVM(src string, req model.CloneVMRequest) (*model.VM, error) {
	if _, err := m.GetVM(src); err != nil {
		return nil, err
	}
	return m.CreateVM(model.CreateVMRequest{Name: req.TargetName, StartNow: req.StartNow})
}

func (m *mockBackend) SealVM(name string, req model.SealVMRequest) (*model.Image, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	img := &model.Image{
		Name:        req.ImageName,
		Kind:        model.ImageKindBase,
		Format:      "qcow2",
		TinyReady:   req.TinyReady,
		Description: req.Description,
		CreatedAt:   time.Now().UTC(),
	}
	m.mu.Lock()
	m.images[img.Name] = img
	m.mu.Unlock()
	return img, nil
}

func (m *mockBackend) VMLogs(name string, lines int) (string, error) {
	if _, err := m.GetVM(name); err != nil {
		return "", err
	}
	return fmt.Sprintf("boot log (%d lines)", lines), nil
}

func (m *mockBackend) VMPaths(name string) qemu.VMPaths {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.vmPaths[name]; ok {
		return p
	}
	return qemu.ResolveVMPaths(m.cfg.VMDir(name), m.cfg.VMRunDir(name))
}

func (m *mockBackend) GliffInfo(name string) (*model.GliffInfo, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	return &model.GliffInfo{
		GliffAvailable:  true,
		SSHAlias:        "omamox-" + name,
		Host:            "127.0.0.1",
		Port:            22201,
		User:            "omarchy",
		Command:         "gliff omamox-" + name,
		HeadlessCommand: "gliff --headless omamox-" + name,
		SSHCommand:      "ssh omamox-" + name,
	}, nil
}

func (m *mockBackend) LaunchGliff(name string, headless bool) (*model.GliffInfo, error) {
	info, err := m.GliffInfo(name)
	if err != nil {
		return nil, err
	}
	if m.gliffUnavailable {
		info.GliffAvailable = false
		info.Launched = false
		return info, fmt.Errorf("gliff not found in PATH")
	}
	info.Launched = true
	return info, nil
}

func (m *mockBackend) ListSnapshots(name string) ([]model.Snapshot, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]model.Snapshot(nil), m.snaps[name]...), nil
}

func (m *mockBackend) CreateSnapshot(name, snapName string) (model.Snapshot, error) {
	if _, err := m.GetVM(name); err != nil {
		return model.Snapshot{}, err
	}
	if snapName == "" {
		snapName = "snap-1"
	}
	snap := model.Snapshot{Name: snapName, ID: "1", HasRAM: true, CreatedAt: time.Now().UTC()}
	m.mu.Lock()
	m.snaps[name] = append(m.snaps[name], snap)
	m.mu.Unlock()
	return snap, nil
}

func (m *mockBackend) RestoreSnapshot(name, snapName string) error {
	if _, err := m.GetVM(name); err != nil {
		return err
	}
	return nil
}

func (m *mockBackend) DeleteSnapshot(name, snapName string) error {
	if _, err := m.GetVM(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.snaps[name]
	var next []model.Snapshot
	for _, s := range cur {
		if s.Name != snapName {
			next = append(next, s)
		}
	}
	m.snaps[name] = next
	return nil
}

func (m *mockBackend) ListImages() []*model.Image {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.Image, 0, len(m.images))
	for _, img := range m.images {
		out = append(out, img)
	}
	return out
}

func (m *mockBackend) ImportImage(req model.ImportImageRequest) (*model.Image, error) {
	img := &model.Image{
		Name:        req.Name,
		Kind:        req.Kind,
		Format:      "qcow2",
		Path:        req.SourcePath,
		TinyReady:   req.TinyReady,
		Description: req.Description,
		CreatedAt:   time.Now().UTC(),
	}
	m.mu.Lock()
	m.images[img.Name] = img
	m.mu.Unlock()
	return img, nil
}

func (m *mockBackend) DeleteImage(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.images[name]; !ok {
		return fmt.Errorf("image %q not found", name)
	}
	delete(m.images, name)
	return nil
}

func (m *mockBackend) PrepScript() string { return "#!/bin/bash\necho prep\n" }

func TestRESTLifecycleAndClient(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	uiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>omamox-ui</html>"))
	})
	srv := NewServer(mb, uiHandler)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClient(mb.cfg, ts.URL)

	// Host, Doctor, Presets, SSH Key
	host, err := client.HostInfo()
	if err != nil || host.Hostname != "test-host" {
		t.Fatalf("HostInfo: %+v, err=%v", host, err)
	}
	checks, err := client.Doctor()
	if err != nil || len(checks) != 1 || !checks[0].OK {
		t.Fatalf("Doctor: %+v, err=%v", checks, err)
	}
	presets, err := client.Presets()
	if err != nil || len(presets) < 3 {
		t.Fatalf("Presets: %+v, err=%v", presets, err)
	}
	keyInfo, err := client.SSHKeyInfo()
	if err != nil || !strings.HasPrefix(keyInfo.PublicKey, "ssh-ed25519") {
		t.Fatalf("SSHKeyInfo: %+v, err=%v", keyInfo, err)
	}

	// Create, Get, Update, Lifecycle, Snapshots, Gliff, Logs, Clone, Seal, Delete
	vm, err := client.CreateVM(model.CreateVMRequest{Name: "alpha", Mode: "tiny", StartNow: true})
	if err != nil || vm.Name != "alpha" || vm.State != model.StateRunning {
		t.Fatalf("CreateVM: %+v, err=%v", vm, err)
	}
	if _, err := client.CreateVM(model.CreateVMRequest{Name: "alpha"}); err == nil {
		t.Fatal("expected duplicate create error")
	}

	note := "updated note"
	vm, err = client.UpdateVM("alpha", model.UpdateVMRequest{Notes: &note})
	if err != nil || vm.Notes != note {
		t.Fatalf("UpdateVM: %+v, err=%v", vm, err)
	}

	vm, err = client.PauseVM("alpha")
	if err != nil || vm.State != model.StatePaused {
		t.Fatalf("PauseVM: %+v, err=%v", vm, err)
	}
	vm, err = client.ResumeVM("alpha")
	if err != nil || vm.State != model.StateRunning {
		t.Fatalf("ResumeVM: %+v, err=%v", vm, err)
	}

	snap, err := client.CreateSnapshot("alpha", "before-upgrade")
	if err != nil || snap.Name != "before-upgrade" {
		t.Fatalf("CreateSnapshot: %+v, err=%v", snap, err)
	}
	snaps, err := client.ListSnapshots("alpha")
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ListSnapshots: %+v, err=%v", snaps, err)
	}
	if err := client.RestoreSnapshot("alpha", "before-upgrade"); err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if err := client.DeleteSnapshot("alpha", "before-upgrade"); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}

	gliff, err := client.LaunchGliff("alpha", true)
	if err != nil || !gliff.Launched || gliff.SSHAlias != "omamox-alpha" {
		t.Fatalf("LaunchGliff: %+v, err=%v", gliff, err)
	}
	mb.gliffUnavailable = true
	gliffFallback, err := client.LaunchGliff("alpha", false)
	if err != nil || gliffFallback.GliffAvailable || gliffFallback.Launched || gliffFallback.Command == "" {
		t.Fatalf("LaunchGliff unavailable fallback: %+v, err=%v", gliffFallback, err)
	}
	mb.gliffUnavailable = false

	logs, err := client.VMLogs("alpha", 50)
	if err != nil || !strings.Contains(logs, "50 lines") {
		t.Fatalf("VMLogs: %q, err=%v", logs, err)
	}

	cloned, err := client.CloneVM("alpha", model.CloneVMRequest{TargetName: "beta"})
	if err != nil || cloned.Name != "beta" {
		t.Fatalf("CloneVM: %+v, err=%v", cloned, err)
	}

	img, err := client.SealVM("alpha", model.SealVMRequest{ImageName: "base", TinyReady: true})
	if err != nil || img.Name != "base" {
		t.Fatalf("SealVM: %+v, err=%v", img, err)
	}
	script, err := client.PrepScript()
	if err != nil || !strings.Contains(script, "echo prep") {
		t.Fatalf("PrepScript: %q, err=%v", script, err)
	}

	if err := client.DeleteVM("alpha"); err != nil {
		t.Fatalf("DeleteVM: %v", err)
	}

	// Unknown /api/ route returns JSON 404, while / returns UI
	resp, err := http.Get(ts.URL + "/api/v1/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown API path, got %d", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "omamox-ui") {
		t.Fatalf("expected UI response at /, got %d %q", resp.StatusCode, string(body))
	}
}

func TestDualListenerUnixSocketClient(t *testing.T) {
	tmp := t.TempDir()
	mb := newMockBackend(tmp)
	// Pick a free port for TCP
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	mb.cfg.ListenAddr = addr

	srv := NewServer(mb, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe(ctx) }()

	// Wait briefly for Unix socket to come up
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("unix", mb.cfg.SocketPath, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Default client (no addr override) must connect via Unix socket
	c := NewClient(mb.cfg, "")
	if !strings.HasPrefix(c.endpoint, "unix://") {
		t.Fatalf("expected unix socket endpoint, got %q", c.endpoint)
	}
	info, err := c.HostInfo()
	if err != nil || info.Hostname != "test-host" {
		t.Fatalf("HostInfo over Unix socket failed: %+v, err=%v", info, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListenAndServe shutdown error: %v", err)
	}
}

func TestWebSocketEventsSerialAndVNC(t *testing.T) {
	tmp := t.TempDir()
	mb := newMockBackend(tmp)
	_, _ = mb.CreateVM(model.CreateVMRequest{Name: "vm1", StartNow: true})

	// Create mock serial and VNC Unix socket servers
	serialPath := filepath.Join(tmp, "serial.sock")
	vncPath := filepath.Join(tmp, "vnc.sock")
	mb.vmPaths["vm1"] = qemu.VMPaths{SerialSock: serialPath, VNCSock: vncPath}

	serialLn, err := net.Listen("unix", serialPath)
	if err != nil {
		t.Fatal(err)
	}
	defer serialLn.Close()
	go func() {
		conn, err := serialLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("login: "))
		buf := make([]byte, 64)
		n, err := conn.Read(buf)
		if err == nil && n > 0 {
			_, _ = conn.Write([]byte("echo:" + string(buf[:n])))
		}
	}()

	vncLn, err := net.Listen("unix", vncPath)
	if err != nil {
		t.Fatal(err)
	}
	defer vncLn.Close()
	go func() {
		conn, err := vncLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("RFB 003.008\n"))
		buf := make([]byte, 64)
		n, err := conn.Read(buf)
		if err == nil && n > 0 {
			_, _ = conn.Write(buf[:n])
		}
	}()

	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Events WS receives immediate host.stats + subsequent vm.updated
	evConn, evBR := dialRawWS(t, ts.URL, "/api/v1/ws/events")
	defer evConn.Close()
	op, data := readRawServerFrame(t, evBR)
	if op != ws.OpText {
		t.Fatalf("expected text frame from events WS, got %d", op)
	}
	var ev model.Event
	if err := json.Unmarshal(data, &ev); err != nil || ev.Type != "host.stats" {
		t.Fatalf("expected initial host.stats event, got %s (err=%v)", data, err)
	}
	mb.emit(model.Event{Type: "vm.updated", VM: "vm1", Timestamp: time.Now().UTC()})
	_, data = readRawServerFrame(t, evBR)
	if !strings.Contains(string(data), `"vm.updated"`) {
		t.Fatalf("expected vm.updated event, got %s", data)
	}
	target1 := 1
	if _, err := mb.SetPoolConfig(model.UpdatePoolRequest{Target: &target1}); err != nil {
		t.Fatalf("SetPoolConfig: %v", err)
	}
	_, data = readRawServerFrame(t, evBR)
	if !strings.Contains(string(data), `"pool.updated"`) {
		t.Fatalf("expected pool.updated event, got %s", data)
	}

	// 2. Serial terminal WS bridges bytes and ignores resize JSON control frames
	serConn, serBR := dialRawWS(t, ts.URL, "/api/v1/vms/vm1/ws/terminal?mode=serial")
	defer serConn.Close()
	op, data = readRawServerFrame(t, serBR)
	if op != ws.OpBinary || string(data) != "login: " {
		t.Fatalf("serial greeting: op=%d data=%q", op, data)
	}
	writeRawClientFrame(t, serConn, ws.OpText, []byte(`{"type":"resize","cols":100,"rows":30}`))
	writeRawClientFrame(t, serConn, ws.OpBinary, []byte("root\n"))
	op, data = readRawServerFrame(t, serBR)
	if op != ws.OpBinary || string(data) != "echo:root\n" {
		t.Fatalf("serial echo: op=%d data=%q", op, data)
	}

	// 3. VNC WS bridges binary RFB bytes
	vncConn, vncBR := dialRawWS(t, ts.URL, "/api/v1/vms/vm1/ws/vnc")
	defer vncConn.Close()
	op, data = readRawServerFrame(t, vncBR)
	if op != ws.OpBinary || string(data) != "RFB 003.008\n" {
		t.Fatalf("vnc greeting: op=%d data=%q", op, data)
	}
	writeRawClientFrame(t, vncConn, ws.OpBinary, []byte("RFB 003.008\n"))
	op, data = readRawServerFrame(t, vncBR)
	if op != ws.OpBinary || string(data) != "RFB 003.008\n" {
		t.Fatalf("vnc echo: op=%d data=%q", op, data)
	}
}

func dialRawWS(t *testing.T, baseURL, path string) (net.Conn, *bufio.Reader) {
	t.Helper()
	addr := strings.TrimPrefix(baseURL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", path, addr)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 for %s, got %d", path, resp.StatusCode)
	}
	return conn, br
}

func writeRawClientFrame(t *testing.T, w io.Writer, opcode byte, payload []byte) {
	t.Helper()
	hdr := []byte{0x80 | opcode}
	if len(payload) < 126 {
		hdr = append(hdr, 0x80|byte(len(payload)))
	} else {
		hdr = append(hdr, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	}
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i&3]
	}
	_, _ = w.Write(hdr)
	_, _ = w.Write(masked)
}

func readRawServerFrame(t *testing.T, r *bufio.Reader) (byte, []byte) {
	t.Helper()
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		t.Fatalf("read server frame: %v", err)
	}
	op := hdr[0] & 0x0F
	n := uint64(hdr[1] & 0x7F)
	if n == 126 {
		var ext [2]byte
		_, _ = io.ReadFull(r, ext[:])
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		t.Fatalf("read payload: %v", err)
	}
	return op, data
}

func TestServerWithRealManager(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(tmp, "data"),
		RuntimeDir: filepath.Join(tmp, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(tmp, "run", "omamoxd.sock"),
	}
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	defer mgr.Close()

	srv := NewServer(mgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClient(cfg, ts.URL)
	key, err := client.SSHKeyInfo()
	if err != nil {
		t.Fatalf("SSHKeyInfo: %v", err)
	}
	if !strings.HasPrefix(key.PublicKey, "ssh-ed25519 ") || !strings.HasPrefix(key.Fingerprint, "SHA256:") {
		t.Fatalf("unexpected managed SSH key: %+v", key)
	}
	checks, err := client.Doctor()
	if err != nil || len(checks) == 0 {
		t.Fatalf("Doctor: %+v, err=%v", checks, err)
	}
	vms, err := client.ListVMs()
	if err != nil || len(vms) != 0 {
		t.Fatalf("ListVMs: %+v, err=%v", vms, err)
	}
	script, err := client.PrepScript()
	if err != nil || !strings.Contains(script, "omamox-firstboot") {
		t.Fatalf("PrepScript unexpected: %q (err=%v)", script, err)
	}

	// Tailscale REST endpoints with real manager
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	tsCfg, err := client.TailscaleStatus()
	if err != nil || tsCfg.Configured || !tsCfg.TailscaleSSH {
		t.Fatalf("initial TailscaleStatus: %+v err=%v", tsCfg, err)
	}
	sshOff := false
	tsCfg, err = client.SetTailscaleConfig(model.UpdateTailscaleRequest{
		AuthKey:      "tskey-auth-k123456CNTRL-secret7890",
		DefaultTags:  "tag:omarchy,tag:dev",
		TailscaleSSH: &sshOff,
	})
	if err != nil {
		t.Fatalf("SetTailscaleConfig: %v", err)
	}
	if !tsCfg.Configured || tsCfg.KeyHint != "tskey-auth-...7890" || tsCfg.DefaultTags != "tag:omarchy,tag:dev" || tsCfg.TailscaleSSH {
		t.Fatalf("unexpected updated TailscaleStatus: %+v", tsCfg)
	}
	if strings.Contains(tsCfg.KeyHint, "secret7890") {
		t.Fatalf("full auth key leaked in KeyHint: %q", tsCfg.KeyHint)
	}
	if _, err := client.SetTailscaleConfig(model.UpdateTailscaleRequest{DefaultTags: "bad-tag"}); err == nil {
		t.Fatalf("expected invalid tags error from PUT /api/v1/tailscale")
	}
	cleared, err := client.ClearTailscaleKey()
	if err != nil || cleared.Configured || cleared.KeyHint != "" {
		t.Fatalf("ClearTailscaleKey: %+v err=%v", cleared, err)
	}

	// Standby Pool REST endpoints with real manager
	poolSt, err := client.PoolStatus()
	if err != nil || poolSt.Target != 0 || poolSt.Mode != model.ModeTiny || poolSt.Preset != "small" {
		t.Fatalf("initial PoolStatus: %+v err=%v", poolSt, err)
	}
	target2 := 2
	modeFull := model.ModeFull
	presetMed := "medium"
	poolSt, err = client.SetPoolConfig(model.UpdatePoolRequest{
		Target: &target2,
		Mode:   &modeFull,
		Preset: &presetMed,
	})
	if err != nil || poolSt.Target != 2 || poolSt.Mode != model.ModeFull || poolSt.Preset != "medium" {
		t.Fatalf("SetPoolConfig: %+v err=%v", poolSt, err)
	}
	badTarget := 9
	if _, err := client.SetPoolConfig(model.UpdatePoolRequest{Target: &badTarget}); err == nil {
		t.Fatalf("expected error from PUT /api/v1/pool with target=9")
	}
	drained, err := client.DrainPool()
	if err != nil || drained.Target != 0 || len(drained.Standbys) != 0 {
		t.Fatalf("DrainPool: %+v err=%v", drained, err)
	}

	// Authorized SSH Keys REST endpoints with real manager
	keys, err := client.ListAuthorizedSSHKeys()
	if err != nil || len(keys) != 0 {
		t.Fatalf("initial ListAuthorizedSSHKeys: %+v err=%v", keys, err)
	}
	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	line1 := sshkeys.MarshalAuthorizedKey(pub1, "alice@laptop")
	line2 := sshkeys.MarshalAuthorizedKey(pub2, "bob@desktop")

	// POST /api/v1/ssh-keys returns 201 Created
	addReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/ssh-keys", strings.NewReader(fmt.Sprintf(`{"label":"","public_key":%q}`, line1+"\n# comment\n"+line2)))
	addReq.Header.Set("Content-Type", "application/json")
	addResp, err := http.DefaultClient.Do(addReq)
	if err != nil {
		t.Fatal(err)
	}
	var added []model.AuthorizedSSHKey
	_ = json.NewDecoder(addResp.Body).Decode(&added)
	addResp.Body.Close()
	if addResp.StatusCode != http.StatusCreated || len(added) != 2 {
		t.Fatalf("POST /api/v1/ssh-keys: status=%d added=%+v", addResp.StatusCode, added)
	}

	// GET /api/v1/ssh-key includes authorized_keys
	infoAfter, err := client.SSHKeyInfo()
	if err != nil || len(infoAfter.AuthorizedKeys) != 2 {
		t.Fatalf("SSHKeyInfo after add: %+v err=%v", infoAfter, err)
	}

	// Invalid key returns 400 Bad Request
	if _, err := client.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{PublicKey: `command="id" ` + line1}); err == nil {
		t.Fatal("expected error adding key with options injection")
	}

	// DELETE /api/v1/ssh-keys/{id} returns 204 No Content
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/ssh-keys/"+added[0].ID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/ssh-keys/{id}: expected 204, got %d", delResp.StatusCode)
	}

	// Delete second key by label via Client
	if err := client.DeleteAuthorizedSSHKey("bob@desktop"); err != nil {
		t.Fatalf("DeleteAuthorizedSSHKey by label: %v", err)
	}
	if err := client.DeleteAuthorizedSSHKey("missing-key"); err == nil {
		t.Fatal("expected error deleting missing key")
	}
	keysAfter, err := client.ListAuthorizedSSHKeys()
	if err != nil || len(keysAfter) != 0 {
		t.Fatalf("expected 0 keys after delete, got %+v err=%v", keysAfter, err)
	}
}

func TestCSRFAndTokenProtection(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, nil)
	srv.SetToken("super-secret-token")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Missing bearer token -> 401
	resp, err := http.Get(ts.URL + "/api/v1/vms")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Valid bearer token works via Client
	client := NewClient(mb.cfg, ts.URL)
	client.SetToken("super-secret-token")
	if _, err := client.ListVMs(); err != nil {
		t.Fatalf("ListVMs with valid token failed: %v", err)
	}

	// 3. Cross-site Sec-Fetch-Site rejected (403)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/vms", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site POST, got %d", resp.StatusCode)
	}

	// 4. Mismatched Origin rejected (403)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/vms", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", resp.StatusCode)
	}

	// 5. text/plain JSON body rejected (415)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/vms", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Content-Type", "text/plain")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST body, got %d", resp.StatusCode)
	}

	// 6. Empty-body action POST still allowed without Content-Type
	_, _ = mb.CreateVM(model.CreateVMRequest{Name: "act1"})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/vms/act1/start", nil)
	req.Header.Set("Authorization", "Bearer super-secret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for empty-body action POST, got %d", resp.StatusCode)
	}
}

func TestProbeSSHReady(t *testing.T) {
	// 1. Listener emitting SSH-2.0 banner -> ready
	lnOK, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnOK.Close()
	go func() {
		for {
			c, err := lnOK.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n"))
			c.Close()
		}
	}()
	if !ProbeSSHReady(lnOK.Addr().String(), 500*time.Millisecond) {
		t.Fatal("expected ProbeSSHReady=true for SSH banner listener")
	}

	// 2. Listener closing immediately (simulates slirp hostfwd before guest sshd listens) -> not ready
	lnEOF, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnEOF.Close()
	go func() {
		for {
			c, err := lnEOF.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if ProbeSSHReady(lnEOF.Addr().String(), 300*time.Millisecond) {
		t.Fatal("expected ProbeSSHReady=false when peer closes without SSH banner")
	}
}

func TestWSTerminalSSHBootWaitSpinnerAndCancel(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	// Allocate a free port and immediately close it so TCP dial gets ECONNREFUSED instantly.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	_, _ = mb.CreateVM(model.CreateVMRequest{Name: "booting", StartNow: true})
	mb.mu.Lock()
	mb.vms["booting"].SSHPort = port
	mb.mu.Unlock()

	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	conn, br := dialRawWS(t, ts.URL, "/api/v1/vms/booting/ws/terminal?mode=ssh&cols=100&rows=30")
	op, data := readRawServerFrame(t, br)
	if op != ws.OpBinary || !strings.Contains(string(data), "Waiting for booting SSH") {
		conn.Close()
		t.Fatalf("expected SSH boot-wait spinner frame, got op=%d data=%q", op, data)
	}
	// Closing client WS must cancel the boot-wait cleanly without leaking goroutines.
	conn.Close()
}
