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
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
	"github.com/puqcloud/puq-nas/internal/webui"
)

func main() {
	addr := flag.String("addr", api.DefaultAddr, "HTTPS listen address")
	md0Dir := flag.String("md0", "/mnt/md0", "Mounted read-only md0 system directory")
	httpOnly := flag.Bool("http-only", false, "Serve plaintext HTTP instead of TLS (development only)")
	sock := flag.String("sock", "/run/puqnas/sockets/gateway.sock", "Gateway internal Unix socket path")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage service Unix socket path")
	storageMaintSock := flag.String("storage-maint-sock", "/run/puqnas/sockets/storage-maint.sock", "Storage Maintenance service Unix socket path")
	filesSock := flag.String("files-sock", "/run/puqnas/sockets/files.sock", "Files & Discovery service Unix socket path")
	logsSock := flag.String("logs-sock", "/run/puqnas/sockets/logs.sock", "Log Center service Unix socket path")
	coreSock := flag.String("core-sock", "", "Deprecated alias for -storage-sock")
	jobsSock := flag.String("jobs-sock", "/run/puqnas/sockets/jobs.sock", "Jobs service Unix socket path")
	monitorSock := flag.String("monitor-sock", "/run/puqnas/sockets/monitor.sock", "Monitor service Unix socket path")
	appsSock := flag.String("apps-sock", "/run/puqnas/sockets/apps.sock", "Apps service Unix socket path")
	vmSock := flag.String("vm-sock", "/run/puqnas/sockets/vm.sock", "Virtual Machine service Unix socket path")
	supervisorSock := flag.String("supervisor-sock", supervisor.DefaultSupervisorSocket, "Supervisor Unix socket path")
	cliSock := flag.String("cli-sock", "/run/puqnas/puqctl.sock", "Local CLI Unix socket path (SO_PEERCRED)")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-gateway os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	staticFS, err := webui.FS()
	if err != nil {
		log.Fatalf("puqnas-gateway failed to load embedded web UI: %v", err)
	}

	resolvedStorageSock := *storageSock
	if *coreSock != "" {
		resolvedStorageSock = *coreSock
	}

	gw := api.NewGateway(api.GatewayConfig{
		Addr:           *addr,
		StaticFS:       staticFS,
		SystemSock:       *systemSock,
		StorageSock:      resolvedStorageSock,
		StorageMaintSock: *storageMaintSock,
		FilesSock:        *filesSock,
		LogsSock:         *logsSock,
		JobsSock:         *jobsSock,
		MonitorSock:    *monitorSock,
		AppsSock:       *appsSock,
		VMSock:         *vmSock,
		SupervisorSock: *supervisorSock,
		GatewaySock:    *sock,
		CLISock:        *cliSock,
	})

	if *cliSock != "" {
		cliLn, err := svc.ListenUnix(*cliSock, 0o666)
		if err != nil {
			log.Fatalf("puqnas-gateway failed to listen on CLI UDS %s: %v", *cliSock, err)
		}
		_ = os.Chmod(filepath.Dir(*cliSock), 0o755)
		go func() {
			if err := gw.ServeCLI(cliLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("puqnas-gateway CLI UDS stopped: %v", err)
			}
		}()
	}

	if *sock != "" {
		ln, err := svc.ListenUnix(*sock, 0o660)
		if err != nil {
			log.Fatalf("puqnas-gateway failed to listen on internal UDS %s: %v", *sock, err)
		}
		go func() {
			if err := gw.ServeInternal(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("puqnas-gateway internal UDS stopped: %v", err)
			}
		}()
	}

	certPath := filepath.Join(*md0Dir, "config", "tls", "server.crt")
	keyPath := filepath.Join(*md0Dir, "config", "tls", "server.key")

	errCh := make(chan error, 1)
	go func() {
		if *httpOnly {
			log.Printf("puqnas-gateway starting HTTP on %s", *addr)
			if err := gw.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
			close(errCh)
			return
		}

		tlsProvider := api.NewDynamicTLSProvider(
			certPath,
			keyPath,
			runtime.DefaultRunWebUICertPath,
			runtime.DefaultRunWebUIKeyPath,
			runtime.DefaultSecurityPublicSnap,
		)
		log.Printf("puqnas-gateway starting HTTPS on %s with hot-reloadable TLS provider", *addr)
		if err := gw.ListenAndServeTLSConfig(tlsProvider.TLSConfig()); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("puqnas-gateway server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-gateway received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := gw.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-gateway graceful shutdown failed: %v", err)
		}
	}
}
