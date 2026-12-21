// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// PuqDrvManifest describes the declarative metadata inside a .puqdrv archive.
type PuqDrvManifest struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	Vendor        string   `json:"vendor"`
	Category      string   `json:"category"`
	SPDXLicense   string   `json:"spdx_license"`
	EULAText      string   `json:"eula_text,omitempty"`
	KernelRelease string   `json:"kernel_release"`
	Arch          string   `json:"arch"`
	CDIDevice     string   `json:"cdi_device,omitempty"`
	Modules       []string `json:"modules,omitempty"`
}

var (
	driverIDRegex      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	driverVersionRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`)
	driverBinNameRegex = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// ValidateDriverID enforces a safe driver identifier with no path traversal or shell metacharacters.
func ValidateDriverID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "..") || strings.ContainsAny(id, "/\\") || !driverIDRegex.MatchString(id) {
		return fmt.Errorf("invalid driver id %q", id)
	}
	return nil
}

// ValidateDriverVersion enforces a safe driver version string with no path traversal or shell metacharacters.
func ValidateDriverVersion(ver string) error {
	ver = strings.TrimSpace(ver)
	if ver == "" || ver == "." || ver == ".." || strings.Contains(ver, "..") || strings.ContainsAny(ver, "/\\") || !driverVersionRegex.MatchString(ver) {
		return fmt.Errorf("invalid driver version %q", ver)
	}
	return nil
}

// ValidateDriverBinName enforces a safe executable filename under bin/.
func ValidateDriverBinName(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") || !driverBinNameRegex.MatchString(name) {
		return fmt.Errorf("invalid driver binary name %q", name)
	}
	return nil
}

// ValidateDriverModulePath validates a relative .ko module path inside a .puqdrv archive.
func ValidateDriverModulePath(mod string) error {
	mod = strings.TrimSpace(mod)
	if mod == "" || filepath.IsAbs(mod) || strings.ContainsAny(mod, "\\$`\"';|&><\r\n") {
		return fmt.Errorf("invalid driver module path %q", mod)
	}
	clean := filepath.Clean(mod)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || !strings.HasSuffix(clean, ".ko") {
		return fmt.Errorf("unsafe driver module path %q", mod)
	}
	return nil
}

// ExtractPuqDrv validates and unpacks a .puqdrv (tar.gz) package into destRoot.
func ExtractPuqDrv(archivePath, destRoot string) (PuqDrvManifest, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return PuqDrvManifest{}, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return PuqDrvManifest{}, fmt.Errorf("open .puqdrv gzip stream: %w", err)
	}
	defer gz.Close()

	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		return PuqDrvManifest{}, err
	}
	cleanRoot := filepath.Clean(destRoot)
	tr := tar.NewReader(gz)

	var fileCount int
	var totalBytes int64
	const maxFiles = 4096
	const maxTotalBytes = 1024 * 1024 * 1024

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return PuqDrvManifest{}, fmt.Errorf("read .puqdrv tar entry: %w", err)
		}
		fileCount++
		if fileCount > maxFiles {
			return PuqDrvManifest{}, errors.New(".puqdrv exceeds maximum entry count")
		}
		rel := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if rel == "." || rel == "" {
			continue
		}
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return PuqDrvManifest{}, fmt.Errorf("unsafe path in .puqdrv: %q", hdr.Name)
		}
		target := filepath.Join(cleanRoot, rel)
		if !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator)) {
			return PuqDrvManifest{}, fmt.Errorf("path escape in .puqdrv: %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return PuqDrvManifest{}, err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || totalBytes+hdr.Size > maxTotalBytes {
				return PuqDrvManifest{}, errors.New(".puqdrv exceeds maximum extracted size")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return PuqDrvManifest{}, err
			}
			mode := os.FileMode(hdr.Mode & 0o755)
			if mode == 0 {
				mode = 0o644
			}
			outF, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return PuqDrvManifest{}, err
			}
			n, copyErr := io.Copy(outF, io.LimitReader(tr, hdr.Size+1))
			closeErr := outF.Close()
			if copyErr != nil {
				return PuqDrvManifest{}, copyErr
			}
			if closeErr != nil {
				return PuqDrvManifest{}, closeErr
			}
			if n != hdr.Size {
				return PuqDrvManifest{}, fmt.Errorf("truncated file %s in .puqdrv", rel)
			}
			totalBytes += n
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				return PuqDrvManifest{}, fmt.Errorf("absolute symlink not allowed in .puqdrv: %q", hdr.Linkname)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), hdr.Linkname))
			if !strings.HasPrefix(resolved, cleanRoot+string(os.PathSeparator)) {
				return PuqDrvManifest{}, fmt.Errorf("symlink escapes root in .puqdrv: %q", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return PuqDrvManifest{}, err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return PuqDrvManifest{}, err
			}
		}
	}

	manifestBytes, err := os.ReadFile(filepath.Join(cleanRoot, "manifest.json"))
	if err != nil {
		return PuqDrvManifest{}, fmt.Errorf("missing manifest.json in .puqdrv: %w", err)
	}
	var man PuqDrvManifest
	if err := json.Unmarshal(manifestBytes, &man); err != nil {
		return PuqDrvManifest{}, fmt.Errorf("parse manifest.json: %w", err)
	}
	man.ID = strings.TrimSpace(man.ID)
	man.Version = strings.TrimSpace(man.Version)
	if err := ValidateDriverID(man.ID); err != nil {
		return PuqDrvManifest{}, fmt.Errorf("invalid manifest.json id: %w", err)
	}
	if err := ValidateDriverVersion(man.Version); err != nil {
		return PuqDrvManifest{}, fmt.Errorf("invalid manifest.json version: %w", err)
	}
	for _, mod := range man.Modules {
		if err := ValidateDriverModulePath(mod); err != nil {
			return PuqDrvManifest{}, fmt.Errorf("invalid manifest.json module: %w", err)
		}
	}
	if binEntries, bErr := os.ReadDir(filepath.Join(cleanRoot, "bin")); bErr == nil {
		for _, e := range binEntries {
			if err := ValidateDriverBinName(e.Name()); err != nil {
				return PuqDrvManifest{}, fmt.Errorf("invalid bin/ entry in .puqdrv: %w", err)
			}
		}
	}
	if man.Arch != "" && man.Arch != runtime.GOARCH {
		return PuqDrvManifest{}, fmt.Errorf("package architecture %q does not match host %q", man.Arch, runtime.GOARCH)
	}
	if man.EULAText == "" {
		if licBytes, err := os.ReadFile(filepath.Join(cleanRoot, "LICENSE.txt")); err == nil {
			man.EULAText = string(licBytes)
		}
	}

	// Verify SHA256SUMS if included in the bundle.
	if sumBytes, err := os.ReadFile(filepath.Join(cleanRoot, "SHA256SUMS")); err == nil {
		if err := verifySHA256Sums(cleanRoot, string(sumBytes)); err != nil {
			return PuqDrvManifest{}, err
		}
	}
	return man, nil
}

func verifySHA256Sums(rootDir, content string) error {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		expected := strings.ToLower(fields[0])
		rel := strings.TrimPrefix(fields[1], "./")
		rel = strings.TrimPrefix(rel, "*")
		full := filepath.Join(rootDir, filepath.Clean(rel))
		if !strings.HasPrefix(full, filepath.Clean(rootDir)+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe SHA256SUMS path: %q", rel)
		}
		actual, err := sha256HexFile(full)
		if err != nil {
			return fmt.Errorf("checksum missing file %s: %w", rel, err)
		}
		if actual != expected {
			return fmt.Errorf("checksum mismatch for %s: expected %s got %s", rel, expected, actual)
		}
	}
	return nil
}

func sha256HexFile(path string) (string, error) {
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

// FirmwareDownloadProgressFunc receives streaming byte/speed progress during firmware downloads.
type FirmwareDownloadProgressFunc func(phase, message string, downloadedBytes, totalBytes, speedBps int64)

// ResumableDownloadOptions configures HTTP Range resumption, automatic retries, and idle-stall timeouts for slow links.
type ResumableDownloadOptions struct {
	ExpectedSize int64
	ExpectedSHA  string
	MaxAttempts  int
	StallTimeout time.Duration
	Client       *http.Client
	OnProgress   func(downloaded, total, speed int64)
	OnLog        func(msg string)
}

func newStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 45 * time.Second,
			TLSHandshakeTimeout:   30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
}

// StreamDownloadResumable downloads downloadURL into destPath using a persistent destPath+".part" file,
// resuming from existing byte offsets via HTTP Range (206 Partial Content) across transient slow-internet drops.
func StreamDownloadResumable(ctx context.Context, downloadURL, destPath string, opts ResumableDownloadOptions) error {
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	stallTimeout := opts.StallTimeout
	if stallTimeout <= 0 {
		stallTimeout = 45 * time.Second
	}
	client := opts.Client
	if client == nil {
		client = newStreamingHTTPClient()
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}

	// Fast path: destination file already exists and matches expected size/SHA-256.
	if fi, err := os.Stat(destPath); err == nil && fi.Size() > 0 {
		sizeOK := opts.ExpectedSize <= 0 || fi.Size() == opts.ExpectedSize
		shaOK := true
		if sizeOK && opts.ExpectedSHA != "" {
			actual, sErr := sha256HexFile(destPath)
			shaOK = sErr == nil && strings.EqualFold(actual, opts.ExpectedSHA)
		}
		if sizeOK && shaOK {
			if opts.OnProgress != nil {
				opts.OnProgress(fi.Size(), fi.Size(), 0)
			}
			return nil
		}
		_ = os.Remove(destPath)
	}

	partPath := destPath + ".part"
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var offset int64
		if fi, err := os.Stat(partPath); err == nil && fi.Size() > 0 {
			offset = fi.Size()
			if opts.ExpectedSize > 0 && offset > opts.ExpectedSize {
				_ = os.Remove(partPath)
				offset = 0
			}
		}

		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, downloadURL, nil)
		if err != nil {
			cancelAttempt()
			return err
		}
		req.Header.Set("User-Agent", "PUQ-NAS-DriverManager/1.0")
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			if opts.OnLog != nil {
				opts.OnLog(fmt.Sprintf("Resuming %s from %.1f MiB (attempt %d/%d)...", filepath.Base(destPath), float64(offset)/(1024*1024), attempt, maxAttempts))
			}
		} else if attempt > 1 && opts.OnLog != nil {
			opts.OnLog(fmt.Sprintf("Retrying download of %s (attempt %d/%d)...", filepath.Base(destPath), attempt, maxAttempts))
		}

		resp, err := client.Do(req)
		if err != nil {
			cancelAttempt()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = fmt.Errorf("download %s: %w", filepath.Base(destPath), err)
			if attempt < maxAttempts {
				if !sleepWithContext(ctx, retryBackoff(attempt)) {
					return ctx.Err()
				}
			}
			continue
		}

		// Handle HTTP 416 when .part is already complete.
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 && opts.ExpectedSize > 0 && offset == opts.ExpectedSize {
			_ = resp.Body.Close()
			cancelAttempt()
			if err := finalizeDownloadedPart(partPath, destPath, opts.ExpectedSize, opts.ExpectedSHA); err != nil {
				lastErr = err
				_ = os.Remove(partPath)
				continue
			}
			if opts.OnProgress != nil {
				opts.OnProgress(offset, offset, 0)
			}
			return nil
		}

		var outFlags int
		total := opts.ExpectedSize
		switch {
		case offset > 0 && resp.StatusCode == http.StatusPartialContent:
			outFlags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			if resp.ContentLength > 0 {
				total = offset + resp.ContentLength
			}
		case resp.StatusCode == http.StatusOK:
			offset = 0
			outFlags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
			if resp.ContentLength > 0 {
				total = resp.ContentLength
			}
		default:
			status := resp.StatusCode
			_ = resp.Body.Close()
			cancelAttempt()
			lastErr = fmt.Errorf("download %s returned HTTP %d", filepath.Base(destPath), status)
			// Do not retry deterministic 4xx (except 408/429/416).
			if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests && status != http.StatusRequestedRangeNotSatisfiable {
				return lastErr
			}
			if status == http.StatusRequestedRangeNotSatisfiable {
				_ = os.Remove(partPath)
			}
			if attempt < maxAttempts {
				if !sleepWithContext(ctx, retryBackoff(attempt)) {
					return ctx.Err()
				}
			}
			continue
		}

		out, oErr := os.OpenFile(partPath, outFlags, 0o644)
		if oErr != nil {
			_ = resp.Body.Close()
			cancelAttempt()
			return oErr
		}

		// Per-chunk stall watchdog: cancels attemptCtx only if zero bytes arrive within stallTimeout,
		// allowing arbitrarily long multi-hour downloads over slow links as long as bytes keep trickling.
		lastActivity := make(chan struct{}, 1)
		watchdogDone := make(chan struct{})
		go func() {
			timer := time.NewTimer(stallTimeout)
			defer timer.Stop()
			for {
				select {
				case <-watchdogDone:
					return
				case <-attemptCtx.Done():
					return
				case <-lastActivity:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(stallTimeout)
				case <-timer.C:
					cancelAttempt()
					return
				}
			}
		}()

		buf := make([]byte, 256*1024)
		downloaded := offset
		var sessionBytes int64
		started := time.Now()
		lastReport := time.Time{}
		var streamErr error

		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				select {
				case lastActivity <- struct{}{}:
				default:
				}
				if _, wErr := out.Write(buf[:n]); wErr != nil {
					streamErr = wErr
					break
				}
				downloaded += int64(n)
				sessionBytes += int64(n)
				now := time.Now()
				if opts.OnProgress != nil && (now.Sub(lastReport) >= 200*time.Millisecond || errors.Is(rErr, io.EOF)) {
					lastReport = now
					var speed int64
					if el := now.Sub(started).Seconds(); el > 0.2 {
						speed = int64(float64(sessionBytes) / el)
					}
					opts.OnProgress(downloaded, total, speed)
				}
			}
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				streamErr = rErr
				break
			}
		}

		close(watchdogDone)
		_ = resp.Body.Close()
		closeErr := out.Close()
		cancelAttempt()

		if ctx.Err() != nil {
			// User cancelled: keep .part intact so a subsequent Download & Install resumes!
			return ctx.Err()
		}
		if streamErr == nil && closeErr != nil {
			streamErr = closeErr
		}
		if streamErr == nil && total > 0 && downloaded < total {
			streamErr = fmt.Errorf("incomplete stream (%d / %d bytes)", downloaded, total)
		}
		if streamErr != nil {
			lastErr = fmt.Errorf("stream %s: %w", filepath.Base(destPath), streamErr)
			if attempt < maxAttempts {
				if opts.OnLog != nil {
					opts.OnLog(fmt.Sprintf("Connection interrupted at %.1f MiB (%v); resuming automatically...", float64(downloaded)/(1024*1024), streamErr))
				}
				if !sleepWithContext(ctx, retryBackoff(attempt)) {
					return ctx.Err()
				}
				continue
			}
			return lastErr
		}

		if err := finalizeDownloadedPart(partPath, destPath, total, opts.ExpectedSHA); err != nil {
			lastErr = err
			// Corrupt content (SHA-256 mismatch): discard .part so next attempt fetches cleanly.
			_ = os.Remove(partPath)
			if attempt < maxAttempts {
				if opts.OnLog != nil {
					opts.OnLog(fmt.Sprintf("Checksum verification failed for %s (%v); re-downloading...", filepath.Base(destPath), err))
				}
				if !sleepWithContext(ctx, retryBackoff(attempt)) {
					return ctx.Err()
				}
				continue
			}
			return lastErr
		}

		if opts.OnProgress != nil {
			opts.OnProgress(downloaded, downloaded, 0)
		}
		return nil
	}

	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("failed to download %s after %d attempts", filepath.Base(destPath), maxAttempts)
}

func finalizeDownloadedPart(partPath, destPath string, expectedSize int64, expectedSHA string) error {
	fi, err := os.Stat(partPath)
	if err != nil {
		return err
	}
	if expectedSize > 0 && fi.Size() != expectedSize {
		return fmt.Errorf("size mismatch for %s: got %d bytes, expected %d", filepath.Base(destPath), fi.Size(), expectedSize)
	}
	if expectedSHA != "" {
		actualSHA, err := sha256HexFile(partPath)
		if err != nil {
			return err
		}
		if !strings.EqualFold(actualSHA, expectedSHA) {
			return fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", filepath.Base(destPath), strings.ToLower(expectedSHA), actualSHA)
		}
	}
	return os.Rename(partPath, destPath)
}

func retryBackoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 1 * time.Second
	case 2:
		return 2 * time.Second
	case 3:
		return 4 * time.Second
	default:
		return 6 * time.Second
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// DownloadAndExtractDebianFirmware fetches a Debian non-free-firmware .deb, verifies SHA-256,
// and extracts only the matching firmware subdirectories into destDir.
func DownloadAndExtractDebianFirmware(ctx context.Context, suite, pkgName string, subdirs []string, destDir string) error {
	return DownloadAndExtractDebianFirmwareWithProgress(ctx, suite, pkgName, subdirs, destDir, "", nil)
}

// DownloadAndExtractDebianFirmwareWithProgress streams a Debian non-free-firmware .deb into tempBaseDir
// (e.g. @puq-temp/downloads) with HTTP Range resume & retries, reports live download progress,
// verifies SHA-256, caches verified .deb files in @puq-temp/downloads, and extracts firmware blobs.
func DownloadAndExtractDebianFirmwareWithProgress(
	ctx context.Context,
	suite, pkgName string,
	subdirs []string,
	destDir, tempBaseDir string,
	onProgress FirmwareDownloadProgressFunc,
) error {
	if suite == "" {
		suite = "trixie"
	}
	client := newStreamingHTTPClient()
	mirror := "https://deb.debian.org/debian"
	indexURL := fmt.Sprintf("%s/dists/%s/non-free-firmware/binary-%s/Packages.xz", mirror, suite, runtime.GOARCH)

	if onProgress != nil {
		onProgress("downloading", fmt.Sprintf("Fetching Debian %s firmware catalog index...", suite), 0, 0, 0)
	}

	persistentCache := strings.TrimSpace(tempBaseDir) != ""
	var stageDir string
	if persistentCache {
		stageDir = filepath.Join(strings.TrimSpace(tempBaseDir), "downloads")
		if err := os.MkdirAll(stageDir, 0o755); err != nil {
			return err
		}
	} else {
		var err error
		stageDir, err = os.MkdirTemp("", "puqdrv-fw-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stageDir)
	}

	indexXZPath := filepath.Join(stageDir, fmt.Sprintf("Packages-%s-%s-non-free-firmware.xz", suite, runtime.GOARCH))
	_ = os.Remove(indexXZPath) // Always refresh small (~30 KiB) catalog index with resumable retry.
	if err := StreamDownloadResumable(ctx, indexURL, indexXZPath, ResumableDownloadOptions{
		MaxAttempts:  5,
		StallTimeout: 30 * time.Second,
		Client:       client,
	}); err != nil {
		return fmt.Errorf("fetch Debian firmware index: %w", err)
	}

	xzCmd := exec.CommandContext(ctx, "xz", "-dc", indexXZPath)
	indexRaw, err := xzCmd.Output()
	if err != nil {
		return fmt.Errorf("decompress Packages.xz: %w", err)
	}

	debRel, expectedSHA := findDebPackageMeta(string(indexRaw), pkgName)
	if debRel == "" || expectedSHA == "" {
		return fmt.Errorf("package %q not found in Debian %s non-free-firmware", pkgName, suite)
	}

	shaShort := strings.ToLower(expectedSHA)
	if len(shaShort) > 12 {
		shaShort = shaShort[:12]
	}
	debPath := filepath.Join(stageDir, fmt.Sprintf("%s_%s.deb", pkgName, shaShort))

	if err := StreamDownloadResumable(ctx, mirror+"/"+strings.TrimPrefix(debRel, "/"), debPath, ResumableDownloadOptions{
		ExpectedSHA:  strings.ToLower(expectedSHA),
		MaxAttempts:  8,
		StallTimeout: 45 * time.Second,
		Client:       client,
		OnProgress: func(dl, tot, speed int64) {
			if onProgress != nil {
				onProgress("downloading", fmt.Sprintf("Downloading %s...", pkgName), dl, tot, speed)
			}
		},
	}); err != nil {
		return fmt.Errorf("download %s: %w", pkgName, err)
	}

	var finalSize int64
	if fi, err := os.Stat(debPath); err == nil {
		finalSize = fi.Size()
	}
	if onProgress != nil {
		onProgress("extracting", fmt.Sprintf("Extracting verified %s firmware blobs...", pkgName), finalSize, finalSize, 0)
	}
	return extractFirmwareFromDeb(ctx, debPath, subdirs, destDir)
}

func findDebPackageMeta(packagesText, pkgName string) (filename, sha256Hex string) {
	scanner := bufio.NewScanner(strings.NewReader(packagesText))
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	var curPkg, curFile, curSHA string
	flush := func() bool {
		return curPkg == pkgName && curFile != "" && curSHA != ""
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if flush() {
				return curFile, curSHA
			}
			curPkg, curFile, curSHA = "", "", ""
			continue
		}
		if strings.HasPrefix(line, "Package: ") {
			curPkg = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
		} else if strings.HasPrefix(line, "Filename: ") {
			curFile = strings.TrimSpace(strings.TrimPrefix(line, "Filename: "))
		} else if strings.HasPrefix(line, "SHA256: ") {
			curSHA = strings.TrimSpace(strings.TrimPrefix(line, "SHA256: "))
		}
	}
	if flush() {
		return curFile, curSHA
	}
	return "", ""
}

func extractFirmwareFromDeb(ctx context.Context, debPath string, subdirs []string, destDir string) error {
	f, err := os.Open(debPath)
	if err != nil {
		return err
	}
	defer f.Close()

	magic := make([]byte, 8)
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != "!<arch>\n" {
		return errors.New("invalid .deb ar archive header")
	}

	for {
		var hdr [60]byte
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		name := strings.TrimSpace(strings.TrimSuffix(string(hdr[0:16]), "/"))
		sizeStr := strings.TrimSpace(string(hdr[48:58]))
		size, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || size < 0 {
			return fmt.Errorf("invalid ar member size %q", sizeStr)
		}

		if strings.HasPrefix(name, "data.tar") {
			lr := io.LimitReader(f, size)
			var tarStream io.Reader = lr
			var gz *gzip.Reader
			var xzCmd *exec.Cmd
			if strings.HasSuffix(name, ".gz") {
				gz, err = gzip.NewReader(lr)
				if err != nil {
					return err
				}
				defer gz.Close()
				tarStream = gz
			} else if strings.HasSuffix(name, ".xz") {
				xzCmd = exec.CommandContext(ctx, "xz", "-dc")
				xzCmd.Stdin = lr
				pipe, pErr := xzCmd.StdoutPipe()
				if pErr != nil {
					return pErr
				}
				if sErr := xzCmd.Start(); sErr != nil {
					return sErr
				}
				tarStream = pipe
			} else if strings.HasSuffix(name, ".zst") {
				xzCmd = exec.CommandContext(ctx, "zstd", "-dc")
				xzCmd.Stdin = lr
				pipe, pErr := xzCmd.StdoutPipe()
				if pErr != nil {
					return pErr
				}
				if sErr := xzCmd.Start(); sErr != nil {
					return sErr
				}
				tarStream = pipe
			}

			err = extractTarFirmware(tarStream, subdirs, destDir)
			if xzCmd != nil {
				_ = xzCmd.Wait()
			}
			return err
		}

		if _, err := io.CopyN(io.Discard, f, size); err != nil {
			return err
		}
		if size%2 == 1 {
			_, _ = io.CopyN(io.Discard, f, 1)
		}
	}
	return errors.New("data.tar.* member missing in .deb")
}

func extractTarFirmware(r io.Reader, subdirs []string, destDir string) error {
	tr := tar.NewReader(r)
	cleanDest := filepath.Clean(destDir)
	extractedFiles := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.Clean(strings.TrimPrefix(hdr.Name, "./")), "/")
		var fwRel string
		switch {
		case strings.HasPrefix(rel, "usr/lib/firmware/"):
			fwRel = strings.TrimPrefix(rel, "usr/lib/firmware/")
		case strings.HasPrefix(rel, "lib/firmware/"):
			fwRel = strings.TrimPrefix(rel, "lib/firmware/")
		default:
			continue
		}
		if len(subdirs) > 0 {
			matched := false
			for _, sub := range subdirs {
				if fwRel == sub || strings.HasPrefix(fwRel, sub+"/") {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		target := filepath.Join(cleanDest, fwRel)
		if !strings.HasPrefix(target, cleanDest+string(os.PathSeparator)) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, cErr := io.Copy(out, io.LimitReader(tr, hdr.Size+1))
			_ = out.Close()
			if cErr != nil {
				return cErr
			}
			extractedFiles++
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			_ = os.Symlink(hdr.Linkname, target)
			extractedFiles++
		}
	}
	if len(subdirs) > 0 && extractedFiles == 0 {
		return fmt.Errorf("no matching firmware blobs (%s) found in Debian firmware package", strings.Join(subdirs, ", "))
	}
	return nil
}
