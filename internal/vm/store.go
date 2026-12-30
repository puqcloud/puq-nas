// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	vmRegistryVaultFile   = "vm-registry.json"
	vmSecretsVaultFile    = "vm-secrets.json"
	vmDatastoresVaultFile = "vm-datastores.json"
	vmNetworksVaultFile   = "vm-networks.json"
	vmSettingsVaultFile   = "vm-settings.json"
	vmLogsVaultFile       = "vm-logs.json"
	vmPBSVaultFile        = "vm-pbs.json"
	vmBackupJobsVaultFile = "vm-backup-jobs.json"
	vmOperationsVaultFile = "vm-operations.json"
	vmPoolsVaultFile      = "vm-pools.json"
	vmSnippetsVaultFile   = "vm-cloudinit-snippets.json"
	maxVMLogEntries       = 500
	defaultVMLogDir       = "/var/log/puqnas/vms"
)

var (
	validVMNameRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._ -]{0,62}$`)
	trailingNumSufRe = regexp.MustCompile(`^(.*)-(\d+)$`)
)

// DeduplicateVMName returns desired if unused (case-insensitive) among existing VMs (excluding excludeUUID),
// otherwise appends -1, -2, ... to the base stem while staying within 63 characters.
func DeduplicateVMName(desired string, existing map[string]*VMConfig, excludeUUID string) string {
	base := strings.TrimSpace(desired)
	if base == "" {
		base = "puq-vm"
	}
	if len(base) > 63 {
		base = strings.TrimSpace(base[:63])
	}
	used := make(map[string]bool, len(existing))
	for uuid, v := range existing {
		if v == nil || strings.EqualFold(uuid, excludeUUID) {
			continue
		}
		n := strings.ToLower(strings.TrimSpace(v.Name))
		if n != "" {
			used[n] = true
		}
	}
	if !used[strings.ToLower(base)] {
		return base
	}
	stem := base
	if m := trailingNumSufRe.FindStringSubmatch(base); len(m) == 3 && strings.TrimSpace(m[1]) != "" {
		stem = m[1]
	}
	for i := 1; ; i++ {
		suf := fmt.Sprintf("-%d", i)
		maxStem := 63 - len(suf)
		s := stem
		if len(s) > maxStem {
			s = strings.TrimRight(s[:maxStem], "-_ ")
		}
		if s == "" {
			s = "vm"
		}
		cand := s + suf
		if !used[strings.ToLower(cand)] {
			return cand
		}
	}
}

func sanitizeVMNameSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' {
			b.WriteRune('-')
		}
	}
	res := strings.Trim(b.String(), "-_")
	if res == "" {
		return "vm"
	}
	if len(res) > 40 {
		res = res[:40]
	}
	return res
}

func generateUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// GenerateMAC returns a clean locally-administered unicast MAC address (02:50:51:xx:xx:xx).
func GenerateMAC() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("02:50:51:%02x:%02x:%02x", b[0], b[1], b[2])
}

func newShortID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

var uuidLikeRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUIDLike(s string) bool {
	return uuidLikeRe.MatchString(strings.TrimSpace(s))
}

func shortVMUUID(uuid string) string {
	clean := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(uuid), "-", ""))
	if len(clean) >= 8 {
		return clean[:8]
	}
	if clean != "" {
		return clean
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newUniqueDiskFileName(format string) (string, string) {
	u := generateUUIDv4()
	f := strings.ToLower(strings.TrimSpace(format))
	if f != "raw" {
		f = "qcow2"
	}
	return u, fmt.Sprintf("disk-%s.%s", u, f)
}

func defaultVMSettings() VMSettings {
	return VMSettings{
		ReservedHostMemoryMB:       1024,
		DefaultBootSplash:          "puq-lockup",
		DefaultBootSplashTimeoutMs: 3000,
		CPUAlertPercent:            90,
		MemAlertPercent:            90,
		MaxConcurrentMigrations:    2,
		MaxConcurrentBackups:       2,
		NextVMID:                   100,
	}
}

// MetadataStore abstracts VM metadata persistence so vault.luks can be swapped for central sync in TASK-085.
type MetadataStore interface {
	LoadAll() (*vmPersistedState, error)
	SaveVMs(vms map[string]*VMConfig) error
	SaveSecrets(sec VMSecrets) error
	SaveDatastores(ds map[string]*VMDatastore) error
	SaveBridges(br map[string]*VMBridge) error
	SaveSettings(st VMSettings) error
	SaveLogs(logs []VMLogEntry) error
	SavePBS(repos map[string]*PBSRepository) error
	SaveBackupJobs(jobs map[string]*VMBackupScheduleJob) error
	SaveOperations(ops map[string]*VMOperation) error
	SavePools(pools map[string]*VMPool) error
	SaveSnippets(snippets map[string]*VMCloudInitSnippet) error
	WriteFolderVMConfig(vmDir string, cfg *VMConfig) error
}

type vmPersistedState struct {
	VMs        map[string]*VMConfig
	Secrets    VMSecrets
	Datastores map[string]*VMDatastore
	Bridges    map[string]*VMBridge
	Settings   VMSettings
	Logs       []VMLogEntry
	PBSRepos   map[string]*PBSRepository
	BackupJobs map[string]*VMBackupScheduleJob
	Operations map[string]*VMOperation
	Pools      map[string]*VMPool
	Snippets   map[string]*VMCloudInitSnippet
}

type vaultClient interface {
	ReadVaultFile(name string) ([]byte, error)
	WriteVaultFile(name string, data []byte) error
}

type batchVaultClient interface {
	WriteVaultFiles(files map[string][]byte) error
}

// VaultMetadataStore stores authoritative VM indexes and secrets in vault.luks and mirrors sanitized vm.json in each VM folder.
type VaultMetadataStore struct {
	client     vaultClient
	mu         sync.Mutex
	pending    map[string][]byte
	flushTimer *time.Timer
}

// NewVaultMetadataStore creates a VaultMetadataStore backed by rt.SystemClient (or mock in tests).
func NewVaultMetadataStore(client vaultClient) *VaultMetadataStore {
	return &VaultMetadataStore{
		client:  client,
		pending: make(map[string][]byte),
	}
}

func (s *VaultMetadataStore) LoadAll() (*vmPersistedState, error) {
	st := &vmPersistedState{
		VMs:        make(map[string]*VMConfig),
		Secrets:    VMSecrets{CloudInitPasswords: map[string]string{}, PBSSecrets: map[string]string{}, PBSEncryptKeys: map[string]string{}},
		Datastores: make(map[string]*VMDatastore),
		Bridges:    make(map[string]*VMBridge),
		Settings:   defaultVMSettings(),
		Logs:       []VMLogEntry{},
		PBSRepos:   make(map[string]*PBSRepository),
		BackupJobs: make(map[string]*VMBackupScheduleJob),
		Operations: make(map[string]*VMOperation),
		Pools:      make(map[string]*VMPool),
		Snippets:   make(map[string]*VMCloudInitSnippet),
	}
	if s.client == nil {
		return st, nil
	}

	legacyIDToUUID := make(map[int]string)
	if raw, err := s.client.ReadVaultFile(vmRegistryVaultFile); err == nil && len(raw) > 0 {
		var list []*VMConfig
		if json.Unmarshal(raw, &list) == nil {
			for _, vm := range list {
				if vm == nil {
					continue
				}
				if strings.TrimSpace(vm.UUID) == "" {
					vm.UUID = generateUUIDv4()
				}
				st.VMs[vm.UUID] = vm
				if vm.VMID > 0 {
					legacyIDToUUID[vm.VMID] = vm.UUID
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmSecretsVaultFile); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st.Secrets)
		if st.Secrets.CloudInitPasswords == nil {
			st.Secrets.CloudInitPasswords = map[string]string{}
		} else {
			for k, v := range st.Secrets.CloudInitPasswords {
				if id, aerr := strconv.Atoi(k); aerr == nil && id > 0 {
					if u, ok := legacyIDToUUID[id]; ok {
						if _, exists := st.Secrets.CloudInitPasswords[u]; !exists {
							st.Secrets.CloudInitPasswords[u] = v
						}
						delete(st.Secrets.CloudInitPasswords, k)
					}
				}
			}
		}
		if st.Secrets.PBSSecrets == nil {
			st.Secrets.PBSSecrets = map[string]string{}
		}
		if st.Secrets.PBSEncryptKeys == nil {
			st.Secrets.PBSEncryptKeys = map[string]string{}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmDatastoresVaultFile); err == nil && len(raw) > 0 {
		var list []*VMDatastore
		if json.Unmarshal(raw, &list) == nil {
			for _, ds := range list {
				if ds != nil && ds.ID != "" {
					st.Datastores[ds.ID] = ds
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmNetworksVaultFile); err == nil && len(raw) > 0 {
		var list []*VMBridge
		if json.Unmarshal(raw, &list) == nil {
			for _, br := range list {
				if br != nil && br.Name != "" {
					st.Bridges[br.Name] = br
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmSettingsVaultFile); err == nil && len(raw) > 0 {
		var cfg VMSettings
		if json.Unmarshal(raw, &cfg) == nil {
			if cfg.ReservedHostMemoryMB <= 0 {
				cfg.ReservedHostMemoryMB = 1024
			}
			if cfg.DefaultBootSplash == "" {
				cfg.DefaultBootSplash = "puq-lockup"
				if cfg.DefaultBootSplashTimeoutMs <= 0 {
					cfg.DefaultBootSplashTimeoutMs = 3000
				}
			}
			if cfg.DefaultBootSplashTimeoutMs < 0 {
				cfg.DefaultBootSplashTimeoutMs = 3000
			}
			if cfg.CPUAlertPercent < 50 || cfg.CPUAlertPercent > 100 {
				cfg.CPUAlertPercent = 90
			}
			if cfg.MemAlertPercent < 50 || cfg.MemAlertPercent > 100 {
				cfg.MemAlertPercent = 90
			}
			if cfg.NextVMID < 100 {
				cfg.NextVMID = 100
			}
			st.Settings = cfg
		}
	}
	if raw, err := s.client.ReadVaultFile(vmLogsVaultFile); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st.Logs)
		for i := range st.Logs {
			if st.Logs[i].VMUUID == "" && st.Logs[i].VMID > 0 {
				st.Logs[i].VMUUID = legacyIDToUUID[st.Logs[i].VMID]
			}
			if st.Logs[i].VMName == "" && st.Logs[i].VMUUID != "" {
				if vm := st.VMs[st.Logs[i].VMUUID]; vm != nil {
					st.Logs[i].VMName = vm.Name
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmPBSVaultFile); err == nil && len(raw) > 0 {
		var list []*PBSRepository
		if json.Unmarshal(raw, &list) == nil {
			for _, repo := range list {
				if repo != nil && repo.ID != "" {
					st.PBSRepos[repo.ID] = repo
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmPoolsVaultFile); err == nil && len(raw) > 0 {
		var list []*VMPool
		if json.Unmarshal(raw, &list) == nil {
			for _, pool := range list {
				if pool != nil && pool.ID != "" {
					st.Pools[pool.ID] = pool
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmSnippetsVaultFile); err == nil && len(raw) > 0 {
		var list []*VMCloudInitSnippet
		if json.Unmarshal(raw, &list) == nil {
			for _, sn := range list {
				if sn != nil && sn.ID != "" {
					st.Snippets[sn.ID] = sn
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmBackupJobsVaultFile); err == nil && len(raw) > 0 {
		var list []*VMBackupScheduleJob
		if json.Unmarshal(raw, &list) == nil {
			for _, job := range list {
				if job != nil && job.ID != "" {
					if len(job.VMUUIDs) == 0 && len(job.VMIDs) > 0 {
						for _, id := range job.VMIDs {
							if u := legacyIDToUUID[id]; u != "" {
								job.VMUUIDs = append(job.VMUUIDs, u)
							}
						}
					}
					st.BackupJobs[job.ID] = job
				}
			}
		}
	}
	if raw, err := s.client.ReadVaultFile(vmOperationsVaultFile); err == nil && len(raw) > 0 {
		var list []*VMOperation
		if json.Unmarshal(raw, &list) == nil {
			for _, op := range list {
				if op != nil && op.ID != "" {
					if op.VMUUID == "" && op.VMID > 0 {
						op.VMUUID = legacyIDToUUID[op.VMID]
					}
					if op.VMName == "" && op.VMUUID != "" {
						if vm := st.VMs[op.VMUUID]; vm != nil {
							op.VMName = vm.Name
						}
					}
					if op.Status == "running" || op.Status == "queued" {
						op.Status = "failed"
						op.CanCancel = false
						op.Error = "interrupted by service restart"
						op.FinishedAt = time.Now().UTC().Format(time.RFC3339)
					}
					st.Operations[op.ID] = op
				}
			}
		}
	}
	return st, nil
}

func (s *VaultMetadataStore) writeJSON(name string, v any) error {
	if s.client == nil {
		return nil
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	payload := append(raw, '\n')

	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string][]byte)
	}
	s.pending[name] = payload
	batch := make(map[string][]byte, len(s.pending))
	for k, val := range s.pending {
		batch[k] = val
	}
	s.pending = make(map[string][]byte)
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	s.mu.Unlock()

	return s.flushBatch(batch)
}

func (s *VaultMetadataStore) queueDebouncedJSON(name string, v any) error {
	if s.client == nil {
		return nil
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	payload := append(raw, '\n')

	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string][]byte)
	}
	s.pending[name] = payload
	if s.flushTimer == nil {
		s.flushTimer = time.AfterFunc(1200*time.Millisecond, func() {
			_ = s.Flush()
		})
	}
	s.mu.Unlock()
	return nil
}

// Flush immediately persists any debounced logs/operations batches to vault.luks.
func (s *VaultMetadataStore) Flush() error {
	if s.client == nil {
		return nil
	}
	s.mu.Lock()
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	if len(s.pending) == 0 {
		s.mu.Unlock()
		return nil
	}
	batch := make(map[string][]byte, len(s.pending))
	for k, val := range s.pending {
		batch[k] = val
	}
	s.pending = make(map[string][]byte)
	s.mu.Unlock()

	return s.flushBatch(batch)
}

func (s *VaultMetadataStore) flushBatch(batch map[string][]byte) error {
	if len(batch) == 0 || s.client == nil {
		return nil
	}
	if bc, ok := s.client.(batchVaultClient); ok {
		return bc.WriteVaultFiles(batch)
	}
	for k, data := range batch {
		if err := s.client.WriteVaultFile(k, data); err != nil {
			return err
		}
	}
	return nil
}

func (s *VaultMetadataStore) SaveVMs(vms map[string]*VMConfig) error {
	list := make([]*VMConfig, 0, len(vms))
	for _, v := range vms {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].UUID < list[j].UUID
	})
	return s.writeJSON(vmRegistryVaultFile, list)
}

func (s *VaultMetadataStore) SaveSecrets(sec VMSecrets) error {
	return s.writeJSON(vmSecretsVaultFile, sec)
}

func (s *VaultMetadataStore) SaveDatastores(ds map[string]*VMDatastore) error {
	list := make([]*VMDatastore, 0, len(ds))
	for _, d := range ds {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return s.writeJSON(vmDatastoresVaultFile, list)
}

func (s *VaultMetadataStore) SaveBridges(br map[string]*VMBridge) error {
	list := make([]*VMBridge, 0, len(br))
	for _, b := range br {
		list = append(list, b)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return s.writeJSON(vmNetworksVaultFile, list)
}

func (s *VaultMetadataStore) SaveSettings(st VMSettings) error {
	return s.writeJSON(vmSettingsVaultFile, st)
}

func (s *VaultMetadataStore) SaveLogs(logs []VMLogEntry) error {
	if len(logs) > maxVMLogEntries {
		logs = logs[len(logs)-maxVMLogEntries:]
	}
	return s.queueDebouncedJSON(vmLogsVaultFile, logs)
}

func (s *VaultMetadataStore) SavePBS(repos map[string]*PBSRepository) error {
	list := make([]*PBSRepository, 0, len(repos))
	for _, r := range repos {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return s.writeJSON(vmPBSVaultFile, list)
}

func (s *VaultMetadataStore) SaveBackupJobs(jobs map[string]*VMBackupScheduleJob) error {
	list := make([]*VMBackupScheduleJob, 0, len(jobs))
	for _, j := range jobs {
		list = append(list, j)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return s.writeJSON(vmBackupJobsVaultFile, list)
}

func (s *VaultMetadataStore) SaveOperations(ops map[string]*VMOperation) error {
	list := make([]*VMOperation, 0, len(ops))
	for _, op := range ops {
		if op != nil {
			list = append(list, op)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].StartedAt > list[j].StartedAt })
	if len(list) > 200 {
		list = list[:200]
	}
	return s.queueDebouncedJSON(vmOperationsVaultFile, list)
}

func (s *VaultMetadataStore) SavePools(pools map[string]*VMPool) error {
	list := make([]*VMPool, 0, len(pools))
	for _, p := range pools {
		if p != nil {
			list = append(list, p)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return s.writeJSON(vmPoolsVaultFile, list)
}

func (s *VaultMetadataStore) SaveSnippets(snippets map[string]*VMCloudInitSnippet) error {
	list := make([]*VMCloudInitSnippet, 0, len(snippets))
	for _, sn := range snippets {
		if sn != nil {
			list = append(list, sn)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return s.writeJSON(vmSnippetsVaultFile, list)
}

// WriteFolderVMConfig mirrors the sanitized vm.json directly inside the VM's folder (Docker-style parity).
func (s *VaultMetadataStore) WriteFolderVMConfig(vmDir string, cfg *VMConfig) error {
	if strings.TrimSpace(vmDir) == "" || cfg == nil {
		return nil
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(vmDir, ".vm.json.tmp")
	dst := filepath.Join(vmDir, "vm.json")
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func cloneVMConfig(in *VMConfig) *VMConfig {
	if in == nil {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		cp := *in
		return &cp
	}
	var out VMConfig
	if json.Unmarshal(raw, &out) != nil {
		cp := *in
		return &cp
	}
	return &out
}

func (m *Manager) appendLog(level, user, vmUUID, event string) {
	now := time.Now().UTC().Format(time.RFC3339)
	entry := VMLogEntry{
		ID:     newShortID("log"),
		Level:  level,
		Time:   now,
		User:   user,
		VMUUID: vmUUID,
		Event:  event,
	}
	if vmUUID != "" && m.mu.TryRLock() {
		if vm := m.vms[vmUUID]; vm != nil {
			entry.VMName = vm.Name
			entry.VMID = vm.VMID
		}
		m.mu.RUnlock()
	}
	m.logMu.Lock()
	m.logs = append(m.logs, entry)
	if len(m.logs) > maxVMLogEntries {
		m.logs = m.logs[len(m.logs)-maxVMLogEntries:]
	}
	logsCopy := append([]VMLogEntry(nil), m.logs...)
	m.logMu.Unlock()
	_ = m.store.SaveLogs(logsCopy)

	lvlTag := "INFO"
	switch strings.ToLower(level) {
	case "warning", "warn":
		lvlTag = "WARN"
	case "error", "err", "critical":
		lvlTag = "ERROR"
	}
	actor := strings.TrimSpace(user)
	if actor == "" {
		actor = "SYSTEM"
	}
	line := fmt.Sprintf("%s [%s] [user:%s] %s\n", now, lvlTag, actor, event)
	m.writeVMLogFile("vm-manager.log", line)
	if vmUUID != "" {
		m.writeVMLogFile(fmt.Sprintf("vm-%s.log", shortVMUUID(vmUUID)), line)
	}
}

func (m *Manager) writeVMLogFile(filename, line string) {
	dir := m.vmLogDir
	if dir == "" {
		dir = defaultVMLogDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, filename), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

func validateVMConfigBasics(cfg *VMConfig) error {
	cfg.Name = strings.TrimSpace(cfg.Name)
	if !validVMNameRe.MatchString(cfg.Name) {
		return errors.New("invalid VM name (1-63 chars: letters, digits, spaces, '.', '_', '-')")
	}
	if cfg.Hardware.MemoryMB < 64 {
		return errors.New("memory must be at least 64 MB")
	}
	if cfg.Hardware.Sockets < 1 {
		cfg.Hardware.Sockets = 1
	}
	if cfg.Hardware.Cores < 1 {
		cfg.Hardware.Cores = 1
	}
	if cfg.Hardware.BIOS == "" {
		cfg.Hardware.BIOS = "seabios"
	}
	if cfg.Hardware.Machine == "" {
		cfg.Hardware.Machine = "i440fx"
	}
	if cfg.Hardware.SCSIHW == "" {
		cfg.Hardware.SCSIHW = "virtio-scsi-single"
	}
	if cfg.Hardware.Display.Type == "" {
		cfg.Hardware.Display.Type = "vmvga"
	}
	if cfg.Options.OSType == "" {
		cfg.Options.OSType = "linux"
	}
	if cfg.Options.Autostart == "" {
		cfg.Options.Autostart = "no"
	}
	if cfg.Options.BootSplash == "" {
		cfg.Options.BootSplash = "puq-lockup"
	}
	if cfg.Options.BootSplashTimeoutMs <= 0 {
		cfg.Options.BootSplashTimeoutMs = 3000
	}
	if cfg.Options.ShutdownTimeoutSec <= 0 {
		cfg.Options.ShutdownTimeoutSec = 60
	}
	for i := range cfg.Hardware.Networks {
		if strings.TrimSpace(cfg.Hardware.Networks[i].MAC) == "" {
			cfg.Hardware.Networks[i].MAC = GenerateMAC()
		}
		if cfg.Hardware.Networks[i].Model == "" {
			cfg.Hardware.Networks[i].Model = "virtio"
		}
		if cfg.Hardware.Networks[i].VLANTag < 0 || cfg.Hardware.Networks[i].VLANTag > 4094 {
			return fmt.Errorf("invalid VLAN tag %d on %s (must be 1..4094)", cfg.Hardware.Networks[i].VLANTag, cfg.Hardware.Networks[i].ID)
		}
	}
	return nil
}
