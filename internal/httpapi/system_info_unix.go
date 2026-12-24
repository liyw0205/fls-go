//go:build !windows

package httpapi

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

func fillMemAndDisk(info *systemInfoPayload, dir string) {
	var memInfo syscall.Sysinfo_t
	if err := syscall.Sysinfo(&memInfo); err == nil {
		unit := uint64(memInfo.Unit)
		if unit == 0 {
			unit = 1
		}
		total := memInfo.Totalram * unit
		free := memInfo.Freeram * unit
		info.MemTotalBytes = total
		if total >= free {
			info.MemUsedBytes = total - free
		}
		if total > 0 {
			info.MemUsage = roundPct(100 * float64(info.MemUsedBytes) / float64(total))
		}
	}
	// Override with /proc/meminfo MemAvailable when present (more accurate than freeram).
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		var total, avail uint64
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					total, _ = strconv.ParseUint(f[1], 10, 64)
					total *= 1024
				}
			} else if strings.HasPrefix(line, "MemAvailable:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					avail, _ = strconv.ParseUint(f[1], 10, 64)
					avail *= 1024
				}
			}
		}
		if total > 0 && avail <= total {
			info.MemTotalBytes = total
			info.MemUsedBytes = total - avail
			info.MemUsage = roundPct(100 * float64(info.MemUsedBytes) / float64(total))
		}
	}
	if raw, err := os.ReadFile("/proc/self/statm"); err == nil {
		f := strings.Fields(string(raw))
		if len(f) >= 2 {
			pages, _ := strconv.ParseUint(f[1], 10, 64)
			info.ProcRSSBytes = pages * uint64(os.Getpagesize())
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err == nil {
		total := st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		info.DiskTotalBytes = total
		info.DiskFreeBytes = free
		if total >= free {
			info.DiskUsedBytes = total - free
		}
	}
}
