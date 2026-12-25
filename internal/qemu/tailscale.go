package qemu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// tailscaleAPIBase is overridable in unit tests via httptest.
var tailscaleAPIBase = "https://api.tailscale.com"

var tailscaleHTTPClient = &http.Client{Timeout: 15 * time.Second}

const maxTailscaleResponseBytes = 64 * 1024

// MintTailscaleOAuthKey exchanges Tailscale OAuth client credentials for an access token
// and mints a single-use, preauthorized auth key (optionally ephemeral and ACL-tagged).
func MintTailscaleOAuthKey(clientID, clientSecret, tags string, ephemeral bool) (string, error) {
	clientID = strings.TrimSpace(clientID)
	clientSecret = strings.TrimSpace(clientSecret)
	if clientID == "" || clientSecret == "" {
		return "", fmt.Errorf("tailscale OAuth client_id and client_secret are required")
	}

	validated, err := ValidateTailscaleTags(tags)
	if err != nil {
		return "", err
	}
	if validated == "" {
		return "", fmt.Errorf("tailscale OAuth requires at least one ACL tag (e.g. tag:omamox); configure with 'omamox tailscale set-oauth <id> --tags tag:omamox' or pass --tailscale-tags")
	}
	tagList := strings.Split(validated, ",")

	base := strings.TrimRight(tailscaleAPIBase, "/")

	// 1. Exchange client credentials for short-lived bearer access token.
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
	}
	tokenReq, err := http.NewRequest(http.MethodPost, base+"/api/v2/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build tailscale oauth token request: %w", err)
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	tokenResp, err := tailscaleHTTPClient.Do(tokenReq)
	if err != nil {
		return "", fmt.Errorf("tailscale oauth token request failed: %w", err)
	}
	tokenBody, readErr := io.ReadAll(io.LimitReader(tokenResp.Body, maxTailscaleResponseBytes))
	tokenResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("read tailscale oauth token response: %w", readErr)
	}
	if tokenResp.StatusCode < 200 || tokenResp.StatusCode >= 300 {
		return "", fmt.Errorf("tailscale oauth token failed (HTTP %d): %s", tokenResp.StatusCode, strings.TrimSpace(string(tokenBody)))
	}

	var tokenData struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(tokenBody, &tokenData); err != nil || strings.TrimSpace(tokenData.AccessToken) == "" {
		return "", fmt.Errorf("tailscale oauth token response missing access_token")
	}

	// 2. Mint a single-use preauthorized device auth key.
	type keyCreatePayload struct {
		Capabilities struct {
			Devices struct {
				Create struct {
					Reusable      bool     `json:"reusable"`
					Ephemeral     bool     `json:"ephemeral"`
					Preauthorized bool     `json:"preauthorized"`
					Tags          []string `json:"tags,omitempty"`
				} `json:"create"`
			} `json:"devices"`
		} `json:"capabilities"`
		ExpirySeconds int    `json:"expirySeconds,omitempty"`
		Description   string `json:"description,omitempty"`
	}

	var payload keyCreatePayload
	payload.Capabilities.Devices.Create.Reusable = false
	payload.Capabilities.Devices.Create.Ephemeral = ephemeral
	payload.Capabilities.Devices.Create.Preauthorized = true
	payload.Capabilities.Devices.Create.Tags = tagList
	payload.ExpirySeconds = 300
	payload.Description = "omamox"

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode tailscale key payload: %w", err)
	}

	keyReq, err := http.NewRequest(http.MethodPost, base+"/api/v2/tailnet/-/keys", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build tailscale key request: %w", err)
	}
	keyReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tokenData.AccessToken))
	keyReq.Header.Set("Content-Type", "application/json")

	keyResp, err := tailscaleHTTPClient.Do(keyReq)
	if err != nil {
		return "", fmt.Errorf("tailscale create key request failed: %w", err)
	}
	keyBody, readErr := io.ReadAll(io.LimitReader(keyResp.Body, maxTailscaleResponseBytes))
	keyResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("read tailscale create key response: %w", readErr)
	}
	if keyResp.StatusCode < 200 || keyResp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(keyBody))
		if keyResp.StatusCode == http.StatusBadRequest || keyResp.StatusCode == http.StatusForbidden {
			return "", fmt.Errorf("tailscale create key failed (HTTP %d): %s (ensure the OAuth client has Auth Keys write scope and owns %s)", keyResp.StatusCode, detail, validated)
		}
		return "", fmt.Errorf("tailscale create key failed (HTTP %d): %s", keyResp.StatusCode, detail)
	}

	var keyData struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyBody, &keyData); err != nil || strings.TrimSpace(keyData.Key) == "" {
		return "", fmt.Errorf("tailscale create key response missing key")
	}
	return strings.TrimSpace(keyData.Key), nil
}

// TailscaleServeStatus checks whether `tailscale serve` is currently exposing HTTPS on this host
// and returns the active `https://<dnsname>/` URL if enabled.
func TailscaleServeStatus() (enabled bool, serveURL string) {
	return tailscaleServeStatusForTarget("")
}

// TailscaleServeStatusForTarget checks whether `tailscale serve` is currently proxying HTTPS
// specifically to this daemon's local listenAddr (normalizing 0.0.0.0:P, :P, 127.0.0.1:P,
// localhost:P, [::]:P, [::1]:P) and returns the active `https://<dnsname>/` URL only on match.
func TailscaleServeStatusForTarget(listenAddr string) (enabled bool, serveURL string) {
	if strings.TrimSpace(listenAddr) == "" {
		return false, ""
	}
	return tailscaleServeStatusForTarget(listenAddr)
}

func tailscaleServeStatusForTarget(listenAddr string) (enabled bool, serveURL string) {
	bin, err := exec.LookPath("tailscale")
	if err != nil {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "serve", "status", "--json").Output()
	if err != nil || len(out) == 0 {
		return false, ""
	}
	return parseTailscaleServeStatusJSONForTarget(out, listenAddr)
}

func parseTailscaleServeStatusJSON(data []byte) (bool, string) {
	return parseTailscaleServeStatusJSONForTarget(data, "")
}

func parseTailscaleServeStatusJSONForTarget(data []byte, listenAddr string) (bool, string) {
	var raw struct {
		Web map[string]struct {
			Handlers map[string]struct {
				Proxy string `json:"Proxy"`
			} `json:"Handlers"`
		} `json:"Web"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || len(raw.Web) == 0 {
		return false, ""
	}

	filterTarget := strings.TrimSpace(listenAddr) != ""
	var targetHost, targetPort string
	if filterTarget {
		var ok bool
		targetHost, targetPort, ok = parseServeHostPort(listenAddr)
		if !ok || targetPort == "" {
			return false, ""
		}
	}

	hosts := make([]string, 0, len(raw.Web))
	for hostPort, cfg := range raw.Web {
		if len(cfg.Handlers) == 0 {
			continue
		}
		if !filterTarget {
			hosts = append(hosts, hostPort)
			continue
		}
		matched := false
		for _, h := range cfg.Handlers {
			if serveProxyMatchesTarget(h.Proxy, targetHost, targetPort) {
				matched = true
				break
			}
		}
		if matched {
			hosts = append(hosts, hostPort)
		}
	}
	if len(hosts) == 0 {
		return false, ""
	}
	sort.Strings(hosts)
	hostPort := strings.TrimSpace(hosts[0])
	host := strings.TrimSuffix(hostPort, ":443")
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false, ""
	}
	return true, "https://" + host + "/"
}

func parseServeHostPort(raw string) (host, port string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", false
		}
		h := strings.ToLower(strings.TrimSpace(u.Hostname()))
		p := strings.TrimSpace(u.Port())
		if p == "" {
			switch strings.ToLower(u.Scheme) {
			case "http", "http+insecure":
				p = "80"
			case "https":
				p = "443"
			}
		}
		if p == "" {
			return "", "", false
		}
		return h, p, true
	}
	if strings.HasPrefix(s, ":") {
		p := strings.TrimSpace(s[1:])
		if p == "" {
			return "", "", false
		}
		return "", p, true
	}
	h, p, err := net.SplitHostPort(s)
	if err != nil || strings.TrimSpace(p) == "" {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(h)), strings.TrimSpace(p), true
}

func isLocalServeHost(h string) bool {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "", "127.0.0.1", "localhost", "::1", "0.0.0.0", "::":
		return true
	default:
		return false
	}
}

func serveProxyMatchesTarget(proxyURL, targetHost, targetPort string) bool {
	proxyHost, proxyPort, ok := parseServeHostPort(proxyURL)
	if !ok || proxyPort != targetPort {
		return false
	}
	if proxyHost == targetHost {
		return true
	}
	return isLocalServeHost(targetHost) && isLocalServeHost(proxyHost)
}

// SetTailscaleServe enables (`tailscale serve --bg <targetURL>`) or disables
// (`tailscale serve --https=443 off`) Tailscale HTTPS Serve for Omamox.
func SetTailscaleServe(enable bool, targetURL string) (string, error) {
	bin, err := exec.LookPath("tailscale")
	if err != nil {
		return "", fmt.Errorf("tailscale CLI not found in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var args []string
	if enable {
		targetURL = strings.TrimSpace(targetURL)
		if targetURL == "" {
			return "", fmt.Errorf("target URL is required to enable tailscale serve")
		}
		args = []string{"serve", "--bg", targetURL}
	} else {
		args = []string{"serve", "--https=443", "off"}
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("tailscale %s failed: %v: %s", strings.Join(args, " "), err, detail)
	}

	if !enable {
		return "", nil
	}
	if _, serveURL := TailscaleServeStatusForTarget(targetURL); serveURL != "" {
		return serveURL, nil
	}
	return "", nil
}
