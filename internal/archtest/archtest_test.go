// Package archtest holds the import rules between packages as tests. The rules
// are about shipped code on every supported system. Imports of test files do
// not count, because they are in no binary.
package archtest

import (
	"encoding/json"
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

// oldEngine lists the packages that the core must not reach, even indirectly.
var oldEngine = []string{"internal/config", "internal/engine", "internal/graph", "internal/plan", "internal/state"}

// mayReach lists the packages that may reach the old engine. Every other
// package is core, so a new package is guarded without an entry here. The
// list only shrinks, except for internal/executor/small.
var mayReach = []string{
	"cmd/spindle",
	"internal/admit",
	"internal/batches",
	"internal/bench",
	"internal/config",
	"internal/doctor",
	"internal/engine",
	"internal/fuzz",
	"internal/fuzz/oracle",
	"internal/graph",
	"internal/harness",
	"internal/harness/claudecode",
	"internal/install",
	"internal/jobs",
	"internal/metrics",
	"internal/plan",
	"internal/review",
	"internal/runbind",
	"internal/shellcheck",
	"internal/sizecheck",
	"internal/state",
	"internal/status",
	"internal/statusline",
}

func TestCoreNeverReachesOldEngine(t *testing.T) {
	watchSources(t)
	imports := listImports(t, nil)
	for _, p := range violations(imports) {
		t.Errorf("%s; move the shared code into a package that both sides may import", p)
	}
	for _, pkg := range mayReach {
		if pathToOldEngine(imports, pkg) == nil {
			t.Errorf("%s no longer reaches the old engine; remove it from mayReach", pkg)
		}
	}
}

// TestPlantedImportIsCaught adds files to the build through go's -overlay
// flag, so no planted file ever lies in the source tree.
func TestPlantedImportIsCaught(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, file, imports, want string
	}{
		{"direct import", "internal/atomicfile", "planted.go", "internal/config",
			"internal/atomicfile -> internal/config"},
		{"indirect import", "internal/atomicfile", "planted.go", "internal/batches",
			"internal/atomicfile -> internal/batches -> internal/config"},
		{"new package", "internal/planted", "planted.go", "internal/plan",
			"internal/planted -> internal/plan"},
		{"file for Windows", "internal/atomicfile", "planted_windows.go", "internal/config",
			"internal/atomicfile -> internal/config"},
		{"file for macOS", "internal/atomicfile", "planted_darwin.go", "internal/config",
			"internal/atomicfile -> internal/config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := violations(listImports(t, plant(t, tc.pkg, tc.file, tc.imports)))
			if !slices.Contains(got, tc.want) {
				t.Errorf("violations = %q, want %q among them", got, tc.want)
			}
		})
	}
}

// violations returns one import path to the old engine for each core package
// that reaches it, sorted.
func violations(imports map[string][]string) []string {
	var out []string
	for pkg := range imports {
		if slices.Contains(mayReach, pkg) {
			continue
		}
		if path := pathToOldEngine(imports, pkg); path != nil {
			out = append(out, strings.Join(path, " -> "))
		}
	}
	slices.Sort(out)
	return out
}

// pathToOldEngine returns a shortest import path from pkg to a package of the
// old engine, both ends included, or nil.
func pathToOldEngine(imports map[string][]string, pkg string) []string {
	seen := map[string]bool{pkg: true}
	queue := [][]string{{pkg}}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		last := path[len(path)-1]
		if slices.Contains(oldEngine, last) {
			return path
		}
		for _, next := range imports[last] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, append(slices.Clone(path), next))
			}
		}
	}
	return nil
}

// listImports returns the direct imports of each package of this module on any
// supported system, by path without the module prefix. args go to go list.
func listImports(t *testing.T, args []string) map[string][]string {
	t.Helper()
	all := map[string][]string{}
	for _, system := range systems {
		for pkg, imports := range listImportsOn(t, system, args) {
			all[pkg] = append(all[pkg], imports...)
		}
	}
	return all
}

func listImportsOn(t *testing.T, system string, args []string) map[string][]string {
	t.Helper()
	cmd := exec.Command("go", append(append([]string{"list"}, args...),
		"-deps", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "./...")...)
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

// plant returns the go flag that adds a file with the given name to pkg. The
// file imports imported.
func plant(t *testing.T, pkg, name, imported string) []string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "planted.go")
	body := "package " + filepath.Base(pkg) + "\n\nimport _ \"" + module + imported + "\"\n"
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repoRoot(t), filepath.FromSlash(pkg), name)
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {target: src}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(file, overlay, 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"-overlay", file}
}

// watchSources reads the source folders. go test caches a result until a file
// or folder that the test itself opened changes, and it does not see what
// go list reads. Without this, a new import would keep an old "ok".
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
