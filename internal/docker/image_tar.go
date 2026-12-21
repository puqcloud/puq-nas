// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

// BuildScratchBinaryImageTar builds a minimal OCI/Docker `docker load` tarball containing a single static binary.
func BuildScratchBinaryImageTar(imageRef, destPath string, binData []byte, labels map[string]string, entrypoint []string) ([]byte, error) {
	if strings.TrimSpace(imageRef) == "" {
		return nil, fmt.Errorf("imageRef is required")
	}
	destPath = strings.TrimPrefix(path.Clean("/"+destPath), "/")
	if destPath == "" || destPath == "." {
		return nil, fmt.Errorf("valid destPath is required")
	}

	var layerBuf bytes.Buffer
	ltw := tar.NewWriter(&layerBuf)
	now := time.Unix(1700000000, 0).UTC()
	for _, dir := range []string{"etc/", "etc/ssl/", "etc/ssl/certs/", "run/", "run/puq/", "tmp/", "puq/", "puq/slots/"} {
		mode := int64(0o755)
		if dir == "tmp/" {
			mode = 0o1777
		}
		if err := ltw.WriteHeader(&tar.Header{
			Name:     dir,
			Mode:     mode,
			ModTime:  now,
			Typeflag: tar.TypeDir,
		}); err != nil {
			return nil, err
		}
	}
	if err := ltw.WriteHeader(&tar.Header{
		Name:     destPath,
		Mode:     0o755,
		Size:     int64(len(binData)),
		ModTime:  now,
		Typeflag: tar.TypeReg,
	}); err != nil {
		return nil, err
	}
	if _, err := ltw.Write(binData); err != nil {
		return nil, err
	}
	if err := ltw.Close(); err != nil {
		return nil, err
	}
	layerBytes := layerBuf.Bytes()
	layerSum := sha256.Sum256(layerBytes)
	layerDigest := "sha256:" + hex.EncodeToString(layerSum[:])

	if len(entrypoint) == 0 {
		entrypoint = []string{"/" + destPath}
	}
	cfgObj := map[string]any{
		"architecture": "amd64",
		"os":           "linux",
		"created":      now.Format(time.RFC3339),
		"config": map[string]any{
			"Entrypoint": entrypoint,
			"Labels":     labels,
		},
		"rootfs": map[string]any{
			"type":     "layers",
			"diff_ids": []string{layerDigest},
		},
	}
	cfgBytes, err := json.Marshal(cfgObj)
	if err != nil {
		return nil, err
	}
	cfgSum := sha256.Sum256(cfgBytes)
	cfgName := hex.EncodeToString(cfgSum[:]) + ".json"

	manifestObj := []map[string]any{
		{
			"Config":   cfgName,
			"RepoTags": []string{imageRef},
			"Layers":   []string{"layer.tar"},
		},
	}
	manifestBytes, err := json.Marshal(manifestObj)
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{name: "layer.tar", data: layerBytes},
		{name: cfgName, data: cfgBytes},
		{name: "manifest.json", data: manifestBytes},
	} {
		if err := tw.WriteHeader(&tar.Header{
			Name:     entry.name,
			Mode:     0o644,
			Size:     int64(len(entry.data)),
			ModTime:  now,
			Typeflag: tar.TypeReg,
		}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(entry.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
