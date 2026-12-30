package fake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/stanlrt/spindle/internal/session"
)

// answer is what the harness replies to every call.
type answer struct {
	Value      json.RawMessage     `json:",omitempty"`
	Err        string              `json:",omitempty"`
	Setup      *session.SetupError `json:",omitempty"`
	InTerminal bool                `json:",omitempty"`
}

func (a answer) err() error {
	switch {
	case a.Setup != nil:
		return a.Setup
	case a.InTerminal:
		return session.ErrInTerminal
	case a.Err != "":
		return errors.New("fake: " + a.Err)
	}
	return nil
}

// call sends one request to the harness at address.
func call[Out any](ctx context.Context, address, method string, in any) (Out, error) {
	var out Out
	body, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://fake/"+method, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	client := http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", address)
		},
	}}
	resp, err := client.Do(req)
	if err != nil {
		return out, fmt.Errorf("fake: %s: %w", method, err)
	}
	defer resp.Body.Close()
	var a answer
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil {
		return out, fmt.Errorf("fake: %s: %w", method, err)
	}
	if err := a.err(); err != nil {
		return out, err
	}
	if len(a.Value) == 0 {
		return out, nil
	}
	return out, json.Unmarshal(a.Value, &out)
}

// Connect returns a caller of the harness at address. Any process may call it.
func Connect(address string) session.Harness { return harness{address} }

type harness struct{ address string }

type message struct {
	Ref  session.Ref
	Text string
}

// seen is one entry of the answer to Observe, because a Ref is no JSON key.
type seen struct {
	Ref session.Ref
	session.Observation
}

func (h harness) Preflight(ctx context.Context, dir string) error {
	_, err := call[struct{}](ctx, h.address, "preflight", dir)
	return err
}

func (h harness) Start(ctx context.Context, l session.Launch) (session.Ref, error) {
	return call[session.Ref](ctx, h.address, "start", l)
}

func (h harness) Find(ctx context.Context, dir string) ([]session.Ref, error) {
	return call[[]session.Ref](ctx, h.address, "find", dir)
}

func (h harness) Observe(ctx context.Context, refs []session.Ref) (map[session.Ref]session.Observation, error) {
	list, err := call[[]seen](ctx, h.address, "observe", refs)
	if err != nil {
		return nil, err
	}
	out := make(map[session.Ref]session.Observation, len(list))
	for _, s := range list {
		out[s.Ref] = s.Observation
	}
	return out, nil
}

func (h harness) Send(ctx context.Context, r session.Ref, text string) (session.Ref, error) {
	return call[session.Ref](ctx, h.address, "send", message{Ref: r, Text: text})
}

func (h harness) Stop(ctx context.Context, r session.Ref) error {
	_, err := call[struct{}](ctx, h.address, "stop", r)
	return err
}

func (h harness) OpenCommand(r session.Ref) string { return "fake open " + r.ID }

func (h harness) SessionID(getenv func(string) string) string { return getenv(sessionEnv) }

// payload is what the harness passes to a hook.
type payload struct {
	SessionID  string   `json:"session_id"`
	Source     string   `json:"source,omitempty"`
	Dir        string   `json:"cwd"`
	Background []string `json:"background,omitempty"`
}

func (h harness) DecodeHook(event string, data []byte) (session.HookInput, error) {
	if event != session.HookStart && event != session.HookStop && event != session.HookPreToolUse {
		return session.HookInput{}, fmt.Errorf("fake: unknown hook event %q", event)
	}
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return session.HookInput{}, fmt.Errorf("fake: the payload of the %s hook: %w", event, err)
	}
	if p.SessionID == "" {
		return session.HookInput{}, fmt.Errorf("fake: the payload of the %s hook names no session", event)
	}
	return session.HookInput{SessionID: p.SessionID, Source: p.Source, Dir: p.Dir, Background: p.Background}, nil
}
