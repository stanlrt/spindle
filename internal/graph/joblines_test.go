package graph

import (
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestDecideJobLines(t *testing.T) {
	deadline := at(130)
	tests := []struct {
		name   string
		mutate func(*Input)
		want   []JobLine
	}{
		{"running job", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.Deadline = deadline
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "running"
		}, []JobLine{{Step: "task-1/code-check", Job: "j1", Deadline: deadline}}},
		{"queued job", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.Deadline = deadline
			j.QueuedAt = &deadline
			j.QueueReason = "low memory"
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, jobs.StateQueued
		}, []JobLine{{Step: "task-1/code-check", Job: "j1", Deadline: deadline, Queued: true, Reason: "low memory"}}},
		{"idle job", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.Deadline = deadline
			j.Idle = &jobs.IdleState{Since: at(110), WaitsOn: "stdin"}
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "running"
		}, []JobLine{{Step: "task-1/code-check", Job: "j1", Deadline: deadline, Idle: "stdin"}}},
		{"dead job adds none", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
		}, nil},
		{"agent step adds none", func(in *Input) {
			r := rec("task-1/code-review", model.StatusPass, 110)
			r.State, r.Status = state.StepRunning, ""
			put(in, r)
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-review")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "running"
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := checkingInput()
			tc.mutate(&in)
			d := Decide(in)
			if len(d.JobLines) != len(tc.want) {
				t.Fatalf("JobLines = %+v, want %+v", d.JobLines, tc.want)
			}
			for i := range tc.want {
				if d.JobLines[i] != tc.want[i] {
					t.Errorf("JobLines[%d] = %+v, want %+v", i, d.JobLines[i], tc.want[i])
				}
			}
			if d.Held != nil {
				t.Errorf("Held = %v, want nil", d.Held)
			}
		})
	}
}

func TestDecideJobLineOncePerStep(t *testing.T) {
	in := checkingInput()
	in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
	in.JobAlive["j1"], in.JobState["j1"] = true, "running"
	w := &walker{in: in, seen: map[string]bool{}}
	a := w.command("task-1/code-check", "1", "make check")
	w.emit(a)
	w.emit(a)
	if len(w.jobLines) != 1 {
		t.Fatalf("jobLines = %+v, want one", w.jobLines)
	}
}

// R5: Decide emits no stop step for a stale job; the engine stops it and
// notes the reason (internal/engine/churn_engine_test.go).
func TestStaleJobEmitsNoStop(t *testing.T) {
	in := checkingInput()
	j := jobAt("j1", "task-1/code-check")
	j.Tree = "0123456789abcdef"
	in.Jobs = []jobs.Job{j}
	in.JobAlive["j1"], in.JobStale["j1"], in.JobState["j1"] = true, true, "running"
	for _, a := range Decide(in).Ready {
		if a.Step.ID == JobStopStep("j1") {
			t.Errorf("stale job emitted %s", a.Step.ID)
		}
	}
}

func TestRunLine(t *testing.T) {
	got := RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...")
	if want := "spindle run --step task-1/code-check -- sh -c 'go test ./...'"; got != want {
		t.Errorf("RunLine = %q, want %q", got, want)
	}
}
