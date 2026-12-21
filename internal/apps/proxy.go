// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"path"
	"slices"
	"strings"
	"time"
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
	app, ok := s.mgr.GetInstalled(appID)
	if !ok {
		writeAppError(w, http.StatusNotFound, "application is not installed")
		return
	}

	subPath := strings.TrimPrefix(r.URL.Path, "/app/"+appID)
	if subPath == "" {
		subPath = "/"
	}
	cleanSub := path.Clean("/" + subPath)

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
		writeAppError(w, http.StatusForbidden, "insufficient permissions for this application endpoint")
		return
	}

	username := r.Header.Get("X-PUQ-User")
	theme := s.mgr.ResolveUserTheme(username)
	lang := s.mgr.ResolveUserLanguage(username)

	paths := s.mgr.RuntimePathsFor(appID)
	if app.Manifest.ExecutionMode == "per-user-instance" {
		userPaths, err := s.mgr.EnsureUserInstanceRunning(r.Context(), appID, username)
		if err != nil {
			writeAppError(w, http.StatusServiceUnavailable, "failed to start user application instance: "+err.Error())
			return
		}
		paths = userPaths
	}
	tr := s.getOrCreateProxyTransport(paths.AppSocket)
	rev := &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1,
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "unix"
			req.URL.Path = subPath
			req.URL.RawPath = ""
			req.Header.Set("X-PUQ-App-ID", appID)
			req.Header.Set("X-PUQ-Window-ID", windowID)
			req.Header.Set("X-PUQ-Window-Role", windowRole)
			req.Header.Set("X-PUQ-Theme", theme)
			req.Header.Set("X-PUQ-Language", lang)
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, err error) {
			writeAppError(rw, http.StatusBadGateway, "application socket unavailable: "+err.Error())
		},
	}
	rev.ServeHTTP(w, r)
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
