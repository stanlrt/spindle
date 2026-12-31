package skills

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

var (
	limits = map[string]int{"using-spindle": 250}
)

const defaultLimit = 500

func TestSkills(t *testing.T) {
	dirs, err := filepath.Glob("*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range dirs {
		name := filepath.Dir(path)
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(b)
			parts := strings.SplitN(text, "---\n", 3)
			if len(parts) != 3 || parts[0] != "" {
				t.Fatal("no front matter between --- lines")
			}
			fm, body := parts[1], parts[2]
			if !strings.Contains(fm, "name: "+name+"\n") {
				t.Errorf("front matter name is not %q", name)
			}
			if !strings.Contains(fm, "description: Use when ") {
				t.Error(`description must start with "Use when "`)
			}
			limit := defaultLimit
			if l, ok := limits[name]; ok {
				limit = l
			}
			if n := len(strings.Fields(body)); n > limit {
				t.Errorf("%d words, limit %d", n, limit)
			}
			if testutil.ArgDigit.MatchString(text) {
				t.Error("contains $<digit> (harnesses substitute skill arguments)")
			}
			if m := testutil.BannedNames.FindString(text); m != "" {
				t.Errorf("names a product or harness: %q", m)
			}
		})
	}
}

func TestBrainstormingRules(t *testing.T) {
	b, err := os.ReadFile("brainstorming/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"spindle ask", "builder-check", "## Decisions"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("brainstorming skill does not name %q", want)
		}
	}
}

// TestWritingTasksExample keeps the example in the skill valid.
func TestWritingTasksExample(t *testing.T) {
	b, err := os.ReadFile("writing-tasks/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	block := func(lang string) []byte {
		found := regexp.MustCompile("(?ms)^```"+lang+"\n(.*?)^```$").FindAllSubmatch(b, -1)
		if len(found) != 1 {
			t.Fatalf("%d %s blocks, want 1", len(found), lang)
		}
		return found[0][1]
	}
	const id = "export-csv"
	if !strings.Contains(string(b), "Example, `"+id+"`:") {
		t.Errorf("the example is not named %q", id)
	}
	g := task.NewGraph([]task.Folder{
		{Dir: ".spindle/drafts/" + id, TOML: block("toml"), HasSpec: true, Spec: block("markdown")},
		{Dir: "docs/spindle/tasks/report-model", TOML: []byte(`title = "Report model"`)},
	}, nil)
	for _, p := range g.Problems(id) {
		t.Error(p)
	}
	if got, ok := g.Task(id); !ok || got.Stub || len(got.Needs) == 0 {
		t.Errorf("the example is %+v, want a task with a spec and a need", got)
	}
}

// TestWritingTasksIsReachable verifies that the writing-tasks skill is
// invocable and linked from both using-spindle and brainstorming.
func TestWritingTasksIsReachable(t *testing.T) {
	const name = "writing-tasks"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(string(b), key) {
			t.Errorf("%s/SKILL.md still contains %q", name, key)
		}
	}
	for _, caller := range []string{"using-spindle", "brainstorming"} {
		cb, err := os.ReadFile(filepath.Join(caller, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cb), name) {
			t.Errorf("%s/SKILL.md does not link %s", caller, name)
		}
	}
}

// TestMetricsExample keeps the gate.toml and compared.toml examples in the
// metrics skill valid against the real gate parser and overlap validator.
func TestMetricsExample(t *testing.T) {
	b, err := os.ReadFile("metrics/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?ms)^```toml\n(.*?)^```$").FindAllSubmatch(b, -1)
	if len(blocks) != 2 {
		t.Fatalf("%d toml blocks, want 2 (gate.toml and compared.toml)", len(blocks))
	}
	const name = "core-imports"
	if !strings.Contains(string(b), "Example, `"+name+"`:") {
		t.Errorf("the example is not named %q", name)
	}
	folder := gate.Folder{
		Name: name,
		Files: []trunk.File{
			{Path: gate.Dir + "/" + name + "/gate.toml", Data: blocks[0][1]},
			{Path: gate.Dir + "/" + name + "/compared.toml", Data: blocks[1][1]},
			{Path: gate.Dir + "/" + name + "/plants/bad-import.patch", Data: []byte("diff --git a/src/a b/src/a\n")},
		},
	}
	existing := []gate.Gate{{
		Name:   "public-exports",
		Rule:   "Every exported symbol is listed in the manifest",
		Inputs: []string{"src/**"},
		Blocks: gate.Yes,
	}}
	g, overlaps, problems := gate.ValidateAdd(folder, existing)
	for _, p := range problems {
		t.Error(p)
	}
	if g.Name != name || g.Blocks != gate.Proposed || len(overlaps) != 1 {
		t.Errorf("validated example = (%+v, %d overlaps), want %q proposed with 1 overlap", g, len(overlaps), name)
	}
	compared, cmpProblems := gate.Comparisons(folder, overlaps)
	for _, p := range cmpProblems {
		t.Error(p)
	}
	if len(compared) != 1 || compared[0].Verdict != gate.Compatible {
		t.Errorf("compared = %+v, want 1 compatible verdict", compared)
	}
	text := string(b)
	for _, want := range []string{
		"spindle gate add",
		"spindle gate run",
		"spindle gate prove",
		"spindle gate approve",
		"spindle task approve gate/",
		"spindle gate withdraw",
		"compared.toml",
		"plants/",
		".spindle.toml",
		"[gates]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics/SKILL.md does not mention %q", want)
		}
	}
}

// TestMetricsIsReachable verifies that the metrics skill is invocable and
// linked from using-spindle, writing-tasks, and brainstorming.
func TestMetricsIsReachable(t *testing.T) {
	const name = "metrics"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(string(b), key) {
			t.Errorf("%s/SKILL.md still contains %q", name, key)
		}
	}
	for _, caller := range []string{"using-spindle", "writing-tasks", "brainstorming"} {
		cb, err := os.ReadFile(filepath.Join(caller, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cb), name) {
			t.Errorf("%s/SKILL.md does not link %s", caller, name)
		}
	}
}

func TestSetupSpindleSkill(t *testing.T) {
	const name = "setup-spindle"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(text, key) {
			t.Errorf("%s/SKILL.md contains %q", name, key)
		}
	}
	for _, want := range []string{
		"spindle init",
		"spindle doctor",
		"[gates]",
		"edited",
		"affected",
		"full",
		"[capabilities]",
		"browser",
		"[plugins]",
		"[types.*]",
		"login",
		"payments",
		"migrations",
		"gates",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s/SKILL.md does not mention %q", name, want)
		}
	}
	cb, err := os.ReadFile(filepath.Join("using-spindle", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cb), name) {
		t.Errorf("using-spindle/SKILL.md does not link %s", name)
	}
}

func TestUsingSpindleEmbedded(t *testing.T) {
	got := UsingSpindle()
	if got == "" {
		t.Fatal("UsingSpindle() returned empty string")
	}
	if strings.HasPrefix(got, "---") {
		t.Errorf("UsingSpindle() still has leading front matter delimiter:\n%s", got)
	}
	if strings.Contains(got, "name: using-spindle") {
		t.Errorf("UsingSpindle() still contains front matter metadata:\n%s", got)
	}
	if !strings.HasPrefix(got, "# Using spindle") {
		t.Errorf("UsingSpindle() does not start with heading:\n%s", got)
	}

	// Edge cases for stripFrontMatter.
	for _, tc := range []struct {
		name, in, want string
	}{
		{"crlf front matter", "---\r\nname: demo\r\n---\r\n\r\n# Body\r\n", "# Body"},
		{"no front matter", "\n# Just body\n", "# Just body"},
		{"horizontal rule in body", "---\nname: demo\n---\n\n# Body\n\n---\n\nMore\n", "# Body\n\n---\n\nMore"},
	} {
		if stripped := stripFrontMatter(tc.in); stripped != tc.want {
			t.Errorf("%s: stripFrontMatter = %q, want %q", tc.name, stripped, tc.want)
		}
	}
}
