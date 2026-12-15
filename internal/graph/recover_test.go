package graph

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

const stallsDir = "../engine/testdata/stalls"

// stallInput builds the graph input of a recorded stall: its state.json and
// plan.md, the test config, and no engine facts.
func stallInput(t *testing.T, name string) Input {
	t.Helper()
	dir := filepath.Join(stallsDir, name)
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var run state.RunState
	if err := json.Unmarshal(b, &run); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(dir, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse("plan.md", src)
	if err != nil {
		t.Fatal(err)
	}
	return Input{Run: &run, Plan: p, Cfg: testCfg(), Now: at(120),
		Stale: map[string]bool{}, JobAlive: map[string]bool{},
		JobState: map[string]string{}, InfraExits: map[string]int{}}
}

type scen struct {
	name string
	in   func() Input
}

func itemScens() []scen {
	impl := func(in *Input) { put(in, rec("task-1/implement", model.StatusDone, 10)) }
	return []scen{
		{"no records", func() Input { return baseInput() }},
		{"implement running", func() Input {
			in := baseInput()
			put(&in, running("task-1/implement", model.StepKindAgent))
			return in
		}},
		{"implement done", func() Input { in := baseInput(); impl(&in); return in }},
		{"check fail, round left", func() Input {
			in := baseInput()
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusFail, 11))
			setItem(&in, "1", state.ItemState{Rounds: 1})
			return in
		}},
		{"check fail, rounds spent", func() Input {
			in := baseInput()
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusFail, 11))
			setItem(&in, "1", state.ItemState{Rounds: 6})
			return in
		}},
		{"review fail, ladder spent", func() Input {
			in := baseInput()
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusPass, 11), rec("task-1/review", model.StatusFail, 12))
			setItem(&in, "1", state.ItemState{Tier: 9, Rounds: 1})
			return in
		}},
		{"blocked reasoning, rung left", func() Input {
			in := baseInput()
			put(&in, rec("task-1/implement", model.StatusBlockedReasoning, 10))
			setItem(&in, "1", state.ItemState{Tier: 1})
			return in
		}},
		{"blocked reasoning, no rung", func() Input {
			in := baseInput()
			put(&in, rec("task-1/implement", model.StatusBlockedReasoning, 10))
			setItem(&in, "1", state.ItemState{Tier: 9})
			return in
		}},
		{"fix blocked, no rung", func() Input {
			in := baseInput()
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusFail, 11), rec("task-1/fix-1", model.StatusBlockedReasoning, 12))
			setItem(&in, "1", state.ItemState{Tier: 9, Rounds: 1})
			return in
		}},
		{"cap again after guidance", func() Input {
			in := baseInput()
			put(&in, rec("task-1/consultant", model.StatusGuidance, 9))
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusFail, 11))
			setItem(&in, "1", state.ItemState{Rounds: 6})
			return in
		}},
		{"stored phase overwritten", func() Input {
			in := baseInput()
			impl(&in)
			put(&in, rec("task-1/code-check", model.StatusPass, 11), rec("task-1/review", model.StatusPass, 12))
			setItem(&in, "1", state.ItemState{Phase: string(PhasePending)})
			return in
		}},
		{"committed", func() Input {
			in := baseInput()
			setItem(&in, "1", state.ItemState{Committed: true})
			return in
		}},
	}
}

func parentScens() []scen {
	return []scen{
		{"children pending", func() Input {
			in := parentInput()
			setItem(&in, "2", state.ItemState{})
			return in
		}},
		{"no check", func() Input { return parentInput() }},
		{"check fail", func() Input {
			in := parentInput()
			put(&in, rec("parent-0/check", model.StatusFail, 20))
			return in
		}},
		{"fix running", func() Input {
			in := parentInput()
			put(&in, rec("parent-0/check", model.StatusFail, 20), running("parent-0/fix-1", model.StepKindAgent))
			return in
		}},
		{"pass after fix", func() Input {
			in := parentInput()
			put(&in, rec("parent-0/check", model.StatusFail, 20), rec("parent-0/fix-1", model.StatusDone, 21),
				rec("parent-0/check", model.StatusPass, 22))
			return in
		}},
		{"stored waiting recomputed", func() Input {
			in := parentInput()
			put(&in, rec("parent-0/check", model.StatusPass, 20))
			setItem(&in, "0", state.ItemState{Phase: ParentWaiting})
			return in
		}},
		{"cap spent", func() Input {
			in := parentInput()
			fiveFixesAndFail(&in)
			return in
		}},
	}
}

func planScens() []scen {
	front := func(recs ...*state.StepRecord) Input {
		in := baseInput()
		in.Run.Steps = map[string]*state.StepRecord{}
		in.Run.PlanReviews = 0
		put(&in, recs...)
		return in
	}
	replan := func() *state.StepRecord {
		r := running("task-1/replan", model.StepKindAgent)
		r.Role = model.RoleController
		return r
	}
	return []scen{
		{"size checked, no review", func() Input { return front(rec("size-check", model.StatusDone, 0)) }},
		{"review running", func() Input {
			return front(rec("size-check", model.StatusDone, 0), running(PlanReviewStep, model.StepKindAgent))
		}},
		{"fixed once", func() Input {
			in := front(rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusFixed, 1))
			in.Run.PlanReviews = 1
			return in
		}},
		{"fixed twice", func() Input {
			in := front(rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusFixed, 1))
			in.Run.PlanReviews = 2
			return in
		}},
		{"needs human", func() Input {
			in := front(rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusNeedsHuman, 1))
			in.Run.PlanReviews = 1
			return in
		}},
		{"human answered", func() Input {
			in := front(rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusNeedsHuman, 1),
				rec(HumanPlanReviewStep, model.StatusAnswered, 2))
			in.Run.PlanReviews = 1
			return in
		}},
		{"replan after approval", func() Input {
			in := baseInput()
			put(&in, replan())
			return in
		}},
		{"replan interrupts the review", func() Input {
			in := front(rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusFixed, 1), replan())
			in.Run.PlanReviews = 1
			in.LeafChecks = map[model.TaskID]sizecheck.Verdict{"1": {OK: false, Reasons: []string{"too many files"}}}
			return in
		}},
		{"plan commit failed", func() Input {
			in := baseInput()
			in.Run.AutoFailures = map[string]string{PlanCommitStep: "exit 1"}
			return in
		}},
		{"live plan invalid", func() Input {
			in := baseInput()
			in.PlanFacts = PlanFacts{LiveHash: "h2", LiveErrs: []error{errors.New("task 1: no files")}}
			return in
		}},
	}
}

func finalScens() []scen {
	reviewsPass := func(in *Input, min int) { allPass(in, min, FinalReviewStep, FinalRefactorStep) }
	ceiling := func(in *Input) {
		put(in, rec(FinalFixStep("1"), model.StatusDone, 30), rec(FinalFixStep("2"), model.StatusDone, 31),
			rec(FinalFixStep("3"), model.StatusDone, 32), rec(FinalReviewStep, model.StatusFail, 50),
			rec(FinalRefactorStep, model.StatusPass, 50))
		in.Run.FixWaves = 3
	}
	gatesPass := func(in *Input) { allPass(in, 40, GateStep("lint"), GateStep("unit")) }
	return []scen{
		{"no final record", func() Input { return finalInput() }},
		{"reviews pass", func() Input { in := finalInput(); reviewsPass(&in, 20); return in }},
		{"gate failed, wave running", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			put(&in, rec(GateStep("lint"), model.StatusFail, 30), rec(GateStep("unit"), model.StatusPass, 30),
				running(FinalFixStep("1"), model.StepKindAgent))
			return in
		}},
		{"review failed", func() Input {
			in := finalInput()
			put(&in, rec(FinalReviewStep, model.StatusFail, 20), rec(FinalRefactorStep, model.StatusPass, 20))
			return in
		}},
		{"ceiling, not asked", func() Input { in := finalInput(); ceiling(&in); return in }},
		{"ceiling, asked", func() Input {
			in := finalInput()
			ceiling(&in)
			put(&in, running(HumanFixWavesStep, model.StepKindHuman))
			return in
		}},
		{"ceiling, answered", func() Input {
			in := finalInput()
			ceiling(&in)
			put(&in, rec(HumanFixWavesStep, model.StatusAnswered, 55))
			return in
		}},
		{"blocked wave", func() Input {
			in := finalInput()
			put(&in, rec(FinalFixStep("1"), model.StatusBlockedReasoning, 30), rec(FinalReviewStep, model.StatusFail, 20),
				rec(FinalRefactorStep, model.StatusPass, 20))
			return in
		}},
		{"waves to commit", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			put(&in, rec(FinalFixStep("1"), model.StatusDone, 25))
			in.Run.FixWaves = 1
			return in
		}},
		{"gate failed", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			put(&in, rec(GateStep("lint"), model.StatusFail, 30), rec(GateStep("unit"), model.StatusPass, 30))
			return in
		}},
		{"dirty tree", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			gatesPass(&in)
			in.DirtyPaths = []string{"x.go"}
			return in
		}},
		{"clean tree", func() Input { in := finalInput(); reviewsPass(&in, 20); gatesPass(&in); return in }},
		{"finished", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			gatesPass(&in)
			put(&in, rec(StepFinish, model.StatusMerged, 50))
			return in
		}},
		{"stuck in executing", func() Input {
			in := baseInput()
			put(&in, running(HumanStuckStep, model.StepKindHuman))
			return in
		}},
		{"stuck in finishing.dirty", func() Input {
			in := finalInput()
			reviewsPass(&in, 20)
			gatesPass(&in)
			in.DirtyPaths = []string{"x.go"}
			put(&in, running(HumanStuckStep, model.StepKindHuman))
			return in
		}},
		{"stale review", func() Input {
			in := baseInput()
			put(&in, rec("task-1/implement", model.StatusDone, 10), rec("task-1/code-check", model.StatusPass, 11),
				rec("task-1/review", model.StatusPass, 12))
			in.Stale["task-1/review"] = true
			return in
		}},
	}
}

// recoverCase is one recovery: the recovered configuration, review episode
// and item phases (with Rounds for parents; "" is no item state), then the
// phase, Ready and Waiting of the chart pass that follows, and its
// configuration when the settle moves it. The pass's expectations were
// copied from the old Decide's output on the same records when this leaf was
// written.
type recoverCase struct {
	scen
	config  []string
	review  state.ReviewEpisode
	phases  map[model.TaskID]string
	rounds  map[model.TaskID]int
	phase   RunPhase
	ready   []string
	waiting []string
	after   []string
}

// conf is a sorted configuration with main and plan, the other regions in
// their ok states.
func conf(main, planSt string, others ...string) []string {
	out := []string{main, planSt, statePlanfileValid, statePlancommitOK, stateLivenessOK}
	for _, o := range others {
		for i, s := range out {
			if strings.SplitN(s, ".", 2)[0] == strings.SplitN(o, ".", 2)[0] {
				out[i] = o
			}
		}
	}
	slices.Sort(out)
	return out
}

var epReviewed = state.ReviewEpisode{Episode: 1, Round: 1}

func checkRecover(t *testing.T, c recoverCase) {
	t.Helper()
	in := c.in()
	cs := Recover(in)
	if !slices.Equal(cs.Config, c.config) {
		t.Errorf("config = %v, want %v", cs.Config, c.config)
	}
	if cs.Review != c.review {
		t.Errorf("review = %+v, want %+v", cs.Review, c.review)
	}
	for id, want := range c.phases {
		it := in.Run.Items[id]
		switch {
		case want == "" && it != nil:
			t.Errorf("item %s = %+v, want no item state", id, *it)
		case want != "" && (it == nil || it.Phase != want):
			t.Errorf("item %s = %+v, want phase %s", id, it, want)
		}
	}
	for id, want := range c.rounds {
		if it := in.Run.Items[id]; it == nil || it.Rounds != want {
			t.Errorf("item %s = %+v, want rounds %d", id, it, want)
		}
	}
	d := Decide(in)
	if d.Phase != c.phase || !slices.Equal(ids(d.Ready), c.ready) || !slices.Equal(d.Waiting, c.waiting) {
		t.Errorf("pass: phase %s ready %q waiting %q; want %s %q %q", d.Phase, ids(d.Ready), d.Waiting, c.phase, c.ready, c.waiting)
	}
	after := c.after
	if after == nil {
		after = c.config
	}
	if !slices.Equal(in.Run.Chart.Config, after) {
		t.Errorf("config after the pass = %v, want %v", in.Run.Chart.Config, after)
	}
}

func runRecoverCases(t *testing.T, scens []scen, cases []recoverCase) {
	t.Helper()
	if len(scens) != len(cases) {
		t.Fatalf("%d scenarios, %d cases", len(scens), len(cases))
	}
	for i, c := range cases {
		c.scen = scens[i]
		t.Run(c.name, func(t *testing.T) { checkRecover(t, c) })
	}
}

// TestRecoverStallFixtures recovers each recorded stall: the state the old
// Decide's phase implies, and the old Decide's step on the same input. The
// engine facts are absent, except gates-before-rereview's: the engine marks
// final/refactor stale after the wave's edits, and code changed on the
// branch. plan-drift's drift is the engine's (its plan differs from the
// recorded hash); on the recorded state alone the run is executing.
func TestRecoverStallFixtures(t *testing.T) {
	exec := conf(stateMainExecuting, statePlanApproved)
	tests := []struct {
		name    string
		config  []string
		review  state.ReviewEpisode
		phases  map[model.TaskID]string
		phase   RunPhase
		ready   []string
		waiting []string
	}{
		{"ask-does-not-block", exec, epReviewed, map[model.TaskID]string{"1": "", "2": ""}, RunTasks,
			[]string{"task-1/implement", "task-2/implement"}, nil},
		{"ask-only-question", conf(stateMainPlanningReviewing, statePlanHuman), epReviewed, nil, RunPlanning,
			nil, []string{"human/plan-review: waiting for answer"}},
		{"ask-review-running", exec, epReviewed, map[model.TaskID]string{"1": "reviewing", "2": "reviewing"}, RunTasks,
			nil, []string{"human/which-db: waiting for answer", "task-1/review: running", "task-2/review: running"}},
		{"check-does-not-mark", exec, epReviewed, nil, RunTasks, []string{"task-1/implement", "task-2/implement"}, nil},
		{"endless-wait", exec, epReviewed, map[model.TaskID]string{"1": "checking"}, RunTasks, []string{"task-1/code-check"}, nil},
		// The refactor passed before the done wave: it stands (R11), so the
		// wave commits.
		{"gates-before-rereview", conf(stateMainFinalCommitting, statePlanApproved), epReviewed,
			map[model.TaskID]string{"1": "committed", "2": "committed"}, RunFinal, []string{"final/commit-1"}, nil},
		{"idle-while-ready", exec, epReviewed, map[model.TaskID]string{"1": "checking", "2": "committed"}, RunTasks,
			[]string{"task-1/code-check"}, nil},
		{"infra-exit", exec, epReviewed, map[model.TaskID]string{"1": "checking"}, RunTasks, []string{"task-1/code-check"}, nil},
		{"plan-drift", exec, epReviewed, nil, RunTasks, []string{"task-1/implement", "task-2/implement"}, nil},
		{"plan-review-fixed-bounded", conf(stateMainPlanningReviewing, statePlanAgent), state.ReviewEpisode{Episode: 1},
			nil, RunPlanning, nil, []string{"plan-review: running"}},
		{"queued-job-waits", exec, epReviewed, map[model.TaskID]string{"1": "checking"}, RunTasks, []string{"task-1/code-check"}, nil},
		{"sequential-final-checks", conf(stateMainFinalReviewing, statePlanApproved), epReviewed,
			map[model.TaskID]string{"1": "committed", "2": "committed"}, RunFinal, []string{"final/review"}, nil},
		{"skipped-repo-gate", conf(stateMainGates, statePlanApproved), epReviewed,
			map[model.TaskID]string{"1": "committed", "2": "committed"}, RunGates, []string{"gate/lint"}, nil},
	}
	ents, err := os.ReadDir(stallsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != len(tests) {
		t.Fatalf("%d stall fixtures, %d cases", len(ents), len(tests))
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := recoverCase{config: tc.config, review: tc.review, phases: tc.phases, phase: tc.phase, ready: tc.ready, waiting: tc.waiting}
			c.scen = scen{tc.name, func() Input {
				in := stallInput(t, tc.name)
				if tc.name == "gates-before-rereview" {
					in.Stale[FinalRefactorStep] = true
					in.BranchClasses = map[string][]string{"backend": {"a.txt"}}
				}
				return in
			}}
			checkRecover(t, c)
		})
	}
}

// TestRecoverItemPhases: PhaseOf per leaf, a stored phase overwritten, no
// item state for a pending leaf without one, and the four cap rows that send
// a spent cap to consulting where PhaseOf says implementing or fixing.
func TestRecoverItemPhases(t *testing.T) {
	exec := conf(stateMainExecuting, statePlanApproved)
	ph := func(p string) map[model.TaskID]string { return map[model.TaskID]string{"1": p} }
	runRecoverCases(t, itemScens(), []recoverCase{
		{config: exec, review: epReviewed, phases: ph(""), phase: RunTasks, ready: []string{"task-1/implement"}},
		{config: exec, review: epReviewed, phases: ph("implementing"), phase: RunTasks, waiting: []string{"task-1/implement: running"}},
		{config: exec, review: epReviewed, phases: ph("checking"), phase: RunTasks, ready: []string{"task-1/code-check"}},
		{config: exec, review: epReviewed, phases: ph("fixing"), phase: RunTasks, ready: []string{"task-1/fix-1"}},
		{config: exec, review: epReviewed, phases: ph("consulting"), phase: RunTasks, ready: []string{"task-1/consultant"}},
		{config: exec, review: epReviewed, phases: ph("consulting"), phase: RunTasks, ready: []string{"task-1/consultant"}},
		{config: exec, review: epReviewed, phases: ph("implementing"), phase: RunTasks, ready: []string{"task-1/implement"}},
		{config: exec, review: epReviewed, phases: ph("consulting"), phase: RunTasks, ready: []string{"task-1/consultant"}},
		{config: exec, review: epReviewed, phases: ph("consulting"), phase: RunTasks, ready: []string{"task-1/consultant"}},
		{config: exec, review: epReviewed, phases: ph("consulting"), phase: RunTasks, ready: []string{"human/consultant-1"}},
		{config: exec, review: epReviewed, phases: ph("committing"), phase: RunTasks, ready: []string{"task-1/commit"}},
		{config: conf(stateMainFinalReviewing, statePlanApproved), review: epReviewed, phases: ph("committed"),
			phase: RunFinal, ready: []string{"final/review"}},
	})
}

// TestRecoverParentPhases: parentPhaseOf, recomputed over a stored phase,
// with Rounds from the parent's fix records.
func TestRecoverParentPhases(t *testing.T) {
	exec := conf(stateMainExecuting, statePlanApproved)
	ph := func(p string) map[model.TaskID]string { return map[model.TaskID]string{"0": p} }
	r := func(n int) map[model.TaskID]int { return map[model.TaskID]int{"0": n} }
	runRecoverCases(t, parentScens(), []recoverCase{
		{config: exec, review: epReviewed, phases: ph(""), phase: RunTasks, ready: []string{"task-2/implement"}},
		{config: exec, review: epReviewed, phases: ph(ParentChecking), rounds: r(0), phase: RunTasks, ready: []string{"parent-0/check"}},
		{config: exec, review: epReviewed, phases: ph(ParentFixing), rounds: r(1), phase: RunTasks, ready: []string{"parent-0/fix-1"}},
		{config: exec, review: epReviewed, phases: ph(ParentFixing), rounds: r(1), phase: RunTasks, waiting: []string{"parent-0/fix-1: running"}},
		{config: exec, review: epReviewed, phases: ph(ParentCommitting), rounds: r(1), phase: RunTasks, ready: []string{"parent-0/commit"}},
		{config: conf(stateMainFinalReviewing, statePlanApproved), review: epReviewed, phases: ph(ParentCommitted), rounds: r(0),
			phase: RunFinal, ready: []string{"final/refactor", "final/review"}},
		{config: exec, review: epReviewed, phases: ph(ParentNeedsHuman), rounds: r(5), phase: RunTasks, ready: []string{"human/parent-0"}},
	})
}

// TestRecoverPlanRegion: plan from the plan-review record (episode 1 once one
// exists, Round = PlanReviews), editing while a replan runs (interrupted when
// the review has not passed), planfile and plancommit by their guards.
func TestRecoverPlanRegion(t *testing.T) {
	runRecoverCases(t, planScens(), []recoverCase{
		{config: conf(stateMainPlanningReviewing, statePlanUnrev), phase: RunPlanning, ready: []string{PlanReviewStep},
			after: conf(stateMainPlanningReviewing, statePlanAgent)},
		{config: conf(stateMainPlanningReviewing, statePlanAgent), review: state.ReviewEpisode{Episode: 1}, phase: RunPlanning,
			waiting: []string{"plan-review: running"}},
		{config: conf(stateMainPlanningReviewing, statePlanAgent), review: epReviewed, phase: RunPlanning, ready: []string{PlanReviewStep}},
		{config: conf(stateMainPlanningScheduling, statePlanApproved), review: state.ReviewEpisode{Episode: 1, Round: 2},
			phase: RunPlanning, ready: []string{"batches"}},
		{config: conf(stateMainPlanningReviewing, statePlanHuman), review: epReviewed, phase: RunPlanning, ready: []string{HumanPlanReviewStep}},
		{config: conf(stateMainPlanningScheduling, statePlanApproved), review: epReviewed, phase: RunPlanning, ready: []string{"batches"}},
		{config: conf(stateMainExecuting, statePlanEditing), review: epReviewed, phases: map[model.TaskID]string{"1": "replanning"},
			phase: RunTasks, waiting: []string{"task-1/replan: running"}},
		{config: conf(stateMainPlanningChecking, statePlanAgent), review: epReviewed,
			phase: RunPlanning, waiting: []string{"task-1/replan: running"}, after: conf(stateMainPlanningChecking, statePlanEditing)},
		{config: conf(stateMainExecuting, statePlanApproved, statePlancommitFailed), review: epReviewed, phase: RunPlanning,
			ready: []string{"human/auto-plan-commit"}},
		{config: conf(stateMainExecuting, statePlanApproved, statePlanfileInvalid), review: epReviewed, phase: RunTasks,
			ready: []string{"task-1/implement"}},
	})
	in := planScens()[6].in()
	if cs := Recover(in); !slices.Equal(cs.Seen.ReplanSteps, []string{"task-1/replan"}) {
		t.Errorf("Seen.ReplanSteps = %v", cs.Seen.ReplanSteps)
	}
}

// recoverFixInput is a run whose size check passed and whose plan review
// fixed once, with the given [review] plan mode.
func recoverFixInput(mode string) Input {
	in := baseInput()
	in.Run.Steps = map[string]*state.StepRecord{}
	in.Run.PlanReviews = 1
	in.Cfg.Review.Plan = mode
	put(&in, rec("size-check", model.StatusDone, 0), rec(PlanReviewStep, model.StatusFixed, 1))
	return in
}

// TestRecoverFixNeedsNoReview: a fixed plan review that adopted a fix without
// a re-review counts as passed, so recovery does not reopen the review (R10):
// under [review] plan = never, and for a pending bookkeeping or prose fix.
func TestRecoverFixNeedsNoReview(t *testing.T) {
	passed := func(in Input) bool {
		return recoverPlanPassed(&runCtx{walker: newWalker(in), chart: &state.ChartState{}})
	}
	pending := func(edit func(*plan.Plan)) func(*Input) {
		return func(in *Input) {
			in.Plan = planBase()
			p := planBase()
			edit(p)
			in.PlanFacts = PlanFacts{ProposedHash: "h2", Proposed: p}
		}
	}
	tests := []struct {
		name   string
		in     func() Input
		passed bool
	}{
		{"always, fixed once, no pending fix: reviewed", func() Input { return recoverFixInput("always") }, false},
		{"never: a fix is adopted without review", func() Input { return recoverFixInput("never") }, true},
		{"always, pending prose fix: adopted without review", func() Input {
			in := recoverFixInput("always")
			pending(prose)(&in)
			return in
		}, true},
		{"always, pending bookkeeping fix: adopted without review", func() Input {
			in := recoverFixInput("always")
			pending(bookkeeping)(&in)
			return in
		}, true},
		{"always, pending structural fix: reviewed", func() Input {
			in := recoverFixInput("always")
			pending(structural)(&in)
			return in
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := passed(tc.in()); got != tc.passed {
				t.Errorf("recoverPlanPassed = %v, want %v", got, tc.passed)
			}
		})
	}
}

// replanDuringReview is a run whose size check passed, whose plan review has
// not passed (it runs when running is set, else it fixed once), and whose
// task-1/replan runs: the D2 case an old engine could save.
func replanDuringReview(reviewRunning bool) Input {
	in := baseInput()
	in.Run.Steps = map[string]*state.StepRecord{}
	in.Run.PlanReviews = 1
	r := running("task-1/replan", model.StepKindAgent)
	r.Role = model.RoleController
	review := rec(PlanReviewStep, model.StatusFixed, 1)
	if reviewRunning {
		review = running(PlanReviewStep, model.StepKindAgent)
		in.Run.PlanReviews = 0
	}
	put(&in, rec("size-check", model.StatusDone, 0), review, r)
	return in
}

// TestRecoverReplanDuringReview: plan recovers to its review state with the
// replan left out of Seen.ReplanSteps, so the first pass fires
// edit-step-started, interrupts the episode and archives the running plan
// review as stale (F-2, S17.8 a2dc4ad).
func TestRecoverReplanDuringReview(t *testing.T) {
	in := replanDuringReview(true)
	cs := Recover(in)
	if !slices.Equal(cs.Config, conf(stateMainPlanningReviewing, statePlanAgent)) || len(cs.Seen.ReplanSteps) != 0 {
		t.Fatalf("config = %v replan steps = %v", cs.Config, cs.Seen.ReplanSteps)
	}
	if evs, _ := FactEvents(in, cs.Seen); len(evs) == 0 || evs[0].Name != EvEditStepStarted || evs[0].Step != "task-1/replan" {
		t.Fatalf("fact events = %v, want edit-step-started first", evNames(evs))
	}
	d := Decide(in)
	got := in.Run.Chart
	if !slices.Equal(got.Config, conf(stateMainPlanningReviewing, statePlanEditing)) {
		t.Errorf("config after the pass = %v", got.Config)
	}
	if !got.Review.Interrupted || got.Review.Interruptions != 1 || got.Review.Episode != 1 {
		t.Errorf("review = %+v, want episode 1 interrupted once", got.Review)
	}
	if !slices.Equal(got.Seen.ReplanSteps, []string{"task-1/replan"}) {
		t.Errorf("Seen.ReplanSteps = %v", got.Seen.ReplanSteps)
	}
	if !slices.ContainsFunc(d.Effects, func(e RunEffect) bool {
		return e.Kind == RunEffectArchiveStep && e.Step == PlanReviewStep && e.Stale && e.Rename
	}) {
		t.Errorf("effects = %+v, want the running plan review archived as stale", d.Effects)
	}
}

// TestRecoverReplanWaits: main.planning.reviewing with plan.editing waits on
// each running replan, and liveness stays ok (F-3).
func TestRecoverReplanWaits(t *testing.T) {
	in := replanDuringReview(false)
	d := Decide(in)
	if d.Phase != RunPlanning || len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"task-1/replan: running"}) {
		t.Errorf("pass: phase %s ready %q waiting %q", d.Phase, ids(d.Ready), d.Waiting)
	}
	if want := conf(stateMainPlanningReviewing, statePlanEditing); !slices.Equal(in.Run.Chart.Config, want) {
		t.Errorf("config = %v, want %v", in.Run.Chart.Config, want)
	}
	// The next pass, with the chart stored, still waits.
	d = Decide(in)
	if len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"task-1/replan: running"}) || chart.In(in.Run.Chart.Config, stateLivenessStuck) {
		t.Errorf("second pass: ready %q waiting %q config %v", ids(d.Ready), d.Waiting, in.Run.Chart.Config)
	}
}

// TestRecoverFreshRunNil: a run with no record and no run-level state is not
// recovered: the pass starts from Initial, logs enter main.planning and sets
// Chart.Entered (F-4).
func TestRecoverFreshRunNil(t *testing.T) {
	fresh := func() Input {
		in := baseInput()
		in.Run.Steps = map[string]*state.StepRecord{}
		in.Run.PlanReviews = 0
		return in
	}
	if cs := Recover(fresh()); cs != nil {
		t.Fatalf("Recover = %+v, want nil", cs)
	}
	in := fresh()
	d := Decide(in)
	if !slices.Contains(phaseLines(d.Effects), "enter "+stateMainPlanning) {
		t.Errorf("phase lines = %v, want enter %s", phaseLines(d.Effects), stateMainPlanning)
	}
	if got := in.Run.Chart.Entered[stateMainPlanning]; !got.Equal(in.Now) {
		t.Errorf("Entered = %v", in.Run.Chart.Entered)
	}
	if !slices.Equal(ids(d.Ready), []string{"size-check"}) || d.Phase != RunPlanning {
		t.Errorf("ready %q phase %s", ids(d.Ready), d.Phase)
	}
}

// TestRecoverEntered: a recovered chart holds Now in Chart.Entered for its
// active main state that logs its phase, and the pass writes no ledger line
// for it (F-5).
func TestRecoverEntered(t *testing.T) {
	tests := []struct {
		in    Input
		state string
	}{
		{planScens()[1].in(), stateMainPlanning},
		{itemScens()[0].in(), stateMainExecuting},
		{finalScens()[2].in(), stateMainFinal},
		{finalScens()[1].in(), stateMainGates},
		{finalScens()[11].in(), stateMainFinishing},
		{finalScens()[12].in(), stateMainFinished},
	}
	for _, tc := range tests {
		cs := Recover(tc.in)
		if want := map[string]time.Time{tc.state: tc.in.Now}; !reflect.DeepEqual(cs.Entered, want) {
			t.Errorf("%v: Entered = %v, want %v", cs.Config, cs.Entered, want)
		}
	}
	in := itemScens()[0].in()
	if d := Decide(in); len(phaseLines(d.Effects)) != 0 {
		t.Errorf("phase lines = %v, want none", phaseLines(d.Effects))
	}
}

// TestRecoverLegacyFixClosed: a recovered <report>#legacy minor whose wave
// recovery placed straight into final.fixing (no wave entry) is fixed once
// Apply records the done wave whose Inputs hold its report; Waves stays as
// stored (F-1).
func TestRecoverLegacyFixClosed(t *testing.T) {
	in := finalInput()
	in.Run.MinorFindings = []string{"/r/m.md"}
	fix := running(FinalFixStep("1"), model.StepKindAgent)
	fix.Inputs = []string{"/r/m.md"}
	put(&in, fix)
	cs := Recover(in)
	if !chart.In(cs.Config, stateMainFinalFixing) || len(in.Run.Findings) != 1 || in.Run.Findings[0].State != state.FindingOpen {
		t.Fatalf("config %v findings %+v", cs.Config, in.Run.Findings)
	}
	done := rec(FinalFixStep("1"), model.StatusDone, 30)
	done.Inputs = fix.Inputs
	in.Run.Steps[done.ID] = done
	Apply(in.Run, done, &report.Report{Status: model.StatusDone}, in.Cfg, nil)
	if f := in.Run.Findings[0]; f.ID != "/r/m.md#legacy" || f.State != state.FindingFixed {
		t.Errorf("finding = %+v, want fixed", f)
	}
	if len(in.Run.MinorFindings) != 0 || in.Run.Waves != nil {
		t.Errorf("minor findings %v waves %+v", in.Run.MinorFindings, in.Run.Waves)
	}
}

// TestRecoverFinalSubstates: the final stage mapped to main's leaves. A
// due wave recovers to the state whose rows start it (they record its
// input), an escalation not yet asked likewise (the entry writes its
// question), one asked to final.escalated, a wave granted at the ceiling to
// final.fixing.
func TestRecoverFinalSubstates(t *testing.T) {
	fin := func(main string) []string { return conf(main, statePlanApproved) }
	runRecoverCases(t, finalScens()[:13], []recoverCase{
		{config: fin(stateMainFinalReviewing), review: epReviewed, phase: RunFinal, ready: []string{"final/refactor", "final/review"}},
		{config: fin(stateMainGates), review: epReviewed, phase: RunGates, ready: []string{"gate/lint", "gate/unit"}},
		{config: fin(stateMainFinalFixing), review: epReviewed, phase: RunGates, waiting: []string{"final/fix-1: running"}},
		{config: fin(stateMainFinalReviewing), review: epReviewed, phase: RunFinal, ready: []string{"final/fix-1"},
			after: fin(stateMainFinalFixing)},
		{config: fin(stateMainFinalReviewing), review: epReviewed, phase: RunFinal, ready: []string{HumanFixWavesStep},
			after: fin(stateMainFinalEscalated)},
		{config: fin(stateMainFinalEscalated), review: epReviewed, phase: RunFinal, waiting: []string{"human/fix-waves: waiting for answer"}},
		{config: fin(stateMainFinalFixing), review: epReviewed, phase: RunFinal, ready: []string{"final/fix-4"}},
		{config: fin(stateMainFinalReviewing), review: epReviewed, phase: RunFinal, ready: []string{HumanFixWavesStep},
			after: fin(stateMainFinalEscalated)},
		{config: fin(stateMainFinalCommitting), review: epReviewed, phase: RunGates, ready: []string{"final/commit-1"}},
		{config: fin(stateMainGates), review: epReviewed, phase: RunGates, ready: []string{"final/fix-1"}, after: fin(stateMainFinalFixing)},
		{config: fin(stateMainFinishingDirty), review: epReviewed, phase: RunFinishing, ready: []string{HumanStuckStep}},
		{config: fin(stateMainFinishingReady), review: epReviewed, phase: RunFinishing, ready: []string{StepFinish}},
		{config: []string{stateLivenessDone, stateMainFinished, statePlanDone, statePlancommitDone, statePlanfileDone},
			review: epReviewed, phase: RunFinished},
	})
}

// TestRecoverStuck: a running human/stuck recovers to liveness.stuck, except
// in main.finishing.dirty, which owns the record it asked. A pass whose
// steps are ready leaves stuck (S17.6).
func TestRecoverStuck(t *testing.T) {
	runRecoverCases(t, finalScens()[13:15], []recoverCase{
		{config: conf(stateMainExecuting, statePlanApproved, stateLivenessStuck), review: epReviewed, phase: RunTasks,
			ready: []string{"task-1/implement"}, after: conf(stateMainExecuting, statePlanApproved)},
		{config: conf(stateMainFinishingDirty, statePlanApproved), review: epReviewed, phase: RunFinishing,
			waiting: []string{"human/stuck: waiting for answer"}},
	})
}

// TestRecoverStaleResultStillActs: an item in committing whose review went
// stale emits the review again on the next pass (C7).
func TestRecoverStaleResultStillActs(t *testing.T) {
	runRecoverCases(t, finalScens()[15:], []recoverCase{
		{config: conf(stateMainExecuting, statePlanApproved), review: epReviewed, phases: map[model.TaskID]string{"1": "committing"},
			phase: RunTasks, ready: []string{"task-1/review"}},
	})
}

// TestRecoverLegacyMinors: a run with MinorFindings and no finding ledger
// gets one open minor entry per report; a run with a ledger keeps it; Waves
// stay as stored.
func TestRecoverLegacyMinors(t *testing.T) {
	in := finalInput()
	in.Run.MinorFindings = []string{"/r/a.md", "/r/b.md"}
	waves := []state.Wave{{N: 1, Inputs: []string{"x"}}}
	in.Run.Waves = slices.Clone(waves)
	Recover(in)
	want := []state.Finding{
		{ID: "/r/a.md#legacy", Severity: "minor", Report: "/r/a.md", Summary: legacyMinorSummary, State: state.FindingOpen},
		{ID: "/r/b.md#legacy", Severity: "minor", Report: "/r/b.md", Summary: legacyMinorSummary, State: state.FindingOpen},
	}
	if !reflect.DeepEqual(in.Run.Findings, want) {
		t.Errorf("findings = %+v, want %+v", in.Run.Findings, want)
	}
	if !reflect.DeepEqual(in.Run.Waves, waves) {
		t.Errorf("waves = %+v, want %+v", in.Run.Waves, waves)
	}

	kept := []state.Finding{{ID: "f1", Severity: "minor", Report: "/r/a.md", State: state.FindingFixed}}
	in = finalInput()
	in.Run.MinorFindings = []string{"/r/a.md"}
	in.Run.Findings = slices.Clone(kept)
	Recover(in)
	if !reflect.DeepEqual(in.Run.Findings, kept) {
		t.Errorf("findings = %+v, want %+v", in.Run.Findings, kept)
	}
}

// TestRecoverPure: recovery leaves the records alone, emits nothing (it
// returns only the chart) and gives the same chart twice; Seen holds every
// done record, so the pass after it fires no step-done for an old record.
func TestRecoverPure(t *testing.T) {
	in := finalScens()[3].in() // review failed: a wave is due
	steps := map[string]state.StepRecord{}
	for id, r := range in.Run.Steps {
		steps[id] = *r
	}
	first := Recover(in)
	second := Recover(in)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("Recover twice: %+v then %+v", first, second)
	}
	for id, r := range in.Run.Steps {
		if !reflect.DeepEqual(*r, steps[id]) {
			t.Errorf("record %s changed: %+v", id, *r)
		}
	}
	if len(in.Run.Steps) != len(steps) || in.Run.Chart != nil {
		t.Errorf("records %d (want %d), chart %+v", len(in.Run.Steps), len(steps), in.Run.Chart)
	}
	if evs, _ := FactEvents(in, first.Seen); len(evs) != 0 {
		t.Errorf("fact events after recovery = %v, want none", evNames(evs))
	}
}

// TestRecoverUnchangedWave (review F-1): a run recovered after a wave that
// edited nothing (R7: its minors open in the ledger only, MinorFindings
// empty, reviews current) recovers to final.reviewing, not
// final.committing, so the settle escalates as the live chart does.
func TestRecoverUnchangedWave(t *testing.T) {
	h := unchangedWaveDone(t)
	if len(h.in.Run.MinorFindings) != 0 {
		t.Fatalf("minors = %v, want none", h.in.Run.MinorFindings)
	}
	cs := Recover(h.in)
	if !chart.In(cs.Config, stateMainFinalReviewing) {
		t.Fatalf("recovered config = %v, want %s", cs.Config, stateMainFinalReviewing)
	}
	h.cfg, h.chart.Config = cs.Config, cs.Config
	h.pass()
	h.wantIn(stateMainFinalEscalated)
}
