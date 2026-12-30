// Package graph is spindle's step graph: pure functions that decide which
// steps are ready (Decide) and how a finished step changes the run's item
// state (Apply). It does no I/O: the engine feeds it facts and stores results.
package graph

import (
	"time"

	"github.com/stanlrt/spindle/internal/batches"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
)

// Input is every fact Decide reads. The engine computes the maps (staleness,
// job states, infrastructure exits) before the call.
type Input struct {
	Run  *state.RunState
	Plan *plan.Plan
	Cfg  *config.Config
	Now  time.Time
	// Stale maps a step id to true when its stamped result is stale.
	Stale map[string]bool
	// Unseen maps a finished task or final review to the files the next commit
	// on it would take and that it has not seen as they are now. Such a review
	// is in Stale too, unless its findings need a wave first (AwaitsWave).
	Unseen map[string][]string
	// Changed maps a finished stamped step in Stale to the files of its scope
	// that changed since its result.
	Changed map[string][]string
	// WaveFiles lists the files the next final commit would take.
	WaveFiles []string
	// BranchClasses is pathclass.Classify of the branch diff.
	BranchClasses map[string][]string
	Jobs          []jobs.Job
	// JobAlive and JobState are keyed by job id. JobState is
	// jobs.State(job, Now).
	JobAlive map[string]bool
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
	// PlanFacts describes the plan file as it is now and any proposed plan.
	PlanFacts PlanFacts
	// Head is HEAD's commit.
	Head string
	// ScopeTrees maps a step id to the tree of its stamp scope.
	ScopeTrees map[string]string
}

// Action is one ready step. Auto names the engine routine for auto steps
// (size-check, batches, commit). Inputs lists the report and log paths the
// step receives; Scope lists the paths a fix step may change.
type Action struct {
	Step   model.Step
	Auto   string
	Inputs []string
	Scope  []string
	// Base is the review base of a final re-review after the gates (F44).
	Base string `json:",omitempty"`
	// Reruns is the state.StepRecord.Reruns of a review this action starts.
	// Changed lists the files that make it run again.
	Reruns  int      `json:",omitempty"`
	Changed []string `json:",omitempty"`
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
	// JobLines holds one fact per command step that waits on a live job:
	// queued, idle or running. It is set wherever a wait line for the job
	// is built, and stays set when Ready is non-empty and Waiting is
	// cleared; printers show it only with WAIT.
	JobLines []JobLine
	// Held lists steps the engine holds back; the engine fills it, Decide
	// never sets it.
	Held []string
	// Effects lists the run effects the engine performs for this pass.
	Effects []RunEffect `json:",omitempty"`
	// PlanNote is the plan: line of planfile.invalid.
	PlanNote string `json:",omitempty"`
	// Undispatched lists the candidates for the dispatch block (F47).
	Undispatched []string `json:",omitempty"`
}

// JobLine is the fact behind a command step's wait line: the step, its live
// job and the job's deadline. Queued is set for a queued job with the queue
// reason in Reason; Idle holds what an idle job waits on.
type JobLine struct {
	Step, Job    string
	Deadline     time.Time
	Queued       bool
	Reason, Idle string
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

// StartTier is the ladder rung a leaf's first implement attempt starts at; it
// delegates to cfg.StartTier.
func StartTier(cfg *config.Config, t *plan.Task) int {
	return cfg.StartTier(t.Risk, t.Files)
}
