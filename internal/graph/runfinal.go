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

// finalReviews lists the final reviews the run needs: final/review outside
// quick mode, final/refactor when code changed.
func (c *runCtx) finalReviews() []string {
	var out []string
	if !c.quick {
		out = append(out, FinalReviewStep)
	}
	if pathclass.CodeChanged(c.in.BranchClasses, c.in.Cfg.DocsClasses()) {
		out = append(out, FinalRefactorStep)
	}
	return out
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
// open critical or important finding, or an open minor (MinorFindings).
func (c *runCtx) openFindings() bool {
	return len(c.openReviews()) > 0 || len(c.in.Run.MinorFindings) > 0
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
	reviews := c.openReviews()
	if len(reviews) > 0 || len(run.MinorFindings) > 0 {
		for _, r := range reviews {
			key := findingKey(r)
			for _, f := range run.Findings {
				if f.Report == key && f.State == state.FindingOpen && severe(f.Severity) {
					inputs = append(inputs, f.ID)
					sev = append(sev, f.ID)
				}
			}
		}
		for _, p := range run.MinorFindings {
			for _, f := range run.Findings {
				if f.Report == p && f.State == state.FindingOpen && !severe(f.Severity) && !slices.Contains(inputs, f.ID) {
					inputs = append(inputs, f.ID)
				}
			}
		}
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
		s, _ := stalled(c)
		return !s
	}}
	fngStalled = runGuard{Name: "all final reviews current; open findings; the last wave stalled", Fn: func(c *runCtx) bool {
		if !c.reviewsCurrent() || !c.openFindings() || c.lastWaveNotDone() != nil {
			return false
		}
		s, _ := stalled(c)
		return s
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
// waves: the base tree of the earliest done live wave that ended after the
// review's own last record, so the package holds every wave the review has
// not seen (R11). It is "" when the review has no record, no done wave ended
// after it, or a wave ended lost or blocked after it (that re-review keeps
// the whole branch).
func (c *runCtx) waveBase(id string) string {
	r := c.rec(id)
	if r == nil || c.notDoneWaveAfter(r.Ended) {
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
	return first.BaseTree
}

// The activities of main.final (S17.2).
var (
	// fnaActReviewing emits each final review that is not current, with the
	// reports that hold an open minor as inputs and the re-review base: the
	// gates head once the gates passed, else the base tree of the first done
	// wave since the review's own last record.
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
			// after done fix waves carries the tree the first wave it has
			// not seen started on, so it reads those waves' edits only
			// (R11): final waves are not committed before their re-review.
			if c.chart != nil && c.chart.GatesHead != "" {
				a.Base = c.chart.GatesHead
			} else {
				a.Base = c.waveBase(id)
			}
			c.emit(a)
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
		if len(inputs) > 0 || len(run.MinorFindings) > 0 {
			inputs = append(inputs, run.MinorFindings...)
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
	// The re-reviews run, then fngWave enters fixing again and its entry
	// replaces wave FixWaves+1 in place.
	row(stateMainFinalFixing, "", stateMainFinalReviewing, fngWaveLost)

	// final.reviewing's guards read records; fixing and committing have
	// guarded step-done rows that ignore every other step.
	b.Ignore(stateMainFinalReviewing, EvStepDone)
}

// recordFindings is recordFindingsHook (S17.8, F40, F42): Apply calls it once
// for each task and final review record. It
//   - gives every finding without an id the id <step id>__a<attempt>#<n> (n
//     counts from 1 in report order; I2);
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
		id := f.ID
		if id == "" {
			id = fmt.Sprintf("%s__a%d#%d", rec.ID, max(rec.Attempt, 1), i+1)
		}
		e := state.Finding{ID: id, Severity: string(f.Severity), Report: key, Path: f.Path, Summary: f.Summary, State: state.FindingOpen}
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
			if f.State == state.FindingOpen && f.Severity == string(report.SeverityMinor) {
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
