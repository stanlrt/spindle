package fuzz

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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

type stub struct {
	ds       []graph.Decision
	i        int
	advanced time.Duration
	items    map[model.TaskID]*state.ItemState
	// late lists the steps whose old agent reported; accepts is what
	// LateReport says the engine took.
	late    []model.Step
	accepts []string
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
func (s *stub) LateReport(old model.Step) ([]string, error) {
	s.late = append(s.late, old)
	return s.accepts, nil
}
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

// A script that holds one step back in every pass ends no episode: the
// passes the harness spends count neither as a stall nor for the budget, and
// the step comes back after maxHeld of them.
func TestRunHeldStepIsNoStall(t *testing.T) {
	hold := slices.Repeat([]byte{'G'}, 1000)
	b := &rig{stub: stub{ds: []graph.Decision{{Waiting: []string{"x: running"}}}}}
	d := NewDriver(NewSource(hold), Benign)
	d.Adopt(model.Step{ID: "x", Kind: model.StepKindFinish})
	r := Run(b, d, 5)
	if !slices.Equal(b.finished, []string{"x"}) || r.Passes != maxHeld+5 {
		t.Fatalf("finished %v after %d passes, violations %v; want x finished and %d passes", b.finished, r.Passes, r.Violations, maxHeld+5)
	}
}

// interruptible is a stub whose run holds the given plan-review records.
type interruptible struct {
	stub
	recs []map[string]*state.StepRecord
}

func (s *interruptible) Snapshot(done bool) (Snapshot, error) {
	snap, err := s.stub.Snapshot(done)
	snap.Run.Steps = s.recs[min(s.i-1, len(s.recs)-1)]
	return snap, err
}

// A plan review the engine archived while it ran may be ready again while the
// harness holds the old one (S17.4). A review that is still live, one that
// ended before it was archived, and any other step may not.
func TestRunInterruptedPlanReview(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	rec := func(st state.StepState, min int) *state.StepRecord {
		return &state.StepRecord{State: st, Started: t0.Add(time.Duration(min) * time.Minute)}
	}
	for _, c := range []struct {
		name, id string
		second   map[string]state.StepState
		want     string
	}{
		{"archived while it ran", "plan-review", map[string]state.StepState{"plan-review@r1": state.StepStale}, ""},
		{"still live", "plan-review", nil, oracle.DoubleDispatch},
		{"archived after it ended", "plan-review", map[string]state.StepState{"plan-review@r1": state.StepDone}, oracle.DoubleDispatch},
		{"another step", "task-1.1/implement", map[string]state.StepState{"task-1.1/implement@r1": state.StepStale}, oracle.DoubleDispatch},
	} {
		s := model.Step{ID: c.id, Kind: model.StepKindAgent}
		again := map[string]*state.StepRecord{c.id: rec(state.StepRunning, 5)}
		for k, st := range c.second {
			again[k] = rec(st, 1)
		}
		b := &interruptible{stub: stub{ds: []graph.Decision{ready(s), ready(s), {Done: true}}},
			recs: []map[string]*state.StepRecord{{c.id: rec(state.StepRunning, 1)}, again}}
		// The script holds the step back, so the harness still holds it.
		r := Run(b, NewDriver(NewSource(slices.Repeat([]byte{'G'}, 100)), Benign), 10)
		if got := first(r); got != c.want {
			t.Errorf("%s: violations %v, want %q", c.name, r.Violations, c.want)
		}
	}
}

// The agent of an interrupted plan review is not the agent of the new one: it
// reports once on its own report path, the harness holds the new step, and
// a report the engine takes from it is a violation.
func TestRunInterruptedReviewReportsLate(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	step := func(report string) model.Step {
		return model.Step{ID: "plan-review", Kind: model.StepKindAgent, Report: report}
	}
	rec := func(st state.StepState, min int) *state.StepRecord {
		return &state.StepRecord{State: st, Started: t0.Add(time.Duration(min) * time.Minute)}
	}
	for _, accepts := range [][]string{nil, {"the old report"}} {
		b := &interruptible{stub: stub{ds: []graph.Decision{ready(step("old")), ready(step("new")), {Waiting: []string{"x"}}}, accepts: accepts},
			recs: []map[string]*state.StepRecord{{"plan-review": rec(state.StepRunning, 1)},
				{"plan-review": rec(state.StepRunning, 5), "plan-review@r1": rec(state.StepStale, 1)}}}
		d := NewDriver(NewSource(slices.Repeat([]byte{'G'}, 100)), Benign)
		r := Run(b, d, 1)
		if len(b.late) != 1 || b.late[0].Report != "old" {
			t.Fatalf("late reports %v, want one of the old agent", b.late)
		}
		if accepted := first(r) == oracle.OwnReport; accepted != (accepts != nil) {
			t.Errorf("accepts %v: violations %v", accepts, r.Violations)
		}
	}
}

// noteOrphans labels a pending path only when a plan edit left it with no leaf
// to commit it, and never when the engine should have placed it. It decides at
// that edit: what a leaf commits later excuses nothing.
func TestNoteOrphans(t *testing.T) {
	type files = map[model.TaskID][]string
	type items = map[model.TaskID]*state.ItemState
	snap := func(f files, it items) Snapshot {
		p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{}}
		for _, id := range []model.TaskID{"1.1", "2.1", "3.1"} {
			if fs, ok := f[id]; ok {
				p.Tasks[id] = &plan.Task{ID: id, Files: fs}
				p.Order = append(p.Order, id)
			}
		}
		return Snapshot{Plan: p, Run: &state.RunState{Items: it, PendingBases: map[string]string{"a.txt": "t"}}}
	}
	held := func(s Snapshot) Snapshot { s.EditHeld = true; return s }
	retired := func(s Snapshot) Snapshot { s.Run.PendingBases = nil; return s }
	both := files{"1.1": {"b.txt"}, "2.1": {"a.txt", "b.txt"}}
	owned := snap(both, nil)
	first := snap(files{"1.1": {"b.txt", "a.txt"}}, nil)
	narrowed := files{"1.1": {"b.txt"}, "2.1": {"b.txt"}}
	one := files{"1.1": {"b.txt"}}
	committed := func(id model.TaskID) items { return items{id: {Committed: true}} }
	for _, c := range []struct {
		name string
		// drop notes a.txt as a dropped leaf's file, writer wrote it last,
		// running holds a writer step briefed with it, started had its
		// implement step ready.
		drop                     bool
		writer, running, started model.TaskID
		snaps                    []Snapshot
		want, undeclared, handed bool
	}{
		{name: "an uncommitted leaf declares it", drop: true, snaps: []Snapshot{owned}},
		{name: "its leaf was narrowed", drop: true, snaps: []Snapshot{owned, snap(narrowed, nil)}, want: true},
		{name: "its leaf was dropped", drop: true, snaps: []Snapshot{owned, snap(one, nil)}, want: true},
		{name: "narrowed twice, the writer committed before", writer: "1.1",
			snaps: []Snapshot{first, owned, snap(both, committed("1.1")), snap(narrowed, committed("1.1"))}, want: true},
		{name: "narrowed twice, the writer committed in the same pass", writer: "1.1",
			snaps: []Snapshot{first, owned, snap(narrowed, committed("1.1"))}, handed: true},
		{name: "narrowed twice, the writer is still open", writer: "1.1", snaps: []Snapshot{first, owned, snap(narrowed, nil)}, handed: true},
		{name: "the open writer commits later without it", writer: "1.1",
			snaps: []Snapshot{first, owned, snap(narrowed, nil), snap(narrowed, committed("1.1"))}, handed: true},
		{name: "handed on, and its new leaf had started", writer: "1.1", started: "2.1",
			snaps: []Snapshot{first, owned, snap(narrowed, nil)}},
		{name: "the open writer still owned it", writer: "1.1", snaps: []Snapshot{first, snap(one, nil)}},
		{name: "the open writer loses it and commits later", writer: "1.1",
			snaps: []Snapshot{first, snap(one, nil), snap(one, committed("1.1"))}},
		{name: "the open writer loses it and is dropped later", writer: "1.1",
			snaps: []Snapshot{first, snap(one, nil), snap(files{"2.1": {"b.txt"}}, nil)}, want: true},
		{name: "the writer committed while the edit was held", writer: "1.1",
			snaps: []Snapshot{first, owned, held(snap(narrowed, nil)), held(snap(narrowed, committed("1.1"))), snap(narrowed, committed("1.1"))}, want: true},
		{name: "its leaf was dropped while the writer runs", drop: true, running: "1.1",
			snaps: []Snapshot{first, owned, snap(one, nil), snap(one, committed("1.1"))}, handed: true},
		{name: "an open leaf wrote it last and never declared it", drop: true, writer: "1.1",
			snaps: []Snapshot{owned, snap(one, nil), snap(one, committed("1.1"))}, undeclared: true},
		{name: "a dropped leaf wrote it last", drop: true, writer: "2.1", snaps: []Snapshot{owned, snap(one, nil)}, want: true},
		{name: "a dropped leaf had started on it", drop: true, writer: "1.1", started: "2.1", snaps: []Snapshot{first, owned, snap(one, nil)}, want: true},
		{name: "its leaf committed without it", drop: true, snaps: []Snapshot{owned, snap(both, committed("2.1"))}},
		{name: "its leaf committed without it and was narrowed", drop: true,
			snaps: []Snapshot{owned, snap(both, committed("2.1")), snap(narrowed, committed("2.1"))}},
		{name: "handed to a committed leaf", snaps: []Snapshot{snap(both, committed("2.1"))}},
		{name: "dropped while a committed leaf declares it", drop: true, snaps: []Snapshot{snap(both, committed("2.1"))}, want: true},
		{name: "a leaf keeps it", drop: true, snaps: []Snapshot{snap(one, items{"1.1": {Kept: []string{"a.txt"}}})}},
		{name: "an orphan that a leaf owns again", drop: true, snaps: []Snapshot{owned, snap(one, nil), owned}},
		{name: "an orphan that is pending no more", drop: true, snaps: []Snapshot{owned, snap(one, nil), retired(snap(one, nil))}},
	} {
		d := NewDriver(NewSource(nil), Benign)
		e := newEpisode(nil, d)
		if c.drop {
			d.NotePaths(FeatDrop, "a.txt")
		}
		if c.writer != "" {
			d.Wrote(c.writer, "a.txt")
		}
		if c.running != "" {
			id := "task-" + string(c.running) + "/implement"
			d.Adopt(model.Step{ID: id, Kind: model.StepKindAgent, Task: c.running})
			e.briefed[id] = []string{"a.txt"}
		}
		d.dispatched[c.started] = true
		for _, s := range c.snaps {
			e.noteOrphans(s)
		}
		if got := slices.Contains(d.FeaturePaths()[FeatDropOrphan], "a.txt"); got != c.want {
			t.Errorf("%s: orphan %v, want %v", c.name, got, c.want)
		}
		if got := slices.Contains(d.FeaturePaths()[FeatUndeclaredOrphan], "a.txt"); got != c.undeclared {
			t.Errorf("%s: undeclared orphan %v, want %v", c.name, got, c.undeclared)
		}
		if got := slices.Contains(d.FeaturePaths()[FeatHandedOrphan], "a.txt"); got != c.handed {
			t.Errorf("%s: handed orphan %v, want %v", c.name, got, c.handed)
		}
	}
}

func TestReadSeeds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "seeds.txt")
	for _, c := range []struct {
		src  string
		want [][]int
	}{
		{"# head\n3 1\n\n2 # tail\n", [][]int{{3, 1, 2}}},
		{"# head\n# more\n\n# one\n3\n1\n\n # two\n2\n", [][]int{{3, 1}, {2}}},
		{"# only a comment\n", nil},
		{"1 x\n", nil},
		{"1 0\n", nil},
		{"4 5\n4\n", nil},
	} {
		if err := os.WriteFile(p, []byte(c.src), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := ReadSeeds(p)
		if !slices.EqualFunc(got, c.want, slices.Equal) || (err == nil) != (c.want != nil) {
			t.Errorf("ReadSeeds(%q) = %v, %v; want %v", c.src, got, err, c.want)
		}
	}
	if _, err := ReadSeeds(p + ".missing"); err == nil {
		t.Error("a missing list must be an error")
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

// Every run says how many seeds passed only through the known-failing list, in
// a file too, since a passing go test prints no log.
func TestSeedsReportWhatTheyExcuse(t *testing.T) {
	k, err := oracle.ParseKnownFailing("k1 | stuck | drop | * | - | ref\nk2 | file-mutex | - | * | - | ref\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	t.Setenv("SPINDLE_FUZZ_OUT", dir)
	stuck := oracle.Violation{Invariant: oracle.Stuck, Step: "human/stuck", Detail: "x"}
	n := 0
	Seeds(t, 4, 0, k, func(*testing.T, []byte) Result {
		n++
		r := Result{Features: []string{"drop"}}
		if n > 1 {
			r.Violations = []oracle.Violation{stuck, {Invariant: oracle.Stuck, Step: "human/stuck", Detail: "y"}}
		}
		if n == 4 {
			r.Violations = append(r.Violations, oracle.Violation{Invariant: oracle.FileMutex})
		}
		return r
	})
	got, err := os.ReadFile(filepath.Join(dir, t.Name()+"-known.txt"))
	want := t.Name() + ": 4 seeds, 3 (75.0%) met a known failure: k1 3 (75.0%), k2 1 (25.0%)\n"
	if err != nil || string(got) != want {
		t.Errorf("report %q, %v; want %q", got, err, want)
	}
	if got, want := newTally().String(), "0 seeds, 0 (0.0%) met a known failure"; got != want {
		t.Errorf("empty tally %q, want %q", got, want)
	}
}

func TestTallyLimit(t *testing.T) {
	c := func(seeds, known int) *tally { return &tally{seeds: seeds, known: map[string]int{"W1-a": known}} }
	for _, tc := range []struct {
		name  string
		c     *tally
		limit string
		want  string
	}{
		{"at the limit", c(200, 70), "35", ""},
		{"over the limit", c(200, 71), "35", "W1-a excused 71 of 200 seeds"},
		{"too few seeds to judge", c(199, 199), "35", ""},
		{"no number", c(0, 0), "x", "not a percentage"},
		{"no percentage", c(0, 0), "101", "not a percentage"},
	} {
		err := tc.c.overLimit(tc.limit)
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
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
	d.Wrote("1.1", "a.txt")
	b := &accepting{stub{ds: []graph.Decision{{Waiting: []string{"x: running"}}, {Done: true}}, items: map[model.TaskID]*state.ItemState{}}}
	r := Run(b, d, 10)
	if !slices.Equal(r.Features, []string{FeatDrop}) || !slices.Equal(r.FeaturePaths[FeatDrop], []string{"a.txt"}) {
		t.Fatalf("features %v, paths %v", r.Features, r.FeaturePaths)
	}
}

// An endless run names the replans it repeats only when the plan consultant
// asked for each step that is ready.
func TestRunNamesConsultantReplanLoop(t *testing.T) {
	replan := func(id, reason string) model.Step {
		return model.Step{ID: id, Kind: model.StepKindAgent, Role: model.RoleController, Reason: reason,
			Statuses: []model.Status{model.StatusReplanned}}
	}
	a := replan("task-1.1/replan", "consultant")
	for _, c := range []struct {
		name string
		last graph.Decision
		want bool
	}{
		{"consultant", ready(a), true},
		{"consultant, then a pass that only waits", graph.Decision{Waiting: []string{"task-1.1/replan: running"}}, true},
		{"consultant beside the review it interrupts", ready(a, model.Step{ID: "plan-review", Kind: model.StepKindAgent}), true},
		{"another reason", ready(replan("task-1.1/replan", "undeclared files: x")), false},
		{"another step too", ready(a, model.Step{ID: "final/review", Kind: model.StepKindAgent}), false},
		{"another replan too", ready(a, replan("task-2.1/replan", "undeclared files: x")), false},
	} {
		r := Run(&rig{stub: stub{ds: []graph.Decision{ready(a), c.last}}}, NewDriver(NewSource(nil), Benign), 5)
		if first(r) != oracle.Termination {
			t.Fatalf("%s: violations %v, want termination", c.name, r.Violations)
		}
		if got := strings.HasSuffix(r.Violations[0].Detail, "; "+oracle.ReplanMarker+a.ID); got != c.want {
			t.Errorf("%s: detail %q", c.name, r.Violations[0].Detail)
		}
		if !slices.Equal(r.FeaturePaths[FeatConsultantReplan], []string{a.ID}) {
			t.Errorf("%s: noted %v, want %s", c.name, r.FeaturePaths, a.ID)
		}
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

// The engine closed a question: the harness no longer owes its answer.
func TestClosedQuestionLeavesInflight(t *testing.T) {
	const ask = "human/review-1.1"
	for key, want := range map[string]bool{ask + state.ArchiveMarker + "1": false, ask: true, "human/other": true} {
		d := NewDriver(NewSource(nil), Benign)
		d.Adopt(model.Step{ID: ask, Kind: model.StepKindHuman})
		e := newEpisode(&stub{}, d)
		e.dropClosedQuestions(&state.RunState{Steps: map[string]*state.StepRecord{key: {ID: ask}}})
		if e.holds(ask) != want || d.started[ask] != want {
			t.Errorf("with record %s: held %v, started %v, want %v", key, e.holds(ask), d.started[ask], want)
		}
	}
}

// The plan adopted between two passes gave c.txt to task 1.1; the live plan
// already dropped that task. The leaf owned the file all the same.
func TestNoteOwnedReadsTheAdoptedPlans(t *testing.T) {
	planOf := func(id model.TaskID, files ...string) *plan.Plan {
		return &plan.Plan{Tasks: map[model.TaskID]*plan.Task{id: {ID: id, Files: files}}, Order: []model.TaskID{id}}
	}
	e := newEpisode(&stub{}, NewDriver(NewSource(nil), Benign))
	e.noteOwned(Snapshot{Run: &state.RunState{}, Plan: planOf("2.1", "a.txt"), Adopted: []*plan.Plan{planOf("1.1", "b.txt"), planOf("1.1", "b.txt", "c.txt")}})
	if !e.owned["1.1"]["c.txt"] || !e.owned["2.1"]["a.txt"] || e.owned["2.1"]["c.txt"] {
		t.Errorf("owned %v, want c.txt for 1.1 and a.txt for 2.1", e.owned)
	}
}

// The plan that gave c.txt to task 1.1 was adopted between two passes, and the
// next pass adopted the drop of that task. The file may hold the dropped work
// when the task had started, so nothing but a person can commit it.
func TestDropOfAnOwnerNoPassSaw(t *testing.T) {
	planOf := func(files map[model.TaskID][]string) *plan.Plan {
		pl := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{}}
		for _, id := range []model.TaskID{"1.1", "2.1"} {
			if fs, ok := files[id]; ok {
				pl.Tasks[id] = &plan.Task{ID: id, Files: fs}
				pl.Order = append(pl.Order, id)
			}
		}
		return pl
	}
	last := planOf(map[model.TaskID][]string{"2.1": {"a.txt"}})
	adopted := []*plan.Plan{
		planOf(map[model.TaskID][]string{"1.1": {"b.txt"}, "2.1": {"a.txt", "c.txt"}}),
		planOf(map[model.TaskID][]string{"1.1": {"b.txt", "c.txt"}, "2.1": {"a.txt"}}),
		last,
	}
	for started, want := range map[bool][]string{true: {"c.txt"}, false: nil} {
		d := NewDriver(NewSource(nil), Benign)
		d.Wrote("2.1", "a.txt", "c.txt")
		d.dispatched["1.1"], d.dispatched["2.1"] = started, true
		e := newEpisode(&stub{}, d)
		e.noteOrphans(Snapshot{Run: &state.RunState{PendingBases: map[string]string{"c.txt": "t"},
			Items: map[model.TaskID]*state.ItemState{"2.1": {}}}, Plan: last, Adopted: adopted})
		if got := d.FeaturePaths()[FeatDropOrphan]; !slices.Equal(got, want) {
			t.Errorf("task 1.1 started %v: drop-orphan paths %v, want %v", started, got, want)
		}
	}
}
