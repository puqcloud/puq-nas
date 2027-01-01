// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func matchAppWindow(windows []WindowSpec, cleanSub string) (WindowSpec, bool) {
	if len(windows) == 0 {
		return WindowSpec{ID: "main", Path: "/", Role: "user"}, true
	}
	var best WindowSpec
	bestScore := -1
	for _, win := range windows {
		winClean := path.Clean("/" + win.Path)
		score := -1
		if winClean == "/" {
			score = 1
		} else if cleanSub == winClean || strings.HasPrefix(cleanSub, winClean+"/") {
			score = len(winClean)
		}
		if score > bestScore {
			bestScore = score
			best = win
		}
	}
	return best, bestScore >= 0
}

func (s *Server) handleAppProxy(w http.ResponseWriter, r *http.Request) {
	appID := r.PathValue("id")
	username := r.Header.Get("X-PUQ-User")
	theme := "dark"
	if s.mgr != nil {
		theme = s.mgr.ResolveUserTheme(username)
	}
	app, ok := s.mgr.GetInstalled(appID)
	if !ok {
		s.writeProxyError(w, r, appID, nil, theme, http.StatusNotFound, "application is not installed")
		return
	}

	subPath := strings.TrimPrefix(r.URL.Path, "/app/"+appID)
	if subPath == "" {
		subPath = "/"
	}
	cleanSub := path.Clean("/" + subPath)
	if cleanSub == "/_puq" || strings.HasPrefix(cleanSub, "/_puq/") {
		s.writeProxyError(w, r, appID, app, theme, http.StatusNotFound, "endpoint not found")
		return
	}

	matchedWin, matched := matchAppWindow(app.Manifest.Windows, cleanSub)
	windowID := matchedWin.ID
	if windowID == "" {
		windowID = "main"
	}
	windowRole := matchedWin.Role
	if windowRole != "admin" {
		windowRole = "user"
	}

	isAdmin := r.Header.Get("X-PUQ-Is-Admin") == "true"
	epHdr := strings.TrimSpace(r.Header.Get("X-PUQ-App-Endpoints"))
	legacyUser := r.Header.Get("X-PUQ-App-Legacy-User") == "true"
	permitted := isAdmin || epHdr == "*"
	if !permitted && matched {
		if epHdr != "" {
			allowedList := strings.Split(epHdr, ",")
			if slices.Contains(allowedList, windowID) {
				permitted = true
			}
		} else if legacyUser && windowRole != "admin" {
			permitted = true
		}
	}
	if !permitted {
		s.writeProxyError(w, r, appID, app, theme, http.StatusForbidden, "insufficient permissions for this application endpoint")
		return
	}

	lang := s.mgr.ResolveUserLanguage(username)

	paths := s.mgr.RuntimePathsFor(appID)
	if app.Manifest.ExecutionMode == "per-user-instance" {
		userPaths, err := s.mgr.EnsureUserInstanceRunning(r.Context(), appID, username)
		if err != nil {
			reqID := svc.RequestIDFromContext(r.Context())
			log.Printf("puqnas-apps: proxy start user instance app=%s user=%s req_id=%s err=%v", appID, username, reqID, err)
			msg := "failed to start user application instance"
			if reqID != "" {
				msg += " (request_id=" + reqID + ")"
			}
			s.writeProxyError(w, r, appID, app, theme, http.StatusServiceUnavailable, msg)
			return
		}
		paths = userPaths
	}
	tr := s.getOrCreateProxyTransport(paths.AppSocket)
	appBasePath := "/app/" + appID + "/"
	cspNonce := sanitizeCSPNonce(r.Header.Get("X-PUQ-CSP-Nonce"))
	rev := &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1,
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "unix"
			req.URL.Path = cleanSub
			req.URL.RawPath = ""
			req.Header.Set("X-PUQ-App-ID", appID)
			req.Header.Set("X-PUQ-Window-ID", windowID)
			req.Header.Set("X-PUQ-Window-Role", windowRole)
			if isAdmin {
				req.Header.Set("X-PUQ-Role", "admin")
			} else {
				req.Header.Set("X-PUQ-Role", "user")
			}
			req.Header.Set("X-PUQ-Theme", theme)
			req.Header.Set("X-PUQ-Language", lang)
			req.Header.Set("X-PUQ-Locale", lang)
			if cspNonce != "" {
				req.Header.Set("X-PUQ-CSP-Nonce", cspNonce)
			} else {
				req.Header.Del("X-PUQ-CSP-Nonce")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Referrer-Policy")
			resp.Header.Del("Content-Security-Policy")
			if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
				resp.Header.Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
				resp.Header.Set("Pragma", "no-cache")
				resp.Header.Set("Expires", "0")
			}
			if cookies := resp.Header.Values("Set-Cookie"); len(cookies) > 0 {
				resp.Header.Del("Set-Cookie")
				for _, sc := range cookies {
					resp.Header.Add("Set-Cookie", scopeSetCookiePath(sc, appBasePath))
				}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			reqID := svc.RequestIDFromContext(req.Context())
			log.Printf("puqnas-apps: proxy error app=%s req_id=%s err=%v", appID, reqID, err)
			msg := "application backend unavailable"
			if reqID != "" {
				msg += " (request_id=" + reqID + ")"
			}
			s.writeProxyError(rw, req, appID, app, theme, http.StatusBadGateway, msg)
		},
	}
	rev.ServeHTTP(w, r)
}

func scopeSetCookiePath(rawCookie, appBasePath string) string {
	parts := strings.Split(rawCookie, ";")
	var out []string
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if strings.HasPrefix(strings.ToLower(trimmed), "path=") {
			continue
		}
		out = append(out, trimmed)
	}
	out = append(out, "Path="+appBasePath)
	return strings.Join(out, "; ")
}

func prefersHTMLAppError(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	dest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	if dest == "iframe" || dest == "document" {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "text/html")
}

func sanitizeCSPNonce(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 16 || len(s) > 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' || c == '_' || c == '-') {
			return ""
		}
	}
	return s
}

func sanitizeProxyDetail(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, prefix := range []string{"dial unix", "/run/puqnas", "/mnt/", "/tmp/", "/var/", "unix://"} {
		if idx := strings.Index(s, prefix); idx >= 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	if s == "" {
		return "application socket unreachable"
	}
	return s
}

func (s *Server) writeProxyError(w http.ResponseWriter, r *http.Request, appID string, app *InstalledApp, theme string, status int, msg string) {
	reqID := svc.RequestIDFromContext(r.Context())
	if !prefersHTMLAppError(r) {
		code := fmt.Sprintf("APP_PROXY_%d", status)
		writeAppJSON(w, status, map[string]any{
			"error":      sanitizeProxyDetail(msg),
			"code":       code,
			"request_id": reqID,
		})
		return
	}

	appName := appID
	appStatus := ""
	appLastErr := ""
	if app != nil {
		if strings.TrimSpace(app.Manifest.Name) != "" {
			appName = app.Manifest.Name
		}
		appStatus = strings.ToLower(strings.TrimSpace(app.Status))
		appLastErr = strings.TrimSpace(app.LastError)
	}

	var engineState, enginePhase, engineErr string
	var engineStartingSec int64
	if s.mgr != nil && s.mgr.daemon != nil {
		eng := s.mgr.daemon.Status(r.Context())
		engineState = strings.ToLower(strings.TrimSpace(eng.State))
		enginePhase = strings.TrimSpace(eng.Phase)
		engineErr = strings.TrimSpace(eng.LastError)
		engineStartingSec = eng.StartingSeconds
	}

	title := appName + " is unavailable"
	badge := fmt.Sprintf("HTTP %d", status)
	badgeKind := "error"
	summary := "The application backend did not respond on its Unix socket."
	autoReloadMs := 0

	switch {
	case status == http.StatusForbidden:
		title = "Access Denied"
		badge = "Permission Required"
		summary = "Your account does not have permission to open this application window."
	case status == http.StatusNotFound:
		title = "Application Not Found"
		badge = "Not Installed"
		summary = "This application is not installed on the system."
	case engineState == "starting" || engineState == "awaiting_storage":
		title = "Starting Application Engine..."
		badge = "Docker Engine Starting"
		badgeKind = "starting"
		if enginePhase != "" {
			summary = fmt.Sprintf("Docker Engine is starting (%s, %ds). This window will reload automatically when ready.", enginePhase, engineStartingSec)
		} else if engineStartingSec > 0 {
			summary = fmt.Sprintf("Docker Engine is starting (%ds). This window will reload automatically when ready.", engineStartingSec)
		} else {
			summary = "Docker Engine is starting. This window will reload automatically when ready."
		}
		autoReloadMs = 4000
	case appStatus == "starting" || appStatus == "installing" || appStatus == "updating":
		title = "Starting " + appName + "..."
		badge = strings.ToUpper(appStatus[:1]) + appStatus[1:]
		badgeKind = "starting"
		summary = "Waiting for the application service to finish initializing. This window will reload automatically."
		autoReloadMs = 3000
	case appStatus == "stopped":
		title = appName + " is Stopped"
		badge = "Stopped"
		badgeKind = "warn"
		summary = "Start the application from App Center to open its interface."
	default:
		if appLastErr != "" {
			summary = appLastErr
		} else if engineErr != "" && engineState != "running" {
			summary = engineErr
		}
	}

	isLight := strings.EqualFold(strings.TrimSpace(theme), "light")
	bgCanvas := "#020617"
	bgCard := "#0f172a"
	borderCol := "#1e293b"
	textMain := "#f1f5f9"
	textMuted := "#94a3b8"
	codeBg := "#0b1220"
	if isLight {
		bgCanvas = "#eef2f7"
		bgCard = "#ffffff"
		borderCol = "#cbd5e1"
		textMain = "#0f172a"
		textMuted = "#475569"
		codeBg = "#f8fafc"
	}

	badgeBg := "rgba(244,63,94,0.16)"
	badgeFg := "#fb7185"
	if isLight {
		badgeFg = "#be123c"
	}
	switch badgeKind {
	case "starting":
		badgeBg = "rgba(14,165,233,0.16)"
		badgeFg = "#38bdf8"
		if isLight {
			badgeFg = "#0369a1"
		}
	case "warn":
		badgeBg = "rgba(245,158,11,0.16)"
		badgeFg = "#fbbf24"
		if isLight {
			badgeFg = "#b45309"
		}
	}

	spinnerHTML := `<img src="/branding/puq-cube-64.webp" alt="" width="28" height="28" style="object-fit:contain;flex-shrink:0;" />`
	refreshMeta := ""
	if autoReloadMs > 0 {
		spinnerHTML = `<img src="/branding/loaders/puq-loader-float.webp" alt="" width="44" height="44" style="object-fit:contain;flex-shrink:0;" />`
		refreshSec := (autoReloadMs + 999) / 1000
		if refreshSec < 1 {
			refreshSec = 1
		}
		refreshMeta = fmt.Sprintf("\n  <meta http-equiv=\"refresh\" content=\"%d\" />", refreshSec)
	}

	cspNonce := sanitizeCSPNonce(r.Header.Get("X-PUQ-CSP-Nonce"))
	styleAttr := ""
	if cspNonce != "" {
		styleAttr = fmt.Sprintf(` nonce="%s"`, html.EscapeString(cspNonce))
	}

	detailText := sanitizeProxyDetail(msg)
	if cleanErr := sanitizeProxyDetail(appLastErr); cleanErr != "" && cleanErr != summary && !strings.Contains(detailText, cleanErr) {
		detailText = cleanErr + "\n" + detailText
	}

	pageLang := "en"
	if s.mgr != nil {
		if l := strings.TrimSpace(s.mgr.ResolveUserLanguage(r.Header.Get("X-PUQ-User"))); l != "" {
			pageLang = l
		}
	}
	page := fmt.Sprintf(`<!doctype html>
<html lang="%s">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width,initial-scale=1" />%s
  <link rel="icon" type="image/png" sizes="32x32" href="/favicon-32x32.png" />
  <title>%s</title>
  <style%s>
    :root { color-scheme: %s; }
    * { box-sizing: border-box; }
    body {
      margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
      padding: 24px; background: %s; color: %s;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    .card {
      width: 100%%; max-width: 540px; background: %s; border: 1px solid %s;
      border-radius: 16px; padding: 24px; box-shadow: 0 12px 32px rgba(0,0,0,0.22);
    }
    .head { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; }
    .badge {
      display: inline-flex; align-items: center; padding: 3px 10px; border-radius: 999px;
      font-size: 11px; font-weight: 600; background: %s; color: %s;
    }
    h1 { margin: 0 0 8px 0; font-size: 18px; font-weight: 600; line-height: 1.3; }
    p { margin: 0 0 16px 0; font-size: 13px; line-height: 1.55; color: %s; }
    .detail {
      margin: 0 0 18px 0; padding: 10px 12px; border-radius: 10px; border: 1px solid %s;
      background: %s; color: %s; font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 11px; line-height: 1.45; white-space: pre-wrap; word-break: break-word;
    }
    .actions { display: flex; align-items: center; gap: 10px; }
    .retry-form { margin: 0; display: inline; }
    button {
      cursor: pointer; border: 0; border-radius: 10px; padding: 8px 16px;
      font-size: 13px; font-weight: 600; background: #0077e6; color: #ffffff;
    }
    button:hover { background: #0284c7; }
    .spinner {
      width: 18px; height: 18px; border-radius: 50%%;
      border: 2px solid %s; border-top-color: #0ea5e9;
      animation: spin 0.9s linear infinite; flex-shrink: 0;
    }
    @keyframes spin { to { transform: rotate(360deg); } }
  </style>
</head>
<body>
  <main class="card">
    <div class="head">
      %s
      <span class="badge">%s</span>
    </div>
    <h1>%s</h1>
    <p>%s</p>
    <pre class="detail">%s</pre>
    <div class="actions">
      <form class="retry-form" method="get" action=""><button type="submit">Retry Now</button></form>
    </div>
  </main>
</body>
</html>`,
		html.EscapeString(pageLang),
		refreshMeta,
		html.EscapeString(title),
		styleAttr,
		func() string {
			if isLight {
				return "light"
			}
			return "dark"
		}(),
		bgCanvas, textMain,
		bgCard, borderCol,
		badgeBg, badgeFg,
		textMuted,
		borderCol, codeBg, textMuted,
		borderCol,
		spinnerHTML,
		html.EscapeString(badge),
		html.EscapeString(title),
		html.EscapeString(summary),
		html.EscapeString(detailText),
	)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(page))
	}
}

func (s *Server) getOrCreateProxyTransport(socketPath string) *http.Transport {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	if tr, ok := s.proxyTransports[socketPath]; ok && tr != nil {
		return tr
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	if s.proxyTransports == nil {
		s.proxyTransports = make(map[string]*http.Transport)
	}
	s.proxyTransports[socketPath] = tr
	return tr
}
