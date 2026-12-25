package sshkeys

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureKeyPairPureGoAndOpenSSHCompat(t *testing.T) {
	dir := t.TempDir()
	privPath := filepath.Join(dir, "keys", "id_ed25519")
	pubPath := filepath.Join(dir, "keys", "id_ed25519.pub")

	kp, err := Ensure(privPath, pubPath)
	if err != nil {
		t.Fatalf("Ensure create: %v", err)
	}
	if !strings.HasPrefix(kp.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("unexpected public key format: %q", kp.PublicKey)
	}
	if !strings.HasPrefix(kp.Fingerprint, "SHA256:") {
		t.Fatalf("unexpected fingerprint format: %q", kp.Fingerprint)
	}

	// Verify strict permissions on private key
	st, err := os.Stat(privPath)
	if err != nil {
		t.Fatalf("stat private key: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected private key mode 0600, got %o", st.Mode().Perm())
	}

	// Verify PEM envelope
	privBytes, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(privBytes), pemBeginHeader+"\n") ||
		!strings.HasSuffix(string(privBytes), pemEndFooter+"\n") {
		t.Fatalf("unexpected OpenSSH PEM envelope")
	}

	// Idempotent reload returns identical key & fingerprint
	kp2, err := Ensure(privPath, pubPath)
	if err != nil {
		t.Fatalf("Ensure reload: %v", err)
	}
	if kp2.PublicKey != kp.PublicKey || kp2.Fingerprint != kp.Fingerprint {
		t.Fatalf("reload mismatch:\ngot:  %#v\nwant: %#v", kp2, kp)
	}

	// Delete .pub and verify recovery from private key
	if err := os.Remove(pubPath); err != nil {
		t.Fatal(err)
	}
	kp3, err := Ensure(privPath, pubPath)
	if err != nil {
		t.Fatalf("Ensure recover .pub: %v", err)
	}
	if kp3.PublicKey != kp.PublicKey || kp3.Fingerprint != kp.Fingerprint {
		t.Fatalf("recovered key mismatch:\ngot:  %#v\nwant: %#v", kp3, kp)
	}

	// Cross-check with real OpenSSH ssh-keygen if available on host
	if bin, err := exec.LookPath("ssh-keygen"); err == nil {
		out, err := exec.Command(bin, "-y", "-f", privPath).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh-keygen -y failed to parse generated private key: %v: %s", err, string(out))
		}
		derivedFields := strings.Fields(string(out))
		origFields := strings.Fields(kp.PublicKey)
		if len(derivedFields) < 2 || derivedFields[0] != origFields[0] || derivedFields[1] != origFields[1] {
			t.Fatalf("ssh-keygen -y public key mismatch:\nssh-keygen: %s\nomamox:     %s", string(out), kp.PublicKey)
		}

		fpOut, err := exec.Command(bin, "-lf", pubPath).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh-keygen -lf failed: %v: %s", err, string(fpOut))
		}
		if !strings.Contains(string(fpOut), kp.Fingerprint) {
			t.Fatalf("fingerprint mismatch:\nssh-keygen: %s\nomamox:     %s", string(fpOut), kp.Fingerprint)
		}
	}
}

func TestSSHConfigAndInclude(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ssh_config")
	privPath := filepath.Join(dir, "keys", "id_ed25519")

	entries := []HostEntry{
		{VMName: "dev", HostName: "127.0.0.1", Port: 22200, User: "omarchy"},
		{VMName: "bridgebox", HostName: "192.168.122.42", Port: 22, User: "dhh"},
	}
	if err := WriteSSHConfig(cfgPath, entries, privPath); err != nil {
		t.Fatalf("WriteSSHConfig: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"Host omamox-dev",
		"HostName 127.0.0.1",
		"Port 22200",
		"User omarchy",
		"IdentityFile " + privPath,
		"IdentitiesOnly yes",
		"StrictHostKeyChecking no",
		"UserKnownHostsFile /dev/null",
		"Host omamox-bridgebox",
		"HostName 192.168.122.42",
		"Port 22",
		"User dhh",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("ssh_config missing %q:\n%s", want, text)
		}
	}

	// Test EnsureSSHIncludeInFile prepends before existing Host blocks and is idempotent
	userCfg := filepath.Join(dir, ".ssh", "config")
	if err := os.MkdirAll(filepath.Dir(userCfg), 0o700); err != nil {
		t.Fatal(err)
	}
	existing := "Host github.com\n    User git\n"
	if err := os.WriteFile(userCfg, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := EnsureSSHIncludeInFile(userCfg, cfgPath); err != nil {
		t.Fatalf("EnsureSSHIncludeInFile first call: %v", err)
	}
	after1, _ := os.ReadFile(userCfg)
	s1 := string(after1)
	incIdx := strings.Index(s1, "Include "+cfgPath)
	hostIdx := strings.Index(s1, "Host github.com")
	if incIdx < 0 || hostIdx < 0 || incIdx > hostIdx {
		t.Fatalf("expected Include before existing Host block:\n%s", s1)
	}

	// Second call must be a no-op
	if err := EnsureSSHIncludeInFile(userCfg, cfgPath); err != nil {
		t.Fatalf("EnsureSSHIncludeInFile second call: %v", err)
	}
	after2, _ := os.ReadFile(userCfg)
	if string(after2) != s1 {
		t.Fatalf("EnsureSSHIncludeInFile not idempotent:\nfirst:\n%s\nsecond:\n%s", s1, string(after2))
	}

	// Symlinked user config must be preserved (writes through to target instead of replacing symlink)
	dotTarget := filepath.Join(dir, "dotfiles_ssh_config")
	if err := os.WriteFile(dotTarget, []byte("Host work\n    User dev\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symCfg := filepath.Join(dir, ".ssh", "symlink_config")
	if err := os.Symlink(dotTarget, symCfg); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSSHIncludeInFile(symCfg, cfgPath); err != nil {
		t.Fatalf("EnsureSSHIncludeInFile symlink: %v", err)
	}
	linfo, err := os.Lstat(symCfg)
	if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink %s to be preserved, got mode %v err %v", symCfg, linfo, err)
	}
	targetBytes, _ := os.ReadFile(dotTarget)
	if !strings.Contains(string(targetBytes), "Include "+cfgPath) {
		t.Fatalf("symlink target missing Include directive:\n%s", string(targetBytes))
	}
}

func TestMergeAuthorizedKeys(t *testing.T) {
	k1 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIone omamox"
	k2 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItwo user"
	merged := MergeAuthorizedKeys(k1, "# comment\n\n"+k1+"\n"+k2, k2)
	if len(merged) != 2 || merged[0] != k1 || merged[1] != k2 {
		t.Fatalf("unexpected MergeAuthorizedKeys: %#v", merged)
	}
}
