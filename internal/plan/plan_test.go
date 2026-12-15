package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
)

var okLimits = Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 10}

func parseFixture(t *testing.T, file string) *Plan {
	t.Helper()
	p, err := ParseFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatalf("ParseFile(%s): %v", file, err)
	}
	return p
}

func TestParseValidFixtures(t *testing.T) {
	for _, file := range []string{
		"valid-3-level.md", "quick-one-task.md", "prose-ignored-fences.md",
		"prose-bold-fields.md", "prose-tilde-fences.md", "ok-cousins.md",
		"prose-inline-backticks.md", "prose-indented-closer.md", "ok-risk.md",
	} {
		t.Run(file, func(t *testing.T) {
			p := parseFixture(t, file)
			if errs := p.Validate(okLimits); len(errs) != 0 {
				t.Fatalf("Validate: unexpected errors: %v", errs)
			}
		})
	}
}

func TestParseValidPlanDetails(t *testing.T) {
	p := parseFixture(t, "valid-3-level.md")
	if p.Type != model.ChangeFeat || p.Slug != "engine-core" {
		t.Errorf("run block = (%q, %q), want (feat, engine-core)", p.Type, p.Slug)
	}
	if want := []model.TaskID{"1", "1.1", "1.1.1", "1.1.2", "1.2", "2"}; fmt.Sprint(p.Order) != fmt.Sprint(want) {
		t.Errorf("Order = %v, want %v", p.Order, want)
	}
	if want := []model.TaskID{"1.1.1", "1.1.2", "1.2", "2"}; fmt.Sprint(p.Leaves()) != fmt.Sprint(want) {
		t.Errorf("Leaves() = %v, want %v", p.Leaves(), want)
	}
	if got := fmt.Sprint(p.Tasks["1"].Children); got != "[1.1 1.2]" {
		t.Errorf("children of 1 = %s, want [1.1 1.2]", got)
	}
	t11 := p.Tasks["1.1.1"]
	if t11.Depth != 3 || t11.Parent != "1.1" || t11.Test != "go test ./internal/core/" {
		t.Errorf("task 1.1.1 = depth %d parent %q test %q", t11.Depth, t11.Parent, t11.Test)
	}
	if t11.HeadingLine != 25 || t11.BlockLine != 27 {
		t.Errorf("task 1.1.1 lines = heading %d block %d, want 25 and 27", t11.HeadingLine, t11.BlockLine)
	}
	if t2 := p.Tasks["2"]; t2.SectionLines != 8 || !strings.HasPrefix(t2.Section, "## Task 2: Wiring") {
		t.Errorf("task 2 section = %d lines, starts %q", t2.SectionLines, t2.Section)
	}
	if t1 := p.Tasks["1"]; t1.SectionLines != 9 {
		t.Errorf("task 1 section = %d lines, want 9 (children excluded)", t1.SectionLines)
	}
	if got := p.Tasks["1"].IntegrationTest; got != "go test ./internal/core/" {
		t.Errorf("IntegrationTest of 1 = %q", got)
	}
	if got := fmt.Sprint(p.Tasks["1.2"].OpenQuestions); got != "[Which store backend?]" {
		t.Errorf("OpenQuestions of 1.2 = %s", got)
	}
	if !strings.HasPrefix(p.Preamble, "# Engine core plan") || strings.Contains(p.Preamble, "## Task") {
		t.Errorf("Preamble = %q", p.Preamble)
	}
}

func TestParseCleansFiles(t *testing.T) {
	p := parseFixture(t, "ok-file-paths.md")
	if got := fmt.Sprint(p.Tasks["1"].Files); got != "[a.go internal/x/y.go]" {
		t.Errorf("Files = %s, want [a.go internal/x/y.go]", got)
	}
}

func TestParseRisk(t *testing.T) {
	p := parseFixture(t, "ok-risk.md")
	if got := fmt.Sprint(p.Tasks["1"].Risk); got != "[concurrency security]" {
		t.Errorf("Risk of 1 = %s, want [concurrency security]", got)
	}
	if got := len(p.Tasks["2"].Risk); got != 0 {
		t.Errorf("Risk of 2 has %d tags, want none when the key is absent", got)
	}
}

func TestParseRiskDeclared(t *testing.T) {
	p := parseFixture(t, "ok-risk-declared.md")
	for id, want := range map[model.TaskID]bool{"1": true, "2": true, "3": false} {
		if got := p.Tasks[id].RiskDeclared; got != want {
			t.Errorf("task %s RiskDeclared = %v, want %v", id, got, want)
		}
	}
}

func TestProseFencesIgnored(t *testing.T) {
	for _, file := range []string{"prose-ignored-fences.md", "prose-tilde-fences.md", "prose-inline-backticks.md", "prose-indented-closer.md"} {
		p := parseFixture(t, file)
		if fmt.Sprint(p.Order) != "[1]" {
			t.Errorf("%s: Order = %v, want [1]: a heading inside a markdown fence must be ignored", file, p.Order)
		}
	}
}

func TestProseBoldFieldsIgnored(t *testing.T) {
	p := parseFixture(t, "prose-bold-fields.md")
	tk := p.Tasks["1"]
	if got := fmt.Sprint(tk.Files); got != "[internal/cfg/cfg.go]" {
		t.Errorf("Files = %s, want the block's files only", got)
	}
	if got := fmt.Sprint(tk.Produces); got != "[]" {
		t.Errorf("Produces = %s, want none: bold field lines are prose", got)
	}
	if got := fmt.Sprint(tk.Consumes); got != "[]" {
		t.Errorf("Consumes = %s, want none: bold field lines are prose", got)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		file string
		line int
		msg  string
	}{
		{"err-missing-run.md", 1, "no spindle-run block in preamble"},
		{"err-missing-type.md", 3, "spindle-run: missing type"},
		{"err-missing-slug.md", 3, "spindle-run: missing slug"},
		{"err-two-run.md", 8, "more than one spindle-run block in preamble"},
		{"err-run-after-heading.md", 16, "spindle-run block after the first task heading"},
		{"err-run-slug.md", 3, `spindle-run: slug "one-two-three-four-five-six" is not kebab-case with at most five words`},
		{"err-run-unknown-key.md", 6, `unknown key "extra"`},
		{"err-no-headings.md", 1, "no task headings"},
		{"err-unclosed-fence.md", 10, "unclosed fenced block"},
		{"err-dup-id.md", 16, "duplicate task id 1"},
		{"err-parent-undeclared.md", 16, "task 2.1: parent 2 is not declared above"},
		{"err-depth.md", 26, "task 1.1.1.1: depth 4 exceeds 3"},
		{"err-no-block.md", 8, "task 1: no spindle-task block"},
		{"err-two-blocks.md", 15, "task 1: more than one spindle-task block"},
		{"err-outside-block.md", 8, "spindle-task block outside any task section"},
		{"err-id-mismatch.md", 16, `task 1.2: block id "1.3" differs from heading number`},
		{"err-missing-id.md", 10, "task 1: missing id"},
		{"err-toml-syntax.md", 13, "unexpected EOF; expected '\"'"},
		{"err-toml-mid.md", 13, "expected a comma (',') or array terminator (']'), but got 't'"},
		{"err-toml-type.md", 12, `key "files": incompatible types: TOML value has type string; destination has type slice`},
		{"err-unknown-key.md", 13, `unknown key "colour"`},
		{"err-empty-string.md", 10, "task 1: empty string in files"},
		{"err-empty-produces.md", 10, "task 1: empty string in produces"},
		{"err-empty-consumes.md", 10, "task 1: empty string in consumes"},
		{"err-file-abs.md", 10, `task 1: file "/abs.go" is absolute; use a path relative to the repo root`},
		{"err-file-dotdot.md", 10, `task 1: file "../x.go" escapes the repo root`},
		{"err-file-escape.md", 10, `task 1: file "a/../../x.go" escapes the repo root`},
		{"err-file-dot.md", 10, `task 1: file "." names the repo root, not a file`},
		{"err-file-backslash.md", 10, `task 1: file "internal\\x.go" uses a backslash; use forward slashes`},
		{"err-risk-unknown.md", 14, `risk: unknown tag "perf" (allowed: concurrency, process-control, security, parsing-semantics, cross-module-invariant, platform-specific, data-migration)`},
		{"err-risk-dup.md", 14, `risk: duplicate tag "security"`},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, err := ParseFile(filepath.Join("testdata", tt.file))
			if err == nil {
				t.Fatalf("ParseFile: want error at line %d", tt.line)
			}
			want := fmt.Sprintf("testdata/%s:%d: %s", tt.file, tt.line, tt.msg)
			if err.Error() != want {
				t.Errorf("error =\n  %q\nwant\n  %q", err.Error(), want)
			}
		})
	}
}

func TestParseRejectsBadTypeSyntax(t *testing.T) {
	src := func(typ string) []byte {
		return []byte("# T\n\n```spindle-run\ntype = \"" + typ + "\"\nslug = \"bad-type\"\n```\n\n" +
			"## Task 1: Only task\n\n```spindle-task\nid = \"1\"\nfiles = [\"a.go\"]\ntest = \"make test\"\n```\n")
	}
	for _, typ := range []string{"Feat", "a_b"} {
		_, err := Parse("p.md", src(typ))
		want := fmt.Sprintf("spindle-run: type %q is not a kebab-case tag", typ)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(type %q) error = %v, want containing %q", typ, err, want)
		}
	}
	p, err := Parse("p.md", src("build"))
	if err != nil {
		t.Fatalf("Parse(type build): %v", err)
	}
	if p.Type != model.ChangeType("build") {
		t.Errorf("Type = %q, want build", p.Type)
	}
}

func TestValidateErrors(t *testing.T) {
	ids := func(in ...string) []model.TaskID {
		var out []model.TaskID
		for _, s := range in {
			out = append(out, model.TaskID(s))
		}
		return out
	}
	tests := []struct {
		file   string
		limits Limits
		wants  []Problem
	}{
		{"val-depth.md", Limits{MaxDepth: 2, MaxChildren: 7, MaxLeaves: 10}, []Problem{
			{ids("1.1.1"), "task 1.1.1: depth 3 exceeds limit 2"}}},
		{"val-children.md", Limits{MaxDepth: 3, MaxChildren: 2, MaxLeaves: 10}, []Problem{
			{ids("1"), "task 1: 3 children exceed limit 2"}}},
		{"val-leaves.md", Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 2}, []Problem{
			{nil, "plan has 3 leaves, limit 2"}}},
		{"val-parent-files.md", okLimits, []Problem{
			{ids("1"), "task 1: parent declares files, produces, consumes or test; only leaves declare them"}}},
		{"val-parent-test.md", okLimits, []Problem{
			{ids("1"), "task 1: parent declares files, produces, consumes or test; only leaves declare them"}}},
		{"val-dup-producer.md", okLimits, []Problem{
			{ids("1", "2"), "symbol core.Thing produced by more than one leaf: 1, 2"}}},
		{"val-sibling-file.md", okLimits, []Problem{
			{ids("1", "2"), "siblings 1 and 2 both declare file internal/x/x.go"}}},
		{"val-nested-sibling.md", okLimits, []Problem{
			{ids("1.1", "1.2"), "siblings 1.1 and 1.2 both declare file x.go"}}},
		{"val-cycle.md", okLimits, []Problem{
			{ids("1", "2"), "dependency cycle: 1 -> 2 -> 1"}}},
		{"val-self-loop.md", okLimits, []Problem{
			{ids("1"), "dependency cycle: 1 -> 1"}}},
		{"val-parent-risk.md", okLimits, []Problem{
			{ids("1"), "task 1: parent declares risk"}}},
		{"val-leaf-integration.md", okLimits, []Problem{
			{ids("1"), "task 1: leaf declares integration_test; only parents do"}}},
		{"val-vague.md", okLimits, []Problem{
			{ids("1"), `task 1: consumes "related theme" is a theme, not a symbol`}}},
		{"val-multi.md", Limits{MaxDepth: 2, MaxChildren: 7, MaxLeaves: 10}, []Problem{
			{ids("1.1.1"), "task 1.1.1: depth 3 exceeds limit 2"},
			{ids("2", "3"), "siblings 2 and 3 both declare file shared.go"},
			{ids("1.1.1"), `task 1.1.1: produces "related theme" is a theme, not a symbol`},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			p := parseFixture(t, tt.file)
			errs := p.Validate(tt.limits)
			if len(errs) != len(tt.wants) {
				t.Fatalf("Validate() = %v, want %d error(s)", errs, len(tt.wants))
			}
			for i, want := range tt.wants {
				pr, ok := errs[i].(*Problem)
				if !ok {
					t.Fatalf("error %d is %T, want *Problem", i, errs[i])
				}
				if pr.Msg != want.Msg {
					t.Errorf("error %d =\n  %q\nwant\n  %q", i, pr.Msg, want.Msg)
				}
				if fmt.Sprint(pr.Tasks) != fmt.Sprint(want.Tasks) {
					t.Errorf("error %d Tasks = %v, want %v", i, pr.Tasks, want.Tasks)
				}
			}
		})
	}
}

// TestValidateFinishedSibling: the sibling-file rule does not refuse a pair
// in which one sibling is finished (Limits.Finished, R15). Nil Finished, as
// plan check outside a run passes, and an empty set stay strict.
func TestValidateFinishedSibling(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Shared\n\n```spindle-run\ntype = \"feat\"\nslug = \"finished\"\n```\n\n")
	for _, id := range []string{"1", "2", "3"} {
		fmt.Fprintf(&b, "## Task %s: T\n\n```spindle-task\nid = %q\nfiles = [\"x.go\"]\ntest = \"make test\"\n```\n\n", id, id)
	}
	path := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	set := func(ids ...model.TaskID) *TaskSet {
		s := TaskSet{}
		for _, id := range ids {
			s[id] = true
		}
		return &s
	}
	tests := []struct {
		name     string
		finished *TaskSet
		want     []string
	}{
		{"nil outside a run", nil, []string{"siblings 1 and 2 both declare file x.go", "siblings 1 and 3 both declare file x.go"}},
		{"empty in a run", set(), []string{"siblings 1 and 2 both declare file x.go", "siblings 1 and 3 both declare file x.go"}},
		{"first finished", set("1"), []string{"siblings 2 and 3 both declare file x.go"}},
		{"middle finished", set("2"), []string{"siblings 1 and 3 both declare file x.go"}},
		{"two finished", set("1", "2"), nil},
		{"all finished", set("1", "2", "3"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := okLimits
			l.Finished = tt.finished
			var got []string
			for _, e := range p.Validate(l) {
				got = append(got, e.Error())
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("Validate() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestVagueSymbol(t *testing.T) {
	tests := []struct {
		sym  string
		want bool
	}{
		{"related theme", true},
		{"a", true},
		{"same-area", true},
		{"", true},
		{"RouteTable enum", false},
		{"cli.Register", false},
		{"Related", true},
	}
	for _, tt := range tests {
		if got := VagueSymbol(tt.sym); got != tt.want {
			t.Errorf("VagueSymbol(%q) = %v, want %v", tt.sym, got, tt.want)
		}
	}
}

func TestParseSpecPath(t *testing.T) {
	cases := []struct {
		name, preamble string
		path           string
		line           int
	}{
		{"pointer", "**Spec:** `docs/a/spec.md` (R1-R4)\n", "docs/a/spec.md", 3},
		{"spaces", "**Spec:** ` docs/my spec.md `\n", "docs/my spec.md", 3},
		{"none", "**Goal:** g\n", "", 0},
		{"no backtick", "**Spec:** docs/a/spec.md\n", "", 3},
		{"unclosed backtick", "**Spec:** `docs/a/spec.md\n", "", 3},
		{"prose before path", "**Spec:** see `docs/a/spec.md`\n", "", 3},
		{"not at line start", "See **Spec:** `docs/a/spec.md`\n", "", 0},
		{"in a fence", "```\n**Spec:** `docs/a/spec.md`\n```\n", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := "# P\n\n" + c.preamble + "\n```spindle-run\ntype = \"feat\"\nslug = \"demo\"\n```\n\n## Task 1: A\n\n**Spec:** `docs/task/spec.md`\n\n```spindle-task\nid = \"1\"\n```\n"
			p, err := Parse("plan.md", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			if p.SpecPath != c.path || p.SpecLine != c.line {
				t.Errorf("spec = (%q, %d), want (%q, %d)", p.SpecPath, p.SpecLine, c.path, c.line)
			}
		})
	}
}
