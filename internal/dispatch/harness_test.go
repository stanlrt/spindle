package dispatch

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// One bad task is blocked and stops nobody. The second one in a row stops the
// harness, also for the next serve.
func TestTwoBadTasksStopTheHarness(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 3\n\n[profiles.big]\nharness = \"fake\"\n")
	dies := fake.Script{Steps: []fake.Step{fake.End()}}
	w.play("bad-1", dies)
	w.play("bad-2", dies)
	w.play("good-1", w.builds("good-1"))
	w.play("good-2", w.held(commit("good-2.txt"), w.finish("x")))
	w.play("late", w.builds("late"))
	w.add(plan{id: "bad-1"}, plan{id: "good-1"})
	stop := w.serve()
	w.reaches("bad-1", lifecycle.Blocked)
	w.merge("good-1") // the bad task does not stop the good one
	w.gone("good-1")

	w.add(plan{id: "good-2"})
	w.reaches("good-2", lifecycle.Building)
	// The claim of good-1 may have come after the first bad task. It ended the
	// row then.
	bad := []string{"bad-1", "bad-2"}
	w.add(plan{id: "bad-2"})
	w.reaches("bad-2", lifecycle.Blocked)
	if !w.harness().Stopped() {
		w.reply("bad-1", lifecycle.Reply{})
		w.until("the harness stops", func() bool { return w.harness().Stopped() })
	}
	stop()
	w.serve()
	w.add(plan{id: "late"})
	w.release("good-2")
	w.openPull("good-2") // a session at work goes on
	var named []string
	for _, f := range w.harness().Failures {
		named = append(named, f.Task)
		if !strings.Contains(f.Reason, "no session came up") {
			t.Errorf("the reason of %s is %q", f.Task, f.Reason)
		}
	}
	if slices.Sort(named); !slices.Equal(named, bad) {
		t.Errorf("the stop names %v, want %v", named, bad)
	}
	time.Sleep(5 * w.Limits.Pass)
	if n := len(w.runs("late")); n != 0 {
		t.Errorf("%d sessions started on the stopped harness", n)
	}

	// A reply starts only its own task. Its commit ends the stop.
	w.play("bad-2", w.builds("bad-2"))
	before := len(w.runs("bad-1"))
	w.reply("bad-2", lifecycle.Reply{})
	w.openPull("bad-2")
	w.openPull("late")
	if n := len(w.runs("bad-1")); n != before {
		t.Errorf("bad-1 started again without a reply")
	}
}

// The closing of all bad tasks ends the stop too.
func TestCancellingTheBadTasksEndsTheStop(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, id := range []string{"bad-1", "bad-2"} {
		w.play(id, fake.Script{Steps: []fake.Step{fake.End()}})
	}
	w.play("late", w.builds("late"))
	w.add(plan{id: "bad-1"}, plan{id: "bad-2"})
	w.serve()
	w.until("the harness stops", func() bool { return w.harness().Stopped() })
	w.add(plan{id: "late"})
	for _, id := range []string{"bad-1", "bad-2"} {
		if _, err := w.open().Cancel(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		w.gone(id)
	}
	w.openPull("late")
}

// A harness that refuses is no failure of a task. It is asked again.
func TestARefusedPreflight(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.fake.Play(fake.Rule{Scripts: []fake.Script{{Preflight: "the folder is not trusted"}}})
	w.add(plan{id: "a"})
	w.serve()
	w.until("the refusal is known", func() bool { return w.harness().Refusal.Reason != "" })
	if got, want := w.harness().Refusal.Reason, "the folder is not trusted; run fake trust "+w.Repo; got != want {
		t.Errorf("refusal %q, want %q", got, want)
	}
	w.fake.Play(fake.Rule{Scripts: []fake.Script{w.builds("a")}})
	w.openPull("a")
	if r, h := w.record("a"), w.harness(); r.Counts != (lifecycle.Counts{}) || h.Refusal.Reason != "" || len(h.Failures) > 0 {
		t.Errorf("counts %+v, harness %+v", r.Counts, h)
	}
}

// Only the start finds that the folder is not trusted.
func TestAStartThatNeedsASetup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", fake.Script{Setup: "the folder is not trusted"}, fake.Script{Setup: "the folder is not trusted"}, fake.Script{Setup: "the folder is not trusted"}, w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	r := w.when("a", "shows the refusal", func(r lifecycle.Record) bool { return r.Refusal.Reason != "" })
	if !strings.Contains(r.Refusal.Reason, "run fake trust") || r.Counts != (lifecycle.Counts{}) {
		t.Errorf("record %+v", r)
	}
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

// The profile of a task can be gone from control.toml by the time of a launch.
func TestAnUnknownProfile(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, control+"\n[profiles.other]\nharness = \"fake\"\n")
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a", more: "profile = \"other\"\n"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	stop()
	w.push(controlFile, control)
	w.git("fetch", "-q")
	w.serve()
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	// The slot is free once the old session has ended.
	r := w.when("a", "shows the refusal", func(r lifecycle.Record) bool { return r.Refusal.Reason != "" && !r.Slot })
	if !strings.Contains(r.Refusal.Reason, `has no profile "other"`) {
		t.Errorf("record %+v", r)
	}
	w.push(controlFile, control+"\n[profiles.other]\nharness = \"fake\"\n")
	w.when("a", "works again", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && r.Attempt == 2 })
}

// A start that hangs ends after its limit, and the session that it brought up
// all the same is stopped before the next one.
func TestAStartThatHangs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	hangs := fake.Script{Steps: []fake.Step{fake.HangForever()}, Hang: fake.HangAfter}
	w.play("a", hangs, w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.when("a", "is launched", func(r lifecycle.Record) bool { return r.Launched })
	w.until("the session is there", func() bool { return len(w.runs("a")) == 1 })
	w.later(w.Limits.StartWait + time.Second)
	w.openPull("a")
	w.checkSessions("a")
	if rows := w.rows("a"); !slices.Contains(rows, "starting/launch_failed/first") {
		t.Errorf("rows %v", rows)
	}
}

// The hook proof of a start that hangs is enough to go on with its session.
func TestAStartThatHangsButProves(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	hangs := w.builds("a")
	hangs.Hang = fake.HangAfter
	w.play("a", hangs)
	w.add(plan{id: "a"})
	w.serve()
	w.until("the hook wrote its proof", func() bool { return exists(inWorkspace(w.worktree("a"), seenFile)) })
	w.later(w.Limits.StartWait + time.Second)
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}
