package graph

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
)

// checkingInput is a leaf waiting on its code check.
func checkingInput() Input {
	in := baseInput()
	put(&in, rec("task-1/implement", model.StatusDone, 5))
	return in
}

func TestDecideControl(t *testing.T) {
	queuedAt := func(min int) *time.Time { v := at(min); return &v }
	tests := []struct {
		name    string
		mutate  func(*Input)
		ready   []string
		waiting []string
		check   func(*testing.T, Decision)
	}{
		{"stale alive job is stopped", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.Tree = "abcdef0123456789"
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobStale["j1"], in.JobState["j1"] = true, true, "running"
		}, []string{"job-j1/stop"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "job-j1/stop").Step
			if s.Kind != model.StepKindControl || s.Reason != "stale: files in the job's scope changed since its tree abcdef01" || !slices.Equal(s.Statuses, []model.Status{model.StatusStopped}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"missed deadline is chased", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "deadline missed"
		}, []string{"job-j1/chase"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "job-j1/chase").Step
			if s.Kind != model.StepKindControl || !slices.Equal(s.Statuses, []model.Status{model.StatusStopped}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"queued job past its original budget is not chased", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.QueuedAt = queuedAt(115)
			j.QueueReason = "low memory"
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "queued"
		}, nil, []string{"task-1/code-check: queued (low memory)"}, nil},
		{"queued longer than QueueMinutes is chased", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.QueuedAt = queuedAt(60) // now is 120: 60 minutes
			j.QueueReason = "low memory"
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "queued"
		}, []string{"job-j1/chase"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "job-j1/chase").Step
			if s.Reason != "queued 60 min: low memory" || !slices.Equal(s.Statuses, []model.Status{model.StatusStopped, model.StatusAnswered}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"answered restarts the queue clock", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.QueuedAt = queuedAt(60)
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "queued"
			put(in, rec("job-j1/chase", model.StatusAnswered, 100))
		}, nil, []string{"task-1/code-check: queued ()"}, nil},
		{"answered clock expires again", func(in *Input) {
			j := jobAt("j1", "task-1/code-check")
			j.QueuedAt = queuedAt(60)
			j.QueueReason = "busy"
			in.Jobs = []jobs.Job{j}
			in.JobAlive["j1"], in.JobState["j1"] = true, "queued"
			put(in, rec("job-j1/chase", model.StatusAnswered, 80))
		}, []string{"job-j1/chase"}, nil, func(t *testing.T, d Decision) {
			if r := find(t, d, "job-j1/chase").Step.Reason; r != "queued 40 min: busy" {
				t.Errorf("reason = %q", r)
			}
		}},
		{"command step with a running job waits", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "running"
		}, nil, []string{"task-1/code-check: job j1 running"}, nil},
		{"command step with a dead job is ready again", func(in *Input) {
			put(in, running("task-1/code-check", model.StepKindCommand))
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobState["j1"] = "lost"
		}, []string{"task-1/code-check"}, nil, nil},
		{"two infrastructure exits ask the human", func(in *Input) {
			in.InfraExits["task-1/code-check"] = 2
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check"), jobAt("j2", "task-1/code-check")}
		}, []string{"human/job-task-1/code-check"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "human/job-task-1/code-check").Step
			if s.Kind != model.StepKindHuman || !strings.Contains(s.Reason, "/jobs/j2.log") || !slices.Equal(s.Statuses, []model.Status{model.StatusAnswered}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"one infrastructure exit re-emits the step", func(in *Input) { in.InfraExits["task-1/code-check"] = 1 }, []string{"task-1/code-check"}, nil, nil},
		{"late agent step is chased", func(in *Input) {
			r := running("task-2/implement", model.StepKindAgent)
			r.Deadline = at(100)
			put(in, r)
		}, []string{"chase/task-2/implement", "task-1/code-check"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "chase/task-2/implement").Step
			if s.Kind != model.StepKindControl || !slices.Equal(s.Statuses, []model.Status{model.StatusStopped, model.StatusAnswered}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"agent step within its deadline is not chased", func(in *Input) {
			r := running("task-1/implement", model.StepKindAgent)
			r.Deadline = at(150)
			put(in, r)
			delete(in.Run.Steps, "task-1/code-check")
		}, nil, []string{"task-1/implement: running"}, nil},
		{"control steps join ready work", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "gate/x")}
			in.JobAlive["j1"], in.JobStale["j1"], in.JobState["j1"] = true, true, "running"
		}, []string{"job-j1/stop", "task-1/code-check"}, nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := checkingInput()
			tc.mutate(&in)
			d := Decide(in)
			if got := ids(d.Ready); !slices.Equal(got, tc.ready) {
				t.Fatalf("ready = %v, want %v (waiting %v)", got, tc.ready, d.Waiting)
			}
			if !slices.Equal(d.Waiting, tc.waiting) {
				t.Errorf("waiting = %v, want %v", d.Waiting, tc.waiting)
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

func TestDecideAlert(t *testing.T) {
	queuedJob := func(in *Input, minutes int) {
		j := jobAt("j1", "task-1/code-check")
		q := at(120 - minutes)
		j.QueuedAt, j.QueueReason = &q, "low memory"
		in.Jobs = []jobs.Job{j}
		in.JobAlive["j1"], in.JobState["j1"] = true, "queued"
	}
	lateAgent := func(in *Input) {
		r := running("task-2/implement", model.StepKindAgent)
		r.Deadline = at(100)
		put(in, r)
	}
	tests := []struct {
		name   string
		mutate func(*Input)
		want   *Alert
	}{
		{"none", func(in *Input) {}, nil},
		{"ready human step needs you", func(in *Input) {
			in.InfraExits["task-1/code-check"] = 2
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check"), jobAt("j2", "task-1/code-check")}
		}, &Alert{Kind: AlertNeedsYou, Step: "human/job-task-1/code-check",
			Reason: "2 infrastructure exits of task-1/code-check; latest job log: /jobs/j2.log"}},
		{"running human record needs you", func(in *Input) { put(in, humanRunning("human/q1")) },
			&Alert{Kind: AlertNeedsYou, Step: "human/q1", Reason: "which way?"}},
		{"first needs-you by step id", func(in *Input) { put(in, humanRunning("human/b"), humanRunning("human/a")) },
			&Alert{Kind: AlertNeedsYou, Step: "human/a", Reason: "which way?"}},
		{"needs-you beats late and queued", func(in *Input) {
			lateAgent(in)
			queuedJob(in, 60)
			put(in, humanRunning("human/q1"))
		}, &Alert{Kind: AlertNeedsYou, Step: "human/q1", Reason: "which way?"}},
		{"late beats queued", func(in *Input) {
			lateAgent(in)
			queuedJob(in, 60)
		}, &Alert{Kind: AlertLate, Step: "chase/task-2/implement", Reason: "task-2/implement is past its deadline"}},
		{"a running chase record stays late", func(in *Input) {
			lateAgent(in)
			c := running("chase/task-2/implement", model.StepKindControl)
			c.Reason = "task-2/implement is past its deadline"
			put(in, c)
		}, &Alert{Kind: AlertLate, Step: "chase/task-2/implement", Reason: "task-2/implement is past its deadline"}},
		{"first late by step id", func(in *Input) {
			for _, id := range []string{"task-9/implement", "task-8/implement"} {
				r := running(id, model.StepKindAgent)
				r.Deadline = at(100)
				put(in, r)
			}
		}, &Alert{Kind: AlertLate, Step: "chase/task-8/implement", Reason: "task-8/implement is past its deadline"}},
		{"missed job deadline is late", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "deadline missed"
		}, &Alert{Kind: AlertLate, Step: "job-j1/chase", Reason: "deadline missed for task-1/code-check"}},
		{"queued command step", func(in *Input) { queuedJob(in, 5) },
			&Alert{Kind: AlertQueued, Step: "task-1/code-check", Reason: "low memory"}},
		{"queue chase is queued, not late", func(in *Input) { queuedJob(in, 60) },
			&Alert{Kind: AlertQueued, Step: "job-j1/chase", Reason: "queued 60 min: low memory"}},
		{"running job is no alert", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "running"
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := checkingInput()
			tc.mutate(&in)
			got := Decide(in).Alert
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("alert = %+v, want nil", *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Errorf("alert = %+v, want %+v", got, *tc.want)
			}
		})
	}
}
