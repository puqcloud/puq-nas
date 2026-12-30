// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

// CMBrowseRoot represents a browsable NAS directory root for Container Manager.
type CMBrowseRoot struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	VolumeID   string `json:"volume_id"`
	VolumeName string `json:"volume_name"`
	MountPath  string `json:"mount_path"`
	RealPath   string `json:"real_path"`
	Kind       string `json:"kind"` // "docker_user" | "shared_folder" | "user_home"
	FreeBytes  uint64 `json:"free_bytes"`
}

// CMBrowseEntry represents a file or subdirectory in the Container Manager host browser.
type CMBrowseEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"is_dir"`
	SizeBytes   int64  `json:"size_bytes"`
	IsDiskImage bool   `json:"is_disk_image"`
}

// ListCMBrowseRoots returns mounted @puq-docker-user, @shares/*, and @homes/<user> directories.
func (m *Manager) ListCMBrowseRoots(ctx context.Context, actor string, isAdmin bool) ([]CMBrowseRoot, error) {
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return nil, err
	}
	var roots []CMBrowseRoot
	for _, v := range locs.Volumes {
		if !v.Mounted || strings.TrimSpace(v.MountPath) == "" {
			continue
		}
		volMount := filepath.Clean(v.MountPath)
		freeBytes := uint64(0)
		var st syscall.Statfs_t
		if syscall.Statfs(volMount, &st) == nil && st.Bsize > 0 {
			freeBytes = st.Bavail * uint64(st.Bsize)
		}

		// 1. @puq-docker-user
		duPath := filepath.Join(volMount, "@puq-docker-user")
		_ = os.MkdirAll(duPath, 0o755)
		roots = append(roots, CMBrowseRoot{
			ID:         "du:" + v.VolumeID,
			Name:       fmt.Sprintf("Docker User (%s)", v.Name),
			VolumeID:   v.VolumeID,
			VolumeName: v.Name,
			MountPath:  volMount,
			RealPath:   duPath,
			Kind:       "docker_user",
			FreeBytes:  freeBytes,
		})

		// 2. @shares/*
		sharesDir := filepath.Join(volMount, "@shares")
		if entries, rErr := os.ReadDir(sharesDir); rErr == nil {
			for _, ent := range entries {
				if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || ent.Name() == "#recycle" {
					continue
				}
				if !isAdmin {
					perm := m.resolveCMSharePermission(actor, ent.Name())
					if perm != runtime.FolderPermReadOnly && perm != runtime.FolderPermReadWrite {
						continue
					}
				}
				sharePath := filepath.Join(sharesDir, ent.Name())
				roots = append(roots, CMBrowseRoot{
					ID:         "share:" + v.VolumeID + ":" + ent.Name(),
					Name:       fmt.Sprintf("%s (%s)", ent.Name(), v.Name),
					VolumeID:   v.VolumeID,
					VolumeName: v.Name,
					MountPath:  volMount,
					RealPath:   sharePath,
					Kind:       "shared_folder",
					FreeBytes:  freeBytes,
				})
			}
		}

		// 3. @homes/<actor>
		if actor != "" && actor != "guest" {
			homePath := filepath.Join(volMount, "@homes", actor)
			if fi, sErr := os.Stat(homePath); sErr == nil && fi.IsDir() {
				roots = append(roots, CMBrowseRoot{
					ID:         "home:" + v.VolumeID + ":" + actor,
					Name:       fmt.Sprintf("Home (%s)", v.Name),
					VolumeID:   v.VolumeID,
					VolumeName: v.Name,
					MountPath:  volMount,
					RealPath:   homePath,
					Kind:       "user_home",
					FreeBytes:  freeBytes,
				})
			}
		}
	}

	if isAdmin {
		for _, pool := range m.ListCMStoragePools(ctx) {
			if pool.Type == "pbs" || !pool.Enabled || pool.Path == "" {
				continue
			}
			roots = append(roots, CMBrowseRoot{
				ID:         "pool:" + pool.ID,
				Name:       fmt.Sprintf("%s (%s)", pool.Name, strings.ToUpper(pool.Type)),
				VolumeID:   pool.VolumeID,
				VolumeName: pool.Name,
				MountPath:  pool.Path,
				RealPath:   pool.Path,
				Kind:       "cm_pool",
				FreeBytes:  pool.FreeBytes,
			})
		}
	}

	sort.Slice(roots, func(i, j int) bool {
		order := map[string]int{"cm_pool": 0, "docker_user": 1, "shared_folder": 2, "user_home": 3}
		if order[roots[i].Kind] != order[roots[j].Kind] {
			return order[roots[i].Kind] < order[roots[j].Kind]
		}
		return roots[i].Name < roots[j].Name
	})
	return roots, nil
}

// authorizeCMPath enforces per-user ACLs on Container Manager browse and mount paths.
func (m *Manager) authorizeCMPath(actor string, isAdmin bool, rawPath string, requireWrite bool) error {
	if isAdmin {
		return nil
	}
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if _, after, ok := strings.Cut(clean, "/@homes/"); ok {
		owner := strings.SplitN(strings.TrimPrefix(after, "/"), "/", 2)[0]
		if actor == "" || actor == "guest" || owner == "" || !strings.EqualFold(owner, actor) {
			return fmt.Errorf("forbidden: access denied to home directory %q", owner)
		}
		return nil
	}
	if _, after, ok := strings.Cut(clean, "/@shares/"); ok {
		shareName := strings.SplitN(strings.TrimPrefix(after, "/"), "/", 2)[0]
		if shareName == "" {
			return errors.New("forbidden: shared folder access denied")
		}
		perm := m.resolveCMSharePermission(actor, shareName)
		if perm != runtime.FolderPermReadOnly && perm != runtime.FolderPermReadWrite {
			return fmt.Errorf("forbidden: access denied to shared folder %q", shareName)
		}
		if requireWrite && perm != runtime.FolderPermReadWrite {
			return fmt.Errorf("forbidden: write access required for shared folder %q", shareName)
		}
		return nil
	}
	if strings.HasSuffix(clean, "/@puq-docker-user") || strings.Contains(clean, "/@puq-docker-user/") {
		return nil
	}
	return errors.New("forbidden: path is not accessible")
}

func (m *Manager) resolveCMSharePermission(actor, shareName string) string {
	if m == nil || m.systemClient == nil || actor == "" || shareName == "" {
		return runtime.FolderPermNoAccess
	}
	sfRaw, err := m.systemClient.ReadVaultFile("shared-folders.json")
	if err != nil {
		return runtime.FolderPermNoAccess
	}
	var sfCfg storage.SharedFoldersConfig
	if json.Unmarshal(sfRaw, &sfCfg) != nil {
		return runtime.FolderPermNoAccess
	}
	var folderID string
	for _, sf := range sfCfg.Folders {
		if strings.EqualFold(sf.Name, shareName) {
			folderID = sf.ID
			break
		}
	}
	if folderID == "" {
		return runtime.FolderPermNoAccess
	}
	uRaw, err := m.systemClient.ReadVaultFile("users.json")
	if err != nil {
		return runtime.FolderPermNoAccess
	}
	var uCfg runtime.UsersConfig
	if json.Unmarshal(uRaw, &uCfg) != nil {
		return runtime.FolderPermNoAccess
	}
	var user runtime.IdentityUser
	found := false
	for _, u := range uCfg.Users {
		if strings.EqualFold(u.Username, actor) {
			user = u
			found = true
			break
		}
	}
	if !found {
		return runtime.FolderPermNoAccess
	}
	var groups []runtime.IdentityGroup
	if gRaw, gErr := m.systemClient.ReadVaultFile("groups.json"); gErr == nil {
		var gCfg runtime.GroupsConfig
		if json.Unmarshal(gRaw, &gCfg) == nil {
			groupSet := make(map[string]bool, len(user.Groups))
			for _, gn := range user.Groups {
				groupSet[strings.ToLower(gn)] = true
			}
			for _, g := range gCfg.Groups {
				if groupSet[strings.ToLower(g.Name)] {
					groups = append(groups, g)
				}
			}
		}
	}
	return runtime.ResolveFolderPermission(user, groups, folderID)
}

// ListCMBrowseDir lists subdirectories and files inside an allowed Container Manager host path.
func (m *Manager) ListCMBrowseDir(_ context.Context, actor string, isAdmin bool, dirPath string) ([]CMBrowseEntry, error) {
	clean, err := ValidateUserProjectPath(dirPath)
	if err != nil {
		return nil, err
	}
	if err := m.authorizeCMPath(actor, isAdmin, clean, false); err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(clean); os.IsNotExist(statErr) {
		if strings.HasSuffix(clean, "/@puq-docker-user") || strings.Contains(clean, "/@puq-docker-user/") {
			_ = os.MkdirAll(clean, 0o755)
		} else {
			for _, pool := range m.ListCMStoragePools(context.Background()) {
				if pool.Online && pool.Path != "" && (clean == filepath.Clean(pool.Path) || strings.HasPrefix(clean, filepath.Clean(pool.Path)+"/")) {
					_ = os.MkdirAll(clean, 0o755)
					break
				}
			}
		}
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, err
	}
	out := make([]CMBrowseEntry, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if name == "#recycle" || name == ".snapshots" || strings.HasSuffix(name, ".puqtmp") || strings.HasPrefix(name, ".puqtmp") {
			continue
		}
		full := filepath.Join(clean, name)
		isDir := ent.IsDir()
		var sz int64
		if info, iErr := ent.Info(); iErr == nil {
			sz = info.Size()
		}
		low := strings.ToLower(name)
		isDisk := !isDir && (strings.HasSuffix(low, ".img") || strings.HasSuffix(low, ".raw"))
		out = append(out, CMBrowseEntry{
			Name:        name,
			Path:        full,
			IsDir:       isDir,
			SizeBytes:   sz,
			IsDiskImage: isDisk,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// CreateCMBrowseDir creates a subdirectory inside an allowed Container Manager host path.
func (m *Manager) CreateCMBrowseDir(_ context.Context, actor string, isAdmin bool, parentPath, name string) (CMBrowseEntry, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return CMBrowseEntry{}, errors.New("invalid folder name")
	}
	parentClean, err := ValidateUserProjectPath(parentPath)
	if err != nil {
		return CMBrowseEntry{}, err
	}
	if err := m.authorizeCMPath(actor, isAdmin, parentClean, true); err != nil {
		return CMBrowseEntry{}, err
	}
	target := filepath.Join(parentClean, name)
	if _, err := ValidateUserProjectPath(target); err != nil {
		return CMBrowseEntry{}, err
	}
	if err := os.MkdirAll(target, 0o750); err != nil {
		return CMBrowseEntry{}, err
	}
	return CMBrowseEntry{
		Name:  name,
		Path:  target,
		IsDir: true,
	}, nil
}
