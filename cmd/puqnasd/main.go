// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/version"
	"github.com/puqcloud/puq-nas/internal/webui"
)

func main() {
	addr := flag.String("addr", api.DefaultAddr, "HTTPS listen address")
	md0Dir := flag.String("md0", "/mnt/md0", "Mounted read-only md0 system directory")
	slot := flag.String("slot", "", "Active boot slot (auto-detected from /proc/cmdline when empty)")
	httpOnly := flag.Bool("http-only", false, "Serve plaintext HTTP instead of TLS (development only)")
	servicesDir := flag.String("services-dir", "/etc/puqnas/services.d", "Directory containing service JSON manifests")
	supervisorSock := flag.String("supervisor-sock", supervisor.DefaultSupervisorSocket, "Supervisor control socket path")
	logDir := flag.String("log-dir", "/var/log/puqnas", "Directory for rotated supervised service logs")
	standalone := flag.Bool("standalone", false, "Run core API server directly in-process without supervisor")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnasd os=%s boot=%s commit=%s date=%s\n",
			info.OSVersion, info.BootVersion, info.Commit, info.BuildDate)
		return
	}

	if *standalone {
		runStandalone(*addr, *md0Dir, *slot, *httpOnly)
		return
	}

	manifests, err := loadOrDefaultManifests(*servicesDir)
	if err != nil {
		log.Fatalf("puqnasd failed to load service manifests: %v", err)
	}
	manifests = injectServiceRuntimeArgs(manifests, *addr, *md0Dir, *slot, *httpOnly, *supervisorSock)

	mgr, err := supervisor.NewManager(manifests, *logDir)
	if err != nil {
		log.Fatalf("puqnasd failed to initialize supervisor: %v", err)
	}

	srv, err := supervisor.NewServer(mgr, *supervisorSock)
	if err != nil {
		log.Fatalf("puqnasd failed to start supervisor socket %s: %v", *supervisorSock, err)
	}
	srv.Start()
	log.Printf("puqnasd supervisor started (services=%d sock=%s)", len(manifests), *supervisorSock)

	if os.Geteuid() == 0 {
		if soft, hard, limErr := system.ApplyProcessLimitsFromEnv(); limErr != nil {
			log.Printf("puqnasd process limit warning: %v", limErr)
		} else {
			log.Printf("puqnasd RLIMIT_NOFILE raised to soft=%d hard=%d", soft, hard)
		}
	}

	if err := mgr.StartStage(1); err != nil {
		log.Fatalf("puqnasd failed to start stage 1 services: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("puqnasd supervisor received signal %s, shutting down services", sig)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mgr.ShutdownAll(ctx)
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("puqnasd supervisor API shutdown error: %v", err)
	}
}

func loadOrDefaultManifests(servicesDir string) ([]supervisor.Manifest, error) {
	if servicesDir != "" {
		if manifests, err := supervisor.LoadManifests(servicesDir); err == nil && len(manifests) > 0 {
			return manifests, nil
		} else if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	enabled := true
	return []supervisor.Manifest{
		{
			ID:            "system",
			Name:          "System & Vault Service",
			Description:   "Stage 1/2 LUKS2 vault unlock, auth sessions, A/B updates, and host power",
			Binary:        resolveServiceBinary("puqnas-system"),
			Stage:         1,
			Critical:      true,
			SocketPath:    runtime.DefaultSystemSocket,
			HealthURL:     "http://unix/healthz",
			RestartPolicy: supervisor.RestartAlways,
			Enabled:       &enabled,
		},
		{
			ID:            "gateway",
			Name:          "Web Gateway & Event Hub",
			Description:   "Public HTTPS ingress, Vue SPA assets, service control API, and SSE event hub",
			Binary:        resolveServiceBinary("puqnas-gateway"),
			Stage:         1,
			Critical:      true,
			DependsOn:     []string{"system"},
			SocketPath:    "/run/puqnas/sockets/gateway.sock",
			HealthURL:     "http://unix/healthz",
			RestartPolicy: supervisor.RestartAlways,
			Enabled:       &enabled,
		},
		{
			ID:            "storage",
			Name:          "Storage & Notifications Engine",
			Description:   "Stage 2 disk, RAID, LVM/LUKS2/Btrfs pools, SSD cache, hot spares, and alerts",
			Binary:        resolveServiceBinary("puqnas-storage"),
			Stage:         2,
			Critical:      false,
			DependsOn:     []string{"system", "gateway"},
			SocketPath:    "/run/puqnas/sockets/storage.sock",
			HealthURL:     "http://unix/healthz",
			RestartPolicy: supervisor.RestartAlways,
			Enabled:       &enabled,
		},
		{
			ID:            "jobs",
			Name:          "Job Queue Service",
			Description:   "Prioritized background task queue, per-target locking, progress, and cancellation",
			Binary:        resolveServiceBinary("puqnas-jobs"),
			Stage:         2,
			Critical:      false,
			DependsOn:     []string{"system", "gateway", "storage"},
			SocketPath:    "/run/puqnas/sockets/jobs.sock",
			HealthURL:     "http://unix/healthz",
			RestartPolicy: supervisor.RestartAlways,
			Enabled:       &enabled,
		},
		{
			ID:            "monitor",
			Name:          "Automation & Monitoring Service",
			Description:   "Periodic storage reconciliation, health alerts, and debounced auto-replacement triggers",
			Binary:        resolveServiceBinary("puqnas-monitor"),
			Stage:         2,
			Critical:      false,
			DependsOn:     []string{"system", "gateway", "storage", "jobs"},
			SocketPath:    "/run/puqnas/sockets/monitor.sock",
			HealthURL:     "http://unix/healthz",
			RestartPolicy: supervisor.RestartAlways,
			Enabled:       &enabled,
		},
	}, nil
}

func resolveServiceBinary(binName string) string {
	candidates := []string{filepath.Join("/usr/libexec/puqnas", binName)}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), binName))
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath(binName); err == nil {
		return p
	}
	return filepath.Join("/usr/libexec/puqnas", binName)
}

func injectServiceRuntimeArgs(manifests []supervisor.Manifest, addr, md0Dir, slot string, httpOnly bool, supervisorSock string) []supervisor.Manifest {
	sockByID := make(map[string]string, len(manifests))
	for _, m := range manifests {
		if m.SocketPath != "" {
			sockByID[m.ID] = m.SocketPath
		}
	}
	systemSock := sockByID["system"]
	if systemSock == "" {
		systemSock = runtime.DefaultSystemSocket
	}
	gatewaySock := sockByID["gateway"]
	if gatewaySock == "" {
		gatewaySock = "/run/puqnas/sockets/gateway.sock"
	}
	storageSock := sockByID["storage"]
	if storageSock == "" {
		storageSock = sockByID["core"]
	}
	if storageSock == "" {
		storageSock = "/run/puqnas/sockets/storage.sock"
	}
	jobsSock := sockByID["jobs"]
	if jobsSock == "" {
		jobsSock = "/run/puqnas/sockets/jobs.sock"
	}
	monitorSock := sockByID["monitor"]
	if monitorSock == "" {
		monitorSock = "/run/puqnas/sockets/monitor.sock"
	}

	for i := range manifests {
		args := append([]string(nil), manifests[i].Args...)
		switch manifests[i].ID {
		case "system":
			if !hasFlagArg(args, "-md0") && md0Dir != "" {
				args = append(args, "-md0", md0Dir)
			}
			if !hasFlagArg(args, "-slot") && slot != "" {
				args = append(args, "-slot", slot)
			}
			if !hasFlagArg(args, "-sock") && manifests[i].SocketPath != "" {
				args = append(args, "-sock", manifests[i].SocketPath)
			}
			if !hasFlagArg(args, "-supervisor-sock") && supervisorSock != "" {
				args = append(args, "-supervisor-sock", supervisorSock)
			}
			if !hasFlagArg(args, "-gateway-sock") {
				args = append(args, "-gateway-sock", gatewaySock)
			}
			if !hasFlagArg(args, "-storage-sock") {
				args = append(args, "-storage-sock", storageSock)
			}
		case "gateway":
			if !hasFlagArg(args, "-addr") && addr != "" {
				args = append(args, "-addr", addr)
			}
			if !hasFlagArg(args, "-md0") && md0Dir != "" {
				args = append(args, "-md0", md0Dir)
			}
			if !hasFlagArg(args, "-http-only") && httpOnly {
				args = append(args, "-http-only")
			}
			if !hasFlagArg(args, "-sock") && manifests[i].SocketPath != "" {
				args = append(args, "-sock", manifests[i].SocketPath)
			}
			if !hasFlagArg(args, "-system-sock") {
				args = append(args, "-system-sock", systemSock)
			}
			if !hasFlagArg(args, "-storage-sock") {
				args = append(args, "-storage-sock", storageSock)
			}
			if !hasFlagArg(args, "-jobs-sock") {
				args = append(args, "-jobs-sock", jobsSock)
			}
			if !hasFlagArg(args, "-monitor-sock") {
				args = append(args, "-monitor-sock", monitorSock)
			}
			if !hasFlagArg(args, "-supervisor-sock") && supervisorSock != "" {
				args = append(args, "-supervisor-sock", supervisorSock)
			}
		case "storage", "core":
			if !hasFlagArg(args, "-md0") && md0Dir != "" {
				args = append(args, "-md0", md0Dir)
			}
			if !hasFlagArg(args, "-sock") && manifests[i].SocketPath != "" {
				args = append(args, "-sock", manifests[i].SocketPath)
			}
			if !hasFlagArg(args, "-system-sock") {
				args = append(args, "-system-sock", systemSock)
			}
			if !hasFlagArg(args, "-gateway-sock") {
				args = append(args, "-gateway-sock", gatewaySock)
			}
		case "jobs":
			if !hasFlagArg(args, "-sock") && manifests[i].SocketPath != "" {
				args = append(args, "-sock", manifests[i].SocketPath)
			}
			if !hasFlagArg(args, "-system-sock") {
				args = append(args, "-system-sock", systemSock)
			}
			if !hasFlagArg(args, "-storage-sock") {
				args = append(args, "-storage-sock", storageSock)
			}
			if !hasFlagArg(args, "-gateway-sock") {
				args = append(args, "-gateway-sock", gatewaySock)
			}
		case "monitor":
			if !hasFlagArg(args, "-sock") && manifests[i].SocketPath != "" {
				args = append(args, "-sock", manifests[i].SocketPath)
			}
			if !hasFlagArg(args, "-system-sock") {
				args = append(args, "-system-sock", systemSock)
			}
			if !hasFlagArg(args, "-storage-sock") {
				args = append(args, "-storage-sock", storageSock)
			}
			if !hasFlagArg(args, "-jobs-sock") {
				args = append(args, "-jobs-sock", jobsSock)
			}
			if !hasFlagArg(args, "-gateway-sock") {
				args = append(args, "-gateway-sock", gatewaySock)
			}
		}
		manifests[i].Args = args
	}
	return manifests
}

func hasFlagArg(args []string, flagName string) bool {
	return slices.Contains(args, flagName)
}

func runStandalone(addr, md0Dir, slot string, httpOnly bool) {
	rt := runtime.NewManager(md0Dir, slot)
	stopRegional := make(chan struct{})
	defer close(stopRegional)
	go rt.StartRegionalSyncLoop(stopRegional)
	staticFS, err := webui.FS()
	if err != nil {
		log.Fatalf("failed to load embedded web UI: %v", err)
	}

	srv := api.NewRuntimeServer(addr, staticFS, rt)
	certPath := filepath.Join(md0Dir, "config", "tls", "server.crt")
	keyPath := filepath.Join(md0Dir, "config", "tls", "server.key")

	errCh := make(chan error, 1)
	go func() {
		st := rt.State("")
		if httpOnly {
			log.Printf("puqnasd starting standalone HTTP on %s (stage=%s slot=%s host=%s)", addr, st.Stage, st.RunningSlot, st.Hostname)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
			close(errCh)
			return
		}

		if _, errC := os.Stat(certPath); errC == nil {
			if _, errK := os.Stat(keyPath); errK == nil {
				log.Printf("puqnasd starting standalone HTTPS on %s using md0 TLS cert (stage=%s slot=%s host=%s)",
					addr, st.Stage, st.RunningSlot, st.Hostname)
				if err := srv.ListenAndServeTLS(certPath, keyPath); err != nil && !errors.Is(err, http.ErrServerClosed) {
					errCh <- err
				}
				close(errCh)
				return
			}
		}

		certPEM, keyPEM, err := installer.GenerateSelfSignedTLS(st.Hostname)
		if err != nil {
			errCh <- fmt.Errorf("generate fallback TLS cert: %w", err)
			close(errCh)
			return
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			errCh <- fmt.Errorf("parse fallback TLS keypair: %w", err)
			close(errCh)
			return
		}
		log.Printf("puqnasd starting standalone HTTPS on %s using ephemeral self-signed TLS cert (stage=%s slot=%s)",
			addr, st.Stage, st.RunningSlot)
		if err := srv.ListenAndServeTLSConfig(&tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pair},
		}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("received signal %s, shutting down", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("graceful shutdown failed: %v", err)
		}
	}
}
