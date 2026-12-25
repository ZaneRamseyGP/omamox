// Package sshkeys manages Omamox's dedicated Ed25519 SSH identity and
// per-VM OpenSSH configuration files using pure Go standard library crypto.
package sshkeys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"omamox/internal/config"
)

const (
	keyTypeEd25519 = "ssh-ed25519"
	defaultComment = "omamox"
	openSSHMagic   = "openssh-key-v1\x00"
	pemBeginHeader = "-----BEGIN OPENSSH PRIVATE KEY-----"
	pemEndFooter   = "-----END OPENSSH PRIVATE KEY-----"
)

var supportedPublicKeyTypes = map[string]bool{
	"ssh-ed25519":                        true,
	"ssh-rsa":                            true,
	"ecdsa-sha2-nistp256":                true,
	"ecdsa-sha2-nistp384":                true,
	"ecdsa-sha2-nistp521":                true,
	"sk-ssh-ed25519@openssh.com":         true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// KeyPair represents Omamox's managed Ed25519 SSH keypair on disk.
type KeyPair struct {
	PublicKey      string
	Fingerprint    string
	PrivateKeyPath string
	PublicKeyPath  string
}

// HostEntry describes a single VM entry in Omamox's managed ssh_config.
type HostEntry struct {
	VMName   string
	Alias    string
	HostName string
	Port     int
	User     string
}

// Alias returns the canonical SSH host alias for a VM name.
func Alias(vmName string) string {
	return "omamox-" + vmName
}

// Ensure loads an existing managed Ed25519 keypair or generates a new one
// in pure Go (OpenSSH PEM private key + ssh-ed25519 public key) with zero
// external dependencies.
func Ensure(privateKeyPath, publicKeyPath string) (*KeyPair, error) {
	if err := os.MkdirAll(filepath.Dir(privateKeyPath), 0o700); err != nil {
		return nil, fmt.Errorf("create keys dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(publicKeyPath), 0o700); err != nil {
		return nil, fmt.Errorf("create public key dir: %w", err)
	}

	privExists := fileExists(privateKeyPath)
	pubExists := fileExists(publicKeyPath)

	if privExists {
		_ = os.Chmod(privateKeyPath, 0o600)
		var pubLine string
		if pubExists {
			b, err := os.ReadFile(publicKeyPath)
			if err != nil {
				return nil, fmt.Errorf("read public key: %w", err)
			}
			pubLine = strings.TrimSpace(string(b))
		} else {
			// Recover public key from existing OpenSSH private key file.
			privBytes, err := os.ReadFile(privateKeyPath)
			if err != nil {
				return nil, fmt.Errorf("read private key: %w", err)
			}
			pub, err := parseOpenSSHPublicFromPrivate(privBytes)
			if err != nil {
				return nil, fmt.Errorf("parse existing private key: %w", err)
			}
			pubLine = MarshalAuthorizedKey(pub, defaultComment)
			if err := config.WriteFileAtomic(publicKeyPath, []byte(pubLine+"\n"), 0o644); err != nil {
				return nil, fmt.Errorf("write recovered public key: %w", err)
			}
		}
		fp, err := FingerprintFromAuthorizedKey(pubLine)
		if err != nil {
			return nil, fmt.Errorf("invalid managed public key %s: %w", publicKeyPath, err)
		}
		return &KeyPair{
			PublicKey:      pubLine,
			Fingerprint:    fp,
			PrivateKeyPath: privateKeyPath,
			PublicKeyPath:  publicKeyPath,
		}, nil
	}

	// Generate fresh Ed25519 keypair
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 key: %w", err)
	}

	privPEM := MarshalOpenSSHPrivateKey(priv, defaultComment)
	pubLine := MarshalAuthorizedKey(pub, defaultComment)
	fp := FingerprintFromPublicKey(pub)

	if err := config.WriteFileAtomic(privateKeyPath, privPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write private key: %w", err)
	}
	if err := config.WriteFileAtomic(publicKeyPath, []byte(pubLine+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("write public key: %w", err)
	}

	return &KeyPair{
		PublicKey:      pubLine,
		Fingerprint:    fp,
		PrivateKeyPath: privateKeyPath,
		PublicKeyPath:  publicKeyPath,
	}, nil
}

// MarshalPublicKeyBlob encodes an Ed25519 public key into OpenSSH wire format:
// string("ssh-ed25519") || string(pub32).
func MarshalPublicKeyBlob(pub ed25519.PublicKey) []byte {
	var buf bytes.Buffer
	writeSSHString(&buf, []byte(keyTypeEd25519))
	writeSSHString(&buf, pub)
	return buf.Bytes()
}

// MarshalAuthorizedKey formats an Ed25519 public key in OpenSSH authorized_keys format.
func MarshalAuthorizedKey(pub ed25519.PublicKey, comment string) string {
	blob := MarshalPublicKeyBlob(pub)
	b64 := base64.StdEncoding.EncodeToString(blob)
	if strings.TrimSpace(comment) != "" {
		return keyTypeEd25519 + " " + b64 + " " + strings.TrimSpace(comment)
	}
	return keyTypeEd25519 + " " + b64
}

// FingerprintFromPublicKey computes the OpenSSH SHA256 fingerprint for an Ed25519 public key.
func FingerprintFromPublicKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(MarshalPublicKeyBlob(pub))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// ParsePublicKey strictly validates a single-line OpenSSH public key (rejecting
// newlines, control characters, authorized_keys options injection, unsupported
// algorithms, malformed base64, and mismatched wire blobs) and returns the key
// type, canonical single-line key, SHA256 fingerprint, and optional comment.
func ParsePublicKey(line string) (keyType, canonical, fingerprint, comment string, err error) {
	if strings.ContainsAny(line, "\r\n\x00") {
		return "", "", "", "", errors.New("ssh public key must be a single line without newlines or NUL bytes")
	}
	for _, r := range line {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return "", "", "", "", errors.New("ssh public key contains invalid control characters")
		}
	}

	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", "", "", errors.New("empty ssh public key")
	}

	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return "", "", "", "", errors.New("malformed ssh public key (expected '<type> <base64> [comment]')")
	}

	keyType = fields[0]
	if !supportedPublicKeyTypes[keyType] {
		return "", "", "", "", fmt.Errorf("unsupported or invalid ssh key type %q (options prefixes are not allowed)", keyType)
	}

	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", "", "", "", fmt.Errorf("invalid base64 in ssh public key: %w", err)
	}
	if len(blob) < 8 || len(blob) > 16384 {
		return "", "", "", "", errors.New("invalid ssh public key blob size")
	}

	r := bytes.NewReader(blob)
	embeddedType, err := readSSHString(r)
	if err != nil {
		return "", "", "", "", fmt.Errorf("malformed ssh public key blob: %w", err)
	}
	if string(embeddedType) != keyType {
		return "", "", "", "", fmt.Errorf("ssh key type mismatch: header %q != blob %q", keyType, string(embeddedType))
	}

	switch keyType {
	case "ssh-ed25519":
		pub, err := readSSHString(r)
		if err != nil || len(pub) != ed25519.PublicKeySize || r.Len() != 0 {
			return "", "", "", "", errors.New("invalid ssh-ed25519 public key blob")
		}
	case "ssh-rsa":
		e, err := readSSHString(r)
		if err != nil || len(e) == 0 {
			return "", "", "", "", errors.New("invalid ssh-rsa public key exponent")
		}
		n, err := readSSHString(r)
		if err != nil || len(n) == 0 || r.Len() != 0 {
			return "", "", "", "", errors.New("invalid ssh-rsa public key modulus")
		}
	case "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		wantCurve := strings.TrimPrefix(keyType, "ecdsa-sha2-")
		curve, err := readSSHString(r)
		if err != nil || string(curve) != wantCurve {
			return "", "", "", "", fmt.Errorf("invalid %s curve identifier", keyType)
		}
		q, err := readSSHString(r)
		if err != nil || len(q) == 0 || r.Len() != 0 {
			return "", "", "", "", fmt.Errorf("invalid %s public key point", keyType)
		}
	case "sk-ssh-ed25519@openssh.com":
		pub, err := readSSHString(r)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return "", "", "", "", errors.New("invalid sk-ssh-ed25519 public key blob")
		}
		app, err := readSSHString(r)
		if err != nil || len(app) == 0 || r.Len() != 0 {
			return "", "", "", "", errors.New("invalid sk-ssh-ed25519 application string")
		}
	case "sk-ecdsa-sha2-nistp256@openssh.com":
		curve, err := readSSHString(r)
		if err != nil || string(curve) != "nistp256" {
			return "", "", "", "", errors.New("invalid sk-ecdsa-sha2-nistp256 curve identifier")
		}
		q, err := readSSHString(r)
		if err != nil || len(q) == 0 {
			return "", "", "", "", errors.New("invalid sk-ecdsa-sha2-nistp256 public key point")
		}
		app, err := readSSHString(r)
		if err != nil || len(app) == 0 || r.Len() != 0 {
			return "", "", "", "", errors.New("invalid sk-ecdsa-sha2-nistp256 application string")
		}
	}

	sum := sha256.Sum256(blob)
	fingerprint = "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])

	if len(fields) > 2 {
		comment = strings.Join(fields[2:], " ")
	}
	b64 := base64.StdEncoding.EncodeToString(blob)
	if comment != "" {
		canonical = keyType + " " + b64 + " " + comment
	} else {
		canonical = keyType + " " + b64
	}
	return keyType, canonical, fingerprint, comment, nil
}

// FingerprintFromAuthorizedKey computes the OpenSSH SHA256 fingerprint from an
// authorized_keys line (e.g. "ssh-ed25519 AAAA... comment").
func FingerprintFromAuthorizedKey(line string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 {
		return "", errors.New("malformed ssh public key line")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", fmt.Errorf("decode ssh public key base64: %w", err)
	}
	if len(blob) < 8 {
		return "", errors.New("ssh public key blob too short")
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// MarshalOpenSSHPrivateKey encodes an Ed25519 private key in unencrypted
// OpenSSH PROTOCOL.key PEM format ("-----BEGIN OPENSSH PRIVATE KEY-----").
func MarshalOpenSSHPrivateKey(priv ed25519.PrivateKey, comment string) []byte {
	pub := priv.Public().(ed25519.PublicKey)
	pubBlob := MarshalPublicKeyBlob(pub)

	var checkBytes [4]byte
	_, _ = rand.Read(checkBytes[:])
	checkInt := binary.BigEndian.Uint32(checkBytes[:])

	// Build unencrypted private key section, padded to 8-byte block boundary
	// (cipher "none" uses blocksize 8 per OpenSSH PROTOCOL.key).
	var privSection bytes.Buffer
	writeUint32(&privSection, checkInt)
	writeUint32(&privSection, checkInt)
	writeSSHString(&privSection, []byte(keyTypeEd25519))
	writeSSHString(&privSection, pub)
	writeSSHString(&privSection, priv) // 64 bytes: seed(32) || pub(32)
	writeSSHString(&privSection, []byte(comment))
	for pad := byte(1); privSection.Len()%8 != 0; pad++ {
		privSection.WriteByte(pad)
	}

	// Assemble outer openssh-key-v1 binary structure
	var outer bytes.Buffer
	outer.WriteString(openSSHMagic)
	writeSSHString(&outer, []byte("none")) // ciphername
	writeSSHString(&outer, []byte("none")) // kdfname
	writeSSHString(&outer, nil)            // kdfoptions
	writeUint32(&outer, 1)                 // number of keys
	writeSSHString(&outer, pubBlob)
	writeSSHString(&outer, privSection.Bytes())

	// Wrap base64 at 70 columns inside OpenSSH PEM headers
	b64 := base64.StdEncoding.EncodeToString(outer.Bytes())
	var pem bytes.Buffer
	pem.WriteString(pemBeginHeader + "\n")
	for i := 0; i < len(b64); i += 70 {
		end := i + 70
		if end > len(b64) {
			end = len(b64)
		}
		pem.WriteString(b64[i:end])
		pem.WriteByte('\n')
	}
	pem.WriteString(pemEndFooter + "\n")
	return pem.Bytes()
}

// parseOpenSSHPublicFromPrivate extracts the Ed25519 public key from an OpenSSH PEM private key.
func parseOpenSSHPublicFromPrivate(pemData []byte) (ed25519.PublicKey, error) {
	lines := strings.Split(strings.TrimSpace(string(pemData)), "\n")
	var b64 strings.Builder
	inBody := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == pemBeginHeader {
			inBody = true
			continue
		}
		if t == pemEndFooter {
			break
		}
		if inBody {
			b64.WriteString(t)
		}
	}
	raw, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(raw, []byte(openSSHMagic)) {
		return nil, errors.New("missing openssh-key-v1 magic")
	}
	r := bytes.NewReader(raw[len(openSSHMagic):])
	if _, err := readSSHString(r); err != nil { // ciphername
		return nil, err
	}
	if _, err := readSSHString(r); err != nil { // kdfname
		return nil, err
	}
	if _, err := readSSHString(r); err != nil { // kdfoptions
		return nil, err
	}
	var numKeys uint32
	if err := binary.Read(r, binary.BigEndian, &numKeys); err != nil {
		return nil, err
	}
	if numKeys < 1 {
		return nil, errors.New("no keys in private key file")
	}
	pubBlob, err := readSSHString(r)
	if err != nil {
		return nil, err
	}
	pr := bytes.NewReader(pubBlob)
	kt, err := readSSHString(pr)
	if err != nil {
		return nil, err
	}
	if string(kt) != keyTypeEd25519 {
		return nil, fmt.Errorf("unsupported key type %q", string(kt))
	}
	pubBytes, err := readSSHString(pr)
	if err != nil {
		return nil, err
	}
	if len(pubBytes) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("unexpected ed25519 public key length %d", len(pubBytes))
	}
	return ed25519.PublicKey(pubBytes), nil
}

// RenderHostBlock renders a single OpenSSH Host block for a VM.
func RenderHostBlock(e HostEntry, privateKeyPath string) string {
	alias := e.Alias
	if alias == "" {
		alias = Alias(e.VMName)
	}
	host := e.HostName
	if host == "" {
		host = "127.0.0.1"
	}
	port := e.Port
	if port <= 0 {
		port = 22
	}
	user := e.User
	if user == "" {
		user = "omarchy"
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Host %s\n", alias))
	b.WriteString(fmt.Sprintf("    HostName %s\n", host))
	b.WriteString(fmt.Sprintf("    Port %d\n", port))
	b.WriteString(fmt.Sprintf("    User %s\n", user))
	b.WriteString(fmt.Sprintf("    IdentityFile %s\n", quoteSSHConfigPath(privateKeyPath)))
	b.WriteString("    IdentitiesOnly yes\n")
	b.WriteString("    StrictHostKeyChecking no\n")
	b.WriteString("    UserKnownHostsFile /dev/null\n")
	b.WriteString("    LogLevel ERROR\n")
	return b.String()
}

var (
	validSSHHostTokenRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	validSSHHostnameRe  = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
)

// ValidateSSHHostName validates that host is a safe SSH HostName target: either
// 127.0.0.1 (user-mode hostfwd), a routable unicast IPv4 address (not loopback,
// unspecified, multicast, or link-local), or a strict DNS hostname without
// whitespace, newlines, or OpenSSH config injection tokens.
func ValidateSSHHostName(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" || strings.ContainsAny(h, " \t\r\n\x00#\"'%*?!") {
		return false
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		if !addr.Is4() {
			return false
		}
		if addr == netip.MustParseAddr("127.0.0.1") {
			return true
		}
		return !addr.IsLoopback() && !addr.IsUnspecified() && !addr.IsMulticast() && !addr.IsLinkLocalUnicast() && !addr.IsLinkLocalMulticast()
	}
	// Reject numeric-looking dotted quads that failed ParseAddr (e.g. "999.1.2.3")
	allDigitsDots := true
	for _, r := range h {
		if (r < '0' || r > '9') && r != '.' {
			allDigitsDots = false
			break
		}
	}
	if allDigitsDots {
		return false
	}
	return len(h) <= 253 && validSSHHostnameRe.MatchString(h)
}

func isValidHostEntry(e HostEntry) bool {
	alias := e.Alias
	if alias == "" {
		alias = Alias(e.VMName)
	}
	if alias == "" || !validSSHHostTokenRe.MatchString(alias) {
		return false
	}
	host := e.HostName
	if host == "" {
		host = "127.0.0.1"
	}
	if !ValidateSSHHostName(host) {
		return false
	}
	user := e.User
	if user == "" {
		user = "omarchy"
	}
	if !validSSHHostTokenRe.MatchString(user) {
		return false
	}
	if e.Port < 0 || e.Port > 65535 {
		return false
	}
	return true
}

// RenderSSHConfig builds the full managed ssh_config file for all VMs,
// skipping any entry with an invalid or unsafe HostName, Alias, or User.
func RenderSSHConfig(entries []HostEntry, privateKeyPath string) string {
	sorted := make([]HostEntry, 0, len(entries))
	for _, e := range entries {
		if isValidHostEntry(e) {
			sorted = append(sorted, e)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		ai := sorted[i].Alias
		if ai == "" {
			ai = Alias(sorted[i].VMName)
		}
		aj := sorted[j].Alias
		if aj == "" {
			aj = Alias(sorted[j].VMName)
		}
		return ai < aj
	})

	var b strings.Builder
	b.WriteString("# Managed by Omamox — do not edit by hand.\n")
	b.WriteString("# Included automatically from ~/.ssh/config so `ssh omamox-<vm>` and `gliff omamox-<vm>` work out of the box.\n")
	for _, e := range sorted {
		b.WriteByte('\n')
		b.WriteString(RenderHostBlock(e, privateKeyPath))
	}
	return b.String()
}

// WriteSSHConfig atomically writes Omamox's managed ssh_config file.
func WriteSSHConfig(sshConfigPath string, entries []HostEntry, privateKeyPath string) error {
	if err := os.MkdirAll(filepath.Dir(sshConfigPath), 0o755); err != nil {
		return err
	}
	content := RenderSSHConfig(entries, privateKeyPath)
	return config.WriteFileAtomic(sshConfigPath, []byte(content), 0o600)
}

// EnsureUserSSHInclude ensures ~/.ssh/config contains an `Include <sshConfigPath>`
// directive at the top of the file so `gliff omamox-<name>` and `ssh omamox-<name>`
// work out of the box without passing `-F`.
func EnsureUserSSHInclude(sshConfigPath string) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return fmt.Errorf("resolve home dir: %w", err)
	}
	return EnsureSSHIncludeInFile(filepath.Join(home, ".ssh", "config"), sshConfigPath)
}

// EnsureSSHIncludeInFile idempotently prepends `Include <sshConfigPath>` to userConfigPath.
// If userConfigPath is a symlink (e.g. dotfile manager), it resolves the symlink target so
// the symlink itself is preserved rather than replaced.
func EnsureSSHIncludeInFile(userConfigPath, sshConfigPath string) error {
	targetPath := userConfigPath
	if resolved, err := filepath.EvalSymlinks(userConfigPath); err == nil {
		targetPath = resolved
	}
	sshDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return err
	}

	existing := ""
	if b, err := os.ReadFile(targetPath); err == nil {
		existing = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	includeLine := "Include " + quoteSSHConfigPath(sshConfigPath)
	cleanTarget := filepath.Clean(sshConfigPath)

	for _, line := range strings.Split(existing, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "Include") {
			rest := strings.TrimSpace(trimmed[len(fields[0]):])
			rest = strings.Trim(rest, `"`)
			if filepath.Clean(rest) == cleanTarget {
				return nil
			}
		}
	}

	var updated strings.Builder
	updated.WriteString("# Added by Omamox for `ssh omamox-<vm>` and `gliff omamox-<vm>`\n")
	updated.WriteString(includeLine + "\n")
	if strings.TrimSpace(existing) != "" {
		updated.WriteByte('\n')
		updated.WriteString(existing)
		if !strings.HasSuffix(existing, "\n") {
			updated.WriteByte('\n')
		}
	}

	return config.WriteFileAtomic(targetPath, []byte(updated.String()), 0o600)
}

// MergeAuthorizedKeys combines multiple single- or multi-line SSH public key strings,
// trimming whitespace and removing blanks, comments, and duplicates while preserving order.
func MergeAuthorizedKeys(sources ...string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, src := range sources {
		for _, line := range strings.Split(src, "\n") {
			k := strings.TrimSpace(line)
			if k == "" || strings.HasPrefix(k, "#") {
				continue
			}
			dedupKey := k
			if fields := strings.Fields(k); len(fields) >= 2 && supportedPublicKeyTypes[fields[0]] {
				dedupKey = fields[0] + " " + fields[1]
			}
			if seen[dedupKey] {
				continue
			}
			seen[dedupKey] = true
			out = append(out, k)
		}
	}
	return out
}

func quoteSSHConfigPath(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `"` + p + `"`
	}
	return p
}

func writeUint32(buf *bytes.Buffer, v uint32) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	buf.Write(b[:])
}

func writeSSHString(buf *bytes.Buffer, data []byte) {
	writeUint32(buf, uint32(len(data)))
	buf.Write(data)
}

func readSSHString(r *bytes.Reader) ([]byte, error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n > uint32(r.Len()) {
		return nil, errors.New("truncated ssh string")
	}
	out := make([]byte, n)
	if _, err := r.Read(out); err != nil {
		return nil, err
	}
	return out, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
