package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

// The second candidate stays valid when the first one is merged.
func TestTwoCandidatesMergeOneAfterTheOther(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.play("b", w.builds("b"))
	w.add(plan{id: "a"}, plan{id: "b"})
	w.serve()
	w.openPull("a")
	before := w.openPull("b")
	w.merge("a")
	w.gone("a")
	w.merge("b")
	w.gone("b")
	if pulls := w.pulls("b"); len(pulls) != 1 || pulls[0].URL != before.URL {
		t.Errorf("pull requests of b: %+v", pulls)
	}
}

// The user merges the branch of the builder by hand. The candidate then only
// closes the task, also after a correction that needs no change.
func TestTheBranchIsMergedByHand(t *testing.T) {
	t.Parallel()
	for _, corrected := range []bool{false, true} {
		t.Run(fmt.Sprint("corrected ", corrected), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.play("a", w.builds("a"))
			w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{w.script(w.finish("x"))}})
			w.add(plan{id: "a"})
			w.serve()
			w.openPull("a")
			w.git("push", "-q", "origin", "spindle/a")
			dir := filepath.Join(t.TempDir(), "user")
			testutil.RunGit(t, w.Repo, "clone", "-q", w.Server.Repo, dir)
			testutil.RunGit(t, dir, "merge", "-q", "--no-ff", "-m", "by hand", "origin/spindle/a")
			testutil.RunGit(t, dir, "push", "-q", "origin", "main")
			if corrected {
				w.reply("a", lifecycle.Reply{Text: correction})
				w.when("a", "claims again", func(r lifecycle.Record) bool { return r.Attempt == 2 && r.State == lifecycle.MergeReady })
			}
			w.merge("a")
			w.gone("a")
			w.git("fetch", "-q")
			if got := w.git("show", "origin/main:a.txt"); got != "work on a" {
				t.Errorf("a.txt = %q", got)
			}
		})
	}
}

// Without the server nothing gets lost and nobody is blocked.
func TestTenMinutesWithoutTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.Retry = lifecycle.DefaultLimits().Retry
	w.save()
	w.play("a", w.held(commit("a.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	if err := w.Server.SetDown(true); err != nil {
		t.Fatal(err)
	}
	w.release("a")
	tries := func(n int) func(lifecycle.Record) bool {
		return func(r lifecycle.Record) bool { return r.Counts.Publishes == n }
	}
	for n, minutes := 1, 0; minutes < 10; n++ {
		r := w.when("a", fmt.Sprintf("has tried %d times", n), tries(n))
		if r.State != lifecycle.MergeReady {
			t.Fatalf("after %d minutes the task is %s: %s", minutes, r.State, r.Reason)
		}
		wait := time.Minute << (n - 1)
		minutes += int(wait.Minutes())
		w.later(wait)
	}
	if err := w.Server.SetDown(false); err != nil {
		t.Fatal(err)
	}
	w.later(16 * time.Minute)
	w.openPull("a")
}

// Somebody else pushed to the branch of the candidate, so it can never be
// withdrawn completely, and the next candidate cannot be published.
func TestAWithdrawalThatFailsForGood(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	first, second := w.turns("a")
	w.play("a", first)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{second}})
	w.add(plan{id: "a"})
	w.serve()
	pull := w.openPull("a")
	dir := filepath.Join(t.TempDir(), "user")
	testutil.RunGit(t, w.Repo, "clone", "-q", "-b", "spindle-ready/a", w.Server.Repo, dir)
	testutil.RunGit(t, dir, "commit", "-q", "--allow-empty", "-m", "my fix")
	testutil.RunGit(t, dir, "push", "-q")
	w.reply("a", lifecycle.Reply{Text: correction})
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "close "+pull.URL+" by hand") || !strings.Contains(r.Reason, "did not publish") {
		t.Errorf("reason %q", r.Reason)
	}
}

// People close the pull request.
func TestARejectedCandidate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	pull := w.openPull("a")
	if err := w.Server.Close(context.Background(), pull.URL); err != nil {
		t.Fatal(err)
	}
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, pull.URL+" was closed without a merge") {
		t.Errorf("reason %q", r.Reason)
	}
	w.reply("a", lifecycle.Reply{})
	w.merge("a")
	w.gone("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions, although the work did not change", n)
	}
}

// Trunk moves into the way of a published candidate.
func TestAConflictSendsTheTaskBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "mine\n")}, w.finish("x")))
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: "git merge", Scripts: []fake.Script{w.script([]fake.Step{
		fake.Exec("git", "merge", "-q", "origin/main"), fake.Write("app.txt", "both\n"),
		fake.Exec("git", "commit", "-q", "-a", "-m", "merge"),
	}, w.finish("x"))}})
	w.add(plan{id: "a", touches: "app.txt"})
	w.serve()
	w.openPull("a")
	w.push("app.txt", "theirs\n")
	w.when("a", "has resolved the conflict", func(r lifecycle.Record) bool {
		return r.Attempt == 2 && r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	w.merge("a")
	w.gone("a")
	w.git("fetch", "-q")
	if got := w.git("show", "origin/main:app.txt"); got != "both" {
		t.Errorf("app.txt = %q", got)
	}
}

// The user merges the first candidate just after a second claim was accepted.
// Its commits are in nothing that landed, so the cleanup keeps them.
func TestCleanUpKeepsCommitsThatDidNotLand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	first, second := w.turns("a")
	w.play("a", first)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{second}})
	w.add(plan{id: "a"})
	stop := w.serve()
	pull := w.openPull("a")
	stop()
	// Without the server and its branches, the first candidate cannot be taken
	// back.
	if err := errors.Join(w.Server.SetDown(true), os.Rename(w.Server.Repo, w.Server.Repo+".off")); err != nil {
		t.Fatal(err)
	}
	stop = w.serve()
	w.reply("a", lifecycle.Reply{Text: correction})
	w.when("a", "accepts the second claim", func(r lifecycle.Record) bool { return r.Attempt == 2 && r.State == lifecycle.MergeReady })
	stop()
	if err := errors.Join(os.Rename(w.Server.Repo+".off", w.Server.Repo), w.Server.SetDown(false), w.Server.Merge(pull.URL)); err != nil {
		t.Fatal(err)
	}
	w.serve()
	r := w.when("a", "is cleaned up", func(r lifecycle.Record) bool { return r.State == lifecycle.Done && r.Kept != "" })
	if !strings.Contains(r.Kept, "commits that are not on trunk") {
		t.Errorf("kept %q", r.Kept)
	}
	if got := w.git("show", "spindle/a:a2.txt"); got != "work" {
		t.Errorf("a2.txt = %q", got)
	}
	// The user looks at it, and lets the rest go.
	w.git("worktree", "remove", w.worktree("a"))
	w.git("branch", "-q", "-D", "spindle/a")
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	w.gone("a")
}

// A file that no commit holds is not lost either.
func TestCleanUpKeepsAChangedWorktree(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Write("draft.txt", "x"), fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	draft := filepath.Join(w.worktree("a"), "draft.txt")
	w.until("the session writes", func() bool { return exists(draft) })
	cancel := func() {
		t.Helper()
		if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	r := w.when("a", "is cleaned up", func(r lifecycle.Record) bool { return r.Kept != "" })
	if !strings.Contains(r.Kept, "changes that no commit holds, such as draft.txt") {
		t.Errorf("kept %q", r.Kept)
	}
	if err := os.Remove(draft); err != nil {
		t.Fatal(err)
	}
	cancel()
	w.gone("a")
}

// Trunk moves after the claim was accepted and before the candidate is built.
func TestTrunkMovesBeforeThePublication(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	push := sync.OnceFunc(func() { w.push("app.txt", "theirs\n") })
	w.probe = func(point string) {
		if point == "before publish: fetch trunk" {
			push()
		}
	}
	w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "mine\n")}, w.finish("x")))
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: "git merge origin/main", Scripts: []fake.Script{w.script([]fake.Step{
		fake.Exec("git", "merge", "-q", "origin/main"), fake.Write("app.txt", "both\n"),
		fake.Exec("git", "commit", "-q", "-a", "-m", "merge"),
	}, w.finish("x"))}})
	w.add(plan{id: "a", touches: "app.txt"})
	w.serve()
	w.openPull("a")
	if n := len(w.pulls("a")); n != 1 || !slices.Contains(w.rows("a"), "merge_ready/conflict/else") {
		t.Errorf("%d pull requests, rows %v", n, w.rows("a"))
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script(commit("1.txt"), []fake.Step{fake.HangForever()}))
	w.addSerial(plan{id: "a"}, plan{id: "b", needs: []string{"a"}})
	w.serve()
	w.when("a", "has a commit", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && len(w.runs("a")[0].Log) > 1 })
	ctx := context.Background()
	if _, err := w.open().Cancel(ctx, "a"); err == nil || !strings.Contains(err.Error(), "needed by b") {
		t.Errorf("cancel of a needed task gives %v", err)
	}
	for _, id := range []string{"b", "a"} {
		if _, err := w.open().Cancel(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	r := w.when("a", "keeps its commit", func(r lifecycle.Record) bool { return r.State == lifecycle.Cancelled && r.Kept != "" })
	if !strings.Contains(r.Kept, "commits that are not on trunk") || w.runs("a")[0].Ended.IsZero() {
		t.Errorf("kept %q, session %+v", r.Kept, w.runs("a")[0])
	}
	if out, err := w.open().Cancel(ctx, "a"); err != nil || out != CleanupQueued { // cleans up again
		t.Fatalf("retry cleanup = %v, %v", out, err)
	}
	w.when("a", "still keeps it", func(r lifecycle.Record) bool { return r.Kept != "" && len(r.Effects) == 0 })
	if _, err := w.open().Cancel(ctx, "c"); err == nil {
		t.Error("an unknown task was cancelled")
	}
}

// Nobody knows what happened to a task whose record is gone, or which closed
// with its branch left behind.
func TestAFoundBranchWaitsForAReply(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("a.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	stop()
	if err := os.RemoveAll(filepath.Join(w.Repo, ".git", "spindle")); err != nil {
		t.Fatal(err)
	}
	w.serve()
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "found the branch spindle/a and the worktree "+w.worktree("a")) {
		t.Errorf("reason %q", r.Reason)
	}
	w.play("a", w.builds("a"))
	w.reply("a", lifecycle.Reply{})
	w.openPull("a")
	w.checkSessions("a")
}

func TestAReopenedTask(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script(commit("1.txt"), []fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.when("a", "has a commit", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && len(w.runs("a")[0].Log) > 1 })
	folder := w.git("rev-parse", "origin/main")
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	w.when("a", "keeps its commit", func(r lifecycle.Record) bool { return r.Kept != "" })
	dir := filepath.Join(t.TempDir(), "user")
	testutil.RunGit(t, w.Repo, "clone", "-q", w.Server.Repo, dir)
	testutil.RunGit(t, dir, "checkout", "-q", folder, "--", "docs/spindle/tasks/a")
	testutil.RunGit(t, dir, "rm", "-q", "docs/spindle/closed/a.tsv")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "reopen a")
	testutil.RunGit(t, dir, "push", "-q")
	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventBranchFound {
		t.Errorf("blocked by %s", r.BlockedBy)
	}
	w.play("a", w.builds("a"))
	w.reply("a", lifecycle.Reply{})
	w.merge("a")
	w.gone("a")
}

// Two people push needs that make a cycle. Only the two tasks stop.
func TestACycleStopsNobodyElse(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("other", w.builds("other"))
	w.add(plan{id: "a"}, plan{id: "b"})
	for id, need := range map[string]string{"a": "b", "b": "a"} {
		dir := plan{id: id, needs: []string{need}}.write(t)
		data, err := os.ReadFile(filepath.Join(dir, "task.toml"))
		if err != nil {
			t.Fatal(err)
		}
		w.push("docs/spindle/tasks/"+id+"/task.toml", string(data))
	}
	w.push("docs/spindle/tasks/other/task.toml", strings.ReplaceAll(string(must(os.ReadFile(filepath.Join(plan{id: "other"}.write(t), "task.toml")))), "\r", ""),
		"docs/spindle/tasks/other/spec.md", "# S\n")
	w.serve()
	w.merge("other")
	w.gone("other")
	for _, id := range []string{"a", "b"} {
		if n := len(w.runs(id)); n != 0 {
			t.Errorf("%s had %d sessions", id, n)
		}
	}
}

// A sweep collides with everything. Once it waits for a person, only the files
// that it changed count.
func TestABlockedSweepLetsOthersStart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a-sweep", w.held(commit("app.txt"), w.block("which one?")))
	w.play("b", w.builds("b"))
	w.add(plan{id: "a-sweep", touches: "**"}, plan{id: "b"}, plan{id: "c", touches: "app.txt"})
	w.serve()
	w.reaches("a-sweep", lifecycle.Building)
	time.Sleep(5 * w.Limits.Pass)
	if n := len(w.runs("b")); n != 0 {
		t.Errorf("b started beside a sweep")
	}
	w.release("a-sweep")
	w.openPull("b")
	if n := len(w.runs("c")); n != 0 {
		t.Errorf("c started, but it touches a file that the sweep changed")
	}
}

// While a sweep is held, later tasks that collide with it may not start, unless
// its holder waits for a person.
func TestAHeldSweep(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("a.txt"), w.block("which one?")))
	w.play("z", w.builds("z"))
	w.play("sweep", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.addSerial(plan{id: "sweep", touches: "**"}, plan{id: "z"})
	time.Sleep(5 * w.Limits.Pass)
	if n := len(w.runs("z")); n != 0 {
		t.Error("z started before the sweep")
	}
	w.release("a")
	w.openPull("z")
	if r := w.record("a"); r.State != lifecycle.Blocked {
		t.Errorf("a is %s", r.State)
	}
}

// The touches of a running task are damaged on trunk, so it covers everything.
func TestDamagedTouchesOfARunningTask(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("a.txt"), w.finish("x")))
	w.play("b", w.builds("b"))
	p := plan{id: "a"}
	w.add(p)
	w.serve()
	w.reaches("a", lifecycle.Building)
	file := "docs/spindle/tasks/a/task.toml"
	whole := string(must(os.ReadFile(filepath.Join(p.write(t), "task.toml"))))
	w.push(file, "title =")
	w.when("a", "hears of the change", func(r lifecycle.Record) bool { return len(r.Undelivered()) == 1 })
	w.add(plan{id: "b"})
	time.Sleep(5 * w.Limits.Pass)
	if n := len(w.runs("b")); n != 0 {
		t.Error("b started beside a task that nobody can read")
	}
	w.push(file, whole)
	w.openPull("b")
}

// More ready tasks than slots, and a setup that takes its time.
func TestASlowSetupHoldsItsSlot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"while [ ! -e ../go ]; do sleep 0.02; done\"\n"+control)
	ids := []string{"a", "b", "c", "d"}
	for _, id := range ids {
		w.play(id, w.builds(id))
		w.add(plan{id: id})
	}
	w.serve()
	starting := func() int {
		n := 0
		for _, r := range must(w.open().store.Records()) {
			if r.Slot {
				n++
			}
		}
		return n
	}
	w.until("two tasks have a slot", func() bool { return starting() == 2 })
	time.Sleep(10 * w.Limits.Pass)
	if n := starting(); n != 2 {
		t.Errorf("%d tasks have a slot, want 2", n)
	}
	write(t, filepath.Join(filepath.Dir(w.worktree("a")), "go"), "")
	for _, id := range ids {
		w.openPull(id)
	}
}

func TestASetupThatFails(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"echo no compiler; exit 3\"\n"+control)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	stop := w.serve()
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "no compiler") || !strings.Contains(r.Reason, "exit status 3") || r.Setup.Exit != 3 {
		t.Errorf("reason %q, setup %+v", r.Reason, r.Setup)
	}
	stop()
	w.push(controlFile, "setup = \"echo fine\"\n"+control)
	w.git("fetch", "-q")
	w.serve()
	w.reply("a", lifecycle.Reply{})
	w.openPull("a")
}

func TestASetupThatHangs(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"echo begins; sleep 1000 & sleep 1000\"\n"+control)
	w.add(plan{id: "a"})
	w.serve()
	r := w.when("a", "runs its setup", func(r lifecycle.Record) bool { return r.Setup.Group != 0 })
	w.later(w.Limits.Setup + time.Second)
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "ran for more than 30m0s: begins") {
		t.Errorf("reason %q", r.Reason)
	}
	if out, err := exec.Command("ps", "-o", "pid=", "-g", fmt.Sprint(r.Setup.Group)).Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Errorf("the processes %s of the setup live on", out)
	}
}

// .spindle.toml breaks while serve runs. The tasks at work go on, no new one
// starts.
func TestControlBecomesInvalid(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("a.txt"), w.finish("x")))
	w.play("b", w.builds("b"))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	w.push(controlFile, "max_tasks = 0\n"+control[len("max_tasks = 2\n"):])
	w.add(plan{id: "b"})
	w.release("a")
	w.openPull("a")
	if n := len(w.runs("b")); n != 0 {
		t.Error("b started with a broken .spindle.toml")
	}
	stop()
	if err := w.open().Serve(context.Background()); err == nil || !strings.Contains(err.Error(), "max_tasks: 0 lets no task start") {
		t.Errorf("serve starts with %v", err)
	}
	w.push(controlFile, control)
	w.git("fetch", "-q")
	w.serve()
	w.openPull("b")
}

func TestServeRefusesToStart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.serve()
	w.until("serve holds its lock", func() bool {
		err := w.open().Once(context.Background())
		return errors.Is(err, ErrServed)
	})

	other := newWorld(t, controlFile, "")
	if err := other.open().Serve(context.Background()); err == nil || !strings.Contains(err.Error(), `does not support "claude-code"; it supports fake`) {
		t.Errorf("serve without an adapter gives %v", err)
	}
	other.git("remote", "remove", "origin")
	if err := other.open().Serve(context.Background()); err == nil || !strings.Contains(err.Error(), "git remote add origin") {
		t.Errorf("serve without a remote gives %v", err)
	}
}

// serve --once makes one step at a time.
func TestOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	once := func() {
		t.Helper()
		if err := w.open().Once(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	once()
	if r := w.record("a"); r.Attempt != 1 || r.Session.ID == "" {
		t.Fatalf("after one pass: %+v", r)
	}
	w.until("the session claims", func() bool { return w.claims() == 1 })
	once()
	w.merge("a")
	once()
	w.gone("a")
}

// However many tasks there are, a pass without news starts at most six git
// processes, a look at the server included.
func TestAnIdlePassStartsFewProcesses(t *testing.T) {
	counts := map[int]int{}
	for _, n := range []int{1, 10} {
		w := newWorld(t, controlFile, fmt.Sprintf("max_tasks = %d\n\n[profiles.big]\nharness = \"fake\"\n", n))
		for i := range n {
			id := fmt.Sprintf("t%d", i)
			if i%2 == 0 {
				w.play(id, w.builds(id))
			} else {
				w.play(id, w.script(commit(id+".txt"), []fake.Step{fake.HangForever()}))
			}
			w.add(plan{id: id})
		}
		stop := w.serve()
		for i := range n {
			if i%2 == 0 {
				w.openPull(fmt.Sprintf("t%d", i))
				w.when(fmt.Sprintf("t%d", i), "rests", func(r lifecycle.Record) bool { return len(r.Effects) == 0 })
			} else {
				w.when(fmt.Sprintf("t%d", i), "has its commit", func(r lifecycle.Record) bool {
					return r.State == lifecycle.Building && r.Head != w.git("rev-parse", "origin/main")
				})
			}
		}
		stop()

		calls := countGit(t)
		s, done, err := w.open().newServer(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		settle := func() {
			for s.pass(); s.pending > 0; {
				(<-s.mail)()
			}
		}
		settle() // reads trunk and joins the branches once
		s.looks.server.next = time.Time{}
		before := calls()
		settle()
		counts[n] = calls() - before
		if s.looks.server.next.IsZero() {
			t.Error("the pass did not look at the server")
		}
		done()
	}
	if counts[1] != counts[10] || counts[1] > 6 || counts[1] == 0 {
		t.Errorf("git processes of an idle pass by the number of tasks: %v, want the same number, at most 6", counts)
	}
}

// countGit puts a script before git that notes each call. Those with -C are of
// the pull request server of the test.
func countGit(t *testing.T) (calls func() int) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	write(t, filepath.Join(dir, "git"), "#!/bin/sh\n[ \"$1\" = -C ] || echo x >> '"+log+"'\nexec '"+git+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(dir, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "x")
	}
}

func TestAdd(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	add := func(q AddRequest) (Added, error) { t.Helper(); return w.open().Add(ctx, q) }
	a := plan{id: "a", touches: "src/**"}
	w.add(a)

	got, err := add(AddRequest{Check: true, Dirs: []string{plan{id: "b", touches: "src/x"}.write(t)}, SkipCheckVerify: true})
	if err != nil || got.Commit != "" || !slices.EqualFunc(got.Collisions["b"], []string{"a"}, func(c task.Collision, id string) bool { return c.ID == id }) {
		t.Errorf("the check gives %+v, %v", got, err)
	}
	if left := w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/tasks/"); left != "docs/spindle/tasks/a" {
		t.Errorf("after a check trunk has %s", left)
	}
	inside := filepath.Join(w.Repo, "docs/spindle/tasks/c")
	write(t, filepath.Join(inside, "task.toml"), "title = \"T\"\n")
	for name, tc := range map[string]struct {
		dir, want string
	}{
		"unknown need":           {plan{id: "b", needs: []string{"nobody"}}.write(t), `"nobody" is no open or closed task`},
		"unknown profile":        {plan{id: "b", more: "profile = \"huge\"\n"}.write(t), `profile: "huge" is not in .spindle.toml`},
		"a cycle":                {plan{id: "a", needs: []string{"a"}}.write(t), "is in a cycle"},
		"a folder of trunk":      {inside, "the next git pull would fail"},
		"unknown condition need": {plan{id: "b", needs: []string{"a/looks"}}.write(t), `has no human condition "looks"`},
	} {
		if _, err := add(AddRequest{Dirs: []string{tc.dir}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

// A builder must not change its own spec.
func TestCommandsOfTheUserInATaskWorktree(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	r, ctx := w.openIn(w.worktree("a")), context.Background()
	_, replied := r.Reply(ctx, "a", lifecycle.Reply{Text: "x"})
	_, added := r.Add(ctx, AddRequest{Dirs: []string{plan{id: "b"}.write(t)}, SkipCheckVerify: true})
	_, cancelled := r.Cancel(ctx, "a")
	for name, err := range map[string]error{"reply": replied, "add": added, "cancel": cancelled} {
		var refusal *lifecycle.Refusal
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Why, "for the user only") || !slices.Contains(refusal.Valid, "spindle task finish --report <file>") {
			t.Errorf("%s in the worktree gives %v", name, err)
		}
	}
	if err := r.Finish(ctx, os.Getenv, "x"); err == nil || !strings.Contains(err.Error(), "runs in no session of fake") {
		t.Errorf("finish outside a session gives %v", err)
	}
	if _, err := w.open().SessionStart(ctx, nil); !errors.Is(err, ErrNoTask) {
		t.Errorf("the hook outside a task worktree gives %v", err)
	}
}
