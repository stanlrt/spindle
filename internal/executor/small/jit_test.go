package small

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDecideJIT(t *testing.T) {
	baseOpts := Options{
		Profile:          "worker-small",
		MaxSplitDepth:    1,
		MinSliceLines:    300,
		SafeCeilingLines: 500,
		PlannerProfile:   "planner-strong",
		ReviewerProfile:  "reviewer-strong",
	}

	tests := []struct {
		name            string
		opts            Options
		req             JITRequest
		wantAction      JITAction
		wantSlices      int
		wantPlanner     string
		wantPinned      bool
		wantCompileGate bool
		wantMatched     []string
		wantReasonSub   string
	}{
		{
			name:          "direct run within safe ceiling",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 250},
			wantAction:    ActionRunDirect,
			wantReasonSub: "within safe ceiling",
		},
		{
			name:          "direct run at exact ceiling",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 500},
			wantAction:    ActionRunDirect,
			wantReasonSub: "within safe ceiling",
		},
		{
			name:          "direct run when no safe ceiling configured",
			opts:          Options{Profile: "worker-small"},
			req:           JITRequest{Depth: 0, EstimatedLines: 1200},
			wantAction:    ActionRunDirect,
			wantReasonSub: "no safe line ceiling",
		},
		{
			name:          "direct run at depth 1 when within ceiling",
			opts:          baseOpts,
			req:           JITRequest{Depth: 1, EstimatedLines: 350},
			wantAction:    ActionRunDirect,
			wantReasonSub: "within safe ceiling",
		},
		{
			name:            "1-level JIT sub-split with stronger planner",
			opts:            baseOpts,
			req:             JITRequest{Depth: 0, EstimatedLines: 900, SafeCeilingLines: 400},
			wantAction:      ActionSubSplit,
			wantSlices:      3,
			wantPlanner:     "planner-strong",
			wantPinned:      true,
			wantCompileGate: true,
			wantReasonSub:   "1-level JIT sub-split",
		},
		{
			name:            "1-level JIT sub-split with explicit planned slices",
			opts:            baseOpts,
			req:             JITRequest{Depth: 0, EstimatedLines: 800, SafeCeilingLines: 500, PlannedSlices: 2},
			wantAction:      ActionSubSplit,
			wantSlices:      2,
			wantPlanner:     "planner-strong",
			wantPinned:      true,
			wantCompileGate: true,
			wantReasonSub:   "2 slices",
		},
		{
			name:          "depth 1 already reached and oversized refuses deeper split",
			opts:          baseOpts,
			req:           JITRequest{Depth: 1, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "split depth 1",
		},
		{
			name:          "depth greater than max refuses even when small",
			opts:          baseOpts,
			req:           JITRequest{Depth: 2, EstimatedLines: 100},
			wantAction:    ActionEscalate,
			wantReasonSub: "exceeds maximum allowed depth",
		},
		{
			name: "max split depth above 1 refused",
			opts: Options{
				Profile:          "worker-small",
				MaxSplitDepth:    2,
				SafeCeilingLines: 500,
				PlannerProfile:   "planner-strong",
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "exceeds hard limit 1",
		},
		{
			name: "split disabled escalates when oversized",
			opts: Options{
				Profile:          "worker-small",
				DisableSplit:     true,
				SafeCeilingLines: 500,
				PlannerProfile:   "planner-strong",
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "split depth 0 (max 0)",
		},
		{
			name:          "micro-split below default min slice lines escalates",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 500, SafeCeilingLines: 400},
			wantAction:    ActionEscalate,
			wantReasonSub: "below min_slice_lines (300)",
		},
		{
			name: "custom min slice lines permits split",
			opts: Options{
				Profile:          "worker-small",
				MinSliceLines:    200,
				SafeCeilingLines: 400,
				PlannerProfile:   "planner-strong",
			},
			req:             JITRequest{Depth: 0, EstimatedLines: 500},
			wantAction:      ActionSubSplit,
			wantSlices:      2,
			wantPlanner:     "planner-strong",
			wantPinned:      true,
			wantCompileGate: true,
			wantReasonSub:   "1-level JIT sub-split",
		},
		{
			name:          "explicit planned slices below min slice lines escalates",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 900, PlannedSlices: 4},
			wantAction:    ActionEscalate,
			wantReasonSub: "below min_slice_lines",
		},
		{
			name:          "explicit planned slices still above ceiling escalates",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 1200, SafeCeilingLines: 500, PlannedSlices: 2},
			wantAction:    ActionEscalate,
			wantReasonSub: "above safe ceiling",
		},
		{
			name:          "explicit planned slices under 2 escalates",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 900, PlannedSlices: 1},
			wantAction:    ActionEscalate,
			wantReasonSub: "at least 2 slices",
		},
		{
			name: "missing stronger planner escalates when oversized",
			opts: Options{
				Profile:          "worker-small",
				SafeCeilingLines: 500,
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "stronger planner profile",
		},
		{
			name: "planner equal to worker profile escalates",
			opts: Options{
				Profile:          "worker-small",
				SafeCeilingLines: 500,
				PlannerProfile:   "Worker-Small",
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "matches worker profile",
		},
		{
			name: "planner configured with empty worker profile refused",
			opts: Options{
				PlannerProfile:   "planner-strong",
				SafeCeilingLines: 500,
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 900},
			wantAction:    ActionEscalate,
			wantReasonSub: "worker profile is empty",
		},
		{
			name: "reviewer configured with empty worker profile refused",
			opts: Options{
				ReviewerProfile:  "reviewer-strong",
				SafeCeilingLines: 500,
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 100},
			wantAction:    ActionEscalate,
			wantReasonSub: "worker profile is empty",
		},
		{
			name:          "default high-risk change type escalates even when small",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 80, ChangeTypes: []string{"Login", "docs"}},
			wantAction:    ActionEscalate,
			wantMatched:   []string{"login"},
			wantReasonSub: "high-risk change type",
		},
		{
			name:          "multiple default high-risk change types reported sorted",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 900, ChangeTypes: []string{"gates", "migrations", "payments"}},
			wantAction:    ActionEscalate,
			wantMatched:   []string{"gates", "migrations", "payments"},
			wantReasonSub: "gates, migrations, payments",
		},
		{
			name: "custom escalate types honored",
			opts: Options{
				Profile:          "worker-small",
				SafeCeilingLines: 500,
				EscalateTypes:    []string{"concurrency", "crypto"},
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 100, ChangeTypes: []string{"crypto"}},
			wantAction:    ActionEscalate,
			wantMatched:   []string{"crypto"},
			wantReasonSub: "crypto",
		},
		{
			name: "empty non-nil escalate types disables type escalation",
			opts: Options{
				Profile:          "worker-small",
				SafeCeilingLines: 500,
				EscalateTypes:    []string{},
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 100, ChangeTypes: []string{"login"}},
			wantAction:    ActionRunDirect,
			wantReasonSub: "within safe ceiling",
		},
		{
			name: "self-review misconfiguration refused",
			opts: Options{
				Profile:          "worker-small",
				ReviewerProfile:  "worker-small",
				SafeCeilingLines: 500,
			},
			req:           JITRequest{Depth: 0, EstimatedLines: 100},
			wantAction:    ActionEscalate,
			wantReasonSub: "never review itself",
		},
		{
			name: "self-review detected against request worker profile",
			opts: Options{
				ReviewerProfile: "profile-a",
			},
			req:           JITRequest{WorkerProfile: "Profile-A", Depth: 0, EstimatedLines: 100},
			wantAction:    ActionEscalate,
			wantReasonSub: "never review itself",
		},
		{
			name:          "negative depth refused",
			opts:          baseOpts,
			req:           JITRequest{Depth: -1, EstimatedLines: 100},
			wantAction:    ActionEscalate,
			wantReasonSub: "negative",
		},
		{
			name:          "negative estimated lines refused",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: -5},
			wantAction:    ActionEscalate,
			wantReasonSub: "negative",
		},
		{
			name:          "negative request safe ceiling refused",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 100, SafeCeilingLines: -10},
			wantAction:    ActionEscalate,
			wantReasonSub: "safe_ceiling_lines",
		},
		{
			name:          "negative request planned slices refused",
			opts:          baseOpts,
			req:           JITRequest{Depth: 0, EstimatedLines: 900, PlannedSlices: -2},
			wantAction:    ActionEscalate,
			wantReasonSub: "planned_slices",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.opts.DecideJIT(tc.req)
			if got.Action != tc.wantAction {
				t.Errorf("Action = %q, want %q (reason: %s)", got.Action, tc.wantAction, got.Reason)
			}
			if got.TargetSlices != tc.wantSlices {
				t.Errorf("TargetSlices = %d, want %d", got.TargetSlices, tc.wantSlices)
			}
			if got.PlannerProfile != tc.wantPlanner {
				t.Errorf("PlannerProfile = %q, want %q", got.PlannerProfile, tc.wantPlanner)
			}
			if got.RequirePinnedInterfaces != tc.wantPinned {
				t.Errorf("RequirePinnedInterfaces = %v, want %v", got.RequirePinnedInterfaces, tc.wantPinned)
			}
			if got.RequireCompileGate != tc.wantCompileGate {
				t.Errorf("RequireCompileGate = %v, want %v", got.RequireCompileGate, tc.wantCompileGate)
			}
			if !slices.Equal(got.MatchedEscalateTypes, tc.wantMatched) {
				t.Errorf("MatchedEscalateTypes = %v, want %v", got.MatchedEscalateTypes, tc.wantMatched)
			}
			if tc.wantReasonSub != "" && !strings.Contains(got.Reason, tc.wantReasonSub) {
				t.Errorf("Reason = %q, want substring %q", got.Reason, tc.wantReasonSub)
			}
		})
	}
}

func TestValidateOptionsAndGuards(t *testing.T) {
	t.Run("defaults are valid with no reviewer", func(t *testing.T) {
		opts := Options{Profile: "small-local"}
		if err := opts.Validate("small-local"); err != nil {
			t.Fatalf("Validate failed: %v", err)
		}
		eff := opts.Effective()
		if eff.MaxSplitDepth != 1 {
			t.Errorf("MaxSplitDepth = %d, want 1", eff.MaxSplitDepth)
		}
		if eff.MinSliceLines != 300 {
			t.Errorf("MinSliceLines = %d, want 300", eff.MinSliceLines)
		}
		if !slices.Equal(eff.EscalateTypes, DefaultEscalateTypes()) {
			t.Errorf("EscalateTypes = %v, want %v", eff.EscalateTypes, DefaultEscalateTypes())
		}
	})

	t.Run("ValidateSplit refuses missing, empty-worker, or same planner", func(t *testing.T) {
		if err := (Options{Profile: "small-a"}).ValidateSplit("small-a"); err == nil {
			t.Error("expected error when PlannerProfile is empty")
		}
		if err := (Options{PlannerProfile: "strong-b"}).ValidateSplit(""); err == nil || !strings.Contains(err.Error(), "worker profile is empty") {
			t.Errorf("expected empty-worker-profile error, got %v", err)
		}
		if err := (Options{Profile: "small-a", PlannerProfile: "small-a"}).ValidateSplit("small-a"); err == nil {
			t.Error("expected error when PlannerProfile matches Profile")
		}
		if err := (Options{PlannerProfile: "small-a"}).ValidateSplit("small-a"); err == nil {
			t.Error("expected error when PlannerProfile matches workerProfile")
		}
		if err := (Options{Profile: "small-a", PlannerProfile: "strong-b", DisableSplit: true}).ValidateSplit("small-a"); err == nil {
			t.Error("expected error when DisableSplit is true")
		}
		if err := (Options{Profile: "small-a", PlannerProfile: "strong-b"}).ValidateSplit("small-a"); err != nil {
			t.Errorf("unexpected error for distinct planner: %v", err)
		}
	})

	t.Run("ValidateReview allows empty or distinct reviewer and refuses self-review or empty worker", func(t *testing.T) {
		if err := (Options{Profile: "small-a"}).ValidateReview("small-a"); err != nil {
			t.Errorf("empty reviewer should be valid: %v", err)
		}
		if err := (Options{}).ValidateReview(""); err != nil {
			t.Errorf("empty reviewer with empty worker should be valid: %v", err)
		}
		if err := (Options{ReviewerProfile: "strong-r"}).ValidateReview(""); err == nil || !strings.Contains(err.Error(), "worker profile is empty") {
			t.Errorf("expected empty-worker-profile error, got %v", err)
		}
		if err := (Options{Profile: "small-a", ReviewerProfile: "strong-r"}).ValidateReview("small-a"); err != nil {
			t.Errorf("distinct reviewer should be valid: %v", err)
		}
		if err := (Options{Profile: "small-a", ReviewerProfile: "SMALL-A"}).ValidateReview(""); err == nil {
			t.Error("expected self-review error against Options.Profile")
		}
		if err := (Options{ReviewerProfile: "small-a"}).ValidateReview("small-a"); err == nil {
			t.Error("expected self-review error against workerProfile")
		}
	})

	t.Run("negative numeric options refused", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts Options
		}{
			{"negative command limit", Options{CommandLimit: -time.Second}},
			{"negative max split depth", Options{MaxSplitDepth: -1}},
			{"max split depth > 1", Options{MaxSplitDepth: 2}},
			{"negative min slice lines", Options{MinSliceLines: -10}},
			{"negative safe ceiling", Options{SafeCeilingLines: -1}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := tc.opts.Validate("small-a"); err == nil {
					t.Errorf("Validate(%+v) = nil, want error", tc.opts)
				}
			})
		}
	})
}
