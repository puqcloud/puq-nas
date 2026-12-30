// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const maxISODownloadBytes int64 = 16 << 30 // 16 GiB cap

var cgnatCIDR = func() *net.IPNet {
	_, n, _ := net.ParseCIDR("100.64.0.0/10")
	return n
}()

func isBlockedDownloadIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if cgnatCIDR != nil && cgnatCIDR.Contains(v4) {
			return true
		}
		// 0.0.0.0/8 "this network"
		if v4[0] == 0 {
			return true
		}
		return false
	}
	// IPv6 Unique Local (fc00::/7)
	if len(ip) == net.IPv6len && (ip[0]&0xfe) == 0xfc {
		return true
	}
	return false
}

func validateExternalHTTPSURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("URL is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("only https:// URLs are allowed")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("URL host is required")
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
		return nil, fmt.Errorf("blocked host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedDownloadIP(ip) {
		return nil, fmt.Errorf("blocked IP address %s", ip.String())
	}
	return u, nil
}

func sanitizeISOFilename(raw string, u *url.URL) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" && u != nil {
		name = filepath.Base(strings.TrimSuffix(u.Path, "/"))
	}
	name = filepath.Base(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", errors.New("valid .iso filename is required")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`+"\x00") {
		return "", errors.New("filename contains invalid characters")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".iso") {
		name += ".iso"
	}
	return name, nil
}

func newAntiSSRFHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   20 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_ string, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if isBlockedDownloadIP(ip) {
				return fmt.Errorf("refusing connection to non-public IP %s", host)
			}
			return nil
		},
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		ResponseHeaderTimeout: 30 * time.Second,
		Proxy:                 nil, // ignore environment proxy to prevent SSRF bypass
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := validateExternalHTTPSURL(req.URL.String()); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			return nil
		},
	}
}

// InspectBackupArchive reads VM configuration and disk metadata from a backup archive or PBS snapshot without extracting disks.
func (m *Manager) InspectBackupArchive(filePath string) (*VMAInspectResult, error) {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return m.inspectPBSBackupArchive(ctx, filePath)
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(clean); err != nil {
		return nil, fmt.Errorf("backup file not found: %w", err)
	}
	low := strings.ToLower(clean)
	if !(strings.HasSuffix(low, ".vma") || strings.HasSuffix(low, ".vma.zst") || strings.HasSuffix(low, ".vma.gz") || strings.HasSuffix(low, ".vma.lzo")) {
		return nil, fmt.Errorf("unsupported backup archive format: %s", filepath.Base(clean))
	}
	res, err := InspectVMA(clean)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// StartISODownloadFromURL streams an external HTTPS ISO image into a datastore's isos/ directory.
func (m *Manager) StartISODownloadFromURL(datastoreID, rawURL, filename, actor string) (*VMOperation, error) {
	parsedURL, err := validateExternalHTTPSURL(rawURL)
	if err != nil {
		return nil, err
	}
	isoName, err := sanitizeISOFilename(filename, parsedURL)
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	sid := strings.TrimSpace(datastoreID)
	if sid == "" {
		sid = m.settings.DefaultStorageID
	}
	ds := m.datastores[sid]
	if ds == nil || ds.Path == "" {
		m.mu.RUnlock()
		return nil, errors.New("target datastore not found")
	}
	if err := m.requireDatastoreOnlineLocked(sid); err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	if !datastoreAllowsContent(ds, "iso") {
		dsName := ds.Name
		m.mu.RUnlock()
		return nil, fmt.Errorf("datastore %q does not allow ISO content", dsName)
	}
	isosDir := filepath.Join(ds.Path, "isos")
	m.mu.RUnlock()

	if err := os.MkdirAll(isosDir, 0o755); err != nil {
		return nil, err
	}
	finalPath := filepath.Join(isosDir, isoName)
	if _, err := os.Stat(finalPath); err == nil {
		return nil, fmt.Errorf("ISO %q already exists in datastore", isoName)
	}

	op, ctx := m.startOperationWithTarget(
		"iso_download",
		fmt.Sprintf("Download ISO (%s)", isoName),
		"download",
		sid,
		"iso",
		isoName,
		"",
		"",
		isoName,
		actor,
		true,
	)

	go func() {
		partPath := finalPath + ".part-" + op.ID
		cleanupPart := func() { _ = os.Remove(partPath) }
		var opErr error
		defer func() {
			if opErr != nil {
				cleanupPart()
			}
			status := "completed"
			summary := fmt.Sprintf("Downloaded %s", isoName)
			errText := ""
			if opErr != nil {
				summary = ""
				errText = opErr.Error()
				if errors.Is(opErr, context.Canceled) {
					status = "cancelled"
				} else {
					status = "failed"
				}
			}
			m.finishOperation(op.ID, status, summary, errText)
		}()

		client := newAntiSSRFHTTPClient()
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
		if rerr != nil {
			opErr = rerr
			return
		}
		req.Header.Set("User-Agent", "PUQ-NAS-VMM/1.0")
		resp, derr := client.Do(req)
		if derr != nil {
			opErr = derr
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			opErr = fmt.Errorf("download failed with HTTP %d", resp.StatusCode)
			return
		}
		if resp.ContentLength > maxISODownloadBytes {
			opErr = fmt.Errorf("remote file exceeds maximum allowed size (%d bytes)", maxISODownloadBytes)
			return
		}

		f, ferr := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if ferr != nil {
			opErr = ferr
			return
		}

		buf := make([]byte, 256*1024)
		var written int64
		total := resp.ContentLength
		lastUpdate := time.Now()
		limited := io.LimitReader(resp.Body, maxISODownloadBytes+1)

		for {
			if ctx.Err() != nil {
				_ = f.Close()
				opErr = context.Canceled
				return
			}
			n, rerr := limited.Read(buf)
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					_ = f.Close()
					opErr = werr
					return
				}
				written += int64(n)
				if written > maxISODownloadBytes {
					_ = f.Close()
					opErr = fmt.Errorf("download exceeded maximum allowed size (%d bytes)", maxISODownloadBytes)
					return
				}
				if time.Since(lastUpdate) >= 350*time.Millisecond {
					lastUpdate = time.Now()
					if total > 0 {
						pct := float64(written) * 100.0 / float64(total)
						if pct > 99.0 {
							pct = 99.0
						}
						m.updateOperation(op.ID, "downloading", pct, written, total, 0, 0, fmt.Sprintf("Downloading %s (%.1f MiB / %.1f MiB)", isoName, float64(written)/(1024*1024), float64(total)/(1024*1024)))
					} else {
						m.updateOperation(op.ID, "downloading", 50, written, total, 0, 0, fmt.Sprintf("Downloading %s (%.1f MiB)", isoName, float64(written)/(1024*1024)))
					}
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = f.Close()
				opErr = rerr
				return
			}
		}
		if cerr := f.Close(); cerr != nil {
			opErr = cerr
			return
		}
		if rerr := os.Rename(partPath, finalPath); rerr != nil {
			opErr = rerr
			return
		}
		m.appendLog("Information", actor, "", fmt.Sprintf("Downloaded ISO %q to datastore %s (%d bytes).", isoName, sid, written))
	}()

	return op, nil
}
