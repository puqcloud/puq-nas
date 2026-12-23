// SPDX-License-Identifier: GPL-3.0-or-later

package boot

import (
	"fmt"
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestNextBootDecisionAndRollback(t *testing.T) {
	// Normal boot on active slot-a.
	st := BootState{ActiveSlot: "slot-a"}
	chosen, upd, dirty, rolled := NextBootDecision(st)
	if chosen != "slot-a" || dirty || rolled || upd.BootAttempts != 0 {
		t.Fatalf("unexpected normal decision: chosen=%s dirty=%v rolled=%v upd=%+v", chosen, dirty, rolled, upd)
	}

	// Stage pending slot-b: attempt 1 -> slot-b.
	st = StagePendingSlot(st, "slot-b", "0.2.0", "0.1.0-dev")
	chosen, upd, dirty, rolled = NextBootDecision(st)
	if chosen != "slot-b" || !dirty || rolled || upd.BootAttempts != 1 {
		t.Fatalf("expected attempt 1 on slot-b: chosen=%s dirty=%v rolled=%v upd=%+v", chosen, dirty, rolled, upd)
	}

	// Attempt 2 -> slot-b.
	chosen, upd, dirty, rolled = NextBootDecision(upd)
	if chosen != "slot-b" || !dirty || rolled || upd.BootAttempts != 2 {
		t.Fatalf("expected attempt 2 on slot-b: chosen=%s dirty=%v rolled=%v upd=%+v", chosen, dirty, rolled, upd)
	}

	// Attempt 3 exceeds max (2) -> automatic rollback to slot-a.
	chosen, upd, dirty, rolled = NextBootDecision(upd)
	if chosen != "slot-a" || !dirty || !rolled || upd.PendingSlot != "" || upd.BootAttempts != 0 || upd.LastRollbackReason == "" {
		t.Fatalf("expected rollback to slot-a: chosen=%s dirty=%v rolled=%v upd=%+v", chosen, dirty, rolled, upd)
	}

	// CommitHealthyBoot promotes slot-b when running on slot-b.
	pending := StagePendingSlot(BootState{ActiveSlot: "slot-a", OSVersion: "0.1.0"}, "slot-b", "0.2.0", "0.1.0-dev")
	if pending.OSVersion != "0.1.0" || pending.PendingVersion != "0.2.0" {
		t.Fatalf("StagePendingSlot should preserve active OSVersion and set PendingVersion, got %+v", pending)
	}
	pending.BootAttempts = 1
	committed, changed := CommitHealthyBoot(pending, "slot-b")
	if !changed || committed.ActiveSlot != "slot-b" || committed.PendingSlot != "" || committed.PendingVersion != "" || committed.OSVersion != "0.2.0" || committed.BootAttempts != 0 {
		t.Fatalf("expected commit to slot-b: changed=%v committed=%+v", changed, committed)
	}

	// ClearPendingSlot discards staged update cleanly.
	cleared := ClearPendingSlot(pending)
	if cleared.PendingSlot != "" || cleared.PendingVersion != "" || cleared.BootAttempts != 0 || cleared.OSVersion != "0.1.0" {
		t.Fatalf("unexpected ClearPendingSlot result: %+v", cleared)
	}
}

func TestAtomicWriteAndReadBootState(t *testing.T) {
	dir := t.TempDir()
	in := BootState{
		ActiveSlot:     "slot-a",
		PendingSlot:    "slot-b",
		BootAttempts:   1,
		OSVersion:      "0.2.0",
		MinBootVersion: "0.1.0-dev",
	}
	if err := AtomicWriteBootState(dir, in); err != nil {
		t.Fatalf("AtomicWriteBootState: %v", err)
	}
	out, err := ReadBootState(dir)
	if err != nil {
		t.Fatalf("ReadBootState: %v", err)
	}
	if out.ActiveSlot != "slot-a" || out.PendingSlot != "slot-b" || out.BootAttempts != 1 {
		t.Fatalf("unexpected boot state roundtrip: %+v", out)
	}
}

func TestDiscoverPrimarySystemUUID(t *testing.T) {
	disks := []system.DiskInfo{
		{Name: "sdg", DevPath: "/dev/sdg", IsBootUSB: true, ReadOnly: true},
		{Name: "sda", DevPath: "/dev/sda"}, // Empty replacement disk in slot 1.
		{Name: "sdb", DevPath: "/dev/sdb"}, // Foreign NAS disk in slot 2? Wait: deterministic first valid wins.
		{Name: "sdc", DevPath: "/dev/sdc"},
		{Name: "nvme0n1", DevPath: "/dev/nvme0n1"},
	}

	examine := func(part string) (string, error) {
		switch part {
		case "/dev/sda1":
			return "", fmt.Errorf("no md superblock")
		case "/dev/sdb1":
			return "ARRAY /dev/md/sys  metadata=1.2 UUID=11111111:22222222:33333333:44444444 name=puqnas:sys\n", nil
		case "/dev/sdc1":
			return "ARRAY /dev/md/sys  metadata=1.2 UUID=aaaaaaaa:bbbbbbbb:cccccccc:dddddddd name=puqnas:sys\n", nil
		case "/dev/nvme0n1p1":
			return "ARRAY /dev/md/sys  metadata=1.2 UUID=11111111:22222222:33333333:44444444 name=puqnas:sys\n", nil
		default:
			return "", fmt.Errorf("not found")
		}
	}

	primary, foreign := DiscoverPrimarySystemUUID(disks, examine)
	if primary != "11111111:22222222:33333333:44444444" {
		t.Fatalf("unexpected primary UUID: %q", primary)
	}
	if len(foreign) != 1 || foreign[0] != "aaaaaaaa:bbbbbbbb:cccccccc:dddddddd" {
		t.Fatalf("unexpected foreign UUIDs: %+v", foreign)
	}
	if InactiveSlot("slot-a") != "slot-b" || InactiveSlot("slot-b") != "slot-a" {
		t.Fatal("InactiveSlot broken")
	}
}

func TestABRollbackDiskPersistence(t *testing.T) {
	dir := t.TempDir()
	st := StagePendingSlot(BootState{ActiveSlot: "slot-a", OSVersion: "0.8.0-dev"}, "slot-b", "0.9.0-dev", "0.1.0-dev")
	if err := AtomicWriteBootState(dir, st); err != nil {
		t.Fatalf("AtomicWriteBootState staged: %v", err)
	}

	// Simulate two failed boot attempts on slot-b followed by third boot triggering automatic rollback.
	var chosen string
	var rolled bool
	for attempt := 1; attempt <= 3; attempt++ {
		cur, err := ReadBootState(dir)
		if err != nil {
			t.Fatalf("ReadBootState attempt %d: %v", attempt, err)
		}
		var upd BootState
		var dirty bool
		chosen, upd, dirty, rolled = NextBootDecision(cur)
		if dirty {
			if err := AtomicWriteBootState(dir, upd); err != nil {
				t.Fatalf("AtomicWriteBootState attempt %d: %v", attempt, err)
			}
		}
	}

	if chosen != "slot-a" || !rolled {
		t.Fatalf("expected 3rd boot decision to rollback to slot-a, got chosen=%q rolled=%v", chosen, rolled)
	}
	finalState, err := ReadBootState(dir)
	if err != nil {
		t.Fatalf("ReadBootState final: %v", err)
	}
	if finalState.PendingSlot != "" || finalState.BootAttempts != 0 || finalState.LastRollbackReason == "" {
		t.Fatalf("expected persisted rollback state, got %+v", finalState)
	}
}
