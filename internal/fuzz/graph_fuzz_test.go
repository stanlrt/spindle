package fuzz

import "testing"

const knownPath = "../engine/testdata/known-failing.txt"

func runGraphScript(t *testing.T, script []byte) Result {
	r, err := RunGraphScript(worldConfig(t), script)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func FuzzGraph(f *testing.F) {
	for s := uint64(1); s <= 4; s++ {
		f.Add(Script(s, ScriptLen))
	}
	k := MustLoadKnown(f, knownPath)
	f.Fuzz(func(t *testing.T, script []byte) { Judge(t, runGraphScript(t, script), k) })
}

// graphSeeds is fixed per PR; measured to keep the package within budget.
const graphSeeds = 800

func TestGraphProperty(t *testing.T) {
	n, limit, err := Budget(graphSeeds, graphSeeds/5, testing.Short())
	if err != nil {
		t.Fatal(err)
	}
	hits := Seeds(t, n, limit, MustLoadKnown(t, knownPath), runGraphScript)
	t.Logf("feature hits over %d seeds: %v", n, hits)
}
