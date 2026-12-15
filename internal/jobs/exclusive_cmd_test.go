//go:build unix

package jobs

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
)

func TestRunExclusiveFlagRejectsRelative(t *testing.T) {
	repo := newRepoHere(t)
	var out, errb bytes.Buffer
	args := []string{"--exclusive", "ok-name", "--exclusive", "rel/x.lock", "--", "true"}
	if code := runMain(context.Background(), args, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, errb.String())
	}
	want := `spindle run: exclusive "rel/x.lock": want a name of 1-64 characters of [a-z0-9._-] or an absolute path` + "\n"
	if errb.String() != want {
		t.Errorf("stderr = %q, want %q", errb.String(), want)
	}
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if js, err := List(d); err != nil || len(js) != 0 {
			t.Errorf("jobs in %s = %v, %v; want none", d, js, err)
		}
	}
}

func TestJobsListsExclusive(t *testing.T) {
	repo := newRepoHere(t)
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	writeJob(t, dirs[0], Job{
		ID: "j1", Step: "s", Argv: []string{"true"}, Started: time.Now(),
		Exclusive: []string{"a"}, ExclusiveInherited: []string{"b"},
	})
	var out, errb bytes.Buffer
	if code := jobsMain(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "excl=a,^b") {
		t.Errorf("jobs output lacks excl=a,^b:\n%s", out.String())
	}
}

func TestIdleNoteNamesHeldExclusives(t *testing.T) {
	got := idleWaitsOn(nil, &Job{Exclusive: []string{"a", "b"}})
	if got != `holds exclusive "a", "b"` {
		t.Errorf("WaitsOn = %q, want no leading separator and %q", got, `holds exclusive "a", "b"`)
	}
	if got := idleWaitsOn(nil, &Job{}); strings.Contains(got, "holds") {
		t.Errorf("WaitsOn = %q for a job with no names", got)
	}
}

func TestJobsJSONCarriesExclusive(t *testing.T) {
	repo := newRepoHere(t)
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	writeJob(t, dirs[0], Job{
		ID: "j1", Step: "s", Argv: []string{"true"}, Started: time.Now(),
		Exclusive: []string{"a"}, ExclusiveInherited: []string{"b"},
	})
	var out, errb bytes.Buffer
	if code := jobsMain(context.Background(), []string{"--json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	for _, want := range []string{`"exclusive": [`, `"exclusive_inherited": [`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("jobs --json lacks %s:\n%s", want, out.String())
		}
	}
}

func TestRunExclusiveFlagRepeats(t *testing.T) {
	withHostDir(t)
	repo := newRepoHere(t)
	var out, errb bytes.Buffer
	args := []string{"--exclusive", "a", "--exclusive", "b", "--", "true"}
	if code := runMain(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs = %v, %v; want one", js, err)
	}
	t.Cleanup(func() { cleanupJob(t, dirs[0], js[0].ID) })
	if got := strings.Join(js[0].Exclusive, ","); got != "a,b" {
		t.Errorf("Exclusive = %q, want a,b", got)
	}
}

// TestRunExclusivePathWaitsForRawFlock pins that `spindle run --exclusive
// <absolute path>` and the flock(1) tool share one lock: the job queues while
// `flock <path> sleep` holds it, and runs once the tool exits.
func TestRunExclusivePathWaitsForRawFlock(t *testing.T) {
	bin, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock(1) not installed")
	}
	withHostDir(t)
	repo := newRepoHere(t)
	path := filepath.Join(t.TempDir(), "x.lock")
	// The holder sleeps until the test kills it, so the job is queued for as
	// long as the test needs; no fixed delay races the queueing.
	holder := exec.Command(bin, path, "sleep", "3600")
	holder.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := holder.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = holder.Wait()
	})
	waitFor(t, "flock(1) to hold the lock", func() bool {
		unlock, ok, err := flock.TryLock(path)
		if ok {
			unlock()
		}
		return err == nil && !ok
	})

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--exclusive", path, "--", "true"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs = %v, %v; want one", js, err)
	}
	id := js[0].ID
	t.Cleanup(func() { cleanupJob(t, dirs[0], id) })
	waitFor(t, "job to wait on the raw flock", func() bool {
		j, err := Get(dirs[0], id)
		return err == nil && strings.Contains(j.QueueReason, "held by another process")
	})
	if j, _ := Get(dirs[0], id); j.PID != 0 || j.Ended != nil {
		t.Errorf("job pid %d ended %v while flock(1) holds the lock, want waiting", j.PID, j.Ended)
	}
	// Kill the holder's group by its pid: flock(1) and its sleep go, the lock
	// is freed, and the queued job starts. The kill ends the holder, so its
	// exit status is not checked.
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill flock(1) holder: %v", err)
	}
	_ = holder.Wait()
	if j := waitEnded(t, dirs[0], id); j.ExitCode == nil || *j.ExitCode != 0 {
		t.Errorf("job exit %v after the lock was freed, want 0", j.ExitCode)
	}
}
