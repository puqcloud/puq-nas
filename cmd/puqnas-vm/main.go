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

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
	"github.com/puqcloud/puq-nas/internal/vm"
)

func main() {
	sock := flag.String("sock", vm.DefaultVMSocket, "Unix domain socket path for VM service")
	systemSock := flag.String("system-sock", runtime.DefaultSystemSocket, "System service Unix socket path")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage service Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE events")
	runDir := flag.String("run-dir", vm.DefaultVMRunDir, "Runtime directory for VM sockets and PID files")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-vm os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	mgr := vm.NewManager(*systemSock, *storageSock, *gatewaySock, *runDir)
	bootCtx, cancelBoot := context.WithCancel(context.Background())
	defer cancelBoot()
	go mgr.Bootstrap(bootCtx)

	httpSrv := &http.Server{
		Handler:           mgr.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-vm failed to listen on %s: %v", *sock, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("puqnas-vm starting on UDS %s", *sock)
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
			log.Fatalf("puqnas-vm server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-vm received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}
}
