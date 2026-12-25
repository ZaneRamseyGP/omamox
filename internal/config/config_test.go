package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireDaemonLockAndPaths(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		DataDir:    filepath.Join(dir, "data"),
		RuntimeDir: filepath.Join(dir, "run"),
		ListenAddr: DefaultListenAddr,
		SocketPath: filepath.Join(dir, "run", "omamoxd.sock"),
	}

	if got, want := cfg.APITokenPath(), filepath.Join(cfg.DataDir, "keys", "api.token"); got != want {
		t.Fatalf("APITokenPath() = %q, want %q", got, want)
	}
	if got, want := cfg.TailscaleOAuthPath(), filepath.Join(cfg.DataDir, "keys", "tailscale_oauth.json"); got != want {
		t.Fatalf("TailscaleOAuthPath() = %q, want %q", got, want)
	}
	if got, want := cfg.ExportsDir(), filepath.Join(cfg.DataDir, "exports"); got != want {
		t.Fatalf("ExportsDir() = %q, want %q", got, want)
	}

	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	if st, err := os.Stat(cfg.ImagesDir()); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected ImagesDir mode 0700, got %v err=%v", st, err)
	}
	if st, err := os.Stat(cfg.ExportsDir()); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected ExportsDir mode 0700, got %v err=%v", st, err)
	}

	lock1, err := AcquireDaemonLock(cfg.DataDir)
	if err != nil {
		t.Fatalf("AcquireDaemonLock first: %v", err)
	}

	// Second concurrent lock acquisition must fail immediately without blocking
	if lock2, err := AcquireDaemonLock(cfg.DataDir); err == nil {
		_ = lock2.Close()
		_ = lock1.Close()
		t.Fatalf("expected second AcquireDaemonLock to fail while first holds lock")
	}

	// Releasing first lock allows subsequent acquisition
	if err := lock1.Close(); err != nil {
		t.Fatalf("close lock1: %v", err)
	}
	lock3, err := AcquireDaemonLock(cfg.DataDir)
	if err != nil {
		t.Fatalf("AcquireDaemonLock after release: %v", err)
	}
	_ = lock3.Close()
}

func TestEnsureDirsRejectsSymlinkRuntimeDir(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symRun := filepath.Join(dir, "sym-run")
	if err := os.Symlink(realDir, symRun); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		DataDir:    filepath.Join(dir, "data"),
		RuntimeDir: symRun,
		SocketPath: filepath.Join(symRun, "omamoxd.sock"),
	}
	if err := cfg.EnsureDirs(); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected EnsureDirs to reject symlinked RuntimeDir, got %v", err)
	}
}

func TestWriteFileAtomicCleansTempOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	// Make target path an existing non-empty directory so os.Rename fails.
	targetDir := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(targetDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := WriteFileAtomic(targetDir, []byte("hello"), 0o600); err == nil {
		t.Fatalf("expected WriteFileAtomic to fail when target is a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".target.tmp-") {
			t.Fatalf("leftover temp file not cleaned up after rename failure: %s", e.Name())
		}
	}
}
