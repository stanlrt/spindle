package lifecycle

import (
	"cmp"
	"slices"
)

// Slots tells how many of the max_tasks slots are taken.
type Slots struct {
	// Used counts the tasks that hold one. It may exceed max_tasks, because a
	// person can wake a session at any time.
	Used int
	// Waiting counts the tasks in starting that hold none and may have the next.
	Waiting int
}

// CountSlots counts over all records of the repository.
func CountSlots(records []Record, f Facts) Slots {
	var n Slots
	for _, r := range records {
		switch {
		case r.Slot:
			n.Used++
		case r.waitsForLaunch(f):
			n.Waiting++
		}
	}
	return n
}

// ToLaunch returns the tasks that wait for a launch and may have one, in the
// order in which they get the free slots. Those that hold a slot come first.
// New tasks get only what these leave. A task whose profile names another
// harness by now needs LaunchAccepted first.
func ToLaunch(records []Record, f Facts) []string {
	var rs []Record
	for _, r := range records {
		if r.waitsForLaunch(f) {
			rs = append(rs, r)
		}
	}
	slices.SortFunc(rs, func(a, b Record) int {
		if a.Slot != b.Slot {
			if a.Slot {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Task, b.Task)
	})
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.Task)
	}
	return ids
}

// CountLanes counts how many tasks currently hold a landing lane.
func CountLanes(records []Record) int {
	n := 0
	for _, r := range records {
		if r.Lane {
			n++
		}
	}
	return n
}

// waitsForLaunch reports whether only a slot is missing for a launch.
func (r Record) waitsForLaunch(f Facts) bool {
	switch r.State {
	case Starting:
		return !r.Launched && r.effect(Launch) < 0 && r.mayStart(f)
	case Reviewing:
		return r.effect(Review) < 0 && r.mayStart(f)
	case Planned, Building, Checking, MergeReady, Merging, Blocked, Done, Cancelled:
	}
	return false
}

// activeHarness returns the harness governing the task's current state:
// ReviewHarness when in Reviewing (if set), otherwise Harness.
func (r Record) activeHarness() string {
	if r.State == Reviewing && r.ReviewHarness != "" {
		return r.ReviewHarness
	}
	return r.Harness
}

// harnessAllows reports whether no stop of its harness holds the task back.
func (r Record) harnessAllows(f Facts) bool { return f.Harnesses[r.activeHarness()].allows(r.Task) }

// mayStart reports whether nothing refuses a session for the task.
func (r Record) mayStart(f Facts) bool {
	return f.Harnesses.mayStart(r.activeHarness(), r.Task, f) && !r.Refusal.waits(f.Now, f.Limits.Retry)
}
