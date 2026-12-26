package manager

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

const (
	mouseClickHold      = 15 * time.Millisecond
	mouseDoubleClickGap = 40 * time.Millisecond
	mouseDragStepDelay  = 10 * time.Millisecond
	mouseDragSteps      = 8
	maxMouseScrollSteps = 100
	waitPollInterval    = 200 * time.Millisecond
	defaultWaitTimeout  = 60
	maxWaitTimeout      = 600
)

// MouseVM injects absolute mouse input into a running VM via QMP input-send-event
// (backed by QEMU's usb-tablet device). When req.Normalized is false, pixel coordinates
// are scaled against the live framebuffer width and height read from a quick screendump header.
func (m *Manager) MouseVM(name string, req model.MouseRequest) error {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "double-click" {
		action = "double_click"
	}
	switch action {
	case "click", "double_click", "move", "down", "up", "scroll", "drag":
	default:
		return fmt.Errorf("%w: unsupported mouse action %q (expected click, double_click, move, down, up, scroll, drag)", ErrInvalid, req.Action)
	}

	btn := strings.ToLower(strings.TrimSpace(req.Button))
	if btn == "" {
		btn = "left"
	}
	switch btn {
	case "left", "middle", "right":
	default:
		return fmt.Errorf("%w: unsupported mouse button %q (expected left, middle, right)", ErrInvalid, req.Button)
	}

	if action == "scroll" {
		if req.ScrollY == 0 {
			return fmt.Errorf("%w: scroll_y must be non-zero for scroll action", ErrInvalid)
		}
		if req.ScrollY < -maxMouseScrollSteps || req.ScrollY > maxMouseScrollSteps {
			return fmt.Errorf("%w: scroll_y must be between %d and %d", ErrInvalid, -maxMouseScrollSteps, maxMouseScrollSteps)
		}
	}

	if err := validateMouseCoord("x", req.X, req.Normalized); err != nil {
		return err
	}
	if err := validateMouseCoord("y", req.Y, req.Normalized); err != nil {
		return err
	}
	if action == "drag" {
		if err := validateMouseCoord("to_x", req.ToX, req.Normalized); err != nil {
			return err
		}
		if err := validateMouseCoord("to_y", req.ToY, req.Normalized); err != nil {
			return err
		}
	}

	paths, err := m.runningVMPathsForQMP(name)
	if err != nil {
		return err
	}

	qmp, err := qemu.DialQMP(paths.QMPSock, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect qmp for mouse: %w", err)
	}
	defer qmp.Close()

	needPos := action != "scroll" || req.X != 0 || req.Y != 0
	var ax, ay, toAX, toAY int
	if needPos {
		var fbW, fbH int
		if !req.Normalized {
			fbW, fbH, err = framebufferSize(qmp, paths.RunDir)
			if err != nil {
				return fmt.Errorf("read framebuffer size for mouse scaling: %w", err)
			}
		}
		ax = scaleMouseCoord(req.X, fbW, req.Normalized)
		ay = scaleMouseCoord(req.Y, fbH, req.Normalized)
		if action == "drag" {
			toAX = scaleMouseCoord(req.ToX, fbW, req.Normalized)
			toAY = scaleMouseCoord(req.ToY, fbH, req.Normalized)
		}
	}

	switch action {
	case "move":
		return qmp.MouseMove(ax, ay)

	case "down":
		if err := qmp.MouseMove(ax, ay); err != nil {
			return err
		}
		return qmp.MouseButton(btn, true)

	case "up":
		if err := qmp.MouseMove(ax, ay); err != nil {
			return err
		}
		return qmp.MouseButton(btn, false)

	case "click":
		if err := qmp.MouseMove(ax, ay); err != nil {
			return err
		}
		return mouseClickOnce(qmp, btn)

	case "double_click":
		if err := qmp.MouseMove(ax, ay); err != nil {
			return err
		}
		if err := mouseClickOnce(qmp, btn); err != nil {
			return err
		}
		time.Sleep(mouseDoubleClickGap)
		return mouseClickOnce(qmp, btn)

	case "scroll":
		if needPos {
			if err := qmp.MouseMove(ax, ay); err != nil {
				return err
			}
		}
		wheelBtn := "wheel-up"
		steps := req.ScrollY
		if steps < 0 {
			wheelBtn = "wheel-down"
			steps = -steps
		}
		for range steps {
			if err := qmp.MouseButton(wheelBtn, true); err != nil {
				return err
			}
			if err := qmp.MouseButton(wheelBtn, false); err != nil {
				return err
			}
		}
		return nil

	case "drag":
		if err := qmp.MouseMove(ax, ay); err != nil {
			return err
		}
		if err := qmp.MouseButton(btn, true); err != nil {
			return err
		}
		for i := 1; i <= mouseDragSteps; i++ {
			t := float64(i) / float64(mouseDragSteps)
			cx := ax + int(math.Round(float64(toAX-ax)*t))
			cy := ay + int(math.Round(float64(toAY-ay)*t))
			time.Sleep(mouseDragStepDelay)
			if err := qmp.MouseMove(cx, cy); err != nil {
				_ = qmp.MouseButton(btn, false)
				return err
			}
		}
		time.Sleep(mouseClickHold)
		return qmp.MouseButton(btn, false)
	}
	return nil
}

func mouseClickOnce(qmp *qemu.QMPClient, btn string) error {
	if err := qmp.MouseButton(btn, true); err != nil {
		return err
	}
	time.Sleep(mouseClickHold)
	return qmp.MouseButton(btn, false)
}

func validateMouseCoord(label string, v float64, normalized bool) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("%w: %s must be a finite number", ErrInvalid, label)
	}
	if v < 0 {
		return fmt.Errorf("%w: %s must be non-negative", ErrInvalid, label)
	}
	if normalized && v > 1 {
		return fmt.Errorf("%w: normalized %s must be in [0, 1]", ErrInvalid, label)
	}
	return nil
}

func scaleMouseCoord(v float64, dim int, normalized bool) int {
	var frac float64
	if normalized {
		frac = v
	} else {
		if dim <= 1 {
			return 0
		}
		frac = v / float64(dim-1)
	}
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	return int(math.Round(frac * float64(qemu.MouseAbsMax)))
}

func framebufferSize(qmp *qemu.QMPClient, runDir string) (int, int, error) {
	tmpFile, err := os.CreateTemp(runDir, ".fbsize-*.ppm")
	if err != nil {
		return 0, 0, fmt.Errorf("create temp screendump file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := qmp.Screendump(tmpPath); err != nil {
		return 0, 0, fmt.Errorf("qmp screendump: %w", err)
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return 0, 0, fmt.Errorf("open screendump: %w", err)
	}
	defer f.Close()

	// Only read the PPM header (first 4 KiB is plenty even with comments).
	hdr := make([]byte, 4096)
	n, rerr := f.Read(hdr)
	if rerr != nil && rerr != io.EOF {
		return 0, 0, fmt.Errorf("read screendump header: %w", rerr)
	}
	w, h, _, _, err := parsePPMHeader(hdr[:n])
	if err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

// WaitVM polls until a VM reaches the requested condition ("running", "agent", or "ssh")
// or until timeout/context cancellation.
func (m *Manager) WaitVM(ctx context.Context, name string, req model.WaitRequest) (*model.WaitResult, error) {
	cond := strings.ToLower(strings.TrimSpace(req.For))
	switch cond {
	case "", "agent", "guest-agent", "qga":
		cond = "agent"
	case "running", "ssh":
	default:
		return nil, fmt.Errorf("%w: invalid wait condition %q (expected agent, running, or ssh)", ErrInvalid, req.For)
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultWaitTimeout
	} else if timeoutSec > maxWaitTimeout {
		timeoutSec = maxWaitTimeout
	}

	start := time.Now()
	deadline := start.Add(time.Duration(timeoutSec) * time.Second)

	for {
		vm, err := m.GetVM(name)
		if err != nil {
			return nil, err
		}

		ready := false
		if vm.State == model.StateRunning {
			switch cond {
			case "running":
				ready = true
			case "agent":
				paths := m.vmPathsFor(vm)
				ready = m.guestPing(paths.QGASock, 500*time.Millisecond) == nil
			case "ssh":
				if entry, ok := m.sshEntryForVM(vm); ok {
					addr := net.JoinHostPort(entry.HostName, strconv.Itoa(entry.Port))
					ready = m.probeSSH(addr, 350*time.Millisecond)
				}
			}
		}

		if ready {
			return &model.WaitResult{
				VM:        vm.Name,
				For:       cond,
				Ready:     true,
				ElapsedMs: time.Since(start).Milliseconds(),
				State:     vm.State,
			}, nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("%w: vm %q not ready for %q after %ds (state=%s)", ErrTimeout, name, cond, timeoutSec, vm.State)
		}

		sleep := min(waitPollInterval, remaining)
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-m.stopCh:
			timer.Stop()
			return nil, fmt.Errorf("manager shutting down while waiting for vm %q", name)
		case <-timer.C:
		}
	}
}

func (m *Manager) probeSSH(addr string, timeout time.Duration) bool {
	if m.ops.probeSSH != nil {
		return m.ops.probeSSH(addr, timeout)
	}
	return probeSSHReady(addr, timeout)
}

func probeSSHReady(addr string, timeout time.Duration) bool {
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

func (m *Manager) guestFileRead(sockPath, path string, maxBytes int, timeout time.Duration) ([]byte, error) {
	if m.ops.guestFileRead != nil {
		return m.ops.guestFileRead(sockPath, path, maxBytes, timeout)
	}
	return qemu.GuestFileRead(sockPath, path, maxBytes, timeout)
}

func (m *Manager) guestFileWrite(sockPath, path string, data []byte, appendMode bool, timeout time.Duration) (int, error) {
	if m.ops.guestFileWrite != nil {
		return m.ops.guestFileWrite(sockPath, path, data, appendMode, timeout)
	}
	return qemu.GuestFileWrite(sockPath, path, data, appendMode, timeout)
}

func (m *Manager) runningVMPathsForQGA(name string) (qemu.VMPaths, error) {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return qemu.VMPaths{}, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State != model.StateRunning {
		return qemu.VMPaths{}, fmt.Errorf("%w: vm %q is not running (state=%s)", ErrConflict, name, vm.State)
	}
	return m.vmPathsFor(vm), nil
}

func validateGuestFilePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("%w: path is required", ErrInvalid)
	}
	if strings.ContainsAny(p, "\r\n\x00") {
		return "", fmt.Errorf("%w: invalid guest file path", ErrInvalid)
	}
	return p, nil
}

// ReadGuestFile reads a file from inside a running VM via QEMU Guest Agent, capped at 2 MiB.
func (m *Manager) ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error) {
	cleanPath, err := validateGuestFilePath(path)
	if err != nil {
		return nil, err
	}
	paths, err := m.runningVMPathsForQGA(name)
	if err != nil {
		return nil, err
	}
	data, err := m.guestFileRead(paths.QGASock, cleanPath, qemu.MaxGuestFileBytes, 15*time.Second)
	if err != nil {
		return nil, err
	}
	content := string(data)
	if asBase64 {
		content = base64.StdEncoding.EncodeToString(data)
	}
	return &model.GuestFileResponse{
		Path:      cleanPath,
		Content:   content,
		Base64:    asBase64,
		SizeBytes: len(data),
	}, nil
}

// WriteGuestFile writes a file inside a running VM via QEMU Guest Agent, capped at 2 MiB.
func (m *Manager) WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error) {
	cleanPath, err := validateGuestFilePath(req.Path)
	if err != nil {
		return nil, err
	}
	var data []byte
	if req.Base64 {
		data, err = base64.StdEncoding.DecodeString(req.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid base64 content: %v", ErrInvalid, err)
		}
	} else {
		data = []byte(req.Content)
	}
	if len(data) > qemu.MaxGuestFileBytes {
		return nil, fmt.Errorf("%w: content exceeds %d byte limit", ErrInvalid, qemu.MaxGuestFileBytes)
	}
	paths, err := m.runningVMPathsForQGA(name)
	if err != nil {
		return nil, err
	}
	written, err := m.guestFileWrite(paths.QGASock, cleanPath, data, req.Append, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return &model.GuestFileResponse{
		Path:      cleanPath,
		SizeBytes: written,
	}, nil
}
