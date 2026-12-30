// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateNetworkConfigAndBondBridgeVLAN(t *testing.T) {
	// Valid Bond (all 7 Linux modes) + VLAN + Bridge + Static Route.
	for mode := range validBondModes {
		cfg := NetworkConfig{
			Hostname:       "puqnas-lab",
			ManualDNS:      true,
			PreferredDNS:   "1.1.1.1",
			AlternativeDNS: "8.8.8.8",
			ProxyEnabled:   true,
			ProxyAddress:   "proxy.internal",
			ProxyPort:      8080,
			Interfaces: []NetworkInterfaceConfig{
				{
					Name:        "bond0",
					Kind:        "bond",
					BondMode:    mode,
					Slaves:      []string{"eth0", "eth1"},
					IPv4Mode:    "manual",
					IPv4Address: "192.168.10.20",
					IPv4Netmask: "255.255.255.0",
					IPv4Gateway: "192.168.10.1",
					ManualMTU:   true,
					MTU:         9000,
					VLANEnabled: true,
					VLANID:      100,
					IPv6Mode:    "manual",
					IPv6Address: "fd00::20",
					IPv6PrefixLen: 64,
				},
				{
					Name:     "vmbr0",
					Kind:     "bridge",
					Slaves:   []string{"bond0"},
					IPv4Mode: "dhcp",
				},
			},
			StaticRoutes: []StaticRouteConfig{
				{
					ID:          "r1",
					Destination: "10.20.0.0",
					Netmask:     "255.255.0.0",
					Gateway:     "192.168.10.254",
					Interface:   "bond0",
					Metric:      100,
					Enabled:     true,
				},
			},
		}
		if _, err := ValidateNetworkConfig(cfg); err != nil {
			t.Fatalf("expected valid config for bond mode %s, got %v", mode, err)
		}
	}

	// Reject invalid VLAN ID, single-slave bond, invalid bond mode, bad IPv4, bad MTU.
	badCases := []NetworkConfig{
		{Interfaces: []NetworkInterfaceConfig{{Name: "eth0", Kind: "physical", VLANEnabled: true, VLANID: 4095}}},
		{Interfaces: []NetworkInterfaceConfig{{Name: "bond0", Kind: "bond", BondMode: "802.3ad", Slaves: []string{"eth0"}}}},
		{Interfaces: []NetworkInterfaceConfig{{Name: "bond0", Kind: "bond", BondMode: "invalid-mode", Slaves: []string{"eth0", "eth1"}}}},
		{Interfaces: []NetworkInterfaceConfig{{Name: "eth0", Kind: "physical", IPv4Mode: "manual", IPv4Address: "999.1.1.1", IPv4Netmask: "255.255.255.0"}}},
		{Interfaces: []NetworkInterfaceConfig{{Name: "eth0", Kind: "physical", ManualMTU: true, MTU: 200}}},
		{StaticRoutes: []StaticRouteConfig{{Destination: "bad", Netmask: "255.255.255.0", Gateway: "192.168.1.1", Interface: "eth0"}}},
	}
	for i, bc := range badCases {
		if _, err := ValidateNetworkConfig(bc); err == nil {
			t.Fatalf("bad case #%d expected validation error, got nil", i)
		}
	}
}

func TestNetworkAutoRollbackAndConfirmPersistence(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)

	var mu sync.Mutex
	appliedHostnames := []string{}
	mgr.mu.Lock()
	mgr.networkRollbackDelay = 120 * time.Millisecond
	mgr.applyNetworkHook = func(cfg NetworkConfig) error {
		mu.Lock()
		defer mu.Unlock()
		appliedHostnames = append(appliedHostnames, cfg.Hostname)
		return nil
	}
	mgr.mu.Unlock()

	// 1. Seed initial confirmed config.
	if res, err := mgr.ApplyNetworkConfig(NetworkConfig{Hostname: "nas-base"}, false); err != nil || res.PendingConfirm {
		t.Fatalf("seed ApplyNetworkConfig failed: res=%+v err=%v", res, err)
	}

	// 2. Apply unconfirmed change -> expires after 120ms and auto-reverts to "nas-base".
	res, err := mgr.ApplyNetworkConfig(NetworkConfig{Hostname: "nas-unconfirmed"}, true)
	if err != nil || !res.PendingConfirm || res.PendingID == "" {
		t.Fatalf("expected pending confirmation, got res=%+v err=%v", res, err)
	}
	time.Sleep(260 * time.Millisecond)

	mu.Lock()
	last := appliedHostnames[len(appliedHostnames)-1]
	mu.Unlock()
	if last != "nas-base" {
		t.Fatalf("expected auto-rollback to invoke applier with 'nas-base', got %q (sequence=%v)", last, appliedHostnames)
	}
	ov, err := mgr.GetNetworkOverview()
	if err != nil || ov.PendingConfirm || ov.Config.Hostname != "nas-base" {
		t.Fatalf("expected pending cleared & hostname reverted to nas-base, got %+v err=%v", ov, err)
	}

	// 3. Apply confirmed change -> persists to vault.luks & updates hostname.
	res2, err := mgr.ApplyNetworkConfig(NetworkConfig{Hostname: "nas-confirmed", ProxyEnabled: true, ProxyAddress: "proxy.lan", ProxyPort: 3128}, true)
	if err != nil || !res2.PendingConfirm {
		t.Fatalf("expected pending confirmation #2, got res=%+v err=%v", res2, err)
	}
	if err := mgr.ConfirmNetworkConfig(res2.PendingID); err != nil {
		t.Fatalf("ConfirmNetworkConfig: %v", err)
	}
	ov2, err := mgr.GetNetworkOverview()
	if err != nil || ov2.PendingConfirm || ov2.Config.Hostname != "nas-confirmed" || ov2.Config.ProxyPort != 3128 {
		t.Fatalf("expected confirmed config persisted, got %+v err=%v", ov2, err)
	}
}

func TestNaturalLinuxInterfaceOrder(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	ov, err := mgr.GetNetworkOverview()
	if err != nil {
		t.Fatalf("GetNetworkOverview: %v", err)
	}
	for i := 1; i < len(ov.Interfaces); i++ {
		if ov.Interfaces[i].Index < ov.Interfaces[i-1].Index {
			t.Fatalf("expected non-decreasing kernel interface index order, got %d before %d", ov.Interfaces[i-1].Index, ov.Interfaces[i].Index)
		}
	}
}

func TestDeleteVirtualInterface(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	var deleted string
	mgr.mu.Lock()
	mgr.applyNetworkHook = func(cfg NetworkConfig) error { return nil }
	mgr.deleteIfaceHook = func(name string) error {
		deleted = name
		return nil
	}
	mgr.mu.Unlock()

	if _, err := mgr.ApplyNetworkConfig(NetworkConfig{
		Hostname: "puqnas",
		Interfaces: []NetworkInterfaceConfig{
			{Name: "eth0", Kind: "physical", IPv4Mode: "dhcp"},
			{Name: "bond0", Kind: "bond", BondMode: "active-backup", Slaves: []string{"eth0", "eth1"}, IPv4Mode: "dhcp"},
		},
	}, false); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}

	if err := mgr.DeleteVirtualInterface("eth0"); err == nil {
		t.Fatal("expected deleting physical interface eth0 to be rejected")
	}
	if err := mgr.DeleteVirtualInterface("bond0"); err != nil {
		t.Fatalf("DeleteVirtualInterface bond0: %v", err)
	}
	if deleted != "bond0" {
		t.Fatalf("expected deleteIfaceHook('bond0'), got %q", deleted)
	}
	ov, err := mgr.GetNetworkOverview()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ov.Config.Interfaces {
		if c.Name == "bond0" {
			t.Fatal("expected bond0 removed from persisted network config")
		}
	}
}

func TestBridgeOverBondOrderingAndSlaveDetection(t *testing.T) {
	in := []NetworkInterfaceConfig{
		{Name: "br-vm", Kind: "bridge", Slaves: []string{"bond0"}, IPv4Mode: "manual", IPv4Address: "10.20.30.1", IPv4Netmask: "255.255.255.0"},
		{Name: "bond0", Kind: "bond", BondMode: "802.3ad", Slaves: []string{"eth1", "eth2"}, IPv4Mode: "dhcp"},
		{Name: "eth0", Kind: "physical", IPv4Mode: "dhcp"},
		{Name: "eth1", Kind: "physical", IPv4Mode: "dhcp"},
		{Name: "eth2", Kind: "physical", IPv4Mode: "dhcp"},
	}

	slaves := collectConfiguredSlavePorts(in)
	for _, wantSlave := range []string{"eth1", "eth2", "bond0"} {
		if !slaves[wantSlave] {
			t.Fatalf("expected %q in enslaved port set, got %v", wantSlave, slaves)
		}
	}
	for _, wantTop := range []string{"eth0", "br-vm"} {
		if slaves[wantTop] {
			t.Fatalf("expected %q NOT to be marked enslaved, got %v", wantTop, slaves)
		}
	}

	ordered := orderInterfacesForOSApply(in)
	if len(ordered) != len(in) {
		t.Fatalf("ordered length=%d, want %d", len(ordered), len(in))
	}
	// Physical NICs must precede bond0, and bond0 must precede br-vm.
	bondIdx, brIdx := -1, -1
	for i, c := range ordered {
		switch c.Name {
		case "bond0":
			bondIdx = i
		case "br-vm":
			brIdx = i
		}
	}
	if bondIdx < 3 || brIdx <= bondIdx {
		t.Fatalf("expected physical -> bond0 -> br-vm ordering, got bondIdx=%d brIdx=%d (%+v)", bondIdx, brIdx, ordered)
	}
}

func TestBuildUDHCPCArgsAndPIDPath(t *testing.T) {
	if got := udhcpcPIDPath("eth0"); got != "/run/udhcpc.eth0.pid" {
		t.Fatalf("udhcpcPIDPath(eth0) = %q, want /run/udhcpc.eth0.pid", got)
	}

	args := buildUDHCPCArgs("eth0", "2x4-nas")
	if slices.Contains(args, "-q") {
		t.Fatalf("udhcpc args must not contain -q (breaks lease renewal): %v", args)
	}
	if !slices.Contains(args, "-b") {
		t.Fatalf("udhcpc args must contain -b for background daemon: %v", args)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"-i eth0", "-x hostname:2x4-nas", "-p /run/udhcpc.eth0.pid", "-O 100", "-O 101"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("udhcpc args %q missing %q", joined, want)
		}
	}

	fallbackArgs := buildUDHCPCArgs("eth1", "  ")
	if !strings.Contains(strings.Join(fallbackArgs, " "), "-x hostname:PUQ-NAS") {
		t.Fatalf("expected fallback hostname PUQ-NAS in %v", fallbackArgs)
	}
}

func TestStagedNetworkBridgeCreationDeletionAndRollback(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)

	var mu sync.Mutex
	var deleted []string
	mgr.mu.Lock()
	mgr.networkRollbackDelay = 120 * time.Millisecond
	mgr.applyNetworkHook = func(cfg NetworkConfig) error { return nil }
	mgr.deleteIfaceHook = func(name string) error {
		mu.Lock()
		deleted = append(deleted, name)
		mu.Unlock()
		return nil
	}
	mgr.mu.Unlock()

	baseCfg := NetworkConfig{
		Hostname: "puqnas",
		Interfaces: []NetworkInterfaceConfig{
			{Name: "eth0", Kind: "physical", IPv4Mode: "manual", IPv4Address: "192.168.50.10", IPv4Netmask: "255.255.255.0"},
		},
	}
	if _, err := mgr.ApplyNetworkConfig(baseCfg, false); err != nil {
		t.Fatalf("seed base config: %v", err)
	}

	stagedBridgeCfg := NetworkConfig{
		Hostname: "puqnas",
		Interfaces: []NetworkInterfaceConfig{
			{Name: "eth0", Kind: "physical", IPv4Mode: "dhcp"},
			{Name: "vmbr0", Kind: "bridge", Slaves: []string{"eth0"}, VLANFiltering: true, IPv4Mode: "manual", IPv4Address: "192.168.50.10", IPv4Netmask: "255.255.255.0"},
		},
	}
	res, err := mgr.ApplyNetworkConfig(stagedBridgeCfg, true)
	if err != nil || !res.PendingConfirm {
		t.Fatalf("staged bridge apply failed: res=%+v err=%v", res, err)
	}

	time.Sleep(260 * time.Millisecond)

	mu.Lock()
	rolledBackDeleted := append([]string(nil), deleted...)
	deleted = nil
	mu.Unlock()
	if !slices.Contains(rolledBackDeleted, "vmbr0") {
		t.Fatalf("expected auto-rollback to delete vmbr0, got deleted=%v", rolledBackDeleted)
	}
	ov, err := mgr.GetNetworkOverview()
	if err != nil || ov.PendingConfirm || len(ov.Config.Interfaces) != 1 || ov.Config.Interfaces[0].Name != "eth0" || ov.Config.Interfaces[0].IPv4Mode != "manual" {
		t.Fatalf("expected config reverted to baseline eth0, got %+v err=%v", ov, err)
	}

	res2, err := mgr.ApplyNetworkConfig(stagedBridgeCfg, true)
	if err != nil || !res2.PendingConfirm {
		t.Fatalf("staged bridge apply #2 failed: res=%+v err=%v", res2, err)
	}
	if err := mgr.ConfirmNetworkConfig(res2.PendingID); err != nil {
		t.Fatalf("ConfirmNetworkConfig: %v", err)
	}
	if _, err := mgr.ApplyNetworkConfig(baseCfg, false); err != nil {
		t.Fatalf("staged delete vmbr0 failed: %v", err)
	}
	mu.Lock()
	finalDeleted := append([]string(nil), deleted...)
	mu.Unlock()
	if !slices.Contains(finalDeleted, "vmbr0") {
		t.Fatalf("expected staged bridge removal to delete vmbr0, got deleted=%v", finalDeleted)
	}
}

func TestNetworkDefaultGatewayHandoverToBridge(t *testing.T) {
	raw := NetworkConfig{
		Hostname:                "puqnas",
		DefaultGatewayInterface: "eth0",
		Interfaces: []NetworkInterfaceConfig{
			{Name: "eth0", Kind: "physical", IPv4Mode: "dhcp"},
			{
				Name:          "br0",
				Kind:          "bridge",
				Slaves:        []string{"eth0"},
				VLANFiltering: true,
				IPv4Mode:      "manual",
				IPv4Address:   "192.168.131.67",
				IPv4Netmask:   "255.255.255.0",
				IPv4Gateway:   "192.168.131.1",
			},
		},
	}
	validated, err := ValidateNetworkConfig(raw)
	if err != nil {
		t.Fatalf("ValidateNetworkConfig failed: %v", err)
	}
	if validated.DefaultGatewayInterface != "br0" {
		t.Fatalf("expected DefaultGatewayInterface promoted to br0, got %q", validated.DefaultGatewayInterface)
	}
	if !validated.Interfaces[1].SetDefaultGateway {
		t.Fatalf("expected br0 SetDefaultGateway=true")
	}

	// Also when DefaultGatewayInterface is empty, manual bridge with gateway should become default
	raw2 := raw
	raw2.DefaultGatewayInterface = ""
	validated2, err := ValidateNetworkConfig(raw2)
	if err != nil {
		t.Fatalf("ValidateNetworkConfig (empty gw iface) failed: %v", err)
	}
	if validated2.DefaultGatewayInterface != "br0" {
		t.Fatalf("expected DefaultGatewayInterface auto-selected as br0, got %q", validated2.DefaultGatewayInterface)
	}
}

func TestEnslavedInterfaceIPv4NoneAndNormalization(t *testing.T) {
	cfg := NetworkConfig{
		DefaultGatewayInterface: "br0",
		Interfaces: []NetworkInterfaceConfig{
			{
				Name:     "eth0",
				Kind:     "physical",
				IPv4Mode: "dhcp",
			},
			{
				Name:     "eth1",
				Kind:     "physical",
				IPv4Mode: "none",
			},
			{
				Name:        "br0",
				Kind:        "bridge",
				IPv4Mode:    "manual",
				IPv4Address: "192.168.131.67",
				IPv4Netmask: "255.255.255.0",
				IPv4Gateway: "192.168.131.1",
				Slaves:      []string{"eth0"},
			},
		},
	}

	validated, err := ValidateNetworkConfig(cfg)
	if err != nil {
		t.Fatalf("ValidateNetworkConfig failed: %v", err)
	}
	for _, iface := range validated.Interfaces {
		if iface.Name == "eth0" && iface.IPv4Mode != "none" {
			t.Fatalf("expected enslaved eth0 ipv4_mode normalized to 'none', got %q", iface.IPv4Mode)
		}
		if iface.Name == "eth1" && iface.IPv4Mode != "none" {
			t.Fatalf("expected eth1 ipv4_mode 'none' preserved, got %q", iface.IPv4Mode)
		}
	}
}

func TestReadBridgeUplinkPortsIgnoresVMTapsAndVeths(t *testing.T) {
	sysRoot := t.TempDir()
	brifDir := filepath.Join(sysRoot, "class", "net", "br0", "brif")
	if err := os.MkdirAll(brifDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"eth0", "bond0", "tapf983662ei0", "vnet0", "veth123abc"} {
		if err := os.WriteFile(filepath.Join(brifDir, port), []byte{}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := readBridgeUplinkPorts("br0", sysRoot)
	want := []string{"bond0", "eth0"}
	if !slices.Equal(got, want) {
		t.Fatalf("readBridgeUplinkPorts = %v, want %v", got, want)
	}
}

func TestConfirmNetworkConfigIsIdempotent(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	mgr.mu.Lock()
	mgr.networkRollbackDelay = 5 * time.Second
	mgr.applyNetworkHook = func(cfg NetworkConfig) error { return nil }
	mgr.mu.Unlock()

	res, err := mgr.ApplyNetworkConfig(NetworkConfig{
		Hostname: "puq-nas",
		Interfaces: []NetworkInterfaceConfig{
			{Name: "eth0", Kind: "physical", IPv4Mode: "dhcp"},
		},
	}, true)
	if err != nil {
		t.Fatalf("ApplyNetworkConfig failed: %v", err)
	}
	if !res.PendingConfirm || res.PendingID == "" {
		t.Fatalf("expected pending_confirm=true with pending_id, got %+v", res)
	}
	if err := mgr.ConfirmNetworkConfig(res.PendingID); err != nil {
		t.Fatalf("first ConfirmNetworkConfig failed: %v", err)
	}
	if err := mgr.ConfirmNetworkConfig(res.PendingID); err != nil {
		t.Fatalf("second ConfirmNetworkConfig with same pendingID should be idempotent, got: %v", err)
	}
	if err := mgr.ConfirmNetworkConfig("other-id"); err == nil {
		t.Fatal("expected error for unknown pendingID after confirmation")
	}
}

func TestUDHCPCScriptsPreserveAddressOnRenew(t *testing.T) {
	scripts := []string{
		filepath.Join("..", "..", "build", "rootfs", "build-dev-bundle.py"),
		filepath.Join("..", "..", "build", "boot-usb", "build-boot-usb.py"),
	}
	for _, path := range scripts {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(raw)
		start := strings.Index(text, "case \"$1\" in\n  deconfig)")
		if start == -1 {
			t.Fatalf("%s missing case \"$1\" in deconfig) handler", path)
		}
		end := strings.Index(text[start:], "esac")
		if end == -1 {
			t.Fatalf("%s missing esac", path)
		}
		block := text[start : start+end]
		if strings.Contains(block, "addr flush") {
			t.Fatalf("%s udhcpc.script must never run addr flush (destroys Docker NAT conntrack)", path)
		}
		if !strings.Contains(block, `"$IP" link set dev "$interface" up`) {
			t.Fatalf("%s deconfig) must keep link up without flushing IPv4", path)
		}
		if !strings.Contains(block, `"$IP" -4 addr replace "${ip}/${PREFIX}" dev "$interface"`) {
			t.Fatalf("%s bound|renew) must update IPv4 in-place via \"$IP\" -4 addr replace", path)
		}
	}
}
