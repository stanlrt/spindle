package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// specPlan parses a one-task plan whose preamble holds specLine.
func specPlan(t *testing.T, specLine string) *Plan {
	t.Helper()
	src := "# P\n\n**Goal:** g\n" + specLine + "\n```spindle-run\ntype = \"feat\"\nslug = \"demo\"\n```\n\n## Task 1: A\n\n```spindle-task\nid = \"1\"\n```\n"
	p, err := Parse("plan.md", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func writeSpec(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSpec(t *testing.T) {
	const ptr = "**Spec:** `docs/spec.md` (R1-R3)"
	cases := []struct {
		name  string
		line  string // the plan's **Spec:** line; "" for none
		spec  string // spec file body; "-" for no file
		quick bool
		want  []string // substrings of the single problem; nil for pass
	}{
		{"settled", ptr, "# S\n\n## Decisions\n\n- one\n", false, nil},
		{"empty open questions", ptr, "# S\n\n## Open questions\n\nNone.\n\n## Decisions\n\n- d\n", false, nil},
		{"items after open questions", ptr, "# S\n\n## Open questions\n\n## Requirements\n\n- R1\n* R2\n1. R3\n", false, nil},
		{"subheading inside stays open", ptr, "# S\n\n## Open questions\n\n### Later\n\n- q\n", false,
			[]string{"docs/spec.md:7", "## Decisions", "remove the section"}},
		{"dash item", ptr, "# S\n\n## Open questions\n\n- Which port?\n\n## Decisions\n", false,
			[]string{"docs/spec.md:5", "open question", "Answer the questions", "## Decisions", "remove the section"}},
		{"star item", ptr, "# S\n\n## Open questions\ntext\n* Which port?\n", false, []string{"docs/spec.md:5"}},
		{"numbered item", ptr, "# S\n\n## Open questions\n\n1. Which port?\n2. Which host?\n", false, []string{"docs/spec.md:5"}},
		{"heading in fence ignored", ptr, "# S\n\n```\n## Open questions\n- q\n```\n", false, nil},
		{"quick checks a named spec", ptr, "## Open questions\n- q\n", true, []string{"docs/spec.md:2"}},
		{"missing file", ptr, "-", false, []string{"docs/spec.md", "does not exist"}},
		{"path with spaces", "**Spec:** `docs/my spec.md`", "-", false, []string{"docs/my spec.md", "does not exist"}},
		{"no spec quick", "", "-", true, nil},
		{"no spec plan", "", "-", false, []string{"no **Spec:** line", "brainstorming"}},
		{"missing backtick", "**Spec:** `docs/spec.md", "-", false, []string{"plan.md:4", "no backticked path"}},
		{"missing backtick quick", "**Spec:** docs/spec.md", "-", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if c.spec != "-" {
				writeSpec(t, root, "docs/spec.md", c.spec)
			}
			errs := CheckSpec(root, specPlan(t, c.line), c.quick)
			if c.want == nil {
				if len(errs) != 0 {
					t.Fatalf("want pass, got %v", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("want one problem, got %v", errs)
			}
			var pr *Problem
			if p, ok := errs[0].(*Problem); ok {
				pr = p
			}
			if pr == nil {
				t.Fatalf("want *Problem, got %T", errs[0])
			}
			for _, w := range c.want {
				if !strings.Contains(pr.Msg, w) {
					t.Errorf("problem %q lacks %q", pr.Msg, w)
				}
			}
		})
	}
}

// The Open questions heading may carry a count or a colon; a level-one
// heading or a longer word does not open the section.
func TestOpenQuestionHeadingVariants(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      int
	}{
		{"plain", "## Open questions\n- q\n", 2},
		{"count", "## Open questions (2)\n- q\n", 2},
		{"colon", "## Open questions:\n- q\n", 2},
		{"case", "## open QUESTIONS\n- q\n", 2},
		{"longer word", "## Open questionsX\n- q\n", 0},
		{"level one", "# Open questions\n- q\n", 0},
		{"closed by next heading", "## Open questions\n## Decisions\n- q\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openQuestion(tc.src); got != tc.want {
				t.Errorf("openQuestion(%q) = %d, want %d", tc.src, got, tc.want)
			}
		})
	}
}
