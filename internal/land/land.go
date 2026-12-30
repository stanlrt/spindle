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

// ErrMerged means that a person merged the pull request before it was closed.
var ErrMerged = errors.New("the pull request is already merged")

// Publisher shows candidates to people. Each call may be repeated after a
// crash. An error is trunk.ErrNoAnswer when a later try may succeed. Else a
// person must act: a *trunk.RefusedError, a *trunk.TakenError when somebody
// else changed the published candidate, or a fault of the machine.
type Publisher interface {
	// Publish shows the candidate, in place of an earlier one of the task. A title
	// that a person changed stays, and so does text outside the marks of spindle.
	// Before a repeated call, the caller must see on trunk that the task is
	// still open. After a merge, the call would publish the candidate again.
	// After an interrupted call, always call it again, also when Lookup shows the
	// candidate: the title and the text may still be those of the earlier one.
	Publish(ctx context.Context, c Candidate) (ref string, err error)
	// Lookup returns the published candidates of all tasks. A merged one is no
	// longer among them, and one that was just published may not be among them yet.
	// So a missing one proves nothing alone. It was closed without a merge only when
	// two calls at least a minute apart, both started after Publish returned, miss
	// it and a fetch of trunk after the second still shows the task as open.
	// One that is there may still have the text of an earlier candidate, when
	// Publish was interrupted.
	Lookup(ctx context.Context) (map[string]Published, error)
	// Withdraw makes sure that the candidate of a task can no longer be merged,
	// also when an interrupted Publish still reaches the server. The error is
	// ErrMerged, perhaps joined with others, when a person was faster. The caller
	// then fetches trunk, which shows the task as closed.
	Withdraw(ctx context.Context, id string) error
}

// PullRequest is an open pull request from a branch of the repository itself.
type PullRequest struct {
	// Commit is the end of the branch as the server lists it. For a moment after
	// a push, that is still the commit before. Ask the remote for the true one.
	Commit      string
	URL         string
	Title, Body string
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
	// Edit replaces the title and the text, and tells whether the pull request is
	// open. List can still show one that was just closed.
	Edit(ctx context.Context, url, title, body string) (open bool, err error)
	// Close gives ErrMerged when the pull request is merged.
	Close(ctx context.Context, url string) error
}

// PullRequests publishes each candidate as a pull request to trunk.
type PullRequests struct {
	Trunk  *trunk.Trunk
	Server Server
}

var _ Publisher = PullRequests{}

// Publish pushes the candidate to the branch of its task and opens a pull
// request, or brings the text of the open one up to date.
func (p PullRequests) Publish(ctx context.Context, c Candidate) (string, error) {
	branch := trunk.CandidateBranch(c.ID)
	if err := p.Trunk.PushBranch(ctx, branch, c.Commit); err != nil {
		return "", err
	}
	if url, err := p.update(ctx, branch, c); url != "" || err != nil {
		return url, err
	}
	title, body := compose(PullRequest{}, c.Title, c.Body)
	url, err := p.Server.Open(ctx, NewPullRequest{Branch: branch, Base: p.Trunk.Branch, Title: title, Body: body})
	if err != nil {
		// An earlier try that was interrupted may have arrived meanwhile, or
		// this one arrived and its answer was lost.
		if found, updateErr := p.update(ctx, branch, c); found != "" {
			return found, updateErr
		}
		return "", err
	}
	return url, nil
}

// update gives the open pull request of the branch the text of the candidate.
// The address is empty when none is open. The edit is sent even when it changes
// nothing, because only its answer tells the state for certain.
func (p PullRequests) update(ctx context.Context, branch string, c Candidate) (string, error) {
	listed, err := p.Server.List(ctx, branch)
	if err != nil {
		return "", err
	}
	for _, pr := range listed {
		title, body := compose(pr, c.Title, c.Body)
		if open, err := p.Server.Edit(ctx, pr.URL, title, body); open || err != nil {
			return pr.URL, err
		}
	}
	return "", nil
}

// batchServer is an optional interface that a Server may implement to fetch
// open pull requests for several branches in fewer calls.
type batchServer interface {
	ListMany(ctx context.Context, branches []string) (map[string][]PullRequest, error)
}

// Lookup asks the remote once for the candidate branches, and the server for
// only those branches (batched when supported). How many other pull requests
// there are does not matter. The commits are those of the remote, because the
// server may still list older ones.
func (p PullRequests) Lookup(ctx context.Context) (map[string]Published, error) {
	candidates, err := p.Trunk.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]Published{}
	if len(candidates) == 0 {
		return out, nil
	}
	if len(candidates) > 1 {
		if batch, ok := p.Server.(batchServer); ok {
			branches := make([]string, 0, len(candidates))
			byBranch := make(map[string]string, len(candidates))
			for id := range candidates {
				br := trunk.CandidateBranch(id)
				branches = append(branches, br)
				byBranch[br] = id
			}
			listed, err := batch.ListMany(ctx, branches)
			if err != nil {
				return nil, err
			}
			for br, open := range listed {
				if len(open) > 0 {
					id := byBranch[br]
					out[id] = Published{Commit: candidates[id], Ref: open[0].URL}
				}
			}
			return out, nil
		}
	}
	for id, commit := range candidates {
		open, err := p.Server.List(ctx, trunk.CandidateBranch(id))
		if err != nil {
			return nil, err
		}
		if len(open) > 0 {
			out[id] = Published{Commit: commit, Ref: open[0].URL}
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
