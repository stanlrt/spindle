// Package archtest holds the import and package-boundary rules as tests.
// The rules apply to shipped code on every supported system. Imports of test
// files do not count, because they are in no binary.
package archtest

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/stanlrt/spindle/"

// systems lists the supported values of GOOS. go list reads only the files for
// one of them at a time.
var systems = []string{"linux", "darwin", "windows"}

// retiredV1Packages lists legacy V1 engine packages that have been removed and
// must never reappear or be imported by shipped code.
var retiredV1Packages = []string{
	"internal/admit",
	"internal/ask",
	"internal/batches",
	"internal/bench",
	"internal/config",
	"internal/engine",
	"internal/executor/small",
	"internal/fuzz",
	"internal/graph",
	"internal/metrics",
	"internal/model",
	"internal/plan",
	"internal/report",
	"internal/runbind",
	"internal/shellcheck",
	"internal/sizecheck",
	"internal/stamp",
	"internal/state",
	"internal/status",
	"templates",
}

func TestNoRetiredV1PackagesExist(t *testing.T) {
	watchSources(t)
	root := repoRoot(t)
	for _, rel := range retiredV1Packages {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("retired V1 package directory %s still exists", rel)
		}
	}
	imports := listImports(t)
	for pkg, deps := range imports {
		if slices.Contains(retiredV1Packages, pkg) {
			t.Errorf("retired V1 package %s is still built", pkg)
		}
		for _, dep := range deps {
			if slices.Contains(retiredV1Packages, dep) {
				t.Errorf("%s imports retired V1 package %s", pkg, dep)
			}
		}
	}
}

// listImports returns the direct imports of each package of this module on any
// supported system, by path without the module prefix.
func listImports(t *testing.T) map[string][]string {
	t.Helper()
	all := map[string][]string{}
	for _, system := range systems {
		for pkg, imports := range listImportsOn(t, system) {
			all[pkg] = append(all[pkg], imports...)
		}
	}
	return all
}

func listImportsOn(t *testing.T, system string) map[string][]string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "./...")
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "GOOS="+system)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	imports := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		var own []string
		for _, p := range strings.Fields(line) {
			if rel, ok := strings.CutPrefix(p, module); ok {
				own = append(own, rel)
			}
		}
		if strings.HasPrefix(line, module) {
			imports[own[0]] = own[1:]
		}
	}
	return imports
}

// watchSources reads the source folders. go test caches a result until a file
// or folder that the test itself opened changes, and it does not see what
// go list reads.
func watchSources(t *testing.T) {
	t.Helper()
	root := repoRoot(t)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir // go list skips these too, and .git changes all the time
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}
