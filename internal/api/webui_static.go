// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

func setNoCacheHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
}

// newWebUIStaticHandler serves embedded Web UI assets with strict no-cache for HTML/SPA entrypoints
// and immutable long-lived caching for versioned/hashed /assets/* bundles.
func newWebUIStaticHandler(staticFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := path.Clean("/" + strings.TrimSpace(r.URL.Path))
		relPath := strings.TrimPrefix(cleanPath, "/")

		if strings.HasPrefix(cleanPath, "/assets/") {
			if st, err := fs.Stat(staticFS, relPath); err != nil || st.IsDir() {
				setNoCacheHeaders(w.Header())
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			fileServer.ServeHTTP(w, r)
			return
		}

		isEntry := cleanPath == "/" ||
			cleanPath == "/index.html" ||
			strings.HasSuffix(cleanPath, ".html") ||
			cleanPath == "/site.webmanifest"
		if !isEntry {
			if st, err := fs.Stat(staticFS, relPath); err == nil && !st.IsDir() {
				w.Header().Set("Cache-Control", "no-cache, must-revalidate")
				fileServer.ServeHTTP(w, r)
				return
			}
			// SPA fallback to index.html for unknown client routes.
			isEntry = true
		}

		if isEntry && (cleanPath == "/" || cleanPath == "/index.html" || strings.HasSuffix(cleanPath, ".html") || relPath != "site.webmanifest") {
			if data, err := fs.ReadFile(staticFS, "index.html"); err == nil {
				setNoCacheHeaders(w.Header())
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
		}

		setNoCacheHeaders(w.Header())
		fileServer.ServeHTTP(w, r)
	})
}
