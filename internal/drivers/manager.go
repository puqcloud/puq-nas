// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
	puqruntime "github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	driversStateVaultFile      = "drivers-state.json"
	licenseAcceptancesVault    = "license-acceptances.json"
	defaultOptionalManifest    = "/lib/modules/optional/manifest.json"
	defaultFirmwareParamPath   = "/sys/module/firmware_class/parameters/path"
	defaultDriverRuntimeBinDir = "/run/puqnas/drivers/bin"
)

// ManagerOptions configures Driver Manager paths and hooks (primarily for unit testing).
type ManagerOptions struct {
	OptionalManifestPath  string
	FirmwareParamPath     string
	CDIDir                string
	SysRoot               string
	ProcRoot              string
	DevRoot               string
	RuntimeBinDir         string
	ResolveSystemAppsDir  func() (string, error)
	ResolveTempStorageDir func() (string, error)
	ResolveDockerSocket   func() string
	OnlinePackageBuilder  OnlinePackageBuilderFunc
	InsmodRunner          func(ctx context.Context, modPath string) error
	RmmodRunner           func(ctx context.Context, modName string) error
	VAInfoRunner          func(ctx context.Context, renderNode, driverEnv string) (string, error)
	DeviceCollector       *system.DeviceCollector
	OnChange              func(reason, severity, title, detail string)
	OnProgress            func(op DriverOperationProgress)
}

type optionalModulesManifest struct {
	KernelRelease string              `json:"kernel_release"`
	Drivers       map[string][]string `json:"drivers"`
}

// Manager orchestrates Driver Manager catalog, EULA acceptance, @puq-system staging, and CDI specs.
type Manager struct {
	rt          *puqruntime.Manager
	opts        ManagerOptions
	mu          sync.Mutex
	opsMu       sync.Mutex
	ops         map[string]DriverOperationProgress
	opCancels   map[string]context.CancelFunc
	opsLastEmit map[string]time.Time

	cacheMu           sync.Mutex
	dockerReadyCached bool
	dockerCheckedAt   time.Time
	overviewCached    *DriversOverviewResponse
	overviewCachedAt  time.Time
	overviewInFlight  bool
	overviewWaitCh    chan struct{}
}

// NewManager creates a Driver Manager backed by vault.luks via rt.
func NewManager(rt *puqruntime.Manager, opts ManagerOptions) *Manager {
	if opts.OptionalManifestPath == "" {
		opts.OptionalManifestPath = defaultOptionalManifest
	}
	if opts.FirmwareParamPath == "" {
		opts.FirmwareParamPath = defaultFirmwareParamPath
	}
	if opts.CDIDir == "" {
		opts.CDIDir = DefaultCDIDir
	}
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.DevRoot == "" {
		opts.DevRoot = "/dev"
	}
	if opts.RuntimeBinDir == "" {
		opts.RuntimeBinDir = defaultDriverRuntimeBinDir
	}
	if opts.DeviceCollector == nil {
		opts.DeviceCollector = system.NewDeviceCollector()
	}
	if opts.InsmodRunner == nil {
		opts.InsmodRunner = func(ctx context.Context, modPath string) error {
			out, err := exec.CommandContext(ctx, "insmod", modPath).CombinedOutput()
			if err != nil {
				msg := strings.TrimSpace(string(out))
				if strings.Contains(strings.ToLower(msg), "file exists") {
					return nil
				}
				return fmt.Errorf("insmod %s: %w (%s)", filepath.Base(modPath), err, msg)
			}
			return nil
		}
	}
	if opts.RmmodRunner == nil {
		opts.RmmodRunner = func(ctx context.Context, modName string) error {
			out, err := exec.CommandContext(ctx, "rmmod", modName).CombinedOutput()
			if err != nil {
				msg := strings.TrimSpace(string(out))
				if strings.Contains(strings.ToLower(msg), "not currently loaded") {
					return nil
				}
				return fmt.Errorf("rmmod %s: %w (%s)", modName, err, msg)
			}
			return nil
		}
	}
	if opts.OnlinePackageBuilder == nil {
		opts.OnlinePackageBuilder = defaultOnlineNVIDIABuilder
	}
	return &Manager{
		rt:          rt,
		opts:        opts,
		ops:         make(map[string]DriverOperationProgress),
		opCancels:   make(map[string]context.CancelFunc),
		opsLastEmit: make(map[string]time.Time),
	}
}

func newID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func (m *Manager) currentKernelRelease() string {
	data, err := os.ReadFile(filepath.Join(m.opts.ProcRoot, "sys/kernel/osrelease"))
	if err != nil {
		return "linux"
	}
	rel := strings.TrimSpace(string(data))
	if rel == "" {
		return "linux"
	}
	return rel
}

func (m *Manager) readLoadedModules() map[string]bool {
	out := make(map[string]bool)
	data, err := os.ReadFile(filepath.Join(m.opts.ProcRoot, "modules"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 {
			out[strings.ReplaceAll(fields[0], "-", "_")] = true
		}
	}
	return out
}

func (m *Manager) loadStateUnlocked() (DriversVaultState, error) {
	st := DriversVaultState{Installed: map[string]InstalledDriverRecord{}}
	if m.rt == nil {
		return st, errors.New("runtime manager unavailable")
	}
	raw, err := m.rt.ReadVaultFile(driversStateVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st); err != nil {
			return st, fmt.Errorf("parse %s: %w", driversStateVaultFile, err)
		}
	}
	if st.Installed == nil {
		st.Installed = map[string]InstalledDriverRecord{}
	}
	return st, nil
}

func (m *Manager) saveStateUnlocked(st DriversVaultState) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	if st.Installed == nil {
		st.Installed = map[string]InstalledDriverRecord{}
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := m.rt.WriteVaultFile(driversStateVaultFile, append(raw, '\n')); err != nil {
		return err
	}
	m.InvalidateOverviewCache()
	return nil
}

func (m *Manager) loadAcceptancesUnlocked() ([]LicenseAcceptance, error) {
	if m.rt == nil {
		return nil, errors.New("runtime manager unavailable")
	}
	raw, err := m.rt.ReadVaultFile(licenseAcceptancesVault)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []LicenseAcceptance{}, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return []LicenseAcceptance{}, nil
	}
	var list []LicenseAcceptance
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse %s: %w", licenseAcceptancesVault, err)
	}
	if list == nil {
		list = []LicenseAcceptance{}
	}
	return list, nil
}

func (m *Manager) saveAcceptancesUnlocked(list []LicenseAcceptance) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := m.rt.WriteVaultFile(licenseAcceptancesVault, append(raw, '\n')); err != nil {
		return err
	}
	m.InvalidateOverviewCache()
	return nil
}

func hasAcceptedLicense(list []LicenseAcceptance, pkgID, version, eulaHash string) bool {
	for _, a := range list {
		if a.PackageID == pkgID && a.Version == version && a.EULASHA256 == eulaHash {
			return true
		}
	}
	return false
}

func (m *Manager) resolveSystemAppsDir() (string, error) {
	if m.opts.ResolveSystemAppsDir == nil {
		return "", errors.New("System Applications (@puq-system) location resolver unavailable")
	}
	dir, err := m.opts.ResolveSystemAppsDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return "", errors.New("System Applications (@puq-system) volume must be configured in Control Panel -> Storage Locations before installing drivers")
	}
	return dir, nil
}

func (m *Manager) resolveTempStorageDir() (string, error) {
	if m.opts.ResolveTempStorageDir == nil {
		return "", os.ErrNotExist
	}
	dir, err := m.opts.ResolveTempStorageDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return "", os.ErrNotExist
	}
	return dir, nil
}

func (m *Manager) resolveDockerSocket() string {
	if m.opts.ResolveDockerSocket != nil {
		if s := strings.TrimSpace(m.opts.ResolveDockerSocket()); s != "" {
			return s
		}
	}
	return docker.DefaultDockerSocket
}

func (m *Manager) emit(reason, severity, title, detail string) {
	m.InvalidateOverviewCache()
	if m.opts.OnChange != nil {
		m.opts.OnChange(reason, severity, title, detail)
	}
}

// InvalidateOverviewCache clears cached DriversOverviewResponse after driver mutations.
func (m *Manager) InvalidateOverviewCache() {
	m.cacheMu.Lock()
	m.overviewCached = nil
	m.overviewCachedAt = time.Time{}
	m.cacheMu.Unlock()
}

// Overview returns the complete Driver Manager state, matched local PCI hardware, CDI specs, and license audit log.
func (m *Manager) Overview(ctx context.Context) (DriversOverviewResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.cacheMu.Lock()
	if m.overviewCached != nil && time.Since(m.overviewCachedAt) < 15*time.Second {
		cp := *m.overviewCached
		m.cacheMu.Unlock()
		return cp, nil
	}
	hasPrev := m.overviewCached != nil
	var prev DriversOverviewResponse
	if hasPrev {
		prev = *m.overviewCached
	}
	var waitCh chan struct{}
	if !m.overviewInFlight {
		m.overviewInFlight = true
		waitCh = make(chan struct{})
		m.overviewWaitCh = waitCh
		go func(ch chan struct{}) {
			_, _ = m.collectOverview(context.Background())
			m.cacheMu.Lock()
			m.overviewInFlight = false
			close(ch)
			m.cacheMu.Unlock()
		}(waitCh)
	} else {
		waitCh = m.overviewWaitCh
	}
	m.cacheMu.Unlock()

	if hasPrev {
		select {
		case <-waitCh:
			m.cacheMu.Lock()
			if m.overviewCached != nil {
				cp := *m.overviewCached
				m.cacheMu.Unlock()
				return cp, nil
			}
			m.cacheMu.Unlock()
			return prev, nil
		case <-time.After(600 * time.Millisecond):
			return prev, nil
		case <-ctx.Done():
			return prev, nil
		}
	}

	select {
	case <-waitCh:
	case <-ctx.Done():
		return DriversOverviewResponse{}, ctx.Err()
	}
	m.cacheMu.Lock()
	if m.overviewCached != nil {
		cp := *m.overviewCached
		m.cacheMu.Unlock()
		return cp, nil
	}
	m.cacheMu.Unlock()
	return m.collectOverview(ctx)
}

func (m *Manager) collectOverview(_ context.Context) (DriversOverviewResponse, error) {

	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return DriversOverviewResponse{}, err
	}
	acceptances, err := m.loadAcceptancesUnlocked()
	if err != nil {
		m.mu.Unlock()
		return DriversOverviewResponse{}, err
	}
	m.mu.Unlock()

	sysAppsDir, sysErr := m.resolveSystemAppsDir()
	tempDir, tempErr := m.resolveTempStorageDir()
	dockerReady := false
	if m.opts.ResolveDockerSocket != nil {
		m.cacheMu.Lock()
		dockerFresh := !m.dockerCheckedAt.IsZero() && time.Since(m.dockerCheckedAt) < 5*time.Second
		cachedReady := m.dockerReadyCached
		m.cacheMu.Unlock()
		if dockerFresh {
			dockerReady = cachedReady
		} else {
			dSock := m.resolveDockerSocket()
			if _, err := os.Stat(dSock); err == nil {
				pingCtx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
				dockerReady = docker.NewEngineClient(dSock).Ping(pingCtx) == nil
				cancel()
			}
			m.cacheMu.Lock()
			m.dockerReadyCached = dockerReady
			m.dockerCheckedAt = time.Now()
			m.cacheMu.Unlock()
		}
	}

	locWarnings := make([]string, 0)
	if sysErr != nil || sysAppsDir == "" {
		locWarnings = append(locWarnings, "System Applications (@puq-system) is not configured in Storage Locations. Assign a volume before installing drivers.")
	}
	if tempErr != nil || tempDir == "" {
		locWarnings = append(locWarnings, "Temporary Storage (@puq-temp) is not configured in Storage Locations. Assign a volume for driver downloads and NVIDIA kernel module builds.")
	}

	krel := m.currentKernelRelease()
	loadedMods := m.readLoadedModules()

	inv := m.opts.DeviceCollector.Collect(system.DeviceProbeOptions{
		SysRoot:  m.opts.SysRoot,
		ProcRoot: m.opts.ProcRoot,
		DevRoot:  m.opts.DevRoot,
	})
	var pciDevices []system.SystemDevice
	for _, cat := range inv.Categories {
		for _, dev := range cat.Devices {
			if dev.HardwareIDs.VendorID != "" && dev.HardwareIDs.DeviceID != "" {
				pciDevices = append(pciDevices, dev)
			}
		}
	}

	catalog := DefaultCatalog()
	views := make([]DriverStatusView, 0, len(catalog)+len(st.Installed))
	seen := make(map[string]bool)

	buildView := func(item CatalogItem) DriverStatusView {
		matched := matchHardwareForItem(item, pciDevices)
		rec, isInstalled := st.Installed[item.ID]
		ver := item.Version
		if isInstalled && rec.Version != "" {
			ver = rec.Version
		}
		eulaHash := EULASHA256(item.EULAText)
		accepted := !item.RequiresEULA || hasAcceptedLicense(acceptances, item.ID, ver, eulaHash) || hasAcceptedLicense(acceptances, item.ID, item.Version, "")
		if !accepted && len(item.AvailableVersions) > 0 {
			for _, opt := range item.AvailableVersions {
				if hasAcceptedLicense(acceptances, item.ID, opt.Version, eulaHash) {
					accepted = true
					break
				}
			}
		}

		status := "not_installed"
		loaded := false
		if isInstalled {
			status = "installed"
			loaded = isDriverLoaded(item, rec, loadedMods)
			switch {
			case rec.BootGuard == "quarantined":
				status = "quarantined"
			case !rec.Enabled:
				status = "disabled"
			case rec.KernelRelease != "" && rec.KernelRelease != "any" && rec.KernelRelease != krel:
				status = "incompatible_kernel"
			case rec.LastError != "":
				status = "error"
			case loaded:
				status = "loaded"
			}
		}

		v := DriverStatusView{
			CatalogItem:     item,
			Status:          status,
			Installed:       isInstalled,
			Enabled:         isInstalled && rec.Enabled,
			Loaded:          loaded,
			LicenseAccepted: accepted,
			MatchedDevices:  matched,
		}
		if isInstalled {
			v.Version = rec.Version
			v.PreviousVersion = rec.PreviousVersion
			v.InstalledKernel = rec.KernelRelease
			v.Source = rec.Source
			v.InstallPath = rec.InstallPath
			v.CDISpecPath = rec.CDISpecPath
			v.LastError = rec.LastError
		}
		return v
	}

	for _, item := range catalog {
		seen[item.ID] = true
		views = append(views, buildView(item))
	}
	for id, rec := range st.Installed {
		if seen[id] {
			continue
		}
		views = append(views, buildView(CatalogItem{
			ID:           rec.ID,
			Name:         rec.Name,
			Version:      rec.Version,
			Category:     rec.Category,
			Vendor:       rec.Vendor,
			SPDXLicense:  rec.SPDXLicense,
			RequiresEULA: true,
			InstallMode:  InstallModePackageOrRepo,
			CDIDevice:    rec.CDIDevice,
		}))
	}

	var gpuNodes []string
	gpuNodes = append(gpuNodes, DiscoverDRMNodesForVendor(m.opts.SysRoot, m.opts.DevRoot, nil)...)
	gpuNodes = append(gpuNodes, DiscoverNVIDIANodes(m.opts.DevRoot)...)

	pciNameBySlot := make(map[string]string, len(pciDevices))
	for _, pd := range pciDevices {
		if pd.Slot != "" && pd.Name != "" {
			pciNameBySlot[strings.ToLower(pd.Slot)] = pd.Name
		}
	}

	gpuTargets := DiscoverHostGPUTargets(m.opts.SysRoot, m.opts.DevRoot, m.opts.ProcRoot, m.opts.CDIDir)
	for i := range gpuTargets {
		gt := &gpuTargets[i]
		if !gt.IsAll && gt.PCISlot != "" {
			if pciName := pciNameBySlot[strings.ToLower(gt.PCISlot)]; pciName != "" && strings.Contains(gt.Label, "#") {
				gt.Label = fmt.Sprintf("GPU %d · %s (%s)", gt.Index, pciName, gt.PCISlot)
			}
		}
		if gt.RenderNode != "" && (gt.Vendor == "intel" || gt.Vendor == "amd" || gt.Vendor == "virtio") {
			caps := ProbeRenderNodeVAAPI(context.Background(), gt.RenderNode, gt.Vendor, m.opts.VAInfoRunner)
			gt.VAAPIDriver = caps.Driver
			gt.DecodeCodecs = caps.DecodeCodecs
			gt.EncodeCodecs = caps.EncodeCodecs
		}
	}

	if gpuNodes == nil {
		gpuNodes = []string{}
	}
	if gpuTargets == nil {
		gpuTargets = []HostGPUTarget{}
	}
	cdiSpecs := ListCDISpecs(m.opts.CDIDir)
	if cdiSpecs == nil {
		cdiSpecs = []CDISpecSummary{}
	}
	activeOps := m.ListOperations()
	if activeOps == nil {
		activeOps = []DriverOperationProgress{}
	}
	if acceptances == nil {
		acceptances = []LicenseAcceptance{}
	}

	resp := DriversOverviewResponse{
		KernelRelease:     krel,
		Arch:              runtime.GOARCH,
		SystemAppsReady:   sysErr == nil && sysAppsDir != "",
		SystemAppsPath:    sysAppsDir,
		TempStorageReady:  tempErr == nil && tempDir != "",
		TempStoragePath:   tempDir,
		DockerEngineReady: dockerReady,
		LocationWarnings:  locWarnings,
		RepositoryURL:     st.RepositoryURL,
		Drivers:           views,
		CDISpecs:          cdiSpecs,
		GPUTargets:        gpuTargets,
		GPUTools:          ProbeHostGPUTools(m.opts.RuntimeBinDir),
		IGPUBIOSHint:      DetectHiddenCPUIntegratedGPU(m.opts.SysRoot, m.opts.ProcRoot, pciDevices, st.Installed),
		AcceptedLicenses:  acceptances,
		DetectedGPUNodes:  gpuNodes,
		ActiveOperations:  activeOps,
	}
	m.cacheMu.Lock()
	m.overviewCached = &resp
	m.overviewCachedAt = time.Now()
	m.cacheMu.Unlock()
	return resp, nil
}

func matchHardwareForItem(item CatalogItem, devs []system.SystemDevice) []MatchedHardwareDevice {
	out := []MatchedHardwareDevice{}
	for _, d := range devs {
		vid := strings.ToLower(d.HardwareIDs.VendorID)
		did := strings.ToLower(d.HardwareIDs.DeviceID)
		cid := strings.ToLower(d.HardwareIDs.ClassID)
		if item.MatchClassPrefix != "" && !strings.HasPrefix(cid, strings.ToLower(item.MatchClassPrefix)) {
			continue
		}
		if len(item.MatchClassPrefixes) > 0 {
			classOK := false
			for _, cp := range item.MatchClassPrefixes {
				if strings.HasPrefix(cid, strings.ToLower(cp)) {
					classOK = true
					break
				}
			}
			if !classOK {
				continue
			}
		}
		matched := false
		for _, pair := range item.MatchDeviceIDs {
			if strings.EqualFold(pair, vid+":"+did) {
				matched = true
				break
			}
		}
		if !matched && len(item.MatchVendors) > 0 {
			for _, mv := range item.MatchVendors {
				if strings.EqualFold(mv, vid) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, MatchedHardwareDevice{
				ID:         d.ID,
				Name:       d.Name,
				Slot:       d.Slot,
				VendorID:   vid,
				DeviceID:   did,
				Driver:     d.Driver.Name,
				HasProblem: d.HasProblem,
			})
		}
	}
	return out
}

func isDriverLoaded(item CatalogItem, rec InstalledDriverRecord, loadedMods map[string]bool) bool {
	checkKeys := append([]string{}, item.ModuleKeys...)
	checkKeys = append(checkKeys, rec.ModuleKeys...)
	for _, k := range checkKeys {
		if k == "drm_prereqs" {
			continue
		}
		if loadedMods[strings.ReplaceAll(k, "-", "_")] {
			return true
		}
	}
	for _, mp := range rec.Modules {
		base := strings.TrimSuffix(filepath.Base(mp), ".ko")
		if loadedMods[strings.ReplaceAll(base, "-", "_")] {
			return true
		}
	}
	return false
}

// AcceptLicense records an admin's explicit EULA/license acceptance in vault.luks.
func (m *Manager) AcceptLicense(packageID, version, username, clientIP string) (LicenseAcceptance, error) {
	return m.AcceptLicenseWithMeta(packageID, "", version, "", "", username, clientIP)
}

// AcceptLicenseWithMeta records an admin's EULA acceptance using explicit package metadata when provided.
func (m *Manager) AcceptLicenseWithMeta(packageID, pkgName, version, spdxLicense, eulaText, username, clientIP string) (LicenseAcceptance, error) {
	packageID = strings.TrimSpace(packageID)
	if err := ValidateDriverID(packageID); err != nil {
		return LicenseAcceptance{}, err
	}
	pkgName = strings.TrimSpace(pkgName)
	version = strings.TrimSpace(version)
	spdxLicense = strings.TrimSpace(spdxLicense)

	if item, ok := CatalogByID(packageID); ok {
		if pkgName == "" {
			pkgName = item.Name
		}
		if spdxLicense == "" {
			spdxLicense = item.SPDXLicense
		}
		if eulaText == "" {
			eulaText = item.EULAText
		}
		if version == "" {
			version = item.Version
		}
	}
	if pkgName == "" {
		pkgName = packageID
	}
	if spdxLicense == "" {
		spdxLicense = "Proprietary"
	}
	if err := ValidateDriverVersion(version); err != nil {
		return LicenseAcceptance{}, err
	}
	eulaHash := EULASHA256(eulaText)

	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadAcceptancesUnlocked()
	if err != nil {
		return LicenseAcceptance{}, err
	}
	filtered := make([]LicenseAcceptance, 0, len(list)+1)
	var exact *LicenseAcceptance
	for i := range list {
		existing := list[i]
		if existing.PackageID == packageID && existing.Version == version {
			if existing.EULASHA256 == eulaHash && exact == nil {
				cp := existing
				exact = &cp
				filtered = append(filtered, existing)
			}
			continue
		}
		filtered = append(filtered, existing)
	}
	if exact != nil && len(filtered) == len(list) {
		return *exact, nil
	}
	if exact != nil {
		if err := m.saveAcceptancesUnlocked(filtered); err != nil {
			return LicenseAcceptance{}, err
		}
		return *exact, nil
	}
	rec := LicenseAcceptance{
		ID:          newID("lic"),
		PackageID:   packageID,
		PackageName: pkgName,
		Version:     version,
		SPDXLicense: spdxLicense,
		EULASHA256:  eulaHash,
		Username:    username,
		ClientIP:    clientIP,
		AcceptedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	filtered = append(filtered, rec)
	if err := m.saveAcceptancesUnlocked(filtered); err != nil {
		return LicenseAcceptance{}, err
	}
	m.emit("driver.license_accepted", "info", "Driver license accepted", fmt.Sprintf("%s (%s) accepted by %s", pkgName, version, username))
	return rec, nil
}

// SetRepositoryURL saves an external driver repository index URL in vault.luks.
func (m *Manager) SetRepositoryURL(repoURL string) error {
	repoURL = strings.TrimSpace(repoURL)
	if repoURL != "" {
		u, err := url.Parse(repoURL)
		if err != nil || !strings.EqualFold(u.Scheme, "https") {
			return errors.New("repository URL must use https://")
		}
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "" {
			return errors.New("repository URL must include a valid host")
		}
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return errors.New("repository URL cannot target loopback host")
		}
		if ip := net.ParseIP(host); ip != nil {
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsPrivate() {
				return errors.New("repository URL cannot target loopback, private, or link-local IP addresses")
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		return err
	}
	st.RepositoryURL = repoURL
	return m.saveStateUnlocked(st)
}

// InstallDriver installs and activates a built-in catalog driver onto @puq-system after verifying EULA acceptance.
func (m *Manager) InstallDriver(ctx context.Context, id, username, clientIP string) (DriverStatusView, error) {
	return m.InstallDriverWithVersion(ctx, id, "", username, clientIP)
}

// StartInstallDriverAsync validates prerequisites/EULA and launches an asynchronous download/build/install operation.
func (m *Manager) StartInstallDriverAsync(id, requestedVersion, username, clientIP string) (DriverOperationProgress, error) {
	item, targetVer, opt, hasOpt, sysAppsDir, err := m.preflightCatalogInstall(id, requestedVersion)
	if err != nil {
		return DriverOperationProgress{}, err
	}
	totalSteps := 4
	if item.InstallMode == InstallModePackageOrRepo && hasOpt {
		totalSteps = 6
	}
	opCtx, cancel := context.WithCancel(context.Background())
	initMsg := fmt.Sprintf("Preparing installation of %s (%s)...", item.Name, targetVer)
	if err := m.startDriverOp(item.ID, item.Name, targetVer, totalSteps, "validating", initMsg, cancel); err != nil {
		cancel()
		return DriverOperationProgress{}, err
	}
	go func() {
		defer cancel()
		_, runErr := m.executeCatalogInstall(opCtx, item, targetVer, opt, hasOpt, sysAppsDir, username, clientIP, true)
		if runErr != nil {
			if errors.Is(runErr, context.Canceled) {
				m.finishDriverOp(item.ID, "cancelled", "cancelled", "Driver download/installation cancelled by administrator.", "cancelled")
			} else {
				m.finishDriverOp(item.ID, "failed", "failed", "Installation failed: "+runErr.Error(), runErr.Error())
			}
			return
		}
		m.finishDriverOp(item.ID, "completed", "completed", fmt.Sprintf("%s (%s) installed and activated.", item.Name, targetVer), "")
	}()
	op, _ := m.GetOperation(item.ID)
	return op, nil
}

// InstallDriverWithVersion installs and activates a catalog driver (including selectable NVIDIA branches) synchronously.
func (m *Manager) InstallDriverWithVersion(ctx context.Context, id, requestedVersion, username, clientIP string) (DriverStatusView, error) {
	item, targetVer, opt, hasOpt, sysAppsDir, err := m.preflightCatalogInstall(id, requestedVersion)
	if err != nil {
		return DriverStatusView{}, err
	}
	totalSteps := 4
	if item.InstallMode == InstallModePackageOrRepo && hasOpt {
		totalSteps = 6
	}
	_ = m.startDriverOp(item.ID, item.Name, targetVer, totalSteps, "validating", fmt.Sprintf("Preparing installation of %s (%s)...", item.Name, targetVer), nil)
	view, runErr := m.executeCatalogInstall(ctx, item, targetVer, opt, hasOpt, sysAppsDir, username, clientIP, true)
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) {
			m.finishDriverOp(item.ID, "cancelled", "cancelled", "Driver installation cancelled.", "cancelled")
		} else {
			m.finishDriverOp(item.ID, "failed", "failed", "Installation failed: "+runErr.Error(), runErr.Error())
		}
		return DriverStatusView{}, runErr
	}
	m.finishDriverOp(item.ID, "completed", "completed", fmt.Sprintf("%s (%s) installed and activated.", item.Name, targetVer), "")
	return view, nil
}

func (m *Manager) preflightCatalogInstall(id, requestedVersion string) (CatalogItem, string, DriverVersionOption, bool, string, error) {
	if err := ValidateDriverID(id); err != nil {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", err
	}
	item, ok := CatalogByID(id)
	if !ok {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", fmt.Errorf("unknown catalog driver %q", id)
	}

	var opt DriverVersionOption
	hasOpt := false
	targetVer := item.Version
	if len(item.AvailableVersions) > 0 {
		resolved, found := ResolveVersionOption(item, requestedVersion)
		if !found {
			return CatalogItem{}, "", DriverVersionOption{}, false, "", fmt.Errorf("unsupported version %q for %s", requestedVersion, item.Name)
		}
		opt = resolved
		hasOpt = true
		targetVer = resolved.Version
	} else if strings.TrimSpace(requestedVersion) != "" && strings.TrimSpace(requestedVersion) != item.Version {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", fmt.Errorf("version %q does not match catalog version %q", requestedVersion, item.Version)
	}

	if item.InstallMode == InstallModePackageOrRepo && !hasOpt {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", fmt.Errorf("%s requires uploading a .puqdrv package (use Upload Package)", item.Name)
	}
	sysAppsDir, err := m.resolveSystemAppsDir()
	if err != nil {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", err
	}

	m.mu.Lock()
	acceptances, err := m.loadAcceptancesUnlocked()
	m.mu.Unlock()
	if err != nil {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", err
	}
	eulaHash := EULASHA256(item.EULAText)
	accepted := !item.RequiresEULA ||
		hasAcceptedLicense(acceptances, item.ID, targetVer, eulaHash) ||
		hasAcceptedLicense(acceptances, item.ID, item.Version, eulaHash)
	if !accepted && len(item.AvailableVersions) > 0 {
		for _, cand := range item.AvailableVersions {
			if hasAcceptedLicense(acceptances, item.ID, cand.Version, eulaHash) {
				accepted = true
				break
			}
		}
	}
	if !accepted {
		return CatalogItem{}, "", DriverVersionOption{}, false, "", fmt.Errorf("license acceptance is required before installing %s (%s)", item.Name, targetVer)
	}
	return item, targetVer, opt, hasOpt, sysAppsDir, nil
}

func (m *Manager) executeCatalogInstall(
	ctx context.Context,
	item CatalogItem,
	targetVer string,
	opt DriverVersionOption,
	hasOpt bool,
	sysAppsDir, username, _ string,
	trackOp bool,
) (DriverStatusView, error) {
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return DriverStatusView{}, err
	}
	prevVer := ""
	if prev, exists := st.Installed[item.ID]; exists && prev.Version != targetVer {
		prevVer = prev.Version
	}
	m.mu.Unlock()

	krel := m.currentKernelRelease()
	tempDir, _ := m.resolveTempStorageDir()

	// Branch A: Out-of-tree online download & kernel module build (e.g. NVIDIA stable branches).
	if item.InstallMode == InstallModePackageOrRepo && hasOpt {
		res, bErr := m.opts.OnlinePackageBuilder(
			ctx,
			item,
			opt,
			krel,
			sysAppsDir,
			tempDir,
			m.resolveDockerSocket(),
			func(phase, msg string, step, totalSteps, pct int, dlBytes, totBytes, speed int64, logLine string) {
				if trackOp {
					m.updateDriverOp(item.ID, phase, msg, step, totalSteps, pct, dlBytes, totBytes, speed, logLine, true, false)
				}
			},
		)
		if bErr != nil {
			return DriverStatusView{}, bErr
		}

		if trackOp {
			m.updateDriverOp(item.ID, "activating", fmt.Sprintf("Loading NVIDIA %s kernel modules and generating multi-GPU Docker CDI...", res.Version),
				6, 6, 96, 0, 0, 0, "Activating kernel modules and Docker CDI definitions", false, true)
		}
		rec := InstalledDriverRecord{
			ID:              item.ID,
			Name:            item.Name,
			Version:         res.Version,
			PreviousVersion: prevVer,
			Category:        item.Category,
			Vendor:          item.Vendor,
			SPDXLicense:     item.SPDXLicense,
			Enabled:         true,
			BootGuard:       "loading",
			KernelRelease:   res.KernelRelease,
			Source:          "online-nvidia-build",
			InstallPath:     res.InstallDir,
			CDIDevice:       item.CDIDevice,
			Modules:         res.Modules,
			InstalledAt:     time.Now().UTC().Format(time.RFC3339),
		}
		m.saveSingleRecord(rec)

		if actErr := m.activateOneDriver(ctx, sysAppsDir, &rec, krel); actErr != nil {
			rec.BootGuard = "quarantined"
			rec.LastError = actErr.Error()
			m.saveSingleRecord(rec)
			return DriverStatusView{}, actErr
		}
		rec.BootGuard = "active"
		m.saveSingleRecord(rec)
		m.opts.DeviceCollector.Collect(system.DeviceProbeOptions{
			SysRoot: m.opts.SysRoot, ProcRoot: m.opts.ProcRoot, DevRoot: m.opts.DevRoot, ForceRefresh: true,
		})
		m.emit("driver.installed", "info", "Driver installed", fmt.Sprintf("%s (%s) downloaded, compiled, and activated by %s", item.Name, res.Version, username))
		return m.lookupDriverView(ctx, item.ID)
	}

	// Branch B: Built-in or Built-in + Firmware online download & activation.
	installDir := filepath.Join(sysAppsDir, "drivers", item.ID, targetVer)
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return DriverStatusView{}, fmt.Errorf("prepare driver dir on @puq-system: %w", err)
	}
	stageTempDir := tempDir
	if stageTempDir == "" {
		stageTempDir = filepath.Join(sysAppsDir, ".staging")
		_ = os.MkdirAll(stageTempDir, 0o755)
	}

	source := "system-catalog"
	if item.InstallMode == InstallModeBuiltinPlusFirmware && item.DebianFirmwarePkg != "" {
		if trackOp {
			m.updateDriverOp(item.ID, "downloading", fmt.Sprintf("Connecting to Debian trixie firmware mirror for %s...", item.DebianFirmwarePkg),
				2, 4, 15, 0, 0, 0, "Fetching "+item.DebianFirmwarePkg+" from deb.debian.org", true, true)
		}
		fwDir := filepath.Join(installDir, "firmware")
		fwErr := DownloadAndExtractDebianFirmwareWithProgress(
			ctx,
			"trixie",
			item.DebianFirmwarePkg,
			item.DebianFirmwareSubdirs,
			fwDir,
			stageTempDir,
			func(phase, message string, downloadedBytes, totalBytes, speedBps int64) {
				if !trackOp {
					return
				}
				pct := 20
				step := 2
				if phase == "extracting" {
					pct = 75
					step = 3
				} else if totalBytes > 0 {
					pct = 15 + int((downloadedBytes*55)/totalBytes)
					if pct > 72 {
						pct = 72
					}
				}
				m.updateDriverOp(item.ID, phase, message, step, 4, pct, downloadedBytes, totalBytes, speedBps, "", true, phase == "extracting")
			},
		)
		if fwErr != nil {
			return DriverStatusView{}, fmt.Errorf("download firmware package %s: %w", item.DebianFirmwarePkg, fwErr)
		}
		source = "debian-firmware"
	} else if trackOp {
		m.updateDriverOp(item.ID, "staging", fmt.Sprintf("Staging %s configuration on @puq-system...", item.Name),
			2, 4, 55, 0, 0, 0, "Staging optional kernel module manifest", true, true)
	}

	// Record metadata manifest on @puq-system
	metaRaw, _ := json.MarshalIndent(item, "", "  ")
	_ = os.WriteFile(filepath.Join(installDir, "catalog-item.json"), append(metaRaw, '\n'), 0o644)

	if trackOp {
		m.updateDriverOp(item.ID, "activating", fmt.Sprintf("Loading kernel modules and generating Docker CDI for %s...", item.Name),
			4, 4, 90, 0, 0, 0, "Activating kernel modules and Docker CDI definitions", false, true)
	}

	rec := InstalledDriverRecord{
		ID:              item.ID,
		Name:            item.Name,
		Version:         targetVer,
		PreviousVersion: prevVer,
		Category:        item.Category,
		Vendor:          item.Vendor,
		SPDXLicense:     item.SPDXLicense,
		Enabled:         true,
		BootGuard:       "loading",
		KernelRelease:   "any",
		Source:          source,
		InstallPath:     installDir,
		CDIDevice:       item.CDIDevice,
		ModuleKeys:      item.ModuleKeys,
		InstalledAt:     time.Now().UTC().Format(time.RFC3339),
	}
	m.saveSingleRecord(rec)

	if actErr := m.activateOneDriver(ctx, sysAppsDir, &rec, krel); actErr != nil {
		rec.BootGuard = "quarantined"
		rec.LastError = actErr.Error()
		m.saveSingleRecord(rec)
		return DriverStatusView{}, actErr
	}
	rec.BootGuard = "active"
	m.saveSingleRecord(rec)
	m.opts.DeviceCollector.Collect(system.DeviceProbeOptions{
		SysRoot: m.opts.SysRoot, ProcRoot: m.opts.ProcRoot, DevRoot: m.opts.DevRoot, ForceRefresh: true,
	})
	m.emit("driver.installed", "info", "Driver installed", fmt.Sprintf("%s (%s) activated by %s", item.Name, targetVer, username))
	return m.lookupDriverView(ctx, item.ID)
}

func (m *Manager) lookupDriverView(ctx context.Context, id string) (DriverStatusView, error) {
	ov, err := m.Overview(ctx)
	if err != nil {
		return DriverStatusView{}, err
	}
	for _, v := range ov.Drivers {
		if v.ID == id {
			return v, nil
		}
	}
	return DriverStatusView{}, nil
}

// InstallFromPuqDrv stages and activates a local or uploaded .puqdrv bundle onto @puq-system.
func (m *Manager) InstallFromPuqDrv(ctx context.Context, archivePath, username, clientIP string, acceptLicense bool) (DriverStatusView, error) {
	sysAppsDir, err := m.resolveSystemAppsDir()
	if err != nil {
		return DriverStatusView{}, err
	}

	stageBase, _ := m.resolveTempStorageDir()
	if stageBase != "" {
		stageBase = filepath.Join(stageBase, "downloads")
		_ = os.MkdirAll(stageBase, 0o755)
	}
	tmpDir, err := os.MkdirTemp(stageBase, "puqdrv-stage-*")
	if err != nil {
		return DriverStatusView{}, err
	}
	defer os.RemoveAll(tmpDir)

	man, err := ExtractPuqDrv(archivePath, tmpDir)
	if err != nil {
		return DriverStatusView{}, err
	}

	if acceptLicense {
		if _, err := m.AcceptLicenseWithMeta(man.ID, man.Name, man.Version, man.SPDXLicense, man.EULAText, username, clientIP); err != nil {
			return DriverStatusView{}, err
		}
	} else {
		m.mu.Lock()
		acceptances, err := m.loadAcceptancesUnlocked()
		m.mu.Unlock()
		if err != nil {
			return DriverStatusView{}, err
		}
		if !hasAcceptedLicense(acceptances, man.ID, man.Version, EULASHA256(man.EULAText)) {
			return DriverStatusView{}, fmt.Errorf("license acceptance is required for %s (%s)", man.Name, man.Version)
		}
	}

	krel := m.currentKernelRelease()
	if man.KernelRelease != "" && man.KernelRelease != "any" && man.KernelRelease != krel {
		return DriverStatusView{}, fmt.Errorf("driver kernel ABI %q does not match active kernel %q", man.KernelRelease, krel)
	}

	driversRoot := filepath.Clean(filepath.Join(sysAppsDir, "drivers"))
	installDir := filepath.Clean(filepath.Join(driversRoot, man.ID, man.Version))
	if !strings.HasPrefix(installDir, driversRoot+string(os.PathSeparator)) {
		return DriverStatusView{}, fmt.Errorf("unsafe driver install path for %q", man.ID)
	}
	_ = os.RemoveAll(installDir)
	if err := os.MkdirAll(filepath.Dir(installDir), 0o755); err != nil {
		return DriverStatusView{}, err
	}
	if err := copyDirRecursive(tmpDir, installDir); err != nil {
		return DriverStatusView{}, err
	}

	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return DriverStatusView{}, err
	}
	prevVer := ""
	if prev, exists := st.Installed[man.ID]; exists && prev.Version != man.Version {
		prevVer = prev.Version
	}
	rec := InstalledDriverRecord{
		ID:              man.ID,
		Name:            man.Name,
		Version:         man.Version,
		PreviousVersion: prevVer,
		Category:        man.Category,
		Vendor:          man.Vendor,
		SPDXLicense:     man.SPDXLicense,
		Enabled:         true,
		BootGuard:       "loading",
		KernelRelease:   man.KernelRelease,
		Source:          "uploaded-puqdrv",
		InstallPath:     installDir,
		CDIDevice:       man.CDIDevice,
		Modules:         man.Modules,
		InstalledAt:     time.Now().UTC().Format(time.RFC3339),
	}
	st.Installed[man.ID] = rec
	if err := m.saveStateUnlocked(st); err != nil {
		m.mu.Unlock()
		return DriverStatusView{}, err
	}
	m.mu.Unlock()

	if actErr := m.activateOneDriver(ctx, sysAppsDir, &rec, krel); actErr != nil {
		rec.BootGuard = "quarantined"
		rec.LastError = actErr.Error()
		m.saveSingleRecord(rec)
		return DriverStatusView{}, actErr
	}
	rec.BootGuard = "active"
	m.saveSingleRecord(rec)
	m.opts.DeviceCollector.Collect(system.DeviceProbeOptions{
		SysRoot: m.opts.SysRoot, ProcRoot: m.opts.ProcRoot, DevRoot: m.opts.DevRoot, ForceRefresh: true,
	})
	m.emit("driver.installed", "info", "Driver package installed", fmt.Sprintf("%s (%s) installed from .puqdrv by %s", man.Name, man.Version, username))

	ov, err := m.Overview(ctx)
	if err != nil {
		return DriverStatusView{}, err
	}
	for _, v := range ov.Drivers {
		if v.ID == man.ID {
			return v, nil
		}
	}
	return DriverStatusView{}, nil
}

func (m *Manager) saveSingleRecord(rec InstalledDriverRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		return
	}
	st.Installed[rec.ID] = rec
	_ = m.saveStateUnlocked(st)
}

// EnableDriver enables and activates an installed driver.
func (m *Manager) EnableDriver(ctx context.Context, id string) error {
	if err := ValidateDriverID(id); err != nil {
		return err
	}
	sysAppsDir, err := m.resolveSystemAppsDir()
	if err != nil {
		return err
	}
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	rec, ok := st.Installed[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("driver %q is not installed", id)
	}
	rec.Enabled = true
	rec.BootGuard = "loading"
	rec.LastError = ""
	st.Installed[id] = rec
	_ = m.saveStateUnlocked(st)
	m.mu.Unlock()

	if err := m.activateOneDriver(ctx, sysAppsDir, &rec, m.currentKernelRelease()); err != nil {
		rec.BootGuard = "quarantined"
		rec.LastError = err.Error()
		m.saveSingleRecord(rec)
		return err
	}
	rec.BootGuard = "active"
	m.saveSingleRecord(rec)
	return nil
}

// DisableDriver disables an installed driver and removes its CDI spec.
func (m *Manager) DisableDriver(ctx context.Context, id string) error {
	if err := ValidateDriverID(id); err != nil {
		return err
	}
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	rec, ok := st.Installed[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("driver %q is not installed", id)
	}
	rec.Enabled = false
	rec.BootGuard = ""
	if rec.CDISpecPath != "" {
		_ = os.Remove(rec.CDISpecPath)
		rec.CDISpecPath = ""
	}
	st.Installed[id] = rec
	if err := m.saveStateUnlocked(st); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()

	for i := len(rec.Modules) - 1; i >= 0; i-- {
		modName := strings.TrimSuffix(filepath.Base(rec.Modules[i]), ".ko")
		modName = strings.ReplaceAll(modName, "-", "_")
		if modName != "" {
			_ = m.opts.RmmodRunner(ctx, modName)
		}
	}
	for i := len(rec.ModuleKeys) - 1; i >= 0; i-- {
		k := rec.ModuleKeys[i]
		if k != "drm_prereqs" {
			_ = m.opts.RmmodRunner(ctx, k)
		}
	}
	if id == "nvidia-gpu-driver" {
		_ = os.Remove("/usr/local/bin/nvidia-smi")
	}
	return nil
}

// RollbackDriver switches an installed driver back to its previous_version on @puq-system.
func (m *Manager) RollbackDriver(ctx context.Context, id string) error {
	if err := ValidateDriverID(id); err != nil {
		return err
	}
	sysAppsDir, err := m.resolveSystemAppsDir()
	if err != nil {
		return err
	}
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	rec, ok := st.Installed[id]
	if !ok || rec.PreviousVersion == "" {
		m.mu.Unlock()
		return fmt.Errorf("no previous version available for rollback of %q", id)
	}
	prevDir := filepath.Join(sysAppsDir, "drivers", id, rec.PreviousVersion)
	if _, err := os.Stat(prevDir); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("previous version directory %s missing: %w", prevDir, err)
	}
	curVer := rec.Version
	rec.Version = rec.PreviousVersion
	rec.PreviousVersion = curVer
	rec.InstallPath = prevDir
	rec.Enabled = true
	rec.BootGuard = "loading"
	rec.LastError = ""
	st.Installed[id] = rec
	_ = m.saveStateUnlocked(st)
	m.mu.Unlock()

	if err := m.activateOneDriver(ctx, sysAppsDir, &rec, m.currentKernelRelease()); err != nil {
		rec.BootGuard = "quarantined"
		rec.LastError = err.Error()
		m.saveSingleRecord(rec)
		return err
	}
	rec.BootGuard = "active"
	m.saveSingleRecord(rec)
	return nil
}

// RemoveDriver removes an installed driver and cleans up its @puq-system directory and CDI spec.
func (m *Manager) RemoveDriver(ctx context.Context, id string) error {
	if err := ValidateDriverID(id); err != nil {
		return err
	}
	_ = m.DisableDriver(ctx, id)
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if _, ok := st.Installed[id]; !ok {
		m.mu.Unlock()
		return nil
	}
	delete(st.Installed, id)
	if err := m.saveStateUnlocked(st); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()

	if sysAppsDir, dirErr := m.resolveSystemAppsDir(); dirErr == nil {
		driversRoot := filepath.Clean(filepath.Join(sysAppsDir, "drivers"))
		pkgDir := filepath.Clean(filepath.Join(driversRoot, id))
		if strings.HasPrefix(pkgDir, driversRoot+string(os.PathSeparator)) {
			_ = os.RemoveAll(pkgDir)
		}
	}
	return nil
}

// ActivateInstalledDrivers runs after Stage 2 unlock and @puq-system mount, applying enabled drivers safely.
func (m *Manager) ActivateInstalledDrivers(ctx context.Context) {
	sysAppsDir, err := m.resolveSystemAppsDir()
	if err != nil {
		return
	}
	m.mu.Lock()
	st, err := m.loadStateUnlocked()
	if err != nil {
		m.mu.Unlock()
		return
	}
	krel := m.currentKernelRelease()
	ids := make([]string, 0, len(st.Installed))
	for id := range st.Installed {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		rec := st.Installed[id]
		if !rec.Enabled {
			continue
		}
		// Crash-loop / unclean boot protection per ADR-002.
		if rec.BootGuard == "loading" {
			rec.BootGuard = "quarantined"
			rec.Enabled = false
			rec.LastError = "Previous driver load did not complete cleanly; quarantined to protect NAS boot."
			st.Installed[id] = rec
			m.emit("driver.quarantined", "warning", "Driver quarantined", rec.Name+": "+rec.LastError)
			continue
		}
		if rec.KernelRelease != "" && rec.KernelRelease != "any" && rec.KernelRelease != krel {
			rec.LastError = fmt.Sprintf("Incompatible with kernel %s (built for %s)", krel, rec.KernelRelease)
			st.Installed[id] = rec
			continue
		}
		rec.BootGuard = "loading"
		st.Installed[id] = rec
		_ = m.saveStateUnlocked(st)
		m.mu.Unlock()

		actErr := m.activateOneDriver(ctx, sysAppsDir, &rec, krel)

		m.mu.Lock()
		st, _ = m.loadStateUnlocked()
		if actErr != nil {
			rec.BootGuard = "quarantined"
			rec.LastError = actErr.Error()
			m.emit("driver.error", "warning", "Driver activation failed", rec.Name+": "+actErr.Error())
		} else {
			rec.BootGuard = "active"
		}
		st.Installed[id] = rec
	}
	_ = m.saveStateUnlocked(st)
	m.mu.Unlock()
}

func (m *Manager) activateOneDriver(ctx context.Context, sysAppsDir string, rec *InstalledDriverRecord, krel string) error {
	// 1. Stage firmware into active firmware search directory so kernel firmware_class finds it.
	fwSrc := filepath.Join(rec.InstallPath, "firmware")
	if info, err := os.Stat(fwSrc); err == nil && info.IsDir() {
		activeFW := filepath.Join(sysAppsDir, "drivers", "active", "firmware")
		_ = os.MkdirAll(activeFW, 0o755)
		_ = copyDirRecursive(fwSrc, activeFW)
		_ = os.WriteFile(m.opts.FirmwareParamPath, []byte(activeFW), 0o644)
	}

	// 2. Load optional kernel modules listed in /lib/modules/optional/manifest.json.
	if len(rec.ModuleKeys) > 0 {
		if rawMan, err := os.ReadFile(m.opts.OptionalManifestPath); err == nil {
			var optMan optionalModulesManifest
			if json.Unmarshal(rawMan, &optMan) == nil {
				for _, key := range rec.ModuleKeys {
					for _, koPath := range optMan.Drivers[key] {
						if err := m.opts.InsmodRunner(ctx, koPath); err != nil {
							return err
						}
					}
				}
			}
		}
	}

	// 3. Load out-of-tree modules from @puq-system/drivers/<id>/<ver>/modules/<krel>/*.ko.
	if len(rec.Modules) > 0 {
		// Ensure core DRM prerequisites are loaded first if present in optional manifest.
		if rawMan, err := os.ReadFile(m.opts.OptionalManifestPath); err == nil {
			var optMan optionalModulesManifest
			if json.Unmarshal(rawMan, &optMan) == nil {
				for _, koPath := range optMan.Drivers["drm_prereqs"] {
					_ = m.opts.InsmodRunner(ctx, koPath)
				}
			}
		}
		cleanInstall := filepath.Clean(rec.InstallPath)
		for _, modRel := range rec.Modules {
			if err := ValidateDriverModulePath(modRel); err != nil {
				return err
			}
			cand := filepath.Clean(filepath.Join(cleanInstall, "modules", krel, modRel))
			modPath := filepath.Clean(filepath.Join(cleanInstall, modRel))
			if strings.HasPrefix(cand, cleanInstall+string(os.PathSeparator)) {
				if _, err := os.Stat(cand); err == nil {
					modPath = cand
				}
			}
			if !strings.HasPrefix(modPath, cleanInstall+string(os.PathSeparator)) {
				return fmt.Errorf("unsafe driver module path %q", modRel)
			}
			if err := m.opts.InsmodRunner(ctx, modPath); err != nil {
				return err
			}
		}
	}

	// 4. Stage user-space binaries/libs (e.g. nvidia-smi wrapper) if present.
	binSrc := filepath.Join(rec.InstallPath, "bin")
	libSrc := filepath.Join(rec.InstallPath, "lib")
	var extraMounts []string
	if info, err := os.Stat(libSrc); err == nil && info.IsDir() {
		extraMounts = append(extraMounts, libSrc)
	}
	if entries, err := os.ReadDir(binSrc); err == nil && len(entries) > 0 {
		_ = os.MkdirAll(m.opts.RuntimeBinDir, 0o755)
		for _, e := range entries {
			if e.IsDir() || ValidateDriverBinName(e.Name()) != nil {
				continue
			}
			wrapperPath := filepath.Join(m.opts.RuntimeBinDir, e.Name())
			script := fmt.Sprintf("#!/bin/sh\nexport LD_LIBRARY_PATH=%s\"${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\"\nexec %s \"$@\"\n",
				shellSingleQuote(libSrc), shellSingleQuote(filepath.Join(binSrc, e.Name())))
			_ = os.WriteFile(wrapperPath, []byte(script), 0o755)
			if e.Name() == "nvidia-smi" {
				_ = os.Remove("/usr/local/bin/nvidia-smi")
				_ = os.Symlink(wrapperPath, "/usr/local/bin/nvidia-smi")
			}
		}
	}

	// 5. Generate multi-GPU Docker CDI spec (individual GPU indices 0, 1, ... + "all" for shared & per-card passthrough).
	if rec.CDIDevice != "" {
		kind := strings.Split(rec.CDIDevice, "=")[0]
		var cards []DiscoveredGPUCard
		var allNodes []string
		var cdiFile string
		var env []string
		var mountSpecs []CDIMountSpec
		for _, em := range extraMounts {
			mountSpecs = append(mountSpecs, CDIMountSpec{HostPath: em, ContainerPath: em})
		}
		switch {
		case strings.HasPrefix(kind, "nvidia.com/"):
			cdiFile = "puqnas-nvidia.json"
			EnsureNVIDIADeviceNodes(m.opts.SysRoot, m.opts.ProcRoot, m.opts.DevRoot, filepath.Join(m.opts.RuntimeBinDir, "nvidia-smi"))
			EnsureDRMDeviceNodes(m.opts.SysRoot, m.opts.DevRoot)
			cards, allNodes = DiscoverNVIDIACards(m.opts.SysRoot, m.opts.DevRoot, m.opts.ProcRoot)
			if nvMounts := BuildNVIDIACDIMounts(rec.InstallPath); len(nvMounts) > 0 {
				mountSpecs = nvMounts
			}
			env = []string{
				"NVIDIA_VISIBLE_DEVICES=all",
				"NVIDIA_DRIVER_CAPABILITIES=all",
				"LD_LIBRARY_PATH=/usr/lib/x86_64-linux-gnu:/usr/local/nvidia/lib64",
			}
		case strings.HasPrefix(kind, "intel.com/"):
			cdiFile = "puqnas-intel.json"
			EnsureDRMDeviceNodes(m.opts.SysRoot, m.opts.DevRoot)
			cards = DiscoverDRMCardsForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"8086"})
			allNodes = DiscoverDRMNodesForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"8086"})
			if filepath.Clean(m.opts.DevRoot) == "/dev" {
				mountSpecs = append(mountSpecs, BuildDRMCDIMounts("/")...)
			}
			env = []string{
				"PUQ_GPU_VENDOR=intel",
				"PUQ_VAAPI_RENDER_NODE=",
			}
		case strings.HasPrefix(kind, "amd.com/"):
			cdiFile = "puqnas-amd.json"
			EnsureDRMDeviceNodes(m.opts.SysRoot, m.opts.DevRoot)
			cards = DiscoverDRMCardsForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"1002"})
			allNodes = DiscoverDRMNodesForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"1002"})
			if filepath.Clean(m.opts.DevRoot) == "/dev" {
				mountSpecs = append(mountSpecs, BuildDRMCDIMounts("/")...)
			}
			env = []string{
				"PUQ_GPU_VENDOR=amd",
				"PUQ_VAAPI_RENDER_NODE=",
			}
		default:
			cdiFile = "puqnas-virtio.json"
			EnsureDRMDeviceNodes(m.opts.SysRoot, m.opts.DevRoot)
			cards = DiscoverDRMCardsForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"1234", "1af4", "1b36"})
			allNodes = DiscoverDRMNodesForVendor(m.opts.SysRoot, m.opts.DevRoot, []string{"1234", "1af4", "1b36"})
		}
		if specPath, err := WriteMultiGPUCDISpecDetailed(m.opts.CDIDir, cdiFile, kind, cards, allNodes, mountSpecs, env); err == nil {
			rec.CDISpecPath = specPath
		}
	}
	return nil
}

func copyDirRecursive(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode()&0o777)
		if err != nil {
			return err
		}
		_, cErr := io.Copy(out, in)
		_ = out.Close()
		return cErr
	})
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
