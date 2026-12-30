package trunk

import (
	"context"
	"fmt"

	"github.com/stanlrt/spindle/internal/task"
)

// PackClosed builds one trunk change that deletes valid docs/spindle/closed/<id>.tsv
// files and appends them deterministically to docs/spindle/closed.tsv once at
// least threshold valid files exist. A non-positive threshold defaults to
// task.DefaultPackClosedThreshold (200).
//
// When fewer than threshold valid files exist, PackClosed returns a zero Change
// and count 0.
func (s State) PackClosed(threshold int) (Change, int, error) {
	if len(s.ClosedProblems) > 0 {
		return Change{}, 0, s.ClosedProblems[0]
	}
	if threshold <= 0 {
		threshold = task.DefaultPackClosedThreshold
	}
	openIDs := map[string]bool{}
	for _, f := range s.Folders {
		openIDs[f.ID()] = true
	}
	var valid []task.ClosedFile
	for _, f := range s.UnpackedClosed {
		if openIDs[f.ID] {
			continue // keep per-task closing file while the task is still open (parts/reopened)
		}
		if _, err := f.Closings(); err != nil {
			continue
		}
		lines, _, err := s.closedLines(f.ID)
		if err != nil {
			continue
		}
		if taskOut := task.LastTaskOutcome(lines, f.ID); taskOut != task.Done && taskOut != task.Cancelled {
			continue // only pack files whose task is actually closed (done or cancelled)
		}
		valid = append(valid, f)
	}
	if len(valid) < threshold {
		return Change{}, 0, nil
	}
	packed, packedFiles, err := task.PackClosed(s.PackedClosed, valid)
	if err != nil {
		return Change{}, 0, err
	}
	remove := make([]string, len(packedFiles))
	for i, f := range packedFiles {
		remove[i] = f.Path()
	}
	return Change{
		Message: fmt.Sprintf("chore(spindle): pack %d closed task files into %s", len(packedFiles), closedFile),
		Remove:  remove,
		Put:     []File{{Path: closedFile, Data: packed}},
	}, len(packedFiles), nil
}

// PackClosed commits one trunk packing commit if at least threshold valid
// docs/spindle/closed/<id>.tsv files exist on trunk. It returns the resulting
// trunk commit (empty when nothing was packed) and the number of packed files.
func (t *Trunk) PackClosed(ctx context.Context, threshold int) (string, int, error) {
	packedCount := 0
	commit, err := t.Commit(ctx, func(s State) (Change, error) {
		ch, n, err := s.PackClosed(threshold)
		if err != nil || n == 0 {
			packedCount = 0
			return Change{}, err
		}
		packedCount = n
		return ch, nil
	})
	if err != nil || packedCount == 0 {
		return "", 0, err
	}
	return commit, packedCount, nil
}
