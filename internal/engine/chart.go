package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// errCrashAfterEffects is the error the crashAfterEffects test hook returns.
var errCrashAfterEffects = errors.New("engine: crash after effects (test hook)")

// errRenameCollision marks a rename whose target exists while its source
// does too; the pass turns it into human/stuck.
var errRenameCollision = errors.New("rename target exists")

// questionBind is an engine question written for a step attempt.
type questionBind struct {
	attempt int
	path    string
}

// runEffects runs the run effects of one Decide call, in order (S17.8). Each
// effect is idempotent: running the same list twice leaves the state, the
// files and the ledger as running it once. Ledger lines get the key
// <Chart.Pass>/<n>; n counts the keys of the pass across every Decide call
// (see save for when Chart.Pass moves on). Every effect reserves a fixed
// number of keys whether it writes or not: one for each of its own lines,
// and one base for the lines of the helpers it calls (orphan notes, commit,
// chase end), which get <base>.<j>. So a replayed pass gets the same keys
// even when a helper writes less the second time. p.adopted is set when an
// adoption changed the plan version.
func (p *pass) runEffects(effs []graph.RunEffect) error {
	defer p.helperKey("")
	for _, e := range effs {
		var err error
		switch e.Kind {
		case graph.RunEffectAdoptPlan:
			err = p.effAdopt(e)
		case graph.RunEffectArchiveStep:
			err = p.effArchive(e)
		case graph.RunEffectWriteQuestion:
			err = p.effQuestion(e)
		case graph.RunEffectRetryPlanCommit:
			err = p.effRetryPlanCommit()
		case graph.RunEffectLedger:
			ev := e.Event
			ev.Key = p.effectKey()
			p.ledger(ev)
		default:
			err = fmt.Errorf("engine: unknown run effect %q", e.Kind)
		}
		if err != nil {
			return fmt.Errorf("effect %s %s: %w", e.Kind, e.Step, err)
		}
	}
	return nil
}

// effectKey returns the next ledger key of the pass, <Chart.Pass>/<n>. A
// run without a stored chart (before recovery) gets no key: every pass
// would share one Pass, and a keyed line of a later pass would be skipped as
// a replay.
func (p *pass) effectKey() string {
	if p.rs.Chart == nil {
		return ""
	}
	p.keyN++
	p.keyUsed = true
	return fmt.Sprintf("%d/%d", p.rs.Chart.Pass, p.keyN)
}

// helperKey makes base the key of the helper lines that follow; "" ends it.
func (p *pass) helperKey(base string) {
	p.slotBase, p.slotJ = base, 0
}

// effAdopt adopts a plan. With Proposed set it first copies the proposed
// plan over the live file, saving a differing live text as
// plans/plan-<n>.dropped.md (n the version being adopted) with a ruling.
// Adopting the current hash does nothing. The adoption line names its
// source: a live edit (no step), a plan-review fix or a task replan. The
// effect reserves three keys: the ruling, the base of adoptPlan's lines
// (orphan and narrowing notes, plan commit) and the adoption line.
func (p *pass) effAdopt(e graph.RunEffect) error {
	rulingKey, helper, lineKey := p.effectKey(), p.effectKey(), p.effectKey()
	if e.Hash != "" && e.Hash == p.rs.PlanHash {
		return nil
	}
	if e.Proposed != "" {
		prop, err := os.ReadFile(e.Proposed)
		if err != nil {
			return err
		}
		live, err := os.ReadFile(p.rs.PlanPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if !bytes.Equal(live, prop) {
			if err == nil {
				dst := strings.TrimSuffix(p.store.PlanCopyPath(p.rs.PlanVersion+1), ".md") + ".dropped.md"
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(dst, live, 0o644); err != nil {
					return err
				}
				p.ledger(state.LedgerEvent{Kind: state.KindRuling, Step: e.Step, Key: rulingKey,
					Text: "live edit replaced by the proposed plan of " + e.Step})
			}
			if err := os.WriteFile(p.rs.PlanPath, prop, 0o644); err != nil {
				return err
			}
		}
	}
	h, err := planHash(p.rs.PlanPath)
	if err != nil {
		return err
	}
	if h == p.rs.PlanHash {
		return nil
	}
	p.helperKey(helper)
	err = p.adoptPlan(h)
	p.helperKey("")
	if err != nil {
		return err
	}
	if pl, err := plan.ParseFile(p.rs.PlanPath); err == nil && len(pl.Leaves()) > 1 {
		p.rs.Mode = "plan"
	}
	ev := state.LedgerEvent{Key: lineKey}
	switch {
	case e.Step == graph.PlanReviewStep:
		ev.Kind, ev.Step, ev.Text = state.KindReplan, e.Step, "plan review fixes"
	case graph.IsTaskStep(e.Step) && strings.HasSuffix(e.Step, "/replan"):
		ev.Kind, ev.Step, ev.Task = state.KindReplan, e.Step, stepTask(e.Step)
		ev.Text = "replanned task " + string(ev.Task)
	default:
		ev.Kind, ev.Text = state.KindPlanDrift, fmt.Sprintf("plan changed; now version %d", p.rs.PlanVersion)
	}
	p.ledger(ev)
	p.loadPlan()
	p.adopted = true
	return nil
}

// effArchive archives a step's live record (or removes it with Remove).
// With Rename it first renames the brief and report files of every attempt
// 1..n of the step, and each attempt's plan.proposed.md (D33), that carry no
// suffix to <name><e.Suffix>: __e<episode>, or __e<episode>i<k> for an
// interrupted episode. The emitting action computed the suffix, so the
// effect reads no chart field. With Stale it also sets StalePlanReview and
// ends the step's moot chase. A step with no live record is already
// archived: nothing happens. The effect reserves one key, the base of the
// chase-end note.
func (p *pass) effArchive(e graph.RunEffect) error {
	chaseKey := p.effectKey()
	r := p.rs.Steps[e.Step]
	if r == nil {
		return nil
	}
	if e.Rename {
		if e.Suffix == "" {
			return fmt.Errorf("archive %s: rename without a suffix", e.Step)
		}
		for n := 1; n <= r.Attempt; n++ {
			for _, src := range p.attemptPaths(e.Step, n) {
				if err := renameOnce(src, strings.TrimSuffix(src, ".md")+e.Suffix+".md"); err != nil {
					return err
				}
			}
		}
	}
	if e.Remove {
		delete(p.rs.Steps, e.Step)
	} else {
		p.archive(e.Step)
	}
	if e.Stale {
		p.rs.StalePlanReview = true
		p.helperKey(chaseKey)
		endMootChase(p, e.Step)
		p.helperKey("")
	}
	return nil
}

// renameOnce renames src to dst and never replaces a file: a missing source
// is done (renamed before, or never written), and a target that exists while
// the source exists too is an error.
func renameOnce(src, dst string) error {
	if _, err := os.Lstat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("rename %s: %w: %s", src, errRenameCollision, dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(src, dst)
}

// effQuestion writes the engine question of a human step (S17.5) for the
// step's current attempt, at a path keyed by that attempt, and points the
// record of that attempt at it: a running one now, one markRunning creates
// later at the save that records it (bindQuestions). A record that already
// names a question (spindle ask --step) keeps it. The same content is not
// written again.
func (p *pass) effQuestion(e graph.RunEffect) error {
	attempt := 1
	live := p.rs.Steps[e.Step]
	switch {
	case live != nil && live.State == state.StepRunning:
		attempt = live.Attempt
	case live != nil:
		attempt = live.Attempt + 1
	default:
		if a := p.lastArchived(e.Step); a != nil {
			attempt = a.Attempt + 1
		}
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(engineQuestion(e.Step, e.Question, e.Unchanged)); err != nil {
		return err
	}
	dst := p.store.QuestionPath(state.FileName(e.Step, attempt))
	if old, err := os.ReadFile(dst); err != nil || !bytes.Equal(old, buf.Bytes()) {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	if live != nil && live.State == state.StepRunning {
		if live.Question == "" {
			live.Question = dst
		}
		return nil
	}
	if p.questions == nil {
		p.questions = map[string]questionBind{}
	}
	p.questions[e.Step] = questionBind{attempt: attempt, path: dst}
	return nil
}

// bindQuestions points each running record an engine question was written
// for at that question. save calls it, so markRunning's save records the
// new human step and its question together.
func (p *pass) bindQuestions() {
	for step, qb := range p.questions {
		r := p.rs.Steps[step]
		if r == nil || r.State != state.StepRunning || r.Attempt != qb.attempt {
			continue
		}
		if r.Question == "" {
			r.Question = qb.path
		}
		delete(p.questions, step)
	}
}

// stuckOnEffect turns a rename collision into human/stuck (S17.8). The
// in-memory run goes back to its last save, so the chart and the effects
// that ran before the failure replay once the person has moved the file and
// answered. A running human/stuck keeps waiting.
func (p *pass) stuckOnEffect(prev graph.Decision, cause error) (graph.Decision, error) {
	if err := p.load(); err != nil {
		return graph.Decision{}, err
	}
	// The effects' keys are given up with their state, and Chart.Pass stays,
	// so the replay keys its lines as this pass did.
	p.questions = nil
	p.keyN, p.keyUsed, p.passCounted = 0, false, true
	reason := "a run effect failed: " + cause.Error() + "; move the file aside, then answer"
	d := graph.Decision{Phase: prev.Phase, Progress: prev.Progress}
	if r := p.rs.Steps[graph.HumanStuckStep]; r != nil && r.State == state.StepRunning {
		d.Waiting = []string{graph.HumanStuckStep + ": waiting for answer"}
		d.Alert = &graph.Alert{Kind: graph.AlertNeedsYou, Step: graph.HumanStuckStep, Reason: r.Reason}
		return d, nil
	}
	p.note(graph.HumanStuckStep, "", "%s", reason)
	d.Ready = []graph.Action{{Step: model.Step{ID: graph.HumanStuckStep, Kind: model.StepKindHuman,
		Statuses: []model.Status{model.StatusAnswered}, Reason: reason}}}
	d.Alert = &graph.Alert{Kind: graph.AlertNeedsYou, Step: graph.HumanStuckStep, Reason: reason}
	return d, nil
}

// engineQuestion builds the question of step with one option per action, in
// order; the first option is the recommended one.
func engineQuestion(step string, actions []string, unchanged bool) ask.Question {
	q := ask.Question{
		ID:       strings.Trim(strings.ReplaceAll(strings.TrimPrefix(step, graph.HumanPrefix), "/", "-"), "-"),
		Question: "The final fix waves did not converge. What should happen next?",
		Context:  "Spindle raised " + step + " itself. Each option names the action the engine takes.",
	}
	if unchanged {
		q.Question = "The last fix wave changed no open finding. What should happen next?"
	}
	// After an unchanged wave another wave may not help, so the recommendation
	// is the first option that is not a wave (stop, or abandon on a red gate).
	recommended := 0
	if unchanged {
		for i, a := range actions {
			if a != graph.ActionWave {
				recommended = i
				break
			}
		}
	}
	for i, a := range actions {
		o := ask.Option{Action: a}
		switch a {
		case graph.ActionWave:
			o.Label, o.Summary = "Run one more fix wave", "Give the open findings to one more fix wave."
			o.Pros, o.Cons = []string{"The fixer gets another try."}, []string{"The last wave did not converge."}
			if unchanged {
				o.Cons = []string{"The last wave changed no open finding, so another wave may not help."}
			}
			o.Consequences.Cost = "One more fix and re-review round."
		case graph.ActionStop:
			o.Label, o.Summary = "Accept and finish", "Accept the open findings and minors, then finish."
			o.Pros, o.Cons = []string{"The run finishes now."}, []string{"The findings stay in the code."}
			o.Consequences.Maintenance = "The PR body lists the accepted findings."
		case graph.ActionAbandon:
			o.Label, o.Summary = "Abandon the run", "Abandon the run, since a red gate is never accepted."
			o.Pros, o.Cons = []string{"No failing code is merged."}, []string{"The run's work is not merged."}
			o.Consequences.Reversibility = "The branch keeps its commits."
		default:
			o.Label, o.Summary = a, "Take the "+a+" action."
			o.Pros, o.Cons = []string{"The engine runs " + a + "."}, []string{"No other action runs."}
			o.Consequences.Reversibility = "Depends on the action."
		}
		if i == recommended {
			o.Recommended, o.Why = true, "It is the engine's default next step."
			if unchanged {
				o.Why = "The last wave changed no open finding, so another wave may not help."
			}
		}
		q.Options = append(q.Options, o)
	}
	return q
}

// effRetryPlanCommit retries the plan-folder commit. A commit that finds
// nothing to commit succeeds; a rejected one is recorded as before. The
// effect reserves one key, the base of the commit line or failure note.
func (p *pass) effRetryPlanCommit() error {
	helper := p.effectKey()
	pl, err := plan.ParseFile(p.rs.PlanPath)
	if err != nil {
		if p.plan == nil {
			return err
		}
		pl = p.plan
	}
	p.helperKey(helper)
	defer p.helperKey("")
	return p.commitPlanFolderOrAsk(pl)
}

// planFacts returns the live plan (parsed, hashed, its problems) and the
// proposed plan of the latest plan-review attempt. AdoptedUnknown is set when
// the text adoptedPlan finds does not have the adopted hash (S17.8).
func (p *pass) planFacts() graph.PlanFacts {
	var pf graph.PlanFacts
	if h, err := planHash(p.rs.PlanPath); err == nil {
		pf.LiveHash = h
		pf.Live, pf.LiveErrs = p.parsePlan(p.rs.PlanPath)
	}
	if _, b, err := p.adoptedPlan(); err == nil && p.rs.PlanHash != "" && hashText(b) != p.rs.PlanHash {
		pf.AdoptedUnknown = true
	}
	r := p.rs.Steps[graph.PlanReviewStep]
	if r == nil {
		r = p.lastArchived(graph.PlanReviewStep)
	}
	if r == nil {
		return pf
	}
	path := p.store.ProposedPlanPath(graph.PlanReviewStep, max(r.Attempt, 1))
	h, err := planHash(path)
	if err != nil {
		return pf
	}
	pf.ProposedPath, pf.ProposedHash = path, h
	pf.Proposed, pf.ProposedErrs = p.parsePlan(path)
	return pf
}

// parsePlan parses, derives (as the adopted plan is) and validates the plan
// at path with the run's limits (runLimits). A parse error gives a nil plan.
func (p *pass) parsePlan(path string) (*plan.Plan, []error) {
	pl, err := plan.ParseFile(path)
	if err != nil {
		return nil, []error{err}
	}
	derive(pl, p.cfg)
	return pl, planProblems(pl, p.runLimits())
}

// planProblems is every problem that refuses a plan: the limits Validate
// checks and the R12 command refusal. Every engine plan validation site
// calls it, so a live, proposed, replanned or checked plan meets the same
// rules.
func planProblems(pl *plan.Plan, lim plan.Limits) []error {
	return append(pl.Validate(lim), commandProblems(pl)...)
}

// runLimits is the config's plan limits with Finished set to the run's
// committed leaves, so an edited plan in which a sibling shares a file with
// a finished one passes (R15). Outside a run, plan check uses the config's
// limits alone and stays strict.
func (p *pass) runLimits() plan.Limits {
	lim := p.cfg.PlanLimits()
	if p.rs == nil {
		return lim
	}
	done := plan.TaskSet{}
	for id, it := range p.rs.Items {
		if it != nil && it.Committed {
			done[id] = true
		}
	}
	lim.Finished = &done
	return lim
}

// scopeTree is the tree of scope inside tree: the tree itself for an empty
// scope, else a hash of the blobs scope selects, so two trees that agree on
// every scoped path give the same value.
func (p *pass) scopeTree(tree string, scope []string) (string, error) {
	if len(scope) == 0 {
		return tree, nil
	}
	key := tree + "\x00" + strings.Join(scope, "\x00")
	if v, ok := p.scopeTrees[key]; ok {
		return v, nil
	}
	if p.emptyTree == "" {
		t, err := p.repo.Git(p.ctx, "hash-object", "-t", "tree", os.DevNull)
		if err != nil {
			return "", err
		}
		p.emptyTree = t
	}
	out, err := p.repo.Run(p.ctx, nil, append([]string{"diff", "--raw", "--no-abbrev", "--no-renames", "-z", p.emptyTree, tree, "--"}, scope...)...)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(out)
	v := hex.EncodeToString(sum[:])
	if p.scopeTrees == nil {
		p.scopeTrees = map[string]string{}
	}
	p.scopeTrees[key] = v
	return v, nil
}

// binaryVersion is the version a save writes to RunState.Writer.
func binaryVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "devel"
}

// dispatchHarnesses holds the harnesses whose adapter declares the
// pre-tool-agent-call feature (S5).
var dispatchHarnesses = struct {
	sync.Mutex
	names map[string]bool
}{names: map[string]bool{}}

// RegisterDispatchHarness records that the adapter of harness name declares
// the pre-tool-agent-call feature: its pre-tool hook writes dispatch facts.
func RegisterDispatchHarness(name string) {
	dispatchHarnesses.Lock()
	defer dispatchHarnesses.Unlock()
	dispatchHarnesses.names[name] = true
}

// dispatchHarnessRegistered reports whether harness name writes dispatch
// facts.
func dispatchHarnessRegistered(name string) bool {
	dispatchHarnesses.Lock()
	defer dispatchHarnesses.Unlock()
	return dispatchHarnesses.names[name]
}
