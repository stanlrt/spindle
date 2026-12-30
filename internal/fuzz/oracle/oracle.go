// Package oracle states the spec invariants as predicates over one pass.
// It reads only the frozen contract: step ids, statuses, wait-line
// prefixes, the run mode, the minor findings and the committed flag of each
// item. It never reads how the graph computes a decision, so any correct
// implementation of the spec passes it.
package oracle

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// The ids of the invariant table.
const (
	NonEmpty          = "nonempty"
	ReadyXorWaiting   = "ready-xor-waiting"
	DoubleDispatch    = "double-dispatch"
	FileMutex         = "file-mutex"
	GatesAfterReviews = "gates-after-reviews"
	FinishClean       = "finish-clean"
	HumanVisible      = "human-visible"
	HumanQuestion     = "human-question"
	DoubleCommit      = "double-commit"
	ReviewedCommit    = "reviewed-commit"
	LostWork          = "lost-work"
	TerminalPhase     = "terminal-phase"
	RoundTrip         = "roundtrip"
	Termination       = "termination"
	Stuck             = "stuck"
	PassError         = "pass-error"
	CheckWrites       = "check-writes"
	CheckBlocks       = "check-blocks"
	CheckAsk          = "check-ask"
	OwnReport         = "own-report"
)

// RunStep is the Step of a violation about the run as a whole.
const RunStep = "-"

// Invariants returns every invariant id in table order.
func Invariants() []string {
	return []string{NonEmpty, ReadyXorWaiting, DoubleDispatch, FileMutex, GatesAfterReviews,
		FinishClean, HumanVisible, HumanQuestion, DoubleCommit, ReviewedCommit, LostWork,
		TerminalPhase, RoundTrip, Termination, Stuck, PassError, CheckWrites, CheckBlocks, CheckAsk, OwnReport}
}

// Violation is one broken invariant.
type Violation struct {
	Invariant, Step, Detail string
}

// String renders the violation as "<invariant> <step>: <detail>".
func (v Violation) String() string {
	return fmt.Sprintf("%s %s: %s", v.Invariant, v.Step, v.Detail)
}

// Observation is what one pass shows the oracle. Run and Plan are
// required. Cfg may be nil: the run then has no gates. Stale maps a step id
// to whether its record is stale; an id missing from it is unknown.
type Observation struct {
	Decision graph.Decision
	Run      *state.RunState
	Plan     *plan.Plan
	Cfg      *config.Config
	Stale    map[string]bool
}

// Commit is one task commit the harness saw. MatchesReview reports that
// the commit holds exactly the reviewed content of the leaf's files.
// Unreviewed lists the files the commit takes that the package of the passing
// review did not show: a task never commits a file its review did not cover.
type Commit struct {
	Task          model.TaskID
	SHA           string
	MatchesReview bool
	Unreviewed    []string
}

const (
	finalReview   = "final/review"
	finalRefactor = "final/refactor"
	finalFix      = "final/fix-"
	gatePrefix    = "gate/"
	humanPrefix   = "human/"
	finishStep    = "finish"
)

// CheckDecision checks nonempty, ready-xor-waiting, gates-after-reviews,
// finish-clean and human-visible against one decision.
func CheckDecision(o Observation) []Violation {
	var out []Violation
	add := func(inv, step, format string, args ...any) {
		out = append(out, Violation{Invariant: inv, Step: step, Detail: fmt.Sprintf(format, args...)})
	}
	d := o.Decision
	switch {
	case !d.Done && len(d.Ready) == 0 && len(d.Waiting) == 0:
		add(NonEmpty, RunStep, "unfinished run has no ready step and no wait line")
	case d.Done && len(d.Ready) > 0:
		add(NonEmpty, RunStep, "finished run has ready steps %s", strings.Join(ReadyIDs(d), ", "))
	}
	if len(d.Ready) > 0 && len(d.Waiting) > 0 {
		add(ReadyXorWaiting, RunStep, "ready %s while waiting %q", strings.Join(ReadyIDs(d), ", "), d.Waiting)
	}
	for _, id := range ReadyIDs(d) {
		switch {
		case strings.HasPrefix(id, gatePrefix):
			for _, why := range finalBlockers(o) {
				add(GatesAfterReviews, id, "%s", why)
			}
			for _, rid := range liveIDs(o.Run) {
				if strings.HasPrefix(rid, finalFix) && o.Run.Steps[rid].State == state.StepRunning {
					add(GatesAfterReviews, id, "%s is running", rid)
				}
			}
		case id == finishStep:
			for _, why := range finalBlockers(o) {
				add(FinishClean, id, "%s", why)
			}
			for _, why := range gateBlockers(o) {
				add(FinishClean, id, "%s", why)
			}
			for _, why := range unseenEdits(o) {
				add(FinishClean, id, "%s", why)
			}
			for _, rid := range liveIDs(o.Run) {
				if o.Run.Steps[rid].State == state.StepRunning && !strings.HasPrefix(rid, humanPrefix) && rid != finishStep {
					add(FinishClean, id, "%s is running", rid)
				}
			}
		}
	}
	if len(d.Ready) == 0 && !d.Done {
		for _, rid := range liveIDs(o.Run) {
			if strings.HasPrefix(rid, humanPrefix) && o.Run.Steps[rid].State == state.StepRunning && !hasWaitLine(d.Waiting, rid) {
				add(HumanVisible, rid, "running human step has no wait line")
			}
		}
	}
	return sorted(out)
}

// CheckCommits checks double-commit and reviewed-commit over every task
// commit of a run.
func CheckCommits(cs []Commit) []Violation {
	var out []Violation
	byTask := map[model.TaskID][]string{}
	var order []model.TaskID
	for _, c := range cs {
		if _, seen := byTask[c.Task]; !seen {
			order = append(order, c.Task)
		}
		byTask[c.Task] = append(byTask[c.Task], c.SHA)
		if !c.MatchesReview {
			out = append(out, Violation{Invariant: ReviewedCommit, Step: commitStep(c.Task),
				Detail: fmt.Sprintf("commit %s does not hold the reviewed content", c.SHA)})
		}
		if len(c.Unreviewed) > 0 {
			out = append(out, Violation{Invariant: ReviewedCommit, Step: commitStep(c.Task),
				Detail: fmt.Sprintf("commit %s takes files its review did not cover: %s", c.SHA, strings.Join(c.Unreviewed, ", "))})
		}
	}
	for _, task := range order {
		if shas := byTask[task]; len(shas) >= 2 {
			out = append(out, Violation{Invariant: DoubleCommit, Step: commitStep(task),
				Detail: fmt.Sprintf("%d task commits: %s", len(shas), strings.Join(shas, ", "))})
		}
	}
	return sorted(out)
}

// CheckDone checks terminal-phase and lost-work at finish. lost lists the
// paths whose last written content is not in HEAD.
func CheckDone(o Observation, lost []string) []Violation {
	var out []Violation
	for _, id := range uncommitted(o) {
		out = append(out, Violation{Invariant: TerminalPhase, Step: "task-" + string(id),
			Detail: "plan leaf is not committed at finish"})
	}
	if len(lost) > 0 {
		out = append(out, Violation{Invariant: LostWork, Step: finishStep,
			Detail: "last written content not in HEAD: " + strings.Join(lost, ", ")})
	}
	return sorted(out)
}

// finalBlockers lists why the final stage is not over: an uncommitted
// leaf, minor findings, or a final review that is not a current pass.
func finalBlockers(o Observation) []string {
	var out []string
	if ids := uncommitted(o); len(ids) > 0 {
		s := make([]string, len(ids))
		for i, id := range ids {
			s[i] = string(id)
		}
		out = append(out, "uncommitted leaves "+strings.Join(s, ", "))
	}
	if len(o.Run.MinorFindings) > 0 {
		out = append(out, "minor findings "+strings.Join(o.Run.MinorFindings, ", "))
	}
	var reviews []string
	if o.Run.Mode == "plan" {
		reviews = append(reviews, finalReview)
	}
	if liveRec(o.Run, finalRefactor) != nil {
		reviews = append(reviews, finalRefactor)
	}
	for _, id := range reviews {
		if c := commitAfter(o, id); c != "" {
			out = append(out, id+" has not seen the work of "+c)
			continue
		}
		if acceptedFail(o, id) {
			continue
		}
		if !currentPass(o, id, model.StatusPass, model.StatusPassMinor) && (id != finalRefactor || !cleanRefactor(o)) {
			out = append(out, id+" is not a current pass")
		}
	}
	return out
}

// commitAfter names a commit of a task or a parent, live or archived, that
// ended after live final review id started; "" when there is none. That review
// read a tree without the commit, and a parent's fixer has no other review
// (S11.5).
func commitAfter(o Observation, id string) string {
	r := liveRec(o.Run, id)
	if r == nil || r.Started.IsZero() {
		return ""
	}
	last := ""
	for k, c := range o.Run.Steps {
		step := state.Unarchived(k)
		if (strings.HasPrefix(step, "task-") || strings.HasPrefix(step, "parent-")) && strings.HasSuffix(step, "/commit") &&
			c.State == state.StepDone && c.Ended.After(r.Started) && step > last {
			last = step
		}
	}
	return last
}

// cleanRefactor reports a done final/refactor that later done fix waves
// made stale and that needs no re-review (R11): it passed, or passed with
// minors none of which is open (no open ledger entry of its report, its
// report not in MinorFindings); a done wave ended after it; no wave ended
// lost or blocked after it; no task or parent step ended after it; and
// every open input finding of a done wave after it is left to a final/review
// that is stale, failed before that wave, or ended after it.
func cleanRefactor(o Observation) bool {
	r := liveRec(o.Run, finalRefactor)
	if r == nil || r.State != state.StepDone || (r.Status != model.StatusPass && r.Status != model.StatusPassMinor) {
		return false
	}
	waveAfter := false
	for k, f := range o.Run.Steps {
		id, _, _ := strings.Cut(k, state.ArchiveMarker)
		if !f.Ended.After(r.Ended) {
			continue
		}
		switch {
		case strings.HasPrefix(id, finalFix) && f.State != state.StepRunning:
			if !doneWave(f) {
				return false
			}
			waveAfter = waveAfter || !state.Archived(k)
		case strings.HasPrefix(id, "task-") || strings.HasPrefix(id, "parent-"):
			return false
		}
	}
	if !waveAfter {
		return false
	}
	key := findingKey(r)
	if slices.Contains(o.Run.MinorFindings, key) {
		return false
	}
	open := map[string]bool{}
	for _, f := range o.Run.Findings {
		if f.State != state.FindingOpen {
			continue
		}
		if f.Report == key {
			return false
		}
		open[f.ID] = true
	}
	for _, wv := range o.Run.Waves {
		fix := liveRec(o.Run, fmt.Sprintf("%s%d", finalFix, wv.N))
		if fix == nil || !doneWave(fix) || !fix.Ended.After(r.Ended) ||
			!slices.ContainsFunc(wv.Inputs, func(id string) bool { return open[id] }) {
			continue
		}
		if o.Run.Mode == "plan" {
			rv := liveRec(o.Run, finalReview)
			// As finalCurrent: a failed final/review that ended before this
			// done wave is not current, so it runs again and closes the inputs.
			if stale, known := o.Stale[finalReview]; (known && stale) || rv == nil || rv.State != state.StepDone ||
				rv.Status == model.StatusFail || rv.Ended.After(fix.Ended) {
				continue
			}
		}
		return false
	}
	return true
}

// acceptedFail reports a current failed final review that the S17.5 stop
// path accepted. The stop answer turns every open finding into an accepted
// one, and only it does, so a review whose critical and important findings
// are settled in the ledger, at least one of them accepted, was accepted: a
// later human/fix-waves answer, about a red gate, replaces the live answer
// record and revokes nothing. Only a later wave that ended done asks for a
// new review. A review with no such entry needs the live answer: stop (or accept with no action) ended after the review, and no
// critical or important finding of a current failed final review is open.
// That reads the entries of every such review, not only this one's: an
// echoed id moves its entry to the latest report. Gates never take this path
// (D17).
func acceptedFail(o Observation, id string) bool {
	r := liveRec(o.Run, id)
	if r == nil || r.State != state.StepDone || r.Status != model.StatusFail {
		return false
	}
	if stale, known := o.Stale[id]; known && stale {
		return false
	}
	if acceptedInLedger(o, r) {
		return true
	}
	h := liveRec(o.Run, graph.HumanFixWavesStep)
	if h == nil || h.State != state.StepDone || h.Status != model.StatusAnswered || !h.Ended.After(r.Ended) {
		return false
	}
	if h.Action != graph.ActionStop && (h.Action != "" || !h.Accept) {
		return false
	}
	keys := failedReviewKeys(o)
	for _, f := range o.Run.Findings {
		if f.State == state.FindingOpen && keys[f.Report] && severe(f) {
			return false
		}
	}
	return true
}

// doneWave reports a fix wave that did the work: done or done-with-concerns.
func doneWave(f *state.StepRecord) bool {
	return f.State == state.StepDone && (f.Status == model.StatusDone || f.Status == model.StatusDoneWithConcerns)
}

// wavesAfter lists the fix wave records, live and archived, that ended after
// t, by end time.
func wavesAfter(o Observation, t time.Time) []*state.StepRecord {
	var out []*state.StepRecord
	for k, w := range o.Run.Steps {
		if strings.HasPrefix(state.Unarchived(k), finalFix) && w.State != state.StepRunning && w.Ended.After(t) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b *state.StepRecord) int { return a.Ended.Compare(b.Ended) })
	return out
}

// acceptedInLedger reports that no critical or important ledger entry of
// review r is open, at least one is accepted, and no wave ended done after r.
func acceptedInLedger(o Observation, r *state.StepRecord) bool {
	if slices.ContainsFunc(wavesAfter(o, r.Ended), doneWave) {
		return false
	}
	accepted := false
	for _, f := range o.Run.Findings {
		if f.Report != findingKey(r) || !severe(f) {
			continue
		}
		if f.State == state.FindingOpen {
			return false
		}
		accepted = accepted || f.State == state.FindingAccepted
	}
	return accepted
}

// unseenEdits lists each accepted failed final review that a fix wave
// outdated after the last human/fix-waves answer, without a re-review: the
// wave ended not done and left a tree the review did not run on (core spec
// 3.6 rule 4). The human accepted the findings before those edits existed.
func unseenEdits(o Observation) []string {
	var out []string
	for _, id := range []string{finalReview, finalRefactor} {
		if !acceptedFail(o, id) {
			continue
		}
		r := liveRec(o.Run, id)
		since := r.Ended
		if h := liveRec(o.Run, graph.HumanFixWavesStep); h != nil && h.Ended.After(since) {
			since = h.Ended
		}
		waves := slices.DeleteFunc(wavesAfter(o, since), doneWave)
		if n := len(waves); n > 0 && waves[n-1].Tree != "" && waves[n-1].Tree != r.Tree {
			out = append(out, fmt.Sprintf("%s was accepted and has not seen the edits of %s", id, waves[n-1].ID))
		}
	}
	return out
}

// severe reports a critical or important finding.
func severe(f state.Finding) bool {
	return f.Severity == string(report.SeverityCritical) || f.Severity == string(report.SeverityImportant)
}

// findingKey is the ledger key of review r: its report path, else its step id.
func findingKey(r *state.StepRecord) string {
	if r.Report != "" {
		return r.Report
	}
	return r.ID
}

// failedReviewKeys returns the ledger keys (report path, else step id) of
// the current failed final reviews: the entries the stop answer accepts
// (S17.5). An entry of a superseded review attempt is not among them.
func failedReviewKeys(o Observation) map[string]bool {
	keys := map[string]bool{}
	for _, id := range []string{finalReview, finalRefactor} {
		r := liveRec(o.Run, id)
		if r == nil || r.State != state.StepDone || r.Status != model.StatusFail {
			continue
		}
		if stale, known := o.Stale[id]; known && stale {
			continue
		}
		keys[findingKey(r)] = true
	}
	return keys
}

// gateBlockers lists every always-gate without a current pass.
func gateBlockers(o Observation) []string {
	var out []string
	if o.Cfg == nil {
		return nil
	}
	for _, g := range o.Cfg.Gates["always"] {
		if id := gatePrefix + g.Name; !currentPass(o, id, model.StatusPass) {
			out = append(out, id+" is not a current pass")
		}
	}
	return out
}

// currentPass reports a live, done record with one of the statuses that is
// not known to be stale.
func currentPass(o Observation, id string, ok ...model.Status) bool {
	r := liveRec(o.Run, id)
	if r == nil || r.State != state.StepDone || !slices.Contains(ok, r.Status) {
		return false
	}
	stale, known := o.Stale[id]
	return !known || !stale
}

// uncommitted lists the plan leaves whose item is not committed, in plan
// order.
func uncommitted(o Observation) []model.TaskID {
	var out []model.TaskID
	for _, id := range o.Plan.Leaves() {
		if it := o.Run.Items[id]; it == nil || !it.Committed {
			out = append(out, id)
		}
	}
	return out
}

func liveRec(run *state.RunState, id string) *state.StepRecord {
	if state.Archived(id) {
		return nil
	}
	return run.Steps[id]
}

// liveIDs lists the keys of the live records, sorted.
func liveIDs(run *state.RunState) []string {
	var out []string
	for id, r := range run.Steps {
		if r != nil && !state.Archived(id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// ReadyIDs lists the ids of d's ready steps, in decision order.
func ReadyIDs(d graph.Decision) []string {
	out := make([]string, len(d.Ready))
	for i, a := range d.Ready {
		out[i] = a.Step.ID
	}
	return out
}

func hasWaitLine(waiting []string, id string) bool {
	for _, line := range waiting {
		if strings.HasPrefix(line, id+":") {
			return true
		}
	}
	return false
}

func commitStep(task model.TaskID) string { return "task-" + string(task) + "/commit" }

func sorted(vs []Violation) []Violation {
	slices.SortFunc(vs, func(a, b Violation) int { return strings.Compare(a.String(), b.String()) })
	return vs
}
