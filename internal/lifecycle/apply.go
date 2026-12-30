package lifecycle

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
)

// Facts is what a change needs to know beside the record.
type Facts struct {
	Now       time.Time
	Limits    Limits
	Harnesses Harnesses
	Slots     Slots
	LanesUsed int
}

// Change is one thing that happened to a task: an Input for the chart, a
// command of a person, or the progress of an effect.
type Change interface {
	apply(*step) error
}

// Result is what a change leads to.
type Result struct {
	Record    Record
	From      State
	PrevStep  int
	Harnesses Harnesses
	// Effects lists what the change asks for. The record names each of them
	// until it is confirmed.
	Effects []Effect
	// Row is the id of the row that fired, if the change is an event.
	Row string
	// Guards holds each guard that was asked, with its answer.
	Guards map[string]bool
	// Dropped says why the change does not count. The record is then as before,
	// except that an outdated claim is marked as dealt with, that a launch on a
	// stopped harness is taken back, and that the first files are noted.
	Dropped string
	// Remove is set when nothing needs the record any more.
	Remove bool
	// SetAside is the file that keeps the old record, if a reply replaced one
	// that cannot be read. The user must hear of it.
	SetAside string
}

// dropped is why a change does not count.
type dropped string

func (d dropped) Error() string { return string(d) }

func drop(format string, args ...any) error { return dropped(fmt.Sprintf(format, args...)) }

// errRemove ends a change after which nothing needs the record.
var errRemove = errors.New("the record is no longer needed")

// Apply is pure. Its error is a *Refusal when a person asks for something that
// the task does not allow now.
func Apply(r Record, f Facts, c Change) (Result, error) {
	rec := r.clone()
	s := &step{r: &rec, f: f, from: r.State, guards: map[string]bool{}}
	err := c.apply(s)
	res := Result{Record: rec, From: r.State, PrevStep: r.Step, Harnesses: s.f.Harnesses, Effects: s.asked, Row: s.row, Guards: s.guards}
	var d dropped
	switch {
	case errors.Is(err, errRemove):
		res.Remove = true
	case errors.As(err, &d):
		res.Dropped = string(d)
	case err != nil:
		return Result{Record: r, Harnesses: f.Harnesses, Guards: s.guards}, err
	}
	return res, nil
}

// Claim is what a session left in its worktree.
type Claim struct {
	ID      string `json:"id"`
	Nonce   string `json:"nonce"`
	Session string `json:"session"`
	Commit  string `json:"commit,omitempty"`
}

// Input is an event with what was seen. A field that the event does not name
// is left empty.
type Input struct {
	Event Event `json:"event"`
	// Text is the detail for the person or the agent: the question, the end of
	// an output, the reason of a refusal, what changed.
	Text string `json:"text,omitempty"`

	// Run is the run of the effect that reports the event.
	Run int `json:"run,omitempty"`
	// Attempt is the one whose session was seen. A report about an older one
	// does not count.
	Attempt int `json:"attempt,omitempty"`
	// Commit is the published candidate that was seen, when no run reports.
	Commit string `json:"commit,omitempty"`
	// Claim belongs to finish_claimed, block_claimed and claim_rejected.
	Claim Claim `json:"claim,omitzero"`

	// Ready, MaxTasks, Harness and Blobs belong to dispatch. The caller has
	// asked Preflight and Prepare, and sends LaunchRefused when one refuses.
	Ready    bool   `json:"ready,omitempty"`
	MaxTasks int    `json:"max_tasks,omitempty"` // launch too
	Harness  string `json:"harness,omitempty"`   // launch and branch_found too
	Blobs    Blobs  `json:"blobs,omitzero"`      // branch_found and spec_changed too

	// Branch and Worktree belong to branch_found.
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	// NoPrompt belongs to needs_input: the harness names no question, as with
	// an expired login.
	NoPrompt bool `json:"no_prompt,omitempty"`
	// Interrupted belongs to launch_failed: no harness failed, but serve ended
	// during each try. Only Begin sets it.
	Interrupted bool `json:"interrupted,omitempty"`
	// NoAnswer belongs to publish_failed: a later try may succeed.
	NoAnswer bool `json:"no_answer,omitempty"`
	// Outcome belongs to closed_on_main.
	Outcome task.Outcome `json:"outcome,omitempty"`
	// Fresh and Now belong to reply.
	Fresh bool `json:"fresh,omitempty"`
	Now   bool `json:"now,omitempty"`
	// Round belongs to gates_failed and findings: the verdicts of the rules
	// judged in this round.
	Round rounds.Round `json:"round,omitempty"`
	// ChangedRules belongs to main_moved and spec_changed when checking whether a
	// swing block is resolved.
	ChangedRules []rounds.Rule `json:"changed_rules,omitempty"`
	// ReviewNeeded belongs to gates_passed: true when the candidate requires an
	// end review and has no current passing review.
	ReviewNeeded bool `json:"review_needed,omitempty"`
	// Review belongs to review_passed and findings: the recorded review state.
	Review *ReviewState `json:"review,omitempty"`
	// NoResolveConflicts belongs to conflict: true when the profile has
	// resolve_conflicts = false.
	NoResolveConflicts bool `json:"no_resolve_conflicts,omitempty"`
	// ReviewKey belongs to approve: the review key or part content key the
	// approval binds to.
	ReviewKey string `json:"review_key,omitempty"`
	// Condition names a human condition for approve, completion (part landing),
	// or part_on_main.
	Condition string `json:"condition,omitempty"`
	// WithdrawCondition belongs to reply (from task reopen on an open task):
	// clears any approval and landed marker for the named condition.
	WithdrawCondition string `json:"withdraw_condition,omitempty"`
	// Allowed and ProofCurrent belong to completion in merge_ready.
	Allowed      bool `json:"allowed,omitempty"`
	ProofCurrent bool `json:"proof_current,omitempty"`
}

func (in Input) apply(s *step) error {
	if in.Event == EventReply {
		return errors.New("lifecycle: a reply goes through the change Reply, which checks the command")
	}
	if in.Event == EventApprove {
		return errors.New("lifecycle: an approval goes through the change Approve, which checks the command")
	}
	s.in = in
	return s.fire()
}

// fire steps the chart with the input.
func (s *step) fire() error {
	ev, state := s.in.Event, s.r.State
	if !hasRow(state, ev) {
		if ev == EventComplete {
			return dropped("no completion row in state " + string(state))
		}
		if why, ok := ignored[state][ev]; ok {
			return dropped(why)
		}
		return fmt.Errorf("lifecycle: no rule for the event %q in the state %q", ev, state)
	}
	if check := reports[ev]; check != nil {
		if err := check(s); err != nil {
			return err
		}
	}
	cfg := []string{stateID(state)}
	rows, err := machine.Enabled(cfg, string(ev), s)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		if ev == EventComplete {
			return dropped("the task is not allowed or does not hold a landing lane yet")
		}
		return dropped(cmp.Or(ignored[state][ev], "refused"))
	}
	next, _, err := machine.Step(cfg, string(ev), s)
	if err != nil {
		return err
	}
	s.row = rows[0].ID
	s.r.State = stateOf(next[0])
	return nil
}

// reports holds what must be true for a report to count at all. A report can
// be outdated by the time it is read: a later run, attempt or claim took the
// place of the one that it is about.
var reports = map[Event]func(*step) error{
	EventLaunch: func(s *step) error {
		r := s.r
		switch r.State {
		case Starting:
			switch {
			case r.Launched:
				return drop("attempt %d is launched", r.Attempt)
			case r.effect(Launch) >= 0:
				return drop("a launch is already asked for")
			}
		case Reviewing:
			if r.effect(Review) >= 0 {
				return drop("a review is already asked for")
			}
		case Planned, Building, Checking, MergeReady, Merging, Blocked, Done, Cancelled:
		}
		switch {
		case !s.f.Harnesses.mayStart(s.in.Harness, r.Task, s.f) || r.Refusal.waits(s.f.Now, s.f.Limits.Retry):
			return drop("%s takes no launch now", s.in.Harness)
		case !r.Slot && s.f.Slots.Used >= s.in.MaxTasks:
			return drop("no slot is free")
		}
		return nil
	},
	EventWorktreeBusy: ofRun(Launch),
	EventSetupFailed:  ofRun(Launch),
	EventLaunchFailed: func(s *step) error {
		switch {
		case s.in.Run != 0:
			return ofRun(Launch)(s)
		case s.r.Proven:
			return drop("the hook proof was accepted")
		}
		return ofAttempt(s)
	},
	EventNeedsInput:  ofAttempt,
	EventIdle:        ofAttempt,
	EventSessionLost: ofAttempt,
	EventLeaseExpired: func(s *step) error {
		if s.f.Now.Before(s.r.Lease.Ends) {
			return drop("the lease was renewed")
		}
		return ofAttempt(s)
	},
	EventInputGiven: func(s *step) error {
		if s.r.effect(Stop) >= 0 {
			return drop("the session is being stopped")
		}
		return ofAttempt(s)
	},
	EventFinish:   ofClaim,
	EventBlock:    ofClaim,
	EventRejected: ofClaim,
	EventSpecChanged: func(s *step) error {
		switch r := s.r; {
		case s.in.Blobs == r.Told:
			return drop("the agent knows these files")
		case r.Told == Blobs{} && r.Attempt == 0:
			// A record that was started over does not know the files.
			r.Told = s.in.Blobs
			return drop("no session of this record knows other files, and the first one reads these")
		}
		return nil
	},
	EventConflict: func(s *step) error { return ofCandidate(s, Publish, CheckGates) },
	EventPublishFail: func(s *step) error {
		if s.in.NoAnswer && s.in.Run == 0 {
			return drop("only a run can miss an answer")
		}
		return ofCandidate(s, Publish, Withdraw, Land, CheckGates)
	},
	EventGatesPassed: ofRun(CheckGates),
	EventGatesFailed: func(s *step) error {
		if err := ofRun(CheckGates)(s); err != nil {
			return err
		}
		if !slices.ContainsFunc(s.in.Round, func(r rounds.Result) bool { return r.Verdict == rounds.Failed }) {
			return drop("gates_failed requires at least one failed rule in Round")
		}
		return nil
	},
	EventGateError:  ofRun(CheckGates),
	EventMainBroken: ofRun(CheckGates),
	EventMainMoved: func(s *step) error {
		if s.in.Run != 0 {
			if s.r.State == Merging {
				return ofRun(Land)(s)
			}
			return ofRun(CheckGates)(s)
		}
		return nil
	},
	EventGatesChanged: func(s *step) error {
		if s.in.Commit != "" {
			return ofCandidate(s)
		}
		return nil
	},
	EventReviewPassed: ofRun(Review),
	EventFindings: func(s *step) error {
		if err := ofRun(Review)(s); err != nil {
			return err
		}
		if !slices.ContainsFunc(s.in.Round, func(r rounds.Result) bool { return r.Verdict == rounds.Failed }) {
			return drop("findings requires at least one failed rule in Round")
		}
		return nil
	},
	EventReviewerLost: ofRun(Review),
	EventPartOnMain:   ofRun(Land),
}

// ofRun takes only the report of the present run of k.
func ofRun(k EffectKind) func(*step) error {
	return func(s *step) error {
		if !s.r.current(k, s.in.Run) {
			return drop("run %d of the effect %q is outdated", s.in.Run, k)
		}
		return nil
	}
}

// ofAttempt takes only what was seen of the present attempt. The previous
// session gives no event except its claims once another one is asked for.
func ofAttempt(s *step) error {
	switch {
	case !s.r.Launched:
		return drop("another session is asked for")
	case s.in.Attempt != s.r.Attempt:
		return drop("attempt %d is outdated", s.in.Attempt)
	}
	return nil
}

// ofCandidate takes the report of a present run of one of the kinds, or one
// about the present candidate.
func ofCandidate(s *step, kinds ...EffectKind) error {
	if s.in.Run != 0 {
		for _, k := range kinds {
			if s.r.current(k, s.in.Run) {
				return nil
			}
		}
		return drop("run %d is outdated", s.in.Run)
	}
	if c := s.r.Candidate; c != nil {
		if c.Commit == s.in.Commit {
			return nil
		}
		return drop("the candidate %q is outdated", s.in.Commit)
	}
	if s.in.Event == EventConflict && s.r.Accepted != "" && s.in.Commit == s.r.Accepted {
		return nil
	}
	return drop("the candidate %q is outdated", s.in.Commit)
}

// ofClaim takes only a claim that counts. An outdated one is marked, so that
// it is reported once.
func ofClaim(s *step) error {
	state := s.r.ClaimState(s.in.Claim)
	if state == ClaimOutdated {
		s.r.LastClaim = s.in.Claim.ID
	}
	if state != ClaimCounts {
		return drop("the claim %s: %s", s.in.Claim.ID, state)
	}
	return nil
}

// ClaimState says what to do with a claim.
type ClaimState string

// The states of a claim.
const (
	ClaimCounts   ClaimState = "counts"
	ClaimWaits    ClaimState = "waits for the hook proof of its session"
	ClaimOutdated ClaimState = "is of another session or attempt"
	ClaimDealt    ClaimState = "was dealt with"
)

// ClaimState reads a claim by level: the same claim gives the same answer
// until the record changes. In every state it counts only once its session has
// an accepted hook proof.
func (r Record) ClaimState(c Claim) ClaimState {
	switch {
	case c.ID == r.LastClaim:
		return ClaimDealt
	case c.Nonce == "" || c.Nonce != r.Nonce:
		return ClaimOutdated
	case r.Session.ID == "":
		return ClaimWaits
	case c.Session != r.Session.ID:
		return ClaimOutdated
	case !r.Proven:
		return ClaimWaits
	}
	return ClaimCounts
}

// Reply is the command `task reply`.
type Reply struct {
	Text              string `json:"text,omitempty"`
	Fresh             bool   `json:"fresh,omitempty"`
	Now               bool   `json:"now,omitempty"`
	WithdrawCondition string `json:"withdraw_condition,omitempty"`
}

func (c Reply) apply(s *step) error {
	if err := Check(*s.r, Request{Command: CommandReply, Text: c.Text, Fresh: c.Fresh, Now: c.Now}, Situation{}); err != nil {
		return err
	}
	s.in = Input{Event: EventReply, Text: c.Text, Fresh: c.Fresh, Now: c.Now, WithdrawCondition: c.WithdrawCondition}
	return s.fire()
}

// Approve is the command `task approve`.
type Approve struct {
	Condition string `json:"condition,omitempty"`
	ReviewKey string `json:"review_key,omitempty"`
	By        string `json:"by,omitempty"`
}

func (c Approve) apply(s *step) error {
	if err := Check(*s.r, Request{Command: CommandApprove, Condition: c.Condition}, Situation{}); err != nil {
		return err
	}
	if blank(c.ReviewKey) {
		return &Refusal{
			Task:  s.r.Task,
			State: s.r.State,
			Why:   "the candidate has no review key yet",
			Valid: ValidCommands(*s.r, User, Situation{}),
		}
	}
	if c.Condition == "" && s.r.Candidate != nil && s.r.Candidate.ReviewKey != "" && c.ReviewKey != s.r.Candidate.ReviewKey {
		return &Refusal{
			Task:  s.r.Task,
			State: s.r.State,
			Why:   "the candidate changed before approval was recorded; inspect and approve again",
			Valid: ValidCommands(*s.r, User, Situation{}),
		}
	}
	s.in = Input{Event: EventApprove, Condition: c.Condition, ReviewKey: c.ReviewKey, Text: c.By}
	return s.fire()
}

// Complete steps the completion transitions of the chart without an external
// event (e.g., merge_ready -> merging or checking when a lane and permission
// are present). Part is non-empty when landing a single approved part.
type Complete struct {
	Allowed      bool   `json:"allowed,omitempty"`
	ProofCurrent bool   `json:"proof_current,omitempty"`
	Part         string `json:"part,omitempty"`
}

func (c Complete) apply(s *step) error {
	s.in = Input{Event: EventComplete, Allowed: c.Allowed, ProofCurrent: c.ProofCurrent, Condition: c.Part}
	return s.fire()
}

// Wish notes the files that `task add --now` is about to write to trunk.
type Wish struct {
	Blobs Blobs `json:"blobs"`
}

func (c Wish) apply(s *step) error {
	if !s.r.Running() {
		return drop("no session works on the task")
	}
	s.r.Wish = c.Blobs
	return nil
}

// Cancel is the command `task cancel` for a task that is closed already. It
// drops what the record was kept for. The cancelling of an open task is a
// commit to trunk, which the chart follows.
type Cancel struct{}

func (Cancel) apply(s *step) error {
	r := s.r
	if !r.State.Final() {
		return errors.New("lifecycle: an open task is cancelled on trunk")
	}
	if err := Check(*r, Request{Command: CommandCancel}, Situation{}); err != nil {
		return err
	}
	r.Corrections = nil
	if r.Kept != "" {
		r.Kept = ""
		s.ask(Effect{Kind: Cleanup})
	}
	if len(r.Effects) == 0 {
		return errRemove
	}
	return nil
}

// Reopened tells that a closed task is open on trunk again. Its record is
// dropped, except the corrections that no agent has seen.
type Reopened struct{}

func (Reopened) apply(s *step) error {
	if !s.r.State.Final() {
		return drop("the task is not closed")
	}
	left := s.r.Undelivered()
	*s.r = newRecord(s.r.Task)
	if len(left) == 0 {
		return errRemove
	}
	for i := range left {
		left[i].Attempt = 0
	}
	s.r.Corrections = left
	return nil
}
