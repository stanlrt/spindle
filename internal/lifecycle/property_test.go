package lifecycle

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
)

const (
	propertySeeds  = 1500
	propertyRounds = 300 // of trouble, before the calm
	calmRounds     = 120 // in which every task must end
	// maxStarts bounds the sessions of a task between two acts of a person: the
	// first, two nudges and one repetition for each kind of loss. An accepted
	// claim begins a new count. It leads to another session only with a
	// correction, so a person has acted then too.
	maxStarts = 6
)

// neverFired lists the rows that stand in the table only because it treats all
// active states alike. A task never gets to merge_ready with an undelivered
// correction, nor with nudges in its counts.
var neverFired = []string{
	"checking/finish_claimed/correction", "checking/block_claimed/correction", "checking/claim_rejected/else",
	"reviewing/finish_claimed/correction", "reviewing/block_claimed/correction", "reviewing/claim_rejected/else",
	"merge_ready/finish_claimed/correction", "merge_ready/block_claimed/correction", "merge_ready/claim_rejected/else",
}

// In any order of events, every task ends, or its state names whom it waits for
// and accepts the event that ends the wait. After a time of random trouble the
// world gets calm: nothing fails any more, and the person does only what the
// waits ask for. Then all tasks must end.
func TestAnyOrderOfEventsEnds(t *testing.T) {
	fired := map[string]bool{}
	failures := 0
	for seed := range uint64(propertySeeds) {
		w := newWorld(seed, fired)
		w.run()
		if w.failure != "" {
			t.Errorf("seed %d: %s\nlast steps:\n%s", seed, w.failure, strings.Join(w.trace[max(0, len(w.trace)-40):], "\n"))
			if failures++; failures == 3 {
				t.FailNow()
			}
		}
	}
	for _, tr := range taskChart(table).Transitions {
		if fired[tr.ID] == slices.Contains(neverFired, tr.ID) {
			t.Errorf("the row %s: reached %v, so the test or its list of rows that no order reaches is wrong", tr.ID, fired[tr.ID])
		}
	}
}

// world plays everything around the records: serve, harness, agents, the server
// and the person.
type world struct {
	*rand.Rand
	now       time.Time
	harnesses Harnesses
	tasks     []*simTask
	slots     int
	calm      bool
	peace     int // makes trouble rarer
	serial    int // makes names unique
	// away is set while no session starts, offline while the server is away.
	away, offline bool

	fired   map[string]bool
	trace   []string
	failure string
}

// simTask is a task as the world knows it. Only r is known to spindle.
type simTask struct {
	id     string
	r      Record
	blobs  Blobs
	closed task.Outcome // on trunk
	gone   bool         // the record was removed after the closing
	branch bool         // exists in the repository

	session *simSession
	claim   Claim
	kind    Event // of the claim
	proofs  []Proof
	pr      string // the commit of the open pull request

	// told holds what each attempt of the present record was started with, by its
	// nonce. owed holds
	// the corrections of the person that no accepted attempt was started with.
	told   map[string][]string
	owed   []string
	starts int
	// repeats counts the starts in a row that a crash of serve repeated.
	repeats int
	busy    bool // a launch of this task is under way
	// run is the last launch run that the present process of serve has begun.
	run int
	// habit is what the agents of this task do most of the time, if anything.
	habit int
}

type simSession struct {
	id, nonce string
	hooks     bool
	mode      string // works, idle, asks
	woken     bool
}

func newWorld(seed uint64, fired map[string]bool) *world {
	w := &world{Rand: rand.New(rand.NewPCG(seed, 1)), now: t0, harnesses: Harnesses{}, fired: fired}
	w.slots = 1 + w.IntN(2)
	w.peace = []int{1, 3, 10}[w.IntN(3)]
	for i := range 2 + w.IntN(3) {
		id := string(rune('a' + i))
		w.tasks = append(w.tasks, &simTask{id: id, r: newRecord(id), blobs: oldBlobs, told: map[string][]string{}, habit: w.IntN(24)})
	}
	return w
}

func (w *world) run() {
	for range propertyRounds {
		w.now = w.now.Add(time.Duration(w.IntN(150)) * time.Second)
		if w.IntN(80) == 0 {
			w.now = w.now.Add(time.Hour)
		}
		if w.away && w.IntN(10) == 0 || w.trouble(15) {
			w.away = !w.away
		}
		// The waits between the tries of a publication grow, so the server is
		// away for longer.
		if w.offline {
			w.offline = w.IntN(60) > 0
		} else {
			w.offline = w.trouble(15)
		}
		t := w.tasks[w.IntN(len(w.tasks))]
		switch w.IntN(16) {
		case 0:
			w.person(t)
		case 1, 2:
			w.trunk(t)
		case 3, 4, 5, 6, 7:
			w.agent(t)
		default:
			w.serve(t)
		}
		if w.failure != "" {
			return
		}
	}
	w.calm, w.away, w.offline = true, false, false
	for range calmRounds {
		w.now = w.now.Add(5 * time.Minute)
		for _, t := range w.tasks {
			w.serve(t)
			w.agent(t)
			w.obey(t)
		}
		if w.failure != "" || !slices.ContainsFunc(w.tasks, func(t *simTask) bool { return !t.gone }) {
			return
		}
	}
	for _, t := range w.tasks {
		if !t.gone {
			w.fail("%s never ends: %s, waits for %+v", t.id, t.r.State, t.r.Waiting(w.facts()))
		}
	}
}

func (w *world) fail(format string, args ...any) {
	if w.failure == "" {
		w.failure = fmt.Sprintf(format, args...)
	}
}

func (w *world) name(prefix string) string {
	w.serial++
	return fmt.Sprintf("%s%d", prefix, w.serial)
}

func (w *world) facts() Facts {
	f := Facts{Now: w.now, Limits: DefaultLimits(), Harnesses: w.harnesses}
	var rs []Record
	for _, t := range w.tasks {
		if !t.gone {
			rs = append(rs, t.r)
		}
	}
	f.Slots = CountSlots(rs, f)
	f.LanesUsed = CountLanes(rs)
	return f
}

// trouble is false in the calm.
func (w *world) trouble(oneIn int) bool { return !w.calm && w.IntN(oneIn*w.peace) == 0 }

// apply steps the record and checks what must hold after every change.
func (w *world) apply(t *simTask, c Change) Result {
	before := t.r
	res, err := Apply(t.r, w.facts(), c)
	if err != nil {
		w.fail("%s: %#v in %s: %v", t.id, c, t.r.State, err)
		return res
	}
	w.trace = append(w.trace, describe(w.now, before, c, res))
	t.r, w.harnesses = res.Record, res.Harnesses
	if res.Row != "" {
		w.fired[res.Row] = true
		if in, ok := c.(Input); ok && slices.Contains([]Event{EventSpecChanged, EventFinish, EventBlock}, in.Event) {
			t.starts, t.repeats = 0, 0
		}
	}
	if res.Remove {
		if t.closed != "" {
			t.gone = true
		}
		return res
	}
	w.check(t, before)
	return res
}

func describe(now time.Time, before Record, c Change, res Result) string {
	what, _ := json.Marshal(c)
	return fmt.Sprintf("%s %s: %s %T%s -> %s %s", now.Format("15:04:05"), before.Task, before.State, c, what, res.Record.State, res.Dropped)
}

func (w *world) check(t *simTask, before Record) {
	r, f := t.r, w.facts()
	if r.Slot && !before.Slot && f.Slots.Used > w.slots && before.State != Blocked {
		w.fail("%s took slot %d of %d", t.id, f.Slots.Used, w.slots)
	}
	launch, _ := r.Effect(Launch)
	launches := r.effect(Launch) >= 0 && before.effect(Launch) < 0 || r.Runs > before.Runs && launch.Run == r.Runs || r.Attempt > before.Attempt
	if launches && !w.harnesses["h"].allows(t.id) {
		w.fail("%s launches on a stopped harness", t.id)
	}
	if r.Slot && r.State != Starting && r.State != Building && r.State != Reviewing {
		w.fail("%s holds a slot in %s", t.id, r.State)
	}
	if r.Lane && r.State != MergeReady && r.State != Checking && r.State != Merging {
		w.fail("%s holds a landing lane in %s", t.id, r.State)
	}
	if r.effect(Launch) >= 0 && !r.Slot {
		w.fail("%s launches without a slot", t.id)
	}
	if r.effect(Review) >= 0 && (r.State != Reviewing || !r.Slot) {
		w.fail("%s reviews in %s (slot=%v)", t.id, r.State, r.Slot)
	}
	if r.effect(Land) >= 0 && (r.State != Merging || !r.Lane) {
		w.fail("%s lands in %s (lane=%v)", t.id, r.State, r.Lane)
	}
	if r.effect(CheckGates) >= 0 && r.State != Checking {
		w.fail("%s checks in %s", t.id, r.State)
	}
	if r.effect(Publish) >= 0 && r.State != MergeReady && r.State != Checking {
		w.fail("%s publishes in %s", t.id, r.State)
	}
	if e, ok := r.Effect(Withdraw); ok && r.effect(Publish) < 0 && e.NotBefore.After(w.now.Add(f.Limits.Retry)) {
		w.fail("%s waits until %s before it withdraws its candidate again", t.id, e.NotBefore)
	}
	if t.starts > maxStarts {
		w.fail("%s started %d sessions, and nobody acted", t.id, t.starts)
	}
	if r.effect(Launch) >= 0 && r.State != Starting {
		w.fail("%s launches in %s", t.id, r.State)
	}
	onWorktree := slices.DeleteFunc(slices.Clone(r.Effects), func(e Effect) bool { return !e.Kind.ofWorktree() })
	if len(onWorktree) > 1 {
		w.fail("%s has two effects on its worktree: %+v", t.id, onWorktree)
	}
	var owed []string
	for _, m := range r.Undelivered() {
		owed = append(owed, m.Text)
	}
	if !slices.Equal(owed, t.owed) {
		w.fail("%s owes %q in its record, but no session was told %q", t.id, owed, t.owed)
	}
	if (r.State == Checking || r.State == Reviewing || r.State == MergeReady || r.State == Merging) && len(owed) > 0 && r.LandingPart == "" {
		w.fail("%s builds a candidate without the correction %q", t.id, owed)
	}
	if t.pr != "" && r.State != Planned {
		tracked := (r.Candidate != nil && r.Candidate.Ref != "") ||
			r.effect(Withdraw) >= 0 || r.effect(Cleanup) >= 0 || r.effect(Publish) >= 0
		if !tracked {
			w.fail("%s orphaned open PR %s in %s", t.id, t.pr, r.State)
		}
	}
	w.checkWait(t, f)
}

// checkWait tries out the events that are said to end the wait.
func (w *world) checkWait(t *simTask, f Facts) {
	r, wait := t.r, t.r.Waiting(f)
	if wait.For == ForNobody || wait.Text == "" {
		w.fail("%s waits in %s and names nobody", t.id, r.State)
	}
	for _, ev := range wait.Ends {
		if !hasRow(r.State, ev) {
			w.fail("%s waits in %s for %s, which has no row there", t.id, r.State, ev)
		}
	}
	try := func(c Change, to ...State) {
		if res, err := Apply(r, f, c); err != nil || !slices.Contains(to, res.Record.State) {
			w.fail("%s waits in %s for %s, but %#v leads to %s: %s %v", t.id, r.State, wait.For, c, res.Record.State, res.Dropped, err)
		}
	}
	switch {
	case r.State == Blocked:
		try(Reply{}, Starting, Checking)
		try(Reply{Text: "x"}, Starting)
		if r.BlockedBy == EventMainBroken {
			try(Input{Event: EventMainMoved}, Checking, Starting)
		}
	case r.State == MergeReady && wait.For == ForPerson:
		try(closing(task.Done), Done)
		try(Reply{Text: "x"}, Starting)
	case r.State == Building:
		late := f
		late.Now = wait.Until
		if ev := r.Timeout(wait.Until, 0); ev == "" {
			w.fail("the wait of %s in building has no end", t.id)
		} else if res, _ := Apply(r, late, Input{Event: ev, Attempt: r.Attempt}); res.Record.State == Building {
			w.fail("%s goes on after the end of its wait: %s", t.id, res.Dropped)
		}
	case r.State == Starting && r.Launched:
		// The run that is open reads the limit. Another process repeats the launch.
		launch, open := r.Effect(Launch)
		if !r.Proven && r.Timeout(wait.Until, launch.Run) != EventLaunchFailed {
			w.fail("the wait of %s for its hook proof has no end", t.id)
		}
		if open && (r.Timeout(wait.Until, 0) != "" || !slices.Contains(r.Due(w.now), launch)) {
			w.fail("the interrupted launch of %s is not repeated", t.id)
		}
	case r.State == Starting && wait.For == ForSlot:
		free := f
		free.Slots = Slots{}
		if res, _ := Apply(r, free, Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}); res.Row == "" {
			w.fail("%s waits for a slot, but a free one starts nothing: %s", t.id, res.Dropped)
		}
	case r.State == Reviewing && wait.For == ForSlot:
		free := f
		free.Slots = Slots{}
		if res, _ := Apply(r, free, Input{Event: EventLaunch, MaxTasks: 1, Harness: "h"}); res.Row == "" {
			w.fail("%s waits for a review slot, but a free one starts nothing: %s", t.id, res.Dropped)
		}
	}
}

// person acts at any time, sensible or not.
func (w *world) person(t *simTask) {
	if t.gone {
		return
	}
	if t.r.State == Blocked && (t.r.BlockedBy == EventGatesFailed || t.r.BlockedBy == EventFindings) && t.closed == "" && w.IntN(2) == 0 {
		t.blobs = Blobs{Task: "t1", Spec: w.name("s")}
		return
	}
	if (t.r.State == Checking || t.r.State == Reviewing || t.r.State == Merging) && t.r.LandingPart != "" && w.IntN(2) == 0 {
		w.reply(t, Reply{Text: w.name("text")})
		return
	}
	switch w.IntN(8) {
	case 0, 1, 2, 3:
		reply := Reply{Fresh: w.IntN(4) == 0, Now: w.IntN(2) == 0}
		if w.IntN(3) > 0 {
			reply.Text = w.name("text")
		}
		if Check(t.r, Request{Command: CommandReply, Text: reply.Text, Fresh: reply.Fresh, Now: reply.Now}, Situation{}) != nil {
			return
		}
		w.reply(t, reply)
	case 4:
		if s := t.session; s != nil && s.mode != "works" {
			s.mode, s.woken, t.starts = "works", true, 0
		}
	case 5:
		if t.closed == "" && w.IntN(3) == 0 {
			t.closed = task.Cancelled
		}
	case 6:
		if t.r.State == MergeReady {
			w.apply(t, Approve{ReviewKey: "rk", By: "user"})
		} else if t.r.Accepted != "" && !t.r.State.Final() && t.r.State != Planned {
			w.apply(t, Approve{Condition: "p1", ReviewKey: "pk1", By: "user"})
		}
	default:
		if t.closed != "" || t.r.State == Merging {
			return
		}
		blobs := Blobs{Task: "t1", Spec: w.name("s")}
		if w.IntN(2) == 0 {
			w.apply(t, Wish{blobs})
		}
		t.blobs = blobs
	}
}

func (w *world) reply(t *simTask, reply Reply) {
	if reply.Text != "" {
		t.owed = append(t.owed, reply.Text)
	}
	t.starts, t.repeats = 0, 0
	w.apply(t, reply)
}

// obey does what the wait asks a person for, and nothing else.
func (w *world) obey(t *simTask) {
	if t.gone {
		return
	}
	wait := t.r.Waiting(w.facts())
	switch {
	case wait.For == ForHarness && w.harnesses["h"].failure(t.id) >= 0:
		w.reply(t, Reply{Text: w.name("text")})
	case wait.For == ForTrunk:
		w.apply(t, Input{Event: EventMainMoved})
	case wait.For != ForPerson:
	case t.r.State == Blocked:
		w.reply(t, Reply{})
	case t.r.State == MergeReady && t.pr != "":
		t.closed, t.pr = task.Done, ""
	case t.r.State == MergeReady:
		w.apply(t, Approve{ReviewKey: "rk", By: "user"})
		w.apply(t, AcquireLane{Lanes: 1})
		w.apply(t, Complete{Allowed: true, ProofCurrent: true})
	case t.r.State.Final():
		t.owed = nil
		w.apply(t, Cancel{})
	}
}

// trunk moves: a merge, a conflict, a rejection, a lost store, a reopening.
func (w *world) trunk(t *simTask) {
	if t.gone {
		return
	}
	r := t.r
	switch n := w.IntN(10); {
	case n < 3 && (t.pr != "" || w.IntN(6) == 0) && t.closed == "":
		t.closed, t.pr = task.Done, ""
	case n == 3 && r.Candidate != nil && r.Candidate.Commit == t.pr:
		t.starts = 0
		w.apply(t, Input{Event: EventConflict, Commit: t.pr, NoResolveConflicts: w.IntN(2) == 0, Text: "a.go"})
	case n == 4 && r.Candidate != nil && r.Candidate.Ref != "":
		w.apply(t, Input{Event: EventPublishFail, Commit: r.Candidate.Commit, Text: "closed without a merge"})
		t.pr = ""
	case n == 5 && w.IntN(3) == 0 && !r.State.Final():
		// Someone deletes the store. The old session may still work.
		t.r, t.owed, t.starts, t.told = newRecord(t.id), nil, 0, map[string][]string{}
	case n == 6 && r.State.Final():
		t.closed, t.starts, t.told = "", 0, map[string][]string{}
		w.apply(t, Reopened{})
	case n == 7 && r.Running() && r.State != Blocked && t.closed == "":
		w.apply(t, Input{Event: EventFolderGone, Text: "put it back or cancel"})
	case n == 8 && r.State == MergeReady:
		w.apply(t, Input{Event: EventGatesChanged})
		t.pr = ""
	case n == 9 && (r.State == Checking || r.State == Blocked):
		var changedRules []rounds.Rule
		if r.State == Blocked && r.BlockedBy == EventGatesFailed && w.IntN(2) == 0 {
			changedRules = []rounds.Rule{{Kind: rounds.Gate, Name: "ga"}, {Kind: rounds.Gate, Name: "gb"}}
		}
		w.apply(t, Input{Event: EventMainMoved, ChangedRules: changedRules})
	}
}

// agent lets the session do something.
func (w *world) agent(t *simTask) {
	s := t.session
	if s == nil {
		return
	}
	if s.mode == "works" && w.trouble(10) {
		s.mode = "asks" // maybe before its hook proof
		return
	}
	if s.hooks && !slices.ContainsFunc(t.proofs, func(p Proof) bool { return p.Nonce == s.nonce }) {
		t.proofs = append(t.proofs, Proof{s.nonce, s.id})
		return
	}
	if s.mode != "works" {
		return
	}
	n := w.IntN(12)
	if t.habit < 12 && w.IntN(4) > 0 {
		n = t.habit
	} else if t.habit >= 12 && t.habit <= 17 && w.IntN(4) > 0 {
		n = 0
	}
	if w.calm {
		n = 0
	}
	claims := func(kind Event) {
		t.claim, t.kind = Claim{ID: w.name("k"), Nonce: s.nonce, Session: s.id, Commit: w.name("c")}, kind
		if w.IntN(2) == 0 {
			s.mode = "idle"
		}
	}
	switch n {
	case 0, 1, 2:
		claims(EventFinish)
	case 3:
		claims(EventBlock)
	case 4, 5:
		claims(EventRejected)
	case 6, 7:
		s.mode = "idle"
	case 8:
		s.mode = "asks"
	case 9:
		t.session = nil
	default:
		if !t.gone && w.IntN(2) == 0 {
			w.apply(t, Progress{Head: w.name("c")})
		}
	}
}

// serve does one pass for a task, in the order of the spec.
func (w *world) serve(t *simTask) {
	if t.gone {
		return
	}
	if t.closed != "" && !t.r.State.Final() {
		w.apply(t, closing(t.closed))
	}
	w.readProofs(t)
	if t.r.State == Starting && t.r.Launched && t.r.Proven {
		w.apply(t, Input{Event: EventSessionSeen})
	}
	if t.kind != "" {
		state := t.r.ClaimState(t.claim)
		if _, ours := t.told[t.claim.Nonce]; state == ClaimOutdated && ours && slices.Contains(t.proofs, Proof{t.claim.Nonce, t.claim.Session}) {
			w.fail("%s discards the claim %+v, which has a hook proof", t.id, t.claim)
		}
		if state == ClaimCounts || state == ClaimOutdated {
			w.apply(t, Input{Event: t.kind, Claim: t.claim, Text: "claim"})
		}
	}
	w.observe(t)
	if ev := t.r.Timeout(w.now, t.run); ev != "" {
		if ev == EventLaunchFailed && slices.ContainsFunc(t.proofs, func(p Proof) bool { return p.Nonce == t.r.Nonce }) {
			w.fail("%s gives up a session that has a hook proof", t.id)
		}
		w.apply(t, Input{Event: ev, Attempt: t.r.Attempt})
	}
	if t.r.Running() && t.r.State != Merging && t.blobs != t.r.Told {
		var changedRules []rounds.Rule
		if t.r.State == Blocked && (t.r.BlockedBy == EventGatesFailed || t.r.BlockedBy == EventFindings) {
			changedRules = []rounds.Rule{{Kind: rounds.Gate, Name: "ga"}, {Kind: rounds.Gate, Name: "gb"}}
		}
		text := "changed to " + t.blobs.Spec
		t.owed = append(t.owed, text)
		w.apply(t, Input{Event: EventSpecChanged, Blobs: t.blobs, Text: text, ChangedRules: changedRules})
	}
	if !w.trouble(3) {
		w.start(t)
	}
	if t.r.State == MergeReady && !t.r.RetryAfter.After(w.now) {
		if !t.r.Lane && (w.calm || w.IntN(4) == 0) {
			w.apply(t, AcquireLane{Lanes: 1})
		}
		if t.r.Lane {
			part := t.r.LandingPart
			if part == "" && !w.calm && w.IntN(3) == 0 {
				part = "p1"
			}
			w.apply(t, Complete{Allowed: true, ProofCurrent: w.calm || w.IntN(3) > 0, Part: part})
		}
	}
	for _, e := range t.r.Due(w.now) {
		slow := !w.calm && (e.Kind == Stop && w.IntN(4) > 0 || e.Kind == Land && w.IntN(2) == 0) || w.trouble(3)
		if current, ok := t.r.Effect(e.Kind); ok && current == e && !slow {
			w.effect(t, e)
		}
	}
}

func (w *world) readProofs(t *simTask) {
	for _, p := range t.proofs {
		if t.r.ProofCounts(p, w.now) {
			t.owed = slices.DeleteFunc(t.owed, func(text string) bool { return slices.Contains(t.told[p.Nonce], text) })
			w.apply(t, p)
			t.repeats = 0
		}
	}
}

func (w *world) observe(t *simTask) {
	r := t.r
	if !r.Launched || r.Session.ID == "" || w.trouble(5) {
		return
	}
	in := Input{Attempt: r.Attempt}
	dealt := t.kind == "" || r.ClaimState(t.claim) == ClaimDealt
	switch s := t.session; {
	case r.State == Blocked && s != nil && s.woken && r.effect(Stop) < 0:
		s.woken = false
		in.Event = EventInputGiven
	case r.State == Starting && s == nil && !r.Proven:
		in.Event = EventLaunchFailed
	case r.State == Building && s == nil && dealt:
		in.Event = EventSessionLost
	case (r.State == Starting || r.State == Building) && s != nil && s.mode == "asks":
		in.Event, in.NoPrompt = EventNeedsInput, w.IntN(3) == 0
	case r.State == Building && s != nil && s.mode == "idle" && dealt:
		in.Event = EventIdle
	default:
		return
	}
	w.apply(t, in)
}

// start dispatches the task or launches its next session.
func (w *world) start(t *simTask) {
	f := w.facts()
	switch {
	case t.r.State == Planned && t.branch:
		w.apply(t, Input{Event: EventBranchFound, Branch: "spindle/" + t.id, Harness: "h", Blobs: t.blobs})
	case t.r.State == Planned:
		if res := w.apply(t, Input{Event: EventDispatch, Ready: true, MaxTasks: w.slots, Harness: "h", Blobs: t.blobs}); res.Row != "" {
			t.branch = true
		}
	case t.r.waitsForLaunch(f):
		if w.trouble(10) {
			c := LaunchRefused{Reason: "trust the folder"}
			if w.IntN(2) == 0 {
				c.Harness = "h"
			}
			w.apply(t, c)
			return
		}
		if w.harnesses["h"].Refusal.Reason != "" {
			w.apply(t, LaunchAccepted{"h"})
		}
		w.apply(t, Input{Event: EventLaunch, MaxTasks: w.slots, Harness: "h"})
	case (t.r.State == Starting || t.r.State == Reviewing) && t.r.Slot:
		w.apply(t, GiveSlotBack{})
	}
}

func (w *world) effect(t *simTask, e Effect) {
	begin := func() (int, bool) {
		res := w.apply(t, Begin{e.Kind})
		return t.r.Runs, res.Dropped == "" && res.Row == "" && !w.trouble(8) // serve may die here
	}
	switch e.Kind {
	case Launch:
		w.launch(t, e, begin)
	case Stop:
		if run, ok := begin(); ok {
			if w.trouble(6) {
				w.apply(t, TryAgain{Stop, run, "still there"})
				return
			}
			t.session = nil
			w.apply(t, Finished{Stop, run})
		}
	case CheckGates:
		run, ok := begin()
		if !ok {
			return
		}
		switch {
		case w.calm:
			w.apply(t, Input{Event: EventGatesPassed, Run: run, ReviewNeeded: t.r.Review == nil || !t.r.Review.Passed})
		case t.habit == 14 || t.habit == 15 || t.habit == 16 || t.habit == 17:
			w.apply(t, Input{Event: EventGatesPassed, Run: run, ReviewNeeded: true})
		case t.habit == 12 || t.habit == 13:
			// Habitually hit repeated failure or swing patterns.
			var rd rounds.Round
			if t.habit == 12 {
				rd = gateRound("gc", "")
			} else if len(t.r.Rounds)%2 == 0 {
				rd = gateRound("ga", "gb")
			} else {
				rd = gateRound("gb", "ga")
			}
			w.apply(t, Input{Event: EventGatesFailed, Run: run, Round: rd, Text: "failed"})
		case w.trouble(8):
			w.apply(t, Input{Event: EventGateError, Run: run, Text: "timeout"})
		case w.trouble(8):
			w.apply(t, Input{Event: EventMainBroken, Run: run, Text: "broken main"})
		case w.trouble(8):
			w.apply(t, Input{Event: EventConflict, Run: run, NoResolveConflicts: w.IntN(4) == 0, Text: "a.go"})
		case w.trouble(10):
			w.apply(t, Input{Event: EventPublishFail, Run: run, NoAnswer: w.IntN(2) == 0, Text: "remote check"})
		case w.IntN(3) == 0:
			var rd rounds.Round
			switch w.IntN(3) {
			case 0:
				rd = gateRound("ga", "gb")
			case 1:
				rd = gateRound("gb", "ga")
			default:
				rd = gateRound("gc", "")
			}
			w.apply(t, Input{Event: EventGatesFailed, Run: run, Round: rd, Text: "failed"})
		default:
			w.apply(t, Input{Event: EventGatesPassed, Run: run, ReviewNeeded: t.r.LandingPart != "" || w.IntN(2) == 0})
		}
	case Review:
		run, ok := begin()
		if !ok {
			return
		}
		switch {
		case w.calm:
			w.apply(t, Input{Event: EventReviewPassed, Run: run, Review: &ReviewState{Key: "rk", Passed: true, At: w.now}})
		case t.habit == 14 || t.habit == 15 || t.habit == 17:
			var rd rounds.Round
			if t.habit == 14 || t.habit == 17 {
				rd = gateRound("gc", "")
			} else if len(t.r.Rounds)%2 == 0 {
				rd = gateRound("ga", "gb")
			} else {
				rd = gateRound("gb", "ga")
			}
			w.apply(t, Input{Event: EventFindings, Run: run, Round: rd, Review: &ReviewState{Key: "rk", Passed: false, At: w.now}, Text: "finding"})
		case t.habit == 16 || w.trouble(4):
			w.apply(t, Input{Event: EventReviewerLost, Run: run, Text: "reviewer crashed"})
		case w.IntN(3) == 0:
			var rd rounds.Round
			switch w.IntN(3) {
			case 0:
				rd = gateRound("ga", "gb")
			case 1:
				rd = gateRound("gb", "ga")
			default:
				rd = gateRound("gc", "")
			}
			w.apply(t, Input{Event: EventFindings, Run: run, Round: rd, Review: &ReviewState{Key: "rk", Passed: false, At: w.now}, Text: "finding"})
		default:
			w.apply(t, Input{Event: EventReviewPassed, Run: run, Review: &ReviewState{Key: "rk", Passed: true, At: w.now}})
		}
	case Land:
		run, ok := begin()
		if !ok {
			return
		}
		if t.r.LandingPart != "" && !w.calm && !w.offline && w.IntN(2) == 0 {
			w.apply(t, Input{Event: EventPartOnMain, Run: run, Condition: t.r.LandingPart, Commit: w.name("c")})
			return
		}
		switch {
		case w.calm:
			if t.r.LandingPart != "" {
				w.apply(t, Input{Event: EventPartOnMain, Run: run, Condition: t.r.LandingPart, Commit: w.name("c")})
			} else {
				t.closed, t.pr = task.Done, ""
			}
		case w.offline:
			w.apply(t, Input{Event: EventPublishFail, Run: run, NoAnswer: true, Text: "no answer"})
		case w.trouble(8):
			w.apply(t, Input{Event: EventPublishFail, Run: run, Text: "rejected"})
		case w.trouble(4):
			w.apply(t, Input{Event: EventMainMoved, Run: run})
		default:
			t.closed, t.pr = task.Done, ""
		}
	case Publish:
		run, ok := begin()
		if !ok {
			return
		}
		commit := w.name("m")
		w.apply(t, Built{Run: run, Commit: commit, Base: "b"})
		switch {
		case w.offline:
			w.apply(t, Input{Event: EventPublishFail, Run: run, NoAnswer: true})
		case w.trouble(10):
			w.apply(t, Input{Event: EventPublishFail, Run: run, Text: "forbidden"})
		default:
			t.pr = commit
			if !w.trouble(8) {
				w.apply(t, Published{Run: run, Ref: "pr/" + commit})
			}
		}
	case Withdraw:
		run, ok := begin()
		if !ok {
			return
		}
		switch _, next := t.r.Effect(Publish); {
		case w.offline && next:
			w.apply(t, Input{Event: EventPublishFail, Run: run, NoAnswer: true})
		case w.offline:
			w.apply(t, TryAgain{Withdraw, run, "no answer"})
		default:
			t.pr = ""
			w.apply(t, Finished{Withdraw, run})
		}
	case Cleanup:
		if run, ok := begin(); ok {
			if w.offline {
				w.apply(t, TryAgain{Cleanup, run, "no answer"})
				if len(t.r.Due(w.now)) > 0 {
					w.fail("%s cleans up again at once", t.id)
				}
				return
			}
			if w.trouble(4) {
				w.apply(t, CleanedUp{Run: run, Kept: "the worktree is not clean"})
				return
			}
			t.session, t.pr, t.branch = nil, "", false
			w.apply(t, CleanedUp{Run: run})
		}
	}
}

// launch takes the steps of a launch. A run that died after its start is
// adopted if the hook proof of its attempt is there, also if its session has
// ended.
func (w *world) launch(t *simTask, e Effect, begin func() (int, bool)) {
	if e.Run != 0 && t.r.Launched {
		if t.run == e.Run {
			return // the start hangs until its limit
		}
		if i := slices.IndexFunc(t.proofs, func(p Proof) bool { return p.Nonce == t.r.Nonce }); i >= 0 {
			w.apply(t, Started{e.Run, Session{"h", t.proofs[i].Session}})
			return
		}
		if t.session != nil && t.session.nonce == t.r.Nonce {
			t.starts-- // the crash repeats this start, not a failure
			if t.repeats++; t.repeats > DefaultLimits().Interruptions+1 {
				w.fail("%s: %d crashes in a row repeated the start", t.id, t.repeats)
			}
		}
	}
	run, ok := begin()
	if !ok {
		return
	}
	t.run = run
	switch {
	case w.trouble(15):
		w.apply(t, Input{Event: EventSetupFailed, Run: run, Text: "exit 1"})
		return
	case t.session != nil && w.trouble(8):
		w.apply(t, Input{Event: EventWorktreeBusy, Run: run, Text: t.session.id})
		return
	case w.trouble(15):
		w.apply(t, Input{Event: EventLaunchFailed, Run: run, Text: "the session list cannot be read"})
		return
	}
	w.meanwhile(t)
	t.session = nil
	w.readProofs(t)
	if t.kind != "" && t.r.ClaimState(t.claim) == ClaimCounts {
		w.apply(t, Finished{Launch, run})
		return
	}
	nonce := w.name("n")
	if w.apply(t, Launched{Run: run, Nonce: nonce, Head: "c", Lease: time.Hour}).Dropped != "" {
		return
	}
	t.told[nonce] = nil
	for _, m := range t.r.Messages() {
		t.told[nonce] = append(t.told[nonce], m.Text)
	}
	switch {
	case w.trouble(12):
		t.run = 0 // serve dies
		return
	case w.trouble(20):
		w.apply(t, LaunchRefused{Run: run, Harness: "h", Reason: "trust the folder"})
		return
	}
	t.session = &simSession{id: w.name("s"), nonce: nonce, hooks: !w.trouble(12), mode: "works"}
	t.starts++
	id := t.session.id
	if w.away {
		t.session = nil
	}
	switch {
	case !w.trouble(10):
		w.apply(t, Started{run, Session{"h", id}})
	case w.IntN(2) == 0:
		t.run = 0 // serve dies, else the start hangs
	}
}

// meanwhile lets the old session and the other tasks go on while the setup of a
// launch runs.
func (w *world) meanwhile(t *simTask) {
	if !w.trouble(2) {
		return
	}
	t.busy = true
	defer func() { t.busy = false }()
	for range 1 + w.IntN(4) {
		w.agent(t)
		if other := w.tasks[w.IntN(len(w.tasks))]; !other.busy {
			w.agent(other)
			w.serve(other)
		}
	}
}
