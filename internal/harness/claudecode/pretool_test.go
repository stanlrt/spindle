package claudecode

import "testing"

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
