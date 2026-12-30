// SPDX-License-Identifier: GPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestWriteErrorIncludesRequestIDAndCode(t *testing.T) {
	h := svc.RequestIDMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, http.StatusConflict, "STORAGE_OFFLINE", "target NFS datastore is offline")
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/test", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", rec.Code)
	}
	var env ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Code != "STORAGE_OFFLINE" || env.RequestID == "" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}
