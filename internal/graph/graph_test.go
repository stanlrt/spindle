package graph

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

func TestStartTier(t *testing.T) {
	mk := func(adv bool, start map[model.RiskTag]string, tags ...model.RiskTag) int {
		cfg := testCfg()
		cfg.Capabilities.Advisor = adv
		cfg.Escalation.Start = start
		return StartTier(cfg, &plan.Task{Files: []string{"a.go"}, Risk: tags})
	}
	tests := []struct {
		name string
		got  int
		want int
	}{
		{"no tags", mk(true, nil), 0},
		{"unlisted tag", mk(true, nil, model.RiskSecurity), 1},
		{"tag mapped to top rung", mk(true, map[model.RiskTag]string{model.RiskSecurity: "strong"}, model.RiskSecurity), 3},
		{"two tags take the higher", mk(true, map[model.RiskTag]string{model.RiskSecurity: "strong", model.RiskConcurrency: "mid"}, model.RiskConcurrency, model.RiskSecurity), 3},
		{"mapped rung absent from ladder", mk(false, map[model.RiskTag]string{model.RiskSecurity: "advisor"}, model.RiskSecurity), 1},
		{"mapped to base", mk(true, map[model.RiskTag]string{model.RiskSecurity: "fast"}, model.RiskSecurity), 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("StartTier = %d, want %d", tc.got, tc.want)
			}
		})
	}
	t.Run("one-rung ladder", func(t *testing.T) {
		cfg := testCfg()
		c := cfg.Roles["implementer"]
		c.EscalateTo = []string{}
		cfg.Roles["implementer"] = c
		if got := StartTier(cfg, &plan.Task{Risk: []model.RiskTag{model.RiskSecurity}}); got != 0 {
			t.Errorf("StartTier = %d, want 0", got)
		}
	})
}

func TestDecideFront(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		ready  []string
		check  func(*testing.T, Decision)
	}{
		{"no size-check", func(in *Input) { delete(in.Run.Steps, "size-check") }, []string{"size-check"}, func(t *testing.T, d Decision) {
			if a := find(t, d, "size-check"); a.Auto != "size-check" || a.Step.Kind != model.StepKindAuto {
				t.Errorf("action = %+v", a)
			}
		}},
		{"quick verdict fails", func(in *Input) {
			in.Run.Mode = "quick"
			in.QuickCheck = &sizecheck.Verdict{Reasons: []string{"files 5 > 3", "produces declared"}}
		}, []string{"task-1/replan"}, func(t *testing.T, d Decision) {
			s := find(t, d, "task-1/replan").Step
			if s.Kind != model.StepKindAgent || s.Role != model.RoleController || s.Reason != "files 5 > 3; produces declared" || !slices.Equal(s.Statuses, []model.Status{model.StatusReplanned}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"plan mode failing leaves only", func(in *Input) {
			in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"), leaf("3", "c.go"))
			in.LeafChecks = map[model.TaskID]sizecheck.Verdict{
				"1": {OK: true}, "2": {Reasons: []string{"files 4 > 3"}}, "3": {Reasons: []string{"no test"}},
			}
		}, []string{"task-2/replan", "task-3/replan"}, nil},
		{"no plan review", func(in *Input) { delete(in.Run.Steps, "plan-review") }, []string{"plan-review"}, func(t *testing.T, d Decision) {
			s := find(t, d, "plan-review").Step
			if s.Role != model.RolePlanReviewer || s.Template != "plan-reviewer" || s.Model != "opus" || s.Kind != model.StepKindAgent ||
				!slices.Equal(s.Statuses, []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}) {
				t.Errorf("step = %+v", s)
			}
			if !s.Deadline.Equal(at(150)) {
				t.Errorf("deadline = %v, want now+30m", s.Deadline)
			}
		}},
		{"fixed once reruns", func(in *Input) { put(in, rec("plan-review", model.StatusFixed, 1)) }, []string{"plan-review"}, nil},
		{"fixed twice passes", func(in *Input) {
			put(in, rec("plan-review", model.StatusFixed, 1))
			in.Run.PlanReviews = 2
		}, []string{"task-1/implement"}, nil},
		{"plan review needs human", func(in *Input) { put(in, rec("plan-review", model.StatusNeedsHuman, 1)) }, []string{"human/plan-review"}, nil},
		{"plan review needs human answered", func(in *Input) {
			put(in, rec("plan-review", model.StatusNeedsHuman, 1), rec("human/plan-review", model.StatusAnswered, 3))
		}, []string{"task-1/implement"}, nil},
		{"no batches", func(in *Input) { delete(in.Run.Steps, "batches") }, []string{"batches"}, func(t *testing.T, d Decision) {
			if find(t, d, "batches").Auto != "batches" {
				t.Error("batches is not auto")
			}
		}},
		{"plan errors stop everything", func(in *Input) {
			in.PlanErrors = []error{&plan.Problem{Msg: "cycle"}, &plan.Problem{Msg: "bad file"}}
			delete(in.Run.Steps, "size-check")
		}, []string{"human/plan-errors"}, func(t *testing.T, d Decision) {
			s := find(t, d, "human/plan-errors").Step
			if s.Kind != model.StepKindHuman || !strings.Contains(s.Reason, "cycle") || !strings.Contains(s.Reason, "bad file") ||
				!slices.Equal(s.Statuses, []model.Status{model.StatusAnswered}) {
				t.Errorf("step = %+v", s)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			d := Decide(in)
			if got := ids(d.Ready); !slices.Equal(got, tc.ready) {
				t.Fatalf("ready = %v, want %v (waiting %v)", got, tc.ready, d.Waiting)
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

func TestDecideLeaf(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Input)
		ready   []string
		waiting []string
		check   func(*testing.T, Decision)
	}{
		{"first implement at tier 0", func(in *Input) {}, []string{"task-1/implement"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "task-1/implement").Step
			if s.Role != model.RoleImplementer || s.Template != "implementer" || s.Model != "haiku" || s.Advisor || s.Task != "1" ||
				!slices.Equal(s.Statuses, []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext, model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"security leaf starts at rung 1", func(in *Input) { in.Plan.Tasks["1"].Risk = []model.RiskTag{model.RiskSecurity} }, []string{"task-1/implement"}, nil, func(t *testing.T, d Decision) {
			if s := find(t, d, "task-1/implement").Step; s.Model != "sonnet" || s.Advisor {
				t.Errorf("step = %+v", s)
			}
		}},
		{"security leaf with advisor starts on advisor rung", func(in *Input) {
			in.Cfg.Capabilities.Advisor = true
			in.Plan.Tasks["1"].Risk = []model.RiskTag{model.RiskSecurity}
		}, []string{"task-1/implement"}, nil, func(t *testing.T, d Decision) {
			if s := find(t, d, "task-1/implement").Step; s.Model != "haiku" || !s.Advisor {
				t.Errorf("advisor rung prints base model with Advisor: %+v", s)
			}
		}},
		{"implement running waits", func(in *Input) { put(in, running("task-1/implement", model.StepKindAgent)) }, nil, []string{"task-1/implement: running"}, nil},
		{"implement done runs code check", func(in *Input) { put(in, rec("task-1/implement", model.StatusDone, 5)) }, []string{"task-1/code-check"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "task-1/code-check").Step
			if s.Kind != model.StepKindCommand || s.Run != "spindle run --step task-1/code-check -- sh -c 'go test ./1/'" {
				t.Errorf("step = %+v", s)
			}
		}},
		{"test command is quote-escaped", func(in *Input) {
			in.Plan.Tasks["1"].Test = "echo 'hi'"
			put(in, rec("task-1/implement", model.StatusDoneWithConcerns, 5))
		}, []string{"task-1/code-check"}, nil, func(t *testing.T, d Decision) {
			if got := find(t, d, "task-1/code-check").Step.Run; got != `spindle run --step task-1/code-check -- sh -c 'echo '\''hi'\'''` {
				t.Errorf("run = %s", got)
			}
		}},
		{"code check pass runs review", func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6))
		}, []string{"task-1/review"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "task-1/review").Step
			if s.Role != model.RoleTaskReviewer || s.Template != "task-reviewer" || s.Model != "opus" ||
				!slices.Equal(s.Statuses, []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}) {
				t.Errorf("step = %+v", s)
			}
		}},
		{"code check fail makes a fix with the log", func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			cc := rec("task-1/code-check", model.StatusFail, 6)
			cc.JobID = "j1"
			put(in, rec("task-1/implement", model.StatusDone, 5), cc)
			in.Jobs = append(in.Jobs, jobAt("j1", "task-1/code-check"))
		}, []string{"task-1/fix-1"}, nil, func(t *testing.T, d Decision) {
			a := find(t, d, "task-1/fix-1")
			if a.Step.Role != model.RoleFixer || a.Step.Model != "haiku" || !slices.Equal(a.Inputs, []string{"/jobs/j1.log"}) {
				t.Errorf("action = %+v", a)
			}
		}},
		{"review pass commits", func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusPass, 7))
		}, []string{"task-1/commit"}, nil, func(t *testing.T, d Decision) {
			if a := find(t, d, "task-1/commit"); a.Auto != "commit" {
				t.Errorf("auto = %q", a.Auto)
			}
		}},
		{"review pass-minor commits", func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusPassMinor, 7))
		}, []string{"task-1/commit"}, nil, nil},
		{"stale review re-reviews", func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusPass, 7))
			in.Stale["task-1/review"] = true
		}, []string{"task-1/review"}, nil, nil},
		{"stale code check re-runs", func(in *Input) {
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusPass, 7))
			in.Stale["task-1/code-check"] = true
		}, []string{"task-1/code-check"}, nil, nil},
		{"review fail makes a fix with the report", func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1, FailedAtTier: 1})
			rv := rec("task-1/review", model.StatusFail, 7)
			rv.Report = "/reports/task-1__review.md"
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rv)
		}, []string{"task-1/fix-1"}, nil, func(t *testing.T, d Decision) {
			if a := find(t, d, "task-1/fix-1"); !slices.Equal(a.Inputs, []string{"/reports/task-1__review.md"}) {
				t.Errorf("inputs = %v", a.Inputs)
			}
		}},
		{"writer after the failed review supersedes it", func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6),
				rec("task-1/review", model.StatusFail, 7), rec("task-1/fix-1", model.StatusDone, 9))
		}, []string{"task-1/code-check"}, nil, nil},
		{"fix running waits", func(in *Input) {
			setItem(in, "1", state.ItemState{Rounds: 1})
			put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6),
				rec("task-1/review", model.StatusFail, 7), running("task-1/fix-1", model.StepKindAgent))
		}, nil, []string{"task-1/fix-1: running"}, nil},
		{"replan flag", func(in *Input) { setItem(in, "1", state.ItemState{Replan: "consultant"}) }, []string{"task-1/replan"}, nil, func(t *testing.T, d Decision) {
			if s := find(t, d, "task-1/replan").Step; s.Reason != "consultant" || s.Role != model.RoleController {
				t.Errorf("step = %+v", s)
			}
		}},
		{"committed leaf is terminal", func(in *Input) {
			in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
			in.Run.Batches = [][]model.TaskID{{"1"}, {"2"}}
			setItem(in, "1", state.ItemState{Committed: true})
			put(in, rec("task-1/review", model.StatusFail, 7))
		}, []string{"task-2/implement"}, nil, nil},
		{"a later batch does not wait for the earlier one", func(in *Input) {
			in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
			in.Run.Batches = [][]model.TaskID{{"1"}, {"2"}}
		}, []string{"task-1/implement", "task-2/implement"}, nil, nil},
		{"a batch runs its leaves together", func(in *Input) {
			in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
			in.Run.Batches = [][]model.TaskID{{"1", "2"}}
		}, []string{"task-1/implement", "task-2/implement"}, nil, nil},
		{"ready work hides waiting work", func(in *Input) {
			in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
			in.Run.Batches = [][]model.TaskID{{"1", "2"}}
			put(in, running("task-1/implement", model.StepKindAgent))
		}, []string{"task-2/implement"}, nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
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

// reviewed puts a leaf that failed its review at the given item state.
func reviewed(in *Input, it state.ItemState) {
	setItem(in, "1", it)
	put(in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusFail, 7))
}

func TestDecideFixRound(t *testing.T) {
	tests := []struct {
		name       string
		resumeCap  bool
		advisorCap bool
		item       state.ItemState
		want       string
		resume     string
		model      string
		advisor    bool
	}{
		{"round 1 resumes", true, false, state.ItemState{Rounds: 1, FailedAtTier: 1, LastWriter: "ag1"}, "task-1/fix-1", "ag1", "haiku", false},
		{"round 2 resumes (round 1 may have been a check failure)", true, false, state.ItemState{Rounds: 2, FailedAtTier: 1, LastWriter: "ag1"}, "task-1/fix-2", "ag1", "haiku", false},
		{"round 3 is fresh", true, false, state.ItemState{Rounds: 3, FailedAtTier: 1, LastWriter: "ag1"}, "task-1/fix-3", "", "haiku", false},
		{"fresh after escalation", true, false, state.ItemState{Tier: 1, Rounds: 2, LastWriter: "ag1", LastWriterTier: 0}, "task-1/fix-2", "", "sonnet", false},
		{"fresh without resume capability", false, false, state.ItemState{Rounds: 1, LastWriter: "ag1"}, "task-1/fix-1", "", "haiku", false},
		{"fresh without a known writer", true, false, state.ItemState{Rounds: 1}, "task-1/fix-1", "", "haiku", false},
		{"advisor rung prints base model", true, true, state.ItemState{Tier: 1, Rounds: 1, LastWriter: "ag1", LastWriterTier: 1}, "task-1/fix-1", "ag1", "haiku", true},
		{"round cap goes to consultant", true, false, state.ItemState{Rounds: 6}, "task-1/consultant", "", "opus", false},
		{"no rung left goes to consultant", true, false, state.ItemState{Tier: 3, Rounds: 2}, "task-1/consultant", "", "opus", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			in.Cfg.Capabilities.Resume = tc.resumeCap
			in.Cfg.Capabilities.Advisor = tc.advisorCap
			reviewed(&in, tc.item)
			d := Decide(in)
			s := find(t, d, tc.want).Step
			if len(d.Ready) != 1 {
				t.Errorf("ready = %v", ids(d.Ready))
			}
			if s.Resume != tc.resume || s.Model != tc.model || s.Advisor != tc.advisor {
				t.Errorf("step = %+v", s)
			}
			if strings.HasSuffix(tc.want, "consultant") {
				if s.Role != model.RolePlanConsultant || !slices.Equal(s.Statuses, []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}) {
					t.Errorf("consultant step = %+v", s)
				}
			} else if s.Role != model.RoleFixer {
				t.Errorf("role = %s", s.Role)
			}
		})
	}
}

func TestDecideWriterOutcomes(t *testing.T) {
	blocked := func(status model.Status, it state.ItemState) func(*Input) {
		return func(in *Input) {
			setItem(in, "1", it)
			put(in, rec("task-1/implement", status, 5))
		}
	}
	tests := []struct {
		name    string
		mutate  func(*Input)
		ready   string
		model   string
		reason  string
		inputs  []string
		advisor bool
	}{
		{"blocked-reasoning retries at the new tier", blocked(model.StatusBlockedReasoning, state.ItemState{Tier: 1}), "task-1/implement", "sonnet", "", nil, false},
		{"blocked-reasoning with no rung left", blocked(model.StatusBlockedReasoning, state.ItemState{Tier: 3}), "task-1/consultant", "opus", "", nil, false},
		{"blocked-design goes to the consultant", blocked(model.StatusBlockedDesign, state.ItemState{}), "task-1/consultant", "opus", "", nil, false},
		{"blocked-context adds context at the same tier", blocked(model.StatusBlockedContext, state.ItemState{ContextRounds: 1}), "task-1/implement", "haiku", "add context to brief", nil, false},
		{"needs-context too", blocked(model.StatusNeedsContext, state.ItemState{ContextRounds: 2}), "task-1/implement", "haiku", "add context to brief", nil, false},
		{"too many context rounds ask the human", blocked(model.StatusBlockedContext, state.ItemState{ContextRounds: 3}), "human/context-1", "", "", nil, false},
		{"context human answered", func(in *Input) {
			blocked(model.StatusBlockedContext, state.ItemState{ContextRounds: 3})(in)
			put(in, rec("human/context-1", model.StatusAnswered, 6))
		}, "task-1/implement", "haiku", "add context to brief", nil, false},
		{"consultant guidance restarts the writer with the report", func(in *Input) {
			blocked(model.StatusBlockedDesign, state.ItemState{})(in)
			c := rec("task-1/consultant", model.StatusGuidance, 6)
			c.Report = "/reports/c.md"
			put(in, c)
		}, "task-1/implement", "haiku", "", []string{"/reports/c.md"}, false},
		{"consultant needs-human asks the human", func(in *Input) {
			blocked(model.StatusBlockedDesign, state.ItemState{})(in)
			put(in, rec("task-1/consultant", model.StatusNeedsHuman, 6))
		}, "human/consultant-1", "", "", nil, false},
		{"consultant needs-human answered resumes work", func(in *Input) {
			blocked(model.StatusBlockedDesign, state.ItemState{})(in)
			c := rec("task-1/consultant", model.StatusNeedsHuman, 6)
			c.Report = "/reports/c.md"
			put(in, c, rec("human/consultant-1", model.StatusAnswered, 7))
		}, "task-1/implement", "haiku", "", []string{"/reports/c.md"}, false},
		{"old consultant result is superseded by a later writer", func(in *Input) {
			setItem(in, "1", state.ItemState{})
			put(in, rec("task-1/consultant", model.StatusGuidance, 4), rec("task-1/implement", model.StatusDone, 5))
		}, "task-1/code-check", "", "", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			d := Decide(in)
			a := find(t, d, tc.ready)
			if len(d.Ready) != 1 {
				t.Errorf("ready = %v", ids(d.Ready))
			}
			if a.Step.Model != tc.model || (a.Step.Reason != tc.reason && a.Step.Kind != model.StepKindHuman) || a.Step.Advisor != tc.advisor || !slices.Equal(a.Inputs, tc.inputs) {
				t.Errorf("action = %+v", a)
			}
		})
	}
}

func TestDecideParent(t *testing.T) {
	parentIn := func() Input {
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
	tests := []struct {
		name   string
		mutate func(*Input)
		ready  []string
		check  func(*testing.T, Decision)
	}{
		{"children done runs the integration check", func(in *Input) {}, []string{"parent-0/check"}, func(t *testing.T, d Decision) {
			if s := find(t, d, "parent-0/check").Step; s.Kind != model.StepKindCommand || s.Run != "spindle run --step parent-0/check -- sh -c 'go test ./...'" {
				t.Errorf("step = %+v", s)
			}
		}},
		{"a child still open blocks the check", func(in *Input) { setItem(in, "2", state.ItemState{}) }, []string{"task-2/implement"}, nil},
		{"check fail makes a parent fix over the children files", func(in *Input) { put(in, rec("parent-0/check", model.StatusFail, 20)) }, []string{"parent-0/fix-1"}, func(t *testing.T, d Decision) {
			a := find(t, d, "parent-0/fix-1")
			if a.Step.Role != model.RoleFixer || !slices.Equal(a.Scope, []string{"a.go", "b.go"}) {
				t.Errorf("action = %+v", a)
			}
		}},
		{"fix done re-checks", func(in *Input) {
			put(in, rec("parent-0/check", model.StatusFail, 20), rec("parent-0/fix-1", model.StatusDone, 22))
		}, []string{"parent-0/check"}, nil},
		{"re-check pass after a fix commits", func(in *Input) {
			put(in, rec("parent-0/fix-1", model.StatusDone, 22), rec("parent-0/check", model.StatusPass, 24))
		}, []string{"parent-0/commit"}, func(t *testing.T, d Decision) {
			if find(t, d, "parent-0/commit").Auto != "commit" {
				t.Error("not auto commit")
			}
		}},
		{"parent commit done reaches the final stage", func(in *Input) {
			put(in, rec("parent-0/fix-1", model.StatusDone, 22), rec("parent-0/check", model.StatusPass, 24), rec("parent-0/commit", model.StatusDone, 25))
		}, []string{"final/refactor", "final/review"}, nil},
		{"first-time pass needs no commit", func(in *Input) { put(in, rec("parent-0/check", model.StatusPass, 20)) }, []string{"final/refactor", "final/review"}, nil},
		{"stale parent check re-runs", func(in *Input) {
			put(in, rec("parent-0/check", model.StatusPass, 20))
			in.Stale["parent-0/check"] = true
		}, []string{"parent-0/check"}, nil},
		{"too many parent fixes ask the human", func(in *Input) {
			for i := 1; i <= 5; i++ {
				put(in, rec("parent-0/fix-"+string(rune('0'+i)), model.StatusDone, 20+i))
			}
			put(in, rec("parent-0/check", model.StatusFail, 30))
		}, []string{"human/parent-0"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := parentIn()
			tc.mutate(&in)
			d := Decide(in)
			if got := ids(d.Ready); !slices.Equal(got, tc.ready) {
				t.Fatalf("ready = %v, want %v (waiting %v)", got, tc.ready, d.Waiting)
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

func TestDecideFinal(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Input)
		ready   []string
		waiting []string
		check   func(*testing.T, Decision)
	}{
		{"review and refactor ready together", func(in *Input) {}, []string{"final/refactor", "final/review"}, nil, func(t *testing.T, d Decision) {
			r := find(t, d, "final/review").Step
			f := find(t, d, "final/refactor").Step
			if r.Role != model.RoleFinalReviewer || r.Template != "final-reviewer" || f.Role != model.RoleRefactorReviewer || f.Template != "refactor-reviewer" {
				t.Errorf("review %+v refactor %+v", r, f)
			}
		}},
		{"docs-only branch has no refactor", func(in *Input) { in.BranchClasses = map[string][]string{pathclass.Docs: {"README.md"}} }, []string{"final/review"}, nil, nil},
		{"quick mode has no final review", func(in *Input) { in.Run.Mode = "quick" }, []string{"final/refactor"}, nil, nil},
		{"quick docs-only skips both and goes to gates", func(in *Input) {
			in.Run.Mode = "quick"
			in.BranchClasses = map[string][]string{pathclass.Docs: {"README.md"}}
		}, []string{"gate/lint"}, nil, nil},
		{"review running waits", func(in *Input) {
			put(in, running("final/review", model.StepKindAgent), rec("final/refactor", model.StatusPass, 20))
		}, nil, []string{"final/review: running"}, nil},
		{"fail triggers a wave over all failed reports", func(in *Input) {
			a := rec("final/review", model.StatusFail, 20)
			a.Report = "/r/a.md"
			b := rec("final/refactor", model.StatusFail, 20)
			b.Report = "/r/b.md"
			put(in, a, b)
		}, []string{"final/fix-1"}, nil, func(t *testing.T, d Decision) {
			a := find(t, d, "final/fix-1")
			if a.Step.Role != model.RoleFixer || a.Step.Model != "haiku" || a.Step.Advisor || !slices.Equal(a.Inputs, []string{"/r/a.md", "/r/b.md"}) {
				t.Errorf("action = %+v", a)
			}
		}},
		{"a review still to run holds the wave", func(in *Input) {
			put(in, rec("final/review", model.StatusFail, 20))
		}, []string{"final/refactor"}, nil, nil},
		{"open minors trigger a wave once reviews pass", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor")
			in.Run.MinorFindings = []string{"/r/m1.md", "/r/m2.md"}
		}, []string{"final/fix-1"}, nil, func(t *testing.T, d Decision) {
			if a := find(t, d, "final/fix-1"); !slices.Equal(a.Inputs, []string{"/r/m1.md", "/r/m2.md"}) {
				t.Errorf("inputs = %v", a.Inputs)
			}
		}},
		{"wave cap asks the human", func(in *Input) {
			put(in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20))
			in.Run.FixWaves = 3
			put(in, rec("final/fix-3", model.StatusDone, 10))
		}, []string{"human/fix-waves"}, nil, nil},
		{"wave below the cap still runs", func(in *Input) {
			put(in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20))
			in.Run.FixWaves = 2
			put(in, rec("final/fix-2", model.StatusDone, 10))
		}, []string{"final/fix-3"}, nil, nil},
		{"after a wave the failed review re-runs", func(in *Input) {
			in.Run.FixWaves = 1
			put(in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20), rec("final/fix-1", model.StatusDone, 25))
		}, []string{"final/review"}, nil, nil},
		{"after a wave a stale pass re-runs, no commit yet", func(in *Input) {
			in.Run.FixWaves = 1
			allPass(in, 20, "final/review", "final/refactor")
			put(in, rec("final/fix-1", model.StatusDone, 25))
			in.Stale["final/review"] = true
		}, []string{"final/review"}, nil, nil},
		{"after a wave passing reviews commit it", func(in *Input) {
			in.Run.FixWaves = 1
			allPass(in, 26, "final/review", "final/refactor")
			put(in, rec("final/fix-1", model.StatusDone, 25))
		}, []string{"final/commit-1"}, nil, func(t *testing.T, d Decision) {
			if find(t, d, "final/commit-1").Auto != "commit" {
				t.Error("not auto commit")
			}
		}},
		{"pass-minor then one wave clears minors and reaches gates", func(in *Input) {
			in.Run.FixWaves = 1
			in.Run.MinorFindings = nil
			allPass(in, 26, "final/review", "final/refactor")
			put(in, rec("final/fix-1", model.StatusDone, 25), rec("final/commit-1", model.StatusDone, 27))
		}, []string{"gate/lint", "gate/unit"}, nil, func(t *testing.T, d Decision) {
			g := find(t, d, "gate/unit").Step
			if g.Kind != model.StepKindCommand || g.Run != "spindle run --step gate/unit -- sh -c 'go test ./...'" {
				t.Errorf("gate = %+v", g)
			}
		}},
		{"gates absent while a review is stale", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor")
			in.Stale["final/review"] = true
		}, []string{"final/review"}, nil, nil},
		{"gates absent while minors are open", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor")
			in.Run.MinorFindings = []string{"/r/m.md"}
		}, []string{"final/fix-1"}, nil, nil},
		{"gates only for classes in the diff", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor")
			in.BranchClasses = map[string][]string{"ui": {"a.tsx"}}
		}, []string{"gate/lint"}, nil, nil},
		{"gate fail makes a wave with the log once gates settle", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint")
			g := rec("gate/unit", model.StatusFail, 21)
			g.JobID = "j9"
			put(in, g)
			in.Jobs = []jobs.Job{jobAt("j9", "gate/unit")}
		}, []string{"final/fix-1"}, nil, func(t *testing.T, d Decision) {
			if a := find(t, d, "final/fix-1"); !slices.Equal(a.Inputs, []string{"/jobs/j9.log"}) {
				t.Errorf("inputs = %v", a.Inputs)
			}
		}},
		{"a gate still running holds the wave", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor")
			put(in, rec("gate/unit", model.StatusFail, 21))
			in.Jobs = []jobs.Job{jobAt("j2", "gate/lint")}
			in.JobAlive["j2"] = true
			in.JobState["j2"] = "running"
		}, nil, []string{"gate/lint: job j2 running"}, nil},
		{"failed gate after a later wave re-runs", func(in *Input) {
			in.Run.FixWaves = 1
			allPass(in, 30, "final/review", "final/refactor", "gate/lint")
			put(in, rec("gate/unit", model.StatusFail, 21), rec("final/fix-1", model.StatusDone, 25), rec("final/commit-1", model.StatusDone, 31))
		}, []string{"gate/unit"}, nil, nil},
		{"everything green finishes", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
		}, []string{"finish"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "finish").Step
			if s.Kind != model.StepKindFinish || !slices.Equal(s.Statuses, []model.Status{model.StatusMerged, model.StatusAbandoned}) {
				t.Errorf("finish = %+v", s)
			}
		}},
		{"a running step of a dropped task holds finish", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			r := running("task-9/implement", model.StepKindAgent)
			r.Deadline = at(180)
			put(in, r)
		}, nil, []string{"task-9/implement: running"}, nil},
		{"a running step of a dropped task with no deadline is chased at once", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			r := running("task-9/implement", model.StepKindAgent)
			r.Task = "9"
			put(in, r)
		}, []string{"chase/task-9/implement"}, nil, func(t *testing.T, d Decision) {
			s := find(t, d, "chase/task-9/implement").Step
			if s.Kind != model.StepKindControl || !slices.Equal(s.Statuses, stoppedOrAnswered) || s.Reason != "the plan no longer has the task of task-9/implement; stop its agent" {
				t.Errorf("chase = %+v", s)
			}
		}},
		{"the chase of a running step holds finish", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			r := running("task-9/implement", model.StepKindAgent)
			r.Deadline = at(60)
			put(in, r)
		}, []string{"chase/task-9/implement"}, nil, nil},
		{"an open question does not hold finish", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			put(in, running("human/q1", model.StepKindHuman))
		}, []string{"finish"}, nil, nil},
		{"dirty tree blocks finish", func(in *Input) {
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			in.DirtyPaths = []string{"x.go", "y.go"}
		}, []string{"human/stuck"}, nil, func(t *testing.T, d Decision) {
			// The fuzz oracle parses this suffix (uncommittedMarker,
			// internal/fuzz/oracle/knownfail.go): rewording it breaks
			// known-failing masking.
			if r := find(t, d, "human/stuck").Step.Reason; !strings.HasSuffix(r, "uncommitted paths: x.go, y.go") {
				t.Errorf("reason = %q; want suffix %q", r, "uncommitted paths: x.go, y.go")
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := finalInput()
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

func TestDecideDone(t *testing.T) {
	in := finalInput()
	now := at(100)
	in.Run.Finished = &now
	if d := Decide(in); !d.Done || len(d.Ready) != 0 {
		t.Errorf("decision = %+v", d)
	}
	in = finalInput()
	allPass(&in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
	put(&in, rec("finish", model.StatusMerged, 30))
	if d := Decide(in); !d.Done {
		t.Errorf("decision = %+v", d)
	}
}

func TestDecideNeverEmpty(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{})
	put(&in, rec("task-1/implement", model.StatusPass, 5)) // not a writer status
	d := Decide(in)
	if d.Done || len(d.Ready) != 1 || d.Ready[0].Step.ID != "human/stuck" || d.Ready[0].Step.Kind != model.StepKindHuman || d.Ready[0].Step.Reason == "" {
		t.Errorf("decision = %+v", d)
	}
}

func TestDecidePhase(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		want   RunPhase
	}{
		{"plan errors", func(in *Input) { in.PlanErrors = []error{errors.New("bad plan")} }, RunPlanning},
		{"missing plan", func(in *Input) { in.Plan = nil }, RunPlanning},
		{"size check pending", func(in *Input) { delete(in.Run.Steps, "size-check") }, RunPlanning},
		{"plan review pending", func(in *Input) { delete(in.Run.Steps, "plan-review") }, RunPlanning},
		{"batches pending", func(in *Input) { delete(in.Run.Steps, "batches") }, RunPlanning},
		{"tasks open", func(in *Input) {}, RunTasks},
		{"final reviews", func(in *Input) { *in = finalInput() }, RunFinal},
		{"final wave running", func(in *Input) {
			*in = finalInput()
			put(in, running("final/fix-1", model.StepKindAgent))
		}, RunFinal},
		{"gates", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor")
		}, RunGates},
		{"failed gate", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor", "gate/lint")
			g := rec("gate/unit", model.StatusFail, 20)
			g.JobID = "j1"
			put(in, g)
			in.Jobs = []jobs.Job{jobAt("j1", "gate/unit")}
		}, RunGates},
		{"gate wave running stays in gates", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor", "gate/lint")
			put(in, rec("gate/unit", model.StatusFail, 20), running("final/fix-1", model.StepKindAgent))
		}, RunGates},
		{"finishing", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
		}, RunFinishing},
		{"dirty tree is still finishing", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			in.DirtyPaths = []string{"x.go"}
		}, RunFinishing},
		{"finished", func(in *Input) {
			*in = finalInput()
			allPass(in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
			put(in, rec("finish", model.StatusMerged, 30))
		}, RunFinished},
		{"control steps do not move the phase", func(in *Input) {
			in.Jobs = []jobs.Job{jobAt("j1", "gate/x")}
			in.JobAlive["j1"], in.JobState["j1"] = true, "deadline missed"
		}, RunTasks},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			if got := Decide(in).Phase; got != tc.want {
				t.Errorf("phase = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDecideProgress(t *testing.T) {
	in := baseInput()
	in.Run.Steps = map[string]*state.StepRecord{}
	if got := Decide(in).Progress; got != (Progress{0, 10}) {
		t.Errorf("fresh plan: %+v, want {0 10}", got)
	}
	put(&in, rec("size-check", model.StatusDone, 0), rec("plan-review", model.StatusPass, 1), rec("batches", model.StatusDone, 2))
	if got := Decide(in).Progress; got != (Progress{3, 10}) {
		t.Errorf("front done: %+v, want {3 10}", got)
	}
	put(&in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6))
	if got := Decide(in).Progress; got != (Progress{5, 10}) {
		t.Errorf("implement and check done: %+v, want {5 10}", got)
	}
	// A later writer supersedes the check: a fix round is not a unit.
	put(&in, rec("task-1/fix-1", model.StatusDone, 8))
	if got := Decide(in).Progress; got != (Progress{4, 10}) {
		t.Errorf("superseded check: %+v, want {4 10}", got)
	}
	in.Stale["task-1/implement"] = true
	if got := Decide(in).Progress; got.Done != 3 {
		t.Errorf("stale implement counts: %+v", got)
	}

	in = finalInput() // committed leaf, a backend branch: refactor review and two gates appear
	if got := Decide(in).Progress; got != (Progress{7, 12}) {
		t.Errorf("after commit: %+v, want {7 12}", got)
	}
	in.BranchClasses = nil
	if got := Decide(in).Progress; got != (Progress{7, 10}) {
		t.Errorf("no classes yet: %+v, want {7 10}", got)
	}
	in = finalInput()
	allPass(&in, 20, "final/review", "final/refactor", "gate/lint", "gate/unit")
	if got := Decide(in).Progress; got != (Progress{11, 12}) {
		t.Errorf("before finish: %+v, want {11 12}", got)
	}
	put(&in, rec("finish", model.StatusMerged, 30))
	if got := Decide(in).Progress; got != (Progress{12, 12}) {
		t.Errorf("at finish: %+v, want {12 12}", got)
	}
}

func TestDecideProgressParentAndQuick(t *testing.T) {
	in := baseInput()
	parent := &plan.Task{ID: "p", Children: []model.TaskID{"1"}, IntegrationTest: "go test ./..."}
	child := leaf("1", "a.go")
	child.Parent = "p"
	in.Plan = mkPlan(parent, child)
	// 3 front + 4 leaf + parent check + final/review + lint + finish
	if got := Decide(in).Progress; got.Total != 11 {
		t.Errorf("total = %d, want 11", got.Total)
	}
	in.Run.Mode = "quick"
	if got := Decide(in).Progress; got.Total != 10 {
		t.Errorf("quick total = %d, want 10 (no final/review)", got.Total)
	}
	setItem(&in, "1", state.ItemState{Committed: true})
	put(&in, rec("parent-p/check", model.StatusPass, 12))
	if got := Decide(in).Progress; got.Done != 8 {
		t.Errorf("done = %d, want 8", got.Done)
	}
}

func humanRunning(id string, blocks ...string) *state.StepRecord {
	r := running(id, model.StepKindHuman)
	r.Blocks = blocks
	r.Reason = "which way?"
	return r
}

func twoLeafInput() Input {
	in := baseInput()
	in.Plan = mkPlan(leaf("2", "b.go"), leaf("3", "c.go"))
	in.Run.Batches = [][]model.TaskID{{"2", "3"}}
	return in
}

func TestDecideQuestionBlocking(t *testing.T) {
	t.Run("blocked task is held while the other is ready", func(t *testing.T) {
		in := twoLeafInput()
		put(&in, humanRunning("human/q1", "2"))
		d := Decide(in)
		if got := ids(d.Ready); !slices.Equal(got, []string{"task-3/implement"}) {
			t.Fatalf("ready = %v", got)
		}
		in.Run.Items["3"] = &state.ItemState{Committed: true}
		d = Decide(in)
		want := []string{"human/q1: waiting for answer", "task-2/implement: waits for human/q1"}
		if len(d.Ready) != 0 || !slices.Equal(d.Waiting, want) {
			t.Errorf("ready = %v waiting = %v, want %v", ids(d.Ready), d.Waiting, want)
		}
	})
	t.Run("no Blocks holds nothing", func(t *testing.T) {
		in := twoLeafInput()
		put(&in, humanRunning("human/q1"))
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-2/implement", "task-3/implement"}) {
			t.Errorf("ready = %v", got)
		}
	})
	t.Run("a step id holds that step", func(t *testing.T) {
		in := twoLeafInput()
		put(&in, humanRunning("human/q1", "task-3/implement"))
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-2/implement"}) {
			t.Errorf("ready = %v", got)
		}
	})
	t.Run("an ancestor task holds its subtasks", func(t *testing.T) {
		in := baseInput()
		a, b := leaf("2.1", "a.go"), leaf("2.2", "b.go")
		a.Parent, b.Parent = "2", "2"
		in.Plan = mkPlan(&plan.Task{ID: "2", Children: []model.TaskID{"2.1", "2.2"}}, a, b, leaf("3", "c.go"))
		in.Run.Batches = [][]model.TaskID{{"2.1", "2.2", "3"}}
		put(&in, humanRunning("human/q1", "2"))
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-3/implement"}) {
			t.Errorf("ready = %v", got)
		}
	})
	t.Run("a pending question alone never yields stuck", func(t *testing.T) {
		in := baseInput()
		in.Run.Items["1"] = &state.ItemState{Committed: true}
		put(&in, humanRunning("human/q1", "finish"), rec("final/review", model.StatusPass, 20), rec("final/refactor", model.StatusPass, 20),
			rec("gate/lint", model.StatusPass, 20), rec("gate/unit", model.StatusPass, 20))
		in.BranchClasses = map[string][]string{"backend": {"a.go"}}
		d := Decide(in)
		if len(d.Ready) != 0 || len(d.Waiting) != 2 {
			t.Errorf("ready = %v waiting = %v", ids(d.Ready), d.Waiting)
		}
	})
	t.Run("a question never holds human or control steps", func(t *testing.T) {
		in := checkingInput()
		in.Jobs = []jobs.Job{jobAt("j1", "gate/x")}
		in.JobAlive["j1"], in.JobState["j1"] = true, "deadline missed"
		put(&in, humanRunning("human/q1", "1", "job-j1/chase"))
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"job-j1/chase"}) {
			t.Errorf("ready = %v", got)
		}
	})
}

func TestApplyFixerLadderClamp(t *testing.T) {
	cfg := testCfg()
	cfg.Roles["fixer"] = config.RoleChoice{Tier: "fast", EscalateTo: []string{"mid"}} // 2 rungs
	run := newRun(state.ItemState{Tier: 3})                                           // the implementer ladder (3 rungs) got it past the fixer ladder
	Apply(run, rec("task-1/review", model.StatusFail, 1), nil, cfg, nil)
	if it := run.Items["1"]; it.Tier != 1 || it.FailedAtTier != 1 || it.Rounds != 1 {
		t.Fatalf("after first failed review: %+v, want tier clamped to 1", *it)
	}
	in := baseInput()
	in.Cfg = cfg
	reviewed(&in, *run.Items["1"])
	s := find(t, Decide(in), "task-1/fix-1").Step
	if s.Model != "sonnet" || s.Role != model.RoleFixer {
		t.Errorf("fix step = %+v, want the fixer ladder's last rung", s)
	}
	// A second failed review on the last rung leaves no rung.
	Apply(run, rec("task-1/review", model.StatusFail, 2), nil, cfg, nil)
	in = baseInput()
	in.Cfg = cfg
	reviewed(&in, *run.Items["1"])
	if d := Decide(in); len(d.Ready) != 1 || d.Ready[0].Step.ID != "task-1/consultant" {
		t.Errorf("after failing on the last rung: ready = %v", ids(d.Ready))
	}
	// A failed code check on a clamped item still gets a fix round.
	run = newRun(state.ItemState{Tier: 3})
	Apply(run, rec("task-1/code-check", model.StatusFail, 1), nil, cfg, nil)
	if it := run.Items["1"]; it.Tier != 1 || it.Rounds != 1 {
		t.Errorf("after failed check: %+v", *it)
	}
}

func TestDecideRedGateWithoutLogNeverFinishes(t *testing.T) {
	for _, report := range []string{"", "/r/gate.md"} {
		in := finalInput()
		allPass(&in, 20, "final/review", "final/refactor", "gate/lint")
		g := rec("gate/unit", model.StatusFail, 20)
		g.JobID, g.Report = "gone", report
		put(&in, g)
		d := Decide(in)
		for _, a := range d.Ready {
			if a.Step.Kind == model.StepKindFinish {
				t.Fatalf("finish ready with a red gate: %v", ids(d.Ready))
			}
		}
		a := find(t, d, "final/fix-1")
		want := []string{"gate/unit"}
		if report != "" {
			want = []string{report}
		}
		if !slices.Equal(a.Inputs, want) || d.Phase != RunGates {
			t.Errorf("report %q: inputs = %v phase = %s, want %v gates", report, a.Inputs, d.Phase, want)
		}
		if report == "" && !strings.Contains(a.Step.Reason, "no log") {
			t.Errorf("reason = %q", a.Step.Reason)
		}
	}
}

func TestApplyFixerLadderClampUsesFiles(t *testing.T) {
	cfg := testCfg()
	cfg.RoleOverrides = []config.RoleOverride{{Paths: []string{"a.go"},
		Roles: map[string]config.RoleChoice{"fixer": {EscalateTo: []string{"mid"}}}}} // 2 rungs for a.go
	run := newRun(state.ItemState{Tier: 2})
	Apply(run, rec("task-1/review", model.StatusFail, 1), nil, cfg, []string{"a.go"})
	if it := run.Items["1"]; it.Tier != 1 {
		t.Fatalf("tier = %d, want clamped to the override's last rung 1", it.Tier)
	}
	in := baseInput()
	in.Cfg = cfg
	reviewed(&in, *run.Items["1"])
	if s := find(t, Decide(in), "task-1/fix-1").Step; s.Model != "sonnet" {
		t.Errorf("fix step = %+v", s)
	}
	// Files that match no override keep the default 3-rung ladder.
	run = newRun(state.ItemState{Tier: 2})
	Apply(run, rec("task-1/review", model.StatusFail, 1), nil, cfg, []string{"b.go"})
	if it := run.Items["1"]; it.Tier != 2 {
		t.Errorf("tier = %d, want 2", it.Tier)
	}
}

func TestResolvedModelOnWriterRungs(t *testing.T) {
	in := baseInput()
	in.Cfg.Capabilities.Advisor = true
	w := &walker{in: in}
	for _, tc := range []struct {
		tier    int
		model   string
		advisor bool
	}{{0, "haiku", false}, {1, "haiku", true}, {2, "sonnet", false}, {3, "opus", false}} {
		s := w.modelFor(model.Step{}, model.RoleImplementer, []string{"a.go"}, tc.tier)
		if s.Model != tc.model || s.Advisor != tc.advisor {
			t.Errorf("tier %d: model %q advisor %v, want %q %v", tc.tier, s.Model, s.Advisor, tc.model, tc.advisor)
		}
	}
}
