package fuzz

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/plan"
)

var limits = plan.Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40}

func mustValid(t *testing.T, seed uint64, sc Scenario) *plan.Plan {
	t.Helper()
	p, err := sc.Plan()
	if err != nil {
		t.Fatalf("seed %d: %v\n%s", seed, err, sc.PlanText())
	}
	if errs := p.Validate(limits); len(errs) > 0 {
		t.Fatalf("seed %d: %v\n%s", seed, errs, sc.PlanText())
	}
	return p
}

func TestGenScenarioPlansValidate(t *testing.T) {
	for seed := uint64(1); seed <= 300; seed++ {
		p := mustValid(t, seed, GenScenario(NewSource(Script(seed, 128)), 4))
		if n := len(p.Leaves()); n < 1 || n > 4 {
			t.Fatalf("seed %d: %d leaves", seed, n)
		}
		for _, id := range p.Leaves() {
			if n := len(p.Tasks[id].Files); n < 1 || n > 2 {
				t.Fatalf("seed %d: leaf %s has %d files", seed, id, n)
			}
		}
	}
}

func TestEmptyScriptIsSmallest(t *testing.T) {
	sc := GenScenario(NewSource(nil), 4)
	if len(sc.Leaves) != 1 || sc.Leaves[0].ID != "1.1" || !slices.Equal(sc.Leaves[0].Files, []string{"a.txt"}) {
		t.Fatalf("empty script gave %+v", sc.Leaves)
	}
}

func TestDropAndNarrowKeepPlansValid(t *testing.T) {
	for seed := uint64(1); seed <= 200; seed++ {
		sc := GenScenario(NewSource(Script(seed, 128)), 4)
		for _, l := range sc.Leaves {
			if d, ok := sc.Drop(l.ID); ok && mustValid(t, seed, d).Tasks[l.ID] != nil {
				t.Fatalf("seed %d: Drop(%s) kept the leaf", seed, l.ID)
			}
			if n, ok := sc.Narrow(l.ID); ok && len(mustValid(t, seed, n).Tasks[l.ID].Files) != len(l.Files)-1 {
				t.Fatalf("seed %d: Narrow(%s) did not remove one file", seed, l.ID)
			}
		}
	}
}

func TestFromPlanRoundTrip(t *testing.T) {
	for seed := uint64(1); seed <= 50; seed++ {
		sc := GenScenario(NewSource(Script(seed, 128)), 4)
		if got := FromPlan(mustValid(t, seed, sc)).PlanText(); got != sc.PlanText() {
			t.Fatalf("seed %d: round trip differs:\n%s\nwant:\n%s", seed, got, sc.PlanText())
		}
	}
}

func TestDeclareAddsFiles(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt"}}}}
	d, ok := sc.Declare("1.1", []string{"c.txt"})
	if !ok || !slices.Equal(d.Leaves[0].Files, []string{"a.txt", "c.txt"}) {
		t.Fatalf("Declare c.txt = %v, %v", d.Leaves[0].Files, ok)
	}
	if _, ok := sc.Declare("1.1", []string{"b.txt"}); ok {
		t.Fatal("Declare took a file another leaf holds")
	}
}

func TestGenScenarioDeterministic(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		a, b := GenScenario(NewSource(Script(seed, 64)), 4), GenScenario(NewSource(Script(seed, 64)), 4)
		if a.PlanText() != b.PlanText() {
			t.Fatalf("seed %d: two scenarios differ:\n%s\n---\n%s", seed, a.PlanText(), b.PlanText())
		}
	}
}

func TestGenScenarioNoLeavesAsked(t *testing.T) {
	for _, n := range []int{0, -1} {
		sc := GenScenario(NewSource(Script(1, 64)), n)
		if len(sc.Leaves) != 1 {
			t.Fatalf("maxLeaves %d: %d leaves, want 1", n, len(sc.Leaves))
		}
		if _, err := sc.Plan(); err != nil {
			t.Fatalf("maxLeaves %d: %v", n, err)
		}
	}
}
