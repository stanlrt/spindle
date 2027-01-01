package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/session"
)

func initUsageGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return dir
}

func TestUsageReadsAgyJobLogs(t *testing.T) {
	dir := initUsageGitRepo(t)
	stateDir, ok, err := stateDirFor(context.Background(), dir)
	if err != nil || !ok {
		t.Fatalf("stateDirFor: ok=%v err=%v", ok, err)
	}
	jDir, sDir, err := ensureStateDirs(stateDir)
	if err != nil {
		t.Fatalf("ensureStateDirs: %v", err)
	}

	job1 := jobs.Job{ID: "j1", Dir: dir, Step: "start", Log: filepath.Join(jDir, "j1.log")}
	raw, err := json.Marshal(job1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jDir, "j1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	log1 := "" +
		`{"event":"init","conversation_id":"conv-1","init":{"model":"model-b"}}` + "\n" +
		`{"event":"message","usage":{"input_tokens":100,"output_tokens":20}}` + "\n" +
		`{"event":"result","result":{"status":"SUCCESS","usage":{"input_tokens":1200,"output_tokens":300},"total_cost_usd":0.05}}` + "\n"
	if err := os.WriteFile(job1.Log, []byte(log1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSession(sDir, sessionRecord{Version: sessionRecordVersion, ID: "conv-1", JobID: "j1", Dir: dir}); err != nil {
		t.Fatal(err)
	}

	h := newHarness("agy")
	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "conv-1", Dir: dir})
	if err != nil {
		t.Fatalf("Usage returned error: %v", err)
	}
	if u.Model != "model-b" {
		t.Errorf("Model = %q, want %q", u.Model, "model-b")
	}
	// Result usage supersedes per-message delta so it is not double-counted.
	if u.InputTokens == nil || *u.InputTokens != 1200 {
		t.Errorf("InputTokens = %v, want 1200", u.InputTokens)
	}
	if u.OutputTokens == nil || *u.OutputTokens != 300 {
		t.Errorf("OutputTokens = %v, want 300", u.OutputTokens)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.05 {
		t.Errorf("CostUSD = %v, want 0.05", u.CostUSD)
	}
}

func TestUsageFailsOpenWhenAbsent(t *testing.T) {
	h := newHarness("agy")
	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "missing-conv", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Usage returned error: %v", err)
	}
	if u != (session.Usage{}) {
		t.Errorf("Usage = %+v, want zero Usage", u)
	}
}

type cancelingUsageReader struct {
	line   []byte
	reads  int
	cancel context.CancelFunc
}

func (r *cancelingUsageReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 2 {
		r.cancel()
	}
	return copy(p, r.line), nil
}

func TestUsageRespectsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancelingUsageReader{
		line:   []byte(`{"event":"message","model":"model-b","usage":{"input_tokens":10,"output_tokens":5}}` + "\n"),
		cancel: cancel,
	}
	if _, err := parseAgyLogUsageReader(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("parseAgyLogUsageReader err = %v, want context.Canceled", err)
	}
	if r.reads > 3 {
		t.Errorf("reader was read %d times after cancel, want <= 3", r.reads)
	}

	h := newHarness("agy")
	if _, err := h.Usage(ctx, session.Ref{Harness: Name, ID: "conv-1", Dir: t.TempDir()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Usage with canceled ctx err = %v, want context.Canceled", err)
	}
}
