//go:build darwin

package admit

import (
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Host samples the machine with sysctl and vm_stat.
func Host() (Sample, error) {
	s := Sample{Cores: runtime.NumCPU(), Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}
	out, err := exec.Command("sysctl", "-n", "hw.ncpu", "hw.memsize", "vm.loadavg").Output()
	if err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) >= 1 {
			if n, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil && n > 0 {
				s.Cores = n
			}
		}
		if len(lines) >= 2 {
			if n, err := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64); err == nil {
				s.MemTotalKB = n / 1024
			}
		}
		if len(lines) >= 3 {
			f := strings.Fields(strings.Trim(strings.TrimSpace(lines[2]), "{}"))
			if len(f) > 0 {
				if v, err := strconv.ParseFloat(f[0], 64); err == nil {
					s.Load1 = v
				}
			}
		}
	}
	if out, err := exec.Command("vm_stat").Output(); err == nil {
		s.MemAvailableKB = parseVMStat(string(out))
	}
	return s, nil
}

var pageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)

// parseVMStat returns (free + inactive pages) x page size in KB, or -1.
func parseVMStat(out string) int64 {
	page := int64(4096)
	if m := pageSizeRe.FindStringSubmatch(out); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			page = n
		}
	}
	var pages int64
	found := false
	for _, line := range strings.Split(out, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok || (key != "Pages free" && key != "Pages inactive") {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(val), "."), 10, 64); err == nil {
			pages += n
			found = true
		}
	}
	if !found {
		return -1
	}
	return pages * page / 1024
}
