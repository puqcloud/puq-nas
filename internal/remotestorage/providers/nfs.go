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
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

// NFSProvider implements remotestorage.Provider for NFSv3/v4 shares.
type NFSProvider struct{}

func (NFSProvider) Type() remotestorage.Type { return remotestorage.TypeNFS }

func validateNFSSpec(cfg remotestorage.Config) (string, string, error) {
	srv := strings.TrimSpace(cfg.Server)
	exp := strings.TrimSpace(cfg.Export)
	if srv == "" || exp == "" {
		return "", "", errors.New("NFS server and export path are required")
	}
	if strings.ContainsAny(srv, " \t\n\r;|&$`") || strings.ContainsAny(exp, "\n\r;|&$`") {
		return "", "", errors.New("invalid characters in NFS server or export")
	}
	if !strings.HasPrefix(exp, "/") {
		return "", "", errors.New("NFS export must start with '/'")
	}
	return srv, exp, nil
}

func (p NFSProvider) TestConnection(ctx context.Context, cfg remotestorage.Config, _ string) (remotestorage.Usage, error) {
	srv, _, err := validateNFSSpec(cfg)
	if err != nil {
		return remotestorage.Usage{}, err
	}
	d := net.Dialer{Timeout: 4 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(srv, "2049"))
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

func (NFSProvider) Mount(ctx context.Context, cfg remotestorage.Config) error {
	srv, exp, err := validateNFSSpec(cfg)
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
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return err
	}
	ver := strings.TrimSpace(cfg.NFSVersion)
	var candidates []string
	var perAttemptTimeout time.Duration
	if ver == "" || strings.EqualFold(ver, "auto") {
		candidates = []string{"4.2", "4.1", "4.0", "3"}
		perAttemptTimeout = 8 * time.Second
	} else {
		candidates = []string{ver}
		perAttemptTimeout = 15 * time.Second
	}
	src := fmt.Sprintf("%s:%s", srv, exp)
	mountBin := "mount.nfs"
	useGenericMount := false
	if _, lerr := exec.LookPath("mount.nfs"); lerr != nil {
		mountBin = "mount"
		useGenericMount = true
	}
	var lastErr error
	for _, cand := range candidates {
		opts := fmt.Sprintf("vers=%s,hard,timeo=600,retrans=2,noatime", cand)
		var args []string
		if useGenericMount {
			args = []string{"-t", "nfs", "-o", opts, src, mnt}
		} else {
			args = []string{src, mnt, "-o", opts}
		}
		if _, err = sysexec.Run(ctx, perAttemptTimeout, mountBin, args...); err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

// ScanNFSExports queries an NFS server for exported paths using showmount -e.
func ScanNFSExports(ctx context.Context, server string) ([]string, error) {
	srv := strings.TrimSpace(server)
	if srv == "" || strings.ContainsAny(srv, " \t\r\n;/|&$`") {
		return nil, errors.New("invalid NFS server address")
	}
	res, err := sysexec.Run(ctx, 8*time.Second, "showmount", "-e", "--no-headers", srv)
	if err != nil {
		return nil, fmt.Errorf("showmount %s failed: %w", srv, err)
	}
	var exports []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && strings.HasPrefix(fields[0], "/") {
			exports = append(exports, fields[0])
		}
	}
	sort.Strings(exports)
	return exports, nil
}

func (NFSProvider) Unmount(ctx context.Context, cfg remotestorage.Config) error {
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

func (NFSProvider) Usage(ctx context.Context, cfg remotestorage.Config, _ string) (remotestorage.Usage, error) {
	mnt := filepath.Clean(strings.TrimSpace(cfg.MountPath))
	if mnt == "" {
		return remotestorage.Usage{}, nil
	}
	if _, mounted := remotestorage.IsMountPoint(mnt); !mounted {
		return remotestorage.Usage{Online: false, Mounted: false, Error: "not mounted"}, nil
	}
	done := make(chan remotestorage.Usage, 1)
	go func() {
		var st syscall.Statfs_t
		if err := syscall.Statfs(mnt, &st); err != nil || st.Bsize <= 0 {
			errMsg := "statfs failed"
			if err != nil {
				errMsg = err.Error()
			}
			done <- remotestorage.Usage{Online: false, Mounted: true, Error: errMsg}
			return
		}
		tot := st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		var used uint64
		if tot >= free {
			used = tot - free
		}
		done <- remotestorage.Usage{
			Online:     true,
			Mounted:    true,
			TotalBytes: tot,
			UsedBytes:  used,
			FreeBytes:  free,
		}
	}()
	select {
	case u := <-done:
		return u, nil
	case <-time.After(3 * time.Second):
		return remotestorage.Usage{Online: false, Mounted: true, Error: "NFS statfs timed out"}, nil
	case <-ctx.Done():
		return remotestorage.Usage{Online: false, Mounted: true, Error: ctx.Err().Error()}, ctx.Err()
	}
}
