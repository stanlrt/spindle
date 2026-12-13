package graph

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

const (
	stateRunning = "running"
	stateDone    = "done"
	jobQueued    = "queued"
	jobMissed    = "deadline missed"
	// finalReview and finalRefactor are the whole-branch review steps.
	finalReview   = "final/review"
	finalRefactor = "final/refactor"
)

var (
	writerStatuses = []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
		model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
	reviewStatuses    = []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	consultantStatus  = []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}
	commandStatuses   = []model.Status{model.StatusPass, model.StatusFail}
	planReviewStatus  = []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}
	answeredStatus    = []model.Status{model.StatusAnswered}
	stoppedStatus     = []model.Status{model.StatusStopped}
	stoppedOrAnswered = []model.Status{model.StatusStopped, model.StatusAnswered}
)

// Decide returns the steps that are ready now and, when none is ready, what
// the run waits for. It never returns an empty decision for an unfinished
// run: it falls back to a human/stuck step.
func Decide(in Input) Decision {
	w := &walker{in: in, seen: map[string]bool{}}
	if in.Run == nil || in.Cfg == nil {
		w.emit(w.humanAction("human/stuck", "the engine gave Decide no run or config"))
		return w.result()
	}
	if in.Run.Finished != nil || w.isDone("finish") {
		return Decision{Done: true}
	}
	w.control()
	if len(in.PlanErrors) > 0 {
		msgs := make([]string, len(in.PlanErrors))
		for i, e := range in.PlanErrors {
			msgs[i] = e.Error()
		}
		w.emit(w.humanAction("human/plan-errors", "plan errors: "+strings.Join(msgs, "; ")))
		return w.result()
	}
	if in.Plan == nil {
		w.emit(w.humanAction("human/stuck", "the engine gave Decide no plan"))
		return w.result()
	}
	w.files = allFiles(in.Plan)
	w.quick = in.Run.Mode == "quick"
	w.main()
	return w.result()
}

// walker accumulates the decision.
type walker struct {
	in      Input
	ready   []Action
	waiting []string
	seen    map[string]bool
	files   []string
	quick   bool
}

func (w *walker) result() Decision {
	if len(w.ready) == 0 && len(w.waiting) == 0 {
		w.emit(w.humanAction("human/stuck", w.stuckReason()))
	}
	d := Decision{Ready: w.ready, Waiting: w.waiting}
	if len(d.Ready) > 0 {
		d.Waiting = nil
	}
	return d
}

func (w *walker) stuckReason() string {
	committed, leaves := 0, 0
	if w.in.Plan != nil {
		for _, id := range w.in.Plan.Leaves() {
			leaves++
			if it := w.in.Run.Items[id]; it != nil && it.Committed {
				committed++
			}
		}
	}
	return fmt.Sprintf("no step is ready: mode %s, %d of %d leaves committed, %d fix waves, %d minor findings open",
		w.in.Run.Mode, committed, leaves, w.in.Run.FixWaves, len(w.in.Run.MinorFindings))
}

func (w *walker) rec(id string) *state.StepRecord { return w.in.Run.Steps[id] }

func (w *walker) isDone(id string) bool {
	r := w.rec(id)
	return r != nil && r.State == stateDone
}

// current reports a finished record whose stamped result is not stale.
func (w *walker) current(id string) bool { return w.isDone(id) && !w.in.Stale[id] }

func (w *walker) wait(line string) {
	if !slices.Contains(w.waiting, line) {
		w.waiting = append(w.waiting, line)
	}
}

// aliveJob returns the latest alive job of a command step.
func (w *walker) aliveJob(step string) *jobs.Job {
	var found *jobs.Job
	for i := range w.in.Jobs {
		j := &w.in.Jobs[i]
		if j.Step == step && w.in.JobAlive[j.ID] {
			found = j
		}
	}
	return found
}

// latestJob returns the most recently started job of a step.
func (w *walker) latestJob(step string) *jobs.Job {
	var found *jobs.Job
	for i := range w.in.Jobs {
		j := &w.in.Jobs[i]
		if j.Step == step && (found == nil || !j.Started.Before(found.Started)) {
			found = j
		}
	}
	return found
}

// logInputs returns the job log of a finished command record.
func (w *walker) logInputs(r *state.StepRecord) []string {
	for _, j := range w.in.Jobs {
		if j.ID == r.JobID && j.Log != "" {
			return []string{j.Log}
		}
	}
	return nil
}

// emit adds a step to Ready, or to Waiting when it is already in flight. A
// command step is in flight while one of its jobs is alive; two infrastructure
// exits replace it with a human step. Other steps are in flight while their
// record is running.
func (w *walker) emit(a Action) {
	id := a.Step.ID
	if w.seen[id] {
		return
	}
	w.seen[id] = true
	if a.Step.Kind == model.StepKindCommand {
		if j := w.aliveJob(id); j != nil {
			if w.in.JobState[j.ID] == jobQueued {
				w.wait(fmt.Sprintf("%s: queued (%s)", id, j.QueueReason))
			} else {
				w.wait(fmt.Sprintf("%s: job %s running", id, j.ID))
			}
			return
		}
		if n := w.in.InfraExits[id]; n >= 2 {
			reason := fmt.Sprintf("%d infrastructure exits of %s", n, id)
			if j := w.latestJob(id); j != nil {
				reason += "; latest job log: " + j.Log
			}
			w.seen[id] = false
			w.emit(w.humanAction("human/job-"+id, reason))
			return
		}
	} else if r := w.rec(id); r != nil && r.State == stateRunning {
		w.wait(id + ": running")
		return
	}
	w.ready = append(w.ready, a)
}

func (w *walker) deadline() time.Time {
	if m := w.in.Cfg.Deadlines.AgentMinutes; m > 0 {
		return w.in.Now.Add(time.Duration(m) * time.Minute)
	}
	return time.Time{}
}

// modelFor fills the model, effort and advisor flag of a step. The writer
// ladder is indexed by tier; on the advisor rung the model is the base model.
func (w *walker) modelFor(s model.Step, role model.Role, files []string, tier int) model.Step {
	choice := w.in.Cfg.ModelFor(role, files)
	s.Model, s.Effort = choice.Model, choice.Effort
	if ladder := w.in.Cfg.Ladder(role, files); len(ladder) > 0 {
		rung := ladder[min(tier, len(ladder)-1)]
		if rung == advisorRung {
			s.Model, s.Advisor = ladder[0], true
		} else {
			s.Model = rung
		}
	}
	return s
}

func (w *walker) agent(id string, role model.Role, template string, task model.TaskID, files []string, tier int, statuses []model.Status) Action {
	s := model.Step{ID: id, Kind: model.StepKindAgent, Role: role, Task: task, Template: template,
		Statuses: statuses, Deadline: w.deadline()}
	return Action{Step: w.modelFor(s, role, files, tier)}
}

func (w *walker) human(id, reason string) model.Step {
	return model.Step{ID: id, Kind: model.StepKindHuman, Statuses: answeredStatus, Reason: reason}
}

func (w *walker) auto(id, routine string, task model.TaskID) Action {
	return Action{Step: model.Step{ID: id, Kind: model.StepKindAuto, Task: task}, Auto: routine}
}

func (w *walker) command(id string, task model.TaskID, cmd string) Action {
	return Action{Step: model.Step{ID: id, Kind: model.StepKindCommand, Task: task, Statuses: commandStatuses,
		Run: fmt.Sprintf("spindle run --step %s -- sh -c %s", id, shellQuote(cmd))}}
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func allFiles(p *plan.Plan) []string {
	var out []string
	for _, id := range p.Leaves() {
		out = append(out, p.Tasks[id].Files...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// control is rule 1: jobs and agent steps that need a stop or a chase.
func (w *walker) control() {
	in := w.in
	for _, j := range in.Jobs {
		id := j.ID
		switch {
		case in.JobAlive[id] && in.JobStale[id]:
			w.emit(Action{Step: model.Step{ID: "job-" + id + "/stop", Kind: model.StepKindControl, Statuses: stoppedStatus, Reason: "stale"}})
		case in.JobState[id] == jobMissed:
			w.emit(Action{Step: model.Step{ID: "job-" + id + "/chase", Kind: model.StepKindControl, Statuses: stoppedStatus,
				Reason: fmt.Sprintf("deadline missed for %s", j.Step)}})
		case in.JobState[id] == jobQueued && j.QueuedAt != nil:
			clock := *j.QueuedAt
			chaseID := "job-" + id + "/chase"
			if r := w.rec(chaseID); r != nil && r.State == stateDone && r.Status == model.StatusAnswered && r.Ended.After(clock) {
				clock = r.Ended
			}
			age := in.Now.Sub(clock)
			if q := in.Cfg.Deadlines.QueueMinutes; q > 0 && age > time.Duration(q)*time.Minute {
				w.emit(Action{Step: model.Step{ID: chaseID, Kind: model.StepKindControl, Statuses: stoppedOrAnswered,
					Reason: fmt.Sprintf("queued %d min: %s", int(age.Minutes()), j.QueueReason)}})
			}
		}
	}
	for _, id := range sortedIDs(in.Run.Steps) {
		r := in.Run.Steps[id]
		if r.State == stateRunning && r.Kind == model.StepKindAgent && !r.Deadline.IsZero() && in.Now.After(r.Deadline) {
			w.emit(Action{Step: model.Step{ID: "chase/" + id, Kind: model.StepKindControl, Statuses: stoppedOrAnswered,
				Reason: fmt.Sprintf("%s is past its deadline", id)}})
		}
	}
}

// main runs rules 3 to 10.
func (w *walker) main() {
	if !w.sizeCheck() || !w.planReview() || !w.batchesStep() {
		return
	}
	if !w.tasks() {
		return
	}
	w.finalStage()
}

// sizeCheck is rule 3. It reports whether the run may continue.
func (w *walker) sizeCheck() bool {
	in := w.in
	if !w.isDone("size-check") {
		w.emit(w.auto("size-check", "size-check", ""))
		return false
	}
	replan := func(id model.TaskID, reasons []string) {
		a := w.agent(fmt.Sprintf("task-%s/replan", id), model.RoleController, "", id, nil, 0, []model.Status{model.StatusReplanned})
		a.Step.Reason = strings.Join(reasons, "; ")
		w.emit(a)
	}
	if w.quick {
		if v := in.QuickCheck; v != nil && !v.OK {
			if leaves := in.Plan.Leaves(); len(leaves) > 0 {
				replan(leaves[0], v.Reasons)
				return false
			}
		}
		return true
	}
	ok := true
	for _, id := range in.Plan.Leaves() {
		if v, has := in.LeafChecks[id]; has && !v.OK {
			replan(id, v.Reasons)
			ok = false
		}
	}
	return ok
}

// planReview is rule 4.
func (w *walker) planReview() bool {
	r := w.rec("plan-review")
	if r != nil && r.State == stateDone {
		switch {
		case r.Status == model.StatusPass:
			return true
		case r.Status == model.StatusFixed && w.in.Run.PlanReviews >= 2:
			return true
		case r.Status == model.StatusNeedsHuman:
			if h := w.rec("human/plan-review"); h != nil && h.State == stateDone && !r.Ended.After(h.Ended) {
				return true
			}
			w.emit(w.humanAction("human/plan-review", "the plan reviewer needs a human decision"))
			return false
		}
	}
	w.emit(w.agent("plan-review", model.RolePlanReviewer, "plan-reviewer", "", w.files, 0, planReviewStatus))
	return false
}

func (w *walker) humanAction(id, reason string) Action { return Action{Step: w.human(id, reason)} }

// batchesStep is rule 5.
func (w *walker) batchesStep() bool {
	if !w.isDone("batches") {
		w.emit(w.auto("batches", "batches", ""))
		return false
	}
	return true
}

func (w *walker) batchList() [][]model.TaskID {
	if len(w.in.Run.Batches) > 0 {
		return w.in.Run.Batches
	}
	if w.in.Batches != nil && len(w.in.Batches.Batches) > 0 {
		return w.in.Batches.Batches
	}
	return [][]model.TaskID{w.in.Plan.Leaves()}
}

func (w *walker) committed(id model.TaskID) bool {
	it := w.in.Run.Items[id]
	return it != nil && it.Committed
}

// tasks runs rules 6 and 7. It reports whether every task is done.
func (w *walker) tasks() bool {
	for _, batch := range w.batchList() {
		if slices.ContainsFunc(batch, func(id model.TaskID) bool { return !w.committed(id) }) {
			for _, id := range batch {
				if t := w.in.Plan.Tasks[id]; t != nil {
					w.leaf(id, t)
				}
			}
			break
		}
	}
	all := true
	for _, id := range w.in.Plan.Order {
		if t := w.in.Plan.Tasks[id]; t.Parent == "" && !w.taskDone(t) {
			all = false
		}
	}
	return all
}

func (w *walker) taskDone(t *plan.Task) bool {
	if len(t.Children) == 0 {
		return w.committed(t.ID)
	}
	return w.parentDone(t)
}

// leafFiles returns the files of every leaf under t.
func (w *walker) leafFiles(t *plan.Task) []string {
	if len(t.Children) == 0 {
		return t.Files
	}
	var out []string
	for _, c := range t.Children {
		out = append(out, w.leafFiles(w.in.Plan.Tasks[c])...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// parentDone is rule 7 for one parent. It evaluates every child first so
// sibling parents progress together.
func (w *walker) parentDone(p *plan.Task) bool {
	all := true
	for _, c := range p.Children {
		if t := w.in.Plan.Tasks[c]; t == nil || !w.taskDone(t) {
			all = false
		}
	}
	if !all {
		return false
	}
	if p.IntegrationTest == "" {
		return true
	}
	pre := "parent-" + string(p.ID) + "/"
	nfix := 0
	for w.rec(fmt.Sprintf("%sfix-%d", pre, nfix+1)) != nil {
		nfix++
	}
	var lastFix *state.StepRecord
	if nfix > 0 {
		lastFix = w.rec(fmt.Sprintf("%sfix-%d", pre, nfix))
	}
	r := w.rec(pre + "check")
	fixStep := func(n int) Action {
		a := w.agent(fmt.Sprintf("%sfix-%d", pre, n), model.RoleFixer, "fixer", p.ID, w.leafFiles(p), 0, writerStatuses)
		a.Scope = w.leafFiles(p)
		if r != nil && r.Status == model.StatusFail {
			a.Inputs = w.logInputs(r)
		}
		return a
	}
	if lastFix != nil && lastFix.State == stateRunning {
		w.emit(fixStep(nfix))
		return false
	}
	check := w.command(pre+"check", p.ID, p.IntegrationTest)
	if r == nil || r.State != stateDone || w.in.Stale[r.ID] || (lastFix != nil && lastFix.Ended.After(r.Ended)) {
		w.emit(check)
		return false
	}
	switch {
	case r.Status == model.StatusPass:
		if nfix == 0 || w.isDone(pre+"commit") {
			return true
		}
		w.emit(w.auto(pre+"commit", "commit", p.ID))
	case r.Status == model.StatusFail:
		if nfix+1 > w.in.Cfg.Thresholds.MaxFixRounds {
			w.emit(w.humanAction("human/parent-"+string(p.ID), fmt.Sprintf("parent %s check still fails after %d fixes", p.ID, nfix)))
		} else {
			w.emit(fixStep(nfix + 1))
		}
	default:
		w.emit(check)
	}
	return false
}

// superseded reports a record that a later writer finished after.
func superseded(r, writer *state.StepRecord) bool { return writer.Ended.After(r.Ended) }

// item returns a copy of the task's item state; a task with none starts at
// StartTier.
func (w *walker) item(id model.TaskID, t *plan.Task) state.ItemState {
	if it := w.in.Run.Items[id]; it != nil {
		return *it
	}
	return state.ItemState{Tier: StartTier(w.in.Cfg, t)}
}

// leaf is rule 6 for one leaf.
func (w *walker) leaf(id model.TaskID, t *plan.Task) {
	it := w.item(id, t)
	if it.Committed {
		return
	}
	pre := fmt.Sprintf("task-%s/", id)
	if it.Replan != "" {
		a := w.agent(pre+"replan", model.RoleController, "", id, nil, 0, []model.Status{model.StatusReplanned})
		a.Step.Reason = it.Replan
		w.emit(a)
		return
	}
	inFlight := false
	for _, sid := range sortedIDs(w.in.Run.Steps) {
		if r := w.in.Run.Steps[sid]; strings.HasPrefix(sid, pre) && r.State == stateRunning && r.Kind != model.StepKindCommand {
			w.wait(sid + ": running")
			inFlight = true
		}
	}
	if inFlight {
		return
	}

	wr := w.latestWriter(pre)
	cons := w.rec(pre + "consultant")
	if cons != nil && cons.State == stateDone && (wr == nil || !wr.Ended.After(cons.Ended)) {
		if w.consultantResult(id, t, it, cons) {
			return
		}
	}
	if h := w.rec("human/consultant-" + string(id)); wr != nil && h != nil && h.State == stateDone && h.Ended.After(wr.Ended) {
		// A human answer after the cap hit acts as guidance: one more
		// fresh writer with the answer as input.
		w.emit(w.writerStep(pre+"implement", id, t, it, "", "", nonEmpty(h.Report)))
		return
	}
	if wr == nil {
		w.emit(w.writerStep(pre+"implement", id, t, it, "", "", nil))
		return
	}
	failed := wr.Status
	switch {
	case failed == model.StatusDone || failed == model.StatusDoneWithConcerns:
		w.checks(id, t, it, wr)
	case failed == model.StatusBlockedReasoning:
		if w.noRung(wr, t, it) {
			w.capHit(id, t, nil)
		} else {
			w.emit(w.writerStep(wr.ID, id, t, it, "", "", w.findings(pre, wr)))
		}
	case failed == model.StatusBlockedDesign:
		w.consultant(id, t, nil)
	case failed == model.StatusBlockedContext || failed == model.StatusNeedsContext:
		if it.ContextRounds > w.in.Cfg.Thresholds.MaxContextRounds {
			h := w.rec("human/context-" + string(id))
			if h == nil || h.State != stateDone || h.Ended.Before(wr.Ended) {
				w.emit(w.humanAction("human/context-"+string(id), "the brief still lacks context after "+fmt.Sprint(it.ContextRounds)+" rounds"))
				return
			}
		}
		w.emit(w.writerStep(wr.ID, id, t, it, "", "add context to brief", w.findings(pre, wr)))
	}
}

// latestWriter returns the finished implement or fix record that ended last.
func (w *walker) latestWriter(pre string) *state.StepRecord {
	var best *state.StepRecord
	for _, sid := range sortedIDs(w.in.Run.Steps) {
		r := w.in.Run.Steps[sid]
		if r.State != stateDone || !(sid == pre+"implement" || strings.HasPrefix(sid, pre+"fix-")) {
			continue
		}
		if best == nil || !r.Ended.Before(best.Ended) {
			best = r
		}
	}
	return best
}

// consultantResult acts on a consultant record newer than the latest writer.
// It reports whether it decided the leaf's next step.
func (w *walker) consultantResult(id model.TaskID, t *plan.Task, it state.ItemState, cons *state.StepRecord) bool {
	pre := fmt.Sprintf("task-%s/", id)
	switch {
	case cons.Status == model.StatusGuidance:
		w.emit(w.writerStep(pre+"implement", id, t, it, "", "", []string{cons.Report}))
	case cons.Status == model.StatusNeedsHuman:
		hid := "human/consultant-" + string(id)
		if h := w.rec(hid); h != nil && h.State == stateDone && !cons.Ended.After(h.Ended) {
			w.emit(w.writerStep(pre+"implement", id, t, it, "", "", nonEmpty(cons.Report, h.Report)))
		} else {
			w.emit(w.humanAction(hid, "the plan consultant needs a human decision: "+cons.Report))
		}
	case cons.Status == model.StatusReplan:
		// Apply normally set Replan before this; emit the replan step
		// even when the flag is gone so the leaf never stalls.
		a := w.agent(pre+"replan", model.RoleController, "", id, nil, 0, []model.Status{model.StatusReplanned})
		a.Step.Reason = "consultant"
		w.emit(a)
	default:
		return false
	}
	return true
}

func nonEmpty(paths ...string) []string {
	var out []string
	for _, p := range paths {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// findings gathers what a re-emitted writer needs: its own last report, the
// inputs it was given, the failed review report and the failed check log.
func (w *walker) findings(pre string, wr *state.StepRecord) []string {
	out := nonEmpty(append([]string{wr.Report}, wr.Inputs...)...)
	if rv := w.rec(pre + "review"); rv != nil && rv.State == stateDone && rv.Status == model.StatusFail {
		out = nonEmpty(append(out, rv.Report)...)
	}
	if cc := w.rec(pre + "code-check"); cc != nil && cc.State == stateDone && cc.Status == model.StatusFail {
		out = nonEmpty(append(out, w.logInputs(cc)...)...)
	}
	return out
}

// capHit handles a spent ladder or round cap. The first hit goes to the
// consultant; a hit after the consultant gave guidance, or after a human
// answered, goes to the human, so the loop always needs the human.
func (w *walker) capHit(id model.TaskID, t *plan.Task, inputs []string) {
	cons := w.rec(fmt.Sprintf("task-%s/consultant", id))
	h := w.rec("human/consultant-" + string(id))
	if (cons != nil && cons.State == stateDone && cons.Status == model.StatusGuidance) || (h != nil && h.State == stateDone) {
		w.emit(w.humanAction("human/consultant-"+string(id), "the writer hit its cap again after guidance on task "+string(id)))
		return
	}
	w.consultant(id, t, inputs)
}

func (w *walker) consultant(id model.TaskID, t *plan.Task, inputs []string) {
	a := w.agent(fmt.Sprintf("task-%s/consultant", id), model.RolePlanConsultant, "plan-consultant", id, t.Files, 0, consultantStatus)
	a.Inputs = inputs
	w.emit(a)
}

// noRung reports that the item has no ladder rung left for the writer.
func (w *walker) noRung(wr *state.StepRecord, t *plan.Task, it state.ItemState) bool {
	return it.Tier >= len(w.in.Cfg.Ladder(writerRole(wr.ID), t.Files))
}

func writerRole(stepID string) model.Role {
	if strings.Contains(stepID, "/fix-") {
		return model.RoleFixer
	}
	return model.RoleImplementer
}

// writerStep builds an implement or fix step at the item's tier.
func (w *walker) writerStep(sid string, id model.TaskID, t *plan.Task, it state.ItemState, resume, reason string, inputs []string) Action {
	role, template := writerRole(sid), "implementer"
	if role == model.RoleFixer {
		template = "fixer"
	}
	a := w.agent(sid, role, template, id, t.Files, it.Tier, writerStatuses)
	a.Step.Resume, a.Step.Reason, a.Inputs = resume, reason, inputs
	return a
}

// checks continues a leaf whose latest writer finished: code check, review,
// fix rounds and commit.
func (w *walker) checks(id model.TaskID, t *plan.Task, it state.ItemState, wr *state.StepRecord) {
	pre := fmt.Sprintf("task-%s/", id)
	cc := w.rec(pre + "code-check")
	if cc == nil || !w.current(cc.ID) || superseded(cc, wr) {
		w.emit(w.command(pre+"code-check", id, t.Test))
		return
	}
	if cc.Status == model.StatusFail {
		w.fixRound(id, t, it, w.logInputs(cc))
		return
	}
	if cc.Status != model.StatusPass {
		w.emit(w.command(pre+"code-check", id, t.Test))
		return
	}
	rv := w.rec(pre + "review")
	if rv == nil || !w.current(rv.ID) || superseded(rv, wr) {
		w.emit(w.agent(pre+"review", model.RoleTaskReviewer, "task-reviewer", id, t.Files, 0, reviewStatuses))
		return
	}
	switch {
	case rv.Status == model.StatusFail:
		w.fixRound(id, t, it, []string{rv.Report})
	case rv.Status == model.StatusPass || rv.Status == model.StatusPassMinor:
		w.emit(w.auto(pre+"commit", "commit", id))
	default:
		w.emit(w.agent(pre+"review", model.RoleTaskReviewer, "task-reviewer", id, t.Files, 0, reviewStatuses))
	}
}

// fixRound emits the next fix round, or the consultant when the ladder or the
// round cap is spent.
func (w *walker) fixRound(id model.TaskID, t *plan.Task, it state.ItemState, inputs []string) {
	th := w.in.Cfg.Thresholds
	if it.Tier >= len(w.in.Cfg.Ladder(model.RoleFixer, t.Files)) || it.Rounds > th.MaxFixRounds {
		w.capHit(id, t, inputs)
		return
	}
	round := max(it.Rounds, 1)
	resume := ""
	if w.in.Cfg.Capabilities.Resume && it.LastWriter != "" && it.LastWriterTier == it.Tier && it.Rounds <= 2 {
		resume = it.LastWriter
	}
	w.emit(w.writerStep(fmt.Sprintf("task-%s/fix-%d", id, round), id, t, it, resume, "", inputs))
}

// lastFixEnd is the end time of the latest finished final fix wave.
func (w *walker) lastFixEnd() time.Time {
	var last time.Time
	for id, r := range w.in.Run.Steps {
		if archived(id) || !strings.HasPrefix(id, "final/fix-") || !fixDone(r) {
			continue
		}
		if r.Ended.After(last) {
			last = r.Ended
		}
	}
	return last
}

// fixDone reports a finished writer record that did the work: done or
// done-with-concerns, not a blocked one.
func fixDone(r *state.StepRecord) bool {
	return r.State == stateDone && (r.Status == model.StatusDone || r.Status == model.StatusDoneWithConcerns)
}

// finalCurrent reports a finished review or gate that still stands: not
// stale, and a failure is not already answered by a later fix wave.
func (w *walker) finalCurrent(id string, fixEnd time.Time) bool {
	r := w.rec(id)
	if r == nil || !w.current(id) {
		return false
	}
	return !(r.Status == model.StatusFail && fixEnd.After(r.Ended))
}

// finalStage runs rules 8 to 10.
func (w *walker) finalStage() {
	run := w.in.Run
	if id := fmt.Sprintf("final/fix-%d", run.FixWaves+1); w.rec(id) != nil && w.rec(id).State == stateRunning {
		w.wait(id + ": running")
		return
	}
	fixEnd := w.lastFixEnd()
	var reviews []string
	if !w.quick {
		reviews = append(reviews, finalReview)
	}
	if pathclass.CodeChanged(w.in.BranchClasses) {
		reviews = append(reviews, finalRefactor)
	}
	pending := false
	var inputs []string
	for _, id := range reviews {
		if !w.finalCurrent(id, fixEnd) {
			role, template := model.RoleFinalReviewer, "final-reviewer"
			if id == finalRefactor {
				role, template = model.RoleRefactorReviewer, "refactor-reviewer"
			}
			w.emit(w.agent(id, role, template, "", w.files, 0, reviewStatuses))
			pending = true
		} else if r := w.rec(id); r.Status == model.StatusFail {
			inputs = append(inputs, r.Report)
		}
	}
	if pending {
		return
	}
	if len(inputs) > 0 || len(run.MinorFindings) > 0 {
		w.wave(append(inputs, run.MinorFindings...))
		return
	}
	if run.FixWaves >= 1 && !w.isDone(fmt.Sprintf("final/commit-%d", run.FixWaves)) {
		w.emit(w.auto(fmt.Sprintf("final/commit-%d", run.FixWaves), "commit", ""))
		return
	}

	pending = false
	var failed []string
	for _, g := range w.gates() {
		id := "gate/" + g.Name
		r := w.rec(id)
		switch {
		case w.finalCurrent(id, fixEnd) && r.Status == model.StatusPass:
		case w.finalCurrent(id, fixEnd) && r.Status == model.StatusFail:
			failed = append(failed, w.logInputs(r)...)
		default:
			w.emit(w.command(id, "", g.Cmd))
			pending = true
		}
	}
	if pending {
		return
	}
	if len(failed) > 0 {
		w.wave(failed)
		return
	}
	if len(w.in.DirtyPaths) > 0 {
		w.emit(w.humanAction("human/stuck", "every check is green but the tree has uncommitted paths: "+strings.Join(w.in.DirtyPaths, ", ")))
		return
	}
	w.emit(Action{Step: model.Step{ID: "finish", Kind: model.StepKindFinish,
		Statuses: []model.Status{model.StatusMerged, model.StatusAbandoned}}})
}

// wave emits the next final fix wave with every open finding as input.
func (w *walker) wave(inputs []string) {
	run := w.in.Run
	if run.FixWaves >= w.in.Cfg.Thresholds.MaxFixWaves {
		w.emit(w.humanAction("human/fix-waves", fmt.Sprintf("%d fix waves did not converge", run.FixWaves)))
		return
	}
	id := fmt.Sprintf("final/fix-%d", run.FixWaves+1)
	if r := w.rec(id); r != nil && r.State == stateDone && !fixDone(r) {
		if h := w.rec("human/fix-waves"); h == nil || h.State != stateDone || !h.Ended.After(r.Ended) {
			w.emit(w.humanAction("human/fix-waves", fmt.Sprintf("%s ended %s", id, r.Status)))
			return
		}
	}
	a := w.agent(id, model.RoleFixer, "fixer", "", w.files, 0, writerStatuses)
	a.Inputs = slices.Clone(inputs)
	w.emit(a)
}

type gate struct{ Name, Cmd string }

// gates lists the gates of the always class and of every class in the branch
// diff, once per name.
func (w *walker) gates() []gate {
	classes := []string{"always"}
	var branch []string
	for c := range w.in.BranchClasses {
		branch = append(branch, c)
	}
	sort.Strings(branch)
	classes = append(classes, branch...)
	var out []gate
	seen := map[string]bool{}
	for _, c := range classes {
		for _, g := range w.in.Cfg.Gates[c] {
			if !seen[g.Name] {
				seen[g.Name] = true
				out = append(out, gate{g.Name, g.Cmd})
			}
		}
	}
	return out
}
