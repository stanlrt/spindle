package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/state"
)

// A plan edit that R15b grants (a test file in the editing task's own
// directory, declared by a finished sibling) is adopted, and the next pass
// reads the adopted plan with no plan error. The run limits (Finished) must
// reach loadPlan, the same as parsePlan uses them.
func TestGrantedTestFileEditAdoptedWithoutPlanError(t *testing.T) {
	e := newEnv(t)
	e.startPlan(
		tk{"1", "One", files("a/x.go"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Two", files("a/y.go", "a/x_test.go"), "test = \"true\"\nrisk = []\n"},
	)
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Items["2"] = &state.ItemState{Committed: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.write("plan.md", planText("feat", "demo",
		tk{"1", "One", files("a/x.go", "a/x_test.go"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Two", files("a/y.go", "a/x_test.go"), "test = \"true\"\nrisk = []\n"},
	))
	e.next()
	_, rs := e.rs()
	// A run starts at plan version 1; the adopted edit makes it 2. A plan
	// review that opened instead leaves it at 1, so this fails then.
	if rs.PlanVersion != 2 {
		t.Fatalf("granted edit not adopted: plan version %d, want 2", rs.PlanVersion)
	}
	d := e.next()
	if slices.ContainsFunc(d.Waiting, func(w string) bool { return strings.HasPrefix(w, graph.HumanPlanErrorsStep) }) {
		t.Fatalf("granted edit halts the run on plan errors: ready %v waiting %v", e.ids(d), d.Waiting)
	}
}
