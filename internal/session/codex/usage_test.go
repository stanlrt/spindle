package codex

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

func TestUsageReadsCodexJobLogs(t *testing.T) {
	dir := initUsageGitRepo(t)
	_, jDir, sDir, err := ensureStateDirs(context.Background(), dir)
	if err != nil {
		t.Fatalf("ensureStateDirs: %v", err)
	}

	job1 := jobs.Job{ID: "j1", Dir: dir, Step: "start", Log: filepath.Join(jDir, "j1.log")}
	job2 := jobs.Job{ID: "j2", Dir: dir, Step: resumeStep("thr-1"), Log: filepath.Join(jDir, "j2.log")}
	for _, j := range []jobs.Job{job1, job2} {
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(jDir, j.ID+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log1 := "" +
		`{"type":"thread.started","thread_id":"thr-1","model":"model-a"}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":500,"output_tokens":120}}` + "\n"
	log2 := "" +
		`{"type":"turn.completed","usage":{"input_tokens":300,"output_tokens":80,"cost_usd":0.02}}` + "\n"
	if err := os.WriteFile(job1.Log, []byte(log1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job2.Log, []byte(log2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSession(sDir, sessionRecord{Version: sessionRecordVersion, ID: "thr-1", JobID: "j1", Dir: dir, Model: "model-fallback"}); err != nil {
		t.Fatal(err)
	}

	h := newHarness("codex")
	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "thr-1", Dir: dir})
	if err != nil {
		t.Fatalf("Usage returned error: %v", err)
	}
	if u.Model != "model-a" {
		t.Errorf("Model = %q, want %q", u.Model, "model-a")
	}
	if u.InputTokens == nil || *u.InputTokens != 800 {
		t.Errorf("InputTokens = %v, want 800", u.InputTokens)
	}
	if u.OutputTokens == nil || *u.OutputTokens != 200 {
		t.Errorf("OutputTokens = %v, want 200", u.OutputTokens)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.02 {
		t.Errorf("CostUSD = %v, want 0.02", u.CostUSD)
	}
}

func TestUsageFailsOpenWhenAbsent(t *testing.T) {
	h := newHarness("codex")
	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "missing-thr", Dir: t.TempDir()})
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
		line:   []byte(`{"type":"turn.completed","model":"model-a","usage":{"input_tokens":10,"output_tokens":5}}` + "\n"),
		cancel: cancel,
	}
	if _, err := parseCodexLogUsageReader(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("parseCodexLogUsageReader err = %v, want context.Canceled", err)
	}
	if r.reads > 3 {
		t.Errorf("reader was read %d times after cancel, want <= 3", r.reads)
	}

	h := newHarness("codex")
	if _, err := h.Usage(ctx, session.Ref{Harness: Name, ID: "thr-1", Dir: t.TempDir()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Usage with canceled ctx err = %v, want context.Canceled", err)
	}
}
