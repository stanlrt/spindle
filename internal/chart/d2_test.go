package chart

import "testing"

func TestD2Nested(t *testing.T) {
	var s Spec[testCtx]
	s.AddState(State[testCtx]{ID: "run", Kind: Parallel})
	s.AddState(State[testCtx]{ID: "run.main", Parent: "run", Kind: Compound, Initial: "run.main.a"})
	s.AddState(State[testCtx]{ID: "run.main.a", Parent: "run.main", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.main.b", Parent: "run.main", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "run.plan", Parent: "run", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{
		Source: "run.main.a", Event: "go", Target: "run.main.b",
		Guard:   Guard[testCtx]{Name: "ready"},
		Actions: []Action[testCtx]{{Name: "x"}, {Name: "y"}},
	})
	s.AddTransition(Transition[testCtx]{Source: "run.main.b", Target: "run.main.a"})
	s.AddTransition(Transition[testCtx]{Source: "run.plan", Event: "tick", Target: "run.plan"})

	want := `vars: {d2-config: {layout-engine: tala; pad: 10}}

direction: right

"run": {
  "main": {
    style.stroke-dash: 2
    "a"
    "b"
  }
  "plan": {
    style.stroke-dash: 2
  }
}

"run"."main"."a" -> "run"."main"."b": "go\n[ready]\n/ x, y"
"run"."main"."b" -> "run"."main"."a"
"run"."plan" -> "run"."plan": "tick"
`
	got := D2(s)
	if got != want {
		t.Fatalf("D2 =\n%s\nwant\n%s", got, want)
	}
	if again := D2(s); again != got {
		t.Fatalf("D2 is not deterministic:\n%s\nvs\n%s", got, again)
	}
}

func TestD2Labels(t *testing.T) {
	var s Spec[testCtx]
	s.AddState(State[testCtx]{ID: "s", Kind: Atomic})
	s.AddState(State[testCtx]{ID: "t", Kind: Atomic})
	s.AddTransition(Transition[testCtx]{Source: "s", Target: "t"})
	s.AddTransition(Transition[testCtx]{Source: "s", Event: "ev", Target: "t"})
	s.AddTransition(Transition[testCtx]{Source: "s", Event: "ev", Target: "t", Guard: Guard[testCtx]{Name: "g"}})
	s.AddTransition(Transition[testCtx]{Source: "s", Event: "ev", Target: "t", Actions: []Action[testCtx]{{Name: "a1"}}})
	s.AddTransition(Transition[testCtx]{Source: "s", Target: "t", Guard: Guard[testCtx]{Name: "g"},
		Actions: []Action[testCtx]{{Name: "a1"}, {Name: "a2"}}})
	s.AddTransition(Transition[testCtx]{Source: "s", Event: "ev", Target: "t", Guard: Guard[testCtx]{Name: `say "hi"`}})

	want := `vars: {d2-config: {layout-engine: tala; pad: 10}}

direction: right

"s"
"t"

"s" -> "t"
"s" -> "t": "ev"
"s" -> "t": "ev\n[g]"
"s" -> "t": "ev\n/ a1"
"s" -> "t": "[g]\n/ a1, a2"
"s" -> "t": "ev\n[say \"hi\"]"
`
	if got := D2(s); got != want {
		t.Fatalf("D2 =\n%s\nwant\n%s", got, want)
	}
}
