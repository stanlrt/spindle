package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// TestStartRefusesUnreadableRun checks that start refuses, with and without
// --new, an active run whose state or current-run pointer cannot be read, and
// leaves both files untouched.
func TestStartRefusesUnreadableRun(t *testing.T) {
	cases := []struct {
		name string
		// spoil breaks the started run and returns the file it changed and
		// the text the error must hold.
		spoil func(e *env, st *state.Store) (file, want string)
		check func(t *testing.T, err error)
	}{
		{"other schema", func(e *env, st *state.Store) (string, string) {
			path := filepath.Join(st.Dir, "state.json")
			b, err := os.ReadFile(path)
			if err != nil {
				e.t.Fatal(err)
			}
			s := strings.Replace(string(b), `"schema": 2`, `"schema": 3`, 1)
			if s == string(b) {
				e.t.Fatalf("state.json lacks schema 2:\n%s", b)
			}
			e.write(strings.TrimPrefix(path, e.root+"/"), s)
			return path, path
		}, func(t *testing.T, err error) {
			var se *state.SchemaError
			if !errors.As(err, &se) || se.Got != 3 {
				t.Fatalf("err = %v, want SchemaError{Got: 3}", err)
			}
			if !strings.Contains(err.Error(), "was last written by") || !strings.Contains(err.Error(), "(schema 3); use that version or later") {
				t.Fatalf("err = %v, want the newer-schema message", err)
			}
		}},
		{"garbage state", func(e *env, st *state.Store) (string, string) {
			path := filepath.Join(st.Dir, "state.json")
			e.write(strings.TrimPrefix(path, e.root+"/"), "{not json")
			return path, path
		}, nil},
		{"garbled pointer", func(e *env, st *state.Store) (string, string) {
			rel := filepath.Join(workspace.Dir, workspace.CurrentFile)
			e.write(rel, "../elsewhere\n")
			return filepath.Join(e.root, rel), filepath.Join(e.root, rel)
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			plan := e.quickPlan()
			st, err := e.start(plan, true, false)
			if err != nil {
				t.Fatal(err)
			}
			file, want := c.spoil(e, st)
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, replace := range []bool{false, true} {
				_, err := e.start(plan, true, replace)
				if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "repair") {
					t.Fatalf("replace=%v: err = %v, want it to name %s and the recovery", replace, err, want)
				}
				if c.check != nil {
					c.check(t, err)
				}
				if got, err := os.ReadFile(file); err != nil || string(got) != string(before) {
					t.Fatalf("replace=%v: %s changed (%v):\n%s", replace, file, err, got)
				}
				runs, err := os.ReadDir(filepath.Dir(st.Dir))
				if err != nil || len(runs) != 1 {
					t.Fatalf("replace=%v: runs %v %v, want only the old run", replace, runs, err)
				}
			}
		})
	}
}

// TestStartStalePointerIsNoRun checks that a current-run pointer to a run
// directory that no longer exists counts as no run.
func TestStartStalePointerIsNoRun(t *testing.T) {
	e := newEnv(t)
	plan := e.quickPlan()
	st, err := e.start(plan, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(st.Dir); err != nil {
		t.Fatal(err)
	}
	st2, err := e.start(plan, true, false)
	if err != nil {
		t.Fatalf("start over a stale pointer: %v", err)
	}
	if st2.Dir == st.Dir {
		t.Fatalf("new run reused the old dir %s", st.Dir)
	}
}
