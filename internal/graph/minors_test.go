package graph

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestTemplateFor(t *testing.T) {
	tests := []struct {
		role model.Role
		want string
	}{
		{model.RoleImplementer, "implementer"},
		{model.RoleFixer, "fixer"},
		{model.RolePlanReviewer, "plan-reviewer"},
		{model.RoleTaskReviewer, "task-reviewer"},
		{model.RoleFinalReviewer, "final-reviewer"},
		{model.RoleRefactorReviewer, "refactor-reviewer"},
		{model.RolePlanConsultant, "plan-consultant"},
		{model.RoleController, ""},
		{model.RoleUIText, ""},
	}
	for _, tc := range tests {
		if got := TemplateFor(tc.role); got != tc.want {
			t.Errorf("TemplateFor(%q) = %q, want %q", tc.role, got, tc.want)
		}
	}
}

// TestAgentStepsUseTemplateFor: every agent step Decide emits carries the
// template of its role.
func TestAgentStepsUseTemplateFor(t *testing.T) {
	planIn := baseInput()
	planIn.Run.PlanReviews = 0
	delete(planIn.Run.Steps, PlanReviewStep)
	delete(planIn.Run.Steps, "batches")

	cases := map[string]struct {
		in   Input
		want string
	}{
		"plan review": {planIn, PlanReviewStep},
		"final stage": {finalInput(), FinalReviewStep},
	}
	for name, tc := range cases {
		d := Decide(tc.in)
		find(t, d, tc.want)
		for _, a := range d.Ready {
			if a.Step.Kind != model.StepKindAgent {
				continue
			}
			if want := TemplateFor(a.Step.Role); a.Step.Template != want || want == "" {
				t.Errorf("%s: %s template = %q, want %q", name, a.Step.ID, a.Step.Template, want)
			}
		}
	}
}

func TestFinalReviewersGetMinorInputs(t *testing.T) {
	in := finalInput()
	in.Run.MinorFindings = []string{"r1.md"}
	d := Decide(in)
	for _, id := range []string{FinalReviewStep, FinalRefactorStep} {
		a := find(t, d, id)
		if !slices.Equal(a.Inputs, []string{"r1.md"}) {
			t.Errorf("%s inputs = %v, want [r1.md]", id, a.Inputs)
			continue
		}
		a.Inputs[0] = "changed"
		if in.Run.MinorFindings[0] != "r1.md" {
			t.Fatalf("%s inputs alias RunState.MinorFindings", id)
		}
	}

	clean := finalInput()
	for _, id := range []string{FinalReviewStep, FinalRefactorStep} {
		if a := find(t, Decide(clean), id); a.Inputs != nil {
			t.Errorf("%s inputs = %v, want nil with no minor findings", id, a.Inputs)
		}
	}
}

// TestApplyFinalPassRecordsMinor: a final review that passes with a minor
// finding still records it. report.Validate refuses this today; Apply stays
// total.
func TestApplyFinalPassRecordsMinor(t *testing.T) {
	for _, id := range []string{FinalReviewStep, FinalRefactorStep} {
		run := newRun(state.ItemState{})
		r := rec(id, model.StatusPass, 3)
		r.Report = "/r/" + id + ".md"
		run.Steps[r.ID] = r
		Apply(run, r, minorReport(), testCfg(), nil)
		if want := []string{r.Report}; !slices.Equal(run.MinorFindings, want) {
			t.Errorf("%s: minors = %v, want %v", id, run.MinorFindings, want)
		}
	}
}

// TestFinalReReviewAfterWaveHasNoFixedMinors: a final review that failed is
// re-run after a fix wave that used every minor. The re-run gets nil Inputs,
// not the minors the wave fixed.
func TestFinalReReviewAfterWaveHasNoFixedMinors(t *testing.T) {
	in := finalInput()
	in.Run.MinorFindings = []string{"r1.md"}
	rv := rec(FinalReviewStep, model.StatusFail, 20)
	rv.Report, rv.Inputs = "/r/final-review.md", []string{"r1.md"}
	put(&in, rv, rec(FinalRefactorStep, model.StatusPass, 20))

	wave := find(t, Decide(in), "final/fix-1")
	fix := rec("final/fix-1", model.StatusDone, 30)
	fix.Inputs = wave.Inputs
	put(&in, fix)
	Apply(in.Run, fix, nil, in.Cfg, nil)
	if len(in.Run.MinorFindings) != 0 {
		t.Fatalf("minors after wave = %v, want none", in.Run.MinorFindings)
	}

	a := find(t, Decide(in), FinalReviewStep)
	if a.Inputs != nil {
		t.Errorf("re-run %s inputs = %v, want nil", FinalReviewStep, a.Inputs)
	}
}
