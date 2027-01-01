// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// AppRollbackInfo records a pre-update snapshot/backup so UpdateApp can be rolled back cleanly.
type AppRollbackInfo struct {
	PrevVersion   string            `json:"prev_version"`
	PrevManifest  AppManifest       `json:"prev_manifest"`
	PrevCompose   ComposeDefinition `json:"prev_compose"`
	SnapshotPath  string            `json:"snapshot_path,omitempty"`
	CreatedAt     string            `json:"created_at"`
}

// AppWidgetView exposes a running PUQ App widget for the Desktop Widgets Sidebar.
type AppWidgetView struct {
	AppID      string         `json:"app_id"`
	AppName    string         `json:"app_name"`
	Title      string         `json:"title"`
	Status     string         `json:"status"`
	RefreshSec int            `json:"refresh_sec"`
	Data       map[string]any `json:"data,omitempty"`
}

// MoveAppSlotStorage moves a persistent storage_slot of an installed app to another mounted Btrfs/NAS volume.
func (m *Manager) MoveAppSlotStorage(ctx context.Context, appID, slotID, targetVolumeID, targetMountPath string) (PublicAppView, error) {
	appID = strings.TrimSpace(appID)
	slotID = strings.TrimSpace(slotID)
	if !validAppIDRe.MatchString(appID) || slotID == "" {
		return PublicAppView{}, errors.New("valid app id and slot_id are required")
	}
	targetMountPath = filepath.Clean(strings.TrimSpace(targetMountPath))
	if targetMountPath == "" || targetMountPath == "." || targetMountPath == "/" {
		return PublicAppView{}, errors.New("valid target_mount_path is required")
	}

	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	oldMount, exists := app.SlotVolumes[slotID]
	if !exists || oldMount == "" {
		return PublicAppView{}, fmt.Errorf("storage slot %q not found on %q", slotID, appID)
	}
	oldPath := appSlotDir(oldMount, appID, slotID)
	newPath := appSlotDir(targetMountPath, appID, slotID)
	if filepath.Clean(oldPath) == filepath.Clean(newPath) {
		return PublicAppView{}, errors.New("slot is already located on target volume")
	}

	m.startOpProgress(appID, app.Name, "move_storage", 3, "stopping", fmt.Sprintf("Stopping %s before moving slot %s...", app.Name, slotID))
	m.appendOpLog(appID, "Moving slot %q from %s to volume %s (%s)", slotID, oldPath, targetVolumeID, newPath)
	wasRunning := strings.EqualFold(app.Status, "running")
	if wasRunning {
		if _, err := m.StopApp(ctx, appID); err != nil {
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	}

	m.updateOpProgress(appID, "copying", fmt.Sprintf("Copying slot %s data to %s...", slotID, targetVolumeID), 2, 3, 40, "", 0, 0, true)
	if err := os.MkdirAll(filepath.Dir(newPath), 0o750); err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}
	if _, err := os.Stat(oldPath); err == nil {
		_ = os.RemoveAll(newPath)
		if out, cerr := exec.CommandContext(ctx, "cp", "-a", "--reflink=auto", oldPath, newPath).CombinedOutput(); cerr != nil {
			_ = os.RemoveAll(newPath)
			err := fmt.Errorf("copy slot data: %w (%s)", cerr, strings.TrimSpace(string(out)))
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	} else {
		_ = os.MkdirAll(newPath, 0o750)
	}

	m.mu.Lock()
	cur := m.installed[appID]
	if cur != nil {
		if cur.SlotVolumes == nil {
			cur.SlotVolumes = map[string]string{}
		}
		if cur.SlotVolumeIDs == nil {
			cur.SlotVolumeIDs = map[string]string{}
		}
		cur.SlotVolumes[slotID] = targetMountPath
		cur.SlotVolumeIDs[slotID] = targetVolumeID
		cur.UpdatedAt = nowRFC3339()
	}
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.syncInstalledAppFootprint(cur)
	m.saveStorageLedgerToVault()

	if wasRunning {
		m.updateOpProgress(appID, "starting", fmt.Sprintf("Restarting %s on new slot volume...", app.Name), 3, 3, 80, "", 0, 0, true)
		if _, err := m.StartApp(ctx, appID); err != nil {
			// Rollback slot path on start failure
			m.mu.Lock()
			if cur := m.installed[appID]; cur != nil {
				cur.SlotVolumes[slotID] = oldMount
			}
			m.mu.Unlock()
			m.saveInstalledToVault()
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	}

	removeSubvolumeOrDir(oldPath)
	m.syncInstalledAppFootprint(cur)
	m.saveStorageLedgerToVault()
	m.completeOpProgress(appID, fmt.Sprintf("Moved slot %s to %s", slotID, targetVolumeID))
	m.appendAppLog(appID, "INFO", "Moved storage slot %q to volume %s (%s)", slotID, targetVolumeID, newPath)
	return m.toPublicView(ctx, cur), nil
}

// CreatePreUpdateSnapshot records rollback metadata (and Btrfs snapshot when available) before UpdateApp.
func (m *Manager) CreatePreUpdateSnapshot(ctx context.Context, appID string) {
	m.mu.Lock()
	app := m.installed[appID]
	if app == nil {
		m.mu.Unlock()
		return
	}
	rb := &AppRollbackInfo{
		PrevVersion:  app.Version,
		PrevManifest: app.Manifest,
		PrevCompose:  app.Compose,
		CreatedAt:    nowRFC3339(),
	}
	for _, slotMount := range app.SlotVolumes {
		if slotMount == "" {
			continue
		}
		snapDir := filepath.Join(slotMount, "@puq-apps", ".snapshots")
		_ = os.MkdirAll(snapDir, 0o750)
		snapTarget := filepath.Join(snapDir, fmt.Sprintf("%s-pre-%s", appID, app.Version))
		_ = os.RemoveAll(snapTarget)
		srcDir := filepath.Join(slotMount, "@puq-apps", appID)
		if _, err := os.Stat(srcDir); err == nil {
			if exec.CommandContext(ctx, "btrfs", "subvolume", "snapshot", "-r", srcDir, snapTarget).Run() != nil {
				_ = exec.CommandContext(ctx, "cp", "-a", "--reflink=auto", srcDir, snapTarget).Run()
			}
			rb.SnapshotPath = snapTarget
		}
		break
	}
	app.RollbackSnapshot = rb
	m.syncInstalledAppFootprintLocked(app)
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.saveStorageLedgerToVault()
}

// RollbackAppUpdate reverts an application to its pre-update manifest, compose, and snapshot.
func (m *Manager) RollbackAppUpdate(ctx context.Context, appID string) (PublicAppView, error) {
	appID = strings.TrimSpace(appID)
	unlock := m.lifecycleLock(appID)
	defer unlock()

	app, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	if app.RollbackSnapshot == nil {
		return PublicAppView{}, errors.New("no rollback snapshot is available for this application")
	}

	m.startOpProgress(appID, app.Name, "rollback", 2, "stopping", fmt.Sprintf("Rolling back %s to %s...", app.Name, app.RollbackSnapshot.PrevVersion))
	m.appendOpLog(appID, "Rolling back %s from v%s to v%s", app.Name, app.Version, app.RollbackSnapshot.PrevVersion)
	wasRunning := strings.EqualFold(app.Status, "running")
	if wasRunning {
		_, _ = m.StopApp(ctx, appID)
	}

	rb := app.RollbackSnapshot
	if rb.SnapshotPath != "" {
		if _, err := os.Stat(rb.SnapshotPath); err == nil {
			for _, slotMount := range app.SlotVolumes {
				if slotMount == "" {
					continue
				}
				dstDir := filepath.Join(slotMount, "@puq-apps", appID)
				_ = os.RemoveAll(dstDir)
				_ = exec.CommandContext(ctx, "cp", "-a", "--reflink=auto", rb.SnapshotPath, dstDir).Run()
				break
			}
		}
	}

	m.mu.Lock()
	cur := m.installed[appID]
	if cur != nil {
		cur.Version = rb.PrevVersion
		cur.Manifest = rb.PrevManifest
		cur.Compose = rb.PrevCompose
		cur.RollbackSnapshot = nil
		cur.UpdatedAt = nowRFC3339()
	}
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.syncInstalledAppFootprint(cur)
	m.saveStorageLedgerToVault()

	if wasRunning {
		if _, err := m.StartApp(ctx, appID); err != nil {
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	}
	m.completeOpProgress(appID, fmt.Sprintf("Rolled back %s to %s", app.Name, rb.PrevVersion))
	m.appendAppLog(appID, "INFO", "Rolled back update to version %s", rb.PrevVersion)
	return m.toPublicView(ctx, cur), nil
}

// ListAppWidgets returns Desktop Widgets Sidebar items for running apps permitted to the caller.
func (m *Manager) ListAppWidgets(ctx context.Context, isAdmin bool, allowedApps []string) []AppWidgetView {
	allowedSet := map[string]bool{}
	for _, a := range allowedApps {
		allowedSet[strings.TrimSpace(a)] = true
	}
	m.mu.RLock()
	var candidates []*InstalledApp
	for _, app := range m.installed {
		if app == nil || !strings.EqualFold(app.Status, "running") {
			continue
		}
		hasWidgetPerm := false
		for _, p := range app.Manifest.Permissions {
			if p == "desktop.widget" {
				hasWidgetPerm = true
				break
			}
		}
		if !hasWidgetPerm && (app.Manifest.Integrations == nil || !app.Manifest.Integrations.Widget) && (app.Manifest.Widget == nil || !app.Manifest.Widget.Enabled) {
			continue
		}
		if !isAdmin {
			permitted := false
			for _, w := range app.Manifest.Windows {
				if allowedSet["app:"+app.ID+":"+w.ID] {
					permitted = true
					break
				}
			}
			if !permitted {
				continue
			}
		}
		candidates = append(candidates, app)
	}
	m.mu.RUnlock()

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
	out := make([]AppWidgetView, 0, len(candidates))
	for _, app := range candidates {
		title := app.Name
		refresh := 15
		endpoint := "/_puq/v1/state"
		if app.Manifest.Widget != nil {
			if app.Manifest.Widget.Title != "" {
				title = app.Manifest.Widget.Title
			}
			if app.Manifest.Widget.RefreshSec > 0 {
				refresh = app.Manifest.Widget.RefreshSec
			}
			if app.Manifest.Widget.Endpoint != "" {
				endpoint = app.Manifest.Widget.Endpoint
			}
		}
		wv := AppWidgetView{
			AppID:      app.ID,
			AppName:    app.Name,
			Title:      title,
			Status:     app.Status,
			RefreshSec: refresh,
		}
		sockPath := filepath.Join(m.runBaseDir, app.ID, "app.sock")
		if _, err := os.Stat(sockPath); err == nil {
			client := svc.NewUnixHTTPClient(sockPath, 800*time.Millisecond)
			req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix"+endpoint, nil)
			if rerr == nil {
				if resp, derr := client.Do(req); derr == nil && resp != nil {
					var data map[string]any
					_ = json.NewDecoder(resp.Body).Decode(&data)
					_ = resp.Body.Close()
					wv.Data = data
				}
			}
		}
		out = append(out, wv)
	}
	return out
}

func appSlotDir(mountRoot, appID, slotID string) string {
	return filepath.Join(mountRoot, "@puq-apps", appID, "slots", slotID)
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}
