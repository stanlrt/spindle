package skills

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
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

// TestWritingTasksIsNotReachable holds until spindle has the commands that the
// skill names. The change that adds them links the skill and deletes this test.
func TestWritingTasksIsNotReachable(t *testing.T) {
	const name = "writing-tasks"
	paths, err := filepath.Glob("*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(path) != name {
			if strings.Contains(string(b), name) {
				t.Errorf("%s links %s", path, name)
			}
			continue
		}
		// A harness finds every skill in this folder, also without a link.
		for _, key := range []string{"disable-model-invocation: true\n", "user-invocable: false\n"} {
			if !strings.Contains(string(b), key) {
				t.Errorf("front matter lacks %q", key)
			}
		}
	}
}
