package engine

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/batches"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

var literalEnv = []string{"GIT_LITERAL_PATHSPECS=1"}

// commitPaths stages and commits exactly paths. It commits nothing, and
// reports false, when paths hold no change. paths are plain repo-relative
// names: GIT_LITERAL_PATHSPECS makes git read them literally.
func commitPaths(p *pass, paths []string, msg string) (sha string, committed bool, err error) {
	if len(paths) == 0 {
		return "", false, nil
	}
	if _, err := p.repo.Run(p.ctx, literalEnv, append([]string{"add", "-A", "--"}, paths...)...); err != nil {
		return "", false, err
	}
	_, err = p.repo.Run(p.ctx, literalEnv, append([]string{"diff", "--cached", "--quiet", "--"}, paths...)...)
	if err == nil {
		return "", false, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		return "", false, err
	}
	if _, err := p.repo.Run(p.ctx, literalEnv, append([]string{"commit", "-m", msg, "--"}, paths...)...); err != nil {
		return "", false, err
	}
	sha, err = p.repo.Git(p.ctx, "rev-parse", "HEAD")
	return sha, err == nil, err
}

// subject renders the configured commit subject for this run's plan.
func (p *pass) subject(title string) string {
	return p.cfg.Commit.Render(string(p.plan.Type), p.plan.Slug, title)
}

// message appends the engine trailer and the configured trailers.
func (p *pass) message(subject string, trailer string) string {
	lines := []string{subject, ""}
	if trailer != "" {
		lines = append(lines, trailer)
	}
	lines = append(lines, p.cfg.Commit.Trailers...)
	return strings.Join(lines, "\n") + "\n"
}

// changeFolder returns the artifacts change folder of the live plan (repo
// relative, slash separated) when the plan sits in one under artifacts.dir.
func changeFolder(root, artDir, planPath string) (string, bool) {
	if artDir == "" {
		return "", false
	}
	base := filepath.Join(root, artDir)
	rel, err := filepath.Rel(base, filepath.Dir(planPath))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(filepath.Join(artDir, rel)), true
}

// commitPlan commits the live plan's changes (commit mode): the change
// folder's changed files when the plan sits in one under artifacts.dir, else
// the plan file alone. A plan outside the repo, a quick run's plan copy and a
// plan the repo ignores are never committed.
func (p *pass) commitPlan(pl *plan.Plan) error {
	if p.cfg.Artifacts.Mode != "commit" {
		return nil
	}
	path, ok := changeFolder(p.root, p.cfg.Artifacts.Dir, p.rs.PlanPath)
	if !ok {
		var err error
		if path, ok, err = p.planFile(); err != nil || !ok {
			return err
		}
	}
	subject := p.cfg.Commit.Render(string(pl.Type), pl.Slug, "update plan for "+pl.Slug)
	msg := p.message(subject, "")
	sha, done, err := commitPaths(p, []string{path}, msg)
	if err != nil {
		return err
	}
	if done {
		p.ledger(state.LedgerEvent{Kind: state.KindCommit, Text: short(sha) + " " + subject})
	}
	return nil
}

// planFile returns the live plan file repo-relative (slash separated) when
// the engine may commit it alone: not in quick mode, inside the repo and not
// ignored by git. A check-ignore failure is returned as is.
func (p *pass) planFile() (string, bool, error) {
	if p.rs.Mode == "quick" {
		return "", false, nil
	}
	rel, err := filepath.Rel(p.root, p.rs.PlanPath)
	if err != nil || rel == "." || pathclass.Escapes(rel) {
		return "", false, nil
	}
	rel = filepath.ToSlash(rel)
	// check-ignore exits 0 for an ignored path, 1 for one it does not ignore
	// and 128 on an error. It refuses literal pathspecs, so an inherited
	// GIT_LITERAL_PATHSPECS is turned off.
	_, err = p.repo.Run(p.ctx, []string{"GIT_LITERAL_PATHSPECS=0"}, "check-ignore", "-q", "--", rel)
	if err == nil {
		return "", false, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		return "", false, err
	}
	return rel, true, nil
}

// commitPlanFolderOrAsk commits the plan's changes (commitPlan). A commit
// that git or a hook rejects is recorded as a failure Decide turns into
// human/auto-plan-commit; it never fails the pass or the done call.
func (p *pass) commitPlanFolderOrAsk(pl *plan.Plan) error {
	err := p.commitPlan(pl)
	if err == nil {
		delete(p.rs.AutoFailures, graph.PlanCommitStep)
		return nil
	}
	if p.rs.AutoFailures == nil {
		p.rs.AutoFailures = map[string]string{}
	}
	p.rs.AutoFailures[graph.PlanCommitStep] = err.Error()
	p.note(graph.PlanCommitStep, "", "plan commit failed: %v", err)
	return nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// runAuto runs one ready auto action in place.
func (p *pass) runAuto(a graph.Action) error {
	id := a.Step.ID
	rec := &state.StepRecord{ID: id, Kind: model.StepKindAuto, Task: a.Step.Task, State: state.StepDone,
		Status: model.StatusPass, Started: p.stamp()}
	tree, err := p.snapshot()
	if err != nil {
		return err
	}
	rec.Tree = tree
	switch a.Auto {
	case graph.StepSizeCheck:
		if !p.sizeOK() {
			rec.Status = model.StatusFail
		}
	case graph.StepBatches:
		res, err := batches.Compute(p.plan)
		if err != nil {
			return err
		}
		p.rs.Batches = res.Batches
	case "commit":
		ok, err := p.runCommit(a, rec)
		if err != nil {
			return err
		}
		if !ok {
			return nil // review marked stale: nothing recorded
		}
	default:
		return fmt.Errorf("unknown auto action %q for step %s", a.Auto, id)
	}
	if prev := p.rs.Steps[id]; prev != nil {
		rec.Attempt = prev.Attempt
	}
	rec.Attempt++
	rec.Ended = p.stamp()
	p.finishRecord(rec, nil)
	if p.sha != "" && a.Step.Task != "" && graph.IsTaskStep(id) {
		if it := p.rs.Items[a.Step.Task]; it != nil {
			it.CommitSHA = p.sha
		}
	}
	p.sha = ""
	return p.save()
}

// sizeOK reports whether every size verdict of the current plan passes.
func (p *pass) sizeOK() bool {
	if p.plan == nil {
		return true
	}
	if p.rs.Mode == "quick" {
		if ls := p.plan.Leaves(); len(ls) == 1 {
			return sizecheck.Quick(p.root, p.plan.Tasks[ls[0]], p.cfg).OK
		}
		return true
	}
	for _, id := range p.plan.Leaves() {
		if !sizecheck.Leaf(p.root, p.plan.Tasks[id], p.cfg).OK {
			return false
		}
	}
	return true
}

func sizecheckPromote(changed, declared, other []string, lines int, cfg *config.Config) sizecheck.Verdict {
	return sizecheck.Promote(sizecheck.Facts{ChangedFiles: changed, Declared: declared, OtherDeclared: other, DiffLines: lines}, cfg.Thresholds)
}

// parentFixFiles is the path scope of a parent commit (R18, gap 93): the
// files of every leaf under t, plus each file the parent fixer changed, also
// one outside those leaves. The fixer's files are the report's files_changed
// that also changed in the fix window (fix.BaseTree to fix.Tree): other
// writers may run beside the fix, so a path that only changed in the window
// is never swept into the parent commit. A fix with no saved trees or no
// readable report adds nothing beyond the leaf files.
func (p *pass) parentFixFiles(t *plan.Task, fix *state.StepRecord) ([]string, error) {
	files := leafFiles(p.plan, t)
	if fix.BaseTree == "" || fix.Tree == "" || fix.Report == "" {
		return files, nil
	}
	rep, err := report.ParseFile(fix.Report)
	if err != nil {
		p.note(fix.ID, t.ID, "parent fix report unreadable, committing leaf files only: %v", err)
		return files, nil
	}
	claimed := map[string]bool{}
	for _, f := range rep.FilesChanged {
		if rel, ok := p.repoRel(f); ok {
			claimed[rel] = true
		}
	}
	if len(claimed) == 0 {
		return files, nil
	}
	changed, err := p.repo.DiffNames(p.ctx, fix.BaseTree, fix.Tree)
	if err != nil {
		return nil, err
	}
	// A path that an uncommitted leaf outside t declares (or keeps) stays
	// out even when the fixer changed it: it may hold that leaf's work in
	// progress, so the parent commit waits for that task's commit, which takes
	// the path. This departs from R18's "no path the fix changed is left
	// uncommitted": the path stays uncommitted after the parent commit, until
	// the owning leaf commits.
	owned := map[string]bool{}
	for _, id := range p.plan.Leaves() {
		if under(p.plan, id, t.ID) {
			continue
		}
		it := p.rs.Items[id]
		if it != nil && it.Committed {
			continue
		}
		for _, f := range keptFiles(p.plan.Tasks[id], it) {
			owned[f] = true
		}
	}
	for _, f := range changed {
		if claimed[f] && !owned[f] && !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	return files, nil
}

// repoRel turns a path a report names into a clean repo-relative, slash
// separated name; ok is false for a path outside the repo.
func (p *pass) repoRel(f string) (string, bool) {
	f = strings.TrimSpace(f)
	if f == "" {
		return "", false
	}
	if filepath.IsAbs(f) {
		rel, err := filepath.Rel(p.root, f)
		if err != nil {
			return "", false
		}
		f = rel
	}
	f = filepath.Clean(f)
	if f == "." || pathclass.Escapes(f) {
		return "", false
	}
	return filepath.ToSlash(f), true
}

// under reports whether task id is anc or lies below it in pl.
func under(pl *plan.Plan, id, anc model.TaskID) bool {
	for seen := 0; id != "" && seen <= len(pl.Tasks); seen++ {
		if id == anc {
			return true
		}
		t := pl.Tasks[id]
		if t == nil {
			return false
		}
		id = t.Parent
	}
	return false
}

// runCommit commits one task, parent or final wave. It returns false when the
// reviewed paths changed since the review (the review is marked stale).
func (p *pass) runCommit(a graph.Action, rec *state.StepRecord) (bool, error) {
	id := a.Step.ID
	cur, err := p.snapshot()
	if err != nil {
		return false, err
	}
	switch {
	case graph.IsTaskStep(id):
		tid := a.Step.Task
		t := p.plan.Tasks[tid]
		rv := p.rs.Steps[graph.TaskStep(tid, "review")]
		it := p.rs.Items[tid]
		if t == nil || rv == nil || it == nil {
			return false, fmt.Errorf("commit %s: missing review or item", id)
		}
		files := keptFiles(t, it)
		same, err := p.repo.DiffQuiet(p.ctx, rv.Tree, cur, lit(files)...)
		if err != nil {
			return false, err
		}
		if !same {
			rv.State = state.StepStale
			p.note(id, tid, "files changed since the review of task %s; review is stale", tid)
			return false, p.save()
		}
		base := it.BaseTree
		if base == "" {
			base = p.rs.BaseCommit
		}
		changed, err := p.repo.DiffNames(p.ctx, base, rv.Tree, lit(files)...)
		if err != nil {
			return false, err
		}
		subject := p.subject(t.Title)
		sha, done, err := commitPaths(p, changed, p.message(subject, "Spindle-Task: "+string(tid)))
		if err != nil {
			return false, err
		}
		if !done {
			sha = p.priorCommit(tid)
		}
		it.Kept = nil
		p.retirePending(t.Files)
		p.afterCommit(rec, id, tid, sha, done, subject)
		rec.Round = it.Rounds
		p.sha = sha
	case strings.HasPrefix(id, graph.ParentPrefix):
		tid := a.Step.Task
		t := p.plan.Tasks[tid]
		chk := p.rs.Steps[graph.ParentStep(tid, "check")]
		fix := p.rs.Steps[graph.ParentStep(tid, "fix-1")]
		if t == nil || chk == nil || fix == nil {
			return false, fmt.Errorf("commit %s: missing check or fix", id)
		}
		files, err := p.parentFixFiles(t, fix)
		if err != nil {
			return false, err
		}
		same, err := p.repo.DiffQuiet(p.ctx, chk.Tree, cur, lit(files)...)
		if err != nil {
			return false, err
		}
		if !same {
			chk.State = state.StepStale
			p.note(id, tid, "files changed since the check of parent %s; check is stale", tid)
			return false, p.save()
		}
		changed, err := p.repo.DiffNames(p.ctx, fix.BaseTree, chk.Tree, lit(files)...)
		if err != nil {
			return false, err
		}
		subject := p.subject(fmt.Sprintf("parent %s fix", tid))
		sha, done, err := commitPaths(p, changed, p.message(subject, "Spindle-Task: "+string(tid)))
		if err != nil {
			return false, err
		}
		p.afterCommit(rec, id, tid, sha, done, subject)
	case strings.HasPrefix(id, graph.FinalCommitPrefix):
		n := strings.TrimPrefix(id, graph.FinalCommitPrefix)
		fix := p.rs.Steps[graph.FinalFixStep(n)]
		if fix == nil {
			return false, fmt.Errorf("commit %s: missing fix wave", id)
		}
		reviewTree := cur
		var reviews []*state.StepRecord
		for _, rid := range []string{graph.FinalReviewStep, graph.FinalRefactorStep} {
			if r := p.rs.Steps[rid]; r != nil && r.State == state.StepDone && r.Ended.After(fix.Ended) {
				reviews = append(reviews, r)
				reviewTree = r.Tree
			}
		}
		// The commit holds every wave since the last final commit: a wave
		// whose re-review failed or that ended blocked left edits that only
		// this commit records. Waves run one at a time, so the first pending
		// wave's base tree is the tree before all of them.
		base := fix.BaseTree
		if waves := graph.PendingWaves(p.rs); len(waves) > 0 {
			if first := p.rs.Steps[waves[0]]; first.BaseTree != "" {
				base = first.BaseTree
			}
		}
		names, err := p.repo.DiffNames(p.ctx, base, reviewTree)
		if err != nil {
			return false, err
		}
		var changed []string
		folder, inFolder := changeFolder(p.root, p.cfg.Artifacts.Dir, p.rs.PlanPath)
		for _, nm := range names {
			if inFolder && p.cfg.Artifacts.Mode == "commit" && (nm == folder || strings.HasPrefix(nm, folder+"/")) {
				continue
			}
			changed = append(changed, nm)
		}
		same := true
		if len(changed) > 0 {
			var err error
			if same, err = p.repo.DiffQuiet(p.ctx, reviewTree, cur, lit(changed)...); err != nil {
				return false, err
			}
		}
		if !same {
			for _, r := range reviews {
				r.State = state.StepStale
			}
			p.note(id, "", "files changed since the re-review of wave %s; reviews are stale", n)
			return false, p.save()
		}
		subject := p.subject("fix wave " + n)
		sha, done, err := commitPaths(p, changed, p.message(subject, "Spindle-Wave: "+n))
		if err != nil {
			return false, err
		}
		p.afterCommit(rec, id, "", sha, done, subject)
	default:
		return false, fmt.Errorf("unknown commit step %s", id)
	}
	return true, nil
}

// priorCommit returns HEAD when it is this task's commit: a pass that
// crashed after the git commit and before it saved finds nothing left to
// commit, and the task's commit hash is still HEAD's.
func (p *pass) priorCommit(tid model.TaskID) string {
	msg, err := p.repo.Git(p.ctx, "log", "-1", "--format=%B")
	if err != nil || !strings.Contains(msg, "Spindle-Task: "+string(tid)+"\n") && !strings.HasSuffix(msg, "Spindle-Task: "+string(tid)) {
		return ""
	}
	sha, err := p.repo.Git(p.ctx, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return sha
}

func (p *pass) afterCommit(rec *state.StepRecord, id string, tid model.TaskID, sha string, done bool, subject string) {
	if !done {
		p.note(id, tid, "nothing to commit for %s", id)
		return
	}
	p.ledger(state.LedgerEvent{Kind: state.KindCommit, Step: id, Task: tid, Text: short(sha) + " " + subject})
}

// otherLeafFiles lists the files other leaves own while they write: the
// declared files and the kept files of every other leaf that is uncommitted
// and has a BaseTree. This leaf's own kept files are not in the list.
func (p *pass) otherLeafFiles(tid model.TaskID) []string {
	var other []string
	for _, id := range p.plan.Leaves() {
		if id == tid {
			continue
		}
		o := p.rs.Items[id]
		if o == nil || o.Committed || o.BaseTree == "" {
			continue
		}
		other = append(other, p.plan.Tasks[id].Files...)
		other = append(other, o.Kept...)
	}
	return other
}

// promotion runs the promote check after an implement step is done.
func (p *pass) promotion(rec *state.StepRecord) error {
	tid := rec.Task
	t := p.plan.Tasks[tid]
	it := p.rs.Items[tid]
	if t == nil || it == nil || it.BaseTree == "" {
		return nil
	}
	tree := rec.Tree
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return err
	}
	sinceBase, err := p.repo.DiffNames(p.ctx, it.BaseTree, tree)
	if err != nil {
		return err
	}
	uncommitted, err := p.repo.DiffNames(p.ctx, head, tree)
	if err != nil {
		return err
	}
	var changed []string
	for _, f := range sinceBase {
		if slices.Contains(uncommitted, f) && filepath.Join(p.root, f) != p.rs.PlanPath {
			changed = append(changed, f)
		}
	}
	other := p.otherLeafFiles(tid)
	// Pending work of a dropped or split task belongs to the leaves that
	// will declare its files, never to this one.
	other = append(other, p.pendingOutside(t.Files)...)
	lines, err := p.repo.DiffNumstatLines(p.ctx, it.BaseTree, tree, lit(t.Files)...)
	if err != nil {
		return err
	}
	v := sizecheckPromote(changed, keptFiles(t, it), other, lines, p.cfg)
	if v.OK {
		return nil
	}
	p.ledgers(graph.Promote(p.rs, tid, strings.Join(v.Reasons, "; ")))
	return nil
}
