// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/supervisor"
)

const (
	minDedupWorkerRAMBytes = 64 << 20
	maxDedupWorkerRAMBytes = 2 << 30
	minDedupIndexEntries   = 16384
)

// AdaptiveDedupLimits computes a child GOMEMLIMIT (12% of host RAM, clamped [64 MiB, 2 GiB])
// and proportional hash table cap [16384, 262144].
func AdaptiveDedupLimits(memTotalBytes uint64) (gomemlimitBytes uint64, maxEntries int) {
	if memTotalBytes == 0 {
		return 128 << 20, 65536
	}
	gomemlimitBytes = (memTotalBytes * 12) / 100
	if gomemlimitBytes < minDedupWorkerRAMBytes {
		gomemlimitBytes = minDedupWorkerRAMBytes
	}
	if gomemlimitBytes > maxDedupWorkerRAMBytes {
		gomemlimitBytes = maxDedupWorkerRAMBytes
	}
	scaled := int(memTotalBytes / (32 * 1024))
	if scaled < minDedupIndexEntries {
		scaled = minDedupIndexEntries
	}
	if scaled > maxDedupIndexEntries {
		scaled = maxDedupIndexEntries
	}
	return gomemlimitBytes, scaled
}

type dedupWorkerEvent struct {
	Type   string            `json:"type"` // "progress" | "done" | "error"
	Report VolumeDedupReport `json:"report"`
	Error  string            `json:"error,omitempty"`
}

func runDedupChildWorker(
	ctx context.Context,
	mountPath string,
	onProgress func(VolumeDedupReport),
) (VolumeDedupReport, error) {
	exe, err := os.Executable()
	if err != nil {
		return VolumeDedupReport{}, err
	}
	memTotal := supervisor.ReadHostMemTotalBytes()
	memLimit, _ := AdaptiveDedupLimits(memTotal)

	cmd := exec.CommandContext(ctx, exe, "-worker", "dedup", "-mount-path", mountPath)
	env := os.Environ()
	env = append(env, "GOMEMLIMIT="+strconv.FormatUint(memLimit, 10)+"B")
	cmd.Env = env

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return VolumeDedupReport{}, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return VolumeDedupReport{}, err
	}
	supervisor.ApplyProcessPriority(cmd.Process.Pid, 19, "idle", 7, 800)

	var finalRep VolumeDedupReport
	var workerErr error

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev dedupWorkerEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "progress":
			if onProgress != nil {
				onProgress(ev.Report)
			}
		case "done":
			finalRep = ev.Report
		case "error":
			finalRep = ev.Report
			if ev.Error != "" {
				workerErr = fmt.Errorf("%s", ev.Error)
			}
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return finalRep, ctx.Err()
	}
	if workerErr != nil {
		return finalRep, workerErr
	}
	if waitErr != nil {
		return finalRep, waitErr
	}
	return finalRep, nil
}

// RunMaintenanceWorkerCLI executes short-lived child worker modes (-worker dedup|wipe) and exits.
func RunMaintenanceWorkerCLI(workerKind string, args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch strings.ToLower(strings.TrimSpace(workerKind)) {
	case "dedup":
		fs := flag.NewFlagSet("dedup-worker", flag.ContinueOnError)
		mountPath := fs.String("mount-path", "", "Mounted Btrfs volume path")
		if err := fs.Parse(args); err != nil || strings.TrimSpace(*mountPath) == "" {
			fmt.Fprintln(os.Stderr, "dedup worker requires -mount-path")
			return 2
		}
		enc := json.NewEncoder(os.Stdout)
		lastEmit := time.Now()
		rep, err := executeDirectoryDeduplication(ctx, *mountPath, kernelDedupeFileRange, func(upd VolumeDedupReport) {
			if time.Since(lastEmit) >= 350*time.Millisecond {
				lastEmit = time.Now()
				_ = enc.Encode(dedupWorkerEvent{Type: "progress", Report: upd})
			}
		})
		if err != nil {
			_ = enc.Encode(dedupWorkerEvent{Type: "error", Report: rep, Error: err.Error()})
			return 1
		}
		_ = enc.Encode(dedupWorkerEvent{Type: "done", Report: rep})
		return 0
	case "wipe":
		fs := flag.NewFlagSet("wipe-worker", flag.ContinueOnError)
		target := fs.String("target", "", "Target block device")
		sizeBytes := fs.Uint64("size", 0, "Device size bytes")
		method := fs.String("method", wipeMethodZero, "Wipe method")
		verify := fs.Bool("verify", false, "Verify pass")
		if err := fs.Parse(args); err != nil || strings.TrimSpace(*target) == "" {
			fmt.Fprintln(os.Stderr, "wipe worker requires -target")
			return 2
		}
		verified, err := executeWipeOnTarget(ctx, *target, *sizeBytes, *method, *verify, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wipe error: %v\n", err)
			return 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"verified": verified})
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown worker %q\n", workerKind)
		return 2
	}
}
