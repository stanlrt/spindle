// Package gitx wraps the git commands spindle runs in a repository.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stanlrt/spindle/internal/glob"
)

// Repo is a git working tree.
type Repo struct {
	Root string
	// Config holds settings, such as "core.fsmonitor=false", that replace those
	// of the user in every command that Run and the like start.
	Config []string
}

// localEnv holds the variables that tie git to one repository, as
// "git rev-parse --local-env-vars" lists them. Git sets some of them for its
// hooks. The settings of "git -c" and GIT_CONFIG_COUNT are on that list too,
// but not here: they name no repository, and git hands them on to submodules.
var localEnv = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE", "GIT_GRAFT_FILE", "GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE", "GIT_PREFIX", "GIT_SHALLOW_FILE", "GIT_COMMON_DIR",
}

// Environ is the environment of this process without the variables that tie
// git to one repository. With them, a command in one checkout would change the
// index or the branch of another.
func Environ() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(localEnv, name)
	})
}

// Open finds the working tree that contains dir.
func Open(dir string) (*Repo, error) {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel")
	cmd.Env = Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gitx: open %s: %w: %s", dir, err, oneLine(stderr.String()))
	}
	return &Repo{Root: strings.TrimSpace(string(out))}, nil
}

// OpenCwd opens the working tree that contains the current directory and
// returns it with that directory.
func OpenCwd() (*Repo, string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, "", fmt.Errorf("gitx: working directory: %w", err)
	}
	r, err := Open(wd)
	if err != nil {
		return nil, "", err
	}
	return r, wd, nil
}

// Run runs git in r.Root with env appended to Environ and returns the raw
// stdout. On failure the error carries git's stderr.
func (r *Repo) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, env, nil, args...)
}

// stopGrace is how long git may take to remove its lock files after ctx ends,
// and how long a child that outlives git may keep the output open.
const stopGrace = 5 * time.Second

// RunInput is Run with input on stdin. On failure it still returns what git
// wrote to stdout.
func (r *Repo) RunInput(ctx context.Context, env []string, input []byte, args ...string) ([]byte, error) {
	out, _, err := r.RunWarned(ctx, env, input, args...)
	return out, err
}

// RunWarned is RunInput that also returns what git wrote to stderr, on one
// line. Some commands skip a part of their work, say so there and succeed.
func (r *Repo) RunWarned(ctx context.Context, env []string, input []byte, args ...string) (out []byte, warnings string, err error) {
	if len(args) == 0 {
		return nil, "", errors.New("gitx: Run needs a git subcommand")
	}
	var full []string
	for _, setting := range r.Config {
		full = append(full, "-c", setting)
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...)
	cmd.Dir = r.Root
	// A replace ref makes git show other content for an object than the one that
	// a push sends. No server knows of it, so spindle reads the real objects.
	cmd.Env = append(append(Environ(), "GIT_NO_REPLACE_OBJECTS=1"), env...)
	// A killed git leaves its lock files behind, and they would fail the next
	// command. Where the signal is unknown, WaitDelay kills git.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	warnings = oneLine(stderr.String())
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		err = fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, warnings)
	}
	return stdout.Bytes(), warnings, err
}

// oneLine collapses whitespace, newlines included, so an error stays on one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Git runs git with no extra env and returns trimmed stdout.
func (r *Repo) Git(ctx context.Context, args ...string) (string, error) {
	out, err := r.Run(ctx, nil, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// HeadTree returns the tree SHA of HEAD.
func (r *Repo) HeadTree(ctx context.Context) (string, error) {
	return r.Git(ctx, "rev-parse", "HEAD^{tree}")
}

// CurrentBranch returns the checked-out branch, or "" when HEAD is detached.
func (r *Repo) CurrentBranch(ctx context.Context) (string, error) {
	name, err := r.Git(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	if name == "HEAD" {
		return "", nil
	}
	return name, nil
}

// DefaultBranch returns the target of refs/remotes/<remote>/HEAD without
// the "<remote>/" prefix. The remote is the current branch's upstream
// remote, else the only remote, else "origin". ok is false when that ref is
// unset.
func (r *Repo) DefaultBranch(ctx context.Context) (name string, ok bool) {
	return r.RemoteHead(ctx, r.defaultRemote(ctx))
}

// RemoteHead returns the target of refs/remotes/<remote>/HEAD without the
// "<remote>/" prefix. ok is false when that ref is unset.
func (r *Repo) RemoteHead(ctx context.Context, remote string) (name string, ok bool) {
	prefix := "refs/remotes/" + remote + "/"
	// The full name, because git shortens it differently when a local branch is
	// named after the remote one.
	ref, err := r.Git(ctx, "symbolic-ref", "--quiet", prefix+"HEAD")
	if err != nil {
		return "", false
	}
	name, ok = strings.CutPrefix(ref, prefix)
	return name, ok && name != ""
}

// defaultRemote picks the remote whose HEAD names the default branch. The
// upstream remote is read from config, never split from "@{upstream}", since
// a remote name may contain "/".
func (r *Repo) defaultRemote(ctx context.Context) string {
	if branch, err := r.CurrentBranch(ctx); err == nil && branch != "" {
		if remote, err := r.Git(ctx, "config", "--get", "branch."+branch+".remote"); err == nil && remote != "" {
			return remote
		}
	}
	if out, err := r.Git(ctx, "remote"); err == nil {
		var names []string
		for _, n := range strings.Split(out, "\n") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		if len(names) == 1 {
			return names[0]
		}
	}
	return "origin"
}

// InitDefaultBranch returns git's init.defaultBranch; ok is false when unset.
// It is a preference for new repositories, never this repository's trunk.
func (r *Repo) InitDefaultBranch(ctx context.Context) (name string, ok bool) {
	name, err := r.Git(ctx, "config", "--get", "init.defaultBranch")
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}

// pathArgs appends "--" and the pathspecs when paths are given. A path that
// already carries pathspec magic (":(") is passed unchanged; any other is a
// glob pattern and goes through glob.ToPathspec.
func pathArgs(args []string, paths []string) []string {
	if len(paths) == 0 {
		return args
	}
	args = append(args, "--")
	for _, p := range paths {
		if strings.HasPrefix(p, ":(") {
			args = append(args, p)
			continue
		}
		args = append(args, glob.ToPathspec(p))
	}
	return args
}

// DiffNames lists the paths that differ between tree-ish a and b.
func (r *Repo) DiffNames(ctx context.Context, a, b string, paths ...string) ([]string, error) {
	args := pathArgs([]string{"diff", "--name-only", "-z", "--no-renames", a, b}, paths)
	out, err := r.Run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range strings.Split(string(out), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

// DiffQuiet reports whether a and b are equal under paths.
func (r *Repo) DiffQuiet(ctx context.Context, a, b string, paths ...string) (bool, error) {
	args := pathArgs([]string{"diff", "--quiet", a, b}, paths)
	_, err := r.Run(ctx, nil, args...)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// DiffNumstatLines returns the changed-line count between a and b under
// paths: the sum of added and deleted lines over every numstat row. Binary
// rows ("-	-	path") have no line counts and add 0.
func (r *Repo) DiffNumstatLines(ctx context.Context, a, b string, paths ...string) (int, error) {
	args := pathArgs([]string{"diff", "--numstat", "--no-renames", a, b}, paths)
	out, err := r.Run(ctx, nil, args...)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			return 0, fmt.Errorf("gitx: unexpected numstat row %q", line)
		}
		if fields[0] == "-" || fields[1] == "-" {
			continue
		}
		added, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, fmt.Errorf("gitx: numstat added count in %q: %w", line, err)
		}
		deleted, err := strconv.Atoi(fields[1])
		if err != nil {
			return 0, fmt.Errorf("gitx: numstat deleted count in %q: %w", line, err)
		}
		total += added + deleted
	}
	return total, nil
}
