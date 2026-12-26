package manager

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

func TestMouseVMScalingAndActions(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "mouse-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Mock 1000x500 framebuffer PPM
	env.mu.Lock()
	env.qmpScreendumpPPM = buildTestPPM(1000, 500, 255, 0x10, 0x20, 0x30)
	env.mu.Unlock()

	resetEvents := func() {
		env.mu.Lock()
		env.qmpMouseEvents = nil
		env.qmpScreendumpCalls = 0
		env.mu.Unlock()
	}
	getEvents := func() ([][]mockMouseEvent, int) {
		env.mu.Lock()
		defer env.mu.Unlock()
		return append([][]mockMouseEvent(nil), env.qmpMouseEvents...), env.qmpScreendumpCalls
	}

	// 1. Pixel click at right/bottom corner (999, 499) -> (32767, 32767)
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "click", X: 999, Y: 499, Button: "right"}); err != nil {
		t.Fatalf("MouseVM pixel click: %v", err)
	}
	evs, dumps := getEvents()
	if dumps != 1 {
		t.Fatalf("expected 1 screendump for pixel click, got %d", dumps)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 QMP batches (move, down, up), got %d: %+v", len(evs), evs)
	}
	if evs[0][0].Value != qemu.MouseAbsMax || evs[0][1].Value != qemu.MouseAbsMax {
		t.Fatalf("expected corner (32767, 32767), got (%d, %d)", evs[0][0].Value, evs[0][1].Value)
	}
	if evs[1][0].Button != "right" || !evs[1][0].Down || evs[2][0].Button != "right" || evs[2][0].Down {
		t.Fatalf("unexpected button sequence: %+v", evs[1:])
	}

	// 2. Normalized move (0.5, 0.25) skips screendump and maps directly to 0..32767
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "move", X: 0.5, Y: 0.25, Normalized: true}); err != nil {
		t.Fatalf("MouseVM normalized move: %v", err)
	}
	evs, dumps = getEvents()
	if dumps != 0 {
		t.Fatalf("expected 0 screendumps for normalized move, got %d", dumps)
	}
	wantX := int(math.Round(0.5 * float64(qemu.MouseAbsMax)))
	wantY := int(math.Round(0.25 * float64(qemu.MouseAbsMax)))
	if len(evs) != 1 || evs[0][0].Value != wantX || evs[0][1].Value != wantY {
		t.Fatalf("expected normalized move (%d, %d), got %+v", wantX, wantY, evs)
	}

	// 3. double-click alias sends move + down/up + down/up
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "double-click", X: 0, Y: 0, Normalized: true}); err != nil {
		t.Fatalf("MouseVM double-click: %v", err)
	}
	evs, _ = getEvents()
	if len(evs) != 5 {
		t.Fatalf("expected 5 batches for double-click, got %d", len(evs))
	}

	// 4. down & up
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "down", X: 0.1, Y: 0.2, Normalized: true, Button: "middle"}); err != nil {
		t.Fatalf("MouseVM down: %v", err)
	}
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "up", X: 0.1, Y: 0.2, Normalized: true, Button: "middle"}); err != nil {
		t.Fatalf("MouseVM up: %v", err)
	}
	evs, _ = getEvents()
	if len(evs) != 4 || !evs[1][0].Down || evs[3][0].Down || evs[1][0].Button != "middle" {
		t.Fatalf("unexpected down/up sequence: %+v", evs)
	}

	// 5. scroll without coordinates skips screendump and emits wheel-down notches
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "scroll", ScrollY: -2}); err != nil {
		t.Fatalf("MouseVM scroll down: %v", err)
	}
	evs, dumps = getEvents()
	if dumps != 0 || len(evs) != 4 || evs[0][0].Button != "wheel-down" || !evs[0][0].Down || evs[1][0].Down {
		t.Fatalf("unexpected scroll down: dumps=%d evs=%+v", dumps, evs)
	}

	// 6. scroll with coordinates moves first then sends wheel-up
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "scroll", X: 500, Y: 250, ScrollY: 1}); err != nil {
		t.Fatalf("MouseVM scroll up at pos: %v", err)
	}
	evs, dumps = getEvents()
	if dumps != 1 || len(evs) != 3 || evs[1][0].Button != "wheel-up" || !evs[1][0].Down {
		t.Fatalf("unexpected scroll up at pos: dumps=%d evs=%+v", dumps, evs)
	}

	// 7. drag presses, interpolates steps, and releases
	resetEvents()
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "drag", X: 0.0, Y: 0.0, ToX: 1.0, ToY: 1.0, Normalized: true}); err != nil {
		t.Fatalf("MouseVM drag: %v", err)
	}
	evs, _ = getEvents()
	// move(start) + btn(down) + 8 interpolated moves + btn(up) = 11
	if len(evs) != 11 {
		t.Fatalf("expected 11 batches for drag, got %d", len(evs))
	}
	if !evs[1][0].Down || evs[len(evs)-2][0].Value != qemu.MouseAbsMax || evs[len(evs)-1][0].Down {
		t.Fatalf("unexpected drag endpoints: %+v", evs)
	}

	// 8. Validation errors
	for _, bad := range []model.MouseRequest{
		{Action: "teleport"},
		{Action: "click", Button: "side"},
		{Action: "click", X: -1, Y: 0},
		{Action: "click", X: 1.5, Y: 0.5, Normalized: true},
		{Action: "click", X: math.NaN(), Y: 0},
		{Action: "scroll", ScrollY: 0},
		{Action: "scroll", ScrollY: 101},
		{Action: "drag", X: 0, Y: 0, ToX: -5, ToY: 1},
	} {
		if err := m.MouseVM(vm.Name, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid for %+v, got %v", bad, err)
		}
	}

	// 9. Stopped VM returns ErrConflict
	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}
	if err := m.MouseVM(vm.Name, model.MouseRequest{Action: "click", X: 0.5, Y: 0.5, Normalized: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stopped VM, got %v", err)
	}
}

func TestWaitVM(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "wait-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// 1. Wait for running succeeds immediately
	res, err := m.WaitVM(context.Background(), vm.Name, model.WaitRequest{For: "running", TimeoutSec: 5})
	if err != nil || !res.Ready || res.For != "running" || res.State != model.StateRunning {
		t.Fatalf("WaitVM running: res=%+v err=%v", res, err)
	}

	// 2. Wait for agent retries until guestPing succeeds
	var attempts int32
	env.mu.Lock()
	env.guestPingFn = func(string) error {
		if atomic.AddInt32(&attempts, 1) < 2 {
			return errors.New("booting")
		}
		return nil
	}
	env.mu.Unlock()

	res, err = m.WaitVM(context.Background(), vm.Name, model.WaitRequest{For: "agent", TimeoutSec: 5})
	if err != nil || !res.Ready || res.For != "agent" || atomic.LoadInt32(&attempts) < 2 {
		t.Fatalf("WaitVM agent: res=%+v err=%v attempts=%d", res, err, attempts)
	}

	// 3. Wait for SSH succeeds against a mock TCP listener emitting OpenSSH banner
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
			_ = c.Close()
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	_, _ = m.store.UpdateVM(vm.Name, func(v *model.VM) error {
		v.SSHPort = port
		return nil
	})
	res, err = m.WaitVM(context.Background(), vm.Name, model.WaitRequest{For: "ssh", TimeoutSec: 5})
	if err != nil || !res.Ready || res.For != "ssh" {
		t.Fatalf("WaitVM ssh: res=%+v err=%v", res, err)
	}

	// 4. Context cancellation aborts wait promptly
	env.mu.Lock()
	env.guestPingFn = func(string) error { return errors.New("still down") }
	env.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := m.WaitVM(ctx, vm.Name, model.WaitRequest{For: "agent", TimeoutSec: 30}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline exceeded, got %v", err)
	}

	// 5. Timeout returns ErrTimeout
	if _, err := m.WaitVM(context.Background(), vm.Name, model.WaitRequest{For: "agent", TimeoutSec: 1}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}

	// 6. Invalid condition & missing VM
	if _, err := m.WaitVM(context.Background(), vm.Name, model.WaitRequest{For: "invalid"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad wait condition, got %v", err)
	}
	if _, err := m.WaitVM(context.Background(), "no-such-vm", model.WaitRequest{For: "running"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing VM, got %v", err)
	}
}

func TestReadAndWriteGuestFile(t *testing.T) {
	m, _ := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "file-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// 1. Text write + read + append
	wRes, err := m.WriteGuestFile(vm.Name, model.GuestFileRequest{
		Path:    "/tmp/hello.txt",
		Content: "hello ",
	})
	if err != nil || wRes.SizeBytes != 6 {
		t.Fatalf("WriteGuestFile text: res=%+v err=%v", wRes, err)
	}
	if _, err := m.WriteGuestFile(vm.Name, model.GuestFileRequest{
		Path:    "/tmp/hello.txt",
		Content: "omamox",
		Append:  true,
	}); err != nil {
		t.Fatalf("WriteGuestFile append: %v", err)
	}
	rRes, err := m.ReadGuestFile(vm.Name, "/tmp/hello.txt", false)
	if err != nil || rRes.Content != "hello omamox" || rRes.SizeBytes != 12 || rRes.Base64 {
		t.Fatalf("ReadGuestFile text: res=%+v err=%v", rRes, err)
	}

	// 2. Binary base64 write + base64 read
	bin := []byte{0x00, 0x01, 0x02, 0xff, 0xfe}
	if _, err := m.WriteGuestFile(vm.Name, model.GuestFileRequest{
		Path:    "/tmp/bin.dat",
		Content: base64.StdEncoding.EncodeToString(bin),
		Base64:  true,
	}); err != nil {
		t.Fatalf("WriteGuestFile base64: %v", err)
	}
	rbRes, err := m.ReadGuestFile(vm.Name, "/tmp/bin.dat", true)
	if err != nil || !rbRes.Base64 || rbRes.SizeBytes != len(bin) {
		t.Fatalf("ReadGuestFile base64: res=%+v err=%v", rbRes, err)
	}
	decoded, err := base64.StdEncoding.DecodeString(rbRes.Content)
	if err != nil || string(decoded) != string(bin) {
		t.Fatalf("decoded binary mismatch: %x vs %x (err=%v)", decoded, bin, err)
	}

	// 3. Validation errors: empty path, bad base64, > 2 MiB
	if _, err := m.ReadGuestFile(vm.Name, "", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty path, got %v", err)
	}
	if _, err := m.WriteGuestFile(vm.Name, model.GuestFileRequest{Path: "/tmp/x", Content: "!!!not-b64!!!", Base64: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad base64, got %v", err)
	}
	oversized := make([]byte, qemu.MaxGuestFileBytes+1)
	if _, err := m.WriteGuestFile(vm.Name, model.GuestFileRequest{Path: "/tmp/big", Content: string(oversized)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for >2 MiB write, got %v", err)
	}

	// 4. Stopped VM returns ErrConflict
	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}
	if _, err := m.ReadGuestFile(vm.Name, "/tmp/hello.txt", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stopped VM, got %v", err)
	}
}
