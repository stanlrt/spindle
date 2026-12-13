package metrics

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

func setGitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newRepo makes a repo with one commit and returns its path.
func newRepo(t *testing.T) string {
	t.Helper()
	setGitEnv(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func intp(v int) *int           { return &v }
func floatp(v float64) *float64 { return &v }

var testPrices = map[string]model.Price{
	"claude-sonnet": {Input: 3, Output: 15},
}

func baseEntry() Entry {
	start := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	return Entry{
		Run:     "20261213-100000-demo",
		Label:   "baseline",
		Mode:    "plan",
		Step:    "task-1/implement",
		Kind:    model.StepKindAgent,
		Role:    model.RoleImplementer,
		Task:    model.TaskID("1"),
		Model:   "claude-sonnet",
		Tier:    1,
		Round:   2,
		Status:  model.StatusDone,
		Started: start,
		Ended:   start.Add(90 * time.Second),
	}
}

func TestRecordAppendsAndReadsBack(t *testing.T) {
	repo := newRepo(t)
	e := baseEntry()
	e.InputTokens = intp(1000)
	e.OutputTokens = intp(500)

	if err := Record(repo, e, testPrices); err != nil {
		t.Fatalf("Record: %v", err)
	}

	entries, malformed, err := ReadAll(repo)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if malformed != 0 {
		t.Fatalf("malformed = %d, want 0", malformed)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	got := entries[0]
	if got.Run != e.Run || got.Label != e.Label || got.Mode != e.Mode ||
		got.Step != e.Step || got.Kind != e.Kind || got.Role != e.Role ||
		got.Task != e.Task || got.Model != e.Model || got.Tier != e.Tier ||
		got.Round != e.Round || got.Status != e.Status {
		t.Errorf("round trip mismatch: got %+v", got)
	}
	if got.Tier != 1 || got.Round != 2 {
		t.Errorf("Tier, Round = %d, %d; want 1, 2", got.Tier, got.Round)
	}
	if got.DurationS != 90 {
		t.Errorf("DurationS = %v, want 90", got.DurationS)
	}
	if !got.Started.Equal(e.Started) || !got.Ended.Equal(e.Ended) {
		t.Errorf("times mismatch: %v %v", got.Started, got.Ended)
	}
}

func TestEntryJSONKeys(t *testing.T) {
	repo := newRepo(t)
	e := baseEntry()
	e.InputTokens = intp(1000)
	e.OutputTokens = intp(500)
	if err := Record(repo, e, testPrices); err != nil {
		t.Fatalf("Record: %v", err)
	}
	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(hist, "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("line is not JSON: %v", err)
	}
	keys := []string{
		"run", "label", "mode", "step", "kind", "gen_ai.agent.name", "task",
		"gen_ai.request.model", "tier", "round", "status",
		"gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens",
		"total_tokens", "cost_usd", "cost_estimated", "started", "ended",
		"duration_s", "unmeasured",
	}
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			t.Errorf("missing JSON key %q in %s", k, raw)
		}
	}
	if obj["gen_ai.agent.name"] != "implementer" {
		t.Errorf("gen_ai.agent.name = %v", obj["gen_ai.agent.name"])
	}
	if obj["tier"] != float64(1) {
		t.Errorf("tier = %v, want number 1", obj["tier"])
	}
}

func TestRecordDerivedFields(t *testing.T) {
	tests := []struct {
		name          string
		kind          model.StepKind
		model         string
		in, out       *int
		total         *int
		wantTotal     *int
		wantCost      *float64
		wantEstimated bool
		wantUnmeas    bool
	}{
		{
			name: "split is summed and priced", kind: model.StepKindAgent,
			model: "claude-sonnet", in: intp(2_000_000), out: intp(500_000),
			total: intp(1), wantTotal: intp(2_500_000), wantCost: floatp(13.5),
		},
		{
			name: "total only is priced at input and estimated", kind: model.StepKindAgent,
			model: "claude-sonnet", total: intp(1_000_000),
			wantTotal: intp(1_000_000), wantCost: floatp(3), wantEstimated: true,
		},
		{
			name: "total only without price has nil cost", kind: model.StepKindAgent,
			model: "unpriced", total: intp(10),
			wantTotal: intp(10),
		},
		{
			name: "split without price has nil cost", kind: model.StepKindAgent,
			model: "unpriced", in: intp(10), out: intp(10),
			wantTotal: intp(20),
		},
		{
			name: "one-sided input is the total and unmeasured", kind: model.StepKindAgent,
			model: "claude-sonnet", in: intp(700),
			wantTotal: intp(700), wantUnmeas: true,
		},
		{
			name: "one-sided output is the total and unmeasured", kind: model.StepKindAgent,
			model: "claude-sonnet", out: intp(300),
			wantTotal: intp(300), wantUnmeas: true,
		},
		{
			name: "one-sided keeps a caller total", kind: model.StepKindAgent,
			model: "claude-sonnet", in: intp(700), total: intp(900),
			wantTotal: intp(900), wantUnmeas: true,
		},
		{
			name: "agent without counts is unmeasured", kind: model.StepKindAgent,
			model: "claude-sonnet", wantUnmeas: true,
		},
		{
			name: "command without counts is not unmeasured", kind: model.StepKindCommand,
			model: "claude-sonnet",
		},
		{
			name: "auto without counts is not unmeasured", kind: model.StepKindAuto,
			model: "claude-sonnet",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := newRepo(t)
			e := baseEntry()
			e.Kind = tc.kind
			e.Model = tc.model
			e.InputTokens, e.OutputTokens, e.TotalTokens = tc.in, tc.out, tc.total
			if err := Record(repo, e, testPrices); err != nil {
				t.Fatalf("Record: %v", err)
			}
			entries, _, err := ReadAll(repo)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("len(entries) = %d, want 1", len(entries))
			}
			got := entries[0]
			checkIntPtr(t, "TotalTokens", got.TotalTokens, tc.wantTotal)
			checkFloatPtr(t, "CostUSD", got.CostUSD, tc.wantCost)
			if got.CostEstimated != tc.wantEstimated {
				t.Errorf("CostEstimated = %v, want %v", got.CostEstimated, tc.wantEstimated)
			}
			if got.Unmeasured != tc.wantUnmeas {
				t.Errorf("Unmeasured = %v, want %v", got.Unmeasured, tc.wantUnmeas)
			}
		})
	}
}

func checkIntPtr(t *testing.T, name string, got, want *int) {
	t.Helper()
	switch {
	case got == nil && want == nil:
	case got == nil || want == nil || *got != *want:
		t.Errorf("%s = %v, want %v", name, fmtIntPtr(got), fmtIntPtr(want))
	}
}

func checkFloatPtr(t *testing.T, name string, got, want *float64) {
	t.Helper()
	switch {
	case got == nil && want == nil:
	case got == nil || want == nil || math.Abs(*got-*want) > 1e-9:
		t.Errorf("%s = %v, want %v", name, fmtFloatPtr(got), fmtFloatPtr(want))
	}
}

func fmtIntPtr(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

func fmtFloatPtr(p *float64) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

func TestMalformedLineSkippedAndCounted(t *testing.T) {
	repo := newRepo(t)
	if err := Record(repo, baseEntry(), testPrices); err != nil {
		t.Fatal(err)
	}
	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(hist, "metrics.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not json\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Record(repo, baseEntry(), testPrices); err != nil {
		t.Fatal(err)
	}

	entries, malformed, err := ReadAll(repo)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if malformed != 1 {
		t.Errorf("malformed = %d, want 1", malformed)
	}
	if len(entries) != 2 {
		t.Errorf("len(entries) = %d, want 2", len(entries))
	}
}

func TestConcurrentAppendsStayWholeLines(t *testing.T) {
	repo := newRepo(t)
	const writers, each = 4, 50
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				e := baseEntry()
				e.Step = fmt.Sprintf("task-%d/implement-%d", w, i)
				e.InputTokens = intp(i)
				e.OutputTokens = intp(w)
				if err := Record(repo, e, testPrices); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Record: %v", err)
	}

	entries, malformed, err := ReadAll(repo)
	if err != nil {
		t.Fatal(err)
	}
	if malformed != 0 {
		t.Errorf("malformed = %d, want 0", malformed)
	}
	if len(entries) != writers*each {
		t.Errorf("len(entries) = %d, want %d", len(entries), writers*each)
	}
}

func TestWriteFromLinkedWorktreeLandsInMainHistory(t *testing.T) {
	repo := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, repo, "worktree", "add", "-q", "-b", "feat/wt", wt)

	if err := Record(wt, baseEntry(), testPrices); err != nil {
		t.Fatalf("Record from worktree: %v", err)
	}
	entries, _, err := ReadAll(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("main history has %d entries, want 1", len(entries))
	}
	if _, err := os.Stat(filepath.Join(wt, workspace.Dir)); !os.IsNotExist(err) {
		t.Errorf("worktree got its own history dir (err=%v)", err)
	}
}

func TestReadsOnFreshRepoCreateNothing(t *testing.T) {
	tests := []struct {
		name   string
		fromWT bool
	}{
		{name: "main checkout", fromWT: false},
		{name: "linked worktree", fromWT: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := newRepo(t)
			start := repo
			if tc.fromWT {
				wt := filepath.Join(t.TempDir(), "wt")
				runGit(t, repo, "worktree", "add", "-q", "-b", "feat/wt", wt)
				start = wt
			}

			entries, malformed, err := ReadAll(start)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if len(entries) != 0 || malformed != 0 {
				t.Errorf("ReadAll = %d entries, %d malformed; want 0, 0", len(entries), malformed)
			}
			sums, badSums, err := ReadRunSummaries(start)
			if err != nil {
				t.Fatalf("ReadRunSummaries: %v", err)
			}
			if len(sums) != 0 || badSums != 0 {
				t.Errorf("ReadRunSummaries = %d, %d bad; want 0, 0", len(sums), badSums)
			}
			if _, err := os.Stat(filepath.Join(repo, workspace.Dir)); !os.IsNotExist(err) {
				t.Errorf("read created %s in main checkout (err=%v)", workspace.Dir, err)
			}
		})
	}
}

func TestRunSummaryRoundTrip(t *testing.T) {
	repo := newRepo(t)
	start := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	s := RunSummary{
		Run:          "20261213-100000-demo",
		Label:        "baseline",
		Mode:         "plan",
		PlanPath:     "docs/spindle/2026-12-13-feat-demo/plan.md",
		Branch:       "feat/demo",
		Outcome:      "merged",
		Started:      start,
		Finished:     start.Add(time.Hour),
		Tasks:        3,
		Steps:        12,
		FixRounds:    2,
		Escalations:  1,
		InputTokens:  1000,
		OutputTokens: 500,
		TotalTokens:  1500,
		CostUSD:      floatp(0.25),

		CostEstimated: true,
		CostPartial:   true,
	}
	if err := WriteRunSummary(repo, s); err != nil {
		t.Fatalf("WriteRunSummary: %v", err)
	}

	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(hist, "runs", s.Run+".json"))
	if err != nil {
		t.Fatalf("summary file missing: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"run", "label", "mode", "plan_path", "branch", "outcome",
		"started", "finished", "tasks", "steps", "fix_rounds", "escalations",
		"input_tokens", "output_tokens", "total_tokens", "cost_usd", "cost_estimated", "cost_partial"} {
		if _, ok := obj[k]; !ok {
			t.Errorf("missing summary key %q in %s", k, raw)
		}
	}

	got, bad, err := ReadRunSummaries(repo)
	if err != nil {
		t.Fatalf("ReadRunSummaries: %v", err)
	}
	if len(got) != 1 || bad != 0 {
		t.Fatalf("len = %d, bad = %d; want 1, 0", len(got), bad)
	}
	g := got[0]
	if g.Run != s.Run || g.PlanPath != s.PlanPath || g.FixRounds != 2 ||
		g.Escalations != 1 || g.TotalTokens != 1500 || g.CostUSD == nil ||
		*g.CostUSD != 0.25 || !g.CostEstimated || !g.CostPartial || !g.Finished.Equal(s.Finished) {
		t.Errorf("round trip mismatch: %+v", g)
	}

	// A second write of the same run replaces the file atomically.
	s.Outcome = "abandoned"
	if err := WriteRunSummary(repo, s); err != nil {
		t.Fatal(err)
	}
	got, _, err = ReadRunSummaries(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Outcome != "abandoned" {
		t.Errorf("rewrite not applied: %+v", got)
	}
}

func TestBadRunSummarySkippedAndCounted(t *testing.T) {
	repo := newRepo(t)
	good := RunSummary{Run: "20261213-100000-good", Outcome: "merged"}
	if err := WriteRunSummary(repo, good); err != nil {
		t.Fatal(err)
	}
	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hist, "runs", "20261213-110000-bad.json"),
		[]byte("{\"run\": tru"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, bad, err := ReadRunSummaries(repo)
	if err != nil {
		t.Fatalf("ReadRunSummaries: %v", err)
	}
	if bad != 1 {
		t.Errorf("malformed = %d, want 1", bad)
	}
	if len(got) != 1 || got[0].Run != good.Run {
		t.Errorf("summaries = %+v, want only the good run", got)
	}
}

func TestWriteRunSummaryRejectsBadRunID(t *testing.T) {
	repo := newRepo(t)
	for _, id := range []string{"", ".", "..", "a/b", "../x"} {
		if err := WriteRunSummary(repo, RunSummary{Run: id}); err == nil {
			t.Errorf("WriteRunSummary(%q) succeeded, want error", id)
		}
	}
}

func TestRecordWritesSchemaMarker(t *testing.T) {
	repo := newRepo(t)
	if err := Record(repo, baseEntry(), testPrices); err != nil {
		t.Fatalf("Record: %v", err)
	}
	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(hist, "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("line is not JSON: %v", err)
	}
	if obj["schema"] != Schema {
		t.Errorf("schema = %v, want %q", obj["schema"], Schema)
	}
}

func TestRecordRiskTagsRoundTrip(t *testing.T) {
	repo := newRepo(t)
	e := baseEntry()
	e.Risk = []string{"concurrency", "security"}
	if err := Record(repo, e, testPrices); err != nil {
		t.Fatalf("Record: %v", err)
	}
	entries, _, err := ReadAll(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	got := entries[0].Risk
	if len(got) != 2 || got[0] != "concurrency" || got[1] != "security" {
		t.Errorf("Risk = %v, want [concurrency security]", got)
	}
}

func TestRecordWithoutRiskOmitsKey(t *testing.T) {
	repo := newRepo(t)
	if err := Record(repo, baseEntry(), testPrices); err != nil {
		t.Fatalf("Record: %v", err)
	}
	hist, err := workspace.HistoryDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(hist, "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("line is not JSON: %v", err)
	}
	if _, ok := obj["risk"]; ok {
		t.Errorf("risk key present for entry without tags: %s", raw)
	}
}
