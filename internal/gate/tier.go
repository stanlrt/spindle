package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Tier controls how broadly gates run. Edited and Affected accelerate the inner
// loop and pre-review; Full is uncached whole-repo verification and remains the
// authority for landing.
type Tier string

// The three gate tiers.
const (
	TierEdited   Tier = "edited"
	TierAffected Tier = "affected"
	TierFull     Tier = "full"
)

// ParseTier parses a tier name. Empty defaults to TierEdited.
func ParseTier(s string) (Tier, error) {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "", string(TierEdited):
		return TierEdited, nil
	case string(TierAffected):
		return TierAffected, nil
	case string(TierFull):
		return TierFull, nil
	default:
		return "", fmt.Errorf("unknown tier %q; valid tiers: edited, affected, full", s)
	}
}

// TierCommands holds optional repository-configured commands for each tier
// (configured under [gates] in .spindle.toml).
type TierCommands struct {
	Edited   string
	Affected string
	Full     string
}

// CommandFor returns the tier and configured shell command when name matches a
// configured [gates] tier ("edited", "affected", or "full"), or ("", "", false)
// otherwise.
func (tc TierCommands) CommandFor(name string) (Tier, string, bool) {
	switch Tier(name) {
	case TierEdited:
		if cmd := strings.TrimSpace(tc.Edited); cmd != "" {
			return TierEdited, cmd, true
		}
	case TierAffected:
		if cmd := strings.TrimSpace(tc.Affected); cmd != "" {
			return TierAffected, cmd, true
		}
	case TierFull:
		if cmd := strings.TrimSpace(tc.Full); cmd != "" {
			return TierFull, cmd, true
		}
	}
	return "", "", false
}

// SelectForTier selects the gates to run for a tier. Withdrawn gates (Blocks ==
// No) are excluded.
//
//   - TierEdited: AtEdit gates whose inputs match changed files.
//   - TierAffected: fallback glob selection matching changed files when no repo
//     affected command is configured.
//   - TierFull: all active gates (both AtEdit and AtLanding), uncached.
func SelectForTier(gates []Gate, tier Tier, changed []string) []Gate {
	var active []Gate
	for _, g := range gates {
		if g.Blocks != No {
			active = append(active, g)
		}
	}
	switch tier {
	case TierFull:
		return active
	case TierEdited, TierAffected:
		return Select(active, changed, false)
	default:
		return nil
	}
}

// GateRunResult records the outcome of running one gate.
type GateRunResult struct {
	Gate   Gate
	Result Result
	Log    string
}

// TierReport summarizes one execution of RunTier.
type TierReport struct {
	Tier       Tier
	Delegated  bool
	Command    string
	CommandLog string
	CommandRes Result
	Fallback   string
	Changed    []string
	Results    []GateRunResult
	Took       time.Duration
}

// Passed reports whether every executed gate and any delegated tier command
// passed.
func (r TierReport) Passed() bool {
	if r.Delegated && r.CommandRes.Outcome != Passed {
		return false
	}
	for _, gr := range r.Results {
		if gr.Result.Outcome != Passed {
			return false
		}
	}
	return true
}

// BlockingPassed reports whether the delegated tier command (if any) and every
// blocking gate passed. Proposed gate failures are informational and do not
// fail BlockingPassed.
func (r TierReport) BlockingPassed() bool {
	if r.Delegated && r.CommandRes.Outcome != Passed {
		return false
	}
	for _, gr := range r.Results {
		if gr.Gate.Blocks == Yes && gr.Result.Outcome != Passed {
			return false
		}
	}
	return true
}

// RunWorktree runs a gate in a working tree that may hold uncommitted edits
// (for developer inner-loop `spindle gate run`). Unlike Run, it does not reject
// dirty files.
func RunWorktree(ctx context.Context, r Runner, dir, commit string, g Gate, log string) (Result, error) {
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		return Result{}, err
	}
	budget := g.Budget
	if budget <= 0 {
		budget = defaultBudget
	}
	limit := limitFactor * budget
	start := time.Now()
	exit, err := r.Run(ctx, Command{
		Line:  g.Cmd,
		Dir:   dir,
		Env:   []string{"SPINDLE_COMMIT=" + commit},
		Limit: limit,
		Log:   log,
	})
	if err != nil {
		return Result{}, fmt.Errorf("gate %s: %w", g.Name, err)
	}
	res := Result{Exit: exit, Took: time.Since(start)}
	res.Outcome, res.Why = judge(exit, limit, log)
	return res, nil
}

// defaultTierLimit caps a repo-configured tier command.
const defaultTierLimit = 30 * time.Minute

// RunTier executes the requested gate tier in dir.
//
//   - edited: delegates to cfg.Edited if configured; otherwise runs
//     SelectForTier(gates, TierEdited, changed).
//   - affected: delegates to cfg.Affected if configured; otherwise falls back
//     cleanly to edited-file gate selection and records TierReport.Fallback.
//   - full: uncached whole-repo verification — runs all active gates (including
//     AtLanding) and cfg.Full if configured.
func RunTier(ctx context.Context, r Runner, dir, commit string, gates []Gate, tier Tier, changed []string, cfg TierCommands, logsDir string) (TierReport, error) {
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return TierReport{}, err
	}
	start := time.Now()
	rep := TierReport{Tier: tier, Changed: slices.Clone(changed)}
	runDelegated := func(cmd string) error {
		logPath := filepath.Join(logsDir, "tier-"+string(tier)+".log")
		env := []string{
			"SPINDLE_COMMIT=" + commit,
			"SPINDLE_TIER=" + string(tier),
		}
		if len(changed) > 0 {
			env = append(env, "SPINDLE_CHANGED="+strings.Join(changed, "\n"))
		}
		cmdStart := time.Now()
		exit, err := r.Run(ctx, Command{
			Line:  cmd,
			Dir:   dir,
			Env:   env,
			Limit: defaultTierLimit,
			Log:   logPath,
		})
		if err != nil {
			return fmt.Errorf("tier %s command: %w", tier, err)
		}
		res := Result{Exit: exit, Took: time.Since(cmdStart)}
		res.Outcome, res.Why = judge(exit, defaultTierLimit, logPath)
		rep.Delegated = true
		rep.Command = cmd
		rep.CommandLog = logPath
		rep.CommandRes = res
		return nil
	}

	var selected []Gate
	switch tier {
	case TierEdited:
		if strings.TrimSpace(cfg.Edited) != "" {
			if err := runDelegated(cfg.Edited); err != nil {
				return rep, err
			}
			rep.Took = time.Since(start)
			return rep, nil
		}
		selected = SelectForTier(gates, TierEdited, changed)
	case TierAffected:
		if strings.TrimSpace(cfg.Affected) != "" {
			if err := runDelegated(cfg.Affected); err != nil {
				return rep, err
			}
			rep.Took = time.Since(start)
			return rep, nil
		}
		rep.Fallback = "no affected command configured in .spindle.toml [gates]; falling back to edited-file gate selection"
		selected = SelectForTier(gates, TierEdited, changed)
	case TierFull:
		if strings.TrimSpace(cfg.Full) != "" {
			if err := runDelegated(cfg.Full); err != nil {
				return rep, err
			}
		}
		selected = SelectForTier(gates, TierFull, changed)
	default:
		return rep, fmt.Errorf("unknown tier %q", tier)
	}

	for _, g := range selected {
		logPath := filepath.Join(logsDir, g.Name+".log")
		res, err := RunWorktree(ctx, r, dir, commit, g, logPath)
		if err != nil {
			return rep, err
		}
		rep.Results = append(rep.Results, GateRunResult{Gate: g, Result: res, Log: logPath})
	}
	rep.Took = time.Since(start)
	return rep, nil
}

// ChangedSince lists the paths changed in dir relative to base (or HEAD if base
// is empty), including committed changes since base, staged/unstaged changes,
// and untracked non-ignored files. Paths are slash-separated and sorted.
func ChangedSince(ctx context.Context, dir, base string) ([]string, error) {
	repo := &gitx.Repo{Root: dir, Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false"}}
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !trunk.TaskFile(p) {
			seen[p] = true
		}
	}
	if base != "" {
		out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"}, "diff", "--name-only", "-z", base)
		if err != nil {
			return nil, err
		}
		for _, p := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
			add(p)
		}
	} else {
		for _, args := range [][]string{
			{"diff", "--name-only", "-z"},
			{"diff", "--cached", "--name-only", "-z"},
		} {
			out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"}, args...)
			if err != nil {
				return nil, err
			}
			for _, p := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
				add(p)
			}
		}
	}
	untracked, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"}, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, p := range strings.Split(strings.TrimSuffix(string(untracked), "\x00"), "\x00") {
		add(p)
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}

const lastGreenFile = "last-green"

// LastGreen returns the commit recorded by the last green gate run in dir, or
// "" when none is recorded.
func LastGreen(spindleDir string) string {
	data, err := os.ReadFile(filepath.Join(spindleDir, lastGreenFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SaveLastGreen records commit as the baseline for subsequent `edited` tier
// runs.
func SaveLastGreen(spindleDir, commit string) error {
	if commit == "" {
		return nil
	}
	if err := os.MkdirAll(spindleDir, 0o755); err != nil {
		return err
	}
	return atomicfile.Write(spindleDir, lastGreenFile, []byte(commit+"\n"), 0o644)
}
