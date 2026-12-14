package chart

import (
	"slices"
	"testing"
)

type testCtx struct{ n int }

func TestSpecBuilder(t *testing.T) {
	var s Spec[testCtx]
	s.AddState(State[testCtx]{ID: "run", Kind: Parallel})
	s.AddState(State[testCtx]{ID: "run.a", Parent: "run", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "run.a", Event: "go", Target: "run.a"})
	s.Ignore("run", "tick", "tock")
	s.Ignore("run", "tick")

	if len(s.States) != 2 || s.States[1].ID != "run.a" {
		t.Fatalf("states = %+v, want run and run.a in order", s.States)
	}
	if len(s.Transitions) != 1 || s.Transitions[0].Event != "go" {
		t.Fatalf("transitions = %+v, want one go row", s.Transitions)
	}
	if got, want := s.Ignored["run"], []string{"tick", "tock"}; !slices.Equal(got, want) {
		t.Fatalf("Ignored[run] = %v, want %v (repeats dropped)", got, want)
	}
	if _, ok := s.Ignored["run.a"]; ok {
		t.Fatalf("Ignored has run.a, want no entry")
	}
	for k, want := range map[Kind]string{Atomic: "atomic", Compound: "compound", Parallel: "parallel", Final: "final"} {
		if got := k.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(k), got, want)
		}
	}
}
