// SPDX-License-Identifier: GPL-3.0-or-later

package boot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/bundle"
	"github.com/puqcloud/puq-nas/internal/system"
)

// MountExt4ReadOnlyResilient mounts an ext4 block device read-only, automatically replaying a dirty
// journal (rw -> sync -> umount -> ro) or falling back to ro,noload when unclean shutdown occurred.
func MountExt4ReadOnlyResilient(mdDev, mountDir string) error {
	roErr := runSimple("mount", "-o", "ro", "-t", "ext4", mdDev, mountDir)
	if roErr == nil {
		return nil
	}
	fmt.Printf("[PUQ-NAS Boot] Read-only mount on %s failed (%v); attempting ext4 journal recovery...\n", mdDev, roErr)
	_ = runSimple("mdadm", "--readwrite", mdDev)
	if rwErr := runSimple("mount", "-o", "rw", "-t", "ext4", mdDev, mountDir); rwErr == nil {
		syscall.Sync()
		_ = runSimple("umount", mountDir)
		if retryErr := runSimple("mount", "-o", "ro", "-t", "ext4", mdDev, mountDir); retryErr == nil {
			return nil
		}
	}
	if noloadErr := runSimple("mount", "-o", "ro,noload", "-t", "ext4", mdDev, mountDir); noloadErr == nil {
		return nil
	}
	return fmt.Errorf("mount %s: %w", mdDev, roErr)
}

var (
	// ErrNoSystemFound indicates no valid PUQ-NAS md0 array exists on attached disks.
	ErrNoSystemFound = errors.New("no valid PUQ-NAS system array found")
	// ErrIncompatibleBootUSB indicates Boot USB is too old for the installed OS slot.
	ErrIncompatibleBootUSB = errors.New("boot USB version is incompatible with installed OS")
)

// PartitionPath returns the Nth GPT partition device node for a whole disk device.
func PartitionPath(diskDev string, partNum int) string {
	if len(diskDev) > 0 {
		last := diskDev[len(diskDev)-1]
		if last >= '0' && last <= '9' {
			return fmt.Sprintf("%sp%d", diskDev, partNum)
		}
	}
	return fmt.Sprintf("%s%d", diskDev, partNum)
}

// ParseExamineScan extracts UUID and array name from `mdadm --examine --brief` output.
func ParseExamineScan(output string) (uuid, name string, ok bool) {
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "ARRAY ") {
			continue
		}
		var u, n string
		fields := strings.Fields(line)
		for _, field := range fields {
			if strings.HasPrefix(field, "UUID=") {
				u = strings.TrimPrefix(field, "UUID=")
			} else if strings.HasPrefix(field, "name=") {
				n = strings.TrimPrefix(field, "name=")
			}
		}
		if n == "" && len(fields) >= 2 && strings.HasPrefix(fields[1], "/dev/md/") {
			n = strings.TrimPrefix(fields[1], "/dev/md/")
		}
		if u != "" {
			return u, n, true
		}
	}
	return "", "", false
}

// DiscoverPrimarySystemUUID inspects disks in deterministic by-path order,
// returning the UUID of the first valid `puqnas:sys` array and any distinct foreign UUIDs.
func DiscoverPrimarySystemUUID(disks []system.DiskInfo, examineFn func(part string) (string, error)) (primaryUUID string, foreignUUIDs []string) {
	seen := make(map[string]bool)
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		p1 := PartitionPath(d.DevPath, 1)
		out, err := examineFn(p1)
		if err != nil {
			continue
		}
		uuid, name, ok := ParseExamineScan(out)
		if !ok {
			continue
		}
		if name != "" && name != "sys" && name != "puqnas:sys" && !strings.HasSuffix(name, ":sys") {
			continue
		}
		if primaryUUID == "" {
			primaryUUID = uuid
			seen[uuid] = true
			continue
		}
		if !seen[uuid] {
			seen[uuid] = true
			foreignUUIDs = append(foreignUUIDs, uuid)
		}
	}
	return primaryUUID, foreignUUIDs
}

// DiscoverSwapUUID finds the `puqnas:swap` UUID on partition 2 in deterministic by-path order.
func DiscoverSwapUUID(disks []system.DiskInfo, examineFn func(part string) (string, error)) string {
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		p2 := PartitionPath(d.DevPath, 2)
		out, err := examineFn(p2)
		if err != nil {
			continue
		}
		uuid, name, ok := ParseExamineScan(out)
		if !ok {
			continue
		}
		if name == "swap" || name == "puqnas:swap" || strings.HasSuffix(name, ":swap") {
			return uuid
		}
		if name == "" {
			if fullOut, fErr := ExaminePartitionFull(p2); fErr == nil {
				if meta, fOK := ParseExamineFull(p2, fullOut); fOK {
					if meta.Name == "swap" || meta.Name == "puqnas:swap" || strings.HasSuffix(meta.Name, ":swap") {
						return meta.UUID
					}
				}
			}
		}
	}
	return ""
}

// MDMemberMeta holds key superblock metadata parsed from `mdadm --examine`.
type MDMemberMeta struct {
	PartPath    string
	UUID        string
	Name        string
	RaidDevices int
	Events      uint64
}

// ExaminePartition runs `mdadm --examine --brief` on a partition node.
func ExaminePartition(part string) (string, error) {
	if _, err := os.Stat(part); err != nil {
		return "", err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("mdadm", "--examine", "--brief", part)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mdadm examine %s: %w (%s)", part, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// ExaminePartitionFull runs `mdadm --examine` on a partition node and returns full output.
func ExaminePartitionFull(part string) (string, error) {
	if _, err := os.Stat(part); err != nil {
		return "", err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("mdadm", "--examine", part)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mdadm examine %s: %w (%s)", part, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// ParseExamineFull extracts Array UUID, Name, Raid Devices, and Events from full `mdadm --examine` output.
func ParseExamineFull(partPath, output string) (MDMemberMeta, bool) {
	meta := MDMemberMeta{PartPath: partPath}
	for _, rawLine := range strings.Split(output, "\n") {
		idx := strings.IndexByte(rawLine, ':')
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(rawLine[:idx])
		val := strings.TrimSpace(rawLine[idx+1:])
		switch key {
		case "Array UUID":
			if fields := strings.Fields(val); len(fields) > 0 {
				meta.UUID = fields[0]
			}
		case "Name":
			if fields := strings.Fields(val); len(fields) > 0 {
				meta.Name = fields[0]
			}
		case "Raid Devices":
			if fields := strings.Fields(val); len(fields) > 0 {
				if n, err := strconv.Atoi(fields[0]); err == nil {
					meta.RaidDevices = n
				}
			}
		case "Events":
			if fields := strings.Fields(val); len(fields) > 0 {
				if ev, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					meta.Events = ev
				}
			}
		}
	}
	if meta.UUID == "" || meta.RaidDevices <= 0 {
		return MDMemberMeta{}, false
	}
	return meta, true
}

// SelectBestMDMembers inspects partition `partNum` across non-USB, non-RO disks for `targetUUID`,
// picks the winning member cohort by highest Events (tie-break: highest RaidDevices),
// and separates matching up-to-date partitions from stale partitions.
func SelectBestMDMembers(disks []system.DiskInfo, partNum int, targetUUID string, examineFullFn func(part string) (string, error)) (bestParts []string, staleParts []string) {
	bestParts, staleParts, _ = SelectBestMDMembersWithExpected(disks, partNum, targetUUID, examineFullFn)
	return bestParts, staleParts
}

// SelectBestMDMembersWithExpected behaves like SelectBestMDMembers and also returns
// the expected RaidDevices count from the winning superblock cohort.
func SelectBestMDMembersWithExpected(disks []system.DiskInfo, partNum int, targetUUID string, examineFullFn func(part string) (string, error)) (bestParts []string, staleParts []string, expectedRaidDevices int) {
	var members []MDMemberMeta
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		part := PartitionPath(d.DevPath, partNum)
		out, err := examineFullFn(part)
		if err != nil {
			continue
		}
		meta, ok := ParseExamineFull(part, out)
		if !ok || meta.UUID != targetUUID {
			continue
		}
		members = append(members, meta)
	}
	if len(members) == 0 {
		return nil, nil, 0
	}

	var maxEvents uint64
	var bestRaidDevices int
	hasWinner := false
	for _, m := range members {
		if !hasWinner || m.Events > maxEvents || (m.Events == maxEvents && m.RaidDevices > bestRaidDevices) {
			maxEvents = m.Events
			bestRaidDevices = m.RaidDevices
			hasWinner = true
		}
	}

	for _, m := range members {
		if m.RaidDevices == bestRaidDevices && m.Events == maxEvents {
			bestParts = append(bestParts, m.PartPath)
		} else {
			staleParts = append(staleParts, m.PartPath)
		}
	}
	return bestParts, staleParts, bestRaidDevices
}

// WaitForSystemMDCohort polls collectDisksFn until all expected RaidDevices of targetUUID's
// freshest superblock cohort are visible, or until timeout elapses (degraded fallback).
// Returns immediately on the first check with zero sleep when the cohort is already complete.
func WaitForSystemMDCohort(
	initialDisks []system.DiskInfo,
	partNum int,
	targetUUID string,
	timeout time.Duration,
	pollInterval time.Duration,
	collectDisksFn func() []system.DiskInfo,
	examineFullFn func(part string) (string, error),
) []system.DiskInfo {
	bestParts, _, expectedRD := SelectBestMDMembersWithExpected(initialDisks, partNum, targetUUID, examineFullFn)
	if (expectedRD > 0 && len(bestParts) >= expectedRD) || timeout <= 0 {
		return initialDisks
	}
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	disks := initialDisks
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		sleepFor := pollInterval
		if rem := time.Until(deadline); rem < sleepFor {
			sleepFor = rem
		}
		if sleepFor > 0 {
			time.Sleep(sleepFor)
		}
		disks = collectDisksFn()
		bestParts, _, expectedRD = SelectBestMDMembersWithExpected(disks, partNum, targetUUID, examineFullFn)
		if expectedRD > 0 && len(bestParts) >= expectedRD {
			return disks
		}
	}
	return disks
}

// AssembleSystemMD stops `mdDev` and assembles it from the highest-Events coherent cohort for `targetUUID`,
// falling back to `--force` and UUID-based assembly if needed.
func AssembleSystemMD(mdDev string, partNum int, targetUUID string, readOnly bool, disks []system.DiskInfo) (staleParts []string, err error) {
	_ = runSimple("mdadm", "--stop", mdDev)
	bestParts, staleParts := SelectBestMDMembers(disks, partNum, targetUUID, ExaminePartitionFull)

	baseArgs := []string{"--assemble", mdDev}
	if readOnly {
		baseArgs = append(baseArgs, "--readonly")
	}

	if len(bestParts) > 0 {
		args := append(append([]string{}, baseArgs...), "--run")
		args = append(args, bestParts...)
		if err := runSimple("mdadm", args...); err == nil {
			return staleParts, nil
		}
		forceArgs := append(append([]string{}, baseArgs...), "--force", "--run")
		forceArgs = append(forceArgs, bestParts...)
		if err := runSimple("mdadm", forceArgs...); err == nil {
			return staleParts, nil
		} else {
			return staleParts, fmt.Errorf("assemble %s (%s): %w", mdDev, targetUUID, err)
		}
	}

	fallbackArgs := []string{"--assemble", mdDev, "--uuid=" + targetUUID}
	if readOnly {
		fallbackArgs = append(fallbackArgs, "--readonly")
	}
	fallbackArgs = append(fallbackArgs, "--run")
	if err := runSimple("mdadm", fallbackArgs...); err != nil {
		return staleParts, fmt.Errorf("assemble %s (%s): %w", mdDev, targetUUID, err)
	}
	return staleParts, nil
}

// RunBootSelect discovers the primary PUQ-NAS md0 array by physical by-path order,
// verifies boot_version compatibility, updates A/B boot.state, and hands off via kexec.
func RunBootSelect(bootMountDir, md0Dir, currentBootVer string) error {
	startedAt := time.Now()
	const settleBudget = 20 * time.Second
	var preflight system.PreflightInfo
	var primaryUUID string
	var foreignUUIDs []string
	const maxAttempts = 10
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		preflight = system.CollectPreflight()
		if currentBootVer == "" {
			currentBootVer = preflight.BootVersion
		}
		primaryUUID, foreignUUIDs = DiscoverPrimarySystemUUID(preflight.Disks, ExaminePartition)
		if primaryUUID != "" {
			break
		}
		if attempt < maxAttempts {
			fmt.Printf("[PUQ-NAS Boot] Waiting for target disks (attempt %d/%d)...\n", attempt, maxAttempts)
			time.Sleep(2 * time.Second)
		}
	}
	if primaryUUID == "" {
		return ErrNoSystemFound
	}
	if len(foreignUUIDs) > 0 {
		fmt.Printf("[PUQ-NAS Boot] Primary md0 UUID=%s selected; %d foreign system UUID(s) left untouched.\n",
			primaryUUID, len(foreignUUIDs))
	}

	rem := settleBudget - time.Since(startedAt)
	preflight.Disks = WaitForSystemMDCohort(
		preflight.Disks, 1, primaryUUID, rem, 1*time.Second,
		func() []system.DiskInfo { return system.CollectPreflight().Disks },
		ExaminePartitionFull,
	)

	staleParts, err := AssembleSystemMD("/dev/md0", 1, primaryUUID, true, preflight.Disks)
	if err != nil {
		return err
	}
	if len(staleParts) > 0 {
		fmt.Printf("[PUQ-NAS Boot] Skipped %d stale md0 partition(s) during assembly: %s\n",
			len(staleParts), strings.Join(staleParts, ", "))
	}

	if err := os.MkdirAll(md0Dir, 0o755); err != nil {
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return err
	}
	if err := MountExt4ReadOnlyResilient("/dev/md0", md0Dir); err != nil {
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return err
	}

	st, err := ReadBootState(md0Dir)
	if err != nil {
		_ = runSimple("umount", md0Dir)
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return ErrNoSystemFound
	}

	chosenSlot, updated, needsWrite, rolledBack := NextBootDecision(st)
	if rolledBack {
		fmt.Printf("[PUQ-NAS Boot] Auto-rollback triggered: %s -> booting %s\n", updated.LastRollbackReason, chosenSlot)
	}
	if needsWrite {
		_ = runSimple("mdadm", "--readwrite", "/dev/md0")
		if err := runSimple("mount", "-o", "remount,rw", md0Dir); err != nil {
			_ = runSimple("umount", md0Dir)
			_ = runSimple("mdadm", "--stop", "/dev/md0")
			return fmt.Errorf("remount md0 rw for boot.state: %w", err)
		}
		writeErr := AtomicWriteBootState(md0Dir, updated)
		syscall.Sync()
		_ = runSimple("mount", "-o", "remount,ro", md0Dir)
		if writeErr != nil {
			_ = runSimple("umount", md0Dir)
			_ = runSimple("mdadm", "--stop", "/dev/md0")
			return writeErr
		}
	}

	slotDir := filepath.Join(md0Dir, chosenSlot)
	manifestBytes, err := os.ReadFile(filepath.Join(slotDir, "manifest.json"))
	if err != nil {
		_ = runSimple("umount", md0Dir)
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return fmt.Errorf("read %s manifest.json: %w", chosenSlot, err)
	}
	var manifest bundle.Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		_ = runSimple("umount", md0Dir)
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return fmt.Errorf("parse %s manifest.json: %w", chosenSlot, err)
	}

	compat, msg := bundle.CheckBootCompatibility(currentBootVer, manifest.MinBootVersion)
	if compat == bundle.CompatIncompatible {
		printIncompatibleBanner(currentBootVer, manifest.OSVersion, manifest.MinBootVersion, msg)
		_ = runSimple("umount", md0Dir)
		_ = runSimple("mdadm", "--stop", "/dev/md0")
		return ErrIncompatibleBootUSB
	}

	vmlinuz := filepath.Join(slotDir, "vmlinuz")
	initrd := filepath.Join(slotDir, "initrd.img")
	cmdline := fmt.Sprintf("console=ttyS0,115200n8 console=tty0 puqnas.slot=%s puqnas.sys_uuid=%s puqnas.boot_ver=%s transparent_hugepage=madvise nvme_core.default_ps_max_latency_us=0 usbcore.autosuspend=-1 intel_iommu=on amd_iommu=on iommu=pt kvm.ignore_msrs=1 kvm.report_ignored_msrs=0 panic=10",
		chosenSlot, primaryUUID, currentBootVer)

	fmt.Printf("[PUQ-NAS Boot] Loading slot=%s (os=%s, uuid=%s) via kexec...\n", chosenSlot, manifest.OSVersion, primaryUUID)
	if err := runSimple("kexec", "-l", vmlinuz, "--initrd="+initrd, "--append="+cmdline); err != nil {
		if errFile := runSimple("kexec", "-s", "-l", vmlinuz, "--initrd="+initrd, "--append="+cmdline); errFile != nil {
			_ = runSimple("umount", md0Dir)
			_ = runSimple("mdadm", "--stop", "/dev/md0")
			return fmt.Errorf("kexec load failed: %w (file load: %v)", err, errFile)
		}
	}

	_ = runSimple("umount", md0Dir)
	_ = runSimple("mdadm", "--stop", "/dev/md0")
	if bootMountDir != "" {
		_ = runSimple("umount", bootMountDir)
	}
	syscall.Sync()

	fmt.Printf("[PUQ-NAS Boot] Executing kexec handoff into %s...\n", chosenSlot)
	if err := runSimple("kexec", "-e"); err != nil {
		return fmt.Errorf("kexec execute: %w", err)
	}
	return nil
}

func printIncompatibleBanner(currentBoot, osVer, requiredBoot, detail string) {
	banner := fmt.Sprintf(
		"\n========================================================================\n"+
			"  PUQ-NAS BOOT BLOCKED: INCOMPATIBLE BOOT USB\n"+
			"------------------------------------------------------------------------\n"+
			"  Installed OS version  : %s\n"+
			"  Current Boot USB      : %s\n"+
			"  Required Boot USB     : >= %s\n"+
			"  Detail                : %s\n"+
			"========================================================================\n",
		osVer, currentBoot, requiredBoot, detail,
	)
	for _, dev := range []string{"/dev/tty0", "/dev/ttyS0"} {
		if f, err := os.OpenFile(dev, os.O_WRONLY, 0); err == nil {
			_, _ = f.WriteString(banner)
			_ = f.Close()
		}
	}
	fmt.Print(banner)
}

func runSimple(name string, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
