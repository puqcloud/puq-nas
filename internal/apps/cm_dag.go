// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"os"
	"strings"
)

// CMImagePreview describes a Docker image referenced by a project and whether it can be safely removed.
type CMImagePreview struct {
	ID        string   `json:"id"`
	Reference string   `json:"reference"`
	SizeBytes int64    `json:"size_bytes"`
	UsedBy    []string `json:"used_by,omitempty"`
}

// CMDeletePreview summarizes quota volumes and images affected by deleting a Compose project.
type CMDeletePreview struct {
	ProjectID        string           `json:"project_id"`
	ProjectName      string           `json:"project_name"`
	VDisks           []CMQuotaVolume  `json:"vdisks"`
	RemovableImages  []CMImagePreview `json:"removable_images"`
	SharedImages     []CMImagePreview `json:"shared_images"`
	ReclaimableBytes int64            `json:"reclaimable_bytes"`
}

// GetProjectDeletePreview computes the dependency DAG for a project's quota volumes and Docker images.
func (m *Manager) GetProjectDeletePreview(ctx context.Context, id string) (CMDeletePreview, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMDeletePreview{}, os.ErrNotExist
	}
	proj := *p
	otherProjects := make([]CMProject, 0, len(m.cmProjects))
	for pid, op := range m.cmProjects {
		if pid != id && op != nil {
			otherProjects = append(otherProjects, *op)
		}
	}
	m.cmMu.RUnlock()

	out := CMDeletePreview{
		ProjectID:       proj.ID,
		ProjectName:     proj.Name,
		VDisks:          []CMQuotaVolume{},
		RemovableImages: []CMImagePreview{},
		SharedImages:    []CMImagePreview{},
	}

	// 1. Associated Quota Volumes
	for _, vd := range m.ListQuotaVolumes(ctx) {
		if vd.ProjectID == proj.ID || strings.EqualFold(vd.ProjectName, proj.Name) {
			out.VDisks = append(out.VDisks, vd)
		}
	}

	if m.engine == nil {
		return out, nil
	}

	// 2. Collect images referenced by this project (from compose.yaml + its containers)
	projImageRefs := make(map[string]bool)
	if raw, err := os.ReadFile(proj.ComposeFile); err == nil {
		vis := parseComposeFallbackYAML(string(raw))
		for _, s := range vis.Services {
			if ref := strings.TrimSpace(s.Image); ref != "" {
				projImageRefs[ref] = true
			}
		}
	}
	slug := composeProjectName(proj.Name)
	containers, _ := m.engine.ListContainers(ctx, true, "")
	projImageIDs := make(map[string]bool)
	usedElsewhereByID := make(map[string][]string)
	usedElsewhereByRef := make(map[string][]string)

	for _, c := range containers {
		cname := ""
		if len(c.Names) > 0 {
			cname = strings.TrimPrefix(c.Names[0], "/")
		}
		if cname == "" {
			cname = c.ID[:min(12, len(c.ID))]
		}
		cproj := strings.TrimSpace(c.Labels["com.docker.compose.project"])
		cprojLabel := strings.TrimSpace(c.Labels["puqnas.project"])
		isThisProj := strings.EqualFold(cproj, slug) || strings.EqualFold(cprojLabel, proj.Name)
		if isThisProj {
			if c.Image != "" {
				projImageRefs[c.Image] = true
			}
			if c.ImageID != "" {
				projImageIDs[c.ImageID] = true
			}
			continue
		}
		if c.ImageID != "" {
			usedElsewhereByID[c.ImageID] = append(usedElsewhereByID[c.ImageID], cname)
		}
		if c.Image != "" {
			usedElsewhereByRef[c.Image] = append(usedElsewhereByRef[c.Image], cname)
		}
	}

	// Also check other registered CM projects' compose.yaml
	for _, op := range otherProjects {
		if raw, err := os.ReadFile(op.ComposeFile); err == nil {
			vis := parseComposeFallbackYAML(string(raw))
			for _, s := range vis.Services {
				if ref := strings.TrimSpace(s.Image); ref != "" {
					usedElsewhereByRef[ref] = append(usedElsewhereByRef[ref], "project:"+op.Name)
				}
			}
		}
	}

	// Check installed PUQ Apps
	m.mu.RLock()
	for _, app := range m.installed {
		for _, svc := range app.Compose.Services {
			if ref := strings.TrimSpace(svc.Image); ref != "" {
				usedElsewhereByRef[ref] = append(usedElsewhereByRef[ref], "app:"+app.ID)
			}
		}
	}
	m.mu.RUnlock()

	imgs, _ := m.engine.ListImages(ctx)
	for _, im := range imgs {
		matched := projImageIDs[im.ID]
		primaryRef := im.ID[:min(12, len(im.ID))]
		if len(im.RepoTags) > 0 {
			primaryRef = im.RepoTags[0]
		}
		for _, tag := range im.RepoTags {
			if projImageRefs[tag] {
				matched = true
				primaryRef = tag
				break
			}
		}
		if !matched {
			continue
		}

		var blockers []string
		blockers = append(blockers, usedElsewhereByID[im.ID]...)
		for _, tag := range im.RepoTags {
			blockers = append(blockers, usedElsewhereByRef[tag]...)
		}
		preview := CMImagePreview{
			ID:        im.ID,
			Reference: primaryRef,
			SizeBytes: im.Size,
		}
		if len(blockers) > 0 {
			preview.UsedBy = blockers
			out.SharedImages = append(out.SharedImages, preview)
		} else {
			out.RemovableImages = append(out.RemovableImages, preview)
			out.ReclaimableBytes += im.Size
		}
	}

	return out, nil
}
