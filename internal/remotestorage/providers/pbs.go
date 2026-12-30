// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

// PBSClientBinaryResolver returns the path to proxmox-backup-client (e.g. in @puq-system or PATH).
type PBSClientBinaryResolver func(ctx context.Context) string

// PBSSnapshot represents one backup snapshot returned by proxmox-backup-client.
type PBSSnapshot struct {
	BackupType  string `json:"backup-type"`
	BackupID    string `json:"backup-id"`
	BackupTime  int64  `json:"backup-time"`
	Size        uint64 `json:"size"`
	Comment     string `json:"comment,omitempty"`
	Protected   bool   `json:"protected,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// PBSProvider implements remotestorage.Provider for external Proxmox Backup Server datastores.
type PBSProvider struct {
	ResolveBinary PBSClientBinaryResolver
}

func (PBSProvider) Type() remotestorage.Type { return remotestorage.TypePBS }

func (p PBSProvider) binary(ctx context.Context) (string, error) {
	if p.ResolveBinary != nil {
		if b := strings.TrimSpace(p.ResolveBinary(ctx)); b != "" {
			return b, nil
		}
	}
	if lp, err := exec.LookPath("proxmox-backup-client"); err == nil {
		return lp, nil
	}
	for _, pat := range []string{
		"/mnt/volumes/*/@puq-system/packages/pbs-client/proxmox-backup-client",
		"/mnt/*/*/@puq-system/packages/pbs-client/proxmox-backup-client",
		"/mnt/*/@puq-system/packages/pbs-client/proxmox-backup-client",
	} {
		if matches, gerr := filepath.Glob(pat); gerr == nil {
			for _, m := range matches {
				if st, serr := os.Stat(m); serr == nil && !st.IsDir() {
					return m, nil
				}
			}
		}
	}
	return "", errors.New("proxmox-backup-client is not installed")
}

func BuildPBSRepositorySpec(cfg remotestorage.Config) (string, error) {
	srv := strings.TrimSpace(cfg.Server)
	ds := strings.TrimSpace(cfg.Datastore)
	auth := strings.TrimSpace(cfg.AuthID)
	if srv == "" || ds == "" || auth == "" {
		return "", errors.New("PBS server, datastore, and auth_id are required")
	}
	if strings.ContainsAny(srv, " \t\n\r/@") || strings.ContainsAny(ds, " \t\n\r/") {
		return "", errors.New("invalid characters in PBS server or datastore")
	}
	if !strings.Contains(srv, ":") {
		srv += ":8007"
	}
	return fmt.Sprintf("%s@%s:%s", auth, srv, ds), nil
}

func buildPBSEnv(secret, fingerprint string) []string {
	env := os.Environ()
	if secret != "" {
		env = append(env, "PBS_PASSWORD="+secret)
	}
	if fp := strings.TrimSpace(fingerprint); fp != "" {
		env = append(env, "PBS_FINGERPRINT="+fp)
	}
	return env
}

func (p PBSProvider) TestConnection(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	return p.Usage(ctx, cfg, secret)
}

func (PBSProvider) Mount(_ context.Context, _ remotestorage.Config) error   { return nil }
func (PBSProvider) Unmount(_ context.Context, _ remotestorage.Config) error { return nil }

func (p PBSProvider) Usage(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	bin, err := p.binary(ctx)
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	repo, err := BuildPBSRepositorySpec(cfg)
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	args := []string{"status", "--repository", repo, "--output-format", "json"}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	res, err := sysexec.RunInDir(ctx, 15*time.Second, "", buildPBSEnv(secret, cfg.Fingerprint), nil, bin, args...)
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	var raw struct {
		Total uint64 `json:"total"`
		Used  uint64 `json:"used"`
		Avail uint64 `json:"avail"`
	}
	if uerr := json.Unmarshal([]byte(res.Stdout), &raw); uerr != nil {
		return remotestorage.Usage{Online: true}, nil
	}
	return remotestorage.Usage{
		Online:     true,
		Mounted:    true,
		TotalBytes: raw.Total,
		UsedBytes:  raw.Used,
		FreeBytes:  raw.Avail,
	}, nil
}

// ListSnapshots queries snapshots from the external PBS datastore (optionally scoped by namespace).
func (p PBSProvider) ListSnapshots(ctx context.Context, cfg remotestorage.Config, secret string) ([]PBSSnapshot, error) {
	bin, err := p.binary(ctx)
	if err != nil {
		return nil, err
	}
	repo, err := BuildPBSRepositorySpec(cfg)
	if err != nil {
		return nil, err
	}
	args := []string{"snapshot", "list", "--repository", repo, "--output-format", "json"}
	if ns := strings.TrimSpace(cfg.Namespace); ns != "" {
		args = append(args, "--ns", ns)
	}
	res, err := sysexec.RunInDir(ctx, 20*time.Second, "", buildPBSEnv(secret, cfg.Fingerprint), nil, bin, args...)
	if err != nil {
		return nil, err
	}
	var snaps []PBSSnapshot
	if strings.TrimSpace(res.Stdout) == "" {
		return []PBSSnapshot{}, nil
	}
	if err := json.Unmarshal([]byte(res.Stdout), &snaps); err != nil {
		return nil, fmt.Errorf("parse PBS snapshot list: %w", err)
	}
	return snaps, nil
}
