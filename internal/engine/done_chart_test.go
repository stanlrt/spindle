package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// actionQuestion is a valid question whose options carry actions, in order;
// the first option is recommended.
func actionQuestion(id string, actions ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "id = %q\nquestion = \"What should happen next?\"\ncontext = \"The fix waves did not converge.\"\n", id)
	for i, a := range actions {
		fmt.Fprintf(&b, "\n[[option]]\nlabel = \"Option %d\"\nsummary = \"Take the %s action.\"\npros = [\"Clear\"]\ncons = [\"Costly\"]\naction = %q\nconsequences = { cost = \"Some.\" }\n", i+1, a, a)
		if i == 0 {
			b.WriteString("recommended = true\nwhy = \"It is first.\"\n")
		}
	}
	return b.String()
}

// refusedUnchanged runs done and checks that it fails with want and writes
// neither state nor ledger.
func (e *env) refusedUnchanged(want string, done func() error) {
	e.t.Helper()
	before, ledger := e.stateBytes(), len(e.ledger())
	err := done()
	if err == nil || !strings.Contains(err.Error(), want) {
		e.t.Fatalf("done = %v, want an error with %q", err, want)
	}
	if !bytes.Equal(before, e.stateBytes()) {
		e.t.Error("a refused done changed state.json")
	}
	if n := len(e.ledger()); n != ledger {
		e.t.Errorf("a refused done wrote %d ledger lines", n-ledger)
	}
}

// planReviewRunning starts a plan-mode run and returns its running
// plan-review step and the live plan path.
func planReviewRunning(t *testing.T) (*env, model.Step, string) {
	t.Helper()
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	return e, e.step(e.next(), graph.PlanReviewStep), path
}

func TestDoneChartFixedWithoutChangeRefused(t *testing.T) {
	e, s, _ := planReviewRunning(t)
	st, rs := e.rs()
	proposed := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	e.reportFor(s, "status = \"fixed\"\n")
	want := "plan review reported fixed but the plan did not change: write " + proposed + ", then run done again"
	e.refusedUnchanged(want, func() error { return e.done(graph.PlanReviewStep, "", DoneOpts{}) })
	// A whitespace-only edit (Classify none, G56) is no change either, live
	// or proposed.
	live := filepath.Join(e.root, "plan.md")
	b, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	spaced := strings.Replace(string(b), "- [ ] do it\n", "- [ ] do it   \n\n", 1) + "\n\n"
	for _, path := range []string{live, proposed} {
		if err := os.WriteFile(path, []byte(spaced), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.refusedUnchanged(want, func() error { return e.done(graph.PlanReviewStep, "", DoneOpts{}) })
	// A proposed plan that fails plan check is refused with its problems.
	if err := os.WriteFile(proposed, []byte("# Not a plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.refusedUnchanged(proposed+": ", func() error { return e.done(graph.PlanReviewStep, "", DoneOpts{}) })
}

// A live edit made before the review started is not a fix of it (S17.4): the
// review's fixed with no proposed plan is refused, and an edit made after the
// start is a change.
func TestDoneChartFixedRefusesEditBeforeReviewStart(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	editPlan(t, e)
	s := e.step(e.next(), graph.PlanReviewStep)
	st, rs := e.rs()
	proposed := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	e.reportFor(s, "status = \"fixed\"\n")
	want := "plan review reported fixed but the plan did not change: write " + proposed + ", then run done again"
	e.refusedUnchanged(want, func() error { return e.done(graph.PlanReviewStep, "", DoneOpts{}) })

	editPlan(t, e)
	e.mustDone(graph.PlanReviewStep, "", DoneOpts{})
}

func TestDoneChartFixedProposedAdopted(t *testing.T) {
	e, s, path := planReviewRunning(t)
	st, rs := e.rs()
	proposed := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	brief, err := os.ReadFile(s.Brief)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(brief), "Proposed plan: "+proposed) {
		t.Errorf("the plan-review brief does not name %s:\n%s", proposed, brief)
	}
	if _, err := os.Stat(filepath.Dir(proposed)); err != nil {
		t.Errorf("proposed plan dir: %v", err)
	}
	text := planText("feat", "demo", three("")...) + "\n#### A note the reviewer added.\n"
	if err := os.WriteFile(proposed, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	e.reportFor(s, "status = \"fixed\"\n")
	e.mustDone(graph.PlanReviewStep, "", DoneOpts{})
	if b, _ := os.ReadFile(path); string(b) != text {
		t.Errorf("live plan after the fix = %q, want the proposed plan", b)
	}
	_, rs = e.rs()
	if rs.PlanVersion != 2 || rs.PlanHash != hashText([]byte(text)) {
		t.Errorf("plan version %d hash %s, want the proposed plan adopted", rs.PlanVersion, rs.PlanHash)
	}
	// The re-review is a new attempt with a new proposed path.
	s2 := e.step(e.next(), graph.PlanReviewStep)
	_, rs = e.rs()
	p2 := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	if p2 == proposed {
		t.Fatalf("the re-review reuses the proposed path %s", p2)
	}
	if b, _ := os.ReadFile(s2.Brief); !strings.Contains(string(b), "Proposed plan: "+p2) {
		t.Errorf("the re-review brief does not name %s", p2)
	}
}

// humanWithQuestion asks validQuestion for a new human step and returns its
// id and the question path.
func (e *env) humanWithQuestion(qid string) (string, string) {
	e.t.Helper()
	q := e.write(qid+".toml", validQuestion(qid))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts()); err != nil {
		e.t.Fatal(err)
	}
	_, rs := e.rs()
	id := graph.HumanStep(qid)
	return id, rs.Steps[id].Question
}

func TestDoneChartOldAttemptQuestionIgnored(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	id, qpath := e.humanWithQuestion("which-db")
	// Attempt 1 is archived; attempt 2 runs and still names attempt 1's
	// question, as a stale record would.
	e.clock = e.clock.Add(time.Minute)
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		old := rs.Steps[id]
		old.State = state.StepStale
		rs.Steps[id+state.ArchiveMarker+"1"] = old
		rs.Steps[id] = &state.StepRecord{ID: id, Kind: model.StepKindHuman, Role: model.RoleController, State: state.StepRunning,
			Statuses: []model.Status{model.StatusAnswered}, Started: e.clock, Attempt: 2, Question: qpath}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	e.refusedUnchanged("has no question (ask with spindle ask --step "+id+")", func() error {
		return e.done(id, model.StatusAnswered, DoneOpts{ReportFile: ans})
	})
	// A question asked during this attempt counts, even at the same path.
	if _, err := Ask(context.Background(), e.root, e.write("which-db.toml", validQuestion("which-db")), AskOpts{Step: id}, e.opts()); err != nil {
		t.Fatal(err)
	}
	e.mustDone(id, model.StatusAnswered, DoneOpts{ReportFile: ans})
}

// escalated runs final reviews that fail until human/fix-waves runs, with
// fix_wave_ceiling = 1. It returns the next free stage.
func escalated(t *testing.T) (*env, int) {
	t.Helper()
	e := loadStall(t, "sequential-final-checks")
	e.write("spindle.toml", "[thresholds]\nfix_wave_ceiling = 1\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "ceiling")
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	at = e.finalReviews(at, finalFail)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	e.step(d, graph.HumanFixWavesStep)
	return e, at + 1
}

// answerFixWaves records body as the answer of human/fix-waves at stage at.
func (e *env) answerFixWaves(at int, body string) error {
	e.t.Helper()
	ans := e.write(fmt.Sprintf("ans-%d.md", at), "+++\n"+body+"+++\n")
	return Done(context.Background(), e.root, graph.HumanFixWavesStep, model.StatusAnswered, DoneOpts{ReportFile: ans}, stageAt(at))
}

func TestDoneChartRecordCarriesActions(t *testing.T) {
	e, _ := escalated(t)
	_, rs := e.rs()
	r := rs.Steps[graph.HumanFixWavesStep]
	if !slices.Equal(r.Actions, []string{graph.ActionWave, graph.ActionStop}) {
		t.Errorf("human/fix-waves actions = %v, want [wave stop]", r.Actions)
	}
	var rec state.StepRecord
	recordDispatch(&rec, model.Step{Actions: []string{graph.ActionWave, graph.ActionAbandon}})
	if !slices.Equal(rec.Actions, []string{graph.ActionWave, graph.ActionAbandon}) {
		t.Errorf("recordDispatch actions = %v", rec.Actions)
	}
}

func TestDoneChartStopAction(t *testing.T) {
	e, at := escalated(t)
	if err := e.answerFixWaves(at, "choice = 2\n"); err != nil {
		t.Fatal(err)
	}
	_, rs := e.rs()
	r := rs.Steps[graph.HumanFixWavesStep]
	if r.Action != graph.ActionStop || !r.Accept {
		t.Errorf("action %q accept %t, want stop and accept", r.Action, r.Accept)
	}
}

func TestDoneChartAcceptMeansStop(t *testing.T) {
	e, at := escalated(t)
	// The question of this attempt has options with no action.
	_, rs := e.rs()
	if err := os.WriteFile(rs.Steps[graph.HumanFixWavesStep].Question, []byte(validQuestion("fix-waves")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.answerFixWaves(at, "choice = 1\naccept = true\n"); err != nil {
		t.Fatal(err)
	}
	_, rs = e.rs()
	if r := rs.Steps[graph.HumanFixWavesStep]; r.Action != graph.ActionStop || !r.Accept {
		t.Errorf("action %q accept %t, want stop and accept", r.Action, r.Accept)
	}
	// A chosen action wins over accept.
	q, err := ask.Parse([]byte(actionQuestion("fix-waves", graph.ActionWave, graph.ActionStop)))
	if err != nil {
		t.Fatal(err)
	}
	rec := &state.StepRecord{Actions: []string{graph.ActionWave, graph.ActionStop}}
	if got, err := answerAction(rec, q, 1, true); err != nil || got != graph.ActionWave {
		t.Errorf("answerAction(choice 1, accept) = %q, %v; want wave", got, err)
	}
	// A step with no actions takes any answer and has no action.
	if got, err := answerAction(&state.StepRecord{}, q, 2, false); err != nil || got != "" {
		t.Errorf("answerAction(no actions) = %q, %v", got, err)
	}
}

func TestDoneChartNoActionRefused(t *testing.T) {
	e, at := escalated(t)
	_, rs := e.rs()
	if err := os.WriteFile(rs.Steps[graph.HumanFixWavesStep].Question, []byte(validQuestion("fix-waves")), 0o644); err != nil {
		t.Fatal(err)
	}
	e.refusedUnchanged("answer needs an option with an action: wave, stop", func() error {
		return e.answerFixWaves(at, "choice = 1\n")
	})
	// A red gate is never accepted (D17): accept without an action is refused
	// when the step offers wave and abandon.
	q, err := ask.Parse([]byte(validQuestion("fix-waves")))
	if err != nil {
		t.Fatal(err)
	}
	rec := &state.StepRecord{Actions: []string{graph.ActionWave, graph.ActionAbandon}}
	if _, err := answerAction(rec, q, 1, true); err == nil || !strings.Contains(err.Error(), "answer needs an option with an action: wave, abandon") {
		t.Errorf("accept on a gate cause = %v", err)
	}
	// An action the step does not offer is refused.
	q, _ = ask.Parse([]byte(actionQuestion("fix-waves", graph.ActionWave, graph.ActionStop)))
	if _, err := answerAction(rec, q, 2, false); err == nil {
		t.Error("an action the step does not offer was accepted")
	}
}

func TestDoneChartNoteOnlyAnswer(t *testing.T) {
	e, s, _ := planReviewRunning(t)
	e.reportFor(s, "status = \"needs-human\"\n")
	e.mustDone(graph.PlanReviewStep, "", DoneOpts{})
	e.step(e.next(), "human/plan-review")
	// A choice needs a question.
	choice := e.write("choice.md", "+++\nchoice = 1\n+++\n")
	e.refusedUnchanged("has no question", func() error {
		return e.done("human/plan-review", model.StatusAnswered, DoneOpts{ReportFile: choice})
	})
	// An empty answer still needs a note.
	empty := e.write("empty.md", "+++\n+++\n")
	e.refusedUnchanged("needs a note", func() error {
		return e.done("human/plan-review", model.StatusAnswered, DoneOpts{ReportFile: empty})
	})
	note := e.write("note.md", "+++\nnote = \"go on\"\n+++\n")
	e.mustDone("human/plan-review", model.StatusAnswered, DoneOpts{ReportFile: note})
	_, rs := e.rs()
	if got := rs.Answers["human/plan-review"]; got != "open — go on" {
		t.Errorf("answer %q", got)
	}
	if !e.hasLedger(state.KindAnswer, "plan-review: open — go on") {
		t.Error("no answer event")
	}
}

// withMinors adds an open and an accepted minor to the finding ledger.
func (e *env) withMinors(openState string) {
	e.t.Helper()
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Findings = append(rs.Findings,
			state.Finding{ID: "final/review__a1#1", Severity: "minor", Report: "reports/final__review.md", Path: "a.txt", Summary: "nit", State: openState},
			state.Finding{ID: "final/review__a1#2", Severity: "minor", Report: "reports/final__review.md", Path: "b.txt", Summary: "nit", State: state.FindingAccepted},
			state.Finding{ID: "final/review__a1#3", Severity: "important", Report: "reports/final__review.md", Path: "b.txt", Summary: "bad", State: state.FindingFixed})
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestDoneChartMergedRefusesOpenMinors(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	e.finishState()
	e.withMinors(state.FindingOpen)
	e.refusedUnchanged("finish merged refused: open minor findings: final/review__a1#1 (reports/final__review.md);", func() error {
		return e.done("finish", model.StatusMerged, DoneOpts{})
	})
	// Accepted minors do not block merged.
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Findings[0].State = state.FindingAccepted
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	if _, rs := e.rs(); rs.Outcome != "merged" {
		t.Errorf("outcome %q", rs.Outcome)
	}
}

func TestDoneChartAbandonedAllowed(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	e.finishState()
	e.withMinors(state.FindingOpen)
	e.mustDone("finish", model.StatusAbandoned, DoneOpts{})
	if _, rs := e.rs(); rs.Outcome != "abandoned" || rs.Finished == nil {
		t.Errorf("outcome %q finished %v", rs.Outcome, rs.Finished)
	}
}

func TestDoneChartSkeletonError(t *testing.T) {
	e, s, _ := planReviewRunning(t)
	if err := os.WriteFile(s.Report, []byte("---\nstatus: pass\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.refusedUnchanged("front matter is YAML; use TOML between +++ lines", func() error {
		return e.done(graph.PlanReviewStep, "", DoneOpts{})
	})
	err := e.done(graph.PlanReviewStep, "", DoneOpts{})
	for _, want := range []string{"expected front matter:", `status = "pass | fixed | needs-human"`, "[[finding]]"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
}

// A final re-review's brief lists the open findings of its earlier
// attempts with their ids under ## Inputs (R9).
func TestDoneChartReReviewListsOpenFindings(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.step(d, "final/review").Brief)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "## Inputs") || !strings.Contains(string(b), "final/review__a1#1 (important) a.txt: bad") {
		t.Errorf("re-review brief lacks the open finding:\n%s", b)
	}
}

// A new plan-review episode, after the finished one is archived by a
// structural edit, names a proposed path that holds no file.
func TestDoneChartNewEpisodeFreshProposedPath(t *testing.T) {
	e, s, path := planReviewRunning(t)
	st, rs := e.rs()
	first := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	fixed := planText("feat", "demo", three("")...) + "\n#### A note the reviewer added.\n"
	if err := os.WriteFile(first, []byte(fixed), 0o644); err != nil {
		t.Fatal(err)
	}
	e.reportFor(s, "status = \"fixed\"\n")
	e.mustDone(graph.PlanReviewStep, "", DoneOpts{})
	e.agentDone(e.next(), graph.PlanReviewStep, reviewPass)
	e.step(e.next(), "task-1/implement")
	// A structural edit starts a new review episode.
	if err := os.WriteFile(path, []byte(strings.Replace(fixed, "**Goal:** demo", "**Goal:** demo, reshaped", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := e.step(e.next(), graph.PlanReviewStep)
	_, rs = e.rs()
	fresh := st.ProposedPlanPath(graph.PlanReviewStep, rs.Steps[graph.PlanReviewStep].Attempt)
	b, err := os.ReadFile(s2.Brief)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "Proposed plan: "+fresh) {
		t.Errorf("the new episode's brief does not name %s:\n%s", fresh, b)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Errorf("the new episode's proposed path %s holds a file (%v)", fresh, err)
	}
	if _, err := os.Stat(filepath.Dir(fresh)); err != nil {
		t.Errorf("proposed plan dir: %v", err)
	}
}

// The run summary carries the time spent per main phase (G62).
func TestDoneChartSummaryPhases(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	e.finishState()
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	_, rs := e.rs()
	sums, _, err := metrics.ReadRunSummaries(e.root)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sums, func(s metrics.RunSummary) bool { return s.Run == rs.ID })
	if i < 0 {
		t.Fatal("no run summary")
	}
	ph := sums[i].Phases
	if len(ph) < 2 || !strings.HasPrefix(ph[0], "planning: ") || !strings.HasPrefix(ph[len(ph)-1], "elapsed: ") {
		t.Errorf("summary phases = %q, want planning first and elapsed last", ph)
	}
	if e.hasLedger(state.KindNote, "phases: ") {
		t.Error("the phases still go to a ledger note")
	}
}
