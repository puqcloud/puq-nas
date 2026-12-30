// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

var (
	ciUsernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	ciLabelRe    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

func hasControlOrNewline(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ValidateCloudInitConfig validates Cloud-Init fields against newline/YAML injection and malformed network specs.
func ValidateCloudInitConfig(ci VMCloudInit) error {
	if hasControlOrNewline(ci.Username) {
		return errors.New("cloud-init username cannot contain newlines or control characters")
	}
	if u := strings.TrimSpace(ci.Username); u != "" && !ciUsernameRe.MatchString(u) {
		return fmt.Errorf("invalid cloud-init username %q", ci.Username)
	}
	if hasControlOrNewline(ci.Hostname) {
		return errors.New("cloud-init hostname cannot contain newlines or control characters")
	}
	if h := strings.TrimSpace(ci.Hostname); h != "" && !ciLabelRe.MatchString(h) {
		return fmt.Errorf("invalid cloud-init hostname %q", ci.Hostname)
	}
	if hasControlOrNewline(ci.DNSDomain) {
		return errors.New("cloud-init dns_domain cannot contain newlines or control characters")
	}
	if dom := strings.TrimSpace(ci.DNSDomain); dom != "" {
		if len(dom) > 253 {
			return errors.New("cloud-init dns_domain is too long")
		}
		for _, lbl := range strings.Split(strings.TrimSuffix(dom, "."), ".") {
			if !ciLabelRe.MatchString(lbl) {
				return fmt.Errorf("invalid cloud-init dns_domain %q", ci.DNSDomain)
			}
		}
	}
	if hasControlOrNewline(ci.DNSServers) {
		return errors.New("cloud-init dns_servers cannot contain newlines or control characters")
	}
	if dns := strings.TrimSpace(ci.DNSServers); dns != "" {
		for _, tok := range strings.Fields(strings.ReplaceAll(dns, ",", " ")) {
			if _, err := netip.ParseAddr(tok); err != nil {
				return fmt.Errorf("invalid cloud-init DNS server %q", tok)
			}
		}
	}
	for k, spec := range ci.IPConfigs {
		if hasControlOrNewline(k) || hasControlOrNewline(spec) {
			return errors.New("cloud-init ip_configs cannot contain newlines or control characters")
		}
		for _, tok := range strings.Split(strings.TrimSpace(spec), ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			kv := strings.SplitN(tok, "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid ip_config token %q", tok)
			}
			switch kv[0] {
			case "ip":
				if kv[1] != "dhcp" {
					if p, err := netip.ParsePrefix(kv[1]); err != nil || !p.Addr().Is4() {
						return fmt.Errorf("invalid IPv4 CIDR %q in ip_config", kv[1])
					}
				}
			case "gw":
				if a, err := netip.ParseAddr(kv[1]); err != nil || !a.Is4() {
					return fmt.Errorf("invalid IPv4 gateway %q in ip_config", kv[1])
				}
			case "ip6":
				if kv[1] != "dhcp" && kv[1] != "auto" {
					if p, err := netip.ParsePrefix(kv[1]); err != nil || !p.Addr().Is6() {
						return fmt.Errorf("invalid IPv6 CIDR %q in ip_config", kv[1])
					}
				}
			case "gw6":
				if a, err := netip.ParseAddr(kv[1]); err != nil || !a.Is6() {
					return fmt.Errorf("invalid IPv6 gateway %q in ip_config", kv[1])
				}
			default:
				return fmt.Errorf("unsupported ip_config key %q", kv[0])
			}
		}
	}
	if strings.TrimSpace(ci.SSHPublicKeys) != "" {
		for _, line := range strings.Split(strings.ReplaceAll(ci.SSHPublicKeys, "\r\n", "\n"), "\n") {
			k := strings.TrimSpace(line)
			if k == "" {
				continue
			}
			if hasControlOrNewline(k) {
				return errors.New("cloud-init ssh_public_keys contains invalid control characters")
			}
			fields := strings.Fields(k)
			if len(fields) < 2 {
				return errors.New("invalid SSH public key format in cloud-init")
			}
			switch fields[0] {
			case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
				"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com":
			default:
				return fmt.Errorf("unsupported SSH key type %q (key options are not allowed)", fields[0])
			}
			if _, err := base64.StdEncoding.DecodeString(fields[1]); err != nil {
				return errors.New("invalid base64 SSH key payload in cloud-init")
			}
		}
	}
	return nil
}

const isoSectorSize = 2048

type isoFileEntry struct {
	Name string
	Data []byte
}

// CloudInitPreview holds the rendered NoCloud metadata, user-data, and network-config payloads.
type CloudInitPreview struct {
	MetaData      string `json:"meta_data"`
	UserData      string `json:"user_data"`
	NetworkConfig string `json:"network_config"`
	ISOPath       string `json:"iso_path,omitempty"`
	ISOExists     bool   `json:"iso_exists"`
	ISOSizeBytes  int64  `json:"iso_size_bytes,omitempty"`
}

func (m *Manager) buildCloudInitPayloads(cfg *VMConfig, redactHash bool) (metaData, userData, netCfgStr string) {
	ci := cfg.Hardware.CloudInit
	if ci == nil {
		return "", "", ""
	}
	m.mu.RLock()
	rawPass := m.secrets.CloudInitPasswords[cfg.UUID]
	m.mu.RUnlock()

	host := strings.TrimSpace(ci.Hostname)
	if host == "" {
		host = sanitizeVMNameSlug(cfg.Name)
	}
	metaData = fmt.Sprintf("instance-id: %s-%d\nlocal-hostname: %s\n", cfg.UUID, cfg.Generation, host)

	if strings.TrimSpace(ci.CustomUserData) != "" {
		userData = ci.CustomUserData
	} else {
		var ub strings.Builder
		ub.WriteString("#cloud-config\n")
		fmt.Fprintf(&ub, "hostname: %q\n", host)
		if strings.TrimSpace(ci.DNSDomain) != "" {
			fmt.Fprintf(&ub, "fqdn: %q\n", host+"."+strings.TrimSpace(ci.DNSDomain))
		}
		ub.WriteString("manage_etc_hosts: true\n")
		if ci.PackageUpgrade {
			ub.WriteString("package_upgrade: true\n")
		}
		user := strings.TrimSpace(ci.Username)
		keys := strings.TrimSpace(ci.SSHPublicKeys)
		if user != "" {
			ub.WriteString("users:\n")
			ub.WriteString("  - default\n")
			fmt.Fprintf(&ub, "  - name: %q\n", user)
			fmt.Fprintf(&ub, "    gecos: %q\n", user)
			ub.WriteString("    groups: [adm, sudo, wheel]\n")
			ub.WriteString("    sudo: ALL=(ALL) NOPASSWD:ALL\n")
			ub.WriteString("    shell: /bin/bash\n")
			ub.WriteString("    lock_passwd: false\n")
			if rawPass != "" {
				if redactHash {
					ub.WriteString("    passwd: <REDACTED-HASH>\n")
				} else if hash, err := runtime.ComputeShadowSHA512(rawPass); err == nil {
					fmt.Fprintf(&ub, "    passwd: %s\n", hash)
				}
			}
			if keys != "" {
				ub.WriteString("    ssh_authorized_keys:\n")
				for _, line := range strings.Split(keys, "\n") {
					k := strings.TrimSpace(line)
					if k != "" {
						fmt.Fprintf(&ub, "      - %s\n", k)
					}
				}
			}
		} else if keys != "" {
			ub.WriteString("ssh_authorized_keys:\n")
			for _, line := range strings.Split(keys, "\n") {
				k := strings.TrimSpace(line)
				if k != "" {
					fmt.Fprintf(&ub, "  - %s\n", k)
				}
			}
		}
		if keys != "" {
			ub.WriteString("ssh_pwauth: false\n")
		} else {
			ub.WriteString("ssh_pwauth: true\n")
		}
		ub.WriteString("chpasswd:\n  expire: false\n")
		userData = ub.String()
	}

	var netCfg strings.Builder
	netCfg.WriteString("version: 2\nethernets:\n")
	if len(cfg.Hardware.Networks) == 0 {
		netCfg.WriteString("  eth0:\n    dhcp4: true\n")
	} else {
		for idx, nic := range cfg.Hardware.Networks {
			ifName := fmt.Sprintf("eth%d", idx)
			spec := strings.TrimSpace(ci.IPConfigs[nic.ID])
			fmt.Fprintf(&netCfg, "  %s:\n", ifName)
			if nic.MAC != "" {
				fmt.Fprintf(&netCfg, "    match:\n      macaddress: %q\n    set-name: %s\n", strings.ToLower(nic.MAC), ifName)
			}
			var ip4, gw4, ip6, gw6 string
			dhcp4 := spec == "" || strings.Contains(spec, "ip=dhcp")
			dhcp6 := strings.Contains(spec, "ip6=dhcp")
			for _, tok := range strings.Split(spec, ",") {
				kv := strings.SplitN(strings.TrimSpace(tok), "=", 2)
				if len(kv) != 2 {
					continue
				}
				switch kv[0] {
				case "ip":
					if kv[1] != "dhcp" {
						ip4 = kv[1]
					}
				case "gw":
					gw4 = kv[1]
				case "ip6":
					if kv[1] != "dhcp" && kv[1] != "auto" {
						ip6 = kv[1]
					}
				case "gw6":
					gw6 = kv[1]
				}
			}
			if dhcp4 || (ip4 == "" && ip6 == "" && !dhcp6) {
				netCfg.WriteString("    dhcp4: true\n")
			}
			if dhcp6 {
				netCfg.WriteString("    dhcp6: true\n")
			}
			if ip4 != "" || ip6 != "" {
				netCfg.WriteString("    addresses:\n")
				if ip4 != "" {
					fmt.Fprintf(&netCfg, "      - %s\n", ip4)
				}
				if ip6 != "" {
					fmt.Fprintf(&netCfg, "      - %s\n", ip6)
				}
			}
			if gw4 != "" || gw6 != "" {
				netCfg.WriteString("    routes:\n")
				if gw4 != "" {
					fmt.Fprintf(&netCfg, "      - to: default\n        via: %s\n", gw4)
				}
				if gw6 != "" {
					fmt.Fprintf(&netCfg, "      - to: \"::/0\"\n        via: %s\n", gw6)
				}
			}
			if strings.TrimSpace(ci.DNSServers) != "" {
				netCfg.WriteString("    nameservers:\n      addresses:\n")
				for _, ns := range strings.Fields(strings.ReplaceAll(ci.DNSServers, ",", " ")) {
					fmt.Fprintf(&netCfg, "        - %s\n", ns)
				}
				if strings.TrimSpace(ci.DNSDomain) != "" {
					fmt.Fprintf(&netCfg, "      search: [%s]\n", strings.TrimSpace(ci.DNSDomain))
				}
			}
		}
	}
	return metaData, userData, netCfg.String()
}

// PreviewCloudInit returns the rendered Cloud-Init configuration (with password hash redacted) and ISO status.
func (m *Manager) PreviewCloudInit(cfg *VMConfig, vmDir string) CloudInitPreview {
	if cfg == nil || cfg.Hardware.CloudInit == nil {
		return CloudInitPreview{}
	}
	md, ud, nc := m.buildCloudInitPayloads(cfg, true)
	out := CloudInitPreview{
		MetaData:      md,
		UserData:      ud,
		NetworkConfig: nc,
	}
	if vmDir != "" {
		isoPath := filepath.Join(vmDir, "cloudinit.iso")
		out.ISOPath = isoPath
		if st, err := os.Stat(isoPath); err == nil {
			out.ISOExists = true
			out.ISOSizeBytes = st.Size()
		}
	}
	return out
}

// EnsureCloudInitISO generates a NoCloud ISO9660 + Joliet image ("cidata") for cfg inside vmDir.
func (m *Manager) EnsureCloudInitISO(cfg *VMConfig, vmDir string) (string, error) {
	if cfg == nil || cfg.Hardware.CloudInit == nil || !cfg.Hardware.CloudInit.Enabled {
		return "", nil
	}
	metaData, userData, netCfgStr := m.buildCloudInitPayloads(cfg, false)

	files := []isoFileEntry{
		{Name: "meta-data", Data: []byte(metaData)},
		{Name: "user-data", Data: []byte(userData)},
		{Name: "network-config", Data: []byte(netCfgStr)},
	}
	isoBytes := BuildCIDataISO("cidata", files)
	outPath := filepath.Join(vmDir, "cloudinit.iso")
	if err := os.WriteFile(outPath, isoBytes, 0o644); err != nil {
		return "", err
	}
	return outPath, nil
}

// BuildCIDataISO constructs a minimal valid ISO9660 + Joliet image in pure Go stdlib.
// Joliet (SVD at sector 17) preserves exact lowercase filenames ("meta-data", "user-data", "network-config")
// which cloud-init requires when mounting LABEL=cidata.
func BuildCIDataISO(volumeLabel string, files []isoFileEntry) []byte {
	// Layout:
	// Sectors 0..15: System Area (zeroes)
	// Sector 16: Primary Volume Descriptor (PVD)
	// Sector 17: Supplementary Volume Descriptor (SVD - Joliet UCS-2)
	// Sector 18: Volume Descriptor Set Terminator
	// Sector 19: PVD Root Directory
	// Sector 20: SVD (Joliet) Root Directory
	// Sector 21+: File data extents (each padded to 2048-byte sector)
	const (
		pvdSector     = 16
		svdSector     = 17
		termSector    = 18
		pvdRootSector = 19
		svdRootSector = 20
		firstDataSec  = 21
	)

	curSec := uint32(firstDataSec)
	fileSecs := make([]uint32, len(files))
	for i, f := range files {
		fileSecs[i] = curSec
		secs := uint32((len(f.Data) + isoSectorSize - 1) / isoSectorSize)
		if secs == 0 {
			secs = 1
		}
		curSec += secs
	}
	totalSectors := curSec

	buf := make([]byte, int(totalSectors)*isoSectorSize)

	writeBothEndian32 := func(b []byte, v uint32) {
		binary.LittleEndian.PutUint32(b[0:4], v)
		binary.BigEndian.PutUint32(b[4:8], v)
	}
	writeBothEndian16 := func(b []byte, v uint16) {
		binary.LittleEndian.PutUint16(b[0:2], v)
		binary.BigEndian.PutUint16(b[2:4], v)
	}
	encodeUCS2BE := func(s string) []byte {
		u16 := utf16.Encode([]rune(s))
		out := make([]byte, len(u16)*2)
		for i, v := range u16 {
			binary.BigEndian.PutUint16(out[i*2:i*2+2], v)
		}
		return out
	}

	buildDirRecord := func(nameBytes []byte, extentSec, dataLen uint32, isDir bool) []byte {
		recLen := 33 + len(nameBytes)
		if recLen%2 != 0 {
			recLen++
		}
		rec := make([]byte, recLen)
		rec[0] = byte(recLen)
		writeBothEndian32(rec[2:10], extentSec)
		writeBothEndian32(rec[10:18], dataLen)
		rec[18] = 126 // 2026 - 1900
		rec[19] = 12
		rec[20] = 25
		if isDir {
			rec[25] = 0x02
		}
		writeBothEndian16(rec[28:32], 1)
		rec[32] = byte(len(nameBytes))
		copy(rec[33:], nameBytes)
		return rec
	}

	// Build PVD Root Directory (sector 19) and SVD Joliet Root Directory (sector 20)
	buildRootDir := func(rootSec uint32, joliet bool) []byte {
		var dir []byte
		dir = append(dir, buildDirRecord([]byte{0x00}, rootSec, isoSectorSize, true)...)
		dir = append(dir, buildDirRecord([]byte{0x01}, rootSec, isoSectorSize, true)...)
		for i, f := range files {
			var nb []byte
			if joliet {
				nb = encodeUCS2BE(f.Name)
			} else {
				nb = []byte(strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_")) + ";1")
			}
			dir = append(dir, buildDirRecord(nb, fileSecs[i], uint32(len(f.Data)), false)...)
		}
		return dir
	}

	pvdRoot := buildRootDir(pvdRootSector, false)
	svdRoot := buildRootDir(svdRootSector, true)
	copy(buf[pvdRootSector*isoSectorSize:], pvdRoot)
	copy(buf[svdRootSector*isoSectorSize:], svdRoot)

	// Write PVD (sector 16)
	pvd := buf[pvdSector*isoSectorSize : (pvdSector+1)*isoSectorSize]
	pvd[0] = 1 // Primary
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copyPaddedASCII(pvd[8:40], "LINUX")
	copyPaddedASCII(pvd[40:72], volumeLabel)
	writeBothEndian32(pvd[80:88], totalSectors)
	writeBothEndian16(pvd[120:124], 1)
	writeBothEndian16(pvd[124:128], 1)
	writeBothEndian16(pvd[128:132], isoSectorSize)
	rootRecPVD := buildDirRecord([]byte{0x00}, pvdRootSector, isoSectorSize, true)
	copy(pvd[156:156+len(rootRecPVD)], rootRecPVD)
	pvd[881] = 1

	// Write SVD Joliet (sector 17)
	svd := buf[svdSector*isoSectorSize : (svdSector+1)*isoSectorSize]
	svd[0] = 2 // Supplementary
	copy(svd[1:6], "CD001")
	svd[6] = 1
	copyPaddedUCS2BE(svd[8:40], "LINUX")
	copyPaddedUCS2BE(svd[40:72], volumeLabel)
	writeBothEndian32(svd[80:88], totalSectors)
	svd[88] = 0x25 // Joliet UCS-2 Level 3 escape sequence "%/E"
	svd[89] = 0x2F
	svd[90] = 0x45
	writeBothEndian16(svd[120:124], 1)
	writeBothEndian16(svd[124:128], 1)
	writeBothEndian16(svd[128:132], isoSectorSize)
	rootRecSVD := buildDirRecord([]byte{0x00}, svdRootSector, isoSectorSize, true)
	copy(svd[156:156+len(rootRecSVD)], rootRecSVD)
	svd[881] = 1

	// Write Volume Descriptor Set Terminator (sector 18)
	term := buf[termSector*isoSectorSize : (termSector+1)*isoSectorSize]
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1

	// Write File Extents
	for i, f := range files {
		copy(buf[int(fileSecs[i])*isoSectorSize:], f.Data)
	}
	return buf
}

func copyPaddedASCII(dst []byte, s string) {
	for i := range dst {
		dst[i] = ' '
	}
	copy(dst, []byte(s))
}

func copyPaddedUCS2BE(dst []byte, s string) {
	u16 := utf16.Encode([]rune(s))
	for i := 0; i+1 < len(dst); i += 2 {
		dst[i] = 0x00
		dst[i+1] = 0x20
	}
	for i, v := range u16 {
		if i*2+1 >= len(dst) {
			break
		}
		binary.BigEndian.PutUint16(dst[i*2:i*2+2], v)
	}
}
