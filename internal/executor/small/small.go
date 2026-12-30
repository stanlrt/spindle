package small

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/task"
)

// Executor implements executor.Executor for small/weaker models by driving the
// old engine inside the task worktree with configurable guardrails.
type Executor struct {
	Options
}

// New constructs a small Executor from opts.
func New(opts Options) Executor {
	return Executor{Options: opts}
}

var _ executor.Executor = Executor{}

//go:embed prompt.tmpl
var promptText string

var prompt = template.Must(template.New("prompt").Option("missingkey=error").Parse(promptText))

// ReportFile is where the prompt tells the session to write its builder report.
const ReportFile = ".spindle/report.toml"

// Prepare implements executor.Executor. It validates configuration safety
// invariants (such as 1-level max split depth and refusal of self-review) and
// builds the session launch prompt driving the old engine in a.Worktree.
func (e Executor) Prepare(a executor.Assignment) (session.Launch, error) {
	if a.Task.Stub {
		return session.Launch{}, fmt.Errorf("task %s has no spec.md; write it with the user first", a.Task.ID)
	}
	if err := e.Validate(a.Task.Profile); err != nil {
		return session.Launch{}, err
	}
	eff := e.Effective()
	rep, err := reportForm(a.Task)
	if err != nil {
		return session.Launch{}, err
	}
	var text strings.Builder
	if err := prompt.Execute(&text, map[string]any{
		"A":                a,
		"HasPartInputs":    hasPartInputs(a.Inputs),
		"TaskFile":         path.Join(a.TaskDir, "task.toml"),
		"SpecFile":         path.Join(a.TaskDir, "spec.md"),
		"ReportFile":       ReportFile,
		"Report":           rep,
		"CommandLimit":     inWords(eff.CommandLimit),
		"MaxSplitDepth":    eff.MaxSplitDepth,
		"MinSliceLines":    eff.MinSliceLines,
		"SafeCeilingLines": eff.SafeCeilingLines,
		"PlannerProfile":   eff.PlannerProfile,
		"ReviewerProfile":  eff.ReviewerProfile,
		"EscalateTypes":    strings.Join(eff.EscalateTypes, ", "),
	}); err != nil {
		return session.Launch{}, fmt.Errorf("prompt of task %s: %w", a.Task.ID, err)
	}
	return session.Launch{
		Name:       fmt.Sprintf("%s-%d", a.Task.ID, a.Attempt),
		Dir:        a.Worktree,
		Prompt:     text.String(),
		Model:      eff.Model,
		Permission: eff.Permission,
	}, nil
}

func hasPartInputs(inputs []executor.Input) bool {
	for _, in := range inputs {
		if len(in.Files) > 0 || strings.Contains(in.Task, "/") {
			return true
		}
	}
	return false
}

// MayFinish implements executor.Executor. It reads the old-engine run state in
// a.Worktree and refuses completion unless:
//   - profile review invariants hold (no self-review),
//   - a completed old-engine run exists with outcome merged,
//   - no step or command job is still running (including any step of a dropped
//     plan entry),
//   - the git worktree is clean and readable,
//   - no accepted failed review was followed by later edits without a fresh
//     passing review, and
//   - no uncommitted work, unreviewed edits, open findings (including minors),
//     or pending batch reviews remain.
func (e Executor) MayFinish(a executor.Assignment) error {
	if err := e.ValidateReview(a.Task.Profile); err != nil {
		return err
	}
	if strings.TrimSpace(a.Worktree) == "" {
		return errors.New("small: worktree path is empty")
	}
	store, err := state.Active(a.Worktree)
	if err != nil {
		if errors.Is(err, state.ErrNoRun) {
			return fmt.Errorf("small: no old-engine run exists in %s; complete a run before finishing", a.Worktree)
		}
		return fmt.Errorf("small: read active run in %s: %w", a.Worktree, err)
	}
	rs, err := store.Load()
	if err != nil {
		return fmt.Errorf("small: load old-engine run state: %w", err)
	}

	if err := checkNoRunningSteps(rs); err != nil {
		return err
	}
	if err := checkNoAliveJobs(rs, store.JobsDir()); err != nil {
		return err
	}
	if err := checkRunCompleted(rs); err != nil {
		return err
	}

	headTree, err := checkWorktreeClean(a.Worktree)
	if err != nil {
		return err
	}
	if err := checkNoUncommittedState(rs); err != nil {
		return err
	}
	if err := checkReviewsFresh(rs, headTree); err != nil {
		return err
	}
	if err := checkBatchReviews(rs, headTree); err != nil {
		return err
	}
	return nil
}

// checkNoRunningSteps refuses if any step record in rs.Steps is still running,
// including archived records and steps belonging to dropped plan entries.
func checkNoRunningSteps(rs *state.RunState) error {
	var running []string
	for key, r := range rs.Steps {
		if r != nil && r.State == state.StepRunning {
			running = append(running, key)
		}
	}
	if len(running) > 0 {
		slices.Sort(running)
		return fmt.Errorf("small: old-engine run %s still has running step(s): %s", rs.ID, strings.Join(running, ", "))
	}
	return nil
}

// checkNoAliveJobs refuses if any supervised command job belonging to the run
// is still alive, including jobs started for a dropped plan entry.
func checkNoAliveJobs(rs *state.RunState, jobsDir string) error {
	all, err := jobs.List(jobsDir)
	if err != nil {
		return fmt.Errorf("small: read jobs for run %s: %w", rs.ID, err)
	}
	var alive []string
	for _, j := range all {
		if jobs.Alive(j) {
			label := j.ID
			if j.Step != "" {
				label = fmt.Sprintf("%s (%s)", j.Step, j.ID)
			}
			alive = append(alive, label)
		}
	}
	if len(alive) > 0 {
		slices.Sort(alive)
		return fmt.Errorf("small: old-engine run %s still has running command job(s): %s", rs.ID, strings.Join(alive, ", "))
	}
	return nil
}

func checkRunCompleted(rs *state.RunState) error {
	if rs.Finished == nil {
		return fmt.Errorf("small: old-engine run %s is not complete (still in progress)", rs.ID)
	}
	if rs.Outcome != string(model.StatusMerged) {
		return fmt.Errorf("small: old-engine run %s ended with outcome %q, want %q", rs.ID, rs.Outcome, model.StatusMerged)
	}
	if rs.StalePlanReview {
		return fmt.Errorf("small: old-engine run %s has a stale plan review", rs.ID)
	}
	if len(rs.AutoFailures) > 0 {
		steps := make([]string, 0, len(rs.AutoFailures))
		for step := range rs.AutoFailures {
			steps = append(steps, step)
		}
		slices.Sort(steps)
		return fmt.Errorf("small: old-engine run %s has unresolved auto failure(s): %s", rs.ID, strings.Join(steps, ", "))
	}
	return nil
}

// checkWorktreeClean verifies that dir itself is a valid git worktree with a
// clean working tree (ignoring only files inside .spindle/) and returns HEAD's
// tree SHA. It fails closed on any git, root-mismatch, or HEAD error.
func checkWorktreeClean(dir string) (string, error) {
	repo, err := gitx.Open(dir)
	if err != nil {
		return "", fmt.Errorf("small: open git worktree %s: %w", dir, err)
	}
	if !samePath(repo.Root, dir) {
		return "", fmt.Errorf("small: worktree %s is not a git worktree root (git resolved %s)", dir, repo.Root)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"},
		"-c", "core.fsmonitor=false", "status", "--porcelain=v2", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return "", fmt.Errorf("small: check worktree status: %w", err)
	}
	dirty, err := parsePorcelainV2Dirty(out)
	if err != nil {
		return "", err
	}
	if len(dirty) > 0 {
		slices.Sort(dirty)
		dirty = slices.Compact(dirty)
		return "", fmt.Errorf("small: worktree has uncommitted change(s): %s", strings.Join(dirty, ", "))
	}

	headTree, err := repo.HeadTree(ctx)
	if err != nil {
		return "", fmt.Errorf("small: read HEAD tree in %s: %w", dir, err)
	}
	if strings.TrimSpace(headTree) == "" {
		return "", fmt.Errorf("small: HEAD tree in %s is empty", dir)
	}
	return headTree, nil
}

func parsePorcelainV2Dirty(out []byte) ([]string, error) {
	columns := map[byte]int{'1': 8, '2': 9, 'u': 10, '?': 1}
	words := strings.Split(string(out), "\x00")
	var dirty []string
	for i := 0; i < len(words); i++ {
		word := words[i]
		if word == "" || word[0] == '#' {
			continue
		}
		n, ok := columns[word[0]]
		col := strings.SplitN(word, " ", n+1)
		if !ok || len(col) != n+1 {
			return nil, fmt.Errorf("small: unexpected git status row: %q", word)
		}
		p := col[n]
		if !isSpindleInternalPath(p) {
			dirty = append(dirty, p)
		}
		if word[0] == '2' {
			// Rename/copy records follow with the original path as the next NUL token.
			if i+1 >= len(words) {
				return nil, fmt.Errorf("small: truncated git status rename row: %q", word)
			}
			i++
			oldPath := words[i]
			if oldPath != "" && !isSpindleInternalPath(oldPath) {
				dirty = append(dirty, oldPath)
			}
		}
	}
	return dirty, nil
}

func isSpindleInternalPath(p string) bool {
	p = strings.TrimSuffix(filepath.ToSlash(p), "/")
	return p == ".spindle" || strings.HasPrefix(p, ".spindle/")
}

func samePath(a, b string) bool {
	return realPath(a) == realPath(b)
}

func realPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(realPath(parent), filepath.Base(p))
	}
	return p
}

func checkNoUncommittedState(rs *state.RunState) error {
	if len(rs.PendingBases) > 0 {
		files := make([]string, 0, len(rs.PendingBases))
		for f := range rs.PendingBases {
			files = append(files, f)
		}
		slices.Sort(files)
		return fmt.Errorf("small: old-engine run %s has uncommitted work from dropped or split task(s): %s", rs.ID, strings.Join(files, ", "))
	}
	if waves := graph.PendingWaves(rs); len(waves) > 0 {
		return fmt.Errorf("small: old-engine run %s has uncommitted fix wave(s): %s", rs.ID, strings.Join(waves, ", "))
	}

	activeInBatches := make(map[model.TaskID]bool)
	for _, batch := range rs.Batches {
		for _, tid := range batch {
			activeInBatches[tid] = true
		}
	}

	var uncommitted []string
	for id, it := range rs.Items {
		if it == nil || it.Committed || it.Phase == graph.ParentCommitted {
			continue
		}
		// Dropped/split tasks stay in rs.Items with BaseTree and Kept cleared
		// after releaseOrphans moves their files to PendingBases. Refuse any
		// item that is still in an active batch, still holds unreleased work,
		// or belongs to a batchless quick run.
		if activeInBatches[id] || it.BaseTree != "" || len(it.Kept) > 0 || (len(rs.Batches) == 0 && rs.Mode == "quick") {
			uncommitted = append(uncommitted, string(id))
		}
	}
	if len(uncommitted) > 0 {
		slices.Sort(uncommitted)
		return fmt.Errorf("small: old-engine run %s has uncommitted item(s): %s", rs.ID, strings.Join(uncommitted, ", "))
	}
	return nil
}

// checkReviewsFresh enforces that:
//   - no open findings (critical, important, or minor) or MinorFindings remain,
//   - no unreviewed commit edits (live or archived) remain without a fresh
//     passing review covering headTree,
//   - an accepted failed review never counts as a pass for later edits,
//   - no unresolved failed review remains (never masked by a concurrent or
//     unrelated review step), and
//   - headTree is covered by a stamped passing review or an unchanged accepted
//     review.
func checkReviewsFresh(rs *state.RunState, headTree string) error {
	for _, f := range rs.Findings {
		if f.State == state.FindingOpen {
			return fmt.Errorf("small: old-engine run %s has open %s finding %s", rs.ID, f.Severity, f.ID)
		}
	}
	if len(rs.MinorFindings) > 0 {
		return fmt.Errorf("small: old-engine run %s still has open minor finding report(s): %s", rs.ID, strings.Join(rs.MinorFindings, ", "))
	}

	keys := sortedStepKeys(rs)

	// Unreviewed commit edits (live or archived) must be followed by a fresh
	// passing review covering headTree.
	for _, key := range keys {
		r := rs.Steps[key]
		if r == nil || len(r.Unreviewed) == 0 {
			continue
		}
		target := ""
		if r.Task != "" {
			target = graph.TaskStep(r.Task, "review")
		}
		if !hasFreshPassingReviewAfter(rs, r.Ended, headTree, target, true) {
			return fmt.Errorf("small: old-engine run %s has unreviewed commit edits from %s (%s) without a subsequent passing review",
				rs.ID, key, strings.Join(r.Unreviewed, ", "))
		}
	}

	// Check every failed review (live or archived).
	for _, key := range keys {
		r := rs.Steps[key]
		if !isCodeReviewStep(key, r) || r.State != state.StepDone || r.Status != model.StatusFail {
			continue
		}
		baseID := state.Unarchived(key)
		accepted, acceptTime, acceptTree := reviewAccepted(rs, r)
		if accepted {
			edited, editCutoff := hasLaterEditsAfterReview(rs, r, acceptTime, acceptTree, headTree)
			if edited && !hasFreshPassingReviewAfter(rs, editCutoff, headTree, baseID, true) {
				return fmt.Errorf("small: accepted failed review %s in run %s is no pass for later edits; a fresh passing review is required", baseID, rs.ID)
			}
			continue
		}
		requireHead := graph.IsFinalReview(baseID)
		if !hasFreshPassingReviewAfter(rs, r.Ended, headTree, baseID, requireHead) {
			return fmt.Errorf("small: failed review %s in run %s has no subsequent passing review", baseID, rs.ID)
		}
	}

	// Ensure headTree is actually covered by a live stamped passing review or
	// an unchanged accepted failed review (closes zero-review and unstamped
	// review escapes as well as unreviewed post-review commits).
	headCovered := false
	for _, key := range keys {
		r := rs.Steps[key]
		if !isCodeReviewStep(key, r) || state.Archived(key) || r.State != state.StepDone {
			continue
		}
		t := reviewTree(r)
		if isPassingReview(r) && t != "" && t == headTree {
			headCovered = true
			break
		}
		if r.Status == model.StatusFail {
			if accepted, acceptTime, acceptTree := reviewAccepted(rs, r); accepted {
				edited, _ := hasLaterEditsAfterReview(rs, r, acceptTime, acceptTree, headTree)
				if !edited && (t == headTree || acceptTree == headTree) {
					headCovered = true
					break
				}
			}
		}
	}
	if !headCovered {
		return fmt.Errorf("small: worktree HEAD tree %s is not covered by a fresh passing review in run %s", headTree, rs.ID)
	}

	return nil
}

// checkBatchReviews ensures every batch recorded in rs.Batches has all tasks
// committed and a fresh passing review (batch-level review, per-task reviews,
// or a passing final review covering headTree).
func checkBatchReviews(rs *state.RunState, headTree string) error {
	for i, batch := range rs.Batches {
		if len(batch) == 0 {
			continue
		}
		batchNum := i + 1
		var latestWrite time.Time
		for _, tid := range batch {
			it := rs.Items[tid]
			if it == nil || (!it.Committed && it.Phase != graph.ParentCommitted) {
				return fmt.Errorf("small: batch %d in run %s has uncommitted task %s", batchNum, rs.ID, tid)
			}
			if w := latestTaskWriterEnd(rs, tid); w.After(latestWrite) {
				latestWrite = w
			}
		}

		if batchHasFreshReview(rs, batchNum, batch, latestWrite, headTree) {
			continue
		}
		return fmt.Errorf("small: batch %d review is pending or stale in run %s", batchNum, rs.ID)
	}
	return nil
}

func batchHasFreshReview(rs *state.RunState, batchNum int, batch []model.TaskID, latestWrite time.Time, headTree string) bool {
	// 1. Dedicated batch-level review: batch-<n>/review
	batchStep := fmt.Sprintf("batch-%d/review", batchNum)
	if r := rs.Steps[batchStep]; isPassingReview(r) && !latestWrite.After(r.Ended) && reviewTree(r) != "" {
		return true
	}

	// 2. Final review covering the whole branch after this batch's writers.
	finalSteps := []string{graph.FinalReviewStep}
	if rs.Mode == "quick" {
		finalSteps = append(finalSteps, graph.FinalRefactorStep)
	}
	for _, finalID := range finalSteps {
		if r := rs.Steps[finalID]; isPassingReview(r) && !latestWrite.After(r.Ended) && reviewTree(r) == headTree {
			return true
		}
	}

	// 3. Per-task passing reviews for every task in the batch.
	allTasksReviewed := true
	for _, tid := range batch {
		r := rs.Steps[graph.TaskStep(tid, "review")]
		tw := latestTaskWriterEnd(rs, tid)
		if !isPassingReview(r) || tw.After(r.Ended) || reviewTree(r) == "" {
			allTasksReviewed = false
			break
		}
	}
	return allTasksReviewed
}

// latestTaskWriterEnd returns the latest end time of actual writer steps
// (implement and fix steps) for tid. Commit steps run after review and are
// checked separately via StepRecord.Unreviewed and HEAD tree coverage.
func latestTaskWriterEnd(rs *state.RunState, tid model.TaskID) time.Time {
	var latest time.Time
	for key, r := range rs.Steps {
		if r == nil || r.State != state.StepDone {
			continue
		}
		id := state.Unarchived(key)
		if !graph.IsTaskWriterStep(id, tid) {
			continue
		}
		if r.Ended.After(latest) {
			latest = r.Ended
		}
	}
	return latest
}

func isCodeReviewStep(key string, r *state.StepRecord) bool {
	if r == nil {
		return false
	}
	id := state.Unarchived(key)
	if r.Role == model.RolePlanReviewer || id == "plan-review" || id == graph.HumanPlanReviewStep {
		return false
	}
	if graph.IsFinalReview(id) || strings.HasSuffix(id, "/review") {
		return true
	}
	return r.Role == model.RoleTaskReviewer ||
		r.Role == model.RoleFinalReviewer ||
		r.Role == model.RoleRefactorReviewer
}

func isPassingReview(r *state.StepRecord) bool {
	return r != nil && r.State == state.StepDone && (r.Status == model.StatusPass || r.Status == model.StatusPassMinor)
}

// isWriterStep reports steps that author code edits (implement and fix steps),
// excluding human prompts and post-review commit steps.
func isWriterStep(key string, r *state.StepRecord) bool {
	if r == nil {
		return false
	}
	id := state.Unarchived(key)
	if graph.IsHumanStep(id) {
		return false
	}
	if r.Role == model.RoleImplementer || r.Role == model.RoleFixer {
		return true
	}
	if graph.IsFinalFix(id) {
		return true
	}
	if graph.IsTaskStep(id) {
		return strings.HasSuffix(id, "/implement") || strings.Contains(id, "/fix-")
	}
	if strings.HasPrefix(id, graph.ParentPrefix) {
		return strings.Contains(id, "/fix-")
	}
	return false
}

func reviewTree(r *state.StepRecord) string {
	if r == nil {
		return ""
	}
	if r.Shown != nil && r.Shown.Tree != "" {
		return r.Shown.Tree
	}
	return r.Tree
}

// isHumanAcceptAction reports whether human step record h chose stop/accept.
// An explicit non-stop action (such as "wave" or "abandon") overrides Accept.
func isHumanAcceptAction(h *state.StepRecord) bool {
	if h == nil || h.State != state.StepDone {
		return false
	}
	if h.Action != "" {
		return h.Action == graph.ActionStop
	}
	return h.Accept
}

// reviewAccepted reports whether a failed review r was legitimately accepted
// by a matching human acceptance step or by having every finding on its report
// accepted (with none open).
func reviewAccepted(rs *state.RunState, r *state.StepRecord) (accepted bool, acceptTime time.Time, acceptTree string) {
	if h := rs.Steps[graph.HumanFixWavesStep]; isHumanAcceptAction(h) && graph.IsFinalReview(r.ID) && h.Ended.After(r.Ended) {
		tree := graph.AcceptedTree(rs, r)
		if tree == "" {
			tree = h.Tree
		}
		return true, h.Ended, tree
	}
	for _, key := range sortedStepKeys(rs) {
		h := rs.Steps[key]
		if !isHumanAcceptAction(h) || !graph.IsHumanStep(state.Unarchived(key)) {
			continue
		}
		if !h.Ended.After(r.Ended) {
			continue
		}
		if !humanAppliesToReview(state.Unarchived(key), r) {
			continue
		}
		if !accepted || h.Ended.After(acceptTime) {
			accepted = true
			acceptTime = h.Ended
			acceptTree = h.Tree
		}
	}
	if accepted {
		return true, acceptTime, acceptTree
	}
	repKey := r.Report
	if repKey == "" {
		repKey = r.ID
	}
	sawAccepted := false
	for _, f := range rs.Findings {
		if f.Report != repKey {
			continue
		}
		if f.State == state.FindingOpen {
			return false, time.Time{}, ""
		}
		if f.State == state.FindingAccepted {
			sawAccepted = true
		}
	}
	if sawAccepted {
		return true, r.Ended, reviewTree(r)
	}
	return false, time.Time{}, ""
}

// humanAppliesToReview restricts failure acceptance to the exact human step
// authorized to accept r: human/fix-waves for final reviews, and exact
// human/batch-<n> for batch-<n>/review. Review-churn prompts (human/review-*)
// never accept failed reviews.
func humanAppliesToReview(humanID string, r *state.StepRecord) bool {
	if humanID == graph.HumanFixWavesStep {
		return graph.IsFinalReview(r.ID)
	}
	if n, ok := batchReviewNumber(r.ID); ok {
		return humanID == "human/batch-"+strconv.Itoa(n)
	}
	return false
}

// hasLaterEditsAfterReview reports whether code changed after failed review r
// (or after its acceptance), returning the timestamp of the latest edit.
// When headTree is known and both the review and acceptance lack a stamped
// tree, it fails closed (edited = true).
func hasLaterEditsAfterReview(rs *state.RunState, r *state.StepRecord, acceptTime time.Time, acceptTree, headTree string) (bool, time.Time) {
	cutoff := r.Ended
	if acceptTime.After(cutoff) {
		cutoff = acceptTime
	}
	edited := false

	rvTree := reviewTree(r)
	if headTree != "" {
		if rvTree == "" && acceptTree == "" {
			edited = true
		}
		if rvTree != "" && headTree != rvTree {
			edited = true
		}
		if acceptTree != "" && headTree != acceptTree {
			edited = true
		}
	}

	for _, key := range sortedStepKeys(rs) {
		w := rs.Steps[key]
		if !isWriterStep(key, w) || w.State != state.StepDone {
			continue
		}
		if w.Ended.After(r.Ended) || (!acceptTime.IsZero() && w.Ended.After(acceptTime)) {
			edited = true
			if w.Ended.After(cutoff) {
				cutoff = w.Ended
			}
		}
	}

	for _, key := range sortedStepKeys(rs) {
		rec := rs.Steps[key]
		if rec == nil || len(rec.Unreviewed) == 0 {
			continue
		}
		if rec.Ended.After(r.Ended) {
			edited = true
			if rec.Ended.After(cutoff) {
				cutoff = rec.Ended
			}
		}
	}

	return edited, cutoff
}

// hasFreshPassingReviewAfter reports whether a live passing review with
// matching scope ended strictly after cutoff and has valid tree coverage.
func hasFreshPassingReviewAfter(rs *state.RunState, cutoff time.Time, headTree, targetStep string, requireHeadTree bool) bool {
	for _, key := range sortedStepKeys(rs) {
		if state.Archived(key) {
			continue
		}
		pr := rs.Steps[key]
		if !isCodeReviewStep(key, pr) || !isPassingReview(pr) {
			continue
		}
		if !clearsReviewTarget(rs, key, targetStep) {
			continue
		}
		if !pr.Ended.After(cutoff) {
			continue
		}
		t := reviewTree(pr)
		if t == "" {
			continue
		}
		if (requireHeadTree || graph.IsFinalReview(key)) && t != headTree {
			continue
		}
		return true
	}
	return false
}

// clearsReviewTarget enforces exact review scope matching so concurrent or
// unrelated passing reviews can never mask a failed review.
func clearsReviewTarget(rs *state.RunState, candidateKey, targetStep string) bool {
	switch {
	case targetStep == "":
		return graph.IsFinalReview(candidateKey)
	case targetStep == graph.FinalReviewStep:
		return candidateKey == graph.FinalReviewStep
	case targetStep == graph.FinalRefactorStep:
		return candidateKey == graph.FinalRefactorStep
	case isBatchReviewStep(targetStep):
		return candidateKey == targetStep || candidateKey == graph.FinalReviewStep
	}
	if tid, ok := taskReviewID(targetStep); ok {
		if candidateKey == targetStep || candidateKey == graph.FinalReviewStep {
			return true
		}
		if bn, ok := batchReviewNumber(candidateKey); ok && bn >= 1 && bn <= len(rs.Batches) {
			return slices.Contains(rs.Batches[bn-1], tid)
		}
		return false
	}
	return candidateKey == targetStep || candidateKey == graph.FinalReviewStep
}

func isBatchReviewStep(id string) bool {
	_, ok := batchReviewNumber(id)
	return ok
}

func batchReviewNumber(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "batch-")
	if !ok {
		return 0, false
	}
	numStr, ok := strings.CutSuffix(rest, "/review")
	if !ok || numStr == "" {
		return 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 1 || strconv.Itoa(n) != numStr {
		return 0, false
	}
	return n, true
}

func taskReviewID(id string) (model.TaskID, bool) {
	rest, ok := strings.CutPrefix(id, graph.TaskPrefix)
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, "/review")
	if !ok || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return model.TaskID(name), true
}

func sortedStepKeys(rs *state.RunState) []string {
	keys := make([]string, 0, len(rs.Steps))
	for k := range rs.Steps {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func inWords(d time.Duration) string {
	count, unit := d/time.Minute, "minute"
	switch {
	case d == 0:
		return ""
	case d%time.Second != 0:
		return d.String()
	case d%time.Minute != 0:
		count, unit = d/time.Second, "second"
	}
	if count != 1 {
		unit += "s"
	}
	return strconv.FormatInt(int64(count), 10) + " " + unit
}

func reportForm(t task.Task) (string, error) {
	type evidence struct {
		Rule  string `toml:"rule"`
		Proof string `toml:"proof"`
	}
	form := struct {
		Summary   string     `toml:"summary"`
		Interface string     `toml:"interface"`
		NotDone   string     `toml:"not_done"`
		Evidence  []evidence `toml:"evidence"`
	}{}
	for _, a := range t.Accept {
		form.Evidence = append(form.Evidence, evidence{Rule: a.Rule})
	}
	data, err := toml.Marshal(form)
	if err != nil {
		return "", fmt.Errorf("report form of task %s: %w", t.ID, err)
	}
	return strings.TrimSpace(string(data)), nil
}
