package graph

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// The states of main.final, and the states its rows target that finishRegion
// builds (main.final.escalated, main.gates; S17.2).
const (
	stateMainFinal           = "main.final"
	stateMainFinalFixing     = "main.final.fixing"
	stateMainFinalCommitting = "main.final.committing"
	stateMainFinalEscalated  = "main.final.escalated"
	stateMainGates           = "main.gates"
)

func init() { recordFindingsHook = recordFindings }

// WaveReview is the final review that sees every fix wave of a run in mode, so
// that a wave commit rests on it: final/review, or final/refactor in quick
// mode, which has no final/review. Outside quick mode final/refactor may stand
// from before a wave (R11).
func WaveReview(mode string) string {
	if mode == "quick" {
		return FinalRefactorStep
	}
	return FinalReviewStep
}

// finalReviews lists the final reviews the run needs: final/review outside
// quick mode, final/refactor when code changed. A quick run that changed only
// documents needs none for the task, but it needs one before a wave commit, and
// after a commit that a git hook changed: nothing else would review that work.
func (w *walker) finalReviews() []string {
	var out []string
	if !w.quick {
		out = append(out, FinalReviewStep)
	}
	if pathclass.CodeChanged(w.in.BranchClasses, w.in.Cfg.DocsClasses()) || (w.quick && w.unreviewedWork()) {
		out = append(out, FinalRefactorStep)
	}
	return out
}

// unreviewedWork reports work that only a final review can still see: the
// edits of fix waves that are not committed, or a commit that a git hook
// changed.
func (w *walker) unreviewedWork() bool {
	if len(w.in.WaveFiles) > 0 {
		return true
	}
	for _, r := range w.in.Run.Steps {
		if len(r.Unreviewed) > 0 {
			return true
		}
	}
	return false
}

// AcceptedTree is the tree at which the human accepted the result of final
// review rv, with the answer stop to human/fix-waves; "" without such an answer.
// The answer accepts the branch as it is then, so what changed before it is no
// reason to review again (S17.5).
func AcceptedTree(run *state.RunState, rv *state.StepRecord) string {
	h := run.Steps[HumanFixWavesStep]
	if h == nil || h.State != state.StepDone || !h.Accept || !IsFinalReview(rv.ID) || !h.Ended.After(rv.Ended) {
		return ""
	}
	return h.Tree
}

// AwaitsWave reports a failed final review that nobody accepted and that no
// wave, whatever its end, came after. Its findings need a wave, and a review
// after that wave, so work it has not seen does not make it run again now: the
// next package starts from the tree this review was shown (waveBase).
func AwaitsWave(run *state.RunState, rv *state.StepRecord) bool {
	if !IsFinalReview(rv.ID) || rv.Status != model.StatusFail || AcceptedTree(run, rv) != "" {
		return false
	}
	for k, r := range run.Steps {
		if IsFinalFix(state.Unarchived(k)) && r.State != state.StepRunning && r.Ended.After(rv.Ended) {
			return false
		}
	}
	return true
}

// reviewsCurrent is "all final reviews current" (S17.5): every final review
// the run needs is done, not stale, and a failure is not already answered by
// a later done fix wave (finalCurrent).
func (c *runCtx) reviewsCurrent() bool {
	fixEnd := c.lastFixEnd()
	for _, id := range c.finalReviews() {
		if !c.finalCurrent(id, fixEnd) {
			return false
		}
	}
	return true
}

// findingKey is the Report of a finding entry: the record's report path, or
// its step id when it has none (as recordMinor keys MinorFindings).
func findingKey(rec *state.StepRecord) string {
	if rec.Report != "" {
		return rec.Report
	}
	return rec.ID
}

// severe reports a critical or important severity.
func severe(sev string) bool {
	return sev == string(report.SeverityCritical) || sev == string(report.SeverityImportant)
}

// reportOpen reports that the failed review report key still has an open
// critical or important finding. A report with no ledger entry (a record
// written without Apply, or before the ledger) counts as open.
func reportOpen(run *state.RunState, key string) bool {
	known := false
	for _, f := range run.Findings {
		if f.Report != key {
			continue
		}
		known = true
		if severe(f.Severity) && f.State == state.FindingOpen {
			return true
		}
	}
	return !known
}

// openReviews returns the current failed final reviews whose findings are
// still open, in review order.
func (c *runCtx) openReviews() []*state.StepRecord {
	fixEnd := c.lastFixEnd()
	var out []*state.StepRecord
	for _, id := range c.finalReviews() {
		r := c.rec(id)
		if r == nil || r.Status != model.StatusFail || !c.finalCurrent(id, fixEnd) {
			continue
		}
		if reportOpen(c.in.Run, findingKey(r)) {
			out = append(out, r)
		}
	}
	return out
}

// openFindings reports open findings (S17.5): a failed final review with an
// open critical or important finding, or an open minor (minorReports).
func (c *runCtx) openFindings() bool {
	return len(c.openReviews()) > 0 || len(minorReports(c.in.Run)) > 0
}

// OpenMinor reports whether f is an open minor finding. minorReports,
// pruneMinors and the engine's open-minor check all use this one predicate,
// so the report view and the ledger view cannot drift.
func OpenMinor(f state.Finding) bool {
	return f.State == state.FindingOpen && f.Severity == string(report.SeverityMinor)
}

// minorReports returns the reports that hold an open minor: MinorFindings,
// then the report of each open minor ledger entry it does not list, in
// ledger order. The two differ after a done wave that no re-review followed
// (a wave that edited nothing leaves the reviews current): Apply drops the
// wave's input reports from MinorFindings, and only a re-review closes or
// re-reports their entries, so the entries stay open in the ledger alone.
func minorReports(run *state.RunState) []string {
	out := slices.Clone(run.MinorFindings)
	for _, f := range run.Findings {
		if OpenMinor(f) && !slices.Contains(out, f.Report) {
			out = append(out, f.Report)
		}
	}
	return out
}

// redGates returns the current failed gates: the fix inputs of each (its
// job log, else its report, else its step id, as the final-stage rows), the wave
// entries gate/<name>@<scope tree>, and the gates that left no log or report.
func (c *runCtx) redGates() (inputs, entries, noLog []string) {
	fixEnd := c.lastFixEnd()
	for _, g := range c.gates() {
		id := GateStep(g.Name)
		r := c.rec(id)
		if r == nil || r.Status != model.StatusFail || !c.finalCurrent(id, fixEnd) {
			continue
		}
		in := c.logInputs(r)
		if len(in) == 0 {
			if r.Report != "" {
				in = []string{r.Report}
			} else {
				in = []string{id}
				noLog = append(noLog, id)
			}
		}
		inputs = append(inputs, in...)
		entries = append(entries, id+"@"+c.in.ScopeTrees[id])
	}
	return inputs, entries, noLog
}

// lastWaveNotDone returns the record of the last fix wave when it ended not
// done (blocked, needs-context) and no human/fix-waves answer came after it.
// A wave that did not end done leaves FixWaves alone, so it is
// final/fix-<FixWaves+1>.
func (c *runCtx) lastWaveNotDone() *state.StepRecord {
	r := c.rec(FinalFixStep(strconv.Itoa(c.in.Run.FixWaves + 1)))
	if r == nil || r.State != state.StepDone || fixDone(r) || c.answeredAfter(HumanFixWavesStep, r.Ended) {
		return nil
	}
	return r
}

// wavesAtCeiling reports FixWaves at the ceiling (the Go field MaxFixWaves;
// the key is fix_wave_ceiling).
func (c *runCtx) wavesAtCeiling() bool {
	return c.in.Run.FixWaves >= c.in.Cfg.Thresholds.MaxFixWaves
}

// gateEntry splits a wave input gate/<name>@<scope tree> into the gate step
// id and the tree.
func gateEntry(in string) (gate, tree string, ok bool) {
	if !strings.HasPrefix(in, GatePrefix) {
		return "", "", false
	}
	i := strings.LastIndex(in, "@")
	if i < 0 {
		return "", "", false
	}
	return in[:i], in[i+1:], true
}

// findingSeverities maps each finding id of the ledger to its severity.
func findingSeverities(run *state.RunState) map[string]string {
	out := make(map[string]string, len(run.Findings))
	for _, f := range run.Findings {
		out[f.ID] = f.Severity
	}
	return out
}

// stalled reports that the latest fix wave stalled (F40, S17.5), with the
// ids and gates that survived it. A wave that has not ended done is not
// judged (the not-done rows ask first). After the wave:
//   - a critical or important input id is reported again as critical or
//     important; or
//   - more critical and important ids are reported than it was given; or
//   - an input gate failed again on the scope tree it failed on; or
//   - an input gate whose failure had no log or report failed again.
//
// An input's severity is the one it had when the wave was recorded
// (Wave.Severe), whatever a later echo wrote to the ledger; a reported id
// counts by the severity it was reported with. Minor findings never stall: a
// wave whose inputs were only minors is always granted. A wave with no ids
// (records without reports) counts as converged. A gate input's failure had
// no log or report when the wave's record took the gate step id itself as
// input (redGates, D14).
func stalled(c *runCtx) (bool, []string) {
	run := c.in.Run
	if len(run.Waves) == 0 {
		return false, nil
	}
	w := run.Waves[len(run.Waves)-1]
	fix := run.Steps[FinalFixStep(strconv.Itoa(w.N))]
	if fix == nil || !fixDone(fix) {
		return false, nil
	}
	sev := findingSeverities(run)
	var out []string
	cause := len(w.Severe) > 0
	for _, in := range w.Inputs {
		if gate, tree, ok := gateEntry(in); ok {
			cause = true
			r := run.Steps[gate]
			if r == nil || r.State != state.StepDone || r.Status != model.StatusFail || !r.Ended.After(fix.Ended) {
				continue
			}
			if slices.Contains(fix.Inputs, gate) || c.in.ScopeTrees[gate] == tree {
				out = append(out, gate)
			}
			continue
		}
		if slices.Contains(w.Severe, in) && slices.Contains(w.After, in) && severe(sev[in]) {
			out = append(out, in)
		}
	}
	if !cause {
		return false, nil
	}
	var after []string
	for _, id := range w.After {
		if severe(sev[id]) {
			after = append(after, id)
		}
	}
	if len(after) > len(w.Severe) {
		for _, id := range after {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return len(out) > 0, out
}

// openKeys returns the keys of the open findings a wave takes, in ledger
// order per report: the open critical and important entries of the current
// failed final reviews (also in sev), then the open minor entries of the
// reports minorReports lists.
func (c *runCtx) openKeys() (keys, sev []string) {
	run := c.in.Run
	for _, r := range c.openReviews() {
		key := findingKey(r)
		for _, f := range run.Findings {
			if f.Report == key && f.State == state.FindingOpen && severe(f.Severity) {
				keys = append(keys, f.ID)
				sev = append(sev, f.ID)
			}
		}
	}
	for _, p := range minorReports(run) {
		for _, f := range run.Findings {
			if f.Report == p && f.State == state.FindingOpen && !severe(f.Severity) && !slices.Contains(keys, f.ID) {
				keys = append(keys, f.ID)
			}
		}
	}
	return keys, sev
}

// unchanged reports that the last fix wave changed no open finding (R7): it
// ended done, its inputs are finding keys (not red gates), no
// human/fix-waves answer came after it, and the keys open now (openKeys) are
// the same set as its inputs. Its re-reviews have run when the guards read
// it (all final reviews current), or none was needed because the wave
// edited nothing. Another wave would get the same findings, so the run asks
// the human at once.
func unchanged(c *runCtx) bool {
	run := c.in.Run
	if len(run.Waves) == 0 {
		return false
	}
	w := run.Waves[len(run.Waves)-1]
	fix := run.Steps[FinalFixStep(strconv.Itoa(w.N))]
	if fix == nil || !fixDone(fix) || len(w.Inputs) == 0 || c.answeredAfter(HumanFixWavesStep, fix.Ended) {
		return false
	}
	if slices.ContainsFunc(w.Inputs, func(in string) bool { _, _, ok := gateEntry(in); return ok }) {
		return false
	}
	open, _ := c.openKeys()
	if len(open) != len(w.Inputs) {
		return false
	}
	for _, k := range open {
		if !slices.Contains(w.Inputs, k) {
			return false
		}
	}
	return true
}

// waveStuck reports that the last wave stalled or changed no open finding:
// the final-review rows escalate instead of opening another wave.
func waveStuck(c *runCtx) bool {
	if s, _ := stalled(c); s {
		return true
	}
	return unchanged(c)
}

// fnaRecordWave records the input of wave FixWaves+1 in RunState.Waves: the
// open finding ids when findings caused it, with the critical and important
// ones in Severe as they are now, else the red gates as
// gate/<name>@<scope tree>. A wave retried after a not-done end keeps its
// number, so its entry is replaced (After cleared). It is the entry action of
// main.final.fixing, so every path into a wave records it; replaying it
// writes the same entry.
var fnaRecordWave = runAction{Name: "record the wave's input finding ids and red gates", Fn: func(c *runCtx) {
	run := c.in.Run
	var inputs, sev []string
	if c.openFindings() {
		inputs, sev = c.openKeys()
	} else {
		_, inputs, _ = c.redGates()
	}
	w := state.Wave{N: run.FixWaves + 1, Inputs: inputs, Severe: sev}
	if i := slices.IndexFunc(run.Waves, func(x state.Wave) bool { return x.N == w.N }); i >= 0 {
		run.Waves[i] = w
		return
	}
	run.Waves = append(run.Waves, w)
}}

// The guards of the S17.5 rows whose source is final.reviewing. Each starts
// with "all final reviews current" (C5), so no wave, commit or gate starts
// before every review is current.
var (
	fngNotDone = runGuard{Name: "all final reviews current; open findings; the last wave ended not done", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && c.openFindings() && c.lastWaveNotDone() != nil
	}}
	fngWave = runGuard{Name: "all final reviews current; open findings; the last wave did not stall; waves below the ceiling", Fn: func(c *runCtx) bool {
		if !c.reviewsCurrent() || !c.openFindings() || c.lastWaveNotDone() != nil || c.wavesAtCeiling() {
			return false
		}
		return !waveStuck(c)
	}}
	// fngStalled: a wave that changed no open finding (unchanged, R7)
	// stalled too.
	fngStalled = runGuard{Name: "all final reviews current; open findings; the last wave stalled", Fn: func(c *runCtx) bool {
		if !c.reviewsCurrent() || !c.openFindings() || c.lastWaveNotDone() != nil {
			return false
		}
		return waveStuck(c)
	}}
	fngCeiling = runGuard{Name: "all final reviews current; open findings; waves at the ceiling", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && c.openFindings() && c.lastWaveNotDone() == nil && c.wavesAtCeiling()
	}}
	fngCommit = runGuard{Name: "all final reviews current; no open finding; waves not committed", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && !c.openFindings() && len(PendingWaves(c.in.Run)) > 0
	}}
	fngGates = runGuard{Name: "all final reviews current; no open finding; nothing to commit", Fn: func(c *runCtx) bool {
		return c.reviewsCurrent() && !c.openFindings() && len(PendingWaves(c.in.Run)) == 0
	}}
)

// The guards of the final.fixing and final.committing rows.
var (
	fngWaveDone = runGuard{Name: "step-done(final/fix-<n>, done or done-with-concerns)", Fn: func(c *runCtx) bool {
		return c.ev.Name == EvStepDone && IsFinalFix(c.ev.Step) &&
			(c.ev.Status == model.StatusDone || c.ev.Status == model.StatusDoneWithConcerns)
	}}
	// fngWaveNotDone: the wave ended not done. Its record is the record of
	// that end (Apply leaves FixWaves alone), so final.reviewing reads it:
	// the re-reviews and the commit of its partial edits run, then the
	// not-done row asks the human before another wave (I9).
	fngWaveNotDone = runGuard{Name: "step-done(final/fix-<n>, any other status)", Fn: func(c *runCtx) bool {
		return c.ev.Name == EvStepDone && IsFinalFix(c.ev.Step) &&
			c.ev.Status != model.StatusDone && c.ev.Status != model.StatusDoneWithConcerns
	}}
	// fngWaveLost: a chase stopped the wave after it edited, so its record
	// is archived and the edit made a final review stale (S17.5 lost wave).
	// It needs a record of wave FixWaves+1 (live or archived) that started
	// after the last human/fix-waves answer, and none running
	// (waveStartedAndGone). So it never fires on entry, not even from
	// final.escalated, whose wave row does not check the reviews, and never
	// while the wave runs.
	fngWaveLost = runGuard{Name: "final/fix-<FixWaves+1> started and none runs; a final review is not current", Fn: func(c *runCtx) bool {
		return c.waveStartedAndGone() && !c.reviewsCurrent()
	}}
	// fngCommitStale: the commit would take work no final review has seen, as
	// when a file changed after the answer stop.
	fngCommitStale = runGuard{Name: "waves not committed; a final review is not current", Fn: func(c *runCtx) bool {
		return len(PendingWaves(c.in.Run)) > 0 && !c.reviewsCurrent()
	}}
	fngCommitDone = runGuard{Name: "step-done(final/commit-<n>)", Fn: func(c *runCtx) bool {
		return c.ev.Name == EvStepDone && strings.HasPrefix(c.ev.Step, FinalCommitPrefix)
	}}
)

// waveStartedAndGone reports that a final/fix-<FixWaves+1> record, live or
// archived, started after the last human/fix-waves answer ended, and that no
// such record runs. An ended attempt from before that answer (a not-done
// wave the human answered) does not count.
func (c *runCtx) waveStartedAndGone() bool {
	id := FinalFixStep(strconv.Itoa(c.in.Run.FixWaves + 1))
	var answered time.Time
	if h := c.rec(HumanFixWavesStep); h != nil && h.State == state.StepDone {
		answered = h.Ended
	}
	started := false
	for k, r := range c.in.Run.Steps {
		if k != id && !strings.HasPrefix(k, id+state.ArchiveMarker) {
			continue
		}
		if r.State == state.StepRunning {
			return false
		}
		if r.Started.After(answered) {
			started = true
		}
	}
	return started
}

// waveBase returns the re-review base of final review id after done fix
// waves: the tree the review's own last record was shown, so the package holds
// every wave and every other edit the review has not seen (R11, S11.5). The
// base tree of the first wave after it is not enough: an edit made between
// the review and that wave is already in it. A record that an older binary
// wrote has no shown tree, and gets that base tree. It is "", the whole
// branch, when the review has no record, no done wave ended after it, a wave
// ended lost or blocked after it, or a commit came after it that only a
// final review sees.
func (c *runCtx) waveBase(id string) string {
	r := c.rec(id)
	if r == nil || c.notDoneWaveAfter(r.Ended) || c.lastUnseenCommit().After(startOf(r)) {
		return ""
	}
	var first *state.StepRecord
	for k, fix := range c.in.Run.Steps {
		if state.Archived(k) || !IsFinalFix(k) || !fixDone(fix) || !fix.Ended.After(r.Ended) {
			continue
		}
		if first == nil || fix.Ended.Before(first.Ended) {
			first = fix
		}
	}
	if first == nil {
		return ""
	}
	if r.Shown != nil && r.Shown.Tree != "" {
		return r.Shown.Tree
	}
	return first.BaseTree
}

// The activities of main.final (S17.2).
var (
	// fnaActReviewing emits each final review that is not current, with the
	// reports that hold an open minor as inputs and the re-review base: the
	// gates head once the gates passed, else the tree its own last record was
	// shown when a done wave came after it.
	fnaActReviewing = runAction{Name: "every final review that is not current", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		fixEnd := c.lastFixEnd()
		for _, id := range c.finalReviews() {
			if c.finalCurrent(id, fixEnd) {
				continue
			}
			role := model.RoleFinalReviewer
			if id == FinalRefactorStep {
				role = model.RoleRefactorReviewer
			}
			a := c.agent(id, role, "", c.files, 0, reviewStatuses)
			if len(c.in.Run.MinorFindings) > 0 {
				a.Inputs = slices.Clone(c.in.Run.MinorFindings)
			}
			// A review emitted once the gates passed carries the commit they
			// passed on as its base: GatesHead is set only then, so
			// the first final reviews never get a base. Else a re-review
			// after done fix waves carries the tree it was shown before, so
			// it reads only what changed since (R11): final waves are not
			// committed before their re-review.
			if c.chart != nil && c.chart.GatesHead != "" {
				a.Base = c.chart.GatesHead
			} else {
				a.Base = c.waveBase(id)
			}
			c.emitReview(a, c.lastFinalWork(), HumanFinalReviewStep)
		}
	}}
	// fnaActFixing emits final/fix-<FixWaves+1> with every open finding
	// report and open minor as inputs, else the red gate logs with the
	// no-log reason, or waits while the wave runs.
	fnaActFixing = runAction{Name: "final/fix-<FixWaves+1>, or a wait while it runs", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		run := c.in.Run
		id := FinalFixStep(strconv.Itoa(run.FixWaves + 1))
		if r := c.rec(id); r != nil && r.State == state.StepRunning {
			c.wait(id + ": running")
			return
		}
		var inputs []string
		reason := ""
		for _, r := range c.openReviews() {
			inputs = append(inputs, r.Report)
		}
		if minors := minorReports(run); len(inputs) > 0 || len(minors) > 0 {
			inputs = append(inputs, minors...)
		} else {
			var noLog []string
			inputs, _, noLog = c.redGates()
			reason = noLogReason(noLog)
		}
		if len(inputs) == 0 {
			return
		}
		a := c.agent(id, model.RoleFixer, "", c.files, 0, writerStatuses)
		a.Inputs = slices.Clone(inputs)
		a.Step.Reason = reason
		c.emit(a)
	}}
	// fnaActCommitting emits final/commit-<n>, named after the latest pending
	// wave; one commit holds every wave since the last final commit.
	fnaActCommitting = runAction{Name: "final/commit-<n> auto", Fn: func(c *runCtx) {
		if !c.mainActive() {
			return
		}
		if waves := PendingWaves(c.in.Run); len(waves) > 0 {
			last := waves[len(waves)-1]
			c.emit(c.auto(FinalCommitStep(strings.TrimPrefix(last, FinalFixPrefix)), "commit", ""))
		}
	}}
)

// finalRegion adds main.final (initial reviewing, fixing, committing) under
// main, the S17.5 rows whose source is final.reviewing, final.fixing or
// final.committing, and their ignored pairs. main.final.escalated and
// main.gates, targets of these rows, and the plan-adopted rows of main.final
// are built by finishRegion.
func finalRegion(b *chart.Spec[*runCtx]) {
	row := func(from, ev, to string, g runGuard, acts ...runAction) {
		b.AddTransition(chart.Transition[*runCtx]{Source: from, Event: ev, Target: to, Guard: g, Actions: acts})
	}

	b.AddState(chart.State[*runCtx]{ID: stateMainFinal, Parent: stateMain, Kind: chart.Compound, Initial: stateMainFinalReviewing,
		Entry: []runAction{phaseEntry(stateMainFinal)}, Exit: []runAction{phaseExit(stateMainFinal)}})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinalReviewing, Parent: stateMainFinal, Kind: chart.Atomic, Activity: fnaActReviewing})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinalFixing, Parent: stateMainFinal, Kind: chart.Atomic,
		Entry: []runAction{fnaRecordWave}, Activity: fnaActFixing})
	b.AddState(chart.State[*runCtx]{ID: stateMainFinalCommitting, Parent: stateMainFinal, Kind: chart.Atomic, Activity: fnaActCommitting})

	// The escalation reasons (the ended wave, the stalled ids, the ceiling)
	// are built by the escalated activity from the same guards.
	row(stateMainFinalReviewing, "", stateMainFinalEscalated, fngNotDone)
	row(stateMainFinalReviewing, "", stateMainFinalFixing, fngWave)
	row(stateMainFinalReviewing, "", stateMainFinalEscalated, fngStalled)
	row(stateMainFinalReviewing, "", stateMainFinalEscalated, fngCeiling)
	row(stateMainFinalReviewing, "", stateMainFinalCommitting, fngCommit)
	row(stateMainFinalReviewing, "", stateMainGates, fngGates)
	// Apply already counted FixWaves and dropped the wave's input minors;
	// the re-reviews' findings fill the wave's After (recordFindings).
	row(stateMainFinalFixing, EvStepDone, stateMainFinalReviewing, fngWaveDone)
	row(stateMainFinalFixing, EvStepDone, stateMainFinalReviewing, fngWaveNotDone)
	row(stateMainFinalCommitting, EvStepDone, stateMainGates, fngCommitDone)
	row(stateMainFinalCommitting, "", stateMainFinalReviewing, fngCommitStale)
	// The re-reviews run, then fngWave enters fixing again and its entry
	// replaces wave FixWaves+1 in place.
	row(stateMainFinalFixing, "", stateMainFinalReviewing, fngWaveLost)

	// final.reviewing's guards read records; fixing and committing have
	// guarded step-done rows that ignore every other step.
	b.Ignore(stateMainFinalReviewing, EvStepDone)
}

// findingID returns the run key of the i-th finding (from 0) of rec, whose
// report gives it the id id (R6): the generated <step id>__a<attempt>#<n>
// when id is empty (n counts from 1 in report order; I2); else the step's
// own key <step id>/<id> when the ledger holds it (a re-review of the same
// step); else id itself when it is a step-qualified key (it holds a "/")
// the ledger holds (an echo of another step's finding); else the new key
// <step id>/<id>. A bare id is matched only as an input of the last wave
// echoed by a final review (a run upgraded during that wave); else never
// across steps, so two steps that both report F-1 keep two entries, and the
// bare-id entries of an old run stay as they are.
func findingID(run *state.RunState, rec *state.StepRecord, i int, id string) string {
	if id == "" {
		return fmt.Sprintf("%s__a%d#%d", rec.ID, max(rec.Attempt, 1), i+1)
	}
	known := func(k string) bool {
		return slices.ContainsFunc(run.Findings, func(x state.Finding) bool { return x.ID == k })
	}
	own := rec.ID + "/" + id
	if known(own) {
		return own
	}
	if strings.Contains(id, "/") && known(id) {
		return id
	}
	// A run upgraded during a wave holds bare ids in the last wave's inputs:
	// a final re-review's echo of one keeps that entry, so the wave's stall
	// and fixed rules still see the echo.
	if n := len(run.Waves); n > 0 && IsFinalReview(rec.ID) && slices.Contains(run.Waves[n-1].Inputs, id) && known(id) {
		return id
	}
	return own
}

// recordFindings is recordFindingsHook (S17.8, F40, F42): Apply calls it once
// for each task and final review record. It
//   - keys every finding by findingID (R6) and copies its line;
//   - adds or updates an open ledger entry per finding: every finding of a
//     final review, and the minors of a task review that passed with minors
//     (the ones MinorFindings tracks); an echoed id takes the new severity,
//     report, path and summary and is open again;
//   - for a final review that ended after the latest wave's record, adds the
//     reported ids to the wave's After, and, when the wave ended done, marks
//     its input ids fixed that no re-review after the wave reported again
//     (the wave's After, so a review that echoes an id keeps it open for
//     the reviews after it; S17.5);
//   - keeps MinorFindings equal to the reports with an open minor: a report
//     whose entries hold no open minor leaves it, the record's report joins
//     it when it has one, and the order is kept. A report with no entry (a
//     legacy list or a record written by hand) stays.
func recordFindings(run *state.RunState, rec *state.StepRecord, rep *report.Report) {
	final := IsFinalReview(rec.ID)
	key := findingKey(rec)
	var fs []report.Finding
	if rep != nil {
		fs = rep.Findings
	}
	var reported []string
	for i, f := range fs {
		if !final && (rec.Status != model.StatusPassMinor || f.Severity != report.SeverityMinor) {
			continue
		}
		id := findingID(run, rec, i, f.ID)
		e := state.Finding{ID: id, Severity: string(f.Severity), Report: key, Path: f.Path, Summary: f.Summary, State: state.FindingOpen}
		if f.Line != nil {
			line := *f.Line
			e.Line = &line
		}
		if j := slices.IndexFunc(run.Findings, func(x state.Finding) bool { return x.ID == id }); j >= 0 {
			run.Findings[j] = e
		} else {
			run.Findings = append(run.Findings, e)
		}
		reported = append(reported, id)
	}

	if final && len(run.Waves) > 0 {
		w := &run.Waves[len(run.Waves)-1]
		fix := run.Steps[FinalFixStep(strconv.Itoa(w.N))]
		if fix != nil && fix.State == state.StepDone && rec.Ended.After(fix.Ended) {
			for _, id := range reported {
				if !slices.Contains(w.After, id) {
					w.After = append(w.After, id)
				}
			}
			if fixDone(fix) {
				for j := range run.Findings {
					f := &run.Findings[j]
					if f.State == state.FindingOpen && slices.Contains(w.Inputs, f.ID) && !slices.Contains(w.After, f.ID) {
						f.State = state.FindingFixed
					}
				}
			}
		}
	}

	openMinor := func(p string) (known, open bool) {
		for _, f := range run.Findings {
			if f.Report != p {
				continue
			}
			known = true
			if OpenMinor(f) {
				return true, true
			}
		}
		return known, false
	}
	minors := slices.DeleteFunc(slices.Clone(run.MinorFindings), func(p string) bool {
		known, open := openMinor(p)
		return known && !open
	})
	if _, open := openMinor(key); open && !slices.Contains(minors, key) {
		minors = append(minors, key)
	}
	if !slices.Equal(minors, run.MinorFindings) {
		run.MinorFindings = minors
	}
}
