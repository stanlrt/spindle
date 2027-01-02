package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/markdown"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// The functions in this file run for the user, in any folder of the repository
// but a task worktree. Each one works whether or not Serve runs.

// forUser refuses a command in the worktree of a task or from a builder/reviewer
// session even if it changed directory outside its worktree, because a builder
// could weaken its own spec or approve its own gates.
func (r *Repo) forUser(ctx context.Context, c lifecycle.Command) error {
	taskID, inTask, err := r.builderCaller(ctx, os.Getenv)
	if err != nil {
		return err
	}
	if !inTask {
		return nil
	}
	rec, err := r.store.Record(taskID)
	if errors.As(err, new(*lifecycle.UnreadableError)) || taskID == "" {
		rec, err = lifecycle.Record{Task: taskID, State: lifecycle.Starting}, nil
	}
	if err != nil {
		return err
	}
	return lifecycle.Check(rec, lifecycle.Request{Command: c, By: lifecycle.Builder}, lifecycle.Situation{})
}

// forUserNamed refuses a gate-level user command when run inside a task
// worktree or by a builder/reviewer session, naming the exact command in the
// refusal text and listing valid builder commands.
func (r *Repo) forUserNamed(ctx context.Context, getenv func(string) string, cmdName, extraWhy string) error {
	taskID, inTask, err := r.builderCaller(ctx, getenv)
	if err != nil {
		return err
	}
	if !inTask {
		return nil
	}
	rec, err := r.store.Record(taskID)
	if errors.As(err, new(*lifecycle.UnreadableError)) || taskID == "" {
		rec, err = lifecycle.Record{Task: taskID, State: lifecycle.Starting}, nil
	}
	if err != nil {
		return err
	}
	why := cmdName + " is for the user only"
	if extraWhy != "" {
		why += "; " + extraWhy
	}
	return &lifecycle.Refusal{
		Task:  rec.Task,
		State: rec.State,
		Why:   why,
		Valid: lifecycle.ValidCommands(rec, lifecycle.Builder, lifecycle.Situation{}),
	}
}

// builderCaller detects whether the current process is inside a task worktree
// OR belongs to an active builder/reviewer harness session (even after cd-ing
// into the main checkout).
func (r *Repo) builderCaller(ctx context.Context, getenv func(string) string) (taskID string, isBuilder bool, err error) {
	if id, inTask, err := r.taskWorktreeHere(ctx); err != nil || inTask {
		return id, inTask, err
	}
	if getenv == nil {
		return "", false, nil
	}
	if getenv("SPINDLE_ROLE") == roleReviewer {
		return "", true, nil
	}
	sids := r.callerSessionIDs(getenv)
	if len(sids) == 0 {
		return "", false, nil
	}
	records, _ := r.store.Records()
	for _, rec := range records {
		if !rec.Running() {
			continue
		}
		if rec.Session.ID != "" && slices.Contains(sids, rec.Session.ID) {
			return rec.Task, true, nil
		}
		if rec.Worktree != "" {
			if a, ok, aerr := readFile[attempt](rec.Worktree, attemptFile); aerr == nil && ok && a.Session != "" && slices.Contains(sids, a.Session) {
				return rec.Task, true, nil
			}
		}
	}
	// Also check active detached reviewer worktrees (.review-*) across both the
	// default worktree directory and any custom worktree parent dirs from active
	// records so a reviewer that cd'd out cannot run user-only commands.
	wtDirs := []string{r.main + ".spindle"}
	for _, rec := range records {
		if rec.Worktree != "" {
			if parent := filepath.Dir(rec.Worktree); !slices.Contains(wtDirs, parent) {
				wtDirs = append(wtDirs, parent)
			}
		}
	}
	for _, wtBase := range wtDirs {
		if !exists(wtBase) {
			continue
		}
		if entries, err := os.ReadDir(wtBase); err == nil {
			for _, ent := range entries {
				if !ent.IsDir() || !strings.HasPrefix(ent.Name(), ".review-") {
					continue
				}
				if a, ok, aerr := readFile[attempt](filepath.Join(wtBase, ent.Name()), attemptFile); aerr == nil && ok && a.Session != "" && slices.Contains(sids, a.Session) {
					return a.Task, true, nil
				}
			}
		}
	}
	return "", false, nil
}

// callerSessionIDs extracts any harness session ID present in getenv, using
// registered harness adapters plus well-known harness session variables when
// running from a CLI command without adapters registered.
func (r *Repo) callerSessionIDs(getenv func(string) string) []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, h := range r.Harnesses {
		add(h.SessionID(getenv))
	}
	for _, envName := range []string{"CLAUDE_CODE_SESSION_ID", "SPINDLE_SESSION_ID", "CODEX_SESSION_ID"} {
		add(getenv(envName))
	}
	return ids
}

func (r *Repo) taskWorktreeHere(ctx context.Context) (taskID string, inTask bool, err error) {
	a, err := r.attemptHere()
	if err == nil {
		return a.Task, true, nil
	}
	isDamaged := damaged(err)
	if !errors.Is(err, ErrNoTask) && !isDamaged {
		return "", false, err
	}
	if samePath(r.here, r.main) {
		return "", false, nil
	}
	if records, recErr := r.store.Records(); recErr == nil || len(records) > 0 {
		for _, rec := range records {
			if rec.Worktree != "" && samePath(rec.Worktree, r.here) {
				return rec.Task, true, nil
			}
		}
	}
	if branch, gitErr := (&gitx.Repo{Root: r.here}).Git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD"); gitErr == nil {
		if id, ok := strings.CutPrefix(branch, trunk.BuilderBranch("")); ok && id != "" {
			return id, true, nil
		}
	}
	if isDamaged {
		return filepath.Base(r.here), true, nil
	}
	return "", false, nil
}

// Reply is `task reply`.
func (r *Repo) Reply(ctx context.Context, id string, reply lifecycle.Reply) (lifecycle.Result, error) {
	if err := r.forUser(ctx, lifecycle.CommandReply); err != nil {
		return lifecycle.Result{}, err
	}
	if !r.hasStoreData() {
		if _, err := r.openTrunk(ctx); err != nil {
			return lifecycle.Result{}, err
		}
	}
	return r.store.Apply(id, reply)
}

// Approve is `task approve <id>[/<name>]`: binds human approval to the task's
// current candidate review key (or to the named human condition's content key)
// under state.lock, whether or not Serve runs.
func (r *Repo) Approve(ctx context.Context, rawID string) (lifecycle.Result, error) {
	if err := r.forUser(ctx, lifecycle.CommandApprove); err != nil {
		return lifecycle.Result{}, err
	}
	id, condName, isCond := task.SplitID(rawID)
	if isCond && (strings.TrimSpace(id) == "" || strings.TrimSpace(condName) == "" || strings.Contains(condName, "/")) {
		return lifecycle.Result{}, &lifecycle.Refusal{
			Task: id, State: lifecycle.Planned,
			Why:   fmt.Sprintf("%q is not a valid task or condition id (<id>/<name>)", rawID),
			Valid: []string{"spindle status"},
		}
	}
	if !r.hasStoreData() {
		if _, err := r.openTrunk(ctx); err != nil {
			return lifecycle.Result{}, err
		}
	}
	rec, err := r.store.Record(id)
	if err != nil {
		return lifecycle.Result{}, err
	}
	by := "user"
	if sids := r.callerSessionIDs(os.Getenv); len(sids) > 0 {
		by = "session:" + sids[0]
	}
	if isCond {
		if err := lifecycle.Check(rec, lifecycle.Request{Command: lifecycle.CommandApprove, Condition: condName}, lifecycle.Situation{}); err != nil {
			return lifecycle.Result{}, err
		}
		t, err := r.openTrunk(ctx)
		if err != nil {
			return lifecycle.Result{}, err
		}
		v, err := r.readView(ctx, t, nil)
		if err != nil {
			return lifecycle.Result{}, err
		}
		tk, open := v.graph.Task(id)
		if !open {
			return lifecycle.Result{}, &lifecycle.Refusal{
				Task: id, State: rec.State,
				Why:   fmt.Sprintf("task %q is not open on trunk", id),
				Valid: lifecycle.ValidCommands(rec, lifecycle.User, lifecycle.Situation{}),
			}
		}
		cond, ok := tk.HumanCondition(condName)
		if !ok {
			return lifecycle.Result{}, &lifecycle.Refusal{
				Task: id, State: rec.State,
				Why:   fmt.Sprintf("task %q has no human condition %q", id, condName),
				Valid: lifecycle.ValidCommands(rec, lifecycle.User, lifecycle.Situation{}),
			}
		}
		key, err := r.partContentKey(ctx, t, v, rec, tk, cond, nil)
		if err != nil {
			return lifecycle.Result{}, &lifecycle.Refusal{
				Task: id, State: rec.State,
				Why:   err.Error(),
				Valid: lifecycle.ValidCommands(rec, lifecycle.User, lifecycle.Situation{}),
			}
		}
		return r.store.Apply(id, lifecycle.Approve{Condition: condName, ReviewKey: key, By: by})
	}
	reviewKey := ""
	if rec.Candidate != nil {
		reviewKey = rec.Candidate.ReviewKey
		if reviewKey == "" && rec.Candidate.Commit != "" && rec.Candidate.Base != "" {
			if t, terr := r.openTrunk(ctx); terr == nil {
				v, _ := r.readView(ctx, t, nil)
				if rk, _, rerr := r.cachedReviewKey(ctx, t, v, rec.Candidate.Base, rec.Candidate.Commit, id); rerr == nil {
					reviewKey = rk
				}
			}
		}
	}
	return r.store.Apply(id, lifecycle.Approve{ReviewKey: reviewKey, By: by})
}

var errAlreadyClosed = errors.New("already closed on trunk")

// CancelOutcome says what `task cancel` did.
type CancelOutcome int

const (
	// CancelledOnTrunk means an open task was closed as cancelled on trunk
	// (or was already closed as cancelled on trunk before Serve saw it).
	CancelledOnTrunk CancelOutcome = iota
	// AlreadyDoneOnTrunk means the task was already closed as done on trunk
	// before Serve saw it.
	AlreadyDoneOnTrunk
	// CleanupQueued means a closed task's cleanup was queued again for Serve.
	CleanupQueued
	// RecordDropped means a closed task had only late undelivered messages
	// left, and its record was removed with nothing left for Serve to do.
	RecordDropped
)

// Cancel is `task cancel`. An open task gets a closing line on trunk, which
// Serve follows. For a closed one it repeats the cleanup, or drops a correction
// that came too late.
func (r *Repo) Cancel(ctx context.Context, id string) (CancelOutcome, error) {
	if err := r.forUser(ctx, lifecycle.CommandCancel); err != nil {
		return 0, err
	}
	rec, err := r.store.Record(id)
	wasUnreadable := false
	if errors.As(err, new(*lifecycle.UnreadableError)) {
		wasUnreadable = true
		// The cancelling needs nothing of it; Serve will set it aside and clean up.
		rec, err = lifecycle.Record{Task: id, State: lifecycle.Planned}, nil
	}
	if err != nil {
		return 0, err
	}
	if rec.State.Final() {
		res, err := r.store.Apply(id, lifecycle.Cancel{})
		if res.Remove {
			return RecordDropped, err
		}
		return CleanupQueued, err
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return 0, err
	}
	var (
		alreadyOutcome task.Outcome
		rawControl     []byte
	)
	_, err = t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		rawControl = s.Control
		if err := lifecycle.Check(rec, lifecycle.Request{Command: lifecycle.CommandCancel}, lifecycle.Situation{NeededBy: neededBy(s, id)}); err != nil {
			return trunk.Change{}, err
		}
		c, err := s.Close(id, task.Cancelled, r.Now())
		if errors.Is(err, trunk.ErrNotOpen) {
			if outcome := closedOutcome(s, id); outcome != "" {
				if rec.Running() || wasUnreadable {
					alreadyOutcome = outcome
					return trunk.Change{}, errAlreadyClosed
				}
				final := lifecycle.Done
				if outcome == task.Cancelled {
					final = lifecycle.Cancelled
				}
				return trunk.Change{}, lifecycle.Check(lifecycle.Record{Task: id, State: final}, lifecycle.Request{Command: lifecycle.CommandCancel}, lifecycle.Situation{})
			}
			// Folder vanished without a closing line while the task was running.
			if rec.Running() || wasUnreadable {
				c, err = s.CloseMissing(id, r.Now())
			}
		}
		c.Message = "chore(spindle): cancel " + id
		return c, err
	})
	var (
		outcome task.Outcome
		result  CancelOutcome
	)
	switch {
	case errors.Is(err, errAlreadyClosed):
		outcome = alreadyOutcome
		if alreadyOutcome == task.Done {
			result = AlreadyDoneOnTrunk
		} else {
			result = CancelledOnTrunk
		}
	case err != nil:
		return CancelledOnTrunk, err
	default:
		outcome = task.Cancelled
		result = CancelledOnTrunk
	}
	// Immediately reconcile the local store record so `spindle status` and
	// `spindle statusline` reflect the cancellation without waiting for
	// `spindle serve`. Worktree/branch cleanup remains queued as a Cleanup
	// effect for `spindle serve` so unmerged commits are never discarded.
	cur, curErr := r.store.Record(id)
	curUnreadable := errors.As(curErr, new(*lifecycle.UnreadableError))
	if (curErr == nil && cur.Running()) || curUnreadable {
		in := lifecycle.Input{Event: lifecycle.EventClosed, Outcome: outcome}
		if curUnreadable {
			control, _ := r.readControl(rawControl)
			in.Branch = trunk.BuilderBranch(id)
			in.Worktree = r.worktreeOf(control, id)
		}
		if _, applyErr := r.store.Apply(id, in); applyErr != nil {
			var noLine *lifecycle.LogError
			if !errors.As(applyErr, &noLine) {
				return result, applyErr
			}
		}
	}
	return result, nil
}

func closedOutcome(s trunk.State, id string) task.Outcome {
	for _, f := range s.Closed {
		if f.ID == id {
			if lines, err := f.Closings(); err == nil && len(lines) > 0 {
				if out := task.LastTaskOutcome(lines, id); out == task.Done || out == task.Cancelled {
					return out
				}
			}
		}
	}
	return ""
}

// neededBy lists the open tasks that need the task (or one of its conditions).
func neededBy(s trunk.State, id string) []string {
	var out []string
	for _, f := range s.Folders {
		if t, _ := task.Parse(f); slices.ContainsFunc(t.Needs, func(n string) bool {
			taskID, _, _ := task.SplitID(n)
			return taskID == id
		}) {
			out = append(out, t.ID)
		}
	}
	return out
}

// AddRequest is `task add`.
type AddRequest struct {
	// Dirs are task folders outside docs/spindle/tasks/.
	Dirs []string
	// Check only validates.
	Check bool
	// Now does not wait for the next claim of an agent that works on the task.
	Now bool
	// AllowSerial allows adding 2+ non-stub tasks that cannot run in parallel
	// (parallel width = 1 due to needs dependencies or overlapping touches).
	AllowSerial bool
	// AllowOpen skips the `## Decisions` section and unresolved-marker sanity
	// checks on spec.md when open placeholders are intentional.
	AllowOpen bool
	// SkipCheckVerify skips running milestone checks on trunk (for tests that
	// use placeholder checks).
	SkipCheckVerify bool
}

// Added tells what became of an AddRequest.
type Added struct {
	// Commit has the tasks. It is empty after a check.
	Commit string
	// Collisions holds the other tasks that each one collides with.
	Collisions map[string][]task.Collision
	// Warnings holds advisory warnings emitted by plugin admission hooks.
	Warnings []string
}

// InvalidError is a task that trunk does not take.
type InvalidError struct{ Problems []task.Problem }

func (e *InvalidError) Error() string {
	var lines []string
	for _, p := range e.Problems {
		lines = append(lines, p.Error())
	}
	return strings.Join(lines, "\n")
}

// Add validates task folders against trunk and puts them there, in one commit.
// A folder replaces the files of an open task. The error is an *InvalidError, a
// *lifecycle.Refusal, or one of trunk.Commit.
func (r *Repo) Add(ctx context.Context, q AddRequest) (Added, error) {
	if err := r.forUser(ctx, lifecycle.CommandAdd); err != nil {
		return Added{}, err
	}
	drafts, err := readDrafts(q.Dirs)
	if err != nil {
		return Added{}, &DraftError{err}
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return Added{}, err
	}
	var ids []string
	for _, d := range drafts {
		ids = append(ids, d.ID)
	}
	change := trunk.Add("docs(spindle): add "+plural(ids), drafts...)
	var (
		after    *view
		warnings []string
	)
	check := func(s trunk.State) error {
		state, err := t.Preview(ctx, s, change)
		if err != nil {
			return err
		}
		after = r.newView(state)
		after.Commit = s.Commit // to join the branches with
		if err := r.checkDrafts(ctx, t, r.newView(s), after, change, ids, q.Now, q.AllowSerial, q.AllowOpen); err != nil {
			return err
		}
		admitWarnings, err := r.checkPluginAdmit(ctx, t, after, ids)
		if err != nil {
			return err
		}
		warnings = admitWarnings
		if !q.SkipCheckVerify {
			return r.verifyDraftMilestones(ctx, t, s, after, drafts)
		}
		return nil
	}

	var added Added
	if q.Check {
		// Without the server, the local copy of trunk must do.
		if err := t.Fetch(ctx); err != nil && !errors.Is(err, trunk.ErrNoAnswer) {
			return Added{}, err
		}
		v, err := r.readView(ctx, t, nil)
		if err != nil {
			return Added{}, err
		}
		if err := check(v.State); err != nil {
			return Added{}, err
		}
	} else {
		added.Commit, err = t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
			if err := check(s); err != nil {
				return trunk.Change{}, err
			}
			// The wish comes first. Without the files on trunk it does nothing.
			for _, id := range ids {
				if err := r.wish(id, after.blobs(id), q.Now); err != nil {
					return trunk.Change{}, err
				}
			}
			return change, nil
		})
		if err != nil {
			return Added{}, err
		}
	}
	added.Warnings = warnings
	added.Collisions, err = r.collisions(ctx, t, after, ids)
	return added, err
}

func (r *Repo) wish(id string, b lifecycle.Blobs, now bool) error {
	rec, err := r.store.Record(id)
	if err != nil || !now || !rec.Running() || rec.Told == b {
		return err
	}
	_, err = r.store.Apply(id, lifecycle.Wish{Blobs: b})
	return err
}

func readDrafts(dirs []string) ([]trunk.Draft, error) {
	var drafts []trunk.Draft
	for _, dir := range dirs {
		full, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(filepath.ToSlash(filepath.Dir(full))+"/", "/"+tasksDir) {
			return nil, fmt.Errorf("%s lies where git puts the tasks of trunk, and the next git pull would fail; move it to .spindle/drafts/%s", dir, filepath.Base(full))
		}
		d, err := trunk.ReadDraft(full)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(drafts, func(o trunk.Draft) bool { return o.ID == d.ID }) {
			return nil, fmt.Errorf("two of the folders are called %s; rename one", d.ID)
		}
		drafts = append(drafts, d)
	}
	if len(drafts) == 0 {
		return nil, errors.New("no task folder is named")
	}
	return drafts, nil
}

// checkDrafts refuses what must not get to trunk.
func (r *Repo) checkDrafts(ctx context.Context, tr *trunk.Trunk, before, after *view, change trunk.Change, ids []string, now, allowSerial, allowOpen bool) error {
	invalid := &InvalidError{}
	for _, id := range ids {
		invalid.Problems = append(invalid.Problems, after.graph.Problems(id)...)
		t, _ := after.graph.Task(id)
		if _, err := after.control.profile(t.Profile); err != nil && after.control.Profiles != nil {
			invalid.Problems = append(invalid.Problems, task.Problem{
				File: tasksDir + id + "/task.toml", Key: "profile", Rule: fmt.Sprintf("%q is not in %s", t.Profile, controlFile),
				Fix: "add it there, or name another one",
			})
		}
	}
	// A draft can also spoil a task that needs it.
	for _, f := range after.Folders {
		if id := f.ID(); !slices.Contains(ids, id) && len(before.graph.Problems(id)) == 0 {
			invalid.Problems = append(invalid.Problems, after.graph.Problems(id)...)
		}
	}
	if len(invalid.Problems) > 0 {
		return invalid
	}
	if err := r.checkDraftSpecs(ctx, tr, after, change, ids, allowOpen); err != nil {
		return err
	}
	if err := r.checkDraftAcceptGates(ctx, tr, after, ids); err != nil {
		return err
	}
	if err := checkSerialSplit(after, ids, allowSerial); err != nil {
		return err
	}
	if err := r.checkDraftSchedule(ctx, tr, before, after, ids); err != nil {
		return err
	}
	for _, id := range ids {
		if !before.open(id) || before.Blobs[id] == after.Blobs[id] {
			continue
		}
		rec, err := r.store.Record(id)
		if err != nil {
			return err
		}
		if err := lifecycle.Check(rec, lifecycle.Request{Command: lifecycle.CommandAdd, Now: now}, lifecycle.Situation{}); err != nil {
			return err
		}
	}
	return nil
}

// checkDraftSpecs verifies non-stub spec.md hygiene:
//  1. Unless allowOpen is set, spec.md must contain a `## Decisions` section
//     and must not contain unresolved placeholder markers (TBD, OPEN QUESTION,
//     TODO:, FIXME:, ???) outside fenced code blocks and inline code spans.
//  2. Any explicitly referenced local `docs/spindle/...` file that exists on
//     local disk must already exist on trunk or be included in the task draft,
//     so builder worktrees can read it.
func (r *Repo) checkDraftSpecs(ctx context.Context, tr *trunk.Trunk, after *view, change trunk.Change, ids []string, allowOpen bool) error {
	foldersByID := make(map[string]task.Folder, len(after.Folders))
	for _, f := range after.Folders {
		foldersByID[f.ID()] = f
	}
	inDrafts := make(map[string]bool, len(change.Put))
	for _, f := range change.Put {
		inDrafts[filepath.ToSlash(f.Path)] = true
	}
	var gitRepo *gitx.Repo
	if tr != nil {
		gitRepo = &gitx.Repo{Root: tr.Dir()}
	}
	for _, id := range ids {
		t, ok := after.graph.Task(id)
		if !ok || t.Stub {
			continue
		}
		folder, ok := foldersByID[id]
		if !ok || !folder.HasSpec {
			continue
		}
		spec := string(folder.Spec)
		if !allowOpen {
			if !markdown.HasDecisions(spec) {
				return &DraftError{Err: fmt.Errorf(
					"task %s spec.md is missing a `## Decisions` section; record settled decisions under `## Decisions`, or pass --allow-open if intentional",
					id,
				)}
			}
			if line, marker := markdown.UnresolvedMarker(spec); line > 0 {
				return &DraftError{Err: fmt.Errorf(
					"task %s spec.md:%d contains unresolved placeholder %q; resolve it before adding, or pass --allow-open if intentional",
					id, line, marker,
				)}
			}
		}
		for _, rel := range markdown.ReferencedSpindlePaths(spec) {
			if inDrafts[rel] {
				continue
			}
			if !r.existsLocallyAsFile(rel) {
				continue
			}
			if gitRepo != nil && after.Commit != "" {
				if _, err := gitRepo.Run(ctx, nil, "cat-file", "-e", after.Commit+":"+rel); err == nil {
					continue
				}
			}
			return &DraftError{Err: fmt.Errorf(
				"task %s spec.md references %s, which exists locally but is not committed on trunk; commit and push it (or move it into the task draft) so builder worktrees can read it",
				id, rel,
			)}
		}
	}
	return nil
}

func (r *Repo) existsLocallyAsFile(rel string) bool {
	native := filepath.FromSlash(rel)
	for _, root := range []string{r.MainRoot(), r.here} {
		if root == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, native)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// checkDraftAcceptGates verifies that every [[accept]].gate referenced by a
// non-stub draft exists either as a trunk gate under docs/spindle/gates/ or as
// a configured [gates] tier ("edited", "affected", "full") in .spindle.toml.
func (r *Repo) checkDraftAcceptGates(ctx context.Context, tr *trunk.Trunk, after *view, ids []string) error {
	needsGateLookup := false
	for _, id := range ids {
		tk, ok := after.graph.Task(id)
		if !ok || tk.Stub {
			continue
		}
		for _, a := range tk.Accept {
			if a.Gate != "" {
				needsGateLookup = true
				break
			}
		}
		if needsGateLookup {
			break
		}
	}
	if !needsGateLookup {
		return nil
	}
	trunkGateNames := map[string]bool{}
	for _, g := range after.gates {
		trunkGateNames[g.Name] = true
	}
	if len(trunkGateNames) == 0 && tr != nil && after.Commit != "" {
		cached, err := r.loadTrunkGates(ctx, tr, after.Commit)
		if err != nil {
			return fmt.Errorf("load gates from trunk: %w", err)
		}
		for _, g := range cached.gates {
			trunkGateNames[g.Name] = true
		}
	}
	for _, id := range ids {
		tk, ok := after.graph.Task(id)
		if !ok || tk.Stub {
			continue
		}
		for _, a := range tk.Accept {
			if a.Gate == "" {
				continue
			}
			if trunkGateNames[a.Gate] {
				continue
			}
			if _, _, ok := after.control.Gates.CommandFor(a.Gate); ok {
				continue
			}
			return &DraftError{Err: fmt.Errorf(
				"task %s accept entry references unknown gate %q (not in docs/spindle/gates/ and not configured under [gates] in %s)",
				id, a.Gate, controlFile,
			)}
		}
	}
	return nil
}

// checkSerialSplit refuses a batch of 2+ non-stub drafts whose parallel width
// is 1 (every pair is serialized by transitive needs or overlapping touches
// globs) unless allowSerial is set.
func checkSerialSplit(after *view, ids []string, allowSerial bool) error {
	if allowSerial {
		return nil
	}
	var nonStubs []task.Task
	for _, id := range ids {
		if t, ok := after.graph.Task(id); ok && !t.Stub {
			nonStubs = append(nonStubs, t)
		}
	}
	if len(nonStubs) < 2 {
		return nil
	}
	var reasons []string
	for i := 0; i < len(nonStubs); i++ {
		for j := i + 1; j < len(nonStubs); j++ {
			a, b := nonStubs[i], nonStubs[j]
			switch {
			case after.graph.TransitivelyNeeds(a.ID, b.ID):
				reasons = append(reasons, fmt.Sprintf("%s needs %s", a.ID, b.ID))
			case after.graph.TransitivelyNeeds(b.ID, a.ID):
				reasons = append(reasons, fmt.Sprintf("%s needs %s", b.ID, a.ID))
			default:
				if on := after.graph.TouchesOverlap(a.ID, b.ID, after.control.Shared); on != "" {
					reasons = append(reasons, fmt.Sprintf("%s and %s collide on touches (%s)", a.ID, b.ID, on))
				} else {
					// At least two non-stub tasks can run concurrently (parallel width >= 2).
					return nil
				}
			}
		}
	}
	return &DraftError{Err: fmt.Errorf(
		"these %d tasks cannot run in parallel (parallel width = 1): %s; fold them into one task to avoid serial cold starts and extra PR/CI runs, or pass --allow-serial if the combined change is too large for one session (~3k lines)",
		len(nonStubs), strings.Join(reasons, "; "),
	)}
}

// checkDraftSchedule enforces [schedule] anti-abuse guardrails on newly added
// or updated task drafts:
//  1. 1-per-author high-priority token cap (max_high_per_author, default 1).
//  2. Gated urgent override: optional urgent_authors allowlist, bounded hotfix
//     size (no recursive "**" sweep globs and len(touches) <= max_urgent_files),
//     and at most 1 open urgent task per author.
func (r *Repo) checkDraftSchedule(ctx context.Context, tr *trunk.Trunk, before, after *view, ids []string) error {
	needsCheck := false
	for _, id := range ids {
		if t, ok := after.graph.Task(id); ok && (t.Priority == task.PriorityHigh || t.Priority == task.PriorityUrgent) {
			needsCheck = true
			break
		}
	}
	if !needsCheck {
		return nil
	}

	var callerEmail, callerName string
	if tr != nil {
		callerEmail, callerName = tr.AuthorIdent(ctx)
	}
	callerAuthor := trunk.NormalizeAuthor(callerEmail, callerName)

	var existingMeta map[string]task.TaskMeta
	if before != nil {
		if before.taskMeta != nil {
			existingMeta = before.taskMeta
		} else if tr != nil && before.Commit != "" && len(before.Folders) > 0 {
			openIDs := make([]string, len(before.Folders))
			for i, f := range before.Folders {
				openIDs[i] = f.ID()
			}
			m, err := r.loadTaskMeta(ctx, tr, before.Commit, openIDs)
			if err != nil {
				return fmt.Errorf("load task metadata from trunk: %w", err)
			}
			existingMeta = m
		}
	}
	authorOf := func(id string) string {
		if slices.Contains(ids, id) {
			return callerAuthor
		}
		return existingMeta[id].Author
	}

	sched := after.control.Schedule

	// 1. High-priority per-author cap.
	if sched.MaxHighPerAuthor > 0 {
		addsHigh := false
		for _, id := range ids {
			if t, ok := after.graph.Task(id); ok && !t.Stub && t.Priority == task.PriorityHigh {
				addsHigh = true
				break
			}
		}
		if addsHigh {
			var matching, existing []string
			for _, f := range after.Folders {
				t, ok := after.graph.Task(f.ID())
				if !ok || t.Stub || t.Priority != task.PriorityHigh {
					continue
				}
				if authorOf(t.ID) == callerAuthor {
					matching = append(matching, t.ID)
					if !slices.Contains(ids, t.ID) {
						existing = append(existing, t.ID)
					}
				}
			}
			slices.Sort(matching)
			slices.Sort(existing)
			if len(matching) > sched.MaxHighPerAuthor {
				if len(existing) > 0 {
					return &DraftError{Err: fmt.Errorf(
						"author %q already has %d open high-priority task(s) (%s), exceeding [schedule].max_high_per_author (%d); run \"spindle task priority %s normal\" first",
						callerAuthor, len(existing), strings.Join(existing, ", "), sched.MaxHighPerAuthor, existing[0],
					)}
				}
				limitWord := fmt.Sprintf("%d tasks", sched.MaxHighPerAuthor)
				if sched.MaxHighPerAuthor == 1 {
					limitWord = "1 task"
				}
				return &DraftError{Err: fmt.Errorf(
					"adding %d high-priority tasks (%s) exceeds [schedule].max_high_per_author (%d) for author %q; mark at most %s high in this batch",
					len(matching), strings.Join(matching, ", "), sched.MaxHighPerAuthor, callerAuthor, limitWord,
				)}
			}
		}
	}

	// 2. Gated urgent hotfix override.
	for _, id := range ids {
		t, ok := after.graph.Task(id)
		if !ok || t.Priority != task.PriorityUrgent {
			continue
		}
		if len(sched.UrgentAuthors) > 0 {
			allowed := slices.ContainsFunc(sched.UrgentAuthors, func(a string) bool {
				la := strings.ToLower(strings.TrimSpace(a))
				return la != "" && (la == callerEmail || la == callerName)
			})
			if !allowed {
				return &DraftError{Err: fmt.Errorf(
					"author %q is not in [schedule].urgent_authors; use priority = \"high\" or ask a maintainer",
					callerAuthor,
				)}
			}
		}
		// Anti-sweep check always applies for urgent tasks, even if max_urgent_files == 0.
		for _, g := range t.Touches {
			if strings.Contains(g, "**") || strings.ContainsAny(g, "*?[") || strings.HasSuffix(g, "/") || glob.Prefix(g) == "" {
				return &DraftError{Err: fmt.Errorf(
					"urgent task %s touches %q: urgent tasks must name explicit bounded files (no wildcard or directory sweeps)",
					t.ID, g,
				)}
			}
		}
		if sched.MaxUrgentFiles > 0 && len(t.Touches) > sched.MaxUrgentFiles {
			return &DraftError{Err: fmt.Errorf(
				"urgent task %s touches %d path(s), exceeding [schedule].max_urgent_files (%d)",
				t.ID, len(t.Touches), sched.MaxUrgentFiles,
			)}
		}
		if t.Stub {
			continue
		}
		var urgentMatching, others []string
		for _, f := range after.Folders {
			tk, ok := after.graph.Task(f.ID())
			if !ok || tk.Stub || tk.Priority != task.PriorityUrgent {
				continue
			}
			if authorOf(tk.ID) == callerAuthor {
				urgentMatching = append(urgentMatching, tk.ID)
				if tk.ID != t.ID {
					others = append(others, tk.ID)
				}
			}
		}
		slices.Sort(urgentMatching)
		slices.Sort(others)
		if len(urgentMatching) > 1 {
			if len(others) == 0 {
				others = urgentMatching
			}
			return &DraftError{Err: fmt.Errorf(
				"author %q already has an open urgent task (%s); at most 1 open urgent task per author is allowed; run \"spindle task priority %s normal\" first",
				callerAuthor, strings.Join(others, ", "), others[0],
			)}
		}
	}
	return nil
}

// SetPriority is `spindle task priority <id> <normal|high|urgent>`. It updates
// the priority key of an open task's task.toml on trunk while enforcing
// [schedule] admission guardrails, without disrupting running or MergeReady
// work.
func (r *Repo) SetPriority(ctx context.Context, id string, prio task.Priority) (commit string, changed bool, err error) {
	if err := r.forUserNamed(ctx, os.Getenv, "spindle task priority", "only the user may change task priority"); err != nil {
		return "", false, err
	}
	switch prio {
	case task.PriorityNormal, task.PriorityHigh, task.PriorityUrgent:
	default:
		return "", false, &DraftError{Err: fmt.Errorf("invalid priority %q: must be \"normal\", \"high\", or \"urgent\"", string(prio))}
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return "", false, err
	}
	prioLabel := string(prio)
	if prioLabel == "" {
		prioLabel = "normal"
	}
	commit, err = t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		var folder task.Folder
		found := false
		for _, f := range s.Folders {
			if f.ID() == id {
				folder = f
				found = true
				break
			}
		}
		if !found {
			return trunk.Change{}, trunk.ErrNotOpen
		}
		// Short-circuit idempotently before checking caps when the task already
		// has the requested priority (including explicit priority = "normal").
		if curTask, curProbs := task.Parse(folder); len(curProbs) == 0 && curTask.Priority == prio {
			changed = false
			return trunk.Change{}, nil
		}
		updated := setTaskTOMLPriority(folder.TOML, prio)
		change := trunk.Change{
			Message: fmt.Sprintf("chore(spindle): set priority of %s to %s", id, prioLabel),
			Put: []trunk.File{{
				Path: tasksDir + id + "/task.toml",
				Data: updated,
			}},
		}
		state, err := t.Preview(ctx, s, change)
		if err != nil {
			return trunk.Change{}, err
		}
		before := r.newView(s)
		after := r.newView(state)
		after.Commit = s.Commit
		if probs := after.graph.Problems(id); len(probs) > 0 {
			return trunk.Change{}, &InvalidError{Problems: probs}
		}
		if err := r.checkDraftSchedule(ctx, t, before, after, []string{id}); err != nil {
			return trunk.Change{}, err
		}
		changed = !bytes.Equal(folder.TOML, updated)
		return change, nil
	})
	return commit, changed, err
}

type tomlScanState int

const (
	tomlScanNormal tomlScanState = iota
	tomlScanBasicMulti
	tomlScanLitMulti
)

// scanTOMLLine tracks multiline string state and bracket depth across lines
// while ignoring # comments outside strings. It returns the updated state,
// bracket depth, and byte index of any top-level # comment on this line (-1 if none).
func scanTOMLLine(line string, state tomlScanState, bracketDepth int) (tomlScanState, int, int) {
	commentStart := -1
	for i := 0; i < len(line); {
		switch state {
		case tomlScanNormal:
			c := line[i]
			switch {
			case c == '#':
				return state, bracketDepth, i
			case strings.HasPrefix(line[i:], `"""`):
				state = tomlScanBasicMulti
				i += 3
			case strings.HasPrefix(line[i:], `'''`):
				state = tomlScanLitMulti
				i += 3
			case c == '"':
				i++
				for i < len(line) {
					if line[i] == '\\' && i+1 < len(line) {
						i += 2
						continue
					}
					if line[i] == '"' {
						i++
						break
					}
					i++
				}
			case c == '\'':
				i++
				for i < len(line) {
					if line[i] == '\'' {
						i++
						break
					}
					i++
				}
			case c == '[':
				bracketDepth++
				i++
			case c == ']':
				if bracketDepth > 0 {
					bracketDepth--
				}
				i++
			default:
				i++
			}
		case tomlScanBasicMulti:
			if line[i] == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			if strings.HasPrefix(line[i:], `"""`) {
				// Consume 3..5 consecutive quotes (up to 2 trailing quotes inside content + 3 closing quotes).
				run := 0
				for i+run < len(line) && line[i+run] == '"' && run < 5 {
					run++
				}
				i += run
				state = tomlScanNormal
				continue
			}
			i++
		case tomlScanLitMulti:
			if strings.HasPrefix(line[i:], `'''`) {
				run := 0
				for i+run < len(line) && line[i+run] == '\'' && run < 5 {
					run++
				}
				i += run
				state = tomlScanNormal
				continue
			}
			i++
		}
	}
	return state, bracketDepth, commentStart
}

// setTaskTOMLPriority updates, inserts, or removes the top-level `priority`
// key in task.toml bytes while preserving UTF-8 BOM, surrounding comments,
// inline comments, multiline strings, formatting, and table sections.
func setTaskTOMLPriority(data []byte, prio task.Priority) []byte {
	bom := []byte{0xef, 0xbb, 0xbf}
	hasBOM := bytes.HasPrefix(data, bom)
	body := data
	if hasBOM {
		body = data[len(bom):]
	}
	finish := func(out []byte) []byte {
		if !hasBOM {
			return out
		}
		res := make([]byte, 0, len(bom)+len(out))
		res = append(res, bom...)
		res = append(res, out...)
		return res
	}

	nl := "\n"
	if bytes.Contains(body, []byte("\r\n")) {
		nl = "\r\n"
	}
	lines := splitLinesPreserve(string(body))
	priorityStart, priorityEnd := -1, -1
	priorityCommentIdx := -1
	lastTopKeyIdx := -1
	sectionStart := -1
	state := tomlScanNormal
	bracketDepth := 0
	inPriorityMulti := false

	for i, line := range lines {
		startState := state
		startBracket := bracketDepth
		trimmed := strings.TrimSpace(line)

		if startState == tomlScanNormal && startBracket == 0 {
			if strings.HasPrefix(trimmed, "[") {
				sectionStart = i
				break
			}
		}

		nextState, nextBracket, commentIdx := scanTOMLLine(line, startState, startBracket)

		if inPriorityMulti {
			priorityEnd = i
			if nextState == tomlScanNormal {
				inPriorityMulti = false
			}
		} else if startState == tomlScanNormal && startBracket == 0 && isTopLevelPriorityLine(trimmed) {
			priorityStart, priorityEnd = i, i
			priorityCommentIdx = commentIdx
			if nextState != tomlScanNormal {
				inPriorityMulti = true
			}
		}

		// Record lastTopKeyIdx only when a top-level value finishes (closing
		// line of a multiline string or array, or a single-line non-comment key).
		if nextState == tomlScanNormal && nextBracket == 0 {
			if startState != tomlScanNormal || startBracket > 0 || (trimmed != "" && !strings.HasPrefix(trimmed, "#")) {
				lastTopKeyIdx = i
			}
		}

		state, bracketDepth = nextState, nextBracket
	}

	if priorityStart >= 0 {
		if prio == task.PriorityNormal {
			lines = append(lines[:priorityStart], lines[priorityEnd+1:]...)
			return finish([]byte(strings.Join(lines, "")))
		}
		end := lineEndingOf(lines[priorityEnd], nl)
		inlineComment := ""
		if priorityStart == priorityEnd && priorityCommentIdx >= 0 {
			rawLine := strings.TrimRight(lines[priorityStart], "\r\n")
			wsStart := priorityCommentIdx
			for wsStart > 0 && (rawLine[wsStart-1] == ' ' || rawLine[wsStart-1] == '\t') {
				wsStart--
			}
			inlineComment = rawLine[wsStart:]
		}
		replacement := fmt.Sprintf("priority = %q%s%s", string(prio), inlineComment, end)
		lines = append(lines[:priorityStart], append([]string{replacement}, lines[priorityEnd+1:]...)...)
		return finish([]byte(strings.Join(lines, "")))
	}
	if prio == task.PriorityNormal {
		return data
	}

	newLine := fmt.Sprintf("priority = %q%s", string(prio), nl)
	insertAt := len(lines)
	if lastTopKeyIdx >= 0 {
		if !strings.HasSuffix(lines[lastTopKeyIdx], "\n") {
			lines[lastTopKeyIdx] += nl
		}
		insertAt = lastTopKeyIdx + 1
	} else if sectionStart >= 0 {
		insertAt = sectionStart
	}
	lines = append(lines[:insertAt], append([]string{newLine}, lines[insertAt:]...)...)
	return finish([]byte(strings.Join(lines, "")))
}

func splitLinesPreserve(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for len(s) > 0 {
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:idx+1])
		s = s[idx+1:]
	}
	return out
}

func lineEndingOf(line, fallback string) string {
	switch {
	case strings.HasSuffix(line, "\r\n"):
		return "\r\n"
	case strings.HasSuffix(line, "\n"):
		return "\n"
	default:
		return fallback
	}
}

func isTopLevelPriorityLine(trimmed string) bool {
	for _, prefix := range []string{"priority", `"priority"`, `'priority'`} {
		if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
			rest = strings.TrimLeft(rest, " \t")
			if strings.HasPrefix(rest, "=") {
				return true
			}
		}
	}
	return false
}

// collisions joins trunk with the branches of the tasks in progress, and asks
// the graph. It borrows the eyes of a server that never runs.
func (r *Repo) collisions(ctx context.Context, t *trunk.Trunk, v *view, ids []string) (map[string][]task.Collision, error) {
	tips, err := t.Tips(ctx)
	if err != nil {
		return nil, err
	}
	v.builders = tips.Builders
	s := &server{Repo: r, ctx: ctx, trunk: t, view: v, merges: map[string]trunk.Merge{}, faults: map[string]string{}}
	records := s.records()
	s.readMerges(records)
	live := s.live(records)
	out := map[string][]task.Collision{}
	for _, id := range ids {
		if found := v.graph.Collisions(id, live); len(found) > 0 {
			out[id] = found
		}
	}
	return out, nil
}
