// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPuqctlAPITableJSONCompletionAndTUIOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/auth/whoami":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authenticated": true,
				"auth_source":   "so_peercred",
				"username":      "root",
				"uid":           0,
				"role":          "admin",
				"is_admin":      true,
				"locked":        false,
			})
		case r.URL.Path == "/api/v1/system/state":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hostname":    "puq-test",
				"os_version":  "0.12.1004",
				"active_slot": "slot-a",
				"stage":       2,
				"md0_ro":      true,
				"locked":      false,
			})
		case r.URL.Path == "/api/v1/services":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"services": []map[string]any{
					{"id": "system", "name": "System & Vault", "state": "running", "stage": 1, "pid": 100, "rss_bytes": 10485760, "nice": -5, "io_class": "best-effort", "oom_score_adj": -700},
				},
			})
		case r.URL.Path == "/api/v1/system/telemetry":
			_ = json.NewEncoder(w).Encode(map[string]any{"cpu_percent": 5.5, "mem_used_bytes": 1073741824, "mem_total_bytes": 4294967296})
		case r.URL.Path == "/api/v1/storage/overview":
			_ = json.NewEncoder(w).Encode(map[string]any{"health_status": "healthy", "health_summary": "All pools healthy"})
		case r.URL.Path == "/api/v1/system/network":
			_ = json.NewEncoder(w).Encode(map[string]any{"interfaces": []any{}})
		case r.URL.Path == "/api/v1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{}})
		case r.URL.Path == "/api/v1/logs/entries":
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	code := run([]string{"--host", srv.URL, "--no-color", "whoami"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "User: root") {
		t.Fatalf("whoami failed code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--host", srv.URL, "--json", "api", "get", "system/state"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"hostname": "puq-test"`) {
		t.Fatalf("api get failed code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--host", srv.URL, "--no-color", "service", "list"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "System & Vault") {
		t.Fatalf("service list failed code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"completion", "bash"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "_puqctl_complete") {
		t.Fatalf("completion bash failed code=%d out=%q", code, out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--host", srv.URL, "--no-color", "tui", "--once"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "PUQ-NAS Console TUI") || !strings.Contains(out.String(), "puq-test") {
		t.Fatalf("tui --once failed code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
