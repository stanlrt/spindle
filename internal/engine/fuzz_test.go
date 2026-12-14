package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
)

// engineSeeds is fixed per PR: seeds 1..9 are the fewest that hit drop,
// narrow and undeclared on the chart (seeds 1..8 miss narrow).
const engineSeeds = 9

// TestEngineProperty judges engine episodes. Per PR it also cross-checks
// every Snapshot's Stale against the engine's own gate staleness; the
// nightly loop (sized by SPINDLE_FUZZ_SEEDS) skips that check to spend its
// budget on fresh seeds.
//
// TODO: replan is unreachable with ConfigText; make the consultant
// reachable (lower max_fix_rounds/ladder caps) in a follow-up, then require
// replan of the nightly loop.
func TestEngineProperty(t *testing.T) {
	n, limit, err := fuzz.Budget(engineSeeds, 1, testing.Short())
	if err != nil {
		t.Fatal(err)
	}
	k := fuzz.MustLoadKnown(t, filepath.Join(testdataDir, "known-failing.txt"))
	checkStale := os.Getenv("SPINDLE_FUZZ_SEEDS") == ""
	hits := fuzz.Seeds(t, n, limit, k, func(t *testing.T, script []byte) fuzz.Result {
		return runEngineScript(t, script, checkStale)
	})
	t.Logf("feature hits over %d seeds: %v", n, hits)
	if testing.Short() {
		return
	}
	for _, f := range []string{fuzz.FeatDrop, fuzz.FeatNarrow, fuzz.FeatUndeclared} {
		if hits[f] == 0 {
			t.Errorf("no seed hit feature %s: raise the seed count", f)
		}
	}
}
