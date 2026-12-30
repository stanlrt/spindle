package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// publish builds the candidate from the accepted claim and shows it to people.
func (j *job) publish(ctx context.Context) []lifecycle.Change {
	limited, cancel := j.within(ctx, j.Limits.ServerRun)
	defer cancel()
	c, err := j.tryPublish(limited)
	var conflict *trunk.ConflictError
	switch {
	case err == nil:
	case errors.Is(err, errNoReport):
		return nil
	case errors.As(err, &conflict):
		text := "Trunk has moved, and your work conflicts with it. " + mergeCommand(j.trunk, trunk.Merge{ConflictFiles: conflict.Files})
		c = lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, Text: text}
	default:
		c = j.publishFailed(limited, err)
	}
	return []lifecycle.Change{c}
}

func (j *job) publishFailed(ctx context.Context, err error) lifecycle.Change {
	return lifecycle.Input{Event: lifecycle.EventPublishFail, Run: j.effect.Run, Text: err.Error(), NoAnswer: noAnswer(ctx, err)}
}

// noAnswer reports whether a later try may succeed without a person.
func noAnswer(ctx context.Context, err error) bool {
	taken := (*trunk.TakenError)(nil)
	return late(ctx) || errors.Is(err, trunk.ErrNoAnswer) && !errors.As(err, &taken)
}

func (j *job) tryPublish(ctx context.Context) (lifecycle.Change, error) {
	if j.publisher == nil {
		return nil, errNoReport
	}
	id := j.record.Task
	// After a merge, the call would publish the work again.
	if err := j.outside("fetch trunk", func() error { return j.trunk.Fetch(ctx) }); err != nil {
		return nil, err
	}
	v, err := j.readView(ctx, j.trunk, j.view)
	if err != nil {
		return nil, err
	}
	t, open := v.graph.Task(id)
	if !open {
		if v.closed[id] != "" {
			return nil, errNoReport // closed on trunk; the next pass follows it
		}
		return lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}, nil
	}
	kept, err := j.keptClaim(j.record)
	if err != nil {
		return nil, err
	}
	// Its problems were asked for before the claim was accepted.
	report, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
	body := land.Describe(t, j.record.Accepted, report)
	if j.record.Review != nil && j.record.Review.SameVendorNote {
		body += "\n\n## Review note\n\nReviewed by a fresh session of the same vendor because only one vendor is configured (`review.cross_vendor = \"prefer\"`).\n"
	}
	if j.record.Candidate != nil && len(j.record.Candidate.GateDualNotes) > 0 {
		body += "\n\n## Changed gate results\n\n"
		for _, note := range j.record.Candidate.GateDualNotes {
			body += "- " + note + "\n"
		}
	}
	if j.record.Candidate == nil {
		commit, err := j.trunk.Candidate(ctx, v.State, trunk.Claim{
			ID: id, Commit: j.record.Accepted, Date: j.Now(), Message: t.Title + "\n\n" + body,
		})
		if err != nil {
			return nil, err
		}
		res, ok := j.apply(lifecycle.Built{Run: j.effect.Run, Commit: commit, Base: v.Commit})
		if !ok {
			return nil, errNoReport
		}
		j.record = res.Record
	} else if j.record.Candidate.Base != v.Commit {
		// Trunk moved since this candidate was built; check for conflicts
		// before pushing a broken candidate on retry.
		merges, err := j.trunk.Merges(ctx, v.Commit, []string{j.record.Candidate.Commit})
		if err != nil {
			return nil, err
		}
		if merges[0].Conflict {
			return nil, &trunk.ConflictError{Files: merges[0].ConflictFiles}
		}
		if err := merges[0].Err(); err != nil {
			return nil, err
		}
	}
	var ref string
	err = j.outside("publish the candidate", func() (err error) {
		ref, err = j.publisher.Publish(ctx, land.Candidate{ID: id, Commit: j.record.Candidate.Commit, Title: t.Title, Body: body})
		return err
	})
	return lifecycle.Published{Run: j.effect.Run, Ref: ref}, err
}

func rules(t task.Task) []string {
	var out []string
	for _, a := range t.Accept {
		out = append(out, a.Rule)
	}
	return out
}

// takeBack makes sure that nobody can merge the candidate any more.
func (j *job) takeBack(ctx context.Context) error {
	if j.publisher == nil {
		return nil
	}
	return j.outside("withdraw the candidate", func() error { return j.publisher.Withdraw(ctx, j.record.Task) })
}

func (j *job) withdraw(ctx context.Context) []lifecycle.Change {
	limited, cancel := j.within(ctx, j.Limits.ServerRun)
	defer cancel()
	run := j.effect.Run
	if err := j.takeBack(limited); err != nil {
		if errors.Is(err, land.ErrMerged) {
			// A person merged the pull request before it could be closed. Fetch
			// trunk so the next pass sees the task closed as done.
			_ = j.outside("fetch trunk", func() error { return j.trunk.Fetch(limited) })
			return nil
		}
		// Only one of the two counts: the second one while the next candidate
		// waits for this withdrawal.
		return []lifecycle.Change{lifecycle.TryAgain{Kind: lifecycle.Withdraw, Run: run, Reason: err.Error()}, j.publishFailed(limited, err)}
	}
	return []lifecycle.Change{lifecycle.Finished{Kind: lifecycle.Withdraw, Run: run}}
}

// stripMerged removes land.ErrMerged (and wrappers around it) from a possibly
// joined error so cleanUp does not treat an already-merged pull request as a
// leftover to keep.
func stripMerged(err error) error {
	if err == nil || errors.Is(err, land.ErrMerged) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			var rest []error
			for _, e := range joined.Unwrap() {
				if kept := stripMerged(e); kept != nil {
					rest = append(rest, kept)
				}
			}
			return errors.Join(rest...)
		}
		return nil
	}
	return err
}

// cleanUp removes what a closed task leaves behind. What somebody may still
// need stays, and the report names it.
func (j *job) cleanUp(ctx context.Context) []lifecycle.Change {
	again := func(err error) []lifecycle.Change {
		return []lifecycle.Change{lifecycle.TryAgain{Kind: lifecycle.Cleanup, Run: j.effect.Run, Reason: err.Error()}}
	}
	var kept []string
	keep := func(format string, args ...any) { kept = append(kept, fmt.Sprintf(format, args...)) }

	limited, cancel := j.within(ctx, j.Limits.ServerRun)
	defer cancel()
	if err := j.takeBack(limited); err != nil {
		if errors.Is(err, land.ErrMerged) {
			err = stripMerged(err)
		}
		if err != nil {
			if noAnswer(limited, err) {
				return again(err)
			}
			if j.effect.Ref != "" {
				keep("the candidate %s: %v", j.effect.Ref, err)
			} else {
				keep("the candidate: %v", err)
			}
		}
	}
	// Sweep any orphaned detached reviewer worktrees and sessions for this task.
	j.sweepReviewWorktrees(ctx, j.record.Task)
	dir := j.worktreeFor(ctx)
	err := j.endSessions(ctx, dir)
	var busy busyError
	var refused refusedError
	switch {
	case errors.As(err, &busy):
		if dir != "" {
			keep("the worktree %s: %s", dir, busy.why)
		} else {
			keep("%s", busy.why)
		}
	case errors.As(err, &refused):
		if dir != "" {
			keep("the worktree %s: %s", dir, refused.why)
		} else {
			keep("%s", refused.why)
		}
	case err != nil:
		return again(err)
	default:
		why, err := j.removeWork(ctx, dir)
		if err != nil {
			return again(err)
		}
		if why != "" {
			keep("%s", why)
		}
	}
	return []lifecycle.Change{lifecycle.CleanedUp{Run: j.effect.Run, Kept: strings.Join(kept, "; ")}}
}

// removingSuffix marks a verified worktree that was atomically renamed aside
// before its files are deleted, so an interruption mid-delete is never mistaken
// for uncommitted agent work.
const removingSuffix = ".removing"

// removeWork removes the worktree and the builder branch, or says why it must
// not.
func (j *job) removeWork(ctx context.Context, dir string) (kept string, err error) {
	id, git := j.record.Task, j.git()
	if err := endChild(ctx, j.childLock(id)); err != nil {
		return "", err
	}
	if err := j.endWorktreeChildren(ctx, dir); err != nil {
		var busy busyError
		var refused refusedError
		switch {
		case errors.As(err, &busy):
			if dir != "" {
				return fmt.Sprintf("the worktree %s: %s", dir, busy.why), nil
			}
			return busy.why, nil
		case errors.As(err, &refused):
			if dir != "" {
				return fmt.Sprintf("the worktree %s: %s", dir, refused.why), nil
			}
			return refused.why, nil
		default:
			return "", err
		}
	}
	branch := trunk.BuilderBranch(id)
	trees, err := listWorktrees(ctx, git)
	if err != nil {
		return "", err
	}
	tip, err := git.Git(ctx, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	t, there := findTree(trees, dir)
	there = there && dir != ""
	commits := distinct(tip)
	if there && !t.initializing && exists(dir) {
		s, err := status(ctx, dir)
		if err != nil {
			return "", err
		}
		if len(s.changed) > 0 {
			return fmt.Sprintf("the worktree %s has changes that no commit holds, such as %s", dir, s.changed[0]), nil
		}
		commits = distinct(tip, s.head) // HEAD may be on no branch
	}
	for _, o := range trees {
		if o.branch == branch && !samePath(o.dir, dir) {
			return fmt.Sprintf("the branch %s, which is checked out in %s", branch, o.dir), nil
		}
	}
	landed, err := j.landed(ctx)
	if err != nil {
		return "", err
	}
	for _, commit := range commits {
		if ok, err := j.isIn(ctx, commit, landed); err != nil {
			return "", err
		} else if !ok {
			if dir != "" && there {
				return fmt.Sprintf("the branch %s and its worktree %s: they have commits that are not on trunk, up to %.12s", branch, dir, commit), nil
			}
			return fmt.Sprintf("the branch %s: it has commits that are not on trunk, up to %.12s", branch, commit), nil
		}
	}
	if there {
		err := j.outside("remove the worktree", func() error {
			return removeWorktreeAtomic(ctx, git, dir, t.initializing)
		})
		if err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			return fmt.Sprintf("the worktree %s: %v", dir, err), nil
		}
		_ = os.Remove(filepath.Dir(dir)) // only when it is empty
	} else if dir != "" && exists(dir+removingSuffix) {
		// Finish deleting a trash folder left by an earlier interrupted removal.
		if err := removeTree(ctx, dir+removingSuffix); err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			return fmt.Sprintf("the worktree %s: %v", dir, err), nil
		}
		_ = os.Remove(filepath.Dir(dir))
	}
	if tip != "" {
		// Git compares the commit, so a new one is never lost.
		err := j.outside("remove the branch", func() error {
			_, err := git.Git(ctx, "update-ref", "-d", "refs/heads/"+branch, tip)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	return "", nil
}

// removeWorktreeAtomic moves dir aside in one atomic rename before pruning its
// git entry and deleting its files, so a stop or crash mid-removal never leaves
// a half-deleted worktree that looks dirty on restart.
func removeWorktreeAtomic(ctx context.Context, git *gitx.Repo, dir string, initializing bool) error {
	trash := dir + removingSuffix
	if exists(dir) {
		if exists(trash) {
			if err := removeTree(ctx, trash); err != nil {
				return err
			}
		}
		if err := os.Rename(dir, trash); err != nil {
			return err
		}
	}
	args := []string{"worktree", "remove", "--force", dir}
	if initializing {
		args = slices.Insert(args, 2, "--force")
	}
	if _, err := git.Git(ctx, args...); err != nil {
		return err
	}
	if exists(trash) {
		return removeTree(ctx, trash)
	}
	return nil
}

// removeTree deletes root and its contents while honouring ctx cancellation so
// Serve stops promptly during large worktree deletions without leaving
// orphaned subprocesses.
func removeTree(ctx context.Context, root string) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := removeTree(ctx, filepath.Join(root, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(root)
}

// landed returns the commits whose work is on trunk: trunk itself, and the claim
// from which the landed candidate was built. The record knows only the last
// accepted claim, and people may have merged an earlier one.
func (j *job) landed(ctx context.Context) ([]string, error) {
	out := []string{j.view.Commit}
	if j.record.State != lifecycle.Done {
		return out, nil
	}
	message, err := j.trunk.ClosingMessage(ctx, j.view.Commit, j.record.Task)
	if from := land.ReadBack(j.record.Task, message).BuiltFrom; from != "" {
		out = append(out, from)
	}
	return out, err
}

// isIn reports whether the commit is reachable from one of the others. One that
// this repository does not have holds nothing.
func (j *job) isIn(ctx context.Context, commit string, others []string) (bool, error) {
	git := &gitx.Repo{Root: j.main}
	for _, o := range others {
		if _, err := git.Git(ctx, "cat-file", "-e", o+"^{commit}"); err != nil {
			if ctx.Err() != nil {
				return false, err
			}
			continue
		}
		if in, err := isAncestor(ctx, git, commit, o); in || err != nil {
			return in, err
		}
	}
	return false, nil
}
