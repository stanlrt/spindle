package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
)

// queueJob starts a job for step that admission holds in the queue
// (SPINDLE_TEST_ADMIT=block) and waits until it is queued. The job is
// stopped by its id when the test ends.
func (e *env) queueJob(step string) jobs.Job {
	e.t.Helper()
	e.t.Setenv("SPINDLE_TEST_ADMIT", "block")
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), step, []string{"true"}, e.root, tree, time.Hour)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = jobs.Stop(st.JobsDir(), j.ID) })
	waitFor(e.t, "queued", func() bool {
		g, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && jobs.State(g, time.Now()) == jobs.StateQueued
	})
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	return got
}

// endJob stops job j by its id and waits until it is no longer alive. Later
// jobs are admitted again.
func (e *env) endJob(j jobs.Job) {
	e.t.Helper()
	e.t.Setenv("SPINDLE_TEST_ADMIT", "")
	st := e.rsStore()
	if err := jobs.Stop(st.JobsDir(), j.ID); err != nil {
		e.t.Fatal(err)
	}
	waitFor(e.t, "job gone", func() bool { g, _ := jobs.Get(st.JobsDir(), j.ID); return !jobs.Alive(g) })
}

func (e *env) lastSubject() string { return e.git("log", "-1", "--format=%s") }

func (e *env) planClean(rel string) bool { return e.git("status", "--porcelain", "--", rel) == "" }

// Gap 58: a queued job has not read the tree yet, so a change inside its
// scope while it waits never makes it stale.
func TestPassGapsQueuedJobNotStale(t *testing.T) {
	e := newEnv(t)
	e.startPlan(threeApart()...)
	d := e.next()
	e.write("a/a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	d = e.next()
	e.step(d, "task-1/code-check")
	j := e.queueJob("task-1/code-check")
	e.write("a/a.txt", "changed while queued\n")
	e.next()
	e.queuedJobKept(j)
}

// queuedJobKept fails the test when a pass stopped queued job j as stale.
func (e *env) queuedJobKept(j jobs.Job) {
	e.t.Helper()
	if g, err := jobs.Get(e.rsStore().JobsDir(), j.ID); err != nil || !jobs.Alive(g) || g.Stopped {
		e.t.Errorf("queued job %s not kept alive: %+v %v", j.ID, g, err)
	}
	if e.hasLedger("note", "stopped job "+j.ID) {
		e.t.Errorf("queued job %s noted as stopped", j.ID)
	}
}

// parentPlan is a parent with an integration test over two leaves, and a
// third leaf outside the subtree.
func parentPlan() []tk {
	leaf := "test = \"true\"\nrisk = []\n"
	return []tk{
		{"1", "Parent", "", "integration_test = \"true\"\n"},
		{"1.1", "Leaf A", files("a.txt"), leaf},
		{"1.2", "Leaf B", files("b.txt"), leaf},
		{"2", "Outside", files("c.txt"), leaf},
	}
}

// parentPlanApart is parentPlan with the leaves' files in directory p and
// the outside leaf's file in q. A check is held while a running writer has a
// file in its package directory (R15): with root files, the running
// task-2/implement would hold the parent check.
func parentPlanApart() []tk {
	leaf := "test = \"true\"\nrisk = []\n"
	return []tk{
		{"1", "Parent", "", "integration_test = \"true\"\n"},
		{"1.1", "Leaf A", files("p/a.txt"), leaf},
		{"1.2", "Leaf B", files("p/b.txt"), leaf},
		{"2", "Outside", files("q/c.txt"), leaf},
	}
}

// parentCheckReady starts parentPlanApart and drives both leaves until
// parent-1/check is ready.
func (e *env) parentCheckReady() {
	e.t.Helper()
	e.startPlan(parentPlanApart()...)
	d := e.next()
	e.write("p/a.txt", "a\n")
	e.agentDone(d, "task-1.1/implement", writerDone)
	e.write("p/b.txt", "b\n")
	e.agentDone(d, "task-1.2/implement", writerDone)
	e.next()
	e.runCmd("task-1.1/code-check", "true")
	e.runCmd("task-1.2/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1.1/review", reviewPass)
	e.agentDone(d, "task-1.2/review", reviewPass)
	d = e.next()
	e.step(d, "parent-1/check")
}

// Gap 57: a passed parent check is scoped to the subtree's files, so a change
// outside the subtree neither re-runs it nor stops its queued job.
func TestPassGapsParentCheckStaysCurrent(t *testing.T) {
	e := newEnv(t)
	e.parentCheckReady()

	j := e.queueJob("parent-1/check")
	e.write("q/c.txt", "outside, while the check is queued\n")
	e.next()
	e.queuedJobKept(j)
	e.endJob(j)

	e.runCmd("parent-1/check", "true")
	if got := e.ids(e.next()); slices.Contains(got, "parent-1/check") {
		t.Fatalf("parent check re-issued right after it passed: ready %v", got)
	}
	_, rs := e.rs()
	if sc := rs.Steps["parent-1/check"].Scope; !slices.Equal(sc, []string{":(literal)p/a.txt", ":(literal)p/b.txt"}) {
		t.Errorf("parent check scope %v", sc)
	}
	e.write("q/c.txt", "outside, after the check passed\n")
	if got := e.ids(e.next()); slices.Contains(got, "parent-1/check") {
		t.Errorf("a change outside the subtree re-issued the parent check: ready %v", got)
	}
}

// Gap 57, second cause: a parent check whose job ends while the plan does
// not parse has no plan to scope it by. It must not be recorded with an
// empty scope (the whole tree), or every later change outside the subtree
// re-runs it.
func TestPassGapsParentCheckCollectedWithBrokenPlan(t *testing.T) {
	e := newEnv(t)
	e.parentCheckReady()
	e.runCmd("parent-1/check", "true")
	path := filepath.Join(e.root, "plan.md")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e.write("plan.md", "not a plan\n")
	// A broken live plan is not adopted: next prints the plan: note, and asks
	// human/plan-errors only when no other step is ready and no other work
	// is in flight (D24; task-2/implement runs here).
	d := e.next()
	if !strings.HasPrefix(d.PlanNote, "plan: edit not adopted: ") {
		t.Errorf("broken plan: plan note %q", d.PlanNote)
	}
	got := e.ids(d)
	others := slices.DeleteFunc(slices.Clone(got), func(id string) bool { return id == "human/plan-errors" })
	asked := len(others) < len(got)
	if want := len(others) == 0 && len(d.Waiting) == 0; asked != want {
		t.Fatalf("broken plan: human/plan-errors asked %v, want %v (ready %v, waiting %v)", asked, want, got, d.Waiting)
	}
	e.write("plan.md", string(good))
	e.next()
	_, rs := e.rs()
	rec := rs.Steps["parent-1/check"]
	if rec == nil || rec.Status != model.StatusPass {
		t.Fatalf("parent check not recorded after the plan was restored: %+v", rec)
	}
	if !slices.Equal(rec.Scope, []string{":(literal)p/a.txt", ":(literal)p/b.txt"}) {
		t.Errorf("parent check scope %v", rec.Scope)
	}
	e.write("q/c.txt", "outside, after the check passed\n")
	if got := e.ids(e.next()); slices.Contains(got, "parent-1/check") {
		t.Errorf("a change outside the subtree re-issued the parent check: ready %v", got)
	}
}

// Gap 65: a plan outside the artifacts dir is committed alone, with the
// plan-update subject, whenever the engine adopts a new version.
func TestPassGapsPlanCommitAfterDrift(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nedited outside the engine\n")
	e.next()
	if got := e.lastSubject(); got != "feat: update plan for demo" {
		t.Errorf("last commit %q", got)
	}
	if !e.planClean("plan.md") {
		t.Errorf("plan.md left uncommitted: %s", e.git("status", "--porcelain"))
	}
}

func TestPassGapsPlanCommitAfterPlanReviewFixed(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	appendTo(t, path, "\nA note the reviewer added.\n")
	e.agentDone(d, "plan-review", "status = \"fixed\"\n")
	if got := e.lastSubject(); got != "feat: update plan for demo" {
		t.Errorf("last commit %q", got)
	}
	if !e.planClean("plan.md") {
		t.Errorf("plan.md left uncommitted: %s", e.git("status", "--porcelain"))
	}
}

func TestPassGapsPlanCommitAfterReplan(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	d = e.next()
	e.step(d, "task-1/replan")
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nSplit later.\n")
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	if got := e.lastSubject(); got != "feat: update plan for demo" {
		t.Errorf("last commit %q", got)
	}
	if !e.planClean("plan.md") {
		t.Errorf("plan.md left uncommitted: %s", e.git("status", "--porcelain"))
	}
	// a.txt is the task's uncommitted work: the plan commit leaves it.
	if e.planClean("a.txt") {
		t.Error("the plan commit took the task's uncommitted work")
	}
}

// A plan the repo ignores is never committed, and its drift asks nobody.
func TestPassGapsIgnoredPlanIsNotCommitted(t *testing.T) {
	ignoredPlanNotCommitted(t)
}

// An inherited GIT_LITERAL_PATHSPECS makes check-ignore fail with 128. The
// engine turns it off, so the ignored plan is still seen as ignored.
func TestPassGapsIgnoredPlanWithLiteralPathspecsEnv(t *testing.T) {
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")
	ignoredPlanNotCommitted(t)
}

func ignoredPlanNotCommitted(t *testing.T) {
	t.Helper()
	e := newEnv(t)
	e.write(".gitignore", "/scratch/\n")
	e.git("add", ".gitignore")
	e.git("commit", "-q", "-m", "ignore")
	path := e.write("scratch/plan.md", planText("feat", "demo", three("")...))
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	head := e.git("rev-parse", "HEAD")
	appendTo(t, path, "\nedited\n")
	d := e.next()
	if got := e.git("rev-parse", "HEAD"); got != head {
		t.Errorf("an ignored plan was committed: %s", e.lastSubject())
	}
	if slices.Contains(e.ids(d), "human/auto-plan-commit") {
		t.Errorf("ignored plan asked the human: ready %v", e.ids(d))
	}
	if _, rs := e.rs(); len(rs.AutoFailures) != 0 {
		t.Errorf("failures %v", rs.AutoFailures)
	}
}

// Gap 65 at the folder boundary: a plan in artifacts.dir itself, or nested
// two folders down, sits in no change folder, so the plan file is committed
// alone and the files beside it stay out of the commit.
func TestPassGapsPlanInArtifactsDirIsCommittedAlone(t *testing.T) {
	for _, dir := range []string{"docs/spindle", "docs/spindle/a/b"} {
		t.Run(dir, func(t *testing.T) {
			e := newEnv(t)
			path := e.write(dir+"/plan.md", planText("feat", "demo", three("")...))
			e.git("add", dir+"/plan.md")
			e.git("commit", "-q", "-m", "plan")
			if _, err := e.start(path, false, false); err != nil {
				t.Fatal(err)
			}
			e.write(dir+"/notes.md", "beside the plan\n")
			appendTo(t, path, "\nedited outside the engine\n")
			e.next()
			if got := e.lastSubject(); got != "feat: update plan for demo" {
				t.Errorf("last commit %q", got)
			}
			if !e.planClean(dir + "/plan.md") {
				t.Errorf("plan left uncommitted: %s", e.git("status", "--porcelain"))
			}
			if e.planClean(dir + "/notes.md") {
				t.Error("the plan commit took a file beside the plan")
			}
		})
	}
}

// Gap 65 through the record.go retry: answering human/auto-plan-commit
// commits a plan that sits in no change folder.
func TestPassGapsAnsweredPlanFileCommitIsRetried(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	rejectCommits(t, e)
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nedit\n")
	wantPlanCommitHuman(t, e, e.next())
	if err := os.Remove(filepath.Join(e.root, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}
	q := e.write("q.toml", validQuestion("hook"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "human/auto-plan-commit"}, e.opts()); err != nil {
		t.Fatal(err)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	e.mustDone("human/auto-plan-commit", model.StatusAnswered, DoneOpts{ReportFile: ans})
	if got := e.lastSubject(); got != "feat: update plan for demo" {
		t.Errorf("last commit %q", got)
	}
	if !e.planClean("plan.md") {
		t.Errorf("plan.md left uncommitted: %s", e.git("status", "--porcelain"))
	}
	if _, rs := e.rs(); len(rs.AutoFailures) != 0 {
		t.Errorf("failures %v", rs.AutoFailures)
	}
}
