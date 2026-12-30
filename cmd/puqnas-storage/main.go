// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

func main() {
	if len(os.Args) > 2 && os.Args[1] == "-worker" {
		os.Exit(storage.RunMaintenanceWorkerCLI(os.Args[2], os.Args[3:]))
	}

	md0Dir := flag.String("md0", "/mnt/md0", "Mounted read-only md0 system directory")
	roleFlag := flag.String("role", "", "Service role: core | maint | files | logs (auto-detected from argv[0] if empty)")
	sock := flag.String("sock", "", "Unix domain socket path for this service")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE event forwarding")
	externalMonitor := flag.Bool("external-monitor", true, "Delegate periodic auto-replace scheduling to puqnas-monitor")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-storage os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	role := strings.ToLower(strings.TrimSpace(*roleFlag))
	if role == "" {
		base := strings.ToLower(filepath.Base(os.Args[0]))
		switch base {
		case "puqnas-storage-maint":
			role = "maint"
		case "puqnas-files":
			role = "files"
		case "puqnas-logs":
			role = "logs"
		default:
			role = "core"
		}
	}

	resolvedSock := strings.TrimSpace(*sock)
	if resolvedSock == "" {
		switch role {
		case "maint":
			resolvedSock = "/run/puqnas/sockets/storage-maint.sock"
		case "files":
			resolvedSock = "/run/puqnas/sockets/files.sock"
		case "logs":
			resolvedSock = "/run/puqnas/sockets/logs.sock"
		default:
			resolvedSock = "/run/puqnas/sockets/storage.sock"
		}
	}

	rt := runtime.NewRemoteManager(*md0Dir, *systemSock)
	var srv *api.Server
	switch role {
	case "maint":
		srv = api.NewStorageMaintServer(rt)
	case "files":
		srv = api.NewFilesServiceServer(rt)
	case "logs":
		srv = api.NewLogsServiceServer(rt)
	default:
		srv = api.NewStorageCoreServer(rt)
		srv.SetExternalMonitor(*externalMonitor)
		if *gatewaySock != "" {
			srv.SetEventForwarder(*gatewaySock)
		}
		srv.StartCoreBackgroundTasks()
	}
	if *gatewaySock != "" && role != "core" {
		srv.SetEventForwarder(*gatewaySock)
	}

	ln, err := svc.ListenUnix(resolvedSock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-%s failed to listen on %s: %v", role, resolvedSock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-%s starting on UDS %s (system=%s gateway=%s)", role, resolvedSock, *systemSock, *gatewaySock)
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
			log.Fatalf("puqnas-%s server error: %v", role, err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-%s received signal %s, shutting down", role, sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-%s graceful shutdown failed: %v", role, err)
		}
	}
}
