package graph

import (
	"reflect"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// factInput is a run with no step records, the adopted plan p and hash h1.
func factInput(p *plan.Plan) Input {
	return Input{
		Run: &state.RunState{
			ID: "r", Mode: "plan", PlanHash: "h1",
			Steps: map[string]*state.StepRecord{},
			Items: map[model.TaskID]*state.ItemState{},
		},
		Plan: p, Cfg: testCfg(), Now: at(120),
	}
}

// editLive sets a known live plan with hash h2 and no problems.
func editLive(in *Input, live *plan.Plan) {
	in.PlanFacts = PlanFacts{LiveHash: "h2", Live: live}
}

func evNames(evs []RunEvent) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Name+" "+e.Step)
	}
	return out
}

func wantEvents(t *testing.T, got []RunEvent, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if g := evNames(got); !reflect.DeepEqual(g, want) {
		t.Errorf("events = %q, want %q", g, want)
	}
}

func TestFactEventsEditStepStarted(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	put(&in, running("task-1/replan", model.StepKindAgent))
	evs, next := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs, "edit-step-started task-1/replan")
	if !reflect.DeepEqual(next.ReplanSteps, []string{"task-1/replan"}) {
		t.Errorf("next.ReplanSteps = %v", next.ReplanSteps)
	}
	// Already seen running: nothing fires again.
	evs, _ = FactEvents(in, next)
	wantEvents(t, evs)
	// A parent replan or an archived replan is not an edit step of S17.3.
	in2 := factInput(mkPlan(leaf("1", "a.go")))
	put(&in2, running("parent-1/replan", model.StepKindAgent))
	in2.Run.Steps["task-1/replan@r1"] = running("task-1/replan", model.StepKindAgent)
	evs, next = FactEvents(in2, state.ChartSeen{})
	wantEvents(t, evs)
	if len(next.ReplanSteps) != 0 {
		t.Errorf("next.ReplanSteps = %v, want none", next.ReplanSteps)
	}
}

func TestFactEventsEditStepDone(t *testing.T) {
	p := mkPlan(leaf("1", "a.go"))
	in := factInput(p)
	put(&in, rec("task-1/replan", model.StatusReplanned, 5))
	seen := state.ChartSeen{ReplanSteps: []string{"task-1/replan"}}
	evs, next := FactEvents(in, seen)
	wantEvents(t, evs, "edit-step-done task-1/replan", "step-done task-1/replan")
	// The live plan is unknown: not changed, no known problem.
	if e := evs[0]; e.Changed || !e.Valid {
		t.Errorf("edit-step-done = %+v, want unchanged and valid", e)
	}
	if len(next.ReplanSteps) != 0 {
		t.Errorf("next.ReplanSteps = %v, want none", next.ReplanSteps)
	}
	if len(seen.ReplanSteps) != 1 {
		t.Error("FactEvents changed seen")
	}

	// A changed live plan with problems: changed, invalid, and no plan-edited.
	in.PlanFacts = PlanFacts{LiveHash: "h2", Live: mkPlan(leaf("1", "a.go", "b.go")), LiveErrs: []error{&plan.Problem{Msg: "bad"}}}
	evs, _ = FactEvents(in, seen)
	wantEvents(t, evs, "edit-step-done task-1/replan", "step-done task-1/replan")
	if e := evs[0]; !e.Changed || e.Valid {
		t.Errorf("edit-step-done = %+v, want changed and invalid", e)
	}

	// A replan record that is gone (archived) also ends the edit step.
	in3 := factInput(p)
	in3.Run.Steps["task-1/replan@r1"] = rec("task-1/replan", model.StatusReplanned, 5)
	evs, _ = FactEvents(in3, seen)
	wantEvents(t, evs, "edit-step-done task-1/replan")
}

// A re-run replan with a new end time is unseen: edit-step-started fires again
// with the step's edit-step-done and step-done.
func TestFactEventsReplanRerunFiresEditStart(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	put(&in, rec("task-1/replan", model.StatusReplanned, 5))
	seen := state.ChartSeen{Done: map[string]time.Time{"task-1/replan": at(4)}}
	evs, _ := FactEvents(in, seen)
	wantEvents(t, evs, "edit-step-started task-1/replan", "edit-step-done task-1/replan", "step-done task-1/replan")
	seen.Done["task-1/replan"] = at(5)
	evs, _ = FactEvents(in, seen)
	wantEvents(t, evs)
}

// A known live hash with no parsed plan and no problems is a change that is
// not valid: the edit step ends changed and invalid.
func TestFactEventsLiveHashWithoutPlanIsInvalid(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	put(&in, rec("task-1/replan", model.StatusReplanned, 5))
	in.PlanFacts = PlanFacts{LiveHash: "h2"}
	evs, _ := FactEvents(in, state.ChartSeen{ReplanSteps: []string{"task-1/replan"}})
	wantEvents(t, evs, "edit-step-done task-1/replan", "step-done task-1/replan")
	if e := evs[0]; !e.Changed || e.Valid {
		t.Errorf("edit-step-done = %+v, want changed and invalid", e)
	}
}

func TestFactEventsPlanEdited(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	changed := leaf("1", "a.go")
	changed.Test = "go test ./other/"
	editLive(&in, mkPlan(changed))
	evs, next := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs, "plan-edited ")
	if evs[0].Kind != plan.ChangeStructural {
		t.Errorf("Kind = %q, want structural", evs[0].Kind)
	}
	if len(next.ReplanSteps) != 0 || len(next.Done) != 0 {
		t.Errorf("plan-edited touched next: %+v", next)
	}

	bk := leaf("1", "a.go")
	bk.Produces = []string{"pkg.F"}
	editLive(&in, mkPlan(bk))
	evs, _ = FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs, "plan-edited ")
	if evs[0].Kind != plan.ChangeBookkeeping || evs[0].Grantable {
		t.Errorf("event = %+v, want bookkeeping, not grantable", evs[0])
	}

	// The live hash equals the adopted hash: nothing fires.
	in.PlanFacts.LiveHash = "h1"
	evs, _ = FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs)
}

func TestFactEventsStepDone(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	put(&in, rec("task-1/implement", model.StatusDone, 3), running("task-1/check", model.StepKindCommand))
	in.Run.Steps["task-1/review@r1"] = rec("task-1/review", model.StatusPass, 1)
	evs, next := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs, "step-done task-1/implement")
	if evs[0].Status != model.StatusDone {
		t.Errorf("Status = %q, want done", evs[0].Status)
	}
	if want := map[string]time.Time{"task-1/implement": at(3)}; !reflect.DeepEqual(next.Done, want) {
		t.Errorf("next.Done = %v, want %v", next.Done, want)
	}
	// Seen with the same end time: nothing.
	evs, _ = FactEvents(in, next)
	wantEvents(t, evs)
	// Re-run: same id, later end time, fires again.
	put(&in, rec("task-1/implement", model.StatusDone, 9))
	evs, next2 := FactEvents(in, next)
	wantEvents(t, evs, "step-done task-1/implement")
	if !next2.Done["task-1/implement"].Equal(at(9)) {
		t.Errorf("next.Done = %v, want end at +9", next2.Done)
	}
	if !next.Done["task-1/implement"].Equal(at(3)) {
		t.Error("FactEvents changed the seen map it was given")
	}
}

func TestFactEventsOrder(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go"), leaf("2", "b.go"), leaf("3", "c.go")))
	put(&in,
		running("task-3/replan", model.StepKindAgent),
		running("task-2/replan", model.StepKindAgent),
		rec("task-1/replan", model.StatusReplanned, 4),
		rec("task-1/implement", model.StatusDone, 7),
		rec("task-2/implement", model.StatusDone, 2),
		rec("task-3/implement", model.StatusDone, 2),
	)
	changed := leaf("3", "c.go")
	changed.Test = "x"
	editLive(&in, mkPlan(leaf("1", "a.go"), leaf("2", "b.go"), changed))
	seen := state.ChartSeen{ReplanSteps: []string{"task-1/replan"}}
	evs, next := FactEvents(in, seen)
	wantEvents(t, evs,
		"edit-step-started task-2/replan",
		"edit-step-started task-3/replan",
		"plan-edited ",
		"edit-step-done task-1/replan",
		"step-done task-2/implement",
		"step-done task-3/implement",
		"step-done task-1/replan",
		"step-done task-1/implement",
	)
	if !reflect.DeepEqual(next.ReplanSteps, []string{"task-2/replan", "task-3/replan"}) {
		t.Errorf("next.ReplanSteps = %v", next.ReplanSteps)
	}
}

func TestFactEventsIdempotent(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go"), leaf("2", "b.go")))
	put(&in, running("task-2/replan", model.StepKindAgent), rec("task-1/implement", model.StatusDone, 3))
	editLive(&in, mkPlan(leaf("1", "a.go"), leaf("2", "b.go", "c.go")))
	evs, next := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs, "edit-step-started task-2/replan", "plan-edited ", "step-done task-1/implement")
	evs, next2 := FactEvents(in, next)
	wantEvents(t, evs, "plan-edited ")
	if !reflect.DeepEqual(next, next2) {
		t.Errorf("second next = %+v, want %+v", next2, next)
	}
}

func TestFactEventsPlanEditedLevel(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	editLive(&in, mkPlan(leaf("1", "a.go"), leaf("2", "b.go")))
	seen := state.ChartSeen{}
	for i := range 3 {
		evs, next := FactEvents(in, seen)
		wantEvents(t, evs, "plan-edited ")
		if len(evs) == 1 && evs[0].Kind != plan.ChangeStructural {
			t.Errorf("pass %d: Kind = %q, want structural", i, evs[0].Kind)
		}
		seen = next
	}
	// Adopted: the run's hash now matches the live hash.
	in.Run.PlanHash = "h2"
	in.Plan = in.PlanFacts.Live
	evs, _ := FactEvents(in, seen)
	wantEvents(t, evs)
}

func TestFactEventsNoneFiresNothing(t *testing.T) {
	p := mkPlan(leaf("1", "a.go"))
	in := factInput(p)
	// The hash differs (a checkbox mark, whitespace) but the plans mean the same.
	editLive(&in, mkPlan(leaf("1", "a.go")))
	evs, _ := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs)
}

func TestFactEventsEmptyPlanFactsFireNothing(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	live := mkPlan(leaf("1", "a.go", "b.go"))
	for _, pf := range []PlanFacts{
		{},
		{Live: live},
		{LiveHash: "h2"},
	} {
		in.PlanFacts = pf
		if evs, _ := FactEvents(in, state.ChartSeen{}); len(evs) != 0 {
			t.Errorf("PlanFacts %+v: events = %q, want none", pf, evNames(evs))
		}
	}
}

func TestFactEventsReplanDoneUnseen(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a.go")))
	put(&in, rec("task-1/replan", model.StatusReplanned, 5))
	changed := leaf("1", "a.go")
	changed.Test = "x"
	editLive(&in, mkPlan(changed))
	evs, next := FactEvents(in, state.ChartSeen{})
	wantEvents(t, evs,
		"edit-step-started task-1/replan",
		"plan-edited ",
		"edit-step-done task-1/replan",
		"step-done task-1/replan",
	)
	if e := evs[2]; !e.Changed || !e.Valid {
		t.Errorf("edit-step-done = %+v, want changed and valid", e)
	}
	if len(next.ReplanSteps) != 0 {
		t.Errorf("next.ReplanSteps = %v, want none", next.ReplanSteps)
	}
	if !next.Done["task-1/replan"].Equal(at(5)) {
		t.Errorf("next.Done = %v", next.Done)
	}
	// The next pass sees the replan as done: only the held edit fires.
	evs, _ = FactEvents(in, next)
	wantEvents(t, evs, "plan-edited ")
}

func TestFactEventsGrantable(t *testing.T) {
	cfg := testCfg()
	cfg.Classes = map[string][]string{"tests": {"**/*_test.go"}, "schema": {"**/*.sql"}}
	cases := []struct {
		name      string
		add1      []string // files added to leaf 1
		decl2     []string // more files leaf 2 declares in both plans
		committed bool     // leaf 2 is committed
		want      bool
	}{
		{name: "same directory", add1: []string{"a/z.go"}, want: true},
		{name: "tests trait", add1: []string{"t/q_test.go"}, want: true},
		{name: "other directory", add1: []string{"c/w.go"}},
		{name: "mixed", add1: []string{"a/z.go", "c/w.go"}},
		{name: "schema trait", add1: []string{"a/m.sql"}},
		{name: "declared by unfinished leaf", add1: []string{"a/z.go"}, decl2: []string{"a/z.go"}},
		{name: "declared by finished leaf", add1: []string{"a/z.go"}, decl2: []string{"a/z.go"}, committed: true, want: true},
		// R15: a finished (committed) sibling's declared files do not block
		// a test file in the editing task's own directory; an unfinished
		// sibling's do.
		{name: "test file in own directory declared by finished sibling", add1: []string{"a/x_test.go"}, decl2: []string{"a/x_test.go"}, committed: true, want: true},
		{name: "test file in own directory declared by unfinished sibling", add1: []string{"a/x_test.go"}, decl2: []string{"a/x_test.go"}},
		{name: "test file in sibling's directory declared by unfinished sibling", add1: []string{"b/y_test.go"}, decl2: []string{"b/y_test.go"}},
		{name: "test file and a non-test file in another directory", add1: []string{"a/x_test.go", "c/w.go"}},
	}
	for _, c := range cases {
		base := func() *plan.Plan {
			return mkPlan(leaf("1", "a/x.go"), leaf("2", append([]string{"b/y.go"}, c.decl2...)...))
		}
		t.Run(c.name, func(t *testing.T) {
			in := factInput(base())
			in.Cfg = cfg
			if c.committed {
				setItem(&in, "2", state.ItemState{Committed: true})
			}
			live := base()
			live.Tasks["1"].Files = append(live.Tasks["1"].Files, c.add1...)
			editLive(&in, live)
			evs, _ := FactEvents(in, state.ChartSeen{})
			wantEvents(t, evs, "plan-edited ")
			if len(evs) != 1 {
				return
			}
			if evs[0].Kind != plan.ChangeFilesAdded {
				t.Fatalf("Kind = %q, want files-added", evs[0].Kind)
			}
			if evs[0].Grantable != c.want {
				t.Errorf("Grantable = %v, want %v", evs[0].Grantable, c.want)
			}
		})
	}
}

// Files added to a task that is not a live leaf, or with no config, are never
// grantable.
func TestGrantableNeedsLeafAndConfig(t *testing.T) {
	cfg := testCfg()
	cfg.Classes = map[string][]string{"tests": {"**/*_test.go"}}
	in := factInput(mkPlan(leaf("1", "a/x.go")))
	in.Cfg = cfg
	editLive(&in, mkPlan(leaf("1", "a/x.go")))
	added := map[model.TaskID][]string{"1": {"t/q_test.go"}}
	if !grantable(in, added) {
		t.Fatal("a test file of a live leaf is not grantable")
	}
	if grantable(in, map[model.TaskID][]string{"9": {"t/q_test.go"}}) {
		t.Error("files added to a task that is not a live leaf are grantable")
	}
	in.Cfg = nil
	if grantable(in, added) {
		t.Error("grantable with no config")
	}
}

// TestGrantableTestFileWithoutTestsTrait: with no tests class configured (the
// default), a test file is granted by its directory alone: in the editing
// task's own directory it is granted, in a sibling's directory it is not.
func TestGrantableTestFileWithoutTestsTrait(t *testing.T) {
	in := factInput(mkPlan(leaf("1", "a/x.go"), leaf("2", "b/y.go")))
	in.Cfg.Classes = map[string][]string{"tests": {}}
	editLive(&in, mkPlan(leaf("1", "a/x.go"), leaf("2", "b/y.go")))
	if !grantable(in, map[model.TaskID][]string{"1": {"a/x_test.go"}}) {
		t.Error("a test file in the task's own directory is not grantable")
	}
	if grantable(in, map[model.TaskID][]string{"1": {"b/y_test.go"}}) {
		t.Error("a test file in a sibling's directory is grantable")
	}
}
