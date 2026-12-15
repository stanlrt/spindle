package graph

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// The stub main states of the test chart.
const (
	stubMain     = "main"
	stubPlanning = "main.planning"
)

// planTestSpec is a run chart with a stub main (planning.checking,
// planning.reviewing, finished) and the plan regions. The stub's rows never
// fire: tests set the main state in the configuration directly.
func planTestSpec() chart.Spec[*runCtx] {
	var s chart.Spec[*runCtx]
	never := runGuard{Name: "stub: never", Fn: func(*runCtx) bool { return false }}
	s.AddState(chart.State[*runCtx]{ID: runRoot, Kind: chart.Parallel})
	s.AddState(chart.State[*runCtx]{ID: stubMain, Parent: runRoot, Kind: chart.Compound, Initial: stubPlanning})
	s.AddState(chart.State[*runCtx]{ID: stubPlanning, Parent: stubMain, Kind: chart.Compound, Initial: stateMainPlanningChecking})
	s.AddState(chart.State[*runCtx]{ID: stateMainPlanningChecking, Parent: stubPlanning, Kind: chart.Atomic})
	s.AddState(chart.State[*runCtx]{ID: stateMainPlanningReviewing, Parent: stubPlanning, Kind: chart.Atomic})
	s.AddState(chart.State[*runCtx]{ID: stateMainFinished, Parent: stubMain, Kind: chart.Final})
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainPlanningChecking, Target: stateMainPlanningReviewing, Guard: never})
	s.AddTransition(chart.Transition[*runCtx]{Source: stateMainPlanningReviewing, Target: stateMainFinished, Guard: never})
	s.Events = slices.Clone(runEvents)
	s.Ignore(stubMain, runEvents...)
	planRegions(&s)
	// What the run chart builder adds (S17.1): emitted and plan-adopted are
	// ignored outside main.
	for _, r := range []string{statePlan, statePlanfile, statePlancommit} {
		s.Ignore(r, EvEmitted, EvPlanAdopted)
	}
	return s
}

var planTestMachine = func() *chart.Machine[*runCtx] {
	m, err := chart.New(planTestSpec())
	if err != nil {
		panic(err)
	}
	return m
}()

// planHarness drives the test chart through passes in the S17.3 order.
type planHarness struct {
	t     *testing.T
	in    Input
	cfg   []string
	chart *state.ChartState
	c     *runCtx
	// all collects the effects of every pass.
	all []RunEffect
}

// newHarness starts the chart from Initial with main at mainState and every
// done record already seen.
func newHarness(t *testing.T, in Input, mainState string) *planHarness {
	t.Helper()
	h := &planHarness{t: t, in: in, chart: &state.ChartState{}}
	h.reset()
	h.cfg = planTestMachine.Initial(h.c)
	h.setMain(mainState)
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

func (h *planHarness) reset() {
	h.c = &runCtx{walker: &walker{in: h.in, seen: map[string]bool{}, files: allFiles(h.in.Plan),
		quick: h.in.Run.Mode == "quick"}, chart: h.chart}
}

// setMain replaces the main leaf of the configuration.
func (h *planHarness) setMain(st string) {
	cfg := slices.DeleteFunc(slices.Clone(h.cfg), func(s string) bool { return strings.HasPrefix(s, stubMain+".") })
	h.cfg = append(cfg, st)
	slices.Sort(h.cfg)
}

// set puts the plan region (or another region's leaf) in st, replacing the
// region's current leaf.
func (h *planHarness) set(region, st string) {
	cfg := slices.DeleteFunc(slices.Clone(h.cfg), func(s string) bool { return strings.HasPrefix(s, region+".") })
	h.cfg = append(cfg, st)
	slices.Sort(h.cfg)
}

func (h *planHarness) step(ev RunEvent) {
	h.t.Helper()
	h.c.ev = ev
	h.chart.Config = h.cfg
	next, _, err := planTestMachine.Step(h.cfg, ev.Name, h.c)
	if err != nil {
		h.t.Fatalf("step %s: %v", ev.Name, err)
	}
	h.cfg = next
	h.chart.Config = next
}

// pass runs one chart pass: settle, the fact events, settle, activities. It
// returns the fact events.
func (h *planHarness) pass() []RunEvent {
	h.t.Helper()
	h.reset()
	h.step(RunEvent{})
	evs, next := FactEvents(h.in, h.chart.Seen)
	h.chart.Seen = next
	for _, ev := range evs {
		h.step(ev)
	}
	h.step(RunEvent{})
	if err := planTestMachine.Activities(h.cfg, h.c); err != nil {
		h.t.Fatal(err)
	}
	h.all = append(h.all, h.c.effects...)
	return evs
}

// engine performs the pass's effects on the in-memory run as the engine
// would: adopt sets the hash and the plan; archive and remove drop the
// record.
func (h *planHarness) engine() {
	for _, e := range h.c.effects {
		switch e.Kind {
		case RunEffectAdoptPlan:
			h.in.Run.PlanHash = e.Hash
			if e.Hash == h.in.PlanFacts.LiveHash && h.in.PlanFacts.Live != nil {
				h.in.Plan = h.in.PlanFacts.Live
			}
		case RunEffectArchiveStep:
			delete(h.in.Run.Steps, e.Step)
		case RunEffectWriteQuestion, RunEffectRetryPlanCommit, RunEffectLedger:
		}
	}
}

func (h *planHarness) wantIn(states ...string) {
	h.t.Helper()
	for _, st := range states {
		if !chart.In(h.cfg, st) {
			h.t.Errorf("not in %s; config %v", st, h.cfg)
		}
	}
}

func (h *planHarness) readyIDs() []string { return ids(h.c.ready) }

// effectsOf returns the pass's effects of kind.
func (h *planHarness) effectsOf(kind RunEffectKind) []RunEffect {
	var out []RunEffect
	for _, e := range h.c.effects {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (h *planHarness) ledgerTexts() []string {
	var out []string
	for _, e := range h.effectsOf(RunEffectLedger) {
		out = append(out, e.Event.Kind+": "+e.Event.Text)
	}
	return out
}

func (h *planHarness) raisedNames() []string {
	var out []string
	for _, e := range h.c.raised {
		out = append(out, e.Name+" "+string(e.Kind))
	}
	return out
}

// planInput is a plan-mode run past size check with leaves 1 (a/x.go) and 2
// (b/y.go), adopted hash h1, and the tests and schema traits configured.
func planInput() Input {
	in := factInput(planBase())
	in.Cfg.Classes = map[string][]string{"tests": {"**/*_test.go"}, "schema": {"**/*.sql"}}
	in.Stale = map[string]bool{}
	in.JobAlive = map[string]bool{}
	in.JobState = map[string]string{}
	in.InfraExits = map[string]int{}
	put(&in, rec("size-check", model.StatusDone, 0))
	return in
}

func planBase() *plan.Plan { return mkPlan(leaf("1", "a/x.go"), leaf("2", "b/y.go")) }

// liveWith sets a known, valid live plan with hash h2 built from the base
// plan by edit.
func liveWith(in *Input, edit func(p *plan.Plan)) {
	live := planBase()
	edit(live)
	in.PlanFacts = PlanFacts{LiveHash: "h2", Live: live}
}

func bookkeeping(p *plan.Plan) { p.Tasks["1"].Produces = []string{"graph.X"} }
func structural(p *plan.Plan) {
	t := leaf("3", "c/z.go")
	p.Tasks[t.ID] = t
	p.Order = append(p.Order, t.ID)
}

// prose changes leaf 2's body text only. BlockLine past the section keeps
// the text in the task prose.
func prose(p *plan.Plan) {
	t := p.Tasks["2"]
	t.Section, t.BlockLine = "Do two, now with more words.", 5
}

// approvedAt starts a harness in plan.approved after episode 1 with main at
// planning.reviewing and [review] plan set to mode.
func approvedAt(t *testing.T, in Input, mode string) *planHarness {
	in.Cfg.Review.Plan = mode
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	return h
}

// reviewingAt starts a harness in plan.reviewing.agent with the episode and
// round given and main at planning.reviewing.
func reviewingAt(t *testing.T, in Input, episode, round int) *planHarness {
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review = state.ReviewEpisode{Episode: episode, Round: round}
	h.set(statePlan, statePlanAgent)
	return h
}

func TestPlanRegionsValid(t *testing.T) {
	if errs := chart.Validate(planTestSpec()); len(errs) > 0 {
		t.Fatalf("Validate: %v", errors.Join(errs...))
	}
}

func TestPlanRegionPassApproves(t *testing.T) {
	in := planInput()
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.pass()
	h.wantIn(statePlanAgent, statePlanfileValid, statePlancommitOK)
	if h.chart.Review.Episode != 1 || h.chart.Review.Round != 0 {
		t.Errorf("review = %+v, want episode 1 round 0", h.chart.Review)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
		t.Errorf("ready = %v, want plan-review", got)
	}
	// While planning.checking is active, no plan-review is emitted.
	h.setMain(stateMainPlanningChecking)
	h.pass()
	if got := h.readyIDs(); len(got) != 0 {
		t.Errorf("ready during checking = %v", got)
	}
	h.setMain(stateMainPlanningReviewing)
	put(&h.in, rec(PlanReviewStep, model.StatusPass, 5))
	h.pass()
	h.wantIn(statePlanApproved)
	if len(h.c.effects) != 0 {
		t.Errorf("effects = %+v", h.c.effects)
	}
}

func TestPlanRegionFixedReReviewsOnce(t *testing.T) {
	in := planInput()
	liveWith(&in, structural)
	put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
	h := reviewingAt(t, in, 1, 0)
	delete(h.chart.Seen.Done, PlanReviewStep)
	h.pass()
	h.wantIn(statePlanAgent)
	// The self-transition does not run reviewing's entry: the episode stays
	// and the round survives.
	if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 1}) {
		t.Errorf("review = %+v, want episode 1 round 1", h.chart.Review)
	}
	adopts := h.effectsOf(RunEffectAdoptPlan)
	if len(adopts) != 1 || adopts[0].Hash != "h2" || adopts[0].Step != PlanReviewStep {
		t.Errorf("adopts = %+v", adopts)
	}
	if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted structural"}) {
		t.Errorf("raised = %v", got)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
		t.Errorf("ready = %v, want the re-review", got)
	}
	if got := h.effectsOf(RunEffectArchiveStep); len(got) != 0 {
		t.Errorf("archive effects = %+v, want none (no new episode)", got)
	}
}

func TestPlanRegionCapNote(t *testing.T) {
	in := planInput()
	liveWith(&in, structural)
	put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
	h := reviewingAt(t, in, 1, 1)
	delete(h.chart.Seen.Done, PlanReviewStep)
	h.pass()
	h.wantIn(statePlanApproved)
	want := "plan review cap reached: fix of round 2 not re-reviewed by an agent"
	if h.chart.Review.Round != 2 {
		t.Errorf("round = %d, want 2", h.chart.Review.Round)
	}
	if h.c.planNote != want {
		t.Errorf("plan note = %q, want %q", h.c.planNote, want)
	}
	if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + want}) {
		t.Errorf("ledger = %v", got)
	}
	if len(h.effectsOf(RunEffectAdoptPlan)) != 1 {
		t.Errorf("adopts = %+v", h.effectsOf(RunEffectAdoptPlan))
	}
}

// A fixed review with no change to fix is no fix: the plan stays in the agent
// state with the round unchanged and no adoption.
func TestPlanRegionFixedWithoutChangeIsNoFix(t *testing.T) {
	in := planInput()
	put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
	h := reviewingAt(t, in, 1, 0)
	delete(h.chart.Seen.Done, PlanReviewStep)
	h.pass()
	h.wantIn(statePlanAgent)
	if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 0}) {
		t.Errorf("review = %+v, want episode 1 round 0", h.chart.Review)
	}
	if a := h.effectsOf(RunEffectAdoptPlan); len(a) != 0 {
		t.Errorf("adopts = %+v, want none", a)
	}
	if got := h.ledgerTexts(); len(got) != 0 {
		t.Errorf("ledger = %v, want none", got)
	}
}

func TestPlanRegionBookkeepingNoReview(t *testing.T) {
	t.Run("review fix", func(t *testing.T) {
		in := planInput()
		liveWith(&in, bookkeeping)
		put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
		h := reviewingAt(t, in, 1, 0)
		delete(h.chart.Seen.Done, PlanReviewStep)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: bookkeeping-only plan fix adopted without re-review"}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Round != 0 {
			t.Errorf("round = %d, want 0", h.chart.Review.Round)
		}
	})
	t.Run("live edit before the first review", func(t *testing.T) {
		in := planInput()
		liveWith(&in, bookkeeping)
		h := newHarness(t, in, stateMainPlanningChecking)
		h.set(statePlan, statePlanUnrev)
		h.pass()
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + editBookkeepUnrev}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Episode != 0 {
			t.Errorf("episode = %d, want 0 (no review has started)", h.chart.Review.Episode)
		}
	})
	t.Run("live edit while approved", func(t *testing.T) {
		in := planInput()
		liveWith(&in, bookkeeping)
		h := newHarness(t, in, stateMainPlanningReviewing)
		h.chart.Review.Episode = 1
		h.set(statePlan, statePlanApproved)
		h.pass()
		h.wantIn(statePlanApproved)
		if a := h.effectsOf(RunEffectAdoptPlan); len(a) != 1 || a[0].Hash != "h2" || a[0].Step != "" {
			t.Errorf("adopts = %+v", a)
		}
		if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted bookkeeping"}) {
			t.Errorf("raised = %v", got)
		}
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: bookkeeping-only plan edit adopted without re-review"}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Episode != 1 {
			t.Errorf("episode = %d, want 1", h.chart.Review.Episode)
		}
	})
}

func TestPlanRegionFilesAddedGrantable(t *testing.T) {
	in := planInput()
	liveWith(&in, func(p *plan.Plan) { p.Tasks["1"].Files = append(p.Tasks["1"].Files, "a/z.go") })
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanApproved)
	if len(h.effectsOf(RunEffectAdoptPlan)) != 1 {
		t.Errorf("adopts = %+v", h.effectsOf(RunEffectAdoptPlan))
	}
	got := h.ledgerTexts()
	if len(got) != 1 || !strings.Contains(got[0], "task 1: a/z.go") || !strings.HasPrefix(got[0], "ruling: ") {
		t.Errorf("ledger = %v, want a ruling naming task 1 and a/z.go", got)
	}
	if len(h.effectsOf(RunEffectArchiveStep)) != 0 {
		t.Errorf("archive effects = %+v, want none: the task's steps stay", h.effectsOf(RunEffectArchiveStep))
	}
}

func TestPlanRegionFilesAddedNotGrantableReviews(t *testing.T) {
	in := planInput()
	liveWith(&in, func(p *plan.Plan) { p.Tasks["1"].Files = append(p.Tasks["1"].Files, "c/w.go") })
	put(&in, rec(PlanReviewStep, model.StatusPass, 5))
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanAgent)
	if h.chart.Review.Episode != 2 {
		t.Errorf("episode = %d, want 2", h.chart.Review.Episode)
	}
	if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted files-added"}) {
		t.Errorf("raised = %v", got)
	}
}

func TestPlanRegionStructuralReviews(t *testing.T) {
	in := planInput()
	liveWith(&in, structural)
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanAgent)
	if a := h.effectsOf(RunEffectAdoptPlan); len(a) != 1 {
		t.Errorf("adopts = %+v", a)
	}
	if len(h.ledgerTexts()) != 0 {
		t.Errorf("ledger = %v, want no ruling", h.ledgerTexts())
	}
}

// TestPlanRegionAdoptedUnknownStructural: when the adopted text cannot be
// found, Input.Plan is the live text, so Classify sees no change; a live
// hash that differs from Run.PlanHash still fires plan-edited as structural
// and is adopted in the same pass (S17.8).
func TestPlanRegionAdoptedUnknownStructural(t *testing.T) {
	in := planInput()
	liveWith(&in, func(*plan.Plan) {})
	in.Plan = in.PlanFacts.Live
	in.PlanFacts.AdoptedUnknown = true
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	evs := h.pass()
	if len(evs) != 1 || evs[0].Name != EvPlanEdited || evs[0].Kind != plan.ChangeStructural {
		t.Fatalf("events = %+v, want plan-edited structural", evs)
	}
	if got := h.c.liveChange().Kind; got != plan.ChangeStructural {
		t.Errorf("liveChange = %s, want structural", got)
	}
	h.wantIn(statePlanAgent)
	if a := h.effectsOf(RunEffectAdoptPlan); len(a) != 1 || a[0].Hash != "h2" {
		t.Errorf("adopts = %+v", a)
	}

	// Once adopted, the live hash is the adopted hash: nothing fires.
	h.engine()
	if evs, _ := FactEvents(h.in, h.chart.Seen); len(evs) != 0 {
		t.Errorf("events after adoption = %+v", evs)
	}
}

// TestPlanRegionAdoptedUnknownSameHash: an unknown adopted text alone is no
// edit; only a live hash that differs from Run.PlanHash is.
func TestPlanRegionAdoptedUnknownSameHash(t *testing.T) {
	in := planInput()
	liveWith(&in, structural)
	in.PlanFacts.LiveHash = in.Run.PlanHash
	in.PlanFacts.AdoptedUnknown = true
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	if evs := h.pass(); len(evs) != 0 {
		t.Errorf("events = %+v, want none", evs)
	}
	h.wantIn(statePlanApproved)
	if got := h.c.liveChange().Kind; got != plan.ChangeNone {
		t.Errorf("liveChange = %s, want none", got)
	}
}

func TestPlanRegionHeldEditAdoptedAfterPass(t *testing.T) {
	in := planInput()
	liveWith(&in, structural)
	put(&in, running(PlanReviewStep, model.StepKindAgent))
	h := reviewingAt(t, in, 1, 0)

	// The edit is held while the review runs: nothing adopted, Seen intact.
	seen := h.chart.Seen
	h.pass()
	h.wantIn(statePlanAgent)
	if len(h.c.effects) != 0 {
		t.Errorf("held pass effects = %+v", h.c.effects)
	}
	if len(h.chart.Seen.Done) != len(seen.Done) || len(h.chart.Seen.ReplanSteps) != 0 {
		t.Errorf("Seen changed by the hold: %+v", h.chart.Seen)
	}
	if got := h.c.waiting; !slices.Contains(got, "plan-review: running") {
		t.Errorf("waiting = %v", got)
	}

	// The review passes: plan-edited fires first and is held again.
	put(&h.in, rec(PlanReviewStep, model.StatusPass, 5))
	h.pass()
	h.wantIn(statePlanApproved)
	if len(h.effectsOf(RunEffectAdoptPlan)) != 0 {
		t.Errorf("adopted in the passing pass: %+v", h.c.effects)
	}

	// The next pass releases the edit: one adoption, a new episode.
	h.pass()
	h.wantIn(statePlanAgent)
	if len(h.effectsOf(RunEffectAdoptPlan)) != 1 || h.chart.Review.Episode != 2 {
		t.Errorf("release: effects %+v, review %+v", h.c.effects, h.chart.Review)
	}
	h.engine()
	h.pass()
	adopts := 0
	for _, e := range h.all {
		if e.Kind == RunEffectAdoptPlan {
			adopts++
		}
	}
	if adopts != 1 {
		t.Errorf("adoptions over all passes = %d, want 1", adopts)
	}
}

func TestPlanRegionReplanDuringPlanning(t *testing.T) {
	in := planInput()
	put(&in, running("task-1/replan", model.StepKindAgent), rec("task-1/implement", model.StatusBlockedReasoning, 3))
	setItem(&in, "1", state.ItemState{Tier: 3})
	in.Run.PlanReviews = 1
	h := newHarness(t, in, stateMainPlanningChecking)
	h.pass()
	h.wantIn(statePlanEditing)

	r := rec("task-1/replan", model.StatusReplanned, 6)
	put(&h.in, r)
	liveWith(&h.in, structural)
	h.pass()
	h.wantIn(statePlanUnrev)
	a := h.effectsOf(RunEffectAdoptPlan)
	if len(a) != 1 || a[0].Step != "task-1/replan" || a[0].Hash != "h2" {
		t.Errorf("adopts = %+v", a)
	}
	var archived []string
	for _, e := range h.effectsOf(RunEffectArchiveStep) {
		archived = append(archived, e.Step)
	}
	if !slices.Equal(archived, []string{"task-1/implement", "task-1/replan"}) {
		t.Errorf("archived = %v", archived)
	}
	if h.in.Run.PlanReviews != 0 {
		t.Errorf("PlanReviews = %d, want 0", h.in.Run.PlanReviews)
	}
	if h.chart.Review.Episode != 0 {
		t.Errorf("episode = %d, want 0", h.chart.Review.Episode)
	}
	if len(h.ledgerTexts()) != 0 {
		t.Errorf("ledger = %v: replanned task is the adopt effect's line", h.ledgerTexts())
	}
}

func TestPlanRegionReplanInterruptsReview(t *testing.T) {
	in := planInput()
	put(&in, running(PlanReviewStep, model.StepKindAgent), running("task-1/replan", model.StepKindAgent))
	h := reviewingAt(t, in, 1, 1)
	h.pass()
	h.wantIn(statePlanEditing)
	if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 1, Interruptions: 1, Interrupted: true}) {
		t.Errorf("review = %+v", h.chart.Review)
	}
	arch := h.effectsOf(RunEffectArchiveStep)
	if len(arch) != 1 || !reflect.DeepEqual(arch[0], RunEffect{Kind: RunEffectArchiveStep, Step: PlanReviewStep, Rename: true, Stale: true, Suffix: "__e1i1"}) {
		t.Errorf("archive = %+v", arch)
	}
	h.engine()

	// The replan keeps the plan: the episode resumes with its round.
	put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
	h.pass()
	h.wantIn(statePlanAgent)
	if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 1, Interruptions: 1}) {
		t.Errorf("review after resume = %+v", h.chart.Review)
	}
	if got := h.ledgerTexts(); !slices.Equal(got, []string{"replan-kept: replan kept the plan; done steps stay"}) {
		t.Errorf("ledger = %v", got)
	}
	if e := h.effectsOf(RunEffectLedger); len(e) == 1 && e[0].Event.Task != "1" {
		t.Errorf("replan-kept task = %q", e[0].Event.Task)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
		t.Errorf("ready = %v, want a new plan-review", got)
	}
	if len(h.effectsOf(RunEffectAdoptPlan)) != 0 || len(h.effectsOf(RunEffectArchiveStep)) != 0 {
		t.Errorf("effects = %+v", h.c.effects)
	}
}

func TestPlanRegionNewEpisodeRemovesRenamed(t *testing.T) {
	in := planInput()
	put(&in, rec(PlanReviewStep, model.StatusPass, 5))
	liveWith(&in, structural)
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review = state.ReviewEpisode{Episode: 1, Round: 1, Interruptions: 2}
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanAgent)
	if h.chart.Review != (state.ReviewEpisode{Episode: 2}) {
		t.Errorf("review = %+v, want episode 2, round 0, no interruptions", h.chart.Review)
	}
	arch := h.effectsOf(RunEffectArchiveStep)
	if len(arch) != 1 || !reflect.DeepEqual(arch[0], RunEffect{Kind: RunEffectArchiveStep, Step: PlanReviewStep, Rename: true, Remove: true, Suffix: "__e1"}) {
		t.Errorf("archive = %+v", arch)
	}

	// Moving inside reviewing (agent to human) starts no episode.
	h.engine()
	put(&h.in, rec(PlanReviewStep, model.StatusNeedsHuman, 8))
	h.pass()
	h.wantIn(statePlanHuman)
	if h.chart.Review != (state.ReviewEpisode{Episode: 2, Round: 1}) {
		t.Errorf("review after needs-human = %+v", h.chart.Review)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{HumanPlanReviewStep}) {
		t.Errorf("ready = %v", got)
	}
	put(&h.in, rec(HumanPlanReviewStep, model.StatusAnswered, 9))
	h.pass()
	h.wantIn(statePlanApproved)
}

func TestPlanRegionReplanAdoptResetsReviews(t *testing.T) {
	in := planInput()
	in.Run.PlanReviews = 2
	setItem(&in, "1", state.ItemState{Tier: 3})
	put(&in, rec(PlanReviewStep, model.StatusPass, 5), running("task-1/replan", model.StepKindAgent))
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanEditing)

	put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
	liveWith(&h.in, func(p *plan.Plan) {
		bookkeeping(p)
		p.Tasks["1"].Risk = []model.RiskTag{"auth"}
	})
	h.pass()
	if h.in.Run.PlanReviews != 0 {
		t.Errorf("PlanReviews = %d, want 0", h.in.Run.PlanReviews)
	}
	if want := StartTier(h.in.Cfg, h.in.PlanFacts.Live.Tasks["1"]); h.in.Run.Items["1"].Tier != want {
		t.Errorf("tier = %d, want %d", h.in.Run.Items["1"].Tier, want)
	}
	if len(h.effectsOf(RunEffectAdoptPlan)) != 1 {
		t.Errorf("adopts = %+v", h.effectsOf(RunEffectAdoptPlan))
	}
}

func TestPlanRegionReplanFinishedUnseen(t *testing.T) {
	in := planInput()
	put(&in, rec(PlanReviewStep, model.StatusPass, 5))
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)

	// One call: the replan started, edited the plan and finished.
	put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
	liveWith(&h.in, structural)
	evs := h.pass()
	wantEvents(t, evs, "edit-step-started task-1/replan", "plan-edited ", "edit-step-done task-1/replan", "step-done task-1/replan")
	h.wantIn(statePlanAgent)
	a := h.effectsOf(RunEffectAdoptPlan)
	if len(a) != 1 || a[0].Step != "task-1/replan" {
		t.Errorf("adopts = %+v, want one by the replan row", a)
	}
	if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted structural"}) {
		t.Errorf("raised = %v", got)
	}
	if h.chart.Review.Episode != 2 {
		t.Errorf("episode = %d, want 2", h.chart.Review.Episode)
	}
}

func TestPlanRegionReplanInvalidAdoptsNothing(t *testing.T) {
	in := planInput()
	put(&in, running("task-1/replan", model.StepKindAgent))
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanEditing)

	put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
	h.in.PlanFacts = PlanFacts{LiveHash: "h2", LiveErrs: []error{errors.New("task 1: bad"), errors.New("task 2: bad")}}
	h.pass()
	h.wantIn(statePlanApproved, statePlanfileInvalid)
	if len(h.effectsOf(RunEffectAdoptPlan)) != 0 || len(h.effectsOf(RunEffectArchiveStep)) != 0 {
		t.Errorf("effects = %+v", h.c.effects)
	}
	if h.c.planNote != "plan: edit not adopted: task 1: bad (1 more)" {
		t.Errorf("plan note = %q", h.c.planNote)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{HumanPlanErrorsStep}) {
		t.Errorf("ready = %v", got)
	}

	// Work in flight: no human/plan-errors.
	put(&h.in, running("task-2/implement", model.StepKindAgent))
	h.pass()
	if got := h.readyIDs(); len(got) != 0 {
		t.Errorf("ready while work runs = %v", got)
	}
	if h.c.planNote == "" {
		t.Error("plan note missing while work runs")
	}
}

func TestPlanfileUnknownIsValid(t *testing.T) {
	in := planInput()
	h := newHarness(t, in, stateMainPlanningChecking)
	h.pass()
	h.wantIn(statePlanfileValid)
	if h.c.planNote != "" || len(h.c.ready) != 0 {
		t.Errorf("note %q ready %v", h.c.planNote, h.readyIDs())
	}
}

func TestPlanfileInvalidAndRevert(t *testing.T) {
	in := planInput()
	in.PlanFacts = PlanFacts{LiveHash: "h2", Live: planBase(), LiveErrs: []error{errors.New("e1"), errors.New("e2")}}
	put(&in, running("task-1/implement", model.StepKindAgent))
	h := newHarness(t, in, stateMainPlanningChecking)
	h.pass()
	h.wantIn(statePlanfileInvalid)
	if h.c.planNote != "plan: edit not adopted: e1 (1 more)" {
		t.Errorf("plan note = %q", h.c.planNote)
	}
	if len(h.effectsOf(RunEffectAdoptPlan)) != 0 {
		t.Errorf("adopted an invalid plan: %+v", h.c.effects)
	}
	// A revert to the adopted text.
	h.in.PlanFacts = PlanFacts{LiveHash: "h1", Live: planBase()}
	h.pass()
	h.wantIn(statePlanfileValid)
	if h.c.planNote != "" {
		t.Errorf("plan note after revert = %q", h.c.planNote)
	}
}

func TestPlancommitFailedKeepsReviewState(t *testing.T) {
	in := planInput()
	in.Run.AutoFailures = map[string]string{PlanCommitStep: "git: locked"}
	h := reviewingAt(t, in, 1, 1)
	h.pass()
	h.wantIn(statePlancommitFailed, statePlanAgent)
	if got := h.readyIDs(); !slices.Equal(got, []string{"human/auto-plan-commit"}) {
		t.Errorf("ready = %v", got)
	}
	if r := find(t, Decision{Ready: h.c.ready}, "human/auto-plan-commit"); r.Step.Reason != "committing the plan folder failed: git: locked" {
		t.Errorf("reason = %q", r.Step.Reason)
	}

	// Answered: Apply clears the failure, the region retries the commit and
	// the review resumes where it was.
	put(&h.in, rec("human/auto-plan-commit", model.StatusAnswered, 7))
	delete(h.in.Run.AutoFailures, PlanCommitStep)
	h.pass()
	h.wantIn(statePlancommitOK, statePlanAgent)
	if got := h.effectsOf(RunEffectRetryPlanCommit); len(got) != 1 {
		t.Errorf("retry effects = %+v", got)
	}
	if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 1}) {
		t.Errorf("review = %+v", h.chart.Review)
	}
	if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
		t.Errorf("ready = %v", got)
	}
}

func TestPlanRegionDoneOnFinished(t *testing.T) {
	in := planInput()
	h := newHarness(t, in, stateMainFinished)
	h.set(statePlan, statePlanApproved)
	h.pass()
	h.wantIn(statePlanDone, statePlanfileDone, statePlancommitDone)
}

// A replan whose live plan differs from the adopted plan only in whitespace
// (Classify none) keeps the plan, though its raw hash changed (G56).
func TestPlanRegionReplanWhitespaceKept(t *testing.T) {
	in := planInput()
	put(&in, running("task-1/replan", model.StepKindAgent))
	h := newHarness(t, in, stateMainPlanningReviewing)
	h.chart.Review.Episode = 1
	h.set(statePlan, statePlanApproved)
	h.pass()
	put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
	h.in.PlanFacts = PlanFacts{LiveHash: "h2", Live: planBase()}
	evs := h.pass()
	if len(evs) < 1 || evs[0].Name != EvEditStepDone || !evs[0].Changed {
		t.Fatalf("events = %+v, want edit-step-done with Changed", evs)
	}
	h.wantIn(statePlanApproved)
	if len(h.effectsOf(RunEffectAdoptPlan)) != 0 {
		t.Errorf("adopted a whitespace-only change: %+v", h.c.effects)
	}
	if got := h.ledgerTexts(); !slices.Equal(got, []string{"replan-kept: replan kept the plan; done steps stay"}) {
		t.Errorf("ledger = %v", got)
	}
}

func TestPlanRegionProseNoReview(t *testing.T) {
	t.Run("live edit while approved", func(t *testing.T) {
		in := planInput()
		liveWith(&in, prose)
		h := approvedAt(t, in, "")
		h.pass()
		h.wantIn(statePlanApproved)
		if a := h.effectsOf(RunEffectAdoptPlan); len(a) != 1 || a[0].Hash != "h2" {
			t.Errorf("adopts = %+v", a)
		}
		if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted prose"}) {
			t.Errorf("raised = %v", got)
		}
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + editProse}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Episode != 1 {
			t.Errorf("episode = %d, want 1 (no review opened)", h.chart.Review.Episode)
		}
	})
	t.Run("review fix", func(t *testing.T) {
		in := planInput()
		liveWith(&in, prose)
		put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
		h := reviewingAt(t, in, 1, 0)
		delete(h.chart.Seen.Done, PlanReviewStep)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + reviewFixProse}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Round != 0 {
			t.Errorf("round = %d, want 0", h.chart.Review.Round)
		}
	})
	t.Run("live edit before the first review", func(t *testing.T) {
		in := planInput()
		liveWith(&in, prose)
		h := newHarness(t, in, stateMainPlanningChecking)
		h.set(statePlan, statePlanUnrev)
		h.pass()
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + editProseUnrev}) {
			t.Errorf("ledger = %v", got)
		}
	})
	t.Run("replan", func(t *testing.T) {
		in := planInput()
		put(&in, rec(PlanReviewStep, model.StatusPass, 5), running("task-2/replan", model.StepKindAgent))
		h := approvedAt(t, in, "")
		h.pass()
		h.wantIn(statePlanEditing)
		put(&h.in, rec("task-2/replan", model.StatusReplanned, 6))
		liveWith(&h.in, prose)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + replanProse}) {
			t.Errorf("ledger = %v", got)
		}
	})
}

func TestPlanRegionReviewPlanInitial(t *testing.T) {
	want := `ruling: plan edit adopted without review: [review] plan = "initial"`
	t.Run("structural live edit", func(t *testing.T) {
		in := planInput()
		liveWith(&in, structural)
		h := approvedAt(t, in, config.PlanReviewInitial)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.raisedNames(); !slices.Equal(got, []string{"plan-adopted structural"}) {
			t.Errorf("raised = %v", got)
		}
		if got := h.ledgerTexts(); !slices.Equal(got, []string{want}) {
			t.Errorf("ledger = %v", got)
		}
		if h.chart.Review.Episode != 1 {
			t.Errorf("episode = %d, want 1", h.chart.Review.Episode)
		}
	})
	t.Run("files-added not grantable", func(t *testing.T) {
		in := planInput()
		liveWith(&in, func(p *plan.Plan) { p.Tasks["1"].Files = append(p.Tasks["1"].Files, "c/w.go") })
		h := approvedAt(t, in, config.PlanReviewInitial)
		h.pass()
		h.wantIn(statePlanApproved)
		got := h.ledgerTexts()
		if len(got) != 1 || !strings.Contains(got[0], "task 1: c/w.go") || !strings.HasSuffix(got[0], `adopted without review: [review] plan = "initial"`) {
			t.Errorf("ledger = %v", got)
		}
	})
	// The run-start episode runs as with always: its structural fix gets a
	// re-review round.
	t.Run("structural fix in the run-start episode", func(t *testing.T) {
		in := planInput()
		in.Cfg.Review.Plan = config.PlanReviewInitial
		liveWith(&in, structural)
		put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
		h := reviewingAt(t, in, 1, 0)
		delete(h.chart.Seen.Done, PlanReviewStep)
		h.pass()
		h.wantIn(statePlanAgent)
		if h.chart.Review != (state.ReviewEpisode{Episode: 1, Round: 1}) {
			t.Errorf("review = %+v, want episode 1 round 1", h.chart.Review)
		}
		if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
			t.Errorf("ready = %v, want the re-review", got)
		}
		if len(h.ledgerTexts()) != 0 {
			t.Errorf("ledger = %v, want no ruling", h.ledgerTexts())
		}
	})
	// A later episode (one opened before the setting changed) adopts its fix
	// without a re-review.
	t.Run("structural fix after the run-start episode", func(t *testing.T) {
		in := planInput()
		in.Cfg.Review.Plan = config.PlanReviewInitial
		liveWith(&in, structural)
		put(&in, rec(PlanReviewStep, model.StatusFixed, 5))
		h := reviewingAt(t, in, 2, 0)
		delete(h.chart.Seen.Done, PlanReviewStep)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{`ruling: plan fix adopted without review: [review] plan = "initial"`}) {
			t.Errorf("ledger = %v", got)
		}
		if len(h.effectsOf(RunEffectAdoptPlan)) != 1 || len(h.readyIDs()) != 0 {
			t.Errorf("adopts = %+v, ready = %v, want one adoption and no re-review", h.effectsOf(RunEffectAdoptPlan), h.readyIDs())
		}
	})
	t.Run("structural replan", func(t *testing.T) {
		in := planInput()
		put(&in, rec(PlanReviewStep, model.StatusPass, 5), running("task-1/replan", model.StepKindAgent))
		h := approvedAt(t, in, config.PlanReviewInitial)
		h.pass()
		h.wantIn(statePlanEditing)
		put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
		liveWith(&h.in, structural)
		h.pass()
		h.wantIn(statePlanApproved)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{`ruling: replanned plan adopted without review: [review] plan = "initial"`}) {
			t.Errorf("ledger = %v", got)
		}
	})
	t.Run("run start reviews", func(t *testing.T) {
		in := planInput()
		in.Cfg.Review.Plan = config.PlanReviewInitial
		h := newHarness(t, in, stateMainPlanningReviewing)
		h.pass()
		h.wantIn(statePlanAgent)
		if got := h.readyIDs(); !slices.Equal(got, []string{PlanReviewStep}) {
			t.Errorf("ready = %v, want plan-review", got)
		}
	})
}

func TestPlanRegionReviewPlanNever(t *testing.T) {
	in := planInput()
	in.Cfg.Review.Plan = config.PlanReviewNever
	h := newHarness(t, in, stateMainPlanningChecking)
	h.pass()
	h.wantIn(statePlanUnrev)
	h.setMain(stateMainPlanningReviewing)
	h.pass()
	h.wantIn(statePlanApproved)
	if got := h.readyIDs(); len(got) != 0 {
		t.Errorf("ready = %v, want no plan-review", got)
	}
	if got := h.ledgerTexts(); !slices.Equal(got, []string{"ruling: " + reviewSkipped}) {
		t.Errorf("ledger = %v", got)
	}
	if h.chart.Review.Episode != 0 {
		t.Errorf("episode = %d, want 0", h.chart.Review.Episode)
	}

	t.Run("edit before the skip", func(t *testing.T) {
		in := planInput()
		in.Cfg.Review.Plan = config.PlanReviewNever
		liveWith(&in, structural)
		h := newHarness(t, in, stateMainPlanningChecking)
		h.set(statePlan, statePlanUnrev)
		h.pass()
		h.wantIn(statePlanUnrev)
		if got := h.ledgerTexts(); !slices.Equal(got, []string{`ruling: plan edit adopted without review: [review] plan = "never"`}) {
			t.Errorf("ledger = %v", got)
		}
	})
}

// TestPlanRegionTestFileAddedEveryTaskState: adding a test file in a task's
// own directory to an unfinished task's files is adopted with a ruling and
// no plan review in every task state before done, a needs-context state
// with no recorded implement result included (R16).
func TestPlanRegionTestFileAddedEveryTaskState(t *testing.T) {
	impl := func(st model.Status) *state.StepRecord {
		r := rec("task-1/implement", st, 4)
		r.Role = model.RoleImplementer
		return r
	}
	for _, tc := range []struct {
		name  string
		phase ItemPhase
		recs  []*state.StepRecord
	}{
		{name: "pending", phase: PhasePending},
		{name: "implementing", phase: PhaseImplementing, recs: []*state.StepRecord{running("task-1/implement", model.StepKindAgent)}},
		{name: "needs-context, no implement result", phase: PhaseImplementing, recs: []*state.StepRecord{impl(model.StatusNeedsContext)}},
		{name: "checking", phase: PhaseChecking, recs: []*state.StepRecord{impl(model.StatusDone)}},
		{name: "reviewing", phase: PhaseReviewing, recs: []*state.StepRecord{impl(model.StatusDone), rec("task-1/code-check", model.StatusPass, 5)}},
		{name: "fixing", phase: PhaseFixing, recs: []*state.StepRecord{impl(model.StatusDone), rec("task-1/code-check", model.StatusFail, 5)}},
		{name: "needs-human", phase: PhaseNeedsHuman, recs: []*state.StepRecord{impl(model.StatusBlockedDesign)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := planInput()
			in.Cfg.Classes = map[string][]string{}
			put(&in, tc.recs...)
			setItem(&in, "1", state.ItemState{Phase: string(tc.phase)})
			liveWith(&in, func(p *plan.Plan) { p.Tasks["1"].Files = append(p.Tasks["1"].Files, "a/x_test.go") })
			h := approvedAt(t, in, config.PlanReviewAlways)
			h.pass()
			h.wantIn(statePlanApproved)
			if len(h.effectsOf(RunEffectAdoptPlan)) != 1 {
				t.Errorf("adopts = %+v", h.effectsOf(RunEffectAdoptPlan))
			}
			got := h.ledgerTexts()
			if len(got) != 1 || !strings.Contains(got[0], "task 1: a/x_test.go") || !strings.HasPrefix(got[0], "ruling: ") {
				t.Errorf("ledger = %v, want a ruling naming task 1 and a/x_test.go", got)
			}
			if h.chart.Review.Episode != 1 {
				t.Errorf("episode = %d, want 1: no plan review", h.chart.Review.Episode)
			}
		})
	}
}

// TestPlanRegionGap90SharedTestFile pins the hotfix run's full plan review
// (gap 90): plan version 6 added internal/engine/engine_test.go, in task
// 2.3's own directory, to task 2.3 while task 3.2, unfinished, also declared
// it. A file another unfinished leaf declares is not grantable (S11.4), so
// the edit opened a plan review; the task's state played no part. Once that
// leaf is committed, the same edit is granted. A files-added edit that also
// adds a non-test file in another directory is not grantable. A review
// notes why: the refused file and, for a shared file, its owning task.
func TestPlanRegionGap90SharedTestFile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool   // leaf 2 is committed
		extra     string // a further file added to leaf 1
		review    bool
		note      string // the refusal note of a review
	}{
		{name: "declared by an unfinished leaf opens a review", review: true,
			note: "note: files added (task 1: a/x_test.go) need a plan review: a/x_test.go is declared by unfinished task 2"},
		{name: "declared by a committed leaf is granted", committed: true},
		{name: "with a non-test file elsewhere opens a review", committed: true, extra: "c/w.go", review: true,
			note: "note: files added (task 1: a/x_test.go, c/w.go) need a plan review: c/w.go is not a test file and not in a directory of task 1's files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := planInput()
			in.Cfg.Classes = map[string][]string{}
			in.Plan.Tasks["2"].Files = append(in.Plan.Tasks["2"].Files, "a/x_test.go")
			wr := running("task-1/implement", model.StepKindAgent)
			wr.Role = model.RoleImplementer
			put(&in, rec(PlanReviewStep, model.StatusPass, 5), wr)
			setItem(&in, "1", state.ItemState{Phase: string(PhaseImplementing)})
			if tc.committed {
				setItem(&in, "2", state.ItemState{Committed: true, Phase: string(PhaseCommitted)})
			}
			liveWith(&in, func(p *plan.Plan) {
				p.Tasks["2"].Files = append(p.Tasks["2"].Files, "a/x_test.go")
				p.Tasks["1"].Files = append(p.Tasks["1"].Files, "a/x_test.go")
				if tc.extra != "" {
					p.Tasks["1"].Files = append(p.Tasks["1"].Files, tc.extra)
				}
			})
			h := approvedAt(t, in, config.PlanReviewAlways)
			h.pass()
			if tc.review {
				h.wantIn(statePlanAgent)
				if h.chart.Review.Episode != 2 {
					t.Errorf("episode = %d, want 2", h.chart.Review.Episode)
				}
				if got := h.ledgerTexts(); !slices.Contains(got, tc.note) {
					t.Errorf("ledger = %q, want the note %q", got, tc.note)
				}
				return
			}
			h.wantIn(statePlanApproved)
			if got := h.ledgerTexts(); len(got) != 1 || !strings.Contains(got[0], "task 1: a/x_test.go") {
				t.Errorf("ledger = %v, want a ruling naming task 1 and a/x_test.go", got)
			}
		})
	}
}

// The replan row (plgChangedOther) notes why a files-added replan is not
// granted, as the plan-edited row does: an unfinished leaf's declared test
// file opens a plan review with the note, a finished leaf's is granted with
// no note.
func TestPlanRegionReplanRefusalNote(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool
		review    bool
		note      string
	}{
		{name: "declared by an unfinished leaf opens a review", review: true,
			note: "note: files added (task 1: a/x_test.go) need a plan review: a/x_test.go is declared by unfinished task 2"},
		{name: "declared by a committed leaf is granted", committed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := planInput()
			in.Cfg.Classes = map[string][]string{}
			in.Plan.Tasks["2"].Files = append(in.Plan.Tasks["2"].Files, "a/x_test.go")
			put(&in, rec(PlanReviewStep, model.StatusPass, 5), running("task-1/replan", model.StepKindAgent))
			setItem(&in, "1", state.ItemState{Phase: string(PhaseImplementing)})
			if tc.committed {
				setItem(&in, "2", state.ItemState{Committed: true, Phase: string(PhaseCommitted)})
			}
			h := newHarness(t, in, stateMainPlanningReviewing)
			h.chart.Review.Episode = 1
			h.set(statePlan, statePlanApproved)
			h.pass()
			h.wantIn(statePlanEditing)

			put(&h.in, rec("task-1/replan", model.StatusReplanned, 6))
			liveWith(&h.in, func(p *plan.Plan) {
				p.Tasks["2"].Files = append(p.Tasks["2"].Files, "a/x_test.go")
				p.Tasks["1"].Files = append(p.Tasks["1"].Files, "a/x_test.go")
			})
			h.pass()
			got := h.ledgerTexts()
			if tc.review {
				h.wantIn(statePlanAgent)
				if !slices.Contains(got, tc.note) {
					t.Errorf("ledger = %q, want the note %q", got, tc.note)
				}
				return
			}
			h.wantIn(statePlanApproved)
			if slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "note: files added") }) {
				t.Errorf("granted replan left a refusal note: %q", got)
			}
		})
	}
}
