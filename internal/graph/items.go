package graph

import (
	"fmt"
	"slices"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/state"
)

// itemRoot is the root state of the item chart. The kernel needs one root;
// its children are the phases, and each child's id is the phase itself, so
// an instance's configuration is ItemState.Phase (S17.7).
const itemRoot = "item"

// itemFacts are the conditions the run chart computes for one item before it
// fires a condition event (S17.7). The item chart's guards read only these.
type itemFacts struct {
	// ProducersCommitted: every task this leaf consumes from is committed.
	ProducersCommitted bool
	// FileHeld: a file of this leaf is held by another item, including one
	// dispatched earlier in the same pass.
	FileHeld bool
	// PlanReviewing: In(plan.reviewing).
	PlanReviewing bool
	// SizeOK: this leaf passes its size check.
	SizeOK bool
	// ContextOverCap: the context rounds are over the cap.
	ContextOverCap bool
	// CapAgain: the cap was hit again after guidance.
	CapAgain bool
	// Answered: the human answered human/consultant-<id> or
	// human/context-<id> after the cap hit, so the activity emits a fresh
	// writer.
	Answered bool
}

// EvAnswered is the S17.7 condition event of a needs-human item whose
// question the human answered. Human task steps carry no task, so Apply
// never routes their records and the lifecycle row needs-human to pending
// on human-answered does not fire; answered moves the stored phase with the
// writer the activity emits.
const EvAnswered = "answered"

// The guards of the S17.7 condition rows.
var (
	guardDispatch = Guard{"producers committed, no file held, not In(plan.reviewing), size check passed", func(c *applyCtx) bool {
		f := c.facts
		return f.ProducersCommitted && !f.FileHeld && !f.PlanReviewing && f.SizeOK
	}}
	guardContextCap = Guard{"context rounds over the cap", func(c *applyCtx) bool { return c.facts.ContextOverCap }}
	guardCapAgain   = Guard{"cap hit again after guidance", func(c *applyCtx) bool { return c.facts.CapAgain }}
	guardAnswered   = Guard{"the human answered; the activity emits a fresh writer", func(c *applyCtx) bool { return c.facts.Answered }}
)

// conditionRows are the S17.7 item rows the run chart fires from Decide.
// They have no actions: BaseTree stays set by the engine when it records the
// implement step, and the activity of the target phase emits the step
// (human/context-<id>, human/consultant-<id>, or the lost step again).
func conditionRows() []Transition {
	var t []Transition
	add := func(from ItemPhase, ev string, g Guard, to ItemPhase) {
		t = append(t, Transition{From: from, Event: Event(ev), Guard: g, To: to})
	}
	add(PhasePending, EvDispatch, guardDispatch, PhaseImplementing)
	add(PhaseImplementing, EvContextCap, guardContextCap, PhaseNeedsHuman)
	add(PhaseFixing, EvCapAgain, guardCapAgain, PhaseNeedsHuman)
	add(PhaseNeedsHuman, EvAnswered, guardAnswered, PhaseImplementing)
	add(PhaseConsulting, EvAnswered, guardAnswered, PhaseImplementing)
	add(PhaseReviewing, EvCheckStale, Guard{}, PhaseChecking)
	add(PhaseCommitting, EvCheckStale, Guard{}, PhaseChecking)
	add(PhaseCommitting, EvReviewStale, Guard{}, PhaseReviewing)
	for _, p := range []ItemPhase{PhaseImplementing, PhaseFixing, PhaseChecking, PhaseReviewing, PhaseConsulting} {
		add(p, EvStepLost, Guard{}, p)
	}
	return t
}

// itemConditionEvents are the condition events of the item chart.
var itemConditionEvents = []string{EvDispatch, EvContextCap, EvCapAgain, EvCheckStale, EvReviewStale, EvStepLost, EvAnswered}

// ItemChart is the item lifecycle on the kernel (S17.7): one flat state per
// ItemPhase under the root, committed final, the lifecycle rows in table
// order, then the condition rows. Ignored lists every (phase, event) pair
// without a row: the rejected pairs of the lifecycle and the condition
// events a phase has no row for.
var ItemChart = buildItemChart()

var itemMachine = mustMachine(ItemChart)

func mustMachine(s chart.Spec[*applyCtx]) *chart.Machine[*applyCtx] {
	m, err := chart.New(s)
	if err != nil {
		panic(fmt.Sprintf("graph: invalid item chart: %v", err))
	}
	return m
}

func buildItemChart() chart.Spec[*applyCtx] {
	var s chart.Spec[*applyCtx]
	s.AddState(chart.State[*applyCtx]{ID: itemRoot, Kind: chart.Compound, Initial: string(PhasePending)})
	for _, p := range ItemPhases() {
		kind := chart.Atomic
		if p == PhaseCommitted {
			kind = chart.Final
		}
		s.AddState(chart.State[*applyCtx]{ID: string(p), Parent: itemRoot, Kind: kind})
	}
	for _, tr := range append(Lifecycle(), conditionRows()...) {
		row := chart.Transition[*applyCtx]{Source: string(tr.From), Event: string(tr.Event), Target: string(tr.To)}
		if tr.Guard.Fn != nil {
			row.Guard = chart.Guard[*applyCtx]{Name: tr.Guard.Name, Fn: tr.Guard.Fn}
		}
		for _, a := range tr.Actions {
			row.Actions = append(row.Actions, chart.Action[*applyCtx]{Name: a.Name, Fn: a.Fn})
		}
		s.AddTransition(row)
	}
	for _, e := range Events() {
		s.Events = append(s.Events, string(e))
	}
	s.Events = append(s.Events, itemConditionEvents...)

	// The rejected pairs of the lifecycle table.
	ignore := func(ev Event, phases []ItemPhase) {
		for _, p := range phases {
			s.Ignore(string(p), string(ev))
		}
	}
	for _, ev := range []Event{EventWriterDone, EventWriterBlockedContext, EventWriterBlockedReasoning, EventWriterBlockedDesign} {
		ignore(ev, notWriterPhases)
	}
	for _, ev := range []Event{EventCheckPass, EventCheckFail} {
		ignore(ev, notCheckPhases)
	}
	for _, ev := range []Event{EventReviewPass, EventReviewPassMinor, EventReviewFail} {
		ignore(ev, notReviewPhases)
	}
	for _, ev := range []Event{EventConsultReplan, EventConsultGuidance, EventConsultNeedsHuman} {
		ignore(ev, notConsultPhases)
	}
	ignore(EventCommit, []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(EventPromote, []ItemPhase{PhaseReplanning, PhaseCommitted})
	ignore(EventReplanned, []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseNeedsHuman, PhaseCommitted})
	ignore(EventHumanAnswered, []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseCommitted})

	// The condition events: every phase without a row ignores them.
	ignore(Event(EvDispatch), []ItemPhase{PhaseImplementing, PhaseChecking, PhaseReviewing, PhaseCommitting,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvContextCap), []ItemPhase{PhasePending, PhaseChecking, PhaseReviewing, PhaseCommitting,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvCapAgain), []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvCheckStale), []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvReviewStale), []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvStepLost), []ItemPhase{PhasePending, PhaseCommitting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted})
	ignore(Event(EvAnswered), []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseReplanning, PhaseCommitted})
	return s
}

// ignoredByItem reports whether the item chart ignores ev in phase.
func ignoredByItem(phase ItemPhase, ev string) bool {
	return slices.Contains(ItemChart.Ignored[string(phase)], ev)
}

// step fires ev at the item in phase c.from through the kernel and stores
// the phase it lands in. A lifecycle event in an ignored pair logs the
// rejection note and changes nothing; a condition event that is ignored, or
// whose guard fails, changes nothing silently (S17.3: the run chart fires
// condition events on every pass while their condition holds).
func (c *applyCtx) step(ev string) {
	lifecycleEvent := slices.Contains(Events(), Event(ev))
	if ignoredByItem(c.from, ev) {
		if lifecycleEvent {
			c.log(state.KindNote, RejectedError(c.from, Event(ev)).Error())
		}
		return
	}
	next, trace, err := itemMachine.Step([]string{string(c.from)}, ev, c)
	if err != nil {
		c.log(state.KindNote, err.Error())
		return
	}
	if len(trace) == 0 {
		if lifecycleEvent {
			c.log(state.KindNote, fmt.Sprintf("graph: no transition for event %s in phase %s", ev, c.from))
		}
		return
	}
	c.it.Phase = next[0]
}

// flatItemChart is ItemChart without its root: the phases are top-level
// states, so the diagram draws them unnested.
func flatItemChart() chart.Spec[*applyCtx] {
	s := ItemChart
	s.States = nil
	for _, st := range ItemChart.States {
		if st.ID == itemRoot {
			continue
		}
		st.Parent = ""
		s.States = append(s.States, st)
	}
	return s
}
