package claudecode

import "encoding/json"

// ShellCommand decodes a Claude Code PreToolUse payload for the Bash tool:
// {"tool_name": "Bash", "tool_input": {"command": "..."}}. ok is false for
// any other tool or shape.
func ShellCommand(payload []byte) (cmd string, ok bool) {
	var in struct {
		ToolName  string `json:"tool_name"`
		ToolInput struct {
			Command *string `json:"command"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(payload, &in) != nil || in.ToolName != "Bash" || in.ToolInput.Command == nil {
		return "", false
	}
	return *in.ToolInput.Command, true
}
