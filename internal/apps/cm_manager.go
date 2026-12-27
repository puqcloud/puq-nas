// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/storage"
)

const (
	cmProjectsVaultFile   = "cm-projects.json"
	cmRegistriesVaultFile = "cm-registries.json"
	cmSettingsVaultFile   = "cm-settings.json"
	cmLogsVaultFile       = "cm-logs.json"
)

type cachedCMStats struct {
	stats     docker.ContainerStatsSnapshot
	fetchedAt time.Time
}

var validCMNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

func sanitizeCMName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteRune('-')
		}
	}
	res := strings.Trim(b.String(), "-_.")
	if len(res) > 63 {
		res = res[:63]
	}
	if !validCMNameRe.MatchString(res) {
		return ""
	}
	return res
}

// composeProjectName converts a user-facing project name (which may contain dots like "pass.puq.pl")
// into a valid Docker Compose v2 project identifier (lowercase [a-z0-9-_], starting with [a-z0-9]).
func composeProjectName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	res := strings.TrimLeft(b.String(), "-_")
	res = strings.TrimRight(res, "-_")
	if res == "" {
		return "project"
	}
	return res
}

func isAppScopedLabels(labels map[string]string) bool {
	if len(labels) == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(labels["puqnas.scope"]), "app") {
		return true
	}
	if strings.TrimSpace(labels["puqnas.app.id"]) != "" {
		return true
	}
	if proj := strings.TrimSpace(labels["com.docker.compose.project"]); strings.HasPrefix(proj, "puqapp-") {
		return true
	}
	return false
}

func isAppScopedNetwork(name string, labels map[string]string) bool {
	if strings.HasPrefix(name, "puqapp-") {
		return true
	}
	return isAppScopedLabels(labels)
}

func (m *Manager) isKnownAppOnlyImage(repoTags []string) bool {
	if len(repoTags) == 0 {
		return false
	}
	m.mu.RLock()
	known := make(map[string]bool, len(m.cfg.KnownAppImages))
	for _, img := range m.cfg.KnownAppImages {
		known[img] = true
	}
	for _, app := range m.installed {
		for _, svc := range app.Compose.Services {
			if svc.Image != "" {
				known[svc.Image] = true
			}
		}
	}
	m.mu.RUnlock()
	for _, t := range repoTags {
		if known[t] {
			return true
		}
	}
	return false
}

func (m *Manager) ensureCMLoaded() {
	m.cmMu.Lock()
	defer m.cmMu.Unlock()
	if m.cmLoaded {
		return
	}
	m.cmProjects = make(map[string]*CMProject)
	m.cmVDisks = make(map[string]*CMQuotaVolume)
	m.cmSettings = CMSettings{
		DefaultLogDriver:  "json-file",
		DefaultLogMaxSize: "50m",
		DefaultLogMaxFile: "3",
		TmpfsLimitMB:      256,
		WarnThresholdPct:  85,
		CritThresholdPct:  95,
	}
	m.cmRegistries = []CMRegistry{
		{
			ID:      "dockerhub",
			Name:    "Docker Hub",
			URL:     "https://index.docker.io/v1/",
			Active:  true,
			BuiltIn: true,
		},
	}

	if m.systemClient != nil {
		if raw, err := m.systemClient.ReadVaultFile(cmProjectsVaultFile); err == nil {
			var list []CMProject
			if json.Unmarshal(raw, &list) == nil {
				for i := range list {
					p := list[i]
					m.cmProjects[p.ID] = &p
				}
			}
		}
		if raw, err := m.systemClient.ReadVaultFile(cmRegistriesVaultFile); err == nil {
			var regs []CMRegistry
			if json.Unmarshal(raw, &regs) == nil && len(regs) > 0 {
				m.cmRegistries = regs
			}
		}
		if raw, err := m.systemClient.ReadVaultFile(cmVDisksVaultFile); err == nil {
			var vds []CMQuotaVolume
			if json.Unmarshal(raw, &vds) == nil {
				for i := range vds {
					v := vds[i]
					m.cmVDisks[v.ID] = &v
				}
			}
		}
		if raw, err := m.systemClient.ReadVaultFile(cmSettingsVaultFile); err == nil {
			var st CMSettings
			if json.Unmarshal(raw, &st) == nil && st.DefaultLogDriver != "" {
				m.cmSettings = st
			}
		}
		if raw, err := m.systemClient.ReadVaultFile(cmLogsVaultFile); err == nil {
			var logs []CMLogEntry
			if json.Unmarshal(raw, &logs) == nil {
				m.cmLogs = logs
			}
		}
		if raw, err := m.systemClient.ReadVaultFile(cmMigrationVaultFile); err == nil {
			var st CMServiceMigrationStatus
			if json.Unmarshal(raw, &st) == nil {
				m.cmMigrateState = st
			}
		}
	}
	m.cmLoaded = true
}

func (m *Manager) saveCMProjectsToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	list := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		list = append(list, *p)
	}
	m.cmMu.RUnlock()
	raw, _ := json.MarshalIndent(list, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmProjectsVaultFile, append(raw, '\n'))
}

func (m *Manager) saveCMRegistriesToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	regs := append([]CMRegistry(nil), m.cmRegistries...)
	m.cmMu.RUnlock()
	raw, _ := json.MarshalIndent(regs, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmRegistriesVaultFile, append(raw, '\n'))
}

func (m *Manager) saveCMSettingsToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	st := m.cmSettings
	m.cmMu.RUnlock()
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmSettingsVaultFile, append(raw, '\n'))
}

func (m *Manager) saveCMLogsToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	logs := append([]CMLogEntry(nil), m.cmLogs...)
	m.cmMu.RUnlock()
	raw, _ := json.MarshalIndent(logs, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmLogsVaultFile, append(raw, '\n'))
}

func (m *Manager) appendCMLog(level, user, format string, args ...any) {
	m.appendCMLogScoped(level, user, "", "", format, args...)
}

func (m *Manager) appendCMLogScoped(level, user, project, container, format string, args ...any) {
	m.ensureCMLoaded()
	msg := fmt.Sprintf(format, args...)
	if strings.TrimSpace(user) == "" {
		user = "system"
	}
	entry := CMLogEntry{
		ID:        randomCMID("log"),
		Time:      time.Now().UTC().Format(time.RFC3339),
		Level:     level,
		User:      user,
		Project:   strings.TrimSpace(project),
		Container: strings.TrimSpace(container),
		Event:     msg,
	}
	m.cmMu.Lock()
	m.cmLogs = append([]CMLogEntry{entry}, m.cmLogs...)
	if len(m.cmLogs) > 500 {
		m.cmLogs = m.cmLogs[:500]
	}
	m.cmMu.Unlock()
	m.saveCMLogsToVault()
	m.appendAppLog("container-manager", level, "[%s] %s", user, msg)
}

func (m *Manager) resolveStorageVolume(ctx context.Context, volumeID string) (mountPath, volName, resolvedID string, err error) {
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return "", "", "", err
	}
	for _, v := range locs.Volumes {
		if !v.Mounted || strings.TrimSpace(v.MountPath) == "" {
			continue
		}
		if volumeID == "" || v.VolumeID == volumeID {
			return v.MountPath, v.Name, v.VolumeID, nil
		}
	}
	if volumeID != "" {
		return "", "", "", fmt.Errorf("storage volume %s is not mounted or unlocked", volumeID)
	}
	return "", "", "", errors.New("no mounted storage volume available")
}

// ValidateUserProjectPath ensures user Compose project and disk paths stay inside @puq-docker-user, @shares/<name>, or @homes/<user> and never touch OS/app paths.
func ValidateUserProjectPath(rawPath string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if clean == "" || clean == "." || clean == "/" {
		return "", errors.New("project path is required")
	}
	if strings.Contains(rawPath, "..") {
		return "", errors.New("path traversal is not allowed")
	}
	forbiddenPrefixes := []string{
		"/mnt/md0", "/run/puqnas", "/etc", "/usr", "/bin", "/sbin", "/lib", "/proc", "/sys", "/dev", "/boot", "/root",
	}
	for _, fp := range forbiddenPrefixes {
		if clean == fp || strings.HasPrefix(clean, fp+"/") {
			return "", fmt.Errorf("system path %s is protected", clean)
		}
	}
	for _, forbiddenSub := range []string{"/@puq-apps", "/@puq-system", "/@puq-docker/", "/@puq-logs", "/@puq-temp", "/@puq-vms", "/@puq-san"} {
		if strings.Contains(clean, forbiddenSub) || strings.HasSuffix(clean, strings.TrimSuffix(forbiddenSub, "/")) {
			return "", fmt.Errorf("protected subvolume path %s cannot be used for user Compose projects", clean)
		}
	}
	if strings.HasSuffix(clean, "/@puq-docker-user") || strings.Contains(clean, "/@puq-docker-user/") {
		return clean, nil
	}
	if _, after, ok := strings.Cut(clean, "/@shares/"); ok && strings.Trim(after, "/") != "" {
		return clean, nil
	}
	if _, after, ok := strings.Cut(clean, "/@homes/"); ok && strings.Trim(after, "/") != "" {
		return clean, nil
	}
	return "", errors.New("path must reside inside @puq-docker-user, a shared folder (@shares/<name>), or user home (@homes/<user>)")
}

func countProjectsByStatus(list []CMProject, status string) int {
	n := 0
	for _, p := range list {
		if p.Status == status {
			n++
		}
	}
	return n
}

// ListUserProjects returns all user Compose projects with live container counts.
func (m *Manager) ListUserProjects(ctx context.Context) []CMProject {
	m.ensureCMLoaded()
	containers := m.ListUserContainers(ctx, false)
	return m.buildUserProjectsFromContainers(containers)
}

func (m *Manager) buildUserProjectsFromContainers(containers []CMContainerRow) []CMProject {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	out := make([]CMProject, 0, len(m.cmProjects))
	var clearedIDs []string
	for _, p := range m.cmProjects {
		cp := *p
		var runCnt, totCnt int
		hasContainerIssue := false
		for _, c := range containers {
			if c.ProjectID == cp.ID || strings.EqualFold(c.Project, cp.Name) || strings.EqualFold(c.Project, composeProjectName(cp.Name)) {
				totCnt++
				if strings.EqualFold(c.State, "running") {
					runCnt++
				}
				if _, isIssue := containerIssueFor(c); isIssue {
					hasContainerIssue = true
				}
			}
		}
		cp.RunningCount = runCnt
		cp.TotalCount = totCnt
		switch {
		case totCnt == 0:
			cp.Status = "stopped"
		case runCnt == totCnt:
			cp.Status = "running"
			if !hasContainerIssue && strings.TrimSpace(cp.LastError) != "" {
				cp.LastError = ""
				clearedIDs = append(clearedIDs, cp.ID)
			}
		case runCnt > 0:
			cp.Status = "partial"
		default:
			cp.Status = "stopped"
		}
		out = append(out, cp)
	}
	m.cmMu.RUnlock()

	if len(clearedIDs) > 0 {
		m.cmMu.Lock()
		changed := false
		for _, id := range clearedIDs {
			if cur, ok := m.cmProjects[id]; ok && strings.TrimSpace(cur.LastError) != "" {
				cur.LastError = ""
				changed = true
			}
		}
		m.cmMu.Unlock()
		if changed {
			go m.saveCMProjectsToVault()
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// GetUserProject returns a project's live compose.yaml, .env, visual model, and containers.
func (m *Manager) GetUserProject(ctx context.Context, id string) (CMProjectDetail, error) {
	return m.GetUserProjectWithStats(ctx, id, true)
}

// GetUserProjectWithStats returns project details and optionally includes live per-container stats.
func (m *Manager) GetUserProjectWithStats(ctx context.Context, id string, withStats bool) (CMProjectDetail, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMProjectDetail{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	rawYAML, err := os.ReadFile(proj.ComposeFile)
	if err != nil {
		return CMProjectDetail{}, fmt.Errorf("read compose.yaml: %w", err)
	}
	rawEnv, _ := os.ReadFile(proj.EnvFile)
	visual, _ := m.ParseComposeToVisual(ctx, proj.Name, string(rawYAML), string(rawEnv))

	allC := m.ListUserContainers(ctx, withStats)
	var projC []CMContainerRow
	for _, c := range allC {
		if c.ProjectID == proj.ID || strings.EqualFold(c.Project, proj.Name) || strings.EqualFold(c.Project, composeProjectName(proj.Name)) {
			projC = append(projC, c)
		}
	}
	return CMProjectDetail{
		Project:     proj,
		ComposeYAML: string(rawYAML),
		EnvText:     string(rawEnv),
		Visual:      visual,
		Containers:  projC,
	}, nil
}

// CreateUserProjectRequest configures creating or importing a Compose project.
type CreateUserProjectRequest struct {
	Name           string         `json:"name"`
	VolumeID       string         `json:"volume_id,omitempty"`
	CustomPath     string         `json:"custom_path,omitempty"`
	PathMode       string         `json:"path_mode,omitempty"` // "default" | "share" | "existing"
	AutoCreateDirs bool           `json:"auto_create_dirs"`
	ComposeYAML    string         `json:"compose_yaml,omitempty"`
	EnvText        string         `json:"env_text,omitempty"`
	Visual         *CMVisualModel `json:"visual,omitempty"`
	StartNow       bool           `json:"start_now,omitempty"`
}

// CreateUserProject writes compose.yaml (+ optional .env) to disk and registers the project.
func (m *Manager) CreateUserProject(ctx context.Context, req CreateUserProjectRequest, actor string) (CMProjectDetail, error) {
	m.ensureCMLoaded()
	name := sanitizeCMName(req.Name)
	if name == "" {
		return CMProjectDetail{}, errors.New("valid project name is required (letters, digits, -, _)")
	}
	m.cmMu.RLock()
	for _, existing := range m.cmProjects {
		if strings.EqualFold(existing.Name, name) {
			m.cmMu.RUnlock()
			return CMProjectDetail{}, fmt.Errorf("project %q already exists", name)
		}
	}
	m.cmMu.RUnlock()

	var projDir string
	volID := strings.TrimSpace(req.VolumeID)
	pathMode := strings.TrimSpace(req.PathMode)
	if pathMode == "" {
		if strings.TrimSpace(req.CustomPath) != "" {
			pathMode = "share"
		} else {
			pathMode = "default"
		}
	}

	if pathMode == "default" {
		if volID == "" {
			m.mu.RLock()
			volID = m.cfg.EngineVolumeID
			m.mu.RUnlock()
		}
		mountPath, _, resolvedVolID, err := m.resolveStorageVolume(ctx, volID)
		if err != nil {
			return CMProjectDetail{}, err
		}
		volID = resolvedVolID
		baseSubvol := filepath.Join(mountPath, "@puq-docker-user")
		_ = os.MkdirAll(baseSubvol, 0o755)
		projDir = filepath.Join(baseSubvol, name)
	} else {
		validated, err := ValidateUserProjectPath(req.CustomPath)
		if err != nil {
			return CMProjectDetail{}, err
		}
		projDir = validated
	}

	composePath := filepath.Join(projDir, "compose.yaml")
	envPath := filepath.Join(projDir, ".env")

	var yamlContent string
	if pathMode == "existing" {
		raw, err := os.ReadFile(composePath)
		if err != nil {
			alt := filepath.Join(projDir, "docker-compose.yml")
			raw, err = os.ReadFile(alt)
			if err != nil {
				alt2 := filepath.Join(projDir, "compose.yml")
				raw, err = os.ReadFile(alt2)
				if err != nil {
					alt3 := filepath.Join(projDir, "docker-compose.yaml")
					raw, err = os.ReadFile(alt3)
					if err != nil {
						return CMProjectDetail{}, fmt.Errorf("no compose.yaml or docker-compose.yml found in %s", projDir)
					}
					composePath = alt3
				} else {
					composePath = alt2
				}
			} else {
				composePath = alt
			}
		}
		if envRaw, eerr := os.ReadFile(envPath); eerr == nil && strings.TrimSpace(req.EnvText) == "" {
			req.EnvText = string(envRaw)
		}
		yamlContent = string(raw)
		normalized, _, nerr := NormalizeComposeYAMLServiceNames(name, yamlContent)
		if nerr != nil {
			return CMProjectDetail{}, nerr
		}
		if normalized != yamlContent {
			backup := composePath + ".pre-service-prefix.bak"
			_ = os.WriteFile(backup, raw, 0o644)
			if werr := os.WriteFile(composePath, []byte(normalized), 0o644); werr != nil {
				return CMProjectDetail{}, fmt.Errorf("write normalized compose file: %w", werr)
			}
			yamlContent = normalized
			m.appendCMLogScoped("INFO", actor, name, "", "Normalized service names in existing project %s (backup: %s)", name, filepath.Base(backup))
		}
		parsed, perr := m.ValidateComposeYAML(ctx, name, yamlContent, req.EnvText)
		if perr != nil {
			return CMProjectDetail{}, perr
		}
		if len(parsed.Services) == 0 {
			return CMProjectDetail{}, errors.New("compose.yaml must define at least one service under services:")
		}
		if err := validateVisualDevices(parsed); err != nil {
			return CMProjectDetail{}, err
		}
		if err := validateComposeSecurityPolicy(parsed); err != nil {
			return CMProjectDetail{}, err
		}
	} else {
		if strings.TrimSpace(req.ComposeYAML) == "" && (req.Visual == nil || len(req.Visual.Services) == 0) {
			return CMProjectDetail{}, errors.New("compose.yaml content or visual services are required")
		}
		if req.Visual != nil && len(req.Visual.Services) > 0 {
			if verr := validateVisualDevices(*req.Visual); verr != nil {
				return CMProjectDetail{}, verr
			}
			if serr := validateComposeSecurityPolicy(*req.Visual); serr != nil {
				return CMProjectDetail{}, serr
			}
			yamlContent = RenderVisualToComposeYAML(name, *req.Visual)
		} else {
			yamlContent = strings.TrimSpace(req.ComposeYAML) + "\n"
			normalized, _, nerr := NormalizeComposeYAMLServiceNames(name, yamlContent)
			if nerr != nil {
				return CMProjectDetail{}, nerr
			}
			yamlContent = normalized
			if !strings.HasSuffix(yamlContent, "\n") {
				yamlContent += "\n"
			}
			parsed, perr := m.ValidateComposeYAML(ctx, name, yamlContent, req.EnvText)
			if perr != nil {
				return CMProjectDetail{}, perr
			}
			if len(parsed.Services) == 0 {
				return CMProjectDetail{}, errors.New("compose.yaml must define at least one service under services:")
			}
			if verr := validateVisualDevices(parsed); verr != nil {
				return CMProjectDetail{}, verr
			}
			if serr := validateComposeSecurityPolicy(parsed); serr != nil {
				return CMProjectDetail{}, serr
			}
		}
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			return CMProjectDetail{}, fmt.Errorf("create project directory: %w", err)
		}
		if err := os.WriteFile(composePath, []byte(yamlContent), 0o644); err != nil {
			return CMProjectDetail{}, fmt.Errorf("write compose.yaml: %w", err)
		}
		if strings.TrimSpace(req.EnvText) != "" {
			if err := os.WriteFile(envPath, []byte(req.EnvText), 0o600); err != nil {
				return CMProjectDetail{}, fmt.Errorf("write .env: %w", err)
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	proj := CMProject{
		ID:             randomCMID("prj"),
		Name:           name,
		VolumeID:       volID,
		Path:           projDir,
		ComposeFile:    composePath,
		EnvFile:        envPath,
		PathMode:       pathMode,
		AutoCreateDirs: req.AutoCreateDirs,
		Status:         "stopped",
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	m.cmMu.Lock()
	m.cmProjects[proj.ID] = &proj
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Created Compose project %s (%s)", proj.Name, proj.Path)

	if req.StartNow {
		_ = m.RunProjectComposeAction(ctx, proj.ID, "up", actor, nil)
	}
	return m.GetUserProject(ctx, proj.ID)
}

// UpdateUserProject updates compose.yaml/.env from either raw YAML or CMVisualModel.
func (m *Manager) UpdateUserProject(ctx context.Context, id string, composeYAML, envText string, visual *CMVisualModel, autoCreateDirs *bool, actor string) (CMProjectDetail, error) {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.Unlock()
		return CMProjectDetail{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.Unlock()

	if visual != nil && len(visual.Services) > 0 {
		if verr := validateVisualDevices(*visual); verr != nil {
			return CMProjectDetail{}, verr
		}
		if serr := validateComposeSecurityPolicy(*visual); serr != nil {
			return CMProjectDetail{}, serr
		}
		composeYAML = RenderVisualToComposeYAML(proj.Name, *visual)
	}
	if strings.TrimSpace(composeYAML) == "" {
		return CMProjectDetail{}, errors.New("compose.yaml content cannot be empty")
	}
	if visual == nil || len(visual.Services) == 0 {
		normalized, _, nerr := NormalizeComposeYAMLServiceNames(proj.Name, composeYAML)
		if nerr != nil {
			return CMProjectDetail{}, nerr
		}
		composeYAML = normalized
	}
	parsed, perr := m.ValidateComposeYAML(ctx, proj.Name, composeYAML, envText)
	if perr != nil {
		return CMProjectDetail{}, perr
	}
	if len(parsed.Services) == 0 {
		return CMProjectDetail{}, errors.New("compose.yaml must define at least one service under services:")
	}
	if verr := validateVisualDevices(parsed); verr != nil {
		return CMProjectDetail{}, verr
	}
	if serr := validateComposeSecurityPolicy(parsed); serr != nil {
		return CMProjectDetail{}, serr
	}
	if err := os.WriteFile(proj.ComposeFile, []byte(strings.TrimSpace(composeYAML)+"\n"), 0o644); err != nil {
		return CMProjectDetail{}, fmt.Errorf("save compose.yaml: %w", err)
	}
	if envText != "" {
		if err := os.WriteFile(proj.EnvFile, []byte(envText), 0o600); err != nil {
			return CMProjectDetail{}, fmt.Errorf("save .env: %w", err)
		}
	} else {
		_ = os.Remove(proj.EnvFile)
	}

	m.cmMu.Lock()
	if cur, exists := m.cmProjects[id]; exists {
		if autoCreateDirs != nil {
			cur.AutoCreateDirs = *autoCreateDirs
		}
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Updated Compose configuration for project %s", proj.Name)
	return m.GetUserProject(ctx, id)
}

// DeleteUserProject stops/removes containers and optionally deletes project files and selected quota disks.
func (m *Manager) DeleteUserProject(ctx context.Context, id string, deleteFiles bool, deleteVDiskIDs []string, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	if m.engine != nil {
		if _, err := os.Stat(proj.ComposeFile); err == nil {
			_ = m.engine.ComposeDown(ctx, composeProjectName(proj.Name), proj.ComposeFile, false)
		}
	}

	delSet := make(map[string]struct{}, len(deleteVDiskIDs))
	for _, vid := range deleteVDiskIDs {
		vid = strings.TrimSpace(vid)
		if vid != "" {
			delSet[vid] = struct{}{}
			_ = m.DeleteQuotaVolume(ctx, vid, actor)
		}
	}

	// Keep remaining quota volumes safe: reassign from deleted project to "shared"
	// and relocate their .img files if they were stored inside proj.Path.
	m.cmMu.RLock()
	var keptIDs []string
	for vid, v := range m.cmVDisks {
		if _, deleted := delSet[vid]; deleted {
			continue
		}
		if strings.EqualFold(v.ProjectName, proj.Name) || v.ProjectID == proj.ID {
			keptIDs = append(keptIDs, vid)
		}
	}
	m.cmMu.RUnlock()

	for _, vid := range keptIDs {
		if _, err := m.MoveQuotaVolume(ctx, vid, MoveQuotaVolumeRequest{ProjectName: "shared"}, actor); err != nil {
			m.cmMu.Lock()
			if cur, exists := m.cmVDisks[vid]; exists {
				cur.ProjectName = "shared"
				cur.ProjectID = ""
			}
			m.cmMu.Unlock()
			m.saveCMVDisksToVault()
		}
	}

	if deleteFiles && proj.Path != "" {
		if _, err := ValidateUserProjectPath(proj.Path); err == nil {
			_ = os.RemoveAll(proj.Path)
		}
	}

	m.cmMu.Lock()
	delete(m.cmProjects, id)
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Deleted Compose project %s (delete_files=%v, deleted_vdisks=%d)", proj.Name, deleteFiles, len(delSet))
	return nil
}

// projectComposeArgs builds the `docker compose` subcommand arguments for a project lifecycle action.
func projectComposeArgs(action string) ([]string, error) {
	switch action {
	case "up":
		// Use local images when present; only pull images that are missing locally.
		return []string{"up", "-d", "--remove-orphans", "--pull=missing"}, nil
	case "start":
		return []string{"start"}, nil
	case "stop":
		return []string{"stop"}, nil
	case "restart":
		return []string{"restart"}, nil
	case "down":
		return []string{"down", "--remove-orphans"}, nil
	case "pull":
		return []string{"pull"}, nil
	default:
		return nil, fmt.Errorf("unsupported compose action %q", action)
	}
}

// RunProjectComposeAction executes `docker compose` lifecycle actions and streams output lines.
func (m *Manager) RunProjectComposeAction(ctx context.Context, id, action, actor string, onLine func(string)) error {
	m.ensureCMLoaded()
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	if action == "up" || action == "start" || action == "restart" {
		if qerr := m.EnsureProjectQuotaVolumesMounted(ctx, proj); qerr != nil {
			m.appendCMLogScoped("ERROR", actor, proj.Name, "", "Project %s compose %s blocked: %s", proj.Name, action, qerr.Error())
			return qerr
		}
	}
	if action == "up" {
		ensureHostTimezoneFiles()
		if proj.AutoCreateDirs {
			m.autoCreateProjectBindDirs(ctx, proj, onLine)
		}
	}

	subArgs, err := projectComposeArgs(action)
	if err != nil {
		return err
	}

	err = m.engine.ComposeStream(ctx, composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, onLine, subArgs...)
	m.cmMu.Lock()
	if cur, exists := m.cmProjects[id]; exists {
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err != nil {
			cur.LastError = err.Error()
		} else {
			cur.LastError = ""
		}
	}
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()
	if err != nil {
		m.appendCMLogScoped("ERROR", actor, proj.Name, "", "Project %s compose %s failed: %s", proj.Name, action, sanitizeCMErrorSummary(err))
		return err
	}
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Project %s compose %s succeeded", proj.Name, action)
	return nil
}

func ensureHostTimezoneFiles() {
	rawTZ, err := os.ReadFile("/etc/timezone")
	tz := ""
	if err == nil {
		tz = strings.TrimSpace(string(rawTZ))
	}
	ensureHostTimezoneFilesForTZ(tz)
}

func ensureHostTimezoneFilesForTZ(tzName string) {
	tz := strings.TrimSpace(tzName)
	if tz == "" || tz == "UTC" {
		tz = "Etc/UTC"
	}
	zoneFile := filepath.Join("/usr/share/zoneinfo", filepath.FromSlash(tz))
	if fi, err := os.Stat(zoneFile); err != nil || fi.IsDir() {
		tz = "Etc/UTC"
		zoneFile = "/usr/share/zoneinfo/Etc/UTC"
	}
	if _, err := os.Stat(zoneFile); err == nil {
		needLink := false
		if fi, err := os.Lstat("/etc/localtime"); err != nil {
			needLink = true
		} else if fi.IsDir() {
			needLink = true
		} else if fi.Mode()&os.ModeSymlink != 0 {
			if target, rerr := os.Readlink("/etc/localtime"); rerr != nil || target != zoneFile {
				needLink = true
			}
		} else {
			needLink = true
		}
		if needLink {
			_ = os.RemoveAll("/etc/localtime")
			_ = os.Symlink(zoneFile, "/etc/localtime")
		}
	}

	tzText := strings.TrimSpace(tzName)
	if tzText == "" {
		tzText = "UTC"
	}
	if fi, err := os.Lstat("/etc/timezone"); err == nil && fi.IsDir() {
		_ = os.RemoveAll("/etc/timezone")
	}
	curTZ, err := os.ReadFile("/etc/timezone")
	if err != nil || strings.TrimSpace(string(curTZ)) != tzText {
		_ = writeFileAtomic("/etc/timezone", []byte(tzText+"\n"), 0o644)
	}
}

func (m *Manager) autoCreateProjectBindDirs(ctx context.Context, proj CMProject, onLine func(string)) {
	raw, err := os.ReadFile(proj.ComposeFile)
	if err != nil {
		return
	}
	envRaw, _ := os.ReadFile(proj.EnvFile)
	visual, err := m.ParseComposeToVisual(ctx, proj.Name, string(raw), string(envRaw))
	if err != nil {
		return
	}
	for _, svc := range visual.Services {
		for _, v := range svc.Volumes {
			src := strings.TrimSpace(v.Source)
			if src == "" || !strings.HasPrefix(src, "/") {
				continue
			}
			// Skip system files like /etc/localtime or /dev/*
			if strings.HasPrefix(src, "/etc/") || strings.HasPrefix(src, "/usr/") || strings.HasPrefix(src, "/dev/") || strings.HasPrefix(src, "/mnt/puq-docker-vdisks/") {
				continue
			}
			if !strings.Contains(src, "/@shares/") && !strings.Contains(src, "/@puq-docker-user/") {
				continue
			}
			if _, statErr := os.Stat(src); os.IsNotExist(statErr) {
				if mkErr := os.MkdirAll(src, 0o755); mkErr == nil && onLine != nil {
					onLine("[puq-cm] Auto-created missing host directory: " + src)
				}
			}
		}
	}
}

// ValidateComposeYAML validates compose YAML and returns parsed CMVisualModel.
func (m *Manager) ValidateComposeYAML(ctx context.Context, projectName, composeYAML, envText string) (CMVisualModel, error) {
	if strings.TrimSpace(composeYAML) == "" {
		return CMVisualModel{}, errors.New("compose.yaml cannot be empty")
	}
	if m.engine != nil {
		tmpDir, err := os.MkdirTemp("", "puqcm-val-*")
		if err == nil {
			defer func() { _ = os.RemoveAll(tmpDir) }()
			cf := filepath.Join(tmpDir, "compose.yaml")
			_ = os.WriteFile(cf, []byte(composeYAML), 0o600)
			var ef string
			if strings.TrimSpace(envText) != "" {
				ef = filepath.Join(tmpDir, ".env")
				_ = os.WriteFile(ef, []byte(envText), 0o600)
			}
			rawJSON, cerr := m.engine.ComposeConfigJSON(ctx, composeProjectName(projectName), cf, ef)
			if cerr != nil {
				return CMVisualModel{}, cerr
			}
			if model, perr := parseComposeConfigJSON(projectName, rawJSON); perr == nil {
				if normalized, _, nerr := NormalizeVisualModelServiceNames(projectName, model); nerr == nil {
					return normalized, nil
				}
				return model, nil
			}
		}
	}
	model := parseComposeFallbackYAML(composeYAML)
	if normalized, _, nerr := NormalizeVisualModelServiceNames(projectName, model); nerr == nil {
		model = normalized
	}
	return model, nil
}

// ExportProjectTar builds an in-memory tar archive containing compose.yaml and optional .env.
func (m *Manager) ExportProjectTar(id string) (string, []byte, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return "", nil, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	addFile := func(name, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	}
	if err := addFile("compose.yaml", proj.ComposeFile); err != nil {
		return "", nil, err
	}
	_ = addFile(".env", proj.EnvFile)
	_ = tw.Close()
	return proj.Name + "-compose.tar", buf.Bytes(), nil
}

// GetUserProjectLogs returns recent logs across a Compose project (or a single service).
func (m *Manager) GetUserProjectLogs(ctx context.Context, id, service string, tail int) (string, error) {
	m.ensureCMLoaded()
	if m.engine == nil {
		return "", errors.New("Docker Engine is not available")
	}
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return "", os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	if tail <= 0 {
		tail = 300
	}
	args := []string{"logs", "--no-color", "--tail=" + strconv.Itoa(tail)}
	if strings.TrimSpace(service) != "" {
		args = append(args, strings.TrimSpace(service))
	}
	var buf strings.Builder
	err := m.engine.ComposeStream(ctx, composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, func(line string) {
		clean := strings.ReplaceAll(stripANSI(line), "\r", "")
		buf.WriteString(clean)
		buf.WriteByte('\n')
	}, args...)
	if err != nil {
		return buf.String(), err
	}
	return buf.String(), nil
}

// effectiveContainerStatus normalizes Docker state and healthcheck into a single UI status.
func effectiveContainerStatus(ins docker.ContainerInspect) (state, effective, health string) {
	state = strings.ToLower(strings.TrimSpace(ins.State.Status))
	if state == "" {
		switch {
		case ins.State.Running:
			state = "running"
		case ins.State.Paused:
			state = "paused"
		case ins.State.Restarting:
			state = "restarting"
		case ins.State.Dead:
			state = "dead"
		default:
			state = "stopped"
		}
	}
	if ins.State.Health != nil {
		h := strings.ToLower(strings.TrimSpace(ins.State.Health.Status))
		if h != "" && h != "none" {
			health = h
		}
	}
	effective = state
	switch {
	case ins.State.Restarting || state == "restarting":
		effective = "restarting"
	case ins.State.Paused || state == "paused":
		effective = "paused"
	case ins.State.Dead || state == "dead":
		effective = "dead"
	case health != "" && (state == "running" || ins.State.Running):
		effective = health
	}
	return state, effective, health
}

type cachedCMInspect struct {
	state     string
	status    string
	fetchedAt time.Time
	inspect   docker.ContainerInspect
}

func (m *Manager) getCachedContainerInspect(ctx context.Context, row docker.ContainerSummary) (docker.ContainerInspect, error) {
	const inspectTTL = 15 * time.Second
	m.cmInspectMu.Lock()
	if m.cmInspectCache != nil {
		if ent, ok := m.cmInspectCache[row.ID]; ok &&
			ent.state == row.State &&
			ent.status == row.Status &&
			time.Since(ent.fetchedAt) < inspectTTL {
			m.cmInspectMu.Unlock()
			return ent.inspect, nil
		}
	}
	m.cmInspectMu.Unlock()

	iCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	ins, err := m.engine.InspectContainer(iCtx, row.ID)
	if err != nil {
		return docker.ContainerInspect{}, err
	}
	m.cmInspectMu.Lock()
	if m.cmInspectCache == nil {
		m.cmInspectCache = make(map[string]cachedCMInspect)
	}
	m.cmInspectCache[row.ID] = cachedCMInspect{
		state:     row.State,
		status:    row.Status,
		fetchedAt: time.Now(),
		inspect:   ins,
	}
	m.cmInspectMu.Unlock()
	return ins, nil
}

func fallbackHealthFromStatus(status string) string {
	low := strings.ToLower(status)
	switch {
	case strings.Contains(low, "(healthy)"):
		return "healthy"
	case strings.Contains(low, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(low, "(health: starting)"):
		return "starting"
	default:
		return ""
	}
}

func fallbackPortsFromSummary(ports []docker.ContainerSummaryPort) []CMVisualPort {
	if len(ports) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ports))
	out := make([]CMVisualPort, 0, len(ports))
	for _, p := range ports {
		cport := strconv.Itoa(int(p.PrivatePort))
		proto := strings.ToLower(strings.TrimSpace(p.Type))
		if proto == "" {
			proto = "tcp"
		}
		hport := ""
		if p.PublicPort > 0 {
			hport = strconv.Itoa(int(p.PublicPort))
		}
		key := hport + "|" + cport + "|" + proto
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, CMVisualPort{
			HostIP:        p.IP,
			HostPort:      hport,
			ContainerPort: cport,
			Protocol:      proto,
		})
	}
	return out
}

// ListUserContainers returns all Docker containers excluding puqnas.scope=app.
func (m *Manager) ListUserContainers(ctx context.Context, withStats bool) []CMContainerRow {
	m.ensureCMLoaded()
	if m.engine == nil {
		return []CMContainerRow{}
	}
	rows, err := m.engine.ListContainers(ctx, true, "")
	if err != nil {
		return []CMContainerRow{}
	}
	return m.listUserContainersFromRows(ctx, rows, withStats)
}

func (m *Manager) listUserContainersFromRows(ctx context.Context, rows []docker.ContainerSummary, withStats bool) []CMContainerRow {
	m.ensureCMLoaded()
	if m.engine == nil {
		return []CMContainerRow{}
	}

	m.cmMu.RLock()
	projByName := make(map[string]string, len(m.cmProjects)*2)
	projDisplayByName := make(map[string]string, len(m.cmProjects)*2)
	for _, p := range m.cmProjects {
		low := strings.ToLower(p.Name)
		slug := composeProjectName(p.Name)
		projByName[low] = p.ID
		projByName[slug] = p.ID
		projDisplayByName[low] = p.Name
		projDisplayByName[slug] = p.Name
	}
	m.cmMu.RUnlock()

	userRows := make([]docker.ContainerSummary, 0, len(rows))
	out := make([]CMContainerRow, 0, len(rows))
	for _, c := range rows {
		if isAppScopedLabels(c.Labels) {
			continue
		}
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if name == "" {
			name = c.ID[:min(12, len(c.ID))]
		}
		projName := c.Labels["puqnas.project"]
		if projName == "" {
			projName = c.Labels["com.docker.compose.project"]
		}
		if disp, ok := projDisplayByName[strings.ToLower(projName)]; ok && disp != "" {
			projName = disp
		}
		var netNames []string
		for netKey := range c.NetworkSettings.Networks {
			netNames = append(netNames, netKey)
		}
		sort.Strings(netNames)
		state := strings.ToLower(strings.TrimSpace(c.State))
		health := fallbackHealthFromStatus(c.Status)
		eff := state
		if health != "" && state == "running" {
			eff = health
		}
		userRows = append(userRows, c)
		out = append(out, CMContainerRow{
			ID:              c.ID,
			ShortID:         c.ID[:min(12, len(c.ID))],
			Name:            name,
			Image:           c.Image,
			ImageID:         c.ImageID,
			ProjectID:       projByName[strings.ToLower(projName)],
			Project:         projName,
			Service:         c.Labels["com.docker.compose.service"],
			State:           state,
			Status:          c.Status,
			Health:          health,
			EffectiveStatus: eff,
			Restarting:      state == "restarting",
			Paused:          state == "paused",
			Dead:            state == "dead",
			Ports:           fallbackPortsFromSummary(c.Ports),
			Networks:        netNames,
			Labels:          c.Labels,
		})
	}

	if len(out) > 0 {
		sem := make(chan struct{}, 16)
		var wg sync.WaitGroup
		for i := range out {
			wg.Add(1)
			go func(idx int, sum docker.ContainerSummary) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if ins, ierr := m.getCachedContainerInspect(ctx, sum); ierr == nil {
					state, eff, health := effectiveContainerStatus(ins)
					out[idx].State = state
					out[idx].EffectiveStatus = eff
					out[idx].Health = health
					out[idx].Restarting = ins.State.Restarting || state == "restarting"
					out[idx].Paused = ins.State.Paused || state == "paused"
					out[idx].Dead = ins.State.Dead || state == "dead"
					out[idx].RestartCount = ins.RestartCount
					out[idx].ExitCode = ins.State.ExitCode
					out[idx].StartedAt = ins.State.StartedAt
					out[idx].FinishedAt = ins.State.FinishedAt
					out[idx].Created = ins.Created
					if hc := ins.Config.Healthcheck; hc != nil && len(hc.Test) > 0 {
						disabled := len(hc.Test) == 1 && strings.EqualFold(strings.TrimSpace(hc.Test[0]), "NONE")
						out[idx].HasHealthcheck = !disabled
					}
					if ins.State.Health != nil {
						out[idx].HealthFailingStreak = ins.State.Health.FailingStreak
						logs := ins.State.Health.Log
						if len(logs) > 5 {
							logs = logs[len(logs)-5:]
						}
						for _, entry := range logs {
							out[idx].HealthLog = append(out[idx].HealthLog, CMHealthLogEntry{
								Start:    entry.Start,
								End:      entry.End,
								ExitCode: entry.ExitCode,
								Output:   strings.TrimSpace(entry.Output),
							})
						}
					}
					seenPorts := make(map[string]struct{})
					var ports []CMVisualPort
					for portProto, bindings := range ins.NetworkSettings.Ports {
						cport, proto := splitProto(portProto)
						if len(bindings) == 0 {
							key := "|" + cport + "|" + proto
							if _, dup := seenPorts[key]; !dup {
								seenPorts[key] = struct{}{}
								ports = append(ports, CMVisualPort{
									ContainerPort: cport,
									Protocol:      proto,
								})
							}
							continue
						}
						for _, b := range bindings {
							key := b.HostPort + "|" + cport + "|" + proto
							if _, dup := seenPorts[key]; dup {
								continue
							}
							seenPorts[key] = struct{}{}
							ports = append(ports, CMVisualPort{
								HostIP:        b.HostIP,
								HostPort:      b.HostPort,
								ContainerPort: cport,
								Protocol:      proto,
							})
						}
					}
					sort.Slice(ports, func(a, b int) bool {
						pa, pb := ports[a], ports[b]
						if pa.HostPort != pb.HostPort {
							return pa.HostPort < pb.HostPort
						}
						if pa.ContainerPort != pb.ContainerPort {
							return pa.ContainerPort < pb.ContainerPort
						}
						return pa.Protocol < pb.Protocol
					})
					out[idx].Ports = ports
				}
				if withStats && strings.EqualFold(out[idx].State, "running") {
					if st, serr := m.getCachedContainerStats(ctx, out[idx].ID); serr == nil {
						out[idx].CPUPercent = st.CPUPercent
						out[idx].MemoryUsed = st.MemoryBytes
						out[idx].MemoryLim = st.MemoryLimit
						out[idx].MemoryPercent = st.MemoryPercent
						out[idx].NetRxBytes = st.NetRxBytes
						out[idx].NetTxBytes = st.NetTxBytes
						out[idx].NetRxBps = st.NetRxBps
						out[idx].NetTxBps = st.NetTxBps
						out[idx].BlockRead = st.BlockRead
						out[idx].BlockWrite = st.BlockWrite
						out[idx].BlockReadBps = st.BlockReadBps
						out[idx].BlockWriteBps = st.BlockWriteBps
						out[idx].PIDs = st.PIDs
					}
				}
			}(i, userRows[i])
		}
		wg.Wait()
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

func counterRate(prev, cur uint64, dt float64) float64 {
	if dt <= 0 || cur < prev {
		return 0
	}
	return float64(cur-prev) / dt
}

func (m *Manager) getCachedContainerStats(ctx context.Context, cid string) (docker.ContainerStatsSnapshot, error) {
	const cacheTTL = 3500 * time.Millisecond
	m.cmStatsCacheMu.Lock()
	if m.cmStatsCache != nil {
		if entry, ok := m.cmStatsCache[cid]; ok && time.Since(entry.fetchedAt) < cacheTTL {
			m.cmStatsCacheMu.Unlock()
			return entry.stats, nil
		}
	}
	prev, hadPrev := m.cmStatsCache[cid]
	m.cmStatsCacheMu.Unlock()

	sCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	st, err := m.engine.ContainerStatsOneShot(sCtx, cid)
	if err != nil {
		if hadPrev {
			return prev.stats, nil
		}
		return st, err
	}
	now := time.Now()
	if hadPrev {
		if st.CPUPercent == 0 && st.RawSystemCPU > prev.stats.RawSystemCPU && st.RawTotalCPU >= prev.stats.RawTotalCPU {
			cpuDelta := float64(st.RawTotalCPU - prev.stats.RawTotalCPU)
			sysDelta := float64(st.RawSystemCPU - prev.stats.RawSystemCPU)
			online := float64(st.OnlineCPUs)
			if online == 0 {
				online = 1
			}
			st.CPUPercent = (cpuDelta / sysDelta) * online * 100.0
		}
		dt := now.Sub(prev.fetchedAt).Seconds()
		if dt > 0.05 {
			st.NetRxBps = counterRate(prev.stats.NetRxBytes, st.NetRxBytes, dt)
			st.NetTxBps = counterRate(prev.stats.NetTxBytes, st.NetTxBytes, dt)
			st.BlockReadBps = counterRate(prev.stats.BlockRead, st.BlockRead, dt)
			st.BlockWriteBps = counterRate(prev.stats.BlockWrite, st.BlockWrite, dt)
		}
	}
	m.cmStatsCacheMu.Lock()
	if m.cmStatsCache == nil {
		m.cmStatsCache = make(map[string]cachedCMStats)
	}
	m.cmStatsCache[cid] = cachedCMStats{stats: st, fetchedAt: now}
	m.cmStatsCacheMu.Unlock()
	return st, nil
}

// ListUserContainerStats returns lightweight live metrics for all user containers in one batch.
func (m *Manager) ListUserContainerStats(ctx context.Context) []CMContainerLiveStats {
	containers := m.ListUserContainers(ctx, false)
	out := make([]CMContainerLiveStats, len(containers))
	sem := make(chan struct{}, 32)
	var wg sync.WaitGroup
	for i, c := range containers {
		out[i] = CMContainerLiveStats{
			ID:              c.ID,
			Name:            c.Name,
			Project:         c.Project,
			Service:         c.Service,
			State:           c.State,
			EffectiveStatus: c.EffectiveStatus,
			Health:          c.Health,
			Restarting:      c.Restarting,
			RestartCount:    c.RestartCount,
			ExitCode:        c.ExitCode,
			HasHealthcheck:  c.HasHealthcheck,
			Running:         strings.EqualFold(c.State, "running"),
		}
		if !out[i].Running {
			continue
		}
		wg.Add(1)
		go func(idx int, cid string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st, err := m.getCachedContainerStats(ctx, cid)
			if err != nil {
				return
			}
			out[idx].CPUPercent = st.CPUPercent
			out[idx].MemoryUsed = st.MemoryBytes
			out[idx].MemoryLimit = st.MemoryLimit
			out[idx].MemoryPercent = st.MemoryPercent
			out[idx].NetRxBytes = st.NetRxBytes
			out[idx].NetTxBytes = st.NetTxBytes
			out[idx].NetRxBps = st.NetRxBps
			out[idx].NetTxBps = st.NetTxBps
			out[idx].BlockRead = st.BlockRead
			out[idx].BlockWrite = st.BlockWrite
			out[idx].BlockReadBps = st.BlockReadBps
			out[idx].BlockWriteBps = st.BlockWriteBps
			out[idx].PIDs = st.PIDs
		}(i, c.ID)
	}
	wg.Wait()
	return out
}

// EnsureUserContainerAccess verifies the container exists and is NOT scoped to App Center.
func (m *Manager) EnsureUserContainerAccess(ctx context.Context, cid string) error {
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	ins, err := m.engine.InspectContainer(ctx, cid)
	if err != nil {
		return os.ErrNotExist
	}
	if isAppScopedLabels(ins.Config.Labels) {
		return errors.New("forbidden: container belongs to App Center")
	}
	return nil
}

// InspectUserContainer returns full Docker container inspection for non-app containers.
func (m *Manager) InspectUserContainer(ctx context.Context, cid string) (docker.ContainerInspect, error) {
	if err := m.EnsureUserContainerAccess(ctx, cid); err != nil {
		return docker.ContainerInspect{}, err
	}
	return m.engine.InspectContainer(ctx, cid)
}

// UserContainerStats returns live stats and running process table.
func (m *Manager) UserContainerStats(ctx context.Context, cid string) (map[string]any, error) {
	if err := m.EnsureUserContainerAccess(ctx, cid); err != nil {
		return nil, err
	}
	st, err := m.getCachedContainerStats(ctx, cid)
	if err != nil {
		return nil, err
	}
	top, _ := m.engine.ContainerTop(ctx, cid)
	return map[string]any{
		"stats":     st,
		"processes": top,
	}, nil
}

// UserContainerLogs returns recent stdout/stderr logs for a user container.
func (m *Manager) UserContainerLogs(ctx context.Context, cid string, tail int, stdout, stderr, timestamps bool) (string, error) {
	if err := m.EnsureUserContainerAccess(ctx, cid); err != nil {
		return "", err
	}
	raw, err := m.engine.ContainerLogs(ctx, cid, tail, stdout, stderr, timestamps)
	if err != nil {
		return raw, err
	}
	return strings.ReplaceAll(stripANSI(raw), "\r", ""), nil
}

// RunUserContainerAction executes start/stop/kill/restart/remove on a user container.
func (m *Manager) RunUserContainerAction(ctx context.Context, cid, action, actor string) error {
	if err := m.EnsureUserContainerAccess(ctx, cid); err != nil {
		return err
	}
	contLabel := cid[:min(12, len(cid))]
	projName := ""
	if ins, ierr := m.engine.InspectContainer(ctx, cid); ierr == nil {
		if n := strings.TrimPrefix(strings.TrimSpace(ins.Name), "/"); n != "" {
			contLabel = n
		}
		p := strings.TrimSpace(ins.Config.Labels["puqnas.project"])
		if p == "" {
			p = strings.TrimSpace(ins.Config.Labels["com.docker.compose.project"])
		}
		if p != "" {
			m.cmMu.RLock()
			for _, pr := range m.cmProjects {
				if strings.EqualFold(pr.Name, p) || strings.EqualFold(composeProjectName(pr.Name), p) {
					p = pr.Name
					break
				}
			}
			m.cmMu.RUnlock()
			projName = p
		}
	}

	var err error
	switch action {
	case "start":
		if qerr := m.EnsureContainerQuotaVolumesMounted(ctx, cid); qerr != nil {
			m.appendCMLogScoped("ERROR", actor, projName, contLabel, "Container %s start blocked: %s", contLabel, qerr.Error())
			return qerr
		}
		err = m.engine.StartContainer(ctx, cid)
	case "stop":
		err = m.engine.StopContainer(ctx, cid, 15)
	case "kill":
		err = m.engine.KillContainer(ctx, cid)
	case "restart":
		if qerr := m.EnsureContainerQuotaVolumesMounted(ctx, cid); qerr != nil {
			m.appendCMLogScoped("ERROR", actor, projName, contLabel, "Container %s restart blocked: %s", contLabel, qerr.Error())
			return qerr
		}
		err = m.engine.RestartContainer(ctx, cid, 15)
	case "delete":
		err = m.engine.RemoveContainer(ctx, cid, true)
	default:
		return fmt.Errorf("unsupported container action %q", action)
	}
	if err != nil {
		m.appendCMLogScoped("ERROR", actor, projName, contLabel, "Container %s %s failed: %s", contLabel, action, sanitizeCMErrorSummary(err))
		return err
	}
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, projName, contLabel, "Container %s %s succeeded", contLabel, action)
	return nil
}

// ListUserImages returns Docker images excluding app-only images.
func (m *Manager) ListUserImages(ctx context.Context) []CMImageRow {
	return m.listUserImagesWithRows(ctx, nil, false)
}

func (m *Manager) listUserImagesWithRows(ctx context.Context, rows []docker.ContainerSummary, hasRows bool) []CMImageRow {
	if m.engine == nil {
		return []CMImageRow{}
	}
	imgs, err := m.engine.ListImages(ctx)
	if err != nil {
		return []CMImageRow{}
	}
	if !hasRows {
		rows, _ = m.engine.ListContainers(ctx, true, "")
	}
	usedImgIDs := make(map[string]bool)
	for _, c := range rows {
		usedImgIDs[c.ImageID] = true
	}

	out := make([]CMImageRow, 0, len(imgs))
	for _, im := range imgs {
		if isAppScopedLabels(im.Labels) || m.isKnownAppOnlyImage(im.RepoTags) {
			continue
		}
		repo := "<none>"
		tag := "<none>"
		if len(im.RepoTags) > 0 {
			r, t := splitImageTag(im.RepoTags[0])
			repo, tag = r, t
		}
		out = append(out, CMImageRow{
			ID:         im.ID,
			ShortID:    strings.TrimPrefix(im.ID, "sha256:")[:min(12, len(strings.TrimPrefix(im.ID, "sha256:")))],
			Repository: repo,
			Tag:        tag,
			RepoTags:   im.RepoTags,
			Size:       im.Size,
			Created:    im.Created,
			InUse:      usedImgIDs[im.ID] || im.Containers > 0,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Created > out[j].Created
	})
	return out
}

func splitImageTag(ref string) (string, string) {
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[:lastColon], ref[lastColon+1:]
	}
	return ref, "latest"
}

// PullUserImage pulls an image using the active registry credentials if configured.
func (m *Manager) PullUserImage(ctx context.Context, imageRef, actor string, onProgress func(docker.PullProgress)) error {
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	authB64 := m.activeRegistryAuthHeader()
	err := m.engine.PullImageWithAuthProgress(ctx, imageRef, authB64, onProgress)
	if err != nil {
		m.appendCMLog("ERROR", actor, "Image pull %s failed: %v", imageRef, err)
		return err
	}
	m.InvalidateCMCaches()
	m.appendCMLog("INFO", actor, "Pulled image %s", imageRef)
	return nil
}

// ImportUserImageTar loads a .tar/.tar.gz image archive into Docker.
func (m *Manager) ImportUserImageTar(ctx context.Context, data []byte, actor string) error {
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	if err := m.engine.LoadImageTar(ctx, data); err != nil {
		m.appendCMLog("ERROR", actor, "Image tar import failed: %v", err)
		return err
	}
	m.InvalidateCMCaches()
	m.appendCMLog("INFO", actor, "Imported Docker image archive (%d bytes)", len(data))
	return nil
}

// RemoveUserImage removes a non-app Docker image.
func (m *Manager) RemoveUserImage(ctx context.Context, idOrRef string, force bool, actor string) error {
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	imgs := m.ListUserImages(ctx)
	allowed := false
	for _, im := range imgs {
		if im.ID == idOrRef || im.ShortID == idOrRef || (im.Repository+":"+im.Tag) == idOrRef {
			allowed = true
			break
		}
	}
	if !allowed {
		return errors.New("image not found or protected by App Center")
	}
	if err := m.engine.RemoveImage(ctx, idOrRef, force); err != nil {
		return err
	}
	m.InvalidateCMCaches()
	m.appendCMLog("INFO", actor, "Removed image %s", idOrRef)
	return nil
}

// PruneUserImages removes dangling and unused user images without touching App Center or Compose-referenced images.
func (m *Manager) PruneUserImages(ctx context.Context, actor string) (docker.ImagePruneResult, error) {
	if m.engine == nil {
		return docker.ImagePruneResult{}, errors.New("Docker Engine is not available")
	}
	res, err := m.engine.PruneImages(ctx, true)
	if err != nil {
		return res, err
	}

	// Collect images referenced by registered Compose projects so we never prune them.
	m.ensureCMLoaded()
	m.cmMu.RLock()
	projs := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projs = append(projs, *p)
	}
	m.cmMu.RUnlock()

	referenced := make(map[string]bool)
	for _, p := range projs {
		raw, rErr := os.ReadFile(p.ComposeFile)
		if rErr != nil {
			continue
		}
		envRaw, _ := os.ReadFile(p.EnvFile)
		if vis, pErr := m.ParseComposeToVisual(ctx, p.Name, string(raw), string(envRaw)); pErr == nil {
			for _, svc := range vis.Services {
				if img := strings.TrimSpace(svc.Image); img != "" {
					referenced[img] = true
				}
			}
		}
	}

	for _, im := range m.ListUserImages(ctx) {
		if im.InUse {
			continue
		}
		keep := false
		for _, t := range im.RepoTags {
			if referenced[t] {
				keep = true
				break
			}
		}
		if keep {
			continue
		}
		if rErr := m.engine.RemoveImage(ctx, im.ID, false); rErr == nil {
			res.ImagesDeleted = append(res.ImagesDeleted, map[string]string{"Deleted": im.ShortID})
			if im.Size > 0 {
				res.SpaceReclaimed += uint64(im.Size)
			}
		}
	}

	m.InvalidateCMCaches()
	m.appendCMLog("INFO", actor, "Pruned unused user images (%d removed, reclaimed %d bytes)", len(res.ImagesDeleted), res.SpaceReclaimed)
	return res, nil
}

func (m *Manager) activeRegistryAuthHeader() string {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	defer m.cmMu.RUnlock()
	for _, r := range m.cmRegistries {
		if r.Active && r.Username != "" {
			raw, _ := json.Marshal(map[string]string{
				"username":      r.Username,
				"password":      r.Password,
				"serveraddress": r.URL,
			})
			return base64.StdEncoding.EncodeToString(raw)
		}
	}
	return ""
}

// ListRegistries returns configured registries with passwords masked.
func (m *Manager) ListRegistries() []CMRegistry {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	defer m.cmMu.RUnlock()
	out := make([]CMRegistry, len(m.cmRegistries))
	for i, r := range m.cmRegistries {
		cp := r
		if cp.Password != "" {
			cp.Password = "********"
		}
		out[i] = cp
	}
	return out
}

// SaveRegistry creates or updates a container registry entry.
func (m *Manager) SaveRegistry(reg CMRegistry, actor string) (CMRegistry, error) {
	m.ensureCMLoaded()
	reg.Name = strings.TrimSpace(reg.Name)
	reg.URL = strings.TrimSpace(reg.URL)
	if reg.Name == "" || reg.URL == "" {
		return CMRegistry{}, errors.New("registry name and URL are required")
	}
	if err := validateCMRegistryURL(reg.URL); err != nil {
		return CMRegistry{}, err
	}
	reg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.cmMu.Lock()
	if reg.ID == "" {
		reg.ID = randomCMID("reg")
		if reg.Active {
			for i := range m.cmRegistries {
				m.cmRegistries[i].Active = false
			}
		}
		m.cmRegistries = append(m.cmRegistries, reg)
	} else {
		found := false
		for i := range m.cmRegistries {
			if m.cmRegistries[i].ID == reg.ID {
				sameEndpoint := sameRegistryOrigin(m.cmRegistries[i].URL, reg.URL)
				if reg.Password == "" || reg.Password == "********" {
					if sameEndpoint {
						reg.Password = m.cmRegistries[i].Password
					} else {
						reg.Password = ""
					}
				}
				reg.BuiltIn = m.cmRegistries[i].BuiltIn
				if reg.Active {
					for j := range m.cmRegistries {
						m.cmRegistries[j].Active = false
					}
				}
				m.cmRegistries[i] = reg
				found = true
				break
			}
		}
		if !found {
			m.cmMu.Unlock()
			return CMRegistry{}, os.ErrNotExist
		}
	}
	m.cmMu.Unlock()
	m.saveCMRegistriesToVault()
	m.appendCMLog("INFO", actor, "Saved registry %s (%s)", reg.Name, reg.URL)
	if reg.Password != "" {
		reg.Password = "********"
	}
	return reg, nil
}

// DeleteRegistry deletes a non-builtin registry.
func (m *Manager) DeleteRegistry(id, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	var filtered []CMRegistry
	deleted := false
	for _, r := range m.cmRegistries {
		if r.ID == id {
			if r.BuiltIn {
				m.cmMu.Unlock()
				return errors.New("built-in Docker Hub registry cannot be deleted")
			}
			deleted = true
			continue
		}
		filtered = append(filtered, r)
	}
	if !deleted {
		m.cmMu.Unlock()
		return os.ErrNotExist
	}
	if len(filtered) > 0 {
		hasActive := false
		for _, r := range filtered {
			if r.Active {
				hasActive = true
				break
			}
		}
		if !hasActive {
			filtered[0].Active = true
		}
	}
	m.cmRegistries = filtered
	m.cmMu.Unlock()
	m.saveCMRegistriesToVault()
	m.appendCMLog("INFO", actor, "Deleted registry %s", id)
	return nil
}

// SetActiveRegistry marks one registry as active for UI searches and pulls.
func (m *Manager) SetActiveRegistry(id, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	found := false
	for i := range m.cmRegistries {
		if m.cmRegistries[i].ID == id {
			found = true
		}
		m.cmRegistries[i].Active = (m.cmRegistries[i].ID == id)
	}
	m.cmMu.Unlock()
	if !found {
		return os.ErrNotExist
	}
	m.saveCMRegistriesToVault()
	m.appendCMLog("INFO", actor, "Switched active registry to %s", id)
	return nil
}

// SearchRegistry queries Docker Hub search API for images matching q.
func (m *Manager) SearchRegistry(ctx context.Context, query string) ([]CMRegistrySearchItem, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	endpoint := "https://index.docker.io/v1/search?q=" + url.QueryEscape(q) + "&n=25"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 12 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		return nil, fmt.Errorf("registry search returned HTTP %d", res.StatusCode)
	}
	var parsed struct {
		Results []CMRegistrySearchItem `json:"results"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return parsed.Results, nil
}

// ListUserNetworks returns Docker networks hiding puqapp-* and app-scoped networks.
func (m *Manager) ListUserNetworks(ctx context.Context) ([]CMNetworkRow, error) {
	if m.engine == nil {
		return nil, errors.New("Docker Engine is not available")
	}
	nets, err := m.engine.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	containers := m.ListUserContainers(ctx, false)
	contByID := make(map[string]CMContainerRow, len(containers))
	contByNet := make(map[string][]CMContainerRow)
	for _, c := range containers {
		contByID[c.ID] = c
		for _, nname := range c.Networks {
			contByNet[nname] = append(contByNet[nname], c)
		}
	}

	out := make([]CMNetworkRow, 0, len(nets))
	for _, n := range nets {
		if isAppScopedNetwork(n.Name, n.Labels) {
			continue
		}
		var subnet, gw, ipr string
		if len(n.IPAM.Config) > 0 {
			subnet = n.IPAM.Config[0].Subnet
			gw = n.IPAM.Config[0].Gateway
			ipr = n.IPAM.Config[0].IPRange
		}
		seenCID := make(map[string]bool)
		cnames := make([]string, 0)
		attached := make([]CMNetworkContainerRef, 0)
		for cid, c := range n.Containers {
			seenCID[cid] = true
			cnames = append(cnames, c.Name)
			ref := CMNetworkContainerRef{
				ID:      cid,
				ShortID: cid[:min(12, len(cid))],
				Name:    c.Name,
				State:   "running",
			}
			if cr, ok := contByID[cid]; ok {
				ref.State = cr.State
				ref.ProjectID = cr.ProjectID
				ref.Project = cr.Project
			}
			attached = append(attached, ref)
		}
		for _, cr := range contByNet[n.Name] {
			if seenCID[cr.ID] {
				continue
			}
			seenCID[cr.ID] = true
			cnames = append(cnames, cr.Name)
			attached = append(attached, CMNetworkContainerRef{
				ID:        cr.ID,
				ShortID:   cr.ShortID,
				Name:      cr.Name,
				State:     cr.State,
				ProjectID: cr.ProjectID,
				Project:   cr.Project,
			})
		}
		sort.Strings(cnames)
		sort.Slice(attached, func(i, j int) bool {
			return attached[i].Name < attached[j].Name
		})
		masq := true
		if v, ok := n.Options["com.docker.network.bridge.enable_ip_masquerade"]; ok && v == "false" {
			masq = false
		}
		out = append(out, CMNetworkRow{
			ID:                 n.ID,
			ShortID:            n.ID[:min(12, len(n.ID))],
			Name:               n.Name,
			Driver:             n.Driver,
			Scope:              n.Scope,
			Internal:           n.Internal,
			EnableIPv6:         n.EnableIPv6,
			IPMasquerade:       masq,
			Subnet:             subnet,
			Gateway:            gw,
			IPRange:            ipr,
			Containers:         cnames,
			AttachedContainers: attached,
			System:             n.Name == "bridge" || n.Name == "host" || n.Name == "none",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// CreateUserNetworkRequest configures a new user Docker network.
type CreateUserNetworkRequest struct {
	Name              string `json:"name"`
	Driver            string `json:"driver"` // "bridge" | "macvlan" | "ipvlan"
	Subnet            string `json:"subnet,omitempty"`
	IPRange           string `json:"ip_range,omitempty"`
	Gateway           string `json:"gateway,omitempty"`
	EnableIPv6        bool   `json:"enable_ipv6"`
	Internal          bool   `json:"internal"`
	DisableMasquerade bool   `json:"disable_masquerade"`
	ParentInterface   string `json:"parent_interface,omitempty"`
}

// CreateUserNetwork creates a Docker network with puqnas.scope=user label.
func (m *Manager) CreateUserNetwork(ctx context.Context, req CreateUserNetworkRequest, actor string) (string, error) {
	if m.engine == nil {
		return "", errors.New("Docker Engine is not available")
	}
	name := strings.TrimSpace(req.Name)
	if !isValidCMNetworkName(name) || strings.HasPrefix(name, "puqapp-") {
		return "", errors.New("invalid network name")
	}
	switch strings.ToLower(name) {
	case "bridge", "host", "none", "ingress":
		return "", errors.New("reserved network name cannot be used")
	}
	driver := strings.TrimSpace(req.Driver)
	if driver == "" {
		driver = "bridge"
	}
	opts := make(map[string]string)
	if driver == "bridge" && req.DisableMasquerade {
		opts["com.docker.network.bridge.enable_ip_masquerade"] = "false"
	}
	if (driver == "macvlan" || driver == "ipvlan") && strings.TrimSpace(req.ParentInterface) != "" {
		opts["parent"] = strings.TrimSpace(req.ParentInterface)
	}
	var ipam *docker.NetworkIPAM
	if strings.TrimSpace(req.Subnet) != "" {
		if _, err := netip.ParsePrefix(strings.TrimSpace(req.Subnet)); err != nil {
			return "", fmt.Errorf("invalid subnet CIDR %q", req.Subnet)
		}
		if gw := strings.TrimSpace(req.Gateway); gw != "" {
			if _, err := netip.ParseAddr(gw); err != nil {
				return "", fmt.Errorf("invalid gateway IP %q", req.Gateway)
			}
		}
		ipam = &docker.NetworkIPAM{
			Driver: "default",
			Config: []docker.NetworkIPAMConfig{{
				Subnet:  strings.TrimSpace(req.Subnet),
				IPRange: strings.TrimSpace(req.IPRange),
				Gateway: strings.TrimSpace(req.Gateway),
			}},
		}
	}
	id, err := m.engine.CreateNetwork(ctx, docker.NetworkCreateRequest{
		Name:       name,
		Driver:     driver,
		Internal:   req.Internal,
		EnableIPv6: req.EnableIPv6,
		Attachable: true,
		Options:    opts,
		Labels:     map[string]string{"puqnas.scope": "user"},
		IPAM:       ipam,
	})
	if err != nil {
		return "", err
	}
	m.appendCMLog("INFO", actor, "Created Docker network %s (%s)", name, driver)
	return id, nil
}

// DeleteUserNetwork deletes a user Docker network (protecting system & puqapp-* networks).
func (m *Manager) DeleteUserNetwork(ctx context.Context, idOrName, actor string) error {
	if m.engine == nil {
		return errors.New("Docker Engine is not available")
	}
	netInfo, err := m.engine.InspectNetwork(ctx, idOrName)
	if err != nil {
		return os.ErrNotExist
	}
	if isAppScopedNetwork(netInfo.Name, netInfo.Labels) {
		return errors.New("forbidden: network belongs to App Center")
	}
	if netInfo.Name == "bridge" || netInfo.Name == "host" || netInfo.Name == "none" {
		return errors.New("default Docker networks cannot be deleted")
	}
	if err := m.engine.RemoveNetwork(ctx, netInfo.ID); err != nil {
		return err
	}
	m.appendCMLog("INFO", actor, "Deleted Docker network %s", netInfo.Name)
	return nil
}

// ListCMLogs returns Container Manager audit events.
func (m *Manager) ListCMLogs() []CMLogEntry {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	if len(m.cmLogs) == 0 {
		m.cmMu.RUnlock()
		return []CMLogEntry{}
	}
	defer m.cmMu.RUnlock()
	return append([]CMLogEntry(nil), m.cmLogs...)
}

// ClearCMLogs clears Container Manager audit events.
func (m *Manager) ClearCMLogs(actor string) {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	m.cmLogs = nil
	m.cmMu.Unlock()
	m.saveCMLogsToVault()
	m.appendCMLog("INFO", actor, "Cleared Container Manager logs")
}

// GetCMSettings returns global Container Manager defaults.
func (m *Manager) GetCMSettings() CMSettings {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	defer m.cmMu.RUnlock()
	return m.cmSettings
}

// UpdateCMSettings updates global Container Manager defaults.
func (m *Manager) UpdateCMSettings(st CMSettings, actor string) CMSettings {
	m.ensureCMLoaded()
	if strings.TrimSpace(st.DefaultLogDriver) == "" {
		st.DefaultLogDriver = "json-file"
	}
	if strings.TrimSpace(st.DefaultLogMaxSize) == "" {
		st.DefaultLogMaxSize = "50m"
	}
	if strings.TrimSpace(st.DefaultLogMaxFile) == "" {
		st.DefaultLogMaxFile = "3"
	}
	if st.WarnThresholdPct <= 0 {
		st.WarnThresholdPct = 85
	}
	if st.CritThresholdPct <= 0 {
		st.CritThresholdPct = 95
	}
	m.cmMu.Lock()
	m.cmSettings = st
	m.cmMu.Unlock()
	m.saveCMSettingsToVault()
	m.appendCMLog("INFO", actor, "Updated Container Manager global settings")
	return st
}

// StopAllUserProjects stops all user Compose stacks before storage quiesce.
func (m *Manager) StopAllUserProjects(ctx context.Context) {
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

	const workers = 4
	ch := make(chan CMProject, len(projs))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range ch {
				if _, err := os.Stat(p.ComposeFile); err == nil {
					_ = m.engine.ComposeStop(ctx, composeProjectName(p.Name), p.ComposeFile)
				}
			}
		}()
	}
	for _, p := range projs {
		ch <- p
	}
	close(ch)
	wg.Wait()
}

func validateVisualDevices(model CMVisualModel) error {
	for _, svc := range model.Services {
		for _, dev := range svc.Devices {
			parts := strings.Split(dev, ":")
			hostPath := strings.TrimSpace(parts[0])
			if hostPath == "" {
				continue
			}
			if err := ValidateUserDevicePath(hostPath, false); err != nil {
				return fmt.Errorf("service %s device %q: %w", svc.Name, hostPath, err)
			}
		}
	}
	return nil
}

func validateComposeSecurityPolicy(model CMVisualModel) error {
	dangerousCaps := map[string]bool{
		"SYS_ADMIN": true, "SYS_MODULE": true, "SYS_RAWIO": true, "SYS_PTRACE": true,
		"SYS_BOOT": true, "MAC_ADMIN": true, "MAC_OVERRIDE": true, "DAC_READ_SEARCH": true, "ALL": true,
	}
	for _, svc := range model.Services {
		if svc.Privileged {
			return fmt.Errorf("service %s: privileged mode is forbidden in Container Manager", svc.Name)
		}
		for _, ns := range []struct{ kind, val string }{{"pid", svc.PidMode}, {"ipc", svc.IpcMode}} {
			if strings.EqualFold(strings.TrimSpace(ns.val), "host") {
				return fmt.Errorf("service %s: %s: host namespace is forbidden in Container Manager", svc.Name, ns.kind)
			}
		}
		for _, capName := range svc.CapAdd {
			normCap := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(capName)), "CAP_")
			if dangerousCaps[normCap] {
				return fmt.Errorf("service %s: capability %s is forbidden in Container Manager", svc.Name, capName)
			}
		}
		for _, mnt := range svc.Volumes {
			src := strings.TrimSpace(mnt.Source)
			if src == "" {
				continue
			}
			isBind := strings.EqualFold(strings.TrimSpace(mnt.Type), "bind") ||
				strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".") ||
				strings.HasPrefix(src, "~") || strings.Contains(src, "/")
			if !isBind {
				continue
			}
			if strings.Contains(src, "..") {
				return fmt.Errorf("service %s volume %q: path traversal is not allowed", svc.Name, src)
			}
			clean := filepath.Clean(src)
			low := strings.ToLower(clean)
			if strings.Contains(low, "docker.sock") {
				return fmt.Errorf("service %s volume %q: mounting docker.sock is forbidden", svc.Name, src)
			}
			if (clean == "/etc/localtime" || clean == "/usr/share/zoneinfo") && mnt.ReadOnly {
				continue
			}
			if strings.HasPrefix(clean, "/mnt/puq-docker-vdisks/") {
				if resolved, err := filepath.EvalSymlinks(clean); err == nil {
					if !strings.HasPrefix(resolved, "/mnt/puq-docker-vdisks/") {
						return fmt.Errorf("service %s volume %q: symlink escapes allowed storage", svc.Name, src)
					}
				}
				continue
			}
			if _, err := ValidateUserProjectPath(clean); err != nil {
				return fmt.Errorf("service %s volume %q: %w", svc.Name, src, err)
			}
			if resolved, err := filepath.EvalSymlinks(clean); err == nil {
				if _, rErr := ValidateUserProjectPath(resolved); rErr != nil {
					return fmt.Errorf("service %s volume %q: symlink escapes allowed storage", svc.Name, src)
				}
			}
		}
	}
	return nil
}

// Helper for parsing integer strings safely.
func parseIntOrZero(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}

// unused helper placeholder to keep storage import cleanly used if needed
var _ = storage.RoleDockerEngine

var cmNetNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func isValidCMNetworkName(name string) bool {
	return cmNetNameRe.MatchString(name)
}

func validateCMRegistryURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid registry URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("registry URL must use https://")
	}
	if u.User != nil {
		return errors.New("registry URL must not embed credentials")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return errors.New("registry URL hostname is required")
	}
	lowHost := strings.ToLower(host)
	if lowHost == "localhost" || strings.HasSuffix(lowHost, ".localhost") || strings.HasSuffix(lowHost, ".local") {
		return fmt.Errorf("registry host %q is not allowed", host)
	}
	if p := u.Port(); p != "" {
		portNum, perr := strconv.Atoi(p)
		if perr != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("invalid registry port %q", p)
		}
	}
	checkIP := func(ip netip.Addr) error {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return fmt.Errorf("registry IP %s is not allowed", ip.String())
		}
		return nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return checkIP(addr)
	}
	if ips, err := net.LookupIP(host); err == nil {
		for _, ip := range ips {
			if addr, ok := netip.AddrFromSlice(ip); ok {
				if err := checkIP(addr); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func sameRegistryOrigin(a, b string) bool {
	ua, ea := url.Parse(strings.TrimSpace(a))
	ub, eb := url.Parse(strings.TrimSpace(b))
	if ea != nil || eb != nil {
		return false
	}
	portOf := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		portOf(ua) == portOf(ub)
}
