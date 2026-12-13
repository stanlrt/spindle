package doctor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/state"
)

func TestCoreAndCheckFindings(t *testing.T) {
	var out bytes.Buffer
	check := func(string) []Finding { return []Finding{{Text: "adapter fine"}, {Warn: true, Text: "adapter warns"}} }
	code := Run(Env{Exe: "/opt/spindle"}, &out, check)
	want := "ok: spindle /opt/spindle\nok: adapter fine\nwarn: adapter warns\n"
	if code != 1 || out.String() != want {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	out.Reset()
	if code := Run(Env{Exe: "/opt/spindle"}, &out); code != 0 {
		t.Fatalf("no checks: code %d", code)
	}
}

func TestSchemaMismatchWarns(t *testing.T) {
	repo := t.TempDir()
	s, err := state.NewRun(repo, &state.RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "state.json"), []byte(`{"schema":9,"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out)
	if code != 1 || !strings.Contains(out.String(), "warn: run 20261214-000000-x uses state schema 9") {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func TestFixFlag(t *testing.T) {
	ran := false
	fixes := []Fix{
		{Name: "ok-fix", Summary: "s", Run: func(io.Writer) error { ran = true; return nil }},
		{Name: "bad-fix", Summary: "s", Run: func(io.Writer) error { return errors.New("boom") }},
	}
	c := DoctorCommand(nil, fixes)
	var out, errb bytes.Buffer
	if code := c.Run(context.Background(), []string{"--fix", "ok-fix"}, &out, &errb); code != 0 || !ran {
		t.Fatalf("ok-fix: code %d ran %v", code, ran)
	}
	if code := c.Run(context.Background(), []string{"--fix", "bad-fix"}, &out, &errb); code != 1 {
		t.Fatalf("bad-fix: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"--fix", "nope"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "ok-fix") {
		t.Fatalf("unknown fix: code %d stderr %q", code, errb.String())
	}
}
