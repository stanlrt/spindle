package taskcli

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/metrics"
)

func initLedgerRepo(t *testing.T) (repoDir, storeDir string) {
	t.Helper()
	repoDir = t.TempDir()
	cmd := exec.Command("git", "init", "-q", repoDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	storeDir = filepath.Join(repoDir, ".git", "spindle")
	return repoDir, storeDir
}

func TestLedgerHelp(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runLedger(context.Background(), t.TempDir(), []string{"--help"}, &stdout, &stderr)
	if code != ok {
		t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "--json") || !strings.Contains(stdout.String(), "--task") {
		t.Errorf("help output = %q, want --json and --task", stdout.String())
	}
}

func TestLedgerTablePerTaskAndPerRoleAndJSON(t *testing.T) {
	t.Parallel()
	repoDir, storeDir := initLedgerRepo(t)
	prices := map[string]metrics.Price{
		"model-a": {Input: 2.0, Output: 10.0},
	}
	t0 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	in1, out1 := 500_000, 100_000
	in2, out2 := 250_000, 50_000
	tot3 := 100_000

	for _, e := range []metrics.Entry{
		{
			Task: "task-a", Attempt: 1, Role: "builder", Harness: "claude-code", Model: "model-a",
			Status: "finished", InputTokens: &in1, OutputTokens: &out1,
			Started: t0, Ended: t0.Add(65 * time.Second),
		},
		{
			Task: "task-a", Attempt: 1, Role: "reviewer", Harness: "codex", Model: "model-a",
			Status: "finished", InputTokens: &in2, OutputTokens: &out2,
			Started: t0, Ended: t0.Add(25 * time.Second),
		},
		{
			Task: "task-b", Attempt: 1, Role: "builder", Harness: "agy", Model: "model-a",
			Status: "finished", TotalTokens: &tot3,
			Started: t0, Ended: t0.Add(10 * time.Second),
		},
	} {
		if err := metrics.Record(storeDir, e, prices); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	// Default per-task table
	var stdout, stderr bytes.Buffer
	if code := runLedger(context.Background(), repoDir, nil, &stdout, &stderr); code != ok {
		t.Fatalf("runLedger default = %d (stderr=%s)", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"TASK", "task-a", "task-b", "TOTAL", "$3.00", "$0.20~", "$3.20~"} {
		if !strings.Contains(out, want) {
			t.Errorf("default table missing %q:\n%s", want, out)
		}
	}

	// Filtered per-role table with --task
	stdout.Reset()
	stderr.Reset()
	if code := runLedger(context.Background(), repoDir, []string{"--task", "task-a"}, &stdout, &stderr); code != ok {
		t.Fatalf("runLedger --task = %d (stderr=%s)", code, stderr.String())
	}
	out = stdout.String()
	for _, want := range []string{"ROLE", "builder", "reviewer", "TOTAL", "$2.00", "$1.00", "$3.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("task table missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "task-b") {
		t.Errorf("task table unexpectedly included task-b:\n%s", out)
	}

	// JSON output
	stdout.Reset()
	stderr.Reset()
	if code := runLedger(context.Background(), repoDir, []string{"--json"}, &stdout, &stderr); code != ok {
		t.Fatalf("runLedger --json = %d (stderr=%s)", code, stderr.String())
	}
	var parsed ledgerJSONOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("json.Unmarshal: %v\n%s", err, stdout.String())
	}
	if len(parsed.Entries) != 3 {
		t.Errorf("len(Entries) = %d, want 3", len(parsed.Entries))
	}
	if parsed.Summary.CostUSD == nil || *parsed.Summary.CostUSD < 3.19 || *parsed.Summary.CostUSD > 3.21 {
		t.Errorf("Summary.CostUSD = %v, want ~3.20", parsed.Summary.CostUSD)
	}
}
