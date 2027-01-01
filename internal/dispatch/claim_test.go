package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
)

// claims reads how many claims the sessions of the test made.
func (w *world) claims() int {
	data, _ := os.ReadFile(w.Claims)
	return strings.Count(string(data), "\n")
}

// away stops serve while the held session of the task does its steps, and starts
// it again after n claims.
func (w *world) away(id string, stop func(), n int) {
	w.t.Helper()
	stop()
	w.release(id)
	w.until("the session claims", func() bool { return w.claims() >= n })
	w.serve()
}

// onCandidate lists the files of the candidate of a task beside those of trunk.
func (w *world) onCandidate(id string) []string {
	w.t.Helper()
	c := w.openPull(id)
	r := w.record(id)
	if r.Candidate == nil {
		w.t.Fatalf("%s has no candidate, but the pull request %s", id, c.URL)
	}
	return strings.Fields(w.git("diff", "--name-only", "--diff-filter=A", r.Candidate.Base, r.Candidate.Commit, "--", ":!docs"))
}

func TestTheLastClaimCounts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("twice", w.held(commit("1.txt"), w.finish("x"), commit("2.txt"), w.finish("y")))
	w.play("both", w.held(commit("3.txt"), w.block("which format?"), w.finish("z")))
	w.add(plan{id: "both"}, plan{id: "twice"})
	stop := w.serve()
	w.reaches("both", lifecycle.Building)
	w.reaches("twice", lifecycle.Building)
	stop()
	w.release("both")
	w.away("twice", func() {}, 4)
	if got := w.onCandidate("twice"); !slices.Equal(got, []string{"1.txt", "2.txt"}) {
		t.Errorf("the candidate has %v, want the files of both commits", got)
	}
	if got := w.onCandidate("both"); !slices.Equal(got, []string{"3.txt"}) {
		t.Errorf("the candidate has %v", got)
	}
	w.checkClaims("twice")
}

// The user answers in the session, which claims before anybody has seen it work.
func TestAnAnswerLeadsToAClaimBetweenTwoPolls(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Ask("tabs or blanks?")}, commit("1.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	stop := w.serve()
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "tabs or blanks?") || !strings.Contains(r.Reason, "fake open "+r.Session.ID) {
		t.Errorf("reason %q names neither the question nor the way to the session", r.Reason)
	}
	stop()
	w.fake.Type(ref(r), "tabs")
	w.until("the session claims", func() bool { return w.claims() == 1 })
	w.serve()
	w.openPull("a")
	if slices.Contains(w.rows("a"), "blocked/input_given/else") {
		t.Error("the answer was seen, so this test shows nothing")
	}
}

// The user answers, and the session works on for a while.
func TestAnAnswerUnblocks(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Ask("tabs or blanks?")}, []fake.Step{fake.Await(".spindle/go")}, commit("1.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	stop := w.serve()
	r := w.reaches("a", lifecycle.Blocked)
	stop() // the record alone tells the next serve that the session waited
	w.fake.Type(ref(r), "tabs")
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.release("a")
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

func TestAClaimThatTrunkMadeInvalidGoesBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	merge := []fake.Step{
		fake.Exec("git", "merge", "-q", "origin/main"), fake.Write("app.txt", "both\n"),
		fake.Exec("git", "add", "app.txt"), fake.Exec("git", "commit", "-q", "-m", "merge"),
	}
	w.play("a", w.held([]fake.Step{fake.Commit("app.txt", "mine\n")}, w.finish("x")), w.script(merge, w.finish("x")))
	w.add(plan{id: "a", touches: "app.txt"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	stop()
	w.release("a")
	w.until("the session claims", func() bool { return w.claims() == 1 })
	w.push("app.txt", "theirs\n")
	w.git("fetch", "-q") // or the claim would count, and its candidate conflict later
	w.serve()
	w.openPull("a")
	runs := w.runs("a")
	if len(runs) != 2 || !runs[1].Resumed || !strings.Contains(runs[1].Texts[0], "git merge origin/main") || !strings.Contains(runs[1].Texts[0], "app.txt") {
		t.Errorf("the second session got %+v", runs[len(runs)-1])
	}
	if !slices.Contains(w.rows("a"), "building/claim_rejected/nudge") {
		t.Errorf("rows %v", w.rows("a"))
	}
}

// A turn may end while a command runs that will wake the session.
func TestATurnEndsWhileACommandRuns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	command := []string{"sh", "-c", "while [ ! -e .spindle/go ]; do sleep 0.02; done"}
	waits := w.script([]fake.Step{fake.Background(command...), w.hookStop()})
	waits.Wake = true
	w.play("a", waits)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: fake.Notice(command...), Scripts: []fake.Script{{Steps: slices.Concat(commit("1.txt"), w.finish("x"))}}})
	w.add(plan{id: "a"})
	w.serve()
	w.until("the hook notes the command", func() bool { return exists(inWorkspace(w.worktree("a"), waitingFile)) })
	time.Sleep(4 * w.Limits.Idle) // long enough for a nudge, if one came
	w.release("a")
	w.openPull("a")
	if rows := w.rows("a"); slices.Contains(rows, "building/idle_without_claim/nudge") || len(w.runs("a")) != 1 {
		t.Errorf("%d sessions, rows %v", len(w.runs("a")), rows)
	}
	if exists(inWorkspace(w.worktree("a"), waitingFile)) {
		t.Error("the note about the command is left")
	}
}

// A forgotten claim leads to two nudges, and then to the user.
func TestAForgottenClaim(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script(commit("1.txt"), []fake.Step{w.hookStop()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Blocked)
	runs := w.runs("a")
	if len(runs) != 3 || runs[2].Texts[0] != forgottenClaim {
		t.Fatalf("%d sessions, the last one with %q", len(runs), runs[len(runs)-1].Texts)
	}
	if log := strings.Join(runs[0].Log, "\n"); !strings.Contains(log, "The task a has no claim yet") || !strings.Contains(log, "spindle task block") {
		t.Errorf("the stop hook says\n%s", log)
	}
	w.checkSessions("a")
}

// The same commit is claimed again after a correction that needs no change.
func TestASecondClaimForTheSameCommit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.serve()
	w.playStory("a", w.script(commit("1.txt"), w.finish("x")), w.script(w.finish("x")))
	w.story("a")
	if n := len(w.pulls("a")); n != 2 {
		t.Errorf("%d pull requests, want one before the correction and one after it", n)
	}
	w.checkClaims("a")
}

// Without a hook proof nobody knows whether the hooks are on, so the session
// cannot finish the task, also not after the task was blocked.
func TestASessionWithoutAHookProofCannotFinish(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", fake.Script{Steps: slices.Concat(commit("1.txt"), w.finish("x"))})
	w.add(plan{id: "a"})
	w.serve()
	for n := 1; n <= 2; n++ {
		w.until("the session claims", func() bool { return w.claims() == n })
		w.later(w.Limits.ProofWait + time.Second)
	}
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "no hook proof") {
		t.Errorf("reason %q", r.Reason)
	}
	w.when("a", "has stopped its session", func(r lifecycle.Record) bool { return len(r.Effects) == 0 })
	time.Sleep(5 * w.Limits.Pass)
	if r := w.record("a"); r.State != lifecycle.Blocked || r.Accepted != "" || len(w.pulls("a")) > 0 {
		t.Errorf("the claim counted: %+v", r)
	}
}

func TestChecksOfAFinish(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.addSerial(plan{id: "a", touches: "**"}, plan{id: "other"})
	w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
	dir := w.worktree("a")
	at := func(args ...string) string { return testutil.RunGit(t, dir, args...) }
	base := at("rev-parse", "HEAD")
	put := func(name, text string) func() {
		return func() {
			write(t, filepath.Join(dir, name), text)
			at("add", "-A")
			at("commit", "-q", "-m", "x")
		}
	}
	good := report("x")
	for _, tc := range []struct {
		name   string
		change func()
		report string
		want   string // part of the refusal, or empty
	}{
		{"valid", put("a.txt", "x"), good, ""},
		{"nothing changed", func() {}, good, "changes nothing on trunk"},
		{"not committed", func() { write(t, filepath.Join(dir, "new file.txt"), "x") }, good, "not committed: new file.txt"},
		{"another branch", func() { at("switch", "-q", "-c", "mine") }, good, "git switch spindle/a"},
		{"on no branch", func() { at("switch", "-q", "--detach") }, good, "HEAD is not on the branch spindle/a"},
		{"another task", put("docs/spindle/tasks/other/spec.md", "less"), good, "only the user changes it; take the change back with git checkout origin/main"},
		{"its own task", put("docs/spindle/tasks/a/extra.md", "x"), good, "the task a is on trunk"},
		{"a closing line", put("docs/spindle/closed/other.tsv", "x"), good, "only spindle closes tasks"},
		{"a regular file at docs/spindle/closed", put("docs/spindle/closed", "x"), good, "only spindle closes tasks"},
		{"a non-nested file under docs/spindle/tasks", put("docs/spindle/tasks/stray", "x"), good, "directly under docs/spindle/tasks/"},
		{"a new stub", put("docs/spindle/tasks/later/task.toml", "title = \"T\"\n"), good, ""},
		{"a broken stub", put("docs/spindle/tasks/later/task.toml", "titel = \"T\"\n"), good, "titel: is not a known key"},
		{"a new task with a spec", func() {
			write(t, filepath.Join(dir, "docs/spindle/tasks/later/spec.md"), "# S\n")
			put("docs/spindle/tasks/later/task.toml", "title = \"T\"\ntouches = [\"x\"]\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n")()
		}, good, "a builder may only add stubs"},
		{"a report without its interface", put("a.txt", "x"), report(""), "interface: is missing or empty"},
		{"a report without evidence", put("a.txt", "x"), "summary = \"s\"\ninterface = \"i\"\nnot_done = \"n\"\n", `has no entry for the rule "it works"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			defer func() {
				at("switch", "-q", "-f", "spindle/a")
				at("reset", "-q", "--hard", base)
				at("clean", "-q", "-f", "-d")
			}()
			r := w.open()
			ctx := context.Background()
			tr, err := r.openTrunk(ctx)
			if err != nil {
				t.Fatal(err)
			}
			v, err := r.readView(ctx, tr, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := claim{Claim: lifecycle.Claim{Commit: at("rev-parse", "HEAD")}, Kind: finishes, Report: tc.report}
			why, err := r.checkFinish(ctx, tr, v, lifecycle.Record{Task: "a"}, dir, c)
			if err != nil || !strings.Contains(why, tc.want) || (why == "") != (tc.want == "") {
				t.Errorf("got %q, %v; want %q", why, err, tc.want)
			}
		})
	}
}

func TestCheckFinishRefusesVanishedTaskFolder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})
	w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
	dir := w.worktree("a")
	at := func(args ...string) string { return testutil.RunGit(t, dir, args...) }
	write(t, filepath.Join(dir, "a.txt"), "x")
	at("add", "-A")
	at("commit", "-q", "-m", "work")
	// Remove task folder from trunk without a closing line.
	other := filepath.Join(t.TempDir(), "other")
	testutil.RunGit(t, w.Repo, "clone", "-q", w.Server.Repo, other)
	testutil.RunGit(t, other, "rm", "-q", "-r", "docs/spindle/tasks/a")
	testutil.RunGit(t, other, "commit", "-q", "-m", "drop folder")
	testutil.RunGit(t, other, "push", "-q", "origin", "HEAD:main")
	w.git("fetch", "-q")

	r := w.open()
	ctx := context.Background()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := claim{Claim: lifecycle.Claim{Commit: at("rev-parse", "HEAD")}, Kind: finishes, Report: report("x")}
	why, err := r.checkFinish(ctx, tr, v, lifecycle.Record{Task: "a"}, dir, c)
	if err != nil || !strings.Contains(why, "has no folder on trunk") {
		t.Errorf("got %q, %v; want missing folder refusal", why, err)
	}
}

// Git fails in the worktree, and always will. The task must not wait for that.
func TestAFinishInABrokenWorktree(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r, ctx := w.open(), context.Background()
	why, err := r.checkFinish(ctx, nil, nil, lifecycle.Record{Task: "a"}, t.TempDir(), claim{Kind: finishes})
	if err != nil || !strings.Contains(why, "git cannot read the worktree") {
		t.Errorf("got %q, %v", why, err)
	}
}

// An agent may write anything into its worktree. That must not hold the task up.
func TestADamagedClaimCountsAsNone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Write(".spindle/claim.json", "{"), fake.Write(".spindle/attempt.json", "{"), fake.End()}), w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.openPull("a")
	if n := len(w.runs("a")); n != 2 {
		t.Errorf("%d sessions", n)
	}
}
