package engine

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
)

// engineOnlyInvariants are the violations the engine backend's own probes
// emit (fuzz_backend_test.go); the World cannot match them, so the comparison
// drops them. Each value says why the invariant is engine-only.
var engineOnlyInvariants = map[string]string{
	oracle.CheckAsk:      "Next calls the CheckAsk CLI; the World has no CLI",
	oracle.CheckWrites:   "Next checks that Check left state.json unchanged; the World has no state file",
	oracle.CheckBlocks:   "Next compares Check's ready set against Next; the World has no Check",
	oracle.HumanQuestion: "Snapshot checks the human question file on disk; the World writes none",
	oracle.RoundTrip:     "each level round-trips a different encoding, so the details differ",
}

// engineOnlyTerminal is the terminal-phase detail the backend's Snapshot(done)
// adds from git commits; oracle.CheckDone emits terminal-phase too, and those
// findings stay compared.
const engineOnlyTerminal = "plan leaf has no task commit at finish"

// sharedViolations renders the violations both levels can emit, in order.
func sharedViolations(vs []oracle.Violation) []string {
	var out []string
	for _, v := range vs {
		if _, ok := engineOnlyInvariants[v.Invariant]; ok {
			continue
		}
		if v.Invariant == oracle.TerminalPhase && v.Detail == engineOnlyTerminal {
			continue
		}
		out = append(out, v.String())
	}
	return out
}

// worldTracksPaths are the paths the seeds must reach between them, so the
// comparison cannot turn vacuous when Script or GenScenario change.
var worldTracksPaths = map[string]*regexp.Regexp{
	"task fix round":  regexp.MustCompile(`^task-[^/]+/fix-\d+$`),
	"final fix wave":  regexp.MustCompile(`^final/fix-\d+$`),
	"chase":           regexp.MustCompile(`^chase/`),
	"task consultant": regexp.MustCompile(`^task-[^/]+/consultant$`),
}

// firstDiff returns the first pass where a and b differ, or -1.
func firstDiff(a, b []string) int {
	for i := range max(len(a), len(b)) {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			return i
		}
	}
	return -1
}

// at returns s[i], or "<none>" past the end.
func at(s []string, i int) string {
	if i >= 0 && i < len(s) {
		return s[i]
	}
	return "<none>"
}

// The graph-level world must take the steps the engine takes, failures and
// chases included, before the world is fuzzed on its own. Each seed runs
// twice: cap2 keeps the default writer cap, so the third leaf is held and the
// held steps are compared; cap3 lifts the cap so all three leaves run at once.
// cap3 is not about admission: it keeps the unheld paths compared. The path
// and done guards take the union of both sets.
func TestWorldTracksEngine(t *testing.T) {
	reached := map[string]bool{}
	done := false
	for _, maxW := range []int{2, 3} {
		for seed := uint64(1); seed <= 5; seed++ {
			t.Run(fmt.Sprintf("cap%d/%d", maxW, seed), func(t *testing.T) {
				if maxW != 2 {
					// Before newEngineBackend and config.Load, so the engine
					// and the World read the same cap.
					userMaxWriters(t, maxW)
				}
				worldTracksSeed(t, seed, reached, &done)
			})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(worldTracksPaths)) {
		if !reached[name] {
			t.Errorf("no seed reaches a %s", name)
		}
	}
	if !done {
		t.Error("no seed ends done")
	}
}

// worldTracksSeed runs one seed on the engine and the World and compares
// them; it records the paths the engine reaches and whether it ends done.
func worldTracksSeed(t *testing.T, seed uint64, reached map[string]bool, done *bool) {
	t.Helper()
	script := fuzz.Script(seed, fuzz.ScriptLen)
	src := fuzz.NewSource(script)
	b := newEngineBackend(t, fuzz.GenScenario(src, engineLeaves))
	cfg, _, err := config.Load(b.e.root)
	if err != nil {
		t.Fatal(err)
	}
	l2 := fuzz.Run(b, fuzz.NewDriver(src, fuzz.GraphAlphabet), enginePasses)
	wsrc := fuzz.NewSource(script)
	w, err := fuzz.NewWorld(fuzz.GraphMachine{}, cfg, fuzz.GenScenario(wsrc, engineLeaves), b.start)
	if err != nil {
		t.Fatal(err)
	}
	l1 := fuzz.Run(w, fuzz.NewDriver(wsrc, fuzz.GraphAlphabet), enginePasses)

	for _, line := range l2.Trace {
		for _, id := range strings.Fields(line) {
			for name, re := range worldTracksPaths {
				if re.MatchString(id) {
					reached[name] = true
				}
			}
		}
	}
	*done = *done || l2.End == fuzz.EndDone

	switch i := firstDiff(l2.Trace, l1.Trace); {
	case i >= 0:
		t.Errorf("engine %s, world %s; first differing pass %d: engine %q, world %q\nengine:\n%s\nworld:\n%s",
			l2.End, l1.End, i, at(l2.Trace, i), at(l1.Trace, i),
			strings.Join(l2.Trace, "\n"), strings.Join(l1.Trace, "\n"))
	case l1.End != l2.End:
		t.Errorf("same trace, but the engine ends %s and the world %s\ntrace:\n%s", l2.End, l1.End, strings.Join(l2.Trace, "\n"))
	}
	if ev, wv := sharedViolations(l2.Violations), sharedViolations(l1.Violations); !slices.Equal(ev, wv) {
		t.Errorf("violations differ:\nengine:\n%s\nworld:\n%s", strings.Join(ev, "\n"), strings.Join(wv, "\n"))
	}
	if !slices.Equal(l2.Features, l1.Features) {
		t.Errorf("features differ: engine %v, world %v", l2.Features, l1.Features)
	}
	t.Logf("end %s, %d passes, features %v, shared violations %v", l2.End, len(l2.Trace), l2.Features, sharedViolations(l2.Violations))
}
