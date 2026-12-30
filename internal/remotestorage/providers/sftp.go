// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
)

// SFTPProvider implements remotestorage.Provider for SSH/SFTP backup and file targets.
type SFTPProvider struct{}

func (SFTPProvider) Type() remotestorage.Type { return remotestorage.TypeSFTP }

func validateSFTPSpec(cfg remotestorage.Config) (string, string, error) {
	srv := strings.TrimSpace(cfg.Server)
	if srv == "" {
		return "", "", errors.New("SFTP server host is required")
	}
	if strings.ContainsAny(srv, " \t\r\n;|&$`") {
		return "", "", errors.New("invalid characters in SFTP server")
	}
	port := "22"
	if cfg.Port > 0 && cfg.Port <= 65535 {
		port = fmt.Sprintf("%d", cfg.Port)
	}
	return srv, port, nil
}

func (SFTPProvider) TestConnection(ctx context.Context, cfg remotestorage.Config, _ string) (remotestorage.Usage, error) {
	srv, port, err := validateSFTPSpec(cfg)
	if err != nil {
		return remotestorage.Usage{}, err
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(srv, port))
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	banner, err := bufio.NewReader(conn).ReadString('\n')
	if err == nil && !strings.HasPrefix(strings.TrimSpace(banner), "SSH-") {
		err = fmt.Errorf("unexpected SSH banner: %q", strings.TrimSpace(banner))
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	return remotestorage.Usage{Online: true}, nil
}

func (SFTPProvider) Mount(_ context.Context, _ remotestorage.Config) error   { return nil }
func (SFTPProvider) Unmount(_ context.Context, _ remotestorage.Config) error { return nil }

func (p SFTPProvider) Usage(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	return p.TestConnection(ctx, cfg, secret)
}
