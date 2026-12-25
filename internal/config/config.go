package config

import (
	"fmt"
	"os"
	"path/filepath"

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
func (c Config) PrivateKeyPath() string      { return filepath.Join(c.KeysDir(), "id_ed25519") }
func (c Config) PublicKeyPath() string       { return filepath.Join(c.KeysDir(), "id_ed25519.pub") }
func (c Config) AuthorizedKeysPath() string  { return filepath.Join(c.KeysDir(), "authorized_keys.json") }
func (c Config) SSHConfigPath() string       { return filepath.Join(c.DataDir, "ssh_config") }
func (c Config) TailscaleKeyPath() string    { return filepath.Join(c.KeysDir(), "tailscale.key") }
func (c Config) TailscaleConfigPath() string { return filepath.Join(c.DataDir, "tailscale.json") }
func (c Config) PoolConfigPath() string      { return filepath.Join(c.DataDir, "pool.json") }

// EnsureDirs creates required data and runtime directories with safe permissions.
func (c Config) EnsureDirs() error {
	for _, d := range []string{c.DataDir, c.ImagesDir(), c.CacheDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	for _, d := range []string{c.VMsDir(), c.KeysDir(), c.RuntimeDir, filepath.Join(c.RuntimeDir, "vms")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o700)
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
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if mode != 0o600 {
		if err := os.Chmod(tmp, mode); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, path)
}
