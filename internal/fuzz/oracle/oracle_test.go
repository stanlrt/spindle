package oracle

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

func obs(d graph.Decision, items map[model.TaskID]*state.ItemState, recs ...*state.StepRecord) Observation {
	p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{
		"1.1": {ID: "1.1", Files: []string{"a.txt"}}, "2.1": {ID: "2.1", Files: []string{"a.txt", "b.txt"}}},
		Order: []model.TaskID{"1.1", "2.1"}}
	run := &state.RunState{Mode: "quick", Steps: map[string]*state.StepRecord{}, Items: items}
	for _, r := range recs {
		run.Steps[r.ID] = r
	}
	return Observation{Decision: d, Run: run, Plan: p, Cfg: &config.Config{}, Stale: map[string]bool{}}
}

func ready(ids ...string) graph.Decision {
	var d graph.Decision
	for _, id := range ids {
		d.Ready = append(d.Ready, graph.Action{Step: model.Step{ID: id}})
	}
	return d
}

func has(vs []Violation, inv string) bool {
	for _, v := range vs {
		if v.Invariant == inv {
			return true
		}
	}
	return false
}

func TestCheckDecision(t *testing.T) {
	committed := map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}
	human := &state.StepRecord{ID: "human/q", State: state.StepRunning, Kind: model.StepKindHuman}
	cases := []struct {
		name string
		o    Observation
		want string
	}{
		{"empty", obs(graph.Decision{}, committed), NonEmpty},
		{"both", func() Observation {
			o := obs(ready("x"), committed)
			o.Decision.Waiting = []string{"y: running"}
			return o
		}(), ReadyXorWaiting},
		{"gate with minor", func() Observation {
			o := obs(ready("gate/lint"), committed)
			o.Run.MinorFindings = []string{"r.md"}
			return o
		}(), GatesAfterReviews},
		{"finish early", obs(ready("finish"), map[model.TaskID]*state.ItemState{"1.1": {Committed: true}}), FinishClean},
		{"silent human", obs(graph.Decision{Waiting: []string{"other: running"}}, committed, human), HumanVisible},
	}
	for _, c := range cases {
		if got := CheckDecision(c.o); !has(got, c.want) {
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}
	if got := CheckDecision(obs(ready("finish"), committed)); len(got) != 0 {
		t.Errorf("clean quick finish: %v", got)
	}
}

func TestCheckCommitsAndDone(t *testing.T) {
	got := CheckCommits([]Commit{{Task: "1.1", SHA: "a", MatchesReview: true}, {Task: "1.1", SHA: "b", MatchesReview: false}})
	if !has(got, DoubleCommit) || !has(got, ReviewedCommit) {
		t.Errorf("CheckCommits = %v", got)
	}
	got = CheckCommits([]Commit{{Task: "1.1", SHA: "a", MatchesReview: true, Unreviewed: []string{"a.txt", "c.txt"}}})
	if len(got) != 1 || got[0].Invariant != ReviewedCommit || !strings.HasSuffix(got[0].Detail, "did not cover: a.txt, c.txt") {
		t.Errorf("a commit with unreviewed files: %v", got)
	}
	o := obs(graph.Decision{Done: true}, map[model.TaskID]*state.ItemState{"1.1": {Committed: true}})
	if got := CheckDone(o, []string{"c.txt"}); !has(got, TerminalPhase) || !has(got, LostWork) {
		t.Errorf("CheckDone = %v", got)
	}
}

func rec(id string, st state.StepState, status model.Status) *state.StepRecord {
	return &state.StepRecord{ID: id, State: st, Status: status}
}

func TestCheckDecisionRules(t *testing.T) {
	committed := map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}
	pass := rec("final/review", state.StepDone, model.StatusPass)
	lint := rec("gate/lint", state.StepDone, model.StatusPass)
	withGate := func(o Observation) Observation {
		o.Cfg.Gates = map[string][]config.Gate{"always": {{Name: "lint", Cmd: "make lint"}}}
		return o
	}
	inPlan := func(o Observation) Observation { o.Run.Mode = "plan"; return o }
	cases := []struct {
		name string
		o    Observation
		want string // "" means no violation
	}{
		{"plan mode needs final review", inPlan(obs(ready("finish"), committed)), FinishClean},
		{"plan mode final review passes", inPlan(obs(ready("finish"), committed, pass)), ""},
		{"pass-minor counts", inPlan(obs(ready("gate/lint"), committed, rec("final/review", state.StepDone, model.StatusPassMinor))), ""},
		{"failed review", inPlan(obs(ready("gate/lint"), committed, rec("final/review", state.StepDone, model.StatusFail))), GatesAfterReviews},
		{"running review", inPlan(obs(ready("gate/lint"), committed, rec("final/review", state.StepRunning, ""))), GatesAfterReviews},
		{"stale review", func() Observation {
			o := inPlan(obs(ready("finish"), committed, pass))
			o.Stale["final/review"] = true
			return o
		}(), FinishClean},
		{"known fresh review", func() Observation {
			o := inPlan(obs(ready("finish"), committed, pass))
			o.Stale["final/review"] = false
			return o
		}(), ""},
		{"live refactor must pass", obs(ready("finish"), committed, rec("final/refactor", state.StepDone, model.StatusFail)), FinishClean},
		{"archived refactor ignored", obs(ready("finish"), committed, rec("final/refactor@r1", state.StepDone, model.StatusFail)), ""},
		{"fix wave running", obs(ready("gate/lint"), committed, rec("final/fix-1", state.StepRunning, "")), GatesAfterReviews},
		{"archived fix wave ignored", obs(ready("gate/lint"), committed, rec("final/fix-1@r1", state.StepRunning, "")), ""},
		{"gate uncommitted leaf", obs(ready("gate/lint"), map[model.TaskID]*state.ItemState{"2.1": {Committed: true}}), GatesAfterReviews},
		{"always gate missing", withGate(obs(ready("finish"), committed)), FinishClean},
		{"always gate failed", withGate(obs(ready("finish"), committed, rec("gate/lint", state.StepDone, model.StatusFail))), FinishClean},
		{"always gate stale", func() Observation {
			o := withGate(obs(ready("finish"), committed, lint))
			o.Stale["gate/lint"] = true
			return o
		}(), FinishClean},
		{"always gate passes", withGate(obs(ready("finish"), committed, lint)), ""},
		{"finish with running agent", obs(ready("finish"), committed, rec("task-1.1/review", state.StepRunning, "")), FinishClean},
		{"finish with running human and finish", obs(ready("finish"), committed,
			rec("human/q", state.StepRunning, ""), rec("finish", state.StepRunning, "")), ""},
		{"finish with minor findings", func() Observation {
			o := obs(ready("finish"), committed)
			o.Run.MinorFindings = []string{"r.md"}
			return o
		}(), FinishClean},
		{"human with wait line", obs(graph.Decision{Waiting: []string{"human/q: waiting for answer"}}, committed,
			rec("human/q", state.StepRunning, "")), ""},
		{"human prefix of other id", obs(graph.Decision{Waiting: []string{"human/q2: waiting for answer"}}, committed,
			rec("human/q", state.StepRunning, "")), HumanVisible},
		{"done human", obs(graph.Decision{Waiting: []string{"x: y"}}, committed, rec("human/q", state.StepDone, model.StatusAnswered)), ""},
		{"finished with ready", func() Observation { o := obs(ready("x"), committed); o.Decision.Done = true; return o }(), NonEmpty},
		{"finished", obs(graph.Decision{Done: true}, committed), ""},
		// A finished run shows no wait lines, so a running human needs none.
		{"finished with running human", obs(graph.Decision{Done: true}, committed, rec("human/q", state.StepRunning, "")), ""},
		{"plain ready", obs(ready("task-1.1/implement"), map[model.TaskID]*state.ItemState{}), ""},
	}
	for _, c := range cases {
		got := CheckDecision(c.o)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: got %v, want none", c.name, got)
		case c.want != "" && !has(got, c.want):
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}
}

func TestCheckSortedAndFormat(t *testing.T) {
	if got := (Violation{Invariant: LostWork, Step: "finish", Detail: "x"}).String(); got != "lost-work finish: x" {
		t.Errorf("String = %q", got)
	}
	got := CheckCommits([]Commit{{Task: "2.1", SHA: "c"}, {Task: "1.1", SHA: "a", MatchesReview: true}, {Task: "1.1", SHA: "b", MatchesReview: true}})
	want := []string{"double-commit task-1.1/commit: 2 task commits: a, b", "reviewed-commit task-2.1/commit: commit c does not hold the reviewed content"}
	if len(got) != len(want) {
		t.Fatalf("CheckCommits = %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("CheckCommits[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	o := obs(graph.Decision{Done: true}, map[model.TaskID]*state.ItemState{})
	vs := CheckDone(o, nil)
	if len(vs) != 2 || vs[0].Step != "task-1.1" || vs[1].Step != "task-2.1" || has(vs, LostWork) {
		t.Errorf("CheckDone = %v", vs)
	}
	if vs := CheckDone(obs(graph.Decision{Done: true}, map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}), nil); len(vs) != 0 {
		t.Errorf("clean CheckDone = %v", vs)
	}
	if n := len(Invariants()); n != 20 {
		t.Errorf("Invariants() has %d ids, want 20", n)
	}
}

// TestCheckAcceptedFailStopPath: a failed final review stops blocking the
// gates once a human/fix-waves stop answer (or accept with no action) ended
// after it and no critical or important finding is open (S17.5); nothing
// else relaxes, and a red gate stays a blocker (D17).
func TestCheckAcceptedFailStopPath(t *testing.T) {
	committed := map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	failed := func() *state.StepRecord {
		r := rec("final/review", state.StepDone, model.StatusFail)
		r.Ended = t0
		return r
	}
	answer := func(action string, accept bool, after time.Duration) *state.StepRecord {
		r := rec(graph.HumanFixWavesStep, state.StepDone, model.StatusAnswered)
		r.Action, r.Accept, r.Ended = action, accept, t0.Add(after)
		return r
	}
	build := func(next string, recs ...*state.StepRecord) Observation {
		o := obs(ready(next), committed, recs...)
		o.Run.Mode = "plan"
		o.Run.Findings = []state.Finding{{ID: "f1", Severity: "important", State: state.FindingAccepted},
			{ID: "f2", Severity: "minor", State: state.FindingFixed}}
		return o
	}
	// withOpen adds an open finding keyed to report: final/review is the
	// key of failed() (it has no report path).
	withOpen := func(sev, report string, o Observation) Observation {
		o.Run.Findings = append(o.Run.Findings, state.Finding{ID: "f3", Severity: sev, Report: report, State: state.FindingOpen})
		return o
	}
	redGate := func(o Observation) Observation {
		o.Cfg.Gates = map[string][]config.Gate{"always": {{Name: "lint", Cmd: "make lint"}}}
		o.Run.Steps["gate/lint"] = rec("gate/lint", state.StepDone, model.StatusFail)
		return o
	}
	// ledger keys a finding of final/review in state st: what the review
	// reported, after the answers so far.
	ledger := func(st string, o Observation) Observation {
		o.Run.Findings = append(o.Run.Findings, state.Finding{ID: "f4", Severity: "important", Report: "final/review", State: st})
		return o
	}
	waveAnswer := func(recs ...*state.StepRecord) Observation {
		return build("gate/lint", append(recs, failed(), answer(graph.ActionWave, false, 3*time.Minute))...)
	}
	cases := []struct {
		name string
		o    Observation
		want string // "" means no violation
	}{
		// A stop answer accepted the finding; a later answer about a red gate
		// replaced the live record and granted one more wave.
		{"accepted in the ledger, later wave answer", ledger(state.FindingAccepted, waveAnswer()), ""},
		{"accepted in the ledger beside an open one", withOpen("important", "final/review", ledger(state.FindingAccepted, waveAnswer())), GatesAfterReviews},
		{"fixed in the ledger only, wave answer", ledger(state.FindingFixed, waveAnswer()), GatesAfterReviews},
		{"accepted in the ledger, stale review", func() Observation {
			o := ledger(state.FindingAccepted, waveAnswer())
			o.Stale["final/review"] = true
			return o
		}(), GatesAfterReviews},
		{"accepted in the ledger, later done wave", func() Observation {
			w := rec("final/fix-1", state.StepDone, model.StatusDone)
			w.Ended = t0.Add(5 * time.Minute)
			return ledger(state.FindingAccepted, waveAnswer(w))
		}(), GatesAfterReviews},
		{"stop after the review", build("gate/lint", failed(), answer(graph.ActionStop, false, time.Minute)), ""},
		{"accept with no action", build("finish", failed(), answer("", true, time.Minute)), ""},
		{"stop with an open minor", withOpen("minor", "final/review", build("gate/lint", failed(), answer(graph.ActionStop, false, time.Minute))), ""},
		{"accept with wave action", build("gate/lint", failed(), answer(graph.ActionWave, true, time.Minute)), GatesAfterReviews},
		{"no answer", build("gate/lint", failed()), GatesAfterReviews},
		{"answer before the review", build("gate/lint", failed(), answer(graph.ActionStop, false, -time.Minute)), GatesAfterReviews},
		{"running answer", build("gate/lint", failed(), func() *state.StepRecord {
			r := answer(graph.ActionStop, false, time.Minute)
			r.State = state.StepRunning
			return r
		}()), GatesAfterReviews},
		{"open important", withOpen("important", "final/review", build("gate/lint", failed(), answer(graph.ActionStop, false, time.Minute))), GatesAfterReviews},
		{"open critical", withOpen("critical", "final/review", build("finish", failed(), answer(graph.ActionStop, false, time.Minute))), FinishClean},
		// An entry of a superseded attempt is not the stop answer's to accept.
		{"open important of an old attempt", withOpen("important", "/r/old-a1.md", build("gate/lint", failed(), answer(graph.ActionStop, false, time.Minute))), ""},
		// An id echoed by the other failed review moves its entry there.
		{"open important of the failed refactor", func() Observation {
			ref := rec("final/refactor", state.StepDone, model.StatusFail)
			ref.Report, ref.Ended = "/r/refactor-a2.md", t0
			return withOpen("important", "/r/refactor-a2.md", build("gate/lint", failed(), ref, answer(graph.ActionStop, false, time.Minute)))
		}(), GatesAfterReviews},
		{"stale review", func() Observation {
			o := build("gate/lint", failed(), answer(graph.ActionStop, false, time.Minute))
			o.Stale["final/review"] = true
			return o
		}(), GatesAfterReviews},
		{"red gate stays a blocker", redGate(build("finish", failed(), answer(graph.ActionStop, false, time.Minute))), FinishClean},
	}
	for _, c := range cases {
		got := CheckDecision(c.o)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: got %v, want none", c.name, got)
		case c.want != "" && !has(got, c.want):
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}
	// The red gate blocks finish on its own; the accepted review does not.
	got := CheckDecision(redGate(build("finish", failed(), answer(graph.ActionStop, false, time.Minute))))
	if s := fmt.Sprint(got); !strings.Contains(s, "gate/lint is not a current pass") || strings.Contains(s, "final/review") {
		t.Errorf("red gate after stop: %v", got)
	}
}

// TestCheckUnseenEdits: finish is not clean while an accepted failed final
// review stands for edits that a later, not done wave made.
func TestCheckUnseenEdits(t *testing.T) {
	committed := map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	at := func(id string, st model.Status, min int, tree string) *state.StepRecord {
		r := rec(id, state.StepDone, st)
		r.Ended, r.Tree = t0.Add(time.Duration(min)*time.Minute), tree
		return r
	}
	build := func(recs ...*state.StepRecord) Observation {
		o := obs(ready("finish"), committed, recs...)
		o.Run.Mode = "plan"
		o.Run.Findings = []state.Finding{{ID: "f1", Severity: "important", Report: "final/review", State: state.FindingAccepted}}
		return o
	}
	const want = "finish-clean finish: final/review was accepted and has not seen the edits of final/fix-1"
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"no later wave", build(at("final/fix-1", model.StatusBlockedContext, 0, "t0"), at("final/review", model.StatusFail, 1, "t1")), ""},
		{"later wave with edits", build(at("final/review", model.StatusFail, 1, "t1"), at("final/fix-1", model.StatusBlockedContext, 5, "t2")), want},
		{"the answer came after the wave", build(at("final/review", model.StatusFail, 1, "t1"), at("final/fix-1", model.StatusBlockedContext, 5, "t2"),
			at(graph.HumanFixWavesStep, model.StatusAnswered, 6, "t2")), ""},
		{"the answer came before the wave", build(at("final/review", model.StatusFail, 1, "t1"), at(graph.HumanFixWavesStep, model.StatusAnswered, 4, "t1"),
			at("final/fix-1", model.StatusBlockedContext, 5, "t2")), want},
		{"later wave without edits", build(at("final/review", model.StatusFail, 1, "t1"), at("final/fix-1", model.StatusBlockedContext, 5, "t1")), ""},
		{"archived later wave", func() Observation {
			o := build(at("final/review", model.StatusFail, 1, "t1"))
			w := at("final/fix-1", "", 5, "t2")
			w.State = state.StepStale
			o.Run.Steps["final/fix-1"+state.ArchiveMarker+"1"] = w
			return o
		}(), want},
		{"a passed review is not judged", build(at("final/review", model.StatusPass, 1, "t1"), at("final/fix-1", model.StatusBlockedContext, 5, "t2")), ""},
	} {
		got := CheckDecision(c.o)
		if (c.want == "" && len(got) > 0) || (c.want != "" && (len(got) != 1 || got[0].String() != c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, got, c.want)
		}
	}
}

// A final review that started before a task or a parent committed has not seen
// that work, so no gate and no finish follows it.
func TestFinalReviewMissesALaterCommit(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 12, 13, 10, min, 0, 0, time.UTC) }
	for step, want := range map[string]bool{"parent-2/commit": true, "task-2.1/commit": true, "task-2.1/review": false} {
		review := rec("final/review", state.StepDone, model.StatusPass)
		review.Started, review.Ended = at(1), at(5)
		later := rec(step, state.StepDone, model.StatusPass)
		later.Ended = at(3)
		o := obs(graph.Decision{}, map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}, review, later)
		o.Run.Mode = "plan"
		got := finalBlockers(o)
		if (len(got) > 0) != want {
			t.Errorf("%s during the review: blockers %v, want one %v", step, got, want)
		}
	}
}
