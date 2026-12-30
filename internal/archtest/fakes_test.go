package archtest

import (
	"slices"
	"testing"
)

// fakes lists the packages that play a harness or a server for tests.
var fakes = []string{"internal/land/landtest", "internal/session/fake", "internal/session/sessiontest"}

// Nobody can reach a fake through the released binary.
func TestShippedCodeNeverReachesAFake(t *testing.T) {
	watchSources(t)
	imports := listImports(t, nil)
	for _, fake := range fakes {
		if _, ok := imports[fake]; !ok {
			t.Errorf("there is no package %s", fake)
		}
	}
	for pkg, list := range imports {
		for _, path := range list {
			if slices.Contains(fakes, path) && !slices.Contains(fakes, pkg) {
				t.Errorf("%s imports %s, which is for tests", pkg, path)
			}
		}
	}
}
