package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/session"
)

// TaskGraphOptions configures the task-graph readiness checks for doctor.
type TaskGraphOptions struct {
	// Harnesses returns the registered task-graph session harnesses by name.
	Harnesses func() map[string]session.Harness
	// GitVersion returns the output of `git version`; nil runs git on PATH.
	GitVersion func(ctx context.Context) (string, error)
	// LookPath locates a program on PATH; nil uses exec.LookPath.
	LookPath func(file string) (string, error)
	// Getenv reads an environment variable; nil uses os.Getenv.
	Getenv func(string) string
	// NumCPU returns the host CPU count; nil uses runtime.NumCPU.
	NumCPU func() int
	// RAMBytes returns total host RAM in bytes; nil probes the host OS.
	RAMBytes func() (uint64, bool)
	// Timeout bounds each preflight or subprocess check; <= 0 defaults to 15s.
	Timeout time.Duration
}

const (
	defaultPreflightTimeout = 15 * time.Second
	tasksRelPath            = "docs/spindle/tasks"
)

var (
	minGitVersion = [2]int{2, 41}
	gitVerPattern = regexp.MustCompile(`^git version (\d+)\.(\d+)`)
)

// TaskGraphChecks returns a Check covering task-graph prerequisites: git 2.41+
// (for GIT_ATTR_SOURCE), gh CLI availability, resolved machine config
// (max_tasks and default profile), and harness Preflight readiness.
// Harnesses required by the active profile in .spindle.toml (or the default
// profile when docs/spindle/tasks/ exists) warn on failure; optional inactive
// profiles and unconfigured registered harnesses report informational findings
// so unused harnesses do not fail doctor.
func TaskGraphChecks(opts TaskGraphOptions) Check {
	return func(repoRoot string) []Finding {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = defaultPreflightTimeout
		}
		var out []Finding
		out = append(out, checkGitVersion(opts.GitVersion, timeout))
		out = append(out, checkGH(opts.LookPath))
		if repoRoot == "" || opts.Harnesses == nil {
			return out
		}
		machine := dispatch.MachineEnv{
			NumCPU:   opts.NumCPU,
			RAMBytes: opts.RAMBytes,
			Getenv:   opts.Getenv,
			LookPath: opts.LookPath,
		}
		out = append(out, checkHarnesses(repoRoot, opts.Harnesses(), machine, timeout)...)
		return out
	}
}

func checkGitVersion(fn func(context.Context) (string, error), timeout time.Duration) Finding {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if fn == nil {
		fn = func(ctx context.Context) (string, error) {
			raw, err := exec.CommandContext(ctx, "git", "version").Output()
			return strings.TrimSpace(string(raw)), err
		}
	}
	out, err := fn(ctx)
	if err != nil {
		return Finding{Warn: true, Text: "git version check failed: " + err.Error()}
	}
	m := gitVerPattern.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return Finding{Warn: true, Text: fmt.Sprintf("git version printed %q; cannot verify git %d.%d+ for GIT_ATTR_SOURCE", out, minGitVersion[0], minGitVersion[1])}
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < minGitVersion[0] || (major == minGitVersion[0] && minor < minGitVersion[1]) {
		return Finding{Warn: true, Text: fmt.Sprintf("%s is too old for the task graph (GIT_ATTR_SOURCE requires git %d.%d+); install git %d.%d or newer",
			strings.TrimSpace(out), minGitVersion[0], minGitVersion[1], minGitVersion[0], minGitVersion[1])}
	}
	return Finding{Text: strings.TrimSpace(out) + " (supports GIT_ATTR_SOURCE)"}
}

func checkGH(lookPath func(string) (string, error)) Finding {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	path, err := lookPath("gh")
	if err != nil {
		return Finding{Warn: true, Text: "gh is not on PATH; spindle serve needs GitHub CLI to open pull requests"}
	}
	return Finding{Text: "gh " + path}
}

func checkHarnesses(repoRoot string, harnesses map[string]session.Harness, machine dispatch.MachineEnv, timeout time.Duration) []Finding {
	cfg, hasGraph, parseWarn := loadTaskGraphConfig(repoRoot, machine, timeout)
	var out []Finding
	if parseWarn != "" {
		out = append(out, Finding{Warn: true, Text: parseWarn})
	} else if hasGraph {
		out = append(out, Finding{
			Text: fmt.Sprintf("resolved config: max_tasks = %d (%s), profile = %s (%s)",
				cfg.MaxTasks, cfg.MaxTasksSource, cfg.Profile, cfg.ProfileSource),
		})
	}

	configuredHarnesses := map[string]bool{}
	requiredHarnesses := map[string]bool{}
	requiredPerms := map[string][]string{}
	optionalPerms := map[string][]string{}
	addPerm := func(m map[string][]string, harness, perm string) {
		if !slices.Contains(m[harness], perm) {
			m[harness] = append(m[harness], perm)
		}
	}
	if hasGraph && len(cfg.Profiles) > 0 {
		if active, ok := cfg.Profiles[cfg.Profile]; ok {
			requiredHarnesses[active.Harness] = true
			addPerm(requiredPerms, active.Harness, active.Permission)
			if active.Reviewer != "" && (cfg.Review.CrossVendor == dispatch.CrossVendorRequire || cfg.Review.CrossVendor == dispatch.CrossVendorOff) {
				if rp, ok := cfg.Profiles[active.Reviewer]; ok {
					requiredHarnesses[rp.Harness] = true
					addPerm(requiredPerms, rp.Harness, rp.Permission)
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
			p := cfg.Profiles[name]
			configuredHarnesses[p.Harness] = true
			addPerm(optionalPerms, p.Harness, p.Permission)
		}
	}

	names := map[string]bool{}
	for name := range harnesses {
		names[name] = true
	}
	for name := range configuredHarnesses {
		names[name] = true
	}

	type preflightResult struct {
		supported bool
		err       error
	}
	results := make(map[string]preflightResult, len(names))
	readyConfigured := 0
	sortedNames := slices.Sorted(maps.Keys(names))
	for _, name := range sortedNames {
		h := harnesses[name]
		if h == nil {
			results[name] = preflightResult{supported: false}
			continue
		}
		var perms []string
		if requiredHarnesses[name] {
			perms = requiredPerms[name]
		} else if configuredHarnesses[name] {
			perms = optionalPerms[name]
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := preflightHarness(ctx, h, repoRoot, perms)
		cancel()
		results[name] = preflightResult{supported: true, err: err}
		if err == nil && configuredHarnesses[name] {
			readyConfigured++
		}
	}

	for _, name := range sortedNames {
		res := results[name]
		if !res.supported {
			out = append(out, Finding{Warn: true, Text: fmt.Sprintf("harness %s: not supported by this version of spindle", name)})
			continue
		}
		if res.err == nil {
			out = append(out, Finding{Text: fmt.Sprintf("harness %s: ready", name)})
			continue
		}
		if !configuredHarnesses[name] {
			out = append(out, Finding{Info: true, Text: fmt.Sprintf("harness %s (not configured): %v", name, res.err)})
			continue
		}
		if requiredHarnesses[name] || readyConfigured == 0 {
			out = append(out, Finding{Warn: true, Text: fmt.Sprintf("harness %s: %v", name, res.err)})
		} else {
			out = append(out, Finding{Info: true, Text: fmt.Sprintf("harness %s (optional profile): %v", name, res.err)})
		}
	}

	if hasGraph && parseWarn == "" && cfg.Review.CrossVendor == dispatch.CrossVendorRequire {
		if active, ok := cfg.Profiles[cfg.Profile]; ok && active.Executor != "small" && active.Reviewer == "" {
			hasCrossVendorReady := false
			for _, p := range cfg.Profiles {
				if p.Executor == "small" {
					continue
				}
				if p.EffectiveVendor() == active.EffectiveVendor() {
					continue
				}
				if res, ok := results[p.Harness]; ok && res.supported && res.err == nil {
					hasCrossVendorReady = true
					break
				}
			}
			if !hasCrossVendorReady {
				out = append(out, Finding{
					Warn: true,
					Text: fmt.Sprintf("review.cross_vendor = \"require\", but no cross-vendor reviewer harness is ready for active profile %q (vendor %q)", active.Name, active.EffectiveVendor()),
				})
			}
		}
	}
	return out
}

func preflightHarness(ctx context.Context, h session.Harness, repoRoot string, perms []string) error {
	if pp, ok := h.(session.PermissionPreflighter); ok && len(perms) > 0 {
		for _, perm := range perms {
			if err := pp.PreflightPermission(ctx, repoRoot, perm); err != nil {
				return err
			}
		}
		return nil
	}
	return h.Preflight(ctx, repoRoot)
}

// loadTaskGraphConfig reads .spindle.toml (when present, or default settings
// when docs/spindle/tasks/ exists) and applies machine-local overrides from
// .spindle/local.toml (resolved via the main checkout root when inside a linked
// git worktree), env vars, and host auto-detection.
func loadTaskGraphConfig(repoRoot string, machine dispatch.MachineEnv, timeout time.Duration) (cfg dispatch.Control, active bool, warn string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	localRoot := dispatch.MainCheckoutRoot(ctx, repoRoot)
	cancel()

	controlPath := filepath.Join(repoRoot, dispatch.ControlFile)
	data, err := os.ReadFile(controlPath)
	if errors.Is(err, fs.ErrNotExist) {
		if fi, serr := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(tasksRelPath))); serr != nil || !fi.IsDir() {
			if _, lerr := dispatch.LoadLocalConfig(localRoot); lerr != nil {
				return dispatch.Control{}, false, lerr.Error()
			}
			return dispatch.Control{}, false, ""
		}
		data = nil
	} else if err != nil {
		return dispatch.Control{}, false, fmt.Sprintf("%s: %v", dispatch.ControlFile, err)
	}
	parsed, err := dispatch.ParseControl(data)
	if err != nil {
		return dispatch.Control{}, false, err.Error()
	}
	resolved, err := dispatch.ResolveMachineConfig(parsed, localRoot, 0, machine)
	if err != nil {
		return parsed, true, err.Error()
	}
	return resolved, true, ""
}
