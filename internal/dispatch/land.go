package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// evaluateMergePolicy computes the mergepolicy.Decision for r's candidate using
// trunk's .spindle.toml (never the branch's). skipReview must be true ONLY when
// end review was explicitly skipped (either fastPathEligible cleared the
// candidate or every changed file belongs to a human-approved part).
func evaluateMergePolicy(v *view, r lifecycle.Record, p Profile, allCandidateFiles []string, expectedReviewKey string, skipReview bool) mergepolicy.Decision {
	pol := v.control.Policy
	profileAsks := false
	switch p.Merge {
	case mergepolicy.Ask:
		profileAsks = true
	case mergepolicy.Auto, mergepolicy.ByType:
		pol.Merge = p.Merge
	case "":
	}
	var rev task.Review
	if r.Review != nil && r.Review.Passed && expectedReviewKey != "" && r.Review.Key == expectedReviewKey {
		rev = r.Review.Report
	} else if skipReview {
		// End review was skipped (fast-path or parts-only change); evaluate
		// mergepolicy cleanly without requiring reviewer-only answers while
		// still honoring path-matched types, gate files, merge = "ask", and
		// ProfileAsks.
		rev = task.Review{Verdict: task.Pass, Coverage: task.CoverageFull}
		for _, typ := range v.control.Policy.Types {
			q := task.TypeQuestion(typ.Name, typ.Means)
			rev.Answers = append(rev.Answers, task.Answer{Question: q.Name, Text: q.Text, Reply: task.No})
		}
	}
	return pol.Decide(mergepolicy.Change{
		Files:       allCandidateFiles,
		GateFiles:   gateFilesForPolicy(v),
		Review:      rev,
		ProfileAsks: profileAsks,
	})
}

// unprovenBlockingGates returns the names of blocking cmd gates applicable to
// the candidate that lack a valid cached proof on trunk. Per spec, if a
// blocking gate loses its proof, its tasks wait for a person under every merge
// policy (including merge = "auto"). When trunk moved via task-only commits
// since baseCommit (e.g., an upkeep task pushed before carryForwardGateProofs
// populated the new commit SHA), baseCommit's cached proof is also consulted so
// versions/env-gated unproven blocking gates never transiently fail open.
func (s *server) unprovenBlockingGates(v *view, tk task.Task, nonClosing []string, baseCommit string) []string {
	applicable := gate.Select(v.gates, nonClosing, true)
	seen := map[string]bool{}
	var gates []gate.Gate
	for _, g := range applicable {
		if g.Blocks == gate.Yes && g.Cmd != "" && !seen[g.Name] {
			seen[g.Name] = true
			gates = append(gates, g)
		}
	}
	for _, a := range tk.Accept {
		if a.Gate == "" || seen[a.Gate] {
			continue
		}
		for _, g := range v.gates {
			if g.Name == a.Gate && g.Blocks == gate.Yes && g.Cmd != "" {
				seen[g.Name] = true
				gates = append(gates, g)
				break
			}
		}
	}
	checkedTaskOnly := false
	taskOnlyFromBase := false
	var unproven []string
	for _, g := range gates {
		if p, ok := s.lookupCommitGateProof(v.Commit, g.Name); ok {
			if !p.Proven() {
				unproven = append(unproven, g.Name)
			}
			continue
		}
		if baseCommit != "" && baseCommit != v.Commit {
			if !checkedTaskOnly {
				taskOnlyFromBase = s.onlyTaskFilesChanged(baseCommit, v.Commit)
				checkedTaskOnly = true
			}
			if taskOnlyFromBase {
				if p, ok := s.lookupCommitGateProof(baseCommit, g.Name); ok {
					if !p.Proven() {
						unproven = append(unproven, g.Name)
					}
					continue
				}
			}
		}
		if g.Versions == "" && len(g.Env) == 0 {
			key := g.ProofKey(gate.Facts{Entries: v.gateEntries, Setup: v.control.Setup, Env: func(string) (string, bool) { return "", false }})
			if p, ok := s.loadCachedGateProof(key); ok && !p.Proven() {
				unproven = append(unproven, g.Name)
			}
		}
	}
	slices.Sort(unproven)
	return unproven
}

// candidateReviewInfo returns the cached review key, diff stats, all changed
// files (including closing edit), and non-closing files for r's candidate.
func (s *server) candidateReviewInfo(r lifecycle.Record) (reviewKey string, stats []trunk.DiffStat, allFiles, nonClosing []string, ok bool) {
	if r.Candidate == nil || r.Candidate.Commit == "" || r.Candidate.Base == "" {
		return "", nil, nil, nil, false
	}
	reviewKey, stats, err := s.cachedReviewKey(s.ctx, s.trunk, s.view, r.Candidate.Base, r.Candidate.Commit, r.Task)
	if err != nil || reviewKey == "" {
		return "", nil, nil, nil, false
	}
	nonClosing = nonClosingPaths(stats)
	return reviewKey, stats, candidateFiles(nonClosing, r.Task), nonClosing, true
}

// isAllowedToLand reports whether r in MergeReady satisfies every condition to
// acquire a landing lane and land onto trunk (either the whole task when
// landPart == "", or a single approved file-backed part when landPart != "").
func (s *server) isAllowedToLand(r lifecycle.Record) (allowed bool, landPart string, decision mergepolicy.Decision) {
	if s.backend == nil || r.State != lifecycle.MergeReady {
		return false, "", mergepolicy.Decision{}
	}
	if !r.RetryAfter.IsZero() && s.now.Before(r.RetryAfter) {
		return false, "", mergepolicy.Decision{}
	}
	if len(s.view.gateProblems) > 0 {
		return false, "", mergepolicy.Decision{}
	}
	t, open := s.view.graph.Task(r.Task)
	if !open {
		return false, "", mergepolicy.Decision{}
	}
	bp, err := s.view.control.profile(t.Profile)
	if err != nil {
		return false, "", mergepolicy.Decision{}
	}

	// After an earlier part lands, Candidate is cleared until rechecked on the
	// new trunk. Evaluate part/condition approvals directly against the
	// accepted commit so an already-approved next part (or final commit) can
	// take a lane and trigger recheck -> land.
	if r.Candidate == nil || r.Candidate.Commit == "" {
		if r.Accepted == "" {
			return false, "", mergepolicy.Decision{}
		}
		var (
			changed  []string
			preMerge *trunk.Merge
		)
		if m, ok := s.merges[r.Accepted]; ok {
			changed = m.Changed
			preMerge = &m
		} else if ms, merr := s.trunk.Merges(s.ctx, s.view.Commit, []string{r.Accepted}); merr == nil && len(ms) > 0 {
			changed = ms[0].Changed
			preMerge = &ms[0]
		}
		statuses, allConds, firstPart := s.evaluateConditions(s.ctx, s.trunk, s.view, r, t, changed, "", preMerge)
		if r.LandingPart != "" {
			for _, st := range statuses {
				if st.Name == r.LandingPart && st.Status == "approved" {
					return true, r.LandingPart, mergepolicy.Decision{}
				}
			}
		}
		if len(r.Undelivered()) > 0 {
			return false, "", mergepolicy.Decision{}
		}
		if allConds && len(t.HumanConditions()) > 0 {
			return true, "", mergepolicy.Decision{}
		}
		if firstPart != "" {
			return true, firstPart, mergepolicy.Decision{}
		}
		return false, "", mergepolicy.Decision{}
	}

	reviewKey, stats, allFiles, nonClosing, ok := s.candidateReviewInfo(r)
	if !ok {
		return false, "", mergepolicy.Decision{}
	}
	if r.Candidate.ReviewKey != "" && r.Candidate.ReviewKey != reviewKey {
		return false, "", mergepolicy.Decision{}
	}

	rKey := reviewDiffKey(t, stats, reviewKey)
	var preMerge *trunk.Merge
	if m, ok := s.merges[r.Accepted]; ok {
		preMerge = &m
	}
	statuses, allConds, firstPart := s.evaluateConditions(s.ctx, s.trunk, s.view, r, t, nonClosing, rKey, preMerge)

	// If a part was already landing and backed off / rechecked, let it finish
	// landing even if a correction was queued meanwhile (part_on_main/correction
	// will deliver the queued reply immediately after it lands).
	if r.LandingPart != "" {
		for _, st := range statuses {
			if st.Name == r.LandingPart && st.Status == "approved" {
				if part, pok := t.HumanCondition(r.LandingPart); pok && len(part.Files) > 0 {
					partFiles := filterMatchingFiles(nonClosing, part.Files)
					if len(s.unprovenBlockingGates(s.view, t, partFiles, r.Candidate.Base)) == 0 {
						return true, r.LandingPart, mergepolicy.Decision{}
					}
				}
			}
		}
	}

	if len(r.Undelivered()) > 0 {
		return false, "", mergepolicy.Decision{}
	}

	// If not all human conditions are satisfied yet, check if an approved part
	// can land alone. Per spec: "For a part, only its own condition counts."
	if !allConds {
		if firstPart != "" {
			if part, pok := t.HumanCondition(firstPart); pok && len(part.Files) > 0 {
				partFiles := filterMatchingFiles(nonClosing, part.Files)
				if len(s.unprovenBlockingGates(s.view, t, partFiles, r.Candidate.Base)) == 0 {
					return true, firstPart, mergepolicy.Decision{}
				}
			}
		}
		return false, "", mergepolicy.Decision{}
	}

	unproven := s.unprovenBlockingGates(s.view, t, nonClosing, r.Candidate.Base)
	nonPart := nonPartDiffStats(t, stats)
	nonPartPaths := nonClosingPaths(nonPart)
	allReviewFiles := candidateFiles(nonPartPaths, t.ID)
	pluginQs := s.pluginReviewQuestions(s.ctx, s.view, nonPartPaths)
	qs := append(reviewQuestions(t, s.view, allReviewFiles, nonPartPaths), pluginQs...)
	var existingRep *task.Review
	if r.Review != nil && r.Review.Passed && r.Review.Key == rKey {
		existingRep = &r.Review.Report
	}
	dual := requiresDualVendor(s.view, allReviewFiles, existingRep)
	fastPath := len(pluginQs) == 0 && fastPathEligible(s.view, t, bp, nonPart, allReviewFiles, r, len(unproven) == 0)
	needsReview := !s.disableReview && !(bp.Executor == "small" && bp.Reviewer == "") && len(nonPartPaths) > 0 && !fastPath
	if needsReview && !isReviewCurrent(r, rKey, s.view.blobs(t.ID), qs, dual) {
		return false, "", mergepolicy.Decision{}
	}

	decision = evaluateMergePolicy(s.view, r, bp, allFiles, rKey, fastPath || len(nonPartPaths) == 0)
	if len(unproven) > 0 {
		decision.Waits = true
		reason := fmt.Sprintf("unproven blocking gate(s): %s", strings.Join(unproven, ", "))
		if decision.Reason != "" {
			decision.Reason += "; " + reason
		} else {
			decision.Reason = reason
		}
	}
	// A task without a reviewer (e.g. small profile) that has task, gate, or
	// plugin review questions waits for human approval too.
	nonClosingPluginQs := pluginQs
	if !slices.Equal(nonPartPaths, nonClosing) {
		nonClosingPluginQs = s.pluginReviewQuestions(s.ctx, s.view, nonClosing)
	}
	needsHuman := decision.Waits || (bp.Executor == "small" && bp.Reviewer == "" && (len(t.Questions()) > 0 || len(gate.SelectQuestions(s.view.gates, nonClosing)) > 0 || len(nonClosingPluginQs) > 0))
	if needsHuman {
		if !approvalCurrent(r, reviewKey) {
			// If whole-task merge policy waits, an approved file-backed part
			// can still land alone since for a part only its own condition counts.
			if firstPart != "" {
				if part, pok := t.HumanCondition(firstPart); pok && len(part.Files) > 0 {
					partFiles := filterMatchingFiles(nonClosing, part.Files)
					if len(s.unprovenBlockingGates(s.view, t, partFiles, r.Candidate.Base)) == 0 {
						return true, firstPart, decision
					}
				}
			}
			return false, "", decision
		}
	}
	return true, "", decision
}

func filterMatchingFiles(files, globs []string) []string {
	var out []string
	for _, f := range files {
		if slices.ContainsFunc(globs, func(g string) bool { return task.Matches(g, f) }) {
			out = append(out, f)
		}
	}
	return out
}

func approvalCurrent(r lifecycle.Record, reviewKey string) bool {
	if reviewKey == "" || r.Approval.ReviewKey != reviewKey {
		return false
	}
	for _, corr := range r.Corrections {
		if corr.At.After(r.Approval.At) {
			return false
		}
	}
	return true
}

// followLanes assigns landing lanes in arrival order to allowed merge_ready
// tasks, releases lanes from tasks that lost permission, and steps completion
// transitions (merge_ready -> merging when proof & attempt are current, else
// merge_ready -> checking).
func (s *server) followLanes(records []lifecycle.Record) {
	if s.backend == nil {
		return
	}
	lanes := s.backend.Lanes()
	if lanes <= 0 {
		return
	}

	// Phase A: release lanes from merge_ready tasks that are no longer allowed.
	var candidates []lifecycle.Record
	landPartByTask := map[string]string{}
	for _, r := range records {
		if r.State != lifecycle.MergeReady {
			continue
		}
		allowed, landPart, _ := s.isAllowedToLand(r)
		if !allowed {
			if r.Lane {
				s.apply(r.Task, lifecycle.ReleaseLane{})
			}
			continue
		}
		landPartByTask[r.Task] = landPart
		candidates = append(candidates, r)
	}

	// Phase B: sort allowed merge_ready tasks in arrival order (MergeReadyAt, then Task ID)
	// and grant free lanes.
	slices.SortFunc(candidates, func(a, b lifecycle.Record) int {
		if !a.MergeReadyAt.Equal(b.MergeReadyAt) {
			if a.MergeReadyAt.Before(b.MergeReadyAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Task, b.Task)
	})
	for i := range candidates {
		r := candidates[i]
		if !r.Lane {
			res, ok := s.apply(r.Task, lifecycle.AcquireLane{Lanes: lanes})
			if ok {
				candidates[i] = res.Record
			}
		}
	}

	// Phase C: step completion transitions for allowed merge_ready tasks holding a lane.
	base, baseErr := s.backend.Base(s.ctx)
	if baseErr != nil {
		s.fault("landing backend base", baseErr)
		return
	}
	s.fault("landing backend base", nil)

	for _, r := range candidates {
		if !r.Lane {
			continue
		}
		landPart := landPartByTask[r.Task]
		if r.Candidate == nil {
			s.apply(r.Task, lifecycle.Complete{Allowed: true, ProofCurrent: false, Part: landPart})
			continue
		}
		// Never land a candidate whose attempt or nonce no longer matches the
		// record, whose base is stale for the backend, whose blocking gates
		// changed, or whose review is stale.
		proof := land.Proof{
			Task:      r.Task,
			Base:      r.Candidate.Base,
			Commit:    r.Candidate.Commit,
			ReviewKey: r.Candidate.ReviewKey,
			Attempt:   r.Candidate.Attempt,
		}
		attemptCurrent := r.Candidate.Attempt == r.Attempt && (r.Nonce == "" || r.Candidate.Nonce == r.Nonce)
		gatesOK := !s.relevantGatesChanged(r)
		noConflict := true
		if r.Candidate.Base != s.view.Commit {
			m, hasMerge := s.merges[r.Candidate.Commit]
			noConflict = hasMerge && !m.Conflict && m.Err() == nil
		}
		proofCurrent := attemptCurrent && gatesOK && noConflict && s.backend.Current(proof, base)
		s.apply(r.Task, lifecycle.Complete{Allowed: true, ProofCurrent: proofCurrent, Part: landPart})
	}
}

// land hands a verified candidate in Merging over to the landing Backend.
// When LandingPart is non-empty, only that part's files and approved closing
// line are landed.
func (j *job) land(ctx context.Context) []lifecycle.Change {
	if j.record.LandingPart != "" {
		return j.landPart(ctx, j.record.LandingPart)
	}
	if j.backend == nil {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventPublishFail,
			Run:   j.effect.Run,
			Text:  "no landing backend is configured",
		}}
	}
	c := j.record.Candidate
	if c == nil || c.Commit == "" {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventMainMoved,
			Run:   j.effect.Run,
		}}
	}
	id := j.record.Task
	t, open := j.view.graph.Task(id)
	if !open {
		if j.view.closed[id] != "" {
			return nil // already closed on trunk
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}}
	}
	body := ""
	if kept, err := j.keptClaim(j.record); err == nil {
		rep, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
		body = land.Describe(t, j.record.Accepted, rep)
	}
	cand := land.Candidate{ID: id, Commit: c.Commit, Title: t.Title, Body: body}

	limited, cancel := j.within(ctx, j.Limits.ServerRun)
	defer cancel()

	// Crash-recovery lookup first: if an earlier Submit already landed on trunk,
	// do not push again.
	var (
		outcome land.Outcome
		detail  string
	)
	err := j.outside("lookup landing", func() error {
		var lerr error
		outcome, detail, lerr = j.backend.Lookup(limited, cand)
		return lerr
	})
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
	switch outcome {
	case land.OutcomeLanded:
		return nil // trunk now has the closing line; next pass closes as done
	case land.OutcomeMoved:
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
	case land.OutcomeRejected:
		return []lifecycle.Change{lifecycle.Input{
			Event:    lifecycle.EventPublishFail,
			Run:      j.effect.Run,
			Text:     cmp.Or(detail, "landing backend rejected the candidate"),
			NoAnswer: false,
		}}
	case land.OutcomePending:
	}

	err = j.outside("submit to backend", func() error {
		return j.backend.Submit(limited, cand)
	})
	if err == nil {
		// Fetch trunk so the next pass sees closed_on_main immediately.
		_ = j.trunk.Fetch(limited)
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	// Spec: in merging, read trunk first on failure with a fresh bounded
	// context to check whether the push actually landed or trunk moved before
	// failing or retrying.
	checkCtx, checkCancel := j.within(ctx, j.Limits.Look)
	outAfter, _, lerr := j.backend.Lookup(checkCtx, cand)
	checkCancel()
	if lerr == nil {
		if outAfter == land.OutcomeLanded {
			return nil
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
		Text:     fmt.Sprintf("land %s: %v", id, err),
		NoAnswer: noAnswer(limited, err),
	}}
}
