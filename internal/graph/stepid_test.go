package graph

import (
	"testing"

	"github.com/stanlrt/spindle/internal/model"
)

func TestStepIDConstructors(t *testing.T) {
	cases := []struct {
		name, got, want string
	}{
		{"FinalReviewStep", FinalReviewStep, "final/review"},
		{"FinalRefactorStep", FinalRefactorStep, "final/refactor"},
		{"HumanStuckStep", HumanStuckStep, "human/stuck"},
		{"HumanFixWavesStep", HumanFixWavesStep, "human/fix-waves"},
		{"HumanPlanReviewStep", HumanPlanReviewStep, "human/plan-review"},
		{"HumanPlanErrorsStep", HumanPlanErrorsStep, "human/plan-errors"},
		{"TaskStep", TaskStep(model.TaskID("1.3"), "implement"), "task-1.3/implement"},
		{"TaskStep empty task", TaskStep(model.TaskID(""), "implement"), "task-/implement"},
		{"TaskStepPrefix", TaskStepPrefix(model.TaskID("2")), "task-2/"},
		{"TaskFixStep", TaskFixStep(model.TaskID("2.1"), 3), "task-2.1/fix-3"},
		{"TaskLabel", TaskLabel(model.TaskID("4")), "task-4"},
		{"HumanStep", HumanStep("stuck"), "human/stuck"},
		{"HumanTaskStep consultant", HumanTaskStep("consultant", model.TaskID("1.2")), "human/consultant-1.2"},
		{"HumanTaskStep context", HumanTaskStep("context", model.TaskID("3")), "human/context-3"},
		{"HumanTaskStep parent", HumanTaskStep("parent", model.TaskID("5")), "human/parent-5"},
		{"HumanAutoStep", HumanAutoStep("plan-commit"), "human/auto-plan-commit"},
		{"HumanJobStep", HumanJobStep("task-1/implement"), "human/job-task-1/implement"},
		{"FinalFixStep", FinalFixStep(2), "final/fix-2"},
		{"FinalCommitStep", FinalCommitStep("3"), "final/commit-3"},
		{"JobStep", JobStep("j1"), "job-j1"},
		{"JobStopStep", JobStopStep("j1"), "job-j1/stop"},
		{"JobChaseStep", JobChaseStep("j1"), "job-j1/chase"},
		{"ChaseStep", ChaseStep("task-1/implement"), "chase/task-1/implement"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

func TestStepIDParsers(t *testing.T) {
	if !IsTaskStep("task-1/implement") || IsTaskStep("human/stuck") {
		t.Error("IsTaskStep")
	}
	if !IsHumanStep("human/stuck") || IsHumanStep("task-1/implement") {
		t.Error("IsHumanStep")
	}
	if !IsFinalReview("final/review") || !IsFinalReview("final/refactor") || IsFinalReview("final/fix-1") {
		t.Error("IsFinalReview")
	}

	if got, ok := ChaseTarget("chase/task-1/implement"); !ok || got != "task-1/implement" {
		t.Errorf("ChaseTarget(chase/task-1/implement) = %q, %v", got, ok)
	}
	if _, ok := ChaseTarget("task-1/implement"); ok {
		t.Error("ChaseTarget(task-1/implement) ok, want false")
	}

	jobCases := []struct {
		id, job, action string
		ok              bool
	}{
		{"job-j1/stop", "j1", "stop", true},
		{"job-j1/chase", "j1", "chase", true},
		{"job-j1", "", "", false},
		{"job-a/b/stop", "a/b", "stop", true},
		{"job-/stop", "", "", false},
		{"task-1/stop", "", "", false},
		{"job-j1/kill", "", "", false},
	}
	for _, c := range jobCases {
		job, action, ok := JobControl(c.id)
		if job != c.job || action != c.action || ok != c.ok {
			t.Errorf("JobControl(%q) = %q, %q, %v; want %q, %q, %v", c.id, job, action, ok, c.job, c.action, c.ok)
		}
	}

	fixCases := []struct {
		id string
		n  int
		ok bool
	}{
		{"final/fix-1", 1, true},
		{"final/fix-12", 12, true},
		{"final/fix-02", 0, false},
		{"final/fix-1x", 0, false},
		{"final/fix-", 0, false},
		{"final/review", 0, false},
	}
	for _, c := range fixCases {
		n, ok := FinalFixRound(c.id)
		if n != c.n || ok != c.ok {
			t.Errorf("FinalFixRound(%q) = %d, %v; want %d, %v", c.id, n, ok, c.n, c.ok)
		}
	}
}
