package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/statusline"
	"github.com/stanlrt/spindle/internal/taskcli"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestStatuslineTaskGraphIntegration(t *testing.T) {
	lookup := func(string) (string, bool) { return "", false }

	// Plain git repo without docs/spindle/control.toml -> silent.
	plain := t.TempDir()
	testutil.RunGit(t, plain, "init", "-q", "-b", "main")
	var out bytes.Buffer
	code := statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, lookup, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("plain repo: code=%d out=%q", code, out.String())
	}

	// Add docs/spindle/control.toml -> "spindle: ready".
	ctrlDir := filepath.Join(plain, "docs", "spindle")
	if err := os.MkdirAll(ctrlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctrlDir, "control.toml"), []byte("[profiles.big]\nharness = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = statusline.RunWithFallback(context.Background(), nil, strings.NewReader(`{"cwd":"`+plain+`"}`),
		&out, &bytes.Buffer{}, lookup, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || out.String() != "spindle: ready\n" {
		t.Fatalf("spindle repo idle: code=%d out=%q", code, out.String())
	}

	// Add active local task records -> compact state summary.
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
		&out, &bytes.Buffer{}, lookup, t.TempDir(), claudecode.SessionDir, taskcli.StatuslineSegment)
	if code != 0 || out.String() != "spindle: 1 building · 1 merge-ready\n" {
		t.Fatalf("spindle repo active: code=%d out=%q", code, out.String())
	}
}
