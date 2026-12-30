// Package stamp decides whether a result recorded on one tree is stale
// against the current tree, limited to the paths the result depends on.
package stamp

import (
	"context"
	"fmt"

	"github.com/stanlrt/spindle/internal/gitx"
)

// Stamp records the tree a result ran on and the paths it depends on. Scope
// holds paths or globs; an empty scope means the whole tree.
type Stamp struct {
	Tree  string
	Scope []string
}

// Stale reports whether the result stamped s no longer holds for
// currentTree. An identical tree is never stale. Otherwise the result is
// stale when a path in s.Scope differs between the two trees.
func Stale(ctx context.Context, r *gitx.Repo, s Stamp, currentTree string) (bool, error) {
	if s.Tree == currentTree {
		return false, nil
	}
	same, err := r.DiffQuiet(ctx, s.Tree, currentTree, s.Scope...)
	if err != nil {
		return false, fmt.Errorf("stamp: compare %s with %s: %w", s.Tree, currentTree, err)
	}
	return !same, nil
}
