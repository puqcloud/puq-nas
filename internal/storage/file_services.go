// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	fileServicesVaultFile = "file-services.json"
	sftpHostKeyVaultFile  = "sftp-host-key.pem"

	smbRunDir      = "/run/puqnas/smb"
	smbConfPath    = "/run/puqnas/smb/smb.conf"
	smbPasswdPath  = "/run/puqnas/smb/smbpasswd"
	sftpRunDir     = "/run/puqnas/sftp"
	sftpRootDir    = "/run/puqnas/sftp-root"
	sftpHostKeyRun = "/run/puqnas/sftp/ssh_host_ed25519_key"
	sftpConfPath   = "/run/puqnas/sftp/sshd_config"
	nfsExportsPath = "/etc/exports"
	nfsExportRoot  = "/export"
)

// SMBConfig models Control Panel -> File Services -> SMB (no Aggregation Portal).
type SMBConfig struct {
	Enabled                  bool   `json:"enabled"`
	Workgroup                string `json:"workgroup"`
	DisallowPreviousVersions bool   `json:"disallow_previous_versions"`
	HideUnreadable           bool   `json:"hide_unreadable"`
	TransferLogEnabled       bool   `json:"transfer_log_enabled"`
	WSDiscoveryEnabled       bool   `json:"ws_discovery_enabled"`
	MinProtocol              string `json:"min_protocol"`         // "SMB2" | "SMB2_10" | "SMB3"
	MaxProtocol              string `json:"max_protocol"`         // "SMB2" | "SMB3"
	TransportEncryption      string `json:"transport_encryption"` // "auto" | "desired" | "required" | "off"
	ServerSigning            string `json:"server_signing"`       // "default" | "desired" | "required" | "disabled"
	OpportunisticLocking     bool   `json:"opportunistic_locking"`
	EnableSMB2Leases         bool   `json:"enable_smb2_leases"`
	EnableDurableHandles     bool   `json:"enable_durable_handles"`
	EnableACLXattr           bool   `json:"enable_acl_xattr,omitempty"`
	EnableNTLMv1             bool   `json:"enable_ntlmv1"`
	EnableMacOSFruit         bool   `json:"enable_macos_fruit"`
	DisableBtrfsFastClone    bool   `json:"disable_btrfs_fast_clone,omitempty"`
}

// NFSConfig models Control Panel -> File Services -> NFS.
type NFSConfig struct {
	Enabled               bool   `json:"enabled"`
	MaxProtocol           string `json:"max_protocol"` // "NFSv3" | "NFSv4" | "NFSv4.1"
	ApplyDefaultUnixPerms bool   `json:"apply_default_unix_perms"`
	CustomPorts           bool   `json:"custom_ports"`
	StatdPort             int    `json:"statd_port"`
	LockdPort             int    `json:"lockd_port"`
	ReadPacketKB          int    `json:"read_packet_kb"`
	WritePacketKB         int    `json:"write_packet_kb"`
	NFSv4Domain           string `json:"nfsv4_domain"`
}

// FTPConfig models Control Panel -> File Services -> FTP / FTPS.
type FTPConfig struct {
	Enabled                bool              `json:"enabled"`
	FTPsEnabled            bool              `json:"ftps_enabled"`
	TimeoutSec             int               `json:"timeout_sec"`
	Port                   int               `json:"port"`
	UseDefaultPasvRange    bool              `json:"use_default_pasv_range"`
	PasvMinPort            int               `json:"pasv_min_port"`
	PasvMaxPort            int               `json:"pasv_max_port"`
	ReportExternalIP       bool              `json:"report_external_ip"`
	ExternalIP             string            `json:"external_ip"`
	EnableFXP              bool              `json:"enable_fxp"`
	SupportASCII           bool              `json:"support_ascii"`
	UTF8Mode               string            `json:"utf8_mode"`    // "auto" | "force" | "disable"
	TimeDisplay            string            `json:"time_display"` // "utc" | "local"
	MaxConnectionsPerIP    int               `json:"max_connections_per_ip"`
	MaxConnections         int               `json:"max_connections"`
	TransferLogEnabled     bool              `json:"transfer_log_enabled"`
	ChangeUserRootsEnabled bool              `json:"change_user_roots_enabled"`
	UserRootOverrides      map[string]string `json:"user_root_overrides,omitempty"`
	AnonymousEnabled       bool              `json:"anonymous_enabled"`
	AnonymousRootShare     string            `json:"anonymous_root_share"`
	ApplyDefaultUnixPerms  bool              `json:"apply_default_unix_perms"`
}

// SFTPConfig models Control Panel -> File Services -> FTP -> SFTP section.
type SFTPConfig struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}

// RsyncConfig models Control Panel -> File Services -> rsync (TASK-043).
type RsyncConfig struct {
	Enabled        bool `json:"enabled"`
	Port           int  `json:"port"`
	SSHEnabled     bool `json:"ssh_enabled"`
	MaxConnections int  `json:"max_connections"`
	BWLimitKBps    int  `json:"bw_limit_kbps"`
	UseChroot      bool `json:"use_chroot"`
}

// FileServicesConfig stores SMB, NFS, FTP/FTPS, SFTP, and rsync configuration in vault.luks.
type FileServicesConfig struct {
	SMB   SMBConfig   `json:"smb"`
	NFS   NFSConfig   `json:"nfs"`
	FTP   FTPConfig   `json:"ftp"`
	SFTP  SFTPConfig  `json:"sftp"`
	Rsync RsyncConfig `json:"rsync"`
}

// ServiceRuntimeStatus reports live running state of one protocol daemon.
type ServiceRuntimeStatus struct {
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
	Port      int    `json:"port,omitempty"`
	Detail    string `json:"detail,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// FileServicesStatus combines saved configuration with live daemon states and connection metadata.
type FileServicesStatus struct {
	Config    FileServicesConfig              `json:"config"`
	Hostname  string                          `json:"hostname"`
	IPv4Addrs []string                        `json:"ipv4_addrs"`
	Status    map[string]ServiceRuntimeStatus `json:"status"`
}

type managedProc struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	done    chan struct{}
	stopCh  chan struct{}
	logFile *os.File
	wantRun bool
	gen     uint64
}

func (p *managedProc) running() bool {
	p.mu.Lock()
	cmd := p.cmd
	done := p.done
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil || done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return cmd.Process.Signal(syscall.Signal(0)) == nil
	}
}

func spawnIsolatedDaemon(bin string, args []string, logPath string) (*exec.Cmd, *os.File, error) {
	var lf *os.File
	var outWriter io.Writer = io.Discard
	if logPath != "" {
		_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640); err == nil {
			lf = f
			outWriter = f
		}
	}
	cmd := exec.Command(bin, args...)
	// Isolate child into its own process group so daemons that send signals to
	// their pgrp on shutdown (e.g. kill(0, SIGTERM)) never affect puqnasd/services.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = outWriter
	cmd.Stderr = outWriter
	if err := cmd.Start(); err != nil {
		if lf != nil {
			_ = lf.Close()
		}
		return nil, nil, err
	}
	return cmd, lf, nil
}

func (p *managedProc) startOrReload(bin string, args []string, logPath string) error {
	if p.running() {
		p.mu.Lock()
		cmd := p.cmd
		p.mu.Unlock()
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGHUP)
			return nil
		}
	}

	argsCopy := append([]string(nil), args...)
	cmd, lf, err := spawnIsolatedDaemon(bin, argsCopy, logPath)
	if err != nil {
		return err
	}

	done := make(chan struct{})
	stopCh := make(chan struct{})
	p.mu.Lock()
	if p.stopCh != nil {
		select {
		case <-p.stopCh:
		default:
			close(p.stopCh)
		}
	}
	p.gen++
	myGen := p.gen
	p.wantRun = true
	p.cmd = cmd
	p.done = done
	p.stopCh = stopCh
	p.logFile = lf
	p.mu.Unlock()

	go p.superviseLoop(myGen, bin, argsCopy, logPath, cmd, lf, done, stopCh)

	time.Sleep(120 * time.Millisecond)
	return nil
}

func (p *managedProc) superviseLoop(
	myGen uint64,
	bin string,
	args []string,
	logPath string,
	curCmd *exec.Cmd,
	curLF *os.File,
	curDone chan struct{},
	stopCh chan struct{},
) {
	for {
		_ = curCmd.Wait()
		close(curDone)
		if curLF != nil {
			_ = curLF.Close()
		}

		p.mu.Lock()
		shouldRespawn := p.wantRun && p.gen == myGen
		p.mu.Unlock()
		if !shouldRespawn {
			return
		}

		select {
		case <-stopCh:
			return
		case <-time.After(1 * time.Second):
		}

		p.mu.Lock()
		if !p.wantRun || p.gen != myGen {
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()

		nextCmd, nextLF, err := spawnIsolatedDaemon(bin, args, logPath)
		if err != nil {
			select {
			case <-stopCh:
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}
		nextDone := make(chan struct{})
		p.mu.Lock()
		if !p.wantRun || p.gen != myGen {
			p.mu.Unlock()
			if nextCmd.Process != nil && nextCmd.Process.Pid > 1 {
				_ = syscall.Kill(-nextCmd.Process.Pid, syscall.SIGTERM)
			}
			_ = nextCmd.Wait()
			if nextLF != nil {
				_ = nextLF.Close()
			}
			return
		}
		p.cmd = nextCmd
		p.done = nextDone
		p.logFile = nextLF
		p.mu.Unlock()

		curCmd = nextCmd
		curLF = nextLF
		curDone = nextDone
	}
}

func (p *managedProc) stop() {
	p.mu.Lock()
	p.wantRun = false
	p.gen++
	stopCh := p.stopCh
	p.stopCh = nil
	cmd := p.cmd
	done := p.done
	p.mu.Unlock()

	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 1 {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			if pid > 1 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			select {
			case <-done:
			case <-time.After(1 * time.Second):
			}
		}
	}
	p.mu.Lock()
	if p.logFile != nil {
		_ = p.logFile.Close()
		p.logFile = nil
	}
	p.cmd = nil
	p.done = nil
	p.mu.Unlock()
}

type fileServicesRuntime struct {
	smbProc   managedProc
	sftpProc  managedProc
	rsyncProc managedProc
	rpcProc   managedProc
	statProc managedProc
	mntProc  managedProc
	ftpSrv   *ftpServer
	ftpPort  int
	nfsSig   string
	wsddSrv  *wsddServer
	mdnsSrv  *mdnsServer
	lastErr  map[string]string
}

func (m *Manager) ensureFSRuntimeLocked() *fileServicesRuntime {
	if m.fsRuntime == nil {
		m.fsRuntime = &fileServicesRuntime{
			lastErr: make(map[string]string),
		}
	}
	return m.fsRuntime
}

// DefaultFileServicesConfig returns sensible clean defaults matching TASK-007.
func DefaultFileServicesConfig() FileServicesConfig {
	return FileServicesConfig{
		SMB: SMBConfig{
			Enabled:              false,
			Workgroup:            "WORKGROUP",
			WSDiscoveryEnabled:   true,
			MinProtocol:          "SMB2_10",
			MaxProtocol:          "SMB3",
			TransportEncryption:  "auto",
			ServerSigning:        "default",
			OpportunisticLocking: true,
			EnableSMB2Leases:     true,
		},
		NFS: NFSConfig{
			Enabled:               false,
			MaxProtocol:           "NFSv4.1",
			ApplyDefaultUnixPerms: true,
			StatdPort:             662,
			LockdPort:             32803,
			ReadPacketKB:          32,
			WritePacketKB:         32,
		},
		FTP: FTPConfig{
			Enabled:               false,
			FTPsEnabled:           false,
			TimeoutSec:            300,
			Port:                  21,
			UseDefaultPasvRange:   true,
			PasvMinPort:           55536,
			PasvMaxPort:           55899,
			UTF8Mode:              "auto",
			TimeDisplay:           "utc",
			ApplyDefaultUnixPerms: true,
		},
		SFTP: SFTPConfig{
			Enabled: false,
			Port:    2222,
		},
		Rsync: RsyncConfig{
			Enabled:        false,
			Port:           873,
			SSHEnabled:     false,
			MaxConnections: 10,
			BWLimitKBps:    0,
			UseChroot:      true,
		},
	}
}

func normalizeFileServicesConfig(cfg *FileServicesConfig) error {
	def := DefaultFileServicesConfig()

	cfg.SMB.Workgroup = strings.TrimSpace(cfg.SMB.Workgroup)
	if cfg.SMB.Workgroup == "" {
		cfg.SMB.Workgroup = def.SMB.Workgroup
	}
	if len(cfg.SMB.Workgroup) > 15 || strings.ContainsAny(cfg.SMB.Workgroup, " \t\r\n/\\[]") {
		return errors.New("SMB workgroup must be 1-15 valid characters")
	}
	if !slices.Contains([]string{"SMB2", "SMB2_10", "SMB3"}, cfg.SMB.MinProtocol) {
		cfg.SMB.MinProtocol = def.SMB.MinProtocol
	}
	if !slices.Contains([]string{"SMB2", "SMB3"}, cfg.SMB.MaxProtocol) {
		cfg.SMB.MaxProtocol = def.SMB.MaxProtocol
	}
	if !slices.Contains([]string{"auto", "desired", "required", "off"}, cfg.SMB.TransportEncryption) {
		cfg.SMB.TransportEncryption = def.SMB.TransportEncryption
	}
	if !slices.Contains([]string{"default", "desired", "required", "disabled"}, cfg.SMB.ServerSigning) {
		cfg.SMB.ServerSigning = def.SMB.ServerSigning
	}

	if !slices.Contains([]string{"NFSv3", "NFSv4", "NFSv4.1"}, cfg.NFS.MaxProtocol) {
		cfg.NFS.MaxProtocol = def.NFS.MaxProtocol
	}
	if cfg.NFS.StatdPort == 0 {
		cfg.NFS.StatdPort = def.NFS.StatdPort
	}
	if cfg.NFS.LockdPort == 0 {
		cfg.NFS.LockdPort = def.NFS.LockdPort
	}
	if cfg.NFS.CustomPorts {
		if cfg.NFS.StatdPort < 1 || cfg.NFS.StatdPort > 65535 || cfg.NFS.LockdPort < 1 || cfg.NFS.LockdPort > 65535 {
			return errors.New("custom NFS statd/nlockmgr ports must be between 1 and 65535")
		}
	}
	if !slices.Contains([]int{4, 8, 16, 32, 64}, cfg.NFS.ReadPacketKB) {
		cfg.NFS.ReadPacketKB = def.NFS.ReadPacketKB
	}
	if !slices.Contains([]int{4, 8, 16, 32, 64}, cfg.NFS.WritePacketKB) {
		cfg.NFS.WritePacketKB = def.NFS.WritePacketKB
	}
	cfg.NFS.NFSv4Domain = strings.TrimSpace(cfg.NFS.NFSv4Domain)

	if cfg.FTP.TimeoutSec == 0 {
		cfg.FTP.TimeoutSec = def.FTP.TimeoutSec
	}
	if cfg.FTP.TimeoutSec < 1 || cfg.FTP.TimeoutSec > 7200 {
		return errors.New("FTP timeout must be between 1 and 7200 seconds")
	}
	if cfg.FTP.Port == 0 {
		cfg.FTP.Port = def.FTP.Port
	}
	if cfg.FTP.Port < 1 || cfg.FTP.Port > 65535 {
		return errors.New("FTP port must be between 1 and 65535")
	}
	if cfg.FTP.UseDefaultPasvRange {
		cfg.FTP.PasvMinPort = 55536
		cfg.FTP.PasvMaxPort = 55899
	}
	if cfg.Rsync.Port == 0 {
		cfg.Rsync.Port = def.Rsync.Port
	}
	if cfg.Rsync.Port < 1 || cfg.Rsync.Port > 65535 {
		return errors.New("rsync port must be between 1 and 65535")
	}
	if cfg.Rsync.MaxConnections < 0 {
		cfg.Rsync.MaxConnections = 0
	}
	if cfg.Rsync.BWLimitKBps < 0 {
		cfg.Rsync.BWLimitKBps = 0
	} else {
		if cfg.FTP.PasvMinPort < 1024 || cfg.FTP.PasvMaxPort > 65535 || cfg.FTP.PasvMinPort > cfg.FTP.PasvMaxPort {
			return errors.New("passive FTP port range must be valid within 1024-65535")
		}
	}
	cfg.FTP.ExternalIP = strings.TrimSpace(cfg.FTP.ExternalIP)
	if cfg.FTP.ReportExternalIP && cfg.FTP.ExternalIP != "" && net.ParseIP(cfg.FTP.ExternalIP) == nil {
		return fmt.Errorf("invalid external IP %q", cfg.FTP.ExternalIP)
	}
	if !slices.Contains([]string{"auto", "force", "disable"}, cfg.FTP.UTF8Mode) {
		cfg.FTP.UTF8Mode = def.FTP.UTF8Mode
	}
	if !slices.Contains([]string{"utc", "local"}, cfg.FTP.TimeDisplay) {
		cfg.FTP.TimeDisplay = def.FTP.TimeDisplay
	}
	if cfg.FTP.MaxConnections < 0 || cfg.FTP.MaxConnectionsPerIP < 0 {
		return errors.New("FTP connection limits cannot be negative")
	}
	cfg.FTP.AnonymousRootShare = strings.TrimSpace(cfg.FTP.AnonymousRootShare)

	if cfg.SFTP.Port == 0 {
		cfg.SFTP.Port = def.SFTP.Port
	}
	if cfg.SFTP.Port < 1 || cfg.SFTP.Port > 65535 {
		return errors.New("SFTP port must be between 1 and 65535")
	}
	if (cfg.FTP.Enabled || cfg.FTP.FTPsEnabled) && cfg.SFTP.Enabled && cfg.FTP.Port == cfg.SFTP.Port {
		return errors.New("FTP and SFTP cannot use the same port")
	}
	return nil
}

// GetFileServicesConfig loads File Services configuration from vault.luks (or returns defaults).
func (m *Manager) GetFileServicesConfig() (FileServicesConfig, error) {
	cfg := DefaultFileServicesConfig()
	if m.rt == nil {
		return cfg, nil
	}
	data, err := m.rt.ReadVaultFile(fileServicesVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "locked") {
			return cfg, nil
		}
		return cfg, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return DefaultFileServicesConfig(), fmt.Errorf("parse %s: %w", fileServicesVaultFile, err)
		}
	}
	_ = normalizeFileServicesConfig(&cfg)
	return cfg, nil
}

// GetFileServicesStatus returns saved config plus live running state of SMB, WSD, NFS, FTP, and SFTP.
func (m *Manager) GetFileServicesStatus() (FileServicesStatus, error) {
	cfg, err := m.GetFileServicesConfig()
	if err != nil {
		return FileServicesStatus{}, err
	}
	hostname := "puq-nas"
	if h, hErr := os.Hostname(); hErr == nil && strings.TrimSpace(h) != "" {
		hostname = strings.TrimSpace(h)
	}

	m.fsMu.Lock()
	fr := m.ensureFSRuntimeLocked()
	fsRole := m.fsRole
	filesPeerSock := m.filesPeerSock
	smbRunning := fr.smbProc.running()
	wsddRunning := fr.wsddSrv != nil
	ftpRunning := fr.ftpSrv != nil
	sftpRunning := fr.sftpProc.running()
	rsyncRunning := fr.rsyncProc.running()
	nfsRunning := fr.mntProc.running() && fr.rpcProc.running()
	errCopy := make(map[string]string, len(fr.lastErr))
	for k, v := range fr.lastErr {
		errCopy[k] = v
	}
	m.fsMu.Unlock()

	if fsRole == "core" && filesPeerSock != "" {
		if peerWSDD, peerFTP, peerWSDDErr, peerFTPErr, ok := queryFilesPeerStatus(filesPeerSock); ok {
			wsddRunning = peerWSDD
			ftpRunning = peerFTP
			errCopy["wsdd"] = peerWSDDErr
			errCopy["ftp"] = peerFTPErr
		}
	}

	ftpDetail := "disabled"
	if cfg.FTP.Enabled && cfg.FTP.FTPsEnabled {
		ftpDetail = "FTP + Explicit FTPS"
	} else if cfg.FTP.FTPsEnabled {
		ftpDetail = "Explicit FTPS only"
	} else if cfg.FTP.Enabled {
		ftpDetail = "FTP (unencrypted)"
	}

	status := map[string]ServiceRuntimeStatus{
		"smb": {
			Enabled:   cfg.SMB.Enabled,
			Running:   smbRunning,
			Port:      445,
			Detail:    fmt.Sprintf("Workgroup %s (%s-%s)", cfg.SMB.Workgroup, cfg.SMB.MinProtocol, cfg.SMB.MaxProtocol),
			LastError: errCopy["smb"],
		},
		"wsdd": {
			Enabled:   cfg.SMB.Enabled && cfg.SMB.WSDiscoveryEnabled,
			Running:   wsddRunning,
			Port:      3702,
			Detail:    "WS-Discovery LAN announcement",
			LastError: errCopy["wsdd"],
		},
		"nfs": {
			Enabled:   cfg.NFS.Enabled,
			Running:   nfsRunning,
			Port:      2049,
			Detail:    "Max " + cfg.NFS.MaxProtocol,
			LastError: errCopy["nfs"],
		},
		"ftp": {
			Enabled:   cfg.FTP.Enabled || cfg.FTP.FTPsEnabled,
			Running:   ftpRunning,
			Port:      cfg.FTP.Port,
			Detail:    ftpDetail,
			LastError: errCopy["ftp"],
		},
		"sftp": {
			Enabled:   cfg.SFTP.Enabled,
			Running:   sftpRunning,
			Port:      cfg.SFTP.Port,
			Detail:    "OpenSSH internal-sftp chroot",
			LastError: errCopy["sftp"],
		},
		"rsync": {
			Enabled:   cfg.Rsync.Enabled,
			Running:   rsyncRunning,
			Port:      cfg.Rsync.Port,
			Detail:    "rsync daemon",
			LastError: errCopy["rsync"],
		},
	}

	return FileServicesStatus{
		Config:    cfg,
		Hostname:  hostname,
		IPv4Addrs: collectNonLoopbackIPv4s(),
		Status:    status,
	}, nil
}

// UpdateFileServicesConfig validates and persists File Services config and immediately reconciles live daemons.
func (m *Manager) UpdateFileServicesConfig(req FileServicesConfig) (FileServicesStatus, error) {
	if err := normalizeFileServicesConfig(&req); err != nil {
		return FileServicesStatus{}, err
	}
	if m.rt != nil {
		raw, err := json.MarshalIndent(req, "", "  ")
		if err != nil {
			return FileServicesStatus{}, err
		}
		if err := m.rt.WriteVaultFile(fileServicesVaultFile, append(raw, '\n')); err != nil {
			return FileServicesStatus{}, err
		}
	}
	if err := m.ReconcileFileServices(); err != nil {
		return FileServicesStatus{}, err
	}
	return m.GetFileServicesStatus()
}

// ControlFileServices starts or stops one or more file sharing services ("smb", "nfs", "ftp", "ftps", "sftp")
// by updating persisted configuration and reconciling live daemons immediately.
func (m *Manager) ControlFileServices(action string, services []string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "start" && act != "stop" {
		return "", fmt.Errorf("unsupported service action %q (want start or stop)", action)
	}
	if len(services) == 0 {
		return "", errors.New("at least one service must be selected")
	}
	enable := act == "start"
	cfg, err := m.GetFileServicesConfig()
	if err != nil {
		return "", err
	}
	var applied []string
	for _, svcName := range services {
		switch strings.ToLower(strings.TrimSpace(svcName)) {
		case "smb":
			cfg.SMB.Enabled = enable
			applied = append(applied, "SMB")
		case "nfs":
			cfg.NFS.Enabled = enable
			applied = append(applied, "NFS")
		case "ftp":
			cfg.FTP.Enabled = enable
			applied = append(applied, "FTP")
		case "ftps":
			cfg.FTP.FTPsEnabled = enable
			applied = append(applied, "FTPS")
		case "sftp":
			cfg.SFTP.Enabled = enable
			applied = append(applied, "SFTP")
		default:
			return "", fmt.Errorf("unsupported file service %q", svcName)
		}
	}
	st, err := m.UpdateFileServicesConfig(cfg)
	if err != nil {
		return "", err
	}
	verb := "Stopped"
	if enable {
		verb = "Started"
	}
	var stateParts []string
	for _, key := range []string{"smb", "nfs", "ftp", "sftp"} {
		if s, ok := st.Status[key]; ok {
			stateParts = append(stateParts, fmt.Sprintf("%s(enabled=%v,running=%v)", strings.ToUpper(key), s.Enabled, s.Running))
		}
	}
	return fmt.Sprintf("%s [%s]. Current status: %s", verb, strings.Join(applied, ", "), strings.Join(stateParts, "; ")), nil
}

// ReconcileFileServices synchronizes OS accounts, POSIX ACLs, smb.conf/smbd/wsdd, /etc/exports/nfsd,
// SFTP chroots/sshd, and the embedded FTP/FTPS server with current vault state.
// SetFileServicesRole restricts ReconcileFileServices to "core" (SMB/NFS/SFTP/rsync), "files" (FTP/mDNS/WSDD), or "" (all).
func (m *Manager) SetFileServicesRole(role string) {
	m.fsMu.Lock()
	m.fsRole = strings.TrimSpace(role)
	m.fsMu.Unlock()
}

// SetFilesPeerSocket configures the Unix socket path of 08-files for cross-service reconcile and status queries.
func (m *Manager) SetFilesPeerSocket(sock string) {
	m.fsMu.Lock()
	m.filesPeerSock = strings.TrimSpace(sock)
	m.fsMu.Unlock()
}

// FilesPeerRuntimeStatus reports live running and error state of FTP/FTPS, mDNS, and WS-Discovery on 08-files.
func (m *Manager) FilesPeerRuntimeStatus() map[string]any {
	m.fsMu.Lock()
	fr := m.ensureFSRuntimeLocked()
	wsddRunning := fr.wsddSrv != nil
	ftpRunning := fr.ftpSrv != nil
	wsddErr := fr.lastErr["wsdd"]
	ftpErr := fr.lastErr["ftp"]
	m.fsMu.Unlock()
	return map[string]any{
		"wsdd_running": wsddRunning,
		"ftp_running":  ftpRunning,
		"wsdd_error":   wsddErr,
		"ftp_error":    ftpErr,
	}
}

func queryFilesPeerStatus(sock string) (wsddRunning, ftpRunning bool, wsddErr, ftpErr string, ok bool) {
	c := svc.NewUnixHTTPClient(sock, 350*time.Millisecond)
	res, err := c.Get("http://unix/internal/v1/files/status")
	if err != nil {
		return false, false, "", "", false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return false, false, "", "", false
	}
	var out struct {
		WSDDRunning bool   `json:"wsdd_running"`
		FTPRunning  bool   `json:"ftp_running"`
		WSDDError   string `json:"wsdd_error"`
		FTPError    string `json:"ftp_error"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 16*1024)).Decode(&out) != nil {
		return false, false, "", "", false
	}
	return out.WSDDRunning, out.FTPRunning, out.WSDDError, out.FTPError, true
}

func notifyFilesPeerReconcile(sock string) {
	c := svc.NewUnixHTTPClient(sock, 2*time.Second)
	res, err := c.Post("http://unix/internal/v1/files/reconcile", "application/json", nil)
	if err == nil {
		_ = res.Body.Close()
	}
}

func (m *Manager) ReconcileFileServices() error {
	if m.rt == nil {
		return nil
	}
	cfg, err := m.GetFileServicesConfig()
	if err != nil {
		return err
	}

	m.fsMu.Lock()
	fsRole := m.fsRole
	filesPeerSock := m.filesPeerSock
	m.fsMu.Unlock()

	hostname := "puq-nas"
	if h, hErr := os.Hostname(); hErr == nil && strings.TrimSpace(h) != "" {
		hostname = strings.TrimSpace(h)
	}

	if fsRole == "files" {
		m.fsMu.Lock()
		defer m.fsMu.Unlock()
		fr := m.ensureFSRuntimeLocked()
		fr.lastErr = make(map[string]string)
		if wErr := m.reconcileWSDD(fr, cfg.SMB, hostname); wErr != nil {
			fr.lastErr["wsdd"] = wErr.Error()
		}
		if mErr := m.reconcileMDNS(fr, cfg, hostname); mErr != nil && fr.lastErr["wsdd"] == "" {
			fr.lastErr["wsdd"] = "mDNS: " + mErr.Error()
		}
		if pErr := m.reconcileFTP(fr, cfg.FTP); pErr != nil {
			fr.lastErr["ftp"] = pErr.Error()
		}
		return nil
	}

	users, groups, err := m.rt.IdentitySnapshot()
	if err != nil {
		return nil
	}
	folders, _ := m.ListSharedFolders()

	locCfg, _ := m.loadLocationsConfig()
	var homesParent string
	if locCfg.UserHomeEnabled && locCfg.Roles[RoleUserHome] != "" {
		if vol, vErr := m.resolveTargetVolume(locCfg.Roles[RoleUserHome]); vErr == nil && vol.Mounted {
			if p, pErr := ensureRoleDir(vol.MountPath, "@homes"); pErr == nil {
				homesParent = p
				for _, u := range users {
					if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(time.Now().UTC()) {
						continue
					}
					_, _, _ = m.SyncUserHomeSubvolume(u.Username, u.UID, 1001, 0)
				}
			}
		}
	}

	m.fsMu.Lock()
	fr := m.ensureFSRuntimeLocked()
	fr.lastErr = make(map[string]string)

	if os.Geteuid() == 0 {
		m.syncSystemAccountFiles(users, groups)
	}
	_ = m.SyncAllSharedFolderACLs()

	if os.Geteuid() == 0 {
		if sErr := m.reconcileSMB(fr, cfg.SMB, hostname, folders, users, groups, locCfg.UserHomeEnabled, homesParent); sErr != nil {
			fr.lastErr["smb"] = sErr.Error()
		}
		if nErr := m.reconcileNFS(fr, cfg.NFS, folders); nErr != nil {
			fr.lastErr["nfs"] = nErr.Error()
		}
		if fErr := m.reconcileSFTP(fr, cfg.SFTP, folders, users, groups, locCfg.UserHomeEnabled, homesParent); fErr != nil {
			fr.lastErr["sftp"] = fErr.Error()
		}
		if rErr := m.reconcileRsync(fr, cfg.Rsync, folders, users, groups); rErr != nil {
			fr.lastErr["rsync"] = rErr.Error()
		}
	}

	if fsRole != "core" {
		if wErr := m.reconcileWSDD(fr, cfg.SMB, hostname); wErr != nil {
			fr.lastErr["wsdd"] = wErr.Error()
		}
		if mErr := m.reconcileMDNS(fr, cfg, hostname); mErr != nil && fr.lastErr["wsdd"] == "" {
			fr.lastErr["wsdd"] = "mDNS: " + mErr.Error()
		}
		if pErr := m.reconcileFTP(fr, cfg.FTP); pErr != nil {
			fr.lastErr["ftp"] = pErr.Error()
		}
	}
	m.fsMu.Unlock()

	if fsRole == "core" && filesPeerSock != "" {
		go notifyFilesPeerReconcile(filesPeerSock)
	}

	return nil
}

// ShutdownFileServices gracefully stops managed FTP/FTPS, WS-Discovery, mDNS, SMB, NFS, and SFTP daemons.
func (m *Manager) ShutdownFileServices() {
	m.fsMu.Lock()
	defer m.fsMu.Unlock()
	if m.fsRuntime == nil {
		return
	}
	fr := m.fsRuntime
	if fr.ftpSrv != nil {
		fr.ftpSrv.stop()
		fr.ftpSrv = nil
	}
	if fr.wsddSrv != nil {
		fr.wsddSrv.stop()
		fr.wsddSrv = nil
	}
	if fr.mdnsSrv != nil {
		fr.mdnsSrv.stop()
		fr.mdnsSrv = nil
	}
	fr.smbProc.stop()
	fr.sftpProc.stop()
	fr.rsyncProc.stop()
	_ = unmountUnderPrefix(sftpRootDir)
	stopNFSDaemons(fr)
}

func (m *Manager) resolveUserHomeMount(u runtime.IdentityUser) (bool, string) {
	if u.Username == "" || u.Username == "guest" {
		return false, ""
	}
	locCfg, err := m.loadLocationsConfig()
	if err != nil || !locCfg.UserHomeEnabled {
		return false, ""
	}
	volID := locCfg.Roles[RoleUserHome]
	if volID == "" {
		return false, ""
	}
	vol, err := m.resolveTargetVolume(volID)
	if err != nil || !vol.Mounted {
		return false, ""
	}
	_, homePath, sErr := m.SyncUserHomeSubvolume(u.Username, u.UID, 1001, 0)
	if sErr != nil || homePath == "" {
		return false, ""
	}
	return true, homePath
}

func (m *Manager) reconcileFTP(fr *fileServicesRuntime, cfg FTPConfig) error {
	want := cfg.Enabled || cfg.FTPsEnabled
	if !want {
		if fr.ftpSrv != nil {
			fr.ftpSrv.stop()
			fr.ftpSrv = nil
			fr.ftpPort = 0
		}
		return nil
	}
	if fr.ftpSrv != nil && fr.ftpPort == cfg.Port {
		fr.ftpSrv.updateConfig(cfg)
		return nil
	}
	if fr.ftpSrv != nil {
		fr.ftpSrv.stop()
		fr.ftpSrv = nil
		fr.ftpPort = 0
	}
	srv, err := startFTPServer(m, cfg, fmt.Sprintf(":%d", cfg.Port), defaultFTPLogPath)
	if err != nil {
		return err
	}
	fr.ftpSrv = srv
	fr.ftpPort = cfg.Port
	return nil
}

func (m *Manager) reconcileWSDD(fr *fileServicesRuntime, cfg SMBConfig, hostname string) error {
	want := cfg.Enabled && cfg.WSDiscoveryEnabled
	if !want {
		if fr.wsddSrv != nil {
			fr.wsddSrv.stop()
			fr.wsddSrv = nil
		}
		return nil
	}
	if fr.wsddSrv != nil {
		fr.wsddSrv.updateIdentity(hostname, cfg.Workgroup)
		return nil
	}
	srv, err := startWSDDServer(hostname, cfg.Workgroup)
	if err != nil {
		return err
	}
	fr.wsddSrv = srv
	return nil
}

func (m *Manager) reconcileMDNS(fr *fileServicesRuntime, cfg FileServicesConfig, hostname string) error {
	mCfg := mdnsServiceConfig{
		SMBEnabled:  cfg.SMB.Enabled,
		NFSEnabled:  cfg.NFS.Enabled,
		FTPEnabled:  cfg.FTP.Enabled || cfg.FTP.FTPsEnabled,
		FTPPort:     cfg.FTP.Port,
		SFTPEnabled: cfg.SFTP.Enabled,
		SFTPPort:    cfg.SFTP.Port,
	}
	if !mCfg.anyEnabled() {
		if fr.mdnsSrv != nil {
			fr.mdnsSrv.stop()
			fr.mdnsSrv = nil
		}
		return nil
	}
	if fr.mdnsSrv != nil {
		fr.mdnsSrv.update(hostname, mCfg)
		return nil
	}
	srv, err := startMDNSServer(hostname, mCfg)
	if err != nil {
		return err
	}
	fr.mdnsSrv = srv
	return nil
}

func (m *Manager) reconcileSMB(
	fr *fileServicesRuntime,
	cfg SMBConfig,
	hostname string,
	folders []SharedFolderView,
	users []runtime.IdentityUser,
	groups []runtime.IdentityGroup,
	userHomeEnabled bool,
	homesParent string,
) error {
	if !cfg.Enabled {
		fr.smbProc.stop()
		return nil
	}
	if _, err := exec.LookPath("smbd"); err != nil {
		return errors.New("smbd binary not installed in OS image")
	}
	for _, dir := range []string{
		smbRunDir,
		filepath.Join(smbRunDir, "lock"),
		filepath.Join(smbRunDir, "state"),
		filepath.Join(smbRunDir, "cache"),
		filepath.Join(smbRunDir, "private"),
		filepath.Join(smbRunDir, "ncalrpc"),
		"/var/log/puqnas",
		"/var/log/samba",
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	_ = os.Chmod(filepath.Join(smbRunDir, "private"), 0o700)
	_ = os.Chmod(filepath.Join(smbRunDir, "ncalrpc", "np"), 0o700)

	smbPasswd := buildSMBPasswdContent(users)
	if err := writeFileAtomic(smbPasswdPath, []byte(smbPasswd), 0o600); err != nil {
		return err
	}
	conf := buildSMBConf(cfg, hostname, folders, users, groups, userHomeEnabled, homesParent)
	if err := writeFileAtomic(smbConfPath, []byte(conf), 0o644); err != nil {
		return err
	}
	return fr.smbProc.startOrReload("smbd", []string{"-F", "--no-process-group", "-s", smbConfPath}, "/var/log/puqnas/smb.log")
}

func buildSMBPasswdContent(users []runtime.IdentityUser) string {
	var sb strings.Builder
	now := time.Now().UTC().Unix()
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(time.Now().UTC()) {
			continue
		}
		if len(u.NTHash) != 32 {
			continue
		}
		lm := "XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"
		sb.WriteString(fmt.Sprintf("%s:%d:%s:%s:[U          ]:LCT-%08X:\n",
			u.Username, u.UID, lm, strings.ToUpper(u.NTHash), uint32(now)))
	}
	return sb.String()
}

func buildSMBConf(
	cfg SMBConfig,
	hostname string,
	folders []SharedFolderView,
	users []runtime.IdentityUser,
	groups []runtime.IdentityGroup,
	userHomeEnabled bool,
	homesParent string,
) string {
	return buildSMBConfWithInterfaces(cfg, hostname, folders, users, groups, userHomeEnabled, homesParent, collectActiveSMBInterfaceNames())
}

func buildSMBConfWithInterfaces(
	cfg SMBConfig,
	hostname string,
	folders []SharedFolderView,
	users []runtime.IdentityUser,
	groups []runtime.IdentityGroup,
	userHomeEnabled bool,
	homesParent string,
	lanIfaces []string,
) string {
	var sb strings.Builder
	if strings.TrimSpace(hostname) == "" {
		hostname = "puq-nas"
	}
	ntlmMode := "ntlmv2-only"
	if cfg.EnableNTLMv1 {
		ntlmMode = "ntlmv1-permitted"
	}
	oplocks := "yes"
	if !cfg.OpportunisticLocking {
		oplocks = "no"
	}
	leases := "yes"
	if !cfg.EnableSMB2Leases {
		leases = "no"
	}
	durable := "no"
	if cfg.EnableDurableHandles {
		durable = "yes"
	}

	sb.WriteString("[global]\n")
	sb.WriteString(fmt.Sprintf("   workgroup = %s\n", cfg.Workgroup))
	sb.WriteString(fmt.Sprintf("   netbios name = %s\n", strings.ToUpper(hostname)))
	sb.WriteString("   server string = PUQ-NAS\n")
	sb.WriteString("   security = user\n")
	sb.WriteString("   passdb backend = smbpasswd:" + smbPasswdPath + "\n")
	sb.WriteString("   map to guest = never\n")
	sb.WriteString("   restrict anonymous = 2\n")
	sb.WriteString(fmt.Sprintf("   server min protocol = %s\n", cfg.MinProtocol))
	sb.WriteString(fmt.Sprintf("   server max protocol = %s\n", cfg.MaxProtocol))
	sb.WriteString(fmt.Sprintf("   smb encrypt = %s\n", cfg.TransportEncryption))
	sb.WriteString(fmt.Sprintf("   server signing = %s\n", cfg.ServerSigning))
	sb.WriteString(fmt.Sprintf("   ntlm auth = %s\n", ntlmMode))
	sb.WriteString(fmt.Sprintf("   oplocks = %s\n", oplocks))
	sb.WriteString(fmt.Sprintf("   smb2 leases = %s\n", leases))
	sb.WriteString(fmt.Sprintf("   durable handles = %s\n", durable))
	if cfg.EnableDurableHandles {
		sb.WriteString("   kernel oplocks = no\n")
		sb.WriteString("   posix locking = yes\n")
	}
	sb.WriteString("   access based share enum = yes\n")
	sb.WriteString("   load printers = no\n")
	sb.WriteString("   printing = bsd\n")
	sb.WriteString("   printcap name = /dev/null\n")
	sb.WriteString("   disable spoolss = yes\n")
	sb.WriteString("   usershare max shares = 0\n")
	sb.WriteString("   lock directory = " + filepath.Join(smbRunDir, "lock") + "\n")
	sb.WriteString("   state directory = " + filepath.Join(smbRunDir, "state") + "\n")
	sb.WriteString("   cache directory = " + filepath.Join(smbRunDir, "cache") + "\n")
	sb.WriteString("   private dir = " + filepath.Join(smbRunDir, "private") + "\n")
	sb.WriteString("   pid directory = " + smbRunDir + "\n")
	sb.WriteString("   ncalrpc dir = " + filepath.Join(smbRunDir, "ncalrpc") + "\n")
	sb.WriteString("   rpc start on demand helpers = yes\n")
	sb.WriteString("   socket options = TCP_NODELAY\n")
	sb.WriteString("   aio read size = 1\n")
	sb.WriteString("   aio write size = 1\n")
	sb.WriteString("   use sendfile = yes\n")
	sb.WriteString("   min receivefile size = 16384\n")
	sb.WriteString("   server multi channel support = yes\n")
	if len(lanIfaces) > 0 {
		sb.WriteString("   interfaces = lo " + strings.Join(lanIfaces, " ") + "\n")
		sb.WriteString("   bind interfaces only = no\n")
	}
	sb.WriteString("   deadtime = 15\n")
	sb.WriteString("   max open files = 65536\n")
	sb.WriteString("   log file = /var/log/puqnas/smb.log\n")
	sb.WriteString("   max log size = 0\n")
	sb.WriteString("   logging = file\n")
	if cfg.TransferLogEnabled {
		sb.WriteString("   log level = 2 quota:0\n")
	} else {
		sb.WriteString("   log level = 1 quota:0\n")
	}
	if cfg.DisallowPreviousVersions {
		sb.WriteString("   shadow:snapdir =\n")
	}
	var vfsMods []string
	if !cfg.DisableBtrfsFastClone {
		vfsMods = append(vfsMods, "btrfs")
	}
	if cfg.EnableACLXattr {
		vfsMods = append(vfsMods, "acl_xattr")
	}
	if cfg.EnableMacOSFruit {
		vfsMods = append(vfsMods, "catia", "fruit", "streams_xattr")
	}
	if len(vfsMods) > 0 {
		sb.WriteString("   vfs objects = " + strings.Join(vfsMods, " ") + "\n")
	}
	if cfg.EnableACLXattr {
		sb.WriteString("   acl_xattr:ignore system acls = yes\n")
	}
	if cfg.EnableMacOSFruit {
		sb.WriteString("   fruit:metadata = stream\n")
		sb.WriteString("   fruit:model = MacSamba\n")
		sb.WriteString("   fruit:posix_rename = yes\n")
		sb.WriteString("   fruit:veto_appledouble = no\n")
		sb.WriteString("   fruit:nfs_aces = no\n")
		sb.WriteString("   fruit:wipe_intentionally_left_blank_rfork = yes\n")
		sb.WriteString("   fruit:delete_empty_adfiles = yes\n")
	}

	now := time.Now().UTC()
	var homeAllowed []string
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(now) {
			continue
		}
		var uGroups []runtime.IdentityGroup
		for _, g := range groups {
			if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
				uGroups = append(uGroups, g)
			}
		}
		if runtime.ResolveAppPermission(u, uGroups, runtime.AppSMB) == runtime.AppPermAllow {
			homeAllowed = append(homeAllowed, u.Username)
		}
	}

	if userHomeEnabled && homesParent != "" {
		sb.WriteString("\n[homes]\n")
		sb.WriteString("   comment = User Home Directory\n")
		sb.WriteString(fmt.Sprintf("   path = %s/%%S\n", homesParent))
		sb.WriteString("   browseable = no\n")
		sb.WriteString("   read only = no\n")
		sb.WriteString("   guest ok = no\n")
		sb.WriteString("   create mask = 0600\n")
		sb.WriteString("   directory mask = 0700\n")
		if len(homeAllowed) > 0 {
			sb.WriteString("   valid users = " + strings.Join(homeAllowed, ", ") + "\n")
		} else {
			sb.WriteString("   available = no\n")
		}
	}

	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" {
			continue
		}
		var validUsers, readList, writeList, invalidUsers []string
		for _, u := range users {
			if u.Username == "" || u.Username == "guest" {
				continue
			}
			var uGroups []runtime.IdentityGroup
			for _, g := range groups {
				if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
					uGroups = append(uGroups, g)
				}
			}
			if u.IsDeactivatedAt(now) || runtime.ResolveAppPermission(u, uGroups, runtime.AppSMB) != runtime.AppPermAllow {
				invalidUsers = append(invalidUsers, u.Username)
				continue
			}
			switch runtime.ResolveFolderPermission(u, uGroups, sf.ID) {
			case runtime.FolderPermReadWrite:
				validUsers = append(validUsers, u.Username)
				writeList = append(writeList, u.Username)
			case runtime.FolderPermReadOnly:
				validUsers = append(validUsers, u.Username)
				readList = append(readList, u.Username)
			default:
				invalidUsers = append(invalidUsers, u.Username)
			}
		}

		browseable := "yes"
		if sf.HideInNetworkPlaces {
			browseable = "no"
		}
		hideUnreadable := "no"
		if sf.HideUnreadable || cfg.HideUnreadable {
			hideUnreadable = "yes"
		}

		sb.WriteString(fmt.Sprintf("\n[%s]\n", sf.Name))
		if sf.Description != "" {
			sb.WriteString(fmt.Sprintf("   comment = %s\n", strings.ReplaceAll(sf.Description, "\n", " ")))
		}
		sb.WriteString(fmt.Sprintf("   path = %s\n", sf.SubvolumePath))
		sb.WriteString(fmt.Sprintf("   browseable = %s\n", browseable))
		sb.WriteString(fmt.Sprintf("   hide unreadable = %s\n", hideUnreadable))
		sb.WriteString("   guest ok = no\n")
		sb.WriteString("   read only = yes\n")
		sb.WriteString("   create mask = 0664\n")
		sb.WriteString("   directory mask = 0775\n")
		sb.WriteString("   inherit acls = yes\n")
		if len(validUsers) > 0 {
			sb.WriteString("   valid users = " + strings.Join(validUsers, ", ") + "\n")
		} else {
			sb.WriteString("   available = no\n")
		}
		if len(readList) > 0 {
			sb.WriteString("   read list = " + strings.Join(readList, ", ") + "\n")
		}
		if len(writeList) > 0 {
			sb.WriteString("   write list = " + strings.Join(writeList, ", ") + "\n")
		}
		if len(invalidUsers) > 0 {
			sb.WriteString("   invalid users = " + strings.Join(invalidUsers, ", ") + "\n")
		}
	}

	return sb.String()
}

// rootSupportsNFSv4PseudoRoot reports whether the root mount "/" in /proc/mounts can act as the
// synthetic NFSv4 v4root pseudo-filesystem. On OverlayFS roots, Linux kernel nfsd requires the
// overlay superblock to be mounted with `nfs_export=on` (enabled by PUQ-NAS Stage 0 initrd).
func rootSupportsNFSv4PseudoRoot(procMountsRaw string) bool {
	for _, line := range strings.Split(procMountsRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != "/" {
			continue
		}
		if fields[2] != "overlay" {
			return true
		}
		for _, opt := range strings.Split(fields[3], ",") {
			if strings.TrimSpace(opt) == "nfs_export=on" {
				return true
			}
		}
		return false
	}
	return true
}

func resolveEffectiveNFSMaxProtocol(requested string, rootV4Ready bool) string {
	if !rootV4Ready {
		return "NFSv3"
	}
	switch requested {
	case "NFSv3", "NFSv4", "NFSv4.1":
		return requested
	default:
		return "NFSv4.1"
	}
}

func ensureNFSSystemPrerequisites() error {
	// rpc.mountd (nfs-utils 2.8+) calls setmntent("/etc/mtab", "r") inside nfsd_fh() without
	// checking for NULL before passing the stream to getmntent(), which triggers SIGSEGV in
	// glibc when /etc/mtab is absent. Ensure /etc/mtab -> /proc/self/mounts always exists.
	if _, err := os.Lstat("/etc/mtab"); os.IsNotExist(err) {
		_ = os.Symlink("/proc/self/mounts", "/etc/mtab")
	}
	for _, dir := range []string{
		"/var/lib/nfs",
		"/var/lib/nfs/v4recovery",
		"/var/lib/nfs/sm",
		"/var/lib/nfs/sm.bak",
		"/var/lib/nfs/rpc_pipefs",
		"/run/rpcbind",
		"/run/rpc_pipefs",
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, stateFile := range []string{"/var/lib/nfs/etab", "/var/lib/nfs/rmtab"} {
		if _, err := os.Stat(stateFile); os.IsNotExist(err) {
			if f, fErr := os.OpenFile(stateFile, os.O_CREATE|os.O_WRONLY, 0o644); fErr == nil {
				_ = f.Close()
			}
		}
	}
	_ = exec.Command("modprobe", "nfsd").Run()
	if !isMountPoint("/var/lib/nfs/rpc_pipefs") {
		_ = exec.Command("mount", "-t", "rpc_pipefs", "sunrpc", "/var/lib/nfs/rpc_pipefs").Run()
	}
	if !isMountPoint("/proc/fs/nfsd") {
		_ = exec.Command("mount", "-t", "nfsd", "nfsd", "/proc/fs/nfsd").Run()
	}
	if rawThreads, err := os.ReadFile("/proc/fs/nfsd/threads"); err == nil && strings.TrimSpace(string(rawThreads)) == "0" {
		_ = os.WriteFile("/proc/fs/nfsd/nfsv4leasetime", []byte("10\n"), 0o644)
		_ = os.WriteFile("/proc/fs/nfsd/nfsv4gracetime", []byte("10\n"), 0o644)
	}
	return nil
}

func (m *Manager) reconcileNFS(fr *fileServicesRuntime, cfg NFSConfig, folders []SharedFolderView) error {
	if !cfg.Enabled {
		_ = writeFileAtomic(nfsExportsPath, []byte("# PUQ-NAS NFS disabled\n"), 0o644)
		stopNFSDaemons(fr)
		return nil
	}
	if _, err := exec.LookPath("exportfs"); err != nil {
		return errors.New("nfs-kernel-server utilities not installed in OS image")
	}
	if err := ensureNFSSystemPrerequisites(); err != nil {
		return err
	}

	if err := reconcileNFSExportBindMounts(folders); err != nil {
		return err
	}

	exports := buildNFSExports(cfg, folders)
	if err := writeFileAtomic(nfsExportsPath, []byte(exports), 0o644); err != nil {
		return err
	}

	procMountsRaw, _ := os.ReadFile("/proc/mounts")
	effectiveMaxProto := resolveEffectiveNFSMaxProtocol(cfg.MaxProtocol, rootSupportsNFSv4PseudoRoot(string(procMountsRaw)))

	mountdPort := 20048
	statdPort := 20049
	if cfg.CustomPorts && cfg.StatdPort > 0 {
		statdPort = cfg.StatdPort
	}
	lockdPort := 20051
	if cfg.CustomPorts && cfg.LockdPort > 0 {
		lockdPort = cfg.LockdPort
	}

	nfsSig := fmt.Sprintf("%s|%v|%d|%d|%d", effectiveMaxProto, cfg.CustomPorts, statdPort, lockdPort, mountdPort)
	if fr.nfsSig != "" && fr.nfsSig != nfsSig {
		fr.mntProc.stop()
		fr.statProc.stop()
	}
	fr.nfsSig = nfsSig

	portStr := strconv.Itoa(lockdPort) + "\n"
	for _, lockdParam := range []string{
		"/proc/sys/fs/nfs/nlm_tcpport",
		"/proc/sys/fs/nfs/nlm_udpport",
		"/sys/module/lockd/parameters/nlm_tcpport",
		"/sys/module/lockd/parameters/nlm_udpport",
	} {
		_ = os.WriteFile(lockdParam, []byte(portStr), 0o644)
	}

	if !fr.rpcProc.running() {
		if err := fr.rpcProc.startOrReload("rpcbind", []string{"-f", "-w"}, "/var/log/puqnas/nfs.log"); err != nil {
			return fmt.Errorf("rpcbind: %w", err)
		}
		if err := waitForLocalTCPPort(111, 2*time.Second); err != nil {
			return fmt.Errorf("rpcbind not listening on 127.0.0.1:111: %w", err)
		}
	}

	if !fr.statProc.running() {
		statdArgs := []string{"-F", "--no-notify", "-p", strconv.Itoa(statdPort), "-o", "20050"}
		_ = fr.statProc.startOrReload("rpc.statd", statdArgs, "/var/log/puqnas/nfs.log")
	}

	if !fr.mntProc.running() {
		mountdArgs := []string{"-F", "--manage-gids", "-p", strconv.Itoa(mountdPort)}
		switch effectiveMaxProto {
		case "NFSv3":
			mountdArgs = append(mountdArgs, "--no-nfs-version", "4", "--no-nfs-version", "4.1", "--no-nfs-version", "4.2")
		case "NFSv4":
			mountdArgs = append(mountdArgs, "--no-nfs-version", "4.1", "--no-nfs-version", "4.2")
		}
		if err := fr.mntProc.startOrReload("rpc.mountd", mountdArgs, "/var/log/puqnas/nfs.log"); err != nil {
			return fmt.Errorf("rpc.mountd: %w", err)
		}
		if err := waitForLocalTCPPort(mountdPort, 2*time.Second); err != nil {
			return fmt.Errorf("rpc.mountd not listening on 127.0.0.1:%d: %w", mountdPort, err)
		}
	}

	if cfg.NFSv4Domain != "" {
		_ = writeFileAtomic("/etc/idmapd.conf", []byte(fmt.Sprintf("[General]\nDomain = %s\n", cfg.NFSv4Domain)), 0o644)
	}

	if out, err := exec.Command("exportfs", "-ra").CombinedOutput(); err != nil {
		return fmt.Errorf("exportfs -ra: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	nfsThreads := strconv.Itoa(nfsdThreadCount(goruntime.NumCPU()))
	var nfsdArgs []string
	switch effectiveMaxProto {
	case "NFSv3":
		nfsdArgs = []string{"-N", "4", "-N", "4.1", "-N", "4.2", nfsThreads}
	case "NFSv4":
		nfsdArgs = []string{"-N", "4.1", "-N", "4.2", nfsThreads}
	default:
		nfsdArgs = []string{"-V", "3", "-V", "4", "-V", "4.1", "-V", "4.2", nfsThreads}
	}
	if out, err := exec.Command("rpc.nfsd", nfsdArgs...).CombinedOutput(); err != nil {
		if out2, err2 := exec.Command("rpc.nfsd", nfsThreads).CombinedOutput(); err2 != nil {
			return fmt.Errorf("rpc.nfsd: %s / %s", strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
		}
	}

	// Flush kernel export caches so updated rules or newly enabled NFSv4 pseudo-roots apply immediately.
	_, _ = exec.Command("exportfs", "-f").CombinedOutput()
	return nil
}

func stopNFSDaemons(fr *fileServicesRuntime) {
	_, _ = exec.Command("exportfs", "-au").CombinedOutput()
	_, _ = exec.Command("rpc.nfsd", "0").CombinedOutput()
	fr.mntProc.stop()
	fr.statProc.stop()
	fr.rpcProc.stop()
	_ = unmountUnderPrefix(nfsExportRoot)
}

func reconcileNFSExportBindMounts(folders []SharedFolderView) error {
	if err := os.MkdirAll(nfsExportRoot, 0o755); err != nil {
		return err
	}
	desired := make(map[string]string)
	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" || len(sf.NFSRules) == 0 {
			continue
		}
		desired[filepath.Join(nfsExportRoot, sf.Name)] = sf.SubvolumePath
	}

	// Unmount stale /export/* entries no longer exported.
	_ = unmountStaleUnderPrefix(nfsExportRoot, desired)
	if entries, err := os.ReadDir(nfsExportRoot); err == nil {
		for _, e := range entries {
			p := filepath.Join(nfsExportRoot, e.Name())
			if _, ok := desired[p]; !ok {
				_ = os.Remove(p)
			}
		}
	}

	for expPath, srcPath := range desired {
		if err := os.MkdirAll(expPath, 0o755); err != nil {
			return err
		}
		srcFI, srcErr := os.Stat(srcPath)
		dstFI, dstErr := os.Stat(expPath)
		alreadyBound := isMountPoint(expPath) && srcErr == nil && dstErr == nil && os.SameFile(srcFI, dstFI)
		if !alreadyBound {
			if isMountPoint(expPath) {
				_ = exec.Command("umount", "-l", expPath).Run()
			}
			if out, err := exec.Command("mount", "--bind", srcPath, expPath).CombinedOutput(); err != nil {
				return fmt.Errorf("bind mount %s -> %s: %w (%s)", srcPath, expPath, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

func unmountStaleUnderPrefix(prefix string, desired map[string]string) error {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return err
	}
	cleanPrefix := filepath.Clean(prefix) + "/"
	var stale []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mp := fields[1]
		if !strings.HasPrefix(mp, cleanPrefix) {
			continue
		}
		if _, ok := desired[mp]; !ok {
			stale = append(stale, mp)
		}
	}
	sort.Slice(stale, func(i, j int) bool { return len(stale[i]) > len(stale[j]) })
	for _, mp := range stale {
		_ = exec.Command("umount", "-l", mp).Run()
	}
	return nil
}

func nfsFSID(shareID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(shareID))
	id := h.Sum32() & 0x7fffffff
	if id == 0 {
		id = 1
	}
	return id
}

func buildNFSExports(cfg NFSConfig, folders []SharedFolderView) string {
	_ = cfg
	var sb strings.Builder
	sb.WriteString("# Managed by PUQ-NAS File Services\n")
	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" || len(sf.NFSRules) == 0 {
			continue
		}
		fsidOpt := fmt.Sprintf("fsid=%d", nfsFSID(sf.ID))
		var specs []string
		for _, r := range sf.NFSRules {
			opts := []string{r.Privilege}
			if r.Async {
				opts = append(opts, "async")
			} else {
				opts = append(opts, "sync")
			}
			opts = append(opts, "no_subtree_check", fsidOpt)
			if r.NonPrivilegedPort {
				opts = append(opts, "insecure")
			} else {
				opts = append(opts, "secure")
			}
			if r.CrossMount {
				opts = append(opts, "crossmnt")
			}
			switch r.Squash {
			case "no_mapping":
				opts = append(opts, "no_root_squash")
			case "root_to_admin":
				opts = append(opts, "root_squash", "anonuid=1000", "anongid=1000")
			case "root_to_guest":
				opts = append(opts, "root_squash", "anonuid=65534", "anongid=65534")
			case "all_to_admin":
				opts = append(opts, "all_squash", "anonuid=1000", "anongid=1000")
			case "all_to_guest":
				opts = append(opts, "all_squash", "anonuid=65534", "anongid=65534")
			default:
				opts = append(opts, "no_root_squash")
			}
			opts = append(opts, "sec=sys")
			specs = append(specs, fmt.Sprintf("%s(%s)", r.Host, strings.Join(opts, ",")))
		}
		expPath := filepath.Join(nfsExportRoot, sf.Name)
		sb.WriteString(fmt.Sprintf("%s %s\n", expPath, strings.Join(specs, " ")))
	}
	return sb.String()
}

func (m *Manager) reconcileSFTP(
	fr *fileServicesRuntime,
	cfg SFTPConfig,
	folders []SharedFolderView,
	users []runtime.IdentityUser,
	groups []runtime.IdentityGroup,
	userHomeEnabled bool,
	homesParent string,
) error {
	if !cfg.Enabled {
		fr.sftpProc.stop()
		_ = unmountUnderPrefix(sftpRootDir)
		return nil
	}
	if _, err := exec.LookPath("sshd"); err != nil {
		return errors.New("openssh-server (sshd) not installed in OS image")
	}
	for _, dir := range []string{"/run", "/run/puqnas", "/run/sshd", sftpRunDir, sftpRootDir, "/var/log/puqnas"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		_ = os.Chown(dir, 0, 0)
		_ = os.Chmod(dir, 0o755)
	}

	if err := m.ensureSFTPHostKey(); err != nil {
		return err
	}

	// Rebuild chroot bind mounts cleanly so permission updates immediately take effect.
	_ = unmountUnderPrefix(sftpRootDir)
	_ = os.RemoveAll(sftpRootDir)
	if err := os.MkdirAll(sftpRootDir, 0o755); err != nil {
		return err
	}
	_ = os.Chown(sftpRootDir, 0, 0)

	now := time.Now().UTC()
	var allowedUsers []string
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(now) {
			continue
		}
		var uGroups []runtime.IdentityGroup
		for _, g := range groups {
			if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
				uGroups = append(uGroups, g)
			}
		}
		if runtime.ResolveAppPermission(u, uGroups, runtime.AppSFTP) != runtime.AppPermAllow {
			continue
		}

		userRoot := filepath.Join(sftpRootDir, u.Username)
		if err := os.MkdirAll(userRoot, 0o755); err != nil {
			continue
		}
		_ = os.Chown(userRoot, 0, 0)
		_ = os.Chmod(userRoot, 0o755)

		if userHomeEnabled && homesParent != "" {
			homeSrc := filepath.Join(homesParent, u.Username)
			if st, sErr := os.Stat(homeSrc); sErr == nil && st.IsDir() {
				homeDst := filepath.Join(userRoot, "home")
				_ = os.MkdirAll(homeDst, 0o755)
				_ = exec.Command("mount", "--bind", homeSrc, homeDst).Run()
			}
		}

		for _, sf := range folders {
			if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" {
				continue
			}
			perm := runtime.ResolveFolderPermission(u, uGroups, sf.ID)
			if perm != runtime.FolderPermReadWrite && perm != runtime.FolderPermReadOnly {
				continue
			}
			dst := filepath.Join(userRoot, sf.Name)
			if err := os.MkdirAll(dst, 0o755); err != nil {
				continue
			}
			if out, mErr := exec.Command("mount", "--bind", sf.SubvolumePath, dst).CombinedOutput(); mErr != nil {
				return fmt.Errorf("sftp bind mount %s: %w (%s)", dst, mErr, strings.TrimSpace(string(out)))
			}
			if perm == runtime.FolderPermReadOnly {
				if out, rErr := exec.Command("mount", "-o", "remount,ro,bind", dst).CombinedOutput(); rErr != nil {
					return fmt.Errorf("sftp ro remount %s: %w (%s)", dst, rErr, strings.TrimSpace(string(out)))
				}
			}
		}
		allowedUsers = append(allowedUsers, u.Username)
	}

	conf := buildSFTPSSHDConfig(cfg, sftpHostKeyRun, allowedUsers)
	prevConf, _ := os.ReadFile(sftpConfPath)
	if err := writeFileAtomic(sftpConfPath, []byte(conf), 0o644); err != nil {
		return err
	}
	if string(prevConf) == conf && fr.sftpProc.running() {
		return nil
	}

	// Restart SFTP sshd only when configuration changed or process is not running.
	fr.sftpProc.stop()
	return fr.sftpProc.startOrReload("/usr/sbin/sshd", []string{"-D", "-e", "-f", sftpConfPath}, "/var/log/puqnas/sftp.log")
}

const (
	rsyncRunDir      = "/run/puqnas/rsync"
	rsyncConfPath    = "/run/puqnas/rsync/rsyncd.conf"
	rsyncSecretsPath = "/run/puqnas/rsync/rsyncd.secrets"
	rsyncLogPath     = "/var/log/puqnas/rsyncd.log"
)

func renderRsyncdConf(cfg RsyncConfig, folders []SharedFolderView, users []runtime.IdentityUser, groups []runtime.IdentityGroup) string {
	var sb strings.Builder
	sb.WriteString("# Managed by PUQ-NAS File Services (rsyncd)\n")
	sb.WriteString(fmt.Sprintf("port = %d\n", cfg.Port))
	sb.WriteString("pid file = " + filepath.Join(rsyncRunDir, "rsyncd.pid") + "\n")
	sb.WriteString("log file = " + rsyncLogPath + "\n")
	if cfg.UseChroot {
		sb.WriteString("use chroot = yes\n")
	} else {
		sb.WriteString("use chroot = no\n")
	}
	if cfg.MaxConnections > 0 {
		sb.WriteString(fmt.Sprintf("max connections = %d\n", cfg.MaxConnections))
	}
	sb.WriteString("uid = root\n")
	sb.WriteString("gid = root\n")
	sb.WriteString("read only = no\n")

	now := time.Now().UTC()
	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" {
			continue
		}
		var rwUsers []string
		var roUsers []string
		for _, u := range users {
			if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(now) {
				continue
			}
			var uGroups []runtime.IdentityGroup
			for _, g := range groups {
				if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
					uGroups = append(uGroups, g)
				}
			}
			if runtime.ResolveAppPermission(u, uGroups, runtime.AppRsync) != runtime.AppPermAllow {
				continue
			}
			perm := runtime.ResolveFolderPermission(u, uGroups, sf.ID)
			if perm == runtime.FolderPermReadWrite {
				rwUsers = append(rwUsers, u.Username)
			} else if perm == runtime.FolderPermReadOnly {
				roUsers = append(roUsers, u.Username)
			}
		}
		allAuth := append(append([]string(nil), rwUsers...), roUsers...)
		if len(allAuth) == 0 {
			continue
		}
		modName := strings.TrimSpace(sf.Name)
		if modName == "" {
			modName = sf.ID
		}
		sb.WriteString("\n[" + modName + "]\n")
		sb.WriteString("path = " + sf.SubvolumePath + "\n")
		sb.WriteString("comment = " + sf.Description + "\n")
		if len(rwUsers) == 0 {
			sb.WriteString("read only = yes\n")
		} else {
			sb.WriteString("read only = no\n")
		}
		sb.WriteString("auth users = " + strings.Join(allAuth, ", ") + "\n")
		sb.WriteString("secrets file = " + rsyncSecretsPath + "\n")
	}
	return sb.String()
}

func (m *Manager) reconcileRsync(
	fr *fileServicesRuntime,
	cfg RsyncConfig,
	folders []SharedFolderView,
	users []runtime.IdentityUser,
	groups []runtime.IdentityGroup,
) error {
	if !cfg.Enabled {
		fr.rsyncProc.stop()
		return nil
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		return errors.New("rsync package not installed in OS image")
	}
	for _, dir := range []string{"/run", "/run/puqnas", rsyncRunDir, "/var/log/puqnas"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	var secLines []string
	now := time.Now().UTC()
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || u.IsDeactivatedAt(now) {
			continue
		}
		var uGroups []runtime.IdentityGroup
		for _, g := range groups {
			if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
				uGroups = append(uGroups, g)
			}
		}
		if runtime.ResolveAppPermission(u, uGroups, runtime.AppRsync) != runtime.AppPermAllow {
			continue
		}
		if u.Username != "" {
			// Use account username and UID token as fallback secret if no dedicated rsync secret exists.
			secLines = append(secLines, fmt.Sprintf("%s:%d", u.Username, u.UID))
		}
	}
	if err := writeFileAtomic(rsyncSecretsPath, []byte(strings.Join(secLines, "\n")+"\n"), 0o600); err != nil {
		return err
	}

	conf := renderRsyncdConf(cfg, folders, users, groups)
	if err := writeFileAtomic(rsyncConfPath, []byte(conf), 0o644); err != nil {
		return err
	}

	fr.rsyncProc.stop()
	return fr.rsyncProc.startOrReload("rsync", []string{"--daemon", "--no-detach", "--config=" + rsyncConfPath}, rsyncLogPath)
}

func buildSFTPSSHDConfig(cfg SFTPConfig, hostKeyPath string, allowedUsers []string) string {
	var sb strings.Builder
	sb.WriteString("# Managed by PUQ-NAS File Services (SFTP-only)\n")
	sb.WriteString(fmt.Sprintf("Port %d\n", cfg.Port))
	sb.WriteString("ListenAddress 0.0.0.0\n")
	sb.WriteString("PidFile " + filepath.Join(sftpRunDir, "sshd.pid") + "\n")
	sb.WriteString("HostKey " + hostKeyPath + "\n")
	sb.WriteString("UsePAM no\n")
	sb.WriteString("PasswordAuthentication yes\n")
	sb.WriteString("KbdInteractiveAuthentication no\n")
	sb.WriteString("PubkeyAuthentication yes\n")
	sb.WriteString("AuthorizedKeysFile /run/puqnas/ssh/authorized_keys/%u\n")
	sb.WriteString("PermitRootLogin no\n")
	sb.WriteString("PermitEmptyPasswords no\n")
	sb.WriteString("StrictModes yes\n")
	sb.WriteString("AllowTcpForwarding no\n")
	sb.WriteString("AllowAgentForwarding no\n")
	sb.WriteString("X11Forwarding no\n")
	sb.WriteString("PermitTunnel no\n")
	sb.WriteString("Subsystem sftp internal-sftp\n")
	if len(allowedUsers) > 0 {
		sb.WriteString("AllowUsers " + strings.Join(allowedUsers, " ") + "\n")
	} else {
		sb.WriteString("DenyUsers *\n")
	}
	sb.WriteString("Match All\n")
	sb.WriteString("   ChrootDirectory " + sftpRootDir + "/%u\n")
	sb.WriteString("   ForceCommand internal-sftp\n")
	return sb.String()
}

func (m *Manager) ensureSFTPHostKey() error {
	if raw, err := m.rt.ReadVaultFile(sftpHostKeyVaultFile); err == nil && len(raw) > 0 {
		return writeFileAtomic(sftpHostKeyRun, raw, 0o600)
	}
	if _, err := exec.LookPath("ssh-keygen"); err == nil {
		_ = os.Remove(sftpHostKeyRun)
		_ = os.Remove(sftpHostKeyRun + ".pub")
		if err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", sftpHostKeyRun).Run(); err == nil {
			if raw, rErr := os.ReadFile(sftpHostKeyRun); rErr == nil {
				_ = m.rt.WriteVaultFile(sftpHostKeyVaultFile, raw)
				return os.Chmod(sftpHostKeyRun, 0o600)
			}
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	_ = m.rt.WriteVaultFile(sftpHostKeyVaultFile, pemBytes)
	return writeFileAtomic(sftpHostKeyRun, pemBytes, 0o600)
}

func (m *Manager) syncSystemAccountFiles(users []runtime.IdentityUser, groups []runtime.IdentityGroup) {
	systemPasswd := readPreservedSystemLines("/etc/passwd", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			return false
		}
		uid, err := strconv.Atoi(parts[2])
		if err != nil {
			return false
		}
		return uid < 1000 || uid == 65534
	})
	if len(systemPasswd) == 0 {
		systemPasswd = []string{
			"root:x:0:0:root:/root:/bin/sh",
			"sshd:x:100:65534::/run/sshd:/usr/sbin/nologin",
			"_rpc:x:101:65534::/run/rpcbind:/usr/sbin/nologin",
			"statd:x:102:65534::/var/lib/nfs:/usr/sbin/nologin",
			"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin",
		}
	}
	systemShadow := readPreservedSystemLines("/etc/shadow", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 2 {
			return false
		}
		name := parts[0]
		for _, u := range users {
			if u.Username == name {
				return false
			}
		}
		return true
	})
	if len(systemShadow) == 0 {
		systemShadow = []string{
			"root:!:19000:0:99999:7:::",
			"sshd:*:19000:0:99999:7:::",
			"_rpc:*:19000:0:99999:7:::",
			"statd:*:19000:0:99999:7:::",
			"nobody:*:19000:0:99999:7:::",
		}
	}
	systemGroup := readPreservedSystemLines("/etc/group", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			return false
		}
		gid, err := strconv.Atoi(parts[2])
		if err != nil {
			return false
		}
		return gid < 1000 || gid == 65534
	})
	if len(systemGroup) == 0 {
		systemGroup = []string{
			"root:x:0:",
			"tty:x:5:",
			"nogroup:x:65534:",
		}
	}

	sshShell := runtime.PreferredSSHShell()
	now := time.Now().UTC()
	var passwdLines []string
	passwdLines = append(passwdLines, systemPasswd...)
	var shadowLines []string
	shadowLines = append(shadowLines, systemShadow...)

	seenUser := make(map[string]bool)
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || seenUser[u.Username] {
			continue
		}
		seenUser[u.Username] = true
		var uGroups []runtime.IdentityGroup
		for _, g := range groups {
			if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
				uGroups = append(uGroups, g)
			}
		}
		shell := "/usr/sbin/nologin"
		homeDir := fmt.Sprintf("/run/puqnas/sftp-root/%s", u.Username)
		if runtime.ResolveAppPermission(u, uGroups, runtime.AppSSH) == runtime.AppPermAllow {
			shell = sshShell
			homeDir = "/tmp"
		}
		passwdLines = append(passwdLines, fmt.Sprintf("%s:x:%d:1001:%s:%s:%s",
			u.Username, u.UID, strings.ReplaceAll(u.Description, ":", " "), homeDir, shell))
		sh := "!"
		if !u.IsDeactivatedAt(now) && strings.HasPrefix(u.ShadowHash, "$") {
			sh = u.ShadowHash
		}
		shadowLines = append(shadowLines, fmt.Sprintf("%s:%s:19000:0:99999:7:::", u.Username, sh))
	}

	var groupLines []string
	groupLines = append(groupLines, systemGroup...)
	seenGroup := make(map[string]bool)
	for _, g := range groups {
		if g.Name == "" || seenGroup[g.Name] {
			continue
		}
		seenGroup[g.Name] = true
		groupLines = append(groupLines, fmt.Sprintf("%s:x:%d:%s", g.Name, g.GID, strings.Join(g.Members, ",")))
	}

	_ = writeFileAtomic("/etc/passwd", []byte(strings.Join(passwdLines, "\n")+"\n"), 0o644)
	_ = writeFileAtomic("/etc/group", []byte(strings.Join(groupLines, "\n")+"\n"), 0o644)
	_ = writeFileAtomic("/etc/shadow", []byte(strings.Join(shadowLines, "\n")+"\n"), 0o600)
}

func readPreservedSystemLines(path string, keep func(line string) bool) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if keep(line) {
			out = append(out, line)
		}
	}
	return out
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func unmountUnderPrefix(prefix string) error {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return err
	}
	cleanPrefix := filepath.Clean(prefix) + "/"
	var targets []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mnt := unescapeProcMountPath(fields[1])
		if strings.HasPrefix(mnt, cleanPrefix) {
			targets = append(targets, mnt)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		return len(targets[i]) > len(targets[j])
	})
	for _, tgt := range targets {
		if err := exec.Command("umount", tgt).Run(); err != nil {
			_ = exec.Command("umount", "-l", tgt).Run()
		}
	}
	return nil
}

func isMountPoint(path string) bool {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	clean := filepath.Clean(path)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == clean {
			return true
		}
	}
	return false
}

func pidAliveByName(procName string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, de := range entries {
		if !de.IsDir() || de.Name()[0] < '0' || de.Name()[0] > '9' {
			continue
		}
		comm, rErr := os.ReadFile(filepath.Join("/proc", de.Name(), "comm"))
		if rErr != nil {
			continue
		}
		if strings.TrimSpace(string(comm)) == procName {
			return true
		}
	}
	return false
}

func waitForLocalTCPPort(port int, timeout time.Duration) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", addr)
}

func collectActiveSMBInterfaceNames() []string {
	ifaces := collectActiveL3LANInterfaces("/sys")
	var regular []string
	var fallback []string
	for _, iface := range ifaces {
		hasNonDoc := false
		for _, a := range iface.Addrs {
			if !a.IsDocIP {
				hasNonDoc = true
				break
			}
		}
		if hasNonDoc {
			regular = append(regular, iface.Name)
		} else if len(iface.Addrs) > 0 {
			fallback = append(fallback, iface.Name)
		}
	}
	if len(regular) > 0 {
		return regular
	}
	return fallback
}

func collectNonLoopbackIPv4s() []string {
	ifaces := collectActiveL3LANInterfaces("/sys")
	var ips []string
	var docFallback []string
	seen := make(map[string]bool)
	for _, iface := range ifaces {
		for _, a := range iface.Addrs {
			ipStr := a.IP.String()
			if seen[ipStr] {
				continue
			}
			seen[ipStr] = true
			if a.IsDocIP {
				docFallback = append(docFallback, ipStr)
			} else {
				ips = append(ips, ipStr)
			}
		}
	}
	if len(ips) > 0 {
		return ips
	}
	return docFallback
}

func unescapeProcMountPath(raw string) string {
	var b bytes.Buffer
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+3 < len(raw) {
			if v, err := strconv.ParseUint(raw[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func nfsdThreadCount(numCPU int) int {
	n := numCPU * 4
	if n < 16 {
		return 16
	}
	if n > 64 {
		return 64
	}
	return n
}
