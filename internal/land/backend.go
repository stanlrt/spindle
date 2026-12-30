package land

import (
	"context"
	"fmt"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Outcome is the state of a candidate handed over to a landing Backend.
type Outcome int

// The landing outcomes.
const (
	OutcomePending Outcome = iota
	OutcomeLanded
	OutcomeMoved
	OutcomeRejected
)

func (o Outcome) String() string {
	switch o {
	case OutcomePending:
		return "pending"
	case OutcomeLanded:
		return "landed"
	case OutcomeMoved:
		return "moved"
	case OutcomeRejected:
		return "rejected"
	}
	return fmt.Sprintf("outcome(%d)", int(o))
}

// Proof is what the core has proven about a candidate before landing. Batch
// is optional and reserved for future batched landing backends so Backend
// stays free of single-branch-only assumptions.
type Proof struct {
	Task      string
	Base      string
	Commit    string
	ReviewKey string
	Attempt   int
	Batch     []string
}

// Backend lands verified candidates onto trunk.
type Backend interface {
	// Lanes is how many tasks may be landing at once.
	Lanes() int
	// Base is the commit that new tasks and candidates start from.
	Base(ctx context.Context) (string, error)
	// Current says whether this proof is enough to land on that base.
	Current(p Proof, base string) bool
	// Submit may be repeated for the same candidate.
	Submit(ctx context.Context, c Candidate) error
	// Lookup reports the outcome of a submitted candidate and an optional detail.
	Lookup(ctx context.Context, c Candidate) (Outcome, string, error)
}

// Direct is the first landing backend: non-force `git push <remote> <candidate>:<trunk>`,
// with one landing lane. Every change is checked on the trunk it lands on.
type Direct struct {
	Trunk *trunk.Trunk
}

var _ Backend = Direct{}

// Lanes returns 1: direct push lands one task at a time on trunk.
func (Direct) Lanes() int { return 1 }

// Base returns the currently fetched trunk tip.
func (d Direct) Base(ctx context.Context) (string, error) {
	tips, err := d.Trunk.Tips(ctx)
	if err != nil {
		return "", err
	}
	return tips.Trunk, nil
}

// Current reports whether p was verified directly on base.
func (Direct) Current(p Proof, base string) bool {
	return base != "" && p.Base == base && p.Commit != ""
}

// Submit pushes c.Commit directly to trunk without force. If trunk moved ahead
// of c.Commit, Submit returns trunk.ErrMoved. If the server refuses direct
// pushes, Submit returns *trunk.RefusedError. Transient errors wrap
// trunk.ErrNoAnswer.
func (d Direct) Submit(ctx context.Context, c Candidate) error {
	if err := d.Trunk.PushTrunk(ctx, c.Commit); err != nil {
		return err
	}
	_ = d.Trunk.Fetch(ctx)
	return nil
}

// Lookup fetches trunk and determines whether c has landed, trunk moved ahead
// without it, or it is still pending.
func (d Direct) Lookup(ctx context.Context, c Candidate) (Outcome, string, error) {
	if err := d.Trunk.Fetch(ctx); err != nil {
		return OutcomePending, "", err
	}
	tips, err := d.Trunk.Tips(ctx)
	if err != nil {
		return OutcomePending, "", err
	}
	if c.Commit != "" {
		onTrunk, err := d.Trunk.IsAncestor(ctx, c.Commit, tips.Trunk)
		if err != nil {
			return OutcomePending, "", err
		}
		if onTrunk {
			return OutcomeLanded, tips.Trunk, nil
		}
	}
	// Also check if the task's closing line is already on trunk (e.g. merged
	// via another commit or squash merge).
	state, err := d.Trunk.Read(ctx, tips.Trunk)
	if err != nil {
		return OutcomePending, "", err
	}
	for _, f := range state.Closed {
		if f.ID == c.ID {
			if lines, err := f.Closings(); err == nil && len(lines) > 0 && lines[len(lines)-1].Outcome == task.Done {
				return OutcomeLanded, tips.Trunk, nil
			}
		}
	}
	if c.Commit != "" {
		parent, err := d.Trunk.Parent(ctx, c.Commit)
		if err == nil && parent != "" && parent != tips.Trunk {
			return OutcomeMoved, tips.Trunk, nil
		}
	}
	return OutcomePending, tips.Trunk, nil
}
