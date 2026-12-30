package lifecycle

import (
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
)

// t0 is long after every time in the records below.
var t0 = time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC)

var (
	oldBlobs = Blobs{Task: "t1", Spec: "s1"}
	newBlobs = Blobs{Task: "t1", Spec: "s2"}
)

func facts() Facts {
	return Facts{Now: t0, Limits: DefaultLimits(), Harnesses: Harnesses{}}
}

func must(t *testing.T, r Record, f Facts, c Change) Result {
	t.Helper()
	res, err := Apply(r, f, c)
	if err != nil {
		t.Fatalf("Apply(%s, %#v): %v", r.State, c, err)
	}
	return res
}

// steps applies changes in order. Each one must count.
func steps(t *testing.T, r Record, f Facts, cs ...Change) Result {
	t.Helper()
	res := Result{Record: r, Harnesses: f.Harnesses}
	for _, c := range cs {
		res = must(t, res.Record, f, c)
		if res.Dropped != "" {
			t.Fatalf("%#v was dropped: %s", c, res.Dropped)
		}
		f.Harnesses = res.Harnesses
	}
	return res
}

// The records below are what the changes of a normal life lead to.

func dispatched() Record {
	r := newRecord("a")
	r.State, r.Slot, r.Harness, r.Told = Starting, true, "h", oldBlobs
	return r
}

func launching() Record {
	r := dispatched()
	r.Effects, r.Runs = []Effect{{Kind: Launch, Run: 1}}, 1
	return r
}

func launched() Record {
	r := dispatched()
	r.Runs, r.Attempt, r.Nonce, r.Launched, r.LaunchedAt = 1, 1, "n1", true, t0.Add(-2*time.Hour)
	r.Session = Session{Harness: "h", ID: "s1"}
	r.ProofBy = r.LaunchedAt.Add(3 * time.Minute)
	r.Lease = Lease{Length: time.Hour, Renewed: r.LaunchedAt, Ends: r.LaunchedAt.Add(time.Hour)}
	return r
}

func building() Record {
	r := launched()
	r.State, r.Proven = Building, true
	return r
}

func checking() Record {
	r := building()
	r.State, r.Slot, r.Accepted, r.LastClaim = Checking, false, "c1", "k0"
	r.Effects, r.Runs = []Effect{{Kind: CheckGates, Run: 2}}, 2
	return r
}

func reviewing() Record {
	r := checking()
	r.State, r.Slot, r.Candidate = Reviewing, true, &Candidate{Commit: "m1", Base: "b1", Attempt: 1, ReviewKey: "rk1"}
	r.Effects, r.Runs = []Effect{{Kind: Review, Run: 2}}, 2
	return r
}

func published() Record {
	r := building()
	r.State, r.Slot, r.Accepted, r.LastClaim = MergeReady, false, "c1", "k0"
	r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1, ReviewKey: "rk1", Ref: "pr/1"}
	return r
}

func merging() Record {
	r := published()
	r.State, r.Lane = Merging, true
	r.Effects, r.Runs = []Effect{{Kind: Land, Run: 2}}, 2
	return r
}

func publishing() Record {
	r := published()
	r.Candidate.Ref = ""
	r.Effects, r.Runs = []Effect{{Kind: Publish, Run: 2}}, 2
	return r
}

func blockedIn(s State, by Event) Record {
	r := building()
	switch s {
	case MergeReady:
		r = published()
		r.Candidate = nil
	case Merging:
		r = merging()
		r.Candidate = nil
		r.Effects = nil
	case Reviewing:
		r = reviewing()
		r.Candidate = nil
		r.Effects = nil
	case Checking:
		r = checking()
		r.Effects = nil
	case Planned, Starting, Building, Blocked, Done, Cancelled:
	}
	r.State, r.Slot, r.BlockedIn, r.BlockedBy, r.Reason = Blocked, false, s, by, "why"
	return r
}

func gateRound(failed, passed string) rounds.Round {
	var rd rounds.Round
	if failed != "" {
		rd = append(rd, rounds.Result{Rule: rounds.Rule{Kind: rounds.Gate, Name: failed}, Verdict: rounds.Failed})
	}
	if passed != "" {
		rd = append(rd, rounds.Result{Rule: rounds.Rule{Kind: rounds.Gate, Name: passed}, Verdict: rounds.Passed})
	}
	return rd
}

func owing(r Record) Record {
	r.Corrections = append(r.Corrections, Message{Kind: FromReply, Text: "use tabs", At: t0})
	return r
}

func with(r Record, change func(*Record)) Record {
	change(&r)
	return r
}

// claim is a claim of the session in the records above.
var claim = Claim{ID: "k1", Nonce: "n1", Session: "s1", Commit: "c2"}

func finish() Input { return Input{Event: EventFinish, Claim: claim} }
func block() Input  { return Input{Event: EventBlock, Claim: claim, Text: "which format?"} }
func reject() Input { return Input{Event: EventRejected, Claim: claim, Text: "the worktree is dirty"} }

func seen(ev Event) Input { return Input{Event: ev, Attempt: 1} }

func closing(o task.Outcome) Input { return Input{Event: EventClosed, Outcome: o} }
