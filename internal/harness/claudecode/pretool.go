package claudecode

import (
	"encoding/json"
	"strings"

	"github.com/stanlrt/spindle/internal/shellcheck"
)

// Name is this harness adapter's name in the engine and shellcheck registries.
const Name = "claude-code"

// AgentCall decodes a Claude Code PreToolUse payload for an Agent tool call.
// step is the first line of tool_input.prompt, trimmed (the step id the
// dispatch names). ok is false for any other tool or an empty first line.
func AgentCall(payload []byte) (step string, ok bool) {
	var in struct {
		ToolName  string `json:"tool_name"`
		ToolInput struct {
			Prompt string `json:"prompt"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(payload, &in) != nil || in.ToolName != "Agent" {
		return "", false
	}
	first, _, _ := strings.Cut(in.ToolInput.Prompt, "\n")
	step = strings.TrimSpace(first)
	return step, step != ""
}

// ShellCall decodes a Claude Code PreToolUse payload for a shell tool call:
// Bash (command, run_in_background) or Monitor (a watcher). Subagent is set
// when the payload carries agent_id; AgentKnown is always true because
// Claude Code reports the caller. ok is false for any other tool or shape.
func ShellCall(payload []byte) (call shellcheck.Call, ok bool) {
	var in struct {
		ToolName  string `json:"tool_name"`
		AgentID   string `json:"agent_id"`
		ToolInput struct {
			Command    *string `json:"command"`
			Background bool    `json:"run_in_background"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(payload, &in) != nil {
		return shellcheck.Call{}, false
	}
	call = shellcheck.Call{
		Subagent:   in.AgentID != "",
		AgentKnown: true,
	}
	if in.ToolInput.Command != nil {
		call.Command = *in.ToolInput.Command
	}
	switch in.ToolName {
	case "Bash":
		if in.ToolInput.Command == nil {
			return shellcheck.Call{}, false
		}
		call.Background = in.ToolInput.Background
	case "Monitor":
		// Monitor may watch a websocket (ws) instead of a command; every
		// Monitor call is a watcher.
		call.Watcher = true
	default:
		return shellcheck.Call{}, false
	}
	return call, true
}
