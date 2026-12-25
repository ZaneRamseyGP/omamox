package ws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RFC 6455 opcodes.
const (
	OpContinuation byte = 0x0
	OpText         byte = 0x1
	OpBinary       byte = 0x2
	OpClose        byte = 0x8
	OpPing         byte = 0x9
	OpPong         byte = 0xA
)

const (
	wsGUID                = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	defaultMaxMessageSize = 16 << 20 // 16 MiB
	defaultWriteTimeout   = 10 * time.Second
	closeWriteTimeout     = 2 * time.Second
)

var (
	// ErrMessageTooLarge is returned when an incoming frame or fragmented message exceeds the limit.
	ErrMessageTooLarge = errors.New("ws: message too large")
	// ErrClosed is returned when writing to a closed connection.
	ErrClosed = errors.New("ws: connection closed")
)

// Conn represents a server-side RFC 6455 WebSocket connection.
// Concurrent calls to Write* and Close are safe; ReadMessage should be called by one goroutine.
type Conn struct {
	conn   net.Conn
	br     *bufio.Reader
	bw     *bufio.Writer
	wmu    sync.Mutex
	closed atomic.Bool

	maxMessageSize int64
	writeTimeout   time.Duration
}

// Upgrade upgrades an HTTP connection to a WebSocket connection per RFC 6455.
// When an Origin header is present, it enforces same-origin matching against r.Host
// to prevent Cross-Site WebSocket Hijacking (CSWSH).
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, fmt.Errorf("ws: expected GET, got %s", r.Method)
	}
	if !headerContainsToken(r.Header.Get("Connection"), "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		http.Error(w, "upgrade required", http.StatusUpgradeRequired)
		return nil, errors.New("ws: missing websocket upgrade headers")
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if !SameOriginHost(origin, r.Host) {
			http.Error(w, "forbidden: cross-origin websocket", http.StatusForbidden)
			return nil, fmt.Errorf("ws: origin %q does not match host %q", origin, r.Host)
		}
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "bad request: missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("ws: missing Sec-WebSocket-Key")
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return nil, errors.New("ws: http.Hijacker unsupported")
	}

	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, fmt.Errorf("ws: hijack: %w", err)
	}

	// Bound the handshake response write, then clear deadlines inherited from net/http.
	_ = conn.SetWriteDeadline(time.Now().Add(defaultWriteTimeout))

	accept := computeAcceptKey(key)
	var resp strings.Builder
	resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	resp.WriteString("Upgrade: websocket\r\n")
	resp.WriteString("Connection: Upgrade\r\n")
	resp.WriteString("Sec-WebSocket-Accept: ")
	resp.WriteString(accept)
	resp.WriteString("\r\n")

	// Echo first subprotocol if the client offered any (e.g. "binary" for RFB/noVNC clients).
	if protos := r.Header.Get("Sec-WebSocket-Protocol"); protos != "" {
		first := strings.TrimSpace(strings.Split(protos, ",")[0])
		if first != "" {
			resp.WriteString("Sec-WebSocket-Protocol: ")
			resp.WriteString(first)
			resp.WriteString("\r\n")
		}
	}
	resp.WriteString("\r\n")

	if _, err := rw.WriteString(resp.String()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws: write handshake: %w", err)
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws: flush handshake: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	return &Conn{
		conn:           conn,
		br:             rw.Reader,
		bw:             rw.Writer,
		maxMessageSize: defaultMaxMessageSize,
		writeTimeout:   defaultWriteTimeout,
	}, nil
}

// SetMaxMessageSize overrides the maximum accepted inbound message size in bytes.
func (c *Conn) SetMaxMessageSize(n int64) {
	if n > 0 {
		c.maxMessageSize = n
	}
}

// SetReadDeadline sets the read deadline on the underlying network connection.
func (c *Conn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline on the underlying network connection.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(t)
}

// RemoteAddr returns the remote network address.
func (c *Conn) RemoteAddr() net.Addr {
	return c.conn.RemoteAddr()
}

// ReadMessage reads the next complete data message (OpText or OpBinary),
// automatically reassembling fragmented frames and responding to Ping control frames.
// On receiving a Close frame, it echoes Close once and returns io.EOF.
func (c *Conn) ReadMessage() (byte, []byte, error) {
	var msgOp byte
	var msgBuf []byte
	var inFrag bool

	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}

		// Control frames (0x8..0xF) may be interleaved between fragments and MUST NOT be fragmented.
		if op&0x08 != 0 {
			switch op {
			case OpPing:
				_ = c.WritePong(payload)
			case OpPong:
				// Unsolicited or solicited pong; ignore.
			case OpClose:
				var closePayload []byte
				if len(payload) >= 2 {
					closePayload = payload[:2]
				}
				c.closeWithPayload(closePayload)
				return 0, nil, io.EOF
			default:
				_ = c.Close()
				return 0, nil, fmt.Errorf("ws: unknown control opcode 0x%x", op)
			}
			continue
		}

		if op == OpContinuation {
			if !inFrag {
				_ = c.Close()
				return 0, nil, errors.New("ws: unexpected continuation frame")
			}
		} else {
			if inFrag {
				_ = c.Close()
				return 0, nil, errors.New("ws: expected continuation frame")
			}
			if op != OpText && op != OpBinary {
				_ = c.Close()
				return 0, nil, fmt.Errorf("ws: unsupported opcode 0x%x", op)
			}
			msgOp = op
		}

		if int64(len(msgBuf))+int64(len(payload)) > c.maxMessageSize {
			_ = c.Close()
			return 0, nil, ErrMessageTooLarge
		}

		if !inFrag && fin {
			return msgOp, payload, nil
		}

		msgBuf = append(msgBuf, payload...)
		if fin {
			return msgOp, msgBuf, nil
		}
		inFrag = true
	}
}

func (c *Conn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}

	fin = (hdr[0] & 0x80) != 0
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	// RFC 6455 §5.1: client-to-server frames MUST be masked.
	if !masked {
		_ = c.Close()
		return false, 0, nil, errors.New("ws: unmasked client frame")
	}

	// RFC 6455 §5.5: control frames MUST NOT be fragmented and MUST have payload <= 125 bytes.
	if opcode&0x08 != 0 && (!fin || length > 125) {
		_ = c.Close()
		return false, 0, nil, errors.New("ws: invalid control frame")
	}

	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
		if length&(1<<63) != 0 {
			_ = c.Close()
			return false, 0, nil, errors.New("ws: invalid 64-bit length")
		}
	}

	if length > uint64(c.maxMessageSize) {
		_ = c.Close()
		return false, 0, nil, ErrMessageTooLarge
	}

	var maskKey [4]byte
	if _, err = io.ReadFull(c.br, maskKey[:]); err != nil {
		return false, 0, nil, err
	}

	if length == 0 {
		return fin, opcode, nil, nil
	}

	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}

	for i := range payload {
		payload[i] ^= maskKey[i&3]
	}
	return fin, opcode, payload, nil
}

// WriteBinary writes a binary WebSocket message.
func (c *Conn) WriteBinary(data []byte) error {
	return c.writeFrame(OpBinary, data)
}

// WriteText writes a UTF-8 text WebSocket message.
func (c *Conn) WriteText(data []byte) error {
	return c.writeFrame(OpText, data)
}

// WriteJSON marshals v as JSON and writes it as a text WebSocket message.
func (c *Conn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteText(b)
}

// WritePing sends a Ping control frame.
func (c *Conn) WritePing(data []byte) error {
	if len(data) > 125 {
		data = data[:125]
	}
	return c.writeFrame(OpPing, data)
}

// WritePong sends a Pong control frame.
func (c *Conn) WritePong(data []byte) error {
	if len(data) > 125 {
		data = data[:125]
	}
	return c.writeFrame(OpPong, data)
}

// Close sends a Close control frame once (when no writer is stalled) and
// closes the underlying network connection without deadlocking behind a blocked write.
func (c *Conn) Close() error {
	return c.closeWithPayload([]byte{0x03, 0xe8}) // 1000 normal closure
}

func (c *Conn) closeWithPayload(payload []byte) error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	// If another goroutine is mid-write (potentially stalled on a slow browser),
	// interrupt it immediately via write deadline + underlying close without blocking on wmu.
	if !c.wmu.TryLock() {
		_ = c.conn.SetWriteDeadline(time.Now())
		return c.conn.Close()
	}
	defer c.wmu.Unlock()

	if len(payload) > 125 {
		payload = payload[:125]
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(closeWriteTimeout))
	var hdr [2]byte
	hdr[0] = 0x80 | OpClose
	hdr[1] = byte(len(payload))
	_, _ = c.bw.Write(hdr[:])
	if len(payload) > 0 {
		_, _ = c.bw.Write(payload)
	}
	_ = c.bw.Flush()
	return c.conn.Close()
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	if c.closed.Load() {
		return ErrClosed
	}

	c.wmu.Lock()
	defer c.wmu.Unlock()

	if c.closed.Load() {
		return ErrClosed
	}

	wt := c.writeTimeout
	if wt <= 0 {
		wt = defaultWriteTimeout
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(wt))

	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	var hdrLen int
	switch {
	case n < 126:
		hdr[1] = byte(n)
		hdrLen = 2
	case n <= 0xFFFF:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}

	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.bw.Write(payload); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func computeAcceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key))
	h.Write([]byte(wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerContainsToken(headerVal, token string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// SameOriginHost reports whether origin's URL host matches reqHost (case-insensitively).
func SameOriginHost(origin, reqHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, reqHost)
}
