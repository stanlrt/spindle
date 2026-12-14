package graph

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// capInput is a final stage that spent its fix waves with a failed review.
func capInput() Input {
	in := finalInput()
	in.Run.FixWaves = in.Cfg.Thresholds.MaxFixWaves
	put(&in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20),
		rec("final/fix-3", model.StatusDone, 15))
	return in
}

func TestFixWaveCapIsMaxFixWaves(t *testing.T) {
	in := finalInput()
	put(&in, rec("final/review", model.StatusFail, 20), rec("final/refactor", model.StatusPass, 20))
	in.Run.FixWaves = in.Cfg.Thresholds.MaxFixWaves - 1
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/fix-3"}) {
		t.Errorf("wave %d: ready = %v", in.Run.FixWaves+1, got)
	}
	in.Run.FixWaves = in.Cfg.Thresholds.MaxFixWaves
	in.Run.Chart = nil // a hand edit outside put and setItem (S17.10, D29)
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/fix-waves"}) {
		t.Errorf("past the cap: ready = %v", got)
	}
}

func TestAnsweredFixWavesGrantsOneMoreWave(t *testing.T) {
	in := capInput()
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/fix-waves"}) {
		t.Fatalf("ready = %v", got)
	}
	put(&in, rec("human/fix-waves", model.StatusAnswered, 30))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"final/fix-4"}) {
		t.Fatalf("after the answer ready = %v", got)
	}
	// The granted wave finished: the cap asks again.
	in.Run.FixWaves++
	put(&in, rec("final/fix-4", model.StatusDone, 40), rec("final/review", model.StatusFail, 45))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/fix-waves"}) {
		t.Errorf("after the granted wave ready = %v", got)
	}
}

func TestAcceptedFixWavesMovesMinorsToLedger(t *testing.T) {
	run := newRun(state.ItemState{})
	run.MinorFindings = []string{"/r/a.md", "/r/b.md"}
	h := rec("human/fix-waves", model.StatusAnswered, 5)
	h.Accept = true
	evs := Apply(run, h, nil, testCfg(), nil)
	if len(run.MinorFindings) != 0 {
		t.Errorf("minors = %v", run.MinorFindings)
	}
	if got := kinds(evs); !slices.Equal(got, []string{state.KindMinor, state.KindMinor}) || !strings.Contains(evs[0].Text, "accepted /r/a.md") {
		t.Errorf("events = %+v", evs)
	}
	run.MinorFindings = []string{"/r/c.md"}
	Apply(run, rec("human/fix-waves", model.StatusAnswered, 6), nil, testCfg(), nil)
	if len(run.MinorFindings) != 1 {
		t.Errorf("an answer without accept moved the minors: %v", run.MinorFindings)
	}
}

func parentRun() Input {
	in := baseInput()
	p := &plan.Task{ID: "0", Children: []model.TaskID{"1", "2"}, IntegrationTest: "go test ./..."}
	c1, c2 := leaf("1", "a.go"), leaf("2", "b.go")
	c1.Parent, c2.Parent = "0", "0"
	in.Plan = mkPlan(p, c1, c2)
	setItem(&in, "1", state.ItemState{Committed: true})
	setItem(&in, "2", state.ItemState{Committed: true})
	in.BranchClasses = map[string][]string{"backend": {"a.go"}}
	return in
}

func failingParent() Input {
	in := parentRun()
	for i := 1; i <= 5; i++ {
		put(&in, rec("parent-0/fix-"+string(rune('0'+i)), model.StatusDone, 20+i))
	}
	put(&in, rec("parent-0/check", model.StatusFail, 30))
	return in
}

func TestAnsweredParentGrantsOneMoreFix(t *testing.T) {
	in := failingParent()
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/parent-0"}) {
		t.Fatalf("ready = %v", got)
	}
	put(&in, rec("human/parent-0", model.StatusAnswered, 31))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"parent-0/fix-6"}) {
		t.Fatalf("after the answer ready = %v", got)
	}
	// The granted fix and a failing re-check: the cap asks again.
	put(&in, rec("parent-0/fix-6", model.StatusDone, 35), rec("parent-0/check", model.StatusFail, 36))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/parent-0"}) {
		t.Errorf("after the granted fix ready = %v", got)
	}
}

func TestAcceptedParentCheckContinues(t *testing.T) {
	in := failingParent()
	h := rec("human/parent-0", model.StatusAnswered, 31)
	h.Accept = true
	put(&in, h)
	got := ids(Decide(in).Ready)
	if !slices.Equal(got, []string{"final/refactor", "final/review"}) {
		t.Errorf("ready = %v", got)
	}
	evs := Apply(in.Run, h, nil, in.Cfg, nil)
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "parent-0") {
		t.Errorf("events = %+v", evs)
	}
}

func TestParentCheckNotRerunDuringFinalWave(t *testing.T) {
	in := parentRun()
	allPass(&in, 20, "parent-0/check", "final/review", "final/refactor")
	put(&in, rec("final/review", model.StatusFail, 21), running("final/fix-1", model.StepKindAgent))
	in.Stale["parent-0/check"] = true
	d := Decide(in)
	if len(d.Ready) != 0 || !slices.Equal(d.Waiting, []string{"final/fix-1: running"}) {
		t.Errorf("ready = %v waiting = %v", ids(d.Ready), d.Waiting)
	}
	if p := d.Progress; p.Done == 0 {
		t.Errorf("progress = %+v", p)
	}
	// Before the final stage a stale check still re-runs.
	in = parentRun()
	put(&in, rec("parent-0/check", model.StatusPass, 20))
	in.Stale["parent-0/check"] = true
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"parent-0/check"}) {
		t.Errorf("before final: ready = %v", got)
	}
}

func TestAutoFailureAsksTheHuman(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{})
	put(&in, rec("task-1/implement", model.StatusDone, 5), rec("task-1/code-check", model.StatusPass, 6), rec("task-1/review", model.StatusPass, 7))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/commit"}) {
		t.Fatalf("ready = %v", got)
	}
	in.Run.AutoFailures = map[string]string{"task-1/commit": "pre-commit hook rejected"}
	d := Decide(in)
	if got := ids(d.Ready); !slices.Equal(got, []string{"human/auto-task-1/commit"}) {
		t.Fatalf("ready = %v", got)
	}
	a := find(t, d, "human/auto-task-1/commit")
	if a.Step.Kind != model.StepKindHuman || !strings.Contains(a.Step.Reason, "pre-commit hook rejected") || a.Step.Task != "1" {
		t.Errorf("step = %+v", a.Step)
	}
	if d.Alert == nil || d.Alert.Kind != AlertNeedsYou {
		t.Errorf("alert = %+v", d.Alert)
	}
	// The human answers: the failure clears and the auto action runs again.
	h := rec("human/auto-task-1/commit", model.StatusAnswered, 9)
	put(&in, h)
	Apply(in.Run, h, nil, in.Cfg, nil)
	if len(in.Run.AutoFailures) != 0 {
		t.Errorf("failures = %v", in.Run.AutoFailures)
	}
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/commit"}) {
		t.Errorf("after the answer ready = %v", got)
	}
}

func TestBlockedDesignAfterGuidanceAsksTheHuman(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{})
	put(&in, rec("task-1/implement", model.StatusBlockedDesign, 5))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"task-1/consultant"}) {
		t.Fatalf("first block ready = %v", got)
	}
	put(&in, rec("task-1/consultant", model.StatusGuidance, 6), rec("task-1/implement", model.StatusBlockedDesign, 8))
	if got := ids(Decide(in).Ready); !slices.Equal(got, []string{"human/consultant-1"}) {
		t.Errorf("block after guidance ready = %v", got)
	}
}

func TestFindingsSkipResultsBeforeGuidance(t *testing.T) {
	in := baseInput()
	setItem(&in, "1", state.ItemState{})
	old := rec("task-1/review", model.StatusFail, 6)
	old.Report = "/r/old-review.md"
	wr := rec("task-1/implement", model.StatusBlockedReasoning, 9)
	wr.Report = "/r/impl.md"
	put(&in, rec("task-1/consultant", model.StatusGuidance, 8), old, wr)
	w := &walker{in: in, seen: map[string]bool{}}
	if got := w.findings("1", wr); !slices.Equal(got, []string{"/r/impl.md"}) {
		t.Errorf("findings = %v", got)
	}
	old.Ended = at(10)
	if got := w.findings("1", wr); !slices.Equal(got, []string{"/r/impl.md", "/r/old-review.md"}) {
		t.Errorf("a later review: findings = %v", got)
	}
}

func TestNoteRepeatCheckIgnoresFixBeforeGuidance(t *testing.T) {
	run := newRun(state.ItemState{Rounds: 1})
	fix := rec("task-1/fix-1", model.StatusDone, 2)
	fix.Inputs = []string{"/jobs/x.log"}
	run.Steps[fix.ID] = fix
	cfg := testCfg()
	chk := rec("task-1/code-check", model.StatusFail, 5)
	run.Steps["task-1/fix-1"].State = state.StepDone
	// The task sat in a checking phase: a done implement record and the fix.
	run.Steps["task-1/consultant"] = rec("task-1/consultant", model.StatusGuidance, 3)
	evs := Apply(run, chk, nil, cfg, nil)
	for _, e := range evs {
		if strings.Contains(e.Text, "failed twice") {
			t.Errorf("false repeat note: %+v", e)
		}
	}
	// Without the guidance the note appears.
	run2 := newRun(state.ItemState{Rounds: 1})
	run2.Steps[fix.ID] = fix
	evs = Apply(run2, chk, nil, cfg, nil)
	if !slices.ContainsFunc(evs, func(e state.LedgerEvent) bool { return strings.Contains(e.Text, "failed twice") }) {
		t.Errorf("no repeat note: %+v", evs)
	}
}

func TestPendingWaveCommitAfterGateWaveShowsGates(t *testing.T) {
	in := finalInput()
	allPass(&in, 20, "final/review", "final/refactor")
	in.Run.FixWaves = 1
	put(&in, rec("final/fix-1", model.StatusDone, 25))
	d := Decide(in)
	if got := ids(d.Ready); !slices.Equal(got, []string{"final/commit-1"}) {
		t.Fatalf("ready = %v", got)
	}
	if d.Phase != RunGates {
		t.Errorf("phase = %s, want gates", d.Phase)
	}
}

func TestQuickModeDecidedOnce(t *testing.T) {
	// A finished quick run counts no final review unit; a plan run does.
	in := finalInput()
	in.Run.Mode = "quick"
	in.Run.Finished = &time.Time{}
	quick := Decide(in).Progress.Total
	in.Run.Mode = "plan"
	if plan := Decide(in).Progress.Total; plan != quick+1 {
		t.Errorf("totals: quick %d plan %d", quick, plan)
	}
}
