package engine

// The engine backend: the fuzz fake harness drives the real engine (Start,
// Next, Check, CheckAsk, Done, Ask) over a real git repo in a temp dir.
// Job records are written by hand and no process is ever started.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// The shape of an engine-level episode. TestWorldTracksEngine runs the
// World on the same shape, so both levels must use these.
const (
	engineLeaves = 3
	enginePasses = 150
)

// benignTwoLeaf is the benign two-leaf scenario: 2.1 shares a.txt with 1.1.
var benignTwoLeaf = fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
	{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"a.txt", "b.txt"}}}}

// engineBackend is the fuzz.Backend over the real engine.
type engineBackend struct {
	e  *env
	sc fuzz.Scenario
	// start is the clock right after Start.
	start time.Time

	store    *state.Store
	repo     *gitx.Repo
	planPath string
	// qdir holds the question and answer files.
	qdir string
	// last maps each path an agent or control step wrote to its last content.
	last map[string]string
	// writes counts file writes, questions counts Ask calls, answers counts
	// answer files, jobs counts job records.
	writes, questions, answers, jobs int
	// queue holds the violations Next found; the next Snapshot returns them.
	queue []oracle.Violation
	// refused holds the undeclared files a replan could not declare; the
	// next Snapshot returns them.
	refused []string
	// matches caches what matchesReview found per commit sha.
	matches map[string]reviewMatch
	// waves caches, per wave commit sha, the files no final review has seen.
	waves map[string][]string
	// mtime is the last modification time the backend gave a file.
	mtime time.Time
	// asked holds the human steps Ask was tried for and not yet answered.
	asked map[string]bool
	// accepted is the last answer stop to human/fix-waves.
	accepted acceptance
	// plans caches the adopted plan versions.
	plans map[int]*plan.Plan
}

// acceptance is an answer that accepts the branch as it is: the tree at the
// answer, and the attempt of the final review it came after. The backend takes
// both itself, so the check does not depend on what the engine recorded.
type acceptance struct {
	tree    string
	attempt int
}

// fuzzGitDate pins the author and committer dates of every commit, so commit
// hashes do not depend on the wall clock.
const fuzzGitDate = "2026-12-13T00:00:00Z"

var _ fuzz.Backend = (*engineBackend)(nil)

// fuzzAskBudget sets checkAskBudget for one test.
func fuzzAskBudget(t *testing.T) {
	old := checkAskBudget
	checkAskBudget = 30 * time.Second
	t.Cleanup(func() { checkAskBudget = old })
}

// fuzzPinGitDates pins the git commit dates for one test.
func fuzzPinGitDates(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", fuzzGitDate)
	t.Setenv("GIT_COMMITTER_DATE", fuzzGitDate)
}

// newEngineBackend starts a plan-mode run of sc in a fresh repo.
func newEngineBackend(t *testing.T, sc fuzz.Scenario) *engineBackend {
	t.Helper()
	return newEngineBackendWith(t, fuzz.ConfigText, sc)
}

// newEngineBackendWith is newEngineBackend with another spindle.toml.
func newEngineBackendWith(t *testing.T, cfg string, sc fuzz.Scenario) *engineBackend {
	t.Helper()
	fuzzAskBudget(t)
	fuzzPinGitDates(t)
	e := newEnv(t)
	e.write("spindle.toml", cfg)
	planPath := e.write("plan.md", sc.PlanText())
	e.git("add", "spindle.toml", "plan.md")
	e.git("commit", "-q", "-m", "fuzz plan")
	if _, err := e.start(planPath, false, false); err != nil {
		t.Fatal(err)
	}
	return wrapEnv(e, sc)
}

// attachEngineBackend drives the run already going in e.
func attachEngineBackend(e *env) *engineBackend {
	e.t.Helper()
	fuzzAskBudget(e.t)
	fuzzPinGitDates(e.t)
	_, rs := e.rs()
	pl, err := plan.ParseFile(rs.PlanPath)
	if err != nil {
		e.t.Fatal(err)
	}
	return wrapEnv(e, fuzz.FromPlan(pl))
}

func wrapEnv(e *env, sc fuzz.Scenario) *engineBackend {
	e.t.Helper()
	st, rs := e.rs()
	repo, err := gitx.Open(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	return &engineBackend{e: e, sc: sc, start: e.clock, store: st, repo: repo, planPath: rs.PlanPath,
		qdir: e.t.TempDir(), last: map[string]string{}, matches: map[string]reviewMatch{}, waves: map[string][]string{}, asked: map[string]bool{}, plans: map[int]*plan.Plan{}}
}

// runEngineScript runs one engine-level episode: the scenario and then the
// driver draw from one Source over script. With checkStale, every
// Snapshot's Stale is cross-checked against the engine's own gate
// staleness.
func runEngineScript(t *testing.T, script []byte, checkStale bool) fuzz.Result {
	t.Helper()
	src := fuzz.NewSource(script)
	eb := newEngineBackend(t, fuzz.GenScenario(src, engineLeaves))
	var b fuzz.Backend = eb
	if checkStale {
		b = staleChecked{eb, t}
	}
	return fuzz.Run(b, fuzz.NewDriver(src, fuzz.EngineAlphabet), enginePasses)
}

// replaySeed replays a corpus seed: engine:<f> from testdata/engine-seeds
// (a script a SPINDLE_FUZZ_OUT run wrote), graph:<f> from the fuzz
// package's testdata/fuzz/FuzzGraph.
func replaySeed(t *testing.T, seed string) fuzz.Result {
	t.Helper()
	kind, name, _ := strings.Cut(seed, ":")
	switch kind {
	case oracle.LevelEngine:
		script, err := fuzz.ReadCorpus(filepath.Join(testdataDir, "engine-seeds", name))
		if err != nil {
			t.Fatal(err)
		}
		return runEngineScript(t, script, false)
	case oracle.LevelGraph:
		script, err := fuzz.ReadCorpus(filepath.Join(testdataDir, "..", "..", "fuzz", "testdata", "fuzz", "FuzzGraph", name))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := fuzz.ConfigFor(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		r, err := fuzz.RunGraphScript(cfg, script)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Fatalf("seed %q: want engine:<file> or graph:<file>", seed)
	return fuzz.Result{}
}

func (b *engineBackend) root() string { return b.e.root }

// Level is oracle.LevelEngine.
func (b *engineBackend) Level() string { return oracle.LevelEngine }

func (b *engineBackend) statePath() string { return filepath.Join(b.store.Dir, "state.json") }

func (b *engineBackend) queueV(inv, detail string) {
	b.queue = append(b.queue, oracle.Violation{Invariant: inv, Step: oracle.RunStep, Detail: detail})
}

// Next runs Check, Next and CheckAsk on one clock and queues the check-*
// violations they show.
func (b *engineBackend) Next() (graph.Decision, error) {
	ctx := context.Background()
	o := b.e.opts()
	before, err := os.ReadFile(b.statePath())
	if err != nil {
		return graph.Decision{}, err
	}
	cd, err := Check(ctx, b.root(), o)
	if err != nil {
		return graph.Decision{}, fmt.Errorf("check: %w", err)
	}
	after, err := os.ReadFile(b.statePath())
	if err != nil {
		return graph.Decision{}, err
	}
	if !bytes.Equal(before, after) {
		b.queueV(oracle.CheckWrites, "the state file changed across Check")
	}
	d, err := Next(ctx, b.root(), o)
	if err != nil {
		return graph.Decision{}, err
	}
	if len(cd.Ready) == 0 && len(d.Ready) > 0 {
		b.queueV(oracle.CheckBlocks, "Check had no ready step; Next has "+strings.Join(oracle.ReadyIDs(d), ", "))
	}
	ids, err := CheckAsk(ctx, b.root(), o)
	if err != nil {
		b.queueV(oracle.CheckAsk, err.Error())
		return d, nil
	}
	if len(ids) == 0 {
		rs, err := b.store.Load()
		if err != nil {
			return graph.Decision{}, err
		}
		// The finish step gets its own violation, so the known-failing
		// entry for it (detail "no ids while finish") masks nothing else.
		var why, finish []string
		add := func(kind model.StepKind, reason string) {
			if kind == model.StepKindFinish {
				finish = append(finish, reason)
			} else {
				why = append(why, reason)
			}
		}
		for _, id := range sortedKeys(rs.Steps) {
			if r := rs.Steps[id]; !state.Archived(id) && r.State == state.StepRunning && r.Kind != model.StepKindHuman {
				add(r.Kind, id+" runs")
			}
		}
		for _, a := range d.Ready {
			if a.Step.Kind != model.StepKindHuman {
				add(a.Step.Kind, a.Step.ID+" is ready")
			}
		}
		if len(why) > 0 {
			b.queueV(oracle.CheckAsk, "no ids while "+strings.Join(why, ", "))
		}
		if len(finish) > 0 {
			b.queueV(oracle.CheckAsk, "no ids while "+strings.Join(finish, ", "))
		}
	}
	return d, nil
}

// write writes each file as "<step> <n>" and records it in last.
func (b *engineBackend) write(step string, files []string) error {
	for _, f := range files {
		b.writes++
		content := fmt.Sprintf("%s %d\n", step, b.writes)
		p := filepath.Join(b.root(), f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := b.writeFile(p, content); err != nil {
			return err
		}
		b.last[f] = content
	}
	return nil
}

// writeFile writes content to path and sets its modification time from the
// episode clock, strictly later than any earlier one the backend set. A
// wall-clock mtime would let git's racy-entry check (same-second writes of
// the same size) depend on timing.
func (b *engineBackend) writeFile(path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	t := b.e.clock
	if !t.After(b.mtime) {
		t = b.mtime.Add(time.Second)
	}
	b.mtime = t
	return os.Chtimes(path, t, t)
}

// Finish reports outcome o of step s to the engine.
func (b *engineBackend) Finish(s model.Step, o fuzz.Outcome) error {
	ctx := context.Background()
	opts := b.e.opts()
	var err error
	switch s.Kind {
	case model.StepKindAgent:
		err = b.finishAgent(ctx, s, o, opts)
	case model.StepKindCommand:
		return b.finishCommand(s, o, opts)
	case model.StepKindHuman:
		b.answers++
		path := filepath.Join(b.qdir, fmt.Sprintf("a%d.md", b.answers))
		// The question has options, so the answer needs a choice. On a step
		// with actions the chosen option carries the action (S17.5), as
		// World.Finish records it (world.go): an accepting answer chooses the
		// stop option when the step offers it, and any other answer the first
		// option. Choosing the first option for every answer would leave the
		// stop path unexercised, since the World predicts stop on accept.
		choice := 1
		if i := slices.Index(s.Actions, graph.ActionStop); o.Accept && i >= 0 {
			choice = i + 1
		}
		body := fmt.Sprintf("+++\nchoice = %d\nnote = \"fuzz\"\naccept = %t\n+++\n", choice, o.Accept)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
		answered, terr := gitTree(b.root())
		if terr != nil {
			return terr
		}
		err = Done(ctx, b.root(), s.ID, model.StatusAnswered, DoneOpts{ReportFile: path}, opts)
		if err == nil {
			delete(b.asked, s.ID)
			if o.Accept && slices.Contains(s.Actions, graph.ActionStop) {
				rs, err := b.store.Load()
				if err != nil {
					return err
				}
				b.accepted = acceptance{tree: answered}
				if rv := rs.Steps[graph.WaveReview(rs.Mode)]; rv != nil {
					b.accepted.attempt = rv.Attempt
				}
			}
		}
	case model.StepKindControl:
		if err := b.write(s.ID, o.Writes); err != nil {
			return err
		}
		err = Done(ctx, b.root(), s.ID, o.Status, DoneOpts{}, opts)
	case model.StepKindFinish:
		err = Done(ctx, b.root(), s.ID, o.Status, DoneOpts{}, opts)
	case model.StepKindAuto:
		return fmt.Errorf("%w: %s (%s)", fuzz.ErrUnsupported, s.ID, s.Kind)
	default:
		return fmt.Errorf("%w: %s (%s)", fuzz.ErrUnsupported, s.ID, s.Kind)
	}
	if errors.Is(err, ErrResultDropped) {
		return fmt.Errorf("%w: %v", fuzz.ErrDropped, err)
	}
	return err
}

// finishAgent writes the agent's files and its report (or, for a replan,
// the plan) and records the step.
func (b *engineBackend) finishAgent(ctx context.Context, s model.Step, o fuzz.Outcome, opts Options) error {
	if err := b.write(s.ID, o.Writes); err != nil {
		return err
	}
	rs, err := b.store.Load()
	if err != nil {
		return err
	}
	if s.Role == model.RoleController {
		if task, ok := graph.TaskReplanID(s.ID); ok {
			reason := ""
			if it := rs.Items[task]; it != nil {
				reason = it.Replan
			}
			files := replanFiles(reason)
			if sc, ok := b.sc.Declare(task, files); ok {
				if err := b.writeFile(b.planPath, sc.PlanText()); err != nil {
					return err
				}
				b.sc = sc
			} else {
				b.refused = append(b.refused, files...)
			}
		}
		return Done(ctx, b.root(), s.ID, o.Status, DoneOpts{}, opts)
	}
	attempt := 1
	if rec := rs.Steps[s.ID]; rec != nil {
		attempt = rec.Attempt
	}
	var body strings.Builder
	fmt.Fprintf(&body, "+++\nstatus = %q\n", o.Status)
	if graph.IsWriter(s.Role) {
		body.WriteString("tests = \"true\"\n")
	}
	if o.Severity != "" {
		cite := fuzz.FallbackCite
		if pl, err := plan.ParseFile(b.planPath); err == nil {
			if t := pl.Tasks[s.Task]; t != nil && len(t.Files) > 0 {
				cite = t.Files[0]
			}
		}
		fmt.Fprintf(&body, "\n[[finding]]\nid = \"f1\"\nseverity = %q\npath = %q\nsummary = \"fuzz finding\"\n", o.Severity, cite)
	}
	body.WriteString("+++\n\nfuzz\n")
	path := b.store.ReportPath(s.ID, attempt)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		return err
	}
	return Done(ctx, b.root(), s.ID, "", DoneOpts{}, opts)
}

// LateReport writes a pass at the report path the agent of s was given, and
// runs done for the live step with that report, with no file, and with every
// other report of the step that lies in the run's reports directory.
func (b *engineBackend) LateReport(s model.Step) ([]string, error) {
	if s.Report == "" {
		return nil, fmt.Errorf("%s has no report path", s.ID)
	}
	if err := os.WriteFile(s.Report, []byte("+++\nstatus = \"pass\"\n+++\n\nlate\n"), 0o644); err != nil {
		return nil, err
	}
	rs, err := b.store.Load()
	if err != nil {
		return nil, err
	}
	rec := rs.Steps[s.ID]
	if rec == nil {
		return nil, fmt.Errorf("%s has no live record", s.ID)
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(s.Report), state.FileName(s.ID, 1)+"*.md"))
	if err != nil {
		return nil, err
	}
	own := b.store.ReportPath(rec.ID, rec.Attempt)
	var accepted []string
	for _, f := range append([]string{""}, files...) {
		if f == own && f != s.Report {
			continue
		}
		if err := Done(context.Background(), b.root(), s.ID, "", DoneOpts{ReportFile: f}, b.e.opts()); err != nil {
			continue
		}
		how := "with no --file"
		if f != "" {
			how = "with --file " + filepath.Base(f)
		}
		accepted = append(accepted, "the report of an interrupted agent, "+how+",")
		break
	}
	return accepted, nil
}

// replanFiles is the file list after "undeclared files: " in a replan
// reason, cut at the next "; ".
func replanFiles(reason string) []string {
	_, rest, ok := strings.Cut(reason, "undeclared files: ")
	if !ok {
		return nil
	}
	rest, _, _ = strings.Cut(rest, "; ")
	if rest == "" {
		return nil
	}
	return strings.Split(rest, ", ")
}

// finishCommand writes the job record a command step ran, and its log.
// ExitLost leaves the job with no end and no exit code; its PIDs stay 0, so
// it reads as lost.
func (b *engineBackend) finishCommand(s model.Step, o fuzz.Outcome, opts Options) error {
	rs, err := b.store.Load()
	if err != nil {
		return err
	}
	tree, err := gitTree(b.root())
	if err != nil {
		return err
	}
	b.jobs++
	id := fmt.Sprintf("jf%04d", b.jobs)
	dir := b.store.JobsDir()
	now := opts.now()
	j := jobs.Job{ID: id, Run: jobs.RunToken(b.root(), rs.ID), Step: s.ID, Argv: []string{"true"}, Dir: b.root(),
		Tree: tree, Started: now, Log: filepath.Join(dir, id+".log")}
	if o.Exit != fuzz.ExitLost {
		end, code := now, o.Exit
		j.Ended, j.ExitCode = &end, &code
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(j.Log, []byte(fmt.Sprintf("fuzz exit %d\n", o.Exit)), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o644)
}

// Ask raises a question for human step s.
func (b *engineBackend) Ask(s model.Step) error {
	b.questions++
	b.asked[s.ID] = true
	id := fmt.Sprintf("q%d", b.questions)
	file := filepath.Join(b.qdir, id+".toml")
	// A step with actions gets options that carry them in order, so the
	// answer's choice = 1 takes the first.
	body := validQuestion(id)
	if len(s.Actions) > 0 {
		body = actionQuestion(id, s.Actions...)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		return err
	}
	_, err := Ask(context.Background(), b.root(), file, AskOpts{Step: s.ID}, b.e.opts())
	return err
}

// Advance moves the clock by d.
func (b *engineBackend) Advance(d time.Duration) { b.e.clock = b.e.clock.Add(d) }

// Mutate applies m. Drop and narrow rewrite the plan file (uncommitted: plan
// drift); git-fault points the first pending base at a missing object.
func (b *engineBackend) Mutate(m fuzz.Mutation) (bool, error) {
	switch m.Kind {
	case fuzz.MutAmnesia:
		return true, nil
	case fuzz.MutAdvance:
		b.Advance(m.By)
		return true, nil
	case fuzz.MutDrop, fuzz.MutNarrow:
		change := b.sc.Drop
		if m.Kind == fuzz.MutNarrow {
			change = b.sc.Narrow
		}
		sc, ok := change(m.Task)
		if !ok {
			return false, nil
		}
		if err := b.writeFile(b.planPath, sc.PlanText()); err != nil {
			return false, err
		}
		b.sc = sc
		return true, nil
	case fuzz.MutGitFault:
		rs, err := b.store.Load()
		if err != nil {
			return false, err
		}
		keys := make([]string, 0, len(rs.PendingBases))
		for k := range rs.PendingBases {
			keys = append(keys, k)
		}
		if len(keys) == 0 {
			return false, nil
		}
		slices.Sort(keys)
		err = b.store.Update(func(cur *state.RunState) error {
			if cur.PendingBases == nil {
				cur.PendingBases = map[string]string{}
			}
			cur.PendingBases[keys[0]] = strings.Repeat("deadbeef", 5)
			return nil
		})
		return err == nil, err
	}
	return false, nil
}

// Snapshot loads the run, plan and config and adds the backend's own checks.
func (b *engineBackend) Snapshot(done bool) (fuzz.Snapshot, error) {
	ctx := context.Background()
	raw, err := os.ReadFile(b.statePath())
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	rs, err := b.store.Load()
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	pl, err := plan.ParseFile(rs.PlanPath)
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	cfg, _, err := config.Load(b.root())
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	hash, err := planHash(rs.PlanPath)
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	snap := fuzz.Snapshot{Run: rs, Plan: pl, EditHeld: hash != rs.PlanHash, Cfg: cfg, Refused: b.refused, Extra: b.queue}
	b.queue, b.refused = nil, nil
	if snap.Adopted, err = b.adopted(rs); err != nil {
		return fuzz.Snapshot{}, err
	}

	enc, err := json.MarshalIndent(rs, "", "  ")
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	if !bytes.Equal(raw, append(enc, '\n')) {
		snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.RoundTrip, Step: oracle.RunStep,
			Detail: "state.json differs from the indented encoding of its load"})
	}
	for _, id := range sortedKeys(rs.Steps) {
		r := rs.Steps[id]
		if own := b.store.ReportPath(r.ID, r.Attempt); !state.Archived(id) && r.State == state.StepDone &&
			r.Kind == model.StepKindAgent && r.Report != "" && r.Report != own {
			snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.OwnReport, Step: id,
				Detail: "its result came from " + filepath.Base(r.Report)})
		}
		// A human step is asked after the Snapshot of the pass that emits
		// it, so an empty Question counts only once Ask was tried.
		if state.Archived(id) || r.State != state.StepRunning || !strings.HasPrefix(id, "human/") {
			continue
		}
		if r.Question == "" {
			if b.asked[id] {
				snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.HumanQuestion, Step: id,
					Detail: "asked, but the record has no question"})
			}
			continue
		}
		if _, err := os.Stat(r.Question); err != nil {
			snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.HumanQuestion, Step: id,
				Detail: "question file " + r.Question + " is missing"})
		}
	}

	if snap.Stale, err = b.stale(ctx, rs); err != nil {
		return fuzz.Snapshot{}, err
	}
	if snap.Commits, err = b.commits(ctx, rs, pl); err != nil {
		return fuzz.Snapshot{}, err
	}
	unseen, err := b.waveCommits(ctx, rs)
	if err != nil {
		return fuzz.Snapshot{}, err
	}
	snap.Extra = append(snap.Extra, unseen...)
	if done {
		if snap.Lost, err = b.lost(ctx); err != nil {
			return fuzz.Snapshot{}, err
		}
		for _, id := range pl.Leaves() {
			if !slices.ContainsFunc(snap.Commits, func(c oracle.Commit) bool { return c.Task == id }) {
				snap.Extra = append(snap.Extra, oracle.Violation{Invariant: oracle.TerminalPhase, Step: "task-" + string(id),
					Detail: engineOnlyTerminal})
			}
		}
	}
	return snap, nil
}

// adopted lists the plan versions the engine has adopted, oldest first, from
// its plan copies. A quick run edits plan-1.md in place, so its first version
// is plan-0.md.
func (b *engineBackend) adopted(rs *state.RunState) ([]*plan.Plan, error) {
	var out []*plan.Plan
	for v := 1; v <= rs.PlanVersion; v++ {
		if b.plans[v] == nil {
			n := v
			if v == 1 && rs.Mode == "quick" {
				n = 0
			}
			pl, err := plan.ParseFile(b.store.PlanCopyPath(n))
			if errors.Is(err, fs.ErrNotExist) {
				continue // a hand-made run
			}
			if err != nil {
				return nil, err
			}
			b.plans[v] = pl
		}
		out = append(out, b.plans[v])
	}
	return out, nil
}

// stale maps every live gate record to whether a Pool file differs between
// its tree and the current tree. The fuzz harness writes only Pool files and
// the plan file (which the engine's stamp scope leaves out), so this agrees
// with the engine's own gate staleness (TestEngineBackendStaleAgreesWithEngine).
func (b *engineBackend) stale(ctx context.Context, rs *state.RunState) (map[string]bool, error) {
	out := map[string]bool{}
	tree := ""
	for _, id := range sortedKeys(rs.Steps) {
		r := rs.Steps[id]
		if state.Archived(id) || !strings.HasPrefix(id, "gate/") || r.Tree == "" {
			continue
		}
		if tree == "" {
			t, err := gitTree(b.root())
			if err != nil {
				return nil, err
			}
			tree = t
		}
		same, err := b.repo.DiffQuiet(ctx, r.Tree, tree, lit(fuzz.Pool)...)
		if err != nil {
			return nil, err
		}
		out[id] = !same
	}
	return out, nil
}

// commits lists one entry per Spindle-Task trailer of a plan leaf in the
// run's commits, oldest first.
func (b *engineBackend) commits(ctx context.Context, rs *state.RunState, pl *plan.Plan) ([]oracle.Commit, error) {
	out, err := b.repo.Run(ctx, nil, "log", "--format=%H%x01%B%x00", rs.BaseCommit+"..HEAD")
	if err != nil {
		return nil, err
	}
	var cs []oracle.Commit
	for _, entry := range strings.Split(string(out), "\x00") {
		sha, msg, ok := strings.Cut(strings.TrimLeft(entry, "\n"), "\x01")
		if !ok {
			continue
		}
		for _, line := range strings.Split(msg, "\n") {
			id, ok := strings.CutPrefix(strings.TrimSpace(line), "Spindle-Task: ")
			task := model.TaskID(id)
			if !ok || pl.Tasks[task] == nil || len(pl.Tasks[task].Children) > 0 {
				continue
			}
			m, err := b.matchesReview(ctx, rs, pl.Tasks[task], sha)
			if err != nil {
				return nil, err
			}
			cs = append(cs, oracle.Commit{Task: task, SHA: sha, MatchesReview: m.same, Unreviewed: m.unreviewed})
		}
	}
	slices.Reverse(cs)
	return cs, nil
}

// waveCommits checks that each commit of fix waves holds only edits that
// final/review (in quick mode final/refactor) has seen. A re-review may show
// only what changed since the review before, so the packages of all attempts
// count together (notShown). A package that no reviewer finished, since a chase
// ended its agent, does not count. The answer stop accepts the branch as it is
// then, so a commit may also hold a file as it was at that answer, when no
// later review ran.
func (b *engineBackend) waveCommits(ctx context.Context, rs *state.RunState) ([]oracle.Violation, error) {
	out, err := b.repo.Run(ctx, nil, "log", "--format=%H", "--grep=^Spindle-Wave: ", rs.BaseCommit+"..HEAD")
	if err != nil {
		return nil, err
	}
	var vs []oracle.Violation
	for _, sha := range strings.Fields(string(out)) {
		files, ok := b.waves[sha]
		if !ok {
			var shown []fileDiff
			review, attempts := graph.WaveReview(rs.Mode), 0
			if rv := rs.Steps[review]; rv != nil {
				attempts = rv.Attempt
			}
			lost := map[int]bool{}
			for k, r := range rs.Steps {
				if strings.HasPrefix(k, review+state.ArchiveMarker) && r.State == state.StepStale {
					lost[r.Attempt] = true
				}
			}
			for n := 1; n <= attempts; n++ {
				if lost[n] {
					continue
				}
				pkg, err := os.ReadFile(b.store.PackagePath(review, n))
				if errors.Is(err, fs.ErrNotExist) {
					continue // a hand-made record of an earlier attempt
				}
				if err != nil {
					return nil, err
				}
				shown = append(shown, packageDiffs(string(pkg))...)
			}
			taken, err := b.taken(ctx, sha)
			if err != nil {
				return nil, err
			}
			accepted := ""
			if b.accepted.attempt == attempts {
				accepted = b.accepted.tree
			}
			if files, err = b.notShown(ctx, rs, shown, sha, taken, accepted); err != nil {
				return nil, err
			}
			b.waves[sha] = files
		}
		if len(files) > 0 {
			vs = append(vs, oracle.Violation{Invariant: oracle.ReviewedCommit, Step: graph.FinalPrefix + "commit",
				Detail: fmt.Sprintf("commit %s takes work no final review has seen: %s", sha, strings.Join(files, ", "))})
		}
	}
	return vs, nil
}

// taken lists the files commit sha changes.
func (b *engineBackend) taken(ctx context.Context, sha string) ([]string, error) {
	out, err := b.repo.Run(ctx, nil, "diff-tree", "--root", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", sha)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), nil
}

// reviewMatch is how a task commit compares with the task's passing review.
type reviewMatch struct {
	// same: the commit holds each file the leaf declares and each file it takes
	// as in the tree the review was shown or as in the tree it ended on.
	// unreviewed holds the taken files to what the package showed.
	same bool
	// unreviewed lists the files the commit takes that the review package
	// did not show with the content of the commit.
	unreviewed []string
}

// matchesReview compares commit sha of leaf t with the leaf's review: its tree
// and the package its reviewer read. The tree is a snapshot of the whole
// repository, so equal content does not show that the reviewer saw a file. A
// leaf with no review record never matches.
func (b *engineBackend) matchesReview(ctx context.Context, rs *state.RunState, t *plan.Task, sha string) (reviewMatch, error) {
	if m, ok := b.matches[sha]; ok {
		return m, nil
	}
	key := fmt.Sprintf("task-%s/review", t.ID)
	rv := rs.Steps[key]
	if rv == nil {
		for k, r := range rs.Steps {
			if strings.HasPrefix(k, key+state.ArchiveMarker) && r.Tree != "" && (rv == nil || r.Attempt > rv.Attempt) {
				rv = r
			}
		}
	}
	taken, err := b.taken(ctx, sha)
	if err != nil {
		return reviewMatch{}, err
	}
	m := reviewMatch{unreviewed: taken}
	if rv != nil && rv.Tree != "" {
		files := lit(append(slices.Clone(t.Files), taken...))
		other, err := b.repo.DiffNames(ctx, rv.Tree, sha, files...)
		if err != nil {
			return reviewMatch{}, err
		}
		if len(other) > 0 && rv.Shown != nil {
			if other, err = b.repo.DiffNames(ctx, rv.Shown.Tree, sha, lit(other)...); err != nil {
				return reviewMatch{}, err
			}
		}
		m.same = len(other) == 0
		pkg, err := os.ReadFile(b.store.PackagePath(key, rv.Attempt))
		if err != nil {
			return reviewMatch{}, err
		}
		if m.unreviewed, err = b.notShown(ctx, rs, packageDiffs(string(pkg)), sha, taken, ""); err != nil {
			return reviewMatch{}, err
		}
	}
	b.matches[sha] = m
	return m, nil
}

// notShown lists the files of taken whose change in commit sha the diffs of
// review packages, oldest first, do not show in full. The last diff of a file
// must end at the content of the commit. And the diffs must lead there from a
// content that the branch had committed before sha: each one starts at such a
// content, or where an earlier diff ended. A diff that starts at anything else
// hides an edit in its base. A file that sha holds as tree accepted does is
// fine too; accepted may be "".
func (b *engineBackend) notShown(ctx context.Context, rs *state.RunState, shown []fileDiff, sha string, taken []string, accepted string) ([]string, error) {
	var out []string
	for _, f := range taken {
		blob, err := b.blobAt(ctx, sha, f)
		if err != nil {
			return nil, err
		}
		if accepted != "" {
			at, err := b.blobAt(ctx, accepted, f)
			if err != nil {
				return nil, err
			}
			if at == blob {
				continue
			}
		}
		known, err := b.committedBlobs(ctx, rs.BaseCommit, sha, f)
		if err != nil {
			return nil, err
		}
		ok := false
		for _, d := range shown {
			if d.file != f {
				continue
			}
			ends := strings.HasPrefix(blob, d.new)
			if slices.ContainsFunc(known, func(k string) bool { return strings.HasPrefix(k, d.old) || strings.HasPrefix(d.old, k) }) {
				known = append(known, d.new)
				ok = ends
			} else if !ends {
				ok = false
			}
		}
		if !ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// noBlob is what blobAt returns for a file that a tree lacks. A diff of an
// added or deleted file shows it, abbreviated.
var noBlob = strings.Repeat("0", 40)

// blobAt is the blob of file f in tree.
func (b *engineBackend) blobAt(ctx context.Context, tree, f string) (string, error) {
	entry, err := b.repo.Run(ctx, nil, "ls-tree", tree, "--", lit([]string{f})[0])
	if err != nil {
		return "", err
	}
	if fields := strings.Fields(string(entry)); len(fields) >= 3 {
		return fields[2], nil
	}
	return noBlob, nil
}

// committedBlobs lists the contents of file f at base and at every commit
// after it and before sha.
func (b *engineBackend) committedBlobs(ctx context.Context, base, sha, f string) ([]string, error) {
	revs, err := b.repo.Run(ctx, nil, "rev-list", base+".."+sha+"^", "--", lit([]string{f})[0])
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range append(strings.Fields(string(revs)), base) {
		blob, err := b.blobAt(ctx, c, f)
		if err != nil {
			return nil, err
		}
		out = append(out, blob)
	}
	return out, nil
}

// fileDiff is the diff of one file in a review package: the abbreviated blobs
// it starts and ends at, all zeros where the file does not exist.
type fileDiff struct{ file, old, new string }

// packageDiffs lists the diffs of a review package, in order. It reads the
// package text alone, so it does not depend on what the engine recorded. The
// fuzz files have no space in their names and keep their mode, so every diff
// has an index line.
func packageDiffs(pkg string) []fileDiff {
	var out []fileDiff
	file := ""
	for _, line := range strings.Split(pkg, "\n") {
		if rest, ok := strings.CutPrefix(line, "diff --git a/"); ok {
			_, file, _ = strings.Cut(rest, " b/")
		} else if rest, ok := strings.CutPrefix(line, "index "); ok && file != "" {
			blobs, _, _ := strings.Cut(rest, " ")
			from, to, _ := strings.Cut(blobs, "..")
			out = append(out, fileDiff{file, from, to})
			file = ""
		}
	}
	return out
}

// packageFiles maps each file a review package shows a diff of to the
// abbreviated blob of the content it shows last.
func packageFiles(pkg string) map[string]string {
	out := map[string]string{}
	for _, d := range packageDiffs(pkg) {
		out[d.file] = d.new
	}
	return out
}

// lost lists the written paths that HEAD lacks or holds with content other
// than the last content written, sorted. A git error is returned.
func (b *engineBackend) lost(ctx context.Context) ([]string, error) {
	var out []string
	for f, want := range b.last {
		in, err := b.repo.Run(ctx, nil, "ls-tree", "--name-only", "HEAD", "--", lit([]string{f})[0])
		if err != nil {
			return nil, err
		}
		if len(in) == 0 {
			out = append(out, f)
			continue
		}
		got, err := b.repo.Run(ctx, nil, "show", "HEAD:"+f)
		if err != nil {
			return nil, err
		}
		if string(got) != want {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out, nil
}

func TestEngineBackendBenignRun(t *testing.T) {
	b := newEngineBackend(t, benignTwoLeaf)
	r := fuzz.Run(b, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses)
	if r.End != fuzz.EndDone {
		t.Fatalf("end %s, %v\n%s", r.End, r.Violations, strings.Join(r.Trace, "\n"))
	}
	fuzz.Judge(t, r, fuzz.MustLoadKnown(t, filepath.Join(testdataDir, "known-failing.txt")))
	if n := strings.Count(b.e.git("log", "--format=%B"), "Spindle-Task: "); n != 2 {
		t.Fatalf("%d task commits, want 2", n)
	}
}

// staleChecked cross-checks every Snapshot's Stale against the engine's own
// gate staleness (stamp.Stale over the record's stamp scope).
type staleChecked struct {
	*engineBackend
	t *testing.T
}

func (c staleChecked) Snapshot(done bool) (fuzz.Snapshot, error) {
	snap, err := c.engineBackend.Snapshot(done)
	if err == nil {
		c.check(snap)
	}
	return snap, err
}

func (c staleChecked) check(snap fuzz.Snapshot) {
	c.t.Helper()
	b := c.engineBackend
	clock := b.e.clock
	p, err := openPass(context.Background(), b.root(), Options{Now: func() time.Time { return clock }}, false)
	if err != nil {
		c.t.Fatal(err)
	}
	defer p.close()
	tree, err := gitTree(b.root())
	if err != nil {
		c.t.Fatal(err)
	}
	for id, r := range p.rs.Steps {
		if state.Archived(id) || !strings.HasPrefix(id, "gate/") || r.Tree == "" {
			continue
		}
		want, err := staleOf(p, r, tree)
		if err != nil {
			c.t.Fatal(err)
		}
		if got, known := snap.Stale[id]; !known || got != want {
			c.t.Errorf("%s: backend stale %v (known %v), engine stale %v", id, got, known, want)
		}
	}
}

func TestEngineBackendStaleAgreesWithEngine(t *testing.T) {
	sc := fuzz.Scenario{Type: "test", Slug: "fuzz-run", Leaves: []fuzz.TaskSpec{
		{ID: "1.1", Files: []string{"a.txt"}}, {ID: "2.1", Files: []string{"b.txt", "c.txt"}}}}
	b := newEngineBackend(t, sc)
	c := staleChecked{b, t}
	if r := fuzz.Run(c, fuzz.NewDriver(fuzz.NewSource(nil), fuzz.Benign), enginePasses); r.End != fuzz.EndDone {
		t.Fatalf("end %s: %v", r.End, r.Violations)
	}
	snapStale := func(want bool) {
		t.Helper()
		snap, err := c.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		if got, known := snap.Stale["gate/lint"]; !known || got != want {
			t.Fatalf("gate/lint stale %v (known %v), want %v", got, known, want)
		}
	}
	// Clean: the gate's tree holds the committed content.
	snapStale(false)
	// A Pool file edited after the gate passed.
	orig := b.e.git("show", "HEAD:a.txt") + "\n"
	b.e.write("a.txt", "edited\n")
	snapStale(true)
	b.e.write("a.txt", orig)
	snapStale(false)
	// The plan file rewritten by a drop: both leave the plan file out.
	if ok, err := b.Mutate(fuzz.Mutation{Kind: fuzz.MutDrop, Task: "1.1"}); err != nil || !ok {
		t.Fatalf("drop: %v %v", ok, err)
	}
	snapStale(false)
}
