// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var fwAliasNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ValidateVMFirewallConfig validates firewall options, aliases, ipsets, and rules to prevent nftables syntax injection.
func ValidateVMFirewallConfig(fw VMFirewallConfig) error {
	for _, pol := range []struct{ field, val string }{
		{"input_policy", fw.Options.InputPolicy},
		{"output_policy", fw.Options.OutputPolicy},
	} {
		if v := strings.TrimSpace(pol.val); v != "" {
			switch strings.ToUpper(v) {
			case "ACCEPT", "DROP", "REJECT":
			default:
				return fmt.Errorf("invalid %s %q", pol.field, pol.val)
			}
		}
	}
	aliasSet := make(map[string]bool, len(fw.Aliases))
	for _, a := range fw.Aliases {
		name := strings.TrimSpace(a.Name)
		if !fwAliasNameRe.MatchString(name) {
			return fmt.Errorf("invalid firewall alias name %q", a.Name)
		}
		if err := validateFWAddrOrCIDR(a.CIDR); err != nil {
			return fmt.Errorf("alias %q: %w", name, err)
		}
		aliasSet[name] = true
	}
	ipsetSet := make(map[string]bool, len(fw.IPSets))
	for _, s := range fw.IPSets {
		name := strings.TrimSpace(s.Name)
		if !fwAliasNameRe.MatchString(name) {
			return fmt.Errorf("invalid firewall ipset name %q", s.Name)
		}
		for _, cidr := range s.CIDRs {
			if err := validateFWAddrOrCIDR(cidr); err != nil {
				return fmt.Errorf("ipset %q: %w", name, err)
			}
		}
		ipsetSet[name] = true
	}
	for i, r := range fw.Rules {
		act := strings.ToUpper(strings.TrimSpace(r.Action))
		if act != "ACCEPT" && act != "DROP" && act != "REJECT" {
			return fmt.Errorf("rule %d: invalid action %q", i+1, r.Action)
		}
		dir := strings.ToUpper(strings.TrimSpace(r.Direction))
		if dir != "IN" && dir != "OUT" {
			return fmt.Errorf("rule %d: invalid direction %q", i+1, r.Direction)
		}
		proto := strings.ToLower(strings.TrimSpace(r.Protocol))
		switch proto {
		case "", "all", "tcp", "udp", "icmp", "icmpv6":
		default:
			return fmt.Errorf("rule %d: unsupported protocol %q", i+1, r.Protocol)
		}
		if err := validateFWAddrRef(r.Source, aliasSet, ipsetSet); err != nil {
			return fmt.Errorf("rule %d source: %w", i+1, err)
		}
		if err := validateFWAddrRef(r.Dest, aliasSet, ipsetSet); err != nil {
			return fmt.Errorf("rule %d dest: %w", i+1, err)
		}
		if proto == "icmp" || proto == "icmpv6" {
			if strings.TrimSpace(r.SPort) != "" || strings.TrimSpace(r.DPort) != "" {
				return fmt.Errorf("rule %d: ports are not allowed with protocol %s", i+1, proto)
			}
		}
		if err := validateFWPorts(r.SPort); err != nil {
			return fmt.Errorf("rule %d sport: %w", i+1, err)
		}
		if err := validateFWPorts(r.SourcePort); err != nil {
			return fmt.Errorf("rule %d source_port: %w", i+1, err)
		}
		if err := validateFWPorts(r.DPort); err != nil {
			return fmt.Errorf("rule %d dport: %w", i+1, err)
		}
		if err := validateFWPorts(r.DestPort); err != nil {
			return fmt.Errorf("rule %d dest_port: %w", i+1, err)
		}
	}
	return nil
}

func validateFWAddrRef(val string, aliases, ipsets map[string]bool) error {
	v := strings.TrimSpace(val)
	if v == "" || strings.EqualFold(v, "all") {
		return nil
	}
	if aliases[v] || ipsets[v] {
		return nil
	}
	return validateFWAddrOrCIDR(v)
}

func validateFWAddrOrCIDR(val string) error {
	v := strings.TrimSpace(val)
	if v == "" {
		return errors.New("address cannot be empty")
	}
	if strings.ContainsAny(v, " \t\r\n;{}#\"'") {
		return fmt.Errorf("invalid characters in address %q", val)
	}
	if _, err := netip.ParseAddr(v); err == nil {
		return nil
	}
	if _, err := netip.ParsePrefix(v); err == nil {
		return nil
	}
	return fmt.Errorf("invalid IP or CIDR %q", val)
}

func validateFWPorts(val string) error {
	v := strings.TrimSpace(val)
	if v == "" {
		return nil
	}
	if strings.ContainsAny(v, " \t\r\n;{}#\"'") {
		return fmt.Errorf("invalid characters in port specification %q", val)
	}
	for _, tok := range strings.Split(v, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return fmt.Errorf("empty port token in %q", val)
		}
		sep := ""
		if strings.Contains(tok, "-") {
			sep = "-"
		} else if strings.Contains(tok, ":") {
			sep = ":"
		}
		if sep != "" {
			parts := strings.Split(tok, sep)
			if len(parts) != 2 {
				return fmt.Errorf("invalid port range %q", tok)
			}
			p1, err1 := strconv.Atoi(parts[0])
			p2, err2 := strconv.Atoi(parts[1])
			if err1 != nil || err2 != nil || p1 < 1 || p1 > 65535 || p2 < 1 || p2 > 65535 || p1 > p2 {
				return fmt.Errorf("port range %q out of bounds (1-65535)", tok)
			}
		} else {
			p, err := strconv.Atoi(tok)
			if err != nil || p < 1 || p > 65535 {
				return fmt.Errorf("port %q out of bounds (1-65535)", tok)
			}
		}
	}
	return nil
}

// BuildVMFirewallNFT generates an atomic nftables script for all VMs with firewall enabled,
// isolated in table bridge puqnas_vm_fw (never touching host inet puqnas_fw or Docker tables).
func BuildVMFirewallNFT(vms map[string]*VMConfig) string {
	var b strings.Builder
	b.WriteString("table bridge puqnas_vm_fw\n")
	b.WriteString("delete table bridge puqnas_vm_fw\n")
	b.WriteString("table bridge puqnas_vm_fw {\n")
	b.WriteString("  chain forward {\n")
	b.WriteString("    type filter hook forward priority 0; policy accept;\n")

	hasRules := false
	for _, cfg := range vms {
		if cfg == nil || !cfg.Firewall.Options.Enabled {
			continue
		}
		shortID := shortVMUUID(cfg.UUID)
		for idx, nic := range cfg.Hardware.Networks {
			if !nic.Firewall || nic.Disconnected {
				continue
			}
			hasRules = true
			tap := TapName(cfg.UUID, idx)
			// Traffic going OUT from VM (into bridge) uses iifname tap<short>i<n>
			fmt.Fprintf(&b, "    iifname %q jump vm_%s_out\n", tap, shortID)
			// Traffic going IN to VM (from bridge) uses oifname tap<short>i<n>
			fmt.Fprintf(&b, "    oifname %q jump vm_%s_in\n", tap, shortID)
		}
	}
	b.WriteString("  }\n")

	if hasRules {
		for _, cfg := range vms {
			if cfg == nil || !cfg.Firewall.Options.Enabled {
				continue
			}
			shortID := shortVMUUID(cfg.UUID)
			aliases := make(map[string]string, len(cfg.Firewall.Aliases))
			for _, a := range cfg.Firewall.Aliases {
				aliases[a.Name] = a.CIDR
			}
			ipsets := make(map[string][]string, len(cfg.Firewall.IPSets))
			for _, is := range cfg.Firewall.IPSets {
				ipsets[is.Name] = is.CIDRs
			}

			writeChain := func(dir, chainName, defPolicy string) {
				fmt.Fprintf(&b, "  chain %s {\n", chainName)
				b.WriteString("    ct state established,related accept\n")
				if cfg.Firewall.Options.DHCP {
					if dir == "OUT" {
						b.WriteString("    udp sport 68 udp dport 67 accept\n")
					} else {
						b.WriteString("    udp sport 67 udp dport 68 accept\n")
					}
				}
				if cfg.Firewall.Options.NDP {
					b.WriteString("    meta l4proto ipv6-icmp accept\n")
				}
				b.WriteString("    arp operation { request, reply } accept\n")

				for _, rule := range cfg.Firewall.Rules {
					if !rule.Enabled || !strings.EqualFold(rule.Direction, dir) {
						continue
					}
					line := formatVMFWRule(shortID, rule, aliases, ipsets)
					if line != "" {
						b.WriteString("    ")
						b.WriteString(line)
						b.WriteByte('\n')
					}
				}

				pol := strings.ToLower(strings.TrimSpace(defPolicy))
				switch pol {
				case "accept":
					b.WriteString("    accept\n")
				case "reject":
					b.WriteString("    reject\n")
				default:
					b.WriteString("    drop\n")
				}
				b.WriteString("  }\n")
			}

			writeChain("IN", fmt.Sprintf("vm_%s_in", shortID), cfg.Firewall.Options.InputPolicy)
			writeChain("OUT", fmt.Sprintf("vm_%s_out", shortID), cfg.Firewall.Options.OutputPolicy)
		}
	}

	b.WriteString("}\n")
	return b.String()
}

func resolveFWAddr(val string, aliases map[string]string, ipsets map[string][]string) string {
	v := strings.TrimSpace(val)
	if v == "" || strings.EqualFold(v, "all") {
		return ""
	}
	if cidr, ok := aliases[v]; ok {
		return cidr
	}
	if cidrs, ok := ipsets[v]; ok && len(cidrs) > 0 {
		return "{ " + strings.Join(cidrs, ", ") + " }"
	}
	return v
}

func formatVMFWRule(shortID string, r VMFirewallRule, aliases map[string]string, ipsets map[string][]string) string {
	var parts []string
	if src := resolveFWAddr(r.Source, aliases, ipsets); src != "" {
		if strings.Contains(src, ":") {
			parts = append(parts, "ip6 saddr "+src)
		} else {
			parts = append(parts, "ip saddr "+src)
		}
	}
	if dst := resolveFWAddr(r.Dest, aliases, ipsets); dst != "" {
		if strings.Contains(dst, ":") {
			parts = append(parts, "ip6 daddr "+dst)
		} else {
			parts = append(parts, "ip daddr "+dst)
		}
	}
	proto := strings.ToLower(strings.TrimSpace(r.Protocol))
	switch proto {
	case "icmp":
		parts = append(parts, "meta l4proto { icmp, ipv6-icmp }")
	case "tcp", "udp":
		if sp := strings.TrimSpace(r.SPort); sp != "" {
			parts = append(parts, fmt.Sprintf("%s sport %s", proto, normalizeFWPorts(sp)))
		}
		if dp := strings.TrimSpace(r.DPort); dp != "" {
			parts = append(parts, fmt.Sprintf("%s dport %s", proto, normalizeFWPorts(dp)))
		}
		if strings.TrimSpace(r.SPort) == "" && strings.TrimSpace(r.DPort) == "" {
			parts = append(parts, "meta l4proto "+proto)
		}
	default:
		if dp := strings.TrimSpace(r.DPort); dp != "" {
			parts = append(parts, "th dport "+normalizeFWPorts(dp))
		}
	}
	if r.Log {
		parts = append(parts, fmt.Sprintf("log prefix \"PUQVMFW:%s: \"", shortID))
	}
	switch strings.ToUpper(strings.TrimSpace(r.Action)) {
	case "ACCEPT":
		parts = append(parts, "accept")
	case "REJECT":
		parts = append(parts, "reject")
	default:
		parts = append(parts, "drop")
	}
	return strings.Join(parts, " ")
}

func normalizeFWPorts(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), ":", "-")
	if strings.Contains(p, ",") {
		return "{ " + p + " }"
	}
	return p
}

func (m *Manager) applyVMFirewall(_ *VMConfig) {
	m.mu.RLock()
	script := BuildVMFirewallNFT(m.vms)
	m.mu.RUnlock()
	if modprobeBin, err := exec.LookPath("modprobe"); err == nil {
		for _, mod := range []string{"nf_conntrack_bridge", "nft_meta_bridge", "nft_reject_bridge"} {
			_ = exec.Command(modprobeBin, mod).Run()
		}
	}
	if nftBin, err := exec.LookPath("nft"); err == nil {
		cmd := exec.Command(nftBin, "-f", "-")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("vm firewall nft failed: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
}

func (m *Manager) removeVMFirewall(_ string) {
	m.applyVMFirewall(nil)
}

// ReadVMFirewallLogs returns recent dmesg entries tagged with PUQVMFW:<short-uuid>:.
func (m *Manager) ReadVMFirewallLogs(vmUUID string) []string {
	out, err := exec.Command("dmesg", "--time-format=iso").Output()
	if err != nil {
		return []string{}
	}
	prefix := fmt.Sprintf("PUQVMFW:%s:", shortVMUUID(vmUUID))
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, prefix) {
			lines = append(lines, line)
		}
	}
	if len(lines) > 200 {
		lines = lines[len(lines)-200:]
	}
	if lines == nil {
		return []string{}
	}
	return lines
}
