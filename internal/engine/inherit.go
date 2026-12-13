package engine

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/workspace"
)

// Work a task leaves uncommitted when it stops being a plan leaf (the plan
// drops it, or splits it into children) is owned per file:
//
//   - releaseOrphans moves each such file into RunState.PendingBases, mapped
//     to the tree the task's work started from, and retires the task's own
//     BaseTree;
//   - a leaf that starts writing takes, for each file it declares that is
//     still pending, that file's pending base, and the current tree for the
//     rest (inheritedBase); its commit, promotion check and review package
//     then see the inherited work as its own;
//   - the leaf's commit retires the pending entries of its files
//     (retirePending), so a later leaf starts from the committed tree.

// releaseOrphans hands the uncommitted work of every item that is not a leaf
// of pl to PendingBases. Its files are those changed since its BaseTree that
// still differ from HEAD, except the live plan and the files of leaves of pl
// that are writing (their own work). A file already pending keeps its older
// base. Older work goes first, so overlapping work keeps the oldest base.
func (p *pass) releaseOrphans(pl *plan.Plan) error {
	var orphans []model.TaskID
	for id, it := range p.rs.Items {
		if it == nil || it.Committed || it.BaseTree == "" {
			continue
		}
		if t := pl.Tasks[id]; t != nil && len(t.Children) == 0 {
			continue
		}
		orphans = append(orphans, id)
	}
	if len(orphans) == 0 {
		return nil
	}
	slices.SortFunc(orphans, func(a, b model.TaskID) int {
		if c := p.firstWrite(a).Compare(p.firstWrite(b)); c != 0 {
			return c
		}
		return strings.Compare(string(a), string(b))
	})
	tree, err := p.snapshot()
	if err != nil {
		return err
	}
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return err
	}
	uncommitted, err := p.repo.DiffNames(p.ctx, head, tree)
	if err != nil {
		return err
	}
	var writing []string
	for _, id := range pl.Leaves() {
		if it := p.rs.Items[id]; it != nil && !it.Committed && it.BaseTree != "" {
			writing = append(writing, pl.Tasks[id].Files...)
		}
	}
	for _, id := range orphans {
		it := p.rs.Items[id]
		changed, err := p.repo.DiffNames(p.ctx, it.BaseTree, tree)
		if err != nil {
			return err
		}
		for _, f := range changed {
			if !slices.Contains(uncommitted, f) || slices.Contains(writing, f) || filepath.Join(p.root, f) == p.rs.PlanPath {
				continue
			}
			if _, ok := p.rs.PendingBases[f]; ok {
				continue
			}
			if p.rs.PendingBases == nil {
				p.rs.PendingBases = map[string]string{}
			}
			p.rs.PendingBases[f] = it.BaseTree
		}
		it.BaseTree = ""
	}
	return nil
}

// inheritedBase is the BaseTree of a leaf that starts writing at tree: tree
// itself, with each file the leaf declares that is still pending taken from
// that file's pending base. A pending file that no longer differs from HEAD
// was committed some other way (a fix wave, by hand): it is retired instead.
func (p *pass) inheritedBase(task model.TaskID, tree string) (string, error) {
	leaf := p.leaf(task)
	if leaf == nil {
		return tree, nil
	}
	var pending []string
	for _, f := range leaf.Files {
		if _, ok := p.rs.PendingBases[f]; ok {
			pending = append(pending, f)
		}
	}
	if len(pending) == 0 {
		return tree, nil
	}
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return "", err
	}
	uncommitted, err := p.repo.DiffNames(p.ctx, head, tree, lit(pending)...)
	if err != nil {
		return "", err
	}
	from := map[string]string{}
	for _, f := range pending {
		if slices.Contains(uncommitted, f) {
			from[f] = p.rs.PendingBases[f]
		} else {
			p.retirePending([]string{f})
		}
	}
	if len(from) == 0 {
		return tree, nil
	}
	return p.overlay(tree, from)
}

// overlay writes a tree that is tree with each path of from taken from the
// tree it maps to (removed when that tree lacks it). It uses a throwaway
// index, so neither the real index nor the working tree changes.
func (p *pass) overlay(tree string, from map[string]string) (string, error) {
	scratch, err := workspace.Scratch(p.root)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(scratch, "base-*.index")
	if err != nil {
		return "", fmt.Errorf("engine: temp index: %w", err)
	}
	idx := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("engine: temp index: %w", err)
	}
	defer os.Remove(idx)
	// git rejects an empty index file; read-tree writes a new one.
	if err := os.Remove(idx); err != nil {
		return "", fmt.Errorf("engine: temp index: %w", err)
	}
	env := []string{"GIT_INDEX_FILE=" + idx}
	if _, err := p.repo.Run(p.ctx, env, "read-tree", tree); err != nil {
		return "", err
	}
	for _, path := range slices.Sorted(maps.Keys(from)) {
		entry, err := p.treeEntry(from[path], path)
		if err != nil {
			return "", err
		}
		if entry == "" {
			_, err = p.repo.Run(p.ctx, env, "update-index", "--force-remove", "--", path)
		} else {
			_, err = p.repo.Run(p.ctx, env, "update-index", "--add", "--cacheinfo", entry+","+path)
		}
		if err != nil {
			return "", err
		}
	}
	out, err := p.repo.Run(p.ctx, env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// treeEntry returns "<mode>,<sha>" of the blob at path in tree, or "" when
// tree has no such file.
func (p *pass) treeEntry(tree, path string) (string, error) {
	out, err := p.repo.Run(p.ctx, nil, "ls-tree", "-z", "--full-tree", tree, "--", path)
	if err != nil {
		return "", err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t")
		if !ok || name != path {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 && fields[1] == "blob" {
			return fields[0] + "," + fields[2], nil
		}
	}
	return "", nil
}

// retirePending ends the pending ownership of files: a leaf declaring them
// has committed.
func (p *pass) retirePending(files []string) {
	for _, f := range files {
		delete(p.rs.PendingBases, f)
	}
	if len(p.rs.PendingBases) == 0 {
		p.rs.PendingBases = nil
	}
}

// pendingOutside lists the pending files not among declared, sorted.
func (p *pass) pendingOutside(declared []string) []string {
	var out []string
	for f := range p.rs.PendingBases {
		if !slices.Contains(declared, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// firstWrite is when the task's first writer step started, archived steps
// included; the zero time when it has none.
func (p *pass) firstWrite(id model.TaskID) time.Time {
	var first time.Time
	pre := "task-" + string(id) + "/"
	for key, r := range p.rs.Steps {
		if strings.HasPrefix(key, pre+"implement") || strings.HasPrefix(key, pre+"fix-") {
			if first.IsZero() || r.Started.Before(first) {
				first = r.Started
			}
		}
	}
	return first
}
