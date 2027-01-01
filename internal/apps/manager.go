// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/backupprovider"
	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/drivers"
	"github.com/puqcloud/puq-nas/internal/hwclaim"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	appsConfigVaultFile    = "apps-config.json"
	appsInstalledVaultFile = "apps-installed.json"
	DefaultAppsSocket      = "/run/puqnas/sockets/apps.sock"
	DefaultSeedAppsDir     = "/usr/share/puqnas/seed-apps"
)

// PackageSource configures an external HTTPS package repository in App Center Settings.
type PackageSource struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled *bool  `json:"enabled,omitempty"`
}

func isPackageSourceEnabled(src PackageSource) bool {
	return src.Enabled == nil || *src.Enabled
}

// AppsConfig stores Docker engine volume selection and App Center settings in vault.luks.
type AppsConfig struct {
	EngineVolumeID         string            `json:"engine_volume_id,omitempty"`
	EngineVolumeName       string            `json:"engine_volume_name,omitempty"`
	EngineMountPath        string            `json:"engine_mount_path,omitempty"`
	DockerLocationDetached bool              `json:"docker_location_detached,omitempty"`
	DefaultAppsVolumeID    string            `json:"default_apps_volume_id,omitempty"`
	NotifyEmail            bool              `json:"notify_email"`
	NotifyDesktop          bool              `json:"notify_desktop"`
	ShowBetaPackages       bool              `json:"show_beta_packages"`
	DeveloperMode          bool              `json:"developer_mode"`
	AutoUpdateEnabled      bool              `json:"auto_update_enabled"`
	AutoUpdatePolicy       string            `json:"auto_update_policy,omitempty"` // "important" | "all" | "selected"
	PackageAutoUpdate      map[string]string `json:"package_auto_update,omitempty"`
	PackageSources         []PackageSource   `json:"package_sources,omitempty"`
	KnownAppImages         []string          `json:"known_app_images,omitempty"`
	SettingsInitialized    bool              `json:"settings_initialized,omitempty"`
}

// InstalledApp represents an installed PUQ App persisted in vault.luks.
type InstalledApp struct {
	ID              string                       `json:"id"`
	Name            string                       `json:"name"`
	Version         string                       `json:"version"`
	Status          string                       `json:"status"` // "running" | "stopped" | "error"
	Health          string                       `json:"health"` // "ok" | "unhealthy" | "unknown"
	AppToken        string                       `json:"app_token"`
	Manifest        AppManifest                  `json:"manifest"`
	Compose         ComposeDefinition            `json:"compose"`
	Locales         map[string]map[string]string `json:"locales,omitempty"`
	IconData         []byte                       `json:"icon_data,omitempty"`
	IconMediaType    string                       `json:"icon_media_type,omitempty"`
	Icons            map[string]AppIconAsset      `json:"icons,omitempty"`
	Screenshots      []AppIconAsset               `json:"screenshots,omitempty"`
	SlotVolumes        map[string]string            `json:"slot_volumes"`    // slot_id -> volume mount path
	SlotVolumeIDs      map[string]string            `json:"slot_volume_ids"` // slot_id -> volume_id
	SharedFolderMounts map[string]string            `json:"shared_folder_mounts,omitempty"`
	AssignedPorts      map[string]AssignedPort      `json:"assigned_ports,omitempty"`
	AssignedGPUs     []string                     `json:"assigned_gpus,omitempty"`
	HardwareBindings *HardwareBindings            `json:"hardware_bindings,omitempty"`
	RollbackSnapshot *AppRollbackInfo             `json:"rollback_snapshot,omitempty"`
	ConfigValues     map[string]any               `json:"config_values,omitempty"`
	WindowOpenModes  map[string]string            `json:"window_open_modes,omitempty"`
	AutoUpdateMode   string                       `json:"auto_update_mode,omitempty"`
	IdleSleepMinutes *int                         `json:"idle_sleep_minutes,omitempty"`
	SeededWindowIDs  []string                     `json:"seeded_window_ids,omitempty"`
	Source           string                       `json:"source,omitempty"`
	SourceType       string                       `json:"source_type,omitempty"`
	InstalledAt     string                       `json:"installed_at"`
	UpdatedAt       string                       `json:"updated_at"`
	LastError       string                       `json:"last_error,omitempty"`
}

// PublicAppView is the sanitized API representation (never exposes AppToken).
type PublicAppView struct {
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	Version         string                  `json:"version"`
	Category        string                  `json:"category"`
	Developer       string                  `json:"developer"`
	Description     string                  `json:"description"`
	ExecutionMode    string                  `json:"execution_mode"`
	Status           string                  `json:"status"`
	Health           string                  `json:"health"`
	DockerAccess     string                  `json:"docker_access"`
	HasIcon          bool                    `json:"has_icon"`
	IconURL          string                  `json:"icon_url,omitempty"`
	Windows          []WindowSpec            `json:"windows"`
	WindowOpenModes  map[string]string       `json:"window_open_modes,omitempty"`
	AutoUpdateMode   string                  `json:"auto_update_mode,omitempty"`
	IdleSleepMinutes int                     `json:"idle_sleep_minutes"`
	Services         []ServiceContainerView  `json:"services,omitempty"`
	StorageSlots    []StorageSlotSpec       `json:"storage_slots,omitempty"`
	SlotVolumeIDs   map[string]string       `json:"slot_volume_ids,omitempty"`
	AssignedPorts    map[string]AssignedPort `json:"assigned_ports,omitempty"`
	AssignedGPUs     []string                `json:"assigned_gpus,omitempty"`
	HardwareBindings *HardwareBindings       `json:"hardware_bindings,omitempty"`
	HasRollback      bool                    `json:"has_rollback,omitempty"`
	Permissions      []string                `json:"permissions,omitempty"`
	ConfigSchema    []ConfigFieldSpec       `json:"config_schema,omitempty"`
	ConfigValues    map[string]any          `json:"config_values,omitempty"`
	ScreenshotURLs  []string                `json:"screenshot_urls,omitempty"`
	ReleaseNotes    []string                `json:"release_notes,omitempty"`
	Beta            bool                    `json:"beta,omitempty"`
	Source          string                  `json:"source,omitempty"`
	SourceType      string                  `json:"source_type,omitempty"`
	InstalledAt     string                  `json:"installed_at"`
	LastError       string                  `json:"last_error,omitempty"`
	DataMissing     bool                    `json:"data_missing"`
	RepairNeeded    bool                    `json:"repair_needed"`
	RepairReason    string                  `json:"repair_reason,omitempty"`
	StorageBroken   bool                    `json:"storage_broken,omitempty"`
	StorageReadOnly bool                    `json:"storage_read_only,omitempty"`
	StorageError    string                  `json:"storage_error,omitempty"`
}

// SeedAppInfo describes a built-in local app package ready for one-click install.
type SeedAppInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Installed   bool   `json:"installed"`
}

// CatalogAppInfo describes an available package in App Center catalogs (official/beta/community).
type CatalogAppInfo struct {
	ID                       string            `json:"id"`
	Name                     string            `json:"name"`
	Version                  string            `json:"version"`
	Category                 string            `json:"category"`
	Developer                string            `json:"developer"`
	Description              string            `json:"description"`
	Source                   string            `json:"source"`
	SourceType               string            `json:"source_type,omitempty"`
	RepositoryChannel        string            `json:"repository_channel,omitempty"`
	Beta                     bool              `json:"beta"`
	ImportantUpdate          bool              `json:"important_update,omitempty"`
	ReleaseNotes             []string          `json:"release_notes,omitempty"`
	HasIcon                  bool              `json:"has_icon"`
	IconURL                  string            `json:"icon_url,omitempty"`
	Installed                bool              `json:"installed"`
	InstalledVersion         string            `json:"installed_version,omitempty"`
	UpdateAvailable          bool              `json:"update_available"`
	ImportantUpdateAvailable bool              `json:"important_update_available,omitempty"`
	DockerAccess             string            `json:"docker_access"`
	Windows                  []WindowSpec      `json:"windows"`
	StorageSlots             []StorageSlotSpec `json:"storage_slots,omitempty"`
	Ports                    []PortSpec        `json:"ports,omitempty"`
	ConfigSchema             []ConfigFieldSpec `json:"config_schema,omitempty"`
	ScreenshotURLs           []string          `json:"screenshot_urls,omitempty"`
	License                  *LicenseSpec      `json:"license,omitempty"`
	EULASHA256               string            `json:"eula_sha256,omitempty"`
	LicenseAccepted          bool              `json:"license_accepted,omitempty"`
}

// InstallRequest configures installation of a catalog, seed, or uploaded .puqapp.
type InstallRequest struct {
	CatalogID       string            `json:"catalog_id,omitempty"`
	SeedID          string            `json:"seed_id,omitempty"`
	SlotVolumeIDs   map[string]string `json:"slot_volume_ids,omitempty"`
	Ports           map[string]int    `json:"ports,omitempty"`
	AssignedGPUs    []string          `json:"assigned_gpus,omitempty"`
	ConfigValues    map[string]any    `json:"config_values,omitempty"`
	WindowOpenModes map[string]string `json:"window_open_modes,omitempty"`
	RunAfterInstall *bool             `json:"run_after_install,omitempty"`
	ConfirmPassword string            `json:"confirm_password,omitempty"`
	AcceptEULA      bool              `json:"accept_eula,omitempty"`
	ClientIP        string            `json:"-"`
}

type activeAppRuntime struct {
	hostAPI     *HostAPIServer
	dockerProxy *docker.SocketProxy
}

// Manager coordinates Stage 2 dockerd, installed PUQ Apps, runtime UDS servers, and vault persistence.
type Manager struct {
	mu           sync.RWMutex
	daemon       *docker.DaemonManager
	engine       *docker.EngineClient
	systemClient *runtime.SystemClient
	storageHTTP  *http.Client
	gatewayHTTP  *http.Client
	vmHTTP       *http.Client
	appsSelfHTTP *http.Client
	storageSock  string
	backupProvMu sync.Mutex
	backupProv   *backupprovider.Service
	runBaseDir   string
	seedDir      string
	appLogDir    string
	appLogMu     sync.Mutex
	shuttingDown atomic.Bool

	cfg           AppsConfig
	installed     map[string]*InstalledApp
	storageLedger map[string]*AppStorageLedgerEntry
	runtimes      map[string]*activeAppRuntime
	userInstances map[string]*userInstanceRuntime
	instLockMu    sync.Mutex
	instLocks     map[string]*sync.Mutex
	opsMu              sync.RWMutex
	ops                map[string]AppOperationProgress
	opsLastEmit        map[string]time.Time
	opCancels          map[string]context.CancelFunc
	catalogMu          sync.RWMutex
	catalogHTTP        *http.Client
	officialCatalogURL string
	devCatalogURL      string
	catalogCache           map[string]cachedCatalogSource
	catalogIconCache       map[string]AppIconAsset
	catalogScreenshotCache map[string]AppIconAsset
	trayCacheMu        sync.RWMutex
	trayCache          map[string]cachedTrayEntry
	licenseMu          sync.Mutex
	hwClaims           *hwclaim.Broker
	reaperStop         chan struct{}

	cmMu             sync.RWMutex
	cmLoaded         bool
	cmProjects       map[string]*CMProject
	cmRegistries     []CMRegistry
	cmVDisks         map[string]*CMQuotaVolume
	cmStorages       map[string]*CMStoragePool
	cmStorageSecrets map[string]string
	cmBackupJobs     map[string]*CMBackupJob
	cmSettings       CMSettings
	cmLogs           []CMLogEntry

	cmOpsMu      sync.RWMutex
	cmOps        map[string]*cmOperationState
	cmSlotCond   *sync.Cond
	cmQueueSeq   atomic.Uint64
	cmDiskSem    chan struct{}
	cmCtlSem     chan struct{}
	cmBackupMu   sync.Mutex
	cmSchedOnce  sync.Once

	cmStatsCacheMu sync.Mutex
	cmStatsCache   map[string]cachedCMStats

	cmInspectMu    sync.Mutex
	cmInspectCache map[string]cachedCMInspect

	cmOverviewMu       sync.Mutex
	cmOverviewCache    map[string]any
	cmOverviewAt       time.Time
	cmOverviewInflight bool
	cmOverviewWait     chan struct{}

	autostartActive atomic.Bool
	autostartDone   atomic.Int64
	autostartTotal  atomic.Int64

	cmMigrateMu    sync.Mutex
	cmMigrateState CMServiceMigrationStatus
	cmMigrateBusy  bool
}

// BackupProviderService returns the shared Backup Provider API v1 service for host.sock.
func (m *Manager) BackupProviderService() *backupprovider.Service {
	m.backupProvMu.Lock()
	defer m.backupProvMu.Unlock()
	if m.backupProv == nil {
		var sysHTTP *http.Client
		if m.systemClient != nil {
			sysHTTP = svc.NewUnixHTTPClient(runtime.DefaultSystemSocket, 30*time.Second)
		}
		storHTTP := m.storageHTTP
		if m.storageSock != "" {
			storHTTP = svc.NewUnixHTTPClient(m.storageSock, 120*time.Second)
		}
		m.backupProv = backupprovider.NewService(backupprovider.ServiceConfig{
			SystemClient:  sysHTTP,
			StorageClient: storHTTP,
			VMClient:      svc.NewUnixHTTPClient("/run/puqnas/sockets/vm.sock", 300*time.Second),
			AppsClient:    svc.NewUnixHTTPClient(DefaultAppsSocket, 300*time.Second),
		})
	}
	return m.backupProv
}
func (m *Manager) InvalidateCMCaches() {
	m.cmOverviewMu.Lock()
	m.cmOverviewAt = time.Time{}
	m.cmOverviewMu.Unlock()

	m.cmInspectMu.Lock()
	m.cmInspectCache = nil
	m.cmInspectMu.Unlock()
}

// NewManager creates an apps Manager.
func NewManager(systemSock, storageSock, gatewaySock, runBaseDir, seedDir string) *Manager {
	if runBaseDir == "" {
		runBaseDir = DefaultAppsRunDir
	}
	if seedDir == "" {
		seedDir = DefaultSeedAppsDir
	}
	appLogDir := "/var/log/puqnas/apps"
	if runBaseDir != DefaultAppsRunDir {
		appLogDir = filepath.Join(runBaseDir, "logs")
	}
	var sysClient *runtime.SystemClient
	if systemSock != "" {
		sysClient = runtime.NewSystemClient(systemSock)
	}
	var storClient *http.Client
	if storageSock != "" {
		storClient = svc.NewUnixHTTPClient(storageSock, 15*time.Second)
	}
	var gwClient *http.Client
	if gatewaySock != "" {
		gwClient = svc.NewUnixHTTPClient(gatewaySock, 3*time.Second)
	}
	vmClient := svc.NewUnixHTTPClient("/run/puqnas/sockets/vm.sock", 60*time.Second)
	appsSelfClient := svc.NewUnixHTTPClient(DefaultAppsSocket, 60*time.Second)
	dm := docker.NewDaemonManager()
	return &Manager{
		daemon:       dm,
		engine:       docker.NewEngineClient(dm.SocketPath()),
		systemClient: sysClient,
		storageHTTP:  storClient,
		storageSock:  storageSock,
		gatewayHTTP:  gwClient,
		vmHTTP:       vmClient,
		appsSelfHTTP: appsSelfClient,
		runBaseDir:   runBaseDir,
		seedDir:      seedDir,
		appLogDir:    appLogDir,
		installed:     make(map[string]*InstalledApp),
		storageLedger: make(map[string]*AppStorageLedgerEntry),
		runtimes:      make(map[string]*activeAppRuntime),
		userInstances: make(map[string]*userInstanceRuntime),
		instLocks:     make(map[string]*sync.Mutex),
		ops:                    make(map[string]AppOperationProgress),
		opsLastEmit:            make(map[string]time.Time),
		opCancels:              make(map[string]context.CancelFunc),
		catalogCache:           make(map[string]cachedCatalogSource),
		catalogIconCache:       make(map[string]AppIconAsset),
		catalogScreenshotCache: make(map[string]AppIconAsset),
		trayCache:        make(map[string]cachedTrayEntry),
	}
}

// Bootstrap loads persisted vault config/apps, reconciles Docker Engine with Storage Locations, and starts apps.
func (m *Manager) Bootstrap(ctx context.Context) error {
	m.loadFromVault()
	m.mu.RLock()
	existingApps := make([]*InstalledApp, 0, len(m.installed))
	for _, app := range m.installed {
		existingApps = append(existingApps, app)
	}
	m.mu.RUnlock()
	for _, app := range existingApps {
		m.ensureAppEndpointPermsSeeded(app)
		m.recordKnownAppImages(app)
	}

	locs, locErr := m.FetchStorageLocations(ctx)
	if locErr == nil {
		for _, role := range locs.Roles {
			if role.Role == storage.RoleDockerEngine {
				if role.VolumeID != "" && role.MountPath != "" && role.Status != "locked" && role.Status != "missing" {
					m.mu.Lock()
					changed := m.cfg.EngineVolumeID != role.VolumeID ||
						m.cfg.EngineVolumeName != role.VolumeName ||
						m.cfg.EngineMountPath != role.MountPath ||
						m.cfg.DockerLocationDetached
					m.cfg.EngineVolumeID = role.VolumeID
					m.cfg.EngineVolumeName = role.VolumeName
					m.cfg.EngineMountPath = role.MountPath
					m.cfg.DockerLocationDetached = false
					m.mu.Unlock()
					if changed {
						m.saveConfigToVault()
					}
				} else if role.VolumeID == "" && m.cfg.DockerLocationDetached {
					return nil
				}
				break
			}
		}
	}

	m.mu.RLock()
	detached := m.cfg.DockerLocationDetached
	vid := m.cfg.EngineVolumeID
	vname := m.cfg.EngineVolumeName
	mpath := m.cfg.EngineMountPath
	m.mu.RUnlock()

	if detached {
		return nil
	}

	if mpath == "" {
		vol, err := m.pickDefaultVolume(ctx)
		if err != nil {
			return err
		}
		if vol.MountPath == "" {
			return errors.New("no mounted storage volume available for Docker engine")
		}
		m.mu.Lock()
		m.cfg.EngineVolumeID = vol.VolumeID
		m.cfg.EngineVolumeName = vol.Name
		m.cfg.EngineMountPath = vol.MountPath
		m.mu.Unlock()
		m.saveConfigToVault()
		vid, vname, mpath = vol.VolumeID, vol.Name, vol.MountPath
		_ = m.registerDockerEngineLocation(ctx, vid)
	} else if locErr == nil {
		roleAssigned := false
		for _, role := range locs.Roles {
			if role.Role == storage.RoleDockerEngine && role.VolumeID != "" {
				roleAssigned = true
				break
			}
		}
		if !roleAssigned && vid != "" {
			_ = m.registerDockerEngineLocation(ctx, vid)
		}
	}

	if mpath == "" {
		return errors.New("no mounted storage volume available for Docker engine")
	}
	m.MountAllQuotaVolumes(ctx)
	m.prepareRuntimeBindFilesBeforeDocker(mpath)
	if err := m.daemon.EnsureRunning(ctx, vid, vname, mpath); err != nil {
		st := m.daemon.Status(context.Background()).State
		if st == "error" {
			log.Printf("puqnas-apps: dockerd startup failed: %v", err)
			m.appendAppLog("app-center", "ERROR", "Docker engine startup failed on volume %s: %v", vname, err)
		} else {
			log.Printf("puqnas-apps: dockerd startup deferred (%s): %v", st, err)
		}
		return err
	}
	m.appendAppLog("app-center", "INFO", "Docker engine started on volume %s (%s)", vname, mpath)
	autostartCands := m.daemon.ConsumePendingAutostart()
	if m.daemon.ConsumeNetworkDBRecovered() {
		m.cleanupAppContainersForNetworkRecovery(ctx)
		go m.reconcileUserProjectsAfterNetworkRecovery()
	}
	m.reconcileInstalled(ctx)
	m.restoreAutostartContainersAsync(autostartCands)
	go m.healDanglingProjectNetworks()
	m.startIdleReaper()
	return nil
}

// AutostartProgress reports whether initial Docker container autostart is in progress and its done/total counts.
func (m *Manager) AutostartProgress() (active bool, done, total int64) {
	return m.autostartActive.Load(), m.autostartDone.Load(), m.autostartTotal.Load()
}

// AreDockerPrerequisitesReady checks storage startup status and Btrfs mount readiness before starting Docker Engine.
func (m *Manager) AreDockerPrerequisitesReady(ctx context.Context) (ready bool, detachedOrNoStorage bool, waitReason string) {
	m.loadFromVault()

	m.mu.RLock()
	detached := m.cfg.DockerLocationDetached
	mpath := m.cfg.EngineMountPath
	m.mu.RUnlock()
	if detached {
		return false, true, ""
	}

	storageInitializing := false
	if m.storageHTTP != nil {
		sCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		req, err := http.NewRequestWithContext(sCtx, http.MethodGet, "http://unix/internal/v1/storage/startup-status", nil)
		if err == nil {
			res, rerr := m.storageHTTP.Do(req)
			if rerr == nil {
				var st struct {
					Initializing bool   `json:"initializing"`
					Phase        string `json:"phase"`
				}
				if json.NewDecoder(io.LimitReader(res.Body, 8*1024)).Decode(&st) == nil {
					storageInitializing = st.Initializing
				}
				_ = res.Body.Close()
			} else {
				storageInitializing = true
			}
		}
		cancel()
	}
	if storageInitializing {
		return false, false, "Waiting for encrypted storage pools to mount before starting Docker Engine..."
	}

	locs, locErr := m.FetchStorageLocations(ctx)
	if locErr != nil {
		return false, false, "Waiting for storage locations to become available for Docker Engine..."
	}

	for _, role := range locs.Roles {
		if role.Role == storage.RoleDockerEngine {
			if role.VolumeID != "" && role.MountPath != "" && role.Status != "locked" && role.Status != "missing" {
				mpath = role.MountPath
			}
			break
		}
	}

	if mpath == "" {
		hasEligibleMounted := false
		for _, v := range locs.Volumes {
			if v.Mounted && v.Eligible && v.MountPath != "" {
				hasEligibleMounted = true
				mpath = v.MountPath
				break
			}
		}
		if !hasEligibleMounted {
			return false, true, ""
		}
	}

	if !isMountedBtrfsPath(mpath) {
		return false, false, "Waiting for Docker volume mount..."
	}
	if _, err := os.Stat("/proc/sys/net/ipv4/ip_forward"); err != nil {
		return false, false, "Waiting for network stack before starting Docker Engine..."
	}
	return true, false, ""
}

func isMountedBtrfsPath(mountPath string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(mountPath))
	if cleaned == "" || cleaned == "." {
		return false
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && filepath.Clean(fields[1]) == cleaned && fields[2] == "btrfs" {
			return true
		}
	}
	return false
}

func (m *Manager) restoreAutostartContainersAsync(cands []docker.AutostartContainerCandidate) {
	if m == nil || m.engine == nil || len(cands) == 0 {
		return
	}
	var userCands []docker.AutostartContainerCandidate
	for _, c := range cands {
		if !c.IsAppScope {
			userCands = append(userCands, c)
		}
	}
	if len(userCands) == 0 {
		return
	}
	m.autostartDone.Store(0)
	m.autostartTotal.Store(int64(len(userCands)))
	m.autostartActive.Store(true)
	go func() {
		defer m.autostartActive.Store(false)
		const workers = 3
		ch := make(chan docker.AutostartContainerCandidate)
		var wg sync.WaitGroup
		var startedCount int64
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for cand := range ch {
					if m.IsShuttingDown() {
						return
					}
					sCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
					err := m.engine.StartContainer(sCtx, cand.ID)
					cancel()
					if err != nil && !strings.Contains(strings.ToLower(err.Error()), "already started") && !strings.Contains(err.Error(), "304") {
						log.Printf("puqnas-apps: background autostart container %s (%s): %v", cand.Name, cand.ID[:min(12, len(cand.ID))], err)
					}
					n := atomic.AddInt64(&startedCount, 1)
					m.autostartDone.Store(n)
					if n%3 == 0 {
						m.InvalidateCMCaches()
						m.PublishEvent("cm.changed", map[string]string{"action": "autostart_progress"})
					}
				}
			}()
		}
		for _, cand := range userCands {
			if m.IsShuttingDown() {
				break
			}
			ch <- cand
		}
		close(ch)
		wg.Wait()
		m.InvalidateCMCaches()
		m.PublishEvent("cm.changed", map[string]string{"action": "autostart_completed"})
	}()
}

func (m *Manager) prepareRuntimeBindFilesBeforeDocker(mountPath string) {
	tz := strings.TrimSpace(m.loadRegionalOptions().Timezone)
	if tz == "" {
		tz = "UTC"
	}
	ensureHostTimezoneFilesForTZ(tz)
	caPEMs := m.loadTrustedCAPEMs()

	m.mu.RLock()
	appsSnap := make([]*InstalledApp, 0, len(m.installed))
	for _, app := range m.installed {
		if app != nil {
			cp := *app
			appsSnap = append(appsSnap, &cp)
		}
	}
	m.mu.RUnlock()

	for _, app := range appsSnap {
		_, _ = PrepareRuntimePaths(m.runBaseDir, app.ID, app.AppToken, caPEMs, tz, app.Locales)
	}

	// Also pre-create runtime bind sources referenced in Docker container hostconfig.json
	// (including per-user-instance /run/puqnas/apps/<appID>/users/<slug>/* files) so dockerd
	// auto-restart on boot never turns missing bind targets into directories.
	if strings.TrimSpace(mountPath) == "" || strings.TrimSpace(m.runBaseDir) == "" {
		return
	}
	containersDir := filepath.Join(mountPath, "@puq-docker", "data-root", "containers")
	entries, err := os.ReadDir(containersDir)
	if err != nil {
		return
	}
	ltData, ltErr := os.ReadFile("/etc/localtime")
	if ltErr != nil || len(ltData) == 0 {
		ltData = []byte("TZif2\n")
	}
	var caBuf bytes.Buffer
	if sysCA, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt"); err == nil {
		caBuf.Write(sysCA)
		if !bytes.HasSuffix(sysCA, []byte("\n")) {
			caBuf.WriteByte('\n')
		}
	}
	for _, pemStr := range caPEMs {
		pemStr = strings.TrimSpace(pemStr)
		if pemStr != "" {
			caBuf.WriteString(pemStr)
			caBuf.WriteByte('\n')
		}
	}
	if caBuf.Len() == 0 {
		caBuf.WriteString("# empty CA bundle\n")
	}
	runPrefix := filepath.Clean(m.runBaseDir) + string(filepath.Separator)

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		hcRaw, rerr := os.ReadFile(filepath.Join(containersDir, ent.Name(), "hostconfig.json"))
		if rerr != nil {
			continue
		}
		var hc struct {
			Binds []string `json:"Binds"`
		}
		if json.Unmarshal(hcRaw, &hc) != nil {
			continue
		}
		for _, bind := range hc.Binds {
			parts := strings.Split(bind, ":")
			if len(parts) < 2 {
				continue
			}
			src := filepath.Clean(strings.TrimSpace(parts[0]))
			dst := filepath.Clean(strings.TrimSpace(parts[1]))
			if !strings.HasPrefix(src, runPrefix) {
				continue
			}
			if dst == "/run/puq" {
				_ = os.MkdirAll(src, 0o755)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
				continue
			}
			switch filepath.Base(src) {
			case "localtime":
				_ = writeFileAtomic(src, ltData, 0o644)
			case "timezone":
				_ = writeFileAtomic(src, []byte(tz+"\n"), 0o644)
			case "ca-certificates.crt":
				_ = writeFileAtomic(src, caBuf.Bytes(), 0o644)
			}
		}
	}
}

func (m *Manager) reconcileUserProjectsAfterNetworkRecovery() {
	m.ensureCMLoaded()
	if m.engine == nil {
		return
	}
	m.cmMu.RLock()
	projs := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projs = append(projs, *p)
	}
	m.cmMu.RUnlock()
	if len(projs) == 0 {
		return
	}
	rows, err := m.engine.ListContainers(context.Background(), true, "")
	if err != nil {
		return
	}
	hasContainers := make(map[string]bool)
	for _, r := range rows {
		if isAppScopedLabels(r.Labels) {
			continue
		}
		if cp := strings.ToLower(strings.TrimSpace(r.Labels["com.docker.compose.project"])); cp != "" {
			hasContainers[cp] = true
		}
		if pn := strings.ToLower(strings.TrimSpace(r.Labels["puqnas.project"])); pn != "" {
			hasContainers[pn] = true
		}
	}
	for _, p := range projs {
		slug := composeProjectName(p.Name)
		if !hasContainers[strings.ToLower(slug)] && !hasContainers[strings.ToLower(p.Name)] {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		_ = m.engine.ComposeStream(ctx, slug, p.ComposeFile, p.EnvFile, nil, nil, "up", "-d", "--force-recreate", "--remove-orphans", "--pull=missing")
		cancel()
	}
	m.InvalidateCMCaches()
}

func (m *Manager) cleanupAppContainersForNetworkRecovery(ctx context.Context) {
	if m.engine == nil {
		return
	}
	rows, err := m.engine.ListContainers(ctx, true, "puqnas.scope=app")
	if err != nil {
		return
	}
	for _, r := range rows {
		_ = m.engine.RemoveContainer(ctx, r.ID, true)
	}
}

func (m *Manager) healDanglingProjectNetworks() {
	m.ensureCMLoaded()
	if m.engine == nil {
		return
	}
	nets, err := m.engine.ListNetworks(context.Background())
	if err != nil {
		return
	}
	validNetIDs := make(map[string]bool, len(nets))
	for _, n := range nets {
		if n.ID != "" {
			validNetIDs[n.ID] = true
		}
	}
	rows, err := m.engine.ListContainers(context.Background(), true, "")
	if err != nil {
		return
	}
	affected := make(map[string]bool)
	for _, r := range rows {
		if isAppScopedLabels(r.Labels) {
			continue
		}
		dangling := false
		for _, ep := range r.NetworkSettings.Networks {
			if ep.NetworkID != "" && !validNetIDs[ep.NetworkID] {
				dangling = true
				break
			}
		}
		if !dangling {
			continue
		}
		if cp := strings.ToLower(strings.TrimSpace(r.Labels["com.docker.compose.project"])); cp != "" {
			affected[cp] = true
		}
		if pn := strings.ToLower(strings.TrimSpace(r.Labels["puqnas.project"])); pn != "" {
			affected[pn] = true
		}
	}
	if len(affected) == 0 {
		return
	}

	m.cmMu.RLock()
	projs := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projs = append(projs, *p)
	}
	m.cmMu.RUnlock()

	for _, p := range projs {
		slug := composeProjectName(p.Name)
		if !affected[strings.ToLower(slug)] && !affected[strings.ToLower(p.Name)] {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		_ = m.engine.ComposeDown(ctx, slug, p.ComposeFile, false)
		_ = m.engine.ComposeStream(ctx, slug, p.ComposeFile, p.EnvFile, nil, nil, "up", "-d", "--force-recreate", "--remove-orphans", "--pull=missing")
		cancel()
	}
	m.InvalidateCMCaches()
}

// QuiesceVolume stops only apps, user projects, and quota volumes backed by volumeID,
// falling back to full QuiesceEngine when volumeID is empty or hosts the Docker Engine itself.
func (m *Manager) QuiesceVolume(ctx context.Context, volumeID string, detached bool) error {
	volID := strings.TrimSpace(volumeID)
	m.mu.RLock()
	engineVolID := m.cfg.EngineVolumeID
	engineMount := m.cfg.EngineMountPath
	m.mu.RUnlock()

	if volID == "" || volID == engineVolID || (engineMount != "" && storage.ExtractManagedVolumeID(engineMount) == volID) {
		if err := m.QuiesceEngine(ctx); err != nil {
			return err
		}
		if detached && volID != "" {
			m.mu.Lock()
			m.cfg.DockerLocationDetached = true
			m.cfg.EngineVolumeID = ""
			m.cfg.EngineVolumeName = ""
			m.cfg.EngineMountPath = ""
			m.mu.Unlock()
			m.saveConfigToVault()
			m.PublishEvent("apps.changed", map[string]string{"action": "engine_detached"})
		}
		return nil
	}

	prefix := filepath.Join("/mnt/volumes", volID)
	matchesVol := func(p string) bool {
		clean := filepath.Clean(strings.TrimSpace(p))
		return clean == prefix || strings.HasPrefix(clean, prefix+"/")
	}

	// 1. Stop installed PUQ Apps whose slot volumes reside on volumeID.
	m.mu.RLock()
	var appIDs []string
	for id, app := range m.installed {
		if app == nil || app.Status != "running" {
			continue
		}
		hit := false
		for _, sv := range app.SlotVolumeIDs {
			if sv == volID {
				hit = true
				break
			}
		}
		if !hit {
			for _, hp := range app.SlotVolumes {
				if matchesVol(hp) {
					hit = true
					break
				}
			}
		}
		if hit {
			appIDs = append(appIDs, id)
		}
	}
	m.mu.RUnlock()
	for _, id := range appIDs {
		_, _ = m.StopApp(ctx, id)
	}

	// 2. Stop Container Manager projects backed by volumeID.
	m.ensureCMLoaded()
	m.cmMu.RLock()
	var projs []CMProject
	for _, p := range m.cmProjects {
		if p == nil {
			continue
		}
		if p.VolumeID == volID || matchesVol(p.Path) {
			projs = append(projs, *p)
		}
	}
	var vdisks []CMQuotaVolume
	for _, v := range m.cmVDisks {
		if v == nil {
			continue
		}
		if v.VolumeID == volID || matchesVol(v.ImagePath) {
			vdisks = append(vdisks, *v)
		}
	}
	m.cmMu.RUnlock()

	if m.engine != nil {
		for _, p := range projs {
			if _, err := os.Stat(p.ComposeFile); err == nil {
				_ = m.engine.ComposeStop(ctx, composeProjectName(p.Name), p.ComposeFile)
			}
		}
	}
	for _, v := range vdisks {
		if isMountPointActive(v.MountPoint) {
			_ = exec.CommandContext(ctx, "umount", "-l", v.MountPoint).Run()
		}
	}
	m.InvalidateCMCaches()
	m.PublishEvent("apps.changed", map[string]string{"action": "volume_quiesced", "volume_id": volID})
	return nil
}

// QuiesceEngine stops all running app stacks and stops dockerd so @puq-docker can be migrated or detached.
func (m *Manager) QuiesceEngine(ctx context.Context) error {
	m.StopAllUserProjects(ctx)
	m.mu.RLock()
	ids := make([]string, 0, len(m.installed))
	for id, app := range m.installed {
		if app.Status == "running" || (app.Status == "error" && strings.Contains(app.LastError, "network ") && strings.Contains(app.LastError, " not found")) {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range ids {
		m.StopAllUserInstances(ctx, id, false)
		paths := m.RuntimePathsFor(id)
		if _, err := os.Stat(paths.ComposeFile); err == nil {
			_ = m.engine.ComposeStop(ctx, "puqapp-"+id, paths.ComposeFile)
		}
		m.stopAppRuntime(ctx, id)
	}
	m.UnmountAllQuotaVolumes(ctx)
	return m.daemon.Stop(ctx)
}

// ReconcileEngineFromLocations applies a Storage Locations update for docker_engine.
func (m *Manager) ReconcileEngineFromLocations(ctx context.Context, volumeID string, detached bool) error {
	if detached || strings.TrimSpace(volumeID) == "" {
		if err := m.QuiesceEngine(ctx); err != nil {
			return err
		}
		m.mu.Lock()
		m.cfg.DockerLocationDetached = true
		m.cfg.EngineVolumeID = ""
		m.cfg.EngineVolumeName = ""
		m.cfg.EngineMountPath = ""
		m.mu.Unlock()
		m.saveConfigToVault()
		m.PublishEvent("apps.changed", map[string]string{"action": "engine_detached"})
		return nil
	}

	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return err
	}
	m.reconcileStaleDefaultAppsVolume(locs)
	var chosen *storage.StorageLocationVolumeView
	for i := range locs.Volumes {
		if locs.Volumes[i].VolumeID == volumeID {
			chosen = &locs.Volumes[i]
			break
		}
	}
	if chosen == nil || !chosen.Mounted || chosen.MountPath == "" {
		return fmt.Errorf("docker engine volume %q is not mounted", volumeID)
	}
	m.mu.Lock()
	m.cfg.DockerLocationDetached = false
	m.cfg.EngineVolumeID = chosen.VolumeID
	m.cfg.EngineVolumeName = chosen.Name
	m.cfg.EngineMountPath = chosen.MountPath
	m.mu.Unlock()
	m.saveConfigToVault()

	m.MountAllQuotaVolumes(ctx)
	m.prepareRuntimeBindFilesBeforeDocker(chosen.MountPath)
	if err := m.daemon.EnsureRunning(ctx, chosen.VolumeID, chosen.Name, chosen.MountPath); err != nil {
		m.appendAppLog("app-center", "ERROR", "Docker engine reconcile failed on volume %s: %v", chosen.Name, err)
		return err
	}
	m.appendAppLog("app-center", "INFO", "Docker engine reconciled on volume %s (%s)", chosen.Name, chosen.MountPath)
	autostartCands := m.daemon.ConsumePendingAutostart()
	m.reconcileInstalled(ctx)
	m.restoreAutostartContainersAsync(autostartCands)
	m.PublishEvent("apps.changed", map[string]string{"action": "engine_reconciled"})
	return nil
}

func (m *Manager) registerDockerEngineLocation(ctx context.Context, volumeID string) error {
	if m.storageHTTP == nil || strings.TrimSpace(volumeID) == "" {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"volume_id": volumeID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://unix/internal/v1/storage/locations/"+storage.RoleDockerEngine, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.storageHTTP.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	return nil
}

// IsShuttingDown reports whether Shutdown has been initiated.
func (m *Manager) IsShuttingDown() bool {
	return m != nil && m.shuttingDown.Load()
}

// EngineStatus returns the current Docker Engine status without blocking.
func (m *Manager) EngineStatus(ctx context.Context) docker.EngineStatus {
	return m.daemon.Status(ctx)
}

// Shutdown stops per-app UDS listeners and gracefully stops dockerd/containerd.
func (m *Manager) Shutdown(ctx context.Context) {
	m.shuttingDown.Store(true)
	m.stopIdleReaper()
	m.mu.Lock()
	rts := m.runtimes
	m.runtimes = make(map[string]*activeAppRuntime)
	uInsts := m.userInstances
	m.userInstances = make(map[string]*userInstanceRuntime)
	m.mu.Unlock()

	for _, u := range uInsts {
		if u.hostAPI != nil {
			_ = u.hostAPI.Stop(ctx)
		}
	}

	for _, rt := range rts {
		if rt.hostAPI != nil {
			_ = rt.hostAPI.Stop(ctx)
		}
		if rt.dockerProxy != nil {
			_ = rt.dockerProxy.Stop(ctx)
		}
	}
	_ = m.daemon.Stop(ctx)
	m.UnmountAllQuotaVolumes(ctx)
}

// reconcileStaleDefaultAppsVolume clears DefaultAppsVolumeID if active mounted
// storage volumes exist and none of the known volumes match the saved ID
// (for example after the previously selected volume was deleted).
func (m *Manager) reconcileStaleDefaultAppsVolume(locs storage.StorageLocationsOverview) {
	if len(locs.Volumes) == 0 {
		return
	}
	hasMounted := false
	found := false
	m.mu.RLock()
	prefVolID := strings.TrimSpace(m.cfg.DefaultAppsVolumeID)
	m.mu.RUnlock()
	if prefVolID == "" {
		return
	}
	for _, v := range locs.Volumes {
		if v.Mounted {
			hasMounted = true
		}
		if v.VolumeID == prefVolID {
			found = true
		}
	}
	if !hasMounted || found {
		return
	}
	m.mu.Lock()
	if strings.TrimSpace(m.cfg.DefaultAppsVolumeID) == prefVolID {
		m.cfg.DefaultAppsVolumeID = ""
		m.mu.Unlock()
		m.saveConfigToVault()
		return
	}
	m.mu.Unlock()
}

// EngineOverview returns Docker Engine status, configured volume, and eligible volumes.
func (m *Manager) EngineOverview(ctx context.Context) map[string]any {
	st := m.daemon.Status(ctx)
	locs, _ := m.FetchStorageLocations(ctx)
	m.reconcileStaleDefaultAppsVolume(locs)
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return map[string]any{
		"engine":  st,
		"config":  cfg,
		"volumes": locs.Volumes,
		"roles":   locs.Roles,
	}
}

// ConfigureEngineVolume sets the target volume for @puq-docker and starts/restarts dockerd there.
func (m *Manager) ConfigureEngineVolume(ctx context.Context, volumeID string) (docker.EngineStatus, error) {
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return m.daemon.Status(ctx), err
	}
	m.reconcileStaleDefaultAppsVolume(locs)
	var chosen *storage.StorageLocationVolumeView
	for i := range locs.Volumes {
		if locs.Volumes[i].VolumeID == volumeID {
			chosen = &locs.Volumes[i]
			break
		}
	}
	if chosen == nil {
		return m.daemon.Status(ctx), fmt.Errorf("volume %q not found", volumeID)
	}
	if !chosen.Mounted || chosen.MountPath == "" {
		return m.daemon.Status(ctx), fmt.Errorf("volume %q is not mounted", chosen.Name)
	}

	m.mu.Lock()
	m.cfg.DockerLocationDetached = false
	m.cfg.EngineVolumeID = chosen.VolumeID
	m.cfg.EngineVolumeName = chosen.Name
	m.cfg.EngineMountPath = chosen.MountPath
	m.mu.Unlock()
	m.saveConfigToVault()
	_ = m.registerDockerEngineLocation(ctx, chosen.VolumeID)

	m.MountAllQuotaVolumes(ctx)
	m.prepareRuntimeBindFilesBeforeDocker(chosen.MountPath)
	if err := m.daemon.EnsureRunning(ctx, chosen.VolumeID, chosen.Name, chosen.MountPath); err != nil {
		m.appendAppLog("app-center", "ERROR", "Configure Docker engine volume %s failed: %v", chosen.Name, err)
		return m.daemon.Status(ctx), err
	}
	m.appendAppLog("app-center", "INFO", "Docker engine configured on volume %s (%s)", chosen.Name, chosen.MountPath)
	autostartCands := m.daemon.ConsumePendingAutostart()
	m.reconcileInstalled(ctx)
	m.restoreAutostartContainersAsync(autostartCands)
	return m.daemon.Status(ctx), nil
}

// ListInstalled returns sanitized views of all installed PUQ Apps.
func (m *Manager) ListInstalled(ctx context.Context) []PublicAppView {
	m.mu.RLock()
	list := make([]*InstalledApp, 0, len(m.installed))
	for _, app := range m.installed {
		cp := *app
		list = append(list, &cp)
	}
	m.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	out := make([]PublicAppView, 0, len(list))
	for _, app := range list {
		out = append(out, m.toPublicView(ctx, app))
	}
	return out
}

// ListSeeds returns built-in seed apps available for installation.
func (m *Manager) ListSeeds() []SeedAppInfo {
	cat := m.ListCatalog(context.Background())
	out := make([]SeedAppInfo, 0, len(cat))
	for _, c := range cat {
		out = append(out, SeedAppInfo{
			ID:          c.ID,
			Name:        c.Name,
			Version:     c.Version,
			Category:    c.Category,
			Description: c.Description,
			Installed:   c.Installed,
		})
	}
	return out
}

// GetAppIcon returns the icon bytes and MIME type for an installed app (optional per-window icon, falling back to package icon).
func (m *Manager) GetAppIcon(appID, windowID string) ([]byte, string, error) {
	m.mu.RLock()
	app, ok := m.installed[appID]
	var data []byte
	var mediaType string
	if ok && app != nil {
		if windowID != "" && app.Icons != nil {
			if wi, exists := app.Icons["window:"+windowID]; exists && len(wi.Data) > 0 {
				data = append([]byte(nil), wi.Data...)
				mediaType = wi.MediaType
			}
		}
		if len(data) == 0 && app.Icons != nil {
			if pi, exists := app.Icons["package"]; exists && len(pi.Data) > 0 {
				data = append([]byte(nil), pi.Data...)
				mediaType = pi.MediaType
			}
		}
		if len(data) == 0 && len(app.IconData) > 0 {
			data = append([]byte(nil), app.IconData...)
			mediaType = app.IconMediaType
		}
	}
	m.mu.RUnlock()
	if len(data) > 0 {
		if mediaType == "" {
			mediaType = "image/svg+xml"
		}
		return data, mediaType, nil
	}
	return m.GetCatalogIcon(context.Background(), appID, windowID)
}

// InspectArchive parses and validates a .puqapp package without installing it.
func (m *Manager) InspectArchive(archiveBytes []byte) (map[string]any, error) {
	pkg, err := ParsePackageArchive(archiveBytes)
	if err != nil {
		return nil, err
	}
	_, alreadyInstalled := m.GetInstalled(pkg.Manifest.ID)
	return map[string]any{
		"manifest":          pkg.Manifest,
		"eula_text":         pkg.EULAText,
		"has_icon":          len(pkg.IconData) > 0,
		"already_installed": alreadyInstalled,
	}, nil
}

// GetSettings returns the persisted App Center settings with safe defaults applied.
func (m *Manager) GetSettings() AppsConfig {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return normalizeAppsSettings(cfg)
}

// UpdateSettings validates and persists App Center settings into vault.luks.
func (m *Manager) UpdateSettings(in AppsConfig) (AppsConfig, error) {
	in = migrateLegacyBuiltInSources(in)
	policy := strings.TrimSpace(in.AutoUpdatePolicy)
	if policy == "" {
		policy = "important"
	}
	switch policy {
	case "important", "all", "selected":
	default:
		return AppsConfig{}, fmt.Errorf("invalid auto_update_policy %q", policy)
	}
	pkgAU := make(map[string]string, len(in.PackageAutoUpdate))
	for id, mode := range in.PackageAutoUpdate {
		if !validAppIDRe.MatchString(id) {
			continue
		}
		switch mode {
		case "none", "important", "all":
			pkgAU[id] = mode
		}
	}
	sources := make([]PackageSource, 0, len(in.PackageSources))
	for i, src := range in.PackageSources {
		name := strings.TrimSpace(src.Name)
		rawURL := strings.TrimSpace(src.URL)
		if name == "" || rawURL == "" {
			return AppsConfig{}, errors.New("package source name and URL are required")
		}
		if err := validatePackageSourceURL(rawURL); err != nil {
			return AppsConfig{}, err
		}
		id := strings.TrimSpace(src.ID)
		if id == "" {
			id = fmt.Sprintf("src-%d", i+1)
		}
		enabled := isPackageSourceEnabled(src)
		sources = append(sources, PackageSource{ID: id, Name: name, URL: rawURL, Enabled: &enabled})
	}

	m.mu.Lock()
	m.cfg.DefaultAppsVolumeID = strings.TrimSpace(in.DefaultAppsVolumeID)
	m.cfg.NotifyEmail = in.NotifyEmail
	m.cfg.NotifyDesktop = in.NotifyDesktop
	m.cfg.ShowBetaPackages = in.ShowBetaPackages
	m.cfg.DeveloperMode = in.DeveloperMode
	m.cfg.AutoUpdateEnabled = in.AutoUpdateEnabled
	m.cfg.AutoUpdatePolicy = policy
	m.cfg.PackageAutoUpdate = pkgAU
	m.cfg.PackageSources = sources
	m.cfg.SettingsInitialized = true
	updated := normalizeAppsSettings(m.cfg)
	m.mu.Unlock()

	m.saveConfigToVault()
	m.InvalidateCatalogCache()
	m.PublishEvent("apps.changed", map[string]string{"action": "settings_updated"})
	return updated, nil
}

// UpdateAppPreferences updates per-app launch mode preferences and auto-update policy.
func (m *Manager) UpdateAppPreferences(ctx context.Context, appID string, windowOpenModes map[string]string, autoUpdateMode string) (PublicAppView, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("app %q not found", appID)
	}
	if windowOpenModes != nil {
		if app.WindowOpenModes == nil {
			app.WindowOpenModes = make(map[string]string)
		}
		winByID := make(map[string]WindowSpec, len(app.Manifest.Windows))
		for _, w := range app.Manifest.Windows {
			winByID[w.ID] = w
		}
		for wid, mode := range windowOpenModes {
			w, exists := winByID[wid]
			if !exists {
				continue
			}
			if w.OpenMode != "both" {
				return PublicAppView{}, fmt.Errorf("window %q open mode is locked to %q by the developer", wid, w.OpenMode)
			}
			if mode != "window" && mode != "new_tab" {
				return PublicAppView{}, fmt.Errorf("invalid open mode %q for window %q", mode, wid)
			}
			app.WindowOpenModes[wid] = mode
		}
	}
	if autoUpdateMode != "" {
		switch autoUpdateMode {
		case "none", "important", "all":
			app.AutoUpdateMode = autoUpdateMode
		default:
			return PublicAppView{}, fmt.Errorf("invalid auto_update_mode %q", autoUpdateMode)
		}
	}
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.updateStoredApp(app)
	m.PublishEvent("apps.changed", map[string]string{"app_id": appID, "action": "preferences_updated"})
	return m.toPublicView(ctx, app), nil
}

// GetInstalled returns a copy of an installed app record.
func (m *Manager) GetInstalled(appID string) (*InstalledApp, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	app, ok := m.installed[appID]
	if !ok {
		return nil, false
	}
	cp := *app
	return &cp, true
}

// RuntimePathsFor returns the /run/puqnas/apps/<id> paths for appID.
func (m *Manager) RuntimePathsFor(appID string) RuntimePaths {
	base := filepath.Join(m.runBaseDir, appID)
	primaryDir := filepath.Join(base, "primary-puq")
	workerDir := filepath.Join(base, "worker-puq")
	return RuntimePaths{
		BaseDir:         base,
		PrimaryPuqDir:   primaryDir,
		WorkerPuqDir:    workerDir,
		AppSocket:       filepath.Join(primaryDir, "app.sock"),
		HostSocket:      filepath.Join(primaryDir, "host.sock"),
		DockerProxySock: filepath.Join(base, "docker.sock"),
		TokenFile:       filepath.Join(primaryDir, "app.token"),
		ContextFile:     filepath.Join(primaryDir, "context.json"),
		I18nDir:         filepath.Join(primaryDir, "i18n"),
		CABundleFile:    filepath.Join(base, "ca-certificates.crt"),
		TimezoneFile:    filepath.Join(base, "timezone"),
		LocaltimeFile:   filepath.Join(base, "localtime"),
		ComposeFile:     filepath.Join(base, "compose.generated.json"),
	}
}

// InstallSeedApp installs a built-in seed app without requiring internet access.
func (m *Manager) InstallSeedApp(ctx context.Context, seedID, actorUsername string, req InstallRequest) (PublicAppView, error) {
	if !validAppIDRe.MatchString(seedID) {
		return PublicAppView{}, fmt.Errorf("unknown seed application %q", seedID)
	}
	unlock := m.lifecycleLock(seedID)
	defer unlock()

	m.startOpProgress(seedID, seedID, "install", 6, "validating", "Validating built-in application package...")
	opCtx, cancelOp := m.beginCancellableOp(ctx, seedID)
	defer cancelOp()
	ctx = opCtx

	seedDir := filepath.Join(m.seedDir, seedID)
	mfRaw, err := os.ReadFile(filepath.Join(seedDir, "puq-app.json"))
	if err != nil {
		err = fmt.Errorf("unknown seed application %q", seedID)
		m.failOpProgress(seedID, err)
		return PublicAppView{}, err
	}
	compRaw, err := os.ReadFile(filepath.Join(seedDir, "compose.json"))
	if err != nil {
		err = fmt.Errorf("read seed compose: %w", err)
		m.failOpProgress(seedID, err)
		return PublicAppView{}, err
	}
	locRaw, _ := os.ReadFile(filepath.Join(seedDir, "locales", "en.json"))

	var mf AppManifest
	if err := json.Unmarshal(mfRaw, &mf); err != nil {
		m.failOpProgress(seedID, err)
		return PublicAppView{}, err
	}
	var comp ComposeDefinition
	if err := json.Unmarshal(compRaw, &comp); err != nil {
		m.failOpProgress(seedID, err)
		return PublicAppView{}, err
	}
	if err := ValidateManifestAndCompose(&mf, &comp); err != nil {
		m.failOpProgress(seedID, err)
		return PublicAppView{}, err
	}
	locales := map[string]map[string]string{}
	if len(locRaw) > 0 {
		var dict map[string]string
		if json.Unmarshal(locRaw, &dict) == nil {
			locales["en"] = dict
		}
	}
	iconData, iconType := readSeedIcon(seedDir, mf.Icon)
	icons := loadSeedIconsMap(seedDir, mf)
	pkg := &ParsedPackage{
		Manifest:      mf,
		Compose:       comp,
		Locales:       locales,
		IconData:      iconData,
		IconMediaType: iconType,
		Icons:         icons,
	}

	// Ensure dockerd is running, then build & load scratch images for every service in compose.json.
	m.updateOpProgress(mf.ID, "engine", "Preparing Docker Engine runtime (@puq-docker)...", 2, 6, 15, "", 0, 0, true)
	if err := m.ensureDockerReady(ctx); err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}
	if err := m.loadSeedImagesForApp(ctx, seedDir, mf, comp, 20, 68, 3, 6); err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	return m.installParsedPackage(ctx, pkg, actorUsername, req, true)
}

func (m *Manager) loadSeedImagesForApp(ctx context.Context, seedDir string, mf AppManifest, comp ComposeDefinition, basePct, endPct, stepIdx, stepTotal int) error {
	binBytes, err := m.readSeedBinary(seedDir)
	if err != nil {
		return fmt.Errorf("read seed binary: %w", err)
	}
	svcNames := make([]string, 0, len(comp.Services))
	for name := range comp.Services {
		svcNames = append(svcNames, name)
	}
	sort.Strings(svcNames)
	totalSvcs := len(svcNames)
	if totalSvcs == 0 {
		return nil
	}
	for idx, svcName := range svcNames {
		svc := comp.Services[svcName]
		if m.engine != nil && m.engine.ImageExists(ctx, svc.Image) {
			continue
		}
		role := "worker"
		if svcName == mf.PrimaryService {
			role = "primary"
		}
		pct := basePct + ((idx * (endPct - basePct)) / totalSvcs)
		m.updateOpProgress(
			mf.ID,
			"pulling_images",
			fmt.Sprintf("Loading container image %d/%d (%s)...", idx+1, totalSvcs, svc.Image),
			stepIdx,
			stepTotal,
			pct,
			svc.Image,
			0,
			int64(len(binBytes)),
			true,
		)
		tarBytes, err := docker.BuildScratchBinaryImageTar(
			svc.Image,
			"/puq-app",
			binBytes,
			map[string]string{
				"puqnas.scope":          "app",
				"io.puqnas.app.id":      mf.ID,
				"io.puqnas.app.service": svcName,
				"io.puqnas.app.role":    role,
			},
			[]string{"/puq-app"},
		)
		if err != nil {
			return err
		}
		if err := m.engine.LoadImageTar(ctx, tarBytes); err != nil {
			return fmt.Errorf("load seed image %s: %w", svc.Image, err)
		}
		donePct := basePct + (((idx + 1) * (endPct - basePct)) / totalSvcs)
		m.updateOpProgress(
			mf.ID,
			"pulling_images",
			fmt.Sprintf("Loaded container image %d/%d (%s)", idx+1, totalSvcs, svc.Image),
			stepIdx,
			stepTotal,
			donePct,
			svc.Image,
			int64(len(tarBytes)),
			int64(len(tarBytes)),
			true,
		)
	}
	return nil
}

func (m *Manager) readSeedBinary(seedDir string) ([]byte, error) {
	cands := []string{
		filepath.Join(seedDir, "puqnas-seed-app"),
		filepath.Join(seedDir, "puqnas-hello-app"),
		"/usr/libexec/puqnas/puqnas-seed-app",
		"/usr/libexec/puqnas/puqnas-hello-app",
		filepath.Join(m.seedDir, "hello-puq-app", "puqnas-hello-app"),
	}
	for _, p := range cands {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	return nil, errors.New("seed binary not found")
}

func loadSeedIconsMap(seedDir string, mf AppManifest) map[string]AppIconAsset {
	icons := make(map[string]AppIconAsset)
	if d, t := readSeedIcon(seedDir, mf.Icon); len(d) > 0 {
		icons["package"] = AppIconAsset{Data: d, MediaType: t}
	}
	for _, w := range mf.Windows {
		if w.Icon == "" {
			continue
		}
		if d, t := readSeedIcon(seedDir, w.Icon); len(d) > 0 {
			icons["window:"+w.ID] = AppIconAsset{Data: d, MediaType: t}
		}
	}
	return icons
}

// InstallArchive validates and installs an uploaded .puqapp (.tar.gz) package.
func (m *Manager) InstallArchive(ctx context.Context, archiveBytes []byte, actorUsername string, req InstallRequest) (PublicAppView, error) {
	pkg, err := ParsePackageArchive(archiveBytes)
	if err != nil {
		return PublicAppView{}, err
	}
	unlock := m.lifecycleLock(pkg.Manifest.ID)
	defer unlock()

	m.startOpProgress(pkg.Manifest.ID, pkg.Manifest.Name, "install", 6, "validating", "Validating uploaded package and permissions...")
	m.appendOpLog(pkg.Manifest.ID, "Validated uploaded archive %s v%s (mode=%s)", pkg.Manifest.ID, pkg.Manifest.Version, pkg.Manifest.ExecutionMode)
	opCtx, cancelOp := m.beginCancellableOp(ctx, pkg.Manifest.ID)
	defer cancelOp()
	ctx = opCtx
	m.updateOpProgress(pkg.Manifest.ID, "engine", "Preparing Docker Engine runtime (@puq-docker)...", 2, 6, 15, "", 0, 0, true)
	if err := m.ensureDockerReady(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			m.cancelOpProgress(pkg.Manifest.ID, "Installation cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(pkg.Manifest.ID, err)
		return PublicAppView{}, err
	}
	return m.installParsedPackage(ctx, pkg, actorUsername, req, false)
}

func (m *Manager) ensurePackageImagesAvailable(ctx context.Context, appID string, comp ComposeDefinition, basePct, endPct, stepIdx, stepTotal int) error {
	return m.ensurePackageImagesAvailableWithForce(ctx, appID, comp, basePct, endPct, stepIdx, stepTotal, false)
}

func (m *Manager) ensurePackageImagesAvailableWithForce(ctx context.Context, appID string, comp ComposeDefinition, basePct, endPct, stepIdx, stepTotal int, forcePull bool) error {
	if m.engine == nil {
		return nil
	}
	seen := make(map[string]bool)
	images := make([]string, 0, len(comp.Services))
	for _, svc := range comp.Services {
		ref := strings.TrimSpace(svc.Image)
		if ref != "" && !seen[ref] {
			seen[ref] = true
			images = append(images, ref)
		}
	}
	sort.Strings(images)
	if len(images) == 0 {
		return nil
	}
	for idx, ref := range images {
		sliceStart := basePct + ((idx * (endPct - basePct)) / len(images))
		sliceEnd := basePct + (((idx + 1) * (endPct - basePct)) / len(images))
		alwaysPull := forcePull || strings.HasSuffix(ref, ":dev") || strings.HasSuffix(ref, ":latest")
		if !alwaysPull && m.engine.ImageExists(ctx, ref) {
			m.updateOpProgress(
				appID,
				"pulling_images",
				fmt.Sprintf("Verified cached image %d/%d (%s)", idx+1, len(images), ref),
				stepIdx,
				stepTotal,
				sliceEnd,
				ref,
				0,
				0,
				true,
			)
			continue
		}
		m.updateOpProgress(
			appID,
			"pulling_images",
			fmt.Sprintf("Downloading image %d/%d (%s)...", idx+1, len(images), ref),
			stepIdx,
			stepTotal,
			sliceStart,
			ref,
			0,
			0,
			true,
		)
		if err := m.engine.PullImageWithProgress(ctx, ref, func(p docker.PullProgress) {
			pct := sliceStart + ((p.Percent * (sliceEnd - sliceStart)) / 100)
			msg := fmt.Sprintf("Downloading image %d/%d (%s): %s", idx+1, len(images), ref, p.Status)
			if p.TotalBytes > 0 {
				msg = fmt.Sprintf("Downloading image %d/%d (%s) — %d%%", idx+1, len(images), ref, p.Percent)
			}
			m.updateOpProgress(appID, "pulling_images", msg, stepIdx, stepTotal, pct, ref, p.DownloadedBytes, p.TotalBytes, p.Percent == 100)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) installParsedPackage(ctx context.Context, pkg *ParsedPackage, actorUsername string, req InstallRequest, imagesPreloaded bool) (PublicAppView, error) {
	mf := pkg.Manifest
	if _, exists := m.GetInstalled(mf.ID); exists {
		err := fmt.Errorf("application %q is already installed", mf.ID)
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}
	if mf.License != nil && mf.License.Proprietary {
		eulaText := pkg.EULAText
		if strings.TrimSpace(eulaText) == "" {
			eulaText = synthesizeProprietaryEULA(mf)
		}
		eulaHash := ComputeEULASHA256(eulaText)
		if !m.HasAcceptedAppLicense(mf.ID, mf.Version, eulaHash) {
			if !req.AcceptEULA {
				err := errors.New("license agreement acceptance is required before installing proprietary application")
				m.failOpProgress(mf.ID, err)
				return PublicAppView{}, err
			}
			if _, err := m.AcceptAppLicense(mf.ID, mf.Name, mf.Version, mf.License.SPDX, eulaText, actorUsername, req.ClientIP); err != nil {
				m.failOpProgress(mf.ID, err)
				return PublicAppView{}, err
			}
			m.appendAppLog("app-center", "INFO", "Accepted EULA for %s v%s (%s) by %s", mf.ID, mf.Version, mf.License.SPDX, actorUsername)
		}
	}
	if mf.DockerAccess == docker.AccessRaw {
		if m.systemClient == nil || req.ConfirmPassword == "" || !m.systemClient.VerifyPassword(actorUsername, req.ConfirmPassword) {
			err := errors.New("administrator password confirmation is required for raw docker.sock access")
			m.failOpProgress(mf.ID, err)
			return PublicAppView{}, err
		}
	}

	if !imagesPreloaded {
		if err := m.ensurePackageImagesAvailable(ctx, mf.ID, pkg.Compose, 20, 68, 3, 6); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				m.cleanupCancelledInstall(mf.ID)
				m.cancelOpProgress(mf.ID, "Installation cancelled by administrator.")
				return PublicAppView{}, ErrOperationCancelled
			}
			m.failOpProgress(mf.ID, err)
			return PublicAppView{}, err
		}
	}

	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			m.cleanupCancelledInstall(mf.ID)
			m.cancelOpProgress(mf.ID, "Installation cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	cfgValues, err := NormalizeAndValidateConfigValues(mf.ConfigSchema, req.ConfigValues, nil)
	if err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	m.updateOpProgress(mf.ID, "storage_slots", "Provisioning encrypted Btrfs storage subvolumes and network ports...", 4, 6, 75, "", 0, 0, true)
	m.appendOpLog(mf.ID, "Provisioning storage slots (%d) and allocating network ports (%d)...", len(mf.StorageSlots), len(mf.Ports))
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		err = fmt.Errorf("query storage locations: %w", err)
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}
	slotHostPaths, slotVolIDs, err := m.resolveSlotPaths(mf.StorageSlots, req.SlotVolumeIDs, locs, mf.ID)
	if err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	validatedGPUs, gpuErr := ValidateAndNormalizeCDIDevices(req.AssignedGPUs)
	if gpuErr != nil {
		m.failOpProgress(mf.ID, gpuErr)
		return PublicAppView{}, gpuErr
	}

	usedByOthers := m.collectUsedPorts(mf.ID)
	assignedPorts, err := AllocateAppPorts(mf.Ports, req.Ports, usedByOthers)
	if err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	tok, err := randomHexToken(32)
	if err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	winModes := make(map[string]string)
	for _, w := range mf.Windows {
		if w.OpenMode == "both" {
			if reqMode, ok := req.WindowOpenModes[w.ID]; ok && (reqMode == "window" || reqMode == "new_tab") {
				winModes[w.ID] = reqMode
			} else {
				winModes[w.ID] = w.DefaultOpenMode
			}
		}
	}
	app := &InstalledApp{
		ID:              mf.ID,
		Name:            mf.Name,
		Version:         mf.Version,
		Status:          "stopped",
		Health:          "unknown",
		AppToken:        tok,
		Manifest:        mf,
		Compose:         pkg.Compose,
		Locales:         pkg.Locales,
		IconData:        pkg.IconData,
		IconMediaType:   pkg.IconMediaType,
		Icons:           pkg.Icons,
		Screenshots:     pkg.Screenshots,
		SlotVolumes:     slotHostPaths,
		SlotVolumeIDs:   slotVolIDs,
		AssignedPorts:   assignedPorts,
		AssignedGPUs:    validatedGPUs,
		ConfigValues:    cfgValues,
		WindowOpenModes: winModes,
		Source:          "Manual (.puqapp)",
		SourceType:      "manual",
		InstalledAt:     now,
		UpdatedAt:       now,
	}

	runAfter := req.RunAfterInstall == nil || *req.RunAfterInstall
	if runAfter {
		m.updateOpProgress(app.ID, "starting_containers", "Creating and starting Docker containers...", 5, 6, 86, "", 0, 0, true)
		m.appendOpLog(app.ID, "Deploying and starting container stack (ports=%d, gpus=%d)...", len(assignedPorts), len(validatedGPUs))
		if err := m.deployAndStartApp(ctx, app); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				m.cleanupCancelledInstall(app.ID)
				m.cancelOpProgress(app.ID, "Installation cancelled by administrator.")
				return PublicAppView{}, ErrOperationCancelled
			}
			app.Status = "error"
			app.LastError = err.Error()
			m.mu.Lock()
			m.installed[app.ID] = app
			m.mu.Unlock()
			m.saveInstalledToVault()
			m.appendAppLog(app.ID, "ERROR", "Install/start failed for %s v%s: %v", app.ID, app.Version, err)
			m.failOpProgress(app.ID, err)
			return m.toPublicView(ctx, app), err
		}
	}

	m.updateOpProgress(app.ID, "healthcheck", "Finalizing health checks and endpoint permissions...", 6, 6, 95, "", 0, 0, true)
	m.appendOpLog(app.ID, "Container stack state=%s health=%s; saving vault and endpoint permissions", app.Status, app.Health)
	m.mu.Lock()
	m.installed[app.ID] = app
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.syncInstalledAppFootprint(app)
	m.saveStorageLedgerToVault()
	m.recordKnownAppImages(app)
	m.ensureAppEndpointPermsSeeded(app)
	m.appendAppLog(app.ID, "INFO", "Installed application %s v%s (mode=%s)", app.ID, app.Version, app.Manifest.ExecutionMode)
	m.appendAppLog("app-center", "INFO", "Installed application %s v%s by %s", app.ID, app.Version, actorUsername)
	m.completeOpProgress(app.ID, "Application installed and ready.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "installed"})
	return m.toPublicView(ctx, app), nil
}

func (m *Manager) ensureAppEndpointPermsSeeded(app *InstalledApp) {
	if app == nil || m.systemClient == nil {
		return
	}
	seeded := make(map[string]bool, len(app.SeededWindowIDs))
	for _, id := range app.SeededWindowIDs {
		seeded[id] = true
	}
	wins := app.Manifest.Windows
	if len(wins) == 0 {
		wins = []WindowSpec{{ID: "main", Path: "/", Role: "user"}}
	}
	var toSeed []runtime.AppEndpointSeed
	var newIDs []string
	for _, w := range wins {
		if w.ID == "" || seeded[w.ID] {
			continue
		}
		role := w.Role
		if role != "admin" {
			role = "user"
		}
		toSeed = append(toSeed, runtime.AppEndpointSeed{WindowID: w.ID, Role: role})
		newIDs = append(newIDs, w.ID)
	}
	if len(toSeed) == 0 {
		return
	}
	if err := m.systemClient.SeedAppEndpointPermissions(app.ID, toSeed); err != nil {
		log.Printf("puqnas-apps: seed endpoint perms for %s: %v", app.ID, err)
		return
	}
	m.mu.Lock()
	if stored, ok := m.installed[app.ID]; ok {
		stored.SeededWindowIDs = append(stored.SeededWindowIDs, newIDs...)
	} else {
		app.SeededWindowIDs = append(app.SeededWindowIDs, newIDs...)
	}
	m.mu.Unlock()
	m.saveInstalledToVault()
}

// checkAppStorageOperational returns an error only if an app's backing volume is crashed, unmounted, or read-only.
// Degraded/rebuilding RAID volumes remain operational.
func (m *Manager) checkAppStorageOperational(ctx context.Context, app *InstalledApp) error {
	if app == nil {
		return nil
	}
	crashedVols := map[string]bool{}
	if locs, err := m.FetchStorageLocations(ctx); err == nil {
		for _, v := range locs.Volumes {
			if v.HealthStatus == "crashed" || v.HealthStatus == "broken" || v.HealthStatus == "missing" {
				crashedVols[v.VolumeID] = true
			}
		}
	}
	for _, sl := range app.Manifest.StorageSlots {
		hp := app.SlotVolumes[sl.ID]
		if hp == "" {
			return fmt.Errorf("storage slot %q path is missing", sl.ID)
		}
		volID := storage.ExtractManagedVolumeID(hp)
		if volID == "" {
			volID = app.SlotVolumeIDs[sl.ID]
		}
		if volID != "" {
			if crashedVols[volID] {
				return fmt.Errorf("storage slot %q backing volume %s is crashed", sl.ID, volID)
			}
			st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", volID))
			if !st.Mounted {
				return fmt.Errorf("storage slot %q backing volume %s is crashed or unmounted", sl.ID, volID)
			}
			if st.ReadOnly {
				return fmt.Errorf("storage slot %q backing volume %s is mounted read-only (I/O error)", sl.ID, volID)
			}
		}
	}
	return nil
}

func (m *Manager) hasParentOpRunning(appID, childOp string) bool {
	op, ok := m.GetOperationProgress(appID)
	return ok && op.State == "running" && op.Operation != "" && op.Operation != childOp
}

// StartApp starts an installed app stack.
func (m *Manager) StartApp(ctx context.Context, appID string) (PublicAppView, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	parentActive := m.hasParentOpRunning(appID, "start")
	if !parentActive {
		m.startOpProgress(appID, app.Name, "start", 4, "checking", "Checking storage and Docker Engine...")
	}
	m.appendOpLog(appID, "Checking backing storage and Docker Engine before start...")
	if err := m.checkAppStorageOperational(ctx, app); err != nil {
		if !parentActive {
			m.failOpProgress(appID, err)
		}
		return m.toPublicView(ctx, app), err
	}
	if err := m.ensureDockerReady(ctx); err != nil {
		if !parentActive {
			m.failOpProgress(appID, err)
		}
		return PublicAppView{}, err
	}
	if !parentActive {
		m.updateOpProgress(appID, "starting", "Starting application containers...", 3, 4, 60, "", 0, 0, true)
	} else {
		m.appendOpLog(appID, "Starting application containers...")
	}
	if err := m.deployAndStartApp(ctx, app); err != nil {
		app.Status = "error"
		app.LastError = err.Error()
		m.updateStoredApp(app)
		m.appendAppLog(app.ID, "ERROR", "Start failed for %s: %v", app.ID, err)
		if !parentActive {
			m.failOpProgress(appID, err)
		}
		return m.toPublicView(ctx, app), err
	}
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Started application %s (health=%s)", app.ID, app.Health)
	m.appendOpLog(app.ID, "Started application %s (health=%s)", app.ID, app.Health)
	if !parentActive {
		m.completeOpProgress(appID, "Application started.")
	}
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "started"})
	return m.toPublicView(ctx, app), nil
}

// StopApp stops an installed app stack and its UDS helpers.
func (m *Manager) StopApp(ctx context.Context, appID string) (PublicAppView, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	parentActive := m.hasParentOpRunning(appID, "stop")
	if !parentActive {
		m.startOpProgress(appID, app.Name, "stop", 3, "stopping", "Stopping application containers...")
	}
	m.appendOpLog(appID, "Stopping application %s (mode=%s)...", app.Name, app.Manifest.ExecutionMode)
	if app.Manifest.ExecutionMode == "per-user-instance" {
		m.StopAllUserInstances(ctx, appID, false)
	} else {
		paths := m.RuntimePathsFor(appID)
		_ = m.engine.ComposeStop(ctx, "puqapp-"+appID, paths.ComposeFile)
	}
	if !parentActive {
		m.updateOpProgress(appID, "cleanup", "Stopping application runtime sockets...", 2, 3, 70, "", 0, 0, true)
	}
	_ = DisableAppSchedules(appID, filepath.Join(m.RuntimePathsFor(appID).BaseDir, "sdk"))
	m.stopAppRuntime(ctx, appID)
	app.Status = "stopped"
	app.Health = "unknown"
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Stopped application %s", app.ID)
	m.appendOpLog(app.ID, "Stopped application %s", app.ID)
	if !parentActive {
		m.completeOpProgress(appID, "Application stopped.")
	}
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "stopped"})
	return m.toPublicView(ctx, app), nil
}

// RestartApp restarts an installed app stack.
func (m *Manager) RestartApp(ctx context.Context, appID string) (PublicAppView, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	m.startOpProgress(appID, app.Name, "restart", 4, "stopping", "Stopping application containers...")
	if _, err := m.StopApp(ctx, appID); err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	m.updateOpProgress(appID, "starting", "Starting application containers...", 3, 4, 60, "", 0, 0, true)
	view, err := m.StartApp(ctx, appID)
	if err != nil {
		m.failOpProgress(appID, err)
		return view, err
	}
	m.completeOpProgress(appID, "Application restarted.")
	return view, nil
}

// UpdateAppPorts reallocates host ports, updates context.json, recreates compose, and fires port.changed.
func (m *Manager) UpdateAppPorts(ctx context.Context, appID string, requested map[string]int) (PublicAppView, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("app %q not found", appID)
	}
	m.startOpProgress(appID, app.Name, "update_ports", 3, "allocating", "Validating and allocating host ports...")
	owned := make(map[string]int, len(app.AssignedPorts))
	for k, ap := range app.AssignedPorts {
		owned[k] = ap.HostPort
	}
	assigned, err := AllocateAppPortsWithOwned(app.Manifest.Ports, requested, m.collectUsedPorts(appID), owned)
	if err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	app.AssignedPorts = assigned
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if app.Status == "running" {
		m.updateOpProgress(appID, "restarting", "Recreating containers with updated ports...", 2, 3, 60, "", 0, 0, true)
		if err := m.deployAndStartApp(ctx, app); err != nil {
			app.LastError = err.Error()
			m.updateStoredApp(app)
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
		paths := m.RuntimePathsFor(appID)
		_ = NewAppSocketClient(paths.AppSocket).SendEvent(ctx, "port.changed", map[string]any{
			"assigned_ports": assigned,
		})
	}
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Updated host ports for %s: %v", app.ID, assigned)
	m.completeOpProgress(appID, "Host ports updated.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "ports_updated"})
	return m.toPublicView(ctx, app), nil
}

// AppGPUTargetView pairs a host CDI GPU target with all PUQ Apps currently sharing it.
type AppGPUTargetView struct {
	drivers.HostGPUTarget
	AssignedApps []string `json:"assigned_apps,omitempty"`
}

// ListAvailableGPUs enumerates all active host CDI GPU targets and which PUQ Apps currently share each target.
func (m *Manager) ListAvailableGPUs(_ context.Context) []AppGPUTargetView {
	targets := drivers.DiscoverHostGPUTargets("/sys", "/dev", "/proc", drivers.DefaultCDIDir)
	m.mu.RLock()
	usage := make(map[string][]string)
	for _, app := range m.installed {
		for _, g := range app.AssignedGPUs {
			usage[g] = append(usage[g], app.Name)
		}
	}
	m.mu.RUnlock()

	out := make([]AppGPUTargetView, 0, len(targets))
	for _, t := range targets {
		appsList := usage[t.CDIDevice]
		sort.Strings(appsList)
		out = append(out, AppGPUTargetView{
			HostGPUTarget: t,
			AssignedApps:  appsList,
		})
	}
	return out
}

// UpdateAppGPUs assigns zero, one, or multiple CDI GPU targets to appID (non-exclusive: multiple apps may share the same GPU).
func (m *Manager) UpdateAppGPUs(ctx context.Context, appID string, requestedGPUs []string) (PublicAppView, error) {
	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	m.startOpProgress(appID, app.Name, "update_gpus", 2, "applying", "Updating GPU passthrough configuration...")
	normalized, err := ValidateAndNormalizeCDIDevices(requestedGPUs)
	if err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	app.AssignedGPUs = normalized
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if app.Status == "running" {
		m.appendOpLog(appID, "Recreating containers with GPUs: %v", normalized)
		if app.Manifest.ExecutionMode == "per-user-instance" {
			m.StopAllUserInstances(ctx, appID, false)
		}
		if err := m.deployAndStartApp(ctx, app); err != nil {
			app.LastError = err.Error()
			m.updateStoredApp(app)
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	}
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Updated assigned GPUs for %s: %v", app.ID, normalized)
	m.completeOpProgress(appID, "GPU assignments updated.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "gpus_updated"})
	return m.toPublicView(ctx, app), nil
}

// RepairApp recreates missing @puq-apps slot directories/subvolumes, reloads seed images, and restarts the app stack.
func (m *Manager) RepairApp(ctx context.Context, appID string) (PublicAppView, error) {
	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	m.startOpProgress(appID, app.Name, "repair", 5, "stopping_containers", "Stopping existing containers and runtime...")
	if err := m.ensureDockerReady(ctx); err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	if app.Manifest.ExecutionMode == "per-user-instance" {
		m.StopAllUserInstances(ctx, appID, false)
	}
	paths := m.RuntimePathsFor(appID)
	if _, err := os.Stat(paths.ComposeFile); err == nil {
		_ = m.engine.ComposeDown(ctx, "puqapp-"+appID, paths.ComposeFile, false)
	}
	if ctrs, err := m.engine.ListContainers(ctx, true, "puqnas.app_id="+appID); err == nil {
		for _, c := range ctrs {
			_ = m.engine.RemoveContainer(ctx, c.ID, true)
		}
	}
	m.stopAppRuntime(ctx, appID)
	_ = os.RemoveAll(paths.BaseDir)

	m.updateOpProgress(appID, "storage_slots", "Recreating missing @puq-apps storage subvolumes...", 2, 5, 35, "", 0, 0, true)
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		err = fmt.Errorf("query storage locations: %w", err)
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	mountedVols := make(map[string]bool, len(locs.Volumes))
	for _, v := range locs.Volumes {
		if v.Mounted && v.MountPath != "" {
			mountedVols[v.VolumeID] = true
		}
	}
	reqVols := make(map[string]string, len(app.SlotVolumeIDs))
	for slotID, vid := range app.SlotVolumeIDs {
		if mountedVols[vid] {
			reqVols[slotID] = vid
		}
	}
	slotHostPaths, slotVolIDs, err := m.resolveSlotPaths(app.Manifest.StorageSlots, reqVols, locs, app.ID)
	if err != nil {
		err = fmt.Errorf("recreate storage slots: %w", err)
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	app.SlotVolumes = slotHostPaths
	app.SlotVolumeIDs = slotVolIDs

	if app.Manifest.ExecutionMode == "per-user-instance" {
		for _, hp := range slotHostPaths {
			if hp != "" {
				_ = os.MkdirAll(filepath.Join(filepath.Dir(filepath.Dir(hp)), "users"), 0o755)
			}
		}
	}

	seedDir := filepath.Join(m.seedDir, app.ID)
	if _, err := os.Stat(filepath.Join(seedDir, "puq-app.json")); err == nil {
		if err := m.loadSeedImagesForApp(ctx, seedDir, app.Manifest, app.Compose, 45, 72, 3, 5); err != nil {
			err = fmt.Errorf("reload seed images: %w", err)
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
		if len(app.Icons) == 0 {
			app.Icons = loadSeedIconsMap(seedDir, app.Manifest)
		}
	} else {
		if err := m.ensurePackageImagesAvailable(ctx, app.ID, app.Compose, 45, 72, 3, 5); err != nil {
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	}

	if len(app.Manifest.Ports) > 0 {
		reqPorts := make(map[string]int, len(app.AssignedPorts))
		ownedPorts := make(map[string]int, len(app.AssignedPorts))
		for k, ap := range app.AssignedPorts {
			reqPorts[k] = ap.HostPort
			ownedPorts[k] = ap.HostPort
		}
		assigned, pErr := AllocateAppPortsWithOwned(app.Manifest.Ports, reqPorts, m.collectUsedPorts(app.ID), ownedPorts)
		if pErr != nil {
			m.failOpProgress(appID, pErr)
			return PublicAppView{}, pErr
		}
		app.AssignedPorts = assigned
	}

	m.updateOpProgress(appID, "starting_containers", "Starting repaired container stack...", 4, 5, 82, "", 0, 0, true)
	if err := m.deployAndStartApp(ctx, app); err != nil {
		app.Status = "error"
		app.LastError = err.Error()
		app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		m.updateStoredApp(app)
		m.appendAppLog(app.ID, "ERROR", "Repair failed for %s: %v", app.ID, err)
		m.failOpProgress(appID, err)
		return m.toPublicView(ctx, app), err
	}

	m.updateOpProgress(appID, "healthcheck", "Verifying application health...", 5, 5, 95, "", 0, 0, true)
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.updateStoredApp(app)
	m.recordKnownAppImages(app)
	m.ensureAppEndpointPermsSeeded(app)
	m.appendAppLog(app.ID, "INFO", "Repaired and reinstalled application %s v%s", app.ID, app.Version)
	m.appendAppLog("app-center", "INFO", "Repaired application %s v%s", app.ID, app.Version)
	m.completeOpProgress(appID, "Application repaired and running.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "repaired"})
	return m.toPublicView(ctx, app), nil
}

// UninstallApp stops and removes containers, runtime sockets, and optionally app slot data.
func (m *Manager) UninstallApp(ctx context.Context, appID string, deleteData bool) error {
	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	m.startOpProgress(appID, app.Name, "uninstall", 4, "stopping_containers", "Stopping and removing application containers...")
	if app.Manifest.ExecutionMode == "per-user-instance" {
		m.StopAllUserInstances(ctx, appID, deleteData)
	}
	paths := m.RuntimePathsFor(appID)
	if _, err := os.Stat(paths.ComposeFile); err == nil {
		_ = m.engine.ComposeDown(ctx, "puqapp-"+appID, paths.ComposeFile, deleteData)
	}
	if m.engine != nil {
		if ctrs, err := m.engine.ListContainers(ctx, true, "puqnas.app_id="+appID); err == nil {
			m.appendOpLog(appID, "Removing %d container(s) for %s...", len(ctrs), appID)
			for _, c := range ctrs {
				_ = m.engine.RemoveContainer(ctx, c.ID, true)
			}
		}
	}

	m.updateOpProgress(appID, "removing_runtime", "Closing application runtime sockets...", 2, 4, 55, "", 0, 0, true)
	RemoveAppSchedulesAndCancelActive(ctx, appID, paths.AppSocket, filepath.Join(paths.BaseDir, "sdk"))
	m.stopAppRuntime(ctx, appID)
	_ = os.RemoveAll(paths.BaseDir)

	if deleteData {
		m.updateOpProgress(appID, "removing_data", "Removing persistent Btrfs application data...", 3, 4, 80, "", 0, 0, true)
		locs, _ := m.FetchStorageLocations(ctx)
		for _, vol := range locs.Volumes {
			if vol.MountPath != "" {
				appSubvol := filepath.Join(vol.MountPath, "@puq-apps", appID)
				if _, err := os.Stat(appSubvol); err == nil {
					m.appendOpLog(appID, "Deleting Btrfs application subvolume %s", appSubvol)
					removeSubvolumeOrDir(appSubvol)
				}
				if matches, _ := filepath.Glob(filepath.Join(vol.MountPath, "@puq-apps", ".snapshots", appID+"-pre-*")); len(matches) > 0 {
					for _, snapPath := range matches {
						removeSubvolumeOrDir(snapPath)
					}
				}
			}
		}
		for _, hp := range app.SlotVolumes {
			removeSubvolumeOrDir(hp)
		}
		m.mu.RLock()
		if le := m.storageLedger[appID]; le != nil {
			for _, tp := range le.Paths {
				if tp.Deletable && isAllowedDeletableAppPath(appID, tp.HostPath) {
					removeSubvolumeOrDir(tp.HostPath)
				}
			}
		}
		m.mu.RUnlock()
	} else {
		m.updateOpProgress(appID, "removing_data", "Preserving persistent application data subvolumes...", 3, 4, 80, "", 0, 0, true)
	}

	m.markAppUninstalledInLedger(app, deleteData)
	m.updateOpProgress(appID, "finalizing", "Updating application catalog and permissions...", 4, 4, 95, "", 0, 0, true)
	m.mu.Lock()
	delete(m.installed, appID)
	m.mu.Unlock()
	m.saveInstalledToVault()
	if m.systemClient != nil {
		_ = m.systemClient.PurgeAppEndpointPermissions(appID)
	}
	m.appendAppLog(appID, "INFO", "Uninstalled application %s (delete_data=%v)", appID, deleteData)
	m.appendAppLog("app-center", "INFO", "Uninstalled application %s (delete_data=%v)", appID, deleteData)
	m.completeOpProgress(appID, "Application uninstalled.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": appID, "action": "uninstalled"})
	return nil
}

func (m *Manager) deployAndStartApp(ctx context.Context, app *InstalledApp) error {
	return m.deployAndStartAppWithOpts(ctx, app, false)
}

func (m *Manager) deployAndStartAppWithOpts(ctx context.Context, app *InstalledApp, adoptIfHealthy bool) error {
	reg := m.loadRegionalOptions()
	tz := reg.Timezone
	if tz == "" {
		tz = "UTC"
	}
	caPEMs := m.loadTrustedCAPEMs()

	paths, err := PrepareRuntimePaths(m.runBaseDir, app.ID, app.AppToken, caPEMs, tz, app.Locales)
	if err != nil {
		return fmt.Errorf("prepare runtime paths: %w", err)
	}

	m.stopAppRuntime(ctx, app.ID)

	hostAPI := NewHostAPIServer(app.ID, app.AppToken, app.Manifest.Permissions, paths.HostSocket, m)
	if err := hostAPI.Start(); err != nil {
		return fmt.Errorf("start host.sock: %w", err)
	}

	var dProxy *docker.SocketProxy
	if app.Manifest.DockerAccess != "" && app.Manifest.DockerAccess != docker.AccessNone {
		dProxy, err = docker.NewSocketProxy(app.Manifest.DockerAccess, m.daemon.SocketPath(), paths.DockerProxySock, nil)
		if err != nil {
			_ = hostAPI.Stop(ctx)
			return fmt.Errorf("init docker.sock proxy: %w", err)
		}
		if err := dProxy.Start(); err != nil {
			_ = hostAPI.Stop(ctx)
			return fmt.Errorf("start docker.sock proxy: %w", err)
		}
	}

	m.mu.Lock()
	m.runtimes[app.ID] = &activeAppRuntime{hostAPI: hostAPI, dockerProxy: dProxy}
	m.mu.Unlock()

	if app.Manifest.ExecutionMode == "per-user-instance" {
		app.Status = "running"
		app.Health = "ok"
		app.LastError = ""
		return nil
	}

	hostname, _ := os.Hostname()
	ctxPayload := BuildRuntimeContext(hostname, "1.0.0", reg, app)
	if err := WriteContextJSON(paths, ctxPayload); err != nil {
		return fmt.Errorf("write context.json: %w", err)
	}

	prevComposeRaw, _ := os.ReadFile(paths.ComposeFile)
	extraBinds := m.resolveFolderAccessBinds(ctx, app)
	nextComposeRaw, err := RenderComposeJSONWithExtraBinds(app, paths, app.SlotVolumes, tz, "", extraBinds)
	if err != nil {
		return fmt.Errorf("render compose.generated.json: %w", err)
	}
	composeUnchanged := len(prevComposeRaw) > 0 && bytes.Equal(prevComposeRaw, nextComposeRaw)

	if adoptIfHealthy && composeUnchanged && len(app.Compose.Services) > 0 && m.engine != nil {
		if runningCtrs, lerr := m.engine.ListContainers(ctx, false, "puqnas.app_id="+app.ID); lerr == nil && len(runningCtrs) == len(app.Compose.Services) {
			if ok, _ := NewAppSocketClient(paths.AppSocket).Health(ctx); ok {
				app.Status = "running"
				app.Health = "ok"
				app.LastError = ""
				return nil
			}
		}
	}

	if err := m.engine.ComposeUp(ctx, "puqapp-"+app.ID, paths.ComposeFile, nil); err != nil {
		if strings.Contains(err.Error(), "network ") && strings.Contains(err.Error(), " not found") {
			_ = m.engine.ComposeDown(ctx, "puqapp-"+app.ID, paths.ComposeFile, false)
			if ctrs, lerr := m.engine.ListContainers(ctx, true, "puqnas.app_id="+app.ID); lerr == nil {
				for _, c := range ctrs {
					_ = m.engine.RemoveContainer(ctx, c.ID, true)
				}
			}
			if rerr := m.engine.ComposeUp(ctx, "puqapp-"+app.ID, paths.ComposeFile, nil); rerr != nil {
				return rerr
			}
		} else {
			return err
		}
	}

	// Wait briefly for primary_service /_puq/v1/health
	appClient := NewAppSocketClient(paths.AppSocket)
	healthy := false
	for i := 0; i < 20; i++ {
		if ok, _ := appClient.Health(ctx); ok {
			healthy = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	app.Status = "running"
	app.LastError = ""
	if healthy {
		app.Health = "ok"
	} else {
		app.Health = "starting"
	}
	_ = SyncAppDeclarativeSchedules(app, filepath.Join(paths.BaseDir, "sdk"))
	return nil
}

// ListActiveSDKSchedules returns enabled SDK schedules across all currently running installed apps.
func (m *Manager) ListActiveSDKSchedules() []AppSDKSchedule {
	m.mu.RLock()
	appsList := make([]*InstalledApp, 0, len(m.installed))
	for _, a := range m.installed {
		if a != nil && a.Status == "running" {
			appsList = append(appsList, a)
		}
	}
	m.mu.RUnlock()

	var out []AppSDKSchedule
	globalAppSDKStore.mu.Lock()
	for _, a := range appsList {
		sdkDir := filepath.Join(m.RuntimePathsFor(a.ID).BaseDir, "sdk")
		scheds, err := loadAppSchedulesFile(sdkDir, a.ID)
		if err != nil {
			continue
		}
		for _, sc := range scheds {
			if sc.Enabled {
				out = append(out, sc)
			}
		}
	}
	globalAppSDKStore.mu.Unlock()
	return out
}

// TriggerSDKSchedule runs one app SDK schedule on demand or from system cron.
func (m *Manager) TriggerSDKSchedule(ctx context.Context, appID, name, trigger string) (AppSDKTask, int, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return AppSDKTask{}, http.StatusNotFound, fmt.Errorf("app %q not found", appID)
	}
	if app.Status != "running" {
		return AppSDKTask{}, http.StatusConflict, fmt.Errorf("app %q is not running", appID)
	}
	paths := m.RuntimePathsFor(appID)
	return TriggerAppSDKSchedule(ctx, appID, paths.AppSocket, filepath.Join(paths.BaseDir, "sdk"), name, trigger)
}

func (m *Manager) stopAppRuntime(ctx context.Context, appID string) {
	m.mu.Lock()
	rt, ok := m.runtimes[appID]
	delete(m.runtimes, appID)
	m.mu.Unlock()
	if !ok {
		return
	}
	if rt.hostAPI != nil {
		_ = rt.hostAPI.Stop(ctx)
	}
	if rt.dockerProxy != nil {
		_ = rt.dockerProxy.Stop(ctx)
	}
}

func (m *Manager) reconcileSingleApp(ctx context.Context, appID string) error {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	if err := m.ensureDockerReady(ctx); err != nil {
		return err
	}
	if err := m.deployAndStartAppWithOpts(ctx, app, true); err != nil {
		app.Status = "error"
		app.LastError = err.Error()
		m.updateStoredApp(app)
		m.appendAppLog(app.ID, "ERROR", "Reconcile failed for %s: %v", app.ID, err)
		return err
	}
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Started application %s (health=%s)", app.ID, app.Health)
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "started"})
	return nil
}

func (m *Manager) reconcileInstalled(_ context.Context) {
	m.mu.RLock()
	ids := make([]string, 0, len(m.installed))
	for id, app := range m.installed {
		if app.Status == "running" || app.Status == "error" {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()
	sort.Strings(ids)
	for _, id := range ids {
		if m.daemon != nil && m.daemon.Status(context.Background()).State != "running" {
			return
		}
		appCtx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		err := m.reconcileSingleApp(appCtx, id)
		cancel()
		if err != nil {
			log.Printf("puqnas-apps: failed to reconcile app %s: %v", id, err)
		}
	}
}

func (m *Manager) ensureDockerReady(ctx context.Context) error {
	if m.daemon == nil && m.engine == nil {
		return nil
	}
	if m.daemon.Status(ctx).State == "running" {
		return nil
	}
	return m.Bootstrap(ctx)
}

func (m *Manager) resolveSlotPaths(specs []StorageSlotSpec, requested map[string]string, locs storage.StorageLocationsOverview, appID string) (map[string]string, map[string]string, error) {
	m.reconcileStaleDefaultAppsVolume(locs)
	volByID := make(map[string]storage.StorageLocationVolumeView, len(locs.Volumes))
	var defaultVol *storage.StorageLocationVolumeView
	for i := range locs.Volumes {
		v := &locs.Volumes[i]
		if v.Mounted && v.MountPath != "" {
			volByID[v.VolumeID] = *v
			if defaultVol == nil {
				defaultVol = v
			}
		}
	}
	for _, role := range locs.Roles {
		if role.Role == storage.RoleDefaultApps && role.VolumeID != "" {
			if v, ok := volByID[role.VolumeID]; ok {
				cp := v
				defaultVol = &cp
				break
			}
		}
	}
	m.mu.RLock()
	prefVolID := m.cfg.DefaultAppsVolumeID
	m.mu.RUnlock()
	if prefVolID != "" {
		if v, ok := volByID[prefVolID]; ok {
			cp := v
			defaultVol = &cp
		}
	}
	if defaultVol == nil {
		return nil, nil, errors.New("no mounted Btrfs storage volume available for applications")
	}

	hostPaths := make(map[string]string, len(specs))
	volIDs := make(map[string]string, len(specs))
	for _, sl := range specs {
		chosen := *defaultVol
		if reqID := strings.TrimSpace(requested[sl.ID]); reqID != "" {
			v, ok := volByID[reqID]
			if !ok {
				return nil, nil, fmt.Errorf("requested volume %q for slot %q is not mounted", reqID, sl.ID)
			}
			chosen = v
		}
		appRoot := filepath.Join(chosen.MountPath, "@puq-apps", appID)
		_ = ensureSubvol(filepath.Join(chosen.MountPath, "@puq-apps"))
		_ = ensureSubvol(appRoot)
		slotDir := filepath.Join(appRoot, "slots", sl.ID)
		if err := os.MkdirAll(slotDir, 0o755); err != nil {
			return nil, nil, err
		}
		hostPaths[sl.ID] = slotDir
		volIDs[sl.ID] = chosen.VolumeID
	}
	return hostPaths, volIDs, nil
}

func (m *Manager) pickDefaultVolume(ctx context.Context) (storage.StorageLocationVolumeView, error) {
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return storage.StorageLocationVolumeView{}, err
	}
	for _, role := range locs.Roles {
		if role.Role == storage.RoleDefaultApps && role.VolumeID != "" {
			for _, v := range locs.Volumes {
				if v.VolumeID == role.VolumeID && v.Mounted && v.MountPath != "" {
					return v, nil
				}
			}
		}
	}
	for _, v := range locs.Volumes {
		if v.Mounted && v.MountPath != "" {
			return v, nil
		}
	}
	return storage.StorageLocationVolumeView{}, errors.New("no mounted volume found")
}

// resolveFolderAccessBinds builds host bind mounts for mount_user_home and mount_user_permitted_shares.
func (m *Manager) resolveFolderAccessBinds(ctx context.Context, app *InstalledApp) []string {
	if app == nil || app.Manifest.FolderAccess == nil {
		return nil
	}
	fa := app.Manifest.FolderAccess
	if !fa.MountUserHome && !fa.MountUserPermittedShares {
		return nil
	}
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return nil
	}
	var binds []string
	for _, v := range locs.Volumes {
		if !v.Mounted || strings.TrimSpace(v.MountPath) == "" {
			continue
		}
		cleanMount := filepath.Clean(v.MountPath)
		if !strings.HasPrefix(cleanMount, "/mnt/volumes/") {
			continue
		}
		if fa.MountUserHome {
			homesDir := filepath.Join(cleanMount, "@homes")
			_ = os.MkdirAll(homesDir, 0o755)
			binds = append(binds, fmt.Sprintf("%s:/puq/volumes/%s/homes:rw", homesDir, v.VolumeID))
		}
		if fa.MountUserPermittedShares {
			sharesDir := filepath.Join(cleanMount, "@shares")
			_ = os.MkdirAll(sharesDir, 0o755)
			binds = append(binds, fmt.Sprintf("%s:/puq/volumes/%s/shares:rw", sharesDir, v.VolumeID))
		}
	}
	sort.Strings(binds)
	return binds
}

// FetchStorageLocations queries storage.sock for volumes and configured roles.
func (m *Manager) FetchStorageLocations(ctx context.Context) (storage.StorageLocationsOverview, error) {
	var out storage.StorageLocationsOverview
	if m.storageHTTP == nil {
		return out, errors.New("storage service client not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/storage/locations", nil)
	if err != nil {
		return out, err
	}
	res, err := m.storageHTTP.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return out, fmt.Errorf("storage locations HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

// SendAppNotification posts a notification to storage.sock internal notifications endpoint.
func (m *Manager) SendAppNotification(ctx context.Context, appID, level, title, message, details string, meta map[string]string) error {
	if m.storageHTTP == nil {
		return errors.New("storage service client not configured")
	}
	payload := map[string]any{
		"category":   "Application",
		"event":      "app." + appID,
		"severity":   level,
		"title":      title,
		"detail":     message,
		"details":    details,
		"app_id":     "app:" + appID + ":admin",
		"target_tab": "installed",
	}
	if len(meta) > 0 {
		payload["meta"] = meta
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/notifications", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.storageHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return fmt.Errorf("notification service returned HTTP %d", res.StatusCode)
	}
	return nil
}

// PublishEvent publishes an SSE event to gateway.sock.
func (m *Manager) PublishEvent(eventType string, payload any) {
	if m.gatewayHTTP == nil {
		return
	}
	go func() {
		raw, err := json.Marshal(map[string]any{
			"type":      eventType,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"payload":   payload,
		})
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/events/publish", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if res, err := m.gatewayHTTP.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
}

// ResolveUserTheme reads the user's preferred theme ("light" | "dark") from vault.luks.
func (m *Manager) ResolveUserTheme(username string) string {
	if m.systemClient == nil || username == "" {
		return "light"
	}
	raw, err := m.systemClient.ReadVaultFile("user-prefs.json")
	if err != nil {
		return "light"
	}
	var prefs map[string]runtime.UserPreferences
	if json.Unmarshal(raw, &prefs) == nil {
		if up, ok := prefs[username]; ok && up.Theme == "dark" {
			return "dark"
		}
	}
	return "light"
}

// ResolveUserLanguage resolves the user's active language code.
func (m *Manager) ResolveUserLanguage(username string) string {
	if m.systemClient != nil && username != "" {
		if raw, err := m.systemClient.ReadVaultFile("user-prefs.json"); err == nil {
			var prefs map[string]runtime.UserPreferences
			if json.Unmarshal(raw, &prefs) == nil {
				if up, ok := prefs[username]; ok {
					l := normalizeLang(up.DisplayLanguage)
					if up.DisplayLanguage != "" && up.DisplayLanguage != "system" {
						return l
					}
				}
			}
		}
	}
	return normalizeLang(m.loadRegionalOptions().DisplayLanguage)
}

// ResolveLanguage resolves the system language or fallback.
func (m *Manager) ResolveLanguage(_ string) string {
	return normalizeLang(m.loadRegionalOptions().DisplayLanguage)
}

func (m *Manager) loadRegionalOptions() runtime.RegionalOptions {
	if m.systemClient == nil {
		return runtime.RegionalOptions{Timezone: "UTC", DisplayLanguage: "en"}
	}
	raw, err := m.systemClient.ReadVaultFile("regional-options.json")
	if err != nil {
		return runtime.RegionalOptions{Timezone: "UTC", DisplayLanguage: "en"}
	}
	var reg runtime.RegionalOptions
	if json.Unmarshal(raw, &reg) != nil {
		return runtime.RegionalOptions{Timezone: "UTC", DisplayLanguage: "en"}
	}
	return reg
}

func (m *Manager) loadTrustedCAPEMs() []string {
	var pems []string
	if raw, err := os.ReadFile(runtime.DefaultRunWebUICertPath); err == nil && len(raw) > 0 {
		pems = append(pems, string(raw))
	}
	if m.systemClient != nil {
		if raw, err := m.systemClient.ReadVaultFile("certificates-store.json"); err == nil {
			var store struct {
				Certificates []struct {
					CertPEM  string `json:"cert_pem"`
					ChainPEM string `json:"chain_pem"`
				} `json:"certificates"`
			}
			if json.Unmarshal(raw, &store) == nil {
				for _, c := range store.Certificates {
					if c.CertPEM != "" {
						pems = append(pems, c.CertPEM)
					}
					if c.ChainPEM != "" {
						pems = append(pems, c.ChainPEM)
					}
				}
			}
		}
	}
	return pems
}

func (m *Manager) loadFromVault() {
	if m.systemClient == nil {
		return
	}
	if raw, err := m.systemClient.ReadVaultFile(appsConfigVaultFile); err == nil {
		var cfg AppsConfig
		if json.Unmarshal(raw, &cfg) == nil {
			cfg = migrateLegacyBuiltInSources(cfg)
			m.mu.Lock()
			m.cfg = cfg
			m.mu.Unlock()
		}
	}
	if raw, err := m.systemClient.ReadVaultFile(appsInstalledVaultFile); err == nil {
		var list []*InstalledApp
		if json.Unmarshal(raw, &list) == nil {
			m.mu.Lock()
			for _, app := range list {
				if app != nil && app.ID != "" {
					NormalizeManifestWindows(&app.Manifest)
					if len(app.Icons) == 0 {
						seedDir := filepath.Join(m.seedDir, app.ID)
						if mfRaw, err := os.ReadFile(filepath.Join(seedDir, "puq-app.json")); err == nil {
							var seedMF AppManifest
							if json.Unmarshal(mfRaw, &seedMF) == nil {
								NormalizeManifestWindows(&seedMF)
								app.Manifest.Windows = seedMF.Windows
								app.Icons = loadSeedIconsMap(seedDir, seedMF)
							}
						}
					}
					if len(app.IconData) == 0 {
						if iconData, iconType := readSeedIcon(filepath.Join(m.seedDir, app.ID), app.Manifest.Icon); len(iconData) > 0 {
							app.IconData = iconData
							app.IconMediaType = iconType
						}
					}
					m.installed[app.ID] = app
				}
			}
			m.mu.Unlock()
		}
	}
	m.loadStorageLedgerFromVault()
	m.syncAllInstalledFootprints()
}

func (m *Manager) saveConfigToVault() {
	if m.systemClient == nil {
		return
	}
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	_ = m.systemClient.WriteVaultFile(appsConfigVaultFile, append(raw, '\n'))
}

func (m *Manager) saveInstalledToVault() {
	if m.systemClient == nil {
		return
	}
	m.mu.RLock()
	list := make([]*InstalledApp, 0, len(m.installed))
	for _, app := range m.installed {
		list = append(list, app)
	}
	m.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	raw, _ := json.MarshalIndent(list, "", "  ")
	_ = m.systemClient.WriteVaultFile(appsInstalledVaultFile, append(raw, '\n'))
}

func (m *Manager) updateStoredApp(app *InstalledApp) {
	m.mu.Lock()
	m.installed[app.ID] = app
	m.syncInstalledAppFootprintLocked(app)
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.saveStorageLedgerToVault()
}

func (m *Manager) collectUsedPorts(excludeAppID string) map[int]string {
	used := make(map[int]string)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, app := range m.installed {
		if id == excludeAppID {
			continue
		}
		for _, ap := range app.AssignedPorts {
			used[ap.HostPort] = id
		}
	}
	return used
}

func (m *Manager) toPublicView(ctx context.Context, app *InstalledApp) PublicAppView {
	NormalizeManifestWindows(&app.Manifest)
	health := app.Health
	if app.Status == "running" {
		if app.Manifest.ExecutionMode == "per-user-instance" {
			health = "ok"
		} else if ok, _ := NewAppSocketClient(m.RuntimePathsFor(app.ID).AppSocket).Health(ctx); ok {
			health = "ok"
		}
	}
	hasIcon := len(app.IconData) > 0 || len(app.Icons) > 0
	if !hasIcon {
		if d, _ := readSeedIcon(filepath.Join(m.seedDir, app.ID), app.Manifest.Icon); len(d) > 0 {
			hasIcon = true
		}
	}
	iconURL := ""
	if hasIcon {
		iconURL = "/api/v1/apps/" + app.ID + "/icon"
	}
	src := app.Source
	if src == "" {
		src = "official"
	}

	services := make([]ServiceContainerView, 0, len(app.Compose.Services))
	if len(app.Compose.Services) > 0 {
		ctrBySvc := make(map[string]docker.ContainerSummary)
		if app.Manifest.ExecutionMode != "per-user-instance" && m.daemon != nil && m.engine != nil && m.daemon.Status(ctx).State == "running" {
			if ctrs, err := m.engine.ListContainers(ctx, true, "puqnas.app_id="+app.ID); err == nil {
				for _, ctr := range ctrs {
					if svcLabel := ctr.Labels["com.docker.compose.service"]; svcLabel != "" {
						ctrBySvc[svcLabel] = ctr
					}
				}
			}
		}
		for svcName, svc := range app.Compose.Services {
			role := "worker"
			if svcName == app.Manifest.PrimaryService {
				role = "primary"
			}
			sv := ServiceContainerView{
				Name:  svcName,
				Role:  role,
				Image: svc.Image,
				State: app.Status,
			}
			if ctr, ok := ctrBySvc[svcName]; ok {
				if len(ctr.ID) >= 12 {
					sv.ContainerID = ctr.ID[:12]
				}
				sv.State = ctr.State
				sv.Status = ctr.Status
			}
			services = append(services, sv)
		}
		sort.Slice(services, func(i, j int) bool {
			if services[i].Role != services[j].Role {
				return services[i].Role == "primary"
			}
			return services[i].Name < services[j].Name
		})
	}

	dataMissing := false
	repairNeeded := false
	repairReason := ""
	storageBroken := false
	storageReadOnly := false
	storageError := ""
	for _, sl := range app.Manifest.StorageSlots {
		hp := app.SlotVolumes[sl.ID]
		if hp == "" {
			dataMissing = true
			repairNeeded = true
			repairReason = fmt.Sprintf("Storage slot %q path is missing", sl.ID)
			break
		}
		if volID := storage.ExtractManagedVolumeID(hp); volID != "" {
			st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", volID))
			if !st.Mounted {
				storageBroken = true
				storageError = fmt.Sprintf("Storage slot %q volume is crashed or unmounted", sl.ID)
				dataMissing = true
				repairNeeded = true
				repairReason = storageError
				health = "storage_error"
				break
			}
			if st.ReadOnly {
				storageBroken = true
				storageReadOnly = true
				storageError = fmt.Sprintf("Storage slot %q volume is mounted read-only (I/O error)", sl.ID)
				repairNeeded = true
				repairReason = storageError
				health = "storage_error"
				break
			}
		}
		fi, err := os.Stat(hp)
		if err != nil || !fi.IsDir() {
			dataMissing = true
			repairNeeded = true
			repairReason = fmt.Sprintf("Storage slot %q directory is missing (%s)", sl.ID, hp)
			break
		}
	}
	if !repairNeeded && app.Status == "error" {
		repairNeeded = true
		repairReason = app.LastError
		if repairReason == "" {
			repairReason = "Application is in error state"
		}
	}
	if !repairNeeded && app.Status == "running" && app.Manifest.ExecutionMode != "per-user-instance" && m.daemon.Status(ctx).State == "running" {
		for _, sv := range services {
			if sv.ContainerID == "" || sv.State != "running" {
				repairNeeded = true
				health = "broken"
				stateDesc := sv.State
				if sv.ContainerID == "" {
					stateDesc = "missing"
				}
				repairReason = fmt.Sprintf("Container for service %q is %s", sv.Name, stateDesc)
				break
			}
		}
	}

	return PublicAppView{
		ID:               app.ID,
		Name:             app.Name,
		Version:          app.Version,
		Category:         app.Manifest.Category,
		Developer:        app.Manifest.Developer,
		Description:      app.Manifest.Description,
		ExecutionMode:    app.Manifest.ExecutionMode,
		Status:           app.Status,
		Health:           health,
		DockerAccess:     app.Manifest.DockerAccess,
		HasIcon:          hasIcon,
		IconURL:          iconURL,
		Windows:          app.Manifest.Windows,
		WindowOpenModes:  app.WindowOpenModes,
		AutoUpdateMode:   app.AutoUpdateMode,
		IdleSleepMinutes: effectiveIdleSleepMinutes(app),
		Services:         services,
		StorageSlots:     app.Manifest.StorageSlots,
		SlotVolumeIDs:    app.SlotVolumeIDs,
		AssignedPorts:    app.AssignedPorts,
		AssignedGPUs:     app.AssignedGPUs,
		HardwareBindings: app.HardwareBindings,
		HasRollback:      app.RollbackSnapshot != nil,
		Permissions:      app.Manifest.Permissions,
		ConfigSchema:     app.Manifest.ConfigSchema,
		ConfigValues:     SanitizeConfigValuesForView(app.Manifest.ConfigSchema, app.ConfigValues),
		ScreenshotURLs:   m.installedScreenshotURLs(app),
		ReleaseNotes:     app.Manifest.ReleaseNotes,
		Beta:             app.Manifest.Beta,
		Source:           src,
		SourceType:       inferInstalledSourceType(app.SourceType, src),
		InstalledAt:      app.InstalledAt,
		LastError:        app.LastError,
		DataMissing:      dataMissing,
		RepairNeeded:     repairNeeded,
		RepairReason:     repairReason,
		StorageBroken:    storageBroken,
		StorageReadOnly:  storageReadOnly,
		StorageError:     storageError,
	}
}

func (m *Manager) cleanupCancelledInstall(appID string) {
	cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	paths := m.RuntimePathsFor(appID)
	if m.engine != nil {
		if _, err := os.Stat(paths.ComposeFile); err == nil {
			_ = m.engine.ComposeDown(cleanCtx, "puqapp-"+appID, paths.ComposeFile, false)
		}
		if ctrs, err := m.engine.ListContainers(cleanCtx, true, "puqnas.app_id="+appID); err == nil {
			for _, c := range ctrs {
				_ = m.engine.RemoveContainer(cleanCtx, c.ID, true)
			}
		}
	}
	m.stopAppRuntime(cleanCtx, appID)
	_ = os.RemoveAll(paths.BaseDir)
}

// UpdateAppConfig validates and applies updated config_schema values for an installed application.
func (m *Manager) UpdateAppConfig(ctx context.Context, appID string, values map[string]any) (PublicAppView, error) {
	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	if len(app.Manifest.ConfigSchema) == 0 {
		return PublicAppView{}, errors.New("application does not declare configurable config_schema settings")
	}
	m.startOpProgress(appID, app.Name, "configure", 2, "validating", "Validating and applying configuration...")
	normalized, err := NormalizeAndValidateConfigValues(app.Manifest.ConfigSchema, values, app.ConfigValues)
	if err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	app.ConfigValues = normalized
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if app.Status == "running" {
		m.appendOpLog(appID, "Recreating containers with updated configuration...")
		if app.Manifest.ExecutionMode == "per-user-instance" {
			m.StopAllUserInstances(ctx, appID, false)
		}
		if err := m.deployAndStartApp(ctx, app); err != nil {
			app.LastError = err.Error()
			m.updateStoredApp(app)
			m.failOpProgress(appID, err)
			return m.toPublicView(ctx, app), err
		}
	}
	m.updateStoredApp(app)
	m.appendAppLog(app.ID, "INFO", "Updated application configuration for %s", app.ID)
	m.completeOpProgress(appID, "Application configuration updated.")
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "config_updated"})
	return m.toPublicView(ctx, app), nil
}

func (m *Manager) installedScreenshotURLs(app *InstalledApp) []string {
	if app == nil {
		return nil
	}
	count := len(app.Screenshots)
	if count == 0 {
		count = len(app.Manifest.Screenshots)
	}
	if count == 0 {
		return nil
	}
	urls := make([]string, 0, count)
	for i := 0; i < count; i++ {
		urls = append(urls, fmt.Sprintf("/api/v1/apps/%s/screenshot?idx=%d", app.ID, i))
	}
	return urls
}

// GetInstalledScreenshot returns screenshot image bytes and media type for an installed application.
func (m *Manager) GetInstalledScreenshot(ctx context.Context, appID string, idx int) ([]byte, string, error) {
	if idx < 0 {
		return nil, "", os.ErrNotExist
	}
	app, ok := m.GetInstalled(appID)
	if ok && idx < len(app.Screenshots) && len(app.Screenshots[idx].Data) > 0 {
		return app.Screenshots[idx].Data, app.Screenshots[idx].MediaType, nil
	}
	return m.GetCatalogScreenshot(ctx, appID, idx)
}

func inferInstalledSourceType(storedType, sourceName string) string {
	if storedType != "" {
		return storedType
	}
	lower := strings.ToLower(strings.TrimSpace(sourceName))
	switch {
	case lower == "" || lower == "official" || lower == "puq software official":
		return "official"
	case lower == "puq-nas dev" || lower == "puq software dev" || strings.Contains(lower, "dev"):
		return "dev"
	case strings.Contains(lower, "manual"):
		return "manual"
	default:
		return "custom"
	}
}

func migrateLegacyBuiltInSources(cfg AppsConfig) AppsConfig {
	if len(cfg.PackageSources) == 0 {
		return cfg
	}
	filtered := make([]PackageSource, 0, len(cfg.PackageSources))
	for _, src := range cfg.PackageSources {
		trimmed := strings.TrimSpace(src.URL)
		if strings.EqualFold(trimmed, DefaultDevCatalogURL) {
			cfg.DeveloperMode = true
			continue
		}
		if strings.EqualFold(trimmed, DefaultOfficialCatalogURL) {
			continue
		}
		filtered = append(filtered, src)
	}
	cfg.PackageSources = filtered
	return cfg
}

func normalizeAppsSettings(cfg AppsConfig) AppsConfig {
	if !cfg.SettingsInitialized {
		cfg.NotifyDesktop = true
	}
	if cfg.AutoUpdatePolicy == "" {
		cfg.AutoUpdatePolicy = "important"
	}
	if cfg.PackageAutoUpdate == nil {
		cfg.PackageAutoUpdate = map[string]string{}
	}
	if cfg.PackageSources == nil {
		cfg.PackageSources = []PackageSource{}
	}
	return cfg
}

func readSeedIcon(dir, manifestIcon string) ([]byte, string) {
	cands := []string{}
	if manifestIcon != "" {
		cands = append(cands, filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(manifestIcon, "./"))))
	}
	cands = append(cands,
		filepath.Join(dir, "assets", "icon.svg"),
		filepath.Join(dir, "assets", "icon.png"),
	)
	for _, p := range cands {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		lower := strings.ToLower(p)
		if strings.HasSuffix(lower, ".svg") && ValidateSafeSVG(raw) == nil {
			return raw, "image/svg+xml"
		}
		if strings.HasSuffix(lower, ".png") {
			return raw, "image/png"
		}
	}
	return nil, ""
}

func validatePackageSourceURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || strings.ToLower(u.Scheme) != "https" || u.Hostname() == "" {
		return fmt.Errorf("package source URL %q must use https:// with a valid host", rawURL)
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("package source host %q is not allowed", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("package source IP %q is not allowed", host)
		}
	}
	return nil
}

func ensureSubvol(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil
	}
	if btrfsBin, err := exec.LookPath("btrfs"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, btrfsBin, "subvolume", "create", "--", path).CombinedOutput(); err == nil {
			_ = os.Chmod(path, 0o750)
			return nil
		} else if !strings.Contains(strings.ToLower(string(out)), "not a btrfs") {
			if _, statErr := os.Stat(path); statErr == nil {
				return nil
			}
		}
	}
	return os.MkdirAll(path, 0o750)
}

func removeSubvolumeOrDir(path string) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return
	}
	if btrfsBin, err := exec.LookPath("btrfs"); err == nil {
		var subvols []string
		_ = filepath.WalkDir(path, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || !d.IsDir() {
				return nil
			}
			info, err := os.Lstat(p)
			if err != nil {
				return nil
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Ino == 256 {
				subvols = append(subvols, p)
			}
			return nil
		})
		sort.Slice(subvols, func(i, j int) bool {
			di := strings.Count(subvols[i], string(os.PathSeparator))
			dj := strings.Count(subvols[j], string(os.PathSeparator))
			if di != dj {
				return di > dj
			}
			return len(subvols[i]) > len(subvols[j])
		})
		for _, sv := range subvols {
			ctx1, cancel1 := context.WithTimeout(context.Background(), 15*time.Second)
			_ = exec.CommandContext(ctx1, btrfsBin, "property", "set", "-ts", sv, "ro", "false").Run()
			cancel1()
			ctx2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
			_ = exec.CommandContext(ctx2, btrfsBin, "subvolume", "delete", "--", sv).Run()
			cancel2()
		}
	}
	_ = os.RemoveAll(path)
}

func randomHexToken(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SetAppLogDir overrides the directory where app-center and per-app lifecycle logs are written.
func (m *Manager) SetAppLogDir(dir string) {
	m.appLogMu.Lock()
	defer m.appLogMu.Unlock()
	m.appLogDir = dir
}

func (m *Manager) appendAppLog(source, level, format string, args ...any) {
	m.appLogMu.Lock()
	dir := m.appLogDir
	m.appLogMu.Unlock()
	if strings.TrimSpace(dir) == "" {
		return
	}
	cleanSource := strings.TrimSpace(source)
	if cleanSource == "" || !validAppIDRe.MatchString(cleanSource) {
		cleanSource = "app-center"
	}
	lvl := strings.ToUpper(strings.TrimSpace(level))
	if lvl == "" {
		lvl = "INFO"
	}
	msg := svc.Redact(fmt.Sprintf(format, args...))
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().UTC().Format(time.RFC3339), lvl, msg)

	m.appLogMu.Lock()
	defer m.appLogMu.Unlock()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, cleanSource+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

func (m *Manager) recordKnownAppImages(app *InstalledApp) {
	if app == nil {
		return
	}
	m.mu.Lock()
	seen := make(map[string]bool, len(m.cfg.KnownAppImages))
	for _, img := range m.cfg.KnownAppImages {
		if img != "" {
			seen[img] = true
		}
	}
	added := false
	for _, svc := range app.Compose.Services {
		ref := strings.TrimSpace(svc.Image)
		if ref != "" && !seen[ref] {
			seen[ref] = true
			m.cfg.KnownAppImages = append(m.cfg.KnownAppImages, ref)
			added = true
		}
	}
	m.mu.Unlock()
	if added {
		m.saveConfigToVault()
	}
}
