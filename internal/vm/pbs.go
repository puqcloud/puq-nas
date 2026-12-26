// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

const (
	pbsRepoBaseURL = "http://download.proxmox.com/debian/pbs-client/dists/trixie/main/binary-amd64"
	pbsPoolBaseURL = "http://download.proxmox.com/debian/pbs-client"
)

// PBSClientStatus reports whether the on-demand proxmox-backup-client is installed in @puq-system.
type PBSClientStatus struct {
	Installed   bool   `json:"installed"`
	InstallPath string `json:"install_path,omitempty"`
	Version     string `json:"version,omitempty"`
}

func (m *Manager) resolvePBSInstallDir(ctx context.Context) (string, error) {
	ov, err := m.fetchStorageLocations(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range ov.Roles {
		if r.Role == storage.RoleSystemApps && r.FullPath != "" && r.Status == "configured" {
			return filepath.Join(r.FullPath, "packages", "pbs-client"), nil
		}
	}
	return "", errors.New("System Applications (@puq-system) storage location is not configured; assign it in Control Panel -> Storage Locations")
}

// GetPBSClientStatus checks if proxmox-backup-client is installed in @puq-system/packages/pbs-client.
func (m *Manager) GetPBSClientStatus(ctx context.Context) PBSClientStatus {
	dir, err := m.resolvePBSInstallDir(ctx)
	if err != nil {
		return PBSClientStatus{}
	}
	bin := filepath.Join(dir, "proxmox-backup-client")
	if _, serr := os.Stat(bin); serr != nil {
		return PBSClientStatus{}
	}
	verOut, _ := exec.Command(bin, "version").CombinedOutput()
	return PBSClientStatus{
		Installed:   true,
		InstallPath: bin,
		Version:     strings.TrimSpace(string(verOut)),
	}
}

// InstallPBSClient downloads and unpacks proxmox-backup-client on-demand into @puq-system (Variant B).
func (m *Manager) InstallPBSClient(ctx context.Context) (PBSClientStatus, error) {
	dir, err := m.resolvePBSInstallDir(ctx)
	if err != nil {
		return PBSClientStatus{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return PBSClientStatus{}, err
	}

	// Fetch Packages index
	pkgIdxURL := pbsRepoBaseURL + "/Packages"
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, pkgIdxURL, nil)
	if err != nil {
		return PBSClientStatus{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return PBSClientStatus{}, fmt.Errorf("fetch PBS Packages index: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return PBSClientStatus{}, fmt.Errorf("PBS Packages index HTTP %d", res.StatusCode)
	}

	var debFilename, debSHA256, debVer string
	sc := bufio.NewScanner(res.Body)
	var curPkg, curFile, curSHA, curVer string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if curPkg == "proxmox-backup-client" {
				debFilename, debSHA256, debVer = curFile, curSHA, curVer
			}
			curPkg, curFile, curSHA, curVer = "", "", "", ""
			continue
		}
		if strings.HasPrefix(line, "Package: ") {
			curPkg = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
		} else if strings.HasPrefix(line, "Filename: ") {
			curFile = strings.TrimSpace(strings.TrimPrefix(line, "Filename: "))
		} else if strings.HasPrefix(line, "SHA256: ") {
			curSHA = strings.TrimSpace(strings.TrimPrefix(line, "SHA256: "))
		} else if strings.HasPrefix(line, "Version: ") {
			curVer = strings.TrimSpace(strings.TrimPrefix(line, "Version: "))
		}
	}
	if debFilename == "" || debSHA256 == "" {
		return PBSClientStatus{}, errors.New("proxmox-backup-client package not found in Proxmox trixie repository")
	}

	tmpDeb := filepath.Join(dir, "pbs-client.deb")
	debReq, err := http.NewRequestWithContext(ctx, http.MethodGet, pbsPoolBaseURL+"/"+strings.TrimPrefix(debFilename, "./"), nil)
	if err != nil {
		return PBSClientStatus{}, err
	}
	debRes, err := http.DefaultClient.Do(debReq)
	if err != nil {
		return PBSClientStatus{}, err
	}
	defer func() { _ = debRes.Body.Close() }()

	outF, err := os.OpenFile(tmpDeb, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return PBSClientStatus{}, err
	}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(outF, h), debRes.Body)
	_ = outF.Close()
	if cerr != nil {
		_ = os.Remove(tmpDeb)
		return PBSClientStatus{}, cerr
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, debSHA256) {
		_ = os.Remove(tmpDeb)
		return PBSClientStatus{}, fmt.Errorf("PBS deb SHA256 mismatch: got %s want %s", gotSHA, debSHA256)
	}

	// Extract deb via ar + tar inside dir/root
	extractRoot := filepath.Join(dir, "root")
	_ = os.RemoveAll(extractRoot)
	_ = os.MkdirAll(extractRoot, 0o755)
	if out, err := exec.Command("sh", "-c", fmt.Sprintf("cd %q && ar x %q data.tar.zst data.tar.xz data.tar.gz 2>/dev/null || true; for f in data.tar.*; do [ -f \"$f\" ] && tar -xf \"$f\" -C %q; done; rm -f data.tar.*", dir, tmpDeb, extractRoot)).CombinedOutput(); err != nil {
		_ = os.Remove(tmpDeb)
		return PBSClientStatus{}, fmt.Errorf("extract pbs-client deb: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = os.Remove(tmpDeb)

	wrapper := fmt.Sprintf("#!/bin/sh\nexport LD_LIBRARY_PATH=\"%s/usr/lib/x86_64-linux-gnu:%s/lib/x86_64-linux-gnu:${LD_LIBRARY_PATH:-}\"\nexec \"%s/usr/bin/proxmox-backup-client\" \"$@\"\n", extractRoot, extractRoot, extractRoot)
	wrapperPath := filepath.Join(dir, "proxmox-backup-client")
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o755); err != nil {
		return PBSClientStatus{}, err
	}

	m.appendLog("Information", "SYSTEM", "", fmt.Sprintf("Installed proxmox-backup-client %s into @puq-system.", debVer))
	return PBSClientStatus{
		Installed:   true,
		InstallPath: wrapperPath,
		Version:     debVer,
	}, nil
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
