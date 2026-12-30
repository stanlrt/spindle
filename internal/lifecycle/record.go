// Package lifecycle moves one task from its first session to its end. Apply is
// pure: it takes a record, facts and one change, and returns the new record
// and the effects that it asks for. Only the Store touches files.
//
// The dispatcher, which calls this package, has these duties:
//
//   - Before it applies a Proof for a record whose Session.ID is empty, it
//     writes the session id into attempt.json of the worktree. See Proof.
//   - It keeps in memory the number of each launch run that it has begun, and
//     gives it to Timeout. A new process knows none, and repeats the launch.
//   - When Begin of a launch or Launched is dropped, it ends that run.
//   - It shows Result.SetAside to the user, and Store.SetAside in the status.
package lifecycle

import (
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
)

// schema is the number of the record format. New states and fields keep it, or
// an update would strand running tasks.
const schema = 1

// State is the state of a task.
type State string

// The states of a task.
const (
	Planned    State = "planned"     // waits in the graph, has no run record
	Starting   State = "starting"    // waits for a slot, the harness or the hook proof
	Building   State = "building"    // a session works
	Checking   State = "checking"    // the candidate is built, its gates and checks run
	MergeReady State = "merge_ready" // the candidate waits for a person
	Blocked    State = "blocked"     // has a reason, and waits for a person or trunk
	Done       State = "done"        // read from trunk
	Cancelled  State = "cancelled"   // read from trunk
)

var states = []State{Planned, Starting, Building, Checking, MergeReady, Blocked, Done, Cancelled}

// Final reports whether nothing leaves the state.
func (s State) Final() bool { return s == Done || s == Cancelled }

// Record is what the store knows about one task.
type Record struct {
	Schema int    `json:"schema"`
	Task   string `json:"task"`
	State  State  `json:"state"`
	// Step numbers the changes of the record. The log names it too.
	Step int `json:"step,omitempty"`

	// Reason says why the task is blocked, in words for a person. BlockedBy is
	// the event that blocked it, BlockedIn the state in which it came, and
	// BlockedCommit the trunk commit at which it was blocked (for main_broken
	// and swing auto-unblock across restarts).
	Reason        string `json:"reason,omitempty"`
	BlockedBy     Event  `json:"blocked_by,omitempty"`
	BlockedIn     State  `json:"blocked_in,omitempty"`
	BlockedCommit string `json:"blocked_commit,omitempty"`

	// Slot tells whether the task counts against max_tasks.
	Slot bool `json:"slot,omitempty"`
	// Refusal is why Prepare refused the last launch.
	Refusal Refused `json:"refusal,omitzero"`

	// Harness runs the next session or the present one.
	Harness string `json:"harness,omitempty"`
	// Attempt numbers the launches and resumes. With Nonce it is the claim
	// number.
	Attempt int    `json:"attempt,omitempty"`
	Nonce   string `json:"nonce,omitempty"`
	// Launched is false from the moment a new session is asked for until its
	// attempt is written into the worktree. LaunchedAt is that moment. It stays
	// while the next session is only asked for, because the claims of the
	// previous one still count.
	Launched   bool      `json:"launched,omitempty"`
	LaunchedAt time.Time `json:"launched_at,omitzero"`
	// ProofBy ends the wait for the harness to report the session of the
	// attempt, and from then on the wait for its hook proof.
	ProofBy time.Time `json:"proof_by,omitzero"`
	// Proven is set once the hook proof of the attempt was accepted.
	Proven bool `json:"proven,omitempty"`
	// Session is the session of the attempt. Its id is empty until the harness
	// reported it, or until a hook proof told it.
	Session Session `json:"session,omitzero"`
	// Resume is the session that the next launch resumes. Without one it starts
	// afresh. The next hook proof clears it.
	Resume Session `json:"resume,omitzero"`
	Lease  Lease   `json:"lease,omitzero"`

	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	Setup    Setup  `json:"setup,omitzero"`
	// Head is the last commit that was seen on the branch.
	Head string `json:"head,omitempty"`

	// Told holds the files that the agent was told about, or will be with the
	// messages below. Wish holds the files that `task add --now` writes to
	// trunk; when trunk has them, the change does not wait for a claim.
	Told Blobs `json:"told,omitzero"`
	Wish Blobs `json:"wish,omitzero"`

	// Accepted is the commit of the last accepted finish claim, LastClaim the
	// id of the last claim that was dealt with.
	Accepted  string         `json:"accepted,omitempty"`
	LastClaim string         `json:"last_claim,omitempty"`
	Candidate *Candidate     `json:"candidate,omitempty"`
	Counts    Counts         `json:"counts,omitzero"`
	Rounds    []rounds.Round `json:"rounds,omitempty"`

	// Corrections holds every correction since the task started, because a
	// fresh session gets them all. Notes holds the other undelivered messages.
	Corrections []Message `json:"corrections,omitempty"`
	Notes       []Message `json:"notes,omitempty"`

	// Kept says what the cleanup had to leave behind.
	Kept string `json:"kept,omitempty"`

	// Effects lists what was asked for and is not confirmed. Runs is the number
	// of the last run of an effect.
	Effects []Effect `json:"effects,omitempty"`
	Runs    int      `json:"runs,omitempty"`
}

// Session names a session of a harness.
type Session struct {
	Harness string `json:"harness,omitempty"`
	ID      string `json:"id,omitempty"`
}

// Lease ends when a session shows no progress for its length.
type Lease struct {
	Length  time.Duration `json:"length,omitempty"`
	Renewed time.Time     `json:"renewed,omitzero"`
	Ends    time.Time     `json:"ends,omitzero"`
}

// Setup is the setup command of the worktree.
type Setup struct {
	// Group is the process group of the command.
	Group int `json:"group,omitempty"`
	// Ended tells whether Exit is known.
	Ended bool `json:"ended,omitempty"`
	Exit  int  `json:"exit,omitempty"`
}

// Blobs are the git objects of the files of a task on trunk.
type Blobs struct {
	Task string `json:"task,omitempty"`
	Spec string `json:"spec,omitempty"`
	// Checks is the git object of the folder checks/.
	Checks string `json:"checks,omitempty"`
}

// Candidate is a commit on top of trunk that holds the finished work.
type Candidate struct {
	Commit  string `json:"commit"`
	Base    string `json:"base"`
	Attempt int    `json:"attempt"`
	// Ref is what a person opens to see it. Empty: not known to be published.
	Ref string `json:"ref,omitempty"`
	// PublishedAt is when Publish returned and Ref was recorded.
	PublishedAt time.Time `json:"published_at,omitzero"`
}

// Counts are kept per task. Any reply resets them, and so does an accepted
// claim.
type Counts struct {
	Launches   int `json:"launches,omitempty"` // failed ones
	Nudges     int `json:"nudges,omitempty"`   // rejected claims included
	Losses     int `json:"losses,omitempty"`
	Leases     int `json:"leases,omitempty"`
	Publishes  int `json:"publishes,omitempty"`   // tries without an answer
	GateErrors int `json:"gate_errors,omitempty"` // gates or checks that could not run
	// Interrupted counts the runs of launches in a row that left no report. A
	// hook proof resets it too.
	Interrupted int `json:"interrupted,omitempty"`
}

// MessageKind says where a message for the agent comes from.
type MessageKind string

// The kinds of messages. The first two are corrections.
const (
	FromReply    MessageKind = "reply"
	SpecChanged  MessageKind = "spec"
	Nudge        MessageKind = "nudge"
	ClaimRefused MessageKind = "claim refused"
	MergeTrunk   MessageKind = "merge trunk"
	GateReport   MessageKind = "gate report"
	GoOn         MessageKind = "go on" // never recorded, see Messages
)

// Message is a text for the agent.
type Message struct {
	Kind MessageKind `json:"kind"`
	Text string      `json:"text,omitempty"`
	At   time.Time   `json:"at"`
	// Attempt is the last one that was started with the message, or 0.
	Attempt int `json:"attempt,omitempty"`
	// Repeated is set when an earlier attempt may have delivered it too.
	Repeated bool `json:"repeated,omitempty"`
	// Delivered is set when the hook proof of that attempt was accepted.
	Delivered bool `json:"delivered,omitempty"`
}

// Undelivered returns the corrections that no agent has seen for sure.
func (r Record) Undelivered() []Message {
	return slices.DeleteFunc(slices.Clone(r.Corrections), func(m Message) bool { return m.Delivered })
}

// Messages returns what the present attempt was started with. A fresh session
// gets every correction so far. A resumed one always gets something, or it
// would not go on.
func (r Record) Messages() []Message {
	fresh := r.Resume == Session{}
	var out []Message
	for _, m := range slices.Concat(r.Corrections, r.Notes) {
		if m.Attempt == r.Attempt && !m.Delivered || fresh && m.Delivered {
			out = append(out, m)
		}
	}
	if len(out) == 0 && !fresh {
		out = append(out, Message{Kind: GoOn, Text: "go on", At: r.LaunchedAt})
	}
	return out
}

// WaitsForPerson reports whether the task covers only its changed files in the
// graph, because it can wait for any time.
func (r Record) WaitsForPerson() bool { return r.State == Blocked || r.State == MergeReady }

// Running reports whether the task is in progress in the graph.
func (r Record) Running() bool { return r.State != Planned && !r.State.Final() }

// Timeout returns the event of the wait that is over at now, or "". run is the
// last launch run of the task that this process has begun, 0 without one. A
// launch that another process left open has no limit: it was interrupted, which
// is no failure of the harness, and it is still due, so it is repeated.
func (r Record) Timeout(now time.Time, run int) Event {
	switch {
	case !r.Launched || r.effect(Launch) >= 0 && !r.current(Launch, run):
		return ""
	case r.State == Starting && !r.Proven && !now.Before(r.ProofBy):
		return EventLaunchFailed
	case r.State == Building && !now.Before(r.Lease.Ends):
		return EventLeaseExpired
	}
	return ""
}

func (r Record) clone() Record {
	r.Corrections = slices.Clone(r.Corrections)
	r.Notes = slices.Clone(r.Notes)
	r.Effects = slices.Clone(r.Effects)
	if len(r.Rounds) > 0 {
		rs := make([]rounds.Round, len(r.Rounds))
		for i, rd := range r.Rounds {
			rs[i] = slices.Clone(rd)
		}
		r.Rounds = rs
	}
	if r.Candidate != nil {
		c := *r.Candidate
		r.Candidate = &c
	}
	return r
}

// newRecord is a task that has no record yet.
func newRecord(id string) Record { return Record{Schema: schema, Task: id, State: Planned} }

func (l *Lease) renew(now time.Time) {
	l.Renewed, l.Ends = now, now.Add(l.Length)
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }
