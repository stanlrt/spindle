package graph

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func writerAction(id string, role model.Role) Action {
	return Action{Step: model.Step{ID: id, Kind: model.StepKindAgent, Role: role}}
}

func runningRun(ids ...string) *state.RunState {
	rs := &state.RunState{Steps: map[string]*state.StepRecord{}}
	for _, id := range ids {
		rs.Steps[id] = &state.StepRecord{ID: id, Role: model.RoleImplementer, State: state.StepRunning}
	}
	return rs
}

func readyIDs(d Decision) []string {
	var out []string
	for _, a := range d.Ready {
		out = append(out, a.Step.ID)
	}
	return out
}

func TestHoldWritersHoldsBeyondCap(t *testing.T) {
	rs := runningRun("task-1/implement")
	d := Decision{Ready: []Action{
		writerAction("task-2/implement", model.RoleImplementer),
		writerAction("task-3/implement", model.RoleImplementer),
		writerAction("task-4/implement", model.RoleImplementer),
	}}
	HoldWriters(&d, rs, 2)
	if got, want := readyIDs(d), []string{"task-2/implement"}; !slices.Equal(got, want) {
		t.Errorf("Ready = %v, want %v", got, want)
	}
	want := []string{
		"task-3/implement: writer admission: 1 running, max_writers 2",
		"task-4/implement: writer admission: 1 running, max_writers 2",
	}
	if !slices.Equal(d.Held, want) {
		t.Errorf("Held = %q, want %q", d.Held, want)
	}
	if len(d.Waiting) != 0 {
		t.Errorf("Waiting = %q, want empty while a step is ready", d.Waiting)
	}
}

func TestHoldWritersHeldStepsNotMarkedRunning(t *testing.T) {
	rs := runningRun("task-1/implement")
	d := Decision{Ready: []Action{
		writerAction("task-2/implement", model.RoleImplementer),
		writerAction("task-3/fix-1", model.RoleFixer),
	}}
	HoldWriters(&d, rs, 1)
	if len(d.Ready) != 0 {
		t.Errorf("Ready = %v, want none: markRunning must see no held step", readyIDs(d))
	}
	if len(rs.Steps) != 1 {
		t.Errorf("Steps = %d records, want 1: HoldWriters must not add records", len(rs.Steps))
	}
	for _, id := range []string{"task-2/implement", "task-3/fix-1"} {
		if rs.Steps[id] != nil {
			t.Errorf("held step %s has a record", id)
		}
	}
}

func TestHoldWritersWaitWithOnlyHeld(t *testing.T) {
	rs := runningRun("task-2/implement", "task-1/implement")
	rs.Steps["task-9/fix-1"] = &state.StepRecord{ID: "task-9/fix-1", Role: model.RoleFixer, State: state.StepDone}
	rs.Steps["task-5/review"] = &state.StepRecord{ID: "task-5/review", Role: model.RoleTaskReviewer, State: state.StepRunning}
	d := Decision{Ready: []Action{writerAction("task-3/implement", model.RoleImplementer)}}
	HoldWriters(&d, rs, 2)
	if len(d.Ready) != 0 {
		t.Fatalf("Ready = %v, want none", readyIDs(d))
	}
	if want := []string{"task-3/implement: writer admission: 2 running, max_writers 2"}; !slices.Equal(d.Held, want) {
		t.Errorf("Held = %q, want %q", d.Held, want)
	}
	want := []string{
		"task-1/implement: running (holds writer admission)",
		"task-2/implement: running (holds writer admission)",
	}
	if !slices.Equal(d.Waiting, want) {
		t.Errorf("Waiting = %q, want %q", d.Waiting, want)
	}
}

func TestHoldWritersNeverHoldsNonWriters(t *testing.T) {
	rs := runningRun("task-1/implement", "task-2/implement", "task-3/implement")
	d := Decision{Ready: []Action{
		{Step: model.Step{ID: "task-1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer}},
		{Step: model.Step{ID: "task-4/code-check", Kind: model.StepKindCommand}},
		{Step: model.Step{ID: "task-5/commit", Kind: model.StepKindAuto}},
		writerAction("task-6/implement", model.RoleImplementer),
	}}
	HoldWriters(&d, rs, 2)
	if got, want := readyIDs(d), []string{"task-1/review", "task-4/code-check", "task-5/commit"}; !slices.Equal(got, want) {
		t.Errorf("Ready = %v, want %v", got, want)
	}
	if want := []string{"task-6/implement: writer admission: 3 running, max_writers 2"}; !slices.Equal(d.Held, want) {
		t.Errorf("Held = %q, want %q", d.Held, want)
	}
	if len(d.Waiting) != 0 {
		t.Errorf("Waiting = %q, want empty while a step is ready", d.Waiting)
	}
}

func TestHoldWritersUnderCapHoldsNothing(t *testing.T) {
	d := Decision{Ready: []Action{
		writerAction("task-1/implement", model.RoleImplementer),
		writerAction("task-2/implement", model.RoleImplementer),
	}}
	HoldWriters(&d, runningRun(), 2)
	if len(d.Ready) != 2 || d.Held != nil || d.Waiting != nil {
		t.Errorf("Ready = %v, Held = %q, Waiting = %q, want 2 ready and nothing held", readyIDs(d), d.Held, d.Waiting)
	}
}

func TestHoldWritersCountsRunningFixer(t *testing.T) {
	rs := runningRun("task-1/implement")
	rs.Steps["task-2/fix-1"] = &state.StepRecord{ID: "task-2/fix-1", Role: model.RoleFixer, State: state.StepRunning}
	d := Decision{Ready: []Action{writerAction("task-1/fix-1", model.RoleFixer)}}
	HoldWriters(&d, rs, 2)
	if want := []string{"task-1/fix-1: writer admission: 2 running, max_writers 2"}; !slices.Equal(d.Held, want) {
		t.Errorf("Held = %q, want %q", d.Held, want)
	}
	want := []string{
		"task-1/implement: running (holds writer admission)",
		"task-2/fix-1: running (holds writer admission)",
	}
	if !slices.Equal(d.Waiting, want) {
		t.Errorf("Waiting = %q, want %q", d.Waiting, want)
	}
}
