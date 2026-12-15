package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// stallNow is the clock of the recorded states.
var stallNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func stallOpts() Options { return Options{Now: func() time.Time { return stallNow }} }

// copyTree copies dir/sub into root, reporting whether it held any file.
func copyTree(t *testing.T, from, root string) bool {
	t.Helper()
	any := false
	_ = filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(from, p)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
		any = true
		return nil
	})
	return any
}

// loadStall materializes the recorded state testdata/stalls/<name>: the repo
// files and plan are committed (the base commit), the commit files are
// committed after it, the work files stay dirty, and state.json is stored as
// the active run with its placeholders replaced.
func loadStall(t *testing.T, name string) *env {
	t.Helper()
	e := newEnv(t)
	dir := filepath.Join(testdataDir, "stalls", name)
	copyTree(t, filepath.Join(dir, "repo"), e.root)
	plan, err := os.ReadFile(filepath.Join(dir, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	e.write("plan.md", string(plan))
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "baseline")
	base := e.git("rev-parse", "HEAD")
	oldTree := e.git("rev-parse", "HEAD^{tree}")
	if copyTree(t, filepath.Join(dir, "commit"), e.root) {
		e.git("add", "-A")
		e.git("commit", "-q", "-m", "committed work")
	}
	copyTree(t, filepath.Join(dir, "work"), e.root)
	tree, err := gitTree(e.root)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := planHash(filepath.Join(e.root, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rs state.RunState
	if err := json.Unmarshal(raw, &rs); err != nil {
		t.Fatal(err)
	}
	store := state.Open(e.root, rs.ID)
	text := string(raw)
	for k, v := range map[string]string{"__TREE__": tree, "__OLDTREE__": oldTree, "__BASE__": base,
		"__PLAN__": filepath.Join(e.root, "plan.md"), "__HASH__": hash, "__QUESTION__": store.QuestionPath("which-db")} {
		text = strings.ReplaceAll(text, k, v)
	}
	rs = state.RunState{}
	if err := json.Unmarshal([]byte(text), &rs); err != nil {
		t.Fatal(err)
	}
	st, err := state.NewRun(e.root, &rs)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"questions", "answers"} {
		_ = os.MkdirAll(filepath.Join(st.Dir, d), 0o755)
	}
	if strings.Contains(string(raw), "__QUESTION__") {
		if err := os.WriteFile(st.QuestionPath("which-db"), []byte(validQuestion("which-db")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func stallExpected(t *testing.T, name, file, got string) {
	t.Helper()
	path := filepath.Join(testdataDir, "stalls", name, file)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s/%s differs.\n--- want\n%s\n--- got\n%s", name, file, want, got)
	}
}

func (e *env) nextAt(now time.Time) graph.Decision {
	e.t.Helper()
	d, err := Next(context.Background(), e.root, Options{Now: func() time.Time { return now }})
	if err != nil {
		e.t.Fatalf("Next: %v", err)
	}
	return d
}

func (e *env) stallNext() graph.Decision { return e.nextAt(stallNow) }

func idsEqual(t *testing.T, e *env, d graph.Decision, want ...string) {
	t.Helper()
	if got := strings.Join(e.ids(d), ","); got != strings.Join(want, ",") {
		t.Errorf("ready %s, want %s (waiting %v)", got, strings.Join(want, ","), d.Waiting)
	}
}

// startSleeper starts a real job that sleeps and registers its cleanup.
func (e *env) startSleeper(step string, budget time.Duration) jobs.Job {
	e.t.Helper()
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), step, []string{"sleep", "30"}, e.root, tree, budget)
	if err != nil {
		e.t.Fatal(err)
	}
	waitFor(e.t, "child start", func() bool {
		got, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && got.PID > 0
	})
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	return got
}

// 1. A fix wave finished and the refactor review is stale. The refactor
// passed before the wave, so it is not issued again (R11): the wave commits
// and the gates run, with no refactor re-review.
func TestStallGatesBeforeRereview(t *testing.T) {
	e := loadStall(t, "gates-before-rereview")
	// The fixture's wave record has no base tree; the engine records the tree
	// a wave starts on at dispatch, here the baseline before the work.
	st, _ := e.rs()
	base := e.git("rev-parse", "HEAD~1^{tree}")
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["final/fix-1"].BaseTree = base
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d := e.stallNext()
	idsEqual(t, e, d, "gate/lint")
	stallExpected(t, "gates-before-rereview", "expected.txt", e.text(d))
	if strings.Contains(e.text(d), "final/refactor") {
		t.Error("the passed refactor was issued again")
	}
	// The fixture's wave edits are already in HEAD, so the commit step
	// records done with nothing new to commit.
	_, rs := e.rs()
	if r := rs.Steps["final/commit-1"]; r == nil || r.State != state.StepDone {
		t.Errorf("final/commit-1 = %+v, want done", r)
	}
}

// 2. A job past its deadline gives a chase step, not WAIT.
func TestStallEndlessWait(t *testing.T) {
	e := loadStall(t, "endless-wait")
	e.startSleeper("task-1/code-check", time.Second)
	d := e.nextAt(time.Now().UTC().Add(time.Hour))
	if len(d.Ready) != 1 || !strings.HasPrefix(d.Ready[0].Step.ID, "job-") || !strings.HasSuffix(d.Ready[0].Step.ID, "/chase") {
		t.Fatalf("ready %v waiting %v", e.ids(d), d.Waiting)
	}
	if strings.Contains(e.text(d), "WAIT") {
		t.Error("WAIT printed")
	}
	stallExpected(t, "endless-wait", "expected.txt", e.text(d))
}

// 3. A repo gate of a class in the diff is emitted before finish.
func TestStallSkippedRepoGate(t *testing.T) {
	e := loadStall(t, "skipped-repo-gate")
	d := e.stallNext()
	idsEqual(t, e, d, "gate/icons")
	stallExpected(t, "skipped-repo-gate", "expected.txt", e.text(d))
}

// 4. Final correctness and refactor reviews come together.
func TestStallSequentialFinalChecks(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	d := e.stallNext()
	idsEqual(t, e, d, "final/review", "final/refactor")
	stallExpected(t, "sequential-final-checks", "expected.txt", e.text(d))
}

// 5. check exits 2 while a step is ready. While only a job runs it exits 2
// until a spindle wait is armed, then 0 (R14).
func TestStallIdleWhileReady(t *testing.T) {
	e := loadStall(t, "idle-while-ready")
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := CheckCommand().Run(context.Background(), nil, &out, &errb); code != 2 || out.String() != "run spindle next\n" {
		t.Fatalf("ready state: check exit %d %q", code, out.String())
	}
	e.startSleeper("task-1/code-check", time.Hour)
	if code, out := checkExit(t, e); code != 2 || out != idleLine+"\n" {
		t.Errorf("job running, no wait armed: check exit %d %q", code, out)
	}
	e.armWait()
	if code, out := checkExit(t, e); code != 0 || out != "" {
		t.Errorf("job running, wait armed: check exit %d %q", code, out)
	}
	d := e.stallNext()
	if len(d.Ready) != 0 || len(d.Waiting) != 1 || !strings.HasPrefix(e.norm(d.Waiting[0]), "task-1/code-check: job <job> running") {
		t.Fatalf("ready %v waiting %v", e.ids(d), d.Waiting)
	}
	stallExpected(t, "idle-while-ready", "expected.txt", e.text(d))
}

// 6. check never marks a step running.
func TestStallCheckDoesNotMark(t *testing.T) {
	e := loadStall(t, "check-does-not-mark")
	before := e.fileState()
	for i := 0; i < 2; i++ {
		d, err := Check(context.Background(), e.root, stallOpts())
		if err != nil {
			t.Fatal(err)
		}
		idsEqual(t, e, d, "task-1/implement", "task-2/implement")
	}
	if after := e.fileState(); after["state"] != before["state"] {
		t.Error("check changed state.json")
	}
	d := e.stallNext()
	idsEqual(t, e, d, "task-1/implement", "task-2/implement")
	stallExpected(t, "check-does-not-mark", "expected.txt", e.text(d))
	_, rs := e.rs()
	if rs.Steps["task-1/implement"] == nil || rs.Steps["task-1/implement"].State != "running" {
		t.Error("next did not mark the step")
	}
}

// 7. A changed plan re-runs the plan review; ticking a box is not drift.
func TestStallPlanDrift(t *testing.T) {
	e := loadStall(t, "plan-drift")
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	if err := os.WriteFile(plan, bytes.Replace(b, []byte("- [ ] do it"), []byte("- [x] do it"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	d := e.stallNext()
	idsEqual(t, e, d, "task-1/implement", "task-2/implement")
	st, _ := e.rs()
	if _, err := os.Stat(st.PlanCopyPath(2)); err == nil {
		t.Fatal("ticking a box counted as drift")
	}
	if err := os.WriteFile(plan, append(b, []byte("\n#### One more sentence.\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	d = e.stallNext()
	idsEqual(t, e, d, "plan-review")
	stallExpected(t, "plan-drift", "expected.txt", e.text(d))
	if _, err := os.Stat(st.PlanCopyPath(2)); err != nil {
		t.Errorf("plans/plan-2.md: %v", err)
	}
	if !e.hasLedger("plan-drift", "version 2") {
		t.Error("no plan-drift event")
	}
	_, rs := e.rs()
	if rs.PlanVersion != 2 || rs.PlanReviews != 1 {
		t.Errorf("version %d reviews %d", rs.PlanVersion, rs.PlanReviews)
	}
}

// 8. A plan review that fixes the plan runs once more, then the run moves on.
func TestStallPlanReviewFixedBounded(t *testing.T) {
	e := loadStall(t, "plan-review-fixed-bounded")
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	edit := func(s string) {
		b = append(b, []byte(s)...)
		if err := os.WriteFile(plan, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, rs := e.rs()
	report := func() {
		if err := os.WriteFile(st.ReportPath("plan-review", rs.Steps["plan-review"].Attempt), []byte("+++\nstatus = \"fixed\"\n+++\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit("\n#### fix one\n")
	report()
	if err := Done(context.Background(), e.root, "plan-review", "", DoneOpts{}, stallOpts()); err != nil {
		t.Fatal(err)
	}
	d := e.stallNext()
	idsEqual(t, e, d, "plan-review")
	stallExpected(t, "plan-review-fixed-bounded", "expected.txt", e.text(d))
	_, rs = e.rs()
	edit("\n#### fix two\n")
	report()
	if err := Done(context.Background(), e.root, "plan-review", "", DoneOpts{}, stallOpts()); err != nil {
		t.Fatal(err)
	}
	d = e.stallNext()
	for _, id := range e.ids(d) {
		if id == "plan-review" {
			t.Fatal("plan review ran a third time")
		}
	}
	_, rs = e.rs()
	if rs.Steps["batches"] == nil || rs.Steps["batches"].State != "done" || rs.PlanReviews != 2 {
		t.Errorf("batches %+v reviews %d", rs.Steps["batches"], rs.PlanReviews)
	}
	idsEqual(t, e, d, "task-1/implement", "task-2/implement")
}

// 9. A queued job waits (no chase) until queue_minutes, then is chased.
func TestStallQueuedJobWaits(t *testing.T) {
	e := loadStall(t, "queued-job-waits")
	t.Setenv("SPINDLE_TEST_ADMIT", "block")
	st, rs := e.rs()
	tree, _ := gitTree(e.root)
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), "task-1/code-check", []string{"true"}, e.root, tree, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Stop(st.JobsDir(), j.ID) })
	waitFor(t, "queued", func() bool {
		got, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && got.QueuedAt != nil
	})
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	if err := jobs.SetQueueReason(&got, "low memory"); err != nil {
		t.Fatal(err)
	}
	d := e.nextAt(got.QueuedAt.Add(10 * time.Minute))
	if len(d.Ready) != 0 || len(d.Waiting) != 1 || e.norm(d.Waiting[0]) != "task-1/code-check: queued (low memory)" {
		t.Fatalf("ready %v waiting %v", e.ids(d), d.Waiting)
	}
	stallExpected(t, "queued-job-waits", "expected.txt", e.text(d))
	d = e.nextAt(got.QueuedAt.Add(31 * time.Minute))
	if len(d.Ready) != 1 || d.Ready[0].Step.ID != "job-"+j.ID+"/chase" {
		t.Fatalf("after queue_minutes: ready %v waiting %v", e.ids(d), d.Waiting)
	}
	stallExpected(t, "queued-job-waits", "expected-chase.txt", e.text(d))
}

// 10. Infrastructure exits record no result; the second one asks the human.
func TestStallInfraExit(t *testing.T) {
	e := loadStall(t, "infra-exit")
	d := e.stallNext()
	idsEqual(t, e, d, "task-1/code-check")
	e.runCmd("task-1/code-check", "exit 125")
	d = e.stallNext()
	idsEqual(t, e, d, "task-1/code-check")
	_, rs := e.rs()
	if rs.Steps["task-1/code-check"] != nil || rs.Items["1"].Rounds != 0 {
		t.Errorf("an infrastructure exit recorded a result: %+v rounds %d", rs.Steps["task-1/code-check"], rs.Items["1"].Rounds)
	}
	e.runCmd("task-1/code-check", "kill -9 $$")
	d = e.stallNext()
	idsEqual(t, e, d, "human/job-task-1/code-check")
	stallExpected(t, "infra-exit", "expected.txt", e.text(d))
	// The human's answer wipes the count: the step runs again.
	q := e.write("q.toml", validQuestion("job-down"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "human/job-task-1/code-check"}, stallOpts()); err != nil {
		t.Fatal(err)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	if err := Done(context.Background(), e.root, "human/job-task-1/code-check", model.StatusAnswered, DoneOpts{ReportFile: ans}, Options{Now: func() time.Time { return stallNow.Add(time.Minute) }}); err != nil {
		t.Fatal(err)
	}
	d = e.nextAt(stallNow.Add(2 * time.Minute))
	idsEqual(t, e, d, "task-1/code-check")
	e.runCmd("task-1/code-check", "true")
	d = e.nextAt(stallNow.Add(3 * time.Minute))
	idsEqual(t, e, d, "task-1/review")
}

// 11. A question never blocks the run; check-ask refuses a blocking one while
// the run can progress.
func TestStallAskDoesNotBlock(t *testing.T) {
	checkAsk := func(t *testing.T, e *env) (int, string, string) {
		t.Chdir(e.root)
		var out, errb bytes.Buffer
		code := CheckAskCommand().Run(context.Background(), nil, &out, &errb)
		return code, out.String(), errb.String()
	}
	slow := checkAskBudget
	defer func() { checkAskBudget = slow }()

	t.Run("ready steps", func(t *testing.T) {
		checkAskBudget = 30 * time.Second
		e := loadStall(t, "ask-does-not-block")
		code, _, errs := checkAsk(t, e)
		if code != 2 || errs != "ask through spindle ask; the run can still progress:\ntask-1/implement\ntask-2/implement\n" {
			t.Errorf("check-ask: %d %q", code, errs)
		}
		d := e.stallNext()
		idsEqual(t, e, d, "task-1/implement", "task-2/implement")
		stallExpected(t, "ask-does-not-block", "expected.txt", e.text(d))
	})
	t.Run("review running", func(t *testing.T) {
		e := loadStall(t, "ask-review-running")
		old := checkAskPass
		checkAskPass = func(context.Context, string, Options) (graph.Decision, error) {
			return graph.Decision{}, errors.New("the fast path must not run a check")
		}
		defer func() { checkAskPass = old }()
		code, _, errs := checkAsk(t, e)
		if code != 2 || errs != "ask through spindle ask; the run can still progress:\ntask-1/review\ntask-2/review\n" {
			t.Errorf("check-ask: %d %q", code, errs)
		}
	})
	// hooks/run-hook keys its lead line on this phrase.
	if !strings.Contains(idleLine, "no spindle wait is armed") {
		t.Fatalf("idleLine %q lost the phrase hooks/run-hook matches", idleLine)
	}
	t.Run("only a question", func(t *testing.T) {
		checkAskBudget = 30 * time.Second
		e := loadStall(t, "ask-only-question")
		if code, out, errs := checkAsk(t, e); code != 0 || out != "" || errs != "" {
			t.Errorf("check-ask: %d %q %q", code, out, errs)
		}
		d := e.stallNext()
		if len(d.Ready) != 0 || len(d.Waiting) != 1 || d.Waiting[0] != "human/plan-review: waiting for answer" {
			t.Fatalf("ready %v waiting %v", e.ids(d), d.Waiting)
		}
		stallExpected(t, "ask-only-question", "expected.txt", e.text(d))
	})
	t.Run("alive job", func(t *testing.T) {
		e := loadStall(t, "idle-while-ready")
		e.startSleeper("task-1/code-check", time.Hour)
		old := checkAskPass
		checkAskPass = func(context.Context, string, Options) (graph.Decision, error) {
			return graph.Decision{}, errors.New("the fast path must not run a check")
		}
		defer func() { checkAskPass = old }()
		code, _, errs := checkAsk(t, e)
		if code != 2 || errs != "ask through spindle ask; the run can still progress:\ntask-1/code-check\n" {
			t.Errorf("check-ask: %d %q", code, errs)
		}
	})
	t.Run("slow check fails open", func(t *testing.T) {
		checkAskBudget = 200 * time.Millisecond
		e := loadStall(t, "ask-does-not-block")
		old := checkAskPass
		checkAskPass = func(ctx context.Context, _ string, _ Options) (graph.Decision, error) {
			<-ctx.Done()
			return graph.Decision{}, io.EOF
		}
		defer func() { checkAskPass = old }()
		code, _, errs := checkAsk(t, e)
		if code != 0 || errs != "spindle check-ask: check exceeded 200ms; allowing\n" {
			t.Errorf("check-ask: %d %q", code, errs)
		}
		began := time.Now()
		if _, err := CheckAsk(context.Background(), e.root, stallOpts()); !errors.Is(err, errCheckAskTimeout) {
			t.Errorf("timeout error: %v", err)
		}
		// Invariant 7: the whole hook, unwind included, stays near 200 ms. The
		// ceiling is generous for a loaded machine.
		if d := time.Since(began); d > 2*time.Second {
			t.Errorf("check-ask took %s, want about %s", d, checkAskBudget)
		}
	})
	t.Run("no run and finished run", func(t *testing.T) {
		e := newEnv(t)
		if code, out, errs := checkAsk(t, e); code != 0 || out != "" || errs != "" {
			t.Errorf("no run: %d %q %q", code, out, errs)
		}
		_ = gitx.Open
	})
}

// checkExit runs spindle check in e's repo and returns its exit code and
// stdout.
func checkExit(t *testing.T, e *env) (int, string) {
	t.Helper()
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	code := CheckCommand().Run(context.Background(), nil, &out, &errb)
	return code, out.String()
}

// startWaitProc starts a live process that stands in for a spindle wait.
// The test kills it by its recorded PID at cleanup.
func startWaitProc(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// writeWaitLock writes body into the run's wait.lock, as a wake wait does.
func (e *env) writeWaitLock(body string) {
	e.t.Helper()
	st, _ := e.rs()
	if err := os.WriteFile(filepath.Join(st.Dir, "wait.lock"), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// armWait records a live stand-in process as the run's wake wait and
// returns it.
func (e *env) armWait() *exec.Cmd {
	e.t.Helper()
	cmd := startWaitProc(e.t)
	e.writeWaitLock(waitRecord(cmd.Process.Pid))
	return cmd
}

// R14 (gaps 88b, 100): the Stop hook refuses an idle turn end unless a
// spindle wait is armed or only human steps are open.
func TestStallIdleGuard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in wait uses sleep and SIGKILL")
	}
	t.Run("only a question", func(t *testing.T) {
		e := loadStall(t, "ask-only-question")
		if code, out := checkExit(t, e); code != 0 || out != "" {
			t.Errorf("only a human step open: check exit %d %q", code, out)
		}
	})
	t.Run("nothing open", func(t *testing.T) {
		e := loadStall(t, "ask-only-question")
		st, _ := e.rs()
		if err := st.Update(func(rs *state.RunState) error {
			for _, r := range rs.Steps {
				if r.State == state.StepRunning {
					r.State = state.StepDone
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		t.Chdir(e.root)
		if idle(e.root, graph.Decision{}) {
			t.Errorf("nothing open and no wait: idle guard holds the turn")
		}
	})
	t.Run("question and a job", func(t *testing.T) {
		e := loadStall(t, "ask-only-question")
		e.startSleeper("task-1/code-check", time.Hour)
		if code, out := checkExit(t, e); code != 2 || out != idleLine+"\n" {
			t.Errorf("human step and a job, no wait: check exit %d %q", code, out)
		}
		e.armWait()
		if code, out := checkExit(t, e); code != 0 {
			t.Errorf("human step and a job, wait armed: check exit %d %q", code, out)
		}
	})
	t.Run("crashed wait", func(t *testing.T) {
		e := loadStall(t, "idle-while-ready")
		e.startSleeper("task-1/code-check", time.Hour)
		cmd := e.armWait()
		if code, _ := checkExit(t, e); code != 0 {
			t.Fatalf("wait armed: check exit %d", code)
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		// The record stays in wait.lock; its pid no longer runs.
		if code, out := checkExit(t, e); code != 2 || out != idleLine+"\n" {
			t.Errorf("crashed wait: check exit %d %q", code, out)
		}
	})
	t.Run("reused pid", func(t *testing.T) {
		e := loadStall(t, "idle-while-ready")
		e.startSleeper("task-1/code-check", time.Hour)
		// A live pid with another start token is not the wait.
		cmd := startWaitProc(t)
		e.writeWaitLock(strconv.Itoa(cmd.Process.Pid) + " 1\n")
		if code, out := checkExit(t, e); code != 2 || out != idleLine+"\n" {
			t.Errorf("reused pid: check exit %d %q", code, out)
		}
		// A record without a start token, from before R14, is not proof either.
		e.writeWaitLock(strconv.Itoa(cmd.Process.Pid) + "\n")
		if code, _ := checkExit(t, e); code != 2 {
			t.Errorf("pid without token: check exit %d", code)
		}
	})
	t.Run("agent step runs", func(t *testing.T) {
		e := loadStall(t, "ask-review-running")
		if code, out := checkExit(t, e); code != 0 || out != "" {
			t.Errorf("agent step running: check exit %d %q", code, out)
		}
	})
	t.Run("check reads only", func(t *testing.T) {
		e := loadStall(t, "idle-while-ready")
		e.startSleeper("task-1/code-check", time.Hour)
		st, _ := e.rs()
		lock := filepath.Join(st.Dir, "wait.lock")
		checkExit(t, e)
		if _, err := os.Stat(lock); !os.IsNotExist(err) {
			t.Errorf("check created wait.lock: %v", err)
		}
	})
}
