// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"path/filepath"
	"strings"
)

// IsTwelveHexChars reports whether s consists of exactly 12 hexadecimal ASCII characters,
// matching the short Docker network ID suffix used by libnetwork/Compose bridges (br-<12hex>).
func IsTwelveHexChars(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < 12; i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isHexLower := c >= 'a' && c <= 'f'
		isHexUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isHexLower && !isHexUpper {
			return false
		}
	}
	return true
}

// BridgeHasExternalUplinkPort inspects <sysRoot>/class/net/<name>/brif and reports true if the
// bridge enslaves at least one non-container uplink or host interface (for example a physical NIC,
// a link-aggregation bond, or an 802.1Q VLAN port). Docker bridges contain either zero ports or
// exclusively container veth* endpoints.
func BridgeHasExternalUplinkPort(name, sysRoot string) bool {
	if strings.TrimSpace(sysRoot) == "" || strings.TrimSpace(name) == "" {
		return false
	}
	brifDir := filepath.Join(sysRoot, "class", "net", name, "brif")
	entries, err := os.ReadDir(brifDir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		port := strings.ToLower(strings.TrimSpace(ent.Name()))
		if port == "" {
			continue
		}
		if isContainerEndpointOrTapName(port) {
			continue
		}
		return true
	}
	return false
}

func isContainerEndpointOrTapName(lowerName string) bool {
	for _, prefix := range []string{
		"veth", "cni", "flannel", "cali", "weave", "cilium",
		"vnet", "tap", "macvtap", "ipvtap",
	} {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	return false
}

// IsDockerBridgeInterface reports whether name is an isolated Docker Engine or Docker Compose
// virtual bridge (docker0, docker_gwbridge, or br-<12hex> without physical/bond uplink ports).
// User-created NAS and KVM virtualization bridges (such as br0, br1, br-lan, br-vm, br-storage,
// vmbr0, virbr0) return false so they operate as first-class L3 LAN interfaces.
func IsDockerBridgeInterface(name, sysRoot string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if strings.HasPrefix(n, "docker") {
		return true
	}
	if strings.HasPrefix(n, "br-") && IsTwelveHexChars(n[3:]) {
		if BridgeHasExternalUplinkPort(strings.TrimSpace(name), sysRoot) {
			return false
		}
		return true
	}
	return false
}

// IsInternalContainerInterface reports whether name is an internal loopback, kernel pseudo-device,
// isolated Docker/CNI container network, container veth pair, hypervisor guest tap port (vnet*/tap*),
// or overlay tunnel device that must not appear as a host LAN interface.
//
// First-class host LAN interfaces — physical NICs (eth*, en*, wl*), link-aggregation bonds
// (bond0, bond-lan), NAS/KVM bridges (br0, br1, br-lan, br-vm, virbr0), and 802.1Q VLAN
// subinterfaces (eth0.10, bond0.20, br0.30) — return false.
func IsInternalContainerInterface(name, sysRoot string) bool {
	trimmed := strings.TrimSpace(name)
	n := strings.ToLower(trimmed)
	if n == "" || n == "lo" || n == "bonding_masters" || n == "bond_masters" {
		return true
	}
	if IsDockerBridgeInterface(trimmed, sysRoot) {
		return true
	}
	if isContainerEndpointOrTapName(n) {
		return true
	}
	for _, prefix := range []string{
		"kube-ipvs", "tun", "dummy", "sit", "ip6tnl", "gre", "erspan", "ip_vti", "ip6_vti",
	} {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// IsEnslavedInterface reports whether <sysRoot>/class/net/<name>/master exists, indicating that
// the interface is currently an L2 member port of a parent bond or bridge (for example eth0
// enslaved in bond0, or bond0 enslaved in br0). L3 services (mDNS, WS-Discovery, Samba) operate
// on the top-level master/VLAN interface rather than on enslaved L2 member ports.
func IsEnslavedInterface(name, sysRoot string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.TrimSpace(sysRoot) == "" {
		return false
	}
	masterPath := filepath.Join(sysRoot, "class", "net", trimmed, "master")
	_, err := os.Lstat(masterPath)
	return err == nil
}
