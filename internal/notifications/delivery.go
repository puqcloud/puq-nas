// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// SendEmail delivers a notification email over SMTP (none, STARTTLS, or implicit SSL/TLS).
func SendEmail(cfg EmailSettings, recipients []string, subject, body string) error {
	if strings.TrimSpace(cfg.SMTPServer) == "" {
		return errors.New("SMTP server is not configured")
	}
	if strings.TrimSpace(cfg.SenderEmail) == "" {
		return errors.New("sender email is not configured")
	}
	if len(recipients) == 0 {
		return errors.New("at least one recipient email is required")
	}
	port := cfg.SMTPPort
	if port <= 0 {
		port = 587
	}
	addr := net.JoinHostPort(strings.TrimSpace(cfg.SMTPServer), fmt.Sprintf("%d", port))

	var conn net.Conn
	var err error
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	if cfg.Encryption == "ssl_tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
			ServerName: strings.TrimSpace(cfg.SMTPServer),
			MinVersion: tls.VersionTLS12,
		})
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connect SMTP %s: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(35 * time.Second))

	client, err := smtp.NewClient(conn, strings.TrimSpace(cfg.SMTPServer))
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("SMTP handshake: %w", err)
	}
	defer func() { _ = client.Close() }()

	if cfg.Encryption == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server does not support STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{
			ServerName: strings.TrimSpace(cfg.SMTPServer),
			MinVersion: tls.VersionTLS12,
		}); err != nil {
			return fmt.Errorf("SMTP STARTTLS: %w", err)
		}
	}

	if cfg.AuthEnabled && strings.TrimSpace(cfg.Username) != "" {
		auth := smtp.PlainAuth("", strings.TrimSpace(cfg.Username), cfg.Password, strings.TrimSpace(cfg.SMTPServer))
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP auth: %w", err)
		}
	}

	fromList := ExtractEnvelopeEmails(sanitizeHeader(cfg.SenderEmail))
	from := sanitizeHeader(cfg.SenderEmail)
	if len(fromList) > 0 {
		from = fromList[0]
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	cleanRcpts := make([]string, 0, len(recipients))
	for _, r := range recipients {
		for _, addrOne := range ExtractEnvelopeEmails(sanitizeHeader(r)) {
			if addrOne == "" {
				continue
			}
			if err := client.Rcpt(addrOne); err != nil {
				return fmt.Errorf("SMTP RCPT TO %s: %w", addrOne, err)
			}
			cleanRcpts = append(cleanRcpts, addrOne)
		}
	}

	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}

	senderLabel := sanitizeHeader(cfg.SenderName)
	if senderLabel == "" {
		senderLabel = "PUQ-NAS"
	}
	fullSubject := sanitizeHeader(subject)
	if prefix := sanitizeHeader(cfg.SubjectPrefix); prefix != "" && !strings.HasPrefix(fullSubject, prefix) {
		fullSubject = prefix + " " + fullSubject
	}

	msg := fmt.Sprintf("From: %s <%s>\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nDate: %s\r\n\r\n%s\r\n",
		senderLabel,
		from,
		strings.Join(cleanRcpts, ", "),
		fullSubject,
		time.Now().UTC().Format(time.RFC1123Z),
		body,
	)
	if _, err := io.WriteString(wc, msg); err != nil {
		_ = wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("SMTP commit: %w", err)
	}
	return client.Quit()
}

func sanitizeHeader(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return strings.TrimSpace(v)
}

// ErrWebhookURLBlocked indicates that a webhook URL targets a disallowed scheme or private/loopback/link-local address.
var ErrWebhookURLBlocked = errors.New("webhook URL blocked by SSRF policy")

// allowLoopbackWebhookForTest is used only by internal unit tests using httptest.NewServer.
var allowLoopbackWebhookForTest atomic.Bool

// SetAllowLoopbackWebhookForTest toggles loopback SSRF relaxation strictly for unit tests.
func SetAllowLoopbackWebhookForTest(allow bool) {
	allowLoopbackWebhookForTest.Store(allow)
}

func isBlockedWebhookIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
		if ip4[0] == 0 {
			return true
		}
		// Alibaba/AWS/cloud metadata endpoints outside standard link-local
		if ip4[0] == 100 && ip4[1] == 100 && ip4[2] == 100 && ip4[3] == 200 {
			return true
		}
		// RFC 6598 CGNAT
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 && !allowLoopbackWebhookForTest.Load() {
			return true
		}
	}
	if ip.IsLoopback() {
		return !allowLoopbackWebhookForTest.Load()
	}
	if ip.IsPrivate() && !allowLoopbackWebhookForTest.Load() {
		return true
	}
	return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

// ValidateWebhookURL checks that rawURL is an http/https URL not targeting loopback, private, metadata, or link-local addresses.
func ValidateWebhookURL(rawURL string) error {
	if containsControlChars(rawURL) {
		return fmt.Errorf("%w: URL must not contain control characters", ErrWebhookURLBlocked)
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return errors.New("webhook URL is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid URL: %v", ErrWebhookURLBlocked, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: scheme %q is not allowed", ErrWebhookURLBlocked, u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return fmt.Errorf("%w: missing hostname", ErrWebhookURLBlocked)
	}
	if !allowLoopbackWebhookForTest.Load() && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return fmt.Errorf("%w: loopback host %q is not allowed", ErrWebhookURLBlocked, host)
	}
	if host == "metadata.google.internal" {
		return fmt.Errorf("%w: metadata host %q is not allowed", ErrWebhookURLBlocked, host)
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedWebhookIP(ip) {
		return fmt.Errorf("%w: target IP %s is loopback or link-local", ErrWebhookURLBlocked, ip.String())
	}
	return nil
}

// SendWebhook dispatches a notification event to a configured HTTP/HTTPS webhook endpoint.
func SendWebhook(wh WebhookConfig, hostname string, item Notification, levelLabel string) (int, error) {
	if err := ValidateWebhookURL(wh.URL); err != nil {
		return 0, err
	}
	if hostname == "" {
		hostname, _ = os.Hostname()
		if hostname == "" {
			hostname = "puq-nas"
		}
	}

	var payloadBytes []byte
	if strings.TrimSpace(wh.PayloadTemplate) != "" {
		rendered := wh.PayloadTemplate
		repl := map[string]string{
			"{{subject}}":   jsonEscapeContent(item.Title),
			"{{message}}":   jsonEscapeContent(item.Message),
			"{{severity}}":  jsonEscapeContent(levelLabel),
			"{{category}}":  jsonEscapeContent(item.Category),
			"{{hostname}}":  jsonEscapeContent(hostname),
			"{{timestamp}}": jsonEscapeContent(item.CreatedAt),
		}
		for k, v := range repl {
			rendered = strings.ReplaceAll(rendered, k, v)
		}
		payloadBytes = []byte(rendered)
	} else {
		bodyObj := map[string]any{
			"source":    "PUQ-NAS",
			"hostname":  hostname,
			"id":        item.ID,
			"category":  item.Category,
			"event_key": item.EventKey,
			"severity":  levelLabel,
			"subject":   item.Title,
			"message":   item.Message,
			"details":   item.Details,
			"timestamp": item.CreatedAt,
			"text":      fmt.Sprintf("[%s] %s (%s): %s", strings.ToUpper(levelLabel), item.Title, hostname, item.Message),
		}
		payloadBytes, _ = json.Marshal(bodyObj)
	}

	method := strings.ToUpper(strings.TrimSpace(wh.Method))
	if method == "" {
		method = http.MethodPost
	}
	req, err := http.NewRequest(method, strings.TrimSpace(wh.URL), bytes.NewReader(payloadBytes))
	if err != nil {
		return 0, err
	}
	ct := strings.TrimSpace(wh.ContentType)
	if ct == "" {
		ct = "application/json"
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("User-Agent", "PUQ-NAS-Notification/1.0")
	for k, v := range wh.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if wh.Secret != "" {
		mac := hmac.New(sha256.New, []byte(wh.Secret))
		mac.Write(payloadBytes)
		req.Header.Set("X-PUQ-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	dialer := &net.Dialer{Timeout: 8 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid target address %q", ErrWebhookURLBlocked, addr)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var allowed net.IP
			for _, ipAddr := range ips {
				if isBlockedWebhookIP(ipAddr.IP) {
					return nil, fmt.Errorf("%w: resolved IP %s is loopback or link-local", ErrWebhookURLBlocked, ipAddr.IP.String())
				}
				if allowed == nil {
					allowed = ipAddr.IP
				}
			}
			if allowed == nil {
				return nil, fmt.Errorf("%w: no valid IP resolved for %q", ErrWebhookURLBlocked, host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(allowed.String(), port))
		},
	}
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return ValidateWebhookURL(req.URL.String())
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func jsonEscapeContent(s string) string {
	b, _ := json.Marshal(s)
	if len(b) >= 2 {
		return string(b[1 : len(b)-1])
	}
	return s
}

func (s *Store) dispatchExternal(item Notification, levelLabel string) {
	s.mu.Lock()
	var cfg NotificationSettings
	if s.settings != nil {
		cfg = *s.settings
	} else {
		cfg = DefaultNotificationSettings()
	}
	s.mu.Unlock()

	rulesByID := make(map[string]NotificationRule, len(cfg.Rules))
	for _, r := range cfg.Rules {
		rulesByID[r.ID] = r
	}

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "puq-nas"
	}

	skipEmail := item.Metadata != nil && item.Metadata["notify_email"] == "false"
	forceEmail := item.Metadata != nil && item.Metadata["notify_email"] == "true"
	if !skipEmail && cfg.Email.SenderEnabled && strings.TrimSpace(cfg.Email.SMTPServer) != "" {
		var rcpts []string
		seen := map[string]bool{}
		addRcpt := func(addr string) {
			addr = strings.TrimSpace(addr)
			if addr == "" || !strings.Contains(addr, "@") || seen[strings.ToLower(addr)] {
				return
			}
			seen[strings.ToLower(addr)] = true
			rcpts = append(rcpts, addr)
		}
		ruleMatched := false
		for _, prof := range cfg.Email.Recipients {
			if !prof.Enabled || strings.TrimSpace(prof.Email) == "" {
				continue
			}
			if forceEmail {
				addRcpt(prof.Email)
				ruleMatched = true
				continue
			}
			if rule, ok := rulesByID[prof.RuleID]; ok && ruleMatchesEvent(rule, item.EventKey, levelLabel) {
				addRcpt(prof.Email)
				ruleMatched = true
			}
		}
		if item.Metadata != nil {
			if extra := strings.TrimSpace(item.Metadata["extra_emails"]); extra != "" && (forceEmail || ruleMatched) {
				for _, part := range strings.Split(extra, ",") {
					addRcpt(part)
				}
			}
		}
		if len(rcpts) > 0 {
			body := fmt.Sprintf("Event: %s\nCategory: %s\nLevel: %s\nTime: %s\n\n%s\n",
				item.Title, item.Category, strings.ToUpper(levelLabel), item.CreatedAt, item.Message)
			if item.Details != "" {
				body += "\nDetails:\n" + item.Details + "\n"
			}
			_ = SendEmail(cfg.Email, rcpts, item.Title, body)
		}
	}

	for _, wh := range cfg.Webhooks {
		if !wh.Enabled {
			continue
		}
		if rule, ok := rulesByID[wh.RuleID]; ok && ruleMatchesEvent(rule, item.EventKey, levelLabel) {
			_, _ = SendWebhook(wh, hostname, item, levelLabel)
		}
	}
}
