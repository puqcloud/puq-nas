// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/binary"
	"os"
	"testing"

	"github.com/puqcloud/puq-nas/internal/boot"
)

func encodeUTF16LE(s string) []byte {
	out := make([]byte, 72)
	runes := []rune(s)
	for i := 0; i < len(runes) && i*2+1 < len(out); i++ {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(runes[i]))
	}
	return out
}

func TestReadGPTLabeledPartitionsAndDecode(t *testing.T) {
	if got := decodeUTF16LE(encodeUTF16LE("PUQNAS-CACHE-1234")); got != "PUQNAS-CACHE-1234" {
		t.Fatalf("decodeUTF16LE = %q", got)
	}

	f, err := os.CreateTemp(t.TempDir(), "gpt-labels")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	const blockSize = 512
	hdr := make([]byte, blockSize)
	copy(hdr[:8], []byte("EFI PART"))
	binary.LittleEndian.PutUint64(hdr[72:80], 2)
	binary.LittleEndian.PutUint32(hdr[80:84], 128)
	binary.LittleEndian.PutUint32(hdr[84:88], 128)
	if _, err := f.WriteAt(hdr, blockSize); err != nil {
		t.Fatal(err)
	}

	// Partition #3 (index 2) has PUQNAS-CACHE-abc123; Partition #4 has PUQNAS-BENCH.
	entries := make([]byte, 128*128)
	e3 := entries[2*128 : 3*128]
	e3[0] = 1
	copy(e3[56:128], encodeUTF16LE("PUQNAS-CACHE-abc123"))

	e4 := entries[3*128 : 4*128]
	e4[0] = 1
	copy(e4[56:128], encodeUTF16LE("PUQNAS-BENCH"))

	if _, err := f.WriteAt(entries, 2*blockSize); err != nil {
		t.Fatal(err)
	}

	wantPath := boot.PartitionPath(f.Name(), 3)
	got := readGPTLabeledPartitions(f.Name())
	if len(got) != 1 || len(got["PUQNAS-CACHE-abc123"]) != 1 || got["PUQNAS-CACHE-abc123"][0] != wantPath {
		t.Fatalf("unexpected labeled partitions: %+v (want %q)", got, wantPath)
	}

	// Malformed entrySize > 4096 must safely return empty map without OOM.
	binary.LittleEndian.PutUint32(hdr[84:88], 0x10000000)
	if _, err := f.WriteAt(hdr, blockSize); err != nil {
		t.Fatal(err)
	}
	if bad := readGPTLabeledPartitions(f.Name()); len(bad) != 0 {
		t.Fatalf("expected empty map for malformed entrySize, got %+v", bad)
	}
}
