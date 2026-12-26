// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxManifestBytes = 256 * 1024
	userAgent        = "PUQ-NAS-Updater/1.0"
)

// DownloadProgress captures live download and verification telemetry.
type DownloadProgress struct {
	Operation       string `json:"operation"` // "os_bundle" | "boot_usb" | "combined_boot_usb" | "combined_os_bundle"
	State           string `json:"state"`     // "downloading" | "verifying" | "decompressing" | "verifying_image" | "flashing" | "verifying_flash" | "syncing_metadata" | "staging" | "completed" | "failed" | "cancelled"
	Filename        string `json:"filename"`
	DownloadedBytes int64  `json:"downloaded_bytes"`
	TotalBytes      int64  `json:"total_bytes"`
	Percent         int    `json:"percent"`
	SpeedBps        int64  `json:"speed_bps"`
	ETASec          int64  `json:"eta_sec"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at"`
	UpdatedAt       string `json:"updated_at"`
}

// FetchManifest fetches manifest.json with ETag/If-None-Match support.
func FetchManifest(ctx context.Context, client *http.Client, manifestURL, etag string) (*Manifest, string, bool, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("build manifest request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", strings.TrimSpace(etag))
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("fetch manifest: %w", err)
	}
	defer resp.Body.Close()

	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return nil, newETag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("manifest HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("read manifest: %w", err)
	}
	if len(raw) > maxManifestBytes {
		return nil, "", false, errors.New("manifest exceeds 256 KiB limit")
	}

	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", false, fmt.Errorf("parse manifest JSON: %w", err)
	}
	m.rawJSON = append([]byte(nil), raw...)
	if strings.TrimSpace(m.Version) == "" {
		return nil, "", false, errors.New("manifest version is empty")
	}
	return &m, newETag, false, nil
}

// DownloadResumable downloads rawURL into dstPath using a .part file and HTTP Range resume.
// If expectedSHA256 is non-empty, the completed file is verified before atomic rename.
func DownloadResumable(
	ctx context.Context,
	client *http.Client,
	rawURL string,
	dstPath string,
	expectedSize int64,
	expectedSHA256 string,
	onProgress func(DownloadProgress),
) error {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Minute}
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return fmt.Errorf("prepare download dir: %w", err)
	}

	partPath := dstPath + ".part"
	var existing int64
	if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() {
		if expectedSize > 0 && st.Size() > expectedSize {
			_ = os.Remove(partPath)
		} else {
			existing = st.Size()
		}
	}

	startedAt := time.Now().UTC()
	emit := func(state string, downloaded, total, speed int64, eta int64, errMsg string) {
		if onProgress == nil {
			return
		}
		pct := 0
		if total > 0 {
			pct = int((downloaded * 100) / total)
			if pct > 100 {
				pct = 100
			}
		}
		onProgress(DownloadProgress{
			State:           state,
			Filename:        filepath.Base(dstPath),
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Percent:         pct,
			SpeedBps:        speed,
			ETASec:          eta,
			Error:           errMsg,
			StartedAt:       startedAt.Format(time.RFC3339),
			UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
		})
	}

	if expectedSize <= 0 || existing < expectedSize {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return fmt.Errorf("build download request: %w", err)
		}
		req.Header.Set("User-Agent", userAgent)
		if existing > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existing))
		}

		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("download %s: %w", filepath.Base(dstPath), err)
		}
		defer resp.Body.Close()

		var flags int
		var offset int64
		total := expectedSize
		switch resp.StatusCode {
		case http.StatusPartialContent:
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			offset = existing
			if total <= 0 && resp.ContentLength > 0 {
				total = offset + resp.ContentLength
			}
		case http.StatusOK:
			flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
			offset = 0
			if resp.ContentLength > 0 {
				total = resp.ContentLength
			}
		case http.StatusRequestedRangeNotSatisfiable:
			if expectedSize > 0 && existing == expectedSize {
				offset = existing
				total = expectedSize
				goto verifyFile
			}
			_ = os.Remove(partPath)
			return fmt.Errorf("download range rejected (HTTP 416) for %s", filepath.Base(dstPath))
		default:
			return fmt.Errorf("download %s failed with HTTP %d", filepath.Base(dstPath), resp.StatusCode)
		}

		f, err := os.OpenFile(partPath, flags, 0o600)
		if err != nil {
			return fmt.Errorf("open part file: %w", err)
		}

		buf := make([]byte, 128*1024)
		downloaded := offset
		sessionBytes := int64(0)
		lastEmit := time.Now()
		emit("downloading", downloaded, total, 0, 0, "")

		for {
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				return err
			}
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				if _, wErr := f.Write(buf[:n]); wErr != nil {
					_ = f.Close()
					return fmt.Errorf("write part file: %w", wErr)
				}
				downloaded += int64(n)
				sessionBytes += int64(n)
				if time.Since(lastEmit) >= 500*time.Millisecond {
					elapsed := time.Since(startedAt).Seconds()
					var speed int64
					var eta int64
					if elapsed > 0.1 {
						speed = int64(float64(sessionBytes) / elapsed)
					}
					if speed > 0 && total > downloaded {
						eta = (total - downloaded) / speed
					}
					emit("downloading", downloaded, total, speed, eta, "")
					lastEmit = time.Now()
				}
			}
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				_ = f.Close()
				return fmt.Errorf("read download stream: %w", rErr)
			}
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("close part file: %w", err)
		}
		emit("downloading", downloaded, total, 0, 0, "")
	}

verifyFile:
	emit("verifying", expectedSize, expectedSize, 0, 0, "")
	if expectedSHA256 != "" {
		actual, err := fileSHA256Hex(partPath)
		if err != nil {
			_ = os.Remove(partPath)
			return err
		}
		if !strings.EqualFold(actual, strings.TrimSpace(expectedSHA256)) {
			_ = os.Remove(partPath)
			return fmt.Errorf("SHA-256 mismatch for %s (got %s, expected %s)", filepath.Base(dstPath), actual, expectedSHA256)
		}
	}

	if err := os.Rename(partPath, dstPath); err != nil {
		return fmt.Errorf("finalize downloaded file: %w", err)
	}
	return nil
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
