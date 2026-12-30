package engine

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/model"
)

// wireCheckCmd runs `spindle check` in e's repo and returns its exit code
// and output.
func wireCheckCmd(t *testing.T, e *env) (int, string) {
	t.Helper()
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	code := CheckCommand().Run(context.Background(), nil, &out, &errb)
	if errb.Len() > 0 {
		t.Fatalf("check stderr %q", errb.String())
	}
	return code, out.String()
}

// wireTwoWriters is startTwoWriters on the real clock: spindle check runs
// with the wall clock, so a fixed test clock would make it chase the steps.
// Each task's file sits in its own directory, so task-2's running writer
// does not hold task-1's code check (R15).
func wireTwoWriters(t *testing.T) *env {
	t.Helper()
	RegisterDispatchHarness(testDispatchHarness)
	e := newEnv(t)
	e.realClock(0)
	e.startPlan(tk{"1", "A", files("a/a.txt"), "test = \"true\"\nrisk = []\n"}, tk{"2", "B", files("b/b.txt"), "test = \"true\"\nrisk = []\n"})
	e.next()
	return e
}

const wireTask2Line = "dispatch task-2/implement: issued, no agent started (spindle next task-2/implement reprints it)\n"

func TestDispatchWireCheckExits2(t *testing.T) {
	e := wireTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	// A locked pass persists task-1's dispatch time, so it stays a dispatched
	// record after task-1 is done.
	e.next()
	// Only an undispatched step: check blocks the turn end with exit 2.
	if code, out := wireCheckCmd(t, e); code != 2 || out != wireTask2Line {
		t.Fatalf("check = %d %q, want 2 %q", code, out, wireTask2Line)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 1 {
		t.Fatalf("block count = %d, want 1", n)
	}
	// A ready step and an undispatched one: the dispatch line prints before
	// `run spindle next`, and no step id prints there.
	e.write("a/a.txt", "alpha\n")
	st, _ := e.rs()
	e.reportFor(model.Step{Report: st.ReportPath("task-1/implement", 1)}, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	e.next()
	want := wireTask2Line + "run spindle next\n"
	if code, out := wireCheckCmd(t, e); code != 2 || out != want {
		t.Fatalf("check = %d %q, want 2 %q", code, out, want)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 2 {
		t.Fatalf("block count = %d, want 2", n)
	}
	// The cap is spent: the ready step alone keeps exit 2, the line is gone.
	if code, out := wireCheckCmd(t, e); code != 2 || out != "run spindle next\n" {
		t.Fatalf("check after cap = %d %q", code, out)
	}
}

func TestDispatchWireWaitNeverCounts(t *testing.T) {
	e := wireTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	st, _ := e.rs()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if d := e.check(); len(d.Undispatched) == 0 {
			t.Fatal("Check lists no undispatched candidate; the test proves nothing")
		}
		if _, _, err := runView(ctx, e.root, st); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckAsk(ctx, e.root, e.opts()); err != nil {
			t.Fatal(err)
		}
		Reprint(ctx, e.root, []string{"task-2/implement"}, io.Discard, io.Discard)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 0 {
		t.Fatalf("a read-only evaluation counted %d blocks", n)
	}
	// The same state blocks under check itself.
	if code, _ := wireCheckCmd(t, e); code != 2 {
		t.Fatalf("check exit %d, want 2", code)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 1 {
		t.Fatalf("check block count = %d, want 1", n)
	}
}

func TestDispatchWirePassReadsFact(t *testing.T) {
	e := startTwoWriters(t)
	t1 := time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)
	writeDispatchFact(t, e, "task-1/implement", 1, t1, testDispatchHarness)
	// A read-only pass does not persist the fact.
	e.check()
	if _, rs := e.rs(); rs.Steps["task-1/implement"].Dispatched != nil {
		t.Fatal("Check saved the dispatch time")
	}
	e.next()
	_, rs := e.rs()
	if got := rs.Steps["task-1/implement"].Dispatched; got == nil || !got.Equal(t1) {
		t.Fatalf("task-1 Dispatched = %v, want %v", got, t1)
	}
	if got := rs.Steps["task-2/implement"].Dispatched; got != nil {
		t.Fatalf("task-2 has no fact: Dispatched = %v", got)
	}
	// A locked pass never counts a block.
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 0 {
		t.Fatalf("next counted %d blocks", n)
	}
}
