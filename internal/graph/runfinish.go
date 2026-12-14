package graph

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// The states of main.finishing that 4.6 builds (S17.2). main.final.escalated
// and main.gates are named in runfinal.go, main.finishing.dirty in
// runmain.go and main.finished in runplan.go.
const (
	stateMainFinishing        = "main.finishing"
	stateMainFinishingReady   = "main.finishing.ready"
	stateMainFinishingAbandon = "main.finishing.abandon"
)

// stepFinish is the finish step.
const stepFinish = "finish"

// The ledger and reason texts of the finishing states.
const (
	abandonChosenText = "abandon chosen at human/fix-waves"
	dirtyStuckPrefix  = "every check is green but the tree has uncommitted paths: "
)

// gatesState reports whether every gate is settled (current and passed or
// failed, as finalStage() reads them) and whether a settled gate failed. A
// gate that is not settled runs again, and no gate row fires while one runs.
func (c *runCtx) gatesState() (settled, failed bool) {
	fixEnd := c.lastFixEnd()
	settled = true
	for _, g := range c.gates() {
		id := GateStep(g.Name)
		if !c.finalCurrent(id, fixEnd) {
			settled = false
			continue
		}
		st := c.rec(id).Status
		if st == model.StatusFail {
			failed = true
		} else if st != model.StatusPass {
			settled = false
		}
	}
	return settled, failed
}

// gatesPassed reports every gate current and passed.
func (c *runCtx) gatesPassed() bool {
	settled, failed := c.gatesState()
	return settled && !failed
}

// gateFailed reports every gate settled and one of them failed.
func (c *runCtx) gateFailed() bool {
	settled, failed := c.gatesState()
	return settled && failed
}

// gateCause reports a red gate among the causes of the escalation: a
// current failed gate. A red gate is never accepted (D17), so the question
// then offers abandon instead of stop.
func (c *runCtx) gateCause() bool {
	_, entries, _ := c.redGates()
	return len(entries) > 0
}

// escalationReason builds the reason of human/fix-waves in the order of the
// rows into final.escalated: the ended wave, the stalled ids or gates, then
// the ceiling. A configuration with none of them (one recovery restored) keeps
// today's ceiling text.
func (c *runCtx) escalationReason() string {
	run := c.in.Run
	if r := c.lastWaveNotDone(); r != nil {
		return fmt.Sprintf("%s ended %s", r.ID, r.Status)
	}
	if s, ids := stalled(c); s {
		n := run.Waves[len(run.Waves)-1].N
		return fmt.Sprintf("%s stalled; still failing: %s", FinalFixStep(strconv.Itoa(n)), strings.Join(ids, ", "))
	}
	ceiling := c.in.Cfg.Thresholds.MaxFixWaves
	if c.wavesAtCeiling() {
		if c.gateCause() {
			return fmt.Sprintf("wave ceiling %d reached", ceiling)
		}
		return fmt.Sprintf("wave ceiling %d reached; every wave converged", ceiling)
	}
	return fmt.Sprintf("%d fix waves did not converge", run.FixWaves)
}

// fixWavesAnswer returns the action of the human/fix-waves answer of this
// step-done event, read from the step record (the event carries no answer
// fields): the chosen action; stop for an accept with no action (today's
// accept path); wave for a record with neither field that offered no
// actions (written before records carried actions, S17.5). A record that
// offered actions and carries neither field gives "": no row fires, and the
// run stays escalated and asks again (done refuses such answers).
func (c *runCtx) fixWavesAnswer() string {
	if !c.stepDone(HumanFixWavesStep, model.StatusAnswered) {
		return ""
	}
	r := c.rec(HumanFixWavesStep)
	if r == nil {
		return ""
	}
	if r.Action != "" {
		return r.Action
	}
	if r.Accept {
		return ActionStop
	}
	if len(r.Actions) == 0 {
		return ActionWave
	}
	return ""
}

// adoptingPlan returns the plan the last adopt effect of this pass adopts:
// the proposed plan when the effect names one, else the live plan. The
// effect lands after the pass, so Input.Plan is still the old plan here.
// With no adopt effect, or no plan facts (graph tests), it is Input.Plan.
func (c *runCtx) adoptingPlan() *plan.Plan {
	pf := c.in.PlanFacts
	for i := len(c.effects) - 1; i >= 0; i-- {
		e := c.effects[i]
		if e.Kind != RunEffectAdoptPlan {
			continue
		}
		if e.Proposed != "" && pf.Proposed != nil {
			return pf.Proposed
		}
		if e.Proposed == "" && pf.Live != nil {
			return pf.Live
		}
		break
	}
	return c.in.Plan
}

// adopting reports an adopt effect in this pass.
func (c *runCtx) adopting() bool {
	return slices.ContainsFunc(c.effects, func(e RunEffect) bool { return e.Kind == RunEffectAdoptPlan })
}

// uncommittedLeaf reports a leaf of the adopted plan that has not committed.
func (c *runCtx) uncommittedLeaf() bool {
	p := c.adoptingPlan()
	if p == nil {
		return false
	}
	return slices.ContainsFunc(p.Leaves(), func(id model.TaskID) bool { return !c.committed(id) })
}

// pruneMinors drops from MinorFindings each report whose ledger entries hold
// no open minor, as recordFindings does; a report with no entry stays.
func pruneMinors(run *state.RunState) {
	run.MinorFindings = slices.DeleteFunc(run.MinorFindings, func(p string) bool {
		known := false
		for _, f := range run.Findings {
			if f.Report != p {
				continue
			}
			known = true
			if f.State == state.FindingOpen && f.Severity == string(report.SeverityMinor) {
				return false
			}
		}
		return known
	})
}

// The guards of the S17.5 rows whose source is final.escalated.
var (
	esgWave       = runGuard{Name: "step-done(human/fix-waves, answered); action wave", Fn: func(c *runCtx) bool { return c.fixWavesAnswer() == ActionWave }}
	esgStopCommit = runGuard{Name: "step-done(human/fix-waves, answered); action stop; waves not committed", Fn: func(c *runCtx) bool {
		return c.fixWavesAnswer() == ActionStop && len(PendingWaves(c.in.Run)) > 0
	}}
	esgStopGates = runGuard{Name: "step-done(human/fix-waves, answered); action stop; nothing to commit", Fn: func(c *runCtx) bool {
		return c.fixWavesAnswer() == ActionStop && len(PendingWaves(c.in.Run)) == 0
	}}
	esgAbandon = runGuard{Name: "step-done(human/fix-waves, answered); action abandon", Fn: func(c *runCtx) bool { return c.fixWavesAnswer() == ActionAbandon }}
)

// The guards of the S17.5 rows whose source is gates. Each failed-gate row
// needs every gate settled: no wave starts while a gate runs (finalStage()).
var (
	gsgReview = runGuard{Name: "a final review is not current", Fn: func(c *runCtx) bool { return !c.reviewsCurrent() }}
	gsgPassed = runGuard{Name: "every gate current and passed", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && c.gatesPassed()
	}}
	gsgNotDone = runGuard{Name: "a current gate failed; the last wave ended not done", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && c.gateFailed() && c.lastWaveNotDone() != nil
	}}
	gsgWave = runGuard{Name: "a current gate failed; the last wave did not stall; waves below the ceiling", Fn: func(c *runCtx) bool {
		if !c.reviewsCurrent() || !c.gateFailed() || c.lastWaveNotDone() != nil || c.wavesAtCeiling() {
			return false
		}
		s, _ := stalled(c)
		return !s
	}}
	gsgStalled = runGuard{Name: "a current gate failed; the last wave stalled", Fn: func(c *runCtx) bool {
		if !c.reviewsCurrent() || !c.gateFailed() || c.lastWaveNotDone() != nil {
			return false
		}
		s, _ := stalled(c)
		return s
	}}
	gsgCeiling = runGuard{Name: "a current gate failed; waves at the ceiling", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && c.gateFailed() && c.lastWaveNotDone() == nil && c.wavesAtCeiling()
	}}
)

// The guards of the finishing rows and the plan-adopted rows. The S17.5
// finishing rows guarded "not In(finishing.abandon)" are rows of ready and
// dirty: In reads the configuration from the start of the macrostep, so a
// guard on In would miss an abandon entered earlier in the same macrostep.
var (
	fsgReview = runGuard{Name: "not In(finishing.abandon); a final review is not current", Fn: func(c *runCtx) bool { return !c.reviewsCurrent() }}
	fsgGate   = runGuard{Name: "not In(finishing.abandon); a gate is not current", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && !c.gatesPassed()
	}}
	// fsgDirty also needs the reviews and gates current, so a stale result
	// goes back first (today's order) and dirty is not entered and left in
	// one settle with a spurious stuck cleared.
	fsgDirty = runGuard{Name: "DirtyPaths non-empty", Fn: func(c *runCtx) bool {
		return len(c.in.DirtyPaths) > 0 && c.reviewsCurrent() && c.gatesPassed()
	}}
	fsgClean  = runGuard{Name: "DirtyPaths empty", Fn: func(c *runCtx) bool { return len(c.in.DirtyPaths) == 0 }}
	fsgFinish = runGuard{Name: "step-done(finish, merged or abandoned)", Fn: func(c *runCtx) bool {
		return c.stepDone(stepFinish, model.StatusMerged) || c.stepDone(stepFinish, model.StatusAbandoned)
	}}
	fsgUncommitted   = runGuard{Name: "an uncommitted leaf exists", Fn: func(c *runCtx) bool { return c.uncommittedLeaf() }}
	fsgNoUncommitted = runGuard{Name: "no uncommitted leaf", Fn: func(c *runCtx) bool { return !c.uncommittedLeaf() }}
)

// The actions of the escalation, gates and finishing states.
var (
	// esaQuestion writes the engine question of human/fix-waves for this
	// attempt (F39, G66); writing it again on a replay gives the same file.
	esaQuestion = runAction{Name: "write the engine question of human/fix-waves", Fn: func(c *runCtx) {
		c.effect(RunEffect{Kind: RunEffectWriteQuestion, Step: HumanFixWavesStep, Question: FixWavesActions(c.gateCause())})
	}}
	// esaAccept marks every open finding accepted: the open critical and
	// important findings of the current failed final reviews and every open
	// minor, one KindAccepted ledger line each. Apply has already cleared
	// MinorFindings when the record carries Accept; pruning keeps it equal
	// to the reports with an open minor when it does not.
	esaAccept = runAction{Name: "every open finding and open minor becomes accepted", Fn: func(c *runCtx) {
		run := c.in.Run
		keys := map[string]bool{}
		for _, r := range c.openReviews() {
			keys[findingKey(r)] = true
		}
		for i := range run.Findings {
			f := &run.Findings[i]
			if f.State != state.FindingOpen {
				continue
			}
			if !(severe(f.Severity) && keys[f.Report]) && f.Severity != string(report.SeverityMinor) {
				continue
			}
			f.State = state.FindingAccepted
			c.ledger(state.KindAccepted, HumanFixWavesStep, fmt.Sprintf("%s (%s) %s: %s", f.ID, f.Severity, f.Path, f.Summary))
		}
		pruneMinors(run)
	}}
	esaAbandon = runAction{Name: "ledger " + abandonChosenText, Fn: func(c *runCtx) {
		c.ledger(state.KindNote, HumanFixWavesStep, abandonChosenText)
	}}
	// fsaGatesHead records HEAD as the commit the gates passed on (F44).
	// The abandon path enters finishing with a red gate, so it records
	// nothing and no re-review ever gets a base from it.
	fsaGatesHead = runAction{Name: "Chart.GatesHead = Input.Head", Fn: func(c *runCtx) {
		if c.chart != nil && c.gatesPassed() {
			c.chart.GatesHead = c.in.Head
		}
	}}
	// fsaClearGatesHead drops GatesHead when the run goes back to
	// executing: the final reviews after new leaves cover the whole branch.
	fsaClearGatesHead = runAction{Name: "clear Chart.GatesHead", Fn: func(c *runCtx) {
		if c.chart != nil {
			c.chart.GatesHead = ""
		}
	}}
	// fsaClearDirty archives the running human/stuck and logs stuck cleared
	// (G66, G69). While liveness.stuck is active it owns the record too,
	// and its exit archives it and logs the line, so this exit does neither.
	fsaClearDirty = runAction{Name: "archive the running human/stuck; ledger " + stuckClearedText, Fn: func(c *runCtx) {
		if c.active(stateLivenessStuck) {
			return
		}
		if r := c.in.Run.Steps[HumanStuckStep]; r != nil && r.State == state.StepRunning {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: HumanStuckStep})
		}
		c.ledger(state.KindNote, HumanStuckStep, stuckClearedText)
	}}
)

// The activities of the escalation, gates and finishing states (S17.2).
var (
	esaActEscalated = runAction{Name: "human/fix-waves with its actions", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		a := c.humanAction(HumanFixWavesStep, c.escalationReason())
		a.Step.Actions = FixWavesActions(c.gateCause())
		c.emit(a)
	}}
	// gsaActGates emits every gate that is not settled, as finalStage().
	gsaActGates = runAction{Name: "every gate that is not current", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		fixEnd := c.lastFixEnd()
		for _, g := range c.gates() {
			id := GateStep(g.Name)
			if c.finalCurrent(id, fixEnd) {
				if st := c.rec(id).Status; st == model.StatusPass || st == model.StatusFail {
					continue
				}
			}
			c.emit(c.command(id, "", g.Cmd))
		}
	}}
	fsaActReady = runAction{Name: "finish with statuses merged, abandoned", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		c.emit(Action{Step: model.Step{ID: stepFinish, Kind: model.StepKindFinish,
			Statuses: []model.Status{model.StatusMerged, model.StatusAbandoned}}})
	}}
	fsaActDirty = runAction{Name: "human/stuck with the dirty paths", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		c.emit(c.humanAction(HumanStuckStep, dirtyStuckPrefix+strings.Join(c.in.DirtyPaths, ", ")))
	}}
	fsaActAbandon = runAction{Name: "finish with the status abandoned only", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		c.emit(Action{Step: model.Step{ID: stepFinish, Kind: model.StepKindFinish,
			Statuses: []model.Status{model.StatusAbandoned}}})
	}}
)

// notAdopting composes g with "no plan adopted in this pass".
func notAdopting(g runGuard) runGuard {
	return runGuard{Name: g.Name + "; no plan adopted in this pass", Fn: func(c *runCtx) bool {
		return !c.adopting() && g.Fn(c)
	}}
}

// withReviewBase wraps the activity of main.final.reviewing so a final
// review it emits while Chart.GatesHead is set carries it as Action.Base
// (F44): GatesHead is set only once the gates passed, so the first final
// reviews never get a base. The engine builds the first-parent, remerge
// package from it (6.1).
func withReviewBase(inner runAction) runAction {
	return runAction{Name: inner.Name + "; Base = Chart.GatesHead once the gates passed", Fn: func(c *runCtx) {
		n := len(c.ready)
		inner.Fn(c)
		if c.chart == nil || c.chart.GatesHead == "" {
			return
		}
		for i := n; i < len(c.ready); i++ {
			if IsFinalReview(c.ready[i].Step.ID) {
				c.ready[i].Base = c.chart.GatesHead
			}
		}
	}}
}

// finishRegion adds main.final.escalated, main.gates, main.finishing (ready
// initial, dirty, abandon) and main.finished, the S17.5 rows whose source is
// one of them, the plan-adopted rows of main.final, main.gates and
// main.finishing, and their ignored pairs. It runs after mainRegion and
// finalRegion: it wraps the activity of main.final.reviewing to set the
// re-review base, and the guard of the executing -> final.reviewing row so it
// does not fire in a pass that adopts a plan.
func finishRegion(b *chart.Spec[*runCtx]) {
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}

	i := slices.IndexFunc(b.States, func(s chart.State[*runCtx]) bool { return s.ID == stateMainFinalReviewing })
	if i < 0 {
		panic("finishRegion: " + stateMainFinalReviewing + " not built; call finalRegion first")
	}
	b.States[i].Activity = withReviewBase(b.States[i].Activity)

	// The executing -> final.reviewing row must not fire in a pass that
	// adopts a plan: its guard reads Input.Plan, which is still the old plan
	// (the adopt effect lands after the pass), and In(plan.approved), which
	// reads the configuration from the start of the macrostep. Without this,
	// a plan-adopted row below that sends the run back to executing for a new
	// leaf bounces straight back to final in the same macrostep. 4.7 or 5.x
	// may fold this condition into mngTopDone in runmain.go.
	j := slices.IndexFunc(b.Transitions, func(t chart.Transition[*runCtx]) bool {
		return t.Source == stateMainExecuting && t.Target == stateMainFinalReviewing && t.Event == ""
	})
	if j < 0 {
		panic("finishRegion: the " + stateMainExecuting + " -> " + stateMainFinalReviewing + " row is not built; call mainRegion first")
	}
	b.Transitions[j].Guard = notAdopting(b.Transitions[j].Guard)

	b.AddState(chart.State[*runCtx]{ID: stateMainFinalEscalated, Parent: stateMainFinal, Kind: chart.Atomic,
		Entry: []runAction{esaQuestion}, Activity: esaActEscalated})
	b.AddState(chart.State[*runCtx]{ID: stateMainGates, Parent: stateMain, Kind: chart.Atomic, Activity: gsaActGates,
		Entry: []runAction{phaseEntry(stateMainGates)}, Exit: []runAction{phaseExit(stateMainGates)}})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinishing, Parent: stateMain, Kind: chart.Compound, Initial: stateMainFinishingReady,
		Entry: []runAction{phaseEntry(stateMainFinishing), fsaGatesHead}, Exit: []runAction{phaseExit(stateMainFinishing)}})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinishingReady, Parent: stateMainFinishing, Kind: chart.Atomic, Activity: fsaActReady})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinishingDirty, Parent: stateMainFinishing, Kind: chart.Atomic,
		Exit: []runAction{fsaClearDirty}, Activity: fsaActDirty})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinishingAbandon, Parent: stateMainFinishing, Kind: chart.Atomic, Activity: fsaActAbandon})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinished, Parent: stateMain, Kind: chart.Final,
		Entry: []runAction{phaseEntry(stateMainFinished)}})

	// The wave answer enters final.fixing, whose entry records the wave.
	row(stateMainFinalEscalated, EvStepDone, stateMainFinalFixing, esgWave)
	row(stateMainFinalEscalated, EvStepDone, stateMainFinalCommitting, esgStopCommit, esaAccept)
	row(stateMainFinalEscalated, EvStepDone, stateMainGates, esgStopGates, esaAccept)
	row(stateMainFinalEscalated, EvStepDone, stateMainFinishingAbandon, esgAbandon, esaAbandon)

	row(stateMainGates, "", stateMainFinalReviewing, gsgReview)
	row(stateMainGates, "", stateMainFinishing, gsgPassed)
	row(stateMainGates, "", stateMainFinalEscalated, gsgNotDone)
	row(stateMainGates, "", stateMainFinalFixing, gsgWave)
	row(stateMainGates, "", stateMainFinalEscalated, gsgStalled)
	row(stateMainGates, "", stateMainFinalEscalated, gsgCeiling)

	for _, from := range []string{stateMainFinishingReady, stateMainFinishingDirty} {
		row(from, "", stateMainFinalReviewing, fsgReview)
		row(from, "", stateMainGates, fsgGate)
	}
	row(stateMainFinishingReady, "", stateMainFinishingDirty, fsgDirty)
	row(stateMainFinishingDirty, "", stateMainFinishingReady, fsgClean)
	row(stateMainFinishing, EvStepDone, stateMainFinished, fsgFinish)

	for _, from := range []string{stateMainFinal, stateMainGates, stateMainFinishing} {
		row(from, EvPlanAdopted, stateMainExecuting, fsgUncommitted, fsaClearGatesHead)
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: EvPlanAdopted, Target: from, Guard: fsgNoUncommitted, Internal: true})
	}

	// gates' guards read records; escalated and finishing have guarded
	// step-done rows that ignore every other step.
	b.Ignore(stateMainGates, EvStepDone)
	b.Ignore(stateMainFinished, runEvents...)
}
