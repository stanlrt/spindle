package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// change replaces the spec of a task on trunk.
func (w *world) change(p plan, now bool) error {
	w.t.Helper()
	_, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{p.write(w.t)}, Now: now, SkipCheckVerify: true})
	return err
}

// Of three tasks at work, only the corrected one starts again.
func TestACorrectionTouchesOneTask(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 3\n\n[profiles.big]\nharness = \"fake\"\n")
	ids := []string{"a", "b", "c"}
	for _, id := range ids {
		w.play(id, w.script([]fake.Step{fake.HangForever()}))
		w.add(plan{id: id})
	}
	w.serve()
	for _, id := range ids {
		w.reaches(id, lifecycle.Building)
	}
	works := func(attempt int) func(lifecycle.Record) bool {
		return func(r lifecycle.Record) bool { return r.State == lifecycle.Building && r.Attempt == attempt }
	}
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	w.when("a", "starts again", works(2))
	if err := w.change(plan{id: "b", spec: "# Another spec\n\n## Decisions\n\n- Default.\n"}, true); err != nil {
		t.Fatal(err)
	}
	w.when("b", "starts again", works(2))
	b := w.runs("b")[1]
	if text := b.Texts[0]; !b.Resumed || !strings.Contains(text, "changed spec.md") || !strings.Contains(text, taskDir) {
		t.Errorf("b was told %q", text)
	}
	if spec, _ := os.ReadFile(inWorkspace(w.worktree("b"), taskCopy, "spec.md")); string(spec) != "# Another spec\n\n## Decisions\n\n- Default.\n" {
		t.Errorf("the worktree has the spec %q", spec)
	}
	// Without --now, the change waits for the claim.
	if err := w.change(plan{id: "c", spec: "# Another spec\n\n## Decisions\n\n- Default.\n"}, false); err != nil {
		t.Fatal(err)
	}
	w.when("c", "keeps the change", func(r lifecycle.Record) bool { return len(r.Undelivered()) == 1 })
	time.Sleep(5 * w.Limits.Pass)
	for id, want := range map[string]int{"a": 2, "b": 2, "c": 1} {
		if n := len(w.runs(id)); n != want {
			t.Errorf("%s had %d sessions, want %d", id, n, want)
		}
	}
}

// Changed checks reach the agent as well.
func TestChangedChecksAreAMessage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("1.txt"), w.finish("x")), w.script(w.finish("x")))
	p := plan{id: "a"}
	w.add(p)
	w.serve()
	w.reaches("a", lifecycle.Building)
	dir := p.write(t)
	write(t, filepath.Join(dir, "checks", "run.sh"), "true\n")
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
		t.Fatal(err)
	}
	w.when("a", "keeps the change", func(r lifecycle.Record) bool { return len(r.Undelivered()) == 1 })
	w.release("a")
	w.openPull("a")
	runs := w.runs("a")
	if len(runs) != 2 || !strings.Contains(runs[1].Texts[0], "git ls-tree -r ") {
		t.Errorf("runs %+v", runs)
	}
}

// A queued correction arrives before a candidate is built, also when the session
// first asks and then finishes in one turn.
func TestAQueuedCorrection(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("1.txt"), w.block("which format?"), w.finish("x")))
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{w.script(commit("2.txt"), w.finish("x"))}})
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.reply("a", lifecycle.Reply{Text: correction})
	w.release("a")
	if got := w.onCandidate("a"); !slices.Equal(got, []string{"1.txt", "2.txt"}) {
		t.Errorf("the candidate has %v", got)
	}
	if n := len(w.pulls("a")); n != 1 {
		t.Errorf("%d pull requests, but the first claim did not know the correction", n)
	}
	w.checkClaims("a")
}

// The correction survives a launch that fails twice, and a fresh session also
// gets one that was delivered before.
func TestCorrectionsSurviveFailedLaunches(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Scripts: []fake.Script{{Refuse: "no more memory"}, {Refuse: "no more memory"}, w.script([]fake.Step{fake.HangForever()})}})
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "no more memory") || !strings.Contains(r.Reason, "--fresh") {
		t.Errorf("reason %q", r.Reason)
	}
	w.reply("a", lifecycle.Reply{})
	w.when("a", "has the correction", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && len(r.Undelivered()) == 0 })
	runs := w.runs("a")
	if text := runs[1].Texts[0]; !strings.Contains(text, "The user says: "+correction) || !strings.Contains(text, "before.)") {
		t.Errorf("the session got %q, want the correction with a note that it may repeat", text)
	}
	w.reply("a", lifecycle.Reply{Text: "and no dots", Now: true, Fresh: true})
	w.when("a", "starts afresh", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && len(w.runs("a")) == 3 })
	last := w.runs("a")[2]
	if last.Resumed || !strings.Contains(last.Texts[0], correction) || !strings.Contains(last.Texts[0], "and no dots") {
		t.Errorf("the fresh session (resumed: %v) got %q", last.Resumed, last.Texts[0])
	}
}

// A correction takes the pull request back, also when the server is away.
func TestACorrectionInMergeReady(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	first, second := w.turns("a")
	w.play("a", first)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{second}})
	w.add(plan{id: "a"})
	w.serve()
	old := w.openPull("a")
	if err := w.Server.SetDown(true); err != nil {
		t.Fatal(err)
	}
	if err := w.change(plan{id: "a", spec: "# Other\n\n## Decisions\n\n- Other.\n"}, false); err == nil || !strings.Contains(err.Error(), "needs --now") {
		t.Errorf("the change of a finished task gives %v", err)
	}
	w.reply("a", lifecycle.Reply{Text: correction})
	r := w.when("a", "cannot publish", func(r lifecycle.Record) bool {
		e, ok := r.Effect(lifecycle.Withdraw)
		return r.State == lifecycle.MergeReady && ok && e.Reason != ""
	})
	if f, err := w.open().store.Facts(); err != nil || !strings.Contains(r.Waiting(f).Text, "no answer from the server") {
		t.Errorf("waits for %+v, %v", r.Waiting(f), err)
	}
	if err := w.Server.SetDown(false); err != nil {
		t.Fatal(err)
	}
	w.when("a", "has a new candidate", func(r lifecycle.Record) bool { return r.Candidate != nil && r.Candidate.Ref != "" })
	pulls := w.pulls("a")
	if len(pulls) != 2 || pulls[0].URL != old.URL || pulls[0].State != landtest.Closed || pulls[1].State != landtest.Open {
		t.Errorf("pull requests %+v", pulls)
	}
	w.merge("a")
	w.gone("a")
}

// The correction comes while the pull request is being opened.
func TestACorrectionDuringAPublication(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	opened, goOn := make(chan struct{}), make(chan struct{})
	first := sync.OnceFunc(func() { close(opened); <-goOn })
	w.probe = func(point string) {
		if point == "after publish: publish the candidate" {
			first()
		}
	}
	turn1, turn2 := w.turns("a")
	w.playStory("a", turn1, turn2)
	w.add(plan{id: "a"})
	w.serve()
	<-opened
	w.reply("a", lifecycle.Reply{Text: correction})
	w.when("a", "has a second session", func(lifecycle.Record) bool { return len(w.runs("a")) == 2 }) // a launch does not wait
	if pulls := w.pulls("a"); len(pulls) != 1 || pulls[0].State != landtest.Open {
		t.Errorf("pull requests before the end of the publication: %+v", pulls)
	}
	close(goOn)
	w.openPull("a")
	if pulls := w.pulls("a"); len(pulls) != 2 || pulls[0].State != landtest.Closed {
		t.Errorf("pull requests %+v", pulls)
	}
	w.merge("a")
	w.gone("a")
	w.checkStory("a")
}

// The user merges first, so the correction is not part of what landed.
func TestACorrectionThatComesTooLate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.openPull("a")
	stop()
	w.merge("a")
	w.reply("a", lifecycle.Reply{Text: correction})
	w.serve()
	r := w.when("a", "is cleaned up", func(r lifecycle.Record) bool { return r.State == lifecycle.Done && len(r.Effects) == 0 })
	f, err := w.open().store.Facts()
	if wait := r.Waiting(f); err != nil || wait.For != lifecycle.ForPerson || !strings.Contains(wait.Text, correction) {
		t.Errorf("waits for %+v, %v", wait, err)
	}
	if out, err := w.open().Cancel(context.Background(), "a"); err != nil || out != RecordDropped {
		t.Fatalf("cancel late correction = %v, %v", out, err)
	}
	w.gone("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}
