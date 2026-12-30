//go:build linux

package admit

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Host samples the machine from /proc and the process's own cgroup.
func Host() (Sample, error) { return hostAt("/") }

// hostAt reads the Linux files under root, which tests point at a fixture.
// Every value that cannot be read is -1.
func hostAt(root string) (Sample, error) {
	s := Sample{Cores: runtime.NumCPU(), Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}
	if b, err := os.ReadFile(filepath.Join(root, "proc/loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				s.Load1 = v
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "proc/meminfo")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			key, val, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			f := strings.Fields(val)
			if len(f) == 0 {
				continue
			}
			n, err := strconv.ParseInt(f[0], 10, 64)
			if err != nil {
				continue
			}
			switch key {
			case "MemTotal":
				s.MemTotalKB = n
			case "MemAvailable":
				s.MemAvailableKB = n
			}
		}
	}
	s.CPUPressure10 = readPSI(filepath.Join(root, "proc/pressure/cpu"))
	s.MemPressure10 = readPSI(filepath.Join(root, "proc/pressure/memory"))
	applyCgroup(root, &s)
	return s, nil
}

// readPSI returns the "some avg10" value of a pressure file, or -1.
func readPSI(path string) float64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "some" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg10="); ok {
				if n, err := strconv.ParseFloat(v, 64); err == nil {
					return n
				}
			}
		}
	}
	return -1
}

// applyCgroup lowers the memory figures to the process's cgroup v2 limit.
func applyCgroup(root string, s *Sample) {
	b, err := os.ReadFile(filepath.Join(root, "proc/self/cgroup"))
	if err != nil {
		return
	}
	path := ""
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			path = strings.TrimSpace(p)
		}
	}
	if path == "" {
		return
	}
	dir := filepath.Join(root, "sys/fs/cgroup", filepath.Clean("/"+path))
	maxBytes, ok := readInt(filepath.Join(dir, "memory.max"))
	if !ok {
		return // "max" or missing: no limit
	}
	maxKB := maxBytes / 1024
	if s.MemTotalKB < 0 || maxKB < s.MemTotalKB {
		s.MemTotalKB = maxKB
	}
	if curBytes, ok := readInt(filepath.Join(dir, "memory.current")); ok {
		left := maxKB - curBytes/1024
		if left < 0 {
			left = 0
		}
		if s.MemAvailableKB < 0 || left < s.MemAvailableKB {
			s.MemAvailableKB = left
		}
	}
}

func readInt(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n, err == nil
}
