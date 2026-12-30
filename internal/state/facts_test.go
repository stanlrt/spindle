package state

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFactsRoundTrip(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-facts"))
	if err != nil {
		t.Fatal(err)
	}
	in, out, tot := 10, 20, 30
	want := StepFacts{AgentID: "a1", InputTokens: &in, OutputTokens: &out, Tokens: &tot}
	for _, step := range []string{"task-1/implement", "task-1.2/review@2", "plan-review"} {
		if err := s.WriteFacts(step, want); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.ReadFacts(step)
		if err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v %v %v", step, got, ok, err)
		}
		if _, err := os.Stat(s.FactsPath(step)); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := s.FactsPath("task-1/implement"), filepath.Join(s.Dir, "facts", "task-1__implement.json"); got != want {
		t.Fatalf("path %s, want %s", got, want)
	}
	// Nil counts stay nil.
	if err := s.WriteFacts("x", StepFacts{AgentID: "b"}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.ReadFacts("x")
	if got.Tokens != nil || got.AgentID != "b" {
		t.Fatalf("got %+v", got)
	}
}

func TestFactsMissing(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-nofacts"))
	if err != nil {
		t.Fatal(err)
	}
	f, ok, err := s.ReadFacts("task-1/implement")
	if ok || err != nil || !reflect.DeepEqual(f, StepFacts{}) {
		t.Fatalf("got %+v %v %v", f, ok, err)
	}
}

func TestOldStateLoadsWithoutKept(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-kept"))
	if err != nil {
		t.Fatal(err)
	}
	// A state file written before Kept existed has no "kept" key.
	if err := s.Update(func(rs *RunState) error {
		rs.Items["1"] = &ItemState{Tier: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(s.File())
	if strings.Contains(string(b), `"kept"`) {
		t.Fatal("empty Kept must be omitted")
	}
	rs, err := s.Load()
	if err != nil || rs.Items["1"].Kept != nil {
		t.Fatalf("%+v %v", rs, err)
	}
	if err := s.Update(func(rs *RunState) error {
		rs.Items["1"].Kept = []string{"a.go"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rs, err = s.Load()
	if err != nil || !reflect.DeepEqual(rs.Items["1"].Kept, []string{"a.go"}) {
		t.Fatalf("%+v %v", rs, err)
	}
}

func TestRemoveFacts(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-rmfacts"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFacts("task-1/implement", StepFacts{AgentID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveFacts("task-1/implement"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReadFacts("task-1/implement"); ok || err != nil {
		t.Fatalf("facts survive removal: ok %v err %v", ok, err)
	}
	// Removing again, or a step with no facts, is not an error.
	if err := s.RemoveFacts("task-1/implement"); err != nil {
		t.Fatalf("second removal: %v", err)
	}
}
