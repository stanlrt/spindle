package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveWritesSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"schema": 1`) {
		t.Fatalf("state.json lacks schema 1:\n%s", b)
	}
}

func TestLoadAbsentSchemaIsCurrent(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rs.Schema != 1 {
		t.Fatalf("Schema = %d, want 1", rs.Schema)
	}
}

func TestLoadRefusesUnknownSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"schema":2,"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Load()
	var se *SchemaError
	if !errors.As(err, &se) || se.Got != 2 || se.Want != Schema {
		t.Fatalf("err = %v, want SchemaError{Got: 2}", err)
	}
	want := "run 20261214-000000-x uses state schema 2; this spindle reads schema 1: finish or abandon the run with the spindle binary that started it"
	if err.Error() != want {
		t.Fatalf("message = %q", err.Error())
	}
	if err := s.Update(func(*RunState) error { return nil }); !errors.As(err, &se) {
		t.Fatalf("Update err = %v, want SchemaError", err)
	}
}

func TestRunOfJobsDir(t *testing.T) {
	root := t.TempDir()
	s := Open(root, "20261214-000000-x")
	gotRoot, id, ok := RunOfJobsDir(s.JobsDir())
	if !ok || id != "20261214-000000-x" || gotRoot != s.Root {
		t.Fatalf("got %q %q %v", gotRoot, id, ok)
	}
	for _, d := range []string{filepath.Join(root, "jobs"), filepath.Join(root, "x", "y", "runs", "bad id", "jobs"),
		filepath.Join(root, ".spindle", "runs", `a\b`, "jobs"), ""} {
		if _, _, ok := RunOfJobsDir(d); ok {
			t.Errorf("%q accepted", d)
		}
	}
}
