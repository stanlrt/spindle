package graph

import "github.com/stanlrt/spindle/internal/state"

// runCtx is what run chart actions and guards see: the decision walker, the
// stored chart state, the event being processed, the events raised in this
// pass and the effects the engine performs after it.
//
// ev is the external event of the current macrostep: the chart pass (4.7)
// sets it before chart.Step(cfg, ev.Name, c), and guards read its payload.
// The kernel does not tell the context which raised event it processes, so
// a row that needs the kind of a raised plan-adopted reads the last entry of
// raised. Guards that read the configuration (In) read chart.Config, which
// the chart pass keeps current between macrosteps.
type runCtx struct {
	*walker
	chart   *state.ChartState
	ev      RunEvent
	raised  []RunEvent
	pending []string
	effects []RunEffect
	// planNote is Decision.PlanNote of this pass (S17.4).
	planNote string
}

// effect records e for the engine to perform.
func (c *runCtx) effect(e RunEffect) {
	c.effects = append(c.effects, e)
}

// ledger records a ledger event effect; the engine keys it.
func (c *runCtx) ledger(kind, step, text string) {
	c.effect(RunEffect{Kind: RunEffectLedger, Step: step,
		Event: state.LedgerEvent{Kind: kind, Step: step, Text: text}})
}

// raise records an internal event for the kernel and for the pass.
func (c *runCtx) raise(e RunEvent) {
	c.raised = append(c.raised, e)
	c.pending = append(c.pending, e.Name)
}

// TakeRaised implements the kernel's raiser: it returns the names of the
// events raised since the last call, in raise order, and clears them.
func (c *runCtx) TakeRaised() []string {
	p := c.pending
	c.pending = nil
	return p
}
