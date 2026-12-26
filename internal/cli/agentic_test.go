package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"omamox/internal/config"
	"omamox/internal/model"
)

func TestCLIMouseWaitFileMCPHostAndDefaultsParity(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("OMAMOX_CONFIG_DIR", filepath.Join(tmp, "cfg"))
	t.Setenv("OMAMOX_DATA_DIR", filepath.Join(tmp, "data"))
	t.Setenv("OMAMOX_RUNTIME_DIR", filepath.Join(tmp, "run"))
	t.Setenv("OMAMOX_ADDR", "")
	t.Setenv("OMAMOX_HOST", "")
	t.Setenv("OMAMOX_TOKEN", "")

	var (
		mu         sync.Mutex
		mouseReqs  []model.MouseRequest
		waitReqs   []model.WaitRequest
		guestFiles = map[string][]byte{}
		lastCreate model.CreateVMRequest
		defaults   = model.HostDefaults{TailscaleAcceptRoutes: true}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/demo/mouse":
			var req model.MouseRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mouseReqs = append(mouseReqs, req)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "vm": "demo", "action": req.Action})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/demo/wait":
			var req model.WaitRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			waitReqs = append(waitReqs, req)
			cond := req.For
			if cond == "" {
				cond = "agent"
			}
			_ = json.NewEncoder(w).Encode(model.WaitResult{VM: "demo", For: cond, Ready: true, ElapsedMs: 42, State: model.StateRunning})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/demo/file":
			var req model.GuestFileRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			var data []byte
			if req.Base64 {
				data, _ = base64.StdEncoding.DecodeString(req.Content)
			} else {
				data = []byte(req.Content)
			}
			if req.Append {
				guestFiles[req.Path] = append(guestFiles[req.Path], data...)
			} else {
				guestFiles[req.Path] = data
			}
			_ = json.NewEncoder(w).Encode(model.GuestFileResponse{Path: req.Path, SizeBytes: len(data)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/demo/file":
			p := r.URL.Query().Get("path")
			b64 := r.URL.Query().Get("base64") == "true"
			data, ok := guestFiles[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
				return
			}
			content := string(data)
			if b64 {
				content = base64.StdEncoding.EncodeToString(data)
			}
			_ = json.NewEncoder(w).Encode(model.GuestFileResponse{Path: p, Content: content, Base64: b64, SizeBytes: len(data)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms":
			_ = json.NewEncoder(w).Encode([]*model.VM{{Name: "demo", State: model.StateRunning, Mode: "tiny", Preset: "small"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			_ = json.NewDecoder(r.Body).Decode(&lastCreate)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(&model.VM{Name: lastCreate.Name, State: model.StateStopped, Ephemeral: lastCreate.Ephemeral, Mode: "tiny", Preset: "small"})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/defaults":
			var req model.UpdateHostDefaultsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.IsolateNetwork != nil {
				defaults.IsolateNetwork = *req.IsolateNetwork
			}
			if req.PureTailscaleSSH != nil {
				defaults.PureTailscaleSSH = *req.PureTailscaleSSH
			}
			if req.TailscaleAcceptRoutes != nil {
				defaults.TailscaleAcceptRoutes = *req.TailscaleAcceptRoutes
			}
			_ = json.NewEncoder(w).Encode(defaults)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. click & mouse subcommands (including negative scroll delta!)
	for _, args := range [][]string{
		{"--addr", srv.URL, "click", "demo", "120", "340", "--button", "right"},
		{"--addr", srv.URL, "click", "demo", "0.5", "0.5", "--double", "--normalized"},
		{"--addr", srv.URL, "mouse", "demo", "move", "10", "20"},
		{"--addr", srv.URL, "mouse", "demo", "double-click", "50", "60"},
		{"--addr", srv.URL, "mouse", "demo", "down", "70", "80", "--button", "middle"},
		{"--addr", srv.URL, "mouse", "demo", "up", "70", "80", "--button", "middle"},
		{"--addr", srv.URL, "mouse", "demo", "scroll", "-3"},
		{"--addr", srv.URL, "mouse", "demo", "scroll", "100", "200", "-5"},
		{"--addr", srv.URL, "mouse", "demo", "drag", "10", "20", "300", "400"},
	} {
		if _, err := captureStdout(t, func() error { return run(args) }); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}

	mu.Lock()
	gotMouse := append([]model.MouseRequest(nil), mouseReqs...)
	mu.Unlock()
	if len(gotMouse) != 9 {
		t.Fatalf("expected 9 mouse requests, got %d", len(gotMouse))
	}
	if gotMouse[0].Action != "click" || gotMouse[0].Button != "right" || gotMouse[0].X != 120 {
		t.Fatalf("unexpected click[0]: %+v", gotMouse[0])
	}
	if gotMouse[1].Action != "double_click" || !gotMouse[1].Normalized {
		t.Fatalf("unexpected double click[1]: %+v", gotMouse[1])
	}
	if gotMouse[6].Action != "scroll" || gotMouse[6].ScrollY != -3 || gotMouse[6].X != 0 {
		t.Fatalf("unexpected scroll[6]: %+v", gotMouse[6])
	}
	if gotMouse[7].Action != "scroll" || gotMouse[7].ScrollY != -5 || gotMouse[7].X != 100 || gotMouse[7].Y != 200 {
		t.Fatalf("unexpected scroll[7]: %+v", gotMouse[7])
	}
	if gotMouse[8].Action != "drag" || gotMouse[8].ToX != 300 || gotMouse[8].ToY != 400 {
		t.Fatalf("unexpected drag[8]: %+v", gotMouse[8])
	}

	// 2. wait command
	out, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "wait", "demo", "--for", "ssh", "--timeout", "15"})
	})
	if err != nil || !strings.Contains(out, "demo ready (ssh, 42ms)") {
		t.Fatalf("wait: out=%q err=%v", out, err)
	}
	mu.Lock()
	gotWait := append([]model.WaitRequest(nil), waitReqs...)
	mu.Unlock()
	if len(gotWait) != 1 || gotWait[0].For != "ssh" || gotWait[0].TimeoutSec != 15 {
		t.Fatalf("unexpected wait req: %+v", gotWait)
	}

	// 3. file write (--from, stdin, binary) & file read (stdout, --out)
	srcFile := filepath.Join(tmp, "upload.txt")
	if err := os.WriteFile(srcFile, []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "file", "write", "demo", "/tmp/a.txt", "--from", srcFile})
	})
	if err != nil || !strings.Contains(out, "Wrote 6 bytes") {
		t.Fatalf("file write --from: out=%q err=%v", out, err)
	}

	// Write via stdin with --append
	oldStdin := os.Stdin
	rIn, wIn, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wIn.WriteString("line2\n")
	_ = wIn.Close()
	os.Stdin = rIn
	_, err = captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "file", "write", "demo", "/tmp/a.txt", "--append"})
	})
	os.Stdin = oldStdin
	_ = rIn.Close()
	if err != nil {
		t.Fatalf("file write stdin append: %v", err)
	}

	out, err = captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "file", "read", "demo", "/tmp/a.txt"})
	})
	if err != nil || out != "line1\nline2\n" {
		t.Fatalf("file read stdout: out=%q err=%v", out, err)
	}

	dlPath := filepath.Join(tmp, "downloaded.txt")
	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "file", "read", "demo", "/tmp/a.txt", "--out", dlPath})
	}); err != nil {
		t.Fatalf("file read --out: %v", err)
	}
	dlBytes, err := os.ReadFile(dlPath)
	if err != nil || string(dlBytes) != "line1\nline2\n" {
		t.Fatalf("downloaded mismatch: %q err=%v", string(dlBytes), err)
	}

	// 4. omamox mcp --vm demo pre-binds activeVM immediately
	rMCP, wMCP, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wMCP.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"vm_list","arguments":{}}}` + "\n")
	_ = wMCP.Close()
	os.Stdin = rMCP
	mcpOut, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "mcp", "--vm", "demo"})
	})
	os.Stdin = oldStdin
	_ = rMCP.Close()
	if err != nil || !strings.Contains(mcpOut, `"active_vm\":\"demo\"`) {
		t.Fatalf("mcp --vm demo: out=%q err=%v", mcpOut, err)
	}

	// 5. omamox new --disposable sets Ephemeral=true
	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "new", "disp-1", "--disposable", "--no-start"})
	}); err != nil {
		t.Fatalf("new --disposable: %v", err)
	}
	mu.Lock()
	ephem := lastCreate.Ephemeral
	mu.Unlock()
	if !ephem {
		t.Fatalf("expected --disposable to set Ephemeral=true")
	}

	// 6. omamox host add --tailscale-ssh / update / use / use local / rm
	if _, err := captureStdout(t, func() error {
		return run([]string{"host", "add", "nuc", "https://nuc.tail.ts.net", "--token", "tok-1", "--tailscale-ssh"})
	}); err != nil {
		t.Fatalf("host add: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"host", "update", "nuc", "--name", "devnuc", "--url", "https://devnuc.tail.ts.net", "--clear-token", "--tailscale-ssh=false"})
	}); err != nil {
		t.Fatalf("host update: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"host", "use", "devnuc"})
	}); err != nil {
		t.Fatalf("host use devnuc: %v", err)
	}
	hosts, err := config.LoadHosts()
	if err != nil || len(hosts) != 1 || hosts[0].Name != "devnuc" || hosts[0].URL != "https://devnuc.tail.ts.net" || hosts[0].Token != "" || hosts[0].UseTailscaleSSH || !hosts[0].Default {
		t.Fatalf("unexpected updated/selected host: %+v err=%v", hosts, err)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"host", "use", "local"})
	}); err != nil {
		t.Fatalf("host use local: %v", err)
	}
	hosts, _ = config.LoadHosts()
	if hosts[0].Default {
		t.Fatalf("expected host use local to clear remote default: %+v", hosts)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"host", "rm", "devnuc"})
	}); err != nil {
		t.Fatalf("host rm: %v", err)
	}

	// 7. defaults set --no-accept-routes then --accept-routes toggles cleanly
	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "defaults", "set", "--no-accept-routes"})
	}); err != nil {
		t.Fatalf("defaults set --no-accept-routes: %v", err)
	}
	if defaults.TailscaleAcceptRoutes {
		t.Fatalf("expected TailscaleAcceptRoutes=false")
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "defaults", "set", "--accept-routes"})
	}); err != nil {
		t.Fatalf("defaults set --accept-routes: %v", err)
	}
	if !defaults.TailscaleAcceptRoutes {
		t.Fatalf("expected TailscaleAcceptRoutes=true after --accept-routes")
	}
}

func TestCLIAgentDiscoveryAndDriving(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("OMAMOX_CONFIG_DIR", filepath.Join(tmp, "cfg"))
	t.Setenv("OMAMOX_DATA_DIR", filepath.Join(tmp, "data"))
	t.Setenv("OMAMOX_RUNTIME_DIR", filepath.Join(tmp, "run"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(tmp, "pi"))
	t.Setenv("OMAMOX_ADDR", "")
	t.Setenv("OMAMOX_HOST", "")
	t.Setenv("OMAMOX_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-test")

	// Seed local model status so "local" agent is also discovered
	localDir := filepath.Join(tmp, "state", "omarchy", "agent-local")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "status.json"), []byte(`{"models":{"qwen3-coder":{"name":"Qwen 3 Coder","kind":"text","unit":"active","sub_state":"running"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	origLook := lookPathAgent
	origHelper := runOmarchyHelper
	origProc := runAgentProcess
	origBin := resolveOmamoxBin
	t.Cleanup(func() {
		lookPathAgent = origLook
		runOmarchyHelper = origHelper
		runAgentProcess = origProc
		resolveOmamoxBin = origBin
	})

	installed := map[string]string{
		"agy":      "/usr/bin/agy",
		"claude":   "/usr/bin/claude",
		"codex":    "/usr/bin/codex",
		"opencode": "/usr/bin/opencode",
		"pi":       "/usr/bin/pi",
	}
	lookPathAgent = func(file string) (string, error) {
		if p, ok := installed[file]; ok {
			return p, nil
		}
		return "", errors.New("not found")
	}
	runOmarchyHelper = func(name string, args ...string) string {
		switch name {
		case "omarchy-default-agent":
			return "codex"
		case "omarchy-agent-account-home":
			if len(args) == 1 && args[0] == "claude" {
				return "/tmp/claude-acct"
			}
			if len(args) == 1 && args[0] == "codex" {
				return "/tmp/codex-acct"
			}
		case "omarchy-models":
			return "/ext/local.js\nlocal-prov\nqwen3-coder"
		}
		return ""
	}
	resolveOmamoxBin = func() string { return "/usr/bin/omamox" }

	// 1. omamox agent ls --json discovers all 6 agents and marks codex default
	out, err := captureStdout(t, func() error { return run([]string{"agent", "ls", "--json"}) })
	if err != nil {
		t.Fatalf("agent ls --json: %v", err)
	}
	var detected []DetectedAgent
	if err := json.Unmarshal([]byte(out), &detected); err != nil {
		t.Fatalf("decode agent ls: %v", err)
	}
	if len(detected) != 6 {
		t.Fatalf("expected 6 detected agents (agy, claude, codex, opencode, pi, local), got %+v", detected)
	}
	defCount := 0
	for _, a := range detected {
		if a.Default {
			defCount++
			if a.ID != "codex" {
				t.Fatalf("expected codex default, got %+v", a)
			}
		}
	}
	if defCount != 1 {
		t.Fatalf("expected exactly 1 default agent, got %d", defCount)
	}

	// Mock daemon serving VM metadata for `omamox agent <vm>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/dev1" {
			_ = json.NewEncoder(w).Encode(&model.VM{
				Name:         "dev1",
				State:        model.StateRunning,
				Mode:         "tiny",
				Username:     "omarchy",
				TailscaleDNS: "dev1.tail.ts.net",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	type invocation struct {
		bin        string
		args       []string
		env        map[string]string
		mcpCfgBody string
	}
	var lastInv invocation
	runAgentProcess = func(_ context.Context, bin string, args []string, extraEnv map[string]string) error {
		inv := invocation{bin: bin, args: append([]string(nil), args...), env: extraEnv}
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--mcp-config" {
				if raw, err := os.ReadFile(args[i+1]); err == nil {
					inv.mcpCfgBody = string(raw)
				}
			}
		}
		lastInv = inv
		return nil
	}

	// 2. Claude one-shot prompt wires temp --mcp-config with remote --addr/--token + mcp --vm dev1 and cleans temp file up
	if err := run([]string{"--addr", srv.URL, "--token", "tok-99", "agent", "dev1", "--agent", "claude", "--model", "opus", "check", "uptime"}); err != nil {
		t.Fatalf("agent claude: %v", err)
	}
	if lastInv.bin != "/usr/bin/claude" || lastInv.env["CLAUDE_CONFIG_DIR"] != "/tmp/claude-acct" {
		t.Fatalf("unexpected claude invocation: %+v", lastInv)
	}
	joined := strings.Join(lastInv.args, " ")
	if !strings.Contains(joined, "--mcp-config") || !strings.Contains(joined, "--model opus") || !strings.Contains(joined, "--print -- check uptime") {
		t.Fatalf("unexpected claude args: %v", lastInv.args)
	}
	if !strings.Contains(lastInv.mcpCfgBody, `"command":"/usr/bin/omamox"`) ||
		!strings.Contains(lastInv.mcpCfgBody, `"--addr","`+srv.URL+`"`) ||
		!strings.Contains(lastInv.mcpCfgBody, `"--token","tok-99"`) ||
		!strings.Contains(lastInv.mcpCfgBody, `"mcp","--vm","dev1"`) {
		t.Fatalf("unexpected claude mcp config: %s", lastInv.mcpCfgBody)
	}
	// Temp MCP config file must have been removed after process finished
	for i := 0; i < len(lastInv.args)-1; i++ {
		if lastInv.args[i] == "--mcp-config" {
			if _, err := os.Stat(lastInv.args[i+1]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temp mcp config %q was not cleaned up", lastInv.args[i+1])
			}
		}
	}

	// 3. Default agent (codex) one-shot wires -c mcp_servers.omamox.*
	if err := run([]string{"--addr", srv.URL, "agent", "dev1", "inspect", "logs"}); err != nil {
		t.Fatalf("agent default (codex): %v", err)
	}
	joined = strings.Join(lastInv.args, " ")
	if lastInv.bin != "/usr/bin/codex" || lastInv.env["CODEX_HOME"] != "/tmp/codex-acct" ||
		!strings.Contains(joined, "exec --dangerously-bypass-approvals-and-sandbox") ||
		!strings.Contains(joined, `mcp_servers.omamox.command="/usr/bin/omamox"`) ||
		!strings.Contains(joined, `"mcp","--vm","dev1"`) {
		t.Fatalf("unexpected codex invocation: %+v", lastInv)
	}

	// 4. Local model agent resolves overlay via omarchy-models overlay pi
	if err := run([]string{"--addr", srv.URL, "agent", "dev1", "--agent", "local", "--model", "qwen3-coder", "hello"}); err != nil {
		t.Fatalf("agent local: %v", err)
	}
	joined = strings.Join(lastInv.args, " ")
	if lastInv.bin != "/usr/bin/pi" || !strings.Contains(joined, "--extension /ext/local.js --provider local-prov --model qwen3-coder --print") {
		t.Fatalf("unexpected local agent invocation: %+v", lastInv)
	}

	// 5. Interactive mode (no prompt) omits --print for claude
	if err := run([]string{"--addr", srv.URL, "agent", "dev1", "--agent", "claude"}); err != nil {
		t.Fatalf("agent claude interactive: %v", err)
	}
	joined = strings.Join(lastInv.args, " ")
	if strings.Contains(joined, "--print") || !strings.Contains(joined, "--mcp-config") {
		t.Fatalf("expected interactive claude without --print, got %v", lastInv.args)
	}
}
