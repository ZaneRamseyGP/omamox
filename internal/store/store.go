package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"omamox/internal/config"
	"omamox/internal/model"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
)

type stateFile struct {
	Version int                    `json:"version"`
	VMs     map[string]*model.VM   `json:"vms"`
	Images  map[string]*model.Image `json:"images"`
}

// Store persists VM and Image metadata atomically in a JSON file.
type Store struct {
	mu    sync.RWMutex
	path  string
	state stateFile
}

// Open loads or initializes the state file at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		path: path,
		state: stateFile{
			Version: 1,
			VMs:     make(map[string]*model.VM),
			Images:  make(map[string]*model.Image),
		},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, s.saveLocked()
		}
		return nil, fmt.Errorf("read state: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &s.state); err != nil {
			return nil, fmt.Errorf("parse state: %w", err)
		}
	}
	if s.state.VMs == nil {
		s.state.VMs = make(map[string]*model.VM)
	}
	if s.state.Images == nil {
		s.state.Images = make(map[string]*model.Image)
	}
	for _, vm := range s.state.VMs {
		normalizeVMMode(vm)
	}
	return s, nil
}

func normalizeVMMode(vm *model.VM) {
	if vm == nil {
		return
	}
	if vm.Mode == "" {
		if vm.TinyMode {
			vm.Mode = model.ModeTiny
		} else {
			vm.Mode = model.ModeFull
		}
	}
	vm.TinyMode = vm.Mode == model.ModeTiny
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(s.path, data, 0o600)
}

func cloneVM(v *model.VM) *model.VM {
	if v == nil {
		return nil
	}
	cp := *v
	if v.PortForwards != nil {
		cp.PortForwards = append([]model.PortForward(nil), v.PortForwards...)
	}
	if v.Shares != nil {
		cp.Shares = append([]model.ShareMount(nil), v.Shares...)
	}
	if v.GuestIPs != nil {
		cp.GuestIPs = append([]string(nil), v.GuestIPs...)
	}
	if v.StartedAt != nil {
		t := *v.StartedAt
		cp.StartedAt = &t
	}
	return &cp
}

func cloneImage(img *model.Image) *model.Image {
	if img == nil {
		return nil
	}
	cp := *img
	return &cp
}

func (s *Store) ListVMs() []*model.VM {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.VM, 0, len(s.state.VMs))
	for _, v := range s.state.VMs {
		out = append(out, cloneVM(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Store) GetVM(name string) (*model.VM, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.state.VMs[name]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneVM(v), nil
}

func (s *Store) CreateVM(vm *model.VM) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.VMs[vm.Name]; exists {
		return ErrExists
	}
	cp := cloneVM(vm)
	normalizeVMMode(cp)
	s.state.VMs[vm.Name] = cp
	if err := s.saveLocked(); err != nil {
		delete(s.state.VMs, vm.Name)
		return err
	}
	return nil
}

func (s *Store) UpdateVM(name string, fn func(*model.VM) error) (*model.VM, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.state.VMs[name]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneVM(v)
	if err := fn(cp); err != nil {
		return nil, err
	}
	normalizeVMMode(cp)
	s.state.VMs[name] = cp
	if err := s.saveLocked(); err != nil {
		s.state.VMs[name] = v
		return nil, err
	}
	return cloneVM(cp), nil
}

// RenameVM atomically renames oldName to newName in the store, applying update before persisting.
func (s *Store) RenameVM(oldName, newName string, update func(*model.VM) error) (*model.VM, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.state.VMs[oldName]
	if !ok {
		return nil, ErrNotFound
	}
	if oldName != newName {
		if _, exists := s.state.VMs[newName]; exists {
			return nil, ErrExists
		}
	}
	cp := cloneVM(v)
	cp.Name = newName
	if update != nil {
		if err := update(cp); err != nil {
			return nil, err
		}
	}
	cp.Name = newName
	normalizeVMMode(cp)
	delete(s.state.VMs, oldName)
	s.state.VMs[newName] = cp
	if err := s.saveLocked(); err != nil {
		delete(s.state.VMs, newName)
		s.state.VMs[oldName] = v
		return nil, err
	}
	return cloneVM(cp), nil
}

func (s *Store) DeleteVM(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.state.VMs[name]
	if !ok {
		return ErrNotFound
	}
	delete(s.state.VMs, name)
	if err := s.saveLocked(); err != nil {
		s.state.VMs[name] = prev
		return err
	}
	return nil
}

func (s *Store) UsedSSHPorts() map[int]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	used := make(map[int]bool, len(s.state.VMs))
	for _, v := range s.state.VMs {
		if v.SSHPort > 0 {
			used[v.SSHPort] = true
		}
		for _, pf := range v.PortForwards {
			if pf.HostPort > 0 {
				used[pf.HostPort] = true
			}
		}
	}
	return used
}

func (s *Store) ListImages() []*model.Image {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.Image, 0, len(s.state.Images))
	for _, img := range s.state.Images {
		out = append(out, cloneImage(img))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Store) GetImage(name string) (*model.Image, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	img, ok := s.state.Images[name]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneImage(img), nil
}

func (s *Store) PutImage(img *model.Image) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, hadPrev := s.state.Images[img.Name]
	s.state.Images[img.Name] = cloneImage(img)
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.state.Images[img.Name] = prev
		} else {
			delete(s.state.Images, img.Name)
		}
		return err
	}
	return nil
}

func (s *Store) DeleteImage(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.state.Images[name]
	if !ok {
		return ErrNotFound
	}
	delete(s.state.Images, name)
	if err := s.saveLocked(); err != nil {
		s.state.Images[name] = prev
		return err
	}
	return nil
}
