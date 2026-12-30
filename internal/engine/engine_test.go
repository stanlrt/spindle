package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/admit"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/stamp"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/status"
	"github.com/stanlrt/spindle/internal/workspace"
)

// testdataDir is the absolute testdata directory: tests change directory.
var testdataDir string

var update = flag.Bool("update", false, "update golden files")

func TestMain(m *testing.M) {
	// No child may inherit a descriptor the test binary got from its parent
	// (a lock fd of the machine's go-heavy lock, for one).
	markTestFdsCloseOnExec()
	if os.Getenv("SPINDLE_TEST_SUPERVISE") == "1" {
		n := len(os.Args)
		os.Unsetenv("SPINDLE_TEST_SUPERVISE")
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		var o jobs.Options
		if os.Getenv("SPINDLE_TEST_ADMIT") == "block" {
			o.Admit = func(ctx context.Context, j *jobs.Job) error {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		code := o.Supervise(ctx, os.Args[n-2], os.Args[n-1])
		stop()
		os.Exit(code)
	}
	testdataDir, _ = filepath.Abs("testdata")
	// The lock helper child re-runs TestMain. It inherits the parent's HOME
	// and must not create or remove a home of its own.
	home := os.Getenv("HOME")
	ownHome := ""
	if os.Getenv(holdWaitLockEnv) == "" {
		var err error
		if home, err = os.MkdirTemp("", "engine-test-home-"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		ownHome = home
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
		"XDG_CONFIG_HOME": home, "HOME": home,
	} {
		os.Setenv(k, v)
	}
	jobOptions.SupervisorCommand = func(jobsDir, id string) (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^$", "--", jobsDir, id)
		cmd.Env = append(os.Environ(), "SPINDLE_TEST_SUPERVISE=1")
		return cmd, nil
	}
	hostSample = func() (admit.Sample, error) {
		return admit.Sample{Cores: 4, Load1: 0, MemTotalKB: 8 << 20, MemAvailableKB: 6 << 20, CPUPressure10: -1, MemPressure10: -1}, nil
	}
	code := m.Run()
	if left := survivors(); len(left) > 0 {
		fmt.Fprintf(os.Stderr, "engine tests left processes behind: %s\n", strings.Join(left, ", "))
		code = 1
	}
	if ownHome != "" {
		os.RemoveAll(ownHome)
	}
	os.Exit(code)
}

// registry of every process and job the tests start, checked after m.Run.
var tracked struct {
	sync.Mutex
	procs [][3]string // pid, start token, what
	jobs  [][2]string // jobs dir, id
}

func trackProc(pid int, start, what string) {
	tracked.Lock()
	defer tracked.Unlock()
	tracked.procs = append(tracked.procs, [3]string{strconv.Itoa(pid), start, what})
}

// jobOptions starts the tests' jobs; TestMain sets its supervisor command.
var jobOptions jobs.Options

// startTracked starts a job and records it for the survivor check.
func startTracked(jobsDir, run, step string, argv []string, dir, tree string, d time.Duration) (*jobs.Job, error) {
	j, err := jobOptions.Start(jobsDir, run, step, argv, dir, tree, d)
	if err == nil {
		tracked.Lock()
		tracked.jobs = append(tracked.jobs, [2]string{jobsDir, j.ID})
		tracked.Unlock()
	}
	return j, err
}

// survivors lists recorded processes still alive, and kills them by recorded
// pid and start token.
func survivors() []string {
	tracked.Lock()
	defer tracked.Unlock()
	var left []string
	kill := func(pid int, start, what string) {
		if pid > 0 && jobs.PIDAlive(pid, start) {
			left = append(left, fmt.Sprintf("%s pid %d", what, pid))
			killPID(pid)
		}
	}
	for _, p := range tracked.procs {
		pid, _ := strconv.Atoi(p[0])
		kill(pid, p[1], p[2])
	}
	for _, j := range tracked.jobs {
		rec, err := jobs.Get(j[0], j[1])
		if err != nil {
			continue
		}
		kill(rec.PID, rec.ChildStart, "job "+rec.ID+" child")
		kill(rec.SupervisorPID, rec.SupervisorStart, "job "+rec.ID+" supervisor")
	}
	return left
}

// env is a temp repo plus a clock the test advances.
type env struct {
	t     *testing.T
	root  string
	clock time.Time
}

func (e *env) opts() Options {
	e.clock = e.clock.Add(time.Minute)
	c := e.clock
	return Options{Now: func() time.Time { return c }}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *env) git(args ...string) string { return gitIn(e.t, e.root, args...) }

func newEnv(t *testing.T) *env {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// planText points every plan at this settled spec.
	if err := os.WriteFile(filepath.Join(root, "spec.md"), []byte("# Spec\n\n## Decisions\n\n- demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "-m", "init")
	e := &env{t: t, root: root, clock: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}
	t.Cleanup(func() { e.stopJobs() })
	return e
}

func (e *env) write(rel, content string) string {
	e.t.Helper()
	p := filepath.Join(e.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// planText builds a plan file. Each task is {id, title, files, extra} where
// extra is more TOML lines of the spindle-task block.
type tk struct {
	id, title, files, extra string
}

func planText(typ, slug string, tasks ...tk) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Demo plan\n\n**Goal:** demo\n**Spec:** `spec.md`\n\n```spindle-run\ntype = %q\nslug = %q\n```\n\n", typ, slug)
	for _, t := range tasks {
		depth := strings.Count(t.id, ".") + 2
		fmt.Fprintf(&b, "%s Task %s: %s\n\n- [ ] do it\n\n```spindle-task\nid = %q\n%s%s```\n\n", strings.Repeat("#", depth), t.id, t.title, t.id, t.files, t.extra)
	}
	return b.String()
}

func files(names ...string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return "files = [" + strings.Join(q, ", ") + "]\n"
}

// store returns the active store and state.
func (e *env) rs() (*state.Store, *state.RunState) {
	e.t.Helper()
	st, err := state.Active(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	rs, err := st.Load()
	if err != nil {
		e.t.Fatal(err)
	}
	return st, rs
}

func (e *env) next() graph.Decision {
	e.t.Helper()
	d, err := Next(context.Background(), e.root, e.opts())
	if err != nil {
		e.t.Fatalf("Next: %v", err)
	}
	return d
}

func (e *env) check() graph.Decision {
	e.t.Helper()
	d, err := Check(context.Background(), e.root, e.opts())
	if err != nil {
		e.t.Fatalf("Check: %v", err)
	}
	return d
}

func (e *env) done(step string, status model.Status, o DoneOpts) error {
	e.t.Helper()
	return Done(context.Background(), e.root, step, status, o, e.opts())
}

func (e *env) mustDone(step string, status model.Status, o DoneOpts) {
	e.t.Helper()
	if err := e.done(step, status, o); err != nil {
		e.t.Fatalf("Done %s: %v", step, err)
	}
}

func (e *env) ids(d graph.Decision) []string {
	var out []string
	for _, a := range d.Ready {
		out = append(out, a.Step.ID)
	}
	return out
}

func (e *env) step(d graph.Decision, id string) model.Step {
	e.t.Helper()
	for _, a := range d.Ready {
		if a.Step.ID == id {
			return a.Step
		}
	}
	e.t.Fatalf("step %s not ready; ready: %v waiting: %v", id, e.ids(d), d.Waiting)
	return model.Step{}
}

// reportFor writes the report of an emitted agent step.
func (e *env) reportFor(s model.Step, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.Report), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(s.Report, []byte("+++\n"+body+"+++\n\nnotes\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

const writerDone = "status = \"done\"\ntests = \"go test\"\n"
const reviewPass = "status = \"pass\"\n"

// agentDone writes a report and records the step.
func (e *env) agentDone(d graph.Decision, id, body string) {
	e.t.Helper()
	s := e.step(d, id)
	e.reportFor(s, body)
	e.mustDone(id, "", DoneOpts{})
}

// runCmd starts a real job for a command step with the shell command cmd and
// waits for it to end.
func (e *env) runCmd(step, cmd string) jobs.Job {
	e.t.Helper()
	st, rs := e.rs()
	tree, err := gitTree(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), step, []string{"sh", "-c", cmd}, e.root, tree, 5*time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	waitFor(e.t, "job end", func() bool {
		got, err := jobs.Get(st.JobsDir(), j.ID)
		return err == nil && got.Ended != nil
	})
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	return got
}

func gitTree(root string) (string, error) {
	r, err := gitx.Open(root)
	if err != nil {
		return "", err
	}
	return r.Snapshot(context.Background())
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stopJobs stops every alive job of the repo, by recorded id only, in every
// run's jobs dir and in the scratch jobs dir, current or not. Then it waits
// until the supervisor of every listed job, ended or not, has exited:
// jobs.Alive is false as soon as Ended is set, while the supervisor can still
// write to the jobs dir. newEnv registers this after its t.TempDir, and
// cleanups run last-in first-out, so the wait ends before the dir removal.
func (e *env) stopJobs() {
	dirs, _ := filepath.Glob(filepath.Join(e.root, workspace.Dir, "runs", "*", "jobs"))
	if scratch, err := workspaceScratch(e.root); err == nil {
		dirs = append(dirs, filepath.Join(scratch, "jobs"))
	}
	var all []jobs.Job
	for _, dir := range dirs {
		list, _ := jobs.List(dir)
		for _, j := range list {
			if jobs.Alive(j) {
				_ = jobs.Stop(dir, j.ID)
			}
		}
		for _, j := range list {
			if got, err := jobs.Get(dir, j.ID); err == nil {
				j = got
			}
			if j.SupervisorPID != 0 {
				all = append(all, j)
			}
		}
	}
	for _, j := range all {
		waitFor(e.t, "supervisor of "+j.ID+" to exit", func() bool {
			return !jobs.PIDAlive(j.SupervisorPID, j.SupervisorStart)
		})
	}
}

var (
	jobIDRE  = regexp.MustCompile(`\bj[0-9a-z]{6,}\b`)
	runIDRE  = regexp.MustCompile(`\b\d{8}-\d{6}-[a-z0-9-]+`)
	shaLineE = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
)

// norm replaces the temp root and job ids so output compares across runs.
func (e *env) norm(s string) string {
	s = strings.ReplaceAll(s, e.root, "<root>")
	return jobIDRE.ReplaceAllString(s, "<job>")
}

func (e *env) text(d graph.Decision) string {
	var b bytes.Buffer
	writeText(&b, d)
	return e.norm(b.String())
}

// golden compares got with testdata/golden/<name>.txt.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join(testdataDir, "golden", name+".txt")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update)", path, err)
	}
	if string(want) != got {
		t.Errorf("golden %s differs.\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

// ---- start, new, plan check ----

func (e *env) start(planPath string, quick bool, replace bool) (*state.Store, error) {
	e.t.Helper()
	return Start(context.Background(), e.root, planPath, quick, "lbl", replace, e.opts())
}

func (e *env) quickPlan() string {
	return e.write(".spindle/scratch/quick-feat-demo.md", planText("feat", "demo", tk{"1", "Add a", files("a.txt"), "test = \"true\"\nrisk = []\n"}))
}

func TestStartQuick(t *testing.T) {
	e := newEnv(t)
	plan := e.quickPlan()
	st, err := e.start(plan, true, false)
	if err != nil {
		t.Fatal(err)
	}
	_, rs := e.rs()
	if rs.Mode != "quick" || rs.PlanPath != st.PlanCopyPath(1) || rs.PlanVersion != 1 || rs.PlanHash == "" {
		t.Errorf("state: %+v", rs)
	}
	if rs.Branch != "feat/demo" || e.git("rev-parse", "--abbrev-ref", "HEAD") != "feat/demo" {
		t.Errorf("branch %q", rs.Branch)
	}
	if rs.BaseCommit != e.git("rev-parse", "HEAD") {
		t.Error("base commit")
	}
	if _, err := os.Stat(st.PlanCopyPath(1)); err != nil {
		t.Error(err)
	}
	if rs.Label != "lbl" {
		t.Error("label")
	}
	if !strings.HasPrefix(rs.ID, "20261213-000100-demo") {
		t.Errorf("run id %s", rs.ID)
	}
	if _, err := e.start(plan, true, false); err == nil || !strings.Contains(err.Error(), "active and unfinished") {
		t.Errorf("second start: %v", err)
	}
	old := rs.ID
	if _, err := e.start(plan, true, true); err != nil {
		t.Fatal(err)
	}
	_, rs2 := e.rs()
	if rs2.ID == old || rs2.Branch != "feat/demo" {
		t.Errorf("replaced run %+v", rs2)
	}
	prev, _ := state.Open(e.root, old).Load()
	if prev.Outcome != "abandoned" || prev.Finished == nil {
		t.Errorf("old run %+v", prev)
	}
}

func TestStartBranchSuffixAndDetached(t *testing.T) {
	e := newEnv(t)
	e.git("branch", "feat/demo")
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	if got := e.git("rev-parse", "--abbrev-ref", "HEAD"); got != "feat/demo-2" {
		t.Errorf("branch %s", got)
	}
	// A non-main branch is kept.
	e2 := newEnv(t)
	e2.git("switch", "-c", "mine")
	if _, err := e2.start(e2.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	if got := e2.git("rev-parse", "--abbrev-ref", "HEAD"); got != "mine" {
		t.Errorf("branch %s", got)
	}
	// Detached HEAD gets a branch.
	e3 := newEnv(t)
	e3.git("checkout", "-q", "--detach")
	if _, err := e3.start(e3.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	if got := e3.git("rev-parse", "--abbrev-ref", "HEAD"); got != "feat/demo" {
		t.Errorf("branch %s", got)
	}
}

func TestStartRejectsBadPlans(t *testing.T) {
	e := newEnv(t)
	bad := e.write("bad.md", "no block here\n")
	if _, err := e.start(bad, false, false); err == nil || !strings.Contains(err.Error(), "bad.md:1") {
		t.Errorf("parse error: %v", err)
	}
	two := e.write("two.md", planText("feat", "demo", tk{"1", "A", files("a"), "test = \"true\"\n"}, tk{"2", "B", files("b"), "test = \"true\"\n"}))
	if _, err := e.start(two, true, false); err == nil || !strings.Contains(err.Error(), "one-task") {
		t.Errorf("quick with two tasks: %v", err)
	}
	e.write("docs/spindle/2026-12-13-feat-other/plan.md", planText("feat", "demo", tk{"1", "A", files("a"), "test = \"true\"\n"}))
	if _, err := e.start(filepath.Join(e.root, "docs/spindle/2026-12-13-feat-other/plan.md"), false, false); err == nil || !strings.Contains(err.Error(), "change folder") {
		t.Errorf("folder mismatch: %v", err)
	}
}

// TestStartRefusesUnsettledSpec covers spec R4: start refuses a plan whose
// spec is missing or still has open questions; a quick plan needs none.
func TestStartRefusesUnsettledSpec(t *testing.T) {
	one := tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"}
	two := tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}
	withSpec := func(line string) string {
		return strings.Replace(planText("feat", "demo", one, two), "**Spec:** `spec.md`", line, 1)
	}
	e := newEnv(t)
	missing := e.write("missing.md", withSpec("**Spec:** `docs/none.md`"))
	if _, err := e.start(missing, false, false); err == nil || !strings.Contains(err.Error(), "spec docs/none.md does not exist") {
		t.Errorf("missing spec: %v", err)
	}
	e.write("docs/open.md", "# S\n\n## Open questions\n\n- Which port?\n")
	open := e.write("open.md", withSpec("**Spec:** `docs/open.md`"))
	if _, err := e.start(open, false, false); err == nil || !strings.Contains(err.Error(), "docs/open.md:5: open question") ||
		!strings.Contains(err.Error(), "move them to ## Decisions, or remove the section") {
		t.Errorf("open questions: %v", err)
	}
	none := e.write("none.md", withSpec(""))
	if _, err := e.start(none, false, false); err == nil || !strings.Contains(err.Error(), "brainstorming") {
		t.Errorf("no spec: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, ".spindle", "current")); err == nil {
		t.Error("a refused start left a current run")
	}
	quick := e.write(".spindle/scratch/quick-feat-demo.md", strings.Replace(planText("feat", "demo", one), "**Spec:** `spec.md`\n", "", 1))
	if _, err := e.start(quick, true, false); err != nil {
		t.Errorf("quick with no spec: %v", err)
	}
}

func TestPlanCheckSpec(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	check := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := PlanCommand().Run(context.Background(), append([]string{"check"}, args...), &out, &out)
		return code, out.String()
	}
	one := tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"}
	two := tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}
	e.write("docs/open.md", "## Open questions\n* q\n")
	open := e.write("open.md", strings.Replace(planText("feat", "demo", one, two), "`spec.md`", "`docs/open.md`", 1))
	if code, out := check(open); code != 3 || !strings.Contains(out, "docs/open.md:2: open question") || strings.Contains(out, open+":4: docs/open.md") {
		t.Errorf("open questions: %d %q", code, out)
	}
	nospec := strings.Replace(planText("feat", "demo", one, two), "**Spec:** `spec.md`\n", "", 1)
	plain := e.write("plain.md", nospec)
	if code, out := check(plain); code != 3 || !strings.Contains(out, "brainstorming") {
		t.Errorf("no spec: %d %q", code, out)
	}
	// A one-task plan with no spec is a full plan unless --quick says otherwise.
	quick := e.write("quick.md", strings.Replace(planText("feat", "demo", one), "**Spec:** `spec.md`\n", "", 1))
	if code, out := check(quick); code != 3 || !strings.Contains(out, "brainstorming") {
		t.Errorf("one-task full plan with no spec: %d %q", code, out)
	}
	if code, out := check("--quick", quick); code != 0 || out != "ok: 1 tasks, 1 leaves\n" {
		t.Errorf("quick: %d %q", code, out)
	}
	if code, out := check("--quick", plain); code != 3 || !strings.Contains(out, "quick mode needs a one-task plan; this plan has 2 tasks") {
		t.Errorf("quick with two tasks: %d %q", code, out)
	}
}

func TestStartCommitsSpecAndPlan(t *testing.T) {
	e := newEnv(t)
	dir := "docs/spindle/2026-12-13-feat-demo"
	e.write(dir+"/spec.md", "# spec\n")
	plan := e.write(dir+"/plan.md", planText("feat", "demo", tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"}, tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}))
	e.write("unrelated.txt", "dirty\n")
	if _, err := e.start(plan, false, false); err != nil {
		t.Fatal(err)
	}
	if got := e.git("log", "-1", "--format=%s"); got != "feat: spec and plan for demo" {
		t.Errorf("subject %q", got)
	}
	if got := e.git("rev-parse", "--abbrev-ref", "HEAD"); got != "feat/demo" {
		t.Errorf("branch %s", got)
	}
	files := e.git("show", "--name-only", "--format=", "HEAD")
	if files != dir+"/plan.md\n"+dir+"/spec.md" && files != dir+"/spec.md\n"+dir+"/plan.md" {
		t.Errorf("commit files %q", files)
	}
	_, rs := e.rs()
	if rs.PlanPath != plan || rs.Mode != "plan" || rs.BaseCommit != e.git("rev-parse", "HEAD") {
		t.Errorf("state %+v", rs)
	}
	if len(rs.StartDirty) != 1 || rs.StartDirty[0] != "unrelated.txt" {
		t.Errorf("start dirty %v", rs.StartDirty)
	}
}

func TestNewCommand(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := NewCommand().Run(context.Background(), args, &out, &errb)
		return code, strings.ReplaceAll(out.String(), e.root, "<root>"), errb.String()
	}
	day := time.Now().UTC().Format("2006-01-02")
	code, out, _ := run("feat", "demo")
	want := fmt.Sprintf("spec: <root>/docs/spindle/%[1]s-feat-demo/spec.md\nplan: <root>/docs/spindle/%[1]s-feat-demo/plan.md\n", day)
	if code != 0 || out != want {
		t.Fatalf("new: %d %q want %q", code, out, want)
	}
	if _, err := os.Stat(filepath.Join(e.root, "docs/spindle", day+"-feat-demo")); err != nil {
		t.Error("folder not created")
	}
	if entries, _ := os.ReadDir(filepath.Join(e.root, "docs/spindle", day+"-feat-demo")); len(entries) != 0 {
		t.Error("new must create no files inside")
	}
	if _, again, _ := run("feat", "demo"); again != want {
		t.Errorf("second call %q", again)
	}
	// A tracked file sends the next call to -2.
	e.write("docs/spindle/"+day+"-feat-demo/plan.md", "x\n")
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "plan")
	_, out2, _ := run("feat", "demo")
	if !strings.Contains(out2, day+"-feat-demo-2/plan.md") {
		t.Errorf("tracked: %q", out2)
	}
	// JSON and flags after the positionals.
	_, js, _ := run("--json", "fix", "other-thing")
	if !strings.Contains(js, `"dir":"<root>/docs/spindle/`+day+`-fix-other-thing"`) || !strings.Contains(js, `"spec"`) {
		t.Errorf("json %q", js)
	}
	// Quick.
	code, q, _ := run("--quick", "feat", "demo")
	if code != 0 || q != "plan: <root>/.spindle/scratch/quick-feat-demo.md\n" {
		t.Errorf("quick %d %q", code, q)
	}
	if _, err := os.Stat(filepath.Join(e.root, "docs/spindle", day+"-feat-demo-3")); err == nil {
		t.Error("quick created a folder")
	}
	// Invalid input exits 2.
	for _, args := range [][]string{{"nope", "demo"}, {"feat", "Bad_Slug"}, {"feat"}} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestNewLocalMode(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[artifacts]\nmode = \"local\"\n")
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := NewCommand().Run(context.Background(), []string{"feat", "demo"}, &out, &errb); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), e.root+"/.spindle/artifacts/") {
		t.Errorf("local path: %q", out.String())
	}
	var out2 bytes.Buffer
	NewCommand().Run(context.Background(), []string{"feat", "demo"}, &out2, &errb)
	if out2.String() != out.String() {
		t.Errorf("not idempotent: %q vs %q", out2.String(), out.String())
	}
}

func TestPlanCheck(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	check := func(path string) (int, string) {
		var out bytes.Buffer
		code := PlanCommand().Run(context.Background(), []string{"check", path}, &out, &out)
		return code, out.String()
	}
	ok := e.write("ok.md", planText("feat", "demo",
		tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}))
	if code, out := check(ok); code != 0 || out != "ok: 2 tasks, 2 leaves\n" {
		t.Errorf("valid: %d %q", code, out)
	}
	parse := e.write("parse.md", "no block\n")
	if code, out := check(parse); code != 3 || !strings.HasPrefix(out, parse+":1:") {
		t.Errorf("parse: %d %q", code, out)
	}
	dup := e.write("dup.md", planText("feat", "demo",
		tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "B", files("a.txt"), "test = \"true\"\nrisk = []\n"}))
	if code, out := check(dup); code != 3 || !strings.Contains(out, dup+":") || !strings.Contains(out, "both declare file a.txt") {
		t.Errorf("validation: %d %q", code, out)
	}
	big := e.write("big.md", planText("feat", "demo",
		tk{"1", "A", files("a", "b", "c", "d"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "B", files("z"), "test = \"true\"\nrisk = []\n"}))
	code, out := check(big)
	if code != 3 || !strings.Contains(out, big+":11: task 1: files 4 > 3") {
		t.Errorf("size: %d %q", code, out)
	}
	q := e.write("q.md", planText("feat", "demo", tk{"1", "A", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.Thing\"]\nrisk = []\n"}))
	if code, out := check(q); code != 3 || !strings.Contains(out, "produces declared") {
		t.Errorf("quick rules: %d %q", code, out)
	}
	e.write("docs/spindle/2026-12-13-feat-other/plan.md", planText("fix", "demo", tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"}, tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}))
	if code, out := check("docs/spindle/2026-12-13-feat-other/plan.md"); code != 3 || !strings.Contains(out, "change folder") {
		t.Errorf("folder: %d %q", code, out)
	}
	norisk := e.write("norisk.md", planText("feat", "demo", tk{"1", "A", files("a.txt"), "test = \"true\"\n"}, tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = [\"data-migration\"]\n"}))
	code, out = check(norisk)
	if code != 0 || !strings.Contains(out, norisk+":11: task 1: no risk key (write risk = [] for none)") ||
		!strings.Contains(out, ": task 2: data-migration is derived; remove it") || !strings.Contains(out, "ok: 2 tasks, 2 leaves") {
		t.Errorf("warnings: %d %q", code, out)
	}
}

// ---- golden quick run ----

func TestQuickRunGolden(t *testing.T) {
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	golden(t, "quick-1-plan-review", e.text(d))
	e.agentDone(d, "plan-review", reviewPass)

	d = e.next()
	golden(t, "quick-2-implement", e.text(d))
	e.write("a.txt", "alpha\n")
	e.agentDone(d, "task-1/implement", writerDone)

	d = e.next()
	golden(t, "quick-3-code-check", e.text(d))
	e.runCmd("task-1/code-check", "true")

	d = e.next()
	golden(t, "quick-4-review", e.text(d))
	e.agentDone(d, "task-1/review", reviewPass)

	d = e.next()
	golden(t, "quick-5-refactor", e.text(d))
	if got := e.git("log", "-1", "--format=%B"); !strings.HasPrefix(got, "feat: Add a\n\nSpindle-Task: 1") {
		t.Errorf("task commit message %q", got)
	}
	if got := e.git("show", "--name-only", "--format=", "HEAD"); got != "a.txt" {
		t.Errorf("task commit files %q", got)
	}
	e.agentDone(d, "final/refactor", reviewPass)

	d = e.next()
	golden(t, "quick-6-finish", e.text(d))
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	if d = e.next(); !d.Done {
		t.Errorf("not done: %+v", d)
	}
	if e.git("status", "--porcelain") != "" {
		t.Errorf("dirty tree: %s", e.git("status", "--porcelain"))
	}
	if _, err := os.Stat(filepath.Join(e.root, "docs")); err == nil {
		t.Error("quick run wrote an artifact folder")
	}
	_, rs := e.rs()
	if rs.Outcome != "merged" || rs.Finished == nil {
		t.Errorf("outcome %+v", rs)
	}
	if _, err := os.Stat(filepath.Join(e.root, ".spindle/history/runs", rs.ID+".json")); err != nil {
		t.Error("no run summary")
	}
}

// ---- golden plan run (commit mode, 2 batches, retry, fix wave) ----

func (e *env) snap() *status.Snapshot {
	e.t.Helper()
	s, err := status.Read(e.root)
	if err != nil || s == nil {
		e.t.Fatalf("status.json: %v %v", s, err)
	}
	return s
}

func TestPlanRunGolden(t *testing.T) {
	e := newEnv(t)
	dir := "docs/spindle/2026-12-13-feat-demo"
	e.write(dir+"/spec.md", "# spec\n")
	planText1 := planText("feat", "demo",
		tk{"1", "Make one", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.One\"]\nrisk = []\n"},
		tk{"2", "Make two", files("b.txt"), "test = \"true\"\nconsumes = [\"pkg.One\"]\nrisk = []\n"},
		tk{"3", "Make three", files("c.txt"), "test = \"true\"\nrisk = []\n"})
	planPath := e.write(dir+"/plan.md", planText1)
	if _, err := e.start(planPath, false, false); err != nil {
		t.Fatal(err)
	}
	if got := e.git("log", "-1", "--format=%s"); got != "feat: spec and plan for demo" {
		t.Fatalf("first commit %q", got)
	}

	// Plan review: fixed edits the plan, the engine commits the update.
	d := e.next()
	golden(t, "plan-1-plan-review", e.text(d))
	if s := e.snap(); s.Phase != "planning" || s.Percent != 5 || !s.Active {
		t.Errorf("status after first next: %+v", s)
	}
	e.write(dir+"/plan.md", planText1+"\n#### A note the reviewer added.\n")
	e.agentDone(d, "plan-review", "status = \"fixed\"\n")
	_, rs := e.rs()
	if rs.PlanVersion != 2 {
		t.Errorf("plan version %d", rs.PlanVersion)
	}
	if got := e.git("log", "-1", "--format=%s"); got != "feat: update plan for demo" {
		t.Errorf("plan update commit %q", got)
	}
	if e.git("status", "--porcelain") != "" {
		t.Errorf("dirty after plan update: %s", e.git("status", "--porcelain"))
	}
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)

	// Batch 1: tasks 1 and 3 together; task 2 waits.
	d = e.next()
	golden(t, "plan-2-batch-one", e.text(d))
	if got := e.ids(d); len(got) != 2 {
		t.Fatalf("ready %v", got)
	}
	_, rs = e.rs()
	if len(rs.Batches) != 2 {
		t.Errorf("batches %v", rs.Batches)
	}
	e.write("a.txt", "one\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.write("c.txt", "three\n")
	e.agentDone(d, "task-3/implement", writerDone)
	before := e.snap().Done

	d = e.next()
	e.runCmd("task-1/code-check", "true")
	e.runCmd("task-3/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1/review", reviewPass)
	e.agentDone(d, "task-3/review", reviewPass)
	d = e.next()
	if after := e.snap().Done; after <= before {
		t.Errorf("done did not grow: %d -> %d", before, after)
	}
	if got := e.git("log", "--format=%s", "-3"); !strings.Contains(got, "feat: Make one") || !strings.Contains(got, "feat: Make three") {
		t.Errorf("task commits: %q", got)
	}

	// Batch 2: task 2, with a blocked-context retry.
	s := e.step(d, "task-2/implement")
	e.write("b.txt", "first attempt\n")
	e.reportFor(s, "status = \"blocked-context\"\n")
	e.mustDone("task-2/implement", "", DoneOpts{})
	d = e.next()
	s = e.step(d, "task-2/implement")
	if !strings.HasSuffix(s.Brief, "task-2__implement__a2.md") {
		t.Errorf("attempt 2 brief %s", s.Brief)
	}
	golden(t, "plan-3-retry", e.text(d))
	e.write("b.txt", "first attempt\nsecond attempt\n")
	e.agentDone(d, "task-2/implement", writerDone)
	d = e.next()
	e.runCmd("task-2/code-check", "true")
	d = e.next()
	rv := e.step(d, "task-2/review")
	brief, _ := os.ReadFile(rv.Brief)
	pkgPath := strings.TrimSpace(string(brief[strings.Index(string(brief), "## Review package")+len("## Review package"):]))
	pkg, err := os.ReadFile(pkgPath)
	if err != nil || !strings.Contains(string(pkg), "+first attempt") || !strings.Contains(string(pkg), "+second attempt") {
		t.Errorf("review package misses the first attempt: %v\n%s", err, pkg)
	}
	e.agentDone(d, "task-2/review", reviewPass)

	// Final stage: both reviews together; a failing review starts a wave.
	d = e.next()
	golden(t, "plan-4-final", e.text(d))
	if got := e.ids(d); strings.Join(got, ",") != "final/review,final/refactor" {
		t.Fatalf("final steps %v", got)
	}
	fr := e.step(d, "final/review")
	e.reportFor(fr, "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"b.txt\"\nsummary = \"b is wrong\"\n")
	e.mustDone("final/review", "", DoneOpts{})
	e.agentDone(d, "final/refactor", reviewPass)

	d = e.next()
	golden(t, "plan-5-wave", e.text(d))
	e.write("b.txt", "fixed\n")
	e.agentDone(d, "final/fix-1", writerDone)
	d = e.next()
	// The refactor passed: the done wave issues only the review again, and
	// its package is the wave's tree diff, not the whole branch (R11).
	if got := strings.Join(e.ids(d), ","); got != "final/review" {
		t.Fatalf("re-reviews %v", got)
	}
	rr := e.step(d, "final/review")
	rrBrief, _ := os.ReadFile(rr.Brief)
	rrPath := strings.TrimSpace(string(rrBrief[strings.Index(string(rrBrief), "## Review package")+len("## Review package"):]))
	rrPkg, err := os.ReadFile(rrPath)
	if err != nil || !strings.Contains(string(rrPkg), "-second attempt") || !strings.Contains(string(rrPkg), "+fixed") {
		t.Errorf("re-review package is not the wave diff: %v\n%s", err, rrPkg)
	}
	e.agentDone(d, "final/review", reviewPass)
	d = e.next()
	if got := e.git("log", "-1", "--format=%B"); !strings.HasPrefix(got, "feat: fix wave 1\n\nSpindle-Wave: 1") {
		t.Errorf("wave commit %q", got)
	}
	if got := e.git("show", "--name-only", "--format=", "HEAD"); got != "b.txt" {
		t.Errorf("wave commit files %q", got)
	}
	e.step(d, "finish")
	if e.git("status", "--porcelain") != "" {
		t.Errorf("tree not clean at finish: %s", e.git("status", "--porcelain"))
	}
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	if s := e.snap(); s.Active || s.Outcome != "merged" || s.Percent != 100 {
		t.Errorf("final status %+v", s)
	}
	for _, n := range []string{"plan-1.md", "plan-2.md"} {
		if _, err := os.Stat(filepath.Join(e.rsStore().Dir, "plans", n)); err != nil {
			t.Error(err)
		}
	}
}

func (e *env) rsStore() *state.Store {
	st, _ := e.rs()
	return st
}

// ---- helpers for plan-mode scenarios ----

// startPlan starts a plan-mode run from a plan file outside any change
// folder and answers the plan review, so the next call emits implement steps.
func (e *env) startPlan(tasks ...tk) {
	e.t.Helper()
	path := e.write("plan.md", planText("feat", "demo", tasks...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		e.t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
}

func (e *env) ledger() []state.LedgerEvent {
	st, _ := e.rs()
	evs, err := st.ReadLedger()
	if err != nil {
		e.t.Fatal(err)
	}
	return evs
}

func (e *env) hasLedger(kind, substr string) bool {
	for _, ev := range e.ledger() {
		if ev.Kind == kind && strings.Contains(ev.Text, substr) {
			return true
		}
	}
	return false
}

func three(extra string) []tk {
	return []tk{
		{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n" + extra},
		{"2", "Two", files("b.txt"), "test = \"true\"\nrisk = []\n"},
	}
}

// ---- Done ----

func TestDoneReportRules(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.reportFor(s, writerDone)
	if err := e.done("task-1/implement", model.StatusBlockedDesign, DoneOpts{}); err == nil || !strings.Contains(err.Error(), "status blocked-design does not match report status done") {
		t.Errorf("mismatch: %v", err)
	}
	if err := os.WriteFile(s.Report, []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.done("task-1/implement", "", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "missing front matter") {
		t.Errorf("front matter: %v", err)
	}
	e.reportFor(s, "status = \"pass\"\n")
	if err := e.done("task-1/implement", "", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("status not allowed: %v", err)
	}
	if err := e.done("nope", "done", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "unknown step") {
		t.Errorf("unknown: %v", err)
	}
	if err := e.done("task-1/code-check", "pass", DoneOpts{}); err == nil {
		t.Error("unemitted step accepted")
	}
	e.reportFor(s, writerDone)
	tokens := 7
	e.mustDone("task-1/implement", model.StatusDone, DoneOpts{AgentID: "ag1", Tokens: &tokens})
	if err := e.done("task-1/implement", "", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("twice: %v", err)
	}
	_, rs := e.rs()
	r := rs.Steps["task-1/implement"]
	if r.State != "done" || r.Status != model.StatusDone || r.AgentID != "ag1" || r.Tokens == nil || *r.Tokens != 7 || r.Tree == "" {
		t.Errorf("record %+v", r)
	}
	if len(r.Scope) != 1 || r.Scope[0] != ":(literal)a.txt" {
		t.Errorf("scope %v", r.Scope)
	}
	// A control or human step takes its status argument.
	if err := e.done("plan-review", "", DoneOpts{}); err == nil {
		t.Error("done plan-review twice")
	}
}

func TestDoneHumanNeedsStatusAndAnswer(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	// A question that holds nothing.
	q := e.write("q.toml", validQuestion("which-db"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts()); err != nil {
		t.Fatal(err)
	}
	if err := e.done("human/which-db", "", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "needs a status") {
		t.Errorf("no status: %v", err)
	}
	if err := e.done("human/which-db", model.StatusAnswered, DoneOpts{}); err == nil || !strings.Contains(err.Error(), "needs --file") {
		t.Errorf("no file: %v", err)
	}
	ans := e.write("ans.md", "+++\nchoice = 9\n+++\n")
	if err := e.done("human/which-db", model.StatusAnswered, DoneOpts{ReportFile: ans}); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("range: %v", err)
	}
	ans = e.write("ans.md", "+++\nchoice = 2\nnote = \"because\"\n+++\n")
	e.mustDone("human/which-db", model.StatusAnswered, DoneOpts{ReportFile: ans})
	st, rs := e.rs()
	if rs.Answers["human/which-db"] != "Beta — because" {
		t.Errorf("answers %v", rs.Answers)
	}
	if _, err := os.Stat(st.AnswerPath("human/which-db", 1)); err != nil {
		t.Error(err)
	}
	if rs.Steps["human/which-db"].Report != st.AnswerPath("human/which-db", 1) {
		t.Errorf("report %s", rs.Steps["human/which-db"].Report)
	}
	if !e.hasLedger("answer", "which-db: Beta — because") {
		t.Error("no answer event")
	}
	// A human step without a question cannot be answered.
	_, rs = e.rs()
}

func validQuestion(id string) string {
	return fmt.Sprintf(`id = %q
question = "Which database should it use?"
context = "The service needs storage. Both options work today."

[[option]]
label = "Alpha"
summary = "Use the file store."
pros = ["Simple"]
cons = ["Slow"]
recommended = true
why = "It is simple."
consequences = { cost = "Cheap." }

[[option]]
label = "Beta"
summary = "Use the SQL store."
pros = ["Fast"]
cons = ["Heavier"]
consequences = { cost = "Pricier." }
`, id)
}

func TestReviewStampScope(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "One", files("a.txt", "b.txt"), "test = \"true\"\nrisk = []\n"}, tk{"2", "Two", files("c.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	e.write("a.txt", "1\n")
	e.write("b.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	rv := e.step(d, "task-1/review")
	e.reportFor(rv, "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"a.txt\"\nsummary = \"bad\"\n")
	e.mustDone("task-1/review", "", DoneOpts{})
	_, rs := e.rs()
	r := rs.Steps["task-1/review"]
	if len(r.Scope) != 1 || r.Scope[0] != ":(literal)a.txt" {
		t.Fatalf("scope %v", r.Scope)
	}
	repo, _ := gitx.Open(e.root)
	stale := func() bool {
		tree, _ := repo.Snapshot(context.Background())
		s, err := stamp.Stale(context.Background(), repo, stamp.Stamp{Tree: r.Tree, Scope: r.Scope}, tree)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	e.write("b.txt", "changed\n")
	if stale() {
		t.Error("a fix touching only an uncited file made the review stale")
	}
	e.write("a.txt", "changed\n")
	if !stale() {
		t.Error("a fix touching the cited file left the review current")
	}
}

// ---- promotion ----

func TestPromotionOtherTaskCommittedFirst(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.step(d, "task-2/implement")
	// Task 2 finishes and commits before task 1 reports done.
	e.write("b.txt", "two\n")
	e.agentDone(d, "task-2/implement", writerDone)
	e.next()
	e.runCmd("task-2/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-2/review", reviewPass)
	e.next()
	if !e.hasLedger("commit", "feat: Two") {
		t.Fatal("task 2 did not commit")
	}
	e.write("a.txt", "one\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	_, rs := e.rs()
	if rs.Items["1"].Replan != "" || e.hasLedger("promotion", "") {
		t.Errorf("task 1 was promoted: %+v", rs.Items["1"])
	}
}

func TestPromotionUndeclaredAndBigDiff(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 4\n")
	e.startPlan(three("")...)
	d := e.next()
	s2 := e.step(d, "task-2/implement")
	e.write("a.txt", "1\n2\n3\n4\n5\n6\n")
	e.agentDone(d, "task-1/implement", writerDone)
	_, rs := e.rs()
	if !strings.Contains(rs.Items["1"].Replan, "diff 6 lines > 4") {
		t.Errorf("replan %q", rs.Items["1"].Replan)
	}
	if !e.hasLedger("promotion", "diff 6 lines") {
		t.Error("no promotion event")
	}
	d = e.next()
	e.step(d, "task-1/replan")

	e.write("zzz.txt", "x\n")
	e.write("b.txt", "ok\n")
	e.reportFor(s2, writerDone)
	e.mustDone("task-2/implement", "", DoneOpts{})
	_, rs = e.rs()
	if !strings.Contains(rs.Items["2"].Replan, "undeclared files: zzz.txt") {
		t.Errorf("replan %q", rs.Items["2"].Replan)
	}
}

func TestDerivedRiskStartsAtDataMigrationRung(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[classes]\nschema = [\"db/**\"]\n\n[escalation.start]\ndata-migration = \"sonnet\"\n")
	e.startPlan(
		tk{"1", "Migrate", files("db/m.sql"), "test = \"true\"\n"},
		tk{"2", "Plain", files("b.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	if m := e.step(d, "task-1/implement").Model; m != "sonnet" {
		t.Errorf("model %s", m)
	}
	if m := e.step(d, "task-2/implement").Model; m != "haiku" {
		t.Errorf("plain model %s", m)
	}
	_, rs := e.rs()
	if rs.Items["1"].Tier != 1 || rs.Items["1"].BaseTree == "" || rs.Steps["task-1/implement"].Tier != 1 {
		t.Errorf("item %+v rec tier %d", rs.Items["1"], rs.Steps["task-1/implement"].Tier)
	}
	e.write("db/m.sql", "create table t;\n")
	e.agentDone(d, "task-1/implement", writerDone)
	entries, _, _ := metrics.ReadAll(e.root)
	found := false
	for _, en := range entries {
		if en.Step == "task-1/implement" {
			found = slices.Contains(en.Risk, "data-migration")
		}
	}
	if !found {
		t.Errorf("metrics risk missing data-migration: %+v", entries)
	}
}

func TestLiteralPathspecTaskCommit(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "Brackets", files("app/[id]/page.tsx"), "test = \"true\"\nrisk = []\n"}, tk{"2", "Other", files("app/i/page.tsx"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	e.step(d, "task-1/implement")
	e.write("app/[id]/page.tsx", "page\n")
	e.write("app/i/page.tsx", "other\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1/review", reviewPass)
	e.next()
	if got := e.git("show", "--name-only", "--format=", "HEAD"); got != "app/[id]/page.tsx" {
		t.Errorf("commit holds %q", got)
	}
}

// ---- check writes nothing ----

func (e *env) fileState() map[string]string {
	e.t.Helper()
	st, _ := e.rs()
	out := map[string]string{"HEAD": e.git("rev-parse", "HEAD")}
	for name, path := range map[string]string{
		"state":   filepath.Join(st.Dir, "state.json"),
		"ledger":  filepath.Join(st.Dir, "ledger.jsonl"),
		"metrics": filepath.Join(e.root, ".spindle/history/metrics.jsonl"),
		"status":  filepath.Join(e.root, ".spindle/status.json"),
	} {
		b, _ := os.ReadFile(path)
		out[name] = string(b)
	}
	entries, _ := os.ReadDir(filepath.Join(st.Dir, "briefs"))
	out["briefs"] = fmt.Sprint(len(entries))
	return out
}

func TestCheckWritesNothing(t *testing.T) {
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	e.write("a.txt", "alpha\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1/review", reviewPass)
	// The commit is a ready auto action now.
	before := e.fileState()
	d = e.check()
	if got := e.ids(d); len(got) != 1 || got[0] != "task-1/commit" || d.Ready[0].Step.Kind != model.StepKindAuto {
		t.Fatalf("check ready %v", got)
	}
	ids, err := CheckAsk(context.Background(), e.root, e.opts())
	if err != nil || len(ids) != 1 || ids[0] != "task-1/commit" {
		t.Errorf("check-ask %v %v", ids, err)
	}
	if after := e.fileState(); !reflect.DeepEqual(before, after) {
		t.Errorf("check wrote something:\nbefore %v\nafter  %v", before, after)
	}
	// The command exits 2 and points at spindle next: the step is not issued.
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := CheckCommand().Run(context.Background(), nil, &out, &errb); code != 2 || out.String() != "run spindle next\n" {
		t.Errorf("check command %d %q %q", code, out.String(), errb.String())
	}
	if after := e.fileState(); !reflect.DeepEqual(before, after) {
		t.Error("check command wrote something")
	}
	// next then marks and commits.
	e.next()
	if e.git("rev-parse", "HEAD") == before["HEAD"] {
		t.Error("next did not commit")
	}
}

func TestCheckNoRunExitsZero(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := CheckCommand().Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Errorf("exit %d", code)
	}
	if code := NextCommand().Run(context.Background(), nil, &out, &errb); code != 1 {
		t.Errorf("next without a run: exit %d", code)
	}
}

// ---- ask ----

func TestAskRecordsQuestion(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	q := e.write("q.toml", validQuestion("which-db"))
	t.Setenv("COLUMNS", "60")
	out, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Question which-db: Which database") || !strings.Contains(out, "1. Alpha (recommended)") {
		t.Errorf("render %q", out)
	}
	st, rs := e.rs()
	r := rs.Steps["human/which-db"]
	if r == nil || r.State != "running" || r.Kind != model.StepKindHuman || r.Role != model.RoleController ||
		r.Question != st.QuestionPath("which-db") || r.Reason != "Which database should it use?" || len(r.Blocks) != 0 {
		t.Fatalf("record %+v", r)
	}
	if _, err := os.Stat(st.QuestionPath("which-db")); err != nil {
		t.Error(err)
	}
	if !e.hasLedger("question", "which-db: Which database should it use?") {
		t.Error("no question event")
	}
	if _, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts()); err == nil || !strings.Contains(err.Error(), "step human/which-db exists") {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "nope"}, e.opts()); err == nil || !strings.Contains(err.Error(), "--step nope: not a running human step") {
		t.Errorf("bad step: %v", err)
	}
	q2 := e.write("q2.toml", validQuestion("other-one"))
	if _, err := Ask(context.Background(), e.root, q2, AskOpts{Blocks: []string{"zzz"}}, e.opts()); err == nil || !strings.Contains(err.Error(), "--blocks zzz: unknown step or task") {
		t.Errorf("bad block: %v", err)
	}
	// A question does not stop ready steps.
	d := e.next()
	if got := strings.Join(e.ids(d), ","); got != "task-1/implement,task-2/implement" {
		t.Errorf("ready %s waiting %v", got, d.Waiting)
	}
	// A broken question reports every problem.
	bad := e.write("bad.toml", "id = \"x\"\n")
	_, err = Ask(context.Background(), e.root, bad, AskOpts{}, e.opts())
	var qe *QuestionError
	if !errors.As(err, &qe) || len(qe.Errs) < 2 {
		t.Errorf("validation: %v", err)
	}
}

func TestAskBlocksHoldOneTask(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	q := e.write("q.toml", validQuestion("which-db"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Blocks: []string{"2"}}, e.opts()); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	if got := strings.Join(e.ids(d), ","); got != "task-1/implement" {
		t.Fatalf("ready %s", got)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	e.mustDone("human/which-db", model.StatusAnswered, DoneOpts{ReportFile: ans})
	d = e.next()
	e.step(d, "task-2/implement")
}

func TestAskAttachesToPlanReviewHuman(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", "status = \"needs-human\"\n")
	d = e.next()
	e.step(d, "human/plan-review")
	if s := e.snap(); s.Alert == nil || s.Alert.Kind != "needs-you" || s.Alert.Step != "human/plan-review" {
		t.Errorf("alert %+v", s.Alert)
	}
	ans := e.write("ans.md", "+++\nchoice = 1\n+++\n")
	if err := e.done("human/plan-review", model.StatusAnswered, DoneOpts{ReportFile: ans}); err == nil || !strings.Contains(err.Error(), "has no question (ask with spindle ask --step human/plan-review)") {
		t.Errorf("no question: %v", err)
	}
	q := e.write("q.toml", validQuestion("plan-call"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "human/plan-review", Blocks: []string{"1"}}, e.opts()); err != nil {
		t.Fatal(err)
	}
	st, rs := e.rs()
	if r := rs.Steps["human/plan-review"]; r.Question != st.QuestionPath("plan-call") || len(r.Blocks) != 1 {
		t.Errorf("record %+v", r)
	}
	e.mustDone("human/plan-review", model.StatusAnswered, DoneOpts{ReportFile: ans})
	d = e.next()
	e.step(d, "task-1/implement")
}

func TestAskOutsideRun(t *testing.T) {
	e := newEnv(t)
	q := e.write("q.toml", validQuestion("which-db"))
	if _, err := Ask(context.Background(), e.root, q, AskOpts{}, e.opts()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.root, ".spindle/scratch/questions.jsonl"))
	if err != nil || !strings.Contains(string(b), `"id":"which-db"`) || strings.Count(string(b), "\n") != 1 {
		t.Errorf("log %q %v", b, err)
	}
	if _, err := state.Active(e.root); err == nil {
		t.Error("ask created a run")
	}
}

func TestAskCommandExitCodes(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	good := e.write("q.toml", validQuestion("which-db"))
	if code := AskCommand().Run(context.Background(), []string{good}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Question which-db") {
		t.Errorf("good: %d %q %q", code, out.String(), errb.String())
	}
	bad := e.write("bad.toml", "id = \"x\"\n")
	out.Reset()
	errb.Reset()
	if code := AskCommand().Run(context.Background(), []string{bad}, &out, &errb); code != 3 || errb.Len() == 0 || out.Len() != 0 {
		t.Errorf("bad: %d %q %q", code, out.String(), errb.String())
	}
}

// ---- engine lock: parallel passes ----

func TestParallelPassesSerialize(t *testing.T) {
	// Three implements run at once here; the cap lifts to 3 because this test
	// is about the engine lock, not writer admission.
	userMaxWriters(t, 3)
	e := newEnv(t)
	e.startPlan(
		tk{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Two", files("b.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"3", "Three", files("c.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	for _, n := range []string{"a", "b", "c"} {
		e.write(n+".txt", n+"\n")
	}
	for _, id := range []string{"1", "2", "3"} {
		e.agentDone(d, "task-"+id+"/implement", writerDone)
	}
	e.next()
	for _, id := range []string{"1", "2", "3"} {
		e.runCmd("task-"+id+"/code-check", "true")
	}
	d = e.next()
	var reviews []model.Step
	for _, id := range []string{"1", "2", "3"} {
		s := e.step(d, "task-"+id+"/review")
		e.reportFor(s, reviewPass)
		reviews = append(reviews, s)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	opts := []Options{e.opts(), e.opts(), e.opts(), e.opts()}
	for i, s := range reviews {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- Done(context.Background(), e.root, s.ID, "", DoneOpts{}, opts[i])
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := Next(context.Background(), e.root, opts[3])
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("parallel pass: %v", err)
		}
	}
	e.next()
	_, rs := e.rs()
	for _, id := range []string{"1", "2", "3"} {
		if r := rs.Steps["task-"+id+"/review"]; r == nil || r.State != "done" {
			t.Errorf("review %s: %+v", id, r)
		}
		if !rs.Items[model.TaskID(id)].Committed {
			t.Errorf("task %s not committed", id)
		}
	}
	if got := e.git("rev-list", "--count", "--grep=Spindle-Task:", "HEAD"); got != "3" {
		t.Errorf("task commits %s", got)
	}
	seen := map[string]bool{}
	st, _ := e.rs()
	raw, _ := os.ReadFile(filepath.Join(st.Dir, "ledger.jsonl"))
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev state.LedgerEvent
		_ = json.Unmarshal([]byte(line), &ev)
		ev.Time = time.Time{}
		key := fmt.Sprintf("%+v", ev)
		if ev.Kind == "commit" && seen[key] {
			t.Errorf("duplicate ledger line %s", line)
		}
		seen[key] = true
	}
}

// ---- replan and chase ----

func TestReplanArchivesRecords(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	d = e.next()
	rp := e.step(d, "task-1/replan")
	if rp.Role != model.RoleController || !strings.Contains(rp.Reason, "diff 4 lines > 2") {
		t.Errorf("replan step %+v", rp)
	}
	// Replan in plan mode: the plan file changes in place.
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	os.WriteFile(plan, append(b, []byte("\n#### Split later.\n")...), 0o644)
	if err := e.done("task-1/replan", model.StatusReplanned, DoneOpts{}); err != nil {
		t.Fatal(err)
	}
	st, rs := e.rs()
	for _, k := range []string{"task-1/implement@r1", "task-1/replan@r1"} {
		if rs.Steps[k] == nil {
			t.Errorf("%s not archived", k)
		}
	}
	if rs.Steps["task-1/implement"] != nil || rs.Items["1"].Replan != "" || rs.PlanVersion != 2 || rs.PlanReviews != 0 {
		t.Errorf("state after replan: impl %v replan %q v%d reviews %d", rs.Steps["task-1/implement"], rs.Items["1"].Replan, rs.PlanVersion, rs.PlanReviews)
	}
	if _, err := os.Stat(st.PlanCopyPath(2)); err != nil {
		t.Error(err)
	}
	if !e.hasLedger("replan", "replanned task 1") {
		t.Error("no replan event")
	}
	d = e.next()
	e.step(d, "plan-review")
	// A second replan of the same step archives under @r2.
}

func TestQuickReplanNeedsPlanAndSwitchesMode(t *testing.T) {
	e := newEnv(t)
	plan := e.write(".spindle/scratch/quick-feat-demo.md", planText("feat", "demo", tk{"1", "Add", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.Thing\"]\nrisk = []\n"}))
	if _, err := e.start(plan, true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	rp := e.step(d, "task-1/replan")
	if !strings.Contains(rp.Reason, "produces declared") {
		t.Errorf("reason %q", rp.Reason)
	}
	if err := e.done("task-1/replan", model.StatusReplanned, DoneOpts{}); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Errorf("no --plan: %v", err)
	}
	full := e.write("full.md", planText("feat", "demo",
		tk{"1", "Add", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.Thing\"]\nrisk = []\n"},
		tk{"2", "Use", files("b.txt"), "test = \"true\"\nconsumes = [\"pkg.Thing\"]\nrisk = []\n"}))
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{PlanPath: full})
	_, rs := e.rs()
	if rs.Mode != "plan" || rs.PlanPath != full || rs.PlanVersion != 2 {
		t.Errorf("state %+v", rs)
	}
	d = e.next()
	e.step(d, "plan-review")
}

func TestChaseStoppedAndAnswered(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.step(d, "task-2/implement")
	_ = s1
	late := time.Now().UTC().Add(100 * 24 * time.Hour) // far past the 30-minute deadline
	d, err := Next(context.Background(), e.root, Options{Now: func() time.Time { return late }})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.ids(d), ","); got != "chase/task-1/implement,chase/task-2/implement" {
		t.Fatalf("ready %s", got)
	}
	opts := Options{Now: func() time.Time { return late.Add(time.Minute) }}
	if err := Done(context.Background(), e.root, "chase/task-1/implement", model.StatusStopped, DoneOpts{}, opts); err != nil {
		t.Fatal(err)
	}
	if err := Done(context.Background(), e.root, "chase/task-2/implement", model.StatusAnswered, DoneOpts{}, opts); err != nil {
		t.Fatal(err)
	}
	_, rs := e.rs()
	if rs.Steps["task-1/implement"] != nil {
		t.Error("stopped chase kept the record")
	}
	e.assertArchivedNotRunning(rs, "task-1/implement@r1")
	if got := rs.Steps["task-2/implement"].Deadline; !got.Equal(late.Add(time.Minute).Add(30 * time.Minute)) {
		t.Errorf("deadline %s", got)
	}
	d, _ = Next(context.Background(), e.root, Options{Now: func() time.Time { return late.Add(2 * time.Minute) }})
	e.step(d, "task-1/implement")
}

// ---- process tagging (linux) ----

// leaky starts a job whose shell leaves a setsid sleeper behind. With alive
// the job's own child keeps running too.
func (e *env) leaky(step string, alive bool) jobs.Job {
	e.t.Helper()
	if runtime.GOOS != "linux" {
		e.t.Skip("process tags need /proc")
	}
	st, rs := e.rs()
	tree, _ := gitTree(e.root)
	cmd := "setsid sleep 31 >/dev/null 2>&1 & exit 0"
	if alive {
		cmd = "setsid sleep 31 >/dev/null 2>&1 & exec sleep 30"
	}
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), step, []string{"sh", "-c", cmd}, e.root, tree, time.Hour)
	if err != nil {
		e.t.Fatal(err)
	}
	sel := jobs.Selector{Run: jobs.RunToken(e.root, rs.ID), Step: step}
	waitFor(e.t, "leftover sleeper", func() bool {
		return len(sleepers(st.JobsDir(), sel)) > 0
	})
	for _, p := range sleepers(st.JobsDir(), sel) {
		trackProc(p.PID, p.Start, "leftover sleeper")
	}
	e.t.Cleanup(func() {
		for _, p := range sleepers(st.JobsDir(), sel) {
			if jobs.PIDAlive(p.PID, p.Start) {
				killPID(p.PID)
			}
		}
	})
	if !alive {
		waitFor(e.t, "job end", func() bool {
			got, err := jobs.Get(st.JobsDir(), j.ID)
			return err == nil && got.Ended != nil && !jobs.PIDAlive(got.SupervisorPID, got.SupervisorStart)
		})
	}
	got, _ := jobs.Get(st.JobsDir(), j.ID)
	return got
}

func sleepers(jobsDir string, sel jobs.Selector) []jobs.TagProc {
	procs, _ := jobs.Tagged(jobsDir, sel)
	var out []jobs.TagProc
	for _, p := range procs {
		if filepath.Base(p.Exe) == "sleep" && len(p.Argv) > 1 && p.Argv[1] == "31" {
			out = append(out, p)
		}
	}
	return out
}

func (e *env) sleeperAlive(step string) bool {
	st, rs := e.rs()
	for _, p := range sleepers(st.JobsDir(), jobs.Selector{Run: jobs.RunToken(e.root, rs.ID), Step: step}) {
		if jobs.PIDAlive(p.PID, p.Start) {
			return true
		}
	}
	return false
}

func (e *env) realClock(offset time.Duration) {
	e.clock = time.Now().UTC().Add(offset)
}

func TestDoneRefusedWithLeftoverUntilStopped(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.reportFor(s, writerDone)
	e.leaky("task-1/implement", false)
	err := e.done("task-1/implement", "", DoneOpts{})
	if err == nil || !strings.Contains(err.Error(), "still has processes:") || !strings.Contains(err.Error(), "spindle stop --step task-1/implement") {
		t.Fatalf("done with a leftover: %v", err)
	}
	st, rs := e.rs()
	if n, err := jobs.KillTagged(st.JobsDir(), jobs.Selector{Run: jobs.RunToken(e.root, rs.ID), Step: "task-1/implement"}, 3*time.Second); err != nil || n == 0 {
		t.Fatalf("stop --step: %d %v", n, err)
	}
	waitFor(t, "sleeper gone", func() bool { return !e.sleeperAlive("task-1/implement") })
	e.mustDone("task-1/implement", "", DoneOpts{})
}

func TestNextKillsLeftoverOfFinishedStep(t *testing.T) {
	e := newEnv(t)
	e.realClock(time.Hour)
	e.startPlan(three("")...)
	d := e.next()
	e.step(d, "task-1/implement")
	e.leaky("task-1/implement", false)
	// The step ended after its job started: as if done had passed before the
	// sleeper escaped.
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		r := rs.Steps["task-1/implement"]
		r.State, r.Status, r.Ended = "done", model.StatusDone, e.clock.Add(time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.next()
	waitFor(t, "sleeper killed", func() bool { return !e.sleeperAlive("task-1/implement") })
	if !e.hasLedger("note", "killed 1 leftover processes of task-1/implement") {
		t.Errorf("no kill note: %+v", e.ledger())
	}
}

func TestGateRerunLeftoverSurvivesNextPass(t *testing.T) {
	e := newEnv(t)
	e.realClock(0)
	e.startPlan(three("")...)
	e.next()
	st, _ := e.rs()
	old := e.clock.Add(-2 * time.Hour)
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["gate/lint"] = &state.StepRecord{ID: "gate/lint", Kind: model.StepKindCommand, State: "done", Status: model.StatusPass, Ended: old, Started: old}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.leaky("gate/lint", false)
	e.next()
	if !e.sleeperAlive("gate/lint") {
		t.Fatal("a re-run started after the old record ended was killed")
	}
	// Next pass: the re-run's own result now ended after its start.
	e.next()
	waitFor(t, "sleeper killed", func() bool { return !e.sleeperAlive("gate/lint") })
}

func TestArchivedStepLeftoverDies(t *testing.T) {
	e := newEnv(t)
	e.realClock(time.Hour)
	e.startPlan(three("")...)
	d := e.next()
	e.step(d, "task-1/implement")
	e.leaky("task-1/implement", false)
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		r := rs.Steps["task-1/implement"]
		r.State, r.Status, r.Ended = "done", model.StatusDone, e.clock.Add(time.Hour)
		rs.Steps["task-1/implement@r1"] = r
		delete(rs.Steps, "task-1/implement")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.next()
	waitFor(t, "sleeper killed", func() bool { return !e.sleeperAlive("task-1/implement") })
}

func userSpare(t *testing.T, exe string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[[processes.spare]]\nexe = %q\n", exe)
	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

// userMaxWriters sets the user-layer max_writers to n. max_writers is user
// config only, so a repo spindle.toml cannot set it. It uses t.Setenv, so a
// caller must not run in parallel.
func userMaxWriters(t *testing.T, n int) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[machine]\nmax_writers = %d\n", n)
	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The default writer cap is 2: a third independent implement is held until a
// running writer ends.
func TestWriterCapHoldsThirdImplement(t *testing.T) {
	e := newEnv(t)
	e.startPlan(
		tk{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Two", files("b.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"3", "Three", files("c.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	if got := e.ids(d); !slices.Equal(got, []string{"task-1/implement", "task-2/implement"}) {
		t.Fatalf("ready %v, want task-1/implement and task-2/implement", got)
	}
	want := "task-3/implement: writer admission: 0 running, max_writers 2"
	if !slices.Equal(d.Held, []string{want}) {
		t.Fatalf("held %q, want [%q]", d.Held, want)
	}
	s := e.step(d, "task-1/implement")
	e.write("a.txt", "a\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	d = e.next()
	if !slices.Contains(e.ids(d), "task-3/implement") {
		t.Errorf("after task-1/implement: ready %v, held %q; want task-3/implement ready", e.ids(d), d.Held)
	}
	if len(d.Held) != 0 {
		t.Errorf("held %q, want none", d.Held)
	}
}

// finishState makes finish a running step.
func (e *env) finishState() {
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["finish"] = &state.StepRecord{ID: "finish", Kind: model.StepKindFinish, State: "running",
			Statuses: []model.Status{model.StatusMerged, model.StatusAbandoned}, Started: e.clock, Attempt: 1}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestFinishKillsLeftoversAndStopsJobs(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	e.leaky("task-1/code-check", true)
	e.finishState()
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	waitFor(t, "sleeper killed", func() bool { return !e.sleeperAlive("task-1/code-check") })
	st, _ := e.rs()
	all, _ := jobs.List(st.JobsDir())
	for _, j := range all {
		if jobs.Alive(j) {
			t.Errorf("job %s still alive", j.ID)
		}
	}
	if !e.hasLedger("note", "stopped job") {
		t.Error("no stopped-job note")
	}
	_, rs := e.rs()
	if rs.Outcome != "merged" || rs.Finished == nil {
		t.Errorf("outcome %+v", rs)
	}
}

func TestSpareLeftoverDoesNotBlockDoneAndFinishKillsIt(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	real, _ := filepath.EvalSymlinks(sleepBin)
	userSpare(t, real)
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.reportFor(s, writerDone)
	e.leaky("task-1/implement", false)
	e.mustDone("task-1/implement", "", DoneOpts{})
	if !e.sleeperAlive("task-1/implement") {
		t.Fatal("the spared leftover died")
	}
	e.finishState()
	e.mustDone("finish", model.StatusMerged, DoneOpts{})
	waitFor(t, "sleeper killed", func() bool { return !e.sleeperAlive("task-1/implement") })
}

func userShared(t *testing.T, helper string, users ...string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(users))
	for i, u := range users {
		quoted[i] = strconv.Quote(u)
	}
	cfg := fmt.Sprintf("[[processes.shared]]\nhelper = %q\nusers = [%s]\n", helper, strings.Join(quoted, ", "))
	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSharedHelperSparedByDoneAndSweep(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process tags need /proc")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	real, err := filepath.EvalSymlinks(sleepBin)
	if err != nil {
		real = sleepBin
	}
	base := filepath.Base(real)
	userShared(t, base, base)

	e := newEnv(t)
	e.realClock(time.Hour)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	s2 := e.step(d, "task-2/implement")
	e.leaky("task-1/implement", false)
	e.leaky("task-2/implement", false)

	// done spares the configured shared helper under task-1/implement.
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	if !e.sleeperAlive("task-1/implement") {
		t.Fatal("shared helper died during done")
	}

	// pass.sweep spares task-1/implement's helper while unfinished
	// task-2/implement still runs a user process.
	e.next()
	if !e.sleeperAlive("task-1/implement") {
		t.Fatal("sweep killed shared helper while another unfinished step still used it")
	}

	// Once task-2/implement also finishes, no unfinished step uses the
	// helper and the next sweep kills both leftovers.
	e.reportFor(s2, writerDone)
	e.mustDone("task-2/implement", "", DoneOpts{})
	e.next()
	waitFor(t, "shared helpers killed", func() bool {
		return !e.sleeperAlive("task-1/implement") && !e.sleeperAlive("task-2/implement")
	})
}

// ---- scheduling, drift and the commands ----

func TestLayerTwoLeafStartsWhileUnrelatedLeafReviews(t *testing.T) {
	e := newEnv(t)
	e.startPlan(
		tk{"1", "One", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.One\"]\nrisk = []\n"},
		tk{"2", "Two", files("b.txt"), "test = \"true\"\nconsumes = [\"pkg.One\"]\nrisk = []\n"},
		tk{"3", "Three", files("c.txt"), "test = \"true\"\nrisk = []\n"})
	d := e.next()
	e.write("a.txt", "1\n")
	e.write("c.txt", "3\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.agentDone(d, "task-3/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	e.runCmd("task-3/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1/review", reviewPass)
	// Task 3 is still in review; task 2's producer committed.
	d = e.next()
	if got := e.ids(d); !slices.Contains(got, "task-2/implement") {
		t.Errorf("task 2 not started: ready %v", got)
	}
	if _, rs := e.rs(); rs.Steps["task-3/review"].State != "running" {
		t.Error("task 3 review should still run")
	}
}

func TestDriftDropsResultOfChangedTask(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.step(d, "task-2/implement")
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	os.WriteFile(plan, bytes.Replace(b, []byte(`files = ["a.txt"]`), []byte(`files = ["other.txt"]`), 1), 0o644)
	d = e.next()
	e.step(d, "plan-review") // drift re-runs the plan review; running steps stay running
	e.reportFor(s, writerDone)
	if err := e.done("task-1/implement", "", DoneOpts{}); !errors.Is(err, ErrResultDropped) {
		t.Fatalf("done: %v", err)
	}
	_, rs := e.rs()
	if rs.Steps["task-1/implement"] != nil || rs.Steps["task-1/implement@r1"] == nil {
		t.Errorf("the stale result was applied: %+v", rs.Steps["task-1/implement"])
	}
	e.assertArchivedNotRunning(rs, "task-1/implement@r1")
	if !e.hasLedger("note", "result of task-1/implement dropped") {
		t.Error("no drop note")
	}
}

// assertArchivedNotRunning checks that the archived record key has ended and
// that status.json neither lists an archived record as running nor raises an
// alert from one.
func (e *env) assertArchivedNotRunning(rs *state.RunState, key string) {
	e.t.Helper()
	r := rs.Steps[key]
	if r == nil {
		e.t.Fatalf("%s not archived: %v", key, sortedKeys(rs.Steps))
	}
	if r.State == state.StepRunning || r.Ended.IsZero() {
		e.t.Errorf("%s: state %q ended %s", key, r.State, r.Ended)
	}
	s := e.snap()
	for _, id := range s.Running {
		if strings.Contains(id, state.ArchiveMarker) {
			e.t.Errorf("status.json lists archived %s as running: %v", id, s.Running)
		}
	}
	if s.Alert != nil && strings.Contains(s.Alert.Step, state.ArchiveMarker) {
		e.t.Errorf("status.json alert from archived record: %+v", s.Alert)
	}
}

func TestNextJSONAndDoneCommand(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := NextCommand().Run(context.Background(), []string{"--json"}, &out, &errb); code != 0 {
		t.Fatalf("next: %d %s", code, errb.String())
	}
	var got struct {
		Ready   []model.Step
		Waiting []string
		Done    bool
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Ready) != 2 || got.Done {
		t.Fatalf("json %q: %v", out.String(), err)
	}
	_, rs := e.rs()
	_ = rs
	st, _ := e.rs()
	if err := os.WriteFile(st.ReportPath("task-1/implement", 1), []byte("+++\nstatus = \"done\"\ntests = \"t\"\n+++\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := DoneCommand().Run(context.Background(), []string{"task-1/implement", "--agent-id", "x", "--input-tokens", "5", "--output-tokens", "6"}, &out, &errb); code != 0 {
		t.Fatalf("done: %d %s", code, errb.String())
	}
	_, rs = e.rs()
	r := rs.Steps["task-1/implement"]
	if r.InputTokens == nil || *r.InputTokens != 5 || *r.OutputTokens != 6 {
		t.Errorf("tokens %+v", r)
	}
	entries, _, _ := metrics.ReadAll(e.root)
	if len(entries) == 0 {
		t.Error("no metrics")
	}
	if code := DoneCommand().Run(context.Background(), []string{"nope", "done"}, &out, &errb); code != 1 {
		t.Errorf("unknown step exit %d", code)
	}
	if code := DoneCommand().Run(context.Background(), []string{"x", "weird"}, &out, &errb); code != 2 {
		t.Errorf("bad status exit %d", code)
	}
}

func TestStartCommand(t *testing.T) {
	e := newEnv(t)
	plan := e.quickPlan()
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := StartCommand().Run(context.Background(), []string{plan, "--quick", "--label", "x"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "started run ") {
		t.Fatalf("start: %d %q %q", code, out.String(), errb.String())
	}
	if code := StartCommand().Run(context.Background(), []string{plan, "--quick"}, &out, &errb); code != 1 {
		t.Errorf("second start exit %d", code)
	}
	if code := StartCommand().Run(context.Background(), []string{plan, "--quick", "--new"}, &out, &errb); code != 0 {
		t.Errorf("start --new exit %d %s", code, errb.String())
	}
}

// ---- fix round 1 ----

// stageAt returns an options value n minutes after stallNow.
func stageAt(n int) Options {
	return Options{Now: func() time.Time { return stallNow.Add(time.Duration(n) * time.Minute) }}
}

func TestPlanReviewFixedRaisesStartTier(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[classes]\nschema = [\"db/**\"]\n\n[escalation.start]\ndata-migration = \"sonnet\"\n")
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	b, _ := os.ReadFile(path)
	os.WriteFile(path, bytes.Replace(b, []byte(`files = ["a.txt"]`), []byte(`files = ["db/m.sql"]`), 1), 0o644)
	e.agentDone(d, "plan-review", "status = \"fixed\"\n")
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	if m := e.step(d, "task-1/implement").Model; m != "sonnet" {
		t.Errorf("model %s: the start tier was fixed before the plan review", m)
	}
	if _, rs := e.rs(); rs.Items["1"].Tier != 1 || rs.Steps["task-1/implement"].Tier != 1 {
		t.Errorf("tier %d / %d", rs.Items["1"].Tier, rs.Steps["task-1/implement"].Tier)
	}
}

func TestReEmittedFixWaveKeepsBaseTree(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	d, _ := Next(context.Background(), e.root, stageAt(1))
	fr := e.step(d, "final/review")
	e.reportFor(fr, "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"a.txt\"\nsummary = \"bad\"\n")
	if err := Done(context.Background(), e.root, "final/review", "", DoneOpts{}, stageAt(2)); err != nil {
		t.Fatal(err)
	}
	e.reportFor(e.step(d, "final/refactor"), reviewPass)
	if err := Done(context.Background(), e.root, "final/refactor", "", DoneOpts{}, stageAt(3)); err != nil {
		t.Fatal(err)
	}
	d, _ = Next(context.Background(), e.root, stageAt(4))
	fix := e.step(d, "final/fix-1")
	_, rs := e.rs()
	base := rs.Steps["final/fix-1"].BaseTree
	if base == "" {
		t.Fatal("no base tree")
	}
	e.write("a.txt", "attempt one\n")
	// The agent goes late; the chase stops it. The edit made the reviews
	// stale, so they run again, and the wave starts again after them.
	d, _ = Next(context.Background(), e.root, stageAt(300))
	e.step(d, "chase/final/fix-1")
	if err := Done(context.Background(), e.root, "chase/final/fix-1", model.StatusStopped, DoneOpts{}, stageAt(301)); err != nil {
		t.Fatal(err)
	}
	d, _ = Next(context.Background(), e.root, stageAt(302))
	e.reportFor(e.step(d, "final/review"), "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"a.txt\"\nsummary = \"still bad\"\n")
	e.reportFor(e.step(d, "final/refactor"), reviewPass)
	for i, id := range []string{"final/review", "final/refactor"} {
		if err := Done(context.Background(), e.root, id, "", DoneOpts{}, stageAt(303+i)); err != nil {
			t.Fatal(err)
		}
	}
	d, _ = Next(context.Background(), e.root, stageAt(306))
	fix = e.step(d, "final/fix-1")
	_, rs = e.rs()
	r := rs.Steps["final/fix-1"]
	if r.BaseTree != base || r.Attempt != 2 || !strings.HasSuffix(fix.Report, "final__fix-1__a2.md") {
		t.Errorf("re-emitted wave: base %s (want %s) attempt %d report %s", r.BaseTree, base, r.Attempt, fix.Report)
	}
	e.write("b.txt", "attempt two\n")
	e.reportFor(fix, writerDone)
	if err := Done(context.Background(), e.root, "final/fix-1", "", DoneOpts{}, stageAt(307)); err != nil {
		t.Fatal(err)
	}
	// The wave ended done and the refactor passed: only the review runs
	// again (R11).
	d, _ = Next(context.Background(), e.root, stageAt(308))
	if got := strings.Join(e.ids(d), ","); got != "final/review" {
		t.Fatalf("re-reviews after the done wave %v, want final/review", got)
	}
	e.reportFor(e.step(d, "final/review"), reviewPass)
	if err := Done(context.Background(), e.root, "final/review", "", DoneOpts{}, stageAt(309)); err != nil {
		t.Fatal(err)
	}
	Next(context.Background(), e.root, stageAt(312))
	got := e.git("show", "--name-only", "--format=", "HEAD")
	if got != "a.txt\nb.txt" {
		t.Errorf("wave commit holds %q", got)
	}
}

func TestDoneWritesNothingWhenReplanIsInvalid(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 2\n")
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n2\n3\n4\n")
	e.reportFor(s1, writerDone)
	e.mustDone("task-1/implement", "", DoneOpts{})
	e.next()
	plan := filepath.Join(e.root, "plan.md")
	good, _ := os.ReadFile(plan)
	os.WriteFile(plan, []byte("not a plan\n"), 0o644)
	ledgerBefore := len(e.ledger())
	entries, _, _ := metrics.ReadAll(e.root)
	if err := e.done("task-1/replan", model.StatusReplanned, DoneOpts{}); err == nil {
		t.Fatal("an invalid plan was accepted")
	}
	after, _, _ := metrics.ReadAll(e.root)
	if len(e.ledger()) != ledgerBefore || len(after) != len(entries) {
		t.Errorf("ledger %d->%d metrics %d->%d", ledgerBefore, len(e.ledger()), len(entries), len(after))
	}
	if _, rs := e.rs(); rs.Steps["task-1/replan"].State != "running" {
		t.Error("the step is no longer running")
	}
	os.WriteFile(plan, append(good, []byte("\nok\n")...), 0o644)
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	n := 0
	all, _, _ := metrics.ReadAll(e.root)
	for _, en := range all {
		if en.Step == "task-1/replan" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d replan metrics entries", n)
	}
}

func TestPromotionIgnoresFilesOfUnstartedLeaves(t *testing.T) {
	e := newEnv(t)
	e.startPlan(
		tk{"1", "One", files("a.txt"), "test = \"true\"\nproduces = [\"pkg.One\"]\nrisk = []\n"},
		tk{"2", "Two", files("b.txt"), "test = \"true\"\nconsumes = [\"pkg.One\"]\nrisk = []\n"})
	d := e.next()
	e.step(d, "task-1/implement")
	e.write("a.txt", "one\n")
	e.write("b.txt", "belongs to task 2\n")
	e.agentDone(d, "task-1/implement", writerDone)
	if _, rs := e.rs(); !strings.Contains(rs.Items["1"].Replan, "undeclared files: b.txt") {
		t.Errorf("replan %q", rs.Items["1"].Replan)
	}
}

func TestFixRecordCarriesTierAndInputs(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	e.write("a.txt", "one\n")
	e.write("b.txt", "two\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	j := e.runCmd("task-1/code-check", "exit 1")
	d = e.next()
	fix := e.step(d, "task-1/fix-1")
	_, rs := e.rs()
	r := rs.Steps["task-1/fix-1"]
	if len(r.Inputs) != 1 || r.Inputs[0] != j.Log || r.Tier != rs.Items["1"].Tier || r.Round != 1 {
		t.Errorf("fix record %+v", r)
	}
	if b, _ := os.ReadFile(fix.Brief); !strings.Contains(string(b), j.Log) {
		t.Errorf("brief misses the log:\n%s", b)
	}
	// A re-emission with no Action.Inputs keeps the earlier inputs.
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	p.rs.Steps["task-1/fix-1"].State = "done"
	dec := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: "task-1/fix-1", Kind: model.StepKindAgent,
		Role: model.RoleFixer, Task: "1", Statuses: []model.Status{model.StatusDone}}}}}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	if got := p.rs.Steps["task-1/fix-1"]; got.Attempt != 2 || len(got.Inputs) != 1 || got.Inputs[0] != j.Log {
		t.Errorf("re-emitted %+v", got)
	}
}

func TestInputsFallbackIgnoresArchivedRecord(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	// An attempt archived by a replan carries Inputs written for the old plan.
	p.rs.Steps["task-1/implement@r1"] = &state.StepRecord{ID: "task-1/implement", Kind: model.StepKindAgent,
		Role: model.RoleImplementer, Task: "1", State: state.StepStale, Attempt: 1, Inputs: []string{"old-plan.log"}}
	dec := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: "task-1/implement", Kind: model.StepKindAgent,
		Role: model.RoleImplementer, Task: "1", Statuses: []model.Status{model.StatusDone}}}}}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	if got := p.rs.Steps["task-1/implement"]; got.Attempt != 2 || len(got.Inputs) != 0 {
		t.Errorf("fresh implement after replan: attempt %d inputs %v", got.Attempt, got.Inputs)
	}
}

func TestReplanRecomputesStartTierOfKeptLeaf(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[classes]\nschema = [\"db/**\"]\n\n[escalation.start]\ndata-migration = \"sonnet\"\n")
	e.startPlan(three("")...)
	d := e.next()
	e.write("a.txt", "one\n")
	e.agentDone(d, "task-1/implement", writerDone)
	st, rs := e.rs()
	if rs.Items["1"].BaseTree == "" || rs.Items["1"].Tier != 0 {
		t.Fatalf("item before replan %+v", rs.Items["1"])
	}
	if err := st.Update(func(rs *state.RunState) error { rs.Items["1"].Replan = "manual"; return nil }); err != nil {
		t.Fatal(err)
	}
	d = e.next()
	e.step(d, "task-1/replan")
	// The replan keeps leaf 1 and moves it onto schema files, which derive a
	// risk tag with a higher start rung.
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	b = bytes.Replace(b, []byte(`files = ["a.txt"]`), []byte(`files = ["db/m.sql"]`), 1)
	os.WriteFile(plan, b, 0o644)
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	if m := e.step(d, "task-1/implement").Model; m != "sonnet" {
		t.Errorf("model %s: the replanned leaf kept its old start tier", m)
	}
	if _, rs := e.rs(); rs.Items["1"].Tier != 1 || rs.Steps["task-1/implement"].Tier != 1 {
		t.Errorf("tier %d / %d", rs.Items["1"].Tier, rs.Steps["task-1/implement"].Tier)
	}
}

func TestReplanArchivesConsultantAndContextRecords(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.step(d, "task-2/implement")
	e.reportFor(s1, writerDone)
	e.write("a.txt", "one\n")
	e.mustDone("task-1/implement", "", DoneOpts{})
	st, _ := e.rs()
	old := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	if err := st.Update(func(rs *state.RunState) error {
		for _, id := range []string{"task-1/consultant", "human/consultant-1", "human/context-1"} {
			rs.Steps[id] = &state.StepRecord{ID: id, Task: "1", State: "done", Status: model.StatusGuidance, Ended: old, Attempt: 1}
		}
		rs.Items["1"].Replan = "manual"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d = e.next()
	e.step(d, "task-1/replan")
	// A human step of the task still runs when the replan lands.
	if err := st.Update(func(rs *state.RunState) error {
		r := rs.Steps["human/context-1"]
		r.Kind, r.State, r.Status, r.Ended = model.StepKindHuman, state.StepRunning, "", time.Time{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	os.WriteFile(plan, append(b, []byte("\n#### replanned\n")...), 0o644)
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	_, rs := e.rs()
	e.assertArchivedNotRunning(rs, "human/context-1@r1")
	for _, id := range []string{"task-1/consultant", "human/consultant-1", "human/context-1", "task-1/implement", "task-1/replan"} {
		if rs.Steps[id] != nil || rs.Steps[id+"@r1"] == nil {
			t.Errorf("%s: live %v archived %v", id, rs.Steps[id] != nil, rs.Steps[id+"@r1"] != nil)
		}
	}
	// The plan review runs again, then the leaf restarts.
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	s1 = e.step(d, "task-1/implement")
	// A cap hit now goes to the consultant again, not to the human.
	st, _ = e.rs()
	if err := st.Update(func(rs *state.RunState) error { rs.Items["1"].Tier = 99; return nil }); err != nil {
		t.Fatal(err)
	}
	e.reportFor(s1, "status = \"blocked-reasoning\"\n")
	e.mustDone("task-1/implement", "", DoneOpts{})
	d = e.next()
	// A second replan of the same leaf, reached through the consultant's
	// replan result (S17.7: only Apply moves the stored phase), archives
	// under @r2 and keeps @r1.
	e.agentDone(d, "task-1/consultant", "status = \"replan\"\n")
	d = e.next()
	e.step(d, "task-1/replan")
	b, _ = os.ReadFile(plan)
	os.WriteFile(plan, append(b, []byte("\n#### replanned twice\n")...), 0o644)
	e.mustDone("task-1/replan", model.StatusReplanned, DoneOpts{})
	_, rs = e.rs()
	for _, id := range []string{"task-1/replan@r1", "task-1/replan@r2", "task-1/implement@r2", "task-1/consultant@r2"} {
		if rs.Steps[id] == nil {
			t.Errorf("%s missing; keys: %v", id, sortedKeys(rs.Steps))
		}
	}
}

func TestAnsweredConsultantFileReachesImplementBrief(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	e.write("a.txt", "one\n")
	e.agentDone(d, "task-1/implement", writerDone)
	st, _ := e.rs()
	t1 := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["task-1/consultant"] = &state.StepRecord{ID: "task-1/consultant", Task: "1", State: "done",
			Status: model.StatusNeedsHuman, Ended: t1, Report: "/x/consultant.md", Attempt: 1}
		rs.Steps["human/consultant-1"] = &state.StepRecord{ID: "human/consultant-1", Task: "1", State: "done",
			Status: model.StatusAnswered, Ended: t1.Add(time.Hour), Report: "/x/answer.md", Attempt: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d = e.next()
	s := e.step(d, "task-1/implement")
	b, _ := os.ReadFile(s.Brief)
	if !strings.Contains(string(b), "/x/answer.md") || !strings.Contains(string(b), "/x/consultant.md") {
		t.Errorf("brief misses the answer:\n%s", b)
	}
}

func TestStaleReviewAtCommitIsReemitted(t *testing.T) {
	e := newEnv(t)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", reviewPass)
	d = e.next()
	e.write("a.txt", "alpha\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	// The review cites only README.md, so its stamp does not cover a.txt.
	e.agentDone(d, "task-1/review", "status = \"pass-minor\"\n\n[[finding]]\nseverity = \"minor\"\npath = \"README.md\"\nsummary = \"nit\"\n")
	e.write("a.txt", "changed after review\n")
	d = e.next()
	e.step(d, "task-1/code-check")
	e.runCmd("task-1/code-check", "true")
	head := e.git("rev-parse", "HEAD")
	d = e.next()
	if e.git("rev-parse", "HEAD") != head {
		t.Error("a commit was made on a stale review")
	}
	e.step(d, "task-1/review")
	if !e.hasLedger("note", "review is stale") {
		t.Error("no stale note")
	}
}

func TestDoneRefusedWhileJobOfStepIsQueued(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.reportFor(s, writerDone)
	t.Setenv("SPINDLE_TEST_ADMIT", "block")
	st, rs := e.rs()
	tree, _ := gitTree(e.root)
	j, err := startTracked(st.JobsDir(), jobs.RunToken(e.root, rs.ID), "task-1/implement", []string{"true"}, e.root, tree, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Stop(st.JobsDir(), j.ID) })
	waitFor(t, "queued", func() bool { g, err := jobs.Get(st.JobsDir(), j.ID); return err == nil && g.QueuedAt != nil })
	if err := e.done("task-1/implement", "", DoneOpts{}); err == nil || !strings.Contains(err.Error(), "has a live job "+j.ID) {
		t.Fatalf("done with a queued job: %v", err)
	}
	if err := jobs.Stop(st.JobsDir(), j.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job gone", func() bool { g, _ := jobs.Get(st.JobsDir(), j.ID); return !jobs.Alive(g) })
	e.mustDone("task-1/implement", "", DoneOpts{})
}

func TestCheckAskHumanStepIsNotProgress(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	d := e.next()
	e.agentDone(d, "plan-review", "status = \"needs-human\"\n")
	old := checkAskBudget
	checkAskBudget = 30 * time.Second
	defer func() { checkAskBudget = old }()
	// human/plan-review is ready but not yet emitted; only the human can move.
	ids, err := CheckAsk(context.Background(), e.root, e.opts())
	if err != nil || len(ids) != 0 {
		t.Errorf("check-ask %v %v", ids, err)
	}
}

func TestStartSweepsScratchJobs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process tags need /proc")
	}
	scratchJob := func(t *testing.T, e *env, cmd string) (jobs.Job, jobs.Selector, string) {
		scratch, err := workspaceScratch(e.root)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(scratch, "jobs")
		tree, _ := gitTree(e.root)
		j, err := startTracked(dir, jobs.RunToken(e.root, ""), "", []string{"sh", "-c", cmd}, e.root, tree, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		sel := jobs.Selector{Run: jobs.RunToken(e.root, ""), Job: j.ID}
		waitFor(t, "sleeper", func() bool { return len(sleepersOf(dir, sel)) > 0 })
		for _, p := range sleepersOf(dir, sel) {
			trackProc(p.PID, p.Start, "scratch sleeper")
		}
		t.Cleanup(func() {
			_ = jobs.Stop(dir, j.ID)
			for _, p := range sleepersOf(dir, sel) {
				if jobs.PIDAlive(p.PID, p.Start) {
					killPID(p.PID)
				}
			}
		})
		return *j, sel, dir
	}
	owner := func(t *testing.T) *exec.Cmd {
		c := exec.Command("sleep", "20")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		start := jobs.ProcStart(c.Process.Pid)
		trackProc(c.Process.Pid, start, "owner helper")
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		t.Setenv("SPINDLE_OWNER", fmt.Sprintf("%d:%s", c.Process.Pid, start))
		return c
	}
	t.Run("dead owner", func(t *testing.T) {
		e := newEnv(t)
		o := owner(t)
		_, sel, dir := scratchJob(t, e, "setsid sleep 31 >/dev/null 2>&1 & exit 0")
		o.Process.Kill()
		o.Wait()
		if _, err := e.start(e.quickPlan(), true, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "sleeper killed", func() bool { return len(aliveSleepers(dir, sel)) == 0 })
	})
	t.Run("live job and owner survive", func(t *testing.T) {
		e := newEnv(t)
		owner(t)
		_, sel, dir := scratchJob(t, e, "setsid sleep 31 >/dev/null 2>&1 & exec sleep 30")
		if _, err := e.start(e.quickPlan(), true, false); err != nil {
			t.Fatal(err)
		}
		if len(aliveSleepers(dir, sel)) == 0 {
			t.Error("the sweep killed a process of an alive job")
		}
	})
}

func sleepersOf(dir string, sel jobs.Selector) []jobs.TagProc {
	procs, _ := jobs.Tagged(dir, sel)
	var out []jobs.TagProc
	for _, p := range procs {
		if filepath.Base(p.Exe) == "sleep" && len(p.Argv) > 1 && p.Argv[1] == "31" {
			out = append(out, p)
		}
	}
	return out
}

func aliveSleepers(dir string, sel jobs.Selector) []jobs.TagProc {
	var out []jobs.TagProc
	for _, p := range sleepersOf(dir, sel) {
		if jobs.PIDAlive(p.PID, p.Start) {
			out = append(out, p)
		}
	}
	return out
}

func TestAskRecordWritesStatusAndBlocksAreChecked(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[gates]\nalways = [{ name = \"lint\", cmd = \"true\" }]\n")
	e.startPlan(three("")...)
	q := e.write("q.toml", validQuestion("which-db"))
	for _, bad := range []string{"gate/typo", "final/nonsense", "task-1/nonsense", "task-9/implement"} {
		if _, err := Ask(context.Background(), e.root, q, AskOpts{Blocks: []string{bad}}, e.opts()); err == nil || !strings.Contains(err.Error(), "unknown step or task") {
			t.Errorf("--blocks %s: %v", bad, err)
		}
	}
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Blocks: []string{"gate/lint", "final/review", "task-1/review"}}, e.opts()); err != nil {
		t.Fatal(err)
	}
	if s := e.snap(); s.Alert == nil || s.Alert.Kind != "needs-you" || s.Alert.Step != "human/which-db" {
		t.Errorf("status after ask: %+v", s.Alert)
	}
}

func TestPlanCheckRiskKeyIsReadFromTheBlock(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	p := e.write("p.md", strings.Replace(planText("feat", "demo", tk{"1", "A", files("a.txt"), "test = \"true\"\n"}, tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"}),
		"- [ ] do it", "risk = [] in prose\n", 1))
	var out bytes.Buffer
	PlanCommand().Run(context.Background(), []string{"check", p}, &out, &out)
	if !strings.Contains(out.String(), "task 1: no risk key") || strings.Contains(out.String(), "task 2: no risk key") {
		t.Errorf("%q", out.String())
	}
}

func TestCheckAskOutsideRepoAndAskMissingFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var out, errb bytes.Buffer
	if code := CheckAskCommand().Run(context.Background(), nil, &out, &errb); code != 0 || out.Len() != 0 || errb.Len() != 0 {
		t.Errorf("outside a repo: %d %q %q", code, out.String(), errb.String())
	}
	e := newEnv(t)
	t.Chdir(e.root)
	if code := AskCommand().Run(context.Background(), []string{filepath.Join(e.root, "missing.toml")}, &out, &errb); code != 1 {
		t.Errorf("missing file exit %d: %s", code, errb.String())
	}
}

// killPID kills the process pid; the caller has checked it by pid and start
// token.
func killPID(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		p.Kill()
	}
}

// TestNewAttemptDropsStepFacts checks that a new attempt of a step does not
// inherit the previous attempt's facts, so its own agent id is accepted.
func TestNewAttemptDropsStepFacts(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	st := e.rsStore()
	if err := st.WriteFacts(s.ID, state.StepFacts{AgentID: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	p.rs.Steps[s.ID].State = "done"
	dec := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: s.ID, Kind: model.StepKindAgent,
		Role: model.RoleImplementer, Task: "1", Statuses: []model.Status{model.StatusDone}}}}}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	if got := p.rs.Steps[s.ID]; got.Attempt != 2 {
		t.Fatalf("attempt %d, want 2", got.Attempt)
	}
	if _, ok, err := st.ReadFacts(s.ID); err != nil || ok {
		t.Errorf("attempt 2 still sees attempt 1 facts: ok %v err %v", ok, err)
	}
}

// A task that gains a file while its implement runs keeps the result: the
// result covers the task's files, which grew (F48, D12; the 6.3 drop).
func TestDriftKeepsResultOfTaskThatGainedFiles(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	e.step(d, "task-2/implement")
	plan := filepath.Join(e.root, "plan.md")
	b, _ := os.ReadFile(plan)
	os.WriteFile(plan, bytes.Replace(b, []byte(`files = ["a.txt"]`), []byte(`files = ["a.txt", "extra.txt"]`), 1), 0o644)
	e.next()
	e.reportFor(s, writerDone)
	if err := e.done("task-1/implement", "", DoneOpts{}); err != nil {
		t.Fatalf("done: %v", err)
	}
	if _, rs := e.rs(); rs.Steps["task-1/implement"] == nil || rs.Steps["task-1/implement"].State != "done" {
		t.Errorf("the result of the grown task was not recorded: %+v", rs.Steps["task-1/implement"])
	}
}

// parentFixReady starts parentPlan and drives it until parent-1/fix-1 is
// ready after a failed parent check. task-2 (outside the parent) has written
// c.txt and is not reviewed, so c.txt is uncommitted while the fix runs. It
// drives its own leaves so that no writer still runs when the parent check
// is due.
func (e *env) parentFixReady() graph.Decision {
	e.t.Helper()
	e.startPlan(parentPlan()...)
	d := e.next()
	e.write("a.txt", "a\n")
	e.agentDone(d, "task-1.1/implement", writerDone)
	e.write("b.txt", "b\n")
	e.agentDone(d, "task-1.2/implement", writerDone)
	d = e.next()
	e.write("c.txt", "outside, not yet reviewed\n")
	e.agentDone(d, "task-2/implement", writerDone)
	e.runCmd("task-1.1/code-check", "true")
	e.runCmd("task-1.2/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-1.1/review", reviewPass)
	e.agentDone(d, "task-1.2/review", reviewPass)
	e.next()
	e.runCmd("parent-1/check", "exit 1")
	return e.next()
}

// parentFixCommitted re-runs the parent check after the fix and returns the
// parent commit record, which must be done.
func (e *env) parentFixCommitted() *state.StepRecord {
	e.t.Helper()
	e.next()
	e.runCmd("parent-1/check", "true")
	e.next()
	_, rs := e.rs()
	r := rs.Steps["parent-1/commit"]
	if r == nil || r.State != state.StepDone {
		e.t.Fatalf("parent-1/commit not done: %+v", r)
	}
	return r
}

// R18, gap 93: a parent fix's changed files are committed by the parent
// commit, also a file outside the parent's leaf files. The fixer's files are
// the ones its report names: a file another writer changed in the fix window
// stays out, and a file that an unfinished leaf outside the parent declares
// stays for that leaf's commit.
func TestParentFixCommitsFixerFiles(t *testing.T) {
	e := newEnv(t)
	d := e.parentFixReady()
	e.write("a.txt", "a fixed\n")
	e.write("pin_test.txt", "clock pin\n")
	e.write("c.txt", "outside, touched by the fixer too\n")
	// Another writer's undeclared edit lands in the same window.
	e.write("stray.txt", "another writer, in progress\n")
	e.agentDone(d, "parent-1/fix-1", "status = \"done\"\nfiles_changed = [\"a.txt\", \"./pin_test.txt\", \"c.txt\"]\ntests = \"go test\"\n")
	e.parentFixCommitted()
	if got := e.lastSubject(); !strings.Contains(got, "parent 1 fix") {
		t.Fatalf("last commit %q, want the parent fix commit", got)
	}
	if got := e.git("show", "--name-only", "--format=", "HEAD"); got != "a.txt\npin_test.txt" {
		t.Errorf("parent fix commit holds %q, want a.txt and pin_test.txt", got)
	}
	for _, rel := range []string{"a.txt", "pin_test.txt"} {
		if !e.planClean(rel) {
			t.Errorf("%s left uncommitted after the parent fix: %s", rel, e.git("status", "--porcelain"))
		}
	}
	if e.planClean("c.txt") {
		t.Errorf("c.txt of the unreviewed task 2 was committed by the parent fix")
	}
	if e.planClean("stray.txt") {
		t.Errorf("stray.txt of a concurrent writer was swept into the parent fix commit")
	}
}

// R18: a parent fix that changed no file makes no commit; the parent commit
// step still ends.
func TestParentFixNoChangeNoCommit(t *testing.T) {
	e := newEnv(t)
	d := e.parentFixReady()
	head := e.git("rev-parse", "HEAD")
	e.agentDone(d, "parent-1/fix-1", "status = \"done\"\nfiles_changed = []\ntests = \"go test\"\n")
	e.parentFixCommitted()
	if got := e.git("rev-parse", "HEAD"); got != head {
		t.Errorf("a parent fix that changed nothing made commit %q", e.lastSubject())
	}
}

// R18: a fix record with no saved trees, or no report, scopes the parent
// commit to the leaf files alone.
func TestParentFixFilesWithoutTrees(t *testing.T) {
	pl := &plan.Plan{Order: []model.TaskID{"1", "1.1", "2"}, Tasks: map[model.TaskID]*plan.Task{
		"1":   {ID: "1", Children: []model.TaskID{"1.1"}},
		"1.1": {ID: "1.1", Parent: "1", Files: []string{"src/a.go"}},
		"2":   {ID: "2", Files: []string{"src/c.go"}},
	}}
	p := &pass{plan: pl, rs: &state.RunState{}}
	for _, fix := range []*state.StepRecord{
		{Report: "/nonexistent/report.md"},
		{BaseTree: "base", Report: "/nonexistent/report.md"},
		{BaseTree: "base", Tree: "tree"},
		{BaseTree: "base", Tree: "tree", Report: "/nonexistent/report.md"},
	} {
		got, err := p.parentFixFiles(pl.Tasks["1"], fix)
		if err != nil || !slices.Equal(got, []string{"src/a.go"}) {
			t.Errorf("fix %+v: files %v, %v; want the leaf files", fix, got, err)
		}
	}
}

// R18: a fix report that does not parse falls back to the leaf files and
// writes a ledger note that says so, so the fallback is visible in the run.
func TestParentFixFilesUnreadableReportNote(t *testing.T) {
	pl := &plan.Plan{Order: []model.TaskID{"1", "1.1"}, Tasks: map[model.TaskID]*plan.Task{
		"1":   {ID: "1", Children: []model.TaskID{"1.1"}},
		"1.1": {ID: "1.1", Parent: "1", Files: []string{"src/a.go"}},
	}}
	store, err := state.NewRun(t.TempDir(), &state.RunState{ID: "fix-note"})
	if err != nil {
		t.Fatal(err)
	}
	p := &pass{plan: pl, rs: &state.RunState{}, store: store, mark: true}
	fix := &state.StepRecord{ID: "parent-1/fix-1", BaseTree: "base", Tree: "tree", Report: "/nonexistent/report.md"}
	got, err := p.parentFixFiles(pl.Tasks["1"], fix)
	if err != nil || !slices.Equal(got, []string{"src/a.go"}) {
		t.Fatalf("files %v, %v; want the leaf files", got, err)
	}
	evs, err := store.ReadLedger()
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == state.KindNote && strings.Contains(ev.Text, "parent fix report unreadable, committing leaf files only") {
			return
		}
	}
	t.Errorf("no fallback note in the ledger: %+v", evs)
}
