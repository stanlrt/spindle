package dispatch

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// The successor of a session makes the claims of the old one worthless. Here
// the old one goes on writing after its end was reported.
func TestASessionClaimsAfterItsSuccessorStarted(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old := w.script([]fake.Step{fake.HangForever()})
	old.Linger = []fake.Step{
		fake.Await(".spindle/go"), fake.Write(reportFile, report("x")),
		fake.Exec(w.spindle("task", "finish", "--report", reportFile)...), fake.Write(".spindle/late", ""),
	}
	w.play("a", old)
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: []fake.Script{
		w.script(commit("1.txt"), []fake.Step{fake.Await(".spindle/late")}, w.finish("x")),
	}})
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.reply("a", lifecycle.Reply{Text: correction, Now: true, Fresh: true})
	w.when("a", "has a second session", func(r lifecycle.Record) bool { return r.Attempt == 2 && r.State == lifecycle.Building })
	w.release("a")
	w.openPull("a")
	runs := w.runs("a")
	if log := strings.Join(runs[0].Log, "\n"); !strings.Contains(log, "has taken over this task") {
		t.Errorf("the late claim was not refused:\n%s", log)
	}
	if r := w.record("a"); len(runs) != 2 || r.Counts != (lifecycle.Counts{}) || r.Session.ID != runs[1].Ref.ID {
		t.Errorf("%d sessions, record %+v", len(runs), r)
	}
	w.checkClaims("a")
}

// A session claims in the moment in which the launch of its successor is about
// to stop it. The launch must not make that claim worthless.
func TestASessionClaimsJustBeforeItIsStopped(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// The launch must begin in the pass that sees the reply, and be faster than
	// the next pass, which would find the claim.
	w.Limits.Pass, w.Limits.Server, w.Limits.Poll, w.Limits.Retry = time.Second, time.Hour, time.Hour, time.Hour
	w.save()
	first := w.held(commit("a1.txt"), w.finish("part 1"))
	_, second := w.turns("a")
	w.playStory("a", first, second)
	w.add(plan{id: "a"})
	claim := sync.OnceFunc(func() {
		w.release("a")
		w.until("the session claims", func() bool { return w.claims() == 1 })
	})
	w.probe = func(point string) {
		if point == "before launch: stop the session" {
			claim()
		}
	}
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	w.openPull("a")
	if rows := w.rows("a"); !slices.Contains(rows, "starting/finish_claimed/correction") {
		t.Errorf("rows %v", rows)
	}
	w.checkClaims("a")
}

// Nothing starts beside a session that does not end, and its claim still counts.
func TestASessionThatCannotBeStopped(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	stubborn := w.held(commit("1.txt"), w.finish("x"))
	stubborn.NoStop = true
	w.play("a", stubborn)
	w.add(plan{id: "a"})
	w.serve()
	first := w.reaches("a", lifecycle.Building)
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	w.when("a", "launches", func(r lifecycle.Record) bool {
		e, ok := r.Effect(lifecycle.Launch)
		return ok && e.Run != 0
	})
	time.Sleep(5 * w.Limits.Pass) // the limit of the run begins with it
	w.later(w.Limits.Limits.ProofWait + w.Limits.Stop)
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "did not end") || !strings.Contains(r.Reason, "fake open "+first.Session.ID) {
		t.Errorf("reason %q", r.Reason)
	}
	w.release("a")
	// The claim counts, and a correction that it does not know sends the task on.
	w.when("a", "accepts the claim", func(r lifecycle.Record) bool { return r.Accepted != "" })
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
	if rows := w.rows("a"); !slices.Contains(rows, "blocked/finish_claimed/correction") {
		t.Errorf("rows %v", rows)
	}
}

// A person works in the worktree, so no session starts there.
func TestAPersonWorksInTheWorktree(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	mine := w.fake.OpenInTerminal(w.worktree("a"))
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "terminal") || !strings.Contains(r.Reason, "fake open "+mine.ID) {
		t.Errorf("reason %q", r.Reason)
	}
	w.fake.Kill(mine)
	w.reply("a", lifecycle.Reply{})
	w.when("a", "works again", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && r.Attempt == 2 })
}

// Only results renew a lease, never the word "working".
func TestLeases(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 3\n\n[profiles.big]\nharness = \"fake\"\n")
	hour := time.Hour + time.Minute
	w.play("idles", w.script([]fake.Step{fake.HangForever()}))
	w.play("commits", w.held(commit("1.txt"), []fake.Step{fake.HangForever()}))
	w.play("writes", w.held([]fake.Step{fake.Write("draft.txt", "x"), fake.HangForever()}))
	w.add(plan{id: "idles"}, plan{id: "commits"}, plan{id: "writes"})
	w.serve()
	for _, id := range []string{"idles", "commits", "writes"} {
		w.reaches(id, lifecycle.Building)
	}
	w.later(hour / 2)
	w.release("commits")
	w.when("commits", "renews its lease", func(r lifecycle.Record) bool { return r.Lease.Ends.Sub(r.LaunchedAt) > hour })
	// The clock of the files is the real one, so the lease of this task must
	// have begun before the file, by any clock.
	w.release("writes")
	w.until("the file is there", func() bool { return exists(w.worktree("writes") + "/draft.txt") })
	w.later(hour / 2)
	w.when("idles", "gets a second session", func(r lifecycle.Record) bool { return r.Attempt == 2 && r.State == lifecycle.Building })
	w.when("writes", "renews its lease", func(r lifecycle.Record) bool { return r.Lease.Ends.Sub(r.LaunchedAt) > hour })
	for _, id := range []string{"commits", "writes"} {
		if r := w.record(id); r.Attempt != 1 || r.State != lifecycle.Building {
			t.Errorf("%s is %s with attempt %d", id, r.State, r.Attempt)
		}
	}
	// The second end of a lease is the last one.
	w.later(hour)
	if r := w.reaches("idles", lifecycle.Blocked); !strings.Contains(r.Reason, "no progress") {
		t.Errorf("reason %q", r.Reason)
	}
}

// The session asks, the lease passes, and the user answers late.
func TestAnAnswerAfterTheEndOfTheLease(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Ask("tabs?"), fake.Await(".spindle/go")}, commit("1.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	w.serve()
	r := w.reaches("a", lifecycle.Blocked)
	w.later(3 * time.Hour)
	w.fake.Type(ref(r), "tabs")
	w.reaches("a", lifecycle.Building)
	time.Sleep(5 * w.Limits.Pass)
	w.release("a")
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

// A session that dies is resumed once. The second time, the user decides.
func TestASessionThatDies(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script(commit("1.txt"), []fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	for n := 1; n <= 2; n++ {
		r := w.when("a", "works", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && r.Attempt == n })
		w.fake.Kill(ref(r))
	}
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "ended without a claim, for the second time") {
		t.Errorf("reason %q", r.Reason)
	}
	if runs := w.runs("a"); len(runs) != 2 || !runs[1].Resumed || runs[1].Texts[0] != "go on" {
		t.Errorf("runs %+v", runs)
	}
}
