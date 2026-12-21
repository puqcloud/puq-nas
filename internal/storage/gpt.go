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

// readGPTLabeledPartitions reads GPT partition names from diskDev without
// relying on udev by-partlabel symlinks. Used to relocate cache partitions
// after kernel device-letter changes.
func readGPTLabeledPartitions(diskDev string) map[string][]string {
	result := make(map[string][]string)
	f, err := os.Open(diskDev)
	if err != nil {
		return result
	}
	defer f.Close()
	blockSize := uint64(512)
	base := filepath.Base(diskDev)
	if raw, err := os.ReadFile(filepath.Join("/sys/class/block", base, "queue", "logical_block_size")); err == nil {
		if v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil && v >= 512 {
			blockSize = v
		}
	}
	hdr := make([]byte, blockSize)
	if _, err := f.ReadAt(hdr, int64(blockSize)); err != nil || string(hdr[:8]) != "EFI PART" {
		return result
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	entryCount := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entryCount == 0 || entrySize < 128 || entrySize > 4096 || entryCount > 1024 {
		return result
	}
	buf := make([]byte, int(entryCount)*int(entrySize))
	if _, err := f.ReadAt(buf, int64(entryLBA)*int64(blockSize)); err != nil {
		return result
	}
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
		label := decodeUTF16LE(entry[56:128])
		if !strings.HasPrefix(label, "PUQNAS-CACHE") {
			continue
		}
		partNum := i + 1
		result[label] = append(result[label], boot.PartitionPath(diskDev, partNum))
	}
	return result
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
