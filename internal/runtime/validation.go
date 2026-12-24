// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FieldValidationError represents a field-level input validation error mapped to HTTP 400.
type FieldValidationError struct {
	Field   string
	Message string
}

func (e *FieldValidationError) Error() string {
	return e.Message
}

// ErrorField returns the offending request field name for structured API error responses.
func (e *FieldValidationError) ErrorField() string {
	return e.Field
}

// ContainsControlChars reports whether s contains ASCII control characters (\x00-\x1F or \x7F).
// Unicode characters (>= 0x80) are permitted.
func ContainsControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7F {
			return true
		}
	}
	return false
}

// ValidateSingleLineField rejects control characters before trimming whitespace and enforces maxRunes.
func ValidateSingleLineField(field, raw string, maxRunes int) (string, error) {
	if ContainsControlChars(raw) {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s must not contain control characters, tabs, or newlines", field),
		}
	}
	trimmed := strings.TrimSpace(raw)
	if maxRunes > 0 && utf8.RuneCountInString(trimmed) > maxRunes {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s must be %d characters or fewer", field, maxRunes),
		}
	}
	return trimmed, nil
}

// stripControlChars sanitizes persisted invalid control characters during legacy vault migration.
func stripControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7F {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// ValidateHostOrIP validates a hostname (ASCII or IDN) or IPv4/IPv6 address, optionally with :port.
func ValidateHostOrIP(field, raw string, maxLen int, allowPort bool) (string, error) {
	trimmed, err := ValidateSingleLineField(field, raw, maxLen)
	if err != nil {
		return "", err
	}
	if trimmed == "" {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s is required", field),
		}
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s must not contain whitespace", field),
		}
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s must not start with '-'", field),
		}
	}

	hostPart := trimmed
	if allowPort {
		if h, p, splitErr := net.SplitHostPort(trimmed); splitErr == nil {
			portNum, convErr := strconv.Atoi(p)
			if convErr != nil || portNum < 1 || portNum > 65535 {
				return "", &FieldValidationError{
					Field:   field,
					Message: fmt.Sprintf("%s has an invalid port %q", field, p),
				}
			}
			hostPart = h
		}
	}

	bare := strings.Trim(hostPart, "[]")
	if ip := net.ParseIP(bare); ip != nil {
		return trimmed, nil
	}
	if strings.HasPrefix(hostPart, "[") || strings.Contains(hostPart, ":") {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s is not a valid IP address or hostname", field),
		}
	}

	if len(hostPart) > 253 || strings.HasSuffix(hostPart, ".") {
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s is not a valid hostname", field),
		}
	}
	labels := strings.Split(hostPart, ".")
	allNumericLabels := len(labels) == 4
	for _, lbl := range labels {
		if lbl == "" || utf8.RuneCountInString(lbl) > 63 {
			return "", &FieldValidationError{
				Field:   field,
				Message: fmt.Sprintf("%s contains an invalid hostname label", field),
			}
		}
		if strings.HasPrefix(lbl, "-") || strings.HasSuffix(lbl, "-") {
			return "", &FieldValidationError{
				Field:   field,
				Message: fmt.Sprintf("%s hostname label must not start or end with '-'", field),
			}
		}
		for _, r := range lbl {
			if r < '0' || r > '9' {
				allNumericLabels = false
			}
			isASCIIAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
			isIDN := r >= 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r))
			if !isASCIIAlphaNum && !isIDN {
				return "", &FieldValidationError{
					Field:   field,
					Message: fmt.Sprintf("%s contains invalid hostname character %q", field, r),
				}
			}
		}
	}
	if allNumericLabels {
		// 4 all-digit labels that failed net.ParseIP (e.g. 999.999.999.999).
		return "", &FieldValidationError{
			Field:   field,
			Message: fmt.Sprintf("%s is not a valid IPv4 address", field),
		}
	}
	return trimmed, nil
}
