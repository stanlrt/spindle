package graph

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// checkedLeaf puts task-1/implement done at 5 and task-1/code-check pass at
// 6, with the item at it.
func checkedLeaf(in *Input, it state.ItemState) {
	setItem(in, "1", it)
	put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6))
}

// TestCheckActivityPhases puts leaf 1 in each check phase with the records
// of the TestDecideLeaf and TestDecideFixRound cases and checks the Ready
// and Waiting of the old Decide on the same records (copied as literals),
// and the phase the leaf ends in.
func TestCheckActivityPhases(t *testing.T) {
	type want struct {
		kind     model.StepKind
		run      string
		role     model.Role
		auto     string
		inputs   []string
		statuses []model.Status
	}
	review := []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	tests := []struct {
		name    string
		phase   ItemPhase
		mutate  func(*Input)
		ready   []string
		waiting []string
		after   ItemPhase
		step    *want
	}{
		// checking
		{name: "implement done runs code check", phase: PhaseChecking, mutate: func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5))
		}, ready: []string{"task-1/code-check"}, after: PhaseChecking,
			step: &want{kind: model.StepKindCommand, run: "spindle run --step task-1/code-check -- sh -c 'go test ./1/'"}},
		{name: "test command is quote-escaped", phase: PhaseChecking, mutate: func(in *Input) {
			in.Plan.Tasks["1"].Test = "echo 'hi'"
			put(in, rec("task-1/implement", model.StatusDoneWithConcerns, 5))
		}, ready: []string{"task-1/code-check"}, after: PhaseChecking,
			step: &want{kind: model.StepKindCommand, run: `spindle run --step task-1/code-check -- sh -c 'echo '\''hi'\'''`}},
		{name: "writer after the failed review supersedes it", phase: PhaseChecking, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{Rounds: 1})
			put(in, rec("task-1/review", model.StatusFail, 7), rec("task-1/fix-1", model.StatusDone, 9))
		}, ready: []string{"task-1/code-check"}, after: PhaseChecking},
		{name: "running code check job waits", phase: PhaseChecking, mutate: func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5))
			in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
			in.JobAlive["j1"] = true
		}, waiting: []string{"task-1/code-check: job j1 running"}, after: PhaseChecking},

		// reviewing
		{name: "code check pass runs review", phase: PhaseReviewing, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
		}, ready: []string{"task-1/review"}, after: PhaseReviewing,
			step: &want{kind: model.StepKindAgent, role: model.RoleTaskReviewer, statuses: review}},
		{name: "review running waits", phase: PhaseReviewing, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, running("task-1/review", model.StepKindAgent))
		}, waiting: []string{"task-1/review: running"}, after: PhaseReviewing},
		{name: "stale code check while reviewing re-runs it", phase: PhaseReviewing, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			in.Stale["task-1/code-check"] = true
		}, ready: []string{"task-1/code-check"}, after: PhaseChecking},
		{name: "review fail makes a fix with the report", phase: PhaseReviewing, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{Rounds: 1, FailedAtTier: 1})
			rv := rec("task-1/review", model.StatusFail, 7)
			rv.Report = "/reports/task-1__review.md"
			put(in, rv)
		}, ready: []string{"task-1/fix-1"}, after: PhaseReviewing,
			step: &want{kind: model.StepKindAgent, role: model.RoleFixer, inputs: []string{"/reports/task-1__review.md"}, statuses: writerStatuses}},
		{name: "code check fail makes a fix with the log", phase: PhaseChecking, mutate: func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			cc := rec("task-1/code-check", model.StatusFail, 6)
			cc.JobID = "j1"
			put(in, rec("task-1/implement", model.StatusDone, 5), cc)
			in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
		}, ready: []string{"task-1/fix-1"}, after: PhaseChecking,
			step: &want{kind: model.StepKindAgent, role: model.RoleFixer, inputs: []string{"/jobs/j1.log"}, statuses: writerStatuses}},
		{name: "round 3 fix round", phase: PhaseReviewing, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 3, FailedAtTier: 1})
		}, ready: []string{"task-1/fix-3"}, after: PhaseReviewing},
		{name: "round cap goes to consultant", phase: PhaseReviewing, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 6})
		}, ready: []string{"task-1/consultant"}, after: PhaseReviewing},
		{name: "fixer ladder spent goes to consultant", phase: PhaseReviewing, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Tier: 3, Rounds: 2})
		}, ready: []string{"task-1/consultant"}, after: PhaseReviewing},
		{name: "cap hit again after guidance asks the human", phase: PhaseReviewing, mutate: guidedCapSpent,
			ready: []string{"human/consultant-1"}, after: PhaseReviewing},

		// committing
		{name: "review pass commits", phase: PhaseCommitting, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, rec("task-1/review", model.StatusPass, 7))
		}, ready: []string{"task-1/commit"}, after: PhaseCommitting,
			step: &want{kind: model.StepKindAuto, auto: "commit"}},
		{name: "review pass-minor commits", phase: PhaseCommitting, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, rec("task-1/review", model.StatusPassMinor, 7))
		}, ready: []string{"task-1/commit"}, after: PhaseCommitting},
		{name: "stale review re-reviews", phase: PhaseCommitting, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, rec("task-1/review", model.StatusPass, 7))
			in.Stale["task-1/review"] = true
		}, ready: []string{"task-1/review"}, after: PhaseReviewing},
		{name: "stale code check re-runs", phase: PhaseCommitting, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, rec("task-1/review", model.StatusPass, 7))
			in.Stale["task-1/code-check"] = true
		}, ready: []string{"task-1/code-check"}, after: PhaseChecking},

		// a kept replan (G56): pending, dispatched, then the checks
		{name: "kept replan with a done writer runs the checks", phase: PhasePending, mutate: func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/replan", model.StatusReplanned, 6))
		}, ready: []string{"task-1/code-check"}, after: PhaseImplementing},
		{name: "kept replan with a passed check runs the review", phase: PhasePending, mutate: func(in *Input) {
			checkedLeaf(in, state.ItemState{})
			put(in, rec("task-1/replan", model.StatusReplanned, 7))
		}, ready: []string{"task-1/review"}, after: PhaseImplementing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			if in.Run.Items["1"] == nil {
				setItem(&in, "1", state.ItemState{})
			}
			in.Run.Items["1"].Phase = string(tc.phase)
			c := writerCtx(in, stateMainExecuting)
			c.schedule()
			if got := rawIDs(c.ready); !slices.Equal(got, tc.ready) {
				t.Fatalf("ready = %v, want %v (waiting %v)", got, tc.ready, c.waiting)
			}
			if !slices.Equal(c.waiting, tc.waiting) {
				t.Errorf("waiting = %v, want %v", c.waiting, tc.waiting)
			}
			if got := storedPhase(in, "1"); got != tc.after {
				t.Errorf("phase = %q, want %q", got, tc.after)
			}
			if tc.step == nil {
				return
			}
			a, w := c.ready[0], tc.step
			s := a.Step
			if s.Kind != w.kind || s.Run != w.run || s.Role != w.role || a.Auto != w.auto || s.Task != "1" ||
				!slices.Equal(s.Statuses, w.statuses) && w.statuses != nil || !slices.Equal(a.Inputs, w.inputs) {
				t.Errorf("action = %+v, want %+v", a, *w)
			}
		})
	}
}

// TestCheckActivityStaleReviewAtCommit follows the engine's
// TestStaleReviewAtCommitIsReemitted: a pass-minor review whose stamp does
// not cover a file changed after it, with the code check stale too. At
// commit the code check runs again first; once it passed, the review runs
// again, and no commit is emitted on the stale review.
func TestCheckActivityStaleReviewAtCommit(t *testing.T) {
	in := baseInput()
	checkedLeaf(&in, state.ItemState{Phase: string(PhaseCommitting)})
	put(&in, rec("task-1/review", model.StatusPassMinor, 7))
	in.Stale["task-1/code-check"], in.Stale["task-1/review"] = true, true

	c := writerCtx(in, stateMainExecuting)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/code-check"}; !slices.Equal(got, want) {
		t.Fatalf("pass 1: ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseChecking {
		t.Fatalf("pass 1: phase = %q, want checking", got)
	}

	// The code check runs again and passes; Apply moves the leaf to
	// reviewing. The review is still stale.
	put(&in, rec("task-1/code-check", model.StatusPass, 9))
	delete(in.Stale, "task-1/code-check")
	in.Run.Items["1"].Phase = string(PhaseReviewing)
	c = writerCtx(in, stateMainExecuting)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/review"}; !slices.Equal(got, want) {
		t.Fatalf("pass 2: ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseReviewing {
		t.Errorf("pass 2: phase = %q, want reviewing", got)
	}
}

// TestCheckActivityScopedGate: the code check runs the leaf's test, then the
// scoped commands of the gates of its files' classes (F52).
func TestCheckActivityScopedGate(t *testing.T) {
	in := baseInput()
	in.Plan = mkPlan(leaf("1", "pkg/a.go"))
	in.Cfg.Classes = map[string][]string{"go": {"**/*.go"}}
	in.Cfg.Gates = map[string][]config.Gate{
		"always": {{Name: "lint", Cmd: "make lint", Scoped: "lint {dirs}"}},
		"go":     {{Name: "vet", Cmd: "go vet ./...", Scoped: "go vet {dirs}"}},
	}
	setItem(&in, "1", state.ItemState{Phase: string(PhaseChecking)})
	put(&in, rec("task-1/implement", model.StatusDone, 5))
	c := writerCtx(in, stateMainExecuting)
	c.schedule()
	if got := rawIDs(c.ready); !slices.Equal(got, []string{"task-1/code-check"}) {
		t.Fatalf("ready = %v (waiting %v)", got, c.waiting)
	}
	want := "spindle run --step task-1/code-check -- sh -c 'go test ./1/ && lint ./pkg && go vet ./pkg'"
	if got := c.ready[0].Step.Run; got != want {
		t.Errorf("run = %s, want %s", got, want)
	}
}

// fixes puts parent-0/fix-1 .. fix-n done at 20+i.
func fixes(in *Input, n int) {
	for i := 1; i <= n; i++ {
		put(in, rec(ParentStep("0", "fix-"+string(rune('0'+i))), model.StatusDone, 20+i))
	}
}

// TestParentActivity puts parent 0 in each phase, as Apply leaves it, with
// the records of the TestDecideParent cases, and checks the Ready and
// Waiting of the old Decide on the same records (copied as literals; the
// final stage's steps belong to the main region, not to the parent, and
// Decision hides wait lines while a step is ready), and the phase the parent
// ends in. apply, when set, is a record ApplyParent
// sees before the pass, as the step-done of the pass does.
func TestParentActivity(t *testing.T) {
	tests := []struct {
		name    string
		phase   string // stored phase; "" leaves no item
		rounds  int
		mutate  func(*Input)
		apply   *state.StepRecord
		ready   []string
		waiting []string
		after   string
		check   func(*testing.T, *runCtx)
	}{
		{name: "children done runs the integration check", mutate: func(*Input) {},
			ready: []string{"parent-0/check"}, after: ParentChecking, check: func(t *testing.T, c *runCtx) {
				if s := c.ready[0].Step; s.Kind != model.StepKindCommand || s.Run != "spindle run --step parent-0/check -- sh -c 'go test ./...'" {
					t.Errorf("step = %+v", s)
				}
			}},
		{name: "no integration test commits at once", mutate: func(in *Input) { in.Plan.Tasks["0"].IntegrationTest = "" },
			after: ParentCommitted},
		{name: "a child still open blocks the check", mutate: func(in *Input) { setItem(in, "2", state.ItemState{}) },
			ready: []string{"task-2/implement"}, after: ""},
		{name: "check fail makes a parent fix over the children files", phase: ParentFixing, rounds: 1, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20))
		}, ready: []string{"parent-0/fix-1"}, after: ParentFixing, check: func(t *testing.T, c *runCtx) {
			if a := c.ready[0]; a.Step.Role != model.RoleFixer || !slices.Equal(a.Scope, []string{"a.go", "b.go"}) {
				t.Errorf("action = %+v", a)
			}
		}},
		{name: "fix done re-checks", phase: ParentChecking, rounds: 1, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20))
			fixes(in, 1)
		}, ready: []string{"parent-0/check"}, after: ParentChecking},
		{name: "re-check pass after a fix commits", phase: ParentCommitting, rounds: 1, mutate: func(in *Input) {
			fixes(in, 1)
			put(in, rec("parent-0/check", model.StatusPass, 24))
		}, ready: []string{"parent-0/commit"}, after: ParentCommitting, check: func(t *testing.T, c *runCtx) {
			if c.ready[0].Auto != "commit" {
				t.Error("not auto commit")
			}
		}},
		{name: "parent commit done reaches the final stage", phase: ParentCommitted, rounds: 1, mutate: func(in *Input) {
			fixes(in, 1)
			put(in, rec("parent-0/check", model.StatusPass, 24), rec("parent-0/commit", model.StatusDone, 25))
		}, after: ParentCommitted},
		{name: "first-time pass needs no commit", phase: ParentCommitted, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
		}, after: ParentCommitted},
		{name: "stale parent check re-runs", phase: ParentCommitted, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
			in.Stale["parent-0/check"] = true
		}, ready: []string{"parent-0/check"}, after: ParentChecking},
		{name: "stale parent check after the final stage started stays committed", phase: ParentCommitted, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20), running("final/review", model.StepKindAgent))
			in.Stale["parent-0/check"] = true
		}, waiting: []string{}, after: ParentCommitted},
		{name: "too many parent fixes ask the human", phase: ParentNeedsHuman, rounds: 5, mutate: func(in *Input) {
			fixes(in, 5)
			put(in, rec("parent-0/check", model.StatusFail, 30))
		}, ready: []string{"human/parent-0"}, after: ParentNeedsHuman, check: func(t *testing.T, c *runCtx) {
			if r := c.ready[0].Step.Reason; r != "parent 0 check still fails after 5 fixes" {
				t.Errorf("reason = %q", r)
			}
		}},
		{name: "human accepts the failing check", phase: ParentNeedsHuman, rounds: 5, mutate: func(in *Input) {
			fixes(in, 5)
			put(in, rec("parent-0/check", model.StatusFail, 30))
		}, apply: func() *state.StepRecord {
			h := rec("human/parent-0", model.StatusAnswered, 31)
			h.Accept = true
			return h
		}(), after: ParentCommitted},
		{name: "human retry runs one more fix", phase: ParentNeedsHuman, rounds: 5, mutate: func(in *Input) {
			fixes(in, 5)
			put(in, rec("parent-0/check", model.StatusFail, 30))
		}, apply: rec("human/parent-0", model.StatusAnswered, 31), ready: []string{"parent-0/fix-6"}, after: ParentFixing},
		{name: "parent fix waits on a file a running leaf holds", phase: ParentFixing, rounds: 1, mutate: func(in *Input) {
			in.Plan.Tasks["3"] = leaf("3", "a.go")
			in.Plan.Order = append(in.Plan.Order, "3")
			setItem(in, "3", state.ItemState{Phase: string(PhaseImplementing)})
			put(in, rec("parent-0/check", model.StatusFail, 20), running("task-3/implement", model.StepKindAgent))
		}, waiting: []string{"task-3/implement: running", "parent-0: waits for task-3 (file a.go in scope)"}, after: ParentFixing},
		{name: "re-check pass after a done parent commit needs no new commit", phase: ParentChecking, rounds: 1, mutate: func(in *Input) {
			fixes(in, 1)
			put(in, rec("parent-0/commit", model.StatusDone, 25))
		}, apply: rec("parent-0/check", model.StatusPass, 30), after: ParentCommitted},
		{name: "stale check while fixing re-runs the check first", phase: ParentFixing, rounds: 1, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20))
			in.Stale["parent-0/check"] = true
		}, ready: []string{"parent-0/check"}, after: ParentChecking},
		{name: "stale check while committing re-runs the check first", phase: ParentCommitting, rounds: 1, mutate: func(in *Input) {
			fixes(in, 1)
			put(in, rec("parent-0/check", model.StatusPass, 24))
			in.Stale["parent-0/check"] = true
		}, ready: []string{"parent-0/check"}, after: ParentChecking},
		{name: "stale check while a parent fix runs waits for the fix", phase: ParentFixing, rounds: 1, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20), running("parent-0/fix-1", model.StepKindAgent))
			in.Stale["parent-0/check"] = true
		}, waiting: []string{"parent-0/fix-1: running"}, after: ParentFixing},
		{name: "checking with a current pass moves on", phase: ParentChecking, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
		}, after: ParentCommitted},
		{name: "checking with a current fail makes a fix", phase: ParentChecking, mutate: func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20))
		}, ready: []string{"parent-0/fix-1"}, after: ParentFixing, check: func(t *testing.T, c *runCtx) {
			if r := c.in.Run.Items["0"].Rounds; r != 1 {
				t.Errorf("rounds = %d, want 1", r)
			}
		}},
		{name: "running parent fix waits while a sibling commits", phase: ParentFixing, rounds: 1, mutate: func(in *Input) {
			in.Plan.Tasks["3"] = leaf("3", "c.go")
			in.Plan.Order = append(in.Plan.Order, "3")
			checkedLeafAt(in, "3", PhaseCommitting)
			put(in, rec("parent-0/check", model.StatusFail, 20), running("parent-0/fix-1", model.StepKindAgent))
		}, ready: []string{"task-3/commit"}, waiting: []string{"parent-0/fix-1: running"}, after: ParentFixing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := parentInput()
			tc.mutate(&in)
			if tc.phase != "" {
				setItem(&in, "0", state.ItemState{Phase: tc.phase, Rounds: tc.rounds})
			}
			if tc.apply != nil {
				put(&in, tc.apply)
				ApplyParent(in.Run, tc.apply, in.Cfg)
			}
			c := writerCtx(in, stateMainExecuting)
			c.schedule()
			if got := rawIDs(c.ready); !slices.Equal(got, tc.ready) {
				t.Fatalf("ready = %v, want %v (waiting %v)", got, tc.ready, c.waiting)
			}
			if !slices.Equal(c.waiting, tc.waiting) && (len(c.waiting) > 0 || len(tc.waiting) > 0) {
				t.Errorf("waiting = %v, want %v", c.waiting, tc.waiting)
			}
			got := ""
			if it := in.Run.Items["0"]; it != nil {
				got = it.Phase
			}
			if got != tc.after {
				t.Errorf("phase = %q, want %q", got, tc.after)
			}
			if tc.check != nil {
				tc.check(t, c)
			}
		})
	}
}

// checkedLeafAt puts leaf id with a passed code check and review in phase.
func checkedLeafAt(in *Input, id string, phase ItemPhase) {
	setItem(in, id, state.ItemState{Phase: string(phase)})
	put(in, rec("task-"+id+"/implement", model.StatusDone, 5), rec("task-"+id+"/code-check", model.StatusPass, 6),
		rec("task-"+id+"/review", model.StatusPass, 7))
}

// TestParentActivityChildrenPending: a leaf added to the subtree (a replan
// or an edit) sends a checking parent back to waiting and archives its
// running check; the leaf's own activity runs.
func TestParentActivityChildrenPending(t *testing.T) {
	in := parentInput()
	setItem(&in, "2", state.ItemState{})
	setItem(&in, "0", state.ItemState{Phase: ParentChecking})
	chk := running("parent-0/check", model.StepKindCommand)
	put(&in, chk)
	c := writerCtx(in, stateMainExecuting)
	c.schedule()
	if got := in.Run.Items["0"].Phase; got != ParentWaiting {
		t.Errorf("phase = %q, want waiting", got)
	}
	if got, want := rawIDs(c.ready), []string{"task-2/implement"}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	want := []RunEffect{{Kind: RunEffectArchiveStep, Step: "parent-0/check"}}
	if !slices.EqualFunc(c.effects, want, func(a, b RunEffect) bool { return a.Kind == b.Kind && a.Step == b.Step && a.Remove == b.Remove }) {
		t.Errorf("effects = %+v, want %+v", c.effects, want)
	}

	// A second pass in waiting fires nothing more and archives nothing.
	c = writerCtx(in, stateMainExecuting)
	c.schedule()
	if len(c.effects) != 0 {
		t.Errorf("pass 2: effects = %+v, want none", c.effects)
	}
}

// TestParentActivityNested: a child parent's phase moves before its
// parent's activity reads it, so both reach their checks in one pass.
func TestParentActivityNested(t *testing.T) {
	in := baseInput()
	top := &plan.Task{ID: "0", Children: []model.TaskID{"5", "3"}, IntegrationTest: "go test ./..."}
	mid := &plan.Task{ID: "5", Parent: "0", Children: []model.TaskID{"1"}}
	c1, c3 := leaf("1", "a.go"), leaf("3", "c.go")
	c1.Parent, c3.Parent = "5", "0"
	in.Plan = mkPlan(top, mid, c1, c3)
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "3", state.ItemState{Committed: true})
	c := writerCtx(in, stateMainExecuting)
	c.schedule()
	if got := in.Run.Items["5"].Phase; got != ParentCommitted {
		t.Errorf("phase of 5 = %q, want committed", got)
	}
	if got, want := rawIDs(c.ready), []string{"parent-0/check"}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
}

// TestCheckActivityReviewLost: a review that a chase stopped and archived
// fires step-lost, a self-transition of reviewing with no action, and the
// activity emits the review again from the records.
func TestCheckActivityReviewLost(t *testing.T) {
	in := baseInput()
	checkedLeaf(&in, state.ItemState{Phase: string(PhaseReviewing)})
	old := running("task-1/review", model.StepKindAgent)
	old.ID, old.State, old.Ended = "task-1/review@r1", state.StepStale, at(8)
	put(&in, old, rec(ChaseStep("task-1/review"), model.StatusStopped, 8))
	c := writerCtx(in, stateMainExecuting)
	if !c.checkLost("1") {
		t.Fatal("checkLost = false, want true")
	}
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/review"}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseReviewing {
		t.Errorf("phase = %q, want reviewing", got)
	}
	if len(c.effects) != 0 {
		t.Errorf("effects = %+v, want none", c.effects)
	}
}

// TestParentStaleRecheck: Rounds counts the fix records (the nfix count), so a
// stale exit from fixing before the fix started spends no round. Pass 1: the
// stale check re-runs. Then the re-check finishes with the result in the
// case, ApplyParent sees it, and pass 2 decides.
func TestParentStaleRecheck(t *testing.T) {
	tests := []struct {
		name    string
		phase   string
		rounds  int
		cap     int
		fixes   int
		prior   *state.StepRecord // the stale check
		human   *state.StepRecord // an answered human record before the pass
		result  *state.StepRecord // the re-check
		ready   []string
		after   string
		rounds2 int
	}{
		{name: "A: re-check fail keeps the cap", phase: ParentFixing, rounds: 1, cap: 1,
			prior: rec("parent-0/check", model.StatusFail, 20), result: rec("parent-0/check", model.StatusFail, 40),
			ready: []string{"parent-0/fix-1"}, after: ParentFixing, rounds2: 1},
		{name: "B: re-check pass with no fix started needs no commit", phase: ParentFixing, rounds: 1, cap: 1,
			prior: rec("parent-0/check", model.StatusFail, 20), result: rec("parent-0/check", model.StatusPass, 40),
			after: ParentCommitted, rounds2: 1},
		{name: "C: retry answer before fix-3 survives a re-check fail", phase: ParentFixing, rounds: 3, cap: 2, fixes: 2,
			prior: rec("parent-0/check", model.StatusFail, 30), human: answered("human/parent-0", false, 31),
			result: rec("parent-0/check", model.StatusFail, 40), ready: []string{"parent-0/fix-3"}, after: ParentFixing, rounds2: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := parentInput()
			in.Cfg.Thresholds.MaxFixRounds = tc.cap
			fixes(&in, tc.fixes)
			put(&in, tc.prior)
			if tc.human != nil {
				put(&in, tc.human)
			}
			in.Stale["parent-0/check"] = true
			setItem(&in, "0", state.ItemState{Phase: tc.phase, Rounds: tc.rounds})
			c := writerCtx(in, stateMainExecuting)
			c.schedule()
			if got := rawIDs(c.ready); !slices.Equal(got, []string{"parent-0/check"}) || in.Run.Items["0"].Phase != ParentChecking {
				t.Fatalf("pass 1: ready %v phase %q", got, in.Run.Items["0"].Phase)
			}
			delete(in.Stale, "parent-0/check")
			put(&in, tc.result)
			ApplyParent(in.Run, tc.result, in.Cfg)
			c = writerCtx(in, stateMainExecuting)
			c.schedule()
			if got := rawIDs(c.ready); !slices.Equal(got, tc.ready) {
				t.Errorf("pass 2: ready = %v, want %v (waiting %v)", got, tc.ready, c.waiting)
			}
			if it := in.Run.Items["0"]; it.Phase != tc.after || it.Rounds != tc.rounds2 {
				t.Errorf("pass 2: phase %q rounds %d, want %q %d", it.Phase, it.Rounds, tc.after, tc.rounds2)
			}
		})
	}
}
