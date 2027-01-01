package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// MilestoneKind distinguishes task-local check commands from trunk gates named
// in a task's accept list.
type MilestoneKind string

const (
	MilestoneCheck MilestoneKind = "check"
	MilestoneGate  MilestoneKind = "gate"
)

// MilestoneResult is the outcome of one accept entry run during milestone
// verification.
type MilestoneResult struct {
	Index  int
	Rule   string
	Kind   MilestoneKind
	Gate   string // set when Kind == MilestoneGate
	Result Result
	Log    string
}

// MilestoneStatus classifies a milestone relative to an earlier run.
type MilestoneStatus string

const (
	MilestoneHolds      MilestoneStatus = "holds"
	MilestoneStillFails MilestoneStatus = "still fails"
	MilestoneRegressed  MilestoneStatus = "regressed"
	MilestoneError      MilestoneStatus = "could not run"
)

// MilestoneDiff reports how a milestone changed since the previous run.
type MilestoneDiff struct {
	Rule   string
	Status MilestoneStatus
	Why    string
}

// VerifyMilestonesOnTrunk enforces anti-tautology: every accept entry with a
// check command must FAIL on a clean checkout of trunkCommit. A check that
// already passes proves nothing about the new work; one that cannot run is
// also refused.
func VerifyMilestonesOnTrunk(ctx context.Context, p Prover, tk task.Task, checkFiles []trunk.File, trunkCommit string) ([]Problem, error) {
	var checks []struct {
		index  int
		accept task.Accept
	}
	for i, a := range tk.Accept {
		if a.Check != "" {
			checks = append(checks, struct {
				index  int
				accept task.Accept
			}{i, a})
		}
	}
	if len(checks) == 0 {
		return nil, nil
	}
	checksDir, cleanupChecks, err := materializeChecks(checkFiles)
	if err != nil {
		return nil, err
	}
	defer cleanupChecks()

	if err := os.MkdirAll(filepath.Join(p.Logs, "milestone-"+tk.ID), 0o700); err != nil {
		return nil, err
	}
	dummy := Gate{Name: "milestone-" + tk.ID}
	var problems []Problem
	left, err := p.inCheckout(ctx, dummy, trunkCommit, "trunk-checks", func(c Checkout) error {
		for _, item := range checks {
			logPath := filepath.Join(p.Logs, dummy.Name, fmt.Sprintf("trunk-check-%d.log", item.index))
			res, err := runMilestoneCheck(ctx, p.Runner, c, checksDir, item.accept, logPath)
			if err != nil {
				return err
			}
			key := fmt.Sprintf("accept[%d].check", item.index)
			file := "docs/spindle/tasks/" + tk.ID + "/task.toml"
			switch {
			case res.Outcome == Passed:
				problems = append(problems, Problem{
					File: file,
					Key:  key,
					Rule: fmt.Sprintf("already passes on trunk (%q), so it proves nothing about the new work", item.accept.Rule),
					Fix:  "write a check that fails on trunk today and passes once the task is built",
				})
			case res.Outcome == CouldNotRun:
				problems = append(problems, Problem{
					File: file,
					Key:  key,
					Rule: fmt.Sprintf("could not run on trunk (%q): %s", item.accept.Rule, res.Why),
					Fix:  "fix the check command so it runs cleanly and fails with exit code 1 on trunk",
				})
			case res.Outcome == Failed && (res.Exit.killed() || res.Exit.notStarted()):
				problems = append(problems, Problem{
					File: file,
					Key:  key,
					Rule: fmt.Sprintf("did not fail cleanly on trunk (%q): %s", item.accept.Rule, res.Why),
					Fix:  "ensure the check executable exists and exits with code 1 when the rule is not met",
				})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if left != nil {
		return problems, left
	}
	return problems, nil
}

// RunMilestones executes a task's accept check and gate entries in order inside
// checkout c. trunkChecks and trunkGates MUST come from trunk so a builder
// cannot weaken or tamper with checks or gates in its branch.
func RunMilestones(ctx context.Context, r Runner, c Checkout, tk task.Task, trunkChecks []trunk.File, trunkGates []Gate, logsDir string) ([]MilestoneResult, error) {
	return RunMilestonesWithTiers(ctx, r, c, tk, trunkChecks, trunkGates, TierCommands{}, nil, logsDir)
}

// RunMilestonesWithTiers executes a task's accept check and gate entries in
// order inside checkout c, resolving accept.gate names first against
// trunkGates (docs/spindle/gates/<name>/gate.toml) and falling back to
// configured [gates] tier commands ("edited", "affected", "full") from tiers.
func RunMilestonesWithTiers(ctx context.Context, r Runner, c Checkout, tk task.Task, trunkChecks []trunk.File, trunkGates []Gate, tiers TierCommands, changed []string, logsDir string) ([]MilestoneResult, error) {
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return nil, err
	}
	checksDir, cleanupChecks, err := materializeChecks(trunkChecks)
	if err != nil {
		return nil, err
	}
	defer cleanupChecks()

	gateByName := map[string]Gate{}
	for _, g := range trunkGates {
		gateByName[g.Name] = g
	}

	var results []MilestoneResult
	for i, a := range tk.Accept {
		switch {
		case a.Check != "":
			logPath := filepath.Join(logsDir, fmt.Sprintf("check-%d.log", i))
			res, err := runMilestoneCheck(ctx, r, c, checksDir, a, logPath)
			if err != nil {
				return results, err
			}
			results = append(results, MilestoneResult{
				Index:  i,
				Rule:   a.Rule,
				Kind:   MilestoneCheck,
				Result: res,
				Log:    logPath,
			})
		case a.Gate != "":
			logPath := filepath.Join(logsDir, fmt.Sprintf("gate-%d-%s.log", i, a.Gate))
			if g, ok := gateByName[a.Gate]; ok {
				res, err := Run(ctx, r, c, g, logPath)
				if err != nil {
					return results, err
				}
				results = append(results, MilestoneResult{
					Index:  i,
					Rule:   a.Rule,
					Kind:   MilestoneGate,
					Gate:   a.Gate,
					Result: res,
					Log:    logPath,
				})
				continue
			}
			if tier, tierCmd, ok := tiers.CommandFor(a.Gate); ok {
				res, err := runMilestoneTier(ctx, r, c, tier, tierCmd, changed, logPath)
				if err != nil {
					return results, err
				}
				results = append(results, MilestoneResult{
					Index:  i,
					Rule:   a.Rule,
					Kind:   MilestoneGate,
					Gate:   a.Gate,
					Result: res,
					Log:    logPath,
				})
				continue
			}
			results = append(results, MilestoneResult{
				Index: i,
				Rule:  a.Rule,
				Kind:  MilestoneGate,
				Gate:  a.Gate,
				Result: Result{
					Outcome: CouldNotRun,
					Why:     fmt.Sprintf("gate %q is not on trunk", a.Gate),
				},
				Log: logPath,
			})
		}
	}
	return results, nil
}

// acquireMilestoneHeavyGateSlot acquires a host-scoped heavy-gate slot before
// starting the execution timer for full-tier acceptance milestones. Tests may
// override it.
var acquireMilestoneHeavyGateSlot = jobs.AcquireGateSlot

func runMilestoneTier(ctx context.Context, r Runner, c Checkout, tier Tier, cmd string, changed []string, logPath string) (Result, error) {
	if tier == TierFull {
		release, err := acquireMilestoneHeavyGateSlot(ctx, "full", 0)
		if err != nil {
			return Result{}, fmt.Errorf("milestone gate %s: acquire slot: %w", tier, err)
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
	start := time.Now()
	exit, err := r.Run(ctx, Command{
		Line:  cmd,
		Dir:   c.Dir,
		Env:   env,
		Limit: limit,
		Log:   logPath,
	})
	if err != nil {
		return Result{}, fmt.Errorf("milestone gate %s: %w", tier, err)
	}
	res := Result{Exit: exit, Took: time.Since(start)}
	res.Outcome, res.Why = judge(exit, limit, logPath)
	return res, nil
}

// CompareMilestones compares an earlier milestone run against a newer one,
// highlighting milestones that hold, still fail, or held before and broke.
func CompareMilestones(prev, curr []MilestoneResult) []MilestoneDiff {
	prevPassed := map[string]bool{}
	for _, r := range prev {
		if r.Result.Outcome == Passed {
			prevPassed[r.Rule] = true
		}
	}
	var out []MilestoneDiff
	for _, r := range curr {
		d := MilestoneDiff{Rule: r.Rule, Why: r.Result.Why}
		switch r.Result.Outcome {
		case Passed:
			d.Status = MilestoneHolds
		case CouldNotRun:
			d.Status = MilestoneError
		case Failed:
			if prevPassed[r.Rule] {
				d.Status = MilestoneRegressed
			} else {
				d.Status = MilestoneStillFails
			}
		}
		out = append(out, d)
	}
	return out
}

func runMilestoneCheck(ctx context.Context, r Runner, c Checkout, checksDir string, a task.Accept, logPath string) (Result, error) {
	budget := defaultBudget
	if a.Budget != "" {
		if parsed, err := time.ParseDuration(a.Budget); err == nil && parsed > 0 {
			budget = parsed
		}
	}
	limit := limitFactor * budget
	start := time.Now()
	exit, err := r.Run(ctx, Command{
		Line: a.Check,
		Dir:  c.Dir,
		Env: []string{
			"SPINDLE_CHECKS=" + checksDir,
			"SPINDLE_COMMIT=" + c.Commit,
		},
		Limit: limit,
		Log:   logPath,
	})
	if err != nil {
		return Result{}, fmt.Errorf("milestone check %q: %w", a.Rule, err)
	}
	res := Result{Exit: exit, Took: time.Since(start)}
	res.Outcome, res.Why = judge(exit, limit, logPath)
	return res, nil
}

// materializeChecks writes trunk's task checks/ files to a temporary directory
// outside the checkout and returns its path and cleanup function.
func materializeChecks(files []trunk.File) (string, func(), error) {
	dir, err := os.MkdirTemp("", "spindle-checks-*")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = removeAll(dir) }
	for _, f := range files {
		rel, err := checkRelPath(f.Path)
		if err != nil {
			cleanup()
			return "", func() {}, err
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			cleanup()
			return "", func() {}, err
		}
		mode := os.FileMode(0o600)
		if f.Exec {
			mode = 0o700
		}
		if err := os.WriteFile(target, f.Data, mode); err != nil {
			cleanup()
			return "", func() {}, err
		}
	}
	return dir, cleanup, nil
}

// checkRelPath strips any leading ".../checks/" prefix from a trunk file path
// and rejects paths that could escape the temporary checks directory.
func checkRelPath(p string) (string, error) {
	rel := filepath.Base(p)
	const marker = "/checks/"
	if i := strings.Index(p, marker); i >= 0 {
		rel = p[i+len(marker):]
	}
	if rel == "" || strings.Contains(rel, `\`) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", fmt.Errorf("milestone check path %q escapes checks directory", p)
	}
	return rel, nil
}
