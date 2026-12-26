package mcp

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"omamox/internal/model"
)

const (
	protocolVersion  = "2024-11-05"
	serverName       = "omamox"
	serverVersion    = "1.0.0"
	maxLineBytes     = 4 << 20
	fleetMaxParallel = 4
)

var errUnknownTool = errors.New("unknown tool")

// Backend defines the Omamox daemon client operations used by the MCP server.
type Backend interface {
	GetDefaults() (*model.HostDefaults, error)
	ListVMs() ([]*model.VM, error)
	GetVM(name string) (*model.VM, error)
	CreateVM(req model.CreateVMRequest) (*model.VM, error)
	StartVM(name string) (*model.VM, error)
	StopVM(name string, force bool) (*model.VM, error)
	DeleteVM(name string) error
	ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error)
	ScreenshotVM(name string) ([]byte, error)
	SendKeysVM(name string, keys []string, text string) error
	MouseVM(name string, req model.MouseRequest) error
	GetLogs(name string, tailLines int) (string, error)
	WaitVM(name string, req model.WaitRequest) (*model.WaitResult, error)
	ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error)
	WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error)
	StartRecording(name, outPath string, fps int) (*model.RecordingStatus, error)
	StopRecording(name string) (*model.RecordingStatus, error)
	RecordingStatus(name string) (*model.RecordingStatus, error)
	CreateSnapshot(vmName, snapName string) (*model.Snapshot, error)
	RestoreSnapshot(vmName, snapName string) error
	SealVM(vmName string, req model.SealVMRequest) (*model.Image, error)
	ListRecipes() ([]*model.Recipe, error)
	SaveRecipe(raw string) (*model.Recipe, error)
}

// Server serves newline-delimited JSON-RPC 2.0 MCP requests over stdio.
type Server struct {
	backend    Backend
	mu         sync.Mutex
	activeVM   string
	sessionVMs map[string]bool // vm name -> delete on EOF
}

// NewServer creates an MCP server backed by the given Omamox backend.
func NewServer(backend Backend) *Server {
	return &Server{backend: backend, sessionVMs: make(map[string]bool)}
}

// NewServerWithActiveVM creates an MCP server with an initial active session VM pre-bound.
func NewServerWithActiveVM(backend Backend, activeVM string) *Server {
	s := NewServer(backend)
	s.SetActiveVM(activeVM)
	return s
}

// SetActiveVM sets the active session VM used as default by VM-scoped MCP tools.
func (s *Server) SetActiveVM(name string) {
	s.mu.Lock()
	s.activeVM = strings.TrimSpace(name)
	s.mu.Unlock()
}

// ServeStdio runs the MCP server over os.Stdin and os.Stdout, cleaning up any
// session-scoped VMs marked cleanup_on_close when stdin reaches EOF.
func ServeStdio(backend Backend) error {
	return NewServer(backend).Serve(os.Stdin, os.Stdout)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type contentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type toolResult struct {
	Content []contentItem `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type pngImage []byte

type toolArgs struct {
	VM               string          `json:"vm"`
	Name             string          `json:"name"`
	Image            string          `json:"image"`
	ISO              string          `json:"iso"`
	Recipe           string          `json:"recipe"`
	Preset           string          `json:"preset"`
	Mode             string          `json:"mode"`
	Ephemeral        bool            `json:"ephemeral"`
	IsolateNetwork   *bool           `json:"isolate_network"`
	PureTailscaleSSH *bool           `json:"pure_tailscale_ssh"`
	CloudInit        string          `json:"cloud_init"`
	RecordPath       string          `json:"record_path"`
	RecordFPS        int             `json:"record_fps"`
	CleanupOnClose   bool            `json:"cleanup_on_close"`
	StartNow         *bool           `json:"start_now"`
	Force            bool            `json:"force"`
	Command          json.RawMessage `json:"command"`
	TimeoutSec       int             `json:"timeout_sec"`
	Keys             []string        `json:"keys"`
	Text             string          `json:"text"`
	Action           string          `json:"action"`
	X                float64         `json:"x"`
	Y                float64         `json:"y"`
	ToX              float64         `json:"to_x"`
	ToY              float64         `json:"to_y"`
	Normalized       bool            `json:"normalized"`
	Button           string          `json:"button"`
	ScrollY          int             `json:"scroll_y"`
	Lines            int             `json:"lines"`
	For              string          `json:"for"`
	Path             string          `json:"path"`
	Content          string          `json:"content"`
	Base64           bool            `json:"base64"`
	Append           bool            `json:"append"`
	OutPath          string          `json:"out_path"`
	FPS              int             `json:"fps"`
	Description      string          `json:"description"`
	TinyReady        *bool           `json:"tiny_ready"`
	Markdown         string          `json:"markdown"`
	VMs              []string        `json:"vms"`
	SnapshotBefore   bool            `json:"snapshot_before"`
}

type fleetResult struct {
	VM       string `json:"vm"`
	Snapshot string `json:"snapshot,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Serve processes newline-delimited JSON-RPC 2.0 MCP requests from r and writes
// responses to w until EOF, then cleans up session VMs marked cleanup_on_close.
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	if s.backend == nil {
		return errors.New("mcp: backend is nil")
	}
	defer s.cleanupSessionVMs()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}
		if len(req.ID) == 0 || strings.HasPrefix(req.Method, "notifications/") {
			continue
		}
		if err := enc.Encode(s.handleRequest(req)); err != nil {
			return err
		}
	}
	return sc.Err()
}

func (s *Server) handleRequest(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": serverName, "version": serverVersion},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": allTools()}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tools/call params"}
			return resp
		}
		res, rpcErr := s.callTool(params.Name, params.Arguments)
		if rpcErr != nil {
			resp.Error = rpcErr
			return resp
		}
		resp.Result = res
	default:
		resp.Error = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
	return resp
}

func (s *Server) cleanupSessionVMs() {
	s.mu.Lock()
	var toDelete []string
	for name, cleanup := range s.sessionVMs {
		if cleanup {
			toDelete = append(toDelete, name)
		}
	}
	s.mu.Unlock()
	sort.Strings(toDelete)
	for _, name := range toDelete {
		_ = s.backend.DeleteVM(name)
	}
}

func (s *Server) resolveVM(explicit string) (string, error) {
	if name := strings.TrimSpace(explicit); name != "" {
		return name, nil
	}
	s.mu.Lock()
	active := s.activeVM
	s.mu.Unlock()
	if active == "" {
		return "", errors.New("vm is required (no active session VM; call vm_use or vm_create first)")
	}
	return active, nil
}

func parseCommand(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("command is required")
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || strings.TrimSpace(s) == "" {
			return nil, errors.New("command must be a non-empty string")
		}
		return []string{"/bin/sh", "-lc", s}, nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 || strings.TrimSpace(arr[0]) == "" {
		return nil, errors.New("command must be a non-empty string or string array")
	}
	return arr, nil
}

func boolDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func (s *Server) callTool(name string, rawArgs json.RawMessage) (toolResult, *rpcError) {
	var a toolArgs
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolResult{Content: []contentItem{{Type: "text", Text: err.Error()}}, IsError: true}, nil
		}
	}
	val, err := s.dispatchTool(name, a)
	if errors.Is(err, errUnknownTool) {
		return toolResult{}, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", name)}
	}
	if err != nil {
		return toolResult{Content: []contentItem{{Type: "text", Text: err.Error()}}, IsError: true}, nil
	}
	if img, ok := val.(pngImage); ok {
		return toolResult{Content: []contentItem{{
			Type:     "image",
			Data:     base64.StdEncoding.EncodeToString(img),
			MimeType: "image/png",
		}}}, nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return toolResult{Content: []contentItem{{Type: "text", Text: err.Error()}}, IsError: true}, nil
	}
	return toolResult{Content: []contentItem{{Type: "text", Text: string(b)}}}, nil
}

func (s *Server) dispatchTool(name string, a toolArgs) (any, error) {
	switch name {
	case "vm_list":
		vms, err := s.backend.ListVMs()
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		active := s.activeVM
		sessionVMs := make([]string, 0, len(s.sessionVMs))
		for k := range s.sessionVMs {
			sessionVMs = append(sessionVMs, k)
		}
		s.mu.Unlock()
		sort.Strings(sessionVMs)
		return map[string]any{"active_vm": active, "session_vms": sessionVMs, "vms": vms}, nil

	case "vm_use":
		target := strings.TrimSpace(a.VM)
		if target == "" {
			return nil, errors.New("vm is required")
		}
		vm, err := s.backend.GetVM(target)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.activeVM = vm.Name
		s.mu.Unlock()
		return map[string]any{"active_vm": vm.Name, "vm": vm}, nil

	case "vm_create":
		defs, err := s.backend.GetDefaults()
		if err != nil {
			return nil, fmt.Errorf("check host defaults: %w", err)
		}
		if defs != nil {
			if defs.IsolateNetwork && a.IsolateNetwork != nil && !*a.IsolateNetwork {
				return nil, errors.New("cannot set isolate_network=false when host defaults enforce network isolation")
			}
			if defs.PureTailscaleSSH && a.PureTailscaleSSH != nil && !*a.PureTailscaleSSH {
				return nil, errors.New("cannot set pure_tailscale_ssh=false when host defaults enforce pure Tailscale SSH")
			}
		}
		vm, err := s.backend.CreateVM(model.CreateVMRequest{
			Name:             strings.TrimSpace(a.Name),
			Image:            a.Image,
			ISO:              a.ISO,
			Recipe:           a.Recipe,
			Preset:           a.Preset,
			Mode:             a.Mode,
			Ephemeral:        a.Ephemeral || a.CleanupOnClose,
			IsolateNetwork:   a.IsolateNetwork,
			PureTailscaleSSH: a.PureTailscaleSSH,
			CloudInit:        a.CloudInit,
			StartNow:         boolDefault(a.StartNow, true),
		})
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.activeVM = vm.Name
		s.sessionVMs[vm.Name] = a.CleanupOnClose
		s.mu.Unlock()

		out := map[string]any{"vm": vm, "active_vm": vm.Name}
		if recPath := strings.TrimSpace(a.RecordPath); recPath != "" {
			rec, recErr := s.backend.StartRecording(vm.Name, recPath, a.RecordFPS)
			if recErr != nil {
				return nil, fmt.Errorf("vm %q created (set as active_vm), but recording failed: %w", vm.Name, recErr)
			}
			out["recording"] = rec
		}
		return out, nil

	case "vm_recipes_list":
		return s.backend.ListRecipes()

	case "vm_recipe_save":
		if strings.TrimSpace(a.Markdown) == "" {
			return nil, errors.New("markdown is required")
		}
		return s.backend.SaveRecipe(a.Markdown)

	case "vm_fleet_exec":
		return s.fleetExec(a)
	}

	// Remaining tools all operate on a target VM (explicit or activeVM).
	switch name {
	case "vm_start", "vm_stop", "vm_delete", "vm_exec", "vm_screenshot",
		"vm_send_keys", "vm_type", "vm_mouse", "vm_logs", "vm_wait",
		"vm_file_read", "vm_file_write",
		"vm_record_start", "vm_record_stop", "vm_record_status",
		"vm_snapshot_create", "vm_snapshot_restore", "vm_template_save":
	default:
		return nil, errUnknownTool
	}

	target, err := s.resolveVM(a.VM)
	if err != nil {
		return nil, err
	}

	switch name {
	case "vm_start":
		return s.backend.StartVM(target)
	case "vm_stop":
		return s.backend.StopVM(target, a.Force)
	case "vm_delete":
		if err := s.backend.DeleteVM(target); err != nil {
			return nil, err
		}
		s.mu.Lock()
		delete(s.sessionVMs, target)
		if s.activeVM == target {
			s.activeVM = ""
		}
		s.mu.Unlock()
		return map[string]any{"deleted": target}, nil
	case "vm_exec":
		cmd, err := parseCommand(a.Command)
		if err != nil {
			return nil, err
		}
		return s.backend.ExecVM(target, model.ExecRequest{Command: cmd, TimeoutSec: a.TimeoutSec})
	case "vm_screenshot":
		data, err := s.backend.ScreenshotVM(target)
		return pngImage(data), err
	case "vm_send_keys":
		if len(a.Keys) == 0 {
			return nil, errors.New("keys is required")
		}
		if err := s.backend.SendKeysVM(target, a.Keys, ""); err != nil {
			return nil, err
		}
		return map[string]any{"vm": target, "keys": a.Keys, "ok": true}, nil
	case "vm_type":
		if a.Text == "" {
			return nil, errors.New("text is required")
		}
		if err := s.backend.SendKeysVM(target, nil, a.Text); err != nil {
			return nil, err
		}
		return map[string]any{"vm": target, "typed_bytes": len(a.Text), "ok": true}, nil
	case "vm_mouse":
		action := strings.TrimSpace(a.Action)
		if action == "" {
			return nil, errors.New("action is required")
		}
		if err := s.backend.MouseVM(target, model.MouseRequest{
			Action:     action,
			X:          a.X,
			Y:          a.Y,
			ToX:        a.ToX,
			ToY:        a.ToY,
			Normalized: a.Normalized,
			Button:     a.Button,
			ScrollY:    a.ScrollY,
		}); err != nil {
			return nil, err
		}
		return map[string]any{"vm": target, "action": action, "ok": true}, nil
	case "vm_logs":
		lines := a.Lines
		if lines <= 0 {
			lines = 200
		}
		logs, err := s.backend.GetLogs(target, lines)
		if err != nil {
			return nil, err
		}
		return map[string]any{"vm": target, "logs": logs}, nil
	case "vm_wait":
		return s.backend.WaitVM(target, model.WaitRequest{
			For:        a.For,
			TimeoutSec: a.TimeoutSec,
		})
	case "vm_file_read":
		path := strings.TrimSpace(a.Path)
		if path == "" {
			return nil, errors.New("path is required")
		}
		return s.backend.ReadGuestFile(target, path, a.Base64)
	case "vm_file_write":
		path := strings.TrimSpace(a.Path)
		if path == "" {
			return nil, errors.New("path is required")
		}
		return s.backend.WriteGuestFile(target, model.GuestFileRequest{
			Path:    path,
			Content: a.Content,
			Base64:  a.Base64,
			Append:  a.Append,
		})
	case "vm_record_start":
		return s.backend.StartRecording(target, a.OutPath, a.FPS)
	case "vm_record_stop":
		return s.backend.StopRecording(target)
	case "vm_record_status":
		return s.backend.RecordingStatus(target)
	case "vm_snapshot_create":
		snapName := strings.TrimSpace(a.Name)
		if snapName == "" {
			return nil, errors.New("name is required")
		}
		return s.backend.CreateSnapshot(target, snapName)
	case "vm_snapshot_restore":
		snapName := strings.TrimSpace(a.Name)
		if snapName == "" {
			return nil, errors.New("name is required")
		}
		if err := s.backend.RestoreSnapshot(target, snapName); err != nil {
			return nil, err
		}
		return map[string]any{"vm": target, "snapshot": snapName, "restored": true}, nil
	case "vm_template_save":
		imgName := strings.TrimSpace(a.Name)
		if imgName == "" {
			return nil, errors.New("name is required")
		}
		return s.backend.SealVM(target, model.SealVMRequest{
			ImageName:   imgName,
			Description: a.Description,
			TinyReady:   boolDefault(a.TinyReady, true),
		})
	}
	return nil, errUnknownTool
}

func (s *Server) fleetExec(a toolArgs) (any, error) {
	cmd, err := parseCommand(a.Command)
	if err != nil {
		return nil, err
	}
	allVMs, err := s.backend.ListVMs()
	if err != nil {
		return nil, err
	}
	byName := make(map[string]*model.VM, len(allVMs))
	for _, vm := range allVMs {
		byName[vm.Name] = vm
	}

	var targets []string
	seen := make(map[string]bool)
	if len(a.VMs) == 0 {
		s.mu.Lock()
		sessionNames := make([]string, 0, len(s.sessionVMs))
		for name := range s.sessionVMs {
			sessionNames = append(sessionNames, name)
		}
		s.mu.Unlock()
		for _, name := range sessionNames {
			if vm, ok := byName[name]; ok && vm.State == model.StateRunning && !seen[name] {
				seen[name] = true
				targets = append(targets, name)
			}
		}
		sort.Strings(targets)
		if len(targets) == 0 {
			return nil, errors.New("no running session VMs; pass explicit vms or create a session VM with vm_create first")
		}
	} else {
		for _, name := range a.VMs {
			if name = strings.TrimSpace(name); name != "" && !seen[name] {
				seen[name] = true
				targets = append(targets, name)
			}
		}
	}

	results := make([]fleetResult, len(targets))
	snapName := ""
	if a.SnapshotBefore {
		snapName = "pre-fleet-" + time.Now().UTC().Format("20060102-150405")
	}

	sem := make(chan struct{}, fleetMaxParallel)
	var wg sync.WaitGroup
	for i, vmName := range targets {
		vm, ok := byName[vmName]
		if !ok {
			results[i] = fleetResult{VM: vmName, ExitCode: -1, Error: "vm not found"}
			continue
		}
		if vm.State != model.StateRunning {
			results[i] = fleetResult{VM: vmName, ExitCode: -1, Error: fmt.Sprintf("vm is %s, not running", vm.State)}
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, name string) {
			defer wg.Done()
			defer func() { <-sem }()

			r := fleetResult{VM: name}
			if snapName != "" {
				if _, err := s.backend.CreateSnapshot(name, snapName); err != nil {
					r.ExitCode, r.Error = -1, "snapshot failed: "+err.Error()
					results[idx] = r
					return
				}
				r.Snapshot = snapName
			}
			res, err := s.backend.ExecVM(name, model.ExecRequest{Command: cmd, TimeoutSec: a.TimeoutSec})
			if err != nil {
				r.ExitCode, r.Error = -1, err.Error()
			} else {
				r.ExitCode, r.Stdout, r.Stderr = res.ExitCode, res.Stdout, res.Stderr
			}
			results[idx] = r
		}(i, vmName)
	}
	wg.Wait()

	succeeded, failed := 0, 0
	for _, r := range results {
		if r.Error == "" && r.ExitCode == 0 {
			succeeded++
		} else {
			failed++
		}
	}
	return map[string]any{"total": len(results), "succeeded": succeeded, "failed": failed, "results": results}, nil
}

type props map[string]map[string]any

func tool(name, desc string, p props, required ...string) toolSpec {
	if p == nil {
		p = props{}
	}
	s := map[string]any{"type": "object", "properties": p}
	if len(required) > 0 {
		s["required"] = required
	}
	return toolSpec{Name: name, Description: desc, InputSchema: s}
}

func pStr(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func pBool(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
func pInt(desc string) map[string]any  { return map[string]any{"type": "integer", "description": desc} }
func pNum(desc string) map[string]any  { return map[string]any{"type": "number", "description": desc} }
func pArr(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func allTools() []toolSpec {
	vm := pStr("VM name (defaults to active session VM)")
	cmd := map[string]any{"description": "Shell command string or argv string array"}
	return []toolSpec{
		tool("vm_list", "List all Omamox VMs and report the current active session VM.", nil),
		tool("vm_use", "Set the active session VM used as default by subsequent VM tools.", props{"vm": pStr("VM name to select")}, "vm"),
		tool("vm_create", "Create and start a VM, set it as active_vm, and optionally start video recording.", props{
			"name": pStr("New VM name"), "image": pStr("Base template image"), "iso": pStr("Installer ISO image"),
			"recipe": pStr("Recipe name or raw Markdown"), "preset": pStr("Resource preset (nano, small, medium, large)"),
			"mode": pStr("VM mode (tiny or full)"), "ephemeral": pBool("Use ephemeral disk overlay"),
			"isolate_network": pBool("Isolate guest network from host LAN"), "pure_tailscale_ssh": pBool("Use Tailscale SSH only"),
			"cloud_init": pStr("Custom cloud-init YAML or shell script"), "record_path": pStr("Optional MP4 path to start recording"),
			"record_fps": pInt("Optional recording FPS (1-30)"), "cleanup_on_close": pBool("Delete VM when MCP session ends"),
			"start_now": pBool("Start VM immediately (default true)"),
		}, "name"),
		tool("vm_start", "Start a stopped VM.", props{"vm": vm}),
		tool("vm_stop", "Stop a running VM (graceful by default, or forced poweroff).", props{"vm": vm, "force": pBool("Force immediate poweroff")}),
		tool("vm_delete", "Delete a VM and remove its disk.", props{"vm": vm}),
		tool("vm_exec", "Run a command inside a running VM via QEMU Guest Agent.", props{"vm": vm, "command": cmd, "timeout_sec": pInt("Timeout in seconds")}, "command"),
		tool("vm_screenshot", "Capture the live VM framebuffer as an inline PNG image.", props{"vm": vm}),
		tool("vm_send_keys", "Send QKeyCode key chords to the VM console.", props{"vm": vm, "keys": pArr("QKeyCode tokens (e.g. [\"ret\"])")}, "keys"),
		tool("vm_type", "Type text into the VM console via QMP keystrokes.", props{"vm": vm, "text": pStr("Text to type")}, "text"),
		tool("vm_mouse", "Inject mouse input (click, double_click, move, down, up, scroll, drag) into a running VM via QMP usb-tablet.", props{
			"vm": vm, "action": pStr("Mouse action: click, double_click, move, down, up, scroll, or drag"),
			"x": pNum("X coordinate (pixels, or 0..1 when normalized=true)"), "y": pNum("Y coordinate (pixels, or 0..1 when normalized=true)"),
			"to_x": pNum("Destination X coordinate for drag"), "to_y": pNum("Destination Y coordinate for drag"),
			"normalized": pBool("Interpret coordinates in 0..1 normalized screen space"),
			"button":     pStr("Mouse button: left (default), middle, or right"),
			"scroll_y":   pInt("Vertical scroll notches (positive=up, negative=down)"),
		}, "action"),
		tool("vm_logs", "Read trailing lines of a VM's QEMU/serial log.", props{"vm": vm, "lines": pInt("Trailing line count (default 200, max 2000)")}),
		tool("vm_wait", "Wait until a VM is running, its QEMU Guest Agent responds, or SSH is ready.", props{
			"vm": vm, "for": pStr("Condition: agent (default), running, or ssh"),
			"timeout_sec": pInt("Timeout in seconds (default 60, max 600)"),
		}),
		tool("vm_file_read", "Read a file inside a running VM via QEMU Guest Agent (max 2 MiB).", props{
			"vm": vm, "path": pStr("Absolute path inside the guest"), "base64": pBool("Return content base64-encoded"),
		}, "path"),
		tool("vm_file_write", "Write a file inside a running VM via QEMU Guest Agent (max 2 MiB).", props{
			"vm": vm, "path": pStr("Absolute path inside the guest"), "content": pStr("File content (UTF-8 text or base64)"),
			"base64": pBool("Decode content from base64"), "append": pBool("Append instead of overwriting"),
		}, "path", "content"),
		tool("vm_record_start", "Start recording the VM framebuffer to an MP4 file.", props{"vm": vm, "out_path": pStr("Optional MP4 output path"), "fps": pInt("FPS (1-30)")}),
		tool("vm_record_stop", "Stop an active VM video recording and finalize the MP4.", props{"vm": vm}),
		tool("vm_record_status", "Get current video recording status for a VM.", props{"vm": vm}),
		tool("vm_snapshot_create", "Create a named qcow2 snapshot of a VM.", props{"vm": vm, "name": pStr("Snapshot name")}, "name"),
		tool("vm_snapshot_restore", "Restore a VM to a named snapshot.", props{"vm": vm, "name": pStr("Snapshot name")}, "name"),
		tool("vm_template_save", "Seal a VM disk into a reusable base template image.", props{"vm": vm, "name": pStr("New template name"), "description": pStr("Template description"), "tiny_ready": pBool("Mark Omarchy Tiny ready (default true)")}, "name"),
		tool("vm_recipes_list", "List all available built-in and user-saved Markdown recipes.", nil),
		tool("vm_recipe_save", "Save a shareable single-file Markdown recipe.", props{"markdown": pStr("Raw Markdown recipe")}, "markdown"),
		tool("vm_fleet_exec", "Run a command in bounded parallel across running session VMs (or explicitly listed VMs).", props{"command": cmd, "vms": pArr("VM names to target (defaults to running session VMs only)"), "snapshot_before": pBool("Snapshot each VM before exec"), "timeout_sec": pInt("Per-VM timeout in seconds")}, "command"),
	}
}
