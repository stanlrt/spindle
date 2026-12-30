//go:build unix

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

// testBase holds every job directory the tests create. TestMain removes it.
var testBase string

func TestMain(m *testing.M) {
	// Close every inherited descriptor above stderr in children: the shell
	// that wrapped `go test` in a lock hands it down, and a child that kept it
	// would hold the lock after the test ended.
	for fd := 3; fd < 256; fd++ {
		syscall.CloseOnExec(fd)
	}
	// Supervisor mode: the test binary re-executed by startJob runs Supervise
	// and exits, running no tests. The variable is removed first, so the job's
	// child does not inherit it.
	if os.Getenv("SPINDLE_TEST_SUPERVISE") == "1" {
		n := len(os.Args)
		if n < 3 {
			fmt.Fprintln(os.Stderr, "jobs test: supervise needs <jobs-dir> <id>")
			os.Exit(2)
		}
		os.Unsetenv("SPINDLE_TEST_SUPERVISE")
		// Like the real binary: SIGINT and SIGTERM cancel the context.
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		if os.Getenv("SPINDLE_TEST_ADMIT") == "block" {
			Admit = func(ctx context.Context, j *Job) error {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		if os.Getenv("SPINDLE_TEST_ADMIT") == "scope" {
			Admit = func(ctx context.Context, j *Job) error {
				j.ScopeMode = "on"
				return nil
			}
		}
		code := Supervise(ctx, os.Args[n-2], os.Args[n-1])
		stop()
		os.Exit(code)
	}
	// Lock-holder mode: take the job lock, signal readiness, wait to be killed.
	if path := os.Getenv("SPINDLE_TEST_HOLD_LOCK"); path != "" {
		if _, err := flock.Lock(path, 5*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("SPINDLE_TEST_HOLD_READY"), []byte("ready"), 0o644)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	// Owner mode: print Owner() and exit.
	RegisterOwnerEnv(os.Getenv("SPINDLE_TEST_OWNER_ENV"))
	if os.Getenv("SPINDLE_TEST_PRINT_OWNER") == "1" {
		pid, start := Owner()
		fmt.Printf("%d\n", pid)
		_ = start
		os.Exit(0)
	}
	if os.Getenv("SPINDLE_TEST_MEM") != "" {
		memHolderMain()
	}
	// Scope-stopper mode (Linux, see scope_test.go).
	if os.Getenv("SPINDLE_TEST_KILL_SCOPE") != "" && scopeStopperMain != nil {
		scopeStopperMain()
	}
	base, err := os.MkdirTemp("", "jobs-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testBase = base
	SupervisorCommand = func(jobsDir, id string) (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^$", "--", jobsDir, id)
		cmd.Env = append(os.Environ(), "SPINDLE_TEST_SUPERVISE=1")
		return cmd, nil
	}
	// Nested-starter mode: start a job from inside a job, like a nested
	// `spindle run`, record its id and exit.
	if out := os.Getenv("SPINDLE_TEST_NESTED_OUT"); out != "" {
		job, err := Start(os.Getenv("SPINDLE_TEST_NESTED"), "run-x", "inner",
			[]string{"sleep", os.Getenv("SPINDLE_TEST_NESTED_SLEEP")}, "/", "tree", time.Minute)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.RemoveAll(base)
			os.Exit(1)
		}
		os.WriteFile(out+".tmp", []byte(job.ID), 0o644)
		os.Rename(out+".tmp", out)
		os.RemoveAll(base)
		os.Exit(0)
	}
	// The tests must not see the SPINDLE_* variables of a job that runs
	// `go test` (gap 43): a SPINDLE_JOB or SPINDLE_EXCLUSIVE from the caller
	// would make every Start look nested. The modes above read theirs first.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "SPINDLE_") {
			os.Unsetenv(name)
		}
	}
	// In-process supervisors (tests) must not adopt or reap the test binary's
	// own children; detached supervisors run in another process.
	supervisorAdopts = false
	code := m.Run()
	if leaked := leakedSpawns(); len(leaked) > 0 {
		fmt.Fprintf(os.Stderr, "jobs test: processes the tests started outlived them (killed by recorded pid): %v\n", leaked)
		code = 1
	}
	os.RemoveAll(base)
	os.Exit(code)
}

// scopeStopperMain is set on Linux by scope_test.go.
var scopeStopperMain func()

func newJobsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(testBase, "jobs-")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// startJob starts a job through a real detached supervisor and registers a
// cleanup that stops it and checks that no recorded process survived.
func startJob(t *testing.T, jobsDir string, deadline time.Duration, argv ...string) Job {
	t.Helper()
	job, err := Start(jobsDir, "run-x", "step", argv, jobsDir, "tree-sha", deadline)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { cleanupJob(t, jobsDir, job.ID) })
	return *job
}

// writeJob stores a hand-built record.
func writeJob(t *testing.T, jobsDir string, job Job) {
	t.Helper()
	if err := writeRecord(jobsDir, job); err != nil {
		t.Fatal(err)
	}
}

// waitUntil polls cond for up to limit and reports whether it became true.
func waitUntil(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// cleanupJob stops a job through its recorded PGID, then checks that the
// recorded PIDs and the recorded process group are gone. Only recorded PIDs
// and PGIDs are signalled, and a PID only when its start time still matches.
func cleanupJob(t *testing.T, jobsDir, id string) {
	t.Helper()
	waitUntil(10*time.Second, func() bool {
		j, err := Get(jobsDir, id)
		return err != nil || j.Ended != nil || j.PID != 0
	})
	job, err := Get(jobsDir, id)
	if err != nil {
		t.Errorf("cleanup: read %s: %v", id, err)
		return
	}
	if job.SupervisorPID == os.Getpid() {
		t.Errorf("cleanupJob on in-process job %s would kill the test binary; use checkGroupGone", id)
		return
	}
	if Alive(job) {
		if err := Stop(jobsDir, id); err != nil {
			t.Errorf("cleanup: stop %s: %v", id, err)
		}
	}
	job, _ = Get(jobsDir, id)

	type recorded struct {
		what  string
		pid   int
		start string
	}
	var leaked []string
	for _, r := range []recorded{
		{"child", job.PID, job.ChildStart},
		{"supervisor", job.SupervisorPID, job.SupervisorStart},
	} {
		if r.pid <= 0 || pidGone(r.pid, 5*time.Second) {
			continue
		}
		leaked = append(leaked, fmt.Sprintf("%s pid %d", r.what, r.pid))
		if procStart(r.pid) == r.start {
			_ = syscall.Kill(r.pid, syscall.SIGKILL)
		}
	}
	if job.PGID > 1 && groupAlive(job.PGID) {
		leaked = append(leaked, fmt.Sprintf("process group %d", job.PGID))
		_ = syscall.Kill(-job.PGID, syscall.SIGKILL)
	}
	if len(leaked) > 0 {
		t.Errorf("job %s leaked processes: %s", id, strings.Join(leaked, ", "))
	}
}

// pidGone waits up to limit for pid to stop running. Zombies count as gone.
func pidGone(pid int, limit time.Duration) bool {
	return waitPIDGone(pid, limit)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if !waitUntil(10*time.Second, cond) {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// waitEnded waits for the job's record to show an end and returns it.
func waitEnded(t *testing.T, jobsDir, id string) Job {
	t.Helper()
	var got Job
	waitFor(t, "job "+id+" to end", func() bool {
		j, err := Get(jobsDir, id)
		if err != nil {
			t.Fatal(err)
		}
		got = j
		return j.Ended != nil
	})
	return got
}

// superviseInProcess runs Supervise in a goroutine of this test process, so
// package hooks such as Admit and OnExit apply. The record's supervisor is
// this process, so the test must not call Stop or cleanupJob on it; use
// checkGroupGone.
func superviseInProcess(t *testing.T, jobsDir string, argv []string, budget time.Duration) (string, <-chan int) {
	return superviseInProcessCtx(t, context.Background(), jobsDir, argv, budget)
}

func superviseInProcessCtx(t *testing.T, ctx context.Context, jobsDir string, argv []string, budget time.Duration) (string, <-chan int) {
	t.Helper()
	id := "jin" + strconv.Itoa(len(argv)) + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	self := os.Getpid()
	writeJob(t, jobsDir, Job{
		ID:              id,
		Argv:            argv,
		Dir:             jobsDir,
		Budget:          budget,
		Started:         time.Now(),
		SupervisorPID:   self,
		SupervisorStart: procStart(self),
		Log:             filepath.Join(jobsDir, id+".log"),
	})
	done := make(chan int, 1)
	go func() { done <- Supervise(ctx, jobsDir, id) }()
	return id, done
}

func TestExitCodeRecorded(t *testing.T) {
	jobsDir := newJobsDir(t)
	job := startJob(t, jobsDir, time.Minute, "sh", "-c", "exit 3")
	got := waitEnded(t, jobsDir, job.ID)
	if got.ExitCode == nil || *got.ExitCode != 3 {
		t.Errorf("ExitCode = %v, want 3", got.ExitCode)
	}
	if runtime.GOOS == "linux" && got.PeakRSSKB <= 0 {
		t.Errorf("PeakRSSKB = %d, want > 0", got.PeakRSSKB)
	}
	if got.CPUSeconds < 0 {
		t.Errorf("CPUSeconds = %v, want >= 0", got.CPUSeconds)
	}
	if Alive(got) {
		t.Error("ended job reports Alive")
	}
	if s := State(got, time.Now()); s != "exit 3" {
		t.Errorf("State = %q, want %q", s, "exit 3")
	}
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Errorf("Stop on ended job: %v", err)
	}
	after, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Stopped {
		t.Error("Stop on an ended job set Stopped")
	}
}

func TestStartFailureRecordsExit127(t *testing.T) {
	jobsDir := newJobsDir(t)
	job := startJob(t, jobsDir, time.Minute, filepath.Join(jobsDir, "no-such-binary"))
	got := waitEnded(t, jobsDir, job.ID)
	if got.ExitCode == nil || *got.ExitCode != 127 {
		t.Errorf("ExitCode = %v, want 127", got.ExitCode)
	}
	log, err := os.ReadFile(got.Log)
	if err != nil || !bytes.Contains(log, []byte("start ")) {
		t.Errorf("log = %q (err %v), want a start failure line", log, err)
	}
}

func TestRunningJobAndDeadlineMissed(t *testing.T) {
	jobsDir := newJobsDir(t)
	job := startJob(t, jobsDir, time.Minute, "sleep", "30")
	waitFor(t, "child to start", func() bool {
		j, err := Get(jobsDir, job.ID)
		return err == nil && j.PID > 0
	})
	j, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(j) {
		t.Fatal("running job is not Alive")
	}
	if s := State(j, time.Now()); s != "running" {
		t.Errorf("State now = %q, want running", s)
	}
	if s := State(j, time.Now().Add(2*time.Hour)); s != "deadline missed" {
		t.Errorf("State after deadline = %q, want deadline missed", s)
	}
}

func TestStopEndsChildTree(t *testing.T) {
	jobsDir := newJobsDir(t)
	job := startJob(t, jobsDir, time.Minute, "sh", "-c", "sleep 30 & echo $! ; wait")
	var grand int
	var grandStart string
	t.Cleanup(func() {
		// Only the grandchild this test recorded, and only if it is unchanged.
		if grand > 0 && pidAlive(grand) && procStart(grand) == grandStart {
			_ = syscall.Kill(grand, syscall.SIGKILL)
		}
	})
	var rec Job
	waitFor(t, "child and grandchild pids", func() bool {
		j, err := Get(jobsDir, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec = j
		if j.PID == 0 {
			return false
		}
		b, err := os.ReadFile(j.Log)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			return false
		}
		grand = n
		grandStart = procStart(n)
		return true
	})
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !pidGone(rec.PID, 5*time.Second) {
		t.Errorf("child pid %d still alive after Stop", rec.PID)
	}
	if !pidGone(grand, 5*time.Second) {
		t.Errorf("grandchild pid %d still alive after Stop", grand)
	}
	got := waitEnded(t, jobsDir, job.ID)
	if !got.Stopped {
		t.Error("Stopped lost after the supervisor's final write")
	}
	if got.ExitCode == nil || *got.ExitCode != 143 {
		t.Errorf("ExitCode = %v, want 143 (128+SIGTERM)", got.ExitCode)
	}
	if s := State(got, time.Now()); s != "stopped" {
		t.Errorf("State = %q, want stopped", s)
	}
}

// TestStopWaitsForSupervisorExit pins that Stop waits for the supervisor to
// finish writing the record and exit before returning, so removing jobsDir
// right after Stop never races with the supervisor.
func TestStopWaitsForSupervisorExit(t *testing.T) {
	jobsDir := filepath.Join(t.TempDir(), "jobs")
	job, err := Start(jobsDir, "run-x", "step", []string{"sleep", "30"}, jobsDir, "tree-sha", time.Minute)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if _, err := Get(jobsDir, job.ID); err == nil {
			cleanupJob(t, jobsDir, job.ID)
		}
	})
	waitFor(t, "child to start", func() bool {
		j, err := Get(jobsDir, job.ID)
		return err == nil && j.PID > 0
	})
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	got, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if supervisorAlive(got) {
		t.Errorf("supervisor pid %d still alive after Stop returned", got.SupervisorPID)
	}
	if !got.Stopped || got.Ended == nil {
		t.Errorf("record not settled after Stop: stopped=%v ended=%v", got.Stopped, got.Ended)
	}
	if err := os.RemoveAll(jobsDir); err != nil {
		t.Errorf("RemoveAll(%s) right after Stop: %v", jobsDir, err)
	}
}

// TestEndJobKeepsStopped pins that the supervisor's final write is a
// read-modify-write: a Stopped flag set first must survive endJob.
func TestEndJobKeepsStopped(t *testing.T) {
	jobsDir := newJobsDir(t)
	writeJob(t, jobsDir, Job{ID: "jrmw1", Argv: []string{"x"}, Started: time.Now(), Log: filepath.Join(jobsDir, "jrmw1.log")})
	if err := update(jobsDir, "jrmw1", func(j *Job) { j.Stopped = true }); err != nil {
		t.Fatal(err)
	}
	if err := endJob(jobsDir, "jrmw1", 7, 0, 0); err != nil {
		t.Fatal(err)
	}
	got, err := Get(jobsDir, "jrmw1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stopped {
		t.Error("endJob dropped Stopped")
	}
	if got.ExitCode == nil || *got.ExitCode != 7 {
		t.Errorf("endJob dropped or wrong ExitCode: %v", got.ExitCode)
	}
}

// TestStopLeavesReusedChildPIDAlone pins the child PID-reuse guard: the recorded
// PID and PGID name a live process, but its start time differs from the
// record, so Stop must not signal it.
func TestStopLeavesReusedChildPIDAlone(t *testing.T) {
	jobsDir := newJobsDir(t)
	cmd := exec.Command("sleep", "30")
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := cmd.Process.Pid
	writeJob(t, jobsDir, Job{
		ID:         "jreuse2",
		Argv:       []string{"sleep", "30"},
		PID:        pid,
		PGID:       pid,
		ChildStart: "not-the-start-time",
		Started:    time.Now(),
		Log:        filepath.Join(jobsDir, "jreuse2.log"),
	})
	if err := Stop(jobsDir, "jreuse2"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !pidAlive(pid) {
		t.Fatal("Stop signalled a process whose start time did not match the record")
	}
	got, err := Get(jobsDir, "jreuse2")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stopped {
		t.Error("Stop did not mark the job Stopped")
	}
}

// TestLostJobWithLiveChildIsAliveAndStoppable pins that a job whose supervisor
// is gone still counts as alive while its child runs, and that Stop ends it.
func TestLostJobWithLiveChildIsAliveAndStoppable(t *testing.T) {
	jobsDir := newJobsDir(t)
	gone := exec.Command("sh", "-c", "exit 0")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "30")
	ownGroup(child)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	pid := child.Process.Pid
	writeJob(t, jobsDir, Job{
		ID:              "jlive1",
		Argv:            []string{"sleep", "30"},
		SupervisorPID:   gone.Process.Pid,
		SupervisorStart: "x",
		PID:             pid,
		PGID:            pid,
		ChildStart:      procStart(pid),
		Started:         time.Now(),
		Log:             filepath.Join(jobsDir, "jlive1.log"),
	})
	j, err := Get(jobsDir, "jlive1")
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(j) {
		t.Fatal("job with a gone supervisor and a live child is not Alive")
	}
	if s := State(j, time.Now()); s != "running" {
		t.Errorf("State = %q, want running", s)
	}
	if err := Stop(jobsDir, "jlive1"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	_ = child.Wait()
	got, err := Get(jobsDir, "jlive1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Ended == nil || got.ExitCode == nil || *got.ExitCode != 143 {
		t.Errorf("Stop did not record the end: ended=%v exit=%v", got.Ended, got.ExitCode)
	}
	if Alive(got) {
		t.Error("stopped job still Alive")
	}
	if s := State(got, time.Now()); s != "stopped" {
		t.Errorf("State = %q, want stopped", s)
	}
}

// TestStopBeforeChildRecordsEnd covers a job with no child and no live
// supervisor: Stop marks it stopped and records the end itself.
func TestStopBeforeChildRecordsEnd(t *testing.T) {
	jobsDir := newJobsDir(t)
	writeJob(t, jobsDir, Job{ID: "jnochild1", Argv: []string{"x"}, Started: time.Now(), Log: filepath.Join(jobsDir, "jnochild1.log")})
	if err := Stop(jobsDir, "jnochild1"); err != nil {
		t.Fatal(err)
	}
	got, err := Get(jobsDir, "jnochild1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stopped || got.Ended == nil || got.ExitCode == nil || *got.ExitCode != 143 {
		t.Errorf("record = stopped %v ended %v exit %v, want stopped with exit 143", got.Stopped, got.Ended, got.ExitCode)
	}
}

func TestReusedSupervisorPIDIsNotAlive(t *testing.T) {
	jobsDir := newJobsDir(t)
	job := Job{
		ID:              "jreuse1",
		Argv:            []string{"x"},
		SupervisorPID:   os.Getpid(), // alive, but not with this start time
		SupervisorStart: "not-the-start-time",
		Started:         time.Now(),
		Log:             filepath.Join(jobsDir, "jreuse1.log"),
	}
	writeJob(t, jobsDir, job)
	j, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if Alive(j) {
		t.Error("record with a reused supervisor pid reports Alive")
	}
	// No child is recorded, and the supervisor does not match its record, so
	// Stop must signal nothing (this process is the reused PID in the record).
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Errorf("Stop: %v", err)
	}
}

func TestLostWhenSupervisorGone(t *testing.T) {
	jobsDir := newJobsDir(t)
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	job := Job{
		ID:            "jlost1",
		Argv:          []string{"x"},
		SupervisorPID: cmd.Process.Pid, // reaped, so gone
		Started:       time.Now(),
		Log:           filepath.Join(jobsDir, "jlost1.log"),
	}
	writeJob(t, jobsDir, job)
	j, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if Alive(j) {
		t.Error("job with a gone supervisor and no child reports Alive")
	}
	if s := State(j, time.Now()); s != "lost" {
		t.Errorf("State = %q, want lost", s)
	}
}

// TestAdmitGatesChild runs Supervise in process with a fake Admit that blocks
// until released. The job is queued until then, and its deadline starts when
// the child starts.
func TestAdmitGatesChild(t *testing.T) {
	jobsDir := newJobsDir(t)
	release := make(chan struct{})
	var once sync.Once
	releaseAdmit := func() { once.Do(func() { close(release) }) }
	var admitted string
	Admit = func(ctx context.Context, j *Job) error {
		admitted = j.ID
		<-release
		return nil
	}
	t.Cleanup(func() {
		Admit = nil
		releaseAdmit()
	})

	const budget = time.Hour
	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, budget)
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, id)
		return err == nil && j.QueuedAt != nil
	})
	j, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if s := State(j, time.Now()); s != "queued" {
		t.Errorf("State while gated = %q, want queued", s)
	}
	if j.PID != 0 {
		t.Errorf("child started before Admit returned (pid %d)", j.PID)
	}
	t0 := time.Now()
	releaseAdmit()
	var code int
	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return after Admit was released")
	}
	if code != 0 {
		t.Errorf("Supervise code = %d, want 0", code)
	}
	if admitted != id {
		t.Errorf("Admit saw job %q, want %q", admitted, id)
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ChildStarted == nil || got.ChildStarted.Before(t0) {
		t.Errorf("ChildStarted = %v, want set at or after %v", got.ChildStarted, t0)
	}
	if got.Deadline.Before(t0.Add(budget)) {
		t.Errorf("Deadline %v starts before the child (queue time counted); want at least %v", got.Deadline, t0.Add(budget))
	}
	if runtime.GOOS == "linux" && got.PeakRSSKB <= 0 {
		t.Errorf("PeakRSSKB = %d, want > 0", got.PeakRSSKB)
	}
}

func TestAdmitErrorEndsJob125(t *testing.T) {
	jobsDir := newJobsDir(t)
	Admit = func(ctx context.Context, j *Job) error { return errors.New("denied") }
	t.Cleanup(func() { Admit = nil })

	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	select {
	case code := <-done:
		if code != 125 {
			t.Errorf("Supervise code = %d, want 125", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return")
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExitCode == nil || *got.ExitCode != 125 || got.Error != "denied" || got.PID != 0 {
		t.Errorf("record exit=%v error=%q pid=%d, want 125, denied, no child", got.ExitCode, got.Error, got.PID)
	}
	log, _ := os.ReadFile(got.Log)
	if !bytes.Contains(log, []byte("admit: denied")) {
		t.Errorf("log %q lacks the admit error", log)
	}
}

// TestQueuedJobHasNoDeadline: a job queued longer than its budget has a zero
// Deadline and state queued, so the engine never chases it.
func TestQueuedJobHasNoDeadline(t *testing.T) {
	jobsDir := newJobsDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	Admit = func(ctx context.Context, j *Job) error { <-ctx.Done(); return ctx.Err() }
	t.Cleanup(func() { Admit = nil; cancel() })

	id, done := superviseInProcessCtx(t, ctx, jobsDir, []string{"sh", "-c", "exit 0"}, time.Millisecond)
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, id)
		return err == nil && j.QueuedAt != nil
	})
	time.Sleep(50 * time.Millisecond) // longer than the 1 ms budget
	j, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if !j.Deadline.IsZero() {
		t.Errorf("Deadline = %v while queued, want zero", j.Deadline)
	}
	if s := State(j, time.Now()); s != "queued" {
		t.Errorf("State = %q, want queued", s)
	}
	cancel()
	<-done
}

func TestStartLeavesDeadlineZero(t *testing.T) {
	jobsDir := newJobsDir(t)
	job, err := Start(jobsDir, "run-x", "s", []string{"sh", "-c", "sleep 30"}, jobsDir, "t", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupJob(t, jobsDir, job.ID) })
	if !job.Deadline.IsZero() {
		t.Errorf("Start returned Deadline %v, want zero", job.Deadline)
	}
	got, err := Get(jobsDir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PID == 0 && !got.Deadline.IsZero() {
		t.Errorf("Deadline %v set before the child started", got.Deadline)
	}
}

// TestQueuedStopViaContext: Stop marks the record, the context is cancelled,
// Admit returns ctx.Err(); the job ends 143 with no child, never 125.
func TestQueuedStopViaContext(t *testing.T) {
	jobsDir := newJobsDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	Admit = func(ctx context.Context, j *Job) error { <-ctx.Done(); return ctx.Err() }
	t.Cleanup(func() { Admit = nil; cancel() })

	id, done := superviseInProcessCtx(t, ctx, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, id)
		return err == nil && j.QueuedAt != nil
	})
	if err := update(jobsDir, id, func(j *Job) { j.Stopped = true }); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case code := <-done:
		if code != 143 {
			t.Errorf("Supervise code = %d, want 143", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return after cancel")
	}
	got, _ := Get(jobsDir, id)
	if got.PID != 0 || got.ExitCode == nil || *got.ExitCode != 143 || !got.Stopped || got.Error != "" {
		t.Errorf("record pid=%d exit=%v stopped=%v error=%q, want no child, 143, stopped", got.PID, got.ExitCode, got.Stopped, got.Error)
	}
}

// TestQueuedStopCancelledContextOnly: a cancelled context alone (supervisor
// signalled, record not yet Stopped) also ends as stopped, not 125.
func TestQueuedCancelWithoutStoppedIs143(t *testing.T) {
	jobsDir := newJobsDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	Admit = func(ctx context.Context, j *Job) error { <-ctx.Done(); return ctx.Err() }
	t.Cleanup(func() { Admit = nil; cancel() })
	id, done := superviseInProcessCtx(t, ctx, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, id)
		return err == nil && j.QueuedAt != nil
	})
	cancel()
	if code := <-done; code != 143 {
		t.Errorf("Supervise code = %d, want 143", code)
	}
	got, _ := Get(jobsDir, id)
	if !got.Stopped || got.ExitCode == nil || *got.ExitCode != 143 {
		t.Errorf("record stopped=%v exit=%v, want stopped 143", got.Stopped, got.ExitCode)
	}
}

// TestStopQueuedDetachedSupervisor: a real detached supervisor blocked in
// Admit, with the SIGTERM context of the binary. Stop returns nil within 5 s,
// the supervisor is gone and the job ended 143 with no child.
func TestStopQueuedDetachedSupervisor(t *testing.T) {
	jobsDir := newJobsDir(t)
	old := SupervisorCommand
	SupervisorCommand = func(dir, id string) (*exec.Cmd, error) {
		cmd, err := old(dir, id)
		if err == nil {
			cmd.Env = append(cmd.Env, "SPINDLE_TEST_ADMIT=block")
		}
		return cmd, err
	}
	t.Cleanup(func() { SupervisorCommand = old })
	job := startJob(t, jobsDir, time.Minute, "sh", "-c", "exit 0")
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, job.ID)
		return err == nil && j.QueuedAt != nil
	})
	t0 := time.Now()
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Fatalf("Stop on queued job: %v", err)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Errorf("Stop took %v, want under 5 s", d)
	}
	got, _ := Get(jobsDir, job.ID)
	if pidAlive(got.SupervisorPID) && procStart(got.SupervisorPID) == got.SupervisorStart {
		t.Errorf("supervisor %d still alive", got.SupervisorPID)
	}
	if got.Ended == nil || got.ExitCode == nil || *got.ExitCode != 143 || got.PID != 0 || !got.Stopped {
		t.Errorf("record ended=%v exit=%v pid=%d stopped=%v, want ended 143, no child", got.Ended, got.ExitCode, got.PID, got.Stopped)
	}
}

func TestSetQueueReason(t *testing.T) {
	jobsDir := newJobsDir(t)
	reasonSet := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	Admit = func(ctx context.Context, j *Job) error {
		if err := SetQueueReason(j, "waiting for 2 GB"); err != nil {
			return err
		}
		close(reasonSet)
		<-release
		return nil
	}
	t.Cleanup(func() { Admit = nil; once.Do(func() { close(release) }) })
	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	select {
	case <-reasonSet:
	case <-time.After(10 * time.Second):
		t.Fatal("Admit never set the reason")
	}
	j, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if j.QueueReason != "waiting for 2 GB" || State(j, time.Now()) != "queued" {
		t.Errorf("QueueReason = %q state %q, want the reason while queued", j.QueueReason, State(j, time.Now()))
	}
	if got := stateText(j, time.Now()); got != "queued (waiting for 2 GB)" {
		t.Errorf("stateText = %q", got)
	}
	once.Do(func() { close(release) })
	<-done
	j, _ = Get(jobsDir, id)
	if j.QueueReason != "" {
		t.Errorf("QueueReason = %q after the child started, want cleared", j.QueueReason)
	}
}

// TestOnExitSkippedWhenChildNeverRan: an admit-denied job has PID 0.
func TestOnExitSkippedWhenChildNeverRan(t *testing.T) {
	jobsDir := newJobsDir(t)
	called := make(chan struct{}, 1)
	OnExit = func(j *Job) { called <- struct{}{} }
	Admit = func(ctx context.Context, j *Job) error { return errors.New("denied") }
	t.Cleanup(func() { OnExit = nil; Admit = nil })
	_, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	if code := <-done; code != 125 {
		t.Fatalf("code = %d, want 125", code)
	}
	select {
	case <-called:
		t.Error("OnExit called for a job whose child never ran")
	case <-time.After(200 * time.Millisecond):
	}
}

// TestKilledLockHolderDoesNotBlock: a holder of the job lock killed with
// SIGKILL leaves no stale lock; the next write goes through.
func TestKilledLockHolderDoesNotBlock(t *testing.T) {
	jobsDir := newJobsDir(t)
	writeJob(t, jobsDir, Job{ID: "jlock1", Argv: []string{"x"}, Started: time.Now(), Log: filepath.Join(jobsDir, "jlock1.log")})
	ready := filepath.Join(jobsDir, "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "SPINDLE_TEST_HOLD_LOCK="+lockPath(jobsDir, "jlock1"), "SPINDLE_TEST_HOLD_READY="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() }) // only the recorded child
	waitFor(t, "holder to take the lock", func() bool { _, err := os.Stat(ready); return err == nil })
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	start := time.Now()
	if err := update(jobsDir, "jlock1", func(j *Job) { j.Step = "after" }); err != nil {
		t.Fatalf("update after the holder was killed: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("update took %v after the holder died, want at once", d)
	}
}

func TestAwaitStartReturnsAtOnceWhenQueued(t *testing.T) {
	jobsDir := newJobsDir(t)
	now := time.Now()
	writeJob(t, jobsDir, Job{ID: "jq1", Argv: []string{"x"}, Started: now, QueuedAt: &now, Log: filepath.Join(jobsDir, "jq1.log")})
	t0 := time.Now()
	pid, queued := awaitStart(jobsDir, "jq1", 5*time.Second)
	if pid != 0 || !queued || time.Since(t0) > time.Second {
		t.Errorf("awaitStart = %d, %v after %v, want 0, true at once", pid, queued, time.Since(t0))
	}
}

// TestOnExitSeesRecordedEnd runs a fake OnExit and checks it runs after the
// exit is recorded.
func TestOnExitSeesRecordedEnd(t *testing.T) {
	jobsDir := newJobsDir(t)
	seen := make(chan Job, 1)
	OnExit = func(j *Job) { seen <- *j }
	t.Cleanup(func() { OnExit = nil })

	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 4"}, time.Hour)
	<-done
	select {
	case j := <-seen:
		if j.ID != id || j.Ended == nil || j.ExitCode == nil || *j.ExitCode != 4 {
			t.Errorf("OnExit saw id=%s ended=%v exit=%v, want %s recorded with exit 4", j.ID, j.Ended, j.ExitCode, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnExit was not called")
	}
}

func TestOnExitPanicDoesNotBlockRecording(t *testing.T) {
	jobsDir := newJobsDir(t)
	OnExit = func(j *Job) { panic("boom") }
	var logged bytes.Buffer
	hookLog = &logged
	t.Cleanup(func() {
		OnExit = nil
		hookLog = os.Stderr
	})

	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a panicking OnExit blocked Supervise")
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ended == nil {
		t.Error("exit not recorded after OnExit panicked")
	}
	if !strings.Contains(logged.String(), "boom") {
		t.Errorf("panic message %q not sent to hookLog", logged.String())
	}
}

func TestOnExitSlowCallDoesNotBlockRecording(t *testing.T) {
	jobsDir := newJobsDir(t)
	stuck := make(chan struct{})
	OnExit = func(j *Job) { <-stuck }
	t.Cleanup(func() {
		OnExit = nil
		close(stuck)
	})

	start := time.Now()
	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 0"}, time.Hour)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a stuck OnExit blocked Supervise")
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Errorf("Supervise took %v with a stuck OnExit; want the call abandoned after %v", elapsed, hookWait)
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ended == nil {
		t.Error("exit not recorded while OnExit was stuck")
	}
}

func TestSignatureRelativizesRepoPaths(t *testing.T) {
	testutil.GitEnv(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{
		filepath.Join(repo, "tools", "gen"),
		filepath.Join(repo, "main.go"),
		repo + "2/a", // a sibling directory whose name starts with the repo name
		"/usr/bin/true",
		"-x",
	}
	want := "tools/gen main.go " + repo + "2/a /usr/bin/true -x"
	if got := signature(argv, repo); got != want {
		t.Errorf("signature = %q, want %q", got, want)
	}
	plain := t.TempDir()
	if got := signature(argv, plain); got != strings.Join(argv, " ") {
		t.Errorf("signature outside a repo = %q, want argv unchanged", got)
	}
}

func TestNoPatternKillsInSources(t *testing.T) {
	// Built at run time so this file does not contain the words it searches for.
	banned := []string{"pk" + "ill", "kill" + "all", "pg" + "rep"}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob sources: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range banned {
			if bytes.Contains(bytes.ToLower(b), []byte(word)) {
				t.Errorf("%s contains %q; jobs must stop only by recorded PID", f, word)
			}
		}
	}
}

func TestTailLines(t *testing.T) {
	tests := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"all when zero", "a\nb\nc\n", 0, "a\nb\nc\n"},
		{"last one", "a\nb\nc\n", 1, "c\n"},
		{"last two", "a\nb\nc\n", 2, "b\nc\n"},
		{"more than present", "a\nb\n", 5, "a\nb\n"},
		{"no trailing newline", "a\nb", 1, "b"},
		{"empty", "", 3, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(tailLines([]byte(tt.in), tt.n)); got != tt.want {
				t.Errorf("tailLines(%q, %d) = %q, want %q", tt.in, tt.n, got, tt.want)
			}
		})
	}
}

// newRepoHere makes a git repository and changes the working directory into it.
func newRepoHere(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	return repo
}

func TestRunRejectsZeroDeadline(t *testing.T) {
	newRepoHere(t)
	var out, errOut bytes.Buffer
	if code := RunCommand().Run(context.Background(), []string{"--deadline", "0", "--", "true"}, &out, &errOut); code != 2 {
		t.Errorf("run --deadline 0 exit %d, want 2 (stderr %q)", code, errOut.String())
	}
}

func TestCommandsReadJobs(t *testing.T) {
	repo := newRepoHere(t)
	scratch, err := workspace.Scratch(repo)
	if err != nil {
		t.Fatal(err)
	}
	jobsDir := filepath.Join(scratch, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ended := time.Now()
	code := 0
	job := Job{
		ID:       "jcmd1",
		Step:     "build",
		Argv:     []string{"echo", "hi"},
		Started:  ended,
		Ended:    &ended,
		ExitCode: &code,
		Log:      filepath.Join(jobsDir, "jcmd1.log"),
	}
	if err := os.WriteFile(job.Log, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeJob(t, jobsDir, job)
	ctx := context.Background()

	var out, errOut bytes.Buffer
	if c := JobsCommand().Run(ctx, []string{"--json"}, &out, &errOut); c != 0 {
		t.Fatalf("jobs --json exit %d: %s", c, errOut.String())
	}
	var rows []struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("jobs --json output %q: %v", out.String(), err)
	}
	if len(rows) != 1 || rows[0].ID != "jcmd1" || rows[0].State != "exit 0" {
		t.Errorf("jobs --json rows = %+v, want one jcmd1 exit 0", rows)
	}

	out.Reset()
	errOut.Reset()
	if c := LogsCommand().Run(ctx, []string{"jcmd1", "--tail", "2"}, &out, &errOut); c != 0 {
		t.Fatalf("logs exit %d: %s", c, errOut.String())
	}
	if out.String() != "b\nc\n" {
		t.Errorf("logs --tail 2 = %q, want %q", out.String(), "b\nc\n")
	}

	out.Reset()
	errOut.Reset()
	if c := StopCommand().Run(ctx, []string{"jmissing1"}, &out, &errOut); c != 1 {
		t.Errorf("stop unknown job exit %d, want 1", c)
	}
}

// shJob starts a job whose command is script and returns it.
func shJob(t *testing.T, dir, script string) Job {
	return startJob(t, dir, time.Minute, "sh", "-c", script)
}

// awaitSleeper waits for a process running "sleep <arg>" and records it, so
// the cleanup kills it by recorded pid and TestMain sees it if it leaks.
func awaitSleeper(t *testing.T, arg string) *proc {
	t.Helper()
	var pid int
	waitFor(t, "sleeper "+arg, func() bool {
		procs, err := listProcs()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if len(p.Argv) == 2 && p.Argv[1] == arg && filepath.Base(p.Argv[0]) == "sleep" {
				pid = p.PID
				return true
			}
		}
		return false
	})
	return adopt(t, pid)
}

func requireSubreaper(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("child subreaper is Linux only")
	}
}

func parentOf(pid int) int {
	f, err := readStat(pid)
	if err != nil || len(f) < 2 {
		return -1
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

// The orphan of a setsid double-fork reparents to the supervisor while the
// job runs.
func TestSubreaperAdoptsSetsidOrphan(t *testing.T) {
	requireSubreaper(t)
	dir := newJobsDir(t)
	orphan, main := uniqueSleep(), uniqueSleep()
	job := shJob(t, dir, "(setsid sleep "+orphan+" </dev/null >/dev/null 2>&1 &); sleep "+main)
	p := awaitSleeper(t, orphan)
	if !waitUntil(5*time.Second, func() bool { return parentOf(p.pid) == job.SupervisorPID }) {
		t.Fatalf("orphan %d has parent %d, want supervisor %d", p.pid, parentOf(p.pid), job.SupervisorPID)
	}
}

// A child that double-forks a short grandchild and exits 3 keeps its exit
// status: reaping the grandchild never takes the main child's wait status.
func TestExitStatusSurvivesGrandchildReaping(t *testing.T) {
	requireSubreaper(t)
	dir := newJobsDir(t)
	job := shJob(t, dir, "(sleep 0.2 </dev/null >/dev/null 2>&1 &); sleep 0.4; exit 3")
	got := waitEnded(t, dir, job.ID)
	if got.ExitCode == nil || *got.ExitCode != 3 {
		t.Fatalf("exit = %v, want 3", got.ExitCode)
	}
	if got.PeakRSSKB <= 0 {
		t.Errorf("peak = %d KB, want > 0", got.PeakRSSKB)
	}
}

// reapRest takes the zombie children in the main child's process group and
// leaves the main child's status for its own wait.
func TestReapRestSparesMainChild(t *testing.T) {
	requireSubreaper(t)
	mainCmd := exec.Command("sh", "-c", "exit 3")
	ownGroup(mainCmd)
	if err := mainCmd.Start(); err != nil {
		t.Fatal(err)
	}
	mainPID := mainCmd.Process.Pid
	otherCmd := exec.Command("sh", "-c", "exit 0")
	otherCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: mainPID}
	if err := otherCmd.Start(); err != nil {
		mainCmd.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() { mainCmd.Wait(); otherCmd.Wait() })
	otherPID := otherCmd.Process.Pid
	waitFor(t, "both children to exit", func() bool { return zombie(mainPID) && zombie(otherPID) })
	reapRest(mainPID)
	if _, err := readStat(otherPID); err == nil {
		t.Errorf("zombie child %d in the group was not reaped", otherPID)
	}
	if !zombie(mainPID) {
		t.Fatalf("main child %d was reaped by the scan", mainPID)
	}
	var ee *exec.ExitError
	if err := mainCmd.Wait(); !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Errorf("main child wait = %v, want exit 3", err)
	}
}

// reapRest leaves a zombie child that is outside the main child's group: a
// git snapshot or systemctl call of this process waits for its own status.
func TestReapRestSparesOtherGroups(t *testing.T) {
	requireSubreaper(t)
	mainCmd := exec.Command("sh", "-c", "exit 0")
	ownGroup(mainCmd)
	if err := mainCmd.Start(); err != nil {
		t.Fatal(err)
	}
	strayCmd := exec.Command("sh", "-c", "exit 0")
	if err := strayCmd.Start(); err != nil {
		mainCmd.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() { mainCmd.Wait(); strayCmd.Wait() })
	mainPID, strayPID := mainCmd.Process.Pid, strayCmd.Process.Pid
	waitFor(t, "both children to exit", func() bool { return zombie(mainPID) && zombie(strayPID) })
	reapRest(mainPID)
	if !zombie(strayPID) {
		t.Errorf("zombie child %d outside the group was reaped", strayPID)
	}
}

// A setsid process that also drops the tags is found after the job ends,
// through the leftovers the supervisor recorded.
func TestLeftoversRecordedAndTagged(t *testing.T) {
	requireSubreaper(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid missing")
	}
	dir := newJobsDir(t)
	arg := uniqueSleep()
	job := shJob(t, dir, "setsid env -i sleep "+arg+" </dev/null >/dev/null 2>&1 & exit 0")
	p := awaitSleeper(t, arg)
	got := waitEnded(t, dir, job.ID)
	if !slices.Contains(got.Leftovers, p.ref()) {
		t.Fatalf("leftovers = %+v, want %+v", got.Leftovers, p.ref())
	}
	procs, err := Tagged(dir, Selector{Run: "run-x", Step: "step"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(procs, func(q TagProc) bool { return q.PID == p.pid }) {
		t.Errorf("Tagged did not list leftover %d: %+v", p.pid, procs)
	}
}

// A second job of the same step is untouched when the first ends.
func TestSiblingJobUntouchedWhenFirstEnds(t *testing.T) {
	requireSubreaper(t)
	dir := newJobsDir(t)
	longArg := uniqueSleep()
	second := shJob(t, dir, "sleep "+longArg)
	sib := awaitSleeper(t, longArg)
	first := shJob(t, dir, "(setsid env -i sleep "+uniqueSleep()+" </dev/null >/dev/null 2>&1 &); exit 0")
	ended := waitEnded(t, dir, first.ID)
	if slices.Contains(ended.Leftovers, sib.ref()) {
		t.Errorf("first job recorded the sibling's process as a leftover: %+v", ended.Leftovers)
	}
	for _, r := range ended.Leftovers {
		adopt(t, r.PID)
	}
	rec, _ := Get(dir, second.ID)
	if rec.Ended != nil || !sib.alive() || !Alive(rec) {
		t.Errorf("second job disturbed: ended=%v sleeper alive=%v", rec.Ended, sib.alive())
	}
}

// Stop kills the job's descendants, setsid and untagged ones included, and
// nothing of a sibling job or of a nested job that is still alive.
func TestStopEndsOwnDescendantsOnly(t *testing.T) {
	requireSubreaper(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid missing")
	}
	dir := newJobsDir(t)
	sibArg, tagged, untagged, innerArg, main := uniqueSleep(), uniqueSleep(), uniqueSleep(), uniqueSleep(), uniqueSleep()
	sibling := shJob(t, dir, "sleep "+sibArg)
	sib := awaitSleeper(t, sibArg)
	out := filepath.Join(dir, "inner-id")
	t.Cleanup(func() {
		if b, err := os.ReadFile(out); err == nil {
			cleanupJob(t, dir, string(b))
		}
	})
	quiet := " </dev/null >/dev/null 2>&1"
	outer := shJob(t, dir, "(setsid sleep "+tagged+quiet+" &); (setsid env -i sleep "+untagged+quiet+" &); "+
		"env SPINDLE_TEST_NESTED="+dir+" SPINDLE_TEST_NESTED_OUT="+out+" SPINDLE_TEST_NESTED_SLEEP="+innerArg+" "+
		os.Args[0]+" -test.run='^$'; sleep "+main)
	a, b := awaitSleeper(t, tagged), awaitSleeper(t, untagged)
	var innerID string
	waitFor(t, "inner job id", func() bool {
		raw, err := os.ReadFile(out)
		innerID = string(raw)
		return err == nil && innerID != ""
	})
	inner := awaitSleeper(t, innerArg)
	waitFor(t, "outer child recorded", func() bool { j, _ := Get(dir, outer.ID); return j.PID != 0 })
	if err := Stop(dir, outer.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !gone(a) || !gone(b) {
		t.Errorf("descendants alive after Stop: tagged=%v untagged=%v", a.alive(), b.alive())
	}
	rec, _ := Get(dir, innerID)
	if !inner.alive() || !Alive(rec) {
		t.Errorf("nested job disturbed: child alive=%v job alive=%v", inner.alive(), Alive(rec))
	}
	srec, _ := Get(dir, sibling.ID)
	if !sib.alive() || !Alive(srec) {
		t.Errorf("sibling job disturbed: alive=%v", sib.alive())
	}
}

// A double-forked grandchild reparents to the supervisor, and its memory
// counts toward the job's peak.
func TestReparentedGrandchildMemoryCounted(t *testing.T) {
	requireSubreaper(t)
	dir := newJobsDir(t)
	job := shJob(t, dir, "(setsid env SPINDLE_TEST_MEM=100 SPINDLE_TEST_HOLD_MS=2500 "+os.Args[0]+
		" -test.run='^$' </dev/null >/dev/null 2>&1 &); sleep 3")
	got := waitEnded(t, dir, job.ID)
	if got.PeakRSSKB < 100*1024 {
		t.Errorf("peak = %d KB, want above 102400", got.PeakRSSKB)
	}
}

// An in-process supervisor leaves the test binary's other children alone:
// it neither adopts nor reaps.
func TestInProcessSuperviseDoesNotReapOtherChildren(t *testing.T) {
	requireSubreaper(t)
	c := exec.Command("sh", "-c", "exit 4")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := c.Process.Pid
	waitFor(t, "child to exit", func() bool { return zombie(pid) })
	dir := newJobsDir(t)
	id, done := superviseInProcess(t, dir, []string{"sleep", "0.2"}, time.Minute)
	t.Cleanup(func() { checkGroupGone(t, dir, id) })
	<-done
	var ee *exec.ExitError
	if err := c.Wait(); !errors.As(err, &ee) || ee.ExitCode() != 4 {
		t.Errorf("wait = %v, want exit 4 (status stolen by the supervisor)", err)
	}
}

// TestMarkCloseOnExecMarksInheritedFDs: a descriptor opened without
// close-on-exec (as a parent's lock file arrives) is marked by the call, and
// stdio stays inheritable.
func TestMarkCloseOnExecMarksInheritedFDs(t *testing.T) {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if fd < 3 {
		t.Skipf("descriptor %d is stdio", fd)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
		t.Fatal(err)
	}
	flags := func(fd int) int {
		v, _ := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		return v
	}
	if flags(fd)&unix.FD_CLOEXEC != 0 {
		t.Fatal("setup: descriptor is already close-on-exec")
	}
	before := flags(2)
	MarkCloseOnExec()
	if flags(fd)&unix.FD_CLOEXEC == 0 {
		t.Errorf("descriptor %d is not close-on-exec after MarkCloseOnExec", fd)
	}
	if flags(2) != before {
		t.Errorf("stderr flags changed: %d -> %d", before, flags(2))
	}
}

// A job started with the tags of an alive job records it as its parent and
// exports SPINDLE_PARENT_JOB; a dead, unknown or absent parent leaves it empty.
func TestStartRecordsAliveParent(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	_, aliveSup := aliveJob(t, dir, "jpa1", run, "s")
	_, otherSup := aliveJob(t, dir, "jpu1", run, "s")
	endedJob(t, dir, "jpd1", run, "s", time.Now())
	// The test process counts the first job's supervisor as its ancestor.
	realAncestors := ancestorsOf
	t.Cleanup(func() { ancestorsOf = realAncestors })
	ancestorsOf = func(pid int) []int { return []int{aliveSup.pid} }

	cases := []struct {
		name, job, run, want string
	}{
		{"alive", "jpa1", run, "jpa1@" + run},
		{"ended", "jpd1", run, ""},
		{"unknown", "jpx1", run, ""},
		{"other run", "jpa1", uniqueRun(t), ""},
		{"absent", "", "", ""},
		{"forged: alive but unrelated job", "jpu1", run, ""},
	}
	var last *exec.Cmd
	oldSC := SupervisorCommand
	SupervisorCommand = func(d, id string) (*exec.Cmd, error) {
		cmd, err := oldSC(d, id)
		last = cmd
		return cmd, err
	}
	t.Cleanup(func() { SupervisorCommand = oldSC })
	for _, c := range cases {
		t.Setenv("SPINDLE_JOB", c.job)
		t.Setenv("SPINDLE_RUN", c.run)
		j, err := Start(dir, "run-p", "s", []string{"sleep", uniqueSleep()}, "/", "tree", time.Minute)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		t.Cleanup(func() { cleanupJob(t, dir, j.ID) })
		rec, err := Get(dir, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Parent != c.want {
			t.Errorf("%s: Parent = %q, want %q", c.name, rec.Parent, c.want)
		}
		got := ""
		for _, kv := range last.Env {
			if v, ok := strings.CutPrefix(kv, "SPINDLE_PARENT_JOB="); ok {
				got = v
			}
		}
		if got != c.want {
			t.Errorf("%s: SPINDLE_PARENT_JOB = %q, want %q", c.name, got, c.want)
		}
	}
	_ = otherSup
}

// A SPINDLE_PARENT_JOB inherited from the caller never reaches the supervisor
// or the record when the caller's own tags name no verified parent.
func TestStartDropsStaleParentEnv(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	aliveJob(t, dir, "jps1", run, "s")
	t.Setenv("SPINDLE_PARENT_JOB", "jps1@"+run)
	t.Setenv("SPINDLE_JOB", "")
	t.Setenv("SPINDLE_RUN", "")
	var last *exec.Cmd
	oldSC := SupervisorCommand
	SupervisorCommand = func(d, id string) (*exec.Cmd, error) {
		cmd, err := oldSC(d, id)
		cmd.Env = os.Environ() // carries the stale value
		last = cmd
		return cmd, err
	}
	t.Cleanup(func() { SupervisorCommand = oldSC })
	j, err := Start(dir, "run-p", "s", []string{"sleep", uniqueSleep()}, "/", "tree", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupJob(t, dir, j.ID) })
	for _, kv := range last.Env {
		if strings.HasPrefix(kv, "SPINDLE_PARENT_JOB=") {
			t.Errorf("supervisor env kept %q", kv)
		}
	}
	if rec, _ := Get(dir, j.ID); rec.Parent != "" {
		t.Errorf("Parent = %q", rec.Parent)
	}
	// The child's env, built by the supervisor from the record, is stripped too.
	env := tagEnv([]string{"SPINDLE_PARENT_JOB=old@x", "A=b"}, Job{ID: "j", Run: "r"})
	for _, kv := range env {
		if strings.HasPrefix(kv, "SPINDLE_PARENT_JOB=") {
			t.Errorf("tagEnv kept %q", kv)
		}
	}
	env = tagEnv(nil, Job{ID: "j", Run: "r", Parent: "p@r"})
	if !slices.Contains(env, "SPINDLE_PARENT_JOB=p@r") {
		t.Errorf("tagEnv dropped the verified parent: %v", env)
	}
}
