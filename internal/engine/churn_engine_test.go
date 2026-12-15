package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// runningJob starts a long job for step on the current tree and waits until
// its command runs. The job is stopped by its id when the test ends.
func (e *env) runningJob(step string) jobs.Job {
	e.t.Helper()
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), step, []string{"sleep", "60"}, e.root, tree, time.Hour)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = jobs.Stop(st.JobsDir(), j.ID) })
	waitFor(e.t, "running", func() bool {
		g, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && jobs.State(g, time.Now()) == jobs.StateRunning
	})
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	return got
}

// threeApart is three with each task's file in its own directory. A code
// check is held while a running writer has a file in its package directory
// (R15), so root files would hold task 1's check while task 2 is written.
func threeApart() []tk {
	return []tk{
		{"1", "One", files("a/a.txt"), "test = \"true\"\nrisk = []\n"},
		{"2", "Two", files("b/b.txt"), "test = \"true\"\nrisk = []\n"},
	}
}

// codeCheckRuns drives task 1 of threeApart until task-1/code-check runs a
// job.
func (e *env) codeCheckRuns() jobs.Job {
	e.t.Helper()
	e.startPlan(threeApart()...)
	d := e.next()
	e.write("a/a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.step(e.next(), "task-1/code-check")
	return e.runningJob("task-1/code-check")
}

// countNotes counts the ledger notes that contain substr.
func (e *env) countNotes(substr string) int {
	n := 0
	for _, ev := range e.ledger() {
		if ev.Kind == state.KindNote && strings.Contains(ev.Text, substr) {
			n++
		}
	}
	return n
}

// noStopSteps fails the test when d holds a job stop step.
func noStopSteps(t *testing.T, d graph.Decision) {
	t.Helper()
	for _, a := range d.Ready {
		if strings.HasPrefix(a.Step.ID, "job-") && strings.HasSuffix(a.Step.ID, "/stop") {
			t.Errorf("control step %s emitted", a.Step.ID)
		}
	}
}

// R5: a stale running job is stopped by the pass itself, once, with a note;
// its step is issued again and no control step reaches the controller.
func TestChurnEngineStopsStaleRunningJob(t *testing.T) {
	e := newEnv(t)
	j := e.codeCheckRuns()
	e.write("a/a.txt", "changed while the check ran\n")

	d := e.next()
	want := "stopped job " + j.ID + ": stale: files in the job's scope changed since its tree " + j.Tree[:7]
	if !e.hasLedger(state.KindNote, want) {
		t.Errorf("no note %q", want)
	}
	g, err := jobs.Get(e.rsStore().JobsDir(), j.ID)
	if err != nil || jobs.Alive(g) || !g.Stopped {
		t.Errorf("stale job not stopped: %+v %v", g, err)
	}
	noStopSteps(t, d)
	if got := e.ids(d); !slices.Contains(got, "task-1/code-check") {
		t.Errorf("stopped job's step not issued again: ready %v waiting %v", got, d.Waiting)
	}

	e.next()
	if n := e.countNotes("stopped job " + j.ID); n != 1 {
		t.Errorf("%d stop notes, want 1", n)
	}
}

// R5: a stop that fails leaves a note naming the error and no control step.
func TestChurnEngineStaleStopFails(t *testing.T) {
	e := newEnv(t)
	j := e.codeCheckRuns()
	e.write("a/a.txt", "changed while the check ran\n")

	o := e.opts()
	o.stopJob = func(string, string) error { return errors.New("signal refused") }
	d, err := Next(context.Background(), e.root, o)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if !e.hasLedger(state.KindNote, "stop of job "+j.ID+" failed") || !e.hasLedger(state.KindNote, "signal refused") {
		t.Errorf("no failed-stop note naming the error: %+v", e.ledger())
	}
	if e.hasLedger(state.KindNote, "stopped job "+j.ID) {
		t.Error("failed stop noted as a stop")
	}
	noStopSteps(t, d)
	if g, err := jobs.Get(e.rsStore().JobsDir(), j.ID); err != nil || !jobs.Alive(g) {
		t.Errorf("job not alive after a failed stop: %+v %v", g, err)
	}
	// A stop that keeps failing is noted once per job, not on every pass.
	if _, err := Next(context.Background(), e.root, o); err != nil {
		t.Fatalf("second Next: %v", err)
	}
	if n := e.countNotes("stop of job " + j.ID + " failed"); n != 1 {
		t.Errorf("%d failed-stop notes after two passes, want 1", n)
	}
}

// R5: spindle check never stops a job.
func TestChurnEngineCheckStopsNothing(t *testing.T) {
	e := newEnv(t)
	j := e.codeCheckRuns()
	e.write("a/a.txt", "changed while the check ran\n")

	noStopSteps(t, e.check())
	if g, err := jobs.Get(e.rsStore().JobsDir(), j.ID); err != nil || !jobs.Alive(g) || g.Stopped {
		t.Errorf("check stopped the job: %+v %v", g, err)
	}
	if e.hasLedger(state.KindNote, "stopped job "+j.ID) {
		t.Error("check wrote a stop note")
	}
}

// R6: a status write from done counts a step with an alive job as running.
func TestChurnEngineDoneStatusShowsLiveJob(t *testing.T) {
	e := newEnv(t)
	e.startPlan(threeApart()...)
	d := e.next()
	e.write("a/a.txt", "a\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.step(e.next(), "task-1/code-check")
	e.runningJob("task-1/code-check")

	e.write("b/b.txt", "b\n")
	e.agentDone(d, "task-2/implement", writerDone)
	s := e.snap()
	if !slices.Contains(s.Running, "task-1/code-check") || !slices.Contains(s.Jobs, "task-1/code-check") {
		t.Errorf("status after done: running %v jobs %v, want task-1/code-check in both", s.Running, s.Jobs)
	}
}

// R14: a metrics entry carries the dispatch time of a dispatched step, and
// no dispatched key for a step that was never dispatched.
func TestChurnEngineMetricsDispatched(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	t1 := time.Date(2026, 12, 13, 0, 0, 30, 0, time.UTC)
	writeDispatchFact(t, e, "task-1/implement", 1, t1, testDispatchHarness)
	e.next()
	e.write("a.txt", "a\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	e.next()

	hist, err := workspace.HistoryDir(e.root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(hist, "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		seen[m["step"].(string)] = m
	}
	impl, check := seen["task-1/implement"], seen["task-1/code-check"]
	if impl == nil || check == nil {
		t.Fatalf("metrics steps: %v", seen)
	}
	if got := impl["dispatched"]; got != t1.Format(time.RFC3339) {
		t.Errorf("implement dispatched = %v, want %s", got, t1.Format(time.RFC3339))
	}
	if _, ok := check["dispatched"]; ok {
		t.Errorf("never-dispatched step has a dispatched key: %v", check)
	}
}
