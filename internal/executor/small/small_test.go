package small

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

func sampleAssignment(worktree string) executor.Assignment {
	return executor.Assignment{
		Task: task.Task{
			ID:      "export-csv",
			Title:   "Export reports as CSV",
			Needs:   []string{"report-model"},
			Touches: []string{"internal/report/**"},
			Profile: "small-local",
			Accept: []task.Accept{
				{Rule: "An export read back gives the same rows", Check: "$SPINDLE_CHECKS/roundtrip.sh"},
				{Rule: "The columns match the spec", Question: "Which test proves the column order?", Deliverable: true},
			},
		},
		TaskDir:  "docs/spindle/tasks/export-csv",
		Worktree: worktree,
		Branch:   "spindle/export-csv",
		Trunk:    "origin/main",
		Base:     "0123456789abcdef0123456789abcdef01234567",
		Attempt:  2,
		Inputs:   []executor.Input{{Task: "report-model", Interface: "report.Rows(ctx) ([]Row, error)"}},
		Messages: []string{"Use a semicolon as the separator."},
	}
}

func TestPreparePromptAndLaunch(t *testing.T) {
	a := sampleAssignment("/work/repo.spindle/export-csv")
	e := New(Options{
		Profile:          "small-local",
		Model:            "local-model-tag",
		Permission:       "auto",
		CommandLimit:     15 * time.Minute,
		MaxSplitDepth:    1,
		MinSliceLines:    350,
		SafeCeilingLines: 600,
		PlannerProfile:   "strong-planner",
		ReviewerProfile:  "strong-reviewer",
	})

	l, err := e.Prepare(a)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if l.Name != "export-csv-2" || l.Dir != a.Worktree || l.Model != "local-model-tag" || l.Permission != "auto" {
		t.Errorf("unexpected launch metadata: %+v", l)
	}
	if !strings.HasSuffix(l.Prompt, "\n") {
		t.Errorf("prompt missing trailing newline")
	}
	if name := testutil.BannedNames.FindString(l.Prompt); name != "" {
		t.Errorf("prompt contains banned product/model name %q", name)
	}
	for _, want := range []string{
		"docs/spindle/tasks/export-csv/spec.md",
		"docs/spindle/tasks/export-csv/task.toml",
		"spindle start <plan.md>",
		"spindle next",
		"spindle done",
		"spindle gate run",
		"Review after each batch",
		"Safe diff ceiling: 600 lines.",
		"Maximum sub-split depth: 1",
		"Minimum useful slice size: 350 lines",
		`stronger planner profile "strong-planner"`,
		`stronger reviewer profile "strong-reviewer"`,
		"login, payments, migrations, gates",
		"report.Rows(ctx) ([]Row, error)",
		"Use a semicolon as the separator.",
		"stopped after 15 minutes",
	} {
		if !strings.Contains(l.Prompt, want) {
			t.Errorf("prompt missing expected text %q", want)
		}
	}
}

func TestPrepareWithoutStrongerReviewerOrPlanner(t *testing.T) {
	a := sampleAssignment("/work/repo.spindle/export-csv")
	e := New(Options{Profile: "small-local"})
	l, err := e.Prepare(a)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if name := testutil.BannedNames.FindString(l.Prompt); name != "" {
		t.Errorf("prompt contains banned product/model name %q", name)
	}
	for _, want := range []string{
		"spindle start <plan.md>",
		"No stronger planner profile is configured. Do not sub-split",
		"No stronger end reviewer profile is configured. Never review your own work at the end",
	} {
		if !strings.Contains(l.Prompt, want) {
			t.Errorf("prompt missing expected guardrail %q", want)
		}
	}
	if strings.Contains(l.Prompt, "Safe diff ceiling:") {
		t.Errorf("prompt unexpectedly rendered safe ceiling when SafeCeilingLines == 0")
	}
}

func TestPrepareWithDisableSplitHasNoContradictoryPlannerGuidance(t *testing.T) {
	a := sampleAssignment("/work/repo.spindle/export-csv")
	e := New(Options{
		Profile:          "small-local",
		DisableSplit:     true,
		SafeCeilingLines: 450,
		PlannerProfile:   "strong-planner",
	})
	l, err := e.Prepare(a)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	for _, want := range []string{
		"Safe diff ceiling: 450 lines.",
		"JIT sub-splitting is disabled (max_split_depth = 0).",
	} {
		if !strings.Contains(l.Prompt, want) {
			t.Errorf("prompt missing expected text %q", want)
		}
	}
	for _, forbidden := range []string{
		"Minimum useful slice size:",
		"Sub-splitting must be planned by",
	} {
		if strings.Contains(l.Prompt, forbidden) {
			t.Errorf("prompt contains contradictory split text %q when DisableSplit is true", forbidden)
		}
	}
}

func TestPrepareReportFormFitsParser(t *testing.T) {
	a := sampleAssignment("/work/repo.spindle/export-csv")
	l, err := New(Options{Profile: "small-local"}).Prepare(a)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	_, rest, _ := strings.Cut(l.Prompt, "```toml\n")
	form, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		t.Fatal("prompt has no toml report form")
	}
	var rules []string
	for _, ac := range a.Task.Accept {
		rules = append(rules, ac.Rule)
	}
	if _, problems := task.ParseReport("report.toml", []byte(form), rules); len(problems) != 3+len(rules) {
		t.Errorf("empty form problems = %q, want %d", problems, 3+len(rules))
	}
	filled := strings.ReplaceAll(form, `= ""`, `= "None"`)
	if _, problems := task.ParseReport("report.toml", []byte(filled), rules); len(problems) != 0 {
		t.Errorf("filled form problems = %q:\n%s", problems, filled)
	}
}

func TestPrepareRefusesUnsafeConfigurations(t *testing.T) {
	t.Run("stub task refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		a.Task.Stub = true
		if _, err := New(Options{Profile: "small-local"}).Prepare(a); err == nil {
			t.Error("expected error for stub task")
		}
	})

	t.Run("max split depth > 1 refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		if _, err := New(Options{Profile: "small-local", MaxSplitDepth: 2}).Prepare(a); err == nil {
			t.Error("expected error for MaxSplitDepth > 1")
		}
	})

	t.Run("self-review against task profile refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		a.Task.Profile = "small-local"
		if _, err := New(Options{ReviewerProfile: "small-local"}).Prepare(a); err == nil || !strings.Contains(err.Error(), "never review itself") {
			t.Errorf("expected self-review refusal, got %v", err)
		}
	})

	t.Run("self-review against options profile refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		a.Task.Profile = ""
		if _, err := New(Options{Profile: "small-local", ReviewerProfile: "SMALL-LOCAL"}).Prepare(a); err == nil || !strings.Contains(err.Error(), "never review itself") {
			t.Errorf("expected self-review refusal, got %v", err)
		}
	})

	t.Run("reviewer set with empty options and task profile refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		a.Task.Profile = ""
		if _, err := New(Options{ReviewerProfile: "strong-reviewer"}).Prepare(a); err == nil || !strings.Contains(err.Error(), "worker profile is empty") {
			t.Errorf("expected empty-worker-profile refusal, got %v", err)
		}
	})

	t.Run("planner set with empty options and task profile refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		a.Task.Profile = ""
		if _, err := New(Options{PlannerProfile: "strong-planner"}).Prepare(a); err == nil || !strings.Contains(err.Error(), "worker profile is empty") {
			t.Errorf("expected empty-worker-profile refusal, got %v", err)
		}
	})

	t.Run("self-planning refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		if _, err := New(Options{Profile: "small-local", PlannerProfile: "small-local"}).Prepare(a); err == nil || !strings.Contains(err.Error(), "planner profile") {
			t.Errorf("expected self-planning refusal, got %v", err)
		}
	})

	t.Run("negative command limit refused", func(t *testing.T) {
		a := sampleAssignment("/work/repo.spindle/export-csv")
		if _, err := New(Options{Profile: "small-local", CommandLimit: -time.Second}).Prepare(a); err == nil {
			t.Error("expected error for negative command limit")
		}
	})
}

func initWorktree(t *testing.T) (dir, headTree string) {
	t.Helper()
	dir = testutil.NewRepo(t)
	testutil.WriteFile(t, filepath.Join(dir, "main.txt"), "v1\n")
	testutil.CommitAll(t, dir, "initial")
	return dir, currentHeadTree(t, dir)
}

func currentHeadTree(t *testing.T, dir string) string {
	t.Helper()
	repo, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := repo.HeadTree(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func completedRunState(id, tree string, base time.Time) *state.RunState {
	fin := base.Add(10 * time.Minute)
	return &state.RunState{
		ID:       id,
		Mode:     "plan",
		Created:  base,
		Finished: &fin,
		Outcome:  string(model.StatusMerged),
		Batches:  [][]model.TaskID{{"1", "2"}},
		Items: map[model.TaskID]*state.ItemState{
			"1": {Committed: true, CommitSHA: "aaa"},
			"2": {Committed: true, CommitSHA: "bbb"},
		},
		Steps: map[string]*state.StepRecord{
			"task-1/implement": {
				ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
				Task: "1", State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(1 * time.Minute), Ended: base.Add(2 * time.Minute),
			},
			"task-2/implement": {
				ID: "task-2/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
				Task: "2", State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(2 * time.Minute), Ended: base.Add(3 * time.Minute),
			},
			"batch-1/review": {
				ID: "batch-1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
				State: state.StepDone, Status: model.StatusPass,
				Tree: tree, Started: base.Add(4 * time.Minute), Ended: base.Add(5 * time.Minute),
			},
			"task-1/commit": {
				ID: "task-1/commit", Kind: model.StepKindAuto, Task: "1",
				State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(5 * time.Minute), Ended: base.Add(5*time.Minute + 10*time.Second),
			},
			"task-2/commit": {
				ID: "task-2/commit", Kind: model.StepKindAuto, Task: "2",
				State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(5*time.Minute + 15*time.Second), Ended: base.Add(5*time.Minute + 25*time.Second),
			},
			"finish": {
				ID: "finish", Kind: model.StepKindFinish,
				State: state.StepDone, Status: model.StatusMerged,
				Started: base.Add(9 * time.Minute), Ended: fin,
			},
		},
	}
}

func writeRun(t *testing.T, dir string, rs *state.RunState) *state.Store {
	t.Helper()
	store, err := state.NewRun(dir, rs)
	if err != nil {
		t.Fatalf("NewRun: %v", err)
	}
	return store
}

func TestMayFinishCompletedRunPasses(t *testing.T) {
	dir, tree := initWorktree(t)
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	writeRun(t, dir, completedRunState("run-ok", tree, base))

	e := New(Options{Profile: "small-local"})
	if err := e.MayFinish(sampleAssignment(dir)); err != nil {
		t.Fatalf("MayFinish failed on completed run: %v", err)
	}
}

func TestMayFinishPerTaskReviewsWithPostReviewCommitPass(t *testing.T) {
	dir, tree := initWorktree(t)
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	fin := base.Add(10 * time.Minute)
	rs := &state.RunState{
		ID:       "run-pertask",
		Mode:     "plan",
		Created:  base,
		Finished: &fin,
		Outcome:  string(model.StatusMerged),
		Batches:  [][]model.TaskID{{"1"}},
		Items: map[model.TaskID]*state.ItemState{
			"1": {Committed: true, CommitSHA: "aaa"},
		},
		Steps: map[string]*state.StepRecord{
			"task-1/implement": {
				ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
				Task: "1", State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(1 * time.Minute), Ended: base.Add(2 * time.Minute),
			},
			"task-1/review": {
				ID: "task-1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
				Task: "1", State: state.StepDone, Status: model.StatusPass,
				Tree: tree, Started: base.Add(2 * time.Minute), Ended: base.Add(3 * time.Minute),
			},
			// In the real old engine, task-1/commit always runs AFTER task-1/review.
			"task-1/commit": {
				ID: "task-1/commit", Kind: model.StepKindAuto, Task: "1",
				State: state.StepDone, Status: model.StatusDone,
				Started: base.Add(3 * time.Minute), Ended: base.Add(4 * time.Minute),
			},
			"finish": {
				ID: "finish", Kind: model.StepKindFinish,
				State: state.StepDone, Status: model.StatusMerged,
				Started: base.Add(9 * time.Minute), Ended: fin,
			},
		},
	}
	writeRun(t, dir, rs)

	if err := New(Options{Profile: "small-local"}).MayFinish(sampleAssignment(dir)); err != nil {
		t.Fatalf("MayFinish falsely rejected post-review task commit: %v", err)
	}
}

func TestMayFinishCompletedRunWithDroppedOrphanItemPasses(t *testing.T) {
	dir, tree := initWorktree(t)
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	rs := completedRunState("run-dropped-orphan", tree, base)
	// Dropped task remains in rs.Items with Committed: false and cleared BaseTree/Kept
	// after releaseOrphans retired its work.
	rs.Items["dropped-leaf"] = &state.ItemState{Committed: false, BaseTree: ""}
	writeRun(t, dir, rs)

	if err := New(Options{Profile: "small-local"}).MayFinish(sampleAssignment(dir)); err != nil {
		t.Fatalf("MayFinish falsely refused completed run with dropped orphan item: %v", err)
	}
}

func TestMayFinishMultiBatchCompletedRunPasses(t *testing.T) {
	dir, tree1 := initWorktree(t)
	testutil.WriteFile(t, filepath.Join(dir, "part2.txt"), "v2\n")
	testutil.CommitAll(t, dir, "batch 2")
	tree2 := currentHeadTree(t, dir)

	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	rs := completedRunState("run-multi", tree1, base)
	rs.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
	rs.Items["3"] = &state.ItemState{Committed: true, CommitSHA: "ccc"}
	rs.Steps["task-3/implement"] = &state.StepRecord{
		ID: "task-3/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
		Task: "3", State: state.StepDone, Status: model.StatusDone,
		Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
	}
	rs.Steps["batch-2/review"] = &state.StepRecord{
		ID: "batch-2/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
		State: state.StepDone, Status: model.StatusPass,
		Tree: tree2, Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
	}
	rs.Steps["task-3/commit"] = &state.StepRecord{
		ID: "task-3/commit", Kind: model.StepKindAuto, Task: "3",
		State: state.StepDone, Status: model.StatusDone,
		Started: base.Add(8 * time.Minute), Ended: base.Add(8*time.Minute + 10*time.Second),
	}
	writeRun(t, dir, rs)

	if err := New(Options{Profile: "small-local"}).MayFinish(sampleAssignment(dir)); err != nil {
		t.Fatalf("MayFinish failed on multi-batch completed run: %v", err)
	}
}

func TestMayFinishRefusesMissingIncompleteCorruptAndNonGitWorktrees(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	e := New(Options{Profile: "small-local"})

	t.Run("missing run", func(t *testing.T) {
		dir, _ := initWorktree(t)
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "no old-engine run") {
			t.Errorf("got %v, want missing run error", err)
		}
	})

	t.Run("in-progress run", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-inprog", tree, base)
		rs.Finished = nil
		rs.Outcome = ""
		writeRun(t, dir, rs)
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "not complete") {
			t.Errorf("got %v, want incomplete run error", err)
		}
	})

	t.Run("abandoned run", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-abandoned", tree, base)
		rs.Outcome = string(model.StatusAbandoned)
		writeRun(t, dir, rs)
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "abandoned") {
			t.Errorf("got %v, want abandoned run error", err)
		}
	})

	t.Run("non-git worktree fails closed", func(t *testing.T) {
		dir := t.TempDir()
		writeRun(t, dir, completedRunState("run-nongit", "deadbeef", base))
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "open git worktree") {
			t.Errorf("got %v, want fail-closed git worktree error", err)
		}
	})

	t.Run("subdirectory of parent git repo fails closed", func(t *testing.T) {
		parent, tree := initWorktree(t)
		sub := filepath.Join(parent, "nested")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRun(t, sub, completedRunState("run-nested", tree, base))
		err := e.MayFinish(sampleAssignment(sub))
		if err == nil || !strings.Contains(err.Error(), "not a git worktree root") {
			t.Errorf("got %v, want worktree root mismatch error", err)
		}
	})

	t.Run("empty git repo with no HEAD commit fails closed", func(t *testing.T) {
		dir := testutil.NewRepo(t)
		writeRun(t, dir, completedRunState("run-nohead", "deadbeef", base))
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "HEAD tree") {
			t.Errorf("got %v, want HEAD tree error", err)
		}
	})

	t.Run("corrupt .spindle/current fails closed", func(t *testing.T) {
		dir, _ := initWorktree(t)
		testutil.WriteFile(t, filepath.Join(dir, ".spindle", "current"), "../escape\n")
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "read active run") {
			t.Errorf("got %v, want read active run error", err)
		}
	})

	t.Run("corrupt state.json fails closed", func(t *testing.T) {
		dir, tree := initWorktree(t)
		store := writeRun(t, dir, completedRunState("run-corrupt", tree, base))
		if err := os.WriteFile(store.File(), []byte("{not-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "load old-engine run state") {
			t.Errorf("got %v, want load state error", err)
		}
	})
}

func TestMayFinishRefusesRunningStepOrAliveJob(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	e := New(Options{Profile: "small-local"})

	for _, tc := range []struct {
		name    string
		stepKey string
	}{
		{"live step of dropped task", "task-dropped/implement"},
		{"archived step of dropped task", "task-dropped/implement@r1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, tree := initWorktree(t)
			rs := completedRunState("run-dropped", tree, base)
			rs.Steps[tc.stepKey] = &state.StepRecord{
				ID:      "task-dropped/implement",
				Kind:    model.StepKindAgent,
				Role:    model.RoleImplementer,
				Task:    "dropped",
				State:   state.StepRunning,
				Started: base.Add(1 * time.Minute),
			}
			writeRun(t, dir, rs)

			err := e.MayFinish(sampleAssignment(dir))
			if err == nil || !strings.Contains(err.Error(), tc.stepKey) {
				t.Errorf("got %v, want refusal naming running step %q", err, tc.stepKey)
			}
		})
	}

	t.Run("alive command job refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		store := writeRun(t, dir, completedRunState("run-alive-job", tree, base))
		pid := os.Getpid()
		j := jobs.Job{
			ID:              "job1",
			Run:             "run-alive-job",
			Step:            "gate/test",
			SupervisorPID:   pid,
			SupervisorStart: jobs.ProcStart(pid),
			Started:         base.Add(2 * time.Minute),
		}
		data, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store.JobsDir(), "job1.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}

		err = e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "running command job") {
			t.Errorf("got %v, want alive command job refusal", err)
		}
	})
}

func TestMayFinishReviewScopeAndAcceptanceSecurity(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	e := New(Options{Profile: "small-local"})

	t.Run("concurrent passing final/refactor never masks failed final/review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-mask-refactor", tree, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		rs.Steps[graph.FinalRefactorStep] = &state.StepRecord{
			ID: graph.FinalRefactorStep, Kind: model.StepKindAgent, Role: model.RoleRefactorReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7*time.Minute + 10*time.Second),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/review") {
			t.Errorf("got %v, want failed final/review refusal", err)
		}
	})

	t.Run("concurrent passing final/review never masks failed final/refactor", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-mask-final", tree, base)
		rs.Steps[graph.FinalRefactorStep] = &state.StepRecord{
			ID: graph.FinalRefactorStep, Kind: model.StepKindAgent, Role: model.RoleRefactorReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7*time.Minute + 10*time.Second),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/refactor") {
			t.Errorf("got %v, want failed final/refactor refusal", err)
		}
	})

	t.Run("passing batch-2/review never masks failed final/review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-mask-batch", tree, base)
		rs.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
		rs.Items["3"] = &state.ItemState{Committed: true, CommitSHA: "ccc"}
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		rs.Steps["batch-2/review"] = &state.StepRecord{
			ID: "batch-2/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: tree, Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/review") {
			t.Errorf("got %v, want failed final/review refusal", err)
		}
	})

	t.Run("passing batch-2/review never masks failed task-1/review from batch 1", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-mask-task", tree, base)
		rs.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
		rs.Items["3"] = &state.ItemState{Committed: true, CommitSHA: "ccc"}
		rs.Steps["task-1/review"] = &state.StepRecord{
			ID: "task-1/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
			Task: "1", State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps["batch-2/review"] = &state.StepRecord{
			ID: "batch-2/review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: tree, Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review task-1/review") {
			t.Errorf("got %v, want failed task-1/review refusal", err)
		}
	})

	t.Run("unstamped passing review cannot clear failed review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-unstamped", tree, base)
		rs.Steps[graph.FinalReviewStep+"@r1"] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: "", Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/review") {
			t.Errorf("got %v, want failed review refusal for unstamped pass", err)
		}
	})

	t.Run("cross-task human/review-1 never accepts failed task-2/review or final/review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-human-cross", tree, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps["human/review-1"] = &state.StepRecord{
			ID: "human/review-1", Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/review") {
			t.Errorf("got %v, want refusal when unrelated human/review-1 tries to accept final/review", err)
		}
	})

	t.Run("human/fix-waves with Action wave and Accept true does not accept failed review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-human-wave", tree, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionWave,
			Tree: tree, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review final/review") {
			t.Errorf("got %v, want refusal when Action=wave overrides Accept=true", err)
		}
	})

	t.Run("partially accepted findings do not accept failed review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-partial-acc", tree, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail, Report: "final-rep",
			Tree: tree, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Findings = []state.Finding{
			{ID: "F-1", Severity: string(report.SeverityImportant), Report: "final-rep", State: state.FindingAccepted},
			{ID: "F-2", Severity: string(report.SeverityMinor), Report: "final-rep", State: state.FindingOpen},
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "open minor finding") {
			t.Errorf("got %v, want open finding refusal", err)
		}
	})

	t.Run("unstamped accepted failed review fails closed against HEAD", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-unstamped-acc", tree, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: "", Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionStop,
			Tree: "", Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "no pass for later edits") {
			t.Errorf("got %v, want fail-closed refusal for unstamped accepted failed review", err)
		}
	})
}

func TestMayFinishAcceptedFailedReviewAndLaterEdits(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	e := New(Options{Profile: "small-local"})

	t.Run("accepted failed review with later git commit refused", func(t *testing.T) {
		dir, tree1 := initWorktree(t)
		rs := completedRunState("run-acc-commit", tree1, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree1, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionStop,
			Tree: tree1, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		testutil.WriteFile(t, filepath.Join(dir, "extra.txt"), "later edit\n")
		testutil.CommitAll(t, dir, "later edit")

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "no pass for later edits") {
			t.Errorf("got %v, want refusal for accepted failed review followed by later edits", err)
		}
	})

	t.Run("accepted failed review with later writer step refused", func(t *testing.T) {
		dir, tree1 := initWorktree(t)
		rs := completedRunState("run-acc-writer", tree1, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree1, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps["final/fix-1"] = &state.StepRecord{
			ID: "final/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer,
			State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		rs.Steps["final/commit-1"] = &state.StepRecord{
			ID: "final/commit-1", Kind: model.StepKindAuto,
			State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionStop,
			Tree: tree1, Started: base.Add(8 * time.Minute), Ended: base.Add(9 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "no pass for later edits") {
			t.Errorf("got %v, want refusal for accepted failed review with later writer step", err)
		}
	})

	t.Run("accepted failed review with no later edits passes", func(t *testing.T) {
		dir, tree1 := initWorktree(t)
		rs := completedRunState("run-acc-clean", tree1, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree1, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionStop,
			Tree: tree1, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		if err := e.MayFinish(sampleAssignment(dir)); err != nil {
			t.Errorf("unexpected error when no later edits followed accepted failed review: %v", err)
		}
	})

	t.Run("accepted failed review plus later edit resolved by fresh passing review passes", func(t *testing.T) {
		dir, tree1 := initWorktree(t)
		testutil.WriteFile(t, filepath.Join(dir, "extra.txt"), "later edit\n")
		testutil.CommitAll(t, dir, "later edit")
		tree2 := currentHeadTree(t, dir)

		rs := completedRunState("run-acc-resolved", tree1, base)
		rs.Steps[graph.FinalReviewStep+"@r1"] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree1, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		rs.Steps[graph.HumanFixWavesStep] = &state.StepRecord{
			ID: graph.HumanFixWavesStep, Kind: model.StepKindHuman,
			State: state.StepDone, Status: model.StatusAnswered,
			Accept: true, Action: graph.ActionStop,
			Tree: tree1, Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		rs.Steps["final/fix-1"] = &state.StepRecord{
			ID: "final/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer,
			State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(7 * time.Minute), Ended: base.Add(8 * time.Minute),
		}
		rs.Steps["final/commit-1"] = &state.StepRecord{
			ID: "final/commit-1", Kind: model.StepKindAuto,
			State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(8 * time.Minute), Ended: base.Add(9 * time.Minute),
		}
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusPass,
			Tree: tree2, Started: base.Add(9 * time.Minute), Ended: base.Add(10 * time.Minute),
		}
		writeRun(t, dir, rs)

		if err := e.MayFinish(sampleAssignment(dir)); err != nil {
			t.Errorf("unexpected error when fresh passing review covered later edit: %v", err)
		}
	})

	t.Run("unaccepted failed review refused", func(t *testing.T) {
		dir, tree1 := initWorktree(t)
		rs := completedRunState("run-fail-rv", tree1, base)
		rs.Steps[graph.FinalReviewStep] = &state.StepRecord{
			ID: graph.FinalReviewStep, Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			State: state.StepDone, Status: model.StatusFail,
			Tree: tree1, Started: base.Add(5 * time.Minute), Ended: base.Add(6 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "failed review") {
			t.Errorf("got %v, want failed review refusal", err)
		}
	})
}

func TestMayFinishRefusesUncommittedUnreviewedAndPendingBatchReview(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	e := New(Options{Profile: "small-local"})

	t.Run("dirty worktree file", func(t *testing.T) {
		dir, tree := initWorktree(t)
		writeRun(t, dir, completedRunState("run-dirty", tree, base))
		testutil.WriteFile(t, filepath.Join(dir, "uncommitted.go"), "package x\n")

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "uncommitted change") {
			t.Errorf("got %v, want uncommitted change refusal", err)
		}
	})

	t.Run("staged rename from .spindle path to real file caught as dirty", func(t *testing.T) {
		dir, _ := initWorktree(t)
		// Force-track a file under .spindle/ then rename it to real.go without committing.
		testutil.WriteFile(t, filepath.Join(dir, ".spindle", "tracked.txt"), "hello\n")
		testutil.RunGit(t, dir, "add", "-f", ".spindle/tracked.txt")
		testutil.RunGit(t, dir, "commit", "-q", "-m", "track spindle file")
		tree := currentHeadTree(t, dir)
		writeRun(t, dir, completedRunState("run-rename", tree, base))
		testutil.RunGit(t, dir, "mv", ".spindle/tracked.txt", "real.go")

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "real.go") {
			t.Errorf("got %v, want dirty refusal naming real.go", err)
		}
	})

	t.Run("pending bases from dropped task", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-pb", tree, base)
		rs.PendingBases = map[string]string{"orphan.go": tree}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "orphan.go") {
			t.Errorf("got %v, want pending bases refusal", err)
		}
	})

	t.Run("uncommitted fix wave", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-pw", tree, base)
		rs.Steps["final/fix-1"] = &state.StepRecord{
			ID: "final/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer,
			State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "uncommitted fix wave") {
			t.Errorf("got %v, want pending wave refusal", err)
		}
	})

	t.Run("uncommitted active batch item", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-item", tree, base)
		rs.Items["2"].Committed = false
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "uncommitted item") {
			t.Errorf("got %v, want uncommitted item refusal", err)
		}
	})

	t.Run("dropped item still holding unreleased BaseTree refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-item-bt", tree, base)
		rs.Items["unreleased"] = &state.ItemState{Committed: false, BaseTree: tree}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "unreleased") {
			t.Errorf("got %v, want unreleased item refusal", err)
		}
	})

	t.Run("pending batch review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-batch-pend", tree, base)
		rs.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
		rs.Items["3"] = &state.ItemState{Committed: true, CommitSHA: "ccc"}
		rs.Steps["task-3/implement"] = &state.StepRecord{
			ID: "task-3/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
			Task: "3", State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "batch 2 review is pending") {
			t.Errorf("got %v, want pending batch 2 review refusal", err)
		}
	})

	t.Run("stale batch review after later task edit", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-batch-stale", tree, base)
		rs.Steps["task-1/fix-1"] = &state.StepRecord{
			ID: "task-1/fix-1", Kind: model.StepKindAgent, Role: model.RoleFixer,
			Task: "1", State: state.StepDone, Status: model.StatusDone,
			Started: base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "batch 1 review is pending or stale") {
			t.Errorf("got %v, want stale batch 1 review refusal", err)
		}
	})

	t.Run("live unreviewed commit edits refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-unrev", tree, base)
		rs.Steps["task-1/commit"] = &state.StepRecord{
			ID: "task-1/commit", Kind: model.StepKindAuto, Task: "1",
			State: state.StepDone, Status: model.StatusDone,
			Unreviewed: []string{"hooked.go"},
			Started:    base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "unreviewed commit edits") {
			t.Errorf("got %v, want unreviewed commit edits refusal", err)
		}
	})

	t.Run("archived unreviewed commit edits refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-unrev-arch", tree, base)
		rs.Steps["task-1/commit@r1"] = &state.StepRecord{
			ID: "task-1/commit", Kind: model.StepKindAuto, Task: "1",
			State: state.StepDone, Status: model.StatusDone,
			Unreviewed: []string{"archived_hook.go"},
			Started:    base.Add(6 * time.Minute), Ended: base.Add(7 * time.Minute),
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "unreviewed commit edits") {
			t.Errorf("got %v, want archived unreviewed commit edits refusal", err)
		}
	})

	t.Run("zero-review batchless run refused", func(t *testing.T) {
		dir, _ := initWorktree(t)
		fin := base.Add(10 * time.Minute)
		rs := &state.RunState{
			ID:       "run-noreview",
			Mode:     "quick",
			Created:  base,
			Finished: &fin,
			Outcome:  string(model.StatusMerged),
			Items:    map[model.TaskID]*state.ItemState{"1": {Committed: true}},
			Steps: map[string]*state.StepRecord{
				"task-1/implement": {
					ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
					Task: "1", State: state.StepDone, Status: model.StatusDone,
					Started: base.Add(1 * time.Minute), Ended: base.Add(2 * time.Minute),
				},
				"finish": {
					ID: "finish", Kind: model.StepKindFinish,
					State: state.StepDone, Status: model.StatusMerged,
					Started: base.Add(9 * time.Minute), Ended: fin,
				},
			},
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "not covered by a fresh passing review") {
			t.Errorf("got %v, want zero-review refusal", err)
		}
	})

	t.Run("post-review commit without new review", func(t *testing.T) {
		dir, tree := initWorktree(t)
		writeRun(t, dir, completedRunState("run-post-commit", tree, base))
		testutil.WriteFile(t, filepath.Join(dir, "sneaky.go"), "package x\n")
		testutil.CommitAll(t, dir, "post-review edit")

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "not covered by a fresh passing review") {
			t.Errorf("got %v, want post-review commit refusal", err)
		}
	})

	t.Run("open critical finding refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-finding", tree, base)
		rs.Findings = []state.Finding{
			{ID: "batch-1/review/F-1", Severity: string(report.SeverityCritical), State: state.FindingOpen},
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "open critical finding") {
			t.Errorf("got %v, want open critical finding refusal", err)
		}
	})

	t.Run("open minor finding refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-minor", tree, base)
		rs.Findings = []state.Finding{
			{ID: "batch-1/review/M-1", Severity: string(report.SeverityMinor), State: state.FindingOpen},
		}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "open minor finding") {
			t.Errorf("got %v, want open minor finding refusal", err)
		}
	})

	t.Run("non-empty MinorFindings refused", func(t *testing.T) {
		dir, tree := initWorktree(t)
		rs := completedRunState("run-minor-rep", tree, base)
		rs.MinorFindings = []string{"reports/batch-1__review.md"}
		writeRun(t, dir, rs)

		err := e.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "open minor finding report") {
			t.Errorf("got %v, want MinorFindings refusal", err)
		}
	})

	t.Run("self-review misconfiguration refused by MayFinish", func(t *testing.T) {
		dir, tree := initWorktree(t)
		writeRun(t, dir, completedRunState("run-self-rev", tree, base))
		bad := New(Options{Profile: "small-local", ReviewerProfile: "small-local"})

		err := bad.MayFinish(sampleAssignment(dir))
		if err == nil || !strings.Contains(err.Error(), "never review itself") {
			t.Errorf("got %v, want self-review refusal", err)
		}
	})
}

func TestPreparePartInputs(t *testing.T) {
	a := sampleAssignment("/work/repo.spindle/export-csv")
	a.Inputs = []executor.Input{
		{Task: "design/p1", Files: []string{"parts/p1/a.go", "parts/p1/b.go"}},
		{Task: "design/p2", Interface: "P2API", Files: []string{"parts/p2/c.go"}},
	}
	l, err := New(Options{Profile: "small-local"}).Prepare(a)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	for _, want := range []string{
		"The tasks or approved parts that this one needs are on origin/main.",
		"<interface task=\"design/p1\">\nApproved files:\n- parts/p1/a.go\n- parts/p1/b.go\n</interface>",
		"<interface task=\"design/p2\">\nP2API\nApproved files:\n- parts/p2/c.go\n</interface>",
	} {
		if !strings.Contains(l.Prompt, want) {
			t.Errorf("small prompt missing %q:\n%s", want, l.Prompt)
		}
	}
}
