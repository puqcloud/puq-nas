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
