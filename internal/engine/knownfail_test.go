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
	"github.com/stanlrt/spindle/internal/report"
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

// planEdit rewrites the plan to the scenario to once step after is done.
type planEdit struct {
	after string
	to    fuzz.Scenario
}

// editedBackend makes edits in order, each before the first pass that sees
// its step done.
type editedBackend struct {
	*engineBackend
	edits []planEdit
}

func (b *editedBackend) Next() (graph.Decision, error) {
	if len(b.edits) > 0 {
		rs, err := b.store.Load()
		if err != nil {
			return graph.Decision{}, err
		}
		if r := rs.Steps[b.edits[0].after]; r != nil && r.State == state.StepDone {
			if err := b.writeFile(b.planPath, b.edits[0].to.PlanText()); err != nil {
				return graph.Decision{}, err
			}
			b.sc, b.edits = b.edits[0].to, b.edits[1:]
		}
	}
	return b.engineBackend.Next()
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
	"W1-a": {run: func(t *testing.T) fuzz.Result {
		e := newEnv(t)
		e.dropTask2(func() { e.write("c.txt", "C\n") }, r3parent("3"), r3leaf("3.1", "a.txt"))
		return autopilot(e, faults{fuzz.FeatDrop: {"c.txt"}, fuzz.FeatDropOrphan: {"c.txt"}})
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
	// The stop answer accepts the failed final/review. The gate then fails,
	// and the wave for it ends blocked after it wrote b.txt, a file the
	// review did not cite.
	"accepted-review": {run: func(t *testing.T) fuzz.Result {
		b := newEngineBackend(t, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"a.txt", "b.txt"}}}})
		for _, o := range []map[string]fuzz.Outcome{
			{"final/review": {Status: model.StatusFail, Severity: report.SeverityImportant}},
			{"final/fix-1": {Status: model.StatusBlockedContext}},
			{"human/fix-waves": {Status: model.StatusAnswered, Accept: true}},
			{"gate/lint": {Exit: 1}},
			{"final/fix-1": {Status: model.StatusBlockedContext, Writes: []string{"b.txt"}}},
		} {
			driveTo(t, b, o)
		}
		d := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		d.Note(fuzz.FeatFixWavesStop)
		return fuzz.Run(b, d, enginePasses)
	}},
	// The consultant asks for a replan and the replan keeps the plan.
	"consultant-replan": {run: func(t *testing.T) fuzz.Result {
		b := newEngineBackend(t, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}})
		driveTo(t, b, map[string]fuzz.Outcome{"task-1.1/implement": {Status: model.StatusBlockedDesign, Writes: []string{"a.txt"}}})
		driveTo(t, b, map[string]fuzz.Outcome{"task-1.1/consultant": {Status: model.StatusReplan}})
		return fuzz.Run(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), 30)
	}},
	// Task 1.1 writes d.txt undeclared and ends blocked, so nothing checks its
	// writes. Task 1.2 ends done: the promote check finds d.txt, blames task
	// 1.2, and its replan declares d.txt. Then the plan drops task 1.2.
	"undeclared-orphan": {run: func(t *testing.T) fuzz.Result {
		b := newEngineBackend(t, fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
			{ID: "1.1", Files: []string{"c.txt"}}, {ID: "1.2", Files: []string{"b.txt"}}}})
		d, err := b.Next()
		if err != nil {
			t.Fatal(err)
		}
		finishPlanReview(t, b, d)
		first := readyStep(t, b, "task-1.1/implement")
		_, rs := b.e.rs()
		second := rs.Steps["task-1.2/implement"]
		if second == nil {
			t.Fatal("task-1.2/implement does not run beside task-1.1/implement")
		}
		dr := fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign)
		dr.Wrote("1.1", "c.txt", "d.txt")
		if err := b.Finish(first, fuzz.Outcome{Status: model.StatusBlockedReasoning, Writes: []string{"c.txt", "d.txt"}}); err != nil {
			t.Fatal(err)
		}
		if err := b.Finish(model.Step{ID: second.ID, Kind: second.Kind, Role: second.Role, Task: second.Task}, fuzz.Outcome{Status: model.StatusDone}); err != nil {
			t.Fatal(err)
		}
		if err := b.Finish(readyStep(t, b, "task-1.2/replan"), fuzz.Outcome{Status: model.StatusReplanned}); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(b.sc.Leaves[1].Files, "d.txt") {
			t.Fatalf("leaves %+v, want d.txt declared for task 1.2", b.sc.Leaves)
		}
		if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutDrop, Task: "1.2"}); err != nil || !ok {
			t.Fatalf("drop: %v %v", ok, err)
		}
		return fuzz.Run(b, adoptRunning(b, dr), enginePasses)
	}},
	// Task 1.1 writes a.txt, a plan edit gives a.txt to task 2.1, and after the
	// review of task 1.1 a second edit drops task 2.1, which never started.
	// The edits come within the episode, since its history decides the label.
	"handed-orphan": {run: func(t *testing.T) fuzz.Result {
		one := fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt"}}
		b := &editedBackend{engineBackend: newEngineBackend(t, leavesPlan(fuzz.TaskSpec{ID: "1.1", Files: []string{"b.txt", "a.txt"}})), edits: []planEdit{
			{after: "task-1.1/implement", to: leavesPlan(one, fuzz.TaskSpec{ID: "2.1", Files: []string{"b.txt", "a.txt"}})},
			{after: "task-1.1/review", to: leavesPlan(one)},
		}}
		r := fuzz.Run(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses)
		if len(b.edits) > 0 {
			t.Fatalf("edits not made: %+v", b.edits)
		}
		return r
	}},
	// Task 1.1 writes c.txt undeclared, its replan declares it, and it
	// commits. Task 2.1 then writes c.txt too: its replan cannot declare a
	// file task 1.1 declares.
	"undeclared-refused": {run: func(t *testing.T) fuzz.Result {
		b := newEngineBackend(t, benignTwoLeaf)
		driveTo(t, b, map[string]fuzz.Outcome{"task-1.1/implement": {Status: model.StatusDone, Writes: []string{"a.txt", "c.txt"}}})
		driveTo(t, b, map[string]fuzz.Outcome{"task-2.1/implement": {Status: model.StatusDone, Writes: []string{"a.txt", "b.txt", "c.txt"}}})
		return fuzz.Run(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses)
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
// fixture's other violation (terminal-phase) is not D1.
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
