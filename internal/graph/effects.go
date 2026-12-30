package graph

import (
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// RunEffectKind names a run effect the engine performs after a chart pass.
type RunEffectKind string

// The run effect kinds.
const (
	RunEffectAdoptPlan       RunEffectKind = "adopt-plan"
	RunEffectArchiveStep     RunEffectKind = "archive-step"
	RunEffectWriteQuestion   RunEffectKind = "write-question"
	RunEffectRetryPlanCommit RunEffectKind = "retry-plan-commit"
	RunEffectLedger          RunEffectKind = "ledger"
)

// RunEffect is one effect a chart action asks the engine to perform. Each
// effect is idempotent (S17.8): a crash after it and a replayed pass leave
// the same result. The engine keys ledger effects, so a replayed pass does
// not append the same event twice.
//
// Step names the step the effect concerns; Hash and Proposed name the plan
// to adopt. Rename also renames the record's brief and report files to
// Suffix (D33): __e<episode>, or __e<episode>i<k> for an interrupted episode.
// The action that emits the effect computes Suffix, so the effect never reads
// chart fields a later action of the same pass changed. Remove deletes the
// record instead of archiving it; Stale sets StalePlanReview and ends its
// moot chase. Question lists the option actions of the question to write.
// Unchanged marks a question raised because the last fix wave changed no open
// finding (R7). Event is the ledger event of a RunEffectLedger.
type RunEffect struct {
	Kind                  RunEffectKind
	Step                  string
	Hash                  string
	Proposed              string
	Rename, Remove, Stale bool
	Suffix                string
	Question              []string
	Unchanged             bool
	Event                 state.LedgerEvent
}

// The run event names (S17.3). The first six are fact and internal events;
// the rest are condition events Decide raises on item and parent instances
// on every pass while their condition holds.
const (
	EvEditStepStarted = "edit-step-started"
	EvPlanEdited      = "plan-edited"
	EvEditStepDone    = "edit-step-done"
	EvStepDone        = "step-done"
	EvPlanAdopted     = "plan-adopted"
	EvEmitted         = "emitted"

	EvDispatch        = "dispatch"
	EvCheckStale      = "check-stale"
	EvReviewStale     = "review-stale"
	EvContextCap      = "context-cap"
	EvCapAgain        = "cap-again"
	EvStepLost        = "step-lost"
	EvChildrenDone    = "children-done"
	EvChildrenPending = "children-pending"
)

// RunEvent is one event of a chart pass. Name is one of the Ev names; the
// other fields are its payload (S17.3): the step, the step's status, the
// plan change kind, whether every added file is grantable, whether the live
// plan differs from the adopted plan, and whether the live plan is valid.
type RunEvent struct {
	Name      string
	Step      string
	Status    model.Status
	Kind      plan.ChangeKind
	Grantable bool
	Changed   bool
	Valid     bool
}

// PlanFacts are the plan file facts of a pass. Input.Plan is the adopted
// plan; Live is the plan file as it is now, with its hash and its parse and
// validation errors. Proposed is a plan proposed at ProposedPath, with its
// hash and errors. An empty LiveHash or a nil Live means the live plan is
// unknown, and no plan-edited event fires.
//
// AdoptedUnknown is set when the adopted text the engine finds (the copy of
// the plan version, else the live file, HEAD or BaseCommit) does not have
// hash Run.PlanHash, so Input.Plan is not the adopted plan. A live or
// proposed plan whose hash differs from Run.PlanHash is then a structural
// change (S17.8).
type PlanFacts struct {
	LiveHash       string
	Live           *plan.Plan
	LiveErrs       []error
	ProposedPath   string
	ProposedHash   string
	Proposed       *plan.Plan
	ProposedErrs   []error
	AdoptedUnknown bool
}

// The option actions of human/fix-waves (D17).
const (
	ActionWave    = "wave"
	ActionStop    = "stop"
	ActionAbandon = "abandon"
)

// FixWavesActions returns the option actions of the human/fix-waves question:
// wave and stop, or wave and abandon when a red gate is among the causes,
// since a red gate is never accepted (D17).
func FixWavesActions(gateCause bool) []string {
	if gateCause {
		return []string{ActionWave, ActionAbandon}
	}
	return []string{ActionWave, ActionStop}
}
