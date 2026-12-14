package graph

import (
	"fmt"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// parentRoot is the root state of the parent chart. Its children are the
// parent phases, and each child's id is the phase itself, so an instance's
// configuration is ItemState.Phase of the parent task (S17.7).
const parentRoot = "parent"

// The parent phases (S17.7, D35). They are plain strings, not ItemPhase:
// the parent lifecycle is its own chart.
const (
	ParentWaiting    = "waiting"
	ParentChecking   = "checking"
	ParentFixing     = "fixing"
	ParentCommitting = "committing"
	ParentNeedsHuman = "needs-human"
	ParentCommitted  = "committed"
)

// parentFacts are the conditions the run chart computes for one parent
// before it fires a condition event (S17.7). parentActivity fills them.
type parentFacts struct {
	// IntegrationTest: the parent task has an integration test.
	IntegrationTest bool
	// LeafPending: a leaf of the parent's subtree is not committed.
	LeafPending bool
}

// parentCtx is what the parent chart's guards and actions see: the apply
// context of the parent task (its run, finished record, config and item
// state) and the parent facts.
type parentCtx struct {
	*applyCtx
	parent parentFacts
}

// finalStarted reports that the final stage has begun (runFinalStarted).
func (c *parentCtx) finalStarted() bool { return runFinalStarted(c.run) }

// recIs reports a finished record of this parent's step kind ("check",
// "commit" or "fix" for any fix-<n>).
func (c *parentCtx) recIs(kind string) bool {
	if c.rec == nil {
		return false
	}
	rest, ok := strings.CutPrefix(c.rec.ID, ParentStepPrefix(c.task))
	if !ok {
		return false
	}
	if kind == "fix" {
		return strings.HasPrefix(rest, "fix-")
	}
	return rest == kind
}

// humanAnswered reports an answered human/parent-<id> record.
func (c *parentCtx) humanAnswered() bool {
	return c.rec != nil && c.rec.ID == HumanTaskStep("parent", c.task) && c.rec.Status == model.StatusAnswered
}

func (c *parentCtx) checkStatus(s model.Status) bool { return c.recIs("check") && c.rec.Status == s }

// commitDone reports a finished parent-<id>/commit record, as the parent rows
// reads isDone(commit): a pass after a fix needs no new commit once one is
// done.
func (c *parentCtx) commitDone() bool {
	r := c.run.Steps[ParentStep(c.task, "commit")]
	return r != nil && r.State == state.StepDone
}

// fixes counts the parent-<id>/fix-<n> records of this parent (parentFixRecords).
func (c *parentCtx) fixes() (int, *state.StepRecord) {
	return parentFixRecords(c.run.Steps, c.task)
}

// parentFixRecords counts the parent-<id>/fix-<n> records in a row from fix-1
// of steps, as the parent rows count nfix, and returns the last of them (nil
// when none). Every reader of the fix count uses it.
func parentFixRecords(steps map[string]*state.StepRecord, id model.TaskID) (int, *state.StepRecord) {
	pre := ParentStepPrefix(id)
	n := 0
	for steps[fmt.Sprintf("%sfix-%d", pre, n+1)] != nil {
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, steps[fmt.Sprintf("%sfix-%d", pre, n)]
}

// roundLeft reports that one more fix fits under the cap, or that the human
// answered after the last fix (the answeredAfter grant).
func (c *parentCtx) roundLeft() bool {
	n, last := c.fixes()
	if n+1 <= c.cfg.Thresholds.MaxFixRounds {
		return true
	}
	after := time.Time{}
	if last != nil {
		after = last.Ended
	}
	h := c.run.Steps[HumanTaskStep("parent", c.task)]
	return h != nil && h.State == state.StepDone && h.Status == model.StatusAnswered && h.Ended.After(after)
}

type parentGuard = chart.Guard[*parentCtx]

// The guards of the parent table.
var (
	pgIntegrationTest = parentGuard{Name: "integration test", Fn: func(c *parentCtx) bool { return c.parent.IntegrationTest }}
	pgNoTest          = parentGuard{Name: "no integration test", Fn: func(c *parentCtx) bool { return !c.parent.IntegrationTest }}
	pgPassNoFix       = parentGuard{Name: "check pass, no fix record or the parent commit is done", Fn: func(c *parentCtx) bool {
		n, _ := c.fixes()
		return c.checkStatus(model.StatusPass) && (n == 0 || c.commitDone())
	}}
	pgPassAfterFix = parentGuard{Name: "check pass, a fix record exists, no parent commit done", Fn: func(c *parentCtx) bool {
		n, _ := c.fixes()
		return c.checkStatus(model.StatusPass) && n > 0 && !c.commitDone()
	}}
	pgFailRoundLeft = parentGuard{Name: "check fail, fix records + 1 <= max_fix_rounds or human answered after the last fix", Fn: func(c *parentCtx) bool {
		return c.checkStatus(model.StatusFail) && c.roundLeft()
	}}
	pgFailCapSpent = parentGuard{Name: "check fail, cap spent", Fn: func(c *parentCtx) bool {
		return c.checkStatus(model.StatusFail) && !c.roundLeft()
	}}
	pgFixDone    = parentGuard{Name: "fix-<n>", Fn: func(c *parentCtx) bool { return c.recIs("fix") }}
	pgCommitDone = parentGuard{Name: "commit", Fn: func(c *parentCtx) bool { return c.recIs("commit") }}
	pgAccept     = parentGuard{Name: "human answered, Accept", Fn: func(c *parentCtx) bool {
		return c.humanAnswered() && c.rec.Accept
	}}
	pgRetry = parentGuard{Name: "human answered, not Accept", Fn: func(c *parentCtx) bool {
		return c.humanAnswered() && !c.rec.Accept
	}}
	pgFinalNotStarted = parentGuard{Name: "final stage not started", Fn: func(c *parentCtx) bool { return !c.finalStarted() }}
	pgLeafPending     = parentGuard{Name: "a leaf of the subtree is not committed", Fn: func(c *parentCtx) bool { return c.parent.LeafPending }}
)

// paRound sets Rounds to the fix round now running: the fix records plus
// one. A stale re-check that fails again before the fix started therefore
// spends no extra round, and a human retry still gets exactly one more try
// (roundLeft reads the answer after the last fix).
var paRound = chart.Action[*parentCtx]{Name: "Rounds = fix records + 1", Fn: func(c *parentCtx) {
	n, _ := c.fixes()
	c.it.Rounds = n + 1
}}

// ParentChart is the parent lifecycle on the kernel (S17.7, D35): the rows of
// the parent rows. committed is atomic, not final: a stale check before
// the final stage and a pending leaf leave it.
var ParentChart = buildParentChart()

var parentMachine = func() *chart.Machine[*parentCtx] {
	m, err := chart.New(ParentChart)
	if err != nil {
		panic(fmt.Sprintf("graph: invalid parent chart: %v", err))
	}
	return m
}()

func buildParentChart() chart.Spec[*parentCtx] {
	var s chart.Spec[*parentCtx]
	s.AddState(chart.State[*parentCtx]{ID: parentRoot, Kind: chart.Compound, Initial: ParentWaiting})
	for _, p := range []string{ParentWaiting, ParentChecking, ParentFixing, ParentCommitting, ParentNeedsHuman, ParentCommitted} {
		s.AddState(chart.State[*parentCtx]{ID: p, Parent: parentRoot, Kind: chart.Atomic})
	}
	add := func(from, ev string, g parentGuard, to string, acts ...chart.Action[*parentCtx]) {
		s.AddTransition(chart.Transition[*parentCtx]{Source: from, Event: ev, Guard: g, Target: to, Actions: acts})
	}
	add(ParentWaiting, EvChildrenDone, pgIntegrationTest, ParentChecking)
	add(ParentWaiting, EvChildrenDone, pgNoTest, ParentCommitted)
	add(ParentChecking, EvStepDone, pgPassNoFix, ParentCommitted)
	add(ParentChecking, EvStepDone, pgPassAfterFix, ParentCommitting)
	add(ParentChecking, EvStepDone, pgFailRoundLeft, ParentFixing, paRound)
	add(ParentChecking, EvStepDone, pgFailCapSpent, ParentNeedsHuman)
	// The activity of checking emits the check again.
	add(ParentChecking, EvCheckStale, parentGuard{}, ParentChecking)
	add(ParentFixing, EvStepDone, pgFixDone, ParentChecking)
	add(ParentCommitting, EvStepDone, pgCommitDone, ParentCommitted)
	// The accept row logs nothing: applyRunLevel keeps the note.
	add(ParentNeedsHuman, EvStepDone, pgAccept, ParentCommitted)
	add(ParentNeedsHuman, EvStepDone, pgRetry, ParentFixing, paRound)
	add(ParentCommitted, EvCheckStale, pgFinalNotStarted, ParentChecking)
	// Today re-runs a stale check before the fix or the commit.
	add(ParentFixing, EvCheckStale, parentGuard{}, ParentChecking)
	add(ParentCommitting, EvCheckStale, parentGuard{}, ParentChecking)
	// A replan or an edit added a leaf to the subtree. These rows have no
	// action: parentActivity emits RunEffectArchiveStep for a running
	// parent-<id>/check when it fires children-pending.
	for _, p := range []string{ParentChecking, ParentFixing, ParentCommitting, ParentCommitted} {
		add(p, EvChildrenPending, pgLeafPending, ParentWaiting)
	}
	s.Events = []string{EvStepDone, EvChildrenDone, EvChildrenPending, EvCheckStale}

	s.Ignore(ParentWaiting, EvStepDone, EvChildrenPending, EvCheckStale)
	s.Ignore(ParentChecking, EvChildrenDone)
	s.Ignore(ParentFixing, EvChildrenDone)
	s.Ignore(ParentCommitting, EvChildrenDone)
	s.Ignore(ParentNeedsHuman, EvChildrenDone, EvChildrenPending, EvCheckStale)
	s.Ignore(ParentCommitted, EvStepDone, EvChildrenDone)
	return s
}

// fire fires ev at the parent in its stored phase (empty means waiting) and
// stores the phase it lands in. An ignored event, or one whose guards all
// fail, changes nothing and logs nothing: each state ignores the step-done
// events of steps it does not name.
func (c *parentCtx) fire(ev string) {
	from := c.it.Phase
	if from == "" {
		from = ParentWaiting
	}
	next, _, err := parentMachine.Step([]string{from}, ev, c)
	if err != nil {
		c.log(state.KindNote, err.Error())
		return
	}
	c.it.Phase = next[0]
}

// parentOfRecord returns the parent task a record of parent-<id>/... or
// human/parent-<id> belongs to.
func parentOfRecord(id string) (model.TaskID, bool) {
	if rest, ok := strings.CutPrefix(id, HumanParentPrefix); ok && rest != "" && !strings.Contains(rest, "/") {
		return model.TaskID(rest), true
	}
	if rest, ok := strings.CutPrefix(id, ParentPrefix); ok {
		if task, _, ok := strings.Cut(rest, "/"); ok && task != "" {
			return model.TaskID(task), true
		}
	}
	return "", false
}

// ApplyParent fires the step-done rows of the parent chart for a finished
// record of parent-<id>/... or human/parent-<id> and writes the parent's
// ItemState.Phase. Other records change nothing. It returns the ledger
// events; the accept row logs none, because applyRunLevel keeps the
// note.
func ApplyParent(run *state.RunState, rec *state.StepRecord, cfg *config.Config) []state.LedgerEvent {
	task, ok := parentOfRecord(rec.ID)
	if !ok || state.Archived(rec.ID) {
		return nil
	}
	// As fireParentRec: a parent with no item state gets one only when its
	// phase moves, so an ignored step-done changes nothing.
	var it state.ItemState
	stored := run.Items[task]
	if stored != nil {
		it = *stored
	}
	c := &parentCtx{applyCtx: &applyCtx{run: run, rec: rec, cfg: cfg, task: task, it: &it}}
	c.fire(EvStepDone)
	switch {
	case stored != nil:
		*stored = it
	case it.Phase != "" && it.Phase != ParentWaiting:
		if run.Items == nil {
			run.Items = map[model.TaskID]*state.ItemState{}
		}
		run.Items[task] = &it
	}
	return c.events
}

// ParentLifecycleD2 renders ParentChart as a D2 diagram, its phases
// unnested.
func ParentLifecycleD2() string {
	s := ParentChart
	s.States = nil
	for _, st := range ParentChart.States {
		if st.ID == parentRoot {
			continue
		}
		st.Parent = ""
		s.States = append(s.States, st)
	}
	return chart.D2(s)
}

// parentPhaseOf derives a parent's phase from the run's records with the
// rules of the parent rows. Only recovery uses it. It reads records
// with its own predicates and calls no walker method.
func parentPhaseOf(in Input, p *plan.Task) string {
	steps := in.Run.Steps
	get := func(id string) *state.StepRecord { return steps[id] }
	done := func(r *state.StepRecord) bool { return r != nil && r.State == state.StepDone }

	for _, cid := range p.Children {
		t := in.Plan.Tasks[cid]
		switch {
		case t == nil:
			return ParentWaiting
		case len(t.Children) == 0:
			if it := in.Run.Items[cid]; it == nil || !it.Committed {
				return ParentWaiting
			}
		case parentPhaseOf(in, t) != ParentCommitted:
			return ParentWaiting
		}
	}
	if p.IntegrationTest == "" {
		return ParentCommitted
	}
	pre := ParentStepPrefix(p.ID)
	r := get(pre + "check")
	finalStarted := runFinalStarted(in.Run)
	settled := done(r) && r.Status == model.StatusPass && (get(pre+"fix-1") == nil || done(get(pre+"commit")))
	if finalStarted && settled {
		return ParentCommitted
	}
	human := get(HumanTaskStep("parent", p.ID))
	answered := done(human) && human.Status == model.StatusAnswered
	if answered && human.Accept && r != nil && human.Ended.After(r.Ended) {
		return ParentCommitted
	}
	nfix, lastFix := parentFixRecords(steps, p.ID)
	if lastFix != nil && lastFix.State == state.StepRunning {
		return ParentFixing
	}
	if !done(r) || in.Stale[r.ID] || (lastFix != nil && lastFix.Ended.After(r.Ended)) {
		return ParentChecking
	}
	if r.Status == model.StatusPass {
		if nfix == 0 || done(get(pre+"commit")) {
			return ParentCommitted
		}
		return ParentCommitting
	}
	if r.Status == model.StatusFail {
		after := time.Time{}
		if lastFix != nil {
			after = lastFix.Ended
		}
		if nfix+1 > in.Cfg.Thresholds.MaxFixRounds && !(answered && human.Ended.After(after)) {
			return ParentNeedsHuman
		}
		return ParentFixing
	}
	return ParentChecking
}
