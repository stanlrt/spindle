// Package gitx wraps the git commands spindle runs in a repository.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
)

// Repo is a git working tree.
type Repo struct {
	Root string
}

// Open finds the working tree that contains dir.
func Open(dir string) (*Repo, error) {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel")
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

// Run runs git in r.Root with env appended to the process environment and
// returns the raw stdout. On failure the error carries git's stderr.
func (r *Repo) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("gitx: Run needs a git subcommand")
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Root
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, oneLine(stderr.String()))
	}
	return stdout.Bytes(), nil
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
	remote := r.defaultRemote(ctx)
	ref, err := r.Git(ctx, "symbolic-ref", "--quiet", "--short", "refs/remotes/"+remote+"/HEAD")
	if err != nil {
		return "", false
	}
	name = strings.TrimPrefix(ref, remote+"/")
	if name == "" || name == ref {
		return "", false
	}
	return name, true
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
