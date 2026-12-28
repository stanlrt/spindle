package fuzz

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

const knownPath = "../engine/testdata/known-failing.txt"

func runGraphScript(t *testing.T, script []byte) Result {
	r, err := RunGraphScript(worldConfig(t), script)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func FuzzGraph(f *testing.F) {
	for s := uint64(1); s <= 4; s++ {
		f.Add(Script(s, ScriptLen))
	}
	k := MustLoadKnown(f, knownPath)
	f.Fuzz(func(t *testing.T, script []byte) { Judge(t, runGraphScript(t, script), k) })
}

// phaseMachine is GraphMachine with the D5 phase property checked after
// every Apply: the stored ItemState.Phase of each item equals the phase
// graph.Recover stores for it on a copy of the run with no chart (PhaseOf
// plus the cap-spent rows, S17.8). An item is exempt until its own next
// Apply when a Decide moved its stored phase (the S17.7 condition rows), or
// when a chase of one of its steps ended stopped: the World archives the
// stopped step between passes and step-lost fires at the next Decide.
type phaseMachine struct {
	t       *testing.T
	plan    *plan.Plan
	moved   map[model.TaskID]bool
	checked int
	skipped int
	exempt  int
}

var _ Machine = (*phaseMachine)(nil)

// storedPhases maps each item to its stored phase.
func storedPhases(run *state.RunState) map[model.TaskID]string {
	out := make(map[model.TaskID]string, len(run.Items))
	for id, it := range run.Items {
		out[id] = it.Phase
	}
	return out
}

// Decide calls graph.Decide and marks every item whose stored phase it moved.
func (m *phaseMachine) Decide(in graph.Input) graph.Decision {
	m.plan = in.Plan
	before := storedPhases(in.Run)
	d := graph.Decide(in)
	for id, ph := range storedPhases(in.Run) {
		if old, ok := before[id]; !ok || old != ph {
			m.moved[id] = true
		}
	}
	return d
}

// Apply calls graph.Apply. The record's own item is no longer exempt after
// this Apply; a stopped chase exempts the item of the chased task step.
// Every item that is not exempt is checked against the recovered phase.
func (m *phaseMachine) Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report, cfg *config.Config, files []string) []state.LedgerEvent {
	evs := graph.Apply(run, rec, rep, cfg, files)
	delete(m.moved, rec.Task)
	if id, ok := stoppedChaseTask(rec); ok {
		m.moved[id] = true
	}
	want := recoveredPhases(m.t, run, cfg, m.plan)
	for id, it := range run.Items {
		if m.moved[id] {
			m.exempt++
			continue
		}
		ph := want[id]
		if ph == "" {
			m.skipped++
			continue
		}
		m.checked++
		if it.Phase != ph {
			m.t.Errorf("after %s: item %s stored phase %q, recovered %q", rec.ID, id, it.Phase, ph)
		}
	}
	return evs
}

// stoppedChaseTask returns the task of the step a chase record stopped.
func stoppedChaseTask(rec *state.StepRecord) (model.TaskID, bool) {
	target, ok := graph.ChaseTarget(rec.ID)
	if !ok || rec.Status != model.StatusStopped || !graph.IsTaskStep(target) {
		return "", false
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(target, graph.TaskPrefix), "/")
	return model.TaskID(id), true
}

// recoveredPhases runs graph.Recover on a JSON copy of run with no chart
// and every item phase blanked, and returns the item phases it stores. The
// blanking keeps an item Recover does not set from comparing its stored
// phase with itself.
func recoveredPhases(t *testing.T, run *state.RunState, cfg *config.Config, pl *plan.Plan) map[model.TaskID]string {
	t.Helper()
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var cp state.RunState
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	cp.Chart = nil
	for _, it := range cp.Items {
		it.Phase = ""
	}
	graph.Recover(graph.Input{Run: &cp, Cfg: cfg, Plan: pl})
	return storedPhases(&cp)
}

// graphSeeds is fixed per PR; measured to keep the package within budget.
const graphSeeds = 800

// phaseCounts sums what the phase checks of several episodes did.
type phaseCounts struct{ checked, skipped, exempt int }

// runPhaseChecked runs one graph-level episode over script with the D5 phase
// property checked after every Apply, and adds its counts to n.
func runPhaseChecked(t *testing.T, script []byte, n *phaseCounts) Result {
	t.Helper()
	cfg := worldConfig(t)
	src := NewSource(script)
	sc := GenScenario(src, graphLeaves)
	pm := &phaseMachine{t: t, moved: map[model.TaskID]bool{}}
	w, err := NewWorld(pm, cfg, sc, GraphStart)
	if err != nil {
		t.Fatal(err)
	}
	r := Run(w, NewDriver(src, GraphAlphabet), graphPasses)
	n.checked, n.skipped, n.exempt = n.checked+pm.checked, n.skipped+pm.skipped, n.exempt+pm.exempt
	return r
}

func TestGraphProperty(t *testing.T) {
	n, limit, err := Budget(graphSeeds, graphSeeds/5, testing.Short())
	if err != nil {
		t.Fatal(err)
	}
	var c phaseCounts
	hits := Seeds(t, n, limit, MustLoadKnown(t, knownPath), func(t *testing.T, script []byte) Result {
		return runPhaseChecked(t, script, &c)
	})
	t.Logf("phase checks over %d seeds: %d checked, %d skipped (no recovered phase), %d exempt", n, c.checked, c.skipped, c.exempt)
	t.Logf("feature hits over %d seeds: %v", n, hits)
	// The World corpus reaches the S17.10 stop path (TestStopPathDiverges was
	// deleted; TestGraphProperty only logs hits).
	if hits[FeatFixWavesStop] == 0 {
		t.Errorf("no seed reaches the stop path (%s)", FeatFixWavesStop)
	}
}

// TestGraphRegressionSeeds replays every seed of TestGraphProperty that once
// failed a nightly run.
func TestGraphRegressionSeeds(t *testing.T) {
	var c phaseCounts
	Replay(t, "testdata/regression-seeds.txt", MustLoadKnown(t, knownPath), func(t *testing.T, script []byte) Result {
		return runPhaseChecked(t, script, &c)
	})
}
