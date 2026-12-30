// SPDX-License-Identifier: GPL-3.0-or-later

package pbsclient

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

const (
	pbsRepoBaseHTTPSURL = "https://download.proxmox.com/debian/pbs-client/dists/trixie/main/binary-amd64"
	pbsPoolBaseHTTPSURL = "https://download.proxmox.com/debian/pbs-client"
	pbsRepoBaseHTTPURL  = "http://download.proxmox.com/debian/pbs-client/dists/trixie/main/binary-amd64"
	pbsPoolBaseHTTPURL  = "http://download.proxmox.com/debian/pbs-client"
	debianTrixieIndex   = "https://deb.debian.org/debian/dists/trixie/main/binary-amd64/Packages.gz"
	debianPoolBaseURL   = "https://deb.debian.org/debian"
)

var installMu sync.Mutex

// Status describes whether the on-demand proxmox-backup-client binary is installed.
type Status struct {
	Installed   bool   `json:"installed"`
	InstallPath string `json:"install_path,omitempty"`
	Version     string `json:"version,omitempty"`
}

// RepoConfig describes a Proxmox Backup Server target repository.
type RepoConfig struct {
	Server      string `json:"server"`
	Datastore   string `json:"datastore"`
	Namespace   string `json:"namespace,omitempty"`
	AuthID      string `json:"auth_id"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// SnapshotRecord represents one snapshot returned by `proxmox-backup-client snapshot list`.
type SnapshotRecord struct {
	BackupType string           `json:"backup-type"`
	BackupID   string           `json:"backup-id"`
	BackupTime int64            `json:"backup-time"`
	Size       uint64           `json:"size"`
	Protected  bool             `json:"protected"`
	Comment    string           `json:"comment,omitempty"`
	Files      []SnapshotFile   `json:"files,omitempty"`
}

// SnapshotFile represents an archive or metadata blob inside a PBS snapshot.
type SnapshotFile struct {
	Filename  string `json:"filename"`
	Size      uint64 `json:"size"`
	CryptMode string `json:"crypt-mode,omitempty"`
}

// UsageStatus summarizes capacity reported by `proxmox-backup-client status`.
type UsageStatus struct {
	TotalBytes uint64 `json:"total"`
	UsedBytes  uint64 `json:"used"`
	AvailBytes uint64 `json:"avail"`
}

// FormatRepository builds `auth_id@server:datastore` using the shared remotestorage helper.
func FormatRepository(cfg RepoConfig) (string, error) {
	return providers.BuildPBSRepositorySpec(remotestorage.Config{
		Type:        remotestorage.TypePBS,
		Server:      cfg.Server,
		Datastore:   cfg.Datastore,
		Namespace:   cfg.Namespace,
		AuthID:      cfg.AuthID,
		Fingerprint: cfg.Fingerprint,
	})
}

// BuildEnv returns process environment variables for `proxmox-backup-client`.
func BuildEnv(secret, fingerprint string) []string {
	env := os.Environ()
	if secret != "" {
		env = append(env, "PBS_PASSWORD="+secret)
	}
	if fp := strings.TrimSpace(fingerprint); fp != "" {
		env = append(env, "PBS_FINGERPRINT="+fp)
	}
	return env
}

// FindInstalledBinary quickly checks whether proxmox-backup-client is already installed on disk or PATH
// without spawning a child process.
func FindInstalledBinary(installDir string) string {
	isRunnableWrapper := func(p string) bool {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			return false
		}
		// If this is our wrapper script inside installDir, verify the unpacked binary exists too.
		rootBin := filepath.Join(filepath.Dir(p), "root", "usr", "bin", "proxmox-backup-client")
		if _, err := os.Stat(filepath.Join(filepath.Dir(p), "root")); err == nil {
			rst, rerr := os.Stat(rootBin)
			return rerr == nil && !rst.IsDir()
		}
		return true
	}

	if d := strings.TrimSpace(installDir); d != "" {
		cand := filepath.Join(d, "proxmox-backup-client")
		if isRunnableWrapper(cand) {
			return cand
		}
	}
	if lp, err := exec.LookPath("proxmox-backup-client"); err == nil && lp != "" {
		return lp
	}
	for _, pat := range []string{
		"/mnt/volumes/*/@puq-system/packages/pbs-client/proxmox-backup-client",
		"/mnt/*/*/@puq-system/packages/pbs-client/proxmox-backup-client",
		"/mnt/*/@puq-system/packages/pbs-client/proxmox-backup-client",
	} {
		if matches, err := filepath.Glob(pat); err == nil {
			sort.Strings(matches)
			for _, m := range matches {
				if isRunnableWrapper(m) {
					return m
				}
			}
		}
	}
	return ""
}

// ResolveFallbackInstallDir returns the first actively mounted volume's @puq-system/packages/pbs-client
// directory by inspecting /proc/mounts. Never falls back to unmounted rootfs paths.
func ResolveFallbackInstallDir() (string, error) {
	return resolveFallbackInstallDirFromMounts("/proc/mounts")
}

func resolveFallbackInstallDirFromMounts(mountsPath string) (string, error) {
	data, err := os.ReadFile(mountsPath)
	if err != nil {
		return "", errors.New("System Applications (@puq-system) storage location is not configured and mount table is unreadable")
	}
	var cands []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mp := fields[1]
		fstype := fields[2]
		if !strings.HasPrefix(mp, "/mnt/volumes/") {
			continue
		}
		rel := strings.TrimPrefix(mp, "/mnt/volumes/")
		if rel == "" || strings.Contains(rel, "/") {
			continue
		}
		if fstype == "btrfs" || fstype == "ext4" || fstype == "xfs" || fstype == "zfs" {
			cands = append(cands, mp)
		}
	}
	if len(cands) == 0 {
		return "", errors.New("System Applications (@puq-system) storage location is not configured and no mounted storage volume was found")
	}
	sort.Strings(cands)
	return filepath.Join(cands[0], "@puq-system", "packages", "pbs-client"), nil
}

func compareDebVersion(a, b string) int {
	if a == b {
		return 0
	}
	splitEpoch := func(v string) (int, string) {
		if idx := strings.IndexByte(v, ':'); idx > 0 {
			if ep, err := strconv.Atoi(v[:idx]); err == nil {
				return ep, v[idx+1:]
			}
		}
		return 0, v
	}
	ea, ra := splitEpoch(a)
	eb, rb := splitEpoch(b)
	if ea != eb {
		if ea < eb {
			return -1
		}
		return 1
	}
	splitRev := func(v string) (string, string) {
		if idx := strings.LastIndexByte(v, '-'); idx >= 0 {
			return v[:idx], v[idx+1:]
		}
		return v, ""
	}
	ua, da := splitRev(ra)
	ub, db := splitRev(rb)
	if c := compareDebSegment(ua, ub); c != 0 {
		return c
	}
	return compareDebSegment(da, db)
}

func compareDebSegment(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) || ib < len(b) {
		// Non-digit prefix
		sa := ia
		for ia < len(a) && (a[ia] < '0' || a[ia] > '9') {
			ia++
		}
		sb := ib
		for ib < len(b) && (b[ib] < '0' || b[ib] > '9') {
			ib++
		}
		na, nb := a[sa:ia], b[sb:ib]
		if na != nb {
			if na < nb {
				return -1
			}
			return 1
		}
		// Digit run
		da := ia
		for ia < len(a) && a[ia] >= '0' && a[ia] <= '9' {
			ia++
		}
		db := ib
		for ib < len(b) && b[ib] >= '0' && b[ib] <= '9' {
			ib++
		}
		va, _ := strconv.Atoi(a[da:ia])
		vb, _ := strconv.Atoi(b[db:ib])
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}

// CheckStatus checks whether proxmox-backup-client is installed under installDir and runnable.
func CheckStatus(ctx context.Context, installDir string) Status {
	if strings.TrimSpace(installDir) == "" {
		return Status{}
	}
	bin := filepath.Join(installDir, "proxmox-backup-client")
	if _, err := os.Stat(bin); err != nil {
		return Status{}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "version").CombinedOutput()
	if err != nil {
		return Status{}
	}
	return Status{
		Installed:   true,
		InstallPath: bin,
		Version:     strings.TrimSpace(string(out)),
	}
}

// EnsureInstalled returns the path to a runnable proxmox-backup-client, installing it on-demand if missing.
func EnsureInstalled(ctx context.Context, installDir string) (string, error) {
	if st := CheckStatus(ctx, installDir); st.Installed && st.InstallPath != "" {
		return st.InstallPath, nil
	}
	st, err := Install(ctx, installDir)
	if err != nil {
		return "", err
	}
	return st.InstallPath, nil
}

// Install downloads, verifies, and unpacks proxmox-backup-client (plus libfuse3-4 if needed) into installDir.
func Install(ctx context.Context, installDir string) (Status, error) {
	installMu.Lock()
	defer installMu.Unlock()

	if strings.TrimSpace(installDir) == "" {
		return Status{}, errors.New("PBS install directory is required")
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return Status{}, err
	}

	var res *http.Response
	var usedPoolBase string
	var fetchErr error
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for _, pair := range [][2]string{
		{pbsRepoBaseHTTPSURL, pbsPoolBaseHTTPSURL},
		{pbsRepoBaseHTTPURL, pbsPoolBaseHTTPURL},
	} {
		req, err := http.NewRequestWithContext(cctx, http.MethodGet, pair[0]+"/Packages", nil)
		if err != nil {
			fetchErr = err
			continue
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			fetchErr = err
			continue
		}
		if r.StatusCode != http.StatusOK {
			_ = r.Body.Close()
			fetchErr = fmt.Errorf("PBS Packages index HTTP %d", r.StatusCode)
			continue
		}
		res = r
		usedPoolBase = pair[1]
		break
	}
	if res == nil {
		return Status{}, fmt.Errorf("fetch PBS Packages index: %w", fetchErr)
	}
	defer func() { _ = res.Body.Close() }()

	var debFilename, debSHA256, debVer string
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var curPkg, curFile, curSHA, curVer string
	flushStanza := func() {
		if curPkg == "proxmox-backup-client" && curFile != "" && curSHA != "" {
			if debFilename == "" || compareDebVersion(curVer, debVer) > 0 {
				debFilename, debSHA256, debVer = curFile, curSHA, curVer
			}
		}
		curPkg, curFile, curSHA, curVer = "", "", "", ""
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flushStanza()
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
	flushStanza()
	if err := sc.Err(); err != nil {
		return Status{}, fmt.Errorf("read PBS Packages index: %w", err)
	}
	if debFilename == "" || debSHA256 == "" {
		return Status{}, errors.New("proxmox-backup-client package not found in Proxmox trixie repository")
	}

	tmpDeb := filepath.Join(installDir, "pbs-client.deb")
	debReq, err := http.NewRequestWithContext(ctx, http.MethodGet, usedPoolBase+"/"+strings.TrimPrefix(debFilename, "./"), nil)
	if err != nil {
		return Status{}, err
	}
	debRes, err := http.DefaultClient.Do(debReq)
	if err != nil {
		return Status{}, err
	}
	defer func() { _ = debRes.Body.Close() }()

	outF, err := os.OpenFile(tmpDeb, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return Status{}, err
	}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(outF, h), debRes.Body)
	_ = outF.Close()
	if cerr != nil {
		_ = os.Remove(tmpDeb)
		return Status{}, cerr
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, debSHA256) {
		_ = os.Remove(tmpDeb)
		return Status{}, fmt.Errorf("PBS deb SHA256 mismatch: got %s want %s", gotSHA, debSHA256)
	}

	extractRoot := filepath.Join(installDir, "root")
	_ = os.RemoveAll(extractRoot)
	_ = os.MkdirAll(extractRoot, 0o750)
	if _, derr := sysexec.RunInDir(ctx, 60*time.Second, installDir, nil, nil, "dpkg-deb", "-x", tmpDeb, extractRoot); derr != nil {
		workDir, werr := os.MkdirTemp(installDir, ".unpack-*")
		if werr != nil {
			_ = os.Remove(tmpDeb)
			return Status{}, werr
		}
		defer func() { _ = os.RemoveAll(workDir) }()
		if _, aerr := sysexec.RunInDir(ctx, 60*time.Second, workDir, nil, nil, "ar", "x", tmpDeb); aerr != nil {
			_ = os.Remove(tmpDeb)
			return Status{}, fmt.Errorf("extract pbs-client deb archive: %w", aerr)
		}
		extracted := false
		for _, cand := range []string{"data.tar.zst", "data.tar.xz", "data.tar.gz"} {
			candPath := filepath.Join(workDir, cand)
			if _, serr := os.Stat(candPath); serr == nil {
				if terr := unpackDebDataTar(ctx, workDir, cand, candPath, extractRoot); terr != nil {
					_ = os.Remove(tmpDeb)
					return Status{}, fmt.Errorf("unpack %s: %w", cand, terr)
				}
				extracted = true
				break
			}
		}
		if !extracted {
			_ = os.Remove(tmpDeb)
			return Status{}, errors.New("proxmox-backup-client deb missing data.tar archive")
		}
	}
	_ = os.Remove(tmpDeb)

	if !hasHostLibfuse3(extractRoot) {
		if ferr := installLibfuse3IntoRoot(ctx, installDir, extractRoot); ferr != nil {
			return Status{}, fmt.Errorf("install libfuse3-4 dependency for proxmox-backup-client: %w", ferr)
		}
	}

	wrapper := fmt.Sprintf("#!/bin/sh\nexport LD_LIBRARY_PATH=\"%s/usr/lib/x86_64-linux-gnu:%s/lib/x86_64-linux-gnu:${LD_LIBRARY_PATH:-}\"\nexec \"%s/usr/bin/proxmox-backup-client\" \"$@\"\n", extractRoot, extractRoot, extractRoot)
	wrapperPath := filepath.Join(installDir, "proxmox-backup-client")
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o755); err != nil {
		return Status{}, err
	}
	vctx, vcancel := context.WithTimeout(ctx, 10*time.Second)
	defer vcancel()
	if verOut, verr := exec.CommandContext(vctx, wrapperPath, "version").CombinedOutput(); verr != nil {
		return Status{}, fmt.Errorf("proxmox-backup-client verification failed: %w (%s)", verr, strings.TrimSpace(string(verOut)))
	}

	return Status{
		Installed:   true,
		InstallPath: wrapperPath,
		Version:     debVer,
	}, nil
}

func hasHostLibfuse3(extractRoot string) bool {
	for _, p := range []string{
		"/lib/x86_64-linux-gnu/libfuse3.so.4",
		"/usr/lib/x86_64-linux-gnu/libfuse3.so.4",
		filepath.Join(extractRoot, "usr/lib/x86_64-linux-gnu/libfuse3.so.4"),
		filepath.Join(extractRoot, "lib/x86_64-linux-gnu/libfuse3.so.4"),
	} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func installLibfuse3IntoRoot(ctx context.Context, dir, extractRoot string) error {
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, debianTrixieIndex, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("debian Packages.gz HTTP %d", res.StatusCode)
	}
	gz, err := gzip.NewReader(res.Body)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	var debFilename, debSHA256 string
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var curPkg, curFile, curSHA string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if curPkg == "libfuse3-4" {
				debFilename, debSHA256 = curFile, curSHA
				break
			}
			curPkg, curFile, curSHA = "", "", ""
			continue
		}
		if strings.HasPrefix(line, "Package: ") {
			curPkg = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
		} else if strings.HasPrefix(line, "Filename: ") {
			curFile = strings.TrimSpace(strings.TrimPrefix(line, "Filename: "))
		} else if strings.HasPrefix(line, "SHA256: ") {
			curSHA = strings.TrimSpace(strings.TrimPrefix(line, "SHA256: "))
		}
	}
	if debFilename == "" || debSHA256 == "" {
		return errors.New("libfuse3-4 package not found in Debian trixie index")
	}

	tmpDeb := filepath.Join(dir, "libfuse3-4.deb")
	dreq, err := http.NewRequestWithContext(cctx, http.MethodGet, debianPoolBaseURL+"/"+strings.TrimPrefix(debFilename, "./"), nil)
	if err != nil {
		return err
	}
	dres, err := http.DefaultClient.Do(dreq)
	if err != nil {
		return err
	}
	defer func() { _ = dres.Body.Close() }()
	if dres.StatusCode != http.StatusOK {
		return fmt.Errorf("libfuse3-4 deb HTTP %d", dres.StatusCode)
	}
	outF, err := os.OpenFile(tmpDeb, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(outF, h), dres.Body)
	_ = outF.Close()
	if cerr != nil {
		_ = os.Remove(tmpDeb)
		return cerr
	}
	if gotSHA := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(gotSHA, debSHA256) {
		_ = os.Remove(tmpDeb)
		return fmt.Errorf("libfuse3-4 SHA256 mismatch: got %s want %s", gotSHA, debSHA256)
	}
	if _, derr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "dpkg-deb", "-x", tmpDeb, extractRoot); derr == nil {
		_ = os.Remove(tmpDeb)
		return nil
	}
	workDir, werr := os.MkdirTemp(dir, ".unpack-fuse-*")
	if werr != nil {
		_ = os.Remove(tmpDeb)
		return werr
	}
	defer func() { _ = os.RemoveAll(workDir) }()
	if _, aerr := sysexec.RunInDir(ctx, 60*time.Second, workDir, nil, nil, "ar", "x", tmpDeb); aerr != nil {
		_ = os.Remove(tmpDeb)
		return aerr
	}
	for _, cand := range []string{"data.tar.zst", "data.tar.xz", "data.tar.gz"} {
		candPath := filepath.Join(workDir, cand)
		if _, serr := os.Stat(candPath); serr == nil {
			terr := unpackDebDataTar(ctx, workDir, cand, candPath, extractRoot)
			_ = os.Remove(tmpDeb)
			return terr
		}
	}
	_ = os.Remove(tmpDeb)
	return errors.New("libfuse3-4 deb missing data.tar archive")
}

func unpackDebDataTar(ctx context.Context, dir, cand, candPath, extractRoot string) error {
	plainTar := filepath.Join(dir, "data.tar")
	_ = os.Remove(plainTar)
	switch cand {
	case "data.tar.gz":
		f, err := os.Open(candPath)
		if err != nil {
			return err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return err
		}
		out, err := os.OpenFile(plainTar, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = gz.Close()
			_ = f.Close()
			return err
		}
		_, cerr := io.Copy(out, gz)
		_ = out.Close()
		_ = gz.Close()
		_ = f.Close()
		if cerr != nil {
			return cerr
		}
		_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "-xf", plainTar, "-C", extractRoot)
		return terr
	case "data.tar.xz":
		if _, err := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "xz", "-d", "-f", candPath); err == nil {
			_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "-xf", plainTar, "-C", extractRoot)
			return terr
		}
		_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "-xJf", candPath, "-C", extractRoot)
		return terr
	case "data.tar.zst":
		if _, err := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "zstd", "-d", "-f", candPath, "-o", plainTar); err == nil {
			_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "-xf", plainTar, "-C", extractRoot)
			return terr
		}
		_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "--zstd", "-xf", candPath, "-C", extractRoot)
		return terr
	default:
		_, terr := sysexec.RunInDir(ctx, 60*time.Second, dir, nil, nil, "tar", "-xf", candPath, "-C", extractRoot)
		return terr
	}
}

// StatusUsage queries datastore capacity via `proxmox-backup-client status --output-format json`.
func StatusUsage(ctx context.Context, bin string, cfg RepoConfig, secret string) (UsageStatus, error) {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return UsageStatus{}, err
	}
	args := []string{"status", "--repository", repoSpec, "--output-format", "json"}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	res, err := sysexec.RunInDir(ctx, 15*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	if err != nil {
		return UsageStatus{}, err
	}
	var out UsageStatus
	if uerr := json.Unmarshal([]byte(res.Stdout), &out); uerr != nil {
		return UsageStatus{}, uerr
	}
	return out, nil
}

// ListSnapshots queries snapshots via `proxmox-backup-client snapshot list --output-format json`.
func ListSnapshots(ctx context.Context, bin string, cfg RepoConfig, secret string) ([]SnapshotRecord, error) {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return nil, err
	}
	args := []string{"snapshot", "list", "--repository", repoSpec, "--output-format", "json"}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	res, err := sysexec.RunInDir(ctx, 25*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	if err != nil {
		return nil, err
	}
	var out []SnapshotRecord
	if uerr := json.Unmarshal([]byte(res.Stdout), &out); uerr != nil {
		return nil, uerr
	}
	return out, nil
}

// RestoreBlob restores a single blob or text file from a PBS snapshot to stdout.
func RestoreBlob(ctx context.Context, bin string, cfg RepoConfig, secret, snapRef, archiveFile string) (string, error) {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return "", err
	}
	args := []string{"restore", snapRef, archiveFile, "-", "--repository", repoSpec}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	res, err := sysexec.RunInDir(ctx, 30*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	if err != nil {
		return "", fmt.Errorf("pbs restore %s: %w", archiveFile, err)
	}
	return res.Stdout, nil
}

// UpdateNotes updates the notes/comment on a PBS snapshot.
func UpdateNotes(ctx context.Context, bin string, cfg RepoConfig, secret, snapRef, notes string) error {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return err
	}
	args := []string{"snapshot", "notes", "update", snapRef, strings.TrimSpace(notes), "--repository", repoSpec}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	_, uerr := sysexec.RunInDir(ctx, 20*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	return uerr
}

// UpdateProtected toggles the protected flag on a PBS snapshot.
func UpdateProtected(ctx context.Context, bin string, cfg RepoConfig, secret, snapRef string, protected bool) error {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return err
	}
	val := "false"
	if protected {
		val = "true"
	}
	args := []string{"snapshot", "protected", "update", snapRef, val, "--repository", repoSpec}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	_, uerr := sysexec.RunInDir(ctx, 20*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	return uerr
}

// ForgetSnapshot removes a PBS snapshot from the repository.
func ForgetSnapshot(ctx context.Context, bin string, cfg RepoConfig, secret, snapRef string) error {
	repoSpec, err := FormatRepository(cfg)
	if err != nil {
		return err
	}
	args := []string{"snapshot", "forget", snapRef, "--repository", repoSpec}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	_, ferr := sysexec.RunInDir(ctx, 30*time.Second, "", BuildEnv(secret, cfg.Fingerprint), nil, bin, args...)
	return ferr
}
