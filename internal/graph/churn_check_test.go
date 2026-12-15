package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// writerOn adds leaf 3 over files to the parent input, implementing, with
// a writer record of role on step sid: running when live, else done at 10.
func writerOn(in *Input, sid string, role model.Role, live bool, files ...string) *state.StepRecord {
	in.Plan.Tasks["3"] = leaf("3", files...)
	in.Plan.Order = append(in.Plan.Order, "3")
	setItem(in, "3", state.ItemState{Phase: string(PhaseImplementing)})
	r := rec(sid, model.StatusDone, 10)
	if live {
		r = running(sid, model.StepKindAgent)
	}
	r.Role = role
	put(in, r)
	return r
}

// parentOffRoot moves the parent input's leaves into directory p and its
// integration test to ./p/..., so the parent's scope (checkScope) is p alone:
// a root file is in the scope of the whole tree, and a writer in q is out of
// scope.
func parentOffRoot(in *Input) {
	in.Plan.Tasks["0"].IntegrationTest = "go test ./p/..."
	in.Plan.Tasks["1"].Files = []string{"p/a.go"}
	in.Plan.Tasks["2"].Files = []string{"p/b.go"}
}

// TestParentCheckWaitsForWriters: a parent check is not issued while a
// running writer has a file in the parent's scope; it prints a wait line
// naming the writer step and the file in scope, and the check is issued on the
// first pass after the writer ends (R1).
func TestParentCheckWaitsForWriters(t *testing.T) {
	const held = "parent-0: check waits for task-3/implement (file a.go in scope)"
	tests := []struct {
		name      string
		phase     string
		mutate    func(*Input)
		wantCheck bool
		wait      string // a line c.waiting must hold; "" for none of the parent
	}{
		{name: "running implementer on a parent file holds the check", phase: ParentChecking, mutate: func(in *Input) {
			writerOn(in, "task-3/implement", model.RoleImplementer, true, "a.go")
		}, wait: held},
		{name: "running fixer's scope beats its task files", phase: ParentChecking, mutate: func(in *Input) {
			r := writerOn(in, "task-3/fix-1", model.RoleFixer, true, "c.go")
			r.Scope = []string{glob.LiteralPathspec("b.go")}
		}, wait: "parent-0: check waits for task-3/fix-1 (file b.go in scope)"},
		{name: "writer scope stored lit-ed, as the engine records it, holds the check", phase: ParentChecking, mutate: func(in *Input) {
			r := writerOn(in, "task-3/implement", model.RoleImplementer, true, "c.go")
			r.Scope = []string{glob.LiteralPathspec("a.go")}
		}, wait: held},
		{name: "lit-ed scope without the parent's file does not hold", phase: ParentChecking, mutate: func(in *Input) {
			parentOffRoot(in)
			r := writerOn(in, "task-3/implement", model.RoleImplementer, true, "p/a.go")
			r.Scope = []string{glob.LiteralPathspec("q/c.go")}
		}, wantCheck: true},
		{name: "running check holds no wait and is shown as before", phase: ParentChecking, mutate: func(in *Input) {
			writerOn(in, "task-3/implement", model.RoleImplementer, true, "a.go")
			put(in, running("parent-0/check", model.StepKindCommand))
		}, wantCheck: true},
		{name: "writer ended issues the check", phase: ParentChecking, mutate: func(in *Input) {
			writerOn(in, "task-3/implement", model.RoleImplementer, false, "a.go")
		}, wantCheck: true},
		{name: "running writer with no file in scope does not hold", phase: ParentChecking, mutate: func(in *Input) {
			parentOffRoot(in)
			writerOn(in, "task-3/implement", model.RoleImplementer, true, "q/c.go")
		}, wantCheck: true},
		{name: "running non-writer agent does not hold", phase: ParentChecking, mutate: func(in *Input) {
			r := writerOn(in, "task-3/implement", model.RoleImplementer, false, "a.go")
			rv := running("task-3/review", model.StepKindAgent)
			rv.Role, rv.Scope = model.RoleTaskReviewer, []string{"a.go"}
			put(in, r, rv)
		}, wantCheck: true},
		{name: "stale passed check while a writer runs waits, not re-checks", phase: ParentCommitted, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
			in.Stale["parent-0/check"] = true
			writerOn(in, "task-3/implement", model.RoleImplementer, true, "a.go")
		}, wait: held},
		{name: "stale passed check re-checks once the writer ends", phase: ParentChecking, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
			in.Stale["parent-0/check"] = true
			writerOn(in, "task-3/implement", model.RoleImplementer, false, "a.go")
		}, wantCheck: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := parentInput()
			tc.mutate(&in)
			setItem(&in, "0", state.ItemState{Phase: tc.phase})
			c := writerCtx(in, stateMainExecuting)
			c.schedule()
			got := rawIDs(c.ready)
			if n := countOf(got, "parent-0/check"); (n == 1) != tc.wantCheck || n > 1 {
				t.Errorf("ready = %v: parent-0/check %d times, want check %v (waiting %v)", got, n, tc.wantCheck, c.waiting)
			}
			if tc.wait != "" && !slices.Contains(c.waiting, tc.wait) {
				t.Errorf("waiting = %v, want %q", c.waiting, tc.wait)
			}
			for _, w := range c.waiting {
				if tc.wait == "" && strings.HasPrefix(w, "parent-0:") {
					t.Errorf("unexpected parent wait %q", w)
				}
			}
			if p := in.Run.Items["0"].Phase; p != ParentChecking {
				t.Errorf("phase = %q, want checking", p)
			}
		})
	}
}

func countOf(s []string, v string) int {
	n := 0
	for _, x := range s {
		if x == v {
			n++
		}
	}
	return n
}
