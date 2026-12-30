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

	"github.com/BurntSushi/toml"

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
	// Timeout bounds each preflight or subprocess check; <= 0 defaults to 15s.
	Timeout time.Duration
}

const (
	defaultPreflightTimeout = 15 * time.Second
	controlRelPath          = "docs/spindle/control.toml"
	tasksRelPath            = "docs/spindle/tasks"
)

var (
	minGitVersion = [2]int{2, 41}
	gitVerPattern = regexp.MustCompile(`^git version (\d+)\.(\d+)`)
)

// TaskGraphChecks returns a Check covering task-graph prerequisites: git 2.41+
// (for GIT_ATTR_SOURCE), gh CLI availability, and harness Preflight readiness.
// Harnesses configured by docs/spindle/control.toml (or the default profile
// when docs/spindle/tasks/ exists) warn on failure; unconfigured registered
// harnesses report informational findings so unused harnesses do not fail doctor.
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
		out = append(out, checkHarnesses(repoRoot, opts.Harnesses(), timeout)...)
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

func checkHarnesses(repoRoot string, harnesses map[string]session.Harness, timeout time.Duration) []Finding {
	configured, parseWarn := configuredHarnesses(repoRoot)
	var out []Finding
	if parseWarn != "" {
		out = append(out, Finding{Warn: true, Text: parseWarn})
	}
	names := map[string]bool{}
	for name := range harnesses {
		names[name] = true
	}
	for name := range configured {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		h := harnesses[name]
		req := configured[name]
		if h == nil {
			out = append(out, Finding{Warn: true, Text: fmt.Sprintf("harness %s: not supported by this version of spindle", name)})
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := h.Preflight(ctx, repoRoot)
		cancel()
		if err == nil {
			out = append(out, Finding{Text: fmt.Sprintf("harness %s: ready", name)})
			continue
		}
		if req {
			out = append(out, Finding{Warn: true, Text: fmt.Sprintf("harness %s: %v", name, err)})
		} else {
			out = append(out, Finding{Info: true, Text: fmt.Sprintf("harness %s (not configured): %v", name, err)})
		}
	}
	return out
}

// configuredHarnesses returns the set of harness names required by repoRoot's
// task-graph configuration, plus an optional warning if control.toml cannot be
// read or parsed.
func configuredHarnesses(repoRoot string) (map[string]bool, string) {
	controlPath := filepath.Join(repoRoot, filepath.FromSlash(controlRelPath))
	data, err := os.ReadFile(controlPath)
	if errors.Is(err, fs.ErrNotExist) {
		if fi, serr := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(tasksRelPath))); serr == nil && fi.IsDir() {
			return map[string]bool{"claude-code": true}, ""
		}
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("%s: %v", controlRelPath, err)
	}
	var cfg struct {
		Profile  string `toml:"profile"`
		Profiles map[string]struct {
			Harness string `toml:"harness"`
		} `toml:"profiles"`
	}
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return nil, fmt.Sprintf("%s: %v", controlRelPath, err)
	}
	req := map[string]bool{}
	for _, p := range cfg.Profiles {
		h := strings.TrimSpace(p.Harness)
		if h == "" {
			h = "claude-code"
		}
		req[h] = true
	}
	if _, hasBig := cfg.Profiles["big"]; !hasBig && (cfg.Profile == "" || cfg.Profile == "big") {
		req["claude-code"] = true
	}
	return req, ""
}
