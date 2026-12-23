// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

const (
	hostWSGUID  = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	ioctlGPTN   = 0x80045430 // TIOCGPTN
	ioctlSPTLCK = 0x40045431 // TIOCSPTLCK
	ioctlSWINSZ = 0x5414     // TIOCSWINSZ
)

type winsize struct {
	Rows uint16
	Cols uint16
	Xpix uint16
	Ypix uint16
}

func (g *Gateway) handleHostTerminalWS(w http.ResponseWriter, r *http.Request) {
	if !isAllowedWebSocketOrigin(r) {
		writeError(w, http.StatusForbidden, "invalid websocket origin")
		return
	}
	vs, ok := g.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	if vs.Username == "" || vs.Username == "guest" {
		writeError(w, http.StatusForbidden, "web shell is not permitted for this account")
		return
	}
	if !vs.IsAdmin && !vs.HasAnyApp(runtime.AppSSH) {
		writeError(w, http.StatusForbidden, "SSH / Web Shell permission required")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeError(w, http.StatusUpgradeRequired, "WebSocket upgrade required")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing Sec-WebSocket-Key")
		return
	}
	tok := readSessionToken(r)
	snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
	clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)

	uid, gid, supGroups, homeDir, err := resolveShellIdentity(vs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ptmx, pts, err := openLinuxPTY()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("open pty: %v", err))
		return
	}
	if os.Geteuid() == 0 {
		_ = syscall.Fchown(int(pts.Fd()), int(uid), 5)
		_ = syscall.Fchmod(int(pts.Fd()), 0o620)
	}

	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Dir = homeDir
	cmd.Env = []string{
		"TERM=xterm-256color",
		"HOME=" + homeDir,
		"USER=" + vs.Username,
		"LOGNAME=" + vs.Username,
		"SHELL=" + shell,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		`PS1=\u@\h:\w\$ `,
	}
	cmd.Stdin = pts
	cmd.Stdout = pts
	cmd.Stderr = pts
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr.Credential = &syscall.Credential{
			Uid:    uid,
			Gid:    gid,
			Groups: supGroups,
		}
	}
	if err := cmd.Start(); err != nil {
		_ = pts.Close()
		_ = ptmx.Close()
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("start shell: %v", err))
		return
	}
	_ = pts.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = cmd.Process.Kill()
		_ = ptmx.Close()
		writeError(w, http.StatusInternalServerError, "websocket hijack unsupported")
		return
	}
	clientConn, clientBuf, err := hj.Hijack()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = ptmx.Close()
		return
	}

	accept := computeHostWSAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := io.WriteString(clientConn, resp); err != nil {
		_ = clientConn.Close()
		_ = ptmx.Close()
		_ = cmd.Process.Kill()
		return
	}

	var writeMu sync.Mutex
	var closeOnce sync.Once
	closeAll := func() {
		closeOnce.Do(func() {
			_ = clientConn.Close()
			_ = ptmx.Close()
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
	}
	defer closeAll()

	stopWatchdog := g.startSessionWatchdog(tok, vs.Username, clientIP, runtime.AppSSH, func() {
		writeMu.Lock()
		_ = writeHostWSFrame(clientConn, 0x1, []byte("\r\n\x1b[31m[Session expired or revoked — disconnected]\x1b[0m\r\n"))
		_ = writeHostWSFrame(clientConn, 0x8, []byte{0x03, 0xf0}) // 1008 Policy Violation
		writeMu.Unlock()
		closeAll()
	})
	defer stopWatchdog()

	// PTY -> WebSocket
	go func() {
		defer closeAll()
		buf := make([]byte, 8192)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				writeMu.Lock()
				werr := writeHostWSFrame(clientConn, 0x1, buf[:n])
				writeMu.Unlock()
				if werr != nil {
					return
				}
			}
			if rerr != nil {
				writeMu.Lock()
				_ = writeHostWSFrame(clientConn, 0x8, nil)
				writeMu.Unlock()
				return
			}
		}
	}()

	// WebSocket -> PTY
	for {
		op, payload, rerr := readHostWSFrame(clientBuf.Reader)
		if rerr != nil {
			return
		}
		switch op {
		case 0x8:
			return
		case 0x9:
			writeMu.Lock()
			_ = writeHostWSFrame(clientConn, 0xA, payload)
			writeMu.Unlock()
		case 0x1, 0x2:
			if len(payload) > 0 && payload[0] == '{' {
				var ctrl struct {
					Type string `json:"type"`
					Cols int    `json:"cols"`
					Rows int    `json:"rows"`
				}
				if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
					setPTYWinsize(ptmx.Fd(), uint16(ctrl.Rows), uint16(ctrl.Cols))
					continue
				}
			}
			if _, werr := ptmx.Write(payload); werr != nil {
				return
			}
		}
	}
}

func resolveShellIdentity(vs runtime.ValidatedSession) (uint32, uint32, []uint32, string, error) {
	var uid uint32
	var gid uint32 = 1001
	var groups []uint32
	homeDir := "/tmp"

	if u, err := user.Lookup(vs.Username); err == nil {
		if parsedUID, pErr := strconv.ParseUint(u.Uid, 10, 32); pErr == nil {
			uid = uint32(parsedUID)
		}
		if parsedGID, pErr := strconv.ParseUint(u.Gid, 10, 32); pErr == nil {
			gid = uint32(parsedGID)
		}
		if gids, gErr := u.GroupIds(); gErr == nil {
			for _, gStr := range gids {
				if parsedG, pErr := strconv.ParseUint(gStr, 10, 32); pErr == nil {
					groups = append(groups, uint32(parsedG))
				}
			}
		}
		if u.HomeDir != "" {
			homeDir = u.HomeDir
		}
	} else if vs.UID > 0 {
		uid = uint32(vs.UID)
	} else {
		return 0, 0, nil, "", fmt.Errorf("system user account not found for %q", vs.Username)
	}

	if info, err := os.Stat(homeDir); err != nil || !info.IsDir() {
		homeDir = "/tmp"
	}
	return uid, gid, groups, homeDir, nil
}

func openLinuxPTY() (*os.File, *os.File, error) {
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), ioctlSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = ptmx.Close()
		return nil, nil, errno
	}
	var ptyNum uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), ioctlGPTN, uintptr(unsafe.Pointer(&ptyNum))); errno != 0 {
		_ = ptmx.Close()
		return nil, nil, errno
	}
	ptsPath := fmt.Sprintf("/dev/pts/%d", ptyNum)
	pts, err := os.OpenFile(ptsPath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = ptmx.Close()
		return nil, nil, err
	}
	return ptmx, pts, nil
}

func setPTYWinsize(fd uintptr, rows, cols uint16) {
	ws := winsize{Rows: rows, Cols: cols}
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlSWINSZ, uintptr(unsafe.Pointer(&ws)))
}

func computeHostWSAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+hostWSGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func readHostWSFrame(r *bufio.Reader) (byte, []byte, error) {
	b0, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	opcode := b0 & 0x0F
	masked := (b1 & 0x80) != 0
	length := uint64(b1 & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 16<<20 {
		return 0, nil, errors.New("websocket frame too large")
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return opcode, payload, nil
}

func writeHostWSFrame(conn net.Conn, opcode byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := conn.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}
