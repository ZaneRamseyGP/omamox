package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"omamox/internal/model"
)

const (
	DefaultListenAddr = "127.0.0.1:8090"
	DefaultUsername   = "omarchy"
	SSHPortRangeStart = 22200
	SSHPortRangeEnd   = 22999
)

// Config holds daemon and CLI runtime paths and settings.
type Config struct {
	DataDir    string
	RuntimeDir string
	ListenAddr string
	SocketPath string
}

// Presets returns the built-in Omarchy Tiny hardware presets.
func Presets() []model.Preset {
	return []model.Preset{
		{
			Name:        "nano",
			Description: "Ultra-lean sandbox or headless agent runner",
			VCPUs:       1,
			MemoryMB:    1024,
			DiskGB:      20,
		},
		{
			Name:        "small",
			Description: "Snappy Omarchy Tiny desktop + terminal + dev tools",
			VCPUs:       2,
			MemoryMB:    2048,
			DiskGB:      30,
		},
		{
			Name:        "medium",
			Description: "Browser, builds, and heavier agent workloads",
			VCPUs:       4,
			MemoryMB:    4096,
			DiskGB:      50,
		},
		{
			Name:        "large",
			Description: "Heavy compilation, containers, or multi-app workspace",
			VCPUs:       6,
			MemoryMB:    8192,
			DiskGB:      80,
		},
	}
}

// LookupPreset returns a preset by name.
func LookupPreset(name string) (model.Preset, bool) {
	if name == "" {
		name = "small"
	}
	for _, p := range Presets() {
		if p.Name == name {
			return p, true
		}
	}
	return model.Preset{}, false
}

// Default resolves directories respecting XDG conventions and env overrides.
func Default() Config {
	dataDir := os.Getenv("OMAMOX_DATA_DIR")
	if dataDir == "" {
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			dataDir = filepath.Join(xdg, "omamox")
		} else if home, err := os.UserHomeDir(); err == nil {
			dataDir = filepath.Join(home, ".local", "share", "omamox")
		} else {
			dataDir = "/var/lib/omamox"
		}
	}

	runtimeDir := os.Getenv("OMAMOX_RUNTIME_DIR")
	if runtimeDir == "" {
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			runtimeDir = filepath.Join(xdg, "omamox")
		} else {
			runtimeDir = filepath.Join(os.TempDir(), fmt.Sprintf("omamox-run-%d", os.Getuid()))
		}
	}

	listen := os.Getenv("OMAMOX_LISTEN")
	if listen == "" {
		listen = DefaultListenAddr
	}

	socket := os.Getenv("OMAMOX_SOCKET")
	if socket == "" {
		socket = filepath.Join(runtimeDir, "omamoxd.sock")
	}

	return Config{
		DataDir:    dataDir,
		RuntimeDir: runtimeDir,
		ListenAddr: listen,
		SocketPath: socket,
	}
}

func (c Config) StatePath() string         { return filepath.Join(c.DataDir, "state.json") }
func (c Config) ImagesDir() string         { return filepath.Join(c.DataDir, "images") }
func (c Config) CacheDir() string          { return filepath.Join(c.DataDir, "cache") }
func (c Config) OVMFVarsCachePath() string { return filepath.Join(c.CacheDir(), "OVMF_VARS.qcow2") }
func (c Config) VMsDir() string            { return filepath.Join(c.DataDir, "vms") }
func (c Config) VMDir(n string) string     { return filepath.Join(c.VMsDir(), n) }
func (c Config) VMRunDir(n string) string  { return filepath.Join(c.RuntimeDir, "vms", n) }
func (c Config) KeysDir() string           { return filepath.Join(c.DataDir, "keys") }
func (c Config) PrivateKeyPath() string    { return filepath.Join(c.KeysDir(), "id_ed25519") }
func (c Config) PublicKeyPath() string     { return filepath.Join(c.KeysDir(), "id_ed25519.pub") }
func (c Config) AuthorizedKeysPath() string {
	return filepath.Join(c.KeysDir(), "authorized_keys.json")
}
func (c Config) APITokenPath() string     { return filepath.Join(c.KeysDir(), "api.token") }
func (c Config) SSHConfigPath() string    { return filepath.Join(c.DataDir, "ssh_config") }
func (c Config) TailscaleKeyPath() string { return filepath.Join(c.KeysDir(), "tailscale.key") }
func (c Config) TailscaleOAuthPath() string {
	return filepath.Join(c.KeysDir(), "tailscale_oauth.json")
}
func (c Config) TailscaleConfigPath() string { return filepath.Join(c.DataDir, "tailscale.json") }
func (c Config) ExportsDir() string          { return filepath.Join(c.DataDir, "exports") }
func (c Config) RecipesDir() string          { return filepath.Join(c.DataDir, "recipes") }
func (c Config) RecordingsDir() string       { return filepath.Join(c.DataDir, "recordings") }
func (c Config) PoolConfigPath() string      { return filepath.Join(c.DataDir, "pool.json") }
func (c Config) DefaultsPath() string        { return filepath.Join(c.DataDir, "defaults.json") }

// HostsPath returns the user config file storing saved remote Omamox hosts (~/.config/omamox/hosts.json).
func HostsPath() string {
	if cfgDir := os.Getenv("OMAMOX_CONFIG_DIR"); cfgDir != "" {
		return filepath.Join(cfgDir, "hosts.json")
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "omamox", "hosts.json")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "omamox", "hosts.json")
	}
	return filepath.Join("/etc/omamox", "hosts.json")
}

// LoadHosts reads saved remote Omamox host entries from HostsPath().
// It accepts both the CLI array format and the GUI object format ({active_host_id, hosts}).
// A missing file returns an empty slice and nil error.
func LoadHosts() ([]model.RemoteHost, error) {
	b, err := os.ReadFile(HostsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []model.RemoteHost{}, nil
		}
		return nil, err
	}
	var hosts []model.RemoteHost
	if err := json.Unmarshal(b, &hosts); err == nil {
		if hosts == nil {
			return []model.RemoteHost{}, nil
		}
		return hosts, nil
	}

	// Fallback: native app object format {"active_host_id": "...", "hosts": [...]}.
	var wrapped struct {
		ActiveHostID string `json:"active_host_id"`
		Hosts        []struct {
			ID              string `json:"id"`
			Name            string `json:"name"`
			IsLocal         bool   `json:"is_local"`
			URL             string `json:"url"`
			Token           string `json:"token"`
			UseTailscaleSSH bool   `json:"use_tailscale_ssh"`
			Default         bool   `json:"default"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return nil, fmt.Errorf("parse hosts config %s: %w", HostsPath(), err)
	}
	out := make([]model.RemoteHost, 0, len(wrapped.Hosts))
	for _, h := range wrapped.Hosts {
		if h.IsLocal || h.ID == "local" {
			continue
		}
		isDef := h.Default || (wrapped.ActiveHostID != "" && wrapped.ActiveHostID == h.ID)
		out = append(out, model.RemoteHost{
			ID:              h.ID,
			Name:            h.Name,
			URL:             h.URL,
			Token:           h.Token,
			UseTailscaleSSH: h.UseTailscaleSSH,
			Default:         isDef,
		})
	}
	return out, nil
}

// SaveHosts atomically writes saved remote Omamox host entries to HostsPath() with 0600 permissions.
func SaveHosts(hosts []model.RemoteHost) error {
	path := HostsPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	if hosts == nil {
		hosts = []model.RemoteHost{}
	}
	raw, err := json.MarshalIndent(hosts, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return WriteFileAtomic(path, raw, 0o600)
}

// AcquireDaemonLock obtains a non-blocking exclusive flock on <dataDir>/omamoxd.lock
// so a second daemon cannot start or mutate state concurrently. Callers must keep the
// returned *os.File open for the lifetime of the daemon and Close() it on exit.
func AcquireDaemonLock(dataDir string) (*os.File, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir for lock: %w", err)
	}
	lockPath := filepath.Join(dataDir, "omamoxd.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open daemon lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another omamox daemon is already running (lock %s busy): %w", lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return f, nil
}

// EnsureDirs creates required data and runtime directories with safe permissions.
func (c Config) EnsureDirs() error {
	for _, d := range []string{c.DataDir, c.CacheDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := verifyOwnedDir(c.RuntimeDir); err != nil {
		return err
	}
	for _, d := range []string{c.ImagesDir(), c.VMsDir(), c.KeysDir(), c.ExportsDir(), c.RecipesDir(), c.RecordingsDir(), c.RuntimeDir, filepath.Join(c.RuntimeDir, "vms")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := verifyOwnedDir(d); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// verifyOwnedDir fails closed if dir already exists as a symlink, non-directory,
// or is owned by a different UID (e.g. a pre-created /tmp/omamox-run-<uid>).
func verifyOwnedDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to use symlinked directory %q", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("path %q exists and is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		uid := uint32(os.Getuid())
		if st.Uid != uid {
			return fmt.Errorf("directory %q is owned by uid %d, expected %d", dir, st.Uid, uid)
		}
	}
	return nil
}

// DefaultSSHPublicKey reads the user's standard SSH public key if present.
func DefaultSSHPublicKey() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	for _, name := range []string{"id_ed25519.pub", "id_rsa.pub", "id_ecdsa.pub"} {
		b, err := os.ReadFile(filepath.Join(home, ".ssh", name))
		if err == nil && len(b) > 0 {
			return string(b)
		}
	}
	return ""
}

// WriteFileAtomic atomically writes data to path via a 0600 temp file in the same
// directory, fsyncs, applies mode if different from 0600, and renames into place.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if mode != 0o600 {
		if err := os.Chmod(tmp, mode); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	renamed = true
	return nil
}
