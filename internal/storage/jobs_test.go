// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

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
