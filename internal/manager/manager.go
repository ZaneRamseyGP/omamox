package manager

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/sshkeys"
	"omamox/internal/store"
)

var (
	// ErrNotFound indicates a requested VM, image, or snapshot does not exist.
	ErrNotFound = store.ErrNotFound
	// ErrExists indicates a VM or image with the same name already exists.
	ErrExists = store.ErrExists
	// ErrInvalid indicates invalid caller input.
	ErrInvalid = errors.New("invalid argument")
	// ErrConflict indicates an operation is not valid for the VM's current state.
	ErrConflict = errors.New("state conflict")
)

var (
	validNameRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)
	validSnapRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	validUsernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	validBridgeRe   = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,15}$`)
)

// backendOps abstracts external QEMU / OS execution calls so Manager can be
// thoroughly unit tested even on hosts without qemu-system-x86_64 or qemu-img.
type backendOps struct {
	detect                 func() qemu.Capabilities
	detectHostTailscale    func() qemu.HostTailscaleStatus
	createBlankDisk        func(destPath string, sizeGB int) error
	createOverlayDisk      func(destPath, basePath, baseFormat string, sizeGB int) error
	resizeDisk             func(diskPath string, sizeGB int) error
	convertToBase          func(srcPath, destPath string) error
	inspectDisk            func(path string) (*qemu.DiskInfo, error)
	listDiskSnapshots      func(diskPath string) ([]model.Snapshot, error)
	createOfflineSnapshot  func(diskPath, name string) error
	restoreOfflineSnapshot func(diskPath, name string) error
	deleteOfflineSnapshot  func(diskPath, name string) error
	ensureOVMFVars         func(paths qemu.VMPaths, caps qemu.Capabilities, cacheDir string) error
	launchVM               func(vm *model.VM, paths qemu.VMPaths, boot qemu.BootOptions, caps qemu.Capabilities) (int, error)
	processAlive           func(pid int, vmName string) bool
	queryGuestIPs          func(sockPath string, timeout time.Duration) []string
	guestPing              func(sockPath string, timeout time.Duration) error
	guestExec              func(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (int, string, string, error)
	lookPathGliff          func() (string, error)
	spawnGliff             func(bin string, args []string) error
	ensureSSHInclude       func(sshConfigPath string) error
	hostSSHKey             func() string
}

func defaultBackendOps() backendOps {
	return backendOps{
		detect:                 qemu.Detect,
		detectHostTailscale:    qemu.DetectHostTailscale,
		createBlankDisk:        qemu.CreateBlankDisk,
		createOverlayDisk:      qemu.CreateOverlayDisk,
		resizeDisk:             qemu.ResizeDisk,
		convertToBase:          qemu.ConvertToBase,
		inspectDisk:            qemu.InspectDisk,
		listDiskSnapshots:      qemu.ListDiskSnapshots,
		createOfflineSnapshot:  qemu.CreateOfflineSnapshot,
		restoreOfflineSnapshot: qemu.RestoreOfflineSnapshot,
		deleteOfflineSnapshot:  qemu.DeleteOfflineSnapshot,
		ensureOVMFVars:         qemu.EnsureOVMFVars,
		launchVM:               qemu.LaunchWithBoot,
		processAlive:           qemu.VMProcessAlive,
		queryGuestIPs:          qemu.QueryGuestIPs,
		guestPing:              qemu.GuestPing,
		guestExec:              qemu.GuestExec,
		lookPathGliff:          func() (string, error) { return exec.LookPath("gliff") },
		spawnGliff:             spawnGliffDetached,
		ensureSSHInclude:       sshkeys.EnsureUserSSHInclude,
		hostSSHKey:             config.DefaultSSHPublicKey,
	}
}

// Manager coordinates VM lifecycle, disk/image management, snapshots,
// managed SSH keys, Gliff integration, and live state reconciliation.
type Manager struct {
	cfg    config.Config
	store  *store.Store
	sshKey *sshkeys.KeyPair
	ops    backendOps

	vmMu       sync.Mutex // serializes mutating VM & image operations
	sshCfgMu   sync.Mutex // serializes ssh_config file writes
	authKeysMu sync.Mutex // serializes authorized_keys.json read/write operations
	authKeys   []model.AuthorizedSSHKey
	tsMu       sync.Mutex // serializes Tailscale key & config file operations

	poolMu           sync.Mutex // serializes pool config, error, and warm trackers
	poolCfg          model.PoolConfig
	poolLastErr      string
	poolWarming      map[string]context.CancelFunc
	poolWakeCh       chan struct{}
	poolStarted      bool
	poolWarmTimeout  time.Duration
	poolSyncInterval time.Duration

	subMu sync.RWMutex
	subs  map[int]chan model.Event
	nextS int

	stopCh    chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// New initializes a Manager, ensures directories and Omamox's managed Ed25519
// SSH keypair, reconciles any surviving VMs, and starts the background monitor.
func New(cfg config.Config) (*Manager, error) {
	return newWithOps(cfg, defaultBackendOps())
}

func newWithOps(cfg config.Config, ops backendOps) (*Manager, error) {
	if err := cfg.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}
	st, err := store.Open(cfg.StatePath())
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	kp, err := sshkeys.Ensure(cfg.PrivateKeyPath(), cfg.PublicKeyPath())
	if err != nil {
		return nil, fmt.Errorf("ensure ssh keypair: %w", err)
	}

	m := &Manager{
		cfg:              cfg,
		store:            st,
		sshKey:           kp,
		ops:              ops,
		subs:             make(map[int]chan model.Event),
		stopCh:           make(chan struct{}),
		poolWarming:      make(map[string]context.CancelFunc),
		poolWakeCh:       make(chan struct{}, 1),
		poolWarmTimeout:  defaultPoolWarmLimit,
		poolSyncInterval: defaultPoolSyncEvery,
	}
	m.poolCfg = m.loadPoolConfig()
	m.authKeys = m.loadAuthorizedSSHKeys()

	m.reconcileAll()
	_ = m.syncSSHConfig()
	m.maybeEnsureUserSSHInclude()

	m.wg.Add(1)
	go m.monitorLoop()
	return m, nil
}

// StartAutoStartVMs asynchronously starts all stopped VMs marked with AutoStart=true.
// Intended to be invoked by the daemon on startup (not by offline CLI helpers or tests).
func (m *Manager) StartAutoStartVMs() {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for _, vm := range m.store.ListVMs() {
			select {
			case <-m.stopCh:
				return
			default:
			}
			if !vm.PoolStandby && vm.AutoStart && vm.State == model.StateStopped {
				_, _ = m.StartVM(vm.Name)
			}
		}
	}()
}

// Close shuts down background reconciliation and auto-start tasks cleanly.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		close(m.stopCh)
		m.wg.Wait()
		m.subMu.Lock()
		for id, ch := range m.subs {
			delete(m.subs, id)
			close(ch)
		}
		m.subMu.Unlock()
	})
	return nil
}

// Config returns the active Omamox configuration.
func (m *Manager) Config() config.Config { return m.cfg }

// Subscribe registers a listener for live VM, image, and host events.
func (m *Manager) Subscribe() (<-chan model.Event, func()) {
	ch := make(chan model.Event, 32)
	m.subMu.Lock()
	id := m.nextS
	m.nextS++
	m.subs[id] = ch
	m.subMu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.subMu.Lock()
			if existing, ok := m.subs[id]; ok {
				delete(m.subs, id)
				close(existing)
			}
			m.subMu.Unlock()
		})
	}
}

func (m *Manager) emit(evType, vmName string, payload any) {
	ev := model.Event{
		Type:      evType,
		VM:        vmName,
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
	m.subMu.RLock()
	defer m.subMu.RUnlock()
	for _, ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// HostInfo returns live host metrics and VM/image summary counts.
func (m *Manager) HostInfo() model.HostInfo {
	vms := m.ListVMs()
	running := 0
	for _, vm := range vms {
		if vm.State == model.StateRunning || vm.State == model.StatePaused {
			running++
		}
	}
	return qemu.HostStats(m.cfg.DataDir, len(vms), running, len(m.store.ListImages()))
}

// Doctor returns host readiness checks including QEMU, KVM, OVMF, Gliff, and SSH identity.
func (m *Manager) Doctor() []model.DoctorCheck {
	checks := qemu.Doctor(m.cfg.DataDir)
	return append(checks, model.DoctorCheck{
		Name:   "Omamox managed SSH key",
		OK:     m.sshKey != nil && m.sshKey.PublicKey != "",
		Detail: fmt.Sprintf("%s (%s)", m.sshKey.Fingerprint, m.sshKey.PrivateKeyPath),
	})
}

// Presets returns the built-in Omarchy VM resource profiles.
func (m *Manager) Presets() []model.Preset { return config.Presets() }

// SSHKeyInfo returns Omamox's managed Ed25519 SSH identity metadata,
// saved authorized public keys, and detected host SSH public key.
func (m *Manager) SSHKeyInfo() model.SSHKeyInfo {
	return model.SSHKeyInfo{
		PublicKey:      m.sshKey.PublicKey,
		Fingerprint:    m.sshKey.Fingerprint,
		PrivateKeyPath: m.sshKey.PrivateKeyPath,
		SSHConfigPath:  m.cfg.SSHConfigPath(),
		AuthorizedKeys: m.ListAuthorizedSSHKeys(),
		HostSSHKey:     m.hostDefaultSSHKey(),
	}
}

func (m *Manager) hostDefaultSSHKey() string {
	var raw string
	if m.ops.hostSSHKey != nil {
		raw = m.ops.hostSSHKey()
	} else {
		raw = config.DefaultSSHPublicKey()
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if _, canonical, _, _, err := sshkeys.ParsePublicKey(trimmed); err == nil {
			return canonical
		}
		return trimmed
	}
	return ""
}

func (m *Manager) loadAuthorizedSSHKeys() []model.AuthorizedSSHKey {
	b, err := os.ReadFile(m.cfg.AuthorizedKeysPath())
	if err != nil {
		return []model.AuthorizedSSHKey{}
	}
	var keys []model.AuthorizedSSHKey
	if err := json.Unmarshal(b, &keys); err != nil || keys == nil {
		return []model.AuthorizedSSHKey{}
	}
	return keys
}

func (m *Manager) saveAuthorizedSSHKeysLocked(keys []model.AuthorizedSSHKey) error {
	if err := os.MkdirAll(m.cfg.KeysDir(), 0o700); err != nil {
		return fmt.Errorf("create keys dir: %w", err)
	}
	_ = os.Chmod(m.cfg.KeysDir(), 0o700)
	if keys == nil {
		keys = []model.AuthorizedSSHKey{}
	}
	raw, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileAtomic(m.cfg.AuthorizedKeysPath(), raw, 0o600)
}

// ListAuthorizedSSHKeys returns all user-managed SSH public keys injected into new VMs.
func (m *Manager) ListAuthorizedSSHKeys() []model.AuthorizedSSHKey {
	m.authKeysMu.Lock()
	defer m.authKeysMu.Unlock()
	out := make([]model.AuthorizedSSHKey, len(m.authKeys))
	copy(out, m.authKeys)
	return out
}

// AddAuthorizedSSHKeys validates and saves one or more newline-separated SSH public keys,
// skipping blank/comment lines, deduplicating by SHA256 fingerprint, and using the key's
// comment as fallback label when req.Label is empty.
func (m *Manager) AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
	reqLabel := strings.TrimSpace(req.Label)
	if strings.ContainsAny(reqLabel, "\r\n\x00") {
		return nil, fmt.Errorf("%w: invalid key label (must not contain newlines or NUL bytes)", ErrInvalid)
	}
	for _, r := range reqLabel {
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("%w: invalid key label (must not contain control characters)", ErrInvalid)
		}
	}
	if len([]rune(reqLabel)) > 128 {
		return nil, fmt.Errorf("%w: key label too long (max 128 characters)", ErrInvalid)
	}

	type parsedKey struct {
		keyType     string
		canonical   string
		fingerprint string
		comment     string
	}
	var parsed []parsedKey
	normalized := strings.ReplaceAll(req.PublicKey, "\r\n", "\n")
	for idx, rawLine := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		kt, canonical, fp, comment, err := sshkeys.ParsePublicKey(rawLine)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrInvalid, idx+1, err)
		}
		parsed = append(parsed, parsedKey{
			keyType:     kt,
			canonical:   canonical,
			fingerprint: fp,
			comment:     comment,
		})
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("%w: no SSH public keys provided", ErrInvalid)
	}

	m.authKeysMu.Lock()
	existingFP := make(map[string]bool, len(m.authKeys)+len(parsed))
	existingID := make(map[string]bool, len(m.authKeys)+len(parsed))
	for _, k := range m.authKeys {
		existingFP[k.Fingerprint] = true
		existingID[k.ID] = true
	}

	next := make([]model.AuthorizedSSHKey, len(m.authKeys), len(m.authKeys)+len(parsed))
	copy(next, m.authKeys)
	added := make([]model.AuthorizedSSHKey, 0, len(parsed))
	now := time.Now().UTC()

	for _, pk := range parsed {
		if existingFP[pk.fingerprint] {
			continue
		}
		existingFP[pk.fingerprint] = true
		id := randomAuthorizedKeyID(existingID)
		existingID[id] = true

		label := reqLabel
		if label != "" && len(parsed) > 1 {
			label = fmt.Sprintf("%s-%d", reqLabel, len(added)+1)
		}
		if label == "" {
			label = strings.TrimSpace(pk.comment)
			if len([]rune(label)) > 128 {
				label = string([]rune(label)[:128])
			}
		}
		if label == "" {
			suffix := strings.TrimPrefix(id, "key-")
			if len(suffix) > 6 {
				suffix = suffix[:6]
			}
			label = shortSSHKeyType(pk.keyType) + "-" + suffix
		}

		entry := model.AuthorizedSSHKey{
			ID:          id,
			Label:       label,
			KeyType:     pk.keyType,
			PublicKey:   pk.canonical,
			Fingerprint: pk.fingerprint,
			AddedAt:     now,
		}
		next = append(next, entry)
		added = append(added, entry)
	}

	if len(added) > 0 {
		if err := m.saveAuthorizedSSHKeysLocked(next); err != nil {
			m.authKeysMu.Unlock()
			return nil, fmt.Errorf("write authorized keys: %w", err)
		}
		m.authKeys = next
	}
	m.authKeysMu.Unlock()

	if len(added) > 0 {
		m.emit("sshkeys.updated", "", m.SSHKeyInfo())
	}
	return added, nil
}

// DeleteAuthorizedSSHKey removes a saved authorized SSH public key matching id or label.
func (m *Manager) DeleteAuthorizedSSHKey(id string) error {
	target := strings.TrimSpace(id)
	if target == "" {
		return fmt.Errorf("%w: key id or label is required", ErrInvalid)
	}

	m.authKeysMu.Lock()
	matchIdx := -1
	for i, k := range m.authKeys {
		if k.ID == target {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		for i, k := range m.authKeys {
			if k.Label == target {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx < 0 {
		m.authKeysMu.Unlock()
		return fmt.Errorf("%w: authorized ssh key %q not found", ErrNotFound, target)
	}

	next := make([]model.AuthorizedSSHKey, 0, len(m.authKeys)-1)
	next = append(next, m.authKeys[:matchIdx]...)
	next = append(next, m.authKeys[matchIdx+1:]...)
	if err := m.saveAuthorizedSSHKeysLocked(next); err != nil {
		m.authKeysMu.Unlock()
		return fmt.Errorf("write authorized keys: %w", err)
	}
	m.authKeys = next
	m.authKeysMu.Unlock()

	m.emit("sshkeys.updated", "", m.SSHKeyInfo())
	return nil
}

func randomAuthorizedKeyID(existing map[string]bool) string {
	for range 16 {
		var b [4]byte
		if _, err := rand.Read(b[:]); err == nil {
			cand := "key-" + hex.EncodeToString(b[:])
			if !existing[cand] {
				return cand
			}
		}
	}
	return fmt.Sprintf("key-%08x", time.Now().UnixNano()&0xffffffff)
}

func shortSSHKeyType(keyType string) string {
	switch keyType {
	case "ssh-ed25519":
		return "ed25519"
	case "ssh-rsa":
		return "rsa"
	case "sk-ssh-ed25519@openssh.com":
		return "sk-ed25519"
	case "sk-ecdsa-sha2-nistp256@openssh.com":
		return "sk-ecdsa"
	default:
		return strings.TrimPrefix(keyType, "ecdsa-sha2-")
	}
}

// PrepScript returns the golden image first-boot provisioning setup script.
func (m *Manager) PrepScript() string { return qemu.GoldenImagePrepScript() }

type tailscaleDiskConfig struct {
	DefaultTags  string `json:"default_tags,omitempty"`
	TailscaleSSH *bool  `json:"tailscale_ssh,omitempty"`
}

func (m *Manager) detectHostTailscale() qemu.HostTailscaleStatus {
	if m.ops.detectHostTailscale != nil {
		return m.ops.detectHostTailscale()
	}
	return qemu.DetectHostTailscale()
}

func (m *Manager) loadTailscaleDiskConfigLocked() (defaultTags string, tsSSH bool) {
	tsSSH = true
	b, err := os.ReadFile(m.cfg.TailscaleConfigPath())
	if err != nil {
		return "", tsSSH
	}
	var dc tailscaleDiskConfig
	if err := json.Unmarshal(b, &dc); err != nil {
		return "", tsSSH
	}
	if validated, err := qemu.ValidateTailscaleTags(dc.DefaultTags); err == nil {
		defaultTags = validated
	}
	if dc.TailscaleSSH != nil {
		tsSSH = *dc.TailscaleSSH
	}
	return defaultTags, tsSSH
}

func (m *Manager) activeTailscaleAuthKeyLocked() (key string, envOverride bool) {
	if envKey := strings.TrimSpace(os.Getenv("OMAMOX_TAILSCALE_AUTHKEY")); envKey != "" {
		return envKey, true
	}
	if b, err := os.ReadFile(m.cfg.TailscaleKeyPath()); err == nil {
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, false
		}
	}
	return "", false
}

// TailscaleStatus returns Omamox's Tailnet enrollment configuration (with masked key hint)
// alongside live host Tailscale status.
func (m *Manager) TailscaleStatus() model.TailscaleConfig {
	m.tsMu.Lock()
	defaultTags, tsSSH := m.loadTailscaleDiskConfigLocked()
	key, envOverride := m.activeTailscaleAuthKeyLocked()
	m.tsMu.Unlock()

	hostTS := m.detectHostTailscale()
	return model.TailscaleConfig{
		Configured:      key != "",
		KeyHint:         maskTailscaleKey(key),
		EnvOverride:     envOverride,
		DefaultTags:     defaultTags,
		TailscaleSSH:    tsSSH,
		HostTailnet:     hostTS.Tailnet,
		HostTailscaleIP: hostTS.IP,
		HostConnected:   hostTS.Connected,
	}
}

// SetTailscaleConfig validates and persists Omamox's Tailscale auth key (0600) and default options.
func (m *Manager) SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
	tags, err := qemu.ValidateTailscaleTags(req.DefaultTags)
	if err != nil {
		return model.TailscaleConfig{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	authKey := strings.TrimSpace(req.AuthKey)
	if authKey != "" {
		if err := validateTailscaleAuthKey(authKey); err != nil {
			return model.TailscaleConfig{}, err
		}
	}

	m.tsMu.Lock()
	_, curSSH := m.loadTailscaleDiskConfigLocked()
	newSSH := curSSH
	if req.TailscaleSSH != nil {
		newSSH = *req.TailscaleSSH
	}

	if authKey != "" {
		if err := os.MkdirAll(m.cfg.KeysDir(), 0o700); err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, fmt.Errorf("create keys dir: %w", err)
		}
		_ = os.Chmod(m.cfg.KeysDir(), 0o700)
		if err := config.WriteFileAtomic(m.cfg.TailscaleKeyPath(), []byte(authKey+"\n"), 0o600); err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, fmt.Errorf("write tailscale key: %w", err)
		}
	}

	diskCfg := tailscaleDiskConfig{
		DefaultTags:  tags,
		TailscaleSSH: &newSSH,
	}
	raw, err := json.MarshalIndent(diskCfg, "", "  ")
	if err != nil {
		m.tsMu.Unlock()
		return model.TailscaleConfig{}, err
	}
	raw = append(raw, '\n')
	if err := config.WriteFileAtomic(m.cfg.TailscaleConfigPath(), raw, 0o600); err != nil {
		m.tsMu.Unlock()
		return model.TailscaleConfig{}, fmt.Errorf("write tailscale config: %w", err)
	}
	m.tsMu.Unlock()

	status := m.TailscaleStatus()
	m.emit("tailscale.updated", "", status)
	return status, nil
}

// ClearTailscaleKey deletes Omamox's saved Tailscale auth key file.
func (m *Manager) ClearTailscaleKey() error {
	m.tsMu.Lock()
	err := os.Remove(m.cfg.TailscaleKeyPath())
	m.tsMu.Unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove tailscale key: %w", err)
	}
	m.emit("tailscale.updated", "", m.TailscaleStatus())
	return nil
}

func (m *Manager) resolveTailscaleForCreate(req model.CreateVMRequest) (enabled, tsSSH bool, tags, authKey string, err error) {
	reqTags, err := qemu.ValidateTailscaleTags(req.TailscaleTags)
	if err != nil {
		return false, false, "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	m.tsMu.Lock()
	defTags, defSSH := m.loadTailscaleDiskConfigLocked()
	savedKey, _ := m.activeTailscaleAuthKeyLocked()
	m.tsMu.Unlock()

	authKey = strings.TrimSpace(req.TailscaleAuthKey)
	if authKey == "" {
		authKey = savedKey
	}

	if req.Tailscale != nil {
		enabled = *req.Tailscale
	} else {
		enabled = authKey != ""
	}
	if !enabled {
		return false, false, "", "", nil
	}

	if authKey == "" {
		return false, false, "", "", fmt.Errorf("%w: tailscale enabled but no auth key configured (run 'omamox tailscale set-key <key>' or pass --tailscale-key)", ErrInvalid)
	}
	if err := validateTailscaleAuthKey(authKey); err != nil {
		return false, false, "", "", err
	}

	tsSSH = defSSH
	if req.TailscaleSSH != nil {
		tsSSH = *req.TailscaleSSH
	}
	tags = reqTags
	if tags == "" {
		tags = defTags
	}
	return true, tsSSH, tags, authKey, nil
}

func validateTailscaleAuthKey(key string) error {
	k := strings.TrimSpace(key)
	if len(k) < 8 || len(k) > 512 {
		return fmt.Errorf("%w: invalid tailscale auth key length", ErrInvalid)
	}
	if strings.ContainsAny(k, " \t\r\n\x00") {
		return fmt.Errorf("%w: invalid tailscale auth key (must not contain whitespace or control characters)", ErrInvalid)
	}
	return nil
}

func maskTailscaleKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return "****"
	}
	last4 := k[len(k)-4:]
	if strings.HasPrefix(k, "tskey-auth-") {
		if len(k) > len("tskey-auth-")+4 {
			return "tskey-auth-..." + last4
		}
		return "tskey-auth-..."
	}
	if strings.HasPrefix(k, "tskey-") && len(k) > len("tskey-")+4 {
		return "tskey-..." + last4
	}
	return "..." + last4
}

// VMPaths returns all filesystem and runtime socket paths for a VM.
// For VMs claimed from the standby pool, paths resolve against RuntimeName.
func (m *Manager) VMPaths(name string) qemu.VMPaths {
	runtimeName := name
	if vm, err := m.store.GetVM(name); err == nil && vm != nil {
		runtimeName = vm.EffectiveRuntimeName()
	}
	return qemu.ResolveVMPaths(m.cfg.VMDir(runtimeName), m.cfg.VMRunDir(runtimeName))
}

func (m *Manager) vmPathsFor(vm *model.VM) qemu.VMPaths {
	runtimeName := vm.EffectiveRuntimeName()
	return qemu.ResolveVMPaths(m.cfg.VMDir(runtimeName), m.cfg.VMRunDir(runtimeName))
}

// ListVMs returns all user-facing VMs sorted by name (excluding internal standby pool VMs).
func (m *Manager) ListVMs() []*model.VM {
	all := m.store.ListVMs()
	out := make([]*model.VM, 0, len(all))
	for _, vm := range all {
		if vm.PoolStandby {
			continue
		}
		out = append(out, vm)
	}
	return out
}

// GetVM returns a single VM reconciled against live QEMU state.
func (m *Manager) GetVM(name string) (*model.VM, error) {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	return m.reconcileVMLocked(vm), nil
}

// CreateVM creates a new Omarchy Tiny or Full Omarchy VM instance, allocates
// networking and disk storage, generates its NoCloud seed ISO (injecting
// Omamox's managed SSH key + optional user key + user/password/autologin/mode),
// and optionally starts it immediately. When StartNow is true and a matching
// pre-warmed standby VM is ready in the pool, CreateVM claims and resumes it
// in sub-second time via QMP + qemu-guest-agent guest-exec.
func (m *Manager) CreateVM(req model.CreateVMRequest) (*model.VM, error) {
	spec, err := m.validateCreateRequest(req)
	if err != nil {
		return nil, err
	}
	if claimed, ok, err := m.tryClaimStandby(spec); ok || err != nil {
		return claimed, err
	}
	vm, err := m.createVMLocked(spec)
	if err != nil {
		return nil, err
	}
	if spec.startNow {
		return m.StartVM(vm.Name)
	}
	return vm, nil
}

func (m *Manager) createVMLocked(spec validatedCreateSpec) (*model.VM, error) {
	name := spec.name
	diskGB := spec.diskGB

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	if _, err := m.store.GetVM(name); err == nil {
		return nil, fmt.Errorf("%w: vm %q already exists", ErrExists, name)
	}

	var baseImg *model.Image
	if spec.image != "" {
		img, err := m.store.GetImage(spec.image)
		if err != nil {
			return nil, fmt.Errorf("%w: base image %q not found", ErrNotFound, spec.image)
		}
		if img.Kind != model.ImageKindBase {
			return nil, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, spec.image, img.Kind)
		}
		if _, err := os.Stat(img.Path); err != nil {
			return nil, fmt.Errorf("base image file missing (%s): %w", img.Path, err)
		}
		if img.VirtualSize > 0 {
			minDiskGB := int((img.VirtualSize + (1 << 30) - 1) / (1 << 30))
			if spec.explicitDisk > 0 && spec.explicitDisk < minDiskGB {
				return nil, fmt.Errorf("%w: disk_gb (%dG) is smaller than base image %q virtual size (%dG)", ErrInvalid, spec.explicitDisk, img.Name, minDiskGB)
			}
			diskGB = max(diskGB, minDiskGB)
		}
		baseImg = img
	}

	if spec.iso != "" {
		if _, err := m.resolveISOPath(spec.iso); err != nil {
			return nil, err
		}
	}

	sshPort := 0
	if spec.netMode == "user" {
		port, err := m.allocateSSHPort()
		if err != nil {
			return nil, err
		}
		sshPort = port
	}

	paths := m.VMPaths(name)
	cleanup, err := ensureVMDirs(paths)
	if err != nil {
		return nil, err
	}

	vm := &model.VM{
		Name:              name,
		Image:             spec.image,
		ISO:               spec.iso,
		Mode:              spec.mode,
		Preset:            spec.preset,
		VCPUs:             spec.vcpus,
		MemoryMB:          spec.memMB,
		DiskGB:            diskGB,
		TinyMode:          spec.tinyMode,
		UEFI:              spec.uefi,
		NetworkMode:       spec.netMode,
		BridgeName:        spec.bridgeName,
		SSHPort:           sshPort,
		PortForwards:      spec.portForwards,
		Shares:            spec.shares,
		SSHPublicKey:      spec.storedPubKey,
		Username:          spec.username,
		PasswordSet:       spec.password != "",
		PasswordlessLogin: spec.passwordless,
		AutoStart:         spec.autoStart,
		BootSnapshot:      spec.bootSnap,
		Tailscale:         spec.tsEnabled,
		TailscaleSSH:      spec.tsSSH,
		TailscaleTags:     spec.tsTags,
		Notes:             spec.notes,
		State:             model.StateStopped,
		CreatedAt:         time.Now().UTC(),
	}

	// Run independent VM preparation steps concurrently (disk creation, seed.iso, cached OVMF_VARS copy)
	prepTasks := []func() error{
		func() error {
			if baseImg != nil {
				return m.ops.createOverlayDisk(paths.Disk, baseImg.Path, baseImg.Format, diskGB)
			}
			return m.ops.createBlankDisk(paths.Disk, diskGB)
		},
		func() error {
			if err := m.writeSeedISO(vm, paths, spec.password, spec.tsAuthKey); err != nil {
				return fmt.Errorf("write seed.iso: %w", err)
			}
			return nil
		},
	}
	if vm.UEFI && m.ops.ensureOVMFVars != nil {
		caps := m.ops.detect()
		prepTasks = append(prepTasks, func() error {
			return m.ops.ensureOVMFVars(paths, caps, m.cfg.CacheDir())
		})
	}
	if err := runParallel(prepTasks...); err != nil {
		cleanup()
		return nil, err
	}

	if info, err := m.ops.inspectDisk(paths.Disk); err == nil && info != nil {
		vm.DiskActual = info.ActualSize
		vm.DiskVirtual = info.VirtualSize
	} else if st, err := os.Stat(paths.Disk); err == nil {
		vm.DiskActual = st.Size()
		vm.DiskVirtual = int64(diskGB) * 1024 * 1024 * 1024
	}

	if err := m.store.CreateVM(vm); err != nil {
		cleanup()
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", vm.Name, vm)
	return vm, nil
}

// UpdateVM updates VM configuration fields. Hardware, mode, and provisioning
// updates require the VM to be stopped; notes and auto_start can change live.
func (m *Manager) UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error) {
	if req.Shares != nil {
		if err := validateShares(req.Shares); err != nil {
			return nil, err
		}
	}
	if req.PortForwards != nil {
		if err := validatePortForwards(req.PortForwards); err != nil {
			return nil, err
		}
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)

	needsStopped := req.VCPUs != nil || req.MemoryMB != nil || req.DiskGB != nil ||
		req.Mode != nil || req.TinyMode != nil || req.PasswordlessLogin != nil ||
		req.ISO != nil || req.PortForwards != nil || req.Shares != nil

	if needsStopped && vm.State != model.StateStopped && vm.State != model.StateError {
		return nil, fmt.Errorf("%w: stop VM %q before modifying hardware or boot settings", ErrConflict, name)
	}

	var newMode string
	var newTiny bool
	modeChanged := req.Mode != nil || req.TinyMode != nil
	if modeChanged {
		modeStr := ""
		if req.Mode != nil {
			modeStr = *req.Mode
		}
		if newMode, newTiny, err = resolveMode(modeStr, req.TinyMode); err != nil {
			return nil, err
		}
	}

	if req.VCPUs != nil && *req.VCPUs < 1 {
		return nil, fmt.Errorf("%w: vcpus must be >= 1", ErrInvalid)
	}
	if req.MemoryMB != nil && *req.MemoryMB < 256 {
		return nil, fmt.Errorf("%w: memory_mb must be >= 256", ErrInvalid)
	}
	if req.DiskGB != nil && *req.DiskGB < vm.DiskGB {
		return nil, fmt.Errorf("%w: disk cannot be shrunk (%dG -> %dG)", ErrInvalid, vm.DiskGB, *req.DiskGB)
	}
	if req.ISO != nil && strings.TrimSpace(*req.ISO) != "" {
		if _, err := m.resolveISOPath(strings.TrimSpace(*req.ISO)); err != nil {
			return nil, err
		}
	}

	paths := m.VMPaths(name)
	if req.DiskGB != nil && *req.DiskGB > vm.DiskGB {
		if err := m.ops.resizeDisk(paths.Disk, *req.DiskGB); err != nil {
			return nil, err
		}
	}

	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		if req.VCPUs != nil {
			v.VCPUs = *req.VCPUs
		}
		if req.MemoryMB != nil {
			v.MemoryMB = *req.MemoryMB
		}
		if req.DiskGB != nil {
			v.DiskGB = *req.DiskGB
		}
		if modeChanged {
			v.Mode = newMode
			v.TinyMode = newTiny
		}
		if req.PasswordlessLogin != nil {
			v.PasswordlessLogin = *req.PasswordlessLogin
		}
		if req.AutoStart != nil {
			v.AutoStart = *req.AutoStart
		}
		if req.ISO != nil {
			v.ISO = strings.TrimSpace(*req.ISO)
		}
		if req.Notes != nil {
			v.Notes = *req.Notes
		}
		if req.PortForwards != nil {
			v.PortForwards = append([]model.PortForward(nil), req.PortForwards...)
		}
		if req.Shares != nil {
			v.Shares = append([]model.ShareMount(nil), req.Shares...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if modeChanged || req.PasswordlessLogin != nil || req.Shares != nil {
		tsKey := ""
		if updated.Tailscale {
			m.tsMu.Lock()
			tsKey, _ = m.activeTailscaleAuthKeyLocked()
			m.tsMu.Unlock()
		}
		if err := m.writeSeedISO(updated, paths, "", tsKey); err != nil {
			return nil, fmt.Errorf("regenerate seed.iso: %w", err)
		}
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", updated.Name, updated)
	return updated, nil
}

// DeleteVM stops (if running) and permanently removes a VM and its files.
func (m *Manager) DeleteVM(name string) error {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return err
	}
	paths := m.vmPathsFor(vm)
	isStandby := vm.PoolStandby
	vm = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting {
		if _, err := m.stopVMLocked(name, true); err != nil {
			return fmt.Errorf("stop vm before delete: %w", err)
		}
	}

	if err := m.store.DeleteVM(name); err != nil {
		return err
	}
	_ = os.RemoveAll(paths.DataDir)
	_ = os.RemoveAll(paths.RunDir)

	if !isStandby {
		_ = m.syncSSHConfig()
		m.emit("vm.deleted", name, nil)
	}
	return nil
}

// StartVM launches the QEMU process for a stopped VM.
func (m *Manager) StartVM(name string) (*model.VM, error) {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()
	return m.startVMLocked(name)
}

func (m *Manager) startVMLocked(name string) (*model.VM, error) {
	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning {
		return vm, nil
	}
	if vm.State == model.StatePaused {
		return nil, fmt.Errorf("%w: vm %q is paused (use resume)", ErrConflict, name)
	}

	paths := m.VMPaths(name)
	if _, err := os.Stat(paths.Disk); err != nil {
		return nil, fmt.Errorf("vm disk missing (%s): %w", paths.Disk, err)
	}
	if _, err := os.Stat(paths.SeedISO); err != nil {
		tsKey := ""
		if vm.Tailscale {
			m.tsMu.Lock()
			tsKey, _ = m.activeTailscaleAuthKeyLocked()
			m.tsMu.Unlock()
		}
		_ = m.writeSeedISO(vm, paths, "", tsKey)
	}

	boot := qemu.BootOptions{
		BootSnapshot: vm.BootSnapshot,
		CacheDir:     m.cfg.CacheDir(),
	}
	if vm.ISO != "" {
		boot.ISOPath, err = m.resolveISOPath(vm.ISO)
		if err != nil {
			return nil, err
		}
	}
	if vm.Image != "" {
		if baseImg, err := m.store.GetImage(vm.Image); err == nil {
			boot.KernelPath = baseImg.KernelPath
			boot.InitrdPath = baseImg.InitrdPath
			boot.KernelArgs = baseImg.KernelArgs
		}
	}

	pid, err := m.ops.launchVM(vm, paths, boot, m.ops.detect())
	if err != nil {
		_, _ = m.store.UpdateVM(name, func(v *model.VM) error {
			v.State = model.StateError
			v.PID = 0
			v.StartedAt = nil
			v.LastError = err.Error()
			return nil
		})
		return nil, err
	}

	now := time.Now().UTC()
	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = model.StateRunning
		v.PID = pid
		v.StartedAt = &now
		v.LastError = ""
		return nil
	})
	if err != nil {
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", updated.Name, updated)
	m.fastReconcileAfterStart(updated.Name)
	return updated, nil
}

// StopVM gracefully shuts down a VM via ACPI (or immediately terminates it when force is true).
func (m *Manager) StopVM(name string, force bool) (*model.VM, error) {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()
	return m.stopVMLocked(name, force)
}

func (m *Manager) stopVMLocked(name string, force bool) (*model.VM, error) {
	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)
	if vm.State == model.StateStopped {
		return vm, nil
	}

	paths := m.vmPathsFor(vm)
	runtimeName := vm.EffectiveRuntimeName()
	if !force {
		if qmp, err := qemu.DialQMP(paths.QMPSock, 2*time.Second); err == nil {
			_ = qmp.SystemPowerdown()
			qmp.Close()
			if m.waitProcessExit(vm.PID, runtimeName, 15*time.Second) {
				return m.markStoppedLocked(name, paths)
			}
		}
	}

	if qmp, err := qemu.DialQMP(paths.QMPSock, 2*time.Second); err == nil {
		_ = qmp.Quit()
		qmp.Close()
		if m.waitProcessExit(vm.PID, runtimeName, 3*time.Second) {
			return m.markStoppedLocked(name, paths)
		}
	}

	if vm.PID > 0 && m.ops.processAlive(vm.PID, runtimeName) {
		_ = syscall.Kill(vm.PID, syscall.SIGTERM)
		if !m.waitProcessExit(vm.PID, runtimeName, 3*time.Second) && m.ops.processAlive(vm.PID, runtimeName) {
			_ = syscall.Kill(vm.PID, syscall.SIGKILL)
			_ = m.waitProcessExit(vm.PID, runtimeName, 2*time.Second)
		}
	}

	return m.markStoppedLocked(name, paths)
}

func (m *Manager) markStoppedLocked(name string, paths qemu.VMPaths) (*model.VM, error) {
	for _, s := range []string{paths.QMPSock, paths.VNCSock, paths.SerialSock, paths.QGASock, paths.PIDFile} {
		_ = os.Remove(s)
	}
	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = model.StateStopped
		v.PoolReady = false
		v.PID = 0
		v.StartedAt = nil
		v.GuestIPs = nil
		v.TailscaleIP = ""
		v.TailscaleDNS = ""
		v.LastError = ""
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !updated.PoolStandby {
		_ = m.syncSSHConfig()
		m.emit("vm.updated", updated.Name, updated)
	}
	return updated, nil
}

// RestartVM resets a running VM (or starts a stopped VM).
func (m *Manager) RestartVM(name string) (*model.VM, error) {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning || vm.State == model.StatePaused {
		if qmp, err := qemu.DialQMP(m.VMPaths(name).QMPSock, 2*time.Second); err == nil {
			defer qmp.Close()
			if vm.State == model.StatePaused {
				_ = qmp.Resume()
			}
			if err := qmp.SystemReset(); err == nil {
				now := time.Now().UTC()
				if updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
					v.State = model.StateRunning
					v.StartedAt = &now
					v.LastError = ""
					return nil
				}); err == nil {
					m.emit("vm.updated", updated.Name, updated)
					return updated, nil
				}
			}
		}
		if _, err := m.stopVMLocked(name, false); err != nil {
			return nil, err
		}
	}
	return m.startVMLocked(name)
}

// PauseVM suspends vCPU execution on a running VM via QMP.
func (m *Manager) PauseVM(name string) (*model.VM, error) { return m.setPaused(name, true) }

// ResumeVM resumes a paused VM via QMP.
func (m *Manager) ResumeVM(name string) (*model.VM, error) { return m.setPaused(name, false) }

func (m *Manager) setPaused(name string, pause bool) (*model.VM, error) {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)

	wantState, targetState := model.StatePaused, model.StateRunning
	if pause {
		wantState, targetState = model.StateRunning, model.StatePaused
	}
	if vm.State != wantState {
		return nil, fmt.Errorf("%w: vm %q is not %s (state=%s)", ErrConflict, name, wantState, vm.State)
	}

	qmp, err := qemu.DialQMP(m.VMPaths(name).QMPSock, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect qmp: %w", err)
	}
	defer qmp.Close()

	if pause {
		err = qmp.Pause()
	} else {
		err = qmp.Resume()
	}
	if err != nil {
		return nil, err
	}

	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = targetState
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.emit("vm.updated", updated.Name, updated)
	return updated, nil
}

// CloneVM duplicates a stopped VM's disk and config into a new VM with fresh SSH port and seed ISO.
// Host PortForwards are cleared on the clone to prevent host port collisions.
func (m *Manager) CloneVM(src string, req model.CloneVMRequest) (*model.VM, error) {
	cloned, err := m.cloneVMLocked(src, req)
	if err != nil {
		return nil, err
	}
	if req.StartNow {
		return m.StartVM(cloned.Name)
	}
	return cloned, nil
}

func (m *Manager) cloneVMLocked(src string, req model.CloneVMRequest) (*model.VM, error) {
	dstName := strings.TrimSpace(req.TargetName)
	if err := validateName(dstName, "target_name"); err != nil {
		return nil, err
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	srcVM, err := m.store.GetVM(src)
	if err != nil {
		return nil, err
	}
	srcVM = m.reconcileVMLocked(srcVM)
	if srcVM.State != model.StateStopped {
		return nil, fmt.Errorf("%w: stop VM %q before cloning", ErrConflict, src)
	}
	if _, err := m.store.GetVM(dstName); err == nil {
		return nil, fmt.Errorf("%w: vm %q already exists", ErrExists, dstName)
	}

	sshPort := 0
	if srcVM.NetworkMode == "" || srcVM.NetworkMode == "user" {
		p, err := m.allocateSSHPort()
		if err != nil {
			return nil, err
		}
		sshPort = p
	}

	srcPaths := m.VMPaths(src)
	dstPaths := m.VMPaths(dstName)
	cleanup, err := ensureVMDirs(dstPaths)
	if err != nil {
		return nil, err
	}

	cloned := *srcVM
	cloned.Name = dstName
	cloned.RuntimeName = ""
	cloned.PoolStandby = false
	cloned.PoolReady = false
	cloned.ClaimedFromPool = false
	cloned.SSHPort = sshPort
	cloned.PortForwards = nil // avoid host port collisions with source VM
	cloned.State = model.StateStopped
	cloned.PID = 0
	cloned.GuestIPs = nil
	cloned.TailscaleIP = ""
	cloned.TailscaleDNS = ""
	cloned.StartedAt = nil
	cloned.LastError = ""
	cloned.CreatedAt = time.Now().UTC()
	if srcVM.Shares != nil {
		cloned.Shares = append([]model.ShareMount(nil), srcVM.Shares...)
	}

	cloneTSKey := ""
	if cloned.Tailscale {
		m.tsMu.Lock()
		cloneTSKey, _ = m.activeTailscaleAuthKeyLocked()
		m.tsMu.Unlock()
	}

	// Run disk reflink copy, seed.iso build, and OVMF_VARS copy concurrently
	if err := runParallel(
		func() error {
			if err := qemu.CopyFile(srcPaths.Disk, dstPaths.Disk); err != nil {
				return fmt.Errorf("copy vm disk: %w", err)
			}
			return nil
		},
		func() error {
			if err := m.writeSeedISO(&cloned, dstPaths, "", cloneTSKey); err != nil {
				return fmt.Errorf("write cloned seed.iso: %w", err)
			}
			return nil
		},
		func() error {
			for _, pair := range [][2]string{{srcPaths.OVMFVarsQCOW2, dstPaths.OVMFVarsQCOW2}, {srcPaths.OVMFVars, dstPaths.OVMFVars}} {
				if _, err := os.Stat(pair[0]); err == nil {
					_ = qemu.CopyFile(pair[0], pair[1])
				}
			}
			return nil
		},
	); err != nil {
		cleanup()
		return nil, err
	}
	if err := m.store.CreateVM(&cloned); err != nil {
		cleanup()
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", cloned.Name, &cloned)
	return &cloned, nil
}

// SealVM flattens a stopped VM's disk into a compressed standalone base template image.
func (m *Manager) SealVM(name string, req model.SealVMRequest) (*model.Image, error) {
	imgName := strings.TrimSpace(req.ImageName)
	if err := validateName(imgName, "image_name"); err != nil {
		return nil, err
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileVMLocked(vm)
	if vm.State != model.StateStopped {
		return nil, fmt.Errorf("%w: stop VM %q before sealing it into a base image", ErrConflict, name)
	}
	if _, err := m.store.GetImage(imgName); err == nil {
		return nil, fmt.Errorf("%w: image %q already exists", ErrExists, imgName)
	}

	destPath := filepath.Join(m.cfg.ImagesDir(), imgName+".qcow2")
	if err := m.ops.convertToBase(m.VMPaths(name).Disk, destPath); err != nil {
		_ = os.Remove(destPath)
		return nil, err
	}

	var sizeBytes, virtualSize int64
	if info, err := m.ops.inspectDisk(destPath); err == nil && info != nil {
		sizeBytes = info.ActualSize
		virtualSize = info.VirtualSize
	}
	if sizeBytes == 0 {
		if st, err := os.Stat(destPath); err == nil {
			sizeBytes = st.Size()
		}
	}

	img := &model.Image{
		Name:        imgName,
		Kind:        model.ImageKindBase,
		Format:      "qcow2",
		Path:        destPath,
		SizeBytes:   sizeBytes,
		VirtualSize: virtualSize,
		Description: req.Description,
		TinyReady:   req.TinyReady,
		CreatedAt:   time.Now().UTC(),
	}
	if err := m.store.PutImage(img); err != nil {
		_ = os.Remove(destPath)
		return nil, err
	}
	m.emit("image.updated", "", img)
	m.wakePool()
	return img, nil
}

// VMLogs returns the last N lines of a VM's QEMU log file (clamped to 2000 lines).
func (m *Manager) VMLogs(name string, lines int) (string, error) {
	if _, err := m.store.GetVM(name); err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 100
	}
	return qemu.TailFile(m.VMPaths(name).LogFile, min(lines, 2000)), nil
}

// GliffInfo computes one-click Gliff and SSH connection metadata for a VM.
func (m *Manager) GliffInfo(name string) (*model.GliffInfo, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	entry, ok := m.sshEntryForVM(vm)
	if !ok {
		return nil, fmt.Errorf("%w: guest IP not yet reported by qemu-guest-agent for bridge VM %q", ErrConflict, name)
	}
	return m.buildGliffInfo(vm, entry, false), nil
}

// LaunchGliff syncs ssh_config + ~/.ssh/config Include and launches a detached
// `gliff [--headless] omamox-<name>` process inheriting the current desktop session environment.
func (m *Manager) LaunchGliff(name string, headless bool) (*model.GliffInfo, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	if vm.State != model.StateRunning {
		return nil, fmt.Errorf("%w: vm %q is not running (state=%s)", ErrConflict, name, vm.State)
	}
	entry, ok := m.sshEntryForVM(vm)
	if !ok {
		return nil, fmt.Errorf("%w: guest IP not yet reported by qemu-guest-agent for bridge VM %q", ErrConflict, name)
	}

	if err := m.syncSSHConfig(); err != nil {
		return nil, fmt.Errorf("sync ssh_config: %w", err)
	}
	m.maybeEnsureUserSSHInclude()

	gliffBin, err := m.ops.lookPathGliff()
	if err != nil {
		return m.buildGliffInfo(vm, entry, false), fmt.Errorf("gliff not found in PATH: %w", err)
	}

	args := []string{entry.Alias}
	if headless {
		args = []string{"--headless", entry.Alias}
	}
	if err := m.ops.spawnGliff(gliffBin, args); err != nil {
		return nil, fmt.Errorf("launch gliff: %w", err)
	}
	return m.buildGliffInfo(vm, entry, true), nil
}

func (m *Manager) buildGliffInfo(vm *model.VM, entry sshkeys.HostEntry, launched bool) *model.GliffInfo {
	_, err := m.ops.lookPathGliff()
	tsCmd := ""
	if vm != nil {
		target := strings.TrimSpace(vm.TailscaleDNS)
		if target == "" {
			target = strings.TrimSpace(vm.TailscaleIP)
		}
		if target != "" {
			tsCmd = fmt.Sprintf("gliff %s@%s", entry.User, target)
		}
	}
	return &model.GliffInfo{
		GliffAvailable:   err == nil,
		Launched:         launched,
		SSHAlias:         entry.Alias,
		Host:             entry.HostName,
		Port:             entry.Port,
		User:             entry.User,
		Command:          "gliff " + entry.Alias,
		HeadlessCommand:  "gliff --headless " + entry.Alias,
		TailscaleCommand: tsCmd,
		SSHCommand:       fmt.Sprintf("ssh -F %s %s", m.cfg.SSHConfigPath(), entry.Alias),
		SSHConfig:        sshkeys.RenderHostBlock(entry, m.sshKey.PrivateKeyPath),
	}
}

// ListSnapshots returns all qcow2 snapshots stored on a VM's disk, merging live
// UEFI RAM state metadata from OVMF_VARS.qcow2 when present.
func (m *Manager) ListSnapshots(name string) ([]model.Snapshot, error) {
	if _, err := m.store.GetVM(name); err != nil {
		return nil, err
	}
	snaps, err := m.listVMSnapshots(m.VMPaths(name))
	if err != nil {
		return nil, err
	}
	if snaps == nil {
		return []model.Snapshot{}, nil
	}
	return snaps, nil
}

func (m *Manager) listVMSnapshots(paths qemu.VMPaths) ([]model.Snapshot, error) {
	snaps, err := m.ops.listDiskSnapshots(paths.Disk)
	if err != nil {
		return nil, err
	}
	if len(snaps) > 0 && paths.OVMFVarsQCOW2 != "" {
		if _, statErr := os.Stat(paths.OVMFVarsQCOW2); statErr == nil {
			if varsSnaps, varsErr := m.ops.listDiskSnapshots(paths.OVMFVarsQCOW2); varsErr == nil && len(varsSnaps) > 0 {
				snaps = qemu.MergeSnapshotMetadata(snaps, varsSnaps)
			}
		}
	}
	return snaps, nil
}

func (m *Manager) runSnapshotOp(name, snapName string, liveOp func(*qemu.QMPClient) error, offlineOp func(string) error) (*model.VM, bool, error) {
	if !validSnapRe.MatchString(snapName) || strings.Contains(snapName, "..") {
		return nil, false, fmt.Errorf("%w: invalid snapshot name %q", ErrInvalid, snapName)
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, false, err
	}
	vm = m.reconcileVMLocked(vm)
	paths := m.VMPaths(name)

	live := vm.State == model.StateRunning || vm.State == model.StatePaused
	if live {
		qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
		if err != nil {
			return nil, true, fmt.Errorf("connect qmp for snapshot: %w", err)
		}
		defer qmp.Close()
		if err := liveOp(qmp); err != nil {
			return nil, true, err
		}
	} else {
		if err := offlineOp(paths.Disk); err != nil {
			return nil, false, err
		}
	}

	m.emit("vm.updated", vm.Name, vm)
	return vm, live, nil
}

// CreateSnapshot takes a live RAM+disk snapshot via QMP if the VM is running,
// or an offline disk snapshot via qemu-img if the VM is stopped.
func (m *Manager) CreateSnapshot(name, snapName string) (model.Snapshot, error) {
	snapName = strings.TrimSpace(snapName)
	if snapName == "" {
		snapName = "snap-" + time.Now().UTC().Format("20060102-150405")
	}

	_, live, err := m.runSnapshotOp(name, snapName,
		func(qmp *qemu.QMPClient) error { return qmp.SaveVM(snapName) },
		func(disk string) error { return m.ops.createOfflineSnapshot(disk, snapName) },
	)
	if err != nil {
		return model.Snapshot{}, err
	}
	if snaps, err := m.listVMSnapshots(m.VMPaths(name)); err == nil {
		for _, s := range snaps {
			if s.Name == snapName {
				return s, nil
			}
		}
	}
	return model.Snapshot{Name: snapName, HasRAM: live, CreatedAt: time.Now().UTC()}, nil
}

// RestoreSnapshot restores a snapshot via QMP (live) or qemu-img (offline).
func (m *Manager) RestoreSnapshot(name, snapName string) error {
	snapName = strings.TrimSpace(snapName)
	_, _, err := m.runSnapshotOp(name, snapName,
		func(qmp *qemu.QMPClient) error { return qmp.LoadVM(snapName) },
		func(disk string) error { return m.ops.restoreOfflineSnapshot(disk, snapName) },
	)
	return err
}

// DeleteSnapshot deletes a snapshot via QMP (live) or qemu-img (offline).
func (m *Manager) DeleteSnapshot(name, snapName string) error {
	snapName = strings.TrimSpace(snapName)
	_, _, err := m.runSnapshotOp(name, snapName,
		func(qmp *qemu.QMPClient) error { return qmp.DelVM(snapName) },
		func(disk string) error { return m.ops.deleteOfflineSnapshot(disk, snapName) },
	)
	return err
}

// ListImages returns all managed base disk templates and installer ISOs.
func (m *Manager) ListImages() []*model.Image { return m.store.ListImages() }

// ImportImage imports a local disk image (qcow2/raw) or installer ISO into Omamox.
func (m *Manager) ImportImage(req model.ImportImageRequest) (*model.Image, error) {
	name := strings.TrimSpace(req.Name)
	if err := validateName(name, "image name"); err != nil {
		return nil, err
	}
	src := strings.TrimSpace(req.SourcePath)
	if src == "" {
		return nil, fmt.Errorf("%w: source_path is required", ErrInvalid)
	}
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(absSrc)
	if err != nil {
		return nil, fmt.Errorf("source image %q: %w", absSrc, err)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%w: source_path %q is a directory", ErrInvalid, absSrc)
	}

	ext := strings.ToLower(filepath.Ext(absSrc))
	kind := req.Kind
	if kind == "" {
		if ext == ".iso" {
			kind = model.ImageKindISO
		} else {
			kind = model.ImageKindBase
		}
	}
	if kind != model.ImageKindBase && kind != model.ImageKindISO {
		return nil, fmt.Errorf("%w: image kind must be \"base\" or \"iso\"", ErrInvalid)
	}

	kernelPath, err := validateOptionalFilePath(req.KernelPath, "kernel_path")
	if err != nil {
		return nil, err
	}
	initrdPath, err := validateOptionalFilePath(req.InitrdPath, "initrd_path")
	if err != nil {
		return nil, err
	}
	if initrdPath != "" && kernelPath == "" {
		return nil, fmt.Errorf("%w: initrd_path requires kernel_path", ErrInvalid)
	}
	kernelArgs := strings.TrimSpace(req.KernelArgs)
	if strings.ContainsAny(kernelArgs, "\n\r\x00") {
		return nil, fmt.Errorf("%w: invalid kernel_args", ErrInvalid)
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	if _, err := m.store.GetImage(name); err == nil {
		return nil, fmt.Errorf("%w: image %q already exists", ErrExists, name)
	}

	format := "raw"
	sizeBytes, virtualSize := st.Size(), st.Size()
	if kind == model.ImageKindISO {
		format = "iso"
	} else if info, err := m.ops.inspectDisk(absSrc); err == nil && info != nil {
		if info.Format != "" {
			format = info.Format
		}
		if info.ActualSize > 0 {
			sizeBytes = info.ActualSize
		}
		if info.VirtualSize > 0 {
			virtualSize = info.VirtualSize
		}
	} else if ext == ".qcow2" {
		format = "qcow2"
	}

	destPath := absSrc
	if req.Copy {
		destExt := ext
		if destExt == "" {
			destExt = "." + format
		}
		destPath = filepath.Join(m.cfg.ImagesDir(), name+destExt)
		if err := qemu.CopyFile(absSrc, destPath); err != nil {
			return nil, fmt.Errorf("copy image: %w", err)
		}
	}

	img := &model.Image{
		Name:        name,
		Kind:        kind,
		Format:      format,
		Path:        destPath,
		SizeBytes:   sizeBytes,
		VirtualSize: virtualSize,
		Description: req.Description,
		TinyReady:   req.TinyReady,
		KernelPath:  kernelPath,
		InitrdPath:  initrdPath,
		KernelArgs:  kernelArgs,
		CreatedAt:   time.Now().UTC(),
	}
	if err := m.store.PutImage(img); err != nil {
		if req.Copy {
			_ = os.Remove(destPath)
		}
		return nil, err
	}
	m.emit("image.updated", "", img)
	if img.Kind == model.ImageKindBase {
		m.wakePool()
	}
	return img, nil
}

// DeleteImage removes an image from the catalog (and deletes its file if stored inside ImagesDir).
func (m *Manager) DeleteImage(name string) error {
	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	img, err := m.store.GetImage(name)
	if err != nil {
		return err
	}
	for _, vm := range m.store.ListVMs() {
		if vm.Image == name || vm.ISO == name {
			return fmt.Errorf("%w: image %q is in use by VM %q", ErrConflict, name, vm.Name)
		}
	}
	if err := m.store.DeleteImage(name); err != nil {
		return err
	}
	imagesDir := filepath.Clean(m.cfg.ImagesDir()) + string(os.PathSeparator)
	if strings.HasPrefix(filepath.Clean(img.Path), imagesDir) {
		_ = os.Remove(img.Path)
	}
	m.emit("image.deleted", "", map[string]string{"name": name})
	return nil
}

// --- Internal helpers ---

func (m *Manager) monitorLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reconcileAll()
		}
	}
}

// fastReconcileAfterStart runs a short burst of polls right after StartVM so bridge IPs
// and ssh_config update in sub-second time rather than waiting for the 3s background tick.
func (m *Manager) fastReconcileAfterStart(name string) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for _, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second} {
			timer := time.NewTimer(delay)
			select {
			case <-m.stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}

			m.vmMu.Lock()
			vm, err := m.store.GetVM(name)
			if err != nil {
				m.vmMu.Unlock()
				return
			}
			prevState := vm.State
			prevIPs := strings.Join(vm.GuestIPs, ",")
			prevTSIP := vm.TailscaleIP
			prevTSDNS := vm.TailscaleDNS
			updated := m.reconcileVMLocked(vm)
			changed := updated.State != prevState ||
				strings.Join(updated.GuestIPs, ",") != prevIPs ||
				updated.TailscaleIP != prevTSIP ||
				updated.TailscaleDNS != prevTSDNS
			done := updated.State != model.StateRunning || (len(updated.GuestIPs) > 0 && (!updated.Tailscale || updated.TailscaleIP != ""))
			m.vmMu.Unlock()

			if changed {
				_ = m.syncSSHConfig()
				m.emit("vm.updated", updated.Name, updated)
			}
			if done {
				return
			}
		}
	}()
}

func (m *Manager) reconcileAll() {
	m.vmMu.Lock()

	sshChanged := false
	poolChanged := false
	for _, vm := range m.store.ListVMs() {
		prevState := vm.State
		prevIPs := strings.Join(vm.GuestIPs, ",")
		prevTSIP := vm.TailscaleIP
		prevTSDNS := vm.TailscaleDNS
		updated := m.reconcileVMLocked(vm)
		if updated.PoolStandby {
			if updated.State != prevState {
				poolChanged = true
			}
			continue
		}
		if updated.State != prevState || strings.Join(updated.GuestIPs, ",") != prevIPs || updated.TailscaleIP != prevTSIP || updated.TailscaleDNS != prevTSDNS {
			sshChanged = true
			m.emit("vm.updated", updated.Name, updated)
		}
	}
	if sshChanged {
		_ = m.syncSSHConfig()
	}
	m.vmMu.Unlock()

	if poolChanged {
		m.wakePool()
		m.emit("pool.updated", "", m.PoolStatus())
	}
}

func (m *Manager) reconcileVMLocked(vm *model.VM) *model.VM {
	paths := m.vmPathsFor(vm)
	runtimeName := vm.EffectiveRuntimeName()
	alive := vm.PID > 0 && m.ops.processAlive(vm.PID, runtimeName)

	newState, newPID, newIPs, newStartedAt := vm.State, vm.PID, vm.GuestIPs, vm.StartedAt
	newTSIP, newTSDNS := vm.TailscaleIP, vm.TailscaleDNS
	newPoolReady := vm.PoolReady

	if qmp, err := qemu.DialQMP(paths.QMPSock, 400*time.Millisecond); err == nil {
		st, err := qmp.Status()
		qmp.Close()
		if err == nil {
			alive = true
			if newPID == 0 {
				if recovered := qemu.ReadPIDFile(paths.PIDFile); recovered > 0 && m.ops.processAlive(recovered, runtimeName) {
					newPID = recovered
				}
			}
			switch st {
			case "paused":
				newState = model.StatePaused
			case "shutdown":
				newState = model.StateStopping
			default:
				newState = model.StateRunning
			}
		}
	} else if !alive {
		if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting || vm.State == model.StateStopping {
			newState, newPID, newIPs, newStartedAt = model.StateStopped, 0, nil, nil
			newTSIP, newTSDNS = "", ""
			newPoolReady = false
		}
	}

	if newState == model.StateRunning && !vm.PoolStandby {
		if ips := m.ops.queryGuestIPs(paths.QGASock, 400*time.Millisecond); len(ips) > 0 {
			newIPs = ips
			if tsIP := qemu.FindTailscaleIP(ips); tsIP != "" {
				newTSIP = tsIP
				if hostTS := m.detectHostTailscale(); hostTS.Tailnet != "" {
					newTSDNS = strings.ToLower(vm.Name) + "." + hostTS.Tailnet
				} else {
					newTSDNS = ""
				}
			} else {
				newTSIP = ""
				newTSDNS = ""
			}
		}
	}

	if newState != vm.State || newPID != vm.PID || !slices.Equal(newIPs, vm.GuestIPs) || newTSIP != vm.TailscaleIP || newTSDNS != vm.TailscaleDNS || newPoolReady != vm.PoolReady {
		if updated, err := m.store.UpdateVM(vm.Name, func(v *model.VM) error {
			v.State = newState
			v.PID = newPID
			v.GuestIPs = newIPs
			v.TailscaleIP = newTSIP
			v.TailscaleDNS = newTSDNS
			v.StartedAt = newStartedAt
			v.PoolReady = newPoolReady
			return nil
		}); err == nil {
			return updated
		}
	}
	return vm
}

func (m *Manager) writeSeedISO(vm *model.VM, paths qemu.VMPaths, password, tsAuthKey string) error {
	return qemu.WriteSeedISO(paths.SeedISO, qemu.ProvisionOptions{
		Hostname:          vm.Name,
		Username:          vm.Username,
		Password:          password,
		SSHPublicKeys:     m.authorizedKeysForVM(vm.SSHPublicKey),
		Mode:              vm.Mode,
		TinyMode:          vm.TinyMode,
		PasswordlessLogin: vm.PasswordlessLogin,
		Shares:            vm.Shares,
		Tailscale:         vm.Tailscale,
		TailscaleAuthKey:  tsAuthKey,
		TailscaleSSH:      vm.TailscaleSSH,
		TailscaleTags:     vm.TailscaleTags,
	})
}

func ensureVMDirs(paths qemu.VMPaths) (func(), error) {
	cleanup := func() {
		_ = os.RemoveAll(paths.DataDir)
		_ = os.RemoveAll(paths.RunDir)
	}
	for _, dir := range []string{paths.DataDir, paths.RunDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			cleanup()
			return nil, err
		}
		_ = os.Chmod(dir, 0o700)
	}
	return cleanup, nil
}

func runParallel(fns ...func() error) error {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for _, fn := range fns {
		wg.Add(1)
		go func(f func() error) {
			defer wg.Done()
			if err := f(); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(fn)
	}
	wg.Wait()
	return firstErr
}

func validateOptionalFilePath(raw, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\n\r\x00") {
		return "", fmt.Errorf("%w: invalid %s", ErrInvalid, label)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %s %q not found", ErrNotFound, label, abs)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%w: %s %q is a directory", ErrInvalid, label, abs)
	}
	return abs, nil
}

// sshEntryForVM returns the SSH HostEntry for a VM and whether it has a reachable target.
// For bridge-mode VMs without a reported guest IP, it returns (_, false) so SSH/Gliff never
// silently connect to the host's own 127.0.0.1:22.
func (m *Manager) sshEntryForVM(vm *model.VM) (sshkeys.HostEntry, bool) {
	user := vm.Username
	if user == "" {
		user = config.DefaultUsername
	}
	if vm.NetworkMode == "bridge" {
		if len(vm.GuestIPs) == 0 {
			return sshkeys.HostEntry{}, false
		}
		return sshkeys.HostEntry{
			VMName:   vm.Name,
			Alias:    sshkeys.Alias(vm.Name),
			HostName: vm.GuestIPs[0],
			Port:     22,
			User:     user,
		}, true
	}
	if vm.SSHPort <= 0 {
		return sshkeys.HostEntry{}, false
	}
	return sshkeys.HostEntry{
		VMName:   vm.Name,
		Alias:    sshkeys.Alias(vm.Name),
		HostName: "127.0.0.1",
		Port:     vm.SSHPort,
		User:     user,
	}, true
}

func (m *Manager) syncSSHConfig() error {
	m.sshCfgMu.Lock()
	defer m.sshCfgMu.Unlock()

	vms := m.store.ListVMs()
	entries := make([]sshkeys.HostEntry, 0, len(vms))
	for _, vm := range vms {
		if vm.PoolStandby {
			continue
		}
		if entry, ok := m.sshEntryForVM(vm); ok {
			entries = append(entries, entry)
		}
	}
	return sshkeys.WriteSSHConfig(m.cfg.SSHConfigPath(), entries, m.sshKey.PrivateKeyPath)
}

func (m *Manager) maybeEnsureUserSSHInclude() {
	if os.Getenv("OMAMOX_NO_SSH_INCLUDE") == "1" || m.ops.ensureSSHInclude == nil {
		return
	}
	tmpDir := filepath.Clean(os.TempDir()) + string(os.PathSeparator)
	if strings.HasPrefix(filepath.Clean(m.cfg.DataDir), tmpDir) {
		return
	}
	_ = m.ops.ensureSSHInclude(m.cfg.SSHConfigPath())
}

func (m *Manager) authorizedKeysForVM(extraKey string) []string {
	saved := m.ListAuthorizedSSHKeys()
	sources := make([]string, 0, len(saved)+3)
	sources = append(sources, m.sshKey.PublicKey)
	for _, k := range saved {
		sources = append(sources, k.PublicKey)
	}
	sources = append(sources, extraKey, m.hostDefaultSSHKey())
	return sshkeys.MergeAuthorizedKeys(sources...)
}

func (m *Manager) resolveISOPath(ref string) (string, error) {
	if img, err := m.store.GetImage(ref); err == nil {
		if img.Kind != model.ImageKindISO {
			return "", fmt.Errorf("%w: image %q is %q, not an ISO", ErrInvalid, ref, img.Kind)
		}
		if _, err := os.Stat(img.Path); err != nil {
			return "", fmt.Errorf("iso file missing (%s): %w", img.Path, err)
		}
		return img.Path, nil
	}
	abs, err := filepath.Abs(ref)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: iso %q not found", ErrNotFound, ref)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%w: iso path %q is a directory", ErrInvalid, abs)
	}
	return abs, nil
}

func (m *Manager) allocateSSHPort() (int, error) {
	used := m.store.UsedSSHPorts()
	for port := config.SSHPortRangeStart; port <= config.SSHPortRangeEnd; port++ {
		if used[port] {
			continue
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			_ = ln.Close()
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free SSH ports available in range %d-%d", config.SSHPortRangeStart, config.SSHPortRangeEnd)
}

func (m *Manager) waitProcessExit(pid int, vmName string, timeout time.Duration) bool {
	if pid <= 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !m.ops.processAlive(pid, vmName) {
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return !m.ops.processAlive(pid, vmName)
}

func resolveMode(mode string, tinyMode *bool) (string, bool, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	if trimmed != "" {
		if trimmed != model.ModeTiny && trimmed != model.ModeFull {
			return "", false, fmt.Errorf("%w: mode must be %q or %q (got %q)", ErrInvalid, model.ModeTiny, model.ModeFull, mode)
		}
		return trimmed, trimmed == model.ModeTiny, nil
	}
	if tinyMode != nil {
		if *tinyMode {
			return model.ModeTiny, true, nil
		}
		return model.ModeFull, false, nil
	}
	return model.ModeTiny, true, nil
}

func validateName(name, label string) error {
	if name == "" || !validNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: invalid %s %q (use letters, digits, '-', '_', '.')", ErrInvalid, label, name)
	}
	return nil
}

func validateUsername(u string) error {
	if !validUsernameRe.MatchString(u) {
		return fmt.Errorf("%w: invalid username %q (must match ^[a-z_][a-z0-9_-]{0,31}$)", ErrInvalid, u)
	}
	return nil
}

func validateBridgeName(b string) error {
	if !validBridgeRe.MatchString(b) {
		return fmt.Errorf("%w: invalid bridge_name %q (must match ^[a-zA-Z0-9._-]{1,15}$)", ErrInvalid, b)
	}
	return nil
}

func validateShares(shares []model.ShareMount) error {
	for _, sh := range shares {
		if err := validateName(sh.Tag, "share tag"); err != nil {
			return err
		}
		if sh.HostPath == "" || !filepath.IsAbs(sh.HostPath) || strings.ContainsAny(sh.HostPath, ",\n\r\x00") {
			return fmt.Errorf("%w: invalid share host_path %q (must be an absolute path without commas or control characters)", ErrInvalid, sh.HostPath)
		}
	}
	return nil
}

func validatePortForwards(pfs []model.PortForward) error {
	for _, pf := range pfs {
		proto := strings.ToLower(strings.TrimSpace(pf.Protocol))
		if proto != "" && proto != "tcp" && proto != "udp" {
			return fmt.Errorf("%w: invalid port forward protocol %q (use tcp or udp)", ErrInvalid, pf.Protocol)
		}
		if ip := strings.TrimSpace(pf.HostIP); ip != "" && net.ParseIP(ip) == nil {
			return fmt.Errorf("%w: invalid port forward host_ip %q", ErrInvalid, pf.HostIP)
		}
		if pf.HostPort < 1 || pf.HostPort > 65535 || pf.GuestPort < 1 || pf.GuestPort > 65535 {
			return fmt.Errorf("%w: invalid port forward %d->%d (ports must be 1..65535)", ErrInvalid, pf.HostPort, pf.GuestPort)
		}
	}
	return nil
}

func spawnGliffDetached(bin string, args []string) error {
	env := os.Environ()
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		if wd := discoverWaylandDisplay(); wd != "" {
			env = append(env, "WAYLAND_DISPLAY="+wd)
		}
	}

	var stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stderr = &cappedWriter{buf: &stderr, limit: 4096}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return fmt.Errorf("gliff exited immediately (%v): %s", err, msg)
			}
			return fmt.Errorf("gliff exited immediately: %w", err)
		}
	case <-time.After(250 * time.Millisecond):
	}
	return nil
}

func discoverWaylandDisplay() string {
	xdg := os.Getenv("XDG_RUNTIME_DIR")
	if xdg == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(xdg, "wayland-*"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	for _, m := range matches {
		if strings.HasSuffix(m, ".lock") {
			continue
		}
		if st, err := os.Stat(m); err == nil && st.Mode()&os.ModeSocket != 0 {
			return filepath.Base(m)
		}
	}
	return ""
}

type cappedWriter struct {
	mu    sync.Mutex
	buf   *bytes.Buffer
	limit int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rem := w.limit - w.buf.Len(); rem > 0 {
		w.buf.Write(p[:min(len(p), rem)])
	}
	return len(p), nil
}
