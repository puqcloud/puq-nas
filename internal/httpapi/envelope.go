// SPDX-License-Identifier: GPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// ErrorEnvelope is the uniform JSON error response returned by HTTP API handlers.
type ErrorEnvelope struct {
	Error     string `json:"error"`
	Code      string `json:"code,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// WriteJSON encodes v as JSON with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes a structured JSON error envelope including request_id when present.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	var reqID string
	if r != nil {
		reqID = svc.RequestIDFromContext(r.Context())
	}
	WriteJSON(w, status, ErrorEnvelope{
		Error:     msg,
		Code:      code,
		RequestID: reqID,
	})
}
