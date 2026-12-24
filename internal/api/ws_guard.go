// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

type guardedConn struct {
	token    string
	username string
	cancel   func()
	check    func()
}

type sessionConnGuard struct {
	mu     sync.Mutex
	nextID uint64
	conns  map[uint64]guardedConn
}

func newSessionConnGuard() *sessionConnGuard {
	return &sessionConnGuard{
		conns: make(map[uint64]guardedConn),
	}
}

func (g *sessionConnGuard) Register(token, username string, cancel func()) uint64 {
	return g.RegisterWithCheck(token, username, cancel, nil)
}

func (g *sessionConnGuard) RegisterWithCheck(token, username string, cancel, check func()) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	id := g.nextID
	g.conns[id] = guardedConn{
		token:    token,
		username: username,
		cancel:   cancel,
		check:    check,
	}
	return id
}

func (g *sessionConnGuard) RevalidateAll() {
	g.mu.Lock()
	checks := make([]func(), 0, len(g.conns))
	for _, gc := range g.conns {
		if gc.check != nil {
			checks = append(checks, gc.check)
		}
	}
	g.mu.Unlock()
	for _, fn := range checks {
		go fn()
	}
}

func (g *sessionConnGuard) Unregister(id uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.conns, id)
}

func (g *sessionConnGuard) RevokeToken(token string) {
	if token == "" {
		return
	}
	g.mu.Lock()
	var cancels []func()
	for id, gc := range g.conns {
		if gc.token == token {
			cancels = append(cancels, gc.cancel)
			delete(g.conns, id)
		}
	}
	g.mu.Unlock()
	for _, fn := range cancels {
		if fn != nil {
			fn()
		}
	}
}

func (g *sessionConnGuard) RevokeUser(username string) {
	if username == "" {
		return
	}
	g.mu.Lock()
	var cancels []func()
	for id, gc := range g.conns {
		if gc.username == username {
			cancels = append(cancels, gc.cancel)
			delete(g.conns, id)
		}
	}
	g.mu.Unlock()
	for _, fn := range cancels {
		if fn != nil {
			fn()
		}
	}
}

// isAllowedWebSocketOrigin validates the Origin header against Host to prevent CSWSH.
// Non-browser clients without an Origin header are permitted.
func isAllowedWebSocketOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (g *Gateway) startSessionWatchdog(token, username, clientIP, requiredApp string, onRevoke func()) func() {
	var revokeOnce sync.Once
	triggerRevoke := func() {
		revokeOnce.Do(func() {
			if onRevoke != nil {
				onRevoke()
			}
		})
	}

	checkOnce := func() {
		if token == "" || g.systemClient == nil {
			return
		}
		vs := g.systemClient.ValidateSessionInfoWithIP(token, clientIP)
		if !vs.Authenticated ||
			vs.MustChangePassword ||
			(username != "" && vs.Username != username) ||
			(requiredApp != "" && !vs.IsAdmin && !vs.HasAnyApp(requiredApp)) {
			triggerRevoke()
		}
	}

	var regID uint64
	if g.connGuard != nil {
		regID = g.connGuard.RegisterWithCheck(token, username, triggerRevoke, checkOnce)
	}

	done := make(chan struct{})
	if token != "" && g.systemClient != nil {
		go func() {
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					vs := g.systemClient.ValidateSessionInfoWithIP(token, clientIP)
					if !vs.Authenticated ||
						vs.MustChangePassword ||
						(username != "" && vs.Username != username) ||
						(requiredApp != "" && !vs.IsAdmin && !vs.HasAnyApp(requiredApp)) {
						triggerRevoke()
						return
					}
				}
			}
		}()
	}

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			close(done)
			if g.connGuard != nil && regID != 0 {
				g.connGuard.Unregister(regID)
			}
		})
	}
}

type hijackTrackingRW struct {
	http.ResponseWriter
	mu       sync.Mutex
	conn     net.Conn
	hijacked bool
	closed   bool
}

func (rw *hijackTrackingRW) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := rw.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying ResponseWriter does not implement http.Hijacker")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	rw.mu.Lock()
	alreadyClosed := rw.closed
	if !alreadyClosed {
		rw.conn = conn
		rw.hijacked = true
	}
	rw.mu.Unlock()
	if alreadyClosed {
		_ = conn.Close()
		return nil, nil, errors.New("session revoked before hijack")
	}
	return conn, brw, nil
}

func (rw *hijackTrackingRW) Flush() {
	if fl, ok := rw.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (rw *hijackTrackingRW) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

func (rw *hijackTrackingRW) closeHijacked() {
	rw.mu.Lock()
	rw.closed = true
	c := rw.conn
	rw.conn = nil
	rw.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (g *Gateway) withWebSocketSessionGuard(requiredApp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			next.ServeHTTP(w, r)
			return
		}
		if !isAllowedWebSocketOrigin(r) {
			writeError(w, http.StatusForbidden, "invalid websocket origin")
			return
		}
		vs, ok := g.requireSessionInfo(w, r, true)
		if !ok {
			return
		}
		if requiredApp != "" && !vs.IsAdmin && !vs.HasAnyApp(requiredApp) {
			writeError(w, http.StatusForbidden, "insufficient application permissions")
			return
		}
		tok := readSessionToken(r)
		snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		rw := &hijackTrackingRW{ResponseWriter: w}
		stop := g.startSessionWatchdog(tok, vs.Username, clientIP, requiredApp, func() {
			cancel()
			rw.closeHijacked()
		})
		defer stop()

		next.ServeHTTP(rw, r.WithContext(ctx))
	})
}
