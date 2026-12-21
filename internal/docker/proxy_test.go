// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startMockDockerUpstream(t *testing.T, handler http.HandlerFunc) (string, func()) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "upstream.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen mock upstream: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	return sock, func() {
		_ = srv.Close()
		_ = os.Remove(sock)
	}
}

func TestSocketProxyReadOnly(t *testing.T) {
	sock, cleanup := startMockDockerUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/app1/json" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "app1",
				"Config": map[string]any{
					"Labels": map[string]string{"puqnas.scope": "app"},
					"Env":    []string{"SECRET=123"},
				},
			})
			return
		}
		_, _ = w.Write([]byte("OK"))
	})
	defer cleanup()

	proxy, err := NewSocketProxy(AccessReadOnly, sock, "", nil)
	if err != nil {
		t.Fatalf("NewSocketProxy: %v", err)
	}
	h := proxy.Handler()

	// Allowed GET with Env redaction for app-scoped containers
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1.45/containers/app1/json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SECRET=123") {
		t.Fatalf("expected app Env to be redacted, got %s", rec.Body.String())
	}

	// Blocked POST
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/containers/create", strings.NewReader(`{}`)))
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for POST on readonly proxy, got %d", rec2.Code)
	}
}

func TestSocketProxyUserScopeGuardrails(t *testing.T) {
	var lastCreated map[string]any
	sock, cleanup := startMockDockerUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch stripDockerAPIVersion(r.URL.Path) {
		case "/containers/app1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Config": map[string]any{"Labels": map[string]string{"puqnas.scope": "app"}},
			})
		case "/containers/user1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Config": map[string]any{"Labels": map[string]string{"puqnas.scope": "user"}},
			})
		case "/containers/create":
			_ = json.NewDecoder(r.Body).Decode(&lastCreated)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"new1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	defer cleanup()

	proxy, err := NewSocketProxy(AccessUserScope, sock, "", func(hostPath string) bool {
		return strings.HasPrefix(hostPath, "/mnt/volumes/vol1/@puq-docker-user/")
	})
	if err != nil {
		t.Fatalf("NewSocketProxy: %v", err)
	}
	h := proxy.Handler()

	// Block privileged
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/containers/create", strings.NewReader(`{"HostConfig":{"Privileged":true}}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for privileged, got %d", rec.Code)
	}

	// Block host bind outside allowlist
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/containers/create", strings.NewReader(`{"HostConfig":{"Binds":["/mnt/md0:/host"]}}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /mnt/md0 bind, got %d", rec.Code)
	}

	// Block mutating app-scoped container
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/containers/app1/stop", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for stopping scope=app container, got %d", rec.Code)
	}

	// Allow user-scoped container mutation
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/containers/user1/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for stopping scope=user container, got %d", rec.Code)
	}

	// Allow valid user create and force puqnas.scope=user label
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1.45/containers/create", strings.NewReader(`{"Image":"alpine","HostConfig":{"Binds":["/mnt/volumes/vol1/@puq-docker-user/stack1:/data"]}}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid user_scope create, got %d: %s", rec.Code, rec.Body.String())
	}
	labels, _ := lastCreated["Labels"].(map[string]any)
	if labels["puqnas.scope"] != "user" {
		t.Fatalf("expected puqnas.scope=user injected, got %+v", labels)
	}
}
