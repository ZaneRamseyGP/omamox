package ws

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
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

// ClientConn represents a client-side RFC 6455 WebSocket connection.
// Outbound frames are masked per RFC 6455 §5.1; inbound server frames are unmasked.
type ClientConn struct {
	conn   net.Conn
	br     *bufio.Reader
	bw     *bufio.Writer
	wmu    sync.Mutex
	closed atomic.Bool

	maxMessageSize int64
	writeTimeout   time.Duration
}

// Dial connects to a ws:// or wss:// WebSocket endpoint with optional request headers.
func Dial(rawURL string, headers http.Header, timeout time.Duration) (*ClientConn, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("ws dial parse url: %w", err)
	}
	var useTLS bool
	var defaultPort string
	switch strings.ToLower(u.Scheme) {
	case "ws", "http":
		defaultPort = "80"
	case "wss", "https":
		useTLS = true
		defaultPort = "443"
	default:
		return nil, fmt.Errorf("ws dial: unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("ws dial: missing host")
	}
	hostPort := u.Host
	if _, _, splitErr := net.SplitHostPort(hostPort); splitErr != nil {
		hostPort = net.JoinHostPort(u.Hostname(), defaultPort)
	}

	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if useTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", hostPort, &tls.Config{
			ServerName: u.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
	} else {
		conn, err = dialer.Dial("tcp", hostPort)
	}
	if err != nil {
		return nil, fmt.Errorf("ws dial %s: %w", hostPort, err)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	var reqBuf strings.Builder
	reqBuf.WriteString("GET " + reqURI + " HTTP/1.1\r\n")
	reqBuf.WriteString("Host: " + u.Host + "\r\n")
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Sec-WebSocket-Key: " + secKey + "\r\n")
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, vals := range headers {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "upgrade" || lk == "connection" || lk == "sec-websocket-key" || lk == "sec-websocket-version" {
			continue
		}
		for _, v := range vals {
			reqBuf.WriteString(k + ": " + v + "\r\n")
		}
	}
	reqBuf.WriteString("\r\n")

	bw := bufio.NewWriter(conn)
	if _, err := bw.WriteString(reqBuf.String()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake write: %w", err)
	}
	if err := bw.Flush(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake flush: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake read: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	expectedAccept := computeAcceptKey(secKey)
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != expectedAccept {
		_ = conn.Close()
		return nil, errors.New("ws handshake failed: invalid Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})

	return &ClientConn{
		conn:           conn,
		br:             br,
		bw:             bw,
		maxMessageSize: defaultMaxMessageSize,
		writeTimeout:   defaultWriteTimeout,
	}, nil
}

// ReadMessage reads the next complete server message, automatically responding to Pings.
func (c *ClientConn) ReadMessage() (byte, []byte, error) {
	var msgOp byte
	var msgBuf []byte
	var inFrag bool

	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		if op&0x08 != 0 {
			switch op {
			case OpPing:
				_ = c.writeFrame(OpPong, payload)
			case OpPong:
			case OpClose:
				var closePayload []byte
				if len(payload) >= 2 {
					closePayload = payload[:2]
				}
				_ = c.closeWithPayload(closePayload)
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

func (c *ClientConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = (hdr[0] & 0x80) != 0
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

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
	if masked {
		if _, err = io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	if length == 0 {
		return fin, opcode, nil, nil
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i&3]
		}
	}
	return fin, opcode, payload, nil
}

// WriteBinary writes a masked binary WebSocket frame.
func (c *ClientConn) WriteBinary(data []byte) error { return c.writeFrame(OpBinary, data) }

// WriteText writes a masked text WebSocket frame.
func (c *ClientConn) WriteText(data []byte) error { return c.writeFrame(OpText, data) }

// Close sends a masked Close frame once and closes the underlying connection.
func (c *ClientConn) Close() error { return c.closeWithPayload([]byte{0x03, 0xe8}) }

func (c *ClientConn) closeWithPayload(payload []byte) error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	if !c.wmu.TryLock() {
		_ = c.conn.SetWriteDeadline(time.Now())
		return c.conn.Close()
	}
	defer c.wmu.Unlock()
	if len(payload) > 125 {
		payload = payload[:125]
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(closeWriteTimeout))
	_ = c.writeMaskedLocked(OpClose, payload)
	return c.conn.Close()
}

func (c *ClientConn) writeFrame(opcode byte, payload []byte) error {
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
	return c.writeMaskedLocked(opcode, payload)
}

func (c *ClientConn) writeMaskedLocked(opcode byte, payload []byte) error {
	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	var hdrLen int
	switch {
	case n < 126:
		hdr[1] = 0x80 | byte(n)
		hdrLen = 2
	case n <= 0xFFFF:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	var maskKey [4]byte
	if _, err := rand.Read(maskKey[:]); err != nil {
		return err
	}
	copy(hdr[hdrLen:hdrLen+4], maskKey[:])
	hdrLen += 4

	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		masked := make([]byte, n)
		for i := range payload {
			masked[i] = payload[i] ^ maskKey[i&3]
		}
		if _, err := c.bw.Write(masked); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}
