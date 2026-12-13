package ask

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/termwidth"
)

func TestRenderNoTrailingSpacesAndCellWidth(t *testing.T) {
	q := &Question{ID: "q", Question: "第一段\n\n" + strings.Repeat("日本語 ", 30)}
	for _, w := range []int{30, 50} {
		for _, line := range strings.Split(Render(q, w), "\n") {
			if line != strings.TrimRight(line, " ") {
				t.Errorf("trailing space: %q", line)
			}
			if n := termwidth.Width(line); n > w {
				t.Errorf("width %d: line takes %d cells: %q", w, n, line)
			}
		}
	}
}

func TestRenderLongLabelKeepsRoom(t *testing.T) {
	q := &Question{ID: strings.Repeat("long-id-", 4), Question: strings.Repeat("word ", 20)}
	out := Render(q, 50)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n")[1:] {
		if strings.HasPrefix(line, strings.Repeat(" ", 20)) {
			t.Errorf("continuation squeezed under a long label: %q", line)
		}
	}
}

func TestAnswerAcceptKey(t *testing.T) {
	a, err := ParseAnswerFile("testdata/answer-accept.md")
	if err != nil || !a.Accept {
		t.Fatalf("answer %+v err %v", a, err)
	}
}
