package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
)

const (
	poolMaxTarget        = 5
	defaultPoolImage     = "base"
	defaultPoolMode      = model.ModeTiny
	defaultPoolPreset    = "small"
	defaultPoolWarmLimit = 90 * time.Second
	defaultPoolSyncEvery = 5 * time.Second
)

func defaultPoolConfig() model.PoolConfig {
	return model.PoolConfig{
		Target: 0,
		Image:  defaultPoolImage,
		Mode:   defaultPoolMode,
		Preset: defaultPoolPreset,
	}
}

func (m *Manager) loadPoolConfig() model.PoolConfig {
	cfg := defaultPoolConfig()
	b, err := os.ReadFile(m.cfg.PoolConfigPath())
	if err != nil {
		return cfg
	}
	var disk model.PoolConfig
	if err := json.Unmarshal(b, &disk); err != nil {
		return cfg
	}
	if disk.Target >= 0 && disk.Target <= poolMaxTarget {
		cfg.Target = disk.Target
	}
	if img := strings.TrimSpace(disk.Image); img != "" {
		cfg.Image = img
	}
	if mode := strings.ToLower(strings.TrimSpace(disk.Mode)); mode == model.ModeTiny || mode == model.ModeFull {
		cfg.Mode = mode
	}
	if p, ok := config.LookupPreset(strings.TrimSpace(disk.Preset)); ok {
		cfg.Preset = p.Name
	}
	return cfg
}

func (m *Manager) savePoolConfigLocked(cfg model.PoolConfig) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileAtomic(m.cfg.PoolConfigPath(), raw, 0o600)
}

func (m *Manager) wakePool() {
	select {
	case m.poolWakeCh <- struct{}{}:
	default:
	}
}

func (m *Manager) setPoolLastError(msg string) {
	m.poolMu.Lock()
	changed := m.poolLastErr != msg
	m.poolLastErr = msg
	m.poolMu.Unlock()
	if changed {
		m.emit("pool.updated", "", m.PoolStatus())
	}
}

func (m *Manager) cancelStandbyWarm(name string) {
	m.poolMu.Lock()
	cancel, ok := m.poolWarming[name]
	if ok {
		delete(m.poolWarming, name)
	}
	m.poolMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) cancelAllStandbyWarms() {
	m.poolMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.poolWarming))
	for k, c := range m.poolWarming {
		cancels = append(cancels, c)
		delete(m.poolWarming, k)
	}
	m.poolMu.Unlock()
	for _, c := range cancels {
		if c != nil {
			c()
		}
	}
}

// PoolStatus returns live pre-warmed standby pool configuration and standby VM status.
func (m *Manager) PoolStatus() model.PoolStatus {
	m.poolMu.Lock()
	cfg := m.poolCfg
	lastErr := m.poolLastErr
	m.poolMu.Unlock()

	allVMs := m.store.ListVMs()
	standbys := make([]model.PoolStandbyInfo, 0)
	ready, warming := 0, 0
	for _, vm := range allVMs {
		if !vm.PoolStandby {
			continue
		}
		isReady := vm.PoolReady && vm.State == model.StatePaused
		if isReady {
			ready++
		} else if vm.State == model.StateRunning || vm.State == model.StateStarting {
			warming++
		}
		standbys = append(standbys, model.PoolStandbyInfo{
			Name:      vm.Name,
			State:     vm.State,
			Ready:     isReady,
			Image:     vm.Image,
			Mode:      vm.Mode,
			Preset:    vm.Preset,
			CreatedAt: vm.CreatedAt,
		})
	}
	sort.Slice(standbys, func(i, j int) bool { return standbys[i].CreatedAt.Before(standbys[j].CreatedAt) })

	return model.PoolStatus{
		Target:    cfg.Target,
		Ready:     ready,
		Warming:   warming,
		Image:     cfg.Image,
		Mode:      cfg.Mode,
		Preset:    cfg.Preset,
		LastError: lastErr,
		Standbys:  standbys,
	}
}

// SetPoolConfig validates and persists warm standby pool configuration and triggers immediate sync.
func (m *Manager) SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error) {
	m.poolMu.Lock()
	next := m.poolCfg
	m.poolMu.Unlock()

	if next.Mode == "" {
		next.Mode = defaultPoolMode
	}
	if next.Preset == "" {
		next.Preset = defaultPoolPreset
	}
	if next.Image == "" {
		next.Image = defaultPoolImage
	}

	if req.Target != nil {
		if *req.Target < 0 || *req.Target > poolMaxTarget {
			return model.PoolStatus{}, fmt.Errorf("%w: pool target must be between 0 and %d (got %d)", ErrInvalid, poolMaxTarget, *req.Target)
		}
		next.Target = *req.Target
	}
	if req.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.Mode))
		if mode != model.ModeTiny && mode != model.ModeFull {
			return model.PoolStatus{}, fmt.Errorf("%w: pool mode must be %q or %q (got %q)", ErrInvalid, model.ModeTiny, model.ModeFull, *req.Mode)
		}
		next.Mode = mode
	}
	if req.Preset != nil {
		pName := strings.TrimSpace(*req.Preset)
		p, ok := config.LookupPreset(pName)
		if !ok {
			return model.PoolStatus{}, fmt.Errorf("%w: unknown pool preset %q (use nano, small, medium, or large)", ErrInvalid, pName)
		}
		next.Preset = p.Name
	}
	if req.Image != nil {
		imgName := strings.TrimSpace(*req.Image)
		if imgName != "" {
			img, err := m.store.GetImage(imgName)
			if err != nil {
				return model.PoolStatus{}, fmt.Errorf("%w: base image %q not found", ErrNotFound, imgName)
			}
			if img.Kind != model.ImageKindBase {
				return model.PoolStatus{}, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, imgName, img.Kind)
			}
			next.Image = img.Name
		} else {
			next.Image = ""
		}
	}

	m.poolMu.Lock()
	if err := m.savePoolConfigLocked(next); err != nil {
		m.poolMu.Unlock()
		return model.PoolStatus{}, fmt.Errorf("write pool config: %w", err)
	}
	m.poolCfg = next
	if next.Target == 0 {
		m.poolLastErr = ""
	}
	m.poolMu.Unlock()

	m.wakePool()
	status := m.PoolStatus()
	m.emit("pool.updated", "", status)
	return status, nil
}

// DrainPool stops and deletes all standby VMs, sets target to 0, and persists pool.json.
func (m *Manager) DrainPool() (model.PoolStatus, error) {
	m.poolMu.Lock()
	next := m.poolCfg
	next.Target = 0
	if err := m.savePoolConfigLocked(next); err != nil {
		m.poolMu.Unlock()
		return model.PoolStatus{}, fmt.Errorf("write pool config: %w", err)
	}
	m.poolCfg = next
	m.poolLastErr = ""
	m.poolMu.Unlock()

	m.cancelAllStandbyWarms()

	m.vmMu.Lock()
	var firstErr error
	for _, vm := range m.store.ListVMs() {
		if !vm.PoolStandby {
			continue
		}
		if err := m.deleteStandbyLocked(vm.Name); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.vmMu.Unlock()

	status := m.PoolStatus()
	m.emit("pool.updated", "", status)
	return status, firstErr
}

// StartPoolManager launches the background standby pool reconciliation loop.
// Intended to be called by the daemon on startup (not inside manager.New so tests stay fast and isolated).
func (m *Manager) StartPoolManager() {
	m.poolMu.Lock()
	if m.poolStarted {
		m.poolMu.Unlock()
		return
	}
	m.poolStarted = true
	syncInterval := m.poolSyncInterval
	if syncInterval <= 0 {
		syncInterval = defaultPoolSyncEvery
	}
	m.poolMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer m.cancelAllStandbyWarms()

		m.reconcilePool()

		ticker := time.NewTicker(syncInterval)
		defer ticker.Stop()

		for {
			select {
			case <-m.stopCh:
				return
			case <-m.poolWakeCh:
				m.reconcilePool()
			case <-ticker.C:
				m.reconcilePool()
			}
		}
	}()
}

func (m *Manager) reconcilePool() {
	select {
	case <-m.stopCh:
		return
	default:
	}

	m.poolMu.Lock()
	cfg := m.poolCfg
	m.poolMu.Unlock()

	// Collect current standbys and remove any that died or no longer match (image, mode, preset).
	m.vmMu.Lock()
	var matching []*model.VM
	changed := false
	for _, vm := range m.store.ListVMs() {
		if !vm.PoolStandby {
			continue
		}
		vm = m.reconcileVMLocked(vm)
		dead := vm.State == model.StateStopped || vm.State == model.StateError
		mismatch := vm.Image != cfg.Image || vm.Mode != cfg.Mode || vm.Preset != cfg.Preset
		if cfg.Target == 0 || dead || mismatch {
			_ = m.deleteStandbyLocked(vm.Name)
			changed = true
			continue
		}
		matching = append(matching, vm)
	}

	// Trim excess standbys (prefer removing warming standbys before ready ones).
	if len(matching) > cfg.Target {
		sort.Slice(matching, func(i, j int) bool {
			if matching[i].PoolReady != matching[j].PoolReady {
				return !matching[i].PoolReady // warming first so ready standbys are kept
			}
			return matching[i].CreatedAt.After(matching[j].CreatedAt)
		})
		excess := len(matching) - cfg.Target
		for i := 0; i < excess; i++ {
			_ = m.deleteStandbyLocked(matching[i].Name)
			changed = true
		}
		matching = matching[excess:]
	}
	m.vmMu.Unlock()

	if changed {
		m.emit("pool.updated", "", m.PoolStatus())
	}

	// Ensure any surviving warming standbys (e.g. after daemon restart) have a warm goroutine running.
	for _, vm := range matching {
		if !vm.PoolReady && (vm.State == model.StateRunning || vm.State == model.StateStarting) {
			m.ensureStandbyWarming(vm.Name)
		}
	}

	if cfg.Target <= 0 {
		m.setPoolLastError("")
		return
	}

	if len(matching) >= cfg.Target {
		m.setPoolLastError("")
		return
	}

	// Verify configured base image exists before spawning standbys.
	if cfg.Image == "" {
		m.setPoolLastError("pool base image is not configured")
		return
	}
	baseImg, err := m.store.GetImage(cfg.Image)
	if err != nil {
		m.setPoolLastError(fmt.Sprintf("base image %q not found", cfg.Image))
		return
	}
	if baseImg.Kind != model.ImageKindBase {
		m.setPoolLastError(fmt.Sprintf("image %q is %q, not a base disk template", baseImg.Name, baseImg.Kind))
		return
	}
	if _, err := os.Stat(baseImg.Path); err != nil {
		m.setPoolLastError(fmt.Sprintf("base image file missing: %s", baseImg.Path))
		return
	}

	need := cfg.Target - len(matching)
	for i := 0; i < need; i++ {
		select {
		case <-m.stopCh:
			return
		default:
		}
		standbyName, err := m.spawnStandby(cfg, baseImg)
		if err != nil {
			m.setPoolLastError(err.Error())
			return
		}
		m.setPoolLastError("")
		m.emit("pool.updated", "", m.PoolStatus())
		m.ensureStandbyWarming(standbyName)
	}
}

func randomStandbyName() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("_pool-%06x", time.Now().UnixNano()&0xffffff)
	}
	return "_pool-" + hex.EncodeToString(b[:])
}

func (m *Manager) spawnStandby(cfg model.PoolConfig, baseImg *model.Image) (string, error) {
	preset, ok := config.LookupPreset(cfg.Preset)
	if !ok {
		return "", fmt.Errorf("unknown pool preset %q", cfg.Preset)
	}
	diskGB := preset.DiskGB
	if baseImg.VirtualSize > 0 {
		minDiskGB := int((baseImg.VirtualSize + (1 << 30) - 1) / (1 << 30))
		diskGB = max(diskGB, minDiskGB)
	}

	m.vmMu.Lock()
	defer m.vmMu.Unlock()

	var name string
	for tries := 0; tries < 8; tries++ {
		cand := randomStandbyName()
		if _, err := m.store.GetVM(cand); errors.Is(err, ErrNotFound) {
			name = cand
			break
		}
	}
	if name == "" {
		return "", errors.New("could not allocate unique standby name")
	}

	sshPort, err := m.allocateSSHPort()
	if err != nil {
		return "", err
	}

	paths := qemu.ResolveVMPaths(m.cfg.VMDir(name), m.cfg.VMRunDir(name))
	cleanup, err := ensureVMDirs(paths)
	if err != nil {
		return "", err
	}

	vm := &model.VM{
		Name:              name,
		RuntimeName:       name,
		PoolStandby:       true,
		PoolReady:         false,
		Image:             baseImg.Name,
		Mode:              cfg.Mode,
		Preset:            preset.Name,
		VCPUs:             preset.VCPUs,
		MemoryMB:          preset.MemoryMB,
		DiskGB:            diskGB,
		TinyMode:          cfg.Mode == model.ModeTiny,
		UEFI:              true,
		NetworkMode:       "user",
		SSHPort:           sshPort,
		SSHPublicKey:      m.sshKey.PublicKey,
		Username:          config.DefaultUsername,
		PasswordlessLogin: true,
		Tailscale:         false,
		State:             model.StateStarting,
		CreatedAt:         time.Now().UTC(),
	}

	prepTasks := []func() error{
		func() error {
			return m.ops.createOverlayDisk(paths.Disk, baseImg.Path, baseImg.Format, diskGB)
		},
		func() error {
			return m.writeSeedISO(vm, paths, "", "")
		},
	}
	if m.ops.ensureOVMFVars != nil {
		caps := m.ops.detect()
		prepTasks = append(prepTasks, func() error {
			return m.ops.ensureOVMFVars(paths, caps, m.cfg.CacheDir())
		})
	}
	if err := runParallel(prepTasks...); err != nil {
		cleanup()
		return "", err
	}

	if info, err := m.ops.inspectDisk(paths.Disk); err == nil && info != nil {
		vm.DiskActual = info.ActualSize
		vm.DiskVirtual = info.VirtualSize
	}

	boot := qemu.BootOptions{
		CacheDir:   m.cfg.CacheDir(),
		KernelPath: baseImg.KernelPath,
		InitrdPath: baseImg.InitrdPath,
		KernelArgs: baseImg.KernelArgs,
	}
	pid, err := m.ops.launchVM(vm, paths, boot, m.ops.detect())
	if err != nil {
		cleanup()
		return "", fmt.Errorf("launch standby %s: %w", name, err)
	}

	now := time.Now().UTC()
	vm.State = model.StateRunning
	vm.PID = pid
	vm.StartedAt = &now

	if err := m.store.CreateVM(vm); err != nil {
		if qmp, qerr := qemu.DialQMP(paths.QMPSock, time.Second); qerr == nil {
			_ = qmp.Quit()
			qmp.Close()
		}
		cleanup()
		return "", err
	}
	return name, nil
}

func (m *Manager) ensureStandbyWarming(name string) {
	m.poolMu.Lock()
	if _, exists := m.poolWarming[name]; exists {
		m.poolMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.poolWarming[name] = cancel
	warmTimeout := m.poolWarmTimeout
	if warmTimeout <= 0 {
		warmTimeout = defaultPoolWarmLimit
	}
	m.poolMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.poolMu.Lock()
			delete(m.poolWarming, name)
			m.poolMu.Unlock()
			cancel()
		}()
		m.warmStandby(ctx, name, warmTimeout)
	}()
}

func (m *Manager) warmStandby(ctx context.Context, name string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	backoff := 100 * time.Millisecond

	for {
		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		default:
		}

		vm, err := m.store.GetVM(name)
		if err != nil || !vm.PoolStandby {
			return
		}
		if vm.PoolReady && vm.State == model.StatePaused {
			return
		}
		paths := m.vmPathsFor(vm)

		if err := m.guestPing(paths.QGASock, 800*time.Millisecond); err == nil {
			// QGA answered! Pause via QMP and mark PoolReady=true.
			m.vmMu.Lock()
			cur, err := m.store.GetVM(name)
			if err != nil || !cur.PoolStandby {
				m.vmMu.Unlock()
				return
			}
			curPaths := m.vmPathsFor(cur)
			qmp, qerr := qemu.DialQMP(curPaths.QMPSock, 3*time.Second)
			if qerr != nil {
				_ = m.deleteStandbyLocked(name)
				m.vmMu.Unlock()
				m.setPoolLastError(fmt.Sprintf("standby %s qmp pause dial failed: %v", name, qerr))
				m.emit("pool.updated", "", m.PoolStatus())
				return
			}
			perr := qmp.Pause()
			qmp.Close()
			if perr != nil {
				_ = m.deleteStandbyLocked(name)
				m.vmMu.Unlock()
				m.setPoolLastError(fmt.Sprintf("standby %s qmp pause failed: %v", name, perr))
				m.emit("pool.updated", "", m.PoolStatus())
				return
			}
			_, uerr := m.store.UpdateVM(name, func(v *model.VM) error {
				v.State = model.StatePaused
				v.PoolReady = true
				v.LastError = ""
				return nil
			})
			m.vmMu.Unlock()
			if uerr == nil {
				m.setPoolLastError("")
				m.emit("pool.updated", "", m.PoolStatus())
			}
			return
		}

		// Verify the standby QEMU process is still alive so we fail fast if it crashed.
		if vm.PID > 0 && !m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName()) {
			m.vmMu.Lock()
			_ = m.deleteStandbyLocked(name)
			m.vmMu.Unlock()
			m.setPoolLastError(fmt.Sprintf("standby %s exited before guest agent became ready", name))
			m.emit("pool.updated", "", m.PoolStatus())
			return
		}

		if time.Now().After(deadline) {
			m.vmMu.Lock()
			_ = m.deleteStandbyLocked(name)
			m.vmMu.Unlock()
			m.setPoolLastError(fmt.Sprintf("standby %s timed out waiting for qemu-guest-agent", name))
			m.emit("pool.updated", "", m.PoolStatus())
			return
		}

		timer := time.NewTimer(backoff)
		select {
		case <-m.stopCh:
			timer.Stop()
			return
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		switch {
		case backoff < 250*time.Millisecond:
			backoff = 250 * time.Millisecond
		case backoff < 500*time.Millisecond:
			backoff = 500 * time.Millisecond
		}
	}
}

func (m *Manager) deleteStandbyLocked(name string) error {
	m.cancelStandbyWarm(name)

	vm, err := m.store.GetVM(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	paths := m.vmPathsFor(vm)
	vm = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting {
		_, _ = m.stopVMLocked(name, true)
	}
	if err := m.store.DeleteVM(name); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_ = os.RemoveAll(paths.DataDir)
	_ = os.RemoveAll(paths.RunDir)
	return nil
}

func (m *Manager) guestPing(sockPath string, timeout time.Duration) error {
	if m.ops.guestPing != nil {
		return m.ops.guestPing(sockPath, timeout)
	}
	return qemu.GuestPing(sockPath, timeout)
}

func (m *Manager) guestExec(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (int, string, string, error) {
	if m.ops.guestExec != nil {
		return m.ops.guestExec(sockPath, path, args, stdin, timeout)
	}
	return qemu.GuestExec(sockPath, path, args, stdin, timeout)
}

type validatedCreateSpec struct {
	name         string
	image        string
	iso          string
	mode         string
	tinyMode     bool
	preset       string
	vcpus        int
	memMB        int
	diskGB       int
	uefi         bool
	netMode      string
	bridgeName   string
	username     string
	password     string
	passwordless bool
	tsEnabled    bool
	tsSSH        bool
	tsTags       string
	tsAuthKey    string
	bootSnap     string
	storedPubKey string
	portForwards []model.PortForward
	shares       []model.ShareMount
	autoStart    bool
	startNow     bool
	notes        string
	explicitDisk int
}

func (m *Manager) validateCreateRequest(req model.CreateVMRequest) (validatedCreateSpec, error) {
	name := strings.TrimSpace(req.Name)
	if err := validateName(name, "vm name"); err != nil {
		return validatedCreateSpec{}, err
	}
	mode, tinyMode, err := resolveMode(req.Mode, req.TinyMode)
	if err != nil {
		return validatedCreateSpec{}, err
	}

	presetName := strings.TrimSpace(req.Preset)
	var vcpus, memMB, diskGB int
	if presetName == "custom" {
		def, _ := config.LookupPreset("small")
		vcpus, memMB, diskGB = def.VCPUs, def.MemoryMB, def.DiskGB
	} else {
		p, ok := config.LookupPreset(presetName)
		if !ok {
			return validatedCreateSpec{}, fmt.Errorf("%w: unknown preset %q (use nano, small, medium, large, or custom)", ErrInvalid, presetName)
		}
		presetName = p.Name
		vcpus, memMB, diskGB = p.VCPUs, p.MemoryMB, p.DiskGB
	}
	if req.VCPUs > 0 {
		vcpus = req.VCPUs
	}
	if req.MemoryMB > 0 {
		memMB = req.MemoryMB
	}
	if req.DiskGB > 0 {
		diskGB = req.DiskGB
	}
	if vcpus < 1 || memMB < 256 || diskGB < 4 {
		return validatedCreateSpec{}, fmt.Errorf("%w: invalid resources (vcpus>=1, memory_mb>=256, disk_gb>=4)", ErrInvalid)
	}

	uefi := req.UEFI == nil || *req.UEFI
	netMode := strings.TrimSpace(req.NetworkMode)
	if netMode == "" {
		netMode = "user"
	}
	if netMode != "user" && netMode != "bridge" {
		return validatedCreateSpec{}, fmt.Errorf("%w: network_mode must be \"user\" or \"bridge\"", ErrInvalid)
	}
	bridgeName := strings.TrimSpace(req.BridgeName)
	if netMode == "bridge" {
		if err := validateBridgeName(bridgeName); err != nil {
			return validatedCreateSpec{}, err
		}
	}

	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = config.DefaultUsername
	}
	if err := validateUsername(username); err != nil {
		return validatedCreateSpec{}, err
	}
	if err := validateShares(req.Shares); err != nil {
		return validatedCreateSpec{}, err
	}
	if err := validatePortForwards(req.PortForwards); err != nil {
		return validatedCreateSpec{}, err
	}
	bootSnap := strings.TrimSpace(req.BootSnapshot)
	if bootSnap != "" && (!validSnapRe.MatchString(bootSnap) || strings.Contains(bootSnap, "..")) {
		return validatedCreateSpec{}, fmt.Errorf("%w: invalid boot_snapshot %q", ErrInvalid, bootSnap)
	}

	passwordless := req.PasswordlessLogin == nil || *req.PasswordlessLogin

	tsEnabled, tsSSH, tsTags, tsAuthKey, err := m.resolveTailscaleForCreate(req)
	if err != nil {
		return validatedCreateSpec{}, err
	}

	storedPubKey := strings.TrimSpace(req.SSHPublicKey)
	if storedPubKey == "" {
		storedPubKey = m.sshKey.PublicKey
	}

	return validatedCreateSpec{
		name:         name,
		image:        strings.TrimSpace(req.Image),
		iso:          strings.TrimSpace(req.ISO),
		mode:         mode,
		tinyMode:     tinyMode,
		preset:       presetName,
		vcpus:        vcpus,
		memMB:        memMB,
		diskGB:       diskGB,
		uefi:         uefi,
		netMode:      netMode,
		bridgeName:   bridgeName,
		username:     username,
		password:     req.Password,
		passwordless: passwordless,
		tsEnabled:    tsEnabled,
		tsSSH:        tsSSH,
		tsTags:       tsTags,
		tsAuthKey:    tsAuthKey,
		bootSnap:     bootSnap,
		storedPubKey: storedPubKey,
		portForwards: append([]model.PortForward(nil), req.PortForwards...),
		shares:       append([]model.ShareMount(nil), req.Shares...),
		autoStart:    req.AutoStart,
		startNow:     req.StartNow,
		notes:        req.Notes,
		explicitDisk: req.DiskGB,
	}, nil
}

func (s validatedCreateSpec) canClaimFromPool() bool {
	return s.startNow &&
		s.image != "" &&
		s.iso == "" &&
		len(s.shares) == 0 &&
		len(s.portForwards) == 0 &&
		s.bootSnap == ""
}

func (m *Manager) tryClaimStandby(spec validatedCreateSpec) (*model.VM, bool, error) {
	if !spec.canClaimFromPool() {
		return nil, false, nil
	}

	m.vmMu.Lock()
	if _, err := m.store.GetVM(spec.name); err == nil {
		m.vmMu.Unlock()
		return nil, false, fmt.Errorf("%w: vm %q already exists", ErrExists, spec.name)
	}

	baseImg, err := m.store.GetImage(spec.image)
	if err != nil {
		m.vmMu.Unlock()
		return nil, false, fmt.Errorf("%w: base image %q not found", ErrNotFound, spec.image)
	}
	if baseImg.Kind != model.ImageKindBase {
		m.vmMu.Unlock()
		return nil, false, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, spec.image, baseImg.Kind)
	}
	wantDiskGB := spec.diskGB
	if baseImg.VirtualSize > 0 {
		minDiskGB := int((baseImg.VirtualSize + (1 << 30) - 1) / (1 << 30))
		if spec.explicitDisk > 0 && spec.explicitDisk < minDiskGB {
			m.vmMu.Unlock()
			return nil, false, fmt.Errorf("%w: disk_gb (%dG) is smaller than base image %q virtual size (%dG)", ErrInvalid, spec.explicitDisk, baseImg.Name, minDiskGB)
		}
		wantDiskGB = max(wantDiskGB, minDiskGB)
	}

	// Find a matching, live, paused PoolReady standby.
	var (
		candidate *model.VM
		candPaths qemu.VMPaths
		qmp       *qemu.QMPClient
	)
	for _, vm := range m.store.ListVMs() {
		if !vm.PoolStandby || !vm.PoolReady || vm.State != model.StatePaused {
			continue
		}
		if vm.Image != baseImg.Name ||
			vm.Mode != spec.mode ||
			vm.Preset != spec.preset ||
			vm.VCPUs != spec.vcpus ||
			vm.MemoryMB != spec.memMB ||
			vm.DiskGB != wantDiskGB ||
			vm.NetworkMode != spec.netMode ||
			vm.UEFI != spec.uefi {
			continue
		}
		liveVM := m.reconcileVMLocked(vm)
		if liveVM.State != model.StatePaused {
			continue
		}
		paths := m.vmPathsFor(liveVM)
		client, derr := qemu.DialQMP(paths.QMPSock, 2*time.Second)
		if derr != nil {
			continue
		}
		candidate = liveVM
		candPaths = paths
		qmp = client
		break
	}

	if candidate == nil {
		m.vmMu.Unlock()
		return nil, false, nil
	}

	oldName := candidate.Name
	runtimeName := candidate.EffectiveRuntimeName()
	now := time.Now().UTC()

	claimed, err := m.store.RenameVM(oldName, spec.name, func(v *model.VM) error {
		v.RuntimeName = runtimeName
		v.PoolStandby = false
		v.PoolReady = false
		v.ClaimedFromPool = true
		v.Username = spec.username
		v.PasswordSet = spec.password != ""
		v.PasswordlessLogin = spec.passwordless
		v.SSHPublicKey = spec.storedPubKey
		v.Tailscale = spec.tsEnabled
		v.TailscaleSSH = spec.tsSSH
		v.TailscaleTags = spec.tsTags
		v.AutoStart = spec.autoStart
		v.Notes = spec.notes
		v.State = model.StateRunning
		v.StartedAt = &now
		v.CreatedAt = now
		v.LastError = ""
		return nil
	})
	if err != nil {
		qmp.Close()
		m.vmMu.Unlock()
		return nil, false, err
	}

	resumeErr := qmp.Resume()
	qmp.Close()
	if resumeErr != nil {
		_, _ = m.store.UpdateVM(claimed.Name, func(v *model.VM) error {
			v.State = model.StatePaused
			v.LastError = fmt.Sprintf("resume claimed standby: %v", resumeErr)
			return nil
		})
		m.vmMu.Unlock()
		return nil, true, fmt.Errorf("resume claimed standby %s: %w", claimed.Name, resumeErr)
	}

	// Regenerate 0600 seed.iso for future reboots and sync ssh_config before releasing vmMu.
	if err := m.writeSeedISO(claimed, candPaths, spec.password, spec.tsAuthKey); err != nil {
		_, _ = m.store.UpdateVM(claimed.Name, func(v *model.VM) error {
			v.LastError = fmt.Sprintf("regenerate seed.iso: %v", err)
			return nil
		})
	}
	_ = m.syncSSHConfig()
	m.vmMu.Unlock()

	// Run forced guest-exec provisioning live inside the resumed warm VM (outside vmMu).
	script := qemu.BuildProvisionScript(qemu.ProvisionOptions{
		Hostname:          claimed.Name,
		Username:          claimed.Username,
		Password:          spec.password,
		SSHPublicKeys:     m.authorizedKeysForVM(claimed.SSHPublicKey),
		Mode:              claimed.Mode,
		TinyMode:          claimed.TinyMode,
		PasswordlessLogin: claimed.PasswordlessLogin,
		Shares:            claimed.Shares,
		Tailscale:         claimed.Tailscale,
		TailscaleAuthKey:  spec.tsAuthKey,
		TailscaleSSH:      claimed.TailscaleSSH,
		TailscaleTags:     claimed.TailscaleTags,
	})
	exitCode, _, stderr, execErr := m.guestExec(
		candPaths.QGASock,
		"/bin/bash",
		[]string{"-c", "OMAMOX_FORCE_PROVISION=1 bash -s"},
		[]byte(script),
		15*time.Second,
	)
	if execErr != nil || exitCode != 0 {
		msg := ""
		if execErr != nil {
			msg = fmt.Sprintf("warm claim provision failed: %v", execErr)
		} else {
			msg = fmt.Sprintf("warm claim provision exited with code %d: %s", exitCode, strings.TrimSpace(stderr))
		}
		if updated, uerr := m.store.UpdateVM(claimed.Name, func(v *model.VM) error {
			v.LastError = msg
			return nil
		}); uerr == nil {
			claimed = updated
		}
	}

	m.wakePool()
	m.emit("vm.updated", claimed.Name, claimed)
	m.emit("pool.updated", "", m.PoolStatus())
	m.fastReconcileAfterStart(claimed.Name)
	return claimed, true, nil
}
