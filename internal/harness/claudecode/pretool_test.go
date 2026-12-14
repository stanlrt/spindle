package claudecode

import (
	"testing"

	"github.com/stanlrt/spindle/internal/shellcheck"
)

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
		{"agent call is no shell call", `{"tool_name":"Agent","tool_input":{"prompt":"task-5.5/implement"}}`, shellcheck.Call{}, false},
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

func TestAgentCall(t *testing.T) {
	tests := []struct {
		name, payload, step string
		ok                  bool
	}{
		{"agent", `{"tool_name":"Agent","tool_input":{"prompt":"task-5.5/implement\nbrief: /x"}}`,
			"task-5.5/implement", true},
		{"bash", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`, "", false},
		{"empty prompt", `{"tool_name":"Agent","tool_input":{"prompt":""}}`, "", false},
		{"no prompt", `{"tool_name":"Agent","tool_input":{}}`, "", false},
		{"blank first line", `{"tool_name":"Agent","tool_input":{"prompt":"\ntask-5.5/implement"}}`, "", false},
		{"leading spaces", `{"tool_name":"Agent","tool_input":{"prompt":"   task-5.5/implement  \nbrief: /x"}}`,
			"task-5.5/implement", true},
		{"not json", `not json`, "", false},
	}
	for _, tc := range tests {
		step, ok := AgentCall([]byte(tc.payload))
		if step != tc.step || ok != tc.ok {
			t.Errorf("%s: got %q %v, want %q %v", tc.name, step, ok, tc.step, tc.ok)
		}
	}
}
