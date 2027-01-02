// Package taskstatus writes the text of `spindle status` for the task graph.
// It is pure: it gets plain values, and never reads a file, runs a command or
// asks for the time.
//
// Lines fit in Input.Width. Only a command, a path or an address may be
// longer, because it is of no use when it is cut. A line that starts with "> "
// repeats what an agent, a file, a command or a server said. So only
// spindle's own lines look like commands to run.
package taskstatus

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
)

// Input is what both texts are made of. Every field may be empty.
type Input struct {
	Now time.Time
	// Width is the width of the terminal in cells. 0 and more than 100 count as
	// 100, less than 40 as 40.
	Width   int
	Serving bool // spindle serve runs
	Graph   *task.Graph
	// Live is what the caller also gives to Graph.Views. A running task that is
	// missing in it is added from its record.
	Live    task.Live
	Records []lifecycle.Record
	// Unreadable holds the records that Records does not, SetAside the copies
	// of those whose task started over.
	Unreadable []*lifecycle.UnreadableError
	SetAside   []lifecycle.Copy
	Harnesses  lifecycle.Harnesses
	// Faults are the reasons why no new task starts at all, with the way out,
	// such as an invalid .spindle.toml.
	Faults []string
	// Refused says why a task that has no record may not start, with the way
	// out, such as an unknown profile. The key is the task id.
	Refused map[string]string
	// Open holds the command that opens the session of a task, by task id.
	Open map[string]string
	// Decisions holds the mergepolicy decision for merge_ready tasks, by task id.
	Decisions map[string]mergepolicy.Decision
	// Conditions holds the human conditions (and part landing statuses) of
	// open tasks that declare accept.human entries, by task id.
	Conditions map[string][]ConditionStatus
	// PolicyWarnings lists change types in .spindle.toml that have no paths line.
	PolicyWarnings []string
	// PluginWarnings lists advisory plugin configuration warnings (such as
	// unbound required capabilities).
	PluginWarnings []string
	// AutoLand reports whether a landing backend is active.
	AutoLand bool
	// Telemetry holds the rolling behavioral telemetry summary when records
	// exist. Nil or zero records omits the telemetry section completely unless
	// BlendedTelemetry provides cold-start priors.
	Telemetry *telemetry.Summary
	// BlendedTelemetry holds the Bayesian-blended summary combining
	// model-priors.json with local telemetry.jsonl.
	BlendedTelemetry *telemetry.BlendedSummary
	// By says who asks. The valid commands depend on it. Empty is the user.
	By lifecycle.Role
}

// ConditionStatus summarizes one human condition of a task for status output.
type ConditionStatus struct {
	Name   string
	Rule   string
	Part   bool
	Status string // "pending", "approved", or "landed"
	Files  []string
}

// place is the one group in which a task is counted.
type place int

const (
	onPerson place = iota
	running
	ready
	held
	waiting
	stub
	invalid
	gone // has a record of open work, but is not open on trunk any more
	over // closed, and only the cleanup is left
)

// item is one task with all that is known about it.
type item struct {
	id       string
	place    place
	title    string
	entry    task.Entry
	inTree   bool // it is an open task of the graph
	priority bool // trunk-repair priority task (goes first)
	// record is nil for a task that has not started, or is open again.
	record *lifecycle.Record
	// closed is the record of a task that is open again. It says nothing about
	// the open task, and spindle serve drops it.
	closed *lifecycle.Record
	// refused is why a task without a record may not start.
	refused    string
	wait       lifecycle.Wait
	unreadable *lifecycle.UnreadableError
}

// board is the input with every task in its place.
type board struct {
	Input
	items []*item // in the order of the graph, then the tasks that left it
	byID  map[string]*item
}

func newBoard(in Input) *board {
	if in.Graph == nil {
		in.Graph = task.NewGraph(nil, nil)
	}
	b := &board{Input: in, byID: map[string]*item{}}
	live := completeLive(in)
	for _, e := range in.Graph.Views(live) {
		t, _ := in.Graph.Task(e.ID)
		prio := t.TrunkRepair || slices.Contains(live.Priority, e.ID)
		b.add(&item{id: e.ID, place: placeOf(e.View), title: t.Title, entry: e, inTree: true, priority: prio})
	}
	facts := lifecycle.Facts{Now: in.Now, Harnesses: in.Harnesses}
	for _, r := range in.Records {
		if r.State == lifecycle.Planned {
			continue // only the graph knows its place
		}
		it := b.item(r.Task)
		if it.inTree && r.State.Final() {
			it.closed = &r
			continue
		}
		it.record, it.wait = &r, r.Waiting(facts)
		switch {
		case !it.inTree && !r.State.Final():
			it.place = gone
		case b.waitsForApproval(it):
			it.place = onPerson
		case b.AutoLand && r.State == lifecycle.MergeReady:
			it.place = running
		case it.wait.For == lifecycle.ForPerson && !b.refusedByHarness(it):
			it.place = onPerson
		case r.State.Final():
			it.place = over
		default:
			it.place = running
		}
	}
	for _, u := range in.Unreadable {
		it := b.item(u.Task)
		it.unreadable, it.place = u, onPerson
	}
	for _, it := range b.items {
		reason := in.Refused[it.id]
		if reason != "" && it.inTree && it.record == nil && it.unreadable == nil && it.place != invalid {
			it.refused, it.place = reason, onPerson
		}
	}
	return b
}

func (b *board) add(it *item) {
	b.items = append(b.items, it)
	b.byID[it.id] = it
}

// item returns the task with the given id. One that is not in the graph was
// closed, or its folder was removed.
func (b *board) item(id string) *item {
	if _, ok := b.byID[id]; !ok {
		b.add(&item{id: id})
	}
	return b.byID[id]
}

// completeLive adds the running tasks that the caller left out. A task whose
// record cannot be read may have a session, so it counts as running.
func completeLive(in Input) task.Live {
	liveNow := in.Live.Now
	if liveNow.IsZero() {
		liveNow = in.Now
	}
	live := task.Live{
		Running:  slices.Clone(in.Live.Running),
		Shared:   in.Live.Shared,
		Priority: slices.Clone(in.Live.Priority),
		Now:      liveNow,
		Meta:     in.Live.Meta,
		Schedule: in.Live.Schedule,
	}
	add := func(r task.Running) {
		if !slices.ContainsFunc(live.Running, func(old task.Running) bool { return old.ID == r.ID }) {
			live.Running = append(live.Running, r)
		}
	}
	for _, r := range in.Records {
		if r.Running() {
			add(task.Running{ID: r.Task, WaitsForPerson: r.WaitsForPerson(), LandedParts: slices.Clone(r.LandedParts)})
		}
	}
	for _, u := range in.Unreadable {
		add(task.Running{ID: u.Task})
	}
	return live
}

func placeOf(v task.View) place {
	switch v {
	case task.Invalid:
		return invalid
	case task.Stub:
		return stub
	case task.InProgress:
		return running
	case task.Waiting:
		return waiting
	case task.Held:
		return held
	case task.Ready:
		return ready
	}
	return waiting
}

// hasPendingCondition reports whether id has any human condition still pending
// approval.
func (b *board) hasPendingCondition(id string) bool {
	return slices.ContainsFunc(b.Conditions[id], func(c ConditionStatus) bool { return c.Status == "pending" })
}

// waitsForApproval reports whether a merge_ready task is held back by merge
// policy or pending human conditions and does not yet have current approval.
func (b *board) waitsForApproval(it *item) bool {
	if it.record == nil || it.record.State != lifecycle.MergeReady {
		return false
	}
	if b.hasPendingCondition(it.id) {
		return true
	}
	dec, ok := b.Decisions[it.id]
	if !ok || !dec.Waits {
		return false
	}
	if it.record.Candidate != nil && it.record.Candidate.ReviewKey != "" &&
		it.record.Approval.ReviewKey == it.record.Candidate.ReviewKey {
		return false
	}
	return true
}

// refusedByHarness reports whether the task waits only because its harness
// refuses every launch. The entry of the harness says so once for all tasks.
func (b *board) refusedByHarness(it *item) bool {
	reason := b.Harnesses[it.record.Harness].Refusal.Reason
	return it.record.State == lifecycle.Starting && reason != "" && it.wait.Text == reason
}

// in returns the tasks of one place. Ready and held tasks keep Graph.Views
// dispatch order; other places sort by trunk-repair priority, then unblocks
// descending, then id ascending.
func (b *board) in(p place) []*item {
	var out []*item
	for _, it := range b.items {
		if it.place == p {
			out = append(out, it)
		}
	}
	if p == ready || p == held {
		return out
	}
	slices.SortStableFunc(out, func(x, y *item) int {
		if x.priority != y.priority {
			if x.priority {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(y.entry.Unblocks, x.entry.Unblocks), cmp.Compare(x.id, y.id))
	})
	return out
}

// openNeeds lists the open tasks or unapproved conditions that a task needs, sorted.
func (b *board) openNeeds(id string) []string {
	return b.Graph.OpenNeeds(id)
}

func (b *board) needs(id string) []string {
	t, _ := b.Graph.Task(id)
	return slices.Compact(slices.Sorted(slices.Values(t.Needs)))
}

// neededBy lists the open tasks that name this one (or one of its conditions)
// in their needs, sorted.
func (b *board) neededBy(id string) []string {
	var out []string
	for _, it := range b.items {
		if slices.ContainsFunc(b.needs(it.id), func(n string) bool {
			taskID, _, _ := task.SplitID(n)
			return taskID == id
		}) {
			out = append(out, it.id)
		}
	}
	slices.Sort(out)
	return out
}

// holdsStarts says what keeps ready tasks from starting, or "".
func (b *board) holdsStarts() string {
	var why []string
	if !b.Serving {
		why = append(why, "spindle serve is not running")
	}
	if len(b.Faults) > 0 {
		why = append(why, "a fault holds back every new task")
	}
	for _, name := range slices.Sorted(maps.Keys(b.Harnesses)) {
		if h := b.Harnesses[name]; h.Stopped() || h.Refusal.Reason != "" {
			why = append(why, name+" starts no sessions")
		}
	}
	return strings.Join(why, "; ")
}
