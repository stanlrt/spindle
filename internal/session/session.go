// Package session is what the core knows about a harness: a program that runs
// agent sessions beside spindle. Each adapter implements Harness and passes
// the contract test in sessiontest.
package session

import (
	"context"
	"errors"
)

// Harness starts, watches and ends the sessions of one harness. A session
// outlives the process that started it, so every method works with a Ref that
// an earlier process wrote down.
//
// An error means that the answer is not known. It is never proof that a
// session does not exist, and after an error of Start or Send a session may
// have started.
//
// A call waits for the harness, so the caller sets a deadline in ctx for each
// one. After the end of ctx a call may take a while longer, to stop a session
// that it has brought up.
type Harness interface {
	// Preflight says why no session can start in dir now, or nil.
	Preflight(ctx context.Context, dir string) error
	// Start starts a session and returns once the harness has named it. It may
	// take some time until Find lists the session. A Ref that comes with an
	// error names a session that has started. The error is a *SetupError
	// when the user must change something first; nothing has started then.
	Start(ctx context.Context, l Launch) (Ref, error)
	// Find lists every live session that runs in dir itself, whichever path
	// leads there, and each Ref spells the folder as dir does. A session that
	// waits for its next message is live. One that a person started is listed
	// only where the harness knows it; without a supervisor it may not.
	Find(ctx context.Context, dir string) ([]Ref, error)
	// Observe tells the state of each session in refs. After an error the
	// other results do not count.
	Observe(ctx context.Context, refs []Ref) (map[Ref]Observation, error)
	// Send resumes a session that has ended, with text as its next message. It
	// refuses a live session. The harness may go on under a new id, so only
	// the returned Ref counts from then on. It spells the folder as r does.
	Send(ctx context.Context, r Ref, text string) (Ref, error)
	// Stop ends a session and returns when it has ended. It returns nil when
	// the session has ended before or is unknown, and ErrInTerminal when it is
	// not spindle's to stop.
	Stop(ctx context.Context, r Ref) error
	// OpenCommand is the command with which the user opens the session.
	OpenCommand(r Ref) string
	// SessionID is the id of the session that runs a command with this
	// environment, or empty outside a session.
	SessionID(getenv func(string) string) string
	// DecodeHook reads what the harness passes to a hook. event is HookStart,
	// HookStop or HookPreToolUse.
	DecodeHook(event string, payload []byte) (HookInput, error)
}

// PermissionPreflighter is optionally implemented by harnesses whose preflight
// depends on the configured permission/sandbox mode (e.g. Codex skipping its
// bwrap sandbox probe under danger-full-access).
type PermissionPreflighter interface {
	PreflightPermission(ctx context.Context, dir, permission string) error
}

// Usage holds optional local token and cost usage reported by a harness for a
// session. Pointer fields distinguish missing/unmeasured values from zero.
type Usage struct {
	Model        string
	InputTokens  *int
	OutputTokens *int
	TotalTokens  *int
	CostUSD      *float64 // populated only if harness directly reports cost
}

// UsageReporter is optionally implemented by harnesses that can read local
// session transcript/log files for token counts, model names, or direct cost.
type UsageReporter interface {
	Usage(ctx context.Context, r Ref) (Usage, error)
}

// ErrInTerminal says that the harness does not host the session in the
// background. A person runs it in a terminal, or a script does.
var ErrInTerminal = errors.New("a terminal or a script runs this session, not spindle")

// SetupError is a fault that only the user can remove, such as a folder that
// the harness does not trust. It says nothing about the task.
type SetupError struct {
	Reason string
	Fix    string // the command to run, or what to change
}

func (e *SetupError) Error() string { return e.Reason + "; " + e.Fix }

// Launch is what a new session needs.
type Launch struct {
	Name       string // shown in the harness's own list
	Dir        string // absolute path of the folder it works in
	Prompt     string
	Model      string // empty: the harness's default
	Permission string // permission mode, in the words of the harness
	// Env is set for the commands of the session. A harness whose supervisor
	// hosts the session may drop it, so nothing may depend on it.
	Env map[string]string
}

// Ref names one session. Two refs are equal exactly when all fields are.
type Ref struct {
	Harness string `json:"harness"`
	ID      string `json:"id"`
	// Dir is the folder, spelled as the caller gave it: in the Launch, in the
	// call of Find or in the Ref for Send. A caller that keeps to one spelling
	// can compare refs.
	Dir string `json:"dir"`
}

// State is what a session does now.
type State int

// The states. The zero value is none of them.
const (
	Working State = iota + 1
	// Idle means that the turn has ended and the session is still open. A
	// harness may show a session that starts slowly in the same way, so a
	// caller waits before it acts on it.
	Idle
	// NeedsInput means that it waits for an answer of a person.
	NeedsInput
	// Ended means that the harness reports its end. Where a session ends with
	// its turn, a turn that ended well and a crash both look like this.
	Ended
	// Missing means that the harness does not list it. It may be too new.
	Missing
)

func (s State) String() string {
	switch s {
	case Working:
		return "working"
	case Idle:
		return "idle"
	case NeedsInput:
		return "needs input"
	case Ended:
		return "ended"
	case Missing:
		return "missing"
	}
	return "unknown"
}

// Observation is the state of one session.
type Observation struct {
	State  State
	Detail string // such as the question that it asks
}

// The hook events, named as in `spindle hook <event>`.
const (
	HookStart      = "session-start"
	HookStop       = "stop"
	HookPreToolUse = "pre-tool-use"
)

// HookInput is what spindle's hooks need from the payload of a harness.
type HookInput struct {
	SessionID string
	Source    string // what began the session, such as startup, resume, compact or clear
	Dir       string
	// Background lists the commands and subagents that still run.
	Background []string
}
