package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestReplanKeptLoggedByKind(t *testing.T) {
	e := replanReady(t)
	// The controller keeps the plan: no edit, no --plan.
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	if !e.hasLedger(state.KindReplanKept, replanKept) {
		t.Errorf("no %s event: %+v", state.KindReplanKept, e.ledger())
	}
	if e.hasLedger(state.KindReplan, replanKept) {
		t.Error("the kept replan is logged as a replan event")
	}
	_, rs := e.rs()
	started := rs.Steps["task-1/replan"].Started
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	// The kept replan is not an adopted plan.
	if p.planAdoptedSince(started) {
		t.Error("planAdoptedSince counts the replan-kept event")
	}
	// The kind decides, not the text: a replan event counts whatever it says.
	p.ledger(state.LedgerEvent{Kind: state.KindReplan, Step: "task-2/replan", Task: "2", Text: replanKept})
	if !p.planAdoptedSince(started) {
		t.Error("planAdoptedSince ignores a replan event by its text")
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
