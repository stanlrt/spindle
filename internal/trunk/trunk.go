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
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
)

// The branches of a task. A builder works on the first one. The second one
// carries its candidate on the remote.
const (
	builderPrefix   = "spindle/"
	candidatePrefix = "spindle-ready/"
)

// BuilderBranch is the branch on which a builder works on the task.
func BuilderBranch(id string) string { return builderPrefix + id }

// CandidateBranch is the branch on the remote that carries the candidate.
func CandidateBranch(id string) string { return candidatePrefix + id }

// CandidateID returns the task whose candidate the branch carries.
func CandidateID(branch string) (id string, ok bool) {
	return strings.CutPrefix(branch, candidatePrefix)
}

// ErrMoved means that others changed trunk each time before the push arrived.
var ErrMoved = errors.New("trunk moved during every try")

// SetupError says what the repository lacks before its trunk can be used.
type SetupError struct{ Rule, Fix string }

func (e *SetupError) Error() string { return e.Rule + "; " + e.Fix }

// Trunk is the default branch of a repository's remote.
type Trunk struct {
	Remote, Branch string
	repo           *gitx.Repo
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

// fetchTries covers other spindle processes that fetch at the same moment.
const fetchTries = 5

// Fetch updates the local copy of trunk. The error is a *SetupError when trunk
// has another name now, a *RefusedError, ErrNoAnswer, or a fault of this
// machine.
func (t *Trunk) Fetch(ctx context.Context) error {
	// The forced refspec follows a trunk that was rewound. FETCH_HEAD belongs
	// to the user, and so do the submodules, whose servers may be away.
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", t.Remote, "+refs/heads/" + t.Branch + ":" + t.ref()}
	for try := 1; ; try++ {
		_, err := t.server(ctx, args...)
		switch {
		case err == nil:
			return nil
		case strings.Contains(err.Error(), "couldn't find remote ref"):
			return unknownBranch(t.Remote, fmt.Sprintf("%s has no branch %q any more", t.Remote, t.Branch))
		case !strings.Contains(err.Error(), "cannot lock ref"):
			return err
		case try == fetchTries:
			// The server is fine, so this is not ErrNoAnswer.
			return fmt.Errorf("trunk: git cannot update %s; when no other git runs in this repository, delete the lock file that git names: %s", t.ref(), gitWords(err))
		default:
			// Another process updated the ref first.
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
