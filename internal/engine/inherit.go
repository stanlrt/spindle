package engine

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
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
// First, a writing leaf that pl narrows keeps the dropped files that hold
// its work (keepNarrowed); those count as its own.
func (p *pass) releaseOrphans(pl *plan.Plan) error {
	narrowed := p.narrowedFiles(pl)
	var orphans []model.TaskID
	kept := false
	for id, it := range p.rs.Items {
		if it == nil || it.Committed || it.BaseTree == "" {
			continue
		}
		kept = kept || len(it.Kept) > 0
		if t := pl.Tasks[id]; t != nil && len(t.Children) == 0 {
			continue
		}
		orphans = append(orphans, id)
	}
	if len(orphans) == 0 && len(narrowed) == 0 && !kept {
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
	if err := p.keepNarrowed(pl, narrowed, tree, uncommitted); err != nil {
		return err
	}
	var writing []string
	for _, id := range pl.Leaves() {
		if it := p.rs.Items[id]; it != nil && !it.Committed && it.BaseTree != "" {
			writing = append(writing, keptFiles(pl.Tasks[id], it)...)
		}
	}
	for _, id := range orphans {
		it := p.rs.Items[id]
		// Its kept files are among the files changed since its BaseTree,
		// so they move to PendingBases with the rest of its work.
		it.Kept = nil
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

// planCopyBefore is the copy of plan version v as it was before the next
// version replaced it. In quick mode the live plan is plan-1.md itself, so
// version 1 is its pristine copy plan-0.md, which Start writes.
func (p *pass) planCopyBefore(v int) string {
	if p.rs.Mode == "quick" && v == 1 {
		return p.store.PlanCopyPath(0)
	}
	return p.store.PlanCopyPath(v)
}

// narrowedFiles maps each writing leaf of the plan being replaced that stays
// a leaf of pl to the files pl no longer declares for it and it does not
// keep yet. It is nil when there are none. The replaced plan is the copy of
// the previous version (planCopyBefore): p.plan was loaded from the edited
// file already, and adoptPlan has counted the new version. A quick run
// started before plan-0.md existed gets the not-checked note.
func (p *pass) narrowedFiles(pl *plan.Plan) map[model.TaskID][]string {
	if p.rs.PlanVersion < 2 {
		return nil
	}
	old, err := plan.ParseFile(p.planCopyBefore(p.rs.PlanVersion - 1))
	if err != nil {
		p.note("", "", "narrowed files not checked: plan copy %d: %v", p.rs.PlanVersion-1, err)
		return nil
	}
	var out map[model.TaskID][]string
	for _, id := range old.Leaves() {
		it := p.rs.Items[id]
		t := pl.Tasks[id]
		if it == nil || it.Committed || it.BaseTree == "" || t == nil || len(t.Children) > 0 {
			continue
		}
		for _, f := range old.Tasks[id].Files {
			if slices.Contains(t.Files, f) || slices.Contains(it.Kept, f) {
				continue
			}
			if out == nil {
				out = map[model.TaskID][]string{}
			}
			out[id] = append(out[id], f)
		}
	}
	return out
}

// keepNarrowed settles the files a plan edit took from writing leaves: each
// file of narrowed, and each kept file that another leaf of pl now declares
// (it leaves Kept). Such a file holds the leaf's work when it changed since
// the leaf's BaseTree and still differs from HEAD (uncommitted, at tree), or
// when a writer step of the leaf runs: that step may still write it, and
// its result is then dropped (the plan changed its task). A file that holds
// the leaf's work goes to:
//
//   - the leaf's Kept, when no other leaf of pl declares it; the leaf's
//     commit then takes it with its declared files;
//   - PendingBases, mapped to the leaf's BaseTree, when another leaf of pl
//     declares it and is not writing yet; that leaf inherits it. A leaf
//     that already writes keeps its own BaseTree, as for orphaned work.
func (p *pass) keepNarrowed(pl *plan.Plan, narrowed map[model.TaskID][]string, tree string, uncommitted []string) error {
	claimant := func(id model.TaskID, f string) (model.TaskID, bool) {
		for _, oid := range pl.Leaves() {
			if oid != id && slices.Contains(pl.Tasks[oid].Files, f) {
				return oid, true
			}
		}
		return "", false
	}
	cands := map[model.TaskID][]string{}
	for id, files := range narrowed {
		cands[id] = slices.Clone(files)
	}
	for _, id := range pl.Leaves() {
		it := p.rs.Items[id]
		if it == nil || it.Committed || it.BaseTree == "" || len(it.Kept) == 0 {
			continue
		}
		var keep []string
		for _, f := range it.Kept {
			if oid, ok := claimant(id, f); ok {
				cands[id] = append(cands[id], f)
				p.note("", id, "task %s no longer keeps %s: task %s declares it", id, f, oid)
			} else {
				keep = append(keep, f)
			}
		}
		it.Kept = keep
	}
	for _, id := range slices.Sorted(maps.Keys(cands)) {
		it := p.rs.Items[id]
		running := p.writerRunning(id)
		changed, err := p.repo.DiffNames(p.ctx, it.BaseTree, tree, lit(cands[id])...)
		if err != nil {
			return err
		}
		for _, f := range cands[id] {
			if filepath.Join(p.root, f) == p.rs.PlanPath {
				continue
			}
			if !running && (!slices.Contains(changed, f) || !slices.Contains(uncommitted, f)) {
				continue
			}
			oid, claimed := claimant(id, f)
			if !claimed {
				it.Kept = append(it.Kept, f)
				p.note("", id, "task %s keeps %s until it commits", id, f)
				continue
			}
			if o := p.rs.Items[oid]; o != nil && !o.Committed && o.BaseTree != "" {
				continue
			}
			if _, ok := p.rs.PendingBases[f]; ok {
				continue
			}
			if p.rs.PendingBases == nil {
				p.rs.PendingBases = map[string]string{}
			}
			p.rs.PendingBases[f] = it.BaseTree
			p.note("", id, "task %s hands %s to task %s", id, f, oid)
		}
	}
	return nil
}

// isWriterStepOf reports whether the step key is an implement or fix step of
// task id.
func isWriterStepOf(key string, id model.TaskID) bool {
	pre := graph.TaskStepPrefix(id)
	return strings.HasPrefix(key, pre+"implement") || strings.HasPrefix(key, pre+"fix-")
}

// writerRunning reports whether an implement or fix step of task id runs.
func (p *pass) writerRunning(id model.TaskID) bool {
	for key, r := range p.rs.Steps {
		if r == nil || r.State != state.StepRunning || state.Archived(key) {
			continue
		}
		if isWriterStepOf(key, id) {
			return true
		}
	}
	return false
}

// keptFiles is what leaf t owns for its commit: the files it declares and
// the files a plan edit removed from it while they held its work.
func keptFiles(t *plan.Task, it *state.ItemState) []string {
	files := slices.Clone(t.Files)
	if it == nil {
		return files
	}
	for _, f := range it.Kept {
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	return files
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
	for key, r := range p.rs.Steps {
		if isWriterStepOf(key, id) {
			if first.IsZero() || r.Started.Before(first) {
				first = r.Started
			}
		}
	}
	return first
}
