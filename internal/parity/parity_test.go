// Package parity checks docs/spindle/parity.toml, the table of what each
// feature of spindle does on each tested harness. Every test run checks the
// structure. Only the nightly run checks the age, because a date that passes
// must not turn an unrelated pull request red.
package parity

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	root      = "../.."
	tablePath = root + "/docs/spindle/parity.toml"

	// maxAge is how long the check of a gap counts. It is a starting value:
	// the harnesses release often, and a gap may be closed by any release.
	maxAge = 90 * 24 * time.Hour
)

type table struct {
	Feature []feature `toml:"feature"`
}

// feature has one field per tested harness, under the name that the settings
// use for it. A harness that is not listed here is an unknown key.
type feature struct {
	ID         string `toml:"id"`
	Does       string `toml:"does"`
	ClaudeCode *cell  `toml:"claude-code"`
	Codex      *cell  `toml:"codex"`
	Agy        *cell  `toml:"agy"`
	Copilot    *cell  `toml:"copilot"`
}

type cell struct {
	Status  string    `toml:"status"`
	Test    string    `toml:"test"`
	Reason  string    `toml:"reason"`
	Source  string    `toml:"source"`
	Version string    `toml:"version"`
	Checked time.Time `toml:"checked"`
	Note    string    `toml:"note"`
}

type namedCell struct {
	name string
	cell *cell
}

// cells returns the cells of f, each named "<feature>/<harness>".
func (f feature) cells() []namedCell {
	return []namedCell{
		{f.ID + "/claude-code", f.ClaudeCode},
		{f.ID + "/codex", f.Codex},
		{f.ID + "/agy", f.Agy},
		{f.ID + "/copilot", f.Copilot},
	}
}

var (
	idPattern       = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	liveFuncPattern = regexp.MustCompile(`^TestLive[A-Za-z0-9_]*$`)
	seenNotePattern = regexp.MustCompile(`\bSeen\b`)
)

// check returns the parsed table and every fault of its structure. hasTest
// reports whether a live test exists that a cell names.
func check(text string, hasTest func(name string) bool) (table, []string) {
	var t table
	md, err := toml.Decode(text, &t)
	if err != nil {
		return table{}, []string{err.Error()}
	}
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	for _, key := range md.Undecoded() {
		fault("unknown key %s", key)
	}
	if len(t.Feature) == 0 {
		fault("the table has no feature")
	}
	seen := map[string]bool{}
	for _, f := range t.Feature {
		if !idPattern.MatchString(f.ID) {
			fault("%q is no feature id", f.ID)
		}
		if seen[f.ID] {
			fault("%s is there twice", f.ID)
		}
		seen[f.ID] = true
		if empty(f.Does) {
			fault("%s needs does", f.ID)
		}
		for _, c := range f.cells() {
			if c.cell == nil {
				fault("%s has no cell", c.name)
				continue
			}
			for _, problem := range c.cell.problems(hasTest) {
				fault("%s: %s", c.name, problem)
			}
		}
	}
	return t, faults
}

// problems returns what is wrong with a cell. Only a proven cell names a live
// test, and only a gap carries a reason: on another status, those fields
// contradict the status.
func (c cell) problems(hasTest func(string) bool) []string {
	var out []string
	switch c.Status {
	case "native", "spindle":
		if empty(c.Test) {
			out = append(out, c.Status+" needs test")
		} else if _, _, _, problem := parseLiveTest(c.Test); problem != "" {
			out = append(out, problem)
		} else if !hasTest(c.Test) {
			out = append(out, fmt.Sprintf("there is no test %q", c.Test))
		}
		if !empty(c.Reason) {
			out = append(out, c.Status+" takes no reason")
		}
	case "gap":
		for _, f := range []struct {
			name    string
			missing bool
		}{
			{"reason", empty(c.Reason)},
			{"source", empty(c.Source)},
			{"version", empty(c.Version)},
			{"checked", c.Checked.IsZero()},
		} {
			if f.missing {
				out = append(out, "gap needs "+f.name)
			}
		}
		if !empty(c.Test) {
			out = append(out, "gap takes no test")
		}
	case "unknown":
		if !empty(c.Test) {
			out = append(out, "unknown takes no test")
		}
		if !empty(c.Reason) {
			out = append(out, "unknown takes no reason")
		}
		if empty(c.Source) {
			if !hasNoClaimMarker(c.Note) || makesClaim(c.Note) {
				out = append(out, `unknown without source must state "Not looked up" or "Not tried"`)
			}
		}
		if seenNotePattern.MatchString(c.Note) {
			if empty(c.Source) {
				out = append(out, "seen note needs source")
			}
			if empty(c.Version) {
				out = append(out, "seen note needs version")
			}
			if c.Checked.IsZero() {
				out = append(out, "seen note needs checked")
			}
		}
	default:
		return []string{fmt.Sprintf("status %q is not native, spindle, gap or unknown", c.Status)}
	}
	return out
}

func empty(s string) bool { return strings.TrimSpace(s) == "" }

func hasNoClaimMarker(note string) bool {
	lower := strings.ToLower(note)
	return strings.Contains(lower, "not looked up") || strings.Contains(lower, "not tried")
}

func makesClaim(note string) bool {
	if seenNotePattern.MatchString(note) {
		return true
	}
	lower := strings.ToLower(note)
	for _, phrase := range []string{
		"documented",
		"found so far",
		"by the source",
		"by its help",
		"by the changelog",
		"shipped",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// parseLiveTest validates "<package folder>:<TestLive function>[/<subtest>]"
// and splits it into its parts. A proof must name a TestLive function so that
// fake-harness tests and TestMain cannot stand in for a real CLI test.
func parseLiveTest(name string) (dir, fn, sub, problem string) {
	dir, rest, ok := strings.Cut(name, ":")
	if !ok {
		return "", "", "", fmt.Sprintf(`test %q must be "<package folder>:<TestLive function>[/<subtest>]"`, name)
	}
	if !filepath.IsLocal(dir) || dir == "." || strings.Contains(dir, `\`) {
		return "", "", "", fmt.Sprintf("test %q has an invalid package folder %q", name, dir)
	}
	fn, sub, hasSub := strings.Cut(rest, "/")
	if fn == "TestMain" {
		return "", "", "", fmt.Sprintf("test %q names TestMain, not a live test", name)
	}
	if !liveFuncPattern.MatchString(fn) {
		return "", "", "", fmt.Sprintf("test %q is not a live test (function must start with TestLive)", name)
	}
	if hasSub {
		for _, seg := range strings.Split(sub, "/") {
			if empty(seg) {
				return "", "", "", fmt.Sprintf("test %q has an empty subtest name", name)
			}
		}
	}
	return dir, fn, sub, ""
}

// testExists reports whether "<package folder>:<TestLive function>[/<subtest>]"
// names a live test function in this repository.
func testExists(name string) bool {
	return testExistsIn(root, name)
}

func testExistsIn(repoRoot, name string) bool {
	dir, fn, _, problem := parseLiveTest(name)
	if problem != "" {
		return false
	}
	files, _ := filepath.Glob(filepath.Join(repoRoot, dir, "*_test.go"))
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range parsed.Decls {
			if d, ok := decl.(*ast.FuncDecl); ok && d.Name.Name == fn && isTestingT(d) {
				return true
			}
		}
	}
	return false
}

func isTestingT(d *ast.FuncDecl) bool {
	if d.Recv != nil || d.Type.Params == nil || len(d.Type.Params.List) != 1 {
		return false
	}
	field := d.Type.Params.List[0]
	if len(field.Names) > 1 {
		return false
	}
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "T"
}

// outdated returns the gaps whose check is older than maxAge, or is dated
// after now. The day of slack is for time zones.
func outdated(t table, now time.Time) []string {
	var out []string
	for _, f := range t.Feature {
		for _, c := range f.cells() {
			if c.cell == nil || c.cell.Status != "gap" {
				continue
			}
			day := c.cell.Checked.Format(time.DateOnly)
			switch age := now.Sub(c.cell.Checked); {
			case age > maxAge:
				out = append(out, fmt.Sprintf("%s: checked on %s with version %s, more than %d days ago",
					c.name, day, c.cell.Version, int(maxAge.Hours()/24)))
			case age < -24*time.Hour:
				out = append(out, fmt.Sprintf("%s: checked on %s, which is in the future", c.name, day))
			}
		}
	}
	return out
}

func gapStats(t table) (count int, oldest time.Time) {
	for _, f := range t.Feature {
		for _, c := range f.cells() {
			if c.cell == nil || c.cell.Status != "gap" {
				continue
			}
			count++
			if oldest.IsZero() || c.cell.Checked.Before(oldest) {
				oldest = c.cell.Checked
			}
		}
	}
	return count, oldest
}

func readTable(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(tablePath)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestTableStructure(t *testing.T) {
	_, faults := check(readTable(t), testExists)
	for _, f := range faults {
		t.Error(f)
	}
}

// TestTableAge runs in the nightly workflow, which sets SPINDLE_PARITY_AGE.
func TestTableAge(t *testing.T) {
	if os.Getenv("SPINDLE_PARITY_AGE") == "" {
		t.Skip("SPINDLE_PARITY_AGE is not set")
	}
	tab, faults := check(readTable(t), testExists)
	if len(faults) > 0 {
		t.Fatalf("the table is broken: %q", faults)
	}
	if n, oldest := gapStats(tab); n == 0 {
		t.Log("checked 0 gaps")
	} else {
		t.Logf("checked %d gaps, oldest %s", n, oldest.Format(time.DateOnly))
	}
	for _, o := range outdated(tab, time.Now()) {
		t.Errorf("%s. Check it again, then update its version and date or its status", o)
	}
}

const sample = `
[[feature]]
id = "one"
does = "It works."
claude-code = { status = "native", test = "internal/session/claude:TestLiveContract/a started session is found and works" }
codex = { status = "spindle", test = "internal/session/codex:TestLiveStart", note = "n" }
agy = { status = "gap", reason = "r", source = "s", version = "1.2", checked = 2026-01-10 }
copilot = { status = "unknown", note = "Not looked up." }
`

func sampleHasTest(name string) bool {
	return name == "internal/session/claude:TestLiveContract/a started session is found and works" ||
		name == "internal/session/codex:TestLiveStart"
}

func TestPlantedFaultIsFound(t *testing.T) {
	if _, faults := check(sample, sampleHasTest); len(faults) > 0 {
		t.Fatalf("the sample itself has faults: %q", faults)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"native without a test", `"native", test = "internal/session/claude:TestLiveContract/a started session is found and works"`, `"native"`, "one/claude-code: native needs test"},
		{"spindle without a test", `"spindle", test = "internal/session/codex:TestLiveStart"`, `"spindle"`, "one/codex: spindle needs test"},
		{"test that does not exist", `"internal/session/claude:TestLiveContract/a started session is found and works"`, `"internal/parity:TestLiveGone"`, `there is no test "internal/parity:TestLiveGone"`},
		{"test without a package", `"internal/session/claude:TestLiveContract/a started session is found and works"`, `"TestLiveContract"`, `must be "<package folder>:<TestLive function>[/<subtest>]"`},
		{"non-live contract test", `"internal/session/claude:TestLiveContract/a started session is found and works"`, `"internal/session/fake:TestContract"`, `is not a live test`},
		{"TestMain as proof", `"internal/session/claude:TestLiveContract/a started session is found and works"`, `"internal/session/fake:TestMain"`, `names TestMain, not a live test`},
		{"empty subtest name", `"internal/session/claude:TestLiveContract/a started session is found and works"`, `"internal/session/claude:TestLiveContract/"`, `has an empty subtest name`},
		{"native with a reason", `"native", test = "internal/session/claude:TestLiveContract/a started session is found and works"`, `"native", test = "internal/session/claude:TestLiveContract/a started session is found and works", reason = "does not work"`, "one/claude-code: native takes no reason"},
		{"spindle with a reason", `"spindle", test = "internal/session/codex:TestLiveStart"`, `"spindle", test = "internal/session/codex:TestLiveStart", reason = "does not work"`, "one/codex: spindle takes no reason"},
		{"unknown with a reason", `status = "unknown", note = "Not looked up."`, `status = "unknown", note = "Not looked up.", reason = "does not work"`, "one/copilot: unknown takes no reason"},
		{"unknown claim without a source", `note = "Not looked up."`, `note = "Documented: it works."`, `unknown without source must state "Not looked up" or "Not tried"`},
		{"unknown without note or source", `{ status = "unknown", note = "Not looked up." }`, `{ status = "unknown" }`, `unknown without source must state "Not looked up" or "Not tried"`},
		{"unknown not tried with unsourced claim", `note = "Not looked up."`, `note = "Not tried. Documented: it works."`, `unknown without source must state "Not looked up" or "Not tried"`},
		{"seen note without version", `note = "Not looked up."`, `note = "Seen: it works.", source = "trial, claude --bg", checked = 2026-01-10`, "one/copilot: seen note needs version"},
		{"seen note without checked", `note = "Not looked up."`, `note = "Seen: it works.", source = "trial, claude --bg", version = "1.0"`, "one/copilot: seen note needs checked"},
		{"gap without a reason", `reason = "r", `, ``, "one/agy: gap needs reason"},
		{"gap with a blank reason", `reason = "r"`, `reason = " "`, "one/agy: gap needs reason"},
		{"gap without a source", `source = "s", `, ``, "one/agy: gap needs source"},
		{"gap without a version", `version = "1.2", `, ``, "one/agy: gap needs version"},
		{"gap without a date", `, checked = 2026-01-10`, ``, "one/agy: gap needs checked"},
		{"date that does not exist", `2026-01-10`, `2026-02-30`, "2026-02-30"},
		{"date as text", `2026-01-10`, `"2026-01-10"`, "checked"},
		{"proven cell as unknown", `status = "unknown", note = "Not looked up."`, `status = "unknown", note = "Not looked up.", test = "internal/session/codex:TestLiveStart"`, "one/copilot: unknown takes no test"},
		{"gap with a test", `reason = "r"`, `reason = "r", test = "internal/session/codex:TestLiveStart"`, "one/agy: gap takes no test"},
		{"other status", `status = "unknown"`, `status = "planned"`, `one/copilot: status "planned"`},
		{"cell without a status", `{ status = "unknown", note = "Not looked up." }`, `{}`, `one/copilot: status ""`},
		{"harness missing", `copilot = { status = "unknown", note = "Not looked up." }`, ``, "one/copilot has no cell"},
		{"harness that is not tested", `copilot =`, "cursor = { status = \"unknown\", note = \"Not looked up.\" }\ncopilot =", "unknown key feature.cursor"},
		{"field misspelled", `note = "n"`, `notes = "n"`, "unknown key feature.codex.notes"},
		{"feature without text", `does = "It works."`, ``, "one needs does"},
		{"feature without an id", `id = "one"`, ``, `"" is no feature id`},
		{"feature twice", sample, sample + sample, "one is there twice"},
		{"empty table", sample, ``, "the table has no feature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(sample, tc.old, tc.new, 1)
			if text == sample {
				t.Fatalf("%q is not in the sample", tc.old)
			}
			_, faults := check(text, sampleHasTest)
			if got := strings.Join(faults, "\n"); !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want a fault with %q", got, tc.want)
			}
		})
	}
}

func TestTestExists(t *testing.T) {
	// Real files in this repository that are not live tests must be refused.
	for _, name := range []string{
		"internal/parity:TestTableStructure",
		"internal/session/claude:TestContract",
		"internal/session/fake:TestContract",
		"internal/session/fake:TestMain",
	} {
		if testExists(name) {
			t.Errorf("testExists(%q) = true, want false", name)
		}
	}

	dir := t.TempDir()
	pkg := filepath.Join(dir, "internal", "live")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `package live

import "testing"

func TestLiveContract(t *testing.T) {}
func TestLiveWrongSig(m *testing.M) {}
func TestContract(t *testing.T)     {}
func TestMain(m *testing.M)         {}
`
	if err := os.WriteFile(filepath.Join(pkg, "live_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"internal/live:TestLiveContract", true},
		{"internal/live:TestLiveContract/a started session is found and works", true},
		{"internal/live:TestLiveContract/", false},
		{"internal/live:TestLiveWrongSig", false},
		{"internal/live:TestContract", false},
		{"internal/live:TestMain", false},
		{"internal/live:TestLiveMissing", false},
	} {
		if got := testExistsIn(dir, tc.name); got != tc.want {
			t.Errorf("testExistsIn(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOutdatedGapIsFound(t *testing.T) {
	tab, faults := check(sample, sampleHasTest)
	if len(faults) > 0 {
		t.Fatal(faults)
	}
	checked := tab.Feature[0].Agy.Checked
	if n, oldest := gapStats(tab); n != 1 || !oldest.Equal(checked) {
		t.Fatalf("gapStats = (%d, %v), want (1, %v)", n, oldest, checked)
	}
	for _, tc := range []struct {
		name string
		now  time.Time
		want string
	}{
		{"on the day", checked, ""},
		{"at the limit", checked.Add(maxAge), ""},
		{"past the limit", checked.Add(maxAge + time.Hour), "one/agy: checked on 2026-01-10 with version 1.2, more than 90 days ago"},
		{"dated in the future", checked.Add(-48 * time.Hour), "one/agy: checked on 2026-01-10, which is in the future"},
	} {
		if got := strings.Join(outdated(tab, tc.now), "\n"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
