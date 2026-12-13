package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/fuzz"
)

func FuzzEngine(f *testing.F) {
	for s := uint64(1); s <= 3; s++ {
		f.Add(fuzz.Script(s, 512))
	}
	k := fuzz.MustLoadKnown(f, filepath.Join(testdataDir, "known-failing.txt"))
	f.Fuzz(func(t *testing.T, script []byte) { fuzz.Judge(t, runEngineScript(t, script), k) })
}

// engineSeeds is fixed per PR: seeds 1..3 are the fewest that hit drop,
// narrow and undeclared.
const engineSeeds = 3

// nightlyFeatures are required only of a run sized by SPINDLE_FUZZ_SEEDS
// (the nightly loop).
// TODO: replan unreachable with ConfigText; make the consultant reachable (lower max_fix_rounds/ladder caps) in a follow-up.
var nightlyFeatures []string

func TestEngineProperty(t *testing.T) {
	n, limit := fuzz.Budget(engineSeeds, 1, testing.Short())
	k := fuzz.MustLoadKnown(t, filepath.Join(testdataDir, "known-failing.txt"))
	hits := fuzz.Seeds(t, n, limit, k, runEngineScript)
	t.Logf("feature hits over %d seeds from %d: %v", n, fuzz.SeedStart(), hits)
	if testing.Short() {
		return
	}
	required := []string{"drop", "narrow", "undeclared"}
	if os.Getenv("SPINDLE_FUZZ_SEEDS") != "" {
		required = append(required, nightlyFeatures...)
	}
	for _, f := range required {
		if hits[f] == 0 {
			t.Errorf("no seed hit feature %s: raise the seed count", f)
		}
	}
}
