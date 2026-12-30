package claude

import (
	"encoding/json"
	"fmt"

	"github.com/stanlrt/spindle/internal/session"
)

// hookEvents holds the names that Claude Code gives to the events.
var hookEvents = map[string]string{
	session.HookStart:      "SessionStart",
	session.HookStop:       "Stop",
	session.HookPreToolUse: "PreToolUse",
}

// DecodeHook implements session.Harness.
func (h *harness) DecodeHook(event string, payload []byte) (session.HookInput, error) {
	name, ok := hookEvents[event]
	if !ok {
		return session.HookInput{}, fmt.Errorf("claude: unknown hook event %q", event)
	}
	var p struct {
		Event      string `json:"hook_event_name"`
		SessionID  string `json:"session_id"`
		Dir        string `json:"cwd"`
		Source     string `json:"source"`
		Background []struct {
			ID          string `json:"id"`
			Type        string `json:"type"`
			Status      string `json:"status"`
			Description string `json:"description"`
			Command     string `json:"command"`
		} `json:"background_tasks"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return session.HookInput{}, fmt.Errorf("claude: the payload of the %s hook: %w", name, err)
	}
	if p.SessionID == "" {
		return session.HookInput{}, fmt.Errorf("claude: the payload of the %s hook names no session", name)
	}
	if p.Event != "" && p.Event != name {
		return session.HookInput{}, fmt.Errorf("claude: the %s hook got the payload of %s", name, p.Event)
	}
	in := session.HookInput{SessionID: p.SessionID, Source: p.Source, Dir: p.Dir}
	for _, b := range p.Background {
		// Only running entries were seen. One that says otherwise has ended.
		if b.Status != "" && b.Status != "running" {
			continue
		}
		what := b.Command // A subagent has none.
		if what == "" {
			what = b.Description
		}
		if what == "" {
			what = b.Type + " " + b.ID
		}
		in.Background = append(in.Background, what)
	}
	return in, nil
}
