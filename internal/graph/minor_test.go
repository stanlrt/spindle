package graph

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// TestTaskReviewMinorsReachFirstFinalFix is gap 68: a task review that
// reports a minor finding keeps it, whether its status is pass or
// pass-minor, and the first final fix wave lists every kept report.
func TestTaskReviewMinorsReachFirstFinalFix(t *testing.T) {
	in := finalInput()
	in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
	in.Run.Batches = [][]model.TaskID{{"1", "2"}}
	in.BranchClasses = map[string][]string{"backend": {"a.go", "b.go"}}

	r1 := rec("task-1/review", model.StatusPass, 5)
	r1.Report = "/r/task-1-review.md"
	r2 := rec("task-2/review", model.StatusPassMinor, 6)
	r2.Report = "/r/task-2-review.md"
	for _, r := range []*state.StepRecord{r1, r2} {
		setItem(&in, string(r.Task), state.ItemState{})
		put(&in, r)
		Apply(in.Run, r, minorReport(), in.Cfg, nil)
	}
	want := []string{"/r/task-1-review.md", "/r/task-2-review.md"}
	if !slices.Equal(in.Run.MinorFindings, want) {
		t.Fatalf("minors = %v, want %v", in.Run.MinorFindings, want)
	}

	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	put(&in, rec("task-2/commit", model.StatusDone, 11))
	allPass(&in, 20, "final/review", "final/refactor")
	a := find(t, Decide(in), "final/fix-1")
	if !slices.Equal(a.Inputs, want) {
		t.Errorf("final/fix-1 inputs = %v, want %v", a.Inputs, want)
	}
}

// TestReReviewKeepsEarlierMinor: a later review of the same task, clean or
// not, never drops a path an earlier review recorded.
func TestReReviewKeepsEarlierMinor(t *testing.T) {
	run := newRun(state.ItemState{})
	first := rec("task-1/review", model.StatusFail, 1)
	first.Task, first.Report = "1", "/r/rv1.md"
	run.Steps[first.ID] = first
	Apply(run, first, failMinorReport(), testCfg(), nil)

	again := rec("task-1/review", model.StatusPass, 3)
	again.Task, again.Report = "1", "/r/rv2.md"
	run.Items["1"] = &state.ItemState{}
	run.Steps[again.ID] = again
	Apply(run, again, minorReport(), testCfg(), nil)

	clean := rec("task-1/review", model.StatusPass, 5)
	clean.Task, clean.Report = "1", "/r/rv3.md"
	run.Items["1"] = &state.ItemState{}
	run.Steps[clean.ID] = clean
	Apply(run, clean, nil, testCfg(), nil)

	if want := []string{"/r/rv1.md", "/r/rv2.md"}; !slices.Equal(run.MinorFindings, want) {
		t.Errorf("minors = %v, want %v", run.MinorFindings, want)
	}
}
