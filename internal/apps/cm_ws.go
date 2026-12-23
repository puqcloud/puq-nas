// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// handleContainerTerminalWS upgrades HTTP to RFC 6455 WebSocket and bridges a Docker exec PTY.
func (s *Server) handleContainerTerminalWS(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	cid := strings.TrimSpace(r.PathValue("id"))
	if cid == "" {
		writeAppError(w, http.StatusBadRequest, "container id is required")
		return
	}
	if err := s.mgr.EnsureUserContainerAccess(r.Context(), cid); err != nil {
		writeAppServiceError(w, err)
		return
	}
	shell := strings.TrimSpace(r.URL.Query().Get("shell"))
	var cmd []string
	switch shell {
	case "", "/bin/sh", "sh":
		cmd = []string{"/bin/sh"}
	case "/bin/bash", "bash":
		cmd = []string{"/bin/bash"}
	default:
		cmd = strings.Fields(shell)
	}

	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeAppError(w, http.StatusUpgradeRequired, "WebSocket upgrade required")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		writeAppError(w, http.StatusBadRequest, "missing Sec-WebSocket-Key")
		return
	}

	execID, err := s.mgr.engine.CreateExec(r.Context(), cid, cmd, true)
	if err != nil && len(cmd) == 1 && cmd[0] == "/bin/bash" {
		execID, err = s.mgr.engine.CreateExec(r.Context(), cid, []string{"/bin/sh"}, true)
	}
	if err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}

	dockerConn, dockerReader, err := s.mgr.engine.StartExecHijack(r.Context(), execID)
	if err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = dockerConn.Close()
		writeAppError(w, http.StatusInternalServerError, "websocket hijack unsupported")
		return
	}
	clientConn, clientBuf, err := hj.Hijack()
	if err != nil {
		_ = dockerConn.Close()
		return
	}

	accept := computeWebSocketAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := io.WriteString(clientConn, resp); err != nil {
		_ = clientConn.Close()
		_ = dockerConn.Close()
		return
	}

	var writeMu sync.Mutex
	closeAll := func() {
		_ = clientConn.Close()
		_ = dockerConn.Close()
	}

	// Docker PTY -> WebSocket client
	go func() {
		defer closeAll()
		buf := make([]byte, 8192)
		for {
			n, err := dockerReader.Read(buf)
			if n > 0 {
				writeMu.Lock()
				werr := writeWSFrame(clientConn, 0x1, buf[:n])
				writeMu.Unlock()
				if werr != nil {
					return
				}
			}
			if err != nil {
				writeMu.Lock()
				_ = writeWSFrame(clientConn, 0x8, nil)
				writeMu.Unlock()
				return
			}
		}
	}()

	// WebSocket client -> Docker PTY
	defer closeAll()
	for {
		opcode, payload, err := readWSFrame(clientBuf.Reader)
		if err != nil {
			return
		}
		switch opcode {
		case 0x8: // Close
			return
		case 0x9: // Ping -> Pong
			writeMu.Lock()
			_ = writeWSFrame(clientConn, 0xA, payload)
			writeMu.Unlock()
		case 0x1, 0x2: // Text / Binary
			if len(payload) > 0 && payload[0] == '{' {
				var ctrl struct {
					Type string `json:"type"`
					Cols int    `json:"cols"`
					Rows int    `json:"rows"`
				}
				if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
					_ = s.mgr.engine.ResizeExec(r.Context(), execID, ctrl.Rows, ctrl.Cols)
					continue
				}
			}
			if _, err := dockerConn.Write(payload); err != nil {
				return
			}
		}
	}
}

func computeWebSocketAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func readWSFrame(r *bufio.Reader) (byte, []byte, error) {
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

func writeWSFrame(conn net.Conn, opcode byte, payload []byte) error {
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
