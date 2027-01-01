// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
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

func injectCSPNonceIntoHTML(data []byte, nonce string) []byte {
	if nonce == "" || len(data) == 0 {
		return data
	}
	meta := []byte(`<meta name="puqnas-csp-nonce" content="` + nonce + `" />`)
	lower := bytes.ToLower(data)
	if idx := bytes.Index(lower, []byte("</head>")); idx >= 0 {
		out := make([]byte, 0, len(data)+len(meta)+1)
		out = append(out, data[:idx]...)
		out = append(out, meta...)
		out = append(out, '\n')
		out = append(out, data[idx:]...)
		return out
	}
	headBlock := append([]byte("<head>"), meta...)
	headBlock = append(headBlock, []byte("</head>")...)
	for _, marker := range [][]byte{[]byte("<body"), []byte("</html>")} {
		if idx := bytes.Index(lower, marker); idx >= 0 {
			out := make([]byte, 0, len(data)+len(headBlock))
			out = append(out, data[:idx]...)
			out = append(out, headBlock...)
			out = append(out, data[idx:]...)
			return out
		}
	}
	return append(headBlock, data...)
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
			targetHTML := "index.html"
			if strings.HasSuffix(cleanPath, ".html") && relPath != "" && relPath != "index.html" {
				if st, err := fs.Stat(staticFS, relPath); err == nil && !st.IsDir() {
					targetHTML = relPath
				}
			}
			if data, err := fs.ReadFile(staticFS, targetHTML); err == nil {
				data = injectCSPNonceIntoHTML(data, cspNonceFromContext(r.Context()))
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
