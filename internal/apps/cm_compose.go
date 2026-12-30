// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RenderVisualToComposeYAML renders a CMVisualModel into a clean standard compose.yaml file.
// Service names are normalized to <project>_<service> and all service references are rewritten.
func RenderVisualToComposeYAML(projectName string, model CMVisualModel) string {
	var b strings.Builder
	pname := strings.TrimSpace(model.Name)
	if pname == "" {
		pname = sanitizeCMName(projectName)
	}
	pname = sanitizeCMName(pname)
	if normalized, _, err := NormalizeVisualModelServiceNames(pname, model); err == nil {
		model = normalized
	}
	if pname != "" {
		b.WriteString(fmt.Sprintf("name: %s\n", yamlQuoteIfNeeded(composeProjectName(pname))))
	}
	b.WriteString("services:\n")

	for _, svc := range model.Services {
		svcName := sanitizeCMName(svc.Name)
		if svcName == "" {
			svcName = NormalizeComposeServiceName(pname, "app")
		}
		b.WriteString(fmt.Sprintf("  %s:\n", svcName))
		b.WriteString(fmt.Sprintf("    image: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.Image))))
		if strings.TrimSpace(svc.ContainerName) != "" {
			b.WriteString(fmt.Sprintf("    container_name: %s\n", yamlQuoteIfNeeded(NormalizeComposeServiceName(pname, strings.TrimSpace(svc.ContainerName)))))
		}
		if strings.TrimSpace(svc.Restart) != "" {
			b.WriteString(fmt.Sprintf("    restart: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.Restart))))
		}
		if strings.TrimSpace(svc.User) != "" {
			b.WriteString(fmt.Sprintf("    user: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.User))))
		}
		if strings.TrimSpace(svc.Entrypoint) != "" {
			b.WriteString(fmt.Sprintf("    entrypoint: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.Entrypoint))))
		}
		if strings.TrimSpace(svc.Command) != "" {
			b.WriteString(fmt.Sprintf("    command: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.Command))))
		}

		// Ports
		if len(svc.Ports) > 0 {
			b.WriteString("    ports:\n")
			for _, p := range svc.Ports {
				if strings.TrimSpace(p.ContainerPort) == "" {
					continue
				}
				proto := strings.ToLower(strings.TrimSpace(p.Protocol))
				if proto == "" {
					proto = "tcp"
				}
				spec := ""
				if strings.TrimSpace(p.HostIP) != "" && strings.TrimSpace(p.HostPort) != "" {
					spec = fmt.Sprintf("%s:%s:%s/%s", strings.TrimSpace(p.HostIP), strings.TrimSpace(p.HostPort), strings.TrimSpace(p.ContainerPort), proto)
				} else if strings.TrimSpace(p.HostPort) != "" {
					spec = fmt.Sprintf("%s:%s/%s", strings.TrimSpace(p.HostPort), strings.TrimSpace(p.ContainerPort), proto)
				} else {
					spec = fmt.Sprintf("%s/%s", strings.TrimSpace(p.ContainerPort), proto)
				}
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(spec)))
			}
		}

		// Volumes + optional host timezone
		var mounts []CMVisualMount
		mounts = append(mounts, svc.Volumes...)
		if svc.MountTimezone {
			hasLocaltime := false
			hasZoneinfo := false
			for _, m := range mounts {
				if m.Target == "/etc/localtime" {
					hasLocaltime = true
				}
				if m.Target == "/usr/share/zoneinfo" {
					hasZoneinfo = true
				}
			}
			if !hasLocaltime {
				mounts = append(mounts, CMVisualMount{Source: "/etc/localtime", Target: "/etc/localtime", ReadOnly: true, Type: "bind"})
			}
			if !hasZoneinfo {
				mounts = append(mounts, CMVisualMount{Source: "/usr/share/zoneinfo", Target: "/usr/share/zoneinfo", ReadOnly: true, Type: "bind"})
			}
		}
		if len(mounts) > 0 {
			b.WriteString("    volumes:\n")
			for _, m := range mounts {
				if strings.TrimSpace(m.Source) == "" || strings.TrimSpace(m.Target) == "" {
					continue
				}
				mode := "rw"
				if m.ReadOnly {
					mode = "ro"
				}
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(fmt.Sprintf("%s:%s:%s", m.Source, m.Target, mode))))
			}
		}

		// Environment
		if len(svc.Environment) > 0 {
			b.WriteString("    environment:\n")
			keys := sortedMapKeys(svc.Environment)
			for _, k := range keys {
				b.WriteString(fmt.Sprintf("      %s: %s\n", yamlQuoteIfNeeded(k), yamlQuoteIfNeeded(svc.Environment[k])))
			}
		}

		// Labels (always enforce puqnas.scope=user + puqnas.project=<pname>)
		labels := make(map[string]string, len(svc.Labels)+2)
		for k, v := range svc.Labels {
			labels[k] = v
		}
		labels["puqnas.scope"] = "user"
		if pname != "" {
			labels["puqnas.project"] = pname
		}
		if svc.ServiceUUID != "" {
			labels["io.puqnas.service.uuid"] = svc.ServiceUUID
		}
		for _, mnt := range svc.Volumes {
			if mnt.StorageID != "" {
				labels["io.puqnas.storage.id"] = mnt.StorageID
			}
			if mnt.VolumeUUID != "" {
				labels["io.puqnas.volume.uuid"] = mnt.VolumeUUID
			}
		}
		b.WriteString("    labels:\n")
		for _, k := range sortedMapKeys(labels) {
			b.WriteString(fmt.Sprintf("      %s: %s\n", yamlQuoteIfNeeded(k), yamlQuoteIfNeeded(labels[k])))
		}

		// DependsOn
		if len(svc.DependsOn) > 0 {
			b.WriteString("    depends_on:\n")
			for _, d := range svc.DependsOn {
				if strings.TrimSpace(d.Service) == "" {
					continue
				}
				cond := strings.TrimSpace(d.Condition)
				if cond == "" {
					cond = "service_started"
				}
				b.WriteString(fmt.Sprintf("      %s:\n        condition: %s\n", d.Service, cond))
			}
		}

		// Networks
		if strings.TrimSpace(svc.NetworkMode) != "" {
			b.WriteString(fmt.Sprintf("    network_mode: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.NetworkMode))))
		} else if len(svc.Networks) > 0 {
			b.WriteString("    networks:\n")
			for _, n := range svc.Networks {
				if strings.TrimSpace(n) != "" {
					b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(strings.TrimSpace(n))))
				}
			}
		}

		// Healthcheck
		if svc.Healthcheck != nil {
			if svc.Healthcheck.Disable {
				b.WriteString("    healthcheck:\n      disable: true\n")
			} else if strings.TrimSpace(svc.Healthcheck.Test) != "" {
				b.WriteString("    healthcheck:\n")
				b.WriteString(fmt.Sprintf("      test: [\"CMD-SHELL\", %s]\n", jsonQuote(svc.Healthcheck.Test)))
				if svc.Healthcheck.Interval != "" {
					b.WriteString(fmt.Sprintf("      interval: %s\n", yamlQuoteIfNeeded(svc.Healthcheck.Interval)))
				}
				if svc.Healthcheck.Timeout != "" {
					b.WriteString(fmt.Sprintf("      timeout: %s\n", yamlQuoteIfNeeded(svc.Healthcheck.Timeout)))
				}
				if svc.Healthcheck.Retries > 0 {
					b.WriteString(fmt.Sprintf("      retries: %d\n", svc.Healthcheck.Retries))
				}
				if svc.Healthcheck.StartPeriod != "" {
					b.WriteString(fmt.Sprintf("      start_period: %s\n", yamlQuoteIfNeeded(svc.Healthcheck.StartPeriod)))
				}
				if svc.Healthcheck.StartInterval != "" {
					b.WriteString(fmt.Sprintf("      start_interval: %s\n", yamlQuoteIfNeeded(svc.Healthcheck.StartInterval)))
				}
			}
		}

		// Devices & GPUs
		devices := append([]string{}, svc.Devices...)
		groupAdd := append([]string{}, svc.GroupAdd...)
		var nvidiaIDs []string
		nvidiaAll := false
		for _, gid := range svc.GPUIDs {
			switch {
			case gid == "nvidia.com/gpu=all":
				nvidiaAll = true
			case strings.HasPrefix(gid, "nvidia.com/gpu="):
				nvidiaIDs = append(nvidiaIDs, strings.TrimPrefix(gid, "nvidia.com/gpu="))
			case strings.HasPrefix(gid, "/dev/"):
				devices = append(devices, gid+":"+gid+":rwm")
				groupAdd = append(groupAdd, "render", "video")
			}
		}
		if len(devices) > 0 {
			b.WriteString("    devices:\n")
			for _, dev := range dedupeKeepOrder(devices) {
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(dev)))
			}
		}
		if len(groupAdd) > 0 {
			b.WriteString("    group_add:\n")
			for _, g := range dedupeKeepOrder(groupAdd) {
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(g)))
			}
		}

		// Resource Limits (Basic + Advanced)
		if svc.CPUShares > 0 {
			b.WriteString(fmt.Sprintf("    cpu_shares: %d\n", svc.CPUShares))
		}
		if strings.TrimSpace(svc.CPUSet) != "" {
			b.WriteString(fmt.Sprintf("    cpuset: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.CPUSet))))
		}
		if strings.TrimSpace(svc.MemSwapLimit) != "" {
			b.WriteString(fmt.Sprintf("    memswap_limit: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.MemSwapLimit))))
		}
		if strings.TrimSpace(svc.ShmSize) != "" {
			b.WriteString(fmt.Sprintf("    shm_size: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.ShmSize))))
		}
		if svc.PidsLimit > 0 {
			b.WriteString(fmt.Sprintf("    pids_limit: %d\n", svc.PidsLimit))
		}
		if svc.OOMKillDisable {
			b.WriteString("    oom_kill_disable: true\n")
		}
		if svc.OOMScoreAdj != 0 {
			b.WriteString(fmt.Sprintf("    oom_score_adj: %d\n", svc.OOMScoreAdj))
		}
		if svc.Privileged {
			b.WriteString("    privileged: true\n")
		}
		if svc.ReadOnlyRoot {
			b.WriteString("    read_only: true\n")
		}
		if len(svc.CapAdd) > 0 {
			b.WriteString("    cap_add:\n")
			for _, c := range svc.CapAdd {
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(c)))
			}
		}
		if len(svc.CapDrop) > 0 {
			b.WriteString("    cap_drop:\n")
			for _, c := range svc.CapDrop {
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(c)))
			}
		}
		if len(svc.SecurityOpt) > 0 {
			b.WriteString("    security_opt:\n")
			for _, s := range svc.SecurityOpt {
				b.WriteString(fmt.Sprintf("      - %s\n", yamlQuoteIfNeeded(s)))
			}
		}
		if len(svc.Sysctls) > 0 {
			b.WriteString("    sysctls:\n")
			for _, k := range sortedMapKeys(svc.Sysctls) {
				b.WriteString(fmt.Sprintf("      %s: %s\n", yamlQuoteIfNeeded(k), yamlQuoteIfNeeded(svc.Sysctls[k])))
			}
		}
		if svc.BlkioWeight > 0 || len(svc.BlkioReadBps) > 0 || len(svc.BlkioWriteBps) > 0 {
			b.WriteString("    blkio_config:\n")
			if svc.BlkioWeight > 0 {
				b.WriteString(fmt.Sprintf("      weight: %d\n", svc.BlkioWeight))
			}
			if len(svc.BlkioReadBps) > 0 {
				b.WriteString("      device_read_bps:\n")
				for _, r := range svc.BlkioReadBps {
					b.WriteString(fmt.Sprintf("        - path: %s\n          rate: %s\n", yamlQuoteIfNeeded(r.Path), yamlQuoteIfNeeded(r.Rate)))
				}
			}
			if len(svc.BlkioWriteBps) > 0 {
				b.WriteString("      device_write_bps:\n")
				for _, w := range svc.BlkioWriteBps {
					b.WriteString(fmt.Sprintf("        - path: %s\n          rate: %s\n", yamlQuoteIfNeeded(w.Path), yamlQuoteIfNeeded(w.Rate)))
				}
			}
		}
		if len(svc.Ulimits) > 0 {
			b.WriteString("    ulimits:\n")
			for _, u := range svc.Ulimits {
				if u.Name == "" {
					continue
				}
				b.WriteString(fmt.Sprintf("      %s:\n        soft: %d\n        hard: %d\n", u.Name, u.Soft, u.Hard))
			}
		}
		if svc.LogDriver != "" || svc.LogMaxSize != "" || svc.LogMaxFile != "" {
			driver := svc.LogDriver
			if driver == "" {
				driver = "json-file"
			}
			b.WriteString("    logging:\n")
			b.WriteString(fmt.Sprintf("      driver: %s\n", driver))
			if svc.LogMaxSize != "" || svc.LogMaxFile != "" {
				b.WriteString("      options:\n")
				if svc.LogMaxSize != "" {
					b.WriteString(fmt.Sprintf("        max-size: %s\n", yamlQuoteIfNeeded(svc.LogMaxSize)))
				}
				if svc.LogMaxFile != "" {
					b.WriteString(fmt.Sprintf("        max-file: %s\n", yamlQuoteIfNeeded(svc.LogMaxFile)))
				}
			}
		}

		// deploy.resources (CPUs, Memory, Reservations, NVIDIA GPUs)
		hasLimits := svc.CPULimit > 0 || strings.TrimSpace(svc.MemLimit) != ""
		hasRes := strings.TrimSpace(svc.MemReservation) != "" || nvidiaAll || len(nvidiaIDs) > 0
		if hasLimits || hasRes {
			b.WriteString("    deploy:\n      resources:\n")
			if hasLimits {
				b.WriteString("        limits:\n")
				if svc.CPULimit > 0 {
					b.WriteString(fmt.Sprintf("          cpus: %s\n", yamlQuoteIfNeeded(strconv.FormatFloat(svc.CPULimit, 'f', -1, 64))))
				}
				if strings.TrimSpace(svc.MemLimit) != "" {
					b.WriteString(fmt.Sprintf("          memory: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.MemLimit))))
				}
			}
			if hasRes {
				b.WriteString("        reservations:\n")
				if strings.TrimSpace(svc.MemReservation) != "" {
					b.WriteString(fmt.Sprintf("          memory: %s\n", yamlQuoteIfNeeded(strings.TrimSpace(svc.MemReservation))))
				}
				if nvidiaAll || len(nvidiaIDs) > 0 {
					b.WriteString("          devices:\n            - driver: cdi\n")
					if nvidiaAll {
						b.WriteString(`              device_ids: ["nvidia.com/gpu=all"]` + "\n")
					} else {
						quoted := make([]string, 0, len(nvidiaIDs))
						for _, id := range nvidiaIDs {
							quoted = append(quoted, jsonQuote("nvidia.com/gpu="+id))
						}
						b.WriteString(fmt.Sprintf("              device_ids: [%s]\n", strings.Join(quoted, ", ")))
					}
					b.WriteString("              capabilities: [gpu]\n")
				}
			}
		}
	}

	if len(model.Networks) > 0 {
		b.WriteString("networks:\n")
		for _, k := range sortedNetworkKeys(model.Networks) {
			n := model.Networks[k]
			b.WriteString(fmt.Sprintf("  %s:\n", k))
			if n.External {
				b.WriteString("    external: true\n")
				if strings.TrimSpace(n.Name) != "" {
					b.WriteString(fmt.Sprintf("    name: %s\n", yamlQuoteIfNeeded(n.Name)))
				}
			} else {
				if n.Internal {
					b.WriteString("    internal: true\n")
				}
				if strings.TrimSpace(n.Driver) != "" {
					b.WriteString(fmt.Sprintf("    driver: %s\n", yamlQuoteIfNeeded(n.Driver)))
				}
			}
		}
	}

	if len(model.Volumes) > 0 {
		b.WriteString("volumes:\n")
		for _, k := range sortedVolumeKeys(model.Volumes) {
			v := model.Volumes[k]
			if v.External {
				b.WriteString(fmt.Sprintf("  %s:\n    external: true\n", k))
			} else if strings.TrimSpace(v.Driver) != "" {
				b.WriteString(fmt.Sprintf("  %s:\n    driver: %s\n", k, yamlQuoteIfNeeded(v.Driver)))
			} else {
				b.WriteString(fmt.Sprintf("  %s: {}\n", k))
			}
		}
	}

	return b.String()
}

// ParseComposeToVisual parses a compose.yaml string via `docker compose config --format json` when available,
// falling back to a lightweight pure-Go parser for offline environments and unit tests.
func (m *Manager) ParseComposeToVisual(ctx context.Context, projectName, composeYAML, envText string) (CMVisualModel, error) {
	if m != nil && m.engine != nil && strings.TrimSpace(composeYAML) != "" {
		tmpDir, err := os.MkdirTemp("", "puqcm-parse-*")
		if err == nil {
			defer func() { _ = os.RemoveAll(tmpDir) }()
			cf := filepath.Join(tmpDir, "compose.yaml")
			_ = os.WriteFile(cf, []byte(composeYAML), 0o600)
			var ef string
			if strings.TrimSpace(envText) != "" {
				ef = filepath.Join(tmpDir, ".env")
				_ = os.WriteFile(ef, []byte(envText), 0o600)
			}
			if rawJSON, err := m.engine.ComposeConfigJSON(ctx, composeProjectName(projectName), cf, ef); err == nil {
				if model, perr := parseComposeConfigJSON(projectName, rawJSON); perr == nil {
					if normalized, _, nerr := NormalizeVisualModelServiceNames(projectName, model); nerr == nil {
						return normalized, nil
					}
					return model, nil
				}
			}
		}
	}
	model := parseComposeFallbackYAML(composeYAML)
	if normalized, _, nerr := NormalizeVisualModelServiceNames(projectName, model); nerr == nil {
		model = normalized
	}
	return model, nil
}

func parseComposeConfigJSON(projectName string, raw []byte) (CMVisualModel, error) {
	var doc struct {
		Name     string                    `json:"name"`
		Services map[string]map[string]any `json:"services"`
		Networks map[string]map[string]any `json:"networks"`
		Volumes  map[string]map[string]any `json:"volumes"`
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&doc); err != nil {
		return CMVisualModel{}, err
	}
	model := CMVisualModel{
		Name:     doc.Name,
		Networks: make(map[string]CMVisualNetwork),
		Volumes:  make(map[string]CMVisualVolume),
	}
	svcNames := make([]string, 0, len(doc.Services))
	for k := range doc.Services {
		svcNames = append(svcNames, k)
	}
	sort.Strings(svcNames)

	for _, name := range svcNames {
		s := doc.Services[name]
		vs := CMVisualService{
			Name:          name,
			Image:         asString(s["image"]),
			ContainerName: asString(s["container_name"]),
			Restart:       asString(s["restart"]),
			NetworkMode:   asString(s["network_mode"]),
			CPUSet:        asString(s["cpuset"]),
			User:          asString(s["user"]),
			Privileged:    asBool(s["privileged"]),
			ReadOnlyRoot:  asBool(s["read_only"]),
			PidsLimit:     asInt64(s["pids_limit"]),
			ShmSize:       formatComposeShmSize(s["shm_size"]),
			PidMode:       asString(s["pid"]),
			IpcMode:       asString(s["ipc"]),
			Environment:   make(map[string]string),
			Labels:        make(map[string]string),
		}
		if epSlice, ok := s["entrypoint"].([]any); ok {
			var parts []string
			for _, p := range epSlice {
				parts = append(parts, asString(p))
			}
			vs.Entrypoint = strings.Join(parts, " ")
		} else if epStr := asString(s["entrypoint"]); epStr != "" {
			vs.Entrypoint = epStr
		}
		if capAdd, ok := s["cap_add"].([]any); ok {
			for _, c := range capAdd {
				if cs := strings.TrimSpace(asString(c)); cs != "" {
					vs.CapAdd = append(vs.CapAdd, cs)
				}
			}
		}
		if capDrop, ok := s["cap_drop"].([]any); ok {
			for _, c := range capDrop {
				if cs := strings.TrimSpace(asString(c)); cs != "" {
					vs.CapDrop = append(vs.CapDrop, cs)
				}
			}
		}
		if secOpt, ok := s["security_opt"].([]any); ok {
			for _, so := range secOpt {
				if sos := strings.TrimSpace(asString(so)); sos != "" {
					vs.SecurityOpt = append(vs.SecurityOpt, sos)
				}
			}
		}
		if logMap, ok := s["logging"].(map[string]any); ok {
			vs.LogDriver = asString(logMap["driver"])
			if opts, ok := logMap["options"].(map[string]any); ok {
				vs.LogMaxSize = asString(opts["max-size"])
				vs.LogMaxFile = asString(opts["max-file"])
			}
		}
		if cmdSlice, ok := s["command"].([]any); ok {
			var parts []string
			for _, p := range cmdSlice {
				parts = append(parts, asString(p))
			}
			vs.Command = strings.Join(parts, " ")
		} else if cmdStr := asString(s["command"]); cmdStr != "" {
			vs.Command = cmdStr
		}
		if envMap, ok := s["environment"].(map[string]any); ok {
			for k, v := range envMap {
				vs.Environment[k] = asString(v)
			}
		}
		if lblMap, ok := s["labels"].(map[string]any); ok {
			for k, v := range lblMap {
				vs.Labels[k] = asString(v)
			}
			if su := strings.TrimSpace(vs.Labels["io.puqnas.service.uuid"]); su != "" {
				vs.ServiceUUID = su
			}
		}
		if ports, ok := s["ports"].([]any); ok {
			for _, p := range ports {
				if pm, ok := p.(map[string]any); ok {
					vs.Ports = append(vs.Ports, CMVisualPort{
						HostIP:        asString(pm["host_ip"]),
						HostPort:      asString(pm["published"]),
						ContainerPort: asString(pm["target"]),
						Protocol:      asString(pm["protocol"]),
					})
				}
			}
		}
		if vols, ok := s["volumes"].([]any); ok {
			for _, v := range vols {
				if vm, ok := v.(map[string]any); ok {
					m := CMVisualMount{
						Source:   asString(vm["source"]),
						Target:   asString(vm["target"]),
						ReadOnly: asBool(vm["read_only"]),
						Type:     asString(vm["type"]),
					}
					if m.Target == "/etc/localtime" || m.Target == "/usr/share/zoneinfo" {
						vs.MountTimezone = true
					}
					vs.Volumes = append(vs.Volumes, m)
				}
			}
		}
		if nets, ok := s["networks"].(map[string]any); ok {
			for n := range nets {
				vs.Networks = append(vs.Networks, n)
			}
			sort.Strings(vs.Networks)
		}
		if deps, ok := s["depends_on"].(map[string]any); ok {
			for dname, dval := range deps {
				cond := ""
				if dm, ok := dval.(map[string]any); ok {
					cond = asString(dm["condition"])
				}
				vs.DependsOn = append(vs.DependsOn, CMVisualDependsOn{Service: dname, Condition: cond})
			}
		}
		if devs, ok := s["devices"].([]any); ok {
			for _, d := range devs {
				if dm, ok := d.(map[string]any); ok {
					src := asString(dm["source"])
					tgt := asString(dm["target"])
					perms := asString(dm["permissions"])
					if perms == "" {
						perms = "rwm"
					}
					if src != "" {
						vs.Devices = append(vs.Devices, fmt.Sprintf("%s:%s:%s", src, tgt, perms))
					}
				}
			}
		}
		if hc, ok := s["healthcheck"].(map[string]any); ok && len(hc) > 0 {
			h := &CMVisualHealthcheck{}
			if asBool(hc["disable"]) {
				h.Disable = true
			}
			if testRaw, exists := hc["test"]; exists {
				h.Test = parseHealthcheckTest(testRaw)
			}
			h.Interval = formatComposeDurationValue(hc["interval"])
			h.Timeout = formatComposeDurationValue(hc["timeout"])
			h.Retries = int(asInt64(hc["retries"]))
			h.StartPeriod = formatComposeDurationValue(hc["start_period"])
			h.StartInterval = formatComposeDurationValue(hc["start_interval"])
			if h.Disable || h.Test != "" || h.Interval != "" || h.Timeout != "" || h.Retries > 0 || h.StartPeriod != "" || h.StartInterval != "" {
				vs.Healthcheck = h
			}
		}
		if dep, ok := s["deploy"].(map[string]any); ok {
			if res, ok := dep["resources"].(map[string]any); ok {
				if lim, ok := res["limits"].(map[string]any); ok {
					if c, err := strconv.ParseFloat(asString(lim["cpus"]), 64); err == nil {
						vs.CPULimit = c
					}
					vs.MemLimit = asString(lim["memory"])
				}
			}
		}
		model.Services = append(model.Services, vs)
	}

	for k, n := range doc.Networks {
		model.Networks[k] = CMVisualNetwork{
			External: asBool(n["external"]),
			Internal: asBool(n["internal"]),
			Driver:   asString(n["driver"]),
			Name:     asString(n["name"]),
		}
	}
	for k, v := range doc.Volumes {
		model.Volumes[k] = CMVisualVolume{
			External: asBool(v["external"]),
			Driver:   asString(v["driver"]),
		}
	}
	if normalized, _, err := NormalizeVisualModelServiceNames(projectName, model); err == nil {
		model = normalized
	}
	return model, nil
}

func parseHealthcheckTest(v any) string {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "NONE" || s == "[]" {
			return ""
		}
		return s
	case []any:
		parts := make([]string, 0, len(x))
		for _, p := range x {
			parts = append(parts, asString(p))
		}
		if len(parts) == 0 {
			return ""
		}
		switch strings.ToUpper(parts[0]) {
		case "NONE":
			return ""
		case "CMD-SHELL":
			return strings.Join(parts[1:], " ")
		case "CMD":
			return strings.Join(parts[1:], " ")
		default:
			return strings.Join(parts, " ")
		}
	case []string:
		parts := make([]string, 0, len(x))
		parts = append(parts, x...)
		if len(parts) == 0 {
			return ""
		}
		if strings.EqualFold(parts[0], "NONE") {
			return ""
		}
		if strings.EqualFold(parts[0], "CMD-SHELL") || strings.EqualFold(parts[0], "CMD") {
			return strings.Join(parts[1:], " ")
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}

func formatComposeDurationValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		// compose-go may emit Go duration nanoseconds as JSON numbers.
		d := time.Duration(int64(x))
		if d > 0 {
			return d.String()
		}
		return ""
	case int64:
		d := time.Duration(x)
		if d > 0 {
			return d.String()
		}
		return ""
	default:
		return ""
	}
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

// parseComposeFallbackYAML provides a lightweight structural parse when docker compose CLI is offline.
func parseComposeFallbackYAML(raw string) CMVisualModel {
	model := CMVisualModel{
		Networks: make(map[string]CMVisualNetwork),
		Volumes:  make(map[string]CMVisualVolume),
	}
	var currentSvc *CMVisualService
	section := ""
	subSection := ""
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			currentSvc = nil
			subSection = ""
			switch {
			case strings.HasPrefix(trimmed, "name:"):
				model.Name = unquoteYAML(strings.TrimSpace(strings.TrimPrefix(trimmed, "name:")))
			case trimmed == "services:":
				section = "services"
			case trimmed == "networks:":
				section = "networks"
			case trimmed == "volumes:":
				section = "volumes"
			default:
				section = ""
			}
			continue
		}
		if section == "services" && indent == 2 && strings.HasSuffix(trimmed, ":") {
			name := strings.TrimSuffix(trimmed, ":")
			model.Services = append(model.Services, CMVisualService{
				Name:        name,
				Environment: make(map[string]string),
				Labels:      make(map[string]string),
			})
			currentSvc = &model.Services[len(model.Services)-1]
			subSection = ""
			continue
		}
		if section == "services" && currentSvc != nil {
			if indent == 4 {
				if strings.HasSuffix(trimmed, ":") {
					subSection = strings.TrimSuffix(trimmed, ":")
					continue
				}
				subSection = ""
				k, v, ok := strings.Cut(trimmed, ":")
				if ok {
					val := unquoteYAML(strings.TrimSpace(v))
					switch strings.TrimSpace(k) {
					case "image":
						currentSvc.Image = val
					case "container_name":
						currentSvc.ContainerName = val
					case "restart":
						currentSvc.Restart = val
					case "network_mode":
						currentSvc.NetworkMode = val
					case "command":
						currentSvc.Command = val
					case "entrypoint":
						currentSvc.Entrypoint = val
					case "shm_size":
						currentSvc.ShmSize = val
					case "cpuset":
						currentSvc.CPUSet = val
					case "user":
						currentSvc.User = val
					case "privileged":
						currentSvc.Privileged = strings.EqualFold(val, "true")
					case "read_only":
						currentSvc.ReadOnlyRoot = strings.EqualFold(val, "true")
					case "pids_limit":
						currentSvc.PidsLimit = asInt64(val)
					case "pid":
						currentSvc.PidMode = val
					case "ipc":
						currentSvc.IpcMode = val
					}
				}
				continue
			}
			if indent >= 6 && strings.HasPrefix(trimmed, "- ") {
				item := unquoteYAML(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")))
				switch subSection {
				case "cap_add":
					currentSvc.CapAdd = append(currentSvc.CapAdd, item)
				case "cap_drop":
					currentSvc.CapDrop = append(currentSvc.CapDrop, item)
				case "security_opt":
					currentSvc.SecurityOpt = append(currentSvc.SecurityOpt, item)
				case "ports":
					parts := strings.Split(item, ":")
					if len(parts) == 2 {
						cport, proto := splitProto(parts[1])
						currentSvc.Ports = append(currentSvc.Ports, CMVisualPort{HostPort: parts[0], ContainerPort: cport, Protocol: proto})
					} else if len(parts) == 3 {
						cport, proto := splitProto(parts[2])
						currentSvc.Ports = append(currentSvc.Ports, CMVisualPort{HostIP: parts[0], HostPort: parts[1], ContainerPort: cport, Protocol: proto})
					}
				case "volumes":
					parts := strings.Split(item, ":")
					if len(parts) >= 2 {
						ro := len(parts) >= 3 && strings.Contains(parts[2], "ro")
						currentSvc.Volumes = append(currentSvc.Volumes, CMVisualMount{Source: parts[0], Target: parts[1], ReadOnly: ro, Type: "bind"})
					}
				case "networks":
					currentSvc.Networks = append(currentSvc.Networks, item)
				case "devices":
					currentSvc.Devices = append(currentSvc.Devices, item)
				case "environment":
					if ek, ev, ok := strings.Cut(item, "="); ok {
						currentSvc.Environment[ek] = ev
					}
				}
				continue
			}
			if indent >= 6 && strings.Contains(trimmed, ":") {
				k, v, _ := strings.Cut(trimmed, ":")
				val := unquoteYAML(strings.TrimSpace(v))
				switch subSection {
				case "logging":
					switch strings.TrimSpace(k) {
					case "driver":
						currentSvc.LogDriver = val
					case "max-size":
						currentSvc.LogMaxSize = val
					case "max-file":
						currentSvc.LogMaxFile = val
					}
				case "environment":
					currentSvc.Environment[strings.TrimSpace(k)] = val
				case "labels":
					currentSvc.Labels[strings.TrimSpace(k)] = val
				case "healthcheck":
					if currentSvc.Healthcheck == nil {
						currentSvc.Healthcheck = &CMVisualHealthcheck{}
					}
					switch strings.TrimSpace(k) {
					case "test":
						currentSvc.Healthcheck.Test = parseHealthcheckTest(strings.TrimSpace(v))
					case "interval":
						currentSvc.Healthcheck.Interval = val
					case "timeout":
						currentSvc.Healthcheck.Timeout = val
					case "retries":
						currentSvc.Healthcheck.Retries = int(asInt64(val))
					case "start_period":
						currentSvc.Healthcheck.StartPeriod = val
					case "start_interval":
						currentSvc.Healthcheck.StartInterval = val
					case "disable":
						currentSvc.Healthcheck.Disable = strings.EqualFold(val, "true")
					}
				}
			}
		}
	}
	return model
}

func splitProto(s string) (string, string) {
	if p, proto, ok := strings.Cut(s, "/"); ok {
		return p, proto
	}
	return s, "tcp"
}

func yamlQuoteIfNeeded(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, ":#{}[]&*!|>'\"%@` \t") || s == "true" || s == "false" || s == "null" {
		return jsonQuote(s)
	}
	return s
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func unquoteYAML(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedNetworkKeys(m map[string]CMVisualNetwork) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedVolumeKeys(m map[string]CMVisualVolume) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dedupeKeepOrder(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func formatComposeShmSize(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		n := int64(x)
		if n <= 0 {
			return ""
		}
		if n%(1024*1024) == 0 {
			return fmt.Sprintf("%dm", n/(1024*1024))
		}
		if n%1024 == 0 {
			return fmt.Sprintf("%dk", n/1024)
		}
		return strconv.FormatInt(n, 10)
	case int64:
		if x <= 0 {
			return ""
		}
		if x%(1024*1024) == 0 {
			return fmt.Sprintf("%dm", x/(1024*1024))
		}
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}
