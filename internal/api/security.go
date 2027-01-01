// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func (s *Server) registerSecurityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/security", s.handleSystemSecurityGet)
	mux.HandleFunc("PUT /api/v1/system/security", s.handleSystemSecurityPut)
	mux.HandleFunc("POST /api/v1/system/security/autoblock/entries", s.handleSecurityAutoBlockAdd)
	mux.HandleFunc("DELETE /api/v1/system/security/autoblock/entries", s.handleSecurityAutoBlockRemove)

	mux.HandleFunc("GET /api/v1/system/security/certificates", s.handleSecurityCertificatesList)
	mux.HandleFunc("POST /api/v1/system/security/certificates/import", s.handleSecurityCertificateImport)
	mux.HandleFunc("POST /api/v1/system/security/certificates/self-signed", s.handleSecurityCertificateSelfSigned)
	mux.HandleFunc("POST /api/v1/system/security/certificates/letsencrypt", s.handleSecurityCertificateLetsEncrypt)
	mux.HandleFunc("PUT /api/v1/system/security/certificates/bindings", s.handleSecurityCertificateBindingsPut)
	mux.HandleFunc("PUT /api/v1/system/security/certificates/{id}", s.handleSecurityCertificateEdit)
	mux.HandleFunc("POST /api/v1/system/security/certificates/{id}/renew", s.handleSecurityCertificateRenew)
	mux.HandleFunc("DELETE /api/v1/system/security/certificates/{id}", s.handleSecurityCertificateDelete)
	mux.HandleFunc("GET /api/v1/system/security/certificates/{id}/export", s.handleSecurityCertificateExport)
	mux.HandleFunc("POST /api/v1/system/security/certificates/{id}/export", s.handleSecurityCertificateExportPost)
}

func (s *Server) handleSystemSecurityGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	cfg := s.runtime.GetSecurityConfig()
	ifaces := collectInterfaceNames()
	writeJSON(w, http.StatusOK, map[string]any{
		"general":                cfg.General,
		"account":                cfg.Account,
		"firewall":               cfg.Firewall,
		"protection":             cfg.Protection,
		"advanced":               cfg.Advanced,
		"kernel_vulnerabilities": runtime.ReadKernelVulnerabilities(),
		"interfaces":             ifaces,
		"current_client_ip":      clientIPFromRequest(r),
		"builtin_services": []map[string]any{
			{"id": "web_ui", "name": "PUQ-NAS Web UI", "protocol": "tcp", "ports": "3035"},
			{"id": "ssh", "name": "SSH Terminal", "protocol": "tcp", "ports": "22"},
			{"id": "smb", "name": "SMB File Service", "protocol": "tcp", "ports": "445"},
			{"id": "nfs", "name": "NFS File Service", "protocol": "all", "ports": "2049,111,20048-20051"},
			{"id": "ftp", "name": "FTP / FTPS Service", "protocol": "tcp", "ports": "21,55536-55567"},
			{"id": "sftp", "name": "SFTP Service", "protocol": "tcp", "ports": "2222"},
			{"id": "snmp", "name": "SNMP Service", "protocol": "udp", "ports": "161"},
			{"id": "ntp", "name": "NTP Service", "protocol": "udp", "ports": "123"},
			{"id": "wsdd", "name": "WS-Discovery", "protocol": "all", "ports": "3702"},
		},
	})
}

func collectInterfaceNames() []string {
	var out []string
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if ifc.Name == "lo" {
				continue
			}
			out = append(out, ifc.Name)
		}
	}
	if len(out) == 0 {
		out = []string{"eth0"}
	}
	return out
}

func (s *Server) handleSystemSecurityPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, true); !ok {
		return
	}
	cur := s.runtime.GetSecurityConfig()
	var patch struct {
		General    *runtime.SecurityGeneralConfig  `json:"general"`
		Account    *runtime.SecurityAccountConfig  `json:"account"`
		Firewall   *runtime.FirewallConfig         `json:"firewall"`
		Protection *runtime.ProtectionConfig       `json:"protection"`
		Advanced   *runtime.AdvancedSecurityConfig `json:"advanced"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid security configuration payload")
		return
	}
	if patch.General != nil {
		cur.General = *patch.General
	}
	if patch.Account != nil {
		cur.Account = *patch.Account
	}
	if patch.Firewall != nil {
		cur.Firewall = *patch.Firewall
	}
	if patch.Protection != nil {
		cur.Protection = *patch.Protection
	}
	if patch.Advanced != nil {
		cur.Advanced = *patch.Advanced
	}

	updated, err := s.runtime.UpdateSecurityConfig(cur)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "security_updated"})
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleSecurityAutoBlockAdd(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		List        string `json:"list"`
		IP          string `json:"ip"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	updated, err := s.runtime.AddAutoBlockEntry(req.List, req.IP, req.Description)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated.Protection.AutoBlock)
}

func (s *Server) handleSecurityAutoBlockRemove(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	q := r.URL.Query()
	listType := q.Get("list")
	ip := q.Get("ip")
	clearAll := q.Get("all") == "1" || q.Get("all") == "true"
	if q.Get("self") == "1" || q.Get("self") == "true" {
		listType = "block"
		ip = clientIPFromRequest(r)
	}
	if listType == "" {
		listType = "block"
	}
	updated, err := s.runtime.RemoveAutoBlockEntry(listType, ip, clearAll)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated.Protection.AutoBlock)
}

func (s *Server) handleSecurityCertificatesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	resp, err := s.runtime.ListCertificates()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSecurityCertificateImport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	var req runtime.CertificateImportRequest
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			writeError(w, http.StatusBadRequest, "invalid multipart certificate upload")
			return
		}
		req.Mode = r.FormValue("mode")
		req.TargetID = r.FormValue("target_id")
		req.Description = r.FormValue("description")
		req.SetDefault = r.FormValue("set_default") == "true" || r.FormValue("set_default") == "1"
		readPart := func(name string) []byte {
			f, _, err := r.FormFile(name)
			if err != nil {
				return nil
			}
			defer func() { _ = f.Close() }()
			b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
			return b
		}
		req.KeyBytes = readPart("key")
		req.CertBytes = readPart("cert")
		req.ChainBytes = readPart("chain")
	} else {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON certificate payload")
			return
		}
	}

	certInfo, err := s.runtime.ImportCertificate(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, certInfo)
}

func (s *Server) handleSecurityCertificateSelfSigned(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Mode        string `json:"mode"`
		TargetID    string `json:"target_id"`
		Description string `json:"description"`
		SetDefault  bool   `json:"set_default"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	info, err := s.runtime.CreateSelfSignedCertificate(req.Mode, req.TargetID, req.Description, req.SetDefault)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSecurityCertificateLetsEncrypt(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req runtime.LetsEncryptRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	info, err := s.runtime.RequestLetsEncryptCertificate(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSecurityCertificateEdit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Description string `json:"description"`
		SetDefault  bool   `json:"set_default"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	info, err := s.runtime.EditCertificate(r.PathValue("id"), req.Description, req.SetDefault)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSecurityCertificateRenew(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	info, err := s.runtime.RenewCertificate(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSecurityCertificateDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if err := s.runtime.DeleteCertificate(r.PathValue("id")); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_updated"})
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleSecurityCertificateBindingsPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Bindings map[string]string `json:"bindings"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	updated, err := s.runtime.UpdateCertificateBindings(req.Bindings)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "certificate_bindings_updated"})
	writeJSON(w, http.StatusOK, map[string]any{"service_bindings": updated})
}

func (s *Server) handleSecurityCertificateExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	archive, filename, err := s.runtime.ExportCertificateTarGz(r.PathValue("id"), false)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) handleSecurityCertificateExportPost(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var req struct {
		ConfirmPassword   string `json:"confirm_password"`
		IncludePrivateKey bool   `json:"include_private_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if req.IncludePrivateKey {
		clientIP := clientIPFromRequest(r)
		if !s.runtime.CheckVerifyPasswordAllowed(username, clientIP) {
			writeError(w, http.StatusTooManyRequests, "too many failed password attempts; please wait before retrying")
			return
		}
		if !s.runtime.VerifyUserPassword(username, req.ConfirmPassword) {
			s.runtime.RecordFailedVerifyPassword(username, clientIP)
			writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "confirm_password")
			return
		}
		s.runtime.ClearFailedVerifyPassword(username, clientIP)
	}
	archive, filename, err := s.runtime.ExportCertificateTarGz(r.PathValue("id"), req.IncludePrivateKey)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func loadSecurityPublicSnapshot(snapPath string) runtime.SecurityPublicSnapshot {
	if snapPath == "" {
		snapPath = runtime.DefaultSecurityPublicSnap
	}
	raw, err := os.ReadFile(snapPath)
	if err != nil || len(raw) == 0 {
		return runtime.DefaultSecurityPublicSnapshot()
	}
	var snap runtime.SecurityPublicSnapshot
	if json.Unmarshal(raw, &snap) != nil {
		return runtime.DefaultSecurityPublicSnapshot()
	}
	if snap.IframePolicy == "" {
		snap.IframePolicy = "disallow"
	}
	if snap.TLSProfile == "" {
		snap.TLSProfile = "intermediate"
	}
	return snap
}

func resolveClientIPWithTrust(r *http.Request, trustedProxies []string) string {
	peerHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || peerHost == "" {
		peerHost = strings.TrimSpace(r.RemoteAddr)
	}
	isInternalUDS := peerHost == "" || peerHost == "@" || peerHost == "unix"
	if isInternalUDS {
		if xpuq := strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP")); xpuq != "" {
			return xpuq
		}
	}
	trustHeaders := isInternalUDS || peerHost == "127.0.0.1" || peerHost == "::1"
	if !trustHeaders && peerHost != "" {
		for _, p := range trustedProxies {
			if runtime.MatchIPOrCIDR(peerHost, p) {
				trustHeaders = true
				break
			}
		}
	}
	if trustHeaders {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if cand == "" {
					continue
				}
				if addr, err := netip.ParseAddr(cand); err == nil {
					isTrusted := cand == "127.0.0.1" || cand == "::1"
					if !isTrusted {
						for _, p := range trustedProxies {
							if runtime.MatchIPOrCIDR(cand, p) {
								isTrusted = true
								break
							}
						}
					}
					if !isTrusted || i == 0 {
						return addr.String()
					}
				}
			}
		}
		if xrip := strings.TrimSpace(r.Header.Get("X-Real-IP")); xrip != "" {
			if addr, err := netip.ParseAddr(xrip); err == nil {
				return addr.String()
			}
		}
	}
	return peerHost
}

// securityMiddleware enforces HTTP security headers (CSP, frame-ancestors/XFO, nosniff, Referrer-Policy),
// CSRF Origin/Referer verification on mutating /api/ requests, and optional gzip compression.
func securityMiddleware(snapFn func() runtime.SecurityPublicSnapshot, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := runtime.DefaultSecurityPublicSnapshot()
		if snapFn != nil {
			snap = snapFn()
		}

		h := w.Header()
		isAppRoute := r.URL.Path == "/app" || strings.HasPrefix(r.URL.Path, "/app/")

		// Embedded applications (/app/*) must never call host /api/* endpoints directly.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			ref := strings.TrimSpace(r.Header.Get("Referer"))
			if ref != "" {
				if refURL, err := url.Parse(ref); err == nil {
					if refURL.Path == "/app" || strings.HasPrefix(refURL.Path, "/app/") {
						writeError(w, http.StatusForbidden, "embedded applications cannot access host /api endpoints")
						return
					}
				}
			}
			secMode := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")))
			secSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
			secDest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
			if secMode != "" && secMode != "navigate" {
				if secSite != "" && secSite != "same-origin" {
					writeError(w, http.StatusForbidden, "cross-site API request blocked")
					return
				}
				isMediaOrDoc := secDest == "image" || secDest == "video" || secDest == "audio" || secDest == "font" || secDest == "document"
				if !isMediaOrDoc && ref == "" {
					hasValidOrigin := isSameOriginHeader(r.Header.Get("Origin"), r.Host)
					hasValidCSRF := hasValidSessionCSRF(r)
					hasUnauthUI := !hasSessionCookie(r) && r.Header.Get("X-PUQ-UI") == "1"
					if !hasValidOrigin && !hasValidCSRF && !hasUnauthUI {
						writeError(w, http.StatusForbidden, "embedded applications cannot access host /api endpoints")
						return
					}
				}
			}
		}

		h.Set("X-Content-Type-Options", "nosniff")
		if isAppRoute {
			h.Set("Referrer-Policy", "same-origin")
		} else {
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		}
		if isSecureRequest(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}

		frameAncestors := "'self'"
		if snap.IframePolicy == "allow_list" && len(snap.AllowedFrameWebsites) > 0 {
			var cleanOrigins []string
			for _, o := range snap.AllowedFrameWebsites {
				if u, err := url.Parse(strings.TrimSpace(o)); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
					cleanOrigins = append(cleanOrigins, u.Scheme+"://"+u.Host)
				}
			}
			if len(cleanOrigins) > 0 {
				frameAncestors = "'self' " + strings.Join(cleanOrigins, " ")
			} else {
				h.Set("X-Frame-Options", "SAMEORIGIN")
			}
		} else {
			h.Set("X-Frame-Options", "SAMEORIGIN")
		}

		isAppIconRoute := strings.HasPrefix(r.URL.Path, "/api/v1/apps/") && (strings.HasSuffix(r.URL.Path, "/icon") || strings.HasSuffix(r.URL.Path, "/tray-icon") || strings.Contains(r.URL.Path, "/tray-icon/") || strings.HasSuffix(r.URL.Path, "/screenshot"))
		if isAppIconRoute {
			iconCSP := "sandbox; default-src 'none'"
			if frameAncestors != "'self'" {
				iconCSP += "; frame-ancestors " + frameAncestors
			}
			h.Set("Content-Security-Policy", iconCSP)
		} else if snap.EnableCSPHeader {
			cspNonce := generateCSPNonce()
			r = r.WithContext(withCSPNonce(r.Context(), cspNonce))
			csp := fmt.Sprintf(
				"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; style-src-elem 'self' 'nonce-%s'; style-src-attr 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors %s",
				cspNonce,
				frameAncestors,
			)
			if isAppRoute {
				connectSrc := "'self' ws: wss:"
				if reqHost := strings.TrimSpace(r.Host); reqHost != "" {
					if parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/app/"), "/"); len(parts) > 0 && parts[0] != "" {
						appPrefix := "/app/" + parts[0] + "/"
						httpScheme := "http"
						wsScheme := "ws"
						if isSecureRequest(r) {
							httpScheme = "https"
							wsScheme = "wss"
						}
						connectSrc = fmt.Sprintf("%s://%s%s %s://%s%s", httpScheme, reqHost, appPrefix, wsScheme, reqHost, appPrefix)
					}
				}
				csp = fmt.Sprintf(
					"default-src 'self' data: blob:; script-src 'self'; style-src 'self' 'unsafe-inline'; style-src-elem 'self' 'nonce-%s'; style-src-attr 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src %s; media-src 'self' data: blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors %s",
					cspNonce,
					connectSrc,
					frameAncestors,
				)
			}
			h.Set("Content-Security-Policy", csp)
		} else if frameAncestors != "'self'" {
			h.Set("Content-Security-Policy", "frame-ancestors "+frameAncestors)
		}

		if snap.EnableCSRFProtection && (strings.HasPrefix(r.URL.Path, "/api/") || isAppRoute) && isMutatingMethod(r.Method) {
			if !checkCSRFOrigin(r) {
				writeError(w, http.StatusForbidden, "cross-site request blocked by CSRF policy")
				return
			}
			ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
			if ct == "text/plain" || ct == "application/x-www-form-urlencoded" {
				writeError(w, http.StatusForbidden, "form-encoded or text/plain mutating API request blocked by CSRF policy")
				return
			}
		}

		if snap.EnableHTTPCompression && shouldCompressResponse(r) {
			h.Add("Vary", "Accept-Encoding")
			gzw := &gzipResponseWriter{ResponseWriter: w}
			defer func() { _ = gzw.Close() }()
			next.ServeHTTP(gzw, r)
			return
		}

		next.ServeHTTP(w, r)
	})
}

type cspNonceKeyType struct{}

func generateCSPNonce() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return base64.RawStdEncoding.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	}
	return base64.RawStdEncoding.EncodeToString(raw[:])
}

func withCSPNonce(ctx context.Context, nonce string) context.Context {
	if ctx == nil || nonce == "" {
		return ctx
	}
	return context.WithValue(ctx, cspNonceKeyType{}, nonce)
}

func cspNonceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(cspNonceKeyType{}).(string)
	return v
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func hasSessionCookie(r *http.Request) bool {
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return true
	}
	if c, err := r.Cookie(appSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return true
	}
	return false
}

func deriveCSRFToken(sessionToken string) string {
	tok := strings.TrimSpace(sessionToken)
	if tok == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("puqnas-csrf-v1:" + tok))
	return hex.EncodeToString(sum[:16])
}

func isSameOriginHeader(rawOrigin, reqHost string) bool {
	origin := strings.TrimSpace(rawOrigin)
	reqHost = strings.ToLower(strings.TrimSpace(reqHost))
	if origin == "" || reqHost == "" || strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, reqHost)
}

func hasValidSessionCSRF(r *http.Request) bool {
	csrf := strings.TrimSpace(r.Header.Get("X-PUQ-CSRF"))
	if csrf == "" {
		return false
	}
	var sessionTok string
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		sessionTok = strings.TrimSpace(c.Value)
	} else if c, err := r.Cookie(appSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		sessionTok = strings.TrimSpace(c.Value)
	}
	if sessionTok == "" {
		return false
	}
	expected := deriveCSRFToken(sessionTok)
	return len(csrf) == len(expected) && subtle.ConstantTimeCompare([]byte(csrf), []byte(expected)) == 1
}

func checkCSRFOrigin(r *http.Request) bool {
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	if reqHost == "" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return isSameOriginHeader(origin, reqHost)
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" {
			return false
		}
		return strings.EqualFold(u.Host, reqHost)
	}
	if !hasSessionCookie(r) {
		return true
	}
	if secSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); secSite != "" && !strings.EqualFold(secSite, "same-origin") {
		return false
	}
	return hasValidSessionCSRF(r)
}

func shouldCompressResponse(r *http.Request) bool {
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		return false
	}
	p := r.URL.Path
	if p == "/api/v1/events" ||
		strings.Contains(p, "/logs/stream") ||
		strings.HasSuffix(p, "/export") ||
		strings.HasSuffix(p, "/download") {
		return false
	}
	return true
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	skip        bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	if code == http.StatusNoContent || code == http.StatusNotModified || g.ResponseWriter.Header().Get("Content-Encoding") != "" {
		g.skip = true
		g.ResponseWriter.WriteHeader(code)
		return
	}
	ct := strings.ToLower(g.ResponseWriter.Header().Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") || strings.Contains(ct, "application/gzip") {
		g.skip = true
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.ResponseWriter.Header().Del("Content-Length")
	g.ResponseWriter.Header().Set("Content-Encoding", "gzip")
	g.gz = gzip.NewWriter(g.ResponseWriter)
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.skip || g.gz == nil {
		return g.ResponseWriter.Write(p)
	}
	return g.gz.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := g.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijacker not supported")
}

func (g *gzipResponseWriter) Close() error {
	if g.gz != nil {
		return g.gz.Close()
	}
	return nil
}

// DynamicTLSProvider serves hot-reloaded certificates and TLS cipher profiles without restarting the gateway.
type DynamicTLSProvider struct {
	mu           sync.Mutex
	md0CertPath  string
	md0KeyPath   string
	runCertPath  string
	runKeyPath   string
	snapPath     string
	cachedCert   *tls.Certificate
	cachedPath   string
	cachedMtime  time.Time
	fallbackCert *tls.Certificate
}

// NewDynamicTLSProvider creates a DynamicTLSProvider watching runtime and md0 TLS certificate paths.
func NewDynamicTLSProvider(md0Cert, md0Key, runCert, runKey, snapPath string) *DynamicTLSProvider {
	return &DynamicTLSProvider{
		md0CertPath: md0Cert,
		md0KeyPath:  md0Key,
		runCertPath: runCert,
		runKeyPath:  runKey,
		snapPath:    snapPath,
	}
}

// TLSConfig returns a *tls.Config using GetConfigForClient so certificate and cipher profile changes apply immediately.
func (p *DynamicTLSProvider) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
			cert, err := p.loadCertificate()
			if err != nil {
				return nil, err
			}
			snap := loadSecurityPublicSnapshot(p.snapPath)
			cfg := &tls.Config{
				Certificates: []tls.Certificate{*cert},
				NextProtos:   []string{"h2", "http/1.1"},
			}
			applyTLSProfile(cfg, snap.TLSProfile, snap.CustomCiphers)
			return cfg, nil
		},
	}
}

func (p *DynamicTLSProvider) loadCertificate() (*tls.Certificate, error) {
	candidates := [][2]string{
		{p.runCertPath, p.runKeyPath},
		{p.md0CertPath, p.md0KeyPath},
	}
	for _, pair := range candidates {
		if pair[0] == "" || pair[1] == "" {
			continue
		}
		infoC, errC := os.Stat(pair[0])
		infoK, errK := os.Stat(pair[1])
		if errC != nil || errK != nil {
			continue
		}
		mtime := infoC.ModTime()
		if infoK.ModTime().After(mtime) {
			mtime = infoK.ModTime()
		}
		p.mu.Lock()
		if p.cachedCert != nil && p.cachedPath == pair[0] && !mtime.After(p.cachedMtime) {
			cert := p.cachedCert
			p.mu.Unlock()
			return cert, nil
		}
		p.mu.Unlock()

		loaded, err := tls.LoadX509KeyPair(pair[0], pair[1])
		if err == nil {
			p.mu.Lock()
			p.cachedCert = &loaded
			p.cachedPath = pair[0]
			p.cachedMtime = mtime
			p.mu.Unlock()
			return &loaded, nil
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fallbackCert != nil {
		return p.fallbackCert, nil
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "puq-nas"
	}
	certPEM, keyPEM, err := installer.GenerateSelfSignedTLS(hostname)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	p.fallbackCert = &pair
	return p.fallbackCert, nil
}

func applyTLSProfile(cfg *tls.Config, profile string, customCiphers []string) {
	switch profile {
	case "modern":
		cfg.MinVersion = tls.VersionTLS13
	case "old":
		cfg.MinVersion = tls.VersionTLS12
		cfg.CipherSuites = []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
			tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
			tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		}
	case "custom":
		cfg.MinVersion = tls.VersionTLS12
		var suites []uint16
		byName := make(map[string]uint16)
		for _, cs := range tls.CipherSuites() {
			byName[cs.Name] = cs.ID
		}
		for _, name := range customCiphers {
			if id, ok := byName[strings.TrimSpace(name)]; ok {
				suites = append(suites, id)
			}
		}
		if len(suites) > 0 {
			cfg.CipherSuites = suites
		}
	default: // "intermediate"
		cfg.MinVersion = tls.VersionTLS12
		cfg.CipherSuites = []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		}
	}
}

// Keep unused system import clean if referenced across security helpers.
var _ = system.CollectSystemInfo
