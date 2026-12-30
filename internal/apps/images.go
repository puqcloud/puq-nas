// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"errors"
	"fmt"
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
	if st := m.daemon.Status(ctx); st.State != "running" {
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
	for _, app := range m.installed {
		cp := *app
		installedCopy = append(installedCopy, &cp)
	}
	knownSet := make(map[string]bool, len(m.cfg.KnownAppImages))
	for _, k := range m.cfg.KnownAppImages {
		if k != "" {
			knownSet[k] = true
		}
	}
	m.mu.RUnlock()

	allViews := classifyAppImages(imgs, ctrs, installedCopy, knownSet)
	views := make([]AppImageView, 0, len(allViews))
	var totalBytes, reclaimBytes int64
	reclaimCount := 0
	for _, v := range allViews {
		if v.Scope != "app" {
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
	if err := m.engine.RemoveImage(ctx, target.ID, false); err != nil {
		return err
	}
	label := target.ShortID
	if len(target.RepoTags) > 0 {
		label = target.RepoTags[0]
	}
	m.appendAppLog("app-center", "INFO", "Deleted unused container image %s (%s, %d bytes)", label, target.ShortID, target.SizeBytes)
	m.PublishEvent("apps.changed", map[string]string{"action": "image_deleted", "image_id": target.ShortID})
	return nil
}

// PruneUnusedAppImages deletes unused PUQ App / dangling images while preserving all puqnas.scope=user images.
func (m *Manager) PruneUnusedAppImages(ctx context.Context) (AppImagePruneResult, error) {
	ov, err := m.ListAppImages(ctx)
	if err != nil {
		return AppImagePruneResult{}, err
	}
	res := AppImagePruneResult{RemovedImages: []string{}}
	for _, im := range ov.Images {
		if !im.Deletable || im.Scope != "app" {
			continue
		}
		if err := m.engine.RemoveImage(ctx, im.ID, false); err != nil {
			m.appendAppLog("app-center", "WARN", "Failed to prune image %s: %v", im.ShortID, err)
			continue
		}
		label := im.ShortID
		if len(im.RepoTags) > 0 {
			label = im.RepoTags[0]
		}
		res.RemovedCount++
		res.RemovedImages = append(res.RemovedImages, label)
		res.ReclaimedBytes += im.SizeBytes
	}
	m.appendAppLog("app-center", "INFO", "Pruned %d unused PUQ App image(s), reclaimed %d bytes", res.RemovedCount, res.ReclaimedBytes)
	if res.RemovedCount > 0 {
		m.PublishEvent("apps.changed", map[string]string{"action": "images_pruned"})
	}
	return res, nil
}
