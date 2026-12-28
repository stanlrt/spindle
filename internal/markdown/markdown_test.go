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
