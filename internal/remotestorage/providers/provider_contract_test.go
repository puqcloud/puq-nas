// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
)

func TestRemoteStorageProviderContracts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Verify every provider returns its canonical Type and rejects empty/invalid configs cleanly.
	all := []remotestorage.Provider{
		NFSProvider{},
		PBSProvider{},
		SMBProvider{},
		SFTPProvider{},
		S3Provider{},
	}
	for _, p := range all {
		if p.Type() == "" {
			t.Fatalf("provider returned empty Type()")
		}
		if _, err := p.TestConnection(ctx, remotestorage.Config{Type: p.Type()}, ""); err == nil {
			t.Fatalf("provider %s accepted empty config", p.Type())
		}
	}

	// Verify S3 SigV4 probe against a local httptest.Server.
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=testkey/") {
			http.Error(w, "missing sigv4 header", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<ListBucketResult/>`))
	}))
	defer s3Srv.Close()

	u, err := S3Provider{}.TestConnection(ctx, remotestorage.Config{
		Type:     remotestorage.TypeS3,
		Endpoint: s3Srv.URL,
		Bucket:   "puq-backups",
		Region:   "eu-central-1",
		AuthID:   "testkey",
	}, "testsecret")
	if err != nil || !u.Online {
		t.Fatalf("S3Provider SigV4 TestConnection failed: usage=%+v err=%v", u, err)
	}

	// Verify SFTP banner handshake against a local TCP listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, cerr := ln.Accept()
		if cerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n"))
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}
	su, serr := SFTPProvider{}.TestConnection(ctx, remotestorage.Config{
		Type:   remotestorage.TypeSFTP,
		Server: host,
		Port:   port,
	}, "")
	if serr != nil || !su.Online {
		t.Fatalf("SFTPProvider TestConnection failed: usage=%+v err=%v", su, serr)
	}
}
