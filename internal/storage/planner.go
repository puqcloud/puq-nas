// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	// SystemReserveBytes is reserved at the start of every disk (10 GiB md0 + 2 GiB md1).
	SystemReserveBytes uint64 = 12 * 1024 * 1024 * 1024
	// DRBDReserveBytes is left unallocated in every LVM VG for v2 HA external DRBD metadata.
	DRBDReserveBytes uint64 = 128 * 1024 * 1024
	// SliceAlignBytes aligns all RAID slice partitions to 4 MiB LVM extent boundaries.
	SliceAlignBytes uint64 = 4 * 1024 * 1024
	// MinSliceBytes prevents tiny unusable RAID slices.
	MinSliceBytes uint64 = 256 * 1024 * 1024
	// gptTailSlack leaves room at disk end for the backup GPT header and alignment.
	gptTailSlack uint64 = 32 * 1024 * 1024
)

// DiskCandidate describes one physical disk selected for a pool plan.
type DiskCandidate struct {
	DevPath   string `json:"dev_path"`
	SizeBytes uint64 `json:"size_bytes"`
	MediaType string `json:"media_type"`
}

// LayerPlan describes one horizontal mdadm RAID layer in a Storage Pool.
type LayerPlan struct {
	Index       int      `json:"index"`
	MDLevel     string   `json:"md_level"`
	SliceBytes  uint64   `json:"slice_bytes"`
	Disks       []string `json:"disks"`
	UsableBytes uint64   `json:"usable_bytes"`
}

// PoolPlan summarizes the calculated RAID layers, usable capacity, DRBD reserve, and unallocated space.
type PoolPlan struct {
	RAIDType         string      `json:"raid_type"`
	DiskCount        int         `json:"disk_count"`
	Layers           []LayerPlan `json:"layers"`
	TotalRawBytes    uint64      `json:"total_raw_bytes"`
	TotalUsableBytes uint64      `json:"total_usable_bytes"`
	DRBDReserveBytes uint64      `json:"drbd_reserve_bytes"`
	MaxVolumeBytes   uint64      `json:"max_volume_bytes"`
	UnallocatedBytes uint64      `json:"unallocated_bytes"`
	Notes            string      `json:"notes"`
}

// AvailableDataBytes computes usable data bytes on a disk past the 12 GiB system area.
func AvailableDataBytes(totalBytes uint64) uint64 {
	if totalBytes <= SystemReserveBytes+gptTailSlack+MinSliceBytes {
		return 0
	}
	avail := totalBytes - SystemReserveBytes - gptTailSlack
	return alignDown(avail, SliceAlignBytes)
}

// PlanPool validates disk selection against RAID rules and calculates horizontal MD slices.
func PlanPool(raidType string, disks []DiskCandidate) (*PoolPlan, error) {
	rt := strings.ToLower(strings.TrimSpace(raidType))
	if len(disks) == 0 {
		return nil, errors.New("select at least one disk")
	}

	seen := make(map[string]bool, len(disks))
	type availDisk struct {
		dev   string
		avail uint64
	}
	items := make([]availDisk, 0, len(disks))
	var totalRaw uint64
	classes := make(map[string]bool)
	mediaSeen := make(map[string]bool)
	for _, d := range disks {
		if seen[d.DevPath] {
			return nil, fmt.Errorf("duplicate disk %s", d.DevPath)
		}
		seen[d.DevPath] = true
		avail := AvailableDataBytes(d.SizeBytes)
		if avail < MinSliceBytes {
			return nil, fmt.Errorf("disk %s has insufficient free data capacity after 12 GiB system reserve", d.DevPath)
		}
		if d.MediaType != "" {
			cls := mediaClass(d.MediaType)
			classes[cls] = true
			mediaSeen[strings.ToUpper(strings.TrimSpace(d.MediaType))] = true
		}
		items = append(items, availDisk{dev: d.DevPath, avail: avail})
		totalRaw += avail
	}
	if classes["HDD"] && classes["FLASH"] {
		return nil, errors.New("cannot mix HDD and SSD/NVMe drives in the same storage pool")
	}
	mixedNVMeSSD := mediaSeen["NVME"] && mediaSeen["SSD"]

	// Deterministic ascending size sort, breaking ties by device path.
	sort.Slice(items, func(i, j int) bool {
		if items[i].avail == items[j].avail {
			return items[i].dev < items[j].dev
		}
		return items[i].avail < items[j].avail
	})

	minAvail := items[0].avail
	devNames := make([]string, len(items))
	for i, it := range items {
		devNames[i] = it.dev
	}

	plan := &PoolPlan{
		RAIDType:         rt,
		DiskCount:        len(items),
		TotalRawBytes:    totalRaw,
		DRBDReserveBytes: DRBDReserveBytes,
	}

	switch rt {
	case "puq-hr1":
		if len(items) == 1 {
			plan.Layers = []LayerPlan{{
				Index:       1,
				MDLevel:     "raid1",
				SliceBytes:  minAvail,
				Disks:       devNames,
				UsableBytes: minAvail,
			}}
			plan.TotalUsableBytes = minAvail
			plan.Notes = "Single-drive PUQ-HR1 without fault tolerance yet; adding a second drive enables 1-disk mirror redundancy."
		} else {
			used := make([]uint64, len(items))
			layerIdx := 1
			for {
				var activeIdx []int
				var tierMin uint64
				for i, it := range items {
					rem := alignDown(it.avail-used[i], SliceAlignBytes)
					if rem >= MinSliceBytes {
						activeIdx = append(activeIdx, i)
						if tierMin == 0 || rem < tierMin {
							tierMin = rem
						}
					}
				}
				if len(activeIdx) < 2 {
					if len(activeIdx) == 1 {
						idx := activeIdx[0]
						plan.UnallocatedBytes = items[idx].avail - used[idx]
					}
					break
				}
				tierDisks := make([]string, len(activeIdx))
				for k, idx := range activeIdx {
					tierDisks[k] = items[idx].dev
					used[idx] += tierMin
				}
				lvl := "raid1"
				usable := tierMin
				if len(activeIdx) >= 3 {
					lvl = "raid5"
					usable = tierMin * uint64(len(activeIdx)-1)
				}
				plan.Layers = append(plan.Layers, LayerPlan{
					Index:       layerIdx,
					MDLevel:     lvl,
					SliceBytes:  tierMin,
					Disks:       tierDisks,
					UsableBytes: usable,
				})
				plan.TotalUsableBytes += usable
				layerIdx++
			}
			plan.Notes = "PUQ-HR1 horizontal RAID slicing maximizes capacity across mixed disk sizes with 1-disk fault tolerance."
		}

	case "puq-hr2":
		if len(items) < 4 {
			return nil, errors.New("PUQ-HR2 requires at least 4 disks")
		}
		used := make([]uint64, len(items))
		layerIdx := 1
		for {
			var activeIdx []int
			var tierMin uint64
			for i, it := range items {
				rem := alignDown(it.avail-used[i], SliceAlignBytes)
				if rem >= MinSliceBytes {
					activeIdx = append(activeIdx, i)
					if tierMin == 0 || rem < tierMin {
						tierMin = rem
					}
				}
			}
			if len(activeIdx) < 4 {
				for _, idx := range activeIdx {
					plan.UnallocatedBytes += items[idx].avail - used[idx]
				}
				break
			}
			tierDisks := make([]string, len(activeIdx))
			for k, idx := range activeIdx {
				tierDisks[k] = items[idx].dev
				used[idx] += tierMin
			}
			usable := tierMin * uint64(len(activeIdx)-2)
			plan.Layers = append(plan.Layers, LayerPlan{
				Index:       layerIdx,
				MDLevel:     "raid6",
				SliceBytes:  tierMin,
				Disks:       tierDisks,
				UsableBytes: usable,
			})
			plan.TotalUsableBytes += usable
			layerIdx++
		}
		plan.Notes = "PUQ-HR2 horizontal RAID 6 slicing maximizes capacity across mixed disk sizes with 2-drive fault tolerance."

	case "raid0":
		if len(items) < 2 {
			return nil, errors.New("RAID 0 requires at least 2 disks")
		}
		usable := minAvail * uint64(len(items))
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "raid0", SliceBytes: minAvail, Disks: devNames, UsableBytes: usable}}
		plan.TotalUsableBytes = usable
		plan.UnallocatedBytes = totalRaw - usable
		plan.Notes = "RAID 0 striping across minimum disk slice; zero fault tolerance."

	case "raid1":
		if len(items) < 2 || len(items) > 4 {
			return nil, errors.New("RAID 1 requires 2 to 4 disks")
		}
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "raid1", SliceBytes: minAvail, Disks: devNames, UsableBytes: minAvail}}
		plan.TotalUsableBytes = minAvail
		plan.UnallocatedBytes = totalRaw - (minAvail * uint64(len(items)))
		plan.Notes = fmt.Sprintf("RAID 1 mirror tolerating up to %d disk failures.", len(items)-1)

	case "raid5":
		if len(items) < 3 {
			return nil, errors.New("RAID 5 requires at least 3 disks")
		}
		usable := minAvail * uint64(len(items)-1)
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "raid5", SliceBytes: minAvail, Disks: devNames, UsableBytes: usable}}
		plan.TotalUsableBytes = usable
		plan.UnallocatedBytes = totalRaw - (minAvail * uint64(len(items)))
		plan.Notes = "RAID 5 distributed single parity across minimum disk slice."

	case "raid6":
		if len(items) < 4 {
			return nil, errors.New("RAID 6 requires at least 4 disks")
		}
		usable := minAvail * uint64(len(items)-2)
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "raid6", SliceBytes: minAvail, Disks: devNames, UsableBytes: usable}}
		plan.TotalUsableBytes = usable
		plan.UnallocatedBytes = totalRaw - (minAvail * uint64(len(items)))
		plan.Notes = "RAID 6 dual distributed parity tolerating 2 simultaneous disk failures."

	case "raid10":
		if len(items) < 4 || len(items)%2 != 0 {
			return nil, errors.New("RAID 10 requires an even number of at least 4 disks")
		}
		usable := minAvail * uint64(len(items)/2)
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "raid10", SliceBytes: minAvail, Disks: devNames, UsableBytes: usable}}
		plan.TotalUsableBytes = usable
		plan.UnallocatedBytes = totalRaw - (minAvail * uint64(len(items)))
		plan.Notes = "RAID 10 striped mirrors optimized for high IOPS."

	case "basic":
		if len(items) != 1 {
			return nil, errors.New("Basic mode requires exactly 1 disk")
		}
		plan.Layers = []LayerPlan{{Index: 1, MDLevel: "basic", SliceBytes: items[0].avail, Disks: devNames, UsableBytes: items[0].avail}}
		plan.TotalUsableBytes = items[0].avail
		plan.Notes = "Single-disk Basic pool without redundancy."

	case "jbod":
		if len(items) == 1 {
			plan.Layers = []LayerPlan{{Index: 1, MDLevel: "basic", SliceBytes: items[0].avail, Disks: devNames, UsableBytes: items[0].avail}}
			plan.TotalUsableBytes = items[0].avail
		} else {
			plan.Layers = []LayerPlan{{Index: 1, MDLevel: "linear", SliceBytes: totalRaw, Disks: devNames, UsableBytes: totalRaw}}
			plan.TotalUsableBytes = totalRaw
		}
		plan.Notes = "JBOD linear concatenation without redundancy."

	default:
		return nil, fmt.Errorf("unsupported RAID type %q", raidType)
	}

	const mdLVMOverheadPerLayer uint64 = 16 * 1024 * 1024
	overhead := DRBDReserveBytes + uint64(len(plan.Layers))*mdLVMOverheadPerLayer
	if plan.TotalUsableBytes <= overhead+MinSliceBytes {
		return nil, errors.New("total usable pool capacity too small for encrypted Btrfs volume and DRBD metadata reserve")
	}
	if mixedNVMeSSD {
		plan.Notes += " Note: mixing NVMe and SATA/SAS SSD aligns pool throughput to the slower drive interface."
	}
	plan.MaxVolumeBytes = alignDown(plan.TotalUsableBytes-overhead, SliceAlignBytes)
	return plan, nil
}

func alignDown(val, align uint64) uint64 {
	if align == 0 {
		return val
	}
	return val - (val % align)
}
