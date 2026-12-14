package engine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestReplanKeptLoggedByKind(t *testing.T) {
	e := replanReady(t)
	// The controller keeps the plan: no edit, no --plan.
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	if !e.hasLedger(state.KindReplanKept, graph.ReplanKeptText) {
		t.Errorf("no %s event: %+v", state.KindReplanKept, e.ledger())
	}
	if e.hasLedger(state.KindReplan, graph.ReplanKeptText) {
		t.Error("the kept replan is logged as a replan event")
	}
}

func TestStalePlanReviewClearedByNewReview(t *testing.T) {
	// D2: a plan review runs when the replan starts. A structural edit
	// before the replan is emitted starts a review episode in the same
	// pass; the next pass sees the replan running and archives the review.
	// An edit made while the replan runs is held (S8.7).
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	s1 := e.step(e.next(), "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	editPlan(t, e)
	d := e.next()
	e.step(d, "task-1/replan")
	e.step(d, "plan-review")
	e.next()
	if _, rs := e.rs(); !rs.StalePlanReview {
		t.Fatal("archiving a running plan-review does not set StalePlanReview")
	}
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nMore.\n")
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	// A new plan review starts and finishes.
	d = e.next()
	pr := e.step(d, "plan-review")
	if _, rs := e.rs(); rs.StalePlanReview {
		t.Fatal("a new plan-review start does not clear StalePlanReview")
	}
	e.reportFor(pr, reviewPass)
	e.mustDone("plan-review", model.StatusPass, DoneOpts{})
	// Leaf 1 goes over the diff limit again, and a second replan edits the
	// plan: the finished plan-review is deleted, not archived.
	d = e.next()
	s1 = e.step(d, "task-1/implement")
	e.write("a.txt", "5\n6\n7\n8\n9\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	e.step(e.next(), "task-1/replan")
	editPlan(t, e)
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	_, rs := e.rs()
	if rs.Steps[graph.PlanReviewStep] != nil {
		t.Fatalf("the finished plan-review is still live: %v", sortedKeys(rs.Steps))
	}
	if rs.StalePlanReview {
		t.Error("deleting a finished plan-review sets StalePlanReview")
	}
	// A stray result reaches the unknown-step error, not the D2 drop.
	err := e.done("plan-review", model.StatusPass, DoneOpts{})
	if err == nil || errors.Is(err, ErrResultDropped) || !strings.Contains(err.Error(), "unknown step plan-review") {
		t.Fatalf("stray plan-review result after a later replan: %v, want unknown step plan-review", err)
	}
}

func TestRecordDispatchFacts(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	step := model.Step{ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1",
		Statuses: []model.Status{model.StatusDone}, Effort: "high", Advisor: true, Resume: "agent-1"}
	dec := graph.Decision{Ready: []graph.Action{{Step: step}}}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	p.close()
	_, rs := e.rs()
	if r := rs.Steps["task-1/implement"]; r.Effort != "high" || !r.Advisor || r.Resume != "agent-1" || r.Attempt != 1 {
		t.Errorf("attempt 1 record facts: effort %q advisor %v resume %q attempt %d", r.Effort, r.Advisor, r.Resume, r.Attempt)
	}
	// An attempt-2 record carries its own facts, not the first attempt's.
	p, err = openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	p.rs.Steps["task-1/implement"].State = state.StepDone
	step.Effort, step.Advisor, step.Resume = "low", false, ""
	dec = graph.Decision{Ready: []graph.Action{{Step: step}}}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	p.close()
	_, rs = e.rs()
	if r := rs.Steps["task-1/implement"]; r.Effort != "low" || r.Advisor || r.Resume != "" || r.Attempt != 2 {
		t.Errorf("attempt 2 record facts: effort %q advisor %v resume %q attempt %d", r.Effort, r.Advisor, r.Resume, r.Attempt)
	}
}

// A new done record of a step fires step-done even when its end time equals
// the one the chart last saw: a frozen clock gives a re-run the same instant.
func TestFinishRecordUnseesDone(t *testing.T) {
	e := replanReady(t)
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if p.rs.Chart == nil {
		p.rs.Chart = &state.ChartState{}
	}
	p.rs.Chart.Seen.Done = map[string]time.Time{"size-check": at}
	p.finishRecord(&state.StepRecord{ID: "size-check", Kind: model.StepKindAuto, State: state.StepDone,
		Status: model.StatusPass, Started: at, Ended: at}, nil)
	if _, seen := p.rs.Chart.Seen.Done["size-check"]; seen {
		t.Error("the new done record is still seen at its end time")
	}
}

// pass.warn writes to Options.Warn only; a nil Warn discards the warning
// (Options).
func TestPassWarnNilDiscards(t *testing.T) {
	var buf bytes.Buffer
	(&pass{o: Options{Warn: &buf}}).warn("step %s", "x")
	if got, want := buf.String(), "spindle: warning: step x\n"; got != want {
		t.Errorf("warning = %q, want %q", got, want)
	}
	(&pass{}).warn("dropped")
}
