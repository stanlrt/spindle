package lifecycle

import (
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/task"
)

// Event is something that happens to a task.
type Event string

// The events of the chart. Reply is the only one that a person sends directly.
const (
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
	EventPublishFail  Event = "publish_failed"     // the candidate could not be shown or taken back
	EventFolderGone   Event = "folder_gone"        // the task folder vanished from trunk without a closing line
	EventClosed       Event = "closed_on_main"     // trunk has a closing line for the task
)

var events = []Event{
	EventDispatch, EventBranchFound, EventLaunch, EventSessionSeen, EventWorktreeBusy, EventSetupFailed,
	EventLaunchFailed, EventNeedsInput, EventFinish, EventBlock, EventRejected, EventIdle, EventLeaseExpired,
	EventSessionLost, EventReply, EventSpecChanged, EventInputGiven, EventConflict, EventPublishFail, EventFolderGone, EventClosed,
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
	active  = at(Starting, Building, MergeReady, Blocked)
	notOver = at(Planned, Starting, Building, MergeReady, Blocked)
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
	candidateIsEnough = when("no text, no --fresh, no undelivered correction; blocked in merge_ready, and not by a claim", func(s *step) bool {
		return blank(s.in.Text) && !s.in.Fresh && len(s.r.Undelivered()) == 0 &&
			s.r.BlockedIn == MergeReady && s.r.BlockedBy != EventBlock && s.r.BlockedBy != EventRejected
	})
	blockedInStarting = when("blocked in starting", func(s *step) bool { return s.r.BlockedIn == Starting })
	mayTryAgain       = when("no answer from the server, under 8 tries", func(s *step) bool {
		return s.in.NoAnswer && s.r.Counts.Publishes+1 < s.f.Limits.PublishTries
	})
	closedDone      = when("closed as done", func(s *step) bool { return s.in.Outcome == task.Done })
	closedCancelled = when("closed as cancelled", func(s *step) bool { return s.in.Outcome == task.Cancelled })
)

// table holds the rows of the first version. Rows for one state and event are
// tried from top to bottom.
var table = []row{
	{"ready", at(Planned), on(EventDispatch), mayDispatch, Starting, do(takeSlot, noteSpec)},
	{"", at(Planned), on(EventBranchFound), always, Blocked, do(nameBranch, keepReason)},

	{"", at(Starting), on(EventLaunch), always, same, do(takeSlot, startSession)},
	{"seen", at(Starting), on(EventSessionSeen), proofMatches, Building, nil},
	{"", at(Starting), on(EventWorktreeBusy), always, Blocked, do(keepReason)},
	{"", at(Starting), on(EventSetupFailed), always, Blocked, do(keepReason, stopSession)},
	{"first", at(Starting), on(EventLaunchFailed), firstLaunch, Starting, do(countFailure, askForSession)},
	{"else", at(Starting), on(EventLaunchFailed), always, Blocked, do(keepReason, stopSession)},
	{"", at(Starting, Building), on(EventNeedsInput), always, Blocked, do(keepReason)},

	{"correction", active, on(EventFinish, EventBlock), owesCorrection, Starting, do(acceptClaim, askForSession)},
	{"else", active, on(EventFinish), always, MergeReady, do(acceptClaim, stopSession, newCandidate)},
	{"else", active, on(EventBlock), always, Blocked, do(acceptClaim, keepReason)},
	{"nudge", active, on(EventRejected), underNudgeLimit, Starting, do(consumeClaim, sendNudge, askForSession)},
	{"else", active, on(EventRejected), always, Blocked, do(consumeClaim, keepReason)},

	{"nudge", at(Building), on(EventIdle), underNudgeLimit, Starting, do(sendNudge, askForSession)},
	{"first", at(Building), on(EventLeaseExpired, EventSessionLost), firstOfItsKind, Starting, do(countFailure, askForSession)},
	{"else", at(Building), on(EventIdle, EventLeaseExpired, EventSessionLost), always, Blocked, do(keepReason, stopSession)},

	{"now", at(Starting, Building), on(EventReply), nowAndLaunched, Starting, do(resetCounts, keepText, askForSession)},
	{"now", at(Starting, Building), on(EventSpecChanged), nowAndLaunched, Starting, do(keepChange, askForSession)},
	{"else", at(Starting, Building), on(EventReply), always, same, do(resetCounts, keepText)},
	{"", at(MergeReady), on(EventReply), always, Starting, do(resetCounts, keepText, askForSession)},
	{"empty", at(Blocked), on(EventReply), candidateIsEnough, MergeReady, do(resetCounts, newCandidate)},
	{"else", at(Blocked), on(EventReply), always, Starting, do(resetCounts, keepText, askForSession)},

	{"starting", at(Blocked), on(EventInputGiven), blockedInStarting, Starting, do(takeSlot, renewWaits)},
	{"else", at(Blocked), on(EventInputGiven), always, Building, do(takeSlot, renewWaits)},

	{"", at(MergeReady), on(EventConflict), always, Starting, do(askToMerge, askForSession)},
	{"again", at(MergeReady), on(EventPublishFail), mayTryAgain, same, do(countFailure, waitForServer)},
	{"else", at(MergeReady), on(EventPublishFail), always, Blocked, do(keepReason, retryWithdrawal)},

	{"else", at(Starting, Building), on(EventSpecChanged), always, same, do(keepChange)},
	{"", at(Blocked), on(EventSpecChanged), always, same, do(keepChange)},
	{"", at(MergeReady), on(EventSpecChanged), always, Starting, do(keepChange, askForSession)},

	{"", at(Starting, Building, MergeReady), on(EventFolderGone), always, Blocked, do(keepReason, stopSession)},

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
}

// refused holds the events of persons that a state does not take. The person
// gets the refusal of the command table, so these never pass in silence.
var refused = map[State][]Event{
	Planned:   {EventReply},
	Done:      {EventReply},
	Cancelled: {EventReply},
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
	id := string(from) + "/" + string(ev)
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
