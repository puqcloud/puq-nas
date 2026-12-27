// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"github.com/puqcloud/puq-nas/internal/system/fancontrol"
)

const (
	shutdownLockPath   = "/run/puqnas-shutdown.lock"
	shutdownMarkerPath = "/run/puqnas-shutting-down"
	supervisorSockPath = "/run/puqnas/supervisor.sock"
)

// ExecuteCleanHostShutdown performs a deterministic full-stack teardown of VMs, Docker/Apps,
// file services, Stage 2 daemons, nested/quota loop mounts, encrypted volumes, LVM/dm-cache,
// data MD RAID arrays, and md0 before rebooting or powering off.
func ExecuteCleanHostShutdown(md0Dir, mode string) {
	if md0Dir == "" {
		md0Dir = "/mnt/md0"
	}

	// Serialize concurrent shutdown triggers so a second caller waits for the first to finish.
	if lf, err := os.OpenFile(shutdownLockPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_EX)
		defer func() {
			_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
			_ = lf.Close()
		}()
	}

	_ = os.WriteFile(shutdownMarkerPath, []byte(mode+"\n"), 0o644)
	log.Printf("puqnas: starting clean host shutdown (mode=%s)", mode)

	// Restore BIOS/BMC hardware fan control immediately so host shutdown never leaves fans throttled.
	fanCtx, fanCancel := context.WithTimeout(context.Background(), 3*time.Second)
	fancontrol.EmergencyRestoreHardwareAuto(fanCtx)
	fanCancel()

	// 1. Trigger scheduled shutdown tasks, VMs, and Docker/Apps gracefully.
	log.Printf("puqnas: shutdown step [1/5] stopping scheduled jobs, VMs, and Docker/Apps")
	triggerShutdownJobsBeforeUnmount()
	stopVMsBeforeUnmount()
	stopAppsAndDockerBeforeUnmount()

	// 2. Stop file services and Stage 2 daemons holding /mnt/volumes/* or vault.luks.
	log.Printf("puqnas: shutdown step [2/5] stopping file services and Stage 2 daemons")
	stopFileServicesBeforeUnmount()
	stopStage2DaemonsBeforeUnmount()

	// 3. Unmount nested mounts, detach data loop devices, terminate lingering volume holders, and unmount /mnt/volumes/*.
	log.Printf("puqnas: shutdown step [3/5] unmounting data mounts and loop devices")
	syncWithTimeout(5 * time.Second)
	unmountAllDataMountsAndLoops(md0Dir)

	// 4. Tear down encrypted swap, LUKS2 volume mappers, LVM/dm-cache, and data MD RAID arrays (never md0).
	log.Printf("puqnas: shutdown step [4/5] tearing down swap, LUKS2, LVM/dm-cache, and MD RAID")
	teardownSwapAndDataStorage()

	// 5. Lock md0 strictly read-only and wait for clean superblock state.
	log.Printf("puqnas: shutdown step [5/5] locking md0 read-only")
	finalizeMD0CleanReadOnly(md0Dir)

	switch mode {
	case "reboot":
		log.Printf("puqnas: clean shutdown complete; executing kernel restart")
		if err := exec.Command("busybox", "reboot", "-f").Run(); err != nil {
			_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
		}
	case "poweroff":
		log.Printf("puqnas: clean shutdown complete; executing kernel poweroff")
		if err := exec.Command("busybox", "poweroff", "-f").Run(); err != nil {
			_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
		}
	}
}

func triggerShutdownJobsBeforeUnmount() {
	sock := "/run/puqnas/sockets/jobs.sock"
	if _, err := os.Stat(sock); err != nil {
		return
	}
	cli := newUnixClient(sock, 8*time.Second)
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/jobs/trigger/shutdown", nil)
	if err == nil {
		if res, derr := cli.Do(req); derr == nil {
			_ = res.Body.Close()
		}
	}
}

func stopAppsAndDockerBeforeUnmount() {
	appsSock := "/run/puqnas/sockets/apps.sock"
	if _, err := os.Stat(appsSock); err == nil {
		cli := newUnixClient(appsSock, 55*time.Second)
		req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/engine/prepare-shutdown", nil)
		if err == nil {
			if res, derr := cli.Do(req); derr == nil {
				_ = res.Body.Close()
			}
		}
	}
	stopDockerBeforeUnmount()
	killRemainingByName([]string{"dockerd", "containerd-shim-runc-v2", "containerd", "docker-proxy"}, 8*time.Second)
}

func stopFileServicesBeforeUnmount() {
	_ = runSimple("", nil, "exportfs", "-au")
	_ = runSimple("", nil, "rpc.nfsd", "0")
	killRemainingByName([]string{"rpc.mountd", "smbd", "nmbd", "vsftpd", "atop"}, 3*time.Second)
}

func syncWithTimeout(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		syscall.Sync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		log.Printf("puqnas: shutdown sync timed out after %s, continuing teardown", timeout)
	}
}

func stopStage2DaemonsBeforeUnmount() {
	stage2Services := []string{"monitor", "files", "storage-maint", "vm", "apps", "jobs", "logs", "storage"}
	if _, err := os.Stat(supervisorSockPath); err == nil {
		cli := newUnixClient(supervisorSockPath, 15*time.Second)
		for _, id := range stage2Services {
			req, rerr := http.NewRequest(http.MethodPost, "http://unix/v1/services/"+id+"/stop", strings.NewReader(`{"force":true}`))
			if rerr == nil {
				req.Header.Set("Content-Type", "application/json")
				if res, derr := cli.Do(req); derr == nil {
					_ = res.Body.Close()
				}
			}
		}
	}
	killRemainingByName([]string{
		"puqnas-monitor",
		"puqnas-files",
		"puqnas-storage-maint",
		"puqnas-vm",
		"puqnas-apps",
		"puqnas-jobs",
		"puqnas-logs",
		"puqnas-storage",
	}, 4*time.Second)
}

func newUnixClient(sockPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func killRemainingByName(names []string, wait time.Duration) {
	var pids []int
	for _, name := range names {
		out, err := exec.Command("pidof", name).Output()
		if err != nil {
			continue
		}
		for _, f := range strings.Fields(string(out)) {
			if pid, pErr := strconv.Atoi(f); pErr == nil && pid > 1 && pid != os.Getpid() {
				pids = append(pids, pid)
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
	if len(pids) == 0 {
		return
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		alive := false
		for _, pid := range pids {
			if syscall.Kill(pid, 0) == nil {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	for _, pid := range pids {
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func unmountAllDataMountsAndLoops(md0Dir string) {
	// Remove the persistent logs symlink so no background logger opens new FDs into @puq-logs during teardown.
	_ = os.Remove("/var/log/puqnas-store")

	// First pass: unmount nested / sub-mounts (Docker, quota vdisk loops, NFS, external, vault, and Quota Volume mounts inside /mnt/volumes/*/*).
	unmountMatchingMounts(func(mnt string) bool {
		if strings.HasPrefix(mnt, "/run/puqnas/docker/") ||
			strings.HasPrefix(mnt, "/var/lib/docker/") ||
			strings.HasPrefix(mnt, "/mnt/puq-docker-vdisks/") ||
			strings.HasPrefix(mnt, "/export/") ||
			strings.HasPrefix(mnt, "/mnt/puq-vms-nfs/") ||
			strings.HasPrefix(mnt, "/mnt/external/") ||
			strings.HasPrefix(mnt, "/mnt/foreign/") ||
			mnt == "/mnt/vault" {
			return true
		}
		if strings.HasPrefix(mnt, "/mnt/volumes/") {
			rel := strings.TrimPrefix(mnt, "/mnt/volumes/")
			return strings.Contains(rel, "/")
		}
		return false
	}, false)

	// Detach any loop devices backed by files inside /mnt/volumes/ or vault.luks (never rootfs.squashfs).
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	cleanupStaleVaultAttachments(filepath.Join(md0Dir, "vault.luks"), "/mnt/vault", noUdevEnv)
	detachDataLoopDevices()

	// Terminate any lingering non-core processes still holding open handles under /mnt/puq-docker-vdisks/ or /mnt/volumes/.
	terminateProcessesHoldingPrefix("/mnt/puq-docker-vdisks/")
	terminateProcessesHoldingPrefix("/mnt/volumes/")
	syncWithTimeout(5 * time.Second)

	// Final pass: cleanly unmount top-level /mnt/volumes/* and /mnt/puq-docker-vdisks/* mounts.
	unmountMatchingMounts(func(mnt string) bool {
		return strings.HasPrefix(mnt, "/mnt/volumes/") ||
			strings.HasPrefix(mnt, "/mnt/puq-docker-vdisks/") ||
			strings.HasPrefix(mnt, "/mnt/puq-vms-nfs/") ||
			strings.HasPrefix(mnt, "/mnt/external/") ||
			strings.HasPrefix(mnt, "/mnt/foreign/")
	}, true)
}

func unmountMatchingMounts(match func(mnt string) bool, allowLazyFallback bool) {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	var targets []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mnt := filepath.Clean(fields[1])
		if match(mnt) {
			targets = append(targets, mnt)
		}
	}
	// Deepest paths first so nested mounts unmount before their parents.
	sort.Slice(targets, func(i, j int) bool {
		if len(targets[i]) != len(targets[j]) {
			return len(targets[i]) > len(targets[j])
		}
		return targets[i] > targets[j]
	})
	if len(targets) > 0 {
		syncWithTimeout(4 * time.Second)
	}
	for _, mnt := range targets {
		unmounted := false
		for i := 0; i < 8; i++ {
			if err := runSimple("", nil, "umount", mnt); err == nil || !isMountPresent("/proc/mounts", mnt) {
				unmounted = true
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !unmounted {
			_ = runSimple("", nil, "mount", "-o", "remount,ro", mnt)
			if allowLazyFallback {
				_ = runSimple("", nil, "umount", "-l", mnt)
			}
		}
	}
}

func detachDataLoopDevices() {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return
	}
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "loop") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join("/sys/block", name, "loop/backing_file"))
		if rerr != nil {
			continue
		}
		bf := filepath.Clean(strings.TrimSpace(string(raw)))
		if strings.HasPrefix(bf, "/mnt/volumes/") || strings.HasPrefix(bf, "/mnt/puq-docker-vdisks/") || strings.HasPrefix(bf, "/mnt/external/") || strings.HasPrefix(bf, "/mnt/puq-vms-nfs/") {
			for i := 0; i < 5; i++ {
				if runSimple("", nil, "losetup", "-d", "/dev/"+name) == nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
}

func terminateProcessesHoldingPrefix(prefix string) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	selfPID := os.Getpid()
	var victims []int
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 1 || pid == selfPID {
			continue
		}
		commRaw, _ := os.ReadFile(filepath.Join("/proc", ent.Name(), "comm"))
		comm := strings.TrimSpace(string(commRaw))
		if comm == "puqnasd" || comm == "puqnas-system" || comm == "puqnas-gateway" {
			continue
		}
		if procHoldsPathPrefix(ent.Name(), prefix) {
			victims = append(victims, pid)
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	if len(victims) == 0 {
		return
	}
	time.Sleep(600 * time.Millisecond)
	for _, pid := range victims {
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func procHoldsPathPrefix(pidStr, prefix string) bool {
	if cwd, err := os.Readlink(filepath.Join("/proc", pidStr, "cwd")); err == nil && strings.HasPrefix(cwd, prefix) {
		return true
	}
	fdDir := filepath.Join("/proc", pidStr, "fd")
	if fds, err := os.ReadDir(fdDir); err == nil {
		for _, fd := range fds {
			if target, err := os.Readlink(filepath.Join(fdDir, fd.Name())); err == nil && strings.HasPrefix(target, prefix) {
				return true
			}
		}
	}
	if maps, err := os.ReadFile(filepath.Join("/proc", pidStr, "maps")); err == nil && strings.Contains(string(maps), prefix) {
		return true
	}
	return false
}

func teardownSwapAndDataStorage() {
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")

	// 1. Deactivate encrypted swap & md1.
	_ = runSimple("", nil, "swapoff", "-a")
	_ = runSimple("", noUdevEnv, "cryptsetup", "close", "puq_swap")
	_ = runSimple("", nil, "mdadm", "--wait-clean", "/dev/md1")
	_ = runSimple("", nil, "mdadm", "--stop", "/dev/md1")

	// 2. Close all LUKS2 data volume mappers (puqvol_* and puq_vault).
	if mappers, err := os.ReadDir("/dev/mapper"); err == nil {
		for _, ent := range mappers {
			name := ent.Name()
			if strings.HasPrefix(name, "puqvol_") || name == "puq_vault" {
				for i := 0; i < 6; i++ {
					if runSimple("", noUdevEnv, "cryptsetup", "close", name) == nil {
						break
					}
					if i >= 4 {
						_ = runSimple("", noUdevEnv, "dmsetup", "remove", "--retry", name)
					}
					time.Sleep(150 * time.Millisecond)
				}
			}
		}
	}

	// 3. Flush dm-cache targets, let dm-raid settle, and deactivate all LVM volume groups cleanly.
	flushActiveDMCacheTargets(noUdevEnv)
	syncWithTimeout(4 * time.Second)
	for i := 0; i < 8; i++ {
		if runSimple("", noUdevEnv, "lvm", "vgchange", "-an", "--force") == nil {
			break
		}
		syncWithTimeout(2 * time.Second)
		time.Sleep(200 * time.Millisecond)
	}

	// 4. Flush buffers, wait clean, and stop all active data MD RAID arrays (never stop md0).
	syncWithTimeout(4 * time.Second)
	for _, mdName := range listActiveMDArraysExceptMD0("/proc/mdstat") {
		devPath := "/dev/" + mdName
		_ = runSimple("", nil, "blockdev", "--flushbufs", devPath)
		_ = runSimple("", nil, "mdadm", "--wait-clean", devPath)
		for i := 0; i < 5; i++ {
			if runSimple("", nil, "mdadm", "--stop", devPath) == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func flushActiveDMCacheTargets(env []string) {
	out, err := exec.Command("dmsetup", "ls", "--target", "cache").Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == "No" {
			continue
		}
		_ = runSimple("", env, "dmsetup", "message", fields[0], "0", "flush")
	}
}

func listActiveMDArraysExceptMD0(mdstatPath string) []string {
	raw, err := os.ReadFile(mdstatPath)
	if err != nil {
		return nil
	}
	var arrays []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		name := strings.TrimSuffix(fields[0], ":")
		if !strings.HasPrefix(name, "md") || name == "md0" {
			continue
		}
		arrays = append(arrays, name)
	}
	// Stop higher-numbered arrays first (e.g. md13..md10)
	sort.Slice(arrays, func(i, j int) bool {
		return arrays[i] > arrays[j]
	})
	return arrays
}

func finalizeMD0CleanReadOnly(md0Dir string) {
	if md0Dir == "" {
		md0Dir = "/mnt/md0"
	}
	md0WriteMu.Lock()
	defer md0WriteMu.Unlock()

	for i := 0; i < 10; i++ {
		syncWithTimeout(3 * time.Second)
		if isMountReadOnly("/proc/mounts", md0Dir) {
			break
		}
		if runSimple("", nil, "mount", "-o", "remount,ro", md0Dir) == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	syncWithTimeout(3 * time.Second)
	_ = runSimple("", nil, "blockdev", "--flushbufs", "/dev/md0")
	_ = runSimple("", nil, "mdadm", "--wait-clean", "/dev/md0")
	_ = runSimple("", nil, "mdadm", "--readonly", "/dev/md0")
	syncWithTimeout(2 * time.Second)
}

// StartACPIAndCADPowerListener disables hard Ctrl+Alt+Del reset (routing CAD to PID 1 SIGINT)
// and monitors Linux /dev/input/event* for physical/ACPI power button presses (KEY_POWER=116),
// including input devices registered dynamically after daemon startup.
func StartACPIAndCADPowerListener(stopCh <-chan struct{}, md0Dir string) {
	if os.Geteuid() != 0 {
		return
	}
	_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_CAD_OFF)

	go func() {
		var mu sync.Mutex
		watched := make(map[string]bool)
		scan := func() {
			evPaths, _ := filepath.Glob("/dev/input/event*")
			for _, evPath := range evPaths {
				mu.Lock()
				already := watched[evPath]
				if !already {
					watched[evPath] = true
				}
				mu.Unlock()
				if already {
					continue
				}
				go func(p string) {
					watchPowerButtonEventDevice(p, stopCh, md0Dir)
					mu.Lock()
					delete(watched, p)
					mu.Unlock()
				}(evPath)
			}
		}
		scan()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				scan()
			}
		}
	}()
}

func watchPowerButtonEventDevice(evPath string, stopCh <-chan struct{}, md0Dir string) {
	f, err := os.Open(evPath)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	go func() {
		<-stopCh
		_ = f.Close()
	}()

	// Linux struct input_event on 64-bit: 16B timeval + 2B type + 2B code + 4B value = 24 bytes.
	var buf [24]byte
	for {
		n, err := f.Read(buf[:])
		if err != nil {
			return
		}
		if n < 24 {
			continue
		}
		evType := binary.LittleEndian.Uint16(buf[16:18])
		evCode := binary.LittleEndian.Uint16(buf[18:20])
		evVal := int32(binary.LittleEndian.Uint32(buf[20:24]))
		// EV_KEY = 0x01, KEY_POWER = 116, value == 1 (key press)
		if evType == 0x01 && evCode == 116 && evVal == 1 {
			log.Printf("puqnas: ACPI power button pressed (%s), initiating clean poweroff", fmt.Sprintf("%s", evPath))
			ExecuteCleanHostShutdown(md0Dir, "poweroff")
			return
		}
	}
}
