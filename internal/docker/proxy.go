// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	AccessNone      = "none"
	AccessReadOnly  = "readonly"
	AccessUserScope = "user_scope"
	AccessRaw       = "raw"
)

var dockerAPIVersionPrefixRe = regexp.MustCompile(`^/v[0-9]+\.[0-9]+`)

// MountAllowFunc validates whether a host bind-mount path is permitted for user-scope containers.
type MountAllowFunc func(hostPath string) bool

// SocketProxy exposes a filtered Docker Engine API Unix socket for an application.
type SocketProxy struct {
	level        string
	upstreamSock string
	listenSock   string
	allowMount   MountAllowFunc
	upstreamHTTP *http.Client
	revProxy     *httputil.ReverseProxy
	srv          *http.Server
	ln           net.Listener
}

// NewSocketProxy creates a SocketProxy enforcing level ("readonly" | "user_scope" | "raw").
func NewSocketProxy(level, upstreamSock, listenSock string, allowMount MountAllowFunc) (*SocketProxy, error) {
	switch level {
	case AccessReadOnly, AccessUserScope, AccessRaw:
	default:
		return nil, fmt.Errorf("unsupported docker proxy access level %q", level)
	}
	if upstreamSock == "" {
		upstreamSock = DefaultDockerSocket
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", upstreamSock)
		},
	}
	p := &SocketProxy{
		level:        level,
		upstreamSock: upstreamSock,
		listenSock:   listenSock,
		allowMount:   allowMount,
		upstreamHTTP: &http.Client{Timeout: 10 * time.Second, Transport: tr},
		revProxy: &httputil.ReverseProxy{
			Transport:     tr,
			FlushInterval: -1,
			Director: func(req *http.Request) {
				req.URL.Scheme = "http"
				req.URL.Host = "unix"
			},
		},
	}
	return p, nil
}

// Handler returns the HTTP handler enforcing the configured proxy level.
func (p *SocketProxy) Handler() http.Handler {
	return http.HandlerFunc(p.serveHTTP)
}

// Start binds listenSock and serves filtered Docker API requests.
func (p *SocketProxy) Start() error {
	if p.listenSock == "" {
		return fmt.Errorf("listenSock is required")
	}
	if err := os.MkdirAll(filepath.Dir(p.listenSock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(p.listenSock)
	ln, err := net.Listen("unix", p.listenSock)
	if err != nil {
		return err
	}
	_ = os.Chmod(p.listenSock, 0o660)
	p.ln = ln
	p.srv = &http.Server{
		Handler:           p.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return nil
}

// Stop shuts down the proxy server and removes listenSock.
func (p *SocketProxy) Stop(ctx context.Context) error {
	var err error
	if p.srv != nil {
		err = p.srv.Shutdown(ctx)
	} else if p.ln != nil {
		err = p.ln.Close()
	}
	if p.listenSock != "" {
		_ = os.Remove(p.listenSock)
	}
	return err
}

func (p *SocketProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if p.level == AccessRaw {
		p.revProxy.ServeHTTP(w, r)
		return
	}

	normPath := stripDockerAPIVersion(r.URL.Path)

	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if !isAllowedReadPath(normPath) {
			writeProxyError(w, http.StatusForbidden, "docker read endpoint blocked by proxy policy")
			return
		}
		// Redact Config.Env on app-scoped container inspect in readonly/user_scope.
		if cid, ok := extractContainerID(normPath, "/json"); ok {
			p.serveRedactedInspect(w, r, cid)
			return
		}
		p.revProxy.ServeHTTP(w, r)
		return
	}

	if p.level == AccessReadOnly {
		writeProxyError(w, http.StatusForbidden, "docker proxy is read-only")
		return
	}

	// AccessUserScope mutations
	if r.Method == http.MethodPost && normPath == "/containers/create" {
		p.handleUserScopeContainerCreate(w, r)
		return
	}

	if cid, ok := extractContainerMutateID(normPath); ok {
		scope, err := p.fetchContainerScope(r.Context(), cid)
		if err != nil {
			writeProxyError(w, http.StatusForbidden, "cannot verify target container scope")
			return
		}
		if scope != "user" {
			writeProxyError(w, http.StatusForbidden, "access to non-user container is forbidden")
			return
		}
		p.revProxy.ServeHTTP(w, r)
		return
	}

	if netID, ok := extractNetworkID(normPath); ok {
		if strings.HasPrefix(netID, "puqapp-") {
			writeProxyError(w, http.StatusForbidden, "access to puqapp network is forbidden")
			return
		}
		if r.Method == http.MethodDelete || strings.Contains(normPath, "/connect") || strings.Contains(normPath, "/disconnect") {
			scope, err := p.fetchNetworkScope(r.Context(), netID)
			if err != nil || scope != "user" {
				writeProxyError(w, http.StatusForbidden, "access to non-user network is forbidden")
				return
			}
		}
		p.revProxy.ServeHTTP(w, r)
		return
	}

	if r.Method == http.MethodPost && normPath == "/networks/create" {
		p.handleUserScopeNetworkCreate(w, r)
		return
	}

	writeProxyError(w, http.StatusForbidden, "docker endpoint blocked by user_scope proxy policy")
}

func (p *SocketProxy) serveRedactedInspect(w http.ResponseWriter, r *http.Request, cid string) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://unix/containers/"+cid+"/json", nil)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, err.Error())
		return
	}
	res, err := p.upstreamHTTP.Do(req)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, err.Error())
		return
	}
	if res.StatusCode == http.StatusOK {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil {
			if cfg, ok := obj["Config"].(map[string]any); ok {
				if labels, ok := cfg["Labels"].(map[string]any); ok && labels["puqnas.scope"] == "app" {
					delete(cfg, "Env")
					if redacted, err := json.Marshal(obj); err == nil {
						raw = redacted
					}
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(raw)
}

func (p *SocketProxy) handleUserScopeContainerCreate(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	if hc, ok := payload["HostConfig"].(map[string]any); ok {
		if priv, _ := hc["Privileged"].(bool); priv {
			writeProxyError(w, http.StatusForbidden, "privileged containers are forbidden in user_scope")
			return
		}
		for _, modeField := range []string{"PidMode", "NetworkMode", "IpcMode"} {
			if val, _ := hc[modeField].(string); strings.EqualFold(strings.TrimSpace(val), "host") {
				writeProxyError(w, http.StatusForbidden, modeField+"=host is forbidden in user_scope")
				return
			}
		}
		if nm, _ := hc["NetworkMode"].(string); strings.HasPrefix(strings.TrimSpace(nm), "puqapp-") {
			writeProxyError(w, http.StatusForbidden, "attaching to puqapp networks is forbidden")
			return
		}
		if binds, ok := hc["Binds"].([]any); ok {
			for _, b := range binds {
				bs, _ := b.(string)
				hostPath := strings.SplitN(bs, ":", 2)[0]
				if !p.isAllowedBind(hostPath) {
					writeProxyError(w, http.StatusForbidden, "host bind path is outside user_scope allowlist")
					return
				}
			}
		}
		if mounts, ok := hc["Mounts"].([]any); ok {
			for _, m := range mounts {
				mm, _ := m.(map[string]any)
				if strings.EqualFold(fmt.Sprint(mm["Type"]), "bind") {
					if !p.isAllowedBind(fmt.Sprint(mm["Source"])) {
						writeProxyError(w, http.StatusForbidden, "bind mount source is outside user_scope allowlist")
						return
					}
				}
			}
		}
	}

	labels, _ := payload["Labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
	}
	labels["puqnas.scope"] = "user"
	payload["Labels"] = labels

	rewritten, err := json.Marshal(payload)
	if err != nil {
		writeProxyError(w, http.StatusInternalServerError, err.Error())
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(rewritten))
	r.ContentLength = int64(len(rewritten))
	r.Header.Set("Content-Length", fmt.Sprintf("%d", len(rewritten)))
	p.revProxy.ServeHTTP(w, r)
}

func (p *SocketProxy) handleUserScopeNetworkCreate(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	name, _ := payload["Name"].(string)
	if strings.HasPrefix(name, "puqapp-") {
		writeProxyError(w, http.StatusForbidden, "puqapp- network prefix is reserved")
		return
	}
	labels, _ := payload["Labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
	}
	labels["puqnas.scope"] = "user"
	payload["Labels"] = labels
	rewritten, _ := json.Marshal(payload)
	r.Body = io.NopCloser(bytes.NewReader(rewritten))
	r.ContentLength = int64(len(rewritten))
	r.Header.Set("Content-Length", fmt.Sprintf("%d", len(rewritten)))
	p.revProxy.ServeHTTP(w, r)
}

func (p *SocketProxy) isAllowedBind(hostPath string) bool {
	if p.allowMount == nil {
		return false
	}
	cleaned := filepath.Clean(strings.TrimSpace(hostPath))
	if !filepath.IsAbs(cleaned) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		cleaned = resolved
	}
	return p.allowMount(cleaned)
}

func (p *SocketProxy) fetchContainerScope(ctx context.Context, cid string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/containers/"+cid+"/json", nil)
	if err != nil {
		return "", err
	}
	res, err := p.upstreamHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("inspect %d", res.StatusCode)
	}
	var obj struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&obj); err != nil {
		return "", err
	}
	return obj.Config.Labels["puqnas.scope"], nil
}

func (p *SocketProxy) fetchNetworkScope(ctx context.Context, nid string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/networks/"+nid, nil)
	if err != nil {
		return "", err
	}
	res, err := p.upstreamHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("network %d", res.StatusCode)
	}
	var obj struct {
		Labels map[string]string `json:"Labels"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&obj); err != nil {
		return "", err
	}
	return obj.Labels["puqnas.scope"], nil
}

func stripDockerAPIVersion(path string) string {
	return dockerAPIVersionPrefixRe.ReplaceAllString(path, "")
}

func isAllowedReadPath(p string) bool {
	if p == "/_ping" || p == "/version" || p == "/info" || p == "/events" ||
		p == "/containers/json" || p == "/images/json" || p == "/networks" || p == "/volumes" {
		return true
	}
	if _, ok := extractContainerID(p, "/json"); ok {
		return true
	}
	if _, ok := extractContainerID(p, "/stats"); ok {
		return true
	}
	if _, ok := extractContainerID(p, "/logs"); ok {
		return true
	}
	return false
}

func extractContainerID(p, suffix string) (string, bool) {
	if !strings.HasPrefix(p, "/containers/") || !strings.HasSuffix(p, suffix) {
		return "", false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), suffix)
	if mid == "" || strings.Contains(mid, "/") {
		return "", false
	}
	return mid, true
}

func extractContainerMutateID(p string) (string, bool) {
	if !strings.HasPrefix(p, "/containers/") {
		return "", false
	}
	rest := strings.TrimPrefix(p, "/containers/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 && parts[0] != "" && parts[0] != "create" && parts[0] != "prune" {
		return parts[0], true
	}
	if len(parts) == 2 && parts[0] != "" {
		switch parts[1] {
		case "start", "stop", "restart", "kill", "pause", "unpause", "exec", "rename", "wait":
			return parts[0], true
		}
	}
	return "", false
}

func extractNetworkID(p string) (string, bool) {
	if !strings.HasPrefix(p, "/networks/") {
		return "", false
	}
	rest := strings.TrimPrefix(p, "/networks/")
	parts := strings.Split(rest, "/")
	if len(parts) >= 1 && parts[0] != "" && parts[0] != "create" && parts[0] != "prune" {
		return parts[0], true
	}
	return "", false
}

func writeProxyError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}
