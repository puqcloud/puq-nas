// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// UpdateApp upgrades an installed application in place from the remote catalog while preserving slots, token, and user data.
func (m *Manager) UpdateApp(ctx context.Context, appID, actorUsername, clientIP string, acceptEULA, autoMode bool) (PublicAppView, error) {
	appID = strings.TrimSpace(appID)
	if !validAppIDRe.MatchString(appID) {
		return PublicAppView{}, fmt.Errorf("invalid app id %q", appID)
	}

	unlock := m.lifecycleLock(appID)
	defer unlock()

	existing, ok := m.GetInstalled(appID)
	if !ok {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}

	m.startOpProgress(appID, existing.Name, "update", 6, "validating", "Fetching latest package manifest...")
	opCtx, cancelOp := m.beginCancellableOp(ctx, appID)
	defer cancelOp()
	ctx = opCtx

	resolved, found := m.findCatalogEntry(ctx, appID)
	if found && resolved.Entry.Manifest.Version == existing.Version {
		m.InvalidateCatalogCache()
		resolved, found = m.findCatalogEntry(ctx, appID)
	}
	if !found {
		err := fmt.Errorf("application %q was not found in any configured catalog repository", appID)
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	mf := resolved.Entry.Manifest
	comp := resolved.Entry.Compose
	m.appendOpLog(appID, "Resolved update manifest %s: current v%s -> target v%s (source=%s)", appID, existing.Version, mf.Version, resolved.SourceName)
	if err := ValidateManifestAndCompose(&mf, &comp); err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	eulaText, _ := m.resolveCatalogEntryEULA(ctx, resolved)
	if !autoMode && mf.License != nil && mf.License.Proprietary {
		if strings.TrimSpace(eulaText) == "" {
			eulaText = synthesizeProprietaryEULA(mf)
		}
		hash := ComputeEULASHA256(eulaText)
		if !m.HasAcceptedAppLicense(mf.ID, mf.Version, hash) {
			if !acceptEULA {
				err := errors.New("license agreement acceptance is required before updating proprietary application")
				m.failOpProgress(appID, err)
				return PublicAppView{}, err
			}
			if _, err := m.AcceptAppLicense(mf.ID, mf.Name, mf.Version, mf.License.SPDX, eulaText, actorUsername, clientIP); err != nil {
				m.failOpProgress(appID, err)
				return PublicAppView{}, err
			}
			m.appendAppLog("app-center", "INFO", "Accepted EULA for %s v%s (%s) by %s", mf.ID, mf.Version, mf.License.SPDX, actorUsername)
		}
	}

	m.updateOpProgress(appID, "engine", "Preparing Docker Engine runtime (@puq-docker)...", 2, 6, 15, "", 0, 0, true)
	if err := m.ensureDockerReady(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			m.cancelOpProgress(appID, "Update cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	if err := m.ensurePackageImagesAvailableWithForce(ctx, appID, comp, 20, 68, 3, 6, true); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			m.cancelOpProgress(appID, "Update cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			m.cancelOpProgress(appID, "Update cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	m.CreatePreUpdateSnapshot(ctx, appID)
	m.updateOpProgress(appID, "storage_slots", "Updating storage slots, icons, and network ports...", 4, 6, 75, "", 0, 0, true)

	icons := make(map[string]AppIconAsset)
	var iconData []byte
	var iconType string
	if pkgIconRel := strings.TrimSpace(resolved.Entry.Icons["package"]); pkgIconRel != "" {
		if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, pkgIconRel); err == nil && len(d) > 0 {
			iconData = d
			iconType = mt
			icons["package"] = AppIconAsset{Data: d, MediaType: mt}
		}
	} else if strings.TrimSpace(mf.Icon) != "" {
		if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, mf.Icon); err == nil && len(d) > 0 {
			iconData = d
			iconType = mt
			icons["package"] = AppIconAsset{Data: d, MediaType: mt}
		}
	}
	if len(iconData) == 0 && len(existing.IconData) > 0 {
		iconData = existing.IconData
		iconType = existing.IconMediaType
		if pkgIcon, exists := existing.Icons["package"]; exists {
			icons["package"] = pkgIcon
		}
	}
	for _, w := range mf.Windows {
		rel := strings.TrimSpace(resolved.Entry.Icons[w.ID])
		if rel == "" {
			rel = strings.TrimSpace(w.Icon)
		}
		if rel != "" {
			if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, rel); err == nil && len(d) > 0 {
				icons["window:"+w.ID] = AppIconAsset{Data: d, MediaType: mt}
				continue
			}
		}
		if prev, exists := existing.Icons["window:"+w.ID]; exists {
			icons["window:"+w.ID] = prev
		}
	}
	if mf.Tray != nil && mf.Tray.Enabled {
		if rel := strings.TrimSpace(resolved.Entry.Icons["tray:default"]); rel != "" {
			if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, rel); err == nil && len(d) > 0 {
				icons["tray:default"] = AppIconAsset{Data: d, MediaType: mt}
			}
		} else if strings.TrimSpace(mf.Tray.Icon) != "" {
			if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, mf.Tray.Icon); err == nil && len(d) > 0 {
				icons["tray:default"] = AppIconAsset{Data: d, MediaType: mt}
			}
		}
		for k, mfRel := range mf.Tray.Icons {
			rel := strings.TrimSpace(resolved.Entry.Icons["tray:"+k])
			if rel == "" {
				rel = strings.TrimSpace(mfRel)
			}
			if rel != "" {
				if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, rel); err == nil && len(d) > 0 {
					icons["tray:"+k] = AppIconAsset{Data: d, MediaType: mt}
				}
			}
		}
	}

	// Preserve existing storage slots; provision only newly declared slots.
	slotHostPaths := make(map[string]string, len(existing.SlotVolumes))
	for k, v := range existing.SlotVolumes {
		slotHostPaths[k] = v
	}
	slotVolIDs := make(map[string]string, len(existing.SlotVolumeIDs))
	for k, v := range existing.SlotVolumeIDs {
		slotVolIDs[k] = v
	}
	var newSlots []StorageSlotSpec
	for _, sl := range mf.StorageSlots {
		if _, exists := slotHostPaths[sl.ID]; !exists {
			newSlots = append(newSlots, sl)
		}
	}
	if len(newSlots) > 0 {
		m.appendOpLog(appID, "Provisioning %d new storage slot(s)...", len(newSlots))
		locs, err := m.FetchStorageLocations(ctx)
		if err != nil {
			err = fmt.Errorf("query storage locations: %w", err)
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
		newHost, newIDs, err := m.resolveSlotPaths(newSlots, nil, locs, mf.ID)
		if err != nil {
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
		for k, v := range newHost {
			slotHostPaths[k] = v
		}
		for k, v := range newIDs {
			slotVolIDs[k] = v
		}
	}

	currentPorts := make(map[string]int, len(existing.AssignedPorts))
	ownedPorts := make(map[string]int, len(existing.AssignedPorts))
	for id, ap := range existing.AssignedPorts {
		currentPorts[id] = ap.HostPort
		ownedPorts[id] = ap.HostPort
	}
	assignedPorts, err := AllocateAppPortsWithOwned(mf.Ports, currentPorts, m.collectUsedPorts(appID), ownedPorts)
	if err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	winModes := make(map[string]string, len(mf.Windows))
	for _, w := range mf.Windows {
		if w.OpenMode == "both" {
			if prev, exists := existing.WindowOpenModes[w.ID]; exists && (prev == "window" || prev == "new_tab") {
				winModes[w.ID] = prev
			} else if w.DefaultOpenMode == "new_tab" {
				winModes[w.ID] = "new_tab"
			} else {
				winModes[w.ID] = "window"
			}
		}
	}

	cfgValues := make(map[string]any, len(existing.ConfigValues))
	for k, v := range existing.ConfigValues {
		cfgValues[k] = v
	}
	for _, f := range mf.ConfigSchema {
		if _, exists := cfgValues[f.Key]; !exists && f.Default != nil {
			cfgValues[f.Key] = f.Default
		}
	}

	if err := ctx.Err(); err != nil {
		m.failOpProgress(appID, err)
		return PublicAppView{}, err
	}

	wasRunning := existing.Status == "running"
	m.updateOpProgress(appID, "starting_containers", "Applying update and restarting containers...", 5, 6, 86, "", 0, 0, true)
	m.appendOpLog(appID, "Stopping old container stack (was_running=%v)...", wasRunning)

	if existing.Manifest.ExecutionMode == "per-user-instance" {
		m.StopAllUserInstances(ctx, appID, false)
	} else if m.engine != nil {
		paths := m.RuntimePathsFor(appID)
		_ = m.engine.ComposeStop(ctx, "puqapp-"+appID, paths.ComposeFile)
	}
	m.stopAppRuntime(ctx, appID)

	now := time.Now().UTC().Format(time.RFC3339)
	updated := &InstalledApp{
		ID:               mf.ID,
		Name:             mf.Name,
		Version:          mf.Version,
		Status:           "stopped",
		Health:           "unknown",
		AppToken:         existing.AppToken,
		Manifest:         mf,
		Compose:          comp,
		Locales:          resolved.Entry.Locales,
		IconData:         iconData,
		IconMediaType:    iconType,
		Icons:            icons,
		SlotVolumes:      slotHostPaths,
		SlotVolumeIDs:    slotVolIDs,
		AssignedPorts:    assignedPorts,
		AssignedGPUs:     append([]string(nil), existing.AssignedGPUs...),
		ConfigValues:     cfgValues,
		WindowOpenModes:  winModes,
		AutoUpdateMode:   existing.AutoUpdateMode,
		IdleSleepMinutes: existing.IdleSleepMinutes,
		SeededWindowIDs:  append([]string(nil), existing.SeededWindowIDs...),
		Source:           resolved.SourceName,
		SourceType:       resolved.SourceType,
		InstalledAt:      existing.InstalledAt,
		UpdatedAt:        now,
	}

	if wasRunning {
		m.appendOpLog(appID, "Deploying and starting updated container stack v%s...", mf.Version)
		if err := m.deployAndStartApp(ctx, updated); err != nil {
			m.appendAppLog(appID, "ERROR", "Update start failed for %s v%s: %v; rolling back to v%s", appID, mf.Version, err, existing.Version)
			prevCopy := *existing
			if rbErr := m.deployAndStartApp(context.Background(), &prevCopy); rbErr == nil {
				prevCopy.LastError = fmt.Sprintf("Update to v%s failed (%v); rolled back to v%s", mf.Version, err, existing.Version)
				m.updateStoredApp(&prevCopy)
			} else {
				updated.Status = "error"
				updated.LastError = err.Error()
				m.updateStoredApp(updated)
			}
			m.failOpProgress(appID, err)
			return m.toPublicView(ctx, updated), err
		}
	}

	m.updateOpProgress(appID, "healthcheck", "Finalizing updated application...", 6, 6, 95, "", 0, 0, true)
	m.updateStoredApp(updated)
	m.recordKnownAppImages(updated)
	m.ensureAppEndpointPermsSeeded(updated)
	m.InvalidateTrayCache(appID)
	m.appendAppLog(appID, "INFO", "Updated application %s from v%s to v%s", appID, existing.Version, mf.Version)
	m.appendAppLog("app-center", "INFO", "Updated application %s from v%s to v%s by %s", appID, existing.Version, mf.Version, actorUsername)
	m.completeOpProgress(appID, fmt.Sprintf("Updated to v%s.", mf.Version))
	m.PublishEvent("apps.changed", map[string]string{"app_id": appID, "action": "updated"})
	return m.toPublicView(ctx, updated), nil
}

// UpdateAllApps sequentially updates the requested (or all outdated) applications.
func (m *Manager) UpdateAllApps(ctx context.Context, appIDs []string, actorUsername, clientIP string, acceptEULA bool) ([]PublicAppView, error) {
	catalog := m.ListCatalogWithRefresh(ctx, true)
	byID := make(map[string]CatalogAppInfo, len(catalog))
	for _, c := range catalog {
		byID[c.ID] = c
	}

	var targets []string
	if len(appIDs) > 0 {
		for _, id := range appIDs {
			id = strings.TrimSpace(id)
			if c, ok := byID[id]; ok && c.Installed && c.UpdateAvailable {
				targets = append(targets, id)
			}
		}
	} else {
		for _, c := range catalog {
			if c.Installed && c.UpdateAvailable {
				targets = append(targets, c.ID)
			}
		}
	}
	if len(targets) == 0 {
		return []PublicAppView{}, nil
	}

	updated := make([]PublicAppView, 0, len(targets))
	var errs []string
	for _, id := range targets {
		if err := ctx.Err(); err != nil {
			break
		}
		view, err := m.UpdateApp(ctx, id, actorUsername, clientIP, acceptEULA, false)
		if err != nil {
			if errors.Is(err, ErrOperationCancelled) {
				errs = append(errs, fmt.Sprintf("%s: %v", id, err))
				break
			}
			errs = append(errs, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		updated = append(updated, view)
	}
	if len(errs) > 0 && len(updated) == 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	return updated, nil
}

// RunScheduledAutoUpdate checks remote catalogs and applies background Auto-update policy per App Center settings.
func (m *Manager) RunScheduledAutoUpdate(ctx context.Context) (string, error) {
	catalog := m.ListCatalogWithRefresh(ctx, true)
	settings := m.GetSettings()

	var outdated []CatalogAppInfo
	for _, c := range catalog {
		if c.Installed && c.UpdateAvailable {
			outdated = append(outdated, c)
		}
	}
	if len(outdated) == 0 {
		return "All installed PUQ Apps are up to date.", nil
	}

	if !settings.AutoUpdateEnabled {
		if settings.NotifyDesktop || settings.NotifyEmail {
			m.postSystemNotificationWithChannels(
				"App Center",
				"apps-updates-available",
				"info",
				fmt.Sprintf("%d app update(s) available", len(outdated)),
				fmt.Sprintf("%d installed PUQ App(s) have newer versions available in App Center.", len(outdated)),
				"app-center",
				settings.NotifyDesktop,
				settings.NotifyEmail,
			)
		}
		return fmt.Sprintf("Found %d app update(s) available (auto-update disabled).", len(outdated)), nil
	}

	var applied []string
	var failed []string
	for _, c := range outdated {
		inst, ok := m.GetInstalled(c.ID)
		if !ok {
			continue
		}
		if !shouldAutoUpdatePackage(settings, inst, c) {
			continue
		}
		if _, err := m.UpdateApp(ctx, c.ID, "system (auto-update)", "127.0.0.1", false, true); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", c.ID, err))
		} else {
			applied = append(applied, fmt.Sprintf("%s->%s", c.ID, c.Version))
		}
	}

	if len(applied) > 0 && (settings.NotifyDesktop || settings.NotifyEmail) {
		m.postSystemNotificationWithChannels(
			"App Center",
			"apps-auto-updated",
			"info",
			fmt.Sprintf("Auto-updated %d PUQ App(s)", len(applied)),
			strings.Join(applied, ", "),
			"app-center",
			settings.NotifyDesktop,
			settings.NotifyEmail,
		)
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Auto-updated %d app(s) (%s); failed %d (%s).", len(applied), strings.Join(applied, ", "), len(failed), strings.Join(failed, "; ")), errors.New(strings.Join(failed, "; "))
	}
	if len(applied) == 0 {
		return fmt.Sprintf("Checked %d outdated app(s); none matched auto-update policy %q.", len(outdated), settings.AutoUpdatePolicy), nil
	}
	return fmt.Sprintf("Auto-updated %d PUQ App(s): %s.", len(applied), strings.Join(applied, ", ")), nil
}

func shouldAutoUpdatePackage(cfg AppsConfig, inst *InstalledApp, cat CatalogAppInfo) bool {
	if !cfg.AutoUpdateEnabled {
		return false
	}
	if inst != nil {
		switch inst.AutoUpdateMode {
		case "none":
			return false
		case "all":
			return true
		case "important":
			return cat.ImportantUpdateAvailable
		}
	}
	switch cfg.AutoUpdatePolicy {
	case "all":
		return true
	case "selected":
		switch cfg.PackageAutoUpdate[cat.ID] {
		case "all":
			return true
		case "important":
			return cat.ImportantUpdateAvailable
		default:
			return false
		}
	default: // "important"
		return cat.ImportantUpdateAvailable
	}
}

func (m *Manager) postSystemNotificationWithChannels(category, event, severity, title, detail, appID string, notifyDesktop, notifyEmail bool) {
	if m.storageHTTP == nil || (!notifyDesktop && !notifyEmail) {
		return
	}
	raw, err := json.Marshal(map[string]any{
		"category":   category,
		"event":      event,
		"severity":   severity,
		"title":      title,
		"detail":     detail,
		"app_id":     appID,
		"target_tab": "",
		"meta": map[string]string{
			"notify_desktop": strconv.FormatBool(notifyDesktop),
			"notify_email":   strconv.FormatBool(notifyEmail),
		},
	})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/notifications", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if res, err := m.storageHTTP.Do(req); err == nil {
		_ = res.Body.Close()
	}
}
