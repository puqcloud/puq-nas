// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestParseMDStatProgress(t *testing.T) {
	sample := `Personalities : [raid1] [raid6] [raid5] [raid4] 
md0 : active raid1 sda1[0] sdb1[1]
      10475520 blocks super 1.2 [2/2] [UU]
      bitmap: 1/1 pages [4KB], 65536KB chunk

md10 : active raid5 sdd3[3] sdc3[2] sdb3[1] sda3[0]
      31404032 blocks super 1.2 level 5, 512k chunk, algorithm 2 [4/4] [UUUU]
      [====>................]  reshape = 24.5% (1285120/5234005) finish=1.8min speed=36496K/sec
      bitmap: 0/1 pages [0KB], 65536KB chunk

md11 : active raid6 sde3[4] sdd3[3] sdc3[2] sdb3[1] sda3[0]
      15695872 blocks super 1.2 level 6, 512k chunk, algorithm 2 [5/4] [UUUU_]
      [=============>.......]  recovery = 68.2% (3571200/5231957) finish=0.4min speed=120100K/sec

md12 : active raid5 sda4[0] sdb4[1] sdc4[2]
      10467328 blocks super 1.2 level 5, 512k chunk, algorithm 2 [3/3] [UUU]
      [====>................]  check = 21.0% (1099060/5233664) finish=2.5min speed=27400K/sec

unused devices: <none>
`
	res := ParseMDStatProgress(sample)
	if _, ok := res["md0"]; ok {
		t.Fatalf("expected idle md0 not to be present in active jobs")
	}
	if len(res) != 3 {
		t.Fatalf("expected 3 active jobs, got %d: %+v", len(res), res)
	}
	if res["md10"].Operation != "reshape" || res["md10"].Percent != 24.5 || res["md10"].ETAText != "Time left: 1.8min" || res["md10"].Speed != "36496K/sec" || res["md10"].SpeedKBps != 36496 {
		t.Fatalf("unexpected md10 parsed job: %+v", res["md10"])
	}
	if res["md11"].Operation != "recovery" || res["md11"].Percent != 68.2 || !res["md11"].Busy {
		t.Fatalf("unexpected md11 parsed job: %+v", res["md11"])
	}
	if res["md12"].Operation != "scrub" || res["md12"].Percent != 21.0 {
		t.Fatalf("unexpected md12 parsed job: %+v", res["md12"])
	}
}

func TestParseMDSpeedKBps(t *testing.T) {
	tests := []struct {
		raw  string
		want float64
	}{
		{"2048B/sec", 2},
		{"36496K/sec", 36496},
		{"120100K/sec", 120100},
		{"1.5M/sec", 1536},
		{"2G/sec", 2097152},
		{"unknown", 0},
	}
	for _, tc := range tests {
		if got := parseMDSpeedKBps(tc.raw); got != tc.want {
			t.Fatalf("parseMDSpeedKBps(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestPowerPreflightIncludesP5Operations(t *testing.T) {
	m := NewManager(nil)
	m.setCacheJob("cache-1", &PoolJobStatus{
		Operation: "repair",
		Label:     "Repairing SSD Cache",
		Percent:   30,
		Busy:      true,
	})
	m.setActiveErase("/dev/sde", true)
	m.benchmarkJobs["uuid-sdf"] = &DriveBenchmarkJob{
		ID:             "bench-1",
		Device:         "/dev/sdf",
		Status:         benchmarkStatusRunning,
		CurrentTest:    "write",
		CompletedTests: 1,
		TotalTests:     3,
	}

	res := m.PowerPreflight()
	if res.CanPowerAction {
		t.Fatal("expected CanPowerAction=false while cache repair and secure erase are active")
	}
	if len(res.CriticalTasks) < 2 {
		t.Fatalf("expected at least 2 critical tasks (cache + secure erase), got %+v", res.CriticalTasks)
	}
	hasBenchmarkWarning := false
	for _, wt := range res.WarningTasks {
		if wt.Operation == "benchmark" && wt.Target == "/dev/sdf" {
			hasBenchmarkWarning = true
		}
	}
	if !hasBenchmarkWarning {
		t.Fatalf("expected running benchmark in warning_tasks, got %+v", res.WarningTasks)
	}
}

func TestParseMDStatProgressDelayedAndAggregateMonotonic(t *testing.T) {
	sample := `Personalities : [raid6]
md10 : active raid6 sdc3[0] sde3[1] sdf3[2] sdh3[3] sdi3[4] sdk3[5] sdn3[6]
      41779200 blocks super 1.2 level 6, 512k chunk, algorithm 2 [7/7] [UUUUUUU]

md11 : active raid6 sdc4[0] sde4[1] sdf4[2] sdh4[3] sdk4[4]
      31457280 blocks super 1.2 level 6, 512k chunk, algorithm 2 [5/4] [UUUU_]
      [==========>..........]  recovery = 50.0% (5242880/10485760) finish=1.0min speed=102400K/sec

md12 : active raid6 sdc5[0] sde5[1] sdf5[2] sdh5[3]
      20971520 blocks super 1.2 level 6, 512k chunk, algorithm 2 [4/3] [UUU_]
      resync=DELAYED
`
	prog := ParseMDStatProgress(sample)
	if _, ok := prog["md10"]; ok {
		t.Fatalf("expected completed md10 not to be active in ParseMDStatProgress")
	}
	if !prog["md11"].Busy || prog["md11"].Delayed || prog["md11"].Percent != 50.0 {
		t.Fatalf("unexpected md11 progress: %+v", prog["md11"])
	}
	if !prog["md12"].Busy || !prog["md12"].Delayed {
		t.Fatalf("expected md12 DELAYED to be parsed as Busy+Delayed: %+v", prog["md12"])
	}

	layers := []MDLayerRecord{
		{Index: 1, MDDev: "/dev/md10", SliceBytes: 8 * 1024 * 1024 * 1024},
		{Index: 2, MDDev: "/dev/md11", SliceBytes: 10 * 1024 * 1024 * 1024},
		{Index: 3, MDDev: "/dev/md12", SliceBytes: 10 * 1024 * 1024 * 1024},
	}
	liveArrays := []system.MDArrayInfo{
		{Name: "md10", SyncStatus: "[7/7] [UUUUUUU]"},
		{Name: "md11", SyncStatus: "[5/4] [UUUU_]", SyncAction: "recovery", Members: []string{"sdc4[0]", "sde4[1]", "sdf4[2]", "sdh4[3]", "sdk4[4]"}},
		{Name: "md12", SyncStatus: "[4/3] [UUU_]", SyncAction: "resync", SyncDelayed: true, Members: []string{"sdc5[0]", "sde5[1]", "sdf5[2]", "sdh5[3]"}},
	}
	agg := aggregatePoolMDProgress(layers, []string{"/dev/md10", "/dev/md11", "/dev/md12"}, prog, liveArrays, 0)
	if agg == nil || !agg.Busy {
		t.Fatalf("expected non-nil busy aggregated job, got %+v", agg)
	}
	// (8 + 5 + 0) / 28 = 46.4%
	if agg.Percent < 46.0 || agg.Percent > 47.0 {
		t.Fatalf("expected weighted aggregate ~46.4%%, got %.2f%%", agg.Percent)
	}
	if agg.ETAText == "" {
		t.Fatalf("expected non-empty combined ETAText")
	}
	// Monotonic clamp check: even if prevMax is 60%, it must never regress.
	aggClamped := aggregatePoolMDProgress(layers, []string{"/dev/md10", "/dev/md11", "/dev/md12"}, prog, liveArrays, 60.0)
	if aggClamped == nil || aggClamped.Percent < 60.0 {
		t.Fatalf("expected monotonic clamp >= 60.0, got %+v", aggClamped)
	}
}
