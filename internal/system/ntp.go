// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	ntpEpochOffset = 2208988800 // seconds between 1900-01-01 and 1970-01-01
	ntpPacketLen   = 48
)

func encodeNTPTimestamp(t time.Time, buf []byte) {
	u := t.UTC()
	sec := uint64(u.Unix()) + ntpEpochOffset
	frac := (uint64(u.Nanosecond()) << 32) / 1_000_000_000
	binary.BigEndian.PutUint32(buf[0:4], uint32(sec))
	binary.BigEndian.PutUint32(buf[4:8], uint32(frac))
}

func decodeNTPTimestamp(buf []byte) (time.Time, bool) {
	sec := binary.BigEndian.Uint32(buf[0:4])
	frac := binary.BigEndian.Uint32(buf[4:8])
	if sec == 0 && frac == 0 {
		return time.Time{}, false
	}
	unixSec := int64(sec) - ntpEpochOffset
	nsec := (int64(frac) * 1_000_000_000) >> 32
	return time.Unix(unixSec, nsec).UTC(), true
}

func normalizeNTPAddress(server string) (string, error) {
	s := strings.TrimSpace(server)
	if s == "" {
		return "", errors.New("NTP server address is empty")
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s, nil
	}
	return net.JoinHostPort(strings.Trim(s, "[]"), "123"), nil
}

// QueryNTP queries an RFC 5905 NTP/SNTP server over UDP and returns the remote UTC time and clock offset (remote - local).
func QueryNTP(server string, timeout time.Duration) (time.Time, time.Duration, error) {
	addr, err := normalizeNTPAddress(server)
	if err != nil {
		return time.Time{}, 0, err
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}

	conn, err := net.DialTimeout("udp", addr, timeout)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("dial NTP %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return time.Time{}, 0, err
	}

	req := make([]byte, ntpPacketLen)
	req[0] = 0x23 // LI=0, VN=4, Mode=3 (Client)
	t1 := time.Now().UTC()
	encodeNTPTimestamp(t1, req[40:48])

	if _, err := conn.Write(req); err != nil {
		return time.Time{}, 0, fmt.Errorf("send NTP request to %s: %w", addr, err)
	}

	resp := make([]byte, 128)
	n, err := conn.Read(resp)
	t4 := time.Now().UTC()
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("read NTP response from %s: %w", addr, err)
	}
	if n < ntpPacketLen {
		return time.Time{}, 0, fmt.Errorf("short NTP response from %s (%d bytes)", addr, n)
	}
	if li := (resp[0] >> 6) & 0x03; li == 3 {
		return time.Time{}, 0, fmt.Errorf("NTP server %s reports clock unsynchronized", addr)
	}

	t3, ok3 := decodeNTPTimestamp(resp[40:48])
	if !ok3 {
		return time.Time{}, 0, fmt.Errorf("NTP server %s returned zero transmit timestamp", addr)
	}
	t2, ok2 := decodeNTPTimestamp(resp[32:40])
	var offset time.Duration
	if ok2 {
		offset = (t2.Sub(t1) + t3.Sub(t4)) / 2
	} else {
		offset = t3.Sub(t4)
	}
	return t4.Add(offset).UTC(), offset, nil
}

// SetSystemClock updates the Linux kernel system clock (and best-effort hardware RTC).
func SetSystemClock(t time.Time) error {
	u := t.UTC()
	tv := syscall.Timeval{
		Sec:  u.Unix(),
		Usec: int64(u.Nanosecond() / 1000),
	}
	if err := syscall.Settimeofday(&tv); err != nil {
		if out, cmdErr := exec.Command("date", "-u", "-s", fmt.Sprintf("@%d", u.Unix())).CombinedOutput(); cmdErr != nil {
			return fmt.Errorf("set system clock failed (%v): %s (%w)", err, strings.TrimSpace(string(out)), cmdErr)
		}
	}
	if hwclockPath, err := exec.LookPath("hwclock"); err == nil {
		_ = exec.Command(hwclockPath, "--systohc", "--utc").Run()
	}
	return nil
}

// NTPServer provides an RFC 5905 UDP NTP server so LAN/HA devices can sync with this PUQ-NAS.
type NTPServer struct {
	mu      sync.Mutex
	conn    net.PacketConn
	running bool
	addr    string
}

// Start binds the UDP NTP listener (defaulting to ":123") and starts serving time queries.
func (s *NTPServer) Start(bindAddr string) error {
	if strings.TrimSpace(bindAddr) == "" {
		bindAddr = ":123"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running && s.conn != nil {
		return nil
	}
	pc, err := net.ListenPacket("udp", bindAddr)
	if err != nil {
		return fmt.Errorf("listen NTP UDP %s: %w", bindAddr, err)
	}
	s.conn = pc
	s.addr = pc.LocalAddr().String()
	s.running = true
	go s.serveLoop(pc)
	return nil
}

// Stop shuts down the UDP NTP listener.
func (s *NTPServer) Stop() {
	s.mu.Lock()
	pc := s.conn
	s.conn = nil
	s.running = false
	s.addr = ""
	s.mu.Unlock()
	if pc != nil {
		_ = pc.Close()
	}
}

// Running reports whether the built-in NTP server is currently active.
func (s *NTPServer) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Addr returns the bound UDP listen address, if running.
func (s *NTPServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

func (s *NTPServer) serveLoop(pc net.PacketConn) {
	buf := make([]byte, 512)
	for {
		n, peer, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if n < ntpPacketLen {
			continue
		}
		rxTime := time.Now().UTC()
		reqVer := (buf[0] >> 3) & 0x07
		if reqVer < 3 || reqVer > 4 {
			reqVer = 4
		}

		var resp [ntpPacketLen]byte
		resp[0] = (reqVer << 3) | 4 // LI=0, VN=reqVer, Mode=4 (Server)
		resp[1] = 2                 // Stratum 2 (synchronized secondary reference)
		resp[2] = buf[2]
		if resp[2] < 4 || resp[2] > 12 {
			resp[2] = 6
		}
		resp[3] = 0xec // Precision ~ -20 (~1 us)
		// Reference ID: "PUQ "
		copy(resp[12:16], []byte("PUQ "))
		encodeNTPTimestamp(rxTime.Add(-time.Second), resp[16:24])
		// Origin timestamp = client Transmit timestamp
		copy(resp[24:32], buf[40:48])
		encodeNTPTimestamp(rxTime, resp[32:40])
		encodeNTPTimestamp(time.Now().UTC(), resp[40:48])

		_, _ = pc.WriteTo(resp[:], peer)
	}
}
