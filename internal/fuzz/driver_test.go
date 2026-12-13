package fuzz

import (
	"slices"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func TestDriverBenignOutcomes(t *testing.T) {
	d := NewDriver(NewSource(nil), Benign)
	p, err := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}.Plan()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		s    model.Step
		want model.Status
	}{
		{model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1",
			Statuses: []model.Status{model.StatusDone, model.StatusBlockedContext}}, model.StatusDone},
		{model.Step{ID: "task-1.1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer, Task: "1.1",
			Statuses: []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}}, model.StatusPass},
		{model.Step{ID: "chase/x", Kind: model.StepKindControl, Statuses: []model.Status{model.StatusStopped, model.StatusAnswered}}, model.StatusStopped},
	}
	for _, c := range cases {
		if o := d.Outcome(c.s, p); o.Status != c.want || o.Lost || o.Late {
			t.Errorf("%s: %+v, want %s", c.s.ID, o, c.want)
		}
	}
	if o := d.Outcome(model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1",
		Statuses: []model.Status{model.StatusDone}}, p); len(o.Writes) != 1 || o.Writes[0] != "a.txt" {
		t.Errorf("benign writes = %v, want [a.txt]", o.Writes)
	}
	if o := d.Outcome(model.Step{ID: "task-1.1/code-check", Kind: model.StepKindCommand, Task: "1.1"}, p); o.Exit != 0 {
		t.Errorf("command exit %d, want 0", o.Exit)
	}
	run := &state.RunState{Items: map[model.TaskID]*state.ItemState{}}
	if m := d.Between(p, run, &config.Config{}); m.Kind != "" || len(d.Features()) != 0 {
		t.Errorf("benign Between = %+v, features %v", m, d.Features())
	}
}

func TestDriverUndeclaredIsAbsorbable(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt", "c.txt"}}}}
	p, _ := sc.Plan()
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1",
		Statuses: []model.Status{model.StatusDone}}
	for seed := uint64(1); seed <= 200; seed++ {
		o := NewDriver(NewSource(Script(seed, 64)), EngineAlphabet).Outcome(impl, p)
		for _, f := range o.Writes {
			if f == "b.txt" || f == "c.txt" {
				t.Fatalf("seed %d: undeclared write %s is held by leaf 2.1", seed, f)
			}
			if f != "a.txt" {
				if _, ok := sc.Declare("1.1", []string{f}); !ok {
					t.Fatalf("seed %d: Declare cannot absorb %s", seed, f)
				}
			}
		}
	}
}

func TestDriverFixWrites(t *testing.T) {
	p, err := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{
		{ID: "1.1", Files: []string{"a.txt", "b.txt"}}, {ID: "1.2", Files: []string{"c.txt"}}}}.Plan()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDriver(NewSource(nil), Benign)
	fix := model.Step{ID: "parent-1/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer, Task: "1",
		Statuses: []model.Status{model.StatusDone}}
	if o := d.Outcome(fix, p); !slices.Equal(o.Writes, []string{"a.txt"}) {
		t.Errorf("parent fix writes %v, want [a.txt]", o.Writes)
	}
	final := model.Step{ID: "final/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer,
		Statuses: []model.Status{model.StatusDone}}
	// Intn(3) over a.txt, b.txt, c.txt: byte 2 picks c.txt.
	if o := NewDriver(NewSource([]byte{2}), Benign).Outcome(final, p); !slices.Equal(o.Writes, []string{"c.txt"}) {
		t.Errorf("final fix writes %v, want [c.txt]", o.Writes)
	}
}

func TestDriverChaseStoppedWrite(t *testing.T) {
	p, _ := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}.Plan()
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1"}
	chase := model.Step{ID: "chase/task-1.1/implement", Kind: model.StepKindControl,
		Statuses: []model.Status{model.StatusStopped, model.StatusAnswered}}
	// Byte 0 picks stopped; byte 99 makes Chance(30) true.
	d := NewDriver(NewSource([]byte{0, 99}), GraphAlphabet)
	d.Adopt(impl)
	o := d.Outcome(chase, p)
	if o.Status != model.StatusStopped || !slices.Equal(o.Writes, []string{"a.txt"}) {
		t.Fatalf("chase outcome %+v, want stopped with [a.txt]", o)
	}
	if !slices.Equal(d.Features(), []string{"stopped-write"}) {
		t.Errorf("features %v", d.Features())
	}
	// Without Lost the chase never writes.
	if o := NewDriver(NewSource([]byte{0, 99}), Benign).Outcome(chase, p); len(o.Writes) != 0 {
		t.Errorf("benign chase writes %v", o.Writes)
	}
	// A target that already finished has exited: it leaves no edits. The
	// draw still happens, so later draws do not shift.
	d = NewDriver(NewSource([]byte{0, 99}), GraphAlphabet)
	if o := d.Outcome(chase, p); len(o.Writes) != 0 || len(d.Features()) != 0 || d.src.Used() != 2 {
		t.Errorf("chase of a finished target: writes %v, features %v, used %d", o.Writes, d.Features(), d.src.Used())
	}
	// A reviewer never writes.
	review := model.Step{ID: "task-1.1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer, Task: "1.1"}
	rchase := model.Step{ID: "chase/task-1.1/review", Kind: model.StepKindControl, Statuses: chase.Statuses}
	d = NewDriver(NewSource([]byte{0, 99}), GraphAlphabet)
	d.Adopt(review)
	if o := d.Outcome(rchase, p); len(o.Writes) != 0 || len(d.Features()) != 0 {
		t.Errorf("chase of a reviewer: writes %v, features %v", o.Writes, d.Features())
	}
	// A running fixer may leave edits.
	fix := model.Step{ID: "task-1.1/fix-2", Kind: model.StepKindAgent, Role: model.RoleFixer, Task: "1.1"}
	d = NewDriver(NewSource([]byte{0, 99}), GraphAlphabet)
	d.Adopt(fix)
	if o := d.Outcome(model.Step{ID: "chase/task-1.1/fix-2", Kind: model.StepKindControl, Statuses: chase.Statuses}, p); !slices.Equal(o.Writes, []string{"a.txt"}) {
		t.Errorf("chase of a running fixer: writes %v, want [a.txt]", o.Writes)
	}
}

// A file a narrow removed is not rewritten: only files the driver drew as
// undeclared are written again.
func TestDriverNarrowedFileNotRewritten(t *testing.T) {
	p, _ := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"b.txt"}}}}.Plan()
	fix := model.Step{ID: "task-1.1/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer, Task: "1.1",
		Statuses: []model.Status{model.StatusDone}}
	d := NewDriver(NewSource(nil), Benign)
	d.log("1.1", []string{"b.txt", "a.txt"})
	if o := d.Outcome(fix, p); !slices.Equal(o.Writes, []string{"b.txt"}) {
		t.Errorf("writes %v, want [b.txt]", o.Writes)
	}
	d.drawn["1.1"] = []string{"d.txt"}
	if o := d.Outcome(fix, p); !slices.Equal(o.Writes, []string{"b.txt", "d.txt"}) {
		t.Errorf("writes %v, want the drawn d.txt again", o.Writes)
	}
}

func TestDriverCommandNeedsLostForKills(t *testing.T) {
	cmd := model.Step{ID: "task-1.1/code-check", Kind: model.StepKindCommand, Task: "1.1"}
	for b := 0; b < 256; b++ {
		if o := NewDriver(NewSource([]byte{byte(b)}), Benign).Outcome(cmd, nil); o.Exit != 0 && o.Exit != 1 {
			t.Fatalf("byte %d: benign exit %d", b, o.Exit)
		}
	}
	seen := map[int]bool{}
	for b := 0; b < 256; b++ {
		seen[NewDriver(NewSource([]byte{byte(b)}), EngineAlphabet).Outcome(cmd, nil).Exit] = true
	}
	for _, want := range []int{0, 1, 137, ExitLost} {
		if !seen[want] {
			t.Errorf("exit %d never chosen", want)
		}
	}
}

func TestDriverBetween(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt", "c.txt"}}}}
	p, _ := sc.Plan()
	run := &state.RunState{Items: map[model.TaskID]*state.ItemState{"2.1": {Committed: true}}}
	cfg := &config.Config{Deadlines: config.Deadlines{AgentMinutes: 30}}

	// Amnesia skipped (byte 0), drop rolls 99, Intn(1) picks 1.1.
	d := NewDriver(NewSource([]byte{0, 99, 0}), EngineAlphabet)
	d.writes = map[model.TaskID][]string{"1.1": {"a.txt"}}
	if m := d.Between(p, run, cfg); m.Kind != MutDrop || m.Task != "1.1" || !slices.Equal(m.Features, []string{"drop", "drop-orphan"}) ||
		!slices.Equal(m.Paths, []string{"a.txt"}) {
		t.Errorf("drop = %+v", m)
	}
	if len(d.Features()) != 0 {
		t.Errorf("Between noted %v", d.Features())
	}
	// c.txt is declared only by 2.1, which is committed: nobody adopts it.
	d = NewDriver(NewSource([]byte{0, 99, 0}), EngineAlphabet)
	d.writes = map[model.TaskID][]string{"1.1": {"c.txt"}}
	if m := d.Between(p, run, cfg); !slices.Equal(m.Features, []string{"drop", "drop-orphan"}) {
		t.Errorf("drop of a write held only by a committed leaf = %+v", m)
	}
	// An uncommitted leaf that declares the write holds it.
	d = NewDriver(NewSource([]byte{0, 99, 0}), EngineAlphabet)
	d.writes = map[model.TaskID][]string{"1.1": {"c.txt"}}
	if m := d.Between(p, &state.RunState{Items: map[model.TaskID]*state.ItemState{}}, cfg); !slices.Equal(m.Features, []string{"drop"}) {
		t.Errorf("drop of a write held by an open leaf = %+v", m)
	}

	// Amnesia, drop skipped; narrow rolls 99 and picks 2.1.
	open := &state.RunState{Items: map[model.TaskID]*state.ItemState{}}
	// Narrow removes the leaf's last file, so that file is its path.
	if m := NewDriver(NewSource([]byte{0, 0, 99, 0}), EngineAlphabet).Between(p, open, cfg); m.Kind != MutNarrow || m.Task != "2.1" ||
		!slices.Equal(m.Paths, []string{"c.txt"}) {
		t.Errorf("narrow = %+v", m)
	}
	// A committed leaf is never narrowed.
	if m := NewDriver(NewSource([]byte{0, 0, 99, 0}), EngineAlphabet).Between(p, run, cfg); m.Kind == MutNarrow {
		t.Errorf("narrowed committed leaf: %+v", m)
	}
	// Git fault needs PendingBases. Narrow has no uncommitted wide leaf and draws nothing.
	if m := NewDriver(NewSource([]byte{0, 0, 99}), EngineAlphabet).Between(p, run, cfg); m.Kind == MutGitFault {
		t.Errorf("git fault without pending bases: %+v", m)
	}
	faulty := &state.RunState{Items: run.Items, PendingBases: map[string]string{"a.txt": "t"}}
	if m := NewDriver(NewSource([]byte{0, 0, 99}), EngineAlphabet).Between(p, faulty, cfg); m.Kind != MutGitFault ||
		!slices.Equal(m.Features, []string{"git-fault"}) {
		t.Errorf("git fault = %+v", m)
	}
	// Benign: only advance can fire.
	if m := NewDriver(NewSource([]byte{99}), Benign).Between(p, run, cfg); m.Kind != MutAdvance || m.By != 31*time.Minute || len(m.Features) != 0 {
		t.Errorf("advance = %+v", m)
	}
	if m := NewDriver(NewSource([]byte{99}), EngineAlphabet).Between(p, run, cfg); m.Kind != MutAmnesia ||
		!slices.Equal(m.Features, []string{"amnesia"}) {
		t.Errorf("amnesia = %+v", m)
	}
}

func TestDriverUndeclaredFires(t *testing.T) {
	p, _ := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}.Plan()
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1",
		Statuses: []model.Status{model.StatusDone}}
	fired := 0
	for seed := uint64(1); seed <= 200; seed++ {
		d := NewDriver(NewSource(Script(seed, 64)), EngineAlphabet)
		if o := d.Outcome(impl, p); len(o.Writes) > 1 {
			fired++
			if !slices.Equal(d.Features(), []string{FeatUndeclared}) || !slices.Equal(d.FeaturePaths()[FeatUndeclared], o.Writes[1:]) {
				t.Fatalf("seed %d: features %v, paths %v", seed, d.Features(), d.FeaturePaths())
			}
		}
	}
	if fired == 0 {
		t.Fatal("no seed made an undeclared write")
	}
	if o := NewDriver(NewSource([]byte{99, 99}), Benign).Outcome(impl, p); len(o.Writes) != 1 {
		t.Errorf("benign writes %v", o.Writes)
	}
}

// extras returns the files in writes that the leaf does not declare.
func extras(writes, declared []string) []string {
	var out []string
	for _, f := range writes {
		if !slices.Contains(declared, f) {
			out = append(out, f)
		}
	}
	return out
}

func TestDriverUndeclaredNeverShared(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt", "c.txt"}}}}
	p, _ := sc.Plan()
	impl := func(id model.TaskID) model.Step {
		return model.Step{ID: "task-" + string(id) + "/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
			Task: id, Statuses: []model.Status{model.StatusDone}}
	}
	// Per outcome: undeclared roll, free-file pick, Lost roll, Late roll.
	d := NewDriver(NewSource([]byte{99, 0, 0, 0, 99, 0, 0, 0}), EngineAlphabet)
	x1 := extras(d.Outcome(impl("1.1"), p).Writes, []string{"a.txt"})
	x2 := extras(d.Outcome(impl("2.1"), p).Writes, []string{"b.txt", "c.txt"})
	if !slices.Equal(x1, []string{"d.txt"}) || !slices.Equal(x2, []string{"e.txt"}) {
		t.Fatalf("extras %v and %v, want [d.txt] and [e.txt]", x1, x2)
	}
	both := 0
	for seed := uint64(1); seed <= 3000; seed++ {
		d := NewDriver(NewSource(Script(seed, 64)), EngineAlphabet)
		x1 := extras(d.Outcome(impl("1.1"), p).Writes, []string{"a.txt"})
		x2 := extras(d.Outcome(impl("2.1"), p).Writes, []string{"b.txt", "c.txt"})
		if len(x1) > 0 && len(x2) > 0 {
			both++
		}
		cur := sc
		for _, c := range []struct {
			id model.TaskID
			x  []string
		}{{"1.1", x1}, {"2.1", x2}} {
			if len(c.x) == 0 {
				continue
			}
			next, ok := cur.Declare(c.id, c.x)
			if !ok {
				t.Fatalf("seed %d: Declare(%s, %v) fails after %v", seed, c.id, c.x, x1)
			}
			cur = next
		}
	}
	if both == 0 {
		t.Fatal("no seed made both leaves write undeclared")
	}
}

func TestDriverUndeclaredRepeatStaysWithinLimit(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "2.1", Files: []string{"b.txt", "c.txt"}}}}
	p, _ := sc.Plan()
	impl := model.Step{ID: "task-2.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "2.1",
		Statuses: []model.Status{model.StatusDone}}
	// The first write draws a.txt; the second reuses it and draws nothing.
	d := NewDriver(NewSource([]byte{99, 0, 0, 0, 0, 0}), EngineAlphabet)
	d.Outcome(impl, p)
	if o := d.Outcome(impl, p); !slices.Equal(o.Writes, []string{"b.txt", "c.txt", "a.txt"}) {
		t.Fatalf("second writes %v, want [b.txt c.txt a.txt]", o.Writes)
	}
	for seed := uint64(1); seed <= 500; seed++ {
		d := NewDriver(NewSource(Script(seed, 64)), EngineAlphabet)
		var all []string
		for range 3 {
			for _, f := range extras(d.Outcome(impl, p).Writes, []string{"b.txt", "c.txt"}) {
				if !slices.Contains(all, f) {
					all = append(all, f)
				}
			}
		}
		if len(all) > 0 {
			if _, ok := sc.Declare("2.1", all); !ok {
				t.Fatalf("seed %d: Declare cannot absorb %v", seed, all)
			}
		}
	}
}

func TestDriverLostWriterLogsNothing(t *testing.T) {
	p, _ := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}.Plan()
	impl := model.Step{ID: "task-1.1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer, Task: "1.1",
		Statuses: []model.Status{model.StatusDone}}
	// Undeclared draws d.txt, then Lost rolls 99.
	d := NewDriver(NewSource([]byte{99, 0, 99}), EngineAlphabet)
	if o := d.Outcome(impl, p); !o.Lost || o.Late {
		t.Fatalf("outcome %+v, want lost and not late", o)
	}
	if len(d.writes) != 0 || len(d.Features()) != 0 {
		t.Errorf("lost writer logged %v, noted %v", d.writes, d.Features())
	}
}
