package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
)

// idleLateAgent is a late agent step (the closure in control_test.go is
// local to one test, so this file has its own).
func idleLateAgent(in *Input) {
	r := running("task-2/implement", model.StepKindAgent)
	r.Deadline = at(100)
	put(in, r)
}

func idleJob(in *Input, waits string) {
	j := jobAt("j1", "task-1/code-check")
	j.Idle = &jobs.IdleState{Since: at(90), WaitsOn: waits}
	in.Jobs = []jobs.Job{j}
	in.JobAlive["j1"], in.JobState["j1"] = true, jobs.StateRunning
}

func TestIdleAlert(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "pid 7 (flock) waits for flock lock on /tmp/x.lock held by pid 6 (flock), inside this job")
	got := Decide(in).Alert
	want := Alert{Kind: AlertIdle, Step: "task-1/code-check",
		Reason: "job j1 idle since " + at(90).UTC().Format("15:04") + ": pid 7 (flock) waits for flock lock on /tmp/x.lock held by pid 6 (flock), inside this job"}
	if got == nil || *got != want {
		t.Fatalf("alert = %+v, want %+v", got, want)
	}
	if want.Reason != IdleReason(in.Jobs[0]) {
		t.Fatalf("IdleReason = %q", IdleReason(in.Jobs[0]))
	}
}

func TestIdleRanksBelowNeedsYouAboveLate(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "")
	idleLateAgent(&in)
	if got := Decide(in).Alert; got == nil || got.Kind != AlertIdle || !strings.HasSuffix(got.Reason, "no CPU or output") {
		t.Fatalf("alert = %+v, want idle over late", got)
	}
	put(&in, humanRunning("human/q1"))
	if got := Decide(in).Alert; got == nil || got.Kind != AlertNeedsYou {
		t.Fatalf("alert = %+v, want needs-you", got)
	}
}

// With checkingInput the code-check job is the only open work, so Ready is
// empty and Waiting holds its line (as the queued cases in control_test.go).
func TestIdleWaitLine(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "pid 7 (sleep) waits in hrtimer_nanosleep")
	d := Decide(in)
	want := []string{"task-1/code-check: job j1 running (idle: pid 7 (sleep) waits in hrtimer_nanosleep)"}
	if len(d.Ready) != 0 || !slices.Equal(d.Waiting, want) {
		t.Fatalf("ready = %v, waiting = %q", ids(d.Ready), d.Waiting)
	}
	idleJob(&in, "")
	if d = Decide(in); !slices.Equal(d.Waiting, []string{"task-1/code-check: job j1 running (idle: no CPU or output)"}) {
		t.Fatalf("waiting = %q", d.Waiting)
	}
}

func TestIdleAlertJobStepFallback(t *testing.T) {
	j := jobs.Job{ID: "j9"}
	if got := IdleAlert(j); got.Step != "job-j9" || got.Kind != AlertIdle || got.Reason != "" {
		t.Fatalf("not idle: %+v", got)
	}
	j.Idle = &jobs.IdleState{Since: at(90)}
	want := Alert{Kind: AlertIdle, Step: "job-j9", Reason: "job j9 idle since " + at(90).UTC().Format("15:04") + ": no CPU or output"}
	if got := IdleAlert(j); got != want {
		t.Fatalf("IdleAlert = %+v, want %+v", got, want)
	}
	j.Step = "task-1/code-check"
	if got := IdleAlert(j); got.Step != "task-1/code-check" {
		t.Fatalf("step = %q", got.Step)
	}
}

func TestDeadIdleJobRaisesNoAlert(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "")
	in.JobAlive["j1"] = false
	if got := Decide(in).Alert; got != nil && got.Kind == AlertIdle {
		t.Fatalf("dead job raised %+v", got)
	}
}
