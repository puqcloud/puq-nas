// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultOfficialCatalogURL is the canonical PUQ Software official application repository index.
	DefaultOfficialCatalogURL = "https://raw.githubusercontent.com/puqcloud/puq-nas-apps/main/index.json"
	// DefaultDevCatalogURL is the hidden PUQ Software development application repository index.
	DefaultDevCatalogURL = "https://raw.githubusercontent.com/puqcloud/puq-nas-apps/dev/index.json"
	catalogCacheTTL      = 15 * time.Minute
	maxCatalogIndexBytes = 5 << 20
	maxCatalogIconBytes  = 256 << 10
)

// RemoteCatalogRepository describes the metadata header of a remote index.json.
type RemoteCatalogRepository struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Maintainer  string `json:"maintainer,omitempty"`
	Channel     string `json:"channel,omitempty"`
}

// RemoteCatalogEntry represents a single app entry embedded inside a remote index.json.
type RemoteCatalogEntry struct {
	ID        string                       `json:"id"`
	UpdatedAt string                       `json:"updated_at,omitempty"`
	SourceURL string                       `json:"source_url,omitempty"`
	EULAText    string                       `json:"eula_text,omitempty"`
	Icons       map[string]string            `json:"icons,omitempty"`
	Screenshots []string                     `json:"screenshots,omitempty"`
	Manifest    AppManifest                  `json:"manifest"`
	Compose   ComposeDefinition            `json:"compose"`
	Locales   map[string]map[string]string `json:"locales,omitempty"`
}

// RemoteCatalogIndex is the canonical self-contained index.json schema.
type RemoteCatalogIndex struct {
	SchemaVersion string                  `json:"schema_version"`
	Repository    RemoteCatalogRepository `json:"repository"`
	UpdatedAt     string                  `json:"updated_at"`
	Apps          []RemoteCatalogEntry    `json:"apps"`
}

type cachedCatalogSource struct {
	SourceID   string             `json:"source_id"`
	SourceName string             `json:"source_name"`
	SourceType string             `json:"source_type"` // "official" | "community"
	IndexURL   string             `json:"index_url"`
	FetchedAt  time.Time          `json:"fetched_at"`
	Index      RemoteCatalogIndex `json:"index"`
}

type resolvedCatalogEntry struct {
	SourceName string
	SourceType string
	Channel    string
	IndexURL   string
	Entry      RemoteCatalogEntry
}

// SetOfficialCatalogURL overrides the official index.json URL (primarily for tests).
func (m *Manager) SetOfficialCatalogURL(rawURL string) {
	m.catalogMu.Lock()
	m.officialCatalogURL = strings.TrimSpace(rawURL)
	m.catalogCache = make(map[string]cachedCatalogSource)
	m.catalogIconCache = make(map[string]AppIconAsset)
	m.catalogMu.Unlock()
}

// SetDevCatalogURL overrides the built-in dev index.json URL (primarily for tests).
func (m *Manager) SetDevCatalogURL(rawURL string) {
	m.catalogMu.Lock()
	m.devCatalogURL = strings.TrimSpace(rawURL)
	m.catalogCache = make(map[string]cachedCatalogSource)
	m.catalogIconCache = make(map[string]AppIconAsset)
	m.catalogMu.Unlock()
}

// InvalidateCatalogCache clears in-memory remote catalog and icon caches.
func (m *Manager) InvalidateCatalogCache() {
	m.catalogMu.Lock()
	m.catalogCache = make(map[string]cachedCatalogSource)
	m.catalogIconCache = make(map[string]AppIconAsset)
	m.catalogMu.Unlock()
}

// ListCatalog returns applications from the official remote catalog and configured Package Sources.
func (m *Manager) ListCatalog(ctx context.Context) []CatalogAppInfo {
	return m.ListCatalogWithRefresh(ctx, false)
}

// ListCatalogWithRefresh fetches remote index.json catalogs (forcing refresh when force=true) and annotates installed status.
func (m *Manager) ListCatalogWithRefresh(ctx context.Context, force bool) []CatalogAppInfo {
	if force {
		m.InvalidateCatalogCache()
	}

	m.mu.RLock()
	showBeta := m.cfg.ShowBetaPackages
	installedSnapshot := make(map[string]*InstalledApp, len(m.installed))
	for id, app := range m.installed {
		if app != nil {
			cp := *app
			installedSnapshot[id] = &cp
		}
	}
	m.mu.RUnlock()

	acceptances, _ := m.ListAcceptedLicenses()

	resolved := m.resolveCatalogEntries(ctx, force)
	out := make([]CatalogAppInfo, 0, len(resolved))
	for _, item := range resolved {
		mf := item.Entry.Manifest
		NormalizeManifestWindows(&mf)

		isBeta := mf.Beta || strings.EqualFold(item.Channel, "dev") || strings.EqualFold(item.Channel, "beta")
		inst, isInst := installedSnapshot[mf.ID]
		if item.SourceType != "dev" && isBeta && !showBeta && !isInst {
			continue
		}

		instVer := ""
		updateAvail := false
		importantUpdateAvail := false
		if isInst && inst != nil {
			instVer = inst.Version
			updateAvail = isCatalogUpdateAvailable(mf.Version, inst.Version)
			if updateAvail {
				importantUpdateAvail = IsImportantAppUpdate(mf, inst.Version)
			}
		}

		eulaHash := ""
		licenseAccepted := true
		if mf.License != nil && mf.License.Proprietary {
			eulaText := strings.TrimSpace(item.Entry.EULAText)
			if eulaText == "" {
				eulaText = synthesizeProprietaryEULA(mf)
			}
			eulaHash = ComputeEULASHA256(eulaText)
			licenseAccepted = hasAcceptedLicenseRecord(acceptances, mf.ID, mf.Version, eulaHash)
		}

		hasIcon := strings.TrimSpace(item.Entry.Icons["package"]) != "" || strings.TrimSpace(mf.Icon) != ""
		iconURL := ""
		if hasIcon {
			iconURL = "/api/v1/apps/catalog/" + mf.ID + "/icon"
		}
		scList := item.Entry.Screenshots
		if len(scList) == 0 {
			scList = mf.Screenshots
		}
		var screenshotURLs []string
		for idx := range scList {
			screenshotURLs = append(screenshotURLs, fmt.Sprintf("/api/v1/apps/catalog/%s/screenshot?idx=%d", mf.ID, idx))
		}

		out = append(out, CatalogAppInfo{
			ID:                       mf.ID,
			Name:                     mf.Name,
			Version:                  mf.Version,
			Category:                 mf.Category,
			Developer:                mf.Developer,
			Description:              mf.Description,
			Source:                   item.SourceName,
			SourceType:               item.SourceType,
			RepositoryChannel:        item.Channel,
			Beta:                     isBeta,
			ImportantUpdate:          mf.ImportantUpdate,
			ReleaseNotes:             mf.ReleaseNotes,
			HasIcon:                  hasIcon,
			IconURL:                  iconURL,
			Installed:                isInst,
			InstalledVersion:         instVer,
			UpdateAvailable:          updateAvail,
			ImportantUpdateAvailable: importantUpdateAvail,
			DockerAccess:             mf.DockerAccess,
			Windows:                  mf.Windows,
			StorageSlots:             mf.StorageSlots,
			Ports:                    mf.Ports,
			ConfigSchema:             mf.ConfigSchema,
			ScreenshotURLs:           screenshotURLs,
			License:                  mf.License,
			EULASHA256:               eulaHash,
			LicenseAccepted:          licenseAccepted,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *Manager) catalogSourcesList() []struct {
	ID         string
	Name       string
	SourceType string
	URL        string
} {
	m.catalogMu.RLock()
	officialURL := m.officialCatalogURL
	devURL := m.devCatalogURL
	m.catalogMu.RUnlock()
	if officialURL == "" {
		officialURL = DefaultOfficialCatalogURL
	}
	if devURL == "" {
		devURL = DefaultDevCatalogURL
	}

	m.mu.RLock()
	devMode := m.cfg.DeveloperMode
	pkgSources := append([]PackageSource(nil), m.cfg.PackageSources...)
	m.mu.RUnlock()

	sources := []struct {
		ID         string
		Name       string
		SourceType string
		URL        string
	}{
		{
			ID:         "puq-official",
			Name:       "PUQ Software Official",
			SourceType: "official",
			URL:        officialURL,
		},
	}
	if devMode {
		sources = append(sources, struct {
			ID         string
			Name       string
			SourceType string
			URL        string
		}{
			ID:         "puq-dev",
			Name:       "PUQ Software Dev",
			SourceType: "dev",
			URL:        devURL,
		})
	}
	for _, src := range pkgSources {
		if strings.TrimSpace(src.URL) == "" || !isPackageSourceEnabled(src) {
			continue
		}
		sources = append(sources, struct {
			ID         string
			Name       string
			SourceType string
			URL        string
		}{
			ID:         src.ID,
			Name:       src.Name,
			SourceType: "custom",
			URL:        src.URL,
		})
	}
	return sources
}

func (m *Manager) resolveCatalogEntries(ctx context.Context, force bool) []resolvedCatalogEntry {
	sources := m.catalogSourcesList()
	m.ensureDiskCatalogLoaded()

	byAppID := make(map[string]resolvedCatalogEntry)
	for _, src := range sources {
		cached, ok := m.fetchOrCachedSource(ctx, src.ID, src.Name, src.SourceType, src.URL, force)
		if !ok {
			continue
		}
		for _, entry := range cached.Index.Apps {
			id := strings.TrimSpace(entry.Manifest.ID)
			if id == "" {
				id = strings.TrimSpace(entry.ID)
			}
			if !validAppIDRe.MatchString(id) {
				continue
			}
			entry.Manifest.ID = id
			if _, exists := byAppID[id]; !exists {
				byAppID[id] = resolvedCatalogEntry{
					SourceName: src.Name,
					SourceType: src.SourceType,
					Channel:    cached.Index.Repository.Channel,
					IndexURL:   src.URL,
					Entry:      entry,
				}
			}
		}
	}

	out := make([]resolvedCatalogEntry, 0, len(byAppID))
	for _, item := range byAppID {
		out = append(out, item)
	}
	return out
}

func (m *Manager) fetchOrCachedSource(ctx context.Context, srcID, srcName, srcType, indexURL string, force bool) (cachedCatalogSource, bool) {
	now := time.Now().UTC()
	m.catalogMu.RLock()
	cached, hasCached := m.catalogCache[indexURL]
	m.catalogMu.RUnlock()

	if !force && hasCached && now.Sub(cached.FetchedAt) < catalogCacheTTL {
		return cached, true
	}

	idx, err := m.fetchRemoteIndex(ctx, indexURL)
	if err == nil {
		entry := cachedCatalogSource{
			SourceID:   srcID,
			SourceName: srcName,
			SourceType: srcType,
			IndexURL:   indexURL,
			FetchedAt:  now,
			Index:      idx,
		}
		m.catalogMu.Lock()
		m.catalogCache[indexURL] = entry
		m.catalogMu.Unlock()
		m.persistDiskCatalogCache()
		return entry, true
	}

	m.appendAppLog("app-center", "WARN", "Failed to fetch catalog index %s: %v", indexURL, err)
	if hasCached {
		return cached, true
	}
	return cachedCatalogSource{}, false
}

func (m *Manager) fetchRemoteIndex(ctx context.Context, indexURL string) (RemoteCatalogIndex, error) {
	u, err := url.Parse(strings.TrimSpace(indexURL))
	if err != nil || !u.IsAbs() {
		return RemoteCatalogIndex{}, fmt.Errorf("invalid catalog URL %q", indexURL)
	}
	if strings.ToLower(u.Scheme) != "https" && !m.allowInsecureCatalogURL(u) {
		return RemoteCatalogIndex{}, fmt.Errorf("catalog URL %q must use https://", indexURL)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return RemoteCatalogIndex{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "PUQ-NAS-AppCenter/1.0")

	resp, err := m.catalogHTTPClient().Do(req)
	if err != nil {
		return RemoteCatalogIndex{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return RemoteCatalogIndex{}, fmt.Errorf("HTTP %d from %s", resp.StatusCode, indexURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogIndexBytes+1))
	if err != nil {
		return RemoteCatalogIndex{}, err
	}
	if len(body) > maxCatalogIndexBytes {
		return RemoteCatalogIndex{}, fmt.Errorf("catalog index %s exceeds 5 MiB limit", indexURL)
	}
	var idx RemoteCatalogIndex
	if err := json.Unmarshal(body, &idx); err != nil {
		return RemoteCatalogIndex{}, fmt.Errorf("parse catalog index %s: %w", indexURL, err)
	}
	if idx.SchemaVersion != "" && idx.SchemaVersion != "1.0" {
		return RemoteCatalogIndex{}, fmt.Errorf("unsupported catalog schema_version %q", idx.SchemaVersion)
	}
	return idx, nil
}

func (m *Manager) allowInsecureCatalogURL(u *url.URL) bool {
	m.catalogMu.RLock()
	testOverride := m.officialCatalogURL != ""
	m.catalogMu.RUnlock()
	if !testOverride {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func (m *Manager) catalogHTTPClient() *http.Client {
	if m.catalogHTTP != nil {
		return m.catalogHTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (m *Manager) catalogDiskCachePath() string {
	if strings.TrimSpace(m.runBaseDir) == "" {
		return ""
	}
	return filepath.Join(m.runBaseDir, "catalog-cache.json")
}

func (m *Manager) ensureDiskCatalogLoaded() {
	m.catalogMu.RLock()
	alreadyLoaded := len(m.catalogCache) > 0
	m.catalogMu.RUnlock()
	if alreadyLoaded {
		return
	}
	cachePath := m.catalogDiskCachePath()
	if cachePath == "" {
		return
	}
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return
	}
	var disk map[string]cachedCatalogSource
	if json.Unmarshal(raw, &disk) != nil || len(disk) == 0 {
		return
	}
	m.catalogMu.Lock()
	if len(m.catalogCache) == 0 {
		for k, v := range disk {
			m.catalogCache[k] = v
		}
	}
	m.catalogMu.Unlock()
}

func (m *Manager) persistDiskCatalogCache() {
	cachePath := m.catalogDiskCachePath()
	if cachePath == "" {
		return
	}
	m.catalogMu.RLock()
	cp := make(map[string]cachedCatalogSource, len(m.catalogCache))
	for k, v := range m.catalogCache {
		cp[k] = v
	}
	m.catalogMu.RUnlock()

	raw, err := json.Marshal(cp)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
	_ = os.WriteFile(cachePath, raw, 0o600)
}

// GetCatalogIcon resolves, downloads, validates, and caches an icon from the remote catalog entry.
func (m *Manager) GetCatalogIcon(ctx context.Context, appID, windowID string) ([]byte, string, error) {
	if !validAppIDRe.MatchString(appID) {
		return nil, "", fmt.Errorf("invalid app id %q", appID)
	}
	iconKey := "package"
	if strings.TrimSpace(windowID) != "" {
		iconKey = windowID
	}
	cacheKey := appID + ":" + iconKey

	m.catalogMu.RLock()
	if cached, ok := m.catalogIconCache[cacheKey]; ok && len(cached.Data) > 0 {
		m.catalogMu.RUnlock()
		return append([]byte(nil), cached.Data...), cached.MediaType, nil
	}
	m.catalogMu.RUnlock()

	entry, ok := m.findCatalogEntry(ctx, appID)
	if !ok {
		return nil, "", os.ErrNotExist
	}

	relPath := ""
	if iconKey != "package" {
		relPath = strings.TrimSpace(entry.Entry.Icons[iconKey])
		if relPath == "" {
			for _, w := range entry.Entry.Manifest.Windows {
				if w.ID == iconKey && w.Icon != "" {
					relPath = w.Icon
					break
				}
			}
		}
	}
	if relPath == "" {
		relPath = strings.TrimSpace(entry.Entry.Icons["package"])
		if relPath == "" {
			relPath = strings.TrimSpace(entry.Entry.Manifest.Icon)
		}
	}
	if relPath == "" {
		return nil, "", os.ErrNotExist
	}

	data, mediaType, err := m.fetchAndValidateCatalogIcon(ctx, entry.IndexURL, relPath)
	if err != nil {
		return nil, "", err
	}

	m.catalogMu.Lock()
	m.catalogIconCache[cacheKey] = AppIconAsset{Data: append([]byte(nil), data...), MediaType: mediaType}
	m.catalogMu.Unlock()
	return data, mediaType, nil
}

func (m *Manager) findCatalogEntry(ctx context.Context, appID string) (resolvedCatalogEntry, bool) {
	entries := m.resolveCatalogEntries(ctx, false)
	for _, item := range entries {
		if item.Entry.Manifest.ID == appID {
			return item, true
		}
	}
	// Retry once with force refresh in case a newly added source was not yet cached.
	entries = m.resolveCatalogEntries(ctx, true)
	for _, item := range entries {
		if item.Entry.Manifest.ID == appID {
			return item, true
		}
	}
	return resolvedCatalogEntry{}, false
}

func (m *Manager) fetchAndValidateCatalogIcon(ctx context.Context, indexURL, relPath string) ([]byte, string, error) {
	base, err := url.Parse(indexURL)
	if err != nil {
		return nil, "", err
	}
	rel, err := url.Parse(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	if err != nil || rel.IsAbs() {
		return nil, "", fmt.Errorf("invalid relative icon path %q", relPath)
	}
	resolvedURL := base.ResolveReference(rel)
	if strings.ToLower(resolvedURL.Scheme) != "https" && !m.allowInsecureCatalogURL(resolvedURL) {
		return nil, "", fmt.Errorf("icon URL %q must use https://", resolvedURL.String())
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, resolvedURL.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := m.catalogHTTPClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("icon HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogIconBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxCatalogIconBytes {
		return nil, "", fmt.Errorf("icon %s exceeds 256 KiB limit", relPath)
	}

	lower := strings.ToLower(relPath)
	switch {
	case strings.HasSuffix(lower, ".svg"):
		if err := ValidateSafeSVG(data); err != nil {
			return nil, "", fmt.Errorf("unsafe SVG icon %s: %w", relPath, err)
		}
		return data, "image/svg+xml", nil
	case strings.HasSuffix(lower, ".png"):
		return data, "image/png", nil
	default:
		return nil, "", fmt.Errorf("unsupported icon format %s", relPath)
	}
}

// GetCatalogScreenshot returns validated screenshot bytes and media type for a catalog app.
func (m *Manager) GetCatalogScreenshot(ctx context.Context, appID string, idx int) ([]byte, string, error) {
	if idx < 0 {
		return nil, "", os.ErrNotExist
	}
	cacheKey := fmt.Sprintf("%s#screenshot#%d", appID, idx)
	m.catalogMu.RLock()
	if cached, ok := m.catalogScreenshotCache[cacheKey]; ok && len(cached.Data) > 0 {
		m.catalogMu.RUnlock()
		return cached.Data, cached.MediaType, nil
	}
	m.catalogMu.RUnlock()

	entry, ok := m.findCatalogEntry(ctx, appID)
	if !ok {
		return nil, "", os.ErrNotExist
	}
	scList := entry.Entry.Screenshots
	if len(scList) == 0 {
		scList = entry.Entry.Manifest.Screenshots
	}
	if idx >= len(scList) {
		return nil, "", os.ErrNotExist
	}
	data, mediaType, err := m.fetchAndValidateCatalogScreenshot(ctx, entry.IndexURL, scList[idx])
	if err != nil {
		return nil, "", err
	}
	m.catalogMu.Lock()
	if m.catalogScreenshotCache == nil {
		m.catalogScreenshotCache = make(map[string]AppIconAsset)
	}
	m.catalogScreenshotCache[cacheKey] = AppIconAsset{Data: append([]byte(nil), data...), MediaType: mediaType}
	m.catalogMu.Unlock()
	return data, mediaType, nil
}

func (m *Manager) fetchAndValidateCatalogScreenshot(ctx context.Context, indexURL, relPath string) ([]byte, string, error) {
	const maxCatalogScreenshotBytes = 4 << 20
	trimmed := strings.TrimSpace(relPath)
	var resolvedURL *url.URL
	if strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return nil, "", err
		}
		resolvedURL = u
	} else {
		base, err := url.Parse(indexURL)
		if err != nil {
			return nil, "", err
		}
		rel, err := url.Parse(strings.TrimPrefix(trimmed, "./"))
		if err != nil || rel.IsAbs() {
			return nil, "", fmt.Errorf("invalid relative screenshot path %q", relPath)
		}
		resolvedURL = base.ResolveReference(rel)
	}
	if strings.ToLower(resolvedURL.Scheme) != "https" && !m.allowInsecureCatalogURL(resolvedURL) {
		return nil, "", fmt.Errorf("screenshot URL %q must use https://", resolvedURL.String())
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, resolvedURL.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := m.catalogHTTPClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("screenshot HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogScreenshotBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxCatalogScreenshotBytes {
		return nil, "", fmt.Errorf("screenshot %s exceeds 4 MiB limit", relPath)
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasSuffix(lower, ".svg"):
		if err := ValidateSafeSVG(data); err != nil {
			return nil, "", fmt.Errorf("unsafe SVG screenshot %s: %w", relPath, err)
		}
		return data, "image/svg+xml", nil
	case strings.HasSuffix(lower, ".png"):
		return data, "image/png", nil
	case strings.HasSuffix(lower, ".webp"):
		return data, "image/webp", nil
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return data, "image/jpeg", nil
	default:
		return nil, "", fmt.Errorf("unsupported screenshot format %s", relPath)
	}
}

// InstallCatalogApp installs an application directly from a configured remote index.json repository.
func (m *Manager) InstallCatalogApp(ctx context.Context, catalogID, actorUsername string, req InstallRequest) (PublicAppView, error) {
	catalogID = strings.TrimSpace(catalogID)
	if !validAppIDRe.MatchString(catalogID) {
		return PublicAppView{}, fmt.Errorf("invalid catalog application %q", catalogID)
	}

	unlock := m.lifecycleLock(catalogID)
	defer unlock()

	m.startOpProgress(catalogID, catalogID, "install", 6, "validating", "Fetching and validating catalog manifest...")
	opCtx, cancelOp := m.beginCancellableOp(ctx, catalogID)
	defer cancelOp()
	ctx = opCtx

	resolved, ok := m.findCatalogEntry(ctx, catalogID)
	if !ok {
		err := fmt.Errorf("application %q was not found in any configured catalog repository", catalogID)
		m.failOpProgress(catalogID, err)
		return PublicAppView{}, err
	}

	mf := resolved.Entry.Manifest
	comp := resolved.Entry.Compose
	if err := ValidateManifestAndCompose(&mf, &comp); err != nil {
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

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

	for _, w := range mf.Windows {
		rel := strings.TrimSpace(resolved.Entry.Icons[w.ID])
		if rel == "" {
			rel = strings.TrimSpace(w.Icon)
		}
		if rel == "" {
			continue
		}
		if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, rel); err == nil && len(d) > 0 {
			icons["window:"+w.ID] = AppIconAsset{Data: d, MediaType: mt}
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
			if rel == "" {
				continue
			}
			if d, mt, err := m.fetchAndValidateCatalogIcon(ctx, resolved.IndexURL, rel); err == nil && len(d) > 0 {
				icons["tray:"+k] = AppIconAsset{Data: d, MediaType: mt}
			}
		}
	}

	eulaText, _ := m.resolveCatalogEntryEULA(ctx, resolved)

	pkg := &ParsedPackage{
		Manifest:      mf,
		Compose:       comp,
		Locales:       resolved.Entry.Locales,
		IconData:      iconData,
		IconMediaType: iconType,
		Icons:         icons,
		EULAText:      eulaText,
	}

	m.updateOpProgress(mf.ID, "engine", "Preparing Docker Engine runtime (@puq-docker)...", 2, 6, 15, "", 0, 0, true)
	if err := m.ensureDockerReady(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			m.cancelOpProgress(mf.ID, "Installation cancelled by administrator.")
			return PublicAppView{}, ErrOperationCancelled
		}
		m.failOpProgress(mf.ID, err)
		return PublicAppView{}, err
	}

	view, err := m.installParsedPackage(ctx, pkg, actorUsername, req, false)
	if err != nil {
		return view, err
	}

	m.mu.Lock()
	if app, exists := m.installed[mf.ID]; exists && app != nil {
		app.Source = resolved.SourceName
		app.SourceType = resolved.SourceType
	}
	m.mu.Unlock()
	m.saveInstalledToVault()
	view.Source = resolved.SourceName
	view.SourceType = resolved.SourceType
	return view, nil
}

var errCatalogNotImplemented = errors.New("catalog operation unavailable")

type parsedSemver struct {
	major int
	minor int
	patch int
	pre   string
	valid bool
}

func parseAppSemver(raw string) parsedSemver {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemver{}
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || maj < 0 || min < 0 {
		return parsedSemver{}
	}
	pat := 0
	if len(parts) == 3 {
		p, err3 := strconv.Atoi(parts[2])
		if err3 != nil || p < 0 {
			return parsedSemver{}
		}
		pat = p
	}
	return parsedSemver{major: maj, minor: min, patch: pat, pre: pre, valid: true}
}

// CompareAppVersions compares two version strings (-1 if a < b, 0 if equal, +1 if a > b).
func CompareAppVersions(a, b string) int {
	sa := parseAppSemver(a)
	sb := parseAppSemver(b)
	if !sa.valid || !sb.valid {
		ta := strings.TrimSpace(a)
		tb := strings.TrimSpace(b)
		if ta == tb {
			return 0
		}
		if ta < tb {
			return -1
		}
		return 1
	}
	if sa.major != sb.major {
		if sa.major < sb.major {
			return -1
		}
		return 1
	}
	if sa.minor != sb.minor {
		if sa.minor < sb.minor {
			return -1
		}
		return 1
	}
	if sa.patch != sb.patch {
		if sa.patch < sb.patch {
			return -1
		}
		return 1
	}
	if sa.pre == sb.pre {
		return 0
	}
	if sa.pre == "" {
		return 1
	}
	if sb.pre == "" {
		return -1
	}
	if sa.pre < sb.pre {
		return -1
	}
	return 1
}

func isCatalogUpdateAvailable(onlineVer, installedVer string) bool {
	onlineVer = strings.TrimSpace(onlineVer)
	installedVer = strings.TrimSpace(installedVer)
	if onlineVer == "" || onlineVer == installedVer {
		return false
	}
	sa := parseAppSemver(onlineVer)
	sb := parseAppSemver(installedVer)
	if sa.valid && sb.valid {
		return CompareAppVersions(onlineVer, installedVer) > 0
	}
	return onlineVer != installedVer
}

// IsImportantAppUpdate reports whether an available update is marked important or is a same-minor patch bump.
func IsImportantAppUpdate(mf AppManifest, installedVer string) bool {
	if mf.ImportantUpdate {
		return true
	}
	sa := parseAppSemver(mf.Version)
	sb := parseAppSemver(installedVer)
	if sa.valid && sb.valid {
		return sa.major == sb.major && sa.minor == sb.minor && sa.patch > sb.patch
	}
	return false
}

// CatalogEULAResponse describes the license terms and acceptance status of a catalog application.
type CatalogEULAResponse struct {
	AppID       string `json:"app_id"`
	AppName     string `json:"app_name"`
	Version     string `json:"version"`
	SPDX        string `json:"spdx"`
	Proprietary bool   `json:"proprietary"`
	EULAURL     string `json:"eula_url,omitempty"`
	EULAText    string `json:"eula_text"`
	EULASHA256  string `json:"eula_sha256"`
	Accepted    bool   `json:"accepted"`
}

func (m *Manager) resolveCatalogEntryEULA(ctx context.Context, resolved resolvedCatalogEntry) (string, error) {
	mf := resolved.Entry.Manifest
	if txt := strings.TrimSpace(resolved.Entry.EULAText); txt != "" {
		return txt, nil
	}
	if mf.License != nil && strings.TrimSpace(mf.License.EULAFile) != "" {
		if data, err := m.fetchCatalogTextAsset(ctx, resolved.IndexURL, mf.License.EULAFile); err == nil && len(data) > 0 {
			return string(data), nil
		}
	}
	if mf.License != nil && mf.License.Proprietary {
		return synthesizeProprietaryEULA(mf), nil
	}
	return "", nil
}

func (m *Manager) fetchCatalogTextAsset(ctx context.Context, indexURL, relPath string) ([]byte, error) {
	base, err := url.Parse(indexURL)
	if err != nil {
		return nil, err
	}
	rel, err := url.Parse(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	if err != nil || rel.IsAbs() {
		return nil, fmt.Errorf("invalid relative path %q", relPath)
	}
	resolvedURL := base.ResolveReference(rel)
	if strings.ToLower(resolvedURL.Scheme) != "https" && !m.allowInsecureCatalogURL(resolvedURL) {
		return nil, fmt.Errorf("asset URL %q must use https://", resolvedURL.String())
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, resolvedURL.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.catalogHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asset HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogIconBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCatalogIconBytes {
		return nil, fmt.Errorf("EULA file %s exceeds 256 KiB limit", relPath)
	}
	return data, nil
}

// GetCatalogEULA resolves the license text, SHA-256, and acceptance status for a catalog app.
func (m *Manager) GetCatalogEULA(ctx context.Context, appID string) (CatalogEULAResponse, error) {
	appID = strings.TrimSpace(appID)
	if !validAppIDRe.MatchString(appID) {
		return CatalogEULAResponse{}, fmt.Errorf("invalid app id %q", appID)
	}
	resolved, ok := m.findCatalogEntry(ctx, appID)
	if !ok {
		return CatalogEULAResponse{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	mf := resolved.Entry.Manifest
	eulaText, _ := m.resolveCatalogEntryEULA(ctx, resolved)
	spdx := ""
	proprietary := false
	eulaURL := ""
	if mf.License != nil {
		spdx = mf.License.SPDX
		proprietary = mf.License.Proprietary
		eulaURL = mf.License.EULAURL
	}
	if strings.TrimSpace(eulaText) == "" && proprietary {
		eulaText = synthesizeProprietaryEULA(mf)
	}
	hash := ComputeEULASHA256(eulaText)
	accepted := !proprietary || m.HasAcceptedAppLicense(mf.ID, mf.Version, hash)
	return CatalogEULAResponse{
		AppID:       mf.ID,
		AppName:     mf.Name,
		Version:     mf.Version,
		SPDX:        spdx,
		Proprietary: proprietary,
		EULAURL:     eulaURL,
		EULAText:    eulaText,
		EULASHA256:  hash,
		Accepted:    accepted,
	}, nil
}
