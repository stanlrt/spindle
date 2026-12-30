package graph

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// checkActivity is the activity of a leaf in a check phase (S17.7). It fires
// check-stale and review-stale while the leaf's code check or review result
// is stale (level, S17.3), then emits what the check rows and the fix-round rule
// emit for the leaf's records: the code check (CodeCheckCmd), the review,
// a fix round or its cap hit, or the commit.
//
// It decides from the records, not from the stored phase: a replan that
// kept the plan (G56) sends a leaf with a finished writer back to pending,
// dispatch moves it to implementing, and writerActivity then hands it here.
// So it reads the records
// of the task, then the writer-side move; only when the latest writer
// finished with no failing result current are the checks next. Any other
// move is the writer side's, which emitWriterPhase emits.
func checkActivity(c *runCtx, id model.TaskID, t *plan.Task) {
	if c.committed(id) {
		return
	}
	c.fireCheckConditions(id, t)
	if c.item(id, t).Replan != "" {
		c.emitItemReplan(id, t)
		return
	}
	if running := c.runningTaskSteps(id); len(running) > 0 {
		for _, sid := range running {
			c.wait(sid + ": running")
		}
		return
	}
	if !c.nextWriterMove(id, t).checks {
		c.emitWriterPhase(id, t)
		return
	}
	c.emitChecks(id, t)
}

// fireCheckConditions fires check-stale while the code check is stale, then
// review-stale while the review is stale. A phase without a row for one
// ignores it: check-stale moves reviewing and committing to checking, and
// review-stale moves committing to reviewing.
func (c *runCtx) fireCheckConditions(id model.TaskID, t *plan.Task) {
	pre := TaskStepPrefix(id)
	wr := c.latestWriter(pre)
	if c.resultStale(pre+"code-check", wr) {
		c.fireItemEvent(id, t, EvCheckStale, itemFacts{})
	}
	if c.resultStale(pre+"review", wr) {
		c.fireItemEvent(id, t, EvReviewStale, itemFacts{})
	}
	if c.checkLost(id) {
		c.fireItemEvent(id, t, EvStepLost, itemFacts{})
	}
}

// checkLost reports a review or code-check step of the leaf that a chase
// stopped and the engine archived: its chase record is done with stopped and
// the step has no live record, as writerLost reads a writer. The step-lost
// rows of checking and reviewing are self-transitions; the activity then
// emits the step again from the records.
func (c *runCtx) checkLost(id model.TaskID) bool {
	for _, target := range []string{TaskStep(id, "review"), TaskStep(id, "code-check")} {
		if r := c.rec(ChaseStep(target)); r != nil && r.State == state.StepDone && r.Status == model.StatusStopped && c.rec(target) == nil {
			return true
		}
	}
	return false
}

// resultStale reports a finished result that is stale: its stamp is stale,
// or a writer finished after it.
func (c *runCtx) resultStale(id string, wr *state.StepRecord) bool {
	r := c.rec(id)
	if r == nil || r.State != state.StepDone {
		return false
	}
	return c.in.Stale[id] || (wr != nil && superseded(r, wr))
}

// emitChecks emits the next check step of a leaf whose latest writer
// finished and has no failing result current,
// check until it is current and passed, then the review until it is current
// and passed, then the commit. A failing current result is a fix round,
// which nextWriterMove has already chosen. While a running writer step has
// a file in the code check's scope (checkScope), it issues no new code check
// and adds a wait line instead, as emitParentCheck does: the check runs on
// the first pass after that writer ends. runningWriterOn does not skip the
// task's own writers; none runs here, since emitChecks runs only after the
// task's latest writer finished.
func (c *runCtx) emitChecks(id model.TaskID, t *plan.Task) {
	pre := TaskStepPrefix(id)
	wr := c.latestWriter(pre)
	review := c.agent(pre+"review", model.RoleTaskReviewer, id, t.Files, 0, reviewStatuses)
	cc := c.rec(pre + "code-check")
	if cc == nil || !c.current(cc.ID) || superseded(cc, wr) || cc.Status != model.StatusPass {
		if cc == nil || cc.State != state.StepRunning {
			if step, path := c.runningWriterOn(checkScope(t.Test, t.Files)); step != "" {
				c.wait(fmt.Sprintf("task-%s: code-check waits for %s (file %s in scope)", id, step, path))
				return
			}
		}
		c.emit(c.command(pre+"code-check", id, CodeCheckCmd(c.in.Cfg, t)))
		return
	}
	rv := c.rec(pre + "review")
	if rv == nil || !c.current(rv.ID) || superseded(rv, wr) {
		c.emitReview(review, wr.Ended, HumanTaskStep("review", id))
		return
	}
	if rv.Status == model.StatusPass || rv.Status == model.StatusPassMinor {
		c.emit(c.auto(pre+"commit", "commit", id))
		return
	}
	c.emit(review)
}

// parentActivity is the activity of a parent task (S17.7, D35). It fills
// the parent facts and fires the condition events while their condition
// holds: children-done while every child is done, children-pending while a
// leaf of the subtree is not committed, and check-stale while the parent's
// check is stale. Then it emits for the phase the parent is in: checking
// emits parent-<id>/check (ParentCheckCmd) while it is not current, fixing
// emits parent-<id>/fix-<n> or waits on a shared file, committing emits
// parent-<id>/commit, and needs-human emits human/parent-<id>, with the
// payloads from the records.
//
// schedule visits children before their parent, so a child parent's stored
// phase is already this pass's.
func parentActivity(c *runCtx, p *plan.Task) {
	f := parentFacts{IntegrationTest: p.IntegrationTest != "", LeafPending: c.leafPending(p)}
	if c.childrenDone(p) {
		c.fireParent(p, EvChildrenDone, f)
	}
	if f.LeafPending {
		from, to := c.fireParent(p, EvChildrenPending, f)
		check := c.rec(ParentStep(p.ID, "check"))
		if from != to && check != nil && check.State == state.StepRunning {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: check.ID})
		}
	}
	if c.parentCheckStale(p) {
		c.fireParent(p, EvCheckStale, f)
	}
	if c.parentPhase(p.ID) == ParentChecking {
		if r := c.rec(ParentStep(p.ID, "check")); c.parentCheckCurrent(p, r) && (r.Status == model.StatusPass || r.Status == model.StatusFail) {
			// A current result that no step-done moved on: the check
			// went stale and back to its stamped tree with no new record.
			// Its row decides now.
			c.fireParentRec(p, EvStepDone, f, r)
		}
	}
	switch c.parentPhase(p.ID) {
	case ParentChecking:
		c.emitParentCheck(p)
	case ParentFixing:
		c.emitParentFix(p)
	case ParentCommitting:
		c.emitParentCommit(p)
	case ParentNeedsHuman:
		nfix, _ := parentFixRecords(c.in.Run.Steps, p.ID)
		c.emit(c.humanAction(HumanTaskStep("parent", p.ID), fmt.Sprintf("parent %s check still fails after %d fixes", p.ID, nfix)))
	}
}

// parentPhase returns a parent's stored phase; none is waiting.
func (c *runCtx) parentPhase(id model.TaskID) string {
	if it := c.in.Run.Items[id]; it != nil && it.Phase != "" {
		return it.Phase
	}
	return ParentWaiting
}

// fireParent fires ev at the parent's chart instance with facts f and
// stores the phase it lands in, with Rounds (a row's action may count one). It returns the phase before and after. A
// parent with no item state gets one only when its phase moves. The
// condition rows log nothing.
func (c *runCtx) fireParent(p *plan.Task, ev string, f parentFacts) (from, to string) {
	return c.fireParentRec(p, ev, f, nil)
}

// fireParentRec is fireParent with r as the finished record the guards read.
func (c *runCtx) fireParentRec(p *plan.Task, ev string, f parentFacts, r *state.StepRecord) (from, to string) {
	var it state.ItemState
	if stored := c.in.Run.Items[p.ID]; stored != nil {
		it = *stored
	}
	from = c.parentPhase(p.ID)
	pc := &parentCtx{applyCtx: &applyCtx{run: c.in.Run, rec: r, cfg: c.in.Cfg, task: p.ID, it: &it}, parent: f}
	pc.fire(ev)
	if it.Phase == "" || it.Phase == from {
		return from, from
	}
	stored := itemOf(c.in.Run, p.ID)
	stored.Phase, stored.Rounds = it.Phase, it.Rounds
	return from, it.Phase
}

// childrenDone reports that every child is done: a leaf has committed, a
// parent's stored phase is committed. A child missing from the plan is not
// done.
func (c *runCtx) childrenDone(p *plan.Task) bool {
	for _, cid := range p.Children {
		t := c.in.Plan.Tasks[cid]
		switch {
		case t == nil:
			return false
		case len(t.Children) == 0:
			if !c.committed(cid) {
				return false
			}
		case c.parentPhase(cid) != ParentCommitted:
			return false
		}
	}
	return true
}

// leafPending reports a leaf of p's subtree that is not committed. A child
// missing from the plan counts as pending.
func (c *runCtx) leafPending(p *plan.Task) bool {
	for _, cid := range p.Children {
		t := c.in.Plan.Tasks[cid]
		switch {
		case t == nil:
			return true
		case len(t.Children) == 0:
			if !c.committed(cid) {
				return true
			}
		case c.leafPending(t):
			return true
		}
	}
	return false
}

// parentCheckStale reports a finished parent check whose stamp is stale. A
// check the human accepted after it ended is not judged again, as
// the parent rows reads the accept before staleness; nor is one while a parent
// fix runs.
func (c *runCtx) parentCheckStale(p *plan.Task) bool {
	r := c.rec(ParentStep(p.ID, "check"))
	if r == nil || r.State != state.StepDone || !c.in.Stale[r.ID] {
		return false
	}
	if _, lastFix := parentFixRecords(c.in.Run.Steps, p.ID); lastFix != nil && lastFix.State == state.StepRunning {
		return false
	}
	h := c.rec(HumanTaskStep("parent", p.ID))
	accepted := h != nil && h.Accept && h.State == state.StepDone && h.Status == model.StatusAnswered && h.Ended.After(r.Ended)
	return !accepted
}

// emitParentCheck emits parent-<id>/check while it is not current: no
// finished record, a stale one, one older than the last fix, or one whose
// status is neither pass nor fail. While a running writer has a file in the
// parent's scope, it issues no new check and adds a wait line instead: the
// check runs on the first pass after that writer ends, once, whatever the
// writer changed meanwhile. A check already running is shown as before.
func (c *runCtx) emitParentCheck(p *plan.Task) {
	r := c.rec(ParentStep(p.ID, "check"))
	if c.parentCheckCurrent(p, r) && (r.Status == model.StatusPass || r.Status == model.StatusFail) {
		return
	}
	files := c.leafFiles(p)
	if r == nil || r.State != state.StepRunning {
		if step, path := c.runningWriterOn(checkScope(p.IntegrationTest, files)); step != "" {
			c.wait(fmt.Sprintf("parent-%s: check waits for %s (file %s in scope)", p.ID, step, path))
			return
		}
	}
	c.emit(c.command(ParentStep(p.ID, "check"), p.ID, ParentCheckCmd(c.in.Cfg, p, files)))
}

// runningWriterOn returns the first running writer record, by step id, that
// has a file in scope (inScope), and the first such file of the writer in
// sorted order. A writer's files are its record's Scope, else the plan files
// of its task; the engine stores both as :(literal) pathspecs, so the magic
// is stripped before the match. Only live running implement and fix records
// count: a task whose writer has ended holds nothing here, unlike
// runningFiles. Leaf code checks and parent checks share it.
func (c *runCtx) runningWriterOn(scope []string) (step, path string) {
	for _, sid := range sortedIDs(c.in.Run.Steps) {
		r := c.in.Run.Steps[sid]
		if r == nil || r.State != state.StepRunning || !IsWriter(r.Role) || state.Archived(sid) {
			continue
		}
		mine := r.Scope
		if len(mine) == 0 {
			if t := c.in.Plan.Tasks[r.Task]; t != nil {
				mine = LiteralPathspecs(t.Files)
			}
		}
		for _, f := range slices.Sorted(slices.Values(mine)) {
			if f = strings.TrimPrefix(f, glob.LiteralPathspec("")); inScope(f, scope) {
				return sid, f
			}
		}
	}
	return "", ""
}

// checkScope is the scope of a check (R15): the package directory of each of
// its files, then each "./"-prefixed path word of its test command, "/..."
// and trailing slashes cut and cleaned. A check's scope covers each listed
// path and everything under it. By design, a file in the repository root
// (go.mod, a Makefile) and a "./..." test command both give ".", the whole
// tree: such a check waits while any writer runs, since any written file
// can change its result.
func checkScope(test string, files []string) []string {
	var out []string
	for _, f := range files {
		out = append(out, path.Dir(path.Clean(f)))
	}
	for _, w := range strings.Fields(test) {
		w = strings.Trim(w, `'"`)
		if !strings.HasPrefix(w, "./") {
			continue
		}
		w = strings.TrimSuffix(strings.TrimSuffix(w, "/"), "...")
		out = append(out, path.Clean(w))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// inScope reports that file f is one of scope's paths or lies under one;
// "." covers every path.
func inScope(f string, scope []string) bool {
	f = path.Clean(f)
	for _, s := range scope {
		if s == "." || f == s || strings.HasPrefix(f, s+"/") {
			return true
		}
	}
	return false
}

// LiteralPathspecs returns each path as the :(literal) pathspec the engine
// stores in a record's Scope. It is the one owner of that mapping: the
// engine's lit calls it.
func LiteralPathspecs(paths []string) []string {
	out := make([]string, len(paths))
	for i, f := range paths {
		out[i] = glob.LiteralPathspec(f)
	}
	return out
}

// parentCheckCurrent reports that r, the parent's check record, is finished,
// not stale and no older than the last parent fix.
func (c *runCtx) parentCheckCurrent(p *plan.Task, r *state.StepRecord) bool {
	_, lastFix := parentFixRecords(c.in.Run.Steps, p.ID)
	return r != nil && r.State == state.StepDone && !c.in.Stale[r.ID] && (lastFix == nil || !lastFix.Ended.After(r.Ended))
}

// emitParentFix emits the running last fix again, else the next fix round
// over the parent's leaf files with the failed check log as inputs, or a
// wait when another holder has one of those files.
func (c *runCtx) emitParentFix(p *plan.Task) {
	nfix, lastFix := parentFixRecords(c.in.Run.Steps, p.ID)
	if lastFix != nil && lastFix.State == state.StepRunning {
		c.emit(c.parentFixStep(p, nfix))
		return
	}
	if name, path := c.sharedFile(p.ID, c.leafFiles(p), c.held); name != "" {
		c.wait(fmt.Sprintf("parent-%s: waits for %s (file %s in scope)", p.ID, name, path))
		return
	}
	c.emit(c.parentFixStep(p, nfix+1))
}

// parentFixStep builds parent-<id>/fix-<n>: a fixer scoped to the parent's
// leaf files, with the failed check log as inputs.
func (c *runCtx) parentFixStep(p *plan.Task, n int) Action {
	scope := c.leafFiles(p)
	a := c.agent(fmt.Sprintf("%sfix-%d", ParentStepPrefix(p.ID), n), model.RoleFixer, p.ID, scope, 0, writerStatuses)
	a.Scope = scope
	if r := c.rec(ParentStep(p.ID, "check")); r != nil && r.Status == model.StatusFail {
		a.Inputs = c.logInputs(r)
	}
	return a
}

// emitParentCommit emits parent-<id>/commit while it is not done, as
// the parent rows reads isDone(commit); its step-done moves the parent to
// committed.
func (c *runCtx) emitParentCommit(p *plan.Task) {
	if !c.isDone(ParentStep(p.ID, "commit")) {
		c.emit(c.auto(ParentStep(p.ID, "commit"), "commit", p.ID))
	}
}
