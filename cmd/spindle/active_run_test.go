package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

func initSimpleSpindleGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, ".spindle.toml"), []byte("merge = \"ask\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, dir, "add", ".spindle.toml")
	testutil.RunGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
	return dir
}

func TestHasActiveRunAtIsolatesUnrelatedReposAcrossRunbind(t *testing.T) {
	t.Setenv("SPINDLE_ALLOW_DIRECT_EDIT", "")
	t.Setenv("SPINDLE_ROLE", "")

	bindDir := t.TempDir()
	oldBindDir := runbind.BindDir
	runbind.BindDir = func() (string, error) { return bindDir, nil }
	t.Cleanup(func() { runbind.BindDir = oldBindDir })

	pid := os.Getpid()
	if start := jobs.ProcStart(pid); start != "" {
		t.Setenv("SPINDLE_OWNER", fmt.Sprintf("%d:%s", pid, start))
	}

	repoA := initSimpleSpindleGitRepo(t)
	repoB := initSimpleSpindleGitRepo(t)
	wtA := filepath.Join(t.TempDir(), "wt-a")
	testutil.RunGit(t, repoA, "worktree", "add", "-q", "-b", "feat-a", wtA)

	// Start and bind an active run in repoA.
	st, err := state.NewRun(repoA, &state.RunState{ID: "20261231-120000-feat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runbind.Bind(repoA, st.Dir); err != nil {
		t.Fatal(err)
	}

	// Same repo (main checkout and linked worktree) sees the active run.
	if !hasActiveRunAt(repoA) {
		t.Fatalf("hasActiveRunAt(repoA) = false, want true")
	}
	if !hasActiveRunAt(wtA) {
		t.Fatalf("hasActiveRunAt(wtA) = false, want true for linked worktree of same repo")
	}

	// Unrelated repoB must NOT inherit repoA's bound active run!
	if hasActiveRunAt(repoB) {
		t.Fatalf("hasActiveRunAt(repoB) = true, want false (cross-repo runbind leakage)")
	}

	// Verify end-to-end via CLI hook: PreToolUse in repoB still denies product-code edit.
	var out, errb bytes.Buffer
	payloadBytes, _ := json.Marshal(map[string]any{
		"conversationId": "c1",
		"hookEventName":  "PreToolUse",
		"cwd":            repoB,
		"toolCall": map[string]any{
			"name": "edit_file",
			"args": map[string]any{"Path": "src/app.go"},
		},
	})
	oldStdin := os.Stdin
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wPipe.Write(payloadBytes); err != nil {
		t.Fatal(err)
	}
	_ = wPipe.Close()
	os.Stdin = rPipe
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = rPipe.Close()
	})

	code := cli.Main(context.Background(), []string{"hook", "--format", "agy", "pre-tool-use"}, &out, &errb)
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("hook pre-tool-use in repoB: code=%d stderr=%q stdout=%q", code, errb.String(), out.String())
	}
	var dec struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &dec); err != nil {
		t.Fatalf("decode hook stdout %q: %v", out.String(), err)
	}
	if dec.Decision != "deny" || !strings.Contains(dec.Reason, "src/app.go") {
		t.Fatalf("repoB PreToolUse = %+v, want deny for src/app.go despite active run in repoA", dec)
	}
}
