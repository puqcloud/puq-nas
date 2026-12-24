// SPDX-License-Identifier: GPL-3.0-or-later

package svc

import (
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
)

var (
	jsonSecretPattern = regexp.MustCompile(`(?i)("?(?:passphrase|password|master_key|token|secret|authorization|puqnas_session)"?\s*:\s*")([^"]*)(")`)
	kvSecretPattern   = regexp.MustCompile(`(?i)\b(passphrase|password|master_key|token|secret|puqnas_session)(\s*=\s*)([^\s,;]+)`)
	authHeaderPattern = regexp.MustCompile(`(?i)\b(authorization\s*:\s*)(?:bearer\s+)?([^\s,;]+)`)
)

// NewLogger constructs a structured JSON slog.Logger tagged with serviceName.
func NewLogger(serviceName string, w io.Writer) *slog.Logger {
	if w == nil {
		w = os.Stdout
	}
	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	return slog.New(handler).With("service", serviceName)
}

// Redact masks secret values for known sensitive keys in log lines.
func Redact(s string) string {
	if s == "" || !strings.ContainsAny(s, ":=") {
		return s
	}
	low := strings.ToLower(s)
	if !strings.Contains(low, "pass") &&
		!strings.Contains(low, "token") &&
		!strings.Contains(low, "secret") &&
		!strings.Contains(low, "authorization") &&
		!strings.Contains(low, "master_key") &&
		!strings.Contains(low, "puqnas_session") {
		return s
	}
	out := jsonSecretPattern.ReplaceAllString(s, "${1}[REDACTED]${3}")
	out = kvSecretPattern.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = authHeaderPattern.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}
