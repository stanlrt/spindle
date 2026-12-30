package small

import (
	"fmt"
	"slices"
	"strings"
)

// JITAction is the execution routing decision for a unit of work under the
// small executor.
type JITAction string

const (
	// ActionRunDirect executes the unit directly in the small executor without
	// further sub-splitting.
	ActionRunDirect JITAction = "run_direct"
	// ActionSubSplit delegates 1-level JIT decomposition to the configured
	// stronger planner profile with pinned interfaces and a compile/typecheck
	// gate requirement.
	ActionSubSplit JITAction = "sub_split"
	// ActionEscalate refuses direct execution or sub-splitting and escalates
	// the task to a stronger executor.
	ActionEscalate JITAction = "escalate"
)

// JITRequest holds the measurable inputs evaluated by DecideJIT.
type JITRequest struct {
	// WorkerProfile names the profile executing this unit (falls back to
	// Options.Profile when empty).
	WorkerProfile string
	// Depth is the current sub-split nesting depth (0 for a top-level task,
	// 1 for a first-level sub-split leaf).
	Depth int
	// EstimatedLines is the estimated diff size in lines for this unit.
	EstimatedLines int
	// SafeCeilingLines overrides Options.SafeCeilingLines when > 0.
	SafeCeilingLines int
	// PlannedSlices optionally specifies the proposed number of child slices.
	// When 0, DecideJIT computes the minimum slice count needed to stay within
	// the safe ceiling (at least 2).
	PlannedSlices int
	// ChangeTypes lists change types matched by the unit (e.g. "login",
	// "payments", "migrations", "gates").
	ChangeTypes []string
}

// JITDecision is the outcome of DecideJIT.
type JITDecision struct {
	Action JITAction
	Reason string
	// PlannerProfile names the stronger planner profile for ActionSubSplit.
	PlannerProfile string
	// TargetSlices is the planned number of 1-level slices for ActionSubSplit.
	TargetSlices int
	// RequirePinnedInterfaces is true for ActionSubSplit: interfaces between
	// slices must be pinned before leaf execution begins.
	RequirePinnedInterfaces bool
	// RequireCompileGate is true for ActionSubSplit: slices must pass a
	// compile/typecheck gate before integration.
	RequireCompileGate bool
	// MatchedEscalateTypes lists the high-risk change types that triggered
	// escalation, sorted.
	MatchedEscalateTypes []string
}

// DecideJIT evaluates whether work should run directly, perform a 1-level JIT
// sub-split, or escalate to a stronger executor.
func (o Options) DecideJIT(req JITRequest) JITDecision {
	if err := o.Validate(req.WorkerProfile); err != nil {
		return JITDecision{
			Action: ActionEscalate,
			Reason: err.Error(),
		}
	}
	if req.Depth < 0 {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("small: split depth %d is negative", req.Depth),
		}
	}
	if req.EstimatedLines < 0 {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("small: estimated_lines %d is negative", req.EstimatedLines),
		}
	}
	if req.SafeCeilingLines < 0 {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("small: safe_ceiling_lines %d is negative", req.SafeCeilingLines),
		}
	}
	if req.PlannedSlices < 0 {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("small: planned_slices %d is negative", req.PlannedSlices),
		}
	}

	eff := o.Effective()

	if matched := matchedEscalateTypes(eff.EscalateTypes, req.ChangeTypes); len(matched) > 0 {
		return JITDecision{
			Action:               ActionEscalate,
			Reason:               fmt.Sprintf("high-risk change type(s) %s must escalate to a stronger executor instead of running or sub-splitting in small", strings.Join(matched, ", ")),
			MatchedEscalateTypes: matched,
		}
	}

	if req.Depth > eff.MaxSplitDepth {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("split depth %d exceeds maximum allowed depth %d; escalate instead of recursing deeper", req.Depth, eff.MaxSplitDepth),
		}
	}

	ceiling := eff.SafeCeilingLines
	if req.SafeCeilingLines > 0 {
		ceiling = req.SafeCeilingLines
	}

	if ceiling == 0 || req.EstimatedLines <= ceiling {
		reason := fmt.Sprintf("estimated diff (%d lines) is within safe ceiling (%d lines); run directly", req.EstimatedLines, ceiling)
		if ceiling == 0 {
			reason = "no safe line ceiling configured; run directly"
		}
		return JITDecision{
			Action: ActionRunDirect,
			Reason: reason,
		}
	}

	// Estimated diff exceeds the safe ceiling: either 1-level sub-split or escalate.
	if req.Depth >= eff.MaxSplitDepth {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("estimated diff (%d lines) exceeds safe ceiling (%d lines) at split depth %d (max %d); escalate instead of splitting deeper", req.EstimatedLines, ceiling, req.Depth, eff.MaxSplitDepth),
		}
	}

	if err := o.ValidateSplit(req.WorkerProfile); err != nil {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("estimated diff (%d lines) exceeds safe ceiling (%d lines), but sub-split is refused: %v", req.EstimatedLines, ceiling, err),
		}
	}

	targetSlices := req.PlannedSlices
	if targetSlices == 0 {
		// Minimum slice count that brings each slice within ceiling (at least 2).
		targetSlices = max(2, (req.EstimatedLines+ceiling-1)/ceiling)
	}
	if targetSlices < 2 {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("sub-split requires at least 2 slices (got %d); escalate instead", targetSlices),
		}
	}

	avgSliceLines := req.EstimatedLines / targetSlices
	if avgSliceLines < eff.MinSliceLines {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("splitting %d lines into %d slices yields ~%d lines per slice, below min_slice_lines (%d); escalate instead of micro-splitting", req.EstimatedLines, targetSlices, avgSliceLines, eff.MinSliceLines),
		}
	}

	maxSliceLines := (req.EstimatedLines + targetSlices - 1) / targetSlices
	if maxSliceLines > ceiling {
		return JITDecision{
			Action: ActionEscalate,
			Reason: fmt.Sprintf("splitting %d lines into %d slices still leaves ~%d lines per slice above safe ceiling (%d); escalate instead", req.EstimatedLines, targetSlices, maxSliceLines, ceiling),
		}
	}

	return JITDecision{
		Action:                  ActionSubSplit,
		Reason:                  fmt.Sprintf("estimated diff (%d lines) exceeds safe ceiling (%d lines); perform 1-level JIT sub-split into %d slices via planner %q with pinned interfaces and compile/typecheck gate", req.EstimatedLines, ceiling, targetSlices, eff.PlannerProfile),
		PlannerProfile:          eff.PlannerProfile,
		TargetSlices:            targetSlices,
		RequirePinnedInterfaces: true,
		RequireCompileGate:      true,
	}
}

func matchedEscalateTypes(configured, actual []string) []string {
	if len(configured) == 0 || len(actual) == 0 {
		return nil
	}
	var matched []string
	for _, ct := range normalizeTypes(actual) {
		if slices.Contains(configured, ct) {
			matched = append(matched, ct)
		}
	}
	slices.Sort(matched)
	return matched
}
