package doctor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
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
	// Schema 9 is newer than this binary's, so the message names the writer's
	// version (state.SchemaError); the test expected the older-schema text.
	if code != 1 || !strings.Contains(out.String(), "warn: run 20261214-000000-x was last written by a newer spindle (schema 9)") {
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

func TestUnknownExeWarns(t *testing.T) {
	var out bytes.Buffer
	if code := Run(Env{}, &out); code != 1 || out.String() != "warn: spindle executable path unknown\n" {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func TestRunReadable(t *testing.T) {
	repo := t.TempDir()
	if _, err := state.NewRun(repo, &state.RunState{ID: "20261214-000000-x"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out); code != 0 || !strings.Contains(out.String(), "ok: run 20261214-000000-x readable\n") {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func TestRepoWithoutRun(t *testing.T) {
	setUserConfig(t, "")
	var out bytes.Buffer
	// Past the executable line, only the disk line follows: no run line.
	want := regexp.MustCompile(`^ok: spindle /opt/spindle\nok: disk (check unsupported|/\S* has \d+ MiB free, floor 2048 MiB \(default\))\n$`)
	if code := Run(Env{RepoRoot: t.TempDir(), Exe: "/opt/spindle"}, &out); code != 0 || !want.MatchString(out.String()) {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func TestUsageListsFixes(t *testing.T) {
	fixes := []Fix{{Name: "one", Summary: "does one", Run: func(io.Writer) error { return nil }}}
	var out, errb bytes.Buffer
	if code := DoctorCommand(nil, fixes).Run(context.Background(), []string{"--fix"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "usage: spindle doctor [--fix NAME]") || !strings.Contains(errb.String(), "  one  does one\n") {
		t.Fatalf("code %d stderr %q", code, errb.String())
	}
	errb.Reset()
	if code := DoctorCommand(nil, nil).Run(context.Background(), []string{"--fix", "x"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "no fixes available") || strings.Contains(errb.String(), "fixes:") {
		t.Fatalf("no fixes: code %d stderr %q", code, errb.String())
	}
}

// setUserConfig points the user config at a temporary file holding content;
// empty content writes no file. It returns the file path.
func setUserConfig(t *testing.T, content string) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	path := filepath.Join(xdg, "spindle", "config.toml")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func skipUnsupportedDisk(t *testing.T) {
	t.Helper()
	if _, _, err := jobs.FreeDisk(t.TempDir()); errors.Is(err, jobs.ErrDiskUnsupported) {
		t.Skip("disk check unsupported on this OS")
	}
}

func TestDiskFindingDefaultFloor(t *testing.T) {
	skipUnsupportedDisk(t)
	setUserConfig(t, "")
	var out bytes.Buffer
	Run(Env{RepoRoot: t.TempDir(), Exe: "/opt/spindle"}, &out)
	if !regexp.MustCompile(`(?m)^(ok|warn): disk /\S* has \d+ MiB free, floor 2048 MiB \(default\)`).MatchString(out.String()) {
		t.Fatalf("no default-floor disk line:\n%s", out.String())
	}
}

func TestDiskFindingUserFloor(t *testing.T) {
	skipUnsupportedDisk(t)
	path := setUserConfig(t, "[machine]\nmin_free_disk_mb = 1073741824\n")
	var out bytes.Buffer
	code := Run(Env{RepoRoot: t.TempDir(), Exe: "/opt/spindle"}, &out)
	want := "floor 1073741824 MiB (set in " + path + "): below the floor"
	if code != 1 || !strings.Contains(out.String(), "warn: disk ") || !strings.Contains(out.String(), want) {
		t.Fatalf("code %d, want a below-floor warning with %q:\n%s", code, want, out.String())
	}
}

func TestDiskFindingBadConfigWarns(t *testing.T) {
	setUserConfig(t, "[machine]\nmin_free_disk_mb = 0\n")
	var out bytes.Buffer
	if code := Run(Env{RepoRoot: t.TempDir(), Exe: "/opt/spindle"}, &out); code != 1 || !strings.Contains(out.String(), "warn: disk: ") || !strings.Contains(out.String(), "must be positive") {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}
