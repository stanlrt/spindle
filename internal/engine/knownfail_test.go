package engine

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// faults maps each feature a pin's hand-made faults stand for to the paths
// they left unowned.
type faults map[string][]string

// note records f on d.
func (f faults) note(d *fuzz.Driver) {
	for feat, paths := range f {
		d.NotePaths(feat, paths...)
	}
}

// autopilot finishes a running run benignly, adopting running agent steps.
func autopilot(e *env, f faults) fuzz.Result {
	d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	f.note(d)
	_, rs := e.rs()
	for _, id := range sortedKeys(rs.Steps) {
		if r := rs.Steps[id]; r.State == state.StepRunning && r.Kind == model.StepKindAgent {
			d.Adopt(model.Step{ID: r.ID, Kind: r.Kind, Role: r.Role, Task: r.Task, Statuses: r.Statuses})
		}
	}
	return fuzz.Run(attachEngineBackend(e), d, enginePasses)
}

// dropTo is dropTask2 without its last pass, so a pin can act between the
// plan change and the plan review.
func dropTo(e *env, write func()) {
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 5\n")
	e.startPlan(r3parent("1"), r3leaf("1.1", "b.txt"), r3parent("2"), r3leaf("2.1", "a.txt"))
	d := e.next()
	e.step(d, "task-1.1/implement")
	e.step(d, "task-2.1/implement")
	write()
	e.write("plan.md", planText("feat", "demo", r3parent("1"), r3leaf("1.1", "b.txt"), r3parent("3"), r3leaf("3.1", "a.txt")))
}

// engineSeed replays the engine episode of fuzz.Script(seed, ScriptLen).
// A driver or generator change can reshape the episode, so a stale seed
// pin may mean drift rather than a fix.
func engineSeed(seed uint64) pin {
	return pin{seed: true, run: func(t *testing.T) fuzz.Result {
		return runEngineScript(t, fuzz.Script(seed, fuzz.ScriptLen), false)
	}}
}

// pin reproduces a known-failing entry. seed marks a pin that replays a
// fuzz seed rather than a hand-made scenario.
type pin struct {
	run  func(t *testing.T) fuzz.Result
	seed bool
}

// driveTo finishes every ready step of b benignly, with the outcomes in
// override for their steps, until each override has run. It fails t when
// an override never becomes ready.
func driveTo(t *testing.T, b *engineBackend, override map[string]fuzz.Outcome) {
	t.Helper()
	benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	for pass := 0; pass < 20 && len(override) > 0; pass++ {
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := b.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Ready {
			o, ok := override[a.Step.ID]
			if !ok {
				o = benign.Outcome(a.Step, snap.Plan)
			}
			delete(override, a.Step.ID)
			if err := b.Finish(a.Step, o); err != nil {
				t.Fatalf("finish %s: %v", a.Step.ID, err)
			}
		}
	}
	if len(override) > 0 {
		t.Fatalf("steps never ready: %v", slices.Sorted(maps.Keys(override)))
	}
}

var pinned = map[string]pin{
	// D2: a drop re-emits plan-review, the harness starts it, and in the
	// same pass task-<id>/replan finishes replanned and deletes the running
	// plan-review, so the first one's result lands on an unknown step.
	"D2": engineSeed(41),
	// W1-b: task 1.1 declares [b.txt, a.txt] and writes both; a narrow
	// removes a.txt, so the task commit takes b.txt only and no leaf owns
	// a.txt.
	"W1-b": {run: func(t *testing.T) fuzz.Result {
		sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt", "a.txt"}}}}
		b := newEngineBackend(t, sc)
		driveTo(t, b, map[string]fuzz.Outcome{
			"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"b.txt", "a.txt"}},
		})
		if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutNarrow, Task: "1.1"}); err != nil || !ok {
			t.Fatalf("narrow: %v %v", ok, err)
		}
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		faults{fuzz.FeatNarrow: {"a.txt"}}.note(d)
		return fuzz.Run(b, d, enginePasses)
	}},
	// W1-N3: task-1.1/code-check fails and task-1.1/fix-1 writes b.txt plus
	// the undeclared c.txt. Only implement results are promoted, so c.txt
	// never reaches a task review or the task commit.
	"W1-N3": {run: func(t *testing.T) fuzz.Result {
		sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt"}}}}
		b := newEngineBackend(t, sc)
		driveTo(t, b, map[string]fuzz.Outcome{
			"task-1.1/implement":  {Status: model.StatusDone, Writes: []string{"b.txt"}},
			"task-1.1/code-check": {Exit: 1},
			"task-1.1/fix-1":      {Status: model.StatusDone, Writes: []string{"b.txt", "c.txt"}},
		})
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		faults{fuzz.FeatUndeclared: {"c.txt"}, fuzz.FeatUndeclaredFix: {"c.txt"}}.note(d)
		return fuzz.Run(b, d, enginePasses)
	}},
	"W1-a": {run: func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		e.dropTask2(func() { e.write("c.txt", "C\n") }, r3parent("3"), r3leaf("3.1", "a.txt"))
		return autopilot(e, faults{fuzz.FeatDrop: {"c.txt"}, fuzz.FeatDropOrphan: {"c.txt"}})
	}},
	"W1-N1": {run: func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		dropTo(e, func() { e.write("b.txt", "B\n"); e.write("c.txt", "C\n") })
		e.agentDone(e.next(), "plan-review", reviewPass)
		return autopilot(e, faults{fuzz.FeatUndeclared: {"c.txt"}, fuzz.FeatDrop: {"b.txt", "c.txt"}})
	}},
	"W1-N2": {run: func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		dropTo(e, func() { e.write("a.txt", "x\n") })
		d := e.next()
		if err := e.rsStore().Update(func(rs *state.RunState) error {
			if rs.PendingBases == nil {
				t.Fatal("a.txt is not pending after the drop")
			}
			rs.PendingBases["a.txt"] = strings.Repeat("deadbeef", 5)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		e.agentDone(d, "plan-review", reviewPass)
		return autopilot(e, faults{fuzz.FeatDrop: {"a.txt"}, fuzz.FeatGitFault: nil})
	}},
	// The benign two-leaf run (task-9-report.md): CheckAsk returns no ids
	// while finish runs. It repeats TestEngineBackendBenignRun's episode;
	// the duplicate run is cheap.
	"check-ask-finish": {run: func(t *testing.T) fuzz.Result {
		return fuzz.Run(newEngineBackend(t, benignTwoLeaf), fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses)
	}},
}

// matchKey is what Match compares of an entry. Entries with one key cannot
// be told apart by any violation.
func matchKey(e oracle.KnownEntry) string {
	return e.Invariant + "|" + strings.Join(e.Features, "+") + "|" + e.Detail
}

func TestKnownFailingStillFail(t *testing.T) {
	k, err := oracle.LoadKnownFailing(filepath.Join(testdataDir, "known-failing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, e := range k {
		keys[e.ID] = matchKey(e)
	}
	for _, entry := range k {
		t.Run(entry.ID, func(t *testing.T) {
			var r fuzz.Result
			p, pinnedOK := pinned[entry.ID]
			switch {
			case entry.Seed != "-":
				r = replaySeed(t, entry.Seed)
			case pinnedOK:
				r = p.run(t)
			default:
				t.Fatalf("%s has seed - and no pinned scenario", entry.ID)
			}
			// The reproducing violation must match this entry and no entry
			// with another match key, so another defect cannot keep this
			// line alive.
			for _, v := range r.Violations {
				ids := k.Match(v, r.Facts())
				if !slices.Contains(ids, entry.ID) {
					continue
				}
				others := slices.DeleteFunc(ids, func(id string) bool { return keys[id] == keys[entry.ID] })
				if len(others) > 0 {
					t.Logf("confounded: %s also matches %v", v, others)
					continue
				}
				t.Logf("still fails: %s", v)
				return
			}
			hint := "the defect looks fixed, so remove its line from testdata/known-failing.txt and its pinned scenario, if any"
			if entry.Seed != "-" || p.seed {
				hint = "the defect looks fixed, or the seed drifted after a driver or generator change: re-pin it before deleting the line"
			}
			t.Errorf("STALE ENTRY %s (ref: %s): it no longer reproduces a %s violation that only it explains (end %s, violations %v); %s",
				entry.ID, entry.Ref, entry.Invariant, r.End, r.Violations, hint)
		})
	}
	for _, id := range slices.Sorted(maps.Keys(pinned)) {
		if !slices.ContainsFunc(k, func(e oracle.KnownEntry) bool { return e.ID == id }) {
			t.Errorf("pinned scenario %s has no line in known-failing.txt", id)
		}
	}
}

// chaseAfterDone starts the sequential-final-checks stall with both final
// reviews out. pastDeadline moves the clock so the next pass chases every
// running agent.
func chaseAfterDone(t *testing.T) (e *env, d graph.Decision, pastDeadline func()) {
	e = loadStall(t, "sequential-final-checks")
	e.clock = stallNow
	return e, e.next(), func() { e.clock = stallNow.Add(300 * time.Minute) }
}

// mustNotRun fails t unless a late result for the chase step id fails as
// not running.
func mustNotRun(t *testing.T, e *env, id string, status model.Status) {
	t.Helper()
	err := e.done(id, status, DoneOpts{})
	if err == nil || !strings.Contains(err.Error(), "step "+id+" is not running") {
		t.Fatalf("late %s %s: got %v, want step %s is not running", status, id, err, id)
	}
}

// noRunningChase fails t when a chase record is still running.
func noRunningChase(t *testing.T, e *env) {
	t.Helper()
	_, rs := e.rs()
	for k, r := range rs.Steps {
		if strings.HasPrefix(k, "chase/") && r.State == state.StepRunning {
			t.Fatalf("%s still running after its target finished", k)
		}
	}
}

// mustEndClean runs e to its end and fails t unless it ends done with no
// stuck, finish-clean or pass-error violation: the D1 shapes. The stall
// fixture's other violations (check-ask-finish, terminal-phase) are not D1.
func mustEndClean(t *testing.T, e *env) {
	t.Helper()
	r := autopilot(e, nil)
	if r.End != fuzz.EndDone {
		t.Fatalf("end %s, violations %v", r.End, r.Violations)
	}
	for _, v := range r.Violations {
		if v.Invariant == oracle.Stuck || v.Invariant == oracle.FinishClean || v.Invariant == oracle.PassError {
			t.Errorf("D1 violation: %s", v)
		}
	}
}

// The D1-stuck shape: final/fix-1 writes a.txt and is done before its
// chase reports stopped. The done wave stays live, so a final commit takes
// a.txt.
func TestChaseAfterDoneWave(t *testing.T) {
	e, d, late := chaseAfterDone(t)
	e.agentDone(d, "final/review", finalFail)
	e.agentDone(d, "final/refactor", reviewPass)
	fix := e.step(e.next(), "final/fix-1")
	e.write("a.txt", "fixed\n")
	late()
	e.step(e.next(), "chase/final/fix-1")
	e.reportFor(fix, writerDone)
	e.mustDone("final/fix-1", "", DoneOpts{})
	noRunningChase(t, e)
	mustNotRun(t, e, "chase/final/fix-1", model.StatusStopped)

	_, rs := e.rs()
	if r := rs.Steps["final/fix-1"]; r == nil || r.State != state.StepDone {
		t.Fatalf("final/fix-1 = %+v, want a live done record", r)
	}
	for k := range rs.Steps {
		if strings.HasPrefix(k, "final/fix-1"+state.ArchiveMarker) {
			t.Fatalf("done wave archived as %s", k)
		}
	}
	mustEndClean(t, e)
}

// The D1-finish shape: final/refactor passes while its chase is out. The
// chase ends with it, so finish never becomes ready next to a running
// chase, and a late answered chase fails.
func TestChaseAfterDoneReview(t *testing.T) {
	e, d, late := chaseAfterDone(t)
	e.agentDone(d, "final/review", reviewPass)
	refactor := e.step(d, "final/refactor")
	late()
	e.step(e.next(), "chase/final/refactor")
	e.reportFor(refactor, reviewPass)
	e.mustDone("final/refactor", "", DoneOpts{})
	noRunningChase(t, e)
	mustNotRun(t, e, "chase/final/refactor", model.StatusAnswered)

	_, rs := e.rs()
	if r := rs.Steps["final/refactor"]; r == nil || r.State != state.StepDone || r.Status != model.StatusPass {
		t.Fatalf("final/refactor = %+v, want done pass", r)
	}
	mustEndClean(t, e)
}
