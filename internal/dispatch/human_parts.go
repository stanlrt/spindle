package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/trunk"
)

// ReopenResult summarizes the effects of `spindle task reopen <id>/<name> "<reason>"`.
type ReopenResult struct {
	Commit          string
	WasClosed       bool
	NotifiedRunning []string
	QueuedRechecks  []string
}

func closedConditionOutcome(state trunk.State, taskID, condName string) task.Outcome {
	target := taskID + "/" + condName
	for _, f := range state.Closed {
		if f.ID != taskID {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			return ""
		}
		if c, ok := task.LastFor(lines, target); ok {
			return c.Outcome
		}
	}
	return ""
}

func closedTaskOutcome(state trunk.State, taskID string) task.Outcome {
	for _, f := range state.Closed {
		if f.ID != taskID {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			return ""
		}
		return task.LastTaskOutcome(lines, taskID)
	}
	return ""
}

func reopenedReason(state trunk.State, taskID string) string {
	for _, f := range state.Closed {
		if f.ID != taskID {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			return ""
		}
		lastTask, ok := task.LastFor(lines, taskID)
		if !ok || lastTask.Outcome != task.Reopened {
			return ""
		}
		var conds []string
		seen := map[string]bool{}
		for i := len(lines) - 1; i >= 0; i-- {
			l := lines[i]
			if l.ID == taskID {
				if l.Outcome != task.Reopened {
					break
				}
				continue
			}
			tid, cond, isCond := task.SplitID(l.ID)
			if isCond && tid == taskID && !seen[cond] {
				seen[cond] = true
				if l.Outcome == task.Reopened {
					conds = append(conds, l.ID)
				}
			}
		}
		slices.Sort(conds)
		if len(conds) > 0 {
			return fmt.Sprintf("Condition %s was reopened: %s", strings.Join(conds, ", "), lastTask.Title)
		}
		return "This task was reopened: " + lastTask.Title
	}
	return ""
}

// nonPartDiffStats filters out files belonging to any file-backed part of t.
// Per spec, end review skips the files of a part.
func nonPartDiffStats(t task.Task, stats []trunk.DiffStat) []trunk.DiffStat {
	if len(t.Parts()) == 0 {
		return stats
	}
	var out []trunk.DiffStat
	for _, s := range stats {
		if !t.IsPartFile(s.Path) {
			out = append(out, s)
		}
	}
	return out
}

// reviewDiffKey returns the review key covering only files outside parts. When
// t has no parts, it returns fullKey unchanged.
func reviewDiffKey(t task.Task, stats []trunk.DiffStat, fullKey string) string {
	if len(t.Parts()) == 0 {
		return fullKey
	}
	return trunk.HashDiffStats(nonPartDiffStats(t, stats))
}

// cachedPartKey returns the immutable PartKey for (tree, partName, partGlobs),
// caching results so idle passes spawn zero extra git processes.
func (r *Repo) cachedPartKey(ctx context.Context, tr *trunk.Trunk, tree, partName string, partGlobs []string) (string, error) {
	k := partKeyLookup{tree: tree, partName: partName, globs: strings.Join(partGlobs, "\x00")}
	if tree != "" && r.partKeyCache != nil {
		r.partKeyCache.mu.Lock()
		if cached, ok := r.partKeyCache.byKey[k]; ok {
			r.partKeyCache.mu.Unlock()
			return cached, nil
		}
		r.partKeyCache.mu.Unlock()
	}
	pk, err := tr.PartKey(ctx, tree, partName, partGlobs)
	if err != nil {
		return "", err
	}
	if tree != "" && r.partKeyCache != nil {
		r.partKeyCache.mu.Lock()
		if _, exists := r.partKeyCache.byKey[k]; !exists {
			if len(r.partKeyCache.order) >= maxPartKeyCacheEntries {
				evict := r.partKeyCache.order[0]
				r.partKeyCache.order = r.partKeyCache.order[1:]
				delete(r.partKeyCache.byKey, evict)
			}
			r.partKeyCache.order = append(r.partKeyCache.order, k)
		}
		r.partKeyCache.byKey[k] = pk
		r.partKeyCache.mu.Unlock()
	}
	return pk, nil
}

// partContentKey computes the content key that binds an approval of cond on
// task tk to the exact content the human inspected.
//   - For a file-backed part, it hashes the sorted (mode, oid, path) of all
//     matching files in the merged tree (candidate commit or merge(trunk, accepted)).
//   - For a whole-task human condition (no files), it hashes the non-part diff
//     (reviewDiffKey), which is invariant to sibling part landings while still
//     voiding if any non-part file changes.
func (r *Repo) partContentKey(ctx context.Context, tr *trunk.Trunk, v *view, rec lifecycle.Record, tk task.Task, cond task.Accept, preMerge *trunk.Merge) (string, error) {
	mergedTree := func() (string, error) {
		if preMerge != nil && preMerge.Tree != "" && preMerge.Err() == nil {
			return preMerge.Tree, nil
		}
		if rec.Accepted == "" {
			return "", errors.New("no claim was accepted yet")
		}
		merges, err := tr.Merges(ctx, v.Commit, []string{rec.Accepted})
		if err != nil {
			return "", err
		}
		if err := merges[0].Err(); err != nil {
			return "", err
		}
		return merges[0].Tree, nil
	}
	if len(cond.Files) > 0 {
		tree := ""
		if rec.Candidate != nil && rec.Candidate.Commit != "" && rec.Candidate.Base == v.Commit {
			tree = rec.Candidate.Commit
		} else {
			var err error
			tree, err = mergedTree()
			if err != nil {
				return "", err
			}
		}
		return r.cachedPartKey(ctx, tr, tree, cond.Human, cond.Files)
	}
	if rec.Candidate != nil && rec.Candidate.Commit != "" && rec.Candidate.Base != "" {
		rk, stats, err := r.cachedReviewKey(ctx, tr, v, rec.Candidate.Base, rec.Candidate.Commit, tk.ID)
		if err != nil {
			return "", err
		}
		return reviewDiffKey(tk, stats, rk), nil
	}
	if rec.Candidate != nil && rec.Candidate.ReviewKey != "" && len(tk.Parts()) == 0 {
		return rec.Candidate.ReviewKey, nil
	}
	tree, err := mergedTree()
	if err != nil {
		return "", err
	}
	rk, stats, err := r.cachedReviewKey(ctx, tr, v, v.Commit, tree, tk.ID)
	if err != nil {
		return "", err
	}
	return reviewDiffKey(tk, stats, rk), nil
}

// evaluateConditions computes the status ("pending", "approved", "landed") of
// every human condition on tk, whether all human conditions are satisfied, and
// the first approved unlanded file-backed part eligible to land alone.
// candNonPartKey, when non-empty, is the non-part review key (reviewDiffKey) of
// the current candidate. preMerge, when non-nil, avoids re-running git
// merge-tree for rec.Accepted.
func (r *Repo) evaluateConditions(
	ctx context.Context,
	tr *trunk.Trunk,
	v *view,
	rec lifecycle.Record,
	tk task.Task,
	changed []string,
	candNonPartKey string,
	preMerge *trunk.Merge,
) (statuses []taskstatus.ConditionStatus, allSatisfied bool, firstApprovedPart string) {
	hcs := tk.HumanConditions()
	if len(hcs) == 0 {
		return nil, true, ""
	}
	allSatisfied = true
	for _, hc := range hcs {
		st := taskstatus.ConditionStatus{
			Name:  hc.Human,
			Rule:  hc.Rule,
			Part:  len(hc.Files) > 0,
			Files: slices.Clone(hc.Files),
		}
		trunkOut := closedConditionOutcome(v.State, tk.ID, hc.Human)
		if len(hc.Files) > 0 {
			branchTouched := slices.ContainsFunc(changed, func(p string) bool {
				return slices.ContainsFunc(hc.Files, func(g string) bool { return task.Matches(g, p) })
			})
			if trunkOut == task.Approved && !branchTouched {
				st.Status = "landed"
			} else {
				ap, ok := rec.ConditionApprovals[hc.Human]
				if !ok || ap.ReviewKey == "" {
					st.Status = "pending"
					allSatisfied = false
				} else if pk, err := r.partContentKey(ctx, tr, v, rec, tk, hc, preMerge); err == nil && ap.ReviewKey == pk {
					st.Status = "approved"
					if firstApprovedPart == "" {
						firstApprovedPart = hc.Human
					}
				} else {
					st.Status = "pending"
					allSatisfied = false
				}
			}
		} else {
			if trunkOut == task.Approved && closedTaskOutcome(v.State, tk.ID) == task.Reopened {
				st.Status = "landed"
			} else {
				ap, ok := rec.ConditionApprovals[hc.Human]
				valid := false
				if ok && ap.ReviewKey != "" {
					expectedKey := candNonPartKey
					if expectedKey == "" {
						if k, err := r.partContentKey(ctx, tr, v, rec, tk, hc, preMerge); err == nil {
							expectedKey = k
						}
					}
					valid = expectedKey != "" && ap.ReviewKey == expectedKey
				}
				if valid {
					for _, corr := range rec.Corrections {
						if corr.At.After(ap.At) {
							valid = false
							break
						}
					}
				}
				if valid {
					st.Status = "approved"
				} else {
					st.Status = "pending"
					allSatisfied = false
				}
			}
		}
		statuses = append(statuses, st)
	}
	return statuses, allSatisfied, firstApprovedPart
}

// landPart lands a single approved file-backed part onto trunk, merges trunk
// back into the builder branch so later changes to that part do not conflict,
// and emits EventPartOnMain.
func (j *job) landPart(ctx context.Context, partName string) []lifecycle.Change {
	if j.backend == nil {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventPublishFail,
			Run:   j.effect.Run,
			Text:  "no landing backend is configured",
		}}
	}
	id := j.record.Task
	limited, cancel := j.within(ctx, j.Limits.ServerRun)
	defer cancel()

	// Always read latest trunk before building or checking a part landing.
	if err := j.outside("fetch trunk for part", func() error { return j.trunk.Fetch(limited) }); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{
			Event:    lifecycle.EventPublishFail,
			Run:      j.effect.Run,
			Text:     err.Error(),
			NoAnswer: noAnswer(limited, err),
		}}
	}
	v, err := j.readView(limited, j.trunk, j.view)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{
			Event:    lifecycle.EventPublishFail,
			Run:      j.effect.Run,
			Text:     err.Error(),
			NoAnswer: noAnswer(limited, err),
		}}
	}
	t, open := v.graph.Task(id)
	if !open {
		if v.closed[id] != "" {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}}
	}
	part, ok := t.HumanCondition(partName)
	if !ok || len(part.Files) == 0 {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventPublishFail,
			Run:   j.effect.Run,
			Text:  fmt.Sprintf("%s has no part %q", id, partName),
		}}
	}
	if j.record.Accepted == "" {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventMainMoved,
			Run:   j.effect.Run,
		}}
	}

	// Crash-recovery check: if an earlier attempt already pushed this exact
	// part onto trunk (closing line is approved AND trunk's part files match
	// the branch's part files), merge trunk into the builder branch and fire
	// part_on_main without pushing again.
	if closedConditionOutcome(v.State, id, partName) == task.Approved {
		trunkKey, tkErr := j.cachedPartKey(limited, j.trunk, v.Commit, part.Human, part.Files)
		branchKey, bkErr := j.partContentKey(limited, j.trunk, v, j.record, t, part, nil)
		if tkErr == nil && bkErr == nil && trunkKey == branchKey {
			newHead, mergeNote := j.finishPartMerge(limited, partName, "")
			return []lifecycle.Change{lifecycle.Input{
				Event:     lifecycle.EventPartOnMain,
				Run:       j.effect.Run,
				Condition: partName,
				Commit:    newHead,
				Text:      mergeNote,
			}}
		}
	}

	// Ensure trunk has not moved ahead of the checked candidate base for
	// backends that require an exact base match.
	if j.record.Candidate != nil && j.record.Candidate.Base != "" && j.record.Candidate.Base != v.Commit {
		if !j.backend.Current(land.Proof{Task: id, Base: j.record.Candidate.Base, Commit: j.record.Candidate.Commit, Attempt: j.record.Attempt}, v.Commit) {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
	}

	body := ""
	if kept, kerr := j.keptClaim(j.record); kerr == nil {
		rep, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
		body = land.Describe(t, j.record.Accepted, rep)
	}
	msg := fmt.Sprintf("%s (part %s)\n\n%s", t.Title, partName, body)
	partCommit, err := j.trunk.PartCandidate(limited, v.State, trunk.Claim{
		ID:      id,
		Commit:  j.record.Accepted,
		Date:    j.Now(),
		Message: msg,
	}, part)
	if err != nil {
		var conflict *trunk.ConflictError
		if errors.As(err, &conflict) {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventPublishFail,
			Run:   j.effect.Run,
			Text:  fmt.Sprintf("build part %s/%s: %v", id, partName, err),
		}}
	}
	cand := land.Candidate{
		ID:     id + "/" + partName,
		Commit: partCommit,
		Title:  fmt.Sprintf("%s (part %s)", t.Title, partName),
		Body:   body,
	}

	err = j.outside("submit part to backend", func() error {
		if _, isBatch := j.backend.(*land.BatchBackend); isBatch && !j.customBatchVerify {
			return (land.Direct{Trunk: j.trunk}).Submit(limited, cand)
		}
		return j.backend.Submit(limited, cand)
	})
	if err == nil {
		if ferr := j.trunk.Fetch(limited); ferr != nil {
			j.Log(fmt.Sprintf("task %s: fetch trunk after landing part %s: %v", id, partName, ferr))
			return []lifecycle.Change{lifecycle.Input{
				Event:     lifecycle.EventPartOnMain,
				Run:       j.effect.Run,
				Condition: partName,
				Text:      partMergeFailureNote(j.trunk, partName, ferr),
			}}
		}
		newHead, mergeNote := j.finishPartMerge(limited, partName, v.Commit)
		return []lifecycle.Change{lifecycle.Input{
			Event:     lifecycle.EventPartOnMain,
			Run:       j.effect.Run,
			Condition: partName,
			Commit:    newHead,
			Text:      mergeNote,
		}}
	}
	if ctx.Err() != nil {
		return nil
	}
	checkCtx, checkCancel := j.within(ctx, j.Limits.Look)
	outAfter, _, lerr := j.backend.Lookup(checkCtx, cand)
	checkCancel()
	if lerr == nil {
		if outAfter == land.OutcomeLanded {
			mergeCtx, mergeCancel := j.within(ctx, j.Limits.Look)
			defer mergeCancel()
			if ferr := j.trunk.Fetch(mergeCtx); ferr != nil {
				j.Log(fmt.Sprintf("task %s: fetch trunk after recovered part %s: %v", id, partName, ferr))
				return []lifecycle.Change{lifecycle.Input{
					Event:     lifecycle.EventPartOnMain,
					Run:       j.effect.Run,
					Condition: partName,
					Text:      partMergeFailureNote(j.trunk, partName, ferr),
				}}
			}
			newHead, mergeNote := j.finishPartMerge(mergeCtx, partName, v.Commit)
			return []lifecycle.Change{lifecycle.Input{
				Event:     lifecycle.EventPartOnMain,
				Run:       j.effect.Run,
				Condition: partName,
				Commit:    newHead,
				Text:      mergeNote,
			}}
		}
		if outAfter == land.OutcomeMoved {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
	}
	if errors.Is(err, trunk.ErrMoved) {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
	}
	return []lifecycle.Change{lifecycle.Input{
		Event:    lifecycle.EventPublishFail,
		Run:      j.effect.Run,
		Text:     fmt.Sprintf("land part %s/%s: %v", id, partName, err),
		NoAnswer: noAnswer(limited, err),
	}}
}

func partMergeFailureNote(tr *trunk.Trunk, partName string, err error) string {
	return fmt.Sprintf("Trunk has moved after landing part %s, and automatic merge into your branch failed (%v). Run `git fetch && git merge %s`, resolve any conflicts, commit, and claim again.",
		partName, err, trunkName(tr))
}

// finishPartMerge merges trunk into the builder branch after a part lands,
// copies the kept builder report to the new merge commit, and returns the new
// branch head (or an error note for the builder if the merge could not be
// performed cleanly). When prevTrunk is non-empty, it verifies that trunk
// actually advanced past prevTrunk before merging.
func (j *job) finishPartMerge(ctx context.Context, partName, prevTrunk string) (newHead, mergeNote string) {
	if prevTrunk != "" {
		tips, err := j.trunk.Tips(ctx)
		if err != nil {
			j.Log(fmt.Sprintf("task %s: read trunk tip after landing part %s: %v", j.record.Task, partName, err))
			return "", partMergeFailureNote(j.trunk, partName, err)
		}
		if tips.Trunk == prevTrunk {
			err := errors.New("local trunk ref did not advance after fetch")
			j.Log(fmt.Sprintf("task %s: merge trunk after landing part %s: %v", j.record.Task, partName, err))
			return "", partMergeFailureNote(j.trunk, partName, err)
		}
	}
	newHead, err := j.mergeTrunkIntoBuilder(ctx, j.trunk, j.record, partName)
	if err != nil {
		j.Log(fmt.Sprintf("task %s: merge trunk after landing part %s: %v", j.record.Task, partName, err))
		return "", partMergeFailureNote(j.trunk, partName, err)
	}
	if newHead != "" && newHead != j.record.Accepted {
		if kept, kerr := j.keptClaim(j.record); kerr == nil {
			kept.Commit = newHead
			_ = j.keepClaim(j.record, kept)
		}
	}
	return newHead, ""
}

// mergeTrunkIntoBuilder merges trunk into the task's builder branch (updating
// the worktree if clean and checked out on that branch) so later changes to the
// landed part do not conflict with trunk. It refuses to run update-ref directly
// if the builder branch is checked out in any worktree (dirty or otherwise).
func (r *Repo) mergeTrunkIntoBuilder(ctx context.Context, tr *trunk.Trunk, rec lifecycle.Record, partName string) (string, error) {
	tips, err := tr.Tips(ctx)
	if err != nil {
		return "", err
	}
	branch := trunk.BuilderBranch(rec.Task)
	builderTip := tips.Builders[rec.Task]
	if builderTip == "" {
		return "", nil
	}
	if ok, err := isAncestor(ctx, r.git(), tips.Trunk, builderTip); err == nil && ok {
		return builderTip, nil
	}
	msg := fmt.Sprintf("chore(spindle): merge trunk after landing part %s", partName)
	if rec.Worktree != "" && exists(rec.Worktree) {
		st, serr := status(ctx, rec.Worktree)
		if serr != nil {
			return "", fmt.Errorf("check builder worktree status: %w", serr)
		}
		if st.branch == branch {
			if len(st.changed) > 0 {
				return "", fmt.Errorf("builder worktree %s has uncommitted changes (%s); refusing to merge", rec.Worktree, strings.Join(st.changed, ", "))
			}
			wtGit := &gitx.Repo{Root: rec.Worktree}
			_, merr := wtGit.Git(ctx, "-c", "user.name=spindle", "-c", "user.email=spindle@local", "merge", "--no-edit", "-m", msg, trunkName(tr))
			if merr == nil {
				return wtGit.Git(ctx, "rev-parse", "HEAD")
			}
			_, _ = wtGit.Git(ctx, "merge", "--abort")
			return "", merr
		}
	}
	// Never update-ref a branch that is checked out in any worktree, or git's
	// worktree index and working tree would diverge from HEAD.
	trees, err := listWorktrees(ctx, r.git())
	if err != nil {
		return "", fmt.Errorf("list worktrees before updating %s: %w", branch, err)
	}
	for _, wt := range trees {
		if wt.branch == branch {
			return "", fmt.Errorf("branch %s is checked out in worktree %s; refusing to update-ref directly", branch, wt.dir)
		}
	}
	// Fallback when no worktree has the builder branch checked out: merge in
	// git object DB and advance the branch ref atomically.
	merges, err := tr.Merges(ctx, tips.Trunk, []string{builderTip})
	if err != nil {
		return "", err
	}
	if err := merges[0].Err(); err != nil {
		return "", err
	}
	mergeCommit, err := r.git().Git(ctx, "-c", "user.name=spindle", "-c", "user.email=spindle@local",
		"commit-tree", merges[0].Tree, "-p", builderTip, "-p", tips.Trunk, "-m", msg)
	if err != nil {
		return "", err
	}
	if _, err := r.git().Git(ctx, "update-ref", "refs/heads/"+branch, mergeCommit, builderTip); err != nil {
		return "", err
	}
	return mergeCommit, nil
}

// Reopen is `spindle task reopen <id>/<name> "<reason>"`:
//   - Commits reopened closing lines for <id>/<name> and <id> (restoring the
//     task folder on trunk if the task was closed as done).
//   - On an open running task, sends a reply with the reason and withdraws the
//     approval/landed marker for <name>.
//   - Notifies running dependents with a correction message (making their
//     review stale).
//   - Queues upkeep recheck tasks for closed dependents that needed <id>/<name>.
func (r *Repo) Reopen(ctx context.Context, id, condName, reason string) (ReopenResult, error) {
	if err := r.forUser(ctx, lifecycle.CommandReopen); err != nil {
		return ReopenResult{}, err
	}
	cleanReason := strings.Join(strings.Fields(reason), " ")
	if strings.TrimSpace(id) == "" || strings.TrimSpace(condName) == "" || strings.Contains(condName, "/") {
		return ReopenResult{}, &lifecycle.Refusal{
			Task: id, State: lifecycle.Planned,
			Why:   "reopen requires <id>/<name> and a non-empty reason",
			Valid: []string{"spindle status"},
		}
	}
	if cleanReason == "" {
		return ReopenResult{}, &lifecycle.Refusal{
			Task: id, State: lifecycle.Planned,
			Why:   "the reason is missing",
			Valid: []string{"spindle status " + id},
		}
	}
	rec, err := r.store.Record(id)
	if errors.As(err, new(*lifecycle.UnreadableError)) {
		rec, err = lifecycle.Record{Task: id, State: lifecycle.Planned}, nil
	}
	if err != nil {
		return ReopenResult{}, err
	}
	if rec.State == lifecycle.Merging {
		return ReopenResult{}, lifecycle.Check(rec, lifecycle.Request{
			Command: lifecycle.CommandReopen, Condition: condName, Text: cleanReason,
		}, lifecycle.Situation{})
	}

	t, err := r.openTrunk(ctx)
	if err != nil {
		return ReopenResult{}, err
	}

	var (
		wasClosed  bool
		trunkState trunk.State
	)
	commit, err := t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		trunkState = s
		isOpen := slices.ContainsFunc(s.Folders, func(f task.Folder) bool { return f.ID() == id })
		if isOpen {
			// Verify the condition was actually approved (either on trunk or in
			// the local store) before reopening it.
			trunkApproved := closedConditionOutcome(s, id, condName) == task.Approved
			_, localApproved := rec.ConditionApprovals[condName]
			if !trunkApproved && !localApproved && !slices.Contains(rec.LandedParts, condName) {
				return trunk.Change{}, &lifecycle.Refusal{
					Task: id, State: rec.State,
					Why:   fmt.Sprintf("%s/%s is not approved", id, condName),
					Valid: lifecycle.ValidCommands(rec, lifecycle.User, lifecycle.Situation{}),
				}
			}
		}
		ch, closed, rerr := t.Reopen(ctx, s, id, condName, cleanReason, r.Now())
		if rerr != nil {
			if errors.Is(rerr, trunk.ErrNotOpen) {
				return trunk.Change{}, rerr
			}
			refState := rec.State
			taskOut := closedTaskOutcome(s, id)
			if closed || taskOut == task.Done {
				refState = lifecycle.Done
			} else if taskOut == task.Cancelled {
				refState = lifecycle.Cancelled
			}
			refRec := rec
			refRec.State = refState
			return trunk.Change{}, &lifecycle.Refusal{
				Task:  id,
				State: refState,
				Why:   rerr.Error(),
				Valid: lifecycle.ValidCommands(refRec, lifecycle.User, lifecycle.Situation{HasApproved: refState == lifecycle.Done}),
			}
		}
		wasClosed = closed
		return ch, nil
	})
	if err != nil {
		return ReopenResult{}, err
	}

	res := ReopenResult{Commit: commit, WasClosed: wasClosed}

	// On an open running task, reopen acts as a reply with the reason and
	// withdraws the condition approval/landed marker.
	if !wasClosed && rec.Running() {
		replyText := fmt.Sprintf("Condition %s/%s was reopened: %s", id, condName, cleanReason)
		if _, aerr := r.store.Apply(id, lifecycle.Reply{
			Text:              replyText,
			WithdrawCondition: condName,
		}); aerr != nil {
			var ref *lifecycle.Refusal
			if !errors.As(aerr, &ref) {
				r.Log(fmt.Sprintf("reopen %s/%s reply: %v", id, condName, aerr))
			}
		}
	}

	// Re-read trunk after our commit so dependents see the latest open/closed sets.
	afterState, aerr := t.Read(ctx, commit)
	if aerr != nil {
		afterState = trunkState
	}
	condRef := id + "/" + condName

	// Notify running dependents (queuing a correction message and staling their review).
	var queueErr error
	openIDs := map[string]bool{}
	for _, f := range afterState.Folders {
		openIDs[f.ID()] = true
		depTask, _ := task.Parse(f)
		if !slices.Contains(depTask.Needs, condRef) {
			continue
		}
		depRec, derr := r.store.Record(depTask.ID)
		if derr != nil || !depRec.Running() {
			continue
		}
		if depRec.State == lifecycle.Merging && depRec.LandingPart == "" {
			if qerr := r.recordUpkeepTrigger(upkeepTrigger{
				Kind:    UpkeepRecheck,
				Gate:    depTask.ID + "@" + condRef,
				Commit:  commit,
				Detail:  fmt.Sprintf("Human condition %s was reopened (%s) while dependent task %s was merging; recheck %s once %s is approved again.", condRef, cleanReason, depTask.ID, depTask.ID, condRef),
				Touches: slices.Clone(depTask.Touches),
			}); qerr != nil {
				queueErr = errors.Join(queueErr, fmt.Errorf("queue upkeep recheck for %s: %w", depTask.ID, qerr))
			} else {
				res.QueuedRechecks = append(res.QueuedRechecks, depTask.ID)
			}
			continue
		}
		depMsg := fmt.Sprintf("Dependency %s was reopened: %s", condRef, cleanReason)
		if _, serr := r.store.Apply(depTask.ID, lifecycle.Reply{Text: depMsg}); serr == nil {
			res.NotifiedRunning = append(res.NotifiedRunning, depTask.ID)
		} else {
			if qerr := r.recordUpkeepTrigger(upkeepTrigger{
				Kind:    UpkeepRecheck,
				Gate:    depTask.ID + "@" + condRef,
				Commit:  commit,
				Detail:  fmt.Sprintf("Human condition %s was reopened (%s) while dependent task %s could not accept a reply (%v); recheck %s once %s is approved again.", condRef, cleanReason, depTask.ID, serr, depTask.ID, condRef),
				Touches: slices.Clone(depTask.Touches),
			}); qerr != nil {
				queueErr = errors.Join(queueErr, fmt.Errorf("queue upkeep recheck for %s: %w", depTask.ID, qerr))
			} else {
				res.QueuedRechecks = append(res.QueuedRechecks, depTask.ID)
			}
		}
	}

	// Find closed done dependents that needed <id>/<condName> and queue upkeep
	// recheck tasks for them.
	closedDeps := r.findClosedDependents(ctx, t, afterState, openIDs, condRef)
	for _, dep := range closedDeps {
		if qerr := r.recordUpkeepTrigger(upkeepTrigger{
			Kind:    UpkeepRecheck,
			Gate:    dep.ID + "@" + condRef,
			Commit:  commit,
			Detail:  fmt.Sprintf("Human condition %s was reopened (%s); recheck closed task %s once %s is approved again.", condRef, cleanReason, dep.ID, condRef),
			Touches: slices.Clone(dep.Touches),
		}); qerr != nil {
			queueErr = errors.Join(queueErr, fmt.Errorf("queue upkeep recheck for %s: %w", dep.ID, qerr))
		} else {
			res.QueuedRechecks = append(res.QueuedRechecks, dep.ID)
		}
	}
	slices.Sort(res.NotifiedRunning)
	slices.Sort(res.QueuedRechecks)
	if queueErr != nil {
		return res, queueErr
	}
	return res, nil
}

func (r *Repo) findClosedDependents(ctx context.Context, t *trunk.Trunk, state trunk.State, openIDs map[string]bool, condRef string) []task.Task {
	type cand struct {
		id   string
		blob string
	}
	var cands []cand
	var oids []string
	for _, f := range state.Closed {
		if openIDs[f.ID] {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			continue
		}
		lastTask, ok := task.LastFor(lines, f.ID)
		if !ok || lastTask.Outcome != task.Done || lastTask.TaskBlob == "" || lastTask.TaskBlob == task.NoBlob {
			continue
		}
		cands = append(cands, cand{id: f.ID, blob: lastTask.TaskBlob})
		oids = append(oids, lastTask.TaskBlob)
	}
	if len(oids) == 0 {
		return nil
	}
	blobs, err := t.CatBlobs(ctx, oids)
	if err != nil {
		return nil
	}
	var deps []task.Task
	for i, c := range cands {
		tk, _ := task.Parse(task.Folder{Dir: tasksDir + c.id, TOML: blobs[i]})
		if slices.Contains(tk.Needs, condRef) {
			deps = append(deps, tk)
		}
	}
	return deps
}

// approvedPartFiles returns the sorted files on trunk belonging to the part
// named in need ("<taskID>/<partName>"), reading the part definition from
// trunk's open task folder or from the closed task's TaskBlob.
func (r *Repo) approvedPartFiles(ctx context.Context, t *trunk.Trunk, v *view, taskID, partName string) []string {
	var tk task.Task
	if openTask, ok := v.graph.Task(taskID); ok {
		tk = openTask
	} else {
		for _, f := range v.Closed {
			if f.ID != taskID {
				continue
			}
			lines, err := f.Closings()
			if err != nil {
				break
			}
			if c, ok := task.LastFor(lines, taskID+"/"+partName); ok && c.TaskBlob != "" && c.TaskBlob != task.NoBlob {
				if data, berr := t.CatBlobs(ctx, []string{c.TaskBlob}); berr == nil && len(data) == 1 {
					tk, _ = task.Parse(task.Folder{Dir: tasksDir + taskID, TOML: data[0]})
				}
			}
			break
		}
	}
	part, ok := tk.HumanCondition(partName)
	if !ok || len(part.Files) == 0 {
		return nil
	}
	files, err := t.MatchedFiles(ctx, v.Commit, part.Files)
	if err != nil {
		return nil
	}
	return files
}
