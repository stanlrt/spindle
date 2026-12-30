// Package nudge implements the pure orchestrator delegation-nudge engine.
//
// An orchestrator session reads specs, task files, and subagent reports to
// coordinate work without accumulating large volumes of product source code in
// its own context or editing product code directly. This package tracks
// per-user-message read tokens and product-code edits, persists per-session
// state atomically, logs append-only JSONL telemetry events, and computes
// delegation-rate outcome metrics.
//
// Core invariant: the engine is strictly advisory. It NEVER refuses or blocks
// a read or edit; it returns a steering Decision when a threshold or reminder
// condition triggers.
package nudge

import (
	"errors"
	"fmt"
	"time"

	"github.com/stanlrt/spindle/internal/glob"
)

const (
	// DefaultNudgeTokens is the default counted read-token threshold per user
	// message for an orchestrator session. Zero disables orchestrator read
	// nudges and edit reminders.
	DefaultNudgeTokens = 20000

	defaultLockWait = 5 * time.Second
)

// Role identifies the agent session role. Only RoleOrchestrator is eligible
// for delegation nudges and product-edit reminders.
type Role string

const (
	RoleOrchestrator Role = "orchestrator"
	RoleBuilder      Role = "builder"
	RoleReviewer     Role = "reviewer"
)

// Valid reports whether r is a known Role.
func (r Role) Valid() bool {
	switch r {
	case RoleOrchestrator, RoleBuilder, RoleReviewer:
		return true
	}
	return false
}

// AllowsNudge reports whether sessions with role r may receive delegation
// nudges or product-edit reminders.
func (r Role) AllowsNudge() bool {
	switch r {
	case RoleOrchestrator:
		return true
	case RoleBuilder, RoleReviewer:
		return false
	}
	return false
}

// Kind classifies an advisory steering decision.
type Kind string

const (
	// KindNone indicates no steering advisory is emitted.
	KindNone Kind = ""
	// KindReadNudge advises the orchestrator to delegate exploration to a
	// subagent with a narrow question after exceeding NudgeTokens in one user
	// message.
	KindReadNudge Kind = "read_nudge"
	// KindEditReminder reminds the orchestrator not to edit product code
	// directly.
	KindEditReminder Kind = "edit_reminder"
)

// Valid reports whether k is a known Decision Kind.
func (k Kind) Valid() bool {
	switch k {
	case KindNone, KindReadNudge, KindEditReminder:
		return true
	}
	return false
}

// Decision is the strictly advisory result of evaluating an observation.
// The nudge engine NEVER refuses or blocks a tool call: callers inspect Steer
// and, when true, surface Message as non-blocking steering guidance.
type Decision struct {
	Steer      bool
	Kind       Kind
	Message    string
	TokensRead int
	Threshold  int
}

// Config configures the delegation-nudge engine for a session.
type Config struct {
	// Role identifies the session role. Builders and reviewers never receive
	// nudges or edit reminders.
	Role Role

	// NudgeTokens is the per-user-message counted read-token limit.
	// Values <= 0 disable orchestrator nudges and edit reminders.
	NudgeTokens int

	// WarnProductEdit enables the once-per-user-message advisory when an
	// orchestrator edits product code outside docs/spindle/** and .spindle/**.
	// Defaults to true in DefaultConfig(RoleOrchestrator).
	WarnProductEdit bool

	// ExcludedGlobs lists optional additional repo-relative globs excluded
	// from orchestrator read token counting. Every entry is validated with
	// internal/glob.Check.
	ExcludedGlobs []string

	// RepoRoot optionally anchors absolute observation paths so paths inside
	// the repository normalize to repo-relative paths before classification.
	RepoRoot string

	// LockWait bounds how long store operations wait for the exclusive store
	// lock. Zero defaults to 5 seconds.
	LockWait time.Duration
}

// DefaultConfig returns the standard configuration for role.
func DefaultConfig(role Role) Config {
	switch role {
	case RoleOrchestrator:
		return Config{
			Role:            RoleOrchestrator,
			NudgeTokens:     DefaultNudgeTokens,
			WarnProductEdit: true,
		}
	case RoleBuilder, RoleReviewer:
		return Config{
			Role:            role,
			NudgeTokens:     0,
			WarnProductEdit: false,
		}
	}
	return Config{Role: role}
}

// Validate checks that c has a known Role and valid custom ExcludedGlobs.
func (c Config) Validate() error {
	if !c.Role.Valid() {
		return fmt.Errorf("nudge: unknown role %q", c.Role)
	}
	if c.LockWait < 0 {
		return errors.New("nudge: lock wait must not be negative")
	}
	for _, g := range c.ExcludedGlobs {
		if rule, fix := glob.Check(g, "excluded files"); rule != "" {
			return fmt.Errorf("nudge: invalid excluded glob: %s (%s)", rule, fix)
		}
	}
	return nil
}

// active reports whether nudging is active for this configuration.
// Builders, reviewers, and configurations with NudgeTokens <= 0 are inactive
// and never emit read nudges or edit reminders.
func (c Config) active() bool {
	return c.Role.AllowsNudge() && c.NudgeTokens > 0
}

func (c Config) lockWait() time.Duration {
	if c.LockWait > 0 {
		return c.LockWait
	}
	return defaultLockWait
}
