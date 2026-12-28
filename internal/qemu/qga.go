package qemu

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

type qgaClient struct {
	conn net.Conn
	rd   *bufio.Reader
}

type qgaRequest struct {
	Execute   string `json:"execute"`
	Arguments any    `json:"arguments,omitempty"`
}

type qgaResponse struct {
	Return json.RawMessage `json:"return,omitempty"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error,omitempty"`
}

// dialQGA dials qemu-guest-agent over its virtio-serial Unix socket and synchronizes
// the byte stream using guest-sync-delimited (0xff sentinel) so stale unread responses
// from earlier calls cannot desync framing.
func dialQGA(sockPath string, timeout time.Duration) (*qgaClient, error) {
	if timeout <= 0 {
		timeout = 800 * time.Millisecond
	}
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))

	rd := bufio.NewReader(conn)

	syncID := time.Now().UnixNano() & 0x7fffffff
	if syncID == 0 {
		syncID = 1
	}
	syncReq := fmt.Sprintf("\xff{\"execute\":\"guest-sync-delimited\",\"arguments\":{\"id\":%d}}\n", syncID)
	if _, err := conn.Write([]byte(syncReq)); err != nil {
		conn.Close()
		return nil, fmt.Errorf("qga sync write: %w", err)
	}

	synced := false
	for i := 0; i < 8; i++ {
		if _, err := rd.ReadBytes(0xff); err != nil {
			conn.Close()
			return nil, fmt.Errorf("qga sync sentinel: %w", err)
		}
		line, err := rd.ReadBytes('\n')
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("qga sync read: %w", err)
		}
		var syncResp struct {
			Return int64 `json:"return"`
		}
		if err := json.Unmarshal(line, &syncResp); err == nil && syncResp.Return == syncID {
			synced = true
			break
		}
	}
	if !synced {
		conn.Close()
		return nil, fmt.Errorf("qga sync failed: no matching sync id %d", syncID)
	}

	return &qgaClient{conn: conn, rd: rd}, nil
}

func (c *qgaClient) Close() error {
	return c.conn.Close()
}

func (c *qgaClient) call(cmd string, args any) (json.RawMessage, error) {
	payload, err := json.Marshal(qgaRequest{Execute: cmd, Arguments: args})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	if _, err := c.conn.Write(payload); err != nil {
		return nil, fmt.Errorf("qga %s write: %w", cmd, err)
	}
	line, err := c.rd.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("qga %s read: %w", cmd, err)
	}
	var resp qgaResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("qga %s decode: %w", cmd, err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("qga %s (%s): %s", cmd, resp.Error.Class, resp.Error.Desc)
	}
	return resp.Return, nil
}

// GuestPing checks whether qemu-guest-agent is awake and responding inside the guest.
func GuestPing(sockPath string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 800 * time.Millisecond
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.call("guest-ping", nil)
	return err
}

// GuestShutdown asks qemu-guest-agent to shut down or reboot the guest OS cleanly.
// mode must be "powerdown", "reboot", or "halt" (defaults to "powerdown").
// Note: QEMU guest-shutdown has success-response=false, so EOF or a short read
// timeout after writing the command indicates the shutdown request was accepted.
func GuestShutdown(sockPath, mode string, timeout time.Duration) error {
	if mode == "" {
		mode = "powerdown"
	}
	switch mode {
	case "powerdown", "reboot", "halt":
	default:
		return fmt.Errorf("invalid guest-shutdown mode %q", mode)
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return err
	}
	defer c.Close()

	payload, err := json.Marshal(qgaRequest{
		Execute:   "guest-shutdown",
		Arguments: map[string]string{"mode": mode},
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if _, err := c.conn.Write(payload); err != nil {
		return fmt.Errorf("qga guest-shutdown write: %w", err)
	}

	// QGA only replies on error (or closes the socket as the guest shuts down).
	wait := min(timeout, 300*time.Millisecond)
	_ = c.conn.SetReadDeadline(time.Now().Add(wait))
	line, err := c.rd.ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
			return nil
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil
		}
		return fmt.Errorf("qga guest-shutdown read: %w", err)
	}
	var resp qgaResponse
	if err := json.Unmarshal(line, &resp); err == nil && resp.Error != nil {
		return fmt.Errorf("qga guest-shutdown (%s): %s", resp.Error.Class, resp.Error.Desc)
	}
	return nil
}

// GuestSetTime synchronizes the guest OS clock to the current host UTC time (nanoseconds)
// via qemu-guest-agent's guest-set-time command.
func GuestSetTime(sockPath string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.call("guest-set-time", map[string]int64{
		"time": time.Now().UTC().UnixNano(),
	})
	return err
}

// GuestFSFreezeStatus returns the guest filesystem freeze status ("thawed" or "frozen").
func GuestFSFreezeStatus(sockPath string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return "", err
	}
	defer c.Close()
	raw, err := c.call("guest-fsfreeze-status", nil)
	if err != nil {
		return "", err
	}
	var status string
	if err := json.Unmarshal(raw, &status); err != nil {
		return "", fmt.Errorf("qga guest-fsfreeze-status decode: %w", err)
	}
	return status, nil
}

// GuestFSFreeze freezes mounted guest filesystems for a crash-consistent live disk snapshot.
func GuestFSFreeze(sockPath string, timeout time.Duration) (int, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	raw, err := c.call("guest-fsfreeze-freeze", nil)
	if err != nil {
		return 0, err
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, fmt.Errorf("qga guest-fsfreeze-freeze decode: %w", err)
	}
	return count, nil
}

// GuestFSThaw thaws frozen guest filesystems.
func GuestFSThaw(sockPath string, timeout time.Duration) (int, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	raw, err := c.call("guest-fsfreeze-thaw", nil)
	if err != nil {
		return 0, err
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, fmt.Errorf("qga guest-fsfreeze-thaw decode: %w", err)
	}
	return count, nil
}

// GuestExec runs a command inside the guest via qemu-guest-agent guest-exec,
// optionally piping stdin (base64-encoded), and polls guest-exec-status until completion.
func GuestExec(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (exitCode int, stdout, stderr string, err error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)

	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return -1, "", "", err
	}
	defer c.Close()

	execArgs := map[string]any{
		"path":           path,
		"capture-output": true,
	}
	if len(args) > 0 {
		execArgs["arg"] = args
	}
	if len(stdin) > 0 {
		execArgs["input-data"] = base64.StdEncoding.EncodeToString(stdin)
	}

	raw, err := c.call("guest-exec", execArgs)
	if err != nil {
		return -1, "", "", err
	}
	var execRes struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(raw, &execRes); err != nil {
		return -1, "", "", fmt.Errorf("qga guest-exec decode pid: %w", err)
	}

	backoff := 25 * time.Millisecond
	for {
		statusRaw, err := c.call("guest-exec-status", map[string]int{"pid": execRes.PID})
		if err != nil {
			return -1, "", "", err
		}
		var st struct {
			Exited   bool   `json:"exited"`
			ExitCode int    `json:"exitcode"`
			Signal   int    `json:"signal"`
			OutData  string `json:"out-data"`
			ErrData  string `json:"err-data"`
		}
		if err := json.Unmarshal(statusRaw, &st); err != nil {
			return -1, "", "", fmt.Errorf("qga guest-exec-status decode: %w", err)
		}
		if st.Exited {
			var outBytes, errBytes []byte
			if st.OutData != "" {
				outBytes, _ = base64.StdEncoding.DecodeString(st.OutData)
			}
			if st.ErrData != "" {
				errBytes, _ = base64.StdEncoding.DecodeString(st.ErrData)
			}
			code := st.ExitCode
			if st.Signal != 0 && code == 0 {
				code = 128 + st.Signal
			}
			return code, string(outBytes), string(errBytes), nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return -1, "", "", fmt.Errorf("qga guest-exec timed out waiting for pid %d", execRes.PID)
		}
		sleep := min(backoff, remaining)
		time.Sleep(sleep)
		switch {
		case backoff < 50*time.Millisecond:
			backoff = 50 * time.Millisecond
		case backoff < 100*time.Millisecond:
			backoff = 100 * time.Millisecond
		}
	}
}

// MaxGuestFileBytes caps QGA guest-file read/write transfers safely at 2 MiB.
const MaxGuestFileBytes = 2 << 20

const (
	qgaReadChunkBytes  = 64 * 1024
	qgaWriteChunkBytes = 48 * 1024 // 48 KiB raw -> 64 KiB base64
)

func (c *qgaClient) openFile(path, mode string) (int64, error) {
	rawHandle, err := c.call("guest-file-open", map[string]string{
		"path": path,
		"mode": mode,
	})
	if err != nil {
		return 0, err
	}
	var handle int64
	if err := json.Unmarshal(rawHandle, &handle); err != nil {
		return 0, fmt.Errorf("qga guest-file-open decode handle: %w", err)
	}
	return handle, nil
}

func (c *qgaClient) closeFile(handle int64) {
	_, _ = c.call("guest-file-close", map[string]int64{"handle": handle})
}

// GuestFileRead reads a file inside the guest via QGA guest-file-open/read/close,
// failing if the file exceeds maxBytes (defaults to MaxGuestFileBytes).
func GuestFileRead(sockPath, path string, maxBytes int, timeout time.Duration) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = MaxGuestFileBytes
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	handle, err := c.openFile(path, "r")
	if err != nil {
		return nil, err
	}
	defer c.closeFile(handle)

	var out []byte
	for {
		rawRead, err := c.call("guest-file-read", map[string]any{
			"handle": handle,
			"count":  qgaReadChunkBytes,
		})
		if err != nil {
			return nil, err
		}
		var chunk struct {
			Count  int    `json:"count"`
			BufB64 string `json:"buf-b64"`
			EOF    bool   `json:"eof"`
		}
		if err := json.Unmarshal(rawRead, &chunk); err != nil {
			return nil, fmt.Errorf("qga guest-file-read decode: %w", err)
		}
		if chunk.BufB64 != "" {
			decoded, err := base64.StdEncoding.DecodeString(chunk.BufB64)
			if err != nil {
				return nil, fmt.Errorf("qga guest-file-read decode base64: %w", err)
			}
			if len(out)+len(decoded) > maxBytes {
				return nil, fmt.Errorf("guest file %q exceeds %d byte limit", path, maxBytes)
			}
			out = append(out, decoded...)
		}
		if chunk.EOF || chunk.Count == 0 {
			break
		}
	}
	return out, nil
}

// GuestFileWrite writes data to a file inside the guest via QGA guest-file-open/write/close.
func GuestFileWrite(sockPath, path string, data []byte, appendMode bool, timeout time.Duration) (int, error) {
	if len(data) > MaxGuestFileBytes {
		return 0, fmt.Errorf("guest file %q exceeds %d byte limit", path, MaxGuestFileBytes)
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return 0, err
	}
	defer c.Close()

	mode := "w"
	if appendMode {
		mode = "a"
	}
	handle, err := c.openFile(path, mode)
	if err != nil {
		return 0, err
	}
	defer c.closeFile(handle)

	written := 0
	for written < len(data) {
		end := min(written+qgaWriteChunkBytes, len(data))
		rawWrite, err := c.call("guest-file-write", map[string]any{
			"handle":  handle,
			"buf-b64": base64.StdEncoding.EncodeToString(data[written:end]),
		})
		if err != nil {
			return written, err
		}
		var res struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(rawWrite, &res); err != nil {
			return written, fmt.Errorf("qga guest-file-write decode: %w", err)
		}
		if res.Count <= 0 {
			return written, errors.New("qga guest-file-write made no progress")
		}
		written += res.Count
	}
	return written, nil
}

// GuestTailscaleLogout performs a best-effort `tailscale logout` inside the guest via qemu-guest-agent
// so ephemeral or deleted VMs cleanly deregister from the Tailnet.
func GuestTailscaleLogout(sockPath string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	code, _, stderr, err := GuestExec(sockPath, "tailscale", []string{"logout"}, nil, timeout)
	if err != nil {
		return err
	}
	if code != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			return fmt.Errorf("guest tailscale logout exited with status %d", code)
		}
		return fmt.Errorf("guest tailscale logout exited with status %d: %s", code, detail)
	}
	return nil
}

// QueryGuestIPs asks qemu-guest-agent over its virtio-serial Unix socket for non-loopback IPv4 addresses.
// Uses guest-sync-delimited (0xff sentinel) first so stale unread responses from earlier polls cannot desync framing.
func QueryGuestIPs(sockPath string, timeout time.Duration) []string {
	if timeout <= 0 {
		timeout = 800 * time.Millisecond
	}
	c, err := dialQGA(sockPath, timeout)
	if err != nil {
		return nil
	}
	defer c.Close()

	raw, err := c.call("guest-network-get-interfaces", nil)
	if err != nil {
		return nil
	}

	var ifaces []struct {
		Name        string `json:"name"`
		IPAddresses []struct {
			IPAddress     string `json:"ip-address"`
			IPAddressType string `json:"ip-address-type"`
		} `json:"ip-addresses"`
	}
	if err := json.Unmarshal(raw, &ifaces); err != nil {
		return nil
	}

	var lanIPs, tsIPs []string
	seen := make(map[string]bool)
	for _, iface := range ifaces {
		if iface.Name == "lo" {
			continue
		}
		for _, addr := range iface.IPAddresses {
			if addr.IPAddressType != "ipv4" {
				continue
			}
			validIP, ok := ValidateGuestIP(addr.IPAddress)
			if !ok || seen[validIP] {
				continue
			}
			seen[validIP] = true
			if IsTailscaleIP(validIP) {
				tsIPs = append(tsIPs, validIP)
			} else {
				lanIPs = append(lanIPs, validIP)
			}
		}
	}
	return append(lanIPs, tsIPs...)
}

// ValidateGuestIP strictly parses and validates a guest-reported IPv4 address using net/netip,
// rejecting non-IPv4, loopback, unspecified, multicast, and link-local addresses.
func ValidateGuestIP(raw string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !addr.Is4() {
		return "", false
	}
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return "", false
	}
	return addr.String(), true
}

// IsTailscaleIP reports whether ipStr is an IPv4 address in Tailscale's CGNAT range (100.64.0.0/10).
func IsTailscaleIP(ipStr string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil || !addr.Is4() {
		return false
	}
	b := addr.As4()
	return b[0] == 100 && b[1] >= 64 && b[1] <= 127
}

// FindTailscaleIP returns the first IPv4 address in 100.64.0.0/10 from ips, or "".
func FindTailscaleIP(ips []string) string {
	for _, ip := range ips {
		if IsTailscaleIP(ip) {
			return strings.TrimSpace(ip)
		}
	}
	return ""
}
