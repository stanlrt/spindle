package landtest

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/trunk"
)

// FakeBackend is a deterministic in-memory/controlled land.Backend for tests.
// It can delegate to a real land.Direct backend while injecting failures such
// as no-answer timeouts, rejections, or moved outcomes.
type FakeBackend struct {
	mu           sync.Mutex
	Real         land.Backend
	LaneCount    int
	NoAnswer     bool
	RejectReason string
	ForceMoved   bool
	// Hang causes Submit to block until ctx is cancelled (simulating an
	// unresponsive backend).
	Hang bool
	// Submits records every Candidate passed to Submit.
	Submits []land.Candidate
}

var _ land.Backend = (*FakeBackend)(nil)

func (b *FakeBackend) Lanes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.LaneCount > 0 {
		return b.LaneCount
	}
	if b.Real != nil {
		return b.Real.Lanes()
	}
	return 1
}

func (b *FakeBackend) Base(ctx context.Context) (string, error) {
	b.mu.Lock()
	real := b.Real
	b.mu.Unlock()
	if real != nil {
		return real.Base(ctx)
	}
	return "", errors.New("landtest.FakeBackend: no real backend configured")
}

func (b *FakeBackend) Current(p land.Proof, base string) bool {
	b.mu.Lock()
	real := b.Real
	b.mu.Unlock()
	if real != nil {
		return real.Current(p, base)
	}
	return base != "" && p.Base == base && p.Commit != ""
}

func (b *FakeBackend) Submit(ctx context.Context, c land.Candidate) error {
	b.mu.Lock()
	b.Submits = append(b.Submits, c)
	hang := b.Hang
	noAns := b.NoAnswer
	rej := b.RejectReason
	moved := b.ForceMoved
	real := b.Real
	b.mu.Unlock()

	if hang {
		<-ctx.Done()
		return fmt.Errorf("%w: %v", trunk.ErrNoAnswer, ctx.Err())
	}
	if noAns {
		return fmt.Errorf("%w: backend not answering", trunk.ErrNoAnswer)
	}
	if rej != "" {
		return &trunk.RefusedError{Reason: rej}
	}
	if moved {
		return trunk.ErrMoved
	}
	if real != nil {
		return real.Submit(ctx, c)
	}
	return nil
}

func (b *FakeBackend) Lookup(ctx context.Context, c land.Candidate) (land.Outcome, string, error) {
	b.mu.Lock()
	hang := b.Hang
	noAns := b.NoAnswer
	rej := b.RejectReason
	moved := b.ForceMoved
	real := b.Real
	b.mu.Unlock()

	if hang {
		<-ctx.Done()
		return land.OutcomePending, "", fmt.Errorf("%w: %v", trunk.ErrNoAnswer, ctx.Err())
	}
	if noAns {
		return land.OutcomePending, "", fmt.Errorf("%w: backend not answering", trunk.ErrNoAnswer)
	}
	if rej != "" {
		return land.OutcomeRejected, rej, nil
	}
	if moved {
		return land.OutcomeMoved, "trunk moved", nil
	}
	if real != nil {
		return real.Lookup(ctx, c)
	}
	return land.OutcomePending, "", nil
}

func (b *FakeBackend) SetNoAnswer(v bool) {
	b.mu.Lock()
	b.NoAnswer = v
	b.mu.Unlock()
}

func (b *FakeBackend) SetReject(reason string) {
	b.mu.Lock()
	b.RejectReason = reason
	b.mu.Unlock()
}

func (b *FakeBackend) SetHang(v bool) {
	b.mu.Lock()
	b.Hang = v
	b.mu.Unlock()
}

func (b *FakeBackend) SetForceMoved(v bool) {
	b.mu.Lock()
	b.ForceMoved = v
	b.mu.Unlock()
}

func (b *FakeBackend) Submitted() []land.Candidate {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]land.Candidate, len(b.Submits))
	copy(out, b.Submits)
	return out
}
