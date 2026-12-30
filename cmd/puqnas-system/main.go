// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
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
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/version"
)

func parsePowerCLIInvocation(invokedAs string, args []string) (string, bool) {
	switch invokedAs {
	case "reboot":
		return "reboot", true
	case "poweroff", "halt":
		return "poweroff", true
	case "shutdown":
		mode := "poweroff"
		for _, a := range args {
			if a == "-r" || strings.HasPrefix(a, "-r") {
				mode = "reboot"
			}
		}
		return mode, true
	}
	return "", false
}

func main() {
	if mode, ok := parsePowerCLIInvocation(filepath.Base(os.Args[0]), os.Args[1:]); ok {
		runtime.ExecuteCleanHostShutdown("/mnt/md0", mode)
		return
	}

	md0Dir := flag.String("md0", "/mnt/md0", "Mounted read-only md0 system directory")
	slot := flag.String("slot", "", "Active boot slot (auto-detected from /proc/cmdline when empty)")
	sock := flag.String("sock", runtime.DefaultSystemSocket, "Unix domain socket path for system service")
	supervisorSock := flag.String("supervisor-sock", supervisor.DefaultSupervisorSocket, "Supervisor Unix socket path")
	gatewaySock := flag.String("gateway-sock", "/run/puqnas/sockets/gateway.sock", "Gateway Unix socket path for SSE event forwarding")
	storageSock := flag.String("storage-sock", "/run/puqnas/sockets/storage.sock", "Storage Unix socket path for power preflight")
	vmSock := flag.String("vm-sock", "/run/puqnas/sockets/vm.sock", "Virtual Machine service Unix socket path for power preflight")
	appsSock := flag.String("apps-sock", "/run/puqnas/sockets/apps.sock", "Apps / Container Manager service Unix socket path for Remote Storage sync")
	coreSock := flag.String("core-sock", "", "Deprecated alias for -storage-sock")
	powerExec := flag.String("power-exec", "", "Execute clean host shutdown/reboot (reboot | poweroff) and exit")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *powerExec != "" {
		mode := strings.ToLower(strings.TrimSpace(*powerExec))
		if mode != "reboot" {
			mode = "poweroff"
		}
		runtime.ExecuteCleanHostShutdown(*md0Dir, mode)
		return
	}

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-system os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	if os.Geteuid() == 0 {
		rep := system.ApplyKernelTuning(system.DefaultTuningOptions())
		log.Printf("puqnas-system kernel tuning applied (profile=%s applied=%d skipped=%d errors=%d nofile=%d/%d)",
			rep.Profile, rep.AppliedCount, rep.SkippedCount, rep.ErrorCount, rep.RlimitNofileSoft, rep.RlimitNofileHard)
	}

	rt := runtime.NewManager(*md0Dir, *slot)
	srv := api.NewSystemServiceServer(rt)
	if *supervisorSock != "" {
		srv.SetSupervisorClient(supervisor.NewClient(*supervisorSock))
	}
	if *gatewaySock != "" {
		srv.SetEventForwarder(*gatewaySock)
	}
	if *vmSock != "" {
		srv.SetVMSocket(*vmSock)
	}
	if *appsSock != "" {
		srv.SetAppsSocket(*appsSock)
	}
	resolvedStorageSock := *storageSock
	if *coreSock != "" {
		resolvedStorageSock = *coreSock
	}
	if resolvedStorageSock != "" {
		storageClient := svc.NewUnixHTTPClient(resolvedStorageSock, 3*time.Second)
		startupStorageClient := svc.NewUnixHTTPClient(resolvedStorageSock, 1200*time.Millisecond)
		startupAppsClient := svc.NewUnixHTTPClient("/run/puqnas/sockets/apps.sock", 1200*time.Millisecond)
		var startupVMClient *http.Client
		if *vmSock != "" {
			startupVMClient = svc.NewUnixHTTPClient(*vmSock, 1200*time.Millisecond)
		}
		rt.SetStartupStatusProbe(func() (bool, string) {
			probeOne := func(client *http.Client, sockPath, endpoint, startingMsg string) (bool, string) {
				if _, err := os.Stat(sockPath); err != nil {
					return false, ""
				}
				req, err := http.NewRequest(http.MethodGet, endpoint, nil)
				if err != nil {
					return false, ""
				}
				res, err := client.Do(req)
				if err != nil {
					return true, startingMsg
				}
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode != http.StatusOK {
					return false, ""
				}
				var st struct {
					Initializing bool   `json:"initializing"`
					Phase        string `json:"phase"`
				}
				if json.NewDecoder(io.LimitReader(res.Body, 8*1024)).Decode(&st) != nil {
					return false, ""
				}
				return st.Initializing, st.Phase
			}
			checkSupervisorStarting := func(serviceID string) bool {
				if *supervisorSock == "" {
					return false
				}
				lCtx, lCancel := context.WithTimeout(context.Background(), time.Second)
				svcs, serr := supervisor.NewClient(*supervisorSock).ListServices(lCtx)
				lCancel()
				if serr != nil {
					return false
				}
				for _, svcItem := range svcs {
					if svcItem.ID == serviceID && svcItem.Enabled && (svcItem.State == supervisor.StateStarting || svcItem.State == supervisor.StateStopped || svcItem.State == supervisor.StateRunning) {
						return true
					}
				}
				return false
			}
			if _, err := os.Stat(resolvedStorageSock); err != nil {
				if checkSupervisorStarting("storage") {
					return true, "Starting storage service & scanning disks..."
				}
			} else if active, phase := probeOne(startupStorageClient, resolvedStorageSock, "http://unix/internal/v1/storage/startup-status", "Starting storage service..."); active {
				return true, phase
			}
			const appsSockPath = "/run/puqnas/sockets/apps.sock"
			if _, err := os.Stat(appsSockPath); err != nil {
				if checkSupervisorStarting("apps") {
					return true, "Starting Docker Engine & applications..."
				}
			} else if active, phase := probeOne(startupAppsClient, appsSockPath, "http://unix/internal/v1/engine/startup-status", "Starting Docker Engine & applications..."); active {
				return true, phase
			}
			if *vmSock != "" && startupVMClient != nil {
				if _, err := os.Stat(*vmSock); err != nil {
					if checkSupervisorStarting("vm") {
						return true, "Starting Virtual Machine Manager..."
					}
				} else if active, phase := probeOne(startupVMClient, *vmSock, "http://unix/internal/v1/vms/startup-status", "Starting Virtual Machine Manager..."); active {
					return true, phase
				}
			}
			return false, ""
		})
		srv.SetPowerPreflightHook(func() storage.PowerPreflight {
			fallback := storage.PowerPreflight{
				CanPowerAction: true,
				CriticalTasks:  []storage.PowerBlockerTask{},
				WarningTasks:   []storage.PowerBlockerTask{},
			}
			req, err := http.NewRequest(http.MethodGet, "http://unix/internal/v1/power/preflight", nil)
			if err != nil {
				return fallback
			}
			res, err := storageClient.Do(req)
			if err != nil {
				return fallback
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != http.StatusOK {
				return fallback
			}
			var pf storage.PowerPreflight
			if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&pf) != nil {
				return fallback
			}
			if *vmSock != "" {
				vmClient := svc.NewUnixHTTPClient(*vmSock, 3*time.Second)
				if vmReq, verr := http.NewRequest(http.MethodGet, "http://unix/internal/v1/power/preflight", nil); verr == nil {
					if vmRes, verr := vmClient.Do(vmReq); verr == nil {
						defer func() { _ = vmRes.Body.Close() }()
						if vmRes.StatusCode == http.StatusOK {
							var vpf storage.PowerPreflight
							if json.NewDecoder(io.LimitReader(vmRes.Body, 1<<20)).Decode(&vpf) == nil {
								if !vpf.CanPowerAction {
									pf.CanPowerAction = false
								}
								pf.CriticalTasks = append(pf.CriticalTasks, vpf.CriticalTasks...)
								pf.WarningTasks = append(pf.WarningTasks, vpf.WarningTasks...)
							}
						}
					}
				}
			}
			return pf
		})
	}

	ln, err := svc.ListenUnix(*sock, 0o660)
	if err != nil {
		log.Fatalf("puqnas-system failed to listen on %s: %v", *sock, err)
	}

	stopRegional := make(chan struct{})
	defer close(stopRegional)
	go rt.StartRegionalSyncLoop(stopRegional)
	go runtime.StartACPIAndCADPowerListener(stopRegional, *md0Dir)

	errCh := make(chan error, 1)
	go func() {
		st := rt.State("")
		log.Printf("puqnas-system starting on UDS %s (stage=%s slot=%s host=%s)", *sock, st.Stage, st.RunningSlot, st.Hostname)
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
			log.Fatalf("puqnas-system server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("puqnas-system received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("puqnas-system graceful shutdown failed: %v", err)
		}
	}
}
