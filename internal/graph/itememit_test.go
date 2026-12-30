package graph

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// writerCtx builds the runCtx the executing activity sees over in, with cfg
// as the run chart configuration.
func writerCtx(in Input, cfg ...string) *runCtx {
	return &runCtx{walker: &walker{in: in, seen: map[string]bool{}, files: allFiles(in.Plan),
		quick: in.Run.Mode == "quick"}, chart: &state.ChartState{Config: cfg}}
}

// rawIDs lists the ids of as in emission order.
func rawIDs(as []Action) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Step.ID)
	}
	return out
}

// storedPhase returns the stored phase of a leaf; "" when it has no item.
func storedPhase(in Input, id model.TaskID) ItemPhase {
	if it := in.Run.Items[id]; it != nil {
		return ItemPhase(it.Phase)
	}
	return ""
}

// blockedWriter puts task-1/implement at status, with the item at it.
func blockedWriter(in *Input, status model.Status, it state.ItemState) {
	setItem(in, "1", it)
	put(in, rec("task-1/implement", status, 5))
}

// designConsultant puts a design block, then a consultant result at status
// with report /reports/c.md.
func designConsultant(in *Input, status model.Status) {
	blockedWriter(in, model.StatusBlockedDesign, state.ItemState{})
	c := rec("task-1/consultant", status, 6)
	c.Report = "/reports/c.md"
	put(in, c)
}

// guidedCapSpent is a leaf that had guidance before its implement, then
// failed review with the round cap spent: the cap is hit again.
func guidedCapSpent(in *Input) {
	reviewed(in, state.ItemState{Rounds: 6})
	put(in, rec("task-1/consultant", model.StatusGuidance, 3))
}

// TestWriterActivityPhases puts leaf 1 in each writer phase with the records
// of the TestDecideLeaf, TestDecideFixRound and TestDecideWriterOutcomes
// cases and checks the Ready of the old Decide on the same records (copied
// as literals), and the phase the leaf ends in.
func TestWriterActivityPhases(t *testing.T) {
	writer := []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
		model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
	consult := []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}
	type want struct {
		role            model.Role
		model           string
		tier            int
		resume, reason  string
		inputs          []string
		statuses        []model.Status
		advisor, inputN bool
	}
	tests := []struct {
		name      string
		phase     ItemPhase // stored phase; "" leaves the phase unset
		resume    bool
		advisorOn bool
		mutate    func(*Input)
		ready     []string
		waiting   []string
		after     ItemPhase
		step      *want
	}{
		// pending
		{name: "first implement at tier 0", mutate: func(*Input) {},
			ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", statuses: writer}},
		{name: "security leaf starts at rung 1", mutate: func(in *Input) { in.Plan.Tasks["1"].Risk = []model.RiskTag{model.RiskSecurity} },
			ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "sonnet", tier: 1, statuses: writer}},
		{name: "context human answered", phase: PhasePending, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedContext, state.ItemState{ContextRounds: 3})
			put(in, rec("human/context-1", model.StatusAnswered, 6))
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", reason: "add context to brief", statuses: writer}},
		{name: "consultant needs-human answered resumes work", phase: PhasePending, mutate: func(in *Input) {
			designConsultant(in, model.StatusNeedsHuman)
			put(in, rec("human/consultant-1", model.StatusAnswered, 7))
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", inputs: []string{"/reports/c.md"}, statuses: writer}},

		// implementing
		{name: "implement running waits", phase: PhaseImplementing, mutate: func(in *Input) {
			put(in, running("task-1/implement", model.StepKindAgent))
		}, waiting: []string{"task-1/implement: running"}, after: PhaseImplementing},
		{name: "blocked-reasoning retries at the new tier", phase: PhaseImplementing, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedReasoning, state.ItemState{Tier: 1})
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "sonnet", tier: 1, statuses: writer}},
		{name: "blocked-context adds context at the same tier", phase: PhaseImplementing, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedContext, state.ItemState{ContextRounds: 1})
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", reason: "add context to brief", statuses: writer}},
		{name: "needs-context too", phase: PhaseImplementing, mutate: func(in *Input) {
			blockedWriter(in, model.StatusNeedsContext, state.ItemState{ContextRounds: 2})
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", reason: "add context to brief", statuses: writer}},
		{name: "too many context rounds ask the human", phase: PhaseImplementing, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedContext, state.ItemState{ContextRounds: 3})
		}, ready: []string{"human/context-1"}, after: PhaseNeedsHuman,
			step: &want{reason: "the brief still lacks context after 3 rounds"}},
		{name: "consultant guidance restarts the writer with the report", phase: PhaseImplementing, mutate: func(in *Input) {
			designConsultant(in, model.StatusGuidance)
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", inputs: []string{"/reports/c.md"}, statuses: writer}},

		// fixing
		{name: "code check fail makes a fix with the log", phase: PhaseFixing, mutate: func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			cc := rec("task-1/code-check", model.StatusFail, 6)
			cc.JobID = "j1"
			put(in, rec("task-1/implement", model.StatusDone, 5), cc)
			in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", inputs: []string{"/jobs/j1.log"}, statuses: writer}},
		{name: "review fail makes a fix with the report", phase: PhaseFixing, mutate: func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1, FailedAtTier: 1})
			rv := rec("task-1/review", model.StatusFail, 7)
			rv.Report = "/reports/task-1__review.md"
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rv)
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", inputs: []string{"/reports/task-1__review.md"}, statuses: writer}},
		{name: "fix running waits", phase: PhaseFixing, mutate: func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6),
				rec("task-1/review", model.StatusFail, 7), running("task-1/fix-1", model.StepKindAgent))
		}, waiting: []string{"task-1/fix-1: running"}, after: PhaseFixing},
		{name: "round 1 resumes", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 1, FailedAtTier: 1, LastWriter: "ag1"})
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", resume: "ag1", inputN: true, statuses: writer}},
		{name: "round 2 resumes", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 2, FailedAtTier: 1, LastWriter: "ag1"})
		}, ready: []string{"task-1/fix-2"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", resume: "ag1", inputN: true, statuses: writer}},
		{name: "resumed fix prints the writer's model", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 1, FailedAtTier: 1, LastWriter: "ag1"})
			in.Run.Steps["task-1/implement"].AgentID, in.Run.Steps["task-1/implement"].Model = "ag1", "opus"
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "opus", resume: "ag1", inputN: true, statuses: writer}},
		{name: "resumed fix with no matching writer record keeps the rung model", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 1, FailedAtTier: 1, LastWriter: "ag1"})
			in.Run.Steps["task-1/implement"].AgentID, in.Run.Steps["task-1/implement"].Model = "ag2", "opus"
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", resume: "ag1", inputN: true, statuses: writer}},
		{name: "fresh fix ignores the writer's model", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 3, FailedAtTier: 1, LastWriter: "ag1"})
			in.Run.Steps["task-1/implement"].AgentID, in.Run.Steps["task-1/implement"].Model = "ag1", "opus"
		}, ready: []string{"task-1/fix-3"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", inputN: true, statuses: writer}},
		{name: "round 3 is fresh", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 3, FailedAtTier: 1, LastWriter: "ag1"})
		}, ready: []string{"task-1/fix-3"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", inputN: true, statuses: writer}},
		{name: "fresh after escalation", phase: PhaseFixing, resume: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Tier: 1, Rounds: 2, LastWriter: "ag1", LastWriterTier: 0})
		}, ready: []string{"task-1/fix-2"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "sonnet", tier: 1, inputN: true, statuses: writer}},
		{name: "fresh without resume capability", phase: PhaseFixing, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 1, LastWriter: "ag1"})
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", inputN: true, statuses: writer}},
		{name: "advisor rung prints base model", phase: PhaseFixing, resume: true, advisorOn: true, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Tier: 1, Rounds: 1, LastWriter: "ag1", LastWriterTier: 1})
		}, ready: []string{"task-1/fix-1"}, after: PhaseFixing,
			step: &want{role: model.RoleFixer, model: "haiku", tier: 1, resume: "ag1", advisor: true, inputN: true, statuses: writer}},
		{name: "fix writer over the context cap asks the human and stays fixing", phase: PhaseFixing, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 1, ContextRounds: 3})
			put(in, rec("task-1/fix-1", model.StatusBlockedContext, 9))
		}, ready: []string{"human/context-1"}, after: PhaseFixing,
			step: &want{reason: "the brief still lacks context after 3 rounds"}},
		{name: "cap hit again while fixing asks the human", phase: PhaseFixing, mutate: guidedCapSpent,
			ready: []string{"human/consultant-1"}, after: PhaseNeedsHuman,
			step: &want{reason: "the writer hit its cap again after guidance on task 1"}},

		// consulting
		{name: "round cap goes to consultant", phase: PhaseConsulting, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 6})
		}, ready: []string{"task-1/consultant"}, after: PhaseConsulting,
			step: &want{role: model.RolePlanConsultant, model: "opus", inputN: true, statuses: consult}},
		{name: "no rung left goes to consultant", phase: PhaseConsulting, mutate: func(in *Input) {
			reviewed(in, state.ItemState{Tier: 3, Rounds: 2})
		}, ready: []string{"task-1/consultant"}, after: PhaseConsulting,
			step: &want{role: model.RolePlanConsultant, model: "opus", inputN: true, statuses: consult}},
		{name: "blocked-reasoning with no rung left", phase: PhaseConsulting, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedReasoning, state.ItemState{Tier: 3})
		}, ready: []string{"task-1/consultant"}, after: PhaseConsulting,
			step: &want{role: model.RolePlanConsultant, model: "opus", statuses: consult}},
		{name: "blocked-design goes to the consultant", phase: PhaseConsulting, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedDesign, state.ItemState{})
		}, ready: []string{"task-1/consultant"}, after: PhaseConsulting,
			step: &want{role: model.RolePlanConsultant, model: "opus", statuses: consult}},
		{name: "cap hit again while consulting asks the human", phase: PhaseConsulting, mutate: guidedCapSpent,
			ready: []string{"human/consultant-1"}, after: PhaseConsulting,
			step: &want{reason: "the writer hit its cap again after guidance on task 1"}},
		{name: "human answer after the consulting cap hit emits the writer", phase: PhaseConsulting, mutate: func(in *Input) {
			guidedCapSpent(in)
			put(in, rec("human/consultant-1", model.StatusAnswered, 9))
		}, ready: []string{"task-1/implement"}, after: PhaseImplementing,
			step: &want{role: model.RoleImplementer, model: "haiku", statuses: writer}},

		// needs-human
		{name: "consultant needs-human asks the human", phase: PhaseNeedsHuman, mutate: func(in *Input) {
			designConsultant(in, model.StatusNeedsHuman)
		}, ready: []string{"human/consultant-1"}, after: PhaseNeedsHuman,
			step: &want{reason: "the plan consultant needs a human decision: /reports/c.md"}},
		{name: "context cap waits for the human", phase: PhaseNeedsHuman, mutate: func(in *Input) {
			blockedWriter(in, model.StatusBlockedContext, state.ItemState{ContextRounds: 3})
		}, ready: []string{"human/context-1"}, after: PhaseNeedsHuman,
			step: &want{reason: "the brief still lacks context after 3 rounds"}},

		// replanning
		{name: "replan flag", phase: PhaseReplanning, mutate: func(in *Input) {
			setItem(in, "1", state.ItemState{Replan: "consultant"})
		}, ready: []string{"task-1/replan"}, after: PhaseReplanning,
			step: &want{role: model.RoleController, reason: "consultant", statuses: []model.Status{model.StatusReplanned}}},
		{name: "consultant replan with the flag gone", phase: PhaseReplanning, mutate: func(in *Input) {
			designConsultant(in, model.StatusReplan)
		}, ready: []string{"task-1/replan"}, after: PhaseReplanning,
			step: &want{role: model.RoleController, reason: "consultant", statuses: []model.Status{model.StatusReplanned}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			in.Cfg.Capabilities.Resume = tc.resume
			in.Cfg.Capabilities.Advisor = tc.advisorOn
			tc.mutate(&in)
			if tc.phase != "" {
				if in.Run.Items["1"] == nil {
					setItem(&in, "1", state.ItemState{})
				}
				in.Run.Items["1"].Phase = string(tc.phase)
			}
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
			if s.Kind == model.StepKindHuman {
				if s.Reason != w.reason {
					t.Errorf("reason = %q, want %q", s.Reason, w.reason)
				}
				return
			}
			if s.Role != w.role || s.Model != w.model || s.Resume != w.resume || s.Reason != w.reason ||
				s.Advisor != w.advisor || s.Task != "1" || !slices.Equal(s.Statuses, w.statuses) {
				t.Errorf("step = %+v, want %+v", s, *w)
			}
			if s.Template != TemplateFor(w.role) {
				t.Errorf("template = %q", s.Template)
			}
			if w.inputN {
				// The review record of reviewed() has no report: the
				// old rules pass its empty path as the one input.
				if !slices.Equal(a.Inputs, []string{""}) {
					t.Errorf("inputs = %q", a.Inputs)
				}
			} else if !slices.Equal(a.Inputs, w.inputs) {
				t.Errorf("inputs = %v, want %v", a.Inputs, w.inputs)
			}
			if IsWriter(s.Role) {
				if it := in.Run.Items["1"]; it == nil || it.Tier != w.tier {
					t.Errorf("item = %+v, want tier %d", it, w.tier)
				}
			}
		})
	}
}

// TestWriterActivityWaitsDuringPlanReview: while the plan is under review an
// unstarted leaf waits and gets no item state; started leaves continue, also
// one that a human answer sent back to pending.
func TestWriterActivityWaitsDuringPlanReview(t *testing.T) {
	in := baseInput()
	in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"), leaf("3", "c.go"))
	reviewed(&in, state.ItemState{Rounds: 1, Phase: string(PhaseFixing)})
	setItem(&in, "3", state.ItemState{Phase: string(PhasePending)})
	put(&in, rec("task-3/implement", model.StatusBlockedDesign, 5), rec("task-3/consultant", model.StatusNeedsHuman, 6),
		rec("human/consultant-3", model.StatusAnswered, 7))
	in.Run.Steps["human/consultant-3"].Task = "3"

	c := writerCtx(in, stateMainExecuting, statePlanReviewing, statePlanAgent)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/fix-1", "task-3/implement"}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if want := []string{"task-2: waits for the plan review"}; !slices.Equal(c.waiting, want) {
		t.Errorf("waiting = %v, want %v", c.waiting, want)
	}
	if in.Run.Items["2"] != nil {
		t.Errorf("a waiting leaf got item state %+v", in.Run.Items["2"])
	}
	if got := storedPhase(in, "3"); got != PhaseImplementing {
		t.Errorf("phase of 3 = %q, want implementing", got)
	}

	// Once the plan is approved, the unstarted leaf dispatches.
	c = writerCtx(in, stateMainExecuting, statePlanApproved)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/fix-1", "task-2/implement", "task-3/implement"}; !slices.Equal(got, want) {
		t.Fatalf("approved: ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "2"); got != PhaseImplementing {
		t.Errorf("phase of 2 = %q, want implementing", got)
	}
}

// TestDispatchOrderSeesEarlierHolds: leaves dispatch in scheduling order (the
// longest chain first, then plan order), and each dispatch guard sees the
// file holds of the leaves dispatched before it in the pass. A second pass
// over the same run, before the engine records the step, decides the same.
func TestDispatchOrderSeesEarlierHolds(t *testing.T) {
	in := baseInput()
	one, two, three := leaf("1", "a.go"), leaf("2", "a.go"), leaf("3", "z.go")
	two.Produces, three.Consumes = []string{"X"}, []string{"X"}
	in.Plan = mkPlan(one, two, three)
	for pass := 1; pass <= 2; pass++ {
		c := writerCtx(in, stateMainExecuting, statePlanApproved)
		c.schedule()
		if got, want := rawIDs(c.ready), []string{"task-2/implement"}; !slices.Equal(got, want) {
			t.Fatalf("pass %d: ready = %v, want %v (waiting %v)", pass, got, want, c.waiting)
		}
		want := []string{"task-1: waits for task-2 (file a.go in scope)", "task-3: waits for task-2 (consumes X)"}
		if !slices.Equal(c.waiting, want) {
			t.Errorf("pass %d: waiting = %v, want %v", pass, c.waiting, want)
		}
		for id, ph := range map[model.TaskID]ItemPhase{"1": "", "2": PhaseImplementing, "3": ""} {
			if got := storedPhase(in, id); got != ph {
				t.Errorf("pass %d: phase of %s = %q, want %q", pass, id, got, ph)
			}
		}
	}
}

// TestWriterActivityStepLost: a writer that a chase stopped and archived
// fires step-lost (a self-transition) and the activity emits it again.
func TestWriterActivityStepLost(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{Phase: string(PhaseImplementing)})
	// The engine archives a chased running step as stale (record.go archive).
	old := running("task-1/implement", model.StepKindAgent)
	old.ID, old.State, old.Ended = "task-1/implement@r1", state.StepStale, at(6)
	put(&in, old, rec(ChaseStep("task-1/implement"), model.StatusStopped, 6))
	c := writerCtx(in, stateMainExecuting)
	if !c.writerLost("1") {
		t.Fatal("writerLost = false, want true")
	}
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/implement"}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseImplementing {
		t.Errorf("phase = %q, want implementing", got)
	}
}

// TestWriterActivityLostFixReemitsDespiteStaleCheck: a fix or consultant step
// archived while running (stopped by a chase or dropped by a plan edit) is
// emitted again even when its own partial edits made the failed check or review
// stale. A stale failure with no lost fix after it still re-checks.
func TestWriterActivityLostFixReemitsDespiteStaleCheck(t *testing.T) {
	staleFix := func(id string, ended int) *state.StepRecord {
		r := running(id, model.StepKindAgent)
		r.ID, r.State, r.Ended = id+"@r1", state.StepStale, at(ended)
		return r
	}
	cases := []struct {
		name      string
		phase     ItemPhase
		mutate    func(*Input)
		wantReady string
		wantInput string
	}{
		{
			name:  "code check fail stale after lost fix re-emits fix",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 1, Phase: string(PhaseFixing)})
				cc := rec("task-1/code-check", model.StatusFail, 6)
				cc.JobID = "j1"
				put(in, rec("task-1/implement", model.StatusDone, 5), cc,
					staleFix("task-1/fix-1", 8), rec(ChaseStep("task-1/fix-1"), model.StatusStopped, 8))
				in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/fix-1",
			wantInput: "/jobs/j1.log",
		},
		{
			name:  "review fail stale after lost fix re-emits fix",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 1, FailedAtTier: 1, Phase: string(PhaseFixing)})
				rv := rec("task-1/review", model.StatusFail, 7)
				rv.Report = "/reports/task-1__review.md"
				put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6),
					rv, staleFix("task-1/fix-1", 9))
				in.Stale["task-1/code-check"] = true
				in.Stale["task-1/review"] = true
			},
			wantReady: "task-1/fix-1",
			wantInput: "/reports/task-1__review.md",
		},
		{
			name:  "stale code check fail with no lost fix re-checks",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 1, Phase: string(PhaseFixing)})
				put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusFail, 6))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/code-check",
		},
		{
			name:  "archived fix older than stale code check fail re-checks",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 1, Phase: string(PhaseFixing)})
				put(in, staleFix("task-1/fix-1", 4), rec("task-1/implement", model.StatusDone, 5),
					rec("task-1/code-check", model.StatusFail, 6))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/code-check",
		},
		{
			name:  "stale code check pass with current review fail and no lost fix re-checks",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 1, FailedAtTier: 1, Phase: string(PhaseFixing)})
				put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6),
					rec("task-1/review", model.StatusFail, 7))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/code-check",
		},
		{
			name:  "archived stale fix with live record of same step does not count as lost",
			phase: PhaseFixing,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 2, Phase: string(PhaseFixing)})
				put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/fix-1", model.StatusDone, 7),
					rec("task-1/code-check", model.StatusFail, 8), staleFix("task-1/fix-1", 9))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/code-check",
		},
		{
			name:  "cap-hit consultant lost after stale code check fail re-emits consultant",
			phase: PhaseConsulting,
			mutate: func(in *Input) {
				setItem(in, "1", state.ItemState{Rounds: 6, Phase: string(PhaseConsulting)})
				cc := rec("task-1/code-check", model.StatusFail, 6)
				cc.JobID = "j1"
				put(in, rec("task-1/implement", model.StatusDone, 5), cc,
					staleFix("task-1/consultant", 8), rec(ChaseStep("task-1/consultant"), model.StatusStopped, 8))
				in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
				in.Stale["task-1/code-check"] = true
			},
			wantReady: "task-1/consultant",
			wantInput: "/jobs/j1.log",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			c := writerCtx(in, stateMainExecuting)
			c.schedule()
			if got := rawIDs(c.ready); !slices.Equal(got, []string{tc.wantReady}) {
				t.Fatalf("ready = %v, want [%s] (waiting %v)", got, tc.wantReady, c.waiting)
			}
			if tc.wantInput != "" && !slices.Equal(c.ready[0].Inputs, []string{tc.wantInput}) {
				t.Errorf("inputs = %v, want [%s]", c.ready[0].Inputs, tc.wantInput)
			}
			if got := storedPhase(in, "1"); got != tc.phase {
				t.Errorf("phase = %q, want %q", got, tc.phase)
			}
		})
	}
}

// TestDispatchOrderHeldDispatchStaysGated: a leaf whose dispatch moved it to
// implementing while a question held its step has no work yet, so a later
// pass still gates it: once another leaf took the shared file, it waits.
func TestDispatchOrderHeldDispatchStaysGated(t *testing.T) {
	in := baseInput()
	in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "a.go"))
	q := running("human/q", model.StepKindHuman)
	q.Blocks = []string{"1"}
	put(&in, q)
	c := writerCtx(in, stateMainExecuting, statePlanApproved)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-2/implement"}; !slices.Equal(got, want) {
		t.Fatalf("pass 1: ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if want := []string{"task-1/implement: waits for human/q"}; !slices.Equal(c.waiting, want) {
		t.Errorf("pass 1: waiting = %v, want %v", c.waiting, want)
	}
	if got := storedPhase(in, "1"); got != PhaseImplementing {
		t.Errorf("pass 1: phase of 1 = %q, want implementing", got)
	}

	delete(in.Run.Steps, "human/q")
	put(&in, running("task-2/implement", model.StepKindAgent))
	c = writerCtx(in, stateMainExecuting, statePlanApproved)
	c.schedule()
	if len(c.ready) != 0 {
		t.Fatalf("pass 2: ready = %v, want none", rawIDs(c.ready))
	}
	if want := []string{"task-1: waits for task-2 (file a.go in scope)", "task-2/implement: running"}; !slices.Equal(c.waiting, want) {
		t.Errorf("pass 2: waiting = %v, want %v", c.waiting, want)
	}
}

// TestWriterActivityKeptReplanRunsChecks: a replan that kept the plan sends
// a leaf with a finished writer back to pending; it dispatches and the
// checking phase's activity emits its checks.
func TestWriterActivityKeptReplanRunsChecks(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{Phase: string(PhasePending)})
	put(&in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/replan", model.StatusReplanned, 6))
	c := writerCtx(in, stateMainExecuting)
	c.schedule()
	if got := rawIDs(c.ready); !slices.Equal(got, []string{"task-1/code-check"}) {
		t.Fatalf("ready = %v, want the code check (waiting %v)", got, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseImplementing {
		t.Errorf("phase = %q, want implementing", got)
	}
}

// TestReplannedLeafWaitsForPlanReview: a replan archived the leaf's writer
// records and sent it back to pending with its BaseTree kept (W1-b). Its next
// implement is a fresh dispatch, so while the plan is under review it waits
// with the plan-review line (D23, S17.7); a leaf with a live writer record
// keeps running. Once the plan is approved, the replanned leaf dispatches.
func TestReplannedLeafWaitsForPlanReview(t *testing.T) {
	in := baseInput()
	in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
	setItem(&in, "1", state.ItemState{Phase: string(PhasePending), BaseTree: "tree-1"})
	setItem(&in, "2", state.ItemState{Phase: string(PhasePending)})
	old := rec("task-1/implement", model.StatusDone, 5)
	old.ID = "task-1/implement@r1"
	put(&in, old, rec("task-2/implement", model.StatusBlockedReasoning, 5))

	c := writerCtx(in, stateMainExecuting, statePlanReviewing, statePlanAgent)
	if c.liveWriter("1") || !c.liveWriter("2") {
		t.Fatalf("liveWriter(1), liveWriter(2) = %v, %v, want false, true", c.liveWriter("1"), c.liveWriter("2"))
	}
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-2/implement"}; !slices.Equal(got, want) {
		t.Fatalf("ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if want := []string{"task-1: waits for the plan review"}; !slices.Equal(c.waiting, want) {
		t.Errorf("waiting = %v, want %v", c.waiting, want)
	}
	if got := storedPhase(in, "1"); got != PhasePending {
		t.Errorf("phase of 1 = %q, want pending", got)
	}
	if got := storedPhase(in, "2"); got != PhaseImplementing {
		t.Errorf("phase of 2 = %q, want implementing", got)
	}

	c = writerCtx(in, stateMainExecuting, statePlanApproved)
	c.schedule()
	if got, want := rawIDs(c.ready), []string{"task-1/implement", "task-2/implement"}; !slices.Equal(got, want) {
		t.Fatalf("approved: ready = %v, want %v (waiting %v)", got, want, c.waiting)
	}
	if got := storedPhase(in, "1"); got != PhaseImplementing {
		t.Errorf("approved: phase of 1 = %q, want implementing", got)
	}
}

// A kernel error from a condition event reaches the ledger as a note:
// a stored phase the item chart does not know makes the step fail.
func TestFireItemEventKeepsKernelNote(t *testing.T) {
	in := baseInput()
	in.Plan = mkPlan(leaf("1", "a.go"))
	setItem(&in, "1", state.ItemState{Phase: "bogus"})
	c := writerCtx(in, stateMainExecuting)
	c.fireItemEvent("1", in.Plan.Tasks["1"], EvStepLost, itemFacts{})
	var notes []string
	for _, e := range c.effects {
		if e.Kind == RunEffectLedger && e.Event.Kind == state.KindNote {
			notes = append(notes, e.Event.Text)
		}
	}
	if len(notes) != 1 || notes[0] == "" {
		t.Fatalf("note effects = %v, want the kernel error", notes)
	}
}

// A leaf that hits its cap again after a human answered asks the human once
// more, and waits while that question is open (S17.7, needs-human): it does
// not go back to the consultant.
func TestCapAgainWaitsForTheOpenHumanQuestion(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{Tier: 1, BaseTree: "t0"})
	human := rec("human/consultant-1", model.StatusAnswered, 30)
	human.Kind = model.StepKindHuman
	put(&in, rec("task-1/consultant", model.StatusNeedsHuman, 20), human,
		rec("task-1/implement", model.StatusBlockedDesign, 40))
	if d := Decide(in); !slices.Equal(ids(d.Ready), []string{"human/consultant-1"}) {
		t.Fatalf("after the second cap hit: ready %v, waiting %v", ids(d.Ready), d.Waiting)
	}
	put(&in, running("human/consultant-1", model.StepKindHuman))
	d := Decide(in)
	if len(d.Ready) > 0 || !slices.Contains(d.Waiting, "human/consultant-1: waiting for answer") {
		t.Fatalf("while the question is open: ready %v, waiting %v", ids(d.Ready), d.Waiting)
	}
}
