package graph

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

func TestApplyGuidanceResets(t *testing.T) {
	for _, tc := range []struct {
		r     *state.StepRecord
		phase ItemPhase
	}{
		{rec("task-1/consultant", model.StatusGuidance, 1), PhaseImplementing},
		{rec("human/consultant-1", model.StatusAnswered, 1), PhasePending},
	} {
		r := tc.r
		t.Run(r.ID, func(t *testing.T) {
			run := newRun(state.ItemState{Tier: 3, Rounds: 6, FailedAtTier: 1, ContextRounds: 1})
			r.Task = "1"
			run.Steps[r.ID] = r
			Apply(run, r, nil, testCfg(), nil)
			want := state.ItemState{Tier: 2, ContextRounds: 1, Phase: string(tc.phase)}
			if got := *run.Items["1"]; !reflect.DeepEqual(got, want) {
				t.Errorf("item = %+v, want %+v", got, want)
			}
		})
	}
}

func TestApplyRejectedPairViaPromote(t *testing.T) {
	run := newRun(state.ItemState{Replan: "x"})
	evs := Promote(run, "1", "again")
	if run.Items["1"].Replan != "x" || !slices.Equal(kinds(evs), []string{state.KindNote}) {
		t.Errorf("replanning item must reject promotion: %+v %v", run.Items["1"], kinds(evs))
	}
}

func TestDecideSecondCapHit(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		want   string
	}{
		{"first cap hit calls the consultant", func(in *Input) { reviewed(in, state.ItemState{Rounds: 6}) }, "task-1/consultant"},
		{"second cap hit after guidance asks the human", func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 6})
			put(in, rec("task-1/consultant", model.StatusGuidance, 4))
		}, "human/consultant-1"},
		{"no rung after guidance asks the human", func(in *Input) {
			setItem(in, "1", state.ItemState{Tier: 1})
			put(in, rec("task-1/consultant", model.StatusGuidance, 4), rec("task-1/implement", model.StatusBlockedReasoning, 5))
			in.Run.Items["1"].Tier = 3
		}, "human/consultant-1"},
		{"a further cap hit after a human answer asks the human again", func(in *Input) {
			reviewed(in, state.ItemState{Rounds: 6})
			put(in, rec("human/consultant-1", model.StatusAnswered, 4))
		}, "human/consultant-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			d := Decide(in)
			find(t, d, tc.want)
			if len(d.Ready) != 1 {
				t.Errorf("ready = %v", ids(d.Ready))
			}
		})
	}
}

func TestDecideHumanAnswerActsAsGuidance(t *testing.T) {
	in := baseInput()
	reviewed(&in, state.ItemState{Tier: 2})
	h := rec("human/consultant-1", model.StatusAnswered, 8)
	h.Report = "/answers/h.md"
	put(&in, h)
	a := find(t, Decide(in), "task-1/implement")
	if a.Step.Model != "opus" || !slices.Equal(a.Inputs, []string{"/answers/h.md"}) {
		t.Errorf("action = %+v", a)
	}
}

func TestDecideReplanArchive(t *testing.T) {
	t.Run("archived records are ignored", func(t *testing.T) {
		in := baseInput()
		setItem(&in, "1", state.ItemState{})
		put(&in, rec("task-1/implement@r1", model.StatusDone, 5), rec("task-1/code-check@r1", model.StatusPass, 6),
			rec("task-1/review@r1", model.StatusPass, 7), running("task-1/fix-1@r1", model.StepKindAgent),
			rec("final/fix-1@r1", model.StatusDone, 8))
		d := Decide(in)
		if got := ids(d.Ready); !slices.Equal(got, []string{"task-1/implement"}) {
			t.Errorf("ready = %v waiting %v", got, d.Waiting)
		}
	})
	t.Run("archived late agent step is not chased", func(t *testing.T) {
		in := baseInput()
		r := running("task-1/implement@r1", model.StepKindAgent)
		r.Deadline = at(1)
		put(&in, r)
		if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/implement"}) {
			t.Errorf("ready = %v", got)
		}
	})
	t.Run("consultant replan without the flag emits the replan step", func(t *testing.T) {
		in := baseInput()
		setItem(&in, "1", state.ItemState{})
		put(&in, rec("task-1/implement", model.StatusBlockedDesign, 5), rec("task-1/consultant", model.StatusReplan, 6))
		a := find(t, Decide(in), "task-1/replan")
		if a.Step.Reason != "consultant" {
			t.Errorf("step = %+v", a.Step)
		}
	})
}

func TestDecideReemitCarriesFindings(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{Tier: 1, Rounds: 1})
	rv := rec("task-1/review", model.StatusFail, 7)
	rv.Report = "/rv.md"
	fx := rec("task-1/fix-1", model.StatusBlockedReasoning, 9)
	fx.Report = "/fix1.md"
	fx.Inputs = []string{"/rv.md"}
	put(&in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rv, fx)
	a := find(t, Decide(in), "task-1/fix-1")
	if !slices.Equal(a.Inputs, []string{"/fix1.md", "/rv.md"}) || a.Step.Model != "sonnet" {
		t.Errorf("action = %+v", a)
	}
}

func TestDecideParentFixCarriesLog(t *testing.T) {
	pin := parentInputForFix()
	c := rec("parent-0/check", model.StatusFail, 20)
	c.JobID = "j5"
	put(&pin, c)
	pin.Jobs = append(pin.Jobs, jobAt("j5", "parent-0/check"))
	a := find(t, Decide(pin), "parent-0/fix-1")
	if !slices.Equal(a.Inputs, []string{"/jobs/j5.log"}) {
		t.Errorf("inputs = %v", a.Inputs)
	}
	put(&pin, running("parent-0/fix-1", model.StepKindAgent))
	if d := Decide(pin); len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"parent-0/fix-1: running"}) {
		t.Errorf("decision = %+v", d)
	}
}

func TestDecideRunningWaveHoldsFinalStage(t *testing.T) {
	t.Run("stale review", func(t *testing.T) {
		in := finalInput()
		allPass(&in, 20, "final/review", "final/refactor")
		in.Stale["final/review"] = true
		put(&in, running("final/fix-1", model.StepKindAgent))
		d := Decide(in)
		if len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"final/fix-1: running"}) {
			t.Errorf("decision = %+v", d)
		}
	})
	t.Run("stale gate during a gate wave", func(t *testing.T) {
		in := finalInput()
		allPass(&in, 20, "final/review", "final/refactor", "gate/lint")
		in.Stale["gate/lint"] = true
		put(&in, rec("gate/unit", model.StatusFail, 21), running("final/fix-1", model.StepKindAgent))
		d := Decide(in)
		if len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"final/fix-1: running"}) {
			t.Errorf("decision = %+v", d)
		}
	})
}

func TestDecideBlockedWave(t *testing.T) {
	in := finalInput()
	put(&in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20),
		rec("final/fix-1", model.StatusBlockedDesign, 25))
	d := Decide(in)
	if got := ids(d.Ready); !slices.Equal(got, []string{"human/fix-waves"}) {
		t.Fatalf("ready = %v", got)
	}
	put(&in, rec("human/fix-waves", model.StatusAnswered, 30))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/fix-1"}) {
		t.Errorf("after the answer ready = %v", got)
	}
}

func TestDecideStuckRunningIsWaiting(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{})
	put(&in, rec("task-1/implement", model.StatusPass, 5), running("human/stuck", model.StepKindHuman))
	d := Decide(in)
	if len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"human/stuck: waiting for answer"}) {
		t.Errorf("decision = %+v", d)
	}
}

// TestChainCheckFailRounds builds "round 1 was a code-check failure" from
// records through Apply, then resumes on round 2.
func TestChainCheckFailRounds(t *testing.T) {
	in := baseInput()
	in.Cfg.Capabilities.Resume = true
	setItem(&in, "1", state.ItemState{})
	step := func(r *state.StepRecord) {
		r.Task = "1"
		put(&in, r)
		Apply(in.Run, r, nil, in.Cfg, nil)
	}
	impl := rec("task-1/implement", model.StatusDone, 5)
	impl.AgentID = "ag1"
	step(impl)
	cc := rec("task-1/code-check", model.StatusFail, 6)
	cc.JobID = "j1"
	step(cc)
	in.Jobs = []jobs.Job{jobAt("j1", "task-1/code-check")}
	a := find(t, Decide(in), "task-1/fix-1")
	if a.Step.Resume != "ag1" {
		t.Fatalf("round 1 resume = %q", a.Step.Resume)
	}
	fx := rec("task-1/fix-1", model.StatusDone, 8)
	fx.AgentID = "ag1"
	fx.Inputs = a.Inputs
	step(fx)
	cc2 := rec("task-1/code-check", model.StatusFail, 9)
	cc2.JobID = "j1"
	step(cc2)
	if in.Run.Items["1"].Rounds != 2 {
		t.Fatalf("rounds = %d", in.Run.Items["1"].Rounds)
	}
	if a := find(t, Decide(in), "task-1/fix-2"); a.Step.Resume != "ag1" {
		t.Errorf("round 2 resume = %q", a.Step.Resume)
	}
}

// TestChainMinorWave runs pass-minor, one wave and the commit through Apply
// and reaches the gates.
func TestChainMinorWave(t *testing.T) {
	in := finalInput()
	fr := rec("final/review", model.StatusPassMinor, 20)
	fr.Report = "/r/final.md"
	put(&in, fr, rec("final/refactor", model.StatusPass, 20))
	Apply(in.Run, fr, minorReport(), in.Cfg, nil)
	a := find(t, Decide(in), "final/fix-1")
	if !slices.Equal(a.Inputs, []string{"/r/final.md"}) {
		t.Fatalf("inputs = %v", a.Inputs)
	}
	fx := rec("final/fix-1", model.StatusDone, 25)
	fx.Inputs = a.Inputs
	put(&in, fx)
	Apply(in.Run, fx, nil, in.Cfg, nil)
	if in.Run.FixWaves != 1 || len(in.Run.MinorFindings) != 0 {
		t.Fatalf("waves %d minors %v", in.Run.FixWaves, in.Run.MinorFindings)
	}
	for _, id := range []string{"final/review", "final/refactor"} {
		r := rec(id, model.StatusPass, 26)
		put(&in, r)
		Apply(in.Run, r, &report.Report{Status: model.StatusPass}, in.Cfg, nil)
	}
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/commit-1"}) {
		t.Fatalf("ready = %v", got)
	}
	put(&in, rec("final/commit-1", model.StatusDone, 27))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"gate/lint", "gate/unit"}) {
		t.Errorf("ready = %v", got)
	}
}

func parentInputForFix() Input {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1", "2"}, IntegrationTest: "go test ./..."}
	c1, c2 := leaf("1", "a.go"), leaf("2", "b.go")
	c1.Parent, c2.Parent = "0", "0"
	in.Plan = mkPlan(p, c1, c2)
	in.Run.Batches = [][]model.TaskID{{"1", "2"}}
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	return in
}

// TestCommitAfterFailedWaves: a wave whose re-review failed is not committed
// on its own; the commit after the last passing re-review is named after the
// latest wave and PendingWaves lists both waves.
func TestCommitAfterFailedWaves(t *testing.T) {
	in := finalInput()
	put(&in, rec("final/fix-1", model.StatusDone, 25), rec("final/fix-2", model.StatusDone, 30))
	in.Run.FixWaves = 2
	allPass(&in, 31, "final/review", "final/refactor")
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/commit-2"}) {
		t.Fatalf("ready = %v", got)
	}
	if got := PendingWaves(in.Run); !slices.Equal(got, []string{"final/fix-1", "final/fix-2"}) {
		t.Errorf("pending = %v", got)
	}
	put(&in, rec("final/commit-2", model.StatusDone, 33))
	if got := PendingWaves(in.Run); len(got) != 0 {
		t.Errorf("pending after commit = %v", got)
	}
}

// TestCommitAfterBlockedWave: a blocked wave's edits get a commit once the
// re-review passes, though FixWaves stays 0.
func TestCommitAfterBlockedWave(t *testing.T) {
	in := finalInput()
	put(&in, rec("final/fix-1", model.StatusBlockedContext, 25))
	allPass(&in, 26, "final/review", "final/refactor")
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/commit-1"}) {
		t.Fatalf("ready = %v", got)
	}
}

// TestCommitOnlyWavesSinceLastCommit: after commit-1, a later wave is the
// only pending one.
func TestCommitOnlyWavesSinceLastCommit(t *testing.T) {
	in := finalInput()
	put(&in, rec("final/fix-1", model.StatusDone, 25), rec("final/commit-1", model.StatusDone, 27), rec("final/fix-2", model.StatusDone, 35))
	in.Run.FixWaves = 2
	if got := PendingWaves(in.Run); !slices.Equal(got, []string{"final/fix-2"}) {
		t.Errorf("pending = %v", got)
	}
}
