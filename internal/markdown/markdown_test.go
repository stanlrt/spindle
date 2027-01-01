package markdown

import "testing"

func TestOpenQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      int
	}{
		{"dash item", "# S\n\n## Open questions\n\n- Which port?\n", 5},
		{"star item", "## Open questions\n* q\n", 2},
		{"numbered item", "## Open questions\n1. q\n", 2},
		{"carriage returns", "## Open questions\r\n- q\r\n", 2},
		{"under a subheading", "## Open questions\n### Later\n- q\n", 3},
		{"no item", "## Open questions\n\nNone.\n", 0},
		{"item in another section", "## Open questions\n## Decisions\n- d\n", 0},
		{"no section", "- a\n", 0},
		{"section inside a fence", "```\n## Open questions\n- q\n```\n", 0},
		{"item inside a fence", "## Open questions\n~~~\n- q\n~~~\n", 0},
		{"empty", "", 0},

		{"plus item", "## Open questions\n+ q\n", 2},
		{"numbered item with a bracket", "## Open questions\n1) q\n", 2},
		{"indented item", "## Open questions\n - q\n", 2},
		{"item indented by three", "## Open questions\n   - q\n", 2},
		{"tab after the marker", "## Open questions\n-\tq\n", 2},
		{"code indented by four", "## Open questions\n\n    - q\n", 0},
		{"no space after the marker", "## Open questions\n-q\n1.5 q\n", 0},

		{"count", "## Open questions (2)\n- q\n", 2},
		{"colon", "## Open questions:\n- q\n", 2},
		{"other case", "## open QUESTIONS\n- q\n", 2},
		{"indented heading", "   ## Open questions\n- q\n", 2},
		{"tab in the heading", "##\tOpen questions\t(2)\n- q\n", 2},
		{"heading indented by four", "    ## Open questions\n- q\n", 0},
		{"longer word", "## Open questionsX\n- q\n", 0},
		{"level one", "# Open questions\n- q\n", 0},
		{"level three", "### Open questions\n- q\n", 0},
		{"closed by an indented heading", "## Open questions\n ## Decisions\n- d\n", 0},
		{"closed by a heading with a tab", "## Open questions\n#\tNotes\n- d\n", 0},
		{"not closed by a tag", "## Open questions\n#1 of 2\n- q\n", 3},
	} {
		if got := OpenQuestion(tc.src); got != tc.want {
			t.Errorf("%s: OpenQuestion(%q) = %d, want %d", tc.name, tc.src, got, tc.want)
		}
	}
}

func TestFences(t *testing.T) {
	for _, tc := range []struct{ line, marker, info string }{
		{"```go", "```", "go"},
		{"~~~~", "~~~~", ""},
		{"``` a`b", "", ""},
		{"``", "", ""},
	} {
		if marker, info := FenceOpen(tc.line); marker != tc.marker || info != tc.info {
			t.Errorf("FenceOpen(%q) = %q, %q; want %q, %q", tc.line, marker, info, tc.marker, tc.info)
		}
	}
	for _, tc := range []struct {
		line, marker string
		want         bool
	}{
		{"```", "```", true},
		{"````  ", "```", true},
		{"```\r", "```", true},
		{"~~~ \t\r", "~~~", true},
		{"``", "```", false},
		{"~~~", "```", false},
		{"```go", "```", false},
	} {
		if got := FenceCloses(tc.line, tc.marker); got != tc.want {
			t.Errorf("FenceCloses(%q, %q) = %v, want %v", tc.line, tc.marker, got, tc.want)
		}
	}
}

func TestHasDecisions(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      bool
	}{
		{"standard", "# Spec\n\n## Decisions\n\n- Use JSON.\n", true},
		{"lowercase", "## decisions\n- ok\n", true},
		{"with colon", "  ## Decisions:\n- ok\n", true},
		{"with count", "## Decisions (3)\n- ok\n", true},
		{"missing", "# Spec\n\n## Context\n\nHello.\n", false},
		{"level 1", "# Decisions\n", false},
		{"level 3", "### Decisions\n", false},
		{"inside backtick fence", "# Spec\n```markdown\n## Decisions\n```\n", false},
		{"inside tilde fence", "# Spec\n~~~\n## Decisions\n~~~\n", false},
		{"after fence", "```\ncode\n```\n## Decisions\n- ok\n", true},
	} {
		if got := HasDecisions(tc.src); got != tc.want {
			t.Errorf("%s: HasDecisions = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestUnresolvedMarker(t *testing.T) {
	for _, tc := range []struct {
		name, src  string
		wantLine   int
		wantMarker string
	}{
		{"clean prose with todo word", "# Todo app\n\nManage todos and todo-list items.\n\n## Decisions\n- Keep my_todo_id stable.\n", 0, ""},
		{"open questions heading with none", "## Open questions\n\nNone.\n\n## Decisions\n- Done.\n", 0, ""},
		{"markers inside fenced block", "# Spec\n```\nTBD\nTODO: fix\nFIXME: broken\nOPEN QUESTION: what?\n???\n```\n## Decisions\n- Done.\n", 0, ""},
		{"markers inside inline code", "# Spec\n\nReject `TODO:`, `FIXME:`, `TBD`, `OPEN QUESTION`, and `???` tokens.\n\n## Decisions\n- Done.\n", 0, ""},
		{"standalone TBD", "# Spec\n\nPort is TBD.\n", 3, "TBD"},
		{"case-insensitive tbd", "# Spec\n\n(tbd)\n", 3, "tbd"},
		{"open question prose", "# Spec\n\nOPEN QUESTION: which schema?\n", 3, "OPEN QUESTION"},
		{"todo colon", "# Spec\n\nTODO: pick timeout\n", 3, "TODO:"},
		{"fixme colon", "# Spec\n\nFIXME: clarify behavior\n", 3, "FIXME:"},
		{"triple question marks", "# Spec\n\nTimeout: ???\n", 3, "???"},
		{"parenthesized triple question marks", "# Spec\n\nValue (???)\n", 3, "???"},
	} {
		line, marker := UnresolvedMarker(tc.src)
		if line != tc.wantLine || marker != tc.wantMarker {
			t.Errorf("%s: UnresolvedMarker = (%d, %q), want (%d, %q)", tc.name, line, marker, tc.wantLine, tc.wantMarker)
		}
	}
}

func TestReferencedSpindlePaths(t *testing.T) {
	src := `# Spec

See [mockup](docs/spindle/ui-redesign/mocks/home.html#top) and [design](./docs/spindle/ui-redesign/spec.md "Design").
Also inspect ` + "`docs/spindle/ui-redesign/mocks/mobile.html`" + `, ` + "`docs\\spindle\\ui-redesign\\mocks\\v1..v2.html`" + `, and duplicate ` + "`docs/spindle/ui-redesign/mocks/home.html`" + `.
Ignore URLs [web](https://example.com/docs/spindle/x.html), traversal ` + "`docs/spindle/../../etc/passwd`" + `, globs ` + "`docs/spindle/tasks/**`" + `,
ellipsis ` + "`docs/spindle/.../mocks/`" + `, and directories ` + "`docs/spindle/ui-redesign/mocks/`" + `.

` + "```markdown\n[ignored](docs/spindle/in-fence/mock.html)\n`docs/spindle/in-fence/other.md`\n```" + `
`
	got := ReferencedSpindlePaths(src)
	want := []string{
		"docs/spindle/ui-redesign/mocks/home.html",
		"docs/spindle/ui-redesign/spec.md",
		"docs/spindle/ui-redesign/mocks/mobile.html",
		"docs/spindle/ui-redesign/mocks/v1..v2.html",
	}
	if len(got) != len(want) {
		t.Fatalf("ReferencedSpindlePaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ReferencedSpindlePaths[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
