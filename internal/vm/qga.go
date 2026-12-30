// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"encoding/base64"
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

// QGAOSInfo describes guest OS metadata returned by guest-get-osinfo.
type QGAOSInfo struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	PrettyName    string `json:"pretty-name,omitempty"`
	Version       string `json:"version,omitempty"`
	VersionID     string `json:"version-id,omitempty"`
	KernelRelease string `json:"kernel-release,omitempty"`
	Machine       string `json:"machine,omitempty"`
}

// QGAIPAddress describes one IP address on a guest network interface.
type QGAIPAddress struct {
	IPAddress     string `json:"ip-address"`
	IPAddressType string `json:"ip-address-type"`
	Prefix        int    `json:"prefix,omitempty"`
}

// QGAInterface describes a guest NIC reported by QGA.
type QGAInterface struct {
	Name            string         `json:"name"`
	HardwareAddress string         `json:"hardware-address,omitempty"`
	IPAddresses     []QGAIPAddress `json:"ip-addresses,omitempty"`
}

// QGAFilesystem describes a guest mounted filesystem reported by guest-get-fsinfo.
type QGAFilesystem struct {
	Name       string `json:"name,omitempty"`
	Mountpoint string `json:"mountpoint"`
	Type       string `json:"type"`
	TotalBytes uint64 `json:"total-bytes,omitempty"`
	UsedBytes  uint64 `json:"used-bytes,omitempty"`
}

// QGAUser describes an active guest user session reported by guest-get-users.
type QGAUser struct {
	User      string  `json:"user"`
	Domain    string  `json:"domain,omitempty"`
	LoginTime float64 `json:"login-time,omitempty"`
}

// QGAAgentSummary aggregates Phase-1 QGA telemetry for UI & API.
type QGAAgentSummary struct {
	Configured  bool            `json:"configured"`
	VMRunning   bool            `json:"vm_running"`
	Connected   bool            `json:"connected"`
	Version     string          `json:"version,omitempty"`
	Hostname    string          `json:"hostname,omitempty"`
	Timezone    string          `json:"timezone,omitempty"`
	OSInfo      *QGAOSInfo      `json:"os_info,omitempty"`
	Interfaces  []QGAInterface  `json:"interfaces,omitempty"`
	Filesystems []QGAFilesystem `json:"filesystems,omitempty"`
	Users       []QGAUser       `json:"users,omitempty"`
}

// QGAExecResult captures the outcome of a QGA guest-exec invocation.
type QGAExecResult struct {
	Exited   bool   `json:"exited"`
	ExitCode int    `json:"exit_code"`
	OutData  string `json:"stdout,omitempty"`
	ErrData  string `json:"stderr,omitempty"`
	TimedOut bool   `json:"timed_out,omitempty"`
}

// QGAGetFullSummary collects guest-info, osinfo, hostname, timezone, interfaces, filesystems, and users.
func QGAGetFullSummary(ctx context.Context, sockPath string) (*QGAAgentSummary, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rawInfo, err := execQGA(cctx, sockPath, "guest-info", nil)
	if err != nil {
		return nil, err
	}
	summary := &QGAAgentSummary{Connected: true, VMRunning: true, Configured: true}
	var info struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(rawInfo, &info) == nil {
		summary.Version = info.Version
	}

	if rawOS, err := execQGA(cctx, sockPath, "guest-get-osinfo", nil); err == nil {
		var osInfo QGAOSInfo
		if json.Unmarshal(rawOS, &osInfo) == nil {
			summary.OSInfo = &osInfo
		}
	}
	if rawHost, err := execQGA(cctx, sockPath, "guest-get-host-name", nil); err == nil {
		var h struct {
			HostName string `json:"host-name"`
		}
		if json.Unmarshal(rawHost, &h) == nil {
			summary.Hostname = h.HostName
		}
	}
	if rawTZ, err := execQGA(cctx, sockPath, "guest-get-timezone", nil); err == nil {
		var tz struct {
			Zone string `json:"zone"`
		}
		if json.Unmarshal(rawTZ, &tz) == nil {
			summary.Timezone = tz.Zone
		}
	}
	if rawIf, err := execQGA(cctx, sockPath, "guest-network-get-interfaces", nil); err == nil {
		var ifaces []QGAInterface
		if json.Unmarshal(rawIf, &ifaces) == nil {
			summary.Interfaces = ifaces
		}
	}
	if rawFS, err := execQGA(cctx, sockPath, "guest-get-fsinfo", nil); err == nil {
		var fs []QGAFilesystem
		if json.Unmarshal(rawFS, &fs) == nil {
			summary.Filesystems = fs
		}
	}
	if rawUsers, err := execQGA(cctx, sockPath, "guest-get-users", nil); err == nil {
		var users []QGAUser
		if json.Unmarshal(rawUsers, &users) == nil {
			summary.Users = users
		}
	}
	return summary, nil
}

// QGASetTime synchronizes the guest clock to host UTC time.
func QGASetTime(ctx context.Context, sockPath string) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := execQGA(cctx, sockPath, "guest-set-time", map[string]any{
		"time": time.Now().UTC().UnixNano(),
	})
	return err
}

// QGASetUserPassword sets a guest user's password via QGA without logging the secret.
func QGASetUserPassword(ctx context.Context, sockPath, username, password string, crypted bool) error {
	if strings.TrimSpace(username) == "" {
		return errors.New("username is required")
	}
	if password == "" {
		return errors.New("password is required")
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	encoded := base64.StdEncoding.EncodeToString([]byte(password))
	_, err := execQGA(cctx, sockPath, "guest-set-user-password", map[string]any{
		"username": username,
		"password": encoded,
		"crypted":  crypted,
	})
	return err
}

// QGAExec runs a command inside the guest via guest-exec and waits up to timeout for completion.
func QGAExec(ctx context.Context, sockPath, path string, args []string, timeout time.Duration) (*QGAExecResult, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("command path is required")
	}
	if timeout <= 0 || timeout > 60*time.Second {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reqArgs := map[string]any{
		"path":           path,
		"capture-output": true,
	}
	if len(args) > 0 {
		reqArgs["arg"] = args
	}
	raw, err := execQGA(cctx, sockPath, "guest-exec", reqArgs)
	if err != nil {
		return nil, err
	}
	var started struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		return nil, err
	}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		stRaw, err := execQGA(cctx, sockPath, "guest-exec-status", map[string]any{"pid": started.PID})
		if err != nil {
			if cctx.Err() != nil {
				return &QGAExecResult{Exited: false, TimedOut: true}, nil
			}
			return nil, err
		}
		var st struct {
			Exited   bool   `json:"exited"`
			ExitCode int    `json:"exitcode"`
			OutData  string `json:"out-data"`
			ErrData  string `json:"err-data"`
		}
		if err := json.Unmarshal(stRaw, &st); err != nil {
			return nil, err
		}
		if st.Exited {
			outBytes, _ := base64.StdEncoding.DecodeString(st.OutData)
			errBytes, _ := base64.StdEncoding.DecodeString(st.ErrData)
			const maxCap = 64 * 1024
			if len(outBytes) > maxCap {
				outBytes = outBytes[:maxCap]
			}
			if len(errBytes) > maxCap {
				errBytes = errBytes[:maxCap]
			}
			return &QGAExecResult{
				Exited:   true,
				ExitCode: st.ExitCode,
				OutData:  string(outBytes),
				ErrData:  string(errBytes),
			}, nil
		}
		select {
		case <-cctx.Done():
			return &QGAExecResult{Exited: false, TimedOut: true}, nil
		case <-ticker.C:
		}
	}
}

const maxQGAFileBytes = 256 * 1024

// QGAReadFile reads up to maxBytes (capped at 256 KiB) from a file inside the guest.
func QGAReadFile(ctx context.Context, sockPath, guestPath string, maxBytes int) ([]byte, bool, error) {
	if strings.TrimSpace(guestPath) == "" {
		return nil, false, errors.New("guest path is required")
	}
	if maxBytes <= 0 || maxBytes > maxQGAFileBytes {
		maxBytes = maxQGAFileBytes
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	openRaw, err := execQGA(cctx, sockPath, "guest-file-open", map[string]any{
		"path": guestPath,
		"mode": "r",
	})
	if err != nil {
		return nil, false, err
	}
	var handle int64
	if err := json.Unmarshal(openRaw, &handle); err != nil {
		return nil, false, err
	}
	defer func() {
		_, _ = execQGA(context.Background(), sockPath, "guest-file-close", map[string]any{"handle": handle})
	}()

	var buf []byte
	eof := false
	for len(buf) < maxBytes {
		chunk := min(65536, maxBytes-len(buf))
		readRaw, err := execQGA(cctx, sockPath, "guest-file-read", map[string]any{
			"handle": handle,
			"count":  chunk,
		})
		if err != nil {
			return nil, false, err
		}
		var resp struct {
			Count  int    `json:"count"`
			BufB64 string `json:"buf-b64"`
			EOF    bool   `json:"eof"`
		}
		if err := json.Unmarshal(readRaw, &resp); err != nil {
			return nil, false, err
		}
		dec, err := base64.StdEncoding.DecodeString(resp.BufB64)
		if err != nil {
			return nil, false, err
		}
		buf = append(buf, dec...)
		if resp.EOF || len(dec) == 0 {
			eof = resp.EOF
			break
		}
	}
	return buf, !eof, nil
}

// QGAWriteFile writes up to 256 KiB to a file inside the guest.
func QGAWriteFile(ctx context.Context, sockPath, guestPath string, data []byte) (int, error) {
	if strings.TrimSpace(guestPath) == "" {
		return 0, errors.New("guest path is required")
	}
	if len(data) > maxQGAFileBytes {
		return 0, fmt.Errorf("payload exceeds %d bytes limit", maxQGAFileBytes)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	openRaw, err := execQGA(cctx, sockPath, "guest-file-open", map[string]any{
		"path": guestPath,
		"mode": "w",
	})
	if err != nil {
		return 0, err
	}
	var handle int64
	if err := json.Unmarshal(openRaw, &handle); err != nil {
		return 0, err
	}
	defer func() {
		_, _ = execQGA(context.Background(), sockPath, "guest-file-close", map[string]any{"handle": handle})
	}()

	writeRaw, err := execQGA(cctx, sockPath, "guest-file-write", map[string]any{
		"handle":  handle,
		"buf-b64": base64.StdEncoding.EncodeToString(data),
	})
	if err != nil {
		return 0, err
	}
	var resp struct {
		Count int `json:"count"`
	}
	_ = json.Unmarshal(writeRaw, &resp)
	return resp.Count, nil
}
