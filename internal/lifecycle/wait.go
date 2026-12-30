package lifecycle

import (
	"fmt"
	"time"
)

// Waiter is whom a task waits for.
type Waiter string

// The waiters. A wait for the first four has no limit.
const (
	ForPerson  Waiter = "you"
	ForSlot    Waiter = "a slot"
	ForTrunk   Waiter = "trunk"
	ForHarness Waiter = "the stopped harness"
	ForSession Waiter = "the session"
	ForSpindle Waiter = "spindle serve" // an effect that runs or is due
	ForNobody  Waiter = "nobody"
)

// Wait says whom a task waits for and what ends the wait.
type Wait struct {
	For  Waiter
	Text string
	// Until is the limit of the wait, if it is a time.
	Until time.Time
	// Ends lists events of the chart that end the wait. It is empty where the
	// report of an effect or a command ends it.
	Ends []Event
}

// Waiting reads the wait from the record.
func (r Record) Waiting(f Facts) Wait {
	switch r.State {
	case Planned:
		if r.Refusal.Reason != "" {
			return Wait{For: ForPerson, Text: r.Refusal.Reason, Ends: []Event{EventDispatch}}
		}
		return Wait{For: ForSlot, Text: "waits in the graph", Ends: []Event{EventDispatch}}
	case Starting:
		return r.waitInStarting(f)
	case Building:
		return Wait{For: ForSession, Text: "a session works", Until: r.Lease.Ends,
			Ends: []Event{EventFinish, EventBlock, EventRejected, EventNeedsInput, EventIdle, EventSessionLost, EventLeaseExpired}}
	case Checking:
		return Wait{For: ForSpindle, Text: "gates and checks are running",
			Ends: []Event{EventGatesPassed, EventGatesFailed, EventGateError, EventMainBroken, EventConflict}}
	case Reviewing:
		return r.waitInReviewing(f)
	case MergeReady:
		if !r.RetryAfter.IsZero() && f.Now.Before(r.RetryAfter) {
			return Wait{For: ForSpindle, Text: "waiting before the next landing try", Until: r.RetryAfter, Ends: []Event{EventClosed, EventReply}}
		}
		if e, ok := r.candidateEffect(); ok {
			return Wait{For: ForSpindle, Text: "the effect " + string(e.Kind) + " is under way" + e.lastTry(), Until: e.NotBefore, Ends: []Event{EventPublishFail}}
		}
		if r.Lane {
			return Wait{For: ForSpindle, Text: "holds a landing lane", Ends: []Event{EventClosed, EventReply}}
		}
		if r.Candidate != nil && r.Candidate.Ref != "" {
			return Wait{For: ForPerson, Text: "merge " + r.candidateRef(), Ends: []Event{EventApprove, EventClosed, EventReply}}
		}
		return Wait{For: ForPerson, Text: "approve " + r.candidateRef(), Ends: []Event{EventApprove, EventClosed, EventReply}}
	case Merging:
		return Wait{For: ForSpindle, Text: "landing the candidate onto trunk",
			Ends: []Event{EventClosed, EventPartOnMain, EventMainMoved, EventPublishFail}}
	case Blocked:
		if r.BlockedBy == EventMainBroken {
			return Wait{For: ForTrunk, Text: r.Reason, Ends: []Event{EventMainMoved, EventReply}}
		}
		return Wait{For: ForPerson, Text: r.Reason, Ends: []Event{EventReply}}
	case Done, Cancelled:
		e, cleaning := r.Effect(Cleanup)
		switch {
		case cleaning:
			return Wait{For: ForSpindle, Text: "the cleanup is under way" + e.lastTry(), Until: e.NotBefore}
		case r.Kept != "":
			return Wait{For: ForPerson, Text: "the cleanup left something behind: " + r.Kept}
		case r.owesPerson():
			return Wait{For: ForPerson, Text: "a correction came too late and is not part of what landed: " + r.Undelivered()[0].Text}
		}
	}
	return Wait{For: ForNobody}
}

func (r Record) waitInStarting(f Facts) Wait {
	h := f.Harnesses[r.Harness]
	switch {
	case r.Launched && r.Session.ID == "" && r.effect(Launch) >= 0:
		return Wait{For: ForSpindle, Text: "the harness starts the session", Until: r.ProofBy, Ends: []Event{EventLaunchFailed}}
	case r.Launched:
		return Wait{For: ForSession, Text: "the session has not shown its hook proof", Until: r.ProofBy, Ends: []Event{EventSessionSeen, EventLaunchFailed}}
	case r.effect(Launch) >= 0:
		return Wait{For: ForSpindle, Text: "the launch is under way", Ends: []Event{EventWorktreeBusy, EventSetupFailed, EventLaunchFailed}}
	case !r.harnessAllows(f):
		return Wait{For: ForHarness, Text: fmt.Sprintf("%s was stopped after failures of %d tasks", r.Harness, len(h.Failures)), Ends: []Event{EventLaunch}}
	case h.Refusal.Reason != "":
		return Wait{For: ForPerson, Text: h.Refusal.Reason, Ends: []Event{EventLaunch}}
	case r.Refusal.Reason != "":
		return Wait{For: ForPerson, Text: r.Refusal.Reason, Ends: []Event{EventLaunch}}
	case !r.Slot:
		return Wait{For: ForSlot, Text: "waits for a slot", Ends: []Event{EventLaunch}}
	}
	return Wait{For: ForSpindle, Text: "the launch is next", Ends: []Event{EventLaunch}}
}

func (r Record) waitInReviewing(f Facts) Wait {
	name := r.activeHarness()
	h := f.Harnesses[name]
	switch {
	case r.effect(Review) >= 0:
		return Wait{For: ForSession, Text: "end review is running", Ends: []Event{EventReviewPassed, EventFindings, EventReviewerLost}}
	case !r.harnessAllows(f):
		return Wait{For: ForHarness, Text: fmt.Sprintf("%s was stopped after failures of %d tasks", name, len(h.Failures)), Ends: []Event{EventLaunch}}
	case h.Refusal.Reason != "":
		return Wait{For: ForPerson, Text: h.Refusal.Reason, Ends: []Event{EventLaunch}}
	case r.Refusal.Reason != "":
		return Wait{For: ForPerson, Text: r.Refusal.Reason, Ends: []Event{EventLaunch}}
	case !r.Slot:
		return Wait{For: ForSlot, Text: "waits for a slot to review", Ends: []Event{EventLaunch}}
	}
	return Wait{For: ForSpindle, Text: "end review starts next", Ends: []Event{EventLaunch}}
}

func (e Effect) lastTry() string {
	if e.Reason == "" {
		return ""
	}
	return "; the last try failed: " + e.Reason
}

func (r Record) candidateEffect() (Effect, bool) {
	if e, ok := r.Effect(Withdraw); ok {
		return e, true
	}
	return r.Effect(Publish)
}

func (r Record) candidateRef() string {
	if r.Candidate == nil || r.Candidate.Ref == "" {
		return "the candidate"
	}
	return r.Candidate.Ref
}
