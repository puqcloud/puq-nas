// SPDX-License-Identifier: GPL-3.0-or-later

package bundle

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	// CompatOK indicates the Boot USB version satisfies the OS bundle minimum requirement.
	CompatOK = "compatible"
	// CompatSoftWarning indicates the system can boot but a Boot USB refresh is recommended.
	CompatSoftWarning = "soft_warning"
	// CompatIncompatible indicates the Boot USB is too old and cannot boot this OS image.
	CompatIncompatible = "incompatible"
)

var requiredEntries = []string{
	"manifest.json",
	"rootfs.squashfs",
	"vmlinuz",
	"initrd.img",
}

// Manifest describes metadata inside a .puqos OS bundle archive.
type Manifest struct {
	OSVersion      string            `json:"os_version"`
	MinBootVersion string            `json:"min_boot_version"`
	BuildDate      string            `json:"build_date"`
	Arch           string            `json:"arch"`
	SHA256         map[string]string `json:"sha256"`
}

// InspectResult contains verified metadata and compatibility results for a .puqos bundle.
type InspectResult struct {
	BundlePath     string   `json:"bundle_path"`
	BundleName     string   `json:"bundle_name"`
	SizeBytes      int64    `json:"size_bytes"`
	Manifest       Manifest `json:"manifest"`
	SHA256Verified bool     `json:"sha256_verified"`
	Compatibility  string   `json:"compatibility"`
	CompatMessage  string   `json:"compat_message"`
}

// USBBundleInfo describes a .puqos bundle discovered on the mounted Boot USB partition.
type USBBundleInfo struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// CheckBootCompatibility compares the running Boot USB version against the bundle's minimum required version.
func CheckBootCompatibility(currentBootVer, minBootVer string) (string, string) {
	if strings.TrimSpace(minBootVer) == "" {
		return CompatOK, "No minimum Boot USB version specified"
	}
	cur, curOK := parseSemver(currentBootVer)
	req, reqOK := parseSemver(minBootVer)
	if !curOK || !reqOK {
		if strings.TrimSpace(currentBootVer) == "" {
			return CompatIncompatible, fmt.Sprintf("Unknown Boot USB version; required Boot USB >= %s", minBootVer)
		}
		return CompatOK, fmt.Sprintf("Boot USB %s checked against requirement %s", currentBootVer, minBootVer)
	}

	if compareSemver(cur, req) < 0 {
		return CompatIncompatible, fmt.Sprintf(
			"Boot USB version %s is older than minimum required %s; flash a Boot USB image >= %s",
			currentBootVer, minBootVer, minBootVer,
		)
	}
	return CompatOK, fmt.Sprintf("Boot USB %s meets minimum requirement %s", currentBootVer, minBootVer)
}

type semver struct {
	major int
	minor int
	patch int
}

func parseSemver(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return semver{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		parts = parts[:3]
	}
	var out semver
	vals := []*int{&out.major, &out.minor, &out.patch}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return semver{}, false
		}
		*vals[i] = n
	}
	return out, true
}

func compareSemver(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	return 0
}

func sanitizeArchiveEntry(name string) (string, error) {
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("archive entry %q uses absolute path", name)
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("archive entry %q escapes target directory", name)
	}
	return cleaned, nil
}

// InspectAndVerify streams a .puqos tar bundle, validates all required entries,
// checks SHA-256 digests against manifest.json, and evaluates Boot USB compatibility.
func InspectAndVerify(tarPath, currentBootVer string) (*InspectResult, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return nil, fmt.Errorf("open bundle: %w", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat bundle: %w", err)
	}

	tr := tar.NewReader(f)
	var manifest Manifest
	foundManifest := false
	hashes := make(map[string]string)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar header: %w", err)
		}

		name, err := sanitizeArchiveEntry(hdr.Name)
		if err != nil {
			return nil, err
		}

		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("unsupported archive entry type for %q", name)
		}

		switch name {
		case "manifest.json":
			data, err := io.ReadAll(io.LimitReader(tr, 1<<20))
			if err != nil {
				return nil, fmt.Errorf("read manifest.json: %w", err)
			}
			if err := json.Unmarshal(data, &manifest); err != nil {
				return nil, fmt.Errorf("parse manifest.json: %w", err)
			}
			foundManifest = true
		case "rootfs.squashfs", "vmlinuz", "initrd.img":
			h := sha256.New()
			if _, err := io.Copy(h, tr); err != nil {
				return nil, fmt.Errorf("hash %s: %w", name, err)
			}
			hashes[name] = hex.EncodeToString(h.Sum(nil))
		}
	}

	if !foundManifest {
		return nil, errors.New("bundle missing manifest.json")
	}
	if manifest.OSVersion == "" {
		return nil, errors.New("manifest.json missing os_version")
	}
	if manifest.Arch != "amd64" {
		return nil, fmt.Errorf("unsupported bundle architecture %q (expected amd64)", manifest.Arch)
	}

	for _, req := range requiredEntries {
		if req == "manifest.json" {
			continue
		}
		actual, ok := hashes[req]
		if !ok {
			return nil, fmt.Errorf("bundle missing required file %q", req)
		}
		expected := strings.ToLower(strings.TrimSpace(manifest.SHA256[req]))
		if expected == "" {
			return nil, fmt.Errorf("manifest.json missing sha256 checksum for %q", req)
		}
		if actual != expected {
			return nil, fmt.Errorf("sha256 mismatch for %s: expected %s, got %s", req, expected, actual)
		}
	}

	compat, msg := CheckBootCompatibility(currentBootVer, manifest.MinBootVersion)
	return &InspectResult{
		BundlePath:     tarPath,
		BundleName:     filepath.Base(tarPath),
		SizeBytes:      st.Size(),
		Manifest:       manifest,
		SHA256Verified: true,
		Compatibility:  compat,
		CompatMessage:  msg,
	}, nil
}

// ExtractToSlot extracts the verified OS payload files into an A/B slot directory.
func ExtractToSlot(tarPath, slotDir string) error {
	if err := os.MkdirAll(slotDir, 0o755); err != nil {
		return fmt.Errorf("create slot directory: %w", err)
	}

	f, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("open bundle for extract: %w", err)
	}
	defer f.Close()

	wanted := map[string]bool{
		"manifest.json":   true,
		"rootfs.squashfs": true,
		"vmlinuz":         true,
		"initrd.img":      true,
	}
	extracted := make(map[string]bool)

	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		name, err := sanitizeArchiveEntry(hdr.Name)
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeDir || !wanted[name] {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected non-regular entry %q", name)
		}

		dstPath := filepath.Join(slotDir, filepath.Base(name))
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return fmt.Errorf("create %s: %w", dstPath, err)
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return fmt.Errorf("write %s: %w", dstPath, err)
		}
		if err := out.Sync(); err != nil {
			out.Close()
			return fmt.Errorf("sync %s: %w", dstPath, err)
		}
		if err := out.Close(); err != nil {
			return fmt.Errorf("close %s: %w", dstPath, err)
		}
		extracted[name] = true
	}

	for _, req := range requiredEntries {
		if !extracted[req] {
			return fmt.Errorf("extraction incomplete: missing %s", req)
		}
	}
	return nil
}

// DiscoverUSBBundles finds .puqos bundle files on the mounted Boot USB partition.
func DiscoverUSBBundles(bootMountDir string) []USBBundleInfo {
	if bootMountDir == "" {
		return []USBBundleInfo{}
	}
	searchDirs := []string{
		filepath.Join(bootMountDir, "images"),
		bootMountDir,
	}

	seen := make(map[string]bool)
	bundles := make([]USBBundleInfo, 0)
	for _, dir := range searchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".puqos") {
				continue
			}
			full := filepath.Join(dir, entry.Name())
			if seen[full] {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			seen[full] = true
			bundles = append(bundles, USBBundleInfo{
				Name:      entry.Name(),
				Path:      full,
				SizeBytes: info.Size(),
			})
		}
	}

	sort.Slice(bundles, func(i, j int) bool {
		return bundles[i].Name < bundles[j].Name
	})
	return bundles
}
