package claudecode

import (
	"testing"

	"github.com/stanlrt/spindle/internal/shellcheck"
)

func TestShellCommand(t *testing.T) {
	cmd, ok := ShellCommand([]byte(`{"tool_name":"Bash","tool_input":{"command":"flock /tmp/x true"}}`))
	if !ok || cmd != "flock /tmp/x true" {
		t.Fatalf("Bash payload: cmd %q ok %v", cmd, ok)
	}
	for _, payload := range []string{
		`{"tool_name":"AskUserQuestion","tool_input":{}}`,
		`{"tool_name":"Bash","tool_input":{}}`,
		`not json`,
	} {
		if cmd, ok := ShellCommand([]byte(payload)); cmd != "" || ok {
			t.Errorf("payload %s: cmd %q ok %v, want \"\" false", payload, cmd, ok)
		}
	}
}

func TestShellCall(t *testing.T) {
	tests := []struct {
		name, payload string
		want          shellcheck.Call
		ok            bool
	}{
		{"bash", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`,
			shellcheck.Call{Command: "ls", AgentKnown: true}, true},
		{"bash background", `{"tool_name":"Bash","tool_input":{"command":"ls","run_in_background":true}}`,
			shellcheck.Call{Command: "ls", Background: true, AgentKnown: true}, true},
		{"bash subagent", `{"tool_name":"Bash","agent_id":"a1","tool_input":{"command":"ls"}}`,
			shellcheck.Call{Command: "ls", Subagent: true, AgentKnown: true}, true},
		{"monitor", `{"tool_name":"Monitor","tool_input":{"command":"tail -f log"}}`,
			shellcheck.Call{Command: "tail -f log", Watcher: true, AgentKnown: true}, true},
		{"monitor subagent", `{"tool_name":"Monitor","agent_id":"a1","tool_input":{"command":"tail -f log"}}`,
			shellcheck.Call{Command: "tail -f log", Watcher: true, Subagent: true, AgentKnown: true}, true},
		{"monitor ws subagent", `{"tool_name":"Monitor","agent_id":"a1","tool_input":{"ws":{"url":"wss://x"}}}`,
			shellcheck.Call{Watcher: true, Subagent: true, AgentKnown: true}, true},
		{"other tool", `{"tool_name":"Read","tool_input":{"command":"ls"}}`, shellcheck.Call{}, false},
		{"no command", `{"tool_name":"Bash","tool_input":{}}`, shellcheck.Call{}, false},
		{"not json", `not json`, shellcheck.Call{}, false},
	}
	for _, tc := range tests {
		got, ok := ShellCall([]byte(tc.payload))
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
