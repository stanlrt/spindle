package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func stopPayload(t *testing.T, id, path string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]string{"agent_id": id, "agent_transcript_path": path})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAgentStop(t *testing.T) {
	for _, tc := range []struct {
		name, first string
	}{
		{"string content", `{"type":"user","message":{"role":"user","content":"task-1/implement\nbrief: /x"}}`},
		{"parts content", `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"task-1/implement\nbrief: /x"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTranscript(t,
				tc.first,
				`{"type":"assistant","message":{"role":"assistant","content":[],"usage":{"input_tokens":10,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":5}}}`,
				`{"type":"user","message":{"role":"user","content":"second user message"}}`,
				`not json`,
				`{"type":"assistant","message":{"role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":2}}}`,
			)
			step, id, f, bg, ok := AgentStop(stopPayload(t, "a1", p))
			if !ok || step != "task-1/implement" || id != "a1" || f.AgentID != "a1" {
				t.Fatalf("got %q %q %+v %v", step, id, f, ok)
			}
			if f.InputTokens == nil || *f.InputTokens != 61 || f.OutputTokens == nil || *f.OutputTokens != 7 || f.Tokens != nil {
				t.Fatalf("tokens %+v", f)
			}
			if len(bg) != 0 {
				t.Fatalf("background %v", bg)
			}
		})
	}
}

func TestAgentStopLongLine(t *testing.T) {
	big := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"` + strings.Repeat("a", 2<<20) + `"}]}}`
	p := writeTranscript(t,
		`{"type":"user","message":{"role":"user","content":"plan-review"}}`,
		big,
		`{"type":"assistant","message":{"role":"assistant","usage":{"input_tokens":4,"output_tokens":3}}}`)
	step, _, f, _, ok := AgentStop(stopPayload(t, "a2", p))
	if !ok || step != "plan-review" || *f.InputTokens != 4 || *f.OutputTokens != 3 {
		t.Fatalf("got %q %+v %v", step, f, ok)
	}
}

func TestAgentStopNotOK(t *testing.T) {
	empty := writeTranscript(t, `{"type":"assistant","message":{"role":"assistant","usage":{"output_tokens":1}}}`)
	for name, payload := range map[string][]byte{
		"missing transcript": stopPayload(t, "a1", filepath.Join(t.TempDir(), "none.jsonl")),
		"no user message":    stopPayload(t, "a1", empty),
		"no agent id":        stopPayload(t, "", empty),
		"not json":           []byte("nope"),
	} {
		if step, id, f, bg, ok := AgentStop(payload); ok || step != "" || id != "" || f.AgentID != "" || bg != nil {
			t.Errorf("%s: got %q %q %+v %v %v", name, step, id, f, bg, ok)
		}
	}
}

func TestAgentStopDedupesMessageID(t *testing.T) {
	p := writeTranscript(t,
		`{"type":"user","message":{"role":"user","content":"task-1/implement"}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","usage":{"input_tokens":2,"cache_read_input_tokens":8,"output_tokens":3}}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","usage":{"input_tokens":2,"cache_read_input_tokens":8,"output_tokens":5}}}`,
		`{"type":"assistant","message":{"id":"m2","role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`)
	_, _, f, _, ok := AgentStop(stopPayload(t, "a3", p))
	if !ok || *f.InputTokens != 11 || *f.OutputTokens != 6 {
		t.Fatalf("got %+v %v, want input 11 output 6", f, ok)
	}
}

func TestAgentStopLineOverCap(t *testing.T) {
	old := maxTranscriptLine
	maxTranscriptLine = 1 << 10
	t.Cleanup(func() { maxTranscriptLine = old })
	huge := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("a", maxTranscriptLine+1) + `"}}`
	p := writeTranscript(t, `{"type":"user","message":{"role":"user","content":"plan-review"}}`, huge)
	if _, _, _, _, ok := AgentStop(stopPayload(t, "a4", p)); ok {
		t.Fatal("line over the cap must give ok false")
	}
}
