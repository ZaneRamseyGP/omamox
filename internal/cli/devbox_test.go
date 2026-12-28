package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"omamox/internal/api"
	"omamox/internal/config"
	"omamox/internal/model"
)

func TestHostAndDefaultsAndTemplateAndRecipeAndAgenticCLI(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("OMAMOX_CONFIG_DIR", filepath.Join(tmp, "cfg"))
	t.Setenv("OMAMOX_DATA_DIR", filepath.Join(tmp, "data"))
	t.Setenv("OMAMOX_RUNTIME_DIR", filepath.Join(tmp, "run"))
	t.Setenv("OMAMOX_ADDR", "")
	t.Setenv("OMAMOX_HOST", "")
	t.Setenv("OMAMOX_TOKEN", "")

	var (
		mu              sync.Mutex
		defaults        = model.HostDefaults{TailscaleAcceptRoutes: true}
		lastCreateReq   model.CreateVMRequest
		lastKeysBody    map[string]any
		recordingActive bool
		recordingPath   string
		snaps           = map[string][]string{}
		execCalls       = map[string][][]string{}
		recipes         = []*model.Recipe{
			{Name: "pihole", Title: "Pi-hole", Description: "DNS ad blocker", Category: "networking", Preset: "nano", Mode: "tiny", BuiltIn: true, CloudInit: "#!/bin/bash\necho pihole\n", Raw: "---\nname: pihole\n---\n"},
		}
		vms = []*model.VM{
			{Name: "vm1", State: model.StateRunning, Mode: "tiny", Preset: "small", SSHPort: 22201, GuestIPs: []string{"10.0.2.15"}, TailscaleDNS: "vm1.tail.ts.net", Username: "omarchy"},
			{Name: "pure1", State: model.StateRunning, Mode: "tiny", Preset: "small", SSHPort: 0, PureTailscaleSSH: true, TailscaleDNS: "pure1.tail.ts.net", Username: "alice"},
			{Name: "win11", State: model.StateRunning, Mode: "full", Preset: "large", Windows: true, Username: "gamer"},
		}
		images = []*model.Image{
			{Name: "base", Kind: model.ImageKindBase, Format: "qcow2", SizeBytes: 1024 * 1024, TinyReady: true, Description: "Golden base"},
			{Name: "installer", Kind: model.ImageKindISO, Format: "iso", SizeBytes: 2048},
		}
	)

	const apiToken = "secret-devbox-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiToken {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/defaults":
			_ = json.NewEncoder(w).Encode(defaults)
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
			if req.DefaultCloudInit != nil {
				defaults.DefaultCloudInit = *req.DefaultCloudInit
			}
			_ = json.NewEncoder(w).Encode(defaults)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images":
			_ = json.NewEncoder(w).Encode(images)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/vm1/seal":
			var req model.SealVMRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			img := &model.Image{Name: req.ImageName, Kind: model.ImageKindBase, Format: "qcow2", SizeBytes: 4096, TinyReady: req.TinyReady, Description: req.Description}
			images = append(images, img)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(img)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/images/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/recipes":
			_ = json.NewEncoder(w).Encode(recipes)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/recipes/pihole":
			_ = json.NewEncoder(w).Encode(recipes[0])
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/recipes":
			var body struct {
				Raw string `json:"raw"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec := &model.Recipe{Name: "my-recipe", Title: "My Recipe", Raw: body.Raw}
			recipes = append(recipes, rec)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(rec)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/recipes/pull":
			rec := &model.Recipe{Name: "pulled", Title: "Pulled Recipe"}
			recipes = append(recipes, rec)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(rec)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/recipes/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms":
			_ = json.NewEncoder(w).Encode(vms)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			_ = json.NewDecoder(r.Body).Decode(&lastCreateReq)
			vm := &model.VM{
				Name:             lastCreateReq.Name,
				State:            model.StateRunning,
				Mode:             "tiny",
				Preset:           "nano",
				VCPUs:            1,
				MemoryMB:         1024,
				DiskGB:           20,
				SSHPort:          22205,
				IsolateNetwork:   lastCreateReq.IsolateNetwork != nil && *lastCreateReq.IsolateNetwork,
				PureTailscaleSSH: lastCreateReq.PureTailscaleSSH != nil && *lastCreateReq.PureTailscaleSSH,
			}
			if vm.Name == "" {
				vm.Name = "scratch-rec"
			}
			vms = append(vms, vm)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(vm)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/vms/") && strings.Count(r.URL.Path, "/") == 4:
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/vms/")
			for _, vm := range vms {
				if vm.Name == name {
					_ = json.NewEncoder(w).Encode(vm)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/vm1/screenshot":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake-png"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/vm1/keys":
			lastKeysBody = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&lastKeysBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/record/start"):
			var body struct {
				OutPath string `json:"out_path"`
				FPS     int    `json:"fps"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			vmName := strings.Split(r.URL.Path, "/")[4]
			recordingActive = true
			recordingPath = body.OutPath
			if recordingPath == "" {
				recordingPath = filepath.Join(tmp, vmName+".mp4")
			}
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(model.RecordingStatus{VM: vmName, Active: true, Path: recordingPath, FPS: body.FPS, StartedAt: &now})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/record"):
			vmName := strings.Split(r.URL.Path, "/")[4]
			_ = json.NewEncoder(w).Encode(model.RecordingStatus{VM: vmName, Active: recordingActive, Path: recordingPath, FPS: 10, Frames: 12})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/record/stop"):
			vmName := strings.Split(r.URL.Path, "/")[4]
			recordingActive = false
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(model.RecordingStatus{VM: vmName, Active: false, Path: recordingPath, FPS: 10, Frames: 25, SizeBytes: 4096, FinishedAt: &now})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/snapshots"):
			vmName := strings.Split(r.URL.Path, "/")[4]
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			snaps[vmName] = append(snaps[vmName], body.Name)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.Snapshot{Name: body.Name})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			vmName := strings.Split(r.URL.Path, "/")[4]
			var req model.ExecRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			execCalls[vmName] = append(execCalls[vmName], req.Command)
			_ = json.NewEncoder(w).Encode(model.ExecResult{ExitCode: 0, Stdout: "ok:" + vmName + "\n"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	// 1. host add / ls / --host dispatch
	out, err := captureStdout(t, func() error {
		return run([]string{"host", "add", "devbox", ts.URL, "--token", apiToken})
	})
	if err != nil || !strings.Contains(out, `Saved host "devbox"`) {
		t.Fatalf("host add: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"host", "ls"}) })
	if err != nil || !strings.Contains(out, "devbox") || strings.Contains(out, apiToken) {
		t.Fatalf("host ls should list host and mask token: out=%q err=%v", out, err)
	}

	// 2. defaults show & set via --host devbox
	ciFile := filepath.Join(tmp, "default-init.sh")
	if err := os.WriteFile(ciFile, []byte("#!/bin/bash\necho hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "defaults", "set", "--isolate-network", "--pure-tailscale-ssh", "--no-accept-routes", "--cloud-init", ciFile})
	})
	if err != nil || !strings.Contains(out, "Isolate Network:         true") || !strings.Contains(out, "Tailscale Accept Routes: false") {
		t.Fatalf("defaults set: out=%q err=%v", out, err)
	}
	if !defaults.IsolateNetwork || !defaults.PureTailscaleSSH || defaults.TailscaleAcceptRoutes || !strings.Contains(defaults.DefaultCloudInit, "echo hi") {
		t.Fatalf("unexpected server defaults: %+v", defaults)
	}

	// 3. template ls filters ISO out, template save seals VM
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "template", "ls"}) })
	if err != nil || !strings.Contains(out, "base") || strings.Contains(out, "installer") {
		t.Fatalf("template ls should filter ImageKindBase only: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "template", "save", "vm1", "team-gold", "--desc", "Gold"})
	})
	if err != nil || !strings.Contains(out, `Saved template "team-gold"`) {
		t.Fatalf("template save: out=%q err=%v", out, err)
	}

	// 4. recipe ls / show / save / pull / rm
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "recipe", "ls"}) })
	if err != nil || !strings.Contains(out, "pihole") {
		t.Fatalf("recipe ls: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "recipe", "show", "pihole"}) })
	if err != nil || !strings.Contains(out, "Pi-hole") {
		t.Fatalf("recipe show: out=%q err=%v", out, err)
	}
	recipeFile := filepath.Join(tmp, "custom.md")
	recipeMD := "---\nname: my-recipe\ntitle: My Recipe\n---\n```bash\n#!/bin/bash\necho custom\n```\n"
	if err := os.WriteFile(recipeFile, []byte(recipeMD), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "recipe", "save", recipeFile}) })
	if err != nil || !strings.Contains(out, `Saved recipe "my-recipe"`) {
		t.Fatalf("recipe save: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "recipe", "pull", "https://example.com/r.md"}) })
	if err != nil || !strings.Contains(out, `Pulled recipe "pulled"`) {
		t.Fatalf("recipe pull: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"--host", "devbox", "recipe", "rm", "my-recipe"}) })
	if err != nil || !strings.Contains(out, `Removed recipe "my-recipe"`) {
		t.Fatalf("recipe rm: out=%q err=%v", out, err)
	}

	// 5. new with --recipe <file.md>, --isolate-network, --pure-tailscale-ssh, --no-ssh-forward, --no-accept-routes, --cloud-init
	out, err = captureStdout(t, func() error {
		return run([]string{
			"--host", "devbox", "new", "box-1",
			"--recipe", recipeFile,
			"--isolate-network", "--pure-tailscale-ssh", "--no-ssh-forward", "--no-accept-routes",
			"--cloud-init", ciFile,
		})
	})
	if err != nil {
		t.Fatalf("new with devbox flags: %v", err)
	}
	mu.Lock()
	gotReq := lastCreateReq
	mu.Unlock()
	if gotReq.Recipe != recipeMD || gotReq.Preset != "" || gotReq.Mode != "" ||
		gotReq.IsolateNetwork == nil || !*gotReq.IsolateNetwork ||
		gotReq.PureTailscaleSSH == nil || !*gotReq.PureTailscaleSSH ||
		gotReq.NoSSHForward == nil || !*gotReq.NoSSHForward ||
		gotReq.TailscaleAcceptRoutes == nil || *gotReq.TailscaleAcceptRoutes ||
		!strings.Contains(gotReq.CloudInit, "echo hi") {
		t.Fatalf("unexpected CreateVMRequest: %+v", gotReq)
	}

	// 6. Agentic commands: screenshot, send-key, type, record start/status/stop
	shotOut := filepath.Join(tmp, "shot.png")
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "screenshot", "vm1", "--out", shotOut})
	})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	shotBytes, err := os.ReadFile(shotOut)
	if err != nil || !strings.HasPrefix(string(shotBytes), "\x89PNG") {
		t.Fatalf("screenshot file invalid: %q err=%v", string(shotBytes), err)
	}

	if _, err := captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "send-key", "vm1", "ctrl", "alt", "f2"})
	}); err != nil {
		t.Fatalf("send-key: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "type", "vm1", "hello", "world"})
	}); err != nil {
		t.Fatalf("type: %v", err)
	}
	mu.Lock()
	gotText := lastKeysBody["text"]
	mu.Unlock()
	if gotText != "hello world" {
		t.Fatalf("expected typed text 'hello world', got %v", gotText)
	}

	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "record", "start", "vm1", "--fps", "12"})
	})
	if err != nil || !strings.Contains(out, "12 fps") {
		t.Fatalf("record start: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "record", "status", "vm1"})
	})
	if err != nil || !strings.Contains(out, "recording") {
		t.Fatalf("record status: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "record", "stop", "vm1"})
	})
	if err != nil || !strings.Contains(out, "25 frames") {
		t.Fatalf("record stop: out=%q err=%v", out, err)
	}

	// 7. control --print on PureTailscaleSSH VM uses Tailscale DNS directly
	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "control", "pure1", "--print", "--headless"})
	})
	if err != nil || strings.TrimSpace(out) != "gliff --headless alice@pure1.tail.ts.net" {
		t.Fatalf("control pure tailscale: out=%q err=%v", out, err)
	}

	// 8. fleet ls / exec / update require explicit --all or global --host, skip Windows on update, run as VM user, and never broadcast --token
	if err := run([]string{"fleet", "exec", "--", "uname", "-a"}); err == nil || !strings.Contains(err.Error(), "--all") {
		t.Fatalf("expected fleet exec without --all/--host to fail, got %v", err)
	}
	if err := run([]string{"fleet", "update"}); err == nil || !strings.Contains(err.Error(), "--all") {
		t.Fatalf("expected fleet update without --all/--host to fail, got %v", err)
	}
	if err := run([]string{"--token", "leaked-tok", "fleet", "exec", "--all", "--", "uname"}); err == nil || !strings.Contains(err.Error(), "--token") {
		t.Fatalf("expected fleet exec with --token + --all to refuse broadcasting token, got %v", err)
	}

	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "fleet", "ls"})
	})
	if err != nil || !strings.Contains(out, "devbox") || !strings.Contains(out, "pure1.tail.ts.net") {
		t.Fatalf("fleet ls: out=%q err=%v", out, err)
	}

	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "fleet", "exec", "--snapshot-before", "--", "uname", "-a"})
	})
	if err != nil || !strings.Contains(out, "[OK] devbox/vm1") || !strings.Contains(out, "succeeded") {
		t.Fatalf("fleet exec: out=%q err=%v", out, err)
	}

	out, err = captureStdout(t, func() error {
		return run([]string{"--host", "devbox", "fleet", "update", "--snapshot-before"})
	})
	if err != nil || !strings.Contains(out, "pre-update-") || !strings.Contains(out, "succeeded") {
		t.Fatalf("fleet update: out=%q err=%v", out, err)
	}
	mu.Lock()
	vm1Execs := execCalls["vm1"]
	pure1Execs := execCalls["pure1"]
	win11Execs := execCalls["win11"]
	vm1Snaps := snaps["vm1"]
	mu.Unlock()
	if len(vm1Execs) < 2 || strings.Join(vm1Execs[len(vm1Execs)-1], " ") != "runuser -u omarchy -- bash -lc omarchy-update --noconfirm" {
		t.Fatalf("expected fleet update via runuser for omarchy on vm1, got %+v", vm1Execs)
	}
	if len(pure1Execs) < 2 || strings.Join(pure1Execs[len(pure1Execs)-1], " ") != "runuser -u alice -- bash -lc omarchy-update --noconfirm" {
		t.Fatalf("expected fleet update via runuser for alice on pure1, got %+v", pure1Execs)
	}
	// win11 ran fleet exec (1 call), but MUST be skipped during fleet update!
	if len(win11Execs) != 1 {
		t.Fatalf("expected fleet update to skip Windows VM win11, got exec calls: %+v", win11Execs)
	}
	foundPreUpdate := false
	for _, s := range vm1Snaps {
		if strings.HasPrefix(s, "pre-update-") {
			foundPreUpdate = true
		}
	}
	if !foundPreUpdate {
		t.Fatalf("expected pre-update snapshot on vm1, got %v", vm1Snaps)
	}

	// 9. host add warns on stderr for unencrypted non-loopback non-.ts.net http:// URLs, and host rm cleans up saved hosts
	oldStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	_, addErr := captureStdout(t, func() error {
		return run([]string{"host", "add", "plain-lan", "http://192.168.1.50:8090", "--token", "tok"})
	})
	_ = wPipe.Close()
	os.Stderr = oldStderr
	var warnBuf [4096]byte
	nWarn, _ := rPipe.Read(warnBuf[:])
	_ = rPipe.Close()
	if addErr != nil || !strings.Contains(string(warnBuf[:nWarn]), "unencrypted http://") {
		t.Fatalf("expected http:// warning on stderr, addErr=%v stderr=%q", addErr, string(warnBuf[:nWarn]))
	}
	if _, err := captureStdout(t, func() error { return run([]string{"host", "rm", "plain-lan"}) }); err != nil {
		t.Fatalf("host rm plain-lan: %v", err)
	}

	if _, err := captureStdout(t, func() error { return run([]string{"host", "rm", "devbox"}) }); err != nil {
		t.Fatalf("host rm: %v", err)
	}
	hosts, err := config.LoadHosts()
	if err != nil || len(hosts) != 0 {
		t.Fatalf("expected empty hosts after rm, got %+v err=%v", hosts, err)
	}

	// Verify *api.Client satisfies NewClientWithToken cleanly
	c := api.NewClientWithToken(config.Default(), ts.URL, apiToken)
	if _, err := c.GetDefaults(); err != nil {
		t.Fatalf("NewClientWithToken GetDefaults: %v", err)
	}
}

func TestCLIWindowsAndVFIO(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	t.Setenv("OMAMOX_DATA_DIR", filepath.Join(tmp, "data"))
	t.Setenv("OMAMOX_RUNTIME_DIR", filepath.Join(tmp, "run"))
	t.Setenv("OMAMOX_HOST", "")
	t.Setenv("OMAMOX_ADDR", "")

	var (
		mu          sync.Mutex
		lastCreate  model.CreateVMRequest
		lastSealReq model.SealVMRequest
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/host/gpus":
			_ = json.NewEncoder(w).Encode([]model.HostGPU{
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
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			var req model.CreateVMRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastCreate = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(&model.VM{
				Name:           req.Name,
				Mode:           "tiny",
				Preset:         "small",
				VCPUs:          8,
				MemoryMB:       16384,
				DiskGB:         80,
				Windows:        req.Windows,
				TPM:            true,
				SecureBoot:     true,
				VirtIOWinISO:   req.VirtIOWinISO,
				PCIDevices:     req.PCIDevices,
				LookingGlassMB: req.LookingGlassMB,
				State:          model.StateStopped,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/seal"):
			var req model.SealVMRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastSealReq = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(&model.Image{
				Name:      req.ImageName,
				Kind:      model.ImageKindBase,
				Format:    "qcow2",
				SizeBytes: 1024,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. gpu ls prints table and dual-GPU VFIO readiness hint
	out, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "gpu", "ls"})
	})
	if err != nil {
		t.Fatalf("gpu ls: %v", err)
	}
	for _, want := range []string{"0000:01:00.0", "NVIDIA", "vfio-pci", "0000:01:00.1", "Dual-GPU VFIO ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("gpu ls output missing %q:\n%s", want, out)
		}
	}

	// 2. new with Windows/TPM/SecureBoot/VirtIO/PCI/LookingGlass flags
	_, err = captureStdout(t, func() error {
		return run([]string{
			"--addr", srv.URL, "new", "win-game",
			"--windows", "--tpm", "--secure-boot",
			"--virtio-iso", "virtio-win",
			"--pci", "01:00.0,01:00.1",
			"--looking-glass", "64",
			"--no-start",
		})
	})
	if err != nil {
		t.Fatalf("new --windows: %v", err)
	}
	mu.Lock()
	gotCreate := lastCreate
	mu.Unlock()
	if !gotCreate.Windows || !gotCreate.TPM || !gotCreate.SecureBoot ||
		gotCreate.VirtIOWinISO != "virtio-win" || gotCreate.LookingGlassMB != 64 ||
		len(gotCreate.PCIDevices) != 2 || gotCreate.PCIDevices[0] != "0000:01:00.0" || gotCreate.PCIDevices[1] != "0000:01:00.1" {
		t.Fatalf("unexpected Windows CreateVMRequest: %+v", gotCreate)
	}

	// 3. template save --sysprep & image seal --sysprep
	for _, args := range [][]string{
		{"--addr", srv.URL, "template", "save", "win-game", "win11-master", "--sysprep"},
		{"--addr", srv.URL, "image", "seal", "win-game", "win11-master2", "--sysprep"},
	} {
		if _, err := captureStdout(t, func() error { return run(args) }); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		mu.Lock()
		gotSeal := lastSealReq
		mu.Unlock()
		if !gotSeal.Sysprep {
			t.Fatalf("expected Sysprep=true for %v, got %+v", args, gotSeal)
		}
	}
}

func TestSystemdPrintSystemAndHeadlessQuotasSnapCLI(t *testing.T) {
	// 1. systemd print --system renders daemon, shutdown, slice, and snapshot timer units
	out, err := captureStdout(t, func() error {
		return run([]string{"systemd", "print", "--system", "--slice-mem-max", "112G", "--snapshot-keep", "6", "--snapshot-schedule", "daily"})
	})
	if err != nil {
		t.Fatalf("systemd print --system: %v", err)
	}
	for _, want := range []string{
		"/etc/systemd/system/omamox.service",
		"OMAMOX_DATA_DIR=/var/lib/omamox",
		"/etc/systemd/system/omamox-shutdown.service",
		"/etc/systemd/system/omamox-vms.slice",
		"MemoryMax=112G",
		"/etc/systemd/system/omamox-snapshot.service",
		"snap all --disk-only --keep 6",
		"/etc/systemd/system/omamox-snapshot.timer",
		"OnCalendar=daily",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("systemd print --system missing %q:\n%s", want, out)
		}
	}

	// 2. defaults set + snap create --disk-only --keep + snap prune + snap all
	var mu sync.Mutex
	var lastDefs model.UpdateHostDefaultsRequest
	var lastSnapBody struct {
		Name     string `json:"name"`
		DiskOnly bool   `json:"disk_only"`
		Keep     int    `json:"keep"`
	}
	var lastPruneKeep int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/defaults":
			_ = json.NewDecoder(r.Body).Decode(&lastDefs)
			_ = json.NewEncoder(w).Encode(model.HostDefaults{
				IsolateNetwork:    true,
				Headless:          true,
				DefaultVCPUs:      8,
				DefaultMemoryMB:   16384,
				DefaultDiskGB:     150,
				DefaultAutoStart:  true,
				HostMemReserveMB:  16384,
				HostDiskReserveGB: 50,
				MaxVMs:            10,
				SnapshotKeep:      6,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/defaults":
			_ = json.NewEncoder(w).Encode(model.HostDefaults{SnapshotKeep: 6})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms":
			_ = json.NewEncoder(w).Encode([]*model.VM{
				{Name: "box-a", State: model.StateRunning},
				{Name: "box-b", State: model.StateStopped},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/snapshots"):
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastSnapBody)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.Snapshot{Name: lastSnapBody.Name, HasRAM: !lastSnapBody.DiskOnly})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/snapshots/prune"):
			var body struct {
				Keep int `json:"keep"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			lastPruneKeep = body.Keep
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": []string{"old-1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	defOut, err := captureStdout(t, func() error {
		return run([]string{
			"--addr", srv.URL, "defaults", "set",
			"--isolate-network", "--headless",
			"--vcpus", "8", "--mem", "16384", "--disk", "150", "--auto-start",
			"--host-mem-reserve", "16384", "--host-disk-reserve", "50",
			"--max-vms", "10", "--snapshot-keep", "6",
		})
	})
	if err != nil {
		t.Fatalf("defaults set: %v", err)
	}
	if lastDefs.Headless == nil || !*lastDefs.Headless || lastDefs.HostMemReserveMB == nil || *lastDefs.HostMemReserveMB != 16384 || !strings.Contains(defOut, "Headless Display:        true") {
		t.Fatalf("unexpected defaults set result: req=%+v out=%s", lastDefs, defOut)
	}

	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "snap", "create", "box-a", "daily-1", "--disk-only", "--keep", "6"})
	}); err != nil {
		t.Fatalf("snap create --disk-only: %v", err)
	}
	if !lastSnapBody.DiskOnly || lastSnapBody.Keep != 6 || lastSnapBody.Name != "daily-1" {
		t.Fatalf("unexpected snap create payload: %+v", lastSnapBody)
	}

	if _, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "snap", "prune", "box-a"})
	}); err != nil {
		t.Fatalf("snap prune: %v", err)
	}
	if lastPruneKeep != 6 {
		t.Fatalf("expected snap prune to inherit default snapshot_keep=6, got %d", lastPruneKeep)
	}

	allOut, err := captureStdout(t, func() error {
		return run([]string{"--addr", srv.URL, "snap", "all", "--disk-only"})
	})
	if err != nil {
		t.Fatalf("snap all: %v", err)
	}
	if !strings.Contains(allOut, "box-a") || strings.Contains(allOut, "box-b") {
		t.Fatalf("expected snap all to snapshot running box-a only:\n%s", allOut)
	}
}
