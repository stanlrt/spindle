package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
