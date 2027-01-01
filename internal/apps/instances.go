// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ServiceContainerView describes one service container inside an installed app stack.
type ServiceContainerView struct {
	Name        string `json:"name"`
	Role        string `json:"role"` // "primary" | "worker"
	Image       string `json:"image"`
	ContainerID string `json:"container_id,omitempty"`
	State       string `json:"state"`
	Status      string `json:"status,omitempty"`
}

// UserInstanceView describes a per-user container instance for per-user-instance apps.
type UserInstanceView struct {
	Username     string `json:"username"`
	Slug         string `json:"slug"`
	Project      string `json:"project"`
	Status       string `json:"status"` // "running" | "sleeping"
	Health       string `json:"health"`
	ContainerID  string `json:"container_id,omitempty"`
	DataPath     string `json:"data_path,omitempty"`
	HasData      bool   `json:"has_data"`
	StartedAt    string `json:"started_at,omitempty"`
	LastActiveAt string `json:"last_active_at,omitempty"`
	IdleSeconds  int64  `json:"idle_seconds"`
}

type userInstanceRuntime struct {
	appID        string
	username     string
	slug         string
	project      string
	paths        RuntimePaths
	hostAPI      *HostAPIServer
	startedAt    time.Time
	lastActiveAt time.Time
}

func sanitizeUserSlug(username string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(username)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == '-' || r == '_' {
			b.WriteRune('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if len(base) > 24 {
		base = base[:24]
	}
	if base == "" {
		base = "user"
	}
	sum := sha256.Sum256([]byte(username))
	return base + "-" + hex.EncodeToString(sum[:3])
}

func (m *Manager) userInstanceLock(key string) *sync.Mutex {
	m.instLockMu.Lock()
	defer m.instLockMu.Unlock()
	if m.instLocks == nil {
		m.instLocks = make(map[string]*sync.Mutex)
	}
	lk, ok := m.instLocks[key]
	if !ok {
		lk = &sync.Mutex{}
		m.instLocks[key] = lk
	}
	return lk
}

func (m *Manager) userInstanceRuntimePaths(appID, slug string) RuntimePaths {
	usersBase := filepath.Join(m.runBaseDir, appID, "users")
	base := filepath.Join(usersBase, slug)
	primaryDir := filepath.Join(base, "primary-puq")
	workerDir := filepath.Join(base, "worker-puq")
	return RuntimePaths{
		BaseDir:         base,
		PrimaryPuqDir:   primaryDir,
		WorkerPuqDir:    workerDir,
		AppSocket:       filepath.Join(primaryDir, "app.sock"),
		HostSocket:      filepath.Join(primaryDir, "host.sock"),
		DockerProxySock: filepath.Join(m.runBaseDir, appID, "docker.sock"),
		TokenFile:       filepath.Join(primaryDir, "app.token"),
		ContextFile:     filepath.Join(primaryDir, "context.json"),
		I18nDir:         filepath.Join(primaryDir, "i18n"),
		CABundleFile:    filepath.Join(base, "ca-certificates.crt"),
		TimezoneFile:    filepath.Join(base, "timezone"),
		LocaltimeFile:   filepath.Join(base, "localtime"),
		ComposeFile:     filepath.Join(base, "compose.generated.json"),
	}
}

func (m *Manager) resolveUserSlotPaths(app *InstalledApp, username string) (map[string]string, error) {
	if len(app.Manifest.StorageSlots) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(app.Manifest.StorageSlots))
	for _, sl := range app.Manifest.StorageSlots {
		sharedSlotDir := app.SlotVolumes[sl.ID]
		if sharedSlotDir == "" {
			continue
		}
		// sharedSlotDir is <mount>/@puq-apps/<appID>/slots/<slotID>; derive <mount>/@puq-apps/<appID>.
		appRoot := filepath.Dir(filepath.Dir(sharedSlotDir))
		userSlotDir := filepath.Join(appRoot, "users", username, "slots", sl.ID)
		if err := os.MkdirAll(userSlotDir, 0o755); err != nil {
			return nil, err
		}
		out[sl.ID] = userSlotDir
	}
	return out, nil
}

// EnsureUserInstanceRunning wakes or spawns a dedicated container stack for username and bumps activity.
func (m *Manager) EnsureUserInstanceRunning(ctx context.Context, appID, username string) (RuntimePaths, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return RuntimePaths{}, fmt.Errorf("app %q not found", appID)
	}
	if app.Manifest.ExecutionMode != "per-user-instance" {
		return RuntimePaths{}, fmt.Errorf("app %q is not per-user-instance", appID)
	}
	if app.Status != "running" {
		return RuntimePaths{}, errors.New("application is stopped; start it in App Center first")
	}
	if err := m.checkAppStorageOperational(ctx, app); err != nil {
		return RuntimePaths{}, err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return RuntimePaths{}, errors.New("username is required")
	}

	slug := sanitizeUserSlug(username)
	instKey := appID + ":" + slug

	lk := m.userInstanceLock(instKey)
	lk.Lock()
	defer lk.Unlock()

	m.mu.Lock()
	existing := m.userInstances[instKey]
	if existing != nil {
		existing.lastActiveAt = time.Now().UTC()
		paths := existing.paths
		m.mu.Unlock()
		if ok, _ := NewAppSocketClient(paths.AppSocket).Health(ctx); ok {
			return paths, nil
		}
	} else {
		m.mu.Unlock()
	}

	if err := m.ensureDockerReady(ctx); err != nil {
		return RuntimePaths{}, err
	}

	reg := m.loadRegionalOptions()
	tz := reg.Timezone
	if tz == "" {
		tz = "UTC"
	}
	caPEMs := m.loadTrustedCAPEMs()
	usersBase := filepath.Join(m.runBaseDir, app.ID, "users")
	paths, err := PrepareRuntimePaths(usersBase, slug, app.AppToken, caPEMs, tz, app.Locales)
	if err != nil {
		return RuntimePaths{}, fmt.Errorf("prepare user runtime paths: %w", err)
	}

	if existing != nil && existing.hostAPI != nil {
		_ = existing.hostAPI.Stop(ctx)
	}
	hostAPI := NewHostAPIServer(app.ID, app.AppToken, app.Manifest.Permissions, paths.HostSocket, m)
	if err := hostAPI.Start(); err != nil {
		return RuntimePaths{}, fmt.Errorf("start user host.sock: %w", err)
	}

	userSlots, err := m.resolveUserSlotPaths(app, username)
	if err != nil {
		_ = hostAPI.Stop(ctx)
		return RuntimePaths{}, err
	}

	hostname, _ := os.Hostname()
	ctxApp := *app
	ctxApp.SlotVolumes = userSlots
	ctxPayload := BuildRuntimeContext(hostname, "1.0.0", reg, &ctxApp)
	if err := WriteContextJSON(paths, ctxPayload); err != nil {
		_ = hostAPI.Stop(ctx)
		return RuntimePaths{}, err
	}

	extraBinds := m.resolveFolderAccessBinds(ctx, app)
	if _, err := RenderComposeJSONWithExtraBinds(app, paths, userSlots, tz, username, extraBinds); err != nil {
		_ = hostAPI.Stop(ctx)
		return RuntimePaths{}, err
	}

	project := "puqapp-" + app.ID + "-u-" + slug
	if err := m.engine.ComposeUp(ctx, project, paths.ComposeFile, nil); err != nil {
		_ = hostAPI.Stop(ctx)
		return RuntimePaths{}, err
	}

	appClient := NewAppSocketClient(paths.AppSocket)
	for i := 0; i < 24; i++ {
		if ok, _ := appClient.Health(ctx); ok {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	now := time.Now().UTC()
	m.mu.Lock()
	if m.userInstances == nil {
		m.userInstances = make(map[string]*userInstanceRuntime)
	}
	m.userInstances[instKey] = &userInstanceRuntime{
		appID:        app.ID,
		username:     username,
		slug:         slug,
		project:      project,
		paths:        paths,
		hostAPI:      hostAPI,
		startedAt:    now,
		lastActiveAt: now,
	}
	m.mu.Unlock()
	m.appendAppLog(app.ID, "INFO", "Started per-user instance for user %q (project=%s)", username, project)
	m.PublishEvent("apps.changed", map[string]string{"app_id": app.ID, "action": "instance_started", "username": username})
	return paths, nil
}

// StopUserInstance stops and removes a user's container stack (preserving data unless deleteData is true).
func (m *Manager) StopUserInstance(ctx context.Context, appID, username string, deleteData bool) error {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return fmt.Errorf("app %q not found", appID)
	}
	slug := sanitizeUserSlug(username)
	instKey := appID + ":" + slug

	lk := m.userInstanceLock(instKey)
	lk.Lock()
	defer lk.Unlock()

	m.mu.Lock()
	rt := m.userInstances[instKey]
	delete(m.userInstances, instKey)
	m.mu.Unlock()

	paths := m.userInstanceRuntimePaths(appID, slug)
	project := "puqapp-" + appID + "-u-" + slug
	if rt != nil {
		paths = rt.paths
		project = rt.project
	}
	if _, err := os.Stat(paths.ComposeFile); err == nil {
		_ = m.engine.ComposeDown(ctx, project, paths.ComposeFile, deleteData)
	}
	if rt != nil && rt.hostAPI != nil {
		_ = rt.hostAPI.Stop(ctx)
	}
	_ = os.RemoveAll(paths.BaseDir)

	if deleteData {
		for _, sharedSlotDir := range app.SlotVolumes {
			if sharedSlotDir == "" {
				continue
			}
			appRoot := filepath.Dir(filepath.Dir(sharedSlotDir))
			_ = os.RemoveAll(filepath.Join(appRoot, "users", username))
		}
	}
	m.appendAppLog(appID, "INFO", "Stopped per-user instance for user %q (delete_data=%v)", username, deleteData)
	m.PublishEvent("apps.changed", map[string]string{"app_id": appID, "action": "instance_stopped", "username": username})
	return nil
}

// RestartUserInstance stops and respawns a single user's container stack.
func (m *Manager) RestartUserInstance(ctx context.Context, appID, username string) error {
	if err := m.StopUserInstance(ctx, appID, username, false); err != nil {
		return err
	}
	_, err := m.EnsureUserInstanceRunning(ctx, appID, username)
	return err
}

// StopAllUserInstances stops all active per-user instances for appID.
func (m *Manager) StopAllUserInstances(ctx context.Context, appID string, deleteData bool) {
	m.mu.RLock()
	usernames := make([]string, 0)
	for _, rt := range m.userInstances {
		if rt.appID == appID {
			usernames = append(usernames, rt.username)
		}
	}
	m.mu.RUnlock()
	for _, u := range usernames {
		_ = m.StopUserInstance(ctx, appID, u, deleteData)
	}
}

// RestartAllUserInstances restarts all currently running user instances for appID.
func (m *Manager) RestartAllUserInstances(ctx context.Context, appID string) error {
	m.mu.RLock()
	usernames := make([]string, 0)
	for _, rt := range m.userInstances {
		if rt.appID == appID {
			usernames = append(usernames, rt.username)
		}
	}
	m.mu.RUnlock()
	for _, u := range usernames {
		if err := m.RestartUserInstance(ctx, appID, u); err != nil {
			return err
		}
	}
	return nil
}

// ListUserInstances returns all active and sleeping user instances for a per-user-instance app.
func (m *Manager) ListUserInstances(ctx context.Context, appID string) ([]UserInstanceView, int, error) {
	app, ok := m.GetInstalled(appID)
	if !ok {
		return nil, 0, fmt.Errorf("app %q not found", appID)
	}
	idleLimit := effectiveIdleSleepMinutes(app)

	byUser := make(map[string]*UserInstanceView)
	for _, sharedSlotDir := range app.SlotVolumes {
		if sharedSlotDir == "" {
			continue
		}
		appRoot := filepath.Dir(filepath.Dir(sharedSlotDir))
		usersDir := filepath.Join(appRoot, "users")
		entries, err := os.ReadDir(usersDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			u := ent.Name()
			byUser[u] = &UserInstanceView{
				Username: u,
				Slug:     sanitizeUserSlug(u),
				Project:  "puqapp-" + appID + "-u-" + sanitizeUserSlug(u),
				Status:   "sleeping",
				Health:   "stopped",
				DataPath: filepath.Join(usersDir, u),
				HasData:  true,
			}
		}
	}

	m.mu.RLock()
	now := time.Now().UTC()
	for _, rt := range m.userInstances {
		if rt.appID != appID {
			continue
		}
		v, exists := byUser[rt.username]
		if !exists {
			v = &UserInstanceView{
				Username: rt.username,
				Slug:     rt.slug,
				Project:  rt.project,
			}
			byUser[rt.username] = v
		}
		v.Status = "running"
		v.Health = "ok"
		v.StartedAt = rt.startedAt.Format(time.RFC3339)
		v.LastActiveAt = rt.lastActiveAt.Format(time.RFC3339)
		v.IdleSeconds = int64(now.Sub(rt.lastActiveAt).Seconds())
	}
	m.mu.RUnlock()

	if containers, err := m.engine.ListContainers(ctx, false, "puqnas.app_id="+appID); err == nil {
		for _, ctr := range containers {
			u := ctr.Labels["puqnas.instance_user"]
			if u != "" {
				if v, ok := byUser[u]; ok && v.ContainerID == "" && len(ctr.ID) >= 12 {
					v.ContainerID = ctr.ID[:12]
				}
			}
		}
	}

	out := make([]UserInstanceView, 0, len(byUser))
	for _, v := range byUser {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, idleLimit, nil
}

// UpdateInstancePolicy updates the idle auto-sleep timeout (minutes, 0 = Never) for a per-user-instance app.
func (m *Manager) UpdateInstancePolicy(_ context.Context, appID string, idleSleepMinutes int) (int, error) {
	if idleSleepMinutes < 0 || idleSleepMinutes > 1440 {
		return 0, errors.New("idle_sleep_minutes must be between 0 and 1440")
	}
	app, ok := m.GetInstalled(appID)
	if !ok {
		return 0, fmt.Errorf("app %q not found", appID)
	}
	if app.Manifest.ExecutionMode != "per-user-instance" {
		return 0, fmt.Errorf("app %q is not per-user-instance", appID)
	}
	app.IdleSleepMinutes = &idleSleepMinutes
	app.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.updateStoredApp(app)
	m.PublishEvent("apps.changed", map[string]string{"app_id": appID, "action": "instance_policy_updated"})
	return idleSleepMinutes, nil
}

// PurgeDeletedNASUser stops and deletes per-user-instance containers and data for a deleted NAS user.
func (m *Manager) PurgeDeletedNASUser(ctx context.Context, username string) {
	username = strings.TrimSpace(username)
	if username == "" {
		return
	}
	m.mu.RLock()
	var targets []*InstalledApp
	for _, app := range m.installed {
		if app.Manifest.ExecutionMode == "per-user-instance" {
			del := true
			if app.Manifest.InstancePolicy != nil && !app.Manifest.InstancePolicy.DeleteUserDataOnUserDelete {
				del = false
			}
			if del {
				cp := *app
				targets = append(targets, &cp)
			}
		}
	}
	m.mu.RUnlock()
	for _, app := range targets {
		_ = m.StopUserInstance(ctx, app.ID, username, true)
	}
}

func effectiveIdleSleepMinutes(app *InstalledApp) int {
	if app == nil {
		return 0
	}
	if app.IdleSleepMinutes != nil {
		return *app.IdleSleepMinutes
	}
	if app.Manifest.InstancePolicy != nil {
		return app.Manifest.InstancePolicy.DefaultIdleSleepMinutes
	}
	return 15
}

func (m *Manager) startIdleReaper() {
	m.mu.Lock()
	if m.reaperStop != nil {
		m.mu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	m.reaperStop = stopCh
	m.mu.Unlock()

	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				m.reapIdleInstances()
				m.ReconcileQuotaVolumes(context.Background())
			}
		}
	}()
}

func (m *Manager) stopIdleReaper() {
	m.mu.Lock()
	ch := m.reaperStop
	m.reaperStop = nil
	m.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (m *Manager) reapIdleInstances() {
	now := time.Now().UTC()
	type expiredTarget struct {
		appID    string
		username string
	}
	var toSleep []expiredTarget

	m.mu.RLock()
	for _, rt := range m.userInstances {
		app := m.installed[rt.appID]
		mins := effectiveIdleSleepMinutes(app)
		if mins <= 0 {
			continue
		}
		if now.Sub(rt.lastActiveAt) >= time.Duration(mins)*time.Minute {
			toSleep = append(toSleep, expiredTarget{appID: rt.appID, username: rt.username})
		}
	}
	m.mu.RUnlock()

	for _, t := range toSleep {
		log.Printf("puqnas-apps: auto-sleeping idle instance %s for user %s", t.appID, t.username)
		m.appendAppLog(t.appID, "INFO", "Auto-sleeping idle per-user instance for user %q", t.username)
		_ = m.StopUserInstance(context.Background(), t.appID, t.username, false)
	}
}
