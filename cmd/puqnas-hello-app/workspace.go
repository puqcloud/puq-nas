// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type workspaceNote struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
}

func runWorkspaceMode(appSock string) {
	_ = os.Remove(appSock)
	ln, err := net.Listen("unix", appSock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", appSock, err)
		os.Exit(1)
	}
	_ = os.Chmod(appSock, 0o660)

	startedAt := time.Now().UTC()
	containerHost, _ := os.Hostname()
	instanceUser := envOr("PUQ_INSTANCE_USER", "unknown")
	dataFile := filepath.Join("/puq/slots/workspace", "workspace.json")

	var mu sync.Mutex
	loadNotes := func() []workspaceNote {
		raw, err := os.ReadFile(dataFile)
		if err != nil {
			return []workspaceNote{}
		}
		var notes []workspaceNote
		if json.Unmarshal(raw, &notes) != nil || notes == nil {
			return []workspaceNote{}
		}
		return notes
	}
	saveNotes := func(notes []workspaceNote) error {
		_ = os.MkdirAll(filepath.Dir(dataFile), 0o755)
		raw, _ := json.MarshalIndent(notes, "", "  ")
		return os.WriteFile(dataFile, raw, 0o644)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_puq/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "ok",
			"app":           "puq-cloud-workspace",
			"instance_user": instanceUser,
			"hostname":      containerHost,
		})
	})
	mux.HandleFunc("GET /_puq/v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"busy": false, "instance_user": instanceUser})
	})
	mux.HandleFunc("POST /_puq/v1/events", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"received": true})
	})

	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		notes := loadNotes()
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"app":                "puq-cloud-workspace",
			"container_hostname": containerHost,
			"instance_user":      instanceUser,
			"request_user":       r.Header.Get("X-PUQ-User"),
			"role":               r.Header.Get("X-PUQ-Role"),
			"started_at":         startedAt.Format(time.RFC3339),
			"uptime_seconds":     int64(time.Since(startedAt).Seconds()),
			"slot_path":          "/puq/slots/workspace",
			"notes":              notes,
		})
	})

	mux.HandleFunc("POST /api/notes", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Text) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "text is required"})
			return
		}
		mu.Lock()
		notes := loadNotes()
		note := workspaceNote{
			ID:        fmt.Sprintf("n-%d", time.Now().UnixNano()),
			Text:      strings.TrimSpace(body.Text),
			Author:    r.Header.Get("X-PUQ-User"),
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		notes = append([]workspaceNote{note}, notes...)
		err := saveNotes(notes)
		mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"note": note, "notes": notes})
	})

	mux.HandleFunc("DELETE /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		mu.Lock()
		notes := loadNotes()
		filtered := make([]workspaceNote, 0, len(notes))
		for _, n := range notes {
			if n.ID != id {
				filtered = append(filtered, n)
			}
		}
		_ = saveNotes(filtered)
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"notes": filtered})
	})

	// Admin Fleet Proxy over host.sock (/internal/app-api/v1/instances*)
	callHost := func(ctx context.Context, method, path string, body []byte) (int, []byte) {
		hostSock := envOr("PUQ_HOST_SOCKET", "/run/puq/host.sock")
		tokBytes, err := os.ReadFile(envOr("PUQ_APP_TOKEN_FILE", "/run/puq/app.token"))
		if err != nil {
			return http.StatusInternalServerError, []byte(`{"error":"missing app token"}`)
		}
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, rdr)
		if err != nil {
			return http.StatusInternalServerError, []byte(`{"error":"request build failed"}`)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tokBytes)))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := unixClient(hostSock, 15*time.Second).Do(req)
		if err != nil {
			return http.StatusBadGateway, []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
		}
		defer func() { _ = res.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 512*1024))
		return res.StatusCode, raw
	}

	requireAdminRole := func(w http.ResponseWriter, r *http.Request) bool {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return false
		}
		return true
	}

	mux.HandleFunc("GET /admin/api/instances", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		code, raw := callHost(r.Context(), http.MethodGet, "/internal/app-api/v1/instances", nil)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("POST /admin/api/instances/{username}/{action}", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		act := r.PathValue("action")
		if act != "start" && act != "stop" && act != "restart" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported action"})
			return
		}
		code, raw := callHost(r.Context(), http.MethodPost, "/internal/app-api/v1/instances/"+url.PathEscape(r.PathValue("username"))+"/"+act, []byte("{}"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("DELETE /admin/api/instances/{username}", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		q := ""
		if r.URL.Query().Get("delete_data") == "true" {
			q = "?delete_data=true"
		}
		code, raw := callHost(r.Context(), http.MethodDelete, "/internal/app-api/v1/instances/"+url.PathEscape(r.PathValue("username"))+q, nil)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("POST /admin/api/restart-all", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		code, raw := callHost(r.Context(), http.MethodPost, "/internal/app-api/v1/instances-restart-all", []byte("{}"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("PUT /admin/api/policy", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16*1024))
		code, raw := callHost(r.Context(), http.MethodPut, "/internal/app-api/v1/instance-policy", body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	})

	mux.HandleFunc("GET /admin/", func(w http.ResponseWriter, r *http.Request) {
		if !requireAdminRole(w, r) {
			return
		}
		renderWorkspaceAdminPage(w, r, containerHost, instanceUser)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		renderWorkspaceUserPage(w, r, containerHost, instanceUser)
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

func renderWorkspaceUserPage(w http.ResponseWriter, r *http.Request, host, instUser string) {
	theme := r.Header.Get("X-PUQ-Theme")
	bg, fg, card, border := "#f8fafc", "#0f172a", "#ffffff", "#e2e8f0"
	if theme == "dark" {
		bg, fg, card, border = "#020617", "#f1f5f9", "#0f172a", "#1e293b"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html><body style="margin:0;padding:24px;font-family:system-ui,sans-serif;background:%s;color:%s;">
<div style="max-width:760px;margin:0 auto;display:grid;gap:16px;">
  <div style="padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <div style="display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap;">
      <div>
        <div style="font-size:12px;opacity:0.7;">PUQ Cloud Workspace &middot; Isolated Per-User Container</div>
        <h2 style="margin:4px 0 0 0;">User: %s</h2>
      </div>
      <span style="padding:4px 10px;border-radius:999px;background:#10b98122;color:#10b981;font-size:12px;font-weight:600;">Container: %s</span>
    </div>
    <div id="meta" style="margin-top:12px;font-size:12px;opacity:0.8;">Loading session...</div>
  </div>
  <div style="padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <h3 style="margin:0 0 10px 0;font-size:14px;">Private Workspace Notes (Isolated Btrfs Subvolume)</h3>
    <div style="display:flex;gap:8px;">
      <input id="txt" placeholder="Add private note inside this user container..." style="flex:1;padding:8px 12px;border-radius:8px;border:1px solid %s;background:transparent;color:inherit;" />
      <button onclick="addNote()" style="padding:8px 16px;border-radius:8px;border:0;background:#0077e6;color:#fff;font-weight:600;cursor:pointer;">Save Note</button>
    </div>
    <ul id="list" style="margin:14px 0 0 0;padding:0;list-style:none;display:grid;gap:8px;"></ul>
  </div>
</div>
<script>
async function refresh(){
  const r = await fetch('./api/session'); const d = await r.json();
  document.getElementById('meta').textContent = 'PUQ_INSTANCE_USER=' + d.instance_user + ' | Hostname=' + d.container_hostname + ' | Slot=' + d.slot_path + ' | Uptime=' + d.uptime_seconds + 's';
  const ul = document.getElementById('list'); ul.innerHTML = '';
  for(const n of (d.notes||[])){
    const li = document.createElement('li');
    li.style.cssText = 'display:flex;justify-content:space-between;align-items:center;padding:8px 12px;border-radius:8px;border:1px solid rgba(148,163,184,0.25);';
    li.innerHTML = '<span>' + n.text.replace(/</g,'&lt;') + ' <small style="opacity:0.6;">(' + n.author + ')</small></span>';
    const b = document.createElement('button'); b.textContent='Delete'; b.style.cssText='border:0;background:transparent;color:#ef4444;cursor:pointer;';
    b.onclick = async () => { await fetch('./api/notes/' + encodeURIComponent(n.id), {method:'DELETE'}); refresh(); };
    li.appendChild(b); ul.appendChild(li);
  }
}
async function addNote(){
  const el = document.getElementById('txt'); if(!el.value.trim()) return;
  await fetch('./api/notes', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({text:el.value})});
  el.value = ''; refresh();
}
refresh();
</script>
</body></html>`, bg, fg, card, border, html.EscapeString(instUser), html.EscapeString(host), card, border, border)
}

func renderWorkspaceAdminPage(w http.ResponseWriter, r *http.Request, host, instUser string) {
	theme := r.Header.Get("X-PUQ-Theme")
	bg, fg, card, border := "#f8fafc", "#0f172a", "#ffffff", "#e2e8f0"
	if theme == "dark" {
		bg, fg, card, border = "#020617", "#f1f5f9", "#0f172a", "#1e293b"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html><body style="margin:0;padding:24px;font-family:system-ui,sans-serif;background:%s;color:%s;">
<div style="max-width:860px;margin:0 auto;display:grid;gap:16px;">
  <div style="padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <div style="display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap;">
      <div>
        <div style="font-size:12px;opacity:0.7;">PUQ Cloud Workspace &middot; Admin Fleet Manager (via host.sock)</div>
        <h2 style="margin:4px 0 0 0;">Per-User Container Instances</h2>
      </div>
      <div style="display:flex;gap:8px;align-items:center;">
        <label style="font-size:12px;">Auto-Sleep:
          <select id="sleep" onchange="savePolicy()" style="padding:4px 8px;border-radius:6px;border:1px solid %s;background:transparent;color:inherit;">
            <option value="0">Never</option>
            <option value="1">1 min</option>
            <option value="5">5 min</option>
            <option value="15">15 min</option>
            <option value="30">30 min</option>
            <option value="60">60 min</option>
          </select>
        </label>
        <button onclick="restartAll()" style="padding:6px 12px;border-radius:8px;border:0;background:#0077e6;color:#fff;font-size:12px;font-weight:600;cursor:pointer;">Restart All</button>
        <button onclick="loadFleet()" style="padding:6px 12px;border-radius:8px;border:1px solid %s;background:transparent;color:inherit;font-size:12px;cursor:pointer;">Refresh</button>
      </div>
    </div>
    <div style="margin-top:8px;font-size:11px;opacity:0.7;">Admin viewer container: %s (user=%s)</div>
  </div>
  <div style="padding:16px;border-radius:14px;background:%s;border:1px solid %s;overflow:auto;">
    <table style="width:100%%;border-collapse:collapse;font-size:12px;text-align:left;">
      <thead><tr style="border-bottom:1px solid %s;opacity:0.7;">
        <th style="padding:8px;">User</th><th style="padding:8px;">Status</th><th style="padding:8px;">Container ID</th><th style="padding:8px;">Idle</th><th style="padding:8px;">Actions</th>
      </tr></thead>
      <tbody id="rows"></tbody>
    </table>
  </div>
</div>
<script>
async function loadFleet(){
  const r = await fetch('./api/instances'); const d = await r.json();
  document.getElementById('sleep').value = String(d.idle_sleep_minutes ?? 15);
  const tb = document.getElementById('rows'); tb.innerHTML = '';
  for(const inst of (d.instances||[])){
    const tr = document.createElement('tr'); tr.style.borderBottom = '1px solid rgba(148,163,184,0.18)';
    tr.innerHTML = '<td style="padding:8px;font-weight:600;">'+inst.username+'</td>'
      + '<td style="padding:8px;">'+inst.status+'</td>'
      + '<td style="padding:8px;font-family:monospace;">'+(inst.container_id||'-')+'</td>'
      + '<td style="padding:8px;">'+(inst.status==='running'?inst.idle_seconds+'s':'-')+'</td>';
    const td = document.createElement('td'); td.style.cssText='padding:8px;display:flex;gap:6px;';
    const mk = (lbl, fn, clr) => { const b=document.createElement('button'); b.textContent=lbl; b.style.cssText='padding:4px 8px;border-radius:6px;border:1px solid rgba(148,163,184,0.35);background:transparent;cursor:pointer;font-size:11px;color:'+(clr||'inherit'); b.onclick=fn; return b; };
    if(inst.status==='running'){
      td.appendChild(mk('Sleep', ()=>act(inst.username,'stop')));
      td.appendChild(mk('Restart', ()=>act(inst.username,'restart')));
    } else {
      td.appendChild(mk('Wake', ()=>act(inst.username,'start'), '#0077e6'));
    }
    td.appendChild(mk('Purge Data', ()=>purge(inst.username), '#ef4444'));
    tr.appendChild(td); tb.appendChild(tr);
  }
}
async function act(u, a){ await fetch('./api/instances/'+encodeURIComponent(u)+'/'+a, {method:'POST'}); loadFleet(); }
async function purge(u){ await fetch('./api/instances/'+encodeURIComponent(u)+'?delete_data=true', {method:'DELETE'}); loadFleet(); }
async function restartAll(){ await fetch('./api/restart-all', {method:'POST'}); loadFleet(); }
async function savePolicy(){ const v=Number(document.getElementById('sleep').value); await fetch('./api/policy', {method:'PUT', headers:{'Content-Type':'application/json'}, body:JSON.stringify({idle_sleep_minutes:v})}); }
loadFleet();
</script>
</body></html>`, bg, fg, card, border, border, border, html.EscapeString(host), html.EscapeString(instUser), card, border, border)
}
