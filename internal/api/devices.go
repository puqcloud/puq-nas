// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func (s *Server) registerDeviceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/devices", s.handleSystemDevicesGet)
	mux.HandleFunc("POST /api/v1/system/devices/rescan", s.handleSystemDevicesRescan)
	mux.HandleFunc("GET /api/v1/system/devices/export", s.handleSystemDevicesExport)
}

func (s *Server) ensureDeviceCollector() *system.DeviceCollector {
	if s.deviceCollector == nil {
		s.deviceCollector = system.NewDeviceCollector()
	}
	return s.deviceCollector
}

func (s *Server) buildDeviceProbeOptions(forceRefresh bool) system.DeviceProbeOptions {
	opts := s.deviceProbeOpts
	opts.ForceRefresh = forceRefresh
	opts.DiskHints = s.collectDiskStatusHints()
	return opts
}

func (s *Server) handleSystemDevicesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, false); !ok {
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	inv := s.ensureDeviceCollector().Collect(s.buildDeviceProbeOptions(forceRefresh))
	writeJSON(w, http.StatusOK, inv)
}

func (s *Server) handleSystemDevicesRescan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	inv, err := s.ensureDeviceCollector().Rescan(r.Context(), s.buildDeviceProbeOptions(true))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

func (s *Server) handleSystemDevicesExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, false); !ok {
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "txt" {
		writeError(w, http.StatusBadRequest, "format must be 'json' or 'txt'")
		return
	}

	inv := s.ensureDeviceCollector().Collect(s.buildDeviceProbeOptions(false))
	host := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, inv.Hostname)
	if host == "" {
		host = "puq-nas"
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	filename := fmt.Sprintf("puqnas-devices-%s-%s.%s", host, stamp, format)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if format == "txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(system.FormatDeviceReportText(inv)))
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(inv)
}

func (s *Server) collectDiskStatusHints() map[string]system.DiskStatusHint {
	hints := make(map[string]system.DiskStatusHint)
	if s.storage != nil {
		if ov, err := s.storage.Overview(); err == nil {
			for _, d := range ov.Disks {
			h := system.DiskStatusHint{
				BayNumber:      d.BayNumber,
				Status:         d.Status,
				AllocationRole: d.AllocationRole,
				PoolName:       d.PoolName,
				USBMode:        d.USBMode,
			}
			if d.DevPath != "" {
				hints[d.DevPath] = h
			}
			if d.Name != "" {
				hints[d.Name] = h
			}
				if d.DiskUUID != "" {
					hints[d.DiskUUID] = h
				}
			}
		}
		return hints
	}

	if s.runtime == nil || s.runtime.IsLocked() {
		return hints
	}

	raw, err := s.runtime.ReadVaultFile("pools.json")
	if err != nil || len(raw) == 0 {
		return hints
	}

	var cfg struct {
		Pools []struct {
			ID    string   `json:"id"`
			Name  string   `json:"name"`
			Disks []string `json:"disks"`
		} `json:"pools"`
		HotSpares []struct {
			Disk    string `json:"disk"`
			DiskID  string `json:"disk_id"`
		} `json:"hot_spares"`
		Caches []struct {
			Name    string   `json:"name"`
			Disks   []string `json:"disks"`
			DiskIDs []string `json:"disk_ids"`
		} `json:"caches"`
		DeactivatedDisks map[string]string `json:"deactivated_disks"`
		InternalUSBDisks map[string]bool   `json:"internal_usb_disks"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return hints
	}

	poolByDisk := make(map[string]string)
	for _, p := range cfg.Pools {
		for _, d := range p.Disks {
			poolByDisk[d] = p.Name
		}
	}
	spareSet := make(map[string]bool)
	for _, hs := range cfg.HotSpares {
		if hs.Disk != "" {
			spareSet[hs.Disk] = true
		}
		if hs.DiskID != "" {
			spareSet[hs.DiskID] = true
		}
	}
	cacheByDisk := make(map[string]string)
	for _, c := range cfg.Caches {
		for _, d := range c.Disks {
			cacheByDisk[d] = c.Name
		}
		for _, did := range c.DiskIDs {
			cacheByDisk[did] = c.Name
		}
	}

	md0Members := readMD0MemberNames("/proc/mdstat")
	pf := system.CollectPreflight()
	bayNum := 0
	for _, d := range pf.Disks {
		if d.IsBootUSB {
			continue
		}
		bayNum++
		h := system.DiskStatusHint{
			BayNumber: bayNum,
		}
		if d.BusType == "USB" {
			if cfg.InternalUSBDisks[d.DiskUUID] || cfg.InternalUSBDisks[d.DevPath] || md0Members[d.Name] {
				h.USBMode = "internal"
			} else {
				h.USBMode = "external"
				h.Status = "External USB"
				h.AllocationRole = "External Device"
			}
		}
		if h.Status == "" {
			if reason, ok := cfg.DeactivatedDisks[d.DevPath]; ok {
				h.Status = "Deactivated"
				h.AllocationRole = "Deactivated (" + reason + ")"
			} else if d.DiskUUID != "" && cfg.DeactivatedDisks[d.DiskUUID] != "" {
				h.Status = "Deactivated"
				h.AllocationRole = "Deactivated (" + cfg.DeactivatedDisks[d.DiskUUID] + ")"
			} else if pName, ok := poolByDisk[d.DevPath]; ok {
				h.Status = "Healthy"
				h.PoolName = pName
				h.AllocationRole = pName
			} else if spareSet[d.DevPath] || (d.DiskUUID != "" && spareSet[d.DiskUUID]) {
				h.Status = "Hot Spare"
				h.AllocationRole = "Hot Spare"
			} else if cName, ok := cacheByDisk[d.DevPath]; ok {
				h.Status = "SSD Cache"
				h.AllocationRole = cName
			} else if cName, ok := cacheByDisk[d.DiskUUID]; ok && d.DiskUUID != "" {
				h.Status = "SSD Cache"
				h.AllocationRole = cName
			} else if md0Members[d.Name] {
				h.Status = "Initialized"
				h.AllocationRole = "-"
			} else {
				h.Status = "Not Initialized"
				h.AllocationRole = "-"
			}
		}
		hints[d.DevPath] = h
		hints[d.Name] = h
		if d.DiskUUID != "" {
			hints[d.DiskUUID] = h
		}
	}
	return hints
}

func readMD0MemberNames(mdstatPath string) map[string]bool {
	out := make(map[string]bool)
	data, err := os.ReadFile(mdstatPath)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "md0 ") {
			continue
		}
		for _, tok := range strings.Fields(line) {
			if idx := strings.IndexByte(tok, '['); idx > 0 {
				dev := tok[:idx]
				dev = strings.TrimRight(dev, "0123456789")
				if strings.HasSuffix(dev, "p") && len(dev) > 1 && dev[len(dev)-2] >= '0' && dev[len(dev)-2] <= '9' {
					dev = strings.TrimSuffix(dev, "p")
				}
				if dev != "" {
					out[dev] = true
				}
			}
		}
	}
	return out
}
