package lifecycle

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

func wantState(t *testing.T, r Record, want State) {
	t.Helper()
	if r.State != want {
		t.Fatalf("the task is %s (%s), want %s", r.State, r.Reason, want)
	}
}

func wantDropped(t *testing.T, r Record, f Facts, c Change, why string) Result {
	t.Helper()
	res := must(t, r, f, c)
	if !strings.Contains(res.Dropped, why) || res.Dropped == "" {
		t.Errorf("%#v: dropped with %q, want %q", c, res.Dropped, why)
	}
	return res
}

func texts(ms []Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, string(m.Kind)+":"+m.Text)
	}
	return strings.Join(out, ",")
}

// relaunch takes a task that waits for a launch to a working session.
func relaunch(t *testing.T, r Record, f Facts, nonce, session string) Record {
	t.Helper()
	r = steps(t, r, f, Input{Event: EventLaunch, MaxTasks: 9, Harness: "h"}, Begin{Launch}).Record
	r = steps(t, r, f, Launched{Run: r.Runs, Nonce: nonce, Head: "c", Lease: time.Hour},
		Started{Run: r.Runs, Session: Session{"h", session}}).Record
	return r
}

func prove(t *testing.T, r Record, f Facts) Record {
	t.Helper()
	r = steps(t, r, f, Proof{r.Nonce, r.Session.ID}).Record
	if r.State == Starting {
		r = steps(t, r, f, Input{Event: EventSessionSeen}).Record
	}
	return r
}

func TestApplyLeavesItsInputAlone(t *testing.T) {
	for id, c := range rowCases() {
		r := owing(c.from)
		r.Notes = []Message{{Kind: Nudge, Attempt: 1}}
		f := facts()
		f.Harnesses = Harnesses{"h": {Failures: []Failure{{Task: "a", At: t0.Add(-3 * time.Hour)}}}}
		before, harnesses := r.clone(), f.Harnesses.clone()
		if _, err := Apply(r, f, c.change); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r, before) || !reflect.DeepEqual(f.Harnesses, harnesses) {
			t.Errorf("%s changed the record or the harnesses of its caller", id)
		}
	}
}

// A whole life without trouble, and the slot on the way.
func TestLife(t *testing.T) {
	f := facts()
	r := steps(t, newRecord("a"), f, Input{Event: EventDispatch, Ready: true, MaxTasks: 1, Harness: "h", Blobs: oldBlobs}).Record
	if !r.Slot {
		t.Error("the task has no slot while its setup may run")
	}
	r = relaunch(t, r, f, "n1", "s1")
	wantState(t, r, Starting)
	r = prove(t, r, f)
	wantState(t, r, Building)
	r = steps(t, r, f, finish()).Record
	wantState(t, r, Checking)
	if r.Slot || r.Accepted != "c2" {
		t.Errorf("slot %v, accepted %q", r.Slot, r.Accepted)
	}
	r = steps(t, r, f, Begin{Stop}, Begin{CheckGates}).Record
	stop, _ := r.Effect(Stop)
	chk, _ := r.Effect(CheckGates)
	r = steps(t, r, f, Finished{Stop, stop.Run}, Input{Event: EventGatesPassed, Run: chk.Run}).Record
	wantState(t, r, MergeReady)
	r = steps(t, r, f, Begin{Publish}).Record
	publish, _ := r.Effect(Publish)
	r = steps(t, r, f, Built{Run: publish.Run, Commit: "m1", Base: "b1"}, Published{Run: publish.Run, Ref: "pr/1"}).Record
	if w := r.Waiting(f); w.For != ForPerson || w.Text != "merge pr/1" {
		t.Errorf("waits for %+v", w)
	}
	r = steps(t, r, f, closing(task.Done), Begin{Cleanup}).Record
	if res := must(t, r, f, CleanedUp{Run: r.Runs}); !res.Remove {
		t.Errorf("the record stays: %+v", res.Record)
	}
}

func TestDispatchGuard(t *testing.T) {
	good := Input{Event: EventDispatch, Ready: true, MaxTasks: 2, Harness: "h"}
	stopped := Harnesses{"h": {StoppedAt: t0, Failures: []Failure{{Task: "x"}, {Task: "y"}}}}
	refusing := Harnesses{"h": {Refusal: Refused{"run h once", t0}}}
	for name, tc := range map[string]struct {
		in Input
		f  Facts
	}{
		"not ready":           {Input{Event: EventDispatch, MaxTasks: 2, Harness: "h"}, facts()},
		"no slot":             {good, Facts{Now: t0, Limits: DefaultLimits(), Slots: Slots{Used: 2}}},
		"slot for a waiting":  {good, Facts{Now: t0, Limits: DefaultLimits(), Slots: Slots{Used: 1, Waiting: 1}}},
		"the harness stopped": {good, Facts{Now: t0, Limits: DefaultLimits(), Harnesses: stopped}},
		"the harness refuses": {good, Facts{Now: t0, Limits: DefaultLimits(), Harnesses: refusing}},
		"it refused just now": {good, Facts{Now: t0.Add(59 * time.Second), Limits: DefaultLimits(), Harnesses: refusing}},
	} {
		if res := must(t, newRecord("a"), tc.f, tc.in); res.Record.State != Planned || res.Dropped == "" {
			t.Errorf("%s: %s, dropped %q", name, res.Record.State, res.Dropped)
		}
	}
	f := Facts{Now: t0.Add(time.Minute), Limits: DefaultLimits(), Harnesses: refusing}
	if res := must(t, newRecord("a"), f, good); res.Record.State != Starting {
		t.Error("a refusal is not tried again after a minute")
	}
}

// A new harness in the profile frees a task that waits for a stopped one.
func TestProfileNamesAnotherHarness(t *testing.T) {
	f := facts()
	f.Harnesses = Harnesses{"h": {StoppedAt: t0, Failures: []Failure{{Task: "x"}, {Task: "y"}}}}
	r := with(dispatched(), func(r *Record) { r.Slot = false })
	if len(ToLaunch([]Record{r}, f)) > 0 {
		t.Fatal("the harness is not stopped")
	}
	r = steps(t, r, f, LaunchAccepted{"other"}).Record
	if len(ToLaunch([]Record{r}, f)) != 1 {
		t.Error("the task still waits for the old harness")
	}
}

// Preflight passed. The record takes the harness only while no launch is under
// way.
func TestLaunchAccepted(t *testing.T) {
	f := facts()
	f.Harnesses = Harnesses{"other": {Refusal: Refused{"log in", t0}}}
	for name, tc := range map[string]struct {
		r    Record
		want string
	}{
		"waiting":   {dispatched(), "other"},
		"launching": {launching(), "h"},
		"launched":  {launched(), "h"},
		"blocked":   {with(blockedIn(Building, EventIdle), func(r *Record) { r.Launched = false }), "h"},
	} {
		res := must(t, tc.r, f, LaunchAccepted{"other"})
		if res.Record.Harness != tc.want || res.Harnesses["other"].Refusal != (Refused{}) {
			t.Errorf("%s: %s, %+v", name, res.Record.Harness, res.Harnesses["other"])
		}
	}
}

func TestLaunchNeedsSlotAndHarness(t *testing.T) {
	launch := Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}
	waiting := with(dispatched(), func(r *Record) { r.Slot = false })
	full := facts()
	full.Slots.Used = 1
	wantDropped(t, waiting, full, launch, "no slot")
	if r := must(t, dispatched(), full, launch).Record; r.effect(Launch) < 0 {
		t.Error("a task that holds its slot does not launch")
	}
	wantDropped(t, launching(), facts(), launch, "already asked")
	wantDropped(t, launched(), facts(), launch, "attempt 1 is launched")
	stopped := facts()
	stopped.Harnesses = Harnesses{"h": {StoppedAt: t0, Failures: []Failure{{Task: "x"}, {Task: "y"}}}}
	wantDropped(t, dispatched(), stopped, launch, "takes no launch")
	r := must(t, dispatched(), stopped, GiveSlotBack{}).Record
	if r.Slot {
		t.Error("the slot is kept although the harness is stopped")
	}
	if w := r.Waiting(stopped); w.For != ForHarness {
		t.Errorf("waits for %+v", w)
	}
	wantDropped(t, dispatched(), facts(), GiveSlotBack{}, "may start")
	wantDropped(t, r, stopped, GiveSlotBack{}, "holds no slot")
	wantDropped(t, building(), stopped, GiveSlotBack{}, "holds no slot")
	for name, r := range map[string]Record{
		"launching": launching(),
		"launched":  launched(),
		"stopping":  with(dispatched(), func(r *Record) { r.Effects = []Effect{{Kind: Stop}} }),
	} {
		if res := wantDropped(t, r, stopped, GiveSlotBack{}, "may live"); !res.Record.Slot {
			t.Errorf("%s: the slot is free", name)
		}
	}
}

// A refusal is no failure: nothing is counted, the slot is free, and the task
// tries again.
func TestLaunchRefused(t *testing.T) {
	f := facts()
	r := steps(t, dispatched(), f, Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record
	r = steps(t, r, f, Launched{Run: r.Runs, Nonce: "n1", Lease: time.Hour}).Record
	res := must(t, r, f, LaunchRefused{Run: r.Runs, Harness: "h", Reason: "trust the folder: run h there"})
	r, f.Harnesses = res.Record, res.Harnesses
	wantState(t, r, Starting)
	if r.Slot || r.Counts != (Counts{}) || len(f.Harnesses["h"].Failures) > 0 {
		t.Errorf("slot %v, counts %+v, harness %+v", r.Slot, r.Counts, f.Harnesses["h"])
	}
	if w := r.Waiting(f); w.For != ForPerson || !strings.Contains(w.Text, "trust") {
		t.Errorf("waits for %+v", w)
	}
	launch := Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}
	wantDropped(t, r, f, launch, "takes no launch")
	f.Now = t0.Add(time.Minute)
	steps(t, r, f, LaunchAccepted{"h"}, launch)

	// A session that is still being stopped keeps the slot.
	stopping := steps(t, building(), facts(), seen(EventIdle), LaunchRefused{Reason: "no profile big"}).Record
	if !stopping.Slot {
		t.Error("the slot is free while the old session may live")
	}

	// Before a run, a refusal takes back no launch that is under way.
	for _, r := range []Record{launched(), launching()} {
		wantRecord(t, wantDropped(t, r, facts(), LaunchRefused{Reason: "x"}, "under way").Record, r)
	}

	// An unknown profile is refused for this task alone.
	res = must(t, dispatched(), facts(), LaunchRefused{Reason: "no profile big"})
	if res.Record.Refusal.Reason == "" || len(res.Harnesses) > 0 {
		t.Errorf("refusal %+v, harnesses %+v", res.Record.Refusal, res.Harnesses)
	}
	if res := must(t, newRecord("a"), facts(), LaunchRefused{Harness: "h", Reason: "old version"}); !reflect.DeepEqual(res.Record, newRecord("a")) {
		t.Errorf("a planned task got a record: %+v", res.Record)
	}
	// A task-specific refusal (unknown profile / Prepare) is kept on Planned too.
	res = must(t, newRecord("a"), facts(), LaunchRefused{Reason: "no profile big"})
	if res.Record.Refusal.Reason != "no profile big" || res.Record.Waiting(facts()).For != ForPerson {
		t.Errorf("planned refusal = %+v, wait = %+v", res.Record.Refusal, res.Record.Waiting(facts()))
	}
	// A launch run refused before Launched when an earlier session may live asks for Stop and keeps its slot.
	retry := steps(t, building(), facts(), seen(EventIdle), Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record
	res = must(t, retry, facts(), LaunchRefused{Run: retry.Runs, Reason: "no profile big"})
	if !res.Record.Slot || res.Record.effect(Stop) < 0 || res.Record.effect(Launch) >= 0 {
		t.Errorf("refused retry lost Stop or slot: slot=%v effects=%+v", res.Record.Slot, res.Record.Effects)
	}
	// Switching to a new harness whose preflight fails updates Record.Harness.
	sw := steps(t, dispatched(), facts(), LaunchRefused{Harness: "new-h", Reason: "login needed"}).Record
	if sw.Harness != "new-h" {
		t.Errorf("harness = %q, want new-h", sw.Harness)
	}
	// Launched rejects stale Blobs when Record.Told has moved ahead.
	stale := with(launching(), func(r *Record) { r.Told = newBlobs })
	wantDropped(t, stale, facts(), Launched{Run: stale.Runs, Nonce: "n2", Head: "c1", Lease: time.Hour, Blobs: oldBlobs}, "changed")
}

// Results count only while the record names the run, and what was seen of a
// session only for the present attempt.
func TestOutdatedReportsAreDropped(t *testing.T) {
	f := facts()
	r := steps(t, launching(), f, Begin{Launch}).Record // the first run was killed
	for _, c := range []Change{
		Input{Event: EventSetupFailed, Run: 1}, Input{Event: EventWorktreeBusy, Run: 1}, Input{Event: EventLaunchFailed, Run: 1},
		Worktree{Run: 1}, SetupReport{Run: 1}, Launched{Run: 1, Nonce: "n"}, Started{Run: 1, Session: Session{"h", "s"}},
		LaunchRefused{Run: 1}, Finished{Launch, 1},
	} {
		wantDropped(t, r, f, c, "outdated")
	}
	for _, c := range []Change{Built{Run: 1}, Published{Run: 1}, Input{Event: EventPublishFail, Run: 1}, Input{Event: EventConflict, Run: 1}} {
		wantDropped(t, publishing(), f, c, "outdated")
	}
	wantDropped(t, published(), f, Input{Event: EventConflict, Commit: "m0"}, "outdated")
	wantDropped(t, building(), f, Input{Event: EventSessionLost, Attempt: 0}, "attempt 0")
	wantDropped(t, with(building(), func(r *Record) { r.State, r.Launched = Starting, false }), f, seen(EventNeedsInput), "another session")
	wantDropped(t, recordInEachState()[Done], f, CleanedUp{Run: 0}, "outdated")

	// A person closed the task while its session started.
	r = steps(t, launching(), f, Launched{Run: 1, Nonce: "n1", Lease: time.Hour}, closing(task.Cancelled)).Record
	wantDropped(t, r, f, Started{Run: 1, Session: Session{"h", "s1"}}, "outdated")
}

// serve dies between the steps of a launch. The next run writes an attempt of
// its own.
func TestLaunchRunsAgain(t *testing.T) {
	f := facts()
	r := steps(t, launching(), f, Launched{Run: 1, Nonce: "n1", Lease: time.Hour}, Begin{Launch}).Record
	if r.Launched {
		t.Error("the interrupted attempt still counts as launched")
	}
	r = steps(t, r, f, Launched{Run: r.Runs, Nonce: "n2", Lease: time.Hour}).Record
	if r.Attempt != 2 {
		t.Errorf("attempt %d", r.Attempt)
	}
	f.Now = t0.Add(time.Minute) // the start took a minute
	r = steps(t, r, f, Started{r.Runs, Session{"h", "s1"}}).Record
	if !r.ProofBy.Equal(f.Now.Add(3 * time.Minute)) {
		t.Errorf("the proof is due %s", r.ProofBy)
	}
}

// serve is killed during every start. Each one may have cost a session, so the
// repetition has a limit. No harness is to blame for it.
func TestCrashingStartsHaveALimit(t *testing.T) {
	f := facts()
	starts := func(r Record) (Result, int) {
		t.Helper()
		for n := 1; ; n++ {
			r = steps(t, r, f, Launched{Run: r.Runs, Nonce: string(rune('a' + n)), Lease: time.Hour}).Record
			if res := must(t, r, f, Begin{Launch}); res.Row != "" || n > 9 {
				return res, n
			}
			r = steps(t, r, f, Begin{Launch}).Record
		}
	}
	res, n := starts(launching())
	r := res.Record
	wantState(t, r, Blocked)
	if n != 1+f.Limits.Interruptions || res.Row != "starting/launch_failed/else" {
		t.Errorf("blocked by %s after %d starts", res.Row, n)
	}
	if want := "spindle serve ended again and again while it started a session"; r.Reason != want {
		t.Errorf("reason %q", r.Reason)
	}
	if len(res.Harnesses["h"].Failures) > 0 {
		t.Errorf("the harness is blamed: %+v", res.Harnesses)
	}
	if e, ok := r.Effect(Stop); !ok || len(r.Effects) != 1 {
		t.Errorf("a session that nobody saw may live, but the effects are %+v (%v)", r.Effects, e)
	}

	// A reply and a hook proof each begin a new count.
	r = steps(t, r, f, Reply{}, Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record
	r = steps(t, r, f, Launched{Run: r.Runs, Nonce: "x", Lease: time.Hour}, Begin{Launch}).Record
	if r.Counts.Interrupted != 1 {
		t.Errorf("counts after a reply and one crash: %+v", r.Counts)
	}
	r = steps(t, r, f, Launched{Run: r.Runs, Nonce: "y", Lease: time.Hour}, Started{r.Runs, Session{"h", "s9"}}, Proof{"y", "s9"}).Record
	if r.Counts != (Counts{}) {
		t.Errorf("counts after a proof: %+v", r.Counts)
	}
}

// A run writes its attempt and never reports the session: serve was killed, or
// the start hangs. The session comes up all the same, and its claim counts.
func TestStartWithoutReport(t *testing.T) {
	f := facts()
	r := steps(t, launching(), f, Launched{Run: 1, Nonce: "n1", Lease: time.Hour}).Record
	proof := Proof{"n1", "s1"}
	wantDropped(t, r, f, proof, "not of the present session") // the run may still report it
	if w := r.Waiting(f); w.For != ForSpindle || !w.Until.Equal(t0.Add(5*time.Minute)) {
		t.Errorf("waits for %+v", w)
	}
	if w := launching().Waiting(f); w.For != ForSpindle || w.Text != "the launch is under way" || !w.Until.IsZero() {
		t.Errorf("before the attempt is written: waits for %+v", w)
	}
	if w := launched().Waiting(f); w.For != ForSession || !w.Until.Equal(launched().ProofBy) {
		t.Errorf("once the session is known: waits for %+v", w)
	}
	soon := f
	soon.Now = t0.Add(4 * time.Minute)
	if ev := r.Timeout(soon.Now, 1); ev != "" {
		t.Errorf("%s while the harness starts the session", ev)
	}
	late := f
	late.Now = t0.Add(10 * time.Minute)
	t.Run("the proof is there", func(t *testing.T) {
		r := steps(t, r, late, proof).Record
		if r.Session != (Session{"h", "s1"}) || r.Counts != (Counts{}) || len(r.Effects) > 0 || r.Timeout(late.Now, 1) != "" {
			t.Errorf("the session is not adopted: %+v", r)
		}
		wantDropped(t, r, late, Started{1, Session{"h", "s2"}}, "outdated")
		wantState(t, steps(t, r, late, Input{Event: EventSessionSeen}).Record, Building)
		wantState(t, steps(t, r, late, finish()).Record, Checking)
	})
	t.Run("the proof comes after the wait", func(t *testing.T) {
		if ev := r.Timeout(late.Now, 1); ev != EventLaunchFailed {
			t.Fatalf("a start that hangs leads to %q", ev)
		}
		first := steps(t, r, late, seen(EventLaunchFailed)).Record
		blocked := with(r, func(r *Record) { r.Counts.Launches = 1 })
		for name, r := range map[string]Record{
			"starting":        first,
			"launches again":  steps(t, first, late, Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record,
			"blocked":         steps(t, blocked, late, seen(EventLaunchFailed)).Record,
			"another harness": steps(t, first, late, LaunchAccepted{"other"}).Record,
		} {
			wantDropped(t, r, late, finish(), "waits for the hook proof")
			r = steps(t, r, late, proof).Record
			if _, launches := r.Effect(Launch); r.Session != (Session{"h", "s1"}) || launches != (name == "launches again") {
				t.Errorf("%s: the session is %+v, the effects are %+v", name, r.Session, r.Effects)
			}
			wantState(t, steps(t, r, late, finish()).Record, Checking)
		}
	})
	// No run can report the session any more, so the proof counts at once.
	t.Run("the run is over before the wait", func(t *testing.T) {
		again := with(r, func(r *Record) { r.Counts.Launches = 1 })
		for name, r := range map[string]Record{
			"asks before its report": steps(t, r, soon, seen(EventNeedsInput)).Record,
			"fails a second time":    steps(t, again, soon, Input{Event: EventLaunchFailed, Run: 1, Text: "no answer"}).Record,
		} {
			wantState(t, r, Blocked)
			r = must(t, r, soon, proof).Record
			if !r.Proven || r.Session != (Session{"h", "s1"}) {
				t.Errorf("%s: the proof does not count: %+v", name, r)
			}
			wantState(t, steps(t, r, soon, finish()).Record, Checking)
		}
	})
	// serve dies in the middle of a start and comes back after the limit.
	t.Run("no proof, and another process", func(t *testing.T) {
		r := with(r, func(r *Record) { r.Counts.Launches = 1 })
		if ev := r.Timeout(late.Now, 0); ev != "" {
			t.Errorf("the absence of serve leads to %s", ev)
		}
		if due := r.Due(late.Now); len(due) != 1 || due[0].Kind != Launch {
			t.Fatalf("the launch is not repeated: %+v", due)
		}
		r = steps(t, r, late, Begin{Launch}).Record
		r = steps(t, r, late, Launched{Run: r.Runs, Nonce: "n2", Lease: time.Hour}).Record
		if ev := r.Timeout(late.Now.Add(5*time.Minute), r.Runs); ev != EventLaunchFailed || r.Counts.Launches != 1 {
			t.Errorf("the repeated start ends with %q, %d failures", ev, r.Counts.Launches)
		}
		// Once the session is known, its proof has a limit for every process.
		r = steps(t, r, late, Started{r.Runs, Session{"h", "s2"}}).Record
		if ev := r.Timeout(late.Now.Add(3*time.Minute), 0); ev != EventLaunchFailed {
			t.Errorf("a session without a hook proof leads to %q", ev)
		}
	})
	t.Run("no proof of another session", func(t *testing.T) {
		wantDropped(t, launched(), late, Proof{"n1", "s2"}, "not of the present session")
		wantDropped(t, r, late, Proof{"n0", "s1"}, "not of the present session")
		wantDropped(t, r, late, Proof{Nonce: "n1"}, "not of the present session")
		wantDropped(t, newRecord("a"), late, Proof{Session: "s1"}, "not of the present session")
	})
}

func wantRecord(t *testing.T, got, want Record) {
	t.Helper()
	if asJSON(got) != asJSON(want) {
		t.Errorf("got\n%s\nwant\n%s", asJSON(got), asJSON(want))
	}
}

// A new attempt keeps nothing of the last one but its number.
func TestNewAttempt(t *testing.T) {
	f := facts()
	r := with(building(), func(r *Record) {
		r.State, r.Launched, r.Head = Starting, false, "c1"
		r.Effects, r.Runs = []Effect{{Kind: Launch, Run: 2}}, 2
		r.Corrections = []Message{{Text: "old", Attempt: 1, Delivered: true}, {Text: "sent", Attempt: 1}, {Text: "new"}}
		r.Notes = []Message{{Kind: Nudge}}
	})
	c := Launched{Run: 2, Nonce: "n2", Head: "c2", Lease: 2 * time.Hour}
	want := with(r.clone(), func(r *Record) {
		r.Attempt, r.Nonce, r.Head, r.Session, r.Proven = 2, "n2", "c2", Session{Harness: "h"}, false
		r.Launched, r.LaunchedAt, r.ProofBy = true, t0, t0.Add(5*time.Minute)
		r.Lease = Lease{Length: 2 * time.Hour, Renewed: t0, Ends: t0.Add(2 * time.Hour)}
		r.Corrections[1].Attempt, r.Corrections[1].Repeated = 2, true
		r.Corrections[2].Attempt, r.Notes[0].Attempt = 2, 2
	})
	got := steps(t, r, f, c).Record
	wantRecord(t, got, want)
	wantDropped(t, got, f, Launched{Run: 2, Nonce: "n3"}, "has launched attempt 2")
	wantDropped(t, r, f, Launched{Run: 2}, "not new")
	wantDropped(t, r, f, Launched{Run: 2, Nonce: "n1"}, "not new")

	wantDropped(t, got, f, Started{Run: 2}, "no id")
	wantDropped(t, r, f, Started{2, Session{"h", "s2"}}, "has not written its attempt")
	f.Now = t0.Add(time.Minute)
	wantRecord(t, steps(t, got, f, Started{2, Session{"h", "s2"}}).Record, with(got, func(r *Record) {
		r.Session, r.ProofBy, r.Effects = Session{"h", "s2"}, f.Now.Add(3*time.Minute), nil
	}))
}

// The hook proof is the first sign of life of an attempt.
func TestProof(t *testing.T) {
	late := facts()
	late.Now = t0.Add(time.Minute)
	proof := Proof{"n1", "s1"}
	r := with(launched(), func(r *Record) {
		r.Resume = Session{"h", "s0"}
		r.Corrections = []Message{{Kind: FromReply, Text: "sent", Attempt: 1}, {Kind: FromReply, Text: "queued"}}
		r.Notes = []Message{{Kind: Nudge, Attempt: 1}}
	})
	before := asJSON(r)
	want := with(r.clone(), func(r *Record) {
		r.Proven, r.Resume, r.Notes = true, Session{}, nil
		r.Corrections[0].Delivered = true
		r.Lease.Renewed, r.Lease.Ends = late.Now, late.Now.Add(time.Hour)
	})
	got := steps(t, r, late, proof).Record
	wantRecord(t, got, want)
	if asJSON(r) != before {
		t.Error("the proof changed the record of its caller")
	}
	wantDropped(t, got, late, proof, "was accepted")
}

func TestSetupBelongsToTheWorktree(t *testing.T) {
	f := facts()
	done := Setup{Group: 7, Ended: true}
	r := steps(t, launching(), f, Worktree{Run: 1, Branch: "spindle/a", Dir: "wt", New: true}, SetupReport{1, done}).Record
	if r = steps(t, r, f, Worktree{Run: 1, Branch: "spindle/a", Dir: "wt"}).Record; r.Setup != done || r.Worktree != "wt" {
		t.Errorf("an old worktree is set up again: %+v", r)
	}
	if r = steps(t, r, f, Worktree{Run: 1, Branch: "spindle/a", Dir: "wt", New: true}).Record; r.Setup != (Setup{}) {
		t.Errorf("a new worktree counts as set up: %+v", r.Setup)
	}
}

// A session without a hook proof may not exist, so the one before it is resumed.
func TestResumesTheLastProvenSession(t *testing.T) {
	f := facts()
	r := steps(t, building(), f, seen(EventIdle)).Record
	r = relaunch(t, r, f, "n2", "s2")
	r = steps(t, r, f, Input{Event: EventLaunchFailed, Attempt: r.Attempt}).Record
	if r.Resume.ID != "s1" {
		t.Errorf("resumes %+v", r.Resume)
	}
}

func TestBlockedTaskLaunchesNothing(t *testing.T) {
	r := steps(t, launching(), facts(), Input{Event: EventSetupFailed, Run: 1}).Record
	if len(r.Effects) > 0 || r.Slot {
		t.Errorf("effects %+v, slot %v", r.Effects, r.Slot)
	}
}

func TestClaims(t *testing.T) {
	f := facts()
	t.Run("waits for the hook proof", func(t *testing.T) {
		for name, r := range map[string]Record{
			"starting": launched(),
			"blocked":  with(blockedIn(Starting, EventNeedsInput), func(r *Record) { r.Proven = false }),
			"no session id yet": with(launched(), func(r *Record) {
				r.Session = Session{}
			}),
		} {
			res := wantDropped(t, r, f, finish(), "waits for the hook proof")
			if res.Record.LastClaim != "" {
				t.Errorf("%s: the claim is lost", name)
			}
		}
	})
	t.Run("of an older attempt", func(t *testing.T) {
		old := finish()
		old.Claim.Nonce = "n0"
		res := wantDropped(t, building(), f, old, "another session")
		wantDropped(t, res.Record, f, old, "dealt with")
		other := finish()
		other.Claim.Session = "s9"
		wantDropped(t, building(), f, other, "another session")
	})
	t.Run("counts until the next attempt is written", func(t *testing.T) {
		r := steps(t, building(), f, seen(EventSessionLost), Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record
		wantState(t, steps(t, r, f, finish()).Record, Checking)
		r = steps(t, r, f, Launched{Run: r.Runs, Nonce: "n2", Lease: time.Hour}).Record
		wantDropped(t, r, f, finish(), "another session")
	})
	t.Run("of a session that cannot be stopped", func(t *testing.T) {
		r := steps(t, building(), f, seen(EventLeaseExpired), Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}, Begin{Launch}).Record
		r = steps(t, r, f, Input{Event: EventWorktreeBusy, Run: r.Runs, Text: "s1"}).Record
		wantState(t, r, Blocked)
		wantState(t, steps(t, r, f, finish()).Record, Checking)
	})
	t.Run("a second commit and claim", func(t *testing.T) {
		second := finish()
		second.Claim.ID, second.Claim.Commit = "k2", "c3"
		r := steps(t, published(), f, second).Record
		withdraw, _ := r.Effect(Withdraw)
		if r.Accepted != "c3" || withdraw.Ref != "pr/1" || r.Candidate != nil {
			t.Errorf("accepted %q, withdraw %+v, candidate %+v", r.Accepted, withdraw, r.Candidate)
		}
	})
	t.Run("a block and a finish in one turn", func(t *testing.T) {
		r := steps(t, building(), f, block()).Record
		second := finish()
		second.Claim.ID = "k2"
		wantState(t, steps(t, r, f, second).Record, Checking)
	})
	t.Run("resets the counts and drops only nudges", func(t *testing.T) {
		r := building()
		r.Counts = Counts{Launches: 1, Nudges: 2, Losses: 1, Leases: 1, Publishes: 1, GateErrors: 1, Interrupted: 1}
		r.Notes = []Message{{Kind: Nudge}, {Kind: MergeTrunk}, {Kind: ClaimRefused}}
		r = steps(t, r, f, block()).Record
		if r.Counts != (Counts{}) || texts(r.Notes) != "merge trunk:" {
			t.Errorf("counts %+v, notes %s", r.Counts, texts(r.Notes))
		}
	})
}

// An empty reply builds the candidate again only when a finished one was
// blocked, and not by a claim.
func TestEmptyReply(t *testing.T) {
	for name, tc := range map[string]struct {
		r     Record
		reply Reply
		want  State
	}{
		"publishing failed":       {blockedIn(MergeReady, EventPublishFail), Reply{}, Checking},
		"checking failed":         {blockedIn(Checking, EventGateError), Reply{}, Checking},
		"with a text":             {blockedIn(MergeReady, EventPublishFail), Reply{Text: "x"}, Starting},
		"with --fresh":            {blockedIn(MergeReady, EventPublishFail), Reply{Fresh: true}, Starting},
		"a correction is owed":    {owing(blockedIn(MergeReady, EventPublishFail)), Reply{}, Starting},
		"blocked by a question":   {blockedIn(MergeReady, EventBlock), Reply{}, Starting},
		"blocked by a bad claim":  {blockedIn(MergeReady, EventRejected), Reply{}, Starting},
		"blocked while it worked": {blockedIn(Building, EventIdle), Reply{}, Starting},
	} {
		if res := must(t, tc.r, facts(), tc.reply); res.Record.State != tc.want {
			t.Errorf("%s: led to %s, want %s", name, res.Record.State, tc.want)
		}
	}
}

func TestCorrections(t *testing.T) {
	f := facts()
	reply := func(text string) Reply { return Reply{Text: text} }
	t.Run("queued until the claim", func(t *testing.T) {
		r := steps(t, building(), f, reply("use tabs"), finish()).Record
		wantState(t, r, Starting)
		if r.Accepted != "c2" || r.Resume.ID != "s1" {
			t.Errorf("accepted %q, resumes %+v", r.Accepted, r.Resume)
		}
		r = relaunch(t, r, f, "n2", "s1")
		if got := texts(r.Messages()); got != "reply:use tabs" {
			t.Errorf("sends %s", got)
		}
		r = prove(t, r, f)
		if len(r.Undelivered()) > 0 {
			t.Error("the accepted hook proof does not deliver")
		}
		again := finish() // the same commit
		again.Claim = Claim{ID: "k2", Nonce: "n2", Session: "s1", Commit: "c2"}
		wantState(t, steps(t, r, f, again).Record, Checking)
	})
	t.Run("not delivered by a session that started before it", func(t *testing.T) {
		r := steps(t, launched(), f, reply("use tabs")).Record
		if r = prove(t, r, f); len(r.Undelivered()) != 1 {
			t.Error("the correction counts as delivered")
		}
	})
	t.Run("after a launch that failed twice", func(t *testing.T) {
		r := steps(t, building(), f, Reply{Text: "use tabs", Now: true}).Record
		r = relaunch(t, r, f, "n2", "s1")
		r = steps(t, r, f, Input{Event: EventLaunchFailed, Attempt: r.Attempt}).Record
		r = relaunch(t, r, f, "n3", "s1")
		if ms := r.Messages(); texts(ms) != "reply:use tabs" || !ms[0].Repeated {
			t.Errorf("sends %+v", ms)
		}
		r = steps(t, r, f, Input{Event: EventLaunchFailed, Attempt: r.Attempt}).Record
		wantState(t, r, Blocked)
		r = steps(t, r, f, Reply{}).Record
		wantState(t, r, Starting)
		if r = relaunch(t, r, f, "n4", "s1"); texts(r.Messages()) != "reply:use tabs" {
			t.Errorf("sends %s", texts(r.Messages()))
		}
	})
	t.Run("a fresh session gets all of them", func(t *testing.T) {
		r := steps(t, building(), f, Reply{Text: "use tabs", Now: true}).Record
		r = prove(t, relaunch(t, r, f, "n2", "s1"), f)
		r = steps(t, r, f, Reply{Text: "start over", Now: true, Fresh: true}).Record
		r = relaunch(t, r, f, "n3", "s2")
		if got := texts(r.Messages()); r.Resume.ID != "" || got != "reply:use tabs,reply:start over" {
			t.Errorf("resumes %q, sends %s", r.Resume.ID, got)
		}
	})
	t.Run("--fresh survives a claim that comes before the launch", func(t *testing.T) {
		r := steps(t, building(), f, seen(EventIdle), Reply{Text: "x", Fresh: true}, finish()).Record
		if wantState(t, r, Starting); r.Resume.ID != "" {
			t.Errorf("resumes %+v", r.Resume)
		}
	})
	t.Run("a late proof after the next session was asked for", func(t *testing.T) {
		r := steps(t, building(), f, Reply{Text: "use tabs", Now: true}).Record
		r = relaunch(t, r, f, "n2", "s2")
		r = steps(t, r, f, Input{Event: EventLaunchFailed, Attempt: r.Attempt}, Proof{"n2", "s2"}).Record
		if len(r.Undelivered()) > 0 || r.Resume.ID != "s2" {
			t.Errorf("owes %d, resumes %+v", len(r.Undelivered()), r.Resume)
		}
		wantDropped(t, r, f, Input{Event: EventSessionSeen}, "no accepted hook proof")
	})
	t.Run("a proof while blocked", func(t *testing.T) {
		r := steps(t, building(), f, Reply{Text: "use tabs", Now: true}).Record
		r = relaunch(t, r, f, "n2", "s1")
		r = steps(t, r, f, Input{Event: EventNeedsInput, Attempt: r.Attempt, Text: "allow?"}, Proof{"n2", "s1"}).Record
		if wantState(t, r, Blocked); len(r.Undelivered()) > 0 {
			t.Error("the proof is not noted")
		}
		r = steps(t, r, f, Input{Event: EventInputGiven, Attempt: r.Attempt}, Input{Event: EventSessionSeen}).Record
		wantState(t, r, Building)
	})
	t.Run("task add --now", func(t *testing.T) {
		change := Input{Event: EventSpecChanged, Blobs: newBlobs, Text: "spec.md"}
		r := steps(t, building(), f, Wish{newBlobs}, change).Record
		if wantState(t, r, Starting); r.Wish != (Blobs{}) || r.Told != newBlobs {
			t.Errorf("wish %+v, told %+v", r.Wish, r.Told)
		}
		wantDropped(t, r, f, change, "knows these files")
		wantDropped(t, newRecord("a"), f, Wish{newBlobs}, "no session")
		r = steps(t, building(), f, Wish{Blobs{Task: "other"}}, change).Record
		wantState(t, r, Building)
	})
	t.Run("too late for the landed work", func(t *testing.T) {
		r := steps(t, building(), f, reply("use tabs"), closing(task.Done), Begin{Cleanup}).Record
		res := must(t, r, f, CleanedUp{Run: r.Runs})
		if w := res.Record.Waiting(f); res.Remove || w.For != ForPerson || !strings.Contains(w.Text, "use tabs") {
			t.Errorf("removed %v, waits for %+v", res.Remove, w)
		}
		if !must(t, res.Record, f, Cancel{}).Remove {
			t.Error("cancel does not drop the correction")
		}
		again := must(t, res.Record, f, Reopened{})
		if again.Remove || again.Record.State != Planned || texts(again.Record.Undelivered()) != "reply:use tabs" {
			t.Errorf("reopened as %+v", again.Record)
		}
	})
	t.Run("dropped with a cancelled task", func(t *testing.T) {
		r := steps(t, building(), f, reply("use tabs"), closing(task.Cancelled), Begin{Cleanup}).Record
		if !must(t, r, f, CleanedUp{Run: r.Runs}).Remove {
			t.Error("the record stays")
		}
		// The cancelling is reverted before the cleanup ends.
		again := must(t, r, f, Reopened{})
		if again.Remove || again.Record.State != Planned || texts(again.Record.Undelivered()) != "reply:use tabs" {
			t.Errorf("reopened as %+v, removed %v", again.Record, again.Remove)
		}
		// The next attempt is the first one that the new record sends it with.
		r = with(r, func(r *Record) { r.Corrections = []Message{{Kind: FromReply, Text: "sent", At: t0, Attempt: 1}} })
		want := with(newRecord("a"), func(r *Record) { r.Corrections = []Message{{Kind: FromReply, Text: "sent", At: t0}} })
		wantRecord(t, steps(t, r, f, Reopened{}).Record, want)
		if !must(t, recordInEachState()[Cancelled], f, Reopened{}).Remove {
			t.Error("an empty record stays")
		}
	})
}

func TestMessages(t *testing.T) {
	r := with(launched(), func(r *Record) {
		r.Attempt = 2
		r.Corrections = []Message{{Text: "delivered", Attempt: 1, Delivered: true}, {Text: "by this one", Attempt: 2, Delivered: true},
			{Text: "sent", Attempt: 2}, {Text: "queued since"}}
		r.Notes = []Message{{Text: "note", Attempt: 2}}
	})
	if got := texts(r.Messages()); got != ":delivered,:by this one,:sent,:note" {
		t.Errorf("a fresh session gets %s", got)
	}
	r.Resume = Session{"h", "s0"}
	if got := texts(r.Messages()); got != ":sent,:note" {
		t.Errorf("a resumed session gets %s", got)
	}
}

func TestGoOn(t *testing.T) {
	r := steps(t, blockedIn(Building, EventNeedsInput), facts(), Reply{}).Record
	r = relaunch(t, r, facts(), "n2", "s1")
	if got := texts(r.Messages()); got != "go on:go on" {
		t.Errorf("sends %s", got)
	}
	// Without a session to resume, the new one gets the whole task.
	r = steps(t, newRecord("a"), facts(), Input{Event: EventBranchFound, Branch: "spindle/a"}, Reply{}).Record
	r = relaunch(t, r, facts(), "n1", "s1")
	if got := texts(r.Messages()); got != "" {
		t.Errorf("sends %s", got)
	}
}

// Another harness cannot resume the session.
func TestOtherHarnessStartsAfresh(t *testing.T) {
	r := steps(t, building(), facts(), seen(EventIdle), Input{Event: EventLaunch, MaxTasks: 1, Harness: "other"}).Record
	if r.Resume.ID != "" || r.Harness != "other" {
		t.Errorf("resumes %+v on %s", r.Resume, r.Harness)
	}
}

func TestLease(t *testing.T) {
	f := facts()
	r := with(building(), func(r *Record) { r.Lease.renew(t0.Add(-time.Hour)) })
	if r.Timeout(t0.Add(-time.Second), 0) != "" || r.Timeout(t0, 0) != EventLeaseExpired {
		t.Error("the lease ends at a wrong time")
	}
	for name, c := range map[string]Change{"commit": Progress{Head: "c9"}, "changed file": Progress{}} {
		renewed := steps(t, r, f, c).Record
		if !renewed.Lease.Ends.Equal(t0.Add(time.Hour)) {
			t.Errorf("a %s does not renew the lease", name)
		}
		wantDropped(t, renewed, f, seen(EventLeaseExpired), "renewed")
	}
	// An answer after the end of the lease does not stop the session.
	r = steps(t, r, f, seen(EventNeedsInput), seen(EventInputGiven)).Record
	if wantState(t, r, Building); r.Timeout(t0, 0) != "" || !r.Slot || len(r.Effects) > 0 {
		t.Errorf("timeout %q, slot %v, effects %+v", r.Timeout(t0, 0), r.Slot, r.Effects)
	}
	r = launched()
	if r.Timeout(r.ProofBy, 0) != EventLaunchFailed || r.Timeout(r.ProofBy.Add(-1), 0) != "" {
		t.Error("the wait for the hook proof ends at a wrong time")
	}
	r = steps(t, with(blockedIn(Starting, EventNeedsInput), func(r *Record) { r.Proven = false }), f, seen(EventInputGiven)).Record
	if !r.ProofBy.Equal(t0.Add(3 * time.Minute)) {
		t.Errorf("the proof is due %s", r.ProofBy)
	}
	wantDropped(t, steps(t, building(), f, seen(EventIdle)).Record, f, seen(EventLaunchFailed), "accepted")
	wantDropped(t, with(blockedIn(Building, EventIdle), func(r *Record) { r.Effects = []Effect{{Kind: Stop}} }), f, seen(EventInputGiven), "being stopped")
}

// Eight tries without an answer block the task. They last over two hours.
func TestPublishTries(t *testing.T) {
	f := facts()
	r := with(publishing(), func(r *Record) { r.Effects[0].Run = 0 })
	var waits time.Duration
	for try := 1; ; try++ {
		if due := r.Due(f.Now); len(due) != 1 {
			t.Fatalf("try %d: due %+v", try, due)
		}
		r = steps(t, r, f, Begin{Publish}).Record
		r = steps(t, r, f, Input{Event: EventPublishFail, Run: r.Runs, NoAnswer: true, Text: "no route"}).Record
		if r.State == Blocked {
			if try != 8 || waits != 127*time.Minute {
				t.Errorf("blocked after %d tries in %s", try, waits)
			}
			break
		}
		if len(r.Due(f.Now)) > 0 {
			t.Fatalf("try %d is followed at once", try)
		}
		next := r.Effects[0].NotBefore
		waits += next.Sub(f.Now)
		f.Now = next
	}
	if r = must(t, r, f, Reply{}).Record; r.State != Checking || r.Counts.Publishes != 0 {
		t.Errorf("after a reply: %s, %+v", r.State, r.Counts)
	}
}

// The next candidate waits for the withdrawal, and its failure names the pull
// request.
func TestWithdrawal(t *testing.T) {
	f := facts()
	second := finish()
	second.Claim.ID = "k2"
	r := steps(t, published(), f, second, Begin{CheckGates}).Record
	chk, _ := r.Effect(CheckGates)
	r = steps(t, r, f, Input{Event: EventGatesPassed, Run: chk.Run}).Record
	wantDropped(t, r, f, Begin{Publish}, "not withdrawn")
	r = steps(t, r, f, Begin{Withdraw}).Record
	wantDropped(t, r, f, TryAgain{Withdraw, r.Runs, "x"}, "next candidate waits")
	failed := steps(t, r, f, Input{Event: EventPublishFail, Run: r.Runs, Text: "forbidden"}).Record
	if wantState(t, failed, Blocked); !strings.Contains(failed.Reason, "close pr/1 by hand") {
		t.Errorf("reason %q", failed.Reason)
	}
	unnamed := with(r, func(r *Record) { r.Effects = []Effect{{Kind: Withdraw, Run: 9}, {Kind: Publish}} })
	unnamed = steps(t, unnamed, f, Input{Event: EventPublishFail, Run: 9, Text: "forbidden"}).Record
	if want := "the candidate could not be published or taken back: forbidden"; unnamed.Reason != want {
		t.Errorf("reason %q", unnamed.Reason)
	}
	// It goes on every minute while the task is blocked.
	if len(failed.Due(t0)) != 1 || len(failed.Due(t0.Add(time.Minute))) != 2 { // the stop is due at once
		t.Errorf("effects %+v", failed.Effects)
	}
	failed.Effects = failed.Effects[1:]
	f.Now = t0.Add(time.Minute)
	failed = steps(t, failed, f, Begin{Withdraw}).Record
	failed = steps(t, failed, f, TryAgain{Withdraw, failed.Runs, "x"}).Record
	wantDropped(t, failed, f, TryAgain{Withdraw, failed.Runs, "x"}, "outdated")
	if e, _ := failed.Effect(Withdraw); !e.NotBefore.Equal(f.Now.Add(time.Minute)) {
		t.Errorf("tries again at %s", e.NotBefore)
	}
	r = steps(t, r, f, Finished{Withdraw, r.Runs}, Begin{Publish}).Record
	if _, ok := r.Effect(Withdraw); ok {
		t.Error("the withdrawal is still asked for")
	}
	// Nothing is withdrawn before it can have been published.
	early := steps(t, published(), f, second, Begin{CheckGates}).Record
	chk2, _ := early.Effect(CheckGates)
	early = steps(t, early, f, Input{Event: EventGatesPassed, Run: chk2.Run}).Record
	early.Effects = []Effect{{Kind: Publish, Run: 9}}
	if early = steps(t, early, f, Reply{Text: "x"}).Record; early.effect(Withdraw) >= 0 {
		t.Error("a candidate without a commit is withdrawn")
	}
}

// The waits between the tries of a withdrawal grow only while a next candidate
// waits for it, and begin again when that is another one.
func TestWithdrawalIsSoonTriedAgain(t *testing.T) {
	f := facts()
	claimed := func(id string, in Input) Input {
		in.Claim.ID = id
		return in
	}
	r := steps(t, published(), f, claimed("k2", finish()), Begin{CheckGates}).Record
	chk, _ := r.Effect(CheckGates)
	r = steps(t, r, f, Input{Event: EventGatesPassed, Run: chk.Run}).Record
	for range 7 {
		r = steps(t, r, f, Begin{Withdraw}).Record
		r = steps(t, r, f, Input{Event: EventPublishFail, Run: r.Runs, NoAnswer: true}).Record
		e, _ := r.Effect(Withdraw)
		f.Now = e.NotBefore
	}
	f.Now = f.Now.Add(-63 * time.Minute) // a minute after the last try
	for name, c := range map[string]Change{
		"reply":        Reply{Text: "x"},
		"block claim":  claimed("k3", block()),
		"finish claim": claimed("k3", finish()),
		"spec change":  Input{Event: EventSpecChanged, Blobs: newBlobs},
	} {
		e, ok := steps(t, r, f, c).Record.Effect(Withdraw)
		if !ok || e.Ref != "pr/1" || !e.NotBefore.Equal(f.Now.Add(time.Minute)) {
			t.Errorf("after a %s: %+v, %s after it", name, e, e.NotBefore.Sub(f.Now))
		}
	}
	// A wait that ends before that stays.
	f.Now = f.Now.Add(63*time.Minute - time.Second)
	if e, _ := steps(t, r, f, Reply{Text: "x"}).Record.Effect(Withdraw); !e.NotBefore.Equal(f.Now.Add(time.Second)) {
		t.Errorf("the reply delays the next try to %s", e.NotBefore)
	}
}

func TestCleanupThatKeepsSomething(t *testing.T) {
	f := facts()
	r := steps(t, building(), f, closing(task.Cancelled), Begin{Cleanup}).Record
	r = steps(t, r, f, CleanedUp{Run: r.Runs, Kept: "the worktree is not clean"}).Record
	if w := r.Waiting(f); w.For != ForPerson || !strings.Contains(w.Text, "not clean") {
		t.Errorf("waits for %+v", w)
	}
	r = must(t, r, f, Cancel{}).Record
	if _, ok := r.Effect(Cleanup); !ok || r.Kept != "" {
		t.Errorf("cancel does not clean up again: %+v", r)
	}
}

// The server is away when the cleanup withdraws the candidate. No person needs
// to do anything.
func TestCleanupWithoutTheServer(t *testing.T) {
	f := facts()
	r := steps(t, published(), f, closing(task.Cancelled), Begin{Cleanup}).Record
	r = steps(t, r, f, TryAgain{Cleanup, r.Runs, "no answer"}).Record
	next := t0.Add(time.Minute)
	if w := r.Waiting(f); w.For != ForSpindle || !w.Until.Equal(next) || !strings.HasSuffix(w.Text, "the last try failed: no answer") {
		t.Errorf("waits for %+v", w)
	}
	if len(r.Due(t0)) != 0 {
		t.Error("the cleanup runs again at once")
	}
	if due := r.Due(next); len(due) != 1 || due[0].Kind != Cleanup || due[0].Ref != "pr/1" {
		t.Errorf("a minute later: %+v", due)
	}
	wantDropped(t, r, f, TryAgain{Cleanup, 1, "no answer"}, "outdated")
	wantDropped(t, launching(), f, TryAgain{Launch, 1, "x"}, "fails with an event")
	wantDropped(t, publishing(), f, TryAgain{Publish, 2, "x"}, "fails with an event")
	wantDropped(t, r, f, Finished{Cleanup, r.Runs}, "a report of its own")
	wantDropped(t, publishing(), f, Finished{Publish, 2}, "a report of its own")
}

func TestBranchFound(t *testing.T) {
	f := facts()
	found := Input{Event: EventBranchFound, Branch: "spindle/a", Worktree: "/w/a", Harness: "h", Blobs: oldBlobs}
	same := Input{Event: EventSpecChanged, Blobs: oldBlobs, Text: "task files changed"}
	r := steps(t, newRecord("a"), f, found).Record
	if w := r.Waiting(f); w.For != ForPerson || !strings.HasPrefix(w.Text, "found the branch spindle/a and the worktree /w/a, but no record") {
		t.Errorf("waits for %+v", w)
	}
	wantDropped(t, r, f, same, "knows these files")
	if r = steps(t, r, f, Input{Event: EventSpecChanged, Blobs: newBlobs}).Record; len(r.Corrections) != 1 {
		t.Errorf("a change of the files is lost: %+v", r.Corrections)
	}
	r = steps(t, newRecord("a"), f, Input{Event: EventBranchFound, Text: "its record cannot be read"}).Record
	if want := "found a branch or worktree of this task, but no record of the work there; a reply starts a new session in it: its record cannot be read"; r.Reason != want {
		t.Errorf("reason %q", r.Reason)
	}
	// Whoever starts a record over does not read trunk. The next pass does, and
	// nothing has changed then.
	r = steps(t, r, f, Reply{Text: "go on", Fresh: true}).Record
	if r = wantDropped(t, r, f, same, "the first one reads these").Record; r.Told != oldBlobs || len(r.Corrections) != 1 {
		t.Errorf("told %+v, corrections %+v", r.Told, r.Corrections)
	}
	if r = steps(t, r, f, Input{Event: EventSpecChanged, Blobs: newBlobs}).Record; len(r.Corrections) != 2 {
		t.Errorf("a change of the files is lost: %+v", r.Corrections)
	}
}

func TestReplyIsNoInput(t *testing.T) {
	if _, err := Apply(building(), facts(), Input{Event: EventReply}); err == nil {
		t.Error("a reply passes without its command check")
	}
	if _, err := Apply(building(), facts(), Input{Event: "nonsense"}); err == nil {
		t.Error("an unknown event passes")
	}
	if _, err := Apply(building(), facts(), Cancel{}); err == nil {
		t.Error("cancel closes an open task without trunk")
	}
}

func TestPR5ReviewHarnessRefusalAndRetryAfter(t *testing.T) {
	// I1 + I2: Reviewing uses ReviewHarness without clobbering builder Harness,
	// handles Begin on stopped harness, LaunchRefused, and LaunchAccepted.
	r := reviewing()
	r.Harness = "builder-h"
	r.ReviewHarness = ""
	r.Effects = nil
	r.Slot = false
	f := facts()

	// LaunchAccepted in Reviewing switches ReviewHarness without touching builder Harness.
	res := must(t, r, f, LaunchAccepted{Harness: "reviewer-h"})
	if res.Record.ReviewHarness != "reviewer-h" || res.Record.Harness != "builder-h" {
		t.Fatalf("LaunchAccepted in Reviewing: harness=%q reviewHarness=%q", res.Record.Harness, res.Record.ReviewHarness)
	}
	// LaunchRefused in Reviewing records refusal and drops Review + Slot.
	r2 := must(t, res.Record, f, Input{Event: EventLaunch, Harness: "reviewer-h", MaxTasks: 2}).Record
	if !r2.Slot || r2.effect(Review) < 0 {
		t.Fatalf("expected Review effect and Slot, got %+v", r2)
	}
	r2 = must(t, r2, f, Begin{Review}).Record
	run := r2.Runs
	rRef := must(t, r2, f, LaunchRefused{Run: run, Reason: "config error"}).Record
	if rRef.Slot || rRef.effect(Review) >= 0 || rRef.Refusal.Reason != "config error" {
		t.Fatalf("LaunchRefused in Reviewing: slot=%v effects=%+v refusal=%+v", rRef.Slot, rRef.Effects, rRef.Refusal)
	}
	// Begin{Review} on a stopped reviewer harness drops Review and releases Slot.
	r3 := must(t, res.Record, f, Input{Event: EventLaunch, Harness: "reviewer-h", MaxTasks: 2}).Record
	fStopped := f
	fStopped.Harnesses = Harnesses{"reviewer-h": {StoppedAt: t0, Failures: []Failure{{Task: "other"}}}}
	resDrop := wantDropped(t, r3, fStopped, Begin{Review}, "is stopped")
	if resDrop.Record.Slot || resDrop.Record.effect(Review) >= 0 {
		t.Fatalf("Begin{Review} on stopped harness did not release slot/effect: %+v", resDrop.Record)
	}

	// I3: RetryAfter is cleared on Reply, acceptClaim, and withdraw.
	m := with(published(), func(r *Record) { r.RetryAfter = t0.Add(time.Hour) })
	if got := must(t, m, f, Reply{Text: "fix"}).Record; !got.RetryAfter.IsZero() {
		t.Errorf("Reply did not clear RetryAfter: %v", got.RetryAfter)
	}
	if got := must(t, m, f, Input{Event: EventConflict, Commit: "m1", Text: "merge"}).Record; !got.RetryAfter.IsZero() {
		t.Errorf("withdraw did not clear RetryAfter: %v", got.RetryAfter)
	}

	// M1: candidateRef() returns "the candidate" when Ref is empty.
	noRef := with(published(), func(r *Record) { r.Candidate.Ref = "" })
	if w := noRef.Waiting(f); w.Text != "approve the candidate" {
		t.Errorf("Waiting text without Ref = %q, want %q", w.Text, "approve the candidate")
	}

	// M2: Checking -> Reviewing drops Publish too (and caps Withdraw backoff).
	chkPub := with(checking(), func(r *Record) {
		r.Effects = append(r.Effects, Effect{Kind: Publish}, Effect{Kind: Withdraw, NotBefore: t0.Add(time.Hour)})
	})
	chkRun, _ := chkPub.Effect(CheckGates)
	gotRev := must(t, chkPub, f, Input{Event: EventGatesPassed, Run: chkRun.Run, ReviewNeeded: true}).Record
	if gotRev.effect(Publish) >= 0 {
		t.Errorf("Publish effect leaked into Reviewing: %+v", gotRev.Effects)
	}
	if e, ok := gotRev.Effect(Withdraw); !ok || !e.NotBefore.Equal(t0.Add(f.Limits.Retry)) {
		t.Errorf("Withdraw NotBefore not capped: %+v", e)
	}

	// M4: Built preserves existing ReviewKey for the same commit when omitted.
	pub := with(publishing(), func(r *Record) { r.Candidate = &Candidate{Commit: "c1", Base: "b1", ReviewKey: "rk-keep"} })
	pubRun, _ := pub.Effect(Publish)
	gotBuilt := must(t, pub, f, Built{Run: pubRun.Run, Commit: "c1", Base: "b1"}).Record
	if gotBuilt.Candidate.ReviewKey != "rk-keep" {
		t.Errorf("Built erased ReviewKey: %+v", gotBuilt.Candidate)
	}

	// Shard B I7 + R-M1: Approve refuses empty or mismatched ReviewKey with non-empty Valid commands.
	var ref *Refusal
	if _, err := Apply(published(), f, Approve{ReviewKey: "", By: "user"}); !errors.As(err, &ref) || len(ref.Valid) == 0 {
		t.Errorf("Approve with empty ReviewKey = %v (valid=%v), want *Refusal with Valid commands", err, ref)
	}
	ref = nil
	pubWithKey := with(published(), func(r *Record) { r.Candidate.ReviewKey = "rk-new" })
	if _, err := Apply(pubWithKey, f, Approve{ReviewKey: "rk-old", By: "user"}); !errors.As(err, &ref) || len(ref.Valid) == 0 {
		t.Errorf("Approve with stale ReviewKey = %v (valid=%v), want *Refusal with Valid commands", err, ref)
	}
}

func TestPR9ReviewRegressionFixes(t *testing.T) {
	f := facts()

	// Shard A I3: Reply{Fresh: true} queued while a part is landing preserves
	// FreshNext and starts a fresh session (empty Resume) after part_on_main.
	r := with(merging(), func(r *Record) { r.LandingPart = "p1" })
	r = must(t, r, f, Reply{Text: "redo fresh", Fresh: true}).Record
	if !r.FreshNext || r.State != Merging {
		t.Fatalf("after Reply{Fresh:true} in Merging: state=%s freshNext=%v", r.State, r.FreshNext)
	}
	landRun, _ := r.Effect(Land)
	res := must(t, r, f, Input{Event: EventPartOnMain, Run: landRun.Run, Condition: "p1", Commit: "c2", Text: "merge failed note"})
	if res.Record.State != Starting {
		t.Fatalf("state after part_on_main/correction = %s, want Starting", res.Record.State)
	}
	if res.Record.Resume != (Session{}) || res.Record.FreshNext {
		t.Errorf("FreshNext did not force fresh session: resume=%+v freshNext=%v", res.Record.Resume, res.Record.FreshNext)
	}
	// Shard A C2: published PR Ref must be withdrawn on part_on_main.
	if e, ok := res.Record.Effect(Withdraw); !ok || e.Ref != "pr/1" {
		t.Errorf("part_on_main orphaned PR: effects=%+v", res.Record.Effects)
	}
	// Shard B M6: non-empty Text on EventPartOnMain records a MergeTrunk note.
	if !slices.ContainsFunc(res.Record.Notes, func(m Message) bool { return m.Kind == MergeTrunk && m.Text == "merge failed note" }) {
		t.Errorf("part_on_main did not record MergeTrunk note: %+v", res.Record.Notes)
	}

	// Shard A I2: whole-task Complete{Part: ""} recheck clears stale LandingPart.
	stalePart := with(published(), func(r *Record) {
		r.Lane = true
		r.LandingPart = "p1"
	})
	rechecked := must(t, stalePart, f, Complete{Allowed: true, ProofCurrent: false, Part: ""}).Record
	if rechecked.State != Checking || rechecked.LandingPart != "" {
		t.Errorf("whole-task recheck kept stale LandingPart: state=%s landingPart=%q", rechecked.State, rechecked.LandingPart)
	}

	// Shard B C4: reopening the actively landing part in Checking falls through
	// to else -> Starting and clears LandingPart; reopening a sibling part stays in Checking.
	chkPart := with(checking(), func(r *Record) { r.LandingPart = "p1" })
	samePart := must(t, chkPart, f, Reply{Text: "reopen p1", WithdrawCondition: "p1"}).Record
	if samePart.State != Starting || samePart.LandingPart != "" {
		t.Errorf("reopening actively landing part in Checking: state=%s landingPart=%q, want Starting and empty", samePart.State, samePart.LandingPart)
	}
	otherPart := must(t, chkPart, f, Reply{Text: "reopen p2", WithdrawCondition: "p2"}).Record
	if otherPart.State != Checking || otherPart.LandingPart != "p1" {
		t.Errorf("reopening sibling part in Checking: state=%s landingPart=%q, want Checking and p1", otherPart.State, otherPart.LandingPart)
	}

	// Shard B I3: EventConflict in MergeReady when Candidate == nil and Commit == Accepted is accepted.
	noCand := with(published(), func(r *Record) {
		r.Candidate = nil
		r.Accepted = "c-accepted"
	})
	conflicted := must(t, noCand, f, Input{Event: EventConflict, Commit: "c-accepted", Text: "merge conflict"}).Record
	if conflicted.State != Starting {
		t.Errorf("conflict on Accepted with Candidate==nil led to %s, want Starting", conflicted.State)
	}
}
