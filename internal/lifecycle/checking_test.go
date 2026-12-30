package lifecycle

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/rounds"
)

func TestCheckingRepeatedFailuresAndRedesign(t *testing.T) {
	f := facts()
	r := checking()
	failG1 := gateRound("lint", "")

	// 1st failure: Retry (resumes session with gate report).
	res := steps(t, r, f, Input{Event: EventGatesFailed, Run: 2, Round: failG1, Text: "lint failed"})
	wantState(t, res.Record, Starting)
	if res.Record.Resume == (Session{}) {
		t.Error("1st failure should resume session, not force fresh session")
	}
	if len(res.Record.Rounds) != 1 || texts(res.Record.Notes) != "gate report:lint failed" {
		t.Errorf("after 1st fail: rounds=%d notes=%s", len(res.Record.Rounds), texts(res.Record.Notes))
	}

	// 2nd failure of same rule: Redesign (fresh session: Resume cleared!).
	r2 := checking()
	r2.Rounds = res.Record.Rounds
	res2 := steps(t, r2, f, Input{Event: EventGatesFailed, Run: 2, Round: failG1, Text: "lint failed again"})
	wantState(t, res2.Record, Starting)
	if res2.Record.Resume != (Session{}) {
		t.Errorf("2nd failure (redesign) should clear Resume, got %+v", res2.Record.Resume)
	}

	// 3rd failure of same rule: Blocked with Decision.Text!
	r3 := checking()
	r3.Rounds = res2.Record.Rounds
	res3 := steps(t, r3, f, Input{Event: EventGatesFailed, Run: 2, Round: failG1})
	wantState(t, res3.Record, Blocked)
	if !strings.Contains(res3.Record.Reason, "The same rule failed again after a redesign") ||
		!strings.Contains(res3.Record.Reason, "gate lint: failed in rounds 1, 2 and 3") {
		t.Errorf("3rd failure reason = %q", res3.Record.Reason)
	}
}

func TestCheckingEightRoundCap(t *testing.T) {
	f := facts()
	r := checking()
	for i := 1; i <= 7; i++ {
		r.Rounds = append(r.Rounds, gateRound("g"+string(rune('0'+i)), ""))
	}
	res := steps(t, r, f, Input{Event: EventGatesFailed, Run: 2, Round: gateRound("g8", "")})
	wantState(t, res.Record, Blocked)
	if !strings.Contains(res.Record.Reason, "The work failed in 8 rounds") {
		t.Errorf("8th round reason = %q", res.Record.Reason)
	}
}

func TestCheckingSwingAndAutoUnblock(t *testing.T) {
	f := facts()
	r := checking()
	// Round 1: A fails. Round 2: A passes, B fails. Round 3: A fails, B passes -> Swing!
	r.Rounds = []rounds.Round{
		gateRound("rule-a", ""),
		gateRound("rule-b", "rule-a"),
	}
	res := steps(t, r, f, Input{Event: EventGatesFailed, Run: 2, Round: gateRound("rule-a", "rule-b")})
	wantState(t, res.Record, Blocked)
	if !strings.Contains(res.Record.Reason, "seem to contradict each other") ||
		!strings.Contains(res.Record.Reason, "gate rule-a") ||
		!strings.Contains(res.Record.Reason, "gate rule-b") {
		t.Errorf("swing reason = %q", res.Record.Reason)
	}

	// Unrelated trunk move does NOT unblock a swing.
	wantDropped(t, res.Record, f, Input{Event: EventMainMoved, ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "other"}}}, "waits for a person")

	// Trunk move changing one of the clashing gates unblocks into Checking and clears rounds!
	unblocked := steps(t, res.Record, f, Input{
		Event:        EventMainMoved,
		ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "rule-b"}},
	}).Record
	wantState(t, unblocked, Checking)
	if len(unblocked.Rounds) != 0 {
		t.Errorf("rounds not cleared after swing resolved: %+v", unblocked.Rounds)
	}

	// If an undelivered correction exists when clashing rule changes, goes to Starting to deliver it.
	withCorr := owing(res.Record)
	started := steps(t, withCorr, f, Input{
		Event:        EventMainMoved,
		ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "rule-a"}},
	}).Record
	wantState(t, started, Starting)
	if len(started.Rounds) != 0 {
		t.Errorf("rounds not cleared: %+v", started.Rounds)
	}

	// A spec change modifying a clashing task check also clears the swing and starts builder!
	checkSwing := checking()
	checkA := rounds.Rule{Kind: rounds.Check, Name: "must pass A"}
	gateB := rounds.Rule{Kind: rounds.Gate, Name: "rule-b"}
	checkSwing.Rounds = []rounds.Round{
		{{Rule: checkA, Verdict: rounds.Failed}},
		{{Rule: checkA, Verdict: rounds.Passed}, {Rule: gateB, Verdict: rounds.Failed}},
	}
	blocked := steps(t, checkSwing, f, Input{
		Event: EventGatesFailed,
		Run:   2,
		Round: rounds.Round{{Rule: checkA, Verdict: rounds.Failed}, {Rule: gateB, Verdict: rounds.Passed}},
	}).Record
	wantState(t, blocked, Blocked)
	resumed := steps(t, blocked, f, Input{
		Event:        EventSpecChanged,
		Blobs:        newBlobs,
		Text:         "check changed",
		ChangedRules: []rounds.Rule{checkA},
	}).Record
	wantState(t, resumed, Starting)
	if len(resumed.Rounds) != 0 {
		t.Errorf("rounds not cleared by spec change: %+v", resumed.Rounds)
	}
}

func TestCheckingMainBrokenAndGateError(t *testing.T) {
	f := facts()
	r := checking()
	r.Rounds = []rounds.Round{gateRound("old", "")}

	// main_broken blocks waiting on trunk (ForTrunk), and main_moved unblocks into Checking WITHOUT clearing rounds!
	broken := steps(t, r, f, Input{Event: EventMainBroken, Run: 2, Text: "lint fails on main"}).Record
	wantState(t, broken, Blocked)
	if w := broken.Waiting(f); w.For != ForTrunk {
		t.Errorf("waiting for %v, want ForTrunk", w.For)
	}
	recheck := steps(t, broken, f, Input{Event: EventMainMoved}).Record
	wantState(t, recheck, Checking)
	if len(recheck.Rounds) != 1 {
		t.Errorf("main_broken unblock should keep earlier rounds, got %+v", recheck.Rounds)
	}

	// gate_error: first retries in Checking, second blocks.
	r = checking()
	r1 := steps(t, r, f, Input{Event: EventGateError, Run: 2, Text: "timeout"}).Record
	wantState(t, r1, Checking)
	if r1.Counts.GateErrors != 1 {
		t.Errorf("GateErrors = %d, want 1", r1.Counts.GateErrors)
	}
	r1 = steps(t, r1, f, Begin{CheckGates}).Record
	chk, _ := r1.Effect(CheckGates)
	r2 := steps(t, r1, f, Input{Event: EventGateError, Run: chk.Run, Text: "timeout again"}).Record
	wantState(t, r2, Blocked)
}
