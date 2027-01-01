// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/puqcloud/puq-nas/internal/drivers"
	"github.com/puqcloud/puq-nas/internal/events"
	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/notifications"
	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/system/fancontrol"
	"github.com/puqcloud/puq-nas/internal/update"
	"github.com/puqcloud/puq-nas/internal/version"
)

// DefaultAddr is the default listening address for the PUQ-NAS management web service.
const DefaultAddr = ":3035"

const (
	sessionCookieName    = "puqnas_session"
	appSessionCookieName = "puqnas_app_session"
)

// Server wraps the HTTP/HTTPS management API and embedded SPA handler.
type Server struct {
	httpServer         *http.Server
	mode               string
	stage              string
	startedAt          time.Time
	installer          *installer.Manager
	runtime            *runtime.Manager
	storage            *storage.Manager
	supervisor           *supervisor.Client
	powerPreflightHook   func() storage.PowerPreflight
	sessionValidator     func(token string) (username string, mustChange bool, ok bool)
	sessionInfoValidator func(token string) runtime.ValidatedSession
	events               *events.Hub
	notifications      *notifications.Store
	sampler            *system.TelemetrySampler
	deviceCollector    *system.DeviceCollector
	deviceProbeOpts    system.DeviceProbeOptions
	sensorCollector    *system.SensorCollector
	sensorAlarms       *system.SensorAlarmEngine
	fanController      *fancontrol.Controller
	drivers            *drivers.Manager
	updater                  *update.Manager
	remoteStorage            *remotestorage.Manager
	remoteStorageMu          sync.Mutex
	remoteStorageMountedOnce atomic.Bool
	vmHTTP                   *http.Client
	appsHTTP                 *http.Client
	recoveryMD0Dir           string
	bootID             string
	stopCh             chan struct{}
	startOnce          sync.Once
	tlsMux             *httpTLSMux
	storageInitActive  atomic.Bool
	storageInitPhase   atomic.Value
	bootUSBMu          sync.Mutex
	bootUSBProgress    BootUSBFlashProgress
	pbsInstallMu       sync.Mutex
	pbsInstallRunning  bool
	pbsInstallDone     chan struct{}
	pbsInstallErr      error
}

// NewServer constructs a configured Server instance for installer, recovery, or runtime modes.
func NewServer(addr string, stage string, staticFS fs.FS) *Server {
	return newServerWithMode(addr, stage, staticFS, nil, "all")
}

// NewRuntimeServer constructs an HTTPS-ready puqnasd Server wired to a Stage 1/2 runtime Manager.
func NewRuntimeServer(addr string, staticFS fs.FS, rt *runtime.Manager) *Server {
	return newServerWithMode(addr, "1", staticFS, rt, "all")
}

// NewSystemServiceServer constructs an internal UDS Server dedicated to Stage 1/2 runtime, auth, vault, updates, and host power.
func NewSystemServiceServer(rt *runtime.Manager) *Server {
	return newServerWithMode("", "1", nil, rt, "system")
}

// NewStorageCoreServer constructs an internal UDS Server dedicated to storage, cache, hot-spare, and notifications.
func NewStorageCoreServer(rt *runtime.Manager) *Server {
	return newServerWithMode("", "2", nil, rt, "core")
}

// NewStorageMaintServer constructs an internal UDS Server dedicated to heavy storage maintenance (scrub, dedup, balance, benchmark, wipe, locations).
func NewStorageMaintServer(rt *runtime.Manager) *Server {
	return newServerWithMode("", "2", nil, rt, "maint")
}

// NewFilesServiceServer constructs an internal UDS Server dedicated to File Manager, FTP/FTPS, mDNS, WS-Discovery, and external USB drives.
func NewFilesServiceServer(rt *runtime.Manager) *Server {
	return newServerWithMode("", "2", nil, rt, "files")
}

// NewLogsServiceServer constructs an internal UDS Server dedicated to Log Center ingestion, rotation, and queries.
func NewLogsServiceServer(rt *runtime.Manager) *Server {
	return newServerWithMode("", "2", nil, rt, "logs")
}

func newServerWithMode(addr string, stage string, staticFS fs.FS, rt *runtime.Manager, mode string) *Server {
	if addr == "" {
		addr = DefaultAddr
	}
	if stage == "" {
		stage = "1"
	}
	if mode == "" {
		mode = "all"
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	srv := &Server{
		mode:           mode,
		stage:          stage,
		startedAt:      time.Now().UTC(),
		installer:      installer.NewManager(),
		runtime:        rt,
		events:          hub,
		sampler:         system.NewTelemetrySampler(),
		deviceCollector: system.NewDeviceCollector(),
		recoveryMD0Dir:  "/mnt/md0",
		bootID:         readBootID(),
		stopCh:         make(chan struct{}),
	}

	mux.HandleFunc("GET /healthz", srv.handleHealthz)
	mux.HandleFunc("GET /api/v1/version", srv.handleVersion)
	mux.HandleFunc("GET /api/v1/installer/preflight", srv.handlePreflight)

	switch stage {
	case "installer":
		mux.HandleFunc("GET /api/v1/installer/sources", srv.handleInstallerSources)
		mux.HandleFunc("GET /api/v1/installer/online-manifest", srv.handleInstallerOnlineManifest)
		mux.HandleFunc("POST /api/v1/installer/key/generate", srv.handleInstallerKeyGenerate)
		mux.HandleFunc("GET /api/v1/installer/key/download", srv.handleInstallerKeyDownload)
		mux.HandleFunc("POST /api/v1/installer/upload", srv.handleInstallerUpload)
		mux.HandleFunc("POST /api/v1/installer/start", srv.handleInstallerStart)
		mux.HandleFunc("GET /api/v1/installer/status", srv.handleInstallerStatus)
		mux.HandleFunc("POST /api/v1/installer/reboot", srv.handleInstallerReboot)
	case "recovery":
		mux.HandleFunc("POST /api/v1/recovery/reset-admin-password", srv.handleRecoveryResetAdmin)
		mux.HandleFunc("POST /api/v1/installer/reboot", srv.handleInstallerReboot)
	default:
		if srv.runtime == nil {
			srv.runtime = runtime.NewManager("/mnt/md0", "")
		}
		if mode == "core" {
			srv.storageInitActive.Store(true)
			srv.storageInitPhase.Store("Starting storage service & scanning disks...")
		}
		isStorageRole := mode == "all" || mode == "core" || mode == "maint" || mode == "files" || mode == "logs"
		if isStorageRole {
			srv.storage = storage.NewManager(srv.runtime)
			if mode == "core" {
				srv.storage.SetFileServicesRole("core")
				srv.storage.SetFilesPeerSocket(defaultFilesSocket)
			} else if mode == "files" {
				srv.storage.SetFileServicesRole("files")
			}
			if mode == "maint" || mode == "files" || mode == "logs" {
				srv.storage.SetCorePeerSocket("/run/puqnas/sockets/storage.sock")
			}
			srv.notifications = notifications.NewStore(srv.runtime, func() {
				srv.events.Publish("notifications.updated", nil)
			})
			srv.storage.SetOnChangeHook(func(reason, severity, title, detail string) {
				if reason == "job_progress" {
					srv.events.Publish("job.progress", map[string]string{"pool_id": detail})
					return
				}
				srv.events.Publish("storage.changed", map[string]string{"reason": reason})
				if title != "" && srv.notifications != nil {
					srv.notifications.Add("Storage", reason, severity, title, detail, detail, "storage-manager", "storage")
				}
			})
			appsEngineClient := svc.SharedUnixHTTPClient("/run/puqnas/sockets/apps.sock", 60*time.Second)
			srv.storage.SetAppsEngineNotifier(func(ctx context.Context, action, volumeID string, detached bool) error {
				if _, err := os.Stat("/run/puqnas/sockets/apps.sock"); err != nil {
					return nil
				}
				endpoint := "http://unix/internal/v1/engine/reconcile"
				if action == "quiesce" {
					endpoint = "http://unix/internal/v1/engine/quiesce"
				}
				raw, _ := json.Marshal(map[string]any{
					"volume_id": volumeID,
					"detached":  detached,
				})
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := appsEngineClient.Do(req)
				if err != nil {
					return err
				}
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode >= 400 {
					body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
					return fmt.Errorf("apps engine %s HTTP %d: %s", action, res.StatusCode, strings.TrimSpace(string(body)))
				}
				return nil
			})
			vmEngineClient := svc.SharedUnixHTTPClient("/run/puqnas/sockets/vm.sock", 15*time.Second)
			srv.storage.SetVMEngineNotifier(func(ctx context.Context, volumeID string) error {
				if _, err := os.Stat("/run/puqnas/sockets/vm.sock"); err != nil {
					return nil
				}
				raw, _ := json.Marshal(map[string]any{
					"volume_id": volumeID,
				})
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/vms/quiesce-volume", bytes.NewReader(raw))
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := vmEngineClient.Do(req)
				if err != nil {
					return nil
				}
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode >= 400 {
					body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
					return fmt.Errorf("vm engine quiesce HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
				}
				return nil
			})
			srv.drivers = drivers.NewManager(srv.runtime, drivers.ManagerOptions{
				ResolveSystemAppsDir: func() (string, error) {
					return srv.storage.ResolveConfiguredRoleDir(storage.RoleSystemApps)
				},
				ResolveTempStorageDir: func() (string, error) {
					return srv.storage.ResolveConfiguredRoleDir(storage.RoleTempStorage)
				},
				ResolveDockerSocket: func() string {
					return "/run/puqnas/docker/docker.sock"
				},
				OnChange: func(reason, severity, title, detail string) {
					srv.events.Publish("storage.changed", map[string]string{"reason": reason})
					if title != "" && srv.notifications != nil {
						srv.notifications.Add("System Event", reason, severity, title, detail, detail, "control-panel", "drivers")
					}
				},
				OnProgress: func(op drivers.DriverOperationProgress) {
					srv.events.Publish("drivers.progress", op)
					st := jobs.StatusRunning
					switch op.State {
					case "completed":
						st = jobs.StatusCompleted
					case "failed":
						st = jobs.StatusFailed
					case "cancelled":
						st = jobs.StatusCancelled
					}
					jobs.MirrorJob(jobs.Job{
						ID:          "driver-" + op.DriverID,
						Zone:        jobs.ZoneSystem,
						Title:       fmt.Sprintf("Driver %s (%s)", op.Operation, op.DriverName),
						Phase:       op.Phase,
						Type:        "driver_" + op.Operation,
						Service:     "drivers",
						Target:      op.DriverID,
						Status:      st,
						Progress:    op.Percent,
						SpeedBps:    op.SpeedBytesPerSec,
						Cancellable: op.CanCancel,
						Logs:        op.Logs,
						Error:       op.Error,
						CreatedAt:   op.StartedAt,
						StartedAt:   op.StartedAt,
						UpdatedAt:   op.UpdatedAt,
					})
					if op.State == "completed" || op.State == "failed" || op.State == "cancelled" {
						srv.events.Publish("storage.changed", map[string]string{"reason": "driver_operation_" + op.State})
					}
				},
			})
		}

		if mode == "all" || mode == "system" {
			srv.initSensorsAndFans()
			srv.initOnlineUpdater()
			srv.runtime.SetOnUnlockHook(func(passphrase string) {
				if srv.notifications != nil {
					_ = srv.notifications.LoadFromVault()
				}
				if srv.updater != nil {
					_ = srv.updater.LoadFromVault()
				}
				srv.loadSensorsAndFansFromVault()
				if srv.storage != nil {
					srv.storage.AutoMountNativePools(passphrase)
				}
				if srv.drivers != nil {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					srv.drivers.ActivateInstalledDrivers(ctx)
					cancel()
				}
				if srv.notifications != nil {
					srv.notifications.Add(
						"System Event",
						"system-unlock",
						"info",
						"System vault unlocked",
						"Stage 2 services and encrypted storage pools are active.",
						"LUKS2 vault unlocked and system partitions verified.",
						"storage-manager",
						"overview",
					)
				}
				if srv.supervisor != nil {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = srv.supervisor.NotifyStage(ctx, 2)
					cancel()
				}
				srv.events.Publish("storage.changed", map[string]string{"reason": "unlocked"})
			})
		}

		if mode == "core" {
			srv.storageInitActive.Store(true)
			srv.storageInitPhase.Store("Starting storage service & scanning disks...")
		}
		if mode == "all" || mode == "core" {
			mux.HandleFunc("GET /api/v1/notifications", srv.handleNotificationsList)
			mux.HandleFunc("POST /api/v1/notifications/read", srv.handleNotificationsMarkRead)
			mux.HandleFunc("DELETE /api/v1/notifications", srv.handleNotificationsClear)
			srv.registerNotificationRoutes(mux)

			mux.HandleFunc("GET /api/v1/storage/overview", srv.handleStorageOverview)
			mux.HandleFunc("POST /api/v1/storage/plan", srv.handleStoragePlan)
			mux.HandleFunc("POST /api/v1/storage/pools", srv.handleStorageCreatePool)
			mux.HandleFunc("PUT /api/v1/storage/pools/{id}/settings", srv.handleStorageUpdatePoolSettings)
			mux.HandleFunc("DELETE /api/v1/storage/pools/{id}", srv.handleStorageRemovePool)
			mux.HandleFunc("POST /api/v1/storage/pools/{id}/add-drive", srv.handleStorageAddDrivePool)
			mux.HandleFunc("POST /api/v1/storage/pools/{id}/replace-drive", srv.handleStorageReplaceDrivePool)
			mux.HandleFunc("POST /api/v1/storage/pools/{id}/change-raid", srv.handleStorageChangeRAIDPool)
			mux.HandleFunc("POST /api/v1/storage/pools/{id}/expand", srv.handleStorageExpandPool)
			mux.HandleFunc("POST /api/v1/storage/pools/{id}/repair", srv.handleStorageRepairPool)
			mux.HandleFunc("POST /api/v1/storage/volumes", srv.handleStorageCreateVolume)
			mux.HandleFunc("PATCH /api/v1/storage/volumes/{id}", srv.handleStorageUpdateVolume)
			mux.HandleFunc("DELETE /api/v1/storage/volumes/{id}", srv.handleStorageRemoveVolume)
			mux.HandleFunc("GET /api/v1/storage/volumes/{id}/usage", srv.handleStorageVolumeUsage)
			mux.HandleFunc("POST /api/v1/storage/volumes/{id}/expand", srv.handleStorageExpandVolume)
			mux.HandleFunc("POST /api/v1/storage/volumes/{id}/mount", srv.handleStorageMountVolume)
			mux.HandleFunc("GET /api/v1/storage/settings", srv.handleStorageGetSettings)
			mux.HandleFunc("PUT /api/v1/storage/settings", srv.handleStorageUpdateSettings)
			mux.HandleFunc("GET /api/v1/storage/hot-spares", srv.handleStorageListHotSpares)
			mux.HandleFunc("POST /api/v1/storage/hot-spares", srv.handleStorageAssignHotSpare)
			mux.HandleFunc("PUT /api/v1/storage/hot-spares/{name}", srv.handleStorageUpdateHotSpare)
			mux.HandleFunc("DELETE /api/v1/storage/hot-spares/{name}", srv.handleStorageRemoveHotSpare)
			mux.HandleFunc("GET /api/v1/storage/cache", srv.handleStorageCacheList)
			mux.HandleFunc("POST /api/v1/storage/cache", srv.handleStorageCacheCreate)
			mux.HandleFunc("DELETE /api/v1/storage/cache/{id}", srv.handleStorageCacheRemove)
			mux.HandleFunc("POST /api/v1/storage/cache/{id}/repair", srv.handleStorageCacheRepair)
			mux.HandleFunc("POST /api/v1/storage/cache/advisor", srv.handleStorageCacheAdvisor)
			mux.HandleFunc("GET /api/v1/storage/cache/advisor/status", srv.handleStorageCacheAdvisorStatus)
			mux.HandleFunc("POST /api/v1/storage/cache/advisor/analyze", srv.handleStorageCacheAdvisorAnalyze)
			mux.HandleFunc("GET /api/v1/storage/cache/advisor/report", srv.handleStorageCacheAdvisorReport)
			mux.HandleFunc("POST /api/v1/storage/disks/{name}/locate", srv.handleStorageDriveLocate)
			mux.HandleFunc("GET /api/v1/storage/disks/{name}/write-cache", srv.handleStorageDriveWriteCacheGet)
			mux.HandleFunc("PUT /api/v1/storage/disks/{name}/write-cache", srv.handleStorageDriveWriteCachePut)
			mux.HandleFunc("POST /api/v1/storage/disks/{name}/deactivate", srv.handleStorageDiskDeactivate)
			mux.HandleFunc("POST /api/v1/storage/disks/{name}/activate", srv.handleStorageDiskActivate)
			mux.HandleFunc("POST /api/v1/storage/disks/{name}/usb-mode", srv.handleStorageDiskUSBMode)
			mux.HandleFunc("POST /api/v1/storage/foreign/unlock", srv.handleStorageForeignUnlock)
			mux.HandleFunc("POST /api/v1/storage/foreign/adopt", srv.handleStorageForeignAdopt)
			mux.HandleFunc("POST /api/v1/storage/system-raid/sync", srv.handleStorageSyncSystemRAID)
			srv.registerSharedFolderRoutes(mux)
			srv.registerFileServiceRoutes(mux)
			srv.registerStoragePersonalRoutes(mux)
			srv.registerDriverRoutes(mux)

			mux.HandleFunc("GET /internal/v1/power/preflight", srv.handleInternalPowerPreflight)
			mux.HandleFunc("POST /internal/v1/storage/reconcile", srv.handleInternalStorageReconcile)
			mux.HandleFunc("POST /internal/v1/storage/auto-replace", srv.handleInternalStorageAutoReplace)
			mux.HandleFunc("GET /internal/v1/storage/shared-folders/{ref}/path", srv.handleInternalSharedFolderPath)
			mux.HandleFunc("POST /internal/v1/file-services/reconcile", srv.handleInternalFileServicesReconcile)
			mux.HandleFunc("DELETE /internal/v1/storage/users/{username}/home", srv.handleInternalDeleteUserHome)
			mux.HandleFunc("POST /internal/v1/notifications", srv.handleInternalNotificationAdd)
			mux.HandleFunc("GET /internal/v1/storage/startup-status", srv.handleInternalStorageStartupStatus)
			if mode == "core" || mode == "all" {
				mux.HandleFunc("GET /internal/v1/storage/overview-cached", srv.handleInternalStorageOverviewCached)
			}
			if mode == "core" {
				mux.HandleFunc("GET /internal/v1/storage/locations", srv.handleInternalStorageLocations)
				mux.HandleFunc("POST /internal/v1/storage/jobs/run", srv.handleInternalStorageJobRun)
			} else {
				srv.registerStorageMaintRoutes(mux)
				srv.registerFileManagerRoutes(mux)
				srv.registerLogCenterRoutes(mux)
				mux.HandleFunc("POST /api/v1/storage/external/{name}/mount", srv.handleStorageExternalMount)
				mux.HandleFunc("POST /api/v1/storage/external/{name}/eject", srv.handleStorageExternalEject)
			}
		}
		if mode == "maint" {
			srv.registerStorageMaintRoutes(mux)
		}
		if mode == "files" {
			srv.registerFilesOnlyRoutes(mux)
		}
		if mode == "logs" {
			srv.registerLogsOnlyRoutes(mux)
		}

		if mode == "all" || mode == "system" {
			mux.HandleFunc("POST /api/v1/auth/verify-password", srv.handleAuthVerifyPassword)
			mux.HandleFunc("GET /api/v1/system/state", srv.handleSystemState)
			mux.HandleFunc("GET /api/v1/system/telemetry", srv.handleSystemTelemetry)
			mux.HandleFunc("GET /api/v1/system/info", srv.handleSystemInfo)
			mux.HandleFunc("GET /api/v1/system/tasks", srv.handleSystemTasks)
			mux.HandleFunc("POST /api/v1/system/tasks/{pid}/end", srv.handleSystemTaskEnd)
			mux.HandleFunc("GET /api/v1/system/monitor/settings", srv.handleMonitorSettings)
			mux.HandleFunc("PUT /api/v1/system/monitor/settings", srv.handleMonitorSettings)
			mux.HandleFunc("POST /api/v1/stage1/unlock", srv.handleStage1Unlock)
			mux.HandleFunc("POST /api/v1/auth/login", srv.handleAuthLogin)
			mux.HandleFunc("POST /api/v1/auth/logout", srv.handleAuthLogout)
			mux.HandleFunc("POST /api/v1/auth/change-password", srv.handleAuthChangePassword)
			mux.HandleFunc("DELETE /api/v1/auth/sessions/{id}", srv.handleAuthRevokeSession)
			mux.HandleFunc("GET /api/v1/user/preferences", srv.handleGetUserPreferences)
			mux.HandleFunc("PUT /api/v1/user/preferences", srv.handleUpdateUserPreferences)
			mux.HandleFunc("POST /api/v1/system/update/apply", srv.handleSystemUpdateApply)
			mux.HandleFunc("GET /api/v1/system/update/online", srv.handleSystemOnlineUpdateStatus)
			mux.HandleFunc("PUT /api/v1/system/update/online/config", srv.handleSystemOnlineUpdateConfig)
			mux.HandleFunc("POST /api/v1/system/update/online/check", srv.handleSystemOnlineUpdateCheck)
			mux.HandleFunc("POST /api/v1/system/update/online/download-os", srv.handleSystemOnlineUpdateDownloadOS)
			mux.HandleFunc("POST /api/v1/system/update/online/download-boot-usb", srv.handleSystemOnlineUpdateDownloadBootUSB)
			mux.HandleFunc("POST /api/v1/system/update/online/download-all", srv.handleSystemOnlineUpdateDownloadAll)
			mux.HandleFunc("POST /api/v1/system/update/online/cancel", srv.handleSystemOnlineUpdateCancel)
			mux.HandleFunc("DELETE /api/v1/system/update/pending", srv.handleSystemPendingUpdateClear)
			mux.HandleFunc("POST /api/v1/system/boot-usb/update", srv.handleBootUSBUpdate)
			mux.HandleFunc("GET /api/v1/system/boot-usb/progress", srv.handleBootUSBProgress)
			mux.HandleFunc("GET /api/v1/system/power/preflight", srv.handleSystemPowerPreflight)
			mux.HandleFunc("POST /api/v1/system/reboot", srv.handleSystemReboot)
			mux.HandleFunc("POST /api/v1/system/poweroff", srv.handleSystemPoweroff)
			mux.HandleFunc("GET /api/v1/system/regional", srv.handleSystemRegionalGet)
			mux.HandleFunc("PUT /api/v1/system/regional", srv.handleSystemRegionalPut)
			mux.HandleFunc("POST /api/v1/system/regional/sync-now", srv.handleSystemRegionalSyncNow)
			mux.HandleFunc("GET /api/v1/system/network", srv.handleSystemNetworkGet)
			mux.HandleFunc("PUT /api/v1/system/network", srv.handleSystemNetworkPut)
			mux.HandleFunc("POST /api/v1/system/network/confirm", srv.handleSystemNetworkConfirm)
			mux.HandleFunc("POST /api/v1/system/network/rollback", srv.handleSystemNetworkRollback)
			mux.HandleFunc("DELETE /api/v1/system/network/interfaces/{name}", srv.handleSystemNetworkInterfaceDelete)
			mux.HandleFunc("GET /api/v1/system/remote-storage", srv.handleRemoteStorageList)
			mux.HandleFunc("POST /api/v1/system/remote-storage", srv.handleRemoteStorageAdd)
			mux.HandleFunc("PUT /api/v1/system/remote-storage/{id}", srv.handleRemoteStorageUpdate)
			mux.HandleFunc("DELETE /api/v1/system/remote-storage/{id}", srv.handleRemoteStorageDelete)
			mux.HandleFunc("POST /api/v1/system/remote-storage/test", srv.handleRemoteStorageTest)
			mux.HandleFunc("POST /api/v1/system/remote-storage/nfs-scan", srv.handleRemoteStorageNFSScan)
			mux.HandleFunc("POST /api/v1/system/remote-storage/{id}/mount", srv.handleRemoteStorageMount)
			mux.HandleFunc("POST /api/v1/system/remote-storage/{id}/unmount", srv.handleRemoteStorageUnmount)
			mux.HandleFunc("GET /api/v1/system/remote-storage/pbs-client", srv.handleRemoteStoragePBSClientStatus)
			mux.HandleFunc("POST /api/v1/system/remote-storage/pbs-client/install", srv.handleRemoteStoragePBSClientInstall)
			mux.HandleFunc("GET /api/v1/system/terminal-snmp", srv.handleSystemTerminalSNMPGet)
			mux.HandleFunc("PUT /api/v1/system/terminal-snmp", srv.handleSystemTerminalSNMPPut)
			mux.HandleFunc("GET /api/v1/system/terminal-snmp/mib", srv.handleSystemTerminalSNMPMIB)
			mux.HandleFunc("GET /api/v1/ssh/keys/root", srv.handleRootSSHKeysList)
			mux.HandleFunc("POST /api/v1/ssh/keys/root", srv.handleRootSSHKeysAdd)
			mux.HandleFunc("DELETE /api/v1/ssh/keys/root/{id}", srv.handleRootSSHKeysDelete)
			mux.HandleFunc("GET /api/v1/personal/ssh-keys", srv.handlePersonalSSHKeysList)
			mux.HandleFunc("POST /api/v1/personal/ssh-keys", srv.handlePersonalSSHKeysAdd)
			mux.HandleFunc("DELETE /api/v1/personal/ssh-keys/{id}", srv.handlePersonalSSHKeysDelete)
			mux.HandleFunc("GET /api/v1/users/{username}/ssh-keys", srv.handleUserSSHKeysList)
			mux.HandleFunc("DELETE /api/v1/users/{username}/ssh-keys/{id}", srv.handleUserSSHKeysDelete)
			srv.registerSystemPersonalRoutes(mux)
			srv.registerIdentityRoutes(mux)
			srv.registerSecurityRoutes(mux)
			srv.registerDeviceRoutes(mux)
			srv.registerKernelTuningRoutes(mux)
			srv.registerSensorAndFanRoutes(mux)
			srv.registerHardwarePowerRoutes(mux)
		}

		if mode == "system" {
			srv.registerInternalSystemRoutes(mux)
		}

		if mode == "all" {
			mux.HandleFunc("GET /api/v1/events", srv.handleEvents)
			mux.HandleFunc("GET /api/v1/services", srv.handleServicesList)
			mux.HandleFunc("GET /api/v1/services/{id}", srv.handleServiceGet)
			mux.HandleFunc("POST /api/v1/services/{id}/start", srv.handleServiceStart)
			mux.HandleFunc("POST /api/v1/services/{id}/stop", srv.handleServiceStop)
			mux.HandleFunc("POST /api/v1/services/{id}/restart", srv.handleServiceRestart)
			mux.HandleFunc("GET /api/v1/services/{id}/logs", srv.handleServiceLogs)
			mux.HandleFunc("GET /api/v1/services/{id}/logs/stream", srv.handleServiceLogsStream)
		}
	}

	if staticFS != nil {
		mux.Handle("GET /", newWebUIStaticHandler(staticFS))
	}

	var rootHandler http.Handler = mux
	if mode == "all" {
		rootHandler = securityMiddleware(func() runtime.SecurityPublicSnapshot {
			if srv.runtime != nil && !srv.runtime.IsLocked() {
				return srv.runtime.GetSecurityConfig().PublicSnapshot()
			}
			return runtime.DefaultSecurityPublicSnapshot()
		}, mux)
	}

	srv.httpServer = &http.Server{
		Addr:              addr,
		Handler:           rootHandler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       120 * time.Second,
	}

	return srv
}

func (s *Server) startBackgroundWorkers() {
	s.startOnce.Do(func() {
		if s.mode == "all" || s.mode == "system" {
			s.loadSensorsAndFansFromVault()
			s.startSensorAndFanLoop()
			if s.runtime != nil && !s.runtime.IsLocked() {
				go s.ensureRemoteStorageManager()
			}
		}
		if s.storage != nil {
			if s.mode == "all" || s.mode == "core" {
				s.storage.StartWatcher(s.stopCh)
			}
			if s.mode == "all" || s.mode == "logs" {
				s.storage.StartLogCenterWorker(s.stopCh)
			}
			if s.mode == "core" {
				go s.initCoreStorageStage2()
			} else if s.mode == "files" {
				go s.initFilesServiceStage2()
			}
		}
	})
}

func (s *Server) setStorageStartupPhase(active bool, phase string) {
	s.storageInitActive.Store(active)
	if !active {
		s.storageInitPhase.Store("")
		return
	}
	s.storageInitPhase.Store(phase)
}

func (s *Server) handleInternalStorageStartupStatus(w http.ResponseWriter, _ *http.Request) {
	active := s.storageInitActive.Load()
	phase, _ := s.storageInitPhase.Load().(string)
	writeJSON(w, http.StatusOK, map[string]any{
		"initializing": active,
		"phase":        phase,
	})
}

func (s *Server) initCoreStorageStage2() {
	defer s.setStorageStartupPhase(false, "")
	s.setStorageStartupPhase(true, "Waiting for Stage 2 encryption vault key...")
	bannerDeadline := time.Now().Add(15 * time.Second)
	var key string
	for {
		if k, ok := s.runtime.MasterKey(); ok && k != "" {
			key = k
			break
		}
		waitStep := 250 * time.Millisecond
		if time.Now().After(bannerDeadline) {
			s.setStorageStartupPhase(false, "")
			waitStep = 2 * time.Second
		}
		select {
		case <-s.stopCh:
			return
		case <-time.After(waitStep):
		}
	}
	if s.notifications != nil {
		s.setStorageStartupPhase(true, "Loading encrypted storage & notification state...")
		_ = s.notifications.LoadFromVault()
	}
	s.setStorageStartupPhase(true, "Unlocking & mounting encrypted storage pools...")
	s.storage.AutoMountNativePools(key)
	s.setStorageStartupPhase(true, "Starting SMB, NFS, FTP & SFTP file services...")
	_ = s.storage.ReconcileFileServices()
	if s.drivers != nil {
		s.setStorageStartupPhase(true, "Activating installed hardware drivers...")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		s.drivers.ActivateInstalledDrivers(ctx)
		cancel()
		go func() {
			wCtx, wCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer wCancel()
			_, _ = s.drivers.Overview(wCtx)
		}()
	}
	if s.notifications != nil {
		s.notifications.Add(
			"System Event",
			"system-unlock",
			"info",
			"System vault unlocked",
			"Stage 2 services and encrypted storage pools are active.",
			"LUKS2 vault unlocked and storage service active.",
			"storage-manager",
			"overview",
		)
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "unlocked"})
	s.storage.MaybeRunStartupGC()
}

// Serve accepts incoming connections on ln and starts background workers.
func (s *Server) Serve(ln net.Listener) error {
	s.startBackgroundWorkers()
	return s.httpServer.Serve(ln)
}

// ListenAndServe starts the plaintext HTTP server.
func (s *Server) ListenAndServe() error {
	s.startBackgroundWorkers()
	return s.httpServer.ListenAndServe()
}

// ListenAndServeTLS starts the HTTPS server (with HTTP->HTTPS redirect on the same port) with certificate and key files on disk.
func (s *Server) ListenAndServeTLS(certFile, keyFile string) error {
	s.startBackgroundWorkers()
	s.tlsMux = newHTTPTLSMux(s.httpServer)
	return s.tlsMux.ListenAndServe(s.httpServer.Addr, certFile, keyFile, nil)
}

// ListenAndServeTLSConfig starts the HTTPS server (with HTTP->HTTPS redirect on the same port) with an explicit TLS configuration.
func (s *Server) ListenAndServeTLSConfig(cfg *tls.Config) error {
	s.startBackgroundWorkers()
	s.tlsMux = newHTTPTLSMux(s.httpServer)
	return s.tlsMux.ListenAndServe(s.httpServer.Addr, "", "", cfg)
}

// Shutdown gracefully stops the HTTP/HTTPS server and background hardware watchers.
func (s *Server) Shutdown(ctx context.Context) error {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	if s.fanController != nil && (s.mode == "all" || s.mode == "system") {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
		s.fanController.Stop(stopCtx)
		stopCancel()
	}
	if s.storage != nil && (s.mode == "all" || s.mode == "core" || s.mode == "files") {
		s.storage.ShutdownFileServices()
	}
	if s.tlsMux != nil {
		_ = s.tlsMux.Shutdown(ctx)
	}
	return s.httpServer.Shutdown(ctx)
}

// Handler returns the underlying HTTP handler for testing.
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// SetSupervisorClient attaches the supervisor Unix-socket control client to the API server.
func (s *Server) SetSupervisorClient(client *supervisor.Client) {
	s.supervisor = client
}

// SetExternalMonitor toggles external puqnas-monitor orchestration on the underlying storage manager.
func (s *Server) SetExternalMonitor(enabled bool) {
	if s.storage != nil {
		s.storage.SetExternalMonitor(enabled)
	}
}

// StartCoreBackgroundTasks launches storage-core-only startup reconciliation helpers.
func (s *Server) StartCoreBackgroundTasks() {
	if s.storage != nil {
		go s.storage.HealDegradedSystemMD1()
	}
}

// SetPowerPreflightHook configures an external power-preflight lookup (used by puqnas-system).
func (s *Server) SetPowerPreflightHook(fn func() storage.PowerPreflight) {
	s.powerPreflightHook = fn
}

// SetVMSocket configures the internal UDS HTTP client for syncing Remote Storage with puqnas-vm.
func (s *Server) SetVMSocket(vmSock string) {
	if strings.TrimSpace(vmSock) != "" {
		s.vmHTTP = svc.NewUnixHTTPClient(vmSock, 15*time.Second)
	}
}

// SetAppsSocket configures the internal UDS HTTP client for syncing Remote Storage with puqnas-apps.
func (s *Server) SetAppsSocket(appsSock string) {
	if strings.TrimSpace(appsSock) != "" {
		s.appsHTTP = svc.NewUnixHTTPClient(appsSock, 15*time.Second)
	}
}

// SetEventForwarder forwards all locally published events to puqnas-gateway over a Unix socket.
func (s *Server) SetEventForwarder(gatewaySock string) {
	if gatewaySock == "" || s.events == nil {
		return
	}
	client := svc.NewUnixHTTPClient(gatewaySock, 2*time.Second)
	s.events.SetOnPublish(func(evt events.Event) {
		go func() {
			raw, err := json.Marshal(evt)
			if err != nil {
				return
			}
			req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/events/publish", bytes.NewReader(raw))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if res, err := client.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}()
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	info := version.Current()
	uptime := int64(time.Since(s.startedAt).Seconds())
	if s.mode == "core" || s.mode == "storage" {
		writeJSON(w, http.StatusOK, svc.HealthPayload{
			Status:    "ok",
			Service:   "storage",
			Version:   info.OSVersion,
			Commit:    info.Commit,
			UptimeSec: uptime,
			Detail:    "storage ready",
		})
		return
	}
	if s.mode == "maint" || s.mode == "files" || s.mode == "logs" {
		svcName := s.mode
		if s.mode == "maint" {
			svcName = "storage-maint"
		}
		writeJSON(w, http.StatusOK, svc.HealthPayload{
			Status:    "ok",
			Service:   svcName,
			Version:   info.OSVersion,
			Commit:    info.Commit,
			UptimeSec: uptime,
			Detail:    svcName + " ready",
		})
		return
	}
	if s.runtime != nil {
		st := s.runtime.State("")
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"service":    s.mode,
			"version":    info.OSVersion,
			"commit":     info.Commit,
			"uptime_sec": uptime,
			"detail":     fmt.Sprintf("stage=%s slot=%s", st.Stage, st.RunningSlot),
			"stage":      st.Stage,
			"locked":     st.Locked,
			"boot_id":    s.bootID,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"stage":   s.stage,
		"boot_id": s.bootID,
	})
}

func (s *Server) handleInternalPowerPreflight(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeJSON(w, http.StatusOK, storage.PowerPreflight{
			CanPowerAction: true,
			CriticalTasks:  []storage.PowerBlockerTask{},
			WarningTasks:   []storage.PowerBlockerTask{},
		})
		return
	}
	writeJSON(w, http.StatusOK, s.storage.PowerPreflight())
}

func (s *Server) handleInternalStorageReconcile(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	rep, err := s.storage.ReconcileSummary()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleInternalStorageAutoReplace(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	s.storage.RunAutoReplacePass()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleInternalStorageJobRun(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	var req struct {
		Type    string         `json:"type"`
		Target  string         `json:"target"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	switch req.Type {
	case "auto_replace":
		s.storage.RunAutoReplacePass()
		writeJSON(w, http.StatusOK, map[string]string{"status": "completed"})
	case "system_gc":
		rep, err := s.storage.RunSystemGCClean(r.Context(), storage.SystemGCCleanRequest{}, "scheduler")
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	case "pool_scrub":
		st, err := s.storage.StartPoolScrub(req.Target)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "volume_scrub":
		st, err := s.storage.StartScrub(req.Target)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "volume_defrag":
		st, err := s.storage.StartDefrag(req.Target)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "pool_repair":
		var targets []string
		if raw, ok := req.Payload["target_disks"].([]any); ok {
			for _, v := range raw {
				if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
					targets = append(targets, str)
				}
			}
		}
		p, err := s.storage.RepairPool(req.Target, targets)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, p)
	case "cache_repair":
		diskDev, _ := req.Payload["disk_dev"].(string)
		c, err := s.storage.RepairSSDCache(req.Target, diskDev)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, c)
	case "recycle_bin_cleanup":
		raw, _ := json.Marshal(req.Payload)
		var rcReq storage.RecycleBinCleanupRequest
		if len(raw) > 0 && string(raw) != "null" {
			_ = json.Unmarshal(raw, &rcReq)
		}
		res, err := s.storage.CleanRecycleBins(rcReq)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		summary := fmt.Sprintf("Scanned %d folder(s), deleted %d file(s), reclaimed %d bytes.", res.FoldersScanned, res.FilesDeleted, res.BytesReclaimed)
		if len(res.Details) > 0 {
			summary += "\n" + strings.Join(res.Details, "\n")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"summary": summary,
			"result":  res,
		})
	case "file_service_control":
		action, _ := req.Payload["action"].(string)
		var services []string
		if raw, ok := req.Payload["services"].([]any); ok {
			for _, v := range raw {
				if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
					services = append(services, str)
				}
			}
		}
		summary, err := s.storage.ControlFileServices(action, services)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
	case "log_rotation":
		res, err := s.storage.RunLogSyncAndRotate()
		if err != nil {
			if errors.Is(err, storage.ErrLogStorageUnavailable) {
				writeJSON(w, http.StatusOK, map[string]any{
					"summary": "Log sync & rotation skipped: persistent log storage (@puq-logs) is not assigned to an active volume yet.",
					"skipped": true,
				})
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		summary := fmt.Sprintf("Log sync & rotation complete (rotated=%d, pruned=%d, freed=%d bytes, used=%d bytes).", res.RotatedCount, res.PrunedCount, res.FreedBytes, res.UsedBytes)
		writeJSON(w, http.StatusOK, map[string]any{
			"summary": summary,
			"result":  res,
		})
	case "data_scrubbing":
		summary, err := s.storage.RunMaintenanceScrub(req.Target)
		if err != nil {
			msg := err.Error()
			if summary != "" {
				msg = summary + "\n" + msg
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
	case "volume_defrag_all":
		summary, err := s.storage.RunMaintenanceDefrag(req.Target)
		if err != nil {
			msg := err.Error()
			if summary != "" {
				msg = summary + "\n" + msg
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
	case "btrfs_balance":
		summary, err := s.storage.RunBtrfsBalance(req.Target)
		if err != nil {
			msg := err.Error()
			if summary != "" {
				msg = summary + "\n" + msg
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
	case "ssd_trim":
		summary, err := s.storage.RunSSDTrim(req.Target)
		if err != nil {
			msg := err.Error()
			if summary != "" {
				msg = summary + "\n" + msg
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unsupported storage job type %q", req.Type))
	}
}

func (s *Server) handleInternalSharedFolderPath(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	ref := r.PathValue("ref")
	p, err := s.storage.ResolveSharedFolderPath(ref)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": p})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	if s.stage != "installer" && s.stage != "recovery" && s.runtime != nil && !s.runtime.IsLocked() {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	}
	writeJSON(w, http.StatusOK, version.Current())
}

func (s *Server) handlePreflight(w http.ResponseWriter, r *http.Request) {
	if s.stage != "installer" && s.stage != "recovery" && s.runtime != nil {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	}
	writeJSON(w, http.StatusOK, system.CollectPreflight())
}

func (s *Server) handleInstallerSources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.installer.Sources())
}

func (s *Server) handleInstallerOnlineManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.installer.FetchOnlineManifest(r.Context()))
}

func (s *Server) handleInstallerKeyGenerate(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if r.Body != nil {
		var body struct {
			Force bool `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Force {
			force = true
		}
	}

	keyInfo, err := s.installer.GenerateKey(force)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, keyInfo)
}

func (s *Server) handleInstallerKeyDownload(w http.ResponseWriter, r *http.Request) {
	keyInfo, ok := s.installer.CurrentKey()
	if !ok {
		var err error
		keyInfo, err = s.installer.GenerateKey(false)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	filename := installer.MasterKeyFilename(r.URL.Query().Get("hostname"), keyInfo.NodeID)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "%s\n", keyInfo.Passphrase)
}

func (s *Server) handleInstallerUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, installer.MaxBundleBytes+10<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}

	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() != "image" {
			_ = part.Close()
			continue
		}
		res, saveErr := s.installer.SaveUploadedBundle(part, part.FileName())
		_ = part.Close()
		if saveErr != nil {
			writeError(w, http.StatusBadRequest, saveErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	writeError(w, http.StatusBadRequest, "multipart form field 'image' is required")
}

func (s *Server) handleInstallerStart(w http.ResponseWriter, r *http.Request) {
	var req installer.InstallRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON install request")
		return
	}

	if err := s.installer.StartInstall(req); err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "already") {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.installer.Status())
}

func (s *Server) handleInstallerStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.installer.Status())
}

func (s *Server) handleInstallerReboot(w http.ResponseWriter, _ *http.Request) {
	st := s.installer.Status()
	if st.State == installer.StateRunning {
		writeError(w, http.StatusConflict, "cannot reboot while installation is running")
		return
	}
	s.installer.TriggerReboot()
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "rebooting",
	})
}

func (s *Server) handleSystemState(w http.ResponseWriter, r *http.Request) {
	tok := readSessionToken(r)
	state := s.runtime.StateWithIP(tok, clientIPFromRequest(r)).SanitizeForPublic()
	csrfToken := ""
	if state.Authenticated && tok != "" {
		csrfToken = deriveCSRFToken(tok)
	}
	writeJSON(w, http.StatusOK, struct {
		runtime.SystemState
		CSRFToken string `json:"csrf_token,omitempty"`
	}{
		SystemState: state,
		CSRFToken:   csrfToken,
	})
}

func (s *Server) handleStage1Unlock(w http.ResponseWriter, r *http.Request) {
	clientIP := clientIPFromRequest(r)
	if !s.runtime.CheckStage1UnlockAllowed(clientIP) {
		writeError(w, http.StatusTooManyRequests, "too many failed unlock attempts; please wait before retrying")
		return
	}
	passphrase, err := extractPassphraseFromRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.runtime.Unlock(passphrase); err != nil {
		if s.runtime.RecordFailedStage1Unlock(clientIP) {
			writeError(w, http.StatusTooManyRequests, "too many failed unlock attempts; please wait before retrying")
			return
		}
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	go s.ensureRemoteStorageManager()
	writeJSON(w, http.StatusOK, s.runtime.State(readSessionToken(r)).SanitizeForPublic())
}

func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username     string `json:"username"`
		Password     string `json:"password"`
		TOTPCode     string `json:"totp_code"`
		StaySignedIn bool   `json:"stay_signed_in"`
		TrustDevice  bool   `json:"trust_device"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "invalid login request", "username")
		return
	}

	trustCookie := ""
	if c, cErr := r.Cookie(runtime.Trusted2FACookieName); cErr == nil {
		trustCookie = c.Value
	}
	clientIP := clientIPFromRequest(r)
	token, mustChange, twoFAReq, err := s.runtime.LoginWithSecurity(req.Username, req.Password, req.TOTPCode, clientIP, trustCookie, req.StaySignedIn)
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, runtime.ErrIPAutoBlocked) || errors.Is(err, runtime.ErrAccountAutoBlocked) {
			status = http.StatusTooManyRequests
		}
		field := "password"
		if twoFAReq || strings.Contains(strings.ToLower(err.Error()), "two-factor") {
			field = "totp_code"
		}
		if strings.TrimSpace(req.TOTPCode) != "" && !twoFAReq {
			s.emitAuditLog(strings.TrimSpace(req.Username), "auth_2fa_failed", fmt.Sprintf("client_ip=%s status=%d", clientIP, status))
		}
		writeJSON(w, status, map[string]any{
			"error":           err.Error(),
			"field":           field,
			"two_fa_required": twoFAReq,
		})
		return
	}

	secCfg := s.runtime.GetSecurityConfig()
	effectiveStay := req.StaySignedIn && secCfg.General.AllowStaySignedIn
	maxAge := 43200
	if effectiveStay {
		maxAge = 7 * 86400
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/api",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isSecureRequest(r),
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     appSessionCookieName,
		Value:    token,
		Path:     "/app",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isSecureRequest(r),
		MaxAge:   maxAge,
	})
	if req.TrustDevice && secCfg.General.Allow2FATrustedDevices && strings.TrimSpace(req.TOTPCode) != "" {
		if trustTok, ok := s.runtime.BuildTrusted2FATokenForUser(req.Username); ok {
			http.SetCookie(w, &http.Cookie{
				Name:     runtime.Trusted2FACookieName,
				Value:    trustTok,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
				Secure:   isSecureRequest(r),
				MaxAge:   30 * 86400,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":        true,
		"username":             strings.TrimSpace(req.Username),
		"must_change_password": mustChange,
		"stay_signed_in":       effectiveStay,
		"csrf_token":           deriveCSRFToken(token),
		"state":                s.runtime.State(token).SanitizeForPublic(),
	})
	s.events.Publish("sessions.changed", nil)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	tok := readSessionToken(r)
	if tok != "" {
		s.runtime.Logout(tok)
	}
	for _, p := range []string{"/", "/api"} {
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    "",
			Path:     p,
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isSecureRequest(r),
			MaxAge:   -1,
		})
	}
	http.SetCookie(w, &http.Cookie{
		Name:     appSessionCookieName,
		Value:    "",
		Path:     "/app",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isSecureRequest(r),
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": false})
	s.events.Publish("sessions.changed", nil)
}

func (s *Server) handleAuthVerifyPassword(w http.ResponseWriter, r *http.Request) {
	username, _, ok := s.runtime.ValidateSession(readSessionToken(r))
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	clientIP := clientIPFromRequest(r)
	if !s.runtime.CheckVerifyPasswordAllowed(username, clientIP) {
		writeFieldError(w, http.StatusTooManyRequests, "Too many failed password attempts. Please wait a minute before retrying.", "password")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "invalid JSON payload", "password")
		return
	}
	if !s.runtime.VerifyUserPassword(username, req.Password) {
		s.runtime.RecordFailedVerifyPassword(username, clientIP)
		writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "password")
		return
	}
	s.runtime.ClearFailedVerifyPassword(username, clientIP)
	writeJSON(w, http.StatusOK, map[string]bool{"valid": true})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	vs, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	s.events.ServeSSEWithFilter(w, r, buildPublicSSEFilter(vs))
}

func buildPublicSSEFilter(vs runtime.ValidatedSession) func(events.Event) (events.Event, bool) {
	if vs.IsAdmin {
		return nil
	}
	return func(evt events.Event) (events.Event, bool) {
		payloadMap := ssePayloadAsMap(evt.Payload)
		switch evt.Type {
		case "job.updated", "job.progress":
			owner, _ := payloadMap["owner"].(string)
			ownerUID := sseIntField(payloadMap["owner_uid"])
			if owner != "" {
				return evt, strings.EqualFold(strings.TrimSpace(owner), vs.Username)
			}
			return evt, ownerUID > 0 && vs.UID > 0 && ownerUID == vs.UID
		case "docker.tasks":
			return evt, vs.HasAnyApp(runtime.AppContainerManager)
		case "vms.operations":
			return evt, vs.HasAnyApp(runtime.AppVirtualMachineManager)
		case "apps.progress", "apps.catalog.updated":
			return evt, vs.HasAnyApp(runtime.AppAppCenter)
		case "system.update", "drivers.progress":
			return evt, false
		case "system.sensors", "system.fans":
			return evt, vs.HasAnyApp(runtime.AppWidgets, runtime.AppControlPanel, runtime.AppResourceMonitor)
		case "user.preferences":
			if uname, _ := payloadMap["username"].(string); uname != "" {
				return evt, strings.EqualFold(strings.TrimSpace(uname), vs.Username)
			}
			return evt, false
		case "apps.tray.updated":
			if uname, _ := payloadMap["user"].(string); uname != "" {
				return evt, strings.EqualFold(strings.TrimSpace(uname), vs.Username)
			}
			return evt, true
		case "sessions.changed", "users.changed", "groups.changed":
			evt.Payload = nil
			return evt, true
		default:
			return evt, true
		}
	}
}

func ssePayloadAsMap(payload any) map[string]any {
	if payload == nil {
		return nil
	}
	if m, ok := payload.(map[string]any); ok {
		return m
	}
	if m, ok := payload.(map[string]string); ok {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func sseIntField(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func (s *Server) handleNotificationsList(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	rawList := s.notifications.List()
	uidStr := fmt.Sprintf("%d", info.UID)
	hasAppAccess := info.HasAnyApp(runtime.AppControlPanel, runtime.AppStorageManager, runtime.AppWidgets)
	filtered := rawList[:0]
	for _, item := range rawList {
		targetUID := ""
		if item.Metadata != nil {
			targetUID = strings.TrimSpace(item.Metadata["target_uid"])
		}
		if targetUID != "" && !info.IsAdmin && targetUID != uidStr {
			continue
		}
		if !info.IsAdmin && targetUID != uidStr && !hasAppAccess {
			continue
		}
		filtered = append(filtered, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": filtered,
		"total": len(filtered),
	})
}

func (s *Server) handleNotificationsMarkRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppStorageManager, runtime.AppWidgets); !ok {
		return
	}
	if err := s.notifications.MarkAllRead(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleNotificationsClear(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if err := s.notifications.ClearAll(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cleared": true})
}

func (s *Server) emitAuditLog(actor, action, detail string) {
	if s.storage != nil {
		s.storage.AppendAuditLog(actor, action, detail)
		return
	}
	if _, err := os.Stat(defaultLogsSocket); err != nil {
		return
	}
	raw, _ := json.Marshal(map[string]string{
		"actor":  actor,
		"action": action,
		"detail": detail,
	})
	go func() {
		cli := svc.NewUnixHTTPClient(defaultLogsSocket, 2*time.Second)
		req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/logs/audit", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if res, err := cli.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
}

func (s *Server) emitSystemNotification(category, event, severity, title, detail, appID, targetTab string) {
	if s.notifications != nil {
		s.notifications.Add(category, event, severity, title, detail, detail, appID, targetTab)
		return
	}
	const storageSock = "/run/puqnas/sockets/storage.sock"
	if _, err := os.Stat(storageSock); err != nil {
		return
	}
	raw, _ := json.Marshal(map[string]string{
		"category":   category,
		"event":      event,
		"severity":   severity,
		"title":      title,
		"detail":     detail,
		"app_id":     appID,
		"target_tab": targetTab,
	})
	go func() {
		cli := svc.NewUnixHTTPClient(storageSock, 2*time.Second)
		req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/notifications", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if res, err := cli.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
}

func (s *Server) handleAuthChangePassword(w http.ResponseWriter, r *http.Request) {
	oldTok := readSessionToken(r)
	username, _, ok := s.runtime.ValidateSession(oldTok)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	clientIP := clientIPFromRequest(r)
	if !s.runtime.CheckVerifyPasswordAllowed(username, clientIP) {
		writeFieldError(w, http.StatusTooManyRequests, "Too many failed verification attempts. Please wait a minute before retrying.", "current_password")
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
		TOTPCode        string `json:"totp_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.runtime.ChangePasswordWithTOTP(username, req.CurrentPassword, req.NewPassword, req.TOTPCode); err != nil {
		low := strings.ToLower(err.Error())
		field := "new_password"
		if strings.Contains(low, "two-factor") {
			field = "totp_code"
			if strings.TrimSpace(req.TOTPCode) != "" {
				s.runtime.RecordFailedVerifyPassword(username, clientIP)
				s.emitAuditLog(username, "auth_2fa_failed", fmt.Sprintf("client_ip=%s action=change_password", clientIP))
			}
		} else if strings.Contains(low, "current") {
			field = "current_password"
			s.runtime.RecordFailedVerifyPassword(username, clientIP)
		}
		writeFieldError(w, http.StatusBadRequest, err.Error(), field)
		return
	}
	s.runtime.ClearFailedVerifyPassword(username, clientIP)

	activeTok := oldTok
	if newTok, staySignedIn, _, rotErr := s.runtime.RotateSessionAndRevokeOthers(username, oldTok, clientIP); rotErr == nil && newTok != "" {
		activeTok = newTok
		maxAge := 43200
		if staySignedIn {
			maxAge = 7 * 86400
		}
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    newTok,
			Path:     "/api",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isSecureRequest(r),
			MaxAge:   maxAge,
		})
		http.SetCookie(w, &http.Cookie{
			Name:     appSessionCookieName,
			Value:    newTok,
			Path:     "/app",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isSecureRequest(r),
			MaxAge:   maxAge,
		})
	} else {
		s.runtime.RevokeOtherUserSessions(username, oldTok)
	}
	if _, cErr := r.Cookie(runtime.Trusted2FACookieName); cErr == nil {
		http.SetCookie(w, &http.Cookie{
			Name:     runtime.Trusted2FACookieName,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isSecureRequest(r),
			MaxAge:   -1,
		})
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("sessions.changed", map[string]string{"username": username})
	s.emitAuditLog(username, "password_changed", fmt.Sprintf("client_ip=%s other_sessions_revoked=true", clientIP))
	s.emitSystemNotification("Security", "auth.password_changed", "info", "Account password changed", fmt.Sprintf("Password for account %q was changed; other active sessions were signed out.", username), "personal", "account")
	writeJSON(w, http.StatusOK, s.runtime.State(activeTok).SanitizeForPublic())
}

func (s *Server) handleGetUserPreferences(w http.ResponseWriter, r *http.Request) {
	username, _, ok := s.runtime.ValidateSession(readSessionToken(r))
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	writeJSON(w, http.StatusOK, s.runtime.GetUserPreferences(username))
}

func (s *Server) handleUpdateUserPreferences(w http.ResponseWriter, r *http.Request) {
	username, _, ok := s.runtime.ValidateSession(readSessionToken(r))
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var req runtime.UserPreferences
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "invalid JSON preferences payload", "theme")
		return
	}
	updated, err := s.runtime.UpdateUserPreferences(username, req)
	if err != nil {
		code := http.StatusInternalServerError
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "invalid") || strings.Contains(low, "required") {
			code = http.StatusBadRequest
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
	s.events.Publish("user.preferences", map[string]string{"username": username})
}

func (s *Server) handleSystemUpdateApply(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, installer.MaxBundleBytes+10<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() != "image" {
			_ = part.Close()
			continue
		}
		res, applyErr := s.runtime.StageAndApplyABUpdate(part, part.FileName())
		_ = part.Close()
		if applyErr != nil {
			writeError(w, http.StatusBadRequest, applyErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"applied": true,
			"bundle":  res,
			"state":   s.runtime.State(readSessionToken(r)),
		})
		return
	}

	writeError(w, http.StatusBadRequest, "multipart form field 'image' is required")
}

func (s *Server) effectivePowerPreflight() storage.PowerPreflight {
	if s.powerPreflightHook != nil {
		return s.powerPreflightHook()
	}
	if s.storage != nil {
		return s.storage.PowerPreflight()
	}
	return storage.PowerPreflight{
		CanPowerAction: true,
		CriticalTasks:  []storage.PowerBlockerTask{},
		WarningTasks:   []storage.PowerBlockerTask{},
	}
}

func (s *Server) handleSystemPowerPreflight(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.effectivePowerPreflight())
}

func (s *Server) checkPowerBlockers(w http.ResponseWriter, r *http.Request) bool {
	var req struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
	if !req.Force {
		pf := s.effectivePowerPreflight()
		if len(pf.CriticalTasks) > 0 {
			first := pf.CriticalTasks[0]
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":          fmt.Sprintf("Blocked by critical storage operation (%s on %s). Wait until completion or force shutdown.", first.Label, first.Target),
				"critical_tasks": pf.CriticalTasks,
				"warning_tasks":  pf.WarningTasks,
			})
			return false
		}
	}
	return true
}

func (s *Server) handleSystemReboot(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if !s.checkPowerBlockers(w, r) {
		return
	}
	s.events.Publish("system.power", map[string]string{"state": "rebooting"})
	writeJSON(w, http.StatusOK, map[string]string{"status": "rebooting"})
	s.runtime.TriggerReboot()
}

func (s *Server) handleSystemPoweroff(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if !s.checkPowerBlockers(w, r) {
		return
	}
	s.events.Publish("system.power", map[string]string{"state": "powering_off"})
	writeJSON(w, http.StatusOK, map[string]string{"status": "powering_off"})
	s.runtime.TriggerPoweroff()
}

func (s *Server) prepareAppsShutdown() {
	const sock = "/run/puqnas/sockets/apps.sock"
	if _, err := os.Stat(sock); err != nil {
		return
	}
	cli := svc.NewUnixHTTPClient(sock, 50*time.Second)
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/engine/prepare-shutdown", nil)
	if err != nil {
		return
	}
	if res, err := cli.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

func (s *Server) triggerSchedulerShutdownTasks() {
	const sock = "/run/puqnas/sockets/jobs.sock"
	if _, err := os.Stat(sock); err != nil {
		return
	}
	cli := svc.NewUnixHTTPClient(sock, 15*time.Second)
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/jobs/trigger/shutdown", nil)
	if err != nil {
		return
	}
	if res, err := cli.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

func (s *Server) handleSystemTelemetry(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAnyAppAccess(w, r, false, runtime.AppResourceMonitor, runtime.AppWidgets, runtime.AppControlPanel, runtime.AppStorageManager)
	if !ok {
		return
	}
	tok := readSessionToken(r)
	sessions := s.runtime.ListUserSessions(info.Username, tok)
	if info.IsAdmin {
		sessions = s.runtime.ActiveSessions(tok)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"telemetry": s.sampler.Sample(),
		"sessions":  sessions,
		"state":     s.runtime.State(tok).SanitizeForPublic(),
	})
}

func (s *Server) handleAuthRevokeSession(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	tok := readSessionToken(r)
	if err := s.runtime.RevokeSessionScoped(r.PathValue("id"), tok, info.Username, info.IsAdmin); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "another user") {
			code = http.StatusForbidden
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("sessions.changed", nil)
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppStorageManager, runtime.AppResourceMonitor, runtime.AppWidgets); !ok {
		return
	}
	info := system.CollectSystemInfoCached(2 * time.Second)
	info.SystemTime = time.Now().Format("2006-01-02 15:04:05 MST")
	if s.sensorCollector != nil {
		snap := s.currentSensorSnapshot(false)
		switch snap.OverallStatus {
		case "critical":
			info.ThermalStatus = "Critical"
		case "warning":
			info.ThermalStatus = "Warning"
		default:
			info.ThermalStatus = "Normal"
		}
		if snap.Summary.CPUTempC != nil && *snap.Summary.CPUTempC > 0 {
			info.CPUTempC = *snap.Summary.CPUTempC
		}
		if snap.Summary.FanMode != "" {
			info.FanSpeedMode = snap.Summary.FanMode
		}
	}

	ntpServerEnabled := false
	sshEnabled := false
	sshPort := 22
	snmpEnabled := false
	smbEnabled := false
	wsddEnabled := false
	nfsEnabled := false
	ftpEnabled := false
	ftpPort := 21
	sftpEnabled := false
	sftpPort := 2222

	if s.runtime != nil && !s.runtime.IsLocked() {
		reg := s.runtime.GetRegionalStatus()
		info.Timezone = reg.Options.Timezone
		info.NTPServer = reg.Options.NTPServer
		ntpServerEnabled = reg.Options.NTPServiceEnabled

		if ts, err := s.runtime.GetTerminalSNMPStatus(); err == nil {
			sshEnabled = ts.Config.SSHEnabled
			if ts.Config.SSHPort > 0 {
				sshPort = ts.Config.SSHPort
			}
			snmpEnabled = ts.Config.SNMPEnabled
		}
		if rawNet, err := s.runtime.ReadVaultFile("network-config.json"); err == nil && len(rawNet) > 0 {
			var netCfg struct {
				Interfaces []struct {
					Name     string `json:"name"`
					IPv4Mode string `json:"ipv4_mode"`
				} `json:"interfaces"`
			}
			if json.Unmarshal(rawNet, &netCfg) == nil {
				methodByIface := make(map[string]string, len(netCfg.Interfaces))
				for _, ic := range netCfg.Interfaces {
					if ic.IPv4Mode != "" {
						methodByIface[ic.Name] = strings.ToUpper(ic.IPv4Mode)
					}
				}
				for i := range info.Interfaces {
					if m, ok := methodByIface[info.Interfaces[i].Name]; ok {
						info.Interfaces[i].Method = m
					}
				}
			}
		}
		if raw, err := s.runtime.ReadVaultFile("file-services.json"); err == nil && len(raw) > 0 {
			var fsCfg struct {
				SMB struct {
					Enabled     bool   `json:"enabled"`
					Workgroup   string `json:"workgroup"`
					WSDiscovery bool   `json:"ws_discovery"`
				} `json:"smb"`
				NFS struct {
					Enabled bool `json:"enabled"`
				} `json:"nfs"`
				FTP struct {
					Enabled     bool `json:"enabled"`
					FTPSEnabled bool `json:"ftps_enabled"`
					Port        int  `json:"port"`
					SFTPEnabled bool `json:"sftp_enabled"`
					SFTPPort    int  `json:"sftp_port"`
				} `json:"ftp"`
			}
			if json.Unmarshal(raw, &fsCfg) == nil {
				info.Workgroup = fsCfg.SMB.Workgroup
				smbEnabled = fsCfg.SMB.Enabled
				wsddEnabled = fsCfg.SMB.Enabled && fsCfg.SMB.WSDiscovery
				nfsEnabled = fsCfg.NFS.Enabled
				ftpEnabled = fsCfg.FTP.Enabled || fsCfg.FTP.FTPSEnabled
				if fsCfg.FTP.Port > 0 {
					ftpPort = fsCfg.FTP.Port
				}
				sftpEnabled = fsCfg.FTP.SFTPEnabled
				if fsCfg.FTP.SFTPPort > 0 {
					sftpPort = fsCfg.FTP.SFTPPort
				}
			}
		}
	}

	var fwCfg runtime.FirewallConfig
	if s.runtime != nil && !s.runtime.IsLocked() {
		fwCfg = s.runtime.GetSecurityConfig().Firewall
	}
	info.Services = []system.ServicePortInfo{
		{Name: "PUQ-NAS Web UI", Category: "Built-in Service", Protocol: "HTTPS", Port: 3035, Enabled: true, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp", 3035)},
		{Name: "NTP Service", Category: "Built-in Service", Protocol: "UDP", Port: 123, Enabled: ntpServerEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "udp", 123)},
		{Name: "SMB File Service", Category: "Built-in Service", Protocol: "TCP", Port: 445, Enabled: smbEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp", 445)},
		{Name: "WS-Discovery", Category: "Built-in Service", Protocol: "UDP/TCP", Port: 3702, Enabled: wsddEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "udp/tcp", 3702)},
		{Name: "NFS File Service", Category: "Built-in Service", Protocol: "TCP/UDP", Port: 2049, Enabled: nfsEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp/udp", 2049)},
		{Name: "FTP Service", Category: "Built-in Service", Protocol: "TCP", Port: ftpPort, Enabled: ftpEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp", ftpPort)},
		{Name: "SFTP Service", Category: "Built-in Service", Protocol: "TCP", Port: sftpPort, Enabled: sftpEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp", sftpPort)},
		{Name: "SSH Terminal", Category: "Built-in Service", Protocol: "TCP", Port: sshPort, Enabled: sshEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "tcp", sshPort)},
		{Name: "SNMP Service", Category: "Built-in Service", Protocol: "UDP", Port: 161, Enabled: snmpEnabled, FirewallStatus: runtime.EvaluateServiceFirewallStatus(fwCfg, "udp", 161)},
	}

	writeJSON(w, http.StatusOK, info)
}

func (s *Server) resolveRequestSession(token string) runtime.ValidatedSession {
	if s.sessionInfoValidator != nil {
		return s.sessionInfoValidator(token)
	}
	if s.sessionValidator != nil {
		u, mc, ok := s.sessionValidator(token)
		if !ok {
			return runtime.ValidatedSession{}
		}
		isAdmin := u == "admin"
		if s.runtime != nil && !s.runtime.IsLocked() {
			isAdmin = s.runtime.IsAdmin(u)
		}
		return runtime.ValidatedSession{
			Authenticated:      true,
			Username:           u,
			Role:               map[bool]string{true: "admin", false: "user"}[isAdmin],
			IsAdmin:            isAdmin,
			MustChangePassword: mc,
		}
	}
	return s.runtime.ResolveSessionInfo(token)
}

func (s *Server) requireSessionInfo(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) (runtime.ValidatedSession, bool) {
	tok := readSessionToken(r)
	var vs runtime.ValidatedSession
	if s.sessionInfoValidator != nil || s.sessionValidator != nil {
		vs = s.resolveRequestSession(tok)
	} else if tok == "" && s.mode != "all" {
		if peerVS, ok := runtime.ValidatedSessionFromProxyHeaders(r); ok {
			vs = peerVS
		} else {
			vs = s.runtime.ResolveSessionInfoWithIP(tok, clientIPFromRequest(r))
		}
	} else {
		vs = s.runtime.ResolveSessionInfoWithIP(tok, clientIPFromRequest(r))
	}
	if !vs.Authenticated {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return runtime.ValidatedSession{}, false
	}
	if requirePasswordChanged && vs.MustChangePassword {
		writeError(w, http.StatusForbidden, "change default admin password before modifying system configuration")
		return runtime.ValidatedSession{}, false
	}
	return vs, true
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) (string, bool) {
	if _, ok := s.requireSessionInfo(w, r, requirePasswordChanged); !ok {
		return "", false
	}
	return readSessionToken(r), true
}

func (s *Server) requireAdminSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	vs, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return "", false
	}
	if !vs.IsAdmin {
		writeError(w, http.StatusForbidden, "administrator privileges required")
		return "", false
	}
	return readSessionToken(r), true
}

func (s *Server) requireAppAccess(w http.ResponseWriter, r *http.Request, appID string, requirePasswordChanged bool) (runtime.ValidatedSession, bool) {
	vs, ok := s.requireSessionInfo(w, r, requirePasswordChanged)
	if !ok {
		return runtime.ValidatedSession{}, false
	}
	if !vs.HasApp(appID) {
		writeError(w, http.StatusForbidden, fmt.Sprintf("access to %s is not permitted for your account", appID))
		return runtime.ValidatedSession{}, false
	}
	return vs, true
}

func (s *Server) requireAnyAppAccess(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool, appIDs ...string) (runtime.ValidatedSession, bool) {
	vs, ok := s.requireSessionInfo(w, r, requirePasswordChanged)
	if !ok {
		return runtime.ValidatedSession{}, false
	}
	if !vs.HasAnyApp(appIDs...) {
		writeError(w, http.StatusForbidden, "insufficient application permissions")
		return runtime.ValidatedSession{}, false
	}
	return vs, true
}

func (s *Server) handleBootUSBUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.isBootUSBFlashActive() {
		writeError(w, http.StatusConflict, "a Boot USB update is already in progress")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 600<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}

	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() != "image" {
			_ = part.Close()
			continue
		}

		origFilename := part.FileName()
		if strings.TrimSpace(origFilename) == "" {
			origFilename = "boot-usb.img"
		}
		s.setBootUSBProgress(BootUSBFlashProgress{
			Active:   true,
			Stage:    "uploading",
			Filename: origFilename,
		})

		tempDir := ""
		if s.storage != nil {
			if dir, dErr := s.storage.ResolveConfiguredRoleDir(storage.RoleTempStorage); dErr == nil && strings.TrimSpace(dir) != "" {
				tempDir = dir
			}
		}
		if tempDir == "" && s.runtime != nil && strings.TrimSpace(s.runtime.UpdateDir) != "" {
			tempDir = s.runtime.UpdateDir
		}
		if tempDir == "" {
			tempDir = os.TempDir()
		}
		_ = os.MkdirAll(tempDir, 0o755)
		f, fErr := os.CreateTemp(tempDir, "puqnas-boot-update-*.img")
		if fErr != nil {
			_ = part.Close()
			s.setBootUSBProgress(BootUSBFlashProgress{Active: false, Stage: "failed", Filename: origFilename, Error: fErr.Error()})
			writeError(w, http.StatusInternalServerError, fErr.Error())
			return
		}
		tmpImg := f.Name()

		br := bufio.NewReaderSize(part, 64*1024)
		var src io.Reader = br
		if hdr, pErr := br.Peek(2); pErr == nil && len(hdr) == 2 && hdr[0] == 0x1f && hdr[1] == 0x8b {
			s.setBootUSBProgress(BootUSBFlashProgress{
				Active:   true,
				Stage:    "decompressing",
				Filename: origFilename,
			})
			gz, gzErr := gzip.NewReader(br)
			if gzErr != nil {
				_ = f.Close()
				_ = part.Close()
				_ = os.Remove(tmpImg)
				msg := "invalid gzip Boot USB image: " + gzErr.Error()
				s.setBootUSBProgress(BootUSBFlashProgress{Active: false, Stage: "failed", Filename: origFilename, Error: msg})
				writeError(w, http.StatusBadRequest, msg)
				return
			}
			defer gz.Close()
			src = io.LimitReader(gz, 1024<<20)
		}
		_, copyErr := io.Copy(f, src)
		_ = f.Close()
		_ = part.Close()
		if copyErr != nil {
			_ = os.Remove(tmpImg)
			msg := "failed to save Boot USB image: " + copyErr.Error()
			s.setBootUSBProgress(BootUSBFlashProgress{Active: false, Stage: "failed", Filename: origFilename, Error: msg})
			writeError(w, http.StatusBadRequest, msg)
			return
		}

		runFlashTask := func() (string, error) {
			defer os.Remove(tmpImg)
			devPath, fErr := flashBootUSBImageDetailed(tmpImg, func(d update.FlashProgressDetail) {
				s.setBootUSBProgress(BootUSBFlashProgress{
					Active:       true,
					Stage:        d.Stage,
					Filename:     origFilename,
					WrittenBytes: d.WrittenBytes,
					TotalBytes:   d.TotalBytes,
					Percent:      d.Percent,
					SpeedBps:     d.SpeedBps,
					ETASec:       d.ETASec,
				})
			})
			if fErr != nil {
				s.setBootUSBProgress(BootUSBFlashProgress{
					Active:   false,
					Stage:    "failed",
					Filename: origFilename,
					Error:    fErr.Error(),
				})
				return "", fErr
			}
			usbInfo := system.DetectBootUSBInfo()
			msg := fmt.Sprintf("Boot USB image verified and flashed successfully (%s, v%s)", devPath, usbInfo.Version)
			s.setBootUSBProgress(BootUSBFlashProgress{
				Active:         false,
				Stage:          "completed",
				Filename:       origFilename,
				Device:         devPath,
				Percent:        100,
				BootUSBVersion: usbInfo.Version,
				Message:        msg,
			})
			if s.updater != nil {
				s.events.Publish("system.update", s.updater.Status())
			}
			return devPath, nil
		}

		if r.URL.Query().Get("async") == "1" {
			s.setBootUSBProgress(BootUSBFlashProgress{
				Active:   true,
				Stage:    "verifying_image",
				Filename: origFilename,
			})
			go func() {
				_, _ = runFlashTask()
			}()
			writeJSON(w, http.StatusAccepted, s.getBootUSBProgress())
			return
		}

		devPath, fErr := runFlashTask()
		if fErr != nil {
			code := http.StatusBadRequest
			if strings.HasPrefix(fErr.Error(), "flash failed:") {
				code = http.StatusInternalServerError
			}
			writeError(w, code, fErr.Error())
			return
		}
		usbInfo := system.DetectBootUSBInfo()
		writeJSON(w, http.StatusOK, map[string]any{
			"updated":          true,
			"device":           devPath,
			"boot_usb_version": usbInfo.Version,
			"message":          fmt.Sprintf("Boot USB image verified and flashed successfully (%s, v%s)", devPath, usbInfo.Version),
		})
		return
	}
	writeError(w, http.StatusBadRequest, "multipart form field 'image' is required")
}

func (s *Server) handleInternalStorageOverviewCached(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	ov, err := s.storage.OverviewCached(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.storageInitActive.Load() {
		if phase, ok := s.storageInitPhase.Load().(string); ok && phase != "" && ov.InitPhase == "" {
			ov.InitPhase = phase
		}
	}
	s.overlayMaintLiveState(&ov)
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStorageOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppStorageManager, runtime.AppWidgets, runtime.AppResourceMonitor, runtime.AppControlPanel); !ok {
		return
	}
	ov, err := s.storage.OverviewCached(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.storageInitActive.Load() {
		if phase, ok := s.storageInitPhase.Load().(string); ok && phase != "" && ov.InitPhase == "" {
			ov.InitPhase = phase
		}
	}
	s.overlayMaintLiveState(&ov)
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStoragePlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	var req struct {
		RAIDType string   `json:"raid_type"`
		Disks    []string `json:"disks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON plan request")
		return
	}
	plan, err := s.storage.Plan(req.RAIDType, req.Disks)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func storageMutationStatus(err error) int {
	if errors.Is(err, storage.ErrSystemLocationsAssigned) || errors.Is(err, storage.ErrLVMOperationConflict) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

func isAsyncStorageReq(r *http.Request) bool {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("async")))
	return q == "1" || q == "true"
}

func (s *Server) handleStorageCreatePool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req storage.CreatePoolRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON pool request")
		return
	}
	if isAsyncStorageReq(r) {
		targetID := strings.TrimSpace(req.Name)
		if targetID == "" {
			targetID = "new-pool"
		}
		jobID := s.storage.RunAsyncStorageTask("pool", targetID, req.Name, "create_pool", fmt.Sprintf("Create Pool %s", req.Name), "Creating RAID array & encrypted volume...", func() error {
			pool, _, err := s.storage.CreatePool(req)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "pool-create", "info", "Storage pool created", fmt.Sprintf("Created %s (%s).", pool.Name, strings.ToUpper(pool.RAIDType)), fmt.Sprintf("Mandatory LUKS2 + Btrfs active on %d disk(s).", len(pool.Disks)), "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_created"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, vol, err := s.storage.CreatePool(req)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "pool-create", "info", "Storage pool created", fmt.Sprintf("Created %s (%s).", pool.Name, strings.ToUpper(pool.RAIDType)), fmt.Sprintf("Mandatory LUKS2 + Btrfs active on %d disk(s).", len(pool.Disks)), "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_created"})
	writeJSON(w, http.StatusCreated, map[string]any{
		"pool":   pool,
		"volume": vol,
	})
}

func (s *Server) handleStorageCreateVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req storage.CreateVolumeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON volume request")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", req.Name, req.Name, "create_volume", fmt.Sprintf("Create Volume %s", req.Name), "Formatting LUKS2 & Btrfs volume...", func() error {
			vol, err := s.storage.CreateVolume(req)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "volume-create", "info", "Volume created", fmt.Sprintf("Created encrypted Btrfs volume %s.", vol.Name), vol.MountPath, "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "volume_created"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	vol, err := s.storage.CreateVolume(req)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "volume-create", "info", "Volume created", fmt.Sprintf("Created encrypted Btrfs volume %s.", vol.Name), vol.MountPath, "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "volume_created"})
	writeJSON(w, http.StatusCreated, vol)
}

func (s *Server) handleStorageExpandVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	volID := r.PathValue("id")
	var req struct {
		AddMiB uint64 `json:"add_mib"`
		UseMax bool   `json:"use_max"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if !req.UseMax && req.AddMiB == 0 {
		writeError(w, http.StatusBadRequest, "specify add_mib > 0 or use_max: true")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", volID, volID, "expand_volume", fmt.Sprintf("Expand Volume %s", volID), "Resizing LV, LUKS2, and Btrfs filesystem...", func() error {
			if err := s.storage.ExpandVolume(volID, req.AddMiB, req.UseMax); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "volume_expanded"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.ExpandVolume(volID, req.AddMiB, req.UseMax); err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "volume_expanded"})
	writeJSON(w, http.StatusOK, map[string]bool{"expanded": true})
}

func (s *Server) handleStorageMountVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	volID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", volID, volID, "mount_volume", fmt.Sprintf("Unlock & Mount Volume %s", volID), "Unlocking LUKS2 & mounting Btrfs volume...", func() error {
			if err := s.storage.MountVolume(volID); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "volume_mounted"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.MountVolume(volID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "volume_mounted"})
	writeJSON(w, http.StatusOK, map[string]bool{"mounted": true})
}

func (s *Server) handleStorageScrubVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	st, err := s.storage.StartScrub(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "scrub_started"})
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleStorageScrubPool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	st, err := s.storage.StartPoolScrub(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "scrub_started"})
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleStorageRemovePool(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true)
	if !ok {
		return
	}
	username := info.Username
	var req struct {
		ConfirmPassword string `json:"confirm_password"`
		CascadeVolumes  bool   `json:"cascade_volumes"`
		Force           bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "confirmation password is required", "password")
		return
	}
	if !s.runtime.VerifyUserPassword(username, req.ConfirmPassword) {
		writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "password")
		return
	}
	force := req.Force || r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "remove_pool", fmt.Sprintf("Remove Pool %s", poolID), "Stopping volumes, LVM, and RAID layers...", func() error {
			if err := s.storage.RemovePoolWithOptions(poolID, req.CascadeVolumes, force); err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "pool-remove", "info", "Storage pool removed", fmt.Sprintf("Removed storage pool %s.", poolID), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_removed"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.RemovePoolWithOptions(poolID, req.CascadeVolumes, force); err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "pool-remove", "info", "Storage pool removed", fmt.Sprintf("Removed storage pool %s.", poolID), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_removed"})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (s *Server) handleStorageAddDrivePool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Disks            []string `json:"disks"`
		AutoExpandVolume bool     `json:"auto_expand_volume"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "add_drive", fmt.Sprintf("Add Drive(s) to %s", poolID), "Expanding RAID layers with new drive(s)...", func() error {
			pool, err := s.storage.AddDriveToPool(poolID, req.Disks, req.AutoExpandVolume)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "pool-expand", "info", "Storage pool expansion started", fmt.Sprintf("Added drive(s) to %s.", pool.Name), strings.Join(req.Disks, ", "), "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_expanded"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.AddDriveToPool(poolID, req.Disks, req.AutoExpandVolume)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "pool-expand", "info", "Storage pool expansion started", fmt.Sprintf("Added drive(s) to %s.", pool.Name), strings.Join(req.Disks, ", "), "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_expanded"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageUpdatePoolSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Name            string  `json:"name"`
		Description     *string `json:"description"`
		StripeCacheSize *string `json:"stripe_cache_size"`
		AllowDiscards   *bool   `json:"allow_discards"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		label := req.Name
		if label == "" {
			label = poolID
		}
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, label, "pool_settings", fmt.Sprintf("Update Pool Settings (%s)", label), "Applying pool settings...", func() error {
			if _, err := s.storage.UpdatePoolSettings(poolID, req.Name, req.Description, req.StripeCacheSize, req.AllowDiscards); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_settings_updated"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.UpdatePoolSettings(poolID, req.Name, req.Description, req.StripeCacheSize, req.AllowDiscards)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_settings_updated"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageReplaceDrivePool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		SourceDisk string `json:"source_disk"`
		TargetDisk string `json:"target_disk"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "replace_drive", fmt.Sprintf("Replace Drive on %s", poolID), fmt.Sprintf("Replacing %s with %s...", req.SourceDisk, req.TargetDisk), func() error {
			pool, err := s.storage.ReplaceDrive(poolID, req.SourceDisk, req.TargetDisk)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "replace-drive", "info", "Drive replacement started", fmt.Sprintf("Replacing %s with %s in %s.", req.SourceDisk, req.TargetDisk, pool.Name), "Rebuilding array in background without reducing fault tolerance.", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_replace_started"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.ReplaceDrive(poolID, req.SourceDisk, req.TargetDisk)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "replace-drive", "info", "Drive replacement started", fmt.Sprintf("Replacing %s with %s in %s.", req.SourceDisk, req.TargetDisk, pool.Name), "Rebuilding array in background without reducing fault tolerance.", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_replace_started"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageChangeRAIDPool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		TargetRAID       string   `json:"target_raid"`
		AddDisks         []string `json:"add_disks"`
		AutoExpandVolume bool     `json:"auto_expand_volume"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "change_raid", fmt.Sprintf("Change RAID on %s", poolID), fmt.Sprintf("Converting to %s...", strings.ToUpper(req.TargetRAID)), func() error {
			pool, err := s.storage.ChangeRAIDType(poolID, req.TargetRAID, req.AddDisks, req.AutoExpandVolume)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "change-raid", "info", "RAID conversion started", fmt.Sprintf("Converting %s to %s.", pool.Name, strings.ToUpper(req.TargetRAID)), "Reshaping storage pool in background.", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_raid_changing"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.ChangeRAIDType(poolID, req.TargetRAID, req.AddDisks, req.AutoExpandVolume)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "change-raid", "info", "RAID conversion started", fmt.Sprintf("Converting %s to %s.", pool.Name, strings.ToUpper(req.TargetRAID)), "Reshaping storage pool in background.", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_raid_changing"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageExpandPool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		AutoExpandVolume bool `json:"auto_expand_volume"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "expand_pool", fmt.Sprintf("Expand Pool %s", poolID), "Expanding unallocated pool capacity...", func() error {
			pool, err := s.storage.ExpandPoolCapacity(poolID, req.AutoExpandVolume)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "expand-pool", "info", "Pool capacity expansion started", fmt.Sprintf("Expanding unallocated capacity on %s.", pool.Name), "Rebuilding/extending RAID layers in background.", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_capacity_expanded"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.ExpandPoolCapacity(poolID, req.AutoExpandVolume)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "expand-pool", "info", "Pool capacity expansion started", fmt.Sprintf("Expanding unallocated capacity on %s.", pool.Name), "Rebuilding/extending RAID layers in background.", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_capacity_expanded"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageRepairPool(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Disks []string `json:"disks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("pool", poolID, poolID, "repair_pool", fmt.Sprintf("Repair Pool %s", poolID), "Rebuilding missing RAID slots...", func() error {
			pool, err := s.storage.RepairPool(poolID, req.Disks)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "pool-repair", "info", "Storage pool repair started", fmt.Sprintf("Repairing %s using %s.", pool.Name, strings.Join(req.Disks, ", ")), "Rebuilding missing RAID slots in background.", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "pool_repair_started"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	pool, err := s.storage.RepairPool(poolID, req.Disks)
	if err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "pool-repair", "info", "Storage pool repair started", fmt.Sprintf("Repairing %s using %s.", pool.Name, strings.Join(req.Disks, ", ")), "Rebuilding missing RAID slots in background.", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "pool_repair_started"})
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleStorageVolumeUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	usage, err := s.storage.VolumeUsage(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) handleStorageUpdateVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req storage.UpdateVolumeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	volID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		label := req.Name
		if label == "" {
			label = volID
		}
		jobID := s.storage.RunAsyncStorageTask("volume", volID, label, "volume_settings", fmt.Sprintf("Update Volume %s", label), "Updating volume settings & online allocation...", func() error {
			if err := s.storage.UpdateVolume(volID, req); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "volume_updated"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.UpdateVolume(volID, req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "volume_updated"})
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

func (s *Server) handleStorageRemoveVolume(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true)
	if !ok {
		return
	}
	username := info.Username
	var req struct {
		ConfirmPassword string `json:"confirm_password"`
		Force           bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "confirmation password is required", "password")
		return
	}
	if !s.runtime.VerifyUserPassword(username, req.ConfirmPassword) {
		writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "password")
		return
	}
	force := req.Force || r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	volID := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", volID, volID, "remove_volume", fmt.Sprintf("Remove Volume %s", volID), "Unmounting and wiping LUKS2 volume...", func() error {
			if err := s.storage.RemoveVolumeWithOptions(volID, force); err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "volume-remove", "info", "Volume removed", fmt.Sprintf("Removed volume %s.", volID), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "volume_removed"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.RemoveVolumeWithOptions(volID, force); err != nil {
		writeError(w, storageMutationStatus(err), err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "volume-remove", "info", "Volume removed", fmt.Sprintf("Removed volume %s.", volID), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "volume_removed"})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (s *Server) handleStorageDefragVolume(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	st, err := s.storage.StartDefrag(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "defrag_started"})
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleStorageVolumeBalance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	st, err := s.storage.StartBalance(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "balance_started"})
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleStorageVolumeDedupGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	rep, err := s.storage.GetVolumeDedupReport(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleStorageVolumeDedupStart(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	rep, err := s.storage.StartVolumeDedup(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "dedup_started"})
	writeJSON(w, http.StatusAccepted, rep)
}

func (s *Server) handleStorageVolumeDedupCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	rep, err := s.storage.CancelVolumeDedup(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "dedup_cancel_requested"})
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleStorageGetSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	st, err := s.storage.GetSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStorageUpdateSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req storage.StorageSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	st, err := s.storage.UpdateSettings(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "settings_updated"})
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStorageListHotSpares(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	spares, err := s.storage.ListHotSpares()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hot_spares": spares})
}

func (s *Server) handleStorageAssignHotSpare(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		DiskDev  string   `json:"disk_dev"`
		PoolID   string   `json:"pool_id"`
		PoolIDs  []string `json:"pool_ids"`
		CacheIDs []string `json:"cache_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	poolIDs := req.PoolIDs
	if len(poolIDs) == 0 && req.PoolID != "" {
		poolIDs = []string{req.PoolID}
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", req.DiskDev, req.DiskDev, "hotspare_assign", fmt.Sprintf("Assign Hot Spare %s", req.DiskDev), "Preparing and assigning hot spare...", func() error {
			rec, err := s.storage.AssignHotSpare(req.DiskDev, poolIDs, req.CacheIDs)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "hot-spare", "info", "Hot spare assigned", fmt.Sprintf("Assigned %s as hot spare.", rec.DiskDev), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "hot_spare_assigned"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	rec, err := s.storage.AssignHotSpare(req.DiskDev, poolIDs, req.CacheIDs)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "hot-spare", "info", "Hot spare assigned", fmt.Sprintf("Assigned %s as hot spare.", rec.DiskDev), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "hot_spare_assigned"})
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleStorageUpdateHotSpare(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		PoolIDs  []string `json:"pool_ids"`
		CacheIDs []string `json:"cache_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	name := r.PathValue("name")
	diskDev := name
	if !strings.HasPrefix(diskDev, "/dev/") {
		diskDev = "/dev/" + diskDev
	}
	rec, err := s.storage.UpdateHotSpare(diskDev, req.PoolIDs, req.CacheIDs)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "hot_spare_updated"})
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleStorageRemoveHotSpare(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "hotspare_remove", fmt.Sprintf("Remove Hot Spare %s", name), "Removing hot spare assignment...", func() error {
			if err := s.storage.RemoveHotSpare(name); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "hot_spare_removed"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.RemoveHotSpare(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "hot_spare_removed"})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (s *Server) handleStorageDiskSMART(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	info, err := s.storage.ReadSMART(r.PathValue("name"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleStorageDiskDeactivate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "disk_deactivate", fmt.Sprintf("Deactivate Drive %s", name), "Deactivating drive from RAID array...", func() error {
			if err := s.storage.DeactivateDrive(name); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "disk_deactivated"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.DeactivateDrive(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "disk_deactivated"})
	writeJSON(w, http.StatusOK, map[string]bool{"deactivated": true})
}

func (s *Server) handleStorageDiskActivate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "disk_activate", fmt.Sprintf("Activate Drive %s", name), "Reactivating drive...", func() error {
			if err := s.storage.ActivateDrive(name); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "disk_activated"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.ActivateDrive(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "disk_activated"})
	writeJSON(w, http.StatusOK, map[string]bool{"activated": true})
}

func (s *Server) handleStorageDiskUSBMode(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "disk_usb_mode", fmt.Sprintf("Set USB Mode (%s)", name), fmt.Sprintf("Switching %s to %s mode...", name, req.Mode), func() error {
			if err := s.storage.SetUSBDiskMode(name, req.Mode); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "usb_mode_changed"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.SetUSBDiskMode(name, req.Mode); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "usb_mode_changed"})
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

func (s *Server) handleStorageExternalMount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "external_mount", fmt.Sprintf("Mount External USB %s", name), "Mounting external USB partitions...", func() error {
			if _, err := s.storage.MountExternalDrive(name); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "external_mounted"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	parts, err := s.storage.MountExternalDrive(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "external_mounted"})
	writeJSON(w, http.StatusOK, map[string]any{"partitions": parts})
}

func (s *Server) handleStorageExternalEject(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "external_eject", fmt.Sprintf("Eject External USB %s", name), "Flushing buffers and unmounting USB drive...", func() error {
			if err := s.storage.EjectExternalDrive(name); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "external_ejected"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.EjectExternalDrive(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "external_ejected"})
	writeJSON(w, http.StatusOK, map[string]bool{"ejected": true})
}

func (s *Server) handleStorageForeignUnlock(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Device     string `json:"device"`
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", req.Device, req.Device, "foreign_unlock", fmt.Sprintf("Unlock Foreign Volume %s", req.Device), "Unlocking foreign LUKS2 volume read-only...", func() error {
			if _, err := s.storage.UnlockForeign(req.Device, req.Passphrase); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "foreign_unlocked"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	fv, err := s.storage.UnlockForeign(req.Device, req.Passphrase)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, fv)
}

func (s *Server) handleStorageForeignAdopt(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		Device     string `json:"device"`
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", req.Device, req.Device, "foreign_adopt", fmt.Sprintf("Adopt Foreign Volume %s", req.Device), "Adopting foreign volume into master keyslot...", func() error {
			if err := s.storage.AdoptForeign(req.Device, req.Passphrase); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "foreign_adopted"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.AdoptForeign(req.Device, req.Passphrase); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "foreign_adopted"})
	writeJSON(w, http.StatusOK, map[string]bool{"adopted": true})
}

func (s *Server) handleStorageSyncSystemRAID(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		DiskDev  string   `json:"disk_dev"`
		DiskDevs []string `json:"disk_devs"`
		All      bool     `json:"all"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if isAsyncStorageReq(r) {
		target := req.DiskDev
		if req.All {
			target = "all"
		} else if len(req.DiskDevs) > 0 {
			target = strings.Join(req.DiskDevs, ",")
		}
		jobID := s.storage.RunAsyncStorageTask("disk", target, target, "system_raid_sync", fmt.Sprintf("Initialize System RAID (%s)", target), "Partitioning 12 GiB system OS/swap slices & syncing MD RAID...", func() error {
			var err error
			if req.All {
				err = s.storage.SyncSystemRAIDBatch(nil)
			} else if len(req.DiskDevs) > 0 {
				err = s.storage.SyncSystemRAIDBatch(req.DiskDevs)
			} else {
				err = s.storage.SyncSystemRAID(req.DiskDev)
			}
			if err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "system_raid_sync_started"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	var err error
	if req.All {
		err = s.storage.SyncSystemRAIDBatch(nil)
	} else if len(req.DiskDevs) > 0 {
		err = s.storage.SyncSystemRAIDBatch(req.DiskDevs)
	} else {
		err = s.storage.SyncSystemRAID(req.DiskDev)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "system_raid_sync_started"})
	writeJSON(w, http.StatusOK, map[string]bool{"synced": true})
}

func clientIPFromRequest(r *http.Request) string {
	snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
	return resolveClientIPWithTrust(r, snap.TrustedProxies)
}

func (s *Server) handleRecoveryResetAdmin(w http.ResponseWriter, r *http.Request) {
	passphrase, err := extractPassphraseFromRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := runtime.ResetAdminPasswordInVault(s.recoveryMD0Dir, "/mnt/vault", passphrase); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reset":   true,
		"message": "Admin password reset to default 'puq-nas'; reboot and change password after login",
	})
}

func extractPassphraseFromRequest(r *http.Request) (string, error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			return "", fmt.Errorf("invalid multipart keyfile upload")
		}
		file, _, err := r.FormFile("keyfile")
		if err != nil {
			return "", fmt.Errorf("multipart field 'keyfile' is required")
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 64<<10))
		if err != nil {
			return "", fmt.Errorf("read keyfile: %w", err)
		}
		pass := strings.TrimSpace(string(data))
		if pass == "" {
			return "", fmt.Errorf("uploaded keyfile is empty")
		}
		return pass, nil
	}

	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		return "", fmt.Errorf("invalid JSON passphrase payload")
	}
	pass := strings.TrimSpace(body.Passphrase)
	if pass == "" {
		return "", fmt.Errorf("passphrase is required")
	}
	return pass, nil
}

func readSessionTokenForRequest(r *http.Request) string {
	if r.URL != nil && (r.URL.Path == "/app" || strings.HasPrefix(r.URL.Path, "/app/")) {
		if c, err := r.Cookie(appSessionCookieName); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return readSessionToken(r)
}

func readSessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	return ""
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{
		"error": msg,
	})
}

func writeFieldError(w http.ResponseWriter, status int, msg, field string) {
	payload := map[string]string{
		"error":   msg,
		"message": msg,
	}
	if field != "" {
		payload["field"] = field
	}
	writeJSON(w, status, payload)
}

func writeValidationOrBadRequest(w http.ResponseWriter, err error) {
	var fe interface{ ErrorField() string }
	if errors.As(err, &fe) && fe.ErrorField() != "" {
		writeFieldError(w, http.StatusBadRequest, err.Error(), fe.ErrorField())
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}

func readBootID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		if id := strings.TrimSpace(string(raw)); id != "" {
			return id
		}
	}
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func (s *Server) handleInternalStorageLocations(w http.ResponseWriter, _ *http.Request) {
	ov, err := s.storage.StorageLocationsOverview()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleInternalStorageLocationAssign(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	role := r.PathValue("role")
	var req struct {
		VolumeID string `json:"volume_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.VolumeID) == "" {
		writeError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	switched, job, err := s.storage.AssignStorageLocationWithNotify(role, strings.TrimSpace(req.VolumeID), false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ov, _ := s.storage.StorageLocationsOverview()
	writeJSON(w, http.StatusOK, map[string]any{
		"switched":  switched,
		"migration": job,
		"state":     ov,
	})
}

func (s *Server) handleInternalNotificationAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Category  string            `json:"category"`
		Event     string            `json:"event"`
		Severity  string            `json:"severity"`
		Title     string            `json:"title"`
		Detail    string            `json:"detail"`
		Details   string            `json:"details"`
		AppID     string            `json:"app_id"`
		TargetTab string            `json:"target_tab"`
		Meta      map[string]string `json:"meta,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Title) == "" {
		writeError(w, http.StatusBadRequest, "invalid notification payload")
		return
	}
	details := strings.TrimSpace(body.Details)
	if details == "" {
		details = body.Detail
	}
	if s.notifications != nil {
		s.notifications.AddWithMeta(body.Category, body.Event, body.Severity, body.Title, body.Detail, details, body.AppID, body.TargetTab, body.Meta)
	}
	writeJSON(w, http.StatusOK, map[string]any{"added": true})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
