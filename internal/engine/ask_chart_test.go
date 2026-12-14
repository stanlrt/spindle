package engine

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// humanStepWithActions starts a run and records a running human step id
// that offers actions (none for a step without actions).
func humanStepWithActions(t *testing.T, id string, actions ...string) *env {
	t.Helper()
	e := newEnv(t)
	e.startPlan(three("")...)
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps[id] = &state.StepRecord{ID: id, Kind: model.StepKindHuman, Role: model.RoleController,
			State: state.StepRunning, Statuses: []model.Status{model.StatusAnswered}, Started: e.clock,
			Attempt: 1, Actions: actions}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

// askRefused asks body for step and checks that Ask fails with a question
// error holding want and leaves state and ledger alone.
func (e *env) askRefused(step, body, want string) {
	e.t.Helper()
	before, ledger := e.stateBytes(), len(e.ledger())
	_, err := Ask(context.Background(), e.root, e.write("q.toml", body), AskOpts{Step: step}, e.opts())
	var qe *QuestionError
	if !errors.As(err, &qe) || !strings.Contains(err.Error(), want) {
		e.t.Fatalf("ask = %v, want a question error with %q", err, want)
	}
	if !bytes.Equal(before, e.stateBytes()) {
		e.t.Error("a refused ask changed state.json")
	}
	if n := len(e.ledger()); n != ledger {
		e.t.Errorf("a refused ask wrote %d ledger lines", n-ledger)
	}
}

func TestAskActionsLint(t *testing.T) {
	e := humanStepWithActions(t, graph.HumanFixWavesStep, graph.ActionWave, graph.ActionStop)
	// Options without actions.
	e.askRefused(graph.HumanFixWavesStep, validQuestion("fix-waves"), "option 1 needs action = one of wave, stop")
	// An action the step does not offer.
	e.askRefused(graph.HumanFixWavesStep, actionQuestion("fix-waves", graph.ActionWave, graph.ActionAbandon),
		"option 2 needs action = one of wave, stop")
	// An action of the step with no option.
	e.askRefused(graph.HumanFixWavesStep, actionQuestion("fix-waves", graph.ActionWave, graph.ActionWave), "no option has action = stop")
	// Every action once: recorded.
	if _, err := Ask(context.Background(), e.root, e.write("q.toml", actionQuestion("fix-waves", graph.ActionStop, graph.ActionWave)),
		AskOpts{Step: graph.HumanFixWavesStep}, e.opts()); err != nil {
		t.Fatal(err)
	}
	if _, rs := e.rs(); rs.Steps[graph.HumanFixWavesStep].Question == "" {
		t.Error("the question was not recorded")
	}
	// A step without actions keeps today's rules: any valid question.
	e2 := humanStepWithActions(t, "human/which-db")
	if _, err := Ask(context.Background(), e2.root, e2.write("q.toml", validQuestion("which-db")),
		AskOpts{Step: "human/which-db"}, e2.opts()); err != nil {
		t.Errorf("a step without actions refused a valid question: %v", err)
	}
}

func TestAskActionsDuplicate(t *testing.T) {
	e := humanStepWithActions(t, graph.HumanFixWavesStep, graph.ActionWave, graph.ActionAbandon)
	e.askRefused(graph.HumanFixWavesStep, actionQuestion("fix-waves", graph.ActionWave, graph.ActionWave),
		"option 2 repeats action = wave of option 1")
	e.askRefused(graph.HumanFixWavesStep, actionQuestion("fix-waves", graph.ActionWave, graph.ActionAbandon, graph.ActionAbandon),
		"option 3 repeats action = abandon of option 2")
}

func TestAskFileFlag(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	t.Chdir(e.root)
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := AskCommand().Run(context.Background(), args, &out, &errb)
		return code, errb.String()
	}
	q := e.write("which-db.toml", validQuestion("which-db"))
	if code, errs := run("--file", q); code != 0 {
		t.Fatalf("ask --file: exit %d: %s", code, errs)
	}
	if _, rs := e.rs(); rs.Steps["human/which-db"] == nil {
		t.Fatal("ask --file recorded no human step")
	}
	// The flag with the positional file, or neither, is a usage error.
	q2 := e.write("which-cache.toml", validQuestion("which-cache"))
	for _, args := range [][]string{{q2, "--file", q2}, {"--file", q2, q2}, {}} {
		if code, errs := run(args...); code != 2 || !strings.Contains(errs, "--file <question.toml>") {
			t.Errorf("ask %q: exit %d: %s", args, code, errs)
		}
	}
	if _, rs := e.rs(); rs.Steps["human/which-cache"] != nil {
		t.Error("a usage error recorded a question")
	}
	// The positional form still works.
	if code, errs := run(q2); code != 0 {
		t.Errorf("ask <file>: exit %d: %s", code, errs)
	}
}

func TestCheckAskFinishRunning(t *testing.T) {
	e := humanStepWithActions(t, "human/which-db")
	old := checkAskPass
	checkAskPass = func(context.Context, string, Options) (graph.Decision, error) { return graph.Decision{}, nil }
	defer func() { checkAskPass = old }()
	// Only a human step waits: check-ask allows.
	if ids, err := CheckAsk(context.Background(), e.root, e.opts()); err != nil || len(ids) != 0 {
		t.Fatalf("human only: check-ask %v %v", ids, err)
	}
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["finish"] = &state.StepRecord{ID: "finish", Kind: model.StepKindFinish, Role: model.RoleController,
			State: state.StepRunning, Started: e.clock, Attempt: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if ids, err := CheckAsk(context.Background(), e.root, e.opts()); err != nil || !slices.Equal(ids, []string{"finish"}) {
		t.Errorf("finish running: check-ask %v %v, want [finish]", ids, err)
	}
}
