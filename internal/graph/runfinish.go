package graph

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// The states of main.finishing that finishRegion builds (S17.2). main.final.escalated
// and main.gates are named in runfinal.go, main.finishing.dirty in
// runmain.go and main.finished in runplan.go.
const (
	stateMainFinishing        = "main.finishing"
	stateMainFinishingReady   = "main.finishing.ready"
	stateMainFinishingAbandon = "main.finishing.abandon"
)

// The ledger and reason texts of the finishing states.
const (
	abandonChosenText = "abandon chosen at human/fix-waves"
	dirtyStuckPrefix  = "every check is green but the tree has uncommitted paths: "
)

// gatesState reports whether every gate is settled (current and passed or
// failed. A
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
// rows into final.escalated: the ended wave, the stalled ids or gates, the
// wave that changed no open finding (R7), then the ceiling. A configuration
// with none of them (one recovery restored) keeps the ceiling text. The reason
// ends with the files that changed since the last final review: the answer
// stop accepts them too (S17.5).
func (c *runCtx) escalationReason() string {
	reason := c.escalationCause()
	if files := c.in.Unseen[WaveReview(c.in.Run.Mode)]; len(files) > 0 {
		reason += "; no final review has seen the current content of " + strings.Join(files, ", ")
		if !c.gateCause() {
			reason += ", which stop accepts too"
		}
	}
	return reason
}

// escalationCause is escalationReason without the unseen files.
func (c *runCtx) escalationCause() string {
	run := c.in.Run
	if r := c.lastWaveNotDone(); r != nil {
		return fmt.Sprintf("%s ended %s", r.ID, r.Status)
	}
	if s, ids := stalled(c); s {
		n := run.Waves[len(run.Waves)-1].N
		return fmt.Sprintf("%s stalled; still failing: %s", FinalFixStep(strconv.Itoa(n)), strings.Join(ids, ", "))
	}
	if unchanged(c) {
		n := run.Waves[len(run.Waves)-1].N
		open, _ := c.openKeys()
		return fmt.Sprintf("%s changed no open finding; still open: %s", FinalFixStep(strconv.Itoa(n)), strings.Join(open, ", "))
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
// fields): the chosen action; stop for an accept with no action (accept path);
// wave for a record with neither field that offered no
// actions (written before records carried actions, S17.5). A record that
// offered actions and carries neither field gives "": no row fires, and the
// run stays escalated and asks again (done refuses such answers). An action
// or an accept that the question did not offer gives "" too: an accept is
// stop only when the question offered stop, so a gate-cause question
// (wave, abandon) never accepts the open findings.
func (c *runCtx) fixWavesAnswer() string {
	if !c.stepDone(HumanFixWavesStep, model.StatusAnswered) {
		return ""
	}
	r := c.rec(HumanFixWavesStep)
	if r == nil {
		return ""
	}
	act := r.Action
	if act == "" && r.Accept {
		act = ActionStop
	}
	if act == "" && len(r.Actions) == 0 {
		act = ActionWave
	}
	if act != "" && len(r.Actions) > 0 && !slices.Contains(r.Actions, act) {
		return ""
	}
	return act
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

// finishHeld reports work that finish waits for, and writes a wait line for
// each running step of it: an agent step (also one of a task the plan
// dropped), a control step, or a plan review that a late edit opened and that
// this pass emits. A running agent can still write to the tree, so no result
// covers the tree that finish would merge (core spec 3.4, 3.6 rule 4). The
// chase ends a step whose agent is gone (control). A step that has no deadline
// (deadlines.agent_minutes = 0) is chased here once it ran as long as an
// answered chase allows, so finish never waits without end. Human steps never
// hold finish. The root activity runs before this one, so c.ready holds the
// control steps of the pass.
func (c *runCtx) finishHeld() bool {
	held := c.active(statePlanAgent) && c.planReviewDue()
	held = held || slices.ContainsFunc(c.ready, func(a Action) bool { return a.Step.Kind == model.StepKindControl })
	for _, id := range sortedIDs(c.in.Run.Steps) {
		r := c.in.Run.Steps[id]
		if r.State == state.StepRunning && (r.Kind == model.StepKindAgent || r.Kind == model.StepKindControl) {
			c.wait(id + ": running")
			held = true
			if r.Kind == model.StepKindAgent && r.Deadline.IsZero() && c.in.Now.After(ChaseDeadline(c.in.Cfg, r.Started)) {
				c.emit(chase(id, id+" holds finish and has no deadline"))
			}
		}
	}
	return held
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
			if OpenMinor(f) {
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
// needs every gate settled: no wave starts while a gate runs (the final-stage rows).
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
	// goes back first (the order) and dirty is not entered and left in
	// one settle with a spurious stuck cleared.
	fsgDirty = runGuard{Name: "DirtyPaths non-empty", Fn: func(c *runCtx) bool {
		return len(c.in.DirtyPaths) > 0 && c.reviewsCurrent() && c.gatesPassed()
	}}
	fsgClean  = runGuard{Name: "DirtyPaths empty", Fn: func(c *runCtx) bool { return len(c.in.DirtyPaths) == 0 }}
	fsgFinish = runGuard{Name: "step-done(finish, merged or abandoned)", Fn: func(c *runCtx) bool {
		return c.stepDone(StepFinish, model.StatusMerged) || c.stepDone(StepFinish, model.StatusAbandoned)
	}}
	fsgUncommitted   = runGuard{Name: "an uncommitted leaf exists", Fn: func(c *runCtx) bool { return c.uncommittedLeaf() }}
	fsgNoUncommitted = runGuard{Name: "no uncommitted leaf", Fn: func(c *runCtx) bool { return !c.uncommittedLeaf() }}
)

// The actions of the escalation, gates and finishing states.
var (
	// esaQuestion writes the engine question of human/fix-waves for this
	// attempt (F39, G66); writing it again on a replay gives the same file.
	esaQuestion = runAction{Name: "write the engine question of human/fix-waves", Fn: func(c *runCtx) {
		c.effect(RunEffect{Kind: RunEffectWriteQuestion, Step: HumanFixWavesStep, Question: FixWavesActions(c.gateCause()), Unchanged: unchanged(c)})
	}}
	// esaAccept marks every open finding of the ledger accepted (R8), one
	// KindAccepted ledger line each, so finish merged passes its open-minor
	// check. Apply has already cleared MinorFindings when the record carries
	// Accept; pruning keeps it equal to the reports with an open minor when
	// it does not. With no open finding it does nothing.
	esaAccept = runAction{Name: "every open finding and open minor becomes accepted", Fn: func(c *runCtx) {
		run := c.in.Run
		for i := range run.Findings {
			f := &run.Findings[i]
			if f.State != state.FindingOpen {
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
	// gsaActGates emits every gate that is not settled.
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
	fsaActReady = runAction{Name: "finish with statuses merged, abandoned, once no agent or control step is ready or runs", Fn: func(c *runCtx) {
		if !c.mainActive() || c.finishHeld() {
			return
		}
		c.emit(Action{Step: model.Step{ID: StepFinish, Kind: model.StepKindFinish,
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
		c.emit(Action{Step: model.Step{ID: StepFinish, Kind: model.StepKindFinish,
			Statuses: []model.Status{model.StatusAbandoned}}})
	}}
)

// finishRegion adds main.final.escalated, main.gates, main.finishing (ready
// initial, dirty, abandon) and main.finished, the S17.5 rows whose source is
// one of them, the plan-adopted rows of main.final, main.gates and
// main.finishing, and their ignored pairs. The re-review base and the
// no-adoption guard of the executing -> final.reviewing row are part of
// finalRegion and mainRegion.
func finishRegion(b *chart.Spec[*runCtx]) {
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}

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
