package graph

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// PlanCommitStep keys the failure of the engine's plan-folder commit in
// RunState.AutoFailures. The commit has no step of its own.
const PlanCommitStep = "plan-commit"

// PlanReviewStep is the plan review step id.
const PlanReviewStep = "plan-review"

// The ids of the front auto steps and the finish step. The engine spells the
// same ids (record.go, ask.go, auto.go), so they are exported.
const (
	StepSizeCheck = "size-check"
	StepBatches   = "batches"
	StepFinish    = "finish"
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

// walker accumulates the decision.
type walker struct {
	in      Input
	ready   []Action
	waiting []string
	seen    map[string]bool
	files   []string
	quick   bool
	// queued lists command steps waiting on a queued job, for the alert.
	queued []Alert
	// held maps files to the work holding them, set by runCtx.schedule.
	held map[string][]holder
	// jobLines holds the facts behind command steps' wait lines.
	jobLines []JobLine
}

func (w *walker) result() Decision {
	switch {
	case len(w.ready) > 0:
	case len(w.waiting) == 0:
		w.emit(w.humanAction(HumanStuckStep, w.stuckReason()))
	case !w.anyInFlight():
		// Every wait is a scheduling hold (a file mutex or a producer)
		// that nothing in flight can release: never wait forever on holds.
		w.emit(w.humanAction(HumanStuckStep, "no step is ready and nothing is running; blocked by: "+strings.Join(w.waiting, "; ")))
	}
	d := Decision{Ready: w.ready, Waiting: w.waiting, Phase: RunPlanning, Alert: w.alert(), Progress: w.progress(), JobLines: w.jobLines}
	if len(d.Ready) > 0 {
		d.Waiting = nil
	}
	return d
}

// anyInFlight reports a live running record (a pending question included)
// or an alive job: something that can still change the run without the
// human.
func (w *walker) anyInFlight() bool {
	for _, id := range sortedIDs(w.in.Run.Steps) {
		if r := w.in.Run.Steps[id]; r.State == state.StepRunning && r.Kind != model.StepKindCommand {
			return true
		}
	}
	for _, j := range w.in.Jobs {
		if w.in.JobAlive[j.ID] {
			return true
		}
	}
	return false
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
		w.in.Run.Mode, committed, leaves, w.in.Run.FixWaves, len(minorReports(w.in.Run)))
}

func (w *walker) rec(id string) *state.StepRecord { return w.in.Run.Steps[id] }

func (w *walker) isDone(id string) bool {
	r := w.rec(id)
	return r != nil && r.State == state.StepDone
}

// current reports a finished record whose stamped result is not stale.
func (w *walker) current(id string) bool { return w.isDone(id) && !w.in.Stale[id] }

func (w *walker) wait(line string) {
	if !slices.Contains(w.waiting, line) {
		w.waiting = append(w.waiting, line)
	}
}

// WaitStep returns the step id a wait line names: the text before ": ". The
// wait lines walker.wait, itemcheck and itememit write have this form.
func WaitStep(line string) string {
	step, _, _ := strings.Cut(line, ": ")
	return step
}

// OnlyHumanWaits reports that every wait line names a human step, and that
// there is at least one wait line.
func OnlyHumanWaits(waiting []string) bool {
	for _, l := range waiting {
		if !IsHumanStep(WaitStep(l)) {
			return false
		}
	}
	return len(waiting) > 0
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
	if msg, failed := w.in.Run.AutoFailures[a.Step.ID]; failed && a.Step.Kind == model.StepKindAuto {
		task := a.Step.Task
		a = w.humanAction(HumanAutoStep(a.Step.ID), fmt.Sprintf("auto action %s failed: %s", a.Step.ID, msg))
		a.Step.Task = task
	}
	id := a.Step.ID
	if w.seen[id] {
		return
	}
	w.seen[id] = true
	if a.Step.Kind == model.StepKindCommand {
		if j := w.aliveJob(id); j != nil {
			line := JobLine{Step: id, Job: j.ID, Deadline: j.Deadline}
			if w.in.JobState[j.ID] == jobs.StateQueued {
				line.Queued, line.Reason = true, j.QueueReason
				w.queued = append(w.queued, Alert{Kind: AlertQueued, Step: id, Reason: j.QueueReason})
				w.wait(fmt.Sprintf("%s: queued (%s)", id, j.QueueReason))
			} else if j.Idle != nil {
				line.Idle = idleWaitsOn(j.Idle)
				w.wait(fmt.Sprintf("%s: job %s running (idle: %s)", id, j.ID, line.Idle))
			} else {
				w.wait(fmt.Sprintf("%s: job %s running", id, j.ID))
			}
			w.jobLines = append(w.jobLines, line)
			return
		}
		if n := w.in.InfraExits[id]; n >= 2 {
			reason := fmt.Sprintf("%d infrastructure exits of %s", n, id)
			if j := w.latestJob(id); j != nil {
				reason += "; latest job log: " + j.Log
			}
			w.seen[id] = false
			w.emit(w.humanAction(HumanJobStep(id), reason))
			return
		}
	} else if r := w.rec(id); r != nil && r.State == state.StepRunning {
		if IsHumanStep(id) {
			w.wait(id + ": waiting for answer")
		} else {
			w.wait(id + ": running")
		}
		return
	}
	if blocker := w.heldBy(a.Step); blocker != "" {
		w.wait(fmt.Sprintf("%s: waits for %s", id, blocker))
		return
	}
	w.ready = append(w.ready, a)
}

// questions lists every pending question as a waiting line. A question
// holds only the steps its Blocks names, so it never empties Ready itself.
func (w *walker) questions() {
	for _, id := range sortedIDs(w.in.Run.Steps) {
		if r := w.in.Run.Steps[id]; IsHumanStep(id) && r.State == state.StepRunning && !w.settledQuestion(id) {
			w.wait(id + ": waiting for answer")
		}
	}
}

// heldBy returns the running human record whose Blocks names the step or
// the step's task or one of its ancestors. Human and control steps are
// never held.
func (w *walker) heldBy(s model.Step) string {
	if s.Kind == model.StepKindHuman || s.Kind == model.StepKindControl {
		return ""
	}
	for _, id := range sortedIDs(w.in.Run.Steps) {
		r := w.in.Run.Steps[id]
		if !IsHumanStep(id) || r.State != state.StepRunning {
			continue
		}
		for _, b := range r.Blocks {
			if b == s.ID || (s.Task != "" && w.coversTask(model.TaskID(b), s.Task)) {
				return id
			}
		}
	}
	return ""
}

// coversTask reports whether task is id or has id among its ancestors.
func (w *walker) coversTask(id, task model.TaskID) bool {
	if w.in.Plan == nil {
		return id == task
	}
	for seen := 0; task != "" && seen <= len(w.in.Plan.Tasks); seen++ {
		if task == id {
			return true
		}
		t := w.in.Plan.Tasks[task]
		if t == nil {
			return false
		}
		task = t.Parent
	}
	return false
}

// alert returns the most urgent nested state: needs-you, then idle, then
// late, then queued; within a kind the first by step id. It reads the
// walker's state, so it runs before result drops Waiting.
func (w *walker) alert() *Alert {
	var all []Alert
	add := func(id, reason string) {
		if kind := alertKind(id, reason); kind != "" {
			all = append(all, Alert{Kind: kind, Step: id, Reason: reason})
		}
	}
	for _, a := range w.ready {
		add(a.Step.ID, a.Step.Reason)
	}
	if w.in.Run != nil {
		for id, r := range w.in.Run.Steps {
			if r.State == state.StepRunning {
				add(id, r.Reason)
			}
		}
	}
	for _, j := range w.in.Jobs {
		if w.in.JobAlive[j.ID] && j.Idle != nil {
			all = append(all, IdleAlert(j))
		}
	}
	all = append(all, w.queued...)
	rank := map[string]int{AlertNeedsYou: 0, AlertIdle: 1, AlertLate: 2, AlertQueued: 3}
	best := -1
	for i, a := range all {
		if best < 0 || rank[a.Kind] < rank[all[best].Kind] || (a.Kind == all[best].Kind && a.Step < all[best].Step) {
			best = i
		}
	}
	if best < 0 {
		return nil
	}
	return &all[best]
}

// IdleAlert is the idle alert for job j. Its step is the job's step, else
// "job-<id>"; it is set even when j is not idle, so a caller can clear the
// alert by step. The supervisor patch and the pass both build it here.
func IdleAlert(j jobs.Job) Alert {
	step := j.Step
	if step == "" {
		step = JobStep(j.ID)
	}
	return Alert{Kind: AlertIdle, Step: step, Reason: IdleReason(j)}
}

// IdleReason is the alert reason for an idle job: when it went quiet (UTC)
// and what its processes wait on. It is "" for a job that is not idle.
func IdleReason(j jobs.Job) string {
	if j.Idle == nil {
		return ""
	}
	return fmt.Sprintf("job %s idle since %s: %s", j.ID, j.Idle.Since.UTC().Format("15:04"), idleWaitsOn(j.Idle))
}

// idleWaitsOn is what an idle job waits on, or a fallback when the sample
// named nothing.
func idleWaitsOn(s *jobs.IdleState) string {
	if s.WaitsOn == "" {
		return "no CPU or output"
	}
	return s.WaitsOn
}

// IsControllerHumanStep reports a human step the controller answers in the
// normal flow: human/fix-waves and human/parent-*. It raises no needs-you
// alert and shows as controller work (R9).
func IsControllerHumanStep(id string) bool {
	return id == HumanFixWavesStep || strings.HasPrefix(id, HumanParentPrefix)
}

// alertKind classifies a step that is ready or running; "" means it raises
// no alert. A controller human step raises none.
func alertKind(id, reason string) string {
	_, action, isJob := JobControl(id)
	_, isChase := ChaseTarget(id)
	switch {
	case IsControllerHumanStep(id):
		return ""
	case IsHumanStep(id):
		return AlertNeedsYou
	case isChase:
		return AlertLate
	case isJob && action == "chase":
		if strings.HasPrefix(reason, jobs.StateDeadlineMissed) {
			return AlertLate
		}
		return AlertQueued
	}
	return ""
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
	r := w.in.Cfg.Resolve(role, files, tier)
	s.Model, s.Effort, s.Advisor = r.Model, r.Effort, r.Advisor
	return s
}

// TemplateFor names the prompt template of an agent role. The controller and
// any other role have none.
func TemplateFor(r model.Role) string {
	switch r {
	case model.RoleImplementer:
		return "implementer"
	case model.RoleFixer:
		return "fixer"
	case model.RolePlanReviewer:
		return "plan-reviewer"
	case model.RoleTaskReviewer:
		return "task-reviewer"
	case model.RoleFinalReviewer:
		return "final-reviewer"
	case model.RoleRefactorReviewer:
		return "refactor-reviewer"
	case model.RolePlanConsultant:
		return "plan-consultant"
	case model.RoleUIText, model.RoleUIVision, model.RoleController:
		// These roles have no prompt template.
	}
	return ""
}

func (w *walker) agent(id string, role model.Role, task model.TaskID, files []string, tier int, statuses []model.Status) Action {
	s := model.Step{ID: id, Kind: model.StepKindAgent, Role: role, Task: task, Template: TemplateFor(role),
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
		Run: RunLine(id, w.in.Cfg.Commands.ShellArgv(runtime.GOOS), cmd)}}
}

// RunLine returns the command that runs cmd as step through spindle run.
func RunLine(step string, shell []string, cmd string) string {
	return "spindle run --step " + step + " -- " + shellLine(shell, cmd)
}

// ExclusiveRunLine returns the command that runs cmd as step through spindle
// run, holding the named lock: spindle run --exclusive lock -- <shell> <cmd>.
func ExclusiveRunLine(step string, shell []string, lock, cmd string) string {
	return "spindle run --step " + step + " --exclusive " + shellWord(lock) + " -- " + shellLine(shell, cmd)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// shellWord returns s as one shell word: as is when it is not empty and holds
// only plain runes, else single-quoted.
func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !isPlainShellRune(r) }) < 0 {
		return s
	}
	return shellQuote(s)
}

// shellLine renders a command step's argv for `spindle run --`: each shell
// word as is when it holds only [A-Za-z0-9_./=:-], else single-quoted; the
// command always single-quoted.
func shellLine(shell []string, cmd string) string {
	words := make([]string, 0, len(shell)+1)
	for _, s := range shell {
		words = append(words, shellWord(s))
	}
	return strings.Join(append(words, shellQuote(cmd)), " ")
}

func isPlainShellRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./=:-", r)
}

func allFiles(p *plan.Plan) []string {
	var out []string
	for _, id := range p.Leaves() {
		out = append(out, p.Tasks[id].Files...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// control lists the jobs and agent steps that need a chase: a step past its
// deadline and, when deadlines.agent_minutes sets none, at once a step of a
// task the plan dropped. The engine drops the result of such a step, but
// checks and finish wait while it runs, and nothing else would end it. The
// engine stops stale jobs itself, before Decide (R5).
func (w *walker) control() {
	in := w.in
	for _, j := range in.Jobs {
		id := j.ID
		switch {
		case in.JobState[id] == jobs.StateDeadlineMissed:
			w.emit(Action{Step: model.Step{ID: JobChaseStep(id), Kind: model.StepKindControl, Statuses: stoppedStatus,
				Reason: fmt.Sprintf("deadline missed for %s", j.Step)}})
		case in.JobState[id] == jobs.StateQueued && j.QueuedAt != nil:
			clock := *j.QueuedAt
			chaseID := JobChaseStep(id)
			if r := w.rec(chaseID); r != nil && r.State == state.StepDone && r.Status == model.StatusAnswered && r.Ended.After(clock) {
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
		if r.State != state.StepRunning || r.Kind != model.StepKindAgent {
			continue
		}
		switch {
		case !r.Deadline.IsZero() && in.Now.After(r.Deadline):
			w.emit(chase(id, id+" is past its deadline"))
		case r.Deadline.IsZero() && w.taskDropped(r):
			w.emit(chase(id, "the plan no longer has the task of "+id+"; stop its agent"))
		}
	}
}

// taskDropped reports that r is a step of a task that is no leaf of the plan
// any more. The replan step of a task is none: it is the step that changes the
// plan.
func (w *walker) taskDropped(r *state.StepRecord) bool {
	if _, replan := TaskReplanID(r.ID); replan || !IsTaskStep(r.ID) || w.in.Plan == nil {
		return false
	}
	t := w.in.Plan.Tasks[r.Task]
	return t == nil || len(t.Children) > 0
}

// chase is the control step that asks after the agent of running step id.
func chase(id, reason string) Action {
	return Action{Step: model.Step{ID: ChaseStep(id), Kind: model.StepKindControl, Statuses: stoppedOrAnswered, Reason: reason}}
}

// unboundedChaseMinutes is how long an agent that answered a chase has when
// deadlines.agent_minutes sets no deadline.
const unboundedChaseMinutes = 30

// ChaseDeadline is the deadline of a step whose agent answered a chase at now.
// It is never zero: a step that was chased once is chased again.
func ChaseDeadline(cfg *config.Config, now time.Time) time.Time {
	m := cfg.Deadlines.AgentMinutes
	if m <= 0 {
		m = unboundedChaseMinutes
	}
	return now.Add(time.Duration(m) * time.Minute)
}

// planReviewPassed reports that the plan review is finished: it passed, it
// fixed the plan on its second round, or a human decided after it.
func (w *walker) planReviewPassed() bool {
	r := w.rec(PlanReviewStep)
	if r == nil || r.State != state.StepDone {
		return false
	}
	switch {
	case r.Status == model.StatusPass:
		return true
	case r.Status == model.StatusFixed:
		return w.in.Run.PlanReviews >= 2
	case r.Status == model.StatusNeedsHuman:
		h := w.rec(HumanPlanReviewStep)
		return h != nil && h.State == state.StepDone && !r.Ended.After(h.Ended)
	}
	return false
}

func (w *walker) humanAction(id, reason string) Action { return Action{Step: w.human(id, reason)} }

func (w *walker) committed(id model.TaskID) bool {
	it := w.in.Run.Items[id]
	return it != nil && it.Committed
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

// latestWriter returns the finished implement or fix record that ended last.
func (w *walker) latestWriter(pre string) *state.StepRecord {
	var best *state.StepRecord
	for _, sid := range sortedIDs(w.in.Run.Steps) {
		r := w.in.Run.Steps[sid]
		if r.State != state.StepDone || !(sid == pre+"implement" || strings.HasPrefix(sid, pre+"fix-")) {
			continue
		}
		if best == nil || !r.Ended.Before(best.Ended) {
			best = r
		}
	}
	return best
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
func (w *walker) findings(id model.TaskID, wr *state.StepRecord) []string {
	pre := TaskStepPrefix(id)
	out := nonEmpty(append([]string{wr.Report}, wr.Inputs...)...)
	// A result that ended before the latest guidance or human answer is
	// superseded.
	var answered time.Time
	for _, rid := range []string{pre + "consultant", HumanTaskStep("consultant", id)} {
		if r := w.rec(rid); r != nil && r.State == state.StepDone && r.Ended.After(answered) {
			answered = r.Ended
		}
	}
	if rv := w.rec(pre + "review"); rv != nil && rv.State == state.StepDone && rv.Status == model.StatusFail && rv.Ended.After(answered) {
		out = nonEmpty(append(out, rv.Report)...)
	}
	if cc := w.rec(pre + "code-check"); cc != nil && cc.State == state.StepDone && cc.Status == model.StatusFail && cc.Ended.After(answered) {
		out = nonEmpty(append(out, w.logInputs(cc)...)...)
	}
	return out
}

func capHitAgain(id model.TaskID) string {
	return "the writer hit its cap again after guidance on task " + string(id)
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
	a := w.agent(sid, writerRole(sid), id, t.Files, it.Tier, writerStatuses)
	a.Step.Resume, a.Step.Reason, a.Inputs = resume, reason, inputs
	return a
}

// lastFixEnd is the end time of the latest finished final fix wave.
func (w *walker) lastFixEnd() time.Time {
	var last time.Time
	for id, r := range w.in.Run.Steps {
		if state.Archived(id) || !IsFinalFix(id) || !fixDone(r) {
			continue
		}
		if r.Ended.After(last) {
			last = r.Ended
		}
	}
	return last
}

// PendingWaves lists the finished final fix waves, done or blocked, that
// ended after the latest finished final commit, in wave order. Their edits
// are not committed yet: the next final commit holds them all.
func PendingWaves(run *state.RunState) []string {
	var last time.Time
	for id, r := range run.Steps {
		if !state.Archived(id) && strings.HasPrefix(id, FinalCommitPrefix) && r.State == state.StepDone && r.Ended.After(last) {
			last = r.Ended
		}
	}
	type wave struct {
		id string
		n  int
	}
	var waves []wave
	for id, r := range run.Steps {
		if state.Archived(id) || r.State != state.StepDone || !r.Ended.After(last) {
			continue
		}
		n, ok := FinalFixRound(id)
		if !ok {
			continue
		}
		waves = append(waves, wave{id, n})
	}
	sort.Slice(waves, func(i, j int) bool { return waves[i].n < waves[j].n })
	out := make([]string, len(waves))
	for i, wv := range waves {
		out[i] = wv.id
	}
	return out
}

// fixDone reports a finished writer record that did the work: done or
// done-with-concerns, not a blocked one.
func fixDone(r *state.StepRecord) bool {
	return r.State == state.StepDone && (r.Status == model.StatusDone || r.Status == model.StatusDoneWithConcerns)
}

// answeredAfter reports a human step answered after t. An answer grants one
// more try: a later finished try ends after the answer, so the cap asks
// again.
func (w *walker) answeredAfter(id string, t time.Time) bool {
	h := w.rec(id)
	return h != nil && h.State == state.StepDone && h.Status == model.StatusAnswered && h.Ended.After(t)
}

// runFinalStarted reports that the final stage has begun: a final review, a
// fix wave or a gate has a live record in the run.
func runFinalStarted(run *state.RunState) bool {
	for id := range run.Steps {
		if !state.Archived(id) && (strings.HasPrefix(id, FinalPrefix) || strings.HasPrefix(id, GatePrefix)) {
			return true
		}
	}
	return false
}

// finalCurrent reports a finished review or gate that still stands: not
// stale, and a failure is not already answered by a later fix wave. A final
// review does not stand once work was committed that it has not seen
// (lastUnseenCommit). A final/refactor made stale only by later done fix waves
// also stands when refactorStands holds (R11).
func (w *walker) finalCurrent(id string, fixEnd time.Time) bool {
	r := w.rec(id)
	if r == nil || (IsFinalReview(id) && w.lastUnseenCommit().After(startOf(r))) {
		return false
	}
	if !w.current(id) {
		return id == FinalRefactorStep && w.isDone(id) && w.refactorStands(r, fixEnd)
	}
	return !(r.Status == model.StatusFail && fixEnd.After(r.Ended))
}

// refactorStands reports a done final/refactor that later fix waves made
// stale and that needs no re-review (R11): a done wave ended after it, it
// passed with no finding still open (refactorClean), no wave ended lost or
// blocked after it, no task or parent step ended after it (a replan's new
// work), and every open input finding of a done wave after it is left to
// final/review, which runs again or already ran after that wave. Only a
// refactor that failed or left an open finding runs again after a wave.
func (w *walker) refactorStands(r *state.StepRecord, fixEnd time.Time) bool {
	if !fixEnd.After(r.Ended) || !w.refactorClean(r) || w.notDoneWaveAfter(r.Ended) {
		return false
	}
	// In quick mode no other final review sees the edits of the waves.
	if w.quick && len(w.in.Unseen[r.ID]) > 0 {
		return false
	}
	for k, o := range w.in.Run.Steps {
		id := state.Unarchived(k)
		if (IsTaskStep(id) || strings.HasPrefix(id, ParentPrefix)) && o.Ended.After(r.Ended) {
			return false
		}
	}
	open := map[string]bool{}
	for _, f := range w.in.Run.Findings {
		if f.State == state.FindingOpen {
			open[f.ID] = true
		}
	}
	for _, wv := range w.in.Run.Waves {
		fix := w.rec(FinalFixStep(strconv.Itoa(wv.N)))
		if fix == nil || !fixDone(fix) || !fix.Ended.After(r.Ended) {
			continue
		}
		if !slices.ContainsFunc(wv.Inputs, func(id string) bool { return open[id] }) {
			continue
		}
		// recordFindings closes a wave's inputs only through a final review
		// that ends after it: final/review, when the run has it, must be that
		// review.
		if !w.quick {
			rv := w.rec(FinalReviewStep)
			if !w.finalCurrent(FinalReviewStep, fixEnd) || (rv != nil && rv.Ended.After(fix.Ended)) {
				continue
			}
		}
		return false
	}
	return true
}

// startOf is when the work of record r started; its end for a record that
// has no start time.
func startOf(r *state.StepRecord) time.Time {
	if r.Started.IsZero() {
		return r.Ended
	}
	return r.Started
}

// lastUnseenCommit is when the last commit was made that no review of its
// step covers in full and that only a final review sees: the commit of a task
// or of a parent, whose fixer has no review of its own, and a wave commit that
// a git hook changed (state.StepRecord.Unreviewed). It is the zero time when
// there is none. Archived commits count.
func (w *walker) lastUnseenCommit() time.Time {
	var last time.Time
	for k, r := range w.in.Run.Steps {
		id := state.Unarchived(k)
		if r.State != state.StepDone || !r.Ended.After(last) {
			continue
		}
		work := (IsTaskStep(id) || strings.HasPrefix(id, ParentPrefix)) && strings.HasSuffix(id, "/commit")
		if work || len(r.Unreviewed) > 0 {
			last = r.Ended
		}
	}
	return last
}

// maxReruns is how often in a row a review runs again without the human when
// no writer, wave or commit came after the review before. A step that writes a
// reviewed file each time, as a generator that a gate starts, would repeat it
// without end.
const maxReruns = 2

// lastArchived is the archived record of step id with the highest attempt, or
// nil.
func (w *walker) lastArchived(id string) *state.StepRecord {
	var best *state.StepRecord
	for k, r := range w.in.Run.Steps {
		if strings.HasPrefix(k, id+state.ArchiveMarker) && (best == nil || r.Attempt > best.Attempt) {
			best = r
		}
	}
	return best
}

// reruns is the state.StepRecord.Reruns of the next review id: 0 after new
// work, which ended at workEnd, else one more than the finished review has.
// A review that takes the place of an archived one, as when a chase ended its
// agent, keeps the count of that one.
func (w *walker) reruns(id string, workEnd time.Time) int {
	r, more := w.rec(id), 1
	if r == nil {
		r, more = w.lastArchived(id), 0
	}
	if r == nil || r.State == state.StepRunning || workEnd.After(startOf(r)) {
		return 0
	}
	return r.Reruns + more
}

// asksForReview reports that the finished review id, which is not current, may
// not run again before the human answers ask: it ran maxReruns times again in
// a row, and each answer allows one more.
func (w *walker) asksForReview(id string, workEnd time.Time, ask string) bool {
	r := w.rec(id)
	return r != nil && w.reruns(id, workEnd) > maxReruns && !w.answeredAfter(ask, r.Ended)
}

// emitReview emits review a, or the human step ask when the review may not run
// again yet (asksForReview). workEnd is when the last work ended that review a
// is due for: a writer, a wave or a commit.
func (w *walker) emitReview(a Action, workEnd time.Time, ask string) {
	id := a.Step.ID
	if r := w.rec(id); r != nil && r.State != state.StepRunning {
		a.Changed = w.changedSince(id)
	}
	if w.asksForReview(id, workEnd, ask) {
		files := "a file it covers"
		if len(a.Changed) > 0 {
			files = strings.Join(a.Changed, ", ")
		}
		w.emit(w.humanAction(ask, fmt.Sprintf("%s ran %d times in a row and each time files changed that it had not seen, now %s%s; stop what writes them, then answer to run it again",
			id, w.rec(id).Reruns+1, files, w.gatesBefore(a.Changed, w.rec(id).Ended))))
		return
	}
	a.Reruns = w.reruns(id, workEnd)
	w.emit(a)
}

// changedSince lists, sorted, the files that make the finished review id
// stale.
func (w *walker) changedSince(id string) []string {
	out := slices.Concat(w.in.Unseen[id], w.in.Changed[id])
	slices.Sort(out)
	return slices.Compact(out)
}

// gatesBefore names, for the reason of a question, the gates that ran after t
// and started before one of files changed: one of them may write the file.
func (w *walker) gatesBefore(files []string, t time.Time) string {
	var out []string
	for _, g := range w.gates() {
		id := GateStep(g.Name)
		if r := w.rec(id); r == nil || r.State != state.StepDone || !r.Ended.After(t) {
			continue
		}
		if slices.ContainsFunc(w.in.Changed[id], func(f string) bool { return slices.Contains(files, f) }) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return " (changed since " + strings.Join(out, ", ") + " started)"
}

// settledQuestion reports a human step that asks whether a review may run
// again (emitReview) and whose cause is gone: the review is current, new work
// makes it run anyway, or its task committed or left the plan.
func (w *walker) settledQuestion(id string) bool {
	if w.in.Plan == nil {
		return false
	}
	if id == HumanFinalReviewStep {
		fixEnd, workEnd := w.lastFixEnd(), w.lastFinalWork()
		return !slices.ContainsFunc(w.finalReviews(), func(rid string) bool {
			return !w.finalCurrent(rid, fixEnd) && w.asksForReview(rid, workEnd, id)
		})
	}
	task, ok := strings.CutPrefix(id, HumanTaskStep("review", ""))
	if !ok {
		return false
	}
	tid := model.TaskID(task)
	t := w.in.Plan.Tasks[tid]
	if t == nil || len(t.Children) > 0 || w.committed(tid) {
		return true
	}
	review := TaskStep(tid, "review")
	var workEnd time.Time
	if wr := w.latestWriter(TaskStepPrefix(tid)); wr != nil {
		workEnd = wr.Ended
	}
	return w.current(review) || !w.asksForReview(review, workEnd, id)
}

// lastFinalWork is when the last work ended that the final reviews are due
// for: a fix wave, or a commit only they see.
func (w *walker) lastFinalWork() time.Time {
	wave, commit := w.lastWaveEnd(), w.lastUnseenCommit()
	if commit.After(wave) {
		return commit
	}
	return wave
}

// refactorClean reports a refactor review that passed, or passed with minors
// none of which is still open: no open ledger entry of its report and its
// report not in MinorFindings.
func (w *walker) refactorClean(r *state.StepRecord) bool {
	if r.Status != model.StatusPass && r.Status != model.StatusPassMinor {
		return false
	}
	key := findingKey(r)
	if slices.Contains(w.in.Run.MinorFindings, key) {
		return false
	}
	for _, f := range w.in.Run.Findings {
		if f.Report == key && f.State == state.FindingOpen {
			return false
		}
	}
	return true
}

// lastWaveEnd is when the last final fix wave ended, whatever its status and
// live or archived; the zero time when none has.
func (w *walker) lastWaveEnd() time.Time {
	var last time.Time
	for k, r := range w.in.Run.Steps {
		if IsFinalFix(state.Unarchived(k)) && r.State != state.StepRunning && r.Ended.After(last) {
			last = r.Ended
		}
	}
	return last
}

// notDoneWaveAfter reports a final fix wave record, live or archived, that
// ended after t neither done nor done-with-concerns: a lost or blocked wave.
func (w *walker) notDoneWaveAfter(t time.Time) bool {
	for k, r := range w.in.Run.Steps {
		if IsFinalFix(state.Unarchived(k)) && r.State != state.StepRunning && !fixDone(r) && r.Ended.After(t) {
			return true
		}
	}
	return false
}

type gate struct{ Name, Cmd string }

// gates lists the gates of the always class and of every class in the branch
// diff, once per name.
func (w *walker) gates() []gate {
	var out []gate
	for _, g := range BranchGates(w.in.Cfg, w.in.BranchClasses) {
		out = append(out, gate{g.Name, g.Cmd})
	}
	return out
}

// Progress.

var (
	doneStatuses   = []model.Status{model.StatusDone, model.StatusDoneWithConcerns}
	passedStatuses = []model.Status{model.StatusPass, model.StatusPassMinor}
)

// unitDone reports a current record with one of the statuses.
func (w *walker) unitDone(id string, statuses []model.Status) bool {
	r := w.rec(id)
	return r != nil && w.current(id) && slices.Contains(statuses, r.Status)
}

// progress counts one unit per planned step: the front steps, four per
// leaf, a parent's integration check, the final reviews, the gates of the
// branch's classes and finish. Fix rounds, chases and human steps are no
// units. A unit is done when its latest record is current and passing.
func (w *walker) progress() Progress {
	var p Progress
	if w.in.Run == nil || w.in.Plan == nil {
		return p
	}
	unit := func(done bool) {
		p.Total++
		if done {
			p.Done++
		}
	}
	unit(w.isDone(StepSizeCheck))
	unit(w.planReviewPassed())
	unit(w.isDone(StepBatches))
	for _, id := range w.in.Plan.Leaves() {
		pre := TaskStepPrefix(id)
		committed := w.committed(id)
		wr := w.latestWriter(pre)
		fresh := func(step string, statuses []model.Status) bool {
			r := w.rec(pre + step)
			return committed || (w.unitDone(pre+step, statuses) && (wr == nil || !superseded(r, wr)))
		}
		unit(committed || w.unitDone(pre+"implement", doneStatuses))
		unit(fresh("code-check", []model.Status{model.StatusPass}))
		unit(fresh("review", passedStatuses))
		unit(committed)
	}
	for _, id := range w.in.Plan.Order {
		if t := w.in.Plan.Tasks[id]; len(t.Children) > 0 && t.IntegrationTest != "" {
			unit(w.parentCheckPassed(t))
		}
	}
	if !w.quick {
		unit(w.unitDone(FinalReviewStep, passedStatuses))
	}
	if pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) {
		unit(w.unitDone(FinalRefactorStep, passedStatuses))
	}
	for _, g := range w.gates() {
		unit(w.unitDone(GateStep(g.Name), []model.Status{model.StatusPass}))
	}
	unit(w.isDone(StepFinish))
	return p
}

// parentCheckSettled reports a passing integration check whose fixes, if
// any, are committed.
func (w *walker) parentCheckSettled(p *plan.Task) bool {
	pre := ParentStepPrefix(p.ID)
	r := w.rec(pre + "check")
	return r != nil && r.State == state.StepDone && r.Status == model.StatusPass &&
		(w.rec(pre+"fix-1") == nil || w.isDone(pre+"commit"))
}

// parentCheckPassed reports a current passing integration check that no
// later fix round has changed under.
func (w *walker) parentCheckPassed(p *plan.Task) bool {
	pre := ParentStepPrefix(p.ID)
	if runFinalStarted(w.in.Run) && w.parentCheckSettled(p) {
		return true
	}
	if !w.unitDone(pre+"check", []model.Status{model.StatusPass}) {
		return false
	}
	r := w.rec(pre + "check")
	for n := 1; ; n++ {
		f := w.rec(fmt.Sprintf("%sfix-%d", pre, n))
		if f == nil {
			return true
		}
		if f.Ended.After(r.Ended) {
			return false
		}
	}
}

// noLogReason names the red gates that left no log or report.
func noLogReason(gates []string) string {
	if len(gates) == 0 {
		return ""
	}
	return strings.Join(gates, ", ") + " failed: no log"
}

// reviewsPassed reports that every final review passed and is current and no
// minor finding is open, so only the gates can start a fix wave.
func (w *walker) reviewsPassed() bool {
	if len(minorReports(w.in.Run)) > 0 {
		return false
	}
	if !w.quick && !w.unitDone(FinalReviewStep, passedStatuses) {
		return false
	}
	return !pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) || w.unitDone(FinalRefactorStep, passedStatuses)
}

// missingProducer returns the first leaf in plan order producing a symbol t
// consumes that has not committed, and the first such symbol t consumes.
func (w *walker) missingProducer(id model.TaskID, t *plan.Task, deps map[model.TaskID][]model.TaskID) (model.TaskID, string) {
	for _, prod := range deps[id] {
		if w.committed(prod) {
			continue
		}
		for _, sym := range t.Consumes {
			if slices.Contains(w.in.Plan.Tasks[prod].Produces, sym) {
				return prod, sym
			}
		}
	}
	return "", ""
}

// holder is one claim on a file: the display name and the task whose work
// holds it (a leaf never waits on itself or an ancestor).
type holder struct {
	name string
	task model.TaskID
}

// sharedFile returns the holder of the first path of files, in sorted order,
// that another task holds. A holder that is id or an ancestor of id is
// skipped: the leaf and its descendants inherit that work.
func (w *walker) sharedFile(id model.TaskID, files []string, held map[string][]holder) (name, path string) {
	for _, f := range slices.Sorted(slices.Values(files)) {
		for _, h := range held[f] {
			if !w.coversTask(h.task, id) {
				return h.name, f
			}
		}
	}
	return "", ""
}

// hasWork reports that a task may have uncommitted writer work in the tree: a
// live or archived (@r) implement or fix record of it, or a BaseTree.
func (w *walker) hasWork(id model.TaskID) bool {
	if it := w.in.Run.Items[id]; it != nil && it.BaseTree != "" {
		return true
	}
	for sid := range w.in.Run.Steps {
		if IsTaskWriterStep(sid, id) {
			return true
		}
	}
	return false
}

// settled reports, without emitting anything, that a leaf has committed or
// that every leaf under a split task has.
func (w *walker) settled(t *plan.Task) bool {
	if len(t.Children) == 0 {
		return w.committed(t.ID)
	}
	for _, c := range t.Children {
		if ct := w.in.Plan.Tasks[c]; ct == nil || !w.settled(ct) {
			return false
		}
	}
	return true
}

// runningFiles maps each file held by running work to its holders, in order:
// every uncommitted task (leaf or split task) with writer work holds
// leafFiles(task) until it commits (a split task: until all its leaves have),
// then each parent whose fix step runs holds its Scope. A task dropped from
// the plan holds nothing: the plan leaves declaring its files inherit its
// work, and the mutex between plan leaves serialises them.
func (w *walker) runningFiles() map[string][]holder {
	held := map[string][]holder{}
	hold := func(files []string, h holder) {
		for _, f := range files {
			if !slices.Contains(held[f], h) {
				held[f] = append(held[f], h)
			}
		}
	}
	p := w.in.Plan
	for _, id := range p.Order {
		if t := p.Tasks[id]; t != nil && w.hasWork(id) && !w.settled(t) {
			hold(w.leafFiles(t), holder{TaskLabel(id), id})
		}
	}
	for _, id := range p.Order {
		t := p.Tasks[id]
		if t == nil || len(t.Children) == 0 {
			continue
		}
		pre := ParentStepPrefix(id) + "fix-"
		for _, sid := range sortedIDs(w.in.Run.Steps) {
			if w.in.Run.Steps[sid].State == state.StepRunning && strings.HasPrefix(sid, pre) {
				hold(w.leafFiles(t), holder{ParentLabel(id), id})
				break
			}
		}
	}
	return held
}

// chainLengths returns, for each uncommitted leaf, the number of uncommitted
// leaves on the longest produce/consume path starting at it, itself included.
func (w *walker) chainLengths(deps map[model.TaskID][]model.TaskID) map[model.TaskID]int {
	consumers := map[model.TaskID][]model.TaskID{}
	for _, id := range w.in.Plan.Leaves() {
		for _, prod := range deps[id] {
			consumers[prod] = append(consumers[prod], id)
		}
	}
	chain := map[model.TaskID]int{}
	visiting := map[model.TaskID]bool{}
	var length func(id model.TaskID) int
	length = func(id model.TaskID) int {
		if w.committed(id) || visiting[id] {
			return 0
		}
		if n, ok := chain[id]; ok {
			return n
		}
		visiting[id] = true
		best := 0
		for _, c := range consumers[id] {
			best = max(best, length(c))
		}
		visiting[id] = false
		chain[id] = best + 1
		return best + 1
	}
	for _, id := range w.in.Plan.Leaves() {
		length(id)
	}
	return chain
}
