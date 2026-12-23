// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const (
	linuxSysIOPrioSet   = 251 // amd64 __NR_ioprio_set
	ioprioWhoProcess    = 1
	ioprioClassRT       = 1
	ioprioClassBE       = 2
	ioprioClassIdle     = 3
	minGOMEMLIMITBytes  = 64 << 20
)

// ApplyProcessPriority best-effort applies CPU nice, Linux ionice, and /proc/<pid>/oom_score_adj to pid.
func ApplyProcessPriority(pid int, nice int, ioClass string, ioPrio int, oomAdj int) {
	if pid <= 0 {
		return
	}
	if nice != 0 {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice)
	}
	ioClass = strings.ToLower(strings.TrimSpace(ioClass))
	if ioClass != "" {
		var classVal int
		data := ioPrio
		if data < 0 {
			data = 0
		}
		if data > 7 {
			data = 7
		}
		switch ioClass {
		case "realtime":
			classVal = ioprioClassRT
		case "best-effort":
			classVal = ioprioClassBE
		case "idle":
			classVal = ioprioClassIdle
			data = 7
		}
		if classVal != 0 {
			ioprio := (classVal << 13) | data
			_, _, _ = syscall.Syscall(linuxSysIOPrioSet, uintptr(ioprioWhoProcess), uintptr(pid), uintptr(ioprio))
		}
	}
	if oomAdj != 0 {
		p := fmt.Sprintf("/proc/%d/oom_score_adj", pid)
		_ = os.WriteFile(p, []byte(strconv.Itoa(oomAdj)), 0o644)
	}
}

// ResolveGOMEMLIMIT computes a GOMEMLIMIT value from an explicit string or host RAM percentage.
func ResolveGOMEMLIMIT(explicit string, pct int) string {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		return explicit
	}
	if pct <= 0 || pct > 90 {
		return ""
	}
	total := ReadHostMemTotalBytes()
	if total == 0 {
		return ""
	}
	bytesLimit := (total * uint64(pct)) / 100
	if bytesLimit < minGOMEMLIMITBytes {
		bytesLimit = minGOMEMLIMITBytes
	}
	return strconv.FormatUint(bytesLimit, 10) + "B"
}

// ReadHostMemTotalBytes reads MemTotal from /proc/meminfo in bytes.
func ReadHostMemTotalBytes() uint64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}
