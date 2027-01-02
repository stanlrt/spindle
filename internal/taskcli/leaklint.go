package taskcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/dispatch"
)

const leakLintBinary = "leak-lint"

// LeakLintRunner locates and executes the leak-lint binary for draft scanning.
// Callers may inject custom implementations via WithLeakLintRunner for
// deterministic testing.
type LeakLintRunner struct {
	// LookPath locates the named executable (defaults to exec.LookPath).
	LookPath func(file string) (string, error)
	// Run executes bin with args in dir and returns combined stdout/stderr
	// output and any error (defaults to exec.CommandContext with Dir = dir).
	Run func(ctx context.Context, dir, bin string, args []string) ([]byte, error)
}

func (r LeakLintRunner) lookPath(file string) (string, error) {
	if r.LookPath != nil {
		return r.LookPath(file)
	}
	return exec.LookPath(file)
}

func (r LeakLintRunner) run(ctx context.Context, dir, bin string, args []string) ([]byte, error) {
	if r.Run != nil {
		return r.Run(ctx, dir, bin, args)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

type leakLintError struct {
	msg string
}

func (e *leakLintError) Error() string { return e.msg }

// loadLeakLintConfig reads [leak_lint] from .spindle.toml in repoRoot (falling
// back to mainRoot if absent in a linked worktree). Missing .spindle.toml
// returns DefaultLeakLintConfig. If .spindle.toml has unrelated errors (such
// as max_tasks = 0), it falls back to extracting [leak_lint] so dispatch.Add
// can report repository/control errors in its standard order.
func loadLeakLintConfig(repoRoot, mainRoot string) (dispatch.LeakLintConfig, error) {
	paths := []string{filepath.Join(repoRoot, dispatch.ControlFile)}
	if mainRoot != "" && mainRoot != repoRoot {
		paths = append(paths, filepath.Join(mainRoot, dispatch.ControlFile))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return dispatch.LeakLintConfig{}, fmt.Errorf("read %s: %w", dispatch.ControlFile, err)
		}
		if ctrl, err := dispatch.ParseControl(data); err == nil {
			return ctrl.LeakLint, nil
		}
		// Fall back to decoding [leak_lint] alone so unrelated .spindle.toml
		// errors do not mask earlier dispatch.Add checks (e.g. missing remote).
		var doc struct {
			LeakLint struct {
				Enabled  *bool   `toml:"enabled"`
				Required *bool   `toml:"required"`
				Only     *string `toml:"only"`
			} `toml:"leak_lint"`
		}
		if _, err := toml.Decode(string(data), &doc); err != nil {
			return dispatch.DefaultLeakLintConfig(), nil
		}
		cfg := dispatch.DefaultLeakLintConfig()
		if doc.LeakLint.Enabled != nil {
			cfg.Enabled = *doc.LeakLint.Enabled
		}
		if doc.LeakLint.Required != nil {
			cfg.Required = *doc.LeakLint.Required
		}
		if doc.LeakLint.Only != nil {
			cfg.Only = *doc.LeakLint.Only
		}
		return cfg, nil
	}
	return dispatch.DefaultLeakLintConfig(), nil
}

// runLeakLintOnDrafts runs `leak-lint scan [flags] <draftDirs...>` with Dir set
// to repoRoot so .leak-lint.toml at the repository root is honored.
// When leak-lint is absent and required = false, it returns a non-fatal notice
// string and a nil error so callers can surface it after validation succeeds.
func runLeakLintOnDrafts(ctx context.Context, repoRoot string, cfg dispatch.LeakLintConfig, dirs []string, runner LeakLintRunner, stderr io.Writer) (string, error) {
	if !cfg.Enabled || len(dirs) == 0 {
		return "", nil
	}
	absDirs := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		full, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("resolve draft path %q: %w", dir, err)
		}
		if _, err := os.Stat(full); err != nil {
			// Let dispatch.Repo.Add report missing/unreadable draft folders cleanly.
			return "", nil
		}
		absDirs = append(absDirs, full)
	}

	bin, err := runner.lookPath(leakLintBinary)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			if !cfg.Required {
				return "spindle: leak-lint not found on PATH; skipping draft leak scan (install from https://github.com/stanlrt/leak-lint or set [leak_lint] enabled = false)", nil
			}
			return "", &leakLintError{
				msg: "leak-lint is required by [leak_lint] in .spindle.toml but was not found on PATH; install it from https://github.com/stanlrt/leak-lint (for example: brew install stanlrt/tap/leak-lint or cargo install leak-lint)",
			}
		}
		return "", &leakLintError{msg: fmt.Sprintf("could not locate leak-lint: %v", err)}
	}

	baseArgs := []string{"scan"}
	for _, name := range []string{".leak-lint.toml", "leak-lint.toml"} {
		cfgPath := filepath.Join(repoRoot, name)
		if info, err := os.Stat(cfgPath); err == nil && !info.IsDir() {
			baseArgs = append(baseArgs, "--config", cfgPath)
			break
		}
	}
	if cfg.Only != "" {
		baseArgs = append(baseArgs, "--only", cfg.Only)
	}

	for _, dir := range absDirs {
		args := append(append([]string(nil), baseArgs...), dir)
		out, err := runner.run(ctx, repoRoot, bin, args)
		if err != nil {
			if len(out) > 0 {
				_, _ = stderr.Write(out)
				if out[len(out)-1] != '\n' {
					_, _ = io.WriteString(stderr, "\n")
				}
			}
			return "", &leakLintError{
				msg: "leak-lint scan found issues in task draft(s); fix the findings above before running spindle task add",
			}
		}
	}
	return "", nil
}

func (c *call) checkLeakLint(r *dispatch.Repo, dirs []string) (notice string, code int, blocked bool) {
	repoRoot := r.Root()
	if repoRoot == "" {
		repoRoot = r.MainRoot()
	}
	cfg, err := loadLeakLintConfig(repoRoot, r.MainRoot())
	if err != nil {
		return "", c.refuse(err.Error(), addUsage), true
	}
	notice, err = runLeakLintOnDrafts(c.ctx, repoRoot, cfg, dirs, c.leakLint, c.stderr)
	if err != nil {
		var llErr *leakLintError
		if errors.As(err, &llErr) {
			return "", c.refuse(llErr.msg, addUsage), true
		}
		return "", c.fail(err, addUsage), true
	}
	return notice, ok, false
}
