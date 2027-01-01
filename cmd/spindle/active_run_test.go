package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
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

func TestPreToolUseDeniesDirectProductEditsInSpindleRepo(t *testing.T) {
	t.Setenv("SPINDLE_ALLOW_DIRECT_EDIT", "")
	t.Setenv("SPINDLE_ROLE", "")

	repo := initSimpleSpindleGitRepo(t)
	// Legacy V1 status.json files must NOT disable the product-edit guard.
	statusPath := workspace.StatusFile(repo)
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, []byte(`{"schema":1,"run":"r1","active":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	payloadBytes, _ := json.Marshal(map[string]any{
		"conversationId": "c1",
		"hookEventName":  "PreToolUse",
		"cwd":            repo,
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
		t.Fatalf("hook pre-tool-use: code=%d stderr=%q stdout=%q", code, errb.String(), out.String())
	}
	var dec struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &dec); err != nil {
		t.Fatalf("decode hook stdout %q: %v", out.String(), err)
	}
	if dec.Decision != "deny" || !strings.Contains(dec.Reason, "src/app.go") || !strings.Contains(dec.Reason, "spindle serve") {
		t.Fatalf("PreToolUse = %+v, want deny for src/app.go pointing to spindle serve", dec)
	}
	for _, retired := range []string{"spindle new", "spindle start", "writing-plans"} {
		if strings.Contains(dec.Reason, retired) {
			t.Errorf("PreToolUse reason mentions retired V1 text %q: %s", retired, dec.Reason)
		}
	}
}
