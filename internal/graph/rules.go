package graph

import (
	"fmt"
	"runtime"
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

// PlanCommitStep keys the failure of the engine's plan-folder commit in
// RunState.AutoFailures. The commit has no step of its own.
const PlanCommitStep = "plan-commit"

// PlanReviewStep is the plan review step id.
const PlanReviewStep = "plan-review"

const (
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
	w := &walker{in: in, seen: map[string]bool{}, phase: RunPlanning, quick: in.Run != nil && in.Run.Mode == "quick"}
	if in.Run == nil || in.Cfg == nil {
		w.emit(w.humanAction("human/stuck", "the engine gave Decide no run or config"))
		return w.result()
	}
	if in.Run.Finished != nil || w.isDone("finish") {
		p := w.progress()
		p.Done = p.Total
		return Decision{Done: true, Phase: RunFinished, Progress: p}
	}
	w.control()
	w.questions()
	if msg, failed := in.Run.AutoFailures[PlanCommitStep]; failed {
		w.emit(w.humanAction("human/auto-"+PlanCommitStep, "committing the plan folder failed: "+msg))
		return w.result()
	}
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
	// phase is the stage of the earliest main-path rule not yet met.
	phase RunPhase
	// queued lists command steps waiting on a queued job, for the alert.
	queued []Alert
	// held maps files to the work holding them, set by scheduleLeaves.
	held map[string][]holder
	// jobLines holds the facts behind command steps' wait lines.
	jobLines []JobLine
}

func (w *walker) result() Decision {
	switch {
	case len(w.ready) > 0:
	case len(w.waiting) == 0:
		w.emit(w.humanAction("human/stuck", w.stuckReason()))
	case !w.anyInFlight():
		// Every wait is a scheduling hold (a file mutex or a producer)
		// that nothing in flight can release: never wait forever on holds.
		w.emit(w.humanAction("human/stuck", "no step is ready and nothing is running; blocked by: "+strings.Join(w.waiting, "; ")))
	}
	d := Decision{Ready: w.ready, Waiting: w.waiting, Phase: w.phase, Alert: w.alert(), Progress: w.progress(), JobLines: w.jobLines}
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
		w.in.Run.Mode, committed, leaves, w.in.Run.FixWaves, len(w.in.Run.MinorFindings))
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
		a = w.humanAction("human/auto-"+a.Step.ID, fmt.Sprintf("auto action %s failed: %s", a.Step.ID, msg))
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
			w.emit(w.humanAction("human/job-"+id, reason))
			return
		}
	} else if r := w.rec(id); r != nil && r.State == state.StepRunning {
		if isHuman(id) {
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

func isHuman(id string) bool { return strings.HasPrefix(id, "human/") }

// questions lists every pending question as a waiting line. A question
// holds only the steps its Blocks names, so it never empties Ready itself.
func (w *walker) questions() {
	for _, id := range sortedIDs(w.in.Run.Steps) {
		if r := w.in.Run.Steps[id]; isHuman(id) && r.State == state.StepRunning {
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
		if !isHuman(id) || r.State != state.StepRunning {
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
		step = "job-" + j.ID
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

// alertKind classifies a step that is ready or running; "" means it raises
// no alert.
func alertKind(id, reason string) string {
	switch {
	case isHuman(id):
		return AlertNeedsYou
	case strings.HasPrefix(id, "chase/"):
		return AlertLate
	case strings.HasPrefix(id, "job-") && strings.HasSuffix(id, "/chase"):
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
	default:
		return ""
	}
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

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// shellLine renders a command step's argv for `spindle run --`: each shell
// word as is when it holds only [A-Za-z0-9_./=:-], else single-quoted; the
// command always single-quoted.
func shellLine(shell []string, cmd string) string {
	words := make([]string, 0, len(shell)+1)
	for _, s := range shell {
		if s != "" && strings.IndexFunc(s, func(r rune) bool { return !isPlainShellRune(r) }) < 0 {
			words = append(words, s)
		} else {
			words = append(words, shellQuote(s))
		}
	}
	return strings.Join(append(words, shellQuote(cmd)), " ")
}

func isPlainShellRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./=:-", r)
}

// shortTree returns the first 8 characters of a tree hash.
func shortTree(tree string) string {
	if len(tree) > 8 {
		return tree[:8]
	}
	return tree
}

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
			w.emit(Action{Step: model.Step{ID: "job-" + id + "/stop", Kind: model.StepKindControl, Statuses: stoppedStatus,
				Reason: "stale: files in the job's scope changed since its tree " + shortTree(j.Tree)}})
		case in.JobState[id] == jobs.StateDeadlineMissed:
			w.emit(Action{Step: model.Step{ID: "job-" + id + "/chase", Kind: model.StepKindControl, Statuses: stoppedStatus,
				Reason: fmt.Sprintf("deadline missed for %s", j.Step)}})
		case in.JobState[id] == jobs.StateQueued && j.QueuedAt != nil:
			clock := *j.QueuedAt
			chaseID := "job-" + id + "/chase"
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
		if r.State == state.StepRunning && r.Kind == model.StepKindAgent && !r.Deadline.IsZero() && in.Now.After(r.Deadline) {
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
	w.phase = RunTasks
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
		a := w.agent(fmt.Sprintf("task-%s/replan", id), model.RoleController, id, nil, 0, []model.Status{model.StatusReplanned})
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
	if w.planReviewPassed() {
		return true
	}
	if r := w.rec(PlanReviewStep); r != nil && r.State == state.StepDone && r.Status == model.StatusNeedsHuman {
		w.emit(w.humanAction("human/plan-review", "the plan reviewer needs a human decision"))
		return false
	}
	w.emit(w.agent(PlanReviewStep, model.RolePlanReviewer, "", w.files, 0, planReviewStatus))
	return false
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
		h := w.rec("human/plan-review")
		return h != nil && h.State == state.StepDone && !r.Ended.After(h.Ended)
	}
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

func (w *walker) committed(id model.TaskID) bool {
	it := w.in.Run.Items[id]
	return it != nil && it.Committed
}

// tasks runs rules 6 and 7. It reports whether every task is done.
func (w *walker) tasks() bool {
	w.scheduleLeaves()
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
	if w.finalStarted() && w.parentCheckSettled(p) {
		// The final reviews and gates own the files from here on: a final
		// wave that edits them must not re-run the parent's check.
		return true
	}
	if h := w.rec("human/parent-" + string(p.ID)); h != nil && h.Accept && h.State == state.StepDone && h.Status == model.StatusAnswered {
		if r := w.rec(pre + "check"); r != nil && h.Ended.After(r.Ended) {
			return true // the human accepted the failing check
		}
	}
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
		a := w.agent(fmt.Sprintf("%sfix-%d", pre, n), model.RoleFixer, p.ID, w.leafFiles(p), 0, writerStatuses)
		a.Scope = w.leafFiles(p)
		if r != nil && r.Status == model.StatusFail {
			a.Inputs = w.logInputs(r)
		}
		return a
	}
	if lastFix != nil && lastFix.State == state.StepRunning {
		w.emit(fixStep(nfix))
		return false
	}
	check := w.command(pre+"check", p.ID, p.IntegrationTest)
	if r == nil || r.State != state.StepDone || w.in.Stale[r.ID] || (lastFix != nil && lastFix.Ended.After(r.Ended)) {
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
		after := time.Time{}
		if lastFix != nil {
			after = lastFix.Ended
		}
		if nfix+1 > w.in.Cfg.Thresholds.MaxFixRounds && !w.answeredAfter("human/parent-"+string(p.ID), after) {
			w.emit(w.humanAction("human/parent-"+string(p.ID), fmt.Sprintf("parent %s check still fails after %d fixes", p.ID, nfix)))
		} else {
			scope := w.leafFiles(p)
			if name, path := w.sharedFile(p.ID, scope, w.held); name != "" {
				w.wait(fmt.Sprintf("parent-%s: waits for %s (shared file %s)", p.ID, name, path))
			} else {
				w.emit(fixStep(nfix + 1))
			}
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
		a := w.agent(pre+"replan", model.RoleController, id, nil, 0, []model.Status{model.StatusReplanned})
		a.Step.Reason = it.Replan
		w.emit(a)
		return
	}
	inFlight := false
	for _, sid := range sortedIDs(w.in.Run.Steps) {
		if r := w.in.Run.Steps[sid]; strings.HasPrefix(sid, pre) && r.State == state.StepRunning && r.Kind != model.StepKindCommand {
			w.wait(sid + ": running")
			inFlight = true
		}
	}
	if inFlight {
		return
	}

	wr := w.latestWriter(pre)
	cons := w.rec(pre + "consultant")
	if cons != nil && cons.State == state.StepDone && (wr == nil || !wr.Ended.After(cons.Ended)) {
		if w.consultantResult(id, t, it, cons) {
			return
		}
	}
	if h := w.rec("human/consultant-" + string(id)); wr != nil && h != nil && h.State == state.StepDone && h.Ended.After(wr.Ended) {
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
			w.capHit(id, t, nil, capHitAgain(id))
		} else {
			w.emit(w.writerStep(wr.ID, id, t, it, "", "", w.findings(id, wr)))
		}
	case failed == model.StatusBlockedDesign:
		w.capHit(id, t, nil, "the writer reported a design block again after guidance on task "+string(id))
	case failed == model.StatusBlockedContext || failed == model.StatusNeedsContext:
		if it.ContextRounds > w.in.Cfg.Thresholds.MaxContextRounds {
			h := w.rec("human/context-" + string(id))
			if h == nil || h.State != state.StepDone || h.Ended.Before(wr.Ended) {
				w.emit(w.humanAction("human/context-"+string(id), "the brief still lacks context after "+fmt.Sprint(it.ContextRounds)+" rounds"))
				return
			}
		}
		w.emit(w.writerStep(wr.ID, id, t, it, "", "add context to brief", w.findings(id, wr)))
	}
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

// consultantResult acts on a consultant record newer than the latest writer.
// It reports whether it decided the leaf's next step.
func (w *walker) consultantResult(id model.TaskID, t *plan.Task, it state.ItemState, cons *state.StepRecord) bool {
	pre := fmt.Sprintf("task-%s/", id)
	switch {
	case cons.Status == model.StatusGuidance:
		w.emit(w.writerStep(pre+"implement", id, t, it, "", "", []string{cons.Report}))
	case cons.Status == model.StatusNeedsHuman:
		hid := "human/consultant-" + string(id)
		if h := w.rec(hid); h != nil && h.State == state.StepDone && !cons.Ended.After(h.Ended) {
			w.emit(w.writerStep(pre+"implement", id, t, it, "", "", nonEmpty(cons.Report, h.Report)))
		} else {
			w.emit(w.humanAction(hid, "the plan consultant needs a human decision: "+cons.Report))
		}
	case cons.Status == model.StatusReplan:
		// Apply normally set Replan before this; emit the replan step
		// even when the flag is gone so the leaf never stalls.
		a := w.agent(pre+"replan", model.RoleController, id, nil, 0, []model.Status{model.StatusReplanned})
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
func (w *walker) findings(id model.TaskID, wr *state.StepRecord) []string {
	pre := fmt.Sprintf("task-%s/", id)
	out := nonEmpty(append([]string{wr.Report}, wr.Inputs...)...)
	// A result that ended before the latest guidance or human answer is
	// superseded.
	var answered time.Time
	for _, rid := range []string{pre + "consultant", "human/consultant-" + string(id)} {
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

// capHit handles a spent ladder or round cap. The first hit goes to the
// consultant; a hit after the consultant gave guidance, or after a human
// answered, goes to the human, so the loop always needs the human.
func (w *walker) capHit(id model.TaskID, t *plan.Task, inputs []string, again string) {
	cons := w.rec(fmt.Sprintf("task-%s/consultant", id))
	h := w.rec("human/consultant-" + string(id))
	if (cons != nil && cons.State == state.StepDone && cons.Status == model.StatusGuidance) || (h != nil && h.State == state.StepDone) {
		w.emit(w.humanAction("human/consultant-"+string(id), again))
		return
	}
	w.consultant(id, t, inputs)
}

func (w *walker) consultant(id model.TaskID, t *plan.Task, inputs []string) {
	a := w.agent(fmt.Sprintf("task-%s/consultant", id), model.RolePlanConsultant, id, t.Files, 0, consultantStatus)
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
	a := w.agent(sid, writerRole(sid), id, t.Files, it.Tier, writerStatuses)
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
		w.emit(w.agent(pre+"review", model.RoleTaskReviewer, id, t.Files, 0, reviewStatuses))
		return
	}
	switch {
	case rv.Status == model.StatusFail:
		w.fixRound(id, t, it, []string{rv.Report})
	case rv.Status == model.StatusPass || rv.Status == model.StatusPassMinor:
		w.emit(w.auto(pre+"commit", "commit", id))
	default:
		w.emit(w.agent(pre+"review", model.RoleTaskReviewer, id, t.Files, 0, reviewStatuses))
	}
}

// fixRound emits the next fix round, or the consultant when the ladder or the
// round cap is spent.
func (w *walker) fixRound(id model.TaskID, t *plan.Task, it state.ItemState, inputs []string) {
	th := w.in.Cfg.Thresholds
	if it.Tier >= len(w.in.Cfg.Ladder(model.RoleFixer, t.Files)) || it.Rounds > th.MaxFixRounds {
		w.capHit(id, t, inputs, capHitAgain(id))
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
		if state.Archived(id) || !strings.HasPrefix(id, "final/fix-") || !fixDone(r) {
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
		if !state.Archived(id) && strings.HasPrefix(id, "final/commit-") && r.State == state.StepDone && r.Ended.After(last) {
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
		var n int
		if _, err := fmt.Sscanf(id, "final/fix-%d", &n); err != nil || id != fmt.Sprintf("final/fix-%d", n) {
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

// finalStarted reports that the final stage has begun: a final review, a fix
// wave or a gate has a live record.
func (w *walker) finalStarted() bool {
	for id := range w.in.Run.Steps {
		if !state.Archived(id) && (strings.HasPrefix(id, "final/") || strings.HasPrefix(id, "gate/")) {
			return true
		}
	}
	return false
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
	w.phase = RunFinal
	if id := fmt.Sprintf("final/fix-%d", run.FixWaves+1); w.rec(id) != nil && w.rec(id).State == state.StepRunning {
		if w.reviewsPassed() {
			w.phase = RunGates // a gate failure started this wave
		}
		w.wait(id + ": running")
		return
	}
	fixEnd := w.lastFixEnd()
	var reviews []string
	if !w.quick {
		reviews = append(reviews, finalReview)
	}
	if pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) {
		reviews = append(reviews, finalRefactor)
	}
	pending := false
	var inputs []string
	for _, id := range reviews {
		if !w.finalCurrent(id, fixEnd) {
			role := model.RoleFinalReviewer
			if id == finalRefactor {
				role = model.RoleRefactorReviewer
			}
			a := w.agent(id, role, "", w.files, 0, reviewStatuses)
			if len(run.MinorFindings) > 0 {
				a.Inputs = slices.Clone(run.MinorFindings)
			}
			w.emit(a)
			pending = true
		} else if r := w.rec(id); r.Status == model.StatusFail {
			inputs = append(inputs, r.Report)
		}
	}
	if pending {
		return
	}
	if len(inputs) > 0 || len(run.MinorFindings) > 0 {
		w.wave(append(inputs, run.MinorFindings...), "")
		return
	}
	// One commit holds every wave since the last final commit, done or
	// blocked, once the re-reviews pass. It is named after the latest wave.
	if waves := PendingWaves(run); len(waves) > 0 {
		if w.reviewsPassed() {
			w.phase = RunGates // the wave a gate failure started
		}
		last := waves[len(waves)-1]
		w.emit(w.auto("final/commit-"+strings.TrimPrefix(last, "final/fix-"), "commit", ""))
		return
	}

	w.phase = RunGates
	pending = false
	var failed, noLog []string
	failedAny := false
	for _, g := range w.gates() {
		id := "gate/" + g.Name
		r := w.rec(id)
		switch {
		case w.finalCurrent(id, fixEnd) && r.Status == model.StatusPass:
		case w.finalCurrent(id, fixEnd) && r.Status == model.StatusFail:
			// A red gate always forms a wave, with or without a log.
			in := w.logInputs(r)
			if len(in) == 0 {
				if r.Report != "" {
					in = []string{r.Report}
				} else {
					in = []string{id}
					noLog = append(noLog, id)
				}
			}
			failed = append(failed, in...)
			failedAny = true
		default:
			w.emit(w.command(id, "", g.Cmd))
			pending = true
		}
	}
	if pending {
		return
	}
	if failedAny {
		w.wave(failed, noLogReason(noLog))
		return
	}
	w.phase = RunFinishing
	if len(w.in.DirtyPaths) > 0 {
		w.emit(w.humanAction("human/stuck", "every check is green but the tree has uncommitted paths: "+strings.Join(w.in.DirtyPaths, ", ")))
		return
	}
	w.emit(Action{Step: model.Step{ID: "finish", Kind: model.StepKindFinish,
		Statuses: []model.Status{model.StatusMerged, model.StatusAbandoned}}})
}

// wave emits the next final fix wave with every open finding as input.
func (w *walker) wave(inputs []string, reason string) {
	run := w.in.Run
	if run.FixWaves >= w.in.Cfg.Thresholds.MaxFixWaves && !w.answeredAfter("human/fix-waves", w.lastFixEnd()) {
		w.emit(w.humanAction("human/fix-waves", fmt.Sprintf("%d fix waves did not converge", run.FixWaves)))
		return
	}
	id := fmt.Sprintf("final/fix-%d", run.FixWaves+1)
	if r := w.rec(id); r != nil && r.State == state.StepDone && !fixDone(r) {
		if h := w.rec("human/fix-waves"); h == nil || h.State != state.StepDone || !h.Ended.After(r.Ended) {
			w.emit(w.humanAction("human/fix-waves", fmt.Sprintf("%s ended %s", id, r.Status)))
			return
		}
	}
	a := w.agent(id, model.RoleFixer, "", w.files, 0, writerStatuses)
	a.Inputs = slices.Clone(inputs)
	a.Step.Reason = reason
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
	unit(w.isDone("size-check"))
	unit(w.planReviewPassed())
	unit(w.isDone("batches"))
	for _, id := range w.in.Plan.Leaves() {
		pre := fmt.Sprintf("task-%s/", id)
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
		unit(w.unitDone(finalReview, passedStatuses))
	}
	if pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) {
		unit(w.unitDone(finalRefactor, passedStatuses))
	}
	for _, g := range w.gates() {
		unit(w.unitDone("gate/"+g.Name, []model.Status{model.StatusPass}))
	}
	unit(w.isDone("finish"))
	return p
}

// parentCheckSettled reports a passing integration check whose fixes, if
// any, are committed.
func (w *walker) parentCheckSettled(p *plan.Task) bool {
	pre := "parent-" + string(p.ID) + "/"
	r := w.rec(pre + "check")
	return r != nil && r.State == state.StepDone && r.Status == model.StatusPass &&
		(w.rec(pre+"fix-1") == nil || w.isDone(pre+"commit"))
}

// parentCheckPassed reports a current passing integration check that no
// later fix round has changed under.
func (w *walker) parentCheckPassed(p *plan.Task) bool {
	pre := "parent-" + string(p.ID) + "/"
	if w.finalStarted() && w.parentCheckSettled(p) {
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
	if len(w.in.Run.MinorFindings) > 0 {
		return false
	}
	if !w.quick && !w.unitDone(finalReview, passedStatuses) {
		return false
	}
	return !pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) || w.unitDone(finalRefactor, passedStatuses)
}

// scheduleLeaves is rule 6: it visits the uncommitted leaves longest
// remaining dependency chain first, then in plan order, so Ready keeps that
// order. There is no batch barrier. A leaf without an implement record
// starts once every leaf producing a symbol it consumes has committed and no
// running work, running parent fix or earlier-started leaf holds a file it
// declares. Once it has writer work (hasWork) it proceeds whatever happens to
// its producers later.
func (w *walker) scheduleLeaves() {
	p := w.in.Plan
	deps := p.Deps()
	chain := w.chainLengths(deps)
	var order []model.TaskID
	for _, id := range p.Leaves() {
		if !w.committed(id) {
			order = append(order, id)
		}
	}
	slices.SortStableFunc(order, func(a, b model.TaskID) int { return chain[b] - chain[a] })

	held := w.runningFiles()
	w.held = held
	for _, id := range order {
		t := p.Tasks[id]
		if t == nil {
			continue
		}
		if w.item(id, t).Replan != "" || w.hasWork(id) {
			w.leaf(id, t)
			continue
		}
		if prod, sym := w.missingProducer(id, t, deps); prod != "" {
			w.wait(fmt.Sprintf("task-%s: waits for task-%s (consumes %s)", id, prod, sym))
			continue
		}
		if name, path := w.sharedFile(id, t.Files, held); name != "" {
			w.wait(fmt.Sprintf("task-%s: waits for %s (shared file %s)", id, name, path))
			continue
		}
		before := len(w.ready)
		w.leaf(id, t)
		if len(w.ready) > before {
			for _, f := range t.Files {
				held[f] = append(held[f], holder{"task-" + string(id), id})
			}
		}
	}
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
	pre := fmt.Sprintf("task-%s/", id)
	for sid := range w.in.Run.Steps {
		if strings.HasPrefix(sid, pre+"implement") || strings.HasPrefix(sid, pre+"fix-") {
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
			hold(w.leafFiles(t), holder{"task-" + string(id), id})
		}
	}
	for _, id := range p.Order {
		t := p.Tasks[id]
		if t == nil || len(t.Children) == 0 {
			continue
		}
		pre := "parent-" + string(id) + "/fix-"
		for _, sid := range sortedIDs(w.in.Run.Steps) {
			if w.in.Run.Steps[sid].State == state.StepRunning && strings.HasPrefix(sid, pre) {
				hold(w.leafFiles(t), holder{"parent-" + string(id), id})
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
