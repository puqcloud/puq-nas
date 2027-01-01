// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
)

// ErrImageInUse indicates an image cannot be deleted because it is used by an installed app, container, or user Docker stack.
var ErrImageInUse = errors.New("image is in use or protected")

// AppImageView describes a Docker image and its PUQ Apps / User Docker usage classification.
type AppImageView struct {
	ID               string   `json:"id"`
	ShortID          string   `json:"short_id"`
	RepoTags         []string `json:"repo_tags"`
	SizeBytes        int64    `json:"size_bytes"`
	CreatedAt        string   `json:"created_at"`
	Scope            string   `json:"scope"` // "app" | "user" | "unscoped"
	AppID            string   `json:"app_id,omitempty"`
	AppName          string   `json:"app_name,omitempty"`
	UsedByApps       []string `json:"used_by_apps,omitempty"`
	ActiveContainers int      `json:"active_containers"`
	Dangling         bool     `json:"dangling"`
	InUse            bool     `json:"in_use"`
	ProtectedUser    bool     `json:"protected_user"`
	Deletable        bool     `json:"deletable"`
	StatusReason     string   `json:"status_reason"`
}

// AppImagesOverview summarizes all Docker images visible to App Center Image Manager.
type AppImagesOverview struct {
	Images           []AppImageView `json:"images"`
	TotalCount       int            `json:"total_count"`
	TotalBytes       int64          `json:"total_bytes"`
	ReclaimableCount int            `json:"reclaimable_count"`
	ReclaimableBytes int64          `json:"reclaimable_bytes"`
}

// AppImagePruneResult reports deleted unused PUQ App images and reclaimed bytes.
type AppImagePruneResult struct {
	RemovedCount   int      `json:"removed_count"`
	RemovedImages  []string `json:"removed_images"`
	ReclaimedBytes int64    `json:"reclaimed_bytes"`
}

// ListAppImages inspects Docker images and classifies each against installed PUQ Apps and containers.
func (m *Manager) ListAppImages(ctx context.Context) (AppImagesOverview, error) {
	if m.daemon != nil {
		if st := m.daemon.Status(ctx); st.State != "running" {
			return AppImagesOverview{Images: []AppImageView{}}, nil
		}
	}
	if m.engine == nil {
		return AppImagesOverview{Images: []AppImageView{}}, nil
	}
	imgs, err := m.engine.ListImages(ctx)
	if err != nil {
		return AppImagesOverview{}, err
	}
	ctrs, err := m.engine.ListContainers(ctx, true, "")
	if err != nil {
		return AppImagesOverview{}, err
	}

	m.mu.RLock()
	installedCopy := make([]*InstalledApp, 0, len(m.installed))
	installedSet := make(map[string]bool, len(m.installed))
	for _, app := range m.installed {
		cp := *app
		installedCopy = append(installedCopy, &cp)
		installedSet[app.ID] = true
	}
	knownSet := make(map[string]bool, len(m.cfg.KnownAppImages))
	for _, k := range m.cfg.KnownAppImages {
		if k != "" {
			knownSet[k] = true
		}
	}
	m.mu.RUnlock()

	cmProjectImages := m.collectCMProjectImages()
	activeCtrs := make([]docker.ContainerSummary, 0, len(ctrs))
	for _, c := range ctrs {
		if !isOrphanedAppOrBuildContainer(c, installedSet) {
			activeCtrs = append(activeCtrs, c)
		}
	}

	allViews := classifyAppImages(imgs, activeCtrs, installedCopy, knownSet)
	views := make([]AppImageView, 0, len(allViews))
	var totalBytes, reclaimBytes int64
	reclaimCount := 0
	for _, v := range allViews {
		isUserProtected := v.Scope == "user" || v.ProtectedUser
		if !isUserProtected && len(cmProjectImages) > 0 {
			for _, tag := range v.RepoTags {
				if cmProjectImages[tag] {
					isUserProtected = true
					break
				}
			}
		}
		if isUserProtected {
			continue
		}
		views = append(views, v)
		totalBytes += v.SizeBytes
		if v.Deletable {
			reclaimCount++
			reclaimBytes += v.SizeBytes
		}
	}
	return AppImagesOverview{
		Images:           views,
		TotalCount:       len(views),
		TotalBytes:       totalBytes,
		ReclaimableCount: reclaimCount,
		ReclaimableBytes: reclaimBytes,
	}, nil
}

func (m *Manager) collectCMProjectImages() map[string]bool {
	out := make(map[string]bool)
	m.cmMu.RLock()
	composeFiles := make([]string, 0, len(m.cmProjects))
	for _, proj := range m.cmProjects {
		if proj != nil && strings.TrimSpace(proj.ComposeFile) != "" {
			composeFiles = append(composeFiles, proj.ComposeFile)
		}
	}
	m.cmMu.RUnlock()
	for _, cf := range composeFiles {
		raw, err := os.ReadFile(cf)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			trim := strings.TrimSpace(line)
			if strings.HasPrefix(trim, "image:") {
				ref := strings.TrimSpace(strings.TrimPrefix(trim, "image:"))
				ref = strings.Trim(ref, `"'`)
				if idx := strings.Index(ref, " #"); idx > 0 {
					ref = strings.TrimSpace(ref[:idx])
				}
				if ref != "" {
					out[ref] = true
				}
			}
		}
	}
	return out
}

func isUserProtectedContainer(c docker.ContainerSummary) bool {
	if c.Labels["puqnas.scope"] == "user" || c.Labels["puqnas.project"] != "" {
		return true
	}
	if proj := c.Labels["com.docker.compose.project"]; proj != "" && !strings.HasPrefix(proj, "puqapp-") {
		return true
	}
	return false
}

func isOrphanedAppOrBuildContainer(c docker.ContainerSummary, installedSet map[string]bool) bool {
	st := strings.ToLower(strings.TrimSpace(c.State))
	if st != "exited" && st != "dead" && st != "created" {
		return false
	}
	if isUserProtectedContainer(c) {
		return false
	}
	if aid := c.Labels["puqnas.app_id"]; aid != "" {
		return !installedSet[aid]
	}
	if proj := c.Labels["com.docker.compose.project"]; strings.HasPrefix(proj, "puqapp-") {
		aid := strings.TrimPrefix(proj, "puqapp-")
		return !installedSet[aid]
	}
	if c.Labels["com.docker.compose.project"] == "" && c.Labels["puqnas.scope"] == "" {
		img := strings.TrimSpace(c.Image)
		if img == "" || img == "<none>" || img == "<none>:<none>" ||
			strings.HasPrefix(strings.ToLower(img), "sha256:") ||
			(!strings.Contains(img, "/") && !strings.Contains(img, ":")) {
			return true
		}
	}
	return false
}

func (m *Manager) findOrphanedAppAndBuildContainers(ctx context.Context) []docker.ContainerSummary {
	if m.engine == nil {
		return nil
	}
	ctrs, err := m.engine.ListContainers(ctx, true, "")
	if err != nil {
		return nil
	}
	m.mu.RLock()
	installedSet := make(map[string]bool, len(m.installed))
	for id := range m.installed {
		installedSet[id] = true
	}
	m.mu.RUnlock()
	var orphans []docker.ContainerSummary
	for _, c := range ctrs {
		if isOrphanedAppOrBuildContainer(c, installedSet) {
			orphans = append(orphans, c)
		}
	}
	return orphans
}

func classifyAppImages(imgs []docker.ImageSummary, ctrs []docker.ContainerSummary, installed []*InstalledApp, knownAppImages map[string]bool) []AppImageView {
	appNameByID := make(map[string]string, len(installed))
	appsByImageRef := make(map[string][]string)
	for _, app := range installed {
		appNameByID[app.ID] = app.Name
		for _, svc := range app.Compose.Services {
			ref := strings.TrimSpace(svc.Image)
			if ref != "" {
				appsByImageRef[ref] = append(appsByImageRef[ref], app.ID)
			}
		}
	}

	ctrsByImageID := make(map[string][]docker.ContainerSummary)
	ctrsByImageRef := make(map[string][]docker.ContainerSummary)
	for _, c := range ctrs {
		if c.ImageID != "" {
			ctrsByImageID[c.ImageID] = append(ctrsByImageID[c.ImageID], c)
		}
		if c.Image != "" {
			ctrsByImageRef[c.Image] = append(ctrsByImageRef[c.Image], c)
		}
	}

	views := make([]AppImageView, 0, len(imgs))
	for _, img := range imgs {
		shortID := strings.TrimPrefix(img.ID, "sha256:")
		if len(shortID) > 12 {
			shortID = shortID[:12]
		}
		tags := make([]string, 0, len(img.RepoTags))
		for _, t := range img.RepoTags {
			if t != "" && t != "<none>:<none>" {
				tags = append(tags, t)
			}
		}
		dangling := len(tags) == 0

		// Collect matching containers and installed apps.
		ctrSeen := make(map[string]bool)
		var matchedCtrs []docker.ContainerSummary
		for _, c := range ctrsByImageID[img.ID] {
			if !ctrSeen[c.ID] {
				ctrSeen[c.ID] = true
				matchedCtrs = append(matchedCtrs, c)
			}
		}
		for _, tag := range tags {
			for _, c := range ctrsByImageRef[tag] {
				if !ctrSeen[c.ID] {
					ctrSeen[c.ID] = true
					matchedCtrs = append(matchedCtrs, c)
				}
			}
		}

		usedAppsSet := make(map[string]bool)
		var usedApps []string
		for _, tag := range tags {
			for _, aid := range appsByImageRef[tag] {
				if !usedAppsSet[aid] {
					usedAppsSet[aid] = true
					usedApps = append(usedApps, aid)
				}
			}
		}
		for _, c := range matchedCtrs {
			if aid := c.Labels["puqnas.app_id"]; aid != "" && !usedAppsSet[aid] {
				usedAppsSet[aid] = true
				usedApps = append(usedApps, aid)
			}
		}
		sort.Strings(usedApps)

		protectedUser := img.Labels["puqnas.scope"] == "user"
		for _, c := range matchedCtrs {
			if c.Labels["puqnas.scope"] == "user" {
				protectedUser = true
				break
			}
		}

		isAppScoped := img.Labels["puqnas.scope"] == "app" || img.Labels["io.puqnas.app.id"] != "" || len(usedApps) > 0
		if !isAppScoped {
			for _, tag := range tags {
				if knownAppImages[tag] || strings.HasPrefix(tag, "puqcloud/puq-nas-app-") {
					isAppScoped = true
					break
				}
			}
		}

		scope := "unscoped"
		if protectedUser {
			scope = "user"
		} else if isAppScoped {
			scope = "app"
		}

		inUse := len(matchedCtrs) > 0 || len(usedApps) > 0
		deletable := !inUse && !protectedUser

		appID := img.Labels["io.puqnas.app.id"]
		if appID == "" && len(usedApps) > 0 {
			appID = usedApps[0]
		}
		appName := appNameByID[appID]

		reason := "Unused image (safe to delete)"
		switch {
		case protectedUser:
			reason = "Protected by Container Manager (puqnas.scope=user)"
		case len(usedApps) > 0 && len(matchedCtrs) > 0:
			reason = fmt.Sprintf("Active container for %s", strings.Join(usedApps, ", "))
		case len(usedApps) > 0:
			reason = fmt.Sprintf("Referenced by installed app %s", strings.Join(usedApps, ", "))
		case len(matchedCtrs) > 0:
			reason = fmt.Sprintf("Referenced by %d container(s)", len(matchedCtrs))
		case dangling && scope == "app":
			reason = "Dangling build/update layer (safe to prune)"
		case scope == "app":
			reason = "Unused PUQ App image (safe to delete)"
		}

		createdAt := ""
		if img.Created > 0 {
			createdAt = time.Unix(img.Created, 0).UTC().Format(time.RFC3339)
		}

		views = append(views, AppImageView{
			ID:               img.ID,
			ShortID:          shortID,
			RepoTags:         tags,
			SizeBytes:        img.Size,
			CreatedAt:        createdAt,
			Scope:            scope,
			AppID:            appID,
			AppName:          appName,
			UsedByApps:       usedApps,
			ActiveContainers: len(matchedCtrs),
			Dangling:         dangling,
			InUse:            inUse,
			ProtectedUser:    protectedUser,
			Deletable:        deletable,
			StatusReason:     reason,
		})
	}

	sort.Slice(views, func(i, j int) bool {
		if views[i].Deletable != views[j].Deletable {
			return views[i].Deletable
		}
		ti := strings.Join(views[i].RepoTags, ",")
		tj := strings.Join(views[j].RepoTags, ",")
		if ti != tj {
			return ti < tj
		}
		return views[i].ShortID < views[j].ShortID
	})
	return views
}

func isDockerNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "(404)") || strings.Contains(msg, "no such image")
}

func isDockerDependentChildErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "dependent child images")
}

// removeUnusedDockerImage safely removes an unused Docker image, untagging single or multiple repo tags first.
func removeUnusedDockerImage(ctx context.Context, eng *docker.EngineClient, imageID string, repoTags []string) error {
	cleanTags := make([]string, 0, len(repoTags))
	for _, tag := range repoTags {
		t := strings.TrimSpace(tag)
		if t != "" && t != "<none>:<none>" {
			cleanTags = append(cleanTags, t)
		}
	}
	untaggedCount := 0
	for _, t := range cleanTags {
		if err := eng.RemoveImage(ctx, t, false); err != nil {
			if !isDockerNotFoundErr(err) {
				return err
			}
		} else {
			untaggedCount++
		}
	}
	if err := eng.RemoveImage(ctx, imageID, true); err != nil {
		if isDockerNotFoundErr(err) {
			return nil
		}
		if untaggedCount > 0 && isDockerDependentChildErr(err) {
			return nil
		}
		return err
	}
	return nil
}

// DeleteAppImage removes a single unused, non-user-protected Docker image.
func (m *Manager) DeleteAppImage(ctx context.Context, imageID string) error {
	imageID = strings.TrimSpace(imageID)
	if imageID == "" {
		return errors.New("image id is required")
	}
	ov, err := m.ListAppImages(ctx)
	if err != nil {
		return err
	}
	var target *AppImageView
	for i := range ov.Images {
		im := &ov.Images[i]
		if im.ID == imageID || im.ShortID == imageID || strings.TrimPrefix(im.ID, "sha256:") == imageID {
			target = im
			break
		}
	}
	if target == nil {
		return fmt.Errorf("image %q not found", imageID)
	}
	if target.ProtectedUser {
		return fmt.Errorf("%w: image belongs to Container Manager (puqnas.scope=user)", ErrImageInUse)
	}
	if !target.Deletable {
		return fmt.Errorf("%w: %s", ErrImageInUse, target.StatusReason)
	}
	if m.engine != nil {
		for _, c := range m.findOrphanedAppAndBuildContainers(ctx) {
			if c.ImageID == target.ID || c.Image == target.ID || strings.HasPrefix(target.ID, c.Image) {
				_ = m.engine.RemoveContainer(ctx, c.ID, true)
			}
		}
	}
	if err := removeUnusedDockerImage(ctx, m.engine, target.ID, target.RepoTags); err != nil {
		return err
	}
	if m.engine != nil {
		_, _ = m.engine.PruneImages(ctx, true)
	}
	label := target.ShortID
	if len(target.RepoTags) > 0 {
		label = target.RepoTags[0]
	}
	m.appendAppLog("app-center", "INFO", "Deleted unused container image %s (%s, %d bytes)", label, target.ShortID, target.SizeBytes)
	m.PublishEvent("apps.changed", map[string]string{"action": "image_deleted", "image_id": target.ShortID})
	return nil
}

// PruneUnusedAppImages deletes unused PUQ App / dangling images and orphaned build containers while preserving all puqnas.scope=user resources.
func (m *Manager) PruneUnusedAppImages(ctx context.Context) (AppImagePruneResult, error) {
	res := AppImagePruneResult{RemovedImages: []string{}}
	removedOrphanCtrs := 0
	if m.engine != nil {
		for _, c := range m.findOrphanedAppAndBuildContainers(ctx) {
			if err := m.engine.RemoveContainer(ctx, c.ID, true); err == nil {
				removedOrphanCtrs++
			}
		}
		if pruneRes, perr := m.engine.PruneImages(ctx, true); perr == nil {
			res.RemovedCount += len(pruneRes.ImagesDeleted)
			res.ReclaimedBytes += int64(pruneRes.SpaceReclaimed)
		}
	}

	var lastErr error
	for pass := 0; pass < 3; pass++ {
		ov, err := m.ListAppImages(ctx)
		if err != nil {
			if res.RemovedCount == 0 && removedOrphanCtrs == 0 {
				return res, err
			}
			break
		}
		var deletable []AppImageView
		for _, im := range ov.Images {
			if im.Deletable && !im.ProtectedUser && im.Scope != "user" {
				deletable = append(deletable, im)
			}
		}
		if len(deletable) == 0 {
			break
		}
		// Remove dangling and newest child images before older parent base images.
		sort.Slice(deletable, func(i, j int) bool {
			di := len(deletable[i].RepoTags) == 0
			dj := len(deletable[j].RepoTags) == 0
			if di != dj {
				return di
			}
			if deletable[i].CreatedAt != deletable[j].CreatedAt {
				return deletable[i].CreatedAt > deletable[j].CreatedAt
			}
			return deletable[i].ID < deletable[j].ID
		})
		madeProgress := false
		for _, im := range deletable {
			if err := removeUnusedDockerImage(ctx, m.engine, im.ID, im.RepoTags); err != nil {
				lastErr = err
				m.appendAppLog("app-center", "WARN", "Failed to prune image %s: %v", im.ShortID, err)
				continue
			}
			madeProgress = true
			label := im.ShortID
			if len(im.RepoTags) > 0 {
				label = im.RepoTags[0]
			}
			res.RemovedCount++
			res.RemovedImages = append(res.RemovedImages, label)
			res.ReclaimedBytes += im.SizeBytes
		}
		if m.engine != nil {
			if pruneRes, perr := m.engine.PruneImages(ctx, true); perr == nil && len(pruneRes.ImagesDeleted) > 0 {
				res.RemovedCount += len(pruneRes.ImagesDeleted)
				res.ReclaimedBytes += int64(pruneRes.SpaceReclaimed)
				madeProgress = true
			}
		}
		if !madeProgress {
			break
		}
	}

	if m.engine != nil {
		if buildFreed, berr := m.engine.PruneBuildCache(ctx); berr == nil {
			res.ReclaimedBytes += buildFreed
		}
	}
	if res.RemovedCount == 0 && removedOrphanCtrs > 0 {
		res.RemovedCount = removedOrphanCtrs
	}
	if res.RemovedCount == 0 && res.ReclaimedBytes == 0 && lastErr != nil {
		return res, lastErr
	}
	m.appendAppLog("app-center", "INFO", "Pruned %d unused image/container item(s), reclaimed %d bytes", res.RemovedCount, res.ReclaimedBytes)
	if res.RemovedCount > 0 || res.ReclaimedBytes > 0 || removedOrphanCtrs > 0 {
		m.PublishEvent("apps.changed", map[string]string{"action": "images_pruned"})
	}
	return res, nil
}
