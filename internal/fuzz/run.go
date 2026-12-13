package fuzz

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// Snapshot is the run as a backend sees it after a pass.
type Snapshot struct {
	Run  *state.RunState
	Plan *plan.Plan
	Cfg  *config.Config
	// Stale maps a step id to whether its record is stale.
	Stale map[string]bool
	// Commits lists every task commit of the run.
	Commits []oracle.Commit
	// Lost lists, at done, the paths whose last written content is not in HEAD.
	Lost []string
	// Extra holds the violations the backend found itself.
	Extra []oracle.Violation
}

// Backend is the engine level Run drives: the fake harness adapter.
type Backend interface {
	// Next runs one pass and returns its decision.
	Next() (graph.Decision, error)
	// Ask raises the question of human step s.
	Ask(s model.Step) error
	// Finish reports outcome o for step s.
	Finish(s model.Step, o Outcome) error
	// Advance moves the clock by d.
	Advance(d time.Duration)
	// Mutate applies m and reports whether it did.
	Mutate(m Mutation) (bool, error)
	// Snapshot returns the run; done is set once the run has finished.
	Snapshot(done bool) (Snapshot, error)
	// Level is the backend's level: oracle.LevelEngine or oracle.LevelGraph.
	Level() string
}

var (
	// ErrDropped reports a result the backend dropped. It ends an episode
	// only from the done snapshot, which has no retry.
	ErrDropped = errors.New("fuzz: result dropped")
	// ErrUnsupported reports a step the backend cannot finish.
	ErrUnsupported = errors.New("fuzz: unsupported step")
)

// End is how an episode ended.
type End string

// The episode ends.
const (
	EndDone        End = "done"
	EndStuck       End = "stuck"
	EndHuman       End = "human"
	EndUnsupported End = "unsupported"
	EndBudget      End = "budget"
	EndError       End = "error"
)

// Result is the outcome of one episode.
type Result struct {
	End    End
	Passes int
	// Trace holds one line per pass: the sorted ready ids, space-joined.
	Trace []string
	// Features are the features the driver noted, sorted.
	Features []string
	// FeaturePaths maps a feature to the sorted paths its faults left
	// unowned.
	FeaturePaths map[string][]string
	// Level is the backend's level.
	Level      string
	Violations []oracle.Violation
}

// Facts is what r noted, for matching known-failing entries.
func (r Result) Facts() oracle.Facts {
	return oracle.Facts{Features: r.Features, Paths: r.FeaturePaths, Level: r.Level}
}

const (
	// stallPasses is how many passes in a row may repeat with no change
	// before the episode ends with termination.
	stallPasses = 40
	// maxHumans is the ready human step that ends the episode.
	maxHumans = 9
	// holdBack is the chance in 100 that an in-flight step waits a pass.
	holdBack = 30
	// stuckStep is the step a stuck run ends at.
	stuckStep = "human/stuck"
)

// ScriptLen is the length of the script each seed of Seeds runs.
const ScriptLen = 512

// The features the driver and the loop note. A known-failing entry names
// them, so a typo would silently stop it matching.
const (
	FeatAmnesia    = "amnesia"
	FeatDrop       = "drop"
	FeatDropOrphan = "drop-orphan"
	FeatNarrow     = "narrow"
	FeatGitFault   = "git-fault"
	FeatUndeclared = "undeclared"
	// FeatUndeclaredFix is noted with FeatUndeclared when the undeclared
	// file is a task fixer's.
	FeatUndeclaredFix = "undeclared-fix"
	// FeatReplan is noted when the plan consultant asks for a replan.
	FeatReplan = "replan"
	// FeatTaskReplan is noted when a task-<id>/replan step finishes
	// replanned.
	FeatTaskReplan = "task-replan"
	// FeatStoppedWrite is noted when a stopped chase leaves partial edits
	// of its running writer target.
	FeatStoppedWrite = "stopped-write"
	// FeatResultUnderChase is noted when a step's result lands while its
	// chase is still out, so the chase reports on a step that already
	// finished.
	FeatResultUnderChase = "result-under-chase"
)

// episode is the loop state of one Run.
type episode struct {
	b      Backend
	d      *Driver
	r      Result
	seen   map[string]bool
	humans int
}

// Run drives b with d until the run is done, stuck, waits on too many
// humans, fails, or spends its budget of maxPasses passes. It checks the
// invariants after every pass.
func Run(b Backend, d *Driver, maxPasses int) Result {
	e := &episode{b: b, d: d, seen: map[string]bool{}}
	e.r.Level = b.Level()
	e.r.End = e.loop(maxPasses)
	e.r.Features = d.Features()
	e.r.FeaturePaths = d.FeaturePaths()
	return e.r
}

// loop runs the passes and returns how the episode ended.
func (e *episode) loop(maxPasses int) End {
	var last Snapshot
	var prevKey string
	streak := 0
	for pass := 1; pass <= maxPasses; pass++ {
		e.r.Passes = pass
		// last is empty until a pass returns a snapshot (pass 1 may drop).
		if pass >= 2 && last.Plan != nil && last.Run != nil {
			if m := e.d.Between(last.Plan, last.Run, last.Cfg); m.Kind != "" {
				ok, err := e.b.Mutate(m)
				if err != nil {
					return e.fail(oracle.RunStep, "mutate "+string(m.Kind), err)
				}
				if ok {
					for _, f := range m.Features {
						e.d.NotePaths(f, m.Paths...)
					}
					if m.Kind == MutAmnesia {
						// The controller forgets only its agents: the engine
						// chases only agent steps, humans answer on their own
						// and job records persist.
						e.d.inflight = slices.DeleteFunc(e.d.inflight, func(s model.Step) bool {
							return s.Kind == model.StepKindAgent
						})
					}
				}
			}
		}
		dec, err := e.b.Next()
		if errors.Is(err, ErrDropped) {
			continue
		}
		if err != nil {
			return e.fail(oracle.RunStep, "next", err)
		}
		snap, err := e.b.Snapshot(false)
		if errors.Is(err, ErrDropped) {
			continue
		}
		if err != nil {
			return e.fail(oracle.RunStep, "snapshot", err)
		}
		last = snap
		obs := oracle.Observation{Decision: dec, Run: snap.Run, Plan: snap.Plan, Cfg: snap.Cfg, Stale: snap.Stale}
		e.add(oracle.CheckDecision(obs)...)
		e.add(oracle.CheckCommits(snap.Commits)...)
		e.add(snap.Extra...)
		ready := sortedCopy(oracle.ReadyIDs(dec))
		e.r.Trace = append(e.r.Trace, strings.Join(ready, " "))

		if dec.Done {
			// Done has no retry: any error, ErrDropped included, leaves
			// CheckDone unrun, so it is a pass-error.
			fin, err := e.b.Snapshot(true)
			if err != nil {
				return e.fail(oracle.RunStep, "done snapshot (CheckDone not run)", err)
			}
			obs.Run, obs.Plan, obs.Cfg, obs.Stale = fin.Run, fin.Plan, fin.Cfg, fin.Stale
			e.add(oracle.CheckCommits(fin.Commits)...)
			e.add(fin.Extra...)
			e.add(oracle.CheckDone(obs, fin.Lost)...)
			return EndDone
		}
		if end, over := e.dispatch(dec, snap); over {
			return end
		}
		finished, end, over := e.finishInflight(snap)
		if over {
			return end
		}
		if len(dec.Ready) == 0 && len(e.d.inflight) == 0 {
			e.b.Advance(idleAdvance(snap.Cfg))
		}

		key := fmt.Sprintf("%d/%d|%s|%s", dec.Progress.Done, dec.Progress.Total,
			strings.Join(ready, " "), strings.Join(sortedCopy(dec.Waiting), "\n"))
		switch {
		case finished:
			streak = 0
		case key == prevKey:
			streak++
		default:
			streak = 1
		}
		prevKey = key
		if streak >= stallPasses {
			e.add(oracle.Violation{Invariant: oracle.Termination, Step: oracle.RunStep,
				Detail: fmt.Sprintf("no progress in %d passes; last trace %q", stallPasses, e.lastTrace())})
			return EndBudget
		}
	}
	e.add(oracle.Violation{Invariant: oracle.Termination, Step: oracle.RunStep,
		Detail: fmt.Sprintf("pass cap %d reached; last trace %q", maxPasses, e.lastTrace())})
	return EndBudget
}

// dispatch takes the ready steps of dec in order. It first checks
// double-dispatch and file-mutex on every ready step, then ends a stuck run,
// then asks human steps and adopts every ready step into in-flight.
func (e *episode) dispatch(dec graph.Decision, snap Snapshot) (End, bool) {
	stuck := false
	for _, a := range dec.Ready {
		s := a.Step
		switch s.Kind {
		case model.StepKindAgent, model.StepKindHuman, model.StepKindControl, model.StepKindFinish:
			if e.d.started[s.ID] {
				e.add(oracle.Violation{Invariant: oracle.DoubleDispatch, Step: s.ID, Detail: "ready while already started"})
			}
		case model.StepKindAuto, model.StepKindCommand:
			// Exempt from double-dispatch: autos run inside the pass, and a
			// command may be re-emitted while its job record is collected.
		}
		if leaf, ok := implementLeaf(s.ID); ok && !e.d.dispatched[leaf] {
			e.checkMutex(s.ID, leaf, snap)
			e.d.dispatched[leaf] = true
		}
		if s.ID == stuckStep && !stuck {
			stuck = true
			// A git-fault run may stop at human/stuck by design (plan
			// decision 4), so its stuck is no violation.
			if !e.d.features[FeatGitFault] {
				detail := s.Reason
				if detail == "" {
					detail = "run ended at " + stuckStep
				}
				e.add(oracle.Violation{Invariant: oracle.Stuck, Step: stuckStep, Detail: detail})
			}
		}
	}
	if stuck {
		return EndStuck, true
	}
	for _, a := range dec.Ready {
		s := a.Step
		if s.Kind == model.StepKindHuman {
			if e.humans++; e.humans >= maxHumans {
				return EndHuman, true
			}
			err := e.b.Ask(s)
			if errors.Is(err, ErrDropped) {
				continue
			}
			if err != nil {
				return e.fail(s.ID, "ask", err), true
			}
		}
		e.d.Adopt(s)
	}
	return "", false
}

// checkMutex adds a file-mutex violation for every dispatched leaf that is
// still an uncommitted plan leaf and shares a declared file with leaf.
func (e *episode) checkMutex(step string, leaf model.TaskID, snap Snapshot) {
	if snap.Plan == nil || snap.Plan.Tasks[leaf] == nil {
		return
	}
	mine := snap.Plan.Tasks[leaf].Files
	others := make([]model.TaskID, 0, len(e.d.dispatched))
	for id := range e.d.dispatched {
		others = append(others, id)
	}
	slices.Sort(others)
	for _, id := range others {
		t := snap.Plan.Tasks[id]
		if id == leaf || t == nil || len(t.Children) > 0 {
			continue
		}
		if snap.Run != nil {
			if it := snap.Run.Items[id]; it != nil && it.Committed {
				continue
			}
		}
		var shared []string
		for _, f := range mine {
			if slices.Contains(t.Files, f) {
				shared = append(shared, f)
			}
		}
		if len(shared) > 0 {
			e.add(oracle.Violation{Invariant: oracle.FileMutex, Step: step,
				Detail: fmt.Sprintf("declared %s also held by dispatched leaf %s", strings.Join(shared, ", "), id)})
		}
	}
}

// finishInflight finishes each in-flight step that is not held back. It
// reports whether any step finished.
func (e *episode) finishInflight(snap Snapshot) (finished bool, end End, over bool) {
	for _, s := range slices.Clone(e.d.inflight) {
		if !e.holds(s.ID) || e.d.src.Chance(holdBack) {
			continue
		}
		o := e.d.Outcome(s, snap.Plan)
		e.release(s.ID)
		if o.Lost {
			continue
		}
		if o.Late {
			e.b.Advance(idleAdvance(snap.Cfg))
		}
		err := e.b.Finish(s, o)
		if errors.Is(err, ErrUnsupported) {
			return finished, EndUnsupported, true
		}
		if err != nil && !errors.Is(err, ErrDropped) {
			return finished, e.fail(s.ID, "finish", err), true
		}
		if err == nil && e.d.started["chase/"+s.ID] {
			// Only the result that landed under the chase: the writes
			// the chased step made, not its task's earlier ones.
			e.d.NotePaths(FeatResultUnderChase, o.Writes...)
			if s.Kind == model.StepKindAgent {
				// The engine ends the chase of an agent step that finished
				// (endMootChase); the driver never finishes it.
				e.release("chase/" + s.ID)
				delete(e.d.started, "chase/"+s.ID)
			}
		}
		if _, ok := TaskReplanID(s.ID); err == nil && ok && o.Status == model.StatusReplanned {
			e.d.Note(FeatTaskReplan)
		}
		delete(e.d.started, s.ID)
		finished = finished || err == nil
		if target, ok := strings.CutPrefix(s.ID, "chase/"); ok && err == nil && o.Status == model.StatusStopped {
			delete(e.d.started, target)
			e.release(target)
		}
	}
	return finished, "", false
}

// holds reports whether id is in flight.
func (e *episode) holds(id string) bool {
	return slices.ContainsFunc(e.d.inflight, func(s model.Step) bool { return s.ID == id })
}

// release drops id from in-flight.
func (e *episode) release(id string) {
	e.d.inflight = slices.DeleteFunc(e.d.inflight, func(s model.Step) bool { return s.ID == id })
}

// add records each violation once, keyed by its String.
func (e *episode) add(vs ...oracle.Violation) {
	for _, v := range vs {
		if k := v.String(); !e.seen[k] {
			e.seen[k] = true
			e.r.Violations = append(e.r.Violations, v)
		}
	}
}

// fail adds a pass-error violation and returns EndError.
func (e *episode) fail(step, op string, err error) End {
	e.add(oracle.Violation{Invariant: oracle.PassError, Step: step, Detail: op + ": " + err.Error()})
	return EndError
}

func (e *episode) lastTrace() string {
	if len(e.r.Trace) == 0 {
		return ""
	}
	return e.r.Trace[len(e.r.Trace)-1]
}

// idleAdvance is one agent deadline plus a minute.
func idleAdvance(cfg *config.Config) time.Duration {
	minutes := 1
	if cfg != nil {
		minutes += cfg.Deadlines.AgentMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// implementLeaf parses "task-<id>/implement".
func implementLeaf(id string) (model.TaskID, bool) {
	rest, ok := strings.CutPrefix(id, "task-")
	if !ok {
		return "", false
	}
	leaf, ok := strings.CutSuffix(rest, "/implement")
	if !ok || leaf == "" || strings.Contains(leaf, "/") {
		return "", false
	}
	return model.TaskID(leaf), true
}

// TaskReplanID parses a "task-<id>/replan" step id into its task id.
func TaskReplanID(id string) (model.TaskID, bool) {
	rest, ok := strings.CutPrefix(id, "task-")
	if !ok {
		return "", false
	}
	task, ok := strings.CutSuffix(rest, "/replan")
	if !ok || task == "" {
		return "", false
	}
	return model.TaskID(task), true
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// Filter splits r's violations into those the known-failing list matches
// under r's facts and the fresh ones.
func Filter(r Result, k oracle.KnownFailing) (known, fresh []oracle.Violation) {
	for _, v := range r.Violations {
		if len(k.Match(v, r.Facts())) > 0 {
			known = append(known, v)
		} else {
			fresh = append(fresh, v)
		}
	}
	return known, fresh
}

// Judge logs r's known violations and fails t on each fresh one.
func Judge(t testing.TB, r Result, k oracle.KnownFailing) {
	t.Helper()
	known, fresh := Filter(r, k)
	for _, v := range known {
		t.Logf("known: %s (%s)", v, strings.Join(k.Match(v, r.Facts()), ", "))
	}
	if len(fresh) == 0 {
		return
	}
	tail := r.Trace[max(0, len(r.Trace)-10):]
	for _, v := range fresh {
		t.Errorf("%s\nend %s after %d passes, features [%s]\nlast trace:\n%s",
			v, r.End, r.Passes, strings.Join(r.Features, " "), strings.Join(tail, "\n"))
	}
}

// MustLoadKnown loads the known-failing list at path or fails t.
func MustLoadKnown(t testing.TB, path string) oracle.KnownFailing {
	t.Helper()
	k, err := oracle.LoadKnownFailing(path)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Seeds runs n subtests seed=s..s+n-1, each judging run on Script(seed,
// ScriptLen). s is SeedStart, so a scheduled run can try fresh seeds. A
// limit > 0 stops the loop once that much time has passed. When
// SPINDLE_FUZZ_OUT is set, a seed with a fresh violation writes its script
// there as <test name>-seed-<n>. Seeds returns how many seeds noted each
// feature.
func Seeds(t *testing.T, n int, limit time.Duration, k oracle.KnownFailing, run func(*testing.T, []byte) Result) map[string]int {
	t.Helper()
	hits := map[string]int{}
	name := strings.ReplaceAll(t.Name(), "/", "_")
	start := time.Now()
	first, err := SeedStart()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seeds %d..%d", first, first+n-1)
	for seed := first; seed < first+n; seed++ {
		if limit > 0 && time.Since(start) > limit {
			t.Logf("time limit %v reached before seed %d", limit, seed)
			break
		}
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			script := Script(uint64(seed), ScriptLen)
			r := run(t, script)
			for _, f := range r.Features {
				hits[f]++
			}
			Judge(t, r, k)
			if _, fresh := Filter(r, k); len(fresh) > 0 {
				if out := os.Getenv("SPINDLE_FUZZ_OUT"); out != "" {
					path := filepath.Join(out, fmt.Sprintf("%s-seed-%d", name, seed))
					if err := WriteCorpus(path, script); err != nil {
						t.Error(err)
					} else {
						t.Logf("script written to %s", path)
					}
				}
			}
		})
	}
	return hits
}

// SeedStart is the first seed Seeds runs: SPINDLE_FUZZ_SEED_START, or 1
// when it is unset. A set value that is not a positive integer is an error,
// so a scheduled run never silently re-runs the per-PR seeds.
func SeedStart() (int, error) {
	v := os.Getenv("SPINDLE_FUZZ_SEED_START")
	if v == "" {
		return 1, nil
	}
	if k, err := strconv.Atoi(v); err == nil && k > 0 {
		return k, nil
	}
	return 0, fmt.Errorf("fuzz: SPINDLE_FUZZ_SEED_START=%q is not a positive integer", v)
}
