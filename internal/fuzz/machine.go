package fuzz

import (
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// Machine is the decision core the World drives: which steps are ready, and
// how a finished step changes the run. Any implementation of the step graph
// (the graph package today, a statechart later) plugs in here, so the same
// fuzzer and oracle compare them. The seam speaks graph types on purpose
// (graph.Input, graph.Decision): a statechart Machine adapts to them, so
// the World and the oracle stay unchanged.
type Machine interface {
	// Decide returns the ready steps for in.
	Decide(in graph.Input) graph.Decision
	// Apply applies the finished record rec, with its parsed report rep (nil
	// for steps without one) and the leaf's files, to run.
	Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report, cfg *config.Config, files []string) []state.LedgerEvent
}

// GraphMachine is the Machine of the graph package.
type GraphMachine struct{}

var _ Machine = GraphMachine{}

// Decide calls graph.Decide.
func (GraphMachine) Decide(in graph.Input) graph.Decision { return graph.Decide(in) }

// Apply calls graph.Apply.
func (GraphMachine) Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report, cfg *config.Config, files []string) []state.LedgerEvent {
	return graph.Apply(run, rec, rep, cfg, files)
}
