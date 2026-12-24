package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
)

type systemInfoPayload struct {
	Hostname       string  `json:"hostname"`
	OSName         string  `json:"os_name"`
	KernelArch     string  `json:"kernel_arch"`
	PID            int     `json:"pid"`
	CPUCores       int     `json:"cpu_cores"`
	CPUUsage       float64 `json:"cpu_usage_percent"`
	LoadAvg        string  `json:"load_avg"`
	MemTotalBytes  uint64  `json:"mem_total_bytes"`
	MemUsedBytes   uint64  `json:"mem_used_bytes"`
	MemUsage       float64 `json:"mem_usage_percent"`
	ProcRSSBytes   uint64  `json:"process_memory_bytes"`
	DiskTotalBytes uint64  `json:"disk_total_bytes"`
	DiskUsedBytes  uint64  `json:"disk_used_bytes"`
	DiskFreeBytes  uint64  `json:"disk_free_bytes"`
	UptimeSeconds  int64   `json:"uptime_seconds"`
	DataDir        string  `json:"data_dir"`
	Timezone       string  `json:"timezone"`
}

var cpuSample struct {
	sync.Mutex
	total, idle uint64
	at          time.Time
}

func readCPUJiffies() (total, idle uint64, ok bool) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	for i, s := range fields[1:] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 3 || i == 4 { // idle + iowait
			idle += v
		}
	}
	return total, idle, true
}

func collectSystemInfo(started time.Time, dataDir string) systemInfoPayload {
	hostname, _ := os.Hostname()
	info := systemInfoPayload{
		Hostname:      hostname,
		OSName:        runtime.GOOS + "/" + runtime.GOARCH,
		KernelArch:    runtime.GOARCH,
		PID:           os.Getpid(),
		CPUCores:      runtime.NumCPU(),
		UptimeSeconds: int64(time.Since(started).Seconds()),
		DataDir:       dataDir,
		Timezone:      time.Local.String(),
	}
	// Linux PRETTY_NAME
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				info.OSName = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`) + " (" + runtime.GOARCH + ")"
				break
			}
		}
	}
	// CPU usage sampled against previous sample (or a 120ms quick sample).
	cpuSample.Lock()
	t0, i0, ok := readCPUJiffies()
	if cpuSample.at.IsZero() || time.Since(cpuSample.at) > 10*time.Second {
		if ok {
			time.Sleep(120 * time.Millisecond)
			t1, i1, ok2 := readCPUJiffies()
			if ok2 && t1 > t0 {
				info.CPUUsage = roundPct(100 * float64((t1-t0)-(i1-i0)) / float64(t1-t0))
			}
		}
	} else if ok {
		dt, di := t0-cpuSample.total, i0-cpuSample.idle
		if dt > 0 {
			info.CPUUsage = roundPct(100 * float64(dt-di) / float64(dt))
		}
	}
	cpuSample.total, cpuSample.idle, cpuSample.at = t0, i0, time.Now()
	cpuSample.Unlock()

	// Load average
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(raw))
		if len(f) >= 3 {
			info.LoadAvg = f[0] + " / " + f[1] + " / " + f[2]
		}
	}

	// Memory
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
	// Process RSS
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", os.Getpid())); err == nil {
		f := strings.Fields(string(raw))
		if len(f) >= 2 {
			pages, _ := strconv.ParseUint(f[1], 10, 64)
			info.ProcRSSBytes = pages * uint64(os.Getpagesize())
		}
	}
	// Disk usage of data directory
	dir := dataDir
	if dir == "" {
		dir = "."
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
	return info
}

func roundPct(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

func registerSystemInfo(router chi.Router, started time.Time, dataDir string) {
	router.Get("/api/v1/system-info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": collectSystemInfo(started, dataDir)})
	})
}
