// Package trunk reads and writes the default branch of a repository's remote.
// It works on git objects only: no checkout, index or local branch of the user
// ever changes. Its own refs, under refs/spindle/, hold the candidates that it
// pushed.
//
// A caller that wants the state of trunk calls Fetch, Tips and Read, and
// Merges for the open branches. That is one git process for each of the first
// two and two for each of the others, however many tasks there are. While the
// tips stay the same, so do the results of Read and Merges.
package trunk

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
)

// The branches of a task. A builder works on the first one. The second one
// carries its candidate on the remote. The third carries a combined candidate
// for tasks sharing a group.
const (
	builderPrefix        = "spindle/"
	candidatePrefix      = "spindle-ready/"
	groupCandidatePrefix = "spindle-group/"
)

// BuilderBranch is the branch on which a builder works on the task.
func BuilderBranch(id string) string { return builderPrefix + id }

// CandidateBranch is the branch on the remote that carries the candidate.
func CandidateBranch(id string) string { return candidatePrefix + id }

// CandidateID returns the task whose candidate the branch carries.
func CandidateID(branch string) (id string, ok bool) {
	return strings.CutPrefix(branch, candidatePrefix)
}

// GroupCandidateBranch is the branch on the remote that carries the combined
// candidate for a group of tasks.
func GroupCandidateBranch(group string) string { return groupCandidatePrefix + group }

// GroupCandidateID returns the group name whose combined candidate the branch carries.
func GroupCandidateID(branch string) (group string, ok bool) {
	return strings.CutPrefix(branch, groupCandidatePrefix)
}

// ErrMoved means that others changed trunk each time before the push arrived.
var ErrMoved = errors.New("trunk moved during every try")

// SetupError says what the repository lacks before its trunk can be used.
type SetupError struct{ Rule, Fix string }

func (e *SetupError) Error() string { return e.Rule + "; " + e.Fix }

// Trunk is the default branch of a repository's remote. A Trunk must not be
// copied after creation.
type Trunk struct {
	Remote, Branch string
	repo           *gitx.Repo
	refMu          sync.Mutex
	fetchOnce      sync.Once
	fetchSem       chan struct{}
}

func (t *Trunk) acquireFetch(ctx context.Context) (func(), error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, ctx.Err())
	}
	t.fetchOnce.Do(func() { t.fetchSem = make(chan struct{}, 1) })
	select {
	case t.fetchSem <- struct{}{}:
		return func() { <-t.fetchSem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, ctx.Err())
	}
}

// Open finds the trunk of a repository. The choice of the remote does not
// depend on the branch that is checked out, so every worktree gets the same
// trunk. The error is a *SetupError when git is too old or the repository has no
// usable remote.
func Open(ctx context.Context, repo *gitx.Repo) (*Trunk, error) {
	if err := checkVersion(ctx, repo); err != nil {
		return nil, err
	}
	out, err := repo.Git(ctx, "remote")
	if err != nil {
		return nil, err
	}
	remotes := strings.Fields(out)
	remote := "origin"
	switch {
	case len(remotes) == 0:
		return nil, &SetupError{"the repository has no remote", "add one: git remote add origin <url>"}
	case len(remotes) == 1:
		remote = remotes[0]
	case !slices.Contains(remotes, remote):
		return nil, &SetupError{
			fmt.Sprintf("the repository has several remotes (%s) and none is called origin", strings.Join(remotes, ", ")),
			"rename the one with the trunk: git remote rename <name> origin",
		}
	}
	branch, ok := repo.RemoteHead(ctx, remote)
	if !ok {
		return nil, unknownBranch(remote, "the default branch of "+remote+" is unknown")
	}
	return &Trunk{Remote: remote, Branch: branch, repo: repo}, nil
}

// minGit is the first git with every option used here. The last one to arrive
// was GIT_ATTR_SOURCE, which older versions ignore without a word.
var minGit = [2]int{2, 41}

var gitVersion = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

func checkVersion(ctx context.Context, repo *gitx.Repo) error {
	out, err := repo.Git(ctx, "version")
	if err != nil {
		return err
	}
	m := gitVersion.FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("trunk: git version printed %q", out)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < minGit[0] || major == minGit[0] && minor < minGit[1] {
		return &SetupError{out + " is too old", fmt.Sprintf("install git %d.%d or newer", minGit[0], minGit[1])}
	}
	return nil
}

func unknownBranch(remote, rule string) error {
	return &SetupError{rule, "ask the server for it: git remote set-head " + remote + " --auto"}
}

// Dir is the root of the working tree from which git runs.
func (t *Trunk) Dir() string { return t.repo.Root }

// Address is the address that trunk is fetched from.
func (t *Trunk) Address(ctx context.Context) (string, error) {
	return t.repo.Git(ctx, "remote", "get-url", t.Remote)
}

// ref is the local copy of trunk. Only Fetch and git's own push update it.
func (t *Trunk) ref() string { return "refs/remotes/" + t.Remote + "/" + t.Branch }

// fetchTries covers other spindle processes that fetch at the same moment or
// transient git 2.43 worktree-directory / ref-lock races.
const fetchTries = 5

const (
	transientRetryBase = 20 * time.Millisecond
	transientRetryMax  = 160 * time.Millisecond
)

func transientBackoff(ctx context.Context, try int) error {
	shift := min(max(try-1, 0), 10)
	wait := transientRetryBase << shift
	if wait <= 0 || wait > transientRetryMax {
		wait = transientRetryMax
	}
	minWait := wait - wait/4
	span := wait / 2
	delay := min(minWait+rand.N(span+1), transientRetryMax)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func hasWorktreeMeta(msg string) bool {
	return strings.Contains(msg, ".git/worktrees") || strings.Contains(msg, `.git\worktrees`)
}

// isTransientWorktreeErr reports whether err is a transient git 2.43
// worktree-directory race caused by a concurrent `git worktree add`/`remove`
// modifying `.git/worktrees/<name>/` non-atomically.
func isTransientWorktreeErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "bad object worktrees/") {
		return true
	}
	if strings.Contains(msg, "failed to read") &&
		(strings.Contains(msg, "commondir") || hasWorktreeMeta(msg)) &&
		(strings.Contains(msg, "No such file or directory") || strings.Contains(msg, ": Success")) {
		return true
	}
	if strings.Contains(msg, "Invalid path") &&
		hasWorktreeMeta(msg) &&
		strings.Contains(msg, "No such file or directory") {
		return true
	}
	return false
}

// isTransientRefLockErr reports whether err is a transient git ref-lock race
// (e.g. concurrent `update-ref` / `fetch` contending on `<ref>.lock` or
// `packed-refs.lock`, or parent-dir pruning mid-create). Permanent errors
// (missing objects, bad ref names, permission denied, non-fast-forward
// rejections) return false.
func isTransientRefLockErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "cannot lock ref") && strings.Contains(msg, ".lock") &&
		(strings.Contains(msg, "File exists") || strings.Contains(msg, "No such file or directory")) {
		return true
	}
	if strings.Contains(msg, "cannot lock ref") && strings.Contains(msg, "unable to create directory for") &&
		!strings.Contains(msg, "Permission denied") && !strings.Contains(msg, "Read-only file system") &&
		!strings.Contains(msg, "No space left on device") {
		return true
	}
	if strings.Contains(msg, "Unable to create") && strings.Contains(msg, ".lock") && strings.Contains(msg, "File exists") {
		return true
	}
	return false
}

// Fetch updates the local copy of trunk. The error is a *SetupError when trunk
// has another name now, a *RefusedError, ErrNoAnswer, or a fault of this
// machine.
func (t *Trunk) Fetch(ctx context.Context) error {
	release, err := t.acquireFetch(ctx)
	if err != nil {
		return err
	}
	defer release()
	// The forced refspec follows a trunk that was rewound. FETCH_HEAD belongs
	// to the user, and so do the submodules, whose servers may be away.
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", t.Remote, "+refs/heads/" + t.Branch + ":" + t.ref()}
	for try := 1; ; try++ {
		_, err := t.server(ctx, args...)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return err
		case strings.Contains(err.Error(), "couldn't find remote ref"):
			return unknownBranch(t.Remote, fmt.Sprintf("%s has no branch %q any more", t.Remote, t.Branch))
		case strings.Contains(err.Error(), "cannot lock ref") && (isTransientRefLockErr(err) || strings.Contains(err.Error(), "but expected")):
			if try == fetchTries {
				if strings.Contains(err.Error(), ".lock") {
					// The server is fine, so this is not ErrNoAnswer.
					return fmt.Errorf("trunk: git cannot update %s; when no other git runs in this repository, delete the lock file that git names: %s", t.ref(), gitWords(err))
				}
				return err
			}
			// Another process updated the ref first.
		case isTransientWorktreeErr(err), isTransientRefLockErr(err):
			if try == fetchTries {
				return err
			}
		default:
			return err
		}
		if waitErr := transientBackoff(ctx, try); waitErr != nil {
			return fmt.Errorf("%w: %w", ErrNoAnswer, waitErr)
		}
	}
}

// Tips holds the commits at the ends of the branches that matter.
type Tips struct {
	Trunk string
	// Builders maps each task with a builder branch to its last commit.
	Builders map[string]string
}

// Tips reads the local copies of trunk and all builder branches.
func (t *Trunk) Tips(ctx context.Context) (Tips, error) {
	const local = "refs/heads/" + builderPrefix
	out, err := t.repo.Git(ctx, "for-each-ref", "--format=%(objectname) %(refname)", t.ref(), local)
	if err != nil {
		return Tips{}, err
	}
	tips := Tips{Builders: map[string]string{}}
	for line := range strings.Lines(out) {
		commit, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if ref == t.ref() {
			tips.Trunk = commit
		} else if id, ok := strings.CutPrefix(ref, local); ok {
			tips.Builders[id] = commit
		}
	}
	if tips.Trunk == "" {
		return Tips{}, &SetupError{t.Remote + "/" + t.Branch + " was never fetched", "run git fetch " + t.Remote}
	}
	return tips, nil
}
