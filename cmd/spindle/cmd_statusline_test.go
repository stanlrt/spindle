package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/statusline"
	"github.com/stanlrt/spindle/internal/taskcli"
	"github.com/stanlrt/spindle/internal/testutil"
)

var cmdStatuslineANSIRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func TestStatuslineTaskGraphIntegration(t *testing.T) {
	lookupOf := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	noColor := lookupOf(map[string]string{"NO_COLOR": "1"})

	// Plain git repo without .spindle.toml -> silent.
	plain := t.TempDir()
	testutil.RunGit(t, plain, "init", "-q", "-b", "main")
	var out bytes.Buffer
	code := statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, noColor, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("plain repo: code=%d out=%q", code, out.String())
	}

	// Add .spindle.toml + bare origin remote -> rich idle line ("○ spindle ready\n"), colored by default.
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")
	testutil.RunGit(t, plain, "config", "user.name", "Test User")
	testutil.RunGit(t, plain, "config", "user.email", "test@example.com")
	testutil.RunGit(t, plain, "config", "commit.gpgsign", "false")
	testutil.RunGit(t, plain, "remote", "add", "origin", remote)
	if err := os.WriteFile(filepath.Join(plain, ".spindle.toml"), []byte("[profiles.big]\nharness = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, plain, "add", ".spindle.toml")
	testutil.RunGit(t, plain, "commit", "-q", "-m", "init spindle control")
	testutil.RunGit(t, plain, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, plain, "remote", "set-head", "origin", "--auto")
	out.Reset()
	code = statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || !strings.Contains(out.String(), "\x1b[") || cmdStatuslineANSIRe.ReplaceAllString(out.String(), "") != "○ spindle ready\n" {
		t.Fatalf("spindle repo idle (color): code=%d out=%q", code, out.String())
	}

	// NO_COLOR disables ANSI codes.
	out.Reset()
	code = statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, noColor, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || out.String() != "○ spindle ready\n" {
		t.Fatalf("spindle repo idle (no color): code=%d out=%q", code, out.String())
	}

	// Add active local task records -> rich progress bar, glyphs, and focus task.
	tasksDir := filepath.Join(plain, ".git", "spindle", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []lifecycle.Record{
		{Schema: 1, Task: "a", State: lifecycle.Building},
		{Schema: 1, Task: "b", State: lifecycle.MergeReady},
	} {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tasksDir, rec.Task+".json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	code = statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, noColor, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	gotLine := strings.TrimSuffix(out.String(), "\n")
	if code != 0 || !strings.HasSuffix(gotLine, " spindle ▰▰▰▱▱ 65% · ●✓ · → a") {
		t.Fatalf("spindle repo active: code=%d out=%q", code, out.String())
	}

	// Narrow width switches to compact counts with no bar.
	out.Reset()
	code = statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, lookupOf(map[string]string{"COLUMNS": "60", "NO_COLOR": "1"}), t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	gotNarrow := strings.TrimSuffix(out.String(), "\n")
	if code != 0 || !strings.HasSuffix(gotNarrow, " 65% ●1 ✓1") {
		t.Fatalf("spindle repo narrow: code=%d out=%q", code, out.String())
	}

	// End-to-end --wrap-command appends rich colored statusline cleanly after \x1b[0m\n.
	if runtime.GOOS != "windows" {
		out.Reset()
		code = statusline.RunWithFallback(
			context.Background(),
			[]string{"--wrap-command", "printf 'user line\\n'"},
			strings.NewReader(`{"cwd":"`+plain+`"}`),
			&out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment,
		)
		if code != 0 {
			t.Fatalf("wrap-command: code=%d out=%q", code, out.String())
		}
		const prefix = "user line\x1b[0m\n"
		if !strings.HasPrefix(out.String(), prefix) {
			t.Fatalf("wrap-command missing reset+newline prefix: %q", out.String())
		}
		segLine := strings.TrimPrefix(out.String(), prefix)
		if !strings.Contains(segLine, "\x1b[") || !strings.HasSuffix(segLine, "\n") {
			t.Fatalf("wrap-command segment should be colored and newline-terminated: %q", segLine)
		}
		plainSeg := strings.TrimSuffix(cmdStatuslineANSIRe.ReplaceAllString(segLine, ""), "\n")
		if !strings.HasSuffix(plainSeg, " spindle ▰▰▰▱▱ 65% · ●✓ · → a") {
			t.Fatalf("wrap-command plain segment got %q", plainSeg)
		}
	}
}
