// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BMCInfo summarizes local IPMI/BMC controller identity and LAN configuration.
type BMCInfo struct {
	Available       bool   `json:"available"`
	DeviceID        string `json:"device_id,omitempty"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
	Manufacturer    string `json:"manufacturer,omitempty"`
	ProductName     string `json:"product_name,omitempty"`
	IPAddress       string `json:"ip_address,omitempty"`
	MACAddress      string `json:"mac_address,omitempty"`
	IPSource        string `json:"ip_source,omitempty"`
}

// IPMISDRRecord represents one parsed record from `ipmitool sdr elist` or `ipmitool sdr type ...`.
type IPMISDRRecord struct {
	SensorID   string  `json:"sensor_id"`
	Name       string  `json:"name"`
	EntityID   string  `json:"entity_id,omitempty"`
	HexID      string  `json:"hex_id,omitempty"`
	RawValue   string  `json:"raw_value"`
	Value      float64 `json:"value"`
	HasNumeric bool    `json:"has_numeric"`
	Unit       string  `json:"unit"`
	Status     string  `json:"status"`   // "ok" | "warning" | "critical" | "ns"
	Category   string  `json:"category"` // "temperature" | "fan" | "voltage" | "power" | "psu" | "other"
}

// IPMISELEntry represents one parsed record from `ipmitool sel elist`.
type IPMISELEntry struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Sensor    string `json:"sensor"`
	EventType string `json:"event_type"`
	Direction string `json:"direction,omitempty"`
	Message   string `json:"message"`
	Severity  string `json:"severity"` // "info" | "warning" | "critical"
}

// IPMIDevicePresent reports whether a local kernel IPMI device node exists.
func IPMIDevicePresent(devRoot string) bool {
	if devRoot == "" {
		devRoot = "/dev"
	}
	for _, rel := range []string{"ipmi0", "ipmi/0", "ipmidev/0"} {
		if _, err := os.Stat(filepath.Join(devRoot, rel)); err == nil {
			return true
		}
	}
	return false
}

// RunIPMITool executes `ipmitool` with a bounded timeout.
func RunIPMITool(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, "ipmitool", args...).CombinedOutput()
	return string(out), err
}

func ipmiSlug(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	lastUnderscore := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlnum {
			b.WriteByte(c)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.TrimRight(b.String(), "_")
}

func normalizeIPMIStatus(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case low == "ok":
		return "ok"
	case low == "ns" || low == "disabled" || low == "no reading":
		return "ns"
	case strings.Contains(low, "cr") || strings.Contains(low, "nr") || strings.Contains(low, "crit") || strings.Contains(low, "fail"):
		return "critical"
	case strings.Contains(low, "nc") || strings.Contains(low, "warn") || strings.Contains(low, "lcr") || strings.Contains(low, "ucr"):
		return "warning"
	default:
		return "ok"
	}
}

// ParseIPMISDRList parses pipe-delimited output from `ipmitool sdr elist` or `ipmitool sdr type ...`.
func ParseIPMISDRList(output string) []IPMISDRRecord {
	lines := strings.Split(output, "\n")
	out := make([]IPMISDRRecord, 0, len(lines))
	seen := make(map[string]int)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "|") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 3 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		hexID := ""
		statusRaw := ""
		entityID := ""
		valRaw := ""
		if len(parts) >= 5 {
			hexID = strings.TrimSpace(parts[1])
			statusRaw = strings.TrimSpace(parts[2])
			entityID = strings.TrimSpace(parts[3])
			valRaw = strings.TrimSpace(parts[4])
		} else {
			// 3-column fallback from `ipmitool sdr list`
			valRaw = strings.TrimSpace(parts[1])
			statusRaw = strings.TrimSpace(parts[2])
		}

		status := normalizeIPMIStatus(statusRaw)
		slug := ipmiSlug(name)
		if slug == "" {
			slug = ipmiSlug(hexID)
		}
		if slug == "" {
			continue
		}
		if cnt := seen[slug]; cnt > 0 {
			seen[slug] = cnt + 1
			slug = slug + "_" + strconv.Itoa(cnt+1)
		} else {
			seen[slug] = 1
		}

		rec := IPMISDRRecord{
			SensorID: "ipmi:" + slug,
			Name:     name,
			EntityID: entityID,
			HexID:    hexID,
			RawValue: valRaw,
			Status:   status,
			Category: "other",
		}

		lowVal := strings.ToLower(valRaw)
		if status != "ns" && valRaw != "" && !strings.Contains(lowVal, "no reading") && !strings.Contains(lowVal, "disabled") {
			fields := strings.Fields(valRaw)
			if len(fields) > 0 {
				if num, err := strconv.ParseFloat(fields[0], 64); err == nil {
					rec.Value = num
					rec.HasNumeric = true
					rest := strings.ToLower(strings.Join(fields[1:], " "))
					switch {
					case strings.Contains(rest, "degrees c") || strings.Contains(rest, "deg c") || rest == "c":
						rec.Unit = "C"
						rec.Category = "temperature"
					case strings.Contains(rest, "rpm"):
						rec.Unit = "RPM"
						rec.Category = "fan"
					case strings.Contains(rest, "volt"):
						rec.Unit = "V"
						rec.Category = "voltage"
					case strings.Contains(rest, "watt") || rest == "w":
						rec.Unit = "W"
						rec.Category = "power"
					case strings.Contains(rest, "amp"):
						rec.Unit = "A"
						rec.Category = "power"
					case strings.Contains(rest, "percent") || rest == "%":
						rec.Unit = "%"
					}
				}
			}
		}

		if rec.Category == "other" {
			lowName := strings.ToLower(name)
			switch {
			case strings.Contains(lowName, "temp") || strings.Contains(lowName, "inlet") || strings.Contains(lowName, "exhaust") || strings.Contains(lowName, "ambient"):
				rec.Category = "temperature"
			case strings.Contains(lowName, "fan"):
				rec.Category = "fan"
			case strings.Contains(lowName, "ps") && (strings.Contains(lowName, "status") || strings.Contains(lowName, "supply") || strings.Contains(lowName, "redundancy")):
				rec.Category = "psu"
			case strings.Contains(lowName, "pwr") || strings.Contains(lowName, "power") || strings.Contains(lowName, "watt"):
				rec.Category = "power"
			case strings.Contains(lowName, "volt") || strings.Contains(lowName, "vcore") || strings.Contains(lowName, "12v") || strings.Contains(lowName, "5v") || strings.Contains(lowName, "3.3v"):
				rec.Category = "voltage"
			}
		}

		out = append(out, rec)
	}
	return out
}

// ParseIPMIMcInfo parses `ipmitool mc info` output into BMCInfo.
func ParseIPMIMcInfo(output string) BMCInfo {
	info := BMCInfo{Available: strings.TrimSpace(output) != ""}
	for _, line := range strings.Split(output, "\n") {
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:idx]))
		v := strings.TrimSpace(line[idx+1:])
		if v == "" {
			continue
		}
		switch k {
		case "device id":
			info.DeviceID = v
		case "firmware revision":
			info.FirmwareVersion = v
		case "manufacturer name":
			info.Manufacturer = v
		case "product name":
			info.ProductName = v
		}
	}
	return info
}

// ParseIPMILanPrint enriches BMCInfo with fields from `ipmitool lan print`.
func ParseIPMILanPrint(output string, info *BMCInfo) {
	if info == nil {
		return
	}
	for _, line := range strings.Split(output, "\n") {
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:idx]))
		v := strings.TrimSpace(line[idx+1:])
		if v == "" {
			continue
		}
		switch k {
		case "ip address":
			info.IPAddress = v
		case "mac address":
			info.MACAddress = v
		case "ip address source":
			info.IPSource = v
		}
	}
}

// ParseIPMISEL parses `ipmitool sel elist` output, returning entries newest-first (capped at maxEntries).
func ParseIPMISEL(output string, maxEntries int) []IPMISELEntry {
	if maxEntries <= 0 {
		maxEntries = 300
	}
	lines := strings.Split(output, "\n")
	parsed := make([]IPMISELEntry, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "|") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 5 {
			continue
		}
		id := strings.TrimSpace(parts[0])
		datePart := strings.TrimSpace(parts[1])
		timePart := strings.TrimSpace(parts[2])
		sensor := strings.TrimSpace(parts[3])
		eventType := strings.TrimSpace(parts[4])
		direction := ""
		if len(parts) >= 6 {
			direction = strings.TrimSpace(parts[5])
		}
		msg := strings.TrimSpace(eventType)
		if direction != "" {
			msg = strings.TrimSpace(eventType + " (" + direction + ")")
		}
		low := strings.ToLower(msg + " " + sensor)
		sev := "info"
		switch {
		case strings.Contains(low, "critical") || strings.Contains(low, "non-recoverable") || strings.Contains(low, "fail") || strings.Contains(low, "asserted") && (strings.Contains(low, "over") || strings.Contains(low, "lost") || strings.Contains(low, "fault") || strings.Contains(low, "uncorrectable")):
			sev = "critical"
		case strings.Contains(low, "non-critical") || strings.Contains(low, "warning") || strings.Contains(low, "degraded") || strings.Contains(low, "redundancy"):
			sev = "warning"
		}
		if strings.Contains(low, "deasserted") {
			sev = "info"
		}
		ts := strings.TrimSpace(datePart + " " + timePart)
		if strings.Contains(strings.ToLower(datePart), "pre-init") {
			ts = datePart
		}
		parsed = append(parsed, IPMISELEntry{
			ID:        id,
			Timestamp: ts,
			Sensor:    sensor,
			EventType: eventType,
			Direction: direction,
			Message:   msg,
			Severity:  sev,
		})
	}
	// Reverse to newest-first
	for i, j := 0, len(parsed)-1; i < j; i, j = i+1, j-1 {
		parsed[i], parsed[j] = parsed[j], parsed[i]
	}
	if len(parsed) > maxEntries {
		parsed = parsed[:maxEntries]
	}
	return parsed
}

// ParseIPMIDCMIPower parses `ipmitool -I open dcmi power reading` output.
// It returns ok=true only when DCMI power measurement is active and reports a positive Watt reading.
func ParseIPMIDCMIPower(output string) (instW float64, avgW float64, ipmiTS string, ok bool) {
	if strings.TrimSpace(output) == "" {
		return 0, 0, "", false
	}
	var stateActive bool
	var stateInactive bool
	for _, line := range strings.Split(output, "\n") {
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:idx]))
		v := strings.TrimSpace(line[idx+1:])
		lv := strings.ToLower(v)
		switch {
		case strings.Contains(k, "power measurement") || strings.Contains(k, "power reading state") || strings.Contains(k, "power management"):
			if strings.Contains(lv, "inactive") || strings.Contains(lv, "disabled") || strings.Contains(lv, "not active") {
				stateInactive = true
			} else if strings.Contains(lv, "active") || strings.Contains(lv, "activated") {
				stateActive = true
			}
		case strings.Contains(k, "instantaneous power reading"):
			fields := strings.Fields(v)
			if len(fields) > 0 {
				if val, err := strconv.ParseFloat(fields[0], 64); err == nil && val > 0 {
					instW = val
				}
			}
		case strings.Contains(k, "average power reading"):
			fields := strings.Fields(v)
			if len(fields) > 0 {
				if val, err := strconv.ParseFloat(fields[0], 64); err == nil && val > 0 {
					avgW = val
				}
			}
		case strings.Contains(k, "ipmi timestamp"):
			ipmiTS = v
		}
	}
	if stateInactive || !stateActive || instW <= 0 {
		return 0, 0, "", false
	}
	return instW, avgW, ipmiTS, true
}
