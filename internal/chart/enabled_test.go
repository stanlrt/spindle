package chart

import (
	"slices"
	"testing"
)

func wantEnabled(t *testing.T, m *Machine[*kc], cfg []string, event string, c *kc, want ...string) {
	t.Helper()
	rows, err := m.Enabled(cfg, event, c)
	if err != nil {
		t.Fatalf("Enabled(%v, %q): %v", cfg, event, err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("Enabled(%v, %q) = %q, want %q", cfg, event, got, want)
	}
}

func TestEnabled(t *testing.T) {
	k := nested()
	k.AddTransition(Transition[*kc]{ID: "guarded", Source: "R.a.x", Event: "go", Target: "R.a.y", Guard: flag("open"), Actions: []Action[*kc]{say("ran")}})
	k.AddTransition(Transition[*kc]{ID: "outer", Source: "R.a", Event: "go", Target: "R.b"})
	k.AddTransition(Transition[*kc]{ID: "completion", Source: "R.b.z", Target: "R.a.x", Guard: flag("open")})
	m := k.machine(t)
	open := func() *kc { return &kc{flags: map[string]bool{"open": true}} }

	c := open()
	wantEnabled(t, m, []string{"R.a.x"}, "go", c, "guarded")
	if len(c.log) > 0 {
		t.Errorf("Enabled ran actions: %v", c.log)
	}
	wantEnabled(t, m, []string{"R.a.x"}, "go", &kc{}, "outer")
	wantEnabled(t, m, []string{"R.b.z"}, "go", open())
	wantEnabled(t, m, []string{"R.b.z"}, "", open(), "completion")
	wantEnabled(t, m, []string{"R.b.z"}, "", &kc{})
	if _, err := m.Enabled([]string{"R.nope"}, "go", &kc{}); err == nil {
		t.Error("an unknown state is accepted")
	}
}

// Of two regions whose rows conflict, only the row that Step fires is enabled.
func TestEnabledResolvesConflicts(t *testing.T) {
	k := &kspec{}
	k.state("R", "", Compound, "R.p")
	k.state("R.p", "R", Parallel, "")
	k.state("R.p.a", "R.p", Atomic, "")
	k.state("R.p.b", "R.p", Atomic, "")
	k.state("R.out", "R", Atomic, "")
	k.state("R.end", "R", Atomic, "")
	k.AddTransition(Transition[*kc]{ID: "first", Source: "R.p.a", Event: "go", Target: "R.out"})
	k.AddTransition(Transition[*kc]{ID: "second", Source: "R.p.b", Event: "go", Target: "R.end"})
	k.AddTransition(Transition[*kc]{Source: "R.out", Event: "back", Target: "R.p"})
	k.AddTransition(Transition[*kc]{Source: "R.end", Event: "back", Target: "R.p"})
	m := k.machine(t)
	cfg := []string{"R.p.a", "R.p.b"}
	wantEnabled(t, m, cfg, "go", &kc{}, "first")
	next, _, _ := step(t, m, cfg, "go")
	wantCfg(t, next, "R.out")
}
