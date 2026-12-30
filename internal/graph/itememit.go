package graph

import (
	"fmt"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// writerActivity is the activity of a leaf in a writer phase (S17.7). It
// fires the item condition events while their condition holds (dispatch,
// context-cap, cap-again, step-lost), then emits for the phase the item is in
// after them: an undispatched leaf waits, a replanning leaf emits its replan,
// and a leaf in implementing, fixing, consulting or needs-human emits what
// writerStep() emits for its records (S17.7). The phase picks what the activity does;
// the records give the payload (the writer id, tier, resume, inputs and
// reason), as the old rules read them.
//
// A leaf that has writer work in the tree (hasWork: a live or archived
// writer record, or a BaseTree) is started. A started leaf proceeds whatever
// happens to its producers, the file holds of other leaves or its size
// verdict (S17.7, §3.3). For the plan review only
// a live writer record counts as started (D23): a replanned leaf back in
// pending waits for the review with its wait line (dispatchFacts). An
// unstarted leaf without a replan flag passes the dispatch gate on every
// pass, whatever its stored phase: dispatch can move it to implementing in
// memory while its step is held (a question's Blocks) or before the engine
// records it, and until it has work a later pass must still see the
// producers, the holds and the plan review (§3.3). An
// unstarted leaf that emits a step adds its files to c.held, so the leaves
// after it in scheduling order see the hold.
//
// Context-cap ruling (S17.7): the chart moves only an
// implementing leaf to needs-human on context-cap; fixing ignores it. A fix
// writer over the context cap still gets human/context-<id> from the fixing
// activity and stays in fixing. A human/context answer carries no
// task, so Apply never routes it: the item's answered row (items.go:68) is
// the only rule that moves the leaf on the answer.
func writerActivity(c *runCtx, id model.TaskID, t *plan.Task) {
	if c.committed(id) {
		return
	}
	gated := !c.hasWork(id) && c.item(id, t).Replan == ""
	if gated {
		f := c.dispatchFacts(id, t, false)
		if c.itemPhase(id) == PhasePending {
			c.fireItemEvent(id, t, EvDispatch, f)
		}
		if !guardDispatch.Fn(&applyCtx{facts: f}) {
			c.waitUndispatched(id, t)
			return
		}
	}
	c.fireWriterConditions(id, t)
	before := len(c.ready)
	switch ph := c.itemPhase(id); ph {
	case PhasePending:
		// Only a started leaf gets here, and dispatch moved it on; a
		// stored phase the dispatch row could not move emits nothing,
		// except the wait line of a leaf the plan review holds (D23).
		if c.dispatchFacts(id, t, true).PlanReviewing {
			c.waitPlanReview(id)
		}
	case PhaseReplanning:
		c.emitItemReplan(id, t)
	case PhaseImplementing, PhaseFixing, PhaseConsulting, PhaseNeedsHuman:
		c.emitWriterPhase(id, t)
	case PhaseChecking, PhaseReviewing, PhaseCommitting, PhaseCommitted:
		// The check phases are checkActivity's.
	}
	if gated && len(c.ready) > before {
		for _, f := range t.Files {
			c.held[f] = append(c.held[f], holder{TaskLabel(id), id})
		}
	}
}

// fireWriterConditions fires the condition events of a leaf past the
// dispatch gate, in order, each while its condition holds: dispatch (a
// started leaf back in pending passes every gate fact), then context-cap,
// cap-again, step-lost and answered, so a leaf dispatched in this pass can
// still hit a cap in it. A phase without a row for an event ignores it.
// While a step of the task runs, only dispatch can fire: the caps, the lost
// step and the answer read finished records, and the writer moves wait until
// nothing of the task runs.
func (c *runCtx) fireWriterConditions(id model.TaskID, t *plan.Task) {
	if c.itemPhase(id) == PhasePending {
		c.fireItemEvent(id, t, EvDispatch, c.dispatchFacts(id, t, c.hasWork(id)))
	}
	if len(c.runningTaskSteps(id)) > 0 {
		return
	}
	mv := c.nextWriterMove(id, t)
	if mv.human == HumanTaskStep("context", id) {
		c.fireItemEvent(id, t, EvContextCap, itemFacts{ContextOverCap: true})
	}
	if mv.capAgain {
		c.fireItemEvent(id, t, EvCapAgain, itemFacts{CapAgain: true})
	}
	if c.writerLost(id) {
		c.fireItemEvent(id, t, EvStepLost, itemFacts{})
	}
	// nextWriterMove returns a writer in needs-human only once the human
	// answered human/consultant-<id> or human/context-<id> after the cap hit.
	// A consulting leaf whose cap hit was answered by the human emits the
	// writer on that answer too, and the answer moves it to implementing.
	if ph := c.itemPhase(id); (ph == PhaseNeedsHuman || ph == PhaseConsulting) && mv.writer != "" {
		c.fireItemEvent(id, t, EvAnswered, itemFacts{Answered: true})
	}
}

// dispatchFacts computes the dispatch guard's facts for a leaf. A started
// leaf counts as passing every one of them (see writerActivity), except the
// plan review: for it, a leaf is started only while it has a live writer
// record (liveWriter). A replan archives the leaf's writer records, so its
// next implement is a fresh dispatch and waits for the review (D23).
func (c *runCtx) dispatchFacts(id model.TaskID, t *plan.Task, started bool) itemFacts {
	if started {
		return itemFacts{ProducersCommitted: true, SizeOK: true,
			PlanReviewing: c.active(statePlanReviewing) && !c.liveWriter(id)}
	}
	prod, _ := c.missingProducer(id, t, c.in.Plan.Deps())
	name, _ := c.sharedFile(id, t.Files, c.held)
	return itemFacts{
		ProducersCommitted: prod == "",
		FileHeld:           name != "",
		PlanReviewing:      c.active(statePlanReviewing),
		SizeOK:             c.leafSizeOK(id),
	}
}

// leafSizeOK reports that the leaf passes its size check: no failing verdict, as
// the size-check rule and replanOversize read them (in quick mode only the first leaf
// has one).
func (c *runCtx) leafSizeOK(id model.TaskID) bool {
	in := c.in
	if c.quick {
		v := in.QuickCheck
		leaves := in.Plan.Leaves()
		return v == nil || v.OK || len(leaves) == 0 || leaves[0] != id
	}
	v, has := in.LeafChecks[id]
	return !has || v.OK
}

// fireItemEvent fires the condition event ev at the leaf's item chart instance
// with facts and stores the phase it lands in. The condition rows have no
// actions, so only the phase changes; an item the engine has not recorded yet
// is created at its start tier only when its phase moves.
func (c *runCtx) fireItemEvent(id model.TaskID, t *plan.Task, ev string, facts itemFacts) {
	it := c.item(id, t)
	from := c.itemPhase(id)
	ac := &applyCtx{run: c.in.Run, cfg: c.in.Cfg, task: id, it: &it, from: from, files: t.Files, facts: facts}
	ac.step(ev)
	// A kernel error from the condition event is the only note it logs: it
	// reaches the ledger (condition events that do not apply log nothing).
	for _, le := range ac.events {
		c.effect(RunEffect{Kind: RunEffectLedger, Step: le.Step, Event: le})
	}
	if it.Phase == "" || ItemPhase(it.Phase) == from {
		return
	}
	if c.in.Run.Items == nil {
		c.in.Run.Items = map[model.TaskID]*state.ItemState{}
	}
	if stored := c.in.Run.Items[id]; stored != nil {
		stored.Phase = it.Phase
	} else {
		c.in.Run.Items[id] = &it
	}
}

// writerLost reports a writer or consultant step of the leaf that a chase
// stopped and the engine archived: its chase record is done with stopped and
// the step has no live record.
func (c *runCtx) writerLost(id model.TaskID) bool {
	pre := TaskStepPrefix(id)
	for _, sid := range sortedIDs(c.in.Run.Steps) {
		target, ok := ChaseTarget(sid)
		if !ok || !strings.HasPrefix(target, pre) || state.Archived(target) {
			continue
		}
		if !IsTaskWriterStep(target, id) && target != pre+"consultant" {
			continue
		}
		if r := c.in.Run.Steps[sid]; r.State == state.StepDone && r.Status == model.StatusStopped && c.rec(target) == nil {
			return true
		}
	}
	return false
}

// liveWriter reports a live (not archived) implement or fix record of the
// leaf. Unlike hasWork it ignores archived records and the BaseTree: a leaf
// whose writer records a replan archived has not started its next attempt.
func (c *runCtx) liveWriter(id model.TaskID) bool {
	for sid := range c.in.Run.Steps {
		if !state.Archived(sid) && IsTaskWriterStep(sid, id) {
			return true
		}
	}
	return false
}

// waitUndispatched records why an undispatched leaf waits: a producer that
// has not committed, a file another leaf holds, or the plan review (D23). A
// leaf that fails its size check gets no line: the main region emits its
// replan.
func (c *runCtx) waitUndispatched(id model.TaskID, t *plan.Task) {
	if prod, sym := c.missingProducer(id, t, c.in.Plan.Deps()); prod != "" {
		c.wait(fmt.Sprintf("task-%s: waits for task-%s (consumes %s)", id, prod, sym))
		return
	}
	if name, path := c.sharedFile(id, t.Files, c.held); name != "" {
		c.wait(fmt.Sprintf("task-%s: waits for %s (file %s in scope)", id, name, path))
		return
	}
	if c.active(statePlanReviewing) {
		c.waitPlanReview(id)
	}
}

// waitPlanReview writes the wait line of a leaf the plan review holds (D23).
func (c *runCtx) waitPlanReview(id model.TaskID) {
	c.wait(fmt.Sprintf("task-%s: waits for the plan review", id))
}

// emitItemReplan emits task-<id>/replan with the item's replan reason, or
// "consultant" when the flag is gone (S17.7).
func (c *runCtx) emitItemReplan(id model.TaskID, t *plan.Task) {
	reason := c.item(id, t).Replan
	if reason == "" {
		reason = "consultant"
	}
	a := c.agent(TaskStep(id, "replan"), model.RoleController, id, nil, 0, []model.Status{model.StatusReplanned})
	a.Step.Reason = reason
	c.emit(a)
}

// emitWriterPhase emits the next writer-side step of a dispatched leaf: a
// wait line for each running step of the task, else the move of
// nextWriterMove. When the latest writer finished and no failing result is
// current, the leaf's checks are next: the activity of the checking
// phase emits them. A replan that kept the plan
// (G56) sends a leaf with finished work back to pending, and dispatch then
// moves it to implementing, so this happens on a real path.
func (c *runCtx) emitWriterPhase(id model.TaskID, t *plan.Task) {
	if running := c.runningTaskSteps(id); len(running) > 0 {
		for _, sid := range running {
			c.wait(sid + ": running")
		}
		return
	}
	mv := c.nextWriterMove(id, t)
	switch {
	case mv.human != "":
		c.emit(c.humanAction(mv.human, mv.reason))
	case mv.consultant:
		a := c.agent(TaskStep(id, "consultant"), model.RolePlanConsultant, id, t.Files, 0, consultantStatus)
		a.Inputs = mv.inputs
		c.emit(a)
	case mv.replan:
		c.emitItemReplan(id, t)
	case mv.writer != "":
		a := c.writerStep(mv.writer, id, t, c.item(id, t), mv.resume, mv.reason, mv.inputs)
		if m := c.resumedModel(id, mv.resume); m != "" {
			// A resumed fix continues the writer's session: print the
			// model that session runs, not the fixer rung's.
			a.Step.Model = m
		}
		c.emit(a)
	case mv.checks:
		checkActivity(c, id, t)
	}
}

// resumedModel returns the recorded model of the leaf's writer record
// (implement or fix, live or archived) whose AgentID is agent, the first by
// step id; "" when agent is empty or no such record has a model.
func (c *runCtx) resumedModel(id model.TaskID, agent string) string {
	if agent == "" {
		return ""
	}
	for _, sid := range sortedIDs(c.in.Run.Steps) {
		if r := c.in.Run.Steps[sid]; IsTaskWriterStep(sid, id) && r.AgentID == agent && r.Model != "" {
			return r.Model
		}
	}
	return ""
}

// runningTaskSteps lists, by id, the running steps of the task other than
// command steps (a command step's job has its own wait line).
func (c *runCtx) runningTaskSteps(id model.TaskID) []string {
	pre := TaskStepPrefix(id)
	var out []string
	for _, sid := range sortedIDs(c.in.Run.Steps) {
		if r := c.in.Run.Steps[sid]; strings.HasPrefix(sid, pre) && r.State == state.StepRunning && r.Kind != model.StepKindCommand {
			out = append(out, sid)
		}
	}
	return out
}

// writerMove is the writer-side step the records ask for next: a writer
// (implement or fix) with its resume value, reason and inputs, the
// consultant, a replan, or a human step. capAgain marks a human/consultant
// step for a cap hit after guidance or a human answer. checks marks a latest
// writer that finished with no failing result current: the leaf's checks
// are next. The zero value asks for nothing.
type writerMove struct {
	writer, resume, reason string
	inputs                 []string
	consultant, replan     bool
	human                  string
	capAgain, checks       bool
}

// nextWriterMove reads the leaf's records after its replan and running checks,
// in this order: a consultant result no older than the
// latest writer, then a human answer after the latest writer's cap hit,
// then the latest writer's status.
func (c *runCtx) nextWriterMove(id model.TaskID, t *plan.Task) writerMove {
	pre := TaskStepPrefix(id)
	it := c.item(id, t)
	wr := c.latestWriter(pre)
	hid := HumanTaskStep("consultant", id)
	if cons := c.rec(pre + "consultant"); cons != nil && cons.State == state.StepDone && (wr == nil || !wr.Ended.After(cons.Ended)) {
		switch {
		case cons.Status == model.StatusGuidance:
			return writerMove{writer: pre + "implement", inputs: []string{cons.Report}}
		case cons.Status == model.StatusNeedsHuman:
			if h := c.rec(hid); h != nil && h.State == state.StepDone && !cons.Ended.After(h.Ended) {
				return writerMove{writer: pre + "implement", inputs: nonEmpty(cons.Report, h.Report)}
			}
			return writerMove{human: hid, reason: "the plan consultant needs a human decision: " + cons.Report}
		case cons.Status == model.StatusReplan:
			// A replan that changes the plan archives the consultant's
			// record. One that kept it answered nothing: the human decides,
			// since the same replan would come back without end (S17.7).
			rp := c.rec(pre + "replan")
			if rp == nil || rp.State != state.StepDone || cons.Ended.After(rp.Ended) {
				return writerMove{replan: true}
			}
			if h := c.rec(hid); h != nil && h.State == state.StepDone && !rp.Ended.After(h.Ended) {
				return writerMove{writer: pre + "implement", inputs: nonEmpty(cons.Report, h.Report)}
			}
			return writerMove{human: hid, reason: "the plan consultant asked for a replan and the replan kept the plan: " + cons.Report}
		}
	}
	if h := c.rec(hid); wr != nil && h != nil && h.State == state.StepDone && h.Ended.After(wr.Ended) {
		// A human answer after the cap hit acts as guidance: one more
		// fresh writer with the answer as input.
		return writerMove{writer: pre + "implement", inputs: nonEmpty(h.Report)}
	}
	if wr == nil {
		return writerMove{writer: pre + "implement"}
	}
	switch st := wr.Status; {
	case st == model.StatusDone || st == model.StatusDoneWithConcerns:
		if inputs, failed := c.failedResult(id, wr); failed {
			return c.fixMove(id, t, it, inputs)
		}
		return writerMove{checks: true}
	case st == model.StatusBlockedReasoning:
		if c.noRung(wr, t, it) {
			return c.capMove(id, nil, capHitAgain(id))
		}
		return writerMove{writer: wr.ID, inputs: c.findings(id, wr)}
	case st == model.StatusBlockedDesign:
		return c.capMove(id, nil, "the writer reported a design block again after guidance on task "+string(id))
	case st == model.StatusBlockedContext || st == model.StatusNeedsContext:
		if it.ContextRounds > c.in.Cfg.Thresholds.MaxContextRounds {
			h := c.rec(HumanTaskStep("context", id))
			if h == nil || h.State != state.StepDone || h.Ended.Before(wr.Ended) {
				return writerMove{human: HumanTaskStep("context", id),
					reason: "the brief still lacks context after " + fmt.Sprint(it.ContextRounds) + " rounds"}
			}
		}
		return writerMove{writer: wr.ID, reason: "add context to brief", inputs: c.findings(id, wr)}
	}
	return writerMove{}
}

// failedResult returns the inputs of a fix round when the leaf's current
// result after its latest writer failed, read as the check rows read it: the failed
// code check's log, else the failed review's report. A failed result that went
// stale only after a fix or consultant step for it started and was archived
// (stopped by a chase or dropped by a plan edit) still counts, so the lost
// step runs again and any edits it made reach the promote check.
func (c *runCtx) failedResult(id model.TaskID, wr *state.StepRecord) ([]string, bool) {
	pre := TaskStepPrefix(id)
	cc := c.rec(pre + "code-check")
	if cc == nil || !c.isDone(cc.ID) || superseded(cc, wr) {
		return nil, false
	}
	if cc.Status == model.StatusFail {
		if c.current(cc.ID) || c.fixLostAfter(id, cc.Ended) {
			return c.logInputs(cc), true
		}
		return nil, false
	}
	if cc.Status != model.StatusPass {
		return nil, false
	}
	rv := c.rec(pre + "review")
	if rv == nil || !c.isDone(rv.ID) || superseded(rv, wr) || rv.Status != model.StatusFail {
		return nil, false
	}
	if (c.current(cc.ID) && c.current(rv.ID)) || c.fixLostAfter(id, rv.Ended) {
		return []string{rv.Report}, true
	}
	return nil, false
}

// fixLostAfter reports a fix or consultant step of leaf id that was archived
// while running after since (stopped by a chase or dropped by a plan edit)
// and has no live record now.
func (c *runCtx) fixLostAfter(id model.TaskID, since time.Time) bool {
	pre := TaskStepPrefix(id)
	for k, r := range c.in.Run.Steps {
		if r == nil || !state.Archived(k) || r.State != state.StepStale || !r.Ended.After(since) {
			continue
		}
		step := state.Unarchived(k)
		if (strings.HasPrefix(step, pre+"fix-") || step == pre+"consultant") && c.rec(step) == nil {
			return true
		}
	}
	return false
}

// fixMove is the next fix round, or a cap hit when the fixer ladder or the
// round cap is spent (S17.7). A fix resumes the last writer
// while it ran at the same tier and the item is in its first two rounds.
func (c *runCtx) fixMove(id model.TaskID, t *plan.Task, it state.ItemState, inputs []string) writerMove {
	if it.Tier >= len(c.in.Cfg.Ladder(model.RoleFixer, t.Files)) || it.Rounds > c.in.Cfg.Thresholds.MaxFixRounds {
		return c.capMove(id, inputs, capHitAgain(id))
	}
	resume := ""
	if c.in.Cfg.Capabilities.Resume && it.LastWriter != "" && it.LastWriterTier == it.Tier && it.Rounds <= 2 {
		resume = it.LastWriter
	}
	return writerMove{writer: TaskFixStep(id, max(it.Rounds, 1)), resume: resume, inputs: inputs}
}

// capMove handles a spent ladder or round cap: the first
// hit goes to the consultant; a hit after the consultant gave guidance, or
// after a human answered, goes to the human with again as the reason. While
// that human question is open its record runs, and the leaf waits for the
// answer (S17.7, needs-human): it never goes back to the consultant.
func (c *runCtx) capMove(id model.TaskID, inputs []string, again string) writerMove {
	cons := c.rec(TaskStep(id, "consultant"))
	h := c.rec(HumanTaskStep("consultant", id))
	if (cons != nil && cons.State == state.StepDone && cons.Status == model.StatusGuidance) || (h != nil && (h.State == state.StepDone || h.State == state.StepRunning)) {
		return writerMove{human: HumanTaskStep("consultant", id), reason: again, capAgain: true}
	}
	return writerMove{consultant: true, inputs: inputs}
}
