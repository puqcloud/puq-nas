// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/monitor"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

func main() {
	sock := flag.String("sock", monitor.DefaultMonitorSocket, "Unix domain socket path for monitor service")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage service Unix socket path")
	jobsSock := flag.String("jobs-sock", "/run/puqnas/sockets/jobs.sock", "Jobs queue Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE events")
	interval := flag.Duration("interval", 10*time.Second, "Storage reconciliation interval")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-monitor os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	var gwClient *http.Client
	if *gatewaySock != "" {
		gwClient = svc.NewUnixHTTPClient(*gatewaySock, 2*time.Second)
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

	engine := monitor.NewEngine(*storageSock, *jobsSock, *interval, 30*time.Second, onEvent)
	srv := monitor.NewServer(engine, *systemSock)

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-monitor failed to listen on %s: %v", *sock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-monitor starting on UDS %s (storage=%s jobs=%s interval=%s)", *sock, *storageSock, *jobsSock, *interval)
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
			log.Fatalf("puqnas-monitor server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-monitor received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-monitor graceful shutdown failed: %v", err)
		}
	}
}
