// Package engine wires every spindle package into the run commands: start,
// next, done, check, ask, check-ask, new and plan check. All I/O of a run
// happens here; the decisions come from internal/graph.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/admit"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/stamp"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

const (
	engineLock   = "engine.lock"
	lockTimeout  = 10 * time.Minute
	maxAutoLoops = 20
)

// ErrNoRun means the workspace has no active run.
var ErrNoRun = state.ErrNoRun

// Options carries the clock and the warning sink. A nil Warn discards
// warnings.
type Options struct {
	Now  func() time.Time
	Warn io.Writer
	// crashAfterEffects is a test hook: a pass returns an error right after
	// it ran a Decide call's effects, before anything saves them.
	crashAfterEffects bool
	// testEffects is a test hook: its effects are appended to those of the
	// i-th Decide call of a locked pass, after the chart's own effects.
	testEffects func(i int) []graph.RunEffect
	// dispatchBlock makes a read-only pass count the dispatch block of each
	// issued step no agent started (F47): only spindle check sets it, so
	// wait, reprint and check-ask never write a block counter.
	dispatchBlock bool
	// stopJob is a test hook: it replaces jobs.Stop when the engine stops a
	// stale job.
	stopJob func(jobsDir, id string) error
}

func (o Options) now() time.Time {
	if o.Now == nil {
		return time.Now().UTC()
	}
	return o.Now().UTC()
}

// hostSample samples the host for the workers line. Tests replace it.
var hostSample = admit.Host

// pass is one engine pass over the active run. With mark false it is a pure
// in-memory computation: save, ledger and metrics do nothing.
type pass struct {
	ctx    context.Context
	root   string
	o      Options
	mark   bool
	repo   *gitx.Repo
	store  *state.Store
	cfg    *config.Config
	rs     *state.RunState
	plan   *plan.Plan
	errs   []error
	now    time.Time
	last   time.Time
	tree   string
	unlock func()

	sha         string
	buffering   bool
	pendEvents  []state.LedgerEvent
	pendMetrics []*state.StepRecord
	workers     int
	workersN    bool

	// keyN counts the ledger keys taken under the current Chart.Pass;
	// keyUsed is set when one was taken since the last save. passCounted is
	// set once a save of this pass moved Chart.Pass on; finalSave marks the
	// pass's last save (markRunning's). adopted is set when an effect
	// adopted a new plan version.
	keyN        int
	keyUsed     bool
	passCounted bool
	finalSave   bool
	adopted     bool
	// slotBase is the key an effect reserved for the lines of the helpers
	// it calls; slotJ counts those lines (<slotBase>.<j>).
	slotBase string
	slotJ    int
	// questions maps a human step to the engine question an effect wrote
	// for an attempt whose record does not run yet; save binds it.
	questions map[string]questionBind
	// scopeTrees caches scopeTree results; emptyTree is git's empty tree.
	scopeTrees map[string]string
	emptyTree  string
	// adoptedCache caches adoptedPlan for one plan state (version, path, hash
	// and mode), so a pass reads the adopted text, and runs its git
	// lookups, once.
	adoptedCache *adoptedText
}

// adoptedText is a cached adoptedPlan result and the plan state it holds for.
type adoptedText struct {
	key  string
	name string
	src  []byte
	err  error
}

// openPass opens the active run. With mark it takes the engine lock before
// it loads anything.
func openPass(ctx context.Context, root string, o Options, mark bool) (*pass, error) {
	repo, err := gitx.Open(root)
	if err != nil {
		return nil, err
	}
	store, err := state.Active(repo.Root)
	if err != nil {
		return nil, err
	}
	p := &pass{ctx: ctx, root: repo.Root, o: o, mark: mark, repo: repo, store: store, now: o.now()}
	if mark {
		unlock, err := flock.Lock(filepath.Join(store.Dir, engineLock), lockTimeout)
		if err != nil {
			return nil, err
		}
		p.unlock = unlock
	}
	if err := p.load(); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *pass) close() {
	if p.unlock != nil {
		p.unlock()
		p.unlock = nil
	}
}

func (p *pass) load() error {
	rs, err := p.store.Load()
	if err != nil {
		return err
	}
	cfg, _, err := config.Load(p.root)
	if err != nil {
		return err
	}
	p.rs, p.cfg = rs, cfg
	p.loadPlan()
	return nil
}

// loadPlan parses and validates the adopted plan (adoptedPlan; S17.8). Its
// problems go to p.errs and the plan stays nil on a parse error. The live
// file's own problems are PlanFacts.LiveErrs (planFacts).
func (p *pass) loadPlan() {
	p.plan, p.errs = nil, nil
	name, src, err := p.adoptedPlan()
	if err != nil {
		p.errs = []error{fmt.Errorf("read plan: %w", err)}
		return
	}
	pl, err := plan.Parse(name, src)
	if err != nil {
		p.errs = []error{err}
		return
	}
	p.errs = append(p.errs, planProblems(pl, p.runLimits())...)
	derive(pl, p.cfg)
	p.plan = pl
}

// adoptedPlan returns the name and text of the adopted plan: the copy of the
// current plan version, or, when that copy is missing (a hand-made run), the
// first of the live file, the plan file at HEAD and at BaseCommit whose hash
// is the adopted hash, else the live file (planFacts then sets
// PlanFacts.AdoptedUnknown, S17.8). So a live edit made before the first pass
// of such a run is still an edit, not the adopted plan. The result is cached
// for the plan state it was found for.
func (p *pass) adoptedPlan() (string, []byte, error) {
	key := fmt.Sprintf("%d\x00%s\x00%s\x00%s", p.rs.PlanVersion, p.rs.PlanPath, p.rs.PlanHash, p.rs.Mode)
	if a := p.adoptedCache; a != nil && a.key == key {
		return a.name, a.src, a.err
	}
	name, src, err := p.findAdopted()
	p.adoptedCache = &adoptedText{key: key, name: name, src: src, err: err}
	return name, src, err
}

// findAdopted searches the adopted text for adoptedPlan.
func (p *pass) findAdopted() (string, []byte, error) {
	cp := p.planCopyBefore(p.rs.PlanVersion)
	if b, err := os.ReadFile(cp); err == nil {
		return cp, b, nil
	}
	live, err := os.ReadFile(p.rs.PlanPath)
	if err != nil || hashText(live) == p.rs.PlanHash {
		return p.rs.PlanPath, live, err
	}
	if rel, err := filepath.Rel(p.root, p.rs.PlanPath); err == nil && !pathclass.Escapes(rel) {
		for _, rev := range []string{"HEAD", p.rs.BaseCommit} {
			b, err := p.repo.Run(p.ctx, nil, "show", rev+":"+filepath.ToSlash(rel))
			if err == nil && hashText(b) == p.rs.PlanHash {
				return p.rs.PlanPath, b, nil
			}
		}
	}
	return p.rs.PlanPath, live, nil
}

// derive adds the data-migration risk tag to a leaf that declares a schema
// file (spec 4.5). The plan file is not changed.
func derive(pl *plan.Plan, cfg *config.Config) {
	for _, id := range pl.Leaves() {
		t := pl.Tasks[id]
		if slices.Contains(t.Risk, model.RiskDataMigration) {
			continue
		}
		if len(cfg.SchemaPaths(t.Files)) > 0 {
			t.Risk = append(slices.Clone(t.Risk), model.RiskDataMigration)
		}
	}
}

// stamp returns a time that is never before an earlier one of this pass, so
// records written in one pass keep their order.
func (p *pass) stamp() time.Time {
	t := p.o.now()
	if !t.After(p.last) {
		t = p.last.Add(time.Microsecond)
	}
	p.last = t
	return t
}

// warn prints a warning to Options.Warn; a nil Warn discards it (Options).
func (p *pass) warn(format string, args ...any) {
	if p.o.Warn == nil {
		return
	}
	fmt.Fprintf(p.o.Warn, "spindle: warning: "+format+"\n", args...)
}

func (p *pass) save() error {
	if !p.mark {
		return nil
	}
	// Chart.Pass moves on once per pass, at its last save, and also at an
	// earlier save that follows keyed effects, so no key is used under two
	// meanings. A save before any effect (the one before Decide) keeps it,
	// so a pass replayed after a crash reuses the same keys (S17.8).
	if c := p.rs.Chart; c != nil && (p.keyUsed || (p.finalSave && !p.passCounted)) {
		c.Pass++
		p.keyN, p.keyUsed, p.passCounted = 0, false, true
	}
	p.bindQuestions()
	p.rs.Writer = binaryVersion()
	return p.store.Update(func(cur *state.RunState) error {
		v := cur.Version
		*cur = *p.rs
		cur.Version = v
		return nil
	})
}

func (p *pass) ledger(ev state.LedgerEvent) {
	// A helper an effect calls (orphan notes, commit, chase end) writes its
	// lines under the key the effect reserved for them, so a replay skips
	// them.
	if ev.Key == "" && p.slotBase != "" {
		p.slotJ++
		ev.Key = fmt.Sprintf("%s.%d", p.slotBase, p.slotJ)
	}
	if ev.Time.IsZero() {
		ev.Time = p.stamp()
	}
	if !p.mark {
		return
	}
	if p.buffering {
		p.pendEvents = append(p.pendEvents, ev)
		return
	}
	if err := p.store.AppendLedger(ev); err != nil {
		fmt.Fprintf(os.Stderr, "spindle: ledger: %v\n", err)
	}
}

func (p *pass) ledgers(evs []state.LedgerEvent) {
	for _, ev := range evs {
		p.ledger(ev)
	}
}

func (p *pass) note(step string, task model.TaskID, format string, args ...any) {
	p.ledger(state.LedgerEvent{Kind: state.KindNote, Step: step, Task: task, Text: fmt.Sprintf(format, args...)})
}

func (p *pass) snapshot() (string, error) {
	if p.tree != "" {
		return p.tree, nil
	}
	t, err := p.repo.Snapshot(p.ctx)
	if err != nil {
		return "", err
	}
	p.tree = t
	return t, nil
}

// lit gives the :(literal) pathspecs the engine stores in a record's Scope;
// graph.LiteralPathspecs owns the mapping.
func lit(paths []string) []string {
	return graph.LiteralPathspecs(paths)
}

// planHash is the hex sha256 of the plan with every checked box unchecked.
func planHash(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return hashText(b), nil
}

// hashText is the plan hash of a plan text.
func hashText(b []byte) string {
	sum := sha256.Sum256([]byte(plan.UncheckBoxes(string(b))))
	return hex.EncodeToString(sum[:])
}

// leaf returns the plan task of a task id, or nil.
func (p *pass) leaf(id model.TaskID) *plan.Task {
	if p.plan == nil {
		return nil
	}
	return p.plan.Tasks[id]
}

// leafFiles returns the files of every leaf under t, sorted and unique.
func leafFiles(pl *plan.Plan, t *plan.Task) []string {
	if len(t.Children) == 0 {
		return slices.Clone(t.Files)
	}
	var out []string
	for _, c := range t.Children {
		if ct := pl.Tasks[c]; ct != nil {
			out = append(out, leafFiles(pl, ct)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// stepTask returns the plan task id a step id names: task-<id>/..., or
// parent-<id>/...
func stepTask(id string) model.TaskID {
	for _, pre := range []string{graph.TaskPrefix, graph.ParentPrefix} {
		if rest, ok := strings.CutPrefix(id, pre); ok {
			if t, _, found := strings.Cut(rest, "/"); found {
				return model.TaskID(t)
			}
		}
	}
	return ""
}

// isCommandStep reports ids whose result the engine records from a job.
func isCommandStep(id string) bool {
	switch {
	case strings.HasPrefix(id, graph.GatePrefix):
		return true
	case graph.IsTaskStep(id) && strings.HasSuffix(id, "/code-check"):
		return true
	case strings.HasPrefix(id, graph.ParentPrefix) && strings.HasSuffix(id, "/check"):
		return true
	}
	return false
}

// scopeOf is the stamp scope of a finished step.
func (p *pass) scopeOf(rec *state.StepRecord, rep *report.Report) ([]string, error) {
	id := rec.ID
	declared := func() []string {
		if t := p.leaf(stepTask(id)); t != nil && graph.IsTaskStep(id) {
			return lit(t.Files)
		}
		return nil
	}
	switch {
	case graph.IsTaskStep(id) && strings.HasSuffix(id, "/review"):
		if rep != nil && len(rep.Findings) > 0 {
			if sc, ok, err := p.citedScope(rep.CitedPaths(), rec.Tree, p.rs.BaseCommit); err != nil || ok {
				return sc, err
			}
		}
		return declared(), nil
	case graph.IsFinalReview(id):
		if rep != nil && len(rep.Findings) > 0 {
			if sc, ok, err := p.citedScope(rep.CitedPaths(), rec.Tree, p.rs.BaseCommit); err != nil || ok {
				return sc, err
			}
		}
		names, err := p.repo.DiffNames(p.ctx, p.rs.BaseCommit, rec.Tree)
		if err != nil {
			return nil, err
		}
		return lit(names), nil
	case strings.HasPrefix(id, graph.ParentPrefix):
		if t := p.leaf(stepTask(id)); t != nil {
			return lit(leafFiles(p.plan, t)), nil
		}
	case strings.HasPrefix(id, graph.GatePrefix):
		return p.gateScope(strings.TrimPrefix(id, graph.GatePrefix)), nil
	case graph.IsTaskStep(id):
		return declared(), nil
	}
	return nil, nil
}

// citedScope turns the paths a report cites into a stamp scope. A path the
// reviewer typed (with a line suffix, another case, absolute or outside the
// repo) would name no file and never go stale, or break the comparison. So
// the scope is the cited paths only when each one is clean, repo-relative and
// an entry of one of trees; otherwise ok is false and the caller uses its
// declared scope.
func (p *pass) citedScope(cited []string, trees ...string) (scope []string, ok bool, err error) {
	known := map[string]bool{}
	for _, t := range trees {
		out, err := p.repo.Git(p.ctx, "ls-tree", "-r", "--name-only", "-z", t)
		if err != nil {
			return nil, false, err
		}
		for _, n := range strings.Split(out, "\x00") {
			if n != "" {
				known[n] = true
			}
		}
	}
	for _, c := range cited {
		if c == "" || path.Clean(c) != c || filepath.IsAbs(c) || strings.HasPrefix(c, "../") || !known[c] {
			return nil, false, nil
		}
	}
	return lit(cited), true, nil
}

// stampScope is the scope a stamp comparison uses. The live plan file is
// left out: a checkbox tick must not make a recorded result stale (a real
// plan change is drift, which planHash sees).
func (p *pass) stampScope(scope []string) []string {
	if p.rs.Mode == "quick" {
		return scope
	}
	rel, err := filepath.Rel(p.root, p.rs.PlanPath)
	if err != nil || pathclass.Escapes(rel) {
		return scope
	}
	rel = filepath.ToSlash(rel)
	if len(scope) == 0 {
		return []string{":(exclude,literal)" + rel}
	}
	rest := slices.DeleteFunc(slices.Clone(scope), func(sp string) bool { return sp == glob.LiteralPathspec(rel) })
	if len(rest) == 0 {
		return scope
	}
	// A class glob may match the plan file too: exclude it explicitly.
	return append(rest, ":(exclude,literal)"+rel)
}

// gateScope is the class globs of the gate's class; the always class and an
// unknown gate cover the whole tree (empty scope).
func (p *pass) gateScope(name string) []string {
	if slices.ContainsFunc(p.cfg.Gates["always"], func(g config.Gate) bool { return g.Name == name }) {
		return nil
	}
	classes := make([]string, 0, len(p.cfg.Gates))
	for c := range p.cfg.Gates {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	for _, c := range classes {
		if slices.ContainsFunc(p.cfg.Gates[c], func(g config.Gate) bool { return g.Name == name }) {
			return slices.Clone(p.cfg.Classes[c])
		}
	}
	return nil
}

// refreshTiers recomputes the start tier of every leaf that has not started
// writing (no BaseTree, no live writer record, not committed): a plan change
// may have altered its risk tags or files. Items are created at the first
// implement emission, not here.
func (p *pass) refreshTiers() {
	if p.plan == nil {
		return
	}
	for _, id := range p.plan.Leaves() {
		it := p.rs.Items[id]
		if it == nil || it.Committed || it.BaseTree != "" || it.Rounds != 0 {
			continue
		}
		started := false
		for key := range p.rs.Steps {
			if graph.IsTaskWriterStep(key, id) {
				started = true
			}
		}
		if !started {
			it.Tier = graph.StartTier(p.cfg, p.plan.Tasks[id])
		}
	}
}

// jobFinished reports a job that has ended or whose processes are gone.
func jobFinished(j jobs.Job, now time.Time) bool {
	return j.Ended != nil || jobs.State(j, now) == jobs.StateLost
}

// jobInfraExit reports a finished job that ended without a result of its own
// (see jobs.InfraExit).
func jobInfraExit(j jobs.Job, now time.Time) bool {
	return jobFinished(j, now) && jobs.InfraExit(&j)
}

// jobResult reports a finished job whose exit is a result. A job the engine
// stopped itself is neither a result nor an infrastructure exit.
func jobResult(j jobs.Job, now time.Time) bool {
	return jobFinished(j, now) && !j.Stopped && !jobs.InfraExit(&j)
}

// jobIndex returns the position of job id in js, or -1.
func jobIndex(js []jobs.Job, id string) int {
	return slices.IndexFunc(js, func(j jobs.Job) bool { return j.ID == id })
}

// collectedIdx is the position of the last job of step whose result (or
// human answer) the run already holds.
func (p *pass) collectedIdx(js []jobs.Job, step string) int {
	best := -1
	for key, r := range p.rs.Steps {
		if r.JobID == "" {
			continue
		}
		if state.Unarchived(key) == step || key == graph.HumanJobStep(step) {
			best = max(best, jobIndex(js, r.JobID))
		}
	}
	return best
}

// jobsByStep groups command-step jobs, keeping list order.
func jobsByStep(all []jobs.Job) map[string][]jobs.Job {
	m := map[string][]jobs.Job{}
	for _, j := range all {
		if isCommandStep(j.Step) {
			m[j.Step] = append(m[j.Step], j)
		}
	}
	return m
}

// collect turns finished command jobs into step records.
func (p *pass) collect(all []jobs.Job) error {
	by := jobsByStep(all)
	steps := make([]string, 0, len(by))
	for s := range by {
		steps = append(steps, s)
	}
	sort.Strings(steps)
	for _, s := range steps {
		js := by[s]
		if slices.ContainsFunc(js, jobs.Alive) {
			continue
		}
		// A task or parent step is scoped by the plan. While the plan does
		// not parse there is none, and an empty scope is the whole tree: a
		// later pass with a plan collects the job instead.
		if p.plan == nil && stepTask(s) != "" {
			continue
		}
		after := p.collectedIdx(js, s)
		var res *jobs.Job
		for i := after + 1; i < len(js); i++ {
			if jobResult(js[i], p.now) {
				res = &js[i]
			}
		}
		if res == nil {
			continue
		}
		rec := &state.StepRecord{
			ID: s, Kind: model.StepKindCommand, Task: stepTask(s), State: state.StepDone,
			Tree: res.Tree, JobID: res.ID, Started: res.Started.UTC(), Ended: p.stamp(),
		}
		if prev := p.rs.Steps[s]; prev != nil {
			rec.Attempt = prev.Attempt
		}
		// An archived failure of s keeps its attempt number: the next record
		// of s counts from the highest archived one too.
		if a := p.lastArchived(s); a != nil && a.Attempt > rec.Attempt {
			rec.Attempt = a.Attempt
		}
		rec.Attempt++
		if *res.ExitCode == 0 {
			rec.Status = model.StatusPass
		} else {
			rec.Status = model.StatusFail
			rec.Inputs = []string{res.Log}
		}
		sc, err := p.scopeOf(rec, nil)
		if err != nil {
			return err
		}
		rec.Scope = sc
		if rec.Status == model.StatusFail && fixableCheck(s) && rec.Tree != "" {
			stale, err := p.staleResult(rec)
			if err != nil {
				return err
			}
			if stale {
				p.collectStale(rec)
				continue
			}
		}
		p.finishRecord(rec, nil)
	}
	return nil
}

// fixableCheck reports a check whose failure opens a fix: a leaf code check
// or a parent check.
func fixableCheck(id string) bool {
	return isCommandStep(id) && !strings.HasPrefix(id, graph.GatePrefix)
}

// staleResult reports whether a path in rec's scope changed since rec's
// tree, as facts does for done records.
func (p *pass) staleResult(rec *state.StepRecord) (bool, error) {
	tree, err := p.snapshot()
	if err != nil {
		return false, err
	}
	return stamp.Stale(p.ctx, p.repo, stamp.Stamp{Tree: rec.Tree, Scope: p.stampScope(rec.Scope)}, tree)
}

// collectStale stores a failed check result whose tree is stale as an
// archived record (R2). collectedIdx counts its job, so it is collected
// once; neither Apply nor ApplyParent runs, so no fix opens and Rounds and
// Tier stay. The step keeps no new live record, so the rules re-issue the
// check on the current tree.
func (p *pass) collectStale(rec *state.StepRecord) {
	prev := p.rs.Steps[rec.ID]
	p.rs.Steps[rec.ID] = rec
	p.archive(rec.ID)
	if prev != nil {
		p.rs.Steps[rec.ID] = prev
	}
	p.note(rec.ID, rec.Task, "%s: stale failure, re-check", rec.ID)
}

// finishRecord stores a finished record, applies it to the item state and
// records its metrics.
func (p *pass) finishRecord(rec *state.StepRecord, rep *report.Report) {
	p.rs.Steps[rec.ID] = rec
	// A new done record fires step-done whatever its end time: a frozen clock
	// can give a re-run the end time of the record it replaces.
	if c := p.rs.Chart; c != nil {
		delete(c.Seen.Done, rec.ID)
	}
	var files []string
	if graph.IsTaskStep(rec.ID) {
		if t := p.leaf(rec.Task); t != nil {
			files = t.Files
		}
	}
	p.ledgers(graph.Apply(p.rs, rec, rep, p.cfg, files))
	p.ledgers(graph.ApplyParent(p.rs, rec, p.cfg))
	p.metric(rec)
}

// flush writes the ledger events and metrics a buffering pass held back. A
// pass buffers until its state is saved, so a failed pass writes neither and
// a retry never duplicates a line.
func (p *pass) flush() {
	p.buffering = false
	for _, ev := range p.pendEvents {
		p.ledger(ev)
	}
	for _, rec := range p.pendMetrics {
		p.metric(rec)
	}
	p.pendEvents, p.pendMetrics = nil, nil
}

func (p *pass) metric(rec *state.StepRecord) {
	if !p.mark {
		return
	}
	if p.buffering {
		c := *rec
		p.pendMetrics = append(p.pendMetrics, &c)
		return
	}
	e := metrics.Entry{
		Run: p.rs.ID, Label: p.rs.Label, Mode: p.rs.Mode, Step: rec.ID, Kind: rec.Kind,
		Role: rec.Role, Task: rec.Task, Model: rec.Model, Tier: rec.Tier, Round: rec.Round,
		Status: rec.Status, InputTokens: rec.InputTokens, OutputTokens: rec.OutputTokens,
		TotalTokens: rec.Tokens, Started: rec.Started, Ended: rec.Ended,
	}
	if rec.Dispatched != nil {
		e.Dispatched = *rec.Dispatched
	}
	if t := p.leaf(rec.Task); t != nil && graph.IsTaskStep(rec.ID) {
		for _, r := range t.Risk {
			e.Risk = append(e.Risk, string(r))
		}
	}
	if err := metrics.Record(p.root, e, p.cfg.Prices); err != nil {
		fmt.Fprintf(os.Stderr, "spindle: metrics: %v\n", err)
	}
}

// sweepOptions gives the sweep the configured shared helpers.
func sweepOptions(cfg *config.Config) *jobs.Options {
	return &jobs.Options{SharedHelpers: sharedOf(cfg)}
}

// sharedOf maps the configured shared helpers to the jobs type.
func sharedOf(cfg *config.Config) []jobs.SharedHelper {
	out := make([]jobs.SharedHelper, len(cfg.Processes.Shared))
	for i, h := range cfg.Processes.Shared {
		out[i] = jobs.SharedHelper{Helper: h.Helper, Users: h.Users}
	}
	return out
}

// protectedBranches returns cfg.Branch.Protected when set; else the remote
// HEAD's target when it is set; else the union of init.defaultBranch (when
// set), "main" and "master", sorted and unique.
func protectedBranches(ctx context.Context, repo *gitx.Repo, cfg *config.Config) []string {
	if len(cfg.Branch.Protected) > 0 {
		return cfg.Branch.Protected
	}
	if name, ok := repo.DefaultBranch(ctx); ok {
		return []string{name}
	}
	set := []string{"main", "master"}
	if name, ok := repo.InitDefaultBranch(ctx); ok {
		set = append(set, name)
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// sparesOf converts the configured spare entries.
func sparesOf(cfg *config.Config) []jobs.Spare {
	out := make([]jobs.Spare, len(cfg.Processes.Spare))
	for i, s := range cfg.Processes.Spare {
		out[i] = jobs.Spare{Exe: s.Exe, Arg: s.Arg}
	}
	return out
}

// sweep kills the leftovers of steps that ended.
func (p *pass) sweep() {
	steps := map[string]jobs.StepEnd{}
	for key, r := range p.rs.Steps {
		id := state.Unarchived(key)
		cur, seen := steps[id]
		switch {
		case key == id:
			steps[id] = jobs.StepEnd{Running: r.State == state.StepRunning, Ended: r.Ended}
		case !seen:
			steps[id] = jobs.StepEnd{Ended: r.Ended}
		case !cur.Running && r.Ended.After(cur.Ended) && p.rs.Steps[id] == nil:
			steps[id] = jobs.StepEnd{Ended: r.Ended}
		}
	}
	killed, err := sweepOptions(p.cfg).SweepTagged(p.store.JobsDir(), jobs.RunToken(p.root, p.rs.ID), steps, p.rs.Finished != nil, sparesOf(p.cfg))
	if err != nil {
		fmt.Fprintf(os.Stderr, "spindle: sweep: %v\n", err)
		return
	}
	ids := make([]string, 0, len(killed))
	for s := range killed {
		ids = append(ids, s)
	}
	sort.Strings(ids)
	for _, s := range ids {
		name := s
		if name == "" {
			name = "(no step)"
		}
		p.note(s, stepTask(s), "killed %d leftover processes of %s", killed[s], name)
	}
}

// facts builds the Decide input.
func (p *pass) facts() (graph.Input, error) {
	tree, err := p.snapshot()
	if err != nil {
		return graph.Input{}, err
	}
	in := graph.Input{Run: p.rs, Plan: p.plan, Cfg: p.cfg, Now: p.now, PlanErrors: p.errs,
		Stale: map[string]bool{}, Unseen: map[string][]string{}, Changed: map[string][]string{}, JobAlive: map[string]bool{},
		JobState: map[string]string{}, InfraExits: map[string]int{}, ScopeTrees: map[string]string{},
		PlanFacts: p.planFacts()}
	if in.WaveFiles, err = p.waveChanges(tree); err != nil {
		return in, err
	}
	for id, r := range p.rs.Steps {
		if r.State != state.StepDone || r.Tree == "" || state.Archived(id) || !stampedStep(id) {
			continue
		}
		scope := p.stampScope(r.Scope)
		changed, err := p.changedSince(r, scope, tree)
		if err != nil {
			return in, err
		}
		if len(changed) > 0 {
			in.Changed[id] = changed
		}
		unseen, err := p.unseen(r, tree)
		if err != nil {
			return in, err
		}
		if len(unseen) > 0 {
			in.Unseen[id] = unseen
		}
		in.Stale[id] = len(changed) > 0 || (len(unseen) > 0 && !graph.AwaitsWave(p.rs, r))
		st, err := p.scopeTree(r.Tree, scope)
		if err != nil {
			return in, err
		}
		in.ScopeTrees[id] = st
	}
	headCommit, err := p.repo.Git(p.ctx, "rev-parse", "HEAD")
	if err != nil {
		return in, err
	}
	in.Head = headCommit
	names, err := p.repo.DiffNames(p.ctx, p.rs.BaseCommit, tree)
	if err != nil {
		return in, err
	}
	in.BranchClasses = pathclass.Classify(p.cfg.Classes, names)
	head, err := p.repo.HeadTree(p.ctx)
	if err != nil {
		return in, err
	}
	dirty, err := p.repo.DiffNames(p.ctx, head, tree)
	if err != nil {
		return in, err
	}
	for _, d := range dirty {
		if !slices.Contains(p.rs.StartDirty, d) && !p.isPlanFile(d) {
			in.DirtyPaths = append(in.DirtyPaths, d)
		}
	}
	all, err := jobs.List(p.store.JobsDir())
	if err != nil {
		return in, err
	}
	in.Jobs = all
	for _, j := range all {
		in.JobState[j.ID] = jobs.State(j, p.now)
		if jobs.Alive(j) {
			in.JobAlive[j.ID] = true
		}
	}
	for step, js := range jobsByStep(all) {
		after := p.collectedIdx(js, step)
		n := 0
		for i := after + 1; i < len(js); i++ {
			if jobInfraExit(js[i], p.now) {
				n++
			}
		}
		in.InfraExits[step] = n
	}
	if p.plan != nil {
		in.LeafChecks = map[model.TaskID]sizecheck.Verdict{}
		if p.rs.Mode == "quick" {
			if ls := p.plan.Leaves(); len(ls) == 1 {
				v := sizecheck.Quick(p.root, p.plan.Tasks[ls[0]], p.cfg)
				in.QuickCheck = &v
			}
		} else {
			for _, id := range p.plan.Leaves() {
				in.LeafChecks[id] = sizecheck.Leaf(p.root, p.plan.Tasks[id], p.cfg)
			}
		}
	}
	return in, nil
}

// changedSince lists the files of scope that make the result r stale at tree:
// those that differ from the tree r ended on. For a final review that a stop
// answer accepted, the tree at the answer counts instead
// (graph.AcceptedTree). A file that is again as the package of a review showed
// it is reviewed content, whatever was written while the review ran.
func (p *pass) changedSince(r *state.StepRecord, scope []string, tree string) ([]string, error) {
	accepted := graph.AcceptedTree(p.rs, r)
	ran := r.Tree
	if accepted != "" {
		ran = accepted
	}
	stale, err := stamp.Stale(p.ctx, p.repo, stamp.Stamp{Tree: ran, Scope: scope}, tree)
	if err != nil || !stale {
		return nil, err
	}
	changed, err := p.repo.DiffNames(p.ctx, ran, tree, scope...)
	if err != nil || len(changed) == 0 || accepted != "" || r.Shown == nil || r.Shown.Tree == ran {
		return changed, err
	}
	return p.repo.DiffNames(p.ctx, r.Shown.Tree, tree, lit(changed)...)
}

// jobStale reports an alive job with a path in its step's scope changed
// since the job's tree. A queued job has not started its command: it reads
// the tree when it starts, so a change made while it waits is never stale.
func (p *pass) jobStale(j jobs.Job, tree string) (bool, error) {
	if j.Tree == "" || jobs.State(j, p.now) == jobs.StateQueued {
		return false, nil
	}
	sc, _ := p.scopeOf(&state.StepRecord{ID: j.Step, Task: stepTask(j.Step)}, nil)
	return stamp.Stale(p.ctx, p.repo, stamp.Stamp{Tree: j.Tree, Scope: p.stampScope(sc)}, tree)
}

// staleEndWait bounds how long a stop waits for the job's supervisor to
// record the end. Until it does, the job still reads as alive in the pass.
const staleEndWait = 5 * time.Second

// staleEndPoll is how often awaitEnd re-reads the job while it waits for
// staleEndWait to pass.
const staleEndPoll = 20 * time.Millisecond

// stopFailedNote is the ledger note for a stop that failed for job id. The
// once-per-job check searches for the same text the note holds.
func stopFailedNote(id string) string {
	return "stop of job " + id + " failed"
}

// stopStaleJobs stops each alive, non-queued job whose scope changed since
// its tree (R5), through jobs.Stop, and notes each stop. It waits for the
// stopped job to end, so the pass that stops it already sees it gone (a
// stopped job is neither a result nor an infrastructure exit, so the rules
// re-issue its step). A failed stop is noted with its error, once per job,
// and the run goes on. It reports whether it stopped or tried to stop a job.
// Only a locked pass calls it.
func (p *pass) stopStaleJobs(all []jobs.Job) (bool, error) {
	tree, err := p.snapshot()
	if err != nil {
		return false, err
	}
	stop := jobs.Stop
	if p.o.stopJob != nil {
		stop = p.o.stopJob
	}
	acted := false
	for _, j := range all {
		// A job already stopped is still ending: its stop is noted once.
		if !jobs.Alive(j) || j.Stopped {
			continue
		}
		stale, err := p.jobStale(j, tree)
		if err != nil {
			return acted, err
		}
		if !stale {
			continue
		}
		acted = true
		reason := "stale: files in the job's scope changed since its tree " + short(j.Tree)
		if err := stop(p.store.JobsDir(), j.ID); err != nil {
			if !p.noted(stopFailedNote(j.ID)) {
				p.note(j.Step, stepTask(j.Step), "%s (%s): %v", stopFailedNote(j.ID), reason, err)
			}
			continue
		}
		ended, err := awaitEnd(p.store.JobsDir(), j.ID)
		if err != nil {
			return acted, err
		}
		// Stop returns nil for a job that ended before it was stopped: note
		// only a job that shows Stopped.
		if ended.Stopped {
			p.note(j.Step, stepTask(j.Step), "stopped job %s: %s", j.ID, reason)
		}
	}
	return acted, nil
}

// awaitEnd re-reads job id until its supervisor records the end or
// staleEndWait passes, and returns the last record read.
func awaitEnd(jobsDir, id string) (jobs.Job, error) {
	deadline := time.Now().Add(staleEndWait)
	for {
		j, err := jobs.Get(jobsDir, id)
		if err != nil || !jobs.Alive(j) || time.Now().After(deadline) {
			return j, err
		}
		time.Sleep(staleEndPoll)
	}
}

// noted reports that the ledger already holds a note containing substr.
func (p *pass) noted(substr string) bool {
	evs, err := p.store.ReadLedger()
	if err != nil {
		return false
	}
	for _, ev := range evs {
		if ev.Kind == state.KindNote && strings.Contains(ev.Text, substr) {
			return true
		}
	}
	return false
}

// stampedStep lists the records whose staleness Decide reads.
func stampedStep(id string) bool {
	switch {
	case graph.IsTaskStep(id):
		return strings.HasSuffix(id, "/code-check") || strings.HasSuffix(id, "/review")
	case strings.HasPrefix(id, graph.ParentPrefix):
		return strings.HasSuffix(id, "/check")
	}
	return graph.IsFinalReview(id) || strings.HasPrefix(id, graph.GatePrefix)
}

// isPlanFile reports the live plan file when only checkbox marks changed.
func (p *pass) isPlanFile(rel string) bool {
	if p.rs.Mode == "quick" {
		return false
	}
	abs := filepath.Join(p.root, rel)
	if abs != p.rs.PlanPath {
		return false
	}
	h, err := planHash(abs)
	return err == nil && h == p.rs.PlanHash
}

// recoverChart rebuilds the chart of a run that has none (S17.8): it runs
// right after the load, before job collection, so a result this pass
// collects or records is not in the recovered Seen and fires step-done.
// Without an adopted plan Recover has nothing to read; Decide's prelude
// answers then.
func (p *pass) recoverChart() error {
	if p.rs.Chart != nil || p.plan == nil {
		return nil
	}
	in, err := p.facts()
	if err != nil {
		return err
	}
	p.rs.Chart = graph.Recover(in)
	return nil
}

// chartPass runs one chart pass without activities (graph.ChartPass) on the
// same Input as next, runs its effects and saves, moving Chart.Pass on.
// done calls it after it recorded a result, so a replan's or a plan-review
// fix's adoption, archiving and ledger lines land within done (S17.8).
func (p *pass) chartPass() error {
	in, err := p.facts()
	if err != nil {
		return err
	}
	d := graph.ChartPass(in)
	if err := p.runEffects(d.Effects); err != nil {
		return err
	}
	p.finalSave = true
	return p.save()
}

// adoptPlan records a new plan version: it copies the file, updates the hash,
// hands the uncommitted work of tasks the plan no longer has as leaves to
// PendingBases and, in commit mode, commits the change folder. With mark
// false it only updates the in-memory state.
func (p *pass) adoptPlan(hash string) error {
	p.rs.PlanHash = hash
	p.rs.PlanVersion++
	if !p.mark {
		return nil
	}
	b, err := os.ReadFile(p.rs.PlanPath)
	if err != nil {
		return err
	}
	dst := p.store.PlanCopyPath(p.rs.PlanVersion)
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		return err
	}
	pl, err := plan.ParseFile(p.rs.PlanPath)
	if err != nil {
		return nil
	}
	if err := p.releaseOrphans(pl); err != nil {
		return err
	}
	return p.commitPlanFolderOrAsk(pl)
}

func errJoin(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return errors.Join(errs...)
}

// Next runs one pass and returns the ready steps. Ready agent, human, control
// and finish steps are marked running; ready auto actions have been run.
func Next(ctx context.Context, repoRoot string, o Options) (graph.Decision, error) {
	return runPass(ctx, repoRoot, o, true)
}

// Check computes the same decision as Next without taking the lock or
// writing anything. Ready auto actions are reported, not run.
func Check(ctx context.Context, repoRoot string, o Options) (graph.Decision, error) {
	return runPass(ctx, repoRoot, o, false)
}

func runPass(ctx context.Context, root string, o Options, mark bool) (graph.Decision, error) {
	p, err := openPass(ctx, root, o, mark)
	if err != nil {
		return graph.Decision{}, err
	}
	defer p.close()
	if p.rs.Finished != nil {
		return graph.Decision{Done: true, Phase: graph.RunFinished}, nil
	}
	// Dispatch facts land before the first facts() call; a locked pass
	// persists them at the save after collect.
	p.readDispatch()
	if err := p.recoverChart(); err != nil {
		return graph.Decision{}, err
	}
	if p.mark {
		p.sweep()
	}
	all, err := jobs.List(p.store.JobsDir())
	if err != nil {
		return graph.Decision{}, err
	}
	if err := p.collect(all); err != nil {
		return graph.Decision{}, err
	}
	p.refreshTiers()
	if err := p.save(); err != nil {
		return graph.Decision{}, err
	}
	if p.mark {
		p.stopGuardNotes()
		stopped, err := p.stopStaleJobs(all)
		if err != nil {
			return graph.Decision{}, err
		}
		if stopped {
			if all, err = jobs.List(p.store.JobsDir()); err != nil {
				return graph.Decision{}, err
			}
		}
	}
	var d graph.Decision
	for i := 0; ; i++ {
		in, err := p.facts()
		if err != nil {
			return graph.Decision{}, err
		}
		d = graph.Decide(in)
		if !p.mark {
			break
		}
		// Effects run before any save (S17.8). After an adoption the plan is
		// reloaded and Decide runs again, so no step is marked running on
		// the old plan (D34); only the last decision is printed.
		if p.o.testEffects != nil {
			d.Effects = append(d.Effects, p.o.testEffects(i)...)
		}
		p.adopted = false
		if err := p.runEffects(d.Effects); err != nil {
			// A rename that would replace a file needs a person: the run
			// asks human/stuck instead of failing every next (S17.8).
			if !errors.Is(err, errRenameCollision) {
				return graph.Decision{}, err
			}
			if d, err = p.stuckOnEffect(d, err); err != nil {
				return graph.Decision{}, err
			}
			break
		}
		if p.o.crashAfterEffects && len(d.Effects) > 0 {
			return graph.Decision{}, errCrashAfterEffects
		}
		if p.adopted {
			if i >= maxAutoLoops {
				return graph.Decision{}, fmt.Errorf("engine: auto actions did not settle after %d loops", maxAutoLoops)
			}
			continue
		}
		var autos []graph.Action
		for _, a := range d.Ready {
			if a.Step.Kind == model.StepKindAuto {
				autos = append(autos, a)
			}
		}
		if len(autos) == 0 {
			break
		}
		if i >= maxAutoLoops {
			return graph.Decision{}, fmt.Errorf("engine: auto actions did not settle after %d loops", maxAutoLoops)
		}
		for _, a := range autos {
			if err := p.runAuto(a); err != nil {
				// A failing auto action never stalls the run: Decide turns
				// it into human/auto-<step> with the error.
				if p.rs.AutoFailures == nil {
					p.rs.AutoFailures = map[string]string{}
				}
				p.rs.AutoFailures[a.Step.ID] = err.Error()
				p.note(a.Step.ID, a.Step.Task, "auto action failed: %v", err)
				if err := p.save(); err != nil {
					return graph.Decision{}, err
				}
			} else if _, failed := p.rs.AutoFailures[a.Step.ID]; failed {
				delete(p.rs.AutoFailures, a.Step.ID)
			}
		}
	}
	// Writer admission runs in check too, so check sees what next marks.
	graph.HoldWriters(&d, p.rs, p.cfg.WritersCap(), p.now)
	if p.mark {
		p.finalSave = true
		if err := p.markRunning(&d); err != nil {
			return graph.Decision{}, err
		}
		p.writeStatus(&d, p.liveSteps(all))
	}
	if !mark && o.dispatchBlock {
		d.Undispatched = p.dispatchBlocks(&d)
	}
	return d, nil
}

// liveSteps lists the command steps that have an alive job.
func (p *pass) liveSteps(all []jobs.Job) []string {
	var out []string
	for _, j := range all {
		if j.Step != "" && isCommandStep(j.Step) && jobs.Alive(j) && !slices.Contains(out, j.Step) {
			out = append(out, j.Step)
		}
	}
	return out
}

// checkFolderName rejects a plan inside an artifacts change folder whose
// spindle-run type or slug differs from the folder name.
func checkFolderName(base, planPath string, pl *plan.Plan) error {
	rel, err := filepath.Rel(base, filepath.Dir(planPath))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)) {
		return nil
	}
	stem := fmt.Sprintf("%s-%s", pl.Type, pl.Slug)
	re := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-` + regexp.QuoteMeta(stem) + `(-\d+)?$`)
	if !re.MatchString(rel) {
		return fmt.Errorf("plan is in change folder %s but its spindle-run block says %s", rel, stem)
	}
	return nil
}

// artifactBase returns the directory that holds change folders.
func artifactBase(root string, cfg *config.Config) (string, error) {
	if cfg.Artifacts.Mode == "local" {
		hist, err := workspacePath(root)
		return hist, err
	}
	return filepath.Join(root, cfg.Artifacts.Dir), nil
}

// runDirGone reports that dir does not exist.
func runDirGone(dir string) bool {
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}

// Start begins a run for the plan at planPath.
func Start(ctx context.Context, repoRoot, planPath string, quick bool, label string, replace bool, o Options) (*state.Store, error) {
	repo, err := gitx.Open(repoRoot)
	if err != nil {
		return nil, err
	}
	root := repo.Root
	abs, err := filepath.Abs(planPath)
	if err != nil {
		return nil, err
	}
	cfg, _, err := config.Load(root)
	if err != nil {
		return nil, err
	}
	if o.Warn != nil {
		for _, w := range cfg.Warnings {
			fmt.Fprintf(o.Warn, "spindle: warning: %s\n", w)
		}
	}
	pl, err := plan.ParseFile(abs)
	if err != nil {
		return nil, err
	}
	if errs := planProblems(pl, cfg.PlanLimits()); len(errs) > 0 {
		return nil, errJoin(errs)
	}
	if errs := plan.CheckSpec(root, pl, quick); len(errs) > 0 {
		return nil, errJoin(errs)
	}
	if quick && len(pl.Tasks) != 1 {
		return nil, fmt.Errorf("quick mode needs a one-task plan; %s has %d tasks", planPath, len(pl.Tasks))
	}
	if !quick {
		if base, err := artifactBase(root, cfg); err == nil {
			if err := checkFolderName(base, abs, pl); err != nil {
				return nil, err
			}
		}
	}
	now := o.now()

	// Two starts at once would both read the old run and both replace it.
	wsDir, err := workspace.Ensure(root)
	if err != nil {
		return nil, err
	}
	unlockStart, err := flock.Lock(filepath.Join(wsDir, "start.lock"), lockTimeout)
	if err != nil {
		return nil, err
	}
	defer unlockStart()

	// An unfinished active run is replaced or refused; it is abandoned only
	// once every step that can fail has passed. An active run whose state
	// cannot be read is refused, never replaced, with or without --new. A
	// current-run pointer to a run directory that no longer exists counts as
	// no run.
	abandonOld := false
	old, err := state.Active(root)
	switch {
	case errors.Is(err, state.ErrNoRun):
	case err != nil:
		ptr := filepath.Join(root, workspace.Dir, workspace.CurrentFile)
		return nil, fmt.Errorf("%w; repair %s, or remove it if no run is active, then start again", err, ptr)
	default:
		ors, err := old.Load()
		switch {
		case err != nil && errors.Is(err, fs.ErrNotExist) && runDirGone(old.Dir):
			// The run directory is gone: no run.
		case err != nil:
			return nil, fmt.Errorf("active run %s: %w; repair %s, or move that run directory aside, then start again",
				filepath.Base(old.Dir), err, old.File())
		case ors.Finished == nil:
			if !replace {
				return nil, fmt.Errorf("run %s is active and unfinished (use --new to abandon it)", ors.ID)
			}
			abandonOld = true
		}
	}

	branch, err := repo.CurrentBranch(ctx)
	if err != nil {
		return nil, err
	}
	if branch == "" || slices.Contains(protectedBranches(ctx, repo, cfg), branch) {
		base := cfg.Branch.Render(string(pl.Type), pl.Slug)
		name := base
		for n := 2; ; n++ {
			if _, err := repo.Git(ctx, "check-ref-format", "--branch", name); err != nil {
				return nil, fmt.Errorf("branch.name renders an invalid branch name %q", name)
			}
			if _, err := repo.Git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+name); err != nil {
				break
			}
			name = fmt.Sprintf("%s-%d", base, n)
		}
		if _, err := repo.Git(ctx, "switch", "-c", name); err != nil {
			return nil, err
		}
		branch = name
	}

	boot := &pass{ctx: ctx, root: root, o: o, mark: true, repo: repo, cfg: cfg, now: now}
	if !quick && cfg.Artifacts.Mode == "commit" {
		if folder, ok := changeFolder(root, cfg.Artifacts.Dir, abs); ok {
			var paths []string
			for _, f := range []string{"spec.md", "plan.md"} {
				if _, err := os.Stat(filepath.Join(root, folder, f)); err == nil {
					paths = append(paths, folder+"/"+f)
				}
			}
			sub := cfg.Commit.Render(string(pl.Type), pl.Slug, "spec and plan for "+pl.Slug)
			if _, _, err := commitPaths(boot, paths, boot.message(sub, "")); err != nil {
				return nil, err
			}
		}
	}

	tree, err := repo.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	head, err := repo.HeadTree(ctx)
	if err != nil {
		return nil, err
	}
	dirty, err := repo.DiffNames(ctx, head, tree)
	if err != nil {
		return nil, err
	}
	baseCommit, err := repo.Git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	hash, err := planHash(abs)
	if err != nil {
		return nil, err
	}
	id := now.UTC().Format("20060102-150405") + "-" + pl.Slug
	for n := 2; ; n++ {
		if _, err := os.Stat(state.Open(root, id).Dir); err != nil {
			break
		}
		id = fmt.Sprintf("%s-%s-%d", now.UTC().Format("20060102-150405"), pl.Slug, n)
	}
	store := state.Open(root, id)
	mode := "plan"
	planRef := abs
	if quick {
		mode = "quick"
		planRef = store.PlanCopyPath(1)
	}
	rs := &state.RunState{ID: id, PlanPath: planRef, Mode: mode, Label: label, BaseCommit: baseCommit,
		Branch: branch, Created: now.UTC(), StartDirty: dirty, PlanHash: hash, PlanVersion: 1}
	if abandonOld {
		if err := abandon(ctx, root, o); err != nil {
			return nil, err
		}
	}
	// The run becomes current only after its plan copy and directories
	// exist, so a concurrent pass never sees it half made.
	store, err = state.CreateRun(root, rs)
	if err != nil {
		return nil, err
	}
	unlock, err := flock.Lock(filepath.Join(store.Dir, engineLock), lockTimeout)
	if err != nil {
		return nil, err
	}
	defer unlock()
	b, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(store.PlanCopyPath(1), b, 0o644); err != nil {
		return nil, err
	}
	// In quick mode plan-1.md is the live plan, edited in place: plan-0.md
	// keeps version 1 as it started, for the first edit's comparison.
	if quick {
		if err := os.WriteFile(store.PlanCopyPath(0), b, 0o644); err != nil {
			return nil, err
		}
	}
	for _, d := range []string{"questions", "answers"} {
		if err := os.MkdirAll(filepath.Join(store.Dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	if err := store.MakeCurrent(); err != nil {
		return nil, err
	}
	if scratch, err := workspaceScratch(root); err == nil {
		spare := sparesOf(cfg)
		if _, err := sweepOptions(cfg).SweepTagged(filepath.Join(scratch, "jobs"), jobs.RunToken(root, ""), nil, false, spare); err != nil {
			fmt.Fprintf(os.Stderr, "spindle: sweep scratch jobs: %v\n", err)
		}
	}
	p := &pass{ctx: ctx, root: root, o: o, mark: true, repo: repo, store: store, cfg: cfg, now: now}
	if p.rs, err = store.Load(); err != nil {
		return nil, err
	}
	p.writeStatus(nil, nil)
	return store, nil
}

// abandon marks the active run abandoned: summary, jobs stopped, sweep.
func abandon(ctx context.Context, root string, o Options) error {
	p, err := openPass(ctx, root, o, true)
	if err != nil {
		return err
	}
	defer p.close()
	all, err := jobs.List(p.store.JobsDir())
	if err != nil {
		return err
	}
	if err := p.finishRun(string(model.StatusAbandoned), all); err != nil {
		return err
	}
	if err := p.save(); err != nil {
		return err
	}
	p.unbindRun()
	return nil
}
