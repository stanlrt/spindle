package graph

import (
	"fmt"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// IsWriter reports whether a role writes code: implementers and fixers.
func IsWriter(r model.Role) bool {
	return r == model.RoleImplementer || r == model.RoleFixer
}

// undispatchedHold is how long an issued writer with no dispatch fact keeps
// its writer slot (R4). Past it the slot frees, so an agent the controller
// never dispatched stops holding the other writers back.
const undispatchedHold = 5 * time.Minute

// hasDispatchFact reports that some record of the run has a dispatch fact:
// the gate that undispatched and HoldWriters apply.
func hasDispatchFact(rs *state.RunState) bool {
	for _, rec := range rs.Steps {
		if rec != nil && rec.Dispatched != nil {
			return true
		}
	}
	return false
}

// HoldWriters caps how many writers run at once. Running writers are the
// live running implement and fix records in rs. When some record of the run
// has a dispatch fact (the gate undispatched uses), a running writer counts
// only when it is dispatched, resumed, or issued less than undispatchedHold
// before now; a run with no dispatch fact counts every running writer. Ready
// writer steps beyond max minus that count, in printed order, move from
// d.Ready to d.Held. When no ready step is left and a step is held, it adds
// one Waiting line per running writer, sorted by id, so the decision is a
// wait.
func HoldWriters(d *Decision, rs *state.RunState, max int, now time.Time) {
	gated := hasDispatchFact(rs)
	var running []string
	for id, rec := range rs.Steps {
		if rec == nil || rec.State != state.StepRunning || !IsWriter(rec.Role) {
			continue
		}
		if gated && rec.Dispatched == nil && rec.Resume == "" && now.Sub(rec.Started) >= undispatchedHold {
			continue
		}
		running = append(running, id)
	}
	free := max - len(running)
	var ready []Action
	for _, a := range d.Ready {
		if !IsWriter(a.Step.Role) {
			ready = append(ready, a)
			continue
		}
		if free > 0 {
			free--
			ready = append(ready, a)
			continue
		}
		d.Held = append(d.Held, fmt.Sprintf("%s: writer admission: %d running, max_writers %d", a.Step.ID, len(running), max))
	}
	if len(d.Held) == 0 {
		return
	}
	d.Ready = ready
	if len(d.Ready) == 0 {
		slices.Sort(running)
		for _, id := range running {
			d.Waiting = append(d.Waiting, id+": running (holds writer admission)")
		}
	}
}
