package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/flock"
)

// setUserConfig points the user config at a temporary file holding content;
// empty content writes no file. It returns the file path.
func setUserConfig(t *testing.T, content string) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	path := filepath.Join(xdg, "spindle", "config.toml")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func skipUnsupportedDisk(t *testing.T) {
	t.Helper()
	if _, _, err := FreeDisk(t.TempDir()); errors.Is(err, ErrDiskUnsupported) {
		t.Skip("disk check unsupported on this OS")
	}
}

func TestDiskFloorAllowsExactlyTheFloor(t *testing.T) {
	d := Disk{Mount: "/data", FreeBytes: 2048 * mib, FloorMB: 2048, FloorSource: "default"}
	if d.Below() {
		t.Error("free space exactly at the floor is refused")
	}
	d.FreeBytes--
	if !d.Below() {
		t.Error("one byte under the floor is allowed")
	}
	msg := d.Refusal()
	for _, want := range []string{"/data", "2047 MiB free", "floor of 2048 MiB", "(default)", "machine.min_free_disk_mb"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q lacks %q", msg, want)
		}
	}
}

func TestDiskFloorSource(t *testing.T) {
	setUserConfig(t, "")
	if mb, src, err := DiskFloor(); err != nil || mb != 2048 || src != "default" {
		t.Errorf("no user config: %d %q %v, want 2048 default", mb, src, err)
	}
	path := setUserConfig(t, "[machine]\nmin_free_disk_mb = 300\n")
	if mb, src, err := DiskFloor(); err != nil || mb != 300 || src != path {
		t.Errorf("user config: %d %q %v, want 300 %s", mb, src, err, path)
	}
	setUserConfig(t, "[machine]\nmin_free_disk_mb = 0\n")
	if _, _, err := DiskFloor(); err == nil || !strings.Contains(err.Error(), "must be positive") {
		t.Errorf("zero floor: err %v", err)
	}
}

func TestDiskMountOfOtherFileSystem(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc")
	}
	dev := func(p string) uint64 {
		d, ok := device(p)
		if !ok {
			t.Skipf("cannot stat %s", p)
		}
		return d
	}
	if dev("/proc") == dev("/") {
		t.Skip("/proc is not its own mount here")
	}
	if got := mountPoint("/proc/self/fd"); got != "/proc" {
		t.Errorf("mountPoint(/proc/self/fd) = %q, want /proc", got)
	}
	tmp := t.TempDir()
	if got := mountPoint(tmp); got == "/proc" || !strings.HasPrefix(tmp, got) && !strings.HasPrefix(mustReal(t, tmp), got) {
		t.Errorf("mountPoint(%s) = %q", tmp, got)
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDiskGateStatfsErrorWarns(t *testing.T) {
	skipUnsupportedDisk(t)
	setUserConfig(t, "")
	refuse, warn := diskGate(filepath.Join(t.TempDir(), "missing"))
	if refuse != "" || !strings.Contains(warn, "disk check skipped: statfs") {
		t.Errorf("refuse %q warn %q, want a statfs warning and no refusal", refuse, warn)
	}
}

func TestRunRefusesBelowDiskFloor(t *testing.T) {
	skipUnsupportedDisk(t)
	withHostDir(t)
	repo := newRepoHere(t)
	RegisterRunRoot(nil)
	RegisterStepGuard(nil)
	setUserConfig(t, "[machine]\nmin_free_disk_mb = 1073741824\n") // 1 PiB

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--", "true"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "below the floor of 1073741824 MiB") {
		t.Errorf("stderr %q lacks the floor", errb.String())
	}
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if js, _ := List(dirs[0]); len(js) != 0 {
		t.Errorf("refused run left %d job records", len(js))
	}
}

func TestRunRefusesBadDiskConfig(t *testing.T) {
	withHostDir(t)
	newRepoHere(t)
	RegisterRunRoot(nil)
	RegisterStepGuard(nil)
	setUserConfig(t, "[machine]\nmin_free_disk_mb = -1\n")

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--", "true"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "machine.min_free_disk_mb must be positive, got -1") {
		t.Fatalf("exit %d stderr %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "fix machine.min_free_disk_mb in the user config, then rerun") {
		t.Errorf("config refusal has no next step: %q", errb.String())
	}
}

// A --step run refused by the disk floor starts no job and releases the start
// lock, so the next run of the step can take it.
func TestRunStepRefusalReleasesStartLock(t *testing.T) {
	skipUnsupportedDisk(t)
	withHostDir(t)
	repo := newRepoHere(t)
	RegisterRunRoot(nil)
	RegisterStepGuard(nil)
	setUserConfig(t, "[machine]\nmin_free_disk_mb = 1073741824\n") // 1 PiB
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--step", "s", "--", "true"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "below the floor") {
		t.Errorf("stderr %q lacks the refusal", errb.String())
	}
	if js, _ := List(dirs[0]); len(js) != 0 {
		t.Errorf("refused step left %d job records", len(js))
	}
	unlock, err := flock.Lock(filepath.Join(dirs[0], ".start.lock"), 0)
	if err != nil {
		t.Fatalf("start lock still held after refusal: %v", err)
	}
	unlock()
}
