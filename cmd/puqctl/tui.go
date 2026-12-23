// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type termios struct {
	Iflag  uint32
	Oflag  uint32
	Cflag  uint32
	Lflag  uint32
	Line   uint8
	Cc     [32]uint8
	Ispeed uint32
	Ospeed uint32
}

const (
	ioctlTCGETS = 0x5401
	ioctlTCSETS = 0x5402
)

type tuiState struct {
	tab      int
	selected int
	status   string
	state    map[string]any
	tel      map[string]any
	services []map[string]any
	ifaces   []map[string]any
	pools    []map[string]any
	volumes  []map[string]any
	jobs     []map[string]any
	logs     []map[string]any
}

func cmdTUI(c *apiClient, opts globalOptions, args []string, stdout, stderr io.Writer) error {
	once := hasFlag(args, "--once") || hasFlag(args, "--dump")
	st := &tuiState{tab: 0}
	st.refresh(c)

	if once {
		fmt.Fprint(stdout, renderTUIScreen(st, false))
		return nil
	}

	fd := int(os.Stdin.Fd())
	var orig termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCGETS, uintptr(unsafe.Pointer(&orig))); errno != 0 {
		return fmt.Errorf("tui requires an interactive terminal (use --once for snapshot): %v", errno)
	}
	raw := orig
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.IEXTEN
	raw.Iflag &^= syscall.IXON | syscall.ICRNL
	raw.Cc[syscall.VMIN] = 0
	raw.Cc[syscall.VTIME] = 1
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCSETS, uintptr(unsafe.Pointer(&raw)))
	restore := func() {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCSETS, uintptr(unsafe.Pointer(&orig)))
		fmt.Fprint(stdout, "\033[?25h\033[2J\033[H")
	}
	defer restore()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	fmt.Fprint(stdout, "\033[?25l")
	lastRefresh := time.Now()
	buf := make([]byte, 8)
	for {
		select {
		case <-sigCh:
			return nil
		default:
		}
		if time.Since(lastRefresh) >= 3*time.Second {
			st.refresh(c)
			lastRefresh = time.Now()
		}
		fmt.Fprint(stdout, "\033[H\033[2J"+renderTUIScreen(st, !opts.NoColor))

		n, _ := os.Stdin.Read(buf)
		if n == 0 {
			continue
		}
		b := buf[:n]
		switch {
		case b[0] == 'q' || b[0] == 'Q' || b[0] == 3:
			return nil
		case b[0] >= '1' && b[0] <= '5':
			st.tab = int(b[0] - '1')
			st.selected = 0
			st.status = ""
		case b[0] == '\t':
			st.tab = (st.tab + 1) % 5
			st.selected = 0
		case b[0] == 'r' || b[0] == 'R':
			if st.tab == 2 && st.selected < len(st.services) {
				id := strVal(st.services[st.selected]["id"])
				if err := c.doJSON(context.Background(), "POST", "/api/v1/services/"+url.PathEscape(id)+"/restart", map[string]any{}, nil); err != nil {
					st.status = "Restart failed: " + err.Error()
				} else {
					st.status = "Restarted service " + id
				}
			}
			st.refresh(c)
		case b[0] == 'd' || b[0] == 'D':
			if st.tab == 1 && st.selected < len(st.ifaces) {
				iface := strVal(st.ifaces[st.selected]["name"])
				var netCfg map[string]any
				if err := c.doJSON(context.Background(), "GET", "/api/v1/system/network", nil, &netCfg); err == nil {
					if list, ok := netCfg["interfaces"].([]any); ok {
						for _, item := range list {
							if m, ok := item.(map[string]any); ok && strVal(m["name"]) == iface {
								m["ipv4_mode"] = "dhcp"
							}
						}
					}
					if err := c.doJSON(context.Background(), "PUT", "/api/v1/system/network", netCfg, nil); err != nil {
						st.status = "DHCP reset failed: " + err.Error()
					} else {
						_ = c.doJSON(context.Background(), "POST", "/api/v1/system/network/confirm", map[string]any{}, nil)
						st.status = "Reset " + iface + " to DHCP & confirmed"
					}
				}
				st.refresh(c)
			}
		case bytes.Equal(b, []byte{27, '[', 'A'}) || b[0] == 'k':
			if st.selected > 0 {
				st.selected--
			}
		case bytes.Equal(b, []byte{27, '[', 'B'}) || b[0] == 'j':
			st.selected++
		}
		_ = stderr
	}
}

func (st *tuiState) refresh(c *apiClient) {
	ctx := context.Background()
	_ = c.doJSON(ctx, "GET", "/api/v1/system/state", nil, &st.state)
	_ = c.doJSON(ctx, "GET", "/api/v1/system/telemetry", nil, &st.tel)

	var svcResp struct {
		Services []map[string]any `json:"services"`
	}
	if c.doJSON(ctx, "GET", "/api/v1/services", nil, &svcResp) == nil {
		st.services = svcResp.Services
	}
	var netResp struct {
		Interfaces []map[string]any `json:"interfaces"`
	}
	if c.doJSON(ctx, "GET", "/api/v1/system/network", nil, &netResp) == nil {
		st.ifaces = netResp.Interfaces
	}
	var storResp struct {
		Pools   []map[string]any `json:"pools"`
		Volumes []map[string]any `json:"volumes"`
	}
	if c.doJSON(ctx, "GET", "/api/v1/storage/overview", nil, &storResp) == nil {
		st.pools = storResp.Pools
		st.volumes = storResp.Volumes
	}
	var jobResp struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if c.doJSON(ctx, "GET", "/api/v1/jobs", nil, &jobResp) == nil {
		st.jobs = jobResp.Jobs
	}
	var logResp struct {
		Entries []map[string]any `json:"entries"`
	}
	if c.doJSON(ctx, "GET", "/api/v1/logs/entries?limit=15", nil, &logResp) == nil {
		st.logs = logResp.Entries
	}
}

func renderTUIScreen(st *tuiState, color bool) string {
	var b strings.Builder
	tabs := []string{"1:Overview", "2:Network", "3:Services", "4:Storage & Jobs", "5:Logs"}
	b.WriteString("PUQ-NAS Console TUI (PUQ Software)\n")
	for i, t := range tabs {
		if i == st.tab {
			if color {
				b.WriteString("\033[1;36m[" + t + "]\033[0m ")
			} else {
				b.WriteString("[" + t + "] ")
			}
		} else {
			b.WriteString(" " + t + "  ")
		}
	}
	b.WriteString("\n" + strings.Repeat("-", 78) + "\n")

	switch st.tab {
	case 0:
		fmt.Fprintf(&b, "Hostname: %s | OS: %s | Active Slot: %s | Pending: %s\n",
			nonEmpty(strVal(st.state["hostname"]), "-"),
			nonEmpty(strVal(st.state["os_version"]), "-"),
			nonEmpty(strVal(st.state["active_slot"]), "-"),
			nonEmpty(strVal(st.state["pending_slot"]), "none"))
		fmt.Fprintf(&b, "CPU: %.1f%% | RAM: %s / %s | Services: %d | Pools: %d | Volumes: %d\n",
			floatVal(st.tel["cpu_percent"]),
			formatBytes(uint64(floatVal(st.tel["mem_used_bytes"]))),
			formatBytes(uint64(floatVal(st.tel["mem_total_bytes"]))),
			len(st.services), len(st.pools), len(st.volumes))
	case 1:
		b.WriteString("Network Interfaces (press 'd' to reset selected interface to DHCP & confirm):\n")
		for i, ifc := range st.ifaces {
			cur := " "
			if i == st.selected {
				cur = ">"
			}
			fmt.Fprintf(&b, "%s %-10s %-8s %-6s %s\n", cur, strVal(ifc["name"]), strVal(ifc["state"]), strVal(ifc["ipv4_mode"]), nonEmpty(strVal(ifc["ipv4_address"]), strVal(ifc["current_ipv4"])))
		}
	case 2:
		b.WriteString("Supervised Services (press 'r' to restart selected service):\n")
		for i, s := range st.services {
			cur := " "
			if i == st.selected {
				cur = ">"
			}
			fmt.Fprintf(&b, "%s %-14s %-9s pid=%-6v rss=%-9s nice=%v %s\n",
				cur, strVal(s["id"]), strVal(s["state"]), s["pid"], formatBytes(uint64(floatVal(s["rss_bytes"]))), s["nice"], strVal(s["name"]))
		}
	case 3:
		b.WriteString("Pools & Volumes:\n")
		for _, pl := range st.pools {
			fmt.Fprintf(&b, "  Pool %-16s %-8s %s\n", strVal(pl["name"]), strVal(pl["raid_type"]), strVal(pl["health_status"]))
		}
		for _, v := range st.volumes {
			fmt.Fprintf(&b, "  Vol  %-16s %-10s %s / %s\n", strVal(v["name"]), strVal(v["state"]), formatBytes(uint64(floatVal(v["used_bytes"]))), formatBytes(uint64(floatVal(v["total_bytes"]))))
		}
		fmt.Fprintf(&b, "Active/Recent Jobs: %d\n", len(st.jobs))
	case 4:
		b.WriteString("Recent Log Center Entries:\n")
		for _, e := range st.logs {
			fmt.Fprintf(&b, "  %s [%s] %s\n", strVal(e["timestamp"]), strVal(e["level"]), strVal(e["message"]))
		}
	}

	b.WriteString(strings.Repeat("-", 78) + "\n")
	if st.status != "" {
		b.WriteString("Status: " + st.status + "\n")
	}
	b.WriteString("Keys: 1-5/Tab switch tab | Up/Down select | r restart | d DHCP reset | q quit\n")
	return b.String()
}
