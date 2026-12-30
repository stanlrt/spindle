package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/engine"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/shellcheck"
)

func TestInstallRegistersDecoders(t *testing.T) {
	Install()
	Install()

	call := shellcheck.DecodeCall([]byte(`{"tool_name":"Bash","tool_input":{"command":"spindle next","run_in_background":true}}`))
	if call.Command != "spindle next" || !call.Background {
		t.Fatalf("DecodeCall = %+v, want command %q and Background true", call, "spindle next")
	}

	p := filepath.Join(t.TempDir(), "agent.jsonl")
	transcript := `{"type":"user","message":{"role":"user","content":"task-5.4/implement\nbrief: /x"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":5}}}` + "\n"
	if err := os.WriteFile(p, []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]string{"agent_id": "a1", "agent_transcript_path": p})
	if err != nil {
		t.Fatal(err)
	}
	step, id, f, _, ok := engine.DecodeStop(payload)
	if !ok || step != "task-5.4/implement" || id != "a1" || f.InputTokens == nil || *f.InputTokens != 10 {
		t.Fatalf("DecodeStop = %q %q %+v %v, want step task-5.4/implement, agent a1, input 10, ok true", step, id, f, ok)
	}
}

func TestInstallRegistersWithRunbind(t *testing.T) {
	Install()
	Install()
	got := runbind.OwnerEnv()
	for _, n := range OwnerEnv() {
		if !slices.Contains(got, n) {
			t.Errorf("runbind.OwnerEnv() = %v, missing %q", got, n)
		}
	}
}

func TestOwnerEnvHasClaudeCode(t *testing.T) {
	got := OwnerEnv()
	if !slices.Contains(got, "CLAUDE_PID") {
		t.Errorf("OwnerEnv() = %v, want CLAUDE_PID", got)
	}
	if !slices.IsSorted(got) {
		t.Errorf("OwnerEnv() = %v, not sorted", got)
	}
	if len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("OwnerEnv() = %v, has repeats", got)
	}
}

// The done line drops --tokens only when the stop decoder's harness name is
// the configured harness, so Install must register it under claudecode.Name.
func TestInstallRegistersStopHarnessName(t *testing.T) {
	Install()
	if !engine.StopHarnessRegistered(claudecode.Name) {
		t.Fatalf("stop decoder not registered under %q", claudecode.Name)
	}
	if engine.StopHarnessRegistered(claudecode.Name + "-other") {
		t.Fatal("stop decoder registered under another name")
	}
}
