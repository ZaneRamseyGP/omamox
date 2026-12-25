package qemu

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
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
	for _, iface := range ifaces {
		if iface.Name == "lo" {
			continue
		}
		for _, addr := range iface.IPAddresses {
			if addr.IPAddressType == "ipv4" && !strings.HasPrefix(addr.IPAddress, "127.") {
				if IsTailscaleIP(addr.IPAddress) {
					tsIPs = append(tsIPs, addr.IPAddress)
				} else {
					lanIPs = append(lanIPs, addr.IPAddress)
				}
			}
		}
	}
	return append(lanIPs, tsIPs...)
}

// IsTailscaleIP reports whether ipStr is an IPv4 address in Tailscale's CGNAT range (100.64.0.0/10).
func IsTailscaleIP(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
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
