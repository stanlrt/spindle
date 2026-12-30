package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// waveReviewed is a run in which final/review ran reruns times again in a row
// and is stale because of a.go.
func waveReviewed(reruns int) Input {
	in := finalInput()
	r := rec(FinalReviewStep, model.StatusPass, 20)
	r.Started, r.Attempt, r.Reruns = at(15), reruns+1, reruns
	put(&in, r, rec(FinalRefactorStep, model.StatusPass, 20))
	in.Stale[FinalReviewStep] = true
	in.Changed = map[string][]string{FinalReviewStep: {"a.go"}}
	return in
}

// A review that a chase ended keeps the count of its reruns: the review that
// takes its place is the same rerun.
func TestRerunCountOutlivesALostReview(t *testing.T) {
	in := waveReviewed(1)
	if a := find(t, Decide(in), FinalReviewStep); a.Reruns != 2 || !slices.Equal(a.Changed, []string{"a.go"}) {
		t.Fatalf("rerun after a finished review = %d with %v, want 2 with a.go", a.Reruns, a.Changed)
	}
	lost := rec(FinalReviewStep, "", 25)
	lost.Started, lost.State, lost.Attempt, lost.Reruns = at(21), state.StepStale, 3, 2
	delete(in.Run.Steps, FinalReviewStep)
	in.Run.Steps[FinalReviewStep+"@r1"] = lost
	in.Run.Chart = nil
	if a := find(t, Decide(in), FinalReviewStep); a.Reruns != 2 {
		t.Errorf("rerun in the place of a lost one = %d, want 2", a.Reruns)
	}
}

// Every rerun counts that follows no new work, whatever made the review stale.
func TestReviewAsksAfterTwoReruns(t *testing.T) {
	in := waveReviewed(maxReruns)
	if a := find(t, Decide(in), HumanFinalReviewStep); !strings.Contains(a.Step.Reason, "a.go") {
		t.Errorf("reason %q does not name a.go", a.Step.Reason)
	}
	// A commit that only a final review sees is new work.
	put(&in, rec("parent-1/commit", model.StatusPass, 22))
	if a := find(t, Decide(in), FinalReviewStep); a.Reruns != 0 {
		t.Errorf("rerun after a commit = %d, want 0", a.Reruns)
	}
}

// A final review does not stand once a task or a parent committed after it
// started; a step that commits nothing leaves it alone.
func TestFinalReviewIsNotCurrentAfterACommit(t *testing.T) {
	for id, want := range map[string]bool{"parent-1/commit": true, "task-2/commit": true, "task-2/review": false} {
		in := waveReviewed(0)
		in.Stale, in.Changed = map[string]bool{}, nil
		put(&in, rec(id, model.StatusPass, 18)) // while the review ran
		if got := slices.Contains(ids(Decide(in).Ready), FinalReviewStep); got != want {
			t.Errorf("after %s: final/review ready %v, want %v", id, got, want)
		}
	}
}

// The delta after a wave starts at the tree the review was shown, which an
// edit made before the wave is not in.
func TestWaveBaseIsTheShownTree(t *testing.T) {
	in := waveReviewed(0)
	in.Run.Steps[FinalReviewStep].Shown = &state.Shown{Tree: "shown"}
	fix := rec(FinalFixStep("1"), model.StatusDone, 30)
	fix.BaseTree = "wave"
	put(&in, fix)
	in.Run.FixWaves = 1
	if a := find(t, Decide(in), FinalReviewStep); a.Base != "shown" {
		t.Errorf("base %q, want the shown tree", a.Base)
	}
}

// settledQuestion: the question about a review closes when the review stands
// again and when its task committed or left the plan.
func TestSettledReviewQuestion(t *testing.T) {
	ask := HumanTaskStep("review", "1")
	open := func() Input {
		in := baseInput()
		r := rec("task-1/review", model.StatusPass, 20)
		r.Started, r.Reruns = at(15), maxReruns
		put(&in, rec("task-1/implement", model.StatusDone, 10), r, running(ask, model.StepKindHuman))
		in.Stale["task-1/review"] = true
		return in
	}
	for _, c := range []struct {
		name   string
		change func(in *Input)
		want   bool
	}{
		{"its cause holds", func(*Input) {}, false},
		{"the review is current again", func(in *Input) { in.Stale = map[string]bool{} }, true},
		{"a writer finished after the review", func(in *Input) { put(in, rec("task-1/fix-1", model.StatusDone, 30)) }, true},
		{"its task committed", func(in *Input) { setItem(in, "1", state.ItemState{Committed: true}) }, true},
		{"its task left the plan", func(in *Input) { in.Plan = mkPlan(leaf("2", "b.go")) }, true},
	} {
		in := open()
		c.change(&in)
		if got := newWalker(in).settledQuestion(ask); got != c.want {
			t.Errorf("%s: settled %v, want %v", c.name, got, c.want)
		}
		archived := slices.ContainsFunc(Decide(in).Effects, func(e RunEffect) bool { return e.Kind == RunEffectArchiveStep && e.Step == ask })
		if archived != c.want {
			t.Errorf("%s: archived %v, want %v", c.name, archived, c.want)
		}
	}
}
