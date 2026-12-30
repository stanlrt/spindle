//go:build linux

package admit

import (
	"path/filepath"
	"testing"
)

func TestFloorEarlyoom(t *testing.T) {
	total := 8 * gb
	s := Sample{MemTotalKB: total}
	t.Run("earlyoom -m 15", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/100/comm"), "bash\n")
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x0015,10\x00-r\x0060\x00")
		want := total*15/100 + 256*1024
		if got := floorAt(root, s); got != want {
			t.Fatalf("floor = %d, want %d", got, want)
		}
	})
	t.Run("earlyoom no -m", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-r\x0060\x00")
		want := total*10/100 + 256*1024
		if got := floorAt(root, s); got != want {
			t.Fatalf("floor = %d, want %d", got, want)
		}
	})
	t.Run("earlyoom -M only and both", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-M\x00500000,300000\x00")
		if got, want := floorAt(root, s), int64(500000+256*1024); got != want {
			t.Fatalf("-M only: floor = %d, want %d", got, want)
		}
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x0015\x00-M\x00500000\x00")
		if got, want := floorAt(root, s), int64(500000+256*1024); got != want {
			t.Fatalf("lower of both: floor = %d, want %d", got, want)
		}
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x005\x00-M2000000\x00")
		if got, want := floorAt(root, s), total*5/100+256*1024; got != want {
			t.Fatalf("pct lower: floor = %d, want %d", got, want)
		}
	})
}

func TestOOMThresholdLinuxOnlyFile(t *testing.T) {
	if _, ok := oomThreshold(t.TempDir()); ok {
		t.Fatal("empty root: want not ok")
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
	writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x0015,10\x00")
	th, ok := oomThreshold(root)
	if !ok {
		t.Fatal("earlyoom running: want ok")
	}
	if th.percent != 15 || th.sizeKB != -1 {
		t.Fatalf("threshold = %+v, want percent 15, sizeKB -1", th)
	}
}
