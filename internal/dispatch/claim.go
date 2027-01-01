package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

const (
	tasksDir  = "docs/spindle/tasks/"
	closedDir = "docs/spindle/closed"
)

// checkFinish says why a claim to be finished is not valid, or "". `task finish`
// asks it before it writes the claim, and Serve before it accepts it. An error
// means that nobody can tell now. That the claim is of the right session was
// checked before.
func (r *Repo) checkFinish(ctx context.Context, t *trunk.Trunk, v *view, rec lifecycle.Record, worktree string, c claim) (why string, err error) {
	branch := trunk.BuilderBranch(rec.Task)
	at, err := status(ctx, worktree)
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return "git cannot read the worktree: " + err.Error(), nil // trying again would not help
	}
	if err != nil {
		return "", err
	}
	switch {
	case at.branch != branch:
		return fmt.Sprintf("HEAD is not on the branch %s; put your commits there: git switch %s", branch, branch), nil
	case len(at.changed) > 0:
		return fmt.Sprintf("the worktree has changes that are not committed: %s; commit them, or remove them", some(at.changed)), nil
	case at.head != c.Commit:
		return fmt.Sprintf("the claim is about %.12s, but the branch ends at %.12s; claim again after the last commit", c.Commit, at.head), nil
	}
	merges, err := t.Merges(ctx, v.Commit, []string{c.Commit})
	if err != nil {
		return "", err
	}
	m := merges[0]
	switch {
	case m.Conflict:
		return "the branch conflicts with trunk. " + mergeCommand(t, m), nil
	case m.Err() != nil:
		return m.Err().Error(), nil
	case len(m.Changed) == 0:
		landed := false
		if rec.Accepted != "" {
			if landed, err = isAncestor(ctx, r.git(), rec.Accepted, v.Commit); err != nil {
				return "", err
			}
		}
		if !landed {
			return "the branch changes nothing on trunk; commit the work, or run spindle task block if there is nothing to do", nil
		}
	}
	if why, err := r.checkTasks(ctx, t, v, m); why != "" || err != nil {
		return why, err
	}
	if problems := v.graph.Problems(rec.Task); len(problems) > 0 {
		return "the task itself is not valid on trunk: " + problems[0].Error() + "; only a person can repair that, so run spindle task block", nil
	}
	tk, ok := v.graph.Task(rec.Task)
	if !ok {
		return rec.Task + " has no folder on trunk; only a person can repair that, so run spindle task block", nil
	}
	if why, err := r.checkBranchGates(ctx, t, v, tk, m); why != "" || err != nil {
		return why, err
	}
	// If an undelivered spec change is queued, the builder wrote its report
	// against the older spec; let finish_claimed/correction deliver the new
	// spec without burning a nudge on newly added accept rules.
	if !hasUndeliveredSpec(rec) {
		rep, problems := task.ParseReport("report", []byte(c.Report), rules(tk))
		if len(problems) == 0 && rec.Review != nil && !rec.Review.Passed && len(rec.Review.Report.Findings) > 0 {
			problems = task.CheckAnswers("report", rep.Answers, rec.Review.Report.Findings)
		}
		if len(problems) > 0 {
			var all []string
			for _, p := range problems {
				all = append(all, p.Error())
			}
			return strings.Join(all, "\n"), nil
		}
		if why := r.checkBrowserEvidence(v, ctx, m.Changed, c.Commit, rep); why != "" {
			return why, nil
		}
	}
	// A profile that is gone from .spindle.toml holds back the next session, not
	// the work of this one.
	if p, err := v.control.profile(tk.Profile); err == nil {
		if mk := r.Executors[p.Executor]; mk != nil {
			a := executor.Assignment{Task: tk, TaskDir: taskDir, Worktree: worktree, Branch: branch, Trunk: trunkName(t), Base: v.Commit, Attempt: rec.Attempt}
			if err := mk(p).MayFinish(a); err != nil {
				return err.Error(), nil
			}
		}
	}
	return "", nil
}

func hasUndeliveredSpec(rec lifecycle.Record) bool {
	return slices.ContainsFunc(rec.Undelivered(), func(m lifecycle.Message) bool {
		return m.Kind == lifecycle.SpecChanged
	})
}

// checkTasks refuses a branch that touches what only spindle and the user may
// change on trunk.
func (r *Repo) checkTasks(ctx context.Context, t *trunk.Trunk, v *view, m trunk.Merge) (why string, err error) {
	var added []string
	for _, file := range m.Changed {
		undo := fmt.Sprintf("take the change back with git checkout %s -- %s, or git rm if trunk does not have the file", trunkName(t), file)
		if file == closedDir || file == closedDir+".tsv" || strings.HasPrefix(file, closedDir+"/") {
			return fmt.Sprintf("the branch changes %s, but only spindle closes tasks; %s", file, undo), nil
		}
		rest, inside := strings.CutPrefix(file, tasksDir)
		id, _, nested := strings.Cut(rest, "/")
		switch {
		case !inside:
		case !nested:
			return fmt.Sprintf("the branch puts %s directly under %s, where only task folders belong; %s", file, tasksDir, undo), nil
		case v.open(id):
			return fmt.Sprintf("the branch changes %s, but the task %s is on trunk, and only the user changes it; %s", file, id, undo), nil
		case !slices.Contains(added, id):
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return "", nil
	}
	after, err := t.Read(ctx, m.Tree)
	if err != nil {
		return "", err
	}
	graph := task.NewGraph(after.Folders, after.Closed)
	for _, f := range after.Folders {
		id := f.ID()
		if problems := graph.Problems(id); len(problems) > 0 && len(v.graph.Problems(id)) == 0 {
			return problems[0].Error(), nil
		}
		if t, _ := graph.Task(id); slices.Contains(added, id) && !t.Stub {
			return fmt.Sprintf("the new task %s has a spec.md, but a builder may only add stubs; remove that file, and the user will write the spec", id), nil
		}
	}
	return "", nil
}

// checkBranchGates refuses a builder branch that modifies protected files
// (.spindle.toml, parity.toml, existing trunk gates and their owns, CI
// workflows, hook settings) unless explicitly scoped in the task's touches,
// and always refuses turning blocks = "yes" on a branch.
func (r *Repo) checkBranchGates(ctx context.Context, t *trunk.Trunk, v *view, tk task.Task, m trunk.Merge) (string, error) {
	if protected := unauthorizedProtected(tk, m.Changed, v.gates, v.pluginProtectedGlobs...); len(protected) > 0 {
		var names []string
		for _, p := range protected {
			names = append(names, p.String())
		}
		return fmt.Sprintf("the branch modifies protected files that builders cannot change: %s; restore them from %s", strings.Join(names, ", "), trunkName(t)), nil
	}
	touched := slices.ContainsFunc(m.Changed, func(f string) bool {
		return f == gate.Dir || strings.HasPrefix(f, gate.Dir+"/")
	})
	if !touched {
		return "", nil
	}
	branchGates, _, parseProblems, err := gate.LoadFromTrunk(ctx, t, m.Tree)
	if err != nil {
		return "", err
	}
	problems := append(parseProblems, checkAuthorizedBranchGates(tk, v.gates, branchGates)...)
	if len(problems) == 0 {
		return "", nil
	}
	var lines []string
	for _, p := range problems {
		lines = append(lines, p.Error())
	}
	return strings.Join(lines, "\n"), nil
}

// unauthorizedProtected returns protected files modified by changed that are
// NOT explicitly targeted by tk.Touches. A catch-all glob like "**" never
// authorizes editing protected files; only an explicit path or gate-folder
// scope in trunk's task.toml does (and those changes still wait under
// mergepolicy type "gates").
func unauthorizedProtected(tk task.Task, changed []string, trunkGates []gate.Gate, extraProtected ...string) []gate.ProtectedFile {
	all := gate.CheckProtected(changed, trunkGates, extraProtected...)
	if len(all) == 0 {
		return nil
	}
	var out []gate.ProtectedFile
	for _, pf := range all {
		if !explicitlyTouches(tk.Touches, pf.Path, trunkGates, extraProtected...) {
			out = append(out, pf)
		}
	}
	return out
}

// checkAuthorizedBranchGates enforces gate.CheckBranchGates while allowing a
// task whose touches explicitly targets docs/spindle/gates/<name>/... to edit
// that gate (which still waits for human approval under type "gates"). Turning
// blocks = "yes" on any branch is ALWAYS refused.
func checkAuthorizedBranchGates(tk task.Task, trunkGates, branchGates []gate.Gate) []gate.Problem {
	all := gate.CheckBranchGates(trunkGates, branchGates)
	var out []gate.Problem
	for _, p := range all {
		if p.Key == "blocks" {
			out = append(out, p) // never allow blocks = "yes" on a branch
			continue
		}
		if !explicitlyTouches(tk.Touches, p.File, trunkGates) {
			out = append(out, p)
		}
	}
	return out
}

// explicitlyTouches reports whether touches contains a specific (non-wildcard
// catch-all) entry targeting file: exact file match, exact gate folder glob
// docs/spindle/gates/<name>/**, or a non-catch-all glob explicitly matching a
// trunk gate's owns glob.
func explicitlyTouches(touches []string, file string, trunkGates []gate.Gate, extraProtected ...string) bool {
	for _, g := range touches {
		if g == file {
			return true
		}
		if rest, ok := strings.CutPrefix(file, gate.Dir+"/"); ok {
			if name, _, nested := strings.Cut(rest, "/"); nested && name != "" {
				prefix := gate.Dir + "/" + name + "/"
				if strings.HasPrefix(g, prefix) && task.Matches(g, file) {
					return true
				}
			}
		}
		if !isCatchAllGlob(g) && task.Matches(g, file) {
			for _, tg := range trunkGates {
				if slices.Contains(tg.Owns, g) {
					return true
				}
			}
			for _, ep := range extraProtected {
				if ep == g || (!isCatchAllGlob(ep) && strings.HasSuffix(ep, "/**") && strings.HasPrefix(g, strings.TrimSuffix(ep, "**"))) {
					return true
				}
			}
		}
	}
	return false
}

func isCatchAllGlob(g string) bool {
	return g == "" || g == "*" || g == "**" || strings.HasPrefix(g, "**/") || strings.HasPrefix(g, "*/")
}

// some names the first few files.
func some(files []string) string {
	const few = 5
	if len(files) > few {
		return fmt.Sprintf("%s and %d more", plural(files[:few]), len(files)-few)
	}
	return plural(files)
}

// keepClaim copies an accepted claim with its report to the raw records, because
// the next claim replaces the file in the worktree.
func (r *Repo) keepClaim(rec lifecycle.Record, c claim) error {
	dir := r.recordsOf(rec.Task, rec.Attempt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(dir, c.Commit+".json", append(data, '\n'), 0o644)
}

// keptClaim returns the claim that a record accepted last.
func (r *Repo) keptClaim(rec lifecycle.Record) (claim, error) {
	path := filepath.Join(r.recordsOf(rec.Task, rec.Attempt), rec.Accepted+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return claim{}, fmt.Errorf("the report of the accepted claim is gone from %s; send the agent back for a new claim: spindle task reply %s \"claim again\"", path, rec.Task)
	}
	var c claim
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	return c, err
}
