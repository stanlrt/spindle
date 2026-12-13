package state

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/testutil"
)

var (
	update = flag.Bool("update", false, "rewrite golden files in testdata/")
	// testdata is absolute: some tests t.Chdir away from the package dir.
	testdata, _ = filepath.Abs("testdata")
)

func newRunState(id string) *RunState {
	return &RunState{
		ID:       id,
		PlanPath: "docs/plan.md",
		Mode:     "plan",
		Label:    "demo",
		Created:  time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC),
		Steps:    map[string]*StepRecord{},
		Items:    map[model.TaskID]*ItemState{},
		Answers:  map[string]string{},
	}
}

func golden(t *testing.T, name string, got string) {
	t.Helper()
	path := filepath.Join(testdata, name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if string(want) != got {
		t.Errorf("%s mismatch\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

var goldenEvents = []LedgerEvent{
	{Time: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), Kind: KindCommit, Step: "task-1/commit", Task: "1", Text: "abc1234 feat: parser"},
	{Time: time.Date(2026, 12, 13, 10, 1, 0, 0, time.UTC), Kind: KindEscalation, Step: "task-1/implement", Task: "1", Text: "tier 1 to 2"},
	{Time: time.Date(2026, 12, 13, 10, 2, 0, 0, time.UTC), Kind: KindMinor, Task: "2", Text: "rename helper"},
	{Time: time.Date(2026, 12, 13, 10, 3, 0, 0, time.UTC), Kind: KindNote, Step: "final/review", Text: "approved"},
	{Time: time.Date(2026, 12, 13, 10, 4, 0, 0, time.UTC), Kind: KindEscalation, Step: "task-2/implement", Task: "2", Text: "tier 2 to 3"},
}

func TestRoundTrip(t *testing.T) {
	root := t.TempDir()
	rs := newRunState("20261213-093000-demo")
	rs.Batches = [][]model.TaskID{{"1", "2"}, {"3"}}
	rs.Steps["task-1/implement"] = &StepRecord{
		ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
		Task: "1", State: "done", Status: model.StatusDone, Tier: 1, Attempt: 1,
		Started: rs.Created, Ended: rs.Created.Add(time.Minute),
		Scope: []string{"internal/state/*.go"}, Tokens: intPtr(42),
	}
	rs.Items["1"] = &ItemState{Tier: 1, BaseTree: "abc", Replan: ""}
	rs.Answers["q1"] = "yes"

	s, err := NewRun(root, rs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, rs, got) {
		t.Errorf("round trip changed state\nwant %+v\ngot %+v", rs, got)
	}
}

func intPtr(n int) *int { return &n }

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	ab, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(ab, bb)
}

func TestUpdateConcurrent(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-conc"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Update(func(rs *RunState) error {
				rs.FixWaves++
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rs.FixWaves != 8 {
		t.Errorf("FixWaves = %d, want 8", rs.FixWaves)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, lockFileName)); err != nil {
		t.Errorf("lock file must persist after Update: %v", err)
	}
}

func TestUpdateErrorWritesNothing(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-err"))
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(s.Dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err = s.Update(func(rs *RunState) error {
		rs.Outcome = "changed"
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Update error = %v, want boom", err)
	}
	after, err := os.ReadFile(filepath.Join(s.Dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("state.json changed after fn returned an error")
	}
	if err := s.Update(func(rs *RunState) error { return nil }); err != nil {
		t.Errorf("lock not released after fn error: %v", err)
	}
}

func TestNewRunWritesFiles(t *testing.T) {
	root := t.TempDir()
	s, err := NewRun(root, newRunState("20261213-093000-files"))
	if err != nil {
		t.Fatal(err)
	}
	gi, err := os.ReadFile(filepath.Join(root, ".spindle", ".gitignore"))
	if err != nil || string(gi) != "*\n" {
		t.Errorf(".gitignore = %q, %v; want \"*\\n\"", gi, err)
	}
	cur, err := os.ReadFile(filepath.Join(root, ".spindle", "current"))
	if err != nil || string(cur) != "20261213-093000-files\n" {
		t.Errorf("current = %q, %v", cur, err)
	}
	for _, sub := range []string{"plans", "briefs", "reports", "packages", "jobs"} {
		if fi, err := os.Stat(filepath.Join(s.Dir, sub)); err != nil || !fi.IsDir() {
			t.Errorf("missing dir %s: %v", sub, err)
		}
	}
	if _, err := NewRun(root, newRunState("20261213-093000-files")); err == nil {
		t.Error("NewRun over an existing run id succeeded")
	}
}

func TestNewRunRejectsBadID(t *testing.T) {
	for _, id := range []string{"", ".", "..", "../x", "a/b"} {
		if _, err := NewRun(t.TempDir(), newRunState(id)); err == nil {
			t.Errorf("NewRun accepted id %q", id)
		}
	}
}

func TestActive(t *testing.T) {
	root := t.TempDir()
	if _, err := Active(root); !errors.Is(err, ErrNoRun) {
		t.Fatalf("Active without current = %v, want ErrNoRun", err)
	}
	s, err := NewRun(root, newRunState("20261213-093000-active"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Active(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != s.Dir {
		t.Errorf("Active Dir = %s, want %s", got.Dir, s.Dir)
	}
}

func TestLedgerAppendRead(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-ledger"))
	if err != nil {
		t.Fatal(err)
	}
	evs, err := s.ReadLedger()
	if err != nil || len(evs) != 0 {
		t.Fatalf("empty ledger = %v, %v", evs, err)
	}
	if err := s.AppendLedger(LedgerEvent{Kind: KindNote, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLedger(goldenEvents[0]); err != nil {
		t.Fatal(err)
	}
	evs, err = s.ReadLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("got %d events, want 2", len(evs))
	}
	if evs[0].Time.IsZero() {
		t.Error("zero Time was not filled")
	}
	if evs[0].Kind != KindNote || evs[0].Text != "first" {
		t.Errorf("first event = %+v", evs[0])
	}
	if !evs[1].Time.Equal(goldenEvents[0].Time) || evs[1].Task != "1" {
		t.Errorf("second event = %+v", evs[1])
	}
}

func TestRenderLedgerMarkdownGolden(t *testing.T) {
	golden(t, "ledger.md.golden", RenderLedgerMarkdown(goldenEvents))
}

func TestRenderLedgerMarkdownEmpty(t *testing.T) {
	if got := RenderLedgerMarkdown(nil); got != "" {
		t.Errorf("empty render = %q", got)
	}
}

func TestFileName(t *testing.T) {
	tests := []struct {
		step    string
		attempt int
		want    string
	}{
		{"task-a/implement", 1, "task-a__implement"},
		{"task-a/implement", 0, "task-a__implement"},
		{"task-a/implement", 2, "task-a__implement__a2"},
		{"final/commit-3", 3, "final__commit-3__a3"},
		{"plan-review", 1, "plan-review"},
	}
	for _, tt := range tests {
		if got := FileName(tt.step, tt.attempt); got != tt.want {
			t.Errorf("FileName(%q, %d) = %q, want %q", tt.step, tt.attempt, got, tt.want)
		}
	}
}

func TestPathHelpers(t *testing.T) {
	s := Open(t.TempDir(), "20261213-093000-paths")
	tests := []struct{ name, got, want string }{
		{"brief", s.BriefPath("task-a/implement", 2), filepath.Join(s.Dir, "briefs", "task-a__implement__a2.md")},
		{"report", s.ReportPath("final/review", 1), filepath.Join(s.Dir, "reports", "final__review.md")},
		{"package", s.PackagePath("final/review", 1), filepath.Join(s.Dir, "packages", "final__review.md")},
		{"plan copy", s.PlanCopyPath(3), filepath.Join(s.Dir, "plans", "plan-3.md")},
		{"jobs", s.JobsDir(), filepath.Join(s.Dir, "jobs")},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s path = %s, want %s", tt.name, tt.got, tt.want)
		}
	}
}

func TestLedgerCommandMarkdown(t *testing.T) {
	testutil.GitEnv(t)
	repoDir := t.TempDir()
	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := gitx.Open(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewRun(repo.Root, newRunState("20261213-093000-cmd"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range goldenEvents {
		if err := s.AppendLedger(ev); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(repo.Root)

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), []string{"--md"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	golden(t, "ledger.md.golden", out.String())

	out.Reset()
	errb.Reset()
	code = LedgerCommand().Run(context.Background(), []string{"--run", "20261213-093000-cmd"}, &out, &errb)
	if code != 0 {
		t.Fatalf("--run exit %d, stderr %q", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(goldenEvents) {
		t.Fatalf("JSON output has %d lines, want %d", len(lines), len(goldenEvents))
	}
	var first LedgerEvent
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first.Kind != KindCommit {
		t.Errorf("first JSON kind = %q", first.Kind)
	}
}

func TestLedgerCommandNoRun(t *testing.T) {
	testutil.GitEnv(t)
	repoDir := t.TempDir()
	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(repoDir)
	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), nil, &out, &errb)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
	if n := strings.Count(strings.TrimSuffix(errb.String(), "\n"), "\n"); n != 0 {
		t.Errorf("stderr is %d lines, want one: %q", n+1, errb.String())
	}
}

func TestVersionIncrements(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-version"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := s.Update(func(rs *RunState) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	boom := errors.New("boom")
	if err := s.Update(func(rs *RunState) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Update error = %v", err)
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rs.Version != 3 {
		t.Errorf("Version = %d, want 3 (failed Update must not count)", rs.Version)
	}
}

const helperEnv = "SPINDLE_STATE_HELPER_ROOT"

// TestHelperProcess is not a test on its own: the cross-process test re-runs
// this test binary with helperEnv set, and this body does the work.
func TestHelperProcess(t *testing.T) {
	root := os.Getenv(helperEnv)
	if root == "" {
		return
	}
	s := Open(root, os.Getenv("SPINDLE_STATE_HELPER_RUN"))
	for i := 0; i < 25; i++ {
		if err := s.Update(func(rs *RunState) error { rs.FixWaves++; return nil }); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func TestCrossProcessUpdate(t *testing.T) {
	const runID = "20261213-093000-procs"
	root := t.TempDir()
	s, err := NewRun(root, newRunState(runID))
	if err != nil {
		t.Fatal(err)
	}
	var procs []*exec.Cmd
	t.Cleanup(func() {
		// Kill only the processes this test started, by their recorded handles.
		for _, c := range procs {
			if c.Process != nil {
				c.Process.Kill()
			}
		}
	})
	for i := 0; i < 4; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
		cmd.Env = append(os.Environ(), helperEnv+"="+root, "SPINDLE_STATE_HELPER_RUN="+runID)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		procs = append(procs, cmd)
	}
	for _, c := range procs {
		if err := c.Wait(); err != nil {
			t.Fatalf("helper pid %d: %v", c.Process.Pid, err)
		}
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rs.FixWaves != 100 || rs.Version != 100 {
		t.Errorf("FixWaves = %d, Version = %d; want 100 and 100", rs.FixWaves, rs.Version)
	}
}

func TestLedgerTornFinalLine(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-torn"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range goldenEvents[:2] {
		if err := s.AppendLedger(ev); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "ledger.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"time":"2026-12`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	evs, torn, err := s.ReadLedgerTorn()
	if err != nil {
		t.Fatalf("torn final line failed the read: %v", err)
	}
	if len(evs) != 2 || torn != 1 {
		t.Errorf("got %d events, %d torn; want 2 and 1", len(evs), torn)
	}
}

func TestLedgerMalformedMiddleLineSkipped(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-bad"))
	if err != nil {
		t.Fatal(err)
	}
	body := "not json\n" + `{"kind":"note","text":"ok"}` + "\n"
	if err := os.WriteFile(filepath.Join(s.Dir, "ledger.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	evs, torn, err := s.ReadLedgerTorn()
	if err != nil || len(evs) != 1 || torn != 1 {
		t.Errorf("got %d events, %d torn, err %v; want 1, 1, nil", len(evs), torn, err)
	}
}

func TestLedgerAppendAfterTornLine(t *testing.T) {
	s, err := NewRun(t.TempDir(), newRunState("20261213-093000-glue"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLedger(goldenEvents[0]); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "ledger.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"time":"2026-12`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := s.AppendLedger(goldenEvents[1]); err != nil {
		t.Fatal(err)
	}
	evs, torn, err := s.ReadLedgerTorn()
	if err != nil {
		t.Fatalf("read after append over a torn line: %v", err)
	}
	if len(evs) != 2 || torn != 1 {
		t.Errorf("got %d events, %d torn; want 2 and 1", len(evs), torn)
	}
}

func TestWriteFileAtomicReplacesAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFileAtomic(dir, "f.txt", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(dir, "f.txt", []byte("two")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "f.txt"))
	if err != nil || string(b) != "two" {
		t.Fatalf("content = %q, %v; want two", b, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dir holds %v, want only f.txt", names)
	}
}

func TestStepRecordNewFieldsRoundTrip(t *testing.T) {
	rec := &StepRecord{
		ID:       "task-1/review",
		State:    "done",
		Reason:   "tests red",
		Blocks:   []string{"task-2", "task-3"},
		Question: "/run/questions/q-7.toml",
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"reason":"tests red"`, `"blocks":["task-2","task-3"]`, `"question":"/run/questions/q-7.toml"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("JSON %s lacks %s", b, want)
		}
	}
	var got StepRecord
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Reason != rec.Reason || got.Question != rec.Question || !slices.Equal(got.Blocks, rec.Blocks) {
		t.Errorf("round trip = %+v, want %+v", got, rec)
	}

	empty, err := json.Marshal(&StepRecord{ID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"reason"`, `"blocks"`, `"question"`} {
		if strings.Contains(string(empty), key) {
			t.Errorf("empty record JSON %s contains %s; want it omitted", empty, key)
		}
	}
}

var questionEvents = []LedgerEvent{
	{Time: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), Kind: KindNote, Text: "started"},
	{Time: time.Date(2026, 12, 13, 10, 5, 0, 0, time.UTC), Kind: KindQuestion, Task: "2", Text: "which schema?"},
	{Time: time.Date(2026, 12, 13, 10, 9, 0, 0, time.UTC), Kind: KindAnswer, Task: "2", Text: "use v2"},
}

func TestRenderLedgerMarkdownQuestionAnswerGolden(t *testing.T) {
	golden(t, "ledger-questions.md.golden", RenderLedgerMarkdown(questionEvents))
}

func TestQuestionAndAnswerKindsOrderedAfterNote(t *testing.T) {
	if KindQuestion != "question" || KindAnswer != "answer" {
		t.Fatalf("kinds = %q, %q", KindQuestion, KindAnswer)
	}
	out := RenderLedgerMarkdown(questionEvents)
	note := strings.Index(out, "## note")
	question := strings.Index(out, "## question")
	answer := strings.Index(out, "## answer")
	if note < 0 || question <= note || answer <= question {
		t.Errorf("section order wrong:\n%s", out)
	}
}

func TestQuestionAnswerPaths(t *testing.T) {
	s := Open(t.TempDir(), "20261213-093000-qa")
	if got, want := s.QuestionPath("q-7"), filepath.Join(s.Dir, "questions", "q-7.toml"); got != want {
		t.Errorf("QuestionPath = %s, want %s", got, want)
	}
	if got, want := s.AnswerPath("task-a/implement", 1), filepath.Join(s.Dir, "answers", "task-a__implement.md"); got != want {
		t.Errorf("AnswerPath(attempt 1) = %s, want %s", got, want)
	}
	if got, want := s.AnswerPath("task-a/implement", 2), filepath.Join(s.Dir, "answers", "task-a__implement__a2.md"); got != want {
		t.Errorf("AnswerPath(attempt 2) = %s, want %s", got, want)
	}
	if s.AnswerPath("task-a/implement", 1) == s.AnswerPath("task-a/implement", 2) {
		t.Errorf("AnswerPath gives the same path for attempts 1 and 2")
	}
	s.QuestionPath("q-7")
	s.AnswerPath("task-a/implement", 1)
	s.AnswerPath("task-a/implement", 2)
	for _, dir := range []string{"questions", "answers"} {
		if _, err := os.Stat(filepath.Join(s.Dir, dir)); !os.IsNotExist(err) {
			t.Errorf("path helper created %s: %v", dir, err)
		}
	}
}

func TestWriteFileAtomicMode(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFileAtomicMode(dir, "private", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "private")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, err %v", fi.Mode().Perm(), err)
	}
	if err := WriteFileAtomic(dir, "public", []byte("y")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "public")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, err %v", fi.Mode().Perm(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "private")); string(b) != "x" {
		t.Fatalf("content %q", b)
	}
}
