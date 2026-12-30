package taskstatus

import (
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/termwidth"
)

func TestClosedSanitizesAndWraps(t *testing.T) {
	c := task.Closing{
		Date:    time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
		ID:      "export",
		Outcome: task.Done,
		Title:   "Title with \x1b[31mred\x1b[0m and \u202ebidi and enough words to wrap cleanly on a narrow screen",
	}
	got := Closed(44, c.ID, c, nil)
	if strings.ContainsAny(got, "\x1b\u202e") {
		t.Errorf("unsanitized control/BiDi in Closed:\n%q", got)
	}
	if !strings.Contains(got, "export was closed as done on 2026-12-30") {
		t.Errorf("missing closing summary:\n%s", got)
	}
	for line := range strings.Lines(got) {
		line = strings.TrimSuffix(line, "\n")
		if w := termwidth.Width(line); w > 44 {
			t.Errorf("line wider than 44 cells (%d): %q", w, line)
		}
	}
}

func TestClosedProblemShowsUpdateGuidance(t *testing.T) {
	f := task.ClosedFile{
		ID:   "export",
		Data: []byte("2026-12-30\texport\tapproved\t-\t-\tExport CSV\n"),
	}
	_, err := f.Closings()
	if err == nil {
		t.Fatal("expected problem for newer outcome")
	}
	got := Closed(60, "export", task.Closing{}, err)
	if !strings.Contains(got, "cannot be read") || !strings.Contains(got, "update spindle") || !strings.Contains(got, "> ") {
		t.Errorf("Closed with problem:\n%s", got)
	}
}
