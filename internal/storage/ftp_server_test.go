// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

type testFTPClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialTestFTP(t *testing.T, addr string) *testFTPClient {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	cli := &testFTPClient{conn: c, br: bufio.NewReader(c)}
	code, msg := cli.readResp()
	if code != 220 {
		t.Fatalf("expected 220 banner, got %d %s", code, msg)
	}
	return cli
}

func (c *testFTPClient) close() { _ = c.conn.Close() }

func (c *testFTPClient) cmd(line string) (int, string) {
	_, _ = io.WriteString(c.conn, line+"\r\n")
	return c.readResp()
}

func (c *testFTPClient) readResp() (int, string) {
	var all []string
	for {
		line, err := c.br.ReadString('\n')
		if err != nil {
			return 0, strings.Join(all, "\n") + " err=" + err.Error()
		}
		line = strings.TrimRight(line, "\r\n")
		all = append(all, line)
		if len(line) >= 4 && line[3] == ' ' {
			code, _ := strconv.Atoi(line[:3])
			return code, strings.Join(all, "\n")
		}
	}
}

func (c *testFTPClient) upgradeTLS() {
	c.conn = tls.Client(c.conn, &tls.Config{InsecureSkipVerify: true})
	_ = c.conn.(*tls.Conn).Handshake()
	c.br = bufio.NewReader(c.conn)
}

func (c *testFTPClient) openPASV(t *testing.T) net.Conn {
	t.Helper()
	code, msg := c.cmd("EPSV")
	if code != 229 {
		t.Fatalf("EPSV failed: %d %s", code, msg)
	}
	// Format: 229 Entering Extended Passive Mode (|||port|)
	start := strings.Index(msg, "|||")
	end := strings.LastIndex(msg, "|)")
	portStr := msg[start+3 : end]
	host, _, _ := net.SplitHostPort(c.conn.RemoteAddr().String())
	dc, err := net.Dial("tcp", net.JoinHostPort(host, portStr))
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

func upgradeDataTLS(t *testing.T, dc net.Conn) net.Conn {
	t.Helper()
	tc := tls.Client(dc, &tls.Config{InsecureSkipVerify: true})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	return tc
}

func TestFTPAndFTPSPermissionEnforcement(t *testing.T) {
	volMount := t.TempDir()
	m, rt, _, _ := newTestSharedFolderManager(t, volMount)

	sfRW, _ := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "share_rw", VolumeID: "vol-1"})
	sfRO, _ := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "share_ro", VolumeID: "vol-1"})
	sfNo, _ := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "share_no", VolumeID: "vol-1"})

	if err := os.WriteFile(filepath.Join(sfRO.SubvolumePath, "readme.txt"), []byte("ro-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sfNo.SubvolumePath, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "ftpuser",
		Password: "FtpPassword99!",
		FolderPerms: map[string]string{
			sfRW.ID: runtime.FolderPermReadWrite,
			sfRO.ID: runtime.FolderPermReadOnly,
			sfNo.ID: runtime.FolderPermNoAccess,
		},
		AppPerms: map[string]string{runtime.AppFTP: runtime.AppPermAllow},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.CreateUser(runtime.CreateUserRequest{
		Username:    "ftpdenied",
		Password:    "FtpPassword99!",
		FolderPerms: map[string]string{sfRW.ID: runtime.FolderPermReadWrite},
		AppPerms:    map[string]string{runtime.AppFTP: runtime.AppPermDeny},
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := DefaultFileServicesConfig().FTP
	cfg.Enabled = true
	cfg.FTPsEnabled = true
	cfg.TransferLogEnabled = true
	cfg.AnonymousEnabled = true
	cfg.AnonymousRootShare = sfRO.ID
	cfg.UseDefaultPasvRange = false
	cfg.PasvMinPort = 45000
	cfg.PasvMaxPort = 45100

	logFile := filepath.Join(t.TempDir(), "ftp.log")
	srv, err := startFTPServer(m, cfg, "127.0.0.1:0", logFile)
	if err != nil {
		t.Fatalf("startFTPServer: %v", err)
	}
	defer srv.stop()

	// 1. Denied user rejected.
	cDen := dialTestFTP(t, srv.addr())
	defer cDen.close()
	cDen.cmd("USER ftpdenied")
	if code, _ := cDen.cmd("PASS FtpPassword99!"); code != 530 {
		t.Fatalf("expected 530 for AppFTP=deny user, got %d", code)
	}

	// 2. Allowed user sees only RW + RO, can write RW, cannot write RO, cannot access NO.
	cli := dialTestFTP(t, srv.addr())
	defer cli.close()
	cli.cmd("USER ftpuser")
	if code, msg := cli.cmd("PASS FtpPassword99!"); code != 230 {
		t.Fatalf("expected 230 login, got %d %s", code, msg)
	}

	dc := cli.openPASV(t)
	if code, _ := cli.cmd("NLST /"); code != 150 {
		t.Fatalf("NLST expected 150, got %d", code)
	}
	rawList, _ := io.ReadAll(dc)
	_ = dc.Close()
	cli.readResp()
	listStr := string(rawList)
	if !strings.Contains(listStr, "share_rw") || !strings.Contains(listStr, "share_ro") || strings.Contains(listStr, "share_no") {
		t.Fatalf("unexpected root listing:\n%s", listStr)
	}

	// Cannot CWD or RETR no_access share or traverse parent.
	if code, _ := cli.cmd("CWD /share_no"); code != 550 {
		t.Fatalf("expected 550 on share_no, got %d", code)
	}
	if code, _ := cli.cmd("RETR /share_rw/../share_no/secret.txt"); code != 550 {
		t.Fatalf("expected 550 on traversal, got %d", code)
	}

	// Read allowed on share_ro, write denied on share_ro.
	dcR := cli.openPASV(t)
	if code, _ := cli.cmd("RETR /share_ro/readme.txt"); code != 150 {
		t.Fatalf("RETR share_ro expected 150, got %d", code)
	}
	gotRO, _ := io.ReadAll(dcR)
	_ = dcR.Close()
	cli.readResp()
	if string(gotRO) != "ro-content" {
		t.Fatalf("unexpected RO read: %q", string(gotRO))
	}
	if code, _ := cli.cmd("STOR /share_ro/hack.txt"); code != 550 {
		t.Fatalf("expected 550 writing to share_ro, got %d", code)
	}

	// Write & delete allowed on share_rw.
	dcW := cli.openPASV(t)
	if code, _ := cli.cmd("STOR /share_rw/upload.txt"); code != 150 {
		t.Fatalf("STOR share_rw expected 150, got %d", code)
	}
	_, _ = io.WriteString(dcW, "uploaded-body")
	_ = dcW.Close()
	if code, msg := cli.readResp(); code != 226 {
		t.Fatalf("expected 226 after STOR, got %d %s", code, msg)
	}
	if _, err := os.Stat(filepath.Join(sfRW.SubvolumePath, "upload.txt")); err != nil {
		t.Fatalf("expected uploaded file on disk before DELE: %v", err)
	}
	if code, msg := cli.cmd("DELE /share_rw/upload.txt"); code != 250 {
		t.Fatalf("DELE expected 250, got %d %s", code, msg)
	}

	// 3. Switch to Explicit FTPS-only (Enabled=false, FTPsEnabled=true).
	cfg.Enabled = false
	srv.updateConfig(cfg)

	cPlain := dialTestFTP(t, srv.addr())
	defer cPlain.close()
	if code, _ := cPlain.cmd("USER ftpuser"); code != 530 {
		t.Fatalf("expected 530 plaintext login blocked in FTPS-only mode, got %d", code)
	}

	cTLS := dialTestFTP(t, srv.addr())
	defer cTLS.close()
	if code, _ := cTLS.cmd("AUTH TLS"); code != 234 {
		t.Fatalf("AUTH TLS expected 234, got %d", code)
	}
	cTLS.upgradeTLS()
	if code, _ := cTLS.cmd("PBSZ 0"); code != 200 {
		t.Fatalf("PBSZ 0 expected 200, got %d", code)
	}
	if code, _ := cTLS.cmd("PROT P"); code != 200 {
		t.Fatalf("PROT P expected 200, got %d", code)
	}
	cTLS.cmd("USER ftpuser")
	if code, _ := cTLS.cmd("PASS FtpPassword99!"); code != 230 {
		t.Fatalf("FTPS login expected 230, got %d", code)
	}
	dcTLS := cTLS.openPASV(t)
	if code, _ := cTLS.cmd("RETR /share_ro/readme.txt"); code != 150 {
		t.Fatalf("FTPS RETR expected 150, got %d", code)
	}
	dcTLS = upgradeDataTLS(t, dcTLS)
	gotTLS, _ := io.ReadAll(dcTLS)
	_ = dcTLS.Close()
	cTLS.readResp()
	if string(gotTLS) != "ro-content" {
		t.Fatalf("FTPS read mismatch: %q", string(gotTLS))
	}

	// 4. Anonymous access is strictly read-only.
	cAnon := dialTestFTP(t, srv.addr())
	defer cAnon.close()
	cAnon.cmd("AUTH TLS")
	cAnon.upgradeTLS()
	cAnon.cmd("USER anonymous")
	if code, msg := cAnon.cmd("PASS anon@example.com"); code != 230 {
		t.Fatalf("anonymous login expected 230, got %d %s", code, msg)
	}
	if code, _ := cAnon.cmd("STOR /bad.txt"); code != 550 {
		t.Fatalf("anonymous STOR expected 550, got %d", code)
	}

	// Transfer log file recorded actions.
	logBytes, rErr := os.ReadFile(logFile)
	if rErr != nil || !strings.Contains(string(logBytes), fmt.Sprintf("user=ftpuser")) {
		t.Fatalf("expected transfer log entries in %s, err=%v", logFile, rErr)
	}
}
