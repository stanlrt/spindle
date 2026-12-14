package graph

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func testCfg() *config.Config {
	ladder := []string{"advisor", "mid", "strong"}
	return &config.Config{
		Harness: "claude-code",
		Harnesses: map[string]config.HarnessEntry{"claude-code": {Tiers: map[string]config.TierModel{
			"fast":   {Model: "haiku"},
			"mid":    {Model: "sonnet"},
			"strong": {Model: "opus"},
		}}},
		Roles: map[string]config.RoleChoice{
			"implementer":       {Tier: "fast", EscalateTo: ladder},
			"fixer":             {Tier: "fast", EscalateTo: ladder},
			"plan_reviewer":     {Tier: "strong"},
			"task_reviewer":     {Tier: "strong"},
			"final_reviewer":    {Tier: "strong"},
			"refactor_reviewer": {Tier: "strong"},
			"plan_consultant":   {Tier: "strong"},
		},
		Thresholds: config.Thresholds{MaxFixRounds: 5, MaxFixWaves: 3, MaxContextRounds: 2},
		Deadlines:  config.Deadlines{AgentMinutes: 30, JobMinutes: 20, QueueMinutes: 30},
		Gates: map[string][]config.Gate{
			"always":  {{Name: "lint", Cmd: "make lint"}},
			"backend": {{Name: "unit", Cmd: "go test ./..."}},
		},
	}
}

func leaf(id string, files ...string) *plan.Task {
	return &plan.Task{ID: model.TaskID(id), Files: files, Test: "go test ./" + id + "/"}
}

func mkPlan(tasks ...*plan.Task) *plan.Plan {
	p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{}}
	for _, t := range tasks {
		p.Tasks[t.ID] = t
		p.Order = append(p.Order, t.ID)
	}
	return p
}

// rec builds a finished record that ended min minutes after t0.
func rec(id string, status model.Status, min int) *state.StepRecord {
	r := &state.StepRecord{ID: id, State: "done", Status: status, Ended: at(min)}
	if rest, ok := strings.CutPrefix(id, "task-"); ok {
		r.Task = model.TaskID(strings.SplitN(rest, "/", 2)[0])
	}
	return r
}

func running(id string, kind model.StepKind) *state.StepRecord {
	r := rec(id, "", 0)
	r.State = "running"
	r.Kind = kind
	r.Ended = time.Time{}
	return r
}

// baseInput is a one-leaf plan-mode run past size check, plan review and
// batches, with time at t0+120.
func baseInput() Input {
	run := &state.RunState{
		ID: "r", Mode: "plan", PlanReviews: 1,
		Steps:   map[string]*state.StepRecord{},
		Items:   map[model.TaskID]*state.ItemState{},
		Batches: [][]model.TaskID{{"1"}},
	}
	in := Input{
		Run: run, Plan: mkPlan(leaf("1", "a.go")), Cfg: testCfg(), Now: at(120),
		Stale: map[string]bool{}, JobAlive: map[string]bool{}, JobStale: map[string]bool{},
		JobState: map[string]string{}, InfraExits: map[string]int{},
	}
	put(&in, rec("size-check", model.StatusDone, 0), rec("plan-review", model.StatusPass, 1), rec("batches", model.StatusDone, 2))
	return in
}

// put stores records by hand. It clears the run's chart, so the next Decide
// recovers it from the records (S17.10, D29); Findings and Waves stay.
func put(in *Input, recs ...*state.StepRecord) {
	for _, r := range recs {
		in.Run.Steps[r.ID] = r
	}
	in.Run.Chart = nil
}

// setItem stores an item state by hand and clears the run's chart, as put.
func setItem(in *Input, id string, it state.ItemState) {
	in.Run.Items[model.TaskID(id)] = &it
	in.Run.Chart = nil
}

func ids(as []Action) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Step.ID)
	}
	slices.Sort(out)
	return out
}

func find(t *testing.T, d Decision, id string) Action {
	t.Helper()
	for _, a := range d.Ready {
		if a.Step.ID == id {
			return a
		}
	}
	t.Fatalf("step %s not ready; ready = %v waiting = %v", id, ids(d.Ready), d.Waiting)
	return Action{}
}

// finalInput is a one-leaf run whose leaf is committed: the final stage.
func finalInput() Input {
	in := baseInput()
	setItem(&in, "1", state.ItemState{Committed: true})
	put(&in, rec("task-1/commit", model.StatusDone, 10))
	in.BranchClasses = map[string][]string{"backend": {"a.go"}}
	return in
}

func allPass(in *Input, min int, stepIDs ...string) {
	for _, id := range stepIDs {
		put(in, rec(id, model.StatusPass, min))
	}
}

func jobAt(id, step string) jobs.Job {
	return jobs.Job{ID: id, Step: step, Log: "/jobs/" + id + ".log", Started: at(100)}
}
