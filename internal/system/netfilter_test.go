// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNetworkInterfaceTopologyClassification(t *testing.T) {
	sysRoot := t.TempDir()

	mkNet := func(name string) string {
		dir := filepath.Join(sysRoot, "class", "net", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// Simulate eth1 + eth2 enslaved in bond0, and bond0 + KVM guest vnet0 enslaved in br0.
	eth0Dir := mkNet("eth0")
	_ = eth0Dir
	eth1Dir := mkNet("eth1")
	eth2Dir := mkNet("eth2")
	bond0Dir := mkNet("bond0")
	br0Dir := mkNet("br0")
	vnet0Dir := mkNet("vnet0")

	if err := os.Symlink("../bond0", filepath.Join(eth1Dir, "master")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../bond0", filepath.Join(eth2Dir, "master")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../br0", filepath.Join(bond0Dir, "master")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../br0", filepath.Join(vnet0Dir, "master")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(br0Dir, "brif"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../bond0", filepath.Join(br0Dir, "brif", "bond0")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../vnet0", filepath.Join(br0Dir, "brif", "vnet0")); err != nil {
		t.Fatal(err)
	}

	// Simulate Docker default bridge + Docker Compose bridge with veth endpoint.
	mkNet("docker0")
	dockerComposeBr := mkNet("br-480a1d2252eb")
	if err := os.MkdirAll(filepath.Join(dockerComposeBr, "brif"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkNet("veth2925d2c")
	if err := os.Symlink("../../veth2925d2c", filepath.Join(dockerComposeBr, "brif", "veth2925d2c")); err != nil {
		t.Fatal(err)
	}

	// Simulate user/KVM named bridges and VLANs.
	for _, keepName := range []string{"br1", "br-lan", "br-vm", "br-storage", "virbr0", "bond-storage", "bond0.20", "br0.30", "eth0.10"} {
		mkNet(keepName)
	}

	// Edge case: a 12-hex br- name that actually enslaves a physical NIC (eth0) must NOT be treated as Docker.
	unusualUserBr := mkNet("br-abcdef012345")
	if err := os.MkdirAll(filepath.Join(unusualUserBr, "brif"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../eth0", filepath.Join(unusualUserBr, "brif", "eth0")); err != nil {
		t.Fatal(err)
	}

	for _, internalName := range []string{
		"lo", "bonding_masters", "docker0", "docker_gwbridge",
		"br-480a1d2252eb", "br-e54af5f6b7ca",
		"veth2925d2c", "vnet0", "tap0", "tun0", "cni0", "flannel.1", "cali123", "dummy0",
	} {
		if !IsInternalContainerInterface(internalName, sysRoot) {
			t.Fatalf("expected %q to be classified as internal container/virtual interface", internalName)
		}
	}

	for _, lanName := range []string{
		"eth0", "eth1", "eno1", "enp3s0",
		"bond0", "bond-storage",
		"br0", "br1", "br-lan", "br-vm", "br-storage", "virbr0", "br-abcdef012345",
		"eth0.10", "bond0.20", "br0.30",
	} {
		if IsInternalContainerInterface(lanName, sysRoot) {
			t.Fatalf("expected %q to be preserved as host/NAS/VM LAN interface", lanName)
		}
	}

	// Verify L2 slave detection for eth1 -> bond0 -> br0 hierarchy.
	for _, enslaved := range []string{"eth1", "eth2", "bond0", "vnet0"} {
		if !IsEnslavedInterface(enslaved, sysRoot) {
			t.Fatalf("expected %q to be detected as enslaved L2 member port", enslaved)
		}
	}
	for _, topLevel := range []string{"eth0", "br0", "br1", "br-lan", "br-vm", "bond0.20", "br0.30"} {
		if IsEnslavedInterface(topLevel, sysRoot) {
			t.Fatalf("expected %q to be detected as top-level L3 interface", topLevel)
		}
	}
}
