package graph

import (
	"fmt"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// legacyMinorSummary is the summary of a finding entry recovery creates for a
// report that MinorFindings lists in a run without a finding ledger.
const legacyMinorSummary = "open minor finding recorded before the finding ledger"

// Recover rebuilds the chart of a run that has none (a schema-1 run, or
// records a test edited by hand; S17.8, D6, D29). It derives each region's
// state from the records with the rules of the run chart, and it is the
// only code that still derives state from records:
//
//   - item phases: PhaseOf per leaf, except that a leaf whose ladder or round
//     cap is spent after its last result is consulting, as the item chart's
//     cap rows send it there; parent phases: parentPhaseOf, with Rounds the
//     parent's fix records (plus the round to run while fixing waits for its
//     next fix). Both overwrite a stored phase, since Apply and ApplyParent
//     store phases while the run has no chart;
//   - main: the first unmet step of the chain (recoverMain);
//   - plan, planfile, plancommit and liveness by their guards (recoverPlan);
//   - Seen: every done record and the running replan steps, so no old record
//     fires step-done or edit-step-started; Review.Round = PlanReviews;
//   - a run with MinorFindings and no finding ledger gets one open minor
//     entry per listed report (id <report>#legacy). Waves stays as stored.
//
// It writes the phases and the legacy entries into in.Run and returns the
// chart; it runs no action and returns no effect. The pass that called it
// settles the chart and passes the returned Seen to FactEvents. Without a
// run, a plan or a config it returns nil and changes nothing (the chart pass
// never calls it then: the prelude answers first). A fresh run (no record and
// no run-level state) also gives nil, so the pass starts from Initial and its
// entry actions log the phase.
//
// A replan running while the plan review has not passed stays out of
// Seen.ReplanSteps and plan recovers to its review state (S17.8, a2dc4ad):
// the first pass fires edit-step-started, and the interrupt row marks the
// episode and archives a running plan review. Chart.Entered holds Now for
// each active main state whose entry logs its phase; no ledger line is
// written.
func Recover(in Input) *state.ChartState {
	run := in.Run
	if run == nil || in.Plan == nil || in.Cfg == nil || freshRun(run) {
		return nil
	}
	c := &runCtx{walker: newWalker(in), chart: &state.ChartState{}}
	recoverItems(c)
	recoverLegacyMinors(run)

	cs := &state.ChartState{Seen: factSeen(in)}
	mainSt := recoverMain(c)
	finished := mainSt == stateMainFinished
	planSt, review, interrupt := recoverPlan(c, finished, len(cs.Seen.ReplanSteps) > 0)
	if interrupt {
		cs.Seen.ReplanSteps = nil
	}
	cs.Review = review
	for _, st := range []string{stateMainPlanning, stateMainExecuting, stateMainFinal, stateMainGates, stateMainFinishing, stateMainFinished} {
		if chart.In([]string{mainSt}, st) {
			cs.Entered = map[string]time.Time{st: in.Now}
		}
	}
	planfile, plancommit, liveness := statePlanfileValid, statePlancommitOK, stateLivenessOK
	switch {
	case finished:
		planfile, plancommit, liveness = statePlanfileDone, statePlancommitDone, stateLivenessDone
	default:
		if c.liveKnownInvalid() {
			planfile = statePlanfileInvalid
		}
		if _, failed := run.AutoFailures[PlanCommitStep]; failed {
			plancommit = statePlancommitFailed
		}
		// finishing.dirty owns the running human/stuck it asked (S17.6).
		if r := run.Steps[HumanStuckStep]; r != nil && r.State == state.StepRunning && mainSt != stateMainFinishingDirty {
			liveness = stateLivenessStuck
		}
	}
	cs.Config = []string{mainSt, planSt, planfile, plancommit, liveness}
	slices.Sort(cs.Config)
	return cs
}

// freshRun reports a run with no record and no run-level state: nothing to
// recover, the chart starts from Initial.
func freshRun(run *state.RunState) bool {
	return len(run.Steps) == 0 && len(run.Items) == 0 && len(run.Findings) == 0 && len(run.MinorFindings) == 0 &&
		len(run.AutoFailures) == 0 && run.FixWaves == 0 && run.PlanReviews == 0
}

// recoverItems writes the recovered phase of every leaf and parent of the
// plan into its item state. A leaf or parent with no item state gets one only
// when its phase is not the default (pending, waiting): a new leaf state
// starts at its start tier, as the walker reads a missing one.
func recoverItems(c *runCtx) {
	in := c.in
	for _, id := range in.Plan.Order {
		t := in.Plan.Tasks[id]
		if t == nil || len(t.Children) > 0 {
			continue
		}
		ph := recoverLeafPhase(c, id, t)
		it := in.Run.Items[id]
		if it == nil {
			if ph == PhasePending {
				continue
			}
			fresh := c.item(id, t)
			it = &fresh
			if in.Run.Items == nil {
				in.Run.Items = map[model.TaskID]*state.ItemState{}
			}
			in.Run.Items[id] = it
		}
		it.Phase = string(ph)
	}
	// parentPhaseOf recurses into child parents itself, so plan order is
	// enough.
	for _, id := range in.Plan.Order {
		t := in.Plan.Tasks[id]
		if t == nil || len(t.Children) == 0 {
			continue
		}
		ph := parentPhaseOf(in, t)
		rounds := parentRounds(in.Run, t.ID, ph)
		it := in.Run.Items[id]
		if it == nil {
			if ph == ParentWaiting && rounds == 0 {
				continue
			}
			it = itemOf(in.Run, id)
		}
		it.Phase, it.Rounds = ph, rounds
	}
}

// parentRounds is a parent's Rounds as the parent chart keeps it: the fix
// records, plus one while fixing waits to emit its next fix (paRound counts
// the round to run when it enters fixing).
func parentRounds(run *state.RunState, id model.TaskID, phase string) int {
	pre := ParentStepPrefix(id)
	n := 0
	for run.Steps[fmt.Sprintf("%sfix-%d", pre, n+1)] != nil {
		n++
	}
	if phase == ParentFixing {
		if last := run.Steps[fmt.Sprintf("%sfix-%d", pre, n)]; n == 0 || last.State != state.StepRunning {
			n++
		}
	}
	return n
}

// recoverLeafPhase is PhaseOf, except for the four item rows that send a
// spent cap to consulting: a writer blocked for reasoning with no rung left
// (implementing and fixing), and a failed code check or review with no fix
// round left. PhaseOf reports the writer phase or fixing for those; the
// stored counters already hold Apply's changes, so the caps are read as
// the noRung() and the fix-round rule read them.
func recoverLeafPhase(c *runCtx, id model.TaskID, t *plan.Task) ItemPhase {
	run := c.in.Run
	ph := PhaseOf(run, id)
	if ph != PhaseImplementing && ph != PhaseFixing {
		return ph
	}
	latest, part, running := latestTaskRecord(run, id)
	if running || latest == nil {
		return ph
	}
	it := c.item(id, t)
	writer := part == "implement" || part == "fix"
	switch {
	case writer && latest.Status == model.StatusBlockedReasoning:
		if it.Tier >= len(c.in.Cfg.Ladder(writerRole(latest.ID), t.Files)) {
			return PhaseConsulting
		}
	case (part == "code-check" || part == "review") && latest.Status == model.StatusFail:
		if it.Tier >= len(c.in.Cfg.Ladder(model.RoleFixer, t.Files)) || it.Rounds > c.in.Cfg.Thresholds.MaxFixRounds {
			return PhaseConsulting
		}
	}
	return ph
}

// latestTaskRecord returns the task's record PhaseOf reads: running is set
// when a step of the task runs; else latest is the finished step that ended
// last, with its part.
func latestTaskRecord(run *state.RunState, task model.TaskID) (latest *state.StepRecord, part string, running bool) {
	for _, id := range sortedIDs(run.Steps) {
		r := run.Steps[id]
		t, p, ok := stepPart(r)
		if !ok || t != task {
			continue
		}
		if r.State == state.StepRunning {
			return nil, p, true
		}
		if r.State == state.StepDone && (latest == nil || !r.Ended.Before(latest.Ended)) {
			latest, part = r, p
		}
	}
	return latest, part, false
}

// recoverLegacyMinors gives a run whose finding ledger is empty one open minor
// entry per report MinorFindings lists, so the minors stay open (F42).
func recoverLegacyMinors(run *state.RunState) {
	if len(run.Findings) > 0 || len(run.MinorFindings) == 0 {
		return
	}
	for _, p := range run.MinorFindings {
		run.Findings = append(run.Findings, state.Finding{ID: p + "#legacy", Severity: string(report.SeverityMinor),
			Report: p, Summary: legacyMinorSummary, State: state.FindingOpen})
	}
}

// recoverMain returns the main leaf of the run chart: the first unmet
// step of size check, plan review, batches and tasks, then the final stage.
func recoverMain(c *runCtx) string {
	switch {
	case c.isDone(StepFinish):
		return stateMainFinished
	case !recoverSizeOK(c):
		return stateMainPlanningChecking
	case !recoverPlanPassed(c):
		return stateMainPlanningReviewing
	case !c.isDone(StepBatches):
		return stateMainPlanningScheduling
	case !recoverTopDone(c):
		return stateMainExecuting
	}
	return recoverFinal(c)
}

// recoverSizeOK is the size-check rule: the size check is done and no
// leaf of the plan fails its verdict (in quick mode, the quick verdict of a
// plan with leaves).
func recoverSizeOK(c *runCtx) bool {
	in := c.in
	if !c.isDone(StepSizeCheck) {
		return false
	}
	if c.quick {
		v := in.QuickCheck
		return v == nil || v.OK || len(in.Plan.Leaves()) == 0
	}
	for _, id := range in.Plan.Leaves() {
		if v, has := in.LeafChecks[id]; has && !v.OK {
			return false
		}
	}
	return true
}

// recoverPlanPassed is the finished plan review: it passed, it fixed the
// plan in its second round, or a human answered after it asked for one.
func recoverPlanPassed(c *runCtx) bool {
	r := c.rec(PlanReviewStep)
	if r == nil || r.State != state.StepDone {
		return false
	}
	switch {
	case r.Status == model.StatusPass:
		return true
	case r.Status == model.StatusFixed:
		// A fixed review counts as passed under [review] plan = never, at the
		// round cap, or while a bookkeeping or prose fix is pending (plgSkipReview,
		// plgFixCap, plgFixNoReReview). Once that fix is adopted, reviewFix reads
		// ChangeNone, so recovery runs one more plan review: state keeps no change kind.
		if c.in.Run.PlanReviews >= planReviewCap || c.planReviewMode() == config.PlanReviewNever {
			return true
		}
		return c.adoptsWithoutReview(c.reviewFix())
	case r.Status == model.StatusNeedsHuman:
		h := c.rec(HumanPlanReviewStep)
		return h != nil && h.State == state.StepDone && !r.Ended.After(h.Ended)
	}
	return false
}

// recoverTopDone reports every top-level task done with the recovered
// phases: a leaf committed, a parent committed.
func recoverTopDone(c *runCtx) bool {
	p := c.in.Plan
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

// recoverFinal maps the final stage to a main leaf:
//
//   - the next wave runs: final.fixing;
//   - a final review is not current: final.reviewing;
//   - open findings: the escalation of the wave rule (the ceiling without a
//     later answer, or a last wave that ended not done without an answer
//     after it) is final.escalated while human/fix-waves is asked, and
//     final.reviewing while it is not yet (the settle enters escalated by a
//     row, so its entry writes the question); a wave the human granted at
//     the ceiling is final.fixing (the ceiling row would escalate again);
//     any other wave is final.reviewing, whose settle starts it and records
//     its input;
//   - waves not committed: final.committing;
//   - a gate not current: gates; a failed gate as open findings above, with
//     gates in place of final.reviewing;
//   - else finishing.dirty with dirty paths, finishing.ready without.
func recoverFinal(c *runCtx) string {
	run := c.in.Run
	if r := c.rec(FinalFixStep(fmt.Sprint(run.FixWaves + 1))); r != nil && r.State == state.StepRunning {
		return stateMainFinalFixing
	}
	fixEnd := c.lastFixEnd()
	failed := false
	for _, id := range c.finalReviews() {
		if !c.finalCurrent(id, fixEnd) {
			return stateMainFinalReviewing
		}
		if c.rec(id).Status == model.StatusFail {
			failed = true
		}
	}
	// minorReports, not MinorFindings: a wave that edited nothing leaves its
	// minors open in the ledger only (R7), and its wave rule must still run.
	if failed || len(minorReports(run)) > 0 {
		return recoverWave(c, fixEnd, stateMainFinalReviewing)
	}
	if len(PendingWaves(run)) > 0 {
		return stateMainFinalCommitting
	}
	red := false
	for _, g := range c.gates() {
		id := GateStep(g.Name)
		if !c.finalCurrent(id, fixEnd) {
			return stateMainGates
		}
		switch st := c.rec(id).Status; {
		case st == model.StatusFail:
			red = true
		case st != model.StatusPass:
			return stateMainGates
		}
	}
	if red {
		return recoverWave(c, fixEnd, stateMainGates)
	}
	if len(c.in.DirtyPaths) > 0 {
		return stateMainFinishingDirty
	}
	return stateMainFinishingReady
}

// recoverWave places main for a due wave as the wave rule decides it; from
// is the state whose rows start the wave or escalate.
func recoverWave(c *runCtx, fixEnd time.Time, from string) string {
	run := c.in.Run
	atCeiling := run.FixWaves >= c.in.Cfg.Thresholds.MaxFixWaves
	escalate := atCeiling && !c.answeredAfter(HumanFixWavesStep, fixEnd)
	h := c.rec(HumanFixWavesStep)
	if r := c.rec(FinalFixStep(fmt.Sprint(run.FixWaves + 1))); r != nil && r.State == state.StepDone && !fixDone(r) {
		if h == nil || h.State != state.StepDone || !h.Ended.After(r.Ended) {
			escalate = true
		}
	}
	switch {
	case escalate && h != nil && h.State == state.StepRunning:
		return stateMainFinalEscalated
	case escalate:
		return from
	case atCeiling:
		return stateMainFinalFixing
	}
	return from
}

// recoverPlan returns the plan leaf and the review episode, and whether the
// running replans interrupt the review (the caller then leaves them out of
// Seen.ReplanSteps). A replan that runs while the plan review has not passed
// recovers to the review state, so the first pass fires edit-step-started
// and the reviewing -> editing row interrupts the episode (S17.8, a2dc4ad).
// Any other running replan is plan.editing (only editing reacts to its
// edit-step-done). Then: a passed review is approved; no plan-review record
// is unreviewed (the settle starts episode 1 once main reaches
// planning.reviewing); a review that asked for a human, not yet answered, is
// reviewing.human; else reviewing.agent. Episode is 1 once a plan-review
// record exists; Round is PlanReviews, the run-wide count.
func recoverPlan(c *runCtx, finished, replanning bool) (string, state.ReviewEpisode, bool) {
	r := c.rec(PlanReviewStep)
	ep := state.ReviewEpisode{Round: c.in.Run.PlanReviews}
	if r != nil {
		ep.Episode = 1
	}
	passed := recoverPlanPassed(c)
	review := statePlanAgent
	if r != nil && r.State == state.StepDone && r.Status == model.StatusNeedsHuman {
		review = statePlanHuman
	}
	switch {
	case finished:
		return statePlanDone, ep, false
	case replanning && r != nil && !passed:
		return review, ep, true
	case replanning:
		return statePlanEditing, ep, false
	case passed:
		return statePlanApproved, ep, false
	case r == nil:
		return statePlanUnrev, ep, false
	}
	return review, ep, false
}
