package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
)

// fastWake shortens the wake poll for one test.
func fastWake(t *testing.T) {
	t.Helper()
	old := wakePoll
	wakePoll = 20 * time.Millisecond
	t.Cleanup(func() { wakePoll = old })
}

// waitResult is the outcome of one WaitCommand run.
type waitResult struct {
	code        int
	out, stderr string
}

func runWait(args ...string) waitResult {
	var out, errb bytes.Buffer
	code := WaitCommand().Run(context.Background(), args, &out, &errb)
	return waitResult{code, out.String(), errb.String()}
}

func TestWaitNoRun(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	r := runWait()
	if r.code != 1 || r.out != "" || !strings.Contains(r.stderr, "spindle wait: no active run") {
		t.Errorf("wait with no run = %+v, want exit 1 and the no-run message", r)
	}
}

func TestWaitWakeTimeout(t *testing.T) {
	fastWake(t)
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	e.next()
	t.Chdir(e.root)

	start := time.Now()
	r := runWait("--timeout", "200ms")
	if r.code != 0 || r.out != "no change; run spindle next\n" || r.stderr != "" {
		t.Errorf("wake timeout = %+v, want exit 0 and the no-change line", r)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("returned after %v, before the timeout", d)
	}

	for _, bad := range [][]string{{"--timeout", "soon"}, {"--timeout", "0s"}, {"--timeout", "-1s"}} {
		if r := runWait(bad...); r.code != 2 || r.out != "" {
			t.Errorf("wait %v = %+v, want exit 2", bad, r)
		}
	}
}

func TestWaitWakesOnReadyChange(t *testing.T) {
	fastWake(t)
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	t.Chdir(e.root)
	st, _ := e.rs()

	armed := make(chan struct{})
	oldArmed := wakeArmed
	wakeArmed = func() { close(armed) }
	t.Cleanup(func() { wakeArmed = oldArmed })

	res := make(chan waitResult, 1)
	go func() { res <- runWait("--timeout", "30s") }()
	select {
	case <-armed:
	case r := <-res:
		t.Fatalf("wait ended before it armed: %+v", r)
	case <-time.After(15 * time.Second):
		t.Fatal("wait never armed")
	}
	b, err := os.ReadFile(filepath.Join(st.Dir, "wait.lock"))
	want := strconv.Itoa(os.Getpid()) + " " + jobs.ProcStart(os.Getpid()) + "\n"
	if err != nil || string(b) != want || jobs.ProcStart(os.Getpid()) == "" {
		t.Errorf("wait.lock = %q, %v; want pid and start token %q", b, err, want)
	}
	if !waitArmed(st.Dir) {
		t.Error("check does not see the armed wait")
	}

	// plan-review ends: Check now lists task-1/implement as ready.
	e.agentDone(d, "plan-review", reviewPass)
	select {
	case r := <-res:
		if r.code != 0 || r.out != "run spindle next\n" || r.stderr != "" {
			t.Errorf("wake on change = %+v, want exit 0 and run spindle next", r)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("wait did not wake on the ready change")
	}

	// A finished run wakes at once.
	if err := st.Update(func(rs *state.RunState) error {
		now := time.Now()
		rs.Finished = &now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r := runWait("--timeout", "30s"); r.code != 0 || r.out != "run spindle next\n" {
		t.Errorf("wake on finished run = %+v, want run spindle next", r)
	}
}

func TestWaitWakeSingleInstance(t *testing.T) {
	fastWake(t)
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	e.next()
	t.Chdir(e.root)
	st, _ := e.rs()
	lock := filepath.Join(st.Dir, "wait.lock")

	unlock, ok, err := flock.TryLock(lock)
	if err != nil || !ok {
		t.Fatalf("TryLock = %v, %v", ok, err)
	}
	if err := os.WriteFile(lock, []byte("12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runWait("--timeout", "30s")
	if r.code != 0 || r.out != "already waiting: pid 12345; end the turn\n" {
		t.Errorf("second wait = %+v, want the already-waiting line", r)
	}
	// The record holds the start token after the pid: only the pid prints.
	if err := os.WriteFile(lock, []byte("12345 Tue Dec 15 10:00:00 2026\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runWait("--timeout", "30s"); r.code != 0 || r.out != "already waiting: pid 12345; end the turn\n" {
		t.Errorf("second wait with a start token = %+v, want the pid alone", r)
	}

	// The holder ends: the lock is free again.
	unlock()
	if r := runWait("--timeout", "100ms"); r.code != 0 || r.out != "no change; run spindle next\n" {
		t.Errorf("wait after the holder ended = %+v, want the no-change line", r)
	}
}

func TestWaitWakePollErrorWakes(t *testing.T) {
	fastWake(t)
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	e.next()
	t.Chdir(e.root)

	// failOn makes wakeView fail on its n-th call and delegate otherwise.
	failOn := func(n int) {
		calls := 0
		old := wakeView
		wakeView = func(ctx context.Context, root string, st *state.Store) (runSnapshot, bool, error) {
			calls++
			if calls == n {
				return runSnapshot{}, false, errors.New("view broke")
			}
			return runView(ctx, root, st)
		}
		t.Cleanup(func() { wakeView = old })
	}

	for _, n := range []int{2, 1} {
		failOn(n)
		r := runWait("--timeout", "30s")
		if r.code != 1 || r.out != "run spindle next\n" || r.stderr != "spindle wait: view broke\n" {
			t.Errorf("wake with view error on call %d = %+v, want exit 1, run spindle next and the error", n, r)
		}
	}
}

// holdWaitLockEnv names the lock TestHelperHoldWaitLock holds. The helper
// then writes the file named by holdWaitLockEnv+"_READY".
const holdWaitLockEnv = "SPINDLE_TEST_HOLD_LOCK"

// TestHelperHoldWaitLock is not a test on its own: startLockHolder re-runs
// this test binary with holdWaitLockEnv set to a lock path; the body takes the
// lock, signals readiness and sleeps until it is killed.
func TestHelperHoldWaitLock(t *testing.T) {
	path := os.Getenv(holdWaitLockEnv)
	if path == "" {
		return
	}
	_, ok, err := flock.TryLock(path)
	if err != nil || !ok {
		fmt.Fprintln(os.Stderr, "helper TryLock:", ok, err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Getenv(holdWaitLockEnv+"_READY"), nil, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "helper ready:", err)
		os.Exit(1)
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// startLockHolder runs a child process that holds the kernel lock at path, and
// returns once the child has taken it. The child is killed at cleanup.
func startLockHolder(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldWaitLock$")
	cmd.Env = append(os.Environ(), holdWaitLockEnv+"="+path, holdWaitLockEnv+"_READY="+ready)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitFor(t, "helper holds "+filepath.Base(path), func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	return cmd
}

func TestWaitWakeKilledFreesLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGKILL and flock semantics are POSIX")
	}
	fastWake(t)
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	e.next()
	t.Chdir(e.root)
	st, _ := e.rs()
	cmd := startLockHolder(t, filepath.Join(st.Dir, "wait.lock"))

	if r := runWait("--timeout", "100ms"); r.code != 0 || !strings.HasPrefix(r.out, "already waiting: ") {
		t.Fatalf("wait while the helper holds the lock = %+v, want already waiting", r)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if r := runWait("--timeout", "100ms"); r.code != 0 || r.out != "no change; run spindle next\n" {
		t.Errorf("wait after the holder was killed = %+v, want the no-change line", r)
	}
}

// readyForCheck runs a quick plan to the point where task-1/code-check is
// ready, and moves into the repo.
func readyForCheck(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	e.write("a.txt", "alpha\n")
	e.agentDone(d, "task-1/implement", writerDone)
	if got := e.ids(e.check()); len(got) != 1 || got[0] != "task-1/code-check" {
		t.Fatalf("ready = %v, want [task-1/code-check]", got)
	}
	t.Chdir(e.root)
	return e
}

// armWait starts a wake wait with the given timeout and returns once it has
// armed. Its result comes on the returned channel.
func armWait(t *testing.T, timeout string) <-chan waitResult {
	t.Helper()
	armed := make(chan struct{})
	oldArmed := wakeArmed
	wakeArmed = func() { close(armed) }
	t.Cleanup(func() { wakeArmed = oldArmed })
	res := make(chan waitResult, 1)
	go func() { res <- runWait("--timeout", timeout) }()
	select {
	case <-armed:
	case r := <-res:
		t.Fatalf("wait ended before it armed: %+v", r)
	case <-time.After(15 * time.Second):
		t.Fatal("wait never armed")
	}
	return res
}

// startCodeCheckJob starts a job with the given step id that runs until
// release exists, and returns once it is alive.
func startCodeCheckJob(t *testing.T, e *env, stepID, release string) {
	t.Helper()
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), stepID,
		[]string{"sh", "-c", "while [ ! -e " + release + " ]; do sleep 0.05; done"}, e.root, tree, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Stop(st.JobsDir(), j.ID) })
	waitFor(t, "job alive", func() bool {
		got, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && jobs.Alive(got)
	})
}

// expectWake waits for res to deliver the wake of a job end.
func expectWake(t *testing.T, res <-chan waitResult) {
	t.Helper()
	select {
	case r := <-res:
		if r.code != 0 || r.out != "run spindle next\n" || r.stderr != "" {
			t.Errorf("wake on job end = %+v, want exit 0 and run spindle next", r)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("wait did not wake on the job end")
	}
}

func TestWaitWakesOnJobEnd(t *testing.T) {
	fastWake(t)
	e := readyForCheck(t)

	// The job starts before the wait arms, so the ready view already shows it
	// running. The wait wakes because a job alive at the start ends, so it
	// wakes only when the job ends.
	release := filepath.Join(t.TempDir(), "release")
	startCodeCheckJob(t, e, "task-1/code-check", release)
	res := armWait(t, "30s")

	// The alive job alone does not wake the wait.
	select {
	case r := <-res:
		t.Fatalf("wait woke while the job ran: %+v", r)
	case <-time.After(10 * wakePoll):
	}

	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	expectWake(t, res)
}

// TestWaitIgnoresUnrelatedJobStart pins that a job start which leaves the
// ready view unchanged does not wake a wait that is already armed. The wait
// has a short timeout and must end by that timeout, not by a wake.
func TestWaitIgnoresUnrelatedJobStart(t *testing.T) {
	fastWake(t)
	e := readyForCheck(t)
	res := armWait(t, "3s")

	release := filepath.Join(t.TempDir(), "release")
	startCodeCheckJob(t, e, "task-9/unrelated", release)

	// The wait must end by its timeout: exit 0 with the no-change line and no
	// stderr. An error exit or a wake fails here.
	select {
	case r := <-res:
		if r.code != 0 || r.out != "no change; run spindle next\n" || r.stderr != "" {
			t.Errorf("wait after unrelated job start = %+v, want exit 0 and the no-change line", r)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("wait did not end by its timeout")
	}
}

// TestWaitIgnoresLedgerGrowth pins that ledger lines alone do not wake an
// armed wait: it must end by its timeout.
func TestWaitIgnoresLedgerGrowth(t *testing.T) {
	fastWake(t)
	e := readyForCheck(t)
	st, _ := e.rs()
	res := armWait(t, "2s")

	for i := 0; i < 3; i++ {
		if err := st.AppendLedger(state.LedgerEvent{Kind: "note", Text: "unrelated " + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case r := <-res:
		if r.code != 0 || r.out != "no change; run spindle next\n" || r.stderr != "" {
			t.Errorf("wait after ledger growth = %+v, want exit 0 and the no-change line", r)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("wait did not end by its timeout")
	}
}

func TestWakesComparesMembership(t *testing.T) {
	set := func(ids ...string) map[string]bool {
		m := map[string]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	snap := func(ready, human, alive []string) runSnapshot {
		return runSnapshot{ready: set(ready...), human: set(human...), alive: set(alive...)}
	}
	base := snap([]string{"task-1/code-check"}, []string{"plan-approve"}, []string{"j1"})
	cases := []struct {
		name string
		cur  runSnapshot
		want bool
	}{
		{"unchanged, step ready from the start", base, false},
		{"ready id leaves", snap(nil, []string{"plan-approve"}, []string{"j1"}), false},
		{"ready id left and came back", snap([]string{"task-1/code-check"}, []string{"plan-approve"}, []string{"j1"}), false},
		{"human id leaves", snap([]string{"task-1/code-check"}, nil, []string{"j1"}), false},
		{"new job starts", snap([]string{"task-1/code-check"}, []string{"plan-approve"}, []string{"j1", "j2"}), false},
		{"new ready id", snap([]string{"task-1/code-check", "task-2/implement"}, []string{"plan-approve"}, []string{"j1"}), true},
		{"new human id", snap([]string{"task-1/code-check"}, []string{"plan-approve", "task-1/escalate"}, []string{"j1"}), true},
		{"alive job ends", snap([]string{"task-1/code-check"}, []string{"plan-approve"}, nil), true},
		{"job ends while another starts", snap([]string{"task-1/code-check"}, []string{"plan-approve"}, []string{"j2"}), true},
	}
	for _, c := range cases {
		if got := wakes(base, c.cur); got != c.want {
			t.Errorf("%s: wakes = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWaitJobIDs(t *testing.T) {
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(e.root)
	j := e.runCmd("task-1/code-check", "exit 3")
	r := runWait(j.ID, "--timeout", "10s")
	if want := j.ID + " exit 3 log " + j.Log + "\n"; r.code != 3 || r.out != want {
		t.Errorf("wait %s = %+v, want exit 3 and %q", j.ID, r, want)
	}
	if r := runWait("jnope"); r.code != 2 || !strings.Contains(r.out, "unknown job jnope") {
		t.Errorf("wait on an unknown job = %+v, want exit 2", r)
	}
	if r := runWait(j.ID, "--timeout", "later"); r.code != 2 {
		t.Errorf("bad duration with an id = %+v, want exit 2", r)
	}
}

func TestStepGuardAllowsRunningAndReadyCommand(t *testing.T) {
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d := e.next()
	if err := stepGuard(ctx, e.root, "plan-review"); err != nil {
		t.Errorf("running agent step refused: %v", err)
	}
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	e.write("a.txt", "alpha\n")
	e.agentDone(d, "task-1/implement", writerDone)

	// task-1/code-check is ready, not running: its run line must pass.
	if got := e.ids(e.check()); len(got) != 1 || got[0] != "task-1/code-check" {
		t.Fatalf("ready = %v, want [task-1/code-check]", got)
	}
	if err := stepGuard(ctx, e.root, "task-1/code-check"); err != nil {
		t.Errorf("ready command step refused: %v", err)
	}

	// With its job alive the step is no longer ready, and still passes.
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), "task-1/code-check", []string{"sleep", "30"}, e.root, tree, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job alive", func() bool {
		got, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && jobs.Alive(got)
	})
	if err := stepGuard(ctx, e.root, "task-1/code-check"); err != nil {
		t.Errorf("command step with an alive job refused: %v", err)
	}
	if err := jobs.Stop(st.JobsDir(), j.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStepGuardRefusesUnknown(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := stepGuard(ctx, e.root, "task-1/implement"); err == nil || err.Error() != "no active run; drop --step outside a run" {
		t.Errorf("guard with no run = %v", err)
	}
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	e.next()
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["task-9/implement"+state.ArchiveMarker+"1"] = &state.StepRecord{ID: "task-9/implement", State: state.StepRunning}
		rs.Steps["human/zzz"] = &state.StepRecord{ID: "human/zzz", State: state.StepRunning}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"bogus", "task-9/implement", "task-9/implement@r1", "task-1/code-check", "gate/tests"} {
		err := stepGuard(ctx, e.root, id)
		want := "step " + id + " is not running; running steps: human/zzz, plan-review; copy the run line from your brief"
		if err == nil || err.Error() != want {
			t.Errorf("guard %q = %v, want %q", id, err, want)
		}
	}

	// A finished run admits no step.
	if err := st.Update(func(rs *state.RunState) error {
		now := time.Now()
		rs.Finished = &now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := stepGuard(ctx, e.root, "plan-review"); err == nil {
		t.Error("guard admitted a step of a finished run")
	}
}
