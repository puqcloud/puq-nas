// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/puqcloud/puq-nas/internal/hwclaim"
)

// DRMConnector describes a physical display output under /sys/class/drm.
type DRMConnector struct {
	ID        string `json:"id"`
	Card      string `json:"card"`
	Connector string `json:"connector"`
	Status    string `json:"status"` // "connected" | "disconnected"
	ClaimedBy string `json:"claimed_by,omitempty"`
}

// InputDevice describes a physical keyboard, mouse, or gamepad under /dev/input/by-id.
type InputDevice struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Kind string `json:"kind"` // "keyboard" | "mouse" | "joystick" | "hid"
}

// HardwareInventory lists host display, input, audio, USB, and Bluetooth devices for PUQ Seat Broker.
type HardwareInventory struct {
	Displays  []DRMConnector `json:"displays"`
	Inputs    []InputDevice  `json:"inputs"`
	Audio     []string       `json:"audio"`
	Bluetooth []string       `json:"bluetooth"`
	USB       []string       `json:"usb"`
}

// HardwareBindings stores per-app seat/display/peripheral assignments.
type HardwareBindings struct {
	DisplayMode string   `json:"display_mode"` // "none" | "wayland-seat" | "exclusive-kms"
	Connectors  []string `json:"connectors,omitempty"`
	InputIDs    []string `json:"input_ids,omitempty"`
	USBKeys     []string `json:"usb_keys,omitempty"`
	AudioSinks  []string `json:"audio_sinks,omitempty"`
}

// CollectHardwareInventory discovers DRM connectors, input devices, audio, Bluetooth, and USB devices.
func CollectHardwareInventory(sysRoot, devRoot string) HardwareInventory {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if devRoot == "" {
		devRoot = "/dev"
	}
	inv := HardwareInventory{
		Displays:  []DRMConnector{},
		Inputs:    []InputDevice{},
		Audio:     []string{},
		Bluetooth: []string{},
		USB:       []string{},
	}

	if entries, err := os.ReadDir(filepath.Join(sysRoot, "class", "drm")); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if !strings.HasPrefix(name, "card") || !strings.Contains(name, "-") {
				continue
			}
			card, conn, _ := strings.Cut(name, "-")
			stBytes, _ := os.ReadFile(filepath.Join(sysRoot, "class", "drm", name, "status"))
			st := strings.TrimSpace(string(stBytes))
			if st == "" {
				st = "unknown"
			}
			inv.Displays = append(inv.Displays, DRMConnector{
				ID:        name,
				Card:      card,
				Connector: conn,
				Status:    st,
			})
		}
	}

	if entries, err := os.ReadDir(filepath.Join(devRoot, "input", "by-id")); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			kind := "hid"
			low := strings.ToLower(name)
			switch {
			case strings.Contains(low, "kbd"):
				kind = "keyboard"
			case strings.Contains(low, "mouse"):
				kind = "mouse"
			case strings.Contains(low, "joystick") || strings.Contains(low, "gamepad"):
				kind = "joystick"
			}
			inv.Inputs = append(inv.Inputs, InputDevice{
				ID:   name,
				Path: filepath.Join(devRoot, "input", "by-id", name),
				Kind: kind,
			})
		}
	}

	if entries, err := os.ReadDir(filepath.Join(devRoot, "snd")); err == nil {
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "pcm") || strings.HasPrefix(ent.Name(), "control") {
				inv.Audio = append(inv.Audio, filepath.Join(devRoot, "snd", ent.Name()))
			}
		}
	}

	if entries, err := os.ReadDir(filepath.Join(sysRoot, "class", "bluetooth")); err == nil {
		for _, ent := range entries {
			inv.Bluetooth = append(inv.Bluetooth, ent.Name())
		}
	}

	if entries, err := os.ReadDir(filepath.Join(sysRoot, "bus", "usb", "devices")); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if strings.Contains(name, ":") || strings.HasPrefix(name, "usb") {
				continue
			}
			vid, _ := os.ReadFile(filepath.Join(sysRoot, "bus", "usb", "devices", name, "idVendor"))
			pid, _ := os.ReadFile(filepath.Join(sysRoot, "bus", "usb", "devices", name, "idProduct"))
			v := strings.TrimSpace(string(vid))
			p := strings.TrimSpace(string(pid))
			if v != "" && p != "" {
				inv.USB = append(inv.USB, fmt.Sprintf("%s:%s (%s)", v, p, name))
			}
		}
	}
	sort.Strings(inv.Audio)
	sort.Strings(inv.Bluetooth)
	sort.Strings(inv.USB)
	return inv
}

func (m *Manager) ensureHWClaims() *hwclaim.Broker {
	if m.hwClaims == nil {
		m.hwClaims = hwclaim.NewBroker("/run/puqnas/hwclaims.json")
	}
	return m.hwClaims
}

// UpdateAppHardware updates seat/display/USB hardware bindings for an app, enforcing shared hwclaim arbitration with KVM.
func (m *Manager) UpdateAppHardware(ctx context.Context, appID string, req HardwareBindings) (PublicAppView, error) {
	appID = strings.TrimSpace(appID)
	if !validAppIDRe.MatchString(appID) {
		return PublicAppView{}, fmt.Errorf("invalid app id %q", appID)
	}
	mode := strings.ToLower(strings.TrimSpace(req.DisplayMode))
	if mode == "" {
		mode = "none"
	}
	switch mode {
	case "none", "wayland-seat", "exclusive-kms":
	default:
		return PublicAppView{}, fmt.Errorf("invalid display_mode %q", req.DisplayMode)
	}
	req.DisplayMode = mode

	m.mu.RLock()
	app, ok := m.installed[appID]
	m.mu.RUnlock()
	if !ok || app == nil {
		return PublicAppView{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	m.startOpProgress(appID, app.Name, "update_hardware", 2, "applying", "Applying hardware seat bindings...")
	m.appendOpLog(appID, "Updating hardware bindings (display_mode=%s, connectors=%d, usb=%d)", mode, len(req.Connectors), len(req.USBKeys))

	broker := m.ensureHWClaims()
	ownerID := "app:" + appID
	var claims []hwclaim.Claim
	if mode == "exclusive-kms" {
		for _, conn := range req.Connectors {
			c := strings.TrimSpace(conn)
			if c != "" {
				claims = append(claims, hwclaim.Claim{
					DeviceKey:    "drm:" + c,
					Kind:         "drm",
					OwnerService: "apps",
					OwnerID:      ownerID,
					OwnerLabel:   app.Name,
				})
			}
		}
	}
	for _, usb := range req.USBKeys {
		u := strings.TrimSpace(usb)
		if u != "" {
			claims = append(claims, hwclaim.Claim{
				DeviceKey:    "usb:" + u,
				Kind:         "usb",
				OwnerService: "apps",
				OwnerID:      ownerID,
				OwnerLabel:   app.Name,
			})
		}
	}
	if len(claims) > 0 {
		if err := broker.Acquire(claims); err != nil {
			m.failOpProgress(appID, err)
			return PublicAppView{}, err
		}
	} else {
		_ = broker.ReleaseOwner(ownerID)
	}

	m.mu.Lock()
	cur := m.installed[appID]
	if cur != nil {
		cp := req
		cur.HardwareBindings = &cp
		cur.UpdatedAt = nowRFC3339()
	}
	m.mu.Unlock()
	m.saveInstalledToVault()
	m.appendAppLog(appID, "INFO", "Updated hardware seat bindings (display_mode=%s, connectors=%d, usb=%d)", mode, len(req.Connectors), len(req.USBKeys))
	m.completeOpProgress(appID, "Hardware seat bindings updated.")
	return m.toPublicView(ctx, cur), nil
}

// SwitchAppDisplay handles POST /internal/app-api/v1/display/switch from a running app.
func (m *Manager) SwitchAppDisplay(appID, connector, mode string) (map[string]any, error) {
	m.mu.RLock()
	app := m.installed[appID]
	m.mu.RUnlock()
	if app == nil {
		return nil, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	if mode == "" {
		mode = "wayland-seat"
	}
	if app.HardwareBindings == nil || len(app.HardwareBindings.Connectors) == 0 {
		return map[string]any{"status": "no_display_bound", "app_id": appID}, nil
	}
	target := strings.TrimSpace(connector)
	if target == "" {
		target = app.HardwareBindings.Connectors[0]
	}
	allowed := false
	for _, c := range app.HardwareBindings.Connectors {
		if c == target {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, errors.New("requested display connector is not assigned to this application")
	}
	m.appendAppLog(appID, "INFO", "Switched active display output to %s (%s)", target, mode)
	return map[string]any{
		"status":    "switched",
		"app_id":    appID,
		"connector": target,
		"mode":      mode,
	}, nil
}
