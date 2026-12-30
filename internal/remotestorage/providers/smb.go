// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

// SMBProvider implements remotestorage.Provider for SMB2/SMB3 (CIFS) shares.
type SMBProvider struct{}

func (SMBProvider) Type() remotestorage.Type { return remotestorage.TypeSMB }

func validateSMBSpec(cfg remotestorage.Config) (string, string, error) {
	srv := strings.TrimSpace(cfg.Server)
	share := strings.Trim(strings.TrimSpace(cfg.Share), "/\\")
	if share == "" {
		share = strings.Trim(strings.TrimSpace(cfg.Export), "/\\")
	}
	if srv == "" || share == "" {
		return "", "", errors.New("SMB server and share name are required")
	}
	if strings.ContainsAny(srv, " \t\r\n;|&$`") || strings.ContainsAny(share, "\r\n;|&$`") {
		return "", "", errors.New("invalid characters in SMB server or share")
	}
	return srv, share, nil
}

func (p SMBProvider) TestConnection(ctx context.Context, cfg remotestorage.Config, _ string) (remotestorage.Usage, error) {
	srv, _, err := validateSMBSpec(cfg)
	if err != nil {
		return remotestorage.Usage{}, err
	}
	port := "445"
	if cfg.Port > 0 && cfg.Port <= 65535 {
		port = fmt.Sprintf("%d", cfg.Port)
	}
	d := net.Dialer{Timeout: 4 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(srv, port))
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	_ = conn.Close()
	if cfg.MountPath != "" {
		if _, mounted := remotestorage.IsMountPoint(cfg.MountPath); mounted {
			return p.Usage(ctx, cfg, "")
		}
	}
	return remotestorage.Usage{Online: true}, nil
}

func (p SMBProvider) Mount(ctx context.Context, cfg remotestorage.Config) error {
	return p.MountWithSecret(ctx, cfg, "")
}

func (SMBProvider) MountWithSecret(ctx context.Context, cfg remotestorage.Config, secret string) error {
	srv, share, err := validateSMBSpec(cfg)
	if err != nil {
		return err
	}
	mnt := filepath.Clean(strings.TrimSpace(cfg.MountPath))
	if mnt == "" || mnt == "/" {
		return errors.New("mount_path is required")
	}
	if _, mounted := remotestorage.IsMountPoint(mnt); mounted {
		return nil
	}
	if _, err := exec.LookPath("mount.cifs"); err != nil {
		return errors.New("cifs-utils (mount.cifs) is not installed on host")
	}
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return err
	}

	credFile, err := os.CreateTemp("", "puq-smb-cred-*")
	if err != nil {
		return err
	}
	credPath := credFile.Name()
	defer func() { _ = os.Remove(credPath) }()
	_ = credFile.Chmod(0o600)

	user := strings.TrimSpace(cfg.Username)
	if user == "" {
		user = "guest"
	}
	var credBody strings.Builder
	credBody.WriteString("username=" + user + "\n")
	credBody.WriteString("password=" + secret + "\n")
	if dom := strings.TrimSpace(cfg.Domain); dom != "" {
		credBody.WriteString("domain=" + dom + "\n")
	}
	if _, wErr := credFile.WriteString(credBody.String()); wErr != nil {
		_ = credFile.Close()
		return wErr
	}
	_ = credFile.Close()

	src := fmt.Sprintf("//%s/%s", srv, share)
	opts := fmt.Sprintf("credentials=%s,vers=3.0,iocharset=utf8", credPath)
	if cfg.Port > 0 && cfg.Port != 445 {
		opts += fmt.Sprintf(",port=%d", cfg.Port)
	}
	_, err = sysexec.Run(ctx, 15*time.Second, "mount", "-t", "cifs", src, mnt, "-o", opts)
	return err
}

func (SMBProvider) Unmount(ctx context.Context, cfg remotestorage.Config) error {
	mnt := filepath.Clean(strings.TrimSpace(cfg.MountPath))
	if mnt == "" || mnt == "/" {
		return nil
	}
	if _, mounted := remotestorage.IsMountPoint(mnt); !mounted {
		return nil
	}
	if _, err := sysexec.Run(ctx, 10*time.Second, "umount", mnt); err != nil {
		_, err = sysexec.Run(ctx, 10*time.Second, "umount", "-l", mnt)
		return err
	}
	return nil
}

func (p SMBProvider) Usage(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	mnt := filepath.Clean(strings.TrimSpace(cfg.MountPath))
	if mnt != "" {
		if _, mounted := remotestorage.IsMountPoint(mnt); mounted {
			var st syscall.Statfs_t
			if err := syscall.Statfs(mnt, &st); err == nil && st.Bsize > 0 {
				total := st.Blocks * uint64(st.Bsize)
				free := st.Bavail * uint64(st.Bsize)
				avail := st.Bfree * uint64(st.Bsize)
				var used uint64
				if total >= avail {
					used = total - avail
				}
				return remotestorage.Usage{
					Online:     true,
					Mounted:    true,
					TotalBytes: total,
					UsedBytes:  used,
					FreeBytes:  free,
				}, nil
			}
		}
	}
	return p.TestConnection(ctx, cfg, secret)
}
