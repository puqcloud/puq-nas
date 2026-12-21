// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

const defaultFTPLogPath = "/var/log/puqnas/ftp.log"

type ftpMount struct {
	Name      string
	HostPath  string
	ReadWrite bool
}

type ftpSessionUser struct {
	Username  string
	Anonymous bool
	UID       int
	GID       int
	RootBase  string // virtual root override ("" means "/")
	UpMBps    float64
	DownMBps  float64
	Mounts    []ftpMount
}

type ftpServer struct {
	mgr     *Manager
	ln      net.Listener
	logPath string

	mu         sync.RWMutex
	cfg        FTPConfig
	tlsCfg     *tls.Config
	activeTot  int
	activeByIP map[string]int
	nextPasv   int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func startFTPServer(mgr *Manager, cfg FTPConfig, listenAddr, logPath string) (*ftpServer, error) {
	if listenAddr == "" {
		port := cfg.Port
		if port <= 0 {
			port = 21
		}
		listenAddr = fmt.Sprintf(":%d", port)
	}
	if strings.TrimSpace(logPath) == "" {
		logPath = defaultFTPLogPath
	}

	tlsCfg, err := loadFTPTLSConfig()
	if err != nil {
		return nil, fmt.Errorf("ftp tls setup: %w", err)
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen ftp %s: %w", listenAddr, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv := &ftpServer{
		mgr:        mgr,
		ln:         ln,
		logPath:    logPath,
		cfg:        cfg,
		tlsCfg:     tlsCfg,
		activeByIP: make(map[string]int),
		nextPasv:   cfg.PasvMinPort,
		ctx:        ctx,
		cancel:     cancel,
	}

	srv.wg.Add(1)
	go srv.acceptLoop()
	return srv, nil
}

func (s *ftpServer) addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

func (s *ftpServer) updateConfig(cfg FTPConfig) {
	s.mu.Lock()
	s.cfg = cfg
	if s.nextPasv < cfg.PasvMinPort || s.nextPasv > cfg.PasvMaxPort {
		s.nextPasv = cfg.PasvMinPort
	}
	s.mu.Unlock()
}

func (s *ftpServer) stop() {
	s.cancel()
	if s.ln != nil {
		_ = s.ln.Close()
	}
	s.wg.Wait()
}

func (s *ftpServer) getConfig() FTPConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *ftpServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.ctx.Done():
				return
			default:
				if ne, ok := err.(net.Error); ok && ne.Temporary() {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				return
			}
		}

		ip := remoteIPOf(conn.RemoteAddr())
		cfg := s.getConfig()
		s.mu.Lock()
		if cfg.MaxConnections > 0 && s.activeTot >= cfg.MaxConnections {
			s.mu.Unlock()
			_, _ = io.WriteString(conn, "421 Too many active connections. Try again later.\r\n")
			_ = conn.Close()
			continue
		}
		if cfg.MaxConnectionsPerIP > 0 && s.activeByIP[ip] >= cfg.MaxConnectionsPerIP {
			s.mu.Unlock()
			_, _ = io.WriteString(conn, "421 Too many connections from your IP address.\r\n")
			_ = conn.Close()
			continue
		}
		s.activeTot++
		s.activeByIP[ip]++
		s.mu.Unlock()

		s.wg.Add(1)
		go func(c net.Conn, remoteIP string) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				if s.activeTot > 0 {
					s.activeTot--
				}
				if s.activeByIP[remoteIP] <= 1 {
					delete(s.activeByIP, remoteIP)
				} else {
					s.activeByIP[remoteIP]--
				}
				s.mu.Unlock()
			}()
			s.handleConn(c, remoteIP)
		}(conn, ip)
	}
}

type ftpConnSession struct {
	srv       *ftpServer
	ctrl      net.Conn
	br        *bufio.Reader
	remoteIP  string
	tlsActive bool
	dataTLS   bool

	pendingUser string
	user        *ftpSessionUser
	cwd         string
	binaryMode  bool
	restOffset  int64
	renameFrom  string

	pasvLn    net.Listener
	activeDst string
}

func (s *ftpServer) handleConn(conn net.Conn, remoteIP string) {
	sess := &ftpConnSession{
		srv:        s,
		ctrl:       conn,
		br:         bufio.NewReaderSize(conn, 8192),
		remoteIP:   remoteIP,
		cwd:        "/",
		binaryMode: true,
	}
	defer sess.closeData()
	defer func() { _ = sess.ctrl.Close() }()

	sess.reply("220 PUQ-NAS FTP Service Ready")

	for {
		select {
		case <-s.ctx.Done():
			sess.reply("421 Service shutting down")
			return
		default:
		}
		cfg := s.getConfig()
		timeout := time.Duration(max(1, cfg.TimeoutSec)) * time.Second
		_ = sess.ctrl.SetReadDeadline(time.Now().Add(timeout))
		line, err := sess.br.ReadString('\n')
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				sess.reply("421 Connection timed out")
			}
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		cmd, arg := splitFTPCommand(line)
		if cmd == "QUIT" {
			sess.reply("221 Goodbye")
			return
		}
		sess.dispatch(cmd, arg)
	}
}

func splitFTPCommand(line string) (string, string) {
	idx := strings.IndexByte(line, ' ')
	if idx < 0 {
		return strings.ToUpper(strings.TrimSpace(line)), ""
	}
	return strings.ToUpper(strings.TrimSpace(line[:idx])), strings.TrimSpace(line[idx+1:])
}

func (c *ftpConnSession) reply(msg string) {
	_, _ = io.WriteString(c.ctrl, msg+"\r\n")
}

func (c *ftpConnSession) closeData() {
	if c.pasvLn != nil {
		_ = c.pasvLn.Close()
		c.pasvLn = nil
	}
	c.activeDst = ""
}

func (c *ftpConnSession) dispatch(cmd, arg string) {
	cfg := c.srv.getConfig()
	switch cmd {
	case "FEAT":
		var sb strings.Builder
		sb.WriteString("211-Features:\r\n")
		if cfg.FTPsEnabled {
			sb.WriteString(" AUTH TLS\r\n PBSZ\r\n PROT\r\n")
		}
		sb.WriteString(" UTF8\r\n SIZE\r\n MDTM\r\n MLST type*;size*;modify*;perm*;\r\n MLSD\r\n PASV\r\n EPSV\r\n REST STREAM\r\n")
		sb.WriteString("211 End\r\n")
		_, _ = io.WriteString(c.ctrl, sb.String())
		return
	case "SYST":
		c.reply("215 UNIX Type: L8")
		return
	case "NOOP":
		c.reply("200 OK")
		return
	case "OPTS":
		if strings.HasPrefix(strings.ToUpper(arg), "UTF8") {
			if strings.EqualFold(cfg.UTF8Mode, "disable") {
				c.reply("501 UTF8 disabled by server configuration")
			} else {
				c.reply("200 UTF8 mode enabled")
			}
			return
		}
		c.reply("502 OPTS not supported for argument")
		return
	case "AUTH":
		if !cfg.FTPsEnabled {
			c.reply("502 Explicit TLS/SSL is disabled")
			return
		}
		upper := strings.ToUpper(arg)
		if upper != "TLS" && upper != "SSL" {
			c.reply("504 Unsupported AUTH mechanism")
			return
		}
		if c.tlsActive {
			c.reply("503 Control channel is already encrypted")
			return
		}
		c.reply("234 Proceed with TLS negotiation")
		tlsConn := tls.Server(c.ctrl, c.srv.tlsCfg)
		if err := tlsConn.Handshake(); err != nil {
			_ = tlsConn.Close()
			return
		}
		c.ctrl = tlsConn
		c.br = bufio.NewReaderSize(tlsConn, 8192)
		c.tlsActive = true
		return
	case "PBSZ":
		if !c.tlsActive {
			c.reply("503 Security data exchange requires AUTH TLS first")
			return
		}
		c.reply("200 PBSZ=0")
		return
	case "PROT":
		if !c.tlsActive {
			c.reply("503 Security data exchange requires AUTH TLS first")
			return
		}
		switch strings.ToUpper(arg) {
		case "P":
			c.dataTLS = true
			c.reply("200 Data channel protection set to Private")
		case "C":
			c.dataTLS = false
			c.reply("200 Data channel protection set to Clear")
		default:
			c.reply("534 Protection level not supported")
		}
		return
	case "USER":
		if !cfg.Enabled && cfg.FTPsEnabled && !c.tlsActive {
			c.reply("530 Encryption required: send AUTH TLS before login")
			return
		}
		c.pendingUser = strings.TrimSpace(arg)
		c.user = nil
		c.cwd = "/"
		if strings.EqualFold(c.pendingUser, "anonymous") || strings.EqualFold(c.pendingUser, "ftp") {
			if !cfg.AnonymousEnabled || strings.TrimSpace(cfg.AnonymousRootShare) == "" {
				c.pendingUser = ""
				c.reply("530 Anonymous FTP login is disabled")
				return
			}
			c.reply("331 Anonymous access OK, send email as password")
			return
		}
		c.reply("331 Password required for " + c.pendingUser)
		return
	case "PASS":
		if c.pendingUser == "" {
			c.reply("503 Send USER first")
			return
		}
		if !cfg.Enabled && cfg.FTPsEnabled && !c.tlsActive {
			c.reply("530 Encryption required: send AUTH TLS before login")
			return
		}
		sessUser, authErr := c.srv.authenticateFTPUser(c.pendingUser, arg, cfg)
		if authErr != nil {
			c.srv.logTransfer(cfg, c.remoteIP, c.pendingUser, "LOGIN_FAIL", "/", 0, authErr.Error())
			c.pendingUser = ""
			c.reply("530 " + authErr.Error())
			return
		}
		c.user = sessUser
		c.cwd = "/"
		c.srv.logTransfer(cfg, c.remoteIP, sessUser.Username, "LOGIN", "/", 0, "ok")
		c.reply("230 User logged in")
		return
	}

	if c.user == nil {
		c.reply("530 Please login with USER and PASS")
		return
	}

	switch cmd {
	case "PWD", "XPWD":
		c.reply(fmt.Sprintf(`257 %q is current directory`, c.cwd))
	case "CWD", "XCWD":
		c.handleCWD(arg)
	case "CDUP", "XCUP":
		c.handleCWD("..")
	case "TYPE":
		upper := strings.ToUpper(arg)
		if strings.HasPrefix(upper, "I") || strings.HasPrefix(upper, "L") {
			c.binaryMode = true
			c.reply("200 Type set to I")
		} else if strings.HasPrefix(upper, "A") {
			c.binaryMode = false
			c.reply("200 Type set to A")
		} else {
			c.reply("504 Unsupported TYPE")
		}
	case "PASV":
		c.handlePASV(cfg, false)
	case "EPSV":
		c.handlePASV(cfg, true)
	case "PORT":
		c.handlePORT(cfg, arg)
	case "REST":
		off, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || off < 0 {
			c.reply("501 Invalid REST offset")
			return
		}
		c.restOffset = off
		c.reply(fmt.Sprintf("350 Restarting at %d", off))
	case "LIST":
		c.handleLIST(cfg, arg, false)
	case "NLST":
		c.handleLIST(cfg, arg, true)
	case "MLSD":
		c.handleMLSD(cfg, arg)
	case "MLST":
		c.handleMLST(cfg, arg)
	case "SIZE":
		c.handleSIZE(arg)
	case "MDTM":
		c.handleMDTM(cfg, arg)
	case "RETR":
		c.handleRETR(cfg, arg)
	case "STOR":
		c.handleSTOR(cfg, arg, false)
	case "APPE":
		c.handleSTOR(cfg, arg, true)
	case "DELE":
		c.handleDELE(cfg, arg)
	case "MKD", "XMKD":
		c.handleMKD(cfg, arg)
	case "RMD", "XRMD":
		c.handleRMD(cfg, arg)
	case "RNFR":
		c.handleRNFR(arg)
	case "RNTO":
		c.handleRNTO(cfg, arg)
	case "ABOR":
		c.closeData()
		c.reply("226 Abort successful")
	default:
		c.reply("502 Command not implemented")
	}
}

func (s *ftpServer) authenticateFTPUser(username, password string, cfg FTPConfig) (*ftpSessionUser, error) {
	if s.mgr == nil || s.mgr.rt == nil {
		return nil, errors.New("storage manager unavailable")
	}

	if strings.EqualFold(username, "anonymous") || strings.EqualFold(username, "ftp") {
		if !cfg.AnonymousEnabled || strings.TrimSpace(cfg.AnonymousRootShare) == "" {
			return nil, errors.New("anonymous login is disabled")
		}
		folders, err := s.mgr.ListSharedFolders()
		if err != nil {
			return nil, errors.New("shared folders unavailable")
		}
		var target *SharedFolderView
		for i := range folders {
			if folders[i].ID == cfg.AnonymousRootShare || strings.EqualFold(folders[i].Name, cfg.AnonymousRootShare) {
				target = &folders[i]
				break
			}
		}
		if target == nil || target.Status == "locked" || target.Status == "missing" {
			return nil, errors.New("anonymous root shared folder unavailable")
		}
		return &ftpSessionUser{
			Username:  "anonymous",
			Anonymous: true,
			UID:       65534,
			GID:       65534,
			Mounts: []ftpMount{{
				Name:      target.Name,
				HostPath:  target.SubvolumePath,
				ReadWrite: false, // Anonymous FTP is strictly read-only.
			}},
			RootBase: target.Name,
		}, nil
	}

	user, groups, err := s.mgr.rt.VerifyUserCredentials(username, password)
	if err != nil {
		return nil, err
	}
	if runtime.ResolveAppPermission(user, groups, runtime.AppFTP) != runtime.AppPermAllow {
		return nil, errors.New("FTP access is denied for this user")
	}

	folders, err := s.mgr.ListSharedFolders()
	if err != nil {
		return nil, errors.New("failed to resolve shared folders")
	}
	mounts := make([]ftpMount, 0, len(folders)+1)
	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" {
			continue
		}
		perm := runtime.ResolveFolderPermission(user, groups, sf.ID)
		if perm != runtime.FolderPermReadWrite && perm != runtime.FolderPermReadOnly {
			continue
		}
		mounts = append(mounts, ftpMount{
			Name:      sf.Name,
			HostPath:  sf.SubvolumePath,
			ReadWrite: perm == runtime.FolderPermReadWrite,
		})
	}

	if homeMounted, homePath := s.mgr.resolveUserHomeMount(user); homeMounted {
		mounts = append(mounts, ftpMount{
			Name:      "home",
			HostPath:  homePath,
			ReadWrite: true,
		})
	}

	sort.Slice(mounts, func(i, j int) bool {
		return strings.ToLower(mounts[i].Name) < strings.ToLower(mounts[j].Name)
	})

	var rootBase string
	if cfg.ChangeUserRootsEnabled && len(cfg.UserRootOverrides) > 0 {
		if override, ok := cfg.UserRootOverrides[user.Username]; ok && strings.TrimSpace(override) != "" && override != "/" {
			for _, mt := range mounts {
				if strings.EqualFold(mt.Name, override) {
					rootBase = mt.Name
					break
				}
			}
			if rootBase == "" {
				for _, sf := range folders {
					if sf.ID == override {
						for _, mt := range mounts {
							if mt.Name == sf.Name {
								rootBase = mt.Name
								break
							}
						}
					}
				}
			}
		}
	}

	speed := runtime.ResolveSpeedLimit(user, groups, runtime.AppFTP)
	return &ftpSessionUser{
		Username: user.Username,
		UID:      user.UID,
		GID:      1001,
		RootBase: rootBase,
		UpMBps:   speed.UploadMBps,
		DownMBps: speed.DownloadMBps,
		Mounts:   mounts,
	}, nil
}

func (c *ftpConnSession) resolveVirtual(input string) (virtPath, hostPath string, writable, isVirtualRoot bool, err error) {
	raw := strings.TrimSpace(input)
	var combined string
	if raw == "" || raw == "." {
		combined = c.cwd
	} else if strings.HasPrefix(raw, "/") {
		combined = path.Clean(raw)
	} else {
		combined = path.Clean(path.Join(c.cwd, raw))
	}
	if !strings.HasPrefix(combined, "/") {
		combined = "/" + combined
	}

	if c.user.RootBase != "" {
		var baseMount *ftpMount
		for i := range c.user.Mounts {
			if c.user.Mounts[i].Name == c.user.RootBase {
				baseMount = &c.user.Mounts[i]
				break
			}
		}
		if baseMount == nil {
			return "", "", false, false, errors.New("root shared folder is unavailable")
		}
		rel := strings.TrimPrefix(combined, "/")
		joined, jErr := safeFTPJoin(baseMount.HostPath, rel)
		if jErr != nil {
			return "", "", false, false, jErr
		}
		return combined, joined, baseMount.ReadWrite, false, nil
	}

	if combined == "/" {
		return "/", "", false, true, nil
	}
	trimmed := strings.TrimPrefix(combined, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	shareName := parts[0]
	var rel string
	if len(parts) > 1 {
		rel = parts[1]
	}
	for _, mt := range c.user.Mounts {
		if mt.Name == shareName {
			joined, jErr := safeFTPJoin(mt.HostPath, rel)
			if jErr != nil {
				return "", "", false, false, jErr
			}
			return combined, joined, mt.ReadWrite, false, nil
		}
	}
	return "", "", false, false, errors.New("permission denied or path not found")
}

func safeFTPJoin(base, rel string) (string, error) {
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	if rel == "" {
		return baseAbs, nil
	}
	cleanRel := filepath.FromSlash(path.Clean("/" + rel))
	cleanRel = strings.TrimPrefix(cleanRel, string(filepath.Separator))
	target := filepath.Join(baseAbs, cleanRel)
	if target != baseAbs && !strings.HasPrefix(target, baseAbs+string(filepath.Separator)) {
		return "", errors.New("path escapes share boundary")
	}
	// Verify any existing parent/target does not escape via symlink.
	if resolved, rErr := filepath.EvalSymlinks(target); rErr == nil {
		baseReal, bErr := filepath.EvalSymlinks(baseAbs)
		if bErr == nil && resolved != baseReal && !strings.HasPrefix(resolved, baseReal+string(filepath.Separator)) {
			return "", errors.New("symlink escapes share boundary")
		}
	}
	return target, nil
}

func (c *ftpConnSession) handleCWD(arg string) {
	virt, host, _, isRoot, err := c.resolveVirtual(arg)
	if err != nil {
		c.reply("550 " + err.Error())
		return
	}
	if isRoot {
		c.cwd = "/"
		c.reply("250 Directory changed to /")
		return
	}
	st, statErr := os.Stat(host)
	if statErr != nil || !st.IsDir() {
		c.reply("550 Not a directory")
		return
	}
	c.cwd = virt
	c.reply("250 Directory changed to " + virt)
}

func (c *ftpConnSession) handlePASV(cfg FTPConfig, epsv bool) {
	c.closeData()
	minP, maxP := cfg.PasvMinPort, cfg.PasvMaxPort
	if cfg.UseDefaultPasvRange || minP <= 0 || maxP < minP {
		minP, maxP = 55536, 55899
	}

	var ln net.Listener
	var port int
	span := maxP - minP + 1
	c.srv.mu.Lock()
	startOffset := 0
	if c.srv.nextPasv >= minP && c.srv.nextPasv <= maxP {
		startOffset = c.srv.nextPasv - minP
	}
	c.srv.mu.Unlock()

	for i := range span {
		cand := minP + ((startOffset + i) % span)
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", cand))
		if err == nil {
			ln = l
			port = cand
			c.srv.mu.Lock()
			c.srv.nextPasv = minP + ((cand - minP + 1) % span)
			c.srv.mu.Unlock()
			break
		}
	}
	if ln == nil {
		c.reply("425 Unable to open passive data socket in configured port range")
		return
	}
	c.pasvLn = ln
	if epsv {
		c.reply(fmt.Sprintf("229 Entering Extended Passive Mode (|||%d|)", port))
		return
	}
	hostIP := ""
	if cfg.ReportExternalIP && strings.TrimSpace(cfg.ExternalIP) != "" {
		hostIP = strings.TrimSpace(cfg.ExternalIP)
	} else {
		hostIP = localIPFromAddr(c.ctrl.LocalAddr())
	}
	ip := net.ParseIP(hostIP).To4()
	if ip == nil {
		ip = net.ParseIP("127.0.0.1").To4()
	}
	c.reply(fmt.Sprintf("227 Entering Passive Mode (%d,%d,%d,%d,%d,%d)",
		ip[0], ip[1], ip[2], ip[3], port>>8, port&0xff))
}

func (c *ftpConnSession) handlePORT(cfg FTPConfig, arg string) {
	parts := strings.Split(strings.TrimSpace(arg), ",")
	if len(parts) != 6 {
		c.reply("501 Syntax error in PORT parameters")
		return
	}
	var vals [6]int
	for i, p := range parts {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || v < 0 || v > 255 {
			c.reply("501 Invalid PORT byte")
			return
		}
		vals[i] = v
	}
	dstIP := fmt.Sprintf("%d.%d.%d.%d", vals[0], vals[1], vals[2], vals[3])
	dstPort := (vals[4] << 8) + vals[5]
	if !cfg.EnableFXP && dstIP != c.remoteIP {
		c.reply("504 FXP third-party transfers are disabled")
		return
	}
	c.closeData()
	c.activeDst = net.JoinHostPort(dstIP, strconv.Itoa(dstPort))
	c.reply("200 PORT command successful")
}

func (c *ftpConnSession) openDataConn() (net.Conn, error) {
	defer c.closeData()
	if c.pasvLn != nil {
		if tl, ok := c.pasvLn.(*net.TCPListener); ok {
			_ = tl.SetDeadline(time.Now().Add(20 * time.Second))
		}
		rawConn, err := c.pasvLn.Accept()
		if err != nil {
			return nil, err
		}
		if c.dataTLS {
			tc := tls.Server(rawConn, c.srv.tlsCfg)
			if err := tc.Handshake(); err != nil {
				_ = tc.Close()
				return nil, err
			}
			return tc, nil
		}
		return rawConn, nil
	}
	if c.activeDst != "" {
		rawConn, err := net.DialTimeout("tcp", c.activeDst, 10*time.Second)
		if err != nil {
			return nil, err
		}
		if c.dataTLS {
			tc := tls.Server(rawConn, c.srv.tlsCfg)
			if err := tc.Handshake(); err != nil {
				_ = tc.Close()
				return nil, err
			}
			return tc, nil
		}
		return rawConn, nil
	}
	return nil, errors.New("use PASV, EPSV, or PORT first")
}

func (c *ftpConnSession) formatTime(cfg FTPConfig, t time.Time) time.Time {
	if strings.EqualFold(cfg.TimeDisplay, "local") {
		return t.Local()
	}
	return t.UTC()
}

func (c *ftpConnSession) handleLIST(cfg FTPConfig, arg string, namesOnly bool) {
	if strings.HasPrefix(arg, "-a") || strings.HasPrefix(arg, "-l") {
		fields := strings.Fields(arg)
		arg = ""
		for _, f := range fields {
			if !strings.HasPrefix(f, "-") {
				arg = f
				break
			}
		}
	}
	_, host, _, isRoot, err := c.resolveVirtual(arg)
	if err != nil {
		c.reply("550 " + err.Error())
		return
	}
	type listEntry struct {
		name  string
		isDir bool
		size  int64
		mode  os.FileMode
		mod   time.Time
	}
	var entries []listEntry
	if isRoot {
		for _, mt := range c.user.Mounts {
			st, stErr := os.Stat(mt.HostPath)
			if stErr != nil {
				continue
			}
			mode := os.FileMode(0o555)
			if mt.ReadWrite {
				mode = 0o755
			}
			entries = append(entries, listEntry{
				name:  mt.Name,
				isDir: true,
				size:  0,
				mode:  os.ModeDir | mode,
				mod:   st.ModTime(),
			})
		}
	} else {
		st, stErr := os.Stat(host)
		if stErr != nil {
			c.reply("550 " + stErr.Error())
			return
		}
		if !st.IsDir() {
			entries = append(entries, listEntry{
				name:  filepath.Base(host),
				isDir: false,
				size:  st.Size(),
				mode:  st.Mode(),
				mod:   st.ModTime(),
			})
		} else {
			dirEnts, readErr := os.ReadDir(host)
			if readErr != nil {
				c.reply("550 " + readErr.Error())
				return
			}
			for _, de := range dirEnts {
				info, iErr := de.Info()
				if iErr != nil {
					continue
				}
				entries = append(entries, listEntry{
					name:  de.Name(),
					isDir: de.IsDir(),
					size:  info.Size(),
					mode:  info.Mode(),
					mod:   info.ModTime(),
				})
			}
		}
	}

	c.reply("150 Opening data connection for directory listing")
	dc, dErr := c.openDataConn()
	if dErr != nil {
		c.reply("425 Can't open data connection: " + dErr.Error())
		return
	}
	defer func() { _ = dc.Close() }()

	var sb strings.Builder
	for _, e := range entries {
		if namesOnly {
			sb.WriteString(e.name + "\r\n")
			continue
		}
		permStr := "-rw-r--r--"
		if e.isDir {
			permStr = "drwxr-xr-x"
		}
		t := c.formatTime(cfg, e.mod)
		sb.WriteString(fmt.Sprintf("%s 1 %s users %12d %s %s\r\n",
			permStr, c.user.Username, e.size, t.Format("Jan _2 15:04"), e.name))
	}
	_, _ = io.WriteString(dc, sb.String())
	c.reply("226 Directory send OK")
}

func (c *ftpConnSession) handleMLSD(cfg FTPConfig, arg string) {
	_, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil {
		c.reply("550 " + err.Error())
		return
	}
	c.reply("150 Opening data connection for MLSD")
	dc, dErr := c.openDataConn()
	if dErr != nil {
		c.reply("425 Can't open data connection: " + dErr.Error())
		return
	}
	defer func() { _ = dc.Close() }()

	var sb strings.Builder
	if isRoot {
		for _, mt := range c.user.Mounts {
			st, stErr := os.Stat(mt.HostPath)
			if stErr != nil {
				continue
			}
			perm := "el"
			if mt.ReadWrite {
				perm = "elcmp"
			}
			t := c.formatTime(cfg, st.ModTime()).Format("20060102150405")
			sb.WriteString(fmt.Sprintf("type=dir;modify=%s;perm=%s; %s\r\n", t, perm, mt.Name))
		}
	} else {
		dirEnts, readErr := os.ReadDir(host)
		if readErr != nil {
			_ = dc.Close()
			c.reply("550 " + readErr.Error())
			return
		}
		for _, de := range dirEnts {
			info, iErr := de.Info()
			if iErr != nil {
				continue
			}
			t := c.formatTime(cfg, info.ModTime()).Format("20060102150405")
			kind := "file"
			perm := "r"
			if writable {
				perm = "radfw"
			}
			if de.IsDir() {
				kind = "dir"
				perm = "el"
				if writable {
					perm = "elcmpdf"
				}
			}
			sb.WriteString(fmt.Sprintf("type=%s;size=%d;modify=%s;perm=%s; %s\r\n", kind, info.Size(), t, perm, de.Name()))
		}
	}
	_, _ = io.WriteString(dc, sb.String())
	c.reply("226 MLSD complete")
}

func (c *ftpConnSession) handleMLST(cfg FTPConfig, arg string) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil {
		c.reply("550 " + err.Error())
		return
	}
	if isRoot {
		c.reply("250-Listing /\r\n type=dir;perm=el; /\r\n250 End")
		return
	}
	info, stErr := os.Stat(host)
	if stErr != nil {
		c.reply("550 " + stErr.Error())
		return
	}
	kind := "file"
	perm := "r"
	if info.IsDir() {
		kind = "dir"
		perm = "el"
		if writable {
			perm = "elcmpdf"
		}
	} else if writable {
		perm = "radfw"
	}
	t := c.formatTime(cfg, info.ModTime()).Format("20060102150405")
	c.reply(fmt.Sprintf("250-Listing %s\r\n type=%s;size=%d;modify=%s;perm=%s; %s\r\n250 End",
		virt, kind, info.Size(), t, perm, virt))
}

func (c *ftpConnSession) handleSIZE(arg string) {
	_, host, _, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot {
		c.reply("550 File not found")
		return
	}
	info, stErr := os.Stat(host)
	if stErr != nil || info.IsDir() {
		c.reply("550 Not a regular file")
		return
	}
	c.reply(fmt.Sprintf("213 %d", info.Size()))
}

func (c *ftpConnSession) handleMDTM(cfg FTPConfig, arg string) {
	_, host, _, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot {
		c.reply("550 File not found")
		return
	}
	info, stErr := os.Stat(host)
	if stErr != nil {
		c.reply("550 " + stErr.Error())
		return
	}
	c.reply("213 " + c.formatTime(cfg, info.ModTime()).Format("20060102150405"))
}

func (c *ftpConnSession) handleRETR(cfg FTPConfig, arg string) {
	virt, host, _, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot {
		c.reply("550 Permission denied or file not found")
		return
	}
	f, oErr := os.Open(host)
	if oErr != nil {
		c.reply("550 " + oErr.Error())
		return
	}
	defer func() { _ = f.Close() }()
	info, stErr := f.Stat()
	if stErr != nil || info.IsDir() {
		c.reply("550 Not a regular file")
		return
	}
	if c.restOffset > 0 {
		if _, sErr := f.Seek(c.restOffset, io.SeekStart); sErr != nil {
			c.reply("550 " + sErr.Error())
			return
		}
		c.restOffset = 0
	}

	c.reply("150 Opening data connection for " + virt)
	dc, dErr := c.openDataConn()
	if dErr != nil {
		c.reply("425 Can't open data connection: " + dErr.Error())
		return
	}
	defer func() { _ = dc.Close() }()

	var n int64
	var copyErr error
	if !c.binaryMode && cfg.SupportASCII {
		n, copyErr = copyWithRateLimit(dc, bufio.NewReader(f), c.user.DownMBps, true)
	} else {
		n, copyErr = copyWithRateLimit(dc, f, c.user.DownMBps, false)
	}
	if copyErr != nil {
		c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "DOWNLOAD_ERR", virt, n, copyErr.Error())
		c.reply("426 Transfer aborted: " + copyErr.Error())
		return
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "DOWNLOAD", virt, n, "ok")
	c.reply("226 Transfer complete")
}

func (c *ftpConnSession) handleSTOR(cfg FTPConfig, arg string, appendMode bool) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil {
		c.reply("550 " + err.Error())
		return
	}
	if isRoot || !writable {
		c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "UPLOAD_DENIED", virt, 0, "read-only share or root")
		c.reply("550 Permission denied: read-only directory")
		return
	}
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, oErr := os.OpenFile(host, flags, 0o664)
	if oErr != nil {
		c.reply("550 " + oErr.Error())
		return
	}
	if os.Geteuid() == 0 && c.user.UID > 0 {
		_ = f.Chown(c.user.UID, c.user.GID)
	}
	if c.restOffset > 0 && !appendMode {
		_, _ = f.Seek(c.restOffset, io.SeekStart)
		c.restOffset = 0
	}

	c.reply("150 Ok to send data")
	dc, dErr := c.openDataConn()
	if dErr != nil {
		_ = f.Close()
		c.reply("425 Can't open data connection: " + dErr.Error())
		return
	}
	n, copyErr := copyWithRateLimit(f, dc, c.user.UpMBps, false)
	_ = dc.Close()
	_ = f.Close()
	if copyErr != nil {
		c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "UPLOAD_ERR", virt, n, copyErr.Error())
		c.reply("426 Transfer aborted: " + copyErr.Error())
		return
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "UPLOAD", virt, n, "ok")
	c.reply("226 Transfer complete")
}

func (c *ftpConnSession) handleDELE(cfg FTPConfig, arg string) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot || !writable {
		c.reply("550 Permission denied")
		return
	}
	if strings.HasSuffix(virt, "/"+recycleDirName) {
		c.reply("550 Cannot delete recycle root")
		return
	}
	if err := os.Remove(host); err != nil {
		c.reply("550 " + err.Error())
		return
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "DELETE", virt, 0, "ok")
	c.reply("250 File deleted")
}

func (c *ftpConnSession) handleMKD(cfg FTPConfig, arg string) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot || !writable {
		c.reply("550 Permission denied")
		return
	}
	if err := os.Mkdir(host, 0o775); err != nil {
		c.reply("550 " + err.Error())
		return
	}
	if os.Geteuid() == 0 && c.user.UID > 0 {
		_ = os.Chown(host, c.user.UID, c.user.GID)
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "MKDIR", virt, 0, "ok")
	c.reply(fmt.Sprintf(`257 %q created`, virt))
}

func (c *ftpConnSession) handleRMD(cfg FTPConfig, arg string) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot || !writable {
		c.reply("550 Permission denied")
		return
	}
	// Protect share mountpoints themselves from removal.
	if strings.Count(strings.Trim(virt, "/"), "/") == 0 && c.user.RootBase == "" {
		c.reply("550 Cannot remove shared folder root")
		return
	}
	if err := os.Remove(host); err != nil {
		c.reply("550 " + err.Error())
		return
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "RMDIR", virt, 0, "ok")
	c.reply("250 Directory removed")
}

func (c *ftpConnSession) handleRNFR(arg string) {
	virt, host, writable, isRoot, err := c.resolveVirtual(arg)
	if err != nil || isRoot || !writable {
		c.reply("550 Permission denied")
		return
	}
	if _, stErr := os.Stat(host); stErr != nil {
		c.reply("550 " + stErr.Error())
		return
	}
	c.renameFrom = virt
	c.reply("350 Ready for RNTO")
}

func (c *ftpConnSession) handleRNTO(cfg FTPConfig, arg string) {
	if c.renameFrom == "" {
		c.reply("503 Send RNFR first")
		return
	}
	fromVirt := c.renameFrom
	c.renameFrom = ""
	_, fromHost, fromWritable, fromRoot, err := c.resolveVirtual(fromVirt)
	if err != nil || fromRoot || !fromWritable {
		c.reply("550 Permission denied on source")
		return
	}
	toVirt, toHost, toWritable, toRoot, err := c.resolveVirtual(arg)
	if err != nil || toRoot || !toWritable {
		c.reply("550 Permission denied on target")
		return
	}
	if err := os.Rename(fromHost, toHost); err != nil {
		c.reply("550 " + err.Error())
		return
	}
	c.srv.logTransfer(cfg, c.remoteIP, c.user.Username, "RENAME", fromVirt+" -> "+toVirt, 0, "ok")
	c.reply("250 Rename successful")
}

func (s *ftpServer) logTransfer(cfg FTPConfig, ip, user, action, target string, size int64, status string) {
	if !cfg.TransferLogEnabled || strings.TrimSpace(s.logPath) == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.logPath), 0o755)
	level := "INFO"
	if strings.Contains(action, "ERR") || strings.Contains(action, "DENIED") || strings.Contains(action, "FAIL") {
		level = "WARN"
	}
	line := fmt.Sprintf("[%s] %s ftp user=%s ip=%s action=%s path=%q bytes=%d status=%s\n",
		level, time.Now().UTC().Format(time.RFC3339), user, ip, action, target, size, status)
	f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return
	}
	_, _ = io.WriteString(f, line)
	_ = f.Close()
}

func copyWithRateLimit(dst io.Writer, src io.Reader, mbps float64, lfToCRLF bool) (int64, error) {
	buf := make([]byte, 32*1024)
	var total int64
	started := time.Now()
	bytesPerSec := mbps * 1024 * 1024

	for {
		n, rErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if lfToCRLF {
				chunk = slices.Replace(bytesExpandCRLF(chunk), 0, 0)
			}
			wN, wErr := dst.Write(chunk)
			total += int64(wN)
			if wErr != nil {
				return total, wErr
			}
			if bytesPerSec > 0 {
				expected := time.Duration(float64(total) / bytesPerSec * float64(time.Second))
				if elapsed := time.Since(started); expected > elapsed {
					time.Sleep(expected - elapsed)
				}
			}
		}
		if rErr == io.EOF {
			return total, nil
		}
		if rErr != nil {
			return total, rErr
		}
	}
}

func bytesExpandCRLF(in []byte) []byte {
	out := make([]byte, 0, len(in)+16)
	for i, b := range in {
		if b == '\n' && (i == 0 || in[i-1] != '\r') {
			out = append(out, '\r', '\n')
		} else {
			out = append(out, b)
		}
	}
	return out
}

func remoteIPOf(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

func localIPFromAddr(addr net.Addr) string {
	if addr == nil {
		return primaryLocalIPv4()
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil || host == "" || host == "::" || host == "0.0.0.0" {
		return primaryLocalIPv4()
	}
	return host
}

func loadFTPTLSConfig() (*tls.Config, error) {
	// Generate fallback ephemeral ECDSA certificate (used if runtime/md0 certs are absent).
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "puq-nas", Organization: []string{"PUQ-NAS Local CA"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	fallback, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
			for _, pair := range [][2]string{
				{runtime.DefaultRunFTPSCertPath, runtime.DefaultRunFTPSKeyPath},
				{"/mnt/md0/config/tls.crt", "/mnt/md0/config/tls.key"},
				{"/mnt/md0/config/tls/server.crt", "/mnt/md0/config/tls/server.key"},
			} {
				if cert, cErr := tls.LoadX509KeyPair(pair[0], pair[1]); cErr == nil {
					return &cert, nil
				}
			}
			return &fallback, nil
		},
	}, nil
}
