// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	mdnsMulticastAddr        = "224.0.0.251:5353"
	mdnsDefaultTTL           = uint32(120)
	lanTopologyPollInterval  = 10 * time.Second
	mdnsPeriodicRefreshEvery = 60 * time.Second

	dnsTypeA   uint16 = 1
	dnsTypePTR uint16 = 12
	dnsTypeTXT uint16 = 16
	dnsTypeSRV uint16 = 33
	dnsTypeANY uint16 = 255

	dnsClassIN         uint16 = 1
	dnsClassINFlush    uint16 = 0x8001
	dnsQuestionUnicast uint16 = 0x8000
)

// linuxIPMreqn matches Linux struct ip_mreqn (12 bytes: imr_multiaddr, imr_address, imr_ifindex)
// so multicast group joins and outgoing multicast packets bind explicitly to kernel interface index
// (supporting bridges br0/br-lan/br-vm, bonds bond0, VLANs bond0.20/br0.30, and multi-NIC subnets).
type linuxIPMreqn struct {
	Multiaddr [4]byte
	Address   [4]byte
	Ifindex   int32
}

type lanIPv4Addr struct {
	IP      net.IP
	IPNet   *net.IPNet
	IsDocIP bool
}

type lanInterface struct {
	Index     int
	Name      string
	Multicast bool
	Addrs     []lanIPv4Addr
}

func (li lanInterface) primaryIPv4() net.IP {
	for _, a := range li.Addrs {
		if !a.IsDocIP {
			return a.IP
		}
	}
	if len(li.Addrs) > 0 {
		return li.Addrs[0].IP
	}
	return nil
}

func (li lanInterface) nonDocOrFallbackIPv4s() []net.IP {
	var regular []net.IP
	var fallback []net.IP
	for _, a := range li.Addrs {
		if !a.IsDocIP {
			regular = append(regular, a.IP)
		} else {
			fallback = append(fallback, a.IP)
		}
	}
	if len(regular) > 0 {
		return regular
	}
	return fallback
}

func (li lanInterface) selectIPv4sForPeer(srcIP net.IP) []net.IP {
	if v4 := srcIP.To4(); v4 != nil && !v4.IsUnspecified() && !v4.IsLoopback() {
		var matched []net.IP
		for _, a := range li.Addrs {
			if a.IPNet != nil && a.IPNet.Contains(v4) {
				matched = append(matched, a.IP)
			}
		}
		if len(matched) > 0 {
			return matched
		}
	}
	return li.nonDocOrFallbackIPv4s()
}

type mdnsServiceConfig struct {
	SMBEnabled  bool
	NFSEnabled  bool
	FTPEnabled  bool
	FTPPort     int
	SFTPEnabled bool
	SFTPPort    int
}

func (c mdnsServiceConfig) anyEnabled() bool {
	return c.SMBEnabled || c.NFSEnabled || c.FTPEnabled || c.SFTPEnabled
}

type mdnsServiceEntry struct {
	ServiceType string
	Instance    string
	Port        int
	TXTs        []string
}

type mdnsQuestion struct {
	Name    string
	QType   uint16
	QClass  uint16
	Unicast bool
}

type mdnsRecord struct {
	Name       string
	Type       uint16
	Class      uint16
	TTL        uint32
	RData      []byte
	TargetName string // used only when building SRV/PTR cleanly without compression pointers
	Port       uint16
	TXTs       []string
	IPv4       net.IP
}

type mdnsServer struct {
	mu            sync.Mutex
	writeMu       sync.Mutex
	hostname      string
	cfg           mdnsServiceConfig
	conn          net.PacketConn
	mcast         *net.UDPAddr
	joinedMembers map[string]bool
	stopCh        chan struct{}
	wg            sync.WaitGroup
}

func joinIPv4MulticastIfindex(fd int, groupIP, localIP net.IP, ifindex int) error {
	g4 := groupIP.To4()
	if g4 == nil {
		return errors.New("invalid IPv4 multicast group")
	}
	var mreqn linuxIPMreqn
	copy(mreqn.Multiaddr[:], g4)
	if l4 := localIP.To4(); l4 != nil {
		copy(mreqn.Address[:], l4)
	}
	mreqn.Ifindex = int32(ifindex)
	_, _, errno := syscall.Syscall6(
		syscall.SYS_SETSOCKOPT,
		uintptr(fd),
		uintptr(syscall.IPPROTO_IP),
		uintptr(syscall.IP_ADD_MEMBERSHIP),
		uintptr(unsafe.Pointer(&mreqn)),
		unsafe.Sizeof(mreqn),
		0,
	)
	if errno != 0 && errno != syscall.EADDRINUSE {
		return errno
	}
	return nil
}

func setIPv4MulticastOutIfindex(fd int, localIP net.IP, ifindex int) error {
	var mreqn linuxIPMreqn
	if l4 := localIP.To4(); l4 != nil {
		copy(mreqn.Address[:], l4)
	}
	mreqn.Ifindex = int32(ifindex)
	_, _, errno := syscall.Syscall6(
		syscall.SYS_SETSOCKOPT,
		uintptr(fd),
		uintptr(syscall.IPPROTO_IP),
		uintptr(syscall.IP_MULTICAST_IF),
		uintptr(unsafe.Pointer(&mreqn)),
		unsafe.Sizeof(mreqn),
		0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}

func parseIPv4PktInfoIfindex(oob []byte) int {
	if len(oob) == 0 {
		return 0
	}
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return 0
	}
	for _, m := range msgs {
		if m.Header.Level == syscall.IPPROTO_IP && m.Header.Type == syscall.IP_PKTINFO && len(m.Data) >= 4 {
			ifidx := int(int32(binary.NativeEndian.Uint32(m.Data[:4])))
			if ifidx > 0 {
				return ifidx
			}
		}
	}
	return 0
}

func writeMulticastOnLANInterface(writeMu *sync.Mutex, conn net.PacketConn, dst *net.UDPAddr, ifindex int, ifaceIP net.IP, payload []byte) {
	if conn == nil || dst == nil || len(payload) == 0 {
		return
	}
	if writeMu != nil {
		writeMu.Lock()
		defer writeMu.Unlock()
	}
	if udpConn, ok := conn.(*net.UDPConn); ok && (ifindex > 0 || ifaceIP != nil) {
		if rawConn, err := udpConn.SyscallConn(); err == nil {
			_ = rawConn.Control(func(fd uintptr) {
				if setIPv4MulticastOutIfindex(int(fd), ifaceIP, ifindex) != nil && ifaceIP != nil {
					if v4 := ifaceIP.To4(); v4 != nil {
						var addr [4]byte
						copy(addr[:], v4)
						_ = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, addr)
					}
				}
			})
		}
	}
	_, _ = conn.WriteTo(payload, dst)
}

func membershipKey(ifindex int, ip net.IP) string {
	return fmt.Sprintf("%d:%s", ifindex, ip.To4().String())
}

func startMDNSServer(hostname string, cfg mdnsServiceConfig) (*mdnsServer, error) {
	hostname = sanitizeMDNSHostname(hostname)
	mcastAddr, err := net.ResolveUDPAddr("udp4", mdnsMulticastAddr)
	if err != nil {
		return nil, err
	}

	joinedInit := make(map[string]bool)
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) {
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
				const soReusePort = 15 // Linux SO_REUSEPORT
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)

				for _, iface := range collectActiveL3LANInterfaces("/sys") {
					if !iface.Multicast {
						continue
					}
					ip := iface.primaryIPv4()
					if ip == nil {
						continue
					}
					if joinIPv4MulticastIfindex(int(fd), mcastAddr.IP, ip, iface.Index) == nil {
						joinedInit[membershipKey(iface.Index, ip)] = true
					}
				}
			})
		},
	}

	pc, err := lc.ListenPacket(context.Background(), "udp4", ":5353")
	if err != nil {
		return nil, err
	}

	srv := &mdnsServer{
		hostname:      hostname,
		cfg:           cfg,
		conn:          pc,
		mcast:         mcastAddr,
		joinedMembers: joinedInit,
		stopCh:        make(chan struct{}),
	}
	srv.wg.Add(2)
	go srv.serveLoop()
	go srv.announceLoop()
	return srv, nil
}

// refreshMemberships discovers all currently active L3 LAN interfaces (physical NICs, bonds,
// bridges, and VLANs while excluding Docker networks and L2 slave ports), joins mDNS multicast
// by (Ifindex, IP) on any newly created or re-addressed interface, and returns both the full list
// and any newly joined interfaces so topology changes announce immediately.
func (s *mdnsServer) refreshMemberships() (all []lanInterface, newlyJoined []lanInterface) {
	all = collectActiveL3LANInterfaces("/sys")
	udpConn, ok := s.conn.(*net.UDPConn)
	if !ok || udpConn == nil || s.mcast == nil {
		return all, nil
	}
	rawConn, err := udpConn.SyscallConn()
	if err != nil {
		return all, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.joinedMembers == nil {
		s.joinedMembers = make(map[string]bool)
	}
	_ = rawConn.Control(func(fd uintptr) {
		for _, iface := range all {
			if !iface.Multicast {
				continue
			}
			ip := iface.primaryIPv4()
			if ip == nil {
				continue
			}
			key := membershipKey(iface.Index, ip)
			if s.joinedMembers[key] {
				continue
			}
			if joinIPv4MulticastIfindex(int(fd), s.mcast.IP, ip, iface.Index) == nil {
				s.joinedMembers[key] = true
				newlyJoined = append(newlyJoined, iface)
			}
		}
	})
	return all, newlyJoined
}

func (s *mdnsServer) update(hostname string, cfg mdnsServiceConfig) {
	s.mu.Lock()
	s.hostname = sanitizeMDNSHostname(hostname)
	s.cfg = cfg
	s.mu.Unlock()
	s.announceAll(mdnsDefaultTTL)
}

func (s *mdnsServer) stop() {
	s.mu.Lock()
	select {
	case <-s.stopCh:
		s.mu.Unlock()
		return
	default:
		close(s.stopCh)
	}
	conn := s.conn
	s.mu.Unlock()

	s.announceAll(0)
	if conn != nil {
		_ = conn.Close()
	}
	s.wg.Wait()
}

func (s *mdnsServer) serveLoop() {
	defer s.wg.Done()
	buf := make([]byte, 4096)
	oob := make([]byte, 128)
	udpConn, isUDP := s.conn.(*net.UDPConn)

	for {
		var (
			n         int
			inIfindex int
			remote    net.Addr
			err       error
		)
		if isUDP && udpConn != nil {
			var oobn int
			var uaddr *net.UDPAddr
			n, oobn, _, uaddr, err = udpConn.ReadMsgUDP(buf, oob)
			if uaddr != nil {
				remote = uaddr
			}
			if err == nil && oobn > 0 {
				inIfindex = parseIPv4PktInfoIfindex(oob[:oobn])
			}
		} else {
			n, remote, err = s.conn.ReadFrom(buf)
		}
		if err != nil {
			select {
			case <-s.stopCh:
				return
			default:
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
		}
		if n < 12 {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		s.handlePacket(pkt, inIfindex, remote)
	}
}

func (s *mdnsServer) announceLoop() {
	defer s.wg.Done()
	for i := 0; i < 3; i++ {
		s.announceAll(mdnsDefaultTTL)
		select {
		case <-s.stopCh:
			return
		case <-time.After(1 * time.Second):
		}
	}
	topoTicker := time.NewTicker(lanTopologyPollInterval)
	defer topoTicker.Stop()
	refreshTicker := time.NewTicker(mdnsPeriodicRefreshEvery)
	defer refreshTicker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case <-topoTicker.C:
			_, added := s.refreshMemberships()
			if len(added) > 0 {
				s.announceOnInterfaces(added, mdnsDefaultTTL)
			}
		case <-refreshTicker.C:
			s.announceAll(mdnsDefaultTTL)
		}
	}
}

func (s *mdnsServer) handlePacket(pkt []byte, inIfindex int, remote net.Addr) {
	txID, flags, questions, err := parseMDNSQueryPacket(pkt)
	if err != nil || (flags&0x8000) != 0 || len(questions) == 0 {
		return
	}
	var srcIP net.IP
	if udpAddr, ok := remote.(*net.UDPAddr); ok {
		srcIP = udpAddr.IP.To4()
	}

	s.mu.Lock()
	hostname := s.hostname
	cfg := s.cfg
	s.mu.Unlock()

	ifaces, _ := s.refreshMemberships()
	targetIface, lanIPs, ok := selectLANQueryResponseForPacket(ifaces, inIfindex, srcIP)
	if !ok || len(lanIPs) == 0 {
		return
	}

	answers, additionals := buildMDNSQueryResponse(hostname, cfg, lanIPs, questions, mdnsDefaultTTL)
	if len(answers) == 0 {
		return
	}

	wantUnicast := false
	for _, q := range questions {
		if q.Unicast {
			wantUnicast = true
			break
		}
	}

	raw := encodeMDNSResponse(txID, answers, additionals)
	if len(raw) == 0 {
		return
	}
	if wantUnicast && remote != nil {
		s.writeMu.Lock()
		_, _ = s.conn.WriteTo(raw, remote)
		s.writeMu.Unlock()
		return
	}
	writeMulticastOnLANInterface(&s.writeMu, s.conn, s.mcast, targetIface.Index, lanIPs[0], raw)
}

func (s *mdnsServer) announceAll(ttl uint32) {
	ifaces, _ := s.refreshMemberships()
	s.announceOnInterfaces(ifaces, ttl)
}

func (s *mdnsServer) announceOnInterfaces(ifaces []lanInterface, ttl uint32) {
	s.mu.Lock()
	hostname := s.hostname
	cfg := s.cfg
	conn := s.conn
	mcast := s.mcast
	s.mu.Unlock()

	if conn == nil || mcast == nil || len(ifaces) == 0 {
		return
	}
	svcs := activeMDNSServices(hostname, cfg)
	hostFQDN := hostname + ".local"

	// Announce out of each active L3 LAN interface (physical NIC, bond, NAS/VM bridge, or VLAN)
	// advertising ONLY that specific interface's IPv4(s), ensuring every subnet resolves the NAS
	// to its own reachable subnet IP with zero cross-subnet or Docker bridge leakage.
	for _, iface := range ifaces {
		if !iface.Multicast {
			continue
		}
		ips := iface.nonDocOrFallbackIPv4s()
		if len(ips) == 0 {
			continue
		}
		aClass := dnsClassINFlush
		if len(ips) > 1 {
			aClass = dnsClassIN
		}
		var answers []mdnsRecord
		for _, ip := range ips {
			answers = append(answers, mdnsRecord{
				Name:  hostFQDN,
				Type:  dnsTypeA,
				Class: aClass,
				TTL:   ttl,
				IPv4:  ip,
			})
		}
		for _, svc := range svcs {
			answers = append(answers,
				mdnsRecord{Name: "_services._dns-sd._udp.local", Type: dnsTypePTR, Class: dnsClassIN, TTL: ttl, TargetName: svc.ServiceType},
				mdnsRecord{Name: svc.ServiceType, Type: dnsTypePTR, Class: dnsClassIN, TTL: ttl, TargetName: svc.Instance},
				mdnsRecord{Name: svc.Instance, Type: dnsTypeSRV, Class: dnsClassINFlush, TTL: ttl, Port: uint16(svc.Port), TargetName: hostFQDN},
				mdnsRecord{Name: svc.Instance, Type: dnsTypeTXT, Class: dnsClassINFlush, TTL: ttl, TXTs: svc.TXTs},
			)
		}
		pkt := encodeMDNSResponse(0, answers, nil)
		if len(pkt) > 0 {
			writeMulticastOnLANInterface(&s.writeMu, conn, mcast, iface.Index, ips[0], pkt)
		}
	}
}

func activeMDNSServices(hostname string, cfg mdnsServiceConfig) []mdnsServiceEntry {
	var out []mdnsServiceEntry
	if cfg.SMBEnabled {
		out = append(out, mdnsServiceEntry{
			ServiceType: "_smb._tcp.local",
			Instance:    hostname + "._smb._tcp.local",
			Port:        445,
			TXTs:        []string{""},
		})
	}
	if cfg.FTPEnabled {
		port := cfg.FTPPort
		if port <= 0 {
			port = 21
		}
		out = append(out, mdnsServiceEntry{
			ServiceType: "_ftp._tcp.local",
			Instance:    hostname + "._ftp._tcp.local",
			Port:        port,
			TXTs:        []string{"path=/"},
		})
	}
	if cfg.SFTPEnabled {
		port := cfg.SFTPPort
		if port <= 0 {
			port = 22
		}
		out = append(out, mdnsServiceEntry{
			ServiceType: "_sftp-ssh._tcp.local",
			Instance:    hostname + "._sftp-ssh._tcp.local",
			Port:        port,
			TXTs:        []string{"path=/"},
		})
	}
	if cfg.NFSEnabled {
		out = append(out, mdnsServiceEntry{
			ServiceType: "_nfs._tcp.local",
			Instance:    hostname + "._nfs._tcp.local",
			Port:        2049,
			TXTs:        []string{"path=/export"},
		})
	}
	if cfg.anyEnabled() {
		out = append(out, mdnsServiceEntry{
			ServiceType: "_device-info._tcp.local",
			Instance:    hostname + "._device-info._tcp.local",
			Port:        0,
			TXTs:        []string{"model=PUQ-NAS"},
		})
	}
	return out
}

func buildMDNSQueryResponse(
	hostname string,
	cfg mdnsServiceConfig,
	ips []net.IP,
	questions []mdnsQuestion,
	ttl uint32,
) (answers []mdnsRecord, additionals []mdnsRecord) {
	hostFQDN := hostname + ".local"
	svcs := activeMDNSServices(hostname, cfg)

	ansSeen := make(map[string]bool)
	addSeen := make(map[string]bool)
	pushAns := func(r mdnsRecord) {
		k := fmt.Sprintf("%s|%d|%s|%d|%s", strings.ToLower(r.Name), r.Type, r.TargetName, r.Port, r.IPv4.String())
		if !ansSeen[k] {
			ansSeen[k] = true
			answers = append(answers, r)
		}
	}
	pushAdd := func(r mdnsRecord) {
		k := fmt.Sprintf("%s|%d|%s|%d|%s", strings.ToLower(r.Name), r.Type, r.TargetName, r.Port, r.IPv4.String())
		if !ansSeen[k] && !addSeen[k] {
			addSeen[k] = true
			additionals = append(additionals, r)
		}
	}
	// When an interface holds a single IPv4 for the querying subnet, use Cache-Flush (0x8001) so
	// clients immediately replace any stale entry. When multiple IPv4 aliases share the same RRset,
	// emit standard IN (0x0001) so stub resolvers retain all aliases without flushing the first IP.
	aClass := dnsClassINFlush
	if len(ips) > 1 {
		aClass = dnsClassIN
	}
	addHostIPs := func(asAnswer bool) {
		for _, ip := range ips {
			rec := mdnsRecord{Name: hostFQDN, Type: dnsTypeA, Class: aClass, TTL: ttl, IPv4: ip}
			if asAnswer {
				pushAns(rec)
			} else {
				pushAdd(rec)
			}
		}
	}

	for _, q := range questions {
		qName := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(q.Name)), ".")
		switch {
		case qName == strings.ToLower(hostFQDN) && (q.QType == dnsTypeA || q.QType == dnsTypeANY):
			addHostIPs(true)

		case qName == "_services._dns-sd._udp.local" && (q.QType == dnsTypePTR || q.QType == dnsTypeANY):
			for _, svc := range svcs {
				pushAns(mdnsRecord{Name: "_services._dns-sd._udp.local", Type: dnsTypePTR, Class: dnsClassIN, TTL: ttl, TargetName: svc.ServiceType})
			}

		default:
			for _, svc := range svcs {
				if qName == strings.ToLower(svc.ServiceType) && (q.QType == dnsTypePTR || q.QType == dnsTypeANY) {
					pushAns(mdnsRecord{Name: svc.ServiceType, Type: dnsTypePTR, Class: dnsClassIN, TTL: ttl, TargetName: svc.Instance})
					pushAdd(mdnsRecord{Name: svc.Instance, Type: dnsTypeSRV, Class: dnsClassINFlush, TTL: ttl, Port: uint16(svc.Port), TargetName: hostFQDN})
					pushAdd(mdnsRecord{Name: svc.Instance, Type: dnsTypeTXT, Class: dnsClassINFlush, TTL: ttl, TXTs: svc.TXTs})
					addHostIPs(false)
				} else if qName == strings.ToLower(svc.Instance) {
					if q.QType == dnsTypeSRV || q.QType == dnsTypeANY {
						pushAns(mdnsRecord{Name: svc.Instance, Type: dnsTypeSRV, Class: dnsClassINFlush, TTL: ttl, Port: uint16(svc.Port), TargetName: hostFQDN})
						addHostIPs(false)
					}
					if q.QType == dnsTypeTXT || q.QType == dnsTypeANY {
						pushAns(mdnsRecord{Name: svc.Instance, Type: dnsTypeTXT, Class: dnsClassINFlush, TTL: ttl, TXTs: svc.TXTs})
					}
				}
			}
		}
	}
	return answers, additionals
}

func sanitizeMDNSHostname(hostname string) string {
	h := strings.TrimSpace(hostname)
	h = strings.TrimSuffix(h, ".local")
	h = strings.Trim(h, ".")
	if h == "" {
		return "puq-nas"
	}
	return h
}

// isInternalVirtualInterface reports whether an interface is an isolated Docker/CNI container
// bridge, container veth/tap endpoint, or tunnel device that must never participate in LAN
// discovery. NAS and KVM virtualization bridges (br0, br1, br-lan, br-vm, virbr0), bonds,
// VLANs, and physical NICs return false.
func isInternalVirtualInterface(name, sysRoot string) bool {
	return system.IsInternalContainerInterface(name, sysRoot)
}

func isRFC5737DocIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	// 192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24
	return (v4[0] == 192 && v4[1] == 0 && v4[2] == 2) ||
		(v4[0] == 198 && v4[1] == 51 && v4[2] == 100) ||
		(v4[0] == 203 && v4[1] == 0 && v4[2] == 113)
}

// collectActiveL3LANInterfaces enumerates all UP, non-loopback, top-level L3 host LAN interfaces
// (standalone physical NICs, link-aggregation bonds, NAS/KVM bridges, and 802.1Q VLANs) sorted by
// kernel interface index, excluding Docker/container networks and enslaved L2 member ports.
func collectActiveL3LANInterfaces(sysRoot string) []lanInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	slices.SortFunc(ifaces, func(a, b net.Interface) int {
		return a.Index - b.Index
	})

	var out []lanInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if system.IsInternalContainerInterface(iface.Name, sysRoot) {
			continue
		}
		if system.IsEnslavedInterface(iface.Name, sysRoot) {
			continue
		}
		rawAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var addrs []lanIPv4Addr
		seen := make(map[string]bool)
		for _, raw := range rawAddrs {
			ipNet, ok := raw.(*net.IPNet)
			if !ok || ipNet == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			key := v4.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			normNet := &net.IPNet{
				IP:   v4.Mask(ipNet.Mask),
				Mask: ipNet.Mask,
			}
			addrs = append(addrs, lanIPv4Addr{
				IP:      v4,
				IPNet:   normNet,
				IsDocIP: isRFC5737DocIPv4(v4),
			})
		}
		if len(addrs) == 0 {
			continue
		}
		out = append(out, lanInterface{
			Index:     iface.Index,
			Name:      iface.Name,
			Multicast: iface.Flags&net.FlagMulticast != 0,
			Addrs:     addrs,
		})
	}
	return out
}

// selectLANQueryResponseForPacket resolves which active L3 LAN interface and IPv4 address(es) must
// answer an incoming mDNS or WS-Discovery packet received on inIfindex from srcIP.
//   - Packets arriving on an active L3 LAN interface (physical NIC, bond, NAS/VM bridge, or VLAN)
//     are answered strictly with that receiving interface's IPv4(s) (preferring srcIP's subnet).
//   - Packets arriving on non-LAN interfaces (such as docker0, br-<12hex>, or enslaved ports) are
//     rejected (ok=false) so isolated container networks never receive host discovery replies and
//     never cross-contaminate LAN subnets.
func selectLANQueryResponseForPacket(ifaces []lanInterface, inIfindex int, srcIP net.IP) (lanInterface, []net.IP, bool) {
	if len(ifaces) == 0 {
		return lanInterface{}, nil, false
	}

	if inIfindex > 0 {
		for _, iface := range ifaces {
			if iface.Index == inIfindex {
				ips := iface.selectIPv4sForPeer(srcIP)
				return iface, ips, len(ips) > 0
			}
		}
		// Allow local host diagnostics querying via loopback (127.0.0.1); drop packets from
		// non-LAN interfaces (e.g. docker0 / br-<12hex> / enslaved L2 member ports).
		if srcIP == nil || !srcIP.IsLoopback() {
			return lanInterface{}, nil, false
		}
	}

	if v4 := srcIP.To4(); v4 != nil && !v4.IsUnspecified() && !v4.IsLoopback() {
		for _, iface := range ifaces {
			for _, a := range iface.Addrs {
				if a.IPNet != nil && a.IPNet.Contains(v4) {
					ips := iface.selectIPv4sForPeer(v4)
					return iface, ips, len(ips) > 0
				}
			}
		}
	}

	for _, iface := range ifaces {
		for _, a := range iface.Addrs {
			if !a.IsDocIP {
				ips := iface.nonDocOrFallbackIPv4s()
				return iface, ips, len(ips) > 0
			}
		}
	}
	ips := ifaces[0].nonDocOrFallbackIPv4s()
	return ifaces[0], ips, len(ips) > 0
}

func parseMDNSQueryPacket(pkt []byte) (txID, flags uint16, questions []mdnsQuestion, err error) {
	if len(pkt) < 12 {
		return 0, 0, nil, errors.New("short mDNS packet")
	}
	txID = binary.BigEndian.Uint16(pkt[0:2])
	flags = binary.BigEndian.Uint16(pkt[2:4])
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	off := 12
	for i := 0; i < qdCount; i++ {
		name, nextOff, nErr := decodeDNSName(pkt, off)
		if nErr != nil || nextOff+4 > len(pkt) {
			return 0, 0, nil, errors.New("malformed mDNS question")
		}
		qType := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
		rawClass := binary.BigEndian.Uint16(pkt[nextOff+2 : nextOff+4])
		questions = append(questions, mdnsQuestion{
			Name:    name,
			QType:   qType,
			QClass:  rawClass & 0x7fff,
			Unicast: (rawClass & dnsQuestionUnicast) != 0,
		})
		off = nextOff + 4
	}
	return txID, flags, questions, nil
}

func decodeDNSName(pkt []byte, off int) (string, int, error) {
	var labels []string
	cur := off
	jumped := false
	endOff := off
	for steps := 0; steps < 64; steps++ {
		if cur >= len(pkt) {
			return "", 0, errors.New("truncated DNS name")
		}
		l := int(pkt[cur])
		if l == 0 {
			if !jumped {
				endOff = cur + 1
			}
			return strings.Join(labels, "."), endOff, nil
		}
		if l&0xc0 == 0xc0 {
			if cur+1 >= len(pkt) {
				return "", 0, errors.New("truncated DNS pointer")
			}
			ptr := int(l&0x3f)<<8 | int(pkt[cur+1])
			if !jumped {
				endOff = cur + 2
				jumped = true
			}
			cur = ptr
			continue
		}
		cur++
		if cur+l > len(pkt) {
			return "", 0, errors.New("truncated DNS label")
		}
		labels = append(labels, string(pkt[cur:cur+l]))
		cur += l
	}
	return "", 0, errors.New("DNS name pointer loop")
}

func encodeDNSName(name string) []byte {
	name = strings.Trim(strings.TrimSpace(name), ".")
	if name == "" {
		return []byte{0}
	}
	parts := strings.Split(name, ".")
	out := make([]byte, 0, len(name)+2)
	for _, p := range parts {
		if len(p) > 63 {
			p = p[:63]
		}
		out = append(out, byte(len(p)))
		out = append(out, p...)
	}
	out = append(out, 0)
	return out
}

func encodeMDNSResponse(txID uint16, answers, additionals []mdnsRecord) []byte {
	var buf []byte
	hdr := make([]byte, 12)
	binary.BigEndian.PutUint16(hdr[0:2], txID)
	binary.BigEndian.PutUint16(hdr[2:4], 0x8400) // QR=1, AA=1
	binary.BigEndian.PutUint16(hdr[6:8], uint16(len(answers)))
	binary.BigEndian.PutUint16(hdr[10:12], uint16(len(additionals)))
	buf = append(buf, hdr...)

	appendRec := func(r mdnsRecord) {
		buf = append(buf, encodeDNSName(r.Name)...)
		var rd []byte
		switch r.Type {
		case dnsTypeA:
			if ip4 := r.IPv4.To4(); ip4 != nil {
				rd = append(rd, ip4...)
			}
		case dnsTypePTR:
			rd = encodeDNSName(r.TargetName)
		case dnsTypeSRV:
			meta := make([]byte, 6)
			binary.BigEndian.PutUint16(meta[4:6], r.Port)
			rd = append(rd, meta...)
			rd = append(rd, encodeDNSName(r.TargetName)...)
		case dnsTypeTXT:
			txts := r.TXTs
			if len(txts) == 0 {
				txts = []string{""}
			}
			for _, t := range txts {
				if len(t) > 255 {
					t = t[:255]
				}
				rd = append(rd, byte(len(t)))
				rd = append(rd, t...)
			}
		default:
			rd = r.RData
		}
		tail := make([]byte, 10)
		binary.BigEndian.PutUint16(tail[0:2], r.Type)
		binary.BigEndian.PutUint16(tail[2:4], r.Class)
		binary.BigEndian.PutUint32(tail[4:8], r.TTL)
		binary.BigEndian.PutUint16(tail[8:10], uint16(len(rd)))
		buf = append(buf, tail...)
		buf = append(buf, rd...)
	}

	for _, r := range answers {
		appendRec(r)
	}
	for _, r := range additionals {
		appendRec(r)
	}
	return buf
}
