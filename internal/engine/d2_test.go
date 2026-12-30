package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// replanReady drives leaf 1 of three("") over the diff limit, so the next
// decision emits task-1/replan.
func replanReady(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	e.step(e.next(), "task-1/replan")
	return e
}

// editPlan changes plan.md in place, as a plan-mode replan does.
func editPlan(t *testing.T, e *env) {
	t.Helper()
	plan := filepath.Join(e.root, "plan.md")
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, append(b, []byte("\n#### Split later.\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReplanArchivesRunningPlanReview(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		// An edit made while the replan runs is held (S8.7): it starts no
		// plan review and is not adopted before the replan's done.
		e := replanReady(t)
		editPlan(t, e)
		if ids := e.ids(e.next()); slices.Contains(ids, "plan-review") {
			t.Fatalf("an edit during the replan emitted plan-review: ready %v", ids)
		}
		if e.hasLedger(state.KindPlanDrift, "") {
			t.Fatal("an edit during the replan logged plan-drift before the replan's done")
		}
		e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
		if n := countLedger(e, state.KindReplan, "replanned task 1"); n != 1 || e.hasLedger(state.KindPlanDrift, "") {
			t.Errorf("after the replan: %d replan lines, drift %v", n, e.hasLedger(state.KindPlanDrift, ""))
		}

		// D2: a plan review runs when the replan starts. A structural edit
		// before the replan is emitted starts a review episode in the same
		// pass; the next pass sees the replan running and interrupts it.
		e = newEnv(t)
		e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
		e.startPlan(three("")...)
		s1 := e.step(e.next(), "task-1/implement")
		e.write("a.txt", "1\n2\n3\n4\n")
		e.reportFor(s1, writerDone)
		e.mustDone("task-1/implement", "", DoneOpts{})
		editPlan(t, e)
		d := e.next()
		e.step(d, "task-1/replan")
		pr := e.step(d, "plan-review")
		e.reportFor(pr, reviewPass)
		e.next()
		st, rs := e.rs()
		if rs.Steps["plan-review"] != nil {
			t.Fatal("the running plan-review is still live after the replan started")
		}
		e.assertArchivedNotRunning(rs, "plan-review@r1")
		ep := rs.Chart.Review.Episode
		// Its late result is refused as dropped, not as an unknown step.
		if err := e.done("plan-review", model.StatusPass, DoneOpts{}); !errors.Is(err, ErrResultDropped) {
			t.Fatalf("late plan-review result: %v", err)
		}
		if !e.hasLedger("note", "result of plan-review dropped") {
			t.Error("no drop note")
		}
		appendTo(t, filepath.Join(e.root, "plan.md"), "\nMore.\n")
		e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
		if !e.hasLedger(state.KindReplan, "replanned task 1") {
			t.Error("the changed plan was not adopted by the replan")
		}
		// After the replan the review is a new record at the next attempt, so
		// it never shares a report path with the interrupted one; the
		// archived record's files carry the episode names (D33).
		fresh := e.step(e.next(), "plan-review")
		_, rs = e.rs()
		if r := rs.Steps["plan-review"]; r.Attempt != 2 || fresh.Report == pr.Report {
			t.Errorf("plan-review after the replan: attempt %d, report %s; want attempt 2 with its own report", r.Attempt, fresh.Report)
		}
		suffix := fmt.Sprintf("__e%di1.md", ep)
		for _, path := range []string{st.BriefPath("plan-review", 1), st.ReportPath("plan-review", 1)} {
			if _, err := os.Stat(strings.TrimSuffix(path, ".md") + suffix); err != nil {
				t.Errorf("archived plan-review file not renamed: %v", err)
			}
		}
	})
	t.Run("finished", func(t *testing.T) {
		e := replanReady(t)
		editPlan(t, e)
		e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
		_, rs := e.rs()
		if rs.Steps["plan-review"] != nil || rs.Steps["plan-review@r1"] != nil {
			t.Errorf("a finished plan-review is not deleted: %v", sortedKeys(rs.Steps))
		}
		if err := e.done("plan-review", model.StatusPass, DoneOpts{}); err == nil || errors.Is(err, ErrResultDropped) {
			t.Errorf("result for a deleted finished plan-review: %v", err)
		}
	})
	t.Run("seed 41", func(t *testing.T) {
		// The fuzz episode that pinned D2 ends with no pass error. Its
		// stuck half (c.txt, d.txt of the dropped task 1.2) is W1-a, which
		// the D2 fix does not touch, so a violation is allowed only when a
		// remaining known-failing entry explains it.
		r := engineSeed(41).run(t)
		for _, v := range r.Violations {
			if ids := knownIDs(t, v, r); v.Invariant == "pass-error" || len(ids) == 0 {
				t.Errorf("engine seed 41: end %s, unexplained violation %v (known %v)", r.End, v, ids)
			}
		}
	})
}

// The agent of an interrupted plan review can report after the review was
// issued again. It read the old plan, so its report never passes the new
// review: not under its own path, and not handed over with --file (core spec
// 3.6 rule 4). Nor does any other report of an earlier review, under its
// episode name or through a link. The new review's own report does.
func TestInterruptedPlanReviewReportIsNotTheNewOne(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	s1 := e.step(e.next(), "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	editPlan(t, e)
	d := e.next()
	e.step(d, "task-1/replan")
	old := e.step(d, "plan-review")
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nMore.\n")
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	fresh := e.step(e.next(), "plan-review")

	e.reportFor(old, reviewPass)
	reports := filepath.Dir(old.Report)
	refused := []DoneOpts{{}, {ReportFile: old.Report}}
	// The names an episode rename gives the reports of a finished and of an
	// interrupted review (D33), and the report of another step.
	for _, name := range []string{"plan-review__e1.md", "plan-review__e1i1.md", "task-1__implement.md"} {
		path := filepath.Join(reports, name)
		if err := os.WriteFile(path, []byte(reviewPass), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "report.md")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		refused = append(refused, DoneOpts{ReportFile: path}, DoneOpts{ReportFile: link})
	}
	for _, opts := range refused {
		if err := e.done("plan-review", "", opts); err == nil {
			t.Fatalf("done with %+v took the report of the interrupted review", opts)
		}
		_, rs := e.rs()
		if r := rs.Steps["plan-review"]; r == nil || r.State != state.StepRunning {
			t.Fatalf("plan-review = %+v, want still running", r)
		}
	}
	e.reportFor(fresh, reviewPass)
	e.mustDone("plan-review", "", DoneOpts{})
	_, rs := e.rs()
	if !slices.Contains(rs.Chart.Config, "plan.approved") {
		t.Errorf("after the new review: config %v, want plan.approved", rs.Chart.Config)
	}
}

func TestReplanSamePlanKeepsDone(t *testing.T) {
	e := replanReady(t)
	_, before := e.rs()
	for _, id := range []string{"size-check", "batches", "plan-review"} {
		if before.Steps[id] == nil {
			t.Fatalf("%s missing before the replan", id)
		}
	}
	// The controller keeps the plan: no edit, no --plan.
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	_, rs := e.rs()
	if !e.hasLedger(state.KindReplanKept, graph.ReplanKeptText) {
		t.Error("no keep event")
	}
	if e.hasLedger("replan", "replanned task 1") {
		t.Error("the same plan counted as a replan")
	}
	for _, id := range []string{"size-check", "batches", "plan-review", "task-1/implement"} {
		if r := rs.Steps[id]; r == nil || r.State != state.StepDone {
			t.Errorf("%s not kept: %+v", id, r)
		}
		if rs.Steps[id+"@r1"] != nil {
			t.Errorf("%s archived", id)
		}
	}
	if rs.PlanVersion != before.PlanVersion || rs.PlanReviews != before.PlanReviews || len(rs.Batches) != len(before.Batches) {
		t.Errorf("plan v%d reviews %d batches %d, want v%d reviews %d batches %d",
			rs.PlanVersion, rs.PlanReviews, len(rs.Batches), before.PlanVersion, before.PlanReviews, len(before.Batches))
	}
	if rs.Items["1"].Replan != "" {
		t.Errorf("replan reason kept: %q", rs.Items["1"].Replan)
	}
	// The leaf goes on from its done implement step.
	ids := e.ids(e.next())
	for _, id := range ids {
		if id == "plan-review" || id == "task-1/implement" || id == "task-1/replan" {
			t.Errorf("%s emitted again after keeping the plan (ready %v)", id, ids)
		}
	}
}

// knownIDs returns the known-failing entries that explain v.
func knownIDs(t *testing.T, v oracle.Violation, r fuzz.Result) []string {
	t.Helper()
	k, err := oracle.LoadKnownFailing(filepath.Join(testdataDir, "known-failing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return k.Match(v, r.Facts())
}

// fixWrites drives leaf 1.1 (b.txt) through a failing code check to a fix
// that reports status and writes b.txt plus the undeclared c.txt.
func fixWrites(t *testing.T, status model.Status) *engineBackend {
	t.Helper()
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt"}}}}
	b := newEngineBackend(t, sc)
	driveTo(t, b, map[string]fuzz.Outcome{
		"task-1.1/implement":  {Status: model.StatusDone, Writes: []string{"b.txt"}},
		"task-1.1/code-check": {Exit: 1},
		"task-1.1/fix-1":      {Status: status, Writes: []string{"b.txt", "c.txt"}},
	})
	return b
}

func TestFixUndeclaredWritePromotes(t *testing.T) {
	t.Run("done", func(t *testing.T) {
		b := fixWrites(t, model.StatusDone)
		_, rs := b.e.rs()
		if r := rs.Items["1.1"].Replan; !strings.Contains(r, "c.txt") {
			t.Fatalf("fix result not promoted: replan reason %q", r)
		}
		// The W1-N3 episode: c.txt reaches a replan, so the run ends with
		// no unowned uncommitted path.
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		faults{fuzz.FeatUndeclared: {"c.txt"}, fuzz.FeatUndeclaredFix: {"c.txt"}}.note(d)
		r := fuzz.Run(b, d, enginePasses)
		if len(r.Violations) > 0 {
			t.Errorf("end %s, violations %v", r.End, r.Violations)
		}
	})
	t.Run("blocked", func(t *testing.T) {
		b := fixWrites(t, model.StatusBlockedReasoning)
		_, rs := b.e.rs()
		if r := rs.Items["1.1"].Replan; r != "" {
			t.Errorf("a blocked fix promoted: replan reason %q", r)
		}
	})
	// A fix that wrote an undeclared file while blocked and was then stopped
	// by a chase made the failed code check stale; the fix must still be
	// emitted again so its finished result promotes the undeclared file.
	t.Run("blocked then stopped by chase", func(t *testing.T) {
		b := fixWrites(t, model.StatusBlockedContext)
		// Emit the retry of task-1.1/fix-1, then advance past its deadline.
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		if got := oracle.ReadyIDs(d); !slices.Equal(got, []string{"task-1.1/fix-1"}) {
			t.Fatalf("after blocked-context: ready = %v, want [task-1.1/fix-1]", got)
		}
		b.Advance(31 * time.Minute)
		chase := readyStep(t, b, "chase/task-1.1/fix-1")
		if err := b.Finish(chase, fuzz.Outcome{Status: model.StatusStopped, Writes: []string{"b.txt"}}); err != nil {
			t.Fatal(err)
		}
		// Next pass must re-emit task-1.1/fix-1, not skip to code-check.
		d, err = b.Next()
		if err != nil {
			t.Fatal(err)
		}
		if got := oracle.ReadyIDs(d); !slices.Equal(got, []string{"task-1.1/fix-1"}) {
			t.Fatalf("after stopped chase: ready = %v, want [task-1.1/fix-1]", got)
		}
		if err := b.Finish(d.Ready[0].Step, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"b.txt"}}); err != nil {
			t.Fatal(err)
		}
		_, rs := b.e.rs()
		if r := rs.Items["1.1"].Replan; !strings.Contains(r, "c.txt") {
			t.Fatalf("re-emitted fix did not promote c.txt: replan reason %q", r)
		}
		dr := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		faults{fuzz.FeatUndeclared: {"c.txt"}, fuzz.FeatUndeclaredFix: {"c.txt"}}.note(dr)
		r := fuzz.Run(b, dr, enginePasses)
		if r.End != fuzz.EndDone || len(r.Violations) > 0 {
			t.Errorf("end %s, violations %v", r.End, r.Violations)
		}
	})
}

// countLedger counts the ledger events of kind whose text holds substr.
func countLedger(e *env, kind, substr string) int {
	n := 0
	for _, ev := range e.ledger() {
		if ev.Kind == kind && strings.Contains(ev.Text, substr) {
			n++
		}
	}
	return n
}

// A rename collision in done's chart pass keeps the recorded result, drops
// the pass's other changes and lines, and returns success; the next pass
// replays the chart pass and asks human/stuck (S17.8).
func TestDoneRenameCollisionKeepsRecord(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "one\n")
	e.reportFor(s1, writerDone)
	st, before := e.rs()
	// A structural edit starts a new review episode in done's chart pass,
	// which renames the finished review's brief; its target exists.
	editPlan(t, e)
	brief := st.BriefPath("plan-review", 1)
	target := strings.TrimSuffix(brief, ".md") + fmt.Sprintf("__e%d.md", before.Chart.Review.Episode)
	if err := os.WriteFile(target, []byte("in the way\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines := len(e.ledger())
	e.mustDone("task-1/implement", "", DoneOpts{})
	_, rs := e.rs()
	if r := rs.Steps["task-1/implement"]; r == nil || r.State != state.StepDone {
		t.Fatalf("the result was not recorded: %+v", r)
	}
	if rs.PlanVersion != before.PlanVersion || rs.Chart.Pass != before.Chart.Pass ||
		!slices.Equal(rs.Chart.Config, before.Chart.Config) {
		t.Errorf("the chart pass's changes were saved: v%d pass %d config %v, want v%d pass %d config %v",
			rs.PlanVersion, rs.Chart.Pass, rs.Chart.Config, before.PlanVersion, before.Chart.Pass, before.Chart.Config)
	}
	for _, ev := range e.ledger()[lines:] {
		if ev.Key != "" {
			t.Errorf("a keyed line of the stopped chart pass was written: %+v", ev)
		}
	}
	if ids := e.ids(e.next()); !slices.Contains(ids, "human/stuck") {
		t.Errorf("next after the collision: ready %v, want human/stuck", ids)
	}
}
