// SPDX-License-Identifier: GPL-3.0-or-later

package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/bundle"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/update"
	"github.com/puqcloud/puq-nas/internal/version"
)

const (
	// OfficialRepoURL is the default upstream PUQ-NAS GitHub Release manifest URL.
	OfficialRepoURL = update.DefaultManifestURL
	// MinTargetDiskBytes enforces at least 14 GiB capacity (12 GiB system area + pool headroom).
	MinTargetDiskBytes uint64 = 14 * 1024 * 1024 * 1024
	// VaultSizeBytes is the size of the LUKS2 encrypted config vault on md0.
	VaultSizeBytes int64 = 256 * 1024 * 1024
	// MaxBundleBytes caps downloaded/uploaded .puqos bundle size at 1.5 GiB.
	MaxBundleBytes int64 = 1536 * 1024 * 1024
)

const (
	StateIdle      = "idle"
	StateRunning   = "running"
	StateCompleted = "completed"
	StateFailed    = "failed"
)

var hostnameRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,62}$`)

// SourcesInfo lists available OS bundle installation sources.
type SourcesInfo struct {
	USBBundles      []bundle.USBBundleInfo `json:"usb_bundles"`
	OfficialRepoURL string                 `json:"official_repo_url"`
	UploadedBundle  *bundle.InspectResult  `json:"uploaded_bundle,omitempty"`
}

// OnlineManifestResult describes the latest signed GitHub Release manifest.
type OnlineManifestResult struct {
	Online            bool             `json:"online"`
	Manifest          *update.Manifest `json:"manifest,omitempty"`
	SignatureVerified bool             `json:"signature_verified"`
	Error             string           `json:"error,omitempty"`
}

// InstallRequest defines the user-confirmed installation parameters.
type InstallRequest struct {
	Hostname        string   `json:"hostname"`
	TargetDisks     []string `json:"target_disks"`
	SourceType      string   `json:"source_type"`
	SourceRef       string   `json:"source_ref"`
	ConfirmWipe     bool     `json:"confirm_wipe"`
	ConfirmKeySaved bool     `json:"confirm_key_saved"`
}

// StepLog records one timestamped installation progress entry.
type StepLog struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}

// InstallStatus describes the live execution state of the installer engine.
type InstallStatus struct {
	State              string    `json:"state"`
	Progress           int       `json:"progress"`
	CurrentStep        string    `json:"current_step"`
	Steps              []StepLog `json:"steps"`
	Error              string    `json:"error,omitempty"`
	InstalledOSVersion string    `json:"installed_os_version,omitempty"`
	InstalledDisks     []string  `json:"installed_disks,omitempty"`
	NodeID             string    `json:"node_id,omitempty"`
	DownloadPercent    int       `json:"download_percent,omitempty"`
	DownloadBytes      int64     `json:"download_bytes,omitempty"`
	DownloadTotal      int64     `json:"download_total,omitempty"`
	DownloadSpeedBps   int64     `json:"download_speed_bps,omitempty"`
}

// Manager coordinates bundle staging, key generation, and disk installation.
type Manager struct {
	mu sync.Mutex

	BootMountDir  string
	MD0MountDir   string
	VaultMountDir string
	StagingDir    string

	preflightFn func() system.PreflightInfo

	masterKey      *MasterKeyInfo
	uploadedBundle *bundle.InspectResult
	uploadedPath   string
	status         InstallStatus
}

// NewManager creates an installer Manager with default Linux runtime paths.
func NewManager() *Manager {
	return &Manager{
		BootMountDir:  "/mnt/boot",
		MD0MountDir:   "/mnt/md0",
		VaultMountDir: "/mnt/vault",
		StagingDir:    "/tmp/puqnas-install",
		preflightFn:   system.CollectPreflight,
		status: InstallStatus{
			State:       StateIdle,
			Progress:    0,
			CurrentStep: "Ready to install",
			Steps:       []StepLog{},
		},
	}
}

// Sources reports discovered Boot USB .puqos bundles, official URL, and any verified upload.
func (m *Manager) Sources() SourcesInfo {
	m.mu.Lock()
	defer m.mu.Unlock()

	var uploadedCopy *bundle.InspectResult
	if m.uploadedBundle != nil {
		cp := *m.uploadedBundle
		uploadedCopy = &cp
	}

	return SourcesInfo{
		USBBundles:      bundle.DiscoverUSBBundles(m.BootMountDir),
		OfficialRepoURL: OfficialRepoURL,
		UploadedBundle:  uploadedCopy,
	}
}

// FetchOnlineManifest queries GitHub Releases for the latest signed manifest.json.
func (m *Manager) FetchOnlineManifest(ctx context.Context) OnlineManifestResult {
	client := &http.Client{Timeout: 15 * time.Second}
	manifest, _, _, err := update.FetchManifest(ctx, client, OfficialRepoURL, "")
	if err != nil {
		return OnlineManifestResult{Online: false, Error: err.Error()}
	}
	if sigErr := update.VerifyManifestSignature(*manifest, ""); sigErr != nil {
		return OnlineManifestResult{
			Online:            true,
			Manifest:          manifest,
			SignatureVerified: false,
			Error:             sigErr.Error(),
		}
	}
	return OnlineManifestResult{
		Online:            true,
		Manifest:          manifest,
		SignatureVerified: true,
	}
}

// GenerateKey returns the existing key or generates a fresh 256-bit LUKS2 passphrase.
func (m *Manager) GenerateKey(force bool) (*MasterKeyInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.status.State == StateRunning {
		return nil, errors.New("cannot regenerate key while installation is running")
	}
	if m.masterKey != nil && !force {
		cp := *m.masterKey
		return &cp, nil
	}

	key, err := GenerateMasterKey()
	if err != nil {
		return nil, err
	}
	m.masterKey = key
	cp := *key
	return &cp, nil
}

// CurrentKey returns the current generated master key if available.
func (m *Manager) CurrentKey() (*MasterKeyInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.masterKey == nil {
		return nil, false
	}
	cp := *m.masterKey
	return &cp, true
}

// SaveUploadedBundle writes an uploaded .puqos file to StagingDir and verifies its manifest/SHA-256.
func (m *Manager) SaveUploadedBundle(r io.Reader, origFilename string) (*bundle.InspectResult, error) {
	m.mu.Lock()
	if m.status.State == StateRunning {
		m.mu.Unlock()
		return nil, errors.New("cannot upload bundle while installation is running")
	}
	stagingDir := m.StagingDir
	m.mu.Unlock()

	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, fmt.Errorf("create staging directory: %w", err)
	}

	dstPath := filepath.Join(stagingDir, "uploaded.puqos")
	tmpPath := dstPath + ".part"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create staging bundle: %w", err)
	}

	n, copyErr := io.Copy(f, io.LimitReader(r, MaxBundleBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("save uploaded bundle: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("close uploaded bundle: %w", closeErr)
	}
	if n > MaxBundleBytes {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("uploaded bundle exceeds %d MiB limit", MaxBundleBytes/(1024*1024))
	}

	bootVer := m.preflightFn().BootVersion
	if bootVer == "" {
		bootVer = version.BootVersion
	}

	res, err := bundle.InspectAndVerify(tmpPath, bootVer)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("invalid OS bundle: %w", err)
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalize staged bundle: %w", err)
	}
	res.BundlePath = dstPath
	if origFilename != "" {
		res.BundleName = filepath.Base(origFilename)
	}

	m.mu.Lock()
	m.uploadedPath = dstPath
	m.uploadedBundle = res
	cp := *res
	m.mu.Unlock()

	return &cp, nil
}

// Status returns a snapshot of the current installer status and step logs.
func (m *Manager) Status() InstallStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	cp := m.status
	cp.Steps = append([]StepLog(nil), m.status.Steps...)
	cp.InstalledDisks = append([]string(nil), m.status.InstalledDisks...)
	return cp
}

// StartInstall validates inputs and launches the background disk installation workflow.
func (m *Manager) StartInstall(req InstallRequest) error {
	preflight := m.preflightFn()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.status.State == StateRunning {
		return errors.New("installation is already in progress")
	}
	if m.status.State == StateCompleted {
		return errors.New("installation already completed; reboot server to start PUQ-NAS")
	}

	if err := m.validateRequestLocked(req, preflight); err != nil {
		return err
	}

	keyCopy := *m.masterKey
	uploadedPath := m.uploadedPath
	m.status = InstallStatus{
		State:       StateRunning,
		Progress:    2,
		CurrentStep: "Validating installation request",
		Steps: []StepLog{{
			Time:    time.Now().UTC().Format("15:04:05"),
			Message: "Installation started",
		}},
	}

	go m.runInstall(req, preflight, keyCopy, uploadedPath)
	return nil
}

func (m *Manager) validateRequestLocked(req InstallRequest, preflight system.PreflightInfo) error {
	if !req.ConfirmWipe {
		return errors.New("explicit confirmation required: all target disks will be formatted")
	}
	if !req.ConfirmKeySaved {
		return errors.New("explicit confirmation required: save the LUKS2 master key before installing")
	}
	if m.masterKey == nil || m.masterKey.Passphrase == "" {
		return errors.New("master encryption key has not been generated yet")
	}

	host := strings.TrimSpace(req.Hostname)
	if !hostnameRegex.MatchString(host) {
		return errors.New("hostname must be 1-63 alphanumeric characters or hyphens")
	}
	if len(req.TargetDisks) == 0 {
		return errors.New("select at least one target disk")
	}

	diskByPath := make(map[string]system.DiskInfo, len(preflight.Disks))
	for _, d := range preflight.Disks {
		diskByPath[d.DevPath] = d
	}

	seen := make(map[string]bool, len(req.TargetDisks))
	for _, dev := range req.TargetDisks {
		if seen[dev] {
			return fmt.Errorf("duplicate target disk %s", dev)
		}
		seen[dev] = true

		info, ok := diskByPath[dev]
		if !ok {
			return fmt.Errorf("unknown target disk %s", dev)
		}
		if info.IsBootUSB {
			return fmt.Errorf("disk %s is the Read-Only Boot USB and cannot be targeted", dev)
		}
		if info.ReadOnly {
			return fmt.Errorf("disk %s is read-only", dev)
		}
		if info.SizeBytes < MinTargetDiskBytes {
			return fmt.Errorf("disk %s is smaller than required 14 GiB minimum", dev)
		}
	}

	switch req.SourceType {
	case "usb":
		ref := strings.TrimSpace(req.SourceRef)
		if ref == "" {
			return errors.New("select a .puqos OS bundle on the Boot USB")
		}
		if err := m.ensureSafeUSBPath(ref); err != nil {
			return err
		}
	case "upload":
		if m.uploadedBundle == nil || m.uploadedPath == "" {
			return errors.New("upload and verify a .puqos OS bundle first")
		}
	case "official":
		// OfficialRepoURL used.
	case "url":
		parsed, err := url.Parse(strings.TrimSpace(req.SourceRef))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("enter a valid http:// or https:// mirror URL")
		}
	default:
		return fmt.Errorf("unsupported source_type %q", req.SourceType)
	}

	return nil
}

func (m *Manager) ensureSafeUSBPath(ref string) error {
	cleanBoot := filepath.Clean(m.BootMountDir)
	cleanRef := filepath.Clean(ref)
	if !strings.HasPrefix(cleanRef, cleanBoot+string(filepath.Separator)) {
		return errors.New("USB OS bundle path must reside inside the mounted Boot USB directory")
	}
	return nil
}

func (m *Manager) updateProgress(pct int, step string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.status.Progress = pct
	m.status.CurrentStep = step
	m.status.Steps = append(m.status.Steps, StepLog{
		Time:    time.Now().UTC().Format("15:04:05"),
		Message: step,
	})
}

func (m *Manager) setDownloadProgress(p update.DownloadProgress) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.status.DownloadPercent = p.Percent
	m.status.DownloadBytes = p.DownloadedBytes
	m.status.DownloadTotal = p.TotalBytes
	m.status.DownloadSpeedBps = p.SpeedBps
	if p.TotalBytes > 0 {
		m.status.CurrentStep = fmt.Sprintf("Downloading %s (%d%%)", p.Filename, p.Percent)
	}
}

func (m *Manager) failInstall(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	msg := err.Error()
	m.status.State = StateFailed
	m.status.CurrentStep = "Installation failed"
	m.status.Error = msg
	m.status.Steps = append(m.status.Steps, StepLog{
		Time:    time.Now().UTC().Format("15:04:05"),
		Message: "ERROR: " + msg,
	})
}

func (m *Manager) runInstall(req InstallRequest, preflight system.PreflightInfo, key MasterKeyInfo, uploadedPath string) {
	hostname := strings.TrimSpace(req.Hostname)
	nodeID := key.NodeID
	if nodeID == "" {
		nodeID = GenerateNodeID()
	}

	// 1. Resolve & Verify OS bundle BEFORE modifying any disk (or defer download to md0 if RAM is constrained).
	var bundlePath string
	var inspected *bundle.InspectResult
	var deferredOfficialAsset *update.AssetInfo
	if req.SourceType == "official" {
		m.updateProgress(8, "Fetching and verifying GitHub Release manifest")
		res := m.FetchOnlineManifest(context.Background())
		if !res.Online || res.Manifest == nil {
			m.failInstall(fmt.Errorf("failed to fetch GitHub Release manifest: %s", res.Error))
			return
		}
		if !res.SignatureVerified {
			m.failInstall(fmt.Errorf("GitHub Release manifest signature verification failed: %s", res.Error))
			return
		}
		if res.Manifest.OSBundle == nil || strings.TrimSpace(res.Manifest.OSBundle.URL) == "" {
			m.failInstall(errors.New("GitHub Release manifest does not include an OS bundle"))
			return
		}
		asset := res.Manifest.OSBundle
		availRAM := availableRAMBytes()
		if availRAM > 0 && availRAM < asset.SizeBytes+(512<<20) {
			deferredOfficialAsset = asset
			m.updateProgress(16, fmt.Sprintf("Low RAM detected (%d MiB free); will stream OS %s directly to md0 staging", availRAM/(1024*1024), res.Manifest.Version))
		} else {
			m.updateProgress(10, fmt.Sprintf("Downloading OS %s (%s) from GitHub Releases", res.Manifest.Version, asset.Filename))
			if err := os.MkdirAll(m.StagingDir, 0o700); err != nil {
				m.failInstall(err)
				return
			}
			bundlePath = filepath.Join(m.StagingDir, "downloaded.puqos")
			client := &http.Client{Timeout: 30 * time.Minute}
			if err := update.DownloadResumable(context.Background(), client, asset.URL, bundlePath, asset.SizeBytes, asset.SHA256, m.setDownloadProgress); err != nil {
				m.failInstall(fmt.Errorf("download OS bundle: %w", err))
				return
			}
			var err error
			inspected, err = bundle.InspectAndVerify(bundlePath, preflight.BootVersion)
			if err != nil {
				m.failInstall(fmt.Errorf("OS bundle verification failed: %w", err))
				return
			}
			if inspected.Compatibility == bundle.CompatIncompatible {
				m.failInstall(errors.New(inspected.CompatMessage))
				return
			}
			m.updateProgress(18, fmt.Sprintf("Verified OS %s (min_boot_version %s)", inspected.Manifest.OSVersion, inspected.Manifest.MinBootVersion))
		}
	} else {
		m.updateProgress(10, "Resolving and verifying OS bundle (SHA-256 + boot_version)")
		var err error
		bundlePath, inspected, err = m.resolveAndVerifySource(req, preflight.BootVersion, uploadedPath)
		if err != nil {
			m.failInstall(err)
			return
		}
		if inspected.Compatibility == bundle.CompatIncompatible {
			m.failInstall(errors.New(inspected.CompatMessage))
			return
		}
		m.updateProgress(18, fmt.Sprintf("Verified OS %s (min_boot_version %s)", inspected.Manifest.OSVersion, inspected.Manifest.MinBootVersion))
	}

	// 2. Stop existing MD arrays and wipe target disks.
	m.updateProgress(25, "Stopping existing RAID arrays and wiping target disks")
	_ = runCmd("", nil, "mdadm", "--stop", "--scan")
	_ = runCmd("", nil, "mdadm", "--stop", "/dev/md0")
	_ = runCmd("", nil, "mdadm", "--stop", "/dev/md1")

	for _, dev := range req.TargetDisks {
		p1, p2 := partitionPaths(dev)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
		_ = runCmd("", nil, "wipefs", "-a", dev)
		if err := runCmd("", nil, "sgdisk", "--zap-all", dev); err != nil {
			m.failInstall(fmt.Errorf("zap GPT on %s: %w", dev, err))
			return
		}
	}

	// 3. Partition 12 GiB GPT system area on each target disk.
	m.updateProgress(38, "Creating 12 GiB GPT system partitions (10 GiB p1 + 2 GiB p2)")
	part1Devs := make([]string, 0, len(req.TargetDisks))
	part2Devs := make([]string, 0, len(req.TargetDisks))
	for _, dev := range req.TargetDisks {
		if err := runCmd("", nil, "sgdisk",
			"-n", "1:2048:+10G", "-t", "1:FD00", "-c", "1:PUQ-SYS",
			"-n", "2:0:+2G", "-t", "2:FD00", "-c", "2:PUQ-SWAP",
			dev,
		); err != nil {
			m.failInstall(fmt.Errorf("partition %s: %w", dev, err))
			return
		}
		_ = runCmd("", nil, "blockdev", "--rereadpt", dev)
		p1, p2 := partitionPaths(dev)
		if err := waitForPartitions(p1, p2, 5*time.Second); err != nil {
			m.failInstall(fmt.Errorf("wait partitions on %s: %w", dev, err))
			return
		}
		part1Devs = append(part1Devs, p1)
		part2Devs = append(part2Devs, p2)
	}

	// 4. Create md0 (10 GiB) and md1 (2 GiB) RAID 1 arrays.
	m.updateProgress(50, fmt.Sprintf("Creating system RAID 1 arrays md0 (10 GiB) and md1 (2 GiB) across %d disks", len(req.TargetDisks)))
	nStr := strconv.Itoa(len(req.TargetDisks))
	md0Args := append([]string{
		"--create", "/dev/md0",
		"--level=1",
		"--raid-devices=" + nStr,
		"--metadata=1.2",
		"--bitmap=internal",
		"--homehost=puqnas",
		"--name=sys",
		"--assume-clean", "--force", "--run",
	}, part1Devs...)
	if err := runCmd("", nil, "mdadm", md0Args...); err != nil {
		m.failInstall(fmt.Errorf("create md0 RAID 1: %w", err))
		return
	}

	md1Args := append([]string{
		"--create", "/dev/md1",
		"--level=1",
		"--raid-devices=" + nStr,
		"--metadata=1.2",
		"--bitmap=internal",
		"--homehost=puqnas",
		"--name=swap",
		"--assume-clean", "--force", "--run",
	}, part2Devs...)
	if err := runCmd("", nil, "mdadm", md1Args...); err != nil {
		m.failInstall(fmt.Errorf("create md1 RAID 1: %w", err))
		return
	}

	// 5. Format md0 and mount at /mnt/md0.
	m.updateProgress(62, "Formatting md0 (ext4 PUQSYS) and extracting OS image into slot-a")
	if err := runCmd("", nil, "mkfs.ext4", "-F", "-L", "PUQSYS", "/dev/md0"); err != nil {
		m.failInstall(fmt.Errorf("mkfs.ext4 /dev/md0: %w", err))
		return
	}
	if err := os.MkdirAll(m.MD0MountDir, 0o755); err != nil {
		m.failInstall(err)
		return
	}
	if err := runCmd("", nil, "mount", "-t", "ext4", "/dev/md0", m.MD0MountDir); err != nil {
		m.failInstall(fmt.Errorf("mount /dev/md0: %w", err))
		return
	}
	defer func() {
		syscall.Sync()
		_ = runCmd("", nil, "umount", m.MD0MountDir)
		_ = runCmd("", nil, "mdadm", "--stop", "/dev/md0")
		_ = runCmd("", nil, "mdadm", "--stop", "/dev/md1")
		syscall.Sync()
	}()

	for _, rel := range []string{"slot-a", "slot-b", "staging", "config/network", "config/tls"} {
		if err := os.MkdirAll(filepath.Join(m.MD0MountDir, rel), 0o755); err != nil {
			m.failInstall(err)
			return
		}
	}

	if deferredOfficialAsset != nil {
		m.updateProgress(64, fmt.Sprintf("Downloading OS bundle (%s) directly to md0 staging", deferredOfficialAsset.Filename))
		bundlePath = filepath.Join(m.MD0MountDir, "staging", "downloaded.puqos")
		client := &http.Client{Timeout: 30 * time.Minute}
		if err := update.DownloadResumable(context.Background(), client, deferredOfficialAsset.URL, bundlePath, deferredOfficialAsset.SizeBytes, deferredOfficialAsset.SHA256, m.setDownloadProgress); err != nil {
			m.failInstall(fmt.Errorf("download OS bundle to md0: %w", err))
			return
		}
		defer os.Remove(bundlePath)
		var err error
		inspected, err = bundle.InspectAndVerify(bundlePath, preflight.BootVersion)
		if err != nil {
			m.failInstall(fmt.Errorf("OS bundle verification failed: %w", err))
			return
		}
		if inspected.Compatibility == bundle.CompatIncompatible {
			m.failInstall(errors.New(inspected.CompatMessage))
			return
		}
	}

	if err := bundle.ExtractToSlot(bundlePath, filepath.Join(m.MD0MountDir, "slot-a")); err != nil {
		m.failInstall(fmt.Errorf("extract OS into slot-a: %w", err))
		return
	}

	bootState := map[string]any{
		"active_slot":      "slot-a",
		"pending_slot":     "",
		"boot_attempts":    0,
		"os_version":       inspected.Manifest.OSVersion,
		"min_boot_version": inspected.Manifest.MinBootVersion,
		"installed_at":     time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeJSONFile(filepath.Join(m.MD0MountDir, "boot.state"), bootState, 0o644); err != nil {
		m.failInstall(fmt.Errorf("write boot.state: %w", err))
		return
	}

	// 6. Write unencrypted Stage 1 config (network + TLS + minimal system.json ONLY).
	m.updateProgress(74, "Writing Stage 1 open config (network + TLS) to md0/config/")
	if err := m.writeStage1Config(hostname, nodeID, preflight.Interfaces); err != nil {
		m.failInstall(fmt.Errorf("write Stage 1 config: %w", err))
		return
	}

	// 7. Create mandatory LUKS2 encrypted config vault (md0/vault.luks -> config-enc/).
	m.updateProgress(84, "Creating mandatory LUKS2 encrypted config vault (vault.luks)")
	if err := m.createConfigVault(hostname, nodeID, key.Passphrase, req.TargetDisks); err != nil {
		m.failInstall(fmt.Errorf("create LUKS2 vault: %w", err))
		return
	}

	// 8. Finalize: flush, unmount, and cleanly stop md0/md1 before signaling completion.
	m.updateProgress(96, "Syncing filesystems and finalizing system RAID arrays")
	syscall.Sync()
	_ = runCmd("", nil, "umount", m.MD0MountDir)
	_ = runCmd("", nil, "mdadm", "--stop", "/dev/md0")
	_ = runCmd("", nil, "mdadm", "--stop", "/dev/md1")
	syscall.Sync()
	_ = os.RemoveAll(m.StagingDir)

	m.mu.Lock()
	m.status.State = StateCompleted
	m.status.Progress = 100
	m.status.CurrentStep = "Installation complete"
	m.status.InstalledOSVersion = inspected.Manifest.OSVersion
	m.status.InstalledDisks = append([]string(nil), req.TargetDisks...)
	m.status.NodeID = nodeID
	m.status.Steps = append(m.status.Steps, StepLog{
		Time:    time.Now().UTC().Format("15:04:05"),
		Message: fmt.Sprintf("PUQ-NAS %s installed cleanly on %d disks; ready to reboot", inspected.Manifest.OSVersion, len(req.TargetDisks)),
	})
	m.mu.Unlock()
}

func (m *Manager) resolveAndVerifySource(req InstallRequest, bootVer string, uploadedPath string) (string, *bundle.InspectResult, error) {
	var targetPath string
	switch req.SourceType {
	case "usb":
		if err := m.ensureSafeUSBPath(req.SourceRef); err != nil {
			return "", nil, err
		}
		targetPath = filepath.Clean(req.SourceRef)
	case "upload":
		targetPath = uploadedPath
	case "official", "url":
		dlURL := OfficialRepoURL
		if req.SourceType == "url" {
			dlURL = strings.TrimSpace(req.SourceRef)
		}
		if err := os.MkdirAll(m.StagingDir, 0o700); err != nil {
			return "", nil, err
		}
		targetPath = filepath.Join(m.StagingDir, "downloaded.puqos")
		if err := downloadBundle(dlURL, targetPath); err != nil {
			return "", nil, err
		}
	default:
		return "", nil, fmt.Errorf("unsupported source_type %q", req.SourceType)
	}

	res, err := bundle.InspectAndVerify(targetPath, bootVer)
	if err != nil {
		return "", nil, fmt.Errorf("OS bundle verification failed: %w", err)
	}
	return targetPath, res, nil
}

func downloadBundle(rawURL, dstPath string) error {
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Get(rawURL) // #nosec G107 -- explicit admin-supplied mirror URL
	if err != nil {
		return fmt.Errorf("download bundle from %s: %w", rawURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download bundle failed with HTTP %d from %s", resp.StatusCode, rawURL)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, MaxBundleBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return fmt.Errorf("write downloaded bundle: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return closeErr
	}
	if n > MaxBundleBytes {
		_ = os.Remove(dstPath)
		return fmt.Errorf("downloaded bundle exceeds %d MiB limit", MaxBundleBytes/(1024*1024))
	}
	return nil
}

func (m *Manager) writeStage1Config(hostname, nodeID string, ifaces []system.NetInterface) error {
	sysCfg := map[string]any{
		"node_id":     nodeID,
		"hostname":    hostname,
		"web_port":    3035,
		"encryption":  "mandatory-luks2",
		"stage1_only": true,
	}
	if err := writeJSONFile(filepath.Join(m.MD0MountDir, "config", "system.json"), sysCfg, 0o644); err != nil {
		return err
	}

	netIfaces := make([]map[string]any, 0, len(ifaces))
	for _, nic := range ifaces {
		netIfaces = append(netIfaces, map[string]any{
			"name": nic.Name,
			"mac":  nic.MAC,
			"mode": "dhcp",
		})
	}
	netCfg := map[string]any{
		"hostname":   hostname,
		"interfaces": netIfaces,
	}
	if err := writeJSONFile(filepath.Join(m.MD0MountDir, "config", "network", "default.json"), netCfg, 0o644); err != nil {
		return err
	}

	certPEM, keyPEM, err := GenerateSelfSignedTLS(hostname)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(m.MD0MountDir, "config", "tls", "server.crt"), certPEM, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(m.MD0MountDir, "config", "tls", "server.key"), keyPEM, 0o600); err != nil {
		return err
	}
	return nil
}

func (m *Manager) createConfigVault(hostname, nodeID, passphrase string, targetDisks []string) error {
	vaultImg := filepath.Join(m.MD0MountDir, "vault.luks")
	f, err := os.OpenFile(vaultImg, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(VaultSizeBytes); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	loopDev, err := runCmdOutput("losetup", "-f", "--show", vaultImg)
	if err != nil {
		return fmt.Errorf("attach loop device: %w", err)
	}
	loopDev = strings.TrimSpace(loopDev)
	defer func() {
		_ = runCmd("", nil, "losetup", "-d", loopDev)
	}()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if err := runCmd(passphrase, noUdevEnv, "cryptsetup",
		"luksFormat",
		"--type", "luks2",
		"--batch-mode",
		"--cipher", "aes-xts-plain64",
		"--key-size", "512",
		"--hash", "sha256",
		"--pbkdf", "argon2id",
		"--pbkdf-memory", "262144",
		"--pbkdf-parallel", "2",
		"--label", "PUQVAULT",
		"--key-file=-",
		loopDev,
	); err != nil {
		return fmt.Errorf("cryptsetup luksFormat: %w", err)
	}

	if err := runCmd(passphrase, noUdevEnv, "cryptsetup",
		"open", "--type", "luks2", "--key-file=-", loopDev, "puq_vault",
	); err != nil {
		return fmt.Errorf("cryptsetup open: %w", err)
	}
	defer func() {
		_ = runCmd("", noUdevEnv, "cryptsetup", "close", "puq_vault")
	}()

	mapperDev := "/dev/mapper/puq_vault"
	if err := runCmd("", nil, "mkfs.ext4", "-F", "-L", "PUQVAULT", mapperDev); err != nil {
		return fmt.Errorf("mkfs.ext4 vault: %w", err)
	}

	if err := os.MkdirAll(m.VaultMountDir, 0o700); err != nil {
		return err
	}
	if err := runCmd("", nil, "mount", "-t", "ext4", mapperDev, m.VaultMountDir); err != nil {
		return fmt.Errorf("mount vault: %w", err)
	}
	defer func() {
		syscall.Sync()
		_ = runCmd("", nil, "umount", m.VaultMountDir)
	}()

	cfgEncDir := filepath.Join(m.VaultMountDir, "config-enc")
	if err := os.MkdirAll(cfgEncDir, 0o700); err != nil {
		return err
	}

	adminHash, err := HashPasswordPBKDF2("puq-nas")
	if err != nil {
		return err
	}
	authCfg := map[string]any{
		"users": []map[string]any{{
			"username":             "admin",
			"role":                 "admin",
			"password_hash":        adminHash,
			"must_change_password": true,
			"enabled":              true,
		}},
	}
	if err := writeJSONFile(filepath.Join(cfgEncDir, "auth.json"), authCfg, 0o600); err != nil {
		return err
	}
	targetSet := make(map[string]bool, len(targetDisks))
	for _, td := range targetDisks {
		targetSet[td] = true
	}
	internalUSBs := map[string]bool{}
	for _, d := range system.CollectPreflight().Disks {
		if d.BusType == "USB" && !d.IsBootUSB && targetSet[d.DevPath] {
			if d.DevPath != "" {
				internalUSBs[d.DevPath] = true
			}
			if d.ByPath != "" {
				internalUSBs[d.ByPath] = true
			}
			if d.DiskUUID != "" {
				internalUSBs[d.DiskUUID] = true
			}
		}
	}
	poolsInit := map[string]any{"pools": []any{}}
	if len(internalUSBs) > 0 {
		poolsInit["internal_usb_disks"] = internalUSBs
	}
	if err := writeJSONFile(filepath.Join(cfgEncDir, "pools.json"), poolsInit, 0o600); err != nil {
		return err
	}
	if err := writeJSONFile(filepath.Join(cfgEncDir, "shares.json"), map[string]any{"shares": []any{}}, 0o600); err != nil {
		return err
	}
	if tz := system.DetectDHCPTimezone("/run/dhcp_timezone", "/run/dhcp_tz_posix"); tz != "" {
		regInit := map[string]any{
			"timezone":            tz,
			"time_mode":           "ntp",
			"ntp_server":          "pool.ntp.org",
			"ntp_service_enabled": false,
		}
		if err := writeJSONFile(filepath.Join(cfgEncDir, "regional-options.json"), regInit, 0o600); err != nil {
			return err
		}
	}
	servicesCfg := map[string]any{
		"nfs":    map[string]any{"enabled": false},
		"smb":    map[string]any{"enabled": false},
		"ftp":    map[string]any{"enabled": false},
		"sftp":   map[string]any{"enabled": false},
		"webdav": map[string]any{"enabled": false},
		"rsync":  map[string]any{"enabled": false},
		"docker": map[string]any{"enabled": false, "pool_id": ""},
	}
	if err := writeJSONFile(filepath.Join(cfgEncDir, "services.json"), servicesCfg, 0o600); err != nil {
		return err
	}
	metaCfg := map[string]any{
		"node_id":        nodeID,
		"hostname":       hostname,
		"created_at":     time.Now().UTC().Format(time.RFC3339),
		"schema_version": 1,
	}
	if err := writeJSONFile(filepath.Join(cfgEncDir, "meta.json"), metaCfg, 0o600); err != nil {
		return err
	}
	return nil
}

// TriggerReboot schedules a host reboot shortly after returning HTTP 200.
func (m *Manager) TriggerReboot() {
	go func() {
		time.Sleep(1500 * time.Millisecond)
		syscall.Sync()
		if err := exec.Command("reboot", "-f").Run(); err != nil {
			_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
		}
	}()
}

func partitionPaths(diskDev string) (string, string) {
	if len(diskDev) > 0 {
		last := diskDev[len(diskDev)-1]
		if last >= '0' && last <= '9' {
			return diskDev + "p1", diskDev + "p2"
		}
	}
	return diskDev + "1", diskDev + "2"
}

func waitForPartitions(p1, p2 string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err1 := os.Stat(p1)
		_, err2 := os.Stat(p2)
		if err1 == nil && err2 == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("partition device nodes %s / %s did not appear within %s", p1, p2, timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func runCmd(stdinText string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, errMsg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func runCmdOutput(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, errMsg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func writeJSONFile(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, mode)
}

func availableRAMBytes() int64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil && kb > 0 {
					return kb * 1024
				}
			}
		}
	}
	return 0
}
