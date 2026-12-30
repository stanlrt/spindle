package gate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
)

// Command is one line for the shell.
type Command struct {
	Line string
	Dir  string
	// Env is added to the variables of this process.
	Env []string
	// Limit is the time after which the command is ended.
	Limit time.Duration
	// Log is the file that gets all output. An old one is replaced.
	Log string
	// Out is the file that gets the standard output in place of Log, or "".
	Out string
}

// Exit is how a command ended.
type Exit struct {
	// Code is the exit code, or 128 plus the number of the signal that ended
	// the command. It says nothing after TimedOut.
	Code int
	// Signaled tells that a signal ended the command itself.
	Signaled bool
	TimedOut bool
}

// maxSignal is the last ordinary signal. The system never sends one of those
// after it by itself.
const maxSignal = 31

// killed reports that a signal ended the command, or a process of it. Of the
// second one a shell tells only by its own exit code.
func (e Exit) killed() bool {
	return e.Signaled || e.Code > 128 && e.Code <= 128+maxSignal
}

// notStarted reports the codes of a shell for a program that it cannot
// execute or does not find.
func (e Exit) notStarted() bool { return e.Code == 126 || e.Code == 127 }

// Runner runs commands. It returns only when the command and the processes
// that it started have ended, except for those that hide from it. Each
// implementation says which ones can. The error is that of ctx, or a fault of
// this machine by which the command did not start or does not end.
type Runner interface {
	Run(ctx context.Context, c Command) (Exit, error)
}

// Checkout is a working tree with one commit checked out.
type Checkout struct {
	Dir    string
	Commit string // the full object id
}

// Outcome is what a run says about the rule.
type Outcome string

// The outcomes. CouldNotRun says nothing about the rule.
const (
	Passed      Outcome = "passed"
	Failed      Outcome = "failed"
	CouldNotRun Outcome = "could not run"
)

// couldNotRun is the exit code of a command that could not do its work, as
// when another machine is offline.
const couldNotRun = 75

// limitFactor times the budget is the time limit of a run.
const limitFactor = 3

// Result is one run of a gate.
type Result struct {
	Outcome Outcome
	// Why says it in words, with the name of the log.
	Why  string
	Exit Exit
	Took time.Duration
	// Changed lists the files that the result depends on and that changed during
	// the run. The result then belongs to no known content and must not be
	// stored.
	Changed []string
}

// repoAt is a working tree for the git commands of this package. The hooks and
// the file monitor of the user are about the user's own checkouts, so they do
// not run. The user's checkout may also be sparse or take files for unchanged,
// and a gate must see all.
func repoAt(dir string) *gitx.Repo {
	return &gitx.Repo{Root: dir, Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"}}
}

// Run runs a gate in a clean checkout. It refuses a checkout in which an input
// of the gate, or a file that implements it, differs from the commit, because
// the result is about the commit.
func Run(ctx context.Context, r Runner, c Checkout, g Gate, log string) (Result, error) {
	dirty, err := changedFiles(ctx, c, g)
	if err != nil {
		return Result{}, err
	}
	if len(dirty) > 0 {
		return Result{}, fmt.Errorf("gate %s: %s is no clean checkout of %s: %q differ; if a setup command made them, let git ignore them; if git was told to skip them, as in a sparse checkout, undo that", g.Name, c.Dir, c.Commit, dirty)
	}
	limit := limitFactor * g.Budget
	start := time.Now()
	exit, err := r.Run(ctx, Command{Line: g.Cmd, Dir: c.Dir, Env: []string{"SPINDLE_COMMIT=" + c.Commit}, Limit: limit, Log: log})
	if err != nil {
		return Result{}, fmt.Errorf("gate %s: %w", g.Name, err)
	}
	res := Result{Exit: exit, Took: time.Since(start)}
	res.Outcome, res.Why = judge(exit, limit, log)
	res.Changed, err = changedFiles(ctx, c, g)
	return res, err
}

func judge(e Exit, limit time.Duration, log string) (Outcome, string) {
	switch {
	case e.TimedOut:
		return CouldNotRun, fmt.Sprintf("it was ended after %s, three times its budget; see %s", limit, log)
	case e.Code == 0:
		return Passed, "it ended with exit code 0"
	case e.Code == couldNotRun:
		return CouldNotRun, fmt.Sprintf("it says so with exit code %d; see %s", couldNotRun, log)
	case e.Signaled:
		return Failed, fmt.Sprintf("signal %d ended it; see %s", e.Code-128, log)
	}
	return Failed, fmt.Sprintf("it ended with exit code %d; see %s", e.Code, log)
}

// changedFiles lists the files that a result of the gate depends on and that
// differ from the commit. It includes those that git does not track, and those
// that git was told to skip, because it does not look at them. "HEAD" stands
// for another commit.
func changedFiles(ctx context.Context, c Checkout, g Gate) ([]string, error) {
	repo := repoAt(c.Dir)
	out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"},
		"status", "--porcelain=v2", "--branch", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	var changed []string
	head := ""
	for _, row := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		kind, rest, _ := strings.Cut(row, " ")
		fields := 0 // before the path
		switch kind {
		case "#":
			if oid, ok := strings.CutPrefix(rest, "branch.oid "); ok {
				head = oid
			}
			continue
		case "?":
		case "1":
			fields = 7
		case "u":
			fields = 9
		default:
			return nil, fmt.Errorf("gate: unexpected row of git status %q", row)
		}
		words := strings.SplitN(rest, " ", fields+1)
		if len(words) != fields+1 {
			return nil, fmt.Errorf("gate: unexpected row of git status %q", row)
		}
		if file := words[fields]; g.dependsOn(file) {
			changed = append(changed, file)
		}
	}
	if head != c.Commit {
		changed = append(changed, "HEAD")
	}
	skipped, err := skippedFiles(ctx, repo)
	for _, file := range skipped {
		if g.dependsOn(file) && !slices.Contains(changed, file) {
			changed = append(changed, file)
		}
	}
	return changed, err
}

// skippedFiles lists the files whose changes git does not report: those outside
// a sparse checkout and those that are assumed to be unchanged.
func skippedFiles(ctx context.Context, repo *gitx.Repo) ([]string, error) {
	out, err := repo.Run(ctx, nil, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}
	var skipped []string
	for _, row := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		// "S" marks the first kind, and a small letter the second one.
		if tag, file, _ := strings.Cut(row, " "); tag == "S" || tag != strings.ToUpper(tag) {
			skipped = append(skipped, file)
		}
	}
	return skipped, nil
}

// Versions runs the command that names the versions of the tools and returns
// what it prints to its standard output. The rest goes only to the log, because
// a warning is no version. Without such a command it returns "".
func Versions(ctx context.Context, r Runner, c Checkout, g Gate, log string) (string, error) {
	if g.Versions == "" {
		return "", nil
	}
	file, err := os.CreateTemp("", "spindle-versions-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return "", err
	}
	exit, err := r.Run(ctx, Command{Line: g.Versions, Dir: c.Dir, Limit: limitFactor * g.Budget, Log: log, Out: file.Name()})
	if err == nil && (exit.TimedOut || exit.Code != 0) {
		err = errors.New(ended("the versions command", exit, log))
	}
	if err != nil {
		return "", fmt.Errorf("gate %s: %w", g.Name, err)
	}
	out, err := os.ReadFile(file.Name())
	if err == nil && strings.TrimSpace(string(out)) == "" {
		err = fmt.Errorf("gate %s: the versions command printed nothing to its standard output; see %s", g.Name, log)
	}
	return string(out), err
}

// ended says how a command that had to succeed failed.
func ended(what string, e Exit, log string) string {
	switch {
	case e.TimedOut:
		return fmt.Sprintf("%s was ended at its time limit; see %s", what, log)
	case e.Signaled:
		return fmt.Sprintf("%s was ended by signal %d; see %s", what, e.Code-128, log)
	}
	return fmt.Sprintf("%s ended with exit code %d; see %s", what, e.Code, log)
}
