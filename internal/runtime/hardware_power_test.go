// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestHardwarePowerConfigValidationAndApply(t *testing.T) {
	if _, err := NormalizeHardwarePowerConfig(HardwarePowerConfig{InternalHDDSpindownMin: 17}); err == nil {
		t.Fatalf("expected error for invalid spindown minutes")
	}

	tmp := t.TempDir()
	sysRoot := filepath.Join(tmp, "sys")
	netDir := filepath.Join(sysRoot, "class", "net", "eth0")
	_ = os.MkdirAll(filepath.Join(netDir, "device"), 0o755)
	_ = os.WriteFile(filepath.Join(netDir, "address"), []byte("52:54:00:11:22:33\n"), 0o644)
	_ = os.WriteFile(filepath.Join(netDir, "operstate"), []byte("up\n"), 0o644)

	ledDir := filepath.Join(sysRoot, "class", "leds", "platform::power")
	_ = os.MkdirAll(ledDir, 0o755)
	_ = os.WriteFile(filepath.Join(ledDir, "max_brightness"), []byte("255\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ledDir, "brightness"), []byte("255\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ledDir, "trigger"), []byte("none [default-on]\n"), 0o644)

	mdstat := filepath.Join(tmp, "mdstat")
	_ = os.WriteFile(mdstat, []byte("Personalities : [raid1]\nmd0 : active raid1 sda1[0] sdb1[1]\n"), 0o644)

	var ethCalls []string
	var hdparmCalls []string
	wolState := "d"

	opts := HardwarePowerProbeOptions{
		SysRoot:        sysRoot,
		ProcMdstatPath: mdstat,
		EthtoolRunner: func(_ context.Context, args ...string) (string, error) {
			ethCalls = append(ethCalls, strings.Join(args, " "))
			if len(args) >= 4 && args[0] == "-s" && args[2] == "wol" {
				wolState = args[3]
				return "", nil
			}
			return "Settings for eth0:\n\tSupports Wake-on: pumbg\n\tWake-on: " + wolState + "\n", nil
		},
		HdparmRunner: func(_ context.Context, args ...string) (string, error) {
			hdparmCalls = append(hdparmCalls, strings.Join(args, " "))
			return "", nil
		},
		DiskDiscoverer: func() []system.DiskInfo {
			return []system.DiskInfo{
				{Name: "sda", DevPath: "/dev/sda", BusType: "SATA", Rotational: true},
				{Name: "nvme0n1", DevPath: "/dev/nvme0n1", BusType: "NVMe", Rotational: false},
				{Name: "sdb", DevPath: "/dev/sdb", BusType: "USB", Rotational: true, IsBootUSB: true},
			}
		},
	}

	cfg := HardwarePowerConfig{
		WoLEnabledInterfaces:   []string{"eth0"},
		InternalHDDSpindownMin: 30,
		ExternalHDDSpindownMin: 0,
		LEDBrightness:          map[string]int{"platform::power": 64},
	}

	st := ApplyHardwarePowerConfig(context.Background(), cfg, opts)
	if len(st.NICs) != 1 || !st.NICs[0].SupportsWoL || st.NICs[0].CurrentMode != "g" {
		t.Fatalf("expected eth0 WoL applied to g, got %+v", st.NICs)
	}
	if len(st.LEDs) != 1 || st.LEDs[0].Brightness != 64 {
		t.Fatalf("expected chassis LED brightness=64, got %+v", st.LEDs)
	}
	if len(hdparmCalls) != 1 || hdparmCalls[0] != "-S 241 /dev/sda" {
		t.Fatalf("expected hdparm -S 241 only on rotational non-boot /dev/sda, got %+v", hdparmCalls)
	}
	if st.Hibernation.FlashProtectedCount != 1 || st.Hibernation.InternalEligibleHDDCount != 1 {
		t.Fatalf("unexpected hibernation counts: %+v", st.Hibernation)
	}

	// Active resync pauses spindown application.
	_ = os.WriteFile(mdstat, []byte("md2 : active raid5 sda3[0]\n      [==>..] resync = 12.0%\n"), 0o644)
	hdparmCalls = nil
	st2 := ApplyHardwarePowerConfig(context.Background(), cfg, opts)
	if !st2.Hibernation.ActiveSyncPaused || len(hdparmCalls) != 0 {
		t.Fatalf("expected spindown paused during RAID resync, paused=%v calls=%+v", st2.Hibernation.ActiveSyncPaused, hdparmCalls)
	}

	// BUG-T-055: Reject virtual/loopback/traversal WoL NICs and traversal LED keys.
	for _, badNIC := range []string{"lo", "docker0", "../eth0", "bogus99"} {
		if _, err := normalizeHardwarePowerConfigWithSysRoot(HardwarePowerConfig{
			WoLEnabledInterfaces: []string{badNIC},
		}, sysRoot); err == nil {
			t.Fatalf("expected error for invalid WoL NIC %q", badNIC)
		}
	}
	if _, err := normalizeHardwarePowerConfigWithSysRoot(HardwarePowerConfig{
		LEDBrightness: map[string]int{"../../etc/passwd": 1},
	}, sysRoot); err == nil {
		t.Fatalf("expected error for traversal LED key")
	}
}
