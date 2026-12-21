// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

const writeCacheVaultFile = "disk-write-cache.json"

var (
	reHdparmWC = regexp.MustCompile(`(?i)write-caching\s*=\s*([01])`)
	reSdparmWC = regexp.MustCompile(`(?m)^\s*WCE\s+([01])\b`)
	reNVMeVWC  = regexp.MustCompile(`(?i)(?:current value|volatile write cache)[:\s]+(?:0x)?([0-9a-f]+)`)
)

// DiskWriteCachePolicy persists user-selected drive write-back cache policy per DiskUUID in vault.luks.
type DiskWriteCachePolicy struct {
	DiskUUID  string `json:"disk_uuid"`
	Enabled   bool   `json:"enabled"`
	UpdatedAt string `json:"updated_at"`
}

// DiskWriteCacheStatus reports live hardware write cache state and persisted policy for a drive.
type DiskWriteCacheStatus struct {
	Device    string `json:"device"`
	DevPath   string `json:"dev_path"`
	DiskUUID  string `json:"disk_uuid,omitempty"`
	BusType   string `json:"bus_type"`
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Persisted *bool  `json:"persisted,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Message   string `json:"message"`
}

func parseHdparmWriteCache(out string) (supported, enabled bool) {
	lower := strings.ToLower(out)
	if strings.Contains(lower, "not supported") {
		return false, false
	}
	if m := reHdparmWC.FindStringSubmatch(out); len(m) == 2 {
		return true, m[1] == "1"
	}
	return false, false
}

func parseSdparmWCE(out string) (supported, enabled bool) {
	lower := strings.ToLower(out)
	if strings.Contains(lower, "not supported") || strings.Contains(lower, "invalid") {
		return false, false
	}
	if m := reSdparmWC.FindStringSubmatch(out); len(m) == 2 {
		return true, m[1] == "1"
	}
	return false, false
}

func parseNVMeVWC(out string) (supported, enabled bool) {
	lower := strings.ToLower(out)
	if strings.Contains(lower, "not supported") || strings.Contains(lower, "invalid field") {
		return false, false
	}
	if m := reNVMeVWC.FindStringSubmatch(out); len(m) == 2 {
		val := strings.TrimLeft(m[1], "0")
		return true, val != ""
	}
	return false, false
}

func probeDiskWriteCache(disk *system.DiskInfo) (supported, enabled bool, tool, msg string) {
	if disk == nil {
		return false, false, "", "Disk not found"
	}
	bus := strings.ToUpper(strings.TrimSpace(disk.BusType))
	if bus == "NVME" || strings.HasPrefix(disk.Name, "nvme") {
		out, err := runCommandWithTimeout(8*time.Second, "nvme", "get-feature", "-f", "0x06", disk.DevPath)
		if err != nil {
			return false, false, "nvme", fmt.Sprintf("NVMe volatile write cache not supported or unavailable: %v", err)
		}
		sup, en := parseNVMeVWC(out)
		if !sup {
			return false, false, "nvme", "Controller does not expose NVMe Volatile Write Cache (0x06)"
		}
		return true, en, "nvme", "NVMe Volatile Write Cache queried cleanly"
	}

	if bus == "SAS" || bus == "SCSI" {
		out, err := runCommandWithTimeout(8*time.Second, "sdparm", "--get=WCE", disk.DevPath)
		if err != nil {
			return false, false, "sdparm", fmt.Sprintf("SCSI/SAS WCE query failed: %v", err)
		}
		sup, en := parseSdparmWCE(out)
		if !sup {
			return false, false, "sdparm", "Drive or HBA does not support SCSI WCE mode page"
		}
		return true, en, "sdparm", "SCSI/SAS WCE mode page queried cleanly"
	}

	// SATA / ATA / USB bridge: try hdparm -W first, then sdparm --get=WCE fallback.
	out, err := runCommandWithTimeout(8*time.Second, "hdparm", "-W", disk.DevPath)
	if err == nil {
		if sup, en := parseHdparmWriteCache(out); sup {
			return true, en, "hdparm", "ATA write-caching queried cleanly"
		}
	}
	sdOut, sdErr := runCommandWithTimeout(8*time.Second, "sdparm", "--get=WCE", disk.DevPath)
	if sdErr == nil {
		if sup, en := parseSdparmWCE(sdOut); sup {
			return true, en, "sdparm", "SCSI/SAT WCE queried cleanly"
		}
	}
	if err != nil {
		return false, false, "hdparm", fmt.Sprintf("Write cache is not supported on this controller/drive (%v)", err)
	}
	return false, false, "hdparm", "Drive does not report write-caching support"
}

func setDiskWriteCacheOS(disk *system.DiskInfo, enabled bool) (tool, msg string, err error) {
	if disk == nil {
		return "", "", errors.New("disk not found")
	}
	val := "0"
	if enabled {
		val = "1"
	}
	bus := strings.ToUpper(strings.TrimSpace(disk.BusType))
	if bus == "NVME" || strings.HasPrefix(disk.Name, "nvme") {
		if _, err := runCommandWithTimeout(10*time.Second, "nvme", "set-feature", "-f", "0x06", "-v", val, disk.DevPath); err != nil {
			return "nvme", "", err
		}
		return "nvme", "NVMe Volatile Write Cache updated", nil
	}

	if bus == "SAS" || bus == "SCSI" {
		// Try saving mode page when supported; fall back to volatile --set=WCE.
		if _, err := runCommandWithTimeout(10*time.Second, "sdparm", "--set=WCE="+val, "--save", disk.DevPath); err == nil {
			return "sdparm", "SCSI/SAS WCE updated (saved)", nil
		}
		if _, err := runCommandWithTimeout(10*time.Second, "sdparm", "--set=WCE="+val, disk.DevPath); err != nil {
			return "sdparm", "", err
		}
		return "sdparm", "SCSI/SAS WCE updated", nil
	}

	// SATA / ATA / USB: hdparm -W1/-W0, fallback sdparm.
	if _, err := runCommandWithTimeout(10*time.Second, "hdparm", "-W"+val, disk.DevPath); err == nil {
		return "hdparm", "ATA write-caching updated", nil
	} else if _, sdErr := runCommandWithTimeout(10*time.Second, "sdparm", "--set=WCE="+val, disk.DevPath); sdErr == nil {
		return "sdparm", "SCSI/SAT WCE updated", nil
	} else {
		return "hdparm", "", err
	}
}

func (m *Manager) loadWriteCachePolicies() map[string]DiskWriteCachePolicy {
	out := make(map[string]DiskWriteCachePolicy)
	if m.rt == nil {
		return out
	}
	raw, err := m.rt.ReadVaultFile(writeCacheVaultFile)
	if err != nil || len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m *Manager) saveWriteCachePolicies(policies map[string]DiskWriteCachePolicy) {
	if m.rt == nil {
		return
	}
	raw, err := json.MarshalIndent(policies, "", "  ")
	if err != nil {
		return
	}
	_ = m.rt.WriteVaultFile(writeCacheVaultFile, raw)
}

// GetDiskWriteCache inspects live hardware write cache state and persisted policy for a physical disk.
func (m *Manager) GetDiskWriteCache(name string) (*DiskWriteCacheStatus, error) {
	disk, _, err := m.resolveDrive(name)
	if err != nil {
		return nil, err
	}
	if disk.IsBootUSB {
		return nil, errors.New("write cache control is disabled for Boot USB")
	}
	sup, en, tool, msg := probeDiskWriteCache(disk)
	var persisted *bool
	if disk.DiskUUID != "" {
		policies := m.loadWriteCachePolicies()
		if p, ok := policies[disk.DiskUUID]; ok {
			v := p.Enabled
			persisted = &v
		}
	}
	return &DiskWriteCacheStatus{
		Device:    disk.Name,
		DevPath:   disk.DevPath,
		DiskUUID:  disk.DiskUUID,
		BusType:   disk.BusType,
		Supported: sup,
		Enabled:   en,
		Persisted: persisted,
		Tool:      tool,
		Message:   msg,
	}, nil
}

// SetDiskWriteCache toggles hardware writeback cache on a drive and persists the policy in vault.luks.
func (m *Manager) SetDiskWriteCache(name string, enabled, confirmRisk bool) (*DiskWriteCacheStatus, error) {
	disk, _, err := m.resolveDrive(name)
	if err != nil {
		return nil, err
	}
	if disk.IsBootUSB {
		return nil, errors.New("write cache control is disabled for Boot USB")
	}
	if enabled && !confirmRisk {
		return nil, errors.New("risk confirmation is required to enable hardware writeback cache")
	}

	tool, msg, err := setDiskWriteCacheOS(disk, enabled)
	if err != nil {
		return nil, err
	}

	if disk.DiskUUID != "" {
		policies := m.loadWriteCachePolicies()
		policies[disk.DiskUUID] = DiskWriteCachePolicy{
			DiskUUID:  disk.DiskUUID,
			Enabled:   enabled,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		m.saveWriteCachePolicies(policies)
	}

	stateLabel := "Disabled"
	if enabled {
		stateLabel = "Enabled"
	}
	m.emitChange("drive_write_cache", "info",
		fmt.Sprintf("Write cache %s on %s", strings.ToLower(stateLabel), disk.Name),
		fmt.Sprintf("Hardware writeback cache set to %s on %s (%s) via %s.", stateLabel, disk.DevPath, disk.BusType, tool))

	sup, curEn, probeTool, probeMsg := probeDiskWriteCache(disk)
	if !sup {
		sup = true
		curEn = enabled
		probeTool = tool
		probeMsg = msg
	}
	persisted := enabled
	return &DiskWriteCacheStatus{
		Device:    disk.Name,
		DevPath:   disk.DevPath,
		DiskUUID:  disk.DiskUUID,
		BusType:   disk.BusType,
		Supported: sup,
		Enabled:   curEn,
		Persisted: &persisted,
		Tool:      probeTool,
		Message:   probeMsg,
	}, nil
}

// ApplyPersistedWriteCache reapplies saved drive write-cache policies on Stage 2 startup and hot-plug.
func (m *Manager) ApplyPersistedWriteCache() {
	policies := m.loadWriteCachePolicies()
	if len(policies) == 0 {
		return
	}
	pre := system.CollectPreflight()
	for i := range pre.Disks {
		d := &pre.Disks[i]
		if d.IsBootUSB || d.DiskUUID == "" {
			continue
		}
		pol, ok := policies[d.DiskUUID]
		if !ok {
			continue
		}
		if _, _, err := setDiskWriteCacheOS(d, pol.Enabled); err != nil {
			log.Printf("puqnas-storage: apply persisted write cache (%v) on %s failed: %v", pol.Enabled, d.DevPath, err)
		}
	}
}
