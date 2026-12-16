package analytics

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// SystemMonitorMetrics matches the payload returned by GET /api/system/monitor.
type SystemMonitorMetrics struct {
	CPU    float64 `json:"cpu"`
	Memory float64 `json:"memory"`
	Disk   float64 `json:"disk"`
}

type cpuSample struct {
	mu        sync.Mutex
	hasPrev   bool
	prevIdle  uint64
	prevTotal uint64
}

var globalCPUSample cpuSample

// ReadSystemMonitor collects host/container CPU, Memory, and root Disk utilization percentages
// using zero external dependencies (/proc on Linux, syscall.Statfs on POSIX).
func ReadSystemMonitor() SystemMonitorMetrics {
	return SystemMonitorMetrics{
		CPU:    round1(readCPUPercent()),
		Memory: round1(readMemoryPercent()),
		Disk:   round1(readDiskPercent("/")),
	}
}

func readCPUPercent() float64 {
	if raw, err := os.ReadFile("/proc/stat"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "cpu ") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 5 {
				break
			}
			var total, idle uint64
			for i := 1; i < len(fields); i++ {
				v, pErr := strconv.ParseUint(fields[i], 10, 64)
				if pErr != nil {
					continue
				}
				total += v
				if i == 4 || i == 5 { // idle + iowait
					idle += v
				}
			}
			globalCPUSample.mu.Lock()
			defer globalCPUSample.mu.Unlock()
			if globalCPUSample.hasPrev && total > globalCPUSample.prevTotal {
				dt := total - globalCPUSample.prevTotal
				di := uint64(0)
				if idle > globalCPUSample.prevIdle {
					di = idle - globalCPUSample.prevIdle
				}
				globalCPUSample.prevIdle = idle
				globalCPUSample.prevTotal = total
				if dt > 0 {
					busy := float64(dt-minUint64(dt, di)) / float64(dt) * 100.0
					return clampPercent(busy)
				}
			}
			globalCPUSample.prevIdle = idle
			globalCPUSample.prevTotal = total
			globalCPUSample.hasPrev = true
			break
		}
	}
	// Fallback: 1-minute load average normalized by logical CPU count when /proc/loadavg exists.
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if load1, pErr := strconv.ParseFloat(fields[0], 64); pErr == nil {
				cpus := float64(runtime.NumCPU())
				if cpus < 1 {
					cpus = 1
				}
				return clampPercent((load1 / cpus) * 100.0)
			}
		}
	}
	return 0
}

func readMemoryPercent() float64 {
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		var memTotal, memAvailable, memFree, buffers, cached uint64
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) != 2 {
				continue
			}
			key := strings.TrimSpace(parts[0])
			valFields := strings.Fields(parts[1])
			if len(valFields) == 0 {
				continue
			}
			val, pErr := strconv.ParseUint(valFields[0], 10, 64)
			if pErr != nil {
				continue
			}
			switch key {
			case "MemTotal":
				memTotal = val
			case "MemAvailable":
				memAvailable = val
			case "MemFree":
				memFree = val
			case "Buffers":
				buffers = val
			case "Cached":
				cached = val
			}
		}
		if memTotal > 0 {
			avail := memAvailable
			if avail == 0 {
				avail = memFree + buffers + cached
			}
			if avail > memTotal {
				avail = memTotal
			}
			return clampPercent(float64(memTotal-avail) / float64(memTotal) * 100.0)
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	if m.Sys > 0 {
		return clampPercent(float64(m.Alloc) / float64(m.Sys) * 100.0)
	}
	return 0
}

func readDiskPercent(path string) float64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	total := uint64(st.Blocks)
	avail := uint64(st.Bavail)
	if total == 0 {
		return 0
	}
	if avail > total {
		avail = total
	}
	return clampPercent(float64(total-avail) / float64(total) * 100.0)
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func minUint64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}
