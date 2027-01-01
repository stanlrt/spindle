package lifecycle

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
)

// step is the context of the chart for one change. r is a copy, so nothing
// happens to the record of the caller.
type step struct {
	r  *Record
	f  Facts
	in Input
	// from is the state before the change.
	from State
	// asked holds the effects that the change asks for.
	asked  []Effect
	guards map[string]bool
	row    string
}

// entry and exit hold what every way into or out of a state has in common. A
// row that stays in its state does not run them.
var (
	entry = map[State][]action{
		Starting:   do(releaseLane, giveUpCandidate),
		Checking:   do(giveSlotBack),
		Reviewing:  do(releaseLane),
		MergeReady: do(giveSlotBack, noteMergeReady),
		Blocked:    do(noteState, giveSlotBack, releaseLane, giveUpCandidate, giveUpLaunch),
		Done:       do(giveSlotBack, releaseLane, cleanUp),
		Cancelled:  do(giveSlotBack, releaseLane, cleanUp),
	}
	exit = map[State][]action{
		Blocked: do(clearReason),
	}
)

var (
	takeSlot        = act("take a slot", func(s *step) { s.r.Slot = true })
	giveSlotBack    = act("give the slot back", func(s *step) { s.r.Slot = false })
	releaseLane     = act("release the landing lane", func(s *step) { s.r.Lane = false })
	noteMergeReady  = act("note when merge_ready began", func(s *step) { s.r.MergeReadyAt = s.f.Now })
	giveUpCandidate = act("withdraw the candidate", (*step).withdraw)
	giveUpLaunch    = act("give up the launch", func(s *step) { s.r.drop(Launch, Review) })
	noteState       = act("note the state", func(s *step) { s.r.BlockedIn = s.from })
	clearReason     = act("clear the reason", func(s *step) { s.r.Reason, s.r.BlockedBy, s.r.BlockedIn, s.r.BlockedCommit = "", "", "", "" })

	noteSpec = act("note the files that the agent gets", func(s *step) {
		s.r.Told, s.r.Harness, s.r.Refusal = s.in.Blobs, s.in.Harness, Refused{}
	})
	// Without a record nobody knows whether a candidate of the branch is
	// published, so it is withdrawn in any case.
	nameBranch = act("name the branch, withdraw its candidate", func(s *step) {
		s.r.Branch, s.r.Worktree, s.r.Harness, s.r.Told = s.in.Branch, s.in.Worktree, s.in.Harness, s.in.Blobs
		s.ask(Effect{Kind: Withdraw})
	})
	startSession = act("launch or resume", func(s *step) {
		s.r.Harness, s.r.Refusal = s.in.Harness, Refused{}
		if s.r.FreshNext || s.r.Resume.Harness != s.in.Harness {
			s.r.Resume = Session{} // no harness resumes a session of another one
		}
		s.r.FreshNext = false
		s.ask(Effect{Kind: Launch})
	})
	startReview = act("start the reviewer", func(s *step) {
		if s.in.Harness != "" {
			s.r.ReviewHarness = s.in.Harness
		}
		s.r.Refusal = Refused{}
		s.ask(Effect{Kind: Review})
	})
	dropChecks = act("drop check effect", func(s *step) {
		s.r.drop(CheckGates, Publish)
		soon := s.f.Now.Add(s.f.Limits.Retry)
		if i := s.r.effect(Withdraw); i >= 0 && s.r.Effects[i].NotBefore.After(soon) {
			s.r.Effects[i].NotBefore = soon
		}
	})
	askForSession = act("ask for a session", (*step).askSession)
	stopSession   = act("stop the session if it lives", func(s *step) {
		if s.r.Attempt > 0 {
			s.ask(Effect{Kind: Stop})
		}
	})
	keepReason   = act("keep the reason", (*step).keepReason)
	countFailure = act("count it", func(s *step) { *s.failures()++ })
	resetCounts  = act("reset the counts", func(s *step) {
		s.r.Counts = Counts{}
		s.r.Rounds = nil
		s.r.RetryAfter = time.Time{}
		s.f.Harnesses = s.f.Harnesses.tried(s.r.Task)
	})
	keepText = act("keep the text to send", func(s *step) {
		if s.in.Fresh {
			s.r.Resume = Session{}
			s.r.FreshNext = true
		}
		if s.in.WithdrawCondition != "" {
			delete(s.r.ConditionApprovals, s.in.WithdrawCondition)
			s.r.LandedParts = slices.DeleteFunc(s.r.LandedParts, func(p string) bool { return p == s.in.WithdrawCondition })
		}
		if !blank(s.in.Text) {
			s.r.Corrections = append(s.r.Corrections, Message{Kind: FromReply, Text: s.in.Text, At: s.f.Now})
			s.r.Approval = Approval{}
		}
	})
	keepChange = act("keep the change to send", func(s *step) {
		if s.now() {
			s.r.Wish = Blobs{}
		}
		s.r.Told = s.in.Blobs
		s.r.Corrections = append(s.r.Corrections, Message{Kind: SpecChanged, Text: s.in.Text, At: s.f.Now})
		s.r.Approval = Approval{}
	})
	consumeClaim = act("consume the claim", func(s *step) { s.r.LastClaim = s.in.Claim.ID })
	acceptClaim  = act("accept the claim", func(s *step) {
		r := s.r
		r.LastClaim = s.in.Claim.ID
		if s.in.Event == EventFinish {
			r.Accepted = s.in.Claim.Commit
		}
		r.Counts = Counts{}
		r.RetryAfter = time.Time{}
		r.Notes = slices.DeleteFunc(r.Notes, func(m Message) bool { return m.Kind == Nudge || m.Kind == ClaimRefused })
		s.f.Harnesses = s.f.Harnesses.worked(r.Session.Harness, r.LaunchedAt)
	})
	sendNudge = act("count and send a nudge", func(s *step) {
		s.r.Counts.Nudges++
		kind := Nudge
		if s.in.Event == EventRejected {
			kind = ClaimRefused
		}
		s.r.Notes = append(s.r.Notes, Message{Kind: kind, Text: s.in.Text, At: s.f.Now})
	})
	askToMerge = act("ask to merge trunk", func(s *step) {
		s.r.Notes = append(s.r.Notes, Message{Kind: MergeTrunk, Text: s.in.Text, At: s.f.Now})
	})
	runChecks = act("check gates and milestones", func(s *step) {
		prevPart := s.r.LandingPart
		s.withdraw()
		switch {
		case s.in.Event == EventComplete:
			s.r.LandingPart = s.in.Condition
		case s.in.Event == EventMainMoved || s.in.Event == EventGateError || s.in.Event == EventGatesChanged:
			s.r.LandingPart = prevPart
		}
		s.ask(Effect{Kind: CheckGates})
	})
	recordRound = act("record the round", func(s *step) {
		s.r.Rounds = append(s.r.Rounds, slices.Clone(s.in.Round))
	})
	sendGateReport = act("send the gate report", func(s *step) {
		s.r.Notes = append(s.r.Notes, Message{Kind: GateReport, Text: s.in.Text, At: s.f.Now})
	})
	sendFindingsReport = act("send the findings report", func(s *step) {
		s.r.Notes = append(s.r.Notes, Message{Kind: ReviewFindings, Text: s.in.Text, At: s.f.Now})
	})
	recordReview = act("record the review result", func(s *step) {
		s.r.drop(Review)
		if s.in.Review != nil {
			rv := *s.in.Review
			if rv.At.IsZero() {
				rv.At = s.f.Now
			}
			s.r.Review = &rv
		}
	})
	recordApproval = act("bind the approval to the content", func(s *step) {
		key := s.in.ReviewKey
		if key == "" && s.r.Candidate != nil {
			key = s.r.Candidate.ReviewKey
		}
		ap := Approval{ReviewKey: key, At: s.f.Now, By: s.in.Text}
		if s.in.Condition != "" {
			if s.r.ConditionApprovals == nil {
				s.r.ConditionApprovals = map[string]Approval{}
			}
			s.r.ConditionApprovals[s.in.Condition] = ap
			return
		}
		s.r.Approval = ap
	})
	handOver = act("hand over to the landing backend", func(s *step) {
		s.r.LandingPart = s.in.Condition
		s.r.RetryAfter = time.Time{}
		s.r.drop(Publish)
		soon := s.f.Now.Add(s.f.Limits.Retry)
		if i := s.r.effect(Withdraw); i >= 0 && s.r.Effects[i].NotBefore.After(soon) {
			s.r.Effects[i].NotBefore = soon
		}
		s.ask(Effect{Kind: Land})
	})
	recordPartLanded = act("record landed part and merge trunk", func(s *step) {
		part := cmp.Or(s.in.Condition, s.r.LandingPart)
		s.withdraw()
		s.r.Lane = false
		if part != "" && !slices.Contains(s.r.LandedParts, part) {
			s.r.LandedParts = append(s.r.LandedParts, part)
		}
		if s.in.Commit != "" {
			s.r.Accepted = s.in.Commit
			s.r.Head = s.in.Commit
		}
		if !blank(s.in.Text) {
			s.r.Notes = append(s.r.Notes, Message{Kind: MergeTrunk, Text: s.in.Text, At: s.f.Now})
		}
	})
	backoffLanding = act("back off before next landing try", func(s *step) {
		wait := s.f.Limits.Retry
		for range s.r.Counts.Publishes - 1 {
			wait *= 2
		}
		s.r.RetryAfter = s.f.Now.Add(wait)
		s.r.Lane = false
		s.r.drop(Land)
	})
	keepDecisionReason = act("keep the decision reason", func(s *step) {
		d := rounds.Decide(s.r.Rounds)
		reason := d.Text(s.r.Task)
		if reason == "" {
			reason = reasons[s.in.Event]
			if reason == "" {
				reason = reasons[EventGatesFailed]
			}
		}
		if text := strings.TrimSpace(s.in.Text); text != "" {
			reason += "\n" + text
		}
		s.r.Reason, s.r.BlockedBy, s.r.BlockedCommit = reason, s.in.Event, s.in.Commit
	})
	clearSwingRounds = act("clear the rounds of a swing", func(s *step) {
		if rounds.Cleared(s.r.Rounds, false, s.in.ChangedRules) {
			s.r.Rounds = nil
		}
	})
	publishCandidate = act("publish the verified candidate", func(s *step) {
		s.r.drop(CheckGates, Review)
		s.ask(Effect{Kind: Publish})
	})
	renewWaits = act("renew the lease and the wait for a proof", func(s *step) {
		s.r.Lease.renew(s.f.Now)
		s.r.ProofBy = s.f.Now.Add(s.f.Limits.ProofWait)
	})
	waitForServer = act("wait before the next try", func(s *step) {
		wait := s.f.Limits.Retry
		for range s.r.Counts.Publishes - 1 {
			wait *= 2
		}
		s.failed(s.in.Run, s.in.Text, wait)
	})
	retryWithdrawal = act("try the withdrawal again", func(s *step) { s.failed(s.in.Run, s.in.Text, s.f.Limits.Retry) })
	cleanUp         = act("clean up", func(s *step) {
		e := Effect{Kind: Cleanup}
		if old, ok := s.r.Effect(Withdraw); ok {
			e.Ref = old.Ref
			e.Group = old.Group
		}
		if s.r.Candidate != nil {
			e.Ref = s.r.Candidate.Ref
			e.Group = s.r.Candidate.Group
		}
		s.r.Candidate = nil
		s.r.LandingPart = ""
		s.r.drop(Publish, CheckGates, Review, Land, Withdraw)
		s.ask(e)
		s.f.Harnesses = s.f.Harnesses.closed(s.r.Task)
	})
)

// now reports whether the change does not wait for the next claim. A changed
// file does not wait when `task add --now` wished for it.
func (s *step) now() bool {
	if s.in.Event == EventSpecChanged {
		return s.r.Wish != Blobs{} && s.r.Wish == s.in.Blobs
	}
	return s.in.Now
}

// gateDecision returns the rounds decision that would follow if s.in.Round were
// appended to s.r.Rounds. Called by guards before actions run.
func (s *step) gateDecision() rounds.Decision {
	return rounds.Decide(append(slices.Clone(s.r.Rounds), s.in.Round))
}

// redesign reports whether the just-recorded gate or review failure requires a
// fresh session for a redesign.
func (s *step) redesign() bool {
	return (s.in.Event == EventGatesFailed || s.in.Event == EventFindings) && rounds.Decide(s.r.Rounds).Next == rounds.Redesign
}

// mainUnblocks reports whether trunk moving ends a broken-main or resolved
// swing block.
func (s *step) mainUnblocks() bool {
	return s.r.BlockedBy == EventMainBroken ||
		((s.r.BlockedBy == EventGatesFailed || s.r.BlockedBy == EventFindings) && rounds.Cleared(s.r.Rounds, false, s.in.ChangedRules))
}

// failures returns the count for the event.
func (s *step) failures() *int {
	c := &s.r.Counts
	return map[Event]*int{
		EventLaunchFailed: &c.Launches,
		EventSessionLost:  &c.Losses,
		EventLeaseExpired: &c.Leases,
		EventPublishFail:  &c.Publishes,
		EventGateError:    &c.GateErrors,
		EventReviewerLost: &c.ReviewerLosses,
	}[s.in.Event]
}

// harnessFailures lists the events that may be the fault of the harness. So
// may a needs_input without a prompt.
var harnessFailures = []Event{EventLaunchFailed, EventSessionLost, EventLeaseExpired, EventIdle, EventReviewerLost}

// reasons begin the text that a blocked task shows. The report of the event
// follows. For branch_found see leftovers.
var reasons = map[Event]string{
	EventWorktreeBusy: "a session in the worktree did not end",
	EventSetupFailed:  "the setup command failed",
	EventLaunchFailed: "no session came up, for the second time",
	EventNeedsInput:   "the session waits for you",
	EventBlock:        "the agent asks",
	EventRejected:     "the claim to be finished fails a check, also after the nudges",
	EventIdle:         "the session ends its turns without a claim, also after the nudges",
	EventLeaseExpired: "the session made no progress until its lease ended, for the second time",
	EventSessionLost:  "the session ended without a claim, for the second time",
	EventPublishFail:  "the candidate could not be published or taken back",
	EventFolderGone:   "the task folder is gone from trunk without a closing line",
	EventGatesFailed:  "gates or checks failed",
	EventGateError:    "a gate or check could not run, for the second time",
	EventMainBroken:   "the main branch fails the same gates",
	EventConflict:     "the candidate conflicts with trunk, and the profile does not resolve conflicts",
	EventFindings:     "the end review found issues",
	EventReviewerLost: "the end reviewer failed, for the second time",
}

func (s *step) keepReason() {
	ev := s.in.Event
	reason := reasons[ev]
	if ev == EventNeedsInput && s.in.NoPrompt {
		reason = "the session stopped working, and its harness names no question"
	}
	if ev == EventBranchFound {
		reason = s.r.leftovers()
	}
	if ev == EventLaunchFailed && s.in.Interrupted {
		reason = "spindle serve ended again and again while it started a session"
	}
	if ev == EventLeaseExpired && s.in.Interrupted {
		reason = "the worktree files could not be checked"
	}
	if text := strings.TrimSpace(s.in.Text); text != "" {
		reason += ": " + text
	}
	if ev == EventPublishFail {
		if e, ok := s.r.Effect(Withdraw); ok && e.Ref != "" {
			reason += fmt.Sprintf("; close %s by hand", e.Ref)
		}
	}
	s.r.Reason, s.r.BlockedBy, s.r.BlockedCommit = reason, ev, s.in.Commit
	if slices.Contains(harnessFailures, ev) && !s.in.Interrupted || ev == EventNeedsInput && s.in.NoPrompt {
		h := s.r.Harness
		if ev == EventReviewerLost && s.r.ReviewHarness != "" {
			h = s.r.ReviewHarness
		}
		s.f.Harnesses = s.f.Harnesses.blocked(h, Failure{Task: s.r.Task, Reason: reason, At: s.f.Now}, s.f.Limits.HarnessFailures)
	}
}

// leftovers says what is there of a task that has no record.
func (r Record) leftovers() string {
	var found []string
	if r.Branch != "" {
		found = append(found, "the branch "+r.Branch)
	}
	if r.Worktree != "" {
		found = append(found, "the worktree "+r.Worktree)
	}
	if len(found) == 0 {
		found = append(found, "a branch or worktree of this task")
	}
	return "found " + strings.Join(found, " and ") + ", but no record of the work there; a reply starts a new session in it"
}

// Limits holds every limit of this package, so that tests can shorten them.
type Limits struct {
	Nudges          int           // sent before a task is blocked, rejected claims included
	HarnessFailures int           // blocked tasks in a row that stop their harness
	Interruptions   int           // launches in a row that ended without a report and are repeated
	PublishTries    int           // without an answer from the server
	StartWait       time.Duration // for a harness to report the session that it starts
	ProofWait       time.Duration // for the hook proof of a started session
	Retry           time.Duration // before an effect or a refused launch is tried again
	LockWait        time.Duration // for the lock of the store
}

// DefaultLimits returns the starting values. They are not measured.
func DefaultLimits() Limits {
	return Limits{
		Nudges: 2, HarnessFailures: 2, Interruptions: 3, PublishTries: 8,
		StartWait: 5 * time.Minute, ProofWait: 3 * time.Minute, Retry: time.Minute, LockWait: 10 * time.Second,
	}
}
