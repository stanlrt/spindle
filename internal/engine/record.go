package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/review"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
)

// DoneOpts carries the optional arguments of Done.
type DoneOpts struct {
	ReportFile, AgentID, PlanPath string
	InputTokens, OutputTokens     *int
	Tokens                        *int
}

// inheritInputs reports whether a re-emitted step with no Action.Inputs
// falls back to its live record's Inputs. A final reviewer does not: the
// graph sets its Inputs from RunState.MinorFindings on every emission, so a
// re-run after a fix wave that consumed every minor must start with nil
// Inputs, not the live record's stale list.
func inheritInputs(id string) bool {
	return !graph.IsFinalReview(id)
}

// markRunning records every ready agent, human, control and finish step as
// running, writes the briefs and fills the step's brief, report and workers.
func (p *pass) markRunning(d *graph.Decision) error {
	tree, err := p.snapshot()
	if err != nil {
		return err
	}
	for i := range d.Ready {
		a := &d.Ready[i]
		s := &a.Step
		if s.Kind == model.StepKindCommand || s.Kind == model.StepKindAuto {
			if s.Kind == model.StepKindCommand {
				s.Workers = p.workerCount()
			}
			continue
		}
		// prev gives the attempt number and the fix-wave base tree; an
		// archived record counts for those. Inputs fall back to the live
		// record only: an archived attempt's inputs may belong to an old plan.
		live := p.rs.Steps[s.ID]
		prev := live
		if prev == nil {
			prev = p.lastArchived(s.ID)
		}
		rec := &state.StepRecord{ID: s.ID, Kind: s.Kind, Role: s.Role, Task: s.Task, State: state.StepRunning,
			Statuses: s.Statuses, Model: s.Model, Started: p.stamp(), Deadline: s.Deadline,
			Reason: s.Reason, BaseTree: tree, Attempt: 1, Inputs: a.Inputs}
		recordDispatch(rec, *s)
		if s.ID == graph.PlanReviewStep {
			// A new plan review: a stray result of an archived one is no
			// longer the D2 drop.
			p.rs.StalePlanReview = false
		}
		if live != nil && len(rec.Inputs) == 0 && inheritInputs(s.ID) {
			rec.Inputs = live.Inputs
		}
		if prev != nil {
			rec.Attempt = prev.Attempt + 1
			// The previous attempt's facts must not answer for this one:
			// spindle done would otherwise refuse this attempt's own agent id.
			if err := p.store.RemoveFacts(s.ID); err != nil {
				return err
			}
			// A re-emitted fix wave keeps the tree its first attempt started
			// from, so the wave commit holds every attempt's edits.
			if strings.HasPrefix(s.ID, graph.FinalPrefix+"fix-") && prev.BaseTree != "" {
				rec.BaseTree = prev.BaseTree
			}
		}
		if len(a.Scope) > 0 {
			rec.Scope = a.Scope
		}
		if t := p.leaf(s.Task); t != nil && graph.IsTaskStep(s.ID) {
			if len(rec.Scope) == 0 {
				rec.Scope = lit(t.Files)
			}
			if s.ID == graph.TaskStep(s.Task, "implement") && p.rs.Items[s.Task] == nil {
				p.rs.Items[s.Task] = &state.ItemState{Tier: graph.StartTier(p.cfg, t)}
			}
			if it := p.rs.Items[s.Task]; it != nil {
				rec.Round = it.Rounds
				if graph.IsWriter(s.Role) {
					rec.Tier = it.Tier
				}
				if s.ID == graph.TaskStep(s.Task, "implement") && it.BaseTree == "" {
					base, err := p.inheritedBase(s.Task, tree)
					if err != nil {
						return err
					}
					it.BaseTree = base
				}
			}
		} else if strings.HasPrefix(s.ID, graph.FinalPrefix+"fix-") {
			rec.Tier = 0
		}
		if s.Kind == model.StepKindAgent {
			if err := p.writeBrief(a, rec, tree); err != nil {
				p.note(s.ID, s.Task, "brief for %s not built: %v", s.ID, err)
				return fmt.Errorf("%s: %w", s.ID, err)
			}
			if graph.IsWriter(s.Role) {
				s.Workers = p.workerCount()
			}
		}
		p.rs.Steps[s.ID] = rec
	}
	return p.save()
}

func (p *pass) workerCount() int {
	if !p.workersN {
		p.workersN = true
		p.workers = 1
		if smp, err := hostSample(); err == nil {
			p.workers = workersFor(smp, p.cfg)
		}
	}
	return p.workers
}

// writeBrief writes the brief (and review package) of an agent step and sets
// the step's brief and report paths.
func (p *pass) writeBrief(a *graph.Action, rec *state.StepRecord, tree string) error {
	s := &a.Step
	var parts []string
	task := p.leaf(s.Task)
	switch {
	case (graph.IsWriter(s.Role) || s.Role == model.RoleTaskReviewer || s.Role == model.RolePlanConsultant) && task != nil:
		text, err := review.Brief(p.ctx, p.repo, p.plan, s.Task, "", p.cfg.Review.InstructionFiles)
		if err != nil {
			return err
		}
		parts = append(parts, strings.TrimRight(text, "\n"))
	case s.Role == model.RolePlanReviewer:
		parts = append(parts, "# Plan review\n\nPlan: "+p.rs.PlanPath)
	default:
		parts = append(parts, "# "+s.ID)
	}
	if s.Reason != "" {
		parts = append(parts, "## Reason\n\n"+s.Reason)
	}
	if len(rec.Inputs) > 0 {
		parts = append(parts, "## Inputs\n\n- "+strings.Join(rec.Inputs, "\n- "))
	}
	if s.Role != model.RoleController {
		parts = append(parts, searchSection(p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch))
	}
	switch s.Role {
	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
		opts := review.PackageOptions{Base: p.rs.BaseCommit, Head: tree, Cap: max(p.cfg.Review.ContextCap, 1), InstructionFiles: p.cfg.Review.InstructionFiles}
		if s.Role == model.RoleTaskReviewer && task != nil {
			if it := p.rs.Items[s.Task]; it != nil && it.BaseTree != "" {
				opts.Base = it.BaseTree
			}
			opts.Paths = lit(task.Files)
		}
		text, err := review.BuildPackage(p.ctx, p.repo, opts)
		if err != nil {
			return err
		}
		pkg := p.store.PackagePath(s.ID, rec.Attempt)
		if err := os.WriteFile(pkg, []byte(text), 0o644); err != nil {
			return err
		}
		parts = append(parts, "## Review package\n\n"+pkg)
	case model.RoleImplementer, model.RoleFixer, model.RolePlanReviewer, model.RoleUIText,
		model.RoleUIVision, model.RolePlanConsultant, model.RoleController:
		// No review package for these roles.
	}
	if graph.IsWriter(s.Role) && task != nil && task.Test != "" {
		parts = append(parts, "## Run\n\n"+graph.RunLine(s.ID, p.cfg.Commands.ShellArgv(runtime.GOOS), task.Test)+
			"\n\nCopy this line; never type a step id.")
	}
	path := p.store.BriefPath(s.ID, rec.Attempt)
	if err := os.WriteFile(path, []byte(strings.Join(parts, "\n\n")+"\n"), 0o644); err != nil {
		return err
	}
	s.Brief = path
	if s.Role != model.RoleController {
		s.Report = p.store.ReportPath(s.ID, rec.Attempt)
	}
	return nil
}

// searchSection is the brief section that tells an agent whether it may start
// read-only search subagents (spec section 10.3, nested_search). The spindle
// loop skill names both texts.
func searchSection(nested bool) string {
	if nested {
		return "## Search\n\nYou may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews."
	}
	return "## Context (controller search)\n\nDo not start subagents. The controller searched the code before dispatch; its file:line findings follow."
}

// Done records the result of a running step.
func Done(ctx context.Context, repoRoot, stepID string, status model.Status, opts DoneOpts, o Options) error {
	p, err := openPass(ctx, repoRoot, o, true)
	if err != nil {
		return err
	}
	defer p.close()
	p.buffering = true
	err = p.done(stepID, status, opts)
	if err == nil || errors.Is(err, ErrResultDropped) {
		p.flush()
	}
	return err
}

// ErrResultDropped is returned by Done when the plan changed the step's task
// while the step ran: the result is not applied and the step is emitted again.
var ErrResultDropped = errors.New("result dropped: the plan changed its task; the step will be emitted again")

func (p *pass) done(stepID string, status model.Status, opts DoneOpts) error {
	var err error
	rec := p.rs.Steps[stepID]
	switch {
	case rec == nil && strings.HasPrefix(stepID, graph.ChasePrefix) && p.lastArchived(stepID) != nil:
		// endMootChase archived it when its target finished.
		return fmt.Errorf("step %s is not running", stepID)
	case rec == nil && stepID == graph.PlanReviewStep && p.archivedRunningPlanReview():
		// A replan archived it while it ran (D2): the plan it reviewed is
		// gone, and a new plan review is emitted.
		p.note(stepID, "", "result of %s dropped: a replan archived it", stepID)
		if err := p.save(); err != nil {
			return err
		}
		p.writeStatus(nil, nil)
		return ErrResultDropped
	case rec == nil:
		return fmt.Errorf("unknown step %s", stepID)
	case rec.State != state.StepRunning:
		return fmt.Errorf("step %s is not running", stepID)
	case p.rs.Finished != nil:
		return fmt.Errorf("run %s is finished", p.rs.ID)
	}

	var rep *report.Report
	reportPath := ""
	if rec.Kind == model.StepKindAgent && rec.Role != model.RoleController && rec.Role != "" {
		reportPath = opts.ReportFile
		if reportPath == "" {
			reportPath = p.store.ReportPath(rec.ID, rec.Attempt)
		}
		reportPath, _ = filepath.Abs(reportPath)
		if rep, err = report.ParseFile(reportPath); err != nil {
			return err
		}
		if err := report.Validate(rep, rec.Role, rec.Statuses); err != nil {
			return fmt.Errorf("%s: %w", reportPath, err)
		}
		if status != "" && status != rep.Status {
			return fmt.Errorf("status %s does not match report status %s", status, rep.Status)
		}
		status = rep.Status
	} else {
		if status == "" {
			return fmt.Errorf("step %s needs a status (%s)", stepID, statusList(rec.Statuses))
		}
		if len(rec.Statuses) > 0 && !slices.Contains(rec.Statuses, status) {
			return fmt.Errorf("status %s not allowed for %s (allowed: %s)", status, stepID, statusList(rec.Statuses))
		}
	}

	all, err := jobs.List(p.store.JobsDir())
	if err != nil {
		return err
	}
	liveJobs, livePIDs, err := stepLiveWork(p.store, p.root, p.rs.ID, p.cfg, stepID)
	if err != nil {
		return err
	}
	if len(liveJobs) > 0 {
		return fmt.Errorf("step %s has a live job %s (spindle stop %s)", stepID, liveJobs[0], liveJobs[0])
	}
	if len(livePIDs) > 0 {
		pids := make([]string, len(livePIDs))
		for i, pid := range livePIDs {
			pids[i] = strconv.Itoa(pid)
		}
		return fmt.Errorf("step %s still has processes: %s (spindle stop --step %s)", stepID, strings.Join(pids, ", "), stepID)
	}
	if opts, err = p.withFacts(stepID, opts); err != nil {
		return err
	}

	var answer *answerInfo
	if graph.IsHumanStep(stepID) {
		if answer, err = p.checkAnswer(rec, opts.ReportFile); err != nil {
			return err
		}
	}
	if status == model.StatusReplanned && strings.HasSuffix(stepID, "/replan") {
		if p.rs.Mode == "quick" && opts.PlanPath == "" {
			return fmt.Errorf("step %s needs --plan <path> in quick mode", stepID)
		}
		if err := p.checkReplanPlan(opts.PlanPath); err != nil {
			return err
		}
	}

	// A result for a task the plan changed under it is dropped.
	if graph.IsTaskStep(stepID) && rec.Role != model.RoleController && rec.Kind == model.StepKindAgent {
		t := p.leaf(rec.Task)
		if t == nil || !slices.Equal(lit(t.Files), rec.Scope) {
			p.note(stepID, rec.Task, "result of %s dropped: the plan changed its task", stepID)
			p.archive(stepID)
			if err := p.save(); err != nil {
				return err
			}
			p.writeStatus(nil, nil)
			return ErrResultDropped
		}
	}

	tree, err := p.snapshot()
	if err != nil {
		return err
	}
	rec.State, rec.Status, rec.Ended, rec.Tree = state.StepDone, status, p.stamp(), tree
	rec.AgentID = opts.AgentID
	rec.InputTokens, rec.OutputTokens, rec.Tokens = opts.InputTokens, opts.OutputTokens, opts.Tokens
	if reportPath != "" {
		rec.Report = reportPath
	}
	if rec.Scope, err = p.scopeOf(rec, rep); err != nil {
		return err
	}
	if answer != nil {
		if err := p.recordAnswer(rec, answer); err != nil {
			return err
		}
	}
	p.finishRecord(rec, rep)
	p.ledgers(frictionEvents(rec, rep))
	if rec.Kind == model.StepKindAgent {
		endMootChase(p, stepID)
	}

	switch {
	case (stepID == graph.TaskStep(rec.Task, "implement") || strings.HasPrefix(stepID, graph.TaskStepPrefix(rec.Task)+"fix-")) &&
		(status == model.StatusDone || status == model.StatusDoneWithConcerns) && p.plan != nil:
		// A fixer can write undeclared files too (W1-N3), so its result is
		// promoted like an implement result.
		if err := p.promotion(rec); err != nil {
			return err
		}
	case stepID == graph.PlanReviewStep && status == model.StatusFixed:
		if err := p.planReviewFixed(); err != nil {
			return err
		}
	case status == model.StatusReplanned && strings.HasSuffix(stepID, "/replan"):
		if err := p.replanned(rec, opts.PlanPath); err != nil {
			return err
		}
	case strings.HasPrefix(stepID, graph.ChasePrefix):
		p.chased(strings.TrimPrefix(stepID, graph.ChasePrefix), status)
	case strings.HasPrefix(stepID, graph.JobPrefix) && (strings.HasSuffix(stepID, "/stop") || strings.HasSuffix(stepID, "/chase")) && status == model.StatusStopped:
		id := strings.TrimSuffix(strings.TrimPrefix(stepID, graph.JobPrefix), "/stop")
		id = strings.TrimSuffix(id, "/chase")
		if j, err := jobs.Get(p.store.JobsDir(), id); err == nil && jobs.Alive(j) {
			if err := jobs.Stop(p.store.JobsDir(), id); err != nil {
				return err
			}
		}
	case strings.HasPrefix(stepID, graph.HumanJobStep("")):
		js := jobsByStep(all)[strings.TrimPrefix(stepID, graph.HumanJobStep(""))]
		if len(js) > 0 {
			rec.JobID = js[len(js)-1].ID
		}
	case stepID == graph.HumanAutoStep(graph.PlanCommitStep):
		if pl, err := plan.ParseFile(p.rs.PlanPath); err == nil {
			if err := p.commitPlanFolderOrAsk(pl); err != nil {
				return err
			}
		}
	case stepID == "finish":
		if err := p.finishRun(string(status), all); err != nil {
			return err
		}
	}
	if err := p.save(); err != nil {
		return err
	}
	if stepID == "finish" {
		p.unbindRun()
	}
	p.writeStatus(nil, nil)
	return nil
}

// unbindRun drops the run's binding once the finished run is saved, so a
// failed sweep or save leaves the run bound. A leftover binding is harmless
// (Find skips finished runs), so an unbind error is a note, not a failure.
func (p *pass) unbindRun() {
	if err := runbind.Unbind(p.store.Dir); err != nil {
		p.note("", "", "unbind run from its owner: %v", err)
		_ = p.save()
	}
}

// withFacts fills the agent id and token counts opts leaves out from the
// facts the harness stored for step (S0.2). A given flag that differs from a
// stored fact is refused. Each count is compared with the fact of the same
// name only: a total and a split are not compared, since a harness total may
// count tokens the split does not.
func (p *pass) withFacts(step string, opts DoneOpts) (DoneOpts, error) {
	f, ok, err := p.store.ReadFacts(step)
	if err != nil || !ok {
		return opts, err
	}
	switch {
	case opts.AgentID == "":
		opts.AgentID = f.AgentID
	case f.AgentID != "" && f.AgentID != opts.AgentID:
		return opts, fmt.Errorf("--agent-id %s does not match the observed %s", opts.AgentID, f.AgentID)
	}
	for _, c := range []struct {
		flag     string
		given    **int
		observed *int
	}{
		{"--input-tokens", &opts.InputTokens, f.InputTokens},
		{"--output-tokens", &opts.OutputTokens, f.OutputTokens},
		{"--tokens", &opts.Tokens, f.Tokens},
	} {
		switch {
		case c.observed == nil:
			// Nothing observed: the flag, if any, stands.
		case *c.given == nil:
			v := *c.observed
			*c.given = &v
		case **c.given != *c.observed:
			return opts, fmt.Errorf("%s %d does not match the observed %d", c.flag, **c.given, *c.observed)
		}
	}
	return opts, nil
}

// frictionEvents turns each friction entry of rep into one friction ledger
// event of rec's step.
func frictionEvents(rec *state.StepRecord, rep *report.Report) []state.LedgerEvent {
	if rep == nil {
		return nil
	}
	evs := make([]state.LedgerEvent, 0, len(rep.Friction))
	for _, text := range rep.Friction {
		evs = append(evs, state.LedgerEvent{Kind: state.KindFriction, Step: rec.ID, Task: rec.Task, Text: text})
	}
	return evs
}

func statusList(ss []model.Status) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = string(s)
	}
	return strings.Join(out, " ")
}

type answerInfo struct {
	file string
	q    *ask.Question
	a    *ask.Answer
}

// checkAnswer validates the answer file of a human step before any write.
func (p *pass) checkAnswer(rec *state.StepRecord, file string) (*answerInfo, error) {
	if file == "" {
		return nil, fmt.Errorf("human step %s needs --file (the answer file)", rec.ID)
	}
	if rec.Question == "" {
		return nil, fmt.Errorf("human step %s has no question (ask with spindle ask --step %s)", rec.ID, rec.ID)
	}
	q, err := ask.ParseFile(rec.Question)
	if err != nil {
		return nil, err
	}
	a, err := ask.ParseAnswerFile(file)
	if err != nil {
		return nil, err
	}
	if err := ask.CheckAnswer(q, a); err != nil {
		return nil, err
	}
	return &answerInfo{file: file, q: q, a: a}, nil
}

func (p *pass) recordAnswer(rec *state.StepRecord, ai *answerInfo) error {
	b, err := os.ReadFile(ai.file)
	if err != nil {
		return err
	}
	dst := p.store.AnswerPath(rec.ID, rec.Attempt)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		return err
	}
	rec.Report = dst
	rec.Accept = ai.a.Accept
	text := "open"
	if ai.a.Choice != nil {
		text = ai.q.Options[*ai.a.Choice-1].Label
	}
	if n := strings.TrimSpace(ai.a.Note); n != "" {
		text += " — " + n
	}
	p.rs.Answers[rec.ID] = text
	p.ledger(state.LedgerEvent{Kind: state.KindAnswer, Step: rec.ID, Task: rec.Task, Text: ai.q.ID + ": " + text})
	return nil
}

// planReviewFixed handles `done plan-review fixed` (reading 9).
func (p *pass) planReviewFixed() error {
	h, err := planHash(p.rs.PlanPath)
	if err != nil || h == p.rs.PlanHash {
		return err
	}
	if err := p.adoptPlan(h); err != nil {
		return err
	}
	delete(p.rs.Steps, "size-check")
	delete(p.rs.Steps, "batches")
	p.rs.Batches = nil
	p.ledger(state.LedgerEvent{Kind: state.KindReplan, Step: graph.PlanReviewStep, Text: "plan review fixes"})
	p.loadPlan()
	return nil
}

// checkReplanPlan parses and validates the plan a replan hands over, before
// anything is written.
func (p *pass) checkReplanPlan(planPath string) error {
	path := p.rs.PlanPath
	if planPath != "" {
		abs, err := filepath.Abs(planPath)
		if err != nil {
			return err
		}
		path = abs
	}
	pl, err := plan.ParseFile(path)
	if err != nil {
		return err
	}
	if errs := pl.Validate(p.cfg.PlanLimits()); len(errs) > 0 {
		return errJoin(errs)
	}
	return nil
}

// replanned handles `done task-<id>/replan replanned`.
func (p *pass) replanned(rec *state.StepRecord, planPath string) error {
	if planPath != "" {
		abs, err := filepath.Abs(planPath)
		if err != nil {
			return err
		}
		p.rs.PlanPath = abs
	}
	pl, err := plan.ParseFile(p.rs.PlanPath)
	if err != nil {
		return err
	}
	if errs := pl.Validate(p.cfg.PlanLimits()); len(errs) > 0 {
		return errJoin(errs)
	}
	h, err := planHash(p.rs.PlanPath)
	if err != nil {
		return err
	}
	// The same plan (gap 56): nothing it planned changed, so the done steps,
	// the plan reviews, the size check and the batches stay. A plan the
	// engine adopted while the replan ran (drift on a Next between the
	// in-place edit and this result) is a changed plan, not a kept one.
	if h == p.rs.PlanHash && !p.planAdoptedSince(rec.Started) {
		p.ledger(state.LedgerEvent{Kind: state.KindReplanKept, Step: rec.ID, Task: rec.Task, Text: replanKept})
		return nil
	}
	if err := p.adoptPlan(h); err != nil {
		return err
	}
	if len(pl.Leaves()) > 1 {
		p.rs.Mode = "plan"
	}
	for _, id := range []string{"size-check", "batches"} {
		delete(p.rs.Steps, id)
	}
	// A running plan review is archived, so its late result is dropped
	// (D2); a finished one is deleted.
	archiveRunningPlanReview(p)
	delete(p.rs.Steps, graph.PlanReviewStep)
	p.rs.Batches = nil
	p.rs.PlanReviews = 0
	tid := string(rec.Task)
	for _, key := range sortedKeys(p.rs.Steps) {
		if state.Archived(key) {
			continue
		}
		if strings.HasPrefix(key, graph.TaskStepPrefix(rec.Task)) || key == graph.HumanTaskStep("consultant", rec.Task) || key == graph.HumanTaskStep("context", rec.Task) {
			p.archive(key)
		}
	}
	p.ledger(state.LedgerEvent{Kind: state.KindReplan, Step: rec.ID, Task: rec.Task, Text: "replanned task " + tid})
	p.loadPlan()
	// A leaf that keeps its id gets the start tier of its current risk tags,
	// as on its first emission.
	if it, t := p.rs.Items[rec.Task], p.leaf(rec.Task); it != nil && !it.Committed && t != nil && len(t.Children) == 0 {
		it.Tier = graph.StartTier(p.cfg, t)
	}
	return nil
}

func sortedKeys(m map[string]*state.StepRecord) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// chased handles the result of a chase step for the agent step it names.
// A chase that reports after its target finished changes nothing: the
// target's result already landed.
func (p *pass) chased(target string, status model.Status) {
	t := p.rs.Steps[target]
	if t == nil {
		return
	}
	if t.State != state.StepRunning {
		p.note(target, t.Task, "%s already finished; chase ignored", target)
		return
	}
	switch status {
	case model.StatusStopped:
		p.archive(target)
		p.note(target, t.Task, "%s stopped by chase; it is emitted again", target)
	case model.StatusAnswered:
		t.Deadline = p.now.Add(time.Duration(p.cfg.Deadlines.AgentMinutes) * time.Minute)
	case model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
		model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext,
		model.StatusPass, model.StatusPassMinor, model.StatusFail, model.StatusFixed,
		model.StatusNeedsHuman, model.StatusReplan, model.StatusGuidance,
		model.StatusReplanned, model.StatusMerged, model.StatusAbandoned:
		// A chase answers only with stopped or answered.
	}
}

// endMootChase archives the running chase of target, which just finished:
// the chase has nothing left to chase, and a late result for it fails as
// not running.
func endMootChase(p *pass, target string) {
	id := graph.ChaseStep(target)
	if c := p.rs.Steps[id]; c != nil && c.State == state.StepRunning {
		p.archive(id)
		p.note(id, c.Task, "%s finished while chased; chase ended", target)
	}
}

// replanKept is the ledger text of a replan that kept the plan.
const replanKept = "replan kept the plan; done steps stay"

// planAdoptedSince reports whether the engine adopted a plan version at or
// after t: a drift, a plan-review fix or another task's replan. An unread
// ledger counts as adopted, so a replan then archives as before gap 56.
func (p *pass) planAdoptedSince(t time.Time) bool {
	evs, err := p.store.ReadLedger()
	if err != nil {
		return true
	}
	for _, ev := range evs {
		if ev.Time.Before(t) {
			continue
		}
		if ev.Kind == state.KindPlanDrift || ev.Kind == state.KindReplan {
			return true
		}
	}
	return false
}

// archiveRunningPlanReview archives the plan-review step if it runs: the
// plan it reviews is replaced, and its late result is dropped rather than
// landing on an unknown step (D2). Its chase, if any, ends with it.
func archiveRunningPlanReview(p *pass) {
	if r := p.rs.Steps[graph.PlanReviewStep]; r != nil && r.State == state.StepRunning {
		p.archive(graph.PlanReviewStep)
		p.rs.StalePlanReview = true
		p.note(graph.PlanReviewStep, "", "plan-review ran while the plan was replaced; archived")
		endMootChase(p, graph.PlanReviewStep)
	}
}

// archivedRunningPlanReview reports whether the latest archived plan-review
// was archived while it ran and no plan-review has started since.
func (p *pass) archivedRunningPlanReview() bool {
	r := p.lastArchived(graph.PlanReviewStep)
	return p.rs.StalePlanReview && r != nil && r.State == state.StepStale
}

// recordDispatch copies the dispatch facts the step was emitted with onto
// its record, so a reprint shows the same effort, advisor and resume.
func recordDispatch(rec *state.StepRecord, s model.Step) {
	rec.Effort, rec.Advisor, rec.Resume = s.Effort, s.Advisor, s.Resume
}

// finishRun ends the run: summary, stop alive jobs, sweep every leftover.
func (p *pass) finishRun(outcome string, all []jobs.Job) error {
	end := p.stamp()
	p.rs.Finished = &end
	p.rs.Outcome = outcome
	if err := p.writeSummary(end); err != nil {
		return err
	}
	for _, j := range all {
		if jobs.Alive(j) {
			if err := jobs.Stop(p.store.JobsDir(), j.ID); err != nil {
				return err
			}
			p.note(j.Step, "", "stopped job %s at run end", j.ID)
		}
	}
	_, err := jobs.SweepTagged(p.store.JobsDir(), jobs.RunToken(p.root, p.rs.ID), nil, true, nil)
	return err
}

func (p *pass) writeSummary(end time.Time) error {
	rs := p.rs
	s := metrics.RunSummary{Run: rs.ID, Label: rs.Label, Mode: rs.Mode, PlanPath: rs.PlanPath, Branch: rs.Branch,
		Outcome: rs.Outcome, Started: rs.Created, Finished: end}
	if p.plan != nil {
		s.Tasks = len(p.plan.Leaves())
	}
	for key, r := range rs.Steps {
		if state.Archived(key) {
			continue
		}
		if r.State == state.StepDone {
			s.Steps++
		}
		if strings.Contains(key, "/fix-") {
			s.FixRounds++
		}
	}
	if evs, err := p.store.ReadLedger(); err == nil {
		for _, ev := range evs {
			switch ev.Kind {
			case state.KindEscalation:
				s.Escalations++
			case state.KindFriction:
				s.Friction = append(s.Friction, ev.Step+": "+ev.Text)
			}
		}
	}
	entries, _, _ := metrics.ReadAll(p.root)
	for _, e := range entries {
		if e.Run != rs.ID {
			continue
		}
		if e.InputTokens != nil {
			s.InputTokens += *e.InputTokens
		}
		if e.OutputTokens != nil {
			s.OutputTokens += *e.OutputTokens
		}
		if e.TotalTokens != nil {
			s.TotalTokens += *e.TotalTokens
		}
	}
	c := p.costOf()
	s.CostUSD, s.CostEstimated, s.CostPartial = c.USD, c.Estimated, c.Partial
	return metrics.WriteRunSummary(p.root, s)
}

// archive moves a live record to the next free <id>@r<n> key, so its attempt
// number and base tree survive and the graph still sees the step's work. A
// running record ends as stale: nothing runs under an archived key.
func (p *pass) archive(id string) {
	r := p.rs.Steps[id]
	if r == nil {
		return
	}
	if r.State == state.StepRunning {
		r.State, r.Ended = state.StepStale, p.stamp()
	}
	n := 1
	for k := range p.rs.Steps {
		if rest, ok := strings.CutPrefix(k, id+state.ArchiveMarker); ok {
			if v, err := strconv.Atoi(rest); err == nil {
				n = max(n, v+1)
			}
		}
	}
	p.rs.Steps[id+state.ArchiveMarker+strconv.Itoa(n)] = r
	delete(p.rs.Steps, id)
}

// lastArchived returns the archived record of id with the highest attempt.
func (p *pass) lastArchived(id string) *state.StepRecord {
	var best *state.StepRecord
	for k, r := range p.rs.Steps {
		if strings.HasPrefix(k, id+state.ArchiveMarker) && (best == nil || r.Attempt > best.Attempt) {
			best = r
		}
	}
	return best
}
