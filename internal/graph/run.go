package graph

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// RunChart is the run-level statechart (S17.2): the parallel root run with
// the regions main, plan, planfile, plancommit and liveness, in that document
// order. main comes before plan and planfile (human/plan-errors reads what
// the other regions emitted), and before liveness (finishing.dirty's exit
// skips its archive while liveness.stuck is active, and liveness reads every
// other region's steps).
var RunChart = buildRunChart()

var runMachine = func() *chart.Machine[*runCtx] {
	m, err := chart.New(RunChart)
	if err != nil {
		panic("graph: run chart: " + err.Error())
	}
	return m
}()

// buildRunChart composes the regions. finalRegion must run before
// finishRegion, which wraps main.final.reviewing's activity. The builder then
// adds what S17.1 asks of every chart: emitted is ignored by every state
// without a row for it, plan-adopted by every state outside main.
func buildRunChart() chart.Spec[*runCtx] {
	var s chart.Spec[*runCtx]
	s.AddState(chart.State[*runCtx]{ID: runRoot, Kind: chart.Parallel, Activity: runActivity})
	mainRegion(&s)
	finalRegion(&s)
	finishRegion(&s)
	planRegions(&s)
	livenessRegion(&s)
	s.Events = slices.Clone(runEvents)

	byID := map[string]chart.State[*runCtx]{}
	for _, st := range s.States {
		byID[st.ID] = st
	}
	covered := func(id, ev string) bool {
		for a := id; a != ""; a = byID[a].Parent {
			if slices.Contains(s.Ignored[a], ev) || slices.ContainsFunc(s.Transitions, func(t chart.Transition[*runCtx]) bool {
				return t.Source == a && t.Event == ev
			}) {
				return true
			}
		}
		return false
	}
	// Only leaves get the entries: an entry on an ancestor would cover a
	// descendant that has a row of its own.
	for _, st := range s.States {
		if st.Kind != chart.Atomic && st.Kind != chart.Final {
			continue
		}
		if !covered(st.ID, EvEmitted) {
			s.Ignore(st.ID, EvEmitted)
		}
		if !chart.In([]string{st.ID}, stateMain) && !covered(st.ID, EvPlanAdopted) {
			s.Ignore(st.ID, EvPlanAdopted)
		}
	}
	if errs := chart.Validate(s); len(errs) > 0 {
		panic("graph: run chart: " + errors.Join(errs...).Error())
	}
	return s
}

// RunChartD2 renders RunChart as a D2 diagram. chart.D2 builds an edge's
// path from the dotted state id, which does not hold the root (main, not
// run.main), so each edge path gets the root prefix here: the edges then
// reach the states nested in run and draw no second copy of the regions.
func RunChartD2() string {
	lines := strings.Split(chart.D2(RunChart), "\n")
	root := fmt.Sprintf("%q.", runRoot)
	for i, l := range lines {
		head, label, labelled := strings.Cut(l, ": \"")
		src, dst, edge := strings.Cut(head, " -> ")
		if !edge || !strings.HasPrefix(l, `"`) {
			continue
		}
		lines[i] = root + src + " -> " + root + dst
		if labelled {
			lines[i] += ": \"" + label
		}
	}
	return strings.Join(lines, "\n")
}

// recoverChart rebuilds the chart of a run that has none (task 5.1 sets it
// to Recover). While it is nil, the pass starts from Initial with Seen from
// the current facts.
var recoverChart func(in Input) *state.ChartState

// maxSettles bounds the completion-only macrosteps of one settle, and the
// activity re-runs of one pass.
const maxSettles = 8

// chartRun is one chart pass over in: the context, the configuration and the
// trace of every macrostep.
type chartRun struct {
	in    Input
	c     *runCtx
	cfg   []string
	trace []string
}

// newWalker returns the walker Decide starts from.
func newWalker(in Input) *walker {
	w := &walker{in: in, seen: map[string]bool{}, phase: RunPlanning, quick: in.Run != nil && in.Run.Mode == "quick"}
	if in.Plan != nil {
		w.files = allFiles(in.Plan)
	}
	return w
}

// step runs one macrostep on ev. The context sees ev and, through In
// guards, the configuration from the start of the macrostep.
func (r *chartRun) step(ev RunEvent) error {
	r.c.ev = ev
	r.c.chart.Config = r.cfg
	next, tr, err := runMachine.Step(r.cfg, ev.Name, r.c)
	r.trace = append(r.trace, tr...)
	if err != nil {
		return err
	}
	r.cfg = next
	r.c.chart.Config = next
	return nil
}

// settle runs completion-only macrosteps until the configuration holds. An
// In guard reads the configuration from the start of its macrostep, so one
// region's move is seen by another in the next macrostep (S17.1 settles once;
// this repeats it until nothing changes).
func (r *chartRun) settle() error {
	for range maxSettles {
		before := r.cfg
		if err := r.step(RunEvent{}); err != nil {
			return err
		}
		if slices.Equal(before, r.cfg) {
			return nil
		}
	}
	return fmt.Errorf("chart: the run chart did not settle in %d macrosteps; config %v; trace: %s",
		maxSettles, r.cfg, strings.Join(r.trace, " | "))
}

// runSnapshot holds what a chart pass writes in the run: the chart, the item
// and parent states (rows and activities move phases, rounds and tiers),
// PlanReviews, the finding ledger, the waves and MinorFindings. A kernel
// error restores it, so a failed pass leaves no trace.
type runSnapshot struct {
	chart       *state.ChartState
	items       map[model.TaskID]*state.ItemState
	planReviews int
	findings    []state.Finding
	waves       []state.Wave
	minors      []string
}

func snapshot(run *state.RunState) *runSnapshot {
	s := &runSnapshot{chart: run.Chart.Clone(), planReviews: run.PlanReviews,
		findings: slices.Clone(run.Findings), minors: slices.Clone(run.MinorFindings)}
	if run.Items != nil {
		s.items = make(map[model.TaskID]*state.ItemState, len(run.Items))
		for id, it := range run.Items {
			if it == nil {
				s.items[id] = nil
				continue
			}
			c := *it
			c.Kept = slices.Clone(it.Kept)
			s.items[id] = &c
		}
	}
	for _, w := range run.Waves {
		w.Inputs, w.Severe, w.After = slices.Clone(w.Inputs), slices.Clone(w.Severe), slices.Clone(w.After)
		s.waves = append(s.waves, w)
	}
	return s
}

// restore puts the snapshot back into run.
func (s *runSnapshot) restore(run *state.RunState) {
	run.Chart, run.Items, run.PlanReviews = s.chart, s.items, s.planReviews
	run.Findings, run.Waves, run.MinorFindings = s.findings, s.waves, s.minors
}

// begin starts a pass: the stored chart, or recovery when there is none, then
// steps (2)-(4) of S17.3: settle, one macrostep per fact event, settle. It
// writes the chart into in.Run.Chart and returns the snapshot to restore on
// a kernel error.
func begin(in Input) (r *chartRun, saved *runSnapshot, err error) {
	saved = snapshot(in.Run)
	r = &chartRun{in: in}
	cs := in.Run.Chart
	r.c = &runCtx{walker: newWalker(in)}
	if cs == nil && recoverChart != nil {
		cs = recoverChart(in)
	}
	if cs == nil {
		cs = &state.ChartState{Seen: factSeen(in)}
		r.c.chart = cs
		cs.Config = runMachine.Initial(r.c)
	}
	in.Run.Chart = cs
	r.c.chart = cs
	r.cfg = slices.Clone(cs.Config)
	if err := r.settle(); err != nil {
		return r, saved, err
	}
	evs, next := FactEvents(in, cs.Seen)
	cs.Seen = next
	for _, ev := range evs {
		if err := r.step(ev); err != nil {
			return r, saved, err
		}
	}
	return r, saved, r.settle()
}

// factSeen is the Seen of a run whose chart starts from Initial: every done
// record and every running replan step, so no old record fires.
func factSeen(in Input) state.ChartSeen {
	var seen state.ChartSeen
	for _, id := range sortedStepKeys(in.Run) {
		r := in.Run.Steps[id]
		switch {
		case r.State == state.StepDone:
			if seen.Done == nil {
				seen.Done = map[string]time.Time{}
			}
			seen.Done[id] = r.Ended
		case r.State == state.StepRunning && isTaskReplan(id):
			seen.ReplanSteps = append(seen.ReplanSteps, id)
		}
	}
	return seen
}

// finishedDecision is today's early return of a finished run.
func finishedDecision(w *walker) Decision {
	p := w.progress()
	p.Done = p.Total
	return Decision{Done: true, Phase: RunFinished, Progress: p}
}

// prelude returns today's decisions that come before the chart pass: no run
// or config, a finished run, problems of the adopted plan copy and a missing
// plan (S17.8). ok is false when the chart pass runs.
func prelude(in Input, w *walker) (d Decision, ok bool) {
	if in.Run == nil || in.Cfg == nil {
		w.emit(w.humanAction(HumanStuckStep, "the engine gave Decide no run or config"))
		return w.result(), true
	}
	if in.Run.Finished != nil || (in.Run.Chart != nil && chart.In(in.Run.Chart.Config, stateMainFinished)) {
		return finishedDecision(w), true
	}
	if len(in.PlanErrors) == 0 && in.Plan != nil {
		return Decision{}, false
	}
	w.control()
	w.questions()
	// Today a recorded plan-commit failure wins over plan errors.
	if msg, failed := in.Run.AutoFailures[PlanCommitStep]; failed {
		w.emit(w.humanAction(HumanAutoStep(PlanCommitStep), "committing the plan folder failed: "+msg))
		return w.result(), true
	}
	if len(in.PlanErrors) > 0 {
		msgs := make([]string, len(in.PlanErrors))
		for i, e := range in.PlanErrors {
			msgs[i] = e.Error()
		}
		w.emit(w.humanAction(HumanPlanErrorsStep, "plan errors: "+strings.Join(msgs, "; ")))
		return w.result(), true
	}
	w.emit(w.humanAction(HumanStuckStep, "the engine gave Decide no plan"))
	return w.result(), true
}

// decideChart is Decide on the run chart (S17.3, S17.8). After the prelude
// it runs one chart pass: recovery when the run has no chart, settle, one
// macrostep per fact event, settle, the activities (re-run while a settle
// after them moves the configuration), emitted to liveness and its activity.
// It stores Config and Seen in in.Run.Chart. A kernel error restores what
// the pass wrote in the run (runSnapshot), drops the pass's effects and asks
// human/stuck with the trace.
func decideChart(in Input) Decision {
	if d, ok := prelude(in, newWalker(in)); ok {
		return d
	}
	r, saved, err := begin(in)
	if err != nil {
		return r.fail(saved, err)
	}
	c := r.c
	if chart.In(r.cfg, stateMainFinished) {
		d := finishedDecision(c.walker)
		d.Effects = c.effects
		return d
	}
	if err := r.activities(); err != nil {
		return r.fail(saved, err)
	}
	if err := r.step(RunEvent{Name: EvEmitted}); err != nil {
		return r.fail(saved, err)
	}
	if chart.In(r.cfg, stateLivenessStuck) {
		lvaActStuck.Fn(c)
	}
	d := Decision{Ready: c.ready, Waiting: c.waiting, Phase: r.phase(), Alert: c.alert(), Progress: c.progress(),
		JobLines: c.jobLines, Effects: c.effects, PlanNote: c.planNote, Undispatched: undispatched(in.Run)}
	if len(d.Ready) > 0 {
		d.Waiting = nil
	}
	return d
}

// activities runs the activities, then settles. An activity can move what a
// completion guard reads (a parent's stored phase, an item committed), so
// while the settle moves the configuration the activities run again on a
// fresh walker, for the new states. The chart, the effects and the raised
// events stay; an effect a re-run repeats exactly is dropped, and the plan
// note restarts from its value before the activities.
func (r *chartRun) activities() error {
	c := r.c
	note := c.planNote
	base := len(c.effects)
	for i := 0; ; i++ {
		mark := len(c.effects)
		c.chart.Config = r.cfg
		if err := runMachine.Activities(r.cfg, c); err != nil {
			return err
		}
		if i > 0 {
			prev := c.effects[base:mark]
			kept := c.effects[:mark]
			for _, e := range c.effects[mark:] {
				if !slices.ContainsFunc(prev, func(p RunEffect) bool { return reflect.DeepEqual(p, e) }) {
					kept = append(kept, e)
				}
			}
			c.effects = kept
		}
		before := r.cfg
		if err := r.settle(); err != nil {
			return err
		}
		if slices.Equal(before, r.cfg) {
			return nil
		}
		if i+1 >= maxSettles {
			return fmt.Errorf("chart: the run chart kept moving after its activities; config %v; trace: %s",
				r.cfg, strings.Join(r.trace, " | "))
		}
		c.walker = newWalker(r.in)
		c.planNote = note
	}
}

// fail restores the run state saved before the pass and returns human/stuck
// with the kernel error and the trace; the pass's effects are dropped.
func (r *chartRun) fail(saved *runSnapshot, err error) Decision {
	saved.restore(r.in.Run)
	w := newWalker(r.in)
	w.control()
	w.questions()
	reason := "the run chart failed: " + err.Error()
	if len(r.trace) > 0 && !strings.Contains(reason, "trace:") {
		reason += "; trace: " + strings.Join(r.trace, " | ")
	}
	w.emit(w.humanAction(HumanStuckStep, reason))
	d := w.result()
	if saved.chart != nil {
		d.Phase = phaseOf(saved.chart.Config, w)
	}
	return d
}

// phase is the Decision phase of the pass's configuration.
func (r *chartRun) phase() RunPhase {
	c := r.c
	// Today a recorded plan-commit failure returns before any rule, in
	// planning.
	if chart.In(r.cfg, statePlancommitFailed) {
		return RunPlanning
	}
	// Today an adoption deletes size-check and batches and the rule chain
	// shows planning until they ran again; executing reruns them.
	if chart.In(r.cfg, stateMainExecuting) && (!c.frontDone(stepSizeCheck) || !c.frontDone(stepBatches)) {
		return RunPlanning
	}
	return phaseOf(r.cfg, c.walker)
}

// phaseOf maps the main state to today's phase strings. A wave, its commit
// or its escalation shows gates when every final review passed, as today:
// only a failed gate can have started it.
func phaseOf(cfg []string, w *walker) RunPhase {
	switch {
	case chart.In(cfg, stateMainExecuting):
		return RunTasks
	case chart.In(cfg, stateMainFinalFixing), chart.In(cfg, stateMainFinalCommitting), chart.In(cfg, stateMainFinalEscalated):
		if w.reviewsPassed() {
			return RunGates
		}
		return RunFinal
	case chart.In(cfg, stateMainFinal):
		return RunFinal
	case chart.In(cfg, stateMainGates):
		return RunGates
	case chart.In(cfg, stateMainFinishing):
		return RunFinishing
	case chart.In(cfg, stateMainFinished):
		return RunFinished
	}
	return RunPlanning
}

// undispatched lists the running agent records with no dispatch fact, when
// some record of the run has one (F47, D20): never a controller-role step
// nor a resumed step. The engine applies the harness scope and the block
// cap.
func undispatched(run *state.RunState) []string {
	if !slices.ContainsFunc(sortedIDs(run.Steps), func(id string) bool { return run.Steps[id].Dispatched != nil }) {
		return nil
	}
	var out []string
	for _, id := range sortedStepKeys(run) {
		r := run.Steps[id]
		if r.State == state.StepRunning && r.Kind == model.StepKindAgent && r.Dispatched == nil &&
			r.Role != model.RoleController && r.Resume == "" {
			out = append(out, id)
		}
	}
	return out
}

// ChartPass runs steps (1)-(4) of decideChart only: recovery when the run has
// no chart, settle, one macrostep per fact event, settle. It runs no
// activity, raises no emitted and returns no Ready; it stores Config and Seen
// in in.Run.Chart and returns the effects (S17.8: done uses it). A finished
// run, missing facts or a kernel error leave the run state alone and return no
// effects; the next Decide asks the human.
func ChartPass(in Input) Decision {
	if in.Run == nil || in.Cfg == nil || len(in.PlanErrors) > 0 || in.Plan == nil {
		return Decision{}
	}
	if in.Run.Finished != nil || (in.Run.Chart != nil && chart.In(in.Run.Chart.Config, stateMainFinished)) {
		return Decision{Done: true, Phase: RunFinished}
	}
	r, saved, err := begin(in)
	if err != nil {
		saved.restore(in.Run)
		return Decision{}
	}
	return Decision{Effects: r.c.effects, PlanNote: r.c.planNote, Done: chart.In(r.cfg, stateMainFinished)}
}
