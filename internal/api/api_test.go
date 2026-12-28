package api

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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
	pullJobs         map[string]*model.PullJob
	lastCloneSnap    string
	lastServeAddr    string
	stopAllErrs      []error
	defaults         model.HostDefaults
	recipes          map[string]*model.Recipe
	recordings       map[string]model.RecordingStatus
	lastKeys         []string
	lastText         string
	lastMouse        model.MouseRequest
	waitErr          error
	guestFiles       map[string][]byte
	screenshotBytes  []byte
	hostGPUs         []model.HostGPU
	imageUpdate      *model.ImageUpdateInfo
	updateRefreshCnt int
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
		subs:     map[chan model.Event]struct{}{},
		vmPaths:  map[string]qemu.VMPaths{},
		pullJobs: map[string]*model.PullJob{},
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
		defaults: model.HostDefaults{
			TailscaleAcceptRoutes: true,
		},
		recipes: map[string]*model.Recipe{
			"pihole": {
				Name:        "pihole",
				Title:       "Pi-hole",
				Description: "Network-wide ad blocker",
				Category:    "networking",
				Preset:      "nano",
				Mode:        "tiny",
				CloudInit:   "#!/bin/bash\necho pihole\n",
				BuiltIn:     true,
				Raw:         "---\nname: pihole\ntitle: Pi-hole\n---\n```bash\n#!/bin/bash\necho pihole\n```\n",
			},
		},
		recordings:      map[string]model.RecordingStatus{},
		guestFiles:      map[string][]byte{},
		screenshotBytes: []byte("\x89PNG\r\n\x1a\nmock-png-data"),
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

func (m *mockBackend) HostGPUs() []model.HostGPU {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]model.HostGPU(nil), m.hostGPUs...)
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
	if id := strings.TrimSpace(req.OAuthClientID); id != "" && strings.TrimSpace(req.OAuthClientSecret) != "" {
		m.tailscale.OAuthConfigured = true
		if len(id) > 4 {
			m.tailscale.OAuthClientIDHint = id[:4] + "..."
		} else {
			m.tailscale.OAuthClientIDHint = "****"
		}
	}
	if req.HostnamePrefix != nil {
		m.tailscale.HostnamePrefix = strings.TrimSpace(*req.HostnamePrefix)
	}
	m.tailscale.DefaultTags = strings.TrimSpace(req.DefaultTags)
	if req.TailscaleSSH != nil {
		m.tailscale.TailscaleSSH = *req.TailscaleSSH
	}
	return m.tailscale, nil
}

func (m *mockBackend) SetTailscaleServe(enable bool, listenAddr string) (model.TailscaleConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastServeAddr = listenAddr
	m.tailscale.ServeEnabled = enable
	if enable {
		m.tailscale.ServeURL = "https://omamox-box.tailtest.ts.net/"
	} else {
		m.tailscale.ServeURL = ""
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
		return nil, fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
	}
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) CreateVM(req model.CreateVMRequest) (*model.VM, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("%w: name is required", manager.ErrInvalid)
	}
	m.mu.Lock()
	if _, exists := m.vms[req.Name]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: vm %q already exists", manager.ErrExists, req.Name)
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
		Ephemeral:         req.Ephemeral,
		GPUAccel:          req.GPUAccel,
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
		return nil, fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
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
		return fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
	}
	delete(m.vms, name)
	return nil
}

func (m *mockBackend) StartVM(name string) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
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
		return nil, fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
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
		return nil, fmt.Errorf("%w: vm %q", manager.ErrNotFound, name)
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
	m.mu.Lock()
	m.lastCloneSnap = req.Snapshot
	m.mu.Unlock()
	return m.CreateVM(model.CreateVMRequest{Name: req.TargetName, StartNow: req.StartNow})
}

func (m *mockBackend) ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	if vm.State != model.StateRunning {
		return nil, fmt.Errorf("%w: vm %q is not running", manager.ErrConflict, name)
	}
	if len(req.Command) == 0 {
		return nil, fmt.Errorf("%w: command is required", manager.ErrInvalid)
	}
	return &model.ExecResult{
		ExitCode: 0,
		Stdout:   "ran:" + strings.Join(req.Command, " ") + "\n",
		Stderr:   "",
	}, nil
}

func (m *mockBackend) ExportVMToWriter(name string, w io.Writer) error {
	vm, err := m.GetVM(name)
	if err != nil {
		return err
	}
	if vm.State == model.StateRunning || vm.State == model.StateStarting || vm.State == model.StatePaused {
		return fmt.Errorf("%w: stop %q before exporting", manager.ErrConflict, name)
	}
	_, err = io.WriteString(w, "mock-tar-gz:"+vm.Name)
	return err
}

func (m *mockBackend) ImportVM(archivePath, newName string) (*model.VM, error) {
	if strings.TrimSpace(archivePath) == "" {
		return nil, fmt.Errorf("%w: archive_path is required", manager.ErrInvalid)
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		name = "imported-vm"
	}
	return m.CreateVM(model.CreateVMRequest{Name: name})
}

func (m *mockBackend) StopAllVMs() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, vm := range m.vms {
		if vm.State == model.StateRunning || vm.State == model.StatePaused {
			vm.State = model.StateStopped
		}
	}
	return append([]error(nil), m.stopAllErrs...)
}

func (m *mockBackend) StartImagePull(req model.PullImageRequest) (*model.PullJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := req.Name
	if name == "" {
		name = "omarchy-4.6.3"
	}
	u := req.URL
	if u == "" || u == "omarchy-iso" {
		u = "https://iso.omarchy.org/omarchy-4.6.3-x86.iso"
	}
	now := time.Now().UTC()
	job := &model.PullJob{
		ID:         fmt.Sprintf("pull-%d", len(m.pullJobs)+1),
		Name:       name,
		URL:        u,
		Status:     "done",
		BytesDone:  1024,
		BytesTotal: 1024,
		Percent:    100,
		StartedAt:  now,
		FinishedAt: &now,
	}
	m.pullJobs[job.ID] = job
	cp := *job
	return &cp, nil
}

func (m *mockBackend) ListPullJobs() []*model.PullJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.PullJob, 0, len(m.pullJobs))
	for _, j := range m.pullJobs {
		cp := *j
		out = append(out, &cp)
	}
	return out
}

func (m *mockBackend) GetPullJob(id string) (*model.PullJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.pullJobs[id]
	if !ok {
		return nil, fmt.Errorf("%w: pull job %q not found", manager.ErrNotFound, id)
	}
	cp := *j
	return &cp, nil
}

func (m *mockBackend) CancelPullJob(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.pullJobs[id]
	if !ok {
		return fmt.Errorf("%w: pull job %q not found", manager.ErrNotFound, id)
	}
	if j.Status != "running" {
		return fmt.Errorf("%w: pull job %q is not running", manager.ErrConflict, id)
	}
	now := time.Now().UTC()
	j.Status = "canceled"
	j.Error = "canceled by user"
	j.FinishedAt = &now
	return nil
}

func (m *mockBackend) CheckImageUpdate(refresh bool) (*model.ImageUpdateInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if refresh {
		m.updateRefreshCnt++
	}
	if m.imageUpdate != nil {
		cp := *m.imageUpdate
		return &cp, nil
	}
	return &model.ImageUpdateInfo{
		Available:     true,
		CurrentName:   "omarchy-cloud-2026.12.27.558",
		LatestVersion: "2026.12.28.559",
		LatestName:    "omarchy-cloud-2026.12.28.559",
		SizeBytes:     2575237120,
		URL:           "https://nightly.omarchy.org/cloud-edge/2026.12.28.559/omarchy-cloud.qcow2",
	}, nil
}

func (m *mockBackend) StartImageUpdate() (*model.PullJob, error) {
	return m.StartImagePull(model.PullImageRequest{
		URL:  "https://nightly.omarchy.org/cloud-edge/2026.12.28.559/omarchy-cloud.qcow2",
		Name: "omarchy-cloud-2026.12.28.559",
		Kind: model.ImageKindBase,
	})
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

func (m *mockBackend) MouseVM(name string, req model.MouseRequest) error {
	if _, err := m.GetVM(name); err != nil {
		return err
	}
	if req.Action == "" {
		return fmt.Errorf("%w: action is required", manager.ErrInvalid)
	}
	m.mu.Lock()
	m.lastMouse = req
	m.mu.Unlock()
	return nil
}

func (m *mockBackend) WaitVM(_ context.Context, name string, req model.WaitRequest) (*model.WaitResult, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	wErr := m.waitErr
	m.mu.Unlock()
	if wErr != nil {
		return nil, wErr
	}
	cond := req.For
	if cond == "" {
		cond = "agent"
	}
	return &model.WaitResult{
		VM:        vm.Name,
		For:       cond,
		Ready:     true,
		ElapsedMs: 12,
		State:     vm.State,
	}, nil
}

func (m *mockBackend) ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	m.mu.Lock()
	data, ok := m.guestFiles[path]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: file %q not found", manager.ErrNotFound, path)
	}
	content := string(data)
	if asBase64 {
		content = fmt.Sprintf("b64:%x", data)
	}
	return &model.GuestFileResponse{
		Path:      path,
		Content:   content,
		Base64:    asBase64,
		SizeBytes: len(data),
	}, nil
}

func (m *mockBackend) WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Path) == "" {
		return nil, fmt.Errorf("%w: path is required", manager.ErrInvalid)
	}
	m.mu.Lock()
	if req.Append {
		m.guestFiles[req.Path] = append(m.guestFiles[req.Path], []byte(req.Content)...)
	} else {
		m.guestFiles[req.Path] = []byte(req.Content)
	}
	m.mu.Unlock()
	return &model.GuestFileResponse{
		Path:      req.Path,
		SizeBytes: len(req.Content),
	}, nil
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
	return m.CreateSnapshotWithOptions(name, snapName, false, 0)
}

func (m *mockBackend) CreateSnapshotWithOptions(name, snapName string, diskOnly bool, keep int) (model.Snapshot, error) {
	if _, err := m.GetVM(name); err != nil {
		return model.Snapshot{}, err
	}
	if snapName == "" {
		snapName = "snap-1"
	}
	snap := model.Snapshot{Name: snapName, ID: "1", HasRAM: !diskOnly, CreatedAt: time.Now().UTC()}
	m.mu.Lock()
	m.snaps[name] = append(m.snaps[name], snap)
	if keep > 0 && len(m.snaps[name]) > keep {
		m.snaps[name] = m.snaps[name][len(m.snaps[name])-keep:]
	}
	m.mu.Unlock()
	return snap, nil
}

func (m *mockBackend) PruneSnapshots(name string, keep int) ([]string, error) {
	if _, err := m.GetVM(name); err != nil {
		return nil, err
	}
	if keep < 1 {
		return nil, manager.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	snaps := m.snaps[name]
	if len(snaps) <= keep {
		return []string{}, nil
	}
	cut := len(snaps) - keep
	deleted := make([]string, 0, cut)
	for _, s := range snaps[:cut] {
		deleted = append(deleted, s.Name)
	}
	m.snaps[name] = snaps[cut:]
	return deleted, nil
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
		return fmt.Errorf("%w: image %q", manager.ErrNotFound, name)
	}
	delete(m.images, name)
	return nil
}

func (m *mockBackend) PrepScript() string { return "#!/bin/bash\necho prep\n" }

func (m *mockBackend) GetDefaults() model.HostDefaults {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.defaults
}

func (m *mockBackend) SetDefaults(req model.UpdateHostDefaultsRequest) (model.HostDefaults, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.IsolateNetwork != nil {
		m.defaults.IsolateNetwork = *req.IsolateNetwork
	}
	if req.PureTailscaleSSH != nil {
		m.defaults.PureTailscaleSSH = *req.PureTailscaleSSH
	}
	if req.TailscaleAcceptRoutes != nil {
		m.defaults.TailscaleAcceptRoutes = *req.TailscaleAcceptRoutes
	}
	if req.DefaultCloudInit != nil {
		m.defaults.DefaultCloudInit = *req.DefaultCloudInit
	}
	return m.defaults, nil
}

func (m *mockBackend) ListRecipes() ([]*model.Recipe, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.Recipe, 0, len(m.recipes))
	for _, r := range m.recipes {
		cp := *r
		out = append(out, &cp)
	}
	return out, nil
}

func (m *mockBackend) GetRecipe(name string) (*model.Recipe, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recipes[name]
	if !ok {
		return nil, fmt.Errorf("%w: recipe %q not found", manager.ErrNotFound, name)
	}
	cp := *r
	return &cp, nil
}

func (m *mockBackend) SaveRecipe(raw string) (*model.Recipe, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%w: empty recipe", manager.ErrInvalid)
	}
	r := &model.Recipe{
		Name:        "custom-recipe",
		Title:       "Custom Recipe",
		Description: "Saved from test",
		CloudInit:   "#!/bin/bash\necho hi\n",
		BuiltIn:     false,
		Raw:         raw,
	}
	m.mu.Lock()
	m.recipes[r.Name] = r
	m.mu.Unlock()
	cp := *r
	return &cp, nil
}

func (m *mockBackend) PullRecipe(rawURL string, force bool) (*model.Recipe, error) {
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("%w: recipe URL must use https", manager.ErrInvalid)
	}
	r := &model.Recipe{
		Name:        "pulled-recipe",
		Title:       "Pulled Recipe",
		Description: "Pulled from " + rawURL,
		CloudInit:   "#!/bin/bash\necho pulled\n",
		BuiltIn:     false,
		Raw:         "---\nname: pulled-recipe\n---\n",
	}
	m.mu.Lock()
	m.recipes[r.Name] = r
	m.mu.Unlock()
	cp := *r
	return &cp, nil
}

func (m *mockBackend) DeleteRecipe(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recipes[name]
	if !ok {
		return fmt.Errorf("%w: recipe %q not found", manager.ErrNotFound, name)
	}
	if r.BuiltIn {
		return fmt.Errorf("%w: cannot delete built-in recipe %q", manager.ErrConflict, name)
	}
	delete(m.recipes, name)
	return nil
}

func (m *mockBackend) ScreenshotVM(name string) ([]byte, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	if vm.State != model.StateRunning {
		return nil, fmt.Errorf("%w: vm %q is not running", manager.ErrConflict, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.screenshotBytes...), nil
}

func (m *mockBackend) SendKeysVM(name string, keys []string) error {
	vm, err := m.GetVM(name)
	if err != nil {
		return err
	}
	if vm.State != model.StateRunning {
		return fmt.Errorf("%w: vm %q is not running", manager.ErrConflict, name)
	}
	m.mu.Lock()
	m.lastKeys = append([]string(nil), keys...)
	m.mu.Unlock()
	return nil
}

func (m *mockBackend) TypeTextVM(name string, text string) error {
	vm, err := m.GetVM(name)
	if err != nil {
		return err
	}
	if vm.State != model.StateRunning {
		return fmt.Errorf("%w: vm %q is not running", manager.ErrConflict, name)
	}
	m.mu.Lock()
	m.lastText = text
	m.mu.Unlock()
	return nil
}

func (m *mockBackend) StartRecording(name, outPath string, fps int) (model.RecordingStatus, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return model.RecordingStatus{}, err
	}
	if vm.State != model.StateRunning {
		return model.RecordingStatus{}, fmt.Errorf("%w: vm %q is not running", manager.ErrConflict, name)
	}
	if fps <= 0 {
		fps = 10
	}
	if outPath == "" {
		outPath = filepath.Join(m.cfg.RecordingsDir(), name+"-20261226-120000.mp4")
	}
	now := time.Now().UTC()
	st := model.RecordingStatus{
		VM:        name,
		Active:    true,
		Path:      outPath,
		FPS:       fps,
		Frames:    1,
		StartedAt: &now,
	}
	m.mu.Lock()
	m.recordings[name] = st
	m.mu.Unlock()
	return st, nil
}

func (m *mockBackend) StopRecording(name string) (model.RecordingStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.recordings[name]
	if !ok || !st.Active {
		return model.RecordingStatus{}, fmt.Errorf("%w: no active recording for %q", manager.ErrNotFound, name)
	}
	now := time.Now().UTC()
	st.Active = false
	st.Frames = 42
	st.SizeBytes = 12345
	st.FinishedAt = &now
	m.recordings[name] = st
	return st, nil
}

func (m *mockBackend) RecordingStatus(name string) model.RecordingStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.recordings[name]; ok {
		return st
	}
	return model.RecordingStatus{VM: name, Active: false}
}

func (m *mockBackend) ListRecordings(name string) ([]model.RecordingStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.RecordingStatus, 0)
	for vmName, st := range m.recordings {
		if name == "" || vmName == name {
			out = append(out, st)
		}
	}
	return out, nil
}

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
	client.SetToken(srv.Token())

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

	// Unknown /api/ route returns JSON 404 when authenticated, while / returns UI
	notFoundReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/does-not-exist", nil)
	notFoundReq.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := http.DefaultClient.Do(notFoundReq)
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
	evConn, evBR := dialRawWS(t, ts.URL, "/api/v1/ws/events?token="+srv.Token())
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
	serConn, serBR := dialRawWS(t, ts.URL, "/api/v1/vms/vm1/ws/terminal?mode=serial&token="+srv.Token())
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
	vncConn, vncBR := dialRawWS(t, ts.URL, "/api/v1/vms/vm1/ws/vnc?token="+srv.Token())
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
	t.Setenv("HOME", t.TempDir())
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
	client.SetToken(srv.Token())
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
	addReq.Header.Set("Authorization", "Bearer "+srv.Token())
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
	delReq.Header.Set("Authorization", "Bearer "+srv.Token())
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
	client.SetToken(srv.Token())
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

	conn, br := dialRawWS(t, ts.URL, "/api/v1/vms/booting/ws/terminal?mode=ssh&cols=100&rows=30&token="+srv.Token())
	op, data := readRawServerFrame(t, br)
	if op != ws.OpBinary || !strings.Contains(string(data), "Waiting for booting SSH") {
		conn.Close()
		t.Fatalf("expected SSH boot-wait spinner frame, got op=%d data=%q", op, data)
	}
	// Closing client WS must cancel the boot-wait cleanly without leaking goroutines.
	conn.Close()
}

func dialRawWSWithHeader(t *testing.T, baseURL, path, extraHeaders string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	addr := strings.TrimPrefix(baseURL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n%s\r\n", path, addr, extraHeaders)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn, br, resp.StatusCode
}

func TestTCPTokenAuthCookieLoginLogoutAndUnixExempt(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Default TCP requires auth even without explicit SetToken
	resp, err := http.Get(ts.URL + "/api/v1/host")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on TCP without auth, got %d", resp.StatusCode)
	}

	// 2. GET /api/v1/auth/status is exempt from tokenMiddleware
	resp, err = http.Get(ts.URL + "/api/v1/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	var st AuthStatus
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !st.AuthRequired || st.Authenticated {
		t.Fatalf("unexpected unauth status: code=%d %+v", resp.StatusCode, st)
	}

	// 3. POST /api/v1/auth/login with wrong token -> 401
	badReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"token":"wrong"}`))
	badReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong login token, got %d", resp.StatusCode)
	}

	// 4. POST /api/v1/auth/login with valid token sets HttpOnly SameSite=Strict cookie
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(fmt.Sprintf(`{"token":%q}`, srv.Token())))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	resp, err = http.DefaultClient.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on login, got %d", resp.StatusCode)
	}
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteStrictMode || !sessionCookie.Secure || sessionCookie.MaxAge != sessionCookieMaxAge {
		t.Fatalf("unexpected session cookie: %+v", sessionCookie)
	}

	// 5. Cookie authenticates REST endpoints and /api/v1/auth/status
	hostReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/host", nil)
	hostReq.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(hostReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/host with cookie, got %d", resp.StatusCode)
	}

	statusReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/status", nil)
	statusReq.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if !st.AuthRequired || !st.Authenticated {
		t.Fatalf("expected authenticated=true with cookie, got %+v", st)
	}

	// 6. WebSocket rejects unauthenticated upgrade, accepts session cookie
	cNoAuth, _, code := dialRawWSWithHeader(t, ts.URL, "/api/v1/ws/events", "")
	cNoAuth.Close()
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated WS, got %d", code)
	}
	cCookie, br, code := dialRawWSWithHeader(t, ts.URL, "/api/v1/ws/events", fmt.Sprintf("Cookie: %s=%s\r\n", sessionCookieName, srv.Token()))
	if code != http.StatusSwitchingProtocols {
		cCookie.Close()
		t.Fatalf("expected 101 for cookie-authenticated WS, got %d", code)
	}
	_, frame := readRawServerFrame(t, br)
	cCookie.Close()
	if !strings.Contains(string(frame), `"host.stats"`) {
		t.Fatalf("expected host.stats event on cookie WS, got %q", frame)
	}

	// 7. POST /api/v1/auth/logout clears cookie
	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(logoutReq)
	if err != nil {
		t.Fatal(err)
	}
	logoutCookies := resp.Cookies()
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(logoutCookies) == 0 || logoutCookies[0].MaxAge >= 0 {
		t.Fatalf("expected cleared cookie on logout: status=%d cookies=%+v", resp.StatusCode, logoutCookies)
	}

	// 8. Unix socket handler is exempt from token auth and reports auth_required=false + listen_addr
	unixRec := httptest.NewRecorder()
	srv.unixHandler().ServeHTTP(unixRec, httptest.NewRequest(http.MethodGet, "http://omamox.local/api/v1/auth/status", nil))
	var unixSt AuthStatus
	_ = json.NewDecoder(unixRec.Body).Decode(&unixSt)
	if unixRec.Code != http.StatusOK || unixSt.AuthRequired || !unixSt.Authenticated || unixSt.ListenAddr == "" {
		t.Fatalf("unexpected unix auth status: code=%d %+v", unixRec.Code, unixSt)
	}
	if st.ListenAddr != "" {
		t.Fatalf("TCP auth status should not expose listen_addr, got %q", st.ListenAddr)
	}
	unixHostRec := httptest.NewRecorder()
	srv.unixHandler().ServeHTTP(unixHostRec, httptest.NewRequest(http.MethodGet, "http://omamox.local/api/v1/host", nil))
	if unixHostRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on unix socket without token, got %d", unixHostRec.Code)
	}
}

func TestDNSRebindingHostAllowlist(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.SetAllowedHosts([]string{"omamox.lan", "proxy.internal:8443"})

	checkHost := func(host, path string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090"+path, nil)
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+srv.Token())
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	// Malicious / unknown hosts blocked with 403 across UI, auth, and API
	for _, bad := range []string{"attacker.example:8090", "evil.ts.net:8090", "10.0.2.2:8090"} {
		if code := checkHost(bad, "/"); code != http.StatusForbidden {
			t.Fatalf("Host %q on /: expected 403, got %d", bad, code)
		}
		if code := checkHost(bad, "/api/v1/auth/status"); code != http.StatusForbidden {
			t.Fatalf("Host %q on /api/v1/auth/status: expected 403, got %d", bad, code)
		}
		if code := checkHost(bad, "/api/v1/host"); code != http.StatusForbidden {
			t.Fatalf("Host %q on /api/v1/host: expected 403, got %d", bad, code)
		}
	}

	// Loopback, Tailscale IP, MagicDNS, and explicit --allow-hosts accepted
	allowed := []string{
		"localhost:8090",
		"127.0.0.1:8090",
		"[::1]:8090",
		"100.64.0.1:8090",
		"omamox.lan:8090",
		"proxy.internal",
	}
	if srv.shortHostname != "" {
		allowed = append(allowed, srv.shortHostname+".tailtest.ts.net:8090")
	}
	for _, good := range allowed {
		if code := checkHost(good, "/api/v1/host"); code != http.StatusOK {
			t.Fatalf("Host %q: expected 200, got %d", good, code)
		}
	}
}

func TestEnsureAPITokenAndLoopbackClientAutoRead(t *testing.T) {
	t.Setenv("OMAMOX_TOKEN", "")
	mb := newMockBackend(t.TempDir())
	tok1, err := EnsureAPIToken(mb.cfg.APITokenPath())
	if err != nil || len(tok1) != 64 {
		t.Fatalf("EnsureAPIToken: tok=%q err=%v", tok1, err)
	}
	st, err := os.Stat(mb.cfg.APITokenPath())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on api.token, got %v err=%v", st, err)
	}
	tok2, err := EnsureAPIToken(mb.cfg.APITokenPath())
	if err != nil || tok2 != tok1 {
		t.Fatalf("expected persisted token reuse: tok1=%q tok2=%q err=%v", tok1, tok2, err)
	}

	srv := NewServer(mb, nil)
	srv.SetToken(tok1)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Loopback client without explicit SetToken auto-loads cfg.APITokenPath()
	client := NewClient(mb.cfg, ts.URL)
	if _, err := client.HostInfo(); err != nil {
		t.Fatalf("loopback client auto-token failed: %v", err)
	}
}

func TestWriteBackendErrorSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"not found", fmt.Errorf("%w: vm missing", manager.ErrNotFound), http.StatusNotFound},
		{"exists", fmt.Errorf("%w: snap dup", manager.ErrExists), http.StatusConflict},
		{"conflict", fmt.Errorf("%w: vm must be stopped", manager.ErrConflict), http.StatusConflict},
		{"invalid", fmt.Errorf("%w: bad name", manager.ErrInvalid), http.StatusBadRequest},
		// Unmarked error mentioning "not found" in log text must NOT become 404
		{"unmarked qemu log", errors.New("qemu exited: OVMF file not found"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		writeBackendError(rec, tc.err)
		if rec.Code != tc.want {
			t.Errorf("%s: got HTTP %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestVMSSHReadyEndpoint(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n"))
			c.Close()
		}
	}()

	_, _ = mb.CreateVM(model.CreateVMRequest{Name: "sshvm", StartNow: true})
	mb.mu.Lock()
	mb.vms["sshvm"].SSHPort = ln.Addr().(*net.TCPAddr).Port
	mb.mu.Unlock()

	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := NewClient(mb.cfg, ts.URL)
	client.SetToken(srv.Token())

	st, err := client.SSHReady("sshvm")
	if err != nil || !st.Ready || st.Host != "127.0.0.1" || st.Port != ln.Addr().(*net.TCPAddr).Port {
		t.Fatalf("SSHReady ready: %+v err=%v", st, err)
	}

	ln.Close()
	st, err = client.SSHReady("sshvm")
	if err != nil || st.Ready {
		t.Fatalf("SSHReady after close: %+v err=%v", st, err)
	}
}

func TestWSTerminalReaderCleanupOnEarlyExit(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	_, _ = mb.CreateVM(model.CreateVMRequest{Name: "leaktest", StartNow: true})
	mb.mu.Lock()
	mb.vms["leaktest"].SSHPort = closedPort
	mb.mu.Unlock()

	srv := NewServer(mb, nil)
	srv.sshWaitTimeout = 250 * time.Millisecond
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	before := runtime.NumGoroutine()
	conn, br := dialRawWS(t, ts.URL, "/api/v1/vms/leaktest/ws/terminal?mode=ssh&token="+srv.Token())
	defer conn.Close()
	// Flood >16 inbound frames to fill wsCh while waitForSSHReady times out.
	for range 25 {
		writeRawClientFrame(t, conn, ws.OpBinary, []byte("a"))
	}
	// Drain server frames until the server closes the connection after timeout.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.Copy(io.Discard, br)
	time.Sleep(50 * time.Millisecond)

	if after := runtime.NumGoroutine(); after > before+4 {
		t.Fatalf("possible goroutine leak after early terminal exit: before=%d after=%d", before, after)
	}
}

func TestNewEndpointsThemeQRPullServeExecExportImportShutdown(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClient(mb.cfg, ts.URL)
	client.SetToken(srv.Token())

	// 1. GET /api/v1/theme.css is exempt from auth and serves text/css
	resp, err := http.Get(ts.URL + "/api/v1/theme.css")
	if err != nil {
		t.Fatal(err)
	}
	cssBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("GET /api/v1/theme.css: status=%d ct=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Type"), string(cssBody))
	}
	if _, err := client.ThemeCSS(); err != nil {
		t.Fatalf("client.ThemeCSS: %v", err)
	}

	// 2. GET /api/v1/auth/qr requires auth
	resp, err = http.Get(ts.URL + "/api/v1/auth/qr")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/auth/qr unauth: expected 401, got %d", resp.StatusCode)
	}

	qrResp, err := client.AuthQR()
	if err != nil {
		t.Fatalf("client.AuthQR: %v", err)
	}
	if !strings.Contains(qrResp.URL, "#unlock="+srv.Token()) || !strings.Contains(qrResp.SVG, "<svg") || qrResp.ServeEnabled {
		t.Fatalf("unexpected AuthQR before serve: %+v", qrResp)
	}

	// 3. POST /api/v1/tailscale/serve enables Serve and updates QR URL & Host allowlist
	tsCfg, err := client.SetTailscaleServe(true)
	if err != nil || !tsCfg.ServeEnabled || tsCfg.ServeURL != "https://omamox-box.tailtest.ts.net/" {
		t.Fatalf("SetTailscaleServe(true): %+v err=%v", tsCfg, err)
	}
	qrAfterServe, err := client.AuthQR()
	if err != nil {
		t.Fatalf("client.AuthQR after serve: %v", err)
	}
	wantURL := "https://omamox-box.tailtest.ts.net/#unlock=" + srv.Token()
	if qrAfterServe.URL != wantURL || !qrAfterServe.ServeEnabled || qrAfterServe.ServeURL != tsCfg.ServeURL {
		t.Fatalf("AuthQR after serve: got %+v, want URL %q", qrAfterServe, wantURL)
	}
	if !srv.isAllowedHost("omamox-box.tailtest.ts.net:443") {
		t.Fatal("expected ServeURL host to be permitted by Host allowlist")
	}

	// 4. Image pull endpoints (202 Accepted, list, get, 404)
	pullReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/images/pull", strings.NewReader(`{"url":"omarchy-iso"}`))
	pullReq.Header.Set("Content-Type", "application/json")
	pullReq.Header.Set("Authorization", "Bearer "+srv.Token())
	pullHTTPResp, err := http.DefaultClient.Do(pullReq)
	if err != nil {
		t.Fatal(err)
	}
	var job model.PullJob
	_ = json.NewDecoder(pullHTTPResp.Body).Decode(&job)
	pullHTTPResp.Body.Close()
	if pullHTTPResp.StatusCode != http.StatusAccepted || job.ID == "" || job.Name != "omarchy-4.6.3" {
		t.Fatalf("POST /api/v1/images/pull: status=%d job=%+v", pullHTTPResp.StatusCode, job)
	}
	jobs, err := client.ListPullJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ListPullJobs: %+v err=%v", jobs, err)
	}
	gotJob, err := client.GetPullJob(job.ID)
	if err != nil || gotJob.ID != job.ID {
		t.Fatalf("GetPullJob: %+v err=%v", gotJob, err)
	}
	if _, err := client.GetPullJob("missing-job"); err == nil {
		t.Fatal("expected 404 for unknown pull job")
	}
	// Cancel non-running pull job -> 409 Conflict; cancel running pull job -> 200 OK
	if err := client.CancelPullJob(job.ID); err == nil {
		t.Fatal("expected 409 canceling already-finished pull job")
	}
	mb.mu.Lock()
	mb.pullJobs["pull-running"] = &model.PullJob{ID: "pull-running", Name: "live-iso", Status: "running"}
	mb.mu.Unlock()
	if err := client.CancelPullJob("pull-running"); err != nil {
		t.Fatalf("CancelPullJob(running): %v", err)
	}
	canceledJob, err := client.GetPullJob("pull-running")
	if err != nil || canceledJob.Status != "canceled" {
		t.Fatalf("expected canceled pull job, got %+v err=%v", canceledJob, err)
	}
	if err := client.CancelPullJob("missing-job"); err == nil {
		t.Fatal("expected 404 canceling unknown pull job")
	}

	// 5. Exec endpoint
	_, err = client.CreateVM(model.CreateVMRequest{Name: "execvm", StartNow: true})
	if err != nil {
		t.Fatal(err)
	}
	execRes, err := client.ExecVM("execvm", model.ExecRequest{Command: []string{"uname", "-a"}, TimeoutSec: 15})
	if err != nil || execRes.ExitCode != 0 || execRes.Stdout != "ran:uname -a\n" {
		t.Fatalf("ExecVM: %+v err=%v", execRes, err)
	}

	// 6. Export fails with 409 while running, succeeds with gzip headers when stopped
	exportErrReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/vms/execvm/export", nil)
	exportErrReq.Header.Set("Authorization", "Bearer "+srv.Token())
	exportErrResp, err := http.DefaultClient.Do(exportErrReq)
	if err != nil {
		t.Fatal(err)
	}
	exportErrResp.Body.Close()
	if exportErrResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 exporting running VM, got %d", exportErrResp.StatusCode)
	}

	if _, err := client.StopVM("execvm", false); err != nil {
		t.Fatal(err)
	}
	exportOKReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/vms/execvm/export", nil)
	exportOKReq.Header.Set("Authorization", "Bearer "+srv.Token())
	exportOKResp, err := http.DefaultClient.Do(exportOKReq)
	if err != nil {
		t.Fatal(err)
	}
	exportBytes, _ := io.ReadAll(exportOKResp.Body)
	exportOKResp.Body.Close()
	if exportOKResp.StatusCode != http.StatusOK ||
		exportOKResp.Header.Get("Content-Type") != "application/gzip" ||
		!strings.Contains(exportOKResp.Header.Get("Content-Disposition"), `filename="execvm.omamox.tar.gz"`) ||
		string(exportBytes) != "mock-tar-gz:execvm" {
		t.Fatalf("GET /api/v1/vms/execvm/export: status=%d ct=%q cd=%q body=%q",
			exportOKResp.StatusCode, exportOKResp.Header.Get("Content-Type"), exportOKResp.Header.Get("Content-Disposition"), string(exportBytes))
	}

	var buf strings.Builder
	if err := client.ExportVMToWriter("execvm", &buf); err != nil || buf.String() != "mock-tar-gz:execvm" {
		t.Fatalf("client.ExportVMToWriter: body=%q err=%v", buf.String(), err)
	}

	// 7. Import VM endpoint (201 Created)
	imported, err := client.ImportVM(model.ImportVMRequest{ArchivePath: "/tmp/execvm.omamox.tar.gz", Name: "restored"})
	if err != nil || imported.Name != "restored" {
		t.Fatalf("ImportVM: %+v err=%v", imported, err)
	}

	// 8. System shutdown endpoint
	if _, err := client.StartVM("restored"); err != nil {
		t.Fatal(err)
	}
	shutRes, err := client.ShutdownAll()
	if err != nil || !shutRes.Stopped || len(shutRes.Errors) != 0 {
		t.Fatalf("ShutdownAll: %+v err=%v", shutRes, err)
	}
	vmAfter, err := client.GetVM("restored")
	if err != nil || vmAfter.State != model.StateStopped {
		t.Fatalf("expected restored VM stopped after shutdown, got %+v err=%v", vmAfter, err)
	}

	mb.mu.Lock()
	mb.stopAllErrs = []error{errors.New("vm stuck")}
	mb.mu.Unlock()
	shutErrRes, err := client.ShutdownAll()
	if err != nil || shutErrRes.Stopped || len(shutErrRes.Errors) != 1 || shutErrRes.Errors[0] != "vm stuck" {
		t.Fatalf("ShutdownAll with errors: %+v err=%v", shutErrRes, err)
	}
}

func TestDevBoxRecipesAgenticRecordingAndTokenAuth(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Remote host token auth via NewClientWithToken
	badClient := NewClientWithToken(mb.cfg, ts.URL, "wrong-token")
	if _, err := badClient.GetDefaults(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unauthorized") {
		t.Fatalf("expected unauthorized error with wrong token, got %v", err)
	}
	client := NewClientWithToken(mb.cfg, ts.URL, srv.Token())

	// 1. Host Defaults GET/PUT
	defs, err := client.GetDefaults()
	if err != nil || !defs.TailscaleAcceptRoutes || defs.IsolateNetwork {
		t.Fatalf("GetDefaults: %+v err=%v", defs, err)
	}
	tr, fl := true, false
	ci := "#!/bin/bash\necho default\n"
	updatedDefs, err := client.SetDefaults(model.UpdateHostDefaultsRequest{
		IsolateNetwork:        &tr,
		PureTailscaleSSH:      &tr,
		TailscaleAcceptRoutes: &fl,
		DefaultCloudInit:      &ci,
	})
	if err != nil || !updatedDefs.IsolateNetwork || !updatedDefs.PureTailscaleSSH || updatedDefs.TailscaleAcceptRoutes || updatedDefs.DefaultCloudInit != ci {
		t.Fatalf("SetDefaults: %+v err=%v", updatedDefs, err)
	}

	// 2. Recipes CRUD & pull
	recs, err := client.ListRecipes()
	if err != nil || len(recs) != 1 || recs[0].Name != "pihole" {
		t.Fatalf("ListRecipes: %+v err=%v", recs, err)
	}
	pihole, err := client.GetRecipe("pihole")
	if err != nil || pihole.Title != "Pi-hole" {
		t.Fatalf("GetRecipe(pihole): %+v err=%v", pihole, err)
	}
	saved, err := client.SaveRecipe("---\nname: custom-recipe\n---\n```bash\necho hi\n```\n")
	if err != nil || saved.Name != "custom-recipe" {
		t.Fatalf("SaveRecipe: %+v err=%v", saved, err)
	}
	pulled, err := client.PullRecipe("https://example.com/recipe.md")
	if err != nil || pulled.Name != "pulled-recipe" {
		t.Fatalf("PullRecipe: %+v err=%v", pulled, err)
	}
	if _, err := client.PullRecipe("http://insecure.example.com/r.md"); err == nil {
		t.Fatal("expected error pulling non-HTTPS recipe")
	}
	if err := client.DeleteRecipe("pihole"); err == nil {
		t.Fatal("expected 409 deleting built-in recipe")
	}
	if err := client.DeleteRecipe("custom-recipe"); err != nil {
		t.Fatalf("DeleteRecipe: %v", err)
	}

	// 3. Screenshot & Keys endpoints
	if _, err := client.CreateVM(model.CreateVMRequest{Name: "agent-1", StartNow: true}); err != nil {
		t.Fatal(err)
	}
	shotReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/vms/agent-1/screenshot", nil)
	shotReq.Header.Set("Authorization", "Bearer "+srv.Token())
	shotResp, err := http.DefaultClient.Do(shotReq)
	if err != nil {
		t.Fatal(err)
	}
	shotBody, _ := io.ReadAll(shotResp.Body)
	shotResp.Body.Close()
	if shotResp.StatusCode != http.StatusOK || shotResp.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(string(shotBody), "\x89PNG") {
		t.Fatalf("GET screenshot: status=%d ct=%q len=%d", shotResp.StatusCode, shotResp.Header.Get("Content-Type"), len(shotBody))
	}
	pngBytes, err := client.ScreenshotVM("agent-1")
	if err != nil || string(pngBytes) != string(mb.screenshotBytes) {
		t.Fatalf("ScreenshotVM: len=%d err=%v", len(pngBytes), err)
	}

	if err := client.SendKeysVM("agent-1", []string{"ctrl", "alt", "f2"}, "ls -la\n"); err != nil {
		t.Fatalf("SendKeysVM: %v", err)
	}
	mb.mu.Lock()
	gotKeys, gotText := append([]string(nil), mb.lastKeys...), mb.lastText
	mb.mu.Unlock()
	if strings.Join(gotKeys, ",") != "ctrl,alt,f2" || gotText != "ls -la\n" {
		t.Fatalf("unexpected keys/text: %v / %q", gotKeys, gotText)
	}
	if err := client.SendKeysVM("agent-1", nil, ""); err == nil {
		t.Fatal("expected 400 when both keys and text are empty")
	}

	// 4. Recording start/status/stop/list
	st0, err := client.RecordingStatus("agent-1")
	if err != nil || st0.Active {
		t.Fatalf("RecordingStatus idle: %+v err=%v", st0, err)
	}
	stStart, err := client.StartRecording("agent-1", "", 15)
	if err != nil || !stStart.Active || stStart.FPS != 15 {
		t.Fatalf("StartRecording: %+v err=%v", stStart, err)
	}
	// Remote TCP request with out_path escaping RecordingsDir must be rejected
	if _, err := client.StartRecording("agent-1", "/tmp/outside-recordings.mp4", 15); err == nil || !strings.Contains(err.Error(), "recordings directory") {
		t.Fatalf("expected remote TCP StartRecording outside RecordingsDir to be rejected, got %v", err)
	}
	stActive, err := client.RecordingStatus("agent-1")
	if err != nil || !stActive.Active || stActive.Path != stStart.Path {
		t.Fatalf("RecordingStatus active: %+v err=%v", stActive, err)
	}
	listRecs, err := client.ListRecordings("agent-1")
	if err != nil || len(listRecs) != 1 || !listRecs[0].Active {
		t.Fatalf("ListRecordings: %+v err=%v", listRecs, err)
	}
	stStop, err := client.StopRecording("agent-1")
	if err != nil || stStop.Active || stStop.Frames != 42 || stStop.SizeBytes != 12345 {
		t.Fatalf("StopRecording: %+v err=%v", stStop, err)
	}

	// 5. Serving recordings safely from RecordingsDir (and rejecting traversal / non-.mp4 / symlinks)
	if err := os.MkdirAll(mb.cfg.RecordingsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	mp4Path := filepath.Join(mb.cfg.RecordingsDir(), "agent-1-demo.mp4")
	if err := os.WriteFile(mp4Path, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(mb.cfg.DataDir, "secret.mp4")
	if err := os.WriteFile(secretPath, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(mb.cfg.RecordingsDir(), "link.mp4")
	_ = os.Symlink(secretPath, symlinkPath)

	fetchRec := func(path string) (int, string, string) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+srv.Token())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	code, ct, body := fetchRec("/api/v1/recordings/agent-1-demo.mp4")
	if code != http.StatusOK || ct != "video/mp4" || body != "fake-mp4-bytes" {
		t.Fatalf("GET valid recording: code=%d ct=%q body=%q", code, ct, body)
	}
	if code, _, _ := fetchRec("/api/v1/recordings/not-mp4.txt"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-.mp4 recording, got %d", code)
	}
	if code, _, _ := fetchRec("/api/v1/recordings/..%2Fsecret.mp4"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal recording, got %d", code)
	}
	if code, _, _ := fetchRec("/api/v1/recordings/link.mp4"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlink recording, got %d", code)
	}
	if code, _, _ := fetchRec("/api/v1/recordings/missing.mp4"); code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing recording, got %d", code)
	}
}

func TestAPIHostGPUs(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClientWithToken(mb.cfg, ts.URL, srv.Token())

	// Empty list returns valid non-nil JSON array []
	gpus, err := client.HostGPUs()
	if err != nil {
		t.Fatalf("HostGPUs empty: %v", err)
	}
	if len(gpus) != 0 {
		t.Fatalf("expected 0 GPUs, got %+v", gpus)
	}

	// Populated dual-GPU response
	mb.mu.Lock()
	mb.hostGPUs = []model.HostGPU{
		{
			BDF:        "0000:01:00.0",
			VendorID:   "0x10de",
			DeviceID:   "0x28e0",
			Vendor:     "NVIDIA",
			IOMMUGroup: "15",
			Driver:     "vfio-pci",
			AudioBDFs:  []string{"0000:01:00.1"},
			VFIOReady:  true,
		},
		{
			BDF:        "0000:65:00.0",
			VendorID:   "0x1002",
			DeviceID:   "0x15bf",
			Vendor:     "AMD",
			IOMMUGroup: "12",
			Driver:     "amdgpu",
			VFIOReady:  false,
		},
	}
	mb.mu.Unlock()

	gpus, err = client.HostGPUs()
	if err != nil {
		t.Fatalf("HostGPUs populated: %v", err)
	}
	if len(gpus) != 2 || gpus[0].BDF != "0000:01:00.0" || !gpus[0].VFIOReady || len(gpus[0].AudioBDFs) != 1 || gpus[1].Vendor != "AMD" {
		t.Fatalf("unexpected GPUs response: %+v", gpus)
	}
}

func TestAgenticMouseWaitFilesAndLogsAPI(t *testing.T) {
	mb := newMockBackend(t.TempDir())
	mb.vms["demo"] = &model.VM{Name: "demo", State: model.StateRunning}
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClientWithToken(mb.cfg, ts.URL, srv.Token())

	// 1. MouseVM via POST /api/v1/vms/{name}/mouse
	if err := client.MouseVM("demo", model.MouseRequest{
		Action:     "drag",
		X:          10,
		Y:          20,
		ToX:        100,
		ToY:        200,
		Button:     "left",
		Normalized: false,
	}); err != nil {
		t.Fatalf("MouseVM: %v", err)
	}
	mb.mu.Lock()
	gotMouse := mb.lastMouse
	mb.mu.Unlock()
	if gotMouse.Action != "drag" || gotMouse.X != 10 || gotMouse.ToY != 200 {
		t.Fatalf("unexpected MouseRequest received by backend: %+v", gotMouse)
	}

	// 2. WaitVM via POST /api/v1/vms/{name}/wait (default & timeout mapping to 504)
	wRes, err := client.WaitVM("demo", model.WaitRequest{For: "ssh", TimeoutSec: 15})
	if err != nil || !wRes.Ready || wRes.For != "ssh" || wRes.VM != "demo" {
		t.Fatalf("WaitVM: res=%+v err=%v", wRes, err)
	}
	mb.mu.Lock()
	mb.waitErr = fmt.Errorf("%w: wait exceeded deadline", manager.ErrTimeout)
	mb.mu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/vms/demo/wait", nil)
	req.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("wait timeout req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 Gateway Timeout on ErrTimeout, got %d", resp.StatusCode)
	}

	// 3. Guest file write + read (text + base64 + missing path 400)
	if wFile, err := client.WriteGuestFile("demo", model.GuestFileRequest{
		Path:    "/etc/demo.conf",
		Content: "hello=1\n",
	}); err != nil || wFile.SizeBytes != 8 {
		t.Fatalf("WriteGuestFile: res=%+v err=%v", wFile, err)
	}
	if rFile, err := client.ReadGuestFile("demo", "/etc/demo.conf", false); err != nil || rFile.Content != "hello=1\n" || rFile.Base64 {
		t.Fatalf("ReadGuestFile text: res=%+v err=%v", rFile, err)
	}
	if rFileB64, err := client.ReadGuestFile("demo", "/etc/demo.conf", true); err != nil || !rFileB64.Base64 || !strings.HasPrefix(rFileB64.Content, "b64:") {
		t.Fatalf("ReadGuestFile base64: res=%+v err=%v", rFileB64, err)
	}
	badFileReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/vms/demo/file", nil)
	badFileReq.Header.Set("Authorization", "Bearer "+srv.Token())
	badResp, err := http.DefaultClient.Do(badFileReq)
	if err != nil {
		t.Fatalf("bad file req: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when path query missing, got %d", badResp.StatusCode)
	}

	// 4. GetLogs via GET /api/v1/vms/{name}/logs
	logs, err := client.GetLogs("demo", 50)
	if err != nil || logs != "boot log (50 lines)" {
		t.Fatalf("GetLogs: got %q err=%v", logs, err)
	}
}

func TestImageUpdatesEndpoints(t *testing.T) {
	tmp := t.TempDir()
	mb := newMockBackend(tmp)
	srv := NewServer(mb, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := NewClientWithToken(mb.cfg, ts.URL, srv.Token())

	info, err := client.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate(false): %v", err)
	}
	if !info.Available || info.LatestName != "omarchy-cloud-2026.12.28.559" || info.SizeBytes != 2575237120 {
		t.Fatalf("unexpected update info: %+v", info)
	}
	if mb.updateRefreshCnt != 0 {
		t.Fatalf("expected refresh count 0, got %d", mb.updateRefreshCnt)
	}

	if _, err := client.CheckImageUpdate(true); err != nil {
		t.Fatalf("CheckImageUpdate(true): %v", err)
	}
	if mb.updateRefreshCnt != 1 {
		t.Fatalf("expected refresh count 1 after ?refresh=1, got %d", mb.updateRefreshCnt)
	}

	job, err := client.StartImageUpdate()
	if err != nil {
		t.Fatalf("StartImageUpdate: %v", err)
	}
	if job.Name != "omarchy-cloud-2026.12.28.559" || job.ID == "" {
		t.Fatalf("unexpected StartImageUpdate job: %+v", job)
	}
}
