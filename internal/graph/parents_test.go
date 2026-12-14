package graph

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// parentAt is a run whose parent "0" stands in phase with rounds fix rounds
// counted.
func parentAt(phase string, rounds int) *state.RunState {
	return &state.RunState{
		Steps: map[string]*state.StepRecord{},
		Items: map[model.TaskID]*state.ItemState{"0": {Phase: phase, Rounds: rounds}},
	}
}

// parentFixRecs puts parent-0/fix-1 .. fix-n done on run, at minutes 10+i.
func parentFixRecs(run *state.RunState, n int) *state.RunState {
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("parent-0/fix-%d", i)
		run.Steps[id] = rec(id, model.StatusDone, 10+i)
	}
	return run
}

// applyParentRec finishes r on the parent of run and returns its item state
// and the ledger events.
func applyParentRec(t *testing.T, run *state.RunState, r *state.StepRecord) (*state.ItemState, []state.LedgerEvent) {
	t.Helper()
	run.Steps[r.ID] = r
	evs := ApplyParent(run, r, testCfg())
	return run.Items["0"], evs
}

// fireParentAt fires a condition event at parent "0" in phase with facts.
func fireParentAt(run *state.RunState, phase string, ev string, f parentFacts) *parentCtx {
	run.Items["0"].Phase = phase
	c := &parentCtx{applyCtx: &applyCtx{run: run, cfg: testCfg(), task: "0", it: run.Items["0"]}, parent: f}
	c.fire(ev)
	return c
}

func answered(id string, accept bool, min int) *state.StepRecord {
	h := rec(id, model.StatusAnswered, min)
	h.Accept = accept
	return h
}

func TestParentChartValid(t *testing.T) {
	if errs := chart.Validate(ParentChart); len(errs) > 0 {
		t.Fatalf("ParentChart invalid: %v", errs)
	}
	for _, tr := range ParentChart.Transitions {
		if slices.Contains(ParentChart.Ignored[tr.Source], tr.Event) {
			t.Errorf("(%s, %s) has a row and an ignored entry", tr.Source, tr.Event)
		}
	}
	want := []string{ParentWaiting, ParentChecking, ParentFixing, ParentCommitting, ParentNeedsHuman, ParentCommitted}
	var got []string
	for _, s := range ParentChart.States {
		if s.Parent == parentRoot {
			got = append(got, s.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	if len(ParentChart.Transitions) != 18 {
		t.Errorf("ParentChart has %d rows, want the 18 of the S17.7 table", len(ParentChart.Transitions))
	}
}

func TestParentChildrenDone(t *testing.T) {
	c := fireParentAt(parentAt(ParentWaiting, 0), ParentWaiting, EvChildrenDone, parentFacts{IntegrationTest: true})
	if c.it.Phase != ParentChecking {
		t.Errorf("with an integration test: phase %q", c.it.Phase)
	}
	c = fireParentAt(parentAt(ParentWaiting, 0), ParentWaiting, EvChildrenDone, parentFacts{})
	if c.it.Phase != ParentCommitted {
		t.Errorf("without an integration test: phase %q", c.it.Phase)
	}
}

func TestParentCheckPassWithoutFixes(t *testing.T) {
	it, evs := applyParentRec(t, parentAt(ParentChecking, 0), rec("parent-0/check", model.StatusPass, 20))
	if it.Phase != ParentCommitted || len(evs) != 0 {
		t.Errorf("phase %q events %v", it.Phase, evs)
	}
}

func TestParentCheckPassAfterFix(t *testing.T) {
	it, _ := applyParentRec(t, parentFixRecs(parentAt(ParentChecking, 1), 1), rec("parent-0/check", model.StatusPass, 24))
	if it.Phase != ParentCommitting {
		t.Errorf("phase %q", it.Phase)
	}
	it, _ = applyParentRec(t, parentFixRecs(parentAt(ParentCommitting, 1), 1), rec("parent-0/commit", model.StatusDone, 25))
	if it.Phase != ParentCommitted {
		t.Errorf("after commit: phase %q", it.Phase)
	}
}

// TestParentCheckPassAfterCommit: a re-check that passes after a fix round
// and a done parent commit needs no new commit: the parent's done check reads
// isDone(commit).
func TestParentCheckPassAfterCommit(t *testing.T) {
	run := parentFixRecs(parentAt(ParentChecking, 1), 1)
	run.Steps["parent-0/commit"] = rec("parent-0/commit", model.StatusDone, 25)
	it, _ := applyParentRec(t, run, rec("parent-0/check", model.StatusPass, 30))
	if it.Phase != ParentCommitted {
		t.Errorf("phase %q, want committed", it.Phase)
	}
}

func TestParentCheckFailRoundsLeft(t *testing.T) {
	it, _ := applyParentRec(t, parentAt(ParentChecking, 0), rec("parent-0/check", model.StatusFail, 20))
	if it.Phase != ParentFixing || it.Rounds != 1 {
		t.Errorf("phase %q rounds %d", it.Phase, it.Rounds)
	}
	it, _ = applyParentRec(t, parentAt(ParentFixing, 1), rec("parent-0/fix-1", model.StatusDone, 22))
	if it.Phase != ParentChecking || it.Rounds != 1 {
		t.Errorf("after the fix: phase %q rounds %d", it.Phase, it.Rounds)
	}
	// The last round within the cap still fixes.
	it, _ = applyParentRec(t, parentFixRecs(parentAt(ParentChecking, 4), 4), rec("parent-0/check", model.StatusFail, 20))
	if it.Phase != ParentFixing || it.Rounds != 5 {
		t.Errorf("round 5: phase %q rounds %d", it.Phase, it.Rounds)
	}
}

func TestParentCheckFailAtCap(t *testing.T) {
	it, evs := applyParentRec(t, parentFixRecs(parentAt(ParentChecking, 5), 5), rec("parent-0/check", model.StatusFail, 30))
	if it.Phase != ParentNeedsHuman || it.Rounds != 5 || len(evs) != 0 {
		t.Errorf("phase %q rounds %d events %v", it.Phase, it.Rounds, evs)
	}
}

func TestParentHumanAccept(t *testing.T) {
	it, evs := applyParentRec(t, parentAt(ParentNeedsHuman, 5), answered("human/parent-0", true, 31))
	if it.Phase != ParentCommitted || len(evs) != 0 {
		t.Errorf("phase %q events %v (the accept note belongs to applyRunLevel)", it.Phase, evs)
	}
}

func TestParentHumanRetry(t *testing.T) {
	run := parentFixRecs(parentAt(ParentNeedsHuman, 5), 5)
	it, _ := applyParentRec(t, run, answered("human/parent-0", false, 31))
	if it.Phase != ParentFixing || it.Rounds != 6 {
		t.Fatalf("phase %q rounds %d", it.Phase, it.Rounds)
	}
	// The granted fix and a failing re-check: the cap asks again.
	it, _ = applyParentRec(t, run, rec("parent-0/fix-6", model.StatusDone, 35))
	if it.Phase != ParentChecking {
		t.Fatalf("after fix-6: phase %q", it.Phase)
	}
	it, _ = applyParentRec(t, run, rec("parent-0/check", model.StatusFail, 36))
	if it.Phase != ParentNeedsHuman || it.Rounds != 6 {
		t.Errorf("after the granted fix: phase %q rounds %d", it.Phase, it.Rounds)
	}
}

func TestParentStepDoneIgnored(t *testing.T) {
	cases := []struct {
		phase string
		r     *state.StepRecord
	}{
		{ParentWaiting, rec("parent-0/check", model.StatusPass, 20)},
		{ParentCommitted, rec("parent-0/check", model.StatusFail, 20)},
		{ParentChecking, rec("parent-0/commit", model.StatusDone, 20)},
		{ParentFixing, rec("parent-0/check", model.StatusFail, 20)},
		{ParentNeedsHuman, rec("parent-0/check", model.StatusFail, 20)},
		{ParentCommitting, rec("parent-0/fix-1", model.StatusDone, 20)},
		{ParentChecking, rec("parent-01/check", model.StatusFail, 20)},
	}
	for _, tc := range cases {
		it, evs := applyParentRec(t, parentAt(tc.phase, 1), tc.r)
		if it.Phase != tc.phase || it.Rounds != 1 || len(evs) != 0 {
			t.Errorf("%s in %s: phase %q rounds %d events %v", tc.r.ID, tc.phase, it.Phase, it.Rounds, evs)
		}
	}
	// A record of no parent, and a parent with no phase yet (waiting).
	run := parentAt("", 0)
	if evs := ApplyParent(run, rec("task-1/implement", model.StatusDone, 1), testCfg()); len(evs) != 0 || run.Items["0"].Phase != "" {
		t.Errorf("task record: events %v phase %q", evs, run.Items["0"].Phase)
	}
	if evs := ApplyParent(run, rec("parent-0/check", model.StatusPass, 1), testCfg()); len(evs) != 0 || run.Items["0"].Phase != ParentWaiting {
		t.Errorf("unset phase: events %v phase %q", evs, run.Items["0"].Phase)
	}
}

// An ignored step-done of a parent with no item state changes nothing: the
// item is not created.
func TestApplyParentIgnoredCreatesNoItem(t *testing.T) {
	run := parentAt("", 0)
	delete(run.Items, "0")
	if evs := ApplyParent(run, rec("parent-0/check", model.StatusPass, 1), testCfg()); len(evs) != 0 {
		t.Errorf("events %v", evs)
	}
	if _, ok := run.Items["0"]; ok {
		t.Errorf("item created: %+v", run.Items["0"])
	}
}

func TestParentCheckStale(t *testing.T) {
	c := fireParentAt(parentAt(ParentChecking, 0), ParentChecking, EvCheckStale, parentFacts{})
	if c.it.Phase != ParentChecking {
		t.Errorf("checking: phase %q", c.it.Phase)
	}
	// Fixing and committing re-run a stale check first.
	for _, ph := range []string{ParentFixing, ParentCommitting} {
		c = fireParentAt(parentAt(ph, 1), ph, EvCheckStale, parentFacts{})
		if c.it.Phase != ParentChecking || c.it.Rounds != 1 {
			t.Errorf("%s: phase %q rounds %d", ph, c.it.Phase, c.it.Rounds)
		}
	}
	// Before the final stage a stale check re-runs.
	c = fireParentAt(parentAt(ParentCommitted, 0), ParentCommitted, EvCheckStale, parentFacts{})
	if c.it.Phase != ParentChecking {
		t.Errorf("committed before the final stage: phase %q", c.it.Phase)
	}
	// After it started, the final reviews and gates own the files.
	run := parentAt(ParentCommitted, 0)
	run.Steps["final/review"] = rec("final/review", model.StatusFail, 21)
	c = fireParentAt(run, ParentCommitted, EvCheckStale, parentFacts{})
	if c.it.Phase != ParentCommitted {
		t.Errorf("committed after the final stage started: phase %q", c.it.Phase)
	}
	// An archived final record does not count.
	run = parentAt(ParentCommitted, 0)
	run.Steps["final/review"+state.ArchiveMarker+"1"] = rec("final/review"+state.ArchiveMarker+"1", model.StatusFail, 21)
	c = fireParentAt(run, ParentCommitted, EvCheckStale, parentFacts{})
	if c.it.Phase != ParentChecking {
		t.Errorf("archived final record: phase %q", c.it.Phase)
	}
}

func TestParentChildrenPending(t *testing.T) {
	for _, phase := range []string{ParentCommitted, ParentChecking, ParentFixing, ParentCommitting} {
		c := fireParentAt(parentAt(phase, 2), phase, EvChildrenPending, parentFacts{LeafPending: true})
		if c.it.Phase != ParentWaiting || c.it.Rounds != 2 {
			t.Errorf("from %s: phase %q rounds %d", phase, c.it.Phase, c.it.Rounds)
		}
		c = fireParentAt(parentAt(phase, 2), phase, EvChildrenPending, parentFacts{})
		if c.it.Phase != phase {
			t.Errorf("from %s without a pending leaf: phase %q", phase, c.it.Phase)
		}
	}
	c := fireParentAt(parentAt(ParentNeedsHuman, 5), ParentNeedsHuman, EvChildrenPending, parentFacts{LeafPending: true})
	if c.it.Phase != ParentNeedsHuman {
		t.Errorf("needs-human ignores children-pending: phase %q", c.it.Phase)
	}
}

// parentInput is the input of TestDecideParent: parent "0" over committed
// leaves "1" and "2", with an integration test.
func parentInput() Input {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1", "2"}, IntegrationTest: "go test ./..."}
	c1, c2 := leaf("1", "a.go"), leaf("2", "b.go")
	c1.Parent, c2.Parent = "0", "0"
	in.Plan = mkPlan(p, c1, c2)
	in.Run.Batches = [][]model.TaskID{{"1", "2"}}
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	in.BranchClasses = map[string][]string{"backend": {"a.go"}}
	return in
}

func fiveFixesAndFail(in *Input) {
	for i := 1; i <= 5; i++ {
		put(in, rec("parent-0/fix-"+string(rune('0'+i)), model.StatusDone, 20+i))
	}
	put(in, rec("parent-0/check", model.StatusFail, 30))
}

// TestParentPhaseOfMatchesParentDone pins parentPhaseOf on the inputs of
// the parent tests; each phase is the one the parent's done emission implies.
func TestParentPhaseOfMatchesParentDone(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		want   string
	}{
		{"children done runs the integration check", func(in *Input) {}, ParentChecking},
		{"a child still open blocks the check", func(in *Input) { setItem(in, "2", state.ItemState{}) }, ParentWaiting},
		{"check fail makes a parent fix", func(in *Input) { put(in, rec("parent-0/check", model.StatusFail, 20)) }, ParentFixing},
		{"fix done re-checks", func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20), rec("parent-0/fix-1", model.StatusDone, 22))
		}, ParentChecking},
		{"running fix", func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20), running("parent-0/fix-1", model.StepKindAgent))
		}, ParentFixing},
		{"running check", func(in *Input) { put(in, running("parent-0/check", model.StepKindCommand)) }, ParentChecking},
		{"re-check pass after a fix commits", func(in *Input) {
			put(in, rec("parent-0/fix-1", model.StatusDone, 22), rec("parent-0/check", model.StatusPass, 24))
		}, ParentCommitting},
		{"parent commit done", func(in *Input) {
			put(in, rec("parent-0/fix-1", model.StatusDone, 22), rec("parent-0/check", model.StatusPass, 24), rec("parent-0/commit", model.StatusDone, 25))
		}, ParentCommitted},
		{"first-time pass needs no commit", func(in *Input) { put(in, rec("parent-0/check", model.StatusPass, 20)) }, ParentCommitted},
		{"stale parent check re-runs", func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
			in.Stale["parent-0/check"] = true
		}, ParentChecking},
		{"too many parent fixes ask the human", fiveFixesAndFail, ParentNeedsHuman},
		{"an answer grants one more fix", func(in *Input) {
			fiveFixesAndFail(in)
			put(in, rec("human/parent-0", model.StatusAnswered, 31))
		}, ParentFixing},
		{"the granted fix fails again", func(in *Input) {
			fiveFixesAndFail(in)
			put(in, rec("human/parent-0", model.StatusAnswered, 31), rec("parent-0/fix-6", model.StatusDone, 35), rec("parent-0/check", model.StatusFail, 36))
		}, ParentNeedsHuman},
		{"accepted failing check", func(in *Input) {
			fiveFixesAndFail(in)
			put(in, answered("human/parent-0", true, 31))
		}, ParentCommitted},
		{"stale check during the final wave", func(in *Input) {
			allPass(in, 20, "parent-0/check", "final/review", "final/refactor")
			put(in, rec("final/review", model.StatusFail, 21), running("final/fix-1", model.StepKindAgent))
			in.Stale["parent-0/check"] = true
		}, ParentCommitted},
		{"no integration test", func(in *Input) { in.Plan.Tasks["0"].IntegrationTest = "" }, ParentCommitted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := parentInput()
			tc.mutate(&in)
			if got := parentPhaseOf(in, in.Plan.Tasks["0"]); got != tc.want {
				t.Errorf("parentPhaseOf = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParentPhaseOfNested covers a parent of parents: the outer parent
// waits until the inner parent is committed.
func TestParentPhaseOfNested(t *testing.T) {
	in := baseInput()
	outer := &plan.Task{ID: "0", Children: []model.TaskID{"1"}, IntegrationTest: "go test ./..."}
	inner := &plan.Task{ID: "1", Parent: "0", Children: []model.TaskID{"2"}, IntegrationTest: "go test ./inner"}
	l := leaf("2", "a.go")
	l.Parent = "1"
	in.Plan = mkPlan(outer, inner, l)
	setItem(&in, "2", state.ItemState{Committed: true})
	if got := parentPhaseOf(in, outer); got != ParentWaiting {
		t.Errorf("inner unchecked: outer = %q", got)
	}
	if got := parentPhaseOf(in, inner); got != ParentChecking {
		t.Errorf("inner = %q", got)
	}
	put(&in, rec("parent-1/check", model.StatusPass, 20))
	if got := parentPhaseOf(in, outer); got != ParentChecking {
		t.Errorf("inner committed: outer = %q", got)
	}
}

func TestParentLifecycleD2Golden(t *testing.T) {
	got := ParentLifecycleD2()
	if !strings.HasPrefix(got, "vars: {d2-config: {layout-engine: tala; pad: 10}}\n") {
		t.Errorf("D2 header = %q", strings.SplitN(got, "\n", 2)[0])
	}
	const golden = "../../docs/diagrams/parent-lifecycle.d2"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("parent-lifecycle.d2 differs; run go test ./internal/graph/ -update")
	}
}
