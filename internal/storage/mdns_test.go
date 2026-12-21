// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/binary"
	"net"
	"strings"
	"syscall"
	"testing"
)

func buildTestMDNSQuery(qname string, qtype uint16) []byte {
	hdr := make([]byte, 12)
	binary.BigEndian.PutUint16(hdr[4:6], 1) // 1 question
	pkt := append(hdr, encodeDNSName(qname)...)
	tail := make([]byte, 4)
	binary.BigEndian.PutUint16(tail[0:2], qtype)
	binary.BigEndian.PutUint16(tail[2:4], dnsClassIN)
	return append(pkt, tail...)
}

func mustLANAddr(t *testing.T, cidr string) lanIPv4Addr {
	t.Helper()
	ip, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatalf("ParseCIDR(%q): %v", cidr, err)
	}
	v4 := ip.To4()
	return lanIPv4Addr{
		IP:      v4,
		IPNet:   ipNet,
		IsDocIP: isRFC5737DocIPv4(v4),
	}
}

func TestMDNSQueryParseAndBuildResponse(t *testing.T) {
	cfg := mdnsServiceConfig{
		SMBEnabled:  true,
		NFSEnabled:  true,
		FTPEnabled:  true,
		FTPPort:     21,
		SFTPEnabled: true,
		SFTPPort:    22,
	}
	ips := []net.IP{net.ParseIP("192.168.131.67").To4()}

	// Test _smb._tcp.local PTR query
	qPkt := buildTestMDNSQuery("_smb._tcp.local", dnsTypePTR)
	txID, flags, qs, err := parseMDNSQueryPacket(qPkt)
	if err != nil || txID != 0 || flags != 0 || len(qs) != 1 || qs[0].QType != dnsTypePTR {
		t.Fatalf("parseMDNSQueryPacket failed: tx=%d flags=%d qs=%+v err=%v", txID, flags, qs, err)
	}

	ans, add := buildMDNSQueryResponse("puqnas-vm4000", cfg, ips, qs, mdnsDefaultTTL)
	if len(ans) != 1 || ans[0].Type != dnsTypePTR || !strings.EqualFold(ans[0].TargetName, "puqnas-vm4000._smb._tcp.local") {
		t.Fatalf("unexpected SMB PTR answers: %+v", ans)
	}
	if len(add) < 3 {
		t.Fatalf("expected SRV+TXT+A additional records, got %+v", add)
	}

	raw := encodeMDNSResponse(txID, ans, add)
	if len(raw) < 12 || binary.BigEndian.Uint16(raw[6:8]) != 1 {
		t.Fatalf("unexpected encoded mDNS packet length/ancount: len=%d", len(raw))
	}

	// Test single-IP A query uses Cache-Flush (0x8001), whereas multi-alias RRset uses IN (0x0001).
	_, _, aQs, err := parseMDNSQueryPacket(buildTestMDNSQuery("puqnas-vm4000.local", dnsTypeA))
	if err != nil {
		t.Fatal(err)
	}
	aAns, _ := buildMDNSQueryResponse("puqnas-vm4000", cfg, ips, aQs, mdnsDefaultTTL)
	if len(aAns) != 1 || aAns[0].Type != dnsTypeA || aAns[0].Class != dnsClassINFlush || !aAns[0].IPv4.Equal(net.ParseIP("192.168.131.67")) {
		t.Fatalf("unexpected single-IP A answers: %+v", aAns)
	}

	multiAliasIPs := []net.IP{net.ParseIP("192.168.99.2").To4(), net.ParseIP("192.168.100.2").To4()}
	multiAns, _ := buildMDNSQueryResponse("puqnas-vm4000", cfg, multiAliasIPs, aQs, mdnsDefaultTTL)
	if len(multiAns) != 2 || multiAns[0].Class != dnsClassIN || multiAns[1].Class != dnsClassIN {
		t.Fatalf("expected 2 non-flush IN A records for multi-alias interface, got %+v", multiAns)
	}

	// Test RFC 5737 doc IP filter
	if !isRFC5737DocIPv4(net.ParseIP("192.0.2.106")) {
		t.Fatal("expected 192.0.2.106 to be flagged as RFC5737 doc IP")
	}
	if isRFC5737DocIPv4(net.ParseIP("192.168.131.67")) {
		t.Fatal("192.168.131.67 must not be flagged as RFC5737 doc IP")
	}

	// Internal Docker/container/tunnel bridges must never be advertised on LAN mDNS/WSDD,
	// whereas NAS & KVM bridges (br0, br1, br-lan, br-vm, virbr0), bonds, and VLANs must work!
	for _, skip := range []string{"lo", "docker0", "docker_gwbridge", "br-480a1d2252eb", "veth2925d2c", "vnet0", "cni0", "tun0", "tap0"} {
		if !isInternalVirtualInterface(skip, "") {
			t.Fatalf("expected %q to be filtered as internal container/virtual interface", skip)
		}
	}
	for _, keep := range []string{"eth0", "eno1", "enp3s0", "bond0", "bond-lan", "br0", "br1", "br-lan", "br-vm", "virbr0", "eth0.10", "bond0.20", "br0.30"} {
		if isInternalVirtualInterface(keep, "") {
			t.Fatalf("expected %q to be kept as first-class NAS/VM LAN interface", keep)
		}
	}
}

func TestMultiSubnetBridgeBondVLANSelectionAndDockerRejection(t *testing.T) {
	ifaces := []lanInterface{
		{
			Index:     8,
			Name:      "br0", // primary LAN bridge over bond0
			Multicast: true,
			Addrs:     []lanIPv4Addr{mustLANAddr(t, "192.168.131.76/24")},
		},
		{
			Index:     9,
			Name:      "br-vm", // KVM virtual machine bridge subnet
			Multicast: true,
			Addrs:     []lanIPv4Addr{mustLANAddr(t, "10.20.30.1/24")},
		},
		{
			Index:     10,
			Name:      "bond0.50", // Storage VLAN on Link Aggregation bond
			Multicast: true,
			Addrs:     []lanIPv4Addr{mustLANAddr(t, "172.30.50.10/24")},
		},
		{
			Index:     11,
			Name:      "eth3", // Multi-subnet NIC with two IPv4 aliases
			Multicast: true,
			Addrs: []lanIPv4Addr{
				mustLANAddr(t, "192.168.99.2/24"),
				mustLANAddr(t, "192.168.100.2/24"),
			},
		},
	}

	// 1. Query on br0 (ifindex=8) resolves strictly to 192.168.131.76.
	iface, ips, ok := selectLANQueryResponseForPacket(ifaces, 8, net.ParseIP("192.168.131.62"))
	if !ok || iface.Name != "br0" || len(ips) != 1 || !ips[0].Equal(net.ParseIP("192.168.131.76")) {
		t.Fatalf("br0 query mismatch: ok=%v iface=%s ips=%v", ok, iface.Name, ips)
	}

	// 2. Query from a KVM guest on br-vm (ifindex=9) resolves strictly to 10.20.30.1.
	iface, ips, ok = selectLANQueryResponseForPacket(ifaces, 9, net.ParseIP("10.20.30.55"))
	if !ok || iface.Name != "br-vm" || len(ips) != 1 || !ips[0].Equal(net.ParseIP("10.20.30.1")) {
		t.Fatalf("br-vm query mismatch: ok=%v iface=%s ips=%v", ok, iface.Name, ips)
	}

	// 3. Query on VLAN bond0.50 (ifindex=10) resolves strictly to 172.30.50.10.
	iface, ips, ok = selectLANQueryResponseForPacket(ifaces, 10, net.ParseIP("172.30.50.99"))
	if !ok || iface.Name != "bond0.50" || len(ips) != 1 || !ips[0].Equal(net.ParseIP("172.30.50.10")) {
		t.Fatalf("bond0.50 query mismatch: ok=%v iface=%s ips=%v", ok, iface.Name, ips)
	}

	// 4. Query on multi-alias eth3 (ifindex=11) from 192.168.100.44 selects the matching subnet 192.168.100.2.
	iface, ips, ok = selectLANQueryResponseForPacket(ifaces, 11, net.ParseIP("192.168.100.44"))
	if !ok || iface.Name != "eth3" || len(ips) != 1 || !ips[0].Equal(net.ParseIP("192.168.100.2")) {
		t.Fatalf("eth3 secondary subnet query mismatch: ok=%v iface=%s ips=%v", ok, iface.Name, ips)
	}

	// 5. Packet arriving on docker0 (ifindex=6) or br-480a1d2252eb (ifindex=7) must be dropped!
	if _, _, ok := selectLANQueryResponseForPacket(ifaces, 6, net.ParseIP("172.17.0.3")); ok {
		t.Fatal("expected query arriving on docker0 (ifindex=6) to be ignored")
	}
	if _, _, ok := selectLANQueryResponseForPacket(ifaces, 7, net.ParseIP("172.18.0.5")); ok {
		t.Fatal("expected query arriving on Docker Compose bridge (ifindex=7) to be ignored")
	}

	// 6. Local host loopback diagnostic query (127.0.0.1 on lo ifindex=1) still resolves primary LAN IP.
	iface, ips, ok = selectLANQueryResponseForPacket(ifaces, 1, net.ParseIP("127.0.0.1"))
	if !ok || iface.Name != "br0" || len(ips) != 1 || !ips[0].Equal(net.ParseIP("192.168.131.76")) {
		t.Fatalf("loopback fallback mismatch: ok=%v iface=%s ips=%v", ok, iface.Name, ips)
	}

	// 7. Verify IP_PKTINFO control message parsing extracts ipi_ifindex accurately.
	pktInfoData := make([]byte, 12) // struct in_pktinfo: int ipi_ifindex, in_addr, in_addr
	binary.NativeEndian.PutUint32(pktInfoData[0:4], 9)
	cmsg := make([]byte, syscall.CmsgSpace(len(pktInfoData)))
	hdr := (*syscall.Cmsghdr)( /* safe layout via encoding */ nil)
	_ = hdr
	binary.NativeEndian.PutUint64(cmsg[0:8], uint64(syscall.CmsgLen(len(pktInfoData))))
	binary.NativeEndian.PutUint32(cmsg[8:12], uint32(syscall.IPPROTO_IP))
	binary.NativeEndian.PutUint32(cmsg[12:16], uint32(syscall.IP_PKTINFO))
	copy(cmsg[syscall.CmsgLen(0):], pktInfoData)
	if got := parseIPv4PktInfoIfindex(cmsg); got != 9 {
		t.Fatalf("expected parseIPv4PktInfoIfindex=9, got %d", got)
	}
}
