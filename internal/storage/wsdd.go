// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	wsddMulticastAddr = "239.255.255.250:3702"
	wsddHTTPPort      = 5357
)

// wsddServer implements a pure-Go WS-Discovery (WSD) responder across all active L3 LAN
// interfaces (physical NICs, bonds, NAS/KVM bridges, and VLANs) while isolating Docker networks.
type wsddServer struct {
	mu            sync.Mutex
	writeMu       sync.Mutex
	hostname      string
	workgroup     string
	urnUUID       string
	cancel        context.CancelFunc
	udpConn       *net.UDPConn
	mcast         *net.UDPAddr
	joinedMembers map[string]bool
	httpSrv       *http.Server
	wg            sync.WaitGroup
}

func startWSDDServer(hostname, workgroup string) (*wsddServer, error) {
	if strings.TrimSpace(hostname) == "" {
		hostname = "puq-nas"
	}
	if strings.TrimSpace(workgroup) == "" {
		workgroup = "WORKGROUP"
	}
	addr, err := net.ResolveUDPAddr("udp4", wsddMulticastAddr)
	if err != nil {
		return nil, err
	}

	joinedInit := make(map[string]bool)
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) {
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
				const soReusePort = 15
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)

				for _, iface := range collectActiveL3LANInterfaces("/sys") {
					if !iface.Multicast {
						continue
					}
					ip := iface.primaryIPv4()
					if ip == nil {
						continue
					}
					if joinIPv4MulticastIfindex(int(fd), addr.IP, ip, iface.Index) == nil {
						joinedInit[membershipKey(iface.Index, ip)] = true
					}
				}
			})
		},
	}
	pc, err := lc.ListenPacket(context.Background(), "udp4", ":3702")
	var conn *net.UDPConn
	if err == nil {
		conn, _ = pc.(*net.UDPConn)
	}
	if conn == nil {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 3702})
		if err != nil {
			return nil, fmt.Errorf("listen wsdd udp: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv := &wsddServer{
		hostname:      hostname,
		workgroup:     workgroup,
		urnUUID:       deriveHostURNUUID(hostname),
		cancel:        cancel,
		udpConn:       conn,
		mcast:         addr,
		joinedMembers: joinedInit,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.handleWSDHTTP)
	httpLn, httpErr := net.Listen("tcp4", fmt.Sprintf(":%d", wsddHTTPPort))
	if httpErr == nil {
		srv.httpSrv = &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		srv.wg.Add(1)
		go func() {
			defer srv.wg.Done()
			if err := srv.httpSrv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				_ = err
			}
		}()
	}

	srv.wg.Add(2)
	go srv.serveUDP(ctx)
	go srv.topologyWatchLoop(ctx)
	srv.announceHelloAll()
	return srv, nil
}

func (s *wsddServer) refreshMemberships() (all []lanInterface, newlyJoined []lanInterface) {
	all = collectActiveL3LANInterfaces("/sys")
	if s.udpConn == nil || s.mcast == nil {
		return all, nil
	}
	rawConn, err := s.udpConn.SyscallConn()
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

func (s *wsddServer) topologyWatchLoop(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(lanTopologyPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, added := s.refreshMemberships()
			if len(added) > 0 {
				s.announceHelloOnInterfaces(added)
			}
		}
	}
}

func (s *wsddServer) updateIdentity(hostname, workgroup string) {
	s.mu.Lock()
	if strings.TrimSpace(hostname) != "" {
		s.hostname = hostname
		s.urnUUID = deriveHostURNUUID(hostname)
	}
	if strings.TrimSpace(workgroup) != "" {
		s.workgroup = workgroup
	}
	s.mu.Unlock()
	s.announceHelloAll()
}

func (s *wsddServer) stop() {
	s.sendMulticast(s.buildByeXML())
	s.cancel()
	if s.udpConn != nil {
		_ = s.udpConn.Close()
	}
	if s.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.httpSrv.Shutdown(ctx)
		cancel()
	}
	s.wg.Wait()
}

func (s *wsddServer) serveUDP(ctx context.Context) {
	defer s.wg.Done()
	buf := make([]byte, 16*1024)
	oob := make([]byte, 128)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		_ = s.udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, oobn, _, remote, err := s.udpConn.ReadMsgUDP(buf, oob)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		inIfindex := 0
		if oobn > 0 {
			inIfindex = parseIPv4PktInfoIfindex(oob[:oobn])
		}
		var srcIP net.IP
		if remote != nil {
			srcIP = remote.IP.To4()
		}
		ifaces, _ := s.refreshMemberships()
		_, lanIPs, ok := selectLANQueryResponseForPacket(ifaces, inIfindex, srcIP)
		if !ok || len(lanIPs) == 0 {
			continue
		}
		localIP := lanIPs[0].String()

		payload := string(buf[:n])
		msgID := extractXMLTagValue(payload, "MessageID")
		if msgID == "" {
			continue
		}
		s.mu.Lock()
		urn := s.urnUUID
		s.mu.Unlock()

		if strings.Contains(payload, ":Probe") || strings.Contains(payload, "<Probe") {
			reply := s.buildProbeMatchXML(msgID, localIP)
			s.writeMu.Lock()
			_, _ = s.udpConn.WriteToUDP([]byte(reply), remote)
			s.writeMu.Unlock()
		} else if strings.Contains(payload, ":Resolve") || strings.Contains(payload, "<Resolve") {
			if strings.Contains(payload, urn) {
				reply := s.buildResolveMatchXML(msgID, localIP)
				s.writeMu.Lock()
				_, _ = s.udpConn.WriteToUDP([]byte(reply), remote)
				s.writeMu.Unlock()
			}
		}
	}
}

func (s *wsddServer) announceHelloAll() {
	ifaces, _ := s.refreshMemberships()
	s.announceHelloOnInterfaces(ifaces)
}

func (s *wsddServer) announceHelloOnInterfaces(ifaces []lanInterface) {
	if s.udpConn == nil || s.mcast == nil || len(ifaces) == 0 {
		return
	}
	for _, iface := range ifaces {
		if !iface.Multicast {
			continue
		}
		ip := iface.primaryIPv4()
		if ip == nil {
			continue
		}
		writeMulticastOnLANInterface(&s.writeMu, s.udpConn, s.mcast, iface.Index, ip, []byte(s.buildHelloXMLForIP(ip.String())))
	}
}

func (s *wsddServer) sendMulticast(xmlBody string) {
	if s.udpConn == nil || s.mcast == nil {
		return
	}
	ifaces, _ := s.refreshMemberships()
	for _, iface := range ifaces {
		if !iface.Multicast {
			continue
		}
		ip := iface.primaryIPv4()
		if ip == nil {
			continue
		}
		writeMulticastOnLANInterface(&s.writeMu, s.udpConn, s.mcast, iface.Index, ip, []byte(xmlBody))
	}
}

func (s *wsddServer) handleWSDHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	host := s.hostname
	wg := s.workgroup
	urn := s.urnUUID
	s.mu.Unlock()

	hostEsc := xmlEscape(host)
	wgEsc := xmlEscape(wg)
	body := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:wsx="http://schemas.xmlsoap.org/ws/2004/09/mex"
  xmlns:wsdp="http://schemas.xmlsoap.org/ws/2006/02/devprof"
  xmlns:pub="http://schemas.microsoft.com/windows/pub/2005/07">
  <soap:Header>
    <wsa:Action>http://schemas.xmlsoap.org/ws/2004/09/transfer/GetResponse</wsa:Action>
    <wsa:To>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</wsa:To>
  </soap:Header>
  <soap:Body>
    <wsx:Metadata>
      <wsx:MetadataSection Dialect="http://schemas.xmlsoap.org/ws/2006/02/devprof/ThisDevice">
        <wsdp:ThisDevice>
          <wsdp:FriendlyName>%s</wsdp:FriendlyName>
          <wsdp:FirmwareVersion>PUQ-NAS</wsdp:FirmwareVersion>
          <wsdp:SerialNumber>%s</wsdp:SerialNumber>
        </wsdp:ThisDevice>
      </wsx:MetadataSection>
      <wsx:MetadataSection Dialect="http://schemas.xmlsoap.org/ws/2006/02/devprof/ThisModel">
        <wsdp:ThisModel>
          <wsdp:Manufacturer>PUQ Software</wsdp:Manufacturer>
          <wsdp:ModelName>PUQ-NAS</wsdp:ModelName>
        </wsdp:ThisModel>
      </wsx:MetadataSection>
      <wsx:MetadataSection Dialect="http://schemas.xmlsoap.org/ws/2006/02/devprof/Relationship">
        <wsdp:Relationship Type="http://schemas.xmlsoap.org/ws/2006/02/devprof/host">
          <wsdp:Host>
            <wsa:EndpointReference><wsa:Address>%s</wsa:Address></wsa:EndpointReference>
            <wsdp:Types>pub:Computer</wsdp:Types>
            <pub:Computer>%s/Workgroup:%s</pub:Computer>
          </wsdp:Host>
        </wsdp:Relationship>
      </wsx:MetadataSection>
    </wsx:Metadata>
  </soap:Body>
</soap:Envelope>`, hostEsc, xmlEscape(urn), xmlEscape(urn), hostEsc, wgEsc)

	w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
	_ = r
}

func (s *wsddServer) xaddrs(ip string) string {
	if ip == "" {
		ip = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d/%s", ip, wsddHTTPPort, strings.TrimPrefix(s.urnUUID, "urn:uuid:"))
}

func (s *wsddServer) buildHelloXML() string {
	return s.buildHelloXMLForIP(primaryLocalIPv4())
}

func (s *wsddServer) buildHelloXMLForIP(ip string) string {
	s.mu.Lock()
	urn := s.urnUUID
	s.mu.Unlock()
	msgID := fmt.Sprintf("urn:uuid:%x", time.Now().UnixNano())
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery"
  xmlns:wsdp="http://schemas.xmlsoap.org/ws/2006/02/devprof">
  <soap:Header>
    <wsa:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</wsa:To>
    <wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Hello</wsa:Action>
    <wsa:MessageID>%s</wsa:MessageID>
  </soap:Header>
  <soap:Body>
    <wsd:Hello>
      <wsa:EndpointReference><wsa:Address>%s</wsa:Address></wsa:EndpointReference>
      <wsd:Types>wsdp:Device</wsd:Types>
      <wsd:XAddrs>%s</wsd:XAddrs>
      <wsd:MetadataVersion>1</wsd:MetadataVersion>
    </wsd:Hello>
  </soap:Body>
</soap:Envelope>`, xmlEscape(msgID), xmlEscape(urn), xmlEscape(s.xaddrs(ip)))
}

func (s *wsddServer) buildByeXML() string {
	s.mu.Lock()
	urn := s.urnUUID
	s.mu.Unlock()
	msgID := fmt.Sprintf("urn:uuid:%x", time.Now().UnixNano())
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery">
  <soap:Header>
    <wsa:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</wsa:To>
    <wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Bye</wsa:Action>
    <wsa:MessageID>%s</wsa:MessageID>
  </soap:Header>
  <soap:Body>
    <wsd:Bye><wsa:EndpointReference><wsa:Address>%s</wsa:Address></wsa:EndpointReference></wsd:Bye>
  </soap:Body>
</soap:Envelope>`, xmlEscape(msgID), xmlEscape(urn))
}

func (s *wsddServer) buildProbeMatchXML(relatesTo, localIP string) string {
	s.mu.Lock()
	urn := s.urnUUID
	s.mu.Unlock()
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery"
  xmlns:wsdp="http://schemas.xmlsoap.org/ws/2006/02/devprof">
  <soap:Header>
    <wsa:To>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</wsa:To>
    <wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ProbeMatches</wsa:Action>
    <wsa:RelatesTo>%s</wsa:RelatesTo>
  </soap:Header>
  <soap:Body>
    <wsd:ProbeMatches>
      <wsd:ProbeMatch>
        <wsa:EndpointReference><wsa:Address>%s</wsa:Address></wsa:EndpointReference>
        <wsd:Types>wsdp:Device</wsd:Types>
        <wsd:XAddrs>%s</wsd:XAddrs>
        <wsd:MetadataVersion>1</wsd:MetadataVersion>
      </wsd:ProbeMatch>
    </wsd:ProbeMatches>
  </soap:Body>
</soap:Envelope>`, xmlEscape(relatesTo), xmlEscape(urn), xmlEscape(s.xaddrs(localIP)))
}

func (s *wsddServer) buildResolveMatchXML(relatesTo, localIP string) string {
	s.mu.Lock()
	urn := s.urnUUID
	s.mu.Unlock()
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery"
  xmlns:wsdp="http://schemas.xmlsoap.org/ws/2006/02/devprof">
  <soap:Header>
    <wsa:To>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</wsa:To>
    <wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ResolveMatches</wsa:Action>
    <wsa:RelatesTo>%s</wsa:RelatesTo>
  </soap:Header>
  <soap:Body>
    <wsd:ResolveMatches>
      <wsd:ResolveMatch>
        <wsa:EndpointReference><wsa:Address>%s</wsa:Address></wsa:EndpointReference>
        <wsd:Types>wsdp:Device</wsd:Types>
        <wsd:XAddrs>%s</wsd:XAddrs>
        <wsd:MetadataVersion>1</wsd:MetadataVersion>
      </wsd:ResolveMatch>
    </wsd:ResolveMatches>
  </soap:Body>
</soap:Envelope>`, xmlEscape(relatesTo), xmlEscape(urn), xmlEscape(s.xaddrs(localIP)))
}

func deriveHostURNUUID(hostname string) string {
	sum := sha256.Sum256([]byte("puqnas-wsd:" + hostname))
	return fmt.Sprintf("urn:uuid:%08x-%04x-%04x-%04x-%012x",
		sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func primaryLocalIPv4() string {
	for _, iface := range collectActiveL3LANInterfaces("/sys") {
		for _, a := range iface.Addrs {
			if !a.IsDocIP {
				return a.IP.String()
			}
		}
	}
	if ifaces := collectActiveL3LANInterfaces("/sys"); len(ifaces) > 0 {
		if ip := ifaces[0].primaryIPv4(); ip != nil {
			return ip.String()
		}
	}
	return "127.0.0.1"
}

func extractXMLTagValue(raw, tag string) string {
	dec := xml.NewDecoder(strings.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == tag {
			var val string
			if err := dec.DecodeElement(&val, &se); err == nil {
				return strings.TrimSpace(val)
			}
			return ""
		}
	}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
