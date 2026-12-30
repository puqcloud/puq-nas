// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestGatewayRoutingIsolationSSEAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	sysSock := filepath.Join(tmp, "system.sock")
	coreSock := filepath.Join(tmp, "core.sock")
	jobsSock := filepath.Join(tmp, "jobs.sock")
	monSock := filepath.Join(tmp, "monitor.sock")
	supSock := filepath.Join(tmp, "supervisor.sock")
	gwSock := filepath.Join(tmp, "gateway.sock")

	// Start mock system service over UDS.
	sysLn, err := svc.ListenUnix(sysSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	sysMux := http.NewServeMux()
	sysMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "system", "locked": false})
	})
	sysMux.HandleFunc("GET /api/v1/system/state", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"stage": "2", "locked": false})
	})
	sysMux.HandleFunc("GET /internal/v1/session/validate", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Session-Token") != "valid-session" {
			svc.WriteJSON(w, http.StatusOK, map[string]any{"authenticated": false})
			return
		}
		svc.WriteJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": "admin", "role": "admin", "is_admin": true, "must_change_password": false})
	})
	sysMux.HandleFunc("GET /internal/v1/vault/key", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"master_key": "top-secret"})
	})
	sysSrv := &http.Server{Handler: sysMux}
	defer func() { _ = sysSrv.Close() }()
	go func() { _ = sysSrv.Serve(sysLn) }()

	// Start mock core storage service over UDS (can be closed mid-test to simulate core outage).
	coreLn, err := svc.ListenUnix(coreSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	coreMux := http.NewServeMux()
	coreMux.HandleFunc("GET /api/v1/storage/overview", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"health_status": "healthy"})
	})
	coreMux.HandleFunc("GET /api/v1/notifications", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	coreSrv := &http.Server{Handler: coreMux}
	go func() { _ = coreSrv.Serve(coreLn) }()

	// Start mock jobs and monitor services over UDS.
	jobsLn, err := svc.ListenUnix(jobsSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	jobsMux := http.NewServeMux()
	jobsMux.HandleFunc("GET /api/v1/jobs", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"jobs": []any{}})
	})
	jobsSrv := &http.Server{Handler: jobsMux}
	defer func() { _ = jobsSrv.Close() }()
	go func() { _ = jobsSrv.Serve(jobsLn) }()

	monLn, err := svc.ListenUnix(monSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	monMux := http.NewServeMux()
	monMux.HandleFunc("GET /api/v1/monitor/status", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"health_status": "healthy"})
	})
	monSrv := &http.Server{Handler: monMux}
	defer func() { _ = monSrv.Close() }()
	go func() { _ = monSrv.Serve(monLn) }()

	// Start real supervisor managing a helper worker named "core".
	mgr, err := supervisor.NewManager([]supervisor.Manifest{
		{
			ID:       "core",
			Name:     "Core Storage",
			Binary:   os.Args[0],
			Args:     []string{"-test.run=TestAPIHelperProcess", "--"},
			Stage:    2,
			Critical: false,
			Env:      map[string]string{"PUQ_API_HELPER": "1"},
		},
	}, filepath.Join(tmp, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	mgr.StopTimeout = 2 * time.Second
	supSrv, err := supervisor.NewServer(mgr, supSock)
	if err != nil {
		t.Fatal(err)
	}
	supSrv.Start()
	if err := mgr.StartStage(2); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mgr.ShutdownAll(ctx)
		_ = supSrv.Shutdown(ctx)
	}()

	gw := NewGateway(GatewayConfig{
		StaticFS: fstest.MapFS{
			"index.html": {Data: []byte("<html>puqnas</html>")},
		},
		SystemSock:     sysSock,
		StorageSock:    coreSock,
		JobsSock:       jobsSock,
		MonitorSock:    monSock,
		SupervisorSock: supSock,
		GatewaySock:    gwSock,
	})
	gwLn, err := svc.ListenUnix(gwSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = gw.Shutdown(ctx)
	}()
	go func() { _ = gw.ServeInternal(gwLn) }()

	pubTS := httptest.NewServer(gw.PublicHandler())
	defer pubTS.Close()

	// 1. Public /internal/* routes must never be exposed (must return 404).
	resInt, err := http.Get(pubTS.URL + "/internal/v1/vault/key")
	if err != nil {
		t.Fatal(err)
	}
	_ = resInt.Body.Close()
	if resInt.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for public /internal/v1/vault/key, got %d", resInt.StatusCode)
	}

	// 2. Proxying to system & core succeeds while both sockets are up.
	resState, err := http.Get(pubTS.URL + "/api/v1/system/state")
	if err != nil || resState.StatusCode != http.StatusOK {
		t.Fatalf("proxied /api/v1/system/state failed: %v status=%v", err, resState)
	}
	_ = resState.Body.Close()

	resOv, err := http.Get(pubTS.URL + "/api/v1/storage/overview")
	if err != nil || resOv.StatusCode != http.StatusOK {
		t.Fatalf("proxied /api/v1/storage/overview failed: %v status=%v", err, resOv)
	}
	_ = resOv.Body.Close()

	resJobs, err := http.Get(pubTS.URL + "/api/v1/jobs")
	if err != nil || resJobs.StatusCode != http.StatusOK {
		t.Fatalf("proxied /api/v1/jobs failed: %v status=%v", err, resJobs)
	}
	_ = resJobs.Body.Close()

	resMon, err := http.Get(pubTS.URL + "/api/v1/monitor/status")
	if err != nil || resMon.StatusCode != http.StatusOK {
		t.Fatalf("proxied /api/v1/monitor/status failed: %v status=%v", err, resMon)
	}
	_ = resMon.Body.Close()

	resIntJobs, err := http.Get(pubTS.URL + "/internal/v1/jobs/enqueue")
	if err != nil || resIntJobs.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on /internal/v1/jobs/enqueue, got %v err=%v", resIntJobs, err)
	}
	_ = resIntJobs.Body.Close()

	// 3. Drop core socket -> /api/v1/storage/overview returns 503 while system & services stay 200.
	_ = coreSrv.Close()
	_ = os.Remove(coreSock)

	resOvDown, err := http.Get(pubTS.URL + "/api/v1/storage/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resOvDown.Body.Close()
	if resOvDown.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when core socket is down, got %d", resOvDown.StatusCode)
	}

	svcReq, _ := http.NewRequest(http.MethodGet, pubTS.URL+"/api/v1/services", nil)
	svcReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-session"})
	svcRes, err := http.DefaultClient.Do(svcReq)
	if err != nil || svcRes.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/v1/services 200 while core is down, got %v", err)
	}
	_ = svcRes.Body.Close()

	// 4. Restarting core via Gateway returns synchronous 200 (keeps Web UI session alive).
	restReq, _ := http.NewRequest(http.MethodPost, pubTS.URL+"/api/v1/services/core/restart", strings.NewReader(`{}`))
	restReq.Header.Set("Origin", pubTS.URL)
	restReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-session"})
	restRes, err := http.DefaultClient.Do(restReq)
	if err != nil || restRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 restarting core through gateway, got status=%d err=%v", restRes.StatusCode, err)
	}
	_ = restRes.Body.Close()

	// 5. Internal event publish over gateway.sock broadcasts to connected public SSE client.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, pubTS.URL+"/api/v1/events", nil)
	sseReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-session"})
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseRes.StatusCode != http.StatusOK {
		t.Fatalf("SSE /api/v1/events failed: status=%v err=%v", sseRes, err)
	}
	defer func() { _ = sseRes.Body.Close() }()

	// Publish event over gateway internal UDS.
	gwUDSClient := svc.NewUnixHTTPClient(gwSock, 2*time.Second)
	pubBody := bytes.NewBufferString(`{"type":"storage.changed","payload":{"reason":"test"}}`)
	pubReq, _ := http.NewRequest(http.MethodPost, "http://unix/internal/v1/events/publish", pubBody)
	pubReq.Header.Set("Content-Type", "application/json")
	pubResp, err := gwUDSClient.Do(pubReq)
	if err != nil || pubResp.StatusCode != http.StatusNoContent {
		t.Fatalf("internal event publish failed: resp=%v err=%v", pubResp, err)
	}
	_ = pubResp.Body.Close()

	reader := bufio.NewReader(sseRes.Body)
	var seen bool
	for i := 0; i < 20; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		if strings.Contains(line, `"reason":"test"`) {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("did not observe published event on /api/v1/events SSE stream")
	}

	var ping map[string]any
	_ = json.NewDecoder(strings.NewReader(`{}`)).Decode(&ping)
}

func TestHTTPTLSMultiplexer(t *testing.T) {
	certPEM, keyPEM, err := installer.GenerateSelfSignedTLS("localhost")
	if err != nil {
		t.Fatalf("GenerateSelfSignedTLS: %v", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()

	httpsSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"tls": r.TLS != nil, "path": r.URL.Path})
		}),
	}
	mux := newHTTPTLSMux(httpsSrv)
	defer func() {
		_ = mux.Shutdown(context.Background())
		_ = httpsSrv.Shutdown(context.Background())
	}()
	go func() {
		_ = mux.Serve(ln, "", "", &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pair},
		})
	}()

	// 1. HTTPS request succeeds on the multiplexed port.
	tlsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := tlsClient.Get("https://" + addr + "/api/v1/version")
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 over HTTPS, got %d", resp.StatusCode)
	}

	// 2. Plaintext HTTP GET / redirects to HTTPS.
	noRedirectClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	respHTTP, err := noRedirectClient.Get("http://" + addr + "/?foo=1")
	if err != nil {
		t.Fatalf("HTTP GET / failed: %v", err)
	}
	_ = respHTTP.Body.Close()
	if respHTTP.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect on plaintext HTTP /, got %d", respHTTP.StatusCode)
	}
	loc := respHTTP.Header.Get("Location")
	if loc != "https://"+addr+"/?foo=1" {
		t.Fatalf("unexpected redirect location: %q", loc)
	}

	// 3. Plaintext HTTP GET /healthz returns 200 JSON with https_required=true.
	respHz, err := noRedirectClient.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("HTTP GET /healthz failed: %v", err)
	}
	defer respHz.Body.Close()
	if respHz.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on plaintext HTTP /healthz, got %d", respHz.StatusCode)
	}
	var hz map[string]any
	if err := json.NewDecoder(respHz.Body).Decode(&hz); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if hz["https_required"] != true {
		t.Fatalf("expected https_required=true, got %#v", hz)
	}
}

func TestGatewayAppRedirectAndRefererIsolation(t *testing.T) {
	gw := NewGateway(GatewayConfig{Addr: "127.0.0.1:0"})
	h := gw.PublicHandler()

	// 1. Unauthenticated browser request to /app/hello-puq-app/ redirects to /?redirect=...
	req := httptest.NewRequest(http.MethodGet, "/app/hello-puq-app/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect for unauthenticated /app/hello-puq-app/, got %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/?redirect=%2Fapp%2Fhello-puq-app%2F" {
		t.Fatalf("unexpected redirect location %q", loc)
	}

	// 2. Host /api/* request originating from /app/* Referer is blocked with 403.
	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil)
	apiReq.Header.Set("Referer", "https://nas.local:3035/app/hello-puq-app/")
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for host /api call from /app Referer, got %d", apiRec.Code)
	}
}
