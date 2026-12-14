package graph

import (
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

var update = flag.Bool("update", false, "rewrite docs/diagrams/item-lifecycle.d2")

func newRun(it state.ItemState) *state.RunState {
	return &state.RunState{
		Steps: map[string]*state.StepRecord{},
		Items: map[model.TaskID]*state.ItemState{"1": &it},
	}
}

func kinds(evs []state.LedgerEvent) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func minorReport() *report.Report {
	return &report.Report{Findings: []report.Finding{{ID: "f1", Severity: report.SeverityMinor, Path: "a.go", Summary: "nit"}}}
}

func failMinorReport() *report.Report {
	return &report.Report{Findings: []report.Finding{
		{ID: "f1", Severity: report.SeverityImportant, Path: "a.go", Summary: "bug"},
		{ID: "f2", Severity: report.SeverityMinor, Path: "a.go", Summary: "nit"},
	}}
}

func TestApplyTransitions(t *testing.T) {
	tests := []struct {
		name  string
		it    state.ItemState
		rec   *state.StepRecord
		rep   *report.Report
		pre   func(*state.RunState)
		want  state.ItemState
		kinds []string
		check func(*testing.T, *state.RunState, []state.LedgerEvent)
	}{
		{name: "review fail", it: state.ItemState{}, rec: rec("task-1/review", model.StatusFail, 1),
			want: state.ItemState{Rounds: 1, FailedAtTier: 1}},
		{name: "two failed reviews escalate", it: state.ItemState{Rounds: 1, FailedAtTier: 1}, rec: rec("task-1/review", model.StatusFail, 1),
			want: state.ItemState{Rounds: 2, Tier: 1, FailedAtTier: 0}, kinds: []string{state.KindEscalation}},
		{name: "code check fail counts a round only", it: state.ItemState{FailedAtTier: 1}, rec: rec("task-1/code-check", model.StatusFail, 1),
			want: state.ItemState{Rounds: 1, FailedAtTier: 1}},
		{name: "code check fails never escalate", it: state.ItemState{Rounds: 3, FailedAtTier: 1}, rec: rec("task-1/code-check", model.StatusFail, 1),
			want: state.ItemState{Rounds: 4, FailedAtTier: 1}},
		{name: "second consecutive code check fail at the tier notes", it: state.ItemState{Rounds: 1},
			rec: rec("task-1/code-check", model.StatusFail, 1),
			pre: func(r *state.RunState) {
				f := rec("task-1/fix-1", model.StatusDone, 0)
				f.Inputs = []string{"/jobs/j1.log"}
				r.Steps[f.ID] = f
			},
			want: state.ItemState{Rounds: 2}, kinds: []string{state.KindNote},
			check: func(t *testing.T, _ *state.RunState, evs []state.LedgerEvent) {
				if evs[0].Text != "code check failed twice at tier 0" || evs[0].Task != "1" {
					t.Errorf("event = %+v", evs[0])
				}
			}},
		{name: "code check fail after a review-driven fix does not note", it: state.ItemState{Rounds: 1},
			rec: rec("task-1/code-check", model.StatusFail, 1),
			pre: func(r *state.RunState) {
				f := rec("task-1/fix-1", model.StatusDone, 0)
				f.Inputs = []string{"/reports/review.md"}
				r.Steps[f.ID] = f
			},
			want: state.ItemState{Rounds: 2}},
		{name: "code check fail after a fix at another tier does not note", it: state.ItemState{Rounds: 1, Tier: 1},
			rec: rec("task-1/code-check", model.StatusFail, 1),
			pre: func(r *state.RunState) {
				f := rec("task-1/fix-1", model.StatusDone, 0)
				f.Inputs = []string{"/jobs/j1.log"}
				f.Tier = 0
				r.Steps[f.ID] = f
			},
			want: state.ItemState{Rounds: 2, Tier: 1}},
		{name: "blocked-reasoning escalates", it: state.ItemState{FailedAtTier: 1}, rec: rec("task-1/implement", model.StatusBlockedReasoning, 1),
			want: state.ItemState{Tier: 1}, kinds: []string{state.KindEscalation}},
		{name: "blocked-context counts a context round", it: state.ItemState{}, rec: rec("task-1/implement", model.StatusBlockedContext, 1),
			want: state.ItemState{ContextRounds: 1}},
		{name: "needs-context counts a context round", it: state.ItemState{ContextRounds: 1}, rec: rec("task-1/fix-2", model.StatusNeedsContext, 1),
			want: state.ItemState{ContextRounds: 2}},
		{name: "blocked-design changes no counter", it: state.ItemState{Rounds: 1}, rec: rec("task-1/implement", model.StatusBlockedDesign, 1),
			want: state.ItemState{Rounds: 1}},
		{name: "writer done records the writer", it: state.ItemState{Tier: 2}, rec: func() *state.StepRecord {
			r := rec("task-1/implement", model.StatusDone, 1)
			r.AgentID = "ag7"
			return r
		}(), want: state.ItemState{Tier: 2, LastWriter: "ag7", LastWriterTier: 2}},
		{name: "fix done-with-concerns records the writer", it: state.ItemState{Tier: 1, Rounds: 1}, rec: func() *state.StepRecord {
			r := rec("task-1/fix-1", model.StatusDoneWithConcerns, 1)
			r.AgentID = "ag8"
			return r
		}(), want: state.ItemState{Tier: 1, Rounds: 1, LastWriter: "ag8", LastWriterTier: 1}},
		{name: "consultant replan sets Replan", it: state.ItemState{}, rec: rec("task-1/consultant", model.StatusReplan, 1),
			want: state.ItemState{Replan: "consultant"}, kinds: []string{state.KindConsultant}},
		{name: "consultant guidance logs", it: state.ItemState{}, rec: rec("task-1/consultant", model.StatusGuidance, 1),
			want: state.ItemState{}, kinds: []string{state.KindConsultant}},
		{name: "consultant needs-human logs", it: state.ItemState{}, rec: rec("task-1/consultant", model.StatusNeedsHuman, 1),
			want: state.ItemState{}, kinds: []string{state.KindConsultant}},
		{name: "fail review with a minor finding adds to minors", it: state.ItemState{}, rec: func() *state.StepRecord {
			r := rec("task-1/review", model.StatusFail, 1)
			r.Report = "/r/rv.md"
			return r
		}(), rep: failMinorReport(), want: state.ItemState{Rounds: 1, FailedAtTier: 1}, kinds: []string{state.KindMinor},
			check: func(t *testing.T, run *state.RunState, _ []state.LedgerEvent) {
				if !slices.Equal(run.MinorFindings, []string{"/r/rv.md"}) {
					t.Errorf("minors = %v", run.MinorFindings)
				}
			}},
		{name: "pass-minor adds to minors", it: state.ItemState{}, rec: func() *state.StepRecord {
			r := rec("task-1/review", model.StatusPassMinor, 1)
			r.Report = "/r/rv.md"
			return r
		}(), rep: minorReport(), want: state.ItemState{}, kinds: []string{state.KindMinor}},
		{name: "review pass without minors adds nothing", it: state.ItemState{}, rec: rec("task-1/review", model.StatusPass, 1),
			rep: &report.Report{}, want: state.ItemState{}},
		{name: "task commit resets", it: state.ItemState{Tier: 2, FailedAtTier: 1, Rounds: 3, ContextRounds: 1, BaseTree: "abc", LastWriter: "ag"},
			rec:  rec("task-1/commit", model.StatusDone, 1),
			want: state.ItemState{Committed: true, LastWriter: "ag"}},
		{name: "replanned clears Replan", it: state.ItemState{Replan: "x"}, rec: rec("task-1/replan", model.StatusReplanned, 1), want: state.ItemState{}},
		{name: "human answer to the consultant changes nothing", it: state.ItemState{}, rec: rec("human/consultant-1", model.StatusAnswered, 1), want: state.ItemState{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run := newRun(tc.it)
			if tc.pre != nil {
				tc.pre(run)
			}
			tc.rec.Task = "1"
			run.Steps[tc.rec.ID] = tc.rec
			evs := Apply(run, tc.rec, tc.rep, testCfg(), nil)
			// TestApplyStoresPhase covers Phase.
			got := *run.Items["1"]
			got.Phase = ""
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("item = %+v\nwant   %+v", got, tc.want)
			}
			if got := kinds(evs); !slices.Equal(got, tc.kinds) {
				t.Errorf("events = %v, want %v", got, tc.kinds)
			}
			if tc.check != nil {
				tc.check(t, run, evs)
			}
		})
	}
}

func TestApplyRunLevel(t *testing.T) {
	t.Run("plan review finished counts", func(t *testing.T) {
		run := newRun(state.ItemState{})
		for _, st := range []model.Status{model.StatusFixed, model.StatusPass} {
			Apply(run, rec("plan-review", st, 1), nil, testCfg(), nil)
		}
		if run.PlanReviews != 2 {
			t.Errorf("PlanReviews = %d", run.PlanReviews)
		}
	})
	t.Run("final fix wave counts and clears covered minors", func(t *testing.T) {
		run := newRun(state.ItemState{})
		run.MinorFindings = []string{"/m1", "/m2", "/m3"}
		r := rec("final/fix-1", model.StatusDone, 1)
		r.Inputs = []string{"/m1", "/m3", "/other"}
		Apply(run, r, nil, testCfg(), nil)
		if run.FixWaves != 1 || !slices.Equal(run.MinorFindings, []string{"/m2"}) {
			t.Errorf("waves %d minors %v", run.FixWaves, run.MinorFindings)
		}
	})
	t.Run("final fix wave blocked does not count", func(t *testing.T) {
		run := newRun(state.ItemState{})
		Apply(run, rec("final/fix-1", model.StatusBlockedDesign, 1), nil, testCfg(), nil)
		if run.FixWaves != 0 {
			t.Errorf("waves %d", run.FixWaves)
		}
	})
	t.Run("final review with a minor finding is recorded", func(t *testing.T) {
		run := newRun(state.ItemState{})
		r := rec("final/review", model.StatusPassMinor, 1)
		r.Report = "/r/final.md"
		evs := Apply(run, r, minorReport(), testCfg(), nil)
		if !slices.Equal(run.MinorFindings, []string{"/r/final.md"}) || !slices.Equal(kinds(evs), []string{state.KindMinor}) {
			t.Errorf("minors %v events %v", run.MinorFindings, kinds(evs))
		}
	})
	t.Run("unrecognised task result is ignored with a note", func(t *testing.T) {
		run := newRun(state.ItemState{})
		r := rec("task-1/implement", model.StatusPass, 1)
		evs := Apply(run, r, nil, testCfg(), nil)
		if !reflect.DeepEqual(*run.Items["1"], state.ItemState{}) || !slices.Equal(kinds(evs), []string{state.KindNote}) {
			t.Errorf("item %+v events %v", *run.Items["1"], kinds(evs))
		}
	})
	t.Run("missing item state is created", func(t *testing.T) {
		run := &state.RunState{Steps: map[string]*state.StepRecord{}, Items: map[model.TaskID]*state.ItemState{}}
		Apply(run, rec("task-1/review", model.StatusFail, 1), nil, testCfg(), nil)
		if run.Items["1"] == nil || run.Items["1"].Rounds != 1 || run.Items["1"].Phase != string(PhaseFixing) {
			t.Errorf("items = %+v", run.Items)
		}
	})
}

func TestPromote(t *testing.T) {
	run := newRun(state.ItemState{})
	evs := Promote(run, "1", "undeclared files: z.go")
	if run.Items["1"].Replan != "undeclared files: z.go" || !slices.Equal(kinds(evs), []string{state.KindPromotion}) {
		t.Errorf("item %+v events %v", run.Items["1"], kinds(evs))
	}
	if run.Items["1"].Phase != string(PhaseReplanning) {
		t.Errorf("phase = %q, want replanning", run.Items["1"].Phase)
	}
	run = newRun(state.ItemState{Committed: true})
	evs = Promote(run, "1", "x")
	if run.Items["1"].Replan != "" || !slices.Equal(kinds(evs), []string{state.KindNote}) {
		t.Errorf("committed item must reject promotion: %+v %v", run.Items["1"], kinds(evs))
	}
	if evs[0].Text != "graph: event promote is not allowed in phase committed" || run.Items["1"].Phase != "" {
		t.Errorf("rejected promotion: note %q phase %q", evs[0].Text, run.Items["1"].Phase)
	}
	run = &state.RunState{Steps: map[string]*state.StepRecord{}}
	Promote(run, "2", "too big")
	if it := run.Items["2"]; it == nil || it.Phase != string(PhaseReplanning) {
		t.Errorf("item created by Promote: %+v", it)
	}
}

// eventRecord returns a finished record of task 1 that Apply maps to ev in
// phase from.
func eventRecord(from ItemPhase, ev Event) *state.StepRecord {
	writer := "task-1/implement"
	if from == PhaseFixing {
		writer = "task-1/fix-1"
	}
	byEvent := map[Event]struct {
		id     string
		status model.Status
	}{
		EventWriterDone:             {writer, model.StatusDone},
		EventWriterBlockedContext:   {writer, model.StatusBlockedContext},
		EventWriterBlockedReasoning: {writer, model.StatusBlockedReasoning},
		EventWriterBlockedDesign:    {writer, model.StatusBlockedDesign},
		EventCheckPass:              {"task-1/code-check", model.StatusPass},
		EventCheckFail:              {"task-1/code-check", model.StatusFail},
		EventReviewPass:             {"task-1/review", model.StatusPass},
		EventReviewPassMinor:        {"task-1/review", model.StatusPassMinor},
		EventReviewFail:             {"task-1/review", model.StatusFail},
		EventConsultReplan:          {"task-1/consultant", model.StatusReplan},
		EventConsultGuidance:        {"task-1/consultant", model.StatusGuidance},
		EventConsultNeedsHuman:      {"task-1/consultant", model.StatusNeedsHuman},
		EventCommit:                 {"task-1/commit", model.StatusDone},
		EventReplanned:              {"task-1/replan", model.StatusReplanned},
		EventHumanAnswered:          {"human/consultant-1", model.StatusAnswered},
	}
	e := byEvent[ev]
	r := rec(e.id, e.status, 5)
	r.Task = "1"
	return r
}

// runningIn is a running record of task 1 that puts PhaseOf at phase.
var runningIn = map[ItemPhase]string{
	PhaseImplementing: "task-1/implement",
	PhaseChecking:     "task-1/code-check",
	PhaseReviewing:    "task-1/review",
	PhaseCommitting:   "task-1/commit",
	PhaseFixing:       "task-1/fix-1",
	PhaseConsulting:   "task-1/consultant",
	PhaseNeedsHuman:   "human/consultant-1",
}

// TestApplyStoresPhase fires each lifecycle row through Apply or Promote and
// checks the stored Phase: it is the row's target, and it equals PhaseOf of
// the same run, except on the rows a spent cap takes to consulting, where
// PhaseOf (unchanged, for recovery) still reports the writer or fixing phase
// and leaves the cap to Decide.
func TestApplyStoresPhase(t *testing.T) {
	life := Lifecycle()
	for i, tr := range life {
		// A row without a guard after a guarded row of its group is the
		// fallback: the guards before it must fail.
		fallback := tr.Guard.Fn == nil && slices.ContainsFunc(life[:i], func(o Transition) bool {
			return o.From == tr.From && o.Event == tr.Event
		})
		name := string(tr.From) + "/" + string(tr.Event)
		if tr.Guard.Name != "" {
			name += "/" + tr.Guard.Name
		} else if fallback {
			name += "/fallback"
		}
		t.Run(name, func(t *testing.T) {
			it := state.ItemState{}
			if fallback {
				it = state.ItemState{Tier: 9, Rounds: testCfg().Thresholds.MaxFixRounds}
			}
			if tr.Event == EventReplanned {
				it.Replan = "consultant"
			}
			run := newRun(it)
			if tr.Event == EventPromote {
				if id, ok := runningIn[tr.From]; ok {
					r := running(id, "")
					r.Task = "1"
					run.Steps[id] = r
				}
				if got := PhaseOf(run, "1"); got != tr.From {
					t.Fatalf("setup: PhaseOf = %s, want %s", got, tr.From)
				}
				Promote(run, "1", "too big")
			} else {
				r := eventRecord(tr.From, tr.Event)
				run.Steps[r.ID] = r
				Apply(run, r, &report.Report{}, testCfg(), nil)
			}
			got := run.Items["1"].Phase
			if got != string(tr.To) {
				t.Fatalf("Phase = %q, want %q", got, tr.To)
			}
			capSpent := fallback && tr.To == PhaseConsulting
			if of := PhaseOf(run, "1"); !capSpent && got != string(of) {
				t.Errorf("Phase = %q, PhaseOf = %q", got, of)
			}
		})
	}
}

// TestApplyFindingsHook checks that the hook runs once for every task and
// final review record, and for no other record.
func TestApplyFindingsHook(t *testing.T) {
	var seen []string
	prev := recordFindingsHook
	t.Cleanup(func() { recordFindingsHook = prev })
	recordFindingsHook = func(_ *state.RunState, rec *state.StepRecord, _ *report.Report) {
		seen = append(seen, rec.ID+":"+string(rec.Status))
	}
	recs := []struct {
		rec  *state.StepRecord
		rep  *report.Report
		want bool
	}{
		{rec("task-1/review", model.StatusPass, 1), &report.Report{}, true},
		{rec("task-1/review", model.StatusFail, 2), failMinorReport(), true},
		{rec("task-1/review", model.StatusDone, 3), nil, true},
		{rec("final/review", model.StatusPassMinor, 4), minorReport(), true},
		{rec("final/review", model.StatusPass, 5), &report.Report{}, true},
		{rec("final/review", model.StatusDone, 6), nil, true},
		{rec("task-1/implement", model.StatusDone, 7), nil, false},
		{rec("task-1/code-check", model.StatusPass, 8), nil, false},
		{rec("final/fix-1", model.StatusDone, 9), nil, false},
	}
	for _, r := range recs {
		seen = nil
		run := newRun(state.ItemState{})
		run.Steps[r.rec.ID] = r.rec
		Apply(run, r.rec, r.rep, testCfg(), nil)
		want := 0
		if r.want {
			want = 1
		}
		if len(seen) != want {
			t.Errorf("%s %s: hook ran %d times, want %d", r.rec.ID, r.rec.Status, len(seen), want)
		}
	}
}

func TestPhaseOf(t *testing.T) {
	tests := []struct {
		name string
		it   *state.ItemState
		recs []*state.StepRecord
		want ItemPhase
	}{
		{"no item", nil, nil, PhasePending},
		{"committed", &state.ItemState{Committed: true}, nil, PhaseCommitted},
		{"replan flag", &state.ItemState{Replan: "x"}, nil, PhaseReplanning},
		{"implement running", &state.ItemState{}, []*state.StepRecord{running("task-1/implement", model.StepKindAgent)}, PhaseImplementing},
		{"fix running", &state.ItemState{}, []*state.StepRecord{running("task-1/fix-2", model.StepKindAgent)}, PhaseFixing},
		{"check running", &state.ItemState{}, []*state.StepRecord{running("task-1/code-check", model.StepKindCommand)}, PhaseChecking},
		{"review running", &state.ItemState{}, []*state.StepRecord{running("task-1/review", model.StepKindAgent)}, PhaseReviewing},
		{"consultant running", &state.ItemState{}, []*state.StepRecord{running("task-1/consultant", model.StepKindAgent)}, PhaseConsulting},
		{"writer done", &state.ItemState{}, []*state.StepRecord{rec("task-1/implement", model.StatusDone, 1)}, PhaseChecking},
		{"check passed", &state.ItemState{}, []*state.StepRecord{rec("task-1/implement", model.StatusDone, 1), rec("task-1/code-check", model.StatusPass, 2)}, PhaseReviewing},
		{"check failed", &state.ItemState{}, []*state.StepRecord{rec("task-1/implement", model.StatusDone, 1), rec("task-1/code-check", model.StatusFail, 2)}, PhaseFixing},
		{"review passed", &state.ItemState{}, []*state.StepRecord{rec("task-1/review", model.StatusPass, 3)}, PhaseCommitting},
		{"review failed", &state.ItemState{}, []*state.StepRecord{rec("task-1/review", model.StatusFail, 3)}, PhaseFixing},
		{"blocked design", &state.ItemState{}, []*state.StepRecord{rec("task-1/implement", model.StatusBlockedDesign, 3)}, PhaseConsulting},
		{"blocked reasoning retries", &state.ItemState{}, []*state.StepRecord{rec("task-1/implement", model.StatusBlockedReasoning, 3)}, PhaseImplementing},
		{"consultant needs human", &state.ItemState{}, []*state.StepRecord{rec("task-1/consultant", model.StatusNeedsHuman, 3)}, PhaseNeedsHuman},
		{"consultant guidance", &state.ItemState{}, []*state.StepRecord{rec("task-1/consultant", model.StatusGuidance, 3)}, PhaseImplementing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run := newRun(state.ItemState{})
			run.Items = map[model.TaskID]*state.ItemState{}
			if tc.it != nil {
				run.Items["1"] = tc.it
			}
			for _, r := range tc.recs {
				r.Task = "1"
				run.Steps[r.ID] = r
			}
			if got := PhaseOf(run, "1"); got != tc.want {
				t.Errorf("PhaseOf = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestLifecycleComplete is the completeness test: every (phase, event) pair
// is either a defined transition or listed as rejected with an error, never
// both and never neither.
func TestLifecycleComplete(t *testing.T) {
	defined := map[[2]string]bool{}
	for _, tr := range Lifecycle() {
		defined[[2]string{string(tr.From), string(tr.Event)}] = true
	}
	for _, p := range ItemPhases() {
		for _, e := range Events() {
			d := defined[[2]string{string(p), string(e)}]
			err := RejectedError(p, e)
			switch {
			case d && err != nil:
				t.Errorf("(%s, %s) is both defined and rejected", p, e)
			case !d && err == nil:
				t.Errorf("(%s, %s) is neither defined nor rejected", p, e)
			}
		}
	}
	for _, tr := range Lifecycle() {
		if !slices.Contains(ItemPhases(), tr.From) || !slices.Contains(ItemPhases(), tr.To) || !slices.Contains(Events(), tr.Event) {
			t.Errorf("transition uses an unknown phase or event: %+v", tr)
		}
	}
}

// TestLifecycleGuardsTotal checks that each (phase, event) group ends in an
// unguarded row, so a guard set can never fall through.
func TestLifecycleGuardsTotal(t *testing.T) {
	last := map[[2]string]Transition{}
	for _, tr := range Lifecycle() {
		last[[2]string{string(tr.From), string(tr.Event)}] = tr
	}
	for k, tr := range last {
		if tr.Guard.Fn != nil {
			t.Errorf("group %v ends in guarded row %q", k, tr.Guard.Name)
		}
	}
	for _, tr := range Lifecycle() {
		if (tr.Guard.Fn == nil) != (tr.Guard.Name == "") {
			t.Errorf("guard needs both a name and a func: %+v", tr)
		}
	}
}

func TestLifecyclePhaseListsPhases(t *testing.T) {
	for _, want := range []ItemPhase{"pending", "implementing", "checking", "reviewing", "fixing", "consulting", "replanning", "committed", "needs-human"} {
		if !slices.Contains(ItemPhases(), want) {
			t.Errorf("missing phase %s", want)
		}
	}
}

func TestItemLifecycleD2Golden(t *testing.T) {
	got := ItemLifecycleD2()
	if !strings.HasPrefix(got, "vars: {d2-config: {layout-engine: tala; pad: 10}}\n") {
		t.Errorf("D2 header = %q", strings.SplitN(got, "\n", 2)[0])
	}
	const golden = "../../docs/diagrams/item-lifecycle.d2"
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
		t.Errorf("item-lifecycle.d2 differs; run go test ./internal/graph/ -update")
	}
}
