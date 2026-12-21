// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGPUCollectorMultiGPUIntelAndNvidia(t *testing.T) {
	tmp := t.TempDir()
	sysRoot := filepath.Join(tmp, "sys")
	devRoot := filepath.Join(tmp, "dev")

	// Intel iGPU on 0000:00:02.0 (card0 + renderD128)
	pciIntel := filepath.Join(sysRoot, "bus/pci/devices/0000:00:02.0")
	writeTestFile(t, filepath.Join(pciIntel, "vendor"), "0x8086\n")
	writeTestFile(t, filepath.Join(pciIntel, "device"), "0x9a49\n")
	makeTestSymlink(t, filepath.Join(sysRoot, "bus/pci/drivers/i915"), filepath.Join(pciIntel, "driver"))

	card0 := filepath.Join(sysRoot, "class/drm/card0")
	makeTestSymlink(t, pciIntel, filepath.Join(card0, "device"))
	writeTestFile(t, filepath.Join(card0, "gt_act_freq_mhz"), "950\n")
	writeTestFile(t, filepath.Join(card0, "gt_max_freq_mhz"), "1300\n")
	writeTestFile(t, filepath.Join(card0, "gt/gt0/rc6_residency_ms"), "1000\n")
	writeTestFile(t, filepath.Join(pciIntel, "hwmon/hwmon0/temp1_input"), "46500\n")

	render0 := filepath.Join(sysRoot, "class/drm/renderD128")
	makeTestSymlink(t, pciIntel, filepath.Join(render0, "device"))

	// AMD APU on 0000:06:00.0 (card1 + renderD129)
	pciAMD := filepath.Join(sysRoot, "bus/pci/devices/0000:06:00.0")
	writeTestFile(t, filepath.Join(pciAMD, "vendor"), "0x1002\n")
	writeTestFile(t, filepath.Join(pciAMD, "device"), "0x164e\n")
	makeTestSymlink(t, filepath.Join(sysRoot, "bus/pci/drivers/amdgpu"), filepath.Join(pciAMD, "driver"))
	writeTestFile(t, filepath.Join(pciAMD, "gpu_busy_percent"), "34\n")
	writeTestFile(t, filepath.Join(pciAMD, "mem_info_vram_used"), "1073741824\n")
	writeTestFile(t, filepath.Join(pciAMD, "mem_info_vram_total"), "4294967296\n")
	writeTestFile(t, filepath.Join(pciAMD, "hwmon/hwmon1/power1_average"), "22500000\n")
	makeTestSymlink(t, pciAMD, filepath.Join(sysRoot, "class/drm/card1/device"))
	makeTestSymlink(t, pciAMD, filepath.Join(sysRoot, "class/drm/renderD129/device"))

	_ = os.MkdirAll(filepath.Join(devRoot, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(devRoot, "dri/card0"), []byte{}, 0o644)
	_ = os.WriteFile(filepath.Join(devRoot, "dri/renderD128"), []byte{}, 0o644)

	opts := GPUProbeOptions{
		SysRoot: sysRoot,
		DevRoot: devRoot,
		NvidiaRunner: func(_ context.Context) (string, error) {
			return "0, NVIDIA GeForce RTX 4070, 550.90.07, 00000000:01:00.0, 62, 18, 4, 3072, 12288, 54, 115.4, 2100, 2610, 40\n", nil
		},
	}

	col := NewGPUCollector()
	_ = col.Collect(opts)
	time.Sleep(80 * time.Millisecond)
	writeTestFile(t, filepath.Join(card0, "gt/gt0/rc6_residency_ms"), "1020\n")

	gpus := col.Collect(opts)
	if len(gpus) != 3 {
		t.Fatalf("expected 3 GPUs (Intel, NVIDIA, AMD), got %d: %+v", len(gpus), gpus)
	}

	var sawIntel, sawNvidia, sawAMD bool
	for _, g := range gpus {
		switch g.Vendor {
		case "intel":
			sawIntel = true
			if g.ClockMHz != 950 || g.MaxClockMHz != 1300 || g.TempCelsius != 46.5 || !g.SharedMemory || g.UtilPercent <= 0 {
				t.Fatalf("unexpected Intel GPU telemetry: %+v", g)
			}
		case "nvidia":
			sawNvidia = true
			if g.PCISlot != "0000:01:00.0" || g.UtilPercent != 62 || g.EncoderPercent != 18 || g.MemUsedMiB != 3072 {
				t.Fatalf("unexpected NVIDIA GPU telemetry: %+v", g)
			}
		case "amd":
			sawAMD = true
			if g.UtilPercent != 34 || g.MemUsedMiB != 1024 || g.MemTotalMiB != 4096 || g.PowerWatts != 22.5 {
				t.Fatalf("unexpected AMD GPU telemetry: %+v", g)
			}
		}
	}
	if !sawIntel || !sawNvidia || !sawAMD {
		t.Fatalf("missing expected GPU vendor: intel=%v nvidia=%v amd=%v", sawIntel, sawNvidia, sawAMD)
	}
}
