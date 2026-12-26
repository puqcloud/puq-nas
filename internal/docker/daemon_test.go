// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDaemonManagerInitialStatusAndReadDataRoot(t *testing.T) {
	dm := NewDaemonManager()
	st := dm.Status(context.Background())
	if st.State != "awaiting_storage" {
		t.Fatalf("expected initial state awaiting_storage, got %q", st.State)
	}
	if dm.ConsumeNetworkDBRecovered() {
		t.Fatal("expected ConsumeNetworkDBRecovered initially false")
	}

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "daemon.json")
	if err := os.WriteFile(cfgPath, []byte(`{"data-root": "/mnt/volumes/v1/@puq-docker/data-root"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readDaemonJSONDataRoot(cfgPath); got != "/mnt/volumes/v1/@puq-docker/data-root" {
		t.Fatalf("unexpected data-root: %q", got)
	}
}

func TestSnapshotAutostartContainers(t *testing.T) {
	dataRoot := t.TempDir()
	writeContainer := func(id, cfgJSON, hcJSON string) {
		t.Helper()
		dir := filepath.Join(dataRoot, "containers", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.v2.json"), []byte(cfgJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "hostconfig.json"), []byte(hcJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. always -> included
	writeContainer("c1", `{"ID":"c1","Name":"/web-app","HasBeenManuallyStopped":true,"State":{"Running":false,"ExitCode":0},"Config":{"Labels":{"com.docker.compose.project":"proj","com.docker.compose.service":"web"}}}`, `{"RestartPolicy":{"Name":"always"}}`)
	// 2. unless-stopped + not manually stopped -> included (DB priority 0)
	writeContainer("c2", `{"ID":"c2","Name":"/immich_db","HasBeenManuallyStopped":false,"State":{"Running":true,"ExitCode":0},"Config":{"Labels":{"com.docker.compose.project":"immich","com.docker.compose.service":"postgres"}}}`, `{"RestartPolicy":{"Name":"unless-stopped"}}`)
	// 3. unless-stopped + manually stopped -> excluded
	writeContainer("c3", `{"ID":"c3","Name":"/stopped-app","HasBeenManuallyStopped":true,"State":{"Running":false,"ExitCode":0},"Config":{"Labels":{}}}`, `{"RestartPolicy":{"Name":"unless-stopped"}}`)
	// 4. on-failure + ExitCode 1 -> included
	writeContainer("c4", `{"ID":"c4","Name":"/worker-fail","HasBeenManuallyStopped":false,"State":{"Running":false,"ExitCode":1},"Config":{"Labels":{}}}`, `{"RestartPolicy":{"Name":"on-failure"}}`)
	// 5. on-failure + ExitCode 0 + not running -> excluded
	writeContainer("c5", `{"ID":"c5","Name":"/worker-ok","HasBeenManuallyStopped":false,"State":{"Running":false,"ExitCode":0},"Config":{"Labels":{}}}`, `{"RestartPolicy":{"Name":"on-failure"}}`)
	// 6. no -> excluded
	writeContainer("c6", `{"ID":"c6","Name":"/oneshot","HasBeenManuallyStopped":false,"State":{"Running":true,"ExitCode":0},"Config":{"Labels":{}}}`, `{"RestartPolicy":{"Name":"no"}}`)
	// 7. puqnas.scope=app -> included in Snapshot with IsAppScope=true
	writeContainer("c7", `{"ID":"c7","Name":"/puqapp-hello","HasBeenManuallyStopped":false,"State":{"Running":true,"ExitCode":0},"Config":{"Labels":{"puqnas.scope":"app"}}}`, `{"RestartPolicy":{"Name":"unless-stopped"}}`)

	got := SnapshotAutostartContainers(dataRoot)
	if len(got) != 4 {
		t.Fatalf("expected 4 autostart candidates, got %d: %+v", len(got), got)
	}
	if got[0].ID != "c2" || got[0].Priority != 0 {
		t.Fatalf("expected DB container c2 first with priority 0, got %+v", got[0])
	}
	foundApp := false
	for _, c := range got {
		if c.ID == "c7" && c.IsAppScope {
			foundApp = true
		}
		if c.ID == "c3" || c.ID == "c5" || c.ID == "c6" {
			t.Fatalf("unexpected excluded container in autostart list: %+v", c)
		}
	}
	if !foundApp {
		t.Fatalf("expected c7 with IsAppScope=true in %+v", got)
	}
}
