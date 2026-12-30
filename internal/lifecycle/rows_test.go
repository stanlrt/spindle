package lifecycle

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
)

// rowCase reaches one row. The record from is so rich that each action of the
// row and of the states around it changes something.
type rowCase struct {
	from   Record
	change Change
	to     State
	// asks lists the effects that the row and the new state ask for.
	asks []EffectKind
	// want makes from the record that the row leads to, without its state.
	want edit
}

type edit = func(*Record)

func asks(k ...EffectKind) []EffectKind { return k }

func edits(es ...edit) edit {
	return func(r *Record) {
		for _, e := range es {
			e(r)
		}
	}
}

// The parts of what rows do.

func nothing(*Record) {}

func effects(es ...Effect) edit { return func(r *Record) { r.Effects = es } }

func blocked(by Event, reason string) edit {
	return func(r *Record) {
		if r.State != Blocked {
			r.BlockedIn = r.State
		}
		r.Slot, r.Lane, r.BlockedBy, r.Reason = false, false, by, reason
		r.Effects = nil
	}
}

func unblocked(r *Record) { r.Reason, r.BlockedBy, r.BlockedIn, r.BlockedCommit = "", "", "", "" }

// stopped is a record that waits for the next session, resumed one that goes on
// with the present session then.
func stopped(r *Record) { r.Launched, r.Refusal, r.Effects = false, Refused{}, []Effect{{Kind: Stop}} }
func resumed(r *Record) { stopped(r); r.Resume = r.Session }

// withdrawn follows the edit that sets the other effects.
func withdrawn(r *Record) {
	r.Candidate = nil
	r.Effects = append(r.Effects, Effect{Kind: Withdraw, Ref: "pr/1"})
}

func uncounted(r *Record) { r.Counts = Counts{} }
func clearedRounds(r *Record) {
	r.Counts = Counts{}
	r.Rounds = nil
}

func noted(kind MessageKind, text string) edit {
	return func(r *Record) { r.Notes = append(slices.Clone(r.Notes), Message{Kind: kind, Text: text, At: t0}) }
}

func corrected(kind MessageKind, text string) edit {
	return func(r *Record) {
		r.Corrections = append(slices.Clone(r.Corrections), Message{Kind: kind, Text: text, At: t0})
	}
}

func consumed(r *Record) { r.LastClaim = claim.ID }

// accepted drops the first of the notes below.
func accepted(r *Record) { consumed(r); uncounted(r); r.Notes = r.Notes[1:] }

// rowCases has a case for each row, by its id.
func rowCases() map[string]rowCase {
	dispatch := Input{Event: EventDispatch, Ready: true, MaxTasks: 2, Harness: "h", Blobs: oldBlobs}
	found := Input{Event: EventBranchFound, Branch: "spindle/a", Worktree: "/w/a", Harness: "h", Blobs: oldBlobs}
	launch := Input{Event: EventLaunch, MaxTasks: 2, Harness: "other"}
	changed := Input{Event: EventSpecChanged, Blobs: newBlobs, Text: "spec.md changed"}
	conflict := Input{Event: EventConflict, Commit: "m1", Text: "a.go"}

	counted := func(r *Record) {
		r.Counts = Counts{Launches: 1, Nudges: 1, Losses: 1, Leases: 1, Publishes: 1, GateErrors: 1, ReviewerLosses: 1}
	}
	withLane := func(r *Record) { r.Lane = true }
	unlaned := func(r *Record) { r.Lane = false }
	mergedAt := func(r *Record) { r.MergeReadyAt = t0 }
	passedReview := &ReviewState{Key: "rk1", Passed: true, At: t0}
	failedReview := &ReviewState{Key: "rk1", Passed: false, At: t0}
	reviewWaiting := with(reviewing(), func(r *Record) {
		r.Slot, r.Refusal, r.Effects = false, Refused{"no profile", t0.Add(-time.Hour)}, nil
	})
	checkingPublishing := with(checking(), func(r *Record) {
		r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1}
		r.Effects = []Effect{{Kind: Publish, Run: 2}}
	})
	withRounds := func(r *Record) { r.Rounds = []rounds.Round{gateRound("lint", "")} }
	swingRounds := []rounds.Round{gateRound("a", ""), gateRound("b", "a")}
	swingFail := gateRound("a", "b")
	swingBlocked := func(r *Record) {
		r.Rounds = append(slices.Clone(swingRounds), swingFail)
		r.BlockedIn, r.BlockedBy = Checking, EventGatesFailed
	}
	thirdRounds := []rounds.Round{gateRound("lint", ""), gateRound("lint", "")}
	swingDecision := rounds.Decide(append(slices.Clone(swingRounds), swingFail)).Text("a")
	thirdDecision := rounds.Decide(append(slices.Clone(thirdRounds), gateRound("lint", ""))).Text("a")
	proven := func(r *Record) { r.Proven = true }
	wishes := func(r *Record) { r.Wish = newBlobs }
	nudged := func(r *Record) { r.Counts.Nudges = 2 }
	told := edits(func(r *Record) { r.Told = newBlobs }, corrected(SpecChanged, changed.Text))
	reply := corrected(FromReply, "x")
	waiting := with(dispatched(), func(r *Record) {
		r.Slot, r.Refusal, r.Resume = false, Refused{"no profile", t0.Add(-time.Hour)}, Session{"h", "s0"}
		r.Effects = []Effect{{Kind: Stop, Run: 1}}
	})
	withdrawing := with(publishing(), func(r *Record) {
		r.Candidate = nil
		r.Effects = []Effect{{Kind: Withdraw, Run: 2, Ref: "pr/1"}, {Kind: Publish}}
	})
	const lost, forTheSecond = "the session ended without a claim, for the second time", ", for the second time"

	cases := map[string]rowCase{
		"planned/dispatch/ready": {with(newRecord("a"), func(r *Record) { r.Refusal = Refused{"no profile", t0} }), dispatch, Starting, nil, func(r *Record) {
			r.Slot, r.Harness, r.Told, r.Refusal = true, "h", oldBlobs, Refused{}
		}},
		"planned/branch_found": {newRecord("a"), found, Blocked, asks(Withdraw), edits(
			blocked(EventBranchFound, "found the branch spindle/a and the worktree /w/a, but no record of the work there; a reply starts a new session in it"),
			effects(Effect{Kind: Withdraw}),
			func(r *Record) { r.Branch, r.Worktree, r.Harness, r.Told = "spindle/a", "/w/a", "h", oldBlobs })},

		"starting/launch": {waiting, launch, Starting, asks(Launch), edits(effects(Effect{Kind: Launch}), func(r *Record) {
			r.Slot, r.Harness, r.Refusal, r.Resume = true, "other", Refused{}, Session{}
		})},
		"reviewing/launch": {reviewWaiting, launch, Reviewing, asks(Review), edits(effects(Effect{Kind: Review}), func(r *Record) {
			r.Slot, r.ReviewHarness, r.Refusal = true, "other", Refused{}
		})},
		"starting/session_seen/seen": {with(launched(), proven), seen(EventSessionSeen), Building, nil, nothing},
		"starting/worktree_busy": {launching(), Input{Event: EventWorktreeBusy, Run: 1, Text: "session s0"}, Blocked, nil,
			blocked(EventWorktreeBusy, "a session in the worktree did not end: session s0")},
		"starting/setup_failed": {with(launching(), func(r *Record) { r.Attempt = 1 }), Input{Event: EventSetupFailed, Run: 1, Text: "exit 1"}, Blocked, asks(Stop),
			edits(blocked(EventSetupFailed, "the setup command failed: exit 1"), effects(Effect{Kind: Stop}))},
		"starting/launch_failed/first": {launched(), seen(EventLaunchFailed), Starting, asks(Stop),
			edits(stopped, func(r *Record) { r.Counts.Launches = 1 })},
		"starting/launch_failed/else": {with(launched(), counted), seen(EventLaunchFailed), Blocked, asks(Stop),
			edits(blocked(EventLaunchFailed, "no session came up"+forTheSecond), effects(Effect{Kind: Stop}))},
		"starting/needs_input": {launched(), seen(EventNeedsInput), Blocked, nil, blocked(EventNeedsInput, "the session waits for you")},
		"building/needs_input": {building(), seen(EventNeedsInput), Blocked, nil, blocked(EventNeedsInput, "the session waits for you")},

		"building/idle_without_claim/nudge": {building(), seen(EventIdle), Starting, asks(Stop),
			edits(resumed, noted(Nudge, ""), func(r *Record) { r.Counts.Nudges = 1 })},
		"building/idle_without_claim/else": {with(building(), nudged), seen(EventIdle), Blocked, asks(Stop),
			edits(blocked(EventIdle, "the session ends its turns without a claim, also after the nudges"), effects(Effect{Kind: Stop}))},
		"building/lease_expired/first": {building(), seen(EventLeaseExpired), Starting, asks(Stop),
			edits(resumed, func(r *Record) { r.Counts.Leases = 1 })},
		"building/lease_expired/else": {with(building(), counted), seen(EventLeaseExpired), Blocked, asks(Stop),
			edits(blocked(EventLeaseExpired, "the session made no progress until its lease ended"+forTheSecond), effects(Effect{Kind: Stop}))},
		"building/session_lost/first": {building(), seen(EventSessionLost), Starting, asks(Stop),
			edits(resumed, func(r *Record) { r.Counts.Losses = 1 })},
		"building/session_lost/else": {with(building(), counted), seen(EventSessionLost), Blocked, asks(Stop),
			edits(blocked(EventSessionLost, lost), effects(Effect{Kind: Stop}))},

		"starting/reply/now":  {with(launched(), edits(counted, withRounds)), Reply{Text: "x", Now: true}, Starting, asks(Stop), edits(stopped, reply, clearedRounds)},
		"starting/reply/else": {with(launched(), edits(counted, withRounds)), Reply{Text: "x"}, Starting, nil, edits(reply, clearedRounds)},
		"building/reply/now":  {with(building(), edits(counted, withRounds)), Reply{Text: "x", Now: true}, Starting, asks(Stop), edits(resumed, reply, clearedRounds)},
		"building/reply/else": {with(building(), edits(counted, withRounds)), Reply{Text: "x"}, Building, nil, edits(reply, clearedRounds)},
		"checking/reply/part": {with(checking(), edits(counted, withRounds, func(r *Record) { r.LandingPart = "dialog" })), Reply{Text: "x"}, Checking, nil,
			edits(reply, clearedRounds)},
		"checking/reply/else": {with(checking(), edits(counted, withRounds, withLane)), Reply{Text: "x"}, Starting, asks(Stop),
			edits(unlaned, resumed, reply, clearedRounds)},
		"reviewing/reply/part": {with(reviewing(), edits(counted, withRounds, func(r *Record) { r.LandingPart = "dialog" })), Reply{Text: "x"}, Reviewing, nil,
			edits(reply, clearedRounds)},
		"reviewing/reply/else": {with(reviewing(), edits(counted, withRounds)), Reply{Text: "x"}, Starting, asks(Stop),
			edits(resumed, reply, clearedRounds, func(r *Record) { r.Candidate = nil })},
		"merging/reply/part": {with(merging(), edits(counted, withRounds, func(r *Record) { r.LandingPart = "dialog" })), Reply{Text: "x"}, Merging, nil,
			edits(reply, clearedRounds)},
		"merge_ready/reply": {with(published(), edits(counted, withRounds, withLane)), Reply{Text: "x"}, Starting, asks(Stop, Withdraw),
			edits(unlaned, resumed, reply, clearedRounds, withdrawn)},
		"blocked/reply/empty": {with(blockedIn(MergeReady, EventPublishFail), edits(counted, withRounds)), Reply{}, Checking, asks(CheckGates),
			edits(unblocked, clearedRounds, effects(Effect{Kind: CheckGates}))},
		"blocked/reply/else": {with(blockedIn(Building, EventNeedsInput), edits(counted, withRounds)), Reply{Text: "x", Fresh: true}, Starting, asks(Stop),
			edits(unblocked, stopped, reply, clearedRounds)},
		"starting/spec_changed/now": {with(launched(), wishes), changed, Starting, asks(Stop),
			edits(stopped, told, func(r *Record) { r.Wish = Blobs{} })},
		"starting/spec_changed/else": {launched(), changed, Starting, nil, told},
		"building/spec_changed/now": {with(building(), wishes), changed, Starting, asks(Stop),
			edits(resumed, told, func(r *Record) { r.Wish = Blobs{} })},
		"building/spec_changed/else": {building(), changed, Building, nil, told},
		"blocked/spec_changed/swing": {with(blockedIn(Checking, EventGatesFailed), swingBlocked),
			Input{Event: EventSpecChanged, Blobs: newBlobs, Text: "spec.md changed", ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "a"}}},
			Starting, asks(Stop), edits(unblocked, resumed, told, func(r *Record) { r.Rounds = nil })},
		"blocked/spec_changed/else": {blockedIn(Building, EventIdle), changed, Blocked, nil, told},
		"checking/spec_changed":     {checking(), changed, Starting, asks(Stop), edits(resumed, told)},
		"reviewing/spec_changed": {reviewing(), changed, Starting, asks(Stop),
			edits(resumed, told, func(r *Record) { r.Candidate = nil })},
		"merge_ready/spec_changed": {published(), changed, Starting, asks(Stop, Withdraw), edits(resumed, told, withdrawn)},

		"blocked/input_given/starting": {blockedIn(Starting, EventNeedsInput), seen(EventInputGiven), Starting, nil, edits(unblocked, awake)},
		"blocked/input_given/else":     {blockedIn(Building, EventNeedsInput), seen(EventInputGiven), Building, nil, edits(unblocked, awake)},

		"checking/gates_passed/review": {with(checking(), edits(withLane, func(r *Record) { r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1} })),
			Input{Event: EventGatesPassed, Run: 2, ReviewNeeded: true}, Reviewing, nil, edits(unlaned, effects())},
		"checking/gates_passed/else": {with(checking(), func(r *Record) { r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1} }),
			Input{Event: EventGatesPassed, Run: 2}, MergeReady, asks(Publish), edits(mergedAt, effects(Effect{Kind: Publish}))},
		"checking/main_broken": {with(checking(), func(r *Record) { r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1} }),
			Input{Event: EventMainBroken, Run: 2, Commit: "b1", Text: "lint fails"}, Blocked, nil,
			edits(blocked(EventMainBroken, "the main branch fails the same gates: lint fails"), func(r *Record) { r.Candidate = nil; r.BlockedCommit = "b1" })},
		"checking/gates_failed/swing": {with(checking(), func(r *Record) { r.Rounds = swingRounds }),
			Input{Event: EventGatesFailed, Run: 2, Commit: "b1", Round: swingFail}, Blocked, nil,
			edits(blocked(EventGatesFailed, swingDecision), func(r *Record) {
				r.Rounds = append(slices.Clone(swingRounds), swingFail)
				r.BlockedCommit = "b1"
			})},
		"checking/gates_failed/retry": {with(checking(), func(r *Record) { r.Candidate = &Candidate{Commit: "m1", Base: "b1", Attempt: 1} }),
			Input{Event: EventGatesFailed, Run: 2, Round: gateRound("lint", ""), Text: "lint failed"}, Starting, asks(Stop),
			edits(resumed, noted(GateReport, "lint failed"), func(r *Record) { r.Candidate = nil; r.Rounds = []rounds.Round{gateRound("lint", "")} })},
		"checking/gates_failed/else": {with(checking(), func(r *Record) { r.Rounds = thirdRounds }),
			Input{Event: EventGatesFailed, Run: 2, Commit: "b1", Round: gateRound("lint", "")}, Blocked, nil,
			edits(blocked(EventGatesFailed, thirdDecision), func(r *Record) {
				r.Rounds = append(slices.Clone(thirdRounds), gateRound("lint", ""))
				r.BlockedCommit = "b1"
			})},
		"checking/gate_error/first": {checking(), Input{Event: EventGateError, Run: 2, Text: "timeout"}, Checking, asks(CheckGates),
			edits(effects(Effect{Kind: CheckGates}), func(r *Record) { r.Counts.GateErrors = 1 })},
		"checking/gate_error/else": {with(checking(), counted), Input{Event: EventGateError, Run: 2, Text: "timeout"}, Blocked, nil,
			blocked(EventGateError, "a gate or check could not run, for the second time: timeout")},
		"checking/main_moved": {checking(), Input{Event: EventMainMoved}, Checking, asks(CheckGates), effects(Effect{Kind: CheckGates})},

		"reviewing/review_passed": {reviewing(), Input{Event: EventReviewPassed, Run: 2, Review: passedReview}, MergeReady, asks(Publish),
			edits(mergedAt, effects(Effect{Kind: Publish}), func(r *Record) { r.Slot, r.Review = false, passedReview })},
		"reviewing/findings/swing": {with(reviewing(), func(r *Record) { r.Rounds = swingRounds }),
			Input{Event: EventFindings, Run: 2, Commit: "b1", Round: swingFail, Review: failedReview}, Blocked, nil,
			edits(blocked(EventFindings, swingDecision), func(r *Record) {
				r.Candidate = nil
				r.Review = failedReview
				r.Rounds = append(slices.Clone(swingRounds), swingFail)
				r.BlockedCommit = "b1"
			})},
		"reviewing/findings/retry": {reviewing(),
			Input{Event: EventFindings, Run: 2, Round: gateRound("lint", ""), Review: failedReview, Text: "finding 1"}, Starting, asks(Stop),
			edits(resumed, noted(ReviewFindings, "finding 1"), func(r *Record) {
				r.Candidate = nil
				r.Review = failedReview
				r.Rounds = []rounds.Round{gateRound("lint", "")}
			})},
		"reviewing/findings/else": {with(reviewing(), func(r *Record) { r.Rounds = thirdRounds }),
			Input{Event: EventFindings, Run: 2, Commit: "b1", Round: gateRound("lint", ""), Review: failedReview}, Blocked, nil,
			edits(blocked(EventFindings, thirdDecision), func(r *Record) {
				r.Candidate = nil
				r.Review = failedReview
				r.Rounds = append(slices.Clone(thirdRounds), gateRound("lint", ""))
				r.BlockedCommit = "b1"
			})},
		"reviewing/reviewer_lost/first": {reviewing(), Input{Event: EventReviewerLost, Run: 2, Text: "ended"}, Reviewing, asks(Review),
			edits(effects(Effect{Kind: Review}), func(r *Record) { r.Counts.ReviewerLosses = 1 })},
		"reviewing/reviewer_lost/else": {with(reviewing(), counted), Input{Event: EventReviewerLost, Run: 2, Text: "ended"}, Blocked, nil,
			edits(blocked(EventReviewerLost, "the end reviewer failed, for the second time: ended"), func(r *Record) { r.Candidate = nil })},

		"checking/conflict/blocked": {checking(), Input{Event: EventConflict, Run: 2, NoResolveConflicts: true, Text: "a.go"}, Blocked, nil,
			blocked(EventConflict, "the candidate conflicts with trunk, and the profile does not resolve conflicts: a.go")},
		"checking/conflict/else": {checking(), Input{Event: EventConflict, Run: 2, Text: "a.go"}, Starting, asks(Stop),
			edits(resumed, noted(MergeTrunk, "a.go"))},
		"merge_ready/conflict/blocked": {published(), Input{Event: EventConflict, Commit: "m1", NoResolveConflicts: true, Text: "a.go"}, Blocked, asks(Withdraw),
			edits(blocked(EventConflict, "the candidate conflicts with trunk, and the profile does not resolve conflicts: a.go"), withdrawn, func(r *Record) { r.BlockedCommit = "m1" })},
		"merge_ready/conflict/else": {published(), conflict, Starting, asks(Stop, Withdraw), edits(resumed, noted(MergeTrunk, "a.go"), withdrawn)},
		"merge_ready/gates_changed": {published(), Input{Event: EventGatesChanged}, Checking, asks(Withdraw, CheckGates), edits(effects(), withdrawn, func(r *Record) { r.Effects = append(r.Effects, Effect{Kind: CheckGates}) })},
		"merge_ready/approve":       {published(), Approve{ReviewKey: "rk1", By: "user"}, MergeReady, nil, func(r *Record) { r.Approval = Approval{ReviewKey: "rk1", At: t0, By: "user"} }},
		"merge_ready/completion/land": {with(published(), edits(withLane, func(r *Record) { r.RetryAfter = t0.Add(-time.Minute); r.Effects = []Effect{{Kind: Publish}} })),
			Complete{Allowed: true, ProofCurrent: true}, Merging, asks(Land),
			edits(effects(Effect{Kind: Land}), func(r *Record) { r.RetryAfter = time.Time{} })},
		"merge_ready/completion/recheck": {with(published(), withLane), Complete{Allowed: true, ProofCurrent: false}, Checking, asks(Withdraw, CheckGates),
			edits(effects(), withdrawn, func(r *Record) { r.Effects = append(r.Effects, Effect{Kind: CheckGates}) })},
		"checking/publish_failed/again": {with(checkingPublishing, counted), Input{Event: EventPublishFail, Run: 2, NoAnswer: true}, Checking, nil,
			edits(effects(Effect{Kind: Publish, NotBefore: t0.Add(2 * time.Minute)}), func(r *Record) { r.Counts.Publishes = 2 })},
		"checking/publish_failed/else": {checkingPublishing, Input{Event: EventPublishFail, Run: 2, Text: "forbidden"}, Blocked, asks(Withdraw),
			edits(blocked(EventPublishFail, "the candidate could not be published or taken back: forbidden"),
				effects(Effect{Kind: Withdraw}), func(r *Record) { r.Candidate = nil })},
		"merge_ready/publish_failed/again": {with(publishing(), counted), Input{Event: EventPublishFail, Run: 2, NoAnswer: true}, MergeReady, nil,
			edits(effects(Effect{Kind: Publish, NotBefore: t0.Add(2 * time.Minute)}), func(r *Record) { r.Counts.Publishes = 2 })},
		"merge_ready/publish_failed/else": {withdrawing, Input{Event: EventPublishFail, Run: 2, Text: "forbidden"}, Blocked, nil,
			edits(blocked(EventPublishFail, "the candidate could not be published or taken back: forbidden; close pr/1 by hand"),
				effects(Effect{Kind: Withdraw, Ref: "pr/1", NotBefore: t0.Add(time.Minute), Reason: "forbidden"}))},
		"merging/publish_failed/again": {with(merging(), counted), Input{Event: EventPublishFail, Run: 2, NoAnswer: true}, MergeReady, nil,
			edits(unlaned, mergedAt, effects(), func(r *Record) { r.Counts.Publishes = 2; r.RetryAfter = t0.Add(2 * time.Minute) })},
		"merging/publish_failed/else": {merging(), Input{Event: EventPublishFail, Run: 2, Text: "rejected"}, Blocked, asks(Withdraw),
			edits(blocked(EventPublishFail, "the candidate could not be published or taken back: rejected"), withdrawn)},
		"merging/part_on_main/correction": {with(owing(merging()), func(r *Record) { r.LandingPart = "dialog" }),
			Input{Event: EventPartOnMain, Run: 2, Condition: "dialog", Commit: "m2"}, Starting, asks(Withdraw, Stop),
			edits(unlaned, resumed, func(r *Record) {
				r.Candidate = nil
				r.LandingPart = ""
				r.LandedParts = []string{"dialog"}
				r.Accepted = "m2"
				r.Head = "m2"
				r.Effects = []Effect{{Kind: Withdraw, Ref: "pr/1"}, {Kind: Stop}}
			})},
		"merging/part_on_main/else": {with(merging(), func(r *Record) { r.LandingPart = "dialog" }),
			Input{Event: EventPartOnMain, Run: 2, Condition: "dialog", Commit: "m2"}, MergeReady, asks(Withdraw),
			edits(unlaned, mergedAt, effects(Effect{Kind: Withdraw, Ref: "pr/1"}), func(r *Record) {
				r.Candidate = nil
				r.LandingPart = ""
				r.LandedParts = []string{"dialog"}
				r.Accepted = "m2"
				r.Head = "m2"
			})},
		"merging/main_moved": {merging(), Input{Event: EventMainMoved, Run: 2}, Checking, asks(Withdraw, CheckGates),
			edits(effects(), withdrawn, func(r *Record) { r.Effects = append(r.Effects, Effect{Kind: CheckGates}) })},

		"blocked/main_moved/check": {with(blockedIn(Checking, EventGatesFailed), swingBlocked),
			Input{Event: EventMainMoved, ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "a"}}},
			Checking, asks(CheckGates), edits(unblocked, effects(Effect{Kind: CheckGates}), func(r *Record) { r.Rounds = nil })},
		"blocked/main_moved/correction": {owing(with(blockedIn(Checking, EventGatesFailed), swingBlocked)),
			Input{Event: EventMainMoved, ChangedRules: []rounds.Rule{{Kind: rounds.Gate, Name: "a"}}},
			Starting, asks(Stop), edits(unblocked, resumed, func(r *Record) { r.Rounds = nil })},
	}
	for s, r := range map[State]Record{
		Starting:   with(launching(), func(r *Record) { r.Attempt = 1 }),
		Building:   building(),
		Checking:   checking(),
		Reviewing:  reviewing(),
		MergeReady: published(),
	} {
		want := edits(blocked(EventFolderGone, "the task folder is gone from trunk without a closing line: restore or cancel"), effects(Effect{Kind: Stop}))
		wantAsks := asks(Stop)
		if s == Reviewing {
			want = edits(blocked(EventFolderGone, "the task folder is gone from trunk without a closing line: restore or cancel"), effects(Effect{Kind: Stop}), func(r *Record) { r.Candidate = nil })
		}
		if s == MergeReady {
			want = edits(blocked(EventFolderGone, "the task folder is gone from trunk without a closing line: restore or cancel"), effects(Effect{Kind: Stop}, Effect{Kind: Withdraw, Ref: "pr/1"}), func(r *Record) { r.Candidate = nil })
			wantAsks = asks(Stop, Withdraw)
		}
		cases[string(s)+"/folder_gone"] = rowCase{r, Input{Event: EventFolderGone, Text: "restore or cancel"}, Blocked, wantAsks, want}
	}
	for s, r := range map[State]Record{
		Starting:  with(launched(), func(r *Record) { r.Accepted = "c1" }),
		Building:  with(building(), func(r *Record) { r.Accepted = "c1" }),
		Checking:  checking(),
		Reviewing: reviewing(),
		Merging:   merging(),
		Blocked:   with(blockedIn(Building, EventNeedsInput), func(r *Record) { r.Accepted = "c1" }),
	} {
		cases[string(s)+"/approve/part"] = rowCase{
			r,
			Approve{Condition: "dialog", ReviewKey: "pk1", By: "user"},
			s,
			nil,
			func(r *Record) {
				r.ConditionApprovals = map[string]Approval{"dialog": {ReviewKey: "pk1", At: t0, By: "user"}}
			},
		}
	}
	// The rows for claims and for the end of the task are the same in several
	// states.
	for s, r := range map[State]Record{
		Starting:   with(launched(), func(r *Record) { r.Proven, r.Refusal = true, Refused{"no profile", t0} }),
		Building:   building(),
		Checking:   checking(),
		Reviewing:  reviewing(),
		MergeReady: published(),
		Blocked:    blockedIn(Building, EventNeedsInput),
	} {
		counted(&r)
		r.Notes = []Message{{Kind: Nudge, At: t0}, {Kind: MergeTrunk, At: t0}}
		var withdraw []EffectKind
		left, givenUp := edit(nothing), edit(nothing)
		if s == MergeReady {
			withdraw, givenUp = asks(Withdraw), withdrawn
		}
		if s == Reviewing {
			givenUp = func(r *Record) { r.Candidate = nil }
		}
		if s == Blocked {
			left = unblocked
		}
		stop := append(asks(Stop), withdraw...)
		commit := func(r *Record) { r.Accepted = claim.Commit }
		cases[string(s)+"/finish_claimed/correction"] = rowCase{owing(r), finish(), Starting, stop, edits(left, accepted, commit, resumed, givenUp)}
		cases[string(s)+"/finish_claimed/else"] = rowCase{r, finish(), Checking, append(slices.Clone(stop), CheckGates),
			edits(left, accepted, commit, effects(Effect{Kind: Stop}), givenUp, func(r *Record) {
				r.Slot, r.Effects = false, append(r.Effects, Effect{Kind: CheckGates})
			})}
		cases[string(s)+"/block_claimed/correction"] = rowCase{owing(r), block(), Starting, stop, edits(left, accepted, resumed, givenUp)}
		cases[string(s)+"/block_claimed/else"] = rowCase{r, block(), Blocked, withdraw,
			edits(accepted, blocked(EventBlock, "the agent asks: which format?"), givenUp)}
		cases[string(s)+"/claim_rejected/nudge"] = rowCase{r, reject(), Starting, stop,
			edits(left, consumed, resumed, noted(ClaimRefused, "the worktree is dirty"), givenUp, func(r *Record) { r.Counts.Nudges = 2 })}
		cases[string(s)+"/claim_rejected/else"] = rowCase{with(r, nudged), reject(), Blocked, withdraw, edits(consumed,
			blocked(EventRejected, "the claim to be finished fails a check, also after the nudges: the worktree is dirty"), givenUp)}
	}
	for s, r := range map[State]Record{
		Planned: newRecord("a"), Starting: launching(), Building: building(), Checking: checking(), Reviewing: reviewing(), MergeReady: published(), Merging: merging(),
		Blocked: with(blockedIn(Building, EventNeedsInput), func(r *Record) { r.Effects = withdrawing.Effects[:1] }),
	} {
		cleaned := func(ref string) edit {
			return edits(unblocked, effects(Effect{Kind: Cleanup, Ref: ref}), func(r *Record) { r.Slot, r.Lane, r.Candidate = false, false, nil })
		}
		ref := ""
		if s == MergeReady || s == Merging || s == Blocked {
			ref = "pr/1"
		}
		cases[string(s)+"/closed_on_main/done"] = rowCase{r, closing(task.Done), Done, asks(Cleanup), cleaned(ref)}
		if s == MergeReady {
			r = withdrawing
		}
		cases[string(s)+"/closed_on_main/cancelled"] = rowCase{r, closing(task.Cancelled), Cancelled, asks(Cleanup), cleaned(ref)}
	}
	return cases
}

// awake is a session that goes on after a person spoke to it.
func awake(r *Record) {
	r.Slot, r.ProofBy = true, t0.Add(3*time.Minute)
	r.Lease.Renewed, r.Lease.Ends = t0, t0.Add(time.Hour)
}

// rawInput bypasses command Check so noRow can verify guarded user-event rows
// directly at the chart layer.
type rawInput Input

func (r rawInput) apply(s *step) error {
	s.in = Input(r)
	return s.fire()
}

// noRow has events that no row takes, because the guard of the last one says no.
func noRow() map[string]rowCase {
	cases := map[string]rowCase{
		"planned/dispatch":       {from: newRecord("a"), change: Input{Event: EventDispatch, MaxTasks: 2, Harness: "h"}},
		"starting/session_seen":  {from: launched(), change: seen(EventSessionSeen)},
		"starting/approve":       {from: launched(), change: rawInput(Input{Event: EventApprove})},
		"blocked/main_moved":     {from: blockedIn(Building, EventNeedsInput), change: Input{Event: EventMainMoved}},
		"merge_ready/completion": {from: published(), change: Complete{Allowed: false}},
	}
	for s, r := range recordInEachState() {
		if !s.Final() {
			cases[string(s)+"/closed_on_main"] = rowCase{from: r, change: closing("approved")}
		}
	}
	return cases
}

// wrongRows runs every case and says where something else came out.
func wrongRows() []string {
	var wrong []string
	for id, c := range rowCases() {
		res, err := Apply(c.from, facts(), c.change)
		if err != nil || res.Dropped != "" {
			wrong = append(wrong, fmt.Sprintf("%s: did not fire: %v%s", id, err, res.Dropped))
			continue
		}
		var asked []EffectKind
		for _, e := range res.Effects {
			asked = append(asked, e.Kind)
		}
		if res.Row != id || res.Record.State != c.to || !slices.Equal(asked, c.asks) {
			wrong = append(wrong, fmt.Sprintf("%s: row %s led to %s and asked for %q, want %s and %q",
				id, res.Row, res.Record.State, asked, c.to, c.asks))
			continue
		}
		want := c.from.clone()
		c.want(&want)
		want.State = c.to
		if got, want := asJSON(res.Record), asJSON(want); got != want {
			wrong = append(wrong, fmt.Sprintf("%s led to\n%s\nwant\n%s", id, got, want))
		}
	}
	for id, c := range noRow() {
		res, err := Apply(c.from, facts(), c.change)
		if err != nil || res.Row != "" || res.Dropped == "" || asJSON(res.Record) != asJSON(c.from) {
			wrong = append(wrong, fmt.Sprintf("%s: row %q led to %s, dropped %q, %v", id, res.Row, res.Record.State, res.Dropped, err))
		}
	}
	slices.Sort(wrong)
	return wrong
}

// asJSON takes no difference between an empty list and none.
func asJSON(r Record) string {
	data, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestEachRow(t *testing.T) {
	cases := rowCases()
	for _, w := range wrongRows() {
		t.Error(w)
	}
	for _, tr := range taskChart(table).Transitions {
		if _, ok := cases[tr.ID]; !ok {
			t.Errorf("the row %s has no case", tr.ID)
		}
		delete(cases, tr.ID)
	}
	for id := range cases {
		t.Errorf("the case %s has no row", id)
	}
}

// TestEachRowIsNeeded removes one source state of one row after the other. The
// kernel or the cases above must notice.
func TestEachRowIsNeeded(t *testing.T) {
	for i, r := range table {
		for _, s := range r.from {
			for _, ev := range r.on {
				rows := slices.Clone(table)
				rest := []row{r, r}
				rest[0].from = slices.DeleteFunc(slices.Clone(r.from), func(x State) bool { return x == s })
				rest[1].from = at(s)
				rest[1].on = slices.DeleteFunc(slices.Clone(r.on), func(x Event) bool { return x == ev })
				rows = slices.Replace(rows, i, i+1, rest...)
				noticed := true
				if withTable(rows, func() { noticed = len(wrongRows()) > 0 }) && !noticed {
					t.Errorf("no test needs the row %s", r.transition(s, ev).ID)
				}
			}
		}
	}
}

// TestEachPartOfARowIsNeeded leaves out one action after the other, also those
// of entering and leaving a state, and gives each guard a fixed answer. The
// cases above must notice.
func TestEachPartOfARowIsNeeded(t *testing.T) {
	check := func(rows []row, format string, args ...any) {
		noticed := false
		if !withTable(rows, func() { noticed = len(wrongRows()) > 0 }) {
			t.Fatalf("the kernel refuses the table")
		}
		if !noticed {
			t.Errorf("no test needs "+format, args...)
		}
	}
	without := func(as []action, i int) []action { return slices.Delete(slices.Clone(as), i, i+1) }
	for i, r := range table {
		id := r.transition(r.from[0], r.on[0]).ID
		change := func(edit func(*row)) []row {
			rows := slices.Clone(table)
			edit(&rows[i])
			return rows
		}
		for j, a := range r.effect {
			check(change(func(r *row) { r.effect = without(r.effect, j) }), "the action %q of the row %s", a.Name, id)
		}
		if r.guard.Fn != nil {
			for _, answer := range []bool{true, false} {
				fixed := when(r.guard.Name, func(*step) bool { return answer })
				check(change(func(r *row) { r.guard = fixed }), "the guard of the row %s, which could always say %v", id, answer)
			}
		}
	}
	for way, actions := range map[string]map[State][]action{"entering": entry, "leaving": exit} {
		for s, as := range actions {
			for j, a := range as {
				actions[s] = without(as, j)
				check(table, "the action %q of %s %s", a.Name, way, s)
				actions[s] = as
			}
		}
	}
}

// TestEveryEventInEveryState sends each event to each state. It steps, or it is
// dropped with a reason and changes nothing.
func TestEveryEventInEveryState(t *testing.T) {
	cases := rowCases()
	sample := map[Event]Input{EventSessionSeen: seen(EventSessionSeen)}
	for _, tr := range taskChart(table).Transitions {
		if in, ok := cases[tr.ID].change.(Input); ok {
			sample[in.Event] = in
		}
	}
	for s, r := range recordInEachState() {
		for _, ev := range events {
			if ev == EventReply || ev == EventApprove {
				continue // see TestEveryCommandInEveryState
			}
			res := must(t, r, facts(), sample[ev])
			switch {
			case res.Row == "" && res.Dropped == "":
				t.Errorf("%s/%s vanished without a reason", s, ev)
			case res.Row != "" && res.Dropped != "":
				t.Errorf("%s/%s fired %s and was dropped: %s", s, ev, res.Row, res.Dropped)
			case res.Row == "" && res.Record.State != s:
				t.Errorf("%s/%s was dropped and led to %s", s, ev, res.Record.State)
			}
		}
	}
}

func recordInEachState() map[State]Record {
	closed := building()
	closed.Slot, closed.Effects = false, []Effect{{Kind: Cleanup}}
	return map[State]Record{
		Planned: newRecord("a"), Starting: launched(), Building: building(), Checking: checking(), Reviewing: reviewing(),
		MergeReady: published(), Merging: merging(),
		Blocked:   blockedIn(Building, EventNeedsInput),
		Done:      with(closed, func(r *Record) { r.State = Done }),
		Cancelled: with(closed, func(r *Record) { r.State = Cancelled }),
	}
}
