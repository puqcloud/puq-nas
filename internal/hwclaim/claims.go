// SPDX-License-Identifier: GPL-3.0-or-later

package hwclaim

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// DefaultClaimsPath is the shared lockable registry used by puqnas-vm and puqnas-apps.
const DefaultClaimsPath = "/run/puqnas/hw-claims.json"

// Claim represents an exclusive hardware assignment held by a running VM or container.
type Claim struct {
	DeviceKey    string `json:"device_key"`
	Kind         string `json:"kind"`          // "pci" | "usb" | "gpu"
	OwnerService string `json:"owner_service"` // "vm" | "apps"
	OwnerID      string `json:"owner_id"`      // e.g. "vm:100" or "container:plex"
	OwnerLabel   string `json:"owner_label"`   // human-readable VM or container name
	IOMMUGroup   string `json:"iommu_group,omitempty"`
	ClaimedAt    string `json:"claimed_at"`
}

// ErrClaimConflict indicates a hardware device is already exclusively claimed by another workload.
var ErrClaimConflict = errors.New("hardware device is already in use")

type claimFile struct {
	Claims map[string]Claim `json:"claims"`
}

// Broker coordinates exclusive PCI/VFIO and USB claims across services using flock.
type Broker struct {
	path string
}

// NewBroker returns a Broker backed by path (defaults to DefaultClaimsPath).
func NewBroker(path string) *Broker {
	if strings.TrimSpace(path) == "" {
		path = DefaultClaimsPath
	}
	return &Broker{path: path}
}

func (b *Broker) withLock(write bool, fn func(*claimFile) error) error {
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return err
	}
	lockPath := b.path + ".lock"
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()

	how := syscall.LOCK_SH
	if write {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(lf.Fd()), how); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	cf := &claimFile{Claims: map[string]Claim{}}
	if raw, err := os.ReadFile(b.path); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, cf)
		if cf.Claims == nil {
			cf.Claims = map[string]Claim{}
		}
	}

	if err := fn(cf); err != nil {
		return err
	}

	if write {
		data, err := json.MarshalIndent(cf, "", "  ")
		if err != nil {
			return err
		}
		tmp := b.path + ".tmp"
		if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, b.path)
	}
	return nil
}

// List returns a snapshot map of active claims keyed by DeviceKey.
func (b *Broker) List() map[string]Claim {
	out := map[string]Claim{}
	_ = b.withLock(false, func(cf *claimFile) error {
		for k, v := range cf.Claims {
			out[k] = v
		}
		return nil
	})
	return out
}

// Acquire atomically claims all requested devices for ownerID, failing if any device or its IOMMU group is claimed by another owner.
func (b *Broker) Acquire(claims []Claim) error {
	if len(claims) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return b.withLock(true, func(cf *claimFile) error {
		for _, c := range claims {
			key := strings.TrimSpace(c.DeviceKey)
			if key == "" {
				continue
			}
			if existing, ok := cf.Claims[key]; ok && existing.OwnerID != c.OwnerID {
				return fmt.Errorf("%w: %s is currently assigned to %s (%s)", ErrClaimConflict, key, existing.OwnerLabel, existing.OwnerID)
			}
			if c.IOMMUGroup != "" {
				for _, existing := range cf.Claims {
					if existing.IOMMUGroup == c.IOMMUGroup && existing.OwnerID != c.OwnerID {
						return fmt.Errorf("%w: IOMMU group %s (%s) is currently assigned to %s (%s)", ErrClaimConflict, c.IOMMUGroup, key, existing.OwnerLabel, existing.OwnerID)
					}
				}
			}
		}
		for _, c := range claims {
			key := strings.TrimSpace(c.DeviceKey)
			if key == "" {
				continue
			}
			c.DeviceKey = key
			if c.ClaimedAt == "" {
				c.ClaimedAt = now
			}
			cf.Claims[key] = c
		}
		return nil
	})
}

// ReleaseOwner removes all claims held by ownerID.
func (b *Broker) ReleaseOwner(ownerID string) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil
	}
	return b.withLock(true, func(cf *claimFile) error {
		for k, c := range cf.Claims {
			if c.OwnerID == ownerID {
				delete(cf.Claims, k)
			}
		}
		return nil
	})
}
