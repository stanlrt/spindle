package graph

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// fireItem fires ev at item "1" in phase from with facts, as the run chart
// will, and returns the context.
func fireItem(from ItemPhase, ev string, f itemFacts) *applyCtx {
	run := newRun(state.ItemState{Phase: string(from)})
	c := &applyCtx{run: run, cfg: testCfg(), task: "1", it: run.Items["1"], from: from, facts: f}
	c.step(ev)
	return c
}

func dispatchable() itemFacts {
	return itemFacts{ProducersCommitted: true, SizeOK: true}
}

func TestItemChartValid(t *testing.T) {
	if errs := chart.Validate(ItemChart); len(errs) > 0 {
		t.Fatalf("ItemChart invalid: %v", errs)
	}
	for _, tr := range ItemChart.Transitions {
		if slices.Contains(ItemChart.Ignored[tr.Source], tr.Event) {
			t.Errorf("(%s, %s) has a row and an ignored entry", tr.Source, tr.Event)
		}
	}
	for _, p := range ItemPhases() {
		if !slices.ContainsFunc(ItemChart.States, func(s chart.State[*applyCtx]) bool {
			return s.ID == string(p) && s.Parent == itemRoot
		}) {
			t.Errorf("phase %s is not a child state of the root", p)
		}
	}
}

func fnPtr(f any) uintptr { return reflect.ValueOf(f).Pointer() }

func TestItemChartRowsMatchLifecycle(t *testing.T) {
	life := Lifecycle()
	rows := ItemChart.Transitions
	if want := len(life) + len(conditionRows()); len(rows) != want {
		t.Fatalf("ItemChart has %d rows, want %d", len(rows), want)
	}
	for i, tr := range life {
		r := rows[i]
		if r.Source != string(tr.From) || r.Event != string(tr.Event) || r.Target != string(tr.To) {
			t.Errorf("row %d = %s -%s-> %s, want %s -%s-> %s", i, r.Source, r.Event, r.Target, tr.From, tr.Event, tr.To)
		}
		if r.Guard.Name != tr.Guard.Name || (tr.Guard.Fn == nil) != (r.Guard.Fn == nil) ||
			(tr.Guard.Fn != nil && fnPtr(r.Guard.Fn) != fnPtr(tr.Guard.Fn)) {
			t.Errorf("row %d guard = %q, want %q", i, r.Guard.Name, tr.Guard.Name)
		}
		if len(r.Actions) != len(tr.Actions) {
			t.Errorf("row %d has %d actions, want %d", i, len(r.Actions), len(tr.Actions))
			continue
		}
		for j, a := range tr.Actions {
			if r.Actions[j].Name != a.Name || fnPtr(r.Actions[j].Fn) != fnPtr(a.Fn) {
				t.Errorf("row %d action %d = %q, want %q", i, j, r.Actions[j].Name, a.Name)
			}
		}
	}
}

func TestItemChartDispatch(t *testing.T) {
	c := fireItem(PhasePending, EvDispatch, dispatchable())
	if c.it.Phase != string(PhaseImplementing) || len(c.events) != 0 {
		t.Errorf("dispatch: phase %q events %v", c.it.Phase, c.events)
	}
	blocked := map[string]func(*itemFacts){
		"producer not committed": func(f *itemFacts) { f.ProducersCommitted = false },
		"file held":              func(f *itemFacts) { f.FileHeld = true },
		"plan in review":         func(f *itemFacts) { f.PlanReviewing = true },
		"size check failed":      func(f *itemFacts) { f.SizeOK = false },
	}
	for name, edit := range blocked {
		t.Run(name, func(t *testing.T) {
			f := dispatchable()
			edit(&f)
			c := fireItem(PhasePending, EvDispatch, f)
			if c.it.Phase != string(PhasePending) || len(c.events) != 0 {
				t.Errorf("phase %q events %v", c.it.Phase, c.events)
			}
		})
	}
	c = fireItem(PhaseImplementing, EvDispatch, dispatchable())
	if c.it.Phase != string(PhaseImplementing) || len(c.events) != 0 {
		t.Errorf("implementing must ignore dispatch silently: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartContextCap(t *testing.T) {
	c := fireItem(PhaseImplementing, EvContextCap, itemFacts{ContextOverCap: true})
	if c.it.Phase != string(PhaseNeedsHuman) {
		t.Errorf("over the cap: phase %q", c.it.Phase)
	}
	c = fireItem(PhaseImplementing, EvContextCap, itemFacts{})
	if c.it.Phase != string(PhaseImplementing) || len(c.events) != 0 {
		t.Errorf("under the cap: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartCapAgain(t *testing.T) {
	c := fireItem(PhaseFixing, EvCapAgain, itemFacts{CapAgain: true})
	if c.it.Phase != string(PhaseNeedsHuman) {
		t.Errorf("cap hit again: phase %q", c.it.Phase)
	}
	c = fireItem(PhaseFixing, EvCapAgain, itemFacts{})
	if c.it.Phase != string(PhaseFixing) || len(c.events) != 0 {
		t.Errorf("first cap hit: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartCheckStale(t *testing.T) {
	for _, p := range []ItemPhase{PhaseReviewing, PhaseCommitting} {
		if c := fireItem(p, EvCheckStale, itemFacts{}); c.it.Phase != string(PhaseChecking) {
			t.Errorf("%s: phase %q, want checking", p, c.it.Phase)
		}
	}
	if c := fireItem(PhaseFixing, EvCheckStale, itemFacts{}); c.it.Phase != string(PhaseFixing) || len(c.events) != 0 {
		t.Errorf("fixing must ignore check-stale: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartReviewStale(t *testing.T) {
	if c := fireItem(PhaseCommitting, EvReviewStale, itemFacts{}); c.it.Phase != string(PhaseReviewing) {
		t.Errorf("phase %q, want reviewing", c.it.Phase)
	}
	if c := fireItem(PhaseReviewing, EvReviewStale, itemFacts{}); c.it.Phase != string(PhaseReviewing) || len(c.events) != 0 {
		t.Errorf("reviewing must ignore review-stale: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartStepLost(t *testing.T) {
	for _, p := range []ItemPhase{PhaseImplementing, PhaseFixing, PhaseChecking, PhaseReviewing, PhaseConsulting} {
		next, trace, err := itemMachine.Step([]string{string(p)}, EvStepLost, &applyCtx{})
		if err != nil || !slices.Equal(next, []string{string(p)}) {
			t.Errorf("%s: next %v err %v", p, next, err)
		}
		if !slices.Contains(trace, "exit "+string(p)) || !slices.Contains(trace, "enter "+string(p)) {
			t.Errorf("%s: step-lost must be a self-transition, trace %v", p, trace)
		}
	}
	if c := fireItem(PhaseCommitting, EvStepLost, itemFacts{}); c.it.Phase != string(PhaseCommitting) || len(c.events) != 0 {
		t.Errorf("committing must ignore step-lost: phase %q events %v", c.it.Phase, c.events)
	}
}

func TestItemChartAnswered(t *testing.T) {
	c := fireItem(PhaseNeedsHuman, EvAnswered, itemFacts{Answered: true})
	if c.it.Phase != string(PhaseImplementing) || len(c.events) != 0 {
		t.Errorf("answered: phase %q events %v", c.it.Phase, c.events)
	}
	c = fireItem(PhaseNeedsHuman, EvAnswered, itemFacts{})
	if c.it.Phase != string(PhaseNeedsHuman) || len(c.events) != 0 {
		t.Errorf("not answered: phase %q events %v", c.it.Phase, c.events)
	}
	// A consulting leaf whose human answer emits the writer after a cap hit
	// moves on that answer, as guidance does.
	c = fireItem(PhaseConsulting, EvAnswered, itemFacts{Answered: true})
	if c.it.Phase != string(PhaseImplementing) || len(c.events) != 0 {
		t.Errorf("consulting answered: phase %q events %v", c.it.Phase, c.events)
	}
	for _, p := range ItemPhases() {
		if p == PhaseNeedsHuman || p == PhaseConsulting {
			continue
		}
		if !slices.Contains(ItemChart.Ignored[string(p)], EvAnswered) {
			t.Errorf("%s does not ignore answered", p)
		}
		if c := fireItem(p, EvAnswered, itemFacts{Answered: true}); c.it.Phase != string(p) || len(c.events) != 0 {
			t.Errorf("%s must ignore answered: phase %q events %v", p, c.it.Phase, c.events)
		}
	}
}

// TestWriterActivityAnswered: a needs-human leaf whose question the human
// answered moves to implementing in the pass that emits its fresh writer.
func TestWriterActivityAnswered(t *testing.T) {
	t.Run("consultant", func(t *testing.T) {
		in := baseInput()
		designConsultant(&in, model.StatusNeedsHuman)
		in.Run.Items["1"].Phase = string(PhaseNeedsHuman)
		c := writerCtx(in, stateMainExecuting)
		c.schedule()
		if got, want := rawIDs(c.ready), []string{"human/consultant-1"}; !slices.Equal(got, want) {
			t.Fatalf("asked: ready = %v, want %v (waiting %v)", got, want, c.waiting)
		}
		if got := storedPhase(in, "1"); got != PhaseNeedsHuman {
			t.Fatalf("asked: phase = %q, want needs-human", got)
		}

		h := rec("human/consultant-1", model.StatusAnswered, 8)
		h.Report = "/reports/h.md"
		put(&in, h)
		c = writerCtx(in, stateMainExecuting)
		c.schedule()
		if got, want := rawIDs(c.ready), []string{"task-1/implement"}; !slices.Equal(got, want) {
			t.Fatalf("answered: ready = %v, want %v (waiting %v)", got, want, c.waiting)
		}
		if got, want := c.ready[0].Inputs, []string{"/reports/c.md", "/reports/h.md"}; !slices.Equal(got, want) {
			t.Errorf("answered: inputs = %v, want %v", got, want)
		}
		if got := storedPhase(in, "1"); got != PhaseImplementing {
			t.Errorf("answered: phase = %q, want implementing", got)
		}
	})
	t.Run("context", func(t *testing.T) {
		in := baseInput()
		blockedWriter(&in, model.StatusBlockedContext, state.ItemState{Phase: string(PhaseImplementing), ContextRounds: 3})
		c := writerCtx(in, stateMainExecuting)
		c.schedule()
		if got, want := rawIDs(c.ready), []string{"human/context-1"}; !slices.Equal(got, want) {
			t.Fatalf("context-cap: ready = %v, want %v (waiting %v)", got, want, c.waiting)
		}
		if got := storedPhase(in, "1"); got != PhaseNeedsHuman {
			t.Fatalf("context-cap: phase = %q, want needs-human", got)
		}

		ans := rec("human/context-1", model.StatusAnswered, 6)
		ans.Report = "/answers/context-1.md"
		put(&in, ans)
		c = writerCtx(in, stateMainExecuting)
		c.schedule()
		if got, want := rawIDs(c.ready), []string{"task-1/implement"}; !slices.Equal(got, want) {
			t.Fatalf("answered: ready = %v, want %v (waiting %v)", got, want, c.waiting)
		}
		// The writer's inputs are the blocked writer's findings (none here):
		// the human answer report is not one of them (S17.7).
		if got := c.ready[0].Inputs; len(got) != 0 {
			t.Errorf("answered: inputs = %v, want the blocked writer's findings only (none)", got)
		}
		if got := c.ready[0].Step.Reason; got != "add context to brief" {
			t.Errorf("answered: reason = %q", got)
		}
		if got := storedPhase(in, "1"); got != PhaseImplementing {
			t.Errorf("answered: phase = %q, want implementing", got)
		}
	})
}

func TestItemChartCommittedFinal(t *testing.T) {
	i := slices.IndexFunc(ItemChart.States, func(s chart.State[*applyCtx]) bool { return s.ID == string(PhaseCommitted) })
	if i < 0 || ItemChart.States[i].Kind != chart.Final {
		t.Fatalf("committed is not a final state")
	}
	for _, ev := range ItemChart.Events {
		if !slices.Contains(ItemChart.Ignored[string(PhaseCommitted)], ev) {
			t.Errorf("committed does not ignore %s", ev)
		}
		next, _, err := itemMachine.Step([]string{string(PhaseCommitted)}, ev, &applyCtx{facts: dispatchable()})
		if err != nil || !slices.Equal(next, []string{string(PhaseCommitted)}) {
			t.Errorf("%s from committed: next %v err %v", ev, next, err)
		}
	}
}
