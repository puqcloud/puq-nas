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
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type stackRecord struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
}

func runStackDBMode() {
	dbHost, _ := os.Hostname()
	dataFile := filepath.Join("/puq/slots/db", "records.json")
	var mu sync.Mutex
	workerHost := ""
	workerTicks := 0
	workerLastSeen := ""

	loadRecs := func() []stackRecord {
		raw, err := os.ReadFile(dataFile)
		if err != nil {
			return []stackRecord{}
		}
		var recs []stackRecord
		if json.Unmarshal(raw, &recs) != nil || recs == nil {
			return []stackRecord{}
		}
		return recs
	}
	saveRecs := func(recs []stackRecord) error {
		_ = os.MkdirAll(filepath.Dir(dataFile), 0o755)
		raw, _ := json.MarshalIndent(recs, "", "  ")
		return os.WriteFile(dataFile, raw, 0o644)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "db", "hostname": dbHost})
	})
	mux.HandleFunc("POST /internal/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Hostname string `json:"hostname"`
			Ticks    int    `json:"ticks"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		mu.Lock()
		workerHost = body.Hostname
		workerTicks = body.Ticks
		workerLastSeen = time.Now().UTC().Format(time.RFC3339)
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /diag", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		recs := loadRecs()
		wh, wt, wl := workerHost, workerTicks, workerLastSeen
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"db_hostname":      dbHost,
			"record_count":     len(recs),
			"worker_hostname":  wh,
			"worker_ticks":     wt,
			"worker_last_seen": wl,
			"has_app_token":    fileExists("/run/puq/app.token"),
			"has_host_sock":    fileExists("/run/puq/host.sock"),
		})
	})
	mux.HandleFunc("GET /records", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		recs := loadRecs()
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"records": recs})
	})
	mux.HandleFunc("POST /records", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Title  string `json:"title"`
			Author string `json:"author"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Title) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title is required"})
			return
		}
		mu.Lock()
		recs := loadRecs()
		rec := stackRecord{
			ID:        fmt.Sprintf("r-%d", time.Now().UnixNano()),
			Title:     strings.TrimSpace(body.Title),
			Author:    body.Author,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		recs = append([]stackRecord{rec}, recs...)
		err := saveRecs(recs)
		mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"record": rec, "records": recs})
	})
	mux.HandleFunc("DELETE /records/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		mu.Lock()
		recs := loadRecs()
		out := make([]stackRecord, 0, len(recs))
		for _, rec := range recs {
			if rec.ID != id {
				out = append(out, rec)
			}
		}
		_ = saveRecs(out)
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"records": out})
	})

	srv := &http.Server{Addr: ":7400", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "db serve: %v\n", err)
		os.Exit(1)
	}
}

func runStackWorkerMode() {
	workerHost, _ := os.Hostname()
	client := &http.Client{Timeout: 3 * time.Second}
	ticks := 0
	for {
		ticks++
		raw, _ := json.Marshal(map[string]any{"hostname": workerHost, "ticks": ticks})
		req, err := http.NewRequest(http.MethodPost, "http://db:7400/internal/heartbeat", bytes.NewReader(raw))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if res, err := client.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}
		time.Sleep(3 * time.Second)
	}
}

func runStackWebMode(appSock string) {
	_ = os.Remove(appSock)
	ln, err := net.Listen("unix", appSock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", appSock, err)
		os.Exit(1)
	}
	_ = os.Chmod(appSock, 0o660)

	webHost, _ := os.Hostname()
	dbClient := &http.Client{Timeout: 4 * time.Second}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_puq/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "app": "puq-notes-stack", "web_hostname": webHost})
	})
	mux.HandleFunc("GET /_puq/v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"busy": false})
	})
	mux.HandleFunc("POST /_puq/v1/events", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"received": true})
	})

	handleStackGet := func(w http.ResponseWriter, _ *http.Request) {
		var diag map[string]any
		if res, err := dbClient.Get("http://db:7400/diag"); err == nil {
			_ = json.NewDecoder(io.LimitReader(res.Body, 64*1024)).Decode(&diag)
			_ = res.Body.Close()
		}
		var recsObj map[string]any
		if res, err := dbClient.Get("http://db:7400/records"); err == nil {
			_ = json.NewDecoder(io.LimitReader(res.Body, 256*1024)).Decode(&recsObj)
			_ = res.Body.Close()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"web_hostname": webHost,
			"web_has_token": fileExists("/run/puq/app.token"),
			"web_has_host":  fileExists("/run/puq/host.sock"),
			"db_diag":       diag,
			"records":       recsObj["records"],
		})
	}
	mux.HandleFunc("GET /api/stack", handleStackGet)
	mux.HandleFunc("GET /admin/api/stack", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		handleStackGet(w, r)
	})

	handleRecordCreate := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Title string `json:"title"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Title) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title is required"})
			return
		}
		raw, _ := json.Marshal(map[string]string{
			"title":  strings.TrimSpace(body.Title),
			"author": r.Header.Get("X-PUQ-User"),
		})
		res, err := dbClient.Post("http://db:7400/records", "application/json", bytes.NewReader(raw))
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		defer func() { _ = res.Body.Close() }()
		out, _ := io.ReadAll(io.LimitReader(res.Body, 256*1024))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(out)
	}
	mux.HandleFunc("POST /api/records", handleRecordCreate)
	mux.HandleFunc("POST /admin/api/records", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		handleRecordCreate(w, r)
	})

	handleRecordDelete := func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodDelete, "http://db:7400/records/"+r.PathValue("id"), nil)
		res, err := dbClient.Do(req)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		defer func() { _ = res.Body.Close() }()
		out, _ := io.ReadAll(io.LimitReader(res.Body, 256*1024))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(out)
	}
	mux.HandleFunc("DELETE /api/records/{id}", handleRecordDelete)
	mux.HandleFunc("DELETE /admin/api/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		handleRecordDelete(w, r)
	})

	mux.HandleFunc("GET /admin/", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminEndpointRequest(r) {
			http.Error(w, "forbidden: admin endpoint access required", http.StatusForbidden)
			return
		}
		renderStackPage(w, r, webHost, "PUQ Stack Notes — Multi-Container Security & Topology")
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		renderStackPage(w, r, webHost, "PUQ Stack Notes (3-Container Docker Compose)")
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
		fmt.Fprintf(os.Stderr, "stack-web serve: %v\n", err)
		os.Exit(1)
	}
}

func renderStackPage(w http.ResponseWriter, r *http.Request, webHost, title string) {
	theme := r.Header.Get("X-PUQ-Theme")
	bg, fg, card, border := "#f8fafc", "#0f172a", "#ffffff", "#e2e8f0"
	if theme == "dark" {
		bg, fg, card, border = "#020617", "#f1f5f9", "#0f172a", "#1e293b"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html><body style="margin:0;padding:24px;font-family:system-ui,sans-serif;background:%s;color:%s;">
<div style="max-width:820px;margin:0 auto;display:grid;gap:16px;">
  <div style="padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <h2 style="margin:0 0 6px 0;">%s</h2>
    <div style="font-size:12px;opacity:0.75;">Connected 3-container Compose stack on isolated bridge network (web &rarr; db:7400 &larr; worker)</div>
    <div id="topo" style="margin-top:14px;display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:10px;font-size:12px;"></div>
  </div>
  <div style="padding:20px;border-radius:14px;background:%s;border:1px solid %s;">
    <h3 style="margin:0 0 10px 0;font-size:14px;">Shared Notes (Stored in <code>db</code> container)</h3>
    <div style="display:flex;gap:8px;">
      <input id="nt" placeholder="Write a note persisted in db container..." style="flex:1;padding:8px 12px;border-radius:8px;border:1px solid %s;background:transparent;color:inherit;" />
      <button onclick="addRec()" style="padding:8px 16px;border-radius:8px;border:0;background:#0077e6;color:#fff;font-weight:600;cursor:pointer;">Save</button>
    </div>
    <ul id="recs" style="margin:14px 0 0 0;padding:0;list-style:none;display:grid;gap:8px;"></ul>
  </div>
</div>
<script>
async function refresh(){
  const r = await fetch('./api/stack'); const d = await r.json();
  const db = d.db_diag || {};
  document.getElementById('topo').innerHTML =
    '<div style="padding:10px;border-radius:10px;border:1px solid rgba(148,163,184,0.3);"><b>web (primary)</b><br/>Host: <code>'+d.web_hostname+'</code><br/>app.token: '+d.web_has_token+' | host.sock: '+d.web_has_host+'</div>'
    + '<div style="padding:10px;border-radius:10px;border:1px solid rgba(148,163,184,0.3);"><b>db (worker)</b><br/>Host: <code>'+(db.db_hostname||'unreachable')+'</code><br/>app.token: '+db.has_app_token+' | host.sock: '+db.has_host_sock+'</div>'
    + '<div style="padding:10px;border-radius:10px;border:1px solid rgba(148,163,184,0.3);"><b>worker (worker)</b><br/>Host: <code>'+(db.worker_hostname||'starting...')+'</code><br/>Heartbeats: '+(db.worker_ticks||0)+'</div>';
  const ul = document.getElementById('recs'); ul.innerHTML = '';
  for(const rec of (d.records||[])){
    const li = document.createElement('li');
    li.style.cssText = 'display:flex;justify-content:space-between;align-items:center;padding:8px 12px;border-radius:8px;border:1px solid rgba(148,163,184,0.25);';
    li.innerHTML = '<span>'+rec.title.replace(/</g,'&lt;')+' <small style="opacity:0.6;">('+rec.author+')</small></span>';
    const b = document.createElement('button'); b.textContent='Delete'; b.style.cssText='border:0;background:transparent;color:#ef4444;cursor:pointer;';
    b.onclick = async () => { await fetch('./api/records/'+encodeURIComponent(rec.id), {method:'DELETE'}); refresh(); };
    li.appendChild(b); ul.appendChild(li);
  }
}
async function addRec(){
  const el = document.getElementById('nt'); if(!el.value.trim()) return;
  await fetch('./api/records', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({title:el.value})});
  el.value = ''; refresh();
}
refresh(); setInterval(refresh, 4000);
</script>
</body></html>`, bg, fg, card, border, html.EscapeString(title), card, border, border)
}
