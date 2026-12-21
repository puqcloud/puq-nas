// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type peekConn struct {
	net.Conn
	first    byte
	hasFirst bool
}

func (c *peekConn) Read(p []byte) (int, error) {
	if c.hasFirst && len(p) > 0 {
		p[0] = c.first
		c.hasFirst = false
		return 1, nil
	}
	return c.Conn.Read(p)
}

type chanListener struct {
	addr   net.Addr
	ch     chan net.Conn
	done   chan struct{}
	closeO sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr: addr,
		ch:   make(chan net.Conn, 64),
		done: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c, ok := <-l.ch:
		if !ok {
			return nil, net.ErrClosed
		}
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.closeO.Do(func() {
		close(l.done)
	})
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return l.addr
}

func (l *chanListener) enqueue(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.done:
		return false
	}
}

type httpTLSMux struct {
	httpsSrv    *http.Server
	redirectSrv *http.Server
	baseLn      net.Listener
	mu          sync.Mutex
}

func newHTTPTLSMux(httpsSrv *http.Server) *httpTLSMux {
	return &httpTLSMux{
		httpsSrv: httpsSrv,
	}
}

func (m *httpTLSMux) ListenAndServe(addr, certFile, keyFile string, tlsCfg *tls.Config) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return m.Serve(ln, certFile, keyFile, tlsCfg)
}

func (m *httpTLSMux) Serve(ln net.Listener, certFile, keyFile string, tlsCfg *tls.Config) error {
	tlsLn := newChanListener(ln.Addr())
	httpLn := newChanListener(ln.Addr())

	redirectSrv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == "/healthz" {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodHead {
					return
				}
				bootID := ""
				if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
					bootID = strings.TrimSpace(string(raw))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":         "ok",
					"stage":          "1",
					"https_required": true,
					"boot_id":        bootID,
				})
				return
			}
			host := r.Host
			if host == "" {
				if _, port, err := net.SplitHostPort(ln.Addr().String()); err == nil && port != "" {
					host = "localhost:" + port
				} else {
					host = "localhost"
				}
			}
			target := "https://" + host + r.URL.RequestURI()
			code := http.StatusFound
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				code = http.StatusTemporaryRedirect
			}
			http.Redirect(w, r, target, code)
		}),
	}

	m.mu.Lock()
	m.baseLn = ln
	m.redirectSrv = redirectSrv
	m.mu.Unlock()

	if tlsCfg != nil {
		m.httpsSrv.TLSConfig = tlsCfg
	}

	errCh := make(chan error, 2)
	go func() {
		errCh <- m.httpsSrv.ServeTLS(tlsLn, certFile, keyFile)
	}()
	go func() {
		errCh <- redirectSrv.Serve(httpLn)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			_ = tlsLn.Close()
			_ = httpLn.Close()
			if errors.Is(err, net.ErrClosed) {
				return http.ErrServerClosed
			}
			return err
		}
		go func(c net.Conn) {
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			var first [1]byte
			if _, rErr := io.ReadFull(c, first[:]); rErr != nil {
				_ = c.Close()
				return
			}
			_ = c.SetReadDeadline(time.Time{})
			wrapped := &peekConn{Conn: c, first: first[0], hasFirst: true}
			if first[0] == 0x16 {
				if !tlsLn.enqueue(wrapped) {
					_ = c.Close()
				}
			} else {
				if !httpLn.enqueue(wrapped) {
					_ = c.Close()
				}
			}
		}(conn)
	}
}

func (m *httpTLSMux) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	ln := m.baseLn
	red := m.redirectSrv
	m.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if red != nil {
		return red.Shutdown(ctx)
	}
	return nil
}
