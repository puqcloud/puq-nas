// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"testing"
)

func TestBuildScratchBinaryImageTar(t *testing.T) {
	tarBytes, err := BuildScratchBinaryImageTar(
		"ghcr.io/puqcloud/hello-puq-app:1.0.0",
		"/hello-puq-app",
		[]byte("#!/bin/sh\necho ok\n"),
		map[string]string{"io.puqnas.app.id": "hello-puq-app"},
		[]string{"/hello-puq-app"},
	)
	if err != nil {
		t.Fatalf("BuildScratchBinaryImageTar: %v", err)
	}

	tr := tar.NewReader(bytes.NewReader(tarBytes))
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		files[hdr.Name] = raw
	}

	manifestRaw, ok := files["manifest.json"]
	if !ok {
		t.Fatalf("manifest.json missing")
	}
	var manifest []struct {
		Config   string   `json:"Config"`
		RepoTags []string `json:"RepoTags"`
		Layers   []string `json:"Layers"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if len(manifest) != 1 || manifest[0].RepoTags[0] != "ghcr.io/puqcloud/hello-puq-app:1.0.0" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	if _, ok := files[manifest[0].Config]; !ok {
		t.Fatalf("config file %s missing", manifest[0].Config)
	}
	if _, ok := files["layer.tar"]; !ok {
		t.Fatalf("layer.tar missing")
	}
}
