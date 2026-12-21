// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestReadMemTotalBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "meminfo")
	content := "MemTotal:        4194304 kB\nMemFree:         2000000 kB\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	got := readMemTotalBytes(path)
	want := uint64(4194304) * 1024
	if got != want {
		t.Fatalf("expected %d bytes, got %d", want, got)
	}
}

func TestDiscoverDisksSortingAndMediaType(t *testing.T) {
	root := t.TempDir()
	sysBlock := filepath.Join(root, "sys_block")
	byPath := filepath.Join(root, "by_path")
	if err := os.MkdirAll(byPath, 0o755); err != nil {
		t.Fatal(err)
	}

	createFakeDisk := func(name, sectors, rot, ro, rem, model string) {
		dir := filepath.Join(sysBlock, name)
		if err := os.MkdirAll(filepath.Join(dir, "queue"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "device"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "size"), []byte(sectors+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "ro"), []byte(ro+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "removable"), []byte(rem+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "queue", "rotational"), []byte(rot+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "device", "model"), []byte(model+"\n"), 0o644)
	}

	createFakeDisk("sda", "41943040", "1", "0", "0", "QEMU HARDDISK")
	createFakeDisk("sdb", "41943040", "0", "0", "0", "QEMU SSD")
	createFakeDisk("sdc", "4194304", "1", "1", "1", "QEMU USB")
	createFakeDisk("loop0", "1024", "0", "1", "0", "LOOP")

	disks := discoverDisks(sysBlock, byPath)
	if len(disks) != 3 {
		t.Fatalf("expected 3 disks (loop0 filtered), got %d", len(disks))
	}

	mediaByName := map[string]string{}
	for _, d := range disks {
		mediaByName[d.Name] = d.MediaType
	}
	if mediaByName["sda"] != "HDD" {
		t.Fatalf("expected sda=HDD, got %s", mediaByName["sda"])
	}
	if mediaByName["sdb"] != "SSD" {
		t.Fatalf("expected sdb=SSD, got %s", mediaByName["sdb"])
	}
	if mediaByName["sdc"] != "USB" {
		t.Fatalf("expected sdc=USB, got %s", mediaByName["sdc"])
	}
}

func TestFormatPhysicalPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "virtio scsi sysfs",
			in:   "/sys/devices/pci0000:00/0000:00:1e.0/0000:05:04.0/0000:0a:01.0/virtio3/host0/target0:0:0/0:0:0:0/block/sda",
			want: "pci-0000:0a:01.0-scsi-0:0:0:0",
		},
		{
			name: "usb sysfs",
			in:   "/sys/devices/pci0000:00/0000:00:02.0/usb2/2-1/2-1:1.0/host12/target12:0:0/12:0:0:0/block/sdg",
			want: "pci-0000:00:02.0-usb-2-1",
		},
		{
			name: "nvme sysfs",
			in:   "/sys/devices/pci0000:00/0000:00:1c.0/0000:03:00.0/nvme/nvme0/nvme0n1/block/nvme0n1",
			want: "pci-0000:03:00.0-nvme0",
		},
		{
			name: "ata sysfs",
			in:   "/sys/devices/pci0000:00/0000:00:1f.2/ata1/host0/target0:0:0/0:0:0:0/block/sda",
			want: "pci-0000:00:1f.2-ata1",
		},
		{
			name: "udev by-path",
			in:   "/dev/disk/by-path/pci-0000:00:1f.2-ata-1",
			want: "pci-0000:00:1f.2-ata-1",
		},
		{
			name: "fallback unknown sysfs",
			in:   "/sys/devices/platform/dummy/block/vda",
			want: "platform/dummy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatPhysicalPath(tc.in)
			if got != tc.want {
				t.Fatalf("formatPhysicalPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSplitPartitionName(t *testing.T) {
	cases := []struct {
		in       string
		wantDisk string
		wantPart int
	}{
		{"sda1", "sda", 1},
		{"nvme0n1p3", "nvme0n1", 3},
		{"mmcblk0p2", "mmcblk0", 2},
		{"sda", "", 0},
	}
	for _, tc := range cases {
		disk, part := splitPartitionName(tc.in)
		if disk != tc.wantDisk || part != tc.wantPart {
			t.Fatalf("splitPartitionName(%q) = %q,%d; want %q,%d", tc.in, disk, part, tc.wantDisk, tc.wantPart)
		}
	}
}

func TestMapDiskToPartUUIDPrefersPartitionOne(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "by-partuuid")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	devDir := filepath.Join(root, "dev")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"sda1", "sda2", "sdb5"} {
		path := filepath.Join(devDir, part)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(devDir, "sda2"), filepath.Join(dir, "uuid-sda2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(devDir, "sda1"), filepath.Join(dir, "uuid-sda1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(devDir, "sdb5"), filepath.Join(dir, "uuid-sdb5")); err != nil {
		t.Fatal(err)
	}
	got := mapDiskToPartUUID(dir)
	if got["sda"] != "uuid-sda1" {
		t.Fatalf("expected sda p1 UUID, got %q", got["sda"])
	}
	if got["sdb"] != "uuid-sdb5" {
		t.Fatalf("expected sdb fallback UUID, got %q", got["sdb"])
	}
}

func TestReadGPTPartUUIDAndDiskGUID(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "gpt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const blockSize = 512
	hdr := make([]byte, blockSize)
	copy(hdr[:8], []byte("EFI PART"))
	// Disk GUID at header bytes 56..72
	copy(hdr[56:72], []byte{
		0x01, 0x02, 0x03, 0x04,
		0x05, 0x06,
		0x07, 0x08,
		0x09, 0x0a,
		0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10,
	})
	binary.LittleEndian.PutUint64(hdr[72:80], 2)
	binary.LittleEndian.PutUint32(hdr[80:84], 128)
	binary.LittleEndian.PutUint32(hdr[84:88], 128)
	if _, err := f.WriteAt(hdr, blockSize); err != nil {
		t.Fatal(err)
	}
	entry := make([]byte, 128)
	// Partition Type GUID (FD00-like) at entry[0:16] must NOT be returned.
	copy(entry[0:16], []byte{
		0x0f, 0x88, 0x9d, 0xa1,
		0xfc, 0x05,
		0x3b, 0x4d,
		0xa0, 0x06,
		0x74, 0x3f, 0x0f, 0x84, 0x91, 0x1e,
	})
	// Unique Partition GUID (PARTUUID) at entry[16:32].
	copy(entry[16:32], []byte{
		0x11, 0x22, 0x33, 0x44,
		0x55, 0x66,
		0x77, 0x88,
		0x99, 0xaa,
		0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01,
	})
	if _, err := f.WriteAt(entry, 2*blockSize); err != nil {
		t.Fatal(err)
	}
	got := readGPTPartUUID(f.Name(), 1, blockSize)
	want := "44332211-6655-8877-99aa-bbccddeeff01"
	if got != want {
		t.Fatalf("readGPTPartUUID = %q, want %q", got, want)
	}
	if diskGUID := readGPTDiskGUID(f.Name(), blockSize); diskGUID != "04030201-0605-0807-090a-0b0c0d0e0f10" {
		t.Fatalf("readGPTDiskGUID = %q", diskGUID)
	}

	// Malformed huge entrySize must return empty string safely without OOM.
	binary.LittleEndian.PutUint32(hdr[84:88], 0x10000000)
	if _, err := f.WriteAt(hdr, blockSize); err != nil {
		t.Fatal(err)
	}
	if bad := readGPTPartUUID(f.Name(), 1, blockSize); bad != "" {
		t.Fatalf("expected empty PARTUUID for malformed entrySize, got %q", bad)
	}
}

func TestEnsureUniqueDiskUUIDsReplacesClonedDuplicates(t *testing.T) {
	disks := []DiskInfo{
		{Name: "sda", DiskUUID: "same", ByPath: "/pci/slot-a"},
		{Name: "sdb", DiskUUID: "same", ByPath: "/pci/slot-b"},
		{Name: "sdc", DiskUUID: "unique", ByPath: "/pci/slot-c"},
	}
	ensureUniqueDiskUUIDs(disks)
	if disks[0].DiskUUID != "path:/pci/slot-a" || disks[1].DiskUUID != "path:/pci/slot-b" {
		t.Fatalf("duplicates were not replaced: %+v", disks)
	}
	if disks[2].DiskUUID != "unique" {
		t.Fatalf("unique ID must be preserved: %+v", disks[2])
	}
}

func TestClassifyDiskMediaUSB(t *testing.T) {
	// 1. USB removable thumb drive with rotational=1 -> USB (non-rotational)
	dir1 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir1, "device"), 0o755)
	mt, rot := classifyDiskMedia(dir1, "sdb", false, false, false, true, 1, 1, "General", "UDisk", "123", 32<<30)
	if mt != "USB" || rot {
		t.Fatalf("expected USB/false for thumb drive, got %s/%v", mt, rot)
	}

	// 2. USB enclosure with VPD 0xB1 5400 RPM -> HDD (rotational)
	dir2 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir2, "device"), 0o755)
	vpdHDD := []byte{0x00, 0xb1, 0x00, 0x3c, 0x15, 0x18} // 0x1518 = 5400
	_ = os.WriteFile(filepath.Join(dir2, "device", "vpd_pgb1"), vpdHDD, 0o644)
	mt, rot = classifyDiskMedia(dir2, "sdc", false, false, false, true, 1, 0, "WD", "Elements", "456", 1<<40)
	if mt != "HDD" || !rot {
		t.Fatalf("expected HDD/true for 5400rpm USB, got %s/%v", mt, rot)
	}

	// 3. USB enclosure with VPD 0xB1 0x0001 (non-rotating) -> SSD
	dir3 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir3, "device"), 0o755)
	vpdSSD := []byte{0x00, 0xb1, 0x00, 0x3c, 0x00, 0x01}
	_ = os.WriteFile(filepath.Join(dir3, "device", "vpd_pgb1"), vpdSSD, 0o644)
	mt, rot = classifyDiskMedia(dir3, "sdd", false, false, false, true, 1, 0, "Samsung", "T7", "789", 500<<30)
	if mt != "SSD" || rot {
		t.Fatalf("expected SSD/false for VPD 0x0001 USB, got %s/%v", mt, rot)
	}
}
