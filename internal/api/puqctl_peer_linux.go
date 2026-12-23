// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"log"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

type cliPeerCredKey struct{}
type cliPeerSessionKey struct{}

// CLIPeerCredentials stores kernel-verified Linux SO_PEERCRED metadata for a puqctl Unix socket connection.
type CLIPeerCredentials struct {
	UID int
	GID int
	PID int
}

func contextWithCLIPeerCred(ctx context.Context, cred CLIPeerCredentials) context.Context {
	return context.WithValue(ctx, cliPeerCredKey{}, cred)
}

func cliPeerCredFromContext(ctx context.Context) (CLIPeerCredentials, bool) {
	if ctx == nil {
		return CLIPeerCredentials{}, false
	}
	v, ok := ctx.Value(cliPeerCredKey{}).(CLIPeerCredentials)
	return v, ok
}

func contextWithCLIPeerSession(ctx context.Context, vs runtime.ValidatedSession) context.Context {
	return context.WithValue(ctx, cliPeerSessionKey{}, vs)
}

func cliPeerSessionFromContext(ctx context.Context) (runtime.ValidatedSession, bool) {
	if ctx == nil {
		return runtime.ValidatedSession{}, false
	}
	v, ok := ctx.Value(cliPeerSessionKey{}).(runtime.ValidatedSession)
	return v, ok
}

func extractUnixPeerCred(ctx context.Context, c net.Conn) context.Context {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return ctx
	}
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return ctx
	}
	var cred CLIPeerCredentials
	var sockErr error
	ctrlErr := rawConn.Control(func(fd uintptr) {
		ucred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err != nil {
			sockErr = err
			return
		}
		cred = CLIPeerCredentials{
			UID: int(ucred.Uid),
			GID: int(ucred.Gid),
			PID: int(ucred.Pid),
		}
	})
	if ctrlErr != nil || sockErr != nil {
		return ctx
	}
	return contextWithCLIPeerCred(ctx, cred)
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *Gateway) cliPeerMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, hasCred := cliPeerCredFromContext(r.Context())
		actor := "unknown (puqctl)"
		uid := -1
		pid := 0
		if hasCred {
			uid = cred.UID
			pid = cred.PID
			if g.systemClient != nil && readSessionToken(r) == "" {
				vs := g.systemClient.ResolvePeerUIDSession(cred.UID)
				if vs.Authenticated {
					r = r.WithContext(contextWithCLIPeerSession(r.Context(), vs))
					actor = vs.Username + " (puqctl)"
				} else if cred.UID == 0 {
					actor = "root (puqctl)"
				}
			}
		}

		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			log.Printf("AUDIT actor=%q uid=%d pid=%d method=%s path=%s status=%d", actor, uid, pid, r.Method, r.URL.Path, sw.status)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) handleAuthWhoami(w http.ResponseWriter, r *http.Request) {
	var vs runtime.ValidatedSession
	if tok := readSessionToken(r); tok != "" && g.systemClient != nil {
		snap := loadSecurityPublicSnapshot(runtime.DefaultSecurityPublicSnap)
		clientIP := resolveClientIPWithTrust(r, snap.TrustedProxies)
		vs = g.systemClient.ValidateSessionInfoWithIP(tok, clientIP)
	} else if peerVS, ok := cliPeerSessionFromContext(r.Context()); ok {
		vs = peerVS
	}
	authSource := "none"
	if vs.Authenticated {
		if _, ok := cliPeerSessionFromContext(r.Context()); ok && readSessionToken(r) == "" {
			authSource = "so_peercred"
		} else {
			authSource = "token"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":        vs.Authenticated,
		"locked":               vs.Locked,
		"auth_source":          authSource,
		"username":             vs.Username,
		"uid":                  vs.UID,
		"role":                 vs.Role,
		"is_admin":             vs.IsAdmin,
		"groups":               vs.Groups,
		"must_change_password": vs.MustChangePassword,
	})
}

// ServeCLI serves the public API over a dedicated Unix socket with Linux SO_PEERCRED authentication.
func (g *Gateway) ServeCLI(ln net.Listener) error {
	if g.cliServer == nil {
		g.cliServer = &http.Server{
			Handler:           svc.RequestIDMiddleware(stripPublicPUQHeadersMiddleware(g.cliPeerMiddleware(g.buildPublicMux()))),
			ConnContext:       extractUnixPeerCred,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       20 * time.Minute,
			WriteTimeout:      40 * time.Minute,
			IdleTimeout:       120 * time.Second,
		}
	}
	return g.cliServer.Serve(ln)
}

func isCLIPeerRequest(r *http.Request) bool {
	if _, ok := cliPeerSessionFromContext(r.Context()); ok {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("User-Agent"))), "puqctl/")
}
