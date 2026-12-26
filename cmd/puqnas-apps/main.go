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

	"github.com/puqcloud/puq-nas/internal/apps"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

func main() {
	sock := flag.String("sock", apps.DefaultAppsSocket, "Unix domain socket path for apps service")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage service Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE events")
	seedDir := flag.String("seed-dir", apps.DefaultSeedAppsDir, "Directory containing built-in seed apps")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-apps os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	mgr := apps.NewManager(*systemSock, *storageSock, *gatewaySock, apps.DefaultAppsRunDir, *seedDir)
	srv := apps.NewServer(mgr)
	srv.SetStartupStatus(true, "Starting Docker Engine & PUQ Applications...")

	bootCtx, cancelBoot := context.WithCancel(context.Background())
	defer cancelBoot()

	go func() {
		defer srv.SetStartupStatus(false, "")
		lastErrMsg := ""
		attempt := 0
		for bootCtx.Err() == nil && !mgr.IsShuttingDown() {
			if mgr.EngineStatus(bootCtx).State == "running" {
				srv.SetStartupStatus(false, "")
				lastErrMsg = ""
				attempt = 0
				select {
				case <-bootCtx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}

			ready, detachedOrNoStorage, waitReason := mgr.AreDockerPrerequisitesReady(bootCtx)
			if bootCtx.Err() != nil || mgr.IsShuttingDown() {
				return
			}
			if detachedOrNoStorage {
				srv.SetStartupStatus(false, "")
				select {
				case <-bootCtx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				continue
			}
			if !ready {
				if waitReason == "" {
					waitReason = "Waiting for storage & network before starting Docker Engine..."
				}
				srv.SetStartupStatus(true, waitReason)
				select {
				case <-bootCtx.Done():
					return
				case <-time.After(400 * time.Millisecond):
				}
				continue
			}

			srv.SetStartupStatus(true, "Starting Docker Engine & PUQ Applications...")
			err := mgr.Bootstrap(bootCtx)
			if bootCtx.Err() != nil || mgr.IsShuttingDown() {
				return
			}
			if err == nil {
				srv.SetStartupStatus(false, "")
				lastErrMsg = ""
				attempt = 0
				continue
			}

			errMsg := err.Error()
			if errMsg != lastErrMsg || attempt%5 == 0 {
				log.Printf("puqnas-apps bootstrap attempt %d: %v", attempt+1, err)
				lastErrMsg = errMsg
			}
			attempt++
			if mgr.EngineStatus(bootCtx).State == "error" && attempt >= 2 {
				srv.SetStartupStatus(false, "")
			}
			select {
			case <-bootCtx.Done():
				return
			case <-time.After(1 * time.Second):
			}
		}
	}()

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	apps.AttachUnixPeerCredConnContext(httpSrv)

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-apps failed to listen on %s: %v", *sock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-apps starting on UDS %s", *sock)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("puqnas-apps server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-apps received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		mgr.Shutdown(ctx)
	}
}
