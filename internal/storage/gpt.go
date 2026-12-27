// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
)

// parseSGdiskPartitionNumbers extracts existing GPT partition numbers from `sgdisk -p` output.
func parseSGdiskPartitionNumbers(out string) []int {
	seen := make(map[int]bool)
	var nums []int
	inTable := false
	for _, line := range strings.Split(out, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "Number ") {
			inTable = true
			continue
		}
		if !inTable {
			continue
		}
		fields := strings.Fields(trim)
		if len(fields) < 5 {
			continue
		}
		n, err := strconv.Atoi(fields[0])
		if err != nil || n < 1 || n > 128 || seen[n] {
			continue
		}
		seen[n] = true
		nums = append(nums, n)
	}
	sort.Ints(nums)
	return nums
}

// listGPTPartitionNumbers inspects the on-disk GPT partition table for diskDev.
func listGPTPartitionNumbers(diskDev string) ([]int, error) {
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return nil, err
	}
	return parseSGdiskPartitionNumbers(out), nil
}

// wipeDataPartitions removes all stale/unused GPT and kernel data partitions (>= 3) on a free initialized disk,
// preserving p1 (10 GiB md0) and p2 (2 GiB md1) without disturbing busy system arrays.
func wipeDataPartitions(diskDev string) error {
	if part, holders := diskActiveDataHolders("/sys", diskDev); len(holders) > 0 {
		return fmt.Errorf("refusing to wipe data partitions on %s: %s has active kernel holder(s) (%s)", diskDev, part, strings.Join(holders, ","))
	}
	for pNum := 3; pNum <= 16; pNum++ {
		partPath := boot.PartitionPath(diskDev, pNum)
		if _, err := os.Stat(partPath); err == nil {
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", partPath)
			_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", pNum, pNum), diskDev)
		}
	}
	_ = runCmd("", nil, "partx", "-d", "--nr", "3:128", diskDev)
	_ = runCmd("", nil, "sgdisk", "-e", diskDev)
	if nums, err := listGPTPartitionNumbers(diskDev); err == nil {
		for _, pNum := range nums {
			if pNum < 3 {
				continue
			}
			partPath := boot.PartitionPath(diskDev, pNum)
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", partPath)
			_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(pNum), diskDev)
		}
	}
	_ = runCmd("", nil, "partx", "-d", "--nr", "3:128", diskDev)
	return nil
}

// appendGPTPartition creates the lowest unused GPT partition >= 3 on diskDev and waits for its node.
func appendGPTPartition(diskDev string, sizeMiB uint64, label string) (string, error) {
	used := make(map[int]bool)
	if nums, err := listGPTPartitionNumbers(diskDev); err == nil {
		for _, n := range nums {
			used[n] = true
		}
	}
	nextNum := 3
	for {
		p := boot.PartitionPath(diskDev, nextNum)
		_, statErr := os.Stat(p)
		if !used[nextNum] && statErr != nil {
			break
		}
		nextNum++
	}

	spec := fmt.Sprintf("%d:0:+%dM", nextNum, sizeMiB)
	if err := runCmd("", nil, "sgdisk",
		"-n", spec,
		"-t", fmt.Sprintf("%d:FD00", nextNum),
		"-c", fmt.Sprintf("%d:%s", nextNum, label),
		diskDev,
	); err != nil {
		return "", err
	}

	// Use partx -a --nr N:N so the new partition registers without failing on busy p1/p2.
	if err := runCmd("", nil, "partx", "-a", "--nr", fmt.Sprintf("%d:%d", nextNum, nextNum), diskDev); err != nil {
		_ = runCmd("", nil, "partx", "-u", diskDev)
	}
	partPath := boot.PartitionPath(diskDev, nextNum)
	if err := waitDeviceExists(partPath, 5*time.Second); err != nil {
		return "", err
	}
	return partPath, nil
}

type gptPartitionEntry struct {
	PartNum   int
	PartPath  string
	PartUUID  string
	Label     string
	SizeBytes uint64
}

func formatGPTGUID(b []byte) string {
	if len(b) < 16 {
		return ""
	}
	return fmt.Sprintf("%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		binary.LittleEndian.Uint32(b[0:4]),
		binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]),
		b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15],
	)
}

func readAllGPTPartitionsWithSysRoot(diskDev, sysRoot string) []gptPartitionEntry {
	if diskDev == "" {
		return nil
	}
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	f, err := os.Open(diskDev)
	if err != nil {
		return nil
	}
	defer f.Close()
	blockSize := uint64(512)
	base := filepath.Base(diskDev)
	if raw, err := os.ReadFile(filepath.Join(sysRoot, "class/block", base, "queue", "logical_block_size")); err == nil {
		if v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil && v >= 512 {
			blockSize = v
		}
	}
	hdr := make([]byte, blockSize)
	if _, err := f.ReadAt(hdr, int64(blockSize)); err != nil || string(hdr[:8]) != "EFI PART" {
		return nil
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	entryCount := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entryCount == 0 || entrySize < 128 || entrySize > 4096 || entryCount > 1024 {
		return nil
	}
	buf := make([]byte, int(entryCount)*int(entrySize))
	if _, err := f.ReadAt(buf, int64(entryLBA)*int64(blockSize)); err != nil {
		return nil
	}
	out := make([]gptPartitionEntry, 0, 8)
	for i := 0; i < int(entryCount); i++ {
		entry := buf[i*int(entrySize) : (i+1)*int(entrySize)]
		zero := true
		for _, b := range entry[:16] {
			if b != 0 {
				zero = false
				break
			}
		}
		if zero {
			continue
		}
		firstLBA := binary.LittleEndian.Uint64(entry[32:40])
		lastLBA := binary.LittleEndian.Uint64(entry[40:48])
		var sizeBytes uint64
		if lastLBA >= firstLBA {
			sizeBytes = (lastLBA - firstLBA + 1) * blockSize
		}
		partNum := i + 1
		out = append(out, gptPartitionEntry{
			PartNum:   partNum,
			PartPath:  boot.PartitionPath(diskDev, partNum),
			PartUUID:  formatGPTGUID(entry[16:32]),
			Label:     decodeUTF16LE(entry[56:128]),
			SizeBytes: sizeBytes,
		})
	}
	return out
}

func readAllGPTPartitions(diskDev string) []gptPartitionEntry {
	return readAllGPTPartitionsWithSysRoot(diskDev, "/sys")
}

// readGPTLabeledPartitions reads GPT partition names from diskDev without
// relying on udev by-partlabel symlinks. Used to relocate cache partitions
// after kernel device-letter changes.
func readGPTLabeledPartitions(diskDev string) map[string][]string {
	result := make(map[string][]string)
	for _, entry := range readAllGPTPartitions(diskDev) {
		if !strings.HasPrefix(entry.Label, "PUQNAS-CACHE") {
			continue
		}
		result[entry.Label] = append(result[entry.Label], entry.PartPath)
	}
	return result
}

func kernelPartitionHolders(sysRoot, partPath string) []string {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	partBase := filepath.Base(partPath)
	if partBase == "" || partBase == "." {
		return nil
	}
	var holders []string
	seen := make(map[string]bool)
	for _, dir := range []string{
		filepath.Join(sysRoot, "class/block", partBase, "holders"),
		func() string {
			diskDev, _ := partitionDiskAndNumber(partPath)
			if diskDev == "" {
				return ""
			}
			return filepath.Join(sysRoot, "class/block", filepath.Base(diskDev), partBase, "holders")
		}(),
	} {
		if dir == "" {
			continue
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range ents {
			name := strings.TrimSpace(ent.Name())
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			holders = append(holders, name)
		}
	}
	sort.Strings(holders)
	return holders
}

func diskActiveDataHolders(sysRoot, diskDev string) (string, []string) {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	diskBase := filepath.Base(diskDev)
	if diskBase == "" || diskBase == "." {
		return "", nil
	}
	seenParts := make(map[string]bool)
	var candidateParts []string
	if ents, err := os.ReadDir(filepath.Join(sysRoot, "class/block", diskBase)); err == nil {
		for _, ent := range ents {
			name := ent.Name()
			if !strings.HasPrefix(name, diskBase) {
				continue
			}
			pPath := filepath.Join("/dev", name)
			if _, pNum := partitionDiskAndNumber(pPath); pNum >= 3 {
				if !seenParts[pPath] {
					seenParts[pPath] = true
					candidateParts = append(candidateParts, pPath)
				}
			}
		}
	}
	for pNum := 3; pNum <= 16; pNum++ {
		pPath := boot.PartitionPath(diskDev, pNum)
		if !seenParts[pPath] {
			seenParts[pPath] = true
			candidateParts = append(candidateParts, pPath)
		}
	}
	sort.Strings(candidateParts)
	for _, pPath := range candidateParts {
		if holders := kernelPartitionHolders(sysRoot, pPath); len(holders) > 0 {
			return pPath, holders
		}
	}
	return "", nil
}

func dmSlavePartitionsForVG(sysRoot, vgName string) []string {
	if vgName == "" {
		return nil
	}
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	dmDirs, err := filepath.Glob(filepath.Join(sysRoot, "class/block/dm-*"))
	if err != nil || len(dmDirs) == 0 {
		return nil
	}
	vgPrefix := escapeDMName(vgName) + "-"
	outSet := make(map[string]bool)

	var walkSlaves func(blockBase string, visited map[string]bool)
	walkSlaves = func(blockBase string, visited map[string]bool) {
		if blockBase == "" || visited[blockBase] {
			return
		}
		visited[blockBase] = true
		slavesDir := filepath.Join(sysRoot, "class/block", blockBase, "slaves")
		ents, err := os.ReadDir(slavesDir)
		if err != nil || len(ents) == 0 {
			if _, pNum := partitionDiskAndNumber(filepath.Join("/dev", blockBase)); pNum >= 3 {
				outSet[filepath.Join("/dev", blockBase)] = true
			}
			return
		}
		for _, ent := range ents {
			child := strings.TrimSpace(ent.Name())
			if child == "" {
				continue
			}
			// Do not treat SSD cache raid sub-LVs (_cvol/_rimage/_rmeta) as pool data PVs.
			if strings.HasPrefix(child, "dm-") {
				if rawName, rErr := os.ReadFile(filepath.Join(sysRoot, "class/block", child, "dm", "name")); rErr == nil {
					dmName := strings.TrimSpace(string(rawName))
					if strings.Contains(dmName, "cachevol_") || strings.Contains(dmName, "_cvol") || strings.Contains(dmName, "_rimage") || strings.Contains(dmName, "_rmeta") {
						continue
					}
				}
				walkSlaves(child, visited)
				continue
			}
			if _, pNum := partitionDiskAndNumber(filepath.Join("/dev", child)); pNum >= 3 {
				outSet[filepath.Join("/dev", child)] = true
			} else if strings.HasPrefix(child, "md") {
				// MD device is tracked separately by reconcilePoolsWithLiveStorage via mdadm/Arrays.
				continue
			} else {
				walkSlaves(child, visited)
			}
		}
	}

	for _, dmDir := range dmDirs {
		rawName, err := os.ReadFile(filepath.Join(dmDir, "dm", "name"))
		if err != nil {
			continue
		}
		dmName := strings.TrimSpace(string(rawName))
		if !strings.HasPrefix(dmName, vgPrefix) {
			continue
		}
		if strings.Contains(dmName, "cachevol_") || strings.Contains(dmName, "_cvol") || strings.Contains(dmName, "_rimage") || strings.Contains(dmName, "_rmeta") {
			continue
		}
		walkSlaves(filepath.Base(dmDir), make(map[string]bool))
	}
	out := make([]string, 0, len(outSet))
	for p := range outSet {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func decodeUTF16LE(b []byte) string {
	runes := make([]rune, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		r := rune(binary.LittleEndian.Uint16(b[i : i+2]))
		if r == 0 {
			break
		}
		runes = append(runes, r)
	}
	return strings.TrimSpace(string(runes))
}

// hasValidPUQSystemLayout reports whether diskDev has the PUQ-NAS 12 GiB system GPT
// partitions p1 ("PUQ-SYS", ~10 GiB) and p2 ("PUQ-SWAP", ~2 GiB).
func hasValidPUQSystemLayout(diskDev string) bool {
	blockSize := uint64(512)
	base := filepath.Base(diskDev)
	if raw, err := os.ReadFile(filepath.Join("/sys/class/block", base, "queue", "logical_block_size")); err == nil {
		if v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil && v >= 512 {
			blockSize = v
		}
	}
	return hasValidPUQSystemLayoutWithBlockSize(diskDev, blockSize)
}

func hasValidPUQSystemLayoutWithBlockSize(path string, blockSize uint64) bool {
	if blockSize < 512 {
		blockSize = 512
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	hdr := make([]byte, blockSize)
	if _, err := f.ReadAt(hdr, int64(blockSize)); err != nil || string(hdr[:8]) != "EFI PART" {
		return false
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	entryCount := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entryCount < 2 || entrySize < 128 || entrySize > 4096 || entryCount > 1024 {
		return false
	}
	buf := make([]byte, 2*int(entrySize))
	if _, err := f.ReadAt(buf, int64(entryLBA)*int64(blockSize)); err != nil {
		return false
	}

	checkEntry := func(idx int, wantLabel string, minBytes, maxBytes uint64) bool {
		entry := buf[idx*int(entrySize) : (idx+1)*int(entrySize)]
		zero := true
		for _, b := range entry[:16] {
			if b != 0 {
				zero = false
				break
			}
		}
		if zero {
			return false
		}
		firstLBA := binary.LittleEndian.Uint64(entry[32:40])
		lastLBA := binary.LittleEndian.Uint64(entry[40:48])
		if lastLBA < firstLBA {
			return false
		}
		sizeBytes := (lastLBA - firstLBA + 1) * blockSize
		if sizeBytes < minBytes || sizeBytes > maxBytes {
			return false
		}
		label := decodeUTF16LE(entry[56:128])
		return strings.EqualFold(label, wantLabel)
	}

	const mib = 1024 * 1024
	return checkEntry(0, "PUQ-SYS", 9500*mib, 10600*mib) &&
		checkEntry(1, "PUQ-SWAP", 1800*mib, 2500*mib)
}
