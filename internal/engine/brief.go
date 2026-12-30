package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/state"
)

// briefBase returns the review base of a review package and whether the
// package covers only the first-parent commits since it (F44, D19): a final
// re-review after the gates passed carries Action.Base = Chart.GatesHead and
// gets the first-parent commits; a final re-review after a done fix wave
// carries the tree the review was shown before and gets one tree diff from it
// (R11); every
// other review covers the whole branch since BaseCommit.
func briefBase(a graph.Action, rs *state.RunState) (base string, firstParent bool) {
	if a.Base != "" {
		gates := rs != nil && rs.Chart != nil && rs.Chart.GatesHead != ""
		return a.Base, gates && a.Base == rs.Chart.GatesHead
	}
	if rs == nil {
		return "", false
	}
	return rs.BaseCommit, false
}

// phaseSummary turns the KindPhase "enter <state>" and "exit <state>" events
// of the main region's phases into one line per phase, "<phase>: <n> min",
// in the order the run first entered them, then "elapsed: <n> min" from the
// first entry to end (G62). A phase entered more than once sums its spans;
// a phase still open counts until end. main.finished, the final state, is
// not a phase. No phase events give no lines.
func phaseSummary(evs []state.LedgerEvent, end time.Time) []string {
	var order []string
	spent := map[string]time.Duration{}
	open := map[string]time.Time{}
	var first time.Time
	for _, ev := range evs {
		if ev.Kind != state.KindPhase || ev.Task != "" {
			continue
		}
		verb, st, ok := graph.ParsePhaseText(ev.Text)
		phase, isMain := strings.CutPrefix(st, graph.MainPhasePrefix)
		if !ok || !isMain || phase == "" || strings.Contains(phase, ".") || phase == "finished" {
			continue
		}
		switch verb {
		case graph.PhaseEnter:
			if _, known := spent[phase]; !known {
				spent[phase] = 0
				order = append(order, phase)
			}
			if first.IsZero() {
				first = ev.Time
			}
			if _, isOpen := open[phase]; !isOpen {
				open[phase] = ev.Time
			}
		case graph.PhaseExit:
			if since, isOpen := open[phase]; isOpen {
				spent[phase] += ev.Time.Sub(since)
				delete(open, phase)
			}
		}
	}
	if len(order) == 0 {
		return nil
	}
	for phase, since := range open {
		spent[phase] += end.Sub(since)
	}
	lines := make([]string, 0, len(order)+1)
	for _, phase := range order {
		lines = append(lines, fmt.Sprintf("%s: %s", phase, minutes(spent[phase])))
	}
	return append(lines, "elapsed: "+minutes(end.Sub(first)))
}

// minutes formats d as whole minutes, rounded down; a negative d is 0.
func minutes(d time.Duration) string {
	return fmt.Sprintf("%d min", max(int(d.Minutes()), 0))
}
