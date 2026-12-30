// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildSyntheticVMAWithExtentBlockCount(t *testing.T, sectorCount uint16, legacyClusterCountMode bool) []byte {
	t.Helper()
	var uuidBytes [16]byte
	copy(uuidBytes[:], "0123456789abcdef")

	var blob bytes.Buffer
	blob.WriteByte(0)
	appendBlob := func(s string) uint32 {
		off := uint32(blob.Len())
		b := append([]byte(s), 0)
		var lb [2]byte
		binary.LittleEndian.PutUint16(lb[:], uint16(len(b)))
		blob.Write(lb[:])
		blob.Write(b)
		return off
	}
	devNameOff := appendBlob("drive-scsi0")
	for blob.Len()%512 != 0 {
		blob.WriteByte(0)
	}

	hdrSize := vmaMinHeaderSize + blob.Len()
	hdr := make([]byte, hdrSize)
	copy(hdr[0:4], vmaMagic)
	binary.BigEndian.PutUint32(hdr[4:8], 1)
	copy(hdr[8:24], uuidBytes[:])
	// Device 1: 64 * 64KiB = 4MiB
	binary.BigEndian.PutUint32(hdr[4096+32:4096+36], devNameOff)
	binary.BigEndian.PutUint64(hdr[4096+40:4096+48], 59*vmaClusterSize)
	binary.BigEndian.PutUint32(hdr[48:52], uint32(vmaMinHeaderSize))
	binary.BigEndian.PutUint32(hdr[52:56], uint32(blob.Len()))
	binary.BigEndian.PutUint32(hdr[56:60], uint32(hdrSize))
	copy(hdr[vmaMinHeaderSize:], blob.Bytes())
	hsum := md5.Sum(hdr)
	copy(hdr[32:48], hsum[:])

	// Build 1 extent with clusters where total sectors > 59 (e.g. 861, like Proxmox VMA).
	ext := make([]byte, 512)
	copy(ext[0:4], vmaExtentMagic)
	copy(ext[8:24], uuidBytes[:])

	remaining := int(sectorCount)
	var data bytes.Buffer
	actualClusters := uint16(0)
	for i := 0; i < vmaMaxExtentBlocks; i++ {
		take := 16
		if remaining < take {
			take = remaining
		}
		if take <= 0 {
			break
		}
		actualClusters++
		remaining -= take
		mask := uint16((1 << take) - 1)
		info := (uint64(i) << 32) | (uint64(1) << 24) | uint64(mask)
		binary.BigEndian.PutUint64(ext[40+i*8:48+i*8], info)
		for s := 0; s < take; s++ {
			sec := bytes.Repeat([]byte{byte(i + 1)}, vmaSectorSize)
			data.Write(sec)
		}
	}
	if legacyClusterCountMode {
		binary.BigEndian.PutUint16(ext[6:8], actualClusters)
	} else {
		binary.BigEndian.PutUint16(ext[6:8], sectorCount)
	}
	esum := md5.Sum(ext)
	copy(ext[24:40], esum[:])

	var out bytes.Buffer
	out.Write(hdr)
	out.Write(ext)
	out.Write(data.Bytes())
	return out.Bytes()
}

func TestExtractVMAProxmox861SectorsAndLegacyCompatibility(t *testing.T) {
	tmp := t.TempDir()

	// 1. Proxmox VE extent with block_count = 861 (> 59, <= 944) must extract cleanly.
	vmaPath := filepath.Join(tmp, "proxmox-861.vma")
	if err := os.WriteFile(vmaPath, buildSyntheticVMAWithExtentBlockCount(t, 861, false), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmp, "out-861")
	res, err := ExtractVMA(vmaPath, outDir, nil)
	if err != nil {
		t.Fatalf("ExtractVMA(861 sectors) failed: %v", err)
	}
	if len(res.Devices) != 1 {
		t.Fatalf("expected 1 extracted device, got %d", len(res.Devices))
	}
	st, err := os.Stat(res.Devices[0].OutPath)
	if err != nil || st.Size() == 0 {
		t.Fatalf("extracted device missing or empty: err=%v st=%v", err, st)
	}

	// 2. Legacy PUQ-NAS cluster-count header (block_count == 59 for 59 clusters) remains compatible.
	legPath := filepath.Join(tmp, "legacy-59.vma")
	if err := os.WriteFile(legPath, buildSyntheticVMAWithExtentBlockCount(t, 861, true), 0o600); err != nil {
		t.Fatal(err)
	}
	resLeg, err := ExtractVMA(legPath, filepath.Join(tmp, "out-leg"), nil)
	if err != nil {
		t.Fatalf("ExtractVMA(legacy cluster count) failed: %v", err)
	}
	if len(resLeg.Devices) != 1 {
		t.Fatalf("expected 1 legacy extracted device, got %d", len(resLeg.Devices))
	}

	// 3. Round-trip WriteVMA -> ExtractVMA writes sector count (>59) and extracts cleanly.
	rtVMA := filepath.Join(tmp, "roundtrip.vma")
	f, err := os.Create(rtVMA)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteVMA(f, map[string]string{"qemu-server.conf": "name: test-rt\n"}, []VMADeviceInfo{{
		DevID:   1,
		Name:    "drive-scsi0",
		Size:    uint64(st.Size()),
		OutPath: res.Devices[0].OutPath,
	}}); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	rtOut, err := ExtractVMA(rtVMA, filepath.Join(tmp, "out-rt"), nil)
	if err != nil {
		t.Fatalf("roundtrip ExtractVMA failed: %v", err)
	}
	if len(rtOut.Devices) != 1 {
		t.Fatalf("expected 1 roundtrip device, got %d", len(rtOut.Devices))
	}
}
