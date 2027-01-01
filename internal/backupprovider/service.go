// SPDX-License-Identifier: GPL-3.0-or-later

package backupprovider

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/fsutil"
	"github.com/puqcloud/puq-nas/internal/sysexec"
	"github.com/puqcloud/puq-nas/internal/version"
)

// ServiceConfig wires UDS clients to PUQ-NAS subsystems.
type ServiceConfig struct {
	SystemClient  *http.Client
	StorageClient *http.Client
	VMClient      *http.Client
	AppsClient    *http.Client
	Tokens        *TokenStore
	StagingRoot   string
}

type preparedSnapshot struct {
	Ref          string
	Provider     ProviderType
	TargetID     string
	Target       Target
	Mode         ConsistencyMode
	SourcePath   string
	StagingSnap  string
	FormatHint   string
	ExpiresAt    time.Time
	VMUUID       string
	VMQGAFrozen  bool
	VMWasStopped bool
	VMWasPaused  bool
	ExternalOpID string
	TotalBytes   int64
	finishOnce   sync.Once
	Cleanup      func(context.Context)
}

func (s *Service) beginBackupStreamOp(ctx context.Context, ps *preparedSnapshot) {
	if ps == nil {
		return
	}
	ps.TotalBytes = ps.Target.SizeBytes
	switch {
	case ps.Provider == ProviderVMM && ps.Target.Kind != "vm_backup" && s.cfg.VMClient != nil:
		vmUUID, _ := ps.Target.Metadata["vm_uuid"].(string)
		if strings.TrimSpace(vmUUID) == "" {
			vmUUID = strings.TrimPrefix(ps.TargetID, "vmm-")
		}
		var out struct {
			OpID string `json:"op_id"`
		}
		if _, err := s.callInternalJSON(ctx, s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/backup-stream/begin", map[string]any{
			"vm_uuid":     vmUUID,
			"total_bytes": ps.Target.SizeBytes,
			"actor":       "backup-center",
		}, &out); err == nil && out.OpID != "" {
			ps.ExternalOpID = out.OpID
		}
	case ps.Provider == ProviderCM && ps.Target.Kind == "cm_project" && s.cfg.AppsClient != nil:
		projID, _ := ps.Target.Metadata["project_id"].(string)
		projUUID, _ := ps.Target.Metadata["project_uuid"].(string)
		var out struct {
			OpID string `json:"op_id"`
		}
		if _, err := s.callInternalJSON(ctx, s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/backup-stream/begin", map[string]any{
			"project_id":   projID,
			"project_uuid": projUUID,
			"name":         ps.Target.Name,
			"total_bytes":  ps.Target.SizeBytes,
			"actor":        "backup-center",
		}, &out); err == nil && out.OpID != "" {
			ps.ExternalOpID = out.OpID
		}
	}
}

func (s *Service) updateBackupStreamOp(ctx context.Context, ps *preparedSnapshot, phase string, pct float64, bytesDone, bytesTotal int64, line string) {
	if ps == nil || strings.TrimSpace(ps.ExternalOpID) == "" {
		return
	}
	if bytesTotal <= 0 {
		bytesTotal = ps.TotalBytes
	}
	switch {
	case ps.Provider == ProviderVMM && s.cfg.VMClient != nil:
		_, _ = s.callInternalJSON(ctx, s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/backup-stream/progress", map[string]any{
			"op_id":       ps.ExternalOpID,
			"phase":       phase,
			"percent":     pct,
			"bytes_done":  bytesDone,
			"bytes_total": bytesTotal,
			"line":        line,
		}, nil)
	case ps.Provider == ProviderCM && s.cfg.AppsClient != nil:
		_, _ = s.callInternalJSON(ctx, s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/backup-stream/progress", map[string]any{
			"op_id":       ps.ExternalOpID,
			"phase":       phase,
			"percent":     pct,
			"bytes_done":  bytesDone,
			"bytes_total": bytesTotal,
		}, nil)
	}
}

func (s *Service) finishBackupStreamOp(ctx context.Context, ps *preparedSnapshot, success bool, errMsg string) {
	if ps == nil || strings.TrimSpace(ps.ExternalOpID) == "" {
		return
	}
	ps.finishOnce.Do(func() {
		switch {
		case ps.Provider == ProviderVMM && s.cfg.VMClient != nil:
			vmUUID := ps.VMUUID
			if vmUUID == "" {
				vmUUID, _ = ps.Target.Metadata["vm_uuid"].(string)
			}
			_, _ = s.callInternalJSON(ctx, s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/backup-stream/finish", map[string]any{
				"op_id":   ps.ExternalOpID,
				"vm_uuid": vmUUID,
				"success": success,
				"error":   errMsg,
				"actor":   "backup-center",
			}, nil)
		case ps.Provider == ProviderCM && s.cfg.AppsClient != nil:
			projID, _ := ps.Target.Metadata["project_id"].(string)
			_, _ = s.callInternalJSON(ctx, s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/backup-stream/finish", map[string]any{
				"op_id":      ps.ExternalOpID,
				"project_id": projID,
				"success":    success,
				"error":      errMsg,
				"actor":      "backup-center",
			}, nil)
		}
	})
}

// Service implements Universal Backup Provider API v1 across Shares, VMM, CM, and PUQ Apps.
type Service struct {
	cfg       ServiceConfig
	mu        sync.Mutex
	snapshots map[string]*preparedSnapshot
}

// NewService constructs a Backup Provider v1 Service.
func NewService(cfg ServiceConfig) *Service {
	if strings.TrimSpace(cfg.StagingRoot) == "" {
		cfg.StagingRoot = "/run/puqnas/backup-provider-staging"
	}
	return &Service{
		cfg:       cfg,
		snapshots: make(map[string]*preparedSnapshot),
	}
}

func newRefID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// Capabilities returns Backup Provider API v1 metadata.
func (s *Service) Capabilities() Capabilities {
	return Capabilities{
		ProviderType:         ProviderAll,
		APIVersion:           APIVersion,
		MinCompatibleVersion: MinCompatibleVersion,
		SupportedModes: []string{
			"snapshot", "stop", "suspend",
			"btrfs_send", "delta_stream", "delta_v2",
			"restore_in_place", "restore_clone",
			"cross_volume", "existing_backups",
		},
		MaxConcurrentSnapshots: 4,
	}
}

// PairWithCredentials validates admin credentials via puqnas-system and issues a scoped Bearer token.
func (s *Service) PairWithCredentials(ctx context.Context, req PairRequest) (PairResponse, int, error) {
	if s.cfg.SystemClient == nil || s.cfg.Tokens == nil {
		return PairResponse{}, http.StatusServiceUnavailable, errors.New("system authentication unavailable")
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		return PairResponse{}, http.StatusBadRequest, errors.New("username and password are required")
	}
	loginBody, _ := json.Marshal(map[string]any{
		"username": username,
		"password": req.Password,
		"otp_code": strings.TrimSpace(req.OTPCode),
	})
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/auth/login", bytes.NewReader(loginBody))
	if err != nil {
		return PairResponse{}, http.StatusInternalServerError, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	res, err := s.cfg.SystemClient.Do(hreq)
	if err != nil {
		return PairResponse{}, http.StatusBadGateway, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 256*1024))
	if res.StatusCode != http.StatusOK {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errObj)
		msg := strings.TrimSpace(errObj.Error)
		if msg == "" {
			msg = fmt.Sprintf("authentication failed (HTTP %d)", res.StatusCode)
		}
		return PairResponse{}, http.StatusUnauthorized, errors.New(msg)
	}
	var loginRes struct {
		Authenticated bool `json:"authenticated"`
		State         struct {
			Username string `json:"username"`
			IsAdmin  bool   `json:"is_admin"`
			Role     string `json:"role"`
		} `json:"state"`
	}
	if err := json.Unmarshal(raw, &loginRes); err != nil || !loginRes.Authenticated {
		return PairResponse{}, http.StatusUnauthorized, errors.New("authentication rejected")
	}
	if !loginRes.State.IsAdmin && loginRes.State.Role != "admin" {
		return PairResponse{}, http.StatusForbidden, errors.New("administrator privileges required for remote backup pairing")
	}

	info, plain, err := s.cfg.Tokens.IssueToken(req.ClientName, loginRes.State.Username)
	if err != nil {
		return PairResponse{}, http.StatusInternalServerError, err
	}
	hostname, _ := os.Hostname()
	return PairResponse{
		TokenID:       info.ID,
		Token:         plain,
		Hostname:      hostname,
		Version:       version.Current().OSVersion,
		TLSCertSHA256: s.cfg.Tokens.ServerTLSSHA256(),
	}, http.StatusCreated, nil
}

// ListTargets returns backupable targets across requested providers with strict RBAC enforcement.
func (s *Service) ListTargets(ctx context.Context, provider ProviderType, ownerUID uint32, includeBackups bool) ([]Target, int, error) {
	ownerUID = s.normalizeAdminUID(ctx, ownerUID)
	if provider == "" {
		provider = ProviderAll
	}
	if ownerUID != 0 {
		switch provider {
		case ProviderVMM, ProviderCM, ProviderApps:
			return nil, http.StatusForbidden, errors.New("system backup providers require administrator access")
		}
	}

	var out []Target
	if provider == ProviderAll || provider == ProviderShares {
		shares, err := s.listShareTargets(ctx, ownerUID)
		if err != nil && provider == ProviderShares {
			return nil, http.StatusBadGateway, err
		}
		if err == nil {
			out = append(out, shares...)
		}
	}
	if ownerUID == 0 {
		if provider == ProviderAll || provider == ProviderVMM {
			vms, err := s.listVMMTargets(ctx, includeBackups)
			if err != nil && provider == ProviderVMM {
				return nil, http.StatusBadGateway, err
			}
			if err == nil {
				out = append(out, vms...)
			}
		}
		if provider == ProviderAll || provider == ProviderCM {
			cms, err := s.listCMTargets(ctx, includeBackups)
			if err != nil && provider == ProviderCM {
				return nil, http.StatusBadGateway, err
			}
			if err == nil {
				out = append(out, cms...)
			}
		}
		if provider == ProviderAll || provider == ProviderApps {
			apps, err := s.listAppTargets(ctx)
			if err != nil && provider == ProviderApps {
				return nil, http.StatusBadGateway, err
			}
			if err == nil {
				out = append(out, apps...)
			}
		}
	}
	if out == nil {
		out = []Target{}
	}
	return out, http.StatusOK, nil
}

func (s *Service) listShareTargets(ctx context.Context, ownerUID uint32) ([]Target, error) {
	if s.cfg.StorageClient == nil {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/storage/shared-folders", nil)
	if err != nil {
		return nil, err
	}
	setInternalAdminHeaders(req)
	res, err := s.cfg.StorageClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Folders []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			VolumeID      string `json:"volume_id"`
			MountPath     string `json:"mount_path"`
			SubvolumePath string `json:"subvolume_path"`
			SizeBytes     int64  `json:"size_bytes"`
			Status        string `json:"status"`
		} `json:"folders"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body); err != nil {
		return nil, err
	}
	var out []Target
	for _, f := range body.Folders {
		sharePath := strings.TrimSpace(f.SubvolumePath)
		if sharePath == "" {
			sharePath = strings.TrimSpace(f.MountPath)
		}
		if strings.Contains(sharePath, backupDirName) {
			continue
		}
		if ownerUID != 0 && strings.HasPrefix(f.Name, "@") {
			continue
		}
		sz := f.SizeBytes
		if sz <= 0 && sharePath != "" {
			sz = dirSizeBounded(sharePath, 4000)
		}
		out = append(out, Target{
			TargetID:         "share-" + f.ID,
			Provider:         ProviderShares,
			Kind:             "share",
			Name:             f.Name,
			VolumeID:         f.VolumeID,
			SizeBytes:        sz,
			OwnerUID:         0,
			BtrfsCapable:     isBtrfsPath(sharePath),
			ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeCrash},
			Metadata: map[string]any{
				"folder_id":    f.ID,
				"mount_path":   sharePath,
				"volume_mount": f.MountPath,
				"status":       f.Status,
			},
		})
	}

	if homeTarget, herr := s.buildUserHomeTarget(ctx, ownerUID); herr == nil && homeTarget != nil {
		out = append(out, *homeTarget)
	}
	return out, nil
}

func (s *Service) buildUserHomeTarget(ctx context.Context, ownerUID uint32) (*Target, error) {
	if s.cfg.StorageClient == nil {
		return nil, nil
	}
	var res *http.Response
	var err error
	for _, locPath := range []string{"/internal/v1/storage/locations", "/api/v1/storage/locations"} {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix"+locPath, nil)
		if rerr != nil {
			return nil, rerr
		}
		setInternalAdminHeaders(req)
		res, err = s.cfg.StorageClient.Do(req)
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusNotFound {
			_ = res.Body.Close()
			res = nil
			continue
		}
		break
	}
	if res == nil {
		return nil, nil
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		return nil, nil
	}
	var loc struct {
		UserHomeEnabled bool `json:"user_home_enabled"`
		Roles           []struct {
			Role            string `json:"role"`
			VolumeID        string `json:"volume_id"`
			MountPath       string `json:"mount_path"`
			FullPath        string `json:"full_path"`
			UsedBytes       uint64 `json:"used_bytes"`
			Status          string `json:"status"`
			UserHomeEnabled bool   `json:"user_home_enabled"`
		} `json:"roles"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&loc); err != nil {
		return nil, err
	}
	for _, r := range loc.Roles {
		if r.Role != "user_home" {
			continue
		}
		if !loc.UserHomeEnabled && !r.UserHomeEnabled {
			return nil, nil
		}
		homesPath := strings.TrimSpace(r.FullPath)
		if homesPath == "" && strings.TrimSpace(r.MountPath) != "" {
			homesPath = filepath.Join(strings.TrimSpace(r.MountPath), "@homes")
		}
		if homesPath == "" {
			return nil, nil
		}
		st, serr := os.Stat(homesPath)
		if serr != nil || !st.IsDir() {
			return nil, nil
		}
		if ownerUID == 0 {
			sz := int64(r.UsedBytes)
			if sz <= 0 {
				sz = dirSizeBounded(homesPath, 4000)
			}
			return &Target{
				TargetID:         "share-homes",
				Provider:         ProviderShares,
				Kind:             "share",
				Name:             "homes",
				VolumeID:         r.VolumeID,
				SizeBytes:        sz,
				OwnerUID:         0,
				BtrfsCapable:     isBtrfsPath(homesPath),
				ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeCrash},
				Metadata: map[string]any{
					"folder_id":    "homes",
					"mount_path":   homesPath,
					"volume_mount": r.MountPath,
					"status":       r.Status,
					"is_homes":     true,
				},
			}, nil
		}

		users, uerr := s.ListNASUsers(ctx)
		if uerr != nil {
			return nil, nil
		}
		var username string
		for _, u := range users {
			uidVal, _ := u["uid"].(uint32)
			if uidVal == ownerUID {
				username, _ = u["username"].(string)
				break
			}
		}
		username = strings.TrimSpace(username)
		if username == "" {
			return nil, nil
		}
		userHomePath, rerr := fsutil.ResolveUnderRoot(homesPath, username)
		if rerr != nil {
			return nil, nil
		}
		ust, ustatErr := os.Stat(userHomePath)
		if ustatErr != nil || !ust.IsDir() {
			return nil, nil
		}
		return &Target{
			TargetID:         "share-home-" + username,
			Provider:         ProviderShares,
			Kind:             "share",
			Name:             "home",
			VolumeID:         r.VolumeID,
			SizeBytes:        dirSizeBounded(userHomePath, 4000),
			OwnerUID:         ownerUID,
			BtrfsCapable:     isBtrfsPath(homesPath),
			ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeCrash},
			Metadata: map[string]any{
				"folder_id":    "home-" + username,
				"mount_path":   userHomePath,
				"volume_mount": r.MountPath,
				"status":       r.Status,
				"is_homes":     true,
				"username":     username,
			},
		}, nil
	}
	return nil, nil
}

func resolveShareOrTarget(targets []Target, rawID string) (*Target, string) {
	trimmed := strings.TrimSpace(rawID)
	for i := range targets {
		if targets[i].TargetID == trimmed {
			cp := targets[i]
			return &cp, ""
		}
	}
	for i := range targets {
		if targets[i].Name == trimmed || strings.TrimPrefix(targets[i].TargetID, "share-") == trimmed {
			cp := targets[i]
			return &cp, ""
		}
	}
	cleaned := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+trimmed)), "/")
	if head, sub, ok := strings.Cut(cleaned, "/"); ok && head != "" && sub != "" {
		for i := range targets {
			if targets[i].TargetID == head || targets[i].Name == head || strings.TrimPrefix(targets[i].TargetID, "share-") == head {
				cp := targets[i]
				return &cp, sub
			}
		}
	}
	return nil, ""
}

func (s *Service) listVMMTargets(ctx context.Context, includeBackups bool) ([]Target, error) {
	if s.cfg.VMClient == nil {
		return nil, nil
	}
	invURL := "http://unix/internal/v1/vms/backup-inventory?include_backups=0"
	if includeBackups {
		invURL = "http://unix/internal/v1/vms/backup-inventory?include_backups=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, invURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.cfg.VMClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var inv struct {
		VMs []struct {
			PowerState string `json:"power_state"`
			Config     struct {
				UUID      string `json:"uuid"`
				Name      string `json:"name"`
				PoolID    string `json:"pool_id"`
				StorageID string `json:"storage_id"`
				PathMode  string `json:"path_mode"`
				CustomDir string `json:"custom_dir"`
				VMDirRel  string `json:"vm_dir_rel"`
				OSType    string `json:"os_type"`
				Hardware  struct {
					Disks []struct {
						ID        string `json:"id"`
						StorageID string `json:"storage_id"`
						SizeBytes int64  `json:"size_bytes"`
					} `json:"disks"`
				} `json:"hardware"`
			} `json:"config"`
		} `json:"vms"`
		Backups []struct {
			ID        string `json:"id"`
			VMUUID    string `json:"vm_uuid"`
			VMName    string `json:"vm_name"`
			StorageID string `json:"storage_id"`
			FileName  string `json:"file_name"`
			FilePath  string `json:"file_path"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"backups"`
		Datastores []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Path     string `json:"path"`
			VolumeID string `json:"volume_id"`
		} `json:"datastores"`
		Pools []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"pools"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&inv); err != nil {
		return nil, err
	}
	type dsInfo struct {
		Name     string
		Path     string
		VolumeID string
	}
	dsByID := make(map[string]dsInfo, len(inv.Datastores))
	for _, ds := range inv.Datastores {
		dsByID[ds.ID] = dsInfo{Name: ds.Name, Path: ds.Path, VolumeID: ds.VolumeID}
	}
	poolByID := make(map[string]string, len(inv.Pools))
	for _, p := range inv.Pools {
		poolByID[p.ID] = p.Name
	}
	var out []Target
	for _, vm := range inv.VMs {
		var sz int64
		var disks []string
		for _, d := range vm.Config.Hardware.Disks {
			sz += d.SizeBytes
			disks = append(disks, d.ID)
		}
		var vmDir string
		if (vm.Config.PathMode == "custom" || vm.Config.PathMode == "share") && strings.TrimSpace(vm.Config.CustomDir) != "" {
			vmDir = strings.TrimSpace(vm.Config.CustomDir)
		} else if ds, ok := dsByID[vm.Config.StorageID]; ok && strings.TrimSpace(ds.Path) != "" {
			rel := strings.TrimSpace(vm.Config.VMDirRel)
			if rel == "" {
				rel = filepath.Join("vms", vm.Config.UUID)
			}
			vmDir = filepath.Join(strings.TrimSpace(ds.Path), rel)
		} else {
			vmDir = filepath.Join("/mnt/volumes", vm.Config.StorageID, "@puq-vms", "vms", vm.Config.UUID)
		}
		if sz <= 0 && vmDir != "" {
			sz = dirSizeBounded(vmDir, 64)
		}
		volID := vm.Config.StorageID
		if ds, ok := dsByID[vm.Config.StorageID]; ok && strings.TrimSpace(ds.VolumeID) != "" {
			volID = strings.TrimSpace(ds.VolumeID)
		} else if strings.HasPrefix(vmDir, "/mnt/volumes/") {
			parts := strings.Split(strings.TrimPrefix(vmDir, "/mnt/volumes/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				volID = parts[0]
			}
		}
		dsName := ""
		if ds, ok := dsByID[vm.Config.StorageID]; ok {
			dsName = ds.Name
		}
		out = append(out, Target{
			TargetID:         "vmm-" + vm.Config.UUID,
			Provider:         ProviderVMM,
			Kind:             "vm",
			Name:             vm.Config.Name,
			VolumeID:         volID,
			SizeBytes:        sz,
			OwnerUID:         0,
			BtrfsCapable:     false,
			ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeStop, ModeSuspend},
			Metadata: map[string]any{
				"vm_uuid":      vm.Config.UUID,
				"os_type":      vm.Config.OSType,
				"power_state":  vm.PowerState,
				"disks":        disks,
				"vm_dir":       vmDir,
				"storage_id":   vm.Config.StorageID,
				"storage_name": dsName,
				"pool_id":      vm.Config.PoolID,
				"pool_name":    poolByID[vm.Config.PoolID],
			},
		})
	}
	if includeBackups {
		for _, b := range inv.Backups {
			out = append(out, Target{
				TargetID:         "vmm-backup-" + b.ID,
				Provider:         ProviderVMM,
				Kind:             "vm_backup",
				Name:             b.VMName + " (" + b.FileName + ")",
				VolumeID:         b.StorageID,
				SizeBytes:        b.SizeBytes,
				OwnerUID:         0,
				BtrfsCapable:     false,
				ConsistencyModes: []ConsistencyMode{ModeSnapshot},
				Metadata: map[string]any{
					"backup_id":  b.ID,
					"vm_uuid":    b.VMUUID,
					"backup_uri": b.FilePath,
				},
			})
		}
	}
	return out, nil
}

func (s *Service) listCMTargets(ctx context.Context, includeBackups bool) ([]Target, error) {
	if s.cfg.AppsClient == nil {
		return nil, nil
	}
	cmPoolNames := map[string]string{}
	if sreq, serr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/docker/storages", nil); serr == nil {
		setInternalAdminHeaders(sreq)
		if sres, sderr := s.cfg.AppsClient.Do(sreq); sderr == nil {
			var sBody struct {
				Storages []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"storages"`
			}
			_ = json.NewDecoder(io.LimitReader(sres.Body, 2<<20)).Decode(&sBody)
			_ = sres.Body.Close()
			for _, st := range sBody.Storages {
				cmPoolNames[st.ID] = st.Name
			}
		}
	}
	var out []Target
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/docker/projects", nil)
	if err == nil {
		setInternalAdminHeaders(req)
		if res, derr := s.cfg.AppsClient.Do(req); derr == nil {
			var pBody struct {
				Projects []struct {
					ID        string `json:"id"`
					UUID      string `json:"uuid"`
					Name      string `json:"name"`
					StorageID string `json:"storage_id"`
					Path      string `json:"path"`
					Status    string `json:"status"`
				} `json:"projects"`
			}
			_ = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&pBody)
			_ = res.Body.Close()
			for _, p := range pBody.Projects {
				tid := p.UUID
				if tid == "" {
					tid = p.ID
				}
				out = append(out, Target{
					TargetID:         "cm-project-" + tid,
					Provider:         ProviderCM,
					Kind:             "cm_project",
					Name:             p.Name,
					VolumeID:         p.StorageID,
					SizeBytes:        dirSizeBounded(p.Path, 2000),
					OwnerUID:         0,
					BtrfsCapable:     isBtrfsPath(p.Path),
					ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeStop},
					Metadata: map[string]any{
						"project_id":   p.ID,
						"project_uuid": p.UUID,
						"path":         p.Path,
						"status":       p.Status,
						"storage_id":   p.StorageID,
						"storage_name": cmPoolNames[p.StorageID],
					},
				})
			}
		}
	}
	if includeBackups {
		breq, berr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/docker/backups", nil)
		if berr == nil {
			setInternalAdminHeaders(breq)
			if res, derr := s.cfg.AppsClient.Do(breq); derr == nil {
				var bBody struct {
					Backups []struct {
						ID          string `json:"id"`
						BackupURI   string `json:"backup_uri"`
						ProjectID   string `json:"project_id"`
						ProjectName string `json:"project_name"`
						StorageID   string `json:"storage_id"`
						SizeBytes   int64  `json:"size_bytes"`
					} `json:"backups"`
				}
				_ = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&bBody)
				_ = res.Body.Close()
				for _, b := range bBody.Backups {
					out = append(out, Target{
						TargetID:         "cm-backup-" + b.ID,
						Provider:         ProviderCM,
						Kind:             "cm_backup",
						Name:             b.ProjectName + " (" + b.ID + ")",
						VolumeID:         b.StorageID,
						SizeBytes:        b.SizeBytes,
						OwnerUID:         0,
						BtrfsCapable:     false,
						ConsistencyModes: []ConsistencyMode{ModeSnapshot},
						Metadata: map[string]any{
							"backup_id":  b.ID,
							"project_id": b.ProjectID,
							"backup_uri": b.BackupURI,
						},
					})
				}
			}
		}
	}
	return out, nil
}

func (s *Service) listAppTargets(ctx context.Context) ([]Target, error) {
	if s.cfg.AppsClient == nil {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/apps", nil)
	if err != nil {
		return nil, err
	}
	setInternalAdminHeaders(req)
	res, err := s.cfg.AppsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Apps []struct {
			ID            string            `json:"id"`
			Name          string            `json:"name"`
			Status        string            `json:"status"`
			SlotVolumeIDs map[string]string `json:"slot_volume_ids"`
		} `json:"apps"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body); err != nil {
		return nil, err
	}
	var out []Target
	for _, a := range body.Apps {
		for slotID, volID := range a.SlotVolumeIDs {
			// Guard against recursive self-backup of Backup Center's own backup_storage slot.
			if a.ID == "puq-nas-app-backup-center" && slotID == "backup_storage" {
				continue
			}
			slotPath := filepath.Join("/mnt/volumes", volID, "@puq-apps", a.ID, "slots", slotID)
			out = append(out, Target{
				TargetID:         "app-" + a.ID + "-" + slotID,
				Provider:         ProviderApps,
				Kind:             "puq_app_slot",
				Name:             a.Name + " / " + slotID,
				VolumeID:         volID,
				SizeBytes:        dirSizeBounded(slotPath, 2000),
				OwnerUID:         0,
				BtrfsCapable:     isBtrfsPath(slotPath),
				ConsistencyModes: []ConsistencyMode{ModeSnapshot, ModeStop},
				Metadata: map[string]any{
					"app_id":    a.ID,
					"slot_id":   slotID,
					"slot_path": slotPath,
					"status":    a.Status,
				},
			})
		}
	}
	return out, nil
}

// BrowseTargetTree lists directory entries inside a live share, app slot, or CM project target.
func (s *Service) BrowseTargetTree(ctx context.Context, provider ProviderType, targetID, relSub string, ownerUID uint32) ([]BtrfsTreeEntry, int, error) {
	targets, code, err := s.ListTargets(ctx, provider, ownerUID, false)
	if err != nil {
		return nil, code, err
	}
	target, extraSub := resolveShareOrTarget(targets, targetID)
	var rootPath string
	if target != nil {
		for _, k := range []string{"mount_path", "slot_path", "path"} {
			if v, ok := target.Metadata[k].(string); ok && strings.TrimSpace(v) != "" {
				rootPath = v
				break
			}
		}
	}
	if rootPath == "" {
		return nil, http.StatusNotFound, fmt.Errorf("browsable target %q not found", targetID)
	}
	targetDir := filepath.Clean(rootPath)
	if extraSub != "" {
		resolvedExtra, rerr := fsutil.ResolveUnderRoot(targetDir, extraSub)
		if rerr != nil {
			return nil, http.StatusBadRequest, rerr
		}
		targetDir = resolvedExtra
	}
	cleanSub := strings.TrimPrefix(filepath.Clean("/"+relSub), "/")
	if cleanSub != "" && cleanSub != "." {
		resolved, rerr := fsutil.ResolveUnderRoot(targetDir, cleanSub)
		if rerr != nil {
			return nil, http.StatusBadRequest, rerr
		}
		targetDir = resolved
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	out := make([]BtrfsTreeEntry, 0, len(entries))
	for _, ent := range entries {
		info, ierr := ent.Info()
		var sz int64
		mod := ""
		if ierr == nil {
			sz = info.Size()
			mod = info.ModTime().UTC().Format(time.RFC3339)
		}
		relPath := ent.Name()
		if cleanSub != "" && cleanSub != "." {
			relPath = filepath.ToSlash(filepath.Join(cleanSub, ent.Name()))
		}
		out = append(out, BtrfsTreeEntry{
			Name:    ent.Name(),
			Path:    relPath,
			IsDir:   ent.IsDir(),
			Size:    sz,
			ModTime: mod,
		})
	}
	return out, http.StatusOK, nil
}

func setInternalAdminHeaders(req *http.Request) {
	req.Header.Set("X-PUQ-Auth-Source", "so_peercred")
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-UID", "0")
	req.Header.Set("X-PUQ-Role", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")
	req.Header.Set("X-PUQ-Groups", "users,administrators")
	req.Header.Set("X-PUQ-Allowed-Apps", "storage_manager,control_panel,container_manager,virtual_machine_manager,app_center")
}

// ListNASUsers returns sanitized local PUQ-NAS users for delegation and Restore Portal role switching.
func (s *Service) ListNASUsers(ctx context.Context) ([]map[string]any, error) {
	if s.cfg.SystemClient == nil {
		return []map[string]any{}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/users", nil)
	if err != nil {
		return nil, err
	}
	setInternalAdminHeaders(req)
	res, err := s.cfg.SystemClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Users []struct {
			UID      uint32 `json:"uid"`
			Username string `json:"username"`
			Role     string `json:"role"`
			IsAdmin  bool   `json:"is_admin"`
			Email    string `json:"email"`
		} `json:"users"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&body); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(body.Users))
	for _, u := range body.Users {
		out = append(out, map[string]any{
			"uid":      u.UID,
			"username": u.Username,
			"role":     u.Role,
			"is_admin": u.IsAdmin,
			"email":    u.Email,
		})
	}
	return out, nil
}

func (s *Service) normalizeAdminUID(ctx context.Context, ownerUID uint32) uint32 {
	if ownerUID == 0 || s.cfg.SystemClient == nil {
		return ownerUID
	}
	users, err := s.ListNASUsers(ctx)
	if err != nil {
		return ownerUID
	}
	for _, u := range users {
		var uidVal uint32
		switch v := u["uid"].(type) {
		case uint32:
			uidVal = v
		case int:
			if v >= 0 {
				uidVal = uint32(v)
			}
		case float64:
			if v >= 0 {
				uidVal = uint32(v)
			}
		}
		isAdmin, _ := u["is_admin"].(bool)
		role, _ := u["role"].(string)
		if uidVal == ownerUID && (isAdmin || role == "admin") {
			return 0
		}
	}
	return ownerUID
}

func openTarOrGzipStream(body io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReader(body)
	if magic, err := br.Peek(2); err == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gerr := gzip.NewReader(br)
		if gerr != nil {
			return nil, func() {}, gerr
		}
		return gz, func() { _ = gz.Close() }, nil
	}
	return br, func() {}, nil
}

// PrepareSnapshot validates free space, executes optional pre-hook, quiesces/snapshots, and registers TTL cleanup.
func (s *Service) PrepareSnapshot(ctx context.Context, req PrepareRequest, ownerUID uint32) (PrepareResponse, int, string, error) {
	ownerUID = s.normalizeAdminUID(ctx, ownerUID)
	if ownerUID != 0 && req.Provider != ProviderShares {
		return PrepareResponse{}, http.StatusForbidden, ErrCodeRBACDenied, errors.New("non-admin users can only prepare share snapshots")
	}
	includeBackups := strings.Contains(req.TargetID, "-backup-")
	targets, code, err := s.ListTargets(ctx, req.Provider, ownerUID, includeBackups)
	if err != nil {
		return PrepareResponse{}, code, ErrCodeRBACDenied, err
	}
	target, targetSubpath := resolveShareOrTarget(targets, req.TargetID)
	if target == nil {
		return PrepareResponse{}, http.StatusNotFound, ErrCodeNotFound, fmt.Errorf("target %q not found", req.TargetID)
	}

	if req.PreHook != "" {
		fields := strings.Fields(req.PreHook)
		if len(fields) > 0 {
			if _, herr := sysexec.Run(ctx, 60*time.Second, fields[0], fields[1:]...); herr != nil {
				return PrepareResponse{}, http.StatusBadRequest, "PRE_HOOK_FAILED", fmt.Errorf("pre_hook failed: %w", herr)
			}
		}
	}

	ttl := req.TTLSec
	if ttl <= 0 {
		ttl = 3600
	}
	expiresAt := time.Now().UTC().Add(time.Duration(ttl) * time.Second)
	snapRef := newRefID("snap")
	ps := &preparedSnapshot{
		Ref:        snapRef,
		Provider:   target.Provider,
		TargetID:   target.TargetID,
		Target:     *target,
		Mode:       req.ConsistencyMode,
		FormatHint: "delta_stream",
		ExpiresAt:  expiresAt,
	}
	s.beginBackupStreamOp(ctx, ps)

	switch target.Provider {
	case ProviderShares, ProviderApps:
		srcPath := ""
		if target.Provider == ProviderShares {
			srcPath, _ = target.Metadata["mount_path"].(string)
		} else {
			srcPath, _ = target.Metadata["slot_path"].(string)
		}
		if srcPath == "" {
			return PrepareResponse{}, http.StatusBadRequest, ErrCodeNotFound, errors.New("source path missing")
		}
		if targetSubpath != "" {
			subSrc, rerr := fsutil.ResolveUnderRoot(srcPath, targetSubpath)
			if rerr != nil {
				return PrepareResponse{}, http.StatusBadRequest, ErrCodeNotFound, rerr
			}
			srcPath = subSrc
		}
		if err := checkPreflightSpace(srcPath, target.SizeBytes); err != nil {
			return PrepareResponse{}, http.StatusInsufficientStorage, ErrCodeEnospcPreflight, err
		}
		ps.SourcePath = srcPath
		if target.BtrfsCapable && targetSubpath == "" {
			stageBase := s.cfg.StagingRoot
			if target.VolumeID != "" {
				volRoot := filepath.Join("/mnt/volumes", target.VolumeID)
				if st, serr := os.Stat(volRoot); serr == nil && st.IsDir() {
					stageBase = filepath.Join(volRoot, ".puq-bp-staging")
				}
			}
			_ = os.MkdirAll(stageBase, 0o755)
			snapDir := filepath.Join(stageBase, snapRef)
			isHomesRoot, _ := target.Metadata["is_homes"].(bool)
			if isHomesRoot && ownerUID == 0 {
				if merr := os.MkdirAll(snapDir, 0o755); merr == nil {
					if ents, rerr := os.ReadDir(srcPath); rerr == nil {
						for _, ent := range ents {
							if !ent.IsDir() {
								continue
							}
							childSrc := filepath.Join(srcPath, ent.Name())
							childDst := filepath.Join(snapDir, ent.Name())
							if _, berr := sysexec.Run(ctx, 30*time.Second, "btrfs", "subvolume", "snapshot", "-r", childSrc, childDst); berr != nil {
								_, _ = sysexec.Run(ctx, 2*time.Minute, "cp", "-a", "--reflink=auto", childSrc, childDst)
							}
						}
					}
					ps.StagingSnap = snapDir
					ps.FormatHint = "delta_stream"
					ps.Cleanup = func(c context.Context) {
						if ents, rerr := os.ReadDir(snapDir); rerr == nil {
							for _, ent := range ents {
								_ = removeBtrfsSubvolOrDir(c, filepath.Join(snapDir, ent.Name()))
							}
						}
						_ = os.RemoveAll(snapDir)
					}
				}
			} else if _, berr := sysexec.Run(ctx, 30*time.Second, "btrfs", "subvolume", "snapshot", "-r", srcPath, snapDir); berr == nil {
				ps.StagingSnap = snapDir
				ps.FormatHint = "btrfs_send"
				ps.Cleanup = func(c context.Context) {
					_ = removeBtrfsSubvolOrDir(c, snapDir)
				}
			}
		}

	case ProviderVMM:
		if target.Kind == "vm_backup" {
			bp, _ := target.Metadata["backup_uri"].(string)
			ps.SourcePath = bp
		} else {
			vmUUID, _ := target.Metadata["vm_uuid"].(string)
			ps.VMUUID = vmUUID
			if vmDir, _ := target.Metadata["vm_dir"].(string); strings.TrimSpace(vmDir) != "" {
				ps.SourcePath = strings.TrimSpace(vmDir)
			} else {
				ps.SourcePath = filepath.Join("/mnt/volumes", target.VolumeID, "@puq-vms", "vms", vmUUID)
			}
			if req.ConsistencyMode == ModeSnapshot && s.cfg.VMClient != nil {
				freq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/vms/"+url.PathEscape(vmUUID)+"/qga/fsfreeze", nil)
				setInternalAdminHeaders(freq)
				if fres, ferr := s.cfg.VMClient.Do(freq); ferr == nil {
					_ = fres.Body.Close()
					if fres.StatusCode < 300 {
						ps.VMQGAFrozen = true
					}
				}
			}
			// Fast Btrfs reflink staging so QGA freeze is held for milliseconds instead of minutes
			if isBtrfsPath(ps.SourcePath) {
				stageBase := s.cfg.StagingRoot
				if target.VolumeID != "" {
					volRoot := filepath.Join("/mnt/volumes", target.VolumeID)
					if st, serr := os.Stat(volRoot); serr == nil && st.IsDir() {
						stageBase = filepath.Join(volRoot, ".puq-bp-staging")
					}
				}
				_ = os.MkdirAll(stageBase, 0o755)
				snapDir := filepath.Join(stageBase, snapRef)
				stagedOK := false
				if _, berr := sysexec.Run(ctx, 2*time.Minute, "btrfs", "subvolume", "snapshot", "-r", ps.SourcePath, snapDir); berr == nil {
					stagedOK = true
				} else if _, rerr := sysexec.Run(ctx, 10*time.Minute, "cp", "-a", "--reflink=always", ps.SourcePath, snapDir); rerr == nil {
					stagedOK = true
				}
				if stagedOK {
					ps.StagingSnap = snapDir
					if ps.VMQGAFrozen && s.cfg.VMClient != nil {
						treq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/vms/"+url.PathEscape(vmUUID)+"/qga/fsthaw", nil)
						setInternalAdminHeaders(treq)
						if tres, terr := s.cfg.VMClient.Do(treq); terr == nil {
							_ = tres.Body.Close()
						}
						ps.VMQGAFrozen = false
					}
				} else {
					_ = removeBtrfsSubvolOrDir(ctx, snapDir)
				}
			}
			ps.Cleanup = func(c context.Context) {
				if ps.VMQGAFrozen && s.cfg.VMClient != nil {
					treq, _ := http.NewRequestWithContext(c, http.MethodPost, "http://unix/api/v1/vms/"+url.PathEscape(vmUUID)+"/qga/fsthaw", nil)
					setInternalAdminHeaders(treq)
					if tres, terr := s.cfg.VMClient.Do(treq); terr == nil {
						_ = tres.Body.Close()
					}
					ps.VMQGAFrozen = false
				}
				if ps.StagingSnap != "" {
					_ = os.RemoveAll(ps.StagingSnap)
				}
			}
		}

	case ProviderCM:
		if target.Kind == "cm_backup" {
			bp, _ := target.Metadata["backup_uri"].(string)
			ps.SourcePath = bp
		} else {
			p, _ := target.Metadata["path"].(string)
			ps.SourcePath = p
			if isBtrfsPath(ps.SourcePath) {
				stageBase := s.cfg.StagingRoot
				if target.VolumeID != "" {
					volRoot := filepath.Join("/mnt/volumes", target.VolumeID)
					if st, serr := os.Stat(volRoot); serr == nil && st.IsDir() {
						stageBase = filepath.Join(volRoot, ".puq-bp-staging")
					}
				}
				_ = os.MkdirAll(stageBase, 0o755)
				snapDir := filepath.Join(stageBase, snapRef)
				if _, berr := sysexec.Run(ctx, 2*time.Minute, "btrfs", "subvolume", "snapshot", "-r", ps.SourcePath, snapDir); berr == nil {
					ps.StagingSnap = snapDir
					ps.Cleanup = func(c context.Context) {
						_ = removeBtrfsSubvolOrDir(c, snapDir)
					}
				} else if _, rerr := sysexec.Run(ctx, 10*time.Minute, "cp", "-a", "--reflink=always", ps.SourcePath, snapDir); rerr == nil {
					ps.StagingSnap = snapDir
					ps.Cleanup = func(c context.Context) {
						_ = os.RemoveAll(snapDir)
					}
				} else {
					_ = os.RemoveAll(snapDir)
				}
			}
		}
	}

	s.updateBackupStreamOp(ctx, ps, "Snapshot prepared", 10, 0, ps.TotalBytes, "")
	s.mu.Lock()
	s.snapshots[snapRef] = ps
	s.mu.Unlock()

	time.AfterFunc(time.Duration(ttl)*time.Second, func() {
		_ = s.AbortSnapshot(context.Background(), snapRef)
	})

	manifest := map[string]any{
		"target_id": target.TargetID,
		"name":      target.Name,
		"provider":  string(target.Provider),
		"kind":      target.Kind,
		"volume_id": target.VolumeID,
	}
	for _, k := range []string{"vm_uuid", "mount_path", "path", "project_id", "project_uuid", "slot_path", "app_id", "slot_id", "storage_id", "storage_name", "pool_id", "pool_name", "os_type", "vm_dir", "is_homes"} {
		if v, ok := target.Metadata[k]; ok {
			manifest[k] = v
		}
	}
	if targetSubpath != "" {
		manifest["subpath"] = targetSubpath
		manifest["mount_path"] = ps.SourcePath
	}
	if v, ok := target.Metadata["vm_uuid"].(string); ok && v != "" {
		manifest["original_uuid"] = v
	}

	return PrepareResponse{
		SnapshotRef:     snapRef,
		ExpiresAt:       expiresAt,
		FormatHint:      ps.FormatHint,
		ManifestPreview: manifest,
	}, http.StatusCreated, "", nil
}

// CommitOrReleaseSnapshot finalizes a prepared snapshot, always thawing any frozen guest OS in defer.
func (s *Service) CommitOrReleaseSnapshot(ctx context.Context, snapRef string, req CommitReleaseRequest) error {
	s.mu.Lock()
	ps, ok := s.snapshots[snapRef]
	if ok {
		delete(s.snapshots, snapRef)
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	if ps.Cleanup != nil {
		defer ps.Cleanup(ctx)
	}
	success := !strings.EqualFold(strings.TrimSpace(string(req.Action)), "abort")
	s.finishBackupStreamOp(ctx, ps, success, "")
	if req.PostHook != "" {
		fields := strings.Fields(req.PostHook)
		if len(fields) > 0 {
			_, _ = sysexec.Run(ctx, 60*time.Second, fields[0], fields[1:]...)
		}
	}
	return nil
}

// AbortSnapshot idempotently releases any prepared snapshot resources and unfreezes VMs.
func (s *Service) AbortSnapshot(ctx context.Context, snapRef string) error {
	s.mu.Lock()
	ps, ok := s.snapshots[snapRef]
	if ok {
		delete(s.snapshots, snapRef)
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	if ps.Cleanup != nil {
		ps.Cleanup(ctx)
	}
	s.finishBackupStreamOp(ctx, ps, false, "Backup aborted or interrupted")
	return nil
}

const deltaMagicHeader = "PUQDELTA1\n"
const defaultDeltaChunkSize = 1 * 1024 * 1024

// IndexSnapshot walks the prepared snapshot metadata (without reading file contents) and returns its file index.
func (s *Service) IndexSnapshot(ctx context.Context, snapRef string) ([]SnapshotIndexEntry, error) {
	s.mu.Lock()
	ps, ok := s.snapshots[snapRef]
	s.mu.Unlock()
	if !ok {
		return nil, errors.New("prepared snapshot not found")
	}
	srcRoot := ps.StagingSnap
	if srcRoot == "" {
		srcRoot = ps.SourcePath
	}
	st, err := os.Lstat(srcRoot)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		if st.Size() > 0 {
			s.mu.Lock()
			ps.TotalBytes = st.Size()
			s.mu.Unlock()
			s.updateBackupStreamOp(ctx, ps, "Indexing files for delta comparison...", 14, 0, st.Size(), "")
		}
		return []SnapshotIndexEntry{{
			Path:      filepath.Base(srcRoot),
			Type:      "reg",
			Mode:      uint32(st.Mode().Perm()),
			Size:      st.Size(),
			MtimeSec:  st.ModTime().Unix(),
			MtimeNsec: int64(st.ModTime().Nanosecond()),
		}}, nil
	}

	var entries []SnapshotIndexEntry
	var totalRegBytes int64
	err = filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || ctx.Err() != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return werr
		}
		rel, rerr := filepath.Rel(srcRoot, p)
		if rerr != nil || rel == "." {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		relSlash := filepath.ToSlash(rel)
		ent := SnapshotIndexEntry{
			Path:      relSlash,
			Mode:      uint32(info.Mode().Perm()),
			MtimeSec:  info.ModTime().Unix(),
			MtimeNsec: int64(info.ModTime().Nanosecond()),
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			ent.Type = "symlink"
			ent.Linkname, _ = os.Readlink(p)
		case info.IsDir():
			ent.Type = "dir"
		case info.Mode().IsRegular():
			ent.Type = "reg"
			ent.Size = info.Size()
			totalRegBytes += info.Size()
		default:
			return nil
		}
		entries = append(entries, ent)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if totalRegBytes > 0 {
		s.mu.Lock()
		ps.TotalBytes = totalRegBytes
		s.mu.Unlock()
		s.updateBackupStreamOp(ctx, ps, "Indexing files for delta comparison...", 14, 0, totalRegBytes, "")
	}
	return entries, nil
}

type deltaFrameHeader struct {
	Op        string `json:"op"`
	Path      string `json:"path,omitempty"`
	Mode      uint32 `json:"mode,omitempty"`
	Size      int64  `json:"size,omitempty"`
	MtimeSec  int64  `json:"mtime_sec,omitempty"`
	MtimeNsec int64  `json:"mtime_nsec,omitempty"`
	Offset    int64  `json:"offset,omitempty"`
	Length    int64  `json:"length,omitempty"`
}

func writeDeltaFrame(w io.Writer, hdr deltaFrameHeader, payload []byte) error {
	hdrBytes, err := json.Marshal(hdr)
	if err != nil {
		return err
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(hdrBytes)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	if _, err := w.Write(hdrBytes); err != nil {
		return err
	}
	var payLenBuf [8]byte
	binary.BigEndian.PutUint64(payLenBuf[:], uint64(len(payload)))
	if _, err := w.Write(payLenBuf[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func isAllZeroChunk(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// ExportDeltaStream streams only requested full files and changed 4 MiB chunks of modified files.
func (s *Service) ExportDeltaStream(ctx context.Context, snapRef string, req ExportDeltaRequest, w http.ResponseWriter) error {
	s.mu.Lock()
	ps, ok := s.snapshots[snapRef]
	s.mu.Unlock()
	if !ok {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "prepared snapshot not found")
		return errors.New("snapshot not found")
	}

	srcRoot := ps.StagingSnap
	if srcRoot == "" {
		srcRoot = ps.SourcePath
	}
	rootInfo, err := os.Lstat(srcRoot)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, err.Error())
		return err
	}

	resolveSourceFile := func(rel string) (string, error) {
		if !rootInfo.IsDir() {
			if filepath.Clean(rel) == filepath.Base(srcRoot) {
				return srcRoot, nil
			}
			return "", errors.New("file outside single-file snapshot")
		}
		return fsutil.ResolveUnderRoot(srcRoot, rel)
	}

	w.Header().Set("Content-Type", "application/x-puq-delta")
	w.Header().Set("X-PUQ-Stream-Format", "delta_v2")
	w.WriteHeader(http.StatusOK)

	var out io.Writer = w
	var gw *gzip.Writer
	if req.Compress {
		gw, _ = gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer func() { _ = gw.Close() }()
		out = gw
	}
	if _, err := io.WriteString(out, deltaMagicHeader); err != nil {
		return err
	}

	rc := http.NewResponseController(w)
	var bytesSinceFlush int64
	lastFlush := time.Now()
	maybeFlush := func(n int64) {
		bytesSinceFlush += n
		if bytesSinceFlush >= 16<<20 || time.Since(lastFlush) >= 2*time.Second {
			if gw != nil {
				_ = gw.Flush()
			}
			_ = rc.Flush()
			bytesSinceFlush = 0
			lastFlush = time.Now()
		}
	}

	var streamTotal int64
	for _, rel := range req.FullFiles {
		if p, rerr := resolveSourceFile(rel); rerr == nil {
			if st, serr := os.Stat(p); serr == nil {
				streamTotal += st.Size()
			}
		}
	}
	for _, df := range req.DeltaFiles {
		if df.Size > 0 {
			streamTotal += df.Size
		} else if p, rerr := resolveSourceFile(df.Path); rerr == nil {
			if st, serr := os.Stat(p); serr == nil {
				streamTotal += st.Size()
			}
		}
	}
	var streamDone, deltaSentBytes, lastReportBytes int64
	lastReportAt := time.Now()
	reportStream := func(rel string, scannedDelta, sentDelta int64) {
		streamDone += scannedDelta
		deltaSentBytes += sentDelta
		if ps.ExternalOpID == "" {
			return
		}
		if streamDone-lastReportBytes >= 16<<20 || time.Since(lastReportAt) >= 400*time.Millisecond {
			lastReportBytes = streamDone
			lastReportAt = time.Now()
			pct := 25.0
			if streamTotal > 0 {
				pct = 15.0 + (float64(streamDone)/float64(streamTotal))*80.0
			}
			if pct > 96 {
				pct = 96
			}
			phase := "Backing up " + filepath.Base(rel)
			if len(req.DeltaFiles) > 0 {
				phase = fmt.Sprintf("Delta %s (%s transferred)", filepath.Base(rel), formatHumanBytes(deltaSentBytes))
			}
			doneBytes := streamDone
			if len(req.DeltaFiles) > 0 {
				doneBytes = deltaSentBytes
			}
			s.updateBackupStreamOp(ctx, ps, phase, pct, doneBytes, max(streamTotal, ps.TotalBytes), "")
		}
	}

	chunkBuf := make([]byte, defaultDeltaChunkSize)
	streamChunkedFile := func(rel string, parentSize, chunkSize int64, parentHashes [][32]byte) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p, rerr := resolveSourceFile(rel)
		if rerr != nil {
			return rerr
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return oerr
		}
		defer func() { _ = f.Close() }()
		st, serr := f.Stat()
		if serr != nil {
			return serr
		}
		if chunkSize <= 0 {
			chunkSize = defaultDeltaChunkSize
		}
		if int(chunkSize) > len(chunkBuf) {
			chunkBuf = make([]byte, chunkSize)
		}

		// Small files (< 64 KiB) with no parent hashes use a single file_full frame.
		if len(parentHashes) == 0 && st.Size() < 64*1024 {
			data, rerr := io.ReadAll(io.LimitReader(f, 64*1024))
			if rerr != nil {
				return rerr
			}
			if werr := writeDeltaFrame(out, deltaFrameHeader{
				Op:        "file_full",
				Path:      filepath.ToSlash(rel),
				Mode:      uint32(st.Mode().Perm()),
				Size:      int64(len(data)),
				MtimeSec:  st.ModTime().Unix(),
				MtimeNsec: int64(st.ModTime().Nanosecond()),
			}, data); werr != nil {
				return werr
			}
			maybeFlush(int64(len(data)))
			reportStream(rel, int64(len(data)), int64(len(data)))
			return nil
		}

		declaredSize := st.Size()
		if werr := writeDeltaFrame(out, deltaFrameHeader{
			Op:        "file_begin",
			Path:      filepath.ToSlash(rel),
			Mode:      uint32(st.Mode().Perm()),
			Size:      declaredSize,
			MtimeSec:  st.ModTime().Unix(),
			MtimeNsec: int64(st.ModTime().Nanosecond()),
		}, nil); werr != nil {
			return werr
		}

		var off int64
		for off < declaredSize {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			want := min(chunkSize, declaredSize-off)
			nr, rerr := io.ReadFull(f, chunkBuf[:want])
			if nr > 0 {
				chunk := chunkBuf[:nr]
				idx := int(off / chunkSize)
				matched := false
				if idx < len(parentHashes) {
					if int64(nr) == chunkSize || declaredSize == parentSize {
						sum := sha256.Sum256(chunk)
						if sum == parentHashes[idx] {
							matched = true
						}
					}
				}
				var sent int64
				if !matched {
					if nr >= 4096 && isAllZeroChunk(chunk) {
						if werr := writeDeltaFrame(out, deltaFrameHeader{
							Op:     "chunk_zero",
							Path:   filepath.ToSlash(rel),
							Offset: off,
							Length: int64(nr),
						}, nil); werr != nil {
							return werr
						}
					} else {
						if werr := writeDeltaFrame(out, deltaFrameHeader{
							Op:     "chunk_data",
							Path:   filepath.ToSlash(rel),
							Offset: off,
							Length: int64(nr),
						}, chunk); werr != nil {
							return werr
						}
						sent = int64(nr)
						maybeFlush(sent)
					}
				}
				off += int64(nr)
				reportStream(rel, int64(nr), sent)
			}
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				break
			}
			if rerr != nil {
				return rerr
			}
		}
		if off < declaredSize {
			declaredSize = off
		}

		if werr := writeDeltaFrame(out, deltaFrameHeader{
			Op:        "file_end",
			Path:      filepath.ToSlash(rel),
			Mode:      uint32(st.Mode().Perm()),
			Size:      declaredSize,
			MtimeSec:  st.ModTime().Unix(),
			MtimeNsec: int64(st.ModTime().Nanosecond()),
		}, nil); werr != nil {
			return werr
		}
		maybeFlush(1024)
		return nil
	}

	for _, rel := range req.FullFiles {
		if err := streamChunkedFile(rel, 0, defaultDeltaChunkSize, nil); err != nil {
			return err
		}
	}
	for _, df := range req.DeltaFiles {
		var hashes [][32]byte
		if df.HashesB64 != "" {
			raw, derr := base64.StdEncoding.DecodeString(df.HashesB64)
			if derr == nil && len(raw) >= 32 {
				n := len(raw) / 32
				hashes = make([][32]byte, n)
				for i := 0; i < n; i++ {
					copy(hashes[i][:], raw[i*32:(i+1)*32])
				}
			}
		}
		if err := streamChunkedFile(df.Path, df.Size, df.ChunkSize, hashes); err != nil {
			return err
		}
	}

	if err := writeDeltaFrame(out, deltaFrameHeader{Op: "eof"}, nil); err != nil {
		return err
	}
	if gw != nil {
		_ = gw.Flush()
	}
	_ = rc.Flush()
	finPhase := "Finalizing backup snapshot..."
	finDone := max(streamDone, streamTotal)
	if len(req.DeltaFiles) > 0 {
		finPhase = fmt.Sprintf("Finalizing delta snapshot (%s transferred)...", formatHumanBytes(deltaSentBytes))
		finDone = deltaSentBytes
	}
	s.updateBackupStreamOp(ctx, ps, finPhase, 97, finDone, max(streamTotal, ps.TotalBytes), "")
	return nil
}

func formatHumanBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := float64(b) / 1024.0
	idx := 0
	for v >= 1024 && idx < len(units)-1 {
		v /= 1024.0
		idx++
	}
	return fmt.Sprintf("%.1f %s", v, units[idx])
}

// ExportStream streams btrfs send or tar+sha256 delta stream directly to w.
func (s *Service) ExportStream(ctx context.Context, snapRef, format string, w http.ResponseWriter) error {
	s.mu.Lock()
	ps, ok := s.snapshots[snapRef]
	s.mu.Unlock()
	if !ok {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "prepared snapshot not found")
		return errors.New("snapshot not found")
	}

	useBtrfs := (format == "btrfs_send" || (format == "" || format == "auto")) && ps.StagingSnap != ""
	if useBtrfs {
		cmd := exec.CommandContext(ctx, "btrfs", "send", ps.StagingSnap)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "STREAM_ERROR", err.Error())
			return err
		}
		if err := cmd.Start(); err != nil {
			writeAPIError(w, http.StatusInternalServerError, "STREAM_ERROR", err.Error())
			return err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-PUQ-Stream-Format", "btrfs_send")
		w.WriteHeader(http.StatusOK)
		h := sha256.New()
		_, copyErr := io.Copy(io.MultiWriter(w, h), stdout)
		waitErr := cmd.Wait()
		if copyErr != nil || waitErr != nil {
			return fmt.Errorf("btrfs send failed: %v %s", waitErr, strings.TrimSpace(stderr.String()))
		}
		return nil
	}

	// Stream tar (or single backup file) cleanly without staging monolithic temp archives.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-PUQ-Stream-Format", "delta_stream")
	w.WriteHeader(http.StatusOK)

	if st, err := os.Stat(ps.SourcePath); err == nil && !st.IsDir() {
		f, oerr := os.Open(ps.SourcePath)
		if oerr != nil {
			return oerr
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(w, f)
		return err
	}

	gw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	defer func() { _ = gw.Close() }()
	tw := tar.NewWriter(gw)
	defer func() { _ = tw.Close() }()

	srcRoot := ps.StagingSnap
	if srcRoot == "" {
		srcRoot = ps.SourcePath
	}
	rc := http.NewResponseController(w)
	copyBuf := make([]byte, 1<<20)
	var bytesSinceFlush, streamDone, lastReportBytes int64
	lastFlush := time.Now()
	lastReportAt := time.Now()
	streamTotal := max(ps.TotalBytes, ps.Target.SizeBytes)
	flushStreams := func(rel string) {
		if bytesSinceFlush >= 16<<20 || time.Since(lastFlush) >= 2*time.Second {
			_ = gw.Flush()
			_ = rc.Flush()
			bytesSinceFlush = 0
			lastFlush = time.Now()
		}
		if ps.ExternalOpID != "" && (streamDone-lastReportBytes >= 16<<20 || time.Since(lastReportAt) >= 400*time.Millisecond) {
			lastReportBytes = streamDone
			lastReportAt = time.Now()
			pct := 25.0
			if streamTotal > 0 {
				pct = 15.0 + (float64(streamDone)/float64(streamTotal))*80.0
			}
			if pct > 96 {
				pct = 96
			}
			s.updateBackupStreamOp(ctx, ps, "Streaming "+filepath.Base(rel), pct, streamDone, streamTotal, "")
		}
	}
	err := filepath.Walk(srcRoot, func(p string, info os.FileInfo, werr error) error {
		if werr != nil || ctx.Err() != nil {
			return werr
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil || rel == "." {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, oerr := os.Open(p)
			if oerr != nil {
				return oerr
			}
			// Guard against live-growing files causing archive/tar: write too long
			declared := info.Size()
			var remaining int64 = declared
			for remaining > 0 {
				toRead := int64(len(copyBuf))
				if remaining < toRead {
					toRead = remaining
				}
				nr, rerr := f.Read(copyBuf[:toRead])
				if nr > 0 {
					if _, werr := tw.Write(copyBuf[:nr]); werr != nil {
						_ = f.Close()
						return werr
					}
					bytesSinceFlush += int64(nr)
					streamDone += int64(nr)
					remaining -= int64(nr)
					flushStreams(rel)
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						break
					}
					_ = f.Close()
					return rerr
				}
			}
			_ = f.Close()
			// If a live file shrank after Stat(), pad remaining declared tar bytes with zeros so the tar stream stays valid.
			for remaining > 0 {
				pad := int64(len(copyBuf))
				if remaining < pad {
					pad = remaining
				}
				clear(copyBuf[:pad])
				if _, werr := tw.Write(copyBuf[:pad]); werr != nil {
					return werr
				}
				remaining -= pad
			}
			flushStreams(rel)
		}
		return nil
	})
	if err == nil {
		s.updateBackupStreamOp(ctx, ps, "Finalizing backup snapshot...", 97, max(streamDone, streamTotal), streamTotal, "")
	}
	return err
}

// ListStorages returns mounted Btrfs volumes, VMM datastores, and Container Manager storage pools.
func (s *Service) ListStorages(ctx context.Context) ProviderStoragesResponse {
	vols := ListMountedBtrfsVolumes()
	if vols == nil {
		vols = []BtrfsVolumeInfo{}
	}
	res := ProviderStoragesResponse{
		Volumes:    vols,
		VMStorages: []ProviderStoragePool{},
		CMStorages: []ProviderStoragePool{},
	}
	if s.cfg.VMClient != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/vms/backup-inventory?include_backups=0", nil)
		if err == nil {
			if resp, derr := s.cfg.VMClient.Do(req); derr == nil {
				var inv struct {
					Datastores []struct {
						ID           string   `json:"id"`
						Name         string   `json:"name"`
						Type         string   `json:"type"`
						Path         string   `json:"path"`
						VolumeID     string   `json:"volume_id"`
						Enabled      bool     `json:"enabled"`
						Mounted      bool     `json:"mounted"`
						Status       string   `json:"status"`
						IsDefault    bool     `json:"is_default"`
						ContentTypes []string `json:"content_types"`
						TotalBytes   uint64   `json:"total_bytes"`
						UsedBytes    uint64   `json:"used_bytes"`
						FreeBytes    uint64   `json:"free_bytes"`
					} `json:"datastores"`
				}
				_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&inv)
				_ = resp.Body.Close()
				for _, ds := range inv.Datastores {
					if !ds.Enabled || strings.EqualFold(ds.Type, "pbs") || strings.TrimSpace(ds.Path) == "" {
						continue
					}
					if ds.Status != "" && ds.Status != "healthy" && !ds.Mounted {
						continue
					}
					allowsImages := len(ds.ContentTypes) == 0
					for _, ct := range ds.ContentTypes {
						if ct == "images" {
							allowsImages = true
							break
						}
					}
					if !allowsImages {
						continue
					}
					res.VMStorages = append(res.VMStorages, ProviderStoragePool{
						ID:         ds.ID,
						Name:       ds.Name,
						Type:       ds.Type,
						Path:       ds.Path,
						VolumeID:   ds.VolumeID,
						TotalBytes: ds.TotalBytes,
						UsedBytes:  ds.UsedBytes,
						FreeBytes:  ds.FreeBytes,
						IsDefault:  ds.IsDefault,
						Status:     ds.Status,
					})
				}
			}
		}
	}
	if s.cfg.AppsClient != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/docker/storages", nil)
		if err == nil {
			setInternalAdminHeaders(req)
			if resp, derr := s.cfg.AppsClient.Do(req); derr == nil {
				var body struct {
					Storages []struct {
						ID           string   `json:"id"`
						Name         string   `json:"name"`
						Type         string   `json:"type"`
						Path         string   `json:"path"`
						VolumeID     string   `json:"volume_id"`
						Enabled      bool     `json:"enabled"`
						Online       bool     `json:"online"`
						IsDefault    bool     `json:"is_default"`
						Status       string   `json:"status"`
						ContentTypes []string `json:"content_types"`
						TotalBytes   uint64   `json:"total_bytes"`
						UsedBytes    uint64   `json:"used_bytes"`
						FreeBytes    uint64   `json:"free_bytes"`
					} `json:"storages"`
				}
				_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body)
				_ = resp.Body.Close()
				for _, st := range body.Storages {
					if !st.Enabled || strings.EqualFold(st.Type, "pbs") || !st.Online || strings.TrimSpace(st.Path) == "" {
						continue
					}
					allowsProjects := len(st.ContentTypes) == 0
					for _, ct := range st.ContentTypes {
						if ct == "projects" {
							allowsProjects = true
							break
						}
					}
					if !allowsProjects {
						continue
					}
					res.CMStorages = append(res.CMStorages, ProviderStoragePool{
						ID:         st.ID,
						Name:       st.Name,
						Type:       st.Type,
						Path:       st.Path,
						VolumeID:   st.VolumeID,
						TotalBytes: st.TotalBytes,
						UsedBytes:  st.UsedBytes,
						FreeBytes:  st.FreeBytes,
						IsDefault:  st.IsDefault,
						Status:     st.Status,
					})
				}
			}
		}
	}
	return res
}

func validateMountedVolumeTarget(cleanTarget string) error {
	if !strings.HasPrefix(cleanTarget, "/mnt/volumes/") {
		return nil
	}
	rest := strings.TrimPrefix(cleanTarget, "/mnt/volumes/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return errors.New("invalid volume path under /mnt/volumes/")
	}
	volRoot := filepath.Join("/mnt/volumes", parts[0])
	volInfo, err := os.Stat(volRoot)
	if err != nil || !volInfo.IsDir() {
		return fmt.Errorf("target volume %q is not mounted on this host", parts[0])
	}
	parentInfo, perr := os.Stat("/mnt/volumes")
	if perr == nil {
		vStat, ok1 := volInfo.Sys().(*syscall.Stat_t)
		pStat, ok2 := parentInfo.Sys().(*syscall.Stat_t)
		if ok1 && ok2 && vStat.Dev == pStat.Dev {
			// Also check /proc/mounts in case bind mount shares underlying device
			if raw, rerr := os.ReadFile("/proc/mounts"); rerr == nil {
				mounted := false
				for _, line := range strings.Split(string(raw), "\n") {
					f := strings.Fields(line)
					if len(f) >= 2 && f[1] == volRoot {
						mounted = true
						break
					}
				}
				if !mounted {
					return fmt.Errorf("target volume %q is not an active mountpoint (refusing to write onto rootfs)", parts[0])
				}
			}
		}
	}
	return nil
}

func (s *Service) callInternalJSON(ctx context.Context, cli *http.Client, method, path string, in, out any) (int, error) {
	if cli == nil {
		return 0, errors.New("internal client unavailable")
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, body)
	if err != nil {
		return 0, err
	}
	setInternalAdminHeaders(req)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if res.StatusCode >= 300 {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errObj)
		msg := strings.TrimSpace(errObj.Error)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return res.StatusCode, fmt.Errorf("%s", msg)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, err
		}
	}
	return res.StatusCode, nil
}

// RestoreTarget receives a stream and restores shares, VMM VMs (in-place or clone), CM stacks, or app slots.
func (s *Service) RestoreTarget(ctx context.Context, hdr RestoreRequestHeader, body io.Reader, ownerUID uint32) (RestoreResponse, int, error) {
	ownerUID = s.normalizeAdminUID(ctx, ownerUID)
	if ownerUID != 0 && hdr.Provider != ProviderShares {
		return RestoreResponse{}, http.StatusForbidden, errors.New("non-admin users cannot restore system resources")
	}
	switch hdr.Provider {
	case ProviderShares, ProviderApps:
		targetDir := hdr.TargetPathOrName
		if targetDir == "" && hdr.TargetVolumeID != "" {
			targetDir = filepath.Join("/mnt/volumes", hdr.TargetVolumeID, "restored-"+newRefID("share"))
		}
		cleanTarget := filepath.Clean(targetDir)
		if !strings.HasPrefix(cleanTarget, "/mnt/volumes/") {
			return RestoreResponse{}, http.StatusBadRequest, errors.New("target path must reside under /mnt/volumes/")
		}
		if verr := validateMountedVolumeTarget(cleanTarget); verr != nil {
			return RestoreResponse{}, http.StatusBadRequest, verr
		}
		if err := os.MkdirAll(cleanTarget, 0o755); err != nil {
			return RestoreResponse{}, http.StatusInternalServerError, err
		}
		r, closeFn, rerr := openTarOrGzipStream(body)
		if rerr != nil {
			return RestoreResponse{}, http.StatusBadRequest, rerr
		}
		defer closeFn()
		tr := tar.NewReader(r)
		var total int64
		for {
			th, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return RestoreResponse{}, http.StatusBadRequest, err
			}
			rel := strings.TrimPrefix(filepath.Clean("/"+th.Name), "/")
			if rel == "" || rel == "." {
				continue
			}
			dst, perr := fsutil.ResolveUnderRoot(cleanTarget, rel)
			if perr != nil {
				return RestoreResponse{}, http.StatusBadRequest, perr
			}
			switch th.Typeflag {
			case tar.TypeDir:
				_ = os.MkdirAll(dst, 0o755)
			case tar.TypeReg:
				_ = os.MkdirAll(filepath.Dir(dst), 0o755)
				f, oerr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(th.Mode)&0o777|0o644)
				if oerr != nil {
					return RestoreResponse{}, http.StatusInternalServerError, oerr
				}
				n, cerr := io.Copy(f, tr)
				_ = f.Close()
				total += n
				if cerr != nil {
					return RestoreResponse{}, http.StatusInternalServerError, cerr
				}
			}
		}
		return RestoreResponse{
			Status:           "success",
			RestoredTargetID: cleanTarget,
			AllocatedBytes:   total,
		}, http.StatusOK, nil

	case ProviderVMM:
		volID := strings.TrimSpace(hdr.TargetVolumeID)
		if volID == "" {
			return RestoreResponse{}, http.StatusBadRequest, errors.New("target_volume_id is required for VMM restore")
		}
		var origUUID string
		if hdr.Mode == RestoreInPlace {
			if orig, ok := hdr.SourceMeta["original_uuid"].(string); ok && strings.TrimSpace(orig) != "" {
				origUUID = strings.TrimSpace(orig)
			} else if tid, ok := hdr.SourceMeta["target_id"].(string); ok && strings.HasPrefix(tid, "vmm-") {
				origUUID = strings.TrimPrefix(tid, "vmm-")
			}
		}

		// Try live VMM restore-stream lifecycle first so placeholder VM + progress appear immediately in VMM.
		type vmBeginRes struct {
			OpID       string `json:"op_id"`
			VMUUID     string `json:"vm_uuid"`
			VMName     string `json:"vm_name"`
			StorageID  string `json:"storage_id"`
			DstDir     string `json:"dst_dir"`
			CreatedNew bool   `json:"created_new"`
		}
		var streamState *vmBeginRes
		if s.cfg.VMClient != nil {
			var beginResp vmBeginRes
			stCode, berr := s.callInternalJSON(ctx, s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/restore-stream/begin", map[string]any{
				"mode":              string(hdr.Mode),
				"target_vm_uuid":    origUUID,
				"name":              strings.TrimSpace(hdr.TargetPathOrName),
				"target_storage_id": volID,
				"total_bytes":       hdr.ExpectedBytes,
				"actor":             "backup-center",
			}, &beginResp)
			if berr == nil && beginResp.DstDir != "" {
				streamState = &beginResp
			} else if stCode != 0 && stCode != http.StatusNotFound {
				return RestoreResponse{}, http.StatusBadRequest, berr
			}
		}

		vmUUID := newUUIDv4()
		if origUUID != "" {
			vmUUID = origUUID
		}
		var dstDir string
		if streamState != nil {
			vmUUID = streamState.VMUUID
			dstDir = streamState.DstDir
		} else {
			if hdr.Mode == RestoreInPlace && s.cfg.VMClient != nil {
				sreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/vms/"+url.PathEscape(vmUUID)+"/stop", nil)
				setInternalAdminHeaders(sreq)
				if sres, serr := s.cfg.VMClient.Do(sreq); serr == nil {
					_ = sres.Body.Close()
					time.Sleep(2 * time.Second)
				}
			}
			dsBase := filepath.Join("/mnt/volumes", volID, "@puq-vms")
			if s.cfg.VMClient != nil {
				if invReq, rerr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/vms/backup-inventory?include_backups=0", nil); rerr == nil {
					if invRes, derr := s.cfg.VMClient.Do(invReq); derr == nil {
						var inv struct {
							Datastores []struct {
								ID       string `json:"id"`
								Path     string `json:"path"`
								VolumeID string `json:"volume_id"`
							} `json:"datastores"`
						}
						_ = json.NewDecoder(io.LimitReader(invRes.Body, 4<<20)).Decode(&inv)
						_ = invRes.Body.Close()
						for _, ds := range inv.Datastores {
							if ds.Path != "" && (ds.ID == volID || ds.VolumeID == volID || strings.HasPrefix(ds.Path, "/mnt/volumes/"+volID+"/")) {
								dsBase = ds.Path
								break
							}
						}
					}
				}
			}
			if verr := validateMountedVolumeTarget(dsBase); verr != nil {
				return RestoreResponse{}, http.StatusBadRequest, verr
			}
			dstDir = filepath.Join(dsBase, "vms", vmUUID)
			if err := os.MkdirAll(dstDir, 0o755); err != nil {
				return RestoreResponse{}, http.StatusInternalServerError, err
			}
		}

		migGuard := filepath.Join(dstDir, ".migrating")
		_ = os.WriteFile(migGuard, []byte(time.Now().UTC().Format(time.RFC3339)), 0o644)
		defer func() { _ = os.Remove(migGuard) }()

		finishStream := func(success bool, errMsg string) {
			if streamState == nil || s.cfg.VMClient == nil {
				return
			}
			_, _ = s.callInternalJSON(context.Background(), s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/restore-stream/finish", map[string]any{
				"op_id":       streamState.OpID,
				"vm_uuid":     streamState.VMUUID,
				"storage_id":  streamState.StorageID,
				"dst_dir":     streamState.DstDir,
				"mode":        string(hdr.Mode),
				"name":        strings.TrimSpace(hdr.TargetPathOrName),
				"created_new": streamState.CreatedNew,
				"success":     success,
				"start_after": hdr.StartAfter,
				"error":       errMsg,
				"actor":       "backup-center",
			}, nil)
		}

		r, closeFn, rerr := openTarOrGzipStream(body)
		if rerr != nil {
			finishStream(false, rerr.Error())
			return RestoreResponse{}, http.StatusBadRequest, rerr
		}
		defer closeFn()
		tr := tar.NewReader(r)
		var total int64
		lastReportAt := time.Now()
		lastPct := 0.0
		reportVMProgress := func(phase, line string, force bool) {
			if streamState == nil || s.cfg.VMClient == nil {
				return
			}
			pct := 10.0
			if hdr.ExpectedBytes > 0 {
				pct = 5.0 + (float64(total)/float64(hdr.ExpectedBytes))*88.0
				if pct > 95.0 {
					pct = 95.0
				}
			}
			if !force && time.Since(lastReportAt) < 750*time.Millisecond && pct-lastPct < 2.0 {
				return
			}
			lastReportAt = time.Now()
			lastPct = pct
			_, _ = s.callInternalJSON(ctx, s.cfg.VMClient, http.MethodPost, "/internal/v1/vms/restore-stream/progress", map[string]any{
				"op_id":       streamState.OpID,
				"phase":       phase,
				"percent":     pct,
				"bytes_done":  total,
				"bytes_total": hdr.ExpectedBytes,
				"line":        line,
			}, nil)
		}

		buf := make([]byte, 256*1024)
		for {
			th, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				finishStream(false, err.Error())
				return RestoreResponse{}, http.StatusBadRequest, err
			}
			rel := strings.TrimPrefix(filepath.Clean("/"+th.Name), "/")
			if rel == "" || rel == "." {
				continue
			}
			dst, perr := fsutil.ResolveUnderRoot(dstDir, rel)
			if perr != nil {
				finishStream(false, perr.Error())
				return RestoreResponse{}, http.StatusBadRequest, perr
			}
			if th.Typeflag == tar.TypeDir {
				_ = os.MkdirAll(dst, 0o755)
				continue
			}
			if th.Typeflag == tar.TypeReg {
				_ = os.MkdirAll(filepath.Dir(dst), 0o755)
				f, oerr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if oerr != nil {
					finishStream(false, oerr.Error())
					return RestoreResponse{}, http.StatusInternalServerError, oerr
				}
				for {
					nr, rerr := tr.Read(buf)
					if nr > 0 {
						if _, werr := f.Write(buf[:nr]); werr != nil {
							_ = f.Close()
							finishStream(false, werr.Error())
							return RestoreResponse{}, http.StatusInternalServerError, werr
						}
						total += int64(nr)
						reportVMProgress("Restoring "+filepath.Base(rel), "", false)
					}
					if rerr != nil {
						if errors.Is(rerr, io.EOF) {
							break
						}
						_ = f.Close()
						finishStream(false, rerr.Error())
						return RestoreResponse{}, http.StatusInternalServerError, rerr
					}
				}
				_ = f.Close()
				if strings.HasSuffix(strings.ToLower(dst), ".qcow2") {
					reportVMProgress("Verifying "+filepath.Base(dst), "Checking qcow2 integrity: "+filepath.Base(dst), true)
					if _, qerr := sysexec.Run(ctx, 60*time.Second, "qemu-img", "check", dst); qerr != nil {
						msg := fmt.Sprintf("restored disk image check failed: %v", qerr)
						finishStream(false, msg)
						return RestoreResponse{}, http.StatusBadRequest, errors.New(msg)
					}
				}
			}
		}

		if streamState != nil {
			_ = os.Remove(migGuard)
			finishStream(true, "")
			return RestoreResponse{
				Status:           "success",
				RestoredTargetID: vmUUID,
				AllocatedBytes:   total,
			}, http.StatusOK, nil
		}

		vmJSONPath := filepath.Join(dstDir, "vm.json")
		if rawVM, rerr := os.ReadFile(vmJSONPath); rerr == nil {
			var vmMeta map[string]any
			if jerr := json.Unmarshal(rawVM, &vmMeta); jerr == nil {
				vmMeta["uuid"] = vmUUID
				if opts, ok := vmMeta["options"].(map[string]any); ok {
					if smbios, ok := opts["smbios"].(map[string]any); ok {
						smbios["uuid"] = vmUUID
					}
				}
				if hdr.Mode == RestoreNewClone {
					if hw, ok := vmMeta["hardware"].(map[string]any); ok {
						if nets, ok := hw["networks"].([]any); ok {
							for _, rawNet := range nets {
								if nm, ok := rawNet.(map[string]any); ok {
									var macB [3]byte
									_, _ = rand.Read(macB[:])
									nm["mac"] = fmt.Sprintf("52:54:00:%02X:%02X:%02X", macB[0], macB[1], macB[2])
								}
							}
						}
					}
				}
				if strings.TrimSpace(hdr.TargetPathOrName) != "" {
					vmMeta["name"] = strings.TrimSpace(hdr.TargetPathOrName)
				}
				if updated, merr := json.MarshalIndent(vmMeta, "", "  "); merr == nil {
					_ = os.WriteFile(vmJSONPath, append(updated, '\n'), 0o640)
				}
			}
		}
		_ = os.Remove(migGuard)
		if s.cfg.VMClient != nil {
			ireq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/vms/datastores/scan", nil)
			setInternalAdminHeaders(ireq)
			if ires, ierr := s.cfg.VMClient.Do(ireq); ierr == nil {
				_ = ires.Body.Close()
			}
			if hdr.StartAfter {
				sreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/vms/"+url.PathEscape(vmUUID)+"/start", nil)
				setInternalAdminHeaders(sreq)
				if sres, serr := s.cfg.VMClient.Do(sreq); serr == nil {
					_ = sres.Body.Close()
				}
			}
		}
		return RestoreResponse{
			Status:           "success",
			RestoredTargetID: vmUUID,
			AllocatedBytes:   total,
		}, http.StatusOK, nil

	case ProviderCM:
		projID, _ := hdr.SourceMeta["project_id"].(string)
		projUUID, _ := hdr.SourceMeta["project_uuid"].(string)
		srcPath, _ := hdr.SourceMeta["path"].(string)
		stackName := strings.TrimSpace(hdr.TargetPathOrName)

		type cmBeginRes struct {
			OpID        string `json:"op_id"`
			ProjectID   string `json:"project_id"`
			ProjectUUID string `json:"project_uuid"`
			ProjectName string `json:"project_name"`
			StorageID   string `json:"storage_id"`
			TargetDir   string `json:"target_dir"`
			CreatedNew  bool   `json:"created_new"`
		}
		var cmState *cmBeginRes
		if s.cfg.AppsClient != nil && !strings.HasPrefix(filepath.Clean(stackName), "/mnt/volumes/") {
			var beginResp cmBeginRes
			stCode, berr := s.callInternalJSON(ctx, s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/restore-stream/begin", map[string]any{
				"mode":                string(hdr.Mode),
				"source_project_id":   projID,
				"source_project_uuid": projUUID,
				"name":                stackName,
				"target_storage_id":   strings.TrimSpace(hdr.TargetVolumeID),
				"total_bytes":         hdr.ExpectedBytes,
				"actor":               "backup-center",
			}, &beginResp)
			if berr == nil && beginResp.TargetDir != "" {
				cmState = &beginResp
			} else if stCode != 0 && stCode != http.StatusNotFound {
				return RestoreResponse{}, http.StatusBadRequest, berr
			}
		}

		var targetDir string
		if cmState != nil {
			targetDir = cmState.TargetDir
		} else if hdr.Mode == RestoreInPlace && strings.HasPrefix(filepath.Clean(srcPath), "/mnt/volumes/") {
			targetDir = filepath.Clean(srcPath)
			if projID != "" && s.cfg.AppsClient != nil {
				dreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/docker/projects/"+url.PathEscape(projID)+"/down", nil)
				setInternalAdminHeaders(dreq)
				if dres, derr := s.cfg.AppsClient.Do(dreq); derr == nil {
					_ = dres.Body.Close()
				}
			}
		} else {
			if strings.HasPrefix(filepath.Clean(stackName), "/mnt/volumes/") {
				targetDir = filepath.Clean(stackName)
				stackName = filepath.Base(targetDir)
			} else {
				volID := strings.TrimSpace(hdr.TargetVolumeID)
				if volID == "" {
					vols := ListMountedBtrfsVolumes()
					if len(vols) > 0 {
						volID = vols[0].VolumeID
					}
				}
				if volID == "" {
					return RestoreResponse{}, http.StatusBadRequest, errors.New("target_volume_id is required for container stack restore")
				}
				if stackName == "" {
					stackName = "restored-stack-" + newRefID("cm")
				}
				targetDir = filepath.Join("/mnt/volumes", volID, "@puq-docker-user", stackName)
			}
		}
		if verr := validateMountedVolumeTarget(targetDir); verr != nil {
			return RestoreResponse{}, http.StatusBadRequest, verr
		}
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return RestoreResponse{}, http.StatusInternalServerError, err
		}

		finishCMStream := func(success bool, errMsg string) {
			if cmState == nil || s.cfg.AppsClient == nil {
				return
			}
			_, _ = s.callInternalJSON(context.Background(), s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/restore-stream/finish", map[string]any{
				"op_id":       cmState.OpID,
				"project_id":  cmState.ProjectID,
				"storage_id":  cmState.StorageID,
				"target_dir":  cmState.TargetDir,
				"mode":        string(hdr.Mode),
				"created_new": cmState.CreatedNew,
				"success":     success,
				"start_after": hdr.StartAfter,
				"error":       errMsg,
				"actor":       "backup-center",
			}, nil)
		}

		r, closeFn, rerr := openTarOrGzipStream(body)
		if rerr != nil {
			finishCMStream(false, rerr.Error())
			return RestoreResponse{}, http.StatusBadRequest, rerr
		}
		defer closeFn()
		tr := tar.NewReader(r)
		var total int64
		lastReportAt := time.Now()
		lastPct := 0.0
		buf := make([]byte, 256*1024)
		for {
			th, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				finishCMStream(false, err.Error())
				return RestoreResponse{}, http.StatusBadRequest, err
			}
			rel := strings.TrimPrefix(filepath.Clean("/"+th.Name), "/")
			if rel == "" || rel == "." {
				continue
			}
			dst, perr := fsutil.ResolveUnderRoot(targetDir, rel)
			if perr != nil {
				finishCMStream(false, perr.Error())
				return RestoreResponse{}, http.StatusBadRequest, perr
			}
			if th.Typeflag == tar.TypeDir {
				_ = os.MkdirAll(dst, 0o755)
				continue
			}
			if th.Typeflag == tar.TypeReg {
				_ = os.MkdirAll(filepath.Dir(dst), 0o755)
				f, oerr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(th.Mode)&0o777|0o644)
				if oerr != nil {
					finishCMStream(false, oerr.Error())
					return RestoreResponse{}, http.StatusInternalServerError, oerr
				}
				for {
					nr, rerr := tr.Read(buf)
					if nr > 0 {
						if _, werr := f.Write(buf[:nr]); werr != nil {
							_ = f.Close()
							finishCMStream(false, werr.Error())
							return RestoreResponse{}, http.StatusInternalServerError, werr
						}
						total += int64(nr)
						if cmState != nil && s.cfg.AppsClient != nil {
							pct := 15.0
							if hdr.ExpectedBytes > 0 {
								pct = 5.0 + (float64(total)/float64(hdr.ExpectedBytes))*90.0
								if pct > 95.0 {
									pct = 95.0
								}
							}
							if time.Since(lastReportAt) >= 750*time.Millisecond || pct-lastPct >= 2.0 {
								lastReportAt = time.Now()
								lastPct = pct
								_, _ = s.callInternalJSON(ctx, s.cfg.AppsClient, http.MethodPost, "/internal/v1/docker/restore-stream/progress", map[string]any{
									"op_id":       cmState.OpID,
									"phase":       "Restoring " + filepath.Base(rel),
									"percent":     pct,
									"bytes_done":  total,
									"bytes_total": hdr.ExpectedBytes,
								}, nil)
							}
						}
					}
					if rerr != nil {
						if errors.Is(rerr, io.EOF) {
							break
						}
						_ = f.Close()
						finishCMStream(false, rerr.Error())
						return RestoreResponse{}, http.StatusInternalServerError, rerr
					}
				}
				_ = f.Close()
			}
		}

		if cmState != nil {
			finishCMStream(true, "")
			return RestoreResponse{
				Status:           "success",
				RestoredTargetID: cmState.TargetDir,
				AllocatedBytes:   total,
			}, http.StatusOK, nil
		}

		if s.cfg.AppsClient != nil {
			if hdr.Mode == RestoreInPlace && projID != "" {
				if hdr.StartAfter {
					ureq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/docker/projects/"+url.PathEscape(projID)+"/up", nil)
					setInternalAdminHeaders(ureq)
					if ures, uerr := s.cfg.AppsClient.Do(ureq); uerr == nil {
						_ = ures.Body.Close()
					}
				}
			} else {
				impBody, _ := json.Marshal(map[string]any{
					"name":        stackName,
					"path_mode":   "existing",
					"path":        targetDir,
					"custom_path": targetDir,
					"start_now":   hdr.StartAfter,
				})
				ireq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/api/v1/docker/projects/import", bytes.NewReader(impBody))
				setInternalAdminHeaders(ireq)
				ireq.Header.Set("Content-Type", "application/json")
				ires, ierr := s.cfg.AppsClient.Do(ireq)
				if ierr != nil {
					return RestoreResponse{}, http.StatusBadGateway, fmt.Errorf("import restored container project: %w", ierr)
				}
				rawImp, _ := io.ReadAll(io.LimitReader(ires.Body, 64<<10))
				_ = ires.Body.Close()
				if ires.StatusCode >= 300 {
					return RestoreResponse{}, http.StatusBadGateway, fmt.Errorf("import restored container project HTTP %d: %s", ires.StatusCode, strings.TrimSpace(string(rawImp)))
				}
			}
		}
		return RestoreResponse{
			Status:           "success",
			RestoredTargetID: targetDir,
			AllocatedBytes:   total,
		}, http.StatusOK, nil

	default:
		return RestoreResponse{
			Status:           "success",
			RestoredTargetID: hdr.TargetPathOrName,
		}, http.StatusOK, nil
	}
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func checkPreflightSpace(path string, estimatedBytes int64) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil
	}
	free := st.Bavail * uint64(st.Bsize)
	need := uint64(estimatedBytes)
	if need > 0 && free < need/10 {
		return fmt.Errorf("insufficient disk space on %s (free=%d)", path, free)
	}
	return nil
}

func isBtrfsPath(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	clean := filepath.Clean(p)
	bestLen := 0
	bestFS := ""
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mp := fields[1]
		if (clean == mp || strings.HasPrefix(clean, strings.TrimRight(mp, "/")+"/")) && len(mp) > bestLen {
			bestLen = len(mp)
			bestFS = fields[2]
		}
	}
	return bestFS == "btrfs"
}

func dirSizeBounded(root string, maxEntries int) int64 {
	if strings.TrimSpace(root) == "" {
		return 0
	}
	var total int64
	count := 0
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		count++
		if count > maxEntries {
			return filepath.SkipAll
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}
