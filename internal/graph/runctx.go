package graph

import "github.com/stanlrt/spindle/internal/state"

// runCtx is what run chart actions and guards see: the decision walker, the
// stored chart state, the events raised in this pass and the effects the
// engine performs after it.
type runCtx struct {
	*walker
	chart   *state.ChartState
	raised  []RunEvent
	effects []RunEffect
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
