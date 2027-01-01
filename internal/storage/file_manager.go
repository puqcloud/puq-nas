// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

const (
	RootKindSharedFolder = "shared_folder"
	RootKindUserHome     = "user_home"
	RootKindHomesRoot    = "homes_root"
	RootKindRemote     = "remote"
	RootKindExternal   = "external"
	RootKindVolumeRoot = "volume_root"

	ConflictOverwrite = "overwrite"
	ConflictSkip      = "skip"
	ConflictKeepBoth  = "keep_both"
)

var (
	// ErrPermissionDenied indicates the user lacks required read or write permission on the target path.
	ErrPermissionDenied = errors.New("permission denied")
	// ErrSameSourceDest indicates copy or move target is identical to or inside the source directory.
	ErrSameSourceDest = errors.New("Source and destination cannot be the same.")
)

// FileRoot describes a top-level mounted namespace visible to a user in File Manager.
type FileRoot struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Kind              string `json:"kind"` // shared_folder | user_home | homes_root | external
	VirtualPath       string `json:"virtual_path"`
	RealPath          string `json:"real_path,omitempty"`
	Permission        string `json:"permission"` // read_write | read_only
	RecycleBinEnabled bool   `json:"recycle_bin_enabled"`
	FolderID          string `json:"folder_id,omitempty"`
	VolumeID          string `json:"volume_id,omitempty"`
	UsedBytes         uint64 `json:"used_bytes"`
	QuotaBytes        uint64 `json:"quota_bytes,omitempty"`
	FreeBytes         uint64 `json:"free_bytes"`
	VolumeFreeBytes   uint64 `json:"volume_free_bytes"`
	QuotaSource       string `json:"quota_source,omitempty"`
}

// SanitizeFileRootForCaller strips internal host filesystem and volume identifiers for non-admin callers.
func SanitizeFileRootForCaller(r FileRoot, isAdmin bool) FileRoot {
	if isAdmin {
		return r
	}
	r.RealPath = ""
	r.VolumeID = ""
	return r
}

// FileEntry describes one file or directory returned by File Manager directory listings.
type FileEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	IsDir      bool   `json:"is_dir"`
	SizeBytes  int64  `json:"size_bytes"`
	FileType   string `json:"file_type"`
	ModifiedAt string `json:"modified_at"`
	CreatedAt  string `json:"created_at"`
	AccessedAt string `json:"accessed_at"`
	Mode       string `json:"mode"`
	Owner      string `json:"owner"`
	Group      string `json:"group"`
	IsArchive  bool   `json:"is_archive,omitempty"`
	IsSystem   bool   `json:"is_system,omitempty"`
}

// FileProperties summarizes General and Permission metadata for Properties modal (ref-155, ref-156).
type FileProperties struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Location    string `json:"location"`
	IsDir       bool   `json:"is_dir"`
	SizeBytes   uint64 `json:"size_bytes"`
	FileCount   int64  `json:"file_count"`
	FolderCount int64  `json:"folder_count"`
	ModifiedAt  string `json:"modified_at"`
	CreatedAt   string `json:"created_at"`
	AccessedAt  string `json:"accessed_at"`
	Owner       string `json:"owner"`
	Group       string `json:"group"`
	Mode        string `json:"mode"`
	Permission      string `json:"permission"`
	AccessLink      string `json:"access_link"`
	QuotaUsedBytes  uint64 `json:"quota_used_bytes"`
	QuotaBytes      uint64 `json:"quota_bytes,omitempty"`
	QuotaFreeBytes  uint64 `json:"quota_free_bytes"`
	VolumeFreeBytes uint64 `json:"volume_free_bytes"`
	QuotaSource     string `json:"quota_source,omitempty"`
}

// FileConflictItem describes a filename collision between source and existing destination object (ref-187).
type FileConflictItem struct {
	Name         string `json:"name"`
	SourcePath   string `json:"source_path"`
	DestPath     string `json:"dest_path"`
	IsDir        bool   `json:"is_dir"`
	SourceSize   int64  `json:"source_size"`
	DestSize     int64  `json:"dest_size"`
	SourceModAt  string `json:"source_modified_at"`
	DestModAt    string `json:"dest_modified_at"`
	ProposedKeep string `json:"proposed_keep_both"`
}

// FilePropertiesUpdateRequest defines owner/mode edits on Properties -> General / Permission.
type FilePropertiesUpdateRequest struct {
	Path      string `json:"path"`
	Name      string `json:"name,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Recursive bool   `json:"recursive"`
}

// ListAccessibleRoots returns top-level Shared Folders, User Home, and External drives accessible to username.
func (m *Manager) ListAccessibleRoots(username string) ([]FileRoot, error) {
	return m.listAccessibleRootsOpts(username, true, false)
}

// ListAccessibleRootsWithOptions returns accessible roots and optionally raw mounted volume roots for administrators.
func (m *Manager) ListAccessibleRootsWithOptions(username string, includeVolumeRoots bool) ([]FileRoot, error) {
	return m.listAccessibleRootsOpts(username, true, includeVolumeRoots)
}

func (m *Manager) listAccessibleRoots(username string, includeUsage bool) ([]FileRoot, error) {
	return m.listAccessibleRootsOpts(username, includeUsage, false)
}

func (m *Manager) listAccessibleRootsOpts(username string, includeUsage, includeVolumeRoots bool) ([]FileRoot, error) {
	u, groups, isAdmin, allowed, err := m.loadUserIdentityForFiles(username)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("%w: File Manager application access is denied", ErrPermissionDenied)
	}

	var folders []SharedFolderView
	if includeUsage {
		folders, err = m.ListSharedFolders()
		if err != nil {
			return nil, err
		}
	} else {
		sfCfg, lErr := m.loadSharedFoldersConfig()
		if lErr != nil {
			return nil, lErr
		}
		folders = make([]SharedFolderView, 0, len(sfCfg.Folders))
		for _, rec := range sfCfg.Folders {
			folders = append(folders, SharedFolderView{
				SharedFolderRecord: rec,
				Status:             "ok",
			})
		}
	}

	roots := make([]FileRoot, 0)
	for _, sf := range folders {
		if sf.Status == "locked" || sf.Status == "missing" || sf.SubvolumePath == "" {
			continue
		}
		if _, stErr := os.Stat(sf.SubvolumePath); stErr != nil {
			continue
		}
		perm := effectiveFolderPermission(u, groups, isAdmin, sf.ID)
		if perm != runtime.FolderPermReadWrite && perm != runtime.FolderPermReadOnly {
			continue
		}
		volFree := volumeFreeBytes(sf.SubvolumePath)
		shareUsed := sf.SizeBytes
		userQuota := runtime.ResolveEffectiveQuota(u, groups, "share:"+sf.ID).EffectiveBytes
		userUsed := uint64(0)
		if userQuota > 0 && sf.UserUsage != nil {
			userUsed = sf.UserUsage[strconv.Itoa(u.UID)]
		}

		effUsed, effQuota, effSource := computeEffectiveShareQuota(shareUsed, sf.QuotaBytes, userUsed, userQuota)
		freeBytes := volFree
		if effQuota > 0 {
			rem := uint64(0)
			if effUsed < effQuota {
				rem = effQuota - effUsed
			}
			if volFree > 0 && volFree < rem {
				freeBytes = volFree
			} else {
				freeBytes = rem
			}
		}

		roots = append(roots, FileRoot{
			ID:                sf.ID,
			Name:              sf.Name,
			Kind:              RootKindSharedFolder,
			VirtualPath:       "/" + sf.Name,
			RealPath:          filepath.Clean(sf.SubvolumePath),
			Permission:        perm,
			RecycleBinEnabled: sf.RecycleBinEnabled,
			FolderID:          sf.ID,
			VolumeID:          sf.VolumeID,
			UsedBytes:         effUsed,
			QuotaBytes:        effQuota,
			FreeBytes:         freeBytes,
			VolumeFreeBytes:   volFree,
			QuotaSource:       effSource,
		})
	}

	if locCfg, lErr := m.loadLocationsConfig(); lErr == nil && locCfg.UserHomeEnabled {
		if vid := locCfg.Roles[RoleUserHome]; vid != "" {
			if vol, vErr := m.resolveTargetVolume(vid); vErr == nil && vol.Mounted && vol.MountPath != "" {
				homesRoot := filepath.Join(filepath.Clean(vol.MountPath), "@homes")
				if u.Username != "" && u.Username != "guest" {
					userHomeDir := filepath.Join(homesRoot, u.Username)
					if _, statErr := os.Stat(userHomeDir); os.IsNotExist(statErr) {
						_, _, _ = m.SyncUserHomeSubvolume(u.Username, u.UID, 1001, runtime.ResolveEffectiveQuota(u, groups, "user_home").EffectiveBytes)
					}
					if _, statErr := os.Stat(userHomeDir); statErr == nil {
						homeQuota := runtime.ResolveEffectiveQuota(u, groups, "user_home").EffectiveBytes
						var homeUsed uint64
						if includeUsage {
							homeUsed, _, _ = m.ComputeFolderUserUsage(userHomeDir)
						}
						volFree := volumeFreeBytes(userHomeDir)
						freeBytes := volFree
						quotaSource := ""
						if homeQuota > 0 {
							quotaSource = "user_home_quota"
							rem := uint64(0)
							if homeUsed < homeQuota {
								rem = homeQuota - homeUsed
							}
							if volFree > 0 && volFree < rem {
								freeBytes = volFree
							} else {
								freeBytes = rem
							}
						}
						roots = append(roots, FileRoot{
							ID:              "home-" + u.Username,
							Name:            "home",
							Kind:            RootKindUserHome,
							VirtualPath:     "/home",
							RealPath:        userHomeDir,
							Permission:      runtime.FolderPermReadWrite,
							VolumeID:        vol.ID,
							UsedBytes:       homeUsed,
							QuotaBytes:      homeQuota,
							FreeBytes:       freeBytes,
							VolumeFreeBytes: volFree,
							QuotaSource:     quotaSource,
						})
					}
				}
				if isAdmin {
					if _, statErr := os.Stat(homesRoot); statErr == nil {
						homesFree := volumeFreeBytes(homesRoot)
						roots = append(roots, FileRoot{
							ID:              "homes-all",
							Name:            "homes",
							Kind:            RootKindHomesRoot,
							VirtualPath:     "/homes",
							RealPath:        homesRoot,
							Permission:      runtime.FolderPermReadWrite,
							VolumeID:        vol.ID,
							FreeBytes:       homesFree,
							VolumeFreeBytes: homesFree,
						})
					}
				}
			}
		}
	}

	if isAdmin {
		for devNode, mntPath := range readExternalMounts() {
			partName := filepath.Base(devNode)
			name := partName
			if label, ok := cachedExternalPartLabel(devNode); ok && label != "" {
				name = label
			}
			vname := sanitizeRootSegment("usb-" + name)
			extFree := uint64(0)
			if includeUsage {
				extFree = volumeFreeBytes(mntPath)
			}
			roots = append(roots, FileRoot{
				ID:              "ext-" + partName,
				Name:            "External: " + name,
				Kind:            RootKindExternal,
				VirtualPath:     "/" + vname,
				RealPath:        filepath.Clean(mntPath),
				Permission:      runtime.FolderPermReadWrite,
				FreeBytes:       extFree,
				VolumeFreeBytes: extFree,
			})
		}
	}

	roots = append(roots, m.listRemoteFileRoots(u, isAdmin, includeUsage, roots)...)

	if isAdmin && includeVolumeRoots {
		if vols, vErr := m.availableVolumeViews(); vErr == nil {
			for _, v := range vols {
				if !v.Mounted {
					continue
				}
				mp := filepath.Clean(strings.TrimSpace(v.MountPath))
				if mp == "" || mp == "." || mp == "/" {
					continue
				}
				if stInfo, sErr := os.Stat(mp); sErr != nil || !stInfo.IsDir() {
					continue
				}
				var volUsed, volTotal, volFree uint64
				if includeUsage {
					var st syscall.Statfs_t
					if syscall.Statfs(mp, &st) == nil && st.Bsize > 0 {
						volTotal = st.Blocks * uint64(st.Bsize)
						volFree = st.Bavail * uint64(st.Bsize)
						if volTotal >= volFree {
							volUsed = volTotal - volFree
						}
					}
				}
				label := strings.TrimSpace(v.Name)
				if label == "" {
					label = v.ID
				}
				roots = append(roots, FileRoot{
					ID:                "volroot-" + v.ID,
					Name:              label + " (Volume Root)",
					Kind:              RootKindVolumeRoot,
					VirtualPath:       "/_volumes/" + v.ID,
					RealPath:          mp,
					Permission:        runtime.FolderPermReadWrite,
					RecycleBinEnabled: false,
					VolumeID:          v.ID,
					UsedBytes:         volUsed,
					QuotaBytes:        volTotal,
					FreeBytes:         volFree,
					VolumeFreeBytes:   volFree,
				})
			}
		}
	}

	sort.Slice(roots, func(i, j int) bool {
		if roots[i].Kind != roots[j].Kind {
			return rootKindOrder(roots[i].Kind) < rootKindOrder(roots[j].Kind)
		}
		return strings.ToLower(roots[i].Name) < strings.ToLower(roots[j].Name)
	})
	return roots, nil
}

// ListDirectory lists files and subdirectories inside virtualPath, with optional case-insensitive search filter.
func (m *Manager) ListDirectory(username, virtualPath, search string) (FileRoot, []FileEntry, error) {
	root, realDir, cleanVPath, err := m.resolveVirtualPath(username, virtualPath, false)
	if err != nil {
		return FileRoot{}, nil, err
	}
	info, err := os.Stat(realDir)
	if err != nil {
		return FileRoot{}, nil, err
	}
	if !info.IsDir() {
		return FileRoot{}, nil, fmt.Errorf("%q is not a directory", cleanVPath)
	}

	entries, err := os.ReadDir(realDir)
	if err != nil {
		return FileRoot{}, nil, err
	}
	q := strings.ToLower(strings.TrimSpace(search))
	uidNames := map[uint32]string{0: "root"}
	gidNames := map[uint32]string{0: "root"}
	out := make([]FileEntry, 0, len(entries))

	for _, de := range entries {
		name := de.Name()
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			continue
		}
		childReal := filepath.Join(realDir, name)
		childVPath := cleanVPath + "/" + name
		var fi os.FileInfo
		var infoErr error
		if de.Type()&os.ModeSymlink != 0 {
			fi, infoErr = os.Lstat(childReal)
		} else {
			fi, infoErr = de.Info()
		}
		if infoErr != nil {
			continue
		}
		out = append(out, buildFileEntry(name, childVPath, fi, uidNames, gidNames))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return root, out, nil
}

// GetFileProperties inspects a file or folder recursively to return General & Permission metadata.
func (m *Manager) GetFileProperties(username, virtualPath string) (FileProperties, error) {
	root, realPath, cleanVPath, err := m.resolveVirtualPathWithUsage(username, virtualPath, false, false)
	if err != nil {
		return FileProperties{}, err
	}
	u, groups, isAdmin, _, idErr := m.loadUserIdentityForFiles(username)
	if idErr == nil {
		m.populateSingleRootUsage(&root, u, groups)
	}
	fi, err := os.Lstat(realPath)
	if err != nil {
		return FileProperties{}, err
	}
	uidNames := make(map[uint32]string)
	gidNames := make(map[uint32]string)
	entry := buildFileEntry(filepath.Base(realPath), cleanVPath, fi, uidNames, gidNames)

	var sizeBytes uint64
	var files, dirs int64
	if !fi.IsDir() {
		sizeBytes = uint64(max(int64(0), fi.Size()))
		files = 1
	} else {
		_ = filepath.WalkDir(realPath, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil || p == realPath {
				return nil
			}
			if d.IsDir() {
				dirs++
				return nil
			}
			files++
			if dInfo, iErr := d.Info(); iErr == nil {
				sizeBytes += uint64(max(int64(0), dInfo.Size()))
			}
			return nil
		})
	}

	loc := realPath
	if !isAdmin {
		parent := filepath.ToSlash(filepath.Dir(cleanVPath))
		if parent == "." || parent == "/" {
			parent = cleanVPath
		}
		loc = parent
	}

	return FileProperties{
		Name:            filepath.Base(cleanVPath),
		Path:            cleanVPath,
		Location:        loc,
		IsDir:           fi.IsDir(),
		SizeBytes:       sizeBytes,
		FileCount:       files,
		FolderCount:     dirs,
		ModifiedAt:      entry.ModifiedAt,
		CreatedAt:       entry.CreatedAt,
		AccessedAt:      entry.AccessedAt,
		Owner:           entry.Owner,
		Group:           entry.Group,
		Mode:            entry.Mode,
		Permission:      root.Permission,
		AccessLink:      "/#/file-manager?path=" + cleanVPath,
		QuotaUsedBytes:  root.UsedBytes,
		QuotaBytes:      root.QuotaBytes,
		QuotaFreeBytes:  root.FreeBytes,
		VolumeFreeBytes: root.VolumeFreeBytes,
		QuotaSource:     root.QuotaSource,
	}, nil
}

type cachedDirSize struct {
	sizeBytes uint64
	modUnixNs int64
}

func (m *Manager) invalidateDirSizeCache(rootReal string) {
	cleanRoot := filepath.Clean(strings.TrimSpace(rootReal))
	m.dirSizeCacheMu.Lock()
	defer m.dirSizeCacheMu.Unlock()
	if m.dirSizeCache == nil {
		return
	}
	if cleanRoot == "" || cleanRoot == "." {
		m.dirSizeCache = make(map[string]cachedDirSize)
		return
	}
	prefix := cleanRoot + string(filepath.Separator)
	for k := range m.dirSizeCache {
		if k == cleanRoot || strings.HasPrefix(k, prefix) || strings.HasPrefix(cleanRoot, k+string(filepath.Separator)) {
			delete(m.dirSizeCache, k)
		}
	}
}

func (m *Manager) populateSingleRootUsage(root *FileRoot, u runtime.IdentityUser, groups []runtime.IdentityGroup) {
	if root == nil || root.RealPath == "" {
		return
	}
	volFree := volumeFreeBytes(root.RealPath)
	root.VolumeFreeBytes = volFree
	switch root.Kind {
	case RootKindSharedFolder:
		if sf, ok := m.getSharedFolderRecord(root.FolderID); ok {
			shareUsed, _, byUID := m.ComputeFolderUserUsage(root.RealPath)
			userQuota := runtime.ResolveEffectiveQuota(u, groups, "share:"+sf.ID).EffectiveBytes
			var userUsed uint64
			if userQuota > 0 && byUID != nil {
				userUsed = byUID[strconv.Itoa(u.UID)]
			}
			effUsed, effQuota, effSource := computeEffectiveShareQuota(shareUsed, sf.QuotaBytes, userUsed, userQuota)
			freeBytes := volFree
			if effQuota > 0 {
				rem := uint64(0)
				if effUsed < effQuota {
					rem = effQuota - effUsed
				}
				if volFree > 0 && volFree < rem {
					freeBytes = volFree
				} else {
					freeBytes = rem
				}
			}
			root.UsedBytes = effUsed
			root.QuotaBytes = effQuota
			root.FreeBytes = freeBytes
			root.QuotaSource = effSource
		}
	case RootKindUserHome:
		homeQuota := runtime.ResolveEffectiveQuota(u, groups, "user_home").EffectiveBytes
		homeUsed, _, _ := m.ComputeFolderUserUsage(root.RealPath)
		freeBytes := volFree
		if homeQuota > 0 {
			root.QuotaSource = "user_home_quota"
			rem := uint64(0)
			if homeUsed < homeQuota {
				rem = homeQuota - homeUsed
			}
			if volFree > 0 && volFree < rem {
				freeBytes = volFree
			} else {
				freeBytes = rem
			}
		}
		root.UsedBytes = homeUsed
		root.QuotaBytes = homeQuota
		root.FreeBytes = freeBytes
	default:
		root.FreeBytes = volFree
	}
}

// ComputeDirectorySizes calculates recursive regular-file byte totals for up to 250 accessible directories.
func (m *Manager) ComputeDirectorySizes(ctx context.Context, username string, virtualPaths []string) (map[string]uint64, error) {
	if len(virtualPaths) == 0 {
		return map[string]uint64{}, nil
	}
	if len(virtualPaths) > 250 {
		virtualPaths = virtualPaths[:250]
	}
	_, _, isAdmin, allowed, err := m.loadUserIdentityForFiles(username)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("%w: File Manager application access is denied", ErrPermissionDenied)
	}
	roots, err := m.listAccessibleRootsOpts(username, false, isAdmin)
	if err != nil {
		return nil, err
	}

	type sizeTask struct {
		vpath     string
		realPath  string
		modUnixNs int64
	}
	tasks := make([]sizeTask, 0, len(virtualPaths))
	seen := make(map[string]bool, len(virtualPaths))
	out := make(map[string]uint64, len(virtualPaths))

	for _, rawV := range virtualPaths {
		cleanV, sErr := sanitizeVirtualPath(rawV)
		if sErr != nil || seen[cleanV] {
			continue
		}
		seen[cleanV] = true
		var matched *FileRoot
		for i := range roots {
			r := &roots[i]
			if cleanV == r.VirtualPath || strings.HasPrefix(cleanV, r.VirtualPath+"/") {
				if matched == nil || len(r.VirtualPath) > len(matched.VirtualPath) {
					matched = r
				}
			}
		}
		if matched == nil {
			continue
		}
		rel := strings.TrimPrefix(cleanV, matched.VirtualPath)
		rel = strings.TrimPrefix(rel, "/")
		realPath := filepath.Clean(matched.RealPath)
		if rel != "" {
			realPath = filepath.Join(realPath, filepath.FromSlash(rel))
		}
		if checkSafeTargetPath(matched.RealPath, realPath) != nil {
			continue
		}
		fi, lErr := os.Lstat(realPath)
		if lErr != nil || !fi.IsDir() {
			continue
		}
		modNs := fi.ModTime().UnixNano()
		m.dirSizeCacheMu.Lock()
		cached, hit := m.dirSizeCache[realPath]
		m.dirSizeCacheMu.Unlock()
		if hit && cached.modUnixNs == modNs {
			out[cleanV] = cached.sizeBytes
			continue
		}
		tasks = append(tasks, sizeTask{vpath: cleanV, realPath: realPath, modUnixNs: modNs})
	}

	if len(tasks) == 0 {
		return out, nil
	}

	var mu sync.Mutex
	taskCh := make(chan sizeTask, len(tasks))
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)

	workers := min(4, len(tasks))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskCh {
				if ctx.Err() != nil {
					return
				}
				var total uint64
				_ = filepath.WalkDir(t.realPath, func(p string, d fs.DirEntry, wErr error) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if wErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
						return nil
					}
					if info, iErr := d.Info(); iErr == nil {
						total += uint64(max(int64(0), info.Size()))
					}
					return nil
				})
				if ctx.Err() == nil {
					mu.Lock()
					out[t.vpath] = total
					mu.Unlock()
					m.dirSizeCacheMu.Lock()
					if m.dirSizeCache == nil {
						m.dirSizeCache = make(map[string]cachedDirSize)
					}
					if len(m.dirSizeCache) > 2000 {
						m.dirSizeCache = make(map[string]cachedDirSize)
					}
					m.dirSizeCache[t.realPath] = cachedDirSize{sizeBytes: total, modUnixNs: t.modUnixNs}
					m.dirSizeCacheMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return out, nil
}

// UpdateFileProperties renames or updates POSIX permission mode cleanly inside permitted virtual paths.
func (m *Manager) UpdateFileProperties(username string, req FilePropertiesUpdateRequest) (FileProperties, error) {
	root, realPath, cleanVPath, err := m.resolveVirtualPath(username, req.Path, true)
	if err != nil {
		return FileProperties{}, err
	}
	targetVPath := cleanVPath
	if req.Name != "" && req.Name != filepath.Base(cleanVPath) && cleanVPath != root.VirtualPath {
		if _, renameErr := m.RenamePath(username, cleanVPath, req.Name); renameErr != nil {
			return FileProperties{}, renameErr
		}
		targetVPath = filepath.ToSlash(filepath.Join(filepath.Dir(cleanVPath), strings.TrimSpace(req.Name)))
		_, realPath, targetVPath, err = m.resolveVirtualPath(username, targetVPath, true)
		if err != nil {
			return FileProperties{}, err
		}
	}
	if modeStr := strings.TrimSpace(req.Mode); modeStr != "" {
		parsed, pErr := strconv.ParseUint(modeStr, 8, 32)
		if pErr != nil {
			return FileProperties{}, fmt.Errorf("invalid octal mode %q", modeStr)
		}
		perm := os.FileMode(parsed & 0o777)
		if req.Recursive {
			_ = filepath.WalkDir(realPath, func(p string, _ os.DirEntry, wErr error) error {
				if wErr == nil {
					_ = os.Chmod(p, perm)
				}
				return nil
			})
		} else if chErr := os.Chmod(realPath, perm); chErr != nil {
			return FileProperties{}, chErr
		}
	}
	return m.GetFileProperties(username, targetVPath)
}

// CreateDirectory creates a new directory inside parentVPath.
func (m *Manager) CreateDirectory(username, parentVPath, name string) (FileEntry, error) {
	name = strings.TrimSpace(name)
	if err := validateEntryName(name); err != nil {
		return FileEntry{}, err
	}
	root, parentReal, cleanParent, err := m.resolveVirtualPath(username, parentVPath, true)
	if err != nil {
		return FileEntry{}, err
	}
	if err := checkSafeTargetPath(root.RealPath, filepath.Join(parentReal, name)); err != nil {
		return FileEntry{}, err
	}
	targetReal := filepath.Join(parentReal, name)
	if _, statErr := os.Lstat(targetReal); statErr == nil {
		return FileEntry{}, fmt.Errorf("%q already exists", name)
	}
	if err := os.Mkdir(targetReal, 0o775); err != nil {
		return FileEntry{}, err
	}
	fi, err := os.Lstat(targetReal)
	if err != nil {
		return FileEntry{}, err
	}
	return buildFileEntry(name, cleanParent+"/"+name, fi, map[uint32]string{}, map[uint32]string{}), nil
}

// RenamePath renames an item inside its parent directory (disallows renaming top-level virtual roots).
func (m *Manager) RenamePath(username, virtualPath, newName string) (FileEntry, error) {
	newName = strings.TrimSpace(newName)
	if err := validateEntryName(newName); err != nil {
		return FileEntry{}, err
	}
	root, realPath, cleanVPath, err := m.resolveVirtualPath(username, virtualPath, true)
	if err != nil {
		return FileEntry{}, err
	}
	if cleanVPath == root.VirtualPath {
		return FileEntry{}, errors.New("top-level shared folders can only be renamed in Control Panel")
	}
	parentReal := filepath.Dir(realPath)
	dstReal := filepath.Join(parentReal, newName)
	if err := checkSafeTargetPath(root.RealPath, dstReal); err != nil {
		return FileEntry{}, err
	}
	if _, statErr := os.Lstat(dstReal); statErr == nil {
		return FileEntry{}, fmt.Errorf("%q already exists", newName)
	}
	if err := os.Rename(realPath, dstReal); err != nil {
		return FileEntry{}, err
	}
	fi, err := os.Lstat(dstReal)
	if err != nil {
		return FileEntry{}, err
	}
	parentV := strings.TrimSuffix(cleanVPath, "/"+filepath.Base(cleanVPath))
	m.invalidateUsageCache(root.RealPath)
	return buildFileEntry(newName, parentV+"/"+newName, fi, map[uint32]string{}, map[uint32]string{}), nil
}

// SaveUploadedFile writes a streamed file into destVPath/relPath enforcing hybrid quotas and conflict policy.
func (m *Manager) SaveUploadedFile(username, destVPath, relPath, conflictPolicy string, r io.Reader, declaredSize int64) (FileEntry, error) {
	if conflictPolicy == "" {
		conflictPolicy = ConflictOverwrite
	}
	relClean, err := sanitizeUploadRelPath(relPath)
	if err != nil {
		return FileEntry{}, err
	}
	root, destReal, cleanDest, err := m.resolveVirtualPath(username, destVPath, true)
	if err != nil {
		return FileEntry{}, err
	}
	if err := m.checkHybridUserQuota(username, root, uint64(max(int64(0), declaredSize))); err != nil {
		return FileEntry{}, err
	}

	targetReal := filepath.Join(destReal, filepath.FromSlash(relClean))
	if err := checkSafeTargetPath(root.RealPath, targetReal); err != nil {
		return FileEntry{}, err
	}
	if err := os.MkdirAll(filepath.Dir(targetReal), 0o775); err != nil {
		return FileEntry{}, err
	}

	if _, statErr := os.Lstat(targetReal); statErr == nil {
		switch conflictPolicy {
		case ConflictSkip:
			fi, _ := os.Lstat(targetReal)
			return buildFileEntry(filepath.Base(targetReal), cleanDest+"/"+relClean, fi, map[uint32]string{}, map[uint32]string{}), nil
		case ConflictKeepBoth:
			targetReal = uniqueCopyPath(targetReal)
		case ConflictOverwrite:
			// Replace in-place cleanly.
		default:
			return FileEntry{}, fmt.Errorf("conflict: %s already exists", relClean)
		}
	}

	tmpPath := fmt.Sprintf("%s.puqtmp.%s", targetReal, newFileTaskID())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return FileEntry{}, err
	}
	_, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return FileEntry{}, copyErr
		}
		return FileEntry{}, closeErr
	}
	if err := os.Rename(tmpPath, targetReal); err != nil {
		_ = os.Remove(tmpPath)
		return FileEntry{}, err
	}

	u, _, _, _, _ := m.loadUserIdentityForFiles(username)
	if os.Geteuid() == 0 && u.UID > 0 {
		_ = os.Chown(targetReal, u.UID, 1001)
	}
	m.invalidateUsageCache(root.RealPath)

	fi, err := os.Lstat(targetReal)
	if err != nil {
		return FileEntry{}, err
	}
	relFinal, _ := filepath.Rel(destReal, targetReal)
	vFinal := cleanDest + "/" + filepath.ToSlash(relFinal)
	return buildFileEntry(filepath.Base(targetReal), vFinal, fi, map[uint32]string{}, map[uint32]string{}), nil
}

// CheckConflicts validates source/destination paths and returns colliding entries before paste/move/extract.
func (m *Manager) CheckConflicts(username string, sources []string, destVPath string) ([]FileConflictItem, error) {
	if len(sources) == 0 {
		return nil, errors.New("at least one source path is required")
	}
	_, destReal, cleanDest, err := m.resolveVirtualPath(username, destVPath, true)
	if err != nil {
		return nil, err
	}
	destAbs := filepath.Clean(destReal)

	conflicts := make([]FileConflictItem, 0)
	for _, srcV := range sources {
		_, srcReal, cleanSrc, sErr := m.resolveVirtualPath(username, srcV, false)
		if sErr != nil {
			return nil, sErr
		}
		srcAbs := filepath.Clean(srcReal)
		if filepath.Dir(srcAbs) == destAbs || srcAbs == destAbs || strings.HasPrefix(destAbs, srcAbs+string(filepath.Separator)) {
			return nil, ErrSameSourceDest
		}
		base := filepath.Base(srcAbs)
		candidate := filepath.Join(destAbs, base)
		if dstInfo, statErr := os.Lstat(candidate); statErr == nil {
			srcInfo, _ := os.Lstat(srcAbs)
			var srcSize int64
			var srcMod string
			if srcInfo != nil {
				srcSize = srcInfo.Size()
				srcMod = srcInfo.ModTime().UTC().Format(time.RFC3339)
			}
			conflicts = append(conflicts, FileConflictItem{
				Name:         base,
				SourcePath:   cleanSrc,
				DestPath:     cleanDest + "/" + base,
				IsDir:        dstInfo.IsDir(),
				SourceSize:   srcSize,
				DestSize:     dstInfo.Size(),
				SourceModAt:  srcMod,
				DestModAt:    dstInfo.ModTime().UTC().Format(time.RFC3339),
				ProposedKeep: filepath.Base(uniqueCopyPath(candidate)),
			})
		}
	}
	return conflicts, nil
}

// StreamDownload writes a single file directly or streams folders / multi-selections as a .zip archive without buffering in RAM.
func (m *Manager) StreamDownload(w http.ResponseWriter, r *http.Request, username string, virtualPaths []string) error {
	if len(virtualPaths) == 0 {
		return errors.New("at least one path is required")
	}
	type resolvedItem struct {
		realPath string
		vPath    string
		info     os.FileInfo
	}
	items := make([]resolvedItem, 0, len(virtualPaths))
	for _, vp := range virtualPaths {
		_, realPath, cleanV, err := m.resolveVirtualPath(username, vp, false)
		if err != nil {
			return err
		}
		fi, err := os.Stat(realPath)
		if err != nil {
			return err
		}
		items = append(items, resolvedItem{realPath: realPath, vPath: cleanV, info: fi})
	}

	if len(items) == 1 && !items[0].info.IsDir() {
		base := filepath.Base(items[0].realPath)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, sanitizeHeaderFilename(base)))
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(items[0].info.Size(), 10))
			w.WriteHeader(http.StatusOK)
			return nil
		}
		http.ServeFile(w, r, items[0].realPath)
		return nil
	}

	archiveName := "download.zip"
	if len(items) == 1 {
		archiveName = sanitizeHeaderFilename(filepath.Base(items[0].realPath)) + ".zip"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, archiveName))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return nil
	}

	zw := zip.NewWriter(w)
	defer func() { _ = zw.Close() }()

	buf := make([]byte, 256*1024)
	for _, it := range items {
		baseParent := filepath.Dir(it.realPath)
		err := filepath.WalkDir(it.realPath, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			rel, relErr := filepath.Rel(baseParent, p)
			if relErr != nil {
				return relErr
			}
			zipRel := filepath.ToSlash(rel)
			if d.IsDir() {
				if !strings.HasSuffix(zipRel, "/") {
					zipRel += "/"
				}
				_, err := zw.Create(zipRel)
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			fi, iErr := d.Info()
			if iErr != nil {
				return iErr
			}
			hdr, hErr := zip.FileInfoHeader(fi)
			if hErr != nil {
				return hErr
			}
			hdr.Name = zipRel
			hdr.Method = zip.Deflate
			wr, wErr2 := zw.CreateHeader(hdr)
			if wErr2 != nil {
				return wErr2
			}
			src, oErr := os.Open(p)
			if oErr != nil {
				return oErr
			}
			_, cErr := io.CopyBuffer(wr, src, buf)
			_ = src.Close()
			return cErr
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) loadUserIdentityForFiles(username string) (u runtime.IdentityUser, groups []runtime.IdentityGroup, isAdmin bool, allowed bool, err error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return runtime.IdentityUser{}, nil, false, false, errors.New("username is required")
	}
	var usersCfg runtime.UsersConfig
	var groupsCfg runtime.GroupsConfig
	foundUsersFile := false
	if m.rt != nil {
		if raw, rErr := m.rt.ReadVaultFile("users.json"); rErr == nil {
			if json.Unmarshal(raw, &usersCfg) == nil && len(usersCfg.Users) > 0 {
				foundUsersFile = true
			}
		}
		if raw, rErr := m.rt.ReadVaultFile("groups.json"); rErr == nil {
			_ = json.Unmarshal(raw, &groupsCfg)
		}
	}

	if foundUsersFile {
		found := false
		for _, candidate := range usersCfg.Users {
			if candidate.Username == username {
				u = candidate
				found = true
				break
			}
		}
		if !found && m.rt != nil && m.rt.IsAdmin(username) {
			u = runtime.IdentityUser{Username: username, Role: "admin", Groups: []string{runtime.GroupAdministrators}}
			found = true
		}
		if !found {
			return runtime.IdentityUser{}, nil, false, false, fmt.Errorf("user %q not found", username)
		}
		for _, g := range groupsCfg.Groups {
			if slices.Contains(u.Groups, g.Name) || slices.Contains(g.Members, u.Username) {
				groups = append(groups, g)
			}
		}
		isAdmin = u.Role == "admin" || slices.Contains(u.Groups, runtime.GroupAdministrators)
		if u.IsDeactivatedAt(time.Now().UTC()) {
			return u, groups, isAdmin, false, nil
		}
		if runtime.ResolveAppPermission(u, groups, runtime.AppFileManager) == runtime.AppPermDeny {
			return u, groups, isAdmin, false, nil
		}
		return u, groups, isAdmin, true, nil
	}

	// Fallback if users.json has not yet been persisted (freshly unlocked vault with admin auth.json only).
	admin := m.rt == nil || m.rt.IsAdmin(username) || username == "admin"
	u = runtime.IdentityUser{UID: 1000, Username: username, Role: "user"}
	if admin {
		u.Role = "admin"
	}
	return u, nil, admin, true, nil
}

func effectiveFolderPermission(u runtime.IdentityUser, groups []runtime.IdentityGroup, isAdmin bool, folderID string) string {
	hasExplicit := u.FolderPerms[folderID] != ""
	if !hasExplicit {
		for _, g := range groups {
			if g.FolderPerms[folderID] != "" {
				hasExplicit = true
				break
			}
		}
	}
	if hasExplicit {
		return runtime.ResolveFolderPermission(u, groups, folderID)
	}
	if isAdmin {
		return runtime.FolderPermReadWrite
	}
	return runtime.FolderPermNoAccess
}

func (m *Manager) checkHybridUserQuota(username string, root FileRoot, incomingBytes uint64) error {
	if incomingBytes == 0 {
		return nil
	}
	u, groups, _, _, err := m.loadUserIdentityForFiles(username)
	if err != nil {
		return err
	}
	switch root.Kind {
	case RootKindUserHome:
		eff := runtime.ResolveEffectiveQuota(u, groups, "user_home").EffectiveBytes
		if eff > 0 {
			used, _, _ := dirUsage(root.RealPath)
			if used+incomingBytes > eff {
				return fmt.Errorf("user home quota exceeded (%d + %d > %d bytes)", used, incomingBytes, eff)
			}
		}
	case RootKindSharedFolder:
		if sf, ok := m.getSharedFolderRecord(root.FolderID); ok && sf.QuotaBytes > 0 {
			totalUsed, _, _ := m.ComputeFolderUserUsage(root.RealPath)
			if totalUsed+incomingBytes > sf.QuotaBytes {
				return fmt.Errorf("shared folder quota exceeded (%d + %d > %d bytes)", totalUsed, incomingBytes, sf.QuotaBytes)
			}
		}
		eff := runtime.ResolveEffectiveQuota(u, groups, "share:"+root.FolderID).EffectiveBytes
		if eff > 0 {
			_, _, byUID := m.ComputeFolderUserUsage(root.RealPath)
			used := byUID[strconv.Itoa(u.UID)]
			if used+incomingBytes > eff {
				return fmt.Errorf("shared folder user quota exceeded (%d + %d > %d bytes)", used, incomingBytes, eff)
			}
		}
	}
	return nil
}

func volumeFreeBytes(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	if st.Bsize <= 0 {
		return 0
	}
	return st.Bavail * uint64(st.Bsize)
}

func computeEffectiveShareQuota(shareUsed, shareQuota, userUsed, userQuota uint64) (used, quota uint64, source string) {
	if shareQuota == 0 && userQuota == 0 {
		return shareUsed, 0, ""
	}
	if shareQuota > 0 && userQuota == 0 {
		return shareUsed, shareQuota, "share_quota"
	}
	if userQuota > 0 && shareQuota == 0 {
		return userUsed, userQuota, "user_quota"
	}
	shareRem := uint64(0)
	if shareUsed < shareQuota {
		shareRem = shareQuota - shareUsed
	}
	userRem := uint64(0)
	if userUsed < userQuota {
		userRem = userQuota - userUsed
	}
	if userRem < shareRem {
		return userUsed, userQuota, "user_quota"
	}
	return shareUsed, shareQuota, "share_quota"
}

func (m *Manager) getSharedFolderRecord(id string) (SharedFolderRecord, bool) {
	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return SharedFolderRecord{}, false
	}
	for _, f := range cfg.Folders {
		if f.ID == id {
			return f, true
		}
	}
	return SharedFolderRecord{}, false
}

func (m *Manager) resolveVirtualPath(username, rawVPath string, requireWrite bool) (FileRoot, string, string, error) {
	return m.resolveVirtualPathWithUsage(username, rawVPath, requireWrite, false)
}

func (m *Manager) resolveVirtualPathWithUsage(username, rawVPath string, requireWrite, includeUsage bool) (FileRoot, string, string, error) {
	cleanV, err := sanitizeVirtualPath(rawVPath)
	if err != nil {
		return FileRoot{}, "", "", err
	}
	roots, err := m.listAccessibleRootsOpts(username, includeUsage, true)
	if err != nil {
		return FileRoot{}, "", "", err
	}
	var matched *FileRoot
	for i := range roots {
		r := &roots[i]
		if cleanV == r.VirtualPath || strings.HasPrefix(cleanV, r.VirtualPath+"/") {
			if matched == nil || len(r.VirtualPath) > len(matched.VirtualPath) {
				matched = r
			}
		}
	}
	if matched == nil {
		return FileRoot{}, "", "", fmt.Errorf("%w: path %q is not accessible", ErrPermissionDenied, cleanV)
	}
	if requireWrite && matched.Permission != runtime.FolderPermReadWrite {
		return FileRoot{}, "", "", fmt.Errorf("%w: %s is read-only", ErrPermissionDenied, matched.Name)
	}
	rel := strings.TrimPrefix(cleanV, matched.VirtualPath)
	rel = strings.TrimPrefix(rel, "/")
	realPath := filepath.Clean(matched.RealPath)
	if rel != "" {
		realPath = filepath.Join(realPath, filepath.FromSlash(rel))
	}
	if err := checkSafeTargetPath(matched.RealPath, realPath); err != nil {
		return FileRoot{}, "", "", err
	}
	return *matched, realPath, cleanV, nil
}

func sanitizeVirtualPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", errors.New("invalid path characters")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "/" {
		return "", errors.New("virtual path must start inside a root folder")
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	parts := strings.Split(raw, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", errors.New("path traversal ('..') is forbidden")
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return "", errors.New("virtual path must specify a root folder")
	}
	return "/" + strings.Join(cleanParts, "/"), nil
}

func sanitizeUploadRelPath(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) || strings.Contains(rel, "\\") {
		return "", errors.New("invalid upload relative path")
	}
	rel = strings.TrimSpace(strings.TrimLeft(rel, "/"))
	if rel == "" {
		return "", errors.New("empty relative file path")
	}
	parts := strings.Split(rel, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", errors.New("path traversal in upload path is forbidden")
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return "", errors.New("empty relative file path")
	}
	return strings.Join(cleanParts, "/"), nil
}

func checkSafeTargetPath(rootReal, candidateReal string) error {
	cleanRoot := filepath.Clean(rootReal)
	cleanCand := filepath.Clean(candidateReal)
	if cleanCand != cleanRoot && !strings.HasPrefix(cleanCand, cleanRoot+string(filepath.Separator)) {
		return errors.New("path escapes allowed mount root")
	}
	evalRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		evalRoot = cleanRoot
	}
	anc := cleanCand
	for {
		if _, statErr := os.Lstat(anc); statErr == nil {
			evalAnc, evalErr := filepath.EvalSymlinks(anc)
			if evalErr == nil {
				if evalAnc != evalRoot && !strings.HasPrefix(evalAnc, evalRoot+string(filepath.Separator)) {
					return errors.New("symlink target escapes allowed mount root")
				}
			}
			break
		}
		next := filepath.Dir(anc)
		if next == anc || len(next) < len(cleanRoot) {
			break
		}
		anc = next
	}
	return nil
}

func validateEntryName(name string) error {
	if name == "" || name == "." || name == ".." {
		return errors.New("invalid entry name")
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return errors.New("name cannot contain path separators")
	}
	return nil
}

func sanitizeRootSegment(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range low {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "usb"
	}
	return out
}

func sanitizeHeaderFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
}

func uniqueCopyPath(path string) string {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		stem = base
		ext = ""
	}
	for i := 1; i < 10000; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext))
}

func rootKindOrder(kind string) int {
	switch kind {
	case RootKindSharedFolder:
		return 0
	case RootKindUserHome:
		return 1
	case RootKindHomesRoot:
		return 2
	case RootKindRemote:
		return 3
	case RootKindExternal:
		return 4
	case RootKindVolumeRoot:
		return 5
	default:
		return 9
	}
}

func (m *Manager) listRemoteFileRoots(u runtime.IdentityUser, isAdmin, includeUsage bool, existing []FileRoot) []FileRoot {
	if m.rt == nil {
		return nil
	}
	raw, err := m.rt.ReadVaultFile("remote-storage.json")
	if err != nil || len(raw) == 0 {
		return nil
	}
	var configs []remotestorage.Config
	if json.Unmarshal(raw, &configs) != nil || len(configs) == 0 {
		return nil
	}
	mountedSet := make(map[string]bool)
	if entries, merr := remotestorage.ParseMountInfo(""); merr == nil {
		for _, e := range entries {
			mountedSet[filepath.Clean(e.MountPoint)] = true
		}
	} else if rawMounts, rerr := os.ReadFile("/proc/mounts"); rerr == nil {
		for _, line := range strings.Split(string(rawMounts), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				mountedSet[filepath.Clean(fields[1])] = true
			}
		}
	}

	usedVPaths := make(map[string]bool, len(existing)+2)
	usedVPaths["/home"] = true
	usedVPaths["/homes"] = true
	for _, r := range existing {
		usedVPaths[r.VirtualPath] = true
	}

	tempPrefix := filepath.Clean(os.TempDir()) + string(filepath.Separator)
	var out []FileRoot
	for _, cfg := range configs {
		if cfg.Type != remotestorage.TypeNFS || !cfg.Enabled || strings.TrimSpace(cfg.MountPath) == "" {
			continue
		}
		scopes := remotestorage.NormalizeScopes(cfg.Type, cfg.Scopes)
		if !slices.Contains(scopes, remotestorage.ScopeFiles) {
			continue
		}
		var perm string
		switch remotestorage.NormalizeFileAccess(cfg.FileAccess) {
		case remotestorage.FileAccessAdminRW:
			if !isAdmin {
				continue
			}
			perm = runtime.FolderPermReadWrite
		case remotestorage.FileAccessAdminRO:
			if !isAdmin {
				continue
			}
			perm = runtime.FolderPermReadOnly
		case remotestorage.FileAccessAllRW:
			if u.Username == "guest" {
				continue
			}
			perm = runtime.FolderPermReadWrite
		case remotestorage.FileAccessAllRO:
			if u.Username == "guest" {
				continue
			}
			perm = runtime.FolderPermReadOnly
		}

		cleanMnt := filepath.Clean(cfg.MountPath)
		isTestTempDir := strings.HasPrefix(cleanMnt, tempPrefix)
		if !mountedSet[cleanMnt] && !isTestTempDir {
			continue
		}
		if st, serr := os.Stat(cleanMnt); serr != nil || !st.IsDir() {
			continue
		}

		seg := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == 0 {
				return '-'
			}
			return r
		}, cfg.Name))
		if seg == "" || seg == "." || seg == ".." {
			seg = sanitizeRootSegment(cfg.ID)
		}
		vpath := "/" + seg
		if usedVPaths[vpath] {
			vpath = "/nfs-" + seg
		}
		if usedVPaths[vpath] {
			vpath = "/nfs-" + seg + "-" + sanitizeRootSegment(cfg.ID)
		}
		usedVPaths[vpath] = true

		var usedBytes, freeBytes uint64
		if includeUsage {
			type statRes struct {
				used, free uint64
			}
			ch := make(chan statRes, 1)
			go func(p string) {
				var st syscall.Statfs_t
				if syscall.Statfs(p, &st) == nil && st.Bsize > 0 {
					tot := st.Blocks * uint64(st.Bsize)
					fr := st.Bavail * uint64(st.Bsize)
					var us uint64
					if tot >= fr {
						us = tot - fr
					}
					ch <- statRes{used: us, free: fr}
					return
				}
				ch <- statRes{}
			}(cleanMnt)
			select {
			case r := <-ch:
				usedBytes = r.used
				freeBytes = r.free
			case <-time.After(1500 * time.Millisecond):
			}
		}

		out = append(out, FileRoot{
			ID:                "remote-" + cfg.ID,
			Name:              cfg.Name,
			Kind:              RootKindRemote,
			VirtualPath:       vpath,
			RealPath:          cleanMnt,
			Permission:        perm,
			RecycleBinEnabled: false,
			UsedBytes:         usedBytes,
			FreeBytes:         freeBytes,
			VolumeFreeBytes:   freeBytes,
		})
	}
	return out
}

func buildFileEntry(name, vpath string, fi os.FileInfo, uidCache, gidCache map[uint32]string) FileEntry {
	isDir := fi.IsDir()
	mod := fi.ModTime().UTC().Format(time.RFC3339)
	owner := "-"
	group := "-"
	created := mod
	accessed := mod
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if u, hit := uidCache[st.Uid]; hit {
			owner = u
		} else {
			uName := strconv.FormatUint(uint64(st.Uid), 10)
			if looked, lErr := user.LookupId(uName); lErr == nil && looked.Username != "" {
				uName = looked.Username
			}
			uidCache[st.Uid] = uName
			owner = uName
		}
		if g, hit := gidCache[st.Gid]; hit {
			group = g
		} else {
			gName := strconv.FormatUint(uint64(st.Gid), 10)
			if looked, lErr := user.LookupGroupId(gName); lErr == nil && looked.Name != "" {
				gName = looked.Name
			}
			gidCache[st.Gid] = gName
			group = gName
		}
		if st.Atim.Sec > 0 {
			accessed = time.Unix(st.Atim.Sec, st.Atim.Nsec).UTC().Format(time.RFC3339)
		}
		if st.Ctim.Sec > 0 {
			created = time.Unix(st.Ctim.Sec, st.Ctim.Nsec).UTC().Format(time.RFC3339)
		}
	}

	ext := strings.ToLower(filepath.Ext(name))
	isArchive := !isDir && (ext == ".zip" || ext == ".tar" || ext == ".gz" || strings.HasSuffix(strings.ToLower(name), ".tar.gz") || strings.HasSuffix(strings.ToLower(name), ".tgz"))
	fType := "File"
	if isDir {
		fType = "Folder"
	} else if ext != "" {
		fType = strings.ToUpper(strings.TrimPrefix(ext, ".")) + " File"
	}
	return FileEntry{
		Name:       name,
		Path:       vpath,
		IsDir:      isDir,
		SizeBytes:  fi.Size(),
		FileType:   fType,
		ModifiedAt: mod,
		CreatedAt:  created,
		AccessedAt: accessed,
		Mode:       fmt.Sprintf("%04o", fi.Mode().Perm()),
		Owner:      owner,
		Group:      group,
		IsArchive:  isArchive,
		IsSystem:   name == recycleDirName,
	}
}
