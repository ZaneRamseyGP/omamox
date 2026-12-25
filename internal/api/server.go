package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/pty"
	"omamox/internal/qemu"
	"omamox/internal/ws"
)

// Backend is the manager contract consumed by the HTTP/WebSocket API server.
// *manager.Manager implements this interface directly.
type Backend interface {
	Config() config.Config
	Subscribe() (<-chan model.Event, func())
	HostInfo() model.HostInfo
	Doctor() []model.DoctorCheck
	Presets() []model.Preset
	SSHKeyInfo() model.SSHKeyInfo
	ListAuthorizedSSHKeys() []model.AuthorizedSSHKey
	AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error)
	DeleteAuthorizedSSHKey(id string) error
	TailscaleStatus() model.TailscaleConfig
	SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error)
	ClearTailscaleKey() error
	PoolStatus() model.PoolStatus
	SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error)
	DrainPool() (model.PoolStatus, error)
	ListVMs() []*model.VM
	GetVM(name string) (*model.VM, error)
	CreateVM(req model.CreateVMRequest) (*model.VM, error)
	UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error)
	DeleteVM(name string) error
	StartVM(name string) (*model.VM, error)
	StopVM(name string, force bool) (*model.VM, error)
	RestartVM(name string) (*model.VM, error)
	PauseVM(name string) (*model.VM, error)
	ResumeVM(name string) (*model.VM, error)
	CloneVM(src string, req model.CloneVMRequest) (*model.VM, error)
	SealVM(name string, req model.SealVMRequest) (*model.Image, error)
	VMLogs(name string, lines int) (string, error)
	VMPaths(name string) qemu.VMPaths
	GliffInfo(name string) (*model.GliffInfo, error)
	LaunchGliff(name string, headless bool) (*model.GliffInfo, error)
	ListSnapshots(name string) ([]model.Snapshot, error)
	CreateSnapshot(name, snapName string) (model.Snapshot, error)
	RestoreSnapshot(name, snapName string) error
	DeleteSnapshot(name, snapName string) error
	ListImages() []*model.Image
	ImportImage(req model.ImportImageRequest) (*model.Image, error)
	DeleteImage(name string) error
	PrepScript() string
}

// Server serves the Omamox REST API, WebSockets, and embedded Web UI over TCP and Unix sockets.
type Server struct {
	mgr   Backend
	ui    http.Handler
	mux   *http.ServeMux
	token string

	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewServer constructs an HTTP/WebSocket server backed by mgr and serving ui at /.
func NewServer(mgr Backend, ui http.Handler) *Server {
	s := &Server{
		mgr:    mgr,
		ui:     ui,
		mux:    http.NewServeMux(),
		stopCh: make(chan struct{}),
	}
	s.registerRoutes()
	return s
}

// SetToken configures an optional bearer token enforced on TCP /api/* requests.
// Local Unix socket clients bypass token auth.
func (s *Server) SetToken(token string) {
	s.token = strings.TrimSpace(token)
}

// Handler returns the TCP HTTP handler with CSRF protection and optional bearer token auth.
func (s *Server) Handler() http.Handler {
	return s.tokenMiddleware(s.csrfMiddleware(s.mux))
}

func (s *Server) unixHandler() http.Handler {
	return s.csrfMiddleware(s.mux)
}

func (s *Server) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && isMutatingMethod(r.Method) {
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				writeError(w, http.StatusForbidden, "cross-site request blocked")
				return
			}
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !ws.SameOriginHost(origin, r.Host) {
				writeError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
			if r.Method != http.MethodDelete && (r.ContentLength > 0 || len(r.TransferEncoding) > 0) {
				mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
				if err != nil || !strings.EqualFold(mediaType, "application/json") {
					writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) tokenMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" && strings.HasPrefix(r.URL.Path, "/api/") {
			var provided string
			if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
				provided = strings.TrimSpace(auth[7:])
			} else if qtok := strings.TrimSpace(r.URL.Query().Get("token")); qtok != "" {
				provided = qtok
			}
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="omamox"`)
				writeError(w, http.StatusUnauthorized, "unauthorized: valid bearer token required")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isMutatingMethod(method string) bool {
	return method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut || method == http.MethodDelete
}

func (s *Server) registerRoutes() {
	// Host & diagnostics
	s.mux.HandleFunc("GET /api/v1/host", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.HostInfo()) })
	s.mux.HandleFunc("GET /api/v1/doctor", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.Doctor())) })
	s.mux.HandleFunc("GET /api/v1/presets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.Presets())) })
	s.mux.HandleFunc("GET /api/v1/ssh-key", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.SSHKeyInfo()) })
	s.mux.HandleFunc("GET /api/v1/ssh-keys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListAuthorizedSSHKeys()))
	})
	s.mux.HandleFunc("POST /api/v1/ssh-keys", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
		added, err := s.mgr.AddAuthorizedSSHKeys(req)
		return nonNilSlice(added), err
	}))
	s.mux.HandleFunc("DELETE /api/v1/ssh-keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.mgr.DeleteAuthorizedSSHKey(r.PathValue("id")); err != nil {
			writeBackendError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s.mux.HandleFunc("GET /api/v1/tailscale", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.TailscaleStatus()) })
	s.mux.HandleFunc("PUT /api/v1/tailscale", jsonHandler(http.StatusOK, func(_ *http.Request, req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
		return s.mgr.SetTailscaleConfig(req)
	}))
	s.mux.HandleFunc("DELETE /api/v1/tailscale", func(w http.ResponseWriter, _ *http.Request) {
		if err := s.mgr.ClearTailscaleKey(); err != nil {
			writeBackendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.mgr.TailscaleStatus())
	})

	// Warm standby pool
	s.mux.HandleFunc("GET /api/v1/pool", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.mgr.PoolStatus())
	})
	s.mux.HandleFunc("PUT /api/v1/pool", jsonHandler(http.StatusOK, func(_ *http.Request, req model.UpdatePoolRequest) (model.PoolStatus, error) {
		return s.mgr.SetPoolConfig(req)
	}))
	s.mux.HandleFunc("POST /api/v1/pool/drain", func(w http.ResponseWriter, _ *http.Request) {
		st, err := s.mgr.DrainPool()
		writeResult(w, http.StatusOK, st, err)
	})

	// VMs CRUD & lifecycle
	s.mux.HandleFunc("GET /api/v1/vms", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListVMs())) })
	s.mux.HandleFunc("POST /api/v1/vms", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.CreateVMRequest) (*model.VM, error) {
		return s.mgr.CreateVM(req)
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}", vmActionHandler(s.mgr.GetVM))
	s.mux.HandleFunc("PATCH /api/v1/vms/{name}", jsonHandler(http.StatusOK, func(r *http.Request, req model.UpdateVMRequest) (*model.VM, error) {
		return s.mgr.UpdateVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}", s.handleDeleteVM)

	s.mux.HandleFunc("POST /api/v1/vms/{name}/start", vmActionHandler(s.mgr.StartVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/stop", s.handleStopVM)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/restart", vmActionHandler(s.mgr.RestartVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/pause", vmActionHandler(s.mgr.PauseVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/resume", vmActionHandler(s.mgr.ResumeVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/clone", jsonHandler(http.StatusCreated, func(r *http.Request, req model.CloneVMRequest) (*model.VM, error) {
		return s.mgr.CloneVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/seal", jsonHandler(http.StatusCreated, func(r *http.Request, req model.SealVMRequest) (*model.Image, error) {
		return s.mgr.SealVM(r.PathValue("name"), req)
	}))

	// Gliff & logs
	s.mux.HandleFunc("GET /api/v1/vms/{name}/gliff", func(w http.ResponseWriter, r *http.Request) {
		info, err := s.mgr.GliffInfo(r.PathValue("name"))
		writeResult(w, http.StatusOK, info, err)
	})
	s.mux.HandleFunc("POST /api/v1/vms/{name}/gliff", s.handleLaunchGliff)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/logs", s.handleVMLogs)

	// Snapshots
	s.mux.HandleFunc("GET /api/v1/vms/{name}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		snaps, err := s.mgr.ListSnapshots(r.PathValue("name"))
		writeResult(w, http.StatusOK, nonNilSlice(snaps), err)
	})
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots", s.handleCreateSnapshot)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots/{snap}/restore", func(w http.ResponseWriter, r *http.Request) {
		name, snap := r.PathValue("name"), r.PathValue("snap")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "vm": name, "restored": snap}, s.mgr.RestoreSnapshot(name, snap))
	})
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}/snapshots/{snap}", func(w http.ResponseWriter, r *http.Request) {
		name, snap := r.PathValue("name"), r.PathValue("snap")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "vm": name, "deleted": snap}, s.mgr.DeleteSnapshot(name, snap))
	})

	// Images
	s.mux.HandleFunc("GET /api/v1/images", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListImages())) })
	s.mux.HandleFunc("POST /api/v1/images/import", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.ImportImageRequest) (*model.Image, error) {
		return s.mgr.ImportImage(req)
	}))
	s.mux.HandleFunc("DELETE /api/v1/images/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "deleted": name}, s.mgr.DeleteImage(name))
	})
	s.mux.HandleFunc("GET /api/v1/images/prep-script", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"script": s.mgr.PrepScript()})
	})

	// WebSockets
	s.mux.HandleFunc("GET /api/v1/ws/events", s.handleWSEvents)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/ws/terminal", s.handleWSTerminal)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/ws/vnc", s.handleWSVNC)

	// Embedded Web UI SPA (keeping unknown /api/ paths as JSON 404s)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "api endpoint not found")
			return
		}
		if s.ui == nil {
			http.NotFound(w, r)
			return
		}
		s.ui.ServeHTTP(w, r)
	})
}

// ListenAndServe starts both the TCP HTTP listener and the local Unix domain socket listener,
// blocking until ctx is canceled or a listener fails.
func (s *Server) ListenAndServe(ctx context.Context) error {
	cfg := s.mgr.Config()

	tcpLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen tcp %s: %w", cfg.ListenAddr, err)
	}
	defer tcpLn.Close()

	var unixLn net.Listener
	if cfg.SocketPath != "" {
		sockDir := filepath.Dir(cfg.SocketPath)
		if err := os.MkdirAll(sockDir, 0o700); err != nil {
			return fmt.Errorf("create socket dir: %w", err)
		}
		_ = os.Chmod(sockDir, 0o700)
		if conn, dialErr := net.DialTimeout("unix", cfg.SocketPath, 300*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return fmt.Errorf("another omamox daemon is already listening on %s", cfg.SocketPath)
		}
		_ = os.Remove(cfg.SocketPath)
		unixLn, err = net.Listen("unix", cfg.SocketPath)
		if err != nil {
			return fmt.Errorf("listen unix %s: %w", cfg.SocketPath, err)
		}
		_ = os.Chmod(cfg.SocketPath, 0o600)
		defer func() {
			_ = unixLn.Close()
			_ = os.Remove(cfg.SocketPath)
		}()
	}

	tcpSrv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 15 * time.Second}
	unixSrv := &http.Server{Handler: s.unixHandler(), ReadHeaderTimeout: 15 * time.Second}

	errCh := make(chan error, 2)
	go func() {
		if err := tcpSrv.Serve(tcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("tcp serve: %w", err)
		}
	}()
	if unixLn != nil {
		go func() {
			if err := unixSrv.Serve(unixLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("unix serve: %w", err)
			}
		}()
	}

	shutdownAll := func(timeout time.Duration) {
		s.stopOnce.Do(func() { close(s.stopCh) })
		shutCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		_ = tcpSrv.Shutdown(shutCtx)
		if unixLn != nil {
			_ = unixSrv.Shutdown(shutCtx)
		}
	}

	select {
	case <-ctx.Done():
		shutdownAll(5 * time.Second)
		return nil
	case err := <-errCh:
		shutdownAll(3 * time.Second)
		return err
	}
}

// --- Custom REST Handlers ---

func (s *Server) handleDeleteVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if queryBool(r, "force") {
		_, _ = s.mgr.StopVM(name, true)
	}
	writeResult(w, http.StatusOK, map[string]any{"ok": true, "deleted": name}, s.mgr.DeleteVM(name))
}

func (s *Server) handleStopVM(w http.ResponseWriter, r *http.Request) {
	force := queryBool(r, "force")
	if !force {
		var body struct {
			Force bool `json:"force"`
		}
		if err := decodeOptionalJSON(r, &body); err == nil && body.Force {
			force = true
		}
	}
	vm, err := s.mgr.StopVM(r.PathValue("name"), force)
	writeResult(w, http.StatusOK, vm, err)
}

func (s *Server) handleLaunchGliff(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Headless bool `json:"headless"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.mgr.LaunchGliff(r.PathValue("name"), body.Headless)
	if err != nil && info != nil && !info.GliffAvailable {
		writeJSON(w, http.StatusOK, info)
		return
	}
	writeResult(w, http.StatusOK, info, err)
}

func (s *Server) handleVMLogs(w http.ResponseWriter, r *http.Request) {
	lines := parseClampedInt(r.URL.Query().Get("lines"), 200, 1, 2000)
	logs, err := s.mgr.VMLogs(r.PathValue("name"), lines)
	writeResult(w, http.StatusOK, map[string]string{"logs": logs}, err)
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	snap, err := s.mgr.CreateSnapshot(r.PathValue("name"), body.Name)
	writeResult(w, http.StatusCreated, snap, err)
}

// --- WebSocket Handlers ---

func (s *Server) handleWSEvents(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()

	evCh, unsub := s.mgr.Subscribe()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	sendHostStats := func() error {
		return conn.WriteJSON(model.Event{
			Type:      "host.stats",
			Timestamp: time.Now().UTC(),
			Payload:   s.mgr.HostInfo(),
		})
	}
	if err := sendHostStats(); err != nil {
		return
	}

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-s.stopCh:
			return
		case ev, ok := <-evCh:
			if !ok || conn.WriteJSON(ev) != nil {
				return
			}
		case <-ticker.C:
			if sendHostStats() != nil {
				return
			}
		}
	}
}

type terminalControlMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type wsFrame struct {
	op   byte
	data []byte
	err  error
}

func (s *Server) handleWSTerminal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "ssh"
	}
	cols := parseClampedInt(r.URL.Query().Get("cols"), 120, 20, 500)
	rows := parseClampedInt(r.URL.Query().Get("rows"), 36, 5, 200)

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()

	vm, err := s.mgr.GetVM(name)
	if err != nil {
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Instance %q not found.\x1b[0m\r\n", name)))
		return
	}

	switch mode {
	case "serial":
		s.bridgeSerialTerminal(conn, vm)
	case "ssh":
		s.bridgeSSHTerminal(conn, vm, uint16(cols), uint16(rows))
	default:
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Unknown terminal mode %q (expected ssh or serial).\x1b[0m\r\n", mode)))
	}
}

func (s *Server) bridgeSerialTerminal(conn *ws.Conn, vm *model.VM) {
	paths := s.mgr.VMPaths(vm.Name)
	sock, err := net.DialTimeout("unix", paths.SerialSock, 2*time.Second)
	if err != nil {
		msg := fmt.Sprintf(
			"\r\n\x1b[1;33m● Serial console unavailable for %q\x1b[0m\r\n"+
				"\x1b[2m  State: %s (%v)\x1b[0m\r\n"+
				"\x1b[36m  Tip:\x1b[0m Start the instance if stopped, or close any other attached serial console.\r\n",
			vm.Name, vm.State, err,
		)
		_ = conn.WriteBinary([]byte(msg))
		return
	}
	defer sock.Close()
	s.bridgeStream(conn, sock, 16384, isTerminalControl)
}

func (s *Server) bridgeSSHTerminal(conn *ws.Conn, vm *model.VM, cols, rows uint16) {
	if vm.State != model.StateRunning && vm.State != model.StateStarting {
		msg := fmt.Sprintf(
			"\r\n\x1b[1;33m● Instance %q is currently %s.\x1b[0m\r\n"+
				"\x1b[2m  Start the instance first, then click Reconnect.\x1b[0m\r\n",
			vm.Name, vm.State,
		)
		_ = conn.WriteBinary([]byte(msg))
		return
	}

	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		msg := "\r\n\x1b[1;31m✖ OpenSSH client (`ssh`) not found on host.\x1b[0m\r\n" +
			"\x1b[36m  Fix:\x1b[0m sudo pacman -S openssh  (or switch to Serial Console)\r\n"
		_ = conn.WriteBinary([]byte(msg))
		return
	}

	// Pump inbound WebSocket frames into a channel so we can cancel the boot-wait
	// immediately on disconnect and capture live terminal resizes before SSH spawns.
	wsCh := make(chan wsFrame, 16)
	go func() {
		defer close(wsCh)
		for {
			op, data, rerr := conn.ReadMessage()
			wsCh <- wsFrame{op: op, data: data, err: rerr}
			if rerr != nil {
				return
			}
		}
	}()

	// Zero-friction auto-connect: wait up to 20s for bridge IP + SSH port to accept
	// before spawning ssh, showing an inline spinner only when the port isn't immediately ready.
	var ready bool
	ready, cols, rows = s.waitForSSHReady(conn, vm, cols, rows, wsCh)
	if !ready {
		return
	}

	sshCfgPath := s.mgr.SSHKeyInfo().SSHConfigPath
	alias := "omamox-" + vm.Name

	args := []string{"-tt"}
	if sshCfgPath != "" {
		args = append(args, "-F", sshCfgPath)
	}
	args = append(args,
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		alias,
	)

	cmd := exec.Command(sshBin, args...)
	cmd.Env = append(filterEnv(os.Environ(), "TERM", "COLORTERM"),
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
	)

	startedAt := time.Now()
	master, err := pty.Start(cmd, cols, rows)
	if err != nil {
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Failed to allocate PTY for SSH: %v\x1b[0m\r\n", err)))
		return
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			if cmd.Process != nil {
				pid := cmd.Process.Pid
				_ = syscall.Kill(-pid, syscall.SIGHUP)
				_ = syscall.Kill(-pid, syscall.SIGTERM)
			}
			_ = master.Close()
		})
	}
	defer cleanup()
	defer s.watchStop(func() { cleanup(); _ = conn.Close() })()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 16384)
		for {
			n, rerr := master.Read(buf)
			if n > 0 && conn.WriteBinary(buf[:n]) != nil {
				cleanup()
				return
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		<-readDone
		if err != nil && time.Since(startedAt) < 10*time.Second {
			hint := fmt.Sprintf(
				"\r\n\x1b[1;33m● SSH session to %s ended (%v)\x1b[0m\r\n"+
					"\x1b[2m  The VM may still be booting sshd or waiting for first-boot provisioning.\x1b[0m\r\n"+
					"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m to watch boot progress, or click \x1b[1mReconnect\x1b[0m in a few seconds.\r\n",
				alias, err,
			)
			_ = conn.WriteBinary([]byte(hint))
		}
		_ = conn.Close()
		waitDone <- err
	}()

	stopChild := func() {
		cleanup()
		if cmd.Process != nil {
			select {
			case <-waitDone:
			case <-time.After(1500 * time.Millisecond):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-waitDone
			}
		}
	}

	for {
		msg, ok := <-wsCh
		if !ok || msg.err != nil {
			stopChild()
			return
		}
		if msg.op == ws.OpText && len(msg.data) > 0 && msg.data[0] == '{' {
			var ctrl terminalControlMsg
			if json.Unmarshal(msg.data, &ctrl) == nil {
				switch ctrl.Type {
				case "resize":
					if ctrl.Cols > 0 && ctrl.Rows > 0 {
						c := min(max(ctrl.Cols, 20), 500)
						r := min(max(ctrl.Rows, 5), 200)
						_ = pty.SetSize(master, uint16(c), uint16(r))
					}
					continue
				case "ping":
					_ = conn.WriteJSON(map[string]string{"type": "pong"})
					continue
				}
			}
		}
		if len(msg.data) > 0 {
			if _, werr := master.Write(msg.data); werr != nil {
				stopChild()
				return
			}
		}
	}
}

var sshWaitTimeout = 20 * time.Second

func (s *Server) waitForSSHReady(
	conn *ws.Conn,
	vm *model.VM,
	cols, rows uint16,
	wsCh <-chan wsFrame,
) (bool, uint16, uint16) {
	// Fast path: if SSH is already answering, connect immediately with zero spinner output.
	if addr := vmSSHAddr(vm); addr != "" && ProbeSSHReady(addr, 350*time.Millisecond) {
		return true, cols, rows
	}

	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	start := time.Now()
	deadline := start.Add(sshWaitTimeout)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	frameIdx := 0
	showedSpinner := false
	cur := vm

	for {
		if latest, err := s.mgr.GetVM(cur.Name); err == nil {
			cur = latest
		}
		if cur.State != model.StateRunning && cur.State != model.StateStarting {
			if showedSpinner {
				_ = conn.WriteBinary([]byte("\r\x1b[2K"))
			}
			_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;33m● Instance %q is %s.\x1b[0m\r\n", cur.Name, cur.State)))
			return false, cols, rows
		}

		addr := vmSSHAddr(cur)
		if addr != "" && ProbeSSHReady(addr, 350*time.Millisecond) {
			if showedSpinner {
				_ = conn.WriteBinary([]byte("\r\x1b[2K"))
			}
			return true, cols, rows
		}

		if time.Now().After(deadline) {
			if showedSpinner {
				_ = conn.WriteBinary([]byte("\r\x1b[2K"))
			}
			hint := fmt.Sprintf(
				"\r\n\x1b[1;33m● %s SSH did not respond within %s.\x1b[0m\r\n"+
					"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m to inspect boot progress, or click \x1b[1mReconnect\x1b[0m.\r\n",
				cur.Name, sshWaitTimeout.Round(time.Second),
			)
			if cur.NetworkMode == "bridge" && len(cur.GuestIPs) == 0 {
				hint = fmt.Sprintf(
					"\r\n\x1b[1;33m● Guest IP for bridge-mode instance %q not yet reported by qemu-guest-agent.\x1b[0m\r\n"+
						"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m or click \x1b[1mReconnect\x1b[0m once booted.\r\n",
					cur.Name,
				)
			}
			_ = conn.WriteBinary([]byte(hint))
			return false, cols, rows
		}

		elapsed := time.Since(start).Seconds()
		label := "SSH"
		if cur.NetworkMode == "bridge" && len(cur.GuestIPs) == 0 {
			label = "guest IP"
		}
		status := fmt.Sprintf("\r\x1b[2K\x1b[36m%s Waiting for %s %s (%.1fs)...\x1b[0m", frames[frameIdx%len(frames)], cur.Name, label, elapsed)
		if err := conn.WriteBinary([]byte(status)); err != nil {
			return false, cols, rows
		}
		showedSpinner = true
		frameIdx++

		select {
		case <-s.stopCh:
			return false, cols, rows
		case msg, ok := <-wsCh:
			if !ok || msg.err != nil {
				return false, cols, rows
			}
			if msg.op == ws.OpText && len(msg.data) > 0 && msg.data[0] == '{' {
				var ctrl terminalControlMsg
				if json.Unmarshal(msg.data, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
					cols = uint16(min(max(ctrl.Cols, 20), 500))
					rows = uint16(min(max(ctrl.Rows, 5), 200))
				}
			}
		case <-ticker.C:
		}
	}
}

// vmSSHAddr returns the TCP host:port of a VM's SSH endpoint, or "" if not yet known.
func vmSSHAddr(vm *model.VM) string {
	if vm == nil {
		return ""
	}
	if vm.NetworkMode == "bridge" {
		if len(vm.GuestIPs) == 0 {
			return ""
		}
		return net.JoinHostPort(vm.GuestIPs[0], "22")
	}
	if vm.SSHPort > 0 {
		return fmt.Sprintf("127.0.0.1:%d", vm.SSHPort)
	}
	return ""
}

// ProbeSSHReady dials addr over TCP and verifies an OpenSSH banner ("SSH-") is emitted,
// which reliably distinguishes an active guest sshd from QEMU user-mode slirp port forwarding
// closing immediately while the guest is still booting.
func ProbeSSHReady(addr string, timeout time.Duration) bool {
	if addr == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [4]byte
	n, err := io.ReadFull(conn, hdr[:])
	return err == nil && n == 4 && string(hdr[:]) == "SSH-"
}

func (s *Server) handleWSVNC(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.mgr.GetVM(name); err != nil {
		writeBackendError(w, err)
		return
	}

	vncConn, err := net.DialTimeout("unix", s.mgr.VMPaths(name).VNCSock, 3*time.Second)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Sprintf("vnc socket unavailable for %s: %v", name, err))
		return
	}
	defer vncConn.Close()

	wsConn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer wsConn.Close()
	s.bridgeStream(wsConn, vncConn, 32768, nil)
}

// bridgeStream pumps binary WebSocket frames bidirectionally with rw, tearing down cleanly on
// either peer closing or daemon shutdown. If onText returns true, that text frame is swallowed.
func (s *Server) bridgeStream(conn *ws.Conn, rw io.ReadWriteCloser, bufSize int, onText func([]byte) bool) {
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			_ = rw.Close()
			_ = conn.Close()
		})
	}
	defer s.watchStop(closeBoth)()

	go func() {
		defer closeBoth()
		buf := make([]byte, bufSize)
		for {
			n, err := rw.Read(buf)
			if n > 0 && conn.WriteBinary(buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		op, data, err := conn.ReadMessage()
		if err != nil {
			closeBoth()
			return
		}
		if op == ws.OpText && onText != nil && onText(data) {
			continue
		}
		if len(data) > 0 {
			if _, werr := rw.Write(data); werr != nil {
				closeBoth()
				return
			}
		}
	}
}

// watchStop invokes fn if the server shuts down before the returned cancel function is called.
func (s *Server) watchStop(fn func()) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-s.stopCh:
			fn()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// --- Helpers ---

func vmActionHandler(fn func(string) (*model.VM, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vm, err := fn(r.PathValue("name"))
		writeResult(w, http.StatusOK, vm, err)
	}
}

func jsonHandler[Req, Resp any](status int, fn func(*http.Request, Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		resp, err := fn(r, req)
		writeResult(w, status, resp, err)
	}
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeResult(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("omamox api: encode json: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeBackendError(w http.ResponseWriter, err error) {
	msg := err.Error()
	low := strings.ToLower(msg)
	status := http.StatusInternalServerError
	switch {
	case strings.Contains(low, "not found"):
		status = http.StatusNotFound
	case strings.Contains(low, "already exists"),
		strings.Contains(low, "conflict"),
		strings.Contains(low, "must be stopped"),
		strings.Contains(low, "already running"),
		strings.Contains(low, "not running"),
		strings.Contains(low, "not paused"),
		strings.Contains(low, "in use"):
		status = http.StatusConflict
	case strings.Contains(low, "invalid"),
		strings.Contains(low, "required"),
		strings.Contains(low, "empty"),
		strings.Contains(low, "unknown preset"),
		strings.Contains(low, "unknown mode"):
		status = http.StatusBadRequest
	}
	writeError(w, status, msg)
}

func queryBool(r *http.Request, key string) bool {
	v := r.URL.Query().Get(key)
	return v == "true" || v == "1"
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func isTerminalControl(data []byte) bool {
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	var ctrl terminalControlMsg
	return json.Unmarshal(data, &ctrl) == nil && (ctrl.Type == "resize" || ctrl.Type == "ping")
}

func parseClampedInt(raw string, def, minVal, maxVal int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return min(max(n, minVal), maxVal)
}

func filterEnv(env []string, dropKeys ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		drop := false
		for _, k := range dropKeys {
			if strings.HasPrefix(kv, k+"=") {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}
