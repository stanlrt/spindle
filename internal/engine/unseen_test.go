package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// A commit takes only files and contents that a review saw. When the commit
// would take another one, the review runs again (S11.5, D12); when it would
// not, the review stands.

const firstReview = "task-1.1/review"

// attempts is the number of times the live record of step id ran.
func (b *engineBackend) attempts(id string) int {
	b.e.t.Helper()
	_, rs := b.e.rs()
	if r := rs.Steps[id]; r != nil {
		return r.Attempt
	}
	return 0
}

// shownIn is what the package of attempt n of review id shows.
func (b *engineBackend) shownIn(id string, n int) []string {
	b.e.t.Helper()
	pkg, err := os.ReadFile(b.store.PackagePath(id, n))
	if err != nil {
		b.e.t.Fatal(err)
	}
	return sortedNames(packageFiles(string(pkg)))
}

func sortedNames[V any](m map[string]V) []string {
	var out []string
	for f := range m {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// mustPass finishes the review s with pass.
func mustPass(t *testing.T, b *engineBackend, s model.Step) {
	t.Helper()
	if err := b.Finish(s, fuzz.Outcome{Status: model.StatusPass}); err != nil {
		t.Fatalf("finish %s: %v", s.ID, err)
	}
}

// adoptEdit rewrites the plan to sc, adopts it in one pass and passes the plan
// review it starts.
func adoptEdit(t *testing.T, b *engineBackend, sc fuzz.Scenario) {
	t.Helper()
	replanTo(t, b, sc)
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
}

// mustCommitReviewed runs b to its end and wants one commit of task 1.1 that
// holds files, after n reviews of which the last showed every one of them.
func mustCommitReviewed(t *testing.T, b *engineBackend, d *fuzz.Driver, n int, files ...string) {
	t.Helper()
	mustFinishClean(t, b, adoptRunning(b, d), files...)
	_, rs := b.e.rs()
	got := strings.Fields(b.e.git("show", "--name-only", "--format=", rs.Items["1.1"].CommitSHA))
	if !slices.Equal(got, files) {
		t.Errorf("task 1.1 commit holds %v, want %v", got, files)
	}
	if a := b.attempts(firstReview); a != n {
		t.Fatalf("%s ran %d times, want %d", firstReview, a, n)
	}
	if shown := b.shownIn(firstReview, n); !slices.Equal(shown, files) {
		t.Errorf("the last package shows %v, want %v", shown, files)
	}
}

// eachReviewState runs f with the review of task 1.1 still running, and with
// the review passed and its commit not made yet.
func eachReviewState(t *testing.T, f func(t *testing.T, end func(*engineBackend, model.Step))) {
	t.Run("while the review runs", func(t *testing.T) { f(t, func(*engineBackend, model.Step) {}) })
	t.Run("after the review passed", func(t *testing.T) {
		f(t, func(b *engineBackend, rv model.Step) { mustPass(t, b, rv) })
	})
}

// A plan edit moves the written a.txt from task 2.1 to task 1.1, whose review
// started without it.
func TestFileMovedToATaskUnderReview(t *testing.T) {
	eachReviewState(t, func(t *testing.T, end func(*engineBackend, model.Step)) {
		b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"c.txt", "a.txt"}}))
		driveTo(t, b, map[string]fuzz.Outcome{
			"task-2.1/implement": {Status: model.StatusBlockedContext, Writes: []string{"a.txt"}},
			"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt"}},
		})
		rv := reviewOf(t, b)
		end(b, rv)
		adoptEdit(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"c.txt"}}))
		mustCommitReviewed(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), 2, "a.txt", "b.txt")
	})
}

// reviewOf runs passes until the review of task 1.1 is ready, and finishes
// only the steps of task 1.1.
func reviewOf(t *testing.T, b *engineBackend) model.Step {
	t.Helper()
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	pl, err := b.sc.Plan()
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == firstReview {
				return a.Step
			}
			if strings.HasPrefix(a.Step.ID, "task-1.1/") {
				if err := b.Finish(a.Step, benign.Outcome(a.Step, pl)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Fatalf("%s never ready", firstReview)
	return model.Step{}
}

// Task 1.1 wrote a.txt, an edit gave it to task 2.1 before the review of task
// 1.1 started, and a second edit gives it back.
func TestFileGivenAwayAndBack(t *testing.T) {
	eachReviewState(t, func(t *testing.T, end func(*engineBackend, model.Step)) {
		b, d, rv := handedBeforeReview(t)
		end(b, rv)
		adoptEdit(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt"}}))
		mustCommitReviewed(t, b, d, 2, "a.txt", "b.txt")
	})
}

// The plan drops task 1.1 with its review, then declares it again with a.txt
// too, which the review did not show.
func TestDroppedTaskDeclaredAgainWithOneMoreFile(t *testing.T) {
	eachReviewState(t, func(t *testing.T, end func(*engineBackend, model.Step)) {
		b, d, rv := handedBeforeReview(t)
		end(b, rv)
		other := fuzz.TaskSpec{ID: "3.1", Files: []string{"d.txt"}}
		adoptEdit(t, b, leavesPlan(other))
		adoptEdit(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, other))
		mustCommitReviewed(t, b, d, 2, "a.txt", "b.txt")
	})
}

// Something writes the declared b.txt while its review runs: the package
// showed the old content.
func TestWriteDuringATaskReview(t *testing.T) {
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}))
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	rv := reviewOf(t, b)
	if err := b.write("by-hand", []string{"b.txt"}); err != nil {
		t.Fatal(err)
	}
	mustPass(t, b, rv)
	mustCommitReviewed(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), 2, "b.txt")
	if !b.e.hasLedger(state.KindNote, "b.txt") || !b.e.hasLedger(state.KindNote, "review is stale") {
		t.Error("the ledger does not name the file that made the review stale")
	}
}

// A review whose files did not change stands: a needless review costs tokens.
func TestReviewOfUnchangedFilesStands(t *testing.T) {
	both := leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt"}})
	reviewed := func(t *testing.T) *engineBackend {
		t.Helper()
		b := newEngineBackend(t, both)
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		finishPlanReview(t, b, d)
		mustPass(t, b, reviewOf(t, b))
		return b
	}
	benign := func() *fuzz.Driver { return fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign) }
	t.Run("a shown file given away", func(t *testing.T) {
		b := reviewed(t)
		adoptEdit(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt", "a.txt"}}))
		mustFinishClean(t, b, adoptRunning(b, benign()), "a.txt", "b.txt")
		if n := b.attempts(firstReview); n != 1 {
			t.Errorf("%s ran %d times, want 1", firstReview, n)
		}
	})
	t.Run("a new file that nobody wrote", func(t *testing.T) {
		b := reviewed(t)
		replanTo(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt", "e.txt"}}, both.Leaves[1]))
		mustCommitReviewed(t, b, benign(), 1, "a.txt", "b.txt")
	})
	t.Run("a failed review whose file was written goes to the fixer", func(t *testing.T) {
		b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}))
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		finishPlanReview(t, b, d)
		rv := reviewOf(t, b)
		if err := b.write("by-hand", []string{"b.txt"}); err != nil {
			t.Fatal(err)
		}
		if err := b.Finish(rv, fuzz.Outcome{Status: model.StatusFail, Severity: report.SeverityImportant}); err != nil {
			t.Fatal(err)
		}
		if err := b.Finish(readyStep(t, b, "task-1.1/code-check"), fuzz.Outcome{}); err != nil {
			t.Fatal(err)
		}
		readyStep(t, b, "task-1.1/fix-1")
	})
}

// A write at every review never commits unreviewed and never repeats the
// review without end: the run asks a human, and each answer allows one more.
func TestReviewsDoNotRepeatWithoutEnd(t *testing.T) {
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}))
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	ask := graph.HumanTaskStep("review", "1.1")
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	// until finishes steps, and writes b.txt during each review, until the
	// human step is ready.
	until := func() model.Step {
		t.Helper()
		for range 30 {
			d, err := b.Next()
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range d.Ready {
				if a.Step.ID == ask {
					return a.Step
				}
				if a.Step.ID == firstReview {
					if err := b.write("reviewer", []string{"b.txt"}); err != nil {
						t.Fatal(err)
					}
				}
				if err := b.Finish(a.Step, benign.Outcome(a.Step, nil)); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Fatalf("%s never ready after %d reviews", ask, b.attempts(firstReview))
		return model.Step{}
	}
	h := until()
	if n := b.attempts(firstReview); n != 3 {
		t.Errorf("%s ran %d times before the question, want 3", firstReview, n)
	}
	if !strings.Contains(h.Reason, "b.txt") {
		t.Errorf("reason %q does not name b.txt", h.Reason)
	}
	b.answerNote(h, "go on")
	h = until()
	if n := b.attempts(firstReview); n != 4 {
		t.Errorf("%s ran %d times after one answer, want 4", firstReview, n)
	}
	b.answerNote(h, "stopped the writer")
	mustCommitReviewed(t, b, benign, 5, "b.txt")
}

// The same bound holds for the final reviews of a wave.
func TestFinalReviewsDoNotRepeatWithoutEnd(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	drives(t, b, map[string]fuzz.Outcome{"final/review": {Status: model.StatusFail, Severity: report.SeverityImportant}},
		map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusDone, Writes: []string{"a.txt"}}})
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	for range 10 {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == graph.HumanFinalReviewStep {
				// The first review, the one after the wave, and two reruns.
				if n := b.attempts("final/review"); n != 4 {
					t.Errorf("final/review ran %d times before the question, want 4", n)
				}
				b.answerNote(a.Step, "stopped the writer")
				mustFinishClean(t, b, benign, "a.txt", "b.txt")
				return
			}
			if a.Step.ID == graph.FinalReviewStep {
				if err := b.write("reviewer", []string{"a.txt"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.Finish(a.Step, benign.Outcome(a.Step, nil)); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatalf("%s never ready after %d reviews", graph.HumanFinalReviewStep, b.attempts("final/review"))
}

// answerNote answers the human step s, which has no question, with a note.
func (b *engineBackend) answerNote(s model.Step, note string) {
	b.e.t.Helper()
	path := b.e.t.TempDir() + "/answer.md"
	if err := os.WriteFile(path, []byte("+++\nnote = \""+note+"\"\n+++\n"), 0o644); err != nil {
		b.e.t.Fatal(err)
	}
	if err := Done(context.Background(), b.root(), s.ID, model.StatusAnswered, DoneOpts{ReportFile: path}, b.e.opts()); err != nil {
		b.e.t.Fatal(err)
	}
}

// oneLeaf is a run of one task that owns a.txt and b.txt.
var oneLeaf = leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"a.txt", "b.txt"}})

// drives drives b through os, one map after the other.
func drives(t *testing.T, b *engineBackend, os ...map[string]fuzz.Outcome) {
	t.Helper()
	for _, o := range os {
		driveTo(t, b, o)
	}
}

// The human accepted a failed final review. The wave for a red gate then ends
// blocked after it wrote a file: the review runs again before the commit, once.
func TestAcceptedFinalReviewSeesALaterBlockedWave(t *testing.T) {
	accepted := func(t *testing.T, writes ...string) *engineBackend {
		t.Helper()
		b := newEngineBackend(t, oneLeaf)
		drives(t, b,
			map[string]fuzz.Outcome{"final/review": {Status: model.StatusFail, Severity: report.SeverityImportant}},
			map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusBlockedContext}},
			map[string]fuzz.Outcome{"human/fix-waves": {Status: model.StatusAnswered, Accept: true}},
			map[string]fuzz.Outcome{"gate/lint": {Exit: 1}},
			map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusBlockedContext, Writes: writes}},
		)
		return b
	}
	for name, file := range map[string]string{"a file the review did not cite": "b.txt", "a new file": "c.txt"} {
		t.Run(name, func(t *testing.T) {
			b := accepted(t, file)
			mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt", "c.txt")
			if n := b.attempts("final/review"); n != 2 {
				t.Errorf("final/review ran %d times, want 2", n)
			}
		})
	}
	t.Run("no file", func(t *testing.T) {
		b := accepted(t)
		readyStep(t, b, graph.HumanFixWavesStep)
		if n := b.attempts("final/review"); n != 1 {
			t.Errorf("final/review ran %d times, want 1", n)
		}
	})
}

// The answer stop accepts the branch as it is at the answer. An edit after it
// sends the run back from the commit to the review.
func TestEditAfterTheStopAnswerIsReviewed(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	drives(t, b,
		map[string]fuzz.Outcome{"final/review": {Status: model.StatusFail, Severity: report.SeverityImportant}},
		map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusBlockedContext}},
		map[string]fuzz.Outcome{"human/fix-waves": {Status: model.StatusAnswered, Accept: true}},
	)
	if err := b.write("by-hand", []string{"b.txt"}); err != nil {
		t.Fatal(err)
	}
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
	if n := b.attempts("final/review"); n != 2 {
		t.Errorf("final/review ran %d times, want 2", n)
	}
}

// In quick mode no final/review sees a wave, so the refactor review does.
func TestQuickRefactorReviewSeesALaterWave(t *testing.T) {
	b := newQuickEngineBackend(t, quickW1bPlan("a.go"))
	drives(t, b,
		map[string]fuzz.Outcome{"gate/lint": {Exit: 1}},
		map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusDone, Writes: []string{"b.go"}}},
	)
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.go", "b.go")
	if n := b.attempts("final/refactor"); n != 2 {
		t.Errorf("final/refactor ran %d times, want 2", n)
	}
}

// A final review that passed does not cover a file that a later wave added.
func TestPassedFinalReviewSeesANewFileOfAWave(t *testing.T) {
	for _, status := range []model.Status{model.StatusDone, model.StatusBlockedContext} {
		t.Run(string(status), func(t *testing.T) {
			b := newEngineBackend(t, oneLeaf)
			drives(t, b,
				map[string]fuzz.Outcome{"gate/lint": {Exit: 1}},
				map[string]fuzz.Outcome{"final/fix-1": {Status: status, Writes: []string{"c.txt"}}},
			)
			mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "c.txt")
			if n := b.attempts("final/review"); n != 2 {
				t.Errorf("final/review ran %d times, want 2", n)
			}
		})
	}
}

// waveCommits names the content of a wave commit that no final review saw.
func TestWaveCommitsNamesUnseenContent(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	drives(t, b, map[string]fuzz.Outcome{"final/review": {Status: model.StatusPass}})
	for i, c := range []struct{ text, want string }{{b.last["a.txt"], ""}, {"other\n", "a.txt"}} {
		b.e.write("a.txt", "between\n")
		b.e.git("commit", "-q", "-m", "between", "--", "a.txt")
		b.e.write("a.txt", c.text)
		b.e.git("commit", "-q", "-m", "wave\n\nSpindle-Wave: 9", "--", "a.txt")
		_, rs := b.e.rs()
		vs, err := b.waveCommits(context.Background(), rs)
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "" && len(vs) > 0 || c.want != "" && (len(vs) != 1 || !strings.HasSuffix(vs[0].Detail, ": "+c.want)) {
			t.Errorf("commit %d: %v, want unseen %q", i+1, vs, c.want)
		}
	}
}

// reviewsIn counts the reviews a run issued.
func reviewsIn(trace []string) map[string]int {
	out := map[string]int{}
	for _, line := range trace {
		for _, id := range strings.Fields(line) {
			if id == graph.PlanReviewStep || graph.IsFinalReview(id) || strings.HasSuffix(id, "/review") {
				out[id]++
			}
		}
	}
	return out
}

// A run without faults issues each review once.
func TestNormalRunIssuesEachReviewOnce(t *testing.T) {
	b := newEngineBackend(t, benignTwoLeaf)
	r := fuzz.Run(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses)
	if r.End != fuzz.EndDone || len(r.Violations) > 0 {
		t.Fatalf("end %s, violations %v", r.End, r.Violations)
	}
	got := reviewsIn(r.Trace)
	want := []string{"final/refactor", "final/review", "plan-review", "task-1.1/review", "task-2.1/review"}
	if ids := sortedNames(got); !slices.Equal(ids, want) {
		t.Errorf("reviews %v, want %v", ids, want)
	}
	for id, n := range got {
		if n != 1 {
			t.Errorf("%s was issued %d times, want 1", id, n)
		}
	}
}

// edit writes content to file f by hand and expects it in HEAD at the end.
func (b *engineBackend) edit(f, content string) {
	b.e.t.Helper()
	if err := b.writeFile(filepath.Join(b.root(), f), content); err != nil {
		b.e.t.Fatal(err)
	}
	b.last[f] = content
}

// reach finishes every ready step benignly until step id is ready, and returns
// it unfinished. The other steps of that pass are finished.
func reach(t *testing.T, b *engineBackend, id string) model.Step {
	t.Helper()
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	pl, err := plan.ParseFile(b.planPath)
	if err != nil {
		t.Fatal(err)
	}
	for range 25 {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		var found *model.Step
		for _, a := range d.Ready {
			if a.Step.ID == id {
				found = &a.Step
				continue
			}
			if err := b.Finish(a.Step, benign.Outcome(a.Step, pl)); err != nil {
				t.Fatalf("finish %s: %v", a.Step.ID, err)
			}
		}
		if found != nil {
			return *found
		}
	}
	t.Fatalf("%s never ready", id)
	return model.Step{}
}

// packageOf is the text of the package of attempt n of review id.
func (b *engineBackend) packageOf(id string, n int) string {
	b.e.t.Helper()
	pkg, err := os.ReadFile(b.store.PackagePath(id, n))
	if err != nil {
		b.e.t.Fatal(err)
	}
	return string(pkg)
}

// mustFinish finishes step s with outcome o.
func mustFinish(t *testing.T, b *engineBackend, s model.Step, o fuzz.Outcome) {
	t.Helper()
	if err := b.Finish(s, o); err != nil {
		t.Fatalf("finish %s: %v", s.ID, err)
	}
}

var failImportant = fuzz.Outcome{Status: model.StatusFail, Severity: report.SeverityImportant}

// The commit of a task takes a declared file as a whole, so its package shows
// an edit that was there before the first writer started.
func TestPackageShowsAnEditFromBeforeTheTask(t *testing.T) {
	for name, during := range map[string]func(b *engineBackend){
		"the file had an edit": func(b *engineBackend) { b.edit("b.txt", "top\nbottom\n") },
		"the writer committed a part itself": func(b *engineBackend) {
			b.e.git("add", "b.txt")
			b.e.git("commit", "-q", "-m", "part", "--", "b.txt")
			b.edit("b.txt", "top\nbottom\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}))
			d, err := b.Next()
			if err != nil {
				t.Fatal(err)
			}
			b.edit("b.txt", "top\n")
			finishPlanReview(t, b, d)
			impl := reach(t, b, "task-1.1/implement")
			during(b)
			mustFinish(t, b, impl, fuzz.Outcome{Status: model.StatusDone})
			mustPass(t, b, reach(t, b, firstReview))
			pkg := b.packageOf(firstReview, 1)
			for _, line := range []string{"\n+top\n", "\n+bottom\n"} {
				if !strings.Contains(pkg, line) {
					t.Errorf("the package does not show %q:\n%s", line, pkg)
				}
			}
			mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "b.txt")
			if n := b.attempts(firstReview); n != 1 {
				t.Errorf("%s ran %d times, want 1", firstReview, n)
			}
		})
	}
}

// A file is edited after the package of the first final review was built and
// before the wave starts. The wave commit takes that edit, so the package after
// the wave shows it.
func TestPackageAfterAWaveShowsAnEditFromBeforeIt(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	rv := reach(t, b, "final/review")
	old := b.last["b.txt"]
	b.edit("b.txt", "top\n"+old)
	mustFinish(t, b, rv, failImportant)
	fix := reach(t, b, "final/fix-1")
	b.edit("b.txt", "top\n"+old+"bottom\n")
	mustFinish(t, b, fix, fuzz.Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
	mustPass(t, b, reach(t, b, "final/review"))
	pkg := b.packageOf("final/review", 2)
	for _, line := range []string{"fix-wave delta", "\n+top\n", "\n+bottom\n"} {
		if !strings.Contains(pkg, line) {
			t.Errorf("the package after the wave does not show %q:\n%s", line, pkg)
		}
	}
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
}

// A quick change of documents only needs no final review, but the edits of a
// wave do: nothing else would review them.
func TestQuickDocsWaveIsReviewed(t *testing.T) {
	afterWave := func(t *testing.T, writes ...string) *engineBackend {
		t.Helper()
		b := newQuickEngineBackend(t, quickW1bPlan("notes.md"))
		drives(t, b,
			map[string]fuzz.Outcome{"gate/lint": {Exit: 1}},
			map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusDone, Writes: writes}},
		)
		return b
	}
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	t.Run("a wave that wrote a file", func(t *testing.T) {
		b := afterWave(t, "other.md")
		p, err := openPass(context.Background(), b.root(), b.e.opts(), false)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.runCommit(graph.Action{Step: model.Step{ID: "final/commit-1"}}, &state.StepRecord{ID: "final/commit-1"})
		p.close()
		if err == nil || !strings.Contains(err.Error(), "final/refactor has not reviewed other.md") {
			t.Errorf("a wave commit without a review: error %v, want a refusal that names other.md", err)
		}
		mustFinishClean(t, b, benign, "notes.md", "other.md")
		if n := b.attempts("final/refactor"); n != 1 {
			t.Errorf("final/refactor ran %d times, want 1", n)
		}
	})
	t.Run("a wave that wrote nothing", func(t *testing.T) {
		b := afterWave(t)
		mustFinishClean(t, b, benign, "notes.md")
		if n := b.attempts("final/refactor"); n != 0 {
			t.Errorf("final/refactor ran %d times, want 0", n)
		}
	})
}

// The fixer of a parent has no review of its own. A plan edit adds a parent
// after the final review passed, so the final review runs again after the
// commit of that fix.
func TestFinalReviewSeesAParentFixAfterIt(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", fuzz.ConfigText)
	first := []tk{r3parent("1"), r3leaf("1.1", "a.txt")}
	e.startPlan(first...)
	b := attachEngineBackend(e)
	drives(t, b, map[string]fuzz.Outcome{"gate/lint": {}})
	if n := b.attempts("final/review"); n != 1 {
		t.Fatalf("final/review ran %d times before the plan edit, want 1", n)
	}
	e.write("plan.md", planText("feat", "demo", append(first,
		tk{"2", "Parent", "", "integration_test = \"true\"\nrisk = []\n"}, r3leaf("2.1", "c.txt"))...))
	drives(t, b,
		map[string]fuzz.Outcome{"parent-2/check": {Exit: 1}},
		map[string]fuzz.Outcome{"parent-2/fix-1": {Status: model.StatusDone, Writes: []string{"c.txt"}}},
	)
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "c.txt")
	if n := b.attempts("final/review"); n != 2 {
		t.Fatalf("final/review ran %d times, want 2", n)
	}
	if want := "+" + b.last["c.txt"]; !strings.Contains(b.packageOf("final/review", 2), want) {
		t.Errorf("the last package does not show the parent fix %q", want)
	}
}

// A gate that writes a tracked file at each run makes the final reviews and
// itself stale each time. After two reruns the run asks the human and names the
// file and the gate.
func TestAGateThatWritesDoesNotRepeatTheFinalReviews(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	pl, err := b.sc.Plan()
	if err != nil {
		t.Fatal(err)
	}
	for range 40 {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			if a.Step.ID == graph.HumanFinalReviewStep {
				if n := b.attempts("final/review"); n != 3 {
					t.Errorf("final/review ran %d times before the question, want 3", n)
				}
				for _, want := range []string{"a.txt", "gate/lint"} {
					if !strings.Contains(a.Step.Reason, want) {
						t.Errorf("reason %q does not name %s", a.Step.Reason, want)
					}
				}
				return
			}
			mustFinish(t, b, a.Step, benign.Outcome(a.Step, pl))
			if a.Step.ID == "gate/lint" {
				if err := b.write("gate", []string{"a.txt"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Fatalf("no question after %d reviews", b.attempts("final/review"))
}

// The answer stop accepts the branch as it is then, also a file that the
// failed review cites (a.txt) and that the human edited before the answer.
func TestStopAcceptsAnEditFromBeforeTheAnswer(t *testing.T) {
	for _, file := range []string{"a.txt", "b.txt"} {
		t.Run(file, func(t *testing.T) {
			b := newEngineBackend(t, oneLeaf)
			drives(t, b,
				map[string]fuzz.Outcome{"final/review": failImportant},
				map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusBlockedContext, Writes: []string{"a.txt"}}},
				map[string]fuzz.Outcome{"final/review": failImportant},
			)
			ask := reach(t, b, graph.HumanFixWavesStep)
			b.edit(file, "by hand\n")
			mustFinish(t, b, ask, fuzz.Outcome{Status: model.StatusAnswered, Accept: true})
			mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt")
			if n := b.attempts("final/review"); n != 2 {
				t.Errorf("final/review ran %d times, want 2", n)
			}
		})
	}
}

// A file changes while a final review after a wave runs, and the review fails.
// Its findings need a wave or a human, not the same review again. The question
// names the file, and the package after the next wave shows the edit.
func TestFailedFinalReviewWithAnUnseenEdit(t *testing.T) {
	question := func(t *testing.T) (*engineBackend, model.Step) {
		t.Helper()
		b := newEngineBackend(t, oneLeaf)
		drives(t, b,
			map[string]fuzz.Outcome{"final/review": failImportant},
			map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusDone, Writes: []string{"a.txt"}}},
		)
		rv := reach(t, b, "final/review")
		b.edit("b.txt", "by hand\n")
		mustFinish(t, b, rv, failImportant)
		ask := readyStep(t, b, graph.HumanFixWavesStep)
		if n := b.attempts("final/review"); n != 2 {
			t.Errorf("final/review ran %d times before the question, want 2", n)
		}
		if !strings.Contains(ask.Reason, "b.txt") {
			t.Errorf("reason %q does not name the unseen b.txt", ask.Reason)
		}
		return b, ask
	}
	t.Run("wave", func(t *testing.T) {
		b, ask := question(t)
		mustFinish(t, b, ask, fuzz.Outcome{Status: model.StatusAnswered})
		drives(t, b, map[string]fuzz.Outcome{"final/fix-2": {Status: model.StatusDone, Writes: []string{"a.txt"}}})
		mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
		if shown := b.shownIn("final/review", 3); !slices.Contains(shown, "b.txt") {
			t.Errorf("the package after the wave shows %v, want b.txt too", shown)
		}
	})
	t.Run("stop", func(t *testing.T) {
		b, ask := question(t)
		mustFinish(t, b, ask, fuzz.Outcome{Status: model.StatusAnswered, Accept: true})
		mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "a.txt", "b.txt")
		if n := b.attempts("final/review"); n != 2 {
			t.Errorf("final/review ran %d times, want 2", n)
		}
	})
}

// While the review of task 1.1 runs, task 2.1 fixes and commits a file, and a
// plan edit then declares that file for task 1.1 too. The commit of task 1.1
// does not take it, so the review stands.
func TestReviewStandsWhenACommittedFileIsAdded(t *testing.T) {
	two := fuzz.TaskSpec{ID: "2.1", Files: []string{"e.txt"}}
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}, two))
	d, err := b.Next()
	if err != nil {
		t.Fatal(err)
	}
	finishPlanReview(t, b, d)
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	pl, err := b.sc.Plan()
	if err != nil {
		t.Fatal(err)
	}
	var rv *model.Step
	fixed := false
	committed := func() bool { _, rs := b.e.rs(); it := rs.Items["2.1"]; return it != nil && it.Committed }
	for pass := 0; pass < 20 && (rv == nil || !committed()); pass++ {
		if d, err = b.Next(); err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			switch {
			case a.Step.ID == firstReview:
				rv = &a.Step
			case rv == nil && a.Step.ID == "task-2.1/review":
				t.Fatal("the review of task 1.1 is not out before the review of task 2.1")
			case !fixed && a.Step.ID == "task-2.1/review":
				fixed = true
				mustFinish(t, b, a.Step, failImportant)
			default:
				mustFinish(t, b, a.Step, benign.Outcome(a.Step, pl))
			}
		}
	}
	if rv == nil || !fixed || !committed() {
		t.Fatal("task 2.1 did not fix and commit while the review of task 1.1 ran")
	}
	replanTo(t, b, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "e.txt"}}, two))
	mustPass(t, b, *rv)
	mustCommitReviewed(t, b, benign, 1, "b.txt")
}

// The question whether a review may run again closes when the file goes back to
// the reviewed content while it is open.
func TestReviewQuestionClosesWhenItsCauseIsGone(t *testing.T) {
	b := newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}))
	ask := graph.HumanTaskStep("review", "1.1")
	var reviewed string
	for range 3 {
		rv := reach(t, b, firstReview)
		reviewed = b.last["b.txt"]
		if err := b.write("reviewer", []string{"b.txt"}); err != nil {
			t.Fatal(err)
		}
		mustPass(t, b, rv)
	}
	reach(t, b, ask)
	b.edit("b.txt", reviewed)
	mustFinishClean(t, b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), "b.txt")
	_, rs := b.e.rs()
	for id, r := range rs.Steps {
		if graph.IsHumanStep(id) && r.State == state.StepRunning {
			t.Errorf("%s still runs after the run finished", id)
		}
	}
	if rs.Steps[ask+state.ArchiveMarker+"1"] == nil {
		t.Errorf("%s was not archived", ask)
	}
}

// rewriteAtCommit installs a git hook that adds the line "hook" to file f in
// the next commit.
func rewriteAtCommit(t *testing.T, b *engineBackend, f string) {
	t.Helper()
	hook := filepath.Join(b.root(), ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nrm -f \"$0\"\necho hook >> " + f + "\ngit add " + f + "\n"
	if err := os.WriteFile(hook, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A git hook can put content into a commit that no review has seen. The next
// final review shows it, and the ledger says so.
func TestFinalReviewSeesWhatAHookCommitted(t *testing.T) {
	check := func(t *testing.T, b *engineBackend, file, review string, n int) {
		t.Helper()
		reach(t, b, review)
		if got := b.attempts(review); got != n {
			t.Fatalf("%s is at attempt %d, want %d", review, got, n)
		}
		if pkg := b.packageOf(review, n); !strings.Contains(pkg, "\n+hook\n") {
			t.Errorf("the package does not show the line of the hook:\n%s", pkg)
		}
		if !b.e.hasLedger(state.KindNote, "holds "+file+" with content that no review has seen") {
			t.Error("the ledger does not name the file the hook changed")
		}
	}
	t.Run("task commit", func(t *testing.T) {
		b := newEngineBackend(t, oneLeaf)
		rv := reach(t, b, firstReview)
		rewriteAtCommit(t, b, "b.txt")
		mustPass(t, b, rv)
		check(t, b, "b.txt", "final/review", 1)
	})
	t.Run("wave commit of a quick docs run", func(t *testing.T) {
		b := newQuickEngineBackend(t, quickW1bPlan("notes.md"))
		drives(t, b,
			map[string]fuzz.Outcome{"gate/lint": {Exit: 1}},
			map[string]fuzz.Outcome{"final/fix-1": {Status: model.StatusDone, Writes: []string{"other.md"}}},
		)
		rv := reach(t, b, "final/refactor")
		rewriteAtCommit(t, b, "other.md")
		mustPass(t, b, rv)
		check(t, b, "other.md", "final/refactor", 2)
	})
}

// notShown wants diffs that lead from a committed content to the content of
// the commit, and names a file whose diff hides an edit in its base.
func TestNotShownWantsTheWholeChange(t *testing.T) {
	b := newEngineBackend(t, oneLeaf)
	_, rs := b.e.rs()
	commit := func(text string) string {
		b.e.write("a.txt", text)
		b.e.git("add", "a.txt")
		b.e.git("commit", "-q", "-m", "x", "--", "a.txt")
		return strings.TrimSpace(b.e.git("rev-parse", "HEAD"))
	}
	blob := func(rev string) string { return strings.TrimSpace(b.e.git("rev-parse", rev+":a.txt"))[:7] }
	one := commit("one\n")
	other := commit("one\ntwo\nthree\n") // an uncommitted state in the cases below
	b.e.git("reset", "-q", "--hard", one)
	sha := commit("one\ntwo\n")
	from, mid, to := blob(one), blob(other), blob(sha)
	for _, c := range []struct {
		name     string
		shown    []fileDiff
		accepted string
		want     bool
	}{
		{"nothing", nil, "", true},
		{"the whole change", []fileDiff{{"a.txt", from, to}}, "", false},
		{"in two steps", []fileDiff{{"a.txt", from, mid}, {"a.txt", mid, to}}, "", false},
		{"a base with an edit nobody saw", []fileDiff{{"a.txt", mid, to}}, "", true},
		{"a later content", []fileDiff{{"a.txt", from, to}, {"a.txt", to, mid}}, "", true},
		{"another file", []fileDiff{{"b.txt", from, to}}, "", true},
		{"accepted as committed", nil, sha, false},
		{"accepted before a later edit", nil, other, true},
	} {
		got, err := b.notShown(context.Background(), rs, c.shown, sha, []string{"a.txt"}, c.accepted)
		if err != nil {
			t.Fatal(err)
		}
		if (len(got) > 0) != c.want {
			t.Errorf("%s: not shown %v, want reported %v", c.name, got, c.want)
		}
	}
}
