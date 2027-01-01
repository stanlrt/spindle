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

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// batchSubmitter is an optional extension of land.Backend (implemented by
// *land.BatchBackend) that combines 2..N disjoint MergeReady candidates into
// a single verified batch commit on trunk.
type batchSubmitter interface {
	land.Backend
	SubmitBatch(ctx context.Context, candidates []land.Candidate) (land.BatchResult, error)
}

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
	if needsReview && !isReviewCurrent(r, rKey, s.effectiveReviewBlobs(s.ctx, s.trunk, r, s.view.blobs(t.ID)), qs, dual) {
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

func (s *server) effectiveLanes() int {
	if s.backend == nil {
		return 0
	}
	lanes := s.backend.Lanes()
	if _, ok := s.backend.(batchSubmitter); ok && s.view != nil && s.view.control.Land.BatchSize > 0 {
		if s.view.control.Land.BatchSize < lanes {
			lanes = s.view.control.Land.BatchSize
		}
	}
	return lanes
}

func (s *server) hasActiveLand() bool {
	if s.batchBusy {
		return true
	}
	for _, r := range s.runs {
		if r != nil && r.effect == lifecycle.Land {
			return true
		}
	}
	return false
}

func anyRecordInMerging(records []lifecycle.Record) bool {
	return slices.ContainsFunc(records, func(r lifecycle.Record) bool { return r.State == lifecycle.Merging })
}

func (s *server) candidateTouchesProtectedOrGates(r lifecycle.Record) bool {
	var changed []string
	if r.Candidate != nil {
		if m, ok := s.merges[r.Candidate.Commit]; ok {
			changed = m.Changed
		}
	}
	if len(changed) == 0 && r.Accepted != "" {
		if m, ok := s.merges[r.Accepted]; ok {
			changed = m.Changed
		}
	}
	if len(changed) == 0 {
		if _, _, _, nonClosing, ok := s.candidateReviewInfo(r); ok {
			changed = nonClosing
		}
	}
	if len(gate.CheckProtected(changed, s.view.gates, s.view.pluginProtectedGlobs...)) > 0 {
		return true
	}
	return slices.ContainsFunc(changed, func(f string) bool {
		if f == controlFile || f == gate.Dir || strings.HasPrefix(f, gate.Dir+"/") {
			return true
		}
		for _, tg := range s.view.gates {
			for _, o := range tg.Owns {
				if task.Matches(o, f) {
					return true
				}
			}
		}
		return false
	})
}

func (r *Repo) singleTaskAlreadyVerified(ctx context.Context, tr *trunk.Trunk, v *view, rec lifecycle.Record) bool {
	if v == nil || rec.Candidate == nil || rec.Candidate.Commit == "" || rec.Candidate.Base == "" {
		return false
	}
	if rec.Candidate.Base != v.Commit {
		return false
	}
	if fullCmd := strings.TrimSpace(v.control.Gates.Full); fullCmd != "" && !rec.Candidate.BrokenMainRepair {
		return r.hasFullGateReceipt(ctx, &gitx.Repo{Root: tr.Dir()}, rec.Candidate.Commit, fullCmd, v.control.Setup)
	}
	return true
}

// verifyBatchCommit runs full landing verification on an assembled batch
// commit: each included task's [[accept]] milestones (with trunk's checks/),
// applicable blocking trunk gates, and [gates].full, reusing and recording
// tamper-proof tree-SHA receipts.
func (r *Repo) verifyBatchCommit(ctx context.Context, tr *trunk.Trunk, batchCommit string) error {
	parent, err := tr.Parent(ctx, batchCommit)
	if err != nil {
		return fmt.Errorf("read parent of batch commit %s: %w", batchCommit, err)
	}
	state, err := tr.Read(ctx, parent)
	if err != nil {
		return fmt.Errorf("read trunk state at %s: %w", parent, err)
	}
	v := r.newView(state)
	if v.controlErr != nil {
		return fmt.Errorf("invalid %s on trunk: %w", controlFile, v.controlErr)
	}
	cachedGates, err := r.loadTrunkGates(ctx, tr, parent)
	if err != nil {
		return fmt.Errorf("load trunk gates at %s: %w", parent, err)
	}
	v.gates, v.gateFolders, v.gateProblems = cachedGates.gates, cachedGates.folders, cachedGates.problems
	v.gateEntries, v.gateKey = cachedGates.entries, cachedGates.gateKey
	if len(v.gateProblems) > 0 {
		return fmt.Errorf("malformed gates on trunk: %s", v.gateProblems[0].Error())
	}

	gitRepo := &gitx.Repo{Root: tr.Dir()}
	diffOut, err := gitRepo.Run(ctx, []string{"LC_ALL=C"}, "diff-tree", "-r", "--name-only", "--no-renames", "--ignore-submodules=none", "-z", parent, batchCommit)
	if err != nil {
		return fmt.Errorf("diff batch commit %s: %w", batchCommit, err)
	}
	var (
		includedIDs    []string
		nonTaskChanged []string
	)
	for _, p := range strings.Split(string(diffOut), "\x00") {
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, closedDir+"/") && strings.HasSuffix(p, ".tsv") {
			id := strings.TrimSuffix(strings.TrimPrefix(p, closedDir+"/"), ".tsv")
			if id != "" && v.open(id) && !slices.Contains(includedIDs, id) {
				includedIDs = append(includedIDs, id)
			}
			continue
		}
		if !trunk.TaskFile(p) {
			nonTaskChanged = append(nonTaskChanged, p)
		}
	}
	slices.Sort(includedIDs)

	// Re-enforce anti-tamper protection on the assembled batch commit: every
	// protected file modified by the batch must be explicitly authorized by at
	// least one included task.
	if protected := gate.CheckProtected(nonTaskChanged, v.gates, v.pluginProtectedGlobs...); len(protected) > 0 {
		var unauth []string
		for _, pf := range protected {
			authorized := false
			for _, id := range includedIDs {
				if tk, open := v.graph.Task(id); open && len(unauthorizedProtected(tk, []string{pf.Path}, v.gates, v.pluginProtectedGlobs...)) == 0 {
					authorized = true
					break
				}
			}
			if !authorized {
				unauth = append(unauth, pf.String())
			}
		}
		if len(unauth) > 0 {
			return fmt.Errorf("batch modifies unauthorized protected files: %s", strings.Join(unauth, ", "))
		}
	}

	batchCodeTree, _ := r.cachedNonTaskTreeHash(ctx, gitRepo, batchCommit)
	hasFullCmd := strings.TrimSpace(v.control.Gates.Full) != ""
	fullKey := ""
	fullCached := false
	var fullRes gate.Result
	if hasFullCmd && batchCodeTree != "" {
		fullKey = fullGateReceiptKey(batchCodeTree, v.control.Gates.Full, v.control.Setup, receiptEnvHash(os.Environ()))
		if cached, ok := r.lookupFullGateReceipt(fullKey); ok && cached.Outcome == gate.Passed {
			fullRes = cached
			fullCached = true
		}
	}

	type taskMilestones struct {
		tk            task.Task
		trunkChecks   []trunk.File
		hasAcceptGate bool
		receiptKey    string
	}
	var (
		milestonesToRun []taskMilestones
		acceptGates     []string
		inMilestone     = map[string]bool{}
	)
	for _, id := range includedIDs {
		tk, open := v.graph.Task(id)
		if !open {
			continue
		}
		hasAcceptCheck := false
		hasAcceptGate := false
		for _, a := range tk.Accept {
			if a.Check != "" {
				hasAcceptCheck = true
			}
			if a.Gate != "" {
				hasAcceptGate = true
				if !slices.Contains(acceptGates, a.Gate) {
					acceptGates = append(acceptGates, a.Gate)
				}
			}
		}
		if !hasAcceptCheck && !hasAcceptGate {
			continue
		}
		mKey := ""
		if hasAcceptCheck && !hasAcceptGate && batchCodeTree != "" {
			mKey = milestoneReceiptKey(batchCodeTree, id, tk.Accept, v.Blobs[id].Checks, v.control.Setup)
			if _, ok := r.lookupMilestoneReceipt(mKey); ok {
				continue
			}
		}
		var trunkChecks []trunk.File
		if v.Blobs[id].Checks != "" {
			trunkChecks, err = tr.Files(ctx, parent, tasksDir+id+"/checks")
			if err != nil {
				return fmt.Errorf("read checks for %s: %w", id, err)
			}
		}
		for _, a := range tk.Accept {
			if a.Gate != "" {
				inMilestone[a.Gate] = true
			}
		}
		milestonesToRun = append(milestonesToRun, taskMilestones{
			tk:            tk,
			trunkChecks:   trunkChecks,
			hasAcceptGate: hasAcceptGate,
			receiptKey:    mKey,
		})
	}

	var extraBlocking []gate.Gate
	for _, g := range applicableBlockingGates(v.gates, nonTaskChanged, acceptGates) {
		if g.Cmd == "" || inMilestone[g.Name] {
			continue
		}
		extraBlocking = append(extraBlocking, g)
	}

	needFull := hasFullCmd && !fullCached
	if len(milestonesToRun) == 0 && len(extraBlocking) == 0 && !needFull {
		return nil
	}

	logsDir := filepath.Join(r.dir, "batch-verify", fmt.Sprintf("%d", r.Now().UnixNano()))
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return err
	}
	runner := r.gateRunner()
	j := &job{Repo: r, trunk: tr, view: v}

	// Run applicable blocking trunk gates and [gates].full first so any
	// included task's [[accept]] check identical to [gates].full can reuse the
	// passing full result instead of executing [gates].full N+1 times.
	if len(extraBlocking) > 0 || needFull {
		var batchEntries []trunk.Entry
		if len(extraBlocking) > 0 {
			batchEntries, _ = tr.Entries(ctx, batchCommit)
		}
		gErr := j.inCleanCheckout(ctx, batchCommit, v.control.Setup, filepath.Join(logsDir, "setup-gates.log"), func(c gate.Checkout) error {
			for _, g := range extraBlocking {
				resKey := computeGateResultKey(ctx, runner, c, g, batchEntries, v.control.Setup, filepath.Join(logsDir, "versions-"+g.Name+".log"))
				if resKey != "" {
					if _, ok := r.lookupGateResult(resKey); ok {
						continue
					}
				}
				logPath := filepath.Join(logsDir, "gate-"+g.Name+".log")
				res, rerr := gate.Run(ctx, runner, c, g, logPath)
				if rerr != nil {
					return rerr
				}
				r.RecordGateOutcome(g, resKey, res.Outcome, parent)
				if res.Outcome != gate.Passed {
					return fmt.Errorf("blocking gate %s (%q) %s: %s", g.Name, g.Rule, res.Outcome, res.Why)
				}
				r.saveGateResult(resKey, res)
			}
			if needFull {
				logPath := filepath.Join(logsDir, "tier-full.log")
				res, rerr := runFullGateCmd(ctx, runner, c, v.control.Gates.Full, logPath)
				if rerr != nil {
					return rerr
				}
				if res.Outcome != gate.Passed {
					return fmt.Errorf("gate full (%q) %s: %s", v.control.Gates.Full, res.Outcome, res.Why)
				}
				fullRes = res
				fullCached = true
				if fullKey != "" {
					r.saveFullGateReceipt(fullKey, batchCodeTree, res)
				}
			}
			return nil
		})
		if gErr != nil {
			return gErr
		}
	}

	for _, tm := range milestonesToRun {
		runTask := tm.tk
		var matchedIndices map[int]bool
		needCheckout := true
		if fullCached && fullRes.Outcome == gate.Passed {
			filtered, matched, hasRemaining := filterFullMatchingAccepts(tm.tk, v.control.Gates.Full, v.gates)
			if len(matched) > 0 {
				runTask = filtered
				matchedIndices = matched
				needCheckout = hasRemaining
			}
		}
		var runRes []gate.MilestoneResult
		if needCheckout {
			mErr := j.inCleanCheckout(ctx, batchCommit, v.control.Setup, filepath.Join(logsDir, "setup-milestones-"+tm.tk.ID+".log"), func(c gate.Checkout) error {
				var runErr error
				runRes, runErr = gate.RunMilestonesWithTiers(ctx, runner, c, runTask, tm.trunkChecks, v.gates, v.control.Gates, nonTaskChanged, filepath.Join(logsDir, "milestones-"+tm.tk.ID))
				return runErr
			})
			if mErr != nil {
				return mErr
			}
		}
		var mRes []gate.MilestoneResult
		if len(matchedIndices) > 0 {
			mRes = mergeDedupedMilestones(tm.tk, runRes, matchedIndices, fullRes)
		} else {
			mRes = runRes
		}
		for _, mr := range mRes {
			if mr.Result.Outcome != gate.Passed {
				return fmt.Errorf("task %s milestone %q %s: %s", tm.tk.ID, mr.Rule, mr.Result.Outcome, mr.Result.Why)
			}
		}
		if tm.receiptKey != "" && !tm.hasAcceptGate && allMilestonesPassed(mRes) {
			r.saveMilestoneReceipt(tm.receiptKey, batchCodeTree, mRes)
		}
	}
	return nil
}

type batchLandItem struct {
	record lifecycle.Record
	effect lifecycle.Effect
	cand   land.Candidate
}

func (s *server) startBatchLand(bs batchSubmitter, group []lifecycle.Record) {
	var items []batchLandItem
	for _, r := range group {
		if r.Candidate == nil || r.Candidate.Commit == "" {
			continue
		}
		t, open := s.view.graph.Task(r.Task)
		if !open {
			continue
		}
		res, ok := s.apply(r.Task, lifecycle.Complete{Allowed: true, ProofCurrent: true, Part: ""})
		if !ok || res.Record.State != lifecycle.Merging {
			continue
		}
		begRes, begOK := s.apply(r.Task, lifecycle.Begin{Kind: lifecycle.Land})
		begun, asked := begRes.Record.Effect(lifecycle.Land)
		if !begOK || !asked {
			continue
		}
		body := ""
		if kept, kerr := s.keptClaim(begRes.Record); kerr == nil {
			rep, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
			body = land.Describe(t, begRes.Record.Accepted, rep)
		}
		items = append(items, batchLandItem{
			record: begRes.Record,
			effect: begun,
			cand: land.Candidate{
				ID:     r.Task,
				Commit: r.Candidate.Commit,
				Title:  t.Title,
				Body:   body,
			},
		})
	}
	if len(items) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(s.ctx)
	for _, it := range items {
		s.runs[line{task: it.record.Task, candidate: true}] = &run{
			effect: lifecycle.Land,
			number: it.effect.Run,
			cancel: cancel,
			batch:  true,
		}
	}
	s.batchBusy = true
	v := s.view
	customVerify := s.customBatchVerify
	s.beside(func() func() {
		s.runBatchLand(ctx, bs, items, v, customVerify)
		return func() {
			cancel()
			s.batchBusy = false
			for _, it := range items {
				delete(s.runs, line{task: it.record.Task, candidate: true})
			}
			s.looks.server.next = time.Time{}
		}
	})
}

func (s *server) runBatchLand(ctx context.Context, bs batchSubmitter, items []batchLandItem, v *view, customVerify bool) {
	cands := make([]land.Candidate, len(items))
	for i, it := range items {
		cands[i] = it.cand
	}
	limited, cancel := s.within(ctx, s.Limits.ServerRun)
	defer cancel()

	res, err := bs.SubmitBatch(limited, cands)
	if len(res.Landed) > 0 && ctx.Err() == nil {
		fetchCtx, fetchCancel := s.within(ctx, s.Limits.Look)
		_ = s.trunk.Fetch(fetchCtx)
		fetchCancel()
	}
	if ctx.Err() != nil {
		return
	}

	applyItem := func(id string, c lifecycle.Change) {
		j := &job{Repo: s.Repo, trunk: s.trunk, view: v, record: lifecycle.Record{Task: id}}
		_, _ = j.apply(c)
	}

	for _, it := range items {
		co, decided := res.Outcomes[it.cand.ID]
		// When SubmitBatch returns an error before deciding this candidate,
		// BatchBackend.finalize populates a placeholder OutcomePending with
		// empty Detail and nil Err. Route those through the error path so
		// push refusals/errors emit EventPublishFail instead of looping.
		if !decided || (err != nil && co.Outcome == land.OutcomePending && co.Detail == "" && co.Err == nil) {
			if errors.Is(err, trunk.ErrMoved) {
				applyItem(it.record.Task, lifecycle.Input{Event: lifecycle.EventMainMoved, Run: it.effect.Run})
			} else if err != nil {
				applyItem(it.record.Task, lifecycle.Input{
					Event:    lifecycle.EventPublishFail,
					Run:      it.effect.Run,
					Text:     fmt.Sprintf("batch land %s: %v", it.cand.ID, err),
					NoAnswer: noAnswer(limited, err),
				})
			}
			continue
		}
		switch co.Outcome {
		case land.OutcomeLanded:
			// Trunk now has the closing line; next pass closes the task as done.
		case land.OutcomeMoved, land.OutcomePending:
			// Trunk moved or candidate was deferred (conflict / stale task folder /
			// batch limit): return cleanly to Checking so it rebases or reports
			// conflicts on the latest trunk.
			applyItem(it.record.Task, lifecycle.Input{Event: lifecycle.EventMainMoved, Run: it.effect.Run})
		case land.OutcomeRejected:
			if customVerify {
				applyItem(it.record.Task, lifecycle.Input{
					Event:    lifecycle.EventPublishFail,
					Run:      it.effect.Run,
					Text:     cmp.Or(co.Detail, "landing backend rejected the candidate"),
					NoAnswer: false,
				})
			} else {
				// Re-enter Checking so j.check produces the full structured
				// rounds.Round + broken-main check + builder failure report.
				applyItem(it.record.Task, lifecycle.Input{Event: lifecycle.EventMainMoved, Run: it.effect.Run})
			}
		}
	}
}

// landPriority computes the landing queue tier and Tier-2 effective score for
// task id: Tier 0 = TrunkRepair, Tier 1 = PriorityUrgent, Tier 2 = high/normal
// scored by base priority + wait-time aging boost.
func (s *server) landPriority(id string) (tier int, score int) {
	t, ok := s.view.graph.Task(id)
	if !ok {
		return 2, 0
	}
	if t.TrunkRepair {
		return 0, 0
	}
	if t.Priority == task.PriorityUrgent {
		return 1, 0
	}
	now := s.now
	if now.IsZero() {
		now = s.Now()
	}
	var queuedAt time.Time
	if s.view.taskMeta != nil {
		queuedAt = s.view.taskMeta[id].QueuedAt
	}
	score, _ = task.EffectiveScore(t.Priority, queuedAt, now, s.view.control.Schedule.AgingWindow)
	return 2, score
}

// followLanes assigns landing lanes in priority + arrival order to allowed merge_ready
// tasks, releases lanes from tasks that lost permission, and steps completion
// transitions (merge_ready -> merging when proof & attempt are current, else
// merge_ready -> checking). When a batch-capable backend is configured with
// batch_size > 1 and 2+ disjoint candidates are ready, they are submitted
// together behind a single verification pass.
func (s *server) followLanes(records []lifecycle.Record) {
	if s.backend == nil {
		return
	}
	landActive := s.hasActiveLand() || anyRecordInMerging(records)
	if s.batchSizeFromControl && !landActive {
		if bb, ok := s.backend.(*land.BatchBackend); ok && s.view != nil && s.view.control.Land.BatchSize > 0 {
			bb.SetBatchSize(s.view.control.Land.BatchSize)
		}
	}
	lanes := s.effectiveLanes()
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

	// Phase B: sort allowed merge_ready tasks by priority tier (TrunkRepair,
	// Urgent, then effective priority score = base + aging boost), breaking
	// ties by arrival order (MergeReadyAt asc, then Task ID asc), and grant
	// free lanes.
	slices.SortFunc(candidates, func(a, b lifecycle.Record) int {
		ta, sa := s.landPriority(a.Task)
		tb, sb := s.landPriority(b.Task)
		if c := cmp.Compare(ta, tb); c != 0 {
			return c
		}
		if ta == 2 {
			if c := cmp.Compare(sb, sa); c != 0 {
				return c
			}
		}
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

	fullCmd := strings.TrimSpace(s.view.control.Gates.Full)
	trunkGit := &gitx.Repo{Root: s.trunk.Dir()}

	bs, isBatch := s.backend.(batchSubmitter)
	_, isBatchBackend := s.backend.(*land.BatchBackend)
	if isBatch && lanes > 1 && !landActive {
		var batchEligible []lifecycle.Record
		for _, r := range candidates {
			if !r.Lane || r.LandingPart != "" || landPartByTask[r.Task] != "" || r.Candidate == nil || r.Candidate.Commit == "" {
				continue
			}
			if r.Candidate.BrokenMainRepair {
				continue
			}
			attemptCurrent := r.Candidate.Attempt == r.Attempt && (r.Nonce == "" || r.Candidate.Nonce == r.Nonce)
			gatesOK := !s.relevantGatesChanged(r)
			noConflict := true
			if r.Candidate.Base != s.view.Commit {
				m, hasMerge := s.merges[r.Candidate.Commit]
				noConflict = hasMerge && !m.Conflict && m.Err() == nil
			}
			// Non-BatchBackend custom batchSubmitters do not run verifyBatchCommit,
			// so require a passing [gates].full receipt before batching them.
			fullOK := true
			if !isBatchBackend && fullCmd != "" {
				fullOK = s.hasFullGateReceipt(s.ctx, trunkGit, r.Candidate.Commit, fullCmd, s.view.control.Setup)
			}
			if attemptCurrent && gatesOK && noConflict && fullOK && !s.candidateTouchesProtectedOrGates(r) {
				batchEligible = append(batchEligible, r)
			}
		}
		if len(batchEligible) >= 2 {
			group := batchEligible[:min(len(batchEligible), lanes)]
			s.startBatchLand(bs, group)
			return
		}
	}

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
		// changed, whose [gates].full receipt is missing, or whose review is stale.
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
		fullGateOK := true
		if fullCmd != "" && !r.Candidate.BrokenMainRepair {
			fullGateOK = s.hasFullGateReceipt(s.ctx, trunkGit, r.Candidate.Commit, fullCmd, s.view.control.Setup)
		}
		proofCurrent := attemptCurrent && gatesOK && noConflict && fullGateOK && s.backend.Current(proof, base)
		if isBatch && proofCurrent && landActive {
			continue
		}
		res, ok := s.apply(r.Task, lifecycle.Complete{Allowed: true, ProofCurrent: proofCurrent, Part: landPart})
		if ok && res.Record.State == lifecycle.Merging {
			landActive = true
		}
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
	_, isBatchBackend := j.backend.(*land.BatchBackend)
	switch outcome {
	case land.OutcomeLanded:
		return nil // trunk now has the closing line; next pass closes as done
	case land.OutcomeMoved:
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
	case land.OutcomeRejected:
		if isBatchBackend && !j.customBatchVerify {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
		return []lifecycle.Change{lifecycle.Input{
			Event:    lifecycle.EventPublishFail,
			Run:      j.effect.Run,
			Text:     cmp.Or(detail, "landing backend rejected the candidate"),
			NoAnswer: false,
		}}
	case land.OutcomePending:
	}

	err = j.outside("submit to backend", func() error {
		// Single-task fast-path for default BatchBackend: when the candidate was
		// already built and verified on the exact current trunk tip (including
		// any configured [gates].full receipt) and no custom VerifyFunc was
		// supplied, push directly without a redundant Verify pass.
		if isBatchBackend && !j.customBatchVerify && j.singleTaskAlreadyVerified(limited, j.trunk, j.view, j.record) {
			return (land.Direct{Trunk: j.trunk}).Submit(limited, cand)
		}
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
	outAfter, detailAfter, lerr := j.backend.Lookup(checkCtx, cand)
	checkCancel()
	if lerr == nil {
		if outAfter == land.OutcomeLanded {
			return nil
		}
		if outAfter == land.OutcomeMoved {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
		if outAfter == land.OutcomeRejected {
			if isBatchBackend && !j.customBatchVerify {
				return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
			}
			return []lifecycle.Change{lifecycle.Input{
				Event:    lifecycle.EventPublishFail,
				Run:      j.effect.Run,
				Text:     cmp.Or(detailAfter, fmt.Sprintf("land %s: %v", id, err)),
				NoAnswer: false,
			}}
		}
	}
	if errors.Is(err, trunk.ErrMoved) {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
	}
	if isBatchBackend && !j.customBatchVerify {
		var conflict *trunk.ConflictError
		if errors.As(err, &conflict) || errors.Is(err, trunk.ErrMissing) || errors.Is(err, trunk.ErrUnrelated) ||
			strings.Contains(err.Error(), fmt.Sprintf("land: candidate %s deferred:", id)) {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventMainMoved, Run: j.effect.Run}}
		}
	}
	return []lifecycle.Change{lifecycle.Input{
		Event:    lifecycle.EventPublishFail,
		Run:      j.effect.Run,
		Text:     fmt.Sprintf("land %s: %v", id, err),
		NoAnswer: noAnswer(limited, err),
	}}
}
