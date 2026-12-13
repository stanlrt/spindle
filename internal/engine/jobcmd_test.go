package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Errorf("wait.lock = %q, %v; want pid %d", b, err, os.Getpid())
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

	// The holder ends: the lock is free again.
	unlock()
	if r := runWait("--timeout", "100ms"); r.code != 0 || r.out != "no change; run spindle next\n" {
		t.Errorf("wait after the holder ended = %+v, want the no-change line", r)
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
