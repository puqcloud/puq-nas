// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type receivedEvent struct {
	Type       string         `json:"type"`
	Timestamp  string         `json:"timestamp"`
	Payload    map[string]any `json:"payload,omitempty"`
	ReceivedAt string         `json:"received_at"`
}

func main() {
	healthFlag := flag.Bool("healthcheck", false, "check /_puq/v1/health over app.sock")
	modeFlag := flag.String("mode", envOr("PUQ_SEED_MODE", "hello"), "seed app mode: hello|workspace|stack-web|stack-db|stack-worker|port-probe")
	flag.Parse()

	appSock := envOr("PUQ_APP_SOCKET", "/run/puq/app.sock")
	if *healthFlag {
		client := unixClient(appSock, 3*time.Second)
		resp, err := client.Get("http://unix/_puq/v1/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	fmt.Printf("%s [INFO] puqnas-seed-app starting mode=%s app=%s\n", time.Now().UTC().Format(time.RFC3339), *modeFlag, envOr("PUQ_APP_ID", "seed"))

	switch *modeFlag {
	case "workspace":
		runWorkspaceMode(appSock)
		return
	case "stack-db":
		runStackDBMode()
		return
	case "stack-worker":
		runStackWorkerMode()
		return
	case "stack-web":
		runStackWebMode(appSock)
		return
	case "port-probe":
		runPortProbeMode(appSock)
		return
	}

	_ = os.Remove(appSock)
	ln, err := net.Listen("unix", appSock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", appSock, err)
		os.Exit(1)
	}
	_ = os.Chmod(appSock, 0o660)

	var evMu sync.Mutex
	var eventsLog []receivedEvent

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_puq/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "app": "hello-puq-app"})
	})
	mux.HandleFunc("GET /_puq/v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"busy": false, "active_sessions": 0})
	})
	mux.HandleFunc("GET /_puq/v1/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"tray": map[string]any{
				"visible": true,
				"status":  "Ready",
				"actions": []map[string]string{
					{"id": "ping", "label": "Send Test Notification"},
				},
			},
			"widget": map[string]any{
				"title": "Hello PUQ Status",
				"items": []map[string]string{
					{"label": "Mode", "value": envOr("PUQ_INSTANCE_MODE", "shared-personal")},
					{"label": "User", "value": r.URL.Query().Get("uid")},
				},
			},
		})
	})
	mux.HandleFunc("POST /_puq/v1/tray/action", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /_puq/v1/tasks/{task_id}/run", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"task_id": r.PathValue("task_id"), "status": "completed"})
	})
	mux.HandleFunc("POST /_puq/v1/events", func(w http.ResponseWriter, r *http.Request) {
		var ev receivedEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&ev); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		ev.ReceivedAt = time.Now().UTC().Format(time.RFC3339)
		evMu.Lock()
		eventsLog = append(eventsLog, ev)
		if len(eventsLog) > 20 {
			eventsLog = eventsLog[len(eventsLog)-20:]
		}
		evMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"received": true})
	})

	handleInfo := func(w http.ResponseWriter, r *http.Request) {
		ctxFile := envOr("PUQ_CONTEXT_FILE", "/run/puq/context.json")
		var ctxObj map[string]any
		if raw, err := os.ReadFile(ctxFile); err == nil {
			_ = json.Unmarshal(raw, &ctxObj)
		}
		i18nCount := 0
		if raw, err := os.ReadFile("/run/puq/i18n/en.json"); err == nil {
			var dict map[string]any
			if json.Unmarshal(raw, &dict) == nil {
				i18nCount = len(dict)
			}
		}
		caBytes := 0
		if st, err := os.Stat("/etc/ssl/certs/ca-certificates.crt"); err == nil {
			caBytes = int(st.Size())
		}
		slotWritable := false
		probePath := filepath.Join("/puq/slots/data", ".probe")
		if os.WriteFile(probePath, []byte("ok\n"), 0o644) == nil {
			slotWritable = true
		}

		headers := map[string]string{}
		for k, vals := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-puq-") && len(vals) > 0 {
				headers[k] = vals[0]
			}
		}

		evMu.Lock()
		evCopy := append([]receivedEvent(nil), eventsLog...)
		evMu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"app":              "hello-puq-app",
			"headers":          headers,
			"context":          ctxObj,
			"i18n_en_keys":     i18nCount,
			"ca_bundle_bytes":  caBytes,
			"slot_writable":    slotWritable,
			"received_events":  evCopy,
			"tz_env":           os.Getenv("TZ"),
			"localtime_exists": fileExists("/etc/localtime"),
		})
	}
	mux.HandleFunc("GET /api/info", handleInfo)
	mux.HandleFunc("GET /admin/api/info", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		handleInfo(w, r)
	})

	handleNotify := func(w http.ResponseWriter, r *http.Request) {
		hostSock := envOr("PUQ_HOST_SOCKET", "/run/puq/host.sock")
		tokPath := envOr("PUQ_APP_TOKEN_FILE", "/run/puq/app.token")
		tokBytes, err := os.ReadFile(tokPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("read app token: %v", err)})
			return
		}
		token := strings.TrimSpace(string(tokBytes))
		var body struct {
			Title   string `json:"title"`
			Message string `json:"message"`
			Level   string `json:"level"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body)
		if strings.TrimSpace(body.Title) == "" {
			body.Title = "Hello PUQ App"
		}
		if strings.TrimSpace(body.Message) == "" {
			body.Message = "Notification from hello-puq-app via host.sock"
		}
		if strings.TrimSpace(body.Level) == "" {
			body.Level = "info"
		}
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://unix/internal/app-api/v1/notifications", bytes.NewReader(raw))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := unixClient(hostSock, 5*time.Second).Do(req)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		defer func() { _ = res.Body.Close() }()
		respRaw, _ := io.ReadAll(io.LimitReader(res.Body, 32*1024))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(respRaw)
	}
	mux.HandleFunc("POST /api/notify", handleNotify)
	mux.HandleFunc("POST /admin/api/notify", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		handleNotify(w, r)
	})

	mux.HandleFunc("GET /admin/", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		renderPage(w, r, "Admin Console")
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		renderPage(w, r, "User Workspace")
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}

func isAdminEndpointRequest(r *http.Request) bool {
	return r.Header.Get("X-PUQ-Window-Role") == "admin" || r.Header.Get("X-PUQ-Role") == "admin"
}

func renderPage(w http.ResponseWriter, r *http.Request, title string) {
	theme := r.Header.Get("X-PUQ-Theme")
	if theme != "dark" {
		theme = "light"
	}
	lang := r.Header.Get("X-PUQ-Language")
	if lang == "" {
		lang = "en"
	}
	user := html.EscapeString(r.Header.Get("X-PUQ-User"))
	role := html.EscapeString(r.Header.Get("X-PUQ-Role"))
	prefix := html.EscapeString(envOr("GREETING_PREFIX", "Welcome to PUQ-NAS"))
	bg, fg, card, border := "#f8fafc", "#0f172a", "#ffffff", "#e2e8f0"
	if theme == "dark" {
		bg, fg, card, border = "#020617", "#f1f5f9", "#0f172a", "#1e293b"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html data-theme="%s" lang="%s">
<body style="margin:0;padding:24px;font-family:system-ui,sans-serif;background:%s;color:%s;">
  <div style="max-width:680px;margin:0 auto;padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <h2 style="margin:0 0 8px 0;">%s</h2>
    <p style="margin:0 0 14px 0;opacity:0.85;">%s, <b>%s</b> (role: <code>%s</code>, theme: <code>%s</code>, lang: <code>%s</code>)</p>
    <div style="display:flex;gap:10px;flex-wrap:wrap;">
      <button onclick="fetch('./api/notify',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({title:'Hello PUQ App',message:'Triggered from UI'})}).then(r=>r.json()).then(d=>document.getElementById('out').textContent=JSON.stringify(d,null,2))" style="padding:8px 14px;border-radius:8px;border:0;background:#0077e6;color:#fff;cursor:pointer;">Send Host Notification</button>
      <button onclick="fetch('./api/info').then(r=>r.json()).then(d=>document.getElementById('out').textContent=JSON.stringify(d,null,2))" style="padding:8px 14px;border-radius:8px;border:1px solid %s;background:transparent;color:inherit;cursor:pointer;">Inspect Runtime Context</button>
    </div>
    <pre id="out" style="margin-top:14px;padding:12px;border-radius:8px;background:rgba(100,116,139,0.12);font-size:12px;overflow:auto;"></pre>
  </div>
</body>
</html>`,
		theme, html.EscapeString(lang), bg, fg, card, border,
		html.EscapeString(title), prefix, user, role, theme, html.EscapeString(lang), border)
}

func unixClient(sock string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sock)
			},
		},
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
