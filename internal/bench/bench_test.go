package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func intp(v int) *int           { return &v }
func floatp(v float64) *float64 { return &v }

// ent builds an entry; offset is seconds after t0 for Started, and the run
// lasts dur seconds.
func ent(run, label, step string, role model.Role, kind model.StepKind, status model.Status, tier int, offset, dur int) metrics.Entry {
	task := model.TaskID("")
	if strings.HasPrefix(step, "task-") {
		task = model.TaskID(strings.SplitN(strings.TrimPrefix(step, "task-"), "/", 2)[0])
	}
	start := t0.Add(time.Duration(offset) * time.Second)
	return metrics.Entry{
		Run:     run,
		Label:   label,
		Mode:    "plan",
		Step:    step,
		Kind:    kind,
		Role:    role,
		Task:    task,
		Model:   "claude-sonnet",
		Tier:    tier,
		Status:  status,
		Started: start,
		Ended:   start.Add(time.Duration(dur) * time.Second),
	}
}

// withTokens gives an agent entry a measured split and a priced cost.
func withTokens(e metrics.Entry, in, out int, cost *float64) metrics.Entry {
	total := in + out
	e.InputTokens = intp(in)
	e.OutputTokens = intp(out)
	e.TotalTokens = &total
	e.CostUSD = cost
	return e
}

// fixture: label "baseline" has two runs, label "after" has one run.
func fixture() []metrics.Entry {
	impl := model.RoleImplementer
	rev := model.RoleTaskReviewer
	fix := model.RoleFixer
	agent := model.StepKindAgent
	cmd := model.StepKindCommand
	human := model.StepKindHuman

	return []metrics.Entry{
		// run r1 (baseline): task 1 passes first review; task 2 fails then fixes.
		withTokens(ent("r1", "baseline", "task-1/implement", impl, agent, model.StatusDone, 1, 0, 60), 1000, 500, floatp(0.5)),
		withTokens(ent("r1", "baseline", "task-1/review", rev, agent, model.StatusPass, 1, 60, 30), 100, 50, floatp(0.05)),
		withTokens(ent("r1", "baseline", "task-2/implement", impl, agent, model.StatusDone, 1, 90, 60), 2000, 1000, floatp(1.0)),
		withTokens(ent("r1", "baseline", "task-2/review", rev, agent, model.StatusFail, 1, 150, 30), 100, 50, floatp(0.05)),
		withTokens(ent("r1", "baseline", "task-2/fix-1", fix, agent, model.StatusFixed, 2, 180, 30), 500, 250, floatp(0.25)),
		ent("r1", "baseline", "human/approve", "", human, model.StatusNeedsHuman, 0, 210, 10),
		// run r2 (baseline): one task, first review pass-minor, no fix.
		withTokens(ent("r2", "baseline", "task-1/implement", impl, agent, model.StatusDone, 1, 1000, 100), 1000, 500, floatp(0.5)),
		withTokens(ent("r2", "baseline", "task-1/review", rev, agent, model.StatusPassMinor, 1, 1100, 20), 100, 50, floatp(0.05)),
		// run r3 (after): escalation on task 1 by implementer, reviewer between
		// two writer entries must not count as an escalation.
		withTokens(ent("r3", "after", "task-1/implement", impl, agent, model.StatusDone, 1, 2000, 100), 1000, 500, floatp(0.5)),
		withTokens(ent("r3", "after", "task-1/review", rev, agent, model.StatusFail, 2, 2100, 10), 100, 50, floatp(0.05)),
		withTokens(ent("r3", "after", "task-1/fix-1", fix, agent, model.StatusFixed, 3, 2110, 10), 100, 50, floatp(0.05)),
		// a command step with no tokens is not an agent entry.
		ent("r3", "after", "gate/lint", "", cmd, model.StatusDone, 0, 2120, 5),
	}
}

func TestSummarizeLabelDefinitions(t *testing.T) {
	s, err := Summarize(fixture(), "baseline")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	// Tasks: r1 task-1, r1 task-2, r2 task-1.
	if s.Selector != "baseline" || s.Runs != 2 || s.Tasks != 3 {
		t.Errorf("Selector, Runs, Tasks = %q, %d, %d; want baseline, 2, 3", s.Selector, s.Runs, s.Tasks)
	}
	// First pass: r1 task-1 pass, r1 task-2 fail, r2 task-1 pass-minor => 2/3.
	if want := 2.0 / 3.0; !near(s.FirstPassRate, want) {
		t.Errorf("FirstPassRate = %v, want %v", s.FirstPassRate, want)
	}
	if s.FixRounds != 1 {
		t.Errorf("FixRounds = %d, want 1", s.FixRounds)
	}
	// r1 task-2: fixer at tier 2 after implementer at tier 1 is one escalation.
	if s.Escalations != 1 {
		t.Errorf("Escalations = %d, want 1", s.Escalations)
	}
	if s.NeedsHuman != 1 {
		t.Errorf("NeedsHuman = %d, want 1 (human/* step)", s.NeedsHuman)
	}
	// Tokens: r1 = (1000+500)+(100+50)+(2000+1000)+(100+50)+(500+250) = 5550;
	// r2 = (1000+500)+(100+50) = 1650. Total 7200.
	if s.InputTokens != 1000+100+2000+100+500+1000+100 || s.OutputTokens != 500+50+1000+50+250+500+50 {
		t.Errorf("Input, Output = %d, %d", s.InputTokens, s.OutputTokens)
	}
	if s.Tokens != 7200 {
		t.Errorf("Tokens = %d, want 7200", s.Tokens)
	}
	// Wall: r1 from 0 to 220 s = 220; r2 from 1000 to 1120 = 120. Total 340.
	if !near(s.WallS, 340) {
		t.Errorf("WallS = %v, want 340", s.WallS)
	}
	if s.Unmeasured != 0 {
		t.Errorf("Unmeasured = %d, want 0", s.Unmeasured)
	}
	if s.CostUSD == nil || !near(*s.CostUSD, 0.5+0.05+1.0+0.05+0.25+0.5+0.05) {
		t.Errorf("CostUSD = %v", s.CostUSD)
	}
}

func TestSummarizeEscalationAndRunIDSelector(t *testing.T) {
	s, err := Summarize(fixture(), "r3")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	// Implementer tier 1, then fixer tier 3 on the same task: one escalation.
	// The reviewer at tier 2 between them is not counted.
	if s.Escalations != 1 {
		t.Errorf("Escalations = %d, want 1", s.Escalations)
	}
	if s.Runs != 1 || s.Tasks != 1 || s.FixRounds != 1 {
		t.Errorf("Runs, Tasks, FixRounds = %d, %d, %d; want 1, 1, 1", s.Runs, s.Tasks, s.FixRounds)
	}
	if s.FirstPassRate != 0 {
		t.Errorf("FirstPassRate = %v, want 0", s.FirstPassRate)
	}
}

func TestSummarizeNilCostAndUnmeasured(t *testing.T) {
	entries := []metrics.Entry{
		withTokens(ent("r1", "mixed", "task-1/implement", model.RoleImplementer, model.StepKindAgent, model.StatusDone, 1, 0, 10), 10, 10, floatp(0.1)),
		// agent entry with no counts: unmeasured and no cost.
		ent("r1", "mixed", "task-1/review", model.RoleTaskReviewer, model.StepKindAgent, model.StatusPass, 1, 10, 10),
	}
	entries[1].Unmeasured = true
	s, err := Summarize(entries, "mixed")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if s.CostUSD != nil {
		t.Errorf("CostUSD = %v, want nil when an agent entry has no cost", *s.CostUSD)
	}
	if s.Unmeasured != 1 {
		t.Errorf("Unmeasured = %d, want 1", s.Unmeasured)
	}
}

func TestSummarizeCostEstimatedFlag(t *testing.T) {
	e := withTokens(ent("r1", "est", "task-1/implement", model.RoleImplementer, model.StepKindAgent, model.StatusDone, 1, 0, 10), 10, 10, floatp(0.1))
	e.CostEstimated = true
	s, err := Summarize([]metrics.Entry{e}, "est")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if !s.CostEstimated {
		t.Error("CostEstimated = false, want true")
	}
}

// Entries written out of file order: the first review and the escalation
// order follow Started, not the order in the history file.
func TestSummarizeOrdersByStartedNotFileOrder(t *testing.T) {
	entries := []metrics.Entry{
		ent("r9", "ooo", "task-1/fix-1", model.RoleFixer, model.StepKindAgent, model.StatusFixed, 3, 200, 10),
		ent("r9", "ooo", "task-1/review", model.RoleTaskReviewer, model.StepKindAgent, model.StatusFail, 1, 100, 10),
		ent("r9", "ooo", "task-1/review", model.RoleTaskReviewer, model.StepKindAgent, model.StatusPass, 1, 50, 10),
		ent("r9", "ooo", "task-1/implement", model.RoleImplementer, model.StepKindAgent, model.StatusDone, 1, 0, 10),
	}
	s, err := Summarize(entries, "ooo")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	// By Started the first review passes (t=50), so the first-pass rate is 1.
	if s.FirstPassRate != 1 {
		t.Errorf("FirstPassRate = %v, want 1 (first review by Started passes)", s.FirstPassRate)
	}
	// Implementer tier 1 (t=0) then fixer tier 3 (t=200) is one escalation.
	if s.Escalations != 1 {
		t.Errorf("Escalations = %d, want 1", s.Escalations)
	}
}

func TestSummarizeUnknownSelector(t *testing.T) {
	if _, err := Summarize(fixture(), "nope"); err == nil {
		t.Fatal("Summarize with unknown selector: want error")
	}
}

func TestCompareTable(t *testing.T) {
	a, err := Summarize(fixture(), "baseline")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Summarize(fixture(), "after")
	if err != nil {
		t.Fatal(err)
	}
	out := Compare(a, b)
	for _, want := range []string{"baseline", "after", "first-pass", "fix rounds", "escalations", "needs-human", "tokens", "cost", "wall", "unmeasured"} {
		if !strings.Contains(strings.ToLower(out), want) {
			t.Errorf("Compare output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "Runs") && !strings.Contains(out, "runs") {
		t.Errorf("Compare output missing runs row:\n%s", out)
	}
}

func TestDeltaPercent(t *testing.T) {
	if got := pct(10, 15); got != "+50.0%" {
		t.Errorf("pct(10,15) = %q, want +50.0%%", got)
	}
	if got := pct(0, 15); got != "" {
		t.Errorf("pct(0,15) = %q, want empty", got)
	}
}

func setGitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.invalid")
}

func TestBenchCompareCommand(t *testing.T) {
	setGitEnv(t)
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "init")
	for _, e := range fixture() {
		if err := metrics.Record(repo, e, nil); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	// One damaged history line, which the command reports on stderr.
	hist := filepath.Join(repo, workspace.Dir, "history", "metrics.jsonl")
	f, err := os.OpenFile(hist, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not json\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	t.Chdir(repo)
	cmd := BenchCommand()
	if cmd.Name != "bench" {
		t.Fatalf("Name = %q, want bench", cmd.Name)
	}

	var stdout, stderr bytes.Buffer
	if code := cmd.Run(context.Background(), []string{"compare", "baseline", "after"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "first-pass") {
		t.Errorf("stdout missing table:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "1 malformed") {
		t.Errorf("stderr missing malformed count: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := cmd.Run(context.Background(), []string{"compare", "baseline", "after", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("json exit %d, stderr %q", code, stderr.String())
	}
	var got struct {
		A Summary `json:"a"`
		B Summary `json:"b"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("json output: %v\n%s", err, stdout.String())
	}
	if got.A.Selector != "baseline" || got.B.Selector != "after" || got.A.Tasks != 3 {
		t.Errorf("json summaries = %+v / %+v", got.A, got.B)
	}

	stdout.Reset()
	stderr.Reset()
	if code := cmd.Run(context.Background(), []string{"compare", "baseline", "nope"}, &stdout, &stderr); code == 0 {
		t.Error("unknown selector: want non-zero exit")
	}
	if code := cmd.Run(context.Background(), []string{"compare", "baseline"}, &stdout, &stderr); code != 2 {
		t.Errorf("missing selector exit = %d, want 2", code)
	}
}

func near(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}

func TestCompareAlignsColumnsAndSkipsTildeOnNA(t *testing.T) {
	a := Summary{Selector: "20261213-100000-a-very-long-run-id", CostEstimated: true}
	b := Summary{Selector: "b", CostUSD: floatp(1.5)}
	lines := strings.Split(strings.TrimRight(Compare(a, b), "\n"), "\n")
	width := utf8.RuneCountInString(lines[0])
	for _, l := range lines {
		if utf8.RuneCountInString(l) != width {
			t.Errorf("ragged row %q: width %d, want %d", l, utf8.RuneCountInString(l), width)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "~n/a") {
			t.Errorf("estimated flag on an absent cost: %q", l)
		}
	}
}

func TestSummarizeTasklessStepsKeepSeparateEscalationHistory(t *testing.T) {
	entries := []metrics.Entry{
		ent("r1", "x", "gate/lint", model.RoleImplementer, model.StepKindAgent, model.StatusDone, 1, 0, 5),
		ent("r1", "x", "final/fix-1", model.RoleFixer, model.StepKindAgent, model.StatusFixed, 3, 10, 5),
	}
	s, err := Summarize(entries, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if s.Escalations != 0 {
		t.Errorf("Escalations = %d, want 0: final/ and gate/ are different buckets", s.Escalations)
	}
}
