// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

const DefaultAppsRunDir = "/run/puqnas/apps"

// RuntimePaths describes prepared host paths for one deployed app.
type RuntimePaths struct {
	BaseDir          string
	PrimaryPuqDir    string
	WorkerPuqDir     string
	AppSocket        string
	HostSocket       string
	DockerProxySock  string
	TokenFile        string
	ContextFile      string
	I18nDir          string
	CABundleFile     string
	TimezoneFile     string
	LocaltimeFile    string
	ComposeFile      string
}

// RuntimeContextPayload is written to /run/puq/context.json inside app containers.
type RuntimeContextPayload struct {
	NAS struct {
		Hostname        string `json:"hostname"`
		Version         string `json:"version"`
		DefaultLanguage string `json:"default_language"`
		DefaultTheme    string `json:"default_theme"`
		DateFormat      string `json:"date_format"`
		TimeFormat      string `json:"time_format"`
		Timezone        string `json:"timezone"`
	} `json:"nas"`
	App struct {
		ID            string `json:"id"`
		Version       string `json:"version"`
		ExecutionMode string `json:"execution_mode"`
		BasePath      string `json:"base_path"`
	} `json:"app"`
	Network struct {
		AssignedPorts map[string]AssignedPort `json:"assigned_ports"`
	} `json:"network"`
	Storage struct {
		Slots  map[string]string `json:"slots"`
		Shares map[string]string `json:"shares"`
	} `json:"storage"`
	Hardware struct {
		GPUs        []string `json:"gpus"`
		DisplaySeat *string  `json:"display_seat"`
		USBDevices  []string `json:"usb_devices"`
	} `json:"hardware"`
}

// PrepareRuntimePaths creates isolated /run/puqnas/apps/<app_id>/ directories, CA bundle, timezone, i18n, and token.
func PrepareRuntimePaths(runBaseDir, appID, appToken string, caPEMs []string, tzName string, appLocales map[string]map[string]string) (RuntimePaths, error) {
	if runBaseDir == "" {
		runBaseDir = DefaultAppsRunDir
	}
	base := filepath.Join(runBaseDir, appID)
	primaryDir := filepath.Join(base, "primary-puq")
	workerDir := filepath.Join(base, "worker-puq")
	i18nPrimary := filepath.Join(primaryDir, "i18n")
	i18nWorker := filepath.Join(workerDir, "i18n")

	for _, d := range []struct {
		path string
		perm os.FileMode
	}{
		{runBaseDir, 0o711},
		{base, 0o700},
		{primaryDir, 0o755},
		{workerDir, 0o755},
		{i18nPrimary, 0o755},
		{i18nWorker, 0o755},
	} {
		if err := os.MkdirAll(d.path, d.perm); err != nil {
			return RuntimePaths{}, err
		}
		_ = os.Chmod(d.path, d.perm)
	}

	// Token file (0400 in primary-puq only)
	tokPath := filepath.Join(primaryDir, "app.token")
	_ = os.Chmod(tokPath, 0o600)
	if err := writeFileAtomic(tokPath, []byte(appToken+"\n"), 0o400); err != nil {
		return RuntimePaths{}, err
	}

	// Combined CA bundle (system CAs + PUQ-NAS Local CA / WebUI cert)
	caBundlePath := filepath.Join(base, "ca-certificates.crt")
	var caBuf bytes.Buffer
	if sysCA, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt"); err == nil {
		caBuf.Write(sysCA)
		if !bytes.HasSuffix(sysCA, []byte("\n")) {
			caBuf.WriteByte('\n')
		}
	}
	for _, pemStr := range caPEMs {
		pemStr = strings.TrimSpace(pemStr)
		if pemStr != "" {
			caBuf.WriteString(pemStr)
			caBuf.WriteByte('\n')
		}
	}
	if caBuf.Len() == 0 {
		caBuf.WriteString("# empty CA bundle\n")
	}
	if err := writeFileAtomic(caBundlePath, caBuf.Bytes(), 0o644); err != nil {
		return RuntimePaths{}, err
	}

	// Timezone & localtime
	if strings.TrimSpace(tzName) == "" {
		tzName = "UTC"
	}
	tzFile := filepath.Join(base, "timezone")
	if err := writeFileAtomic(tzFile, []byte(tzName+"\n"), 0o644); err != nil {
		return RuntimePaths{}, err
	}
	ltFile := filepath.Join(base, "localtime")
	if ltData, err := os.ReadFile("/etc/localtime"); err == nil && len(ltData) > 0 {
		_ = writeFileAtomic(ltFile, ltData, 0o644)
	} else {
		_ = writeFileAtomic(ltFile, []byte("TZif2\n"), 0o644)
	}

	// Default i18n dictionaries
	if len(appLocales) == 0 {
		appLocales = map[string]map[string]string{
			"en": {"nas.locale": "en"},
		}
	}
	if _, ok := appLocales["en"]; !ok {
		appLocales["en"] = map[string]string{"nas.locale": "en"}
	}
	for lang, dict := range appLocales {
		raw, _ := json.MarshalIndent(dict, "", "  ")
		raw = append(raw, '\n')
		_ = writeFileAtomic(filepath.Join(i18nPrimary, lang+".json"), raw, 0o644)
		_ = writeFileAtomic(filepath.Join(i18nWorker, lang+".json"), raw, 0o644)
	}

	return RuntimePaths{
		BaseDir:         base,
		PrimaryPuqDir:   primaryDir,
		WorkerPuqDir:    workerDir,
		AppSocket:       filepath.Join(primaryDir, "app.sock"),
		HostSocket:      filepath.Join(primaryDir, "host.sock"),
		DockerProxySock: filepath.Join(base, "docker.sock"),
		TokenFile:       tokPath,
		ContextFile:     filepath.Join(primaryDir, "context.json"),
		I18nDir:         i18nPrimary,
		CABundleFile:    caBundlePath,
		TimezoneFile:    tzFile,
		LocaltimeFile:   ltFile,
		ComposeFile:     filepath.Join(base, "compose.generated.json"),
	}, nil
}

// WriteContextJSON atomically updates context.json in both primary-puq and worker-puq.
func WriteContextJSON(paths RuntimePaths, payload RuntimeContextPayload) error {
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(filepath.Join(paths.PrimaryPuqDir, "context.json"), raw, 0o644); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(paths.WorkerPuqDir, "context.json"), raw, 0o644); err != nil {
		return err
	}
	return nil
}

// BuildRuntimeContext constructs a RuntimeContextPayload from NAS state and app record.
func BuildRuntimeContext(hostname, nasVersion string, reg runtime.RegionalOptions, app *InstalledApp) RuntimeContextPayload {
	var ctx RuntimeContextPayload
	ctx.NAS.Hostname = hostname
	if ctx.NAS.Hostname == "" {
		ctx.NAS.Hostname = "puq-nas"
	}
	ctx.NAS.Version = nasVersion
	ctx.NAS.DefaultLanguage = normalizeLang(reg.DisplayLanguage)
	ctx.NAS.DefaultTheme = "light"
	ctx.NAS.DateFormat = reg.DateFormat
	if ctx.NAS.DateFormat == "" {
		ctx.NAS.DateFormat = "YYYY-MM-DD"
	}
	ctx.NAS.TimeFormat = reg.TimeFormat
	if ctx.NAS.TimeFormat == "" {
		ctx.NAS.TimeFormat = "24h"
	}
	ctx.NAS.Timezone = reg.Timezone
	if ctx.NAS.Timezone == "" {
		ctx.NAS.Timezone = "UTC"
	}

	ctx.App.ID = app.ID
	ctx.App.Version = app.Version
	ctx.App.ExecutionMode = app.Manifest.ExecutionMode
	ctx.App.BasePath = "/app/" + app.ID

	ctx.Network.AssignedPorts = make(map[string]AssignedPort, len(app.AssignedPorts))
	for id, p := range app.AssignedPorts {
		ctx.Network.AssignedPorts[id] = p
	}
	ctx.Storage.Slots = make(map[string]string, len(app.Manifest.StorageSlots))
	for _, sl := range app.Manifest.StorageSlots {
		ctx.Storage.Slots[sl.ID] = sl.ContainerPath
	}
	ctx.Storage.Shares = make(map[string]string)
	if len(app.AssignedGPUs) > 0 {
		ctx.Hardware.GPUs = append([]string(nil), app.AssignedGPUs...)
	} else {
		ctx.Hardware.GPUs = []string{}
	}
	ctx.Hardware.USBDevices = []string{}
	return ctx
}

func normalizeLang(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	switch l {
	case "", "browser", "system", "auto", "english":
		return "en"
	default:
		return l
	}
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		_ = os.RemoveAll(path)
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
