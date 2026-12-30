// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestRemoteManagerUDSClient(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "system.sock")
	ln, err := svc.ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	files := map[string][]byte{
		"pools.json": []byte(`{"pools":[]}`),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/v1/vault/key", func(w http.ResponseWriter, _ *http.Request) {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"locked": false, "master_key": "remote-secret-key"})
	})
	mux.HandleFunc("GET /internal/v1/session/validate", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Session-Token") != "tok-ok" {
			svc.WriteJSON(w, http.StatusOK, map[string]any{"authenticated": false})
			return
		}
		svc.WriteJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": "admin", "must_change_password": false})
	})
	mux.HandleFunc("POST /internal/v1/auth/verify-password", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		svc.WriteJSON(w, http.StatusOK, map[string]any{"valid": req.Username == "admin" && req.Password == "good-pass"})
	})
	mux.HandleFunc("GET /internal/v1/vault/file", func(w http.ResponseWriter, r *http.Request) {
		rel := r.URL.Query().Get("path")
		data, ok := files[rel]
		if !ok {
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	})
	mux.HandleFunc("PUT /internal/v1/vault/file", func(w http.ResponseWriter, r *http.Request) {
		rel := r.URL.Query().Get("path")
		raw, _ := io.ReadAll(r.Body)
		files[rel] = raw
		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{Handler: mux}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(ln) }()

	rm := NewRemoteManager(t.TempDir(), sock)
	if key, ok := rm.MasterKey(); !ok || key != "remote-secret-key" {
		t.Fatalf("unexpected MasterKey: key=%q ok=%v", key, ok)
	}
	if user, mustChange, ok := rm.ValidateSession("tok-ok"); !ok || user != "admin" || mustChange {
		t.Fatalf("unexpected ValidateSession: user=%q mustChange=%v ok=%v", user, mustChange, ok)
	}
	if _, _, ok := rm.ValidateSession("tok-bad"); ok {
		t.Fatal("expected invalid session rejection")
	}
	if !rm.VerifyUserPassword("admin", "good-pass") || rm.VerifyUserPassword("admin", "bad-pass") {
		t.Fatal("VerifyUserPassword mismatch")
	}
	data, err := rm.ReadVaultFile("pools.json")
	if err != nil || string(data) != `{"pools":[]}` {
		t.Fatalf("ReadVaultFile failed: %q err=%v", string(data), err)
	}
	if _, err := rm.ReadVaultFile("missing.json"); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist for missing.json, got %v", err)
	}
	if err := rm.WriteVaultFile("pools.json", []byte(`{"pools":[{"id":"p1"}]}`)); err != nil {
		t.Fatalf("WriteVaultFile failed: %v", err)
	}
	updated, err := rm.ReadVaultFile("pools.json")
	if err != nil || string(updated) != `{"pools":[{"id":"p1"}]}` {
		t.Fatalf("updated ReadVaultFile mismatch: %q err=%v", string(updated), err)
	}
}

func TestExtractRemoteErrorMessage(t *testing.T) {
	if got := extractRemoteErrorMessage([]byte(`{"error":"failed to unlock vault for writing"}`), 400); got != "failed to unlock vault for writing" {
		t.Fatalf("expected unwrapped error message, got %q", got)
	}
	if got := extractRemoteErrorMessage([]byte("plain error text\n"), 500); got != "plain error text" {
		t.Fatalf("expected plain text trim, got %q", got)
	}
	if got := extractRemoteErrorMessage(nil, http.StatusBadRequest); got != http.StatusText(http.StatusBadRequest) {
		t.Fatalf("expected status text fallback, got %q", got)
	}
}

func TestRemoteManagerReadDoesNotBlockBehindSlowWrite(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "system.sock")
	ln, err := svc.ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/v1/vault/file", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") == "pools.json" {
			_, _ = w.Write([]byte(`{"pools":[]}`))
			return
		}
		http.Error(w, "missing", http.StatusNotFound)
	})
	mux.HandleFunc("PUT /internal/v1/vault/files", func(w http.ResponseWriter, r *http.Request) {
		close(writeStarted)
		<-releaseWrite
		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{Handler: mux}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(ln) }()

	rm := NewRemoteManager(t.TempDir(), sock)
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- rm.WriteVaultFile("notifications.json", []byte("[]"))
	}()

	<-writeStarted
	readDone := make(chan error, 1)
	go func() {
		data, rerr := rm.ReadVaultFile("pools.json")
		if rerr == nil && string(data) != `{"pools":[]}` {
			rerr = os.ErrInvalid
		}
		readDone <- rerr
	}()

	select {
	case rerr := <-readDone:
		if rerr != nil {
			t.Fatalf("concurrent ReadVaultFile failed: %v", rerr)
		}
	case <-time.After(1 * time.Second):
		close(releaseWrite)
		t.Fatal("ReadVaultFile blocked behind slow remote WriteVaultFile")
	}
	close(releaseWrite)
	if werr := <-writeDone; werr != nil {
		t.Fatalf("WriteVaultFile failed: %v", werr)
	}
}
