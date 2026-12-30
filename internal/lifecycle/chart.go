package lifecycle

import (
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
)

// Event is something that happens to a task.
type Event string

// The events of the chart. Reply and Approve are sent by people directly.
// EventComplete ("") triggers completion transitions without an external event.
const (
	EventComplete     Event = ""                   // completion step without an external event
	EventDispatch     Event = "dispatch"           // the graph gives the task its first session
	EventBranchFound  Event = "branch_found"       // its branch or worktree exists without a record
	EventLaunch       Event = "launch"             // the asked session may start
	EventSessionSeen  Event = "session_seen"       // the hook proof of the attempt was accepted
	EventWorktreeBusy Event = "worktree_busy"      // an old session did not end
	EventSetupFailed  Event = "setup_failed"       // the setup command failed or took too long
	EventLaunchFailed Event = "launch_failed"      // no session with a hook proof came up
	EventNeedsInput   Event = "needs_input"        // the session waits for a person
	EventFinish       Event = "finish_claimed"     // a valid claim to be finished
	EventBlock        Event = "block_claimed"      // a claim that a person must decide
	EventRejected     Event = "claim_rejected"     // a finish claim that fails a check
	EventIdle         Event = "idle_without_claim" // the turn ended without a claim
	EventLeaseExpired Event = "lease_expired"      // no progress for the length of the lease
	EventSessionLost  Event = "session_lost"       // the session ended without a claim
	EventReply        Event = "reply"              // a person answers or corrects
	EventSpecChanged  Event = "spec_changed"       // trunk has other files for the task than the agent knows
	EventInputGiven   Event = "input_given"        // a person woke the waiting session
	EventConflict     Event = "conflict"           // the candidate no longer merges into trunk
	EventPublishFail  Event = "publish_failed"     // the candidate could not be shown, landed or taken back
	EventFolderGone   Event = "folder_gone"        // the task folder vanished from trunk without a closing line
	EventClosed       Event = "closed_on_main"     // trunk has a closing line for the task
	EventGatesPassed  Event = "gates_passed"       // every required gate and milestone check passed
	EventGatesFailed  Event = "gates_failed"       // one or more required gates or milestone checks failed
	EventGateError    Event = "gate_error"         // a gate or check timed out or could not run
	EventMainBroken   Event = "main_broken"        // every failing gate fails on trunk too, and none was repaired
	EventMainMoved    Event = "main_moved"         // trunk moved to a new commit
	EventGatesChanged Event = "gates_changed"      // a blocking gate applying to the candidate changed on trunk
	EventReviewPassed Event = "review_passed"      // the end review passed with full coverage
	EventFindings     Event = "findings"           // the end review found defects or failed questions
	EventReviewerLost Event = "reviewer_lost"      // the reviewer session ended, hung, or left a question unanswered
	EventApprove      Event = "approve"            // a person approved the candidate or a human condition
	EventPartOnMain   Event = "part_on_main"       // an approved part landed on trunk
)

var events = []Event{
	EventDispatch, EventBranchFound, EventLaunch, EventSessionSeen, EventWorktreeBusy, EventSetupFailed,
	EventLaunchFailed, EventNeedsInput, EventFinish, EventBlock, EventRejected, EventIdle, EventLeaseExpired,
	EventSessionLost, EventReply, EventSpecChanged, EventInputGiven, EventConflict, EventPublishFail, EventFolderGone, EventClosed,
	EventGatesPassed, EventGatesFailed, EventGateError, EventMainBroken, EventMainMoved, EventGatesChanged,
	EventReviewPassed, EventFindings, EventReviewerLost, EventApprove, EventPartOnMain,
}

type (
	guard  = chart.Guard[*step]
	action = chart.Action[*step]
)

// row is one row of the table. It stands for a transition from each of its
// states on each of its events. Rows for one state and event are tried from
// top to bottom.
type row struct {
	// id tells apart the rows of one state and event. It is empty where there
	// is only one.
	id     string
	from   []State
	on     []Event
	guard  guard // absent: always
	to     State // same: the task stays in its state
	effect []action
}

// same as the next state runs the actions of the row alone. A row whose next
// state is its own state does so too. It is no constant, because it is no state.
var same State

func at(s ...State) []State   { return s }
func on(e ...Event) []Event   { return e }
func do(a ...action) []action { return a }
func when(name string, fn func(*step) bool) guard {
	return guard{Name: name, Fn: func(s *step) bool {
		ok := fn(s)
		s.guards[name] = ok
		return ok
	}}
}
func act(name string, fn func(*step)) action { return action{Name: name, Fn: fn} }

var (
	active  = at(Starting, Building, Checking, Reviewing, MergeReady, Blocked)
	notOver = at(Planned, Starting, Building, Checking, Reviewing, MergeReady, Merging, Blocked)
	always  guard
)

// The guards, in the words of the spec. The numbers in them are the default
// limits. A row without a guard is the "else" of the rows above it.
var (
	mayDispatch = when("ready, slot free, harness may start, preflight passes", func(s *step) bool {
		return s.in.Ready && s.f.Slots.Used+s.f.Slots.Waiting < s.in.MaxTasks &&
			s.f.Harnesses.mayStart(s.in.Harness, s.r.Task, s.f)
	})
	proofMatches = when("launched, proof matches this attempt and its session", func(s *step) bool {
		return s.r.Launched && s.r.Proven
	})
	firstLaunch       = when("first", func(s *step) bool { return s.r.Counts.Launches == 0 && !s.in.Interrupted })
	firstOfItsKind    = when("first of its kind", func(s *step) bool { return *s.failures() == 0 && !s.in.Interrupted })
	owesCorrection    = when("a correction is undelivered", func(s *step) bool { return len(s.r.Undelivered()) > 0 })
	underNudgeLimit   = when("under 2 nudges", func(s *step) bool { return s.r.Counts.Nudges < s.f.Limits.Nudges })
	nowAndLaunched    = when("--now, launched", func(s *step) bool { return s.now() && s.r.Launched })
	candidateIsEnough = when("no text, no --fresh, no undelivered correction; blocked in checking, reviewing, merge_ready or merging, and not by a claim", func(s *step) bool {
		return blank(s.in.Text) && !s.in.Fresh && len(s.r.Undelivered()) == 0 &&
			(s.r.BlockedIn == Checking || s.r.BlockedIn == Reviewing || s.r.BlockedIn == MergeReady || s.r.BlockedIn == Merging) &&
			s.r.BlockedBy != EventBlock && s.r.BlockedBy != EventRejected
	})
	blockedInStarting = when("blocked in starting", func(s *step) bool { return s.r.BlockedIn == Starting })
	reviewNeeded      = when("review needed, no current one that passed", func(s *step) bool { return s.in.ReviewNeeded })
	isSwing           = when("a swing between rules", func(s *step) bool { return s.gateDecision().Next == rounds.BlockedBySwing })
	mayRetryGates     = when("no rule at its third failure, under 8 rounds", func(s *step) bool {
		n := s.gateDecision().Next
		return n == rounds.Retry || n == rounds.Redesign
	})
	firstGateError        = when("first gate error", func(s *step) bool { return s.r.Counts.GateErrors == 0 })
	firstReviewerLost     = when("first reviewer lost", func(s *step) bool { return s.r.Counts.ReviewerLosses == 0 })
	cannotResolveConflict = when("the profile may not resolve conflicts", func(s *step) bool { return s.in.NoResolveConflicts })
	mayLand               = when("allowed, holds a lane, proof and attempt current", func(s *step) bool {
		return s.in.Allowed && s.r.Lane && s.in.ProofCurrent
	})
	mayRecheck = when("allowed, holds a lane", func(s *step) bool {
		return s.in.Allowed && s.r.Lane
	})
	mainUnblocksCheck = when("broken main or resolved swing, no undelivered correction", func(s *step) bool {
		return s.mainUnblocks() && len(s.r.Undelivered()) == 0
	})
	mainUnblocksStart = when("broken main or resolved swing, a correction is undelivered", func(s *step) bool {
		return s.mainUnblocks() && len(s.r.Undelivered()) > 0
	})
	specClearsSwing = when("blocked by a swing, one of its checks or questions changed", func(s *step) bool {
		return (s.r.BlockedBy == EventGatesFailed || s.r.BlockedBy == EventFindings) && rounds.Cleared(s.r.Rounds, false, s.in.ChangedRules)
	})
	mayTryAgain = when("no answer from the server, under 8 tries", func(s *step) bool {
		return s.in.NoAnswer && s.r.Counts.Publishes+1 < s.f.Limits.PublishTries
	})
	partLanding = when("a part is landing", func(s *step) bool {
		return s.r.LandingPart != "" && (s.in.WithdrawCondition == "" || s.in.WithdrawCondition != s.r.LandingPart)
	})
	humanConditionClaimed = when("names a human condition, a claim was accepted", func(s *step) bool {
		return s.in.Condition != "" && s.r.Accepted != ""
	})
	closedDone      = when("closed as done", func(s *step) bool { return s.in.Outcome == task.Done })
	closedCancelled = when("closed as cancelled", func(s *step) bool { return s.in.Outcome == task.Cancelled })
)

// table holds the rows of the chart. Rows for one state and event are tried
// from top to bottom.
var table = []row{
	{"ready", at(Planned), on(EventDispatch), mayDispatch, Starting, do(takeSlot, noteSpec)},
	{"", at(Planned), on(EventBranchFound), always, Blocked, do(nameBranch, keepReason)},

	{"", at(Starting), on(EventLaunch), always, same, do(takeSlot, startSession)},
	{"", at(Reviewing), on(EventLaunch), always, same, do(takeSlot, startReview)},
	{"seen", at(Starting), on(EventSessionSeen), proofMatches, Building, nil},
	{"", at(Starting), on(EventWorktreeBusy), always, Blocked, do(keepReason)},
	{"", at(Starting), on(EventSetupFailed), always, Blocked, do(keepReason, stopSession)},
	{"first", at(Starting), on(EventLaunchFailed), firstLaunch, Starting, do(countFailure, askForSession)},
	{"else", at(Starting), on(EventLaunchFailed), always, Blocked, do(keepReason, stopSession)},
	{"", at(Starting, Building), on(EventNeedsInput), always, Blocked, do(keepReason)},

	{"correction", active, on(EventFinish, EventBlock), owesCorrection, Starting, do(acceptClaim, askForSession)},
	{"else", active, on(EventFinish), always, Checking, do(acceptClaim, stopSession, runChecks)},
	{"else", active, on(EventBlock), always, Blocked, do(acceptClaim, keepReason)},
	{"nudge", active, on(EventRejected), underNudgeLimit, Starting, do(consumeClaim, sendNudge, askForSession)},
	{"else", active, on(EventRejected), always, Blocked, do(consumeClaim, keepReason)},

	{"nudge", at(Building), on(EventIdle), underNudgeLimit, Starting, do(sendNudge, askForSession)},
	{"first", at(Building), on(EventLeaseExpired, EventSessionLost), firstOfItsKind, Starting, do(countFailure, askForSession)},
	{"else", at(Building), on(EventIdle, EventLeaseExpired, EventSessionLost), always, Blocked, do(keepReason, stopSession)},

	{"now", at(Starting, Building), on(EventReply), nowAndLaunched, Starting, do(resetCounts, keepText, askForSession)},
	{"now", at(Starting, Building), on(EventSpecChanged), nowAndLaunched, Starting, do(keepChange, askForSession)},
	{"else", at(Starting, Building), on(EventReply), always, same, do(resetCounts, keepText)},
	{"part", at(Checking, Reviewing, Merging), on(EventReply), partLanding, same, do(resetCounts, keepText)},
	{"else", at(Checking, Reviewing), on(EventReply), always, Starting, do(resetCounts, keepText, askForSession)},
	{"", at(MergeReady), on(EventReply), always, Starting, do(resetCounts, keepText, askForSession)},
	{"empty", at(Blocked), on(EventReply), candidateIsEnough, Checking, do(resetCounts, runChecks)},
	{"else", at(Blocked), on(EventReply), always, Starting, do(resetCounts, keepText, askForSession)},

	{"starting", at(Blocked), on(EventInputGiven), blockedInStarting, Starting, do(takeSlot, renewWaits)},
	{"else", at(Blocked), on(EventInputGiven), always, Building, do(takeSlot, renewWaits)},

	{"review", at(Checking), on(EventGatesPassed), reviewNeeded, Reviewing, do(dropChecks)},
	{"else", at(Checking), on(EventGatesPassed), always, MergeReady, do(publishCandidate)},
	{"", at(Checking), on(EventMainBroken), always, Blocked, do(keepReason)},
	{"swing", at(Checking), on(EventGatesFailed), isSwing, Blocked, do(recordRound, keepDecisionReason)},
	{"retry", at(Checking), on(EventGatesFailed), mayRetryGates, Starting, do(recordRound, sendGateReport, askForSession)},
	{"else", at(Checking), on(EventGatesFailed), always, Blocked, do(recordRound, keepDecisionReason)},
	{"first", at(Checking), on(EventGateError), firstGateError, Checking, do(countFailure, runChecks)},
	{"else", at(Checking), on(EventGateError), always, Blocked, do(keepReason)},
	{"", at(Checking), on(EventMainMoved), always, Checking, do(runChecks)},

	{"", at(Reviewing), on(EventReviewPassed), always, MergeReady, do(recordReview, publishCandidate)},
	{"swing", at(Reviewing), on(EventFindings), isSwing, Blocked, do(recordReview, recordRound, keepDecisionReason)},
	{"retry", at(Reviewing), on(EventFindings), mayRetryGates, Starting, do(recordReview, recordRound, sendFindingsReport, askForSession)},
	{"else", at(Reviewing), on(EventFindings), always, Blocked, do(recordReview, recordRound, keepDecisionReason)},
	{"first", at(Reviewing), on(EventReviewerLost), firstReviewerLost, Reviewing, do(countFailure, startReview)},
	{"else", at(Reviewing), on(EventReviewerLost), always, Blocked, do(keepReason)},

	{"blocked", at(Checking, MergeReady), on(EventConflict), cannotResolveConflict, Blocked, do(keepReason)},
	{"else", at(Checking, MergeReady), on(EventConflict), always, Starting, do(askToMerge, askForSession)},
	{"", at(MergeReady), on(EventGatesChanged), always, Checking, do(runChecks)},
	{"", at(MergeReady), on(EventApprove), always, same, do(recordApproval)},
	{"part", at(Starting, Building, Checking, Reviewing, Merging, Blocked), on(EventApprove), humanConditionClaimed, same, do(recordApproval)},
	{"land", at(MergeReady), on(EventComplete), mayLand, Merging, do(handOver)},
	{"recheck", at(MergeReady), on(EventComplete), mayRecheck, Checking, do(runChecks)},
	{"again", at(Checking, MergeReady), on(EventPublishFail), mayTryAgain, same, do(countFailure, waitForServer)},
	{"again", at(Merging), on(EventPublishFail), mayTryAgain, MergeReady, do(countFailure, backoffLanding)},
	{"else", at(Checking, MergeReady, Merging), on(EventPublishFail), always, Blocked, do(keepReason, retryWithdrawal)},
	{"correction", at(Merging), on(EventPartOnMain), owesCorrection, Starting, do(recordPartLanded, askForSession)},
	{"else", at(Merging), on(EventPartOnMain), always, MergeReady, do(recordPartLanded)},
	{"", at(Merging), on(EventMainMoved), always, Checking, do(runChecks)},

	{"check", at(Blocked), on(EventMainMoved), mainUnblocksCheck, Checking, do(clearSwingRounds, runChecks)},
	{"correction", at(Blocked), on(EventMainMoved), mainUnblocksStart, Starting, do(clearSwingRounds, askForSession)},

	{"else", at(Starting, Building), on(EventSpecChanged), always, same, do(keepChange)},
	{"swing", at(Blocked), on(EventSpecChanged), specClearsSwing, Starting, do(clearSwingRounds, keepChange, askForSession)},
	{"else", at(Blocked), on(EventSpecChanged), always, same, do(keepChange)},
	{"", at(Checking, Reviewing, MergeReady), on(EventSpecChanged), always, Starting, do(keepChange, askForSession)},

	{"", at(Starting, Building, Checking, Reviewing, MergeReady), on(EventFolderGone), always, Blocked, do(keepReason, stopSession)},

	{"done", notOver, on(EventClosed), closedDone, Done, nil},
	{"cancelled", notOver, on(EventClosed), closedCancelled, Cancelled, nil},
}

// ignored holds, for each state, the events that it leaves alone, and those
// whose last row has a guard. A change with such an event is dropped and
// logged with the reason.
var ignored = map[State]map[Event]string{
	Planned: {
		EventDispatch:     "the task waits in the graph until it is ready, a slot is free and its harness starts sessions",
		EventLaunch:       "no session was asked for",
		EventSessionSeen:  "no session was asked for",
		EventWorktreeBusy: "nothing runs that could find a busy worktree",
		EventSetupFailed:  "no setup command runs",
		EventLaunchFailed: "no session was asked for",
		EventNeedsInput:   "the task has no session",
		EventFinish:       "the task has no session whose claim could count",
		EventBlock:        "the task has no session whose claim could count",
		EventRejected:     "the task has no session whose claim could count",
		EventIdle:         "the task has no session",
		EventLeaseExpired: "the task has no lease",
		EventSessionLost:  "the task has no session",
		EventSpecChanged:  "no agent knows the old files, and the first session reads the new ones",
		EventInputGiven:   "the task has no session",
		EventConflict:     "the task has no candidate",
		EventPublishFail:  "the task has no candidate",
		EventFolderGone:   "a planned task without a folder is not on trunk",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "no gates run for a planned task",
		EventGatesFailed:  "no gates run for a planned task",
		EventGateError:    "no gates run for a planned task",
		EventMainBroken:   "no gates run for a planned task",
		EventMainMoved:    "the task has no candidate yet",
		EventGatesChanged: "the task has no candidate yet",
		EventReviewPassed: "no review runs for a planned task",
		EventFindings:     "no review runs for a planned task",
		EventReviewerLost: "no review runs for a planned task",
		EventPartOnMain:   "no part is landing for a planned task",
	},
	Starting: {
		EventDispatch:     "the task was dispatched",
		EventBranchFound:  "the record knows the branch",
		EventSessionSeen:  "the attempt has no accepted hook proof yet",
		EventIdle:         "before its hook proof a session counts as not started, and launch_failed ends that wait",
		EventLeaseExpired: "the wait for the hook proof is shorter than any lease and ends with launch_failed",
		EventSessionLost:  "a session that ends before its hook proof is a failed launch",
		EventInputGiven:   "the task does not wait for a person",
		EventConflict:     "the candidate was given up when the task went back to work",
		EventPublishFail:  "a withdrawal that fails is tried again until it succeeds, and no next candidate waits for it",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the gates were stopped when the task went back to work",
		EventGatesFailed:  "the gates were stopped when the task went back to work",
		EventGateError:    "the gates were stopped when the task went back to work",
		EventMainBroken:   "the gates were stopped when the task went back to work",
		EventMainMoved:    "the next session or candidate will read the new trunk",
		EventGatesChanged: "the task has no candidate yet",
		EventReviewPassed: "the review was stopped when the task went back to work",
		EventFindings:     "the review was stopped when the task went back to work",
		EventReviewerLost: "the review was stopped when the task went back to work",
		EventPartOnMain:   "no part is landing while starting",
	},
	Building: {
		EventDispatch:     "the task was dispatched",
		EventBranchFound:  "the record knows the branch",
		EventLaunch:       "a session works",
		EventSessionSeen:  "the hook proof was accepted before",
		EventWorktreeBusy: "no launch runs that could find a busy worktree",
		EventSetupFailed:  "the setup ended before the session started",
		EventLaunchFailed: "the launch succeeded",
		EventInputGiven:   "the session already works",
		EventConflict:     "the candidate was given up when the task went back to work",
		EventPublishFail:  "a withdrawal that fails is tried again until it succeeds, and no next candidate waits for it",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the gates run only after the session finishes",
		EventGatesFailed:  "the gates run only after the session finishes",
		EventGateError:    "the gates run only after the session finishes",
		EventMainBroken:   "the gates run only after the session finishes",
		EventMainMoved:    "the builder works on its branch; candidates meet trunk later",
		EventGatesChanged: "gates are checked after the session finishes",
		EventReviewPassed: "the review runs only after gates pass",
		EventFindings:     "the review runs only after gates pass",
		EventReviewerLost: "the review runs only after gates pass",
		EventPartOnMain:   "no part is landing while building",
	},
	Checking: {
		EventDispatch:     "the task was dispatched",
		EventBranchFound:  "the record knows the branch",
		EventLaunch:       "the work is finished, so no session was asked for",
		EventSessionSeen:  "the work is finished; a new claim of the session counts by itself",
		EventWorktreeBusy: "no launch runs that could find a busy worktree",
		EventSetupFailed:  "no setup command runs",
		EventLaunchFailed: "no session was asked for",
		EventNeedsInput:   "the session is being stopped, because its claim was accepted",
		EventIdle:         "the session made its claim",
		EventLeaseExpired: "the session made its claim, so its lease is over",
		EventSessionLost:  "the session is being stopped, because its claim was accepted",
		EventInputGiven:   "the session is being stopped, because its claim was accepted",
		EventGatesChanged: "trunk moved or the current check run already reads the new gates",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventReviewPassed: "the review runs only after gates pass",
		EventFindings:     "the review runs only after gates pass",
		EventReviewerLost: "the review runs only after gates pass",
		EventPartOnMain:   "no part is being pushed while checking",
	},
	Reviewing: {
		EventDispatch:     "the task was dispatched",
		EventBranchFound:  "the record knows the branch",
		EventSessionSeen:  "the reviewer manages its own session",
		EventWorktreeBusy: "the reviewer runs in its own clean worktree",
		EventSetupFailed:  "no setup command runs for the reviewer",
		EventLaunchFailed: "a reviewer that fails to start reports reviewer_lost",
		EventNeedsInput:   "a reviewer that asks for input reports reviewer_lost",
		EventIdle:         "the builder session made its claim",
		EventLeaseExpired: "the builder session made its claim",
		EventSessionLost:  "a reviewer that ends early reports reviewer_lost",
		EventInputGiven:   "the task does not wait for a person",
		EventConflict:     "merge_ready checks conflicts after review",
		EventPublishFail:  "a withdrawal that fails is tried again until it succeeds",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the gates already passed",
		EventGatesFailed:  "the gates already passed",
		EventGateError:    "the gates already passed",
		EventMainBroken:   "the gates already passed",
		EventMainMoved:    "the review key is independent of unrelated trunk moves; merge_ready checks conflicts",
		EventGatesChanged: "merge_ready sees any blocking gate change after review finishes",
		EventPartOnMain:   "no part is being pushed while reviewing",
	},
	MergeReady: {
		EventDispatch:     "the task was dispatched",
		EventBranchFound:  "the record knows the branch",
		EventLaunch:       "the work is finished, so no session was asked for",
		EventSessionSeen:  "the work is finished; a new claim of the session counts by itself",
		EventWorktreeBusy: "no launch runs that could find a busy worktree",
		EventSetupFailed:  "no setup command runs",
		EventLaunchFailed: "no session was asked for",
		EventNeedsInput:   "the session is being stopped, because its claim was accepted",
		EventIdle:         "the session made its claim",
		EventLeaseExpired: "the session made its claim, so its lease is over",
		EventSessionLost:  "the session is being stopped, because its claim was accepted",
		EventInputGiven:   "the session is being stopped, because its claim was accepted",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the gates already passed",
		EventGatesFailed:  "the gates already passed",
		EventGateError:    "the gates already passed",
		EventMainBroken:   "the gates already passed",
		EventMainMoved:    "a candidate stays valid unless it conflicts or a blocking gate changed",
		EventReviewPassed: "the review already passed",
		EventFindings:     "the review already passed",
		EventReviewerLost: "no review runs in merge_ready",
		EventPartOnMain:   "no part is being pushed in merge_ready",
	},
	Merging: {
		EventDispatch:     "the task is landing",
		EventBranchFound:  "the record knows the branch",
		EventLaunch:       "the candidate is being pushed to trunk",
		EventSessionSeen:  "the candidate is being pushed to trunk",
		EventWorktreeBusy: "no launch runs while landing",
		EventSetupFailed:  "no setup command runs while landing",
		EventLaunchFailed: "no session was asked for while landing",
		EventNeedsInput:   "no session works while landing",
		EventFinish:       "the claim comes too late while landing, and cleanup keeps the worktree",
		EventBlock:        "the claim comes too late while landing",
		EventRejected:     "the claim comes too late while landing",
		EventIdle:         "no session works while landing",
		EventLeaseExpired: "no session works while landing",
		EventSessionLost:  "no session works while landing",
		EventSpecChanged:  "the candidate is already being pushed to trunk",
		EventInputGiven:   "the task does not wait for a person",
		EventConflict:     "a push rejection because trunk moved reports main_moved",
		EventFolderGone:   "trunk will show whether the push landed",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the gates already passed",
		EventGatesFailed:  "the gates already passed",
		EventGateError:    "the gates already passed",
		EventMainBroken:   "the gates already passed",
		EventGatesChanged: "a push rejection because trunk moved reports main_moved",
		EventReviewPassed: "the review already passed",
		EventFindings:     "the review already passed",
		EventReviewerLost: "no review runs while landing",
	},
	Blocked: {
		EventDispatch:     "the task was dispatched, or a branch was found instead",
		EventBranchFound:  "the record knows the branch",
		EventLaunch:       "the task waits for a person before the next session",
		EventSessionSeen:  "the hook proof is noted, and the task goes on when a person answers",
		EventWorktreeBusy: "no launch runs that could find a busy worktree",
		EventSetupFailed:  "no setup command runs",
		EventLaunchFailed: "no session was asked for",
		EventNeedsInput:   "the task already waits for a person",
		EventIdle:         "the session may wait for its person",
		EventLeaseExpired: "the wait for a person has no limit",
		EventSessionLost:  "a reply resumes the session, also one that has ended",
		EventConflict:     "the candidate was given up when the task was blocked",
		EventPublishFail:  "a withdrawal that fails is tried again until it succeeds, and no next candidate waits for it",
		EventFolderGone:   "the task is already blocked",
		EventClosed:       "the closing line has an outcome that this version does not know",
		EventGatesPassed:  "the task is blocked and runs no gates",
		EventGatesFailed:  "the task is blocked and runs no gates",
		EventGateError:    "the task is blocked and runs no gates",
		EventMainBroken:   "the task is already blocked",
		EventMainMoved:    "the task waits for a person, not for trunk or a clashing gate change",
		EventGatesChanged: "the task has no candidate waiting to merge",
		EventReviewPassed: "the task is blocked and runs no review",
		EventFindings:     "the task is blocked and runs no review",
		EventReviewerLost: "the task is blocked and runs no review",
		EventPartOnMain:   "the task is blocked and no part is landing",
	},
	Done:      over,
	Cancelled: over,
}

// over holds what a closed task leaves alone, which is everything.
var over = map[Event]string{
	EventDispatch:     "a closed task starts again only after its record is dropped",
	EventBranchFound:  "the cleanup deals with the branch",
	EventLaunch:       "a closed task gets no session",
	EventSessionSeen:  "the cleanup ends every session of the worktree",
	EventWorktreeBusy: "the cleanup reports a session that does not end",
	EventSetupFailed:  "the result of the setup no longer matters",
	EventLaunchFailed: "a closed task gets no session",
	EventNeedsInput:   "the cleanup ends every session of the worktree",
	EventFinish:       "the claim comes too late, and the cleanup keeps the commits after the landed one",
	EventBlock:        "the claim comes too late",
	EventRejected:     "the claim comes too late",
	EventIdle:         "the cleanup ends every session of the worktree",
	EventLeaseExpired: "the cleanup ends every session of the worktree",
	EventSessionLost:  "the session is no longer needed",
	EventSpecChanged:  "the task has no files on trunk any more",
	EventInputGiven:   "the cleanup ends every session of the worktree",
	EventConflict:     "the candidate has landed or was given up",
	EventPublishFail:  "the cleanup withdraws the candidate and reports what it cannot do",
	EventFolderGone:   "the task is closed",
	EventClosed:       "the task is closed",
	EventGatesPassed:  "the task is closed",
	EventGatesFailed:  "the task is closed",
	EventGateError:    "the task is closed",
	EventMainBroken:   "the task is closed",
	EventMainMoved:    "the task is closed",
	EventGatesChanged: "the task is closed",
	EventReviewPassed: "the task is closed",
	EventFindings:     "the task is closed",
	EventReviewerLost: "the task is closed",
	EventPartOnMain:   "the task is closed",
}

// refused holds the events of persons that a state does not take. The person
// gets the refusal of the command table, so these never pass in silence.
var refused = map[State][]Event{
	Planned:   {EventReply, EventApprove},
	Starting:  {EventApprove},
	Building:  {EventApprove},
	Checking:  {EventApprove},
	Reviewing: {EventApprove},
	Merging:   {EventReply, EventApprove},
	Blocked:   {EventApprove},
	Done:      {EventReply, EventApprove},
	Cancelled: {EventReply, EventApprove},
}

const root = "task"

func stateID(s State) string { return root + "." + string(s) }

func stateOf(id string) State { return State(strings.TrimPrefix(id, root+".")) }

// taskChart is the chart of one task with the given rows.
func taskChart(table []row) chart.Spec[*step] {
	var c chart.Spec[*step]
	c.AddState(chart.State[*step]{ID: root, Kind: chart.Compound, Initial: stateID(Planned)})
	for _, s := range states {
		kind := chart.Atomic
		if s.Final() {
			kind = chart.Final
		}
		c.AddState(chart.State[*step]{ID: stateID(s), Parent: root, Kind: kind, Entry: entry[s], Exit: exit[s]})
	}
	for _, e := range events {
		c.Events = append(c.Events, string(e))
	}
	for _, r := range table {
		for _, from := range r.from {
			for _, ev := range r.on {
				c.AddTransition(r.transition(from, ev))
			}
		}
	}
	for s, reasons := range ignored {
		for ev := range reasons {
			c.Ignore(stateID(s), string(ev))
		}
	}
	for s, evs := range refused {
		for _, ev := range evs {
			c.Ignore(stateID(s), string(ev))
		}
	}
	return c
}

func (r row) transition(from State, ev Event) chart.Transition[*step] {
	to := r.to
	if to == same {
		to = from
	}
	evName := string(ev)
	if evName == "" {
		evName = "completion"
	}
	id := string(from) + "/" + evName
	if r.id != "" {
		id += "/" + r.id
	}
	return chart.Transition[*step]{
		ID: id, Source: stateID(from), Event: string(ev), Target: stateID(to),
		Guard: r.guard, Actions: r.effect, Internal: to == from,
	}
}

var machine = newMachine(taskChart(table))

func newMachine(c chart.Spec[*step]) *chart.Machine[*step] {
	m, err := chart.New(c)
	if err != nil {
		panic(err)
	}
	return m
}

// hasRow reports whether some row can take the event in the state.
func hasRow(s State, ev Event) bool {
	return slices.ContainsFunc(table, func(r row) bool {
		return slices.Contains(r.from, s) && slices.Contains(r.on, ev)
	})
}

// ChartD2 draws the chart.
func ChartD2() string { return chart.D2(taskChart(table)) }
