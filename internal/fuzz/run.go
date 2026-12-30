package fuzz

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// Snapshot is the run as a backend sees it after a pass.
type Snapshot struct {
	Run  *state.RunState
	Plan *plan.Plan
	// Adopted holds every plan version the engine has adopted, oldest first.
	// Plan is the live file, which can hold a later edit already: a version
	// that a step adopted between two passes shows only here.
	Adopted []*plan.Plan
	// EditHeld reports that Plan has an edit the engine has not adopted yet.
	EditHeld bool
	Cfg      *config.Config
	// Stale maps a step id to whether its record is stale.
	Stale map[string]bool
	// Commits lists every task commit of the run.
	Commits []oracle.Commit
	// Lost lists, at done, the paths whose last written content is not in HEAD.
	Lost []string
	// Refused lists the undeclared files that replans since the last
	// Snapshot could not declare for their task.
	Refused []string
	// Extra holds the violations the backend found itself.
	Extra []oracle.Violation
}

// Backend is the engine level Run drives: the fake harness adapter.
type Backend interface {
	// Next runs one pass and returns its decision.
	Next() (graph.Decision, error)
	// Ask raises the question of human step s.
	Ask(s model.Step) error
	// Finish reports outcome o for step s.
	Finish(s model.Step, o Outcome) error
	// LateReport lets the agent of s report after the engine interrupted s
	// and issued it again: it writes the report of that agent and offers it,
	// and every older report of the step, as the result of the new step. It
	// returns what the engine accepted; a refusal is right.
	LateReport(s model.Step) (accepted []string, err error)
	// Advance moves the clock by d.
	Advance(d time.Duration)
	// Mutate applies m and reports whether it did.
	Mutate(m Mutation) (bool, error)
	// Snapshot returns the run; done is set once the run has finished.
	Snapshot(done bool) (Snapshot, error)
	// Level is the backend's level: oracle.LevelEngine or oracle.LevelGraph.
	Level() string
}

var (
	// ErrDropped reports a result the backend dropped. It ends an episode
	// only from the done snapshot, which has no retry.
	ErrDropped = errors.New("fuzz: result dropped")
	// ErrUnsupported reports a step the backend cannot finish.
	ErrUnsupported = errors.New("fuzz: unsupported step")
)

// End is how an episode ended.
type End string

// The episode ends.
const (
	EndDone        End = "done"
	EndStuck       End = "stuck"
	EndHuman       End = "human"
	EndUnsupported End = "unsupported"
	EndBudget      End = "budget"
	EndError       End = "error"
)

// Result is the outcome of one episode.
type Result struct {
	End    End
	Passes int
	// Trace holds one line per pass: the sorted ready ids, space-joined.
	Trace []string
	// Features are the features the driver noted, sorted.
	Features []string
	// FeaturePaths maps a feature to the sorted paths its faults left
	// unowned.
	FeaturePaths map[string][]string
	// Level is the backend's level.
	Level      string
	Violations []oracle.Violation
}

// Facts is what r noted, for matching known-failing entries.
func (r Result) Facts() oracle.Facts {
	return oracle.Facts{Features: r.Features, Paths: r.FeaturePaths, Level: r.Level}
}

const (
	// stallPasses is how many passes in a row may repeat with no change
	// before the episode ends with termination.
	stallPasses = 40
	// maxHumans is the ready human step that ends the episode.
	maxHumans = 9
	// holdBack is the chance in 100 that an in-flight step waits a pass.
	holdBack = 30
	// maxHeld is how many passes in a row the harness may hold one step
	// back, so an episode stays bounded. A random script almost never
	// reaches it.
	maxHeld = 10
	// consultantReason is the reason of a replan the plan consultant asked for.
	consultantReason = "consultant"
	// stuckStep is the step a stuck run ends at.
	stuckStep = "human/stuck"
)

// ScriptLen is the length of the script each seed of Seeds runs.
const ScriptLen = 512

// The features the driver and the loop note. A known-failing entry names
// them, so a typo would silently stop it matching.
const (
	FeatAmnesia = "amnesia"
	FeatDrop    = "drop"
	// FeatDropOrphan is noted when a plan edit leaves a changed path that no
	// leaf can commit: a drop, or a narrow of the leaf that waited for it.
	// Only noteOrphans notes it.
	FeatDropOrphan = "drop-orphan"
	// FeatUndeclaredOrphan is noted instead when an open leaf that never
	// declared the path wrote it last: the engine took the write for the work
	// of the leaf that lost the path.
	FeatUndeclaredOrphan = "undeclared-orphan"
	// FeatHandedOrphan is noted instead when the path waited for a leaf that
	// had not started, and an open leaf wrote it before a plan edit gave it
	// away: the work never goes back to that leaf, whose review may not have
	// covered it.
	FeatHandedOrphan = "handed-orphan"
	FeatNarrow       = "narrow"
	FeatGitFault     = "git-fault"
	FeatUndeclared   = "undeclared"
	// FeatUndeclaredFix is noted with FeatUndeclared when the undeclared
	// file is a task fixer's.
	FeatUndeclaredFix = "undeclared-fix"
	// FeatReplan is noted when the plan consultant asks for a replan.
	FeatReplan = "replan"
	// FeatTaskReplan is noted when a task-<id>/replan step finishes
	// replanned.
	FeatTaskReplan = "task-replan"
	// FeatFixWavesStop is noted when a human/fix-waves answer accepts and the
	// question offers stop: the S17.10 stop path.
	FeatFixWavesStop = "fix-waves-stop"
	// FeatStoppedWrite is noted when a stopped chase leaves partial edits
	// of its running writer target.
	FeatStoppedWrite = "stopped-write"
	// FeatResultUnderChase is noted when a step's result lands while its
	// chase is still out, so the chase reports on a step that already
	// finished.
	FeatResultUnderChase = "result-under-chase"
	// FeatUndeclaredRefused is noted when a replan for undeclared files
	// cannot declare them, for example because another leaf declares one.
	FeatUndeclaredRefused = "undeclared-refused"
	// FeatConsultantReplan is noted, with the step as its path, when a replan
	// the plan consultant asked for finishes: the harness keeps the plan.
	FeatConsultantReplan = "consultant-replan"
)

// episode is the loop state of one Run.
type episode struct {
	b      Backend
	d      *Driver
	r      Result
	seen   map[string]bool
	humans int
	// begun maps an adopted step to the start time of its record.
	begun map[string]time.Time
	// held counts the passes in a row each in-flight step was held back.
	held map[string]int
	// owners maps a pending path to the uncommitted leaves that declared or
	// kept it when a pass last saw one (noteOrphans).
	owners map[string][]model.TaskID
	// verdicts maps a pending path that lost its last owner to what
	// noteOrphans decided about it then.
	verdicts map[string]verdict
	// owned holds the paths each leaf ever declared or kept.
	owned map[model.TaskID]map[string]bool
	// committed holds what the pass before saw committed (noteCommitted).
	committed map[model.TaskID]bool
	// briefed maps an adopted writer step to the files its task declared when
	// it was ready.
	briefed map[string][]string
}

func newEpisode(b Backend, d *Driver) *episode {
	return &episode{b: b, d: d, seen: map[string]bool{}, begun: map[string]time.Time{}, held: map[string]int{},
		owners: map[string][]model.TaskID{}, verdicts: map[string]verdict{}, owned: map[model.TaskID]map[string]bool{},
		committed: map[model.TaskID]bool{}, briefed: map[string][]string{}}
}

// Run drives b with d until the run is done, stuck, waits on too many
// humans, fails, or spends its budget of maxPasses passes. It checks the
// invariants after every pass. A pass in which the harness only held steps
// back counts neither for the budget nor as a stall: the engine can do
// nothing but wait for them.
func Run(b Backend, d *Driver, maxPasses int) Result {
	e := newEpisode(b, d)
	e.r.Level = b.Level()
	e.r.End = e.loop(maxPasses)
	e.r.Features = d.Features()
	e.r.FeaturePaths = d.FeaturePaths()
	return e.r
}

// loop runs the passes and returns how the episode ended.
func (e *episode) loop(maxPasses int) End {
	var last Snapshot
	// lastDec is the last decision with a ready step: the last pass of the
	// budget may only finish a step an earlier pass made ready.
	var lastDec graph.Decision
	var prevKey string
	streak, counted := 0, 0
	for pass := 1; counted < maxPasses; pass++ {
		e.r.Passes = pass
		counted++
		// last is empty until a pass returns a snapshot (pass 1 may drop).
		if pass >= 2 && last.Plan != nil && last.Run != nil {
			if m := e.d.Between(last.Plan, last.Run, last.Cfg); m.Kind != "" {
				ok, err := e.b.Mutate(m)
				if err != nil {
					return e.fail(oracle.RunStep, "mutate "+string(m.Kind), err)
				}
				if ok {
					for _, f := range m.Features {
						e.d.NotePaths(f, m.Paths...)
					}
					if m.Kind == MutAmnesia {
						// The controller forgets only its agents: the engine
						// chases only agent steps, humans answer on their own
						// and job records persist.
						e.d.inflight = slices.DeleteFunc(e.d.inflight, func(s model.Step) bool {
							return s.Kind == model.StepKindAgent
						})
					}
				}
			}
		}
		dec, err := e.b.Next()
		if errors.Is(err, ErrDropped) {
			continue
		}
		if err != nil {
			return e.fail(oracle.RunStep, "next", err)
		}
		snap, err := e.b.Snapshot(false)
		if errors.Is(err, ErrDropped) {
			continue
		}
		if err != nil {
			return e.fail(oracle.RunStep, "snapshot", err)
		}
		last = snap
		if len(dec.Ready) > 0 {
			lastDec = dec
		}
		if len(snap.Refused) > 0 {
			e.d.NotePaths(FeatUndeclaredRefused, snap.Refused...)
		}
		e.noteOrphans(snap)
		e.dropClosedQuestions(snap.Run)
		obs := oracle.Observation{Decision: dec, Run: snap.Run, Plan: snap.Plan, Cfg: snap.Cfg, Stale: snap.Stale}
		e.add(oracle.CheckDecision(obs)...)
		e.add(oracle.CheckCommits(snap.Commits)...)
		e.add(snap.Extra...)
		ready := sortedCopy(oracle.ReadyIDs(dec))
		e.r.Trace = append(e.r.Trace, strings.Join(ready, " "))

		if dec.Done {
			// Done has no retry: any error, ErrDropped included, leaves
			// CheckDone unrun, so it is a pass-error.
			fin, err := e.b.Snapshot(true)
			if err != nil {
				return e.fail(oracle.RunStep, "done snapshot (CheckDone not run)", err)
			}
			obs.Run, obs.Plan, obs.Cfg, obs.Stale = fin.Run, fin.Plan, fin.Cfg, fin.Stale
			e.add(oracle.CheckCommits(fin.Commits)...)
			e.add(fin.Extra...)
			e.add(oracle.CheckDone(obs, fin.Lost)...)
			return EndDone
		}
		if end, over := e.dispatch(dec, snap); over {
			return end
		}
		finished, heldBack, end, over := e.finishInflight(snap)
		if over {
			return end
		}
		if len(dec.Ready) == 0 && len(e.d.inflight) == 0 {
			e.b.Advance(idleAdvance(snap.Cfg))
		}

		key := fmt.Sprintf("%d/%d|%s|%s", dec.Progress.Done, dec.Progress.Total,
			strings.Join(ready, " "), strings.Join(sortedCopy(dec.Waiting), "\n"))
		switch {
		case finished:
			streak = 0
		case heldBack:
			counted--
		case key == prevKey:
			streak++
		default:
			streak = 1
		}
		prevKey = key
		if streak >= stallPasses {
			e.addTermination(fmt.Sprintf("no progress in %d passes", stallPasses), dec)
			return EndBudget
		}
	}
	e.addTermination(fmt.Sprintf("pass cap %d reached", maxPasses), lastDec)
	return EndBudget
}

// addTermination adds a termination violation: why, the last trace and, when
// every ready step of decision last is a replan the plan consultant asked
// for, those steps after oracle.ReplanMarker. A plan review beside them is part
// of the same loop: each replan interrupts it, and the review resumes when the
// plan is kept (S17.4).
func (e *episode) addTermination(why string, last graph.Decision) {
	detail := fmt.Sprintf("%s; last trace %q", why, e.lastTrace())
	var replans []string
	other := false
	for _, a := range last.Ready {
		if _, replan := graph.TaskReplanID(a.Step.ID); replan && a.Step.Reason == consultantReason {
			replans = append(replans, a.Step.ID)
		} else if a.Step.ID != graph.PlanReviewStep {
			other = true
		}
	}
	if len(replans) > 0 && !other {
		detail += "; " + oracle.ReplanMarker + strings.Join(sortedCopy(replans), ", ")
	}
	e.add(oracle.Violation{Invariant: oracle.Termination, Step: oracle.RunStep, Detail: detail})
}

// dispatch takes the ready steps of dec in order. It first checks
// double-dispatch and file-mutex on every ready step, then ends a stuck run,
// then asks human steps and adopts every ready step into in-flight.
func (e *episode) dispatch(dec graph.Decision, snap Snapshot) (End, bool) {
	stuck := false
	for _, a := range dec.Ready {
		s := a.Step
		switch s.Kind {
		case model.StepKindAgent, model.StepKindHuman, model.StepKindControl, model.StepKindFinish:
			if e.d.started[s.ID] && !e.interrupted(s.ID, snap.Run) {
				e.add(oracle.Violation{Invariant: oracle.DoubleDispatch, Step: s.ID, Detail: "ready while already started"})
			}
		case model.StepKindAuto, model.StepKindCommand:
			// Exempt from double-dispatch: autos run inside the pass, and a
			// command may be re-emitted while its job record is collected.
		}
		if leaf, ok := implementLeaf(s.ID); ok && !e.d.dispatched[leaf] {
			e.checkMutex(s.ID, leaf, snap)
			e.d.dispatched[leaf] = true
		}
		if s.ID == stuckStep && !stuck {
			stuck = true
			// A git-fault run may stop at human/stuck by design (plan
			// decision 4), so its stuck is no violation.
			if !e.d.features[FeatGitFault] {
				detail := s.Reason
				if detail == "" {
					detail = "run ended at " + stuckStep
				}
				e.add(oracle.Violation{Invariant: oracle.Stuck, Step: stuckStep, Detail: detail})
			}
		}
	}
	if stuck {
		return EndStuck, true
	}
	for _, a := range dec.Ready {
		s := a.Step
		if s.Kind == model.StepKindHuman {
			if e.humans++; e.humans >= maxHumans {
				return EndHuman, true
			}
			err := e.b.Ask(s)
			if errors.Is(err, ErrDropped) {
				continue
			}
			if err != nil {
				return e.fail(s.ID, "ask", err), true
			}
		}
		if e.holds(s.ID) && e.interrupted(s.ID, snap.Run) {
			if err := e.replace(s); err != nil {
				return e.fail(s.ID, "late report", err), true
			}
		}
		e.d.Adopt(s)
		if snap.Plan != nil && snap.Plan.Tasks[s.Task] != nil {
			e.briefed[s.ID] = slices.Clone(snap.Plan.Tasks[s.Task].Files)
		}
		if snap.Run != nil && snap.Run.Steps[s.ID] != nil {
			e.begun[s.ID] = snap.Run.Steps[s.ID].Started
		}
	}
	return "", false
}

// dropClosedQuestions takes the human steps whose record the engine archived
// out of in-flight: it closed the question, so no answer is due.
func (e *episode) dropClosedQuestions(run *state.RunState) {
	if run == nil {
		return
	}
	for _, s := range slices.Clone(e.d.inflight) {
		if s.Kind != model.StepKindHuman || run.Steps[s.ID] != nil {
			continue
		}
		for k := range run.Steps {
			if state.Archived(k) && state.Unarchived(k) == s.ID {
				e.release(s.ID)
				delete(e.d.started, s.ID)
				break
			}
		}
	}
}

// replace puts step s in the place of the interrupted one the harness holds.
// The old agent is a separate one: it still ends its review of the old plan
// and reports, before the agent of s does. The engine must take nothing of it
// as the result of s (core spec 3.6 rule 4). No draw decides when the old
// agent reports, so the rest of a script means the same with and without it.
func (e *episode) replace(s model.Step) error {
	i := slices.IndexFunc(e.d.inflight, func(o model.Step) bool { return o.ID == s.ID })
	old := e.d.inflight[i]
	e.d.inflight[i] = s
	accepted, err := e.b.LateReport(old)
	for _, what := range accepted {
		e.add(oracle.Violation{Invariant: oracle.OwnReport, Step: s.ID, Detail: "took " + what + " as its result"})
	}
	return err
}

// interrupted reports that id is the plan review and that the engine
// archived the record the harness holds while it ran: a replan interrupts a
// running plan review and the review is issued again as a new record (S17.4,
// the reviewing row of edit-step-started). No other step may be ready while
// the harness holds it.
func (e *episode) interrupted(id string, run *state.RunState) bool {
	begun, ok := e.begun[id]
	if id != graph.PlanReviewStep || !ok || run == nil {
		return false
	}
	for k, r := range run.Steps {
		if state.Archived(k) && state.Unarchived(k) == id && r.State == state.StepStale && r.Started.Equal(begun) {
			return true
		}
	}
	return false
}

// verdict is what noteOrphans decided about a path with no owner: the leaves
// that should have taken it, and the feature that labels it when there is none.
type verdict struct {
	holders []model.TaskID
	feature string
}

// noteOrphans labels each pending path that plan edits left with no leaf to
// commit it, whatever their order. It decides once, at the first pass that
// sees the path with no uncommitted leaf that declares or keeps it: a path
// that some leaf should have taken then (judgeOrphan) gets no
// label, also when that leaf commits later without it. Only a further plan
// edit that drops every such leaf makes the path an orphan after all. A path
// that a leaf owns again, or that is no longer pending, loses its label and
// its history. An edit the engine still holds decides nothing: it adopts the
// edit in a later pass.
func (e *episode) noteOrphans(snap Snapshot) {
	if snap.Run == nil || snap.Plan == nil {
		return
	}
	defer e.noteCommitted(snap.Run)
	e.noteOwned(snap)
	if snap.EditHeld {
		return
	}
	forget := func(p string) {
		if v, ok := e.verdicts[p]; ok {
			e.d.dropPath(v.feature, p)
			delete(e.verdicts, p)
		}
	}
	pending := func(p string) bool { _, ok := snap.Run.PendingBases[p]; return ok }
	for p := range e.verdicts {
		if !pending(p) {
			forget(p)
		}
	}
	maps.DeleteFunc(e.owners, func(p string, _ []model.TaskID) bool { return !pending(p) })
	for p := range snap.Run.PendingBases {
		var owners []model.TaskID
		for _, id := range snap.Plan.Leaves() {
			if it := snap.Run.Items[id]; (it == nil || !it.Committed) && owns(snap, id, p) {
				owners = append(owners, id)
			}
		}
		if len(owners) > 0 {
			e.owners[p] = owners
			forget(p)
			continue
		}
		v, decided := e.verdicts[p]
		if !decided {
			if len(e.owners[p]) == 0 {
				e.owners[p] = e.droppedOwners(p, snap)
			}
			v = e.judgeOrphan(p, snap)
		}
		v.holders = slices.DeleteFunc(slices.Clone(v.holders), func(id model.TaskID) bool {
			return !slices.Contains(snap.Plan.Leaves(), id)
		})
		e.verdicts[p] = v
		if len(v.holders) == 0 {
			e.d.NotePaths(v.feature, p)
		}
	}
}

// droppedOwners lists the leaves that declared path p in the last adopted plan
// in which any leaf did, that had started and had not committed, and that the
// plan has dropped since. No pass saw p pending with such an owner when a step
// adopted that plan between two passes and the next pass adopted the drop.
func (e *episode) droppedOwners(p string, snap Snapshot) []model.TaskID {
	for _, pl := range slices.Backward(snap.Adopted) {
		var out []model.TaskID
		declared := false
		for _, id := range pl.Leaves() {
			if !slices.Contains(pl.Tasks[id].Files, p) || e.committed[id] {
				continue
			}
			declared = true
			if e.d.dispatched[id] && !slices.Contains(snap.Plan.Leaves(), id) {
				out = append(out, id)
			}
		}
		if declared {
			return out
		}
	}
	return nil
}

// owns reports that leaf id declares path p or keeps it (S11.5).
func owns(snap Snapshot, id model.TaskID, p string) bool {
	it := snap.Run.Items[id]
	return slices.Contains(snap.Plan.Tasks[id].Files, p) || (it != nil && slices.Contains(it.Kept, p))
}

// noteOwned adds what each leaf declares and keeps now, and what the adopted
// plans declared for it, to what it ever owned.
func (e *episode) noteOwned(snap Snapshot) {
	for _, pl := range append(slices.Clone(snap.Adopted), snap.Plan) {
		for _, id := range pl.Leaves() {
			if e.owned[id] == nil {
				e.owned[id] = map[string]bool{}
			}
			for _, f := range pl.Tasks[id].Files {
				e.owned[id][f] = true
			}
		}
	}
	for _, id := range snap.Plan.Leaves() {
		if it := snap.Run.Items[id]; it != nil {
			for _, f := range it.Kept {
				e.owned[id][f] = true
			}
		}
	}
}

// judgeOrphan decides about pending path p when a plan edit left it with no
// owner. These leaves should have taken it:
//
//   - a leaf that owned p until it committed, and left p behind;
//   - the leaf that last wrote p, or whose running writer step was briefed
//     with it, when it was uncommitted before the edit: it keeps its own work
//     (S11.5);
//   - a leaf that had started and owned p, in the same way, when an open leaf
//     wrote p before it;
//   - a committed leaf that declares p, when no leaf that owned or wrote p was
//     dropped: the engine handed p to a leaf that never writes again.
//
// None of them holds p when a dropped leaf owned it and had started, or wrote
// it last: p may then hold the dropped work, which no other task commits. An
// open leaf that wrote p last and never owned it keeps nothing either: S11.5 is
// about files a leaf declared. That orphan has another cause, so it gets
// another label (FeatUndeclaredOrphan). So does p when an earlier edit had
// taken it from the open writer and only leaves that never started owned it
// since: the engine does not give it back (FeatHandedOrphan).
func (e *episode) judgeOrphan(p string, snap Snapshot) verdict {
	drop := func(holders ...model.TaskID) verdict { return verdict{holders: holders, feature: FeatDropOrphan} }
	leaves := snap.Plan.Leaves()
	gone := func(id model.TaskID) bool { return !slices.Contains(leaves, id) }
	owners := e.owners[p]
	var out []model.TaskID
	for _, id := range owners {
		if it := snap.Run.Items[id]; !gone(id) && it != nil && it.Committed {
			out = append(out, id)
		}
	}
	last := e.d.lastWriter[p]
	switch {
	case len(out) > 0:
		return drop(out...)
	case last != "" && gone(last):
		return drop()
	case last != "" && !e.committed[last] && !e.owned[last][p]:
		return verdict{feature: FeatUndeclaredOrphan}
	case slices.ContainsFunc(owners, func(id model.TaskID) bool { return gone(id) && e.d.dispatched[id] }):
		return drop()
	}
	for _, id := range leaves {
		briefed := slices.ContainsFunc(e.d.inflight, func(s model.Step) bool {
			return s.Task == id && isWriterStep(s.ID) && slices.Contains(e.briefed[s.ID], p)
		})
		if !e.committed[id] && (id == last || briefed) {
			out = append(out, id)
		}
	}
	if len(out) > 0 && len(owners) > 0 && !slices.ContainsFunc(owners, func(id model.TaskID) bool { return slices.Contains(out, id) }) {
		started := slices.DeleteFunc(slices.Clone(owners), func(id model.TaskID) bool { return !e.d.dispatched[id] })
		if len(started) == 0 {
			return verdict{feature: FeatHandedOrphan}
		}
		return drop(started...)
	}
	if len(out) > 0 || len(owners) > 0 || slices.Contains(e.d.paths[FeatDrop], p) {
		return drop(out...)
	}
	for _, id := range leaves {
		if owns(snap, id, p) {
			out = append(out, id)
		}
	}
	return drop(out...)
}

// noteCommitted records which items are committed. noteOrphans reads it at
// the next pass, where it tells what was committed before that pass adopted
// a plan edit: a pass can adopt an edit and then commit.
func (e *episode) noteCommitted(run *state.RunState) {
	for id, it := range run.Items {
		e.committed[id] = it != nil && it.Committed
	}
}

// checkMutex adds a file-mutex violation for every dispatched leaf that is
// still an uncommitted plan leaf and shares a declared file with leaf.
func (e *episode) checkMutex(step string, leaf model.TaskID, snap Snapshot) {
	if snap.Plan == nil || snap.Plan.Tasks[leaf] == nil {
		return
	}
	mine := snap.Plan.Tasks[leaf].Files
	others := make([]model.TaskID, 0, len(e.d.dispatched))
	for id := range e.d.dispatched {
		others = append(others, id)
	}
	slices.Sort(others)
	for _, id := range others {
		t := snap.Plan.Tasks[id]
		if id == leaf || t == nil || len(t.Children) > 0 {
			continue
		}
		if snap.Run != nil {
			if it := snap.Run.Items[id]; it != nil && it.Committed {
				continue
			}
		}
		var shared []string
		for _, f := range mine {
			if slices.Contains(t.Files, f) {
				shared = append(shared, f)
			}
		}
		if len(shared) > 0 {
			e.add(oracle.Violation{Invariant: oracle.FileMutex, Step: step,
				Detail: fmt.Sprintf("declared %s also held by dispatched leaf %s", strings.Join(shared, ", "), id)})
		}
	}
}

// finishInflight finishes each in-flight step that is not held back. It
// reports whether any step finished and whether any was held back.
func (e *episode) finishInflight(snap Snapshot) (finished, heldBack bool, end End, over bool) {
	for _, s := range slices.Clone(e.d.inflight) {
		if !e.holds(s.ID) {
			continue
		}
		// The draw comes first, so the cap does not shift later draws.
		if e.d.src.Chance(holdBack) && e.held[s.ID] < maxHeld {
			e.held[s.ID]++
			heldBack = true
			continue
		}
		delete(e.held, s.ID)
		o := e.d.Outcome(s, snap.Plan)
		e.release(s.ID)
		if o.Lost {
			continue
		}
		if o.Late {
			e.b.Advance(idleAdvance(snap.Cfg))
		}
		err := e.b.Finish(s, o)
		if errors.Is(err, ErrUnsupported) {
			return finished, heldBack, EndUnsupported, true
		}
		if err != nil && !errors.Is(err, ErrDropped) {
			return finished, heldBack, e.fail(s.ID, "finish", err), true
		}
		if err == nil && e.d.started["chase/"+s.ID] {
			// Only the result that landed under the chase: the writes
			// the chased step made, not its task's earlier ones.
			e.d.NotePaths(FeatResultUnderChase, o.Writes...)
			if s.Kind == model.StepKindAgent {
				// The engine ends the chase of an agent step that finished
				// (endMootChase); the driver never finishes it.
				e.release("chase/" + s.ID)
				delete(e.d.started, "chase/"+s.ID)
			}
		}
		if _, ok := graph.TaskReplanID(s.ID); err == nil && ok && o.Status == model.StatusReplanned {
			e.d.Note(FeatTaskReplan)
			if s.Reason == consultantReason {
				e.d.NotePaths(FeatConsultantReplan, s.ID)
			}
		}
		delete(e.d.started, s.ID)
		finished = finished || err == nil
		if target, ok := strings.CutPrefix(s.ID, "chase/"); ok && err == nil && o.Status == model.StatusStopped {
			delete(e.d.started, target)
			e.release(target)
		}
	}
	return finished, heldBack, "", false
}

// holds reports whether id is in flight.
func (e *episode) holds(id string) bool {
	return slices.ContainsFunc(e.d.inflight, func(s model.Step) bool { return s.ID == id })
}

// release drops id from in-flight.
func (e *episode) release(id string) {
	e.d.inflight = slices.DeleteFunc(e.d.inflight, func(s model.Step) bool { return s.ID == id })
}

// add records each violation once, keyed by its String.
func (e *episode) add(vs ...oracle.Violation) {
	for _, v := range vs {
		if k := v.String(); !e.seen[k] {
			e.seen[k] = true
			e.r.Violations = append(e.r.Violations, v)
		}
	}
}

// fail adds a pass-error violation and returns EndError.
func (e *episode) fail(step, op string, err error) End {
	e.add(oracle.Violation{Invariant: oracle.PassError, Step: step, Detail: op + ": " + err.Error()})
	return EndError
}

func (e *episode) lastTrace() string {
	if len(e.r.Trace) == 0 {
		return ""
	}
	return e.r.Trace[len(e.r.Trace)-1]
}

// idleAdvance is one agent deadline plus a minute.
func idleAdvance(cfg *config.Config) time.Duration {
	minutes := 1
	if cfg != nil {
		minutes += cfg.Deadlines.AgentMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// implementLeaf parses "task-<id>/implement".
func implementLeaf(id string) (model.TaskID, bool) {
	rest, ok := strings.CutPrefix(id, "task-")
	if !ok {
		return "", false
	}
	leaf, ok := strings.CutSuffix(rest, "/implement")
	if !ok || leaf == "" || strings.Contains(leaf, "/") {
		return "", false
	}
	return model.TaskID(leaf), true
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// Filter splits r's violations into those the known-failing list matches
// under r's facts and the fresh ones.
func Filter(r Result, k oracle.KnownFailing) (known, fresh []oracle.Violation) {
	for _, v := range r.Violations {
		if len(k.Match(v, r.Facts())) > 0 {
			known = append(known, v)
		} else {
			fresh = append(fresh, v)
		}
	}
	return known, fresh
}

// Judge logs r's known violations and fails t on each fresh one.
func Judge(t testing.TB, r Result, k oracle.KnownFailing) {
	t.Helper()
	known, fresh := Filter(r, k)
	for _, v := range known {
		t.Logf("known: %s (%s)", v, strings.Join(k.Match(v, r.Facts()), ", "))
	}
	if len(fresh) == 0 {
		return
	}
	tail := r.Trace[max(0, len(r.Trace)-10):]
	for _, v := range fresh {
		t.Errorf("%s\nend %s after %d passes, features [%s]\nlast trace:\n%s",
			v, r.End, r.Passes, strings.Join(r.Features, " "), strings.Join(tail, "\n"))
	}
}

// MustLoadKnown loads the known-failing list at path or fails t.
func MustLoadKnown(t testing.TB, path string) oracle.KnownFailing {
	t.Helper()
	k, err := oracle.LoadKnownFailing(path)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Seeds runs n subtests seed=s..s+n-1, each judging run on Script(seed,
// ScriptLen). s is SeedStart, so a scheduled run can try fresh seeds. A
// limit > 0 stops the loop once that much time has passed. Seeds returns how
// many seeds noted each feature. It reports what the known-failing list excused
// (tally.report).
func Seeds(t *testing.T, n int, limit time.Duration, k oracle.KnownFailing, run func(*testing.T, []byte) Result) map[string]int {
	t.Helper()
	c := newTally()
	start := time.Now()
	first, err := SeedStart()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seeds %d..%d", first, first+n-1)
	for seed := first; seed < first+n; seed++ {
		if limit > 0 && time.Since(start) > limit {
			t.Logf("time limit %v reached before seed %d", limit, seed)
			break
		}
		judgeSeed(t, seed, k, run, c)
	}
	c.report(t)
	if v := os.Getenv("SPINDLE_FUZZ_KNOWN_MAX"); v != "" {
		if err := c.overLimit(v); err != nil {
			t.Error(err)
		}
	}
	return c.hits
}

// tally counts what the seeds of one test did.
type tally struct {
	seeds int
	// hits counts the seeds that noted each feature, known those that each
	// known-failing entry excused a violation of, excused those that at least
	// one entry did.
	hits, known map[string]int
	excused     int
}

func newTally() *tally { return &tally{hits: map[string]int{}, known: map[string]int{}} }

// add counts one episode.
func (c *tally) add(r Result, k oracle.KnownFailing) {
	c.seeds++
	for _, f := range r.Features {
		c.hits[f]++
	}
	ids := map[string]bool{}
	for _, v := range r.Violations {
		for _, id := range k.Match(v, r.Facts()) {
			ids[id] = true
		}
	}
	for id := range ids {
		c.known[id]++
	}
	if len(ids) > 0 {
		c.excused++
	}
}

// String is one line: how many seeds ran, how many of them met a known failure,
// and how many each known-failing entry excused.
func (c *tally) String() string {
	share := func(n int) string { return fmt.Sprintf("%d (%.1f%%)", n, 100*float64(n)/float64(max(c.seeds, 1))) }
	out := fmt.Sprintf("%d seeds, %s met a known failure", c.seeds, share(c.excused))
	for i, id := range slices.Sorted(maps.Keys(c.known)) {
		sep := ", "
		if i == 0 {
			sep = ": "
		}
		out += sep + id + " " + share(c.known[id])
	}
	return out
}

// limitSeeds is the fewest seeds a share is judged on.
const limitSeeds = 200

// overLimit returns an error when one known-failing entry excused more than
// limit percent of the seeds. A defect can hide behind an entry that matches
// it; a share that rises is its only sign.
func (c *tally) overLimit(limit string) error {
	m, err := strconv.Atoi(limit)
	if err != nil || m <= 0 || m > 100 {
		return fmt.Errorf("fuzz: SPINDLE_FUZZ_KNOWN_MAX=%q is not a percentage", limit)
	}
	if c.seeds < limitSeeds {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(c.known)) {
		if n := c.known[id]; 100*n > m*c.seeds {
			return fmt.Errorf("known-failing entry %s excused %d of %d seeds, more than %d%%: look for a new defect it hides", id, n, c.seeds, m)
		}
	}
	return nil
}

// report logs the tally. A passing go test prints no log, so with
// SPINDLE_FUZZ_OUT set it also writes the line to <test name>-known.txt there,
// and the nightly workflow shows it on a green run too.
func (c *tally) report(t *testing.T) {
	t.Helper()
	line := t.Name() + ": " + c.String()
	t.Log(line)
	out := os.Getenv("SPINDLE_FUZZ_OUT")
	if out == "" {
		return
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Error(err)
		return
	}
	if err := os.WriteFile(filepath.Join(out, strings.ReplaceAll(t.Name(), "/", "_")+"-known.txt"), []byte(line+"\n"), 0o644); err != nil {
		t.Error(err)
	}
}

// Replay runs one subtest per seed of the regression list at path, as Seeds
// runs a range. It ignores SPINDLE_FUZZ_SEED_START and the budgets. With
// -short it runs only the first seed of each group of the list.
func Replay(t *testing.T, path string, k oracle.KnownFailing, run func(*testing.T, []byte) Result) {
	t.Helper()
	groups, err := ReadSeeds(path)
	if err != nil {
		t.Fatal(err)
	}
	c := newTally()
	for _, seeds := range groups {
		if testing.Short() {
			seeds = seeds[:1]
		}
		for _, seed := range seeds {
			judgeSeed(t, seed, k, run, c)
		}
	}
	c.report(t)
}

// judgeSeed runs the subtest of one seed and counts it in c. When SPINDLE_FUZZ_OUT is set, a seed with a fresh violation writes
// its script there as <test name>-seed-<n>.
func judgeSeed(t *testing.T, seed int, k oracle.KnownFailing, run func(*testing.T, []byte) Result, c *tally) {
	name := strings.ReplaceAll(t.Name(), "/", "_")
	t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
		script := Script(uint64(seed), ScriptLen)
		r := run(t, script)
		c.add(r, k)
		Judge(t, r, k)
		if _, fresh := Filter(r, k); len(fresh) > 0 {
			if out := os.Getenv("SPINDLE_FUZZ_OUT"); out != "" {
				path := filepath.Join(out, fmt.Sprintf("%s-seed-%d", name, seed))
				if err := WriteCorpus(path, script); err != nil {
					t.Error(err)
				} else {
					t.Logf("script written to %s", path)
				}
			}
		}
	})
}

// ReadSeeds reads a list of seeds split by white space, in groups. A # starts a
// comment that runs to the end of its line, and a line that holds only a
// comment ends the group before it. An empty list, a repeated seed and a word
// that is not a positive integer are errors.
func ReadSeeds(path string) ([][]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out [][]int
	open := false
	seen := map[int]bool{}
	for i, line := range strings.Split(string(b), "\n") {
		line, _, comment := strings.Cut(line, "#")
		if comment && strings.TrimSpace(line) == "" {
			open = false
		}
		for _, w := range strings.Fields(line) {
			n, err := strconv.Atoi(w)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("%s:%d: %q is not a seed", path, i+1, w)
			}
			if seen[n] {
				return nil, fmt.Errorf("%s:%d: seed %d is listed twice", path, i+1, n)
			}
			seen[n] = true
			if !open {
				out, open = append(out, nil), true
			}
			out[len(out)-1] = append(out[len(out)-1], n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no seeds", path)
	}
	return out, nil
}

// SeedStart is the first seed Seeds runs: SPINDLE_FUZZ_SEED_START, or 1
// when it is unset. A set value that is not a positive integer is an error,
// so a scheduled run never silently re-runs the per-PR seeds.
func SeedStart() (int, error) {
	v := os.Getenv("SPINDLE_FUZZ_SEED_START")
	if v == "" {
		return 1, nil
	}
	if k, err := strconv.Atoi(v); err == nil && k > 0 {
		return k, nil
	}
	return 0, fmt.Errorf("fuzz: SPINDLE_FUZZ_SEED_START=%q is not a positive integer", v)
}
