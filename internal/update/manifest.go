// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	// DefaultRepo is the canonical public GitHub repository for PUQ-NAS releases.
	DefaultRepo = "puqcloud/puq-nas"
	// DefaultManifestURL points to the latest release manifest without hitting GitHub API rate limits.
	DefaultManifestURL = "https://github.com/puqcloud/puq-nas/releases/latest/download/manifest.json"
	// DefaultReleasePublicKeyHex is the Ed25519 public key embedded in the read-only OS image.
	DefaultReleasePublicKeyHex = "272c764333cbe933e2ecf10065638eecfd63e210c0fca482b5c3abc496dabd3c"
)

// AssetInfo describes one downloadable release artifact and its SHA-256 digest.
type AssetInfo struct {
	Version   string `json:"version,omitempty"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
}

// Manifest is the canonical signed JSON descriptor published with every GitHub Release.
type Manifest struct {
	Version        string     `json:"version"`
	Channel        string     `json:"channel"`
	PublishedAt    string     `json:"published_at"`
	MinUpgradeFrom string     `json:"min_upgrade_from,omitempty"`
	MinBootVersion string     `json:"min_boot_version,omitempty"`
	Changelog      string     `json:"changelog"`
	OSBundle       *AssetInfo `json:"os_bundle,omitempty"`
	BootUSB        *AssetInfo `json:"boot_usb,omitempty"`
	Signature      string     `json:"signature,omitempty"`
	rawJSON        []byte
}

// CanonicalSignBytes returns deterministic JSON bytes of the manifest excluding Signature.
func CanonicalSignBytes(m Manifest) ([]byte, error) {
	cp := m
	cp.Signature = ""
	if cp.OSBundle != nil {
		b := *cp.OSBundle
		cp.OSBundle = &b
	}
	if cp.BootUSB != nil {
		u := *cp.BootUSB
		cp.BootUSB = &u
	}
	return json.Marshal(cp)
}

// SignManifest signs m with a hex-encoded 64-byte Ed25519 private key and populates m.Signature.
func SignManifest(m *Manifest, privKeyHex string) error {
	if m == nil {
		return errors.New("manifest is nil")
	}
	rawKey, err := hex.DecodeString(strings.TrimSpace(privKeyHex))
	if err != nil {
		return fmt.Errorf("decode private key hex: %w", err)
	}
	if len(rawKey) != ed25519.PrivateKeySize {
		return fmt.Errorf("invalid Ed25519 private key length %d (expected %d)", len(rawKey), ed25519.PrivateKeySize)
	}
	payload, err := CanonicalSignBytes(*m)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(ed25519.PrivateKey(rawKey), payload)
	m.Signature = hex.EncodeToString(sig)
	return nil
}

// VerifyManifestSignature verifies m.Signature against pubKeyHex (or DefaultReleasePublicKeyHex if empty).
func VerifyManifestSignature(m Manifest, pubKeyHex string) error {
	if strings.TrimSpace(pubKeyHex) == "" {
		pubKeyHex = DefaultReleasePublicKeyHex
	}
	rawPub, err := hex.DecodeString(strings.TrimSpace(pubKeyHex))
	if err != nil {
		return fmt.Errorf("decode public key hex: %w", err)
	}
	if len(rawPub) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid Ed25519 public key length %d", len(rawPub))
	}
	sigHex := strings.TrimSpace(m.Signature)
	if sigHex == "" {
		return errors.New("manifest signature is missing")
	}
	rawSig, err := hex.DecodeString(sigHex)
	if err != nil {
		return fmt.Errorf("decode signature hex: %w", err)
	}
	if len(rawSig) != ed25519.SignatureSize {
		return fmt.Errorf("invalid signature length %d", len(rawSig))
	}
	payload, err := CanonicalSignBytes(m)
	if err != nil {
		return err
	}
	if ed25519.Verify(ed25519.PublicKey(rawPub), payload, rawSig) {
		return nil
	}
	if len(m.rawJSON) > 0 {
		if rawPayload, ok := stripSignatureFromRawJSON(m.rawJSON); ok {
			if ed25519.Verify(ed25519.PublicKey(rawPub), rawPayload, rawSig) {
				return nil
			}
		}
	}
	return errors.New("manifest Ed25519 signature verification failed")
}

// stripSignatureFromRawJSON reconstructs a compact JSON object from raw without the top-level
// "signature" field while preserving original key order and any unknown future fields.
func stripSignatureFromRawJSON(raw []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false
	}

	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		if key == "signature" {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		keyBytes, err := json.Marshal(key)
		if err != nil {
			return nil, false
		}
		var compactVal bytes.Buffer
		if err := json.Compact(&compactVal, val); err != nil {
			return nil, false
		}
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.Write(compactVal.Bytes())
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	buf.WriteByte('}')
	return buf.Bytes(), true
}

type parsedSemVer struct {
	major int
	minor int
	patch int
	pre   string
}

func parseSemVer(v string) (parsedSemVer, bool) {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if v == "" {
		return parsedSemVer{}, false
	}
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	var pre string
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return parsedSemVer{}, false
	}
	nums := [3]int{}
	for i := 0; i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return parsedSemVer{}, false
		}
		nums[i] = n
	}
	return parsedSemVer{major: nums[0], minor: nums[1], patch: nums[2], pre: pre}, true
}

// CompareSemVer compares two SemVer strings (with optional leading 'v' and '-prerelease').
// Returns 1 if a > b, -1 if a < b, 0 if equal.
func CompareSemVer(a, b string) int {
	pa, okA := parseSemVer(a)
	pb, okB := parseSemVer(b)
	if !okA || !okB {
		sa := strings.TrimPrefix(strings.TrimSpace(a), "v")
		sb := strings.TrimPrefix(strings.TrimSpace(b), "v")
		if sa > sb {
			return 1
		}
		if sa < sb {
			return -1
		}
		return 0
	}
	if pa.major != pb.major {
		if pa.major > pb.major {
			return 1
		}
		return -1
	}
	if pa.minor != pb.minor {
		if pa.minor > pb.minor {
			return 1
		}
		return -1
	}
	if pa.patch != pb.patch {
		if pa.patch > pb.patch {
			return 1
		}
		return -1
	}
	if pa.pre == pb.pre {
		return 0
	}
	// Stable release (empty prerelease) is newer than any prerelease of the same tuple.
	if pa.pre == "" {
		return 1
	}
	if pb.pre == "" {
		return -1
	}
	if pa.pre > pb.pre {
		return 1
	}
	return -1
}

// ComputeCheckSchedule derives a deterministic 8-hour slot offset from Node ID so
// deployments check for updates 3x/day without thundering-herd spikes.
func ComputeCheckSchedule(nodeID string) (startTime string, offsetMin int, offsetSec int) {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		id = "puqnas-default-node"
	}
	sum := sha256.Sum256([]byte(id))
	offsetMin = int(binary.BigEndian.Uint32(sum[:4]) % 480)
	offsetSec = int(sum[4]) % 60
	startTime = fmt.Sprintf("%02d:%02d", offsetMin/60, offsetMin%60)
	return startTime, offsetMin, offsetSec
}
