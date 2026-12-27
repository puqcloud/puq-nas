// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// InstallMode defines how a driver package obtains and activates its artifacts.
const (
	InstallModeBuiltin             = "builtin"
	InstallModeBuiltinPlusFirmware = "builtin_plus_firmware"
	InstallModePackageOrRepo       = "package_or_repo"
)

// DriverVersionOption describes a selectable stable driver version/branch in Driver Manager.
type DriverVersionOption struct {
	Version      string `json:"version"`
	Branch       string `json:"branch"`
	Label        string `json:"label"`
	ArchSupport  string `json:"arch_support"`
	KernelFlavor string `json:"kernel_flavor"` // "proprietary" | "open"
	DownloadURL  string `json:"download_url"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
	Recommended  bool   `json:"recommended,omitempty"`
	LegacyGPUOK  bool   `json:"legacy_gpu_ok"`
}

// HostGPUTarget describes a specific GPU or vendor-all Docker CDI target available for container passthrough.
type HostGPUTarget struct {
	CDIDevice    string   `json:"cdi_device"` // e.g. "nvidia.com/gpu=0", "nvidia.com/gpu=1", "intel.com/gpu=0"
	Vendor       string   `json:"vendor"`     // "nvidia" | "intel" | "amd" | "virtio"
	Index        int      `json:"index"`      // 0, 1, 2... or -1 for "=all"
	IsAll        bool     `json:"is_all,omitempty"`
	Label        string   `json:"label"`
	PCISlot      string   `json:"pci_slot,omitempty"`
	RenderNode   string   `json:"render_node,omitempty"`
	VAAPIDriver  string   `json:"vaapi_driver,omitempty"`
	DecodeCodecs []string `json:"decode_codecs,omitempty"`
	EncodeCodecs []string `json:"encode_codecs,omitempty"`
	DeviceNodes  []string `json:"device_nodes,omitempty"`
	SharedReady  bool     `json:"shared_ready"`
}

// HostGPUToolsStatus reports availability of host GPU diagnostic and VA-API / QuickSync user-space tools.
type HostGPUToolsStatus struct {
	VAInfoAvailable      bool     `json:"vainfo_available"`
	IntelGPUTopAvailable bool     `json:"intel_gpu_top_available"`
	CLInfoAvailable      bool     `json:"clinfo_available"`
	NvidiaSMIAvailable   bool     `json:"nvidia_smi_available"`
	InstalledVADrivers   []string `json:"installed_va_drivers,omitempty"`
}

// IntegratedGPUBIOSHint alerts the administrator when the host CPU has built-in integrated graphics
// that is currently powered off by BIOS/UEFI (e.g. Discrete-only mux mode or IGD Multi-Monitor disabled).
type IntegratedGPUBIOSHint struct {
	CPUModel        string `json:"cpu_model"`
	ExpectedVendor  string `json:"expected_vendor"` // "intel" | "amd"
	DriverID        string `json:"driver_id"`       // "intel-gpu-driver" | "amd-gpu-driver"
	ExpectedGPUName string `json:"expected_gpu_name"`
	HardwareModel   string `json:"hardware_model,omitempty"`
	DriverInstalled bool   `json:"driver_installed"`
	Summary         string `json:"summary"`
	BIOSInstruction string `json:"bios_instruction"`
}

// CatalogItem describes a driver pack managed by PUQ-NAS Driver Manager.
type CatalogItem struct {
	ID                    string                `json:"id"`
	Name                  string                `json:"name"`
	Version               string                `json:"version"`
	AvailableVersions     []DriverVersionOption `json:"available_versions,omitempty"`
	Category              string                `json:"category"` // "gpu" | "virtualization" | "network_storage"
	Vendor                string                `json:"vendor"`
	Description           string                `json:"description"`
	SPDXLicense           string                `json:"spdx_license"`
	RequiresEULA          bool                  `json:"requires_eula"`
	EULAText              string                `json:"eula_text"`
	InstallMode           string                `json:"install_mode"`
	CDIDevice             string                `json:"cdi_device,omitempty"`
	ModuleKeys            []string              `json:"module_keys,omitempty"`
	MatchVendors          []string              `json:"match_vendors,omitempty"`
	MatchClassPrefix      string                `json:"match_class_prefix,omitempty"`
	MatchClassPrefixes    []string              `json:"match_class_prefixes,omitempty"`
	MatchDeviceIDs        []string              `json:"match_device_ids,omitempty"` // "vvvv:dddd"
	DebianFirmwarePkg     string                `json:"debian_firmware_pkg,omitempty"`
	DebianFirmwareSubdirs []string              `json:"debian_firmware_subdirs,omitempty"`
	UploadHint            string                `json:"upload_hint,omitempty"`
}

// LicenseAcceptance is an immutable audit record stored in vault.luks.
type LicenseAcceptance struct {
	ID          string `json:"id"`
	PackageID   string `json:"package_id"`
	PackageName string `json:"package_name"`
	Version     string `json:"version"`
	SPDXLicense string `json:"spdx_license"`
	EULASHA256  string `json:"eula_sha256"`
	Username    string `json:"username"`
	ClientIP    string `json:"client_ip"`
	AcceptedAt  string `json:"accepted_at"`
}

// InstalledDriverRecord persists an installed driver lifecycle state in vault.luks.
type InstalledDriverRecord struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	PreviousVersion string   `json:"previous_version,omitempty"`
	Category        string   `json:"category"`
	Vendor          string   `json:"vendor"`
	SPDXLicense     string   `json:"spdx_license"`
	Enabled         bool     `json:"enabled"`
	BootGuard       string   `json:"boot_guard,omitempty"` // "" | "loading" | "active" | "quarantined"
	KernelRelease   string   `json:"kernel_release"`
	Source          string   `json:"source"` // "system-catalog" | "debian-firmware" | "uploaded-puqdrv" | "repository"
	InstallPath     string   `json:"install_path"`
	CDIDevice       string   `json:"cdi_device,omitempty"`
	CDISpecPath     string   `json:"cdi_spec_path,omitempty"`
	Modules         []string `json:"modules,omitempty"`
	ModuleKeys      []string `json:"module_keys,omitempty"`
	InstalledAt     string   `json:"installed_at"`
	LastError       string   `json:"last_error,omitempty"`
}

// DriversVaultState is persisted in vault.luks (drivers-state.json).
type DriversVaultState struct {
	RepositoryURL string                           `json:"repository_url,omitempty"`
	Installed     map[string]InstalledDriverRecord `json:"installed"`
}

// MatchedHardwareDevice summarizes a local PCI device matched to a catalog item.
type MatchedHardwareDevice struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Slot       string `json:"slot"`
	VendorID   string `json:"vendor_id"`
	DeviceID   string `json:"device_id"`
	Driver     string `json:"driver"`
	HasProblem bool   `json:"has_problem"`
}

// CDISpecSummary describes a generated Docker Container Device Interface spec.
type CDISpecSummary struct {
	Filename    string   `json:"filename"`
	Path        string   `json:"path"`
	Kind        string   `json:"kind"`
	DeviceNames []string `json:"device_names"`
	HostNodes   []string `json:"host_nodes"`
}

// DriverStatusView combines catalog metadata, installed state, and local hardware detection.
type DriverStatusView struct {
	CatalogItem
	Status          string                  `json:"status"` // "not_installed" | "installed" | "loaded" | "disabled" | "incompatible_kernel" | "quarantined" | "error"
	Installed       bool                    `json:"installed"`
	Enabled         bool                    `json:"enabled"`
	Loaded          bool                    `json:"loaded"`
	LicenseAccepted bool                    `json:"license_accepted"`
	PreviousVersion string                  `json:"previous_version,omitempty"`
	InstalledKernel string                  `json:"installed_kernel,omitempty"`
	Source          string                  `json:"source,omitempty"`
	InstallPath     string                  `json:"install_path,omitempty"`
	CDISpecPath     string                  `json:"cdi_spec_path,omitempty"`
	LastError       string                  `json:"last_error,omitempty"`
	MatchedDevices  []MatchedHardwareDevice `json:"matched_devices"`
}

// DriversOverviewResponse is returned by GET /api/v1/drivers.
type DriversOverviewResponse struct {
	KernelRelease    string                    `json:"kernel_release"`
	Arch             string                    `json:"arch"`
	SystemAppsReady  bool                      `json:"system_apps_ready"`
	SystemAppsPath   string                    `json:"system_apps_path,omitempty"`
	TempStorageReady bool                      `json:"temp_storage_ready"`
	TempStoragePath  string                    `json:"temp_storage_path,omitempty"`
	DockerEngineReady bool                     `json:"docker_engine_ready"`
	LocationWarnings []string                  `json:"location_warnings,omitempty"`
	RepositoryURL    string                    `json:"repository_url,omitempty"`
	Drivers           []DriverStatusView        `json:"drivers"`
	CDISpecs          []CDISpecSummary          `json:"cdi_specs"`
	GPUTargets        []HostGPUTarget           `json:"gpu_targets"`
	GPUTools          HostGPUToolsStatus        `json:"gpu_tools"`
	IGPUBIOSHint      *IntegratedGPUBIOSHint    `json:"igpu_bios_hint,omitempty"`
	AcceptedLicenses  []LicenseAcceptance       `json:"accepted_licenses"`
	DetectedGPUNodes  []string                  `json:"detected_gpu_nodes"`
	ActiveOperations  []DriverOperationProgress `json:"active_operations,omitempty"`
}

// EULASHA256 computes the canonical lowercase hex SHA-256 digest of license text.
func EULASHA256(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

// DefaultCatalog returns the built-in hardware-neutral driver catalog for PUQ-NAS.
func DefaultCatalog() []CatalogItem {
	return []CatalogItem{
		{
			ID:      "nvidia-gpu-driver",
			Name:    "NVIDIA GPU Driver, NVML & Docker CDI Pack",
			Version: "550.163.01",
			AvailableVersions: []DriverVersionOption{
				{
					Version:      "550.163.01",
					Branch:       "550 Production",
					Label:        "550.163.01 — Production Universal (Recommended)",
					ArchSupport:  "Maxwell, Pascal (GTX 10 / Quadro P), Volta, Turing, Ampere, Ada",
					KernelFlavor: "proprietary",
					DownloadURL:  "https://download.nvidia.com/XFree86/Linux-x86_64/550.163.01/NVIDIA-Linux-x86_64-550.163.01.run",
					SizeBytes:    307143336,
					Recommended:  true,
					LegacyGPUOK:  true,
				},
				{
					Version:      "535.274.02",
					Branch:       "535 Enterprise LTS",
					Label:        "535.274.02 — Enterprise LTS (Legacy Workstation & Tesla)",
					ArchSupport:  "Maxwell, Pascal, Volta, Turing, Ampere, Ada",
					KernelFlavor: "proprietary",
					DownloadURL:  "https://download.nvidia.com/XFree86/Linux-x86_64/535.274.02/NVIDIA-Linux-x86_64-535.274.02.run",
					SizeBytes:    341804470,
					Recommended:  false,
					LegacyGPUOK:  true,
				},
				{
					Version:      "570.195.03",
					Branch:       "570 Extended Production",
					Label:        "570.195.03 — Extended Production (Pascal through Early Blackwell)",
					ArchSupport:  "Maxwell, Pascal, Turing, Ampere, Ada & Early Blackwell",
					KernelFlavor: "proprietary",
					DownloadURL:  "https://download.nvidia.com/XFree86/Linux-x86_64/570.195.03/NVIDIA-Linux-x86_64-570.195.03.run",
					SizeBytes:    376136266,
					Recommended:  false,
					LegacyGPUOK:  true,
				},
				{
					Version:      "580.105.08",
					Branch:       "580 Modern Open-Kernel",
					Label:        "580.105.08 — Modern Open-Kernel (Turing RTX 20 / GTX 16 & Newer)",
					ArchSupport:  "Turing, Ampere, Ada, Blackwell only (excludes Pascal/Maxwell)",
					KernelFlavor: "open",
					DownloadURL:  "https://download.nvidia.com/XFree86/Linux-x86_64/580.105.08/NVIDIA-Linux-x86_64-580.105.08.run",
					SizeBytes:    396635119,
					Recommended:  false,
					LegacyGPUOK:  false,
				},
				{
					Version:      "620.73.04",
					Branch:       "620 Latest Feature",
					Label:        "620.73.04 — Latest Feature Branch (Turing, Ada, Blackwell+)",
					ArchSupport:  "Turing, Ampere, Ada, Blackwell & Next-Gen only (excludes Pascal/Maxwell)",
					KernelFlavor: "open",
					DownloadURL:  "https://download.nvidia.com/XFree86/Linux-x86_64/620.73.04/NVIDIA-Linux-x86_64-620.73.04.run",
					SizeBytes:    549727763,
					Recommended:  false,
					LegacyGPUOK:  false,
				},
			},
			Category:     "gpu",
			Vendor:       "NVIDIA Corporation",
			Description:  "Out-of-tree NVIDIA kernel modules, GSP firmware, nvidia-smi / NVML monitoring, NVENC/NVDEC libraries, and per-GPU / shared Docker CDI (/var/run/cdi/puqnas-nvidia.json) for multi-container GPU passthrough.",
			SPDXLicense:  "LicenseRef-NVIDIA-Driver-EULA AND (MIT OR GPL-2.0-only)",
			RequiresEULA: true,
			EULAText: `NVIDIA SOFTWARE LICENSE AGREEMENT (EXTERNAL EXTENSION NOTICE)

1. The PUQ-NAS base operating system and management services are licensed under GNU GPL v3.0 and do NOT bundle proprietary NVIDIA binaries.
2. Installing this driver pack downloads official NVIDIA Linux driver archives into Temporary Storage (@puq-temp), compiles matching kernel modules, and stages runtime libraries onto your encrypted System Applications (@puq-system) volume.
3. Use of NVIDIA proprietary software is governed strictly by the NVIDIA Customer License Agreement and Linux Driver EULA published by NVIDIA Corporation.
4. By accepting, you acknowledge that out-of-tree kernel modules depend on the active kernel ABI and will be automatically skipped during A/B OS upgrades until a matching driver bundle is installed.`,
			InstallMode:      InstallModePackageOrRepo,
			CDIDevice:        "nvidia.com/gpu=all",
			MatchVendors:     []string{"10de"},
			MatchClassPrefix: "03",
			UploadHint:       "Select a stable driver branch and click Download & Install for automatic download and kernel compilation, or upload an offline .puqdrv package.",
		},
		{
			ID:           "intel-gpu-driver",
			Name:         "Intel Graphics, QuickSync VA-API & Compute Pack (i915 / xe)",
			Version:      "2026.12-trixie",
			Category:     "gpu",
			Vendor:       "Intel Corporation",
			Description:  "Enables Intel CPU integrated graphics (UHD / Iris Xe) and Arc GPU drivers (i915/xe + MEI/HuC authentication), GuC/HuC/DMC firmware, Intel iHD & i965 VA-API QuickSync hardware video encode/decode, vainfo/intel_gpu_top tools, and shared multi-container Docker CDI (intel.com/gpu=0, intel.com/gpu=all).",
			SPDXLicense:  "GPL-2.0-only AND LicenseRef-Intel-Firmware",
			RequiresEULA: true,
			EULAText: `INTEL GRAPHICS FIRMWARE & KERNEL DRIVER NOTICE

1. The Linux kernel i915 and xe DRM drivers are licensed under GPL-2.0-only / MIT and staged on demand from PUQ-NAS optional modules.
2. Binary GuC/HuC/DMC firmware blobs (when fetched from Debian non-free-firmware or uploaded via .puqdrv) are redistributed under the Intel Firmware License terms and stored exclusively on @puq-system.
3. Enabling this pack activates /dev/dri/card* and /dev/dri/renderD* nodes and generates Docker CDI definitions (intel.com/gpu=all).`,
			InstallMode:           InstallModeBuiltinPlusFirmware,
			CDIDevice:             "intel.com/gpu=all",
			ModuleKeys:            []string{"drm_prereqs", "i915", "xe"},
			MatchVendors:          []string{"8086"},
			MatchClassPrefix:      "03",
			DebianFirmwarePkg:     "firmware-intel-graphics",
			DebianFirmwareSubdirs: []string{"i915", "xe"},
		},
		{
			ID:           "amd-gpu-driver",
			Name:         "AMD Radeon Graphics, VCN Media & ROCm Kernel Pack (amdgpu)",
			Version:      "2026.12-trixie",
			Category:     "gpu",
			Vendor:       "Advanced Micro Devices, Inc.",
			Description:  "Enables AMD Ryzen APU integrated graphics and Radeon GPU amdgpu kernel driver, VCN hardware video transcode firmware, non-root /dev/dri/renderD* + /dev/kfd compute nodes, and shared multi-container Docker CDI (amd.com/gpu=0, amd.com/gpu=all).",
			SPDXLicense:  "GPL-2.0-only AND LicenseRef-AMD-Firmware",
			RequiresEULA: true,
			EULAText: `AMD RADEON FIRMWARE & KERNEL DRIVER NOTICE

1. The Linux amdgpu DRM driver is licensed under MIT / GPL-2.0-only and loaded on demand after Stage 2 unlock.
2. Binary SMU/PSP/VCN/SDMA firmware blobs (when fetched from Debian non-free-firmware or uploaded via .puqdrv) are governed by the AMD Firmware Redistribution License and stored on @puq-system.
3. Enabling this pack exposes /dev/dri/* and /dev/kfd and generates Docker CDI definitions (amd.com/gpu=all).`,
			InstallMode:           InstallModeBuiltinPlusFirmware,
			CDIDevice:             "amd.com/gpu=all",
			ModuleKeys:            []string{"drm_prereqs", "amdgpu"},
			MatchVendors:          []string{"1002"},
			MatchClassPrefix:      "03",
			DebianFirmwarePkg:     "firmware-amd-graphics",
			DebianFirmwareSubdirs: []string{"amdgpu"},
		},
		{
			ID:               "virtio-qemu-guest",
			Name:             "VirtIO GPU & QEMU Virtual Display Driver Pack",
			Version:          "6.12-trixie",
			Category:         "virtualization",
			Vendor:           "Linux Kernel / VirtIO",
			Description:      "Enables on-demand VirtIO GPU, Bochs VGA (1234:1111), and QXL DRM kernel modules (/dev/dri/card*) for virtualized testbeds and headless VM consoles.",
			SPDXLicense:      "GPL-2.0-only",
			RequiresEULA:     true,
			EULAText: `LINUX KERNEL VIRTIO / DRM MODULE ACTIVATION NOTICE

1. The virtio_gpu, bochs, and qxl kernel modules are free software licensed under GNU GPL v2.0-only from Debian 13 trixie main.
2. They are excluded from default minimal boot memory and loaded on demand after Stage 2 unlock when enabled in Driver Manager.`,
			InstallMode:      InstallModeBuiltin,
			CDIDevice:        "puqnas.io/gpu=all",
			ModuleKeys:       []string{"drm_prereqs", "bochs", "virtio_gpu", "qxl"},
			MatchDeviceIDs:   []string{"1234:1111", "1af4:1050", "1b36:0100"},
			MatchClassPrefix: "03",
		},
		{
			ID:               "server-bmc-display",
			Name:             "Server BMC Display Driver Pack (Matrox G200e / ASPEED)",
			Version:          "6.12-trixie",
			Category:         "gpu",
			Vendor:           "Matrox / ASPEED (Linux Kernel DRM)",
			Description:      "Enables on-demand mgag200 (Matrox G200e) and ast (ASPEED BMC) DRM kernel drivers for server management VGA controllers.",
			SPDXLicense:      "GPL-2.0-only",
			RequiresEULA:     false,
			InstallMode:      InstallModeBuiltin,
			ModuleKeys:       []string{"drm_prereqs", "mgag200", "ast"},
			MatchVendors:     []string{"102b", "1a03"},
			MatchClassPrefix: "03",
		},
		{
			ID:           "network-storage-firmware",
			Name:         "High-Speed NIC (2.5G/10G/25G) & SAS HBA Driver/Firmware Pack",
			Version:      "2026.12-trixie",
			Category:     "network_storage",
			Vendor:       "Multi-Vendor Firmware Redistribution",
			Description:  "On-demand drivers and firmware for Realtek 2.5GbE (r8169), Intel I225/X550 (igc/ixgbe), Mellanox ConnectX (mlx5_core), and Broadcom/LSI SAS HBAs (mpt3sas/megaraid_sas).",
			SPDXLicense:  "GPL-2.0-only AND LicenseRef-Binary-Firmware-Redist",
			RequiresEULA: true,
			EULAText: `NIC & STORAGE CONTROLLER FIRMWARE REDISTRIBUTION NOTICE

1. Linux kernel drivers (r8169, igc, ixgbe, mlx5_core, mpt3sas, megaraid_sas) are licensed under GNU GPL v2.0-only.
2. Optional vendor PHY/NIC firmware files from Debian non-free-firmware are stored on @puq-system under their respective vendor redistribution terms.`,
			InstallMode:           InstallModeBuiltinPlusFirmware,
			ModuleKeys:            []string{"r8169", "igc", "ixgbe", "mlx5_core", "mpt3sas", "megaraid_sas"},
			MatchVendors:          []string{"10ec", "15b3", "1000"},
			MatchClassPrefixes:    []string{"0200", "0100", "0104", "0107"},
			DebianFirmwarePkg:     "firmware-realtek",
			DebianFirmwareSubdirs: []string{"rtl_nic"},
		},
	}
}

// CatalogByID looks up a built-in catalog item by ID.
func CatalogByID(id string) (CatalogItem, bool) {
	for _, item := range DefaultCatalog() {
		if item.ID == id {
			return item, true
		}
	}
	return CatalogItem{}, false
}

// ResolveVersionOption finds a matching version option on item (or returns the recommended/first option when requestedVersion is empty).
func ResolveVersionOption(item CatalogItem, requestedVersion string) (DriverVersionOption, bool) {
	if len(item.AvailableVersions) == 0 {
		return DriverVersionOption{}, false
	}
	req := strings.TrimSpace(requestedVersion)
	if req != "" {
		for _, opt := range item.AvailableVersions {
			if opt.Version == req {
				return opt, true
			}
		}
		return DriverVersionOption{}, false
	}
	for _, opt := range item.AvailableVersions {
		if opt.Recommended {
			return opt, true
		}
	}
	return item.AvailableVersions[0], true
}
