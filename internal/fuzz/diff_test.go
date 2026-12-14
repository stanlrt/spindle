package fuzz

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// legacyMachine is the rule chain before the run chart: graph.DecideLegacy
// with the same Apply. The differential fuzz runs it against GraphMachine.
type legacyMachine struct{}

var _ Machine = legacyMachine{}

// Decide calls graph.DecideLegacy.
func (legacyMachine) Decide(in graph.Input) graph.Decision { return graph.DecideLegacy(in) }

// Apply calls graph.Apply.
func (legacyMachine) Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report, cfg *config.Config, files []string) []state.LedgerEvent {
	return graph.Apply(run, rec, rep, cfg, files)
}

// passLine is what one pass shows: the sorted ready ids, the sorted waiting
// lines and the violations the decision itself breaks.
type passLine struct {
	ready, waiting, viols []string
	done                  bool
	state                 string
	// escalate is the reason of a ready human/fix-waves step, "" when none.
	escalate string
	// stopped is set when the latest human/fix-waves answer was stop (S17.5).
	stopped bool
}

// traceBackend records a passLine for every pass the World runs.
type traceBackend struct {
	*World
	lines []passLine
}

// Next runs the World's pass and records its decision.
func (b *traceBackend) Next() (graph.Decision, error) {
	d, err := b.World.Next()
	if err != nil {
		return d, err
	}
	line := passLine{ready: sortedCopy(oracle.ReadyIDs(d)), waiting: sortedCopy(d.Waiting), done: d.Done, state: finalState(b.run)}
	for _, a := range d.Ready {
		if a.Step.ID == graph.HumanFixWavesStep {
			line.escalate = a.Step.Reason
		}
	}
	line.stopped = answeredStop(b.run)
	if snap, err := b.World.Snapshot(false); err == nil {
		for _, v := range oracle.CheckDecision(oracle.Observation{Decision: d, Run: snap.Run, Plan: snap.Plan, Cfg: snap.Cfg, Stale: snap.Stale}) {
			line.viols = append(line.viols, v.String())
		}
	}
	b.lines = append(b.lines, line)
	return d, nil
}

// finalState summarises the final-review state of run for a failure message.
func finalState(run *state.RunState) string {
	var parts []string
	for id, r := range run.Steps {
		if r != nil && (strings.HasPrefix(id, "final/") || strings.HasPrefix(id, "human/fix-waves") || strings.HasPrefix(id, "gate/")) {
			parts = append(parts, fmt.Sprintf("%s=%s/%s", id, r.State, r.Status))
		}
	}
	sort.Strings(parts)
	return fmt.Sprintf("fixwaves=%d waves=%d steps[%s]", run.FixWaves, len(run.Waves), strings.Join(parts, " "))
}

// answeredStop reports that the latest human/fix-waves answer was stop: an
// action of stop, or an accept with no action (S17.5, today's accept path).
func answeredStop(run *state.RunState) bool {
	r := run.Steps[graph.HumanFixWavesStep]
	if r == nil || r.State != state.StepDone || r.Status != model.StatusAnswered {
		return false
	}
	return r.Action == "stop" || (r.Action == "" && r.Accept)
}

// diffRun is one machine's episode over a script.
type diffRun struct {
	res   Result
	lines []passLine
}

// runDiffScript runs script at graph level on machine m. The scenario and the
// driver draw from one Source over script, as RunGraphScript does.
func runDiffScript(cfg *config.Config, m Machine, script []byte) (diffRun, error) {
	src := NewSource(script)
	sc := GenScenario(src, graphLeaves)
	w, err := NewWorld(m, cfg, sc, GraphStart)
	if err != nil {
		return diffRun{}, err
	}
	tb := &traceBackend{World: w}
	res := Run(tb, NewDriver(src, GraphAlphabet), graphPasses)
	return diffRun{res: res, lines: tb.lines}, nil
}

// divergence is the first pass where the two machines differ.
type divergence struct {
	pass      int    // 1-based
	kind      string // "ready", "waiting", "violations", "done", "end" or "length"
	legacy    passLine
	chart     passLine
	legacyEnd End
	chartEnd  End
}

// firstDivergence returns the first pass at which a and b differ, or nil.
func firstDivergence(a, b diffRun) *divergence {
	n := min(len(a.lines), len(b.lines))
	for i := range n {
		la, lb := a.lines[i], b.lines[i]
		kind := ""
		switch {
		case !slices.Equal(la.ready, lb.ready):
			kind = "ready"
		case !slices.Equal(la.waiting, lb.waiting):
			kind = "waiting"
		case !slices.Equal(la.viols, lb.viols):
			kind = "violations"
		case la.done != lb.done:
			kind = "done"
		}
		if kind != "" {
			return &divergence{pass: i + 1, kind: kind, legacy: la, chart: lb, legacyEnd: a.res.End, chartEnd: b.res.End}
		}
	}
	switch {
	case len(a.lines) != len(b.lines):
		d := &divergence{pass: n + 1, kind: "length", legacyEnd: a.res.End, chartEnd: b.res.End}
		if n < len(a.lines) {
			d.legacy = a.lines[n]
		}
		if n < len(b.lines) {
			d.chart = b.lines[n]
		}
		return d
	case a.res.End != b.res.End:
		return &divergence{pass: n, kind: "end", legacyEnd: a.res.End, chartEnd: b.res.End}
	}
	return nil
}

// symDiff lists the ids in exactly one of a and b, prefixed "-" for legacy
// only and "+" for chart only.
func symDiff(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, "-"+x)
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			out = append(out, "+"+x)
		}
	}
	sort.Strings(out)
	return out
}

// corpusScripts returns the committed seed corpus followed by the 200
// generated scripts.
func corpusScripts(t *testing.T) [][]byte {
	t.Helper()
	paths, err := filepath.Glob("testdata/fuzz/FuzzGraph/*")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	var out [][]byte
	for _, p := range paths {
		s, err := ReadCorpus(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	for seed := uint64(1); seed <= 200; seed++ {
		out = append(out, Script(seed, ScriptLen))
	}
	return out
}

// stallReason is the part of escalationReason that names a stalled wave (F40).
const stallReason = " stalled; still failing: "

// acceptedDivergence reports whether d is one of the divergences the S17 rows
// allow, with the row that causes it. Each rule matches the step ids of the
// mismatch and the state that causes it, not a feature.
//
//   - F40 (S17.5 convergence): the chart escalates a stalled wave to
//     human/fix-waves where legacy starts the next final/fix wave.
//   - S17.10 stop path: after a stop answer, the chart runs a gate where
//     legacy does not.
func acceptedDivergence(d *divergence) (string, bool) {
	legacyIDs, chartIDs := d.legacy.ready, d.chart.ready
	switch d.kind {
	case "ready":
		if slices.Equal(chartIDs, []string{graph.HumanFixWavesStep}) && strings.Contains(d.chart.escalate, stallReason) &&
			len(legacyIDs) == 1 && strings.HasPrefix(legacyIDs[0], graph.FinalFixStep("")) {
			return "F40 stalled wave escalates", true
		}
		if d.chart.stopped && len(legacyIDs) == 1 && len(chartIDs) == 1 && strings.HasPrefix(chartIDs[0], graph.GatePrefix) &&
			!strings.HasPrefix(legacyIDs[0], graph.GatePrefix) {
			return "S17.10 stop path", true
		}
	}
	return "", false
}

// TestDifferential runs the corpus and 200 generated scripts on the legacy
// rule chain and on the chart, and fails on the first pass that differs
// unless an accepted divergence explains it (S17.10). The S17.5 stop path is
// excluded here; TestStopPathDiverges asserts it.
func TestDifferential(t *testing.T) {
	cfg := worldConfig(t)
	start := time.Now()
	hist := map[string]int{}
	equal, accepted := 0, 0
	var failures []string
	scripts := corpusScripts(t)
	for i, script := range scripts {
		a, err := runDiffScript(cfg, legacyMachine{}, script)
		if err != nil {
			t.Fatal(err)
		}
		b, err := runDiffScript(cfg, GraphMachine{}, script)
		if err != nil {
			t.Fatal(err)
		}
		d := firstDivergence(a, b)
		if d == nil {
			equal++
			continue
		}
		key := fmt.Sprintf("%s %s", d.kind, strings.Join(symDiff(d.legacy.ready, d.chart.ready), " "))
		hist[key]++
		if rule, ok := acceptedDivergence(d); ok {
			accepted++
			hist["accepted "+rule]++
			continue
		}
		if len(failures) < 5 {
			failures = append(failures, fmt.Sprintf("script %d pass %d %s: legacy ready=%v waiting=%v viols=%v end=%s %s; chart ready=%v waiting=%v viols=%v end=%s %s",
				i, d.pass, d.kind, d.legacy.ready, d.legacy.waiting, d.legacy.viols, d.legacyEnd, d.legacy.state,
				d.chart.ready, d.chart.waiting, d.chart.viols, d.chartEnd, d.chart.state))
		}
	}
	keys := make([]string, 0, len(hist))
	for k := range hist {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("divergence %6d  %s", hist[k], k)
	}
	t.Logf("scripts %d equal %d accepted %d in %s", len(scripts), equal, accepted, time.Since(start).Round(time.Millisecond))
	for _, f := range failures {
		t.Error(f)
	}
}

// TestStopPathDiverges asserts the S17.10 stop divergence on the corpus: at
// the first mismatch after a stop answer, the chart runs a gate and legacy
// blocks it. The divergence must occur at least once, so the assertion is
// not vacuous.
func TestStopPathDiverges(t *testing.T) {
	cfg := worldConfig(t)
	seen := 0
	for i, script := range corpusScripts(t) {
		a, err := runDiffScript(cfg, legacyMachine{}, script)
		if err != nil {
			t.Fatal(err)
		}
		b, err := runDiffScript(cfg, GraphMachine{}, script)
		if err != nil {
			t.Fatal(err)
		}
		d := firstDivergence(a, b)
		if d == nil || !d.chart.stopped {
			continue
		}
		seen++
		if !slices.ContainsFunc(d.chart.ready, func(id string) bool { return strings.HasPrefix(id, graph.GatePrefix) }) {
			t.Errorf("script %d pass %d: stop answered, chart ready %v has no gate", i, d.pass, d.chart.ready)
		}
		if slices.ContainsFunc(d.legacy.ready, func(id string) bool { return strings.HasPrefix(id, graph.GatePrefix) }) {
			t.Errorf("script %d pass %d: stop answered, legacy ready %v runs a gate", i, d.pass, d.legacy.ready)
		}
	}
	if seen == 0 {
		t.Error("no script reaches the stop path; the divergence assertion is vacuous")
	}
	t.Logf("stop-path divergences: %d", seen)
}
