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
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

func main() {
	md0Dir := flag.String("md0", "/mnt/md0", "Mounted read-only md0 system directory")
	sock := flag.String("sock", "/run/puqnas/sockets/storage.sock", "Unix domain socket path for storage service")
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

	rt := runtime.NewRemoteManager(*md0Dir, *systemSock)
	srv := api.NewStorageCoreServer(rt)
	srv.SetExternalMonitor(*externalMonitor)
	if *gatewaySock != "" {
		srv.SetEventForwarder(*gatewaySock)
	}

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-storage failed to listen on %s: %v", *sock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-storage starting on UDS %s (system=%s gateway=%s external_monitor=%v)",
			*sock, *systemSock, *gatewaySock, *externalMonitor)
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
			log.Fatalf("puqnas-storage server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-storage received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-storage graceful shutdown failed: %v", err)
		}
	}
}
