// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNewWebUIStaticHandler_CacheHeaders(t *testing.T) {
	staticFS := fstest.MapFS{
		"index.html":                     {Data: []byte("<!doctype html><html><body>PUQ-NAS</body></html>")},
		"assets/index-v0.16.1037-abc.js": {Data: []byte("console.log('ok');")},
		"favicon.svg":                    {Data: []byte("<svg></svg>")},
	}
	h := newWebUIStaticHandler(staticFS)

	// 1. Root & SPA fallback serve index.html with strict no-cache headers.
	for _, p := range []string{"/", "/index.html", "/desktop/vmm"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200", p, rec.Code)
		}
		cc := rec.Header().Get("Cache-Control")
		if !strings.Contains(cc, "no-store") || !strings.Contains(cc, "no-cache") {
			t.Fatalf("GET %s expected no-store/no-cache Cache-Control, got %q", p, cc)
		}
		if rec.Header().Get("Pragma") != "no-cache" {
			t.Fatalf("GET %s expected Pragma: no-cache, got %q", p, rec.Header().Get("Pragma"))
		}
	}

	// 2. Existing versioned /assets/* file gets immutable long-lived Cache-Control.
	recAsset := httptest.NewRecorder()
	reqAsset := httptest.NewRequest(http.MethodGet, "/assets/index-v0.16.1037-abc.js", nil)
	h.ServeHTTP(recAsset, reqAsset)
	if recAsset.Code != http.StatusOK {
		t.Fatalf("GET asset status=%d, want 200", recAsset.Code)
	}
	if cc := recAsset.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control on versioned asset, got %q", cc)
	}

	// 3. Missing /assets/* returns 404 (not SPA index.html) with no-store.
	recMiss := httptest.NewRecorder()
	reqMiss := httptest.NewRequest(http.MethodGet, "/assets/missing-old.js", nil)
	h.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("GET missing asset status=%d, want 404", recMiss.Code)
	}
	if cc := recMiss.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected no-store on missing asset 404, got %q", cc)
	}
}
