//go:build linux

package admit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostAt(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "proc/loadavg"), "1.25 0.90 0.50 2/300 12345\n")
	writeFile(t, filepath.Join(root, "proc/meminfo"), "MemTotal:        8000000 kB\nMemFree:  100 kB\nMemAvailable:    5000000 kB\n")
	writeFile(t, filepath.Join(root, "proc/pressure/cpu"), "some avg10=62.50 avg60=10.00 avg300=1.00 total=1\n")
	writeFile(t, filepath.Join(root, "proc/pressure/memory"), "some avg10=3.25 avg60=1.00 avg300=0.00 total=1\nfull avg10=9.00 avg60=0 avg300=0 total=1\n")
	s, err := hostAt(root)
	if err != nil {
		t.Fatal(err)
	}
	if s.Cores < 1 || s.Load1 != 1.25 || s.MemTotalKB != 8000000 || s.MemAvailableKB != 5000000 || s.CPUPressure10 != 62.5 || s.MemPressure10 != 3.25 {
		t.Fatalf("sample = %+v", s)
	}

	t.Run("no PSI", func(t *testing.T) {
		os.RemoveAll(filepath.Join(root, "proc/pressure"))
		s, err := hostAt(root)
		if err != nil {
			t.Fatal(err)
		}
		if s.CPUPressure10 != -1 || s.MemPressure10 != -1 {
			t.Fatalf("sample = %+v", s)
		}
	})
	t.Run("cgroup limit", func(t *testing.T) {
		writeFile(t, filepath.Join(root, "proc/self/cgroup"), "0::/user.slice/job\n")
		cg := filepath.Join(root, "sys/fs/cgroup/user.slice/job")
		writeFile(t, filepath.Join(cg, "memory.max"), "2097152000\n") // 2048000 KB
		writeFile(t, filepath.Join(cg, "memory.current"), "1048576000\n")
		s, err := hostAt(root)
		if err != nil {
			t.Fatal(err)
		}
		if s.MemTotalKB != 2048000 || s.MemAvailableKB != 1024000 {
			t.Fatalf("sample = %+v", s)
		}
		writeFile(t, filepath.Join(cg, "memory.max"), "max\n")
		s, _ = hostAt(root)
		if s.MemTotalKB != 8000000 || s.MemAvailableKB != 5000000 {
			t.Fatalf("max unlimited: %+v", s)
		}
	})
	t.Run("missing files", func(t *testing.T) {
		s, _ := hostAt(t.TempDir())
		if s.Load1 != -1 || s.MemTotalKB != -1 || s.MemAvailableKB != -1 {
			t.Fatalf("sample = %+v", s)
		}
	})
}
