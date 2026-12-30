// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	networkVaultFile          = "network-config.json"
	defaultNetRollbackTimeout = 30 * time.Second
)

var validBondModes = map[string]bool{
	"balance-rr":    true,
	"active-backup": true,
	"balance-xor":   true,
	"broadcast":     true,
	"802.3ad":       true,
	"balance-tlb":   true,
	"balance-alb":   true,
}

// NetworkInterfaceConfig persists user settings for a physical, bond, or bridge interface.
type NetworkInterfaceConfig struct {
	Name               string   `json:"name"`
	Kind               string   `json:"kind"` // physical | bond | bridge
	BondMode           string   `json:"bond_mode,omitempty"`
	BondXmitHashPolicy string   `json:"bond_xmit_hash_policy,omitempty"` // layer2 | layer2+3 | layer3+4
	BondLACPRate       string   `json:"bond_lacp_rate,omitempty"`        // fast | slow
	Slaves             []string `json:"slaves,omitempty"`
	IPv4Mode          string   `json:"ipv4_mode"` // dhcp | manual
	IPv4Address       string   `json:"ipv4_address,omitempty"`
	IPv4Netmask       string   `json:"ipv4_netmask,omitempty"`
	IPv4Gateway       string   `json:"ipv4_gateway,omitempty"`
	IPv4DNS           string   `json:"ipv4_dns,omitempty"`
	SetDefaultGateway bool     `json:"set_default_gateway,omitempty"`
	ManualMTU         bool     `json:"manual_mtu,omitempty"`
	MTU               int      `json:"mtu,omitempty"`
	VLANEnabled       bool     `json:"vlan_enabled,omitempty"`
	VLANID            int      `json:"vlan_id,omitempty"`
	VLANFiltering     bool     `json:"vlan_filtering,omitempty"`
	IPv6Mode          string   `json:"ipv6_mode,omitempty"` // off | auto | manual
	IPv6Address       string   `json:"ipv6_address,omitempty"`
	IPv6PrefixLen     int      `json:"ipv6_prefix_len,omitempty"`
	IPv6Gateway       string   `json:"ipv6_gateway,omitempty"`
	IPv6DNS           string   `json:"ipv6_dns,omitempty"`
	IPv6DefaultGW     bool     `json:"ipv6_default_gateway,omitempty"`
	Dot1XEnabled      bool     `json:"dot1x_enabled,omitempty"`
	Dot1XAuth         string   `json:"dot1x_auth,omitempty"`
	Dot1XUsername     string   `json:"dot1x_username,omitempty"`
	Dot1XPassword     string   `json:"dot1x_password,omitempty"`
}

// StaticRouteConfig models one persisted IPv4 static route entry.
type StaticRouteConfig struct {
	ID          string `json:"id"`
	Destination string `json:"destination"`
	Netmask     string `json:"netmask"`
	Gateway     string `json:"gateway"`
	Interface   string `json:"interface"`
	Metric      int    `json:"metric"`
	Enabled     bool   `json:"enabled"`
}

// NetworkConfig stores system-wide hostname, DNS, HTTP proxy, interface definitions, and static routes.
type NetworkConfig struct {
	Hostname                string                   `json:"hostname"`
	DefaultGatewayInterface string                   `json:"default_gateway_interface,omitempty"`
	ManualDNS               bool                     `json:"manual_dns,omitempty"`
	PreferredDNS            string                   `json:"preferred_dns,omitempty"`
	AlternativeDNS          string                   `json:"alternative_dns,omitempty"`
	ProxyEnabled            bool                     `json:"proxy_enabled,omitempty"`
	ProxyAddress            string                   `json:"proxy_address,omitempty"`
	ProxyPort               int                      `json:"proxy_port,omitempty"`
	ProxyBypassLocal        bool                     `json:"proxy_bypass_local,omitempty"`
	Interfaces              []NetworkInterfaceConfig `json:"interfaces"`
	StaticRoutes            []StaticRouteConfig      `json:"static_routes"`
}

// LiveInterfaceInfo combines Linux kernel interface state with configured PUQ-NAS metadata.
type LiveInterfaceInfo struct {
	Name        string                 `json:"name"`
	Index       int                    `json:"index"`
	MAC         string                 `json:"mac"`
	State       string                 `json:"state"` // up | down
	MTU         int                    `json:"mtu"`
	SpeedMbps   int                    `json:"speed_mbps"`
	Duplex      string                 `json:"duplex,omitempty"`
	Kind        string                 `json:"kind"` // physical | bond | bridge | virtual
	IPv4        []string               `json:"ipv4"`
	IPv6        []string               `json:"ipv6"`
	Netmask     string                 `json:"netmask,omitempty"`
	Gateway     string                 `json:"gateway,omitempty"`
	IsDefaultGW      bool                   `json:"is_default_gw"`
	Configured       bool                   `json:"configured"`
	BondHashPolicy   string                 `json:"bond_hash_policy,omitempty"`
	BondLACPRate     string                 `json:"bond_lacp_rate,omitempty"`
	LACPPartnerCount int                    `json:"lacp_partner_count,omitempty"`
	DHCPLeaseActive  bool                   `json:"dhcp_lease_active,omitempty"`
	Config           NetworkInterfaceConfig `json:"config"`
}

// NetworkOverview is returned by GET /api/v1/system/network.
type NetworkOverview struct {
	Config           NetworkConfig       `json:"config"`
	Interfaces       []LiveInterfaceInfo `json:"interfaces"`
	Routes           []system.RouteEntry `json:"routes"`
	DefaultGateway   string              `json:"default_gateway,omitempty"`
	DefaultGWDev     string              `json:"default_gw_dev,omitempty"`
	IPv6DefaultGW    string              `json:"ipv6_default_gateway,omitempty"`
	PendingConfirm   bool                `json:"pending_confirm"`
	PendingID        string              `json:"pending_id,omitempty"`
	RollbackDeadline string              `json:"rollback_deadline,omitempty"`
	RollbackSeconds  int                 `json:"rollback_seconds,omitempty"`
}

// NetworkApplyResult summarizes the outcome of PUT /api/v1/system/network.
type NetworkApplyResult struct {
	Applied          bool   `json:"applied"`
	PendingConfirm   bool   `json:"pending_confirm"`
	PendingID        string `json:"pending_id,omitempty"`
	RollbackDeadline string `json:"rollback_deadline,omitempty"`
	RollbackSeconds  int    `json:"rollback_seconds,omitempty"`
	Message          string `json:"message"`
}

type pendingNetworkApply struct {
	id       string
	prevCfg  NetworkConfig
	nextCfg  NetworkConfig
	deadline time.Time
	timer    *time.Timer
}

func defaultNetworkConfig(hostname string) NetworkConfig {
	h := strings.TrimSpace(hostname)
	if h == "" {
		h = "puqnas"
	}
	return NetworkConfig{
		Hostname:     h,
		ProxyPort:    80,
		Interfaces:   []NetworkInterfaceConfig{},
		StaticRoutes: []StaticRouteConfig{},
	}
}

func cloneNetworkConfig(in NetworkConfig) NetworkConfig {
	cp := in
	if in.Interfaces != nil {
		cp.Interfaces = make([]NetworkInterfaceConfig, len(in.Interfaces))
		for i, iface := range in.Interfaces {
			cp.Interfaces[i] = iface
			if iface.Slaves != nil {
				cp.Interfaces[i].Slaves = append([]string(nil), iface.Slaves...)
			}
		}
	} else {
		cp.Interfaces = []NetworkInterfaceConfig{}
	}
	if in.StaticRoutes != nil {
		cp.StaticRoutes = append([]StaticRouteConfig(nil), in.StaticRoutes...)
	} else {
		cp.StaticRoutes = []StaticRouteConfig{}
	}
	return cp
}

func isValidIPv4(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	return ip != nil && ip.To4() != nil
}

func isValidIPv6(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	return ip != nil && ip.To4() == nil && ip.To16() != nil
}

func isValidIPv4Mask(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	ones, bits := net.IPMask(v4).Size()
	return bits == 32 && ones > 0 && ones <= 32
}

func maskToCIDR(maskStr string) int {
	ip := net.ParseIP(strings.TrimSpace(maskStr))
	if ip == nil {
		return 24
	}
	v4 := ip.To4()
	if v4 == nil {
		return 24
	}
	ones, bits := net.IPMask(v4).Size()
	if bits != 32 || ones <= 0 {
		return 24
	}
	return ones
}

func cidrToMask(ones int) string {
	if ones <= 0 || ones > 32 {
		return ""
	}
	m := net.CIDRMask(ones, 32)
	return fmt.Sprintf("%d.%d.%d.%d", m[0], m[1], m[2], m[3])
}

func isValidHostname(h string) bool {
	h = strings.TrimSpace(h)
	if len(h) == 0 || len(h) > 63 {
		return false
	}
	if strings.HasPrefix(h, "-") || strings.HasSuffix(h, "-") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return false
	}
	for _, r := range h {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func isValidIfaceName(name string) bool {
	n := strings.TrimSpace(name)
	if len(n) == 0 || len(n) > 15 || n == "lo" {
		return false
	}
	for _, r := range n {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// ValidateNetworkConfig normalizes and validates a candidate NetworkConfig before applying or persisting.
func ValidateNetworkConfig(in NetworkConfig) (NetworkConfig, error) {
	cfg := cloneNetworkConfig(in)
	cfg.Hostname = strings.TrimSpace(cfg.Hostname)
	if cfg.Hostname != "" && !isValidHostname(cfg.Hostname) {
		return cfg, errors.New("invalid server hostname (use letters, digits, hyphens, up to 63 chars)")
	}
	if cfg.ManualDNS {
		if strings.TrimSpace(cfg.PreferredDNS) == "" || (!isValidIPv4(cfg.PreferredDNS) && !isValidIPv6(cfg.PreferredDNS)) {
			return cfg, errors.New("preferred DNS server must be a valid IPv4 or IPv6 address")
		}
		if strings.TrimSpace(cfg.AlternativeDNS) != "" && !isValidIPv4(cfg.AlternativeDNS) && !isValidIPv6(cfg.AlternativeDNS) {
			return cfg, errors.New("alternative DNS server must be a valid IPv4 or IPv6 address")
		}
	}
	if cfg.ProxyEnabled {
		cfg.ProxyAddress = strings.TrimSpace(cfg.ProxyAddress)
		if cfg.ProxyAddress == "" || strings.ContainsAny(cfg.ProxyAddress, " \t\r\n") {
			return cfg, errors.New("proxy server address is required when proxy is enabled")
		}
		if cfg.ProxyPort < 1 || cfg.ProxyPort > 65535 {
			return cfg, errors.New("proxy port must be between 1 and 65535")
		}
	} else if cfg.ProxyPort <= 0 {
		cfg.ProxyPort = 80
	}

	seenIfaces := make(map[string]bool, len(cfg.Interfaces))
	for i := range cfg.Interfaces {
		iface := &cfg.Interfaces[i]
		iface.Name = strings.TrimSpace(iface.Name)
		if !isValidIfaceName(iface.Name) {
			return cfg, fmt.Errorf("invalid network interface name %q", iface.Name)
		}
		if seenIfaces[iface.Name] {
			return cfg, fmt.Errorf("duplicate configuration for interface %q", iface.Name)
		}
		seenIfaces[iface.Name] = true

		switch strings.ToLower(strings.TrimSpace(iface.Kind)) {
		case "", "physical":
			iface.Kind = "physical"
		case "bond":
			iface.Kind = "bond"
			if iface.BondMode == "" {
				iface.BondMode = "802.3ad"
			}
			if !validBondModes[iface.BondMode] {
				return cfg, fmt.Errorf("unsupported bond mode %q", iface.BondMode)
			}
			if iface.BondMode == "802.3ad" || iface.BondMode == "balance-xor" {
				switch strings.TrimSpace(iface.BondXmitHashPolicy) {
				case "", "layer2+3", "layer2", "layer3+4":
					if iface.BondXmitHashPolicy == "" {
						iface.BondXmitHashPolicy = "layer2+3"
					}
				default:
					return cfg, fmt.Errorf("unsupported bond xmit_hash_policy %q", iface.BondXmitHashPolicy)
				}
			}
			if iface.BondMode == "802.3ad" {
				switch strings.TrimSpace(iface.BondLACPRate) {
				case "", "fast", "slow":
					if iface.BondLACPRate == "" {
						iface.BondLACPRate = "fast"
					}
				default:
					return cfg, fmt.Errorf("unsupported bond lacp_rate %q", iface.BondLACPRate)
				}
			}
			if len(iface.Slaves) < 2 {
				return cfg, fmt.Errorf("bond interface %q requires at least 2 member interfaces", iface.Name)
			}
		case "bridge":
			iface.Kind = "bridge"
			// Bridges may have 0 physical member ports (internal L2 VM bridge) or >=1 NIC/bond ports.
		default:
			return cfg, fmt.Errorf("unsupported interface kind %q", iface.Kind)
		}

		switch strings.ToLower(strings.TrimSpace(iface.IPv4Mode)) {
		case "", "dhcp":
			iface.IPv4Mode = "dhcp"
		case "none":
			iface.IPv4Mode = "none"
		case "manual":
			iface.IPv4Mode = "manual"
			if !isValidIPv4(iface.IPv4Address) {
				return cfg, fmt.Errorf("interface %s requires a valid manual IPv4 address", iface.Name)
			}
			if !isValidIPv4Mask(iface.IPv4Netmask) {
				return cfg, fmt.Errorf("interface %s requires a valid IPv4 subnet mask", iface.Name)
			}
			if strings.TrimSpace(iface.IPv4Gateway) != "" && !isValidIPv4(iface.IPv4Gateway) {
				return cfg, fmt.Errorf("interface %s has an invalid IPv4 gateway", iface.Name)
			}
			if strings.TrimSpace(iface.IPv4DNS) != "" && !isValidIPv4(iface.IPv4DNS) {
				return cfg, fmt.Errorf("interface %s has an invalid IPv4 DNS address", iface.Name)
			}
		default:
			return cfg, fmt.Errorf("invalid IPv4 mode %q on %s", iface.IPv4Mode, iface.Name)
		}

		if !iface.ManualMTU && iface.MTU == 0 {
			iface.MTU = 1500
		}
		if iface.MTU < 576 || iface.MTU > 9000 {
			return cfg, fmt.Errorf("MTU on %s must be between 576 and 9000", iface.Name)
		}

		if iface.VLANEnabled {
			if iface.VLANID < 1 || iface.VLANID > 4094 {
				return cfg, fmt.Errorf("VLAN ID on %s must be between 1 and 4094", iface.Name)
			}
		}

		switch strings.ToLower(strings.TrimSpace(iface.IPv6Mode)) {
		case "", "off":
			iface.IPv6Mode = "off"
		case "auto":
			iface.IPv6Mode = "auto"
		case "manual":
			iface.IPv6Mode = "manual"
			if !isValidIPv6(iface.IPv6Address) {
				return cfg, fmt.Errorf("interface %s requires a valid IPv6 address", iface.Name)
			}
			if iface.IPv6PrefixLen < 1 || iface.IPv6PrefixLen > 128 {
				return cfg, fmt.Errorf("interface %s IPv6 prefix length must be between 1 and 128", iface.Name)
			}
			if strings.TrimSpace(iface.IPv6Gateway) != "" && !isValidIPv6(iface.IPv6Gateway) {
				return cfg, fmt.Errorf("interface %s has an invalid IPv6 gateway", iface.Name)
			}
			if strings.TrimSpace(iface.IPv6DNS) != "" && !isValidIPv6(iface.IPv6DNS) {
				return cfg, fmt.Errorf("interface %s has an invalid IPv6 DNS server", iface.Name)
			}
		default:
			return cfg, fmt.Errorf("invalid IPv6 mode %q on %s", iface.IPv6Mode, iface.Name)
		}
	}

	// Promote default gateway from enslaved member ports to their parent bridge/bond,
	// normalize enslaved member ports to ipv4_mode="none" (unless VLAN subinterface is active),
	// or auto-select a manual interface with a configured gateway when DefaultGatewayInterface is empty.
	slaveToMaster := buildSlaveMasterMap(cfg.Interfaces)
	ifaceByName := make(map[string]*NetworkInterfaceConfig, len(cfg.Interfaces))
	for i := range cfg.Interfaces {
		ifaceByName[cfg.Interfaces[i].Name] = &cfg.Interfaces[i]
		if master := slaveToMaster[cfg.Interfaces[i].Name]; master != "" && !cfg.Interfaces[i].VLANEnabled {
			cfg.Interfaces[i].IPv4Mode = "none"
			cfg.Interfaces[i].IPv4Address = ""
			cfg.Interfaces[i].IPv4Netmask = ""
			cfg.Interfaces[i].IPv4Gateway = ""
			cfg.Interfaces[i].IPv4DNS = ""
			cfg.Interfaces[i].SetDefaultGateway = false
		}
	}
	if cfg.DefaultGatewayInterface != "" {
		if master, ok := slaveToMaster[cfg.DefaultGatewayInterface]; ok {
			if mIface := ifaceByName[master]; mIface != nil && mIface.IPv4Mode != "none" {
				cfg.DefaultGatewayInterface = master
				mIface.SetDefaultGateway = true
			} else {
				cfg.DefaultGatewayInterface = ""
			}
		} else if curIface := ifaceByName[cfg.DefaultGatewayInterface]; curIface != nil {
			if curIface.IPv4Mode == "none" {
				cfg.DefaultGatewayInterface = ""
			} else if curIface.Kind == "bridge" && len(curIface.Slaves) == 0 {
				return cfg, fmt.Errorf("bridge %q without member interfaces cannot be used as default gateway interface", curIface.Name)
			}
		}
	}
	physicalCount := 0
	physicalL3Count := 0
	for i := range cfg.Interfaces {
		ic := &cfg.Interfaces[i]
		if ic.Kind == "bridge" && len(ic.Slaves) == 0 && (ic.IPv4Mode == "dhcp" || ic.SetDefaultGateway) {
			return cfg, fmt.Errorf("bridge %q without member interfaces cannot use DHCP or be default gateway", ic.Name)
		}
		if ic.Kind == "physical" {
			physicalCount++
			if ic.IPv4Mode != "none" || slaveToMaster[ic.Name] != "" {
				physicalL3Count++
			}
		}
	}
	if physicalCount > 0 && physicalL3Count == 0 {
		return cfg, errors.New("at least one physical network interface must remain configured or attached to a bridge/bond")
	}
	if cfg.DefaultGatewayInterface == "" {
		for i := range cfg.Interfaces {
			ic := &cfg.Interfaces[i]
			if slaveToMaster[ic.Name] == "" && ic.SetDefaultGateway && ic.IPv4Mode != "none" {
				cfg.DefaultGatewayInterface = ic.Name
				break
			}
		}
	}
	if cfg.DefaultGatewayInterface == "" {
		for i := range cfg.Interfaces {
			ic := &cfg.Interfaces[i]
			if slaveToMaster[ic.Name] == "" && ic.IPv4Mode == "manual" && strings.TrimSpace(ic.IPv4Gateway) != "" {
				cfg.DefaultGatewayInterface = ic.Name
				ic.SetDefaultGateway = true
				break
			}
		}
	}

	for i := range cfg.StaticRoutes {
		rt := &cfg.StaticRoutes[i]
		if !isValidIPv4(rt.Destination) {
			return cfg, fmt.Errorf("static route destination %q is not a valid IPv4 address", rt.Destination)
		}
		if !isValidIPv4Mask(rt.Netmask) {
			return cfg, fmt.Errorf("static route netmask %q is not valid", rt.Netmask)
		}
		if !isValidIPv4(rt.Gateway) {
			return cfg, fmt.Errorf("static route gateway %q is not a valid IPv4 address", rt.Gateway)
		}
		if strings.TrimSpace(rt.Interface) == "" {
			return cfg, errors.New("static route interface is required")
		}
		if rt.Metric < 0 || rt.Metric > 9999 {
			return cfg, errors.New("static route metric must be between 0 and 9999")
		}
		if strings.TrimSpace(rt.ID) == "" {
			rt.ID = fmt.Sprintf("route-%d", i+1)
		}
	}

	return cfg, nil
}

func (m *Manager) loadNetworkConfigLocked() NetworkConfig {
	if m.netCfg != nil {
		return cloneNetworkConfig(*m.netCfg)
	}
	cfg := defaultNetworkConfig(m.hostname)
	shouldCache := false
	if !m.locked && (m.masterKey != "" || m.vaultReadHook != nil) {
		data, err := m.readVaultFileLocked(networkVaultFile)
		if err == nil {
			var parsed NetworkConfig
			if json.Unmarshal(data, &parsed) == nil {
				if parsed.Hostname == "" {
					parsed.Hostname = m.hostname
				}
				cfg = cloneNetworkConfig(parsed)
			}
			shouldCache = true
		} else if errors.Is(err, os.ErrNotExist) {
			shouldCache = true
		}
	}
	if shouldCache {
		m.netCfg = &cfg
	}
	return cloneNetworkConfig(cfg)
}

func detectKernelInterfaceKind(name string) string {
	base := filepath.Join("/sys/class/net", name)
	if _, err := os.Stat(filepath.Join(base, "bonding")); err == nil {
		return "bond"
	}
	if _, err := os.Stat(filepath.Join(base, "bridge")); err == nil {
		return "bridge"
	}
	if _, err := os.Stat(filepath.Join(base, "device")); err == nil {
		return "physical"
	}
	return "virtual"
}

func readSysNetFile(name, rel string) string {
	b, err := os.ReadFile(filepath.Join("/sys/class/net", name, rel))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func collectLiveInterfaces(cfg NetworkConfig) ([]LiveInterfaceInfo, []system.RouteEntry, string, string, string) {
	ifaces, _ := net.Interfaces()
	// Sort strictly by kernel interface index to guarantee natural Linux ordering.
	slices.SortFunc(ifaces, func(a, b net.Interface) int {
		return a.Index - b.Index
	})

	routes := system.ReadIPv4Routes()
	var defGW, defDev string
	for _, rt := range routes {
		if rt.Destination == "0.0.0.0" {
			defGW = rt.Gateway
			defDev = rt.Interface
			break
		}
	}

	cfgMap := make(map[string]NetworkInterfaceConfig, len(cfg.Interfaces))
	for _, c := range cfg.Interfaces {
		cfgMap[c.Name] = c
	}
	slaveToMaster := buildSlaveMasterMap(cfg.Interfaces)

	out := make([]LiveInterfaceInfo, 0, len(ifaces))
	seen := make(map[string]bool, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if system.IsInternalContainerInterface(iface.Name, "/sys") {
			continue
		}
		seen[iface.Name] = true
		var v4s, v6s []string
		var primaryMask string
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet == nil {
				continue
			}
			if v4 := ipNet.IP.To4(); v4 != nil {
				v4s = append(v4s, a.String())
				if primaryMask == "" {
					ones, _ := ipNet.Mask.Size()
					primaryMask = cidrToMask(ones)
				}
			} else if !ipNet.IP.IsLinkLocalUnicast() {
				v6s = append(v6s, a.String())
			}
		}

		state := "down"
		if iface.Flags&net.FlagUp != 0 {
			state = "up"
		}
		if oper := readSysNetFile(iface.Name, "operstate"); oper == "up" {
			state = "up"
		}
		speed := 0
		if spStr := readSysNetFile(iface.Name, "speed"); spStr != "" {
			if n, err := strconv.Atoi(spStr); err == nil && n > 0 {
				speed = n
			}
		}
		duplex := readSysNetFile(iface.Name, "duplex")
		gwForNic := ""
		for _, rt := range routes {
			if rt.Interface == iface.Name && rt.Destination == "0.0.0.0" {
				gwForNic = rt.Gateway
				break
			}
		}

		kind := detectKernelInterfaceKind(iface.Name)
		liveSlaves, liveBondMode := readLiveVirtualDetails(iface.Name, kind)
		isEnslaved := slaveToMaster[iface.Name] != "" || readSysNetFile(iface.Name, "master") != ""
		c, hasCfg := cfgMap[iface.Name]
		if !hasCfg {
			ipv4Mode := "dhcp"
			if isEnslaved {
				ipv4Mode = "none"
			}
			c = NetworkInterfaceConfig{
				Name:              iface.Name,
				Kind:              kind,
				BondMode:          liveBondMode,
				Slaves:            liveSlaves,
				IPv4Mode:          ipv4Mode,
				MTU:               iface.MTU,
				IPv6Mode:          "off",
				SetDefaultGateway: !isEnslaved && iface.Name == defDev,
			}
		} else {
			if c.Kind == "" || (c.Kind == "physical" && (kind == "bond" || kind == "bridge")) {
				c.Kind = kind
			}
			if c.BondMode == "" && liveBondMode != "" {
				c.BondMode = liveBondMode
			}
			if len(c.Slaves) == 0 && len(liveSlaves) > 0 {
				c.Slaves = liveSlaves
			}
			if isEnslaved && !c.VLANEnabled {
				c.IPv4Mode = "none"
				c.SetDefaultGateway = false
			}
		}
		var bondHashPolicy, bondLACPRate string
		var lacpPartnerCount int
		if kind == "bond" {
			if raw := readSysNetFile(iface.Name, "bonding/xmit_hash_policy"); raw != "" {
				bondHashPolicy = strings.Fields(raw)[0]
			}
			if raw := readSysNetFile(iface.Name, "bonding/lacp_rate"); raw != "" {
				bondLACPRate = strings.Fields(raw)[0]
			}
			if raw := readSysNetFile(iface.Name, "bonding/ad_num_ports"); raw != "" {
				lacpPartnerCount, _ = strconv.Atoi(strings.TrimSpace(raw))
			}
		}
		_, dhcpErr := os.Stat(udhcpcPIDPath(iface.Name))
		out = append(out, LiveInterfaceInfo{
			Name:             iface.Name,
			Index:            iface.Index,
			MAC:              iface.HardwareAddr.String(),
			State:            state,
			MTU:              iface.MTU,
			SpeedMbps:        speed,
			Duplex:           duplex,
			Kind:             kind,
			IPv4:             v4s,
			IPv6:             v6s,
			Netmask:          primaryMask,
			Gateway:          gwForNic,
			IsDefaultGW:      iface.Name == defDev,
			Configured:       hasCfg,
			BondHashPolicy:   bondHashPolicy,
			BondLACPRate:     bondLACPRate,
			LACPPartnerCount: lacpPartnerCount,
			DHCPLeaseActive:  dhcpErr == nil,
			Config:           c,
		})
	}

	// Include configured virtual interfaces (e.g., pending bond/bridge in test environments).
	for _, c := range cfg.Interfaces {
		if seen[c.Name] {
			continue
		}
		out = append(out, LiveInterfaceInfo{
			Name:       c.Name,
			Index:      999,
			State:      "down",
			MTU:        c.MTU,
			Kind:       c.Kind,
			Configured: true,
			Config:     c,
		})
	}

	return out, routes, defGW, defDev, "--"
}

func readLiveVirtualDetails(name, kind string) ([]string, string) {
	var slaves []string
	var bondMode string
	switch kind {
	case "bond":
		if raw := readSysNetFile(name, "bonding/slaves"); raw != "" {
			slaves = strings.Fields(raw)
		}
		if rawMode := readSysNetFile(name, "bonding/mode"); rawMode != "" {
			fields := strings.Fields(rawMode)
			if len(fields) > 0 {
				bondMode = fields[0]
			}
		}
	case "bridge":
		slaves = readBridgeUplinkPorts(name, "/sys")
	}
	return slaves, bondMode
}

func readBridgeUplinkPorts(name, sysRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(sysRoot, "class", "net", name, "brif"))
	if err != nil {
		return nil
	}
	var slaves []string
	for _, e := range entries {
		port := strings.TrimSpace(e.Name())
		if port == "" || system.IsInternalContainerInterface(port, sysRoot) {
			continue
		}
		slaves = append(slaves, port)
	}
	slices.Sort(slaves)
	return slaves
}

// DeleteVirtualInterface deletes a kernel bond or bridge interface and removes it from persisted network-config.json.
func (m *Manager) DeleteVirtualInterface(name string) error {
	name = strings.TrimSpace(name)
	if !isValidIfaceName(name) {
		return fmt.Errorf("invalid network interface name %q", name)
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	cfg := m.loadNetworkConfigLocked()
	var cfgKind string
	kept := make([]NetworkInterfaceConfig, 0, len(cfg.Interfaces))
	for _, c := range cfg.Interfaces {
		if c.Name == name {
			cfgKind = c.Kind
			continue
		}
		kept = append(kept, c)
	}
	kernelKind := detectKernelInterfaceKind(name)
	effKind := cfgKind
	if kernelKind == "bond" || kernelKind == "bridge" {
		effKind = kernelKind
	}
	if effKind != "bond" && effKind != "bridge" {
		m.mu.Unlock()
		return fmt.Errorf("only bond or bridge interfaces can be deleted (%s is %s)", name, kernelKind)
	}
	cfg.Interfaces = kept
	if cfg.DefaultGatewayInterface == name {
		cfg.DefaultGatewayInterface = ""
	}
	delHook := m.deleteIfaceHook
	m.mu.Unlock()

	if delHook != nil {
		if err := delHook(name); err != nil {
			return err
		}
	} else if _, statErr := os.Stat(filepath.Join("/sys/class/net", name)); statErr == nil {
		_ = exec.Command("ip", "link", "set", "dev", name, "down").Run()
		if out, err := exec.Command("ip", "link", "del", "dev", name).CombinedOutput(); err != nil {
			return fmt.Errorf("delete interface %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
		}
	}

	return m.persistConfirmedNetwork(cfg)
}

// GetNetworkOverview returns persisted settings, natural Linux interface list, live routes, and rollback timer status.
func (m *Manager) GetNetworkOverview() (NetworkOverview, error) {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return NetworkOverview{}, errors.New("system is locked")
	}
	cfg := m.loadNetworkConfigLocked()
	var pendingConfirm bool
	var pendingID, deadlineStr string
	var remainSec int
	if m.pendingNet != nil {
		pendingConfirm = true
		pendingID = m.pendingNet.id
		deadlineStr = m.pendingNet.deadline.Format(time.RFC3339)
		if sec := int(time.Until(m.pendingNet.deadline).Seconds()); sec > 0 {
			remainSec = sec
		}
		cfg = cloneNetworkConfig(m.pendingNet.nextCfg)
	}
	m.mu.Unlock()

	ifaces, routes, defGW, defDev, v6GW := collectLiveInterfaces(cfg)
	liveByName := make(map[string]LiveInterfaceInfo, len(ifaces))
	for _, li := range ifaces {
		liveByName[li.Name] = li
	}
	for i := range cfg.Interfaces {
		ic := &cfg.Interfaces[i]
		if (ic.Kind == "bridge" || ic.Kind == "bond") && len(ic.Slaves) == 0 {
			if li, ok := liveByName[ic.Name]; ok && len(li.Config.Slaves) > 0 {
				ic.Slaves = append([]string(nil), li.Config.Slaves...)
			}
		}
	}
	enslavedInCfg := buildSlaveMasterMap(cfg.Interfaces)
	for i := range cfg.Interfaces {
		ic := &cfg.Interfaces[i]
		if enslavedInCfg[ic.Name] != "" && !ic.VLANEnabled {
			ic.IPv4Mode = "none"
			ic.SetDefaultGateway = false
		}
	}
	if cfg.DefaultGatewayInterface == "" && defDev != "" {
		cfg.DefaultGatewayInterface = defDev
	}
	return NetworkOverview{
		Config:           cfg,
		Interfaces:       ifaces,
		Routes:           routes,
		DefaultGateway:   defGW,
		DefaultGWDev:     defDev,
		IPv6DefaultGW:    v6GW,
		PendingConfirm:   pendingConfirm,
		PendingID:        pendingID,
		RollbackDeadline: deadlineStr,
		RollbackSeconds:  remainSec,
	}, nil
}

// ApplyNetworkConfig validates and applies network settings, starting a 30s auto-rollback timer when requireConfirm is true.
func (m *Manager) ApplyNetworkConfig(raw NetworkConfig, requireConfirm bool) (NetworkApplyResult, error) {
	cfg, err := ValidateNetworkConfig(raw)
	if err != nil {
		return NetworkApplyResult{}, err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return NetworkApplyResult{}, errors.New("system is locked")
	}
	prevCfg := m.loadNetworkConfigLocked()
	if m.pendingNet != nil && m.pendingNet.timer != nil {
		m.pendingNet.timer.Stop()
		m.pendingNet = nil
	}
	delay := m.networkRollbackDelay
	if delay <= 0 {
		delay = defaultNetRollbackTimeout
	}
	applier := m.applyNetworkHook
	delHook := m.deleteIfaceHook
	m.mu.Unlock()

	if applier == nil && len(cfg.Interfaces) > 0 && len(prevCfg.Interfaces) == 0 {
		liveIfaces, _, _, _, _ := collectLiveInterfaces(prevCfg)
		for _, li := range liveIfaces {
			prevCfg.Interfaces = append(prevCfg.Interfaces, li.Config)
		}
	}

	teardownRemovedVirtualInterfaces(prevCfg, cfg, delHook)
	if err := m.runNetworkApplier(applier, cfg); err != nil {
		// Attempt immediate restore on apply error.
		teardownRemovedVirtualInterfaces(cfg, prevCfg, delHook)
		_ = m.runNetworkApplier(applier, prevCfg)
		return NetworkApplyResult{}, err
	}
	if applier == nil {
		go m.applyPersistedHardwarePowerOnUnlock()
	}

	if !requireConfirm {
		if err := m.persistConfirmedNetwork(cfg); err != nil {
			return NetworkApplyResult{}, err
		}
		return NetworkApplyResult{
			Applied:        true,
			PendingConfirm: false,
			Message:        "Network settings saved and applied.",
		}, nil
	}

	tokBytes := make([]byte, 8)
	_, _ = rand.Read(tokBytes)
	pendingID := hex.EncodeToString(tokBytes)
	deadline := time.Now().UTC().Add(delay)

	m.mu.Lock()
	pend := &pendingNetworkApply{
		id:       pendingID,
		prevCfg:  prevCfg,
		nextCfg:  cloneNetworkConfig(cfg),
		deadline: deadline,
	}
	pend.timer = time.AfterFunc(delay, func() {
		m.autoRollbackPendingNetwork(pendingID)
	})
	m.pendingNet = pend
	m.mu.Unlock()

	return NetworkApplyResult{
		Applied:          true,
		PendingConfirm:   true,
		PendingID:        pendingID,
		RollbackDeadline: deadline.Format(time.RFC3339),
		RollbackSeconds:  int(delay.Seconds()),
		Message:          fmt.Sprintf("Confirm reachability within %d seconds or settings will revert automatically.", int(delay.Seconds())),
	}, nil
}

// ConfirmNetworkConfig cancels the pending 30s auto-rollback timer and permanently saves the configuration to vault.luks.
func (m *Manager) ConfirmNetworkConfig(pendingID string) error {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	if m.pendingNet == nil {
		pid := strings.TrimSpace(pendingID)
		if pid != "" && pid == m.lastConfirmedNetID {
			m.mu.Unlock()
			return nil
		}
		m.mu.Unlock()
		return errors.New("no pending network confirmation found")
	}
	if strings.TrimSpace(pendingID) != "" && m.pendingNet.id != strings.TrimSpace(pendingID) {
		m.mu.Unlock()
		return errors.New("pending network confirmation ID mismatch")
	}
	if m.pendingNet.timer != nil {
		m.pendingNet.timer.Stop()
	}
	confirmedID := m.pendingNet.id
	cfg := cloneNetworkConfig(m.pendingNet.nextCfg)
	m.pendingNet = nil
	m.lastConfirmedNetID = confirmedID
	m.mu.Unlock()

	return m.persistConfirmedNetwork(cfg)
}

// RollbackNetworkConfig immediately reverts an unconfirmed network configuration back to the previous working state.
func (m *Manager) RollbackNetworkConfig(pendingID string) error {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	if m.pendingNet == nil {
		m.mu.Unlock()
		return errors.New("no pending network change to revert")
	}
	if strings.TrimSpace(pendingID) != "" && m.pendingNet.id != strings.TrimSpace(pendingID) {
		m.mu.Unlock()
		return errors.New("pending network rollback ID mismatch")
	}
	if m.pendingNet.timer != nil {
		m.pendingNet.timer.Stop()
	}
	prev := cloneNetworkConfig(m.pendingNet.prevCfg)
	next := cloneNetworkConfig(m.pendingNet.nextCfg)
	m.pendingNet = nil
	applier := m.applyNetworkHook
	delHook := m.deleteIfaceHook
	m.mu.Unlock()

	teardownRemovedVirtualInterfaces(next, prev, delHook)
	return m.runNetworkApplier(applier, prev)
}

func (m *Manager) autoRollbackPendingNetwork(pendingID string) {
	m.mu.Lock()
	if m.pendingNet == nil || m.pendingNet.id != pendingID {
		m.mu.Unlock()
		return
	}
	prev := cloneNetworkConfig(m.pendingNet.prevCfg)
	next := cloneNetworkConfig(m.pendingNet.nextCfg)
	m.pendingNet = nil
	applier := m.applyNetworkHook
	delHook := m.deleteIfaceHook
	m.mu.Unlock()

	log.Printf("puqnas-system: network confirm deadline expired (%s); reverting to previous working network config", pendingID)
	teardownRemovedVirtualInterfaces(next, prev, delHook)
	if err := m.runNetworkApplier(applier, prev); err != nil {
		log.Printf("puqnas-system: network auto-rollback error (%v); triggering DHCP fallback", err)
		_ = runDHCPFallback()
	}
}

func (m *Manager) persistConfirmedNetwork(cfg NetworkConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := m.WriteVaultFile(networkVaultFile, data); err != nil {
		return err
	}

	m.mu.Lock()
	cp := cloneNetworkConfig(cfg)
	m.netCfg = &cp
	if cp.Hostname != "" {
		m.hostname = cp.Hostname
	}
	md0Dir := m.MD0Dir
	nodeID := m.nodeID
	m.mu.Unlock()

	if cp.Hostname != "" && md0Dir != "" {
		syncSystemHostnameToOS(cp.Hostname)
		_ = withMD0RW(md0Dir, func() error {
			sysPath := filepath.Join(md0Dir, "config", "system.json")
			payload := map[string]string{
				"node_id":  nodeID,
				"hostname": cp.Hostname,
			}
			b, _ := json.MarshalIndent(payload, "", "  ")
			return os.WriteFile(sysPath, b, 0o644)
		})
	}
	return nil
}

func (m *Manager) applyPersistedNetworkOnUnlock() {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return
	}
	cfg := m.loadNetworkConfigLocked()
	hasCustom := len(cfg.Interfaces) > 0 || len(cfg.StaticRoutes) > 0 || cfg.ManualDNS || cfg.Hostname != ""
	applier := m.applyNetworkHook
	m.mu.Unlock()

	if !hasCustom {
		return
	}
	if err := m.runNetworkApplier(applier, cfg); err != nil {
		log.Printf("puqnas-system: restore network config on unlock failed: %v", err)
	}
}

func (m *Manager) runNetworkApplier(hook func(NetworkConfig) error, cfg NetworkConfig) error {
	if hook != nil {
		return hook(cloneNetworkConfig(cfg))
	}
	return applyNetworkToOS(cfg)
}

func teardownRemovedVirtualInterfaces(fromCfg, toCfg NetworkConfig, delHook func(string) error) {
	keep := make(map[string]NetworkInterfaceConfig, len(toCfg.Interfaces))
	for _, c := range toCfg.Interfaces {
		keep[c.Name] = c
	}

	// Tear down 802.1Q VLAN subinterfaces that were disabled or removed.
	if delHook == nil {
		for _, fc := range fromCfg.Interfaces {
			if fc.VLANEnabled && fc.VLANID > 0 {
				tc, ok := keep[fc.Name]
				if !ok || !tc.VLANEnabled || tc.VLANID != fc.VLANID {
					vlanDev := fmt.Sprintf("%s.%d", fc.Name, fc.VLANID)
					stopUDHCPC(vlanDev)
					_ = exec.Command("ip", "link", "set", "dev", vlanDev, "down").Run()
					_ = exec.Command("ip", "link", "del", "dev", vlanDev).Run()
				}
			}
		}
	}

	type virtTarget struct {
		name string
		kind string
	}
	seen := make(map[string]bool)
	var toDelete []virtTarget
	for _, fc := range fromCfg.Interfaces {
		if fc.Kind != "bridge" && fc.Kind != "bond" {
			continue
		}
		if _, ok := keep[fc.Name]; !ok && !seen[fc.Name] {
			seen[fc.Name] = true
			toDelete = append(toDelete, virtTarget{name: fc.Name, kind: fc.Kind})
		}
	}
	if delHook == nil && len(toCfg.Interfaces) > 0 {
		ifaces, _, _, _, _ := collectLiveInterfaces(fromCfg)
		for _, li := range ifaces {
			if li.Kind != "bridge" && li.Kind != "bond" {
				continue
			}
			if _, ok := keep[li.Name]; !ok && !seen[li.Name] {
				seen[li.Name] = true
				toDelete = append(toDelete, virtTarget{name: li.Name, kind: li.Kind})
			}
		}
	}

	// Delete bridges first, then bonds.
	for _, passKind := range []string{"bridge", "bond"} {
		for _, vt := range toDelete {
			if vt.kind != passKind {
				continue
			}
			if delHook != nil {
				_ = delHook(vt.name)
				continue
			}
			if _, err := os.Stat(filepath.Join("/sys/class/net", vt.name)); err != nil {
				continue
			}
			stopUDHCPC(vt.name)
			slaves, _ := readLiveVirtualDetails(vt.name, vt.kind)
			for _, sl := range slaves {
				_ = exec.Command("ip", "link", "set", sl, "nomaster").Run()
			}
			_ = exec.Command("ip", "link", "set", "dev", vt.name, "down").Run()
			_ = exec.Command("ip", "link", "del", "dev", vt.name).Run()
		}
	}
}

func formatEtcHosts(hostname string) string {
	h := strings.TrimSpace(hostname)
	if h == "" || strings.EqualFold(h, "localhost") {
		return "127.0.0.1\tlocalhost\n::1\t\tlocalhost\n"
	}
	return fmt.Sprintf("127.0.0.1\tlocalhost %s\n::1\t\tlocalhost %s\n", h, h)
}

func syncSystemHostnameToOS(hostname string) {
	h := strings.TrimSpace(hostname)
	if h == "" || os.Geteuid() != 0 {
		return
	}
	_ = syscall.Sethostname([]byte(h))
	_ = os.WriteFile("/etc/hostname", []byte(h+"\n"), 0o644)
	_ = os.WriteFile("/etc/hosts", []byte(formatEtcHosts(h)), 0o644)
}

func applyNetworkToOS(cfg NetworkConfig) error {
	if cfg.Hostname != "" {
		syncSystemHostnameToOS(cfg.Hostname)
	}

	// Best-effort module loading when bond/bridge/vlan are configured.
	for _, iface := range cfg.Interfaces {
		if iface.Kind == "bond" {
			_ = exec.Command("modprobe", "bonding").Run()
		} else if iface.Kind == "bridge" {
			_ = exec.Command("modprobe", "bridge").Run()
		}
		if iface.VLANEnabled {
			_ = exec.Command("modprobe", "8021q").Run()
		}
	}

	enslavedPorts := collectConfiguredSlavePorts(cfg.Interfaces)
	ordered := orderInterfacesForOSApply(cfg.Interfaces)
	dhcpHost := resolveDHCPHostname(cfg.Hostname)

	// Persist active gateway/DNS policy for udhcpc.script so secondary DHCP NICs cannot hijack the default route.
	if os.Geteuid() == 0 {
		writeNetworkPolicyEnv(cfg)
	}

	configuredDevs := make(map[string]bool, len(ordered))
	for _, iface := range ordered {
		configuredDevs[iface.Name] = true
		if iface.VLANEnabled && iface.VLANID > 0 {
			configuredDevs[fmt.Sprintf("%s.%d", iface.Name, iface.VLANID)] = true
		}
		if err := applyInterfaceToOS(iface, cfg.DefaultGatewayInterface, enslavedPorts[iface.Name], dhcpHost); err != nil {
			return err
		}
	}
	if cfg.Hostname != "" {
		restartActiveUDHCPCForHostname(dhcpHost, configuredDevs)
	}

	if cfg.ManualDNS && cfg.PreferredDNS != "" {
		var sb strings.Builder
		sb.WriteString("nameserver " + strings.TrimSpace(cfg.PreferredDNS) + "\n")
		if strings.TrimSpace(cfg.AlternativeDNS) != "" {
			sb.WriteString("nameserver " + strings.TrimSpace(cfg.AlternativeDNS) + "\n")
		}
		_ = os.WriteFile("/etc/resolv.conf", []byte(sb.String()), 0o644)
	}

	for _, rt := range cfg.StaticRoutes {
		if !rt.Enabled {
			continue
		}
		prefix := maskToCIDR(rt.Netmask)
		dst := fmt.Sprintf("%s/%d", strings.TrimSpace(rt.Destination), prefix)
		args := []string{"route", "replace", dst, "via", strings.TrimSpace(rt.Gateway), "dev", strings.TrimSpace(rt.Interface)}
		if rt.Metric > 0 {
			args = append(args, "metric", strconv.Itoa(rt.Metric))
		}
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("apply static route %s: %w (%s)", dst, err, strings.TrimSpace(string(out)))
		}
	}
	if os.Geteuid() == 0 {
		enforcePrimaryDefaultGateway(cfg)
		ensureConfiguredBridgesForwarding(cfg.Interfaces)
		syncPolicyRoutingForOverlaps(cfg)
	}
	return nil
}

func syncPolicyRoutingForOverlaps(cfg NetworkConfig) {
	for pref := 1000; pref < 1100; pref++ {
		if exec.Command("ip", "rule", "del", "pref", strconv.Itoa(pref)).Run() != nil {
			// Continue clearing any sparse prefs only if rules exist; break once none left in typical range.
			if pref > 1016 {
				break
			}
		}
	}
	type nicNet struct {
		dev    string
		ip     string
		gw     string
		subnet string
	}
	var active []nicNet
	subnetCounts := make(map[string]int)
	for _, iface := range cfg.Interfaces {
		if iface.IPv4Mode != "manual" || strings.TrimSpace(iface.IPv4Address) == "" {
			continue
		}
		ones := maskToCIDR(iface.IPv4Netmask)
		_, ipNet, err := net.ParseCIDR(fmt.Sprintf("%s/%d", strings.TrimSpace(iface.IPv4Address), ones))
		if err != nil {
			continue
		}
		dev := iface.Name
		if iface.VLANEnabled && iface.VLANID > 0 {
			dev = fmt.Sprintf("%s.%d", iface.Name, iface.VLANID)
		}
		sub := ipNet.String()
		subnetCounts[sub]++
		active = append(active, nicNet{dev: dev, ip: strings.TrimSpace(iface.IPv4Address), gw: strings.TrimSpace(iface.IPv4Gateway), subnet: sub})
	}
	ruleIdx := 0
	for _, n := range active {
		if subnetCounts[n.subnet] < 2 {
			continue
		}
		table := strconv.Itoa(100 + ruleIdx)
		pref := strconv.Itoa(1000 + ruleIdx)
		_ = exec.Command("ip", "route", "flush", "table", table).Run()
		_ = exec.Command("ip", "route", "replace", n.subnet, "dev", n.dev, "src", n.ip, "table", table).Run()
		if n.gw != "" {
			_ = exec.Command("ip", "route", "replace", "default", "via", n.gw, "dev", n.dev, "table", table).Run()
		}
		_ = exec.Command("ip", "rule", "add", "from", n.ip+"/32", "table", table, "pref", pref).Run()
		ruleIdx++
	}
}

func writeNetworkPolicyEnv(cfg NetworkConfig) {
	manualDNS := "0"
	if cfg.ManualDNS && strings.TrimSpace(cfg.PreferredDNS) != "" {
		manualDNS = "1"
	} else {
		for _, iface := range cfg.Interfaces {
			if (iface.Name == cfg.DefaultGatewayInterface || iface.SetDefaultGateway) && strings.TrimSpace(iface.IPv4DNS) != "" {
				manualDNS = "1"
				break
			}
		}
	}
	content := fmt.Sprintf("DEFAULT_GW_IFACE=%q\nMANUAL_DNS=%s\n", strings.TrimSpace(cfg.DefaultGatewayInterface), manualDNS)
	_ = os.MkdirAll("/run/puqnas", 0o755)
	_ = os.WriteFile("/run/puqnas/net-policy.env", []byte(content), 0o644)
}

func enforcePrimaryDefaultGateway(cfg NetworkConfig) {
	defDev := strings.TrimSpace(cfg.DefaultGatewayInterface)
	if defDev == "" {
		return
	}
	var defGW string
	var addrDev string
	for _, iface := range cfg.Interfaces {
		if iface.Name == defDev {
			if iface.IPv4Mode == "manual" && strings.TrimSpace(iface.IPv4Gateway) != "" {
				defGW = strings.TrimSpace(iface.IPv4Gateway)
				addrDev = iface.Name
				if iface.VLANEnabled && iface.VLANID > 0 {
					addrDev = fmt.Sprintf("%s.%d", iface.Name, iface.VLANID)
				}
			}
			break
		}
	}
	if defGW == "" || addrDev == "" {
		return
	}
	for _, rt := range system.ReadIPv4Routes() {
		if rt.Destination == "0.0.0.0" && rt.Interface != addrDev {
			_ = exec.Command("ip", "route", "del", "default", "dev", rt.Interface).Run()
		}
	}
	_ = exec.Command("ip", "route", "replace", "default", "via", defGW, "dev", addrDev).Run()
}

func buildSlaveMasterMap(ifaces []NetworkInterfaceConfig) map[string]string {
	out := make(map[string]string)
	for _, iface := range ifaces {
		if iface.Kind != "bond" && iface.Kind != "bridge" {
			continue
		}
		for _, slave := range iface.Slaves {
			s := strings.TrimSpace(slave)
			if s != "" {
				out[s] = iface.Name
			}
		}
	}
	return out
}

func ensureConfiguredBridgesForwarding(ifaces []NetworkInterfaceConfig) {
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
	ipt, err := exec.LookPath("iptables")
	if err != nil {
		return
	}
	for _, iface := range ifaces {
		if iface.Kind != "bridge" || iface.Name == "" {
			continue
		}
		if exec.Command(ipt, "-C", "DOCKER-USER", "-i", iface.Name, "-j", "ACCEPT").Run() != nil {
			_ = exec.Command(ipt, "-I", "DOCKER-USER", "1", "-i", iface.Name, "-j", "ACCEPT").Run()
		}
		if exec.Command(ipt, "-C", "DOCKER-USER", "-o", iface.Name, "-j", "ACCEPT").Run() != nil {
			_ = exec.Command(ipt, "-I", "DOCKER-USER", "1", "-o", iface.Name, "-j", "ACCEPT").Run()
		}
	}
}

func collectConfiguredSlavePorts(ifaces []NetworkInterfaceConfig) map[string]bool {
	out := make(map[string]bool)
	for _, iface := range ifaces {
		if iface.Kind != "bond" && iface.Kind != "bridge" {
			continue
		}
		for _, slave := range iface.Slaves {
			s := strings.TrimSpace(slave)
			if s != "" {
				out[s] = true
			}
		}
	}
	return out
}

func orderInterfacesForOSApply(ifaces []NetworkInterfaceConfig) []NetworkInterfaceConfig {
	out := make([]NetworkInterfaceConfig, 0, len(ifaces))
	// 1. Standalone physical NICs first, 2. Bonds next (may enslave physical NICs), 3. Bridges last (may enslave physical NICs, VLANs, or Bonds).
	for _, kind := range []string{"physical", "bond", "bridge"} {
		for _, iface := range ifaces {
			k := iface.Kind
			if k == "" {
				k = "physical"
			}
			if k == kind {
				out = append(out, iface)
			}
		}
	}
	for _, iface := range ifaces {
		k := iface.Kind
		if k != "" && k != "physical" && k != "bond" && k != "bridge" {
			out = append(out, iface)
		}
	}
	return out
}

func applyInterfaceToOS(iface NetworkInterfaceConfig, defaultGWDev string, isEnslaved bool, dhcpHost string) error {
	targetDev := iface.Name
	switch iface.Kind {
	case "bond":
		bondArgs := []string{"type", "bond", "mode", iface.BondMode, "miimon", "100"}
		if iface.BondMode == "802.3ad" || iface.BondMode == "balance-xor" {
			hashPol := strings.TrimSpace(iface.BondXmitHashPolicy)
			if hashPol == "" {
				hashPol = "layer2+3"
			}
			bondArgs = append(bondArgs, "xmit_hash_policy", hashPol)
		}
		if iface.BondMode == "802.3ad" {
			rate := strings.TrimSpace(iface.BondLACPRate)
			if rate == "" {
				rate = "fast"
			}
			bondArgs = append(bondArgs, "lacp_rate", rate)
		}
		if _, err := os.Stat(filepath.Join("/sys/class/net", iface.Name)); os.IsNotExist(err) {
			addArgs := append([]string{"link", "add", iface.Name}, bondArgs...)
			if out, err := exec.Command("ip", addArgs...).CombinedOutput(); err != nil {
				return fmt.Errorf("create bond %s: %w (%s)", iface.Name, err, strings.TrimSpace(string(out)))
			}
		} else {
			curSlaves, _ := readLiveVirtualDetails(iface.Name, "bond")
			for _, old := range curSlaves {
				if !slices.Contains(iface.Slaves, old) {
					_ = exec.Command("ip", "link", "set", old, "nomaster").Run()
				}
			}
			_ = exec.Command("ip", "link", "set", iface.Name, "down").Run()
			setArgs := append([]string{"link", "set", iface.Name}, bondArgs...)
			_ = exec.Command("ip", setArgs...).Run()
		}
		_ = exec.Command("ip", "link", "set", iface.Name, "up").Run()
		for _, slave := range iface.Slaves {
			_ = exec.Command("ip", "-4", "addr", "flush", "dev", slave).Run()
			_ = exec.Command("ip", "link", "set", slave, "down").Run()
			_ = exec.Command("ip", "link", "set", slave, "master", iface.Name).Run()
			_ = exec.Command("ip", "link", "set", slave, "up").Run()
		}
	case "bridge":
		if _, err := os.Stat(filepath.Join("/sys/class/net", iface.Name)); os.IsNotExist(err) {
			if out, err := exec.Command("ip", "link", "add", iface.Name, "type", "bridge", "forward_delay", "0", "stp_state", "0").CombinedOutput(); err != nil {
				return fmt.Errorf("create bridge %s: %w (%s)", iface.Name, err, strings.TrimSpace(string(out)))
			}
		} else {
			curSlaves, _ := readLiveVirtualDetails(iface.Name, "bridge")
			for _, old := range curSlaves {
				if system.IsInternalContainerInterface(old, "/sys") {
					continue
				}
				if iface.Name == defaultGWDev && len(iface.Slaves) == 0 {
					continue
				}
				if !slices.Contains(iface.Slaves, old) {
					_ = exec.Command("ip", "link", "set", old, "nomaster").Run()
				}
			}
			_ = exec.Command("ip", "link", "set", "dev", iface.Name, "type", "bridge", "forward_delay", "0", "stp_state", "0").Run()
		}
		_ = exec.Command("ip", "link", "set", iface.Name, "up").Run()
		if iface.VLANFiltering {
			_ = exec.Command("ip", "link", "set", "dev", iface.Name, "type", "bridge", "vlan_filtering", "1").Run()
			_ = exec.Command("bridge", "vlan", "add", "vid", "1", "dev", iface.Name, "self", "pvid", "untagged").Run()
		} else {
			_ = exec.Command("ip", "link", "set", "dev", iface.Name, "type", "bridge", "vlan_filtering", "0").Run()
		}
		for _, slave := range iface.Slaves {
			_ = exec.Command("ip", "-4", "addr", "flush", "dev", slave).Run()
			_ = exec.Command("ip", "link", "set", slave, "master", iface.Name).Run()
			_ = exec.Command("ip", "link", "set", slave, "up").Run()
			if iface.VLANFiltering {
				_ = exec.Command("bridge", "vlan", "add", "vid", "1", "dev", slave, "pvid", "untagged").Run()
				_ = exec.Command("bridge", "vlan", "add", "vid", "2-4094", "dev", slave).Run()
			}
		}
		if len(iface.Slaves) > 0 {
			if mac := readSysNetFile(iface.Slaves[0], "address"); mac != "" && mac != "00:00:00:00:00:00" {
				_ = exec.Command("ip", "link", "set", "dev", iface.Name, "address", mac).Run()
			}
		}
	}

	if iface.ManualMTU && iface.MTU >= 576 {
		_ = exec.Command("ip", "link", "set", "dev", targetDev, "mtu", strconv.Itoa(iface.MTU)).Run()
	}

	// L2 member ports enslaved into a parent bond or bridge must not hold their own L3 IPv4/IPv6 lease.
	if isEnslaved && !iface.VLANEnabled {
		stopUDHCPC(targetDev)
		_ = exec.Command("ip", "-4", "addr", "flush", "dev", targetDev).Run()
		_ = exec.Command("ip", "route", "del", "default", "dev", targetDev).Run()
		_ = exec.Command("ip", "link", "set", targetDev, "up").Run()
		return nil
	}

	addrDev := targetDev
	if iface.VLANEnabled && iface.VLANID > 0 {
		vlanDev := fmt.Sprintf("%s.%d", targetDev, iface.VLANID)
		if _, err := os.Stat(filepath.Join("/sys/class/net", vlanDev)); os.IsNotExist(err) {
			if out, err := exec.Command("ip", "link", "add", "link", targetDev, "name", vlanDev, "type", "vlan", "id", strconv.Itoa(iface.VLANID)).CombinedOutput(); err != nil {
				return fmt.Errorf("create VLAN %s: %w (%s)", vlanDev, err, strings.TrimSpace(string(out)))
			}
		}
		_ = exec.Command("ip", "link", "set", targetDev, "up").Run()
		_ = exec.Command("ip", "link", "set", vlanDev, "up").Run()
		addrDev = vlanDev
	}

	if iface.IPv4Mode == "manual" {
		stopUDHCPC(addrDev)
		ones := maskToCIDR(iface.IPv4Netmask)
		cidr := fmt.Sprintf("%s/%d", strings.TrimSpace(iface.IPv4Address), ones)
		// Use replace + selective del so re-applying unchanged IPv4 preserves active Docker NAT conntrack entries.
		if out, err := exec.Command("ip", "-4", "addr", "replace", cidr, "dev", addrDev).CombinedOutput(); err != nil {
			return fmt.Errorf("assign IPv4 %s on %s: %w (%s)", cidr, addrDev, err, strings.TrimSpace(string(out)))
		}
		if curOut, err := exec.Command("ip", "-4", "-o", "addr", "show", "dev", addrDev).Output(); err == nil {
			for _, line := range strings.Split(string(curOut), "\n") {
				fields := strings.Fields(line)
				for i := 0; i+1 < len(fields); i++ {
					if fields[i] == "inet" {
						oldCIDR := fields[i+1]
						if oldCIDR != cidr {
							_ = exec.Command("ip", "-4", "addr", "del", oldCIDR, "dev", addrDev).Run()
						}
						break
					}
				}
			}
		}
		_ = exec.Command("ip", "link", "set", addrDev, "up").Run()
		if (iface.SetDefaultGateway || iface.Name == defaultGWDev) && strings.TrimSpace(iface.IPv4Gateway) != "" {
			_ = exec.Command("ip", "route", "replace", "default", "via", strings.TrimSpace(iface.IPv4Gateway), "dev", addrDev).Run()
		}
		if strings.TrimSpace(iface.IPv4DNS) != "" {
			_ = os.WriteFile("/etc/resolv.conf", []byte("nameserver "+strings.TrimSpace(iface.IPv4DNS)+"\n"), 0o644)
		}
	} else if iface.IPv4Mode == "dhcp" {
		_ = exec.Command("ip", "link", "set", addrDev, "up").Run()
		if err := startUDHCPC(addrDev, dhcpHost); err != nil {
			log.Printf("puqnas-system: start udhcpc on %s failed: %v", addrDev, err)
		}
	} else if iface.IPv4Mode == "none" {
		stopUDHCPC(addrDev)
		_ = exec.Command("ip", "-4", "addr", "flush", "dev", addrDev).Run()
		_ = exec.Command("ip", "link", "set", addrDev, "up").Run()
	}

	if iface.IPv6Mode == "manual" && strings.TrimSpace(iface.IPv6Address) != "" {
		v6cidr := fmt.Sprintf("%s/%d", strings.TrimSpace(iface.IPv6Address), iface.IPv6PrefixLen)
		_ = exec.Command("ip", "-6", "addr", "replace", v6cidr, "dev", addrDev).Run()
		if iface.IPv6DefaultGW && strings.TrimSpace(iface.IPv6Gateway) != "" {
			_ = exec.Command("ip", "-6", "route", "replace", "default", "via", strings.TrimSpace(iface.IPv6Gateway), "dev", addrDev).Run()
		}
	} else if iface.IPv6Mode == "off" {
		_ = os.WriteFile(filepath.Join("/proc/sys/net/ipv6/conf", addrDev, "disable_ipv6"), []byte("1"), 0o644)
	}

	return nil
}

func udhcpcPIDPath(iface string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(iface), "/", "_")
	return filepath.Join("/run", "udhcpc."+clean+".pid")
}

func resolveDHCPHostname(cfgHostname string) string {
	if h := strings.TrimSpace(cfgHostname); h != "" {
		return h
	}
	if h, err := os.Hostname(); err == nil {
		h = strings.TrimSpace(h)
		if h != "" && h != "(none)" && h != "localhost" {
			return h
		}
	}
	return "PUQ-NAS"
}

func buildUDHCPCArgs(iface, hostname string) []string {
	host := strings.TrimSpace(hostname)
	if host == "" {
		host = "PUQ-NAS"
	}
	return []string{
		"-i", iface,
		"-b",
		"-t", "12",
		"-T", "2",
		"-A", "3",
		"-O", "100",
		"-O", "101",
		"-x", "hostname:" + host,
		"-p", udhcpcPIDPath(iface),
		"-s", "/etc/udhcpc.script",
	}
}

func stopUDHCPC(iface string) {
	pidPath := udhcpcPIDPath(iface)
	data, err := os.ReadFile(pidPath)
	if err == nil {
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	_ = os.Remove(pidPath)
}

func startUDHCPC(iface, hostname string) error {
	if _, err := os.Stat("/etc/udhcpc.script"); err != nil {
		return nil
	}
	stopUDHCPC(iface)
	cmd := exec.Command("udhcpc", buildUDHCPCArgs(iface, hostname)...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	if os.Geteuid() == 0 {
		deadline := time.Now().Add(3500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if ifaceHasIPv4(iface) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	return nil
}

func ifaceHasIPv4(name string) bool {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return false
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil && ipNet.IP.To4() != nil {
			return true
		}
	}
	return false
}

func restartActiveUDHCPCForHostname(hostname string, skipDevs map[string]bool) {
	matches, err := filepath.Glob("/run/udhcpc.*.pid")
	if err != nil {
		return
	}
	for _, pidPath := range matches {
		base := filepath.Base(pidPath)
		if !strings.HasPrefix(base, "udhcpc.") || !strings.HasSuffix(base, ".pid") {
			continue
		}
		iface := strings.TrimSuffix(strings.TrimPrefix(base, "udhcpc."), ".pid")
		if iface == "" || skipDevs[iface] {
			continue
		}
		if system.IsInternalContainerInterface(iface, "/sys") || system.IsEnslavedInterface(iface, "/sys") {
			stopUDHCPC(iface)
			continue
		}
		if err := startUDHCPC(iface, hostname); err != nil {
			log.Printf("puqnas-system: restart udhcpc on %s failed: %v", iface, err)
		}
	}
}

func runDHCPFallback() error {
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	dhcpHost := resolveDHCPHostname("")
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || system.IsInternalContainerInterface(iface.Name, "/sys") || system.IsEnslavedInterface(iface.Name, "/sys") {
			continue
		}
		_ = exec.Command("ip", "link", "set", iface.Name, "up").Run()
		if err := startUDHCPC(iface.Name, dhcpHost); err != nil {
			log.Printf("puqnas-system: fallback udhcpc on %s failed: %v", iface.Name, err)
		}
	}
	return nil
}
