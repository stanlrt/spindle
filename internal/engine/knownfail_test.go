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

// autopilot finishes a running run benignly, adopting running agent steps.
func autopilot(e *env, features ...string) fuzz.Result {
	d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
	d.Note(features...)
	_, rs := e.rs()
	for _, id := range sortedKeys(rs.Steps) {
		if r := rs.Steps[id]; r.State == state.StepRunning && r.Kind == model.StepKindAgent {
			d.Adopt(model.Step{ID: r.ID, Kind: r.Kind, Role: r.Role, Task: r.Task, Statuses: r.Statuses})
		}
	}
	return fuzz.Run(attachEngineBackend(e), d, 150)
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

// engineSeed replays the engine episode of fuzz.Script(seed, 512).
func engineSeed(seed uint64) func(t *testing.T) fuzz.Result {
	return func(t *testing.T) fuzz.Result { return runEngineScript(t, fuzz.Script(seed, 512)) }
}

// chaseAfterDone starts the sequential-final-checks stall with both final
// reviews out. pastDeadline moves the clock so the next pass chases every
// running agent.
func chaseAfterDone(t *testing.T) (e *env, d graph.Decision, pastDeadline func()) {
	e = loadStall(t, "sequential-final-checks")
	e.clock = stallNow
	return e, e.next(), func() { e.clock = stallNow.Add(300 * time.Minute) }
}

var pinned = map[string]func(t *testing.T) fuzz.Result{
	// D1, fix-wave shape: final/fix-1 writes a.txt and is done before its
	// chase reports stopped; the stopped chase archives the done wave, so no
	// final commit takes a.txt.
	"D1-stuck": func(t *testing.T) fuzz.Result {
		e, d, late := chaseAfterDone(t)
		e.agentDone(d, "final/review", finalFail)
		e.agentDone(d, "final/refactor", reviewPass)
		fix := e.step(e.next(), "final/fix-1")
		e.write("a.txt", "fixed\n")
		late()
		e.step(e.next(), "chase/final/fix-1")
		e.reportFor(fix, writerDone)
		e.mustDone("final/fix-1", "", DoneOpts{})
		e.mustDone("chase/final/fix-1", model.StatusStopped, DoneOpts{})
		return autopilot(e, fuzz.FeatResultUnderChase)
	},
	// D1, review shape: final/refactor passes while its chase is out; the
	// chase record stays running, so finish becomes ready next to it.
	"D1-finish": func(t *testing.T) fuzz.Result {
		e, d, late := chaseAfterDone(t)
		e.agentDone(d, "final/review", reviewPass)
		refactor := e.step(d, "final/refactor")
		late()
		e.step(e.next(), "chase/final/refactor")
		e.reportFor(refactor, reviewPass)
		e.mustDone("final/refactor", "", DoneOpts{})
		return autopilot(e, fuzz.FeatResultUnderChase)
	},
	"D2":   engineSeed(41),
	"W1-b": engineSeed(18),
	// W1-N3: task-1.1/code-check fails and task-1.1/fix-1 writes b.txt plus
	// the undeclared c.txt. Only implement results are promoted, so c.txt
	// never reaches a task review or the task commit.
	"W1-N3": func(t *testing.T) fuzz.Result {
		sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"b.txt"}}}}
		b := newEngineBackend(t, sc)
		benign := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		override := map[string]fuzz.Outcome{
			"task-1.1/implement":  {Status: model.StatusDone, Writes: []string{"b.txt"}},
			"task-1.1/code-check": {Exit: 1},
			"task-1.1/fix-1":      {Status: model.StatusDone, Writes: []string{"b.txt", "c.txt"}},
		}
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
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		d.Note("undeclared")
		return fuzz.Run(b, d, 150)
	},
	"W1-a": func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		e.dropTask2(func() { e.write("c.txt", "C\n") }, r3parent("3"), r3leaf("3.1", "a.txt"))
		return autopilot(e, "drop", "drop-orphan")
	},
	"W1-N1": func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		dropTo(e, func() { e.write("b.txt", "B\n"); e.write("c.txt", "C\n") })
		e.agentDone(e.next(), "plan-review", reviewPass)
		return autopilot(e, "undeclared", "drop")
	},
	"W1-N2": func(t *testing.T) fuzz.Result {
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
		return autopilot(e, "drop", "git-fault")
	},
	// The benign two-leaf run: CheckAsk returns no ids while finish runs.
	"check-ask-finish": func(t *testing.T) fuzz.Result {
		sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
			{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"a.txt", "b.txt"}}}}
		return fuzz.Run(newEngineBackend(t, sc), fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), 150)
	},
}

func TestKnownFailingStillFail(t *testing.T) {
	k, err := oracle.LoadKnownFailing(filepath.Join(testdataDir, "known-failing.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range k {
		t.Run(entry.ID, func(t *testing.T) {
			var r fuzz.Result
			switch pin := pinned[entry.ID]; {
			case entry.Seed != "-":
				r = replaySeed(t, entry.Seed)
			case pin != nil:
				r = pin(t)
			default:
				t.Fatalf("%s has seed - and no pinned scenario", entry.ID)
			}
			for _, v := range r.Violations {
				if slices.Contains(k.Match(v, r.Features), entry.ID) {
					t.Logf("still fails: %s", v)
					return
				}
			}
			t.Errorf("STALE ENTRY %s (ref: %s): it no longer reproduces a %s violation (end %s, violations %v); "+
				"the defect looks fixed, so remove its line from testdata/known-failing.txt and its pinned scenario, if any",
				entry.ID, entry.Ref, entry.Invariant, r.End, r.Violations)
		})
	}
	for _, id := range slices.Sorted(maps.Keys(pinned)) {
		if !slices.ContainsFunc(k, func(e oracle.KnownEntry) bool { return e.ID == id }) {
			t.Errorf("pinned scenario %s has no line in known-failing.txt", id)
		}
	}
}
