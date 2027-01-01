package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// acquireHeavyGateSlot acquires a host-scoped heavy-gate slot before starting
// the execution timeout for full-tier gates. Tests may override it.
var acquireHeavyGateSlot = jobs.AcquireGateSlot

// budgetGateRunner wraps a gate.Runner so every gate subprocess receives
// SPINDLE_TASK_PRIORITY and SPINDLE_WORKERS from budget.
type budgetGateRunner struct {
	inner  gate.Runner
	budget jobs.Budget
}

func (b budgetGateRunner) Run(ctx context.Context, c gate.Command) (gate.Exit, error) {
	c.Env = jobs.ApplyEnv(c.Env, b.budget)
	return b.inner.Run(ctx, c)
}

func withGateBudget(r gate.Runner, b jobs.Budget) gate.Runner {
	return budgetGateRunner{inner: r, budget: b.Normalize()}
}

func (r *Repo) gateRunner() gate.Runner {
	if r.GateRunner != nil {
		return r.GateRunner
	}
	return gate.Shell{}
}

func hasBlockingGate(gates []gate.Gate) bool {
	return slices.ContainsFunc(gates, func(g gate.Gate) bool { return g.Blocks == gate.Yes })
}

// blockingGatesKey fingerprints the blocking gates on trunk, including the git
// OIDs of files matched by each gate's owns globs, so serve detects both
// gate.toml changes and checker script edits.
func blockingGatesKey(gates []gate.Gate, entries []trunk.Entry) string {
	var blocking []gate.Gate
	for _, g := range gates {
		if g.Blocks == gate.Yes {
			blocking = append(blocking, g)
		}
	}
	if len(blocking) == 0 {
		return ""
	}
	slices.SortFunc(blocking, func(a, b gate.Gate) int { return strings.Compare(a.Name, b.Name) })
	h := sha256.New()
	for _, g := range blocking {
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%v|%v|%v\n",
			g.Name, g.Rule, g.Cmd, g.Versions, g.Budget, g.When, g.Inputs, g.Owns, g.Env)
		for _, e := range entries {
			if slices.ContainsFunc(g.Owns, func(glob string) bool { return task.Matches(glob, e.Path) }) {
				fmt.Fprintf(h, "own:%s:%s:%s\n", e.Path, e.Mode, e.OID)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// applicableBlockingGates filters gates to blocking gates matching changed
// paths or explicitly named in acceptGates.
func applicableBlockingGates(gates []gate.Gate, changed []string, acceptGates []string) []gate.Gate {
	selected := gate.Select(gates, changed, true)
	seen := map[string]bool{}
	var out []gate.Gate
	for _, g := range selected {
		if g.Blocks == gate.Yes {
			seen[g.Name] = true
			out = append(out, g)
		}
	}
	for _, g := range gates {
		if g.Blocks == gate.Yes && !seen[g.Name] && slices.Contains(acceptGates, g.Name) {
			seen[g.Name] = true
			out = append(out, g)
		}
	}
	return out
}

// changedGateRules returns the gate and question-gate rules whose definition or
// blocking status changed (or that were removed/withdrawn) between before and after.
func changedGateRules(before, after []gate.Gate) []rounds.Rule {
	afterMap := map[string]gate.Gate{}
	for _, g := range after {
		afterMap[g.Name] = g
	}
	var out []rounds.Rule
	for _, bg := range before {
		ag, ok := afterMap[bg.Name]
		changed := !ok || ag.Blocks != bg.Blocks || ag.Rule != bg.Rule || ag.Cmd != bg.Cmd || ag.Question != bg.Question ||
			!slices.Equal(ag.Inputs, bg.Inputs) || !slices.Equal(ag.Owns, bg.Owns)
		if !changed {
			continue
		}
		if bg.Question != "" || (ok && ag.Question != "") {
			out = append(out, rounds.Rule{Kind: rounds.Question, Name: "gate/" + bg.Name})
		} else {
			out = append(out, rounds.Rule{Kind: rounds.Gate, Name: bg.Name})
		}
	}
	return out
}

// changedSpecRules returns the task accept check, gate, and question rules that
// changed between the task files the agent was told about (r.Told) and now.
func (s *server) changedSpecRules(r lifecycle.Record, now lifecycle.Blobs) []rounds.Rule {
	var oldTask task.Task
	var hasOld bool
	if s.prevGraph != nil {
		oldTask, hasOld = s.prevGraph.Task(r.Task)
	}
	if !hasOld && r.Told.Task != "" {
		if data, err := s.git().Run(s.ctx, nil, "cat-file", "blob", r.Told.Task); err == nil {
			oldTask, _ = task.Parse(task.Folder{Dir: tasksDir + r.Task, TOML: data, HasSpec: true})
			hasOld = true
		}
	}
	newTask, hasNew := s.view.graph.Task(r.Task)
	if !hasOld {
		oldTask = newTask
		hasOld = hasNew
	}
	if !hasOld {
		return nil
	}
	newChecks := map[string]string{}
	newGates := map[string]bool{}
	newQuestions := map[string]task.Accept{}
	if hasNew {
		for i, a := range newTask.Accept {
			if a.Check != "" {
				newChecks[a.Rule] = a.Check
			}
			if a.Gate != "" {
				newGates[a.Gate] = true
			}
			if a.Question != "" {
				newQuestions[fmt.Sprintf("accept/%d", i+1)] = a
			}
		}
	}
	var out []rounds.Rule
	add := func(rule rounds.Rule) {
		if !slices.Contains(out, rule) {
			out = append(out, rule)
		}
	}
	checksTreeChanged := r.Told.Checks != now.Checks
	for i, a := range oldTask.Accept {
		if a.Check != "" {
			if cmd, ok := newChecks[a.Rule]; !ok || cmd != a.Check || checksTreeChanged {
				add(rounds.Rule{Kind: rounds.Check, Name: a.Rule})
			}
		}
		if a.Gate != "" {
			if !newGates[a.Gate] {
				add(rounds.Rule{Kind: rounds.Gate, Name: a.Gate})
			}
		}
		if a.Question != "" {
			qName := fmt.Sprintf("accept/%d", i+1)
			if na, ok := newQuestions[qName]; !ok || na.Rule != a.Rule || na.Question != a.Question {
				add(rounds.Rule{Kind: rounds.Question, Name: qName})
			}
		}
	}
	return out
}

// onlyTaskFilesChanged reports whether every path changed between base and tip
// is a task/closing file (docs/spindle/tasks/... or docs/spindle/closed/...).
// Per spec, adding, cancelling, or closing tasks never restarts running gates.
func (s *server) onlyTaskFilesChanged(base, tip string) bool {
	if base == "" || tip == "" || base == tip {
		return true
	}
	k := taskOnlyLookup{base: base, tip: tip}
	if s.taskOnlyCache != nil {
		s.taskOnlyCache.mu.Lock()
		if v, ok := s.taskOnlyCache.byKey[k]; ok {
			s.taskOnlyCache.mu.Unlock()
			return v
		}
		s.taskOnlyCache.mu.Unlock()
	}
	out, err := s.git().Run(s.ctx, nil, "diff-tree", "-r", "--name-only", "-z", base, tip)
	if err != nil {
		return false
	}
	onlyTasks := true
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		if !trunk.TaskFile(p) {
			onlyTasks = false
			break
		}
	}
	if s.taskOnlyCache != nil {
		s.taskOnlyCache.mu.Lock()
		if _, exists := s.taskOnlyCache.byKey[k]; !exists {
			if len(s.taskOnlyCache.order) >= maxTaskOnlyCacheEntries {
				evict := s.taskOnlyCache.order[0]
				s.taskOnlyCache.order = s.taskOnlyCache.order[1:]
				delete(s.taskOnlyCache.byKey, evict)
			}
			s.taskOnlyCache.order = append(s.taskOnlyCache.order, k)
		}
		s.taskOnlyCache.byKey[k] = onlyTasks
		s.taskOnlyCache.mu.Unlock()
	}
	return onlyTasks
}

// followGates emits main_moved and gates_changed when trunk moves or blocking
// gates applying to a candidate change.
func (s *server) followGates(r lifecycle.Record) lifecycle.Record {
	switch r.State {
	case lifecycle.Checking:
		if r.Candidate != nil && r.Candidate.Base != "" && r.Candidate.Base != s.view.Commit {
			if !s.onlyTaskFilesChanged(r.Candidate.Base, s.view.Commit) {
				// Preserve mid-flight pre-review checks when trunk moves cleanly
				// without conflicting or changing relevant blocking gates so
				// review starts promptly (v0.1.2 hunk-hash review preservation
				// keeps the review valid across clean rebases). Post-review
				// landing rechecks, conflicts, gate changes, or PR-only mode
				// without a landing backend still restart via EventMainMoved.
				hasEndReviewer := true
				if tk, open := s.view.graph.Task(r.Task); open {
					if bp, err := s.view.control.profile(tk.Profile); err == nil && bp.Executor == "small" && bp.Reviewer == "" {
						hasEndReviewer = false
					}
				}
				preReviewCheck := !r.Lane && r.LandingPart == "" && !s.disableReview && s.backend != nil && hasEndReviewer && (r.Review == nil || !r.Review.Passed)
				mustRestart := !preReviewCheck || s.relevantGatesChanged(r)
				if !mustRestart {
					hasMergeInfo := false
					if r.Accepted != "" {
						if m, ok := s.merges[r.Accepted]; ok {
							hasMergeInfo = true
							if m.Conflict || m.Err() != nil {
								mustRestart = true
							}
						}
					}
					if !mustRestart && r.Candidate.Commit != "" {
						if m, ok := s.merges[r.Candidate.Commit]; ok {
							hasMergeInfo = true
							if m.Conflict || m.Err() != nil {
								mustRestart = true
							}
						}
					}
					if !hasMergeInfo {
						mustRestart = true // fail closed when merge status is unavailable
					}
				}
				if mustRestart {
					return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved})
				}
			}
		}
	case lifecycle.MergeReady:
		if r.Candidate != nil && r.Candidate.Base != "" {
			reviewKeyDrifted := false
			if r.Candidate.ReviewKey != "" {
				if rk, _, _, _, ok := s.candidateReviewInfo(r); ok && rk != r.Candidate.ReviewKey {
					reviewKeyDrifted = true
				}
			}
			if (r.Candidate.Base != s.view.Commit && s.relevantGatesChanged(r)) || s.pluginReviewStale(r) || reviewKeyDrifted {
				return s.change(r, lifecycle.Input{Event: lifecycle.EventGatesChanged, Commit: r.Candidate.Commit})
			}
		}
	case lifecycle.Blocked:
		moved := (r.BlockedCommit != "" && r.BlockedCommit != s.view.Commit) || s.trunkMoved
		if !moved {
			return r
		}
		if r.BlockedBy == lifecycle.EventMainBroken {
			if r.BlockedCommit != "" && s.onlyTaskFilesChanged(r.BlockedCommit, s.view.Commit) {
				return r
			}
			return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved})
		}
		if r.BlockedBy == lifecycle.EventGatesFailed || r.BlockedBy == lifecycle.EventFindings {
			prev := s.prevGates
			if prev == nil && r.BlockedCommit != "" {
				if cached, err := s.loadTrunkGates(s.ctx, s.trunk, r.BlockedCommit); err == nil {
					prev = cached.gates
				}
			}
			changed := changedGateRules(prev, s.view.gates)
			return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved, ChangedRules: changed})
		}
	case lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Reviewing, lifecycle.Merging, lifecycle.Done, lifecycle.Cancelled:
	}
	return r
}

// pluginReviewStale reports whether a MergeReady task now requires end review
// for newly added or updated plugin review questions that its current review
// has not answered. Returns false immediately with zero overhead when no
// plugins are configured.
func (s *server) pluginReviewStale(r lifecycle.Record) bool {
	if s.view == nil || len(s.view.control.Plugins.Dirs) == 0 || s.disableReview {
		return false
	}
	t, open := s.view.graph.Task(r.Task)
	if !open {
		return false
	}
	bp, err := s.view.control.profile(t.Profile)
	if err != nil || (bp.Executor == "small" && bp.Reviewer == "") {
		return false
	}
	_, stats, _, _, ok := s.candidateReviewInfo(r)
	if !ok {
		return false
	}
	nonPartPaths := nonClosingPaths(nonPartDiffStats(t, stats))
	if len(nonPartPaths) == 0 {
		return false
	}
	pluginQs := s.pluginReviewQuestions(s.ctx, s.view, nonPartPaths)
	if len(pluginQs) == 0 {
		return false
	}
	if r.Review == nil || !r.Review.Passed {
		return true
	}
	return !r.Review.Report.Passed(pluginQs)
}

// relevantGatesChanged reports whether the blocking gates (or their owns
// scripts) that apply to r's candidate differ between r.Candidate.Base and
// s.view.Commit. Unrelated blocking gates do not restart MergeReady tasks.
func (s *server) relevantGatesChanged(r lifecycle.Record) bool {
	if s.view.gateKey == s.gateKeyAt(r.Candidate.Base) {
		return false
	}
	// Determine the files changed by this candidate and its accept.gate names.
	var changed []string
	if m, ok := s.merges[r.Candidate.Commit]; ok {
		changed = m.Changed
	} else if r.Accepted != "" {
		if m, ok := s.merges[r.Accepted]; ok {
			changed = m.Changed
		}
	}
	if len(changed) == 0 && r.Accepted != "" {
		if ms, err := s.trunk.Merges(s.ctx, s.view.Commit, []string{r.Accepted}); err == nil && len(ms) > 0 {
			changed = ms[0].Changed
		}
	}
	var acceptGates []string
	if tk, ok := s.view.graph.Task(r.Task); ok {
		for _, a := range tk.Accept {
			if a.Gate != "" {
				acceptGates = append(acceptGates, a.Gate)
			}
		}
	}
	cached, err := s.loadTrunkGates(s.ctx, s.trunk, r.Candidate.Base)
	if err != nil {
		return true // fail closed on load error
	}
	before := applicableBlockingGates(cached.gates, changed, acceptGates)
	after := applicableBlockingGates(s.view.gates, changed, acceptGates)
	return blockingGatesKey(before, cached.entries) != blockingGatesKey(after, s.view.gateEntries)
}

func (s *server) gateKeyAt(commit string) string {
	if commit == "" {
		return ""
	}
	if key, ok := s.gateKeys[commit]; ok {
		return key
	}
	if s.view.gateKey == "" && len(s.prevGates) == 0 {
		s.gateKeys[commit] = ""
		return ""
	}
	cached, err := s.loadTrunkGates(s.ctx, s.trunk, commit)
	if err != nil {
		return "" // fail closed: mismatch triggers re-check
	}
	s.gateKeys[commit] = cached.gateKey
	return cached.gateKey
}

// check runs the checking stage for a candidate: builds the candidate if
// needed, verifies no protected files or blocking trunk gates were tampered
// with, runs milestone checks (using trunk's checks and trunk's gates),
// applicable trunk gates, and [gates].full in clean checkouts, compares failed
// trunk gates against trunk for broken-main detection, and emits gates_passed,
// gates_failed (with rounds.Round), gate_error, main_broken, or conflict.
func (j *job) check(ctx context.Context) []lifecycle.Change {
	id := j.record.Task
	v := j.view
	t, open := v.graph.Task(id)
	if !open {
		if v.closed[id] != "" {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}}
	}

	// Fail closed if trunk has malformed gates.
	if len(v.gateProblems) > 0 {
		var lines []string
		for _, p := range v.gateProblems {
			lines = append(lines, p.Error())
		}
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventGateError,
			Run:   j.effect.Run,
			Text:  "malformed gates on trunk:\n" + strings.Join(lines, "\n"),
		}}
	}

	hasAcceptGate := slices.ContainsFunc(t.Accept, func(a task.Accept) bool { return a.Gate != "" })
	hasChecksDir := v.Blobs[id].Checks != ""
	hasAcceptCheck := slices.ContainsFunc(t.Accept, func(a task.Accept) bool { return a.Check != "" })
	hasFullCmd := strings.TrimSpace(v.control.Gates.Full) != ""
	if len(v.gates) == 0 && !hasAcceptGate && !hasChecksDir && !hasAcceptCheck && !hasFullCmd && j.disableReview && j.backend == nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGatesPassed, Run: j.effect.Run}}
	}

	bp, profErr := v.control.profile(t.Profile)
	if profErr != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: profErr.Error()}}
	}
	noResolve := !bp.ResolveConflicts

	// Build candidate commit on current trunk if not yet built or base moved.
	candCommit := ""
	if j.record.Candidate != nil && j.record.Candidate.Base == v.Commit && j.record.Candidate.ReviewKey != "" {
		candCommit = j.record.Candidate.Commit
		reviewKey, _, rkErr := j.cachedReviewKey(ctx, j.trunk, v, v.Commit, candCommit, id)
		if rkErr != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: rkErr.Error()}}
		}
		if reviewKey != j.record.Candidate.ReviewKey {
			res, ok := j.apply(lifecycle.Built{Run: j.effect.Run, Commit: candCommit, Base: v.Commit, ReviewKey: reviewKey})
			if !ok {
				return nil
			}
			j.record = res.Record
		}
	} else {
		kept, err := j.keptClaim(j.record)
		if err != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
		}
		report, _ := task.ParseReport("report", []byte(kept.Report), rules(t))
		body := land.Describe(t, j.record.Accepted, report)
		var commit string
		err = j.outside("build candidate", func() error {
			var cerr error
			commit, cerr = j.trunk.Candidate(ctx, v.State, trunk.Claim{
				ID: id, Commit: j.record.Accepted, Date: j.Now(), Message: t.Title + "\n\n" + body,
			})
			return cerr
		})
		if err != nil {
			var conflict *trunk.ConflictError
			if errors.As(err, &conflict) {
				text := "Trunk has moved, and your work conflicts with it. " + mergeCommand(j.trunk, trunk.Merge{ConflictFiles: conflict.Files})
				return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, NoResolveConflicts: noResolve, Text: text}}
			}
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
		}
		reviewKey, _, rkErr := j.cachedReviewKey(ctx, j.trunk, v, v.Commit, commit, id)
		if rkErr != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: rkErr.Error()}}
		}
		res, ok := j.apply(lifecycle.Built{Run: j.effect.Run, Commit: commit, Base: v.Commit, ReviewKey: reviewKey})
		if !ok {
			return nil
		}
		j.record = res.Record
		candCommit = commit
	}

	// Determine files changed by the branch compared to trunk.
	merges, err := j.trunk.Merges(ctx, v.Commit, []string{j.record.Accepted})
	if err != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
	}
	if merges[0].Conflict {
		text := "Trunk has moved, and your work conflicts with it. " + mergeCommand(j.trunk, merges[0])
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, NoResolveConflicts: noResolve, Text: text}}
	}
	changed := merges[0].Changed

	// Re-enforce anti-tamper protection on the candidate before executing any
	// gate or milestone check (catches newly approved gates or owns scripts).
	// Protected paths explicitly named in task.toml touches are allowed through
	// under trunk's mergepolicy type "gates" (and still cannot set blocks="yes").
	if protected := unauthorizedProtected(t, changed, v.gates, v.pluginProtectedGlobs...); len(protected) > 0 {
		var names []string
		for _, p := range protected {
			names = append(names, p.String())
		}
		rule := rounds.Rule{Kind: rounds.Gate, Name: "protected-files"}
		rd := rounds.Round{{Rule: rule, Verdict: rounds.Failed}}
		msg := fmt.Sprintf("candidate modifies protected files: %s", strings.Join(names, ", "))
		return []lifecycle.Change{lifecycle.Input{
			Event:  lifecycle.EventGatesFailed,
			Run:    j.effect.Run,
			Commit: v.Commit,
			Round:  rd,
			Text:   formatGateFailureReport(j.record, rd, []string{msg}),
		}}
	}
	type changedGatePair struct {
		trunkGate  gate.Gate
		branchGate gate.Gate
		ownsEdited []string
	}
	var modifiedGates []changedGatePair
	touchesGateOrOwns := slices.ContainsFunc(changed, func(f string) bool {
		if f == gate.Dir || strings.HasPrefix(f, gate.Dir+"/") {
			return true
		}
		for _, tg := range v.gates {
			for _, o := range tg.Owns {
				if task.Matches(o, f) {
					return true
				}
			}
		}
		return false
	})
	if touchesGateOrOwns {
		branchGates, branchFolders, parseProblems, gerr := gate.LoadFromTrunk(ctx, j.trunk, candCommit)
		if gerr != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: gerr.Error()}}
		}
		problems := append(parseProblems, checkAuthorizedBranchGates(t, v.gates, branchGates)...)
		// Per spec: a changed blocking gate is compared with its overlapping rules again.
		trunkByName := map[string]gate.Gate{}
		for _, g := range v.gates {
			trunkByName[g.Name] = g
		}
		folderByName := map[string]gate.Folder{}
		for _, f := range branchFolders {
			folderByName[f.Name] = f
		}
		for _, bg := range branchGates {
			tg, existed := trunkByName[bg.Name]
			if !existed {
				continue
			}
			folderTouched := slices.ContainsFunc(changed, func(f string) bool {
				return strings.HasPrefix(f, gate.Dir+"/"+bg.Name+"/")
			})
			var ownsEdited []string
			for _, f := range changed {
				for _, o := range tg.Owns {
					if task.Matches(o, f) && !slices.Contains(ownsEdited, f) {
						ownsEdited = append(ownsEdited, f)
					}
				}
			}
			gateChanged := folderTouched || len(ownsEdited) > 0 ||
				bg.Cmd != tg.Cmd || bg.Rule != tg.Rule || bg.Question != tg.Question ||
				bg.Versions != tg.Versions || bg.Budget != tg.Budget || bg.When != tg.When ||
				!slices.Equal(bg.Inputs, tg.Inputs) || !slices.Equal(bg.Owns, tg.Owns) || !slices.Equal(bg.Env, tg.Env)
			if !gateChanged {
				continue
			}
			if tg.Blocks == gate.Yes {
				var others []gate.Gate
				for _, og := range v.gates {
					if og.Name != bg.Name && og.Blocks == gate.Yes {
						others = append(others, og)
					}
				}
				if overlaps := gate.Overlaps(bg, others); len(overlaps) > 0 {
					if _, cprobs := gate.Comparisons(folderByName[bg.Name], overlaps); len(cprobs) > 0 {
						problems = append(problems, cprobs...)
					}
				}
			}
			modifiedGates = append(modifiedGates, changedGatePair{
				trunkGate:  tg,
				branchGate: bg,
				ownsEdited: ownsEdited,
			})
		}
		if len(problems) > 0 {
			var msgs []string
			for _, p := range problems {
				msgs = append(msgs, p.Error())
			}
			rule := rounds.Rule{Kind: rounds.Gate, Name: "protected-files"}
			rd := rounds.Round{{Rule: rule, Verdict: rounds.Failed}}
			return []lifecycle.Change{lifecycle.Input{
				Event:  lifecycle.EventGatesFailed,
				Run:    j.effect.Run,
				Commit: v.Commit,
				Round:  rd,
				Text:   formatGateFailureReport(j.record, rd, msgs),
			}}
		}
	}

	// Load trunk's version of task checks/ (builder edits on branch have no effect).
	var trunkChecks []trunk.File
	if hasChecksDir {
		trunkChecks, err = j.trunk.Files(ctx, v.Commit, tasksDir+id+"/checks")
		if err != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
		}
	}

	// Select landing gates matching changed files, excluding withdrawn gates,
	// gates already run as task accept.gate milestones, and modified existing
	// gates (which run explicitly as dual trunk+candidate below).
	selected := gate.Select(v.gates, changed, true)
	var extraGates []gate.Gate
	inMilestone := map[string]bool{}
	for _, a := range t.Accept {
		if a.Gate != "" {
			inMilestone[a.Gate] = true
		}
	}
	isModified := map[string]bool{}
	for _, mg := range modifiedGates {
		isModified[mg.trunkGate.Name] = true
	}
	for _, g := range selected {
		if g.Blocks != gate.No && !inMilestone[g.Name] && !isModified[g.Name] {
			extraGates = append(extraGates, g)
		}
	}

	logsDir := filepath.Join(j.recordsOf(id, j.record.Attempt), fmt.Sprintf("checks-%d", j.effect.Run))
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
	}
	taskBudget := jobs.DefaultBudget(jobs.NormalizePriority(string(t.Priority)))
	runner := withGateBudget(j.gateRunner(), taskBudget)

	var (
		milestoneResults  []gate.MilestoneResult
		gateResults       []gate.GateRunResult
		candEntries       []trunk.Entry
		dualNotes         []string
		tierRes           gate.Result
		tierRan           bool
		tierFromMilestone bool
		tierName          gate.Tier
		tierCmd           string
	)
	if len(extraGates) > 0 {
		candEntries, _ = j.trunk.Entries(ctx, candCommit)
	}

	// Compute tamper-proof non-task tree hash for candCommit to look up/store
	// passing milestone and [gates].full receipts.
	candCodeTree, _ := j.cachedNonTaskTreeHash(ctx, &gitx.Repo{Root: j.trunk.Dir()}, candCommit)

	milestoneKey := ""
	milestoneCached := false
	if hasAcceptCheck && !hasAcceptGate && candCodeTree != "" {
		milestoneKey = milestoneReceiptKey(candCodeTree, id, t.Accept, v.Blobs[id].Checks, v.control.Setup)
		if cached, ok := j.lookupMilestoneReceipt(milestoneKey); ok {
			milestoneResults = cached
			milestoneCached = true
		}
	}

	fullKey := ""
	fullCached := false
	if hasFullCmd && candCodeTree != "" {
		fullKey = fullGateReceiptKey(candCodeTree, v.control.Gates.Full, v.control.Setup, receiptEnvHash(os.Environ()))
		if cached, ok := j.lookupFullGateReceipt(fullKey); ok && cached.Outcome == gate.Passed {
			tierRes = cached
			tierRan = true
			tierName = gate.TierFull
			tierCmd = v.control.Gates.Full
			fullCached = true
		}
	}

	// Pre-review fast tier: when end review will run after this check (and a
	// landing backend will enforce [gates].full before landing), run
	// [gates].affected (else [gates].edited) pre-review instead of [gates].full
	// unless a passing [gates].full receipt already covers candCodeTree.
	fastTierCmd := ""
	fastTierName := gate.Tier("")
	if hasFullCmd && !fullCached && !j.record.Lane && j.record.LandingPart == "" && j.backend != nil &&
		(strings.TrimSpace(v.control.Gates.Affected) != "" || strings.TrimSpace(v.control.Gates.Edited) != "") {
		if needed, _, rerr := j.reviewNeeded(ctx, j.trunk, v, j.record, t, bp, v.Commit, candCommit, true); rerr == nil && needed {
			if aff := strings.TrimSpace(v.control.Gates.Affected); aff != "" {
				fastTierCmd = aff
				fastTierName = gate.TierAffected
			} else if ed := strings.TrimSpace(v.control.Gates.Edited); ed != "" {
				fastTierCmd = ed
				fastTierName = gate.TierEdited
			}
		}
	}
	needFullRun := hasFullCmd && !fullCached && fastTierCmd == ""

	err = j.outside("run checks", func() error {
		// Run milestones in their own clean checkout so untracked files created
		// by a milestone check cannot dirty a subsequent gate.Run checkout.
		if (hasAcceptCheck || hasAcceptGate) && !milestoneCached {
			runTask := t
			var matchedIndices map[int]bool
			needCheckout := true
			if fullCached && tierRes.Outcome == gate.Passed {
				filtered, matched, hasRemaining := filterFullMatchingAccepts(t, v.control.Gates.Full, v.gates)
				if len(matched) > 0 {
					runTask = filtered
					matchedIndices = matched
					needCheckout = hasRemaining
				}
			}
			var runResults []gate.MilestoneResult
			if needCheckout {
				mErr := j.inCleanCheckout(ctx, candCommit, v.control.Setup, filepath.Join(logsDir, "setup-milestones.log"), func(c gate.Checkout) error {
					var runErr error
					runResults, runErr = gate.RunMilestonesWithTiers(ctx, runner, c, runTask, trunkChecks, v.gates, v.control.Gates, changed, filepath.Join(logsDir, "milestones"))
					return runErr
				})
				if mErr != nil {
					return mErr
				}
			}
			if len(matchedIndices) > 0 {
				milestoneResults = mergeDedupedMilestones(t, runResults, matchedIndices, tierRes)
			} else {
				milestoneResults = runResults
			}
			// If [gates].full is scheduled to run next and a passing milestone check
			// already ran the exact same command, or an explicit accept gate = "full"
			// already ran [gates].full in this clean checkout, reuse its result so
			// [gates].full is never executed twice back-to-back. Never let a plain
			// accept check override an active pre-review fast tier (affected/edited).
			if hasFullCmd {
				var matchedFull *gate.Result
				allMatchedPassed := true
				matchedFullGate := false
				for _, mr := range milestoneResults {
					if mr.Index >= 0 && mr.Index < len(t.Accept) && acceptMatchesFullGate(t.Accept[mr.Index], v.control.Gates.Full, v.gates) {
						if mr.Kind == gate.MilestoneGate {
							matchedFullGate = true
						}
						if mr.Result.Outcome == gate.Passed {
							if matchedFull == nil {
								resCopy := mr.Result
								matchedFull = &resCopy
							}
						} else {
							if allMatchedPassed || matchedFull == nil {
								resCopy := mr.Result
								matchedFull = &resCopy
							}
							allMatchedPassed = false
						}
					}
				}
				if matchedFull != nil && ((needFullRun && allMatchedPassed) || matchedFullGate) {
					tierRes = *matchedFull
					tierRan = true
					tierFromMilestone = true
					tierName = gate.TierFull
					tierCmd = v.control.Gates.Full
					needFullRun = false
					fastTierCmd = ""
					if allMatchedPassed && tierRes.Outcome == gate.Passed && fullKey != "" {
						j.saveFullGateReceipt(fullKey, candCodeTree, tierRes)
					}
				}
			}
			// Similarly, if a pre-review fast tier (affected/edited) is scheduled
			// to run next and an accept gate = "<tier>" already ran it in this
			// checkout, reuse its result (pass OR fail) without double-running.
			if fastTierCmd != "" && fastTierName != "" && !hasNamedGate(v.gates, string(fastTierName)) {
				var matchedFast *gate.Result
				allMatchedPassed := true
				for _, mr := range milestoneResults {
					if mr.Kind == gate.MilestoneGate && mr.Gate == string(fastTierName) {
						if mr.Result.Outcome == gate.Passed {
							if matchedFast == nil {
								resCopy := mr.Result
								matchedFast = &resCopy
							}
						} else {
							if allMatchedPassed || matchedFast == nil {
								resCopy := mr.Result
								matchedFast = &resCopy
							}
							allMatchedPassed = false
						}
					}
				}
				if matchedFast != nil {
					tierRes = *matchedFast
					tierRan = true
					tierFromMilestone = true
					tierName = fastTierName
					tierCmd = fastTierCmd
					fastTierCmd = ""
				}
			}
			if milestoneKey != "" && allMilestonesPassed(milestoneResults) {
				j.saveMilestoneReceipt(milestoneKey, candCodeTree, milestoneResults)
			}
		}
		// Run unchanged trunk-selected gates, candidate versions of modified
		// gates, and [gates].full (or pre-review fast tier) in a separate clean checkout.
		if len(extraGates) > 0 || len(modifiedGates) > 0 || needFullRun || fastTierCmd != "" {
			candOutcomes := map[string]gate.Outcome{}
			gErr := j.inCleanCheckout(ctx, candCommit, v.control.Setup, filepath.Join(logsDir, "setup-gates.log"), func(c gate.Checkout) error {
				for _, g := range extraGates {
					resKey := computeGateResultKey(ctx, runner, c, g, candEntries, v.control.Setup, filepath.Join(logsDir, "versions-"+g.Name+".log"))
					if resKey != "" {
						if cachedRes, ok := j.lookupGateResult(resKey); ok {
							gateResults = append(gateResults, gate.GateRunResult{Gate: g, Result: cachedRes})
							continue
						}
					}
					logPath := filepath.Join(logsDir, "gate-"+g.Name+".log")
					res, rerr := gate.Run(ctx, runner, c, g, logPath)
					if rerr != nil {
						return rerr
					}
					if g.Blocks == gate.Yes && res.Outcome == gate.Failed {
						var flaked bool
						res, logPath, flaked, rerr = retryFailedGate(ctx, logPath, res, func(retryLog string) (gate.Result, error) {
							return gate.Run(ctx, runner, c, g, retryLog)
						})
						if rerr != nil {
							return rerr
						}
						if flaked {
							j.noteTaskGateFlake(id)
						}
					}
					j.RecordGateOutcome(g, resKey, res.Outcome, v.Commit)
					j.saveGateResult(resKey, res)
					gateResults = append(gateResults, gate.GateRunResult{Gate: g, Result: res, Log: logPath})
				}
				// Candidate versions of modified gates run against candCommit.
				for _, mg := range modifiedGates {
					if mg.branchGate.Cmd == "" {
						continue
					}
					logPath := filepath.Join(logsDir, "gate-candidate-"+mg.branchGate.Name+".log")
					res, rerr := gate.Run(ctx, runner, c, mg.branchGate, logPath)
					if rerr != nil {
						return rerr
					}
					if res.Outcome == gate.Failed {
						var flaked bool
						res, logPath, flaked, rerr = retryFailedGate(ctx, logPath, res, func(retryLog string) (gate.Result, error) {
							return gate.Run(ctx, runner, c, mg.branchGate, retryLog)
						})
						if rerr != nil {
							return rerr
						}
						if flaked {
							j.noteTaskGateFlake(id)
						}
					}
					candOutcomes[mg.branchGate.Name] = res.Outcome
					candGate := mg.branchGate
					// Candidate must always pass its own version of a changed gate.
					candGate.Blocks = gate.Yes
					gateResults = append(gateResults, gate.GateRunResult{Gate: candGate, Result: res, Log: logPath})
				}
				// Trunk versions of modified gates whose owns files were NOT edited can run here;
				// those with edited owns files run in a separate checkout with trunk's owns restored.
				for _, mg := range modifiedGates {
					if mg.trunkGate.Cmd == "" || len(mg.ownsEdited) > 0 {
						continue
					}
					logPath := filepath.Join(logsDir, "gate-trunk-"+mg.trunkGate.Name+".log")
					res, rerr := gate.Run(ctx, runner, c, mg.trunkGate, logPath)
					if rerr != nil {
						return rerr
					}
					note := fmt.Sprintf("gate %s: trunk=%s, candidate=%s", mg.trunkGate.Name, res.Outcome, candOutcomes[mg.trunkGate.Name])
					dualNotes = append(dualNotes, note)
					// Trunk version result is recorded for approval visibility; candidate version enforces pass.
					trunkInfo := mg.trunkGate
					trunkInfo.Blocks = gate.Proposed
					gateResults = append(gateResults, gate.GateRunResult{Gate: trunkInfo, Result: res, Log: logPath})
				}
				if needFullRun {
					logPath := filepath.Join(logsDir, "tier-full.log")
					var rerr error
					tierRes, rerr = runFullGateCmd(ctx, runner, c, v.control.Gates.Full, logPath)
					if rerr != nil {
						return rerr
					}
					if tierRes.Outcome == gate.Failed {
						var flaked bool
						tierRes, _, flaked, rerr = retryFailedGate(ctx, logPath, tierRes, func(retryLog string) (gate.Result, error) {
							return runFullGateCmd(ctx, runner, c, v.control.Gates.Full, retryLog)
						})
						if rerr != nil {
							return rerr
						}
						if flaked {
							j.noteTaskGateFlake(id)
						}
					}
					tierRan = true
					tierName = gate.TierFull
					tierCmd = v.control.Gates.Full
					if tierRes.Outcome == gate.Passed && fullKey != "" {
						j.saveFullGateReceipt(fullKey, candCodeTree, tierRes)
					}
				} else if fastTierCmd != "" {
					logPath := filepath.Join(logsDir, "tier-"+string(fastTierName)+".log")
					var rerr error
					tierRes, rerr = runTierGateCmd(ctx, runner, c, fastTierName, fastTierCmd, changed, logPath)
					if rerr != nil {
						return rerr
					}
					if tierRes.Outcome == gate.Failed {
						var flaked bool
						tierRes, _, flaked, rerr = retryFailedGate(ctx, logPath, tierRes, func(retryLog string) (gate.Result, error) {
							return runTierGateCmd(ctx, runner, c, fastTierName, fastTierCmd, changed, retryLog)
						})
						if rerr != nil {
							return rerr
						}
						if flaked {
							j.noteTaskGateFlake(id)
						}
					}
					tierRan = true
					tierName = fastTierName
					tierCmd = fastTierCmd
				}
				return nil
			})
			if gErr != nil {
				return gErr
			}
			// Run trunk versions of modified gates whose owns scripts were edited
			// with trunk's owns files restored so trunk's gate uses trunk's script.
			for _, mg := range modifiedGates {
				if mg.trunkGate.Cmd == "" || len(mg.ownsEdited) == 0 {
					continue
				}
				tErr := j.inCleanCheckout(ctx, candCommit, v.control.Setup, filepath.Join(logsDir, "setup-trunk-gate-"+mg.trunkGate.Name+".log"), func(c gate.Checkout) error {
					wtGit := &gitx.Repo{Root: c.Dir}
					args := append([]string{"checkout", v.Commit, "--"}, mg.ownsEdited...)
					if _, cerr := wtGit.Git(ctx, args...); cerr != nil {
						return cerr
					}
					logPath := filepath.Join(logsDir, "gate-trunk-"+mg.trunkGate.Name+".log")
					res, rerr := gate.Run(ctx, runner, c, mg.trunkGate, logPath)
					if rerr != nil {
						return rerr
					}
					dualNotes = append(dualNotes, fmt.Sprintf("gate %s: trunk=%s (restored owns), candidate=%s", mg.trunkGate.Name, res.Outcome, candOutcomes[mg.trunkGate.Name]))
					return nil
				})
				if tErr != nil {
					return tErr
				}
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
	}
	if len(dualNotes) > 0 && j.record.Candidate != nil {
		if res, ok := j.apply(lifecycle.Built{
			Run:           j.effect.Run,
			Commit:        candCommit,
			Base:          v.Commit,
			ReviewKey:     j.record.Candidate.ReviewKey,
			GateDualNotes: dualNotes,
		}); ok {
			j.record = res.Record
		}
	}

	// Evaluate results:
	// - Task accept entries (both MilestoneCheck and MilestoneGate) always block
	//   this task and are NEVER compared against trunk for broken-main.
	// - Extra trunk gates block only when Blocks == Yes; Proposed are informational.
	// - [gates].full blocks as a trunk-level landing gate.
	var (
		round            rounds.Round
		errorMsgs        []string
		failMsgs         []string
		failedTaskAccept int
		failedTrunkGates []gate.Gate
		passedTrunkGates []gate.Gate
		tierFailed       bool
		tierPassed       bool
		gateByName       = map[string]gate.Gate{}
	)
	for _, g := range v.gates {
		gateByName[g.Name] = g
	}
	for _, mr := range milestoneResults {
		rule := rounds.Rule{Kind: rounds.Check, Name: mr.Rule}
		ruleText := mr.Rule
		if mr.Kind == gate.MilestoneGate {
			rule = rounds.Rule{Kind: rounds.Gate, Name: mr.Gate}
			if g, ok := gateByName[mr.Gate]; ok && g.Rule != "" {
				ruleText = g.Rule
			}
		}
		switch mr.Result.Outcome {
		case gate.Passed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Passed})
		case gate.CouldNotRun:
			errorMsgs = append(errorMsgs, fmt.Sprintf("%s (%q) could not run: %s", rule, ruleText, mr.Result.Why))
		case gate.Failed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Failed})
			failMsgs = append(failMsgs, fmt.Sprintf("%s (%q) failed: %s", rule, ruleText, mr.Result.Why))
			failedTaskAccept++
		}
	}
	for _, gr := range gateResults {
		if gr.Gate.Blocks != gate.Yes {
			continue // proposed gates inform the reviewer and do not block
		}
		rule := rounds.Rule{Kind: rounds.Gate, Name: gr.Gate.Name}
		switch gr.Result.Outcome {
		case gate.Passed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Passed})
			passedTrunkGates = append(passedTrunkGates, gr.Gate)
		case gate.CouldNotRun:
			errorMsgs = append(errorMsgs, fmt.Sprintf("gate %s (%q) could not run: %s", gr.Gate.Name, gr.Gate.Rule, gr.Result.Why))
		case gate.Failed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Failed})
			failMsgs = append(failMsgs, fmt.Sprintf("gate %s (%q) failed: %s", gr.Gate.Name, gr.Gate.Rule, gr.Result.Why))
			failedTrunkGates = append(failedTrunkGates, gr.Gate)
		}
	}
	if tierRan {
		rule := rounds.Rule{Kind: rounds.Gate, Name: string(tierName)}
		switch tierRes.Outcome {
		case gate.Passed:
			if !tierFromMilestone {
				round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Passed})
			}
			tierPassed = true
		case gate.CouldNotRun:
			if !tierFromMilestone {
				errorMsgs = append(errorMsgs, fmt.Sprintf("gate %s (%q) could not run: %s", tierName, tierCmd, tierRes.Why))
			}
		case gate.Failed:
			if !tierFromMilestone {
				round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Failed})
				failMsgs = append(failMsgs, fmt.Sprintf("gate %s (%q) failed: %s", tierName, tierCmd, tierRes.Why))
				tierFailed = true
			}
		}
	}

	gatesPassed := func(allGatesGreen bool) []lifecycle.Change {
		// On green trunk, verify & cache proofs for applicable blocking cmd
		// gates so unproven blocking gates prevent automatic landing under
		// every merge policy (including merge = "auto"). On broken-main repair
		// (allGatesGreen == false), trunk itself fails the broken gates so
		// trunk-level proving is skipped until trunk is repaired.
		if j.backend != nil && allGatesGreen {
			prover := gate.Prover{
				Trunk:  j.trunk,
				Runner: runner,
				Setup:  v.control.Setup,
				Logs:   filepath.Join(j.dir, "gate-proofs"),
			}
			var toProve []gate.Gate
			seenProve := map[string]bool{}
			for _, g := range passedTrunkGates {
				if g.Blocks == gate.Yes && g.Cmd != "" && !seenProve[g.Name] {
					seenProve[g.Name] = true
					toProve = append(toProve, g)
				}
			}
			for _, mr := range milestoneResults {
				if mr.Kind == gate.MilestoneGate && mr.Result.Outcome == gate.Passed && !seenProve[mr.Gate] {
					if g, ok := gateByName[mr.Gate]; ok && g.Blocks == gate.Yes && g.Cmd != "" {
						seenProve[g.Name] = true
						toProve = append(toProve, g)
					}
				}
			}
			for _, g := range toProve {
				if _, ok := j.lookupCommitGateProof(v.Commit, g.Name); ok {
					continue
				}
				if g.Versions == "" {
					key := g.ProofKey(gate.Facts{Entries: v.gateEntries, Setup: v.control.Setup, Env: os.LookupEnv})
					if p, ok := j.loadCachedGateProof(key); ok {
						j.noteBlockingGateProof(v.Commit, g, p)
						continue
					}
				}
				p, perr := prover.Prove(ctx, g, v.Commit)
				if perr != nil {
					if ctx.Err() != nil {
						return nil
					}
					// Fail closed on proof errors (e.g. broken/empty versions or
					// missing plants) so unproven gates hold tasks for approval.
					p = gate.Proof{Faults: []string{perr.Error()}}
				} else if !p.Proven() && slices.ContainsFunc(p.Faults, func(f string) bool { return strings.HasPrefix(f, "on the unmodified commit") }) {
					// If g failed on unmodified trunk (e.g. this task is repairing
					// the last broken gate on trunk), verify g's proof against
					// candCommit so a legitimate repair task can still land.
					if pc, cerr := prover.Prove(ctx, g, candCommit); cerr == nil && pc.Proven() {
						p = pc
					}
				}
				j.noteBlockingGateProof(v.Commit, g, p)
			}
		}
		needed, _, rerr := j.reviewNeeded(ctx, j.trunk, v, j.record, t, bp, v.Commit, candCommit, allGatesGreen)
		if rerr != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: rerr.Error()}}
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGatesPassed, Run: j.effect.Run, ReviewNeeded: needed}}
	}

	if len(errorMsgs) > 0 {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventGateError,
			Run:   j.effect.Run,
			Text:  strings.Join(errorMsgs, "\n"),
		}}
	}

	// Measure full landing-gate duration so configured plugins can propose
	// fast tiers when no edited/affected tier is configured and runtime exceeds
	// the configured threshold.
	if len(v.control.Plugins.Dirs) > 0 &&
		strings.TrimSpace(v.control.Gates.Edited) == "" &&
		strings.TrimSpace(v.control.Gates.Affected) == "" {
		var measuredFull time.Duration
		if tierRan && tierName == gate.TierFull {
			measuredFull += tierRes.Took
		}
		for _, gr := range gateResults {
			if gr.Gate.Blocks == gate.Yes {
				measuredFull += gr.Result.Took
			}
		}
		for _, mr := range milestoneResults {
			if mr.Kind == gate.MilestoneGate {
				if g, ok := gateByName[mr.Gate]; ok && g.Blocks == gate.Yes {
					measuredFull += mr.Result.Took
				}
			}
		}
		if measuredFull > v.control.Plugins.FastTierThreshold {
			j.recordFastTierObservation(v.Commit, measuredFull)
		}
	}

	// Capture per-task check metrics (gate runs, blocking checks count, diff stats).
	gateRunsCount := len(milestoneResults) + len(gateResults)
	if tierRan && !tierFromMilestone {
		gateRunsCount++
	}
	blockingChecksCount := len(milestoneResults)
	for _, gr := range gateResults {
		if gr.Gate.Blocks == gate.Yes {
			blockingChecksCount++
		}
	}
	if tierRan && !tierFromMilestone {
		blockingChecksCount++
	}
	diffAdded, diffDeleted, diffFiles := 0, 0, 0
	if _, stats, serr := j.cachedReviewKey(ctx, j.trunk, v, v.Commit, candCommit, id); serr == nil {
		diffAdded, diffDeleted, diffFiles = sumDiffStats(stats)
	}

	if len(failMsgs) == 0 {
		j.noteCheckMetrics(id, gateRunsCount, 0, blockingChecksCount, diffAdded, diffDeleted, diffFiles)
		return gatesPassed(true)
	}

	// Broken main check (spec "Broken main"):
	// Always compare failed trunk-selected gates (and [gates].<tier>) against
	// trunk so trunk-broken gates are never blamed on the builder even in mixed
	// failure rounds. Task accept entries are never compared against trunk.
	// When a fast pre-review tier (affected/edited) fails, never pass candidate-
	// only newly added files in SPINDLE_CHANGED to trunk (which would fail on
	// trunk with "file not found" and falsely emit main_broken).
	var trunkBrokenMap map[string]bool
	checkTierFailed := tierFailed
	checkTierCmd := ""
	var checkTierChanged []string
	tierFailedOnNewOnly := false
	if tierRan {
		checkTierCmd = tierCmd
		if tierName != gate.TierFull {
			existingOnTrunk, hasNewPaths := existingPathsAtCommit(ctx, &gitx.Repo{Root: j.trunk.Dir()}, v.Commit, changed)
			if len(existingOnTrunk) == 0 {
				if tierFailed {
					checkTierFailed = false
					tierFailedOnNewOnly = true
				}
				checkTierCmd = ""
			} else {
				checkTierChanged = existingOnTrunk
				_ = hasNewPaths
			}
		}
	}
	if len(failedTrunkGates) > 0 || checkTierFailed {
		trunkStatus, err := j.checkGatesOnTrunk(ctx, v.Commit, v.control.Setup, taskBudget, failedTrunkGates, passedTrunkGates, tierName, checkTierCmd, checkTierChanged, checkTierFailed, tierPassed, filepath.Join(logsDir, "trunk"))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
		}
		if len(trunkStatus.couldNotRun) > 0 {
			return []lifecycle.Change{lifecycle.Input{
				Event: lifecycle.EventGateError,
				Run:   j.effect.Run,
				Text:  strings.Join(trunkStatus.couldNotRun, "\n"),
			}}
		}
		if tierFailedOnNewOnly {
			trunkStatus.allFailedOnTrunk = false
		}
		trunkBrokenMap = trunkStatus.failedOnTrunk
		for name := range trunkStatus.failedOnTrunk {
			j.recordUpkeepTrigger(upkeepTrigger{
				Kind:   UpkeepTrunkBroken,
				Gate:   name,
				Commit: v.Commit,
				Detail: fmt.Sprintf("blocking gate %q failed on trunk commit %s", name, shortCommit(v.Commit)),
			})
		}
		for _, g := range failedTrunkGates {
			if !trunkStatus.failedOnTrunk[g.Name] {
				j.clearUpkeepTrigger(UpkeepTrunkBroken, g.Name, v.Commit)
			}
		}
		if checkTierFailed && !trunkStatus.failedOnTrunk[string(tierName)] {
			j.clearUpkeepTrigger(UpkeepTrunkBroken, string(tierName), v.Commit)
		}
		if trunkStatus.allFailedOnTrunk && failedTaskAccept == 0 {
			j.noteCheckMetrics(id, gateRunsCount, 0, blockingChecksCount, diffAdded, diffDeleted, diffFiles)
			if trunkStatus.repairedAny {
				if j.record.Candidate != nil && (!hasFullCmd || (tierRan && tierName == gate.TierFull)) {
					if res, ok := j.apply(lifecycle.Built{
						Run:              j.effect.Run,
						Commit:           candCommit,
						Base:             v.Commit,
						ReviewKey:        j.record.Candidate.ReviewKey,
						GateDualNotes:    j.record.Candidate.GateDualNotes,
						BrokenMainRepair: true,
					}); ok {
						j.record = res.Record
					}
				}
				return gatesPassed(false)
			}
			var names []string
			for _, g := range failedTrunkGates {
				names = append(names, g.Name)
			}
			if checkTierFailed {
				names = append(names, string(tierName))
			}
			return []lifecycle.Change{lifecycle.Input{
				Event:  lifecycle.EventMainBroken,
				Run:    j.effect.Run,
				Commit: v.Commit,
				Text:   fmt.Sprintf("gates %s also fail on trunk", strings.Join(names, ", ")),
			}}
		}
		// Filter out trunk-broken gates so only candidate-introduced failures
		// (and task accept failures) are counted in the round and report.
		if len(trunkStatus.failedOnTrunk) > 0 {
			round = filterOutTrunkBroken(round, trunkStatus.failedOnTrunk)
			failMsgs = filterMsgs(failMsgs, trunkStatus.failedOnTrunk)
		}
	}

	// Count local misses: candidate-introduced gate failures (including
	// blocking accept.gate milestones) that the builder's last green `gate run`
	// at the accepted commit did not catch.
	localMisses := 0
	if j.record.Worktree != "" && j.record.Accepted != "" {
		if wtGitDir, gerr := (&gitx.Repo{Root: j.record.Worktree}).Git(ctx, "rev-parse", "--path-format=absolute", "--git-dir"); gerr == nil {
			if gate.LastGreen(filepath.Join(wtGitDir, "spindle")) == j.record.Accepted {
				for _, mr := range milestoneResults {
					if mr.Kind == gate.MilestoneGate && mr.Result.Outcome == gate.Failed {
						if g, ok := gateByName[mr.Gate]; ok && g.Blocks == gate.Yes && !trunkBrokenMap[mr.Gate] {
							localMisses++
						}
					}
				}
				for _, g := range failedTrunkGates {
					if !trunkBrokenMap[g.Name] {
						localMisses++
					}
				}
				if tierFailed && !trunkBrokenMap[string(tierName)] {
					localMisses++
				}
			}
		}
	}
	j.noteCheckMetrics(id, gateRunsCount, localMisses, blockingChecksCount, diffAdded, diffDeleted, diffFiles)

	reportText := formatGateFailureReport(j.record, round, failMsgs)
	return []lifecycle.Change{lifecycle.Input{
		Event:  lifecycle.EventGatesFailed,
		Run:    j.effect.Run,
		Commit: v.Commit,
		Round:  round,
		Text:   reportText,
	}}
}

func hasNamedGate(gates []gate.Gate, name string) bool {
	return slices.ContainsFunc(gates, func(g gate.Gate) bool { return g.Name == name })
}

// acceptMatchesFullGate reports whether an accept entry executes the exact
// same command as trunk's [gates].full (either via check == fullCmd or via
// gate = "full" when no named trunk gate "full" exists) and is safe to
// deduplicate. Commands referencing SPINDLE_CHECK* or SPINDLE_TIER are never
// deduplicated for check entries because milestone and tier checkouts expose
// different SPINDLE_* variables.
func acceptMatchesFullGate(a task.Accept, fullCmd string, trunkGates []gate.Gate) bool {
	trimmedFull := strings.TrimSpace(fullCmd)
	if trimmedFull == "" {
		return false
	}
	if a.Gate != "" {
		return a.Gate == string(gate.TierFull) && !hasNamedGate(trunkGates, string(gate.TierFull))
	}
	if strings.Contains(trimmedFull, "SPINDLE_CHECK") || strings.Contains(trimmedFull, "SPINDLE_TIER") {
		return false
	}
	trimmedCheck := strings.TrimSpace(a.Check)
	if trimmedCheck == "" || strings.Contains(trimmedCheck, "SPINDLE_CHECK") || strings.Contains(trimmedCheck, "SPINDLE_TIER") {
		return false
	}
	return trimmedCheck == trimmedFull
}

// filterFullMatchingAccepts returns a shallow copy of tk whose accept entries
// matching fullCmd have their Check/Gate cleared so gate.RunMilestones skips
// them while preserving original Accept indices for remaining entries.
func filterFullMatchingAccepts(tk task.Task, fullCmd string, trunkGates []gate.Gate) (filtered task.Task, matchedIndices map[int]bool, hasRemaining bool) {
	filtered = tk
	filtered.Accept = slices.Clone(tk.Accept)
	for i, a := range filtered.Accept {
		if acceptMatchesFullGate(a, fullCmd, trunkGates) {
			if matchedIndices == nil {
				matchedIndices = map[int]bool{}
			}
			matchedIndices[i] = true
			filtered.Accept[i].Check = ""
			filtered.Accept[i].Gate = ""
			continue
		}
		if a.Check != "" || a.Gate != "" {
			hasRemaining = true
		}
	}
	return filtered, matchedIndices, hasRemaining
}

// mergeDedupedMilestones combines executed milestone results with synthesized
// passing results for accept entries deduplicated against fullRes, preserving
// the original tk.Accept order.
func mergeDedupedMilestones(tk task.Task, executed []gate.MilestoneResult, matchedIndices map[int]bool, fullRes gate.Result) []gate.MilestoneResult {
	byIdx := make(map[int]gate.MilestoneResult, len(executed))
	for _, mr := range executed {
		byIdx[mr.Index] = mr
	}
	merged := make([]gate.MilestoneResult, 0, len(executed)+len(matchedIndices))
	for i, a := range tk.Accept {
		if matchedIndices[i] {
			kind := gate.MilestoneCheck
			if a.Gate != "" {
				kind = gate.MilestoneGate
			}
			merged = append(merged, gate.MilestoneResult{
				Index:  i,
				Rule:   a.Rule,
				Kind:   kind,
				Gate:   a.Gate,
				Result: fullRes,
			})
		} else if mr, ok := byIdx[i]; ok {
			merged = append(merged, mr)
		}
	}
	return merged
}

func runFullGateCmd(ctx context.Context, r gate.Runner, c gate.Checkout, cmd, logPath string) (gate.Result, error) {
	return runTierGateCmd(ctx, r, c, gate.TierFull, cmd, nil, logPath)
}

// gateFlakeRetries returns the automatic in-checkout retry count for failed
// blocking trunk/tier gates from SPINDLE_GATE_FLAKE_RETRIES (default 1,
// clamped to [0, 2]).
func gateFlakeRetries() int {
	raw := strings.TrimSpace(os.Getenv("SPINDLE_GATE_FLAKE_RETRIES"))
	if raw == "" {
		return 1
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 1
	}
	return min(max(n, 0), 2)
}

func retryLogPath(logPath string, attempt int) string {
	ext := filepath.Ext(logPath)
	base := strings.TrimSuffix(logPath, ext)
	if attempt <= 1 {
		return base + "-retry" + ext
	}
	return fmt.Sprintf("%s-retry-%d%s", base, attempt, ext)
}

// retryFailedGate re-runs a gate.Failed command inside the same clean checkout
// up to gateFlakeRetries() times, writing retry output to a sibling log file
// while preserving the initial failure log. If a retry returns gate.Passed, it
// returns the passing result with flaked=true. If all retries fail or return
// gate.CouldNotRun, it keeps the initial failure result unchanged.
func retryFailedGate(ctx context.Context, logPath string, initial gate.Result, run func(retryLog string) (gate.Result, error)) (gate.Result, string, bool, error) {
	if initial.Outcome != gate.Failed {
		return initial, logPath, false, nil
	}
	retries := gateFlakeRetries()
	if retries <= 0 {
		return initial, logPath, false, nil
	}
	for attempt := 1; attempt <= retries; attempt++ {
		if ctx.Err() != nil {
			return gate.Result{}, logPath, false, ctx.Err()
		}
		rLog := retryLogPath(logPath, attempt)
		retryRes, err := run(rLog)
		if err != nil {
			return gate.Result{}, logPath, false, err
		}
		switch retryRes.Outcome {
		case gate.Passed:
			return retryRes, rLog, true, nil
		case gate.CouldNotRun:
			return initial, logPath, false, nil
		case gate.Failed:
		}
	}
	return initial, logPath, false, nil
}

func runTierGateCmd(ctx context.Context, r gate.Runner, c gate.Checkout, tier gate.Tier, cmd string, changed []string, logPath string) (gate.Result, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return gate.Result{}, err
	}
	// Acquire the Spindle-owned heavy-gate slot BEFORE starting the per-gate
	// execution timer/timeout for full-tier gates so queue wait time never
	// burns the gate's execution budget. Fast edited/affected tiers bypass it.
	if tier == gate.TierFull {
		release, err := acquireHeavyGateSlot(ctx, "full", 0)
		if err != nil {
			return gate.Result{}, fmt.Errorf("gate %s: acquire slot: %w", tier, err)
		}
		defer release()
	}
	const limit = 30 * time.Minute
	env := []string{
		"SPINDLE_COMMIT=" + c.Commit,
		"SPINDLE_TIER=" + string(tier),
	}
	if len(changed) > 0 {
		env = append(env, "SPINDLE_CHANGED="+strings.Join(changed, "\n"))
	}
	// Ensure SPINDLE_TASK_PRIORITY and SPINDLE_WORKERS are present when
	// runTierGateCmd is invoked directly with an unwrapped gate.Runner,
	// without overriding a task budget already attached via withGateBudget.
	if _, wrapped := r.(budgetGateRunner); !wrapped {
		env = jobs.ApplyEnv(env, jobs.DefaultBudget(jobs.NormalizePriority(os.Getenv(jobs.EnvTaskPriority))))
	}
	start := time.Now()
	exit, err := r.Run(ctx, gate.Command{
		Line:  cmd,
		Dir:   c.Dir,
		Env:   env,
		Limit: limit,
		Log:   logPath,
	})
	if err != nil {
		return gate.Result{}, fmt.Errorf("gate %s: %w", tier, err)
	}
	res := gate.Result{Exit: exit, Took: time.Since(start)}
	switch {
	case exit.TimedOut:
		res.Outcome = gate.CouldNotRun
		res.Why = fmt.Sprintf("it was ended after %s; see %s", limit, logPath)
	case exit.Code == 0:
		res.Outcome = gate.Passed
		res.Why = "it ended with exit code 0"
	case exit.Code == 75:
		res.Outcome = gate.CouldNotRun
		res.Why = fmt.Sprintf("it says so with exit code 75; see %s", logPath)
	case exit.Signaled:
		res.Outcome = gate.Failed
		res.Why = fmt.Sprintf("signal %d ended it; see %s", exit.Code-128, logPath)
	default:
		res.Outcome = gate.Failed
		res.Why = fmt.Sprintf("it ended with exit code %d; see %s", exit.Code, logPath)
	}
	return res, nil
}

// existingPathsAtCommit filters paths to those present in commit's tree so
// trunk broken-main checks never pass candidate-only newly added files in
// SPINDLE_CHANGED.
func existingPathsAtCommit(ctx context.Context, gitRepo *gitx.Repo, commit string, paths []string) (existing []string, hasNew bool) {
	if gitRepo == nil || commit == "" || len(paths) == 0 {
		return nil, len(paths) > 0
	}
	args := append([]string{"ls-tree", "-r", "-z", "--name-only", "--full-tree", commit, "--"}, paths...)
	out, err := gitRepo.Run(ctx, []string{"LC_ALL=C"}, args...)
	if err != nil {
		return nil, true
	}
	present := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			present[p] = true
		}
	}
	for _, p := range paths {
		if present[p] {
			existing = append(existing, p)
		} else {
			hasNew = true
		}
	}
	return existing, hasNew
}

type trunkGateStatus struct {
	allFailedOnTrunk bool
	repairedAny      bool
	failedOnTrunk    map[string]bool
	couldNotRun      []string
}

func (j *job) checkGatesOnTrunk(ctx context.Context, trunkCommit, setup string, budget jobs.Budget, failedGates, passedGates []gate.Gate, tierName gate.Tier, tierCmd string, tierChanged []string, tierFailed, tierPassed bool, logsDir string) (trunkGateStatus, error) {
	st := trunkGateStatus{failedOnTrunk: map[string]bool{}, allFailedOnTrunk: true}
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return st, err
	}
	runner := withGateBudget(j.gateRunner(), budget)
	err := j.inCleanCheckout(ctx, trunkCommit, setup, filepath.Join(logsDir, "setup-trunk.log"), func(c gate.Checkout) error {
		for _, g := range failedGates {
			res, err := gate.Run(ctx, runner, c, g, filepath.Join(logsDir, "fail-"+g.Name+".log"))
			if err != nil {
				return err
			}
			switch res.Outcome {
			case gate.Failed:
				st.failedOnTrunk[g.Name] = true
			case gate.CouldNotRun:
				st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate %s could not run on trunk: %s", g.Name, res.Why))
				st.allFailedOnTrunk = false
			case gate.Passed:
				st.allFailedOnTrunk = false
			}
		}
		if tierFailed && tierCmd != "" {
			res, err := runTierGateCmd(ctx, runner, c, tierName, tierCmd, tierChanged, filepath.Join(logsDir, "fail-"+string(tierName)+".log"))
			if err != nil {
				return err
			}
			switch res.Outcome {
			case gate.Failed:
				st.failedOnTrunk[string(tierName)] = true
			case gate.CouldNotRun:
				st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate %s could not run on trunk: %s", tierName, res.Why))
				st.allFailedOnTrunk = false
			case gate.Passed:
				st.allFailedOnTrunk = false
			}
		}
		if len(st.couldNotRun) > 0 {
			return nil
		}
		if st.allFailedOnTrunk {
			for _, g := range passedGates {
				res, err := gate.Run(ctx, runner, c, g, filepath.Join(logsDir, "pass-"+g.Name+".log"))
				if err != nil {
					return err
				}
				switch res.Outcome {
				case gate.Failed:
					st.repairedAny = true
				case gate.CouldNotRun:
					st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate %s could not run on trunk: %s", g.Name, res.Why))
				case gate.Passed:
				}
				if st.repairedAny || len(st.couldNotRun) > 0 {
					return nil
				}
			}
			if tierPassed && tierCmd != "" {
				res, err := runTierGateCmd(ctx, runner, c, tierName, tierCmd, tierChanged, filepath.Join(logsDir, "pass-"+string(tierName)+".log"))
				if err != nil {
					return err
				}
				switch res.Outcome {
				case gate.Failed:
					st.repairedAny = true
				case gate.CouldNotRun:
					st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate %s could not run on trunk: %s", tierName, res.Why))
				case gate.Passed:
				}
			}
		}
		return nil
	})
	return st, err
}

func filterOutTrunkBroken(rd rounds.Round, trunkBroken map[string]bool) rounds.Round {
	var out rounds.Round
	for _, r := range rd {
		if r.Rule.Kind == rounds.Gate && trunkBroken[r.Rule.Name] {
			continue
		}
		out = append(out, r)
	}
	return out
}

func filterMsgs(msgs []string, trunkBroken map[string]bool) []string {
	var out []string
	for _, m := range msgs {
		skip := false
		for name := range trunkBroken {
			if strings.HasPrefix(m, "gate "+name+" ") {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return msgs
	}
	return out
}

func formatGateFailureReport(rec lifecycle.Record, rd rounds.Round, failMsgs []string) string {
	d := rounds.Decide(append(slices.Clone(rec.Rounds), rd))
	var b strings.Builder
	if d.Next == rounds.Redesign {
		b.WriteString("A rule failed a second time. Redesign the approach rather than patching the symptom.\n")
	}
	b.WriteString("Checks failed:\n")
	for _, m := range failMsgs {
		b.WriteString("  - " + m + "\n")
	}
	return strings.TrimSpace(b.String())
}

// inCleanCheckout creates a temporary detached worktree at commit, runs setup
// if configured, calls fn, and removes the worktree cleanly (including
// read-only subdirectories).
func (j *job) inCleanCheckout(ctx context.Context, commit, setup, setupLog string, fn func(gate.Checkout) error) error {
	base := ""
	if j.Repo != nil && j.view != nil {
		if wtDir := j.worktreeDir(j.view.control); wtDir != "" && os.MkdirAll(wtDir, 0o755) == nil {
			base = wtDir
		}
	}
	dir, err := os.MkdirTemp(base, ".check-*")
	if err != nil {
		return err
	}
	defer func() { _ = removeAllDir(dir) }()
	// git worktree add requires a nonexistent target directory.
	if err := os.Remove(dir); err != nil {
		return err
	}

	repo := &gitx.Repo{
		Root:   j.trunk.Dir(),
		Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"},
	}
	if _, err := repo.Git(ctx, "worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		return err
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(name, 0o700)
			}
			return nil
		})
		if _, rerr := repo.Git(cleanCtx, "worktree", "remove", "--force", dir); rerr != nil {
			_ = removeAllDir(dir)
			_, _ = repo.Git(cleanCtx, "worktree", "remove", "--force", dir)
		}
	}()
	if setup != "" {
		if err := os.MkdirAll(filepath.Join(dir, ".spindle"), 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(setupLog), 0o700); err != nil {
			return err
		}
		exit, err := j.gateRunner().Run(ctx, gate.Command{
			Line:  setup,
			Dir:   dir,
			Limit: j.Limits.Setup,
			Log:   setupLog,
		})
		if err != nil {
			return err
		}
		if exit.TimedOut || exit.Code != 0 {
			return fmt.Errorf("setup command failed (exit %d); see %s", exit.Code, setupLog)
		}
	}
	return fn(gate.Checkout{Dir: dir, Commit: commit})
}

// removeAllDir removes dir even when a tool made subdirectories read-only.
func removeAllDir(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(name, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// verifyDraftMilestones checks that every task draft's accept check entries
// fail on trunk (anti-tautology).
func (r *Repo) verifyDraftMilestones(ctx context.Context, t *trunk.Trunk, s trunk.State, after *view, drafts []trunk.Draft) error {
	logsDir := filepath.Join(r.dir, "milestone-verify")
	prover := gate.Prover{Trunk: t, Runner: r.gateRunner(), Setup: after.control.Setup, Logs: logsDir}
	var allProblems []task.Problem
	for _, d := range drafts {
		tk, ok := after.graph.Task(d.ID)
		if !ok || tk.Stub {
			continue
		}
		var checkFiles []trunk.File
		for _, f := range d.Files {
			if strings.Contains(f.Path, "/checks/") {
				checkFiles = append(checkFiles, f)
			}
		}
		hasChecks := slices.ContainsFunc(tk.Accept, func(a task.Accept) bool { return a.Check != "" })
		if !hasChecks {
			continue
		}
		probs, err := gate.VerifyMilestonesOnTrunk(ctx, prover, tk, checkFiles, s.Commit)
		if err != nil {
			return err
		}
		allProblems = append(allProblems, probs...)
	}
	if len(allProblems) > 0 {
		return &InvalidError{Problems: allProblems}
	}
	return nil
}

// CheckBuilderMilestones runs trunk's version of a task's milestone checks on
// commit in a clean checkout and compares against the previous milestone run
// stored under <git-dir>/spindle/milestones.json, returning per-milestone diffs
// (holds, still fails, regressed, could not run).
func (r *Repo) CheckBuilderMilestones(ctx context.Context, id, commit string) ([]gate.MilestoneDiff, error) {
	t, err := r.openTrunk(ctx)
	if err != nil {
		return nil, err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return nil, err
	}
	tk, open := v.graph.Task(id)
	if !open {
		return nil, fmt.Errorf("task %q is not open on trunk", id)
	}
	var trunkChecks []trunk.File
	if v.Blobs[id].Checks != "" {
		trunkChecks, err = t.Files(ctx, v.Commit, tasksDir+id+"/checks")
		if err != nil {
			return nil, err
		}
	}
	var changed []string
	if merges, merr := t.Merges(ctx, v.Commit, []string{commit}); merr == nil && len(merges) == 1 {
		changed = merges[0].Changed
	}
	logsDir := filepath.Join(r.dir, "milestones", id, fmt.Sprintf("%d", r.Now().UnixNano()))
	j := &job{Repo: r, trunk: t, view: v}
	var curr []gate.MilestoneResult
	err = j.inCleanCheckout(ctx, commit, v.control.Setup, filepath.Join(logsDir, "setup.log"), func(c gate.Checkout) error {
		var merr error
		curr, merr = gate.RunMilestonesWithTiers(ctx, r.gateRunner(), c, tk, trunkChecks, v.gates, v.control.Gates, changed, logsDir)
		return merr
	})
	if err != nil {
		return nil, err
	}
	stateDir := filepath.Join(r.dir, "milestones", id)
	prev := loadMilestoneResults(stateDir)
	diffs := gate.CompareMilestones(prev, curr)
	saveMilestoneResults(stateDir, curr)

	hasAcceptCheck := slices.ContainsFunc(tk.Accept, func(a task.Accept) bool { return a.Check != "" })
	hasAcceptGate := slices.ContainsFunc(tk.Accept, func(a task.Accept) bool { return a.Gate != "" })
	if hasAcceptCheck && !hasAcceptGate && allMilestonesPassed(curr) {
		if treeHash, terr := r.cachedNonTaskTreeHash(ctx, r.git(), commit); terr == nil && treeHash != "" {
			mKey := milestoneReceiptKey(treeHash, id, tk.Accept, v.Blobs[id].Checks, v.control.Setup)
			r.saveMilestoneReceipt(mKey, treeHash, curr)
		}
	}
	return diffs, nil
}

const milestonesFile = "last.json"

func loadMilestoneResults(dir string) []gate.MilestoneResult {
	data, err := os.ReadFile(filepath.Join(dir, milestonesFile))
	if err != nil {
		return nil
	}
	var res []gate.MilestoneResult
	_ = json.Unmarshal(data, &res)
	return res
}

func saveMilestoneResults(dir string, res []gate.MilestoneResult) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	data, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = atomicfile.Write(dir, milestonesFile, data, 0o644)
}

// GateAdd validates, proves (including overlapping blocking gates), and commits
// a proposed gate folder to trunk. Refused from builder/reviewer sessions
// (builders add proposed gate folders on their branch instead of pushing to trunk).
func (r *Repo) GateAdd(ctx context.Context, dir string) (gate.AddResult, error) {
	if err := r.forUserNamed(ctx, os.Getenv, "gate add", "builders cannot push to trunk; add a proposed gate folder under docs/spindle/gates/<name>/ on your branch"); err != nil {
		return gate.AddResult{}, err
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return gate.AddResult{}, err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return gate.AddResult{}, err
	}
	prover := gate.Prover{
		Trunk:  t,
		Runner: r.gateRunner(),
		Setup:  v.control.Setup,
		Logs:   filepath.Join(r.dir, "gate-proofs"),
	}
	return gate.Add(ctx, prover, t, dir)
}

// GateProve proves the named gate on trunk.
func (r *Repo) GateProve(ctx context.Context, name string) (gate.Proof, error) {
	t, err := r.openTrunk(ctx)
	if err != nil {
		return gate.Proof{}, err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return gate.Proof{}, err
	}
	idx := slices.IndexFunc(v.gates, func(g gate.Gate) bool { return g.Name == name })
	if idx < 0 {
		var names []string
		for _, g := range v.gates {
			names = append(names, g.Name)
		}
		return gate.Proof{}, &gate.ApprovalRefusal{
			Gate:  name,
			State: "missing",
			Why:   fmt.Sprintf("gate %q not found on trunk (known: %s)", name, strings.Join(names, ", ")),
			Valid: []string{"spindle gate run", "spindle gate add <dir>"},
		}
	}
	prover := gate.Prover{
		Trunk:  t,
		Runner: r.gateRunner(),
		Setup:  v.control.Setup,
		Logs:   filepath.Join(r.dir, "gate-proofs"),
	}
	proof, err := prover.Prove(ctx, v.gates[idx], v.Commit)
	if err == nil {
		r.noteBlockingGateProof(v.Commit, v.gates[idx], proof)
	}
	return proof, err
}

// GateApprove promotes a proposed gate to blocks = "yes" on trunk. Refused
// inside a task worktree or from any builder/reviewer session regardless of cwd.
func (r *Repo) GateApprove(ctx context.Context, name string) (gate.ApproveResult, error) {
	if err := r.forUserNamed(ctx, os.Getenv, "gate approve", ""); err != nil {
		return gate.ApproveResult{}, err
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return gate.ApproveResult{}, err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return gate.ApproveResult{}, err
	}
	prover := gate.Prover{
		Trunk:  t,
		Runner: r.gateRunner(),
		Setup:  v.control.Setup,
		Logs:   filepath.Join(r.dir, "gate-proofs"),
	}
	return gate.Approve(ctx, prover, t, name)
}

// GateWithdraw withdraws a gate on trunk (blocks = "no"). Refused inside a task
// worktree or from any builder/reviewer session regardless of cwd.
func (r *Repo) GateWithdraw(ctx context.Context, name, reason string) (string, error) {
	if err := r.forUserNamed(ctx, os.Getenv, "gate withdraw", ""); err != nil {
		return "", err
	}
	t, err := r.openTrunk(ctx)
	if err != nil {
		return "", err
	}
	return gate.Withdraw(ctx, t, name, reason)
}

// PreToolUse enforces PR 4 tool-call guards:
//  1. Inside a task worktree, refuses tool calls from a session without a valid
//     hook proof for the current attempt nonce (refusing stale sessions from
//     earlier attempts while allowing proven new sessions).
//  2. For any builder/reviewer session (even after cd-ing outside its worktree),
//     refuses privileged spindle control commands (task add/reply/cancel/approve/
//     reopen, gate approve/withdraw/add).
func (r *Repo) PreToolUse(ctx context.Context, getenv func(string) string, command string, payload []byte) (refusal string, err error) {
	// Check stale-session guard when inside a task worktree with attempt.json.
	if a, aerr := r.attemptHere(); aerr == nil {
		sid := ""
		rootSID := ""
		if len(payload) > 0 {
			var raw struct {
				SessionID          string `json:"session_id"`
				ConversationID     string `json:"conversationId"`
				RootConversationID string `json:"rootConversationId"`
			}
			if json.Unmarshal(payload, &raw) == nil {
				rootSID = raw.RootConversationID
			}
			if h, herr := r.harness(a.Harness); herr == nil {
				if in, derr := h.DecodeHook(session.HookPreToolUse, payload); derr == nil && in.SessionID != "" {
					sid = in.SessionID
				}
			}
			if sid == "" {
				if raw.SessionID != "" {
					sid = raw.SessionID
				} else if raw.ConversationID != "" {
					sid = raw.ConversationID
				} else if raw.RootConversationID != "" {
					sid = raw.RootConversationID
				}
			}
		}
		if sid == "" && getenv != nil {
			if h, herr := r.harness(a.Harness); herr == nil {
				sid = h.SessionID(getenv)
			}
		}
		if sid != "" {
			proofs, perr := readProofs(r.here, a.Nonce)
			if perr != nil {
				return "", perr
			}
			proven := slices.ContainsFunc(proofs, func(p lifecycle.Proof) bool {
				return p.Session == sid || (rootSID != "" && p.Session == rootSID)
			})
			if !proven {
				return fmt.Sprintf("refused: session %s has no hook proof for the current attempt of %s; stop working in this worktree", sid, a.Task), nil
			}
		}
	}
	// Check builder/reviewer privilege guard regardless of cwd.
	if taskID, isBuilder, berr := r.builderCaller(ctx, getenv); berr == nil && isBuilder {
		if bad := privilegedSpindleCommand(command); bad != "" {
			return fmt.Sprintf("refused: builder session for %s cannot run %q", taskID, bad), nil
		}
	}
	return "", nil
}

// shellTokens splits a shell command string on whitespace and shell control
// operators (;, &, |, (, ), newlines) while stripping matching outer quotes,
// preventing trivial shell-syntax bypasses like `;spindle task approve a`,
// `(spindle task approve a)`, or `spindle "task" "approve" a`.
func shellTokens(cmd string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else if ch == '\\' && quote == '"' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case ' ', '\t', '\r', '\n', ';', '&', '|', '(', ')':
			flush()
		case '\\':
			if i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			}
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	return tokens
}

func privilegedSpindleCommand(cmd string) string {
	fields := shellTokens(cmd)
	for i := 0; i+2 < len(fields); i++ {
		if filepath.Base(fields[i]) != "spindle" {
			continue
		}
		pair := fields[i+1] + " " + fields[i+2]
		switch pair {
		case "task add", "task reply", "task cancel", "task approve", "task reopen",
			"gate approve", "gate withdraw", "gate add":
			return "spindle " + pair
		}
	}
	return ""
}

const localRoundsFile = "local-rounds.json"

// GateRun runs gates in the current worktree for the requested tier
// (edited|affected|full). Per-worktree baseline and round history are stored
// under <git-dir>/spindle/ so the working tree is never dirtied.
func (r *Repo) GateRun(ctx context.Context, tier gate.Tier) (gate.TierReport, []rounds.Failures, []string, error) {
	gitRepo := &gitx.Repo{Root: r.here}
	head, err := gitRepo.Git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return gate.TierReport{}, nil, nil, fmt.Errorf("read HEAD: %w", err)
	}
	gitDir, err := gitRepo.Git(ctx, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return gate.TierReport{}, nil, nil, fmt.Errorf("read git dir: %w", err)
	}

	// Read .spindle.toml and gates: prefer trunk when available, fall back to
	// local working tree only when trunk cannot be opened/read (e.g., no remote).
	var (
		gates        []gate.Gate
		cfg          gate.TierCommands
		pluginsCfg   PluginsConfig
		trunkSetup   string
		base         string
		trunkLoaded  bool
		trunkEntries []trunk.Entry
	)
	if t, terr := r.openTrunk(ctx); terr == nil {
		if v, verr := r.readView(ctx, t, nil); verr == nil {
			trunkLoaded = true
			gates = v.gates
			cfg = v.control.Gates
			pluginsCfg = v.control.Plugins
			trunkSetup = v.control.Setup
			trunkEntries = v.gateEntries
			if mb, merr := gitRepo.Git(ctx, "merge-base", "HEAD", v.Commit); merr == nil {
				base = mb
			}
		}
	}
	if !trunkLoaded {
		if localGates, _, _, lerr := gate.LoadFromDir(r.here); lerr == nil {
			gates = localGates
		}
		if data, rerr := os.ReadFile(filepath.Join(r.here, filepath.FromSlash(controlFile))); rerr == nil {
			if parsed, perr := parseControl(data); perr == nil {
				cfg = parsed.Gates
				pluginsCfg = parsed.Plugins
			}
		}
	}

	// Store per-worktree state under <git-dir>/spindle/ (never inside r.here).
	spindleLocal := filepath.Join(gitDir, "spindle")
	if tier == gate.TierEdited {
		if lg := gate.LastGreen(spindleLocal); lg != "" {
			if ok, err := isAncestor(ctx, gitRepo, lg, head); err == nil && ok {
				base = lg
			}
		}
	}

	changed, err := gate.ChangedSince(ctx, r.here, base)
	if err != nil {
		return gate.TierReport{}, nil, nil, err
	}

	// Detect newly approved trunk gates whose owns files are not present in
	// this branch yet (spec: "gate run says 'merge trunk to run it'").
	var mergeHints []string
	var runnable []gate.Gate
	anyMissingOwned := false
	for _, g := range gates {
		if trunkLoaded && missingOwnedFiles(r.here, g, trunkEntries) {
			anyMissingOwned = true
			mergeHints = append(mergeHints, fmt.Sprintf("gate %s is newer than this branch; merge trunk to run it", g.Name))
			continue
		}
		runnable = append(runnable, g)
	}

	// Capture strict worktree cleanliness before running gates so full-tier
	// receipts are only written when the command ran against an unmodified clean
	// HEAD checkout with no untracked/ignored artifacts or assume-unchanged files.
	cleanBefore := isWorktreeCleanForReceipt(ctx, r.here, head)

	logsDir := filepath.Join(r.dir, "gate-runs", fmt.Sprintf("%d", r.Now().UnixNano()))
	effectiveTier := tier
	effectiveChanged := changed
	effectiveCfg := cfg
	pluginFallbackNote := ""

	// When --tier affected has no repository [gates].affected command configured,
	// consult matching plugins' affected adapters. Any failing, timing-out, or
	// malformed adapter forces a full gate run with a warning so no check is
	// silently skipped.
	if tier == gate.TierAffected && strings.TrimSpace(cfg.Affected) == "" && len(pluginsCfg.Dirs) > 0 {
		aff, discoverWarns := r.affectedByPlugins(ctx, r.here, pluginsCfg, changed)
		mergeHints = append(mergeHints, discoverWarns...)
		for _, w := range aff.Warnings {
			mergeHints = append(mergeHints, w.String())
		}
		switch {
		case aff.FullFallback || len(discoverWarns) > 0:
			effectiveTier = gate.TierFull
			reasons := slices.Clone(aff.Reasons)
			if len(reasons) == 0 && len(aff.Warnings) > 0 {
				reasons = append(reasons, aff.Warnings[0].String())
			}
			if len(reasons) == 0 && len(discoverWarns) > 0 {
				reasons = append(reasons, discoverWarns[0])
			}
			if len(reasons) == 0 {
				reasons = append(reasons, "affected plugin requested full verification")
			}
			pluginFallbackNote = fmt.Sprintf("plugin affected adapter triggered full gate run (%s)", strings.Join(reasons, "; "))
		case len(aff.Invoked) > 0 && len(aff.Commands) > 0:
			effectiveCfg.Affected = joinAffectedCommands(aff.Commands)
		case len(aff.Invoked) > 0 && len(aff.Targets) > 0:
			effectiveChanged = expandChangedWithTargets(r.here, changed, aff.Targets)
			pluginFallbackNote = fmt.Sprintf("plugin affected targets selected: %s", strings.Join(aff.Targets, ", "))
		}
	}

	if effectiveTier == gate.TierFull {
		release, err := acquireHeavyGateSlot(ctx, "full", 0)
		if err != nil {
			return gate.TierReport{}, nil, mergeHints, fmt.Errorf("gate %s: acquire slot: %w", effectiveTier, err)
		}
		defer release()
	}
	budget := jobs.DefaultBudget(jobs.NormalizePriority(os.Getenv(jobs.EnvTaskPriority)))
	rep, err := gate.RunTier(ctx, withGateBudget(r.gateRunner(), budget), r.here, head, runnable, effectiveTier, effectiveChanged, effectiveCfg, logsDir)
	if err != nil {
		return rep, nil, mergeHints, err
	}
	if pluginFallbackNote != "" {
		rep.Fallback = pluginFallbackNote
	}

	if rep.BlockingPassed() {
		_ = gate.SaveLastGreen(spindleLocal, head)
		_ = os.Remove(filepath.Join(spindleLocal, localRoundsFile))
		// Write a tamper-proof full-gate receipt ONLY when trunk's own
		// [gates].full ran on an unmodified clean HEAD (before AND after),
		// with no setup command configured on trunk (since live worktrees did
		// not run setup in a fresh checkout), no missing owned files, and passed.
		if trunkLoaded && effectiveTier == gate.TierFull && cleanBefore && !anyMissingOwned &&
			strings.TrimSpace(trunkSetup) == "" &&
			rep.Delegated && rep.Command == cfg.Full && rep.CommandRes.Outcome == gate.Passed &&
			strings.TrimSpace(cfg.Full) != "" &&
			isWorktreeCleanForReceipt(ctx, r.here, head) {
			if treeHash, terr := r.cachedNonTaskTreeHash(ctx, gitRepo, head); terr == nil && treeHash != "" {
				key := fullGateReceiptKey(treeHash, cfg.Full, trunkSetup, receiptEnvHash(os.Environ()))
				r.saveFullGateReceipt(key, treeHash, rep.CommandRes)
			}
		}
		return rep, nil, mergeHints, nil
	}

	// Record local round to detect A->B->A swings within one session.
	var rd rounds.Round
	for _, gr := range rep.Results {
		if gr.Gate.Blocks != gate.Yes {
			continue
		}
		v := rounds.Passed
		if gr.Result.Outcome != gate.Passed {
			v = rounds.Failed
		}
		rd = append(rd, rounds.Result{Rule: rounds.Rule{Kind: rounds.Gate, Name: gr.Gate.Name}, Verdict: v})
	}
	var swing []rounds.Failures
	if len(rd) > 0 {
		history := loadLocalRounds(spindleLocal)
		history = append(history, rd)
		swing = rounds.Swing(history)
		saveLocalRounds(spindleLocal, history)
	}
	return rep, swing, mergeHints, nil
}

func missingOwnedFiles(worktree string, g gate.Gate, trunkEntries []trunk.Entry) bool {
	if len(g.Owns) == 0 || len(trunkEntries) == 0 {
		return false
	}
	for _, e := range trunkEntries {
		if slices.ContainsFunc(g.Owns, func(glob string) bool { return task.Matches(glob, e.Path) }) {
			if _, err := os.Stat(filepath.Join(worktree, filepath.FromSlash(e.Path))); errors.Is(err, os.ErrNotExist) {
				return true
			}
		}
	}
	return false
}

func loadLocalRounds(dir string) []rounds.Round {
	data, err := os.ReadFile(filepath.Join(dir, localRoundsFile))
	if err != nil {
		return nil
	}
	var rs []rounds.Round
	_ = json.Unmarshal(data, &rs)
	return rs
}

func saveLocalRounds(dir string, rs []rounds.Round) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	data, err := json.Marshal(rs)
	if err != nil {
		return
	}
	_ = atomicfile.Write(dir, localRoundsFile, data, 0o644)
}
