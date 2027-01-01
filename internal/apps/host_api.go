// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/backupprovider"
	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

// HostAPIServer serves /internal/app-api/v1/* over a per-app host.sock with Bearer token & permission checks.
type HostAPIServer struct {
	appID      string
	token      string
	perms      map[string]bool
	listenSock string
	mgr        *Manager
	srv        *http.Server
	ln         net.Listener
}

// NewHostAPIServer constructs a HostAPIServer for a deployed app.
func NewHostAPIServer(appID, token string, permissions []string, listenSock string, mgr *Manager) *HostAPIServer {
	permSet := make(map[string]bool, len(permissions))
	for _, p := range permissions {
		permSet[p] = true
	}
	return &HostAPIServer{
		appID:      appID,
		token:      token,
		perms:      permSet,
		listenSock: listenSock,
		mgr:        mgr,
	}
}

// Start listens on host.sock.
func (s *HostAPIServer) Start() error {
	if err := os.MkdirAll(filepath.Dir(s.listenSock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(s.listenSock)
	ln, err := net.Listen("unix", s.listenSock)
	if err != nil {
		return err
	}
	_ = os.Chmod(s.listenSock, 0o660)
	s.ln = ln
	s.srv = &http.Server{
		Handler:           s.buildMux(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.srv.Serve(ln)
	}()
	return nil
}

// Stop shuts down host.sock.
func (s *HostAPIServer) Stop(ctx context.Context) error {
	var err error
	if s.srv != nil {
		err = s.srv.Shutdown(ctx)
	} else if s.ln != nil {
		err = s.ln.Close()
	}
	_ = os.Remove(s.listenSock)
	return err
}

func (s *HostAPIServer) buildMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/app-api/v1/tray/invalidate", s.withAuth("desktop.tray", s.handleTrayInvalidate))
	mux.HandleFunc("POST /internal/app-api/v1/notifications", s.withAuth("notifications.send", s.handleNotification))
	mux.HandleFunc("GET /internal/app-api/v1/users", s.withAuth("users.read", s.handleUsersList))
	mux.HandleFunc("GET /internal/app-api/v1/users/current", s.withAuth("users.read", s.handleCurrentUser))
	mux.HandleFunc("GET /internal/app-api/v1/users/{uid}/mounts", s.withAuth("shares.read", s.handleUserMounts))
	mux.HandleFunc("GET /internal/app-api/v1/storage/status", s.withAuth("nas.storage.read", s.handleStorageStatus))
	mux.HandleFunc("POST /internal/app-api/v1/display/switch", s.withAuth("hardware.display", s.handleDisplaySwitch))
	mux.HandleFunc("GET /internal/app-api/v1/instances", s.withAuth("instances.manage", s.handleInstancesList))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/start", s.withAuth("instances.manage", s.handleInstanceStart))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/stop", s.withAuth("instances.manage", s.handleInstanceStop))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/restart", s.withAuth("instances.manage", s.handleInstanceRestart))
	mux.HandleFunc("DELETE /internal/app-api/v1/instances/{username}", s.withAuth("instances.manage", s.handleInstanceDelete))
	mux.HandleFunc("POST /internal/app-api/v1/instances-restart-all", s.withAuth("instances.manage", s.handleInstancesRestartAll))
	mux.HandleFunc("PUT /internal/app-api/v1/instance-policy", s.withAuth("instances.manage", s.handleInstancePolicy))
	mux.HandleFunc("GET /internal/app-api/v1/tasks", s.withAuth("scheduler.manage", s.handleSDKTasksList))
	mux.HandleFunc("POST /internal/app-api/v1/tasks", s.withAuth("scheduler.manage", s.handleSDKTaskUpsert))
	mux.HandleFunc("PATCH /internal/app-api/v1/tasks/{id}", s.withAuth("scheduler.manage", s.handleSDKTaskPatch))
	mux.HandleFunc("DELETE /internal/app-api/v1/tasks/{id}", s.withAuth("scheduler.manage", s.handleSDKTaskDelete))
	mux.HandleFunc("POST /internal/app-api/v1/tasks/{id}/cancel", s.withAuth("scheduler.manage", s.handleSDKTaskCancel))
	mux.HandleFunc("POST /internal/app-api/v1/tasks/{id}/log", s.withAuth("scheduler.manage", s.handleSDKTaskLog))
	mux.HandleFunc("GET /internal/app-api/v1/schedules", s.withAuth("scheduler.manage", s.handleSDKSchedulesList))
	mux.HandleFunc("PUT /internal/app-api/v1/schedules/{name}", s.withAuth("scheduler.manage", s.handleSDKSchedulePut))
	mux.HandleFunc("DELETE /internal/app-api/v1/schedules/{name}", s.withAuth("scheduler.manage", s.handleSDKScheduleDelete))
	mux.HandleFunc("POST /internal/app-api/v1/schedules/{name}/run", s.withAuth("scheduler.manage", s.handleSDKScheduleRun))
	mux.HandleFunc("POST /internal/app-api/v1/schedules/{name}/cancel", s.withAuth("scheduler.manage", s.handleSDKScheduleCancel))
	mux.HandleFunc("POST /internal/app-api/v1/storage/register-path", s.withAuth("", s.handleStorageRegisterPath))
	if s.mgr != nil {
		bpHandler := backupprovider.NewHandler(s.mgr.BackupProviderService(), backupprovider.ModeHostSock)
		mux.Handle("/internal/app-api/v1/backup-provider/", s.withAuth("backup.provider", func(w http.ResponseWriter, r *http.Request) {
			if destRoot := strings.TrimSpace(r.URL.Query().Get("dest_root")); strings.HasPrefix(destRoot, "/mnt/volumes/") {
				s.mgr.RecordAppExternalPath(s.appID, destRoot, "backup_storage", "Backup Storage Destination")
			}
			bpHandler.ServeHTTP(w, r)
		}))
	}
	return mux
}

func (s *HostAPIServer) withAuth(requiredPerm string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writeAppError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		tok := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
			writeAppError(w, http.StatusUnauthorized, "invalid app token")
			return
		}
		if requiredPerm != "" && !s.perms[requiredPerm] {
			writeAppError(w, http.StatusForbidden, fmt.Sprintf("missing manifest permission %q", requiredPerm))
			return
		}
		next(w, r)
	}
}

func (s *HostAPIServer) handleStorageRegisterPath(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path  string `json:"path"`
		Label string `json:"label"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Path) == "" {
		writeAppError(w, http.StatusBadRequest, "path is required")
		return
	}
	if s.mgr != nil {
		s.mgr.RecordAppExternalPath(s.appID, body.Path, "config_path", body.Label)
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *HostAPIServer) handleTrayInvalidate(w http.ResponseWriter, _ *http.Request) {
	s.mgr.InvalidateTrayCache(s.appID)
	s.mgr.PublishEvent("apps.tray.updated", map[string]string{"app_id": s.appID})
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *HostAPIServer) handleNotification(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title   string            `json:"title"`
		Message string            `json:"message"`
		Details string            `json:"details"`
		Level   string            `json:"level"`
		Meta    map[string]string `json:"meta,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid notification payload")
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		body.Title = s.appID
	}
	if strings.TrimSpace(body.Message) == "" {
		writeAppError(w, http.StatusBadRequest, "message is required")
		return
	}
	if body.Level == "" {
		body.Level = "info"
	}
	if err := s.mgr.SendAppNotification(r.Context(), s.appID, body.Level, body.Title, body.Message, body.Details, body.Meta); err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"sent": true})
}

func (s *HostAPIServer) handleCurrentUser(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	writeAppJSON(w, http.StatusOK, map[string]any{
		"uid":      uid,
		"app_id":   s.appID,
		"language": s.mgr.ResolveLanguage(uid),
	})
}

func (s *HostAPIServer) handleUsersList(w http.ResponseWriter, _ *http.Request) {
	usersOut := []map[string]any{}
	if s.mgr != nil && s.mgr.systemClient != nil {
		if uRaw, err := s.mgr.systemClient.ReadVaultFile("users.json"); err == nil {
			var uCfg runtime.UsersConfig
			if json.Unmarshal(uRaw, &uCfg) == nil {
				for _, u := range uCfg.Users {
					if strings.EqualFold(u.Username, "guest") || u.Username == "" {
						continue
					}
					isAdmin := strings.EqualFold(u.Role, "admin")
					for _, g := range u.Groups {
						if strings.EqualFold(g, "administrators") || strings.EqualFold(g, "admin") {
							isAdmin = true
							break
						}
					}
					usersOut = append(usersOut, map[string]any{
						"uid":      strconv.Itoa(u.UID),
						"gid":      1001,
						"username": u.Username,
						"is_admin": isAdmin,
					})
				}
			}
		}
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"users": usersOut})
}

func (s *HostAPIServer) handleUserMounts(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	reqUsername := strings.TrimSpace(r.URL.Query().Get("username"))
	mounts := []map[string]any{}
	roots := []map[string]any{}
	homeEnabled := false
	resolvedUsername := reqUsername
	numericUID := 0

	if s.mgr != nil {
		if app, ok := s.mgr.GetInstalled(s.appID); ok && app != nil && app.Manifest.FolderAccess != nil {
			for _, sf := range app.Manifest.FolderAccess.SharedFolders {
				hostPath := strings.TrimSpace(app.SharedFolderMounts[sf.ID])
				if hostPath == "" {
					continue
				}
				mounts = append(mounts, map[string]any{
					"id":             sf.ID,
					"label":          sf.Label,
					"container_path": sf.ContainerPath,
					"mode":           sf.Mode,
				})
			}

			if (app.Manifest.FolderAccess.MountUserHome || app.Manifest.FolderAccess.MountUserPermittedShares) && s.mgr.systemClient != nil {
				var user runtime.IdentityUser
				userFound := false
				if uRaw, err := s.mgr.systemClient.ReadVaultFile("users.json"); err == nil {
					var uCfg runtime.UsersConfig
					if json.Unmarshal(uRaw, &uCfg) == nil {
						for _, u := range uCfg.Users {
							if (uid != "" && strconv.Itoa(u.UID) == uid) ||
								(reqUsername != "" && strings.EqualFold(u.Username, reqUsername)) ||
								(uid != "" && strings.EqualFold(u.Username, uid)) {
								user = u
								userFound = true
								break
							}
						}
					}
				}
				if userFound {
					numericUID = user.UID
					resolvedUsername = user.Username
				} else if n, perr := strconv.Atoi(uid); perr == nil && n > 0 {
					numericUID = n
				}

				isAdmin := userFound && strings.EqualFold(user.Role, "admin")
				var userGroups []runtime.IdentityGroup
				if userFound {
					if gRaw, gErr := s.mgr.systemClient.ReadVaultFile("groups.json"); gErr == nil {
						var gCfg runtime.GroupsConfig
						if json.Unmarshal(gRaw, &gCfg) == nil {
							gSet := make(map[string]bool, len(user.Groups))
							for _, gn := range user.Groups {
								gSet[strings.ToLower(gn)] = true
								if strings.EqualFold(gn, "administrators") || strings.EqualFold(gn, "admin") {
									isAdmin = true
								}
							}
							for _, g := range gCfg.Groups {
								if gSet[strings.ToLower(g.Name)] {
									userGroups = append(userGroups, g)
								}
							}
						}
					}
				}

				locs, lErr := s.mgr.FetchStorageLocations(r.Context())
				if lErr == nil {
					volByID := make(map[string]storage.StorageLocationVolumeView, len(locs.Volumes))
					for _, v := range locs.Volumes {
						if v.Mounted && strings.TrimSpace(v.MountPath) != "" {
							volByID[v.VolumeID] = v
						}
					}

					if app.Manifest.FolderAccess.MountUserHome {
						uhEnabled := locs.UserHomeEnabled
						homeVolID := ""
						for _, role := range locs.Roles {
							if role.Role == storage.RoleUserHome {
								if role.UserHomeEnabled {
									uhEnabled = true
								}
								homeVolID = role.VolumeID
								break
							}
						}
						if uhEnabled && homeVolID != "" && resolvedUsername != "" && !strings.EqualFold(resolvedUsername, "guest") {
							if v, vok := volByID[homeVolID]; vok {
								homeEnabled = true
								homeHostDir := filepath.Join(filepath.Clean(v.MountPath), "@homes", resolvedUsername)
								if _, stErr := os.Stat(homeHostDir); os.IsNotExist(stErr) {
									if os.MkdirAll(homeHostDir, 0o755) == nil && numericUID > 0 {
										_ = os.Chown(homeHostDir, numericUID, 1001)
									}
								}
								var homeQuota uint64
								if userFound {
									homeQuota = runtime.ResolveEffectiveQuota(user, userGroups, "user_home").EffectiveBytes
								}
								volFree := statfsFreeBytes(homeHostDir)
								roots = append(roots, map[string]any{
									"id":             "home",
									"name":           "home",
									"kind":           "user_home",
									"virtual_path":   "/home",
									"container_path": fmt.Sprintf("/puq/volumes/%s/homes/%s", v.VolumeID, resolvedUsername),
									"mode":           "rw",
									"quota_bytes":    homeQuota,
									"free_bytes":     volFree,
								})
							}
						}
					}

					if app.Manifest.FolderAccess.MountUserPermittedShares {
						if sfRaw, sErr := s.mgr.systemClient.ReadVaultFile("shared-folders.json"); sErr == nil {
							var sfCfg storage.SharedFoldersConfig
							if json.Unmarshal(sfRaw, &sfCfg) == nil {
								for _, sf := range sfCfg.Folders {
									v, vok := volByID[sf.VolumeID]
									if !vok {
										continue
									}
									perm := runtime.FolderPermNoAccess
									hasExplicit := userFound && user.FolderPerms[sf.ID] != ""
									if !hasExplicit && userFound {
										for _, g := range userGroups {
											if g.FolderPerms[sf.ID] != "" {
												hasExplicit = true
												break
											}
										}
									}
									if hasExplicit {
										perm = runtime.ResolveFolderPermission(user, userGroups, sf.ID)
									} else if isAdmin {
										perm = runtime.FolderPermReadWrite
									}
									if perm != runtime.FolderPermReadWrite && perm != runtime.FolderPermReadOnly {
										continue
									}
									shareHostDir := filepath.Join(filepath.Clean(v.MountPath), "@shares", sf.Name)
									if fi, stErr := os.Stat(shareHostDir); stErr != nil || !fi.IsDir() {
										continue
									}
									mode := "ro"
									if perm == runtime.FolderPermReadWrite {
										mode = "rw"
									}
									var effQuota uint64
									if userFound {
										effQuota = runtime.ResolveEffectiveQuota(user, userGroups, "share:"+sf.ID).EffectiveBytes
									}
									if sf.QuotaBytes > 0 && (effQuota == 0 || sf.QuotaBytes < effQuota) {
										effQuota = sf.QuotaBytes
									}
									volFree := statfsFreeBytes(shareHostDir)
									roots = append(roots, map[string]any{
										"id":             "share:" + sf.ID,
										"name":           sf.Name,
										"kind":           "shared_folder",
										"virtual_path":   "/" + sf.Name,
										"container_path": fmt.Sprintf("/puq/volumes/%s/shares/%s", v.VolumeID, sf.Name),
										"mode":           mode,
										"quota_bytes":    effQuota,
										"free_bytes":     volFree,
									})
								}
							}
						}
					}
				}
			}
		}
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"uid":          uid,
		"username":     resolvedUsername,
		"numeric_uid":  numericUID,
		"numeric_gid":  1001,
		"home_enabled": homeEnabled,
		"mounts":       mounts,
		"roots":        roots,
	})
}

func statfsFreeBytes(path string) uint64 {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) == nil && st.Bsize > 0 {
		return st.Bavail * uint64(st.Bsize)
	}
	return 0
}

func (s *HostAPIServer) handleStorageStatus(w http.ResponseWriter, r *http.Request) {
	locs, err := s.mgr.FetchStorageLocations(r.Context())
	if err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, locs)
}

func (s *HostAPIServer) handleDisplaySwitch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Connector string `json:"connector"`
		Mode      string `json:"mode"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeAppError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	res, err := s.mgr.SwitchAppDisplay(s.appID, body.Connector, body.Mode)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *HostAPIServer) handleInstancesList(w http.ResponseWriter, r *http.Request) {
	list, idleMins, err := s.mgr.ListUserInstances(r.Context(), s.appID)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"instances":          list,
		"idle_sleep_minutes": idleMins,
	})
}

func (s *HostAPIServer) handleInstanceStart(w http.ResponseWriter, r *http.Request) {
	if _, err := s.mgr.EnsureUserInstanceRunning(r.Context(), s.appID, r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"started": true})
}

func (s *HostAPIServer) handleInstanceStop(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.StopUserInstance(r.Context(), s.appID, r.PathValue("username"), false); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"stopped": true})
}

func (s *HostAPIServer) handleInstanceRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RestartUserInstance(r.Context(), s.appID, r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted": true})
}

func (s *HostAPIServer) handleInstanceDelete(w http.ResponseWriter, r *http.Request) {
	del := r.URL.Query().Get("delete_data") == "true" || r.URL.Query().Get("delete_data") == "1"
	if err := s.mgr.StopUserInstance(r.Context(), s.appID, r.PathValue("username"), del); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true, "delete_data": del})
}

func (s *HostAPIServer) handleInstancesRestartAll(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RestartAllUserInstances(r.Context(), s.appID); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted_all": true})
}

func (s *HostAPIServer) handleInstancePolicy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IdleSleepMinutes int `json:"idle_sleep_minutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid policy payload")
		return
	}
	mins, err := s.mgr.UpdateInstancePolicy(r.Context(), s.appID, body.IdleSleepMinutes)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"idle_sleep_minutes": mins})
}

// AppSocketClient queries /_puq/v1/* on an app's primary_service app.sock.
type AppSocketClient struct {
	sock string
	http *http.Client
}

// NewAppSocketClient returns an AppSocketClient for app.sock.
func NewAppSocketClient(appSock string) *AppSocketClient {
	return &AppSocketClient{
		sock: appSock,
		http: docker.NewUnixClient(appSock, 5*time.Second),
	}
}

// Health checks GET /_puq/v1/health.
func (c *AppSocketClient) Health(ctx context.Context) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/_puq/v1/health", nil)
	if err != nil {
		return false, err.Error()
	}
	res, err := c.http.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("HTTP %d", res.StatusCode)
	}
	return true, "ok"
}

// SendEvent posts an event to POST /_puq/v1/events.
func (c *AppSocketClient) SendEvent(ctx context.Context, evType string, payload map[string]any) error {
	raw, _ := json.Marshal(map[string]any{
		"type":      evType,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"payload":   payload,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/_puq/v1/events", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return fmt.Errorf("app event returned HTTP %d", res.StatusCode)
	}
	return nil
}
