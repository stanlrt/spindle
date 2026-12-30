package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
)

// The consultant asks for a replan and the replan keeps the plan. The run asks
// the human once instead of issuing the replan again, and goes on with the
// answer.
func TestReplanThatKeepsThePlanAsksTheHuman(t *testing.T) {
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"a.txt"}}))
	drives(t, b,
		map[string]fuzz.Outcome{"task-1.1/implement": {Status: model.StatusBlockedDesign, Writes: []string{"a.txt"}}},
		map[string]fuzz.Outcome{"task-1.1/consultant": {Status: model.StatusReplan}},
		map[string]fuzz.Outcome{"task-1.1/replan": {Status: model.StatusReplanned}},
	)
	h := readyStep(t, b, graph.HumanTaskStep("consultant", "1.1"))
	if !strings.Contains(h.Reason, "kept the plan") {
		t.Errorf("reason %q does not say that the replan kept the plan", h.Reason)
	}
	b.answerNote(h, "write it in one file")
	impl := readyStep(t, b, "task-1.1/implement")
	_, rs := b.e.rs()
	if in := rs.Steps["task-1.1/implement"].Inputs; !slices.Contains(in, rs.Steps[h.ID].Report) {
		t.Errorf("inputs %v lack the answer %s", in, rs.Steps[h.ID].Report)
	}
	if err := b.Finish(impl, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	mustFinishClean(t, b, adoptRunning(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)), "a.txt")
	if n := b.attempts("task-1.1/replan"); n != 1 {
		t.Errorf("the replan ran %d times, want 1", n)
	}
}
