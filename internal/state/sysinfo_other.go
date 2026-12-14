//go:build !windows

package state

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

func sysCPUModel() string {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "model name") {
					if parts := strings.SplitN(line, ":", 2); len(parts) == 2 {
						return strings.TrimSpace(parts[1])
					}
				}
			}
		}
	}
	return ""
}

func sysPhysicalCores(logical int) int { return logical }

func sysRAMBytes() (total, available uint64) {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				kb, err := strconv.ParseUint(fields[1], 10, 64)
				if err != nil {
					continue
				}
				switch fields[0] {
				case "MemTotal:":
					total = kb * 1024
				case "MemAvailable:":
					available = kb * 1024
				}
			}
		}
	}
	return total, available
}

func sysUptimeSec() float64 {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/uptime"); err == nil {
			fields := strings.Fields(string(data))
			if len(fields) > 0 {
				if v, err := strconv.ParseFloat(fields[0], 64); err == nil {
					return v
				}
			}
		}
	}
	return 0
}

func windowsBuildNumber() (uint32, string) { return 0, "" }
