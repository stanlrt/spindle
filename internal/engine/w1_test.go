package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/stamp"
	"github.com/stanlrt/spindle/internal/state"
)

// toReview drives task 1 (a.txt) to a ready commit: implement, code check
// and a passing review. It returns the decision after the review.
func (e *env) toReview() {
	e.t.Helper()
	d := e.next()
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1/review", reviewPass)
}

func TestFailingAutoActionAsksTheHuman(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")[0])
	e.toReview()
	hook := filepath.Join(e.root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho rejected-by-hook >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := e.next() // must not fail
	if got := e.ids(d); !slices.Equal(got, []string{"human/auto-task-1/commit"}) {
		t.Fatalf("ready = %v", got)
	}
	if r := e.step(d, "human/auto-task-1/commit").Reason; !strings.Contains(r, "rejected-by-hook") {
		t.Errorf("reason = %q", r)
	}
	if got := e.ids(e.check()); !slices.Equal(got, []string{}) && !slices.Equal(got, nil) {
		t.Errorf("check ready = %v (the human step is running)", got)
	}
	// The human fixes the hook and answers: the commit runs again.
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	q := e.write("q.toml", validQuestion("hook"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "human/auto-task-1/commit"}, e.opts()); err != nil {
		t.Fatal(err)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	e.mustDone("human/auto-task-1/commit", model.StatusAnswered, DoneOpts{ReportFile: ans})
	e.next()
	if _, rs := e.rs(); !rs.Items["1"].Committed || len(rs.AutoFailures) != 0 {
		t.Errorf("item %+v failures %v", rs.Items["1"], rs.AutoFailures)
	}
}

// splitPlan splits task 1 (a.txt, b.txt) into 1.1 (a.txt) and 1.2 (b.txt).
func (e *env) splitPlan() {
	e.write("plan.md", planText("feat", "demo",
		tk{"1", "One", "", "risk = []\n"},
		tk{"1.1", "One a", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"1.2", "One b", files("b.txt"), "test = \"true\"\nrisk = []\n"}))
}

// startSplitTask starts task 1 (a.txt, b.txt) and records its implement after
// it wrote both files.
func (e *env) startSplitTask() {
	e.startPlan(tk{"1", "One", files("a.txt", "b.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.write("a.txt", "A\n")
	e.write("b.txt", "B\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
}

// commitSplitLeaves answers the plan review after a split of task 1 and
// drives leaves 1.1 and 1.2, which change nothing, to their commits: each
// commits its file of the split task's work.
func (e *env) commitSplitLeaves() {
	t := e.t
	t.Helper()
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	if _, rs := e.rs(); rs.Items["1"].BaseTree != "" || rs.PendingBases["a.txt"] == "" || rs.PendingBases["b.txt"] == "" {
		t.Fatalf("split task item %+v, pending %v", rs.Items["1"], rs.PendingBases)
	}
	leaves := []string{"1.1", "1.2"}
	for _, id := range leaves {
		e.reportFor(e.step(d, "task-"+id+"/implement"), writerDone)
		e.mustDone("task-"+id+"/implement", "", DoneOpts{})
	}
	d = e.next()
	for _, id := range leaves {
		if slices.Contains(e.ids(d), "task-"+id+"/replan") {
			t.Fatalf("leaf %s promoted: %v", id, e.ids(d))
		}
		e.runCmd("task-"+id+"/code-check", "true")
	}
	d = e.next()
	for _, id := range leaves {
		e.agentDone(d, "task-"+id+"/review", reviewPass)
	}
	e.next()
	if e.hasLedger(state.KindNote, "nothing to commit") {
		t.Errorf("a leaf had nothing to commit: %v", e.ledger())
	}
	for id, want := range map[model.TaskID]string{"1.1": "a.txt", "1.2": "b.txt"} {
		if got := e.committedFiles(id); !slices.Equal(got, []string{want}) {
			t.Errorf("leaf %s committed %v, want [%s]", id, got, want)
		}
	}
	if _, rs := e.rs(); rs.PendingBases != nil {
		t.Errorf("pending after both leaves committed: %v", rs.PendingBases)
	}
}

// The work a split task left in the tree is committed by its leaves, one
// file each, even when the leaves change nothing.
func TestSplitLeavesInheritTheBaseOfTheirParentsWork(t *testing.T) {
	e := newEnv(t)
	e.startSplitTask()
	e.splitPlan()
	e.commitSplitLeaves()
}

// The same through the promotion and replan steps (C1 I1's reproduction).
func TestReplannedSplitLeavesCommitTheParentsWork(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 1\n")
	e.startSplitTask()
	d := e.next()
	e.step(d, "task-1/replan")
	e.splitPlan()
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	e.commitSplitLeaves()
}

func TestCitedPathScope(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "One", files("a.txt", "b.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	e.write("a.txt", "1\n")
	e.write("b.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	for i, cited := range []string{"a.txt:12", "A.TXT", "/etc/passwd", "./a.txt", "nope/x.go"} {
		d = e.next()
		rv := e.step(d, "task-1/review")
		e.reportFor(rv, "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \""+cited+"\"\nsummary = \"bad\"\n")
		e.mustDone("task-1/review", "", DoneOpts{})
		_, rs := e.rs()
		r := rs.Steps["task-1/review"]
		want := []string{":(literal)a.txt", ":(literal)b.txt"}
		if !slices.Equal(r.Scope, want) {
			t.Errorf("%d: cited %q gave scope %v, want the declared %v", i, cited, r.Scope, want)
		}
		// next must keep working (no stale comparison error), and the fix
		// round it emits lets the next review run again.
		d = e.next()
		if got := e.ids(d); len(got) == 0 {
			t.Fatalf("%d: nothing ready", i)
		}
		e.agentDone(d, "task-1/fix-"+string(rune('1'+i)), writerDone)
		e.next()
		e.runCmd("task-1/code-check", "true")
	}
}

func TestStoppedJobsAreNotInfraExits(t *testing.T) {
	now := time.Now()
	code := 143
	stopped := jobs.Job{ID: "j", Ended: &now, ExitCode: &code, Stopped: true}
	if jobInfraExit(stopped, now) || jobResult(stopped, now) {
		t.Error("a job the engine stopped counts as an infrastructure exit or a result")
	}
	killed := stopped
	killed.Stopped = false
	if !jobInfraExit(killed, now) || jobResult(killed, now) {
		t.Error("an external SIGTERM exit is not infrastructure")
	}
	for _, c := range []int{134, 139} {
		crash := c
		if jobInfraExit(jobs.Job{Ended: &now, ExitCode: &crash}, now) || !jobResult(jobs.Job{Ended: &now, ExitCode: &crash}, now) {
			t.Errorf("exit %d (the command's own crash) is not a result", crash)
		}
	}
	denied := 125
	if !jobInfraExit(jobs.Job{Ended: &now, ExitCode: &denied}, now) {
		t.Error("an admission denial is not infrastructure")
	}
	one := 1
	if !jobInfraExit(jobs.Job{Ended: &now, ExitCode: &one, OOMKilled: true}, now) {
		t.Error("an out-of-memory kill with a plain exit code is not infrastructure")
	}
	if jobInfraExit(jobs.Job{Ended: &now, ExitCode: &one}, now) || !jobResult(jobs.Job{Ended: &now, ExitCode: &one}, now) {
		t.Error("a code failure is infrastructure")
	}
	ok := 0
	if jobInfraExit(jobs.Job{Ended: &now, ExitCode: &ok}, now) {
		t.Error("a clean exit is infrastructure")
	}
}

func TestStaleStopsNeverReachTheHumanOrBecomeResults(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")[0])
	d := e.next()
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	st, rs := e.rs()
	tree, _ := gitTree(e.root)
	for i := 0; i < 2; i++ {
		j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), "task-1/code-check", []string{"sh", "-c", "sleep 25"}, e.root, tree, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := jobs.Stop(st.JobsDir(), j.ID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "stopped job end", func() bool {
			g, err := jobs.Get(st.JobsDir(), j.ID)
			return err == nil && g.Ended != nil
		})
	}
	d = e.next()
	if got := e.ids(d); !slices.Contains(got, "task-1/code-check") {
		t.Errorf("ready = %v, want the check again, not a human step", got)
	}
	if _, rs := e.rs(); rs.Steps["task-1/code-check"] != nil {
		t.Errorf("a stopped job became a result: %+v", rs.Steps["task-1/code-check"])
	}
}

func TestCheckboxTickKeepsGateCurrent(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")[0])
	p, rs := e.rs()
	_ = p
	repo, _ := gitTree(e.root)
	r := &state.StepRecord{ID: "gate/lint", State: state.StepDone, Status: model.StatusPass, Tree: repo}
	rs.Steps["gate/lint"] = r
	pl := e.pass()
	stale := func() bool {
		tree, err := pl.repo.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		s, err := staleOf(pl, r, tree)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	b, _ := os.ReadFile(filepath.Join(e.root, "plan.md"))
	e.write("plan.md", strings.Replace(string(b), "- [ ] do it", "- [x] do it", 1))
	if stale() {
		t.Error("a plan checkbox tick made the whole-tree result stale")
	}
	e.write("other.txt", "x\n")
	if !stale() {
		t.Error("a real change did not make it stale")
	}
}

func TestDriftKeepsARunningPlanReview(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	s := e.step(d, "plan-review")
	_, rs0 := e.rs()
	started := rs0.Steps["plan-review"].Started
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(b, []byte("\nreviewer edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	e.next() // drift
	if _, rs := e.rs(); rs.Steps["plan-review"] == nil || rs.Steps["plan-review"].State != state.StepRunning || !rs.Steps["plan-review"].Started.Equal(started) {
		t.Fatalf("drift dropped the running plan review: %+v", rs.Steps["plan-review"])
	}
	e.reportFor(s, "status = \"fixed\"\n")
	e.mustDone("plan-review", "", DoneOpts{})
	if _, rs := e.rs(); rs.PlanReviews != 1 {
		t.Errorf("plan reviews = %d", rs.PlanReviews)
	}
}

func TestAnswerAcceptIsRecorded(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	q := e.write("q.toml", validQuestion("waves"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts()); err != nil {
		t.Fatal(err)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\naccept = true\n+++\n")
	e.mustDone("human/waves", model.StatusAnswered, DoneOpts{ReportFile: ans})
	if _, rs := e.rs(); !rs.Steps["human/waves"].Accept {
		t.Error("accept not recorded")
	}
}

func TestCommitSHARecoveredAfterCrashBetweenCommitAndSave(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")[0])
	e.toReview()
	// Commit by hand as the engine would, leaving the run state unsaved.
	e.git("add", "a.txt")
	e.git("commit", "-q", "-m", "feat: One\n\nSpindle-Task: 1")
	want := e.git("rev-parse", "HEAD")
	e.next()
	if _, rs := e.rs(); rs.Items["1"].CommitSHA != want {
		t.Errorf("commit sha %q, want %q", rs.Items["1"].CommitSHA, want)
	}
}

func TestCheckAskTimeoutLetsTheCheckUnwind(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	savedPass, savedBudget := checkAskPass, checkAskBudget
	t.Cleanup(func() { checkAskPass, checkAskBudget = savedPass, savedBudget })
	checkAskBudget = 100 * time.Millisecond
	unwound := make(chan struct{})
	checkAskPass = func(ctx context.Context, root string, o Options) (graph.Decision, error) {
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond) // cleanup that outlasts the check's share of the budget
		close(unwound)
		return graph.Decision{}, ctx.Err()
	}
	// Agent steps run, so make the fast path pass: finish them.
	st, rs := e.rs()
	for _, r := range rs.Steps {
		if r.State == state.StepRunning {
			r.State = state.StepDone
		}
	}
	if err := st.Update(func(s *state.RunState) error { *s = *rs; return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := CheckAsk(context.Background(), e.root, e.opts())
	if !errors.Is(err, errCheckAskTimeout) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-unwound:
	default:
		t.Error("CheckAsk returned before the cancelled check cleaned up")
	}
}

func TestPartialCostIsMarked(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	_, rs := e.rs()
	in, out := 1_000_000, 0
	now := time.Now()
	for _, en := range []metrics.Entry{
		{Run: rs.ID, Step: "a", Kind: model.StepKindAgent, Model: "m", InputTokens: &in, OutputTokens: &out, Started: now, Ended: now},
		{Run: rs.ID, Step: "b", Kind: model.StepKindAgent, Model: "m", Started: now, Ended: now},
	} {
		if err := metrics.Record(e.root, en, map[string]model.Price{"m": {Input: 2, Output: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	p := e.pass()
	if c := p.costOf(); c.USD == nil || *c.USD != 2.0 || !c.Partial {
		t.Errorf("cost = %+v", c)
	}
}

func (e *env) pass() *pass {
	e.t.Helper()
	p, err := openPass(context.Background(), e.root, e.opts(), false)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.close)
	return p
}

func staleOf(p *pass, r *state.StepRecord, tree string) (bool, error) {
	return stamp.Stale(context.Background(), p.repo, stamp.Stamp{Tree: r.Tree, Scope: p.stampScope(r.Scope)}, tree)
}
