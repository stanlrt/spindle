package engine

import (
	"context"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestInheritInputs(t *testing.T) {
	for id, want := range map[string]bool{
		"final/review":     false,
		"final/refactor":   false,
		"task-1/implement": true,
		"final/fix-1":      true,
	} {
		if got := inheritInputs(id); got != want {
			t.Errorf("inheritInputs(%q) = %v, want %v", id, got, want)
		}
	}
}

// A final review re-run after a fix wave that consumed every minor starts
// with nil Inputs; a task step still falls back to its live record's Inputs.
func TestFinalRerunDropsFixedMinors(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	steps := []model.Step{
		{ID: "final/review", Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			Statuses: []model.Status{model.StatusPass}},
		{ID: "final/refactor", Kind: model.StepKindAgent, Role: model.RoleRefactorReviewer,
			Statuses: []model.Status{model.StatusPass}},
		{ID: "task-1/code-review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer, Task: "1",
			Statuses: []model.Status{model.StatusPass}},
	}
	inputs := map[string][]string{"final/review": {"r1.md"}, "final/refactor": {"r1.md"}, "task-1/code-review": {"x.md"}}
	var dec graph.Decision
	for _, s := range steps {
		p.rs.Steps[s.ID] = &state.StepRecord{ID: s.ID, Kind: s.Kind, Role: s.Role, Task: s.Task,
			State: state.StepDone, Attempt: 1, Inputs: inputs[s.ID]}
		dec.Ready = append(dec.Ready, graph.Action{Step: s})
	}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"final/review", "final/refactor"} {
		if got := p.rs.Steps[id]; got.Attempt != 2 || got.Inputs != nil {
			t.Errorf("%s re-run: attempt %d inputs %v, want attempt 2 and nil inputs", id, got.Attempt, got.Inputs)
		}
	}
	if got := p.rs.Steps["task-1/code-review"]; !slices.Equal(got.Inputs, []string{"x.md"}) {
		t.Errorf("task-1/code-review re-run inputs %v, want [x.md]", got.Inputs)
	}
}
