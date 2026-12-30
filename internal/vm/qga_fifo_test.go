// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestGlobalFIFOMigrationConcurrencyAndCancel(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir())
	mgr.settings.MaxConcurrentMigrations = 2

	gate := make(chan struct{})
	var active atomic.Int32
	var maxObserved atomic.Int32

	launchMove := func(vmID string) *VMOperation {
		op, err := mgr.enqueueTrackedOperation(
			"disk_move", "Move "+vmID, "move", "ds-a", "disk", "scsi0", "ds-b",
			vmID, vmID, "admin", true, true,
			func(opID string, ctx context.Context) (string, error) {
				cur := active.Add(1)
				for {
					prev := maxObserved.Load()
					if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
						break
					}
				}
				select {
				case <-gate:
				case <-ctx.Done():
					active.Add(-1)
					return "", ctx.Err()
				}
				active.Add(-1)
				return "done", nil
			},
		)
		if err != nil {
			t.Fatalf("enqueueTrackedOperation(%s): %v", vmID, err)
		}
		return op
	}

	op1 := launchMove("vm-1")
	op2 := launchMove("vm-2")
	op3 := launchMove("vm-3")
	op4 := launchMove("vm-4")

	// Wait briefly for first 2 goroutines to enter running state
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if active.Load() == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if active.Load() != 2 {
		t.Fatalf("expected 2 active migrations, got %d", active.Load())
	}

	got3, _ := mgr.GetOperation(op3.ID)
	got4, _ := mgr.GetOperation(op4.ID)
	if got3.Status != "queued" || got4.Status != "queued" {
		t.Fatalf("expected op3/op4 queued, got %s / %s", got3.Status, got4.Status)
	}
	if got3.QueuePosition != 1 || got4.QueuePosition != 2 {
		t.Fatalf("expected queue positions 1, 2, got %d, %d", got3.QueuePosition, got4.QueuePosition)
	}

	// Cancel op4 while queued
	if err := mgr.CancelOperation(op4.ID); err != nil {
		t.Fatalf("CancelOperation(op4): %v", err)
	}

	// Release gate so op1, op2, op3 finish
	close(gate)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		g1, _ := mgr.GetOperation(op1.ID)
		g2, _ := mgr.GetOperation(op2.ID)
		g3, _ := mgr.GetOperation(op3.ID)
		if g1.Status == "completed" && g2.Status == "completed" && g3.Status == "completed" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, id := range []string{op1.ID, op2.ID, op3.ID} {
		g, _ := mgr.GetOperation(id)
		if g.Status != "completed" {
			t.Fatalf("expected %s completed, got %s (%s)", id, g.Status, g.Error)
		}
	}
	if maxObserved.Load() > 2 {
		t.Fatalf("concurrency limit exceeded: observed %d > 2", maxObserved.Load())
	}
}

func TestQGAFullThreePhaseClient(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "qga.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var execPolls atomic.Int32
	var lastPasswordUser string
	var writtenData string

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var req struct {
						Execute   string         `json:"execute"`
						Arguments map[string]any `json:"arguments"`
					}
					if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
						return
					}
					var ret any
					switch req.Execute {
					case "guest-info":
						ret = map[string]any{"version": "8.2.2"}
					case "guest-get-osinfo":
						ret = map[string]any{"id": "debian", "pretty-name": "Debian GNU/Linux 12"}
					case "guest-get-host-name":
						ret = map[string]any{"host-name": "vm-test-host"}
					case "guest-get-timezone":
						ret = map[string]any{"zone": "UTC"}
					case "guest-network-get-interfaces":
						ret = []map[string]any{
							{"name": "eth0", "hardware-address": "52:54:00:11:22:33", "ip-addresses": []map[string]any{{"ip-address": "192.168.131.50", "ip-address-type": "ipv4", "prefix": 24}}},
						}
					case "guest-get-fsinfo":
						ret = []map[string]any{{"name": "/dev/vda1", "mountpoint": "/", "type": "ext4", "total-bytes": 10000, "used-bytes": 2500}}
					case "guest-get-users":
						ret = []map[string]any{{"user": "admin"}}
					case "guest-set-time", "guest-fstrim", "guest-file-close":
						ret = map[string]any{}
					case "guest-set-user-password":
						lastPasswordUser, _ = req.Arguments["username"].(string)
						ret = map[string]any{}
					case "guest-exec":
						ret = map[string]any{"pid": 4242}
					case "guest-exec-status":
						if execPolls.Add(1) == 1 {
							ret = map[string]any{"exited": false}
						} else {
							ret = map[string]any{
								"exited":   true,
								"exitcode": 0,
								"out-data": base64.StdEncoding.EncodeToString([]byte("hello-qga\n")),
							}
						}
					case "guest-file-open":
						ret = int64(7)
					case "guest-file-read":
						ret = map[string]any{"count": 5, "buf-b64": base64.StdEncoding.EncodeToString([]byte("cfg=1")), "eof": true}
					case "guest-file-write":
						b64, _ := req.Arguments["buf-b64"].(string)
						raw, _ := base64.StdEncoding.DecodeString(b64)
						writtenData = string(raw)
						ret = map[string]any{"count": len(raw)}
					}
					resp, _ := json.Marshal(map[string]any{"return": ret})
					_, _ = c.Write(append(resp, '\n'))
				}
			}(conn)
		}
	}()

	ctx := context.Background()
	sum, err := QGAGetFullSummary(ctx, sockPath)
	if err != nil {
		t.Fatalf("QGAGetFullSummary: %v", err)
	}
	if !sum.Connected || sum.Version != "8.2.2" || sum.Hostname != "vm-test-host" || len(sum.Filesystems) != 1 || len(sum.Users) != 1 {
		t.Fatalf("unexpected QGA summary: %+v", sum)
	}
	if err := QGASetTime(ctx, sockPath); err != nil {
		t.Fatalf("QGASetTime: %v", err)
	}
	if err := QGAFSTrim(ctx, sockPath); err != nil {
		t.Fatalf("QGAFSTrim: %v", err)
	}
	if err := QGASetUserPassword(ctx, sockPath, "alice", "SecretPass!", false); err != nil {
		t.Fatalf("QGASetUserPassword: %v", err)
	}
	if lastPasswordUser != "alice" {
		t.Fatalf("expected password user alice, got %q", lastPasswordUser)
	}
	execRes, err := QGAExec(ctx, sockPath, "/bin/echo", []string{"hello-qga"}, 5*time.Second)
	if err != nil || !execRes.Exited || execRes.ExitCode != 0 || execRes.OutData != "hello-qga\n" {
		t.Fatalf("unexpected QGAExec result: %+v err=%v", execRes, err)
	}
	readBytes, truncated, err := QGAReadFile(ctx, sockPath, "/etc/test.conf", 1024)
	if err != nil || truncated || string(readBytes) != "cfg=1" {
		t.Fatalf("unexpected QGAReadFile: %q truncated=%v err=%v", string(readBytes), truncated, err)
	}
	n, err := QGAWriteFile(ctx, sockPath, "/etc/test.conf", []byte("cfg=2"))
	if err != nil || n != 5 || writtenData != "cfg=2" {
		t.Fatalf("unexpected QGAWriteFile: n=%d written=%q err=%v", n, writtenData, err)
	}
}
