package codex

import (
	"encoding/json"
	"fmt"

	"github.com/stanlrt/spindle/internal/session"
)

// hookEvents maps spindle hook names to Codex CLI hook_event_name values
// observed in codex-cli 0.177.4 trials.
var hookEvents = map[string]string{
	session.HookStart:      "SessionStart",
	session.HookStop:       "Stop",
	session.HookPreToolUse: "PreToolUse",
}

// DecodeHook implements session.Harness.
//
// In codex-cli 0.177.4 trials, SessionStart payloads carry session_id, cwd,
// hook_event_name and source ("startup" or "resume"). Stop payloads carry
// session_id, cwd, hook_event_name, turn_id, stop_hook_active and
// last_assistant_message, with no field listing running background commands
// (open until bubblewrap allows running a background command during a trial).
func (h *harness) DecodeHook(event string, payload []byte) (session.HookInput, error) {
	name, ok := hookEvents[event]
	if !ok {
		return session.HookInput{}, fmt.Errorf("codex: unknown hook event %q", event)
	}
	var p struct {
		Event     string `json:"hook_event_name"`
		SessionID string `json:"session_id"`
		Dir       string `json:"cwd"`
		Source    string `json:"source"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return session.HookInput{}, fmt.Errorf("codex: the payload of the %s hook: %w", name, err)
	}
	if p.SessionID == "" {
		return session.HookInput{}, fmt.Errorf("codex: the payload of the %s hook names no session", name)
	}
	if p.Event != "" && p.Event != name {
		return session.HookInput{}, fmt.Errorf("codex: the %s hook got the payload of %s", name, p.Event)
	}
	return session.HookInput{
		SessionID: p.SessionID,
		Source:    p.Source,
		Dir:       p.Dir,
	}, nil
}
