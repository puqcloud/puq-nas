// SPDX-License-Identifier: GPL-3.0-or-later

package hwclaim

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestBrokerAcquireConflictAndRelease(t *testing.T) {
	b := NewBroker(filepath.Join(t.TempDir(), "hw-claims.json"))

	err := b.Acquire([]Claim{
		{
			DeviceKey:    "pci:0000:01:00.0",
			Kind:         "pci",
			OwnerService: "vm",
			OwnerID:      "vm:100",
			OwnerLabel:   "win11-gaming",
			IOMMUGroup:   "12",
		},
	})
	if err != nil {
		t.Fatalf("initial Acquire failed: %v", err)
	}

	// Conflicting owner on same IOMMU group must fail.
	err = b.Acquire([]Claim{
		{
			DeviceKey:    "pci:0000:01:00.1",
			Kind:         "pci",
			OwnerService: "apps",
			OwnerID:      "container:jellyfin",
			OwnerLabel:   "jellyfin",
			IOMMUGroup:   "12",
		},
	})
	if !errors.Is(err, ErrClaimConflict) {
		t.Fatalf("expected ErrClaimConflict, got %v", err)
	}

	// Same owner re-acquiring is idempotent.
	err = b.Acquire([]Claim{
		{
			DeviceKey:    "pci:0000:01:00.0",
			Kind:         "pci",
			OwnerService: "vm",
			OwnerID:      "vm:100",
			OwnerLabel:   "win11-gaming",
			IOMMUGroup:   "12",
		},
	})
	if err != nil {
		t.Fatalf("idempotent re-acquire failed: %v", err)
	}

	if err := b.ReleaseOwner("vm:100"); err != nil {
		t.Fatalf("ReleaseOwner failed: %v", err)
	}
	if len(b.List()) != 0 {
		t.Fatalf("expected 0 claims after release, got %d", len(b.List()))
	}
}
