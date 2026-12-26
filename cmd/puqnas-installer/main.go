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
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/api"
	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/fbsplash"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/version"
	"github.com/puqcloud/puq-nas/internal/webui"
)

func main() {
	mode := flag.String("mode", "install", "Installer mode: install, boot-select, or recovery")
	addr := flag.String("addr", api.DefaultAddr, "Web UI listen address")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		info := version.Current()
		fmt.Printf("puqnas-installer os=%s boot=%s commit=%s\n",
			info.OSVersion, info.BootVersion, info.Commit)
		return
	}

	switch *mode {
	case "install":
		runWebMode(*addr, "installer")
	case "boot-select":
		runBootSelectMode()
	case "recovery":
		mountPrimaryMD0ForRecovery("/mnt/md0")
		runWebMode(*addr, "recovery")
	case "fb-splash":
		_ = fbsplash.RenderDefault()
	default:
		log.Fatalf("unknown mode %q: expected 'install', 'boot-select', or 'recovery'", *mode)
	}
}

func runBootSelectMode() {
	info := version.Current()
	err := boot.RunBootSelect("/mnt/boot", "/mnt/md0", info.BootVersion)
	if errors.Is(err, boot.ErrNoSystemFound) {
		os.Exit(10)
	}
	if errors.Is(err, boot.ErrIncompatibleBootUSB) {
		os.Exit(20)
	}
	if err != nil {
		log.Printf("boot-select failed: %v", err)
		os.Exit(1)
	}
}

func mountPrimaryMD0ForRecovery(md0Dir string) {
	preflight := system.CollectPreflight()
	primaryUUID, _ := boot.DiscoverPrimarySystemUUID(preflight.Disks, boot.ExaminePartition)
	if primaryUUID == "" {
		log.Printf("WARNING: no valid PUQ-NAS md0 system array found for recovery")
		return
	}

	staleParts, err := boot.AssembleSystemMD("/dev/md0", 1, primaryUUID, true, preflight.Disks)
	if err != nil {
		log.Printf("WARNING: failed to assemble md0 (%s) for recovery: %v", primaryUUID, err)
		return
	}
	if len(staleParts) > 0 {
		log.Printf("Recovery mode skipped %d stale md0 partition(s): %s", len(staleParts), strings.Join(staleParts, ", "))
	}
	_ = os.MkdirAll(md0Dir, 0o755)
	if err := boot.MountExt4ReadOnlyResilient("/dev/md0", md0Dir); err != nil {
		log.Printf("WARNING: failed to mount md0 for recovery: %v", err)
		return
	}
	log.Printf("Recovery mode assembled and mounted md0 (%s) read-only at %s", primaryUUID, md0Dir)
}

func runWebMode(addr, stage string) {
	info := system.CollectPreflight()
	log.Printf("PUQ-NAS %s UI starting on %s (boot=%s arch=%s ram=%dMiB disks=%d)",
		stage, addr, info.BootVersion, info.Arch, info.TotalRAMMiB, len(info.Disks))
	if info.RAMWarning {
		log.Printf("WARNING: Detected RAM (%d MiB) is below recommended minimum (%d MiB). Stability is not guaranteed.",
			info.TotalRAMMiB, info.MinRAMMiB)
	}
	for _, iface := range info.Interfaces {
		if len(iface.IPv4) > 0 {
			log.Printf("Network interface %s (%s): %v", iface.Name, iface.State, iface.IPv4)
		}
	}

	staticFS, err := webui.FS()
	if err != nil {
		log.Fatalf("failed to load embedded web UI: %v", err)
	}

	srv := api.NewServer(addr, stage, staticFS)
	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("%s web server failed: %v", stage, err)
		}
	case sig := <-sigCh:
		log.Printf("received signal %s, shutting down %s", sig, stage)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Fatalf("%s shutdown failed: %v", stage, err)
		}
	}
}
