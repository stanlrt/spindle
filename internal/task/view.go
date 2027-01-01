package task

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TaskMeta holds git-derived metadata for an open task.
type TaskMeta struct {
	Author   string    // normalized lowercase email or name; "" if unknown
	QueuedAt time.Time // earliest time task appeared on trunk; zero if unknown
}

// SchedulePolicy configures aging and cross-author fair-share in Graph.Views.
// A zero SchedulePolicy disables both aging and fair-share for backward
// compatibility.
type SchedulePolicy struct {
	AgingWindow time.Duration // <=0 disables aging; dispatch passes ScheduleConfig.AgingWindow (default 30m)
	FairShare   bool          // when true, interleave tasks across authors within each score band
}

// View is the place of an open task in the graph.
type View string

// The views. The first one that fits counts.
const (
	Invalid View = "invalid" // breaks a rule, is in a cycle, or needs an invalid task
	Stub    View = "stub"    // has no spec
	// InProgress is a task that already has a run. Its state is known to the
	// caller, and it never starts again.
	InProgress View = "in progress"
	Waiting    View = "waiting" // a need is not closed
	Held       View = "held"    // must not start beside a task in progress, or before a held one
	Ready      View = "ready"   // can start when a slot is free
)

// Live is what the graph must know about running work.
type Live struct {
	Running []Running
	// Shared holds the globs whose files never cause a collision.
	Shared []string
	// Priority lists task IDs that repair trunk and therefore sort first and
	// are never held by footprint collisions (in addition to Task.TrunkRepair).
	Priority []string
	// Now is the reference clock for aging calculations. Zero disables aging.
	Now time.Time
	// Meta holds optional per-task git metadata (author and earliest queued time).
	Meta map[string]TaskMeta
	// Schedule configures aging and fair-share ordering.
	Schedule SchedulePolicy
}

// Running is a task in progress.
type Running struct {
	ID string
	// Changed lists the files that its branch has changed.
	Changed []string
	// LandedParts lists the names of parts of this task that have already
	// landed on trunk (in addition to parts recorded as approved in closed/).
	LandedParts []string
	// WaitsForPerson is set while only a person can move the task on. It then
	// covers only its changed files.
	WaitsForPerson bool
	// Unknown is set when nobody can tell what its branch has changed. It then
	// covers everything.
	Unknown bool
}

// Entry is one open task with its view.
type Entry struct {
	ID     string
	View   View
	Reason string
	// Holders lists the tasks that a held task waits for.
	Holders []string
	// Unblocks counts the open tasks that need this one, also through others.
	Unblocks int
	// Priority is the task's declared priority ("", "high", or "urgent").
	Priority Priority
	// Aged reports whether wait-time aging boosted this task's effective score.
	Aged bool
	// EffectiveScore is base priority (high=1, normal=0) plus any aging boost.
	EffectiveScore int
}

// EffectiveScore computes the Tier-2 effective scheduling score (base priority
// plus wait-time aging boost) and whether aging boosted the score.
func EffectiveScore(prio Priority, queuedAt, now time.Time, agingWindow time.Duration) (score int, aged bool) {
	if prio == PriorityHigh {
		score = 1
	}
	if agingWindow > 0 && !now.IsZero() && !queuedAt.IsZero() {
		if wait := now.Sub(queuedAt); wait > 0 {
			if boost := int(wait / agingWindow); boost > 0 {
				score += boost
				aged = true
			}
		}
	}
	return score, aged
}

func compareQueuedAt(a, b time.Time) int {
	az, bz := a.IsZero(), b.IsZero()
	if az && bz {
		return 0
	}
	if az != bz {
		if !az {
			return -1
		}
		return 1
	}
	if a.Before(b) {
		return -1
	}
	if a.After(b) {
		return 1
	}
	return 0
}

// Collision is another task and what the two have in common.
type Collision struct {
	ID  string
	Why string
}

// Views returns every open task in the order in which they should start:
// Tier 0 (trunk-repair upkeep / live.Priority), Tier 1 (urgent hotfix),
// then Tier 2 (high/normal with optional aging + cross-author fair-share),
// breaking ties by Unblocks desc, QueuedAt asc, ID asc. Two ready tasks may
// collide with each other, so a caller starts the first ready one, adds it to
// live and asks again.
func (g *Graph) Views(live Live) []Entry {
	running := map[string]bool{}
	for _, r := range live.Running {
		running[r.ID] = true
	}

	type sortItem struct {
		entry      Entry
		tier       int
		author     string
		authorRank int
		queuedAt   time.Time
	}

	items := make([]sortItem, len(g.nodes))
	for i, n := range g.nodes {
		e := n.entry(running[n.ID])
		e.Priority = n.Priority
		meta := live.Meta[n.ID]
		tier := 2
		switch {
		case g.isPriority(n.ID, live):
			tier = 0
		case n.Priority == PriorityUrgent:
			tier = 1
		default:
			e.EffectiveScore, e.Aged = EffectiveScore(n.Priority, meta.QueuedAt, live.Now, live.Schedule.AgingWindow)
		}
		items[i] = sortItem{
			entry:    e,
			tier:     tier,
			author:   meta.Author,
			queuedAt: meta.QueuedAt,
		}
	}

	if live.Schedule.FairShare {
		activeByAuthor := map[string]int{}
		for _, r := range live.Running {
			if r.WaitsForPerson {
				continue
			}
			if a := live.Meta[r.ID].Author; a != "" {
				activeByAuthor[a]++
			}
		}

		type bucketKey struct {
			score  int
			ready  bool
			author string
		}
		buckets := map[bucketKey][]int{}
		for i, it := range items {
			if it.tier != 2 {
				continue
			}
			k := bucketKey{score: it.entry.EffectiveScore, ready: it.entry.View == Ready, author: it.author}
			buckets[k] = append(buckets[k], i)
		}
		for k, idxs := range buckets {
			slices.SortFunc(idxs, func(i, j int) int {
				a, b := items[i], items[j]
				if c := cmp.Compare(b.entry.Unblocks, a.entry.Unblocks); c != 0 {
					return c
				}
				if c := compareQueuedAt(a.queuedAt, b.queuedAt); c != 0 {
					return c
				}
				return cmp.Compare(a.entry.ID, b.entry.ID)
			})
			base := 0
			if k.author != "" {
				base = activeByAuthor[k.author]
			}
			for pos, idx := range idxs {
				items[idx].authorRank = base + pos
			}
		}
	}

	slices.SortFunc(items, func(a, b sortItem) int {
		if c := cmp.Compare(a.tier, b.tier); c != 0 {
			return c
		}
		if a.tier == 2 {
			if c := cmp.Compare(b.entry.EffectiveScore, a.entry.EffectiveScore); c != 0 {
				return c
			}
			if live.Schedule.FairShare {
				if c := cmp.Compare(a.authorRank, b.authorRank); c != 0 {
					return c
				}
			}
		}
		if c := cmp.Compare(b.entry.Unblocks, a.entry.Unblocks); c != 0 {
			return c
		}
		if c := compareQueuedAt(a.queuedAt, b.queuedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.entry.ID, b.entry.ID)
	})

	entries := make([]Entry, len(items))
	for i, it := range items {
		entries[i] = it.entry
	}
	g.hold(entries, live)
	return entries
}

func (g *Graph) isPriority(id string, live Live) bool {
	if i, ok := g.index[id]; ok && g.nodes[i].TrunkRepair {
		return true
	}
	return slices.Contains(live.Priority, id)
}

// entry gives the view of a task as far as it does not depend on collisions.
func (n *node) entry(running bool) Entry {
	e := Entry{ID: n.ID, View: Ready, Reason: "can start when a slot is free", Unblocks: n.unblocks}
	switch {
	case len(n.problems) > 0:
		e.View, e.Reason = Invalid, n.problems[0].Error()
	case n.Stub:
		e.View, e.Reason = Stub, "has no spec.md"
	case running:
		e.View, e.Reason = InProgress, "is in progress"
	case len(n.open) > 0:
		e.View, e.Reason = Waiting, "needs "+strings.Join(n.open, ", ")
	}
	return e
}

// hold turns ready entries into held ones. The first task in the order
// reserves its files when it is held: later tasks that collide with it may
// not start, or a sweep would wait forever. The reservation ends when one of
// its holders waits for a person, because that can take any time.
func (g *Graph) hold(entries []Entry, live Live) {
	holders := g.holders(live)
	reserved := ""
	first := true
	for i := range entries {
		e := &entries[i]
		if e.View != Ready {
			continue
		}
		if g.isPriority(e.ID, live) {
			// Trunk-repair upkeep tasks go first and are never held by
			// footprint collisions or reservations.
			continue
		}
		own := g.touches(e.ID, live.Shared)
		waits := e.holdByRunning(own.globs, holders)
		if first && e.View == Held && !waits {
			reserved = e.ID
		}
		first = false
		if e.View == Ready && reserved != "" {
			e.holdByReserved(own.globs, reserved, g.touches(reserved, live.Shared))
		}
	}
}

// holder is a task in progress with its present footprint.
type holder struct {
	Running
	footprint
}

func (g *Graph) holders(live Live) []holder {
	var out []holder
	for _, r := range live.Running {
		out = append(out, holder{r, g.runningFootprint(r, live.Shared)})
	}
	return out
}

// holdByRunning holds e when its globs collide with tasks in progress. It
// reports whether one of them waits for a person.
func (e *Entry) holdByRunning(globs []string, holders []holder) (waits bool) {
	var why []string
	for _, h := range holders {
		if on := h.collide(globs); on != "" {
			e.View = Held
			e.Holders = append(e.Holders, h.ID)
			why = append(why, h.ID+": "+on)
			waits = waits || h.WaitsForPerson
		}
	}
	if e.View == Held {
		e.Reason = "collides with " + strings.Join(why, "; ")
	}
	return waits
}

func (e *Entry) holdByReserved(globs []string, reserved string, f footprint) {
	if on := f.collide(globs); on != "" {
		e.View, e.Holders = Held, []string{reserved}
		e.Reason = fmt.Sprintf("%s goes first and collides on %s", reserved, on)
	}
}

// Collisions returns the other tasks that the open task id collides with,
// sorted by id. A task in progress counts with its present footprint, any
// other open task with its touches. The task id itself counts with its touches,
// also when it is in progress.
func (g *Graph) Collisions(id string, live Live) []Collision {
	if _, ok := g.index[id]; !ok {
		return nil
	}
	others := map[string]footprint{}
	for _, n := range g.nodes {
		others[n.ID] = g.touches(n.ID, live.Shared)
	}
	for _, h := range g.holders(live) {
		others[h.ID] = h.footprint
	}
	delete(others, id)
	own := g.touches(id, live.Shared).globs
	var out []Collision
	for other, f := range others {
		if on := f.collide(own); on != "" {
			out = append(out, Collision{ID: other, Why: on})
		}
	}
	slices.SortFunc(out, func(a, b Collision) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// touches is the footprint of a task that has not started.
func (g *Graph) touches(id string, shared []string) footprint {
	t, _ := g.Task(id)
	return newFootprint(t.Touches, nil, shared)
}

// TouchesOverlap returns what open tasks a and b collide on in their touches
// globs (ignoring shared globs), matching Serve's hold-back collision check,
// or "" when they are disjoint.
func (g *Graph) TouchesOverlap(a, b string, shared []string) string {
	if _, ok := g.index[a]; !ok {
		return ""
	}
	if _, ok := g.index[b]; !ok {
		return ""
	}
	fa := g.touches(a, shared)
	fb := g.touches(b, shared)
	return fb.collide(fa.globs)
}

// runningFootprint is the footprint of a task in progress. The folder may
// already be gone from trunk; the changed files still count then. A task whose
// touches are damaged on trunk covers everything, because it started with
// touches that nobody can read here. Landed parts leave the footprint.
func (g *Graph) runningFootprint(r Running, shared []string) footprint {
	i, open := g.index[r.ID]
	var landedGlobs []string
	if open {
		reopened := g.reopenedParts[r.ID]
		landed := slices.Clone(g.approvedParts[r.ID])
		for _, name := range r.LandedParts {
			if !slices.Contains(reopened, name) && !slices.Contains(landed, name) {
				landed = append(landed, name)
			}
		}
		for _, name := range landed {
			if a, ok := g.nodes[i].HumanCondition(name); ok && len(a.Files) > 0 {
				landedGlobs = append(landedGlobs, a.Files...)
			}
		}
	}
	switch {
	case r.Unknown:
		return newFootprint([]string{"**"}, r.Changed, shared)
	case r.WaitsForPerson || !open:
		return newFootprint(nil, r.Changed, shared, landedGlobs...)
	case !g.nodes[i].touchesReadable():
		return newFootprint([]string{"**"}, r.Changed, shared)
	}
	return newFootprint(g.nodes[i].Touches, r.Changed, shared, landedGlobs...)
}
