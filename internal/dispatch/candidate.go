package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// publish builds the candidate from the accepted claim and shows it to people.
func (j *job) publish(ctx context.Context) []lifecycle.Change {
	timeout := j.Limits.ServerRun
	if j.view != nil && j.view.control.Land.WatchPRCI {
		timeout += j.ciTimeout(j.view)
	}
	limited, cancel := j.within(ctx, timeout)
	defer cancel()
	c, err := j.tryPublish(limited)
	var (
		conflict *trunk.ConflictError
		ciErr    *ciWatchError
	)
	switch {
	case err == nil:
	case errors.Is(err, errNoReport):
		return nil
	case errors.As(err, &conflict):
		text := "Trunk has moved, and your work conflicts with it. " + mergeCommand(j.trunk, trunk.Merge{ConflictFiles: conflict.Files})
		c = lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, Text: text}
	case errors.As(err, &ciErr):
		c = lifecycle.Input{Event: lifecycle.EventPublishFail, Run: j.effect.Run, Text: ciErr.Error(), NoAnswer: false}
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

func (j *job) candidateBody(t task.Task, rec lifecycle.Record) (string, error) {
	kept, err := j.keptClaim(rec)
	if err != nil {
		return "", err
	}
	// Its problems were asked for before the claim was accepted.
	report, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
	body := land.Describe(t, rec.Accepted, report)
	if rec.Review != nil && rec.Review.SameVendorNote {
		body += "\n\n## Review note\n\nReviewed by a fresh session of the same vendor because only one vendor is configured (`review.cross_vendor = \"prefer\"`).\n"
	}
	if rec.Candidate != nil && len(rec.Candidate.GateDualNotes) > 0 {
		body += "\n\n## Changed gate results\n\n"
		for _, note := range rec.Candidate.GateDualNotes {
			body += "- " + note + "\n"
		}
	}
	return body, nil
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
	body, err := j.candidateBody(t, j.record)
	if err != nil {
		return nil, err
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
			// If the only conflict is a modify/delete on this task's own
			// task.toml caused by a priority-only change on trunk (and the
			// builder's accepted commit merges cleanly), rebuild the candidate
			// on v.Commit rather than firing a false EventConflict.
			rebuilt := false
			taskTomlPath := tasksDir + id + "/task.toml"
			if len(merges[0].ConflictFiles) == 1 && merges[0].ConflictFiles[0] == taskTomlPath &&
				j.record.Accepted != "" &&
				j.onlyPriorityChanged(ctx, j.trunk, id, j.record.Told.Task, v.blobs(id).Task) {
				accMerges, aerr := j.trunk.Merges(ctx, v.Commit, []string{j.record.Accepted})
				if aerr != nil {
					return nil, aerr
				}
				if !accMerges[0].Conflict && accMerges[0].Err() == nil {
					commit, cerr := j.trunk.Candidate(ctx, v.State, trunk.Claim{
						ID: id, Commit: j.record.Accepted, Date: j.Now(), Message: t.Title + "\n\n" + body,
					})
					if cerr != nil {
						return nil, cerr
					}
					reviewKey := j.record.Candidate.ReviewKey
					if rk, _, rerr := j.cachedReviewKey(ctx, j.trunk, v, v.Commit, commit, id); rerr == nil && rk != "" {
						reviewKey = rk
					}
					res, ok := j.apply(lifecycle.Built{
						Run:              j.effect.Run,
						Commit:           commit,
						Base:             v.Commit,
						ReviewKey:        reviewKey,
						GateDualNotes:    j.record.Candidate.GateDualNotes,
						BrokenMainRepair: j.record.Candidate.BrokenMainRepair,
					})
					if !ok {
						return nil, errNoReport
					}
					j.record = res.Record
					rebuilt = true
				}
			}
			if !rebuilt {
				return nil, &trunk.ConflictError{Files: merges[0].ConflictFiles}
			}
		} else if err := merges[0].Err(); err != nil {
			return nil, err
		}
	}
	if j.autoLandable(ctx, v, j.record) {
		return nil, errNoReport
	}
	if t.Group != "" {
		if gp, ok := j.publisher.(land.GroupPublisher); ok {
			return j.tryPublishGroup(ctx, gp, t, body)
		}
	}
	var ref string
	err = j.outside("publish the candidate", func() (err error) {
		ref, err = j.publisher.Publish(ctx, land.Candidate{ID: id, Commit: j.record.Candidate.Commit, Title: t.Title, Body: body})
		return err
	})
	if err != nil {
		return lifecycle.Published{Run: j.effect.Run, Ref: ref}, err
	}
	if v.control.Land.WatchPRCI && ref != "" {
		if ciErr := j.watchPRCI(ctx, v, ref); ciErr != nil {
			return nil, ciErr
		}
	}
	return lifecycle.Published{Run: j.effect.Run, Ref: ref}, nil
}

type groupMember struct {
	task   task.Task
	record lifecycle.Record
	body   string
}

// autoLandable reports whether rec is eligible to land automatically through
// j.backend, ignoring transient RetryAfter backoff so an auto-landable task is
// never pulled into a pull request or group PR while waiting for a lane or
// retrying a push.
func (j *job) autoLandable(ctx context.Context, v *view, rec lifecycle.Record) bool {
	if j.backend == nil || rec.State != lifecycle.MergeReady {
		return false
	}
	rec.RetryAfter = time.Time{}
	probe := &server{
		Repo:    j.Repo,
		trunk:   j.trunk,
		backend: j.backend,
		view:    v,
		ctx:     ctx,
		now:     j.Now(),
	}
	allowed, _, _ := probe.isAllowedToLand(rec)
	return allowed
}

func (j *job) collectGroupMembers(ctx context.Context, v *view, group, selfID string, selfRec *lifecycle.Record, selfBody string) ([]groupMember, error) {
	records, err := j.store.Records()
	if err != nil {
		return nil, err
	}
	var members []groupMember
	if selfRec != nil {
		if st, open := v.graph.Task(selfID); open && st.Group == group {
			members = append(members, groupMember{task: st, record: *selfRec, body: selfBody})
		}
	}
	for _, rec := range records {
		if rec.Task == selfID {
			continue
		}
		ot, open := v.graph.Task(rec.Task)
		if !open || ot.Group != group {
			continue
		}
		if rec.State != lifecycle.MergeReady || rec.Accepted == "" || len(rec.Undelivered()) > 0 {
			continue
		}
		if _, withdrawing := rec.Effect(lifecycle.Withdraw); withdrawing {
			continue
		}
		if j.autoLandable(ctx, v, rec) {
			continue
		}
		// Only include siblings already published into this group PR so we
		// never steal auto-landable tasks or individual-PR fallbacks.
		if rec.Candidate == nil || rec.Candidate.Ref == "" || rec.Candidate.Group != group {
			continue
		}
		b, err := j.candidateBody(ot, rec)
		if err != nil {
			continue
		}
		members = append(members, groupMember{task: ot, record: rec, body: b})
	}
	slices.SortFunc(members, func(a, b groupMember) int { return cmp.Compare(a.task.ID, b.task.ID) })
	return members, nil
}

func (j *job) groupClaimsAndCandidates(members []groupMember) ([]trunk.Claim, []land.Candidate) {
	now := j.Now()
	claims := make([]trunk.Claim, 0, len(members))
	candidates := make([]land.Candidate, 0, len(members))
	for _, m := range members {
		claims = append(claims, trunk.Claim{
			ID:      m.task.ID,
			Commit:  m.record.Accepted,
			Date:    now,
			Message: m.task.Title + "\n\n" + m.body,
		})
		candidates = append(candidates, land.Candidate{
			ID:    m.task.ID,
			Title: m.task.Title,
			Body:  m.body,
		})
	}
	return claims, candidates
}

func (j *job) tryPublishGroup(ctx context.Context, gp land.GroupPublisher, t task.Task, body string) (lifecycle.Change, error) {
	group := t.Group
	id := j.record.Task
	unlock := j.lockGroup(group)
	defer unlock()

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
			return nil, errNoReport
		}
		return lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}, nil
	}
	if t.Group != group {
		return nil, errNoReport
	}
	cur := j.record
	if latest, rerr := j.store.Record(id); rerr == nil {
		cur = latest
	}
	if cur.State != lifecycle.MergeReady || j.autoLandable(ctx, v, cur) {
		return nil, errNoReport
	}
	members, err := j.collectGroupMembers(ctx, v, group, id, &cur, body)
	if err != nil {
		return nil, err
	}
	claims, candidates := j.groupClaimsAndCandidates(members)
	title, groupBody := land.DescribeGroup(group, candidates)
	groupCommit, err := j.trunk.CombineCandidates(ctx, v.State, claims, title+"\n\n"+groupBody)
	if err != nil {
		var conflict *trunk.ConflictError
		if errors.As(err, &conflict) && len(members) > 1 {
			// Distinguish a real conflict with trunk from a conflict between
			// siblings in the same group.
			merges, merr := j.trunk.Merges(ctx, v.Commit, []string{j.record.Accepted})
			if merr != nil {
				return nil, merr
			}
			if merges[0].Conflict {
				return nil, &trunk.ConflictError{Files: merges[0].ConflictFiles}
			}
			j.Log(fmt.Sprintf("group %s: candidate for %s conflicts with sibling task(s) (%v); falling back to individual pull request", group, id, conflict))
			var ref string
			err = j.outside("publish the candidate", func() (err error) {
				ref, err = j.publisher.Publish(ctx, land.Candidate{ID: id, Commit: j.record.Candidate.Commit, Title: t.Title, Body: body})
				return err
			})
			if err != nil {
				return nil, err
			}
			if v.control.Land.WatchPRCI && ref != "" {
				if ciErr := j.watchPRCI(ctx, v, ref); ciErr != nil {
					return nil, ciErr
				}
			}
			if _, ok := j.apply(lifecycle.Published{Run: j.effect.Run, Ref: ref}); ok {
				j.published = true
			}
			return nil, errNoReport
		}
		return nil, err
	}
	var ref string
	err = j.outside("publish the candidate", func() (err error) {
		ref, err = gp.PublishGroup(ctx, land.GroupCandidate{
			Group:  group,
			Commit: groupCommit,
			Tasks:  candidates,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if v.control.Land.WatchPRCI && ref != "" {
		if ciErr := j.watchPRCI(ctx, v, ref); ciErr != nil {
			return nil, ciErr
		}
	}
	if _, ok := j.apply(lifecycle.Published{Run: j.effect.Run, Ref: ref, Group: group}); ok {
		j.published = true
	}
	return nil, errNoReport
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
	if gp, ok := j.publisher.(land.GroupPublisher); ok {
		group := j.effect.Group
		inferred := false
		if group == "" && j.effect.Ref == "" && j.view != nil {
			if t, open := j.view.graph.Task(j.record.Task); open && t.Group != "" {
				group, inferred = t.Group, true
			} else if j.record.State.Final() {
				if g := j.closedTaskGroup(ctx, j.view.State, j.record.Task); g != "" {
					group, inferred = g, true
				}
			}
		}
		if group != "" {
			err := j.takeBackGroup(ctx, gp, group)
			if inferred {
				// Also clean up any individual fallback branch pushed before a crash.
				fallbackErr := j.outside("withdraw the candidate", func() error {
					return j.publisher.Withdraw(ctx, j.record.Task)
				})
				err = errors.Join(err, fallbackErr)
			}
			return err
		}
	}
	return j.outside("withdraw the candidate", func() error { return j.publisher.Withdraw(ctx, j.record.Task) })
}

func (j *job) closedTaskGroup(ctx context.Context, st trunk.State, id string) string {
	for _, f := range st.Closed {
		if f.ID != id {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			return ""
		}
		last, ok := task.LastFor(lines, id)
		if !ok || last.TaskBlob == "" || last.TaskBlob == task.NoBlob {
			return ""
		}
		out, err := j.git().Run(ctx, nil, "cat-file", "blob", last.TaskBlob)
		if err != nil {
			return ""
		}
		tk, _ := task.Parse(task.Folder{Dir: tasksDir + id, TOML: out})
		return tk.Group
	}
	return ""
}

func (j *job) takeBackGroup(ctx context.Context, gp land.GroupPublisher, group string) error {
	unlock := j.lockGroup(group)
	defer unlock()

	id := j.record.Task
	if err := j.outside("fetch trunk", func() error { return j.trunk.Fetch(ctx) }); err != nil {
		return err
	}
	v, err := j.readView(ctx, j.trunk, j.view)
	if err != nil {
		return err
	}
	if !j.record.State.Final() && !v.open(id) && v.closed[id] == task.Done {
		return land.ErrMerged
	}
	var openGroups map[string]land.GroupPublished
	if err := j.outside("lookup group candidates", func() (err error) {
		openGroups, err = gp.LookupGroups(ctx)
		return err
	}); err != nil {
		return err
	}
	pub, hasOpenPR := openGroups[group]
	if hasOpenPR {
		if !slices.Contains(pub.Tasks, id) && (len(pub.Tasks) > 0 || (j.effect.Ref != "" && pub.Ref != j.effect.Ref)) {
			// The open PR belongs to newer/other tasks in this group.
			return nil
		}
		remaining, err := j.collectGroupMembers(ctx, v, group, id, nil, "")
		if err != nil {
			return err
		}
		if len(remaining) > 0 {
			claims, candidates := j.groupClaimsAndCandidates(remaining)
			title, groupBody := land.DescribeGroup(group, candidates)
			groupCommit, cerr := j.trunk.CombineCandidates(ctx, v.State, claims, title+"\n\n"+groupBody)
			if cerr == nil {
				return j.outside("withdraw the candidate", func() error {
					_, err := gp.PublishGroup(ctx, land.GroupCandidate{
						Group:  group,
						Commit: groupCommit,
						Tasks:  candidates,
					})
					return err
				})
			}
			j.Log(fmt.Sprintf("group %s: republish without %s failed (%v); withdrawing group pull request", group, id, cerr))
		}
		return j.outside("withdraw the candidate", func() error {
			return gp.WithdrawGroup(ctx, group)
		})
	}

	var remoteGroups map[string]string
	if err := j.outside("list group branches", func() (err error) {
		remoteGroups, err = j.trunk.GroupCandidates(ctx)
		return err
	}); err != nil {
		return err
	}
	tip, exists := remoteGroups[group]
	if !exists {
		return nil
	}
	onTrunk, err := j.trunk.IsAncestor(ctx, tip, v.Commit)
	if err != nil {
		return err
	}
	if !onTrunk {
		ids, _ := j.trunk.GroupCommitTasks(ctx, tip)
		if !slices.Contains(ids, id) {
			return nil
		}
	}
	return j.outside("withdraw the candidate", func() error {
		return gp.WithdrawGroup(ctx, group)
	})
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
		j.recordBuilderMetrics(ctx, dir)
		if j.record.State == lifecycle.Done && j.view != nil && j.view.control.Land.WatchMainCI && j.view.Commit != "" {
			if ciErr := j.watchMainCI(ctx, j.view, j.view.Commit); ciErr != nil {
				if ctx.Err() != nil {
					return nil
				}
				j.Log(fmt.Sprintf("task %s: %v", j.record.Task, ciErr))
				keep("%v", ciErr)
				return []lifecycle.Change{lifecycle.CleanedUp{Run: j.effect.Run, Kept: strings.Join(kept, "; ")}}
			}
		}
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

// ciWatchError distinguishes remote CI failures and timeouts from transient
// server errors so publish surfaces actionable failure details immediately
// without retrying indefinitely.
type ciWatchError struct {
	msg string
	err error
}

func (e *ciWatchError) Error() string { return e.msg }
func (e *ciWatchError) Unwrap() error { return e.err }

func (j *job) ciTimeout(v *view) time.Duration {
	if v != nil && v.control.Land.CITimeout > 0 {
		return v.control.Land.CITimeout
	}
	return DefaultCITimeout
}

func (j *job) ciPollInterval(timeout time.Duration) time.Duration {
	interval := land.DefaultPollInterval
	if timeout > 0 && timeout/4 < interval {
		interval = max(timeout/4, 5*time.Millisecond)
	}
	return interval
}

func (j *job) checkWatcher(ctx context.Context) (land.CheckWatcher, error) {
	if cw, ok := j.publisher.(land.CheckWatcher); ok {
		return cw, nil
	}
	if pr, ok := j.publisher.(land.PullRequests); ok {
		if cw, ok := pr.Server.(land.CheckWatcher); ok {
			return cw, nil
		}
	}
	if cw, ok := j.backend.(land.CheckWatcher); ok {
		return cw, nil
	}
	if j.trunk != nil {
		g, err := land.NewGitHub(ctx, j.trunk)
		if err != nil {
			return nil, err
		}
		return g, nil
	}
	return nil, errors.New("no remote CI check watcher available")
}

// watchPRCI polls remote CI checks for prRef when [land].watch_pr_ci is true.
func (j *job) watchPRCI(ctx context.Context, v *view, prRef string) error {
	if v == nil || !v.control.Land.WatchPRCI || strings.TrimSpace(prRef) == "" {
		return nil
	}
	watcher, err := j.checkWatcher(ctx)
	if err != nil {
		return &ciWatchError{msg: fmt.Sprintf("remote PR CI check for %s: %v", prRef, err), err: err}
	}
	timeout := j.ciTimeout(v)
	ciCtx, cancel := j.within(ctx, timeout)
	defer cancel()
	var (
		res  land.CheckResult
		werr error
	)
	_ = j.outside("watch PR CI", func() error {
		res, werr = land.WatchChecks(ciCtx, j.ciPollInterval(timeout), func(c context.Context) (land.CheckResult, error) {
			return watcher.PRChecks(c, prRef)
		})
		return werr
	})
	if werr != nil {
		if ctx.Err() != nil {
			return werr
		}
		if late(ciCtx) || errors.Is(werr, context.DeadlineExceeded) {
			return &ciWatchError{msg: fmt.Sprintf("remote PR CI timed out after %s for %s", timeout, prRef), err: werr}
		}
		return &ciWatchError{msg: fmt.Sprintf("remote PR CI check for %s: %v", prRef, werr), err: werr}
	}
	if res.State == land.CheckFailed {
		return &ciWatchError{msg: fmt.Sprintf("remote PR CI failed for %s: %s", prRef, land.FormatFailures(res.Failed))}
	}
	return nil
}

// watchMainCI polls remote CI checks for commitSHA on main when
// [land].watch_main_ci is true, bounded by [land].ci_timeout.
func (j *job) watchMainCI(ctx context.Context, v *view, commitSHA string) error {
	if v == nil || !v.control.Land.WatchMainCI || strings.TrimSpace(commitSHA) == "" {
		return nil
	}
	watcher, err := j.checkWatcher(ctx)
	if err != nil {
		return &ciWatchError{msg: fmt.Sprintf("post-merge main CI check on %.12s: %v", commitSHA, err), err: err}
	}
	timeout := j.ciTimeout(v)
	ciCtx, cancel := j.within(ctx, timeout)
	defer cancel()
	var (
		res  land.CheckResult
		werr error
	)
	_ = j.outside("watch main CI", func() error {
		res, werr = land.WatchChecks(ciCtx, j.ciPollInterval(timeout), func(c context.Context) (land.CheckResult, error) {
			return watcher.CommitChecks(c, commitSHA)
		})
		return werr
	})
	if werr != nil {
		if ctx.Err() != nil {
			return werr
		}
		if late(ciCtx) || errors.Is(werr, context.DeadlineExceeded) {
			return &ciWatchError{msg: fmt.Sprintf("post-merge main CI timed out after %s on %.12s", timeout, commitSHA), err: werr}
		}
		return &ciWatchError{msg: fmt.Sprintf("post-merge main CI check on %.12s: %v", commitSHA, werr), err: werr}
	}
	if res.State == land.CheckFailed {
		return &ciWatchError{msg: fmt.Sprintf("post-merge main CI failed on %.12s: %s", commitSHA, land.FormatFailures(res.Failed))}
	}
	return nil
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
