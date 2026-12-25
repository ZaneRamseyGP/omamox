package sshkeys

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"math/big"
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

func TestRenderSSHConfigValidatesHostEntries(t *testing.T) {
	entries := []HostEntry{
		{VMName: "good-user", HostName: "127.0.0.1", Port: 22200, User: "omarchy"},
		{VMName: "good-lan", HostName: "192.168.122.55", Port: 22, User: "omarchy"},
		{VMName: "good-ts", HostName: "100.89.10.2", Port: 22, User: "omarchy"},
		{VMName: "bad-inject", HostName: "10.0.0.1\n    ProxyCommand id", Port: 22, User: "omarchy"},
		{VMName: "bad-unspec", HostName: "0.0.0.0", Port: 22, User: "omarchy"},
		{VMName: "bad-linklocal", HostName: "169.254.1.5", Port: 22, User: "omarchy"},
		{VMName: "bad-multicast", HostName: "224.0.0.1", Port: 22, User: "omarchy"},
		{VMName: "bad-loop2", HostName: "127.0.0.2", Port: 22, User: "omarchy"},
		{VMName: "bad-ipv6", HostName: "fe80::1", Port: 22, User: "omarchy"},
		{VMName: "bad-user", HostName: "127.0.0.1", Port: 22201, User: "root\nProxyCommand id"},
	}
	rendered := RenderSSHConfig(entries, "/tmp/id_ed25519")
	for _, want := range []string{"Host omamox-good-user", "Host omamox-good-lan", "Host omamox-good-ts"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderSSHConfig missing valid entry %q:\n%s", want, rendered)
		}
	}
	for _, forbid := range []string{
		"bad-inject", "ProxyCommand", "0.0.0.0", "169.254.1.5", "224.0.0.1", "127.0.0.2", "fe80::1", "bad-user",
	} {
		if strings.Contains(rendered, forbid) {
			t.Fatalf("RenderSSHConfig must filter unsafe value %q:\n%s", forbid, rendered)
		}
	}
}

func TestMergeAuthorizedKeys(t *testing.T) {
	k1 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIone omamox"
	k1SameBlobDiffComment := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIone laptop"
	k2 := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItwo user"
	merged := MergeAuthorizedKeys(k1, "# comment\n\n"+k1+"\n"+k1SameBlobDiffComment+"\n"+k2, k2)
	if len(merged) != 2 || merged[0] != k1 || merged[1] != k2 {
		t.Fatalf("unexpected MergeAuthorizedKeys: %#v", merged)
	}
}

func TestParsePublicKeyValidationAndFingerprints(t *testing.T) {
	// 1. Valid Ed25519 key
	pubEd, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edLine := MarshalAuthorizedKey(pubEd, "alice@macbook pro")
	kt, canon, fp, comment, err := ParsePublicKey("  " + edLine + "  ")
	if err != nil {
		t.Fatalf("ParsePublicKey ed25519: %v", err)
	}
	if kt != "ssh-ed25519" || canon != edLine || comment != "alice@macbook pro" {
		t.Fatalf("unexpected ed25519 parse: kt=%q canon=%q comment=%q", kt, canon, comment)
	}
	if wantFP := FingerprintFromPublicKey(pubEd); fp != wantFP {
		t.Fatalf("ed25519 fingerprint mismatch: got %q want %q", fp, wantFP)
	}

	// 2. Valid RSA key in OpenSSH wire format
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var rsaBuf bytes.Buffer
	writeSSHString(&rsaBuf, []byte("ssh-rsa"))
	writeSSHString(&rsaBuf, sshMPInt(big.NewInt(int64(rsaPriv.PublicKey.E))))
	writeSSHString(&rsaBuf, sshMPInt(rsaPriv.PublicKey.N))
	rsaLine := "ssh-rsa " + base64.StdEncoding.EncodeToString(rsaBuf.Bytes()) + " bob@workstation"
	kt, canon, rsaFP, comment, err := ParsePublicKey(rsaLine)
	if err != nil {
		t.Fatalf("ParsePublicKey rsa: %v", err)
	}
	if kt != "ssh-rsa" || canon != rsaLine || comment != "bob@workstation" || !strings.HasPrefix(rsaFP, "SHA256:") {
		t.Fatalf("unexpected rsa parse: kt=%q fp=%q comment=%q", kt, rsaFP, comment)
	}

	// 3. Valid ECDSA P-256 key in OpenSSH wire format
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPoint, err := ecPriv.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	var ecBuf bytes.Buffer
	writeSSHString(&ecBuf, []byte("ecdsa-sha2-nistp256"))
	writeSSHString(&ecBuf, []byte("nistp256"))
	writeSSHString(&ecBuf, ecPoint.Bytes())
	ecLine := "ecdsa-sha2-nistp256 " + base64.StdEncoding.EncodeToString(ecBuf.Bytes())
	kt, canon, ecFP, comment, err := ParsePublicKey(ecLine)
	if err != nil {
		t.Fatalf("ParsePublicKey ecdsa: %v", err)
	}
	if kt != "ecdsa-sha2-nistp256" || canon != ecLine || comment != "" || !strings.HasPrefix(ecFP, "SHA256:") {
		t.Fatalf("unexpected ecdsa parse: kt=%q fp=%q comment=%q", kt, ecFP, comment)
	}

	// 4. Valid FIDO/SK Ed25519 key
	var skBuf bytes.Buffer
	writeSSHString(&skBuf, []byte("sk-ssh-ed25519@openssh.com"))
	writeSSHString(&skBuf, pubEd)
	writeSSHString(&skBuf, []byte("ssh:"))
	skLine := "sk-ssh-ed25519@openssh.com " + base64.StdEncoding.EncodeToString(skBuf.Bytes()) + " yubikey"
	if kt, _, skFP, comment, err := ParsePublicKey(skLine); err != nil || kt != "sk-ssh-ed25519@openssh.com" || comment != "yubikey" || !strings.HasPrefix(skFP, "SHA256:") {
		t.Fatalf("ParsePublicKey sk-ed25519: kt=%q fp=%q comment=%q err=%v", kt, skFP, comment, err)
	}

	// Cross-check fingerprints with real ssh-keygen if installed on host
	if bin, err := exec.LookPath("ssh-keygen"); err == nil {
		tmp := t.TempDir()
		for name, tc := range map[string]struct {
			line string
			fp   string
		}{
			"ed25519": {edLine, fp},
			"rsa":     {rsaLine, rsaFP},
			"ecdsa":   {ecLine, ecFP},
		} {
			p := filepath.Join(tmp, name+".pub")
			if err := os.WriteFile(p, []byte(tc.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(bin, "-lf", p).CombinedOutput()
			if err != nil {
				t.Fatalf("ssh-keygen -lf %s failed: %v: %s", name, err, string(out))
			}
			if !strings.Contains(string(out), tc.fp) {
				t.Fatalf("ssh-keygen fingerprint mismatch for %s:\nssh-keygen: %s\nParsePublicKey: %s", name, string(out), tc.fp)
			}
		}
	}

	// 5. Rejections: options injection, newlines, control chars, algorithm mismatch, malformed blobs
	var mismatchBuf bytes.Buffer
	writeSSHString(&mismatchBuf, []byte("ssh-rsa"))
	writeSSHString(&mismatchBuf, []byte{1, 0, 1})
	writeSSHString(&mismatchBuf, []byte{1, 2, 3, 4})

	var shortEdBuf bytes.Buffer
	writeSSHString(&shortEdBuf, []byte("ssh-ed25519"))
	writeSSHString(&shortEdBuf, []byte("too-short"))

	badCases := []struct {
		name string
		line string
	}{
		{"empty", ""},
		{"comment", "# ssh-ed25519 AAAA"},
		{"single-field", "ssh-ed25519"},
		{"options-injection", `command="/bin/sh",no-pty ` + edLine},
		{"newline-injection", edLine + "\n" + edLine},
		{"cr-injection", edLine + "\r"},
		{"nul-injection", edLine + "\x00"},
		{"esc-control-char", edLine + " \x1b[31mred"},
		{"unsupported-algo", "ssh-dss " + base64.StdEncoding.EncodeToString(MarshalPublicKeyBlob(pubEd))},
		{"bad-base64", "ssh-ed25519 !!!not-base64!!!"},
		{"algo-mismatch", "ssh-ed25519 " + base64.StdEncoding.EncodeToString(mismatchBuf.Bytes())},
		{"short-ed25519", "ssh-ed25519 " + base64.StdEncoding.EncodeToString(shortEdBuf.Bytes())},
	}
	for _, tc := range badCases {
		if _, _, _, _, err := ParsePublicKey(tc.line); err == nil {
			t.Errorf("ParsePublicKey(%s) unexpectedly succeeded for %q", tc.name, tc.line)
		}
	}
}

func sshMPInt(n *big.Int) []byte {
	if n.Sign() == 0 {
		return nil
	}
	b := n.Bytes()
	if b[0]&0x80 != 0 {
		return append([]byte{0}, b...)
	}
	return b
}
