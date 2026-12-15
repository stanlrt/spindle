package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// sleaf is a leaf with produced and consumed symbols.
func sleaf(id string, files []string, produces, consumes []string) *plan.Task {
	t := leaf(id, files...)
	t.Produces, t.Consumes = produces, consumes
	return t
}

// walkLines runs runCtx.schedule without Decide's filtering and returns the
// ready step ids in emission order plus every waiting line.
func walkLines(in Input) ([]string, []string) {
	c := writerCtx(in)
	c.schedule()
	var order []string
	for _, a := range c.ready {
		order = append(order, a.Step.ID)
	}
	return order, c.waiting
}

func schedInput(tasks ...*plan.Task) Input {
	in := baseInput()
	in.Plan = mkPlan(tasks...)
	in.Run.Batches = nil
	return in
}

func TestSlowLayerOneLeafDoesNotDelayUnrelatedConsumer(t *testing.T) {
	in := schedInput(
		sleaf("1", []string{"a.go"}, []string{"S"}, nil),
		sleaf("2", []string{"b.go"}, nil, nil),
		sleaf("3", []string{"c.go"}, nil, []string{"S"}),
	)
	// The batches say {1,2} then {3}; they are informational only.
	in.Run.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
	setItem(&in, "1", state.ItemState{Committed: true})
	put(&in, running("task-2/implement", model.StepKindAgent))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
		t.Errorf("ready = %v, want [task-3/implement]", got)
	}
}

func TestConsumerWaitsForProducer(t *testing.T) {
	in := schedInput(
		sleaf("1", []string{"a.go"}, []string{"S", "T"}, nil),
		sleaf("2", []string{"b.go"}, []string{"U"}, nil),
		sleaf("3", []string{"c.go"}, nil, []string{"U", "S"}),
	)
	put(&in, running("task-1/implement", model.StepKindAgent), running("task-2/implement", model.StepKindAgent))
	d := Decide(in)
	if len(d.Ready) != 0 {
		t.Fatalf("ready = %v", ids(d.Ready))
	}
	// First missing producer in plan order is task-1, and only that one.
	if !slices.Contains(d.Waiting, "task-3: waits for task-1 (consumes S)") {
		t.Errorf("waiting = %v", d.Waiting)
	}
	for _, l := range d.Waiting {
		if l == "task-3: waits for task-2 (consumes U)" {
			t.Errorf("second producer listed: %v", d.Waiting)
		}
	}
	setItem(&in, "1", state.ItemState{Committed: true})
	d = Decide(in)
	if !slices.Contains(d.Waiting, "task-3: waits for task-2 (consumes U)") {
		t.Errorf("after task-1 commits, waiting = %v", d.Waiting)
	}
	setItem(&in, "2", state.ItemState{Committed: true})
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
		t.Errorf("ready = %v", got)
	}
}

func TestOverlappingReadyLeavesRunOneAtATime(t *testing.T) {
	in := schedInput(leaf("1", "x.go", "a.go"), leaf("2", "x.go", "b.go"), leaf("3", "c.go"))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/implement", "task-3/implement"}) {
		t.Fatalf("ready = %v", got)
	}
	put(&in, running("task-1/implement", model.StepKindAgent))
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-2: waits for task-1 (file x.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
		t.Errorf("while task-1 runs, ready = %v", got)
	}
	setItem(&in, "1", state.ItemState{Committed: true})
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-2/implement", "task-3/implement"}) {
		t.Errorf("after task-1 commits, ready = %v", got)
	}
}

func TestSharedFileLineNamesFirstSortedPath(t *testing.T) {
	in := schedInput(leaf("1", "z.go", "m.go"), leaf("2", "m.go", "z.go"))
	put(&in, running("task-1/implement", model.StepKindAgent))
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-2: waits for task-1 (file m.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
}

func TestCriticalPathOrder(t *testing.T) {
	t.Run("longer chain first, ties in plan order", func(t *testing.T) {
		in := schedInput(
			sleaf("1", []string{"a.go"}, nil, nil),
			sleaf("2", []string{"b.go"}, nil, nil),
			sleaf("3", []string{"c.go"}, []string{"S"}, nil),
			sleaf("4", []string{"d.go"}, nil, []string{"S"}),
			sleaf("5", []string{"e.go"}, nil, nil),
		)
		order, _ := walkLines(in)
		want := []string{"task-3/implement", "task-1/implement", "task-2/implement", "task-5/implement"}
		if !slices.Equal(order, want) {
			t.Errorf("order = %v, want %v", order, want)
		}
	})
	t.Run("committed leaves do not lengthen a chain", func(t *testing.T) {
		in := schedInput(
			sleaf("1", []string{"a.go"}, nil, nil),
			sleaf("2", []string{"b.go"}, []string{"S"}, nil),
			sleaf("3", []string{"c.go"}, nil, []string{"S"}),
		)
		setItem(&in, "3", state.ItemState{Committed: true})
		order, _ := walkLines(in)
		if want := []string{"task-1/implement", "task-2/implement"}; !slices.Equal(order, want) {
			t.Errorf("order = %v, want %v", order, want)
		}
	})
	t.Run("sharing a file, the later leaf heading the longer chain starts first", func(t *testing.T) {
		in := schedInput(
			sleaf("1", []string{"x.go"}, nil, nil),
			sleaf("2", []string{"x.go"}, []string{"S"}, nil),
			sleaf("3", []string{"y.go"}, nil, []string{"S"}),
		)
		order, waiting := walkLines(in)
		if want := []string{"task-2/implement"}; !slices.Equal(order, want) {
			t.Errorf("order = %v, want %v", order, want)
		}
		if !slices.Contains(waiting, "task-1: waits for task-2 (file x.go in scope)") {
			t.Errorf("waiting = %v", waiting)
		}
	})
}

func TestReplanAddsProducerOfInFlightLeafSymbol(t *testing.T) {
	// Task 2 is in flight and consumes S; the replan added task 3, which
	// produces S and shares b.go with it.
	in := schedInput(
		sleaf("2", []string{"b.go"}, nil, []string{"S"}),
		sleaf("3", []string{"b.go", "c.go"}, []string{"S"}, nil),
	)
	put(&in, rec("task-2/implement", model.StatusDone, 5))
	order, _ := walkLines(in)
	if want := []string{"task-2/code-check"}; !slices.Equal(order, want) {
		t.Fatalf("in-flight leaf is frozen: ready = %v, want %v", order, want)
	}
	put(&in, rec("task-2/code-check", model.StatusPass, 6), rec("task-2/review", model.StatusPass, 7))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-2/commit"}) {
		t.Fatalf("ready = %v, want the commit", got)
	}
	setItem(&in, "2", state.ItemState{Committed: true})
	put(&in, rec("task-2/commit", model.StatusDone, 8))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
		t.Errorf("after the commit, ready = %v", got)
	}
}

func TestPromotedLeafWithUncommittedProducerGetsReplan(t *testing.T) {
	in := schedInput(
		sleaf("1", []string{"a.go"}, []string{"S"}, nil),
		sleaf("2", []string{"b.go"}, nil, []string{"S"}),
	)
	setItem(&in, "2", state.ItemState{Replan: "split it"})
	got := ids(Decide(in).Ready)
	if want := []string{"task-1/implement", "task-2/replan"}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}
}

func TestRunningParentFixHoldsScopeFiles(t *testing.T) {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1", "2"}, IntegrationTest: "go test ./..."}
	c1, c2 := leaf("1", "a.go"), leaf("2", "b.go")
	c1.Parent, c2.Parent = "0", "0"
	in.Plan = mkPlan(p, c1, c2, leaf("3", "b.go"), leaf("4", "d.go"))
	in.Run.Batches = nil
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	put(&in, rec("parent-0/check", model.StatusFail, 20), running("parent-0/fix-1", model.StepKindAgent))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-4/implement"}) {
		t.Errorf("ready = %v", got)
	}
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-3: waits for parent-0 (file b.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
}

func TestStartedLeafProceedsWhateverItsFilesOverlap(t *testing.T) {
	// A leaf with an implement record keeps going even while another
	// running leaf holds a shared file.
	in := schedInput(leaf("1", "x.go"), leaf("2", "x.go"))
	put(&in, rec("task-1/implement", model.StatusDone, 5), rec("task-2/implement", model.StatusDone, 5))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/code-check", "task-2/code-check"}) {
		t.Errorf("ready = %v", got)
	}
}

func TestArchivedWriterWorkStillHoldsFiles(t *testing.T) {
	in := schedInput(leaf("2", "x.go"), leaf("1", "x.go"))
	put(&in, rec("task-1/implement@r1", model.StatusDone, 5))
	setItem(&in, "1", state.ItemState{})
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/implement"}) {
		t.Errorf("ready = %v, want [task-1/implement]", got)
	}
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-2: waits for task-1 (file x.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
}

func TestPromotedSplitLeafKeepsHoldingUntilChildrenCommit(t *testing.T) {
	in := baseInput()
	c1, c2 := leaf("1.1", "x.go"), leaf("1.2", "y.go")
	c1.Parent, c2.Parent = "1", "1"
	in.Plan = mkPlan(&plan.Task{ID: "1", Children: []model.TaskID{"1.1", "1.2"}}, c1, c2, leaf("3", "y.go"), leaf("4", "z.go"))
	in.Run.Batches = nil
	put(&in, rec("task-1/implement@r1", model.StatusDone, 5))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1.1/implement", "task-1.2/implement", "task-4/implement"}) {
		t.Errorf("ready = %v", got)
	}
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-3: waits for task-1 (file y.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
	setItem(&in, "1.1", state.ItemState{Committed: true})
	setItem(&in, "1.2", state.ItemState{Committed: true})
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement", "task-4/implement"}) {
		t.Errorf("after the children commit, ready = %v", got)
	}
}

func TestQuestionPausedLeafKeepsHoldingFiles(t *testing.T) {
	in := schedInput(leaf("1", "x.go"), leaf("2", "x.go"))
	put(&in, rec("task-1/implement", model.StatusBlockedDesign, 5), humanRunning("human/consultant-1", "1"))
	_, waiting := walkLines(in)
	if !slices.Contains(waiting, "task-2: waits for task-1 (file x.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
}

func TestWriterWorkWithoutLiveImplementHolds(t *testing.T) {
	t.Run("BaseTree after chase stopped", func(t *testing.T) {
		in := schedInput(leaf("2", "x.go"), leaf("1", "x.go"))
		setItem(&in, "1", state.ItemState{BaseTree: "abc"})
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/implement"}) {
			t.Errorf("ready = %v", got)
		}
	})
	t.Run("a live fix record", func(t *testing.T) {
		in := schedInput(leaf("2", "x.go"), leaf("1", "x.go"))
		put(&in, running("task-1/fix-1", model.StepKindAgent))
		_, waiting := walkLines(in)
		if !slices.Contains(waiting, "task-2: waits for task-1 (file x.go in scope)") {
			t.Errorf("waiting = %v", waiting)
		}
	})
}

func TestTaskDroppedFromPlanHoldsNoFiles(t *testing.T) {
	// The replan dropped task 2, which had kept work on x.go; leaf 5 now
	// declares x.go and inherits that work.
	in := schedInput(leaf("5", "x.go"))
	r := rec("task-2/implement@r1", model.StatusDone, 5)
	r.Scope = []string{"x.go"}
	put(&in, r)
	d := Decide(in)
	if got := ids(d.Ready); !slices.Equal(got, []string{"task-5/implement"}) {
		t.Errorf("ready = %v, want [task-5/implement]; waiting = %v", got, d.Waiting)
	}
}

// splitProducerInput is a promoted leaf 1 split into 1.1 (x.go, committed)
// and 1.2 (y.go, consumes S), whose kept work holds y.go, plus a new leaf 5
// outside the subtree that declares y.go and produces S.
func splitProducerInput() Input {
	in := baseInput()
	c1, c2 := leaf("1.1", "x.go"), sleaf("1.2", []string{"y.go"}, nil, []string{"S"})
	c1.Parent, c2.Parent = "1", "1"
	in.Plan = mkPlan(&plan.Task{ID: "1", Children: []model.TaskID{"1.1", "1.2"}}, c1, c2,
		sleaf("5", []string{"y.go"}, []string{"S"}, nil))
	in.Run.Batches = nil
	put(&in, rec("task-1/implement@r1", model.StatusDone, 5))
	setItem(&in, "1.1", state.ItemState{Committed: true})
	return in
}

func TestSchedulingStallWithNothingRunningIsStuck(t *testing.T) {
	d := Decide(splitProducerInput())
	if got := ids(d.Ready); !slices.Equal(got, []string{"human/stuck"}) {
		t.Fatalf("ready = %v, want [human/stuck]; waiting = %v", got, d.Waiting)
	}
	r := d.Ready[0].Step.Reason
	for _, want := range []string{"task-5: waits for task-1 (file y.go in scope)", "task-1.2: waits for task-5 (consumes S)"} {
		if !strings.Contains(r, want) {
			t.Errorf("reason %q lacks %q", r, want)
		}
	}
	if d.Alert == nil || d.Alert.Step != "human/stuck" {
		t.Errorf("alert = %+v", d.Alert)
	}
}

func TestSchedulingWaitBehindPendingQuestionIsNotStuck(t *testing.T) {
	in := splitProducerInput()
	put(&in, humanRunning("human/context-1.2", "1.2"))
	d := Decide(in)
	if len(d.Ready) != 0 || len(d.Waiting) == 0 {
		t.Errorf("ready = %v, waiting = %v; want only waits", ids(d.Ready), d.Waiting)
	}
}

func TestSchedulingWaitBehindAliveJobIsNotStuck(t *testing.T) {
	in := splitProducerInput()
	in.Jobs = append(in.Jobs, jobs.Job{ID: "j1", Step: "gate/lint"})
	in.JobAlive = map[string]bool{"j1": true}
	d := Decide(in)
	if slices.Contains(ids(d.Ready), "human/stuck") {
		t.Errorf("ready = %v, want no human/stuck while a job is alive", ids(d.Ready))
	}
}

func TestOverlapChainStartsFirstAndThird(t *testing.T) {
	in := schedInput(leaf("1", "x.go"), leaf("2", "x.go", "y.go"), leaf("3", "y.go"))
	order, waiting := walkLines(in)
	if want := []string{"task-1/implement", "task-3/implement"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	if !slices.Contains(waiting, "task-2: waits for task-1 (file x.go in scope)") {
		t.Errorf("waiting = %v", waiting)
	}
}

func TestParentFixWaitsForRunningLeafSharingScope(t *testing.T) {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1", "2"}, IntegrationTest: "go test ./..."}
	c1, c2 := leaf("1", "a.go"), leaf("2", "b.go")
	c1.Parent, c2.Parent = "0", "0"
	in.Plan = mkPlan(p, c1, c2, leaf("3", "b.go"))
	in.Run.Batches = nil
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	put(&in, rec("parent-0/check", model.StatusFail, 20), running("task-3/implement", model.StepKindAgent))
	d := Decide(in)
	if got := ids(d.Ready); len(got) != 0 {
		t.Fatalf("ready = %v, want the fix held", got)
	}
	if !slices.Contains(d.Waiting, "parent-0: waits for task-3 (file b.go in scope)") {
		t.Errorf("waiting = %v", d.Waiting)
	}
	setItem(&in, "3", state.ItemState{Committed: true})
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"parent-0/fix-1"}) {
		t.Errorf("ready = %v", got)
	}
}

func TestArchivedParentFixDoesNotHold(t *testing.T) {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1"}, IntegrationTest: "go test ./..."}
	c1 := leaf("1", "a.go")
	c1.Parent = "0"
	in.Plan = mkPlan(p, c1, leaf("3", "a.go"))
	in.Run.Batches = nil
	setItem(&in, "1", state.ItemState{Committed: true})
	r := running("parent-0/fix-1@r1", model.StepKindAgent)
	put(&in, rec("parent-0/check", model.StatusPass, 20), r)
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
		t.Errorf("ready = %v", got)
	}
}

func TestQuickModeUnchanged(t *testing.T) {
	in := schedInput(leaf("1", "a.go"))
	in.Run.Mode = "quick"
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/implement"}) {
		t.Errorf("ready = %v", got)
	}
	put(&in, rec("task-1/implement", model.StatusDone, 5))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/code-check"}) {
		t.Errorf("ready = %v", got)
	}
}

// writerRunning stores a running implement record of task id with the
// implementer role.
func writerRunning(in *Input, id string) {
	r := running("task-"+id+"/implement", model.StepKindAgent)
	r.Role = model.RoleImplementer
	put(in, r)
}

// TestCodeCheckWaitsForWritersInScope: a leaf code check is not issued while
// a running writer of another task has a file in the check's package or test
// scope; it prints a wait line and is issued, once, on the first pass after
// the writer ends (R15).
func TestCodeCheckWaitsForWritersInScope(t *testing.T) {
	tests := []struct {
		name      string
		test      string   // task 1's test command
		files     []string // task 1's files
		writer    []string // task 2's files; task 2's implement runs
		wait      string   // the wait line; "" when the check is issued
		runningCC bool     // task 1's code check already runs
	}{
		{name: "writer file in the check's package", test: "go test ./a/", files: []string{"a/x.go"}, writer: []string{"a/y.go"},
			wait: "task-1: code-check waits for task-2/implement (file a/y.go in scope)"},
		{name: "writer file in the check's test scope", test: "go test ./a/ ./b/", files: []string{"a/x.go"}, writer: []string{"b/z.go"},
			wait: "task-1: code-check waits for task-2/implement (file b/z.go in scope)"},
		{name: "check scope is a parent directory of the writer's file", test: "go test ./a/...", files: []string{"a/x.go"}, writer: []string{"a/sub/y.go"},
			wait: "task-1: code-check waits for task-2/implement (file a/sub/y.go in scope)"},
		{name: "package directory covers a writer in a subdirectory", test: "make test", files: []string{"a/x.go"}, writer: []string{"a/sub/y.go"},
			wait: "task-1: code-check waits for task-2/implement (file a/sub/y.go in scope)"},
		{name: "first writer file in scope in sorted order", test: "go test ./a/", files: []string{"a/x.go"}, writer: []string{"c/w.go", "a/z.go", "a/y.go"},
			wait: "task-1: code-check waits for task-2/implement (file a/y.go in scope)"},
		{name: "writer outside the scope does not hold", test: "go test ./a/", files: []string{"a/x.go"}, writer: []string{"c/w.go"}},
		{name: "sibling directory with a shared prefix does not hold", test: "go test ./a/", files: []string{"a/x.go"}, writer: []string{"ab/w.go"}},
		{name: "running code check is shown as before", test: "go test ./a/", files: []string{"a/x.go"}, writer: []string{"a/y.go"}, runningCC: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t1 := leaf("1", tc.files...)
			t1.Test = tc.test
			in := schedInput(t1, leaf("2", tc.writer...))
			put(&in, rec("task-1/implement", model.StatusDone, 5))
			writerRunning(&in, "2")
			if tc.runningCC {
				put(&in, running("task-1/code-check", model.StepKindCommand))
			}
			order, waiting := walkLines(in)
			if n := countOf(order, "task-1/code-check"); (n == 1) != (tc.wait == "") || n > 1 {
				t.Errorf("ready = %v: task-1/code-check %d times (waiting %v)", order, n, waiting)
			}
			if tc.wait != "" && !slices.Contains(waiting, tc.wait) {
				t.Errorf("waiting = %v, want %q", waiting, tc.wait)
			}
			for _, w := range waiting {
				if tc.wait == "" && strings.Contains(w, "code-check waits") {
					t.Errorf("unexpected wait %q", w)
				}
			}
		})
	}
}

// TestHeldCodeCheckIssuedOnceWriterEnds: a code check held by a writer is
// issued once on the first pass after the writer ends, and a fix writer in
// scope holds it as an implementer does.
func TestHeldCodeCheckIssuedOnceWriterEnds(t *testing.T) {
	t1 := leaf("1", "a/x.go")
	t1.Test = "go test ./a/"
	in := schedInput(t1, leaf("2", "a/y.go"))
	put(&in, rec("task-1/implement", model.StatusDone, 5))
	writerRunning(&in, "2")
	if got := ids(Decide(in).Ready); slices.Contains(got, "task-1/code-check") {
		t.Fatalf("while task-2 writes, ready = %v", got)
	}
	put(&in, rec("task-2/implement", model.StatusDone, 6))
	in.Run.Steps["task-2/implement"].Role = model.RoleImplementer
	got := ids(Decide(in).Ready)
	if n := countOf(got, "task-1/code-check"); n != 1 {
		t.Fatalf("after task-2 ends, ready = %v: task-1/code-check %d times, want once", got, n)
	}
	// A running fix of task 2 holds the next check of task 1 the same way.
	fix := running("task-2/fix-1", model.StepKindAgent)
	fix.Role = model.RoleFixer
	put(&in, rec("task-1/code-check", model.StatusFail, 7), rec("task-1/fix-1", model.StatusDone, 8), fix)
	in.Run.Steps["task-1/fix-1"].Role = model.RoleFixer
	setItem(&in, "1", state.ItemState{Rounds: 1})
	_, waiting := walkLines(in)
	if want := "task-1: code-check waits for task-2/fix-1 (file a/y.go in scope)"; !slices.Contains(waiting, want) {
		t.Errorf("waiting = %v, want %q", waiting, want)
	}
}

// TestContextReissueYieldsWriterSlot: a writer re-issued after needs-context
// does not take the writer slot while another writer step is ready; with no
// other ready writer, or a free slot for both, it takes one at once (R15).
func TestContextReissueYieldsWriterSlot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    model.Status
		other     bool // task 2 is in the plan, unstarted
		max       int
		wantReady []string
		wantHeld  []string
	}{
		{name: "needs-context yields to a ready writer", status: model.StatusNeedsContext, other: true, max: 1,
			wantReady: []string{"task-2/implement"}, wantHeld: []string{"task-1/implement"}},
		{name: "blocked-context yields to a ready writer", status: model.StatusBlockedContext, other: true, max: 1,
			wantReady: []string{"task-2/implement"}, wantHeld: []string{"task-1/implement"}},
		{name: "alone it takes the slot at once", status: model.StatusNeedsContext, max: 1,
			wantReady: []string{"task-1/implement"}},
		{name: "a free slot for both admits both", status: model.StatusNeedsContext, other: true, max: 2,
			wantReady: []string{"task-1/implement", "task-2/implement"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tasks := []*plan.Task{leaf("1", "a/x.go")}
			if tc.other {
				tasks = append(tasks, leaf("2", "b/y.go"))
			}
			in := schedInput(tasks...)
			r := rec("task-1/implement", tc.status, 5)
			r.Role = model.RoleImplementer
			put(&in, r)
			d := Decide(in)
			HoldWriters(&d, in.Run, tc.max, in.Now)
			if got := ids(d.Ready); !slices.Equal(got, tc.wantReady) {
				t.Errorf("ready = %v, want %v", got, tc.wantReady)
			}
			var held []string
			for _, h := range d.Held {
				held = append(held, strings.SplitN(h, ":", 2)[0])
			}
			if !slices.Equal(held, tc.wantHeld) {
				t.Errorf("held = %v, want %v", d.Held, tc.wantHeld)
			}
		})
	}
}
