package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// Leaf 2.1 keeps b.txt after a narrowing, with its edit still uncommitted.
// Leaf 1.1 started before that edit and changes only its own a.txt, so
// b.txt is in its diff since its base. The size check must count b.txt as
// another leaf's file: without the Kept files it would promote 1.1 with
// "undeclared files: b.txt".
func TestPromoteIgnoresOtherLeafKept(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"c.txt", "b.txt"}}}}
	b := newEngineBackend(t, sc)
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	var impl1, impl2 *model.Step
	for pass := 0; pass < 20 && (impl1 == nil || impl2 == nil); pass++ {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := b.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			switch a.Step.ID {
			case "task-1.1/implement":
				impl1 = &a.Step
			case "task-2.1/implement":
				impl2 = &a.Step
			default:
				if err := b.Finish(a.Step, benign.Outcome(a.Step, snap.Plan)); err != nil {
					t.Fatalf("finish %s: %v", a.Step.ID, err)
				}
			}
		}
	}
	if impl1 == nil || impl2 == nil {
		t.Fatal("the two implement steps never ran together")
	}
	// 2.1 writes b.txt after 1.1's base tree was taken.
	if err := b.Finish(*impl2, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"c.txt", "b.txt"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutNarrow, Task: "2.1"}); err != nil || !ok {
		t.Fatalf("narrow: %v %v", ok, err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs := b.e.rs()
	if it := rs.Items["2.1"]; it == nil || it.Committed || !slices.Equal(it.Kept, []string{"b.txt"}) {
		t.Fatalf("item 2.1 = %+v, want b.txt kept and uncommitted", it)
	}
	if err := b.Finish(*impl1, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Next(); err != nil {
		t.Fatal(err)
	}
	_, rs = b.e.rs()
	if it := rs.Items["1.1"]; it == nil || it.Replan != "" {
		t.Fatalf("item 1.1 = %+v, want no promotion", it)
	}
	for _, ev := range b.e.ledger() {
		if strings.Contains(ev.Text, "b.txt") && strings.Contains(ev.Text, "undeclared") {
			t.Fatalf("ledger blames b.txt on another leaf: %+v", ev)
		}
	}
}

// otherLeafFiles counts only the other leaves that write and are not
// committed: their declared files and their kept files. This leaf's own
// kept files are not in the list.
func TestOtherLeafFilesSkipsCommitted(t *testing.T) {
	pl := &plan.Plan{Order: []model.TaskID{"1", "2", "3", "4"}, Tasks: map[model.TaskID]*plan.Task{
		"1": {ID: "1", Files: []string{"a.txt"}},
		"2": {ID: "2", Files: []string{"b.txt"}},
		"3": {ID: "3", Files: []string{"c.txt"}},
		"4": {ID: "4", Files: []string{"d.txt"}},
	}}
	rs := &state.RunState{Items: map[model.TaskID]*state.ItemState{
		"1": {BaseTree: "t1", Kept: []string{"own.txt"}},
		"2": {BaseTree: "t2", Kept: []string{"kept2.txt"}},
		"3": {BaseTree: "t3", Committed: true, Kept: []string{"kept3.txt"}},
		"4": {Kept: []string{"kept4.txt"}},
	}}
	p := &pass{plan: pl, rs: rs}
	got := p.otherLeafFiles("1")
	if want := []string{"b.txt", "kept2.txt"}; !slices.Equal(got, want) {
		t.Fatalf("otherLeafFiles(1) = %v, want %v", got, want)
	}
}
