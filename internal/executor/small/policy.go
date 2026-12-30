// Package small implements the small-model executor for Spindle.
//
// It starts a session that drives the old engine inside a task worktree with
// configurable, model-agnostic guardrails: 1-level maximum JIT sub-split depth,
// a configurable stronger planner profile for sub-splitting, high-risk change
// type escalation instead of micro-splitting, and strict prohibition of
// self-review at the end when no stronger reviewer profile is configured.
package small

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultMaxSplitDepth caps JIT sub-splitting at a single level.
	DefaultMaxSplitDepth = 1
	// HardMaxSplitDepth is the strict upper bound on JIT sub-split nesting.
	// Deeper recursion degrades coherence and is always refused.
	HardMaxSplitDepth = 1
	// DefaultMinSliceLines is the default minimum useful leaf slice size.
	// Sub-splits that would produce smaller leaves escalate instead.
	DefaultMinSliceLines = 300
)

// DefaultEscalateTypes returns the default high-risk change types that
// escalate to a stronger executor instead of running or sub-splitting in small.
func DefaultEscalateTypes() []string {
	return []string{"login", "payments", "migrations", "gates"}
}

// Options configures the small executor without hardcoding any model names or
// static tiers. Every profile name, threshold, and escalation type is
// policy-as-config.
type Options struct {
	// Profile names the profile running this small executor. Used with the
	// task's profile to prevent self-planning and self-review.
	Profile string
	// Model is forwarded to session.Launch. Empty selects the harness default.
	Model string
	// Permission is the harness permission mode forwarded to session.Launch.
	Permission string
	// CommandLimit is the time after which the harness stops a background
	// command. 0 means no limit is known.
	CommandLimit time.Duration

	// MaxSplitDepth caps JIT sub-splitting depth. Zero defaults to
	// DefaultMaxSplitDepth (1) unless DisableSplit is true. Values above
	// HardMaxSplitDepth (1) or below 0 are refused.
	MaxSplitDepth int
	// DisableSplit forbids JIT sub-splitting completely (effective depth 0).
	DisableSplit bool
	// MinSliceLines is the minimum useful leaf slice size in lines. Zero
	// defaults to DefaultMinSliceLines (300); negative values are refused.
	MinSliceLines int
	// SafeCeilingLines is the optional estimated diff-line ceiling above which
	// work should sub-split or escalate. Zero disables ceiling checks unless
	// overridden per JITRequest.
	SafeCeilingLines int

	// PlannerProfile names a configurable stronger profile used to plan a
	// 1-level JIT sub-split. Must be non-empty and distinct from the worker
	// profile for sub-splitting to be allowed.
	PlannerProfile string
	// ReviewerProfile names a configurable stronger profile used for end
	// review. Must never equal the worker profile; when empty, only tools and
	// a human judge the end result and the profile never reviews itself.
	ReviewerProfile string

	// EscalateTypes lists high-risk change types that must escalate instead of
	// sub-splitting. A nil slice defaults to DefaultEscalateTypes(); a non-nil
	// empty slice disables type-based escalation.
	EscalateTypes []string
}

// Effective returns a copy of o with defaults applied for unset fields and
// normalized lists, without mutating o.
func (o Options) Effective() Options {
	out := o
	out.Profile = strings.TrimSpace(o.Profile)
	out.PlannerProfile = strings.TrimSpace(o.PlannerProfile)
	out.ReviewerProfile = strings.TrimSpace(o.ReviewerProfile)
	if out.DisableSplit {
		out.MaxSplitDepth = 0
	} else if out.MaxSplitDepth == 0 {
		out.MaxSplitDepth = DefaultMaxSplitDepth
	}
	if out.MinSliceLines == 0 {
		out.MinSliceLines = DefaultMinSliceLines
	}
	if o.EscalateTypes == nil {
		out.EscalateTypes = DefaultEscalateTypes()
	} else {
		out.EscalateTypes = normalizeTypes(o.EscalateTypes)
	}
	return out
}

// Validate checks that o obeys every safety invariant for workerProfile.
// When PlannerProfile or ReviewerProfile is non-empty, at least one of
// Options.Profile or workerProfile must be set so self-planning and self-review
// can be ruled out.
func (o Options) Validate(workerProfile string) error {
	if o.CommandLimit < 0 {
		return fmt.Errorf("small: command limit %v is negative", o.CommandLimit)
	}
	if o.MaxSplitDepth < 0 {
		return fmt.Errorf("small: max_split_depth %d is negative", o.MaxSplitDepth)
	}
	if o.MaxSplitDepth > HardMaxSplitDepth {
		return fmt.Errorf("small: max_split_depth %d exceeds hard limit %d; recursive sub-splitting deeper than 1 level is forbidden", o.MaxSplitDepth, HardMaxSplitDepth)
	}
	if o.MinSliceLines < 0 {
		return fmt.Errorf("small: min_slice_lines %d is negative", o.MinSliceLines)
	}
	if o.SafeCeilingLines < 0 {
		return fmt.Errorf("small: safe_ceiling_lines %d is negative", o.SafeCeilingLines)
	}
	if err := o.ValidateReview(workerProfile); err != nil {
		return err
	}
	planner := strings.TrimSpace(o.PlannerProfile)
	if planner != "" {
		if normalizeToken(o.Profile) == "" && normalizeToken(workerProfile) == "" {
			return fmt.Errorf("small: planner profile %q is configured, but worker profile is empty; set Options.Profile or task profile so self-planning can be ruled out", planner)
		}
		if matched, ok := matchingProfile(planner, o.Profile, workerProfile); ok {
			return fmt.Errorf("small: planner profile %q matches worker profile %q; sub-splitting requires a stronger distinct planner profile", planner, matched)
		}
	}
	return nil
}

// ValidateReview enforces that a profile never reviews itself at the end.
// An empty ReviewerProfile is valid: without a stronger reviewer, only tools
// and a human judge the end result. When ReviewerProfile is non-empty, at least
// one of Options.Profile or workerProfile must be set so self-review cannot
// bypass validation.
func (o Options) ValidateReview(workerProfile string) error {
	reviewer := strings.TrimSpace(o.ReviewerProfile)
	if reviewer == "" {
		return nil
	}
	if normalizeToken(o.Profile) == "" && normalizeToken(workerProfile) == "" {
		return fmt.Errorf("small: reviewer profile %q is configured, but worker profile is empty; set Options.Profile or task profile so self-review can be ruled out", reviewer)
	}
	if matched, ok := matchingProfile(reviewer, o.Profile, workerProfile); ok {
		return fmt.Errorf("small: reviewer profile %q matches worker profile %q; without a stronger reviewer, a profile must never review itself at the end", reviewer, matched)
	}
	return nil
}

// ValidateSplit checks whether JIT sub-splitting is permitted for workerProfile.
// Sub-splitting requires splitting to be enabled (depth <= 1), a configured
// stronger planner profile, and a planner distinct from the worker profile.
func (o Options) ValidateSplit(workerProfile string) error {
	if err := o.Validate(workerProfile); err != nil {
		return err
	}
	eff := o.Effective()
	if eff.MaxSplitDepth == 0 {
		return fmt.Errorf("small: JIT sub-splitting is disabled (max_split_depth = 0)")
	}
	if eff.PlannerProfile == "" {
		return fmt.Errorf("small: JIT sub-splitting requires a configured stronger planner profile; escalate instead")
	}
	return nil
}

// matchingProfile reports whether candidate equals any non-empty profile in
// targets (case-insensitive after trimming).
func matchingProfile(candidate string, targets ...string) (string, bool) {
	nc := normalizeToken(candidate)
	if nc == "" {
		return "", false
	}
	for _, t := range targets {
		if nt := normalizeToken(t); nt != "" && nt == nc {
			return strings.TrimSpace(t), true
		}
	}
	return "", false
}

func normalizeToken(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func normalizeTypes(types []string) []string {
	out := make([]string, 0, len(types))
	for _, t := range types {
		nt := normalizeToken(t)
		if nt != "" && !slices.Contains(out, nt) {
			out = append(out, nt)
		}
	}
	return out
}
