// The graph-level world: a Backend that runs a Machine over an in-memory
// run, tree and HEAD, with no git, no files and no processes. Each World
// method mirrors one engine function (internal/engine), minus git:
//
//   - NewWorld: Start (the run state a fresh run begins with).
//   - Next: runPass, with refreshTiers, collect (and collectedIdx), facts
//     (and stampedStep), runEffects, runAuto, runCommit and markRunning.
//   - Finish: done, with scopeOf (and citedScope), chased, endMootChase
//     and archive.
//   - Ask: the record half of Ask.
//
// Statechart stage 5 moves this glue into chart actions; the list above
// names what moves. The World also calls graph.StartTier (Next, Finish) and
// graph.PendingWaves (runCommit) directly, outside the Machine, so a
// statechart Machine still gets the graph package's tier and final-wave
// rules until those move behind Machine too. Promotion, drift, replans, sweeps, briefs, metrics and
// the ledger are not mirrored: the graph alphabet never changes the plan or
// writes an undeclared file, and the ledger events Apply returns are dropped.
package fuzz

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/batches"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

const (
	// worldAutoLoops is the engine's maxAutoLoops.
	worldAutoLoops = 20
	// worldTick is how far each Next, Finish and Ask moves the clock, as the
	// engine tests' env.opts does.
	worldTick = time.Minute
)

// FallbackCite is the path a reviewer finding cites when its step has no
// leaf file. Both backends cite it, so their review scopes agree.
const FallbackCite = "a.txt"

// The shape of a graph-level episode.
const (
	graphLeaves = 4
	graphPasses = 300
)

// GraphStart is the clock a graph-level episode starts at, so every replay
// of a script runs the same episode.
var GraphStart = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// World is the graph-level Backend: a Machine over an in-memory run whose
// tree is a map from path to content version.
type World struct {
	m    Machine
	cfg  *config.Config
	plan *plan.Plan
	run  *state.RunState

	now, last time.Time

	// cur and head map each path to its content version (absent: no file).
	cur, head map[string]int
	// trees holds every interned tree by id; ids maps a tree key to its id.
	trees map[string]map[string]int
	ids   map[string]string

	jobs    []jobs.Job
	commits []oracle.Commit
	// headTask is the task of HEAD's commit, "" when HEAD is no task commit.
	headTask  model.TaskID
	headSHA   string
	shas      int
	questions int
	// sha is the commit a task commit made in this auto, as pass.sha.
	sha string
	// ledger holds the keyed ledger effects (the engine's AppendLedger skips
	// a key it holds). keyN, keyUsed and passCounted are the engine pass's
	// key count and Chart.Pass bookkeeping.
	ledger      []state.LedgerEvent
	keyN        int
	keyUsed     bool
	passCounted bool
}

var _ Backend = (*World)(nil)

// ConfigFor writes ConfigText to dir/spindle.toml and loads the config of a
// repo rooted at dir.
func ConfigFor(dir string) (*config.Config, error) {
	if err := os.WriteFile(filepath.Join(dir, "spindle.toml"), []byte(ConfigText), 0o644); err != nil {
		return nil, err
	}
	cfg, _, err := config.Load(dir)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// RunGraphScript runs one graph-level episode from GraphStart: the scenario
// and then the driver draw from one Source over script.
func RunGraphScript(cfg *config.Config, script []byte) (Result, error) {
	src := NewSource(script)
	sc := GenScenario(src, graphLeaves)
	w, err := NewWorld(GraphMachine{}, cfg, sc, GraphStart)
	if err != nil {
		return Result{}, err
	}
	return Run(w, NewDriver(src, GraphAlphabet), graphPasses), nil
}

// NewWorld starts a run of sc's plan at time start (Start).
func NewWorld(m Machine, cfg *config.Config, sc Scenario, start time.Time) (*World, error) {
	pl, err := sc.Plan()
	if err != nil {
		return nil, err
	}
	if errs := pl.Validate(cfg.PlanLimits()); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	w := &World{m: m, cfg: cfg, plan: pl, now: start.UTC(),
		cur: map[string]int{}, head: map[string]int{},
		trees: map[string]map[string]int{}, ids: map[string]string{}}
	empty := w.intern(map[string]int{})
	w.run = &state.RunState{ID: "fuzz", PlanPath: "plan.md", Mode: "plan", Label: sc.Slug,
		BaseCommit: empty, Branch: "test/fuzz-run", Created: start.UTC(), PlanHash: "fuzz", PlanVersion: 1,
		Steps: map[string]*state.StepRecord{}, Items: map[model.TaskID]*state.ItemState{}, Answers: map[string]string{}}
	return w, nil
}

// Tree model.

// intern returns the id of tree m: equal trees share one id "t<n>".
func (w *World) intern(m map[string]int) string {
	keys := slices.Sorted(maps.Keys(m))
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s\x00%d\n", k, m[k])
	}
	key := b.String()
	if id, ok := w.ids[key]; ok {
		return id
	}
	id := fmt.Sprintf("t%d", len(w.trees))
	w.ids[key] = id
	w.trees[id] = maps.Clone(m)
	return id
}

// tree is the current tree's id (snapshot).
func (w *World) tree() string { return w.intern(w.cur) }

// headTree is HEAD's tree id.
func (w *World) headTree() string { return w.intern(w.head) }

// diff lists, sorted, the paths in scope whose content differs between the
// trees a and b (DiffNames; DiffQuiet is an empty diff).
func (w *World) diff(a, b string, scope []string) []string {
	ta, tb := w.trees[a], w.trees[b]
	var out []string
	for _, p := range slices.Sorted(maps.Keys(ta)) {
		if ta[p] != tb[p] && inScope(scope, p) {
			out = append(out, p)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(tb)) {
		if _, seen := ta[p]; !seen && inScope(scope, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// inScope reports whether pathspec list scope selects p; an empty scope
// selects every path.
func inScope(scope []string, p string) bool {
	if len(scope) == 0 {
		return true
	}
	for _, spec := range scope {
		if lit, ok := strings.CutPrefix(spec, ":(literal)"); ok {
			if lit == p {
				return true
			}
		} else if pat, ok := strings.CutPrefix(spec, ":(glob)"); ok {
			if glob.Match(pat, p) {
				return true
			}
		} else if glob.Match(spec, p) {
			return true
		}
	}
	return false
}

// write bumps the content version of each file.
func (w *World) write(files []string) {
	for _, f := range files {
		w.cur[f]++
	}
}

// commit gives HEAD the current content of paths (commitPaths). It reports
// false, and commits nothing, when paths hold no change.
func (w *World) commit(paths []string, task model.TaskID) (string, bool) {
	changed := false
	for _, p := range paths {
		if w.head[p] != w.cur[p] {
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	for _, p := range paths {
		if v, ok := w.cur[p]; ok {
			w.head[p] = v
		} else {
			delete(w.head, p)
		}
	}
	w.shas++
	w.headSHA, w.headTask = fmt.Sprintf("c%d", w.shas), task
	return w.headSHA, true
}

// Clock.

// tick moves the clock one step, as each engine call's opts does.
func (w *World) tick() { w.now = w.now.Add(worldTick) }

// stamp returns a time never before an earlier stamp (pass.stamp).
func (w *World) stamp() time.Time {
	t := w.now
	if !t.After(w.last) {
		t = w.last.Add(time.Microsecond)
	}
	w.last = t
	return t
}

// Level is oracle.LevelGraph.
func (w *World) Level() string { return oracle.LevelGraph }

// Advance moves the clock by d.
func (w *World) Advance(d time.Duration) { w.now = w.now.Add(d) }

// Engine helpers, copied from internal/engine.

func worldLit(paths []string) []string {
	out := make([]string, len(paths))
	for i, f := range paths {
		out[i] = glob.LiteralPathspec(f)
	}
	return out
}

func worldStepTask(id string) model.TaskID {
	for _, pre := range []string{"task-", "parent-"} {
		if rest, ok := strings.CutPrefix(id, pre); ok {
			if t, _, found := strings.Cut(rest, "/"); found {
				return model.TaskID(t)
			}
		}
	}
	return ""
}

func worldIsCommandStep(id string) bool {
	switch {
	case strings.HasPrefix(id, "gate/"):
		return true
	case strings.HasPrefix(id, "task-") && strings.HasSuffix(id, "/code-check"):
		return true
	case strings.HasPrefix(id, "parent-") && strings.HasSuffix(id, "/check"):
		return true
	}
	return false
}

// worldStampedStep is the engine's stampedStep.
func worldStampedStep(id string) bool {
	switch {
	case strings.HasPrefix(id, "task-"):
		return strings.HasSuffix(id, "/code-check") || strings.HasSuffix(id, "/review")
	case strings.HasPrefix(id, "parent-"):
		return strings.HasSuffix(id, "/check")
	}
	return id == "final/review" || id == "final/refactor" || strings.HasPrefix(id, "gate/")
}

func worldLeafFiles(pl *plan.Plan, t *plan.Task) []string {
	if len(t.Children) == 0 {
		return slices.Clone(t.Files)
	}
	var out []string
	for _, c := range t.Children {
		if ct := pl.Tasks[c]; ct != nil {
			out = append(out, worldLeafFiles(pl, ct)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (w *World) leaf(id model.TaskID) *plan.Task { return w.plan.Tasks[id] }

// finishRecord stores a finished record and applies it.
func (w *World) finishRecord(rec *state.StepRecord, rep *report.Report) {
	w.run.Steps[rec.ID] = rec
	var files []string
	if strings.HasPrefix(rec.ID, "task-") {
		if t := w.leaf(rec.Task); t != nil {
			files = t.Files
		}
	}
	w.m.Apply(w.run, rec, rep, w.cfg, files)
	graph.ApplyParent(w.run, rec, w.cfg)
}

// Next (runPass).

// Next runs one pass: collect, refreshTiers, the Decide and auto loop, and
// markRunning.
func (w *World) Next() (graph.Decision, error) {
	w.tick()
	if w.run.Finished != nil {
		return graph.Decision{Done: true, Phase: graph.RunFinished}, nil
	}
	w.collect()
	w.refreshTiers()
	w.passCounted = false
	var d graph.Decision
	for i := 0; ; i++ {
		d = w.m.Decide(w.facts())
		w.runEffects(d.Effects)
		var autos []graph.Action
		for _, a := range d.Ready {
			if a.Step.Kind == model.StepKindAuto {
				autos = append(autos, a)
			}
		}
		if len(autos) == 0 {
			break
		}
		if i >= worldAutoLoops {
			return graph.Decision{}, fmt.Errorf("world: auto actions did not settle after %d loops", worldAutoLoops)
		}
		for _, a := range autos {
			if err := w.runAuto(a); err != nil {
				if w.run.AutoFailures == nil {
					w.run.AutoFailures = map[string]string{}
				}
				w.run.AutoFailures[a.Step.ID] = err.Error()
			} else {
				delete(w.run.AutoFailures, a.Step.ID)
			}
		}
		w.save(false) // the engine saves after its auto actions
	}
	graph.HoldWriters(&d, w.run, w.cfg.WritersCap(), w.now)
	w.markRunning(&d)
	w.save(true) // markRunning's save, the pass's last
	return d, nil
}

// save mirrors the engine's Chart.Pass rule: a save after keyed effects
// moves Pass on, and so does the pass's last save if none did yet (final).
func (w *World) save(final bool) {
	if c := w.run.Chart; c != nil && (w.keyUsed || (final && !w.passCounted)) {
		c.Pass++
		w.keyN, w.keyUsed, w.passCounted = 0, false, true
	}
}

// runEffects runs a Decide call's run effects on the in-memory run, as the
// engine's runEffects: archive and remove, StalePlanReview and the moot
// chase, and keyed ledger lines. Adopt, question and plan-commit effects
// touch only files and git, which the World does not model; an adoption
// never happens here, since the graph alphabet never changes the plan.
func (w *World) runEffects(effs []graph.RunEffect) {
	for _, e := range effs {
		switch e.Kind {
		case graph.RunEffectArchiveStep:
			w.effectKey() // the engine's chase-end slot
			if w.run.Steps[e.Step] == nil {
				continue
			}
			if e.Remove {
				delete(w.run.Steps, e.Step)
			} else {
				w.archive(e.Step)
			}
			if e.Stale {
				w.run.StalePlanReview = true
				w.endMootChase(e.Step)
			}
		case graph.RunEffectLedger:
			ev := e.Event
			ev.Key = w.effectKey()
			if ev.Key == "" || !slices.ContainsFunc(w.ledger, func(o state.LedgerEvent) bool { return o.Key == ev.Key }) {
				w.ledger = append(w.ledger, ev)
			}
		case graph.RunEffectAdoptPlan:
			// The engine's adoption reserves three key slots.
			w.effectKey()
			w.effectKey()
			w.effectKey()
		case graph.RunEffectRetryPlanCommit:
			w.effectKey() // the engine's commit slot
		case graph.RunEffectWriteQuestion:
		}
	}
}

// effectKey is the engine's effectKey over the World's run.
func (w *World) effectKey() string {
	if w.run.Chart == nil {
		return ""
	}
	w.keyN++
	w.keyUsed = true
	return fmt.Sprintf("%d/%d", w.run.Chart.Pass, w.keyN)
}

// refreshTiers recomputes the start tier of every leaf that has not started
// writing.
func (w *World) refreshTiers() {
	for _, id := range w.plan.Leaves() {
		it := w.run.Items[id]
		if it == nil || it.Committed || it.BaseTree != "" || it.Rounds != 0 {
			continue
		}
		started := false
		for key := range w.run.Steps {
			if strings.HasPrefix(key, "task-"+string(id)+"/implement") || strings.HasPrefix(key, "task-"+string(id)+"/fix-") {
				started = true
			}
		}
		if !started {
			it.Tier = graph.StartTier(w.cfg, w.plan.Tasks[id])
		}
	}
}

// jobsByStep groups command-step jobs, keeping list order.
func (w *World) jobsByStep() map[string][]jobs.Job {
	m := map[string][]jobs.Job{}
	for _, j := range w.jobs {
		if worldIsCommandStep(j.Step) {
			m[j.Step] = append(m[j.Step], j)
		}
	}
	return m
}

// collectedIdx is the position of the last job of step whose result the
// run already holds.
func (w *World) collectedIdx(js []jobs.Job, step string) int {
	best := -1
	for key, r := range w.run.Steps {
		if r.JobID == "" {
			continue
		}
		if state.Unarchived(key) == step || key == "human/job-"+step {
			best = max(best, slices.IndexFunc(js, func(j jobs.Job) bool { return j.ID == r.JobID }))
		}
	}
	return best
}

func (w *World) jobFinished(j jobs.Job) bool {
	return j.Ended != nil || jobs.State(j, w.now) == jobs.StateLost
}

// collect turns the newest uncollected result job of each command step into
// its record.
func (w *World) collect() {
	by := w.jobsByStep()
	for _, s := range slices.Sorted(maps.Keys(by)) {
		js := by[s]
		if slices.ContainsFunc(js, jobs.Alive) {
			continue
		}
		var res *jobs.Job
		for i := w.collectedIdx(js, s) + 1; i < len(js); i++ {
			if w.jobFinished(js[i]) && !js[i].Stopped && !jobs.InfraExit(&js[i]) {
				res = &js[i]
			}
		}
		if res == nil {
			continue
		}
		rec := &state.StepRecord{ID: s, Kind: model.StepKindCommand, Task: worldStepTask(s), State: state.StepDone,
			Tree: res.Tree, JobID: res.ID, Started: res.Started.UTC(), Ended: w.stamp()}
		if prev := w.run.Steps[s]; prev != nil {
			rec.Attempt = prev.Attempt
		}
		// Mirrors the engine: an archived stale failure keeps its attempt.
		if a := w.lastArchived(s); a != nil && a.Attempt > rec.Attempt {
			rec.Attempt = a.Attempt
		}
		rec.Attempt++
		if *res.ExitCode == 0 {
			rec.Status = model.StatusPass
		} else {
			rec.Status = model.StatusFail
			rec.Inputs = []string{res.Log}
		}
		rec.Scope = w.scopeOf(rec, nil)
		// A failed check whose tree is stale is stored archived (R2): its
		// job counts as collected, no fix opens, and the rules re-check.
		if rec.Status == model.StatusFail && worldFixableCheck(s) && w.staleAt(rec, w.tree()) {
			prev := w.run.Steps[s]
			w.run.Steps[s] = rec
			w.archive(s)
			if prev != nil {
				w.run.Steps[s] = prev
			}
			continue
		}
		w.finishRecord(rec, nil)
	}
}

// worldFixableCheck mirrors the engine's fixableCheck: a leaf code check or
// a parent check.
func worldFixableCheck(id string) bool {
	return (strings.HasPrefix(id, "task-") && strings.HasSuffix(id, "/code-check")) ||
		(strings.HasPrefix(id, "parent-") && strings.HasSuffix(id, "/check"))
}

// staleAt reports whether a path in r's scope changed between r's tree and
// cur.
func (w *World) staleAt(r *state.StepRecord, cur string) bool { return len(w.changedAt(r, cur)) > 0 }

// changedAt is the engine's changedSince: the paths in r's scope that changed
// between the tree r ran on, or the tree a stop answer accepted it at, and cur,
// without those that are again as a review was shown them.
func (w *World) changedAt(r *state.StepRecord, cur string) []string {
	if t := graph.AcceptedTree(w.run, r); t != "" {
		return w.diff(t, cur, r.Scope)
	}
	if r.Tree == "" || r.Tree == cur {
		return nil
	}
	out := w.diff(r.Tree, cur, r.Scope)
	if r.Shown == nil {
		return out
	}
	unlike := w.diff(r.Shown.Tree, cur, nil)
	return slices.DeleteFunc(out, func(f string) bool { return !slices.Contains(unlike, f) })
}

// stale maps each done, live, stamped record to whether a path in its scope
// changed since its tree, or a review has not seen what a commit takes.
func (w *World) stale() map[string]bool {
	cur := w.tree()
	out := map[string]bool{}
	for id, r := range w.run.Steps {
		if r.State != state.StepDone || r.Tree == "" || state.Archived(id) || !worldStampedStep(id) {
			continue
		}
		out[id] = w.staleAt(r, cur) || (len(w.unseen(r, cur)) > 0 && !graph.AwaitsWave(w.run, r))
	}
	return out
}

// unseen is the engine's unseen rule: the files the next commit on review rv
// takes from tree cur that rv has not seen as they are there. The World has no
// kept files and no quick mode.
func (w *World) unseen(rv *state.StepRecord, cur string) []string {
	if rv.Shown == nil || rv.State != state.StepDone {
		return nil
	}
	if graph.IsFinalReview(rv.ID) {
		seen := rv.Shown.Tree
		if t := graph.AcceptedTree(w.run, rv); t != "" {
			seen = t
		}
		if takes := w.waveChanges(cur); len(takes) > 0 {
			return w.diff(seen, cur, worldLit(takes))
		}
		return nil
	}
	t, it := w.leaf(rv.Task), w.run.Items[rv.Task]
	passed := rv.Status == model.StatusPass || rv.Status == model.StatusPassMinor
	if rv.ID != graph.TaskStep(rv.Task, "review") || t == nil || it == nil || it.Committed || !passed {
		return nil
	}
	takes := w.taskChanges(t, it, cur)
	out := slices.DeleteFunc(w.diff(rv.Shown.Tree, cur, worldLit(t.Files)), func(f string) bool {
		return !slices.Contains(takes, f) && !slices.Contains(rv.Shown.Files, f)
	})
	for _, f := range takes {
		if !slices.Contains(rv.Shown.Files, f) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// taskChanges lists the files the commit of leaf t takes from tree cur.
func (w *World) taskChanges(t *plan.Task, it *state.ItemState, cur string) []string {
	base := it.BaseTree
	if base == "" {
		base = w.run.BaseCommit
	}
	return w.uncommitted(w.diff(base, cur, worldLit(t.Files)), cur)
}

// uncommitted drops the files that HEAD holds as tree cur does.
func (w *World) uncommitted(files []string, cur string) []string {
	dirty := w.diff(w.headTree(), cur, nil)
	return slices.DeleteFunc(files, func(f string) bool { return !slices.Contains(dirty, f) })
}

// waveChanges lists the files the next final commit takes from tree cur: the
// edits since the base tree of the first wave not committed yet.
func (w *World) waveChanges(cur string) []string {
	waves := graph.PendingWaves(w.run)
	if len(waves) == 0 {
		return nil
	}
	return w.uncommitted(w.diff(w.run.Steps[waves[0]].BaseTree, cur, nil), cur)
}

// facts builds the Decide input.
func (w *World) facts() graph.Input {
	cur := w.tree()
	in := graph.Input{Run: w.run, Plan: w.plan, Cfg: w.cfg, Now: w.now,
		Stale: w.stale(), Unseen: map[string][]string{}, Changed: map[string][]string{}, WaveFiles: w.waveChanges(cur),
		JobAlive: map[string]bool{}, JobState: map[string]string{}, InfraExits: map[string]int{}}
	for id, r := range w.run.Steps {
		if out := w.unseen(r, cur); !state.Archived(id) && len(out) > 0 {
			in.Unseen[id] = out
		}
		if _, stamped := in.Stale[id]; stamped {
			if out := w.changedAt(r, cur); len(out) > 0 {
				in.Changed[id] = out
			}
		}
	}
	in.BranchClasses = pathclass.Classify(w.cfg.Classes, w.diff(w.run.BaseCommit, cur, nil))
	for _, d := range w.diff(w.headTree(), cur, nil) {
		if !slices.Contains(w.run.StartDirty, d) {
			in.DirtyPaths = append(in.DirtyPaths, d)
		}
	}
	in.Jobs = slices.Clone(w.jobs)
	for _, j := range w.jobs {
		in.JobState[j.ID] = jobs.State(j, w.now)
	}
	for step, js := range w.jobsByStep() {
		n := 0
		for i := w.collectedIdx(js, step) + 1; i < len(js); i++ {
			if w.jobFinished(js[i]) && jobs.InfraExit(&js[i]) {
				n++
			}
		}
		in.InfraExits[step] = n
	}
	return in
}

// runAuto runs one ready auto action in place.
func (w *World) runAuto(a graph.Action) error {
	id := a.Step.ID
	rec := &state.StepRecord{ID: id, Kind: model.StepKindAuto, Task: a.Step.Task, State: state.StepDone,
		Status: model.StatusPass, Started: w.stamp(), Tree: w.tree()}
	switch a.Auto {
	case "size-check":
		// Scenario leaves stay within every size threshold.
	case "batches":
		res, err := batches.Compute(w.plan)
		if err != nil {
			return err
		}
		w.run.Batches = res.Batches
	case "commit":
		ok, err := w.runCommit(a, rec)
		if err != nil {
			return err
		}
		if !ok {
			return nil // review marked stale: nothing recorded
		}
	default:
		return fmt.Errorf("unknown auto action %q for step %s", a.Auto, id)
	}
	if prev := w.run.Steps[id]; prev != nil {
		rec.Attempt = prev.Attempt
	}
	rec.Attempt++
	rec.Ended = w.stamp()
	w.finishRecord(rec, nil)
	if w.sha != "" && a.Step.Task != "" && strings.HasPrefix(id, "task-") {
		if it := w.run.Items[a.Step.Task]; it != nil {
			it.CommitSHA = w.sha
		}
	}
	w.sha = ""
	return nil
}

// runCommit commits one task, parent or final wave. It returns false when the
// reviewed paths changed since the review (the review is marked stale).
func (w *World) runCommit(a graph.Action, rec *state.StepRecord) (bool, error) {
	id := a.Step.ID
	cur := w.tree()
	switch {
	case strings.HasPrefix(id, "task-"):
		tid := a.Step.Task
		t := w.plan.Tasks[tid]
		rv := w.run.Steps[fmt.Sprintf("task-%s/review", tid)]
		it := w.run.Items[tid]
		if t == nil || rv == nil || it == nil {
			return false, fmt.Errorf("commit %s: missing review or item", id)
		}
		if len(w.unseen(rv, cur)) > 0 {
			rv.State = state.StepStale
			return false, nil
		}
		changed := w.taskChanges(t, it, cur)
		sha, done := w.commit(changed, tid)
		if done {
			w.commits = append(w.commits, oracle.Commit{Task: tid, SHA: sha,
				MatchesReview: len(w.diff(rv.Shown.Tree, w.headTree(), worldLit(changed))) == 0})
		} else if w.headTask == tid {
			sha = w.headSHA // priorCommit
		}
		for _, f := range t.Files {
			delete(w.run.PendingBases, f) // retirePending
		}
		rec.Round = it.Rounds
		w.sha = sha
	case strings.HasPrefix(id, "parent-"):
		tid := a.Step.Task
		t := w.plan.Tasks[tid]
		chk := w.run.Steps[fmt.Sprintf("parent-%s/check", tid)]
		fix := w.run.Steps[fmt.Sprintf("parent-%s/fix-1", tid)]
		if t == nil || chk == nil || fix == nil {
			return false, fmt.Errorf("commit %s: missing check or fix", id)
		}
		files := worldLeafFiles(w.plan, t)
		if len(w.diff(chk.Tree, cur, worldLit(files))) > 0 {
			chk.State = state.StepStale
			return false, nil
		}
		w.commit(w.diff(fix.BaseTree, chk.Tree, worldLit(files)), "")
	case strings.HasPrefix(id, "final/commit-"):
		n := strings.TrimPrefix(id, "final/commit-")
		fix := w.run.Steps["final/fix-"+n]
		if fix == nil {
			return false, fmt.Errorf("commit %s: missing fix wave", id)
		}
		changed := w.waveChanges(cur)
		if len(changed) > 0 {
			rv := w.run.Steps["final/review"]
			if rv == nil || rv.State != state.StepDone {
				return false, fmt.Errorf("commit %s: final/review has not reviewed %s", id, strings.Join(changed, ", "))
			}
			if len(w.unseen(rv, cur)) > 0 {
				rv.State = state.StepStale
				return false, nil
			}
		}
		w.commit(changed, "")
	default:
		return false, fmt.Errorf("unknown commit step %s", id)
	}
	return true, nil
}

// lastArchived returns the archived record of id with the highest attempt.
func (w *World) lastArchived(id string) *state.StepRecord {
	var best *state.StepRecord
	for k, r := range w.run.Steps {
		if strings.HasPrefix(k, id+state.ArchiveMarker) && (best == nil || r.Attempt > best.Attempt) {
			best = r
		}
	}
	return best
}

// markRunning records every ready agent, human, control and finish step as
// running and fills the step's report path.
func (w *World) markRunning(d *graph.Decision) {
	tree := w.tree()
	for i := range d.Ready {
		a := &d.Ready[i]
		s := &a.Step
		if s.Kind == model.StepKindCommand || s.Kind == model.StepKindAuto {
			continue
		}
		live := w.run.Steps[s.ID]
		prev := live
		if prev == nil {
			prev = w.lastArchived(s.ID)
		}
		rec := &state.StepRecord{ID: s.ID, Kind: s.Kind, Role: s.Role, Task: s.Task, State: state.StepRunning,
			Statuses: s.Statuses, Model: s.Model, Started: w.stamp(), Deadline: s.Deadline,
			Reason: s.Reason, BaseTree: tree, Attempt: 1, Inputs: a.Inputs, Actions: slices.Clone(s.Actions), Reruns: a.Reruns}
		if live != nil && len(rec.Inputs) == 0 && !graph.IsFinalReview(s.ID) {
			rec.Inputs = live.Inputs
		}
		if prev != nil {
			rec.Attempt = prev.Attempt + 1
			if strings.HasPrefix(s.ID, "final/fix-") && prev.BaseTree != "" {
				rec.BaseTree = prev.BaseTree
			}
		}
		if len(a.Scope) > 0 {
			rec.Scope = a.Scope
		}
		if t := w.leaf(s.Task); t != nil && strings.HasPrefix(s.ID, "task-") {
			if len(rec.Scope) == 0 {
				rec.Scope = worldLit(t.Files)
			}
			implement := s.ID == fmt.Sprintf("task-%s/implement", s.Task)
			if implement && w.run.Items[s.Task] == nil {
				w.run.Items[s.Task] = &state.ItemState{Tier: graph.StartTier(w.cfg, t)}
			}
			if it := w.run.Items[s.Task]; it != nil {
				rec.Round = it.Rounds
				if graph.IsWriter(s.Role) {
					rec.Tier = it.Tier
				}
				if implement && it.BaseTree == "" {
					it.BaseTree = tree
				}
			}
		} else if strings.HasPrefix(s.ID, "final/fix-") {
			rec.Tier = 0
		}
		if s.Kind == model.StepKindAgent && s.Role != model.RoleController {
			s.Report = worldReportPath(s.ID, rec.Attempt)
		}
		w.show(rec, tree)
		w.run.Steps[s.ID] = rec
	}
}

// show records what the package of a review shows, as the engine's writeBrief.
func (w *World) show(rec *state.StepRecord, tree string) {
	if !slices.Contains([]model.Role{model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer}, rec.Role) {
		return
	}
	rec.Shown = &state.Shown{Tree: tree}
	if t, it := w.leaf(rec.Task), w.run.Items[rec.Task]; t != nil && it != nil {
		base := it.BaseTree
		if base == "" {
			base = w.run.BaseCommit
		}
		rec.Shown.Files = w.diff(base, tree, worldLit(t.Files))
	}
}

func worldReportPath(step string, attempt int) string {
	return "reports/" + state.FileName(step, attempt) + ".md"
}

// Finish (done).

// Finish records outcome o of step s: a command appends its job; any other
// step needs a running record, which ends done.
func (w *World) Finish(s model.Step, o Outcome) error {
	w.tick()
	if _, ok := graph.TaskReplanID(s.ID); ok {
		return fmt.Errorf("%w: %s", ErrUnsupported, s.ID)
	}
	if s.Kind == model.StepKindCommand {
		w.finishCommand(s, o)
		return nil
	}
	rec := w.run.Steps[s.ID]
	switch {
	case rec == nil && strings.HasPrefix(s.ID, "chase/") && w.lastArchived(s.ID) != nil:
		return fmt.Errorf("step %s is not running", s.ID)
	case rec == nil:
		return fmt.Errorf("unknown step %s", s.ID)
	case rec.State != state.StepRunning:
		return fmt.Errorf("step %s is not running", s.ID)
	case w.run.Finished != nil:
		return fmt.Errorf("run %s is finished", w.run.ID)
	case o.Status == "":
		return fmt.Errorf("step %s needs a status", s.ID)
	case len(rec.Statuses) > 0 && !slices.Contains(rec.Statuses, o.Status):
		return fmt.Errorf("status %s not allowed for %s", o.Status, s.ID)
	case strings.HasPrefix(s.ID, "human/") && rec.Question == "":
		return fmt.Errorf("human step %s has no question", s.ID)
	}

	var rep *report.Report
	if rec.Kind == model.StepKindAgent && rec.Role != model.RoleController && rec.Role != "" {
		rep = w.reportOf(rec, o)
		if err := report.Validate(rep, rec.Role, rec.Statuses); err != nil {
			return fmt.Errorf("%s: %w", s.ID, err)
		}
		rec.Report = worldReportPath(rec.ID, rec.Attempt)
	}
	w.write(o.Writes)
	rec.State, rec.Status, rec.Ended, rec.Tree = state.StepDone, o.Status, w.stamp(), w.tree()
	rec.Scope = w.scopeOf(rec, rep)
	if strings.HasPrefix(s.ID, "human/") {
		rec.Report = "answers/" + state.FileName(rec.ID, rec.Attempt) + ".md"
		rec.Accept = o.Accept
		if len(rec.Actions) > 0 {
			// As the engine's fuzz backend answers: stop when the outcome
			// accepts and the step offers stop, else the first action; only
			// stop accepts (S17.5).
			rec.Action = rec.Actions[0]
			if o.Accept && slices.Contains(rec.Actions, graph.ActionStop) {
				rec.Action = graph.ActionStop
			}
			rec.Accept = rec.Action == graph.ActionStop
		}
		w.run.Answers[rec.ID] = "open"
	}
	w.finishRecord(rec, rep)
	if rec.Kind == model.StepKindAgent {
		w.endMootChase(s.ID)
	}

	switch {
	case strings.HasPrefix(s.ID, "chase/"):
		w.chased(strings.TrimPrefix(s.ID, "chase/"), o.Status)
	case strings.HasPrefix(s.ID, "human/job-"):
		if js := w.jobsByStep()[strings.TrimPrefix(s.ID, "human/job-")]; len(js) > 0 {
			rec.JobID = js[len(js)-1].ID
		}
	case s.ID == "finish":
		end := w.stamp()
		w.run.Finished, w.run.Outcome = &end, string(o.Status)
	}
	return nil
}

// finishCommand appends the job a command step ran. ExitLost leaves it with
// no end and no exit code: its processes are gone.
func (w *World) finishCommand(s model.Step, o Outcome) {
	id := fmt.Sprintf("jf%04d", len(w.jobs)+1)
	j := jobs.Job{ID: id, Run: w.run.ID, Step: s.ID, Argv: []string{"true"}, Tree: w.tree(),
		Started: w.now, Log: "jobs/" + id + ".log"}
	if o.Exit != ExitLost {
		end, code := w.now, o.Exit
		j.Ended, j.ExitCode = &end, &code
	}
	w.jobs = append(w.jobs, j)
}

// reportOf is the report a step with outcome o hands in. A reviewer
// finding cites the step's first leaf file, or FallbackCite.
func (w *World) reportOf(rec *state.StepRecord, o Outcome) *report.Report {
	rep := &report.Report{Status: o.Status}
	if graph.IsWriter(rec.Role) {
		rep.FilesChanged = slices.Clone(o.Writes)
		rep.Tests = "true"
	}
	if o.Severity != "" {
		cite := FallbackCite
		if t := w.leaf(rec.Task); t != nil && len(t.Files) > 0 {
			cite = t.Files[0]
		}
		rep.Findings = []report.Finding{{ID: "f1", Severity: o.Severity, Path: cite, Summary: "fuzz finding"}}
	}
	return rep
}

// scopeOf is the stamp scope of a finished step.
func (w *World) scopeOf(rec *state.StepRecord, rep *report.Report) []string {
	id := rec.ID
	declared := func() []string {
		if t := w.leaf(worldStepTask(id)); t != nil && strings.HasPrefix(id, "task-") {
			return worldLit(t.Files)
		}
		return nil
	}
	switch {
	case strings.HasPrefix(id, "task-") && strings.HasSuffix(id, "/review"):
		if rep != nil && len(rep.Findings) > 0 {
			if sc, ok := w.citedScope(rep.CitedPaths(), rec.Tree, w.run.BaseCommit); ok {
				return sc
			}
		}
		return declared()
	case id == "final/review" || id == "final/refactor":
		if rep != nil && len(rep.Findings) > 0 {
			if sc, ok := w.citedScope(rep.CitedPaths(), rec.Tree, w.run.BaseCommit); ok {
				return sc
			}
		}
		return worldLit(w.diff(w.run.BaseCommit, rec.Tree, nil))
	case strings.HasPrefix(id, "parent-"):
		if t := w.leaf(worldStepTask(id)); t != nil {
			return worldLit(worldLeafFiles(w.plan, t))
		}
	case strings.HasPrefix(id, "gate/"):
		return w.gateScope(strings.TrimPrefix(id, "gate/"))
	case strings.HasPrefix(id, "task-"):
		return declared()
	}
	return nil
}

// citedScope is the cited paths as a scope when each one is clean,
// repo-relative and a path of one of trees.
func (w *World) citedScope(cited []string, trees ...string) ([]string, bool) {
	known := map[string]bool{}
	for _, t := range trees {
		for p := range w.trees[t] {
			known[p] = true
		}
	}
	for _, c := range cited {
		if c == "" || path.Clean(c) != c || filepath.IsAbs(c) || strings.HasPrefix(c, "../") || !known[c] {
			return nil, false
		}
	}
	return worldLit(cited), true
}

// gateScope is the class globs of the gate's class; the always class and an
// unknown gate cover the whole tree.
func (w *World) gateScope(name string) []string {
	if slices.ContainsFunc(w.cfg.Gates["always"], func(g config.Gate) bool { return g.Name == name }) {
		return nil
	}
	classes := slices.Collect(maps.Keys(w.cfg.Gates))
	sort.Strings(classes)
	for _, c := range classes {
		if slices.ContainsFunc(w.cfg.Gates[c], func(g config.Gate) bool { return g.Name == name }) {
			return slices.Clone(w.cfg.Classes[c])
		}
	}
	return nil
}

// chased handles a chase's result for the agent step it names.
func (w *World) chased(target string, status model.Status) {
	t := w.run.Steps[target]
	if t == nil || t.State != state.StepRunning {
		return
	}
	switch status {
	case model.StatusStopped:
		w.archive(target)
	case model.StatusAnswered:
		t.Deadline = graph.ChaseDeadline(w.cfg, w.now)
	case model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
		model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext,
		model.StatusPass, model.StatusPassMinor, model.StatusFail, model.StatusFixed,
		model.StatusNeedsHuman, model.StatusReplan, model.StatusGuidance,
		model.StatusReplanned, model.StatusMerged, model.StatusAbandoned:
		// A chase answers only with stopped or answered; these never reach it.
	}
}

// endMootChase archives the running chase of target, which just finished.
func (w *World) endMootChase(target string) {
	id := "chase/" + target
	if c := w.run.Steps[id]; c != nil && c.State == state.StepRunning {
		w.archive(id)
	}
}

// archive moves a live record to the next free <id>@r<n> key; a running
// record ends stale.
func (w *World) archive(id string) {
	r := w.run.Steps[id]
	if r == nil {
		return
	}
	if r.State == state.StepRunning {
		r.State, r.Ended = state.StepStale, w.stamp()
	}
	n := 1
	for k := range w.run.Steps {
		if rest, ok := strings.CutPrefix(k, id+state.ArchiveMarker); ok {
			if v, err := strconv.Atoi(rest); err == nil {
				n = max(n, v+1)
			}
		}
	}
	w.run.Steps[id+state.ArchiveMarker+strconv.Itoa(n)] = r
	delete(w.run.Steps, id)
}

// Ask, Mutate, Snapshot.

// Ask raises the question of human step s.
func (w *World) Ask(s model.Step) error {
	w.tick()
	w.questions++
	q := fmt.Sprintf("questions/q%d.toml", w.questions)
	if r := w.run.Steps[s.ID]; r != nil {
		r.Question = q
		return nil
	}
	w.run.Steps[s.ID] = &state.StepRecord{ID: s.ID, Kind: model.StepKindHuman, Task: s.Task,
		State: state.StepRunning, Statuses: []model.Status{model.StatusAnswered}, Reason: s.Reason,
		Started: w.stamp(), Question: q, Attempt: 1}
	return nil
}

// LateReport does nothing: no plan edit reaches the World, so it interrupts no
// step.
func (w *World) LateReport(model.Step) ([]string, error) { return nil, nil }

// Mutate applies amnesia (the harness forgets; the world keeps its records)
// and advance. The engine-level kinds are not applied.
func (w *World) Mutate(m Mutation) (bool, error) {
	switch m.Kind {
	case MutAmnesia:
		return true, nil
	case MutAdvance:
		w.Advance(m.By)
		return true, nil
	case MutDrop, MutNarrow, MutGitFault:
		// Engine-level features: the graph alphabet never changes the plan or
		// touches git, so the World skips them by design.
		return false, nil
	}
	return false, fmt.Errorf("unknown mutation kind %q", m.Kind)
}

// Snapshot returns a copy of the run as state.json would reload it, with a
// roundtrip violation when Marshal, Unmarshal and Marshal differ. At done,
// Lost lists the paths that differ from HEAD.
func (w *World) Snapshot(done bool) (Snapshot, error) {
	b1, err := json.Marshal(w.run)
	if err != nil {
		return Snapshot{}, err
	}
	var rs state.RunState
	if err := json.Unmarshal(b1, &rs); err != nil {
		return Snapshot{}, err
	}
	b2, err := json.Marshal(&rs)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Run: &rs, Plan: w.plan, Cfg: w.cfg, Stale: w.stale(), Commits: slices.Clone(w.commits)}
	if !bytes.Equal(b1, b2) {
		snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.RoundTrip, Step: oracle.RunStep,
			Detail: "state does not survive a JSON round trip"})
	}
	if done {
		snap.Lost = w.diff(w.headTree(), w.tree(), nil)
	}
	return snap, nil
}
