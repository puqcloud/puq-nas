// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

func main() {
	sock := flag.String("sock", jobs.DefaultJobsSocket, "Unix domain socket path for jobs service")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage service Unix socket path")
	storageMaintSock := flag.String("storage-maint-sock", "/run/puqnas/sockets/storage-maint.sock", "Storage Maintenance service Unix socket path")
	filesSock := flag.String("files-sock", "/run/puqnas/sockets/files.sock", "Files & Discovery service Unix socket path")
	logsSock := flag.String("logs-sock", "/run/puqnas/sockets/logs.sock", "Log Center service Unix socket path")
	appsSock := flag.String("apps-sock", "/run/puqnas/sockets/apps.sock", "Apps service Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE events")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-jobs os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	var gwClient *http.Client
	if *gatewaySock != "" {
		gwClient = svc.NewUnixHTTPClient(*gatewaySock, 2*time.Second)
	}
	storageClient := svc.NewUnixHTTPClient(*storageSock, 30*time.Minute)
	maintClient := svc.NewUnixHTTPClient(*storageMaintSock, 30*time.Minute)
	filesClient := svc.NewUnixHTTPClient(*filesSock, 30*time.Minute)
	logsClient := svc.NewUnixHTTPClient(*logsSock, 30*time.Minute)
	appsClient := svc.NewUnixHTTPClient(*appsSock, 5*time.Minute)

	runner := func(ctx context.Context, job jobs.Job, update jobs.ProgressFunc) error {
		switch job.Type {
		case "noop":
			update(50, 0, 0)
			update(100, 0, 0)
			return nil
		case "auto_replace":
			return callStorageInternal(ctx, storageClient, "/internal/v1/storage/auto-replace", nil)
		case "pool_repair", "cache_repair", "file_service_control":
			payload := map[string]any{
				"job_id":  job.ID,
				"type":    job.Type,
				"target":  job.Target,
				"payload": job.Payload,
			}
			return callStorageInternal(ctx, storageClient, "/internal/v1/storage/jobs/run", payload)
		case "pool_scrub", "volume_scrub", "volume_defrag", "data_scrubbing", "volume_defrag_all", "btrfs_balance", "ssd_trim":
			payload := map[string]any{
				"job_id":  job.ID,
				"type":    job.Type,
				"target":  job.Target,
				"payload": job.Payload,
			}
			return callStorageInternal(ctx, maintClient, "/internal/v1/storage/jobs/run", payload)
		case "recycle_bin_cleanup":
			payload := map[string]any{
				"job_id":  job.ID,
				"type":    job.Type,
				"target":  job.Target,
				"payload": job.Payload,
			}
			return callStorageInternal(ctx, filesClient, "/internal/v1/storage/jobs/run", payload)
		case "log_rotation":
			payload := map[string]any{
				"job_id":  job.ID,
				"type":    job.Type,
				"target":  job.Target,
				"payload": job.Payload,
			}
			return callStorageInternal(ctx, logsClient, "/internal/v1/storage/jobs/run", payload)
		default:
			return fmt.Errorf("unsupported job type %q", job.Type)
		}
	}

	onEvent := func(eventType string, payload any) {
		if gwClient == nil {
			return
		}
		go func() {
			raw, err := json.Marshal(map[string]any{
				"type":      eventType,
				"timestamp": time.Now().UTC().Format(time.RFC3339),
				"payload":   payload,
			})
			if err != nil {
				return
			}
			req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/events/publish", bytes.NewReader(raw))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if res, err := gwClient.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}()
	}

	var sysVault jobs.VaultStore
	var systemClient *http.Client
	if *systemSock != "" {
		sysVault = runtime.NewSystemClient(*systemSock)
		systemClient = svc.NewUnixHTTPClient(*systemSock, 2*time.Minute)
	}
	scheduler := jobs.NewScheduler(sysVault, jobs.NewMultiStorageBridge(storageClient, maintClient, filesClient, logsClient), onEvent)
	scheduler.SetAppsBridge(jobs.NewHTTPAppsBridge(appsClient))
	if systemClient != nil {
		scheduler.SetSystemBridge(jobs.NewHTTPSystemBridge(systemClient))
	}
	scheduler.Start()

	queue := jobs.NewQueue(4, runner, onEvent)
	srv := jobs.NewServerWithScheduler(queue, scheduler, *systemSock)

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-jobs failed to listen on %s: %v", *sock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-jobs starting on UDS %s (storage=%s system=%s)", *sock, *storageSock, *systemSock)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("puqnas-jobs server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-jobs received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-jobs graceful shutdown failed: %v", err)
		}
	}
}

func callStorageInternal(ctx context.Context, client *http.Client, path string, body any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		return errors.New(msg)
	}
	return nil
}
