package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/session"
)

func TestUsageReadsLocalTranscriptAndDeduplicatesMessages(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)

	workDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	slug := encodeProjectDir(workDir)
	projDir := filepath.Join(cfgDir, "projects", slug)
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	transcript := "" +
		`{"type":"assistant","message":{"id":"msg_1","model":"model-a","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":20}}}` + "\n" +
		// Streaming duplicate with updated final output count for msg_1:
		`{"type":"assistant","message":{"id":"msg_1","model":"model-a","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":40}}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_2","model":"model-a","usage":{"input_tokens":200,"cache_creation_input_tokens":25,"output_tokens":60}},"costUSD":0.015}` + "\n" +
		`{"type":"result","total_cost_usd":0.042}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "sess-123.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness("claude")
	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "sess-123", Dir: workDir})
	if err != nil {
		t.Fatalf("Usage returned error: %v", err)
	}
	if u.Model != "model-a" {
		t.Errorf("Model = %q, want %q", u.Model, "model-a")
	}
	// msg_1: 100+50=150 in, 40 out; msg_2: 200+25=225 in, 60 out -> 375 in, 100 out
	if u.InputTokens == nil || *u.InputTokens != 375 {
		t.Errorf("InputTokens = %v, want 375", u.InputTokens)
	}
	if u.OutputTokens == nil || *u.OutputTokens != 100 {
		t.Errorf("OutputTokens = %v, want 100", u.OutputTokens)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.042 {
		t.Errorf("CostUSD = %v, want 0.042", u.CostUSD)
	}
}

func TestUsageFailsOpenWhenTranscriptAbsent(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	h := newHarness("claude")

	u, err := h.Usage(context.Background(), session.Ref{Harness: Name, ID: "missing-session", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Usage returned error: %v", err)
	}
	if u != (session.Usage{}) {
		t.Errorf("Usage = %+v, want zero Usage", u)
	}

	// Path traversal session ID must fail open safely.
	u, err = h.Usage(context.Background(), session.Ref{Harness: Name, ID: "../evil", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Usage returned error on invalid id: %v", err)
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
		line:   []byte(`{"type":"assistant","message":{"id":"msg_1","model":"model-a","usage":{"input_tokens":10,"output_tokens":5}}}` + "\n"),
		cancel: cancel,
	}
	if _, err := parseTranscriptUsageReader(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("parseTranscriptUsageReader err = %v, want context.Canceled", err)
	}
	if r.reads > 3 {
		t.Errorf("reader was read %d times after cancel, want <= 3", r.reads)
	}

	h := newHarness("claude")
	if _, err := h.Usage(ctx, session.Ref{Harness: Name, ID: "sess-123", Dir: t.TempDir()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Usage with canceled ctx err = %v, want context.Canceled", err)
	}
}
