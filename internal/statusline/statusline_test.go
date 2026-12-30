package statusline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/status"
)

func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	os.Exit(m.Run())
}

// fakeSessionDir reads {"dir": "..."}: a harness-neutral stand-in.
func fakeSessionDir(b []byte) (string, bool) {
	var v struct{ Dir string }
	if json.Unmarshal(b, &v) != nil || v.Dir == "" {
		return "", false
	}
	return v.Dir, true
}

func lookupOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func runRoot(t *testing.T) string {
	root := t.TempDir()
	snap := status.Snapshot{Schema: status.Schema, Run: "r", Active: true, Phase: "tasks",
		Percent: 40, Running: []string{"task-1/implement"}, Next: []string{}}
	if err := status.Write(root, snap); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestPlainUsesSessionDir(t *testing.T) {
	root := runRoot(t)
	var out bytes.Buffer
	stdin := strings.NewReader(`{"dir":"` + root + `"}`)
	// Colour is on (a terminal, no NO_COLOR). The spinner frame follows the
	// clock, which this package cannot set, so accept any of the four.
	code := Run(context.Background(), nil, stdin, &out, &bytes.Buffer{}, lookupOf(map[string]string{"COLUMNS": "40"}), t.TempDir(), fakeSessionDir)
	if code != 0 || !anySpinnerFrame(out.String(), "\x1b[36m%s\x1b[0m \x1b[36m40%%\x1b[0m \x1b[32m●1\x1b[0m\n") {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

// anySpinnerFrame reports whether got is format with each spinner frame in
// the %s place.
func anySpinnerFrame(got, format string) bool {
	for _, f := range []string{"◐", "◓", "◑", "◒"} {
		if got == fmt.Sprintf(format, f) {
			return true
		}
	}
	return false
}

func TestPlainSilentWhenWrappedOrNoRun(t *testing.T) {
	root := runRoot(t)
	var out bytes.Buffer
	Run(context.Background(), nil, strings.NewReader(""), &out, &bytes.Buffer{}, lookupOf(map[string]string{WrappedEnv: "1"}), root, fakeSessionDir)
	Run(context.Background(), nil, strings.NewReader(""), &out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil)
	if out.Len() != 0 {
		t.Fatalf("out = %q", out.String())
	}
}

func TestWrappedAppendsSegmentLastEntryWins(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell")
	}
	root := runRoot(t)
	home := t.TempDir()
	settings := filepath.Join(home, "settings.json")
	cfg := filepath.Join(home, "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[[statusline.wrapped]]\nsettings = \"" + settings + "\"\ncommand = \"printf old\"\n\n" +
		"[[statusline.wrapped]]\nsettings = \"" + settings + "\"\ncommand = \"printf 'model x\\\\n'\"\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", home)
	var out bytes.Buffer
	code := Run(context.Background(), []string{"--wrapped", "--settings", settings}, strings.NewReader("{}"), &out, &bytes.Buffer{},
		lookupOf(map[string]string{"COLUMNS": "40", "NO_COLOR": "1"}), root, fakeSessionDir)
	if code != 0 || !anySpinnerFrame(out.String(), "model x\x1b[0m %s 40%% ●1\n") {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

func TestWrappedNeedsSettings(t *testing.T) {
	if code := Run(context.Background(), []string{"--wrapped"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil); code != 2 {
		t.Fatalf("code %d", code)
	}
}

func TestSelfCommand(t *testing.T) {
	for _, tc := range []struct {
		cmd, exe, bin, rest string
		ok                  bool
	}{
		{"spindle statusline", "", "spindle", " statusline", true},
		{"/usr/bin/spindle statusline --wrapped --settings /x", "", "/usr/bin/spindle", " statusline --wrapped --settings /x", true},
		{"  ./bin/spindle   statusline", "", "./bin/spindle", "   statusline", true},
		{"'/old/dir/spindle' statusline --wrapped --settings '/s'", "/new/spindle", "/old/dir/spindle", " statusline --wrapped --settings '/s'", true},
		{"'/a b/spindle' statusline", "", "/a b/spindle", " statusline", true},
		{"/a/mytool statusline", "/new/mytool", "/a/mytool", " statusline", true},
		{"/a/mytool statusline", "/new/spindle", "", "", false},
		{"'/a/spindle'statusline", "", "", "", false},
		{"'/a/spindle statusline", "", "", "", false},
		{"printf hi", "", "", "", false},
		{"spindle status --line", "", "", "", false},
		{"my-spindle statusline", "", "", "", false},
		{"node /h/line.js statusline", "", "", "", false},
	} {
		bin, rest, ok := SelfCommand(tc.cmd, tc.exe)
		if bin != tc.bin || rest != tc.rest || ok != tc.ok {
			t.Errorf("SelfCommand(%q, %q) = %q, %q, %v; want %q, %q, %v", tc.cmd, tc.exe, bin, rest, ok, tc.bin, tc.rest, tc.ok)
		}
	}
}

func TestWrappedEnvSetPrintsNothing(t *testing.T) {
	var out bytes.Buffer
	code := Run(context.Background(), []string{"--wrapped", "--settings", "/x"}, strings.NewReader(""), &out, &bytes.Buffer{}, lookupOf(map[string]string{WrappedEnv: "1"}), t.TempDir(), nil)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

func TestStdinReadBounded(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	// "abc" is ready at once; the pipe then blocks forever.
	start := time.Now()
	got := readStdin(io.MultiReader(strings.NewReader("abc"), pr), 100*time.Millisecond)
	if string(got) != "abc" || time.Since(start) > 2*time.Second {
		t.Fatalf("got %q after %s", got, time.Since(start))
	}
}

func TestStdinReadCapped(t *testing.T) {
	got := readStdin(strings.NewReader(strings.Repeat("x", stdinMax+5000)), 2*time.Second)
	if len(got) != stdinMax {
		t.Fatalf("read %d bytes, want %d", len(got), stdinMax)
	}
}

func TestSplitWord(t *testing.T) {
	for _, tc := range []struct {
		s, word, rest string
		ok            bool
	}{
		{"'/a b/x' y", "/a b/x", " y", true},
		{"  /x  y", "/x", "  y", true},
		{"/x", "/x", "", true},
		{"'/x'", "/x", "", true},
		{"'/x", "", "", false},
		{"   ", "", "", false},
	} {
		w, r, ok := SplitWord(tc.s)
		if w != tc.word || r != tc.rest || ok != tc.ok {
			t.Errorf("SplitWord(%q) = %q, %q, %v; want %q, %q, %v", tc.s, w, r, ok, tc.word, tc.rest, tc.ok)
		}
	}
}

func TestFallbackSegment(t *testing.T) {
	var seenDir string
	fb := func(_ context.Context, dir string, _ func(string) (string, bool)) string {
		seenDir = dir
		return "spindle: 2 building · 1 review"
	}

	// No legacy run: fallback renders using sessionDir.
	sessionDir := t.TempDir()
	var out bytes.Buffer
	code := RunWithFallback(context.Background(), nil, strings.NewReader(`{"dir":"`+sessionDir+`"}`),
		&out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), fakeSessionDir, fb)
	if code != 0 || out.String() != "spindle: 2 building · 1 review\n" || seenDir != sessionDir {
		t.Fatalf("fallback: code=%d out=%q seenDir=%q", code, out.String(), seenDir)
	}

	// Legacy run takes precedence over fallback.
	legacyRoot := runRoot(t)
	out.Reset()
	called := false
	code = RunWithFallback(context.Background(), nil, strings.NewReader(`{"dir":"`+legacyRoot+`"}`),
		&out, &bytes.Buffer{}, lookupOf(map[string]string{"COLUMNS": "40", "NO_COLOR": "1"}), t.TempDir(), fakeSessionDir,
		func(_ context.Context, _ string, _ func(string) (string, bool)) string {
			called = true
			return "should-not-run"
		})
	if code != 0 || called || !anySpinnerFrame(out.String(), "%s 40%% ●1\n") {
		t.Fatalf("legacy precedence: code=%d called=%v out=%q", code, called, out.String())
	}

	// Empty fallback prints nothing.
	out.Reset()
	code = RunWithFallback(context.Background(), nil, strings.NewReader(""),
		&out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil,
		func(_ context.Context, _ string, _ func(string) (string, bool)) string { return "" })
	if code != 0 || out.Len() != 0 {
		t.Fatalf("empty fallback: code=%d out=%q", code, out.String())
	}
}

func TestWrapCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell")
	}
	fb := func(_ context.Context, _ string, _ func(string) (string, bool)) string {
		return "spindle: ready"
	}

	// Appends fallback segment to explicit --wrap-command output.
	var out bytes.Buffer
	code := RunWithFallback(context.Background(), []string{"--wrap-command", "printf 'user line\\n'"},
		strings.NewReader("{}"), &out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil, fb)
	if code != 0 || out.String() != "user line\x1b[0m spindle: ready\n" {
		t.Fatalf("wrap-command with segment: code=%d out=%q", code, out.String())
	}

	// Passes through wrapped output unchanged when no spindle segment exists.
	out.Reset()
	code = RunWithFallback(context.Background(), []string{"--wrap-command", "printf 'user only\\n'"},
		strings.NewReader("{}"), &out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil, nil)
	if code != 0 || out.String() != "user only\n" {
		t.Fatalf("wrap-command without segment: code=%d out=%q", code, out.String())
	}

	// Recursive spindle statusline command shows segment alone.
	out.Reset()
	code = RunWithFallback(context.Background(), []string{"--wrap-command", "spindle statusline"},
		strings.NewReader("{}"), &out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil, fb)
	if code != 0 || out.String() != "spindle: ready\n" {
		t.Fatalf("recursive wrap-command: code=%d out=%q", code, out.String())
	}

	// --wrapped and --wrap-command are mutually exclusive.
	code = RunWithFallback(context.Background(), []string{"--wrapped", "--settings", "/abs/s.json", "--wrap-command", "echo hi"},
		strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil, nil)
	if code != 2 {
		t.Fatalf("mutually exclusive flags: code=%d, want 2", code)
	}
}
