// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/drivers"
)

var validCDIDeviceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}/[a-z0-9][a-z0-9._-]{0,62}=[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// ValidateAndNormalizeCDIDevices validates a list of Docker CDI device IDs (e.g. "nvidia.com/gpu=0", "intel.com/gpu=all")
// and rejects raw /dev/* host paths so containers can only request mediated CDI GPU targets.
func ValidateAndNormalizeCDIDevices(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if !validCDIDeviceRe.MatchString(s) {
			return nil, fmt.Errorf("invalid CDI GPU device identifier %q (expected vendor/class=id such as nvidia.com/gpu=0)", s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

func resolveActiveCDIDevices(requested []string, cdiDir string) []string {
	if len(requested) == 0 {
		return nil
	}
	specs := drivers.ListCDISpecs(cdiDir)
	published := make(map[string]bool)
	for _, sp := range specs {
		for _, dn := range sp.DeviceNames {
			published[dn] = true
		}
	}
	var active []string
	for _, req := range requested {
		if published[req] {
			active = append(active, req)
		}
	}
	return active
}

// RenderComposeJSON generates the hardened compose.generated.json for docker compose v2.
func RenderComposeJSON(app *InstalledApp, paths RuntimePaths, slotHostPaths map[string]string, tzName string) ([]byte, error) {
	return RenderComposeJSONForInstance(app, paths, slotHostPaths, tzName, "")
}

// RenderComposeJSONForInstance generates compose.generated.json, scoped to instanceUser when non-empty.
func RenderComposeJSONForInstance(app *InstalledApp, paths RuntimePaths, slotHostPaths map[string]string, tzName, instanceUser string) ([]byte, error) {
	return RenderComposeJSONWithExtraBinds(app, paths, slotHostPaths, tzName, instanceUser, nil)
}

// RenderComposeJSONWithExtraBinds generates compose.generated.json with optional extra host bind mounts.
func RenderComposeJSONWithExtraBinds(app *InstalledApp, paths RuntimePaths, slotHostPaths map[string]string, tzName, instanceUser string, extraBinds []string) ([]byte, error) {
	netName := "puqapp-" + app.ID
	if instanceUser != "" {
		netName = netName + "-u-" + sanitizeUserSlug(instanceUser)
	}
	activeCDIGPUs := resolveActiveCDIDevices(app.AssignedGPUs, drivers.DefaultCDIDir)
	declaredNets := make(map[string]map[string]any)
	netKeyMap := make(map[string]string)
	if len(app.Compose.Networks) > 0 {
		for k, netSpec := range app.Compose.Networks {
			cleanKey := strings.TrimSpace(k)
			if cleanKey == "" {
				continue
			}
			fullNet := netName + "-" + cleanKey
			netKeyMap[cleanKey] = fullNet
			drv := strings.TrimSpace(netSpec.Driver)
			if drv == "" {
				drv = "bridge"
			}
			netObj := map[string]any{
				"driver": drv,
				"labels": map[string]string{
					"puqnas.scope":  "app",
					"puqnas.app_id": app.ID,
				},
			}
			if netSpec.Internal {
				netObj["internal"] = true
			}
			declaredNets[fullNet] = netObj
		}
	}
	if len(declaredNets) == 0 {
		declaredNets[netName] = map[string]any{
			"driver": "bridge",
			"labels": map[string]string{
				"puqnas.scope":  "app",
				"puqnas.app_id": app.ID,
			},
		}
	}
	servicesOut := make(map[string]any, len(app.Compose.Services))

	for svcName, svc := range app.Compose.Services {
		isPrimary := svcName == app.Manifest.PrimaryService
		role := "worker"
		if isPrimary {
			role = "primary"
		}

		labels := make(map[string]string, len(svc.Labels)+4)
		for k, v := range svc.Labels {
			labels[k] = v
		}
		labels["puqnas.scope"] = "app"
		labels["puqnas.app_id"] = app.ID
		labels["puqnas.role"] = role
		if instanceUser != "" {
			labels["puqnas.instance_user"] = instanceUser
		}

		env := make(map[string]string, len(svc.Environment)+10)
		for k, v := range svc.Environment {
			env[k] = v
		}
		for _, cf := range app.Manifest.ConfigSchema {
			if val, ok := app.ConfigValues[cf.Key]; ok && val != nil {
				env[cf.Key] = fmt.Sprint(val)
			} else if cf.Default != nil {
				env[cf.Key] = fmt.Sprint(cf.Default)
			}
		}
		env["TZ"] = tzName
		env["PUQ_CONTEXT_FILE"] = "/run/puq/context.json"
		if len(activeCDIGPUs) > 0 {
			env["PUQ_ASSIGNED_GPUS"] = strings.Join(activeCDIGPUs, ",")
		}

		volumes := []string{
			paths.LocaltimeFile + ":/etc/localtime:ro",
			paths.TimezoneFile + ":/etc/timezone:ro",
			paths.CABundleFile + ":/etc/ssl/certs/ca-certificates.crt:ro",
		}
		if isPrimary {
			env["PUQ_APP_ID"] = app.ID
			env["PUQ_APP_VERSION"] = app.Version
			env["PUQ_INSTANCE_MODE"] = app.Manifest.ExecutionMode
			env["PUQ_BASE_PATH"] = "/app/" + app.ID
			env["PUQ_APP_SOCKET"] = "/run/puq/app.sock"
			env["PUQ_HOST_SOCKET"] = "/run/puq/host.sock"
			env["PUQ_APP_TOKEN_FILE"] = "/run/puq/app.token"
			if instanceUser != "" {
				env["PUQ_INSTANCE_USER"] = instanceUser
			}
			volumes = append(volumes, paths.PrimaryPuqDir+":/run/puq")
			if app.Manifest.DockerAccess != "" && app.Manifest.DockerAccess != docker.AccessNone {
				volumes = append(volumes, paths.DockerProxySock+":/var/run/docker.sock")
			}
		} else {
			volumes = append(volumes, paths.WorkerPuqDir+":/run/puq:ro")
		}

		var firstSlotHostPath string
		for _, sl := range app.Manifest.StorageSlots {
			hostPath, ok := slotHostPaths[sl.ID]
			if !ok || hostPath == "" {
				continue
			}
			if firstSlotHostPath == "" {
				firstSlotHostPath = hostPath
			}
			_ = os.MkdirAll(hostPath, 0o755)
			volumes = append(volumes, hostPath+":"+sl.ContainerPath)
			env["PUQ_SLOT_HOST_"+strings.ToUpper(sl.ID)] = hostPath
		}
		useDiskTmp := false
		if firstSlotHostPath != "" {
			appRoot := filepath.Dir(filepath.Dir(firstSlotHostPath))
			tmpHostDir := filepath.Join(appRoot, "tmp")
			if mkErr := os.MkdirAll(tmpHostDir, 0o755); mkErr == nil {
				_ = os.Chmod(tmpHostDir, 0o1777)
				volumes = append(volumes, tmpHostDir+":/tmp:rw")
				useDiskTmp = true
			}
		}
		if isPrimary && len(extraBinds) > 0 {
			volumes = append(volumes, extraBinds...)
		}
		if app.Manifest.FolderAccess != nil && len(app.SharedFolderMounts) > 0 {
			for _, sf := range app.Manifest.FolderAccess.SharedFolders {
				hostPath, ok := app.SharedFolderMounts[sf.ID]
				if !ok || strings.TrimSpace(hostPath) == "" {
					continue
				}
				cleanHost := filepath.Clean(hostPath)
				if !strings.HasPrefix(cleanHost, "/mnt/volumes/") {
					continue
				}
				mode := "ro"
				if strings.EqualFold(strings.TrimSpace(sf.Mode), "rw") {
					mode = "rw"
				}
				volumes = append(volumes, cleanHost+":"+sf.ContainerPath+":"+mode)
			}
		}

		var ports []string
		if isPrimary {
			for _, ap := range app.AssignedPorts {
				ports = append(ports, fmt.Sprintf("%d:%d/%s", ap.HostPort, ap.ContainerPort, ap.Protocol))
			}
		}

		svcNets := make([]string, 0, len(declaredNets))
		if len(svc.Networks) > 0 && len(netKeyMap) > 0 {
			for _, nk := range svc.Networks {
				if mapped, ok := netKeyMap[nk]; ok {
					svcNets = append(svcNets, mapped)
				}
			}
		}
		if len(svcNets) == 0 {
			for fullNet := range declaredNets {
				svcNets = append(svcNets, fullNet)
			}
			sort.Strings(svcNets)
		}

		svcMap := map[string]any{
			"image":        svc.Image,
			"restart":      "unless-stopped",
			"labels":       labels,
			"environment":  env,
			"volumes":      volumes,
			"networks":     svcNets,
			"security_opt": []string{"no-new-privileges:true"},
			"pids_limit":   512,
			"cap_drop":     []string{"ALL"},
			"cap_add":      []string{"CHOWN", "SETUID", "SETGID", "DAC_OVERRIDE", "FOWNER", "NET_BIND_SERVICE"},
		}
		if !useDiskTmp {
			svcMap["tmpfs"] = []string{"/tmp:rw,noexec,nosuid,size=128m"}
		}
		if svc.Restart != "" {
			svcMap["restart"] = svc.Restart
		}
		if svc.Command != nil {
			svcMap["command"] = svc.Command
		}
		if svc.Entrypoint != nil {
			svcMap["entrypoint"] = svc.Entrypoint
		}
		if svc.DependsOn != nil {
			svcMap["depends_on"] = svc.DependsOn
		}
		if svc.Healthcheck != nil {
			svcMap["healthcheck"] = svc.Healthcheck
		}
		if len(ports) > 0 {
			svcMap["ports"] = ports
		}
		if len(activeCDIGPUs) > 0 {
			svcMap["deploy"] = map[string]any{
				"resources": map[string]any{
					"reservations": map[string]any{
						"devices": []map[string]any{
							{
								"driver":       "cdi",
								"device_ids":   activeCDIGPUs,
								"capabilities": []string{"gpu"},
							},
						},
					},
				},
			}
		}
		servicesOut[svcName] = svcMap
	}

	composeObj := map[string]any{
		"services": servicesOut,
		"networks": declaredNets,
	}
	raw, err := json.MarshalIndent(composeObj, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(paths.ComposeFile), 0o755); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(paths.ComposeFile, raw, 0o600); err != nil {
		return nil, err
	}
	return raw, nil
}
