// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

func newTestLogManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	rt := runtime.NewManager(t.TempDir(), "slot-a")
	hash, _ := installer.HashPasswordPBKDF2("AdminPass123!")
	var mu sync.Mutex
	vault := map[string][]byte{}
	rt.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := vault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			vault[rel] = append([]byte(nil), data...)
			return nil
		},
	)

	m := NewManager(rt)
	logRoot := t.TempDir()
	rawSrcDir := t.TempDir()
	ensureSystemLogsLayout(logRoot)
	m.logSourceDirsHook = func() (string, []string) {
		return logRoot, []string{rawSrcDir}
	}
	return m, logRoot, rawSrcDir
}

func TestLogCenterRoleAndRotation(t *testing.T) {
	// Verify RoleSystemLogs is registered in Storage Locations role specs.
	if spec, ok := lookupRoleSpec(RoleSystemLogs); !ok || spec.Subvolume != "@puq-logs" {
		t.Fatalf("expected RoleSystemLogs -> @puq-logs, got ok=%v spec=%+v", ok, spec)
	}

	m, logRoot, rawSrcDir := newTestLogManager(t)

	// Invalid settings should fail validation.
	bad := defaultLogSettings()
	bad.MaxTotalMB = 4
	if _, err := m.SaveLogSettings(bad); err == nil {
		t.Fatal("expected error for tiny MaxTotalMB")
	}

	// Valid settings persisted in vault.luks.
	cfg := defaultLogSettings()
	cfg.MaxTotalMB = 32
	cfg.MaxFileSizeMB = 1
	cfg.MaxRetentionDays = 7
	cfg.CompressRotated = true
	saved, err := m.SaveLogSettings(cfg)
	if err != nil || saved.MaxTotalMB != 32 || saved.MaxFileSizeMB != 1 {
		t.Fatalf("SaveLogSettings failed: %+v err=%v", saved, err)
	}

	// Write raw service log > 1.2 MiB and sync -> rotate -> compress.
	srcLog := filepath.Join(rawSrcDir, "storage.log")
	line := "2026-12-15T06:00:00Z [WARN] Sample log payload line token=secret123\n"
	bigData := bytes.Repeat([]byte(line), 20000) // ~1.4 MB
	if err := os.WriteFile(srcLog, bigData, 0o640); err != nil {
		t.Fatal(err)
	}

	res, err := m.RunLogSyncAndRotate()
	if err != nil {
		t.Fatalf("RunLogSyncAndRotate failed: %v", err)
	}
	if res.RotatedCount == 0 {
		t.Fatalf("expected rotated file count > 0, got %+v", res)
	}

	// Confirm rotated .gz exists and active file was truncated.
	ov := m.GetLogOverview()
	if !ov.Configured || ov.RotatedCount == 0 {
		t.Fatalf("expected rotated archive in overview, got %+v", ov)
	}

	// Place an expired rotated archive (older than 7 days) and verify pruning removes it.
	oldArch := filepath.Join(logRoot, LogCategoryServices, "old.log.20200101.gz")
	if err := os.WriteFile(oldArch, []byte("expired"), 0o640); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-30 * 24 * time.Hour)
	_ = os.Chtimes(oldArch, oldTime, oldTime)

	res2, err := m.RotateAndPruneLogs()
	if err != nil || res2.PrunedCount == 0 {
		t.Fatalf("expected old archive pruned, got %+v err=%v", res2, err)
	}
	if _, statErr := os.Stat(oldArch); !os.IsNotExist(statErr) {
		t.Fatalf("expired archive %s still exists", oldArch)
	}

	// Query logs including archived .gz and confirm redaction + level filtering work.
	qr, err := m.QueryLogs(LogQueryRequest{
		Category:        LogCategoryServices,
		Level:           "WARN",
		Query:           "payload",
		IncludeArchived: true,
		Limit:           50,
	})
	if err != nil || qr.Total == 0 {
		t.Fatalf("expected matched log entries, got total=%d err=%v", qr.Total, err)
	}
	if strings.Contains(qr.Entries[0].Message, "secret123") {
		t.Fatalf("expected redacted token in log message, got %q", qr.Entries[0].Message)
	}

	// Export logs to .tar.gz.
	var tarBuf bytes.Buffer
	if err := m.ExportLogsTarGz(&tarBuf, ""); err != nil {
		t.Fatalf("ExportLogsTarGz failed: %v", err)
	}
	gzr, err := gzip.NewReader(&tarBuf)
	if err != nil {
		t.Fatalf("invalid export gzip: %v", err)
	}
	tr := tar.NewReader(gzr)
	exported := 0
	for {
		_, nErr := tr.Next()
		if nErr == io.EOF {
			break
		}
		if nErr != nil {
			t.Fatal(nErr)
		}
		exported++
	}
	if exported == 0 {
		t.Fatal("expected at least 1 file inside exported tar.gz")
	}

	// Verify local UDP Syslog test receiver.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	port := pc.LocalAddr().(*net.UDPAddr).Port

	recvCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 2048)
		_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, rErr := pc.ReadFrom(buf)
		if rErr == nil {
			recvCh <- string(buf[:n])
		}
	}()

	if err := m.SendSyslogTest(SyslogConfig{
		Enabled:  true,
		Protocol: "udp",
		Host:     "127.0.0.1",
		Port:     port,
		Format:   "rfc5424",
	}); err != nil {
		t.Fatalf("SendSyslogTest failed: %v", err)
	}
	select {
	case msg := <-recvCh:
		if !strings.Contains(msg, "PUQ-NAS remote Syslog test message") {
			t.Fatalf("unexpected syslog payload: %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive syslog UDP test message")
	}
}

func TestLogCenterDisabledAndOfflineStates(t *testing.T) {
	rt := runtime.NewManager(t.TempDir(), "slot-a")
	hash, _ := installer.HashPasswordPBKDF2("AdminPass123!")
	var mu sync.Mutex
	vault := map[string][]byte{
		"pools.json":             []byte(`{"pools":[],"volumes":[]}`),
		"storage-locations.json": []byte(`{"roles":{},"user_home_enabled":false}`),
	}
	rt.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := vault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			vault[rel] = append([]byte(nil), data...)
			return nil
		},
	)
	m := NewManager(rt)

	ov := m.GetLogOverview()
	if ov.Configured || ov.StorageStatus != "disabled" || ov.StorageWarning == "" {
		t.Fatalf("expected disabled log overview when unassigned, got %+v", ov)
	}
	if _, err := m.RotateAndPruneLogs(); !errors.Is(err, ErrLogStorageUnavailable) {
		t.Fatalf("expected ErrLogStorageUnavailable on manual rotate when disabled, got %v", err)
	}

	if err := rt.WriteVaultFile("storage-locations.json", []byte(`{"roles":{"system_logs":"vol-missing"},"user_home_enabled":false}`)); err != nil {
		t.Fatalf("WriteVaultFile: %v", err)
	}
	ovOffline := m.GetLogOverview()
	if ovOffline.Configured || ovOffline.StorageStatus != "offline" || ovOffline.StorageWarning == "" {
		t.Fatalf("expected offline log overview when assigned volume missing, got %+v", ovOffline)
	}
}

func TestParseNormalizedLogLineTimestamps(t *testing.T) {
	// GNU dmesg --time-format=iso (comma microseconds + offset)
	isoEntry := parseNormalizedLogLine("2026-12-15T07:08:02,123456+00:00 EXT4-fs (md0): re-mounted.", "system/kernel.log", "system", "kernel")
	if isoEntry.Timestamp != "2026-12-15T07:08:02Z" || isoEntry.Message != "EXT4-fs (md0): re-mounted." {
		t.Fatalf("unexpected ISO dmesg entry: %+v", isoEntry)
	}

	// Standard Go log format
	goEntry := parseNormalizedLogLine("2026/12/15 07:08:02 daemon ready", "services/puqnasd.log", "services", "puqnasd")
	if goEntry.Timestamp != "2026-12-15T07:08:02Z" || goEntry.Message != "daemon ready" {
		t.Fatalf("unexpected stdlib log entry: %+v", goEntry)
	}

	// Raw dmesg boot-offset format [ 103.638045]
	bootEntry := parseNormalizedLogLine("[  103.638045] loop1: detected capacity change", "system/kernel.log", "system", "kernel")
	if bootEntry.Timestamp == "" || !strings.HasPrefix(bootEntry.Timestamp, "20") || bootEntry.Message != "loop1: detected capacity change" {
		t.Fatalf("unexpected boot-offset dmesg entry: %+v", bootEntry)
	}
}

func TestLogCenterAppsAndDockerSync(t *testing.T) {
	m, _, rawSrcDir := newTestLogManager(t)

	// 1. Write dockerd.log and apps/app-center.log in raw source dir.
	if err := os.WriteFile(filepath.Join(rawSrcDir, "dockerd.log"), []byte("2026-12-17T10:00:00Z [INFO] dockerd engine ready\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	appsRawDir := filepath.Join(rawSrcDir, "apps")
	if err := os.MkdirAll(appsRawDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appsRawDir, "app-center.log"), []byte("2026-12-17T10:01:00Z [INFO] Installed puq-port-probe\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	// 2. Write a Docker container config.v2.json + *-json.log for a PUQ App container.
	containersDir := t.TempDir()
	cid := "abcdef1234567890"
	cDir := filepath.Join(containersDir, cid)
	if err := os.MkdirAll(cDir, 0o750); err != nil {
		t.Fatal(err)
	}
	cfgJSON := `{"Name":"/puqapp-hello-puq-app-web-1","Config":{"Labels":{"puqnas.scope":"app","puqnas.app_id":"hello-puq-app","com.docker.compose.service":"web"}}}`
	if err := os.WriteFile(filepath.Join(cDir, "config.v2.json"), []byte(cfgJSON), 0o640); err != nil {
		t.Fatal(err)
	}
	jsonLog := `{"log":"container stdout ready\n","stream":"stdout","time":"2026-12-17T10:02:00.000000000Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(cDir, cid+"-json.log"), []byte(jsonLog), 0o640); err != nil {
		t.Fatal(err)
	}
	m.dockerContainersDirHook = func() string { return containersDir }

	ov := m.GetLogOverview()
	catCounts := map[string]int{}
	for _, c := range ov.Categories {
		catCounts[c.Category] = c.FileCount
	}
	if catCounts[LogCategoryDocker] < 2 {
		t.Fatalf("expected >=2 docker log files (dockerd + container), got %+v", catCounts)
	}
	if catCounts[LogCategoryApps] < 2 {
		t.Fatalf("expected >=2 apps log files (app-center + hello-puq-app), got %+v", catCounts)
	}

	appQR, err := m.QueryLogs(LogQueryRequest{Category: LogCategoryApps, Limit: 20})
	if err != nil || appQR.Total < 2 {
		t.Fatalf("expected >=2 apps log entries, got total=%d err=%v", appQR.Total, err)
	}
	docQR, err := m.QueryLogs(LogQueryRequest{Category: LogCategoryDocker, Limit: 20})
	if err != nil || docQR.Total < 2 {
		t.Fatalf("expected >=2 docker log entries, got total=%d err=%v", docQR.Total, err)
	}

	// 3. Verify VMs category sync (puqnas-vm.log + vms/vm-manager.log).
	if err := os.WriteFile(filepath.Join(rawSrcDir, "puqnas-vm.log"), []byte("2026-12-25T10:00:00Z [INFO] puqnas-vm ready\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	vmsRawDir := filepath.Join(rawSrcDir, "vms")
	if err := os.MkdirAll(vmsRawDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmsRawDir, "vm-manager.log"), []byte("2026-12-25T10:01:00Z [INFO] [user:admin] Started VM 101\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	m.SyncSystemLogs()
	vmQR, err := m.QueryLogs(LogQueryRequest{Category: LogCategoryVMs, Limit: 20})
	if err != nil || vmQR.Total < 2 {
		t.Fatalf("expected >=2 vms log entries, got total=%d err=%v", vmQR.Total, err)
	}
}

func TestLogCenterEmptyEntriesNonNullAndArchivedToggle(t *testing.T) {
	m, logRoot, _ := newTestLogManager(t)
	if err := os.WriteFile(filepath.Join(logRoot, LogCategoryServices, "api.log"), []byte("2026-12-23T08:00:00Z [INFO] token=secret123 normal line\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write([]byte("2026-12-22T08:00:00Z [WARN] ArchivedMarkerOnlyInGz\n"))
	_ = gzw.Close()
	if err := os.WriteFile(filepath.Join(logRoot, LogCategoryServices, "api.log.20261222.gz"), gzBuf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}

	emptyQR, err := m.QueryLogs(LogQueryRequest{Query: "definitely-no-match-xyz", Limit: 10})
	if err != nil {
		t.Fatalf("QueryLogs empty: %v", err)
	}
	raw, err := json.Marshal(emptyQR)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"entries":[]`) {
		t.Fatalf("expected non-null entries:[], got %s", string(raw))
	}

	// Secret oracle protection: searching raw secret123 should not match redacted line.
	secretQR, err := m.QueryLogs(LogQueryRequest{Query: "secret123", Limit: 10})
	if err != nil || secretQR.Total != 0 {
		t.Fatalf("expected redacted secret not searchable, got total=%d err=%v", secretQR.Total, err)
	}

	// .gz archive must be excluded when IncludeArchived=false, included case-insensitively when true.
	noArch, err := m.QueryLogs(LogQueryRequest{Query: "archivedmarkeroNLYingz", IncludeArchived: false, Limit: 10})
	if err != nil || noArch.Total != 0 {
		t.Fatalf("expected 0 matches without IncludeArchived, got total=%d err=%v", noArch.Total, err)
	}
	withArch, err := m.QueryLogs(LogQueryRequest{Query: "archivedmarkeroNLYingz", IncludeArchived: true, Limit: 10})
	if err != nil || withArch.Total != 1 || len(withArch.Entries) != 1 {
		t.Fatalf("expected 1 match with IncludeArchived=true, got total=%d len=%d err=%v", withArch.Total, len(withArch.Entries), err)
	}
}

func TestLogCenterIncrementalCacheAndNoiseControls(t *testing.T) {
	m, logRoot, _ := newTestLogManager(t)

	sysPath := filepath.Join(logRoot, LogCategorySystem, "kernel.log")
	if err := os.WriteFile(sysPath, []byte("2026-12-23T09:00:00Z [INFO] kernel boot 1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	svcPath := filepath.Join(logRoot, LogCategoryServices, "puqnasd.log")
	if err := os.WriteFile(svcPath, []byte("2026-12-23T09:00:01Z [INFO] svc line 1\n2026-12-23T09:00:02Z [WARN] svc line 2\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	allQR, err := m.QueryLogs(LogQueryRequest{Limit: 5})
	if err != nil || allQR.Total != 3 {
		t.Fatalf("expected total=3 across all categories, got total=%d err=%v", allQR.Total, err)
	}
	sysQR, err := m.QueryLogs(LogQueryRequest{Category: LogCategorySystem, Limit: 20})
	if err != nil || sysQR.Total != 1 || sysQR.Total > allQR.Total {
		t.Fatalf("expected system total=1 <= all total=3, got sys=%d all=%d err=%v", sysQR.Total, allQR.Total, err)
	}

	// Append line and verify incremental cache picks it up.
	f, err := os.OpenFile(sysPath, os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("2026-12-23T09:01:00Z [ERROR] kernel appended error\n")
	_ = f.Close()
	m.invalidateLogDiscoveryOnly()
	sysQR2, err := m.QueryLogs(LogQueryRequest{Category: LogCategorySystem, Limit: 20})
	if err != nil || sysQR2.Total != 2 || len(sysQR2.Entries) != 2 {
		t.Fatalf("expected incremental append total=2, got total=%d len=%d err=%v", sysQR2.Total, len(sysQR2.Entries), err)
	}

	// Verify MaxArchives pruning per source.
	cfg := defaultLogSettings()
	cfg.MaxArchives = 2
	if _, err := m.SaveLogSettings(cfg); err != nil {
		t.Fatal(err)
	}
	for i, stamp := range []string{"20261220", "20261221", "20261222", "20261223"} {
		arch := filepath.Join(logRoot, LogCategoryDocker, "chatty.log."+stamp+".gz")
		if err := os.WriteFile(arch, []byte("gz"), 0o640); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-time.Duration(4-i) * time.Hour)
		_ = os.Chtimes(arch, ts, ts)
	}
	res, err := m.RotateAndPruneLogs()
	if err != nil || res.PrunedCount != 2 {
		t.Fatalf("expected 2 excess archives pruned (keeping MaxArchives=2), got %+v err=%v", res, err)
	}

	// Verify Docker noise control (DockerMinLevel=WARN, RateLimitPerMin, MutedSources).
	containersDir := t.TempDir()
	for _, item := range []struct {
		cid  string
		name string
		logs string
	}{
		{
			cid:  "noisy11111111111",
			name: "/noisy-c",
			logs: `{"log":"debug chatter\n","stream":"stdout","time":"2026-12-23T10:00:00Z"}` + "\n" +
				`{"log":"[WARN] warn1\n","stream":"stdout","time":"2026-12-23T10:00:01Z"}` + "\n" +
				`{"log":"[WARN] warn2\n","stream":"stdout","time":"2026-12-23T10:00:02Z"}` + "\n" +
				`{"log":"[WARN] warn3\n","stream":"stdout","time":"2026-12-23T10:00:03Z"}` + "\n",
		},
		{
			cid:  "muted22222222222",
			name: "/muted-c",
			logs: `{"log":"[ERROR] muted error\n","stream":"stderr","time":"2026-12-23T10:00:04Z"}` + "\n",
		},
	} {
		cDir := filepath.Join(containersDir, item.cid)
		_ = os.MkdirAll(cDir, 0o750)
		_ = os.WriteFile(filepath.Join(cDir, "config.v2.json"), []byte(`{"Name":"`+item.name+`"}`), 0o640)
		_ = os.WriteFile(filepath.Join(cDir, item.cid+"-json.log"), []byte(item.logs), 0o640)
	}
	m.dockerContainersDirHook = func() string { return containersDir }
	cfg.DockerMinLevel = "WARN"
	cfg.RateLimitPerMin = 2
	cfg.MutedSources = []string{"muted-c"}
	if _, err := m.SaveLogSettings(cfg); err != nil {
		t.Fatal(err)
	}
	m.SyncSystemLogs()

	if _, err := os.Stat(filepath.Join(logRoot, LogCategoryDocker, "muted-c.log")); !os.IsNotExist(err) {
		t.Fatalf("expected muted-c.log not created, err=%v", err)
	}
	noisyBytes, err := os.ReadFile(filepath.Join(logRoot, LogCategoryDocker, "noisy-c.log"))
	if err != nil {
		t.Fatalf("read noisy-c.log: %v", err)
	}
	noisyText := string(noisyBytes)
	if strings.Contains(noisyText, "debug chatter") || strings.Contains(noisyText, "warn3") || !strings.Contains(noisyText, "warn1") {
		t.Fatalf("unexpected docker noise filter output: %q", noisyText)
	}
}
