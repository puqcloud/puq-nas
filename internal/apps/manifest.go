// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/docker"
)

var (
	validAppIDRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,48}$`)
	validSlotIDRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	validServiceNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,48}$`)
	validConfigKeyRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,48}$`)
)

// LicenseSpec describes the licensing metadata of a PUQ App package.
type LicenseSpec struct {
	SPDX        string `json:"spdx"`
	Proprietary bool   `json:"proprietary,omitempty"`
	EULAFile    string `json:"eula_file,omitempty"`
	EULAURL     string `json:"eula_url,omitempty"`
}

// InstancePolicy configures per-user-instance lifecycle defaults.
type InstancePolicy struct {
	DefaultIdleSleepMinutes   int  `json:"default_idle_sleep_minutes,omitempty"`
	AllowAdminOverride        bool `json:"allow_admin_override,omitempty"`
	DeleteUserDataOnUserDelete bool `json:"delete_user_data_on_user_delete,omitempty"`
}

// StorageSlotSpec declares a named persistent volume slot.
type StorageSlotSpec struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Description   string `json:"description,omitempty"`
	ContainerPath string `json:"container_path"`
	TierHint      string `json:"tier_hint"` // "flash" | "any"
	Required      bool   `json:"required"`
}

// SharedFolderRequest declares a named shared-folder mount for shared-service apps.
type SharedFolderRequest struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Description   string `json:"description,omitempty"`
	ContainerPath string `json:"container_path"`
	Mode          string `json:"mode"` // "ro" | "rw"
	Required      bool   `json:"required"`
}

// FolderAccessSpec declares how the app accesses NAS folders.
type FolderAccessSpec struct {
	MountUserHome            bool                  `json:"mount_user_home,omitempty"`
	MountUserPermittedShares bool                  `json:"mount_user_permitted_shares,omitempty"`
	SharedFolders            []SharedFolderRequest `json:"shared_folders,omitempty"`
}

// WindowSpec declares a UI window exposed via /app/<id><path>.
type WindowSpec struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Path            string `json:"path"`
	Role            string `json:"role"`                        // "user" | "admin"
	Icon            string `json:"icon,omitempty"`              // Optional per-window icon path inside .puqapp
	MainMenu        *bool  `json:"main_menu,omitempty"`         // nil defaults to true
	OpenMode        string `json:"open_mode,omitempty"`         // "window" | "new_tab" | "both" (default "both")
	DefaultOpenMode string `json:"default_open_mode,omitempty"` // "window" | "new_tab" (default "window")
	DefaultWidth    int    `json:"default_width,omitempty"`
	DefaultHeight   int    `json:"default_height,omitempty"`
}

// PortSpec declares an external host port requested by the app.
type PortSpec struct {
	ID              string `json:"id"`
	Protocol        string `json:"protocol"` // "tcp" | "udp"
	ContainerPort   int    `json:"container_port"`
	DefaultHostPort int    `json:"default_host_port"`
	Configurable    bool   `json:"configurable,omitempty"`
	Description     string `json:"description,omitempty"`
}

// ScheduledTaskSpec declares a background task registered into Task Scheduler.
type ScheduledTaskSpec struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Description      string `json:"description,omitempty"`
	Schedule         string `json:"schedule"`
	OverlapPolicy    string `json:"overlap_policy,omitempty"`
	EnabledByDefault bool   `json:"enabled_by_default,omitempty"`
}

// TrayPopoverSize constrains custom tray popover iframe dimensions.
type TrayPopoverSize struct {
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

// TraySpec configures per-user taskbar tray integration for a PUQ App (TASK-050).
type TraySpec struct {
	Enabled         bool              `json:"enabled"`
	Icon            string            `json:"icon,omitempty"`
	Icons           map[string]string `json:"icons,omitempty"`
	Tooltip         string            `json:"tooltip,omitempty"`
	StatusEndpoint  string            `json:"status_endpoint,omitempty"`
	ActionEndpoint  string            `json:"action_endpoint,omitempty"`
	PopoverURL      string            `json:"popover_url,omitempty"`
	PopoverSize     *TrayPopoverSize  `json:"popover_size,omitempty"`
	PollIntervalSec int               `json:"poll_interval_sec,omitempty"`
	DefaultWindow   string            `json:"default_window,omitempty"`
}

// IntegrationsSpec declares Desktop & Scheduler integrations.
type IntegrationsSpec struct {
	Tray           bool                `json:"tray,omitempty"`
	Widget         bool                `json:"widget,omitempty"`
	Notifications  bool                `json:"notifications,omitempty"`
	ScheduledTasks []ScheduledTaskSpec `json:"scheduled_tasks,omitempty"`
}

// ConfigFieldSpec declares an installation/settings form field.
type ConfigFieldSpec struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"` // "string" | "number" | "boolean" | "password" | "select"
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// HardwareRequestsSpec declares optional physical seat/display/peripheral requirements (TASK-084).
type HardwareRequestsSpec struct {
	DisplayMode string `json:"display_mode,omitempty"` // "none" | "wayland-seat" | "exclusive-kms"
	GPU         bool   `json:"gpu,omitempty"`
	Audio       bool   `json:"audio,omitempty"`
	Input       bool   `json:"input,omitempty"`
	USB         bool   `json:"usb,omitempty"`
	Bluetooth   bool   `json:"bluetooth,omitempty"`
}

// WidgetSpec configures Desktop Widgets Sidebar integration (TASK-084).
type WidgetSpec struct {
	Enabled    bool   `json:"enabled"`
	Title      string `json:"title,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	RefreshSec int    `json:"refresh_sec,omitempty"`
}

// AppManifest is the canonical puq-app.json structure.
type AppManifest struct {
	SchemaVersion    string                `json:"schema_version"`
	ID               string                `json:"id"`
	Name             string                `json:"name"`
	Version          string                `json:"version"`
	MinPUQNASVersion string                `json:"min_puqnas_version"`
	Developer        string                `json:"developer"`
	License          *LicenseSpec          `json:"license,omitempty"`
	Category         string                `json:"category"`
	Description      string                `json:"description"`
	Icon             string                `json:"icon,omitempty"`
	PrimaryService   string                `json:"primary_service"`
	ExecutionMode    string                `json:"execution_mode"` // "shared-service" | "shared-personal" | "per-user-instance" | "hybrid"
	InstancePolicy   *InstancePolicy       `json:"instance_policy,omitempty"`
	StorageSlots     []StorageSlotSpec     `json:"storage_slots,omitempty"`
	FolderAccess     *FolderAccessSpec     `json:"folder_access,omitempty"`
	Windows          []WindowSpec          `json:"windows"`
	Ports            []PortSpec            `json:"ports,omitempty"`
	Permissions      []string              `json:"permissions,omitempty"`
	DockerAccess     string                `json:"docker_access,omitempty"` // "none" | "readonly" | "user_scope" | "raw"
	Integrations     *IntegrationsSpec     `json:"integrations,omitempty"`
	Tray             *TraySpec             `json:"tray,omitempty"`
	Widget           *WidgetSpec           `json:"widget,omitempty"`
	HardwareRequests *HardwareRequestsSpec `json:"hardware_requests,omitempty"`
	ConfigSchema     []ConfigFieldSpec     `json:"config_schema,omitempty"`
	Locales          []string              `json:"locales,omitempty"`
	ReleaseNotes     []string              `json:"release_notes,omitempty"`
	Screenshots      []string              `json:"screenshots,omitempty"`
	Beta             bool                  `json:"beta,omitempty"`
	ImportantUpdate  bool                  `json:"important_update,omitempty"`
}

// ComposeNetwork is a sanitized network definition inside compose.json.
type ComposeNetwork struct {
	Driver   string            `json:"driver,omitempty"`
	Internal bool              `json:"internal,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// ComposeService is a sanitized service definition inside compose.json.
type ComposeService struct {
	Image          string            `json:"image"`
	Restart        string            `json:"restart,omitempty"`
	LifecycleScope string            `json:"lifecycle_scope,omitempty"` // "shared" | "per_user" (when execution_mode == "hybrid")
	Command        any               `json:"command,omitempty"`
	Entrypoint     any               `json:"entrypoint,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	DependsOn   any               `json:"depends_on,omitempty"`
	Healthcheck map[string]any    `json:"healthcheck,omitempty"`
	Volumes     []string          `json:"volumes,omitempty"`
	Ports       []string          `json:"ports,omitempty"`
	Networks    []string          `json:"networks,omitempty"`
	Privileged  bool              `json:"privileged,omitempty"`
	NetworkMode string            `json:"network_mode,omitempty"`
	Pid         string            `json:"pid,omitempty"`
	CapAdd      []string          `json:"cap_add,omitempty"`
}

// ComposeDefinition is the canonical compose.json structure.
type ComposeDefinition struct {
	Services map[string]ComposeService `json:"services"`
	Networks map[string]ComposeNetwork `json:"networks,omitempty"`
}

// AppIconAsset stores validated icon bytes and MIME type for package or window icons.
type AppIconAsset struct {
	Data      []byte `json:"data"`
	MediaType string `json:"media_type"`
}

// ParsedPackage holds validated contents extracted from a .puqapp archive.
type ParsedPackage struct {
	Manifest      AppManifest
	Compose       ComposeDefinition
	Locales       map[string]map[string]string
	IconData      []byte
	IconMediaType string
	Icons         map[string]AppIconAsset
	Screenshots   []AppIconAsset
	EULAText      string
}

var allowedPermissions = map[string]bool{
	"notifications.send": true,
	"desktop.tray":       true,
	"desktop.widget":     true,
	"scheduler.manage":   true,
	"backup.provider":    true,
	"instances.manage":   true,
	"users.read":         true,
	"shares.read":        true,
	"shares.picker":      true,
	"nas.storage.read":   true,
	"hardware.display":   true,
}

var allowedCategories = map[string]bool{
	"Backup":          true,
	"Business":        true,
	"Developer Tools": true,
	"Gaming":          true,
	"Management":      true,
	"Multimedia":      true,
	"Networking":      true,
	"Productivity":    true,
	"Security":        true,
	"Utilities":       true,
}

// ParsePackageArchive extracts and validates a .puqapp (.tar.gz) archive in memory.
func ParsePackageArchive(archiveBytes []byte) (*ParsedPackage, error) {
	const maxArchiveFiles = 256
	const maxFileBytes = 4 << 20

	gz, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return nil, fmt.Errorf("invalid .puqapp gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(io.LimitReader(gz, 32<<20))
	files := make(map[string][]byte)
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("corrupt .puqapp tar archive: %w", err)
		}
		count++
		if count > maxArchiveFiles {
			return nil, errors.New(".puqapp archive exceeds maximum entry count")
		}
		cleanName := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if cleanName == "." || cleanName == "" || strings.HasPrefix(cleanName, "/") || strings.HasPrefix(cleanName, "..") || strings.Contains(cleanName, "/../") {
			return nil, fmt.Errorf("unsafe path %q in .puqapp archive", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return nil, fmt.Errorf("symlinks are forbidden in .puqapp archive (%s)", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size > maxFileBytes {
			return nil, fmt.Errorf("file %s exceeds 4 MiB limit", cleanName)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxFileBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", cleanName, err)
		}
		if len(data) > maxFileBytes {
			return nil, fmt.Errorf("file %s exceeds 4 MiB limit", cleanName)
		}
		files[cleanName] = data
	}

	manifestRaw, ok := files["puq-app.json"]
	if !ok {
		return nil, errors.New("puq-app.json is missing from .puqapp archive")
	}
	composeRaw, ok := files["compose.json"]
	if !ok {
		return nil, errors.New("compose.json is missing from .puqapp archive")
	}

	var m AppManifest
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		return nil, fmt.Errorf("invalid puq-app.json: %w", err)
	}
	var c ComposeDefinition
	if err := json.Unmarshal(composeRaw, &c); err != nil {
		return nil, fmt.Errorf("invalid compose.json: %w", err)
	}

	if err := ValidateManifestAndCompose(&m, &c); err != nil {
		return nil, err
	}

	locales := make(map[string]map[string]string)
	for name, raw := range files {
		if strings.HasPrefix(name, "locales/") && strings.HasSuffix(name, ".json") {
			lang := strings.TrimSuffix(strings.TrimPrefix(name, "locales/"), ".json")
			var dict map[string]string
			if err := json.Unmarshal(raw, &dict); err != nil {
				return nil, fmt.Errorf("invalid locale file %s: %w", name, err)
			}
			locales[lang] = dict
		}
	}

	iconData, iconType, err := extractAndValidatePackageIcon(files, m.Icon)
	if err != nil {
		return nil, err
	}
	icons := make(map[string]AppIconAsset)
	if len(iconData) > 0 {
		icons["package"] = AppIconAsset{Data: iconData, MediaType: iconType}
	}
	for _, w := range m.Windows {
		if strings.TrimSpace(w.Icon) == "" {
			continue
		}
		wData, wType, wErr := extractAndValidateIconPath(files, w.Icon)
		if wErr != nil {
			return nil, fmt.Errorf("window %q icon: %w", w.ID, wErr)
		}
		if len(wData) > 0 {
			icons["window:"+w.ID] = AppIconAsset{Data: wData, MediaType: wType}
		}
	}
	if m.Tray != nil && m.Tray.Enabled {
		if strings.TrimSpace(m.Tray.Icon) != "" {
			tData, tType, tErr := extractAndValidateIconPath(files, m.Tray.Icon)
			if tErr != nil {
				return nil, fmt.Errorf("tray icon: %w", tErr)
			}
			if len(tData) > 0 {
				icons["tray:default"] = AppIconAsset{Data: tData, MediaType: tType}
			}
		}
		for k, rel := range m.Tray.Icons {
			if strings.TrimSpace(rel) == "" {
				continue
			}
			tData, tType, tErr := extractAndValidateIconPath(files, rel)
			if tErr != nil {
				return nil, fmt.Errorf("tray icon %q: %w", k, tErr)
			}
			if len(tData) > 0 {
				icons["tray:"+k] = AppIconAsset{Data: tData, MediaType: tType}
			}
		}
	}

	var screenshots []AppIconAsset
	for _, rel := range m.Screenshots {
		trimmed := strings.TrimSpace(rel)
		if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "https://") {
			continue
		}
		sData, sType, sErr := extractAndValidateScreenshotPath(files, trimmed)
		if sErr != nil {
			return nil, fmt.Errorf("screenshot %q: %w", trimmed, sErr)
		}
		if len(sData) > 0 {
			screenshots = append(screenshots, AppIconAsset{Data: sData, MediaType: sType})
		}
	}

	pkg := &ParsedPackage{
		Manifest:      m,
		Compose:       c,
		Locales:       locales,
		IconData:      iconData,
		IconMediaType: iconType,
		Icons:         icons,
		Screenshots:   screenshots,
	}
	if m.License != nil && m.License.EULAFile != "" {
		eulaName := path.Clean(strings.TrimPrefix(m.License.EULAFile, "./"))
		pkg.EULAText = string(files[eulaName])
	}
	return pkg, nil
}

// ValidateManifestAndCompose enforces schema and security invariants on puq-app.json and compose.json.
func ValidateManifestAndCompose(m *AppManifest, c *ComposeDefinition) error {
	if m.SchemaVersion != "1.0" {
		return fmt.Errorf("unsupported schema_version %q (expected \"1.0\")", m.SchemaVersion)
	}
	if !validAppIDRe.MatchString(m.ID) {
		return fmt.Errorf("invalid app id %q", m.ID)
	}
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Version) == "" || strings.TrimSpace(m.Developer) == "" {
		return errors.New("name, version, and developer are required")
	}
	if !allowedCategories[m.Category] {
		return fmt.Errorf("unsupported category %q", m.Category)
	}
	if !validServiceNameRe.MatchString(m.PrimaryService) {
		return fmt.Errorf("invalid primary_service %q", m.PrimaryService)
	}
	switch m.ExecutionMode {
	case "shared-service", "shared-personal", "per-user-instance", "hybrid":
	default:
		return fmt.Errorf("unsupported execution_mode %q", m.ExecutionMode)
	}
	if m.DockerAccess == "" {
		m.DockerAccess = docker.AccessNone
	}
	switch m.DockerAccess {
	case docker.AccessNone, docker.AccessReadOnly, docker.AccessUserScope, docker.AccessRaw:
	default:
		return fmt.Errorf("unsupported docker_access %q", m.DockerAccess)
	}
	for _, perm := range m.Permissions {
		if !allowedPermissions[perm] {
			return fmt.Errorf("unsupported permission %q", perm)
		}
	}
	seenSlots := make(map[string]bool)
	for _, slot := range m.StorageSlots {
		if !validSlotIDRe.MatchString(slot.ID) || seenSlots[slot.ID] {
			return fmt.Errorf("invalid or duplicate storage slot id %q", slot.ID)
		}
		seenSlots[slot.ID] = true
		if !strings.HasPrefix(slot.ContainerPath, "/") {
			return fmt.Errorf("storage slot %q container_path must be absolute", slot.ID)
		}
		if slot.TierHint != "flash" && slot.TierHint != "any" {
			return fmt.Errorf("storage slot %q invalid tier_hint %q", slot.ID, slot.TierHint)
		}
	}
	seenWins := make(map[string]bool)
	for i := range m.Windows {
		w := &m.Windows[i]
		if !validSlotIDRe.MatchString(w.ID) || seenWins[w.ID] {
			return fmt.Errorf("invalid or duplicate window id %q", w.ID)
		}
		seenWins[w.ID] = true
		if !strings.HasPrefix(w.Path, "/") {
			return fmt.Errorf("window %q path must start with '/'", w.ID)
		}
		if w.Role != "user" && w.Role != "admin" {
			return fmt.Errorf("window %q invalid role %q", w.ID, w.Role)
		}
		if err := normalizeAndValidateWindowSpec(w); err != nil {
			return err
		}
	}
	seenPorts := make(map[string]bool)
	for _, p := range m.Ports {
		if !validSlotIDRe.MatchString(p.ID) || seenPorts[p.ID] {
			return fmt.Errorf("invalid or duplicate port id %q", p.ID)
		}
		seenPorts[p.ID] = true
		if p.Protocol != "tcp" && p.Protocol != "udp" {
			return fmt.Errorf("port %q invalid protocol %q", p.ID, p.Protocol)
		}
		if p.ContainerPort < 1 || p.ContainerPort > 65535 || p.DefaultHostPort < 1 || p.DefaultHostPort > 65535 {
			return fmt.Errorf("port %q out of range", p.ID)
		}
	}
	for _, cf := range m.ConfigSchema {
		if !validConfigKeyRe.MatchString(cf.Key) {
			return fmt.Errorf("invalid config_schema key %q", cf.Key)
		}
	}
	if len(m.Screenshots) > 12 {
		return errors.New("screenshots cannot exceed 12 entries")
	}
	for _, sc := range m.Screenshots {
		if err := validateScreenshotRef(sc); err != nil {
			return err
		}
	}
	if m.Tray != nil && m.Tray.Enabled {
		if err := validateTraySpec(m.Tray); err != nil {
			return err
		}
	}
	if m.Integrations != nil {
		seenTasks := make(map[string]bool, len(m.Integrations.ScheduledTasks))
		for i := range m.Integrations.ScheduledTasks {
			st := &m.Integrations.ScheduledTasks[i]
			if !validSlotIDRe.MatchString(st.ID) || seenTasks[st.ID] {
				return fmt.Errorf("invalid or duplicate scheduled_task id %q", st.ID)
			}
			seenTasks[st.ID] = true
			if strings.TrimSpace(st.Name) == "" || len(strings.Fields(st.Schedule)) != 5 {
				return fmt.Errorf("scheduled_task %q requires name and 5-field cron schedule", st.ID)
			}
			pol, perr := normalizeOverlapPolicy(st.OverlapPolicy)
			if perr != nil {
				return fmt.Errorf("scheduled_task %q: %w", st.ID, perr)
			}
			st.OverlapPolicy = pol
		}
	}

	if len(c.Services) == 0 {
		return errors.New("compose.json must define at least one service")
	}
	if _, ok := c.Services[m.PrimaryService]; !ok {
		return fmt.Errorf("primary_service %q not found in compose.json", m.PrimaryService)
	}
	for svcName, svc := range c.Services {
		if !validServiceNameRe.MatchString(svcName) {
			return fmt.Errorf("invalid compose service name %q", svcName)
		}
		if strings.TrimSpace(svc.Image) == "" {
			return fmt.Errorf("service %q must specify an image", svcName)
		}
		if svc.Privileged {
			return fmt.Errorf("service %q cannot declare privileged=true", svcName)
		}
		if svc.NetworkMode != "" || svc.Pid != "" {
			return fmt.Errorf("service %q cannot declare network_mode or pid", svcName)
		}
		if len(svc.Ports) > 0 {
			return fmt.Errorf("service %q cannot declare raw compose ports; use puq-app.json ports[]", svcName)
		}
		for _, v := range svc.Volumes {
			if strings.HasPrefix(strings.TrimSpace(v), "/") {
				return fmt.Errorf("service %q cannot declare raw host bind mount %q", svcName, v)
			}
		}
	}
	return nil
}

func validateTraySpec(t *TraySpec) error {
	if t == nil || !t.Enabled {
		return nil
	}
	if strings.TrimSpace(t.Icon) == "" {
		return errors.New("tray.icon is required when tray.enabled is true")
	}
	if err := validateSafeRelAssetPath("tray.icon", t.Icon); err != nil {
		return err
	}
	for k, rel := range t.Icons {
		if !validSlotIDRe.MatchString(k) {
			return fmt.Errorf("invalid tray.icons key %q", k)
		}
		if err := validateSafeRelAssetPath("tray.icons."+k, rel); err != nil {
			return err
		}
	}
	for field, ep := range map[string]string{
		"tray.status_endpoint": t.StatusEndpoint,
		"tray.action_endpoint": t.ActionEndpoint,
		"tray.popover_url":     t.PopoverURL,
	} {
		if strings.TrimSpace(ep) == "" {
			continue
		}
		if !strings.HasPrefix(ep, "/") || strings.Contains(ep, "..") || strings.Contains(ep, "://") {
			return fmt.Errorf("%s must be a clean internal path starting with '/'", field)
		}
	}
	return nil
}

func validateSafeRelAssetPath(field, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "..") || strings.Contains(trimmed, "://") {
		return fmt.Errorf("%s must be a relative path inside the package", field)
	}
	return nil
}

// NormalizeManifestWindows ensures defaults are populated on persisted or newly parsed WindowSpec entries.
func NormalizeManifestWindows(m *AppManifest) {
	if m == nil {
		return
	}
	for i := range m.Windows {
		_ = normalizeAndValidateWindowSpec(&m.Windows[i])
	}
}

func normalizeAndValidateWindowSpec(w *WindowSpec) error {
	if w.MainMenu == nil {
		t := true
		w.MainMenu = &t
	}
	switch w.OpenMode {
	case "":
		w.OpenMode = "both"
	case "window", "new_tab", "both":
	default:
		return fmt.Errorf("window %q invalid open_mode %q", w.ID, w.OpenMode)
	}
	switch w.DefaultOpenMode {
	case "", "window", "new_tab":
	default:
		return fmt.Errorf("window %q invalid default_open_mode %q", w.ID, w.DefaultOpenMode)
	}
	switch w.OpenMode {
	case "window":
		w.DefaultOpenMode = "window"
	case "new_tab":
		w.DefaultOpenMode = "new_tab"
	case "both":
		if w.DefaultOpenMode == "" {
			w.DefaultOpenMode = "window"
		}
	}
	return nil
}

func extractAndValidateIconPath(files map[string][]byte, relPath string) ([]byte, string, error) {
	const maxIconBytes = 256 << 10
	cleaned := path.Clean(strings.TrimPrefix(relPath, "./"))
	if cleaned == "." || cleaned == "" {
		return nil, "", nil
	}
	raw, ok := files[cleaned]
	if !ok || len(raw) == 0 {
		return nil, "", fmt.Errorf("icon %s not found in archive", cleaned)
	}
	if len(raw) > maxIconBytes {
		return nil, "", fmt.Errorf("icon %s exceeds 256 KiB limit", cleaned)
	}
	lower := strings.ToLower(cleaned)
	switch {
	case strings.HasSuffix(lower, ".svg"):
		if err := ValidateSafeSVG(raw); err != nil {
			return nil, "", fmt.Errorf("unsafe icon %s: %w", cleaned, err)
		}
		return raw, "image/svg+xml", nil
	case strings.HasSuffix(lower, ".png"):
		return raw, "image/png", nil
	default:
		return nil, "", fmt.Errorf("unsupported icon format %s (expected .svg or .png)", cleaned)
	}
}

func extractAndValidatePackageIcon(files map[string][]byte, manifestIcon string) ([]byte, string, error) {
	const maxIconBytes = 256 << 10
	candidates := []string{}
	if cleaned := path.Clean(strings.TrimPrefix(manifestIcon, "./")); cleaned != "." && cleaned != "" {
		candidates = append(candidates, cleaned)
	}
	candidates = append(candidates, "assets/icon.svg", "assets/icon.png")

	for _, cand := range candidates {
		raw, ok := files[cand]
		if !ok || len(raw) == 0 {
			continue
		}
		if len(raw) > maxIconBytes {
			return nil, "", fmt.Errorf("icon %s exceeds 256 KiB limit", cand)
		}
		lower := strings.ToLower(cand)
		switch {
		case strings.HasSuffix(lower, ".svg"):
			if err := ValidateSafeSVG(raw); err != nil {
				return nil, "", fmt.Errorf("unsafe icon %s: %w", cand, err)
			}
			return raw, "image/svg+xml", nil
		case strings.HasSuffix(lower, ".png"):
			return raw, "image/png", nil
		}
	}
	return nil, "", nil
}

var unsafeSVGPattern = regexp.MustCompile(`(?i)(<\s*script\b|javascript:|on[a-z]+\s*=|<\s*foreignobject\b)`)

// ValidateSafeSVG rejects SVG payloads containing scripts or inline event handlers.
func ValidateSafeSVG(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.Contains(strings.ToLower(trimmed), "<svg") {
		return errors.New("not a valid SVG document")
	}
	if unsafeSVGPattern.MatchString(trimmed) {
		return errors.New("SVG contains disallowed active content")
	}
	return nil
}

func validateScreenshotRef(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "..") {
		return fmt.Errorf("invalid screenshot path %q", raw)
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") {
		return fmt.Errorf("screenshot URL %q must use https://", raw)
	}
	if !strings.HasPrefix(lower, "https://") && strings.HasPrefix(trimmed, "/") {
		return fmt.Errorf("screenshot %q must be a relative path or https:// URL", raw)
	}
	extOk := strings.HasSuffix(lower, ".png") ||
		strings.HasSuffix(lower, ".svg") ||
		strings.HasSuffix(lower, ".webp") ||
		strings.HasSuffix(lower, ".jpg") ||
		strings.HasSuffix(lower, ".jpeg")
	if !extOk {
		return fmt.Errorf("unsupported screenshot format %q (expected .png, .svg, .webp, or .jpg)", raw)
	}
	return nil
}

func extractAndValidateScreenshotPath(files map[string][]byte, relPath string) ([]byte, string, error) {
	const maxScreenshotBytes = 4 << 20
	cleaned := path.Clean(strings.TrimPrefix(relPath, "./"))
	if cleaned == "." || cleaned == "" {
		return nil, "", nil
	}
	raw, ok := files[cleaned]
	if !ok || len(raw) == 0 {
		return nil, "", nil
	}
	if len(raw) > maxScreenshotBytes {
		return nil, "", fmt.Errorf("screenshot %s exceeds 4 MiB limit", cleaned)
	}
	lower := strings.ToLower(cleaned)
	switch {
	case strings.HasSuffix(lower, ".svg"):
		if err := ValidateSafeSVG(raw); err != nil {
			return nil, "", fmt.Errorf("unsafe SVG screenshot %s: %w", cleaned, err)
		}
		return raw, "image/svg+xml", nil
	case strings.HasSuffix(lower, ".png"):
		return raw, "image/png", nil
	case strings.HasSuffix(lower, ".webp"):
		return raw, "image/webp", nil
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return raw, "image/jpeg", nil
	default:
		return nil, "", fmt.Errorf("unsupported screenshot format %s", cleaned)
	}
}

// NormalizeAndValidateConfigValues validates and normalizes user-supplied config_values against ConfigSchema.
func NormalizeAndValidateConfigValues(schema []ConfigFieldSpec, input map[string]any, existing map[string]any) (map[string]any, error) {
	if len(schema) == 0 {
		return nil, nil
	}
	out := make(map[string]any, len(schema))
	for _, cf := range schema {
		label := strings.TrimSpace(cf.Label)
		if label == "" {
			label = cf.Key
		}
		val, hasInput := input[cf.Key]
		if cf.Type == "password" && hasInput {
			if s, ok := val.(string); ok && s == "********" {
				if prev, okPrev := existing[cf.Key]; okPrev {
					val = prev
				} else {
					val = nil
					hasInput = false
				}
			}
		}
		if !hasInput || val == nil {
			if prev, okPrev := existing[cf.Key]; okPrev && prev != nil {
				val = prev
			} else if cf.Default != nil {
				val = cf.Default
			}
		}

		switch cf.Type {
		case "boolean":
			if val == nil {
				out[cf.Key] = false
				continue
			}
			switch v := val.(type) {
			case bool:
				out[cf.Key] = v
			case string:
				b, err := strconv.ParseBool(strings.TrimSpace(v))
				if err != nil {
					return nil, fmt.Errorf("configuration field %q (%s) must be a boolean", label, cf.Key)
				}
				out[cf.Key] = b
			default:
				return nil, fmt.Errorf("configuration field %q (%s) must be a boolean", label, cf.Key)
			}
		case "number":
			if val == nil || strings.TrimSpace(fmt.Sprint(val)) == "" {
				if cf.Required {
					return nil, fmt.Errorf("configuration field %q (%s) is required", label, cf.Key)
				}
				continue
			}
			switch v := val.(type) {
			case int:
				out[cf.Key] = float64(v)
			case int64:
				out[cf.Key] = float64(v)
			case float64:
				out[cf.Key] = v
			case json.Number:
				f, err := v.Float64()
				if err != nil {
					return nil, fmt.Errorf("configuration field %q (%s) must be a number", label, cf.Key)
				}
				out[cf.Key] = f
			case string:
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil {
					return nil, fmt.Errorf("configuration field %q (%s) must be a number", label, cf.Key)
				}
				out[cf.Key] = f
			default:
				return nil, fmt.Errorf("configuration field %q (%s) must be a number", label, cf.Key)
			}
		case "select":
			str := ""
			if val != nil {
				str = strings.TrimSpace(fmt.Sprint(val))
			}
			if str == "" {
				if cf.Required {
					return nil, fmt.Errorf("configuration field %q (%s) is required", label, cf.Key)
				}
				out[cf.Key] = ""
				continue
			}
			if len(cf.Options) > 0 {
				allowed := false
				for _, opt := range cf.Options {
					if opt == str {
						allowed = true
						break
					}
				}
				if !allowed {
					return nil, fmt.Errorf("configuration field %q (%s) has unsupported option %q", label, cf.Key, str)
				}
			}
			out[cf.Key] = str
		default: // "string", "password"
			str := ""
			if val != nil {
				str = fmt.Sprint(val)
			}
			if cf.Required && strings.TrimSpace(str) == "" {
				return nil, fmt.Errorf("configuration field %q (%s) is required", label, cf.Key)
			}
			out[cf.Key] = str
		}
	}
	return out, nil
}

// SanitizeConfigValuesForView returns a copy of config values with non-empty password fields masked.
func SanitizeConfigValuesForView(schema []ConfigFieldSpec, values map[string]any) map[string]any {
	if len(schema) == 0 && len(values) == 0 {
		return nil
	}
	out := make(map[string]any, len(schema))
	pwKeys := make(map[string]bool)
	for _, cf := range schema {
		if cf.Type == "password" {
			pwKeys[cf.Key] = true
		}
		if values != nil {
			if v, ok := values[cf.Key]; ok && v != nil {
				if pwKeys[cf.Key] && strings.TrimSpace(fmt.Sprint(v)) != "" {
					out[cf.Key] = "********"
				} else {
					out[cf.Key] = v
				}
				continue
			}
		}
		if cf.Default != nil {
			if pwKeys[cf.Key] && strings.TrimSpace(fmt.Sprint(cf.Default)) != "" {
				out[cf.Key] = "********"
			} else {
				out[cf.Key] = cf.Default
			}
		}
	}
	return out
}
