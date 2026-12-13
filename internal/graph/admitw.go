package graph

import (
	"fmt"
	"slices"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// IsWriter reports whether a role writes code: implementers and fixers.
func IsWriter(r model.Role) bool {
	return r == model.RoleImplementer || r == model.RoleFixer
}

// HoldWriters caps how many writers run at once. Running writers are the
// live running implement and fix records in rs. Ready writer steps beyond
// max minus that count, in printed order, move from d.Ready to d.Held. When
// no ready step is left and a step is held, it adds one Waiting line per
// running writer, sorted by id, so the decision is a wait.
func HoldWriters(d *Decision, rs *state.RunState, max int) {
	var running []string
	for id, rec := range rs.Steps {
		if rec != nil && rec.State == state.StepRunning && IsWriter(rec.Role) {
			running = append(running, id)
		}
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
