package engine

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// A commit takes only work that a review has seen (S11.5, D12). Two things make
// that true:
//
//   - a review package shows each file the commit takes from a state of the file
//     that is committed, or that the same review was shown before, up to its
//     content now. So no edit is hidden in the base of the package (taskBase;
//     graph waveBase for a final review);
//   - the record of the review keeps what the package showed (state.Shown), and
//     unseen compares that with what the next commit on the review would take.
//     facts makes a review with unseen files stale, so it runs again, and
//     runCommit refuses such a commit.
//
// A review of files that did not change never runs again for this reason.

// unseen lists, sorted, the files the next commit on the finished review rv
// would take from tree that rv has not seen as they are there:
//
//   - for a task review that passed, a file whose content differs from the
//     package's, or that the package did not show;
//   - for a final review, a file of the fix waves not committed yet whose
//     content differs from the reviewed tree's. A later stop answer accepts
//     the branch as it is then, so the tree at the answer counts instead
//     (graph.AcceptedTree).
//
// It is nil for any other step and when no commit is due. The live plan file
// is left out: the plan review covers it. A record without Shown compares with
// the tree at its end, and its files are not checked by name.
func (p *pass) unseen(rv *state.StepRecord, tree string) ([]string, error) {
	seen := rv.Tree
	if rv.Shown != nil {
		seen = rv.Shown.Tree
	}
	if seen == "" || rv.State != state.StepDone {
		return nil, nil
	}
	var out []string
	switch {
	case graph.IsFinalReview(rv.ID):
		if t := graph.AcceptedTree(p.rs, rv); t != "" {
			seen = t
		}
		takes, err := p.waveChanges(tree)
		if err != nil || len(takes) == 0 {
			return nil, err
		}
		if out, err = p.repo.DiffNames(p.ctx, seen, tree, lit(takes)...); err != nil {
			return nil, err
		}
	case rv.ID == graph.TaskStep(rv.Task, "review"):
		t, it := p.leaf(rv.Task), p.rs.Items[rv.Task]
		passed := rv.Status == model.StatusPass || rv.Status == model.StatusPassMinor
		if t == nil || len(t.Children) > 0 || it == nil || it.Committed || !passed {
			return nil, nil
		}
		takes, err := p.taskChanges(t, it, tree)
		if err != nil {
			return nil, err
		}
		// Also the shown files of the task: a file that went back to its old
		// content leaves the commit, and the review saw it changed.
		compare := keptFiles(t, it)
		if rv.Shown != nil {
			compare = slices.DeleteFunc(compare, func(f string) bool {
				return !slices.Contains(takes, f) && !slices.Contains(rv.Shown.Files, f)
			})
		}
		if len(compare) == 0 {
			return nil, nil
		}
		if out, err = p.repo.DiffNames(p.ctx, seen, tree, lit(compare)...); err != nil {
			return nil, err
		}
		for _, f := range takes {
			if rv.Shown != nil && !slices.Contains(rv.Shown.Files, f) && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	out = slices.DeleteFunc(out, func(f string) bool { return filepath.Join(p.root, f) == p.rs.PlanPath })
	slices.Sort(out)
	return out, nil
}

// noteStaleReview writes the ledger line of review step, which runs again
// because files changed since its package was built.
func (p *pass) noteStaleReview(step string, task model.TaskID, files []string) {
	p.note(step, task, "%s has not seen %s as it is now; review is stale", step, strings.Join(files, ", "))
}

// taskBase is the tree the review package of leaf t starts from: the tree its
// work started from, with each file the commit takes from tree as HEAD held it
// at that start. The two differ when the file already had an edit that nobody
// had committed. The commit takes that edit with the task's own, so the package
// shows both. HEAD as it is now replaces an unknown start, and a start that
// holds the file as tree does, which would show nothing.
func (p *pass) taskBase(t *plan.Task, it *state.ItemState, tree string) (string, error) {
	base := it.BaseTree
	if base == "" {
		return p.rs.BaseCommit, nil
	}
	takes, err := p.taskChanges(t, it, tree)
	if err != nil || len(takes) == 0 {
		return base, err
	}
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return "", err
	}
	start := it.BaseHead
	if start == "" {
		start = head
	}
	hidden, err := p.repo.DiffNames(p.ctx, base, start, lit(takes)...)
	if err != nil || len(hidden) == 0 {
		return base, err
	}
	shown, err := p.repo.DiffNames(p.ctx, start, tree, lit(hidden)...)
	if err != nil {
		return "", err
	}
	from := map[string]string{}
	for _, f := range hidden {
		from[f] = head
		if slices.Contains(shown, f) {
			from[f] = start
		}
	}
	return p.overlay(base, from)
}

// changedByCommit lists, sorted, the files HEAD's commit holds with other
// content than tree, the tree its paths were checked on, and the files it holds
// besides paths. A git hook can rewrite and stage files, and a write can land
// between the check and the commit. When there are any, the snapshot of the
// pass is out of date too, so it is dropped.
func (p *pass) changedByCommit(tree string, paths []string) ([]string, error) {
	taken, err := p.repo.DiffNames(p.ctx, "HEAD^", "HEAD")
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(slices.Clone(taken), func(f string) bool { return slices.Contains(paths, f) })
	other, err := p.repo.DiffNames(p.ctx, tree, "HEAD", lit(paths)...)
	if err != nil {
		return nil, err
	}
	out = append(out, other...)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 0 {
		p.tree = ""
	}
	return out, nil
}

// taskChanges lists the files the commit of leaf t takes from tree: those it
// declares or keeps that changed since its work started and still differ from
// HEAD.
func (p *pass) taskChanges(t *plan.Task, it *state.ItemState, tree string) ([]string, error) {
	base := it.BaseTree
	if base == "" {
		base = p.rs.BaseCommit
	}
	files := keptFiles(t, it)
	if len(files) == 0 {
		return nil, nil
	}
	changed, err := p.repo.DiffNames(p.ctx, base, tree, lit(files)...)
	if err != nil {
		return nil, err
	}
	return p.uncommitted(changed, tree)
}

// uncommitted lists the files that differ between HEAD and tree.
func (p *pass) uncommitted(files []string, tree string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return nil, err
	}
	return p.repo.DiffNames(p.ctx, head, tree, lit(files)...)
}

// waveChanges lists the files the next final commit takes from tree: the edits
// of every wave since the last final commit that still differ from HEAD,
// without the change folder that the engine commits itself. A wave whose
// re-review failed or that ended blocked left edits that only this commit
// records. Waves run one at a time, so the base tree of the first pending wave
// is the tree before all of them. It is nil when no wave is pending.
func (p *pass) waveChanges(tree string) ([]string, error) {
	base := ""
	for _, id := range graph.PendingWaves(p.rs) {
		if base = p.rs.Steps[id].BaseTree; base != "" {
			break
		}
	}
	if base == "" {
		return nil, nil
	}
	names, err := p.repo.DiffNames(p.ctx, base, tree)
	if err != nil {
		return nil, err
	}
	folder, in := changeFolder(p.root, p.cfg.Artifacts.Dir, p.rs.PlanPath)
	if in && p.cfg.Artifacts.Mode == "commit" {
		names = slices.DeleteFunc(names, func(f string) bool { return f == folder || strings.HasPrefix(f, folder+"/") })
	}
	return p.uncommitted(names, tree)
}
