// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/backupprovider"
	"github.com/puqcloud/puq-nas/internal/events"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

// GatewayConfig configures the public HTTPS gateway ingress and its internal UDS backends.
type GatewayConfig struct {
	Addr           string
	StaticFS       fs.FS
	SystemSock       string
	StorageSock      string
	StorageMaintSock string
	FilesSock        string
	LogsSock         string
	CoreSock         string
	JobsSock       string
	MonitorSock    string
	AppsSock       string
	VMSock         string
	SupervisorSock string
	GatewaySock    string
	CLISock        string
}

// Gateway serves the Vue SPA, public HTTPS API reverse proxy, service controls, and shared SSE Event Hub.
type Gateway struct {
	cfg            GatewayConfig
	startedAt      time.Time
	bootID         string
	events         *events.Hub
	supervisor     *supervisor.Client
	systemClient   *runtime.SystemClient
	systemHTTP     *http.Client
	coreHTTP       *http.Client
	vmHTTP         *http.Client
	appsHTTP       *http.Client
	backupTokens   *backupprovider.TokenStore
	backupProvider *backupprovider.Service
	publicServer   *http.Server
	internalServer *http.Server
	cliServer      *http.Server
	tlsMux         *httpTLSMux
	connGuard      *sessionConnGuard
}

// NewGateway constructs a configured Gateway routing traffic to system, storage, jobs, monitor, and supervisor sockets.
func NewGateway(cfg GatewayConfig) *Gateway {
	if cfg.Addr == "" {
		cfg.Addr = DefaultAddr
	}
	if cfg.SystemSock == "" {
		cfg.SystemSock = runtime.DefaultSystemSocket
	}
	if cfg.StorageSock == "" {
		cfg.StorageSock = cfg.CoreSock
	}
	if cfg.StorageSock == "" {
		cfg.StorageSock = "/run/puqnas/sockets/storage.sock"
	}
	if cfg.CoreSock == "" {
		cfg.CoreSock = cfg.StorageSock
	}
	if cfg.StorageMaintSock == "" {
		cfg.StorageMaintSock = cfg.StorageSock
	}
	if cfg.FilesSock == "" {
		cfg.FilesSock = cfg.StorageSock
	}
	if cfg.LogsSock == "" {
		cfg.LogsSock = cfg.StorageSock
	}
	if cfg.JobsSock == "" {
		cfg.JobsSock = "/run/puqnas/sockets/jobs.sock"
	}
	if cfg.MonitorSock == "" {
		cfg.MonitorSock = "/run/puqnas/sockets/monitor.sock"
	}
	if cfg.AppsSock == "" {
		cfg.AppsSock = "/run/puqnas/sockets/apps.sock"
	}
	if cfg.VMSock == "" {
		cfg.VMSock = "/run/puqnas/sockets/vm.sock"
	}
	if cfg.GatewaySock == "" {
		cfg.GatewaySock = "/run/puqnas/sockets/gateway.sock"
	}
	if cfg.CLISock == "" {
		cfg.CLISock = "/run/puqnas/puqctl.sock"
	}

	g := &Gateway{
		cfg:          cfg,
		startedAt:    time.Now().UTC(),
		bootID:       readBootID(),
		events:       events.NewHub(),
		systemClient: runtime.NewSystemClient(cfg.SystemSock),
		systemHTTP:   svc.NewUnixHTTPClient(cfg.SystemSock, 3*time.Second),
		coreHTTP:     svc.NewUnixHTTPClient(cfg.StorageSock, 5*time.Second),
		vmHTTP:       svc.NewUnixHTTPClient(cfg.VMSock, 3*time.Second),
		appsHTTP:     svc.NewUnixHTTPClient(cfg.AppsSock, 60*time.Second),
		connGuard:    newSessionConnGuard(),
	}
	g.backupTokens = backupprovider.NewTokenStore(g.systemClient, "")
	g.backupProvider = backupprovider.NewService(backupprovider.ServiceConfig{
		SystemClient:  svc.NewUnixHTTPClient(cfg.SystemSock, 30*time.Second),
		StorageClient: svc.NewUnixHTTPClient(cfg.StorageSock, 120*time.Second),
		VMClient:      svc.NewUnixHTTPClient(cfg.VMSock, 300*time.Second),
		AppsClient:    svc.NewUnixHTTPClient(cfg.AppsSock, 300*time.Second),
		Tokens:        g.backupTokens,
	})
	if cfg.SupervisorSock != "" {
		g.supervisor = supervisor.NewClient(cfg.SupervisorSock)
	}

	g.publicServer = &http.Server{
		Addr: cfg.Addr,
		Handler: svc.RequestIDMiddleware(stripPublicPUQHeadersMiddleware(securityMiddleware(func() runtime.SecurityPublicSnapshot {
			return loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		}, g.buildPublicMux()))),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Minute,
		WriteTimeout:      40 * time.Minute,
		IdleTimeout:       120 * time.Second,
	}

	g.internalServer = &http.Server{
		Handler:           svc.RequestIDMiddleware(g.buildInternalMux()),
		ReadHeaderTimeout: 5 * time.Second,
	}

	return g
}

func (g *Gateway) buildInternalMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", g.handleInternalHealthz)
	mux.HandleFunc("POST /internal/v1/events/publish", g.handleInternalEventPublish)
	return mux
}

func (g *Gateway) buildPublicMux() *http.ServeMux {
	mux := http.NewServeMux()
	systemProxy := newUnixReverseProxy(g.cfg.SystemSock, "System service is currently unavailable")
	storageProxy := newUnixReverseProxy(g.cfg.StorageSock, "Storage service is currently unavailable")
	maintProxy := newUnixReverseProxy(g.cfg.StorageMaintSock, "Storage Maintenance service is currently unavailable")
	filesProxy := newUnixReverseProxy(g.cfg.FilesSock, "Files service is currently unavailable")
	logsProxy := newUnixReverseProxy(g.cfg.LogsSock, "Log Center service is currently unavailable")
	jobsProxy := newUnixReverseProxy(g.cfg.JobsSock, "Jobs service is currently unavailable")
	monitorProxy := newUnixReverseProxy(g.cfg.MonitorSock, "Monitor service is currently unavailable")
	appsProxy := newUnixReverseProxy(g.cfg.AppsSock, "Apps service is currently unavailable")
	vmProxy := newUnixReverseProxy(g.cfg.VMSock, "Virtual Machine service is currently unavailable")

	// Never expose internal UDS contracts on the public interface.
	mux.HandleFunc("/internal/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})

	mux.HandleFunc("GET /healthz", g.handlePublicHealthz)
	mux.HandleFunc("GET /api/v1/events", g.handlePublicEvents)
	mux.HandleFunc("GET /api/v1/auth/whoami", g.handleAuthWhoami)

	mux.HandleFunc("GET /api/v1/services", g.handleServicesList)
	mux.HandleFunc("GET /api/v1/services/{id}", g.handleServiceGet)
	mux.HandleFunc("POST /api/v1/services/{id}/start", g.handleServiceStart)
	mux.HandleFunc("POST /api/v1/services/{id}/stop", g.handleServiceStop)
	mux.HandleFunc("POST /api/v1/services/{id}/restart", g.handleServiceRestart)
	mux.HandleFunc("GET /api/v1/services/{id}/logs", g.handleServiceLogs)
	mux.HandleFunc("GET /api/v1/services/{id}/logs/stream", g.handleServiceLogsStream)

	mux.Handle("/api/v1/storage/", g.withProxyIdentity(routeStorageRequest(storageProxy, maintProxy, filesProxy)))
	mux.Handle("/api/v1/drivers", g.withProxyIdentity(storageProxy))
	mux.Handle("/api/v1/drivers/", g.withProxyIdentity(storageProxy))
	mux.Handle("/api/v1/logs/", g.withProxyIdentity(logsProxy))
	mux.Handle("/api/v1/notifications", g.withProxyIdentity(storageProxy))
	mux.Handle("/api/v1/notifications/", g.withProxyIdentity(storageProxy))
	mux.Handle("/api/v1/jobs", g.withProxyIdentity(jobsProxy))
	mux.Handle("/api/v1/jobs/", g.withProxyIdentity(jobsProxy))
	mux.Handle("/api/v1/monitor/", g.withProxyIdentity(monitorProxy))
	mux.Handle("/api/v1/apps", g.withProxyIdentity(appsProxy))
	mux.Handle("/api/v1/apps/", g.withProxyIdentity(appsProxy))
	mux.Handle("/api/v1/vms", g.withRequiredAppAccess(runtime.AppVirtualMachineManager, g.withProxyIdentity(vmProxy)))
	mux.Handle("/api/v1/vms/", g.withRequiredAppAccess(runtime.AppVirtualMachineManager, g.withWebSocketSessionGuard(runtime.AppVirtualMachineManager, g.withProxyIdentity(vmProxy))))
	mux.Handle("/api/v1/vmm/", g.withRequiredAppAccess(runtime.AppVirtualMachineManager, g.withProxyIdentity(vmProxy)))
	mux.Handle("/api/v1/docker", g.withProxyIdentity(appsProxy))
	mux.Handle("/api/v1/docker/", g.withWebSocketSessionGuard(runtime.AppContainerManager, g.withProxyIdentity(appsProxy)))
	mux.Handle("/api/v1/desktop/tray", g.withProxyIdentity(appsProxy))
	mux.Handle("/api/v1/desktop/tray/", g.withProxyIdentity(appsProxy))
	mux.HandleFunc("/app/", g.handlePublicAppProxy(appsProxy))

	mux.HandleFunc("GET /api/v1/system/terminal", g.handleHostTerminalWS)
	mux.Handle("/api/v1/backup-provider/", backupprovider.NewHandler(g.backupProvider, backupprovider.ModeRemoteHTTPS))
	mux.Handle("/api/v1/system/backup-tokens", g.withProxyIdentity(http.HandlerFunc(g.handleBackupTokens)))
	mux.Handle("/api/v1/system/backup-tokens/{id}", g.withProxyIdentity(http.HandlerFunc(g.handleBackupTokenDelete)))
	mux.Handle("/api/v1/system/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/stage1/", g.withProxyIdentity(systemProxy))
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		tok := readSessionToken(r)
		g.withProxyIdentity(systemProxy).ServeHTTP(w, r)
		if tok != "" && g.connGuard != nil {
			g.connGuard.RevokeToken(tok)
		}
	})
	mux.Handle("/api/v1/auth/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/user/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/users", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/users/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/ssh/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/personal/", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/groups", g.withProxyIdentity(systemProxy))
	mux.Handle("/api/v1/groups/", g.withProxyIdentity(systemProxy))
	mux.Handle("GET /api/v1/version", g.withProxyIdentity(systemProxy))
	mux.Handle("GET /api/v1/installer/preflight", g.withProxyIdentity(systemProxy))

	if g.cfg.StaticFS != nil {
		mux.Handle("/", newWebUIStaticHandler(g.cfg.StaticFS))
	}
	return mux
}

func routeStorageRequest(storageProxy, maintProxy, filesProxy *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/api/v1/storage/files/") || strings.HasPrefix(p, "/api/v1/storage/external/"):
			filesProxy.ServeHTTP(w, r)
		case p == "/api/v1/storage/locations" ||
			strings.HasPrefix(p, "/api/v1/storage/locations/") ||
			p == "/api/v1/storage/gc" ||
			strings.HasPrefix(p, "/api/v1/storage/gc/") ||
			strings.HasPrefix(p, "/api/v1/storage/migrations/") ||
			strings.HasPrefix(p, "/api/v1/storage/wipe/") ||
			p == "/api/v1/storage/benchmarks" ||
			p == "/api/v1/storage/volume-benchmarks":
			maintProxy.ServeHTTP(w, r)
		case strings.HasSuffix(p, "/scrub") ||
			strings.HasSuffix(p, "/defrag") ||
			strings.HasSuffix(p, "/balance") ||
			strings.HasSuffix(p, "/dedup") ||
			strings.HasSuffix(p, "/dedup/cancel") ||
			strings.HasSuffix(p, "/smart") ||
			strings.HasSuffix(p, "/benchmark") ||
			strings.HasSuffix(p, "/secure-erase"):
			maintProxy.ServeHTTP(w, r)
		default:
			storageProxy.ServeHTTP(w, r)
		}
	})
}

func newUnixReverseProxy(socketPath, unavailableMsg string) *httputil.ReverseProxy {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:       32,
		IdleConnTimeout:    90 * time.Second,
		DisableCompression: true,
	}
	return &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1,
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "unix"
			if req.Header.Get(svc.RequestIDHeader) == "" {
				if rid := svc.RequestIDFromContext(req.Context()); rid != "" {
					req.Header.Set(svc.RequestIDHeader, rid)
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": fmt.Sprintf("%s (%v)", unavailableMsg, err),
			})
		},
	}
}

// PublicHandler returns the public HTTP handler (for unit testing).
func (g *Gateway) PublicHandler() http.Handler {
	return g.publicServer.Handler
}

// InternalHandler returns the internal UDS handler (for unit testing).
func (g *Gateway) InternalHandler() http.Handler {
	return g.internalServer.Handler
}

// ServeInternal serves the internal UDS control/event socket on ln.
func (g *Gateway) ServeInternal(ln net.Listener) error {
	return g.internalServer.Serve(ln)
}

// ListenAndServe starts the plaintext public HTTP listener.
func (g *Gateway) ListenAndServe() error {
	return g.publicServer.ListenAndServe()
}

// ListenAndServeTLS starts the public HTTPS listener (with HTTP->HTTPS redirect on the same port) using certFile and keyFile.
func (g *Gateway) ListenAndServeTLS(certFile, keyFile string) error {
	g.tlsMux = newHTTPTLSMux(g.publicServer)
	return g.tlsMux.ListenAndServe(g.publicServer.Addr, certFile, keyFile, nil)
}

// ListenAndServeTLSConfig starts the public HTTPS listener (with HTTP->HTTPS redirect on the same port) using an explicit TLS configuration.
func (g *Gateway) ListenAndServeTLSConfig(cfg *tls.Config) error {
	g.tlsMux = newHTTPTLSMux(g.publicServer)
	return g.tlsMux.ListenAndServe(g.publicServer.Addr, "", "", cfg)
}

// Shutdown gracefully closes both public and internal HTTP servers.
func (g *Gateway) Shutdown(ctx context.Context) error {
	var errMux error
	if g.tlsMux != nil {
		errMux = g.tlsMux.Shutdown(ctx)
	}
	errPub := g.publicServer.Shutdown(ctx)
	errInt := g.internalServer.Shutdown(ctx)
	var errCLI error
	if g.cliServer != nil {
		errCLI = g.cliServer.Shutdown(ctx)
	}
	if errMux != nil {
		return errMux
	}
	if errPub != nil {
		return errPub
	}
	if errCLI != nil {
		return errCLI
	}
	return errInt
}

func (g *Gateway) handleInternalHealthz(w http.ResponseWriter, _ *http.Request) {
	info := version.Current()
	writeJSON(w, http.StatusOK, svc.HealthPayload{
		Status:    "ok",
		Service:   "gateway",
		Version:   info.OSVersion,
		Commit:    info.Commit,
		UptimeSec: int64(time.Since(g.startedAt).Seconds()),
		Detail:    "ingress ready",
	})
}

func (g *Gateway) handleInternalEventPublish(w http.ResponseWriter, r *http.Request) {
	var evt events.Event
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&evt); err != nil || strings.TrimSpace(evt.Type) == "" {
		writeError(w, http.StatusBadRequest, "valid event type is required")
		return
	}
	g.events.Publish(evt.Type, evt.Payload)
	if g.connGuard != nil && (evt.Type == "sessions.changed" || evt.Type == "users.changed" || evt.Type == "groups.changed") {
		go g.connGuard.RevalidateAll()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) handlePublicHealthz(w http.ResponseWriter, r *http.Request) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://unix/healthz", nil)
	if err == nil {
		if res, err := g.systemHTTP.Do(req); err == nil {
			defer func() { _ = res.Body.Close() }()
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, 64*1024))
			if readErr == nil && len(raw) > 0 {
				var up map[string]any
				if json.Unmarshal(raw, &up) == nil {
					sanitized := map[string]any{
						"status": up["status"],
					}
					if v, ok := up["stage"]; ok {
						sanitized["stage"] = v
					}
					if v, ok := up["locked"]; ok {
						sanitized["locked"] = v
					}
					if v, ok := up["boot_id"]; ok {
						sanitized["boot_id"] = v
					}
					writeJSON(w, res.StatusCode, sanitized)
					return
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"system_available": false,
		"boot_id":          g.bootID,
	})
}

func stripPublicPUQHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-puq-") {
				r.Header.Del(k)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) handleBackupTokens(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-PUQ-Is-Admin") != "true" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin privileges required"})
		return
	}
	if g.backupTokens == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "backup token store unavailable"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		tokens, err := g.backupTokens.ListTokens()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"tokens":          tokens,
			"tls_cert_sha256": g.backupTokens.ServerTLSSHA256(),
		})
	case http.MethodPost:
		var req struct {
			ClientName string `json:"client_name"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
			return
		}
		info, plain, err := g.backupTokens.IssueToken(req.ClientName, r.Header.Get("X-PUQ-User"))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"info":            info,
			"token":           plain,
			"tls_cert_sha256": g.backupTokens.ServerTLSSHA256(),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (g *Gateway) handleBackupTokenDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if r.Header.Get("X-PUQ-Is-Admin") != "true" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin privileges required"})
		return
	}
	if g.backupTokens == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "backup token store unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token id required"})
		return
	}
	if err := g.backupTokens.RevokeToken(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": id})
}

func (g *Gateway) withProxyIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			r.Header.Set("X-Forwarded-Proto", "https")
		} else {
			r.Header.Set("X-Forwarded-Proto", "http")
		}
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-puq-") {
				r.Header.Del(k)
			}
		}
		snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
		if clientIP == "" && isCLIPeerRequest(r) {
			clientIP = "127.0.0.1"
		}
		if clientIP != "" {
			r.Header.Set("X-PUQ-Client-IP", clientIP)
			r.Header.Set("X-Forwarded-For", clientIP)
		}
		var vs runtime.ValidatedSession
		isPeerAuth := false
		if tok := readSessionTokenForRequest(r); tok != "" && g.systemClient != nil {
			vs = g.systemClient.ValidateSessionInfoWithIP(tok, clientIP)
		} else if peerVS, ok := cliPeerSessionFromContext(r.Context()); ok {
			vs = peerVS
			isPeerAuth = true
		}
		if vs.Authenticated {
			if isPeerAuth {
				r.Header.Set("X-PUQ-Auth-Source", "so_peercred")
			}
			r.Header.Set("X-PUQ-User", vs.Username)
			if vs.UID > 0 {
				r.Header.Set("X-PUQ-UID", strconv.Itoa(vs.UID))
			}
			r.Header.Set("X-PUQ-Role", vs.Role)
			if vs.IsAdmin {
				r.Header.Set("X-PUQ-Is-Admin", "true")
			} else {
				r.Header.Set("X-PUQ-Is-Admin", "false")
			}
			if len(vs.Groups) > 0 {
				r.Header.Set("X-PUQ-Groups", strings.Join(vs.Groups, ","))
			}
			if len(vs.AllowedApps) > 0 {
				r.Header.Set("X-PUQ-Allowed-Apps", strings.Join(vs.AllowedApps, ","))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) requireSessionInfo(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) (runtime.ValidatedSession, bool) {
	tok := readSessionToken(r)
	var vs runtime.ValidatedSession
	if tok != "" {
		snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
		vs = g.systemClient.ValidateSessionInfoWithIP(tok, clientIP)
	} else if peerVS, ok := cliPeerSessionFromContext(r.Context()); ok {
		vs = peerVS
	}
	if !vs.Authenticated {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return runtime.ValidatedSession{}, false
	}
	if requirePasswordChanged && vs.MustChangePassword {
		writeError(w, http.StatusForbidden, "change default admin password before modifying system configuration")
		return runtime.ValidatedSession{}, false
	}
	return vs, true
}

func (g *Gateway) requireAdminSession(w http.ResponseWriter, r *http.Request) bool {
	vs, ok := g.requireSessionInfo(w, r, true)
	if !ok {
		return false
	}
	if !vs.IsAdmin {
		writeError(w, http.StatusForbidden, "administrator privileges required")
		return false
	}
	return true
}

func (g *Gateway) requireAnyAppAccess(w http.ResponseWriter, r *http.Request, appIDs ...string) bool {
	vs, ok := g.requireSessionInfo(w, r, false)
	if !ok {
		return false
	}
	if !vs.HasAnyApp(appIDs...) {
		writeError(w, http.StatusForbidden, "insufficient application permissions")
		return false
	}
	return true
}

func (g *Gateway) withRequiredAppAccess(appID string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vs, ok := g.requireSessionInfo(w, r, false)
		if !ok {
			return
		}
		if vs.MustChangePassword {
			writeError(w, http.StatusForbidden, "change default admin password before accessing applications")
			return
		}
		if !vs.IsAdmin && !vs.HasAnyApp(appID) {
			writeError(w, http.StatusForbidden, "insufficient application permissions")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) handlePublicEvents(w http.ResponseWriter, r *http.Request) {
	vs, ok := g.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	tok := readSessionToken(r)
	snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
	clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := g.startSessionWatchdog(tok, vs.Username, clientIP, "", cancel)
	defer stop()
	g.events.ServeSSEWithFilter(w, r.WithContext(ctx), buildPublicSSEFilter(vs))
}

func (g *Gateway) fetchCorePowerPreflight() storage.PowerPreflight {
	fallback := storage.PowerPreflight{
		CanPowerAction: true,
		CriticalTasks:  []storage.PowerBlockerTask{},
		WarningTasks:   []storage.PowerBlockerTask{},
	}
	req, err := http.NewRequest(http.MethodGet, "http://unix/internal/v1/power/preflight", nil)
	if err != nil {
		return fallback
	}
	res, err := g.coreHTTP.Do(req)
	if err != nil {
		return fallback
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fallback
	}
	var pf storage.PowerPreflight
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&pf) != nil {
		return fallback
	}
	if g.vmHTTP != nil {
		if vmReq, verr := http.NewRequest(http.MethodGet, "http://unix/internal/v1/power/preflight", nil); verr == nil {
			if vmRes, verr := g.vmHTTP.Do(vmReq); verr == nil {
				defer func() { _ = vmRes.Body.Close() }()
				if vmRes.StatusCode == http.StatusOK {
					var vpf storage.PowerPreflight
					if json.NewDecoder(io.LimitReader(vmRes.Body, 1<<20)).Decode(&vpf) == nil {
						if !vpf.CanPowerAction {
							pf.CanPowerAction = false
						}
						pf.CriticalTasks = append(pf.CriticalTasks, vpf.CriticalTasks...)
						pf.WarningTasks = append(pf.WarningTasks, vpf.WarningTasks...)
					}
				}
			}
		}
	}
	return pf
}

func (g *Gateway) handleServicesList(w http.ResponseWriter, r *http.Request) {
	if !g.requireAnyAppAccess(w, r, runtime.AppControlPanel, runtime.AppResourceMonitor) {
		return
	}
	serveServicesList(w, r, g.supervisor)
}

func (g *Gateway) handleServiceGet(w http.ResponseWriter, r *http.Request) {
	if !g.requireAnyAppAccess(w, r, runtime.AppControlPanel, runtime.AppResourceMonitor) {
		return
	}
	serveServiceGet(w, r, g.supervisor)
}

func (g *Gateway) handleServiceStart(w http.ResponseWriter, r *http.Request) {
	if !g.requireAdminSession(w, r) {
		return
	}
	serveServiceStart(w, r, g.supervisor, g.events)
}

func (g *Gateway) handleServiceStop(w http.ResponseWriter, r *http.Request) {
	if !g.requireAdminSession(w, r) {
		return
	}
	serveServiceStop(w, r, g.supervisor, g.events, g.fetchCorePowerPreflight)
}

func (g *Gateway) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	if !g.requireAdminSession(w, r) {
		return
	}
	serveServiceRestart(w, r, g.supervisor, g.events, true)
}

func (g *Gateway) handleServiceLogs(w http.ResponseWriter, r *http.Request) {
	if !g.requireAnyAppAccess(w, r, runtime.AppControlPanel, runtime.AppLogCenter) {
		return
	}
	serveServiceLogs(w, r, g.supervisor)
}

var validGatewayAppIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,48}$`)

func (g *Gateway) handlePublicAppProxy(appsProxy *httputil.ReverseProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/app/")
		parts := strings.SplitN(rest, "/", 2)
		appID := parts[0]
		if !validGatewayAppIDRe.MatchString(appID) {
			writeError(w, http.StatusNotFound, "application not found")
			return
		}
		if len(parts) == 1 {
			target := "/app/" + appID + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}

		snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
		tok := readSessionTokenForRequest(r)
		var vs runtime.ValidatedSession
		if g.systemClient != nil && tok != "" {
			vs = g.systemClient.ValidateSessionInfoWithIP(tok, clientIP)
		}
		isHTMLNav := r.Method == http.MethodGet &&
			strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") &&
			!strings.HasPrefix(parts[1], "api/")
		if !vs.Authenticated {
			if isHTMLNav {
				http.Redirect(w, r, "/?redirect="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
				return
			}
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if vs.MustChangePassword {
			if isHTMLNav {
				http.Redirect(w, r, "/?redirect="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
				return
			}
			writeError(w, http.StatusForbidden, "change default admin password before accessing applications")
			return
		}
		var allowedWins []string
		hasPerWindowKey := false
		legacyUserAllow := false
		if !vs.IsAdmin {
			prefix := "app:" + appID + ":"
			for k, val := range vs.EffectiveAppPerms {
				if strings.HasPrefix(k, prefix) {
					hasPerWindowKey = true
					if val == runtime.AppPermAllow {
						allowedWins = append(allowedWins, strings.TrimPrefix(k, prefix))
					}
				}
			}
			legacyUserAllow = !hasPerWindowKey && vs.HasAnyApp("app:"+appID)
			if len(allowedWins) == 0 && !legacyUserAllow {
				writeError(w, http.StatusForbidden, "insufficient application permissions")
				return
			}
			slices.Sort(allowedWins)
		}

		if r.TLS != nil {
			r.Header.Set("X-Forwarded-Proto", "https")
		} else {
			r.Header.Set("X-Forwarded-Proto", "http")
		}
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-puq-") {
				r.Header.Del(k)
			}
		}
		if clientIP != "" {
			r.Header.Set("X-PUQ-Client-IP", clientIP)
			r.Header.Set("X-Forwarded-For", clientIP)
		}
		r.Header.Set("X-PUQ-User", vs.Username)
		if vs.UID > 0 {
			r.Header.Set("X-PUQ-UID", strconv.Itoa(vs.UID))
		}
		r.Header.Set("X-PUQ-Role", vs.Role)
		if vs.IsAdmin {
			r.Header.Set("X-PUQ-Is-Admin", "true")
			r.Header.Set("X-PUQ-App-Endpoints", "*")
		} else {
			r.Header.Set("X-PUQ-Is-Admin", "false")
			if len(allowedWins) > 0 {
				r.Header.Set("X-PUQ-App-Endpoints", strings.Join(allowedWins, ","))
			}
			if legacyUserAllow {
				r.Header.Set("X-PUQ-App-Legacy-User", "true")
			}
		}
		if len(vs.Groups) > 0 {
			r.Header.Set("X-PUQ-Groups", strings.Join(vs.Groups, ","))
		}
		if nonce := cspNonceFromContext(r.Context()); nonce != "" {
			r.Header.Set("X-PUQ-CSP-Nonce", nonce)
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if !isAllowedWebSocketOrigin(r) {
				writeError(w, http.StatusForbidden, "invalid websocket origin")
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			rw := &hijackTrackingRW{ResponseWriter: w}
			stop := g.startSessionWatchdog(tok, vs.Username, clientIP, "", func() {
				cancel()
				rw.closeHijacked()
			})
			defer stop()
			appsProxy.ServeHTTP(rw, r.WithContext(ctx))
			return
		}
		appsProxy.ServeHTTP(w, r)
	}
}

func (g *Gateway) handleServiceLogsStream(w http.ResponseWriter, r *http.Request) {
	vs, ok := g.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	if !vs.HasAnyApp(runtime.AppControlPanel, runtime.AppLogCenter) {
		writeError(w, http.StatusForbidden, "insufficient application permissions")
		return
	}
	tok := readSessionToken(r)
	snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
	clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := g.startSessionWatchdog(tok, vs.Username, clientIP, "", cancel)
	defer stop()
	serveServiceLogsStream(w, r.WithContext(ctx), g.supervisor)
}
