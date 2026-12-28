package ws

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// dialTestWS connects a raw TCP WebSocket client to an httptest.Server.
func dialTestWS(t *testing.T, srvURL string) (net.Conn, *bufio.Reader) {
	t.Helper()
	addr := strings.TrimPrefix(srvURL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	req := "GET /ws HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: keep-alive, Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	// RFC 6455 section 1.3 known test vector for key "dGhlIHNhbXBsZSBub25jZQ=="
	wantAccept := "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wantAccept {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, wantAccept)
	}
	return conn, br
}

func writeClientFrame(t *testing.T, w io.Writer, fin bool, opcode byte, payload []byte) {
	t.Helper()
	var hdr []byte
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	hdr = append(hdr, b0)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, 0x80|127)
		hdr = append(hdr, ext[:]...)
	}
	mask := [4]byte{0x37, 0xfa, 0x21, 0x3d}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i&3]
	}
	if _, err := w.Write(hdr); err != nil {
		t.Fatalf("write client frame hdr: %v", err)
	}
	if len(masked) > 0 {
		if _, err := w.Write(masked); err != nil {
			t.Fatalf("write client frame payload: %v", err)
		}
	}
}

func readServerFrame(t *testing.T, r *bufio.Reader) (byte, []byte) {
	t.Helper()
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		t.Fatalf("read server frame hdr: %v", err)
	}
	if hdr[1]&0x80 != 0 {
		t.Fatalf("server frames must not be masked")
	}
	op := hdr[0] & 0x0F
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			t.Fatalf("read 16-bit len: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			t.Fatalf("read 64-bit len: %v", err)
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		t.Fatalf("read server frame payload: %v", err)
	}
	return op, data
}

func TestUpgradeRejectsNonWS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := Upgrade(w, r)
		if err == nil {
			t.Error("expected error for plain HTTP GET")
		}
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("expected 426, got %d", resp.StatusCode)
	}
}

func TestEchoSmall16Bit64BitAndFragmentedWithPing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			op, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			if op == OpText {
				if err := c.WriteText(data); err != nil {
					return
				}
			} else {
				if err := c.WriteBinary(data); err != nil {
					return
				}
			}
		}
	}))
	defer srv.Close()

	conn, br := dialTestWS(t, srv.URL)
	defer conn.Close()

	// 1. Small text message (<126 bytes)
	writeClientFrame(t, conn, true, OpText, []byte("hello omamox"))
	op, got := readServerFrame(t, br)
	if op != OpText || string(got) != "hello omamox" {
		t.Fatalf("small text: op=%d got=%q", op, got)
	}

	// 2. 16-bit payload length (2000 bytes binary)
	big16 := bytes.Repeat([]byte{0xAB, 0xCD}, 1000)
	writeClientFrame(t, conn, true, OpBinary, big16)
	op, got = readServerFrame(t, br)
	if op != OpBinary || !bytes.Equal(got, big16) {
		t.Fatalf("16-bit binary mismatch: op=%d len=%d", op, len(got))
	}

	// 3. 64-bit payload length (70000 bytes binary)
	big64 := bytes.Repeat([]byte{0x42}, 70000)
	writeClientFrame(t, conn, true, OpBinary, big64)
	op, got = readServerFrame(t, br)
	if op != OpBinary || !bytes.Equal(got, big64) {
		t.Fatalf("64-bit binary mismatch: op=%d len=%d", op, len(got))
	}

	// 4. Fragmented message with interleaved Ping control frame
	writeClientFrame(t, conn, false, OpText, []byte("part1-"))
	writeClientFrame(t, conn, true, OpPing, []byte("ping-me"))
	writeClientFrame(t, conn, false, OpContinuation, []byte("part2-"))
	writeClientFrame(t, conn, true, OpContinuation, []byte("part3"))

	// Server must auto-reply Pong before final message echo
	op, got = readServerFrame(t, br)
	if op != OpPong || string(got) != "ping-me" {
		t.Fatalf("expected pong 'ping-me', got op=%d %q", op, got)
	}
	op, got = readServerFrame(t, br)
	if op != OpText || string(got) != "part1-part2-part3" {
		t.Fatalf("expected reassembled message, got op=%d %q", op, got)
	}

	// 5. Close handshake
	writeClientFrame(t, conn, true, OpClose, []byte{0x03, 0xe8})
	op, _ = readServerFrame(t, br)
	if op != OpClose {
		t.Fatalf("expected close echo, got op=%d", op)
	}
}

func TestConcurrentWritesAndJSON(t *testing.T) {
	const count = 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()

		var wg sync.WaitGroup
		for i := range count {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_ = c.WriteJSON(map[string]int{"i": idx})
			}(i)
		}
		wg.Wait()
		_, _, err = c.ReadMessage()
		if err != nil && !errors.Is(err, io.EOF) {
			return
		}
	}))
	defer srv.Close()

	conn, br := dialTestWS(t, srv.URL)
	defer conn.Close()

	for range count {
		op, data := readServerFrame(t, br)
		if op != OpText || !strings.HasPrefix(string(data), `{"i":`) {
			t.Fatalf("unexpected concurrent frame: op=%d data=%q", op, data)
		}
	}
}

func TestUpgradeRejectsCrossOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err == nil {
			c.Close()
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	req := "GET /ws HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Origin: https://evil.example\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS, got %d", resp.StatusCode)
	}
}

func TestRejectsUnmaskedAndOversizedControlFrame(t *testing.T) {
	errCh := make(chan error, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		_, _, err = c.ReadMessage()
		errCh <- err
	}))
	defer srv.Close()

	// 1. Unmasked client frame must be rejected
	conn, _ := dialTestWS(t, srv.URL)
	_, _ = conn.Write([]byte{0x81, 0x02, 'h', 'i'})
	conn.Close()
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "unmasked") {
		t.Fatalf("expected unmasked frame error, got %v", err)
	}

	// 2. Control frame with payload length 126 must be rejected before allocation
	conn2, _ := dialTestWS(t, srv.URL)
	_, _ = conn2.Write([]byte{0x89, 0x80 | 126, 0x00, 0x80, 0, 0, 0, 0})
	conn2.Close()
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "control frame") {
		t.Fatalf("expected invalid control frame error, got %v", err)
	}
}

func TestCloseDoesNotDeadlockBehindStalledWrite(t *testing.T) {
	serverPipe, clientPipe := net.Pipe()
	defer clientPipe.Close()

	c := &Conn{
		conn:           serverPipe,
		br:             bufio.NewReader(serverPipe),
		bw:             bufio.NewWriterSize(serverPipe, 64),
		maxMessageSize: defaultMaxMessageSize,
		writeTimeout:   10 * time.Second,
	}

	// Start a write that blocks because clientPipe never reads.
	writeErr := make(chan error, 1)
	go func() {
		writeErr <- c.WriteBinary(bytes.Repeat([]byte("x"), 512))
	}()

	// Wait briefly until the writer holds wmu and is blocked on serverPipe.Write.
	time.Sleep(30 * time.Millisecond)

	// Close() must return immediately and unblock the stalled writer.
	start := time.Now()
	_ = c.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close() stalled for %v behind blocked write", elapsed)
	}

	select {
	case err := <-writeErr:
		if err == nil {
			t.Fatal("expected stalled WriteBinary to fail after Close()")
		}
	case <-time.After(time.Second):
		t.Fatal("stalled WriteBinary did not unblock after Close()")
	}
}

func TestWriteFrameEnforcesDeadline(t *testing.T) {
	serverPipe, clientPipe := net.Pipe()
	defer serverPipe.Close()
	defer clientPipe.Close()

	c := &Conn{
		conn:           serverPipe,
		br:             bufio.NewReader(serverPipe),
		bw:             bufio.NewWriterSize(serverPipe, 64),
		maxMessageSize: defaultMaxMessageSize,
		writeTimeout:   80 * time.Millisecond,
	}

	start := time.Now()
	err := c.WriteBinary(bytes.Repeat([]byte("y"), 512))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected write timeout error on unconsumed pipe")
	}
	if elapsed > time.Second {
		t.Fatalf("write took %v, expected bounded writeTimeout", elapsed)
	}
}

func TestClientDialRoundTrip(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		conn, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WritePing([]byte("hi"))
		op, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if op == OpBinary {
			_ = conn.WriteBinary(append([]byte("echo:"), data...))
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	hdr := http.Header{"Authorization": []string{"Bearer secret-tok"}}
	cc, err := Dial(wsURL, hdr, 5*time.Second)
	if err != nil {
		t.Fatalf("ws.Dial: %v", err)
	}
	defer cc.Close()

	if err := cc.WriteBinary([]byte("hello-serial")); err != nil {
		t.Fatalf("WriteBinary: %v", err)
	}
	op, data, err := cc.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if op != OpBinary || string(data) != "echo:hello-serial" {
		t.Fatalf("unexpected echo: op=%d data=%q", op, string(data))
	}
	if gotAuth != "Bearer secret-tok" {
		t.Fatalf("server did not receive Authorization header: %q", gotAuth)
	}
}
