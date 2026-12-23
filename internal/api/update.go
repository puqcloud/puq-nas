// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/update"
)

func (s *Server) initOnlineUpdater() {
	if s.runtime == nil {
		return
	}
	s.updater = update.NewManager(update.ManagerOptions{
		Vault: s.runtime,
		NodeIDFn: func() string {
			return s.runtime.State("").NodeID
		},
		CurrentVersionsFn: func() update.VersionSnapshot {
			st := s.runtime.State("")
			return update.VersionSnapshot{
				OSVersion:      st.OSVersion,
				BootVersion:    st.BootVersion,
				RunningSlot:    st.RunningSlot,
				PendingSlot:    st.PendingSlot,
				PendingVersion: st.PendingVersion,
			}
		},
		ResolveTempDirFn: func() string {
			if s.storage != nil {
				if dir, err := s.storage.ResolveConfiguredRoleDir(storage.RoleTempStorage); err == nil && strings.TrimSpace(dir) != "" {
					return dir
				}
			}
			return s.runtime.UpdateDir
		},
		StageOSBundleFn: func(bundlePath, origFilename string) error {
			f, err := os.Open(bundlePath)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = s.runtime.StageAndApplyABUpdate(f, origFilename)
			if err == nil {
				s.events.Publish("system.update", s.updater.Status())
			}
			return err
		},
		FlashBootUSBFn: flashBootUSBImage,
		OnNotifyFn: func(_ string, title, message, details string) {
			if s.notifications != nil {
				s.notifications.Add("System Event", "os_update_available", "info", title, message, details, "control-panel", "update")
			}
		},
		OnEventFn: func(payload any) {
			s.events.Publish("system.update", payload)
		},
	})
}

func flashBootUSBImage(imgPath string) (string, error) {
	if out, vErr := exec.Command("/usr/local/bin/puqnas-usb", "verify", "--image", imgPath).CombinedOutput(); vErr != nil {
		return "", fmt.Errorf("Boot USB image verification failed: %s", strings.TrimSpace(string(out)))
	}
	var usbDisk *system.DiskInfo
	for _, d := range system.CollectPreflight().Disks {
		if d.IsBootUSB {
			cp := d
			usbDisk = &cp
			break
		}
	}
	if usbDisk == nil {
		return "", fmt.Errorf("image verified, but no attached Boot USB device was detected")
	}
	if usbDisk.ReadOnly {
		return "", fmt.Errorf("image verified, but Boot USB %s is hardware/hypervisor read-only and cannot be flashed in-place", usbDisk.DevPath)
	}
	if out, fErr := exec.Command("/usr/local/bin/puqnas-usb", "flash", "--image", imgPath, "--device", usbDisk.DevPath, "--yes", "--force").CombinedOutput(); fErr != nil {
		return "", fmt.Errorf("flash failed: %s", strings.TrimSpace(string(out)))
	}
	return usbDisk.DevPath, nil
}

func (s *Server) handleSystemOnlineUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSession(w, r, false); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.updater.Status())
}

func (s *Server) handleSystemOnlineUpdateConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	var req struct {
		Enabled bool   `json:"enabled"`
		Channel string `json:"channel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	st, err := s.updater.SetConfig(req.Enabled, req.Channel)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemOnlineUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	st, err := s.updater.CheckNow(r.Context(), "manual")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":  err.Error(),
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemOnlineUpdateDownloadOS(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	if err := s.updater.StartOSDownloadAndStage(r.Context()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.updater.Status())
}

func (s *Server) handleSystemOnlineUpdateDownloadBootUSB(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	if err := s.updater.StartBootUSBDownloadAndFlash(r.Context()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.updater.Status())
}

func (s *Server) handleSystemOnlineUpdateCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	cancelled := s.updater.CancelDownload()
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled": cancelled,
		"status":    s.updater.Status(),
	})
}

func (s *Server) handleSystemPendingUpdateClear(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if err := s.runtime.ClearPendingUpdate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.updater != nil {
		s.updater.ClearDownloadStatus()
	}
	var onlineSt any
	if s.updater != nil {
		onlineSt = s.updater.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cleared": true,
		"state":   s.runtime.State(readSessionToken(r)),
		"online":  onlineSt,
	})
}

func (s *Server) handleInternalOnlineUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	st, err := s.updater.CheckNow(r.Context(), "scheduled")
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	summary := fmt.Sprintf("Checked GitHub Releases: current=%s, latest=%s, update_available=%v",
		st.CurrentOSVersion, func() string {
			if st.Latest != nil {
				return st.Latest.Version
			}
			return "unknown"
		}(), st.UpdateAvailable)
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": summary,
		"status":  st,
	})
}
