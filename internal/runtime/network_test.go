// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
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
