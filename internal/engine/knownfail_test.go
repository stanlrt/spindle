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

// finalFail is a final review that fails with one finding at path.
func finalFail(path string) string {
	return "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"" + path + "\"\nsummary = \"bad\"\n"
}

// finalWave fails the ready final review with a finding at path and passes
// the refactor review, so the next pass emits the next final fix wave.
func finalWave(e *env, path string) {
	d := e.next()
	e.agentDone(d, "final/review", finalFail(path))
	e.agentDone(d, "final/refactor", reviewPass)
}

// finalStall loads the stall where both leaves are committed and the final
// reviews are ready, on the stall's clock.
func finalStall(t *testing.T) *env {
	e := loadStall(t, "sequential-final-checks")
	e.clock = stallNow
	return e
}

// graphSeed runs graph-level episode n of the fixed seed set (Script(n, 512)).
func graphSeed(n uint64) func(t *testing.T) fuzz.Result {
	return func(t *testing.T) fuzz.Result {
		cfg, err := fuzz.ConfigFor(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		r, err := fuzz.RunGraphScript(cfg, fuzz.Script(n, 512), time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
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
	// Fix wave 1 edits a.txt, its re-review fails, fix wave 2 edits b.txt:
	// final/commit-2 commits only b.txt and a.txt stays uncommitted.
	"final-multiwave": func(t *testing.T) fuzz.Result {
		e := finalStall(t)
		finalWave(e, "a.txt")
		d := e.next()
		e.step(d, "final/fix-1")
		e.write("a.txt", "fix one\n")
		e.agentDone(d, "final/fix-1", writerDone)
		finalWave(e, "b.txt")
		d = e.next()
		e.step(d, "final/fix-2")
		e.write("b.txt", "fix two\n")
		e.agentDone(d, "final/fix-2", writerDone)
		return autopilot(e)
	},
	"final-multiwave-g53": graphSeed(53),
	// Fix wave 1 writes a.txt and reports blocked-context: FixWaves stays
	// 0, so no final commit ever takes a.txt.
	"final-blocked-wave": func(t *testing.T) fuzz.Result {
		e := finalStall(t)
		finalWave(e, "a.txt")
		d := e.next()
		e.step(d, "final/fix-1")
		e.write("a.txt", "fix one\n")
		e.agentDone(d, "final/fix-1", "status = \"blocked-context\"\ntests = \"go test\"\n")
		return autopilot(e)
	},
	"final-blocked-wave-g1": graphSeed(1),
	"final-blocked-wave-g2": graphSeed(2),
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
