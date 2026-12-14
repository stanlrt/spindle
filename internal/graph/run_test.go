package graph

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/chart"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

func TestRunChartValid(t *testing.T) {
	if errs := chart.Validate(RunChart); len(errs) > 0 {
		t.Fatalf("Validate: %v", errors.Join(errs...))
	}
	var regions []string
	for _, st := range RunChart.States {
		if st.Parent == runRoot {
			regions = append(regions, st.ID)
		}
	}
	if want := []string{stateMain, statePlan, statePlanfile, statePlancommit, stateLiveness}; !slices.Equal(regions, want) {
		t.Errorf("regions = %v, want %v", regions, want)
	}
	// S17.1: plan-adopted is ignored outside main, emitted wherever no row
	// handles it.
	if !slices.Contains(RunChart.Ignored[statePlanUnrev], EvPlanAdopted) || !slices.Contains(RunChart.Ignored[statePlanUnrev], EvEmitted) {
		t.Errorf("plan.unreviewed ignored = %v", RunChart.Ignored[statePlanUnrev])
	}
	if slices.Contains(RunChart.Ignored[stateLivenessOK], EvEmitted) {
		t.Errorf("liveness.ok has an emitted row but ignores it")
	}
	if slices.Contains(RunChart.Ignored[stateMainExecuting], EvPlanAdopted) {
		t.Errorf("main.executing must not ignore plan-adopted")
	}
}

func TestRunChartD2Golden(t *testing.T) {
	got := RunChartD2()
	if !strings.HasPrefix(got, "vars: {d2-config: {layout-engine: tala; pad: 10}}\n") {
		t.Errorf("D2 header = %q", strings.SplitN(got, "\n", 2)[0])
	}
	// Every edge path starts at the root, and the only top-level container
	// is run: no region is drawn a second time outside it.
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, " -> ") {
			src, dst, _ := strings.Cut(strings.SplitN(l, ": \"", 2)[0], " -> ")
			if !strings.HasPrefix(src, `"run".`) || !strings.HasPrefix(dst, `"run".`) {
				t.Errorf("edge outside run: %s", l)
			}
		} else if strings.HasPrefix(l, `"`) && l != `"run": {` {
			t.Errorf("top-level node outside run: %s", l)
		}
	}
	const golden = "../../docs/diagrams/run-chart.d2"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("run-chart.d2 differs; run go test ./internal/graph/ -update")
	}
}

// chartRunInput is a run with no records: the plan of planBase (leaves 1 and
// 2) in plan mode, or leaf 1 alone in quick mode, with backend code changed
// so final/refactor and both gates run.
func chartRunInput(mode string) Input {
	p := planBase()
	if mode == "quick" {
		p = mkPlan(leaf("1", "a/x.go"))
	}
	in := mainInput()
	in.Plan = p
	in.Run.Mode = mode
	in.JobStale = map[string]bool{}
	in.BranchClasses = map[string][]string{"backend": {"a/x.go"}}
	return in
}

// pathPass is one expected pass: the main leaf, the phase and the sorted
// Ready ids.
type pathPass struct {
	main  string
	phase RunPhase
	ready []string
}

// outcome is how a driver finishes a ready step: its status, the findings
// of its report, the chosen answer action.
type outcome struct {
	status   model.Status
	findings []report.Finding
	action   string
}

// pathDriver runs decideChart pass after pass and finishes every ready step:
// with the next scripted outcome of its id, else the default status of its
// kind. before mutates the input ahead of a pass.
type pathDriver struct {
	t      *testing.T
	in     Input
	min    int
	script map[string][]outcome
	before map[int]func(*Input)
}

func defaultStatus(a Action) model.Status {
	switch a.Step.Kind {
	case model.StepKindAuto:
		return model.StatusDone
	case model.StepKindCommand:
		return model.StatusPass
	case model.StepKindHuman:
		return model.StatusAnswered
	case model.StepKindFinish:
		return model.StatusMerged
	case model.StepKindAgent, model.StepKindControl:
	}
	byRole := map[model.Role]model.Status{model.RoleImplementer: model.StatusDone, model.RoleFixer: model.StatusDone,
		model.RoleController: model.StatusReplanned, model.RolePlanConsultant: model.StatusGuidance}
	if st, ok := byRole[a.Step.Role]; ok {
		return st
	}
	return model.StatusPass
}

// finish records the outcome of a and applies it.
func (d *pathDriver) finish(a Action) {
	o := outcome{status: defaultStatus(a)}
	if q := d.script[a.Step.ID]; len(q) > 0 {
		o, d.script[a.Step.ID] = q[0], q[1:]
	}
	d.min++
	r := rec(a.Step.ID, o.status, d.min)
	r.Kind, r.Role, r.Task, r.Inputs, r.Attempt = a.Step.Kind, a.Step.Role, a.Step.Task, a.Inputs, 1
	r.Actions, r.Action = a.Step.Actions, o.action
	var rep *report.Report
	if a.Step.Kind == model.StepKindAgent {
		r.Report = fmt.Sprintf("/r/%s-%d.md", strings.ReplaceAll(a.Step.ID, "/", "_"), d.min)
		rep = &report.Report{Status: o.status, Findings: o.findings}
	}
	var files []string
	if t := adoptedTask(d.in.Plan, a.Step.Task); t != nil {
		files = t.Files
	}
	d.in.Run.Steps[r.ID] = r
	Apply(d.in.Run, r, rep, d.in.Cfg, files)
}

// run drives the passes and compares each with want; the pass after the last
// want must be Done.
func (d *pathDriver) run(want []pathPass) {
	d.t.Helper()
	for i := 0; ; i++ {
		if f := d.before[i]; f != nil {
			f(&d.in)
		}
		got := decideChart(d.in)
		if i >= len(want) {
			if !got.Done || got.Phase != RunFinished || got.Progress.Done != got.Progress.Total {
				d.t.Fatalf("pass %d: not done; phase %s ready %v waiting %v progress %+v", i, got.Phase, ids(got.Ready), got.Waiting, got.Progress)
			}
			return
		}
		w := want[i]
		if g := mainLeaf(d.in.Run.Chart); g != w.main || got.Phase != w.phase || !slices.Equal(ids(got.Ready), w.ready) {
			d.t.Fatalf("pass %d: main %s phase %s ready %v; want main %s phase %s ready %v; waiting %v",
				i, g, got.Phase, ids(got.Ready), w.main, w.phase, w.ready, got.Waiting)
		}
		d.finishAll(got)
	}
}

// finishAll finishes every ready step of got.
func (d *pathDriver) finishAll(got Decision) {
	for _, a := range got.Ready {
		d.finish(a)
	}
}

// advance runs n passes, finishing every ready step, and returns the last
// decision.
func (d *pathDriver) advance(n int) Decision {
	var got Decision
	for range n {
		got = decideChart(d.in)
		d.finishAll(got)
	}
	return got
}

// mainLeaf returns the active main leaf of a stored chart.
func mainLeaf(cs *state.ChartState) string {
	if cs == nil {
		return ""
	}
	for _, s := range cs.Config {
		if strings.HasPrefix(s, stateMain+".") {
			return s
		}
	}
	return ""
}

func important(id string) []report.Finding {
	return []report.Finding{{ID: id, Severity: report.SeverityImportant, Path: "a/x.go", Summary: "finding " + id}}
}

// The expected passes of the two path tests were copied from the old
// Decide's output on the same records when this leaf was written.
func TestDecideChartPlanPath(t *testing.T) {
	findingsOn(t)
	d := &pathDriver{t: t, in: chartRunInput("plan"),
		script: map[string][]outcome{
			FinalReviewStep:  {{status: model.StatusFail, findings: important("f1")}},
			GateStep("lint"): {{status: model.StatusFail}},
		},
		before: map[int]func(*Input){
			15: func(in *Input) { in.DirtyPaths = []string{"x.go"} },
			16: func(in *Input) { in.DirtyPaths = nil },
		},
	}
	d.run([]pathPass{
		{stateMainPlanningChecking, RunPlanning, []string{"size-check"}},
		{stateMainPlanningReviewing, RunPlanning, []string{"plan-review"}},
		{stateMainPlanningScheduling, RunPlanning, []string{"batches"}},
		{stateMainExecuting, RunTasks, []string{"task-1/implement", "task-2/implement"}},
		{stateMainExecuting, RunTasks, []string{"task-1/code-check", "task-2/code-check"}},
		{stateMainExecuting, RunTasks, []string{"task-1/review", "task-2/review"}},
		{stateMainExecuting, RunTasks, []string{"task-1/commit", "task-2/commit"}},
		{stateMainFinalReviewing, RunFinal, []string{"final/refactor", "final/review"}},
		{stateMainFinalFixing, RunFinal, []string{"final/fix-1"}},
		{stateMainFinalReviewing, RunFinal, []string{"final/review"}},
		{stateMainFinalCommitting, RunGates, []string{"final/commit-1"}},
		{stateMainGates, RunGates, []string{"gate/lint", "gate/unit"}},
		{stateMainFinalFixing, RunGates, []string{"final/fix-2"}},
		{stateMainFinalCommitting, RunGates, []string{"final/commit-2"}},
		{stateMainGates, RunGates, []string{"gate/lint"}},
		{stateMainFinishingDirty, RunFinishing, []string{"human/stuck"}},
		{stateMainFinishingReady, RunFinishing, []string{"finish"}},
	})
}

func TestDecideChartQuickPath(t *testing.T) {
	findingsOn(t)
	d := &pathDriver{t: t, in: chartRunInput("quick"),
		script: map[string][]outcome{
			FinalRefactorStep: {{status: model.StatusFail, findings: important("f1")}, {status: model.StatusFail, findings: important("f2")}},
			FinalFixStep("1"): {{status: model.StatusBlockedReasoning}},
			HumanFixWavesStep: {{status: model.StatusAnswered, action: ActionWave}},
		},
	}
	d.run([]pathPass{
		{stateMainPlanningChecking, RunPlanning, []string{"size-check"}},
		{stateMainPlanningReviewing, RunPlanning, []string{"plan-review"}},
		{stateMainPlanningScheduling, RunPlanning, []string{"batches"}},
		{stateMainExecuting, RunTasks, []string{"task-1/implement"}},
		{stateMainExecuting, RunTasks, []string{"task-1/code-check"}},
		{stateMainExecuting, RunTasks, []string{"task-1/review"}},
		{stateMainExecuting, RunTasks, []string{"task-1/commit"}},
		{stateMainFinalReviewing, RunFinal, []string{"final/refactor"}},
		{stateMainFinalFixing, RunFinal, []string{"final/fix-1"}},
		{stateMainFinalEscalated, RunFinal, []string{"human/fix-waves"}},
		{stateMainFinalFixing, RunFinal, []string{"final/fix-1"}},
		{stateMainFinalReviewing, RunFinal, []string{"final/refactor"}},
		{stateMainFinalFixing, RunFinal, []string{"final/fix-2"}},
		{stateMainFinalReviewing, RunFinal, []string{"final/refactor"}},
		{stateMainFinalCommitting, RunGates, []string{"final/commit-2"}},
		{stateMainGates, RunGates, []string{"gate/lint", "gate/unit"}},
		{stateMainFinishingReady, RunFinishing, []string{"finish"}},
	})
}

// phaseLines returns the phase ledger texts of effects.
func phaseLines(effects []RunEffect) []string {
	var out []string
	for _, e := range effects {
		if e.Kind == RunEffectLedger && e.Event.Kind == state.KindPhase {
			out = append(out, e.Event.Text)
		}
	}
	return out
}

func TestDecideChartSettlesWithoutEvents(t *testing.T) {
	// The chart is stored in planning.checking and the done size-check is
	// already seen: no fact event fires, and the settles alone move main to
	// planning.reviewing and plan to reviewing.agent.
	in := chartRunInput("plan")
	put(&in, rec(stepSizeCheck, model.StatusDone, 1))
	d := &pathDriver{t: t, in: in}
	d.in.Run.Chart = &state.ChartState{
		Config: []string{stateLivenessOK, stateMainPlanningChecking, statePlanUnrev, statePlancommitOK, statePlanfileValid},
		Seen:   state.ChartSeen{Done: map[string]time.Time{stepSizeCheck: at(1)}},
	}
	if evs, _ := FactEvents(d.in, d.in.Run.Chart.Seen); len(evs) != 0 {
		t.Fatalf("fact events = %v, want none", evNames(evs))
	}
	got := decideChart(d.in)
	if !chart.In(d.in.Run.Chart.Config, stateMainPlanningReviewing) || !chart.In(d.in.Run.Chart.Config, statePlanAgent) {
		t.Fatalf("config = %v", d.in.Run.Chart.Config)
	}
	if !slices.Equal(ids(got.Ready), []string{PlanReviewStep}) || got.Phase != RunPlanning {
		t.Fatalf("ready %v phase %s", ids(got.Ready), got.Phase)
	}
	if d.in.Run.Chart.Review.Episode != 1 {
		t.Errorf("review episode = %d, want 1", d.in.Run.Chart.Review.Episode)
	}
}

func TestDecideChartDoneShortCircuit(t *testing.T) {
	t.Run("finished run", func(t *testing.T) {
		in := chartRunInput("plan")
		now := at(5)
		in.Run.Finished = &now
		got := decideChart(in)
		if !got.Done || got.Phase != RunFinished || got.Progress.Total == 0 || got.Progress.Done != got.Progress.Total {
			t.Fatalf("decision = %+v", got)
		}
		if in.Run.Chart != nil {
			t.Errorf("the chart ran: %+v", in.Run.Chart)
		}
	})
	t.Run("main.finished", func(t *testing.T) {
		in := chartRunInput("plan")
		cfg := []string{stateLivenessDone, stateMainFinished, statePlanDone, statePlancommitDone, statePlanfileDone}
		in.Run.Chart = &state.ChartState{Config: slices.Clone(cfg)}
		got := decideChart(in)
		if !got.Done || got.Phase != RunFinished || got.Progress.Done != got.Progress.Total || len(got.Effects) != 0 {
			t.Fatalf("decision = %+v", got)
		}
		if !slices.Equal(in.Run.Chart.Config, cfg) {
			t.Errorf("config = %v", in.Run.Chart.Config)
		}
		if d := ChartPass(in); !d.Done || len(d.Effects) != 0 {
			t.Errorf("ChartPass = %+v", d)
		}
	})
	t.Run("plan errors", func(t *testing.T) {
		in := chartRunInput("plan")
		in.PlanErrors = []error{errors.New("bad plan")}
		got := decideChart(in)
		if !slices.Equal(ids(got.Ready), []string{HumanPlanErrorsStep}) || got.Phase != RunPlanning || in.Run.Chart != nil {
			t.Fatalf("ready %v phase %s chart %v", ids(got.Ready), got.Phase, in.Run.Chart)
		}
	})
	t.Run("missing plan", func(t *testing.T) {
		in := chartRunInput("plan")
		in.Plan = nil
		got := decideChart(in)
		if !slices.Equal(ids(got.Ready), []string{HumanStuckStep}) || got.Phase != RunPlanning || in.Run.Chart != nil {
			t.Fatalf("ready %v phase %s chart %v", ids(got.Ready), got.Phase, in.Run.Chart)
		}
	})
}

func TestDecideChartUndispatched(t *testing.T) {
	d := &pathDriver{t: t, in: chartRunInput("plan")}
	d.advance(3) // size-check, plan-review, batches
	mark := func(r *state.StepRecord, f func(r *state.StepRecord)) *state.StepRecord { f(r); return r }
	disp := at(50)
	run1 := mark(running(TaskStep("1", "implement"), model.StepKindAgent), func(r *state.StepRecord) { r.Role = model.RoleImplementer })
	run2 := mark(running(TaskStep("2", "implement"), model.StepKindAgent), func(r *state.StepRecord) { r.Role = model.RoleImplementer })
	replan := mark(running(TaskStep("1", "replan"), model.StepKindAgent), func(r *state.StepRecord) { r.Role = model.RoleController })
	resumed := mark(running(TaskFixStep("2", 1), model.StepKindAgent), func(r *state.StepRecord) { r.Role = model.RoleFixer; r.Resume = "abc" })
	put(&d.in, run1, run2, replan, resumed)

	if got := decideChart(d.in); got.Undispatched != nil {
		t.Fatalf("no dispatch fact in the run: Undispatched = %v, want none", got.Undispatched)
	}
	run2.Dispatched = &disp
	if got := decideChart(d.in); !slices.Equal(got.Undispatched, []string{TaskStep("1", "implement")}) {
		t.Fatalf("Undispatched = %v", got.Undispatched)
	}
}

func TestDecideChartIdempotent(t *testing.T) {
	d := &pathDriver{t: t, in: chartRunInput("plan")}
	d.advance(3) // size-check, plan-review, batches: the next pass enters executing
	first := decideChart(d.in)
	cfg := slices.Clone(d.in.Run.Chart.Config)
	seen := d.in.Run.Chart.Seen.Done
	if want := []string{"exit " + stateMainPlanning, "enter " + stateMainExecuting}; !slices.Equal(phaseLines(first.Effects), want) {
		t.Fatalf("first pass phase lines = %v, want %v", phaseLines(first.Effects), want)
	}
	second := decideChart(d.in)
	if !slices.Equal(ids(second.Ready), ids(first.Ready)) || second.Phase != first.Phase {
		t.Fatalf("second ready %v phase %s; first %v %s", ids(second.Ready), second.Phase, ids(first.Ready), first.Phase)
	}
	if !slices.Equal(d.in.Run.Chart.Config, cfg) || len(d.in.Run.Chart.Seen.Done) != len(seen) {
		t.Fatalf("config %v seen %v; want %v %v", d.in.Run.Chart.Config, d.in.Run.Chart.Seen.Done, cfg, seen)
	}
	if len(second.Effects) != 0 {
		t.Errorf("second pass effects = %+v, want none", second.Effects)
	}
}

func TestDecideChartKernelError(t *testing.T) {
	in := chartRunInput("plan")
	bad := &state.ChartState{Config: []string{"main.bogus"}}
	in.Run.Chart = bad
	got := decideChart(in)
	if !slices.Equal(ids(got.Ready), []string{HumanStuckStep}) || len(got.Effects) != 0 {
		t.Fatalf("ready %v effects %v", ids(got.Ready), got.Effects)
	}
	if r := got.Ready[0].Step.Reason; !strings.Contains(r, "the run chart failed: chart: configuration has unknown state main.bogus") {
		t.Errorf("reason = %q", r)
	}
	if !slices.Equal(in.Run.Chart.Config, []string{"main.bogus"}) {
		t.Errorf("chart not restored: %v", in.Run.Chart.Config)
	}
}

func TestDecideChartKernelErrorAfterActivities(t *testing.T) {
	// The pending-leaf activity dispatches the leaf (its item phase moves)
	// and then raises plan-adopted 70 times: main.executing's internal row
	// fires on each, so the settle after the activities passes the 64
	// microstep bound. The failed pass must leave the run as it was.
	prev := itemActivities[PhasePending]
	itemActivities[PhasePending] = func(c *runCtx, id model.TaskID, tk *plan.Task) {
		prev(c, id, tk)
		for range 70 {
			c.raise(RunEvent{Name: EvPlanAdopted})
		}
	}
	t.Cleanup(func() { itemActivities[PhasePending] = prev })

	d := &pathDriver{t: t, in: chartRunInput("plan")}
	d.advance(2) // size-check, plan-review
	d.finish(Action{Step: model.Step{ID: stepBatches, Kind: model.StepKindAuto}})
	before := snapshot(d.in.Run)

	got := decideChart(d.in)
	if !slices.Equal(ids(got.Ready), []string{HumanStuckStep}) || len(got.Effects) != 0 {
		t.Fatalf("ready %v effects %v", ids(got.Ready), got.Effects)
	}
	if r := got.Ready[0].Step.Reason; !strings.Contains(r, "more than 64 microsteps") {
		t.Errorf("reason = %q", r)
	}
	if !reflect.DeepEqual(snapshot(d.in.Run), before) {
		t.Errorf("run state not restored: chart %+v items %+v", d.in.Run.Chart, d.in.Run.Items)
	}
	for _, id := range []model.TaskID{"1", "2"} {
		if it := d.in.Run.Items[id]; it != nil && it.Phase != "" {
			t.Errorf("item %s phase = %q, want none", id, it.Phase)
		}
	}
}

func TestChartPassNoActivities(t *testing.T) {
	d := &pathDriver{t: t, in: chartRunInput("plan")}
	d.advance(2) // size-check, plan-review
	d.finish(Action{Step: model.Step{ID: stepBatches, Kind: model.StepKindAuto}})

	got := ChartPass(d.in)
	if len(got.Ready) != 0 || len(got.Waiting) != 0 || got.Done {
		t.Fatalf("ChartPass ready %v waiting %v done %v", ids(got.Ready), got.Waiting, got.Done)
	}
	cs := d.in.Run.Chart
	if !chart.In(cs.Config, stateMainExecuting) || !chart.In(cs.Config, stateLivenessOK) {
		t.Fatalf("config = %v", cs.Config)
	}
	if _, ok := cs.Seen.Done[stepBatches]; !ok {
		t.Errorf("batches not seen: %v", cs.Seen.Done)
	}
	if want := []string{"exit " + stateMainPlanning, "enter " + stateMainExecuting}; !slices.Equal(phaseLines(got.Effects), want) {
		t.Errorf("phase lines = %v, want %v", phaseLines(got.Effects), want)
	}
	// No item activity ran: the leaves were not dispatched.
	for _, id := range []model.TaskID{"1", "2"} {
		if it := d.in.Run.Items[id]; it != nil && it.Phase != "" {
			t.Errorf("item %s phase = %q, want none", id, it.Phase)
		}
	}
	// The next decideChart reacts to nothing twice and runs the activities.
	next := decideChart(d.in)
	if len(phaseLines(next.Effects)) != 0 {
		t.Errorf("decideChart repeated the rows: %v", phaseLines(next.Effects))
	}
	if !slices.Equal(ids(next.Ready), []string{"task-1/implement", "task-2/implement"}) {
		t.Errorf("ready = %v", ids(next.Ready))
	}
}
