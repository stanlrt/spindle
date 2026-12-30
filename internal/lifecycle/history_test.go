package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

func TestHistory(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, DefaultLimits(), time.Now)
	if got, next, err := s.History(0); got != nil || next != 0 || err != nil {
		t.Fatalf("without a log: %v, %d, %v", got, next, err)
	}
	apply := func(c Change) {
		t.Helper()
		if _, err := s.Apply("a", c); err != nil {
			t.Fatal(err)
		}
	}
	apply(Input{Event: EventBranchFound, Text: "an old branch"})
	apply(Input{Event: EventIdle}) // dropped
	_, middle, err := s.History(0)
	if err != nil {
		t.Fatal(err)
	}
	if end, err := s.HistoryEnd(); end != middle || err != nil {
		t.Errorf("the end is %d (%v), but History read up to %d", end, err, middle)
	}
	apply(Reply{Text: "go on"})
	apply(Input{Event: EventClosed, Outcome: task.Done})
	path := filepath.Join(dir, logFile)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A crash cut off a line, and another line is still being written.
	if err := os.WriteFile(path, append(whole, "{\"task\":\"a\n{\"at\""...), 0o644); err != nil {
		t.Fatal(err)
	}
	all, next, err := s.History(0)
	if err != nil {
		t.Fatal(err)
	}
	type short struct {
		event    Event
		text     string
		from, to State
	}
	want := []short{
		{EventBranchFound, "an old branch", Planned, Blocked},
		{EventReply, "go on", Blocked, Starting},
		{EventClosed, "", Starting, Done},
	}
	check := func(got []Happening, want []short) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		for i, h := range got {
			if (short{h.Event, h.Text, h.From, h.To}) != want[i] || h.Task != "a" || h.At.IsZero() {
				t.Errorf("entry %d is %+v, want %+v", i, h, want[i])
			}
		}
	}
	check(all, want)
	if next >= int64(len(whole))+20 || next <= int64(len(whole)) {
		t.Errorf("next is %d, but %d bytes were whole lines before the last ones", next, len(whole))
	}
	later, _, err := s.History(middle)
	if err != nil {
		t.Fatal(err)
	}
	check(later, want[1:])
	if err := os.WriteFile(path, whole[:middle], 0o644); err != nil {
		t.Fatal(err)
	}
	fresh, _, err := s.History(next)
	if err != nil {
		t.Fatal(err)
	}
	check(fresh, want[:1])
}

// After a crash between the log and the record, the same step number comes twice.
func TestHistoryLeavesOutAStepThatDidNotHappen(t *testing.T) {
	dir := t.TempDir()
	log := `{"at":"2027-01-01T10:00:00Z","task":"a","step":1,"change":"input","with":{"text":"lost"},"from":"planned","to":"blocked","row":"planned/branch_found"}
{"at":"2027-01-01T10:00:01Z","task":"b","step":1,"change":"input","with":{"text":"other"},"from":"planned","to":"blocked","row":"planned/branch_found"}
{"at":"2027-01-01T10:00:02Z","task":"a","step":1,"change":"input","with":{"text":"kept"},"from":"planned","to":"blocked","row":"planned/branch_found"}
{"at":"2027-01-01T10:00:03Z","task":"a","step":2,"change":"published","with":{"run":1,"ref":"https://pulls.example/1"},"from":"merge_ready","to":"merge_ready"}
`
	if err := os.WriteFile(filepath.Join(dir, logFile), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _, err := Open(dir, DefaultLimits(), time.Now).History(0)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, h := range got {
		texts = append(texts, h.Task+": "+h.Text)
	}
	want := []string{"b: other", "a: kept", "a: its pull request waits for you to merge it: https://pulls.example/1"}
	if len(texts) != 3 || texts[0] != want[0] || texts[1] != want[1] || texts[2] != want[2] {
		t.Errorf("got %q, want %q", texts, want)
	}
}
