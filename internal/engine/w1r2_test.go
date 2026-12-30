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
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestInheritedBaseTakesOnlyDeclaredPendingFiles(t *testing.T) {
	e := newEnv(t)
	e.write("m.txt", "committed\n")
	e.write("d.txt", "committed\n")
	e.git("add", "m.txt", "d.txt")
	e.git("commit", "-q", "-m", "tracked files")
	e.startPlan(tk{"1", "One", files("a.txt", "m.txt", "d.txt"), "test = \"true\"\nrisk = []\n"})
	e.next()
	p := e.pass()
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.write("a.txt", "A\n")
	e.write("b.txt", "B\n")
	e.write("m.txt", "changed\n")
	if err := os.Remove(filepath.Join(e.root, "d.txt")); err != nil {
		t.Fatal(err)
	}
	tree, err := p.repo.Snapshot(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Pending work in a file the leaf does not declare.
	p.rs.PendingBases = map[string]string{"b.txt": head}
	if got, err := p.inheritedBase("1", tree); err != nil || got != tree {
		t.Errorf("a pending file the leaf does not declare gave base %q (%v), want the tree", got, err)
	}
	// a.txt is new since the pending base, m.txt changed and d.txt deleted.
	for _, f := range []string{"a.txt", "m.txt", "d.txt"} {
		p.rs.PendingBases[f] = head
	}
	got, err := p.inheritedBase("1", tree)
	if err != nil {
		t.Fatal(err)
	}
	if names, _ := p.repo.DiffNames(p.ctx, got, tree); !slices.Equal(names, []string{"a.txt", "d.txt", "m.txt"}) {
		t.Errorf("base differs from the tree in %v, want only the inherited files", names)
	}
	if names, _ := p.repo.DiffNames(p.ctx, head, got, "a.txt", "m.txt", "d.txt"); len(names) != 0 {
		t.Errorf("inherited files are not the pending base's: %v", names)
	}
	for _, f := range []string{"m.txt", "d.txt"} {
		if body := e.git("show", got+":"+f); body != "committed" {
			t.Errorf("%s in the base = %q, want the committed content", f, body)
		}
	}
	// A pending file committed some other way is retired, not inherited.
	e.write("m.txt", "committed\n")
	tree, err = p.repo.Snapshot(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = p.inheritedBase("1", tree); err != nil {
		t.Fatal(err)
	}
	if names, _ := p.repo.DiffNames(p.ctx, got, tree); !slices.Equal(names, []string{"a.txt", "d.txt"}) {
		t.Errorf("base differs from the tree in %v, want a.txt and d.txt", names)
	}
	if _, ok := p.rs.PendingBases["m.txt"]; ok {
		t.Errorf("m.txt still pending: %v", p.rs.PendingBases)
	}
}

func TestLeafAfterDropCountsOnlyItsOwnLines(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 5\n")
	leaf := func(id, file string) tk { return tk{id, "T" + id, files(file), "test = \"true\"\nrisk = []\n"} }
	parent := func(id string) tk { return tk{id, "P" + id, "", "risk = []\n"} }
	e.startPlan(parent("1"), leaf("1.1", "a.txt"), parent("2"), leaf("2.1", "b.txt"))
	d := e.next()
	s1 := e.step(d, "task-1.1/implement")
	e.step(d, "task-2.1/implement")
	// Task 2 is dropped by a plan edit; task 1.1 goes on and commits 3 lines.
	e.write("plan.md", planText("feat", "demo", parent("1"), leaf("1.1", "a.txt"), parent("3"), leaf("3.1", "a.txt")))
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)
	e.next()
	e.write("a.txt", "1\n2\n3\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1.1/implement", "", DoneOpts{})
	e.next()
	e.runCmd("task-1.1/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1.1/review", reviewPass)
	d = e.next()
	s := e.step(d, "task-3.1/implement")
	e.write("a.txt", "1\n2\n3\n4\n5\n6\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-3.1/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-3.1/replan") {
		t.Errorf("task 3.1 was promoted for lines task 1.1 committed: %v", e.ids(d))
	}
}

// folderEnv starts a commit-mode run whose plan sits in a change folder.
func folderEnv(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t)
	dir := "docs/spindle/2026-12-13-feat-demo"
	plan := e.write(dir+"/plan.md", planText("feat", "demo", three("")...))
	if _, err := e.start(plan, false, false); err != nil {
		t.Fatal(err)
	}
	return e, plan
}

func rejectCommits(t *testing.T, e *env) {
	t.Helper()
	hook := filepath.Join(e.root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho no-plan-commits >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(b, []byte(text)...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantPlanCommitHuman(t *testing.T, e *env, d graph.Decision) {
	t.Helper()
	if !slices.Contains(e.ids(d), "human/auto-plan-commit") {
		t.Fatalf("ready = %v waiting = %v", e.ids(d), d.Waiting)
	}
	if r := e.step(d, "human/auto-plan-commit").Reason; !strings.Contains(r, "no-plan-commits") {
		t.Errorf("reason = %q", r)
	}
}

func TestRejectedPlanCommitOnDriftAsksTheHuman(t *testing.T) {
	e, plan := folderEnv(t)
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	rejectCommits(t, e)
	appendTo(t, plan, "\nedit\n")
	d, err := Next(context.Background(), e.root, e.opts())
	if err != nil {
		t.Fatalf("next failed: %v", err)
	}
	wantPlanCommitHuman(t, e, d)
	if _, err := Check(context.Background(), e.root, e.opts()); err != nil {
		t.Errorf("check failed: %v", err)
	}
}

func TestRejectedPlanCommitOnPlanReviewFixedAsksTheHuman(t *testing.T) {
	e, plan := folderEnv(t)
	d := e.next()
	s := e.step(d, "plan-review")
	rejectCommits(t, e)
	appendTo(t, plan, "\nreviewer fix\n")
	e.reportFor(s, "status = \"fixed\"\n")
	if err := e.done("plan-review", "", DoneOpts{}); err != nil {
		t.Fatalf("done failed: %v", err)
	}
	wantPlanCommitHuman(t, e, e.next())
}

func TestRejectedPlanCommitOnReplannedAsksTheHuman(t *testing.T) {
	e, plan := folderEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "cfg")
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	s := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	d = e.next()
	e.step(d, "task-1/replan")
	rejectCommits(t, e)
	appendTo(t, plan, "\nsplit\n")
	if err := e.done("task-1/replan", model.StatusReplanned, DoneOpts{}); err != nil {
		t.Fatalf("done failed: %v", err)
	}
	d = e.next()
	if !slices.Contains(e.ids(d), "human/auto-plan-commit") {
		t.Errorf("ready = %v", e.ids(d))
	}
}

func TestAnsweredPlanCommitIsRetried(t *testing.T) {
	e, plan := folderEnv(t)
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	rejectCommits(t, e)
	appendTo(t, plan, "\nedit\n")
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
	if got := e.git("log", "-1", "--format=%s"); got != "feat: update plan for demo" {
		t.Errorf("last commit %q", got)
	}
	if _, rs := e.rs(); len(rs.AutoFailures) != 0 {
		t.Errorf("failures %v", rs.AutoFailures)
	}
}

func TestLivePlanOutsideFolderIsNotAnUndeclaredFile(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n")
	appendTo(t, filepath.Join(e.root, "plan.md"), "\nnote\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	_, rs := e.rs()
	if rs.Items["1"].Replan != "" {
		t.Errorf("promoted: %q", rs.Items["1"].Replan)
	}
}

func TestGlobScopeTickKeepsResultCurrent(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")[0])
	p := e.pass()
	tree, _ := gitTree(e.root)
	r := &state.StepRecord{ID: "gate/docs", State: state.StepDone, Status: model.StatusPass, Tree: tree, Scope: []string{"**/*.md"}}
	b, _ := os.ReadFile(filepath.Join(e.root, "plan.md"))
	e.write("plan.md", strings.Replace(string(b), "- [ ] do it", "- [x] do it", 1))
	now, err := p.repo.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s, err := staleOf(p, r, now); err != nil || s {
		t.Errorf("a tick made a class-glob scope stale: %v %v", s, err)
	}
	e.write("README.md", "changed\n")
	now, _ = p.repo.Snapshot(context.Background())
	if s, _ := staleOf(p, r, now); !s {
		t.Error("a real change in scope stayed current")
	}
}

func TestCheckAskAnswersWithinBound(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	st, rs := e.rs()
	for _, r := range rs.Steps {
		if r.State == state.StepRunning {
			r.State = state.StepDone
		}
	}
	if err := st.Update(func(s *state.RunState) error { *s = *rs; return nil }); err != nil {
		t.Fatal(err)
	}
	saved := checkAskPass
	release := make(chan struct{})
	done := make(chan struct{})
	// A check that ignores its context: the answer still comes in time.
	checkAskPass = func(ctx context.Context, root string, o Options) (graph.Decision, error) {
		defer close(done)
		<-release
		return graph.Decision{}, nil
	}
	var timedOut bool
	t.Cleanup(func() {
		close(release)
		if timedOut {
			<-done
		}
		checkAskPass = saved
	})
	start := time.Now()
	_, err := CheckAsk(context.Background(), e.root, e.opts())
	timedOut = errors.Is(err, errCheckAskTimeout)
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Errorf("CheckAsk took %s", el)
	}
	if err == nil {
		t.Error("no timeout error")
	}
}
