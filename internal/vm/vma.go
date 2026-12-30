// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	vmaMagic           = "VMA\x00"
	vmaExtentMagic     = "VMAE"
	vmaClusterSize     = 64 * 1024
	vmaSectorSize      = 4096
	vmaSectorsPerClust = 16
	vmaMaxExtentBlocks = 59
	vmaMaxExtentSectors = vmaMaxExtentBlocks * vmaSectorsPerClust
	vmaMinHeaderSize   = 4096 + 256*32 // 12288 bytes
)

// VMADeviceInfo describes one disk stream inside a Proxmox VMA archive.
type VMADeviceInfo struct {
	DevID   int    `json:"dev_id"`
	Name    string `json:"name"`
	Size    uint64 `json:"size"`
	OutPath string `json:"out_path,omitempty"`
}

// VMAInspectResult contains parsed metadata from a .vma / .vma.zst / .vma.gz / .vma.lzo header.
type VMAInspectResult struct {
	Version    uint32            `json:"version"`
	CreatedAt  int64             `json:"created_at"`
	Configs    map[string]string `json:"configs"`
	Devices    []VMADeviceInfo   `json:"devices"`
	ParsedVM   *VMConfig         `json:"parsed_vm,omitempty"`
}

func openVMADecompressedStream(path string) (io.ReadCloser, func(), error) {
	lower := strings.ToLower(path)
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case strings.HasSuffix(lower, ".zst"):
		_ = f.Close()
		cmd := exec.Command("zstd", "-dc", path)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, fmt.Errorf("zstd -dc: %w", err)
		}
		return stdout, func() { _ = cmd.Wait() }, nil
	case strings.HasSuffix(lower, ".lzo"):
		_ = f.Close()
		cmd := exec.Command("lzop", "-dc", path)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, fmt.Errorf("lzop -dc: %w", err)
		}
		return stdout, func() { _ = cmd.Wait() }, nil
	case strings.HasSuffix(lower, ".gz"):
		_ = f.Close()
		cmd := exec.Command("gzip", "-dc", path)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, fmt.Errorf("gzip -dc: %w", err)
		}
		return stdout, func() { _ = cmd.Wait() }, nil
	default:
		return f, func() {}, nil
	}
}

func readVMAHeaderFromReader(r io.Reader) ([]byte, []byte, VMAInspectResult, error) {
	fixed := make([]byte, vmaMinHeaderSize)
	if _, err := io.ReadFull(r, fixed); err != nil {
		return nil, nil, VMAInspectResult{}, fmt.Errorf("read VMA fixed header: %w", err)
	}
	if string(fixed[0:4]) != vmaMagic {
		return nil, nil, VMAInspectResult{}, errors.New("invalid VMA magic")
	}
	ver := binary.BigEndian.Uint32(fixed[4:8])
	if ver != 1 {
		return nil, nil, VMAInspectResult{}, fmt.Errorf("unsupported VMA version %d", ver)
	}
	uuidBytes := append([]byte(nil), fixed[8:24]...)
	ctime := int64(binary.BigEndian.Uint64(fixed[24:32]))
	blobOff := binary.BigEndian.Uint32(fixed[48:52])
	blobSize := binary.BigEndian.Uint32(fixed[52:56])
	hdrSize := binary.BigEndian.Uint32(fixed[56:60])
	if hdrSize < vmaMinHeaderSize || hdrSize > 16<<20 {
		return nil, nil, VMAInspectResult{}, fmt.Errorf("invalid VMA header_size %d", hdrSize)
	}

	fullHdr := make([]byte, hdrSize)
	copy(fullHdr[:vmaMinHeaderSize], fixed)
	if hdrSize > vmaMinHeaderSize {
		if _, err := io.ReadFull(r, fullHdr[vmaMinHeaderSize:]); err != nil {
			return nil, nil, VMAInspectResult{}, fmt.Errorf("read VMA extended header: %w", err)
		}
	}

	// Verify header MD5 (bytes 32..48 zeroed)
	expectedMD5 := append([]byte(nil), fullHdr[32:48]...)
	hdrForMD5 := append([]byte(nil), fullHdr...)
	for i := 32; i < 48; i++ {
		hdrForMD5[i] = 0
	}
	actualMD5 := md5.Sum(hdrForMD5)
	if !bytes.Equal(expectedMD5, actualMD5[:]) {
		return nil, nil, VMAInspectResult{}, errors.New("VMA header MD5 checksum mismatch")
	}

	readBlobStr := func(ptr uint32) string {
		if ptr == 0 || blobOff+ptr+2 > hdrSize || ptr >= blobSize {
			return ""
		}
		bOff := blobOff + ptr
		slen := binary.LittleEndian.Uint16(fullHdr[bOff : bOff+2])
		start := bOff + 2
		end := start + uint32(slen)
		if end > hdrSize {
			end = hdrSize
		}
		return strings.TrimRight(string(fullHdr[start:end]), "\x00")
	}

	configs := map[string]string{}
	for i := 0; i < 256; i++ {
		namePtr := binary.BigEndian.Uint32(fullHdr[2044+i*4 : 2048+i*4])
		dataPtr := binary.BigEndian.Uint32(fullHdr[3068+i*4 : 3072+i*4])
		if namePtr == 0 && dataPtr == 0 {
			continue
		}
		cname := readBlobStr(namePtr)
		cdata := readBlobStr(dataPtr)
		if cname != "" {
			configs[cname] = cdata
		}
	}

	var devices []VMADeviceInfo
	for devID := 1; devID < 256; devID++ {
		off := 4096 + devID*32
		if off+32 > len(fullHdr) {
			break
		}
		namePtr := binary.BigEndian.Uint32(fullHdr[off : off+4])
		sz := binary.BigEndian.Uint64(fullHdr[off+8 : off+16])
		if namePtr == 0 && sz == 0 {
			continue
		}
		dname := readBlobStr(namePtr)
		if dname == "" {
			dname = fmt.Sprintf("drive-%d", devID)
		}
		devices = append(devices, VMADeviceInfo{
			DevID: devID,
			Name:  dname,
			Size:  sz,
		})
	}

	res := VMAInspectResult{
		Version:   ver,
		CreatedAt: ctime,
		Configs:   configs,
		Devices:   devices,
	}
	if puqJSON, ok := configs["puqnas-vm.json"]; ok && strings.TrimSpace(puqJSON) != "" {
		var parsed VMConfig
		if json.Unmarshal([]byte(puqJSON), &parsed) == nil {
			if parsed.Hardware.Display.Type == "" {
				parsed.Hardware.Display.Type = "std"
			}
			var rawMap map[string]json.RawMessage
			if json.Unmarshal([]byte(puqJSON), &rawMap) == nil {
				var rawOpts map[string]json.RawMessage
				if optsRaw, hasOpts := rawMap["options"]; hasOpts {
					_ = json.Unmarshal(optsRaw, &rawOpts)
				}
				if _, has := rawOpts["kvm"]; !has {
					parsed.Options.KVM = true
				}
				if _, has := rawOpts["acpi"]; !has {
					parsed.Options.ACPI = true
				}
				if _, has := rawOpts["tablet_pointer"]; !has {
					parsed.Options.TabletPointer = true
				}
			}
			res.ParsedVM = &parsed
		}
	}
	if res.ParsedVM == nil {
		if qsConf, ok := configs["qemu-server.conf"]; ok {
			res.ParsedVM = ParseProxmoxVMConf(qsConf, configs["qemu-server.fw"])
		}
	}
	return uuidBytes, fullHdr, res, nil
}

// InspectVMA reads only the header and config blobs of a .vma* archive.
func InspectVMA(path string) (VMAInspectResult, error) {
	rc, waitFn, err := openVMADecompressedStream(path)
	if err != nil {
		return VMAInspectResult{}, err
	}
	defer func() {
		_ = rc.Close()
		waitFn()
	}()
	_, _, res, err := readVMAHeaderFromReader(rc)
	return res, err
}

// ExtractVMA streams a .vma* archive and writes sparse raw disk images into outDir.
func ExtractVMA(path, outDir string, onProgress func(pct float64)) (VMAInspectResult, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return VMAInspectResult{}, err
	}
	rc, waitFn, err := openVMADecompressedStream(path)
	if err != nil {
		return VMAInspectResult{}, err
	}
	defer func() {
		_ = rc.Close()
		waitFn()
	}()

	br := bufio.NewReaderSize(rc, 256*1024)
	uuidBytes, _, res, err := readVMAHeaderFromReader(br)
	if err != nil {
		return res, err
	}
	for k, v := range res.Configs {
		name := filepath.Base(strings.TrimSpace(k))
		if name == "" || name == "." || name == ".." {
			continue
		}
		_ = os.WriteFile(filepath.Join(outDir, name), []byte(v), 0o644)
	}

	devFiles := make(map[int]*os.File, len(res.Devices))
	var totalBytes uint64
	for i := range res.Devices {
		d := &res.Devices[i]
		outPath := filepath.Join(outDir, sanitizeVMNameSlug(d.Name)+".raw")
		f, ferr := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if ferr != nil {
			for _, df := range devFiles {
				_ = df.Close()
			}
			return res, ferr
		}
		if d.Size > 0 {
			_ = f.Truncate(int64(d.Size))
		}
		d.OutPath = outPath
		devFiles[d.DevID] = f
		totalBytes += d.Size
	}
	defer func() {
		for _, df := range devFiles {
			_ = df.Close()
		}
	}()

	var writtenBytes uint64
	extHdr := make([]byte, 512)
	sectorBuf := make([]byte, vmaSectorSize)

	for {
		_, err := io.ReadFull(br, extHdr)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return res, fmt.Errorf("read VMAE header: %w", err)
		}
		if string(extHdr[0:4]) != vmaExtentMagic {
			return res, errors.New("invalid VMAE extent magic")
		}
		if !bytes.Equal(extHdr[8:24], uuidBytes) {
			return res, errors.New("VMAE extent UUID mismatch")
		}
		expectedMD5 := append([]byte(nil), extHdr[24:40]...)
		for i := 24; i < 40; i++ {
			extHdr[i] = 0
		}
		actualMD5 := md5.Sum(extHdr)
		if !bytes.Equal(expectedMD5, actualMD5[:]) {
			return res, errors.New("VMAE extent MD5 mismatch")
		}

		blockCount := int(binary.BigEndian.Uint16(extHdr[6:8]))
		if blockCount > vmaMaxExtentSectors {
			return res, fmt.Errorf("invalid VMAE block_count %d", blockCount)
		}

		clustersRead := 0
		sectorsRead := 0
		for b := 0; b < vmaMaxExtentBlocks; b++ {
			info := binary.BigEndian.Uint64(extHdr[40+b*8 : 48+b*8])
			if info == 0 {
				continue
			}
			mask := uint16(info & 0xFFFF)
			devID := int((info >> 24) & 0xFF)
			clusterNum := uint64((info >> 32) & 0xFFFFFFFF)
			clustersRead++
			sectorsRead += bits.OnesCount16(mask)
			f := devFiles[devID]
			for s := 0; s < vmaSectorsPerClust; s++ {
				if (mask & (1 << s)) == 0 {
					continue
				}
				if _, err := io.ReadFull(br, sectorBuf); err != nil {
					return res, fmt.Errorf("read VMA sector: %w", err)
				}
				if f != nil {
					off := int64(clusterNum*vmaClusterSize + uint64(s)*vmaSectorSize)
					if _, werr := f.WriteAt(sectorBuf, off); werr != nil {
						return res, werr
					}
					writtenBytes += vmaSectorSize
				}
			}
		}
		if blockCount > 0 && blockCount != sectorsRead && blockCount != clustersRead {
			return res, fmt.Errorf("VMAE block_count mismatch: header=%d sectors=%d clusters=%d", blockCount, sectorsRead, clustersRead)
		}
		if onProgress != nil && totalBytes > 0 {
			pct := float64(writtenBytes) / float64(totalBytes) * 100.0
			if pct > 99.9 {
				pct = 99.9
			}
			onProgress(pct)
		}
	}
	if onProgress != nil {
		onProgress(100)
	}
	return res, nil
}

// WriteVMA writes a Proxmox-compatible VMA stream (uncompressed; caller may pipe through zstd).
func WriteVMA(w io.Writer, configs map[string]string, devices []VMADeviceInfo) error {
	var uuidBytes [16]byte
	_, _ = rand.Read(uuidBytes[:])

	var blob bytes.Buffer
	blob.WriteByte(0) // offset 0 reserved as null
	appendBlob := func(s string) uint32 {
		if s == "" {
			return 0
		}
		off := uint32(blob.Len())
		b := append([]byte(s), 0)
		if len(b) > 65535 {
			b = b[:65535]
		}
		var lenBuf [2]byte
		binary.LittleEndian.PutUint16(lenBuf[:], uint16(len(b)))
		blob.Write(lenBuf[:])
		blob.Write(b)
		return off
	}

	hdrSize := vmaMinHeaderSize + ((blob.Len() + 4096 + 511) & ^511)
	fullHdr := make([]byte, hdrSize)
	copy(fullHdr[0:4], vmaMagic)
	binary.BigEndian.PutUint32(fullHdr[4:8], 1)
	copy(fullHdr[8:24], uuidBytes[:])
	binary.BigEndian.PutUint64(fullHdr[24:32], uint64(time.Now().Unix()))

	cfgIdx := 0
	for k, v := range configs {
		if cfgIdx >= 256 {
			break
		}
		np := appendBlob(k)
		dp := appendBlob(v)
		binary.BigEndian.PutUint32(fullHdr[2044+cfgIdx*4:2048+cfgIdx*4], np)
		binary.BigEndian.PutUint32(fullHdr[3068+cfgIdx*4:3072+cfgIdx*4], dp)
		cfgIdx++
	}
	for i, d := range devices {
		devID := i + 1
		if devID >= 256 {
			break
		}
		np := appendBlob(d.Name)
		off := 4096 + devID*32
		binary.BigEndian.PutUint32(fullHdr[off:off+4], np)
		binary.BigEndian.PutUint64(fullHdr[off+8:off+16], d.Size)
	}

	// Ensure header accommodates blob buffer
	needed := ((vmaMinHeaderSize + blob.Len() + 511) & ^511)
	if needed > len(fullHdr) {
		grown := make([]byte, needed)
		copy(grown, fullHdr)
		fullHdr = grown
	}
	blobOff := uint32(vmaMinHeaderSize)
	binary.BigEndian.PutUint32(fullHdr[48:52], blobOff)
	binary.BigEndian.PutUint32(fullHdr[52:56], uint32(blob.Len()))
	binary.BigEndian.PutUint32(fullHdr[56:60], uint32(len(fullHdr)))
	copy(fullHdr[blobOff:], blob.Bytes())

	sum := md5.Sum(fullHdr)
	copy(fullHdr[32:48], sum[:])
	if _, err := w.Write(fullHdr); err != nil {
		return err
	}

	// Stream each device in sparse 64 KiB clusters grouped into 59-block VMAE extents
	type clusterEntry struct {
		info uint64
		mask uint16
		data []byte
	}
	var pending []clusterEntry
	flushExtent := func() error {
		if len(pending) == 0 {
			return nil
		}
		totalSectors := 0
		for _, c := range pending {
			totalSectors += bits.OnesCount16(c.mask)
		}
		ext := make([]byte, 512)
		copy(ext[0:4], vmaExtentMagic)
		binary.BigEndian.PutUint16(ext[6:8], uint16(totalSectors))
		copy(ext[8:24], uuidBytes[:])
		for i, c := range pending {
			binary.BigEndian.PutUint64(ext[40+i*8:48+i*8], c.info)
		}
		esum := md5.Sum(ext)
		copy(ext[24:40], esum[:])
		if _, err := w.Write(ext); err != nil {
			return err
		}
		for _, c := range pending {
			if _, err := w.Write(c.data); err != nil {
				return err
			}
		}
		pending = pending[:0]
		return nil
	}

	zeroSector := make([]byte, vmaSectorSize)
	clusterBuf := make([]byte, vmaClusterSize)
	for i, d := range devices {
		devID := uint64(i + 1)
		f, err := os.Open(d.OutPath)
		if err != nil {
			return err
		}
		var clusterNum uint64
		for {
			n, rerr := io.ReadFull(f, clusterBuf)
			if n == 0 && errors.Is(rerr, io.EOF) {
				break
			}
			if n < vmaClusterSize {
				for k := n; k < vmaClusterSize; k++ {
					clusterBuf[k] = 0
				}
			}
			var mask uint16
			var nonZero bytes.Buffer
			for s := 0; s < vmaSectorsPerClust; s++ {
				sec := clusterBuf[s*vmaSectorSize : (s+1)*vmaSectorSize]
				if !bytes.Equal(sec, zeroSector) {
					mask |= 1 << s
					nonZero.Write(sec)
				}
			}
			if mask != 0 {
				info := (clusterNum << 32) | (devID << 24) | uint64(mask)
				pending = append(pending, clusterEntry{
					info: info,
					mask: mask,
					data: append([]byte(nil), nonZero.Bytes()...),
				})
				if len(pending) == vmaMaxExtentBlocks {
					if ferr := flushExtent(); ferr != nil {
						_ = f.Close()
						return ferr
					}
				}
			}
			clusterNum++
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				break
			}
		}
		_ = f.Close()
	}
	return flushExtent()
}

// ParseProxmoxVMConf maps Proxmox qemu-server.conf (and optional .fw) into a PUQ-NAS VMConfig.
func ParseProxmoxVMConf(confText, fwText string) *VMConfig {
	cfg := &VMConfig{
		SchemaVersion: CurrentVMSchemaVersion,
		Hardware: VMHardware{
			MemoryMB: 1024,
			Sockets:  1,
			Cores:    1,
			CPUType:  "host",
			BIOS:     "seabios",
			Machine:  "i440fx",
			SCSIHW:   "virtio-scsi-single",
			Display:  VMDisplay{Type: "std"},
		},
		Options: VMOptions{
			OSType:              "linux",
			Autostart:           "no",
			TabletPointer:       true,
			ACPI:                true,
			KVM:                 true,
			BootSplash:          "puq-lockup",
			BootSplashTimeoutMs: 3000,
			ShutdownTimeoutSec:  60,
			GuestAgent:          VMGuestAgentOpts{FreezeOnSnapshot: true},
		},
	}

	for _, rawLine := range strings.Split(confText, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break // stop before snapshot sections
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		switch key {
		case "name":
			cfg.Name = val
		case "memory":
			if v, err := strconv.Atoi(val); err == nil && v >= 64 {
				cfg.Hardware.MemoryMB = v
			}
		case "cores":
			if v, err := strconv.Atoi(val); err == nil && v >= 1 {
				cfg.Hardware.Cores = v
			}
		case "sockets":
			if v, err := strconv.Atoi(val); err == nil && v >= 1 {
				cfg.Hardware.Sockets = v
			}
		case "cpu":
			cfg.Hardware.CPUType = strings.Split(val, ",")[0]
		case "bios":
			if strings.EqualFold(val, "ovmf") {
				cfg.Hardware.BIOS = "ovmf"
			}
		case "machine":
			if strings.Contains(strings.ToLower(val), "q35") {
				cfg.Hardware.Machine = "q35"
			}
		case "scsihw":
			cfg.Hardware.SCSIHW = val
		case "ostype":
			if strings.HasPrefix(strings.ToLower(val), "win11") {
				cfg.Options.OSType = "win11"
			} else if strings.HasPrefix(strings.ToLower(val), "win") {
				cfg.Options.OSType = "win10"
			} else if strings.HasPrefix(strings.ToLower(val), "l2") {
				cfg.Options.OSType = "linux"
			} else {
				cfg.Options.OSType = "other"
			}
		case "onboot":
			if val == "1" {
				cfg.Options.Autostart = "yes"
			}
		case "protection":
			cfg.Options.Protection = val == "1"
		case "tablet":
			cfg.Options.TabletPointer = val != "0"
		case "acpi":
			cfg.Options.ACPI = val != "0"
		case "kvm":
			cfg.Options.KVM = val != "0"
		case "agent":
			cfg.Options.GuestAgent.Enabled = strings.HasPrefix(val, "1")
		case "vga":
			cfg.Hardware.Display.Type = strings.Split(val, ",")[0]
		case "tpmstate0":
			cfg.Hardware.TPM = &VMTPMState{Version: "2.0"}
		case "efidisk0":
			cfg.Hardware.EFIDisk = &VMEFIDisk{PreEnrolledKeys: strings.Contains(val, "pre-enrolled-keys=1")}
		default:
			if strings.HasPrefix(key, "net") {
				nic := VMNIC{ID: key, Model: "virtio", MAC: GenerateMAC()}
				for _, tok := range strings.Split(val, ",") {
					kv := strings.SplitN(tok, "=", 2)
					if len(kv) != 2 {
						continue
					}
					switch kv[0] {
					case "virtio", "e1000", "e1000e", "rtl8139", "vmxnet3":
						nic.Model = kv[0]
						nic.MAC = kv[1]
					case "bridge":
						nic.Bridge = kv[1]
					case "tag":
						nic.VLANTag, _ = strconv.Atoi(kv[1])
					case "firewall":
						nic.Firewall = kv[1] == "1"
					}
				}
				cfg.Hardware.Networks = append(cfg.Hardware.Networks, nic)
			} else if strings.HasPrefix(key, "scsi") || strings.HasPrefix(key, "virtio") || strings.HasPrefix(key, "sata") || strings.HasPrefix(key, "ide") {
				if strings.Contains(val, "media=cdrom") {
					continue
				}
				ctrl := "virtio-scsi-single"
				switch {
				case strings.HasPrefix(key, "virtio"):
					ctrl = "virtio-blk"
				case strings.HasPrefix(key, "sata"):
					ctrl = "sata"
				case strings.HasPrefix(key, "ide"):
					ctrl = "ide"
				}
				cfg.Hardware.Disks = append(cfg.Hardware.Disks, VMDisk{
					ID:         key,
					Format:     "qcow2",
					Controller: ctrl,
					Discard:    strings.Contains(val, "discard=on"),
					IOThread:   strings.Contains(val, "iothread=1"),
					Backup:     !strings.Contains(val, "backup=0"),
				})
			}
		}
	}
	if cfg.Name == "" {
		cfg.Name = "imported-vm"
	}
	if fwText != "" {
		cfg.Firewall = ParseProxmoxFirewallConf(fwText)
	}
	return cfg
}

// ParseProxmoxFirewallConf parses Proxmox qemu-server.fw [OPTIONS]/[RULES] into VMFirewallConfig.
func ParseProxmoxFirewallConf(fwText string) VMFirewallConfig {
	out := VMFirewallConfig{
		Options: VMFirewallOptions{
			DHCP:         true,
			NDP:          true,
			MACFilter:    true,
			InputPolicy:  "DROP",
			OutputPolicy: "ACCEPT",
		},
	}
	section := ""
	for _, rawLine := range strings.Split(fwText, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToUpper(strings.Trim(line, "[]"))
			continue
		}
		if section == "OPTIONS" {
			kv := strings.SplitN(line, ":", 2)
			if len(kv) == 2 {
				k := strings.TrimSpace(kv[0])
				v := strings.TrimSpace(kv[1])
				switch k {
				case "enable":
					out.Options.Enabled = v == "1"
				case "policy_in":
					out.Options.InputPolicy = strings.ToUpper(v)
				case "policy_out":
					out.Options.OutputPolicy = strings.ToUpper(v)
				}
			}
		} else if section == "RULES" {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				rule := VMFirewallRule{
					ID:        newShortID("fw"),
					Enabled:   true,
					Direction: strings.ToUpper(fields[0]),
					Action:    strings.ToUpper(fields[1]),
				}
				out.Rules = append(out.Rules, rule)
			}
		}
	}
	return out
}

// GenerateProxmoxVMConf renders a Proxmox-compatible qemu-server.conf string from VMConfig.
func GenerateProxmoxVMConf(cfg *VMConfig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\n", cfg.Name)
	fmt.Fprintf(&b, "memory: %d\n", cfg.Hardware.MemoryMB)
	fmt.Fprintf(&b, "sockets: %d\n", max(1, cfg.Hardware.Sockets))
	fmt.Fprintf(&b, "cores: %d\n", max(1, cfg.Hardware.Cores))
	if cfg.Hardware.CPUType != "" {
		fmt.Fprintf(&b, "cpu: %s\n", cfg.Hardware.CPUType)
	}
	fmt.Fprintf(&b, "bios: %s\n", cfg.Hardware.BIOS)
	fmt.Fprintf(&b, "machine: %s\n", cfg.Hardware.Machine)
	fmt.Fprintf(&b, "scsihw: %s\n", cfg.Hardware.SCSIHW)
	fmt.Fprintf(&b, "vga: %s\n", cfg.Hardware.Display.Type)
	if cfg.Options.Autostart == "yes" {
		b.WriteString("onboot: 1\n")
	}
	if cfg.Options.Protection {
		b.WriteString("protection: 1\n")
	}
	if cfg.Options.GuestAgent.Enabled {
		b.WriteString("agent: 1\n")
	}
	if cfg.Hardware.TPM != nil {
		b.WriteString("tpmstate0: local:0,version=v2.0\n")
	}
	for _, d := range cfg.Hardware.Disks {
		fmt.Fprintf(&b, "%s: local:%s,size=%dM", d.ID, d.ID, d.SizeBytes/(1024*1024))
		if d.Discard {
			b.WriteString(",discard=on")
		}
		if d.IOThread {
			b.WriteString(",iothread=1")
		}
		b.WriteByte('\n')
	}
	for _, n := range cfg.Hardware.Networks {
		fmt.Fprintf(&b, "%s: %s=%s", n.ID, n.Model, n.MAC)
		if n.Bridge != "" {
			fmt.Fprintf(&b, ",bridge=%s", n.Bridge)
		}
		if n.VLANTag > 0 {
			fmt.Fprintf(&b, ",tag=%d", n.VLANTag)
		}
		if n.Firewall {
			b.WriteString(",firewall=1")
		}
		b.WriteByte('\n')
	}
	return b.String()
}
