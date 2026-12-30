// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/storage"
)

// PBSClientStatus reports whether the on-demand proxmox-backup-client is installed in @puq-system.
type PBSClientStatus = pbsclient.Status

func (m *Manager) resolvePBSInstallDir(ctx context.Context) (string, error) {
	if ov, err := m.fetchStorageLocations(ctx); err == nil {
		for _, r := range ov.Roles {
			if r.Role == storage.RoleSystemApps && r.FullPath != "" && r.Status == "configured" {
				return filepath.Join(r.FullPath, "packages", "pbs-client"), nil
			}
		}
	}
	return pbsclient.ResolveFallbackInstallDir()
}

// GetPBSClientStatus checks if proxmox-backup-client is installed in @puq-system/packages/pbs-client and runnable.
func (m *Manager) GetPBSClientStatus(ctx context.Context) PBSClientStatus {
	if dir, err := m.resolvePBSInstallDir(ctx); err == nil {
		if st := pbsclient.CheckStatus(ctx, dir); st.Installed {
			return st
		}
	}
	if bin := pbsclient.FindInstalledBinary(""); bin != "" {
		return pbsclient.CheckStatus(ctx, filepath.Dir(bin))
	}
	return PBSClientStatus{}
}

// EnsurePBSClient returns the runnable proxmox-backup-client path, installing it on demand if missing.
func (m *Manager) EnsurePBSClient(ctx context.Context) (string, error) {
	dir, err := m.resolvePBSInstallDir(ctx)
	if err != nil {
		return "", err
	}
	wasInstalled := pbsclient.CheckStatus(ctx, dir).Installed
	bin, err := pbsclient.EnsureInstalled(ctx, dir)
	if err == nil && !wasInstalled {
		st := pbsclient.CheckStatus(ctx, dir)
		m.appendLog("Information", "SYSTEM", "", fmt.Sprintf("Installed proxmox-backup-client %s into @puq-system.", st.Version))
	}
	return bin, err
}

// InstallPBSClient downloads and unpacks proxmox-backup-client on-demand into @puq-system (Variant B).
func (m *Manager) InstallPBSClient(ctx context.Context) (PBSClientStatus, error) {
	dir, err := m.resolvePBSInstallDir(ctx)
	if err != nil {
		return PBSClientStatus{}, err
	}
	st, err := pbsclient.Install(ctx, dir)
	if err != nil {
		return PBSClientStatus{}, err
	}
	m.appendLog("Information", "SYSTEM", "", fmt.Sprintf("Installed proxmox-backup-client %s into @puq-system.", st.Version))
	return st, nil
}

// AddPBSRepository saves a Proxmox Backup Server repository in vault.luks.
func (m *Manager) AddPBSRepository(repo PBSRepository, secret, encryptKey string) (PBSRepository, error) {
	repo.Name = strings.TrimSpace(repo.Name)
	repo.Server = strings.TrimSpace(repo.Server)
	repo.Datastore = strings.TrimSpace(repo.Datastore)
	repo.AuthID = strings.TrimSpace(repo.AuthID)
	if repo.Name == "" || repo.Server == "" || repo.Datastore == "" || repo.AuthID == "" {
		return PBSRepository{}, errors.New("name, server, datastore, and auth_id are required")
	}
	repo.ID = newShortID("pbs")
	repo.CreatedAt = time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	m.pbsRepos[repo.ID] = &repo
	if secret != "" {
		m.secrets.PBSSecrets[repo.ID] = secret
	}
	if encryptKey != "" {
		m.secrets.PBSEncryptKeys[repo.ID] = encryptKey
	}
	reposCopy := make(map[string]*PBSRepository, len(m.pbsRepos))
	for k, v := range m.pbsRepos {
		cp := *v
		reposCopy[k] = &cp
	}
	secCopy := m.secrets
	m.mu.Unlock()

	_ = m.store.SavePBS(reposCopy)
	_ = m.store.SaveSecrets(secCopy)
	return repo, nil
}

// BackupVMToPBS backs up consistent VM disks & config to a configured PBS repository.
func (m *Manager) BackupVMToPBS(ctx context.Context, vmUUID, repoID, actor string) error {
	st := m.GetPBSClientStatus(ctx)
	if !st.Installed {
		return errors.New("proxmox-backup-client is not installed; install it in Virtual Machine Manager -> Settings")
	}
	m.mu.RLock()
	repo := m.pbsRepos[repoID]
	cfg := m.vms[vmUUID]
	secret := m.secrets.PBSSecrets[repoID]
	m.mu.RUnlock()
	if repo == nil || cfg == nil {
		return errors.New("VM or PBS repository not found")
	}

	bkp, err := m.CreateVMBackup(ctx, vmUUID, "", "snapshot", 1, actor)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(bkp.FilePath) }()

	repoSpec := fmt.Sprintf("%s@%s:%s", repo.AuthID, repo.Server, repo.Datastore)
	args := []string{
		"backup",
		fmt.Sprintf("vm-%s.vma.zst:%s", shortVMUUID(vmUUID), bkp.FilePath),
		"--repository", repoSpec,
		"--backup-type", "vm",
		"--backup-id", vmUUID,
	}
	if repo.Namespace != "" {
		args = append(args, "--ns", repo.Namespace)
	}
	cmd := exec.CommandContext(ctx, st.InstallPath, args...)
	cmd.Env = append(os.Environ(), "PBS_PASSWORD="+secret)
	if repo.Fingerprint != "" {
		cmd.Env = append(cmd.Env, "PBS_FINGERPRINT="+repo.Fingerprint)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("proxmox-backup-client failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Backed up VM %q to PBS repository %s.", cfg.Name, repo.Name))
	return nil
}
