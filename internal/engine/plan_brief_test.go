package engine

import (
	"os"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/state"
)

// The first plan review has no previous plan; a re-review after an adopted
// fix names the copy of the plan the first round reviewed.
func TestPlanReviewBriefPreviousPlan(t *testing.T) {
	e, s, _ := planReviewRunning(t)
	b, err := os.ReadFile(s.Brief)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "Previous reviewed plan:") {
		t.Errorf("the first plan-review brief names a previous plan:\n%s", b)
	}

	st, rs := e.rs()
	proposed := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	text := planText("feat", "demo", three("")...) + "\n#### A heading the reviewer added.\n"
	if err := os.WriteFile(proposed, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	e.reportFor(s, "status = \"fixed\"\n")
	e.mustDone(graph.PlanReviewStep, "", DoneOpts{})
	s2 := e.step(e.next(), graph.PlanReviewStep)
	_, rs = e.rs()
	if rs.PlanVersion != 2 {
		t.Fatalf("plan version %d, want 2", rs.PlanVersion)
	}
	b, err = os.ReadFile(s2.Brief)
	if err != nil {
		t.Fatal(err)
	}
	prev := st.PlanCopyPath(1)
	if !strings.Contains(string(b), "Previous reviewed plan: "+prev) {
		t.Errorf("the re-review brief does not name %s:\n%s", prev, b)
	}
	if _, err := os.Stat(prev); err != nil {
		t.Errorf("previous plan copy: %v", err)
	}
}

// Only a re-review round of an uninterrupted episode names a previous plan:
// a first review after an edit adopted before it (version 2, round 0), or a
// review whose episode a replan interrupted, reviews the whole plan.
func TestPreviousReviewedPlan(t *testing.T) {
	st := state.Open(t.TempDir(), "r")
	for _, tc := range []struct {
		name    string
		version int
		review  state.ReviewEpisode
		want    string
	}{
		{"first review", 1, state.ReviewEpisode{Episode: 1}, ""},
		{"first review after an adopted edit", 2, state.ReviewEpisode{Episode: 1}, ""},
		{"new episode after a structural edit", 3, state.ReviewEpisode{Episode: 2}, ""},
		{"interrupted episode", 4, state.ReviewEpisode{Episode: 1, Round: 1, Interruptions: 1}, ""},
		{"re-review of a fix", 3, state.ReviewEpisode{Episode: 2, Round: 1}, st.PlanCopyPath(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := &state.RunState{Mode: "plan", PlanVersion: tc.version, Chart: &state.ChartState{Review: tc.review}}
			p := &pass{rs: rs, store: st}
			if got := p.previousReviewedPlan(); got != tc.want {
				t.Errorf("previousReviewedPlan = %q, want %q", got, tc.want)
			}
		})
	}
}
