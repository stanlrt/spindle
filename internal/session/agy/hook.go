package agy

import (
	"encoding/json"
	"fmt"

	"github.com/stanlrt/spindle/internal/session"
)

// DecodeHook implements session.Harness for Antigravity CLI camelCase protojson
// hook payloads.
//
// Observed payloads:
//   - SessionStart (Turn 1): {"conversationId":"...","cwd":"...","hookEventName":"SessionStart",...}
//   - PreInvocation (Turn 1 and resume Turn 2+): {"conversationId":"...","cwd":"...","hookEventName":"PreInvocation","invocationNum":0,...}
//   - Stop: {"conversationId":"...","cwd":"...","hookEventName":"Stop","fullyIdle":true,...}
//   - PreToolUse: {"conversationId":"...","cwd":"...","hookEventName":"PreToolUse","toolCall":{...}}
func (h *harness) DecodeHook(event string, payload []byte) (session.HookInput, error) {
	switch event {
	case session.HookStart, session.HookStop, session.HookPreToolUse:
	default:
		return session.HookInput{}, fmt.Errorf("agy: unknown hook event %q", event)
	}

	var p struct {
		Event          string `json:"hookEventName"`
		ConversationID string `json:"conversationId"`
		Dir            string `json:"cwd"`
		FullyIdle      *bool  `json:"fullyIdle"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return session.HookInput{}, fmt.Errorf("agy: the payload of the %s hook: %w", event, err)
	}
	if p.ConversationID == "" {
		return session.HookInput{}, fmt.Errorf("agy: the payload of the %s hook names no session", event)
	}

	in := session.HookInput{
		SessionID: p.ConversationID,
		Dir:       p.Dir,
	}

	switch event {
	case session.HookStart:
		switch p.Event {
		case "", "SessionStart":
			in.Source = "startup"
		case "PreInvocation":
			in.Source = "resume"
		default:
			return session.HookInput{}, fmt.Errorf("agy: the %s hook got the payload of %s", event, p.Event)
		}
	case session.HookStop:
		if p.Event != "" && p.Event != "Stop" {
			return session.HookInput{}, fmt.Errorf("agy: the %s hook got the payload of %s", event, p.Event)
		}
		if p.FullyIdle != nil && !*p.FullyIdle {
			in.Background = []string{"background task"}
		}
	case session.HookPreToolUse:
		if p.Event != "" && p.Event != "PreToolUse" {
			return session.HookInput{}, fmt.Errorf("agy: the %s hook got the payload of %s", event, p.Event)
		}
	}

	return in, nil
}
