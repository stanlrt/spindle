//go:build unix

package jobs

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
)

// hostDirEnv hands a test's host directory to the detached supervisors it
// starts: the test binary re-executed as a supervisor reads it before
// TestMain runs.
const hostDirEnv = "SPINDLE_TEST_HOSTDIR"

func init() {
	if dir := os.Getenv(hostDirEnv); dir != "" && os.Getenv("SPINDLE_TEST_SUPERVISE") == "1" {
		hostDir = func() (string, error) { return dir, nil }
	}
}

// withHostDir points hostDir, here and in detached supervisors, at a temp
// directory and returns it.
func withHostDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := hostDir
	hostDir = func() (string, error) { return dir, nil }
	t.Setenv(hostDirEnv, dir)
	t.Cleanup(func() { hostDir = old })
	return dir
}

// startExclusiveJob starts a detached job holding names; the cleanup stops
// it and checks that no recorded process survived.
func startExclusiveJob(t *testing.T, jobsDir string, names []string, argv ...string) Job {
	t.Helper()
	job, err := StartExclusive(jobsDir, "run-x", "step", argv, jobsDir, "tree-sha", time.Minute, names)
	if err != nil {
		t.Fatalf("StartExclusive: %v", err)
	}
	t.Cleanup(func() { cleanupJob(t, jobsDir, job.ID) })
	return *job
}

func TestValidExclusive(t *testing.T) {
	for _, ok := range []string{"go-heavy", "a.b_c", "9x", "/tmp/go-heavy.lock"} {
		if !ValidExclusive(ok) {
			t.Errorf("ValidExclusive(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "-x", "A", "a/b", "rel/x.lock", "/tmp/../x", strings.Repeat("a", 65)} {
		if ValidExclusive(bad) {
			t.Errorf("ValidExclusive(%q) = true, want false", bad)
		}
	}
	if !ValidExclusive(strings.Repeat("a", 64)) {
		t.Error("ValidExclusive(64 x a) = false, want true")
	}
}

func TestExclusivePath(t *testing.T) {
	dir := withHostDir(t)
	got, err := exclusivePath("lk")
	if err != nil || got != filepath.Join(dir, "exclusive", "lk.lock") {
		t.Errorf("exclusivePath(lk) = %q, %v", got, err)
	}
	if got, err := exclusivePath("/tmp/x.lock"); err != nil || got != "/tmp/x.lock" {
		t.Errorf("exclusivePath(abs) = %q, %v", got, err)
	}
	if _, err := exclusivePath("A"); err == nil {
		t.Error("exclusivePath(A) succeeded, want error")
	}
}

func TestExclusiveSplitInherited(t *testing.T) {
	lock, inh := splitInherited([]string{"b", "a"}, "a,c", true)
	if !slices.Equal(lock, []string{"b"}) || !slices.Equal(inh, []string{"a"}) {
		t.Errorf("alive: lock %v inherited %v, want [b] [a]", lock, inh)
	}
	lock, inh = splitInherited([]string{"b", "a"}, "a,c", false)
	if !slices.Equal(lock, []string{"a", "b"}) || len(inh) != 0 {
		t.Errorf("not alive: lock %v inherited %v, want [a b] []", lock, inh)
	}
}

func TestExclusiveSerializesJobsAndShowsHolder(t *testing.T) {
	withHostDir(t)
	jobsDir := newJobsDir(t)
	marker := filepath.Join(t.TempDir(), "m")
	a := startExclusiveJob(t, jobsDir, []string{"lk"}, "sh", "-c", "sleep 2; echo a >> "+marker)
	waitFor(t, "job A to run", func() bool {
		j, err := Get(jobsDir, a.ID)
		return err == nil && j.PID != 0
	})
	b := startExclusiveJob(t, jobsDir, []string{"lk"}, "sh", "-c", "echo b >> "+marker)
	want := `waiting for exclusive "lk" held by job ` + a.ID
	waitFor(t, "job B to name its holder", func() bool {
		j, err := Get(jobsDir, b.ID)
		return err == nil && strings.Contains(j.QueueReason, want)
	})
	j, _ := Get(jobsDir, b.ID)
	if j.PID != 0 || State(j, time.Now()) != "queued" {
		t.Errorf("job B pid %d state %q while waiting, want 0 and queued", j.PID, State(j, time.Now()))
	}
	waitEnded(t, jobsDir, a.ID)
	waitEnded(t, jobsDir, b.ID)
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "a\nb\n" {
		t.Errorf("marker = %q, %v, want a then b", got, err)
	}
	if j, _ := Get(jobsDir, b.ID); j.QueueReason != "" {
		t.Errorf("queue reason %q after the wait, want empty", j.QueueReason)
	}
}

func TestExclusiveAbsolutePathSharesRawFlock(t *testing.T) {
	withHostDir(t)
	jobsDir := newJobsDir(t)
	lockDir := t.TempDir()
	path := filepath.Join(lockDir, "shared.lock")
	unlock, ok, err := flock.TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock = ok %v, err %v", ok, err)
	}
	t.Cleanup(func() {
		if unlock != nil {
			unlock()
		}
	})
	job := startExclusiveJob(t, jobsDir, []string{path}, "sh", "-c", "exit 0")
	waitFor(t, "job to wait on the raw lock", func() bool {
		j, err := Get(jobsDir, job.ID)
		return err == nil && strings.Contains(j.QueueReason, "held by another process")
	})
	if j, _ := Get(jobsDir, job.ID); j.PID != 0 || j.Ended != nil {
		t.Errorf("job pid %d ended %v while the lock is held, want waiting", j.PID, j.Ended)
	}
	unlock()
	unlock = nil
	waitEnded(t, jobsDir, job.ID)
	if _, err := os.Stat(path + ".holder"); err == nil {
		t.Error("holder note written next to the foreign lock file")
	}
	if _, err := os.Stat(filepath.Join(lockDir, "shared.lock.holder")); err == nil {
		t.Error("shared.lock.holder exists next to the lock file")
	}
}

func TestExclusiveReleasedWhenSupervisorKilled(t *testing.T) {
	t.Run("name", func(t *testing.T) { exclusiveReleasedWhenSupervisorKilled(t, "lk") })
	t.Run("absolute path", func(t *testing.T) {
		exclusiveReleasedWhenSupervisorKilled(t, filepath.Join(t.TempDir(), "x.lock"))
	})
}

func exclusiveReleasedWhenSupervisorKilled(t *testing.T, lock string) {
	withHostDir(t)
	jobsDir := newJobsDir(t)
	a := startExclusiveJob(t, jobsDir, []string{lock}, "sleep", "30")
	var rec Job
	waitFor(t, "job A to run", func() bool {
		j, err := Get(jobsDir, a.ID)
		rec = j
		return err == nil && j.PID != 0
	})
	if procStart(rec.SupervisorPID) != rec.SupervisorStart {
		t.Fatalf("supervisor %d does not match its recorded start", rec.SupervisorPID)
	}
	if err := syscall.Kill(rec.SupervisorPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "supervisor to die", func() bool { return pidGone(rec.SupervisorPID, 50*time.Millisecond) })
	b := startExclusiveJob(t, jobsDir, []string{lock}, "sh", "-c", "exit 0")
	waitEnded(t, jobsDir, b.ID)
}

func TestExclusiveChildDoesNotInheritLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	withHostDir(t)
	jobsDir := newJobsDir(t)
	out := t.TempDir()
	fds, env := filepath.Join(out, "fds"), filepath.Join(out, "env")
	job := startExclusiveJob(t, jobsDir, []string{"b", "a"}, "sh", "-c",
		"ls -l /proc/$$/fd > "+fds+"; echo \"$SPINDLE_EXCLUSIVE\" > "+env)
	waitEnded(t, jobsDir, job.ID)
	got, err := os.ReadFile(fds)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), ".lock") {
		t.Errorf("child holds a lock fd:\n%s", got)
	}
	if e, _ := os.ReadFile(env); strings.TrimSpace(string(e)) != "a,b" {
		t.Errorf("SPINDLE_EXCLUSIVE = %q, want a,b", e)
	}
}

// TestExclusiveCancelledWaitIsStopped runs the supervisor in process on a
// busy lock and cancels it: the job ends stopped with exit 143.
func TestExclusiveCancelledWaitIsStopped(t *testing.T) {
	withHostDir(t)
	jobsDir := newJobsDir(t)
	path := filepath.Join(t.TempDir(), "busy.lock")
	unlock, ok, err := flock.TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock = ok %v, err %v", ok, err)
	}
	defer unlock()
	old := exclusivePoll
	exclusivePoll = 50 * time.Millisecond
	t.Cleanup(func() { exclusivePoll = old })

	self := os.Getpid()
	writeJob(t, jobsDir, Job{
		ID:              "jexcl1",
		Argv:            []string{"sh", "-c", "exit 0"},
		Dir:             jobsDir,
		Started:         time.Now(),
		SupervisorPID:   self,
		SupervisorStart: procStart(self),
		Log:             filepath.Join(jobsDir, "jexcl1.log"),
		Exclusive:       []string{path},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- Supervise(ctx, jobsDir, "jexcl1") }()
	waitFor(t, "job to wait", func() bool {
		j, err := Get(jobsDir, "jexcl1")
		return err == nil && j.QueuedAt != nil
	})
	cancel()
	select {
	case code := <-done:
		if code != stoppedExitCode {
			t.Errorf("Supervise code = %d, want %d", code, stoppedExitCode)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return after cancel")
	}
	j, _ := Get(jobsDir, "jexcl1")
	if !j.Stopped || j.PID != 0 || State(j, time.Now()) != "stopped" {
		t.Errorf("job stopped %v pid %d state %q, want stopped before a child", j.Stopped, j.PID, State(j, time.Now()))
	}
}

func TestExclusiveOpenErrorEndsJob125(t *testing.T) {
	withHostDir(t)
	jobsDir := newJobsDir(t)
	path := filepath.Join(t.TempDir(), "missing-dir", "x.lock")
	job := startExclusiveJob(t, jobsDir, []string{path}, "sh", "-c", "exit 0")
	got := waitEnded(t, jobsDir, job.ID)
	if got.ExitCode == nil || *got.ExitCode != admitDeniedExitCode || !strings.Contains(got.Error, path) {
		t.Errorf("exit %v error %q, want 125 naming %s", got.ExitCode, got.Error, path)
	}
}
