package config

import (
	"slices"

	"github.com/stanlrt/spindle/internal/plan"
)

// PlanLimits returns the task-tree bounds the thresholds set and the allowed
// change types from [commit] types. Every plan validation goes through it.
// The vocabulary is a copy, so callers cannot change Commit.Types.
func (c *Config) PlanLimits() plan.Limits {
	l := c.Thresholds.planBounds()
	l.Vocab = &plan.Vocabulary{Types: slices.Clone(c.Commit.Types)}
	return l
}

// planBounds returns the task-tree bounds the thresholds set. It is the one
// place that maps threshold keys to plan.Limits fields.
func (t Thresholds) planBounds() plan.Limits {
	return plan.Limits{MaxDepth: t.MaxDepth, MaxChildren: t.MaxChildren, MaxLeaves: t.MaxLeaves}
}
