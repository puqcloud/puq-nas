// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

func execQGA(ctx context.Context, sockPath, cmd string, args any) (json.RawMessage, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	}

	req := map[string]any{"execute": cmd}
	if args != nil {
		req["arguments"] = args
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("qga EOF")
	}
	var resp struct {
		Return json.RawMessage `json:"return"`
		Error  *struct {
			Class string `json:"class"`
			Desc  string `json:"desc"`
		} `json:"error,omitempty"`
	}
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("qga %s: %s: %s", cmd, resp.Error.Class, resp.Error.Desc)
	}
	return resp.Return, nil
}

// QGAPing checks whether qemu-guest-agent inside the guest responds.
func QGAPing(ctx context.Context, sockPath string) bool {
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-ping", nil)
	return err == nil
}

// QGAGetIPs returns non-loopback IPv4/IPv6 addresses reported by qemu-guest-agent.
func QGAGetIPs(ctx context.Context, sockPath string) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := execQGA(cctx, sockPath, "guest-network-get-interfaces", nil)
	if err != nil {
		return nil, err
	}
	var ifaces []struct {
		Name        string `json:"name"`
		IPAddresses []struct {
			IPAddress     string `json:"ip-address"`
			IPAddressType string `json:"ip-address-type"`
		} `json:"ip-addresses"`
	}
	if err := json.Unmarshal(raw, &ifaces); err != nil {
		return nil, err
	}
	var ips []string
	for _, iface := range ifaces {
		if iface.Name == "lo" || strings.HasPrefix(iface.Name, "Loopback") {
			continue
		}
		for _, ip := range iface.IPAddresses {
			addr := strings.TrimSpace(ip.IPAddress)
			if addr == "" || addr == "127.0.0.1" || addr == "::1" || strings.HasPrefix(addr, "fe80:") {
				continue
			}
			ips = append(ips, addr)
		}
	}
	return ips, nil
}

// QGAFSFreeze freezes guest filesystems before taking a snapshot/backup.
func QGAFSFreeze(ctx context.Context, sockPath string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-fsfreeze-freeze", nil)
	return err
}

// QGAFSThaw unfreezes guest filesystems after taking a snapshot/backup.
func QGAFSThaw(ctx context.Context, sockPath string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-fsfreeze-thaw", nil)
	return err
}

// QGAShutdown requests a clean OS shutdown via qemu-guest-agent.
func QGAShutdown(ctx context.Context, sockPath, mode string) error {
	if mode == "" {
		mode = "powerdown"
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-shutdown", map[string]any{"mode": mode})
	return err
}

// QGAFSTrim triggers fstrim inside the guest OS.
func QGAFSTrim(ctx context.Context, sockPath string) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-fstrim", nil)
	return err
}
