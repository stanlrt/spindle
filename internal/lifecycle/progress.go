package lifecycle

import (
	"slices"
	"time"
)

// The changes below report how far an effect came. They move no state, except
// Begin of a launch that was interrupted too often. Each one names the run that
// reports, and counts only while the record names it.

// Begin starts a run of an effect. The number of the run is in the record. A
// harness that was stopped since the launch was asked for starts nothing: the
// launch is then taken back, here or at Launched, and the task waits.
//
// A launch whose last run left no report was interrupted, and is repeated. It
// may have started a session, which costs money. So after Limits.Interruptions
// in a row without a hook proof, Begin starts nothing and blocks the task. The
// Row of its result tells that.
type Begin struct {
	Kind EffectKind `json:"kind"`
}

func (c Begin) apply(s *step) error {
	r := s.r
	i := r.effect(c.Kind)
	if i < 0 {
		return drop("the effect %q is not asked for", c.Kind)
	}
	if c.Kind == Publish && r.effect(Withdraw) >= 0 {
		return drop("the last candidate is not withdrawn yet")
	}
	if c.Kind == Launch && !r.harnessAllows(s.f) {
		if r.Attempt > 0 {
			// The launch took the place of the stop of the old session, and an
			// interrupted run may have started one. The stop takes the place of
			// the launch.
			s.ask(Effect{Kind: Stop})
		}
		s.takeLaunchBack()
		return drop("%s is stopped, so the launch is taken back", r.Harness)
	}
	if c.Kind == Review && !r.harnessAllows(s.f) {
		r.drop(Review)
		r.Slot = false
		return drop("%s is stopped, so the review is taken back", r.activeHarness())
	}
	if c.Kind == Launch && r.Effects[i].Run != 0 {
		if r.Counts.Interrupted++; r.Counts.Interrupted > s.f.Limits.Interruptions {
			s.in = Input{Event: EventLaunchFailed, Run: r.Effects[i].Run, Interrupted: true}
			return s.fire()
		}
	}
	r.Runs++
	r.Effects[i].Run = r.Runs
	if c.Kind == Launch {
		// A run that was interrupted may have written its attempt. This one
		// stops that session first.
		r.Launched = false
	}
	return nil
}

// Worktree reports the branch and the worktree of a launch. A new worktree
// needs its setup.
type Worktree struct {
	Run    int    `json:"run"`
	Branch string `json:"branch"`
	Dir    string `json:"dir"`
	New    bool   `json:"new,omitempty"`
}

func (c Worktree) apply(s *step) error {
	if !s.r.current(Launch, c.Run) {
		return drop("run %d is outdated", c.Run)
	}
	s.r.Branch, s.r.Worktree = c.Branch, c.Dir
	if c.New {
		s.r.Setup = Setup{}
	}
	return nil
}

// SetupReport reports the start or the end of the setup command of a launch.
type SetupReport struct {
	Run   int   `json:"run"`
	Setup Setup `json:"setup"`
}

func (c SetupReport) apply(s *step) error {
	if !s.r.current(Launch, c.Run) {
		return drop("run %d is outdated", c.Run)
	}
	s.r.Setup = c.Setup
	return nil
}

// Launched reports that a launch is about to write its attempt into the
// worktree. The record comes first, so that the attempt of the worktree is
// never unknown here. The new nonce voids a claim without a proof.
type Launched struct {
	Run   int    `json:"run"`
	Nonce string `json:"nonce"`
	// Head is the commit of the branch.
	Head string `json:"head"`
	// Lease is its length, from the profile.
	Lease time.Duration `json:"lease"`
	// Blobs are the task files written into the worktree for this attempt.
	// When non-empty, they must match Record.Told so a delivered spec-change
	// message always matches the files written to .spindle/task/.
	Blobs Blobs `json:"blobs,omitzero"`
}

func (c Launched) apply(s *step) error {
	r, now := s.r, s.f.Now
	switch {
	case !r.current(Launch, c.Run):
		return drop("run %d is outdated", c.Run)
	case r.Launched:
		return drop("run %d has launched attempt %d", c.Run, r.Attempt)
	case c.Nonce == "" || c.Nonce == r.Nonce:
		return drop("the nonce is not new")
	case !r.harnessAllows(s.f):
		s.takeLaunchBack() // the run has ended every session before this step
		return drop("%s is stopped, so the launch is taken back", r.Harness)
	case c.Blobs != (Blobs{}) && r.Told != (Blobs{}) && c.Blobs != r.Told:
		return drop("the files of the task on trunk changed while the launch was under way")
	}
	if c.Blobs != (Blobs{}) && r.Told == (Blobs{}) {
		r.Told = c.Blobs
	}
	r.Attempt++
	r.Nonce, r.Head = c.Nonce, c.Head
	r.Session, r.Proven = Session{Harness: r.Harness}, false
	r.Launched, r.LaunchedAt, r.ProofBy = true, now, now.Add(s.f.Limits.StartWait)
	r.Lease = Lease{Length: c.Lease}
	r.Lease.renew(now)
	for _, ms := range [][]Message{r.Corrections, r.Notes} {
		for i := range ms {
			if m := &ms[i]; !m.Delivered {
				m.Repeated = m.Attempt != 0
				m.Attempt = r.Attempt
			}
		}
	}
	return nil
}

// Started reports the session that a launch started or found.
type Started struct {
	Run     int     `json:"run"`
	Session Session `json:"session"`
}

func (c Started) apply(s *step) error {
	r := s.r
	switch {
	case !r.current(Launch, c.Run):
		return drop("run %d is outdated", c.Run)
	case !r.Launched:
		return drop("run %d has not written its attempt", c.Run)
	case c.Session.ID == "":
		return drop("the session has no id")
	}
	r.Session = c.Session
	r.ProofBy = s.f.Now.Add(s.f.Limits.ProofWait)
	r.drop(Launch)
	return nil
}

// LaunchRefused tells that Preflight, Prepare or Start refuses the launch, with
// the command that fixes it. The task waits in its state and gives its slot
// back.
type LaunchRefused struct {
	// Run is 0 when the refusal came before a run.
	Run int `json:"run,omitempty"`
	// Harness is set when every launch on it is refused, not only this one.
	Harness string `json:"harness,omitempty"`
	Reason  string `json:"reason"`
}

func (c LaunchRefused) apply(s *step) error {
	r := s.r
	why := Refused{Reason: c.Reason, At: s.f.Now}
	if c.Run != 0 && !r.current(Launch, c.Run) && !r.current(Review, c.Run) {
		return drop("run %d is outdated", c.Run)
	}
	if c.Run == 0 && r.State == Starting && (r.Launched || r.effect(Launch) >= 0) {
		return drop("the launch is under way")
	}
	if c.Run == 0 && r.State == Reviewing && r.effect(Review) >= 0 {
		return drop("the review is under way")
	}
	if c.Harness != "" {
		s.f.Harnesses = s.f.Harnesses.refused(c.Harness, why)
		if r.State == Starting && !r.Launched && r.effect(Launch) < 0 {
			r.Harness = c.Harness
		}
		if r.State == Reviewing && r.effect(Review) < 0 {
			r.ReviewHarness = c.Harness
		}
	}
	if r.State == Planned && c.Harness == "" {
		r.Refusal = why
		return nil
	}
	if r.State == Reviewing {
		if c.Harness == "" {
			r.Refusal = why
		}
		r.drop(Review)
		r.Slot = false
		return nil
	}
	if r.State != Starting {
		return nil
	}
	if c.Harness == "" {
		r.Refusal = why
	}
	if c.Run != 0 && !r.Launched && r.Attempt > 0 {
		// The launch replaced the stop of the previous session, and was
		// refused before Launched (so before the old session is known ended).
		s.ask(Effect{Kind: Stop})
	}
	s.takeLaunchBack()
	return nil
}

// takeLaunchBack lets the task wait in starting without a slot. While a session
// is still being stopped, it counts.
func (s *step) takeLaunchBack() {
	r := s.r
	r.drop(Launch)
	r.Launched = false
	r.Slot = r.Slot && r.effect(Stop) >= 0
}

// LaunchAccepted tells that Preflight passed. It is needed when the harness
// refused before, or when the profile names another one than the record.
type LaunchAccepted struct {
	Harness string `json:"harness"`
}

func (c LaunchAccepted) apply(s *step) error {
	s.f.Harnesses = s.f.Harnesses.refused(c.Harness, Refused{})
	if s.r.State == Starting && !s.r.Launched && s.r.effect(Launch) < 0 {
		if s.r.Harness != c.Harness {
			s.r.Refusal = Refused{}
		}
		s.r.Harness = c.Harness
	}
	if s.r.State == Reviewing && s.r.effect(Review) < 0 {
		if s.r.activeHarness() != c.Harness {
			s.r.Refusal = Refused{}
		}
		s.r.ReviewHarness = c.Harness
	}
	return nil
}

// GiveSlotBack tells that a task waits in starting for its harness, not for
// the machine. Another task may use its slot.
type GiveSlotBack struct{}

func (GiveSlotBack) apply(s *step) error {
	r := s.r
	switch {
	case (r.State != Starting && r.State != Reviewing) || !r.Slot:
		return drop("the task holds no slot in starting or reviewing")
	case r.Launched || r.effect(Launch) >= 0 || r.effect(Review) >= 0 || r.effect(Stop) >= 0:
		return drop("a session of the task may live")
	case r.mayStart(s.f):
		return drop("the task may start a session")
	}
	r.Slot = false
	return nil
}

// AcquireLane grants a landing lane to an allowed task in merge_ready.
type AcquireLane struct {
	Lanes int `json:"lanes"`
}

func (c AcquireLane) apply(s *step) error {
	r := s.r
	switch {
	case r.State != MergeReady:
		return drop("only merge_ready tasks acquire a landing lane")
	case r.Lane:
		return drop("the task already holds a landing lane")
	case c.Lanes <= 0 || s.f.LanesUsed >= c.Lanes:
		return drop("no landing lane is free")
	case s.f.Now.Before(r.RetryAfter):
		return drop("waiting after a failed landing try")
	}
	r.Lane = true
	return nil
}

// ReleaseLane frees a landing lane when a task in merge_ready is no longer
// allowed to land (for example, after a policy change or voided approval).
type ReleaseLane struct{}

func (ReleaseLane) apply(s *step) error {
	if !s.r.Lane {
		return drop("the task holds no landing lane")
	}
	s.r.Lane = false
	return nil
}

// Proof is a line that the session-start hook wrote. If the record does not know
// the session yet, the caller writes its id into attempt.json before it applies
// the proof. Afterwards nothing in the record tells that the id is missing
// there, and without it the session can never claim. After a crash between the
// two, both are repeated.
type Proof struct {
	Nonce   string `json:"nonce"`
	Session string `json:"session"`
}

// ProofCounts reports whether p proves the present attempt and is not accepted
// yet. A proof waits in its file while a run may still report the session.
// When none can any more, the nonce alone tells whose proof it is: the run was
// interrupted, hangs, or has failed although its session came up. The id of the
// session must then be in attempt.json before p is applied, see Proof.
func (r Record) ProofCounts(p Proof, now time.Time) bool {
	switch {
	case r.Proven || p.Nonce == "" || p.Nonce != r.Nonce || p.Session == "":
		return false
	case r.Session.ID != "":
		return p.Session == r.Session.ID
	}
	return !r.Launched || r.effect(Launch) < 0 || !now.Before(r.ProofBy)
}

// apply counts in every state. The messages of the attempt are delivered then,
// also when the task was blocked meanwhile.
func (c Proof) apply(s *step) error {
	r := s.r
	if !r.ProofCounts(c, s.f.Now) {
		return drop("the hook proof is not of the present session, or was accepted")
	}
	if r.Session.ID == "" && r.Launched {
		r.drop(Launch) // the session is found, so no run needs to start one
	}
	r.Session.ID, r.Proven, r.Counts.Interrupted = c.Session, true, 0
	r.Lease.renew(s.f.Now)
	for i := range r.Corrections {
		if r.Corrections[i].Attempt == r.Attempt {
			r.Corrections[i].Delivered = true
		}
	}
	// A note is written only after the proof of an attempt, so all of these went
	// with this one.
	r.Notes = nil
	switch {
	case r.Launched:
		r.Resume = Session{}
	case r.Resume != Session{}:
		// The proof came after the next session was asked for. This session has
		// the messages, so it is the one to resume.
		r.Resume = r.Session
	}
	return nil
}

// Progress tells that the session changed something in its worktree.
type Progress struct {
	// Head is the commit of the branch. Without a new one, only a changed file
	// was seen.
	Head string `json:"head,omitempty"`
}

func (c Progress) apply(s *step) error {
	r := s.r
	if !r.Launched {
		return drop("no session is launched")
	}
	if c.Head != "" && c.Head != r.Head {
		r.Head = c.Head
		if r.State == Starting || r.State == Building {
			s.f.Harnesses = s.f.Harnesses.worked(r.Session.Harness, r.LaunchedAt)
		}
	}
	r.Lease.renew(s.f.Now)
	return nil
}

// Built reports the commit of a candidate, before anything publishes it.
type Built struct {
	Run              int      `json:"run"`
	Commit           string   `json:"commit"`
	Base             string   `json:"base"`
	ReviewKey        string   `json:"review_key,omitempty"`
	GateDualNotes    []string `json:"gate_dual_notes,omitempty"`
	BrokenMainRepair bool     `json:"broken_main_repair,omitempty"`
}

func (c Built) apply(s *step) error {
	if !s.r.current(Publish, c.Run) && !s.r.current(CheckGates, c.Run) && !s.r.current(Review, c.Run) {
		return drop("run %d is outdated", c.Run)
	}
	reviewKey := c.ReviewKey
	dualNotes := c.GateDualNotes
	brokenMainRepair := c.BrokenMainRepair
	if s.r.Candidate != nil && s.r.Candidate.Commit == c.Commit {
		if reviewKey == "" {
			reviewKey = s.r.Candidate.ReviewKey
		}
		if len(dualNotes) == 0 {
			dualNotes = s.r.Candidate.GateDualNotes
		}
		if !brokenMainRepair {
			brokenMainRepair = s.r.Candidate.BrokenMainRepair
		}
	}
	s.r.Candidate = &Candidate{
		Commit:           c.Commit,
		Base:             c.Base,
		Attempt:          s.r.Attempt,
		Nonce:            s.r.Nonce,
		ReviewKey:        reviewKey,
		GateDualNotes:    slices.Clone(dualNotes),
		BrokenMainRepair: brokenMainRepair,
	}
	return nil
}

// Published reports where people see the candidate.
type Published struct {
	Run   int    `json:"run"`
	Ref   string `json:"ref"`
	Group string `json:"group,omitempty"`
}

func (c Published) apply(s *step) error {
	switch {
	case !s.r.current(Publish, c.Run):
		return drop("run %d is outdated", c.Run)
	case s.r.Candidate == nil:
		return drop("run %d has not named its candidate", c.Run)
	}
	s.r.Candidate.Ref = c.Ref
	s.r.Candidate.Group = c.Group
	s.r.Candidate.PublishedAt = s.f.Now
	s.r.drop(Publish)
	return nil
}

// Finished ends a stop or a withdrawal that succeeded, or a launch that gave up
// its start because a claim is there.
type Finished struct {
	Kind EffectKind `json:"kind"`
	Run  int        `json:"run"`
}

func (c Finished) apply(s *step) error {
	switch {
	case c.Kind == Publish || c.Kind == Cleanup || c.Kind == CheckGates || c.Kind == Review || c.Kind == Land:
		return drop("the effect %q ends with a report of its own", c.Kind)
	case !s.r.current(c.Kind, c.Run):
		return drop("run %d of the effect %q is outdated", c.Run, c.Kind)
	}
	s.r.drop(c.Kind)
	return nil
}

// TryAgain ends a run of a stop, a withdrawal or a cleanup that failed and may
// succeed later, as without an answer from the server. While the next candidate
// waits for the withdrawal, the event publish_failed takes its place.
type TryAgain struct {
	Kind   EffectKind `json:"kind"`
	Run    int        `json:"run"`
	Reason string     `json:"reason,omitempty"`
}

func (c TryAgain) apply(s *step) error {
	switch {
	case c.Kind != Stop && c.Kind != Withdraw && c.Kind != Cleanup:
		return drop("the effect %q fails with an event", c.Kind)
	case c.Kind == Withdraw && s.r.effect(Publish) >= 0:
		return drop("the next candidate waits, so the failure is the event %s", EventPublishFail)
	case !s.r.current(c.Kind, c.Run):
		return drop("run %d of the effect %q is outdated", c.Run, c.Kind)
	}
	s.failed(c.Run, c.Reason, s.f.Limits.Retry)
	return nil
}

// CleanedUp ends the cleanup. The record goes with it, unless something had to
// stay or a correction came too late for the landed work.
type CleanedUp struct {
	Run int `json:"run"`
	// Kept says what could not be removed, and why. It hands the rest to a
	// person: a session that does not end, a worktree that is not clean, commits
	// after the landed claim.
	Kept string `json:"kept,omitempty"`
}

func (c CleanedUp) apply(s *step) error {
	r := s.r
	if !r.current(Cleanup, c.Run) {
		return drop("run %d is outdated", c.Run)
	}
	r.drop(Cleanup)
	r.Kept = c.Kept
	if r.Kept == "" && !r.owesPerson() {
		return errRemove
	}
	return nil
}

// owesPerson reports whether a done task holds a correction that is not part of
// what landed. A person must see it.
func (r Record) owesPerson() bool { return r.State == Done && len(r.Undelivered()) > 0 }
