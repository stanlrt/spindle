package graph

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// finishTestSpec is a run chart composed from the real regions of 4.1-4.6:
// the main region, main.final, the escalation, gates and finishing states,
// the plan regions and the liveness region, with what the run chart builder
// adds (S17.1): emitted and plan-adopted ignored outside main.
func finishTestSpec() chart.Spec[*runCtx] {
	var s chart.Spec[*runCtx]
	s.AddState(chart.State[*runCtx]{ID: runRoot, Kind: chart.Parallel, Activity: runActivity})
	mainRegion(&s)
	finalRegion(&s)
	finishRegion(&s)
	planRegions(&s)
	for _, r := range []string{statePlan, statePlanfile, statePlancommit} {
		s.Ignore(r, EvEmitted, EvPlanAdopted)
	}
	livenessRegion(&s)
	s.Events = slices.Clone(runEvents)
	return s
}

var finishTestMachine = func() *chart.Machine[*runCtx] {
	m, err := chart.New(finishTestSpec())
	if err != nil {
		panic(err)
	}
	return m
}()

// finishHarness drives the finish test chart through passes in the 4.7
// order: settle, fact events, settle, activities, emitted.
type finishHarness struct {
	t     *testing.T
	in    Input
	cfg   []string
	chart *state.ChartState
	c     *runCtx
}

// newFinishHarness starts the chart with main in st, the plan approved and
// every done record already seen.
func newFinishHarness(t *testing.T, in Input, st string) *finishHarness {
	t.Helper()
	isolate(t)
	findingsOn(t)
	h := &finishHarness{t: t, in: in, chart: &state.ChartState{Seen: state.ChartSeen{Done: map[string]time.Time{}}}}
	h.reset()
	h.cfg = finishTestMachine.Initial(h.c)
	h.set(stateMain, st)
	h.set(statePlan, statePlanApproved)
	h.seeAll()
	return h
}

// seeAll marks every done record seen, so no step-done fires for it.
func (h *finishHarness) seeAll() {
	for id, r := range h.in.Run.Steps {
		if r.State == state.StepDone {
			h.chart.Seen.Done[id] = r.Ended
		}
	}
}

func (h *finishHarness) reset() {
	h.c = &runCtx{walker: &walker{in: h.in, seen: map[string]bool{}, files: allFiles(h.in.Plan),
		quick: h.in.Run.Mode == "quick"}, chart: h.chart}
}

func (h *finishHarness) set(region, st string) {
	cfg := slices.DeleteFunc(slices.Clone(h.cfg), func(s string) bool { return strings.HasPrefix(s, region+".") })
	h.cfg = append(cfg, st)
	slices.Sort(h.cfg)
	h.chart.Config = h.cfg
}

func (h *finishHarness) step(ev RunEvent) {
	h.t.Helper()
	h.c.ev = ev
	h.chart.Config = h.cfg
	next, _, err := finishTestMachine.Step(h.cfg, ev.Name, h.c)
	if err != nil {
		h.t.Fatalf("step %s: %v", ev.Name, err)
	}
	h.cfg = next
	h.chart.Config = next
}

func (h *finishHarness) pass() {
	h.t.Helper()
	h.reset()
	h.step(RunEvent{})
	evs, next := FactEvents(h.in, h.chart.Seen)
	h.chart.Seen = next
	for _, ev := range evs {
		h.step(ev)
	}
	h.step(RunEvent{})
	if err := finishTestMachine.Activities(h.cfg, h.c); err != nil {
		h.t.Fatal(err)
	}
	h.step(RunEvent{Name: EvEmitted})
}

func (h *finishHarness) wantIn(st string) {
	h.t.Helper()
	if !chart.In(h.cfg, st) {
		h.t.Fatalf("not in %s; config %v; ready %v; waiting %v", st, h.cfg, ids(h.c.ready), h.c.waiting)
	}
}

func (h *finishHarness) action(id string) Action {
	h.t.Helper()
	for _, a := range h.c.ready {
		if a.Step.ID == id {
			return a
		}
	}
	h.t.Fatalf("step %s not ready; ready = %v waiting = %v", id, ids(h.c.ready), h.c.waiting)
	return Action{}
}

func (h *finishHarness) apply(r *state.StepRecord, rep *report.Report) {
	h.in.Run.Steps[r.ID] = r
	Apply(h.in.Run, r, rep, h.in.Cfg, nil)
}

func (h *finishHarness) effects(kind RunEffectKind) []RunEffect {
	var out []RunEffect
	for _, e := range h.c.effects {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// ledgerTexts returns the texts of the ledger effects of kind.
func (h *finishHarness) ledgerTexts(kind string) []string {
	var out []string
	for _, e := range h.effects(RunEffectLedger) {
		if e.Event.Kind == kind {
			out = append(out, e.Event.Text)
		}
	}
	return out
}

// answer applies the answered human/fix-waves record at minute min with the
// offered actions, the chosen action and the accept flag.
func (h *finishHarness) answer(min int, actions []string, action string, accept bool) {
	r := rec(HumanFixWavesStep, model.StatusAnswered, min)
	r.Actions, r.Action, r.Accept = actions, action, accept
	h.apply(r, nil)
}

// ceilingInput is a final-stage run at the wave ceiling (3): wave 3 ended
// done at minute 10 and was committed only when committed is set; final
// review failed at minute 11 with an important f1 and a minor, final
// refactor passed.
func ceilingInput(t *testing.T, committed bool) *finishHarness {
	in := finalInput()
	in.Run.FixWaves = 3
	put(&in, rec(FinalFixStep("3"), model.StatusDone, 10))
	if committed {
		put(&in, rec(FinalCommitStep("3"), model.StatusDone, 10))
	}
	in.Run.Waves = []state.Wave{{N: 3}}
	h := newFinishHarness(t, in, stateMainFinalReviewing)
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail,
		rvFinding("f1", report.SeverityImportant), rvFinding("m1", report.SeverityMinor)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.seeAll()
	return h
}

// gatesInput is a final-stage run whose reviews passed at minute 11, with
// lint at status lint and unit passed at minute 15, and main in gates.
func gatesInput(t *testing.T, waves int, lint model.Status) *finishHarness {
	in := finalInput()
	in.Run.FixWaves = waves
	if waves > 0 {
		n := fmt.Sprint(waves)
		put(&in, rec(FinalFixStep(n), model.StatusDone, 10), rec(FinalCommitStep(n), model.StatusDone, 10))
		in.Run.Waves = []state.Wave{{N: waves}}
	}
	put(&in, rec(FinalReviewStep, model.StatusPass, 11), rec(FinalRefactorStep, model.StatusPass, 11),
		rec(GateStep("lint"), lint, 15), rec(GateStep("unit"), model.StatusPass, 15))
	in.ScopeTrees = map[string]string{GateStep("lint"): "t1", GateStep("unit"): "u1"}
	in.Head = "head-1"
	return newFinishHarness(t, in, stateMainGates)
}

func TestFinishRegionValid(t *testing.T) {
	if errs := chart.Validate(finishTestSpec()); len(errs) > 0 {
		t.Fatalf("Validate: %v", errors.Join(errs...))
	}
}

func TestEscalationWritesQuestion(t *testing.T) {
	t.Run("ceiling", func(t *testing.T) {
		h := ceilingInput(t, false)
		h.pass()
		h.wantIn(stateMainFinalEscalated)
		q := h.effects(RunEffectWriteQuestion)
		if len(q) != 1 || q[0].Step != HumanFixWavesStep || !slices.Equal(q[0].Question, []string{ActionWave, ActionStop}) {
			t.Fatalf("question effects = %+v", q)
		}
		if q[0].Unchanged {
			t.Errorf("ceiling question marked Unchanged")
		}
		a := h.action(HumanFixWavesStep)
		if !slices.Equal(a.Step.Actions, []string{ActionWave, ActionStop}) {
			t.Errorf("actions = %v", a.Step.Actions)
		}
		if want := "wave ceiling 3 reached; every wave converged"; a.Step.Reason != want {
			t.Errorf("reason = %q, want %q", a.Step.Reason, want)
		}
		// The next pass asks again without writing the question again.
		h.pass()
		h.wantIn(stateMainFinalEscalated)
		if q := h.effects(RunEffectWriteQuestion); len(q) != 0 {
			t.Errorf("question written again: %+v", q)
		}
	})
	t.Run("stalled", func(t *testing.T) {
		h := failingFinalFinish(t, rvFinding("f1", report.SeverityImportant))
		h.pass()
		h.wantIn(stateMainFinalFixing)
		a := h.action(FinalFixStep("1"))
		r := rec(FinalFixStep("1"), model.StatusDone, 12)
		r.Inputs = a.Inputs
		h.apply(r, nil)
		h.pass()
		h.wantIn(stateMainFinalReviewing)
		h.apply(reviewRec(FinalReviewStep, model.StatusFail, 13, 2), reviewRep(model.StatusFail, rvFinding("f1", report.SeverityImportant)))
		h.pass()
		h.wantIn(stateMainFinalEscalated)
		if a := h.action(HumanFixWavesStep); a.Step.Reason != "final/fix-1 stalled; still failing: final/review/f1" {
			t.Errorf("reason = %q", a.Step.Reason)
		}
	})
	t.Run("not done", func(t *testing.T) {
		h := failingFinalFinish(t, rvFinding("f1", report.SeverityImportant))
		h.pass()
		a := h.action(FinalFixStep("1"))
		r := rec(FinalFixStep("1"), model.StatusBlockedReasoning, 12)
		r.Inputs = a.Inputs
		h.apply(r, nil)
		h.pass()
		h.wantIn(stateMainFinalEscalated)
		if a := h.action(HumanFixWavesStep); a.Step.Reason != "final/fix-1 ended blocked-reasoning" {
			t.Errorf("reason = %q", a.Step.Reason)
		}
	})
}

// failingFinalFinish starts in final.reviewing with final/review failed with
// fs at minute 11 and final/refactor passed.
func failingFinalFinish(t *testing.T, fs ...report.Finding) *finishHarness {
	h := newFinishHarness(t, finalInput(), stateMainFinalReviewing)
	h.apply(reviewRec(FinalReviewStep, model.StatusFail, 11, 1), reviewRep(model.StatusFail, fs...))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.seeAll()
	return h
}

func TestEscalationGateCauseOffersAbandon(t *testing.T) {
	h := gatesInput(t, 3, model.StatusFail)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	q := h.effects(RunEffectWriteQuestion)
	if len(q) != 1 || !slices.Equal(q[0].Question, []string{ActionWave, ActionAbandon}) {
		t.Fatalf("question effects = %+v", q)
	}
	a := h.action(HumanFixWavesStep)
	if !slices.Equal(a.Step.Actions, []string{ActionWave, ActionAbandon}) || a.Step.Reason != "wave ceiling 3 reached" {
		t.Errorf("actions %v reason %q", a.Step.Actions, a.Step.Reason)
	}
}

func TestEscalationWaveAction(t *testing.T) {
	h := ceilingInput(t, false)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.answer(20, FixWavesActions(false), ActionWave, false)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.action(FinalFixStep("4"))
	n := 0
	for _, w := range h.in.Run.Waves {
		if w.N == 4 {
			n++
		}
	}
	if n != 1 {
		t.Errorf("waves = %+v, want one entry for wave 4", h.in.Run.Waves)
	}
}

func TestEscalationStopAccepts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool
		want      string
	}{{"pending waves commit first", false, stateMainFinalCommitting}, {"nothing to commit", true, stateMainGates}} {
		t.Run(tc.name, func(t *testing.T) {
			h := ceilingInput(t, tc.committed)
			h.pass()
			h.wantIn(stateMainFinalEscalated)
			h.answer(20, FixWavesActions(false), ActionStop, true)
			h.pass()
			h.wantIn(tc.want)
			for id, st := range findingStates(h.in.Run) {
				if st != state.FindingAccepted {
					t.Errorf("finding %s is %s, want accepted", id, st)
				}
			}
			if got := h.ledgerTexts(state.KindAccepted); len(got) != 2 {
				t.Errorf("accepted ledger = %v, want two lines", got)
			}
			if len(h.in.Run.MinorFindings) != 0 {
				t.Errorf("minors = %v", h.in.Run.MinorFindings)
			}
		})
	}
}

func TestEscalationAcceptWithoutActionIsStop(t *testing.T) {
	h := ceilingInput(t, false)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.answer(20, FixWavesActions(false), "", true)
	h.pass()
	h.wantIn(stateMainFinalCommitting)
	if got := h.ledgerTexts(state.KindAccepted); len(got) != 2 {
		t.Errorf("accepted ledger = %v, want two lines", got)
	}
}

// A gate-cause question offers wave and abandon only (D17): an accept, or a
// stop action, is not an answer it offered, so no row accepts the open
// findings and the run stays escalated.
func TestEscalationGateCauseRefusesStop(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		accept bool
	}{{"accept", "", true}, {"stop action", ActionStop, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := gatesInput(t, 3, model.StatusFail)
			h.pass()
			h.wantIn(stateMainFinalEscalated)
			h.answer(20, FixWavesActions(true), tc.action, tc.accept)
			h.pass()
			h.wantIn(stateMainFinalEscalated)
			if got := h.ledgerTexts(state.KindAccepted); len(got) != 0 {
				t.Errorf("accepted ledger = %v, want none", got)
			}
			for id, st := range findingStates(h.in.Run) {
				if st == state.FindingAccepted {
					t.Errorf("finding %s accepted on a question that did not offer stop", id)
				}
			}
			h.action(HumanFixWavesStep)
		})
	}
}

func TestEscalationOldRecordEmptyIsWave(t *testing.T) {
	h := ceilingInput(t, false)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.answer(20, nil, "", false)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	h.action(FinalFixStep("4"))

	// A record that offered actions but carries neither field chooses
	// nothing: the run stays escalated and asks again.
	h = ceilingInput(t, false)
	h.pass()
	h.answer(20, FixWavesActions(false), "", false)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.action(HumanFixWavesStep)
}

func TestGatesRegionCeiling(t *testing.T) {
	for _, tc := range []struct {
		waves int
		want  string
	}{{3, stateMainFinalEscalated}, {2, stateMainFinalFixing}} {
		t.Run(fmt.Sprint(tc.waves), func(t *testing.T) {
			h := gatesInput(t, tc.waves, model.StatusFail)
			h.pass()
			h.wantIn(tc.want)
			if tc.want == stateMainFinalFixing {
				w := h.in.Run.Waves
				if last := w[len(w)-1]; last.N != tc.waves+1 || !slices.Equal(last.Inputs, []string{"gate/lint@t1"}) {
					t.Errorf("waves = %+v", w)
				}
			}
		})
	}

	// A pending gate holds every gate row: no wave while lint reruns.
	h := gatesInput(t, 0, model.StatusFail)
	h.in.Stale[GateStep("unit")] = true
	h.pass()
	h.wantIn(stateMainGates)
	if got := ids(h.c.ready); !slices.Equal(got, []string{GateStep("unit")}) {
		t.Errorf("ready = %v, want [gate/unit]", got)
	}
}

func TestGatesRegionStaleReviewGoesBack(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if a := h.action(FinalReviewStep); a.Base != "" {
		t.Errorf("Base = %q before the gates passed", a.Base)
	}
}

func TestFinishRegionPostGateBase(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.pass()
	h.wantIn(stateMainFinishingReady)
	if h.chart.GatesHead != "head-1" {
		t.Fatalf("GatesHead = %q", h.chart.GatesHead)
	}
	if a := h.action(StepFinish); !slices.Equal(a.Step.Statuses, []model.Status{model.StatusMerged, model.StatusAbandoned}) {
		t.Errorf("finish statuses = %v", a.Step.Statuses)
	}
	want := []string{"exit " + stateMainGates, "enter " + stateMainFinishing}
	if got := h.ledgerTexts(state.KindPhase); !slices.Equal(got, want) {
		t.Errorf("phase ledger = %v, want %v", got, want)
	}

	h.in.Head = "head-2"
	h.in.Stale[FinalReviewStep] = true
	h.pass()
	h.wantIn(stateMainFinalReviewing)
	if a := h.action(FinalReviewStep); a.Base != "head-1" {
		t.Errorf("Base = %q, want head-1", a.Base)
	}
}

func TestFinishRegionStaleGateGoesBack(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.pass()
	h.wantIn(stateMainFinishingReady)
	h.in.Stale[GateStep("lint")] = true
	h.pass()
	h.wantIn(stateMainGates)
	if got := ids(h.c.ready); !slices.Equal(got, []string{GateStep("lint")}) {
		t.Errorf("ready = %v, want [gate/lint]", got)
	}
}

// A plan review that a late edit opened holds finish: its emission, its run,
// and no longer than that.
func TestFinishRegionWaitsForAnOpenPlanReview(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.set(statePlan, statePlanAgent)
	delete(h.in.Run.Steps, PlanReviewStep)
	h.pass()
	h.wantIn(stateMainFinishingReady)
	if got := ids(h.c.ready); !slices.Equal(got, []string{PlanReviewStep}) {
		t.Fatalf("ready = %v, want [plan-review]", got)
	}
	h.in.Run.Steps[PlanReviewStep] = running(PlanReviewStep, model.StepKindAgent)
	h.in.Run.Steps[PlanReviewStep].Deadline = h.in.Now.Add(time.Minute)
	h.pass()
	if got := ids(h.c.ready); len(got) > 0 || !slices.Contains(h.c.waiting, "plan-review: running") {
		t.Fatalf("while the review runs: ready = %v, waiting = %v", got, h.c.waiting)
	}
	h.in.Run.Steps[PlanReviewStep] = rec(PlanReviewStep, model.StatusPass, 40)
	h.pass()
	if got := ids(h.c.ready); !slices.Equal(got, []string{StepFinish}) {
		t.Fatalf("after the review: ready = %v, want [finish]", got)
	}
}

// With deadlines.agent_minutes = 0 a plan review that holds finish has no
// deadline. It is chased once it ran 30 minutes, so finish has a way out.
func TestFinishRegionChasesAReviewWithoutDeadline(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.in.Cfg.Deadlines.AgentMinutes = 0
	h.set(statePlan, statePlanAgent)
	r := running(PlanReviewStep, model.StepKindAgent)
	h.in.Run.Steps[PlanReviewStep] = r
	r.Started = h.in.Now.Add(-30 * time.Minute)
	h.pass()
	h.wantIn(stateMainFinishingReady)
	if got := ids(h.c.ready); len(got) > 0 {
		t.Fatalf("after 30 minutes: ready = %v, want a wait", got)
	}
	r.Started = r.Started.Add(-time.Second)
	h.pass()
	if got := ids(h.c.ready); !slices.Equal(got, []string{ChaseStep(PlanReviewStep)}) {
		t.Fatalf("later: ready = %v, want the chase of the review", got)
	}
}

func TestFinishRegionDirtyClears(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("liveness stuck=%v", stuck), func(t *testing.T) {
			h := gatesInput(t, 0, model.StatusPass)
			h.in.DirtyPaths = []string{"x.go"}
			if stuck {
				h.set(stateLiveness, stateLivenessStuck)
			}
			h.pass()
			h.wantIn(stateMainFinishingDirty)
			if a := h.action(HumanStuckStep); a.Step.Reason != "every check is green but the tree has uncommitted paths: x.go" {
				t.Errorf("reason = %q", a.Step.Reason)
			}
			r := running(HumanStuckStep, model.StepKindHuman)
			put(&h.in, r)
			h.pass()
			h.wantIn(stateMainFinishingDirty)

			h.in.DirtyPaths = nil
			h.pass()
			h.wantIn(stateMainFinishingReady)
			h.wantIn(stateLivenessOK)
			arch := h.effects(RunEffectArchiveStep)
			if len(arch) != 1 || arch[0].Step != HumanStuckStep {
				t.Errorf("archive effects = %+v, want one of human/stuck", arch)
			}
			if got := h.ledgerTexts(state.KindNote); !slices.Equal(got, []string{stuckClearedText}) {
				t.Errorf("notes = %v, want one %q", got, stuckClearedText)
			}
			h.action(StepFinish)
		})
	}
}

func TestFinishRegionAbandonOnly(t *testing.T) {
	h := gatesInput(t, 3, model.StatusFail)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	h.answer(20, FixWavesActions(true), ActionAbandon, false)
	h.pass()
	h.wantIn(stateMainFinishingAbandon)
	if got := h.ledgerTexts(state.KindNote); !slices.Contains(got, abandonChosenText) {
		t.Errorf("notes = %v, want %q", got, abandonChosenText)
	}
	if a := h.action(StepFinish); !slices.Equal(a.Step.Statuses, []model.Status{model.StatusAbandoned}) {
		t.Errorf("finish statuses = %v", a.Step.Statuses)
	}
	if h.chart.GatesHead != "" {
		t.Errorf("GatesHead = %q on the abandon path", h.chart.GatesHead)
	}

	// The abandon path never re-reviews or reruns a gate.
	h.in.Stale[FinalReviewStep] = true
	h.in.Stale[GateStep("unit")] = true
	h.pass()
	h.wantIn(stateMainFinishingAbandon)
	if got := ids(h.c.ready); !slices.Equal(got, []string{StepFinish}) {
		t.Errorf("ready = %v, want [finish]", got)
	}

	put(&h.in, rec(StepFinish, model.StatusAbandoned, 30))
	h.pass()
	h.wantIn(stateMainFinished)
	if got := h.ledgerTexts(state.KindPhase); !slices.Contains(got, "enter "+stateMainFinished) {
		t.Errorf("phase ledger = %v", got)
	}
}

func TestFinishRegionNewLeafBackToExecuting(t *testing.T) {
	h := gatesInput(t, 0, model.StatusPass)
	h.pass()
	h.wantIn(stateMainFinishingReady)
	h.in.Run.PlanHash = "h1"
	h.in.PlanFacts = PlanFacts{LiveHash: "h2", Live: mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))}
	h.pass()
	h.wantIn(stateMainExecuting)
	if !chart.In(h.cfg, stateLivenessOK) {
		t.Errorf("liveness left ok in the adoption pass: config %v", h.cfg)
	}
	if h.chart.GatesHead != "" {
		t.Errorf("GatesHead = %q after going back to executing", h.chart.GatesHead)
	}

	// An adoption with no uncommitted leaf keeps the state.
	h = gatesInput(t, 0, model.StatusPass)
	h.pass()
	h.reset()
	h.c.effects = []RunEffect{{Kind: RunEffectAdoptPlan, Hash: "h2"}}
	h.in.PlanFacts = PlanFacts{LiveHash: "h2", Live: mkPlan(leaf("1", "a.go"))}
	h.c.in = h.in
	if fsgUncommitted.Fn(h.c) {
		t.Errorf("uncommitted leaf found in a plan whose leaves are committed")
	}
	h.in.PlanFacts.Live = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
	h.c.in = h.in
	if !fsgUncommitted.Fn(h.c) {
		t.Errorf("new leaf 2 not found")
	}
}

// The re-review of a fix wave that runs after the gates passed carries the
// commit the gates passed on as its base: GatesHead survives final.fixing
// (F44).
func TestFinalReviewBaseAfterFixWave(t *testing.T) {
	h := newFinishHarness(t, finalInput(), stateMainFinalReviewing)
	h.chart.GatesHead = "head-1"
	h.reset()
	fnaActReviewing.Fn(h.c)
	if a := h.action(FinalReviewStep); a.Base != "head-1" {
		t.Errorf("Base = %q, want head-1", a.Base)
	}
}

// unchangedWaveDone ends a minors-only wave 1 that edits nothing (R7): the
// reviews stay current, and both minors are open in the ledger only.
func unchangedWaveDone(t *testing.T) *finishHarness {
	t.Helper()
	h := newFinishHarness(t, finalInput(), stateMainFinalReviewing)
	h.apply(reviewRec(FinalReviewStep, model.StatusPassMinor, 11, 1), reviewRep(model.StatusPassMinor,
		rvFinding("m1", report.SeverityMinor), rvFinding("m2", report.SeverityMinor)))
	h.apply(reviewRec(FinalRefactorStep, model.StatusPass, 11, 1), reviewRep(model.StatusPass))
	h.seeAll()
	h.pass()
	h.wantIn(stateMainFinalFixing)
	a := h.action(FinalFixStep("1"))
	r := rec(FinalFixStep("1"), model.StatusDone, 12)
	r.Inputs = a.Inputs
	h.apply(r, nil)
	return h
}

// unchangedEscalated runs unchangedWaveDone and the pass that escalates.
func unchangedEscalated(t *testing.T) *finishHarness {
	t.Helper()
	h := unchangedWaveDone(t)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	if a := h.action(HumanFixWavesStep); !strings.Contains(a.Step.Reason, "final/fix-1 changed no open finding") {
		t.Errorf("human/fix-waves reason = %q", a.Step.Reason)
	}
	return h
}

// TestEscalationUnchangedWaveAnswer (R7): a wave answer after an unchanged
// wave runs wave 2 with the open minors' report, read from the ledger.
func TestEscalationUnchangedWaveAnswer(t *testing.T) {
	h := unchangedEscalated(t)
	h.answer(20, FixWavesActions(false), ActionWave, false)
	h.pass()
	h.wantIn(stateMainFinalFixing)
	if a := h.action(FinalFixStep("2")); !slices.Equal(a.Inputs, []string{"/r/final_review-a1.md"}) {
		t.Errorf("wave 2 inputs = %v", a.Inputs)
	}
	if w := h.in.Run.Waves; len(w) != 2 || !slices.Equal(w[1].Inputs, []string{"final/review/m1", "final/review/m2"}) {
		t.Errorf("waves = %+v", w)
	}
}

// TestEscalationUnchangedAccept (R8): accept after an unchanged wave marks
// every open finding accepted, one ledger line each.
func TestEscalationUnchangedAccept(t *testing.T) {
	h := unchangedEscalated(t)
	h.answer(20, FixWavesActions(false), ActionStop, true)
	h.pass()
	if chart.In(h.cfg, stateMainFinalEscalated) || chart.In(h.cfg, stateMainFinalFixing) {
		t.Fatalf("config after accept = %v", h.cfg)
	}
	for id, st := range findingStates(h.in.Run) {
		if st != state.FindingAccepted {
			t.Errorf("finding %s is %s, want accepted", id, st)
		}
	}
	if got := h.ledgerTexts(state.KindAccepted); len(got) != 2 {
		t.Errorf("accepted ledger = %v, want two lines", got)
	}
}

// TestAcceptNoOpenFindings (R8): accept with no open finding changes no
// entry and writes no ledger line.
func TestAcceptNoOpenFindings(t *testing.T) {
	in := finalInput()
	in.Run.Findings = []state.Finding{{ID: "final/review/F-1", Severity: "minor", Report: "/r.md", State: state.FindingFixed}}
	h := newFinishHarness(t, in, stateMainFinalEscalated)
	h.reset()
	esaAccept.Fn(h.c)
	if h.in.Run.Findings[0].State != state.FindingFixed || len(h.ledgerTexts(state.KindAccepted)) != 0 {
		t.Errorf("findings %+v ledger %v", h.in.Run.Findings, h.ledgerTexts(state.KindAccepted))
	}
}

// TestEscalationUnchangedQuestionEffect (R7): the question effect of an
// unchanged wave carries Unchanged, so the question text can say so.
func TestEscalationUnchangedQuestionEffect(t *testing.T) {
	h := unchangedWaveDone(t)
	h.pass()
	h.wantIn(stateMainFinalEscalated)
	q := h.effects(RunEffectWriteQuestion)
	if len(q) != 1 || !q[0].Unchanged {
		t.Fatalf("question effects = %+v", q)
	}
}
