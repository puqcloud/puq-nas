// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

var validBridgeNameRe = regexp.MustCompile(`^(vmbr|br)[0-9]{1,3}$`)

// CreateBridgeRequest configures a Proxmox-style VLAN-aware Linux bridge.
type CreateBridgeRequest struct {
	Name          string   `json:"name"`
	DisplayName   string   `json:"display_name,omitempty"`
	Type          string   `json:"type"` // "external" | "internal"
	Slaves        []string `json:"slaves,omitempty"`
	VLANFiltering *bool    `json:"vlan_filtering,omitempty"`
	DefaultVLAN   int      `json:"default_vlan,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
	Comment       string   `json:"comment,omitempty"`
}

func (m *Manager) nextBridgeNameLocked() string {
	for i := 0; i < 64; i++ {
		name := fmt.Sprintf("vmbr%d", i)
		if _, used := m.bridges[name]; !used {
			if _, err := os.Stat(filepath.Join("/sys/class/net", name)); os.IsNotExist(err) {
				return name
			}
		}
	}
	return "vmbr99"
}

// ListBridges returns all configured and live Linux bridges (unified with Control Panel -> Network) with live link stats.
func (m *Manager) ListBridges() []VMBridge {
	m.mu.RLock()
	metaCopy := cloneBridgesMap(m.bridges)
	vmCounts := make(map[string]int)
	for _, v := range m.vms {
		seen := map[string]bool{}
		for _, nic := range v.Hardware.Networks {
			if nic.Bridge != "" && !seen[nic.Bridge] {
				seen[nic.Bridge] = true
				vmCounts[nic.Bridge]++
			}
		}
	}
	m.mu.RUnlock()

	if sysOv, err := m.fetchSystemNetworkOverview(context.Background()); err == nil && sysOv != nil {
		byName := make(map[string]*VMBridge)
		for _, cfg := range sysOv.Config.Interfaces {
			if cfg.Kind != "bridge" {
				continue
			}
			disp := cfg.Name
			comment := ""
			defVLAN := 0
			if meta := metaCopy[cfg.Name]; meta != nil {
				if meta.DisplayName != "" {
					disp = meta.DisplayName
				}
				comment = meta.Comment
				defVLAN = meta.DefaultVLAN
			}
			brType := "internal"
			if len(cfg.Slaves) > 0 {
				brType = "external"
			}
			byName[cfg.Name] = &VMBridge{
				Name:          cfg.Name,
				DisplayName:   disp,
				NodeID:        m.nodeID,
				NodeName:      m.nodeID,
				Type:          brType,
				Slaves:        append([]string(nil), cfg.Slaves...),
				VLANFiltering: cfg.VLANFiltering,
				DefaultVLAN:   defVLAN,
				IPv4Mode:      cfg.IPv4Mode,
				IPv4Address:   cfg.IPv4Address,
				MTU:           cfg.MTU,
				Comment:       comment,
				VMCount:       vmCounts[cfg.Name],
			}
		}
		for _, live := range sysOv.Interfaces {
			if live.Kind != "bridge" || isDockerManagedBridge(live.Name) {
				continue
			}
			br, ok := byName[live.Name]
			if !ok {
				brType := "internal"
				if len(live.Config.Slaves) > 0 {
					brType = "external"
				}
				br = &VMBridge{
					Name:          live.Name,
					DisplayName:   live.Name,
					NodeID:        m.nodeID,
					NodeName:      m.nodeID,
					Type:          brType,
					Slaves:        append([]string(nil), live.Config.Slaves...),
					VLANFiltering: true,
					MTU:           live.MTU,
					VMCount:       vmCounts[live.Name],
				}
				byName[live.Name] = br
			}
			if len(live.IPv4) > 0 && live.IPv4[0] != "" {
				br.IPv4Address = live.IPv4[0]
			} else if live.Config.IPv4Address != "" {
				br.IPv4Address = live.Config.IPv4Address
			}
			if len(live.Config.Slaves) > 0 {
				br.Slaves = append([]string(nil), live.Config.Slaves...)
				br.Type = "external"
			}
			if live.MTU > 0 {
				br.MTU = live.MTU
			}
		}
		out := make([]VMBridge, 0, len(byName))
		for _, br := range byName {
			enrichBridgeLiveState(br)
			out = append(out, *br)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out
	}

	out := make([]VMBridge, 0, len(metaCopy))
	for _, br := range metaCopy {
		cp := *br
		cp.NodeID = m.nodeID
		cp.NodeName = m.nodeID
		cp.VMCount = vmCounts[br.Name]
		enrichBridgeLiveState(&cp)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) fetchSystemNetworkOverview(ctx context.Context) (*runtime.NetworkOverview, error) {
	if m.systemHTTP == nil {
		return nil, errors.New("system http client unavailable")
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "http://unix/internal/v1/system/network", nil)
	if err != nil {
		return nil, err
	}
	res, err := m.systemHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("system network HTTP %d", res.StatusCode)
	}
	var ov runtime.NetworkOverview
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&ov); err != nil {
		return nil, err
	}
	return &ov, nil
}

func (m *Manager) upsertSystemBridge(ctx context.Context, br *VMBridge) error {
	if m.systemHTTP == nil {
		return applyLinuxBridge(br)
	}
	ipv4Mode := strings.TrimSpace(br.IPv4Mode)
	if ipv4Mode == "" {
		ipv4Mode = "none"
	}
	payload := runtime.NetworkInterfaceConfig{
		Name:          br.Name,
		Kind:          "bridge",
		Slaves:        append([]string(nil), br.Slaves...),
		VLANFiltering: br.VLANFiltering,
		MTU:           br.MTU,
		IPv4Mode:      ipv4Mode,
		IPv4Address:   br.IPv4Address,
		IPv6Mode:      "off",
	}
	raw, _ := json.Marshal(payload)
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, "http://unix/internal/v1/system/network/bridges", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.systemHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("system bridge apply failed (HTTP %d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (m *Manager) deleteSystemBridge(ctx context.Context, name string) error {
	if m.systemHTTP == nil {
		_ = exec.Command("ip", "link", "set", name, "down").Run()
		_ = exec.Command("ip", "link", "del", name).Run()
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodDelete, "http://unix/internal/v1/system/network/bridges/"+name, nil)
	if err != nil {
		return err
	}
	res, err := m.systemHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("system bridge delete failed (HTTP %d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func enrichBridgeLiveState(br *VMBridge) {
	sysDir := filepath.Join("/sys/class/net", br.Name)
	if _, err := os.Stat(sysDir); os.IsNotExist(err) {
		br.State = "missing"
		return
	}
	if op, err := os.ReadFile(filepath.Join(sysDir, "operstate")); err == nil {
		s := strings.TrimSpace(string(op))
		if s == "up" || s == "unknown" {
			br.State = "up"
		} else {
			br.State = "down"
		}
	} else {
		br.State = "up"
	}
	if rx, err := os.ReadFile(filepath.Join(sysDir, "statistics/rx_bytes")); err == nil {
		br.RxBytesPerSec, _ = strconv.ParseUint(strings.TrimSpace(string(rx)), 10, 64)
	}
	if tx, err := os.ReadFile(filepath.Join(sysDir, "statistics/tx_bytes")); err == nil {
		br.TxBytesPerSec, _ = strconv.ParseUint(strings.TrimSpace(string(tx)), 10, 64)
	}
	if vf, err := os.ReadFile(filepath.Join(sysDir, "bridge/vlan_filtering")); err == nil {
		br.VLANFiltering = strings.TrimSpace(string(vf)) == "1"
	}
	for _, sl := range br.Slaves {
		if spRaw, err := os.ReadFile(filepath.Join("/sys/class/net", sl, "speed")); err == nil {
			if sp, err := strconv.Atoi(strings.TrimSpace(string(spRaw))); err == nil && sp > br.SpeedMbps {
				br.SpeedMbps = sp
			}
		}
	}
}

// CreateBridge creates a Proxmox-style VLAN-aware Linux bridge and attaches optional physical/bond uplinks.
func (m *Manager) CreateBridge(req CreateBridgeRequest) (VMBridge, error) {
	m.mu.Lock()
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = m.nextBridgeNameLocked()
	}
	if !validBridgeNameRe.MatchString(name) {
		m.mu.Unlock()
		return VMBridge{}, fmt.Errorf("invalid bridge name %q (must be vmbr0..vmbr999 or br0..br999)", name)
	}
	m.mu.Unlock()
	for _, existing := range m.ListBridges() {
		if existing.Name == name {
			return VMBridge{}, fmt.Errorf("bridge %s already exists", name)
		}
	}

	brType := strings.ToLower(strings.TrimSpace(req.Type))
	if brType == "" {
		if len(req.Slaves) > 0 {
			brType = "external"
		} else {
			brType = "internal"
		}
	}
	if brType == "external" && len(req.Slaves) == 0 {
		return VMBridge{}, errors.New("external virtual switch requires at least one physical NIC or bond interface")
	}
	if req.DefaultVLAN < 0 || req.DefaultVLAN > 4094 {
		return VMBridge{}, errors.New("VLAN ID must be between 1 and 4094")
	}
	vlanFilter := true
	if req.VLANFiltering != nil {
		vlanFilter = *req.VLANFiltering
	}
	disp := strings.TrimSpace(req.DisplayName)
	if disp == "" {
		disp = name
	}

	br := VMBridge{
		Name:          name,
		DisplayName:   disp,
		NodeID:        m.nodeID,
		NodeName:      m.nodeID,
		Type:          brType,
		Slaves:        append([]string(nil), req.Slaves...),
		VLANFiltering: vlanFilter,
		DefaultVLAN:   req.DefaultVLAN,
		IPv4Mode:      "none",
		MTU:           req.MTU,
		Comment:       strings.TrimSpace(req.Comment),
	}
	if err := m.upsertSystemBridge(context.Background(), &br); err != nil {
		return VMBridge{}, err
	}
	EnsureVMBridgeForwarding()

	m.mu.Lock()
	m.bridges[br.Name] = &br
	if m.settings.DefaultBridge == "" {
		m.settings.DefaultBridge = br.Name
		_ = m.store.SaveSettings(m.settings)
	}
	cp := cloneBridgesMap(m.bridges)
	m.mu.Unlock()
	_ = m.store.SaveBridges(cp)

	enrichBridgeLiveState(&br)
	return br, nil
}

// UpdateBridge updates an existing system/VMM bridge configuration.
func (m *Manager) UpdateBridge(name string, req CreateBridgeRequest) (VMBridge, error) {
	name = strings.TrimSpace(name)
	if !validBridgeNameRe.MatchString(name) {
		return VMBridge{}, fmt.Errorf("invalid bridge name %q", name)
	}
	vlanFilter := true
	if req.VLANFiltering != nil {
		vlanFilter = *req.VLANFiltering
	}
	brType := strings.ToLower(strings.TrimSpace(req.Type))
	if brType == "" {
		if len(req.Slaves) > 0 {
			brType = "external"
		} else {
			brType = "internal"
		}
	}
	disp := strings.TrimSpace(req.DisplayName)
	if disp == "" {
		disp = name
	}
	br := VMBridge{
		Name:          name,
		DisplayName:   disp,
		NodeID:        m.nodeID,
		NodeName:      m.nodeID,
		Type:          brType,
		Slaves:        append([]string(nil), req.Slaves...),
		VLANFiltering: vlanFilter,
		DefaultVLAN:   req.DefaultVLAN,
		MTU:           req.MTU,
		Comment:       strings.TrimSpace(req.Comment),
	}
	if err := m.upsertSystemBridge(context.Background(), &br); err != nil {
		return VMBridge{}, err
	}
	EnsureVMBridgeForwarding()

	m.mu.Lock()
	m.bridges[name] = &br
	cp := cloneBridgesMap(m.bridges)
	m.mu.Unlock()
	_ = m.store.SaveBridges(cp)
	enrichBridgeLiveState(&br)
	return br, nil
}

// DeleteBridge removes a Linux bridge from both system network-config and VMM when no VM NICs reference it.
func (m *Manager) DeleteBridge(name string) error {
	m.mu.Lock()
	for _, v := range m.vms {
		for _, nic := range v.Hardware.Networks {
			if nic.Bridge == name {
				m.mu.Unlock()
				return fmt.Errorf("bridge %s is attached to VM %q", name, v.Name)
			}
		}
	}
	delete(m.bridges, name)
	if m.settings.DefaultBridge == name {
		m.settings.DefaultBridge = ""
		_ = m.store.SaveSettings(m.settings)
	}
	cp := cloneBridgesMap(m.bridges)
	m.mu.Unlock()

	if err := m.deleteSystemBridge(context.Background(), name); err != nil {
		return err
	}
	return m.store.SaveBridges(cp)
}

func cloneBridgesMap(in map[string]*VMBridge) map[string]*VMBridge {
	out := make(map[string]*VMBridge, len(in))
	for k, v := range in {
		cp := *v
		cp.Slaves = append([]string(nil), v.Slaves...)
		out[k] = &cp
	}
	return out
}

func applyLinuxBridge(br *VMBridge) error {
	_ = exec.Command("modprobe", "bridge").Run()
	_ = exec.Command("modprobe", "8021q").Run()

	if _, err := os.Stat(filepath.Join("/sys/class/net", br.Name)); os.IsNotExist(err) {
		if out, err := exec.Command("ip", "link", "add", br.Name, "type", "bridge", "forward_delay", "0", "stp_state", "0").CombinedOutput(); err != nil {
			return fmt.Errorf("create bridge %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
		}
	}
	if br.MTU >= 576 {
		if out, err := exec.Command("ip", "link", "set", "dev", br.Name, "mtu", strconv.Itoa(br.MTU)).CombinedOutput(); err != nil {
			return fmt.Errorf("set mtu on %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
		}
	}
	if br.VLANFiltering {
		if out, err := exec.Command("ip", "link", "set", "dev", br.Name, "type", "bridge", "vlan_filtering", "1").CombinedOutput(); err != nil {
			return fmt.Errorf("enable vlan_filtering on %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := exec.Command("ip", "link", "set", "dev", br.Name, "up").CombinedOutput(); err != nil {
		return fmt.Errorf("bring up bridge %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
	}
	if br.VLANFiltering {
		if out, err := exec.Command("bridge", "vlan", "add", "vid", "1", "dev", br.Name, "self", "pvid", "untagged").CombinedOutput(); err != nil {
			return fmt.Errorf("configure bridge self vlan on %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
		}
	}

	for _, sl := range br.Slaves {
		sl = strings.TrimSpace(sl)
		if sl == "" {
			continue
		}
		if out, err := exec.Command("ip", "link", "set", sl, "master", br.Name).CombinedOutput(); err != nil {
			return fmt.Errorf("attach %s to %s: %w (%s)", sl, br.Name, err, strings.TrimSpace(string(out)))
		}
		if out, err := exec.Command("ip", "link", "set", sl, "up").CombinedOutput(); err != nil {
			return fmt.Errorf("bring up slave %s: %w (%s)", sl, err, strings.TrimSpace(string(out)))
		}
		if br.VLANFiltering {
			if out, err := exec.Command("bridge", "vlan", "add", "vid", "1", "dev", sl, "pvid", "untagged").CombinedOutput(); err != nil {
				return fmt.Errorf("configure vlan 1 on %s: %w (%s)", sl, err, strings.TrimSpace(string(out)))
			}
			if out, err := exec.Command("bridge", "vlan", "add", "vid", "2-4094", "dev", sl).CombinedOutput(); err != nil {
				return fmt.Errorf("configure vlan trunk on %s: %w (%s)", sl, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

// ReconcileBridges migrates any legacy VM bridges into system network-config and ensures bridge forwarding.
func (m *Manager) ReconcileBridges() {
	m.mu.RLock()
	list := make([]VMBridge, 0, len(m.bridges))
	for _, br := range m.bridges {
		cp := *br
		list = append(list, cp)
	}
	m.mu.RUnlock()
	if sysOv, err := m.fetchSystemNetworkOverview(context.Background()); err == nil && sysOv != nil {
		existing := map[string]bool{}
		var bridgeNames []string
		for _, iface := range sysOv.Config.Interfaces {
			existing[iface.Name] = true
			if iface.Kind == "bridge" {
				bridgeNames = append(bridgeNames, iface.Name)
			}
		}
		for i := range list {
			if !existing[list[i].Name] {
				if uerr := m.upsertSystemBridge(context.Background(), &list[i]); uerr != nil {
					m.appendLog("Warning", "SYSTEM", "", fmt.Sprintf("Failed to sync bridge %s: %v", list[i].Name, uerr))
				}
				bridgeNames = append(bridgeNames, list[i].Name)
			}
		}
		EnsureVMBridgeForwardingFor(bridgeNames)
		m.reconcileRunningVMTaps()
		return
	}
	var bridgeNames []string
	for i := range list {
		bridgeNames = append(bridgeNames, list[i].Name)
		if err := applyLinuxBridge(&list[i]); err != nil {
			m.appendLog("Warning", "SYSTEM", "", fmt.Sprintf("Failed to reconcile bridge %s: %v", list[i].Name, err))
		}
	}
	EnsureVMBridgeForwardingFor(bridgeNames)
	m.reconcileRunningVMTaps()
}

// ResolveBridge resolves a bridge by name from unified system network + VMM metadata + live sysfs.
func (m *Manager) ResolveBridge(name string) *VMBridge {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	for _, br := range m.ListBridges() {
		if br.Name == name {
			cp := br
			return &cp
		}
	}
	sysDir := filepath.Join("/sys/class/net", name)
	if _, err := os.Stat(filepath.Join(sysDir, "bridge")); err == nil {
		br := VMBridge{
			Name:          name,
			DisplayName:   name,
			NodeID:        m.nodeID,
			NodeName:      m.nodeID,
			Type:          "internal",
			VLANFiltering: true,
		}
		m.mu.RLock()
		if meta := m.bridges[name]; meta != nil {
			if meta.DisplayName != "" {
				br.DisplayName = meta.DisplayName
			}
			br.DefaultVLAN = meta.DefaultVLAN
			br.Comment = meta.Comment
		}
		m.mu.RUnlock()
		if entries, rerr := os.ReadDir(filepath.Join(sysDir, "brif")); rerr == nil {
			for _, ent := range entries {
				port := strings.TrimSpace(ent.Name())
				if port == "" || isVirtualTapOrVethPort(port) {
					continue
				}
				br.Slaves = append(br.Slaves, port)
			}
			if len(br.Slaves) > 0 {
				br.Type = "external"
			}
		}
		if rawMTU, merr := os.ReadFile(filepath.Join(sysDir, "mtu")); merr == nil {
			br.MTU, _ = strconv.Atoi(strings.TrimSpace(string(rawMTU)))
		}
		enrichBridgeLiveState(&br)
		return &br
	}
	return nil
}

func isVirtualTapOrVethPort(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, p := range []string{"tap", "vnet", "veth", "macvtap", "ipvtap"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func isDockerManagedBridge(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "docker0" || strings.HasPrefix(lower, "docker") || strings.HasPrefix(lower, "veth") || strings.HasPrefix(lower, "virbr") {
		return true
	}
	if strings.HasPrefix(lower, "br-") && len(lower) >= 15 {
		return true
	}
	return false
}

// EnsureVMBridgeForwarding ensures Docker's FORWARD DROP + br_netfilter never drops L2 traffic on vmbr* bridges.
func EnsureVMBridgeForwarding() {
	EnsureVMBridgeForwardingFor(nil)
}

// EnsureVMBridgeForwardingFor ensures L2 forwarding across vmbr+ and all explicitly configured bridges (e.g. br0).
func EnsureVMBridgeForwardingFor(bridgeNames []string) {
	script := `table bridge puqnas_vm_fwd
delete table bridge puqnas_vm_fwd
table bridge puqnas_vm_fwd {
  chain forward {
    type filter hook forward priority -10; policy accept;
  }
}
`
	if nftBin, err := exec.LookPath("nft"); err == nil {
		cmd := exec.Command(nftBin, "-f", "-")
		cmd.Stdin = strings.NewReader(script)
		_ = cmd.Run()
	}
	// If iptables DOCKER-USER chain exists, allow vmbr* and configured bridge L2 frames cleanly.
	if ipt, err := exec.LookPath("iptables"); err == nil {
		patterns := []string{"vmbr+"}
		seen := map[string]bool{"vmbr+": true}
		for _, bn := range bridgeNames {
			bn = strings.TrimSpace(bn)
			if bn != "" && !seen[bn] {
				seen[bn] = true
				patterns = append(patterns, bn)
			}
		}
		for _, p := range patterns {
			if exec.Command(ipt, "-C", "DOCKER-USER", "-i", p, "-j", "ACCEPT").Run() != nil {
				_ = exec.Command(ipt, "-I", "DOCKER-USER", "1", "-i", p, "-j", "ACCEPT").Run()
			}
			if exec.Command(ipt, "-C", "DOCKER-USER", "-o", p, "-j", "ACCEPT").Run() != nil {
				_ = exec.Command(ipt, "-I", "DOCKER-USER", "1", "-o", p, "-j", "ACCEPT").Run()
			}
		}
	}
}

// TapName returns the deterministic tap interface name for a VM NIC (fits Linux 15-char IFNAMSIZ).
func TapName(vmUUID string, nicIndex int) string {
	return fmt.Sprintf("tap%si%d", shortVMUUID(vmUUID), nicIndex)
}

// ApplyTapQoS applies bidirectional Linux tc bandwidth limiting (egress tbf + ingress police) on a tap interface.
func ApplyTapQoS(tap string, rateLimitMBps float64) error {
	if strings.TrimSpace(tap) == "" {
		return nil
	}
	tcBin, err := exec.LookPath("tc")
	if err != nil {
		return nil
	}
	_ = exec.Command(tcBin, "qdisc", "del", "dev", tap, "root").Run()
	_ = exec.Command(tcBin, "qdisc", "del", "dev", tap, "ingress").Run()
	if rateLimitMBps <= 0 {
		return nil
	}
	rateKbit := int64(rateLimitMBps * 8000)
	if rateKbit < 8 {
		rateKbit = 8
	}
	burstKB := int64(rateLimitMBps * 1024)
	if burstKB < 32 {
		burstKB = 32
	}
	rateArg := fmt.Sprintf("%dkbit", rateKbit)
	burstArg := fmt.Sprintf("%dkb", burstKB)

	// Host -> VM (tap egress)
	if out, err := exec.Command(tcBin, "qdisc", "add", "dev", tap, "root", "tbf", "rate", rateArg, "burst", burstArg, "latency", "50ms").CombinedOutput(); err != nil {
		return fmt.Errorf("tc egress tbf on %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
	}
	// VM -> Host (tap ingress policer)
	if out, err := exec.Command(tcBin, "qdisc", "add", "dev", tap, "handle", "ffff:", "ingress").CombinedOutput(); err != nil {
		return fmt.Errorf("tc ingress qdisc on %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command(tcBin, "filter", "add", "dev", tap, "parent", "ffff:", "protocol", "all", "u32", "match", "u32", "0", "0", "police", "rate", rateArg, "burst", burstArg, "drop", "flowid", ":1").CombinedOutput(); err != nil {
		return fmt.Errorf("tc ingress police on %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureBridgeReadyForTap(br *VMBridge, requireVLANFiltering bool) error {
	if br == nil || strings.TrimSpace(br.Name) == "" {
		return errors.New("bridge is required")
	}
	sysDir := filepath.Join("/sys/class/net", br.Name)
	if _, err := os.Stat(filepath.Join(sysDir, "bridge")); err != nil {
		return fmt.Errorf("bridge %q does not exist on host", br.Name)
	}
	_ = exec.Command("ip", "link", "set", "dev", br.Name, "type", "bridge", "forward_delay", "0", "stp_state", "0").Run()
	_ = exec.Command("ip", "link", "set", "dev", br.Name, "up").Run()
	EnsureVMBridgeForwardingFor([]string{br.Name})

	vfRaw, _ := os.ReadFile(filepath.Join(sysDir, "bridge/vlan_filtering"))
	vfEnabled := strings.TrimSpace(string(vfRaw)) == "1"
	if requireVLANFiltering && !vfEnabled {
		if out, err := exec.Command("ip", "link", "set", "dev", br.Name, "type", "bridge", "vlan_filtering", "1").CombinedOutput(); err != nil {
			return fmt.Errorf("enable vlan_filtering on %s: %w (%s)", br.Name, err, strings.TrimSpace(string(out)))
		}
		_ = exec.Command("bridge", "vlan", "add", "vid", "1", "dev", br.Name, "self", "pvid", "untagged").Run()
		if entries, rerr := os.ReadDir(filepath.Join(sysDir, "brif")); rerr == nil {
			for _, ent := range entries {
				port := strings.TrimSpace(ent.Name())
				if port == "" {
					continue
				}
				if isVirtualTapOrVethPort(port) {
					if out, verr := exec.Command("bridge", "vlan", "show", "dev", port).Output(); verr == nil && !strings.Contains(string(out), "PVID") {
						_ = exec.Command("bridge", "vlan", "add", "vid", "1", "dev", port, "pvid", "untagged").Run()
					}
					continue
				}
				_ = exec.Command("bridge", "vlan", "add", "vid", "1", "dev", port, "pvid", "untagged").Run()
				_ = exec.Command("bridge", "vlan", "add", "vid", "2-4094", "dev", port).Run()
			}
		}
	}
	return nil
}

func clearTapBridgeVLANs(tap string) {
	if out, err := exec.Command("bridge", "-j", "vlan", "show", "dev", tap).Output(); err == nil {
		var entries []struct {
			VLANs []struct {
				VLAN    int `json:"vlan"`
				VLANEnd int `json:"vlanEnd"`
			} `json:"vlans"`
		}
		if json.Unmarshal(out, &entries) == nil && len(entries) > 0 {
			for _, e := range entries {
				for _, v := range e.VLANs {
					if v.VLANEnd > v.VLAN && v.VLAN > 0 {
						_ = exec.Command("bridge", "vlan", "del", "vid", fmt.Sprintf("%d-%d", v.VLAN, v.VLANEnd), "dev", tap).Run()
					} else if v.VLAN > 0 {
						_ = exec.Command("bridge", "vlan", "del", "vid", strconv.Itoa(v.VLAN), "dev", tap).Run()
					}
				}
			}
			return
		}
	}
	_ = exec.Command("bridge", "vlan", "del", "vid", "1", "dev", tap).Run()
	_ = exec.Command("bridge", "vlan", "del", "vid", "2-4094", "dev", tap).Run()
}

func configureTapAttachment(tap string, br *VMBridge, nic VMNIC) error {
	effMTU := nic.MTU
	if effMTU < 576 && br != nil && br.MTU >= 576 {
		effMTU = br.MTU
	}
	if effMTU >= 576 {
		_ = exec.Command("ip", "link", "set", "dev", tap, "mtu", strconv.Itoa(effMTU)).Run()
	}

	if nic.Disconnected || strings.TrimSpace(nic.Bridge) == "" {
		_ = exec.Command("ip", "link", "set", "dev", tap, "nomaster").Run()
		if out, err := exec.Command("ip", "link", "set", "dev", tap, "up").CombinedOutput(); err != nil {
			return fmt.Errorf("bring up %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
		}
		_ = ApplyTapQoS(tap, nic.RateLimitMBps)
		return nil
	}

	if br == nil {
		return fmt.Errorf("bridge %q does not exist; configure or select an active bridge", nic.Bridge)
	}
	needVLAN := nic.VLANTag > 0 || br.DefaultVLAN > 0
	if err := ensureBridgeReadyForTap(br, needVLAN); err != nil {
		return err
	}
	if out, err := exec.Command("ip", "link", "set", "dev", tap, "master", br.Name).CombinedOutput(); err != nil {
		return fmt.Errorf("attach %s to %s: %w (%s)", tap, br.Name, err, strings.TrimSpace(string(out)))
	}

	vfRaw, _ := os.ReadFile(filepath.Join("/sys/class/net", br.Name, "bridge/vlan_filtering"))
	if strings.TrimSpace(string(vfRaw)) == "1" || br.VLANFiltering {
		vid := nic.VLANTag
		if vid <= 0 && br.DefaultVLAN > 0 {
			vid = br.DefaultVLAN
		}
		if vid <= 0 {
			vid = 1
		}
		clearTapBridgeVLANs(tap)
		if out, err := exec.Command("bridge", "vlan", "add", "vid", strconv.Itoa(vid), "dev", tap, "pvid", "untagged").CombinedOutput(); err != nil {
			return fmt.Errorf("set VLAN %d on %s: %w (%s)", vid, tap, err, strings.TrimSpace(string(out)))
		}
	}

	if out, err := exec.Command("ip", "link", "set", "dev", tap, "up").CombinedOutput(); err != nil {
		return fmt.Errorf("bring up %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
	}
	_ = ApplyTapQoS(tap, nic.RateLimitMBps)
	return nil
}

// SetupTap creates tap<short8>i<n>, attaches it to bridgeName, applies 802.1Q VLAN tagging, MTU, and tc QoS if configured.
func SetupTap(vmUUID string, nicIndex int, br *VMBridge, nic VMNIC) (string, error) {
	tap := TapName(vmUUID, nicIndex)
	_ = exec.Command("ip", "link", "del", tap).Run()
	addArgs := []string{"tuntap", "add", "dev", tap, "mode", "tap"}
	if nic.Multiqueues > 1 {
		addArgs = append(addArgs, "multi_queue")
	}
	if out, err := exec.Command("ip", addArgs...).CombinedOutput(); err != nil {
		if nic.Multiqueues > 1 {
			if out2, err2 := exec.Command("ip", "tuntap", "add", "dev", tap, "mode", "tap").CombinedOutput(); err2 != nil {
				return "", fmt.Errorf("create tap %s: %w (%s)", tap, err2, strings.TrimSpace(string(out2)))
			}
		} else {
			return "", fmt.Errorf("create tap %s: %w (%s)", tap, err, strings.TrimSpace(string(out)))
		}
	}
	if err := configureTapAttachment(tap, br, nic); err != nil {
		_ = exec.Command("ip", "link", "del", tap).Run()
		return "", err
	}
	return tap, nil
}

// ReconfigureTapLive updates bridge attachment, 802.1Q VLAN tag, link state, and QoS in-place without recreating the tap FD.
func ReconfigureTapLive(vmUUID string, nicIndex int, br *VMBridge, nic VMNIC) error {
	tap := TapName(vmUUID, nicIndex)
	if _, err := os.Stat(filepath.Join("/sys/class/net", tap)); err != nil {
		return fmt.Errorf("tap interface %s does not exist", tap)
	}
	return configureTapAttachment(tap, br, nic)
}

func (m *Manager) reconcileRunningVMTaps() {
	m.runMu.RLock()
	runningIDs := make([]string, 0, len(m.running))
	for id, rs := range m.running {
		if rs != nil && (rs.Status == "running" || rs.Status == "paused") {
			runningIDs = append(runningIDs, id)
		}
	}
	m.runMu.RUnlock()

	for _, id := range runningIDs {
		m.mu.RLock()
		cfg := cloneVMConfig(m.vms[id])
		m.mu.RUnlock()
		if cfg == nil {
			continue
		}
		for idx, nic := range cfg.Hardware.Networks {
			if nic.Disconnected || strings.TrimSpace(nic.Bridge) == "" {
				continue
			}
			tap := TapName(id, idx)
			if _, err := os.Stat(filepath.Join("/sys/class/net", tap)); err != nil {
				continue
			}
			masterTarget, err := filepath.EvalSymlinks(filepath.Join("/sys/class/net", tap, "master"))
			if err == nil && filepath.Base(masterTarget) == nic.Bridge {
				continue
			}
			if br := m.ResolveBridge(nic.Bridge); br != nil {
				if rerr := ReconfigureTapLive(id, idx, br, nic); rerr != nil {
					m.appendLog("Warning", "SYSTEM", id, fmt.Sprintf("Failed to reattach %s to %s: %v", tap, nic.Bridge, rerr))
				}
			}
		}
	}
}

// TeardownTap removes tap<short8>i<n>.
func TeardownTap(vmUUID string, nicIndex int) {
	TeardownTapByName(TapName(vmUUID, nicIndex))
}

// TeardownTapByName removes an arbitrary tap interface by name.
func TeardownTapByName(tap string) {
	if strings.TrimSpace(tap) == "" {
		return
	}
	_ = exec.Command("ip", "link", "set", tap, "down").Run()
	_ = exec.Command("ip", "link", "del", tap).Run()
}
