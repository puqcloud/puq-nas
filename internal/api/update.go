// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/update"
)

// BootUSBFlashProgress describes live local or online Boot USB flashing telemetry.
type BootUSBFlashProgress struct {
	Active         bool   `json:"active"`
	Stage          string `json:"stage"`
	StageLabel     string `json:"stage_label,omitempty"`
	Filename       string `json:"filename,omitempty"`
	Device         string `json:"device,omitempty"`
	WrittenBytes   int64  `json:"written_bytes"`
	TotalBytes     int64  `json:"total_bytes"`
	Percent        int    `json:"percent"`
	SpeedBps       int64  `json:"speed_bps"`
	ETASec         int64  `json:"eta_sec"`
	BootUSBVersion string `json:"boot_usb_version,omitempty"`
	Message        string `json:"message,omitempty"`
	Error          string `json:"error,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

func bootUSBStageLabel(stage string) string {
	switch stage {
	case "uploading":
		return "Uploading Boot USB image..."
	case "decompressing":
		return "Decompressing .img.gz..."
	case "verifying_image":
		return "Verifying GPT & PUQBOOT image..."
	case "flashing":
		return "Writing image to Boot USB..."
	case "verifying_flash":
		return "Verifying flashed Boot USB..."
	case "syncing_metadata":
		return "Refreshing Boot USB version metadata..."
	case "completed":
		return "Boot USB updated successfully"
	case "failed":
		return "Boot USB update failed"
	default:
		return stage
	}
}

func (s *Server) setBootUSBProgress(p BootUSBFlashProgress) {
	if p.StageLabel == "" && p.Stage != "" {
		p.StageLabel = bootUSBStageLabel(p.Stage)
	}
	if p.UpdatedAt == "" {
		p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	s.bootUSBMu.Lock()
	s.bootUSBProgress = p
	s.bootUSBMu.Unlock()
	if s.events != nil {
		s.events.Publish("system.boot_usb_progress", p)
	}
	st := jobs.StatusRunning
	switch p.Stage {
	case "completed":
		st = jobs.StatusCompleted
	case "failed":
		st = jobs.StatusFailed
	case "cancelled":
		st = jobs.StatusCancelled
	}
	if p.Active || p.Stage == "completed" || p.Stage == "failed" || p.Stage == "cancelled" {
		target := p.Device
		if target == "" {
			target = p.Filename
		}
		jobs.MirrorJob(jobs.Job{
			ID:       "system-boot-usb-flash",
			Zone:     jobs.ZoneSystem,
			Title:    "Boot USB Update",
			Phase:    p.StageLabel,
			Type:     "boot_usb_flash",
			Service:  "update",
			Target:   target,
			Status:   st,
			Progress: p.Percent,
			SpeedBps: p.SpeedBps,
			EtaSec:   p.ETASec,
			Error:    p.Error,
		})
	}
}

func (s *Server) getBootUSBProgress() BootUSBFlashProgress {
	s.bootUSBMu.Lock()
	defer s.bootUSBMu.Unlock()
	return s.bootUSBProgress
}

func (s *Server) isBootUSBFlashActive() bool {
	s.bootUSBMu.Lock()
	defer s.bootUSBMu.Unlock()
	return s.bootUSBProgress.Active
}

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
			usb := system.DetectBootUSBInfo()
			return update.VersionSnapshot{
				OSVersion:       st.OSVersion,
				MinBootVersion:  st.MinBootVersion,
				BootVersion:     st.BootVersion,
				BootUSBVersion:  usb.Version,
				BootUSBPresent:  usb.Present,
				BootUSBReadOnly: usb.ReadOnly,
				BootUSBDevice:   usb.Device,
				RunningSlot:     st.RunningSlot,
				PendingSlot:     st.PendingSlot,
				PendingVersion:  st.PendingVersion,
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
		FlashBootUSBFn:           flashBootUSBImage,
		FlashBootUSBWithProgress: flashBootUSBImageWithProgress,
		FlashBootUSBDetailed:     flashBootUSBImageDetailed,
		OnNotifyFn: func(_ string, title, message, details string) {
			if s.notifications != nil {
				groupKey := "os_update_available"
				if strings.Contains(title, "Boot USB") {
					groupKey = "boot_usb_update_available"
				}
				s.notifications.Add("System Event", groupKey, "info", title, message, details, "control-panel", "update")
			}
		},
		OnEventFn: func(payload any) {
			s.events.Publish("system.update", payload)
			if st, ok := payload.(update.Status); ok && st.Download != nil {
				dl := st.Download
				jStatus := jobs.StatusRunning
				switch dl.State {
				case "completed":
					jStatus = jobs.StatusCompleted
				case "failed":
					jStatus = jobs.StatusFailed
				case "cancelled":
					jStatus = jobs.StatusCancelled
				}
				if dl.State != "" && dl.State != "idle" {
					title := "Online OS Update"
					if dl.Operation == "boot_usb" || dl.Operation == "combined_boot_usb" {
						title = "Online Boot USB Update"
					}
					jobs.MirrorJob(jobs.Job{
						ID:          "system-online-update-" + dl.Operation,
						Zone:        jobs.ZoneSystem,
						Title:       title,
						Phase:       dl.State,
						Type:        "online_update_" + dl.Operation,
						Service:     "update",
						Target:      dl.Filename,
						Status:      jStatus,
						Progress:    dl.Percent,
						SpeedBps:    dl.SpeedBps,
						EtaSec:      dl.ETASec,
						Cancellable: dl.State == "downloading",
						Error:       dl.Error,
					})
				}
			}
		},
	})
}

func flashBootUSBImage(imgPath string) (string, error) {
	return flashBootUSBImageDetailed(imgPath, nil)
}

func resolvePUQUSBCommand() string {
	const preferred = "/usr/local/bin/puqnas-usb"
	if _, err := os.Stat(preferred); err == nil {
		return preferred
	}
	if p, err := exec.LookPath("puqnas-usb"); err == nil {
		return p
	}
	return preferred
}

func unmountDevicePartitions(devPath string) {
	resolved, err := filepath.EvalSymlinks(devPath)
	if err != nil || resolved == "" {
		resolved = devPath
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	var mounts []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		src, mp := fields[0], fields[1]
		if src == devPath || src == resolved ||
			strings.HasPrefix(src, devPath) || strings.HasPrefix(src, resolved) {
			mounts = append(mounts, mp)
		}
	}
	for i := len(mounts) - 1; i >= 0; i-- {
		mp := mounts[i]
		if err := exec.Command("umount", mp).Run(); err != nil {
			_ = exec.Command("umount", "-l", mp).Run()
		}
	}
}

func refreshBootJSONFromUSB(usbDevPath string) {
	_ = exec.Command("blockdev", "--rereadpt", usbDevPath).Run()
	_ = exec.Command("partx", "-u", usbDevPath).Run()
	puqbootPart := boot.PartitionPath(usbDevPath, 2)
	if _, err := os.Stat(puqbootPart); err != nil {
		return
	}
	tmpMnt, err := os.MkdirTemp("", "puqboot-sync-*")
	if err != nil {
		return
	}
	defer func() {
		_ = os.RemoveAll(tmpMnt)
	}()
	if err := exec.Command("mount", "-o", "ro", puqbootPart, tmpMnt).Run(); err != nil {
		return
	}
	defer func() {
		_ = exec.Command("umount", tmpMnt).Run()
	}()
	data, err := os.ReadFile(filepath.Join(tmpMnt, "boot", "boot.json"))
	if err != nil || len(data) == 0 {
		return
	}
	_ = os.MkdirAll("/boot", 0o755)
	tmpBootJSON := "/boot/boot.json.tmp"
	if err := os.WriteFile(tmpBootJSON, data, 0o644); err == nil {
		_ = os.Rename(tmpBootJSON, "/boot/boot.json")
	}
}

func flashBootUSBImageWithProgress(imgPath string, onStage func(string)) (string, error) {
	return flashBootUSBImageDetailed(imgPath, func(d update.FlashProgressDetail) {
		if onStage != nil && d.Stage != "" {
			onStage(d.Stage)
		}
	})
}

func parseFlashProgressLine(line string) (written, total int64, pct int, speed, eta int64, ok bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "PROGRESS ") {
		return 0, 0, 0, 0, 0, false
	}
	for _, tok := range strings.Fields(line[len("PROGRESS "):]) {
		k, v, found := strings.Cut(tok, "=")
		if !found {
			continue
		}
		switch k {
		case "written":
			written, _ = strconv.ParseInt(v, 10, 64)
		case "total":
			total, _ = strconv.ParseInt(v, 10, 64)
		case "percent":
			pct, _ = strconv.Atoi(v)
		case "speed_bps":
			speed, _ = strconv.ParseInt(v, 10, 64)
		case "eta_sec":
			eta, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return written, total, pct, speed, eta, total > 0
}

func flashBootUSBImageDetailed(imgPath string, onDetail func(update.FlashProgressDetail)) (string, error) {
	var totalBytes int64
	if st, err := os.Stat(imgPath); err == nil {
		totalBytes = st.Size()
	}
	emitDetail := func(d update.FlashProgressDetail) {
		if onDetail != nil && strings.TrimSpace(d.Stage) != "" {
			if d.TotalBytes == 0 {
				d.TotalBytes = totalBytes
			}
			onDetail(d)
		}
	}
	usbBin := resolvePUQUSBCommand()
	emitDetail(update.FlashProgressDetail{Stage: "verifying_image", TotalBytes: totalBytes})
	if out, vErr := exec.Command(usbBin, "verify", "--image", imgPath).CombinedOutput(); vErr != nil {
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
	unmountDevicePartitions(usbDisk.DevPath)
	emitDetail(update.FlashProgressDetail{Stage: "flashing", WrittenBytes: 0, TotalBytes: totalBytes, Percent: 0})

	cmd := exec.Command(usbBin, "flash", "--boot-img", imgPath, "--target", usbDisk.DevPath, "--yes", "--progress")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("flash failed: pipe stdout: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("flash failed: %w", err)
	}

	sc := bufio.NewScanner(stdout)
	var outLines []string
	for sc.Scan() {
		ln := sc.Text()
		if w, tot, pct, spd, eta, ok := parseFlashProgressLine(ln); ok {
			emitDetail(update.FlashProgressDetail{
				Stage:        "flashing",
				WrittenBytes: w,
				TotalBytes:   tot,
				Percent:      pct,
				SpeedBps:     spd,
				ETASec:       eta,
			})
			continue
		}
		outLines = append(outLines, ln)
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = strings.TrimSpace(strings.Join(outLines, "\n"))
		}
		if msg == "" {
			msg = waitErr.Error()
		}
		return "", fmt.Errorf("flash failed: %s", msg)
	}

	emitDetail(update.FlashProgressDetail{Stage: "verifying_flash", WrittenBytes: totalBytes, TotalBytes: totalBytes, Percent: 100})
	if out, vErr := exec.Command(usbBin, "verify", "--image", usbDisk.DevPath).CombinedOutput(); vErr != nil {
		return "", fmt.Errorf("flash verification failed: %s", strings.TrimSpace(string(out)))
	}
	emitDetail(update.FlashProgressDetail{Stage: "syncing_metadata", WrittenBytes: totalBytes, TotalBytes: totalBytes, Percent: 100})
	refreshBootJSONFromUSB(usbDisk.DevPath)
	return usbDisk.DevPath, nil
}

func (s *Server) handleSystemOnlineUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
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

func (s *Server) handleSystemOnlineUpdateDownloadAll(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "online update manager unavailable")
		return
	}
	if err := s.updater.StartCombinedOSAndBootUSBUpdate(r.Context()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.updater.Status())
}

func (s *Server) handleBootUSBProgress(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.getBootUSBProgress())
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
