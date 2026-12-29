package httpapi

import (
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

type PanelAccess struct {
	Scope    string `json:"scope"`
	Port     int    `json:"port"`
	LocalURL string `json:"local_url,omitempty"`
}

func ActivePanelAccess(address *net.TCPAddr, container bool) *PanelAccess {
	info := &PanelAccess{Scope: "custom", Port: address.Port}
	if container {
		info.Scope = "container"
		return info
	}
	ip := address.IP
	if ip.IsUnspecified() {
		info.Scope = "network"
		ip = net.IPv4(127, 0, 0, 1)
		if address.IP.To4() == nil {
			ip = net.IPv6loopback
		}
	} else if ip.IsLoopback() {
		info.Scope = "local"
	}
	if info.Scope != "custom" {
		info.LocalURL = "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(address.Port)) + "/"
	}
	return info
}

type systemInfoPayload struct {
	Hostname       string       `json:"hostname"`
	OSName         string       `json:"os_name"`
	KernelArch     string       `json:"kernel_arch"`
	PID            int          `json:"pid"`
	CPUCores       int          `json:"cpu_cores"`
	CPUUsage       float64      `json:"cpu_usage_percent"`
	LoadAvg        string       `json:"load_avg"`
	MemTotalBytes  uint64       `json:"mem_total_bytes"`
	MemUsedBytes   uint64       `json:"mem_used_bytes"`
	MemUsage       float64      `json:"mem_usage_percent"`
	ProcRSSBytes   uint64       `json:"process_memory_bytes"`
	DiskTotalBytes uint64       `json:"disk_total_bytes"`
	DiskUsedBytes  uint64       `json:"disk_used_bytes"`
	DiskFreeBytes  uint64       `json:"disk_free_bytes"`
	UptimeSeconds  int64        `json:"uptime_seconds"`
	DataDir        string       `json:"data_dir"`
	Timezone       string       `json:"timezone"`
	Access         *PanelAccess `json:"access,omitempty"`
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

	dir := dataDir
	if dir == "" {
		dir = "."
	}
	fillMemAndDisk(&info, dir)
	return info
}

func roundPct(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

func registerSystemInfo(router chi.Router, started time.Time, dataDir string, access *PanelAccess) {
	router.Get("/api/v1/system-info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		info := collectSystemInfo(started, dataDir)
		info.Access = access
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": info})
	})
}
