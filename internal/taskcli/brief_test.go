package taskcli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/claude"
	"github.com/stanlrt/spindle/internal/testutil"
)

func writeBriefFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runBrief(t *testing.T, now time.Time, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	clk := time.Now
	if !now.IsZero() {
		clk = func() time.Time { return now }
	}
	cmd := Brief(func() dispatch.Options {
		return dispatch.Options{
			Harnesses: map[string]session.Harness{claude.Name: claude.New()},
			Executors: map[string]func(dispatch.Profile) executor.Executor{
				"big": func(p dispatch.Profile) executor.Executor {
					return big.Executor{Model: p.Model, Permission: p.Permission}
				},
			},
			Now:    clk,
			Limits: dispatch.DefaultLimits(),
		}
	})
	code = cmd.Run(context.Background(), args, &out, &errs)
	return code, out.String(), errs.String()
}

func TestBriefHelp(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, flag := range []string{"--help", "-h"} {
		code, stdout, stderr := runBrief(t, time.Time{}, flag)
		if code != 0 {
			t.Fatalf("%s: exit %d, stderr=%q", flag, code, stderr)
		}
		if !strings.Contains(stdout, "--since") {
			t.Errorf("%s: stdout missing --since: %q", flag, stdout)
		}
	}
}

func TestBriefInvalidArgs(t *testing.T) {
	t.Chdir(t.TempDir())
	cases := [][]string{
		{"--since", "not-a-duration"},
		{"--since", "-1h"},
		{"--since", ""},
		{"--unknown"},
		{"extra-arg"},
	}
	for _, args := range cases {
		code, _, stderr := runBrief(t, time.Time{}, args...)
		if code != 2 {
			t.Errorf("args %v: got exit %d, want 2 (stderr=%q)", args, code, stderr)
		}
		if !strings.Contains(stderr, "usage:") || !strings.Contains(stderr, "--since") {
			t.Errorf("args %v: stderr missing usage: %q", args, stderr)
		}
	}
}

func TestBriefNonGitAndEmptyRepos(t *testing.T) {
	t.Run("not a git repo", func(t *testing.T) {
		t.Chdir(t.TempDir())
		code, stdout, stderr := runBrief(t, time.Time{})
		if code != 0 {
			t.Fatalf("exit %d, stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "spindle: idle") {
			t.Errorf("unexpected stdout: %q", stdout)
		}
	})

	t.Run("git repo without spindle config", func(t *testing.T) {
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-b", "main")
		writeBriefFile(t, filepath.Join(dir, "README.md"), "hello\n")
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-m", "init")

		t.Chdir(dir)
		code, stdout, stderr := runBrief(t, time.Time{})
		if code != 0 {
			t.Fatalf("exit %d, stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "spindle: idle") {
			t.Errorf("unexpected stdout: %q", stdout)
		}
	})

	t.Run("spindle repo with zero tasks", func(t *testing.T) {
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-b", "main")
		writeBriefFile(t, filepath.Join(dir, ".spindle.toml"), "merge = \"ask\"\n")
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-m", "init")

		t.Chdir(dir)
		code, stdout, stderr := runBrief(t, time.Time{})
		if code != 0 {
			t.Fatalf("exit %d, stderr=%q", code, stderr)
		}
		if strings.TrimSpace(stdout) != "spindle: idle (0 open tasks)" {
			t.Errorf("got %q, want %q", strings.TrimSpace(stdout), "spindle: idle (0 open tasks)")
		}
	})
}

func TestBriefWithTasksAndSince(t *testing.T) {
	now := time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC)

	// Set up bare origin + local clone so dispatch.Repo.Board reads origin/main cleanly.
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-b", "main")

	work := t.TempDir()
	testutil.RunGit(t, work, "clone", bare, ".")

	writeBriefFile(t, filepath.Join(work, ".spindle.toml"), "merge = \"ask\"\n")
	// Open task
	taskDir := filepath.Join(work, "docs/spindle/tasks/feature-a")
	writeBriefFile(t, filepath.Join(taskDir, "task.toml"), `
title = "Build feature A"
touches = ["src/a/**"]
[[accept]]
rule = "tests pass"
check = "true"
deliverable = true
`)
	writeBriefFile(t, filepath.Join(taskDir, "spec.md"), "# Feature A\n")

	// Closed tasks: one recent (2027-01-08) and one old (2027-01-01)
	blob := strings.Repeat("a", 40)
	closedDir := filepath.Join(work, "docs/spindle/closed")
	writeBriefFile(t, filepath.Join(closedDir, "recent-task.tsv"),
		"2027-01-08\trecent-task\tdone\t"+blob+"\t"+blob+"\tRecent task\n")
	writeBriefFile(t, filepath.Join(closedDir, "old-task.tsv"),
		"2027-01-01\told-task\tdone\t"+blob+"\t"+blob+"\tOld task\n")

	testutil.RunGit(t, work, "add", ".")
	testutil.RunGit(t, work, "commit", "-m", "seed tasks")
	testutil.RunGit(t, work, "push", "-u", "origin", "main")
	testutil.RunGit(t, work, "remote", "set-head", "origin", "main")

	// Add a blocked lifecycle record in the store to verify blockers reporting via CLI.
	writeTaskRecordFull(t, work, lifecycle.Record{
		Schema:    1,
		Task:      "feature-a",
		State:     lifecycle.Blocked,
		Reason:    "waiting for schema decision",
		BlockedIn: lifecycle.Building,
		BlockedBy: lifecycle.EventBlock,
	})

	t.Chdir(work)

	// 1. Default brief (no --since): shows both closed tasks and the blocked open task.
	code, stdout, stderr := runBrief(t, now)
	if code != 0 {
		t.Fatalf("default brief failed: exit %d, stderr=%q", code, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) > 7 {
		t.Errorf("got %d lines (> 7):\n%s", len(lines), stdout)
	}
	if !strings.Contains(stdout, "recent-task") || !strings.Contains(stdout, "old-task") {
		t.Errorf("default brief missing closed tasks:\n%s", stdout)
	}
	if !strings.Contains(stdout, "blockers: feature-a: waiting for schema decision") {
		t.Errorf("default brief missing blocker:\n%s", stdout)
	}

	// 2. Duration --since 2h: excludes 2027-01-01 old-task, keeps 2027-01-08 recent-task.
	code, stdout, stderr = runBrief(t, now, "--since", "2h")
	if code != 0 {
		t.Fatalf("--since 2h failed: exit %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "done since 2h: recent-task") {
		t.Errorf("--since 2h missing recent-task:\n%s", stdout)
	}
	if strings.Contains(stdout, "old-task") {
		t.Errorf("--since 2h should exclude old-task:\n%s", stdout)
	}

	// 3. RFC3339 --since 2027-01-08T00:00:00Z: excludes old-task, keeps recent-task.
	code, stdout, stderr = runBrief(t, now, "--since", "2027-01-08T00:00:00Z")
	if code != 0 {
		t.Fatalf("--since RFC3339 failed: exit %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "recent-task") || strings.Contains(stdout, "old-task") {
		t.Errorf("--since RFC3339 filtering wrong:\n%s", stdout)
	}
}
