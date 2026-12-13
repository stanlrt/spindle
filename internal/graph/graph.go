// Package graph is spindle's step graph: pure functions that decide which
// steps are ready (Decide) and how a finished step changes the run's item
// state (Apply). It does no I/O: the engine feeds it facts and stores results.
package graph

import (
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/batches"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

// advisorRung is the ladder rung that retries the base model with the harness
// advisor on. The config package drops it when the capability is off.
const advisorRung = "advisor"

// Input is every fact Decide reads. The engine computes the maps (staleness,
// job states, infrastructure exits) before the call.
type Input struct {
	Run  *state.RunState
	Plan *plan.Plan
	Cfg  *config.Config
	Now  time.Time
	// Stale maps a step id to true when its stamped result is stale.
	Stale map[string]bool
	// BranchClasses is pathclass.Classify of the branch diff.
	BranchClasses map[string][]string
	Jobs          []jobs.Job
	// JobAlive, JobStale and JobState are keyed by job id. JobState is
	// jobs.State(job, Now).
	JobAlive map[string]bool
	JobStale map[string]bool
	JobState map[string]string
	// InfraExits maps a step id to the infrastructure exits of its jobs since
	// the step's last result (reading 5).
	InfraExits map[string]int
	// LeafChecks holds the plan-mode leaf size verdicts; QuickCheck is the
	// quick-mode verdict. A missing verdict counts as OK.
	LeafChecks map[model.TaskID]sizecheck.Verdict
	QuickCheck *sizecheck.Verdict
	// Batches is informational: no rule reads it.
	Batches    *batches.Result
	PlanErrors []error
	// DirtyPaths lists uncommitted paths outside Run.StartDirty.
	DirtyPaths []string
}

// Action is one ready step. Auto names the engine routine for auto steps
// (size-check, batches, commit). Inputs lists the report and log paths the
// step receives; Scope lists the paths a fix step may change.
type Action struct {
	Step   model.Step
	Auto   string
	Inputs []string
	Scope  []string
}

// Decision is the result of Decide. Waiting is non-empty only when Ready is
// empty. Done means the run has finished.
type Decision struct {
	Ready   []Action
	Waiting []string
	Done    bool
	// Phase is the run's top-level stage. Control steps never set it.
	Phase RunPhase
	// Alert is the most urgent nested state, nil when there is none.
	Alert    *Alert
	Progress Progress
}

// RunPhase is the stage of the earliest main-path rule whose condition is
// not yet met.
type RunPhase string

// The run phases, in run order.
const (
	RunPlanning  RunPhase = "planning"
	RunTasks     RunPhase = "tasks"
	RunFinal     RunPhase = "final"
	RunGates     RunPhase = "gates"
	RunFinishing RunPhase = "finishing"
	RunFinished  RunPhase = "finished"
)

// Alert kinds, most urgent first.
const (
	AlertNeedsYou = "needs-you"
	AlertIdle     = "idle"
	AlertLate     = "late"
	AlertQueued   = "queued"
)

// Alert is the most urgent nested state of a run: a step that needs the
// human, an idle job, a late step or a queued job. Reason is the step's
// reason text.
type Alert struct {
	Kind, Step, Reason string
}

// Progress counts planned steps, one unit each. Total may grow during a run.
type Progress struct {
	Done, Total int
}

// StartTier is the ladder rung a leaf's first implement attempt starts at.
// Each risk tag maps through cfg.Escalation.Start to a rung of the implementer
// ladder; a tag with no entry, or whose rung is not in this ladder, gives
// rung 1. The result is the highest rung over the tags (0 with none), clamped
// to the ladder.
func StartTier(cfg *config.Config, t *plan.Task) int {
	ladder := cfg.Ladder(model.RoleImplementer, t.Files)
	best := 0
	for _, tag := range t.Risk {
		rung := 1
		if name, ok := cfg.Escalation.Start[tag]; ok {
			if i := slices.Index(ladder, name); i >= 0 {
				rung = i
			}
		}
		best = max(best, rung)
	}
	if len(ladder) == 0 {
		return 0
	}
	return min(best, len(ladder)-1)
}
