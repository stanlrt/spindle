package lifecycle

import (
	"slices"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

// fail takes a task with a session of the harness h to blocked by a harness
// failure at the given time.
func fail(t *testing.T, hs Harnesses, id string, at time.Time) Harnesses {
	t.Helper()
	r := with(building(), func(r *Record) { r.Task, r.Counts.Losses = id, 1 })
	f := facts()
	f.Now, f.Harnesses = at, hs
	res := must(t, r, f, seen(EventSessionLost))
	wantState(t, res.Record, Blocked)
	return res.Harnesses
}

// commit reports a commit of a session that was launched at the given time.
func commit(t *testing.T, hs Harnesses, launched time.Time) Harnesses {
	t.Helper()
	f := facts()
	f.Harnesses = hs
	r := with(building(), func(r *Record) { r.Task, r.LaunchedAt = "good", launched })
	return must(t, r, f, Progress{Head: launched.String()}).Harnesses
}

func TestStopRule(t *testing.T) {
	min := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	one := fail(t, Harnesses{}, "a", min(1))
	if h := one["h"]; h.Stopped() || len(h.Failures) != 1 || h.Failures[0].Reason == "" {
		t.Fatalf("one bad task: %+v", h)
	}
	if fail(t, one, "a", min(2))["h"].Stopped() {
		t.Error("the same task twice stops the harness")
	}
	two := fail(t, one, "b", min(5))
	h := two["h"]
	if !h.Stopped() || h.allows("a") || h.allows("good") {
		t.Fatalf("two bad tasks do not stop the harness: %+v", h)
	}

	t.Run("work in between", func(t *testing.T) {
		if fail(t, commit(t, one, min(2)), "b", min(5))["h"].Stopped() {
			t.Error("a commit of a later session does not break the row")
		}
		if !fail(t, commit(t, one, min(0)), "b", min(5))["h"].Stopped() {
			t.Error("a commit of a session from before the first failure breaks the row")
		}
		f := facts()
		f.Harnesses = one
		claims := must(t, with(building(), func(r *Record) { r.LaunchedAt = min(2) }), f, finish()).Harnesses
		if len(claims["h"].Failures) > 0 {
			t.Error("a valid claim does not break the row")
		}
	})
	t.Run("a try", func(t *testing.T) {
		f := facts()
		f.Harnesses = two
		r := with(blockedIn(Building, EventSessionLost), func(r *Record) { r.Counts.Losses = 1 })
		res := must(t, r, f, Reply{})
		h := res.Harnesses["h"]
		if !h.Stopped() || !h.allows("a") || h.allows("b") {
			t.Errorf("a reply to a: %+v", h)
		}
		if again := fail(t, res.Harnesses, "a", min(9))["h"]; again.allows("a") {
			t.Error("the try goes on after the next failure")
		}
	})
	t.Run("the end", func(t *testing.T) {
		if !commit(t, two, min(4))["h"].Stopped() {
			t.Error("a commit of an older session ends the stop")
		}
		if h := commit(t, two, min(6))["h"]; h.Stopped() || len(h.Failures) > 0 {
			t.Error("a commit of a later session does not end the stop")
		}
		f := facts()
		f.Harnesses, f.Now = two.tried("a"), min(6)
		file := with(building(), func(r *Record) { r.Head, r.LaunchedAt = "c1", min(6) })
		for _, c := range []Progress{{}, {Head: "c1"}} {
			if res := must(t, file, f, c); !res.Harnesses["h"].Stopped() || res.Record.Head != "c1" {
				t.Errorf("%+v is no new commit, but ends the stop or changes the head to %q", c, res.Record.Head)
			}
		}
		if r := must(t, file, f, Progress{Head: "c2"}).Record; r.Head != "c2" {
			t.Errorf("the head is %q", r.Head)
		}
		early := steps(t, launching(), f, Launched{Run: 1, Nonce: "n1", Head: "c1", Lease: time.Hour}).Record
		if h := must(t, early, f, Progress{Head: "c2"}).Harnesses["h"]; h.Stopped() {
			t.Error("a commit that comes before the harness reported its session does not end the stop")
		}
		f = facts()
		f.Harnesses = two
		cancel := func(id string) {
			f.Harnesses = must(t, with(blockedIn(Building, EventIdle), func(r *Record) { r.Task = id }), f, closing(task.Cancelled)).Harnesses
		}
		if cancel("a"); !f.Harnesses["h"].Stopped() {
			t.Error("closing one of two tasks ends the stop")
		}
		if cancel("b"); f.Harnesses["h"].Stopped() {
			t.Error("closing all tasks does not end the stop")
		}
	})
	t.Run("joins during the stop", func(t *testing.T) {
		h := fail(t, two, "c", min(8))["h"]
		if len(h.Failures) != 3 || !h.StoppedAt.Equal(min(5)) {
			t.Errorf("%+v", h)
		}
	})
}

// A launch that was asked for before the stop is held back at its next step.
func TestStopHoldsBackALaunch(t *testing.T) {
	stopped := facts()
	stopped.Harnesses = Harnesses{"h": {StoppedAt: t0, Failures: []Failure{{Task: "x"}, {Task: "y"}}}}
	again := with(launching(), func(r *Record) { r.Attempt, r.Nonce, r.Launched = 1, "n1", true })
	for name, tc := range map[string]struct {
		r     Record
		c     Change
		stops bool // a session of the task may live
	}{
		"before its first run":    {with(launching(), func(r *Record) { r.Effects[0].Run = 0 }), Begin{Launch}, false},
		"after a restart":         {again, Begin{Launch}, true},
		"after a long setup":      {launching(), Launched{Run: 1, Nonce: "n2", Lease: time.Hour}, false},
		"of a later attempt":      {with(again, func(r *Record) { r.Launched = false }), Launched{Run: 1, Nonce: "n2", Lease: time.Hour}, false},
		"of a session to replace": {with(again, func(r *Record) { r.Launched = false }), Begin{Launch}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := wantDropped(t, tc.r, stopped, tc.c, "h is stopped").Record
			if r.Launched || r.effect(Launch) >= 0 || r.Attempt != tc.r.Attempt || r.Nonce != tc.r.Nonce {
				t.Errorf("the launch goes on: %+v", r)
			}
			if w := r.Waiting(stopped); w.For != ForHarness {
				t.Errorf("waits for %+v", w)
			}
			if r.Slot != tc.stops || r.effect(Stop) >= 0 != tc.stops {
				t.Fatalf("slot %v, effects %+v", r.Slot, r.Effects)
			}
			if tc.stops {
				r = steps(t, r, stopped, Begin{Stop}).Record
				r = steps(t, r, stopped, Finished{Stop, r.Runs}, GiveSlotBack{}).Record
			}
			relaunch(t, r, facts(), "n9", "s9") // once the stop is over
		})
	}
	// A reply to a task of the row is a try, and its launch goes on.
	try := stopped
	try.Harnesses = stopped.Harnesses.blocked("h", Failure{Task: "a"}, 2).tried("a")
	steps(t, launching(), try, Begin{Launch}, Launched{Run: 2, Nonce: "n2", Lease: time.Hour})
	// A session that came up before the stop goes on.
	r := steps(t, launching(), facts(), Launched{Run: 1, Nonce: "n1", Lease: time.Hour}).Record
	steps(t, r, stopped, Started{1, Session{"h", "s1"}}, Proof{"n1", "s1"})
}

// Only failures that may be the fault of the harness count.
func TestWhatCountsAsHarnessFailure(t *testing.T) {
	want := []string{
		"building/idle_without_claim/else", "building/lease_expired/else", "building/session_lost/else", "reviewing/reviewer_lost/else", "starting/launch_failed/else",
	}
	var got []string
	for id, c := range rowCases() {
		if res := must(t, c.from, facts(), c.change); len(res.Harnesses["h"].Failures) > 0 {
			got = append(got, id)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("counted: %q\nwant: %q", got, want)
	}
	login := seen(EventNeedsInput)
	login.NoPrompt = true
	res := must(t, building(), facts(), login)
	if len(res.Harnesses["h"].Failures) != 1 {
		t.Error("an expired login does not count")
	}
	if want := "the session stopped working, and its harness names no question"; res.Record.Reason != want {
		t.Errorf("reason %q", res.Record.Reason)
	}
}

func TestWhomAWaitingLaunchWaitsFor(t *testing.T) {
	for want, r := range map[Waiter]Record{
		ForSpindle: dispatched(),
		ForSlot:    with(dispatched(), func(r *Record) { r.Slot = false }),
		ForPerson:  with(dispatched(), func(r *Record) { r.Refusal.Reason = "no profile big" }),
	} {
		if w := r.Waiting(facts()); w.For != want {
			t.Errorf("waits for %+v, want %s", w, want)
		}
	}
}

func TestSlots(t *testing.T) {
	name := func(id string, r Record) Record { r.Task = id; return r }
	noSlot := func(r *Record) { r.Slot = false }
	rs := []Record{
		name("d", with(dispatched(), noSlot)),
		name("c", dispatched()),
		name("b", with(dispatched(), noSlot)),
		name("e", launching()),
		name("f", building()),
		name("g", published()),
		name("other", with(dispatched(), func(r *Record) { r.Slot, r.Harness = false, "stopped" })),
	}
	f := facts()
	f.Harnesses = Harnesses{"stopped": {StoppedAt: t0, Failures: []Failure{{Task: "x"}, {Task: "y"}}}}
	if got := CountSlots(rs, f); got != (Slots{Used: 3, Waiting: 2}) {
		t.Errorf("slots %+v", got)
	}
	if got := ToLaunch(rs, f); !slices.Equal(got, []string{"c", "b", "d"}) {
		t.Errorf("launches %q", got)
	}
}
