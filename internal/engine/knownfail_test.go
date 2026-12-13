package engine

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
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

var pinned = map[string]func(t *testing.T) fuzz.Result{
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
