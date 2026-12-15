package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// finalTestSpec is a run chart with the main region of 4.2, main.final of
// 4.5, stub main.final.escalated, main.gates, main.finishing.dirty and
// main.finished, a stub plan region (unreviewed, approved) and the liveness
// region. The stubs' rows never fire: tests read the configuration.
func finalTestSpec() chart.Spec[*runCtx] {
	var s chart.Spec[*runCtx]
	never := runGuard{Name: "stub: never", Fn: func(*runCtx) bool { return false }}
	stub := func(id, parent string, kind chart.Kind, initial string) {
		s.AddState(chart.State[*runCtx]{ID: id, Parent: parent, Kind: kind, Initial: initial})
	}
	s.AddState(chart.State[*runCtx]{ID: runRoot, Kind: chart.Parallel, Activity: runActivity})
	mainRegion(&s)
	finalRegion(&s)
	stub(stateMainFinalEscalated, stateMainFinal, chart.Atomic, "")
	stub(stateMainGates, stateMain, chart.Atomic, "")
	stub(stubFinishing, stateMain, chart.Compound, stateMainFinishingDirty)
	stub(stateMainFinishingDirty, stubFinishing, chart.Atomic, "")
	stub(stateMainFinished, stateMain, chart.Final, "")
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainFinalEscalated, Target: stateMainFinalFixing, Guard: never})
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainGates, Target: stateMainFinishingDirty, Guard: never})
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainFinishingDirty, Target: stateMainFinished, Guard: never})
	s.Ignore(stateMainFinal, EvPlanAdopted)
	s.Ignore(stateMainFinalEscalated, runEvents...)
	s.Ignore(stateMainGates, runEvents...)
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

var finalTestMachine = func() *chart.Machine[*runCtx] {
	m, err := chart.New(finalTestSpec())
	if err != nil {
		panic(err)
	}
	return m
}()

// findingsOn sets recordFindings as the hook for the test, whatever another
// test left in it, and restores the previous value.
func findingsOn(t *testing.T) {
	prev := recordFindingsHook
	recordFindingsHook = recordFindings
	t.Cleanup(func() { recordFindingsHook = prev })
}

// finalHarness drives the final test chart through passes in the 4.7 order:
// settle, fact events, settle, activities, emitted, then the liveness
// activity again.
type finalHarness struct {
	t     *testing.T
	in    Input
	cfg   []string
	chart *state.ChartState
	c     *runCtx
}

// newFinalHarness starts the chart in main.final.reviewing with the plan
// approved and every done record already seen.
func newFinalHarness(t *testing.T, in Input) *finalHarness {
	t.Helper()
	isolate(t)
	findingsOn(t)
	h := &finalHarness{t: t, in: in, chart: &state.ChartState{Seen: state.ChartSeen{Done: map[string]time.Time{}}}}
	h.reset()
	h.cfg = finalTestMachine.Initial(h.c)
	h.set(stateMain, stateMainFinalReviewing)
	h.set(statePlan, statePlanApproved)
	for id, r := range in.Run.Steps {
		if r.State == state.StepDone {
			h.chart.Seen.Done[id] = r.Ended
		}
	}
	return h
}

func (h *finalHarness) reset() {
	h.c = &runCtx{walker: &walker{in: h.in, seen: map[string]bool{}, files: allFiles(h.in.Plan),
		quick: h.in.Run.Mode == "quick"}, chart: h.chart}
}

func (h *finalHarness) set(region, st string) {
	cfg := slices.DeleteFunc(slices.Clone(h.cfg), func(s string) bool { return strings.HasPrefix(s, region+".") })
	h.cfg = append(cfg, st)
	slices.Sort(h.cfg)
	h.chart.Config = h.cfg
}

func (h *finalHarness) step(ev RunEvent) {
	h.t.Helper()
	h.c.ev = ev
	h.chart.Config = h.cfg
	next, _, err := finalTestMachine.Step(h.cfg, ev.Name, h.c)
	if err != nil {
		h.t.Fatalf("step %s: %v", ev.Name, err)
	}
	h.cfg = next
	h.chart.Config = next
}

func (h *finalHarness) pass() {
	h.t.Helper()
	h.reset()
	h.step(RunEvent{})
	evs, next := FactEvents(h.in, h.chart.Seen)
	h.chart.Seen = next
	for _, ev := range evs {
		h.step(ev)
	}
	h.step(RunEvent{})
	if err := finalTestMachine.Activities(h.cfg, h.c); err != nil {
		h.t.Fatal(err)
	}
	h.step(RunEvent{Name: EvEmitted})
}

func (h *finalHarness) wantIn(st string) {
	h.t.Helper()
	if !chart.In(h.cfg, st) {
		h.t.Fatalf("not in %s; config %v; ready %v; waiting %v", st, h.cfg, ids(h.c.ready), h.c.waiting)
	}
}

func (h *finalHarness) readyIDs() []string { return ids(h.c.ready) }

func (h *finalHarness) action(id string) Action {
	h.t.Helper()
	for _, a := range h.c.ready {
		if a.Step.ID == id {
			return a
		}
	}
	h.t.Fatalf("step %s not ready; ready = %v waiting = %v", id, h.readyIDs(), h.c.waiting)
	return Action{}
}

// apply stores a finished record and applies it, as the engine's
// finishRecord does.
func (h *finalHarness) apply(r *state.StepRecord, rep *report.Report) {
	h.in.Run.Steps[r.ID] = r
	Apply(h.in.Run, r, rep, h.in.Cfg, nil)
}

// stalled runs stalled on a fresh context over the harness input.
func (h *finalHarness) stalled() (bool, []string) {
	h.reset()
	return stalled(h.c)
}

// review is a finished final review record of attempt n with its own report
// path.
func reviewRec(id string, status model.Status, min, n int) *state.StepRecord {
	r := rec(id, status, min)
	r.Attempt = n
	r.Report = fmt.Sprintf("/r/%s-a%d.md", strings.ReplaceAll(id, "/", "_"), n)
	return r
}

func rvFinding(id string, sev report.Severity) report.Finding {
	return report.Finding{ID: id, Severity: sev, Path: "a.go", Summary: "finding " + id}
}

func reviewRep(status model.Status, fs ...report.Finding) *report.Report {
	return &report.Report{Status: status, Findings: fs}
}

// fixDoneAt applies the done fix wave n with the inputs of its action.
func (h *finalHarness) fixDoneAt(n, min int, status model.Status) {
	h.t.Helper()
	id := FinalFixStep(fmt.Sprint(n))
	a := h.action(id)
	r := rec(id, status, min)
	r.Inputs = a.Inputs
	h.apply(r, nil)
}

// failingFinal starts a harness in final.reviewing with final/review failed
// with fs at minute 11 and final/refactor passed.
func failingFinal(t *testing.T, fs ...report.Finding) *finalHarness {
	h := newFinalHarness(t, finalInput())
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail, fs...))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	return h
}

func findingStates(run *state.RunState) map[string]string {
	out := map[string]string{}
	for _, f := range run.Findings {
		out[f.ID] = f.State
	}
	return out
}

func TestFinalRegionValid(t *testing.T) {
	if errs := chart.Validate(finalTestSpec()); len(errs) > 0 {
		t.Fatalf("Validate: %v", errors.Join(errs...))
	}
}

func TestFinalRegionPhaseLedger(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.set(stateMain, stateMainExecuting)
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	var got []string
	for _, e := range h.c.effects {
		if e.Kind == RunEffectLedger && e.Event.Kind == state.KindPhase {
			got = append(got, e.Event.Text)
		}
	}
	want := []string{"exit " + stateMainExecuting, "enter " + stateMainFinal}
	if !slices.Equal(got, want) {
		t.Errorf("phase ledger = %v, want %v", got, want)
	}
	if _, ok := h.chart.Entered[stateMainFinal]; !ok {
		t.Errorf("Entered = %v, want %s", h.chart.Entered, stateMainFinal)
	}
}

func TestFinalRegionWaitsForCurrentReviews(t *testing.T) {
	in := finalInput()
	h := newFinalHarness(t, in)
	noWave := func(when string) {
		t.Helper()
		for _, id := range h.readyIDs() {
			if IsFinalFix(id) || strings.HasPrefix(id, FinalCommitPrefix) || strings.HasPrefix(id, GatePrefix) {
				t.Errorf("%s: %s ready before every review is current", when, id)
			}
		}
		h.wantIn(stateMainFinalReviewing)
	}

	h.pass()
	noWave("no review")
	if got, want := h.readyIDs(), []string{FinalRefactorStep, FinalReviewStep}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}

	// A pending wave and a passed review: the refactor review is missing.
	h.in.Run.FixWaves = 1
	put(&h.in, rec(FinalFixStep("1"), model.StatusDone, 5))
	h.apply(reviewRec(FinalReviewStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	noWave("refactor missing")
	if got, want := h.readyIDs(), []string{FinalRefactorStep}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}

	// The refactor review failed, but final/review went stale.
	h.apply(reviewRec(FinalRefactorStep, model.StatusFail, 12, 1), reviewRep(model.StatusFail, rvFinding("", report.SeverityImportant)))
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	noWave("review stale")
	if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}

	h.in.Stale[FinalReviewStep] = false
	h.pass()
	h.wantIn(stateMainFinalFixing)
}

func TestFinalRegionWaveConverges(t *testing.T) {
	h := failingFinal(t, rvFinding("", report.SeverityImportant))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	a := h.action(FinalFixStep("1"))
	if want := []string{"/r/final_review-a1.md"}; !slices.Equal(a.Inputs, want) || a.Step.Role != model.RoleFixer {
		t.Errorf("fix action inputs %v role %s", a.Inputs, a.Step.Role)
	}
	if got := h.in.Run.Waves; len(got) != 1 || got[0].N != 1 || !slices.Equal(got[0].Inputs, []string{"final/review__a1#1"}) {
		t.Fatalf("waves = %+v", got)
	}

	put(&h.in, running(FinalFixStep("1"), model.StepKindAgent))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if len(h.c.ready) != 0 || !slices.Contains(h.c.waiting, "final/fix-1: running") {
		t.Errorf("running wave: ready %v waiting %v", h.readyIDs(), h.c.waiting)
	}

	r := rec(FinalFixStep("1"), model.StatusDone, 12)
	r.Inputs = a.Inputs
	h.apply(r, nil)
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
		t.Errorf("re-review ready = %v, want %v", got, want)
	}

	h.apply(reviewRec(FinalReviewStep, model.StatusPass, 13, 2), reviewRep(model.StatusPass))
	if s, ids := h.stalled(); s {
		t.Errorf("stalled after a clean re-review: %v", ids)
	}
	h.pass()
	h.wantIn(stateMainFinalCommitting)
	if c := h.action(FinalCommitStep("1")); c.Auto != "commit" || c.Step.Kind != model.StepKindAuto {
		t.Errorf("commit action = %+v", c)
	}
	if got := findingStates(h.in.Run)["final/review__a1#1"]; got != state.FindingFixed {
		t.Errorf("input finding state = %q, want fixed", got)
	}

	put(&h.in, rec(FinalCommitStep("1"), model.StatusDone, 14))
	h.pass()
	h.wantIn(stateMainGates)
}

// waveThenReReview runs wave 1 for the failing review, ends it done at
// minute 12 and applies the re-review at minute 13.
func waveThenReReview(t *testing.T, first []report.Finding, status model.Status, again ...report.Finding) *finalHarness {
	h := failingFinal(t, first...)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneAt(1, 12, model.StatusDone)
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	h.apply(reviewRec(FinalReviewStep, status, 13, 2), reviewRep(status, again...))
	return h
}

func TestConvergenceSameIDStalls(t *testing.T) {
	h := waveThenReReview(t, []report.Finding{rvFinding("f1", report.SeverityImportant)},
		model.StatusFail, rvFinding("f1", report.SeverityImportant))
	s, got := h.stalled()
	if !s || !slices.Equal(got, []string{"final/review/f1"}) {
		t.Fatalf("stalled = %v %v, want true [final/review/f1]", s, got)
	}
	h.pass()
	h.wantIn(stateMainFinalEscalated)
}

func TestConvergenceIDsCarryAttempt(t *testing.T) {
	h := waveThenReReview(t, []report.Finding{rvFinding("", report.SeverityImportant)},
		model.StatusFail, rvFinding("", report.SeverityImportant))
	if got, want := findingStates(h.in.Run), map[string]string{
		"final/review__a1#1": state.FindingFixed, "final/review__a2#1": state.FindingOpen,
	}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("findings = %v, want %v", got, want)
	}
	if s, got := h.stalled(); s {
		t.Fatalf("stalled on a new id: %v", got)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 2 || w[1].N != 2 || !slices.Equal(w[1].Inputs, []string{"final/review__a2#1"}) {
		t.Errorf("waves = %+v", w)
	}
	h.action(FinalFixStep("2"))
}

func TestConvergenceCountGrowthStalls(t *testing.T) {
	h := waveThenReReview(t, []report.Finding{rvFinding("a", report.SeverityImportant)},
		model.StatusFail, rvFinding("b", report.SeverityCritical), rvFinding("c", report.SeverityImportant))
	s, got := h.stalled()
	if !s || !slices.Equal(got, []string{"final/review/b", "final/review/c"}) {
		t.Fatalf("stalled = %v %v, want true [final/review/b final/review/c]", s, got)
	}
	h.pass()
	h.wantIn(stateMainFinalEscalated)
}

func TestConvergenceMinorsNeverStall(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 11, 1), reviewRep(model.StatusPassMinor, rvFinding("m1", report.SeverityMinor)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 1 || !slices.Equal(w[0].Inputs, []string{"final/review/m1"}) {
		t.Fatalf("waves = %+v", w)
	}
	h.fixDoneAt(1, 12, model.StatusDone)
	if len(h.in.Run.MinorFindings) != 0 {
		t.Fatalf("minors after the wave = %v", h.in.Run.MinorFindings)
	}
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 13, 2), reviewRep(model.StatusPassMinor,
		rvFinding("m1", report.SeverityMinor), rvFinding("", report.SeverityMinor), rvFinding("", report.SeverityMinor)))
	if s, got := h.stalled(); s {
		t.Fatalf("a minors-only wave stalled: %v", got)
	}
	if want := []string{"/r/final_review-a2.md"}; !slices.Equal(h.in.Run.MinorFindings, want) {
		t.Errorf("minors = %v, want %v", h.in.Run.MinorFindings, want)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.action(FinalFixStep("2"))
}

func TestConvergenceNoIDsConverge(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	// Records written without Apply carry no ledger entry, so no ids.
	put(&h.in, reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRec(FinalRefactorStep, model.StatusPass, 11, 1))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 1 || len(w[0].Inputs) != 0 {
		t.Fatalf("waves = %+v", w)
	}
	h.fixDoneAt(1, 12, model.StatusDone)
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	put(&h.in, reviewRec(FinalReviewStep, model.StatusFail, 13, 2))
	if s, got := h.stalled(); s {
		t.Fatalf("stalled without ids: %v", got)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.action(FinalFixStep("2"))
}

// gateWave records wave 1 for a red lint gate on scope tree t1 (with a job
// log when withLog) once both final reviews passed, as entering
// final.fixing from main.gates does, and returns the wave's fix action.
func gateWave(t *testing.T, withLog bool) (*finalHarness, Action) {
	h := newFinalHarness(t, finalInput())
	h.apply(reviewRec(FinalReviewStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	lint := rec(GateStep("lint"), model.StatusFail, 15)
	if withLog {
		lint.JobID = "j1"
		h.in.Jobs = append(h.in.Jobs, jobs.Job{ID: "j1", Step: lint.ID, Log: "/jobs/j1.log", Started: at(14)})
	}
	put(&h.in, lint, rec(GateStep("unit"), model.StatusPass, 15))
	h.in.ScopeTrees = map[string]string{lint.ID: "t1", GateStep("unit"): "u1"}
	h.set(stateMain, stateMainFinalFixing)
	h.reset()
	fnaRecordWave.Fn(h.c)
	fnaActFixing.Fn(h.c)
	if w := h.in.Run.Waves; len(w) != 1 || !slices.Equal(w[0].Inputs, []string{"gate/lint@t1"}) {
		t.Fatalf("waves = %+v", w)
	}
	return h, h.action(FinalFixStep("1"))
}

// gateFailsAgain ends wave 1 done at minute 16 and fails lint again at
// minute 17 on scope tree tree.
func (h *finalHarness) gateFailsAgain(tree string, withLog bool) {
	h.fixDoneAt(1, 16, model.StatusDone)
	if s, got := h.stalled(); s {
		h.t.Fatalf("stalled before the gate ran again: %v", got)
	}
	lint := rec(GateStep("lint"), model.StatusFail, 17)
	if withLog {
		lint.JobID = "j2"
		h.in.Jobs = append(h.in.Jobs, jobs.Job{ID: "j2", Step: lint.ID, Log: "/jobs/j2.log", Started: at(16)})
	}
	put(&h.in, lint)
	h.in.ScopeTrees[lint.ID] = tree
}

func TestConvergenceGateNewTreeGranted(t *testing.T) {
	h, a := gateWave(t, true)
	if !slices.Equal(a.Inputs, []string{"/jobs/j1.log"}) || a.Step.Reason != "" {
		t.Errorf("fix action inputs %v reason %q", a.Inputs, a.Step.Reason)
	}
	h.gateFailsAgain("t2", true)
	if s, got := h.stalled(); s {
		t.Errorf("stalled on a changed scope tree: %v", got)
	}
}

func TestConvergenceGateSameTreeStalls(t *testing.T) {
	h, _ := gateWave(t, true)
	h.gateFailsAgain("t1", true)
	if s, got := h.stalled(); !s || !slices.Equal(got, []string{"gate/lint"}) {
		t.Errorf("stalled = %v %v, want true [gate/lint]", s, got)
	}
}

func TestConvergenceGateNoLogOnce(t *testing.T) {
	h, a := gateWave(t, false)
	if !slices.Equal(a.Inputs, []string{"gate/lint"}) || a.Step.Reason != "gate/lint failed: no log" {
		t.Errorf("fix action inputs %v reason %q", a.Inputs, a.Step.Reason)
	}
	h.gateFailsAgain("t2", false)
	if s, got := h.stalled(); !s || !slices.Equal(got, []string{"gate/lint"}) {
		t.Errorf("stalled = %v %v, want true [gate/lint]", s, got)
	}
}

func TestFinalRegionCeiling(t *testing.T) {
	for _, tc := range []struct {
		waves int
		want  string
	}{{3, stateMainFinalEscalated}, {2, stateMainFinalFixing}} {
		t.Run(fmt.Sprint(tc.waves), func(t *testing.T) {
			in := finalInput()
			in.Run.FixWaves = tc.waves
			put(&in, rec(FinalFixStep(fmt.Sprint(tc.waves)), model.StatusDone, 10))
			in.Run.Waves = []state.Wave{{N: tc.waves}}
			h := newFinalHarness(t, in)
			h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail, rvFinding("", report.SeverityImportant)))
			h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
			if s, got := h.stalled(); s {
				t.Fatalf("stalled: %v", got)
			}
			h.pass()
			h.wantIn(tc.want)
		})
	}
}

func TestFindingsFixedAfterCleanReReview(t *testing.T) {
	in := finalInput()
	h := newFinalHarness(t, in)
	task := reviewRec("task-1/review", model.StatusPassMinor, 5, 1)
	task.Task = "1"
	h.apply(task, reviewRep(model.StatusPassMinor, rvFinding("", report.SeverityMinor)))
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail,
		rvFinding("f1", report.SeverityImportant), rvFinding("", report.SeverityMinor)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	if want := []string{"/r/task-1_review-a1.md", "/r/final_review-a1.md"}; !slices.Equal(h.in.Run.MinorFindings, want) {
		t.Fatalf("minors = %v, want %v", h.in.Run.MinorFindings, want)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 1 || !slices.Equal(w[0].Inputs, []string{"final/review/f1", "task-1/review__a1#1", "final/review__a1#2"}) {
		t.Fatalf("waves = %+v", w)
	}
	h.fixDoneAt(1, 12, model.StatusDone)
	h.pass()
	h.apply(reviewRec(FinalReviewStep, model.StatusPass, 13, 2), reviewRep(model.StatusPass))
	for id, st := range findingStates(h.in.Run) {
		if st != state.FindingFixed {
			t.Errorf("finding %s is %s, want fixed", id, st)
		}
	}
	if len(h.in.Run.MinorFindings) != 0 {
		t.Errorf("minors = %v, want none", h.in.Run.MinorFindings)
	}
	h.pass()
	h.wantIn(stateMainFinalCommitting)
}

// TestFindingsEchoNewSeverity: an echo takes the new severity and does not
// stall. The re-review also reports a new minor, so the open set changed
// and the next wave runs (R7: an unchanged set escalates).
func TestFindingsEchoNewSeverity(t *testing.T) {
	h := waveThenReReview(t, []report.Finding{rvFinding("f1", report.SeverityImportant)},
		model.StatusPassMinor, rvFinding("f1", report.SeverityMinor), rvFinding("n1", report.SeverityMinor))
	f := h.in.Run.Findings[slices.IndexFunc(h.in.Run.Findings, func(f state.Finding) bool { return f.ID == "final/review/f1" })]
	if f.Severity != string(report.SeverityMinor) || f.State != state.FindingOpen || f.Report != "/r/final_review-a2.md" {
		t.Errorf("echoed finding = %+v", f)
	}
	if len(h.in.Run.Findings) != 2 {
		t.Errorf("findings = %+v, want the echoed entry and the new one", h.in.Run.Findings)
	}
	if want := []string{"/r/final_review-a2.md"}; !slices.Equal(h.in.Run.MinorFindings, want) {
		t.Errorf("minors = %v, want %v", h.in.Run.MinorFindings, want)
	}
	if s, got := h.stalled(); s {
		t.Errorf("stalled on a finding echoed as minor: %v", got)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
}

func TestFindingsMinorOrderStable(t *testing.T) {
	run := &state.RunState{Steps: map[string]*state.StepRecord{},
		MinorFindings: []string{"/legacy", "/b"},
		Findings:      []state.Finding{{ID: "x", Severity: "minor", Report: "/b", State: state.FindingOpen}}}
	c := reviewRec(FinalReviewStep, model.StatusPassMinor, 5, 1)
	c.Report = "/c"
	recordFindings(run, c, reviewRep(model.StatusPassMinor, rvFinding("", report.SeverityMinor)))
	if want := []string{"/legacy", "/b", "/c"}; !slices.Equal(run.MinorFindings, want) {
		t.Fatalf("minors = %v, want %v", run.MinorFindings, want)
	}
	run.Findings[0].State = state.FindingAccepted
	recordFindings(run, rec("task-1/review", model.StatusPass, 6), reviewRep(model.StatusPass))
	if want := []string{"/legacy", "/c"}; !slices.Equal(run.MinorFindings, want) {
		t.Errorf("minors = %v, want %v", run.MinorFindings, want)
	}
}

func TestFinalRegionNotDoneWaveAsksBeforeNext(t *testing.T) {
	for _, status := range []model.Status{model.StatusBlockedReasoning, model.StatusNeedsContext} {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stale=%v", status, stale), func(t *testing.T) {
				h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
				h.pass()
				h.wantIn(stateMainFinalFixing)
				a := h.action(FinalFixStep("1"))
				put(&h.in, running(FinalFixStep("1"), model.StepKindAgent))
				h.pass()
				r := rec(FinalFixStep("1"), status, 12)
				r.Inputs = a.Inputs
				h.apply(r, nil)
				if h.in.Run.FixWaves != 0 {
					t.Fatalf("FixWaves = %d after a %s wave, want 0", h.in.Run.FixWaves, status)
				}
				if !stale {
					// The wave changed nothing the reviews read: ask now.
					h.pass()
					h.wantIn(stateMainFinalEscalated)
					return
				}
				// The partial edits staled the review: it runs again, then
				// the partial edits are committed; the gates ask next (4.6).
				h.in.Stale[FinalReviewStep] = true
				h.pass()
				h.wantIn(stateMainFinalReviewing)
				if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
					t.Fatalf("ready = %v, want %v", got, want)
				}
				h.in.Stale[FinalReviewStep] = false
				h.apply(reviewRec(FinalReviewStep, model.StatusPass, 13, 2), reviewRep(model.StatusPass))
				h.pass()
				h.wantIn(stateMainFinalCommitting)
				h.action(FinalCommitStep("1"))
				put(&h.in, rec(FinalCommitStep("1"), model.StatusDone, 14))
				h.pass()
				h.wantIn(stateMainGates)
			})
		}
	}
}

// TestConvergenceMinorEchoedImportantGranted: a wave whose inputs were only
// minors stays granted when the re-review echoes a minor as important; the
// wave's Severe snapshot, not the ledger, decides (F-1).
func TestConvergenceMinorEchoedImportantGranted(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 11, 1), reviewRep(model.StatusPassMinor, rvFinding("m1", report.SeverityMinor)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 1 || !slices.Equal(w[0].Inputs, []string{"final/review/m1"}) || len(w[0].Severe) != 0 {
		t.Fatalf("waves = %+v", w)
	}
	h.fixDoneAt(1, 12, model.StatusDone)
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	h.in.Stale[FinalReviewStep] = false
	// The new minor n1 changes the open set, so R7 does not escalate.
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail,
		rvFinding("m1", report.SeverityImportant), rvFinding("n1", report.SeverityMinor)))
	if s, got := h.stalled(); s {
		t.Fatalf("a minors-only wave stalled on an upgraded echo: %v", got)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 2 || !slices.Equal(w[1].Severe, []string{"final/review/m1"}) {
		t.Errorf("waves = %+v", w)
	}
}

// TestConvergenceEchoedMinorCountsBefore: an important input echoed as minor
// still counts in the wave's before set, so two new important findings
// against two important inputs do not stall (F-1).
func TestConvergenceEchoedMinorCountsBefore(t *testing.T) {
	h := waveThenReReview(t,
		[]report.Finding{rvFinding("a", report.SeverityImportant), rvFinding("b", report.SeverityImportant)},
		model.StatusFail,
		rvFinding("a", report.SeverityMinor), rvFinding("c", report.SeverityImportant), rvFinding("d", report.SeverityCritical))
	if w := h.in.Run.Waves[0]; !slices.Equal(w.Severe, []string{"final/review/a", "final/review/b"}) {
		t.Fatalf("wave 1 Severe = %v, want [final/review/a final/review/b]", w.Severe)
	}
	if s, got := h.stalled(); s {
		t.Fatalf("stalled with 2 important before and 2 after: %v", got)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
}

// TestConvergenceGateLogThenNoLogGranted: the no-log rule reads the input
// failure; a gate whose input failure had a log is granted on a changed scope
// tree even when it fails again with no log (F-2, D14).
func TestConvergenceGateLogThenNoLogGranted(t *testing.T) {
	h, _ := gateWave(t, true)
	h.gateFailsAgain("t2", false)
	if s, got := h.stalled(); s {
		t.Errorf("stalled: %v; the input failure had a log and the tree changed", got)
	}
}

// TestConvergenceGateNoLogThenLogStalls: a gate whose input failure had no
// log stalls on its second failure, even with a log on a changed tree (F-2,
// D14).
func TestConvergenceGateNoLogThenLogStalls(t *testing.T) {
	h, _ := gateWave(t, false)
	h.gateFailsAgain("t2", true)
	if s, got := h.stalled(); !s || !slices.Equal(got, []string{"gate/lint"}) {
		t.Errorf("stalled = %v %v, want true [gate/lint]", s, got)
	}
}

// TestFindingsNotFixedWhenOtherReviewEchoes: after a done wave, an input id
// becomes fixed only when no re-review reports it again (S17.5), whatever
// order the re-reviews end in. Another step echoes it by its run key (R6).
func TestFindingsNotFixedWhenOtherReviewEchoes(t *testing.T) {
	for _, echoFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("echo first %v", echoFirst), func(t *testing.T) {
			h := waveThenReviews(t)
			echo := func(min int) {
				h.in.Stale[FinalRefactorStep] = false
				h.apply(reviewRec(FinalRefactorStep, model.StatusFail, min, 2),
					reviewRep(model.StatusFail, rvFinding("final/review/f1", report.SeverityImportant)))
			}
			clean := func(min int) {
				h.apply(reviewRec(FinalReviewStep, model.StatusPass, min, 2), reviewRep(model.StatusPass))
			}
			if echoFirst {
				echo(13)
				clean(14)
			} else {
				clean(13)
				echo(14)
			}
			if got := findingStates(h.in.Run)["final/review/f1"]; got != state.FindingOpen {
				t.Fatalf("final/review/f1 = %q, want open", got)
			}
			if s, got := h.stalled(); !s || !slices.Equal(got, []string{"final/review/f1"}) {
				t.Errorf("stalled = %v %v, want true [final/review/f1]", s, got)
			}
			h.pass()
			h.wantIn(stateMainFinalEscalated)
		})
	}
}

// waveThenReviews runs wave 1 for final/review failed with the important
// f1, ends it done at minute 12, marks final/refactor stale (the wave's
// edit) and returns in final.reviewing with final/review due. The refactor
// passed, so the done wave does not issue it again (R11).
func waveThenReviews(t *testing.T) *finalHarness {
	t.Helper()
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneAt(1, 12, model.StatusDone)
	h.in.Stale[FinalRefactorStep] = true // the wave's edit
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("re-reviews ready = %v, want %v", got, want)
	}
	return h
}

// fixDoneFrom ends the ready wave n at minute min with status, started on
// base tree tree, and marks both final reviews stale (the wave's edit).
func (h *finalHarness) fixDoneFrom(n, min int, status model.Status, tree string) {
	h.t.Helper()
	id := FinalFixStep(fmt.Sprint(n))
	a := h.action(id)
	r := rec(id, status, min)
	r.Inputs, r.BaseTree = a.Inputs, tree
	h.apply(r, nil)
	h.in.Stale[FinalReviewStep] = true
	h.in.Stale[FinalRefactorStep] = true
}

// TestFinalReReviewWaveScope (R11): the first final reviews cover the whole
// branch; a re-review after done wave n carries wave n's base tree; a
// refactor that passed is not issued again, and the commit is still reached.
func TestFinalReReviewWaveScope(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.pass()
	for _, id := range []string{FinalReviewStep, FinalRefactorStep} {
		if b := h.action(id).Base; b != "" {
			t.Errorf("first %s base = %q, want none", id, b)
		}
	}
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail, rvFinding("f1", report.SeverityImportant)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("after wave 1 ready = %v, want %v", got, want)
	}
	if b := h.action(FinalReviewStep).Base; b != "w1" {
		t.Errorf("re-review after wave 1 base = %q, want w1", b)
	}

	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail, rvFinding("f2", report.SeverityImportant)))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(2, 14, model.StatusDone, "w2")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("after wave 2 ready = %v, want %v", got, want)
	}
	if b := h.action(FinalReviewStep).Base; b != "w2" {
		t.Errorf("re-review after wave 2 base = %q, want w2", b)
	}

	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusPass, 15, 3), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalCommitting)
	if got, want := h.readyIDs(), []string{FinalCommitStep("2")}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}
}

// TestFinalReReviewRefactorOpenMinor (R11): a refactor that passed with a
// minor the wave took as input runs again after the wave, with the wave's
// base tree.
func TestFinalReReviewRefactorOpenMinor(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail, rvFinding("f1", report.SeverityImportant)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPassMinor, 11, 1), reviewRep(model.StatusPassMinor, rvFinding("m1", report.SeverityMinor)))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalRefactorStep, FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v", got, want)
	}
	if b := h.action(FinalRefactorStep).Base; b != "w1" {
		t.Errorf("refactor re-review base = %q, want w1", b)
	}
}

// TestFinalReReviewQuickMinorRefactor (R11): in quick mode no final/review
// closes the wave's input findings, so a refactor that passed clean runs
// again after a done wave whose input minor (from a task review) is still
// open.
func TestFinalReReviewQuickMinorRefactor(t *testing.T) {
	in := finalInput()
	in.Run.Mode = "quick"
	in.Run.MinorFindings = []string{"/r/task-1_review.md"}
	in.Run.Findings = []state.Finding{{ID: "t1", Severity: string(report.SeverityMinor), Report: "/r/task-1_review.md", State: state.FindingOpen}}
	h := newFinalHarness(t, in)
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 1 || !slices.Contains(w[0].Inputs, "t1") {
		t.Fatalf("waves = %+v, want wave 1 with t1", w)
	}
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalRefactorStep}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v", got, want)
	}
	if b := h.action(FinalRefactorStep).Base; b != "w1" {
		t.Errorf("refactor re-review base = %q, want w1", b)
	}
}

// TestFinalReReviewBasePerReview (R11): each re-review's base is the first
// done wave since its own last record. The refactor stands across wave 1,
// then wave 2's open input m2 sends it again: its base is wave 1's tree, so
// it sees both waves; final/review stays current across wave 2.
func TestFinalReReviewBasePerReview(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 13, 2), reviewRep(model.StatusPassMinor, rvFinding("m2", report.SeverityMinor)))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(2, 14, model.StatusDone, "w2")
	h.in.Stale[FinalReviewStep] = false // wave 2 left final/review's cited paths alone
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalRefactorStep}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v", got, want)
	}
	if b := h.action(FinalRefactorStep).Base; b != "w1" {
		t.Errorf("refactor re-review base = %q, want w1 (first wave it has not seen)", b)
	}
}

// TestFinalReReviewAfterGatesBase: once the gates passed, a re-review after
// a done wave carries the gates head, not the wave's tree.
func TestFinalReReviewAfterGatesBase(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.chart.GatesHead = "g1"
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if b := h.action(FinalReviewStep).Base; b != "g1" {
		t.Errorf("re-review base = %q, want g1", b)
	}
}

// TestFinalReReviewBlockedWaveAfterDone: a wave that ended blocked after a
// done wave keeps today's re-review: the refactor runs again and the
// reviews carry no wave base.
func TestFinalReReviewBlockedWaveAfterDone(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	h.pass()
	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail, rvFinding("f2", report.SeverityImportant)))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneFrom(2, 14, model.StatusBlockedContext, "w2")
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalRefactorStep, FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v", got, want)
	}
	for _, id := range []string{FinalReviewStep, FinalRefactorStep} {
		if b := h.action(id).Base; b != "" {
			t.Errorf("%s base = %q, want none", id, b)
		}
	}
}

// TestFinalRefactorStaleAfterNewTaskWork: task work that ends after the
// refactor (a replan's new leaf) makes it run again even after a done wave.
func TestFinalRefactorStaleAfterNewTaskWork(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.fixDoneFrom(1, 12, model.StatusDone, "w1")
	put(&h.in, rec("task-9/commit", model.StatusPass, 13))
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got := h.readyIDs(); !slices.Contains(got, FinalRefactorStep) {
		t.Fatalf("ready = %v, want final/refactor among them", got)
	}
}

// TestFinalRegionLostWaveReReviews: a chase stops the running wave after
// it edited, and the engine archives its record. The stale reviews run
// again, then the same wave runs again with its entry replaced (S17.5).
func TestFinalRegionLostWaveReReviews(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	fix := FinalFixStep("1")
	r := running(fix, model.StepKindAgent)
	r.Started = at(12)
	put(&h.in, r)
	h.in.Stale[FinalReviewStep] = true
	h.in.Stale[FinalRefactorStep] = true
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if len(h.c.ready) != 0 || !slices.Contains(h.c.waiting, fix+": running") {
		t.Fatalf("running wave with stale reviews: ready %v waiting %v", h.readyIDs(), h.c.waiting)
	}

	archived := h.in.Run.Steps[fix]
	delete(h.in.Run.Steps, fix)
	archived.ID, archived.State, archived.Ended = fix+"@r1", state.StepStale, at(13) // as the engine archives a running record
	h.in.Run.Steps[archived.ID] = archived
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := h.readyIDs(), []string{FinalRefactorStep, FinalReviewStep}; !slices.Equal(got, want) {
		t.Fatalf("re-reviews ready = %v, want %v", got, want)
	}

	h.in.Stale = map[string]bool{}
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail, rvFinding("f1", report.SeverityImportant)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 13, 2), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if a := h.action(fix); !slices.Equal(a.Inputs, []string{"/r/final_review-a2.md"}) {
		t.Errorf("wave inputs = %v", a.Inputs)
	}
	if w := h.in.Run.Waves; len(w) != 1 || w[0].N != 1 || !slices.Equal(w[0].Inputs, []string{"final/review/f1"}) {
		t.Errorf("waves = %+v, want wave 1 replaced in place", w)
	}
}

// TestFinalRegionEscalatedWaveWithStaleReview: the human answers wave while
// a final review went stale in final.escalated, whose wave row does not
// check the reviews. The lost-wave row does not fire on entry: the wave runs
// (nothing of it started after the answer), and only a wave that started
// and is gone sends the run back to re-review. An attempt that ended before
// the answer (a not-done wave the human answered) does not count.
func TestFinalRegionEscalatedWaveWithStaleReview(t *testing.T) {
	h := ceilingInput(t, false)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.in.Stale[FinalRefactorStep] = true
	fix := FinalFixStep("4")
	old := rec(fix, model.StatusBlockedContext, 15)
	old.Started = at(14)
	put(&h.in, old)
	h.seeAll()
	h.answer(20, FixWavesActions(false), ActionWave, false)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.action(fix)

	r := running(fix, model.StepKindAgent)
	r.Started = at(21)
	put(&h.in, r)
	h.pass()
	h.wantIn(stateMainFinalFixing)

	delete(h.in.Run.Steps, fix)
	r.ID, r.State, r.Ended = fix+"@r1", state.StepStale, at(22) // as the engine archives a running record
	h.in.Run.Steps[r.ID] = r
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if got, want := ids(h.c.ready), []string{FinalRefactorStep}; !slices.Equal(got, want) {
		t.Errorf("re-reviews ready = %v, want %v", got, want)
	}
}

// minorTaskReview applies the pass-minor review of task id at minute min
// with minor findings of the report ids.
func (h *finalHarness) minorTaskReview(task string, min int, ids ...string) {
	h.t.Helper()
	r := reviewRec("task-"+task+"/review", model.StatusPassMinor, min, 1)
	r.Task = model.TaskID(task)
	var fs []report.Finding
	for _, id := range ids {
		fs = append(fs, rvFinding(id, report.SeverityMinor))
	}
	h.apply(r, reviewRep(model.StatusPassMinor, fs...))
}

// TestFindingKeysPerStep (R6): the pilot run's case. Tasks 1.2, 2.2 and 1.3
// each report F-1 and F-2; every finding keeps its own entry, keyed by its
// step, and none replaces another.
func TestFindingKeysPerStep(t *testing.T) {
	h := newFinalHarness(t, finalInput())
	h.minorTaskReview("1.2", 5, "F-1", "F-2")
	h.minorTaskReview("2.2", 6, "F-1", "F-2")
	h.minorTaskReview("1.3", 7, "F-1", "F-2")
	want := map[string]string{}
	for _, task := range []string{"1.2", "2.2", "1.3"} {
		for _, id := range []string{"F-1", "F-2"} {
			want["task-"+task+"/review/"+id] = state.FindingOpen
		}
	}
	if got := findingStates(h.in.Run); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	for _, f := range h.in.Run.Findings {
		task := strings.TrimPrefix(f.ID[:strings.Index(f.ID, "/review/")], "task-")
		if wantRep := fmt.Sprintf("/r/task-%s_review-a1.md", task); f.Report != wantRep {
			t.Errorf("finding %s report = %s, want %s", f.ID, f.Report, wantRep)
		}
	}
	if len(h.in.Run.MinorFindings) != 3 {
		t.Errorf("minors = %v, want the three task reports", h.in.Run.MinorFindings)
	}
}

// TestFindingKeyReReviewSameStep (R6): a re-review of the same step matches
// its earlier finding by the step key; one that no longer reports it closes
// it after a done wave.
func TestFindingKeyReReviewSameStep(t *testing.T) {
	h := waveThenReReview(t, []report.Finding{rvFinding("F-1", report.SeverityImportant)}, model.StatusPass)
	if got, want := findingStates(h.in.Run), map[string]string{"final/review/F-1": state.FindingFixed}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
}

// TestFindingKeyLegacyBareID (R6): a run written before step keys holds a
// bare F-1. A new step's F-1 gets its own key and leaves the old entry as
// it is; an old state without a line field loads with Line nil.
func TestFindingKeyLegacyBareID(t *testing.T) {
	var old state.Finding
	if err := json.Unmarshal([]byte(`{"id":"F-1","severity":"minor","report":"/old.md","path":"a.go","summary":"s","state":"open"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.ID != "F-1" || old.Line != nil {
		t.Fatalf("old finding = %+v", old)
	}
	in := finalInput()
	in.Run.Findings = []state.Finding{old}
	in.Run.MinorFindings = []string{"/old.md"}
	h := newFinalHarness(t, in)
	h.minorTaskReview("1.3", 7, "F-1")
	want := map[string]string{"F-1": state.FindingOpen, "task-1.3/review/F-1": state.FindingOpen}
	if got := findingStates(h.in.Run); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	if h.in.Run.Findings[0] != old {
		t.Errorf("legacy entry = %+v, want %+v", h.in.Run.Findings[0], old)
	}
}

// TestFindingLineCopied (R5 support): the entry holds the report's line as
// its own copy; a finding without a line has none.
func TestFindingLineCopied(t *testing.T) {
	run := &state.RunState{Steps: map[string]*state.StepRecord{}}
	line := 42
	f := rvFinding("F-1", report.SeverityImportant)
	f.Line = &line
	rep := reviewRep(model.StatusFail, f, rvFinding("F-2", report.SeverityMinor))
	recordFindings(run, reviewRec(FinalReviewStep, model.StatusFail, 5, 1), rep)
	if len(run.Findings) != 2 || run.Findings[0].Line == nil || *run.Findings[0].Line != 42 || run.Findings[1].Line != nil {
		t.Fatalf("findings = %+v", run.Findings)
	}
	line = 7
	if *run.Findings[0].Line != 42 {
		t.Errorf("entry line follows the report: %d", *run.Findings[0].Line)
	}
}

// minorsWave runs wave 1 for the minors ids of a pass-minor final review at
// minute 11 and ends it done at minute 12.
func minorsWave(t *testing.T, ids ...string) *finalHarness {
	t.Helper()
	h := newFinalHarness(t, finalInput())
	var fs []report.Finding
	for _, id := range ids {
		fs = append(fs, rvFinding(id, report.SeverityMinor))
	}
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 11, 1), reviewRep(model.StatusPassMinor, fs...))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneAt(1, 12, model.StatusDone)
	return h
}

// TestWaveUnchangedNoReReview (R7): the pilot's last wave edited nothing,
// so the reviews stayed current and none ran again. Its minors are still
// open in the ledger (Apply dropped their report from MinorFindings), so
// the run escalates at once instead of reaching the gates.
func TestWaveUnchangedNoReReview(t *testing.T) {
	h := minorsWave(t, "m1", "m2")
	if len(h.in.Run.MinorFindings) != 0 {
		t.Fatalf("minors after the wave = %v", h.in.Run.MinorFindings)
	}
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.reset()
	if got, want := h.c.escalationReason(), "final/fix-1 changed no open finding; still open: final/review/m1, final/review/m2"; got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
}

// TestWaveUnchangedEchoed (R7): the re-review reports every input again and
// nothing else, so the wave changed no open finding.
func TestWaveUnchangedEchoed(t *testing.T) {
	h := minorsWave(t, "m1", "m2")
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 13, 2), reviewRep(model.StatusPassMinor,
		rvFinding("m2", report.SeverityMinor), rvFinding("m1", report.SeverityMinor)))
	h.pass()
	h.wantIn(stateMainFinalEscalated)
}

// TestWaveClosesOneOpensAnother (R7): a wave that closes one finding while
// the re-review opens another changed the open set, so the next wave runs
// with the new set.
func TestWaveClosesOneOpensAnother(t *testing.T) {
	h := minorsWave(t, "m1", "m2")
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.in.Stale[FinalReviewStep] = false
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 13, 2), reviewRep(model.StatusPassMinor,
		rvFinding("m1", report.SeverityMinor), rvFinding("m3", report.SeverityMinor)))
	if got, want := findingStates(h.in.Run), map[string]string{
		"final/review/m1": state.FindingOpen, "final/review/m2": state.FindingFixed, "final/review/m3": state.FindingOpen,
	}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if w := h.in.Run.Waves; len(w) != 2 || !slices.Equal(w[1].Inputs, []string{"final/review/m1", "final/review/m3"}) {
		t.Errorf("waves = %+v", w)
	}
	h.action(FinalFixStep("2"))
}

// TestFindingKeyUpgradedMidWave (review F-5): a run upgraded during wave 1
// holds the bare f1 in the ledger and the wave's inputs. The re-review's
// echo of f1 keeps that entry open, so the wave stalls on it instead of
// marking it fixed and opening a new key.
func TestFindingKeyUpgradedMidWave(t *testing.T) {
	h := failingFinal(t, rvFinding("f1", report.SeverityImportant))
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.fixDoneAt(1, 12, model.StatusDone)
	// As stored before step keys: bare ids in the ledger and the wave.
	h.in.Run.Findings[0].ID = "f1"
	h.in.Run.Waves[0].Inputs, h.in.Run.Waves[0].Severe = []string{"f1"}, []string{"f1"}
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail, rvFinding("f1", report.SeverityImportant)))
	if got, want := findingStates(h.in.Run), map[string]string{"f1": state.FindingOpen}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	if s, got := h.stalled(); !s || !slices.Equal(got, []string{"f1"}) {
		t.Errorf("stalled = %v %v, want true [f1]", s, got)
	}
}
