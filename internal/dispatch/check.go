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
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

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

// changedGateRules returns the gate rules whose definition or blocking status
// changed (or that were removed/withdrawn) between before and after.
func changedGateRules(before, after []gate.Gate) []rounds.Rule {
	afterMap := map[string]gate.Gate{}
	for _, g := range after {
		afterMap[g.Name] = g
	}
	var out []rounds.Rule
	for _, bg := range before {
		ag, ok := afterMap[bg.Name]
		if !ok || ag.Blocks != bg.Blocks || ag.Rule != bg.Rule || ag.Cmd != bg.Cmd ||
			!slices.Equal(ag.Inputs, bg.Inputs) || !slices.Equal(ag.Owns, bg.Owns) {
			out = append(out, rounds.Rule{Kind: rounds.Gate, Name: bg.Name})
		}
	}
	return out
}

// changedSpecRules returns the task accept check and gate rules that changed
// between the task files the agent was told about (r.Told) and now. It works
// both when checks/ scripts change without modifying task.toml and across serve
// restarts (reading the old task.toml blob directly from git when prevGraph is
// absent).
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
	if hasNew {
		for _, a := range newTask.Accept {
			if a.Check != "" {
				newChecks[a.Rule] = a.Check
			}
			if a.Gate != "" {
				newGates[a.Gate] = true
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
	for _, a := range oldTask.Accept {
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
	}
	return out
}

// followGates emits main_moved and gates_changed when trunk moves or blocking
// gates applying to a candidate change.
func (s *server) followGates(r lifecycle.Record) lifecycle.Record {
	switch r.State {
	case lifecycle.Checking:
		if r.Candidate != nil && r.Candidate.Base != "" && r.Candidate.Base != s.view.Commit {
			return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved})
		}
	case lifecycle.MergeReady:
		if r.Candidate != nil && r.Candidate.Base != "" && r.Candidate.Base != s.view.Commit {
			if s.relevantGatesChanged(r) {
				return s.change(r, lifecycle.Input{Event: lifecycle.EventGatesChanged, Commit: r.Candidate.Commit})
			}
		}
	case lifecycle.Blocked:
		moved := (r.BlockedCommit != "" && r.BlockedCommit != s.view.Commit) || s.trunkMoved
		if !moved {
			return r
		}
		if r.BlockedBy == lifecycle.EventMainBroken {
			return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved})
		}
		if r.BlockedBy == lifecycle.EventGatesFailed {
			prev := s.prevGates
			if prev == nil && r.BlockedCommit != "" {
				if loaded, _, _, err := gate.LoadFromTrunk(s.ctx, s.trunk, r.BlockedCommit); err == nil {
					prev = loaded
				}
			}
			changed := changedGateRules(prev, s.view.gates)
			return s.change(r, lifecycle.Input{Event: lifecycle.EventMainMoved, ChangedRules: changed})
		}
	case lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Done, lifecycle.Cancelled:
	}
	return r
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
	baseGates, _, _, err := gate.LoadFromTrunk(s.ctx, s.trunk, r.Candidate.Base)
	if err != nil {
		return true // fail closed on load error
	}
	var baseEntries []trunk.Entry
	if hasBlockingGate(baseGates) {
		if entries, err := s.trunk.Entries(s.ctx, r.Candidate.Base); err == nil {
			baseEntries = entries
		}
	}
	before := applicableBlockingGates(baseGates, changed, acceptGates)
	after := applicableBlockingGates(s.view.gates, changed, acceptGates)
	return blockingGatesKey(before, baseEntries) != blockingGatesKey(after, s.view.gateEntries)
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
	gates, _, _, err := gate.LoadFromTrunk(s.ctx, s.trunk, commit)
	if err != nil {
		return "" // fail closed: mismatch triggers re-check
	}
	var entries []trunk.Entry
	if hasBlockingGate(gates) {
		if es, err := s.trunk.Entries(s.ctx, commit); err == nil {
			entries = es
		}
	}
	key := blockingGatesKey(gates, entries)
	s.gateKeys[commit] = key
	return key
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
	if len(v.gates) == 0 && !hasAcceptGate && !hasChecksDir && !hasAcceptCheck && !hasFullCmd {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGatesPassed, Run: j.effect.Run}}
	}

	// Build candidate commit on current trunk if not yet built or base moved.
	candCommit := ""
	if j.record.Candidate != nil && j.record.Candidate.Base == v.Commit {
		candCommit = j.record.Candidate.Commit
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
				return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, Text: text}}
			}
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
		}
		res, ok := j.apply(lifecycle.Built{Run: j.effect.Run, Commit: commit, Base: v.Commit})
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
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventConflict, Run: j.effect.Run, Text: text}}
	}
	changed := merges[0].Changed

	// Re-enforce anti-tamper protection on the candidate before executing any
	// gate or milestone check (catches newly approved gates or owns scripts).
	if protected := gate.CheckProtected(changed, v.gates); len(protected) > 0 {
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
	if slices.ContainsFunc(changed, func(f string) bool { return f == gate.Dir || strings.HasPrefix(f, gate.Dir+"/") }) {
		branchGates, _, parseProblems, gerr := gate.LoadFromTrunk(ctx, j.trunk, candCommit)
		if gerr != nil {
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: gerr.Error()}}
		}
		problems := append(parseProblems, gate.CheckBranchGates(v.gates, branchGates)...)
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

	// Select landing gates matching changed files, excluding withdrawn gates
	// and gates already run as task accept.gate milestones.
	selected := gate.Select(v.gates, changed, true)
	var extraGates []gate.Gate
	inMilestone := map[string]bool{}
	for _, a := range t.Accept {
		if a.Gate != "" {
			inMilestone[a.Gate] = true
		}
	}
	for _, g := range selected {
		if g.Blocks != gate.No && !inMilestone[g.Name] {
			extraGates = append(extraGates, g)
		}
	}

	logsDir := filepath.Join(j.recordsOf(id, j.record.Attempt), fmt.Sprintf("checks-%d", j.effect.Run))
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGateError, Run: j.effect.Run, Text: err.Error()}}
	}
	runner := j.gateRunner()

	var (
		milestoneResults []gate.MilestoneResult
		gateResults      []gate.GateRunResult
		fullRes          gate.Result
		fullRan          bool
	)

	err = j.outside("run checks", func() error {
		// Run milestones in their own clean checkout so untracked files created
		// by a milestone check cannot dirty a subsequent gate.Run checkout.
		if hasAcceptCheck || hasAcceptGate {
			mErr := j.inCleanCheckout(ctx, candCommit, v.control.Setup, filepath.Join(logsDir, "setup-milestones.log"), func(c gate.Checkout) error {
				var runErr error
				milestoneResults, runErr = gate.RunMilestones(ctx, runner, c, t, trunkChecks, v.gates, filepath.Join(logsDir, "milestones"))
				return runErr
			})
			if mErr != nil {
				return mErr
			}
		}
		// Run trunk-selected gates and [gates].full in a separate clean checkout.
		if len(extraGates) > 0 || hasFullCmd {
			gErr := j.inCleanCheckout(ctx, candCommit, v.control.Setup, filepath.Join(logsDir, "setup-gates.log"), func(c gate.Checkout) error {
				for _, g := range extraGates {
					logPath := filepath.Join(logsDir, "gate-"+g.Name+".log")
					res, rerr := gate.Run(ctx, runner, c, g, logPath)
					if rerr != nil {
						return rerr
					}
					gateResults = append(gateResults, gate.GateRunResult{Gate: g, Result: res, Log: logPath})
				}
				if hasFullCmd {
					logPath := filepath.Join(logsDir, "tier-full.log")
					var rerr error
					fullRes, rerr = runFullGateCmd(ctx, runner, c, v.control.Gates.Full, logPath)
					if rerr != nil {
						return rerr
					}
					fullRan = true
				}
				return nil
			})
			if gErr != nil {
				return gErr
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
		fullFailed       bool
		fullPassed       bool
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
	if fullRan {
		rule := rounds.Rule{Kind: rounds.Gate, Name: "full"}
		switch fullRes.Outcome {
		case gate.Passed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Passed})
			fullPassed = true
		case gate.CouldNotRun:
			errorMsgs = append(errorMsgs, fmt.Sprintf("gate full (%q) could not run: %s", v.control.Gates.Full, fullRes.Why))
		case gate.Failed:
			round = append(round, rounds.Result{Rule: rule, Verdict: rounds.Failed})
			failMsgs = append(failMsgs, fmt.Sprintf("gate full (%q) failed: %s", v.control.Gates.Full, fullRes.Why))
			fullFailed = true
		}
	}

	if len(errorMsgs) > 0 {
		return []lifecycle.Change{lifecycle.Input{
			Event: lifecycle.EventGateError,
			Run:   j.effect.Run,
			Text:  strings.Join(errorMsgs, "\n"),
		}}
	}
	if len(failMsgs) == 0 {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGatesPassed, Run: j.effect.Run}}
	}

	// Broken main check (spec "Broken main"):
	// Always compare failed trunk-selected gates (and [gates].full) against
	// trunk so trunk-broken gates are never blamed on the builder even in mixed
	// failure rounds. Task accept entries are never compared against trunk.
	if len(failedTrunkGates) > 0 || fullFailed {
		fullCmd := ""
		if hasFullCmd {
			fullCmd = v.control.Gates.Full
		}
		trunkStatus, err := j.checkGatesOnTrunk(ctx, v.Commit, v.control.Setup, failedTrunkGates, passedTrunkGates, fullCmd, fullFailed, fullPassed, filepath.Join(logsDir, "trunk"))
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
		if trunkStatus.allFailedOnTrunk && failedTaskAccept == 0 {
			if trunkStatus.repairedAny {
				return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventGatesPassed, Run: j.effect.Run}}
			}
			var names []string
			for _, g := range failedTrunkGates {
				names = append(names, g.Name)
			}
			if fullFailed {
				names = append(names, "full")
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

	reportText := formatGateFailureReport(j.record, round, failMsgs)
	return []lifecycle.Change{lifecycle.Input{
		Event:  lifecycle.EventGatesFailed,
		Run:    j.effect.Run,
		Commit: v.Commit,
		Round:  round,
		Text:   reportText,
	}}
}

func runFullGateCmd(ctx context.Context, r gate.Runner, c gate.Checkout, cmd, logPath string) (gate.Result, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return gate.Result{}, err
	}
	const limit = 30 * time.Minute
	start := time.Now()
	exit, err := r.Run(ctx, gate.Command{
		Line:  cmd,
		Dir:   c.Dir,
		Env:   []string{"SPINDLE_COMMIT=" + c.Commit, "SPINDLE_TIER=full"},
		Limit: limit,
		Log:   logPath,
	})
	if err != nil {
		return gate.Result{}, fmt.Errorf("gate full: %w", err)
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

type trunkGateStatus struct {
	allFailedOnTrunk bool
	repairedAny      bool
	failedOnTrunk    map[string]bool
	couldNotRun      []string
}

func (j *job) checkGatesOnTrunk(ctx context.Context, trunkCommit, setup string, failedGates, passedGates []gate.Gate, fullCmd string, fullFailed, fullPassed bool, logsDir string) (trunkGateStatus, error) {
	st := trunkGateStatus{failedOnTrunk: map[string]bool{}, allFailedOnTrunk: true}
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return st, err
	}
	runner := j.gateRunner()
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
		if fullFailed && fullCmd != "" {
			res, err := runFullGateCmd(ctx, runner, c, fullCmd, filepath.Join(logsDir, "fail-full.log"))
			if err != nil {
				return err
			}
			switch res.Outcome {
			case gate.Failed:
				st.failedOnTrunk["full"] = true
			case gate.CouldNotRun:
				st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate full could not run on trunk: %s", res.Why))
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
			if fullPassed && fullCmd != "" {
				res, err := runFullGateCmd(ctx, runner, c, fullCmd, filepath.Join(logsDir, "pass-full.log"))
				if err != nil {
					return err
				}
				switch res.Outcome {
				case gate.Failed:
					st.repairedAny = true
				case gate.CouldNotRun:
					st.couldNotRun = append(st.couldNotRun, fmt.Sprintf("gate full could not run on trunk: %s", res.Why))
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
		_ = removeAllDir(dir)
		_, _ = repo.Git(cleanCtx, "worktree", "remove", "--force", dir)
		_, _ = repo.Git(cleanCtx, "worktree", "prune")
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
	logsDir := filepath.Join(r.dir, "milestones", id, fmt.Sprintf("%d", r.Now().UnixNano()))
	j := &job{Repo: r, trunk: t, view: v}
	var curr []gate.MilestoneResult
	err = j.inCleanCheckout(ctx, commit, v.control.Setup, filepath.Join(logsDir, "setup.log"), func(c gate.Checkout) error {
		var merr error
		curr, merr = gate.RunMilestones(ctx, r.gateRunner(), c, tk, trunkChecks, v.gates, logsDir)
		return merr
	})
	if err != nil {
		return nil, err
	}
	stateDir := filepath.Join(r.dir, "milestones", id)
	prev := loadMilestoneResults(stateDir)
	diffs := gate.CompareMilestones(prev, curr)
	saveMilestoneResults(stateDir, curr)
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
	return prover.Prove(ctx, v.gates[idx], v.Commit)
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
		if len(payload) > 0 {
			if h, herr := r.harness(a.Harness); herr == nil {
				if in, derr := h.DecodeHook(session.HookStart, payload); derr == nil && in.SessionID != "" {
					sid = in.SessionID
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
			proven := slices.ContainsFunc(proofs, func(p lifecycle.Proof) bool { return p.Session == sid })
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

func privilegedSpindleCommand(cmd string) string {
	fields := strings.Fields(cmd)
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

	// Read control.toml and gates: prefer trunk when available, fall back to
	// local working tree only when trunk cannot be opened/read (e.g., no remote).
	var (
		gates        []gate.Gate
		cfg          gate.TierCommands
		base         string
		trunkLoaded  bool
		trunkEntries []trunk.Entry
	)
	if t, terr := r.openTrunk(ctx); terr == nil {
		if v, verr := r.readView(ctx, t, nil); verr == nil {
			trunkLoaded = true
			gates = v.gates
			cfg = v.control.Gates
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
	for _, g := range gates {
		if trunkLoaded && missingOwnedFiles(r.here, g, trunkEntries) {
			mergeHints = append(mergeHints, fmt.Sprintf("gate %s is newer than this branch; merge trunk to run it", g.Name))
			continue
		}
		runnable = append(runnable, g)
	}

	logsDir := filepath.Join(r.dir, "gate-runs", fmt.Sprintf("%d", r.Now().UnixNano()))
	rep, err := gate.RunTier(ctx, r.gateRunner(), r.here, head, runnable, tier, changed, cfg, logsDir)
	if err != nil {
		return rep, nil, mergeHints, err
	}

	if rep.BlockingPassed() {
		_ = gate.SaveLastGreen(spindleLocal, head)
		_ = os.Remove(filepath.Join(spindleLocal, localRoundsFile))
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
