package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/model"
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
	// check-ask-finish (known-failing.txt) is a separate known defect.
	vs := slices.DeleteFunc(slices.Clone(r.Violations), func(v oracle.Violation) bool { return v.Invariant == oracle.CheckAsk })
	if r.End != fuzz.EndDone || len(vs) > 0 {
		t.Fatalf("end %s, violations %v", r.End, vs)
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

// mustFinishClean runs b benignly to the end with d and fails t unless it
// ends done with nothing left uncommitted. check-ask-finish
// (known-failing.txt) is a separate known defect and is ignored.
func mustFinishClean(t *testing.T, b *engineBackend, d *fuzz.Driver, paths ...string) {
	t.Helper()
	r := fuzz.Run(b, d, enginePasses)
	vs := slices.DeleteFunc(slices.Clone(r.Violations), func(v oracle.Violation) bool { return v.Invariant == oracle.CheckAsk })
	if r.End != fuzz.EndDone || len(vs) > 0 {
		t.Fatalf("end %s, violations %v", r.End, vs)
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
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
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
