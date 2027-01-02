package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestV2CommandsAreRegistered(t *testing.T) {
	for _, name := range []string{"serve", "task", "hook", "status", "brief", "statusline", "ledger", "init", "install", "doctor", "session", "gate", "preview", "telemetry", "__supervise"} {
		if _, ok := cli.Lookup(name); !ok {
			t.Errorf("command %s is not registered", name)
		}
	}
	for _, retired := range []string{"start", "next", "done", "check", "new", "plan", "ask", "check-ask", "check-shell", "wait", "run", "jobs", "batches", "models", "snapshot", "template", "bench", "review-package", "instruction-files"} {
		if _, ok := cli.Lookup(retired); ok {
			t.Errorf("retired V1 command %s is still registered", retired)
		}
	}
	var out, errb bytes.Buffer
	if code := cli.Main(context.Background(), []string{"task"}, &out, &errb); code != 2 {
		t.Errorf("task without subcommand: exit %d", code)
	}
}

func TestTelemetryExportCommandRefusalAndAnonymizedOutput(t *testing.T) {
	repo := t.TempDir()
	testutil.RunGit(t, repo, "init", "-q", "-b", "main")

	// Seed telemetry.jsonl with private identifying sentinels.
	storeDir := filepath.Join(repo, ".git", "spindle")
	st := telemetry.Open(storeDir)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	zero := 0
	if err := st.AppendRecord(telemetry.Record{
		Schema:          telemetry.SchemaVersion,
		TaskID:          "secret-repo-task-xyz",
		Attempt:         1,
		RecordedAt:      now.Add(-time.Hour),
		Profile:         "acme-private-profile",
		Harness:         "claude-code",
		Vendor:          "anthropic",
		WorkClass:       "bugfix",
		DiffAdded:       40,
		DiffDeleted:     10, // 50 -> s
		WallSeconds:     100,
		CompactionCount: &zero,
		ReviewFirstPass: &yes,
		Outcome:         telemetry.OutcomeDone,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. No .spindle.toml -> sharing defaults to false -> refused.
	var out, errb bytes.Buffer
	if code := runTelemetryExport(context.Background(), repo, nil, &out, &errb, now); code != 2 {
		t.Fatalf("export without .spindle.toml: code=%d want 2; stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("refused export wrote to stdout: %q", out.String())
	}
	if !strings.Contains(errb.String(), "refused") || !strings.Contains(errb.String(), "share = false") {
		t.Fatalf("refusal message not clear: %q", errb.String())
	}

	// 2. Explicit [telemetry] share = false -> refused.
	if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte("[telemetry]\nshare = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := runTelemetryExport(context.Background(), repo, nil, &out, &errb, now); code != 2 {
		t.Fatalf("export with share=false: code=%d want 2; stderr=%q", code, errb.String())
	}

	// 3. --allow-disabled overrides refusal and outputs anonymized JSON.
	out.Reset()
	errb.Reset()
	if code := runTelemetryExport(context.Background(), repo, []string{"--allow-disabled"}, &out, &errb, now); code != 0 {
		t.Fatalf("export --allow-disabled: code=%d want 0; stderr=%q", code, errb.String())
	}
	var payload telemetry.SharePayload
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v\n%s", err, out.String())
	}
	if payload.Schema != telemetry.ShareSchemaVersion || len(payload.Buckets) != 1 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if strings.Contains(out.String(), "secret-repo-task-xyz") || strings.Contains(out.String(), "acme-private-profile") || strings.Contains(out.String(), filepath.Base(repo)) {
		t.Fatalf("exported JSON leaked identifying strings:\n%s", out.String())
	}

	// 4. [telemetry] share = true -> succeeds via cli.Main without --allow-disabled.
	if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte("[telemetry]\nshare = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"telemetry", "export"}, &out, &errb); code != 0 {
		t.Fatalf("cli telemetry export with share=true: code=%d stderr=%q", code, errb.String())
	}
	var payload2 telemetry.SharePayload
	if err := json.Unmarshal(out.Bytes(), &payload2); err != nil {
		t.Fatalf("unmarshal payload2: %v\n%s", err, out.String())
	}
	if len(payload2.Buckets) != 1 || payload2.Buckets[0].DiffBucket != "s" || payload2.Buckets[0].Samples != 1 {
		t.Fatalf("unexpected bucket in payload2: %+v", payload2.Buckets)
	}
}
