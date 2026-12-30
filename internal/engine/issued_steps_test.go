package engine

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// TestIssuedStepsListsIssuedStep: a step spindle next has issued is listed
// by check, and only live running records are.
func TestIssuedStepsListsIssuedStep(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	if got := issuedSteps(e.root); !slices.Contains(got, "task-1/implement") {
		t.Errorf("issuedSteps = %v, want task-1/implement", got)
	}
}

// TestRunningStepsSkipsArchivedAndDone: runningSteps lists the sorted ids of
// the live running records only.
func TestRunningStepsSkipsArchivedAndDone(t *testing.T) {
	rs := &state.RunState{Steps: map[string]*state.StepRecord{
		"task-2/implement":     {ID: "task-2/implement", State: state.StepRunning, Kind: model.StepKindAgent},
		"task-1/implement":     {ID: "task-1/implement", State: state.StepRunning, Kind: model.StepKindAgent},
		"task-1/code-check":    {ID: "task-1/code-check", State: state.StepDone, Kind: model.StepKindCommand},
		"task-3/code-check@r1": {ID: "task-3/code-check", State: state.StepRunning, Kind: model.StepKindCommand},
	}}
	if got, want := runningSteps(rs), []string{"task-1/implement", "task-2/implement"}; !slices.Equal(got, want) {
		t.Errorf("runningSteps = %v, want %v", got, want)
	}
}
