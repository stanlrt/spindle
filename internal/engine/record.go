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
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/review"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/shellcheck"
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
			Reason: s.Reason, BaseTree: tree, Attempt: 1, Inputs: a.Inputs, Reruns: a.Reruns}
		recordDispatch(rec, *s)
		if s.ID == graph.PlanReviewStep {
			// A new plan review: a stray result of an archived one is no
			// longer the D2 drop.
			p.rs.StalePlanReview = false
			if h, err := planHash(p.rs.PlanPath); err == nil {
				rec.PlanAtStart = h
			}
		}
		if len(a.Changed) > 0 {
			p.noteStaleReview(s.ID, s.Task, a.Changed)
		}
		if live != nil && len(rec.Inputs) == 0 && inheritInputs(s.ID) {
			rec.Inputs = live.Inputs
		}
		if prev != nil {
			rec.Attempt = prev.Attempt + 1
			if live == nil && s.ID == graph.PlanReviewStep && prev.State != state.StepStale && p.plainPathsFree(s.ID) {
				// The chart archives a plan review with its files renamed to
				// the episode names (D33): a new plan-review record starts
				// at attempt 1 when no file holds the plain attempt-1 names.
				// After a review that was archived while it ran, the attempt
				// goes on instead: that agent can still write its report, and
				// a new attempt has another report path, so the late report
				// never counts as this review's (core spec 3.6 rule 4).
				rec.Attempt = 1
			}
			// The previous attempt's facts must not answer for this one:
			// spindle done would otherwise refuse this attempt's own agent id.
			if err := p.store.RemoveFacts(s.ID); err != nil {
				return err
			}
			// A re-emitted fix wave keeps the tree its first attempt started
			// from, so the wave commit holds every attempt's edits.
			if graph.IsFinalFix(s.ID) && prev.BaseTree != "" {
				rec.BaseTree = prev.BaseTree
			}
		}
		// A new record of the step opens: the chart has not seen it done, so
		// its result fires step-done whatever its end time (S17.3).
		if c := p.rs.Chart; c != nil {
			delete(c.Seen.Done, s.ID)
		}
		if s.Kind == model.StepKindHuman {
			p.bindEngineQuestion(rec)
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
					if it.BaseHead, err = p.repo.HeadTree(p.ctx); err != nil {
						return err
					}
				}
			}
		} else if graph.IsFinalFix(s.ID) {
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

// bindEngineQuestion points a new human record at the engine question
// written for its attempt (S17.5). The question is written when the chart
// enters the state that asks it; when that happens in done's chart pass, no
// record exists yet and nothing in that pass binds it.
func (p *pass) bindEngineQuestion(rec *state.StepRecord) {
	if rec.Question != "" {
		return
	}
	path := p.store.QuestionPath(state.FileName(rec.ID, rec.Attempt))
	if _, err := os.Stat(path); err == nil {
		rec.Question = path
	}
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

// previousReviewedPlan is the copy of the plan the last completed plan review
// read, for a re-review of its fix; else "". Only a re-review round of an
// episode no replan interrupted qualifies: there the fix is the one adoption
// since that review, so the reviewed plan is version PlanVersion-1. A first
// review, a new episode or an interrupted episode reviews the whole plan.
func (p *pass) previousReviewedPlan() string {
	c := p.rs.Chart
	if c == nil || c.Review.Round == 0 || c.Review.Interruptions > 0 || p.rs.PlanVersion < 2 {
		return ""
	}
	return p.planCopyBefore(p.rs.PlanVersion - 1)
}

// writeBrief writes the brief (and review package) of an agent step and sets
// the step's brief and report paths.
func (p *pass) writeBrief(a *graph.Action, rec *state.StepRecord, tree string) error {
	s := &a.Step
	var parts []string
	task := p.leaf(s.Task)
	switch {
	case (graph.IsWriter(s.Role) || s.Role == model.RoleTaskReviewer || s.Role == model.RolePlanConsultant) && task != nil:
		text, err := taskBrief(p.ctx, p.repo, p.plan, s.Task, "", p.cfg.Review.InstructionFiles)
		if err != nil {
			return err
		}
		parts = append(parts, strings.TrimRight(text, "\n"))
	case s.Role == model.RolePlanReviewer:
		// A fixed result arrives as a proposed plan in the step dir of this
		// attempt (S11.1, S17.4); a new episode or attempt gets a new path.
		proposed := p.store.ProposedPlanPath(s.ID, rec.Attempt)
		if err := os.MkdirAll(filepath.Dir(proposed), 0o755); err != nil {
			return err
		}
		text := "# Plan review\n\nPlan: " + p.rs.PlanPath + "\n\nProposed plan: " + proposed
		if prev := p.previousReviewedPlan(); prev != "" {
			text += "\n\nPrevious reviewed plan: " + prev
		}
		parts = append(parts, text+
			"\n\nTo report fixed, write the full fixed plan to the proposed plan path and run spindle plan check on it first.")
	default:
		parts = append(parts, "# "+s.ID)
	}
	reviewer := s.Role == model.RoleTaskReviewer || s.Role == model.RoleFinalReviewer || s.Role == model.RoleRefactorReviewer
	base, firstParent := briefBase(*a, p.rs)
	// A final re-review after a done fix wave carries the tree the review was
	// shown before, and reads only what changed since: the fix-wave delta (R9).
	delta := reviewer && s.Role != model.RoleTaskReviewer && a.Base != "" && !firstParent
	if delta {
		parts = append(parts, "Scope: fix-wave delta. The review package holds only the edits since the last review, those of the fix waves and any other, not the full branch.")
	}
	if s.Reason != "" {
		parts = append(parts, "## Reason\n\n"+s.Reason)
	}
	var recheck []string
	if reviewer {
		// A final or refactor review, first or re-review, checks every open
		// finding of the run (R9); a task review checks its own step's.
		if delta || s.Role == model.RoleFinalReviewer || s.Role == model.RoleRefactorReviewer {
			recheck = p.allOpenFindingLines()
		} else {
			recheck = p.openFindingLines(s.ID)
		}
	}
	if in := inputsSection(rec.Inputs, recheck); in != "" {
		parts = append(parts, in)
	}
	if graph.IsFinalFix(s.ID) {
		if sec := openFindingsSection(p.allOpenFindingLines()); sec != "" {
			parts = append(parts, sec)
		}
	}
	if s.Role == model.RoleTaskReviewer && task != nil {
		if impl := p.implementerReport(s.Task); impl != "" {
			parts = append(parts, "## Implementer report\n\n"+impl)
		}
		if it := p.rs.Items[s.Task]; it != nil && len(it.Kept) > 0 {
			parts = append(parts, keptSection(it.Kept))
		}
	}
	if s.Role != model.RoleController {
		parts = append(parts, searchSection(p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch))
	}
	switch s.Role {
	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
		opts := review.PackageOptions{Base: base, FirstParent: firstParent, Head: tree, Cap: max(p.cfg.Review.ContextCap, 1),
			InstructionFiles: p.cfg.Review.InstructionFiles, Delta: delta}
		if s.Role == model.RoleTaskReviewer && task != nil {
			if it := p.rs.Items[s.Task]; it != nil && it.BaseTree != "" {
				base, err := p.taskBase(task, it, tree)
				if err != nil {
					return err
				}
				opts.Base, opts.FirstParent = base, false
			}
			opts.Paths = lit(keptFiles(task, p.rs.Items[s.Task]))
		}
		rec.Shown = &state.Shown{Tree: tree}
		if len(opts.Paths) > 0 {
			shown, err := p.repo.DiffNames(p.ctx, opts.Base, tree, opts.Paths...)
			if err != nil {
				return err
			}
			rec.Shown.Files = shown
		}
		commit, err := review.BaseCommit(p.ctx, p.repo, opts.Base)
		if err != nil {
			return err
		}
		opts.Base = commit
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
	if graph.IsWriter(s.Role) {
		cmds, err := p.runCommands(s, rec, tree)
		if err != nil {
			return err
		}
		if len(cmds) > 0 {
			shell := p.cfg.Commands.ShellArgv(runtime.GOOS)
			lines := make([]string, len(cmds))
			for i, c := range cmds {
				lines[i] = runLineFor(s.ID, shell, c)
			}
			tail := "Copy this line; never type a step id."
			if len(lines) > 1 {
				tail = "Copy these lines; never type a step id."
			}
			parts = append(parts, "## Run\n\n"+strings.Join(lines, "\n")+"\n\n"+tail)
		}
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

// runCommands lists the commands the Run section of a writer brief offers,
// each run under the writer's own step id (R12). A final fix wave gets the
// command of every gate that applies to the branch at tree, in walker.gates
// order; with no such gate it gets the distinct test commands of the plan's
// leaves, in plan order, so it still has a run line (gap 98). A parent fix
// gets the command its parent check runs over the fix's scope, or none when
// the parent has no integration test; a leaf writer gets its test.
func (p *pass) runCommands(s *model.Step, rec *state.StepRecord, tree string) ([]string, error) {
	task := p.leaf(s.Task)
	switch {
	case graph.IsFinalFix(s.ID):
		names, err := p.repo.DiffNames(p.ctx, p.rs.BaseCommit, tree)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, g := range graph.BranchGates(p.cfg, pathclass.Classify(p.cfg.Classes, names)) {
			out = append(out, g.Cmd)
		}
		if len(out) == 0 && p.plan != nil {
			for _, id := range p.plan.Leaves() {
				if t := p.plan.Tasks[id]; t.Test != "" && !slices.Contains(out, t.Test) {
					out = append(out, t.Test)
				}
			}
		}
		return out, nil
	case strings.HasPrefix(s.ID, graph.ParentPrefix):
		if task == nil || task.IntegrationTest == "" {
			return nil, nil
		}
		return []string{graph.ParentCheckCmd(p.cfg, task, rec.Scope)}, nil
	case task != nil && task.Test != "":
		return []string{task.Test}, nil
	}
	return nil, nil
}

// openFindingLines lists the open findings of the earlier records of step,
// live or archived, as findingLine gives them, in ledger order, so a
// re-review can echo their ids (S17.5).
func (p *pass) openFindingLines(step string) []string {
	keys := map[string]bool{step: true}
	for k, r := range p.rs.Steps {
		if (k == step || strings.HasPrefix(k, step+state.ArchiveMarker)) && r.Report != "" {
			keys[r.Report] = true
		}
	}
	var out []string
	for _, f := range p.rs.Findings {
		if f.State == state.FindingOpen && keys[f.Report] {
			out = append(out, findingLine(f))
		}
	}
	return out
}

// allOpenFindingLines lists every open finding of the run, as findingLine
// gives them, in ledger order: what a final fix wave fixes (R5) and a final
// re-review after it re-checks (R9).
func (p *pass) allOpenFindingLines() []string {
	var out []string
	for _, f := range p.rs.Findings {
		if f.State == state.FindingOpen {
			out = append(out, findingLine(f))
		}
	}
	return out
}

// findingLine renders a finding as "<key> (<severity>) <path>:<line>:
// <summary> (report: <report>)". The key is the finding's run key (R6). A
// finding with no line drops ":<line>", one with no path drops the location,
// and one with no report drops the report.
func findingLine(f state.Finding) string {
	s := f.ID + " (" + f.Severity + ")"
	if f.Path != "" {
		s += " " + f.Path
		if f.Line != nil {
			s += ":" + strconv.Itoa(*f.Line)
		}
	}
	s += ": " + f.Summary
	if f.Report != "" {
		s += " (report: " + f.Report + ")"
	}
	return s
}

// inputsSection is the brief's `## Inputs` section: the input paths, then the
// open findings a review re-checks (R9); "" when both are empty.
func inputsSection(paths, recheck []string) string {
	var b strings.Builder
	if len(paths) > 0 {
		b.WriteString("\n\n- " + strings.Join(paths, "\n- "))
	}
	if len(recheck) > 0 {
		b.WriteString("\n\nRe-check these open findings. When you report one again, give it the same id.\n\n- " + strings.Join(recheck, "\n- "))
	}
	if b.Len() == 0 {
		return ""
	}
	return "## Inputs" + b.String()
}

// openFindingsSection is the `## Open findings` section of a final fix
// brief (R5): every open finding of the run; "" when none is open.
func openFindingsSection(open []string) string {
	if len(open) == 0 {
		return ""
	}
	return "## Open findings\n\nFix every finding below. Minors are in scope.\n\n- " + strings.Join(open, "\n- ")
}

// keptSection is the task review brief's `## Kept files` section: the files a
// plan edit took from the task while they held its work. The task's commit
// takes them, so its review covers them (S11.5).
func keptSection(kept []string) string {
	return "## Kept files\n\nA plan edit removed these files from the task after it changed them. " +
		"This task still commits them, so review their changes too.\n\n- " + strings.Join(kept, "\n- ")
}

// implementerReport is the report path of task's implement step (R10), as
// the live record gives it or as the store names it for its attempt; ""
// when the task has no implement record.
func (p *pass) implementerReport(task model.TaskID) string {
	rec := p.rs.Steps[graph.TaskStep(task, "implement")]
	switch {
	case rec == nil:
		return ""
	case rec.Report != "":
		return rec.Report
	}
	return p.store.ReportPath(rec.ID, rec.Attempt)
}

// runLineFor is the run line of cmd for step. A cmd that
// shellcheck.RewriteFlockChain accepts takes its lock through
// spindle run --exclusive, so no brief tells an agent to run a raw
// flock (R11). Both forms come from graph's run-line builders, so they
// quote the shell and the command the same way.
func runLineFor(step string, shell []string, cmd string) string {
	rewritten, lockPath, ok := shellcheck.RewriteFlockChain(cmd)
	if !ok {
		return graph.RunLine(step, shell, cmd)
	}
	return graph.ExclusiveRunLine(step, shell, lockPath, rewritten)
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

// checkReportFile refuses a file of the run's reports directory that is not
// the report of rec's own attempt. Every other file there is the report of
// another step or attempt, under its plain name or its episode name (D33), and
// is about the tree and the plan of that attempt (core spec 3.6 rule 4). It
// compares resolved paths, so a link to such a report is refused too. A file
// outside the directory is accepted.
func (p *pass) checkReportFile(rec *state.StepRecord, path string) error {
	own := p.store.ReportPath(rec.ID, rec.Attempt)
	dir := resolvePath(filepath.Dir(own))
	real := resolvePath(path)
	rel, err := filepath.Rel(dir, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == filepath.Base(own) {
		return nil
	}
	return fmt.Errorf("%s is not the report of attempt %d of %s, which reports to %s", path, rec.Attempt, rec.ID, own)
}

// resolvePath is path with every link followed. For a file that does not
// exist it resolves the directory; a path it cannot resolve stays as it is.
func resolvePath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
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
	case rec == nil && graph.IsHumanStep(stepID) && p.lastArchived(stepID) != nil:
		return fmt.Errorf("step %s is closed: what it asked about is settled", stepID)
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
		if err := p.checkReportFile(rec, reportPath); err != nil {
			return err
		}
		if rep, err = report.ParseFileFor(reportPath, rec.Role, rec.Statuses); err != nil {
			return err
		}
		if err := report.Validate(rep, rec.Role, rec.Statuses); err != nil {
			return fmt.Errorf("%s: %w", reportPath, err)
		}
		if status != "" && status != rep.Status {
			return fmt.Errorf("status %s does not match report status %s", status, rep.Status)
		}
		status = rep.Status
		if stepID == graph.PlanReviewStep && status == model.StatusFixed {
			if err := p.checkPlanFix(rec); err != nil {
				return err
			}
		}
	} else {
		if status == "" {
			return fmt.Errorf("step %s needs a status (%s)", stepID, statusList(rec.Statuses))
		}
		if len(rec.Statuses) > 0 && !slices.Contains(rec.Statuses, status) {
			return fmt.Errorf("status %s not allowed for %s (allowed: %s)", status, stepID, statusList(rec.Statuses))
		}
		if stepID == graph.StepFinish && status == model.StatusMerged {
			if err := p.checkOpenMinors(); err != nil {
				return err
			}
		}
	}

	all, err := jobs.List(p.store.JobsDir())
	if err != nil {
		return err
	}
	liveJobs, livePIDs, err := stepLiveWork(sweepOptions(p.cfg), p.store, p.root, p.rs.ID, p.cfg, stepID)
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

	// A result for a task the plan changed under it is dropped: the task is
	// gone, or its files no longer cover the step's scope. Files added to the
	// task keep the result (F48, D12).
	if graph.IsTaskStep(stepID) && rec.Role != model.RoleController && rec.Kind == model.StepKindAgent {
		t := p.leaf(rec.Task)
		if t == nil || !covers(lit(t.Files), rec.Scope) {
			p.note(stepID, rec.Task, "result of %s dropped: the plan changed its task", stepID)
			p.archive(stepID)
			if err := p.save(); err != nil {
				return err
			}
			p.writeStatus(nil, nil)
			return ErrResultDropped
		}
	}

	// A run without a chart recovers it before the record is written, so the
	// result is not in the recovered Seen and fires step-done (S17.8).
	if err := p.recoverChart(); err != nil {
		return err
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

	chasedTarget, isChase := graph.ChaseTarget(stepID)
	jobID, _, isJob := graph.JobControl(stepID)
	switch {
	case (stepID == graph.TaskStep(rec.Task, "implement") || strings.HasPrefix(stepID, graph.TaskStepPrefix(rec.Task)+"fix-")) &&
		(status == model.StatusDone || status == model.StatusDoneWithConcerns) && p.plan != nil:
		// A fixer can write undeclared files too (W1-N3), so its result is
		// promoted like an implement result.
		if err := p.promotion(rec); err != nil {
			return err
		}
	case status == model.StatusReplanned && strings.HasSuffix(stepID, "/replan"):
		if err := p.replanned(opts.PlanPath); err != nil {
			return err
		}
	case isChase:
		p.chased(chasedTarget, status)
	case isJob && status == model.StatusStopped:
		id := jobID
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
	case stepID == graph.StepFinish:
		if err := p.finishRun(string(status), all); err != nil {
			return err
		}
	}
	// The record is saved first, with a save that does not move Chart.Pass,
	// and its ledger lines are written. Then one chart pass lands the
	// result's run-level rows within done: a replan's or a plan-review fix's
	// adoption, archiving and ledger lines. A rename collision in that pass
	// drops all of the pass's in-memory changes and its buffered lines; the
	// next pass replays it and asks human/stuck (S17.8).
	if err := p.save(); err != nil {
		return err
	}
	p.flush()
	p.buffering = true
	if err := p.chartPass(); err != nil {
		if !errors.Is(err, errRenameCollision) {
			return fmt.Errorf("%s recorded; its chart pass failed: %w; the next spindle next replays the pass", stepID, err)
		}
		p.pendEvents, p.pendMetrics = nil, nil
		p.warn("%s recorded; its chart pass stopped: %v; the next spindle next asks human/stuck", stepID, err)
		if err := p.load(); err != nil {
			return err
		}
	}
	if stepID == graph.StepFinish {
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
// count tokens the split does not. A facts file that cannot be read is not a
// refusal: the step is recorded with the counts it has, the tokens null, and
// a ledger note names the file.
func (p *pass) withFacts(step string, opts DoneOpts) (DoneOpts, error) {
	f, ok, err := p.store.ReadFacts(step)
	if err != nil {
		p.note(step, "", "facts ignored, tokens left null: %v", err)
		return opts, nil
	}
	if !ok {
		return opts, nil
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

// answerInfo is a checked answer: the answer file, the question of the
// step's current attempt (nil for a note-only answer) and the chosen action.
type answerInfo struct {
	file   string
	q      *ask.Question
	a      *ask.Answer
	action string
}

// checkAnswer validates the answer file of a human step before any write.
// Only a question recorded during the step's current attempt counts (F39).
// A step with no question and no actions takes an answer with only a note
// (G66).
func (p *pass) checkAnswer(rec *state.StepRecord, file string) (*answerInfo, error) {
	if file == "" {
		return nil, fmt.Errorf("human step %s needs --file (the answer file)", rec.ID)
	}
	qpath, err := p.questionOf(rec)
	if err != nil {
		return nil, err
	}
	a, err := ask.ParseAnswerFile(file)
	if err != nil {
		return nil, err
	}
	if qpath == "" {
		if len(rec.Actions) > 0 || a.Choice != nil {
			return nil, fmt.Errorf("human step %s has no question (ask with spindle ask --step %s)", rec.ID, rec.ID)
		}
		// An open answer: CheckAnswer on a question with no options wants a
		// note and no choice.
		if err := ask.CheckAnswer(&ask.Question{}, a); err != nil {
			return nil, err
		}
		return &answerInfo{file: file, a: a}, nil
	}
	q, err := ask.ParseFile(qpath)
	if err != nil {
		return nil, err
	}
	if err := ask.CheckAnswer(q, a); err != nil {
		return nil, err
	}
	choice := 0
	if a.Choice != nil {
		choice = *a.Choice
	}
	action, err := answerAction(rec, q, choice, a.Accept)
	if err != nil {
		return nil, err
	}
	return &answerInfo{file: file, q: q, a: a, action: action}, nil
}

// questionOf returns the question file of rec's current attempt, or "" when
// rec names none or names one recorded for an earlier attempt of the same
// step id (F39): the engine question of another attempt, or a file an
// earlier attempt's record names when no question was asked for the step
// since this attempt started.
func (p *pass) questionOf(rec *state.StepRecord) (string, error) {
	q := rec.Question
	if q == "" || q == p.store.QuestionPath(state.FileName(rec.ID, rec.Attempt)) {
		return q, nil
	}
	earlier := false
	for k, r := range p.rs.Steps {
		if r == rec || (k != rec.ID && !strings.HasPrefix(k, rec.ID+state.ArchiveMarker)) || r.Attempt >= rec.Attempt {
			continue
		}
		if r.Question == q || q == p.store.QuestionPath(state.FileName(rec.ID, r.Attempt)) {
			earlier = true
			break
		}
	}
	for k := 1; k < rec.Attempt && !earlier; k++ {
		earlier = q == p.store.QuestionPath(state.FileName(rec.ID, k))
	}
	if !earlier {
		return q, nil
	}
	evs, err := p.store.ReadLedger()
	if err != nil {
		return "", err
	}
	for _, ev := range evs {
		if ev.Kind == state.KindQuestion && ev.Step == rec.ID && !ev.Time.Before(rec.Started) {
			return q, nil
		}
	}
	return "", nil
}

// answerAction returns the action an answer chooses for a human step with
// Actions (S17.5, D16): the chosen option's action, which must be one of
// rec.Actions; else, with accept = true, stop when the step offers it. A
// step with actions refuses any other answer. A step with no actions takes
// any answer and has no action.
func answerAction(rec *state.StepRecord, q *ask.Question, choice int, accept bool) (string, error) {
	if len(rec.Actions) == 0 {
		return "", nil
	}
	refused := fmt.Errorf("answer needs an option with an action: %s", strings.Join(rec.Actions, ", "))
	if q != nil && choice >= 1 && choice <= len(q.Options) {
		if act := q.Options[choice-1].Action; act != "" {
			if !slices.Contains(rec.Actions, act) {
				return "", refused
			}
			return act, nil
		}
	}
	if accept && slices.Contains(rec.Actions, graph.ActionStop) {
		return graph.ActionStop, nil
	}
	return "", refused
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
	// On a step with actions the action decides; stop is the accept.
	rec.Action, rec.Accept = ai.action, ai.a.Accept
	if len(rec.Actions) > 0 {
		rec.Accept = ai.action == graph.ActionStop
	}
	text := "open"
	if ai.a.Choice != nil {
		text = ai.q.Options[*ai.a.Choice-1].Label
	}
	if n := strings.TrimSpace(ai.a.Note); n != "" {
		text += " — " + n
	}
	p.rs.Answers[rec.ID] = text
	qid := strings.TrimPrefix(rec.ID, graph.HumanPrefix)
	if ai.q != nil {
		qid = ai.q.ID
	}
	p.ledger(state.LedgerEvent{Kind: state.KindAnswer, Step: rec.ID, Task: rec.Task, Text: qid + ": " + text})
	return nil
}

// checkPlanFix refuses `done plan-review fixed` before anything is written
// when the plan did not change: no proposed plan of this attempt differs
// from the adopted plan and the live plan does not either (F45, S17.4). A
// difference that plan.Classify reads as none (whitespace only, G56) is no
// change. The adopted plan is the plan at review start: the plan region
// adopts an earlier edit before the review starts and holds every edit made
// while it runs. A proposed plan, or else a live edit, that fails plan check
// is refused with every problem. A proposed plan wins over a live edit (D10).
func (p *pass) checkPlanFix(rec *state.StepRecord) error {
	proposed := p.store.ProposedPlanPath(rec.ID, max(rec.Attempt, 1))
	for _, path := range []string{proposed, p.rs.PlanPath} {
		h, err := planHash(path)
		if err != nil || h == p.rs.PlanHash {
			continue
		}
		// A live edit is a change only when it was made since the review
		// started (S17.4): a plan edited before the review is not a fix.
		if path == p.rs.PlanPath && h == rec.PlanAtStart {
			continue
		}
		pl, errs := p.parsePlan(path)
		if len(errs) > 0 {
			return fmt.Errorf("%s: %w", path, errJoin(errs))
		}
		if !p.adoptedKnown() || plan.Classify(p.plan, pl).Kind != plan.ChangeNone {
			return nil
		}
	}
	return fmt.Errorf("plan review reported fixed but the plan did not change: write %s, then run done again", proposed)
}

// adoptedKnown reports that the loaded plan is the adopted text: its hash is
// the adopted hash (S17.8: an unknown adopted text counts every difference
// as a change).
func (p *pass) adoptedKnown() bool {
	_, b, err := p.adoptedPlan()
	return err == nil && p.plan != nil && hashText(b) == p.rs.PlanHash
}

// checkOpenMinors refuses `done finish merged` while the finding ledger
// holds an open minor, naming each id and report (F42, I10). Accepted and
// fixed minors do not count; `abandoned` is never refused.
func (p *pass) checkOpenMinors() error {
	var open []string
	for _, f := range p.rs.Findings {
		if graph.OpenMinor(f) {
			open = append(open, f.ID+" ("+f.Report+")")
		}
	}
	if len(open) == 0 {
		return nil
	}
	return fmt.Errorf("finish merged refused: open minor findings: %s; fix them in a wave or accept them through human/fix-waves", strings.Join(open, ", "))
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
	if errs := planProblems(pl, p.runLimits()); len(errs) > 0 {
		return errJoin(errs)
	}
	return nil
}

// replanned handles `done task-<id>/replan replanned`: it takes the plan
// path a quick replan hands over and validates the plan. The chart's
// edit-step-done rows do the rest in done's chart pass (S17.4): a kept plan
// logs the one replan-kept line (G56); a changed plan is adopted once, the
// task's records are archived and the adopt effect logs "replanned task
// <id>".
func (p *pass) replanned(planPath string) error {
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
	return errJoin(planProblems(pl, p.runLimits()))
}

// covers reports whether every entry of scope is in files.
func covers(files, scope []string) bool {
	for _, s := range scope {
		if !slices.Contains(files, s) {
			return false
		}
	}
	return true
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
		if graph.IsTaskStep(target) && p.plan != nil && p.plan.Tasks[t.Task] == nil {
			p.note(target, t.Task, "%s stopped by chase; the plan no longer has its task", target)
			break
		}
		p.note(target, t.Task, "%s stopped by chase; it is emitted again", target)
	case model.StatusAnswered:
		t.Deadline = graph.ChaseDeadline(p.cfg, p.now)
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

// archivedRunningPlanReview reports whether the latest archived plan-review
// was archived while it ran and no plan-review has started since.
func (p *pass) archivedRunningPlanReview() bool {
	r := p.lastArchived(graph.PlanReviewStep)
	return p.rs.StalePlanReview && r != nil && r.State == state.StepStale
}

// attemptPaths returns the files one attempt of a step writes: its brief, its
// report and its proposed plan. The archive rename and the plain-name check
// both read this list, so an artifact kind added here is renamed and checked
// alike.
func (p *pass) attemptPaths(step string, n int) []string {
	return []string{p.store.BriefPath(step, n), p.store.ReportPath(step, n), p.store.ProposedPlanPath(step, n)}
}

// plainPathsFree reports that neither the brief, the report nor the proposed
// plan of attempt 1 of step exists under its plain name.
func (p *pass) plainPathsFree(step string) bool {
	for _, path := range p.attemptPaths(step, 1) {
		if _, err := os.Lstat(path); err == nil {
			return false
		}
	}
	return true
}

// recordDispatch copies the dispatch facts the step was emitted with onto
// its record, so a reprint shows the same effort, advisor and resume, and a
// human step's record carries the answer actions it accepts.
func recordDispatch(rec *state.StepRecord, s model.Step) {
	rec.Effort, rec.Advisor, rec.Resume = s.Effort, s.Advisor, s.Resume
	rec.Actions = slices.Clone(s.Actions)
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
	_, err := sweepOptions(p.cfg).SweepTagged(p.store.JobsDir(), jobs.RunToken(p.root, p.rs.ID), nil, true, nil)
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
		// The time spent per main phase (G62).
		s.Phases = phaseSummary(evs, end)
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
