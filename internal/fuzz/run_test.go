package fuzz

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

type stub struct {
	ds       []graph.Decision
	i        int
	advanced time.Duration
	items    map[model.TaskID]*state.ItemState
}

func (s *stub) Next() (graph.Decision, error) {
	s.i++
	return s.ds[min(s.i-1, len(s.ds)-1)], nil
}
func (s *stub) Ask(model.Step) error             { return nil }
func (s *stub) Finish(model.Step, Outcome) error { return nil }
func (s *stub) Advance(d time.Duration)          { s.advanced += d }
func (s *stub) Mutate(Mutation) (bool, error)    { return false, nil }
func (s *stub) Level() string                    { return oracle.LevelGraph }
func (s *stub) Snapshot(bool) (Snapshot, error) {
	p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{"1.1": {ID: "1.1", Files: []string{"a.txt"}},
		"2.1": {ID: "2.1", Files: []string{"a.txt"}}}, Order: []model.TaskID{"1.1", "2.1"}}
	items := s.items
	if items == nil {
		items = map[model.TaskID]*state.ItemState{"1.1": {Committed: true}, "2.1": {Committed: true}}
	}
	run := &state.RunState{Mode: "quick", Steps: map[string]*state.StepRecord{}, Items: items}
	return Snapshot{Run: run, Plan: p, Cfg: &config.Config{Deadlines: config.Deadlines{AgentMinutes: 30}}}, nil
}

func act(id string, k model.StepKind) graph.Action {
	return graph.Action{Step: model.Step{ID: id, Kind: k}}
}

func first(r Result) string { return append(r.Violations, oracle.Violation{})[0].Invariant }

func TestRunStopsAtDone(t *testing.T) {
	b := &stub{ds: []graph.Decision{{Ready: []graph.Action{act("finish", model.StepKindFinish)}}, {Done: true}}}
	if r := Run(b, NewDriver(NewSource(nil), Benign), 10); r.End != EndDone || len(r.Violations) != 0 {
		t.Fatalf("End %s, violations %v", r.End, r.Violations)
	}
}

func TestRunStuckIsAViolationUnlessFaulted(t *testing.T) {
	stuck := []graph.Decision{{Ready: []graph.Action{act("human/stuck", model.StepKindHuman)}}}
	if r := Run(&stub{ds: stuck}, NewDriver(NewSource(nil), Benign), 10); r.End != EndStuck || first(r) != "stuck" {
		t.Fatalf("End %s, violations %v", r.End, r.Violations)
	}
	d := NewDriver(NewSource(nil), Benign)
	d.Note(FeatGitFault)
	if r := Run(&stub{ds: stuck}, d, 10); len(r.Violations) != 0 {
		t.Fatalf("faulted stuck: %v", r.Violations)
	}
}

func TestRunDoubleDispatchAndFileMutex(t *testing.T) {
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1"}
	d := NewDriver(NewSource(nil), Benign)
	d.Adopt(impl)
	if r := Run(&stub{ds: []graph.Decision{{Ready: []graph.Action{{Step: impl}}}, {Done: true}}}, d, 10); first(r) != "double-dispatch" {
		t.Fatalf("violations %v", r.Violations)
	}
	both := graph.Decision{Ready: []graph.Action{act("task-1.1/implement", model.StepKindAgent), act("task-2.1/implement", model.StepKindAgent)}}
	b := &stub{ds: []graph.Decision{both, {Done: true}}, items: map[model.TaskID]*state.ItemState{}}
	if r := Run(b, NewDriver(NewSource(nil), Benign), 10); first(r) != "file-mutex" {
		t.Fatalf("violations %v", r.Violations)
	}
}

func TestRunBudget(t *testing.T) {
	b := &stub{ds: []graph.Decision{{Waiting: []string{"x: running"}}}}
	r := Run(b, NewDriver(NewSource(nil), Benign), 60)
	if r.End != EndBudget || first(r) != "termination" || r.Passes > 41 || b.advanced == 0 {
		t.Fatalf("End %s after %d passes, violations %v, advanced %v", r.End, r.Passes, r.Violations, b.advanced)
	}
}

func TestRunFilterAndSeeds(t *testing.T) {
	k, err := oracle.ParseKnownFailing("k1 | stuck | drop | * | - | ref\n")
	if err != nil {
		t.Fatal(err)
	}
	stuck := oracle.Violation{Invariant: oracle.Stuck, Step: "human/stuck", Detail: "x"}
	mutex := oracle.Violation{Invariant: oracle.FileMutex, Step: "task-1/implement", Detail: "y"}
	known, fresh := Filter(Result{Features: []string{"drop"}, Violations: []oracle.Violation{stuck, mutex}}, k)
	if len(known) != 1 || known[0] != stuck || len(fresh) != 1 || fresh[0] != mutex {
		t.Fatalf("known %v, fresh %v", known, fresh)
	}
	if _, fresh := Filter(Result{Violations: []oracle.Violation{stuck}}, k); len(fresh) != 1 {
		t.Fatalf("stuck without drop must be fresh: %v", fresh)
	}
	var scripts [][]byte
	hits := Seeds(t, 3, 0, k, func(_ *testing.T, script []byte) Result {
		scripts = append(scripts, script)
		r := Result{End: EndStuck, Features: []string{"drop"}, Violations: []oracle.Violation{stuck}}
		if len(scripts) == 2 {
			r.Features = append(r.Features, "amnesia")
		}
		return r
	})
	if len(scripts) != 3 || hits["drop"] != 3 || hits["amnesia"] != 1 || len(scripts[0]) != ScriptLen {
		t.Fatalf("scripts %d, hits %v", len(scripts), hits)
	}
	if string(scripts[0]) != string(Script(1, ScriptLen)) {
		t.Fatal("seed 1 must run Script(1, ScriptLen)")
	}
	t.Setenv("SPINDLE_FUZZ_SEED_START", "1000")
	var names []string
	Seeds(t, 2, 0, k, func(t *testing.T, script []byte) Result {
		names = append(names, t.Name())
		if len(names) == 1 && string(script) != string(Script(1000, ScriptLen)) {
			t.Error("SPINDLE_FUZZ_SEED_START=1000 must start at Script(1000, ScriptLen)")
		}
		return Result{}
	})
	if want := []string{t.Name() + "/seed=1000", t.Name() + "/seed=1001"}; !slices.Equal(names, want) {
		t.Errorf("subtests %v, want %v", names, want)
	}
}

func TestSeedStart(t *testing.T) {
	t.Setenv("SPINDLE_FUZZ_SEED_START", "")
	if s, err := SeedStart(); s != 1 || err != nil {
		t.Errorf("unset: %d, %v; want 1", s, err)
	}
	for _, v := range []string{"0", "-5", "12x"} {
		t.Setenv("SPINDLE_FUZZ_SEED_START", v)
		if _, err := SeedStart(); err == nil {
			t.Errorf("SPINDLE_FUZZ_SEED_START=%q: want an error", v)
		}
	}
}

// rig is a stub whose Finish can fail once per step and whose Mutate
// applies amnesia.
type rig struct {
	stub
	finishErr map[string]error
	finished  []string
	snapErr   error
}

func (r *rig) Finish(s model.Step, _ Outcome) error {
	if err, ok := r.finishErr[s.ID]; ok {
		delete(r.finishErr, s.ID)
		return err
	}
	r.finished = append(r.finished, s.ID)
	return nil
}

func (r *rig) Mutate(m Mutation) (bool, error) { return m.Kind == MutAmnesia, nil }

func (r *rig) Snapshot(done bool) (Snapshot, error) {
	if done && r.snapErr != nil {
		return Snapshot{}, r.snapErr
	}
	return r.stub.Snapshot(done)
}

func ready(steps ...model.Step) graph.Decision {
	d := graph.Decision{}
	for _, s := range steps {
		d.Ready = append(d.Ready, graph.Action{Step: s})
	}
	return d
}

func TestRunBranches(t *testing.T) {
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1"}
	chase := model.Step{ID: "chase/task-1.1/implement", Kind: model.StepKindControl, Statuses: []model.Status{model.StatusStopped}}
	ask := model.Step{ID: "human/question", Kind: model.StepKindHuman}
	stuck := model.Step{ID: "human/stuck", Kind: model.StepKindHuman}
	agent := model.Step{ID: "x", Kind: model.StepKindAgent}
	done := graph.Decision{Done: true}
	boom := errors.New("boom")
	cases := []struct {
		name      string
		alphabet  Alphabet
		script    []byte
		adopt     []model.Step
		ds        []graph.Decision
		finishErr map[string]error
		snapErr   error
		end       End
		invs      []string
	}{
		// Byte 80 holds the agent back; the chase finishes stopped and
		// releases it, so its re-emission is no double-dispatch.
		{name: "chase-stopped", script: []byte{80, 0}, adopt: []model.Step{impl},
			ds: []graph.Decision{ready(chase), ready(impl), done}, end: EndDone},
		{name: "dropped-finish", finishErr: map[string]error{"x": ErrDropped},
			ds: []graph.Decision{ready(agent), ready(agent), done}, end: EndDone},
		{name: "unsupported", finishErr: map[string]error{"x": ErrUnsupported},
			ds: []graph.Decision{ready(agent)}, end: EndUnsupported},
		{name: "finish-error", finishErr: map[string]error{"x": boom},
			ds: []graph.Decision{ready(agent)}, end: EndError, invs: []string{"pass-error"}},
		{name: "done-snapshot-dropped", snapErr: ErrDropped, ds: []graph.Decision{done},
			end: EndError, invs: []string{"pass-error"}},
		{name: "stuck-checks-the-rest", adopt: []model.Step{agent},
			ds: []graph.Decision{ready(stuck, agent)}, end: EndStuck, invs: []string{"stuck", "double-dispatch"}},
		{name: "ninth-human", ds: []graph.Decision{ready(ask)}, end: EndHuman},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := NewDriver(NewSource(c.script), c.alphabet)
			d.Adopt(c.adopt...)
			b := &rig{stub: stub{ds: c.ds}, finishErr: c.finishErr, snapErr: c.snapErr}
			r := Run(b, d, 30)
			var invs []string
			for _, v := range r.Violations {
				invs = append(invs, v.Invariant)
			}
			if r.End != c.end || !slices.Equal(invs, c.invs) {
				t.Fatalf("End %s, violations %v", r.End, r.Violations)
			}
		})
	}
}

func TestRunAmnesiaKeepsNonAgentSteps(t *testing.T) {
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1"}
	ask := model.Step{ID: "human/question", Kind: model.StepKindHuman}
	// Pass 1 holds both steps back (80, 80). Pass 2 draws amnesia (99),
	// then the human finishes (0) and accepts (0).
	d := NewDriver(NewSource([]byte{80, 80, 99, 0, 0}), Alphabet{Amnesia: true})
	b := &rig{stub: stub{ds: []graph.Decision{ready(ask, impl), {Waiting: []string{"human/question: waiting"}}, {Done: true}}}}
	r := Run(b, d, 30)
	if r.End != EndDone || len(r.Violations) != 0 || !slices.Contains(r.Features, "amnesia") {
		t.Fatalf("End %s, violations %v, features %v", r.End, r.Violations, r.Features)
	}
	if !slices.Equal(b.finished, []string{ask.ID}) || len(d.inflight) != 0 || !d.started[impl.ID] {
		t.Fatalf("finished %v, inflight %v, started %v", b.finished, d.inflight, d.started)
	}
}

func TestRunNotesResultUnderChase(t *testing.T) {
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1"}
	chase := model.Step{ID: "chase/task-1.1/implement", Kind: model.StepKindControl, Statuses: []model.Status{model.StatusStopped}}
	// Nothing is held back: the agent's result lands while its chase is out.
	d := NewDriver(NewSource(nil), Benign)
	d.Adopt(impl)
	r := Run(&rig{stub: stub{ds: []graph.Decision{ready(chase), {Done: true}}}}, d, 30)
	if !slices.Contains(r.Features, FeatResultUnderChase) || !slices.Equal(r.FeaturePaths[FeatResultUnderChase], []string{"a.txt"}) {
		t.Errorf("features %v, paths %v; want %s with a.txt", r.Features, r.FeaturePaths, FeatResultUnderChase)
	}
	// Byte 80 holds the agent back: the chase stops it first.
	d = NewDriver(NewSource([]byte{80, 0}), Benign)
	d.Adopt(impl)
	r = Run(&rig{stub: stub{ds: []graph.Decision{ready(chase), ready(impl), {Done: true}}}}, d, 30)
	if slices.Contains(r.Features, FeatResultUnderChase) {
		t.Errorf("features %v: the chase stopped a running agent", r.Features)
	}
}

// accepting applies every mutation.
type accepting struct{ stub }

func (a *accepting) Mutate(Mutation) (bool, error) { return true, nil }

// An applied mutation notes its paths under each of its features.
func TestRunNotesMutationPaths(t *testing.T) {
	// Pass 2 draws a drop (99) of leaf 1.1 (0), which wrote a.txt.
	d := NewDriver(NewSource([]byte{99, 0}), Alphabet{Drop: true})
	d.log("1.1", []string{"a.txt"})
	b := &accepting{stub{ds: []graph.Decision{{Waiting: []string{"x: running"}}, {Done: true}}, items: map[model.TaskID]*state.ItemState{}}}
	r := Run(b, d, 10)
	if !slices.Equal(r.Features, []string{FeatDrop}) || !slices.Equal(r.FeaturePaths[FeatDrop], []string{"a.txt"}) {
		t.Fatalf("features %v, paths %v", r.Features, r.FeaturePaths)
	}
}

func TestRunNotesTaskReplan(t *testing.T) {
	replan := model.Step{ID: "task-1.1/replan", Kind: model.StepKindAgent, Role: model.RoleController, Task: "1.1",
		Statuses: []model.Status{model.StatusReplanned}}
	r := Run(&rig{stub: stub{ds: []graph.Decision{ready(replan), {Done: true}}}}, NewDriver(NewSource(nil), Benign), 10)
	if !slices.Contains(r.Features, FeatTaskReplan) {
		t.Errorf("features %v, want %s", r.Features, FeatTaskReplan)
	}
}
