package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// replanReady drives leaf 1 of three("") over the diff limit, so the next
// decision emits task-1/replan.
func replanReady(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	e.step(e.next(), "task-1/replan")
	return e
}

// editPlan changes plan.md in place, as a plan-mode replan does.
func editPlan(t *testing.T, e *env) {
	t.Helper()
	plan := filepath.Join(e.root, "plan.md")
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, append(b, []byte("\nSplit later.\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReplanArchivesRunningPlanReview(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		e := replanReady(t)
		// The controller edits the plan in place, and a Next runs before
		// the replan reports: drift adopts the plan and starts a plan
		// review (D2, gap 56 review F-1).
		editPlan(t, e)
		e.step(e.next(), "plan-review")
		_, rs := e.rs()
		if r := rs.Steps["plan-review"]; r == nil || r.State != state.StepRunning {
			t.Fatalf("plan-review not running after the drift: %+v", r)
		}
		attempt := rs.Steps["plan-review"].Attempt
		e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
		// The drifted plan is a changed plan: the task records are archived.
		if !e.hasLedger("replan", "replanned task 1") || e.hasLedger("replan", replanKept) {
			t.Error("a plan drifted while the replan ran counted as kept")
		}
		_, rs = e.rs()
		if rs.Steps["task-1/implement"] != nil || rs.Steps["task-1/implement@r1"] == nil || rs.PlanReviews != 0 {
			t.Errorf("after the replan: keys %v reviews %d", sortedKeys(rs.Steps), rs.PlanReviews)
		}
		if rs.Steps["plan-review"] != nil {
			t.Fatal("the running plan-review is still live")
		}
		e.assertArchivedNotRunning(rs, "plan-review@r1")
		if a := rs.Steps["plan-review@r1"]; a.State != state.StepStale || a.Attempt != attempt {
			t.Errorf("archived plan-review %+v", a)
		}
		// Its late result is refused as dropped, not as an unknown step.
		err := e.done("plan-review", model.StatusPass, DoneOpts{})
		if !errors.Is(err, ErrResultDropped) {
			t.Fatalf("late plan-review result: %v", err)
		}
		if !e.hasLedger("note", "result of plan-review dropped") {
			t.Error("no drop note")
		}
		// The plan review is emitted again, as a new attempt.
		e.step(e.next(), "plan-review")
		if _, rs := e.rs(); rs.Steps["plan-review"].Attempt != attempt+1 {
			t.Errorf("re-emitted plan-review %+v", rs.Steps["plan-review"])
		}
	})
	t.Run("finished", func(t *testing.T) {
		e := replanReady(t)
		editPlan(t, e)
		e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
		_, rs := e.rs()
		if rs.Steps["plan-review"] != nil || rs.Steps["plan-review@r1"] != nil {
			t.Errorf("a finished plan-review is not deleted: %v", sortedKeys(rs.Steps))
		}
		if err := e.done("plan-review", model.StatusPass, DoneOpts{}); err == nil || errors.Is(err, ErrResultDropped) {
			t.Errorf("result for a deleted finished plan-review: %v", err)
		}
	})
	t.Run("seed 41", func(t *testing.T) {
		// The fuzz episode that pinned D2 ends with no pass error. Its
		// stuck half (c.txt, d.txt of the dropped task 1.2) is W1-a, which
		// the D2 fix does not touch, so a violation is allowed only when a
		// remaining known-failing entry explains it.
		r := engineSeed(41).run(t)
		for _, v := range r.Violations {
			if ids := knownIDs(t, v, r); v.Invariant == "pass-error" || len(ids) == 0 {
				t.Errorf("engine seed 41: end %s, unexplained violation %v (known %v)", r.End, v, ids)
			}
		}
	})
}

func TestReplanSamePlanKeepsDone(t *testing.T) {
	e := replanReady(t)
	_, before := e.rs()
	for _, id := range []string{"size-check", "batches", "plan-review"} {
		if before.Steps[id] == nil {
			t.Fatalf("%s missing before the replan", id)
		}
	}
	// The controller keeps the plan: no edit, no --plan.
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	_, rs := e.rs()
	if !e.hasLedger("replan", "replan kept the plan; done steps stay") {
		t.Error("no keep event")
	}
	if e.hasLedger("replan", "replanned task 1") {
		t.Error("the same plan counted as a replan")
	}
	for _, id := range []string{"size-check", "batches", "plan-review", "task-1/implement"} {
		if r := rs.Steps[id]; r == nil || r.State != state.StepDone {
			t.Errorf("%s not kept: %+v", id, r)
		}
		if rs.Steps[id+"@r1"] != nil {
			t.Errorf("%s archived", id)
		}
	}
	if rs.PlanVersion != before.PlanVersion || rs.PlanReviews != before.PlanReviews || len(rs.Batches) != len(before.Batches) {
		t.Errorf("plan v%d reviews %d batches %d, want v%d reviews %d batches %d",
			rs.PlanVersion, rs.PlanReviews, len(rs.Batches), before.PlanVersion, before.PlanReviews, len(before.Batches))
	}
	if rs.Items["1"].Replan != "" {
		t.Errorf("replan reason kept: %q", rs.Items["1"].Replan)
	}
	// The leaf goes on from its done implement step.
	ids := e.ids(e.next())
	for _, id := range ids {
		if id == "plan-review" || id == "task-1/implement" || id == "task-1/replan" {
			t.Errorf("%s emitted again after keeping the plan (ready %v)", id, ids)
		}
	}
}

// knownIDs returns the known-failing entries that explain v.
func knownIDs(t *testing.T, v oracle.Violation, r fuzz.Result) []string {
	t.Helper()
	k, err := oracle.LoadKnownFailing(filepath.Join(testdataDir, "known-failing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return k.Match(v, r.Facts())
}

// fixWrites drives leaf 1.1 (b.txt) through a failing code check to a fix
// that reports status and writes b.txt plus the undeclared c.txt.
func fixWrites(t *testing.T, status model.Status) *engineBackend {
	t.Helper()
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement":  {Status: model.StatusDone, Writes: []string{"b.txt"}},
		"task-1.1/code-check": {Exit: 1},
		"task-1.1/fix-1":      {Status: status, Writes: []string{"b.txt", "c.txt"}},
	})
	return b
}

func TestFixUndeclaredWritePromotes(t *testing.T) {
	t.Run("done", func(t *testing.T) {
		b := fixWrites(t, model.StatusDone)
		_, rs := b.e.rs()
		if r := rs.Items["1.1"].Replan; !strings.Contains(r, "c.txt") {
			t.Fatalf("fix result not promoted: replan reason %q", r)
		}
		// The W1-N3 episode: c.txt reaches a replan, so the run ends with
		// no unowned uncommitted path.
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		faults{fuzz.FeatUndeclared: {"c.txt"}, fuzz.FeatUndeclaredFix: {"c.txt"}}.note(d)
		r := fuzz.Run(b, d, enginePasses)
		for _, v := range r.Violations {
			if !slices.Contains(knownIDs(t, v, r), "check-ask-finish") {
				t.Errorf("end %s, violation %v", r.End, v)
			}
		}
	})
	t.Run("blocked", func(t *testing.T) {
		b := fixWrites(t, model.StatusBlockedReasoning)
		_, rs := b.e.rs()
		if r := rs.Items["1.1"].Replan; r != "" {
			t.Errorf("a blocked fix promoted: replan reason %q", r)
		}
	})
}
