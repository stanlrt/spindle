package chart

import (
	"slices"
	"strings"
	"testing"
)

// kc is the kernel test context: a log of what ran, flags for guards and
// raised events.
type kc struct {
	log    []string
	flags  map[string]bool
	raised []string
}

func (c *kc) TakeRaised() []string {
	r := c.raised
	c.raised = nil
	return r
}

func say(msg string) Action[*kc] {
	return Action[*kc]{Name: msg, Fn: func(c *kc) { c.log = append(c.log, msg) }}
}

func setFlag(name string) Action[*kc] {
	return Action[*kc]{Name: "set " + name, Fn: func(c *kc) {
		if c.flags == nil {
			c.flags = map[string]bool{}
		}
		c.flags[name] = true
	}}
}

func raise(events ...string) Action[*kc] {
	return Action[*kc]{Name: "raise", Fn: func(c *kc) { c.raised = append(c.raised, events...) }}
}

func flag(name string) Guard[*kc] {
	return Guard[*kc]{Name: name, Fn: func(c *kc) bool { return c.flags[name] }}
}

// kspec builds a spec whose states log "en <id>" and "ex <id>".
type kspec struct{ Spec[*kc] }

func (k *kspec) state(id, parent string, kind Kind, initial string) {
	k.AddState(State[*kc]{
		ID: id, Parent: parent, Kind: kind, Initial: initial,
		Entry: []Action[*kc]{say("en " + id)},
		Exit:  []Action[*kc]{say("ex " + id)},
	})
}

func (k *kspec) row(source, event, target string, actions ...Action[*kc]) {
	k.AddTransition(Transition[*kc]{Source: source, Event: event, Target: target, Actions: actions})
}

// machine validates, ignores every event on the root and builds the machine.
func (k *kspec) machine(t *testing.T) *Machine[*kc] {
	t.Helper()
	s := k.Spec
	for _, tr := range s.Transitions {
		if tr.Event != "" && !slices.Contains(s.Events, tr.Event) {
			s.Events = append(s.Events, tr.Event)
		}
	}
	s.Ignore(s.States[0].ID, s.Events...)
	m, err := New(s)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func step(t *testing.T, m *Machine[*kc], cfg []string, event string) ([]string, []string, *kc) {
	t.Helper()
	c := &kc{}
	next, trace, err := m.Step(cfg, event, c)
	if err != nil {
		t.Fatalf("Step(%v, %q): %v", cfg, event, err)
	}
	return next, trace, c
}

func wantCfg(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("config = %v, want %v", got, want)
	}
}

func wantLog(t *testing.T, c *kc, want ...string) {
	t.Helper()
	if !slices.Equal(c.log, want) {
		t.Fatalf("log = %v, want %v", c.log, want)
	}
}

// nested is R > (R.a > (x, y), R.b > z) with a few rows added by each test.
func nested() *kspec {
	k := &kspec{}
	k.state("R", "", Compound, "R.a")
	k.state("R.a", "R", Compound, "R.a.x")
	k.state("R.a.x", "R.a", Atomic, "")
	k.state("R.a.y", "R.a", Atomic, "")
	k.state("R.b", "R", Compound, "R.b.z")
	k.state("R.b.z", "R.b", Atomic, "")
	k.row("R.a.x", "next", "R.a.y")
	k.row("R.a.y", "prev", "R.a.x")
	k.row("R.a.x", "toB", "R.b.z")
	k.row("R.b.z", "back", "R.a.x")
	return k
}

func TestStepInnerFirst(t *testing.T) {
	k := nested()
	k.row("R.a.x", "go", "R.a.y", say("inner"))
	k.row("R.a", "go", "R.b", say("outer"))
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.x"}, "go")
	wantCfg(t, cfg, "R.a.y")
	wantLog(t, c, "ex R.a.x", "inner", "en R.a.y")

	// From a state with no inner row the parent row fires, and exits the
	// active child first.
	cfg, _, c = step(t, m, []string{"R.a.y"}, "go")
	wantCfg(t, cfg, "R.b.z")
	wantLog(t, c, "ex R.a.y", "ex R.a", "outer", "en R.b", "en R.b.z")
}

func TestStepExitEntryOrder(t *testing.T) {
	k := nested()
	k.row("R.a.x", "go", "R.b.z", say("act"))
	m := k.machine(t)
	wantCfg(t, m.Initial(&kc{}), "R.a.x")
	cfg, trace, c := step(t, m, []string{"R.a.x"}, "go")
	wantCfg(t, cfg, "R.b.z")
	wantLog(t, c, "ex R.a.x", "ex R.a", "act", "en R.b", "en R.b.z")
	want := []string{"R.a.x -go-> R.b.z", "exit R.a.x", "do ex R.a.x", "exit R.a", "do ex R.a", "do act", "enter R.b", "do en R.b", "enter R.b.z", "do en R.b.z"}
	if !slices.Equal(trace, want) {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
}

func TestStepSelfTransitionReenters(t *testing.T) {
	k := nested()
	k.row("R.a", "again", "R.a", say("act"))
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.y"}, "again")
	// R.a and its child leave and re-enter; R stays; the initial child returns.
	wantCfg(t, cfg, "R.a.x")
	wantLog(t, c, "ex R.a.y", "ex R.a", "act", "en R.a", "en R.a.x")
}

func TestStepDescendantTarget(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.a")
	k.state("R.a", "R", Compound, "R.a.x")
	k.state("R.a.x", "R.a", Atomic, "")
	k.state("R.a.y", "R.a", Compound, "R.a.y.z")
	k.state("R.a.y.z", "R.a.y", Atomic, "")
	k.row("R.a", "dive", "R.a.y.z", say("act"))
	k.row("R.a", "back", "R.a.x")
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.x"}, "dive")
	wantCfg(t, cfg, "R.a.y.z")
	// The source R.a is neither exited nor entered.
	wantLog(t, c, "ex R.a.x", "act", "en R.a.y", "en R.a.y.z")
}

func TestStepAncestorTarget(t *testing.T) {
	k := nested()
	k.row("R.a.y", "up", "R.a", say("act"))
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.y"}, "up")
	wantCfg(t, cfg, "R.a.x")
	wantLog(t, c, "ex R.a.y", "ex R.a", "act", "en R.a", "en R.a.x")
}

func TestStepParentTransitionExitsActiveChild(t *testing.T) {
	k := nested()
	k.row("R.a", "out", "R.b")
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.y"}, "out")
	wantCfg(t, cfg, "R.b.z")
	wantLog(t, c, "ex R.a.y", "ex R.a", "en R.b", "en R.b.z")
}

func TestStepInternalKeepsConfig(t *testing.T) {
	k := nested()
	k.AddTransition(Transition[*kc]{Source: "R.a", Event: "tick", Target: "R.a", Internal: true, Actions: []Action[*kc]{say("act")}})
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.y"}, "tick")
	wantCfg(t, cfg, "R.a.y")
	wantLog(t, c, "act")
}

func TestStepNoRowKeepsConfig(t *testing.T) {
	k := nested()
	m := k.machine(t)
	cfg, trace, c := step(t, m, []string{"R.a.y"}, "next")
	wantCfg(t, cfg, "R.a.y")
	wantLog(t, c)
	if len(trace) != 0 {
		t.Fatalf("trace = %q, want empty", trace)
	}
}

// parallelSpec is run || (a > x,y) || (b > x,y); a is listed after b.
func parallelSpec() *kspec {
	k := &kspec{}
	k.state("run", "", Parallel, "")
	k.state("run.b", "run", Compound, "run.b.x")
	k.state("run.b.x", "run.b", Atomic, "")
	k.state("run.b.y", "run.b", Atomic, "")
	k.state("run.a", "run", Compound, "run.a.x")
	k.state("run.a.x", "run.a", Atomic, "")
	k.state("run.a.y", "run.a", Atomic, "")
	k.row("run.a.y", "reset", "run.a.x")
	k.row("run.b.y", "reset", "run.b.x")
	return k
}

func TestParallelRegionsBothFire(t *testing.T) {
	k := parallelSpec()
	k.row("run.b.x", "go", "run.b.y", say("b"))
	k.row("run.a.x", "go", "run.a.y", say("a"))
	m := k.machine(t)
	cfg, _, c := step(t, m, m.Initial(&kc{}), "go")
	wantCfg(t, cfg, "run.a.y", "run.b.y")
	// Fired in the document order of the source states: run.b.x is listed
	// before run.a.x.
	wantLog(t, c, "ex run.b.x", "b", "en run.b.y", "ex run.a.x", "a", "en run.a.y")
}

func TestParallelGuardsSeeStartConfig(t *testing.T) {
	k := parallelSpec()
	k.row("run.a.x", "go", "run.a.y", setFlag("a-fired"))
	k.AddTransition(Transition[*kc]{Source: "run.b.x", Event: "go", Target: "run.b.y", Guard: flag("a-fired")})
	m := k.machine(t)
	cfg, _, c := step(t, m, m.Initial(&kc{}), "go")
	// run.a's action sets the flag, but run.b's guard was evaluated before
	// any action ran, so run.b does not fire.
	wantCfg(t, cfg, "run.a.y", "run.b.x")
	if !c.flags["a-fired"] {
		t.Fatalf("flag not set: run.a did not fire")
	}
	// The next event sees the flag.
	c2 := &kc{flags: map[string]bool{"a-fired": true}}
	cfg2, _, err := m.Step(cfg, "go", c2)
	if err != nil {
		t.Fatal(err)
	}
	wantCfg(t, cfg2, "run.a.y", "run.b.y")
}

func TestParallelConflictInnerWins(t *testing.T) {
	k := parallelSpec()
	k.row("run", "go", "run", say("outer"))
	k.row("run.b.x", "go", "run.b.y", say("inner"))
	k.row("run.a.x", "next", "run.a.y")
	m := k.machine(t)
	cfg, _, c := step(t, m, m.Initial(&kc{}), "go")
	// run.a.x has no row for go, so its walk reaches the row on run. Both
	// exit sets overlap; run.b.x is a descendant of run, so the inner row
	// wins although the row on run is listed first.
	wantCfg(t, cfg, "run.a.x", "run.b.y")
	wantLog(t, c, "ex run.b.x", "inner", "en run.b.y")
}

// crossSpec is R > p(parallel) > two regions, listed first then second.
// first.x and second.x both take "go"; first.x's row targets the other region
// (the whole parallel state leaves), second.x's stays in its region.
func crossSpec(first, second string) *kspec {
	k := &kspec{}
	k.state("R", "", Compound, "R.p")
	k.state("R.p", "R", Parallel, "")
	for _, r := range []string{first, second} {
		k.state("R.p."+r, "R.p", Compound, "R.p."+r+".x")
		k.state("R.p."+r+".x", "R.p."+r, Atomic, "")
		k.state("R.p."+r+".y", "R.p."+r, Atomic, "")
		k.row("R.p."+r+".y", "reset", "R.p."+r+".x")
		k.row("R.p."+r+".x", "next", "R.p."+r+".y")
	}
	k.row("R.p."+first+".x", "go", "R.p."+second+".y", say("first"))
	k.row("R.p."+second+".x", "go", "R.p."+second+".y", say("second"))
	return k
}

func TestParallelConflictUnrelatedEarlierWins(t *testing.T) {
	for _, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
		k := crossSpec(order[0], order[1])
		m := k.machine(t)
		_, _, c := step(t, m, m.Initial(&kc{}), "go")
		// Neither source is a descendant of the other and the exit sets
		// overlap (the first row leaves the whole parallel state): the
		// row from the earlier-listed source fires alone.
		if !slices.Contains(c.log, "first") || slices.Contains(c.log, "second") {
			t.Fatalf("order %v: log = %v, want only first", order, c.log)
		}
	}
}

func TestInitialRunsEntryActions(t *testing.T) {
	m := nested().machine(t)
	c := &kc{}
	wantCfg(t, m.Initial(c), "R.a.x")
	wantLog(t, c, "en R", "en R.a", "en R.a.x")
}

func TestActivitiesBadConfigErrors(t *testing.T) {
	m := nested().machine(t)
	c := &kc{}
	if err := m.Activities([]string{"R.nope"}, c); err == nil {
		t.Fatalf("Activities with an unknown state returned nil, want an error")
	}
	if err := m.Activities([]string{"R.a"}, c); err == nil {
		t.Fatalf("Activities with a non-atomic state returned nil, want an error")
	}
}

func TestCompletionBeforeRaised(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.a")
	for _, s := range []string{"a", "b", "c", "d"} {
		k.state("R."+s, "R", Atomic, "")
		if s != "a" {
			k.row("R."+s, "go", "R.a")
		}
	}
	k.row("R.a", "go", "R.b", raise("e1"))
	k.row("R.b", "", "R.c")
	k.row("R.b", "e1", "R.d")
	m := k.machine(t)
	cfg, _, _ := step(t, m, []string{"R.a"}, "go")
	// After the microstep both the completion row and the raised e1 are
	// enabled; the completion row runs first, so e1 finds R.c with no row.
	wantCfg(t, cfg, "R.c")
}

func TestParallelTargetInOtherRegion(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.p")
	k.state("R.p", "R", Parallel, "")
	k.state("R.p.a", "R.p", Compound, "R.p.a.x")
	k.state("R.p.a.x", "R.p.a", Atomic, "")
	k.state("R.p.a.y", "R.p.a", Atomic, "")
	k.state("R.p.b", "R.p", Compound, "R.p.b.x")
	k.state("R.p.b.x", "R.p.b", Atomic, "")
	k.state("R.p.b.y", "R.p.b", Atomic, "")
	k.row("R.p.a.y", "jump", "R.p.b.y")
	k.row("R.p.a.x", "next", "R.p.a.y")
	k.row("R.p.b.y", "reset", "R.p.b.x")
	k.row("R.p.b.x", "next", "R.p.b.y")
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.p.a.y", "R.p.b.x"}, "jump")
	// The nearest compound ancestor is R: the parallel state leaves whole
	// and re-enters, a at its initial, b down to the target.
	wantCfg(t, cfg, "R.p.a.x", "R.p.b.y")
	wantLog(t, c,
		"ex R.p.b.x", "ex R.p.a.y", "ex R.p.b", "ex R.p.a", "ex R.p",
		"en R.p", "en R.p.a", "en R.p.a.x", "en R.p.b", "en R.p.b.y")
}

func TestCompletionSettles(t *testing.T) {
	k := nested()
	k.row("R.a.x", "go", "R.b.z", setFlag("done"))
	k.AddTransition(Transition[*kc]{Source: "R.b.z", Event: "", Target: "R.a.y", Guard: flag("done"), Actions: []Action[*kc]{say("settled")}})
	k.row("R.a.y", "again", "R.a.x")
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a.x"}, "go")
	wantCfg(t, cfg, "R.a.y")
	wantLog(t, c, "ex R.a.x", "ex R.a", "en R.b", "en R.b.z", "ex R.b.z", "ex R.b", "settled", "en R.a", "en R.a.y")

	// Event "" runs only the completion rows.
	c2 := &kc{flags: map[string]bool{"done": true}}
	cfg, _, err := m.Step([]string{"R.b.z"}, "", c2)
	if err != nil {
		t.Fatal(err)
	}
	wantCfg(t, cfg, "R.a.y")
	cfg, _, err = m.Step([]string{"R.b.z"}, "", &kc{})
	if err != nil {
		t.Fatal(err)
	}
	wantCfg(t, cfg, "R.b.z")
}

func TestCompletionBound(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.a")
	k.state("R.a", "R", Atomic, "")
	k.state("R.b", "R", Atomic, "")
	k.row("R.a", "", "R.b")
	k.row("R.b", "", "R.a")
	m := k.machine(t)
	next, trace, err := m.Step([]string{"R.a"}, "", &kc{})
	if err == nil {
		t.Fatalf("Step = %v, want microstep bound error", next)
	}
	if !strings.Contains(err.Error(), "more than 64 microsteps") || !strings.Contains(err.Error(), "R.a -(completion)-> R.b") {
		t.Fatalf("error = %q, want the bound and the trace", err)
	}
	headers := 0
	for _, l := range trace {
		if strings.Contains(l, "-> ") {
			headers++
		}
	}
	if headers != 64 {
		t.Fatalf("trace holds %d microsteps, want 64", headers)
	}
}

func TestRaiseInOrder(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.a")
	for _, s := range []string{"a", "b", "c", "d"} {
		k.state("R."+s, "R", Atomic, "")
	}
	k.row("R.a", "go", "R.b", raise("e1", "e2"))
	k.row("R.b", "e1", "R.c", say("one"))
	k.row("R.c", "e2", "R.d", say("two"))
	k.row("R.d", "go", "R.a")
	k.row("R.b", "go", "R.a")
	k.row("R.c", "go", "R.a")
	m := k.machine(t)
	cfg, _, c := step(t, m, []string{"R.a"}, "go")
	// e1 first (b to c), then e2 (c to d); the reverse order would stop at c.
	wantCfg(t, cfg, "R.d")
	wantLog(t, c, "ex R.a", "en R.b", "ex R.b", "one", "en R.c", "ex R.c", "two", "en R.d")
	if len(c.raised) != 0 {
		t.Fatalf("raised = %v, want drained", c.raised)
	}
}

func TestInDescendant(t *testing.T) {
	cfg := []string{"a.b.c", "x.y"}
	for state, want := range map[string]bool{
		"a": true, "a.b": true, "a.b.c": true, "x": true,
		"a.bc": false, "a.b.cd": false, "a.b.c.d": false, "y": false, "": false,
	} {
		if got := In(cfg, state); got != want {
			t.Errorf("In(%v, %q) = %v, want %v", cfg, state, got, want)
		}
	}
}

func TestConfigSorted(t *testing.T) {
	k := parallelSpec()
	k.row("run.a.x", "go", "run.a.y")
	k.row("run.b.x", "go", "run.b.y")
	m := k.machine(t)
	// run.b is listed before run.a; the configuration is sorted anyway.
	wantCfg(t, m.Initial(&kc{}), "run.a.x", "run.b.x")
	cfg, _, _ := step(t, m, []string{"run.b.x", "run.a.x"}, "go")
	wantCfg(t, cfg, "run.a.y", "run.b.y")
}

func TestActivitiesOrder(t *testing.T) {
	var s Spec[*kc]
	act := func(id string) Action[*kc] { return say("act " + id) }
	s.AddState(State[*kc]{ID: "run", Kind: Parallel, Activity: act("run")})
	s.AddState(State[*kc]{ID: "run.b", Parent: "run", Kind: Compound, Initial: "run.b.x", Activity: act("run.b")})
	s.AddState(State[*kc]{ID: "run.b.x", Parent: "run.b", Kind: Atomic, Activity: act("run.b.x")})
	s.AddState(State[*kc]{ID: "run.a", Parent: "run", Kind: Compound, Initial: "run.a.x", Activity: act("run.a")})
	s.AddState(State[*kc]{ID: "run.a.x", Parent: "run.a", Kind: Atomic, Activity: act("run.a.x")})
	s.AddState(State[*kc]{ID: "run.a.y", Parent: "run.a", Kind: Atomic, Activity: act("run.a.y")})
	s.AddTransition(Transition[*kc]{Source: "run.a.x", Event: "go", Target: "run.a.y"})
	s.AddTransition(Transition[*kc]{Source: "run.a.y", Event: "go", Target: "run.a.x"})
	s.AddTransition(Transition[*kc]{Source: "run.b.x", Event: "go", Target: "run.b.x"})
	s.Events = []string{"go"}
	m, err := New(s)
	if err != nil {
		t.Fatal(err)
	}
	c := &kc{}
	if err := m.Activities([]string{"run.a.x", "run.b.x"}, c); err != nil {
		t.Fatal(err)
	}
	// Root first, then document order; the inactive run.a.y does not run.
	wantLog(t, c, "act run", "act run.b", "act run.b.x", "act run.a", "act run.a.x")
}

func TestNewRejectsInvalidSpec(t *testing.T) {
	var s Spec[*kc]
	s.AddState(State[*kc]{ID: "R", Kind: Compound})
	if m, err := New(s); err == nil || m != nil {
		t.Fatalf("New = %v, %v, want an error for a compound with no initial", m, err)
	}
}

// An entry action of the initial configuration that raises an event panics:
// no step would process it.
func TestInitialPanicsOnRaisedEvent(t *testing.T) {
	var k kspec
	k.state("R", "", Compound, "a")
	k.AddState(State[*kc]{ID: "a", Parent: "R", Kind: Atomic, Entry: []Action[*kc]{raise("e1")}})
	k.row("a", "go", "a")
	m := k.machine(t)
	defer func() {
		if recover() == nil {
			t.Fatal("Initial with a raising entry action did not panic")
		}
	}()
	m.Initial(&kc{})
}

// A child listed before its parent is a spec error: the activities and the
// In() walks follow the listing.
func TestValidateParentFirstListing(t *testing.T) {
	var s Spec[*kc]
	s.AddState(State[*kc]{ID: "a", Parent: "R", Kind: Atomic})
	s.AddState(State[*kc]{ID: "R", Kind: Compound, Initial: "a"})
	found := false
	for _, err := range Validate(s) {
		if strings.Contains(err.Error(), "listed before its parent") {
			found = true
		}
	}
	if !found {
		t.Errorf("Validate = %v, want a listed-before-parent error", Validate(s))
	}
}
