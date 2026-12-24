// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	cmImportMaxArchiveBytes = 16 << 20
	cmImportMaxFileBytes    = 2 << 20
	cmImportMaxTotalBytes   = 8 << 20
	cmImportMaxEntries      = 2000
	cmMigrationVaultFile    = "cm-service-migration.json"
)

var cmComposeFilenameOrder = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}

var cmComposeTopNameRe = regexp.MustCompile(`(?m)^name:\s*([^\r\n#]+)`)

type cmImportSource struct {
	Source       string // "files" | "archive" | "nas" | "paste"
	ComposeFile  string
	ComposeYAML  string
	EnvText      string
	HasEnv       bool
	DetectedName string
	Warnings     []string
}

// InspectProjectImport reads an import source, normalizes service names, and validates the project
// without creating anything. It returns the preview data used by the Import Project dialog.
func (m *Manager) InspectProjectImport(ctx context.Context, req CMImportRequest) (CMImportPreview, error) {
	src, err := m.resolveProjectImportSource(req)
	if err != nil {
		return CMImportPreview{}, err
	}
	name := sanitizeCMName(req.Name)
	if name == "" {
		name = sanitizeCMName(src.DetectedName)
	}
	if name == "" {
		name = "project"
	}
	normalizedYAML, _, err := NormalizeComposeYAMLServiceNames(name, src.ComposeYAML)
	if err != nil {
		return CMImportPreview{}, err
	}
	visual, err := m.ValidateComposeYAML(ctx, name, normalizedYAML, src.EnvText)
	if err != nil {
		return CMImportPreview{}, err
	}
	if len(visual.Services) == 0 {
		return CMImportPreview{}, errors.New("compose.yaml must define at least one service under services:")
	}
	return CMImportPreview{
		Source:       src.Source,
		DetectedName: name,
		ComposeFile:  src.ComposeFile,
		ComposeYAML:  normalizedYAML,
		EnvText:      src.EnvText,
		HasEnv:       src.HasEnv || strings.TrimSpace(src.EnvText) != "",
		Visual:       visual,
		Warnings:     src.Warnings,
	}, nil
}

// ImportUserProject creates a Compose project from a file, archive, paste, or NAS folder source.
func (m *Manager) ImportUserProject(ctx context.Context, req CMImportRequest, actor string) (CMProjectDetail, error) {
	src, err := m.resolveProjectImportSource(req)
	if err != nil {
		return CMProjectDetail{}, err
	}
	name := sanitizeCMName(req.Name)
	if name == "" {
		name = sanitizeCMName(src.DetectedName)
	}
	if name == "" {
		return CMProjectDetail{}, errors.New("project name is required")
	}
	normalizedYAML, _, err := NormalizeComposeYAMLServiceNames(name, src.ComposeYAML)
	if err != nil {
		return CMProjectDetail{}, err
	}
	visual, err := m.ValidateComposeYAML(ctx, name, normalizedYAML, src.EnvText)
	if err != nil {
		return CMProjectDetail{}, err
	}
	if len(visual.Services) == 0 {
		return CMProjectDetail{}, errors.New("compose.yaml must define at least one service under services:")
	}

	createReq := CreateUserProjectRequest{
		Name:           name,
		ComposeYAML:    normalizedYAML,
		EnvText:        src.EnvText,
		PathMode:       strings.TrimSpace(req.PathMode),
		CustomPath:     strings.TrimSpace(req.CustomPath),
		AutoCreateDirs: req.AutoCreateDirs,
		StartNow:       req.StartNow,
	}
	if createReq.PathMode == "" {
		if createReq.CustomPath != "" {
			createReq.PathMode = "share"
		} else {
			createReq.PathMode = "default"
		}
	}
	if createReq.PathMode == "existing" && createReq.CustomPath == "" {
		createReq.CustomPath = strings.TrimSpace(req.SourcePath)
	}
	detail, err := m.CreateUserProject(ctx, createReq, actor)
	if err != nil {
		return CMProjectDetail{}, err
	}
	m.appendCMLogScoped("INFO", actor, detail.Project.Name, "", "Imported project %s from %s (%d services)", detail.Project.Name, src.Source, len(visual.Services))
	return detail, nil
}

func (m *Manager) resolveProjectImportSource(req CMImportRequest) (cmImportSource, error) {
	if len(req.ArchiveData) > 0 {
		if len(req.ArchiveData) > cmImportMaxArchiveBytes {
			return cmImportSource{}, fmt.Errorf("archive is too large (max %d MB)", cmImportMaxArchiveBytes>>20)
		}
		composeFile, composeYAML, envText, err := extractComposeFromArchive(req.ArchiveName, req.ArchiveData)
		if err != nil {
			return cmImportSource{}, err
		}
		return cmImportSource{
			Source:       "archive",
			ComposeFile:  composeFile,
			ComposeYAML:  composeYAML,
			EnvText:      envText,
			HasEnv:       strings.TrimSpace(envText) != "",
			DetectedName: archiveBaseName(req.ArchiveName),
		}, nil
	}
	if strings.TrimSpace(req.SourcePath) != "" {
		return readProjectImportFromNASPath(req.SourcePath)
	}
	if strings.TrimSpace(req.ComposeYAML) != "" {
		return cmImportSource{
			Source:       "paste",
			ComposeFile:  "compose.yaml",
			ComposeYAML:  req.ComposeYAML,
			EnvText:      req.EnvText,
			HasEnv:       strings.TrimSpace(req.EnvText) != "",
			DetectedName: parseComposeTopLevelName(req.ComposeYAML),
		}, nil
	}
	return cmImportSource{}, errors.New("provide a compose.yaml file, an archive, a NAS folder, or paste the YAML content")
}

func readProjectImportFromNASPath(rawPath string) (cmImportSource, error) {
	clean, err := ValidateUserProjectPath(rawPath)
	if err != nil {
		return cmImportSource{}, err
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return cmImportSource{}, fmt.Errorf("NAS folder %s does not exist or is not a directory", clean)
	}
	composeFile, composePath := "", ""
	for _, name := range cmComposeFilenameOrder {
		candidate := filepath.Join(clean, name)
		fi, serr := os.Lstat(candidate)
		if serr != nil || !fi.Mode().IsRegular() {
			continue
		}
		composeFile = name
		composePath = candidate
		break
	}
	if composePath == "" {
		return cmImportSource{}, fmt.Errorf("no compose.yaml or docker-compose.yml found in %s", clean)
	}
	yamlBytes, err := readLimitedRegularFile(composePath, cmImportMaxFileBytes)
	if err != nil {
		return cmImportSource{}, err
	}
	envText := ""
	envPath := filepath.Join(clean, ".env")
	if fi, serr := os.Lstat(envPath); serr == nil && fi.Mode().IsRegular() {
		if raw, rerr := readLimitedRegularFile(envPath, cmImportMaxFileBytes); rerr == nil {
			envText = string(raw)
		}
	}
	return cmImportSource{
		Source:       "nas",
		ComposeFile:  composeFile,
		ComposeYAML:  string(yamlBytes),
		EnvText:      envText,
		HasEnv:       strings.TrimSpace(envText) != "",
		DetectedName: filepath.Base(clean),
	}, nil
}

func readLimitedRegularFile(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds the maximum size of %d MB", filepath.Base(p), limit>>20)
	}
	return data, nil
}

func archiveBaseName(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	low := strings.ToLower(base)
	for _, suffix := range []string{".tar.gz", ".tar.bz2", ".tgz", ".tar", ".zip"} {
		if strings.HasSuffix(low, suffix) {
			base = base[:len(base)-len(suffix)]
			break
		}
	}
	return base
}

func parseComposeTopLevelName(raw string) string {
	// Only look before the services: block so nested compose files do not leak names.
	if idx := strings.Index(raw, "\nservices:"); idx >= 0 {
		raw = raw[:idx]
	}
	if strings.HasPrefix(strings.TrimSpace(raw), "services:") {
		return ""
	}
	m := cmComposeTopNameRe.FindStringSubmatch(raw)
	if len(m) != 2 {
		return ""
	}
	val := strings.TrimSpace(unquoteYAML(strings.TrimSpace(m[1])))
	return val
}

// extractComposeFromArchive safely extracts compose.yaml/.env from .tar, .tar.gz/.tgz, or .zip data.
func extractComposeFromArchive(filename string, data []byte) (composeFile, composeYAML, envText string, err error) {
	if len(data) == 0 {
		return "", "", "", errors.New("archive is empty")
	}
	low := strings.ToLower(strings.TrimSpace(filename))
	isZip := strings.HasSuffix(low, ".zip") || (len(data) >= 4 && bytes.HasPrefix(data, []byte("PK\x03\x04")))
	isGzip := strings.HasSuffix(low, ".gz") || strings.HasSuffix(low, ".tgz") || (len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b)

	collected := make(map[string][]byte)
	total := int64(0)
	entries := 0

	addAllowed := func(cleanPath string, size int64, r io.Reader) error {
		base := strings.ToLower(path.Base(cleanPath))
		if !isAllowedImportArchiveFile(base) {
			return nil
		}
		if size > cmImportMaxFileBytes {
			return fmt.Errorf("archive entry %s exceeds the maximum size of %d MB", cleanPath, cmImportMaxFileBytes>>20)
		}
		limit := int64(cmImportMaxFileBytes)
		if remaining := cmImportMaxTotalBytes - total; remaining < limit {
			limit = remaining
		}
		if limit <= 0 {
			return errors.New("archive content exceeds the maximum allowed size")
		}
		buf, rerr := io.ReadAll(io.LimitReader(r, limit+1))
		if rerr != nil {
			return fmt.Errorf("read archive entry %s: %w", cleanPath, rerr)
		}
		if int64(len(buf)) > cmImportMaxFileBytes {
			return fmt.Errorf("archive entry %s exceeds the maximum size of %d MB", cleanPath, cmImportMaxFileBytes>>20)
		}
		if int64(len(buf)) > limit {
			return errors.New("archive content exceeds the maximum allowed size")
		}
		total += int64(len(buf))
		if _, dup := collected[base]; dup {
			return fmt.Errorf("archive contains duplicate %s entries", base)
		}
		collected[base] = buf
		return nil
	}

	if isZip {
		zr, zerr := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if zerr != nil {
			return "", "", "", fmt.Errorf("invalid zip archive: %w", zerr)
		}
		for _, f := range zr.File {
			entries++
			if entries > cmImportMaxEntries {
				return "", "", "", errors.New("archive contains too many entries")
			}
			cleanPath, perr := cleanArchiveEntryPath(f.Name)
			if perr != nil {
				return "", "", "", perr
			}
			if cleanPath == "" {
				continue
			}
			mode := f.Mode()
			if mode&os.ModeSymlink != 0 {
				return "", "", "", fmt.Errorf("archive contains a symlink (%s); symlinks are not allowed", f.Name)
			}
			if f.FileInfo().IsDir() {
				continue
			}
			if !mode.IsRegular() {
				return "", "", "", fmt.Errorf("archive entry %s is not a regular file", f.Name)
			}
			base := strings.ToLower(path.Base(cleanPath))
			if !isAllowedImportArchiveFile(base) {
				continue
			}
			if archiveEntryDepth(cleanPath) > 2 {
				continue
			}
			rc, oerr := f.Open()
			if oerr != nil {
				return "", "", "", fmt.Errorf("open archive entry %s: %w", f.Name, oerr)
			}
			aerr := addAllowed(cleanPath, int64(f.UncompressedSize64), rc)
			_ = rc.Close()
			if aerr != nil {
				return "", "", "", aerr
			}
		}
	} else {
		var r io.Reader = bytes.NewReader(data)
		var gz *gzip.Reader
		if isGzip {
			var gerr error
			gz, gerr = gzip.NewReader(bytes.NewReader(data))
			if gerr != nil {
				return "", "", "", fmt.Errorf("invalid gzip archive: %w", gerr)
			}
			defer gz.Close()
			r = gz
		}
		tr := tar.NewReader(r)
		for {
			hdr, terr := tr.Next()
			if terr == io.EOF {
				break
			}
			if terr != nil {
				return "", "", "", fmt.Errorf("invalid tar archive: %w", terr)
			}
			entries++
			if entries > cmImportMaxEntries {
				return "", "", "", errors.New("archive contains too many entries")
			}
			cleanPath, perr := cleanArchiveEntryPath(hdr.Name)
			if perr != nil {
				return "", "", "", perr
			}
			if cleanPath == "" {
				continue
			}
			switch hdr.Typeflag {
			case tar.TypeDir, tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
				continue
			case tar.TypeSymlink, tar.TypeLink:
				return "", "", "", fmt.Errorf("archive contains a link (%s); symlinks and hard links are not allowed", hdr.Name)
			case tar.TypeReg, tar.TypeRegA:
				// allowed
			default:
				return "", "", "", fmt.Errorf("archive entry %s is not a regular file", hdr.Name)
			}
			base := strings.ToLower(path.Base(cleanPath))
			if !isAllowedImportArchiveFile(base) {
				continue
			}
			if archiveEntryDepth(cleanPath) > 2 {
				continue
			}
			if aerr := addAllowed(cleanPath, hdr.Size, tr); aerr != nil {
				return "", "", "", aerr
			}
		}
	}

	for _, name := range cmComposeFilenameOrder {
		if raw, ok := collected[name]; ok {
			composeFile = name
			composeYAML = string(raw)
			break
		}
	}
	if composeFile == "" {
		return "", "", "", errors.New("archive does not contain compose.yaml or docker-compose.yml")
	}
	// Record which base file provided the composition; duplicate names are rejected during collection.
	if raw, ok := collected[".env"]; ok {
		envText = string(raw)
	}
	return composeFile, composeYAML, envText, nil
}

func isAllowedImportArchiveFile(base string) bool {
	if base == ".env" {
		return true
	}
	for _, n := range cmComposeFilenameOrder {
		if base == n {
			return true
		}
	}
	return false
}

func archiveEntryDepth(cleanPath string) int {
	return strings.Count(cleanPath, "/") + 1
}

func cleanArchiveEntryPath(name string) (string, error) {
	raw := strings.TrimSpace(name)
	if raw == "" {
		return "", nil
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("archive entry uses an unsupported path separator: %s", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("archive entry has an absolute path: %s", raw)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("archive entry has an absolute path: %s", raw)
	}
	parts := strings.Split(raw, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("archive entry path traversal is not allowed: %s", raw)
		}
		out = append(out, p)
	}
	return strings.Join(out, "/"), nil
}

// saveCMMigrationToVault persists the one-time service-name migration state.
func (m *Manager) saveCMMigrationToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMigrateMu.Lock()
	st := m.cmMigrateState
	m.cmMigrateMu.Unlock()
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmMigrationVaultFile, append(raw, '\n'))
}

// GetCMServiceMigrationStatus returns the current service-name migration snapshot.
func (m *Manager) GetCMServiceMigrationStatus() CMServiceMigrationStatus {
	m.ensureCMLoaded()
	m.cmMigrateMu.Lock()
	defer m.cmMigrateMu.Unlock()
	st := m.cmMigrateState
	if st.Errors == nil {
		st.Errors = []CMServiceMigrationError{}
	}
	st.Errors = append([]CMServiceMigrationError(nil), st.Errors...)
	return st
}

// maybeAutoMigrate kicks off the one-time service-name migration in the background.
func (m *Manager) maybeAutoMigrate() {
	m.ensureCMLoaded()
	if m.engine == nil || m.daemon == nil {
		return
	}
	if m.daemon.Status(context.Background()).State != "running" {
		return
	}
	m.cmMigrateMu.Lock()
	if m.cmMigrateBusy {
		m.cmMigrateMu.Unlock()
		return
	}
	st := m.cmMigrateState.Status
	if st == "completed" || st == "failed" || st == "running" {
		m.cmMigrateMu.Unlock()
		return
	}
	m.cmMigrateMu.Unlock()
	if _, err := m.StartServiceMigration("system"); err != nil {
		m.appendCMLogScoped("INFO", "system", "", "", "Service-name migration not started: %v", err)
	}
}

// StartServiceMigration begins the service-name migration asynchronously and returns its state.
func (m *Manager) StartServiceMigration(actor string) (CMServiceMigrationStatus, error) {
	m.ensureCMLoaded()
	if m.engine == nil {
		return m.GetCMServiceMigrationStatus(), errors.New("Docker Engine is not available")
	}
	m.cmMigrateMu.Lock()
	if m.cmMigrateBusy {
		m.cmMigrateMu.Unlock()
		return m.GetCMServiceMigrationStatus(), errors.New("service-name migration is already running")
	}
	m.cmMigrateBusy = true
	m.cmMigrateState = CMServiceMigrationStatus{
		Status:    "running",
		Errors:    []CMServiceMigrationError{},
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.cmMigrateMu.Unlock()
	go func() {
		_, _ = m.runServiceMigrationWork(context.Background(), actor)
	}()
	return m.GetCMServiceMigrationStatus(), nil
}

// RunServiceMigration renames legacy Compose services to <project>_<service> for every project.
// It is idempotent: projects already using the prefix are left untouched. Running projects are
// recreated with the new service names; stopped projects only get their compose.yaml rewritten.
func (m *Manager) RunServiceMigration(ctx context.Context, actor string, force bool) (CMServiceMigrationStatus, error) {
	m.ensureCMLoaded()
	if m.engine == nil {
		return m.GetCMServiceMigrationStatus(), errors.New("Docker Engine is not available")
	}
	m.cmMigrateMu.Lock()
	if m.cmMigrateBusy {
		m.cmMigrateMu.Unlock()
		return m.GetCMServiceMigrationStatus(), errors.New("service-name migration is already running")
	}
	if !force && (m.cmMigrateState.Status == "completed" || m.cmMigrateState.Status == "failed") {
		m.cmMigrateMu.Unlock()
		return m.GetCMServiceMigrationStatus(), nil
	}
	m.cmMigrateBusy = true
	m.cmMigrateState = CMServiceMigrationStatus{
		Status:    "running",
		Errors:    []CMServiceMigrationError{},
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.cmMigrateMu.Unlock()
	return m.runServiceMigrationWork(ctx, actor)
}

func (m *Manager) runServiceMigrationWork(ctx context.Context, actor string) (CMServiceMigrationStatus, error) {
	defer func() {
		m.cmMigrateMu.Lock()
		m.cmMigrateBusy = false
		m.cmMigrateMu.Unlock()
	}()

	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	m.cmMigrateMu.Lock()
	started := m.cmMigrateState.StartedAt
	if started == "" {
		started = time.Now().UTC().Format(time.RFC3339)
		m.cmMigrateState.StartedAt = started
	}
	m.cmMigrateMu.Unlock()

	m.cmMu.RLock()
	projects := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projects = append(projects, *p)
	}
	m.cmMu.RUnlock()
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })

	migratedProjects := 0
	migratedServices := 0
	migrateErrors := make([]CMServiceMigrationError, 0)

	for _, proj := range projects {
		raw, rerr := os.ReadFile(proj.ComposeFile)
		if rerr != nil {
			migrateErrors = append(migrateErrors, CMServiceMigrationError{
				ProjectID: proj.ID, ProjectName: proj.Name, Error: fmt.Sprintf("read compose file: %v", rerr),
			})
			continue
		}
		normalized, mapping, nerr := NormalizeComposeYAMLServiceNames(proj.Name, string(raw))
		if nerr != nil {
			migrateErrors = append(migrateErrors, CMServiceMigrationError{
				ProjectID: proj.ID, ProjectName: proj.Name, Error: nerr.Error(),
			})
			m.appendCMLogScoped("ERROR", actor, proj.Name, "", "Service-name migration failed for %s: %s", proj.Name, nerr.Error())
			continue
		}
		changedCount := 0
		var renamed []string
		for oldName, newName := range mapping {
			if oldName != newName {
				changedCount++
				renamed = append(renamed, oldName+" -> "+newName)
			}
		}
		if changedCount == 0 && normalized == string(raw) {
			continue
		}
		sort.Strings(renamed)

		slug := composeProjectName(proj.Name)
		hadRunning := m.projectHasRunningContainers(ctx, slug)
		backupPath := proj.ComposeFile + ".pre-service-prefix.bak"
		mode := os.FileMode(0o644)
		if fi, serr := os.Stat(proj.ComposeFile); serr == nil {
			mode = fi.Mode().Perm()
		}
		if werr := os.WriteFile(backupPath, raw, mode); werr != nil {
			migrateErrors = append(migrateErrors, CMServiceMigrationError{
				ProjectID: proj.ID, ProjectName: proj.Name, Error: fmt.Sprintf("write backup: %v", werr),
			})
			continue
		}
		if werr := os.WriteFile(proj.ComposeFile, []byte(normalized), mode); werr != nil {
			migrateErrors = append(migrateErrors, CMServiceMigrationError{
				ProjectID: proj.ID, ProjectName: proj.Name, Error: fmt.Sprintf("write compose.yaml: %v", werr),
			})
			continue
		}

		recreateErr := error(nil)
		if hadRunning {
			recreateErr = m.engine.ComposeStream(ctx, slug, proj.ComposeFile, proj.EnvFile, nil, nil,
				"up", "-d", "--remove-orphans", "--pull=missing")
			if recreateErr != nil {
				// Restore the previous compose.yaml so a retry can redo the migration safely.
				_ = os.WriteFile(proj.ComposeFile, raw, mode)
			}
		}
		if recreateErr != nil {
			migrateErrors = append(migrateErrors, CMServiceMigrationError{
				ProjectID: proj.ID, ProjectName: proj.Name, Error: fmt.Sprintf("recreate containers: %v", recreateErr),
			})
			m.appendCMLogScoped("ERROR", actor, proj.Name, "", "Service-name migration failed for %s: recreate containers: %v", proj.Name, recreateErr)
			continue
		}

		migratedProjects++
		migratedServices += changedCount
		m.cmMu.Lock()
		if cur, exists := m.cmProjects[proj.ID]; exists {
			cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if strings.HasPrefix(cur.LastError, "Service migration failed") {
				cur.LastError = ""
			}
		}
		m.cmMu.Unlock()
		m.appendCMLogScoped("INFO", actor, proj.Name, "", "Migrated project %s service names (%d service(s): %s); backup: %s; recreated=%v",
			proj.Name, changedCount, strings.Join(renamed, ", "), filepath.Base(backupPath), hadRunning)
	}
	m.saveCMProjectsToVault()

	m.cmMigrateMu.Lock()
	status := "completed"
	if len(migrateErrors) > 0 {
		status = "failed"
	}
	m.cmMigrateState = CMServiceMigrationStatus{
		Status:           status,
		MigratedProjects: migratedProjects,
		MigratedServices: migratedServices,
		Errors:           migrateErrors,
		StartedAt:        started,
		FinishedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	st := m.cmMigrateState
	m.cmMigrateMu.Unlock()
	m.saveCMMigrationToVault()
	m.appendCMLogScoped("INFO", actor, "", "", "Service-name migration finished (%s): projects=%d services=%d errors=%d",
		status, migratedProjects, migratedServices, len(migrateErrors))
	return st, nil
}

func (m *Manager) projectHasRunningContainers(ctx context.Context, composeProject string) bool {
	if m.engine == nil {
		return false
	}
	rows, err := m.engine.ListContainers(ctx, true, "")
	if err != nil {
		return false
	}
	for _, c := range rows {
		if isAppScopedLabels(c.Labels) {
			continue
		}
		cp := c.Labels["com.docker.compose.project"]
		if cp == "" {
			cp = c.Labels["puqnas.project"]
		}
		if !strings.EqualFold(cp, composeProject) {
			continue
		}
		if strings.EqualFold(c.State, "running") {
			return true
		}
	}
	return false
}
