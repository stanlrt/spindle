package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// AskOpts are the optional arguments of Ask.
type AskOpts struct {
	Step   string
	Blocks []string
}

// QuestionError holds the validation problems of a question file.
type QuestionError struct{ Errs []error }

func (e *QuestionError) Error() string {
	lines := make([]string, len(e.Errs))
	for i, err := range e.Errs {
		lines[i] = err.Error()
	}
	return strings.Join(lines, "\n")
}

// Ask checks and renders a question and, inside a run, records it as a human
// step. It never waits for an answer.
func Ask(ctx context.Context, repoRoot, file string, opts AskOpts, o Options) (string, error) {
	q, err := ask.ParseFile(file)
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return "", err
	}
	if err != nil {
		return "", &QuestionError{Errs: []error{err}}
	}
	if errs := ask.Validate(q); len(errs) > 0 {
		return "", &QuestionError{Errs: errs}
	}
	width, _ := strconv.Atoi(os.Getenv("COLUMNS"))
	rendered := ask.Render(q, max(width, 0))

	p, err := openPass(ctx, repoRoot, o, true)
	if errors.Is(err, ErrNoRun) {
		return rendered, logQuestion(repoRoot, q, o)
	}
	if err != nil {
		return "", err
	}
	defer p.close()
	if p.rs.Finished != nil {
		p.close()
		return rendered, logQuestion(repoRoot, q, o)
	}

	id := graph.HumanStep(q.ID)
	if opts.Step != "" {
		id = opts.Step
		if r := p.rs.Steps[id]; r == nil || r.State != state.StepRunning || !graph.IsHumanStep(id) {
			return "", fmt.Errorf("--step %s: not a running human step", opts.Step)
		}
		if errs := lintActions(q, p.rs.Steps[id].Actions); len(errs) > 0 {
			return "", &QuestionError{Errs: errs}
		}
	} else if p.rs.Steps[id] != nil {
		return "", fmt.Errorf("step %s exists", id)
	} else if id == graph.HumanFixWavesStep {
		// Only the engine raises human/fix-waves: its answer acts through
		// the escalation rows (accept marks the open findings accepted).
		// An ad-hoc one would accept nothing and leave finish merged refused.
		return "", fmt.Errorf("question id %q is reserved: the engine raises %s itself when the fix waves stall, change no open finding or reach the ceiling; run spindle next for the run's steps, or ask with another question id", q.ID, id)
	}
	for _, b := range opts.Blocks {
		if !p.validBlock(b) {
			return "", fmt.Errorf("--blocks %s: unknown step or task", b)
		}
	}
	dst := p.store.QuestionPath(q.ID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		return "", err
	}
	if opts.Step != "" {
		r := p.rs.Steps[id]
		r.Question = dst
		r.Blocks = append(r.Blocks, opts.Blocks...)
	} else {
		p.rs.Steps[id] = &state.StepRecord{ID: id, Kind: model.StepKindHuman, Role: model.RoleController,
			State: state.StepRunning, Statuses: []model.Status{model.StatusAnswered}, Reason: q.Question,
			Started: p.stamp(), Blocks: opts.Blocks, Question: dst, Attempt: 1}
	}
	p.ledger(state.LedgerEvent{Kind: state.KindQuestion, Step: id, Text: q.ID + ": " + q.Question})
	if err := p.save(); err != nil {
		return "", err
	}
	p.writeStatus(nil, nil)
	return rendered, nil
}

// lintActions checks a question for a step with actions (S17.5): every
// option has an action from actions, and each action appears on exactly one
// option. A step with no actions takes any question.
func lintActions(q *ask.Question, actions []string) []error {
	if len(actions) == 0 {
		return nil
	}
	var errs []error
	seen := map[string]int{}
	for i, act := range q.Actions() {
		switch {
		case !slices.Contains(actions, act):
			errs = append(errs, fmt.Errorf("option %d needs action = one of %s", i+1, strings.Join(actions, ", ")))
		case seen[act] > 0:
			errs = append(errs, fmt.Errorf("option %d repeats action = %s of option %d", i+1, act, seen[act]))
		default:
			seen[act] = i + 1
		}
	}
	for _, act := range actions {
		if seen[act] == 0 {
			errs = append(errs, fmt.Errorf("no option has action = %s", act))
		}
	}
	return errs
}

var (
	taskStepRE   = regexp.MustCompile(`^(?:task|parent)-([0-9.]+)/(?:implement|code-check|review|consultant|replan|commit|check|fix-\d+)$`)
	finalStepRE  = regexp.MustCompile(`^final/(?:review|refactor|fix-\d+|commit-\d+)$`)
	frontStepSet = []string{graph.PlanReviewStep, graph.StepSizeCheck, graph.StepBatches, graph.StepFinish}
)

// validBlock accepts a step id of the run, a well-formed step id of the plan,
// a configured gate or a task id.
func (p *pass) validBlock(b string) bool {
	if p.rs.Steps[b] != nil || slices.Contains(frontStepSet, b) {
		return true
	}
	if p.plan != nil && p.plan.Tasks[model.TaskID(b)] != nil {
		return true
	}
	if m := taskStepRE.FindStringSubmatch(b); m != nil {
		return p.plan != nil && p.plan.Tasks[model.TaskID(m[1])] != nil
	}
	if name, ok := strings.CutPrefix(b, graph.GatePrefix); ok {
		for _, gs := range p.cfg.Gates {
			if slices.ContainsFunc(gs, func(g config.Gate) bool { return g.Name == name }) {
				return true
			}
		}
		return false
	}
	return finalStepRE.MatchString(b)
}

func logQuestion(root string, q *ask.Question, o Options) error {
	path, err := workspace.QuestionLog(root)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(map[string]string{"time": o.now().Format(time.RFC3339), "kind": "question", "id": q.ID, "text": q.Question})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(werr, f.Close())
}

// AskCommand is `spindle ask <question.toml> [--step S] [--blocks ID,...]`;
// `--file <question.toml>` may replace the positional file.
func AskCommand() cli.Command {
	return cli.Command{Name: "ask", Summary: "ask the human a question without blocking", Run: askMain}
}

func askMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	step := fs.String("step", "", "attach the question to this running human step")
	blocks := fs.String("blocks", "", "comma-separated step or task ids the question holds")
	file := fs.String("file", "", "the question file, in place of the positional one")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *file != "" {
		pos = append(pos, *file)
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: spindle ask (<question.toml> | --file <question.toml>) [--step S] [--blocks ID[,ID...]]")
		return 2
	}
	root, err := cwdRoot()
	if err != nil {
		fmt.Fprintf(stderr, "spindle ask: %v\n", err)
		return 1
	}
	opts := AskOpts{Step: *step}
	if *blocks != "" {
		opts.Blocks = strings.Split(*blocks, ",")
	}
	out, err := Ask(ctx, root, pos[0], opts, Options{})
	var qe *QuestionError
	switch {
	case errors.As(err, &qe):
		fmt.Fprintln(stderr, qe)
		return 3
	case err != nil:
		fmt.Fprintf(stderr, "spindle ask: %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, out)
	return 0
}

var (
	// checkAskPass is the full check behind the fast path. Tests replace it.
	checkAskPass = func(ctx context.Context, root string, o Options) (graph.Decision, error) { return Check(ctx, root, o) }
	// checkAskBudget bounds the whole of CheckAsk, the fast path included
	// (spec invariant 7).
	checkAskBudget = 200 * time.Millisecond
	// checkAskUnwind is the part of the budget kept for a cancelled check to
	// clean up; the check itself gets the rest. It is at most a quarter of
	// the budget.
	checkAskUnwind = 50 * time.Millisecond
)

// timeoutError reports that the bounded check ran out of time.
type timeoutError struct{ budget time.Duration }

// errCheckAskTimeout is what a timed-out check matches under errors.Is.
var errCheckAskTimeout = errors.New("check-ask: timeout")

func (e timeoutError) Is(t error) bool { return t == errCheckAskTimeout }

func (e timeoutError) Error() string { return fmt.Sprintf("check exceeded %s", e.budget) }

// CheckAsk returns the ids that let the run progress without the human. It
// takes no lock and writes nothing.
func CheckAsk(ctx context.Context, repoRoot string, o Options) ([]string, error) {
	start := time.Now()
	repoRoot, err := cwdRootOf(repoRoot)
	if err != nil {
		return nil, nil // not in a repository: no run, allow silently
	}
	store, err := state.Active(repoRoot)
	if errors.Is(err, ErrNoRun) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rs, err := store.Load()
	if err != nil {
		return nil, err
	}
	if rs.Finished != nil {
		return nil, nil
	}
	var ids []string
	for id, r := range rs.Steps {
		if state.Archived(id) {
			continue
		}
		// A running finish step is in flight too (S17.6, check-ask-finish).
		if r.State == state.StepRunning && slices.Contains([]model.StepKind{model.StepKindAgent, model.StepKindControl, model.StepKindFinish}, r.Kind) {
			ids = append(ids, id)
		}
	}
	all, err := jobs.List(store.JobsDir())
	if err != nil {
		return nil, err
	}
	for _, j := range all {
		if j.Step != "" && jobs.Alive(j) && !slices.Contains(ids, j.Step) {
			ids = append(ids, j.Step)
		}
	}
	if len(ids) > 0 {
		sort.Strings(ids)
		return ids, nil
	}

	unwind := min(checkAskUnwind, checkAskBudget/4)
	cctx, cancel := context.WithDeadline(ctx, start.Add(checkAskBudget-unwind))
	defer cancel()
	pass := checkAskPass
	type result struct {
		d   graph.Decision
		err error
	}
	ch := make(chan result, 1)
	go func() {
		d, err := pass(cctx, repoRoot, o)
		ch <- result{d, err}
	}()
	select {
	case <-cctx.Done():
		// The check was cancelled; let it unwind (its deferred cleanups, such
		// as the snapshot's temporary index) before the process exits.
		select {
		case <-ch:
		case <-time.After(unwind):
		}
		return nil, timeoutError{checkAskBudget}
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		for _, a := range r.d.Ready {
			if a.Step.Kind != model.StepKindHuman {
				ids = append(ids, a.Step.ID)
			}
		}
		return ids, nil
	}
}

// CheckAskCommand is `spindle check-ask`.
func CheckAskCommand() cli.Command {
	return cli.Command{Name: "check-ask", Summary: "pre-tool hook: refuse a blocking question while the run can progress", Run: checkAskMain}
}

func checkAskMain(ctx context.Context, _ []string, _, stderr io.Writer) int {
	ids, err := CheckAsk(ctx, ".", Options{})
	var te timeoutError
	switch {
	case errors.As(err, &te):
		fmt.Fprintf(stderr, "spindle check-ask: %v; allowing\n", err)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "spindle check-ask: %v\n", err)
		return 0
	case len(ids) > 0:
		fmt.Fprintln(stderr, "ask through spindle ask; the run can still progress:")
		for _, id := range ids {
			fmt.Fprintln(stderr, id)
		}
		return 2
	}
	return 0
}
