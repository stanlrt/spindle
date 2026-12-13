package config

import "github.com/stanlrt/spindle/internal/plan"

// PlanLimits returns the task-tree bounds the thresholds set. It is the one
// place that maps threshold keys to plan.Limits fields.
func (t Thresholds) PlanLimits() plan.Limits {
	return plan.Limits{MaxDepth: t.MaxDepth, MaxChildren: t.MaxChildren, MaxLeaves: t.MaxLeaves}
}
