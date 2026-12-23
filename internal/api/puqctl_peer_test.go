// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestGatewayCLIPeerCredAuthAndPublicOnlyMux(t *testing.T) {
	tmp := t.TempDir()
	sysSock := filepath.Join(tmp, "system.sock")
	cliSock := filepath.Join(tmp, "puqctl.sock")

	rt := runtime.NewManager(tmp, "")
	sysSrv := NewSystemServiceServer(rt)
	sysLn, err := svc.ListenUnix(sysSock, 0o600)
	if err != nil {
		t.Fatalf("ListenUnix sys: %v", err)
	}
	defer func() { _ = sysLn.Close() }()
	go func() { _ = sysSrv.Serve(sysLn) }()

	gw := NewGateway(GatewayConfig{
		SystemSock:  sysSock,
		StorageSock: filepath.Join(tmp, "storage.sock"),
		JobsSock:    filepath.Join(tmp, "jobs.sock"),
		MonitorSock: filepath.Join(tmp, "monitor.sock"),
		AppsSock:    filepath.Join(tmp, "apps.sock"),
		CLISock:     cliSock,
	})
	cliLn, err := svc.ListenUnix(cliSock, 0o666)
	if err != nil {
		t.Fatalf("ListenUnix cli: %v", err)
	}
	defer func() { _ = cliLn.Close() }()
	go func() { _ = gw.ServeCLI(cliLn) }()

	cliHTTP := svc.NewUnixHTTPClient(cliSock, 3*time.Second)

	// Verify /internal/ is still blocked (404) on puqctl.sock.
	resInt, err := cliHTTP.Get("http://unix/internal/v1/vault/key")
	if err != nil {
		t.Fatalf("cliHTTP GET /internal/: %v", err)
	}
	_ = resInt.Body.Close()
	if resInt.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on /internal/ via cliSock, got %d", resInt.StatusCode)
	}

	// Verify SO_PEERCRED maps current UID to ResolvePeerUIDSession on /api/v1/auth/whoami.
	resWho, err := cliHTTP.Get("http://unix/api/v1/auth/whoami")
	if err != nil {
		t.Fatalf("cliHTTP GET whoami: %v", err)
	}
	defer func() { _ = resWho.Body.Close() }()
	if resWho.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on whoami, got %d", resWho.StatusCode)
	}
	var who map[string]any
	if err := json.NewDecoder(resWho.Body).Decode(&who); err != nil {
		t.Fatalf("decode whoami: %v", err)
	}
	if _, hasAuth := who["authenticated"]; !hasAuth {
		t.Fatalf("unexpected whoami payload: %+v", who)
	}

	// Verify UID 0 directly in runtime.ResolvePeerUIDSession.
	rootSess := rt.ResolvePeerUIDSession(0)
	if !rootSess.Authenticated || !rootSess.IsAdmin || rootSess.Username != "root" {
		t.Fatalf("expected root admin session, got %+v", rootSess)
	}

	_ = os.Remove(cliSock)
	_ = context.Background()
	_ = httptest.NewRecorder()
	_ = net.ErrClosed
}

func TestGateway4SocketStorageRouting(t *testing.T) {
	tmp := t.TempDir()
	startRoleStub := func(sockName, roleTag string) string {
		sockPath := filepath.Join(tmp, sockName)
		ln, err := svc.ListenUnix(sockPath, 0o600)
		if err != nil {
			t.Fatalf("ListenUnix %s: %v", sockName, err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"role": roleTag, "path": r.URL.Path})
		})
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		return sockPath
	}

	gw := NewGateway(GatewayConfig{
		StorageSock:      startRoleStub("storage.sock", "core"),
		StorageMaintSock: startRoleStub("storage-maint.sock", "maint"),
		FilesSock:        startRoleStub("files.sock", "files"),
		LogsSock:         startRoleStub("logs.sock", "logs"),
	})

	cases := []struct {
		path string
		want string
	}{
		{"/api/v1/storage/overview", "core"},
		{"/api/v1/storage/files/list", "files"},
		{"/api/v1/storage/external/sdb/mount", "files"},
		{"/api/v1/storage/locations", "maint"},
		{"/api/v1/storage/volumes/v1/dedup", "maint"},
		{"/api/v1/storage/pools/p1/scrub", "maint"},
		{"/api/v1/storage/disks/sda/smart", "maint"},
		{"/api/v1/logs/entries", "logs"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		gw.PublicHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("path %s returned %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		if body["role"] != tc.want {
			t.Fatalf("path %s routed to %q, want %q", tc.path, body["role"], tc.want)
		}
	}
}
