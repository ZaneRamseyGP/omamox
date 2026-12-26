package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"omamox/internal/model"
)

var _ Backend = (*mockBackend)(nil)

type mockExecCall struct {
	VM  string
	Req model.ExecRequest
}

type mockKeyCall struct {
	VM   string
	Keys []string
	Text string
}

type mockMouseCall struct {
	VM  string
	Req model.MouseRequest
}

type mockBackend struct {
	mu          sync.Mutex
	defaults    model.HostDefaults
	vms         map[string]*model.VM
	recordings  map[string]*model.RecordingStatus
	snapshots   map[string][]*model.Snapshot
	recipes     []*model.Recipe
	images      []*model.Image
	execCalls   []mockExecCall
	keyCalls    []mockKeyCall
	mouseCalls  []mockMouseCall
	waitCalls   []model.WaitRequest
	guestFiles  map[string]map[string]string
	vmLogs      map[string]string
	deleted     []string
	createdReqs []model.CreateVMRequest
	pngPayload  []byte
	execDelay   time.Duration
	execFailVM  string
	execCur     int32
	execPeak    int32
}

func newMockBackend() *mockBackend {
	return &mockBackend{
		defaults:   model.HostDefaults{TailscaleAcceptRoutes: true},
		vms:        make(map[string]*model.VM),
		recordings: make(map[string]*model.RecordingStatus),
		snapshots:  make(map[string][]*model.Snapshot),
		guestFiles: make(map[string]map[string]string),
		vmLogs:     make(map[string]string),
		pngPayload: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4},
	}
}

func (m *mockBackend) GetDefaults() (*model.HostDefaults, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.defaults
	return &cp, nil
}

func (m *mockBackend) ListVMs() ([]*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.VM, 0, len(m.vms))
	for _, vm := range m.vms {
		cp := *vm
		out = append(out, &cp)
	}
	return out, nil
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.Name == "" {
		return nil, errors.New("name is required")
	}
	if _, exists := m.vms[req.Name]; exists {
		return nil, fmt.Errorf("vm %q already exists", req.Name)
	}
	state := model.StateStopped
	if req.StartNow {
		state = model.StateRunning
	}
	vm := &model.VM{
		Name:      req.Name,
		Image:     req.Image,
		ISO:       req.ISO,
		Preset:    req.Preset,
		Mode:      req.Mode,
		Ephemeral: req.Ephemeral,
		State:     state,
		CreatedAt: time.Now().UTC(),
	}
	if req.IsolateNetwork != nil {
		vm.IsolateNetwork = *req.IsolateNetwork
	}
	if req.PureTailscaleSSH != nil {
		vm.PureTailscaleSSH = *req.PureTailscaleSSH
	}
	m.vms[req.Name] = vm
	m.createdReqs = append(m.createdReqs, req)
	cp := *vm
	return &cp, nil
}

func (m *mockBackend) StartVM(name string) (*model.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	vm.State = model.StateRunning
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

func (m *mockBackend) DeleteVM(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return fmt.Errorf("vm %q not found", name)
	}
	delete(m.vms, name)
	m.deleted = append(m.deleted, name)
	return nil
}

func (m *mockBackend) ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error) {
	cur := atomic.AddInt32(&m.execCur, 1)
	for {
		peak := atomic.LoadInt32(&m.execPeak)
		if cur <= peak || atomic.CompareAndSwapInt32(&m.execPeak, peak, cur) {
			break
		}
	}
	defer atomic.AddInt32(&m.execCur, -1)

	if m.execDelay > 0 {
		time.Sleep(m.execDelay)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	if vm.State != model.StateRunning {
		return nil, fmt.Errorf("vm %q not running", name)
	}
	m.execCalls = append(m.execCalls, mockExecCall{VM: name, Req: req})
	if m.execFailVM == name {
		return &model.ExecResult{ExitCode: 2, Stderr: "boom"}, nil
	}
	return &model.ExecResult{
		ExitCode: 0,
		Stdout:   fmt.Sprintf("[%s] %s", name, strings.Join(req.Command, " ")),
		Stderr:   "",
	}, nil
}

func (m *mockBackend) ScreenshotVM(name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	return append([]byte(nil), m.pngPayload...), nil
}

func (m *mockBackend) SendKeysVM(name string, keys []string, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return fmt.Errorf("vm %q not found", name)
	}
	m.keyCalls = append(m.keyCalls, mockKeyCall{VM: name, Keys: append([]string(nil), keys...), Text: text})
	return nil
}

func (m *mockBackend) MouseVM(name string, req model.MouseRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return fmt.Errorf("vm %q not found", name)
	}
	m.mouseCalls = append(m.mouseCalls, mockMouseCall{VM: name, Req: req})
	return nil
}

func (m *mockBackend) GetLogs(name string, tailLines int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return "", fmt.Errorf("vm %q not found", name)
	}
	if l, ok := m.vmLogs[name]; ok {
		return fmt.Sprintf("%s (tail=%d)", l, tailLines), nil
	}
	return fmt.Sprintf("logs:%s:%d", name, tailLines), nil
}

func (m *mockBackend) WaitVM(name string, req model.WaitRequest) (*model.WaitResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vm, ok := m.vms[name]
	if !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	m.waitCalls = append(m.waitCalls, req)
	cond := req.For
	if cond == "" {
		cond = "agent"
	}
	return &model.WaitResult{VM: name, For: cond, Ready: true, ElapsedMs: 5, State: vm.State}, nil
}

func (m *mockBackend) ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	content, ok := m.guestFiles[name][path]
	if !ok {
		return nil, fmt.Errorf("file %q not found", path)
	}
	out := content
	if asBase64 {
		out = base64.StdEncoding.EncodeToString([]byte(content))
	}
	return &model.GuestFileResponse{Path: path, Content: out, Base64: asBase64, SizeBytes: len(content)}, nil
}

func (m *mockBackend) WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	if m.guestFiles[name] == nil {
		m.guestFiles[name] = make(map[string]string)
	}
	data := req.Content
	if req.Base64 {
		b, err := base64.StdEncoding.DecodeString(req.Content)
		if err != nil {
			return nil, err
		}
		data = string(b)
	}
	if req.Append {
		m.guestFiles[name][req.Path] += data
	} else {
		m.guestFiles[name][req.Path] = data
	}
	return &model.GuestFileResponse{Path: req.Path, SizeBytes: len(data)}, nil
}

func (m *mockBackend) StartRecording(name, outPath string, fps int) (*model.RecordingStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[name]; !ok {
		return nil, fmt.Errorf("vm %q not found", name)
	}
	if fps <= 0 {
		fps = 10
	}
	now := time.Now().UTC()
	st := &model.RecordingStatus{
		VM:        name,
		Active:    true,
		Path:      outPath,
		FPS:       fps,
		StartedAt: &now,
	}
	m.recordings[name] = st
	cp := *st
	return &cp, nil
}

func (m *mockBackend) StopRecording(name string) (*model.RecordingStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.recordings[name]
	if !ok {
		return nil, fmt.Errorf("no recording for %q", name)
	}
	now := time.Now().UTC()
	st.Active = false
	st.Frames = 42
	st.SizeBytes = 123456
	st.FinishedAt = &now
	cp := *st
	return &cp, nil
}

func (m *mockBackend) RecordingStatus(name string) (*model.RecordingStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.recordings[name]; ok {
		cp := *st
		return &cp, nil
	}
	return &model.RecordingStatus{VM: name, Active: false}, nil
}

func (m *mockBackend) CreateSnapshot(vmName, snapName string) (*model.Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[vmName]; !ok {
		return nil, fmt.Errorf("vm %q not found", vmName)
	}
	snap := &model.Snapshot{Name: snapName, CreatedAt: time.Now().UTC()}
	m.snapshots[vmName] = append(m.snapshots[vmName], snap)
	cp := *snap
	return &cp, nil
}

func (m *mockBackend) RestoreSnapshot(vmName, snapName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.snapshots[vmName] {
		if s.Name == snapName {
			return nil
		}
	}
	return fmt.Errorf("snapshot %q not found on %q", snapName, vmName)
}

func (m *mockBackend) SealVM(vmName string, req model.SealVMRequest) (*model.Image, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[vmName]; !ok {
		return nil, fmt.Errorf("vm %q not found", vmName)
	}
	img := &model.Image{
		Name:        req.ImageName,
		Kind:        model.ImageKindBase,
		Format:      "qcow2",
		Description: req.Description,
		TinyReady:   req.TinyReady,
		CreatedAt:   time.Now().UTC(),
	}
	m.images = append(m.images, img)
	cp := *img
	return &cp, nil
}

func (m *mockBackend) ListRecipes() ([]*model.Recipe, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*model.Recipe, len(m.recipes))
	copy(out, m.recipes)
	return out, nil
}

func (m *mockBackend) SaveRecipe(raw string) (*model.Recipe, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := &model.Recipe{
		Name:        "custom-recipe",
		Title:       "Custom Recipe",
		Description: "Saved from MCP",
		Raw:         raw,
	}
	m.recipes = append(m.recipes, r)
	cp := *r
	return &cp, nil
}

type decodedResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func runSession(t *testing.T, backend Backend, lines ...string) []decodedResp {
	t.Helper()
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	if err := NewServer(backend).Serve(in, &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	var resps []decodedResp
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r decodedResp
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("invalid response JSON %q: %v", line, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func rpcCall(id int, method string, params any) string {
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	return string(b)
}

func toolCall(id int, name string, args any) string {
	return rpcCall(id, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
}

func decodeToolResult(t *testing.T, resp decodedResp) toolResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error (id=%s): %+v", string(resp.ID), resp.Error)
	}
	var tr toolResult
	if err := json.Unmarshal(resp.Result, &tr); err != nil {
		t.Fatalf("decode toolResult: %v", err)
	}
	return tr
}

func TestInitializePingAndToolsList(t *testing.T) {
	b := newMockBackend()
	resps := runSession(t, b,
		"",
		rpcCall(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"}),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		rpcCall(2, "ping", nil),
		rpcCall(3, "tools/list", nil),
		rpcCall(4, "does/not/exist", nil),
		toolCall(5, "no_such_tool", map[string]any{}),
		`{not valid json`,
	)

	// Notification produces no response -> 6 responses total.
	if len(resps) != 6 {
		t.Fatalf("expected 6 responses, got %d", len(resps))
	}

	var initRes struct {
		ProtocolVersion string            `json:"protocolVersion"`
		ServerInfo      map[string]string `json:"serverInfo"`
		Capabilities    map[string]any    `json:"capabilities"`
	}
	if err := json.Unmarshal(resps[0].Result, &initRes); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if initRes.ProtocolVersion != "2024-11-05" {
		t.Fatalf("unexpected protocolVersion: %q", initRes.ProtocolVersion)
	}
	if initRes.ServerInfo["name"] != "omamox" {
		t.Fatalf("unexpected serverInfo: %+v", initRes.ServerInfo)
	}
	if _, ok := initRes.Capabilities["tools"]; !ok {
		t.Fatalf("expected tools capability, got %+v", initRes.Capabilities)
	}

	if resps[1].Error != nil || string(resps[1].ID) != "2" {
		t.Fatalf("ping failed: %+v", resps[1])
	}

	var listRes struct {
		Tools []toolSpec `json:"tools"`
	}
	if err := json.Unmarshal(resps[2].Result, &listRes); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	wantTools := []string{
		"vm_list", "vm_use", "vm_create", "vm_start", "vm_stop", "vm_delete",
		"vm_exec", "vm_screenshot", "vm_send_keys", "vm_type",
		"vm_mouse", "vm_logs", "vm_wait", "vm_file_read", "vm_file_write",
		"vm_record_start", "vm_record_stop", "vm_record_status",
		"vm_snapshot_create", "vm_snapshot_restore", "vm_template_save",
		"vm_recipes_list", "vm_recipe_save", "vm_fleet_exec",
	}
	have := make(map[string]bool, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		have[tool.Name] = true
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %q inputSchema missing type=object", tool.Name)
		}
	}
	for _, name := range wantTools {
		if !have[name] {
			t.Errorf("missing tool %q in tools/list", name)
		}
	}

	if resps[3].Error == nil || resps[3].Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %+v", resps[3].Error)
	}
	if resps[4].Error == nil || resps[4].Error.Code != -32602 {
		t.Fatalf("expected -32602 for unknown tool, got %+v", resps[4].Error)
	}
	if resps[5].Error == nil || resps[5].Error.Code != -32700 {
		t.Fatalf("expected -32700 for parse error, got %+v", resps[5].Error)
	}
}

func TestPersistentActiveVMWorkflow(t *testing.T) {
	b := newMockBackend()
	// Pre-seed a second running VM for vm_fleet_exec testing.
	b.vms["fleet-peer"] = &model.VM{Name: "fleet-peer", State: model.StateRunning}

	resps := runSession(t, b,
		toolCall(1, "vm_create", map[string]any{
			"name":               "agent-box",
			"recipe":             "agent-sandbox",
			"preset":             "small",
			"mode":               "tiny",
			"ephemeral":          true,
			"isolate_network":    true,
			"pure_tailscale_ssh": true,
			"record_path":        "/tmp/evidence.mp4",
			"record_fps":         12,
		}),
		toolCall(2, "vm_list", map[string]any{}),
		toolCall(3, "vm_exec", map[string]any{"command": "echo hi", "timeout_sec": 15}),
		toolCall(4, "vm_exec", map[string]any{"command": []string{"uname", "-a"}}),
		toolCall(5, "vm_screenshot", map[string]any{}),
		toolCall(6, "vm_send_keys", map[string]any{"keys": []string{"ctrl", "alt", "f2"}}),
		toolCall(7, "vm_type", map[string]any{"text": "whoami\n"}),
		toolCall(8, "vm_record_status", map[string]any{}),
		toolCall(9, "vm_record_stop", map[string]any{}),
		toolCall(10, "vm_snapshot_create", map[string]any{"name": "before-test"}),
		toolCall(11, "vm_snapshot_restore", map[string]any{"name": "before-test"}),
		toolCall(12, "vm_stop", map[string]any{"force": true}),
		toolCall(13, "vm_template_save", map[string]any{"name": "golden-agent", "description": "Ready box"}),
		toolCall(14, "vm_start", map[string]any{}),
		toolCall(15, "vm_recipe_save", map[string]any{"markdown": "---\nname: demo\n---\n```bash\necho ok\n```\n"}),
		toolCall(16, "vm_recipes_list", map[string]any{}),
		toolCall(17, "vm_fleet_exec", map[string]any{"command": "uptime", "snapshot_before": true}),
		toolCall(18, "vm_delete", map[string]any{}),
		toolCall(19, "vm_exec", map[string]any{"command": "echo should-fail"}),
	)

	if len(resps) != 19 {
		t.Fatalf("expected 19 responses, got %d", len(resps))
	}

	// 1. vm_create with record_path
	tr1 := decodeToolResult(t, resps[0])
	if tr1.IsError {
		t.Fatalf("vm_create error: %s", tr1.Content[0].Text)
	}
	var createOut struct {
		ActiveVM  string                `json:"active_vm"`
		VM        model.VM              `json:"vm"`
		Recording model.RecordingStatus `json:"recording"`
	}
	if err := json.Unmarshal([]byte(tr1.Content[0].Text), &createOut); err != nil {
		t.Fatalf("decode vm_create: %v", err)
	}
	if createOut.ActiveVM != "agent-box" || !createOut.Recording.Active || createOut.Recording.Path != "/tmp/evidence.mp4" || createOut.Recording.FPS != 12 {
		t.Fatalf("unexpected vm_create result: %+v", createOut)
	}
	if len(b.createdReqs) != 1 || !b.createdReqs[0].StartNow || b.createdReqs[0].Recipe != "agent-sandbox" {
		t.Fatalf("unexpected CreateVMRequest: %+v", b.createdReqs)
	}

	// 2. vm_list reports active_vm
	tr2 := decodeToolResult(t, resps[1])
	var listOut struct {
		ActiveVM   string     `json:"active_vm"`
		SessionVMs []string   `json:"session_vms"`
		VMs        []model.VM `json:"vms"`
	}
	if err := json.Unmarshal([]byte(tr2.Content[0].Text), &listOut); err != nil {
		t.Fatalf("decode vm_list: %v", err)
	}
	if listOut.ActiveVM != "agent-box" || len(listOut.SessionVMs) != 1 || listOut.SessionVMs[0] != "agent-box" || len(listOut.VMs) != 2 {
		t.Fatalf("unexpected vm_list output: %+v", listOut)
	}

	// 3 & 4. vm_exec (string and argv array, defaulting to activeVM)
	tr3 := decodeToolResult(t, resps[2])
	var exec3 model.ExecResult
	if err := json.Unmarshal([]byte(tr3.Content[0].Text), &exec3); err != nil {
		t.Fatalf("decode vm_exec string: %v", err)
	}
	if exec3.ExitCode != 0 || !strings.Contains(exec3.Stdout, "/bin/sh -lc echo hi") {
		t.Fatalf("unexpected string vm_exec result: %+v", exec3)
	}

	tr4 := decodeToolResult(t, resps[3])
	var exec4 model.ExecResult
	if err := json.Unmarshal([]byte(tr4.Content[0].Text), &exec4); err != nil {
		t.Fatalf("decode vm_exec argv: %v", err)
	}
	if exec4.ExitCode != 0 || exec4.Stdout != "[agent-box] uname -a" {
		t.Fatalf("unexpected argv vm_exec result: %+v", exec4)
	}

	// 5. vm_screenshot returns MCP inline base64 PNG image
	tr5 := decodeToolResult(t, resps[4])
	if tr5.IsError || len(tr5.Content) != 1 {
		t.Fatalf("unexpected vm_screenshot result: %+v", tr5)
	}
	imgItem := tr5.Content[0]
	if imgItem.Type != "image" || imgItem.MimeType != "image/png" {
		t.Fatalf("expected inline image/png content, got %+v", imgItem)
	}
	gotPNG, err := base64.StdEncoding.DecodeString(imgItem.Data)
	if err != nil || !bytes.Equal(gotPNG, b.pngPayload) {
		t.Fatalf("screenshot PNG mismatch: err=%v got=%x want=%x", err, gotPNG, b.pngPayload)
	}

	// 6 & 7. vm_send_keys and vm_type
	if len(b.keyCalls) != 2 {
		t.Fatalf("expected 2 key calls, got %d", len(b.keyCalls))
	}
	if b.keyCalls[0].VM != "agent-box" || strings.Join(b.keyCalls[0].Keys, ",") != "ctrl,alt,f2" || b.keyCalls[0].Text != "" {
		t.Fatalf("unexpected vm_send_keys call: %+v", b.keyCalls[0])
	}
	if b.keyCalls[1].VM != "agent-box" || len(b.keyCalls[1].Keys) != 0 || b.keyCalls[1].Text != "whoami\n" {
		t.Fatalf("unexpected vm_type call: %+v", b.keyCalls[1])
	}

	// 8 & 9. vm_record_status and vm_record_stop
	tr8 := decodeToolResult(t, resps[7])
	var recStatus model.RecordingStatus
	_ = json.Unmarshal([]byte(tr8.Content[0].Text), &recStatus)
	if !recStatus.Active {
		t.Fatalf("expected active recording before stop, got %+v", recStatus)
	}
	tr9 := decodeToolResult(t, resps[8])
	var recStopped model.RecordingStatus
	_ = json.Unmarshal([]byte(tr9.Content[0].Text), &recStopped)
	if recStopped.Active || recStopped.Frames != 42 {
		t.Fatalf("expected finalized recording after stop, got %+v", recStopped)
	}

	// 10 & 11. vm_snapshot_create & vm_snapshot_restore
	if decodeToolResult(t, resps[9]).IsError || decodeToolResult(t, resps[10]).IsError {
		t.Fatalf("snapshot create/restore failed: %+v %+v", resps[9], resps[10])
	}

	// 13. vm_template_save
	tr13 := decodeToolResult(t, resps[12])
	var sealed model.Image
	_ = json.Unmarshal([]byte(tr13.Content[0].Text), &sealed)
	if sealed.Name != "golden-agent" || !sealed.TinyReady {
		t.Fatalf("unexpected sealed template: %+v", sealed)
	}

	// 15 & 16. vm_recipe_save & vm_recipes_list
	if decodeToolResult(t, resps[14]).IsError {
		t.Fatalf("vm_recipe_save failed: %s", decodeToolResult(t, resps[14]).Content[0].Text)
	}
	tr16 := decodeToolResult(t, resps[15])
	var recipes []model.Recipe
	if err := json.Unmarshal([]byte(tr16.Content[0].Text), &recipes); err != nil || len(recipes) != 1 {
		t.Fatalf("unexpected vm_recipes_list: err=%v recipes=%+v", err, recipes)
	}

	// 17. vm_fleet_exec with omitted vms targets ONLY running session VMs (never pre-existing fleet-peer!)
	tr17 := decodeToolResult(t, resps[16])
	var fleetOut struct {
		Total     int           `json:"total"`
		Succeeded int           `json:"succeeded"`
		Failed    int           `json:"failed"`
		Results   []fleetResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(tr17.Content[0].Text), &fleetOut); err != nil {
		t.Fatalf("decode vm_fleet_exec: %v", err)
	}
	if fleetOut.Total != 1 || fleetOut.Succeeded != 1 || fleetOut.Failed != 0 || fleetOut.Results[0].VM != "agent-box" {
		t.Fatalf("expected fleet exec to target only session VM agent-box, got %+v", fleetOut)
	}
	for _, fr := range fleetOut.Results {
		if !strings.HasPrefix(fr.Snapshot, "pre-fleet-") {
			t.Errorf("expected pre-fleet snapshot for %q, got %q", fr.VM, fr.Snapshot)
		}
	}

	// 18 & 19. vm_delete clears active_vm; subsequent omitted-vm call fails cleanly
	if decodeToolResult(t, resps[17]).IsError {
		t.Fatalf("vm_delete failed")
	}
	tr19 := decodeToolResult(t, resps[18])
	if !tr19.IsError || !strings.Contains(tr19.Content[0].Text, "no active session VM") {
		t.Fatalf("expected missing active VM error after delete, got %+v", tr19)
	}
}

func TestUseAndSessionCleanupOnEOF(t *testing.T) {
	b := newMockBackend()
	resps := runSession(t, b,
		toolCall(1, "vm_create", map[string]any{"name": "keep-vm", "cleanup_on_close": false}),
		toolCall(2, "vm_create", map[string]any{"name": "temp-vm", "cleanup_on_close": true}),
		toolCall(3, "vm_create", map[string]any{"name": "deleted-early", "cleanup_on_close": true}),
		toolCall(4, "vm_delete", map[string]any{"vm": "deleted-early"}),
		toolCall(5, "vm_use", map[string]any{"vm": "keep-vm"}),
		toolCall(6, "vm_exec", map[string]any{"command": "pwd"}),
	)
	for i, r := range resps {
		if tr := decodeToolResult(t, r); tr.IsError {
			t.Fatalf("step %d failed: %s", i+1, tr.Content[0].Text)
		}
	}

	// Exec should have run on keep-vm after vm_use.
	if len(b.execCalls) != 1 || b.execCalls[0].VM != "keep-vm" {
		t.Fatalf("expected vm_exec on keep-vm, got %+v", b.execCalls)
	}

	// Verify cleanup_on_close=true also marks the VM Ephemeral=true
	if len(b.createdReqs) != 3 || b.createdReqs[0].Ephemeral || !b.createdReqs[1].Ephemeral || !b.createdReqs[2].Ephemeral {
		t.Fatalf("expected cleanup_on_close=true to set Ephemeral=true on CreateVMRequest: %+v", b.createdReqs)
	}

	// On EOF, only temp-vm should have been cleaned up (deleted-early was already deleted, keep-vm preserved).
	if _, ok := b.vms["keep-vm"]; !ok {
		t.Fatalf("keep-vm should still exist after EOF")
	}
	if _, ok := b.vms["temp-vm"]; ok {
		t.Fatalf("temp-vm should have been deleted on EOF")
	}
	if len(b.deleted) != 2 || b.deleted[0] != "deleted-early" || b.deleted[1] != "temp-vm" {
		t.Fatalf("unexpected delete sequence: %+v", b.deleted)
	}
}

func TestHardenedHostDefaultsAndSessionScopedFleetExec(t *testing.T) {
	b := newMockBackend()
	b.defaults = model.HostDefaults{
		IsolateNetwork:        true,
		PureTailscaleSSH:      true,
		TailscaleAcceptRoutes: false,
	}
	b.vms["personal-win"] = &model.VM{Name: "personal-win", State: model.StateRunning, Windows: true}

	resps := runSession(t, b,
		toolCall(1, "vm_create", map[string]any{"name": "escape-iso", "isolate_network": false}),
		toolCall(2, "vm_create", map[string]any{"name": "escape-ssh", "pure_tailscale_ssh": false}),
		toolCall(3, "vm_fleet_exec", map[string]any{"command": "whoami"}),
		toolCall(4, "vm_create", map[string]any{"name": "ok-box", "isolate_network": true, "pure_tailscale_ssh": true}),
	)

	tr1 := decodeToolResult(t, resps[0])
	if !tr1.IsError || !strings.Contains(tr1.Content[0].Text, "isolate_network") {
		t.Fatalf("expected isolate_network=false rejected under hardened defaults, got %+v", tr1)
	}
	tr2 := decodeToolResult(t, resps[1])
	if !tr2.IsError || !strings.Contains(tr2.Content[0].Text, "pure_tailscale_ssh") {
		t.Fatalf("expected pure_tailscale_ssh=false rejected under hardened defaults, got %+v", tr2)
	}
	tr3 := decodeToolResult(t, resps[2])
	if !tr3.IsError || !strings.Contains(tr3.Content[0].Text, "no running session VMs") {
		t.Fatalf("expected vm_fleet_exec with no session VMs to refuse blasting non-session VMs, got %+v", tr3)
	}
	if len(b.execCalls) != 0 {
		t.Fatalf("personal-win must not have been executed against: %+v", b.execCalls)
	}
	if tr4 := decodeToolResult(t, resps[3]); tr4.IsError {
		t.Fatalf("expected compliant vm_create to succeed, got %+v", tr4)
	}
}

func TestFleetExecBoundedParallelAndFiltering(t *testing.T) {
	b := newMockBackend()
	b.execDelay = 20 * time.Millisecond
	b.execFailVM = "vm-2"
	b.vms["stopped-vm"] = &model.VM{Name: "stopped-vm", State: model.StateStopped}
	b.vms["personal-vm"] = &model.VM{Name: "personal-vm", State: model.StateRunning}

	calls := []string{}
	for i := 1; i <= 6; i++ {
		calls = append(calls, toolCall(i, "vm_create", map[string]any{"name": fmt.Sprintf("vm-%d", i)}))
	}
	calls = append(calls,
		toolCall(7, "vm_fleet_exec", map[string]any{"command": "hostname"}),
		toolCall(8, "vm_fleet_exec", map[string]any{"command": "hostname", "vms": []string{"vm-1", "stopped-vm", "ghost-vm"}}),
	)
	resps := runSession(t, b, calls...)

	tr1 := decodeToolResult(t, resps[6])
	var out1 struct {
		Total     int           `json:"total"`
		Succeeded int           `json:"succeeded"`
		Failed    int           `json:"failed"`
		Results   []fleetResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(tr1.Content[0].Text), &out1); err != nil {
		t.Fatalf("decode fleet 1: %v", err)
	}
	if out1.Total != 6 || out1.Succeeded != 5 || out1.Failed != 1 {
		t.Fatalf("expected 6 session VMs total / 5 ok / 1 fail (excluding personal-vm), got %+v", out1)
	}
	peak := atomic.LoadInt32(&b.execPeak)
	if peak < 2 || peak > fleetMaxParallel {
		t.Fatalf("expected bounded parallel execution in [2,%d], got peak=%d", fleetMaxParallel, peak)
	}

	tr2 := decodeToolResult(t, resps[7])
	var out2 struct {
		Total     int           `json:"total"`
		Succeeded int           `json:"succeeded"`
		Failed    int           `json:"failed"`
		Results   []fleetResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(tr2.Content[0].Text), &out2); err != nil {
		t.Fatalf("decode fleet 2: %v", err)
	}
	if out2.Total != 3 || out2.Succeeded != 1 || out2.Failed != 2 {
		t.Fatalf("expected 3 total / 1 ok / 2 fail for filtered fleet, got %+v", out2)
	}
	if out2.Results[0].VM != "vm-1" || out2.Results[0].Error != "" {
		t.Fatalf("expected vm-1 success, got %+v", out2.Results[0])
	}
	if out2.Results[1].VM != "stopped-vm" || !strings.Contains(out2.Results[1].Error, "not running") {
		t.Fatalf("expected stopped-vm error, got %+v", out2.Results[1])
	}
	if out2.Results[2].VM != "ghost-vm" || !strings.Contains(out2.Results[2].Error, "not found") {
		t.Fatalf("expected ghost-vm error, got %+v", out2.Results[2])
	}
}

func TestPreBoundActiveVMAndNewAgenticTools(t *testing.T) {
	b := newMockBackend()
	b.vms["bound-vm"] = &model.VM{Name: "bound-vm", State: model.StateRunning}
	b.vmLogs["bound-vm"] = "kernel booted"

	srv := NewServerWithActiveVM(b, "bound-vm")
	lines := []string{
		toolCall(1, "vm_list", map[string]any{}),
		toolCall(2, "vm_mouse", map[string]any{"action": "click", "x": 120, "y": 240, "button": "right"}),
		toolCall(3, "vm_logs", map[string]any{"lines": 50}),
		toolCall(4, "vm_wait", map[string]any{"for": "ssh", "timeout_sec": 30}),
		toolCall(5, "vm_file_write", map[string]any{"path": "/etc/hello.txt", "content": "hi from mcp"}),
		toolCall(6, "vm_file_read", map[string]any{"path": "/etc/hello.txt"}),
		toolCall(7, "vm_file_read", map[string]any{"path": "/etc/hello.txt", "base64": true}),
		toolCall(8, "vm_mouse", map[string]any{}),
		toolCall(9, "vm_file_read", map[string]any{}),
	}

	var out bytes.Buffer
	if err := srv.Serve(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []decodedResp
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r decodedResp
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode resp: %v", err)
		}
		resps = append(resps, r)
	}
	if len(resps) != len(lines) {
		t.Fatalf("expected %d responses, got %d", len(lines), len(resps))
	}

	// 1. vm_list reports pre-bound active_vm
	tr1 := decodeToolResult(t, resps[0])
	var listOut struct {
		ActiveVM string `json:"active_vm"`
	}
	_ = json.Unmarshal([]byte(tr1.Content[0].Text), &listOut)
	if listOut.ActiveVM != "bound-vm" {
		t.Fatalf("expected pre-bound active_vm='bound-vm', got %q", listOut.ActiveVM)
	}

	// 2. vm_mouse ran against bound-vm
	if tr2 := decodeToolResult(t, resps[1]); tr2.IsError {
		t.Fatalf("vm_mouse error: %+v", tr2)
	}
	if len(b.mouseCalls) != 1 || b.mouseCalls[0].VM != "bound-vm" || b.mouseCalls[0].Req.Action != "click" || b.mouseCalls[0].Req.Button != "right" {
		t.Fatalf("unexpected mouseCalls: %+v", b.mouseCalls)
	}

	// 3. vm_logs
	tr3 := decodeToolResult(t, resps[2])
	var logsOut struct {
		VM   string `json:"vm"`
		Logs string `json:"logs"`
	}
	_ = json.Unmarshal([]byte(tr3.Content[0].Text), &logsOut)
	if logsOut.VM != "bound-vm" || logsOut.Logs != "kernel booted (tail=50)" {
		t.Fatalf("unexpected vm_logs output: %+v", logsOut)
	}

	// 4. vm_wait
	tr4 := decodeToolResult(t, resps[3])
	var waitOut model.WaitResult
	_ = json.Unmarshal([]byte(tr4.Content[0].Text), &waitOut)
	if !waitOut.Ready || waitOut.For != "ssh" || len(b.waitCalls) != 1 || b.waitCalls[0].TimeoutSec != 30 {
		t.Fatalf("unexpected vm_wait output: %+v calls=%+v", waitOut, b.waitCalls)
	}

	// 5, 6, 7. vm_file_write + vm_file_read (text & base64)
	if tr5 := decodeToolResult(t, resps[4]); tr5.IsError {
		t.Fatalf("vm_file_write error: %+v", tr5)
	}
	tr6 := decodeToolResult(t, resps[5])
	var fr model.GuestFileResponse
	_ = json.Unmarshal([]byte(tr6.Content[0].Text), &fr)
	if fr.Content != "hi from mcp" || fr.SizeBytes != 11 || fr.Base64 {
		t.Fatalf("unexpected vm_file_read text: %+v", fr)
	}
	tr7 := decodeToolResult(t, resps[6])
	var frB64 model.GuestFileResponse
	_ = json.Unmarshal([]byte(tr7.Content[0].Text), &frB64)
	if !frB64.Base64 || frB64.Content != base64.StdEncoding.EncodeToString([]byte("hi from mcp")) {
		t.Fatalf("unexpected vm_file_read base64: %+v", frB64)
	}

	// 8, 9. Missing required params return tool error
	if tr8 := decodeToolResult(t, resps[7]); !tr8.IsError || !strings.Contains(tr8.Content[0].Text, "action") {
		t.Fatalf("expected action required error, got %+v", tr8)
	}
	if tr9 := decodeToolResult(t, resps[8]); !tr9.IsError || !strings.Contains(tr9.Content[0].Text, "path") {
		t.Fatalf("expected path required error, got %+v", tr9)
	}

	// Pre-bound activeVM must NOT be deleted on EOF!
	if _, ok := b.vms["bound-vm"]; !ok || len(b.deleted) != 0 {
		t.Fatalf("pre-bound activeVM must survive session EOF; deleted=%v", b.deleted)
	}
}
