package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// narrowAfterImplement starts a run whose one leaf 1.1 declares [b.txt,
// a.txt], finishes its implement step writing writes, then narrows the
// leaf to [b.txt]. The driver notes no fault: the narrowed work must stay
// owned.
func narrowAfterImplement(t *testing.T, writes []string) (*engineBackend, *fuzz.Driver) {
	t.Helper()
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt", "a.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement": {Status: model.StatusDone, Writes: writes},
	})
	if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutNarrow, Task: "1.1"}); err != nil || !ok {
		t.Fatalf("narrow: %v %v", ok, err)
	}
	return b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
}

// The W1-b scenario: the narrowed a.txt holds task 1.1's work, so the task
// keeps it and its commit takes it with b.txt.
func TestW1bNarrowedFileIsCommittedByItsTask(t *testing.T) {
	b, d := narrowAfterImplement(t, []string{"b.txt", "a.txt"})
	r := fuzz.Run(b, d, enginePasses)
	if r.End != fuzz.EndDone || len(r.Violations) > 0 {
		t.Fatalf("end %s, violations %v", r.End, r.Violations)
	}
	_, rs := b.e.rs()
	it := rs.Items["1.1"]
	if it == nil || !it.Committed || it.Kept != nil {
		t.Fatalf("item 1.1 = %+v, want committed with Kept cleared", it)
	}
	files := strings.Fields(b.e.git("show", "--name-only", "--format=", it.CommitSHA))
	if !slices.Equal(files, []string{"a.txt", "b.txt"}) {
		t.Fatalf("task 1.1 commit holds %v, want [a.txt b.txt]", files)
	}
	if st := b.e.git("status", "--porcelain", "--", "a.txt", "b.txt"); st != "" {
		t.Fatalf("left uncommitted: %q", st)
	}
	if !b.e.hasLedger(state.KindNote, "task 1.1 keeps a.txt until it commits") {
		t.Fatal("ledger lacks the keep note")
	}
}

// A narrowed file the task never changed holds no work: it is not kept.
func TestW1bUnchangedNarrowedFileIsNotKept(t *testing.T) {
	b, _ := narrowAfterImplement(t, []string{"b.txt"})
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1.1"]; it == nil || it.Kept != nil {
		t.Fatalf("item 1.1 = %+v, want no kept files", it)
	}
}

// replanTo rewrites b's plan file to sc (uncommitted: plan drift).
func replanTo(t *testing.T, b *engineBackend, sc fuzz.Scenario) {
	t.Helper()
	if err := b.writeFile(b.planPath, sc.PlanText()); err != nil {
		t.Fatal(err)
	}
	b.sc = sc
}

// finishPlanReview finishes with pass the plan review that d emits. A plan
// edit is held while the review runs (S17.4), so a test that edits the plan
// twice finishes the review the first edit starts before the second edit.
func finishPlanReview(t *testing.T, b *engineBackend, d graph.Decision) {
	t.Helper()
	for _, a := range d.Ready {
		if a.Step.ID == graph.PlanReviewStep {
			if err := b.Finish(a.Step, fuzz.Outcome{Status: model.StatusPass}); err != nil {
				t.Fatalf("finish %s: %v", a.Step.ID, err)
			}
			return
		}
	}
	t.Fatalf("no %s after the first edit: ready %v", graph.PlanReviewStep, d.Ready)
}

// mustFinishClean runs b benignly to the end with d and fails t unless it
// ends done with nothing left uncommitted.
func mustFinishClean(t *testing.T, b *engineBackend, d *fuzz.Driver, paths ...string) {
	t.Helper()
	r := fuzz.Run(b, d, enginePasses)
	if r.End != fuzz.EndDone || len(r.Violations) > 0 {
		t.Fatalf("end %s, violations %v", r.End, r.Violations)
	}
	if st := b.e.git(append([]string{"status", "--porcelain", "--"}, paths...)...); st != "" {
		t.Fatalf("left uncommitted: %q", st)
	}
}

// A narrowed file that a new leaf declares is handed to it: the new leaf
// commits the narrowed leaf's work even when it writes nothing itself.
func TestW1bNarrowedFileGoesToTheLeafThatDeclaresIt(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt", "a.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	replanTo(t, b, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"b.txt"}}, {ID: "2.1", Files: []string{"a.txt"}}}})
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-2.1/implement": {Status: model.StatusDone},
	})
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
	_, rs := b.e.rs()
	if it := rs.Items["1.1"]; it == nil || it.Kept != nil {
		t.Fatalf("item 1.1 = %+v, want no kept files", it)
	}
	files := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["2.1"].CommitSHA))
	if !slices.Equal(files, []string{"a.txt"}) {
		t.Fatalf("task 2.1 commit holds %v, want [a.txt]", files)
	}
}

// A narrowed file that only a committed leaf declares stays with the narrowed
// leaf: the committed leaf never writes again, so it cannot commit the work
// (S11.5).
func TestW1bNarrowedFileStaysWhenItsOtherLeafCommitted(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt", "a.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-2.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	if _, rs := b.e.rs(); rs.Items["1.1"] == nil || !rs.Items["1.1"].Committed {
		t.Fatalf("item 1.1 = %+v, want committed before task 2.1 is narrowed", rs.Items["1.1"])
	}
	if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutNarrow, Task: "2.1"}); err != nil || !ok {
		t.Fatalf("narrow: %v %v", ok, err)
	}
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
	_, rs := b.e.rs()
	files := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["2.1"].CommitSHA))
	if !slices.Equal(files, []string{"a.txt", "b.txt"}) {
		t.Fatalf("task 2.1 commit holds %v, want [a.txt b.txt]", files)
	}
	if !b.e.hasLedger(state.KindNote, "task 2.1 keeps a.txt until it commits") {
		t.Fatal("ledger lacks the keep note")
	}
}

// leavesPlan is the scenario of a plan with leaves ls.
func leavesPlan(ls ...fuzz.TaskSpec) fuzz.Scenario {
	return fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: ls}
}

// handedBeforeReview drives a run to the point where the review of task 1.1
// is ready with a package that holds only b.txt: the task wrote a.txt too, and
// a plan edit then gave a.txt to the new task 2.1, which waits for b.txt. It
// returns the driver, which knows what task 1.1 wrote, and the review.
func handedBeforeReview(t *testing.T) (*engineBackend, *fuzz.Driver, model.Step) {
	t.Helper()
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}))
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	replanTo(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt", "a.txt"}}))
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := b.e.rs(); rs.PendingBases["a.txt"] == "" {
		t.Fatalf("pending %v, want a.txt handed to task 2.1", rs.PendingBases)
	}
	finishPlanReview(t, b, d)
	dr := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	dr.Wrote("1.1", "b.txt", "a.txt")
	for range 5 {
		if d, err = b.Next(); err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == "task-1.1/review" {
				pkg, err := os.ReadFile(b.store.PackagePath(a.Step.ID, 1))
				if err != nil {
					t.Fatal(err)
				}
				if shown := packageFiles(string(pkg)); len(shown) != 1 || shown["b.txt"] == "" {
					t.Fatalf("the review package shows %v, want b.txt only", shown)
				}
				return b, dr, a.Step
			}
			if err := b.Finish(a.Step, dr.Outcome(a.Step, nil)); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatalf("task-1.1/review never ready: %v", d.Ready)
	return nil, nil, model.Step{}
}

// An edit gives a.txt of task 1.1 to the new task 2.1, and the review of task
// 1.1 starts with b.txt only. A second edit then takes a.txt from task 2.1 or
// drops that task. Nobody reviewed a.txt, so the commit of task 1.1 leaves it
// out, and the run asks a human about it.
func TestW1bHandedFileIsNeverCommittedUnreviewed(t *testing.T) {
	one := fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}
	for name, second := range map[string]fuzz.Scenario{
		"narrowed": leavesPlan(one, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt"}}),
		"dropped":  leavesPlan(one),
	} {
		t.Run(name, func(t *testing.T) {
			b, d, _ := handedBeforeReview(t)
			replanTo(t, b, second)
			r := fuzz.Run(b, adoptRunning(b, d), enginePasses)
			if r.End != fuzz.EndStuck || len(r.Violations) != 1 || !strings.HasSuffix(r.Violations[0].Detail, "uncommitted paths: a.txt") {
				t.Fatalf("end %s, violations %v; want only the human question for a.txt", r.End, r.Violations)
			}
			_, rs := b.e.rs()
			if q := rs.Steps[graph.HumanStuckStep]; q == nil || q.State != state.StepRunning || q.Kind != model.StepKindHuman {
				t.Errorf("%s = %+v, want an open human step", graph.HumanStuckStep, q)
			}
			files := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["1.1"].CommitSHA))
			if !slices.Equal(files, []string{"b.txt"}) {
				t.Errorf("task 1.1 commit holds %v, want [b.txt]", files)
			}
		})
	}
}

// matchesReview tells a file the reviewer never saw from one it did, although
// the reviewed tree holds both with the content of the commit. A file it saw
// with another content counts as not seen.
func TestMatchesReviewNamesUnreviewedFiles(t *testing.T) {
	b, _, rv := handedBeforeReview(t)
	if err := b.Finish(rv, fuzz.Outcome{Status: model.StatusPass}); err != nil {
		t.Fatal(err)
	}
	pl, err := plan.ParseFile(b.planPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		files, want []string
	}{{[]string{"b.txt"}, nil}, {[]string{"b.txt", "a.txt"}, []string{"a.txt"}}} {
		b.e.git(append([]string{"add", "--"}, c.files...)...)
		b.e.git("commit", "-q", "-m", "by hand")
		_, rs := b.e.rs()
		m, err := b.matchesReview(context.Background(), rs, pl.Tasks["1.1"], b.e.git("rev-parse", "HEAD"))
		if err != nil {
			t.Fatal(err)
		}
		if !m.same || !slices.Equal(m.unreviewed, c.want) {
			t.Errorf("commit of %v: %+v, want the reviewed content and unreviewed %v", c.files, m, c.want)
		}
		b.e.git("reset", "-q", "--soft", "HEAD~1")
		b.e.git("reset", "-q")
	}
	b.e.write("b.txt", "written after the review\n")
	b.e.git("add", "--", "b.txt")
	b.e.git("commit", "-q", "-m", "by hand")
	_, rs := b.e.rs()
	m, err := b.matchesReview(context.Background(), rs, pl.Tasks["1.1"], b.e.git("rev-parse", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.unreviewed, []string{"b.txt"}) {
		t.Errorf("commit of other content: unreviewed %v, want [b.txt]", m.unreviewed)
	}
}

// readyStep runs passes, finishing no step, until id is ready.
func readyStep(t *testing.T, b *engineBackend, id string) model.Step {
	t.Helper()
	var last graph.Decision
	for range 5 {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == id {
				return a.Step
			}
		}
		last = d
	}
	t.Fatalf("%s never ready: ready %v, waiting %v", id, last.Ready, last.Waiting)
	return model.Step{}
}

// adoptRunning gives d every agent step that runs in b.
func adoptRunning(b *engineBackend, d *fuzz.Driver) *fuzz.Driver {
	_, rs := b.e.rs()
	for _, id := range sortedKeys(rs.Steps) {
		if r := rs.Steps[id]; r.State == state.StepRunning && r.Kind == model.StepKindAgent {
			d.Adopt(model.Step{ID: r.ID, Kind: r.Kind, Role: r.Role, Task: r.Task, Statuses: r.Statuses})
		}
	}
	return d
}

// A leaf that started writing took the file it was handed over. When the plan
// drops it, the file may hold its work, so the file stays pending and the run
// stops for a human (S11.5): the leaf that handed the file on never commits
// the work of the dropped task.
func TestW1bFileOfAStartedReceiverStaysPending(t *testing.T) {
	one := fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}
	for name, wrote := range map[string]bool{"it wrote the file": true, "it has not written yet": false} {
		t.Run(name, func(t *testing.T) {
			b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}))
			driveTo(t, b, map[string]fuzz.Outcome{
				"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
			})
			replanTo(t, b, leavesPlan(one, fuzz.TaskSpec{ID: "2.1", Files: []string{"a.txt"}}))
			d, err := b.Next()
			if err != nil {
				t.Fatal(err)
			}
			finishPlanReview(t, b, d)
			impl := readyStep(t, b, "task-2.1/implement")
			if _, rs := b.e.rs(); rs.Items["1.1"].Committed {
				t.Fatalf("item 1.1 = %+v, want it open", rs.Items["1.1"])
			}
			if wrote {
				if err := b.Finish(impl, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}}); err != nil {
					t.Fatal(err)
				}
			}
			replanTo(t, b, leavesPlan(one))
			r := fuzz.Run(b, adoptRunning(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)), enginePasses)
			if r.End != fuzz.EndStuck || len(r.Violations) != 1 || !strings.HasSuffix(r.Violations[0].Detail, "uncommitted paths: a.txt") {
				t.Fatalf("end %s, violations %v; want a stop for a.txt", r.End, r.Violations)
			}
			if _, fresh := fuzz.Filter(r, fuzz.MustLoadKnown(t, filepath.Join(testdataDir, "known-failing.txt"))); len(fresh) > 0 {
				t.Errorf("fresh violations %v, want the orphan of W1-a", fresh)
			}
			_, rs := b.e.rs()
			files := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["1.1"].CommitSHA))
			if !slices.Equal(files, []string{"b.txt"}) {
				t.Fatalf("task 1.1 commit holds %v, want [b.txt]", files)
			}
		})
	}
}

// With deadlines.agent_minutes = 0 no step has a deadline. The running step of a
// dropped task still does not hold the checks and finish for ever: it is chased
// at once, again some time after its agent answered, and stopped ends the wait.
func TestDroppedStepWithoutDeadlineIsChased(t *testing.T) {
	one := fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}
	b := newEngineBackendWith(t, fuzz.ConfigText+"[deadlines]\nagent_minutes = 0\n",
		fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{one, {ID: "2.1", Files: []string{"a.txt"}}}})
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	readyStep(t, b, "task-2.1/implement")
	replanTo(t, b, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{one}})
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	const dropped, chase = "task-2.1/implement", "chase/task-2.1/implement"
	// drive runs passes, finishing every step but the dropped one, until its
	// chase or finish is ready.
	drive := func() string {
		t.Helper()
		var trace []string
		for range 30 {
			d, err := b.Next()
			if err != nil {
				t.Fatal(err)
			}
			snap, err := b.Snapshot(false)
			if err != nil {
				t.Fatal(err)
			}
			var steps []model.Step
			for _, a := range d.Ready {
				if a.Step.ID == chase || a.Step.Kind == model.StepKindFinish {
					return a.Step.ID
				}
				if a.Step.Kind != model.StepKindAgent {
					steps = append(steps, a.Step)
				}
			}
			for _, id := range sortedKeys(snap.Run.Steps) {
				if r := snap.Run.Steps[id]; id != dropped && r.State == state.StepRunning && r.Kind == model.StepKindAgent {
					steps = append(steps, model.Step{ID: r.ID, Kind: r.Kind, Role: r.Role, Task: r.Task, Statuses: r.Statuses})
				}
			}
			for _, s := range steps {
				if err := b.Finish(s, benign.Outcome(s, snap.Plan)); err != nil {
					t.Fatalf("finish %s: %v", s.ID, err)
				}
			}
			trace = append(trace, fmt.Sprint(oracle.ReadyIDs(d), d.Waiting))
		}
		t.Fatalf("neither the chase nor finish became ready: %v", trace)
		return ""
	}
	if id := drive(); id != chase {
		t.Fatalf("%s is ready, want %s", id, chase)
	}
	b.e.mustDone(chase, model.StatusAnswered, DoneOpts{})
	if d, err := b.Next(); err != nil || slices.Contains(oracle.ReadyIDs(d), chase) {
		t.Fatalf("after the answer: ready %v, %v; want no new chase yet", oracle.ReadyIDs(d), err)
	}
	b.Advance(time.Hour)
	if id := drive(); id != chase {
		t.Fatalf("%s is ready, want a second %s", id, chase)
	}
	b.e.mustDone(chase, model.StatusStopped, DoneOpts{})
	if id := drive(); id != graph.StepFinish {
		t.Fatalf("%s is ready, want finish", id)
	}
	if !b.e.hasLedger(state.KindNote, "task-2.1/implement stopped by chase; the plan no longer has its task") {
		t.Error("ledger lacks the stop note")
	}
}

// The review of a task covers the files it keeps: its commit takes them.
func TestW1bReviewPackageHoldsKeptFiles(t *testing.T) {
	b, _ := narrowAfterImplement(t, []string{"b.txt", "a.txt"})
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	d, err = b.Next()
	if err != nil {
		t.Fatal(err)
	}
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	var rv *model.Step
	for pass := 0; pass < 10 && rv == nil; pass++ {
		for _, a := range d.Ready {
			if a.Step.ID == "task-1.1/review" {
				rv = &a.Step
				continue
			}
			if err := b.Finish(a.Step, benign.Outcome(a.Step, nil)); err != nil {
				t.Fatal(err)
			}
		}
		if rv == nil {
			if d, err = b.Next(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rv == nil {
		t.Fatal("task-1.1/review never became ready")
	}
	brief, err := os.ReadFile(rv.Brief)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := os.ReadFile(b.store.PackagePath(rv.ID, 1))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(brief), "## Kept files") || !strings.Contains(string(brief), "\n- a.txt\n") {
		t.Errorf("brief does not name the kept a.txt:\n%s", brief)
	}
	if !strings.Contains(string(pkg), "diff --git a/a.txt b/a.txt") {
		t.Errorf("review package lacks the diff of the kept a.txt:\n%s", pkg)
	}
}

// A pending file of a dropped leaf never goes to another writing leaf, not
// even to one that declared it in an earlier plan and started from the same
// tree.
func TestW1bOrphanStaysPending(t *testing.T) {
	one := fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"c.txt"}}))
	// Before any leaf starts, a.txt moves from task 1.1 to task 2.1.
	replanTo(t, b, leavesPlan(one, fuzz.TaskSpec{ID: "2.1", Files: []string{"c.txt", "a.txt"}}))
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-2.1/implement": {Status: model.StatusBlockedContext, Writes: []string{"c.txt", "a.txt"}},
		"task-1.1/implement": {Status: model.StatusBlockedContext, Writes: []string{"b.txt"}},
	})
	_, rs := b.e.rs()
	if rs.Items["1.1"].BaseTree != rs.Items["2.1"].BaseTree {
		t.Fatal("the two leaves must start from one tree")
	}
	replanTo(t, b, leavesPlan(one))
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs = b.e.rs()
	if it := rs.Items["1.1"]; len(it.Kept) > 0 || rs.PendingBases["a.txt"] == "" {
		t.Fatalf("item 1.1 keeps %v, pending %v; want a.txt pending only", it.Kept, rs.PendingBases)
	}
}

// A task that inherited a pending file and keeps it after a narrow commits it,
// and the commit ends the pending entry.
func TestW1bCommitRetiresAKeptPendingFile(t *testing.T) {
	two := fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt", "a.txt"}}
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"a.txt"}}, two))
	driveTo(t, b, map[string]fuzz.Outcome{"task-1.1/implement": {Status: model.StatusBlockedContext, Writes: []string{"a.txt"}}})
	replanTo(t, b, leavesPlan(two))
	driveTo(t, b, map[string]fuzz.Outcome{"task-2.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}}})
	replanTo(t, b, leavesPlan(fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt"}}))
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := b.e.rs(); !slices.Equal(rs.Items["2.1"].Kept, []string{"a.txt"}) || rs.PendingBases["a.txt"] == "" {
		t.Fatalf("item 2.1 = %+v, pending %v; want a.txt kept and pending", rs.Items["2.1"], rs.PendingBases)
	}
	finishPlanReview(t, b, d)
	mustFinishClean(t, b, adoptRunning(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)), "a.txt", "b.txt")
	if _, rs := b.e.rs(); len(rs.PendingBases) > 0 {
		t.Fatalf("pending %v after the commit of task 2.1", rs.PendingBases)
	}
}

// A narrow that lands while the implement step runs keeps the narrowed file
// even though it is still unchanged: the step writes it afterwards, its
// result is dropped, and the re-run's commit still takes the file.
func TestW1bNarrowDuringARunningImplement(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt", "a.txt"}}}}
	b := newEngineBackend(t, sc)
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	var impl *model.Step
	for pass := 0; pass < 20 && impl == nil; pass++ {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := b.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == "task-1.1/implement" {
				impl = &a.Step
				continue
			}
			if err := b.Finish(a.Step, benign.Outcome(a.Step, snap.Plan)); err != nil {
				t.Fatalf("finish %s: %v", a.Step.ID, err)
			}
		}
	}
	if impl == nil {
		t.Fatal("task-1.1/implement never became ready")
	}
	if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutNarrow, Task: "1.1"}); err != nil || !ok {
		t.Fatalf("narrow: %v %v", ok, err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1.1"]; it == nil || !slices.Equal(it.Kept, []string{"a.txt"}) {
		t.Fatalf("item 1.1 = %+v, want a.txt kept while its implement runs", it)
	}
	// The late result writes both files and is dropped.
	_ = b.Finish(*impl, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}})
	d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	_, rs = b.e.rs()
	for _, id := range sortedKeys(rs.Steps) {
		if r := rs.Steps[id]; r.State == state.StepRunning && r.Kind == model.StepKindAgent {
			d.Adopt(model.Step{ID: r.ID, Kind: r.Kind, Role: r.Role, Task: r.Task, Statuses: r.Statuses})
		}
	}
	mustFinishClean(t, b, d, "a.txt", "b.txt")
	_, rs = b.e.rs()
	files := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["1.1"].CommitSHA))
	if !slices.Equal(files, []string{"a.txt", "b.txt"}) {
		t.Fatalf("task 1.1 commit holds %v, want [a.txt b.txt]", files)
	}
}

// A kept file that a later plan edit gives to a new leaf leaves Kept and
// goes to that leaf.
func TestW1bKeptFileLeavesKeptWhenAnotherLeafDeclaresIt(t *testing.T) {
	b, _ := narrowAfterImplement(t, []string{"b.txt", "a.txt"})
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	replanTo(t, b, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"b.txt"}}, {ID: "2.1", Files: []string{"a.txt"}}}})
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1.1"]; it == nil || it.Kept != nil {
		t.Fatalf("item 1.1 = %+v, want a.txt out of Kept", it)
	}
	if _, ok := rs.PendingBases["a.txt"]; !ok {
		t.Fatalf("a.txt not pending for task 2.1: %v", rs.PendingBases)
	}
}

// quickW1bPlan is a one-task quick plan whose task 1 declares names.
func quickW1bPlan(names ...string) string {
	return planText("test", "fuzz-run", tk{"1", "One", files(names...), "test = \"true\"\nrisk = []\n"})
}

// newQuickEngineBackend starts a quick-mode run of text in a fresh repo:
// the live plan is the run's plan-1.md.
func newQuickEngineBackend(t *testing.T, text string) *engineBackend {
	t.Helper()
	fuzzAskBudget(t)
	fuzzPinGitDates(t)
	e := newEnv(t)
	e.write("spindle.toml", fuzz.ConfigText)
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "fuzz config")
	planPath := e.write(".spindle/scratch/quick-test-fuzz-run.md", text)
	if _, err := e.start(planPath, true, false); err != nil {
		t.Fatal(err)
	}
	return attachEngineBackend(e)
}

// In quick mode the live plan is plan-1.md, so the first in-place edit is
// checked against the pristine plan-0.md: the narrowed a.txt holds task
// 1's work and its commit takes it.
func TestW1bQuickModeNarrowedOnFirstEdit(t *testing.T) {
	b := newQuickEngineBackend(t, quickW1bPlan("b.txt", "a.txt"))
	if !strings.HasSuffix(b.planPath, "plan-1.md") {
		t.Fatalf("quick live plan %s, want plan-1.md", b.planPath)
	}
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	if err := b.writeFile(b.planPath, quickW1bPlan("b.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1"]; it == nil || !slices.Equal(it.Kept, []string{"a.txt"}) {
		t.Fatalf("item 1 = %+v, want a.txt kept after the first quick edit", it)
	}
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
	_, rs = b.e.rs()
	got := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["1"].CommitSHA))
	if !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Fatalf("task 1 commit holds %v, want [a.txt b.txt]", got)
	}
}

// The second quick edit compares plan-2.md, the copy of the version before
// it, with the live plan-1.md. The first edit adds c.txt to the task; the
// task then writes c.txt, and the second edit drops it: c.txt is kept. Plan
// 0, the pristine copy, never declared c.txt, so only plan-2.md can keep it.
func TestW1bQuickModeNarrowedOnSecondEdit(t *testing.T) {
	b := newQuickEngineBackend(t, quickW1bPlan("b.txt", "a.txt"))
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	if err := b.writeFile(b.planPath, quickW1bPlan("b.txt", "a.txt", "c.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	b.e.write("c.txt", "gamma\n")
	if err := b.writeFile(b.planPath, quickW1bPlan("b.txt", "a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1"]; it == nil || !slices.Equal(it.Kept, []string{"c.txt"}) {
		t.Fatalf("item 1 = %+v, want c.txt kept after the second quick edit", it)
	}
}

// A quick run started without plan-0.md cannot check the narrowing: the edit
// writes only the not-checked note and keeps no file.
func TestW1bQuickModeWithoutPlanZeroNotesOnly(t *testing.T) {
	b := newQuickEngineBackend(t, quickW1bPlan("b.txt", "a.txt"))
	st, _ := b.e.rs()
	if err := os.Remove(st.PlanCopyPath(0)); err != nil {
		t.Fatal(err)
	}
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
	})
	if err := b.writeFile(b.planPath, quickW1bPlan("b.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1"]; it == nil || it.Kept != nil || len(rs.PendingBases) != 0 {
		t.Fatalf("item 1 = %+v, pending %v, want nothing kept", it, rs.PendingBases)
	}
	if !b.e.hasLedger(state.KindNote, "narrowed files not checked") {
		t.Fatal("ledger lacks the not-checked note")
	}
}

// A kept file that a plan edit gives to a leaf that already writes leaves
// the first leaf's Kept, and the writing leaf keeps its own BaseTree: the
// file does not go to PendingBases.
func TestW1bClaimantAlreadyWrites(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, {ID: "2.1", Files: []string{"c.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
		"task-2.1/implement": {Status: model.StatusDone, Writes: []string{"c.txt"}},
	})
	replanTo(t, b, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"b.txt"}}, {ID: "2.1", Files: []string{"c.txt"}}}})
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["1.1"]; it == nil || !slices.Equal(it.Kept, []string{"a.txt"}) {
		t.Fatalf("item 1.1 = %+v, want a.txt kept", it)
	}
	base := ""
	if it := rs.Items["2.1"]; it == nil || it.Committed || it.BaseTree == "" {
		t.Fatalf("item 2.1 = %+v, want writing", it)
	} else {
		base = it.BaseTree
	}
	finishPlanReview(t, b, d)
	replanTo(t, b, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"b.txt"}}, {ID: "2.1", Files: []string{"c.txt", "a.txt"}}}})
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs = b.e.rs()
	if it := rs.Items["1.1"]; it == nil || it.Kept != nil {
		t.Fatalf("item 1.1 = %+v, want a.txt out of Kept", it)
	}
	if it := rs.Items["2.1"]; it == nil || it.BaseTree != base {
		t.Fatalf("item 2.1 = %+v, want its own BaseTree %s", it, base)
	}
	if _, ok := rs.PendingBases["a.txt"]; ok {
		t.Fatalf("a.txt pending though task 2.1 already writes: %v", rs.PendingBases)
	}
	if !b.e.hasLedger(state.KindNote, "task 1.1 no longer keeps a.txt: task 2.1 declares it") {
		t.Fatal("ledger lacks the leave-Kept note")
	}
}
