package graph

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// runRoot is the root state of the run chart: a parallel state whose regions
// are main, plan, planfile, plancommit and liveness (S17.2).
const runRoot = "run"

// The states of the plan, planfile and plancommit regions (S17.2).
const (
	statePlan          = "plan"
	statePlanUnrev     = "plan.unreviewed"
	statePlanReviewing = "plan.reviewing"
	statePlanAgent     = "plan.reviewing.agent"
	statePlanHuman     = "plan.reviewing.human"
	statePlanApproved  = "plan.approved"
	statePlanEditing   = "plan.editing"
	statePlanDone      = "plan.done"

	statePlanfile        = "planfile"
	statePlanfileValid   = "planfile.valid"
	statePlanfileInvalid = "planfile.invalid"
	statePlanfileDone    = "planfile.done"

	statePlancommit       = "plancommit"
	statePlancommitOK     = "plancommit.ok"
	statePlancommitFailed = "plancommit.failed"
	statePlancommitDone   = "plancommit.done"
)

// The main states the plan regions read (S17.2; mainRegion and finishRegion build them).
const (
	stateMainPlanningChecking  = "main.planning.checking"
	stateMainPlanningReviewing = "main.planning.reviewing"
	stateMainFinished          = "main.finished"
)

// planReviewCap is the number of plan-review rounds after which a fix is
// adopted without another agent review (G4).
const planReviewCap = 2

// runEvents are the fact and internal events of the run chart (S17.3).
var runEvents = []string{EvEditStepStarted, EvPlanEdited, EvEditStepDone, EvStepDone, EvPlanAdopted, EvEmitted}

// The texts of the plan region's ledger lines.
const (
	ReplanKeptText      = "replan kept the plan; done steps stay"
	reviewFixBookkeep   = "bookkeeping-only plan fix adopted without re-review"
	editBookkeep        = "bookkeeping-only plan edit adopted without re-review"
	editBookkeepUnrev   = "bookkeeping-only plan edit adopted before the first plan review, which covers it"
	reviewFixProse      = "prose-only plan fix adopted without re-review"
	editProse           = "prose-only plan edit adopted without re-review"
	editProseUnrev      = "prose-only plan edit adopted before the first plan review, which covers it"
	reviewSkipped       = "plan review skipped: [review] plan = \"" + config.PlanReviewNever + "\""
	replanProse         = "prose-only replan adopted without re-review"
	filesAddedTail      = "adopted without re-review; running and finished steps of those tasks stay"
	filesAddedUnrevTail = "adopted before the first plan review, which covers them; running and finished steps of those tasks stay"
	planReviewHumanText = "the plan reviewer needs a human decision"
)

type runGuard = chart.Guard[*runCtx]
type runAction = chart.Action[*runCtx]

// active reports whether state or a descendant is active.
func (c *runCtx) active(st string) bool { return c.chart != nil && chart.In(c.chart.Config, st) }

// review returns the stored plan-review episode.
func (c *runCtx) review() *state.ReviewEpisode { return &c.chart.Review }

// planReviewDue reports that plan.reviewing.agent emits plan-review: no plan
// commit failed, the size check is over and every leaf passes it.
func (c *runCtx) planReviewDue() bool {
	return !c.planCommitFailed() && !c.active(stateMainPlanningChecking) && c.sizeOK()
}

// planCommitFailed reports In(plancommit.failed): while it holds, the main
// and plan activities emit nothing (S17.2).
func (c *runCtx) planCommitFailed() bool { return c.active(statePlancommitFailed) }

// stepDone reports a step-done event of step with status.
func (c *runCtx) stepDone(step string, status model.Status) bool {
	return c.ev.Name == EvStepDone && c.ev.Step == step && c.ev.Status == status
}

// liveChange classifies the live plan against the adopted plan. An unknown
// or unparsed live plan is no change; a live plan whose hash differs from an
// adopted text that cannot be found is structural (S17.8).
func (c *runCtx) liveChange() plan.Change {
	pf := c.in.PlanFacts
	if pf.LiveHash == "" || pf.Live == nil || pf.LiveHash == c.in.Run.PlanHash {
		return plan.Change{Kind: plan.ChangeNone}
	}
	return classifyAdopted(c.in, pf.Live)
}

// liveKnownInvalid reports a known live plan that does not parse or fails
// plan check. An unknown live plan counts as valid.
func (c *runCtx) liveKnownInvalid() bool {
	pf := c.in.PlanFacts
	if len(pf.LiveErrs) > 0 {
		return true
	}
	return pf.LiveHash != "" && pf.Live == nil
}

// reviewFix is the change a plan-review fixed result proposes: the proposed
// plan when one differs from the adopted plan (it wins over a live edit,
// D10), else the live edit. ok is false when neither exists.
type reviewFix struct {
	change   plan.Change
	hash     string
	proposed string
	valid    bool
	ok       bool
}

func (c *runCtx) reviewFix() reviewFix {
	pf := c.in.PlanFacts
	adopted := c.in.Run.PlanHash
	if pf.ProposedHash != "" && pf.ProposedHash != adopted {
		f := reviewFix{hash: pf.ProposedHash, proposed: pf.ProposedPath, ok: true,
			valid: len(pf.ProposedErrs) == 0 && pf.Proposed != nil}
		f.change = classifyAdopted(c.in, pf.Proposed)
		return f
	}
	if pf.LiveHash != "" && pf.LiveHash != adopted {
		f := reviewFix{hash: pf.LiveHash, ok: true, valid: !c.liveKnownInvalid()}
		f.change = classifyAdopted(c.in, pf.Live)
		return f
	}
	return reviewFix{change: plan.Change{Kind: plan.ChangeNone}, valid: true}
}

// The edit-step-done payload, with Changed narrowed to a classified change:
// a whitespace-only replan (Classify none) keeps the plan (G56).
func (c *runCtx) editChanged() bool {
	return c.ev.Changed && c.ev.Valid && c.liveChange().Kind != plan.ChangeNone
}
func (c *runCtx) editKept() bool    { return c.ev.Valid && !c.editChanged() }
func (c *runCtx) editInvalid() bool { return !c.ev.Valid }

// editGrantable reports a bookkeeping or prose change, or a files-added
// change whose every file is grantable.
func (c *runCtx) editGrantable() bool {
	ch := c.liveChange()
	if noReviewKind(ch.Kind) {
		return true
	}
	return ch.Kind == plan.ChangeFilesAdded && grantable(c.in, ch.Added)
}

// noReviewKind reports a change kind that never opens a plan review:
// bookkeeping or prose.
func noReviewKind(k plan.ChangeKind) bool {
	return k == plan.ChangeBookkeeping || k == plan.ChangeProse
}

// planReviewMode is the [review] plan setting; no config or an empty setting
// is always.
func (c *runCtx) planReviewMode() string {
	if c.in.Cfg == nil || c.in.Cfg.Review.Plan == "" {
		return config.PlanReviewAlways
	}
	return c.in.Cfg.Review.Plan
}

// reReviews reports that a plan edit or fix after the run-start review can
// open a plan review ([review] plan = always).
func (c *runCtx) reReviews() bool { return c.planReviewMode() == config.PlanReviewAlways }

// noReviewText is the ruling of an edit or fix that [review] plan adopts
// without a review.
func (c *runCtx) noReviewText(what string) string {
	return fmt.Sprintf("%s adopted without review: [review] plan = %q", what, c.planReviewMode())
}

// fixReviewed reports a fix that opens a re-review: a change that is not
// none, bookkeeping or prose, while [review] plan = always or in the
// run-start episode, which with initial runs its re-review rounds as always.
func (c *runCtx) fixReviewed(f reviewFix) bool {
	return f.change.Kind != plan.ChangeNone && !noReviewKind(f.change.Kind) &&
		(c.reReviews() || c.review().Episode <= 1)
}

// adoptsWithoutReview reports that fix f is a real change, valid, and not
// reviewed again: its adoption needs no plan re-review.
func (c *runCtx) adoptsWithoutReview(f reviewFix) bool {
	return f.ok && f.valid && f.change.Kind != plan.ChangeNone && !c.fixReviewed(f)
}

// sizeOK reports that every leaf passes its size check (a missing verdict
// counts as OK).
func (c *runCtx) sizeOK() bool {
	if c.quick {
		return c.in.QuickCheck == nil || c.in.QuickCheck.OK
	}
	for _, v := range c.in.LeafChecks {
		if !v.OK {
			return false
		}
	}
	return true
}

// workInFlight reports a running record other than a human step, or an
// alive job.
func (c *runCtx) workInFlight() bool {
	for _, id := range sortedIDs(c.in.Run.Steps) {
		if r := c.in.Run.Steps[id]; r.State == state.StepRunning && !IsHumanStep(id) {
			return true
		}
	}
	for _, j := range c.in.Jobs {
		if c.in.JobAlive[j.ID] {
			return true
		}
	}
	return false
}

// addNote appends a line to the pass's plan note.
func (c *runCtx) addNote(s string) {
	if c.planNote == "" {
		c.planNote = s
		return
	}
	c.planNote += "; " + s
}

// adopt asks the engine to adopt the plan with hash (and the proposed plan
// at proposed, when it wins) and raises plan-adopted with the kind.
func (c *runCtx) adopt(step, hash, proposed string, kind plan.ChangeKind) {
	if hash == "" {
		return
	}
	c.effect(RunEffect{Kind: RunEffectAdoptPlan, Step: step, Hash: hash, Proposed: proposed})
	c.raise(RunEvent{Name: EvPlanAdopted, Step: step, Kind: kind})
}

// adoptLive adopts the live plan with the live change kind.
func (c *runCtx) adoptLive(step string) {
	c.adopt(step, c.in.PlanFacts.LiveHash, "", c.liveChange().Kind)
}

// ruling logs an engine ruling.
func (c *runCtx) ruling(step, text string) { c.ledger(state.KindRuling, step, text) }

// filesAddedText names the tasks and files of a files-added change, then the
// ruling's tail (what the adoption means).
func filesAddedText(added map[model.TaskID][]string, tail string) string {
	tasks := make([]model.TaskID, 0, len(added))
	for t := range added {
		tasks = append(tasks, t)
	}
	slices.Sort(tasks)
	parts := make([]string, 0, len(tasks))
	for _, t := range tasks {
		parts = append(parts, fmt.Sprintf("task %s: %s", t, strings.Join(added[t], ", ")))
	}
	return "files added (" + strings.Join(parts, "; ") + ") " + tail
}

// The guards of the S17.4 tables.
var (
	plgInPlanningReviewing = runGuard{Name: "In(main.planning.reviewing); [review] plan != never", Fn: func(c *runCtx) bool {
		return c.active(stateMainPlanningReviewing) && c.planReviewMode() != config.PlanReviewNever
	}}
	// With never, the plan is approved once main leaves planning.checking;
	// a replan that sends the plan back to unreviewed is approved again.
	plgSkipReview = runGuard{Name: "[review] plan = never; not In(main.planning.checking)", Fn: func(c *runCtx) bool {
		return c.planReviewMode() == config.PlanReviewNever && !c.active(stateMainPlanningChecking)
	}}
	plgInFinished = runGuard{Name: "In(main.finished)", Fn: func(c *runCtx) bool { return c.active(stateMainFinished) }}

	plgReviewPass = runGuard{Name: "plan-review pass", Fn: func(c *runCtx) bool { return c.stepDone(PlanReviewStep, model.StatusPass) }}
	// A fixed result is a fix only when it changes the plan (ok and a
	// change kind that is not none): an empty fix is no fix (done refuses it).
	plgFixNoReReview = runGuard{Name: "plan-review fixed; change valid; bookkeeping or prose, or [review] plan != always after the run-start episode", Fn: func(c *runCtx) bool {
		f := c.reviewFix()
		return c.stepDone(PlanReviewStep, model.StatusFixed) && c.adoptsWithoutReview(f)
	}}
	plgFixReReview = runGuard{Name: "plan-review fixed; change valid; [review] plan = always, or the run-start episode; Round + 1 < 2", Fn: func(c *runCtx) bool {
		f := c.reviewFix()
		return c.stepDone(PlanReviewStep, model.StatusFixed) && f.ok && f.valid && c.fixReviewed(f) && c.review().Round+1 < planReviewCap
	}}
	plgFixCap = runGuard{Name: "plan-review fixed; change valid; [review] plan = always, or the run-start episode; Round + 1 >= 2", Fn: func(c *runCtx) bool {
		f := c.reviewFix()
		return c.stepDone(PlanReviewStep, model.StatusFixed) && f.ok && f.valid && c.fixReviewed(f) && c.review().Round+1 >= planReviewCap
	}}
	plgReviewNeedsHuman = runGuard{Name: "plan-review needs-human", Fn: func(c *runCtx) bool { return c.stepDone(PlanReviewStep, model.StatusNeedsHuman) }}
	plgHumanAnswered    = runGuard{Name: "human/plan-review answered", Fn: func(c *runCtx) bool {
		return c.stepDone(HumanPlanReviewStep, model.StatusAnswered)
	}}

	plgEditBookkeeping = runGuard{Name: "bookkeeping or prose", Fn: func(c *runCtx) bool { return noReviewKind(c.ev.Kind) }}
	plgEditGrantable   = runGuard{Name: "files-added; every added file grantable", Fn: func(c *runCtx) bool {
		return c.ev.Kind == plan.ChangeFilesAdded && c.ev.Grantable
	}}
	plgEditNoReview = runGuard{Name: "files-added with a file not grantable, or structural; [review] plan != always", Fn: func(c *runCtx) bool {
		return (c.ev.Kind == plan.ChangeFilesAdded && !c.ev.Grantable || c.ev.Kind == plan.ChangeStructural) && !c.reReviews()
	}}
	plgEditNotGrantable = runGuard{Name: "files-added; a file not grantable; [review] plan = always", Fn: func(c *runCtx) bool {
		return c.ev.Kind == plan.ChangeFilesAdded && !c.ev.Grantable && c.reReviews()
	}}
	plgEditStructural = runGuard{Name: "structural; [review] plan = always", Fn: func(c *runCtx) bool {
		return c.ev.Kind == plan.ChangeStructural && c.reReviews()
	}}

	plgKeptInterrupted = runGuard{Name: "plan unchanged and valid; episode interrupted", Fn: func(c *runCtx) bool {
		return c.editKept() && c.review().Interrupted
	}}
	plgKeptFirst = runGuard{Name: "plan unchanged and valid; not interrupted; Review.Episode == 0", Fn: func(c *runCtx) bool {
		return c.editKept() && !c.review().Interrupted && c.review().Episode == 0
	}}
	plgKeptReviewed = runGuard{Name: "plan unchanged and valid; not interrupted; Review.Episode > 0", Fn: func(c *runCtx) bool {
		return c.editKept() && !c.review().Interrupted && c.review().Episode > 0
	}}
	plgChangedFirst = runGuard{Name: "plan changed and valid; Review.Episode == 0", Fn: func(c *runCtx) bool {
		return c.editChanged() && !c.review().Interrupted && c.review().Episode == 0
	}}
	plgChangedInterrupted = runGuard{Name: "plan changed and valid; episode interrupted", Fn: func(c *runCtx) bool {
		return c.editChanged() && c.review().Interrupted
	}}
	plgChangedGrantable = runGuard{Name: "plan changed and valid; Review.Episode > 0; bookkeeping, prose, or files-added with every file grantable, or [review] plan != always", Fn: func(c *runCtx) bool {
		return c.editChanged() && !c.review().Interrupted && c.review().Episode > 0 && (c.editGrantable() || !c.reReviews())
	}}
	plgChangedOther = runGuard{Name: "plan changed and valid; Review.Episode > 0; any other change; [review] plan = always", Fn: func(c *runCtx) bool {
		return c.editChanged() && !c.review().Interrupted && c.review().Episode > 0 && !c.editGrantable() && c.reReviews()
	}}
	plgInvalidInterrupted = runGuard{Name: "live plan invalid; episode interrupted", Fn: func(c *runCtx) bool {
		return c.editInvalid() && c.review().Interrupted
	}}
	plgInvalidFirst = runGuard{Name: "live plan invalid; not interrupted; Review.Episode == 0", Fn: func(c *runCtx) bool {
		return c.editInvalid() && !c.review().Interrupted && c.review().Episode == 0
	}}
	plgInvalidReviewed = runGuard{Name: "live plan invalid; not interrupted; Review.Episode > 0", Fn: func(c *runCtx) bool {
		return c.editInvalid() && !c.review().Interrupted && c.review().Episode > 0
	}}

	plgLiveInvalid = runGuard{Name: "live plan known and invalid", Fn: func(c *runCtx) bool { return c.liveKnownInvalid() }}
	plgLiveValid   = runGuard{Name: "live plan valid or unknown", Fn: func(c *runCtx) bool { return !c.liveKnownInvalid() }}

	plgCommitFailed   = runGuard{Name: `AutoFailures["plan-commit"] set`, Fn: func(c *runCtx) bool { _, ok := c.in.Run.AutoFailures[PlanCommitStep]; return ok }}
	plgCommitAnswered = runGuard{Name: "human/auto-plan-commit answered", Fn: func(c *runCtx) bool {
		return c.stepDone(HumanAutoStep(PlanCommitStep), model.StatusAnswered)
	}}
)

// The actions of the S17.4 tables.
var (
	plaReviewingEntry = runAction{Name: "resume an interrupted episode, or start a new one", Fn: func(c *runCtx) {
		r := c.review()
		if r.Interrupted {
			r.Interrupted = false
			return
		}
		prev := c.in.Run.Steps[PlanReviewStep]
		// D33: the finished episode's files take its own number, so the
		// suffix is captured before the new episode starts.
		suffix := fmt.Sprintf("__e%d", r.Episode)
		r.Episode++
		r.Round = 0
		r.Interruptions = 0
		if prev != nil && prev.State == state.StepDone {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: PlanReviewStep, Rename: true, Remove: true, Suffix: suffix})
		}
	}}
	plaAdoptEdit  = runAction{Name: "adopt", Fn: func(c *runCtx) { c.adopt("", c.in.PlanFacts.LiveHash, "", c.ev.Kind) }}
	plaRulingEdit = runAction{Name: "ruling for an edit adopted without review", Fn: editRuling}
	// plaRulingEditUnrev is the ruling of an edit adopted before the first
	// plan review: that review has not started and covers the edit, so the
	// edit is not adopted without a re-review. With [review] plan = never no
	// review covers it: the ruling is that of an edit adopted without review.
	plaRulingEditUnrev = runAction{Name: "ruling for an edit adopted before the first review", Fn: func(c *runCtx) {
		if c.planReviewMode() == config.PlanReviewNever {
			editRuling(c)
			return
		}
		switch c.ev.Kind {
		case plan.ChangeBookkeeping:
			c.ruling("", editBookkeepUnrev)
		case plan.ChangeProse:
			c.ruling("", editProseUnrev)
		case plan.ChangeFilesAdded:
			c.ruling("", filesAddedText(c.liveChange().Added, filesAddedUnrevTail))
		case plan.ChangeNone, plan.ChangeStructural:
		}
	}}
	// plaRulingReplan is the ruling of a replan adopted without review: a
	// prose replan, or one that [review] plan adopts without review. A
	// bookkeeping or grantable files-added replan has none.
	plaRulingReplan = runAction{Name: "ruling for a prose replan, or when [review] plan skips the review", Fn: func(c *runCtx) {
		switch {
		case c.liveChange().Kind == plan.ChangeProse:
			c.ruling(c.ev.Step, replanProse)
		case !c.editGrantable():
			c.ruling(c.ev.Step, c.noReviewText("replanned plan"))
		}
	}}
	// plaRefusalNote notes why a files-added edit or replan opens a plan
	// review: the first file not granted and, when another unfinished leaf
	// declares it, that owning task (R16).
	plaRefusalNote = runAction{Name: "note why a files-added change is not granted", Fn: func(c *runCtx) {
		if ch := c.liveChange(); ch.Kind == plan.ChangeFilesAdded {
			if why := grantRefusal(c.in, ch.Added); why != "" {
				c.ledger(state.KindNote, c.ev.Step, filesAddedText(ch.Added, "need a plan review: "+why))
			}
		}
	}}
	plaRulingSkip = runAction{Name: "ruling: " + reviewSkipped, Fn: func(c *runCtx) { c.ruling("", reviewSkipped) }}
	plaAdoptFix   = runAction{Name: "adopt the review fix", Fn: func(c *runCtx) {
		f := c.reviewFix()
		c.adopt(PlanReviewStep, f.hash, f.proposed, f.change.Kind)
	}}
	plaRulingFix = runAction{Name: "ruling for a fix adopted without re-review", Fn: func(c *runCtx) {
		switch k := c.reviewFix().change.Kind; {
		case k == plan.ChangeBookkeeping:
			c.ruling(PlanReviewStep, reviewFixBookkeep)
		case k == plan.ChangeProse:
			c.ruling(PlanReviewStep, reviewFixProse)
		default:
			c.ruling(PlanReviewStep, c.noReviewText("plan fix"))
		}
	}}
	plaRound   = runAction{Name: "Round + 1", Fn: func(c *runCtx) { c.review().Round++ }}
	plaCapNote = runAction{Name: "plan review cap note", Fn: func(c *runCtx) {
		text := fmt.Sprintf("plan review cap reached: fix of round %d not re-reviewed by an agent", c.review().Round)
		c.ruling(PlanReviewStep, text)
		c.addNote(text)
	}}
	plaInterrupt = runAction{Name: "mark the episode interrupted; archive the running plan-review", Fn: func(c *runCtx) {
		r := c.review()
		r.Interrupted = true
		r.Interruptions++
		if p := c.in.Run.Steps[PlanReviewStep]; p != nil && p.State == state.StepRunning {
			c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: PlanReviewStep, Rename: true, Stale: true,
				Suffix: fmt.Sprintf("__e%di%d", r.Episode, r.Interruptions)})
		}
	}}
	plaReplanKept = runAction{Name: "ledger: " + ReplanKeptText, Fn: func(c *runCtx) {
		task, _ := TaskReplanID(c.ev.Step)
		c.effect(RunEffect{Kind: RunEffectLedger, Step: c.ev.Step,
			Event: state.LedgerEvent{Kind: state.KindReplanKept, Step: c.ev.Step, Task: task, Text: ReplanKeptText}})
	}}
	plaReplanAdopt = runAction{Name: "adopt once; archive the replanned task's records; PlanReviews = 0; recompute the start tier", Fn: func(c *runCtx) {
		c.adoptLive(c.ev.Step)
		task, ok := TaskReplanID(c.ev.Step)
		if !ok {
			return
		}
		for _, key := range sortedIDs(c.in.Run.Steps) {
			if strings.HasPrefix(key, TaskStepPrefix(task)) || key == HumanTaskStep("consultant", task) || key == HumanTaskStep("context", task) || key == HumanTaskStep("review", task) {
				c.effect(RunEffect{Kind: RunEffectArchiveStep, Step: key})
			}
		}
		c.in.Run.PlanReviews = 0
		if it, live := c.in.Run.Items[task], c.in.PlanFacts.Live; it != nil && !it.Committed && live != nil {
			if t := live.Tasks[task]; t != nil && len(t.Children) == 0 && c.in.Cfg != nil {
				it.Tier = StartTier(c.in.Cfg, t)
			}
		}
	}}
	plaClearInvalidNote = runAction{Name: "clear the plan: note", Fn: func(c *runCtx) {
		if strings.HasPrefix(c.planNote, invalidNotePrefix) {
			c.planNote = ""
		}
	}}
	plaRetryCommit = runAction{Name: "retry the plan-folder commit", Fn: func(c *runCtx) {
		c.effect(RunEffect{Kind: RunEffectRetryPlanCommit, Step: HumanAutoStep(PlanCommitStep)})
	}}
)

// editRuling logs the ruling of a live edit adopted without review.
func editRuling(c *runCtx) {
	switch c.ev.Kind {
	case plan.ChangeBookkeeping:
		c.ruling("", editBookkeep)
	case plan.ChangeProse:
		c.ruling("", editProse)
	case plan.ChangeFilesAdded:
		if c.ev.Grantable {
			c.ruling("", filesAddedText(c.liveChange().Added, filesAddedTail))
		} else {
			c.ruling("", filesAddedText(c.liveChange().Added, c.noReviewText("plan edit")))
		}
	case plan.ChangeStructural:
		c.ruling("", c.noReviewText("plan edit"))
	case plan.ChangeNone:
	}
}

// invalidNotePrefix starts the plan: note of planfile.invalid.
const invalidNotePrefix = "plan: edit not adopted: "

// The activities of the plan regions (S17.2).
var (
	plaActAgent = runAction{Name: "plan-review", Fn: func(c *runCtx) {
		if !c.planReviewDue() {
			return
		}
		// A running record of this episode turns into a wait line: emit
		// never dispatches a running step again.
		c.emit(c.agent(PlanReviewStep, model.RolePlanReviewer, "", c.files, 0, planReviewStatus))
	}}
	plaActHuman = runAction{Name: "human/plan-review", Fn: func(c *runCtx) {
		if c.planCommitFailed() {
			return
		}
		c.emit(c.humanAction(HumanPlanReviewStep, planReviewHumanText))
	}}
	plaActInvalid = runAction{Name: "plan: note; human/plan-errors when nothing else runs", Fn: func(c *runCtx) {
		errs := c.in.PlanFacts.LiveErrs
		first := "the live plan does not parse"
		if len(errs) > 0 {
			first = errs[0].Error()
		}
		note := invalidNotePrefix + first
		if len(errs) > 1 {
			note += fmt.Sprintf(" (%d more)", len(errs)-1)
		}
		c.addNote(note)
		if len(c.ready) > 0 || c.planCommitFailed() || c.workInFlight() {
			return
		}
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		if len(msgs) == 0 {
			msgs = []string{first}
		}
		c.emit(c.humanAction(HumanPlanErrorsStep, "plan errors: "+strings.Join(msgs, "; ")))
	}}
	plaActCommitFailed = runAction{Name: "human/auto-plan-commit", Fn: func(c *runCtx) {
		c.emit(c.humanAction(HumanAutoStep(PlanCommitStep), "committing the plan folder failed: "+c.in.Run.AutoFailures[PlanCommitStep]))
	}}
)

// planRegions adds the plan, planfile and plancommit regions of S17.4 under
// the run root: their states, every row and every ignored pair. The run
// chart builder adds emitted and plan-adopted to the ignored lists of
// the states without a row for them (S17.1).
//
// The S17.4 ignored lines name some partly ignored pairs ("every step-done
// except plan-review"); a state with a guarded row for the event covers it,
// so only the wholly ignored pairs are listed.
func planRegions(b *chart.Spec[*runCtx]) {
	st := func(id, parent string, kind chart.Kind, initial string) chart.State[*runCtx] {
		return chart.State[*runCtx]{ID: id, Parent: parent, Kind: kind, Initial: initial}
	}
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}
	internal := func(from, ev string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: from, Guard: g, Actions: acts, Internal: true})
	}

	// plan region.
	b.AddState(st(statePlan, runRoot, chart.Compound, statePlanUnrev))
	b.AddState(st(statePlanUnrev, statePlan, chart.Atomic, ""))
	reviewing := st(statePlanReviewing, statePlan, chart.Compound, statePlanAgent)
	reviewing.Entry = []runAction{plaReviewingEntry}
	b.AddState(reviewing)
	agent := st(statePlanAgent, statePlanReviewing, chart.Atomic, "")
	agent.Activity = plaActAgent
	b.AddState(agent)
	human := st(statePlanHuman, statePlanReviewing, chart.Atomic, "")
	human.Activity = plaActHuman
	b.AddState(human)
	b.AddState(st(statePlanApproved, statePlan, chart.Atomic, ""))
	b.AddState(st(statePlanEditing, statePlan, chart.Atomic, ""))
	b.AddState(st(statePlanDone, statePlan, chart.Final, ""))

	row(statePlanUnrev, "", statePlanAgent, plgInPlanningReviewing)
	row(statePlanUnrev, "", statePlanApproved, plgSkipReview, plaRulingSkip)
	row(statePlanUnrev, EvEditStepStarted, statePlanEditing, runGuard{})
	internal(statePlanUnrev, EvPlanEdited, runGuard{}, plaAdoptEdit, plaRulingEditUnrev)

	row(statePlanAgent, EvStepDone, statePlanApproved, plgReviewPass)
	row(statePlanAgent, EvStepDone, statePlanApproved, plgFixNoReReview, plaAdoptFix, plaRulingFix)
	row(statePlanAgent, EvStepDone, statePlanAgent, plgFixReReview, plaAdoptFix, plaRound)
	row(statePlanAgent, EvStepDone, statePlanApproved, plgFixCap, plaAdoptFix, plaRound, plaCapNote)
	row(statePlanAgent, EvStepDone, statePlanHuman, plgReviewNeedsHuman, plaRound)
	row(statePlanHuman, EvStepDone, statePlanApproved, plgHumanAnswered)
	internal(statePlanReviewing, EvPlanEdited, runGuard{})
	row(statePlanReviewing, EvEditStepStarted, statePlanEditing, runGuard{}, plaInterrupt)

	internal(statePlanApproved, EvPlanEdited, plgEditBookkeeping, plaAdoptEdit, plaRulingEdit)
	internal(statePlanApproved, EvPlanEdited, plgEditGrantable, plaAdoptEdit, plaRulingEdit)
	internal(statePlanApproved, EvPlanEdited, plgEditNoReview, plaAdoptEdit, plaRulingEdit)
	row(statePlanApproved, EvPlanEdited, statePlanReviewing, plgEditNotGrantable, plaAdoptEdit, plaRefusalNote)
	row(statePlanApproved, EvPlanEdited, statePlanReviewing, plgEditStructural, plaAdoptEdit)
	row(statePlanApproved, EvEditStepStarted, statePlanEditing, runGuard{})

	internal(statePlanEditing, EvPlanEdited, runGuard{})
	row(statePlanEditing, EvEditStepDone, statePlanAgent, plgKeptInterrupted, plaReplanKept)
	row(statePlanEditing, EvEditStepDone, statePlanUnrev, plgKeptFirst, plaReplanKept)
	row(statePlanEditing, EvEditStepDone, statePlanApproved, plgKeptReviewed, plaReplanKept)
	row(statePlanEditing, EvEditStepDone, statePlanUnrev, plgChangedFirst, plaReplanAdopt)
	row(statePlanEditing, EvEditStepDone, statePlanReviewing, plgChangedInterrupted, plaReplanAdopt)
	row(statePlanEditing, EvEditStepDone, statePlanApproved, plgChangedGrantable, plaReplanAdopt, plaRulingReplan)
	row(statePlanEditing, EvEditStepDone, statePlanReviewing, plgChangedOther, plaReplanAdopt, plaRefusalNote)
	row(statePlanEditing, EvEditStepDone, statePlanAgent, plgInvalidInterrupted)
	row(statePlanEditing, EvEditStepDone, statePlanUnrev, plgInvalidFirst)
	row(statePlanEditing, EvEditStepDone, statePlanApproved, plgInvalidReviewed)

	for _, s := range []string{statePlanUnrev, statePlanReviewing, statePlanApproved, statePlanEditing} {
		row(s, "", statePlanDone, plgInFinished)
	}

	b.Ignore(statePlanUnrev, EvStepDone, EvEditStepDone)
	b.Ignore(statePlanAgent, EvEditStepDone)
	b.Ignore(statePlanHuman, EvEditStepDone)
	b.Ignore(statePlanApproved, EvStepDone, EvEditStepDone)
	b.Ignore(statePlanEditing, EvStepDone, EvEditStepStarted)
	b.Ignore(statePlanDone, runEvents...)

	// planfile region.
	b.AddState(st(statePlanfile, runRoot, chart.Compound, statePlanfileValid))
	b.AddState(st(statePlanfileValid, statePlanfile, chart.Atomic, ""))
	invalid := st(statePlanfileInvalid, statePlanfile, chart.Atomic, "")
	invalid.Exit = []runAction{plaClearInvalidNote}
	invalid.Activity = plaActInvalid
	b.AddState(invalid)
	b.AddState(st(statePlanfileDone, statePlanfile, chart.Final, ""))
	// The last valid plan stays in force: entering invalid adopts nothing.
	row(statePlanfileValid, "", statePlanfileInvalid, plgLiveInvalid)
	row(statePlanfileInvalid, "", statePlanfileValid, plgLiveValid)
	row(statePlanfileValid, "", statePlanfileDone, plgInFinished)
	row(statePlanfileInvalid, "", statePlanfileDone, plgInFinished)
	b.Ignore(statePlanfile, runEvents...)

	// plancommit region.
	b.AddState(st(statePlancommit, runRoot, chart.Compound, statePlancommitOK))
	b.AddState(st(statePlancommitOK, statePlancommit, chart.Atomic, ""))
	failed := st(statePlancommitFailed, statePlancommit, chart.Atomic, "")
	failed.Activity = plaActCommitFailed
	b.AddState(failed)
	b.AddState(st(statePlancommitDone, statePlancommit, chart.Final, ""))
	row(statePlancommitOK, "", statePlancommitFailed, plgCommitFailed)
	row(statePlancommitFailed, EvStepDone, statePlancommitOK, plgCommitAnswered, plaRetryCommit)
	row(statePlancommitOK, "", statePlancommitDone, plgInFinished)
	row(statePlancommitFailed, "", statePlancommitDone, plgInFinished)
	b.Ignore(statePlancommitOK, runEvents...)
	b.Ignore(statePlancommitFailed, EvEditStepStarted, EvEditStepDone, EvPlanEdited)
	b.Ignore(statePlancommitDone, runEvents...)
}
