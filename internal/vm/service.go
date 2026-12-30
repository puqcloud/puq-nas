// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/puqcloud/puq-nas/internal/hwclaim"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	// DefaultVMSocket is the UDS path exposed by puqnas-vm.
	DefaultVMSocket = "/run/puqnas/sockets/vm.sock"
	// DefaultVMRunDir stores per-VM runtime PID files and Unix sockets.
	DefaultVMRunDir = "/run/puqnas/vm"
	wsGUID          = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

// Manager orchestrates KVM/QEMU virtual machines, datastores, bridges, snapshots, and backups.
type Manager struct {
	mu           sync.RWMutex
	runMu        sync.RWMutex
	jobMu        sync.RWMutex
	opMu         sync.RWMutex
	schedMu      sync.Mutex
	logMu        sync.Mutex
	metricsMu    sync.Mutex
	metrics      map[string]*vmMetricsTracker
	systemSock   string
	storageSock  string
	gatewaySock  string
	runDir       string
	vmLogDir     string
	nodeID       string
	systemClient *runtime.SystemClient
	systemHTTP   *http.Client
	storageHTTP  *http.Client
	gatewayHTTP  *http.Client
	store        MetadataStore
	claims       *hwclaim.Broker

	vms            map[string]*VMConfig
	secrets        VMSecrets
	datastores     map[string]*VMDatastore
	bridges        map[string]*VMBridge
	settings       VMSettings
	logs           []VMLogEntry
	pbsRepos       map[string]*PBSRepository
	running        map[string]*vmRuntimeState
	jobs           map[string]*VMJob
	operations     map[string]*VMOperation
	opCancels      map[string]context.CancelFunc
	opSeq          atomic.Uint64
	maxMigLimit    atomic.Int32
	maxBkpLimit    atomic.Int32
	slotCond       *sync.Cond
	vmQueues       map[string]chan func()
	backupJobs     map[string]*VMBackupScheduleJob
	pools          map[string]*VMPool
	snippets       map[string]*VMCloudInitSnippet
	hostCPUCores   int
	hostCPUModel   string
	hostCPUPercent float64
	autostartActive      atomic.Bool
	autostartPhase       string
	autostartMu          sync.RWMutex
	bootstrapActive      atomic.Bool
	bootstrapStartedNano atomic.Int64
	bootstrapPhase       atomic.Value
	qemuVerOnce          sync.Once
	qemuVer              string
	locCacheMu           sync.Mutex
	locCacheAt           time.Time
	locCacheVal          any
	statfsCacheMu        sync.Mutex
	statfsCache          map[string]cachedStatfs
	pbsAutoInstallActive atomic.Bool
	inFlightPaths        sync.Map
}

func (m *Manager) markInFlightPath(p string) {
	if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && clean != "." {
		m.inFlightPaths.Store(clean, struct{}{})
	}
}

func (m *Manager) unmarkInFlightPath(p string) {
	if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && clean != "." {
		m.inFlightPaths.Delete(clean)
	}
}

func (m *Manager) isInFlightPath(p string) bool {
	if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && clean != "." {
		_, ok := m.inFlightPaths.Load(clean)
		return ok
	}
	return false
}

type cachedStatfs struct {
	at         time.Time
	total      uint64
	used       uint64
	free       uint64
	refreshing bool
}

// NewManager constructs a new KVM VM Manager instance.
func NewManager(systemSock, storageSock, gatewaySock, runDir string) *Manager {
	if systemSock == "" {
		systemSock = runtime.DefaultSystemSocket
	}
	if storageSock == "" {
		storageSock = "/run/puqnas/sockets/storage.sock"
	}
	if gatewaySock == "" {
		gatewaySock = "/run/puqnas/sockets/gateway.sock"
	}
	if runDir == "" {
		runDir = DefaultVMRunDir
	}
	_ = os.MkdirAll(runDir, 0o755)
	sc := runtime.NewSystemClient(systemSock)
	nodeID, _ := os.Hostname()
	return &Manager{
		systemSock:   systemSock,
		storageSock:  storageSock,
		gatewaySock:  gatewaySock,
		runDir:       runDir,
		vmLogDir:     defaultVMLogDir,
		nodeID:       nodeID,
		systemClient: sc,
		systemHTTP:   svc.NewUnixHTTPClient(systemSock, 10*time.Second),
		storageHTTP:  svc.NewUnixHTTPClient(storageSock, 5*time.Second),
		gatewayHTTP:  svc.NewUnixHTTPClient(gatewaySock, 3*time.Second),
		store:        NewVaultMetadataStore(sc),
		claims:       hwclaim.NewBroker(""),
		vms:          make(map[string]*VMConfig),
		secrets:      VMSecrets{CloudInitPasswords: map[string]string{}, PBSSecrets: map[string]string{}, PBSEncryptKeys: map[string]string{}},
		datastores:   make(map[string]*VMDatastore),
		bridges:      make(map[string]*VMBridge),
		settings:     defaultVMSettings(),
		logs:         []VMLogEntry{},
		pbsRepos:     make(map[string]*PBSRepository),
		running:      make(map[string]*vmRuntimeState),
		jobs:         make(map[string]*VMJob),
		operations:   make(map[string]*VMOperation),
		opCancels:    make(map[string]context.CancelFunc),
		vmQueues:     make(map[string]chan func()),
		backupJobs:   make(map[string]*VMBackupScheduleJob),
		metrics:      make(map[string]*vmMetricsTracker),
	}
}

// ResolveVMUUID resolves a canonical VM UUID (case-insensitive) or legacy integer VMID to the VM's UUID.
func (m *Manager) ResolveVMUUID(idOrUUID string) (string, error) {
	trimmed := strings.TrimSpace(idOrUUID)
	if trimmed == "" {
		return "", errors.New("VM identifier is required")
	}
	low := strings.ToLower(trimmed)
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.vms[low]; ok {
		return low, nil
	}
	if legacyID, err := strconv.Atoi(trimmed); err == nil && legacyID > 0 {
		for uuid, cfg := range m.vms {
			if cfg != nil && cfg.VMID == legacyID {
				return uuid, nil
			}
		}
	}
	return "", fmt.Errorf("VM %q not found", trimmed)
}

func (m *Manager) cachedQEMUVersion() string {
	m.qemuVerOnce.Do(func() {
		if out, err := exec.Command("qemu-system-x86_64", "--version").Output(); err == nil {
			line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
			m.qemuVer = line
		}
	})
	return m.qemuVer
}

func readKernelAndUptime() (kernel string, uptimeSec int64) {
	if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		kernel = strings.TrimSpace(string(raw))
	}
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if f, err := strconv.ParseFloat(fields[0], 64); err == nil {
				uptimeSec = int64(f)
			}
		}
	}
	return kernel, uptimeSec
}

// Overview computes host health, VM counts, datastore health, and CPU/RAM/LAN metrics.
func (m *Manager) Overview(ctx context.Context) VMMOverview {
	stores := m.ListDatastores(ctx)
	healthyStores := 0
	for _, ds := range stores {
		if ds.Status == "healthy" {
			healthyStores++
		}
	}

	m.mu.RLock()
	totalVMs := len(m.vms)
	allocVCPUs := 0
	allocMemMB := 0
	for _, cfg := range m.vms {
		if cfg == nil || cfg.Template {
			continue
		}
		sockets := cfg.Hardware.Sockets
		if sockets < 1 {
			sockets = 1
		}
		cores := cfg.Hardware.Cores
		if cores < 1 {
			cores = 1
		}
		allocVCPUs += sockets * cores
		allocMemMB += cfg.Hardware.MemoryMB
	}
	m.mu.RUnlock()

	m.runMu.RLock()
	runningVMs := 0
	pausedVMs := 0
	var diskRx, diskTx, diskReadIOPS, diskWriteIOPS, netRx, netTx uint64
	for _, rs := range m.running {
		if rs == nil {
			continue
		}
		if rs.Status == "paused" {
			pausedVMs++
		} else if rs.Status == "running" || rs.Status == "starting" || rs.Status == "shutting_down" {
			runningVMs++
		}
		for _, dr := range rs.DiskStats {
			diskRx += dr.ReadBytesSec
			diskTx += dr.WriteBytesSec
			diskReadIOPS += dr.ReadIOPS
			diskWriteIOPS += dr.WriteIOPS
		}
		for _, nr := range rs.NICStats {
			netRx += nr.RxBytesPerSec
			netTx += nr.TxBytesPerSec
		}
	}
	cpuPct := m.hostCPUPercent
	m.runMu.RUnlock()

	stoppedVMs := totalVMs - runningVMs - pausedVMs
	if stoppedVMs < 0 {
		stoppedVMs = 0
	}

	cpuCores := m.hostCPUCores
	cpuModel := m.hostCPUModel
	if cpuCores <= 0 {
		cpuCores, cpuModel = readHostCPUInfo()
	}

	_, kvmErr := os.Stat("/dev/kvm")
	iommuGroups, _ := os.ReadDir("/sys/kernel/iommu_groups")
	hostname, _ := os.Hostname()
	kernelVer, uptimeSec := readKernelAndUptime()
	totalMB, availMB, _ := ReadMemAvailableMB("")
	var usedMB uint64
	var memPct float64
	if totalMB >= availMB && totalMB > 0 {
		usedMB = totalMB - availMB
		memPct = float64(usedMB) / float64(totalMB) * 100.0
	}

	status := "healthy"
	msg := "Your virtualization environment is working well."
	if kvmErr != nil {
		status = "warning"
		msg = "Hardware virtualization (/dev/kvm) is unavailable; software emulation (TCG) will be used."
	} else if len(stores) == 0 || healthyStores == 0 {
		status = "warning"
		msg = "No healthy VM storage is configured. Add a storage pool or configure Virtual Machines in Storage Locations."
	}

	return VMMOverview{
		Status:          status,
		Message:         msg,
		Hostname:        hostname,
		KernelVersion:   kernelVer,
		QEMUVersion:     m.cachedQEMUVersion(),
		UptimeSec:       uptimeSec,
		KVMReady:        kvmErr == nil,
		IOMMUReady:      len(iommuGroups) > 0,
		IOMMUGroupCount: len(iommuGroups),
		HostCount:       1,
		TotalVMs:        totalVMs,
		RunningVMs:      runningVMs,
		PausedVMs:       pausedVMs,
		StoppedVMs:      stoppedVMs,
		AllocatedVCPUs:  allocVCPUs,
		AllocatedMemMB:  allocMemMB,
		TotalDatastores: len(stores),
		HealthyStores:   healthyStores,
		VMDiskRxPerSec:  diskRx,
		VMDiskTxPerSec:  diskTx,
		VMDiskReadIOPS:  diskReadIOPS,
		VMDiskWriteIOPS: diskWriteIOPS,
		VMNetRxPerSec:   netRx,
		VMNetTxPerSec:   netTx,
		HostCPUModel:    cpuModel,
		HostCPUCores:    cpuCores,
		HostCPUPercent:  cpuPct,
		HostMemTotalMB:  totalMB,
		HostMemUsedMB:   usedMB,
		HostMemAvailMB:  availMB,
		HostMemPercent:  memPct,
		HostLANs:        readHostLANStats(),
	}
}

func readHostLANStats() []VMHostLANRate {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil
	}
	var out []VMHostLANRate
	for _, ent := range entries {
		name := ent.Name()
		if name == "lo" || strings.HasPrefix(name, "tap") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "vmbr") {
			continue
		}
		rx, tx := readTapBytes(name)
		out = append(out, VMHostLANRate{
			Name:          name,
			RxBytesPerSec: rx,
			TxBytesPerSec: tx,
		})
	}
	return out
}

func callerIdentity(r *http.Request) (username string, isAdmin bool, groups []string) {
	username = strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	isAdmin = strings.EqualFold(strings.TrimSpace(r.Header.Get("X-PUQ-Is-Admin")), "true")
	if raw := strings.TrimSpace(r.Header.Get("X-PUQ-Groups")); raw != "" {
		for _, g := range strings.Split(raw, ",") {
			g = strings.TrimSpace(g)
			if g != "" {
				groups = append(groups, g)
			}
		}
	}
	return username, isAdmin, groups
}

func callerAllowedApp(r *http.Request, appID string) bool {
	raw := strings.TrimSpace(r.Header.Get("X-PUQ-Allowed-Apps"))
	if raw == "" {
		return false
	}
	for _, item := range strings.Split(raw, ",") {
		if strings.TrimSpace(item) == appID {
			return true
		}
	}
	return false
}

func (m *Manager) callerCanAccessVM(r *http.Request, vmUUID string) bool {
	user, isAdmin, groups := callerIdentity(r)
	if isAdmin {
		return true
	}
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	m.mu.RUnlock()
	if cfg == nil {
		return false
	}
	if userHasVMAccess(cfg, user, groups) {
		return true
	}
	return m.callerPoolRole(r, vmUUID) != ""
}

// Handler returns the HTTP/WebSocket handler serving all VMM endpoints over UDS.
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if m.bootstrapActive.Load() {
			started := m.bootstrapStartedNano.Load()
			if started > 0 && time.Since(time.Unix(0, started)) > 90*time.Second {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"status":  "degraded",
					"service": "vm",
					"detail":  "vm bootstrap stalled",
				})
				return
			}
		}
		deadline := time.Now().Add(2500 * time.Millisecond)
		locked := m.mu.TryRLock()
		for !locked && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
			locked = m.mu.TryRLock()
		}
		if !locked {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "degraded",
				"service": "vm",
				"detail":  "vm manager lock unresponsive",
			})
			return
		}
		m.mu.RUnlock()
		detail := "vm ready"
		if m.bootstrapActive.Load() {
			if p, ok := m.bootstrapPhase.Load().(string); ok && p != "" {
				detail = "initializing: " + p
			} else {
				detail = "initializing"
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "vm", "detail": detail})
	})
	mux.HandleFunc("GET /internal/v1/power/preflight", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, m.PowerPreflight())
	})
	mux.HandleFunc("POST /internal/v1/power/shutdown", func(w http.ResponseWriter, r *http.Request) {
		m.ShutdownAllForHostPower(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /internal/v1/vms/startup-status", func(w http.ResponseWriter, _ *http.Request) {
		if m.bootstrapActive.Load() {
			phaseMsg := "Starting Virtual Machine Manager..."
			if p, ok := m.bootstrapPhase.Load().(string); ok {
				switch p {
				case "loading_vault":
					phaseMsg = "Starting Virtual Machine Manager (loading configuration)..."
				case "mounting_datastores":
					phaseMsg = "Starting Virtual Machine Manager (mounting VM storage pools)..."
				case "scanning_datastores":
					phaseMsg = "Starting Virtual Machine Manager (discovering virtual machines)..."
				case "reconciling_processes":
					phaseMsg = "Starting Virtual Machine Manager (reconciling live hypervisor state)..."
				case "autostart":
					if aActive, aPhase := m.AutostartStartupStatus(); aActive && aPhase != "" {
						phaseMsg = aPhase
					} else {
						phaseMsg = "Starting Virtual Machine Manager (autostarting VMs)..."
					}
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"initializing": true, "phase": phaseMsg})
			return
		}
		active, phase := m.AutostartStartupStatus()
		writeJSON(w, http.StatusOK, map[string]any{"initializing": active, "phase": phase})
	})
	mux.HandleFunc("POST /internal/v1/vms/quiesce", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /internal/v1/vms/quiesce-volume", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			VolumeID string `json:"volume_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		killed := m.QuiesceVolume(req.VolumeID)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "stopped_vms": killed})
	})
	mux.HandleFunc("GET /internal/v1/vms/backup-inventory", func(w http.ResponseWriter, r *http.Request) {
		includeBackups := r.URL.Query().Get("include_backups") != "0"
		backups := []VMBackupRecord{}
		if includeBackups {
			backups = m.ListVMBackups("")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"vms":        m.ListVMs("system", true, nil),
			"backups":    backups,
			"datastores": m.ListDatastoresInventorySnapshot(),
			"pools":      m.ListPools(),
		})
	})
	mux.HandleFunc("POST /internal/v1/vms/restore-stream/begin", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMRestoreBeginRequest
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		res, err := m.BeginExternalRestore(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /internal/v1/vms/restore-stream/progress", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMRestoreProgressRequest
		if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		m.UpdateExternalRestore(req)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /internal/v1/vms/restore-stream/finish", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMRestoreFinishRequest
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.FinishExternalRestore(r.Context(), req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /internal/v1/vms/backup-stream/begin", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMBackupBeginRequest
		if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		res, err := m.BeginExternalBackup(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /internal/v1/vms/backup-stream/progress", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMBackupProgressRequest
		if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		m.UpdateExternalBackup(req)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /internal/v1/vms/backup-stream/finish", func(w http.ResponseWriter, r *http.Request) {
		var req ExternalVMBackupFinishRequest
		if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		m.FinishExternalBackup(req)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /internal/v1/vms/datastores/sync", func(w http.ResponseWriter, r *http.Request) {
		var req AddDatastoreRequest
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		ds, err := m.UpsertDatastoreFromRemote(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ds)
	})
	mux.HandleFunc("DELETE /internal/v1/vms/datastores/sync/{id}", func(w http.ResponseWriter, r *http.Request) {
		keepMounted := r.URL.Query().Get("keep_mounted") == "1"
		if err := m.RemoveDatastoreFromRemote(r.PathValue("id"), keepMounted); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	})
	mux.HandleFunc("GET /internal/v1/vms/gc/scan", func(w http.ResponseWriter, r *http.Request) {
		minAge := 0
		if raw := r.URL.Query().Get("min_age_minutes"); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
				minAge = v
			}
		}
		rep := m.PreviewStorageCleanup()
		m.opMu.RLock()
		hasActiveOp := false
		for _, op := range m.operations {
			if op != nil && (op.Status == "running" || op.Status == "queued") {
				hasActiveOp = true
				break
			}
		}
		m.opMu.RUnlock()
		now := time.Now().UTC()
		cutoff := now.Add(-time.Duration(minAge) * time.Minute)
		type vmGCItem struct {
			ID               string `json:"id"`
			Path             string `json:"path"`
			Subsystem        string `json:"subsystem"`
			Reason           string `json:"reason"`
			SizeBytes        uint64 `json:"size_bytes"`
			ModifiedAt       string `json:"modified_at,omitempty"`
			AgeSeconds       int64  `json:"age_seconds"`
			LockedByActiveOp bool   `json:"locked_by_active_op"`
		}
		items := make([]vmGCItem, 0, len(rep.Orphans))
		for _, o := range rep.Orphans {
			info, err := os.Stat(o.Path)
			modAt := ""
			ageSec := int64(0)
			if err == nil {
				if minAge > 0 && info.ModTime().After(cutoff) {
					continue
				}
				modAt = info.ModTime().UTC().Format(time.RFC3339)
				ageSec = int64(now.Sub(info.ModTime()).Seconds())
			}
			items = append(items, vmGCItem{
				ID:               filepath.Base(o.Path),
				Path:             o.Path,
				Subsystem:        "vmm",
				Reason:           "VM backup/ISO temporary artifact",
				SizeBytes:        o.SizeBytes,
				ModifiedAt:       modAt,
				AgeSeconds:       ageSec,
				LockedByActiveOp: hasActiveOp,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})
	mux.HandleFunc("POST /internal/v1/vms/gc/clean", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Paths []string `json:"paths"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req)
		m.opMu.RLock()
		for _, op := range m.operations {
			if op != nil && (op.Status == "running" || op.Status == "queued") {
				m.opMu.RUnlock()
				writeError(w, http.StatusConflict, "VM operation is active")
				return
			}
		}
		m.opMu.RUnlock()
		rep := m.PreviewStorageCleanup()
		allowed := make(map[string]uint64, len(rep.Orphans))
		for _, o := range rep.Orphans {
			allowed[filepath.Clean(o.Path)] = o.SizeBytes
		}
		targets := req.Paths
		if len(targets) == 0 {
			for p := range allowed {
				targets = append(targets, p)
			}
		}
		removed := 0
		var freed uint64
		for _, p := range targets {
			clean := filepath.Clean(strings.TrimSpace(p))
			sz, ok := allowed[clean]
			if !ok {
				continue
			}
			if os.RemoveAll(clean) == nil {
				removed++
				freed += sz
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed_count": removed, "freed_bytes": freed})
	})

	// Overview & Settings & Logs
	mux.HandleFunc("GET /api/v1/vms/overview", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		writeJSON(w, http.StatusOK, m.Overview(ctx))
	})
	mux.HandleFunc("GET /api/v1/vms/settings", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.RLock()
		st := m.settings
		m.mu.RUnlock()
		enabled := st.EffectiveStatsEnabled()
		st.StatsEnabled = &enabled
		st.StatsRetentionDays = st.EffectiveStatsRetentionDays()
		st.MaxConcurrentMigrations = st.EffectiveMaxConcurrentMigrations()
		st.MaxConcurrentBackups = st.EffectiveMaxConcurrentBackups()
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("PUT /api/v1/vms/settings", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req VMSettings
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.ReservedHostMemoryMB < 0 {
			writeError(w, http.StatusBadRequest, "reserved_host_memory_mb cannot be negative")
			return
		}
		if req.DefaultBootSplash == "" {
			req.DefaultBootSplash = "puq-lockup"
		}
		if req.DefaultBootSplashTimeoutMs < 0 {
			req.DefaultBootSplashTimeoutMs = 3000
		}
		if req.CPUAlertPercent == 0 {
			req.CPUAlertPercent = 90
		} else if req.CPUAlertPercent < 50 || req.CPUAlertPercent > 100 {
			writeError(w, http.StatusBadRequest, "cpu_alert_percent must be between 50 and 100")
			return
		}
		if req.MemAlertPercent == 0 {
			req.MemAlertPercent = 90
		} else if req.MemAlertPercent < 50 || req.MemAlertPercent > 100 {
			writeError(w, http.StatusBadRequest, "mem_alert_percent must be between 50 and 100")
			return
		}
		if req.StatsRetentionDays <= 0 {
			req.StatsRetentionDays = 30
		} else if req.StatsRetentionDays > 365 {
			req.StatsRetentionDays = 365
		}
		req.MaxConcurrentMigrations = req.EffectiveMaxConcurrentMigrations()
		req.MaxConcurrentBackups = req.EffectiveMaxConcurrentBackups()
		m.mu.Lock()
		if req.NextVMID < 100 {
			req.NextVMID = m.settings.NextVMID
		}
		m.settings = req
		m.maxMigLimit.Store(int32(req.EffectiveMaxConcurrentMigrations()))
		m.maxBkpLimit.Store(int32(req.EffectiveMaxConcurrentBackups()))
		m.mu.Unlock()
		_ = m.store.SaveSettings(req)
		m.notifySlotCond()
		writeJSON(w, http.StatusOK, req)
	})
	mux.HandleFunc("GET /api/v1/vms/logs", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, groups := callerIdentity(r)
		m.logMu.Lock()
		logsSnap := append([]VMLogEntry(nil), m.logs...)
		m.logMu.Unlock()
		var out []VMLogEntry
		if isAdmin {
			out = logsSnap
		} else {
			out = make([]VMLogEntry, 0)
			m.mu.RLock()
			for _, entry := range logsSnap {
				if entry.VMUUID != "" {
					if cfg := m.vms[entry.VMUUID]; cfg != nil && userHasVMAccess(cfg, user, groups) {
						out = append(out, entry)
					}
				} else if entry.User != "" && strings.EqualFold(entry.User, user) {
					out = append(out, entry)
				}
			}
			m.mu.RUnlock()
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		writeJSON(w, http.StatusOK, map[string]any{"logs": out})
	})
	mux.HandleFunc("DELETE /api/v1/vms/logs", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		m.logMu.Lock()
		m.logs = []VMLogEntry{}
		m.logMu.Unlock()
		_ = m.store.SaveLogs([]VMLogEntry{})
		writeJSON(w, http.StatusOK, map[string]any{"status": "cleared"})
	})

	// Datastores & Images
	mux.HandleFunc("GET /api/v1/vms/btrfs-volumes", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vols, err := m.ListEligibleBtrfsVolumes(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"volumes": vols})
	})
	mux.HandleFunc("GET /api/v1/vms/datastores", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		writeJSON(w, http.StatusOK, map[string]any{"datastores": m.ListDatastores(ctx)})
	})
	mux.HandleFunc("POST /api/v1/vms/datastores", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req AddDatastoreRequest
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		ds, err := m.AddDatastore(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, ds)
	})
	mux.HandleFunc("GET /api/v1/vms/datastores/{id}/contents", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		contents, err := m.InspectDatastoreContents(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, contents)
	})
	mux.HandleFunc("DELETE /api/v1/vms/datastores/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
		if err := m.RemoveDatastoreWithOptions(r.PathValue("id"), force); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	mux.HandleFunc("POST /api/v1/vms/datastores/scan", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		imported, err := m.ScanAndImportDatastoreVMs(r.Context(), user)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"imported_count": len(imported),
			"imported":       imported,
		})
	})
	mux.HandleFunc("POST /api/v1/vms/datastores/nfs-scan", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			Server string `json:"server"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		exports, err := m.ScanNFSExports(r.Context(), req.Server)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"exports": exports})
	})
	mux.HandleFunc("GET /api/v1/vms/images", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"images": m.ListImages()})
	})
	mux.HandleFunc("POST /api/v1/vms/images/upload", m.handleImageUpload)
	mux.HandleFunc("POST /api/v1/vms/images/rename", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			FilePath string `json:"file_path"`
			NewName  string `json:"new_name"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		newPath, err := m.RenameISOImage(req.FilePath, req.NewName, user)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(strings.ToLower(err.Error()), "mounted in running vm") {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "renamed", "path": newPath})
	})
	mux.HandleFunc("POST /api/v1/vms/images/import-nas", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			SourcePath      string `json:"source_path"`
			TargetStorageID string `json:"target_storage_id"`
			DeleteSource    bool   `json:"delete_source"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.StartImportNASISOOperation(req.SourcePath, req.TargetStorageID, req.DeleteSource, user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/isos/download-url", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			DatastoreID string `json:"datastore_id"`
			URL         string `json:"url"`
			Filename    string `json:"filename"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.StartISODownloadFromURL(req.DatastoreID, req.URL, req.Filename, user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
	})
	mux.HandleFunc("DELETE /api/v1/vms/images", m.handleImageDelete)
	mux.HandleFunc("GET /api/v1/vms/host-nics", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nics": listHostNICs("/sys")})
	})
	mux.HandleFunc("POST /api/v1/vms/disks/inspect", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		info, err := inspectDiskImageFile(req.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, info)
	})

	// Filesystem browser for VMM storage & ISO pickers
	mux.HandleFunc("GET /api/v1/vms/fs/roots", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		roots, err := m.ListVMBrowseRoots(r.Context(), user)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"roots": roots})
	})
	mux.HandleFunc("GET /api/v1/vms/fs/list", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		entries, err := m.ListVMBrowseDir(r.URL.Query().Get("path"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	})
	mux.HandleFunc("POST /api/v1/vms/fs/mkdir", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			Path string `json:"path"`
			Name string `json:"name"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		created, err := m.CreateVMBrowseDir(req.Path, req.Name)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"path": created})
	})

	// Bridges (Virtual Switches)
	mux.HandleFunc("GET /api/v1/vms/networks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"networks": m.ListBridges()})
	})
	mux.HandleFunc("POST /api/v1/vms/networks", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req CreateBridgeRequest
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		br, err := m.CreateBridge(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, br)
	})
	mux.HandleFunc("DELETE /api/v1/vms/networks/{name}", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		if err := m.DeleteBridge(r.PathValue("name")); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})

	// Host PCI & USB devices for hardware picker
	mux.HandleFunc("GET /api/v1/vms/host-devices", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"devices": m.ListHostDevices(),
			"pci":     listHostPCIDevices("/sys"),
			"usb":     listHostUSBDevices("/sys"),
			"claims":  m.claims.List(),
		})
	})

	// VM CRUD & Power & Console
	mux.HandleFunc("GET /api/v1/vms", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, groups := callerIdentity(r)
		writeJSON(w, http.StatusOK, map[string]any{"vms": m.ListVMs(user, isAdmin, groups)})
	})
	mux.HandleFunc("POST /api/v1/vms", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		rawBody, rerr := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if rerr != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		var req struct {
			Config     VMConfig `json:"config"`
			StartAfter bool     `json:"start_after"`
		}
		if json.Unmarshal(rawBody, &req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		var rawEnvelope map[string]json.RawMessage
		if json.Unmarshal(rawBody, &rawEnvelope) == nil {
			var rawCfg map[string]json.RawMessage
			if cfgRaw, ok := rawEnvelope["config"]; ok && json.Unmarshal(cfgRaw, &rawCfg) == nil {
				var rawOpts map[string]json.RawMessage
				if optsRaw, ok := rawCfg["options"]; ok {
					_ = json.Unmarshal(optsRaw, &rawOpts)
				}
				if _, has := rawOpts["kvm"]; !has {
					req.Config.Options.KVM = true
				}
				if _, has := rawOpts["acpi"]; !has {
					req.Config.Options.ACPI = true
				}
				if _, has := rawOpts["tablet_pointer"]; !has {
					req.Config.Options.TabletPointer = true
				}
			}
		}
		if err := validateVMConfigBasics(&req.Config); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		var created *VMConfig
		_, err := m.runTrackedSync("vm_create", fmt.Sprintf("Create VM %q", req.Config.Name), "create", req.Config.StorageID, "vm", req.Config.Name, "", "", req.Config.Name, user, func(opID string) (string, error) {
			c, cerr := m.CreateVM(r.Context(), req.Config, user)
			if cerr != nil {
				return "", cerr
			}
			created = c
			m.opMu.Lock()
			if curOp := m.operations[opID]; curOp != nil {
				curOp.VMUUID = c.UUID
				curOp.VMID = c.VMID
				curOp.VMName = c.Name
			}
			m.opMu.Unlock()
			return fmt.Sprintf("Created VM %q", c.Name), nil
		})
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.StartAfter {
			_, serr := m.runTrackedSync("vm_start", fmt.Sprintf("Start VM %q", created.Name), "start", "", "vm", created.UUID, "", created.UUID, created.Name, user, func(_ string) (string, error) {
				if e := m.StartVM(r.Context(), created.UUID, user); e != nil {
					return "", e
				}
				return fmt.Sprintf("Started VM %q", created.Name), nil
			})
			if serr != nil {
				writeJSON(w, http.StatusCreated, map[string]any{"vm": created, "start_error": serr.Error()})
				return
			}
		}
		writeJSON(w, http.StatusCreated, map[string]any{"vm": created})
	})
	mux.HandleFunc("GET /api/v1/vms/{id}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, groups := callerIdentity(r)
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		for _, item := range m.ListVMs(user, isAdmin, groups) {
			if item.Config.UUID == vmUUID {
				writeJSON(w, http.StatusOK, item)
				return
			}
		}
		writeError(w, http.StatusNotFound, "VM not found")
	})
	mux.HandleFunc("PUT /api/v1/vms/{id}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var cfg VMConfig
		if json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&cfg) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if r.URL.Query().Get("async") == "true" {
			section := strings.TrimSpace(r.URL.Query().Get("section"))
			updated, op, err := m.StartUpdateVMAsync(vmUUID, cfg, section, user)
			if err != nil {
				if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"vm": updated, "operation": op})
			return
		}
		updated, err := m.UpdateVM(r.Context(), vmUUID, cfg, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"vm": updated})
	})
	mux.HandleFunc("DELETE /api/v1/vms/{id}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		m.mu.RLock()
		vmName := vmUUID
		storageID := ""
		if c := m.vms[vmUUID]; c != nil {
			if c.Name != "" {
				vmName = c.Name
			}
			storageID = c.StorageID
		}
		m.mu.RUnlock()
		purge := r.URL.Query().Get("purge") != "false"
		purgeBackups := r.URL.Query().Get("purge_backups") == "true"
		force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
		if r.URL.Query().Get("async") == "1" {
			op, derr := m.StartDeleteVMOperation(vmUUID, purge, purgeBackups, force, user)
			if derr != nil {
				writeError(w, http.StatusConflict, derr.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{
				"async":     true,
				"operation": op,
				"status":    "deleting",
			})
			return
		}
		_, err = m.runTrackedSync("vm_delete", fmt.Sprintf("Delete VM %q", vmName), "delete", storageID, "vm", vmUUID, "", vmUUID, vmName, user, func(opID string) (string, error) {
			if derr := m.deleteVMWithProgress(opID, vmUUID, purge, purgeBackups, force, user); derr != nil {
				return "", derr
			}
			return fmt.Sprintf("Deleted VM %q", vmName), nil
		})
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "start")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/shutdown", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "shutdown")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "stop")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/reboot", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "reboot")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "pause")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		m.handlePowerAction(w, r, "resume")
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/move-storage", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			TargetStorageID string `json:"target_storage_id"`
			MoveDisks       bool   `json:"move_disks"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.StartMoveVMStorageOperation(vmUUID, req.TargetStorageID, req.MoveDisks, user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
	})

	// Disk resize/move, Snapshots, Clone, Template, Import & Backups
	mux.HandleFunc("POST /api/v1/vms/{id}/disks/resize", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			DiskID       string `json:"disk_id"`
			NewSizeBytes uint64 `json:"new_size_bytes"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.ResizeVMDisk(r.Context(), vmUUID, req.DiskID, req.NewSizeBytes, user); err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "resized"})
	})
	mux.HandleFunc("PUT /api/v1/vms/{id}/disks/{diskId}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req EditDiskRequest
		if json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.EditVMDisk(r.Context(), vmUUID, r.PathValue("diskId"), req, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/disks/{diskId}/detach", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		op, err := m.DetachVMDisk(r.Context(), vmUUID, r.PathValue("diskId"), user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "detached", "operation": op})
	})
	mux.HandleFunc("DELETE /api/v1/vms/{id}/disks/{diskId}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		op, err := m.DetachVMDisk(r.Context(), vmUUID, r.PathValue("diskId"), user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "detached", "operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/unused-disks/{unusedId}/attach", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req AttachUnusedDiskRequest
		if json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.AttachUnusedDisk(r.Context(), vmUUID, r.PathValue("unusedId"), req, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "attached", "operation": op})
	})
	mux.HandleFunc("DELETE /api/v1/vms/{id}/unused-disks/{unusedId}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if r.URL.Query().Get("sync") == "1" {
			op, err := m.DeleteUnusedDisk(r.Context(), vmUUID, r.PathValue("unusedId"), user)
			if err != nil {
				if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "operation": op})
			return
		}
		op, err := m.StartDeleteUnusedDiskOperation(r.Context(), vmUUID, r.PathValue("unusedId"), user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "deleting", "async": true, "operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/disks/move", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			DiskID          string `json:"disk_id"`
			TargetStorageID string `json:"target_storage_id"`
			TargetFormat    string `json:"target_format"`
			DeleteSource    bool   `json:"delete_source"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.MoveVMDisk(r.Context(), vmUUID, req.DiskID, req.TargetStorageID, req.TargetFormat, req.DeleteSource, user); err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "moved"})
	})
	mux.HandleFunc("GET /api/v1/vms/{id}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		m.mu.RLock()
		cfg := m.vms[vmUUID]
		var snaps []VMSnapshotRecord
		if cfg != nil {
			snaps = append([]VMSnapshotRecord(nil), cfg.Snapshots...)
		}
		m.mu.RUnlock()
		if cfg == nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			IncludeRAM  bool   `json:"include_ram"`
			Async       bool   `json:"async"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Async {
			op, err := m.StartSnapshotCreateOperation(vmUUID, req.Name, req.Description, req.IncludeRAM, user)
			if err != nil {
				if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		rec, err := m.CreateSnapshot(r.Context(), vmUUID, req.Name, req.Description, req.IncludeRAM, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rec)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/snapshots/{snapId}/rollback", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if r.URL.Query().Get("async") == "true" {
			op, err := m.StartSnapshotRollbackOperation(vmUUID, r.PathValue("snapId"), user)
			if err != nil {
				if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		if err := m.RollbackSnapshot(r.Context(), vmUUID, r.PathValue("snapId"), user); err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "rolled_back"})
	})
	mux.HandleFunc("DELETE /api/v1/vms/{id}/snapshots/{snapId}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if r.URL.Query().Get("async") == "true" {
			op, err := m.StartSnapshotDeleteOperation(vmUUID, r.PathValue("snapId"), user)
			if err != nil {
				if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		if err := m.DeleteSnapshot(r.Context(), vmUUID, r.PathValue("snapId"), user); err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	mux.HandleFunc("PUT /api/v1/vms/{id}/snapshots/{snapId}", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Description string `json:"description"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		snap, err := m.UpdateSnapshotDescription(vmUUID, r.PathValue("snapId"), req.Description, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/clone", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req CloneVMRequest
		_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req)
		if req.Async || r.URL.Query().Get("async") == "true" {
			op, err := m.StartCloneVMOperation(vmUUID, req, user)
			if err != nil {
				if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		cloned, err := m.CloneVMWithOptions(r.Context(), vmUUID, req, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"vm": cloned})
	})
	mux.HandleFunc("POST /api/v1/vms/import/inspect", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req ImportInspectRequest
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		res, err := m.InspectImportArchive(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/v1/vms/import", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req ImportVMRequest
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		job, err := m.StartImportJob(r.Context(), req, user)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	})
	mux.HandleFunc("GET /api/v1/vms/backups", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, groups := callerIdentity(r)
		dir := strings.TrimSpace(r.URL.Query().Get("dir"))
		var list []VMBackupRecord
		if dir != "" {
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			list = m.ListVMBackups(dir)
		} else {
			storageID := strings.TrimSpace(r.URL.Query().Get("storage_id"))
			vmFilter := strings.TrimSpace(r.URL.Query().Get("vm_uuid"))
			if vmFilter == "" {
				vmFilter = strings.TrimSpace(r.URL.Query().Get("vmid"))
			}
			if vmFilter != "" {
				if resolved, err := m.ResolveVMUUID(vmFilter); err == nil {
					vmFilter = resolved
				}
			}
			list = m.ListVMBackupsForStore(r.Context(), storageID, vmFilter)
		}
		if !isAdmin {
			filtered := make([]VMBackupRecord, 0, len(list))
			m.mu.RLock()
			for _, b := range list {
				if b.VMUUID != "" {
					if cfg := m.vms[b.VMUUID]; cfg != nil && userHasVMAccess(cfg, user, groups) {
						filtered = append(filtered, b)
					}
				}
			}
			m.mu.RUnlock()
			list = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"backups": list})
	})
	mux.HandleFunc("PUT /api/v1/vms/backups/protect", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			FilePath  string `json:"file_path"`
			Protected bool   `json:"protected"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.SetBackupProtected(req.FilePath, req.Protected, user); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "protected": req.Protected})
	})
	mux.HandleFunc("PUT /api/v1/vms/backups/notes", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			FilePath string `json:"file_path"`
			Notes    string `json:"notes"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.SetBackupNotes(req.FilePath, req.Notes, user); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
	})
	mux.HandleFunc("DELETE /api/v1/vms/backups", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
		if filePath == "" {
			var req struct {
				FilePath string `json:"file_path"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req)
			filePath = req.FilePath
		}
		if r.URL.Query().Get("sync") == "1" {
			if err := m.DeleteVMBackup(filePath, user); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "protected") {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
			return
		}
		op, err := m.StartDeleteVMBackupOperation(filePath, user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) || strings.Contains(strings.ToLower(err.Error()), "protected") {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "deleting", "async": true, "operation": op})
	})
	mux.HandleFunc("GET /api/v1/vms/backups/inspect", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
		if filePath == "" {
			filePath = strings.TrimSpace(r.URL.Query().Get("archive"))
		}
		if filePath == "" {
			writeError(w, http.StatusBadRequest, "file_path is required")
			return
		}
		res, err := m.InspectBackupArchive(filePath)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/v1/vms/backups/restore", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			FilePath     string `json:"file_path"`
			TargetVMUUID string `json:"target_vm_uuid"`
			TargetVMID   int    `json:"target_vmid"`
			StorageID    string `json:"storage_id"`
			Name         string `json:"name"`
			StartAfter   bool   `json:"start_after"`
			Async        bool   `json:"async"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		targetUUID := strings.ToLower(strings.TrimSpace(req.TargetVMUUID))
		if targetUUID == "" && req.TargetVMID > 0 {
			if resolved, err := m.ResolveVMUUID(strconv.Itoa(req.TargetVMID)); err == nil {
				targetUUID = resolved
			}
		}
		if req.Async {
			op, err := m.StartVMRestoreOperationWithName(req.FilePath, targetUUID, req.StorageID, req.Name, req.StartAfter, user)
			if err != nil {
				if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		cfg, err := m.RestoreVMBackupWithName(r.Context(), req.FilePath, targetUUID, req.StorageID, req.Name, req.StartAfter, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"vm": cfg})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/reset-lock", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		id, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		cfg, err := m.ResetVMLock(id, user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"vm": cfg})
	})
	mux.HandleFunc("GET /api/v1/vms/storage-cleanup/preview", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		writeJSON(w, http.StatusOK, m.PreviewStorageCleanup())
	})
	mux.HandleFunc("POST /api/v1/vms/storage-cleanup", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		rep, err := m.RunStorageCleanup(user)
		if err != nil {
			if errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/backups", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			StorageID string `json:"storage_id"`
			TargetDir string `json:"target_dir"`
			Mode      string `json:"mode"`
			Compress  string `json:"compress"`
			Notes     string `json:"notes"`
			Protected bool   `json:"protected"`
			MaxKeep   int    `json:"max_keep"`
			Async     bool   `json:"async"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req)
		if req.Async {
			op, err := m.StartVMBackupOperation(vmUUID, req.StorageID, req.TargetDir, req.Mode, req.Compress, req.Notes, req.Protected, req.MaxKeep, user)
			if err != nil {
				if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		rec, err := m.CreateVMBackupWithOptions(r.Context(), vmUUID, req.StorageID, req.TargetDir, req.Mode, req.Compress, req.Notes, req.Protected, req.MaxKeep, 0, user)
		if err != nil {
			if errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rec)
	})

	// Phase 4: VM Firewall, Cloud-Init & On-Demand PBS
	mux.HandleFunc("GET /api/v1/vms/{id}/firewall", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		m.mu.RLock()
		cfg := m.vms[vmUUID]
		m.mu.RUnlock()
		if cfg == nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		writeJSON(w, http.StatusOK, cfg.Firewall)
	})
	mux.HandleFunc("PUT /api/v1/vms/{id}/firewall", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var fw VMFirewallConfig
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&fw) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if verr := ValidateVMFirewallConfig(fw); verr != nil {
			writeError(w, http.StatusBadRequest, verr.Error())
			return
		}
		m.mu.Lock()
		cfg := m.vms[vmUUID]
		if cfg == nil {
			m.mu.Unlock()
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if lerr := m.checkVMEditAllowedLocked(cfg); lerr != nil {
			m.mu.Unlock()
			writeError(w, http.StatusConflict, lerr.Error())
			return
		}
		cfg.Firewall = fw
		cfg.Generation++
		vmDir, _ := m.resolveVMDirLocked(cfg)
		vmsCopy := cloneVMsMap(m.vms)
		cfgCopy := cloneVMConfig(cfg)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		m.applyVMFirewall(cfgCopy)
		m.appendLog("Information", user, vmUUID, fmt.Sprintf("Updated firewall rules for %q.", cfgCopy.Name))
		writeJSON(w, http.StatusOK, fw)
	})
	mux.HandleFunc("GET /api/v1/vms/{id}/firewall/logs", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"logs": m.ReadVMFirewallLogs(vmUUID)})
	})
	mux.HandleFunc("PUT /api/v1/vms/{id}/cloudinit", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			CloudInit VMCloudInit `json:"cloud_init"`
			Password  string      `json:"password,omitempty"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if verr := ValidateCloudInitConfig(req.CloudInit); verr != nil {
			writeError(w, http.StatusBadRequest, verr.Error())
			return
		}
		m.mu.Lock()
		cfg := m.vms[vmUUID]
		if cfg == nil {
			m.mu.Unlock()
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if lerr := m.checkVMEditAllowedLocked(cfg); lerr != nil {
			m.mu.Unlock()
			writeError(w, http.StatusConflict, lerr.Error())
			return
		}
		if req.Password != "" {
			m.secrets.CloudInitPasswords[vmUUID] = req.Password
			req.CloudInit.PasswordSet = true
		} else if m.secrets.CloudInitPasswords[vmUUID] != "" {
			req.CloudInit.PasswordSet = true
		}
		cfg.Hardware.CloudInit = &req.CloudInit
		cfg.Generation++
		vmDir, _ := m.resolveVMDirLocked(cfg)
		vmsCopy := cloneVMsMap(m.vms)
		secCopy := m.secrets
		cfgCopy := cloneVMConfig(cfg)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.SaveSecrets(secCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		var isoPath string
		_, isoErr := m.runTrackedSync("cloudinit_regen", fmt.Sprintf("Update Cloud-Init (%s)", cfgCopy.Name), "regenerate", cfgCopy.StorageID, "cloudinit", "cloudinit0", "", vmUUID, cfgCopy.Name, user, func(_ string) (string, error) {
			p, e := m.EnsureCloudInitISO(cfgCopy, vmDir)
			if e != nil {
				return "", e
			}
			isoPath = p
			return "Regenerated Cloud-Init ISO", nil
		})
		if isoErr != nil {
			writeError(w, http.StatusInternalServerError, isoErr.Error())
			return
		}
		if isoPath != "" {
			m.runMu.RLock()
			rs := m.running[vmUUID]
			m.runMu.RUnlock()
			if rs != nil && rs.QMP != nil {
				_, _ = rs.QMP.Execute(r.Context(), "change", map[string]any{"device": "drive-cloudinit", "target": isoPath, "arg": "raw"})
			}
		}
		m.appendLog("Information", user, vmUUID, fmt.Sprintf("Updated Cloud-Init configuration for %q.", cfgCopy.Name))
		writeJSON(w, http.StatusOK, map[string]any{"cloud_init": cfgCopy.Hardware.CloudInit, "iso_path": isoPath})
	})
	mux.HandleFunc("GET /api/v1/vms/{id}/cloudinit/preview", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		m.mu.RLock()
		cfg := cloneVMConfig(m.vms[vmUUID])
		vmDir := ""
		var lockErr error
		if cfg != nil {
			lockErr = m.checkVMEditAllowedLocked(cfg)
			vmDir, _ = m.resolveVMDirLocked(cfg)
		}
		m.mu.RUnlock()
		if cfg == nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if lockErr != nil {
			writeError(w, http.StatusConflict, lockErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, m.PreviewCloudInit(cfg, vmDir))
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/cloudinit/regenerate", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		m.mu.RLock()
		cfg := cloneVMConfig(m.vms[vmUUID])
		vmDir := ""
		var lockErr error
		if cfg != nil {
			lockErr = m.checkVMEditAllowedLocked(cfg)
			vmDir, _ = m.resolveVMDirLocked(cfg)
		}
		m.mu.RUnlock()
		if cfg == nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if lockErr != nil {
			writeError(w, http.StatusConflict, lockErr.Error())
			return
		}
		var isoPath string
		_, err = m.runTrackedSync("cloudinit_regen", fmt.Sprintf("Regenerate Cloud-Init ISO (%s)", cfg.Name), "regenerate", cfg.StorageID, "cloudinit", "cloudinit0", "", vmUUID, cfg.Name, user, func(_ string) (string, error) {
			p, e := m.EnsureCloudInitISO(cfg, vmDir)
			if e != nil {
				return "", e
			}
			isoPath = p
			return "Regenerated Cloud-Init ISO", nil
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if isoPath != "" {
			m.runMu.RLock()
			rs := m.running[vmUUID]
			m.runMu.RUnlock()
			if rs != nil && rs.QMP != nil {
				_, _ = rs.QMP.Execute(r.Context(), "change", map[string]any{"device": "drive-cloudinit", "target": isoPath, "arg": "raw"})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"iso_path": isoPath})
	})
	mux.HandleFunc("GET /api/v1/vms/pbs/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, m.GetPBSClientStatus(r.Context()))
	})
	mux.HandleFunc("POST /api/v1/vms/pbs/install", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		st, err := m.InstallPBSClient(r.Context())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("GET /api/v1/vms/pbs/repos", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		m.mu.RLock()
		out := make([]PBSRepository, 0, len(m.pbsRepos))
		for _, r := range m.pbsRepos {
			out = append(out, *r)
		}
		m.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"repos": out})
	})
	mux.HandleFunc("POST /api/v1/vms/pbs/repos", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			Repo       PBSRepository `json:"repo"`
			Secret     string        `json:"secret"`
			EncryptKey string        `json:"encrypt_key"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		created, err := m.AddPBSRepository(req.Repo, req.Secret, req.EncryptKey)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, created)
	})
	mux.HandleFunc("DELETE /api/v1/vms/pbs/repos/{repoId}", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		id := r.PathValue("repoId")
		m.mu.Lock()
		delete(m.pbsRepos, id)
		delete(m.secrets.PBSSecrets, id)
		delete(m.secrets.PBSEncryptKeys, id)
		cp := make(map[string]*PBSRepository, len(m.pbsRepos))
		for k, v := range m.pbsRepos {
			c := *v
			cp[k] = &c
		}
		sec := m.secrets
		m.mu.Unlock()
		_ = m.store.SavePBS(cp)
		_ = m.store.SaveSecrets(sec)
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/pbs/backup", func(w http.ResponseWriter, r *http.Request) {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			RepoID string `json:"repo_id"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := m.BackupVMToPBS(r.Context(), vmUUID, req.RepoID, user); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "backed_up"})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/screendump", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		m.runMu.RLock()
		rs := m.running[vmUUID]
		m.runMu.RUnlock()
		if rs == nil || rs.QMP == nil {
			writeError(w, http.StatusConflict, "VM is not running")
			return
		}
		ppmPath := filepath.Join(m.vmRunDir(vmUUID), "screen.ppm")
		if err := rs.QMP.Screendump(r.Context(), ppmPath); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		data, err := os.ReadFile(ppmPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "image/x-portable-pixmap")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
	mux.HandleFunc("GET /api/v1/vms/{id}/qga/info", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		m.mu.RLock()
		cfg := m.vms[vmUUID]
		configured := cfg != nil && cfg.Options.GuestAgent.Enabled
		m.mu.RUnlock()
		m.runMu.RLock()
		rs := m.running[vmUUID]
		m.runMu.RUnlock()
		if rs == nil {
			writeJSON(w, http.StatusOK, QGAAgentSummary{Configured: configured, VMRunning: false, Connected: false})
			return
		}
		if !configured {
			writeJSON(w, http.StatusOK, QGAAgentSummary{Configured: false, VMRunning: true, Connected: false})
			return
		}
		sum, err := QGAGetFullSummary(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"))
		if err != nil {
			writeJSON(w, http.StatusOK, QGAAgentSummary{Configured: true, VMRunning: true, Connected: false})
			return
		}
		writeJSON(w, http.StatusOK, sum)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/fstrim", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		actor, _, _ := callerIdentity(r)
		if err := QGAFSTrim(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock")); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, "Executed QGA fstrim on guest filesystems.")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/sync-time", func(w http.ResponseWriter, r *http.Request) {
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		if !m.callerCanAccessVM(r, vmUUID) {
			writeError(w, http.StatusForbidden, "access denied")
			return
		}
		actor, _, _ := callerIdentity(r)
		if err := QGASetTime(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock")); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, "Synchronized guest clock via QGA.")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/set-password", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Crypted  bool   `json:"crypted"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if err := QGASetUserPassword(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"), req.Username, req.Password, req.Crypted); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated guest password for user %q via QGA.", req.Username))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/exec", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Path       string   `json:"path"`
			Args       []string `json:"args"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		timeout := time.Duration(req.TimeoutSec) * time.Second
		res, err := QGAExec(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"), req.Path, req.Args, timeout)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Executed QGA command %q (exit=%d).", req.Path, res.ExitCode))
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/file-read", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Path     string `json:"path"`
			MaxBytes int    `json:"max_bytes"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		data, truncated, err := QGAReadFile(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"), req.Path, req.MaxBytes)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Read guest file %q (%d bytes) via QGA.", req.Path, len(data)))
		writeJSON(w, http.StatusOK, map[string]any{"content": string(data), "bytes": len(data), "truncated": truncated})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/qga/file-write", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		var req struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		written, err := QGAWriteFile(r.Context(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"), req.Path, []byte(req.Content))
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Wrote guest file %q (%d bytes) via QGA.", req.Path, written))
		writeJSON(w, http.StatusOK, map[string]any{"bytes": written})
	})
	mux.HandleFunc("GET /api/v1/vms/{id}/console/ws", m.handleVNCWebSocket)
	mux.HandleFunc("GET /api/v1/vms/{id}/serial/ws", m.handleSerialWebSocket)

	// TASK-090: Resource Pools, Templates/Linked Clones, Maintenance GC, Backup Verify, Cloud-Init Snippets & Log Bundles
	mux.HandleFunc("GET /api/v1/vmm/pools", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pools": m.ListPools()})
	})
	mux.HandleFunc("POST /api/v1/vmm/pools", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req VMPool
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		pool, err := m.CreatePool(req, actor)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, pool)
	})
	mux.HandleFunc("PUT /api/v1/vmm/pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req VMPool
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		pool, err := m.UpdatePool(r.PathValue("id"), req, actor)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, pool)
	})
	mux.HandleFunc("DELETE /api/v1/vmm/pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		force := strings.EqualFold(r.URL.Query().Get("force_detach_resources"), "true")
		if err := m.DeletePool(r.PathValue("id"), force, actor); err != nil {
			if errors.Is(err, ErrPoolNotEmpty) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	})
	mux.HandleFunc("POST /api/v1/vmm/pools/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			VMUUID string `json:"vm_uuid"`
			Detach bool   `json:"detach"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		targetPool := r.PathValue("id")
		if req.Detach {
			targetPool = ""
		}
		if err := m.AssignVMToPool(req.VMUUID, targetPool, actor); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrPoolQuotaExceeded) {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/vmm/pools/{id}/action", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			Action          string `json:"action"`
			TargetStorageID string `json:"target_storage_id"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		op, err := m.ExecutePoolAction(r.Context(), r.PathValue("id"), req.Action, req.TargetStorageID, actor)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/template", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		cfg, err := m.ConvertToTemplate(r.Context(), vmUUID, actor)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	})
	mux.HandleFunc("POST /api/v1/vms/{id}/flatten", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "VM not found")
			return
		}
		op, err := m.FlattenVM(vmUUID, actor)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
	})
	mux.HandleFunc("POST /api/v1/vms/maintenance/gc", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			MinAgeHours int  `json:"min_age_hours"`
			DryRun      bool `json:"dry_run"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
		age := time.Duration(req.MinAgeHours) * time.Hour
		rep := m.RunMaintenanceGC(r.Context(), age, req.DryRun, actor)
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("POST /api/v1/vms/backups/verify", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req struct {
			FilePath string `json:"file_path"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req) != nil || strings.TrimSpace(req.FilePath) == "" {
			writeError(w, http.StatusBadRequest, "file_path is required")
			return
		}
		rep := m.VerifyBackupArchive(r.Context(), req.FilePath)
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("GET /api/v1/vms/cloudinit/snippets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"snippets": m.ListCloudInitSnippets()})
	})
	mux.HandleFunc("POST /api/v1/vms/cloudinit/snippets", func(w http.ResponseWriter, r *http.Request) {
		actor, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		var req VMCloudInitSnippet
		if json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		sn, err := m.SaveCloudInitSnippet(req, actor)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, sn)
	})
	mux.HandleFunc("DELETE /api/v1/vms/cloudinit/snippets/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		if err := m.DeleteCloudInitSnippet(r.PathValue("id")); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	})
	mux.HandleFunc("GET /api/v1/vms/operations/{id}/bundle", func(w http.ResponseWriter, r *http.Request) {
		opID := r.PathValue("id")
		bundle, err := m.BuildOperationDiagnosticBundle(opID)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", opID+"-diagnostic-bundle.tar.gz"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundle)
	})

	// Intercept /api/v1/vms/jobs/, /api/v1/vms/operations*, and /api/v1/vms/backup-jobs*
	// before ServeMux to avoid Go 1.22+ wildcard ambiguity with /api/v1/vms/{id}/...
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/v1/vms") {
			user, isAdmin, _ := callerIdentity(r)
			if user == "" {
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			if !isAdmin && !callerAllowedApp(r, runtime.AppVirtualMachineManager) {
				writeError(w, http.StatusForbidden, "insufficient application permissions")
				return
			}
		}
		if r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/vms/jobs/") {
			jobID := strings.TrimPrefix(p, "/api/v1/vms/jobs/")
			if jobID != "" && !strings.Contains(jobID, "/") {
				job, ok := m.GetJob(jobID)
				if !ok {
					writeError(w, http.StatusNotFound, "job not found")
					return
				}
				writeJSON(w, http.StatusOK, job)
				return
			}
		}
		if p == "/api/v1/vms/operations" || strings.HasPrefix(p, "/api/v1/vms/operations/") {
			m.handleOperationsRoute(w, r)
			return
		}
		if p == "/api/v1/vms/backup-jobs" || strings.HasPrefix(p, "/api/v1/vms/backup-jobs/") {
			m.handleBackupJobsRoute(w, r)
			return
		}
		if p == "/api/v1/vms/storage-content/move" && r.Method == http.MethodPost {
			user, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			var req MoveStorageContentRequest
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			op, err := m.StartMoveStorageContent(req, user)
			if err != nil {
				if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		if p == "/api/v1/vms/disks/reassign" && r.Method == http.MethodPost {
			user, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			var req ReassignDiskRequest
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			op, err := m.StartReassignDiskOperation(req, user)
			if err != nil {
				if errors.Is(err, ErrOperationConflict) || errors.Is(err, ErrVMLocked) {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
			return
		}
		if r.Method == http.MethodPut && strings.HasPrefix(p, "/api/v1/vms/datastores/") {
			id := strings.TrimPrefix(p, "/api/v1/vms/datastores/")
			if id != "" && !strings.Contains(id, "/") {
				_, isAdmin, _ := callerIdentity(r)
				if !isAdmin {
					writeError(w, http.StatusForbidden, "administrator access required")
					return
				}
				var req AddDatastoreRequest
				if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
					writeError(w, http.StatusBadRequest, "invalid JSON")
					return
				}
				ds, err := m.UpdateDatastore(r.Context(), id, req)
				if err != nil {
					writeError(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, ds)
				return
			}
		}
		if r.Method == http.MethodPut && strings.HasPrefix(p, "/api/v1/vms/networks/") {
			name := strings.TrimPrefix(p, "/api/v1/vms/networks/")
			if name != "" && !strings.Contains(name, "/") {
				_, isAdmin, _ := callerIdentity(r)
				if !isAdmin {
					writeError(w, http.StatusForbidden, "administrator access required")
					return
				}
				var req CreateBridgeRequest
				if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
					writeError(w, http.StatusBadRequest, "invalid JSON")
					return
				}
				br, err := m.UpdateBridge(name, req)
				if err != nil {
					writeError(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, br)
				return
			}
		}
		if p == "/api/v1/vms/metrics" && r.Method == http.MethodDelete {
			_, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			cleared := m.ClearAllVMMetrics()
			writeJSON(w, http.StatusOK, map[string]any{"status": "cleared", "cleared_vms": cleared})
			return
		}
		if strings.HasPrefix(p, "/api/v1/vms/") && strings.HasSuffix(p, "/metrics") {
			vmSeg := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/vms/"), "/metrics")
			if vmSeg != "" && !strings.Contains(vmSeg, "/") {
				vmUUID, err := m.ResolveVMUUID(vmSeg)
				if err != nil {
					writeError(w, http.StatusNotFound, "VM not found")
					return
				}
				switch r.Method {
				case http.MethodGet:
					if !m.callerCanAccessVM(r, vmUUID) {
						writeError(w, http.StatusForbidden, "access denied")
						return
					}
					resp, err := m.QueryVMMetrics(vmUUID, r.URL.Query().Get("timeframe"))
					if err != nil {
						writeError(w, http.StatusNotFound, err.Error())
						return
					}
					writeJSON(w, http.StatusOK, resp)
					return
				case http.MethodDelete:
					_, isAdmin, _ := callerIdentity(r)
					if !isAdmin {
						writeError(w, http.StatusForbidden, "administrator access required")
						return
					}
					if err := m.ClearVMMetrics(vmUUID); err != nil {
						writeError(w, http.StatusNotFound, err.Error())
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{"status": "cleared"})
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	})

	return svc.RequestIDMiddleware(handler)
}

func (m *Manager) handleOperationsRoute(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/api/v1/vms/operations" && r.Method == http.MethodGet {
		user, isAdmin, groups := callerIdentity(r)
		vmFilter := strings.TrimSpace(r.URL.Query().Get("vm_uuid"))
		if vmFilter == "" {
			vmFilter = strings.TrimSpace(r.URL.Query().Get("vmid"))
		}
		if vmFilter != "" {
			if resolved, err := m.ResolveVMUUID(vmFilter); err == nil {
				vmFilter = resolved
			}
		}
		ops := m.ListOperations(vmFilter)
		if !isAdmin {
			filtered := make([]VMOperation, 0, len(ops))
			m.mu.RLock()
			for _, op := range ops {
				if op.VMUUID != "" {
					if cfg := m.vms[op.VMUUID]; cfg != nil && userHasVMAccess(cfg, user, groups) {
						filtered = append(filtered, op)
					}
				} else if op.Actor != "" && strings.EqualFold(op.Actor, user) {
					filtered = append(filtered, op)
				}
			}
			m.mu.RUnlock()
			ops = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"operations": ops})
		return
	}
	if p == "/api/v1/vms/operations/clear-completed" && r.Method == http.MethodPost {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		removed := m.ClearCompletedOperations()
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
		return
	}
	rest := strings.TrimPrefix(p, "/api/v1/vms/operations/")
	if strings.HasSuffix(rest, "/bundle") && r.Method == http.MethodGet {
		opID := strings.TrimSuffix(rest, "/bundle")
		bundle, err := m.BuildOperationDiagnosticBundle(opID)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", opID+"-diagnostic-bundle.tar.gz"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundle)
		return
	}
	if strings.HasSuffix(rest, "/cancel") && r.Method == http.MethodPost {
		_, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		opID := strings.TrimSuffix(rest, "/cancel")
		if err := m.CancelOperation(opID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled"})
		return
	}
	if rest != "" && !strings.Contains(rest, "/") {
		switch r.Method {
		case http.MethodGet:
			user, isAdmin, groups := callerIdentity(r)
			op, ok := m.GetOperation(rest)
			if !ok {
				writeError(w, http.StatusNotFound, "operation not found")
				return
			}
			if !isAdmin {
				allowed := false
				if op.VMUUID != "" {
					m.mu.RLock()
					if cfg := m.vms[op.VMUUID]; cfg != nil && userHasVMAccess(cfg, user, groups) {
						allowed = true
					}
					m.mu.RUnlock()
				} else if op.Actor != "" && strings.EqualFold(op.Actor, user) {
					allowed = true
				}
				if !allowed {
					writeError(w, http.StatusForbidden, "access denied")
					return
				}
			}
			writeJSON(w, http.StatusOK, op)
			return
		case http.MethodDelete:
			_, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			if err := m.DeleteOperation(rest); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
			return
		}
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (m *Manager) handleBackupJobsRoute(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/api/v1/vms/backup-jobs" {
		switch r.Method {
		case http.MethodGet:
			_, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"jobs": m.ListBackupJobs()})
			return
		case http.MethodPost:
			user, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			var req VMBackupScheduleJob
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			job, err := m.UpsertBackupJob(req, user)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, job)
			return
		}
	}
	rest := strings.TrimPrefix(p, "/api/v1/vms/backup-jobs/")
	if strings.HasSuffix(rest, "/run") && r.Method == http.MethodPost {
		user, isAdmin, _ := callerIdentity(r)
		if !isAdmin {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		jobID := strings.TrimSuffix(rest, "/run")
		op, err := m.RunBackupJobNow(jobID, user)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	if rest != "" && !strings.Contains(rest, "/") {
		switch r.Method {
		case http.MethodPut:
			user, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			var req VMBackupScheduleJob
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			req.ID = rest
			job, err := m.UpsertBackupJob(req, user)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, job)
			return
		case http.MethodDelete:
			user, isAdmin, _ := callerIdentity(r)
			if !isAdmin {
				writeError(w, http.StatusForbidden, "administrator access required")
				return
			}
			if err := m.DeleteBackupJob(rest, user); err != nil {
				writeError(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
			return
		}
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (m *Manager) handlePowerAction(w http.ResponseWriter, r *http.Request, action string) {
	user, isAdmin, groups := callerIdentity(r)
	vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "VM not found")
		return
	}
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	m.mu.RUnlock()
	if cfg == nil {
		writeError(w, http.StatusNotFound, "VM not found")
		return
	}
	if !isAdmin && !userHasVMAccess(cfg, user, groups) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	kind := "vm_" + action
	title := fmt.Sprintf("%s %q", strings.Title(action), cfg.Name)
	op, err := m.runTrackedSync(kind, title, action, "", "vm", vmUUID, "", vmUUID, cfg.Name, user, func(_ string) (string, error) {
		var perr error
		switch action {
		case "start":
			perr = m.StartVM(r.Context(), vmUUID, user)
		case "shutdown":
			perr = m.ShutdownVM(r.Context(), vmUUID, false, user)
		case "stop":
			perr = m.ShutdownVM(r.Context(), vmUUID, true, user)
		case "reboot":
			perr = m.RebootVM(r.Context(), vmUUID, user)
		case "pause":
			perr = m.PauseVM(r.Context(), vmUUID, user)
		case "resume":
			perr = m.ResumeVM(r.Context(), vmUUID, user)
		}
		if perr != nil {
			return "", perr
		}
		return fmt.Sprintf("Executed %s on %q", action, cfg.Name), nil
	})
	if err != nil {
		if errors.Is(err, ErrReservedHostMemoryExceeded) || errors.Is(err, hwclaim.ErrClaimConflict) || errors.Is(err, ErrVMLocked) || errors.Is(err, ErrOperationConflict) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "action": action, "operation": op})
}

func (m *Manager) handleVNCWebSocket(w http.ResponseWriter, r *http.Request) {
	m.bridgeUnixSocketWS(w, r, "vnc.sock", true)
}

func (m *Manager) handleSerialWebSocket(w http.ResponseWriter, r *http.Request) {
	m.bridgeUnixSocketWS(w, r, "serial0.sock", false)
}

func (m *Manager) bridgeUnixSocketWS(w http.ResponseWriter, r *http.Request, sockName string, binaryMode bool) {
	user, isAdmin, groups := callerIdentity(r)
	vmUUID, err := m.ResolveVMUUID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "VM not found")
		return
	}
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	m.mu.RUnlock()
	if cfg == nil {
		writeError(w, http.StatusNotFound, "VM not found")
		return
	}
	if !isAdmin && !userHasVMAccess(cfg, user, groups) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeError(w, http.StatusUpgradeRequired, "WebSocket upgrade required")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing Sec-WebSocket-Key")
		return
	}

	sockPath := filepath.Join(m.vmRunDir(vmUUID), sockName)
	unixConn, err := net.DialTimeout("unix", sockPath, 3*time.Second)
	if err != nil {
		writeError(w, http.StatusConflict, fmt.Sprintf("console socket unavailable: %v", err))
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = unixConn.Close()
		writeError(w, http.StatusInternalServerError, "hijack unsupported")
		return
	}
	clientConn, clientBuf, err := hj.Hijack()
	if err != nil {
		_ = unixConn.Close()
		return
	}

	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n"
	if proto := r.Header.Get("Sec-WebSocket-Protocol"); strings.Contains(proto, "binary") {
		resp += "Sec-WebSocket-Protocol: binary\r\n"
	}
	resp += "\r\n"
	if _, err := io.WriteString(clientConn, resp); err != nil {
		_ = clientConn.Close()
		_ = unixConn.Close()
		return
	}

	var writeMu sync.Mutex
	var closeOnce sync.Once
	closeAll := func() {
		closeOnce.Do(func() {
			_ = clientConn.Close()
			_ = unixConn.Close()
		})
	}
	defer closeAll()

	opcode := byte(0x1)
	if binaryMode {
		opcode = 0x2
	}

	go func() {
		defer closeAll()
		buf := make([]byte, 32*1024)
		for {
			n, rerr := unixConn.Read(buf)
			if n > 0 {
				writeMu.Lock()
				werr := writeWSFrame(clientConn, opcode, buf[:n])
				writeMu.Unlock()
				if werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	for {
		op, payload, rerr := readWSFrame(clientBuf.Reader)
		if rerr != nil || op == 0x8 {
			return
		}
		if op == 0x9 {
			writeMu.Lock()
			_ = writeWSFrame(clientConn, 0xA, payload)
			writeMu.Unlock()
			continue
		}
		if len(payload) > 0 {
			if _, werr := unixConn.Write(payload); werr != nil {
				return
			}
		}
	}
}

func readWSFrame(r *bufio.Reader) (byte, []byte, error) {
	b0, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	op := b0 & 0x0F
	masked := (b1 & 0x80) != 0
	length := uint64(b1 & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 16<<20 {
		return 0, nil, errors.New("ws frame too large")
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return op, payload, nil
}

func writeWSFrame(conn net.Conn, opcode byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := conn.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

type hostPCIDevice struct {
	BDF        string `json:"bdf"`
	Class      string `json:"class"`
	Vendor     string `json:"vendor"`
	Device     string `json:"device"`
	Label      string `json:"label"`
	Driver     string `json:"driver,omitempty"`
	IOMMUGroup string `json:"iommu_group,omitempty"`
}

type hostUSBDevice struct {
	BusPort       string `json:"bus_port"`
	VendorProduct string `json:"vendor_product"`
	Label         string `json:"label"`
}

func listHostPCIDevices(sysRoot string) []hostPCIDevice {
	entries, err := os.ReadDir(filepath.Join(sysRoot, "bus/pci/devices"))
	if err != nil {
		return nil
	}
	lspciMeta := readLspciDeviceMap()
	var out []hostPCIDevice
	for _, ent := range entries {
		bdf := ent.Name()
		devDir := filepath.Join(sysRoot, "bus/pci/devices", bdf)
		cls := readTrimmed(filepath.Join(devDir, "class"))
		vend := readTrimmed(filepath.Join(devDir, "vendor"))
		dev := readTrimmed(filepath.Join(devDir, "device"))
		drv := ""
		if dl, err := os.Readlink(filepath.Join(devDir, "driver")); err == nil {
			drv = filepath.Base(dl)
		}
		grp := readIOMMUGroupForBDF(sysRoot, bdf)
		meta := resolvePCIDeviceMeta(bdf, cls, vend, dev, lspciMeta)
		out = append(out, hostPCIDevice{
			BDF:        bdf,
			Class:      cls,
			Vendor:     vend,
			Device:     dev,
			Label:      meta.Label,
			Driver:     drv,
			IOMMUGroup: grp,
		})
	}
	return out
}

func listHostUSBDevices(sysRoot string) []hostUSBDevice {
	entries, err := os.ReadDir(filepath.Join(sysRoot, "bus/usb/devices"))
	if err != nil {
		return nil
	}
	blockedPrefixes := resolveBlockedUSBPrefixes(sysRoot)
	var out []hostUSBDevice
	for _, ent := range entries {
		name := ent.Name()
		if strings.Contains(name, ":") || strings.HasPrefix(name, "usb") {
			continue
		}
		d := filepath.Join(sysRoot, "bus/usb/devices", name)
		if isBlockedVMUSBDevice(sysRoot, d, blockedPrefixes) {
			continue
		}
		vid := readTrimmed(filepath.Join(d, "idVendor"))
		pid := readTrimmed(filepath.Join(d, "idProduct"))
		if vid == "" || pid == "" {
			continue
		}
		prod := readTrimmed(filepath.Join(d, "product"))
		mfr := readTrimmed(filepath.Join(d, "manufacturer"))
		label := strings.TrimSpace(mfr + " " + prod)
		if label == "" {
			label = fmt.Sprintf("USB %s:%s", vid, pid)
		}
		out = append(out, hostUSBDevice{
			BusPort:       name,
			VendorProduct: vid + ":" + pid,
			Label:         label,
		})
	}
	return out
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
