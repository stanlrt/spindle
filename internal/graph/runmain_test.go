package graph

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

// The stub states of the main test chart.
const (
	stubFinal     = "main.final"
	stubFinishing = "main.finishing"
)

// mainTestSpec is a run chart with the main and liveness regions, the run
// activity on the root, a stub main.final.reviewing, main.finishing.dirty
// and main.finished, and a stub plan region (unreviewed, approved). The
// stubs' rows never fire: tests set those states in the configuration.
func mainTestSpec() chart.Spec[*runCtx] {
	var s chart.Spec[*runCtx]
	never := runGuard{Name: "stub: never", Fn: func(*runCtx) bool { return false }}
	stub := func(id, parent string, kind chart.Kind, initial string) {
		s.AddState(chart.State[*runCtx]{ID: id, Parent: parent, Kind: kind, Initial: initial})
	}
	s.AddState(chart.State[*runCtx]{ID: runRoot, Kind: chart.Parallel, Activity: runActivity})
	mainRegion(&s)
	stub(stubFinal, stateMain, chart.Compound, stateMainFinalReviewing)
	stub(stateMainFinalReviewing, stubFinal, chart.Atomic, "")
	stub(stubFinishing, stateMain, chart.Compound, stateMainFinishingDirty)
	stub(stateMainFinishingDirty, stubFinishing, chart.Atomic, "")
	stub(stateMainFinished, stateMain, chart.Final, "")
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainFinalReviewing, Target: stateMainFinishingDirty, Guard: never})
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainFinishingDirty, Target: stateMainFinished, Guard: never})
	s.Ignore(stubFinal, runEvents...)
	s.Ignore(stubFinishing, runEvents...)
	s.Ignore(stateMainFinished, runEvents...)

	stub(statePlan, runRoot, chart.Compound, statePlanUnrev)
	stub(statePlanUnrev, statePlan, chart.Atomic, "")
	stub(statePlanApproved, statePlan, chart.Atomic, "")
	s.AddTransition(chart.Transition[*runCtx]{Source: statePlanUnrev, Target: statePlanApproved, Guard: never})
	s.AddTransition(chart.Transition[*runCtx]{Source: statePlanApproved, Target: statePlanUnrev, Guard: never})
	s.Ignore(statePlan, runEvents...)

	livenessRegion(&s)
	s.Events = slices.Clone(runEvents)
	return s
}

var mainTestMachine = func() *chart.Machine[*runCtx] {
	m, err := chart.New(mainTestSpec())
	if err != nil {
		panic(err)
	}
	return m
}()

// isolate empties the item and parent activities for the test, so the main
// region is tested alone whatever 4.3 and 4.4 register.
func isolate(t *testing.T) {
	items, parent := itemActivities, parentActivityFn
	itemActivities, parentActivityFn = map[ItemPhase]func(*runCtx, model.TaskID, *plan.Task){}, nil
	t.Cleanup(func() { itemActivities, parentActivityFn = items, parent })
}

// mainHarness drives the main test chart through passes: settle, the fact
// events, settle, activities, emitted, then the liveness activity again (the
// pass order of 4.7).
type mainHarness struct {
	t       *testing.T
	in      Input
	cfg     []string
	chart   *state.ChartState
	c       *runCtx
	initial []RunEffect
}

// newMainHarness starts the chart from Initial with every done record
// already seen.
func newMainHarness(t *testing.T, in Input) *mainHarness {
	t.Helper()
	h := &mainHarness{t: t, in: in, chart: &state.ChartState{}}
	h.reset()
	h.cfg = mainTestMachine.Initial(h.c)
	h.chart.Config = h.cfg
	h.initial = h.c.effects
	for id, r := range in.Run.Steps {
		if r.State == state.StepDone {
			if h.chart.Seen.Done == nil {
				h.chart.Seen.Done = map[string]time.Time{}
			}
			h.chart.Seen.Done[id] = r.Ended
		}
	}
	return h
}

func (h *mainHarness) reset() {
	h.c = &runCtx{walker: &walker{in: h.in, seen: map[string]bool{}, files: allFiles(h.in.Plan),
		quick: h.in.Run.Mode == "quick"}, chart: h.chart}
}

// set puts a region in st, replacing the region's current leaf.
func (h *mainHarness) set(region, st string) {
	cfg := slices.DeleteFunc(slices.Clone(h.cfg), func(s string) bool { return strings.HasPrefix(s, region+".") })
	h.cfg = append(cfg, st)
	slices.Sort(h.cfg)
	h.chart.Config = h.cfg
}

func (h *mainHarness) step(ev RunEvent) {
	h.t.Helper()
	h.c.ev = ev
	h.chart.Config = h.cfg
	next, _, err := mainTestMachine.Step(h.cfg, ev.Name, h.c)
	if err != nil {
		h.t.Fatalf("step %s: %v", ev.Name, err)
	}
	h.cfg = next
	h.chart.Config = next
}

func (h *mainHarness) pass() {
	h.t.Helper()
	h.reset()
	h.step(RunEvent{})
	evs, next := FactEvents(h.in, h.chart.Seen)
	h.chart.Seen = next
	for _, ev := range evs {
		h.step(ev)
	}
	h.step(RunEvent{})
	if err := mainTestMachine.Activities(h.cfg, h.c); err != nil {
		h.t.Fatal(err)
	}
	h.step(RunEvent{Name: EvEmitted})
	if chart.In(h.cfg, stateLivenessStuck) {
		lvaActStuck.Fn(h.c)
	}
}

func (h *mainHarness) wantIn(states ...string) {
	h.t.Helper()
	for _, st := range states {
		if !chart.In(h.cfg, st) {
			h.t.Errorf("not in %s; config %v", st, h.cfg)
		}
	}
}

func (h *mainHarness) readyIDs() []string { return ids(h.c.ready) }

func (h *mainHarness) action(id string) Action {
	h.t.Helper()
	for _, a := range h.c.ready {
		if a.Step.ID == id {
			return a
		}
	}
	h.t.Fatalf("step %s not ready; ready = %v waiting = %v", id, h.readyIDs(), h.c.waiting)
	return Action{}
}

func (h *mainHarness) effectsOf(kind RunEffectKind) []RunEffect {
	var out []RunEffect
	for _, e := range h.c.effects {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func ledgerLines(effects []RunEffect) []string {
	var out []string
	for _, e := range effects {
		if e.Kind == RunEffectLedger {
			out = append(out, e.Event.Kind+": "+e.Event.Text)
		}
	}
	return out
}

// mainInput is a plan-mode run with leaves 1 (a/x.go) and 2 (b/y.go) and no
// records.
func mainInput() Input {
	in := factInput(planBase())
	in.Stale = map[string]bool{}
	in.JobAlive = map[string]bool{}
	in.JobState = map[string]string{}
	in.InfraExits = map[string]int{}
	return in
}

// executingInput is mainInput past size check and batches.
func executingInput() Input {
	in := mainInput()
	put(&in, rec(StepSizeCheck, model.StatusDone, 0), rec(StepBatches, model.StatusDone, 1))
	return in
}

// executingAt starts a harness in main.executing with the plan approved.
func executingAt(t *testing.T, in Input) *mainHarness {
	h := newMainHarness(t, in)
	h.set(stateMain, stateMainExecuting)
	h.set(statePlan, statePlanApproved)
	return h
}

func TestMainRegionValid(t *testing.T) {
	if errs := chart.Validate(mainTestSpec()); len(errs) > 0 {
		t.Fatalf("Validate: %v", errors.Join(errs...))
	}
}

func TestMainRegionPlanningOrder(t *testing.T) {
	isolate(t)
	in := mainInput()
	h := newMainHarness(t, in)
	h.wantIn(stateMainPlanningChecking, statePlanUnrev, stateLivenessOK)

	h.pass()
	h.wantIn(stateMainPlanningChecking)
	if a := h.action(StepSizeCheck); a.Auto != StepSizeCheck || a.Step.Kind != model.StepKindAuto {
		t.Errorf("size-check action = %+v", a)
	}

	put(&h.in, rec(StepSizeCheck, model.StatusDone, 1))
	h.pass()
	h.wantIn(stateMainPlanningReviewing)
	if got := h.readyIDs(); slices.Contains(got, StepBatches) || slices.Contains(got, StepSizeCheck) {
		t.Errorf("ready while the plan is unreviewed = %v", got)
	}

	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(stateMainPlanningScheduling)
	if a := h.action(StepBatches); a.Auto != StepBatches {
		t.Errorf("batches action = %+v", a)
	}

	put(&h.in, rec(StepBatches, model.StatusDone, 2))
	h.pass()
	h.wantIn(stateMainExecuting)
}

func TestMainRegionReplanOnSizeFail(t *testing.T) {
	isolate(t)
	in := mainInput()
	put(&in, rec(StepSizeCheck, model.StatusDone, 1))
	in.LeafChecks = map[model.TaskID]sizecheck.Verdict{
		"1": {OK: true},
		"2": {OK: false, Reasons: []string{"6 files > 5", "3 symbols > 2"}},
	}
	h := newMainHarness(t, in)
	h.pass()
	h.wantIn(stateMainPlanningChecking)
	if got := h.readyIDs(); !slices.Equal(got, []string{"task-2/replan"}) {
		t.Fatalf("ready = %v, want task-2/replan", got)
	}
	a := h.action("task-2/replan")
	if a.Step.Reason != "6 files > 5; 3 symbols > 2" || a.Step.Role != model.RoleController || a.Step.Task != "2" ||
		!slices.Equal(a.Step.Statuses, []model.Status{model.StatusReplanned}) {
		t.Errorf("replan step = %+v", a.Step)
	}

	// Quick mode: a failing quick verdict replans the first leaf.
	q := mainInput()
	q.Run.Mode = "quick"
	put(&q, rec(StepSizeCheck, model.StatusDone, 1))
	q.QuickCheck = &sizecheck.Verdict{OK: false, Reasons: []string{"too big"}}
	hq := newMainHarness(t, q)
	hq.pass()
	hq.wantIn(stateMainPlanningChecking)
	if got := hq.readyIDs(); !slices.Equal(got, []string{"task-1/replan"}) {
		t.Fatalf("quick ready = %v, want task-1/replan", got)
	}
	if r := hq.action("task-1/replan").Step.Reason; r != "too big" {
		t.Errorf("quick reason = %q", r)
	}
}

func TestMainRegionAdoptionRestartsChecking(t *testing.T) {
	isolate(t)
	in := executingInput()
	h := newMainHarness(t, in)
	h.set(stateMain, stateMainPlanningReviewing)
	h.reset()
	h.step(RunEvent{Name: EvPlanAdopted})
	h.wantIn(stateMainPlanningChecking)
	want := []RunEffect{
		{Kind: RunEffectArchiveStep, Step: StepSizeCheck, Remove: true},
		{Kind: RunEffectArchiveStep, Step: StepBatches, Remove: true},
	}
	if !reflect.DeepEqual(h.c.effects, want) {
		t.Errorf("effects = %+v, want %+v (planning is not re-entered)", h.c.effects, want)
	}
	// The archive lands after the pass, yet the restarted checking emits
	// size-check again in this pass.
	if err := mainTestMachine.Activities(h.cfg, h.c); err != nil {
		t.Fatal(err)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{StepSizeCheck}) {
		t.Errorf("ready after adoption = %v, want size-check", got)
	}

	// From executing the adoption is internal: no phase exit or entry.
	h = executingAt(t, executingInput())
	h.reset()
	h.step(RunEvent{Name: EvPlanAdopted})
	h.wantIn(stateMainExecuting)
	if !reflect.DeepEqual(h.c.effects, want) {
		t.Errorf("executing effects = %+v, want %+v", h.c.effects, want)
	}
	if err := mainTestMachine.Activities(h.cfg, h.c); err != nil {
		t.Fatal(err)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{StepBatches, StepSizeCheck}) {
		t.Errorf("executing ready after adoption = %v, want batches and size-check", got)
	}
}

func TestMainRegionExecutingRunsAutosAgain(t *testing.T) {
	isolate(t)
	h := executingAt(t, mainInput())
	h.pass()
	h.wantIn(stateMainExecuting)
	if got := h.readyIDs(); !slices.Equal(got, []string{StepBatches, StepSizeCheck}) {
		t.Errorf("ready = %v, want batches and size-check", got)
	}

	h = executingAt(t, executingInput())
	h.pass()
	if got := h.readyIDs(); slices.Contains(got, StepSizeCheck) || slices.Contains(got, StepBatches) {
		t.Errorf("ready with both records done = %v", got)
	}
}

func TestMainRegionExecutingSchedulesItems(t *testing.T) {
	isolate(t)
	in := executingInput()
	in.Plan = mkPlan(leaf("1", "a/x.go"), leaf("2", "b/y.go"), leaf("3", "c/z.go"))
	in.Plan.Tasks["1"].Consumes = []string{"S"}
	in.Plan.Tasks["2"].Produces = []string{"S"}
	setItem(&in, "3", state.ItemState{Committed: true, Phase: string(PhaseCommitted)})
	setItem(&in, "1", state.ItemState{Phase: string(PhaseImplementing)})
	var calls []string
	record := func(c *runCtx, id model.TaskID, _ *plan.Task) {
		calls = append(calls, string(id)+" "+string(c.itemPhase(id)))
		if c.held == nil {
			t.Error("held not set before the item activities")
		}
	}
	itemActivities[PhasePending] = record
	itemActivities[PhaseImplementing] = record
	h := executingAt(t, in)
	h.pass()
	// Leaf 2 produces for leaf 1, so its chain is longer: it goes first.
	if want := []string{"2 pending", "1 implementing"}; !slices.Equal(calls, want) {
		t.Errorf("item activity calls = %v, want %v", calls, want)
	}

	// Parents run after the leaves, children before their parent.
	calls = nil
	var parents []string
	parentActivityFn = func(_ *runCtx, p *plan.Task) { parents = append(parents, string(p.ID)) }
	in = executingInput()
	in.Plan = mkPlan(leaf("1.1", "a/x.go"), &plan.Task{ID: "1.2", Parent: "1", Children: []model.TaskID{"1.2.1"}},
		leaf("1.2.1", "b/y.go"), &plan.Task{ID: "1", Children: []model.TaskID{"1.1", "1.2"}})
	in.Plan.Tasks["1.1"].Parent = "1"
	in.Plan.Tasks["1.2.1"].Parent = "1.2"
	h = executingAt(t, in)
	h.pass()
	if want := []string{"1.2", "1"}; !slices.Equal(parents, want) {
		t.Errorf("parent activity calls = %v, want %v", parents, want)
	}
}

func TestMainRegionExecutingReplansNewOversizeLeaf(t *testing.T) {
	isolate(t)
	in := executingInput()
	in.LeafChecks = map[model.TaskID]sizecheck.Verdict{
		"1": {OK: false, Reasons: []string{"too big"}},
		"2": {OK: false, Reasons: []string{"6 files > 5"}},
	}
	put(&in, rec("task-1/implement", model.StatusDone, 3))
	h := executingAt(t, in)
	h.pass()
	h.wantIn(stateMainExecuting)
	if got := h.readyIDs(); !slices.Equal(got, []string{"task-2/replan"}) {
		t.Fatalf("ready = %v, want task-2/replan only (task 1 has started)", got)
	}
	if r := h.action("task-2/replan").Step.Reason; r != "6 files > 5" {
		t.Errorf("reason = %q", r)
	}
}

func TestMainRegionFinalWaitsForPlanApproved(t *testing.T) {
	isolate(t)
	in := executingInput()
	setItem(&in, "1", state.ItemState{Committed: true, Phase: string(PhaseCommitted)})
	setItem(&in, "2", state.ItemState{Committed: true, Phase: string(PhaseCommitted)})
	h := newMainHarness(t, in)
	h.set(stateMain, stateMainExecuting)
	h.pass()
	h.wantIn(stateMainExecuting, statePlanUnrev)

	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got := ledgerLines(h.c.effects); !slices.Contains(got, "phase: exit main.executing") {
		t.Errorf("ledger = %v, want the executing exit", got)
	}

	// A parent whose phase is not committed holds the run in executing.
	in = executingInput()
	in.Plan = mkPlan(leaf("1", "a/x.go"), leaf("2", "b/y.go"), &plan.Task{ID: "P", Children: []model.TaskID{"1", "2"}})
	in.Plan.Tasks["1"].Parent = "P"
	in.Plan.Tasks["2"].Parent = "P"
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	setItem(&in, "P", state.ItemState{Phase: ParentChecking})
	h = executingAt(t, in)
	h.pass()
	h.wantIn(stateMainExecuting)
	h.in.Run.Items["P"].Phase = ParentCommitted
	h.pass()
	h.wantIn(stateMainFinalReviewing)
}

func TestLivenessStuckAndClear(t *testing.T) {
	isolate(t)
	h := executingAt(t, executingInput())
	h.pass()
	h.wantIn(stateLivenessStuck)
	if got := h.readyIDs(); !slices.Equal(got, []string{HumanStuckStep}) {
		t.Fatalf("ready = %v, want human/stuck", got)
	}
	want := "no step is ready: mode plan, 0 of 2 leaves committed, 0 fix waves, 0 minor findings open"
	if r := h.action(HumanStuckStep).Step.Reason; r != want {
		t.Errorf("reason = %q, want %q", r, want)
	}

	// The engine marks human/stuck running; then work starts and waits on
	// its running writer (as the item activity reports it): the region
	// clears, archives the running human/stuck and logs it.
	put(&h.in, running(HumanStuckStep, model.StepKindHuman), running("task-1/implement", model.StepKindAgent))
	itemActivities[PhasePending] = func(c *runCtx, id model.TaskID, _ *plan.Task) {
		if r := c.rec(TaskStep(id, "implement")); r != nil && r.State == state.StepRunning {
			c.wait(r.ID + ": running")
		}
	}
	h.pass()
	h.wantIn(stateLivenessOK)
	if got := h.effectsOf(RunEffectArchiveStep); !reflect.DeepEqual(got, []RunEffect{{Kind: RunEffectArchiveStep, Step: HumanStuckStep}}) {
		t.Errorf("archive effects = %+v", got)
	}
	if got := ledgerLines(h.c.effects); !slices.Equal(got, []string{"note: " + stuckClearedText}) {
		t.Errorf("ledger = %v", got)
	}

	// Holds that nothing in flight can release: the blocked-by reason.
	itemActivities[PhasePending] = func(c *runCtx, id model.TaskID, _ *plan.Task) {
		c.wait("task-" + string(id) + ": waits for task-9 (consumes S)")
	}
	h = executingAt(t, executingInput())
	h.pass()
	h.wantIn(stateLivenessStuck)
	want = "no step is ready and nothing is running; blocked by: task-1: waits for task-9 (consumes S); task-2: waits for task-9 (consumes S)"
	if r := h.action(HumanStuckStep).Step.Reason; r != want {
		t.Errorf("reason = %q, want %q", r, want)
	}

	// main.finishing.dirty owns its own human/stuck: liveness stays ok.
	delete(itemActivities, PhasePending)
	h = newMainHarness(t, executingInput())
	h.set(stateMain, stateMainFinishingDirty)
	h.pass()
	h.wantIn(stateLivenessOK)
}

func TestLivenessDoesNotFlap(t *testing.T) {
	isolate(t)
	h := executingAt(t, executingInput())
	h.pass()
	h.wantIn(stateLivenessStuck)
	put(&h.in, running(HumanStuckStep, model.StepKindHuman))
	for i := range 3 {
		h.pass()
		h.wantIn(stateLivenessStuck)
		if len(h.c.ready) != 0 || len(h.c.effects) != 0 {
			t.Errorf("pass %d: ready = %v effects = %+v", i, h.readyIDs(), h.c.effects)
		}
		if !slices.Contains(h.c.waiting, HumanStuckStep+": waiting for answer") {
			t.Errorf("pass %d: waiting = %v", i, h.c.waiting)
		}
	}

	// A pending question of another human step keeps liveness ok.
	in := executingInput()
	put(&in, running(HumanPlanReviewStep, model.StepKindHuman))
	h = executingAt(t, in)
	h.pass()
	h.wantIn(stateLivenessOK)
	if len(h.c.ready) != 0 || !slices.Contains(h.c.waiting, HumanPlanReviewStep+": waiting for answer") {
		t.Errorf("ready = %v waiting = %v", h.readyIDs(), h.c.waiting)
	}
}

func TestLivenessAnsweredClears(t *testing.T) {
	isolate(t)
	in := mainInput()
	put(&in, rec(StepBatches, model.StatusDone, 1))
	h := executingAt(t, in)
	h.set(stateLiveness, stateLivenessStuck)
	put(&h.in, rec(HumanStuckStep, model.StatusAnswered, 5))
	h.in.Run.Answers = map[string]string{HumanStuckStep: "retry — fixed the tree"}
	h.pass()
	// The size-check auto is ready, so the region stays ok after emitted.
	h.wantIn(stateLivenessOK)
	if got := h.effectsOf(RunEffectArchiveStep); len(got) != 0 {
		t.Errorf("archive effects = %+v, want none for a done human/stuck", got)
	}
	// The answer itself is already in the ledger (done's recordAnswer).
	want := []string{"note: " + stuckClearedText}
	if got := ledgerLines(h.c.effects); !slices.Equal(got, want) {
		t.Errorf("ledger = %v, want %v", got, want)
	}
}

func TestMainRegionPhaseLedger(t *testing.T) {
	isolate(t)
	in := mainInput()
	h := newMainHarness(t, in)
	if got := ledgerLines(h.initial); !slices.Equal(got, []string{"phase: enter main.planning"}) {
		t.Errorf("initial ledger = %v", got)
	}
	if h.initial[0].Event.Time != in.Now {
		t.Errorf("phase time = %v, want %v", h.initial[0].Event.Time, in.Now)
	}
	if want := map[string]time.Time{stateMainPlanning: in.Now}; !reflect.DeepEqual(h.chart.Entered, want) {
		t.Errorf("Entered = %v, want %v", h.chart.Entered, want)
	}

	// Size check, approval and batches all hold: one settle walks planning
	// to executing.
	h.in.Now = at(130)
	put(&h.in, rec(StepSizeCheck, model.StatusDone, 1), rec(StepBatches, model.StatusDone, 2))
	h.set(statePlan, statePlanApproved)
	snapCfg, snapChart := slices.Clone(h.cfg), h.chart.Clone()
	h.pass()
	h.wantIn(stateMainExecuting)
	first := slices.Clone(h.c.effects)
	if got, want := ledgerLines(first), []string{"phase: exit main.planning", "phase: enter main.executing"}; !slices.Equal(got, want) {
		t.Errorf("ledger = %v, want %v", got, want)
	}
	if want := map[string]time.Time{stateMainExecuting: at(130)}; !reflect.DeepEqual(h.chart.Entered, want) {
		t.Errorf("Entered = %v, want %v", h.chart.Entered, want)
	}

	// A replayed pass (a crash before the save) runs the same effects in the
	// same order, so the engine gives them the same keys.
	after := h.chart.Clone()
	h.cfg, h.chart = snapCfg, snapChart
	h.pass()
	if !reflect.DeepEqual(h.c.effects, first) {
		t.Errorf("replayed effects = %+v, want %+v", h.c.effects, first)
	}
	if !reflect.DeepEqual(h.chart.Entered, after.Entered) || !slices.Equal(h.chart.Config, after.Config) {
		t.Errorf("replayed chart = %+v, want %+v", h.chart, after)
	}
}

// Nothing ready, nothing waiting, something in flight (a running record no
// activity reports): the region goes stuck and stays stuck across passes,
// also once human/stuck runs and adds its own wait line.
func TestLivenessInFlightNothingWaitingNoFlap(t *testing.T) {
	isolate(t)
	in := executingInput()
	// Its deadline is ahead: with none it would be chased (control).
	r := running("task-9/implement", model.StepKindAgent)
	r.Deadline = in.Now.Add(time.Hour)
	put(&in, r)
	h := executingAt(t, in)
	h.pass()
	h.wantIn(stateLivenessStuck)
	if got := h.readyIDs(); !slices.Equal(got, []string{HumanStuckStep}) {
		t.Fatalf("ready = %v, want human/stuck", got)
	}
	for i := range 3 {
		if i == 1 {
			put(&h.in, running(HumanStuckStep, model.StepKindHuman))
		}
		h.pass()
		h.wantIn(stateLivenessStuck)
		if len(h.effectsOf(RunEffectArchiveStep)) != 0 || len(h.effectsOf(RunEffectLedger)) != 0 {
			t.Errorf("pass %d: effects = %+v", i, h.c.effects)
		}
		if got := h.readyIDs(); slices.ContainsFunc(got, func(id string) bool { return id != HumanStuckStep }) {
			t.Errorf("pass %d: ready = %v", i, got)
		}
	}
	// The two guards never hold together.
	if lvgStuck.Fn(h.c) == lvgClear.Fn(h.c) {
		t.Errorf("stuck guard %v and clear guard %v agree", lvgStuck.Fn(h.c), lvgClear.Fn(h.c))
	}
}

// inFlight agrees with anyInFlight, except that it never counts human/stuck as in flight.
func TestLivenessInFlightIsAnyInFlight(t *testing.T) {
	cases := []struct {
		name string
		recs []*state.StepRecord
		job  bool
		want bool
	}{
		{"nothing", nil, false, false},
		{"running agent", []*state.StepRecord{running("task-1/implement", model.StepKindAgent)}, false, true},
		{"running auto", []*state.StepRecord{running("task-1/commit", model.StepKindAuto)}, false, true},
		{"running control", []*state.StepRecord{running("chase/x", model.StepKindControl)}, false, true},
		{"running finish", []*state.StepRecord{running("finish", model.StepKindFinish)}, false, true},
		{"running human question", []*state.StepRecord{running(HumanPlanReviewStep, model.StepKindHuman)}, false, true},
		{"running command, no alive job", []*state.StepRecord{running("task-1/code-check", model.StepKindCommand)}, false, false},
		{"alive job", nil, true, true},
		{"archived running agent", []*state.StepRecord{running("task-1/implement@r1", model.StepKindAgent)}, false, false},
	}
	for _, tc := range cases {
		in := executingInput()
		put(&in, tc.recs...)
		if tc.job {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobAlive["j1"] = true
		}
		c := &runCtx{walker: &walker{in: in, seen: map[string]bool{}}}
		if got := c.inFlight(); got != tc.want {
			t.Errorf("%s: inFlight = %v, want %v", tc.name, got, tc.want)
		}
		if got := c.anyInFlight(); got != tc.want {
			t.Errorf("%s: anyInFlight = %v, want %v (must agree)", tc.name, got, tc.want)
		}
	}
	// The one difference: a running human/stuck.
	in := executingInput()
	put(&in, running(HumanStuckStep, model.StepKindHuman))
	c := &runCtx{walker: &walker{in: in, seen: map[string]bool{}}}
	if c.inFlight() || !c.anyInFlight() {
		t.Errorf("human/stuck: inFlight = %v (want false), anyInFlight = %v (want true)", c.inFlight(), c.anyInFlight())
	}
}
