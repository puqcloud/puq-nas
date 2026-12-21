// SPDX-License-Identifier: GPL-3.0-or-later

package boot

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func sampleMDExamine(uuid, name string, raidDevices int, events uint64, role int) string {
	return fmt.Sprintf(`        Magic : a92b4efc
      Version : 1.2
  Feature Map : 0x1
   Array UUID : %s
         Name : %s
Creation Time : Sat Dec 12 05:00:00 2026
   Raid Level : raid1
 Raid Devices : %d
 Avail Dev Size : 20969472 sectors (10.00 GiB 10.74 GB)
        State : clean
  Update Time : Sat Dec 12 06:09:53 2026
       Events : %d
  Device Role : Active device %d
`, uuid, name, raidDevices, events, role)
}

func TestParseExamineFull(t *testing.T) {
	rawSys := sampleMDExamine("e14b72cc:4d6b09e5:bfa35457:571d50f4", "puqnas:sys", 5, 124, 0)
	meta, ok := ParseExamineFull("/dev/sda1", rawSys)
	if !ok {
		t.Fatalf("expected ParseExamineFull to succeed on sys superblock")
	}
	if meta.PartPath != "/dev/sda1" ||
		meta.UUID != "e14b72cc:4d6b09e5:bfa35457:571d50f4" ||
		meta.Name != "puqnas:sys" ||
		meta.RaidDevices != 5 ||
		meta.Events != 124 {
		t.Fatalf("unexpected parsed sys metadata: %+v", meta)
	}

	rawSwap := sampleMDExamine("ce0e4a93:69d5c10f:8e708af5:977b7405", "puqnas:swap  (local to host puqnas-vm4000)", 6, 30, 5)
	swapMeta, ok := ParseExamineFull("/dev/sdf2", rawSwap)
	if !ok {
		t.Fatalf("expected ParseExamineFull to succeed on swap superblock")
	}
	if swapMeta.UUID != "ce0e4a93:69d5c10f:8e708af5:977b7405" ||
		swapMeta.Name != "puqnas:swap" ||
		swapMeta.RaidDevices != 6 ||
		swapMeta.Events != 30 {
		t.Fatalf("unexpected parsed swap metadata: %+v", swapMeta)
	}

	if _, ok := ParseExamineFull("/dev/sdg1", "no superblock"); ok {
		t.Fatalf("expected invalid superblock text to fail")
	}
}

func TestSelectBestMDMembersMixedCohorts(t *testing.T) {
	sysUUID := "e14b72cc:4d6b09e5:bfa35457:571d50f4"
	swapUUID := "ce0e4a93:69d5c10f:8e708af5:977b7405"
	foreignUUID := "aaaaaaaa:bbbbbbbb:cccccccc:dddddddd"

	disks := []system.DiskInfo{
		{DevPath: "/dev/sda"},
		{DevPath: "/dev/sdb"},
		{DevPath: "/dev/sdc"},
		{DevPath: "/dev/sdd"},
		{DevPath: "/dev/sde"},
		{DevPath: "/dev/sdf"},
		{DevPath: "/dev/sdg", IsBootUSB: true},
		{DevPath: "/dev/sdh"},
	}

	superblocks := map[string]string{
		"/dev/sda1": sampleMDExamine(sysUUID, "puqnas:sys", 5, 124, 0),
		"/dev/sdb1": sampleMDExamine(sysUUID, "puqnas:sys", 5, 124, 1),
		"/dev/sdc1": sampleMDExamine(sysUUID, "puqnas:sys", 5, 124, 2),
		"/dev/sdd1": sampleMDExamine(sysUUID, "puqnas:sys", 5, 124, 4),
		"/dev/sde1": sampleMDExamine(sysUUID, "puqnas:sys", 5, 124, 3),
		"/dev/sdf1": sampleMDExamine(sysUUID, "puqnas:sys", 6, 62, 5),
		"/dev/sdg1": sampleMDExamine(sysUUID, "puqnas:sys", 99, 999, 0),
		"/dev/sdh1": sampleMDExamine(foreignUUID, "puqnas:sys", 2, 500, 0),

		"/dev/sda2": sampleMDExamine(swapUUID, "puqnas:swap", 5, 69, 0),
		"/dev/sdb2": sampleMDExamine(swapUUID, "puqnas:swap", 5, 69, 1),
		"/dev/sdc2": sampleMDExamine(swapUUID, "puqnas:swap", 5, 69, 2),
		"/dev/sdd2": sampleMDExamine(swapUUID, "puqnas:swap", 5, 69, 4),
		"/dev/sde2": sampleMDExamine(swapUUID, "puqnas:swap", 5, 69, 3),
		"/dev/sdf2": sampleMDExamine(swapUUID, "puqnas:swap", 6, 30, 5),
	}

	examineFn := func(part string) (string, error) {
		out, ok := superblocks[part]
		if !ok {
			return "", errors.New("no superblock")
		}
		return out, nil
	}

	bestSys, staleSys := SelectBestMDMembers(disks, 1, sysUUID, examineFn)
	wantBestSys := []string{"/dev/sda1", "/dev/sdb1", "/dev/sdc1", "/dev/sdd1", "/dev/sde1"}
	wantStaleSys := []string{"/dev/sdf1"}
	if !reflect.DeepEqual(bestSys, wantBestSys) {
		t.Fatalf("bestSys = %v, want %v", bestSys, wantBestSys)
	}
	if !reflect.DeepEqual(staleSys, wantStaleSys) {
		t.Fatalf("staleSys = %v, want %v", staleSys, wantStaleSys)
	}

	bestSwap, staleSwap := SelectBestMDMembers(disks, 2, swapUUID, examineFn)
	wantBestSwap := []string{"/dev/sda2", "/dev/sdb2", "/dev/sdc2", "/dev/sdd2", "/dev/sde2"}
	wantStaleSwap := []string{"/dev/sdf2"}
	if !reflect.DeepEqual(bestSwap, wantBestSwap) {
		t.Fatalf("bestSwap = %v, want %v", bestSwap, wantBestSwap)
	}
	if !reflect.DeepEqual(staleSwap, wantStaleSwap) {
		t.Fatalf("staleSwap = %v, want %v", staleSwap, wantStaleSwap)
	}
}

func TestSelectBestMDMembersSingleSurvivingNewest(t *testing.T) {
	sysUUID := "11111111:22222222:33333333:44444444"
	disks := []system.DiskInfo{
		{DevPath: "/dev/sda"},
		{DevPath: "/dev/sdb"},
		{DevPath: "/dev/nvme0n1"},
	}

	superblocks := map[string]string{
		"/dev/sda1":     sampleMDExamine(sysUUID, "puqnas:sys", 2, 45, 0),
		"/dev/sdb1":     sampleMDExamine(sysUUID, "puqnas:sys", 1, 88, 0),
		"/dev/nvme0n1p1": sampleMDExamine(sysUUID, "puqnas:sys", 2, 45, 1),
	}

	best, stale := SelectBestMDMembers(disks, 1, sysUUID, func(part string) (string, error) {
		out, ok := superblocks[part]
		if !ok {
			return "", errors.New("missing")
		}
		return out, nil
	})

	if !reflect.DeepEqual(best, []string{"/dev/sdb1"}) {
		t.Fatalf("best = %v, want [/dev/sdb1]", best)
	}
	if !reflect.DeepEqual(stale, []string{"/dev/sda1", "/dev/nvme0n1p1"}) {
		t.Fatalf("stale = %v, want [/dev/sda1 /dev/nvme0n1p1]", stale)
	}
}
