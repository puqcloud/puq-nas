// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type probeState struct {
	Hits       int64             `json:"hits"`
	LastHitAt  string            `json:"last_hit_at,omitempty"`
	LastSource string            `json:"last_source,omitempty"`
	LastEvent  *receivedEvent    `json:"last_event,omitempty"`
	RecentHits []probeHitSummary `json:"recent_hits,omitempty"`
}

type probeHitSummary struct {
	Seq       int64  `json:"seq"`
	Timestamp string `json:"timestamp"`
	Remote    string `json:"remote"`
	Path      string `json:"path"`
}

func runPortProbeMode(appSock string) {
	_ = os.Remove(appSock)
	ln, err := net.Listen("unix", appSock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", appSock, err)
		os.Exit(1)
	}
	_ = os.Chmod(appSock, 0o660)

	dataDir := "/puq/slots/data"
	_ = os.MkdirAll(dataDir, 0o755)
	statePath := filepath.Join(dataDir, "probe-state.json")

	var mu sync.Mutex
	st := loadProbeState(statePath)

	readAssignedHostPort := func() int {
		raw, err := os.ReadFile(envOr("PUQ_CONTEXT_FILE", "/run/puq/context.json"))
		if err != nil {
			return 0
		}
		type portInfo struct {
			HostPort int `json:"host_port"`
		}
		var ctxObj struct {
			Network struct {
				AssignedPorts map[string]portInfo `json:"assigned_ports"`
			} `json:"network"`
			AssignedPorts map[string]portInfo `json:"assigned_ports"`
		}
		if json.Unmarshal(raw, &ctxObj) == nil {
			ports := ctxObj.Network.AssignedPorts
			if len(ports) == 0 {
				ports = ctxObj.AssignedPorts
			}
			if p, ok := ports["http_probe"]; ok {
				return p.HostPort
			}
			for _, p := range ports {
				if p.HostPort > 0 {
					return p.HostPort
				}
			}
		}
		return 0
	}

	recordHit := func(remote, path string) probeState {
		mu.Lock()
		defer mu.Unlock()
		st.Hits++
		now := time.Now().UTC().Format(time.RFC3339)
		st.LastHitAt = now
		st.LastSource = remote
		st.RecentHits = append(st.RecentHits, probeHitSummary{
			Seq:       st.Hits,
			Timestamp: now,
			Remote:    remote,
			Path:      path,
		})
		if len(st.RecentHits) > 15 {
			st.RecentHits = st.RecentHits[len(st.RecentHits)-15:]
		}
		saveProbeState(statePath, st)
		return st
	}

	probePort := envOr("PUQ_PROBE_PORT", "8090")
	tcpMux := http.NewServeMux()
	handleTCPProbe := func(w http.ResponseWriter, r *http.Request) {
		cur := recordHit(r.RemoteAddr, r.URL.Path)
		hostPort := readAssignedHostPort()
		hostname, _ := os.Hostname()
		fmt.Printf("%s [INFO] puq-port-probe direct hit #%d from %s path=%s host_port=%d\n",
			time.Now().UTC().Format(time.RFC3339), cur.Hits, r.RemoteAddr, r.URL.Path, hostPort)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"app_id":             "puq-port-probe",
			"listener":           "direct-host-port",
			"container_port":     8090,
			"assigned_host_port": hostPort,
			"container_hostname": hostname,
			"hits":               cur.Hits,
			"last_event":         cur.LastEvent,
			"timestamp":          time.Now().UTC().Format(time.RFC3339),
		})
	}
	tcpMux.HandleFunc("/", handleTCPProbe)
	tcpMux.HandleFunc("/probe", handleTCPProbe)

	tcpSrv := &http.Server{
		Addr:              "0.0.0.0:" + probePort,
		Handler:           tcpMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		fmt.Printf("%s [INFO] puq-port-probe listening on TCP :%s\n", time.Now().UTC().Format(time.RFC3339), probePort)
		if lErr := tcpSrv.ListenAndServe(); lErr != nil && lErr != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "tcp listener :%s error: %v\n", probePort, lErr)
		}
	}()

	uxMux := http.NewServeMux()
	uxMux.HandleFunc("GET /_puq/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "app": "puq-port-probe"})
	})
	uxMux.HandleFunc("GET /_puq/v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"busy": false, "active_sessions": 0})
	})
	uxMux.HandleFunc("GET /_puq/v1/state", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits := st.Hits
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"tray": map[string]any{
				"visible": true,
				"status":  fmt.Sprintf("Port %d (%d hits)", readAssignedHostPort(), hits),
			},
			"widget": map[string]any{
				"title": "Port Probe",
				"items": []map[string]string{
					{"label": "Host Port", "value": fmt.Sprintf("%d/tcp", readAssignedHostPort())},
					{"label": "Probe Hits", "value": fmt.Sprintf("%d", hits)},
				},
			},
		})
	})
	uxMux.HandleFunc("POST /_puq/v1/events", func(w http.ResponseWriter, r *http.Request) {
		var ev receivedEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&ev); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		ev.ReceivedAt = time.Now().UTC().Format(time.RFC3339)
		mu.Lock()
		st.LastEvent = &ev
		saveProbeState(statePath, st)
		mu.Unlock()
		fmt.Printf("%s [INFO] puq-port-probe received host event type=%s\n", time.Now().UTC().Format(time.RFC3339), ev.Type)
		writeJSON(w, http.StatusOK, map[string]any{"received": true})
	})

	uxMux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		cp := st
		mu.Unlock()
		hostname, _ := os.Hostname()
		writeJSON(w, http.StatusOK, map[string]any{
			"app_id":             "puq-port-probe",
			"container_port":     8090,
			"assigned_host_port": readAssignedHostPort(),
			"container_hostname": hostname,
			"state":              cp,
		})
	})
	uxMux.HandleFunc("GET /admin/api/status", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "administrator access required"})
			return
		}
		mu.Lock()
		cp := st
		mu.Unlock()
		hostname, _ := os.Hostname()
		writeJSON(w, http.StatusOK, map[string]any{
			"app_id":             "puq-port-probe",
			"admin":              true,
			"container_port":     8090,
			"assigned_host_port": readAssignedHostPort(),
			"container_hostname": hostname,
			"state":              cp,
		})
	})

	renderUI := func(w http.ResponseWriter, r *http.Request, title string) {
		theme := r.Header.Get("X-PUQ-Theme")
		if theme != "dark" {
			theme = "light"
		}
		bg, fg, card, border := "#f8fafc", "#0f172a", "#ffffff", "#e2e8f0"
		if theme == "dark" {
			bg, fg, card, border = "#020617", "#f1f5f9", "#0f172a", "#1e293b"
		}
		hp := readAssignedHostPort()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html>
<html data-theme="%s">
<body style="margin:0;padding:24px;font-family:system-ui,sans-serif;background:%s;color:%s;">
  <div style="max-width:720px;margin:0 auto;padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <h2 style="margin:0 0 8px 0;">%s</h2>
    <p style="margin:0 0 12px 0;opacity:0.85;">Forwarded TCP Port: <b>%d</b> &rarr; Container <code>8090/tcp</code></p>
    <p style="margin:0 0 14px 0;font-size:13px;">Direct endpoint: <code>http://&lt;NAS-IP&gt;:%d/probe</code></p>
    <button onclick="fetch('./api/status').then(r=>r.json()).then(d=>document.getElementById('out').textContent=JSON.stringify(d,null,2))" style="padding:8px 14px;border-radius:8px;border:0;background:#0077e6;color:#fff;cursor:pointer;">Refresh Port Telemetry</button>
    <pre id="out" style="margin-top:14px;padding:12px;border-radius:8px;background:rgba(100,116,139,0.12);font-size:12px;overflow:auto;"></pre>
  </div>
  <script>fetch('./api/status').then(r=>r.json()).then(d=>{document.getElementById('out').textContent=JSON.stringify(d,null,2);});</script>
</body>
</html>`, theme, bg, fg, card, border, html.EscapeString(title), hp, hp)
	}
	uxMux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		renderUI(w, r, "PUQ Port Probe")
	})
	uxMux.HandleFunc("GET /admin/", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "403 Forbidden: admin endpoint", http.StatusForbidden)
			return
		}
		renderUI(w, r, "PUQ Port Probe — Admin Diagnostics")
	})

	uxSrv := &http.Server{Handler: uxMux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = uxSrv.Serve(ln)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tcpSrv.Shutdown(ctx)
	_ = uxSrv.Shutdown(ctx)
}

func loadProbeState(path string) probeState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return probeState{}
	}
	var st probeState
	_ = json.Unmarshal(raw, &st)
	return st
}

func saveProbeState(path string, st probeState) {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, append(raw, '\n'), 0o644)
}
