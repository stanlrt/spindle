// Package land brings finished candidates to the people who merge them. The
// callers know only that a candidate is published, not how.
package land

import (
	"context"
	"errors"
	"fmt"

	"github.com/stanlrt/spindle/internal/trunk"
)

// Candidate is the finished work of one task, as one commit on top of trunk.
type Candidate struct {
	ID     string
	Commit string
	Title  string
	Body   string
}

// Published is a candidate that waits to be merged.
type Published struct {
	// Commit is the published commit.
	Commit string
	// Ref is what a person opens to see it, such as an address.
	Ref string
}

// Publisher shows candidates to people. Each call may be repeated after a
// crash. An error is trunk.ErrNoAnswer when a later try may succeed. Else a
// person must act: a *trunk.RefusedError, a *trunk.TakenError when somebody
// else changed the published candidate, or a fault of the machine.
type Publisher interface {
	// Publish shows the candidate, in place of an earlier one of the task.
	// Before a repeated call, the caller must see on trunk that the task is
	// still open. After a merge, the call would publish the candidate again.
	Publish(ctx context.Context, c Candidate) (ref string, err error)
	// Lookup returns the published candidates of all tasks. A merged one is no
	// longer among them. So a caller that finds one missing must fetch trunk
	// after this call, to tell a merge from a rejection.
	Lookup(ctx context.Context) (map[string]Published, error)
	// Withdraw makes sure that the candidate of a task can no longer be merged,
	// also when an interrupted Publish still reaches the server.
	Withdraw(ctx context.Context, id string) error
}

// PullRequest is an open pull request from a branch of the repository itself.
type PullRequest struct {
	Commit string // the end of the branch
	URL    string
}

// NewPullRequest is a pull request to open.
type NewPullRequest struct {
	Branch, Base string
	Title, Body  string
}

// Server holds pull requests. Its errors are like those of Publisher.
type Server interface {
	// List returns the open pull requests from one branch. Those from forks are
	// left out, because a stranger can give a branch any name.
	List(ctx context.Context, branch string) ([]PullRequest, error)
	Open(ctx context.Context, pr NewPullRequest) (url string, err error)
	Close(ctx context.Context, url string) error
}

// PullRequests publishes each candidate as a pull request to trunk.
type PullRequests struct {
	Trunk  *trunk.Trunk
	Server Server
}

var _ Publisher = PullRequests{}

// Publish pushes the candidate to the branch of its task and opens a pull
// request if none is open.
func (p PullRequests) Publish(ctx context.Context, c Candidate) (string, error) {
	branch := trunk.CandidateBranch(c.ID)
	if err := p.Trunk.PushBranch(ctx, branch, c.Commit); err != nil {
		return "", err
	}
	if url, err := p.find(ctx, branch); url != "" || err != nil {
		return url, err
	}
	url, err := p.Server.Open(ctx, NewPullRequest{Branch: branch, Base: p.Trunk.Branch, Title: c.Title, Body: c.Body})
	if err != nil {
		// An earlier try that was interrupted may have arrived meanwhile, or
		// this one arrived and its answer was lost.
		if found, findErr := p.find(ctx, branch); findErr == nil && found != "" {
			return found, nil
		}
		return "", err
	}
	return url, nil
}

func (p PullRequests) find(ctx context.Context, branch string) (string, error) {
	open, err := p.Server.List(ctx, branch)
	if err != nil || len(open) == 0 {
		return "", err
	}
	return open[0].URL, nil
}

// Lookup asks the remote once for the candidate branches, and the server once
// for each of them. How many other pull requests there are does not matter.
func (p PullRequests) Lookup(ctx context.Context) (map[string]Published, error) {
	candidates, err := p.Trunk.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]Published{}
	for id := range candidates {
		open, err := p.Server.List(ctx, trunk.CandidateBranch(id))
		if err != nil {
			return nil, err
		}
		if len(open) > 0 {
			out[id] = Published{Commit: open[0].Commit, Ref: open[0].URL}
		}
	}
	return out, nil
}

// Withdraw deletes the branch before it looks for pull requests. In the other
// order, an interrupted Open could still succeed between the two steps.
func (p PullRequests) Withdraw(ctx context.Context, id string) error {
	branch := trunk.CandidateBranch(id)
	errs := []error{p.Trunk.DeleteBranch(ctx, branch)}
	// Also when the branch must stay, nobody should merge it.
	open, err := p.Server.List(ctx, branch)
	errs = append(errs, err)
	for _, pr := range open {
		if err := p.Server.Close(ctx, pr.URL); err != nil {
			errs = append(errs, fmt.Errorf("close %s: %w", pr.URL, err))
		}
	}
	return errors.Join(errs...)
}
