package graph

import (
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// The states of the main region, and the main states other
// leaves build that its rows and guards name (S17.2).
const (
	stateMain                   = "main"
	stateMainPlanning           = "main.planning"
	stateMainPlanningScheduling = "main.planning.scheduling"
	stateMainExecuting          = "main.executing"
	stateMainFinalReviewing     = "main.final.reviewing"
	stateMainFinishingDirty     = "main.finishing.dirty"
)

// The states of the liveness region (S17.2).
const (
	stateLiveness      = "liveness"
	stateLivenessOK    = "liveness.ok"
	stateLivenessStuck = "liveness.stuck"
	stateLivenessDone  = "liveness.done"
)

// stuckClearedText is the ledger line of a cleared human/stuck (G66, G69).
const stuckClearedText = "stuck cleared"

// itemActivities maps a leaf's stored phase to the activity that emits its
// steps: the writer phases to writerActivity, the check phases to
// checkActivity. A phase with no entry emits nothing. A missing or empty
// phase is pending. Tests may swap an entry.
var itemActivities = map[ItemPhase]func(c *runCtx, id model.TaskID, t *plan.Task){
	PhasePending:      writerActivity,
	PhaseImplementing: writerActivity,
	PhaseFixing:       writerActivity,
	PhaseConsulting:   writerActivity,
	PhaseReplanning:   writerActivity,
	PhaseNeedsHuman:   writerActivity,
	PhaseChecking:     checkActivity,
	PhaseReviewing:    checkActivity,
	PhaseCommitting:   checkActivity,
}

// parentActivityFn emits one parent's steps (parentActivity); nil emits
// nothing. Tests may swap it.
var parentActivityFn = parentActivity

// phaseEntry returns the entry action of a main state that logs its phase:
// a KindPhase ledger effect "enter <state>" and Chart.Entered[state] = Now
// (G62). The engine keys ledger effects by pass, so a replayed pass appends
// nothing twice; setting Entered again gives the same map.
func phaseEntry(st string) runAction {
	return runAction{Name: "log phase entry", Fn: func(c *runCtx) {
		if c.chart != nil {
			if c.chart.Entered == nil {
				c.chart.Entered = map[string]time.Time{}
			}
			c.chart.Entered[st] = c.in.Now
		}
		c.phaseLedger(PhaseText(PhaseEnter, st))
	}}
}

// phaseExit returns the exit action of a main state that logs its phase: a
// KindPhase ledger effect "exit <state>"; it drops the state from
// Chart.Entered.
func phaseExit(st string) runAction {
	return runAction{Name: "log phase exit", Fn: func(c *runCtx) {
		if c.chart != nil {
			delete(c.chart.Entered, st)
		}
		c.phaseLedger(PhaseText(PhaseExit, st))
	}}
}

// The KindPhase ledger text of a main phase is "enter <state>" or
// "exit <state>", where the state is "main.<phase>". The engine reads the same
// text (engine/brief.go phaseSummary), so both sides use these helpers.
const (
	PhaseEnter = "enter"
	PhaseExit  = "exit"
	// MainPhasePrefix starts the state name of a main phase: "main.".
	MainPhasePrefix = stateMain + "."
)

// PhaseText returns the KindPhase ledger text of verb (PhaseEnter or
// PhaseExit) for state st.
func PhaseText(verb, st string) string { return verb + " " + st }

// ParsePhaseText splits a KindPhase ledger text into its verb and its state.
func ParsePhaseText(text string) (verb, st string, ok bool) { return strings.Cut(text, " ") }

// phaseLedger records a KindPhase ledger effect stamped with the pass's Now.
func (c *runCtx) phaseLedger(text string) {
	c.effect(RunEffect{Kind: RunEffectLedger,
		Event: state.LedgerEvent{Time: c.in.Now, Kind: state.KindPhase, Text: text}})
}

// frontDone reports a done size-check or batches record that no effect of
// this pass archives: an adoption's archive lands only after the pass, so the
// rows and activities that follow it in the same pass must see the record as
// missing, or planning.checking would complete again at once.
func (c *runCtx) frontDone(id string) bool {
	return c.isDone(id) && !slices.ContainsFunc(c.effects, func(e RunEffect) bool {
		return e.Kind == RunEffectArchiveStep && e.Step == id
	})
}

// mainActive reports that the main activities may emit: not while
// plancommit.failed is active (S17.2).
func (c *runCtx) mainActive() bool { return !c.planCommitFailed() }

// replanLeaf emits task-<id>/replan with the size-check reasons.
func (c *runCtx) replanLeaf(id model.TaskID, reasons []string) {
	a := c.agent(TaskStep(id, "replan"), model.RoleController, id, nil, 0, []model.Status{model.StatusReplanned})
	a.Step.Reason = strings.Join(reasons, "; ")
	c.emit(a)
}

// replanOversize emits task-<id>/replan for each leaf that fails its size
// check and for which keep holds: in quick mode the first leaf on a failing
// quick verdict, else every leaf with a failing verdict, in plan order.
func (c *runCtx) replanOversize(keep func(model.TaskID) bool) {
	in := c.in
	if c.quick {
		if v := in.QuickCheck; v != nil && !v.OK {
			if leaves := in.Plan.Leaves(); len(leaves) > 0 && keep(leaves[0]) {
				c.replanLeaf(leaves[0], v.Reasons)
			}
		}
		return
	}
	for _, id := range in.Plan.Leaves() {
		if v, has := in.LeafChecks[id]; has && !v.OK && keep(id) {
			c.replanLeaf(id, v.Reasons)
		}
	}
}

// topDone reports that every top-level task is done: a leaf has committed, a
// parent's stored phase is committed.
func (c *runCtx) topDone() bool {
	p := c.in.Plan
	if p == nil {
		return false
	}
	for _, id := range p.Order {
		t := p.Tasks[id]
		if t == nil || t.Parent != "" {
			continue
		}
		it := c.in.Run.Items[id]
		if len(t.Children) == 0 {
			if it == nil || !it.Committed {
				return false
			}
		} else if it == nil || it.Phase != ParentCommitted {
			return false
		}
	}
	return true
}

// itemPhase returns a leaf's stored phase; a leaf with no item state or an
// empty phase is pending.
func (c *runCtx) itemPhase(id model.TaskID) ItemPhase {
	if it := c.in.Run.Items[id]; it != nil && it.Phase != "" {
		return ItemPhase(it.Phase)
	}
	return PhasePending
}

// schedule runs each uncommitted leaf's activity in scheduling order (the
// longest produce/consume chain first, then plan order; §3.3), with the holds
// of running work in w.held for the activities to read and extend, then each
// parent's activity, children before their parent.
func (c *runCtx) schedule() {
	p := c.in.Plan
	chain := c.chainLengths(p.Deps())
	var order []model.TaskID
	for _, id := range p.Leaves() {
		if !c.committed(id) {
			order = append(order, id)
		}
	}
	slices.SortStableFunc(order, func(a, b model.TaskID) int { return chain[b] - chain[a] })
	c.held = c.runningFiles()
	for _, id := range order {
		t := p.Tasks[id]
		if t == nil {
			continue
		}
		if act := itemActivities[c.itemPhase(id)]; act != nil {
			act(c, id, t)
		}
	}
	if parentActivityFn == nil {
		return
	}
	var visit func(t *plan.Task)
	visit = func(t *plan.Task) {
		if t == nil || len(t.Children) == 0 {
			return
		}
		for _, cid := range t.Children {
			visit(p.Tasks[cid])
		}
		parentActivityFn(c, t)
	}
	for _, id := range p.Order {
		if t := p.Tasks[id]; t != nil && t.Parent == "" {
			visit(t)
		}
	}
}

// inFlight reports work that can still change the run without the human: a
// live running record that is not a command step, auto included, or an alive
// job (S17.6). It never counts the human/stuck record, so the liveness region
// does not flap.
func (c *runCtx) inFlight() bool {
	for _, id := range sortedIDs(c.in.Run.Steps) {
		if r := c.in.Run.Steps[id]; id != HumanStuckStep && r.State == state.StepRunning && r.Kind != model.StepKindCommand {
			return true
		}
	}
	for _, j := range c.in.Jobs {
		if c.in.JobAlive[j.ID] {
			return true
		}
	}
	return false
}

// readyOther reports a ready step other than human/stuck.
func (c *runCtx) readyOther() bool {
	return slices.ContainsFunc(c.ready, func(a Action) bool { return a.Step.ID != HumanStuckStep })
}

// waitingOther reports a wait line other than human/stuck's own question
// wait: a pending human/stuck must not clear the region by itself.
func (c *runCtx) waitingOther() bool {
	return slices.ContainsFunc(c.waiting, func(l string) bool { return !strings.HasPrefix(l, HumanStuckStep+":") })
}

// stuckHolds is the liveness stuck condition (S17.6): nothing other than
// human/stuck is ready, and nothing is waiting or nothing is in flight. The
// stuck -> ok guard is its exact negation, so the two never hold together.
func (c *runCtx) stuckHolds() bool {
	return !c.readyOther() && (!c.waitingOther() || !c.inFlight())
}

// The guards of the S17.5 main rows.
var (
	mngSizeOK = runGuard{Name: "size-check done; every leaf passes", Fn: func(c *runCtx) bool {
		return c.frontDone(StepSizeCheck) && c.sizeOK()
	}}
	mngApproved    = runGuard{Name: "In(plan.approved)", Fn: func(c *runCtx) bool { return c.active(statePlanApproved) }}
	mngBatchesDone = runGuard{Name: "batches done", Fn: func(c *runCtx) bool { return c.frontDone(StepBatches) }}
	// mngTopDone does not fire in a pass that adopts a plan: its guard reads
	// Input.Plan, which is still the old plan (the adopt effect lands after
	// the pass), and In(plan.approved), read from the macrostep's start. Else a
	// plan-adopted row below sends the run back to executing and it bounces
	// straight back to final in the same macrostep.
	mngTopDone = runGuard{Name: "every top-level task done; In(plan.approved); no plan adopted in this pass", Fn: func(c *runCtx) bool {
		return c.topDone() && c.active(statePlanApproved) && !c.adopting()
	}}
)

// mnaArchiveFront removes the size-check and batches records, as a drift
// does; the activity of the target runs them again.
var mnaArchiveFront = runAction{Name: "archive size-check and batches", Fn: func(c *runCtx) {
	for _, id := range []string{StepSizeCheck, StepBatches} {
		if c.in.Run.Steps[id] != nil {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: id, Remove: true})
		}
	}
}}

// The activities of the main region (S17.2).
var (
	mnaActChecking = runAction{Name: "size-check; task-<id>/replan for each failing leaf", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		if !c.frontDone(StepSizeCheck) {
			c.emit(c.auto(StepSizeCheck, StepSizeCheck, ""))
			return
		}
		c.replanOversize(func(model.TaskID) bool { return true })
	}}
	// mnaActReviewing waits on each running replan while the plan region
	// edits: the review is held for the replan (S8.7), and the wait line
	// keeps liveness from asking human/stuck while the replan runs.
	mnaActReviewing = runAction{Name: "wait on each running replan while In(plan.editing)", Fn: func(c *runCtx) {
		if !c.mainActive() || !c.active(statePlanEditing) {
			return
		}
		for _, id := range sortedIDs(c.in.Run.Steps) {
			if r := c.in.Run.Steps[id]; isTaskReplan(id) && r.State == state.StepRunning {
				c.wait(id + ": running")
			}
		}
	}}
	mnaActScheduling = runAction{Name: "batches", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		c.emit(c.auto(StepBatches, StepBatches, ""))
	}}
	mnaActExecuting = runAction{Name: "missing autos; replan of unstarted oversize leaves; item and parent activities", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		if !c.frontDone(StepSizeCheck) {
			c.emit(c.auto(StepSizeCheck, StepSizeCheck, ""))
		}
		if !c.frontDone(StepBatches) {
			c.emit(c.auto(StepBatches, StepBatches, ""))
		}
		c.replanOversize(func(id model.TaskID) bool { return !c.committed(id) && !c.hasWork(id) })
		c.schedule()
	}}
)

// runActivity is the activity of the run root: control steps (job stop and
// chase, agent chase) and pending-question waits, every pass, unchanged.
// Recorded exception of S17.2: these stay an activity in chart-1 because the
// job lifecycle (A2) is its own human-reviewed PR (roadmap §6.1); the D1
// chase rule already ignores a chase whose target is not running. The run
// chart builder sets it on the root.
//
// It also archives a running question about a review whose cause is gone
// (settledQuestion), so the human is not asked something that no longer
// matters.
var runActivity = runAction{Name: "control steps and question waits", Fn: func(c *runCtx) {
	c.control()
	c.questions()
	for _, id := range sortedIDs(c.in.Run.Steps) {
		if c.in.Run.Steps[id].State == state.StepRunning && c.settledQuestion(id) {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: id})
		}
	}
}}

// mainRegion adds the main region under the run root: main (initial
// planning), main.planning (checking, reviewing, scheduling) and
// main.executing, the S17.5 rows whose source is one of them, and their
// ignored pairs. main.final.reviewing, the target of the executing row, is
// built by finishRegion.
func mainRegion(b *chart.Spec[*runCtx]) {
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}

	b.AddState(chart.State[*runCtx]{ID: stateMain, Parent: runRoot, Kind: chart.Compound, Initial: stateMainPlanning})
	b.AddState(chart.State[*runCtx]{ID: stateMainPlanning, Parent: stateMain, Kind: chart.Compound, Initial: stateMainPlanningChecking,
		Entry: []runAction{phaseEntry(stateMainPlanning)}, Exit: []runAction{phaseExit(stateMainPlanning)}})
	b.AddState(chart.State[*runCtx]{ID: stateMainPlanningChecking, Parent: stateMainPlanning, Kind: chart.Atomic, Activity: mnaActChecking})
	b.AddState(chart.State[*runCtx]{ID: stateMainPlanningReviewing, Parent: stateMainPlanning, Kind: chart.Atomic, Activity: mnaActReviewing})
	b.AddState(chart.State[*runCtx]{ID: stateMainPlanningScheduling, Parent: stateMainPlanning, Kind: chart.Atomic, Activity: mnaActScheduling})
	b.AddState(chart.State[*runCtx]{ID: stateMainExecuting, Parent: stateMain, Kind: chart.Atomic, Activity: mnaActExecuting,
		Entry: []runAction{phaseEntry(stateMainExecuting)}, Exit: []runAction{phaseExit(stateMainExecuting)}})

	row(stateMainPlanningChecking, "", stateMainPlanningReviewing, mngSizeOK)
	row(stateMainPlanningReviewing, "", stateMainPlanningScheduling, mngApproved)
	row(stateMainPlanningScheduling, "", stateMainExecuting, mngBatchesDone)
	row(stateMainPlanning, EvPlanAdopted, stateMainPlanningChecking, runGuard{}, mnaArchiveFront)
	b.AddTransition(chart.Transition[*runCtx]{Source: stateMainExecuting, Event: EvPlanAdopted, Target: stateMainExecuting,
		Actions: []runAction{mnaArchiveFront}, Internal: true})
	row(stateMainExecuting, "", stateMainFinalReviewing, mngTopDone)

	// The plan region owns the edit events; emitted has no main row (S17.1).
	b.Ignore(stateMain, EvEditStepStarted, EvEditStepDone, EvPlanEdited, EvEmitted)
	b.Ignore(stateMainPlanning, EvStepDone)
	b.Ignore(stateMainExecuting, EvStepDone)
}

// The guards of the S17.6 liveness rows.
var (
	lvgStuck = runGuard{Name: "not In(main.finishing.dirty); nothing ready, and nothing waiting or nothing in flight", Fn: func(c *runCtx) bool {
		return !c.active(stateMainFinishingDirty) && c.stuckHolds()
	}}
	lvgClear = runGuard{Name: "a step other than human/stuck is ready, or something is waiting while something is in flight", Fn: func(c *runCtx) bool {
		return !c.stuckHolds()
	}}
	lvgAnswered = runGuard{Name: "human/stuck answered", Fn: func(c *runCtx) bool {
		return c.stepDone(HumanStuckStep, model.StatusAnswered)
	}}
)

// The actions of the liveness region.
var (
	lvaClearStuck = runAction{Name: "archive the running human/stuck; ledger " + stuckClearedText, Fn: func(c *runCtx) {
		if r := c.in.Run.Steps[HumanStuckStep]; r != nil && r.State == state.StepRunning {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: HumanStuckStep})
		}
		c.ledger(state.KindNote, HumanStuckStep, stuckClearedText)
	}}
	// lvaActStuck emits human/stuck with the reason result() builds. It
	// emits nothing once the stuck condition no longer holds (another step
	// became ready), so a pass that clears the region never asks the human.
	lvaActStuck = runAction{Name: "human/stuck", Fn: func(c *runCtx) {
		if !c.stuckHolds() {
			return
		}
		reason := c.stuckReason()
		if len(c.waiting) > 0 {
			reason = "no step is ready and nothing is running; blocked by: " + strings.Join(c.waiting, "; ")
		}
		c.emit(c.humanAction(HumanStuckStep, reason))
	}}
)

// livenessRegion adds the liveness region under the run root: ok (initial),
// stuck and done, the S17.6 rows and their ignored pairs.
func livenessRegion(b *chart.Spec[*runCtx]) {
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}
	b.AddState(chart.State[*runCtx]{ID: stateLiveness, Parent: runRoot, Kind: chart.Compound, Initial: stateLivenessOK})
	b.AddState(chart.State[*runCtx]{ID: stateLivenessOK, Parent: stateLiveness, Kind: chart.Atomic})
	b.AddState(chart.State[*runCtx]{ID: stateLivenessStuck, Parent: stateLiveness, Kind: chart.Atomic,
		Exit: []runAction{lvaClearStuck}, Activity: lvaActStuck})
	b.AddState(chart.State[*runCtx]{ID: stateLivenessDone, Parent: stateLiveness, Kind: chart.Final})

	row(stateLivenessOK, EvEmitted, stateLivenessStuck, lvgStuck)
	row(stateLivenessStuck, EvEmitted, stateLivenessOK, lvgClear)
	// The answer note is already in the ledger: done's recordAnswer writes it.
	row(stateLivenessStuck, EvStepDone, stateLivenessOK, lvgAnswered)
	row(stateLivenessOK, "", stateLivenessDone, plgInFinished)
	row(stateLivenessStuck, "", stateLivenessDone, plgInFinished)

	// plan-adopted is ignored outside main (S17.1).
	b.Ignore(stateLiveness, EvPlanAdopted)
	b.Ignore(stateLivenessOK, EvStepDone, EvEditStepStarted, EvEditStepDone, EvPlanEdited)
	b.Ignore(stateLivenessStuck, EvEditStepStarted, EvEditStepDone, EvPlanEdited)
	b.Ignore(stateLivenessDone, runEvents...)
}
