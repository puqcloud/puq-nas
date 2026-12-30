// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"testing"
)

func FuzzParsePackageArchiveAndManifest(f *testing.F) {
	// Seed with a valid minimal .puqapp tar.gz archive
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	manifest := `{"schema_version":"1.0","id":"fuzz-app","name":"Fuzz App","version":"1.0.0","category":"Utilities","primary_service":"web","execution_mode":"shared-service","windows":[{"id":"main","title":"Main","path":"/","role":"user"}]}`
	compose := `{"services":{"web":{"image":"alpine:latest"}}}`
	for name, body := range map[string]string{
		"puq-app.json": manifest,
		"compose.json": compose,
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gw.Close()
	f.Add(buf.Bytes())
	f.Add([]byte("not-a-tarball"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		pkg, err := ParsePackageArchive(data)
		if err == nil && pkg != nil {
			_ = ValidateManifestAndCompose(&pkg.Manifest, &pkg.Compose)
		}
		var m AppManifest
		var c ComposeDefinition
		if json.Unmarshal(data, &m) == nil {
			NormalizeManifestWindows(&m)
			_ = ValidateManifestAndCompose(&m, &c)
		}
	})
}
