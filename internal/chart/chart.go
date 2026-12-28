// Package chart is a pure statechart kernel: a tree of states with hierarchy
// and orthogonal regions, a spec builder and validation. It does no I/O and
// holds no state of its own; a chart's configuration belongs to its caller.
package chart

import (
	"fmt"
	"slices"
)

// Kind is the role of a state in the tree.
type Kind int

const (
	// Atomic is a leaf state.
	Atomic Kind = iota
	// Compound has one active child, its Initial.
	Compound
	// Parallel has every child region active.
	Parallel
	// Final is an atomic state that ends its parent compound.
	Final
)

func (k Kind) String() string {
	switch k {
	case Atomic:
		return "atomic"
	case Compound:
		return "compound"
	case Parallel:
		return "parallel"
	case Final:
		return "final"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// Guard is a named predicate over the context. A zero Guard is absent.
type Guard[C any] struct {
	Name string
	Fn   func(C) bool
}

// Action is a named effect on the context. A zero Action is absent.
type Action[C any] struct {
	Name string
	Fn   func(C)
}

// State is one node of the tree. IDs are dotted paths, for example
// main.final.reviewing, and the root has no Parent.
type State[C any] struct {
	ID       string
	Parent   string
	Initial  string
	Kind     Kind
	Entry    []Action[C]
	Exit     []Action[C]
	Activity Action[C]
}

// Transition is one row. An empty Event is a completion transition. Internal
// runs the actions without exit or entry. A conditional target is a separate
// guarded row, so each row has one target. ID names the row for its caller and
// may be empty.
type Transition[C any] struct {
	ID       string
	Source   string
	Event    string
	Target   string
	Guard    Guard[C]
	Actions  []Action[C]
	Internal bool
}

// Spec is a whole chart: its states, its rows, the event enum and the
// ignored (state, event) pairs. Ignored is keyed by state id.
type Spec[C any] struct {
	States      []State[C]
	Transitions []Transition[C]
	Events      []string
	Ignored     map[string][]string
}

// AddState appends a state.
func (s *Spec[C]) AddState(st State[C]) {
	s.States = append(s.States, st)
}

// AddTransition appends a row.
func (s *Spec[C]) AddTransition(t Transition[C]) {
	s.Transitions = append(s.Transitions, t)
}

// Ignore marks events as ignored by state. Repeats are dropped.
func (s *Spec[C]) Ignore(state string, events ...string) {
	if s.Ignored == nil {
		s.Ignored = map[string][]string{}
	}
	for _, e := range events {
		if !slices.Contains(s.Ignored[state], e) {
			s.Ignored[state] = append(s.Ignored[state], e)
		}
	}
}
