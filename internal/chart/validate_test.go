package chart

import (
	"slices"
	"strings"
	"testing"
)

// twoRegionSpec is a valid parallel run with two regions. run.a is a compound
// with two atomic children; run.b is an atomic region. Ignoring stop on run.a
// covers both of its children.
func twoRegionSpec() Spec[testCtx] {
	ready := Guard[testCtx]{Name: "ready", Fn: func(c testCtx) bool { return c.n > 0 }}
	count := Action[testCtx]{Name: "count", Fn: func(c testCtx) { c.n++ }}
	var s Spec[testCtx]
	s.AddState(State[testCtx]{ID: "run", Kind: Parallel})
	s.AddState(State[testCtx]{ID: "run.a", Parent: "run", Kind: Compound, Initial: "run.a.x"})
	s.AddState(State[testCtx]{ID: "run.a.x", Parent: "run.a", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.a.y", Parent: "run.a", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.b", Parent: "run", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.a.x", Event: "go", Target: "run.a.y", Guard: ready})
	s.AddTransition(Transition[testCtx]{Source: "run.a.x", Event: "go", Target: "run.a.x"})
	s.AddTransition(Transition[testCtx]{Source: "run.a.y", Event: "go", Target: "run.a.x"})
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "go", Target: "run.b", Internal: true, Actions: []Action[testCtx]{count}})
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "stop", Target: "run.b"})
	s.Ignore("run.a", "stop")
	s.Events = []string{"go", "stop"}
	return s
}

func editState(s Spec[testCtx], id string, edit func(*State[testCtx])) Spec[testCtx] {
	for i := range s.States {
		if s.States[i].ID == id {
			edit(&s.States[i])
		}
	}
	return s
}

func keepTransitions(s Spec[testCtx], keep func(Transition[testCtx]) bool) Spec[testCtx] {
	var out []Transition[testCtx]
	for _, tr := range s.Transitions {
		if keep(tr) {
			out = append(out, tr)
		}
	}
	s.Transitions = out
	return s
}

func mustHave(t *testing.T, errs []error, substr string) {
	t.Helper()
	for _, err := range errs {
		if strings.Contains(err.Error(), substr) {
			return
		}
	}
	t.Fatalf("errors %v, want one containing %q", errs, substr)
}

func mustNotHave(t *testing.T, errs []error, substr string) {
	t.Helper()
	for _, err := range errs {
		if strings.Contains(err.Error(), substr) {
			t.Fatalf("errors %v, want none containing %q", errs, substr)
		}
	}
}

func TestValidateTwoRegionSpecPasses(t *testing.T) {
	if errs := Validate(twoRegionSpec()); len(errs) != 0 {
		t.Fatalf("valid spec reported %v", errs)
	}
}

func TestValidateUnknownParent(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.c", Parent: "run.missing", Kind: Atomic})
	mustHave(t, Validate(s), "state run.c: unknown parent run.missing")
}

func TestValidateUnknownInitial(t *testing.T) {
	s := editState(twoRegionSpec(), "run.a", func(st *State[testCtx]) { st.Initial = "run.zz" })
	mustHave(t, Validate(s), "state run.a: unknown initial run.zz")
}

func TestValidateCompoundWithoutInitial(t *testing.T) {
	s := editState(twoRegionSpec(), "run.a", func(st *State[testCtx]) { st.Initial = "" })
	mustHave(t, Validate(s), "compound state run.a has no initial")
}

func TestValidateUnknownTarget(t *testing.T) {
	s := twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.nowhere"})
	mustHave(t, Validate(s), "unknown target")
}

func TestValidateUnreachable(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.a.z", Parent: "run.a", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.a.z", Event: "go", Target: "run.a.z"})
	mustHave(t, Validate(s), "state run.a.z: unreachable from root run")
}

func TestValidateNoOutgoing(t *testing.T) {
	s := keepTransitions(twoRegionSpec(), func(tr Transition[testCtx]) bool { return tr.Source != "run.b" })
	mustHave(t, Validate(s), "state run.b: no outgoing transition")
}

func TestValidateFinalNeedsNoOutgoing(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.a.done", Parent: "run.a", Kind: Final})
	s.AddTransition(Transition[testCtx]{Source: "run.a.y", Event: "", Target: "run.a.done", Guard: Guard[testCtx]{Name: "ready", Fn: func(c testCtx) bool { return c.n > 0 }}})
	s.Ignore("run.a.done", "go")
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("final state with no outgoing row reported %v", errs)
	}
}

func TestValidateDuplicateUnguarded(t *testing.T) {
	s := twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.a.x", Event: "go", Target: "run.a.y"})
	mustHave(t, Validate(s), "state run.a.x: 2 unguarded transitions on \"go\"")
}

func TestValidateUnnamedGuardAndAction(t *testing.T) {
	s := twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.b",
		Guard: Guard[testCtx]{Fn: func(testCtx) bool { return true }}})
	mustHave(t, Validate(s), "unnamed guard")

	s = twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.b",
		Actions: []Action[testCtx]{{Fn: func(testCtx) {}}}})
	mustHave(t, Validate(s), "unnamed action")
}

func TestValidateUnhandledEvent(t *testing.T) {
	s := twoRegionSpec()
	s.Ignored = nil
	errs := Validate(s)
	mustHave(t, errs, "state run.a.x: event stop has no row or ignored entry")
	mustHave(t, errs, "state run.a.y: event stop has no row or ignored entry")
}

// Ignored entries cover descendants through Parent links, never by name
// prefix: run.a does not cover its sibling run.ab.
func TestValidateIgnoreCoversDescendantsOnly(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.ab", Parent: "run", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.ab", Event: "go", Target: "run.ab"})
	errs := Validate(s)
	mustHave(t, errs, "state run.ab: event stop has no row or ignored entry")
	mustNotHave(t, errs, "state run.a.x: event stop")
	mustNotHave(t, errs, "state run.a.y: event stop")
}

func TestValidateDuplicateID(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.b", Parent: "run", Kind: Atomic})
	mustHave(t, Validate(s), "duplicate state id run.b")
}

func TestValidateRootMustBeOne(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "other", Kind: Atomic})
	mustHave(t, Validate(s), "spec needs exactly one root state, has 2")
}

// mustEqual asserts the exact set of error messages, order ignored. No want
// means the spec must be valid.
func mustEqual(t *testing.T, errs []error, want ...string) {
	t.Helper()
	got := make([]string, 0, len(errs))
	for _, err := range errs {
		got = append(got, err.Error())
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("errors:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.c", Parent: "run.missing", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.nowhere"})
	mustEqual(t, Validate(s),
		"state run.c: unknown parent run.missing",
		"state run.c: unreachable from root run",
		"state run.c: no outgoing transition in it or an ancestor",
		"state run.c: event go has no row or ignored entry",
		"state run.c: event stop has no row or ignored entry",
		`transition run.b on "tick": unknown target run.nowhere`)
}

// A row into one region of a parallel that is not yet active enters the
// parallel's other regions too. The parallel is not the root.
func TestValidateRowIntoNestedParallel(t *testing.T) {
	var s Spec[testCtx]
	s.AddState(State[testCtx]{ID: "run", Kind: Compound, Initial: "run.a"})
	s.AddState(State[testCtx]{ID: "run.a", Parent: "run", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.p", Parent: "run", Kind: Parallel})
	s.AddState(State[testCtx]{ID: "run.p.r1", Parent: "run.p", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.p.r2", Parent: "run.p", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.a", Event: "go", Target: "run.p.r1"})
	s.AddTransition(Transition[testCtx]{Source: "run.p.r1", Event: "go", Target: "run.p.r1"})
	s.AddTransition(Transition[testCtx]{Source: "run.p.r2", Event: "go", Target: "run.p.r2"})
	s.Events = []string{"go"}
	mustEqual(t, Validate(s))
}

func TestValidateEmptyParallel(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.p", Parent: "run", Kind: Parallel})
	mustEqual(t, Validate(s), "parallel state run.p has no children")
}

func TestValidateEmptyID(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{Parent: "run", Kind: Atomic})
	mustEqual(t, Validate(s), "state with empty id")
}

func TestValidateParentNotCompoundOrParallel(t *testing.T) {
	s := twoRegionSpec()
	s.AddState(State[testCtx]{ID: "run.b.x", Parent: "run.b", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.b.x", Event: "go", Target: "run.b.x"})
	mustEqual(t, Validate(s),
		"state run.b.x: parent run.b is atomic, not compound or parallel",
		"state run.b.x: unreachable from root run")
}

func TestValidateInitialNotChild(t *testing.T) {
	s := editState(twoRegionSpec(), "run.a", func(st *State[testCtx]) { st.Initial = "run.b" })
	mustEqual(t, Validate(s),
		"state run.a: initial run.b is not a child",
		"state run.a.x: unreachable from root run",
		"state run.a.y: unreachable from root run")
}

func TestValidateUnknownSource(t *testing.T) {
	s := twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.zz", Event: "go", Target: "run.b"})
	mustEqual(t, Validate(s), "transition from unknown state run.zz")
}

func TestValidateIgnoredUnknownState(t *testing.T) {
	s := twoRegionSpec()
	s.Ignore("run.nope", "go")
	mustEqual(t, Validate(s), "ignored entry for unknown state run.nope")
}

func TestValidateGuardAndActionWithoutFunction(t *testing.T) {
	s := twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.b",
		Guard: Guard[testCtx]{Name: "g"}})
	mustEqual(t, Validate(s), `transition run.b on "tick": guard g has no function`)

	s = twoRegionSpec()
	s.AddTransition(Transition[testCtx]{Source: "run.b", Event: "tick", Target: "run.b",
		Actions: []Action[testCtx]{{Name: "a"}}})
	mustEqual(t, Validate(s), `transition run.b on "tick": action a has no function`)
}
