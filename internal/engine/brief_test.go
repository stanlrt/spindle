package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/state"
)

func TestBriefBaseDefault(t *testing.T) {
	rs := &state.RunState{BaseCommit: "base0"}
	base, fp := briefBase(graph.Action{}, rs)
	if base != "base0" || fp {
		t.Fatalf("briefBase = %q, %v; want base0, false", base, fp)
	}
}

func TestBriefBaseAfterGates(t *testing.T) {
	rs := &state.RunState{BaseCommit: "base0", Chart: &state.ChartState{GatesHead: "gates1"}}
	base, fp := briefBase(graph.Action{Base: "gates1"}, rs)
	if base != "gates1" || !fp {
		t.Fatalf("briefBase = %q, %v; want gates1, true", base, fp)
	}
}

// TestBriefBaseWaveTree: a final re-review after a done fix wave carries the
// wave's base tree; the package is one tree diff from it, not first-parent
// commits (R11).
func TestBriefBaseWaveTree(t *testing.T) {
	rs := &state.RunState{BaseCommit: "base0"}
	base, fp := briefBase(graph.Action{Base: "wavetree1"}, rs)
	if base != "wavetree1" || fp {
		t.Fatalf("briefBase = %q, %v; want wavetree1, false", base, fp)
	}
	rs.Chart = &state.ChartState{GatesHead: "gates1"}
	base, fp = briefBase(graph.Action{Base: "wavetree1"}, rs)
	if base != "wavetree1" || fp {
		t.Fatalf("briefBase with GatesHead = %q, %v; want wavetree1, false", base, fp)
	}
}

// phaseEv is a run-level KindPhase event mins minutes after t0.
func phaseEv(t0 time.Time, mins int, text string) state.LedgerEvent {
	return state.LedgerEvent{Time: t0.Add(time.Duration(mins) * time.Minute), Kind: state.KindPhase, Text: text}
}

func TestPhaseSummary(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	evs := []state.LedgerEvent{
		phaseEv(t0, 0, "enter main.planning"),
		phaseEv(t0, 5, "exit main.planning"),
		phaseEv(t0, 5, "enter main.executing"),
		{Time: t0.Add(6 * time.Minute), Kind: state.KindNote, Text: "enter main.gates"},
		{Time: t0.Add(7 * time.Minute), Kind: state.KindPhase, Task: "1.1", Text: "enter implementing"},
		phaseEv(t0, 30, "exit main.executing"),
		phaseEv(t0, 30, "enter main.final"),
		phaseEv(t0, 30, "enter main.final.reviewing"),
		phaseEv(t0, 40, "exit main.final"),
		phaseEv(t0, 40, "enter main.executing"),
		phaseEv(t0, 50, "exit main.executing"),
		phaseEv(t0, 50, "enter main.gates"),
		phaseEv(t0, 62, "exit main.gates"),
		phaseEv(t0, 62, "enter main.finishing"),
		phaseEv(t0, 70, "exit main.finishing"),
		phaseEv(t0, 70, "enter main.finished"),
	}
	got := phaseSummary(evs, t0.Add(70*time.Minute))
	want := []string{
		"planning: 5 min",
		"executing: 35 min",
		"final: 10 min",
		"gates: 12 min",
		"finishing: 8 min",
		"elapsed: 70 min",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("phaseSummary =\n%q\nwant\n%q", got, want)
	}
	if got := phaseSummary(nil, t0); got != nil {
		t.Fatalf("no events: phaseSummary = %q, want nil", got)
	}
	noPhase := []state.LedgerEvent{{Time: t0, Kind: state.KindNote, Text: "hi"}}
	if got := phaseSummary(noPhase, t0); got != nil {
		t.Fatalf("no phase events: phaseSummary = %q, want nil", got)
	}
}

func TestPhaseSummaryOpenPhase(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	evs := []state.LedgerEvent{
		phaseEv(t0, 0, "enter main.planning"),
		phaseEv(t0, 3, "exit main.planning"),
		phaseEv(t0, 3, "enter main.executing"),
	}
	got := phaseSummary(evs, t0.Add(20*time.Minute))
	want := []string{"planning: 3 min", "executing: 17 min", "elapsed: 20 min"}
	if !slices.Equal(got, want) {
		t.Fatalf("phaseSummary = %q, want %q", got, want)
	}
}
