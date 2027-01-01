// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	cmStoragesVaultFile       = "cm-storages.json"
	cmStorageSecretsVaultFile = "cm-secrets.json"
	cmDefaultStorageID        = "cm-default"
)

// CMStoragePool describes a managed Container Manager storage pool (local, nfs, or pbs).
type CMStoragePool struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Type           string   `json:"type"` // "local" | "nfs" | "pbs"
	IsDefault      bool     `json:"is_default"`
	Enabled        bool     `json:"enabled"`
	ContentTypes   []string `json:"content_types"` // "projects" | "volumes" | "backup"
	Path           string   `json:"path,omitempty"`
	VolumeID       string   `json:"volume_id,omitempty"`
	NFSServer      string   `json:"nfs_server,omitempty"`
	NFSExport      string   `json:"nfs_export,omitempty"`
	NFSVersion     string   `json:"nfs_version,omitempty"`
	PBSServer      string   `json:"pbs_server,omitempty"`
	PBSDatastore   string   `json:"pbs_datastore,omitempty"`
	PBSNamespace   string   `json:"pbs_namespace,omitempty"`
	PBSAuthID      string   `json:"pbs_auth_id,omitempty"`
	PBSFingerprint string   `json:"pbs_fingerprint,omitempty"`
	HasSecret      bool     `json:"has_secret,omitempty"`
	Online         bool     `json:"online"`
	TotalBytes     uint64   `json:"total_bytes"`
	UsedBytes      uint64   `json:"used_bytes"`
	FreeBytes      uint64   `json:"free_bytes"`
	ProjectCount   int      `json:"project_count"`
	VolumeCount    int      `json:"volume_count"`
	BackupCount    int      `json:"backup_count"`
	Status         string   `json:"status"` // "healthy" | "offline" | "degraded" | "crashed" | "missing" | "read_only"
	ReadOnly       bool     `json:"read_only,omitempty"`
	StatusReason   string   `json:"status_reason,omitempty"`
	Error          string   `json:"error,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

// CMStoragePoolRequest creates or updates a managed Container Manager storage pool.
type CMStoragePoolRequest struct {
	ID             string   `json:"id,omitempty"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Enabled        *bool    `json:"enabled,omitempty"`
	IsDefault      *bool    `json:"is_default,omitempty"`
	ContentTypes   []string `json:"content_types,omitempty"`
	Path           string   `json:"path,omitempty"`
	VolumeID       string   `json:"volume_id,omitempty"`
	NFSServer      string   `json:"nfs_server,omitempty"`
	NFSExport      string   `json:"nfs_export,omitempty"`
	NFSVersion     string   `json:"nfs_version,omitempty"`
	PBSServer      string   `json:"pbs_server,omitempty"`
	PBSDatastore   string   `json:"pbs_datastore,omitempty"`
	PBSNamespace   string   `json:"pbs_namespace,omitempty"`
	PBSAuthID      string   `json:"pbs_auth_id,omitempty"`
	PBSFingerprint string   `json:"pbs_fingerprint,omitempty"`
	PBSSecret      string   `json:"pbs_secret,omitempty"`
}

// CMProjectMeta persists immutable UUIDs and mount backup settings inside <project_dir>/meta.json.
type CMProjectMeta struct {
	SchemaVersion int               `json:"schema_version"`
	ProjectUUID   string            `json:"project_uuid"`
	Name          string            `json:"name"`
	StorageID     string            `json:"storage_id,omitempty"`
	Services      map[string]string `json:"services,omitempty"` // service name -> service_uuid
	Mounts        []CMMountMeta     `json:"mounts,omitempty"`
	CreatedAt     string            `json:"created_at,omitempty"`
	UpdatedAt     string            `json:"updated_at,omitempty"`
}

// CMMountMeta stores per-mount UUID and Backup inclusion state.
type CMMountMeta struct {
	MountID    string `json:"mount_id"`
	Service    string `json:"service"`
	Source     string `json:"source"`
	Target     string `json:"target"`
	Type       string `json:"type"`
	VolumeUUID string `json:"volume_uuid,omitempty"`
	StorageID  string `json:"storage_id,omitempty"`
	Backup     bool   `json:"backup"`
}

// CMStorageInspectItem describes one project, volume, data dir, backup, or orphan inside a pool.
type CMStorageInspectItem struct {
	ID               string `json:"id"`
	UUID             string `json:"uuid,omitempty"`
	Name             string `json:"name"`
	Path             string `json:"path"`
	SizeBytes        uint64 `json:"size_bytes"`
	ProvisionedBytes uint64 `json:"provisioned_bytes,omitempty"`
	Project          string `json:"project,omitempty"`
	Status           string `json:"status,omitempty"`
	ContainerCount   int    `json:"container_count,omitempty"`
	Protected        bool   `json:"protected,omitempty"`
	Kind             string `json:"kind"` // "project" | "volume" | "data" | "backup" | "orphan"
	Reason           string `json:"reason,omitempty"`
	ModifiedAt       string `json:"modified_at,omitempty"`
}

// CMStorageInspectResult summarizes contents and orphaned data on a CM storage pool.
type CMStorageInspectResult struct {
	Pool             CMStoragePool          `json:"pool"`
	Projects         []CMStorageInspectItem `json:"projects"`
	Volumes          []CMStorageInspectItem `json:"volumes"`
	DataDirs         []CMStorageInspectItem `json:"data_dirs"`
	Backups          []CMStorageInspectItem `json:"backups"`
	Orphans          []CMStorageInspectItem `json:"orphans"`
	ProjectsBytes    uint64                 `json:"projects_bytes"`
	VolumesBytes     uint64                 `json:"volumes_bytes"`
	DataBytes        uint64                 `json:"data_bytes"`
	BackupsBytes     uint64                 `json:"backups_bytes"`
	OrphansBytes     uint64                 `json:"orphans_bytes"`
}

func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func existingAncestorDir(p string) string {
	cur := filepath.Clean(p)
	for cur != "" && cur != "/" {
		if fi, err := os.Stat(cur); err == nil && fi.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

// DefaultCMMountBackup returns the default backup inclusion state for a container mount.
func DefaultCMMountBackup(source, target string, readOnly bool) bool {
	src := filepath.Clean(strings.TrimSpace(source))
	tgt := filepath.Clean(strings.TrimSpace(target))
	for _, sysPath := range []string{"/etc/localtime", "/usr/share/zoneinfo", "/var/run/docker.sock", "/run/docker.sock"} {
		if src == sysPath || strings.HasPrefix(src, sysPath+"/") || tgt == sysPath {
			return false
		}
	}
	for _, sysPrefix := range []string{"/proc", "/sys", "/dev"} {
		if src == sysPrefix || strings.HasPrefix(src, sysPrefix+"/") {
			return false
		}
	}
	return true
}

func normalizeCMContentTypes(poolType string, in []string) []string {
	if strings.EqualFold(poolType, "pbs") {
		return []string{"backup"}
	}
	seen := make(map[string]bool, 3)
	out := make([]string, 0, 3)
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "projects" && c != "volumes" && c != "backup" {
			continue
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return []string{"projects", "volumes", "backup"}
	}
	return out
}

func ensureCMPoolLayout(root string) error {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	for _, sub := range []string{"projects", "volumes", "data", "backups"} {
		dir := filepath.Join(root, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if sub == "volumes" {
			_ = storage.EnsureNOCOWDir(dir)
		}
	}
	return nil
}

func (m *Manager) saveCMStoragesToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	list := make([]CMStoragePool, 0, len(m.cmStorages))
	for _, st := range m.cmStorages {
		cp := *st
		list = append(list, cp)
	}
	secDoc := struct {
		PBSSecrets map[string]string `json:"pbs_secrets"`
	}{
		PBSSecrets: make(map[string]string, len(m.cmStorageSecrets)),
	}
	for k, v := range m.cmStorageSecrets {
		secDoc.PBSSecrets[k] = v
	}
	m.cmMu.RUnlock()

	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	if raw, err := json.MarshalIndent(list, "", "  "); err != nil {
		log.Printf("puqnas-apps: marshal CM storages failed: %v", err)
	} else if werr := m.systemClient.WriteVaultFile(cmStoragesVaultFile, append(raw, '\n')); werr != nil {
		log.Printf("puqnas-apps: write CM storages vault failed: %v", werr)
	}
	if rawSec, err := json.MarshalIndent(secDoc, "", "  "); err != nil {
		log.Printf("puqnas-apps: marshal CM storage secrets failed: %v", err)
	} else if werr := m.systemClient.WriteVaultFile(cmStorageSecretsVaultFile, append(rawSec, '\n')); werr != nil {
		log.Printf("puqnas-apps: write CM storage secrets vault failed: %v", werr)
	}
}

func (m *Manager) ensureDefaultCMStoragePool(ctx context.Context) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	defPool, hasDefault := m.cmStorages[cmDefaultStorageID]
	anyDefault := false
	for _, st := range m.cmStorages {
		if st.IsDefault {
			anyDefault = true
			break
		}
	}
	defEmpty := false
	if hasDefault && defPool != nil {
		refCount := 0
		for _, p := range m.cmProjects {
			if p != nil && (p.StorageID == defPool.ID || (defPool.Path != "" && strings.HasPrefix(filepath.Clean(p.Path), filepath.Clean(defPool.Path)+"/"))) {
				refCount++
			}
		}
		for _, v := range m.cmVDisks {
			if v != nil && (v.StorageID == defPool.ID || (defPool.Path != "" && strings.HasPrefix(filepath.Clean(v.ImagePath), filepath.Clean(defPool.Path)+"/"))) {
				refCount++
			}
		}
		if refCount == 0 && defPool.VolumeID != "" {
			st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", defPool.VolumeID))
			if !st.Mounted {
				defEmpty = true
			}
		}
	}
	m.cmMu.RUnlock()

	if hasDefault && anyDefault && !defEmpty {
		return
	}

	volMount, _, volID, err := m.resolveStorageVolume(ctx, "")
	if err != nil || strings.TrimSpace(volMount) == "" {
		return
	}
	poolPath := filepath.Join(volMount, "@puq-docker-user")
	_ = ensureCMPoolLayout(poolPath)
	now := time.Now().UTC().Format(time.RFC3339)

	m.cmMu.Lock()
	if m.cmStorages == nil {
		m.cmStorages = make(map[string]*CMStoragePool)
	}
	if cur, ok := m.cmStorages[cmDefaultStorageID]; !ok {
		m.cmStorages[cmDefaultStorageID] = &CMStoragePool{
			ID:           cmDefaultStorageID,
			Name:         "Default Container Storage",
			Type:         "local",
			IsDefault:    !anyDefault,
			Enabled:      true,
			ContentTypes: []string{"projects", "volumes", "backup"},
			Path:         poolPath,
			VolumeID:     volID,
			Online:       true,
			Status:       "healthy",
			CreatedAt:    now,
			UpdatedAt:    now,
		}
	} else if defEmpty {
		cur.Path = poolPath
		cur.VolumeID = volID
		cur.Online = true
		cur.Status = "healthy"
		cur.StatusReason = ""
		cur.Error = ""
		cur.UpdatedAt = now
	}
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
}

func (m *Manager) resolveCMStoragePool(ctx context.Context, id, requiredContent string) (CMStoragePool, error) {
	m.ensureDefaultCMStoragePool(ctx)
	m.cmMu.RLock()
	st, ok := m.cmStorages[strings.TrimSpace(id)]
	if !ok {
		m.cmMu.RUnlock()
		return CMStoragePool{}, fmt.Errorf("container storage pool %q not found", id)
	}
	cp := *st
	m.cmMu.RUnlock()
	if !cp.Enabled {
		return CMStoragePool{}, fmt.Errorf("storage pool %q is disabled", cp.Name)
	}
	if requiredContent != "" && !slices.Contains(cp.ContentTypes, requiredContent) {
		return CMStoragePool{}, fmt.Errorf("storage pool %q does not allow content type %q", cp.Name, requiredContent)
	}
	if cp.Type == "nfs" || cp.Type == "local" {
		if cp.Path == "" {
			return CMStoragePool{}, fmt.Errorf("storage pool %q has no mount path", cp.Name)
		}
		if cp.Type == "nfs" && !isMountPointActive(cp.Path) {
			return CMStoragePool{}, fmt.Errorf("NFS storage pool %q is offline", cp.Name)
		}
		_ = ensureCMPoolLayout(cp.Path)
	}
	return cp, nil
}

func (m *Manager) resolveDefaultCMStoragePool(ctx context.Context, requiredContent string) (CMStoragePool, error) {
	m.ensureDefaultCMStoragePool(ctx)
	m.cmMu.RLock()
	var chosen *CMStoragePool
	for _, st := range m.cmStorages {
		if !st.Enabled {
			continue
		}
		if requiredContent != "" && !slices.Contains(st.ContentTypes, requiredContent) {
			continue
		}
		if st.IsDefault {
			cp := *st
			chosen = &cp
			break
		}
		if chosen == nil && st.Type == "local" {
			cp := *st
			chosen = &cp
		}
	}
	m.cmMu.RUnlock()
	if chosen == nil {
		return CMStoragePool{}, errors.New("no enabled Container Manager storage pool is available")
	}
	return m.resolveCMStoragePool(ctx, chosen.ID, requiredContent)
}

// reconcileCMUUIDsAndPoolsLocked non-disruptively assigns UUIDs and meta.json to existing projects & quota volumes.
func (m *Manager) reconcileCMUUIDsAndPoolsLocked() {
	changedProjects := false
	changedVDisks := false

	for _, p := range m.cmProjects {
		if p == nil {
			continue
		}
		if p.UUID == "" {
			p.UUID = newUUIDv4()
			changedProjects = true
		}
		if p.StorageID == "" {
			for _, st := range m.cmStorages {
				if st.Path != "" && strings.HasPrefix(filepath.Clean(p.Path), filepath.Clean(st.Path)+"/") {
					p.StorageID = st.ID
					p.StorageName = st.Name
					changedProjects = true
					break
				}
			}
			if p.StorageID == "" {
				if def, ok := m.cmStorages[cmDefaultStorageID]; ok {
					p.StorageID = def.ID
					p.StorageName = def.Name
					changedProjects = true
				}
			}
		}
		expectedPrefix := ""
		if st, ok := m.cmStorages[p.StorageID]; ok && st.Path != "" {
			expectedPrefix = filepath.Join(filepath.Clean(st.Path), "projects", p.UUID)
		}
		isLegacy := expectedPrefix == "" || filepath.Clean(p.Path) != expectedPrefix
		if p.LegacyPath != isLegacy {
			p.LegacyPath = isLegacy
			changedProjects = true
		}
		if p.Path != "" {
			metaPath := filepath.Join(p.Path, "meta.json")
			if _, err := os.Stat(metaPath); os.IsNotExist(err) {
				if fi, derr := os.Stat(p.Path); derr == nil && fi.IsDir() {
					_ = writeCMProjectMetaFile(p, nil)
				}
			}
		}
	}

	for _, v := range m.cmVDisks {
		if v == nil {
			continue
		}
		if v.UUID == "" {
			v.UUID = newUUIDv4()
			changedVDisks = true
		}
		if v.Backup == nil {
			b := true
			v.Backup = &b
			changedVDisks = true
		}
		if v.StorageID == "" {
			for _, st := range m.cmStorages {
				if st.Path != "" && strings.HasPrefix(filepath.Clean(v.ImagePath), filepath.Clean(st.Path)+"/") {
					v.StorageID = st.ID
					v.StorageName = st.Name
					changedVDisks = true
					break
				}
			}
		}
	}

	if changedProjects {
		go m.saveCMProjectsToVault()
	}
	if changedVDisks {
		go m.saveCMVDisksToVault()
	}
}

func readCMProjectMetaFile(projectDir string) (CMProjectMeta, bool) {
	if strings.TrimSpace(projectDir) == "" {
		return CMProjectMeta{}, false
	}
	raw, err := os.ReadFile(filepath.Join(projectDir, "meta.json"))
	if err != nil {
		return CMProjectMeta{}, false
	}
	var meta CMProjectMeta
	if json.Unmarshal(raw, &meta) != nil || meta.ProjectUUID == "" {
		return CMProjectMeta{}, false
	}
	return meta, true
}

func writeCMProjectMetaFile(proj *CMProject, visual *CMVisualModel) error {
	if proj == nil || strings.TrimSpace(proj.Path) == "" {
		return nil
	}
	meta, exists := readCMProjectMetaFile(proj.Path)
	if !exists {
		meta = CMProjectMeta{
			SchemaVersion: 1,
			ProjectUUID:   proj.UUID,
			Name:          proj.Name,
			StorageID:     proj.StorageID,
			Services:      make(map[string]string),
			CreatedAt:     proj.CreatedAt,
		}
	}
	if meta.ProjectUUID == "" {
		meta.ProjectUUID = proj.UUID
	}
	meta.Name = proj.Name
	meta.StorageID = proj.StorageID
	meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if meta.Services == nil {
		meta.Services = make(map[string]string)
	}

	if visual != nil {
		oldByKey := make(map[string]CMMountMeta, len(meta.Mounts))
		for _, mm := range meta.Mounts {
			oldByKey[mm.Service+"|"+mm.Target] = mm
		}
		var nextMounts []CMMountMeta
		for i := range visual.Services {
			svcItem := &visual.Services[i]
			if svcItem.ServiceUUID == "" {
				if existing, ok := meta.Services[svcItem.Name]; ok && existing != "" {
					svcItem.ServiceUUID = existing
				} else {
					svcItem.ServiceUUID = newUUIDv4()
				}
			}
			meta.Services[svcItem.Name] = svcItem.ServiceUUID
			for j := range svcItem.Volumes {
				mnt := &svcItem.Volumes[j]
				prev, hasPrev := oldByKey[svcItem.Name+"|"+mnt.Target]
				if mnt.MountID == "" {
					if hasPrev && prev.MountID != "" {
						mnt.MountID = prev.MountID
					} else {
						mnt.MountID = newUUIDv4()
					}
				}
				if mnt.StorageID == "" && hasPrev {
					mnt.StorageID = prev.StorageID
				}
				if mnt.VolumeUUID == "" && hasPrev {
					mnt.VolumeUUID = prev.VolumeUUID
				}
				backupVal := DefaultCMMountBackup(mnt.Source, mnt.Target, mnt.ReadOnly)
				if mnt.Backup != nil {
					backupVal = *mnt.Backup
				} else if hasPrev {
					backupVal = prev.Backup
				}
				bCopy := backupVal
				mnt.Backup = &bCopy
				nextMounts = append(nextMounts, CMMountMeta{
					MountID:    mnt.MountID,
					Service:    svcItem.Name,
					Source:     mnt.Source,
					Target:     mnt.Target,
					Type:       mnt.Type,
					VolumeUUID: mnt.VolumeUUID,
					StorageID:  mnt.StorageID,
					Backup:     backupVal,
				})
			}
		}
		meta.Mounts = nextMounts
	}

	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(proj.Path, "meta.json"), append(raw, '\n'), 0o644)
}

func (m *Manager) applyMetaToVisual(projectDir string, visual *CMVisualModel) {
	if visual == nil {
		return
	}
	meta, ok := readCMProjectMetaFile(projectDir)
	byKey := make(map[string]CMMountMeta)
	bySrcTarget := make(map[string]CMMountMeta)
	if ok {
		for _, mm := range meta.Mounts {
			byKey[mm.Service+"|"+mm.Target] = mm
			if mm.Source != "" {
				bySrcTarget[filepath.Clean(mm.Source)+"|"+mm.Target] = mm
			}
		}
	}
	for i := range visual.Services {
		s := &visual.Services[i]
		if s.ServiceUUID == "" && ok {
			s.ServiceUUID = meta.Services[s.Name]
		}
		for j := range s.Volumes {
			v := &s.Volumes[j]
			mm, found := byKey[s.Name+"|"+v.Target]
			if !found && v.Source != "" {
				mm, found = bySrcTarget[filepath.Clean(v.Source)+"|"+v.Target]
			}
			if found {
				if v.MountID == "" {
					v.MountID = mm.MountID
				}
				if v.VolumeUUID == "" {
					v.VolumeUUID = mm.VolumeUUID
				}
				if v.StorageID == "" {
					v.StorageID = mm.StorageID
				}
				b := mm.Backup
				v.Backup = &b
			} else if v.Backup == nil {
				b := DefaultCMMountBackup(v.Source, v.Target, v.ReadOnly)
				v.Backup = &b
			}
		}
	}
}

// ListCMStoragePools returns all configured Container Manager storage pools with live usage stats.
func (m *Manager) ListCMStoragePools(ctx context.Context) []CMStoragePool {
	m.ensureDefaultCMStoragePool(ctx)
	locVolByID := make(map[string]storage.StorageLocationVolumeView)
	if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
		for _, v := range locs.Volumes {
			locVolByID[v.VolumeID] = v
		}
	}
	m.cmMu.RLock()
	pools := make([]CMStoragePool, 0, len(m.cmStorages))
	for _, st := range m.cmStorages {
		pools = append(pools, *st)
	}
	projects := make([]CMProject, 0, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projects = append(projects, *p)
	}
	vdisks := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		vdisks = append(vdisks, *v)
	}
	secrets := make(map[string]string, len(m.cmStorageSecrets))
	for k, v := range m.cmStorageSecrets {
		secrets[k] = v
	}
	m.cmMu.RUnlock()

	for i := range pools {
		p := &pools[i]
		for _, proj := range projects {
			if proj.StorageID == p.ID || (p.Path != "" && strings.HasPrefix(filepath.Clean(proj.Path), filepath.Clean(p.Path)+"/")) {
				p.ProjectCount++
			}
		}
		for _, vd := range vdisks {
			if vd.StorageID == p.ID || (p.Path != "" && strings.HasPrefix(filepath.Clean(vd.ImagePath), filepath.Clean(p.Path)+"/")) {
				p.VolumeCount++
			}
		}
		if p.Type == "pbs" {
			p.Online = false
			p.Status = "offline"
			if p.Enabled {
				if bin, err := m.ensureCMPBSClient(ctx); err == nil {
					rc := pbsclient.RepoConfig{
						Server:      p.PBSServer,
						Datastore:   p.PBSDatastore,
						Namespace:   p.PBSNamespace,
						AuthID:      p.PBSAuthID,
						Fingerprint: p.PBSFingerprint,
					}
					if st, uerr := pbsclient.StatusUsage(ctx, bin, rc, secrets[p.ID]); uerr == nil {
						p.Online = true
						p.Status = "healthy"
						p.TotalBytes = st.TotalBytes
						p.UsedBytes = st.UsedBytes
						p.FreeBytes = st.AvailBytes
					} else {
						p.Error = uerr.Error()
					}
					if snaps, serr := pbsclient.ListSnapshots(ctx, bin, rc, secrets[p.ID]); serr == nil {
						for _, sn := range snaps {
							if sn.BackupType == "host" && strings.HasPrefix(sn.BackupID, "cm-") {
								p.BackupCount++
							}
						}
					}
				} else {
					p.Error = err.Error()
				}
			}
			continue
		}

		// local or nfs
		if p.Path != "" {
			volID := p.VolumeID
			if volID == "" {
				volID = storage.ExtractManagedVolumeID(p.Path)
			}
			if p.Type != "nfs" && volID != "" {
				mountRoot := filepath.Join("/mnt/volumes", volID)
				st := storage.InspectVolumeMountState(mountRoot)
				locVol, hasLoc := locVolByID[volID]
				p.ReadOnly = st.ReadOnly
				switch {
				case hasLoc && (locVol.HealthStatus == "crashed" || locVol.HealthStatus == "broken" || locVol.HealthStatus == "missing"):
					p.Online = false
					p.Status = "crashed"
					p.StatusReason = "Backing storage pool/volume is crashed"
					p.Error = p.StatusReason
				case !st.Mounted:
					p.Online = false
					p.Status = "missing"
					p.StatusReason = "Backing storage volume is not mounted"
					p.Error = p.StatusReason
				case st.ReadOnly:
					p.Online = true
					p.Status = "read_only"
					p.StatusReason = "Backing storage volume is mounted read-only (I/O error)"
					p.Error = p.StatusReason
					p.TotalBytes, p.UsedBytes, p.FreeBytes = st.TotalBytes, st.UsedBytes, st.FreeBytes
				default:
					p.Online = true
					p.Status = "healthy"
					p.StatusReason = ""
					if tot, used, free, ok := cmCachedStatfs(p.Path, 1500*time.Millisecond); ok {
						p.TotalBytes = tot
						p.UsedBytes = used
						p.FreeBytes = free
					}
				}
			} else if p.Type == "nfs" && !isMountPointActive(p.Path) {
				p.Online = false
				p.Status = "offline"
				p.Error = "NFS share is not mounted"
			} else {
				if tot, used, free, ok := cmCachedStatfs(p.Path, 1500*time.Millisecond); ok {
					p.Online = true
					if p.Type == "nfs" && storage.IsMountReadOnly(p.Path) {
						p.ReadOnly = true
						p.Status = "read_only"
						p.StatusReason = "NFS share is mounted read-only"
						p.Error = p.StatusReason
					} else {
						p.Status = "healthy"
					}
					p.TotalBytes = tot
					p.UsedBytes = used
					p.FreeBytes = free
				} else {
					p.Online = false
					p.Status = "offline"
					p.Error = "storage path unavailable"
				}
			}
			bkpDir := filepath.Join(p.Path, "backups")
			if dirs, derr := os.ReadDir(bkpDir); derr == nil {
				for _, d := range dirs {
					if !d.IsDir() {
						continue
					}
					if files, ferr := os.ReadDir(filepath.Join(bkpDir, d.Name())); ferr == nil {
						for _, f := range files {
							if strings.HasSuffix(f.Name(), ".tar.zst") {
								p.BackupCount++
							}
						}
					}
				}
			}
		}
	}

	sort.Slice(pools, func(i, j int) bool {
		if pools[i].IsDefault != pools[j].IsDefault {
			return pools[i].IsDefault
		}
		return pools[i].Name < pools[j].Name
	})
	return pools
}

// AddCMStoragePool adds a local, NFS, or PBS storage pool and syncs NFS/PBS to Remote Storage.
func (m *Manager) AddCMStoragePool(ctx context.Context, req CMStoragePoolRequest, actor string) (CMStoragePool, error) {
	m.ensureDefaultCMStoragePool(ctx)
	pool, secret, err := m.buildCMStoragePoolFromReq(ctx, "", req)
	if err != nil {
		return CMStoragePool{}, err
	}
	if (pool.Type == "nfs" || pool.Type == "pbs") && m.systemClient != nil {
		if serr := m.syncCMStorageToRemoteStorage(ctx, pool, secret); serr != nil {
			return CMStoragePool{}, serr
		}
	}
	m.cmMu.Lock()
	if pool.IsDefault {
		for _, st := range m.cmStorages {
			st.IsDefault = false
		}
	}
	m.cmStorages[pool.ID] = &pool
	if secret != "" {
		m.cmStorageSecrets[pool.ID] = secret
	}
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
	m.appendCMLog("INFO", actor, "Added Container Manager storage pool %s (%s)", pool.Name, pool.Type)
	return pool, nil
}

// UpdateCMStoragePool updates an existing Container Manager storage pool.
func (m *Manager) UpdateCMStoragePool(ctx context.Context, id string, req CMStoragePoolRequest, actor string) (CMStoragePool, error) {
	m.ensureDefaultCMStoragePool(ctx)
	pool, secret, err := m.buildCMStoragePoolFromReq(ctx, id, req)
	if err != nil {
		return CMStoragePool{}, err
	}
	if (pool.Type == "nfs" || pool.Type == "pbs") && m.systemClient != nil {
		if serr := m.syncCMStorageToRemoteStorage(ctx, pool, secret); serr != nil {
			return CMStoragePool{}, serr
		}
	}
	m.cmMu.Lock()
	if pool.IsDefault {
		for _, st := range m.cmStorages {
			st.IsDefault = false
		}
	}
	m.cmStorages[pool.ID] = &pool
	if secret != "" {
		m.cmStorageSecrets[pool.ID] = secret
	}
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
	m.appendCMLog("INFO", actor, "Updated Container Manager storage pool %s", pool.Name)
	return pool, nil
}

// SetDefaultCMStoragePool sets a pool as the default Container Manager pool.
func (m *Manager) SetDefaultCMStoragePool(id, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	target, ok := m.cmStorages[id]
	if !ok {
		m.cmMu.Unlock()
		return os.ErrNotExist
	}
	if strings.EqualFold(target.Type, "pbs") {
		m.cmMu.Unlock()
		return errors.New("PBS storage pools can only store backups and cannot be set as default project storage")
	}
	for _, st := range m.cmStorages {
		st.IsDefault = (st.ID == id)
	}
	name := target.Name
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
	m.appendCMLog("INFO", actor, "Set default Container Manager storage pool to %s", name)
	return nil
}

// DeleteCMStoragePool deletes a storage pool if no projects or quota volumes depend on it.
func (m *Manager) DeleteCMStoragePool(ctx context.Context, id, actor string) error {
	return m.DeleteCMStoragePoolWithOptions(ctx, id, actor, false)
}

// DeleteCMStoragePoolWithOptions deletes a storage pool, supporting force removal when broken/crashed.
func (m *Manager) DeleteCMStoragePoolWithOptions(ctx context.Context, id, actor string, force bool) error {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	st, ok := m.cmStorages[id]
	if !ok {
		m.cmMu.RUnlock()
		return os.ErrNotExist
	}
	cp := *st
	if cp.IsDefault && !force {
		m.cmMu.RUnlock()
		return errors.New("cannot delete the default Container Manager storage pool")
	}
	if !force {
		for _, p := range m.cmProjects {
			if p.StorageID == id || (cp.Path != "" && strings.HasPrefix(filepath.Clean(p.Path), filepath.Clean(cp.Path)+"/")) {
				m.cmMu.RUnlock()
				return fmt.Errorf("%w: storage pool %q is in use by project %q", ErrCMConflict, cp.Name, p.Name)
			}
		}
		for _, v := range m.cmVDisks {
			if v.StorageID == id || (cp.Path != "" && strings.HasPrefix(filepath.Clean(v.ImagePath), filepath.Clean(cp.Path)+"/")) {
				m.cmMu.RUnlock()
				return fmt.Errorf("%w: storage pool %q is in use by quota volume %q", ErrCMConflict, cp.Name, v.Name)
			}
		}
	}
	m.cmMu.RUnlock()

	if (cp.Type == "nfs" || cp.Type == "pbs") && m.systemClient != nil {
		_ = m.unsyncCMStorageFromRemoteStorage(ctx, id)
	}
	m.cmMu.Lock()
	delete(m.cmStorages, id)
	delete(m.cmStorageSecrets, id)
	if cp.IsDefault {
		for _, cand := range m.cmStorages {
			if cand != nil && cand.Enabled && cand.Type != "pbs" && cand.Online {
				cand.IsDefault = true
				break
			}
		}
	}
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
	m.appendCMLog("INFO", actor, "Removed Container Manager storage pool %s", cp.Name)
	return nil
}

// UpsertCMStorageFromRemote handles inbound sync from Control Panel -> Remote Storage.
func (m *Manager) UpsertCMStorageFromRemote(ctx context.Context, req CMStoragePoolRequest) (CMStoragePool, error) {
	m.ensureCMLoaded()
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return CMStoragePool{}, errors.New("storage id is required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	t := strings.ToLower(strings.TrimSpace(req.Type))
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	m.cmMu.Lock()
	prev, exists := m.cmStorages[id]
	createdAt := now
	isDefault := false
	if exists {
		createdAt = prev.CreatedAt
		isDefault = prev.IsDefault
	}
	pool := CMStoragePool{
		ID:             id,
		Name:           strings.TrimSpace(req.Name),
		Type:           t,
		IsDefault:      isDefault,
		Enabled:        enabled,
		ContentTypes:   normalizeCMContentTypes(t, req.ContentTypes),
		Path:           strings.TrimSpace(req.Path),
		NFSServer:      strings.TrimSpace(req.NFSServer),
		NFSExport:      strings.TrimSpace(req.NFSExport),
		NFSVersion:     strings.TrimSpace(req.NFSVersion),
		PBSServer:      strings.TrimSpace(req.PBSServer),
		PBSDatastore:   strings.TrimSpace(req.PBSDatastore),
		PBSNamespace:   strings.TrimSpace(req.PBSNamespace),
		PBSAuthID:      strings.TrimSpace(req.PBSAuthID),
		PBSFingerprint: strings.TrimSpace(req.PBSFingerprint),
		HasSecret:      req.PBSSecret != "" || (exists && prev.HasSecret),
		CreatedAt:      createdAt,
		UpdatedAt:      now,
	}
	if m.cmStorages == nil {
		m.cmStorages = make(map[string]*CMStoragePool)
	}
	m.cmStorages[id] = &pool
	if req.PBSSecret != "" {
		if m.cmStorageSecrets == nil {
			m.cmStorageSecrets = make(map[string]string)
		}
		m.cmStorageSecrets[id] = req.PBSSecret
	}
	m.cmMu.Unlock()
	if pool.Type == "nfs" && pool.Path != "" && isMountPointActive(pool.Path) {
		_ = ensureCMPoolLayout(pool.Path)
	}
	m.saveCMStoragesToVault()
	return pool, nil
}

// RemoveCMStorageFromRemote detaches a pool when removed from Remote Storage or ScopeContainers is unchecked.
func (m *Manager) RemoveCMStorageFromRemote(ctx context.Context, id string) error {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	st, ok := m.cmStorages[id]
	if !ok {
		m.cmMu.RUnlock()
		return nil
	}
	cp := *st
	for _, p := range m.cmProjects {
		if p.StorageID == id {
			m.cmMu.RUnlock()
			return fmt.Errorf("%w: storage pool %q is in use by project %q", ErrCMConflict, cp.Name, p.Name)
		}
	}
	for _, v := range m.cmVDisks {
		if v.StorageID == id {
			m.cmMu.RUnlock()
			return fmt.Errorf("%w: storage pool %q is in use by quota volume %q", ErrCMConflict, cp.Name, v.Name)
		}
	}
	m.cmMu.RUnlock()
	m.cmMu.Lock()
	delete(m.cmStorages, id)
	delete(m.cmStorageSecrets, id)
	if cp.IsDefault {
		for _, cand := range m.cmStorages {
			if cand != nil && cand.Enabled && cand.Type != "pbs" && cand.Online {
				cand.IsDefault = true
				break
			}
		}
	}
	m.cmMu.Unlock()
	m.saveCMStoragesToVault()
	return nil
}

func (m *Manager) buildCMStoragePoolFromReq(ctx context.Context, existingID string, req CMStoragePoolRequest) (CMStoragePool, string, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return CMStoragePool{}, "", errors.New("storage pool name is required")
	}
	t := strings.ToLower(strings.TrimSpace(req.Type))
	if t != "local" && t != "nfs" && t != "pbs" {
		return CMStoragePool{}, "", errors.New("type must be local, nfs, or pbs")
	}
	id := strings.TrimSpace(existingID)
	if id == "" {
		id = strings.TrimSpace(req.ID)
	}
	if id == "" {
		id = randomCMID("cmst")
	}
	now := time.Now().UTC().Format(time.RFC3339)

	m.cmMu.RLock()
	prev, exists := m.cmStorages[id]
	prevSecret := m.cmStorageSecrets[id]
	m.cmMu.RUnlock()

	createdAt := now
	isDefault := false
	enabled := true
	if exists {
		createdAt = prev.CreatedAt
		isDefault = prev.IsDefault
		enabled = prev.Enabled
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	if t == "pbs" {
		isDefault = false
	}

	pool := CMStoragePool{
		ID:           id,
		Name:         name,
		Type:         t,
		IsDefault:    isDefault,
		Enabled:      enabled,
		ContentTypes: normalizeCMContentTypes(t, req.ContentTypes),
		CreatedAt:    createdAt,
		UpdatedAt:    now,
	}

	switch t {
	case "local":
		if strings.TrimSpace(req.Path) != "" {
			clean, err := ValidateUserProjectPath(req.Path)
			if err != nil {
				return CMStoragePool{}, "", err
			}
			pool.Path = clean
			pool.VolumeID = strings.TrimSpace(req.VolumeID)
		} else {
			volMount, _, volID, err := m.resolveStorageVolume(ctx, req.VolumeID)
			if err != nil {
				return CMStoragePool{}, "", err
			}
			pool.VolumeID = volID
			pool.Path = filepath.Join(volMount, "@puq-docker-user", "pools", id)
		}
		if err := ensureCMPoolLayout(pool.Path); err != nil {
			return CMStoragePool{}, "", err
		}
	case "nfs":
		pool.NFSServer = strings.TrimSpace(req.NFSServer)
		pool.NFSExport = strings.TrimSpace(req.NFSExport)
		pool.NFSVersion = strings.TrimSpace(req.NFSVersion)
		if pool.NFSServer == "" || pool.NFSExport == "" {
			return CMStoragePool{}, "", errors.New("nfs_server and nfs_export are required")
		}
		pool.Path = filepath.Join("/mnt/puq-remote", id)
	case "pbs":
		pool.PBSServer = strings.TrimSpace(req.PBSServer)
		pool.PBSDatastore = strings.TrimSpace(req.PBSDatastore)
		pool.PBSNamespace = strings.TrimSpace(req.PBSNamespace)
		pool.PBSAuthID = strings.TrimSpace(req.PBSAuthID)
		pool.PBSFingerprint = strings.TrimSpace(req.PBSFingerprint)
		if pool.PBSServer == "" || pool.PBSDatastore == "" || pool.PBSAuthID == "" {
			return CMStoragePool{}, "", errors.New("pbs_server, pbs_datastore, and pbs_auth_id are required")
		}
	}
	secret := strings.TrimSpace(req.PBSSecret)
	if secret == "" {
		secret = prevSecret
	}
	pool.HasSecret = secret != ""
	return pool, secret, nil
}

func (m *Manager) syncCMStorageToRemoteStorage(ctx context.Context, pool CMStoragePool, secret string) error {
	payload := remotestorage.AddRequest{
		ID:             pool.ID,
		Name:           pool.Name,
		Type:           remotestorage.Type(pool.Type),
		Enabled:        &pool.Enabled,
		Scopes:         []string{remotestorage.ScopeContainers},
		CMContentTypes: pool.ContentTypes,
		Server:         pool.NFSServer,
		Export:         pool.NFSExport,
		NFSVersion:     pool.NFSVersion,
		MountPath:      pool.Path,
	}
	if pool.Type == "pbs" {
		payload.Server = pool.PBSServer
		payload.Datastore = pool.PBSDatastore
		payload.Namespace = pool.PBSNamespace
		payload.AuthID = pool.PBSAuthID
		payload.Fingerprint = pool.PBSFingerprint
		payload.MountPath = ""
		payload.Secret = secret
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/remote-storage/from-cm", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := svc.NewUnixHTTPClient(runtime.DefaultSystemSocket, 15*time.Second)
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sync storage with Remote Storage failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("Remote Storage sync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (m *Manager) unsyncCMStorageFromRemoteStorage(ctx context.Context, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://unix/internal/v1/remote-storage/from-cm/"+id, nil)
	if err != nil {
		return err
	}
	client := svc.NewUnixHTTPClient(runtime.DefaultSystemSocket, 15*time.Second)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	return nil
}

func dirSizeBytes(path string) uint64 {
	var total uint64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += uint64(info.Size())
		}
		return nil
	})
	return total
}

// InspectCMStoragePool returns detailed contents and orphan analysis for a CM storage pool.
func (m *Manager) InspectCMStoragePool(ctx context.Context, id string) (CMStorageInspectResult, error) {
	pools := m.ListCMStoragePools(ctx)
	var target *CMStoragePool
	for i := range pools {
		if pools[i].ID == id {
			target = &pools[i]
			break
		}
	}
	if target == nil {
		return CMStorageInspectResult{}, os.ErrNotExist
	}
	res := CMStorageInspectResult{
		Pool:     *target,
		Projects: []CMStorageInspectItem{},
		Volumes:  []CMStorageInspectItem{},
		DataDirs: []CMStorageInspectItem{},
		Backups:  []CMStorageInspectItem{},
		Orphans:  []CMStorageInspectItem{},
	}
	if target.Type == "pbs" || target.Path == "" {
		return res, nil
	}

	m.cmMu.RLock()
	projByUUID := make(map[string]*CMProject, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projByUUID[p.UUID] = p
	}
	vdByUUID := make(map[string]*CMQuotaVolume, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		vdByUUID[v.UUID] = v
	}
	m.cmMu.RUnlock()

	if ents, err := os.ReadDir(filepath.Join(target.Path, "projects")); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if strings.HasPrefix(e.Name(), ".cm-relocate-") && strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			full := filepath.Join(target.Path, "projects", e.Name())
			sz := dirSizeBytes(full)
			modAt := ""
			if info, ierr := e.Info(); ierr == nil {
				modAt = info.ModTime().UTC().Format(time.RFC3339)
			}
			if p, ok := projByUUID[e.Name()]; ok {
				projSt := p.Status
				if projSt == "" {
					projSt = "stopped"
				}
				res.Projects = append(res.Projects, CMStorageInspectItem{
					ID: p.ID, UUID: e.Name(), Name: p.Name, Path: full, SizeBytes: sz,
					Status: projSt, Kind: "project", ModifiedAt: modAt,
				})
				res.ProjectsBytes += sz
			} else {
				res.Orphans = append(res.Orphans, CMStorageInspectItem{
					ID: e.Name(), UUID: e.Name(), Name: e.Name(), Path: full, SizeBytes: sz,
					Status: "orphan", Kind: "orphan", Reason: "unregistered project directory", ModifiedAt: modAt,
				})
				res.OrphansBytes += sz
			}
		}
	}

	if ents, err := os.ReadDir(filepath.Join(target.Path, "volumes")); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			full := filepath.Join(target.Path, "volumes", e.Name())
			sz := dirSizeBytes(full)
			modAt := ""
			if info, ierr := e.Info(); ierr == nil {
				modAt = info.ModTime().UTC().Format(time.RFC3339)
			}
			if v, ok := vdByUUID[e.Name()]; ok {
				vSt := v.Status
				if vSt == "" {
					vSt = "unmounted"
				}
				res.Volumes = append(res.Volumes, CMStorageInspectItem{
					ID: v.ID, UUID: e.Name(), Name: v.Name, Project: v.ProjectName, Path: full,
					SizeBytes: sz, ProvisionedBytes: v.QuotaBytes,
					Status: vSt, Kind: "volume", ModifiedAt: modAt,
				})
				res.VolumesBytes += sz
			} else {
				res.Orphans = append(res.Orphans, CMStorageInspectItem{
					ID: e.Name(), UUID: e.Name(), Name: e.Name(), Path: full, SizeBytes: sz,
					Status: "orphan", Kind: "orphan", Reason: "unregistered quota volume directory", ModifiedAt: modAt,
				})
				res.OrphansBytes += sz
			}
		}
	}

	if ents, err := os.ReadDir(filepath.Join(target.Path, "data")); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			full := filepath.Join(target.Path, "data", e.Name())
			sz := dirSizeBytes(full)
			modAt := ""
			if info, ierr := e.Info(); ierr == nil {
				modAt = info.ModTime().UTC().Format(time.RFC3339)
			}
			if p, ok := projByUUID[e.Name()]; ok {
				res.DataDirs = append(res.DataDirs, CMStorageInspectItem{
					ID: p.ID, UUID: e.Name(), Name: p.Name, Path: full, SizeBytes: sz,
					Status: p.Status, Kind: "data", ModifiedAt: modAt,
				})
				res.DataBytes += sz
			} else {
				res.Orphans = append(res.Orphans, CMStorageInspectItem{
					ID: e.Name(), UUID: e.Name(), Name: e.Name(), Path: full, SizeBytes: sz,
					Status: "orphan", Kind: "orphan", Reason: "unregistered project data directory", ModifiedAt: modAt,
				})
				res.OrphansBytes += sz
			}
		}
	}

	_ = filepath.WalkDir(target.Path, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == target.Path {
			return nil
		}
		name := d.Name()
		isTempArtifact := strings.HasSuffix(name, ".part") ||
			strings.HasSuffix(name, ".tmp") ||
			strings.Contains(name, ".puqtmp") ||
			strings.HasPrefix(name, ".cm-relocate-") ||
			strings.HasPrefix(name, ".cm-move-") ||
			strings.HasPrefix(name, ".cm-import-") ||
			strings.HasPrefix(name, ".backup-tmp-")
		if isTempArtifact {
			// Skip active in-flight relocation/backup staging files so they do not appear as orphans mid-transfer.
			if (strings.HasPrefix(name, ".cm-relocate-") || strings.HasPrefix(name, ".cm-move-")) && m.hasActiveCMTransferOnPool(target.ID) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			var sz uint64
			modAt := ""
			if d.IsDir() {
				sz = dirSizeBytes(path)
			} else if info, ierr := d.Info(); ierr == nil {
				sz = uint64(info.Size())
				modAt = info.ModTime().UTC().Format(time.RFC3339)
			}
			res.Orphans = append(res.Orphans, CMStorageInspectItem{
				ID: name, Name: name, Path: path, SizeBytes: sz, Status: "temp",
				Kind: "orphan", Reason: "incomplete temporary artifact", ModifiedAt: modAt,
			})
			res.OrphansBytes += sz
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() && strings.HasPrefix(filepath.Clean(path), filepath.Clean(filepath.Join(target.Path, "backups"))+string(filepath.Separator)) && strings.HasSuffix(name, ".tar.zst") {
			if info, ierr := d.Info(); ierr == nil {
				sz := uint64(info.Size())
				res.Backups = append(res.Backups, CMStorageInspectItem{
					ID: strings.TrimSuffix(name, ".tar.zst"), Name: name, Path: path, SizeBytes: sz, Kind: "backup",
					ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
				})
				res.BackupsBytes += sz
			}
		}
		return nil
	})
	sort.Slice(res.Projects, func(i, j int) bool {
		li, lj := strings.ToLower(res.Projects[i].Name), strings.ToLower(res.Projects[j].Name)
		if li != lj {
			return li < lj
		}
		return res.Projects[i].Path < res.Projects[j].Path
	})
	sort.Slice(res.Volumes, func(i, j int) bool {
		li, lj := strings.ToLower(res.Volumes[i].Name), strings.ToLower(res.Volumes[j].Name)
		if li != lj {
			return li < lj
		}
		return res.Volumes[i].Path < res.Volumes[j].Path
	})
	sort.Slice(res.DataDirs, func(i, j int) bool {
		li, lj := strings.ToLower(res.DataDirs[i].Name), strings.ToLower(res.DataDirs[j].Name)
		if li != lj {
			return li < lj
		}
		return res.DataDirs[i].Path < res.DataDirs[j].Path
	})
	sort.Slice(res.Backups, func(i, j int) bool {
		if res.Backups[i].ModifiedAt != res.Backups[j].ModifiedAt {
			return res.Backups[i].ModifiedAt > res.Backups[j].ModifiedAt
		}
		li, lj := strings.ToLower(res.Backups[i].Name), strings.ToLower(res.Backups[j].Name)
		if li != lj {
			return li < lj
		}
		return res.Backups[i].Path < res.Backups[j].Path
	})
	sort.Slice(res.Orphans, func(i, j int) bool {
		li, lj := strings.ToLower(res.Orphans[i].Name), strings.ToLower(res.Orphans[j].Name)
		if li != lj {
			return li < lj
		}
		return res.Orphans[i].Path < res.Orphans[j].Path
	})
	return res, nil
}

func (m *Manager) hasActiveCMTransferOnPool(poolID string) bool {
	m.cmOpsMu.RLock()
	defer m.cmOpsMu.RUnlock()
	for _, st := range m.cmOps {
		snap := st.snapshot()
		if snap.Status != "queued" && snap.Status != "running" {
			continue
		}
		if (snap.Kind == "project_relocate" || snap.Kind == "backup_move" || snap.Kind == "project_backup") &&
			(snap.DestPath == poolID || snap.SourcePath == poolID) {
			return true
		}
	}
	return false
}

// CleanupCMStorageOrphans removes verified orphaned paths inside a CM storage pool.
func (m *Manager) CleanupCMStorageOrphans(ctx context.Context, id string, paths []string, actor string) (int, uint64, error) {
	return m.CleanupCMStorageOrphansWithProgress(ctx, id, paths, actor, nil)
}

// CleanupCMStorageOrphansWithProgress removes verified orphaned paths inside a CM storage pool with progress updates.
func (m *Manager) CleanupCMStorageOrphansWithProgress(ctx context.Context, id string, paths []string, actor string, onProgress func(phase string, pct float64)) (int, uint64, error) {
	ins, err := m.InspectCMStoragePool(ctx, id)
	if err != nil {
		return 0, 0, err
	}
	allowed := make(map[string]CMStorageInspectItem, len(ins.Orphans))
	for _, o := range ins.Orphans {
		allowed[filepath.Clean(o.Path)] = o
	}
	if len(paths) == 0 {
		for p := range allowed {
			paths = append(paths, p)
		}
		sort.Strings(paths)
	}
	removed := 0
	var freed uint64
	total := len(paths)
	for idx, raw := range paths {
		clean := filepath.Clean(strings.TrimSpace(raw))
		item, ok := allowed[clean]
		if !ok {
			continue
		}
		if onProgress != nil {
			pct := float64(idx*100) / float64(max(1, total))
			onProgress(fmt.Sprintf("Deleting %s...", filepath.Base(clean)), pct)
		}
		if rerr := os.RemoveAll(clean); rerr != nil {
			return removed, freed, fmt.Errorf("remove orphan %s: %w", clean, rerr)
		}
		removed++
		freed += item.SizeBytes
	}
	if onProgress != nil {
		onProgress("Completed", 100)
	}
	m.appendCMLog("INFO", actor, "Cleaned up %d orphan(s) (%d MiB) on pool %s", removed, freed/(1024*1024), ins.Pool.Name)
	return removed, freed, nil
}

// RelocateUserProjectWithProgress moves a Compose project (and optionally its quota volumes) to targetStorageID.
func (m *Manager) RelocateUserProjectWithProgress(
	ctx context.Context,
	id, targetStorageID string,
	includeVolumes bool,
	actor string,
	onProgress func(phase string, pct float64),
) (CMProject, error) {
	pool, err := m.resolveCMStoragePool(ctx, targetStorageID, "projects")
	if err != nil {
		return CMProject{}, err
	}
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMProject{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()
	if proj.UUID == "" {
		proj.UUID = newUUIDv4()
	}

	targetProjDir := filepath.Join(pool.Path, "projects", proj.UUID)
	if filepath.Clean(proj.Path) == filepath.Clean(targetProjDir) {
		return proj, nil
	}
	if _, err := os.Stat(targetProjDir); err == nil {
		return CMProject{}, fmt.Errorf("target project directory %s already exists", targetProjDir)
	}

	if onProgress != nil {
		onProgress("Checking storage capacity...", 5)
	}
	projBytes := dirSizeBytes(proj.Path)
	type vdMovePlan struct {
		ID            string
		OrigStorageID string
		OrigVolumeID  string
	}
	var vdPlans []vdMovePlan
	var vdBytes uint64
	if includeVolumes {
		m.cmMu.RLock()
		for vid, v := range m.cmVDisks {
			if v.ProjectID == proj.ID || strings.EqualFold(v.ProjectName, proj.Name) {
				vdPlans = append(vdPlans, vdMovePlan{
					ID:            vid,
					OrigStorageID: v.StorageID,
					OrigVolumeID:  v.VolumeID,
				})
				vdBytes += v.QuotaBytes
			}
		}
		m.cmMu.RUnlock()
	}
	if _, _, freeBytes, ok := cmCachedStatfs(pool.Path, 2*time.Second); ok {
		if freeBytes < projBytes+vdBytes+64*1024*1024 {
			return CMProject{}, fmt.Errorf("insufficient free space on %s", pool.Name)
		}
	}

	wasRunning := false
	if m.engine != nil {
		rows, _ := m.engine.ListContainers(ctx, false, "")
		slug := composeProjectName(proj.Name)
		for _, r := range rows {
			if strings.EqualFold(r.Labels["com.docker.compose.project"], slug) || strings.EqualFold(r.Labels["puqnas.project"], proj.Name) {
				wasRunning = true
				break
			}
		}
	}

	if wasRunning && m.engine != nil {
		if onProgress != nil {
			onProgress("Stopping project containers...", 15)
		}
		if cerr := m.engine.ComposeDown(ctx, composeProjectName(proj.Name), proj.ComposeFile, false); cerr != nil {
			return CMProject{}, fmt.Errorf("stop project before relocate: %w", cerr)
		}
	}

	if onProgress != nil {
		onProgress("Copying project files to "+pool.Name+"...", 35)
	}
	if err := os.MkdirAll(filepath.Dir(targetProjDir), 0o755); err != nil {
		return CMProject{}, err
	}
	stageProjDir := filepath.Join(pool.Path, "projects", ".cm-relocate-"+proj.UUID+".tmp")
	_ = os.RemoveAll(stageProjDir)
	if out, cerr := exec.CommandContext(ctx, "cp", "-a", proj.Path, stageProjDir).CombinedOutput(); cerr != nil {
		_ = os.RemoveAll(stageProjDir)
		if wasRunning && m.engine != nil {
			_ = m.engine.ComposeStream(context.Background(), composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, nil, "up", "-d", "--remove-orphans")
		}
		return CMProject{}, fmt.Errorf("copy project files: %w (%s)", cerr, strings.TrimSpace(string(out)))
	}

	// Relocate associated Quota Volumes if requested.
	if includeVolumes && len(vdPlans) > 0 {
		var moved []vdMovePlan
		for idx, plan := range vdPlans {
			if onProgress != nil {
				onProgress(fmt.Sprintf("Moving quota volume %d/%d...", idx+1, len(vdPlans)), 55+float64(idx*25)/float64(max(1, len(vdPlans))))
			}
			if _, merr := m.MoveQuotaVolumeWithProgress(ctx, plan.ID, MoveQuotaVolumeRequest{
				ProjectName: proj.Name,
				StorageID:   pool.ID,
			}, actor, nil); merr != nil {
				_ = os.RemoveAll(stageProjDir)
				var rollbackErrs []string
				for rIdx := len(moved) - 1; rIdx >= 0; rIdx-- {
					prev := moved[rIdx]
					if _, rerr := m.MoveQuotaVolumeWithProgress(context.Background(), prev.ID, MoveQuotaVolumeRequest{
						ProjectName: proj.Name,
						StorageID:   prev.OrigStorageID,
						VolumeID:    prev.OrigVolumeID,
					}, actor, nil); rerr != nil {
						m.appendCMLogScoped("ERROR", actor, proj.Name, "", "Rollback quota volume %s failed: %v", prev.ID, rerr)
						rollbackErrs = append(rollbackErrs, fmt.Sprintf("%s: %v", prev.ID, rerr))
					}
				}
				if wasRunning && m.engine != nil {
					_ = m.engine.ComposeStream(context.Background(), composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, nil, "up", "-d", "--remove-orphans")
				}
				if len(rollbackErrs) > 0 {
					return CMProject{}, fmt.Errorf("relocate quota volume %s: %w (rollback errors: %s)", plan.ID, merr, strings.Join(rollbackErrs, "; "))
				}
				return CMProject{}, fmt.Errorf("relocate quota volume %s: %w", plan.ID, merr)
			}
			moved = append(moved, plan)
		}
	}

	if err := os.Rename(stageProjDir, targetProjDir); err != nil {
		_ = os.RemoveAll(stageProjDir)
		return CMProject{}, fmt.Errorf("finalize relocated project directory: %w", err)
	}

	oldPath := proj.Path
	proj.Path = targetProjDir
	proj.ComposeFile = filepath.Join(targetProjDir, filepath.Base(proj.ComposeFile))
	if proj.EnvFile != "" {
		proj.EnvFile = filepath.Join(targetProjDir, ".env")
	}
	proj.StorageID = pool.ID
	proj.StorageName = pool.Name
	proj.VolumeID = pool.VolumeID
	proj.PathMode = "pool"
	proj.LegacyPath = false
	proj.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	_ = writeCMProjectMetaFile(&proj, nil)

	m.cmMu.Lock()
	m.cmProjects[proj.ID] = &proj
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()

	if wasRunning && m.engine != nil {
		if onProgress != nil {
			onProgress("Starting relocated project...", 88)
		}
		if serr := m.engine.ComposeStream(ctx, composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, nil, "up", "-d", "--remove-orphans", "--pull=missing"); serr != nil {
			m.appendCMLogScoped("WARN", actor, proj.Name, "", "Relocated project %s, but restart failed: %v", proj.Name, serr)
		}
	}

	if oldPath != "" && filepath.Clean(oldPath) != filepath.Clean(targetProjDir) {
		if _, err := ValidateUserProjectPath(oldPath); err == nil {
			_ = os.RemoveAll(oldPath)
		}
	}
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Relocated project %s to storage pool %s (%s)", proj.Name, pool.Name, targetProjDir)
	return proj, nil
}

func (m *Manager) ensureCMPBSClient(ctx context.Context) (string, error) {
	dir, err := m.resolveCMPBSInstallDir(ctx)
	if err != nil {
		return "", err
	}
	return pbsclient.EnsureInstalled(ctx, dir)
}

func (m *Manager) resolveCMPBSInstallDir(ctx context.Context) (string, error) {
	if locs, err := m.FetchStorageLocations(ctx); err == nil {
		for _, r := range locs.Roles {
			if r.Role == storage.RoleSystemApps && r.FullPath != "" && r.Status == "configured" {
				return filepath.Join(r.FullPath, "packages", "pbs-client"), nil
			}
		}
	}
	return pbsclient.ResolveFallbackInstallDir()
}

// unused helper guard for build tags
var _ = providers.BuildPBSRepositorySpec

type cmStatfsEntry struct {
	total uint64
	used  uint64
	free  uint64
	at    time.Time
}

var (
	cmStatfsMu    sync.Mutex
	cmStatfsCache = make(map[string]cmStatfsEntry)
)

func cmCachedStatfs(path string, timeout time.Duration) (total, used, free uint64, ok bool) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return 0, 0, 0, false
	}
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	cmStatfsMu.Lock()
	cached, hasCached := cmStatfsCache[clean]
	cmStatfsMu.Unlock()
	if hasCached && time.Since(cached.at) < 5*time.Second {
		return cached.total, cached.used, cached.free, true
	}

	type statRes struct {
		total uint64
		used  uint64
		free  uint64
		ok    bool
	}
	ch := make(chan statRes, 1)
	go func() {
		var st syscall.Statfs_t
		if err := syscall.Statfs(clean, &st); err != nil || st.Bsize <= 0 {
			ch <- statRes{}
			return
		}
		tot := st.Blocks * uint64(st.Bsize)
		fr := st.Bavail * uint64(st.Bsize)
		avail := st.Bfree * uint64(st.Bsize)
		var us uint64
		if tot >= avail {
			us = tot - avail
		}
		ch <- statRes{total: tot, used: us, free: fr, ok: true}
	}()
	select {
	case res := <-ch:
		if res.ok {
			cmStatfsMu.Lock()
			cmStatfsCache[clean] = cmStatfsEntry{total: res.total, used: res.used, free: res.free, at: time.Now()}
			cmStatfsMu.Unlock()
			return res.total, res.used, res.free, true
		}
	case <-time.After(timeout):
		if hasCached {
			return cached.total, cached.used, cached.free, true
		}
		if isMountPointActive(clean) {
			return 0, 0, 0, true
		}
	}
	return 0, 0, 0, false
}
