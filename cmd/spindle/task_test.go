//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// fakesEnv names a file with the fakes for a test binary that acts as spindle.
// Without it, the binary is spindle as it is released.
const fakesEnv = "SPINDLE_TEST_FAKES"

// fakes is the content of that file.
type fakes struct {
	Harness  string // the address of the fake
	Server   landtest.Server
	Limits   dispatch.Limits
	AutoLand bool // true: keep production Publisher (falls back to nil on local remote) + land.Direct Backend
}

// useFakes gives this process the fakes that the environment names.
func useFakes() {
	file := os.Getenv(fakesEnv)
	if file == "" {
		return
	}
	var f fakes
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	if f.Harness != "" {
		taskOptions.Harnesses = map[string]session.Harness{fake.Name: fake.Connect(f.Harness)}
	}
	taskOptions.Limits = f.Limits
	if !f.AutoLand {
		taskOptions.Publisher = func(_ context.Context, t *trunk.Trunk) (land.Publisher, error) {
			return land.PullRequests{Trunk: t, Server: f.Server}, nil
		}
		taskOptions.Backend = nil
	}
}

// testLimit ends a test that hangs.
const testLimit = 4 * time.Minute

// site is a repository with a remote, a pull request server and a harness.
type site struct {
	t     *testing.T
	dir   string // the main checkout
	fakes fakes
	file  string // of the fakes, empty for spindle as it is released
	fake  *fake.Fake
	env   []string
}

// newRepo makes a repository with a remote. files are names and contents.
func newRepo(t *testing.T, files ...string) *site {
	t.Helper()
	top := t.TempDir()
	remote, seed := filepath.Join(top, "remote.git"), filepath.Join(top, "seed")
	s := &site{t: t, dir: filepath.Join(top, "repo")}
	s.fakes.Server = landtest.Server{Dir: filepath.Join(top, "pulls"), Repo: remote}
	s.env = []string{asSpindleEnv + "=1", "HOME=" + top, "XDG_CONFIG_HOME=" + top}
	testutil.RunGit(t, top, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, top, "init", "-q", "-b", "main", seed)
	for i := 0; i < len(files); i += 2 {
		put(t, filepath.Join(seed, files[i]), files[i+1])
	}
	put(t, filepath.Join(seed, "app.txt"), "one\n")
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, top, "clone", "-q", remote, s.dir)
	if err := os.Mkdir(s.fakes.Server.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

// newSite is newRepo with the fake harness.
func newSite(t *testing.T) *site {
	t.Helper()
	s := newRepo(t, "docs/spindle/control.toml", "[profiles.big]\nharness = \"fake\"\n")
	s.fake = fake.Start(t, testLimit)
	s.fakes.Harness = s.fake.Address()
	// Only the waits between two looks are shorter. No machine is too slow then.
	l := dispatch.DefaultLimits()
	l.Pass, l.Server, l.Poll = 20*time.Millisecond, 100*time.Millisecond, 30*time.Millisecond
	l.Gap, l.Idle, l.Retry = 150*time.Millisecond, 150*time.Millisecond, 100*time.Millisecond
	s.fakes.Limits = l
	data, err := json.Marshal(s.fakes)
	if err != nil {
		t.Fatal(err)
	}
	s.file = filepath.Join(filepath.Dir(s.dir), "fakes.json")
	put(t, s.file, string(data))
	s.env = append(s.env, fakesEnv+"="+s.file)
	return s
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *site) command(dir string, args ...string) *exec.Cmd {
	s.t.Helper()
	program, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), s.env...)
	return cmd
}

// spindleIn runs a command in a folder.
func (s *site) spindleIn(dir string, args ...string) (code int, stdout, stderr string) {
	s.t.Helper()
	cmd := s.command(dir, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errs.String()
}

// spindle runs a command that must succeed in the main checkout.
func (s *site) spindle(args ...string) string {
	s.t.Helper()
	code, out, errs := s.spindleIn(s.dir, args...)
	if code != 0 {
		s.t.Fatalf("spindle %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errs)
	}
	return out
}

// refuses runs a command that must be refused with these texts.
func (s *site) refuses(dir string, args []string, want ...string) {
	s.t.Helper()
	code, out, errs := s.spindleIn(dir, args...)
	line := "spindle " + strings.Join(args, " ")
	if code != 2 || out != "" || !strings.HasPrefix(errs, "refused: ") {
		s.t.Errorf("%s: exit %d, %q, %q", line, code, out, errs)
	}
	_, valid, found := strings.Cut(errs, "\nvalid now:\n")
	if !found || !strings.HasPrefix(valid, "  spindle ") {
		s.t.Errorf("%s lists no valid command:\n%s", line, errs)
	}
	for _, w := range want {
		if !strings.Contains(errs, w) {
			s.t.Errorf("%s does not say %q:\n%s", line, w, errs)
		}
	}
}

// draft writes the folder of a task, and returns it relative to the checkout.
func (s *site) draft(id string, needs ...string) string {
	s.t.Helper()
	for i, n := range needs {
		needs[i] = fmt.Sprintf("%q", n)
	}
	dir := filepath.Join(".spindle", "drafts", id)
	put(s.t, filepath.Join(s.dir, dir, "task.toml"), fmt.Sprintf(
		"title = \"Title of %s\"\nneeds = [%s]\ntouches = [\"%s.txt\"]\n\n[[accept]]\nrule = \"it works\"\ncheck = \"test -f %s.txt\"\ndeliverable = true\n",
		id, strings.Join(needs, ", "), id, id))
	put(s.t, filepath.Join(s.dir, dir, "spec.md"), "# Spec of "+id+"\n")
	return dir
}

func (s *site) worktree(id string) string { return filepath.Join(s.dir+".spindle", id) }

// own is spindle as a session of the harness runs it. The session has the
// environment of the harness, so the command line brings the rest.
func (s *site) own(args ...string) []string {
	return slices.Concat([]string{"env"}, s.env, s.command(s.dir, args...).Args)
}

// builds is a session that does the steps, commits one file and claims the end,
// paired with a read-only end reviewer script for the task.
func (s *site) builds(id string, steps ...fake.Step) {
	s.t.Helper()
	const report = "summary = \"does it\"\ninterface = \"a file\"\nnot_done = \"None\"\n\n[[evidence]]\nrule = \"it works\"\nproof = \"ran it\"\n"
	s.fake.Play(fake.Rule{Dir: s.worktree(id), Scripts: []fake.Script{{Steps: slices.Concat(
		[]fake.Step{fake.Hook(session.HookStart, s.own("hook", "session-start")...)}, steps,
		[]fake.Step{
			fake.Commit(id+".txt", "work on "+id+"\n"),
			fake.Write(".spindle/report.toml", report),
			fake.Claim(s.own("task", "finish", "--report", ".spindle/report.toml")...),
			fake.Hook(session.HookStop, s.own("hook", "stop")...),
		})}}})
	rev := fmt.Sprintf(`verdict = "pass"
coverage = "full"
reviewed_files = ["%s.txt"]
not_checked = "None"

[[answers]]
question = "reached"
answer = "yes"
evidence = "checked"

[[answers]]
question = "unguarded-rule"
answer = "no"
evidence = "checked"

[[answers]]
question = "type/gates"
answer = "no"
evidence = "checked"

[[answers]]
question = "type/login"
answer = "no"
evidence = "checked"

[[answers]]
question = "type/migrations"
answer = "no"
evidence = "checked"

[[answers]]
question = "type/payments"
answer = "no"
evidence = "checked"
`, id)
	s.fake.Play(fake.Rule{
		Prompt: fmt.Sprintf("You are the read-only end reviewer for task %q", id),
		Scripts: []fake.Script{{Steps: []fake.Step{
			fake.Hook(session.HookStart, s.own("hook", "session-start")...),
			fake.Write(".spindle/review.toml", rev),
			fake.Claim(s.own("task", "finish", "--report", ".spindle/review.toml")...),
			fake.Hook(session.HookStop, s.own("hook", "stop")...),
		}}},
	})
}

func (s *site) runs(id string) []fake.Run {
	s.t.Helper()
	return slices.DeleteFunc(s.fake.Runs(), func(r fake.Run) bool { return r.Ref.Dir != s.worktree(id) })
}

func (s *site) until(what string, cond func() bool) {
	s.t.Helper()
	for end := time.Now().Add(90 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("this does not happen: %s", what)
		}
	}
}

// merge waits for the pull request of the task and merges it, as the user does.
func (s *site) merge(id string) {
	s.t.Helper()
	url := ""
	s.until(id+" has a pull request", func() bool {
		pulls, err := s.fakes.Server.Pulls()
		if err != nil {
			s.t.Fatal(err)
		}
		for _, p := range pulls {
			if p.Branch == trunk.CandidateBranch(id) && p.State == landtest.Open {
				url = p.URL
			}
		}
		return url != ""
	})
	if err := s.fakes.Server.Merge(url); err != nil {
		s.t.Fatal(err)
	}
}

// server is a spindle serve at work.
type server struct {
	s    *site
	cmd  *exec.Cmd
	mu   sync.Mutex
	out  bytes.Buffer // both outputs
	done func() int
}

func (v *server) Write(p []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.out.Write(p)
}

func (v *server) said() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.out.String()
}

func (s *site) serve(args ...string) *server {
	s.t.Helper()
	v := &server{s: s, cmd: s.command(s.dir, append([]string{"serve"}, args...)...)}
	v.cmd.Stdout, v.cmd.Stderr = v, v
	if err := v.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	v.done = sync.OnceValue(func() int {
		_ = v.cmd.Wait()
		return v.cmd.ProcessState.ExitCode()
	})
	s.t.Cleanup(func() {
		_ = v.cmd.Process.Kill()
		v.done()
		if s.t.Failed() {
			s.t.Logf("serve said:\n%s", v.said())
		}
	})
	return v
}

func (v *server) says(text string) {
	v.s.t.Helper()
	v.s.until("serve says "+text, func() bool { return strings.Contains(v.said(), text) })
}

// interrupt is Ctrl-C. It returns the exit code.
func (v *server) interrupt() int {
	v.s.t.Helper()
	if err := v.cmd.Process.Signal(syscall.SIGINT); err != nil {
		v.s.t.Fatal(err)
	}
	return v.done()
}

// Item 1 of "Done when": three tasks that need each other complete when each
// pull request is merged, and nobody asks for the next one.
func TestAChainOfTasksCompletes(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	ids := []string{"model", "export", "page"}
	for _, id := range ids {
		s.builds(id)
	}
	added := s.spindle("task", "add", s.draft("model"), s.draft("export", "model"), s.draft("page", "export"))
	if !strings.Contains(added, ": model, export, page\n") || !strings.Contains(added, "spindle serve is not running") {
		t.Errorf("task add said:\n%s", added)
	}
	v := s.serve()
	for _, id := range ids {
		s.merge(id)
	}
	v.says("page: is cleaned up")
	if code := v.interrupt(); code != 0 {
		t.Errorf("serve ended with %d", code)
	}
	said := v.said()
	t.Logf("spindle task add said:\n%sspindle serve said:\n%s", added, said)
	at := 0
	for _, want := range []string{
		"spindle serve starts",
		"model: the session began to work", "model: the agent finished", "model: its pull request waits for you to merge it: https://", "model: closed on the main branch",
		"export: the session began to work", "export: closed on the main branch",
		"page: the session began to work", "page: closed on the main branch",
		"stopped; the sessions go on",
	} {
		i := strings.Index(said[at:], want)
		if i < 0 {
			t.Fatalf("serve does not say %q in this place", want)
		}
		at += i
	}
	if strings.Contains(said, "problem:") {
		t.Error("serve met a problem")
	}
	testutil.RunGit(t, s.dir, "fetch", "-q")
	for _, id := range ids {
		if got := testutil.RunGit(t, s.dir, "show", "origin/main:"+id+".txt"); got != "work on "+id {
			t.Errorf("%s.txt on trunk is %q", id, got)
		}
		if n := len(s.runs(id)); n != 1 {
			t.Errorf("%s had %d sessions", id, n)
		}
	}
	if out := s.spindle("status"); out != "" {
		t.Errorf("status after the end:\n%s", out)
	}
	if out := s.spindle("status", "model"); !strings.Contains(out, "model was closed as done on ") {
		t.Errorf("status of a closed task:\n%s", out)
	}
}

// One session outlives a Ctrl-C and a kill of serve, and its task completes.
func TestServeEndsAndStartsAgain(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.builds("export", fake.Await(".spindle/go"))
	s.spindle("task", "add", s.draft("export"))
	lives := func(after string) {
		t.Helper()
		if runs := s.runs("export"); len(runs) != 1 || !runs[0].Ended.IsZero() {
			t.Fatalf("after %s: %+v", after, runs)
		}
	}
	first := s.serve()
	first.says("export: the session began to work")
	if code := first.interrupt(); code != 0 || !strings.Contains(first.said(), "stopped; the sessions go on") {
		t.Errorf("Ctrl-C: exit %d\n%s", code, first.said())
	}
	lives("Ctrl-C")
	second := s.serve()
	second.says("spindle serve starts")
	s.until("the second serve has the lock", func() bool { return !strings.Contains(s.spindle("status"), "serve is not running") })
	_ = second.cmd.Process.Kill()
	second.done()
	lives("a kill")
	if !strings.Contains(s.spindle("status"), "serve is not running") {
		t.Error("status believes that the killed serve runs")
	}
	third := s.serve()
	put(t, filepath.Join(s.worktree("export"), ".spindle", "go"), "")
	s.merge("export")
	third.says("export: is cleaned up")
	if n := len(s.runs("export")); n != 1 {
		t.Errorf("%d sessions, want 1", n)
	}
}

func TestOnlyOneServe(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	first := s.serve()
	s.until("serve has the lock", func() bool {
		_, err := os.Stat(filepath.Join(s.dir, ".git", "spindle", "serve.lock"))
		return err == nil
	})
	first.says("spindle serve starts")
	s.refuses(s.dir, []string{"serve"}, "another spindle serve runs in this repository", "spindle status")
	s.refuses(s.dir, []string{"serve", "--once"}, "another spindle serve runs in this repository")
	if code := first.interrupt(); code != 0 {
		t.Errorf("the first serve ended with %d", code)
	}
	if out := s.spindle("serve", "--once"); !strings.Contains(out, "the pass is complete") {
		t.Errorf("serve --once:\n%s", out)
	}
}

func TestEachCommandCanRefuse(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.builds("busy", fake.Await(".spindle/go"))
	cycle, other := s.draft("cycle-a", "cycle-b"), s.draft("cycle-b", "cycle-a")
	s.refuses(s.dir, []string{"task", "add", cycle, other}, "docs/spindle/tasks/cycle-a/task.toml", "spindle task add [--check] [--now] <dir>...")
	s.refuses(s.dir, []string{"task", "add", "--check", s.draft("lost", "nobody")}, "nobody")
	s.refuses(s.dir, []string{"task", "add", "no-such-folder"}, "no-such-folder")
	s.refuses(s.dir, []string{"task", "reply", "lost", "go on"}, `there is no task "lost"`)
	s.refuses(s.dir, []string{"task", "cancel", "lost"}, `there is no task "lost"`)
	s.refuses(s.dir, []string{"task", "cancel", "../lost"}, "is no task id")

	if out := s.spindle("task", "add", "--check", s.draft("busy")); !strings.Contains(out, "nothing was written: busy") {
		t.Errorf("task add --check:\n%s", out)
	}
	s.spindle("task", "add", s.draft("busy"), s.draft("later", "busy"))
	s.refuses(s.dir, []string{"status", "lost"}, `there is no task "lost"`)
	s.refuses(s.dir, []string{"task", "cancel", "busy"}, "busy is planned; needed by later", "spindle status busy")
	s.refuses(s.dir, []string{"task", "reply", "later", "go on"}, "later is planned; reply is not possible now", "spindle task cancel later")
	builder := []string{"this folder is in no task worktree", "spindle status"}
	s.refuses(s.dir, []string{"task", "finish", "--report", "r.toml"}, builder...)
	s.refuses(s.dir, []string{"task", "block", "why?"}, builder...)

	v := s.serve()
	v.says("busy: the session began to work")
	s.refuses(s.dir, []string{"task", "reply", "busy"}, "busy is building; the text is missing", `spindle task reply busy "<text>" [[--fresh] --now]`)
	s.refuses(s.dir, []string{"task", "reply", "busy", "x", "--fresh"}, "--fresh needs --now")
	tree := s.worktree("busy")
	s.refuses(tree, []string{"task", "finish", "--report", "r.toml"}, "only the session of the builder can claim", "spindle task block")
	s.refuses(tree, []string{"task", "block", "why?"}, "only the session of the builder can claim")
	for _, args := range [][]string{{"add", filepath.Join(s.dir, s.draft("busy"))}, {"reply", "busy", "go on"}, {"cancel", "busy"}} {
		s.refuses(tree, append([]string{"task"}, args...), "is for the user only", "spindle task finish --report <file>")
	}
	// Of the hooks, only this one may refuse.
	stop := s.command(tree, "hook", "stop")
	stop.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, s.runs("busy")[0].Ref.ID))
	said, _ := stop.CombinedOutput()
	if code := stop.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(said), "spindle task finish --report <file>") ||
		!strings.Contains(string(said), `spindle task block "<reason or question>"`) {
		t.Errorf("hook stop: exit %d, %s", code, said)
	}
	if out := s.spindle("task", "reply", "busy", "use tabs"); !strings.Contains(out, "gets the text when it finishes") {
		t.Errorf("task reply:\n%s", out)
	}
	if out := s.spindle("status", "busy"); !strings.Contains(out, "use tabs") || !strings.Contains(out, "you replied") || !strings.Contains(out, "fake open ") {
		t.Errorf("status busy:\n%s", out)
	}
	if out := s.spindle("task", "reply", "busy", "--now", "use spaces"); !strings.Contains(out, "gets the text first") {
		t.Errorf("task reply --now:\n%s", out)
	}
	if out := s.spindle("task", "cancel", "later"); !strings.Contains(out, "later is cancelled") {
		t.Errorf("task cancel:\n%s", out)
	}
	s.refuses(s.dir, []string{"task", "cancel", "later"}, "later is cancelled; the task is closed", "spindle status later")
	// Closed task reply refusal omits `task add` from valid now.
	_, _, replyClosedErr := s.spindleIn(s.dir, "task", "reply", "later", "hi")
	if strings.Contains(replyClosedErr, "spindle task add") || !strings.Contains(replyClosedErr, "later was closed as cancelled on ") {
		t.Errorf("reply on closed task:\n%s", replyClosedErr)
	}
}

// A question of the agent waits for the user, and the answer sends it on.
func TestAQuestionIsAnswered(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.builds("export")
	ask := fake.Script{Steps: []fake.Step{
		fake.Hook(session.HookStart, s.own("hook", "session-start")...),
		fake.Hook(session.HookStop, s.own("hook", "stop")...), // refused, because there is no claim
		fake.Claim(s.own("task", "block", "tabs or spaces?")...),
		fake.Hook(session.HookStop, s.own("hook", "stop")...),
	}}
	s.fake.Play(fake.Rule{Dir: s.worktree("export"), Prompt: "Build the task", Scripts: []fake.Script{ask}})
	s.spindle("task", "add", s.draft("export"))
	v := s.serve()
	v.says("export: the agent asked: tabs or spaces? (waits for you: spindle status export)")
	if out := s.spindle("status"); !strings.Contains(out, "tabs or spaces?") {
		t.Errorf("status:\n%s", out)
	}
	s.spindle("task", "reply", "export", "tabs")
	s.merge("export")
	v.says("export: is cleaned up")
	if runs := s.runs("export"); len(runs) != 2 || !strings.Contains(strings.Join(runs[1].Texts, "\n"), "tabs") {
		t.Errorf("runs: %+v", runs)
	}
}

// The profile of a task went away after the task was added.
func TestStatusNamesAnUnknownProfile(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.spindle("task", "add", s.draft("export"))
	put(t, filepath.Join(s.dir, "docs/spindle/control.toml"), "profile = \"other\"\n\n[profiles.other]\nharness = \"fake\"\n")
	toml := filepath.Join(s.dir, "docs/spindle/tasks/export/task.toml")
	testutil.RunGit(t, s.dir, "pull", "-q")
	data, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	put(t, toml, "profile = \"big\"\n"+string(data))
	testutil.RunGit(t, s.dir, "commit", "-qam", "another profile")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")
	for _, args := range [][]string{{"status"}, {"status", "export"}} {
		if out := s.spindle(args...); !strings.Contains(out, `no profile "big"`) || !strings.Contains(out, "waiting on you") && !strings.Contains(out, "waits for you") {
			t.Errorf("%s:\n%s", args, out)
		}
	}
}

func TestServeNeedsARemoteAndAValidControlFile(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	put(t, filepath.Join(s.dir, "docs/spindle/control.toml"), "max_tasks = 0\n")
	testutil.RunGit(t, s.dir, "commit", "-qam", "break it")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")
	checkServeRefusal := func(want string) {
		t.Helper()
		s.refuses(s.dir, []string{"serve"}, want, "spindle status")
		_, out, errs := s.spindleIn(s.dir, "serve")
		if out != "" {
			t.Errorf("refused serve printed to stdout: %q", out)
		}
		if _, valid, ok := strings.Cut(errs, "\nvalid now:\n"); ok && strings.Contains(valid, "spindle serve") {
			t.Errorf("refused serve listed spindle serve under valid now:\n%s", errs)
		}
	}
	checkServeRefusal("max_tasks: 0 lets no task start")
	testutil.RunGit(t, s.dir, "remote", "remove", "origin")
	checkServeRefusal("git remote add origin <url>")
	s.refuses(s.dir, []string{"task", "add", s.draft("export")}, "git remote add origin <url>")
}

// The server takes no push to trunk. The change goes to a branch.
func TestAddWithoutTheRightToPush(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	hook := filepath.Join(s.fakes.Server.Repo, "hooks", "pre-receive")
	put(t, hook, "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" != refs/heads/main ] || { echo protected >&2; exit 1; }; done\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errs := s.spindleIn(s.dir, "task", "add", s.draft("export"))
	if code != 1 || !strings.Contains(errs, "the server refused") || !strings.Contains(errs, "gh pr create --fill --head spindle-change/") {
		t.Errorf("exit %d, %s", code, errs)
	}
}

// The released binary registers the real Claude Code and Codex harnesses and
// never registers any fake harness.
func TestReleasedBinaryRegistersRealHarnesses(t *testing.T) {
	t.Parallel()
	if taskOptions.Harnesses["claude-code"] == nil {
		t.Error("released taskOptions missing claude-code harness")
	}
	if taskOptions.Harnesses["codex"] == nil {
		t.Error("released taskOptions missing codex harness")
	}
	if taskOptions.Harnesses[fake.Name] != nil {
		t.Error("released taskOptions must not register fake harness")
	}

	s := newRepo(t)
	s.spindle("task", "add", s.draft("export"))
	if out := s.spindle("status"); !strings.Contains(out, "1 open: 1 ready") || strings.Contains(out, "does not support") {
		t.Errorf("status with default claude-code profile:\n%s", out)
	}

	// A codex profile is also accepted by the released binary.
	testutil.RunGit(t, s.dir, "pull", "-q")
	put(t, filepath.Join(s.dir, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"codex\"\npermission = \"workspace-write\"\n")
	testutil.RunGit(t, s.dir, "add", "docs/spindle/control.toml")
	testutil.RunGit(t, s.dir, "commit", "-q", "-m", "use codex profile")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")
	if out := s.spindle("status"); !strings.Contains(out, "1 open: 1 ready") || strings.Contains(out, "does not support") {
		t.Errorf("status with codex profile:\n%s", out)
	}

	// An unknown (or fake) harness in control.toml is reported by status and
	// refused by serve, naming the registered real harnesses.
	put(t, filepath.Join(s.dir, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"fake\"\n")
	testutil.RunGit(t, s.dir, "commit", "-qam", "use fake harness")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")
	if out := s.spindle("status"); !strings.Contains(out, "does not support") || !strings.Contains(out, `"fake"`) || !strings.Contains(out, "claude-code") || !strings.Contains(out, "codex") {
		t.Errorf("status with fake harness:\n%s", out)
	}
	// Released serve supports local scratch remotes via land.Direct (no GitHub
	// remote required), so it reaches control.toml validation directly and
	// refuses "fake" while naming the registered real harnesses.
	s.refuses(s.dir, []string{"serve", "--once"}, `does not support "fake"`, "claude-code", "codex")
	// With the local PR server (and still using the real registered harnesses),
	// serve refuses the fake harness and names claude-code and codex.
	s.fakes.Limits = dispatch.DefaultLimits()
	data, err := json.Marshal(s.fakes)
	if err != nil {
		t.Fatal(err)
	}
	s.file = filepath.Join(filepath.Dir(s.dir), "fakes-real-harnesses.json")
	put(t, s.file, string(data))
	s.env = append(s.env, fakesEnv+"="+s.file)
	s.refuses(s.dir, []string{"serve", "--once"}, `does not support "fake"`, "claude-code", "codex")

	s.spindle("task", "cancel", "export")
}

func TestStatusShowsTheTasksThenTheRun(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	run := filepath.Join(s.dir, ".spindle", "status.json")
	// Without tasks, everything is as it was.
	if code, out, errs := s.spindleIn(s.dir, "status"); code != 0 || out != "" || errs != "" {
		t.Errorf("status without tasks: exit %d, %q, %q", code, out, errs)
	}
	if code, out, errs := s.spindleIn(s.dir, "status", "export"); code != 2 || out != "" || errs != "spindle: status takes no positional arguments\n" {
		t.Errorf("status export without tasks: exit %d, %q, %q", code, out, errs)
	}
	put(t, run, `{"schema":1,"run":"2026-12-28-feat-old","active":true,"updated":"2026-12-28T10:00:00Z","phase":"building","percent":40,"done":2,"total":5,"running":[],"next":[]}`)
	// The last line of the digest tells its age.
	ageless := func(out string) string { before, _, _ := strings.Cut(out, "\nupdated: "); return before }
	digest := ageless(s.spindle("status"))
	if !strings.Contains(digest, "2026-12-28-feat-old") {
		t.Fatalf("the digest of the run:\n%s", digest)
	}
	s.spindle("task", "add", s.draft("export"))
	graph := ageless(s.spindle("status"))
	if !strings.HasPrefix(graph, "1 open: 1 ready") || !strings.HasSuffix(graph, "\n\n"+digest) {
		t.Errorf("status with both:\n%s", graph)
	}
	if brief := ageless(s.spindle("status", "--brief")); brief != digest {
		t.Errorf("status --brief:\n%s", brief)
	}
	if line := s.spindle("status", "--line"); strings.Contains(line, "export") {
		t.Errorf("status --line: %s", line)
	}
	if err := os.Remove(run); err != nil {
		t.Fatal(err)
	}
	if out := s.spindle("status"); !strings.HasPrefix(graph, out) {
		t.Errorf("status without the run:\n%s", out)
	}
	if out := s.spindle("status", "export"); !strings.HasPrefix(out, "export: Title of export\n") {
		t.Errorf("status export:\n%s", out)
	}
}

// Neither a missing repository nor a missing remote changes the old digest.
func TestStatusWithoutATrunk(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	alone := filepath.Join(filepath.Dir(s.dir), "alone")
	testutil.RunGit(t, filepath.Dir(s.dir), "init", "-q", alone)
	for _, dir := range []string{alone, t.TempDir()} {
		put(t, filepath.Join(dir, ".spindle", "status.json"),
			`{"schema":1,"run":"2026-12-28-feat-old","active":true,"updated":"2026-12-28T10:00:00Z","phase":"building","percent":40,"done":2,"total":5,"running":[],"next":[]}`)
		if code, out, errs := s.spindleIn(dir, "status"); code != 0 || !strings.HasPrefix(out, "spindle run ") || !strings.Contains(out, "2026-12-28-feat-old") || errs != "" {
			t.Errorf("status in %s: exit %d, %q, %q", dir, code, out, errs)
		}
		if code, _, errs := s.spindleIn(dir, "status", "export"); code != 2 || errs != "spindle: status takes no positional arguments\n" {
			t.Errorf("status export in %s: exit %d, %q", dir, code, errs)
		}
	}
}

func TestHooksOutsideATaskWorktree(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	quiet := func(dir, event string) {
		t.Helper()
		if code, out, errs := s.spindleIn(dir, "hook", event); code != 0 || out != "" || errs != "" {
			t.Errorf("hook %s in %s: exit %d, %q, %q", event, dir, code, out, errs)
		}
	}
	for _, dir := range []string{s.dir, t.TempDir()} {
		quiet(dir, "session-start")
		quiet(dir, "stop")
	}
	if code, _, errs := s.spindleIn(s.dir, "hook", "pre-tool"); code != 1 || !strings.Contains(errs, "usage: spindle hook") {
		t.Errorf("an unknown event: exit %d, %s", code, errs)
	}
	s.spindle("task", "add", s.draft("export"))
	quiet(s.dir, "stop")
	if out := s.spindle("hook", "session-start"); !strings.Contains(out, "export") || !strings.Contains(out, "spindle serve is not running") {
		t.Errorf("session-start with a ready task:\n%s", out)
	}
	if strings.Contains(s.spindle("help"), "hook ") {
		t.Error("the usage shows the hook command")
	}
}

// Once every task is closed, `spindle status` still falls back to an active
// old-engine run; `-h`/`--help`, extra args, and `-- <id>` all work cleanly.
func TestStatusClosedFallbackAndArguments(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	s.spindle("task", "add", s.draft("export"))
	s.spindle("task", "cancel", "export")

	run := filepath.Join(s.dir, ".spindle", "status.json")
	put(t, run, `{"schema":1,"run":"2026-12-28-feat-old","active":true,"updated":"2026-12-28T10:00:00Z","phase":"building","percent":40,"done":2,"total":5,"running":[],"next":[]}`)
	if out := s.spindle("status"); !strings.Contains(out, "2026-12-28-feat-old") {
		t.Errorf("status after all tasks closed did not show active old run:\n%s", out)
	}
	for _, flag := range []string{"-h", "--help"} {
		code, out, errs := s.spindleIn(s.dir, "status", flag)
		if code != 0 || errs != "" || !strings.Contains(out, "spindle status [<id>]") || !strings.Contains(out, "--line | --brief") {
			t.Errorf("status %s: exit %d, %q, %q", flag, code, out, errs)
		}
	}
	if code, out, errs := s.spindleIn(s.dir, "status", "a", "b"); code != 2 || out != "" || !strings.Contains(errs, "status takes at most one task id") {
		t.Errorf("status a b: exit %d, %q, %q", code, out, errs)
	}
	s.refuses(s.dir, []string{"status", "--", "-id"}, `there is no task "-id"`)
}

// Closed tasks sanitize untrusted title bytes and surface newer-spindle or
// damaged closing files; a Board error on `status <id>` does not append a
// spurious old-status positional-argument error.
func TestStatusClosedSanitizedNewerOutcomeAndBoardError(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	testutil.RunGit(t, s.dir, "pull", "-q")
	put(t, filepath.Join(s.dir, "docs/spindle/closed/ansi.tsv"),
		"2026-12-30\tansi\tdone\t"+strings.Repeat("a", 40)+"\t-\tTitle \x1b[31mred\x1b[0m \u202ebidi\n")
	put(t, filepath.Join(s.dir, "docs/spindle/closed/future.tsv"),
		"2026-12-30\tfuture\tsuperseded\t"+strings.Repeat("a", 40)+"\t-\tFuture outcome task\n")
	testutil.RunGit(t, s.dir, "add", "docs/spindle/closed/")
	testutil.RunGit(t, s.dir, "commit", "-q", "-m", "add closed tasks")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")

	out := s.spindle("status", "ansi")
	if strings.ContainsAny(out, "\x1b\u202e") || !strings.Contains(out, "ansi was closed as done on 2026-12-30") {
		t.Errorf("status ansi:\n%q", out)
	}
	out = s.spindle("status", "future")
	if !strings.Contains(out, "update spindle") || !strings.Contains(out, "cannot be read") {
		t.Errorf("status future:\n%s", out)
	}

	// Create a store record then remove the remote so Board fails on `status <id>`.
	put(t, filepath.Join(s.dir, ".git", "spindle", "tasks", "ansi.json"), `{"schema":99,"task":"ansi"}`)
	testutil.RunGit(t, s.dir, "remote", "remove", "origin")
	code, _, errs := s.spindleIn(s.dir, "status", "ansi")
	if code != 1 || !strings.Contains(errs, "the tasks cannot be read") || strings.Contains(errs, "takes no positional arguments") {
		t.Errorf("status ansi without remote: exit %d, %q", code, errs)
	}
}

// A refused `task reply` in a repo without a remote must not create
// `.git/spindle/` or break `spindle status`.
func TestTaskReplyWithoutRemoteDoesNotBreakStatus(t *testing.T) {
	t.Parallel()
	s := newRepo(t)
	alone := filepath.Join(filepath.Dir(s.dir), "alone")
	testutil.RunGit(t, filepath.Dir(s.dir), "init", "-q", alone)
	put(t, filepath.Join(alone, ".spindle", "status.json"),
		`{"schema":1,"run":"2026-12-28-feat-old","active":true,"updated":"2026-12-28T10:00:00Z","phase":"building","percent":40,"done":2,"total":5,"running":[],"next":[]}`)
	s.refuses(alone, []string{"task", "reply", "foo", "hi"}, "git remote add origin")
	if _, err := os.Stat(filepath.Join(alone, ".git", "spindle")); !os.IsNotExist(err) {
		t.Errorf("refused task reply created .git/spindle: %v", err)
	}
	if code, out, errs := s.spindleIn(alone, "status"); code != 0 || !strings.Contains(out, "2026-12-28-feat-old") || errs != "" {
		t.Errorf("status after refused reply: exit %d, %q, %q", code, out, errs)
	}
}

// `task cancel` on a closed task distinguishes dropping a late reply from
// retrying cleanup, and never falsely prints `<id> is cancelled`.
func TestCancelOnClosedTasks(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.builds("done-late")
	s.spindle("task", "add", s.draft("done-late"))
	v := s.serve()
	// Wait for PR, stop serve, merge, send a late reply, then let serve clean up.
	v.says("done-late: its pull request waits for you to merge it")
	if code := v.interrupt(); code != 0 {
		t.Fatalf("first serve exit %d", code)
	}
	s.merge("done-late")
	s.spindle("task", "reply", "done-late", "too late")
	v2 := s.serve()
	v2.says("done-late: is cleaned up")
	if code := v2.interrupt(); code != 0 {
		t.Fatalf("second serve exit %d", code)
	}
	// Record remains only for the undelivered late reply; cancel drops it with nothing left for serve.
	out := s.spindle("task", "cancel", "done-late")
	if !strings.Contains(out, "done-late is already closed; its late reply was dropped") ||
		strings.Contains(out, "is cancelled") || strings.Contains(out, "spindle serve is not running") {
		t.Errorf("cancel done-late:\n%s", out)
	}

	// Task with unlanded work kept after cancel: a second cancel retries cleanup.
	s.fake.Play(fake.Rule{Dir: s.worktree("kept"), Scripts: []fake.Script{{Steps: []fake.Step{
		fake.Hook(session.HookStart, s.own("hook", "session-start")...),
		fake.Commit("kept.txt", "unlanded\n"),
		fake.Await(".spindle/go"),
	}}}})
	s.spindle("task", "add", s.draft("kept"))
	v3 := s.serve()
	v3.says("kept: the session began to work")
	s.until("kept committed", func() bool {
		_, err := os.Stat(filepath.Join(s.worktree("kept"), "kept.txt"))
		return err == nil
	})
	s.spindle("task", "cancel", "kept")
	v3.says("kept: the cleanup left something behind")
	if code := v3.interrupt(); code != 0 {
		t.Fatalf("third serve exit %d", code)
	}
	out = s.spindle("task", "cancel", "kept")
	if !strings.Contains(out, "kept is already closed; spindle serve tries the cleanup again") ||
		strings.Contains(out, "is cancelled") || !strings.Contains(out, "spindle serve is not running") {
		t.Errorf("retry cleanup on kept:\n%s", out)
	}
}

// An unreadable record refuses plain reply with `valid now:` and accepts
// `--fresh`, reporting where the old record was set aside.
func TestUnreadableRecordRefusalAndFreshReply(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.spindle("task", "add", s.draft("broken"))
	put(t, filepath.Join(s.dir, ".git", "spindle", "tasks", "broken.json"), `{"schema":99,"task":"broken"}`)
	s.refuses(s.dir, []string{"task", "reply", "broken", "go"}, "spindle status broken", `spindle task reply broken "<text>" --fresh`)
	out := s.spindle("task", "reply", "broken", "go", "--fresh")
	if !strings.Contains(out, "its old record is kept in ") || !strings.Contains(out, "broken.json.unreadable") {
		t.Errorf("reply --fresh on unreadable:\n%s", out)
	}
}

// `task add --check` prints collisions and `task add --now` updates a running task;
// `hook session-start` exits 3 inside a task worktree; whitespace-only reply on a
// blocked task says `<id> goes on`.
func TestAddCollisionsNowUpdateHookExitAndBlankReply(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	dirA := s.draft("alpha")
	put(t, filepath.Join(s.dir, dirA, "task.toml"),
		"title = \"Alpha\"\ntouches = [\"shared.txt\"]\n\n[[accept]]\nrule = \"it works\"\ncheck = \"test -f shared.txt\"\ndeliverable = true\n")
	dirB := s.draft("beta")
	put(t, filepath.Join(s.dir, dirB, "task.toml"),
		"title = \"Beta\"\ntouches = [\"shared.txt\"]\n\n[[accept]]\nrule = \"it works\"\ncheck = \"test -f shared.txt\"\ndeliverable = true\n")

	s.builds("alpha", fake.Await(".spindle/go"))
	s.spindle("task", "add", dirA)
	v := s.serve()
	v.says("alpha: the session began to work")

	// Check collision reporting on `task add --check`.
	if out := s.spindle("task", "add", "--check", dirB); !strings.Contains(out, "beta will not run beside alpha") {
		t.Errorf("task add --check collisions:\n%s", out)
	}

	// `hook session-start` inside a task worktree exits 3.
	start := s.command(s.worktree("alpha"), "hook", "session-start")
	start.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, s.runs("alpha")[0].Ref.ID))
	var startOut, startErr bytes.Buffer
	start.Stdout, start.Stderr = &startOut, &startErr
	_ = start.Run()
	if code := start.ProcessState.ExitCode(); code != 3 || !strings.Contains(startOut.String(), "You are the builder of the task alpha") || startErr.String() != "" {
		t.Errorf("hook session-start in worktree: exit %d, %q, %q", code, startOut.String(), startErr.String())
	}

	// `task add --now` updates a running task on trunk.
	put(t, filepath.Join(s.dir, dirA, "spec.md"), "# Spec of alpha v2\n")
	if out := s.spindle("task", "add", "--now", dirA); !strings.Contains(out, "on trunk since commit ") {
		t.Errorf("task add --now:\n%s", out)
	}
	if code := v.interrupt(); code != 0 {
		t.Fatalf("serve exit %d", code)
	}

	// Whitespace-only reply on a blocked task says `<id> goes on` (not `gets the text first`).
	ask := fake.Script{Steps: []fake.Step{
		fake.Hook(session.HookStart, s.own("hook", "session-start")...),
		fake.Claim(s.own("task", "block", "need hint")...),
		fake.Hook(session.HookStop, s.own("hook", "stop")...),
	}}
	s.fake.Play(fake.Rule{Dir: s.worktree("gamma"), Scripts: []fake.Script{ask}})
	s.spindle("task", "add", s.draft("gamma"))
	v2 := s.serve()
	v2.says("gamma: the agent asked: need hint")
	if code := v2.interrupt(); code != 0 {
		t.Fatalf("serve 2 exit %d", code)
	}
	if out := s.spindle("task", "reply", "gamma", "   "); !strings.Contains(out, "gamma goes on\n") || strings.Contains(out, "gets the text first") {
		t.Errorf("blank reply on blocked task:\n%s", out)
	}
}

// Shard B C1: Production spindle serve starts and lands directly on a local
// bare scratch remote (non-GitHub URL) using land.Direct without gh/GitHub.
func TestDirectLandOnLocalScratchRemote(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.fakes.AutoLand = true
	data, err := json.Marshal(s.fakes)
	if err != nil {
		t.Fatal(err)
	}
	put(t, s.file, string(data))

	s.builds("solo")
	s.spindle("task", "add", s.draft("solo"))
	v := s.serve()
	v.says("solo: is cleaned up")
	if code := v.interrupt(); code != 0 {
		t.Fatalf("serve exit %d", code)
	}
	// Verify solo.txt landed directly onto origin/main!
	testutil.RunGit(t, s.dir, "fetch", "-q", "origin")
	out := testutil.RunGit(t, s.dir, "show", "origin/main:solo.txt")
	if out != "work on solo" {
		t.Errorf("origin/main:solo.txt = %q, want %q", out, "work on solo")
	}
}

// The released binary registers both "big" and "small" executors and accepts
// executor = "small" in docs/spindle/control.toml.
func TestSmallExecutorRegistered(t *testing.T) {
	t.Parallel()
	if taskOptions.Executors["big"] == nil {
		t.Fatal("released taskOptions missing big executor")
	}
	if taskOptions.Executors["small"] == nil {
		t.Fatal("released taskOptions missing small executor")
	}
	ex := taskOptions.Executors["small"](dispatch.Profile{
		Name:       "small",
		Model:      "example-small-model",
		Permission: "plan",
		Reviewer:   "big",
	})
	if ex == nil {
		t.Fatal("small executor factory returned nil")
	}
	sample := executor.Assignment{
		Task: task.Task{
			ID:      "demo",
			Title:   "Demo task",
			Profile: "small",
			Touches: []string{"demo.txt"},
			Accept:  []task.Accept{{Rule: "it works", Check: "true", Deliverable: true}},
		},
		TaskDir:  ".spindle/task",
		Worktree: t.TempDir(),
		Branch:   "spindle/demo",
		Trunk:    "main",
		Attempt:  1,
	}
	launch, err := ex.Prepare(sample)
	if err != nil {
		t.Fatalf("small Prepare failed: %v", err)
	}
	if launch.Model != "example-small-model" || launch.Permission != "plan" {
		t.Errorf("small Launch = {Model:%q Permission:%q}, want {Model:%q Permission:%q}",
			launch.Model, launch.Permission, "example-small-model", "plan")
	}
	// Verify Profile and ReviewerProfile are forwarded so self-review is refused.
	selfRev := taskOptions.Executors["small"](dispatch.Profile{
		Name:       "small",
		Permission: "auto",
		Reviewer:   "small",
	})
	if _, err := selfRev.Prepare(sample); err == nil || !strings.Contains(err.Error(), "matches worker profile") {
		t.Errorf("small self-review Prepare err = %v, want self-review refusal", err)
	}

	s := newRepo(t, "docs/spindle/control.toml", "profile = \"small\"\n\n[profiles.small]\nexecutor = \"small\"\nharness = \"claude-code\"\n")
	s.spindle("task", "add", s.draft("export"))
	if out := s.spindle("status"); !strings.Contains(out, "1 open: 1 ready") || strings.Contains(out, "does not support") {
		t.Errorf("status with small executor:\n%s", out)
	}

	// Unknown executor names both big and small as supported.
	testutil.RunGit(t, s.dir, "pull", "-q")
	put(t, filepath.Join(s.dir, "docs/spindle/control.toml"), "[profiles.big]\nexecutor = \"unknown-exec\"\nharness = \"claude-code\"\n")
	testutil.RunGit(t, s.dir, "commit", "-qam", "unknown executor")
	testutil.RunGit(t, s.dir, "push", "-q", "origin", "main")
	if out := s.spindle("status"); !strings.Contains(out, "does not support") || !strings.Contains(out, `"unknown-exec"`) || !strings.Contains(out, "big") || !strings.Contains(out, "small") {
		t.Errorf("status with unknown executor:\n%s", out)
	}
}

// End-to-end verification of `spindle hook post-tool-use` and
// `spindle hook user-prompt-submit` through the compiled binary, including
// configuring `nudge_tokens` in `docs/spindle/control.toml` alongside
// `spindle status` and `spindle serve --once`.
func TestHooksPostToolUseAndUserPromptSubmit(t *testing.T) {
	t.Parallel()
	s := newRepo(t, "docs/spindle/control.toml", "[profiles.big]\nharness = \"claude-code\"\nnudge_tokens = 50\n")
	s.env = append(s.env, "SPINDLE_NUDGE_TOKENS=", "SPINDLE_ROLE=")

	// Control file with per-profile nudge_tokens is accepted by status and serve.
	s.spindle("task", "add", s.draft("export"))
	if out := s.spindle("status"); !strings.Contains(out, "1 open: 1 ready") || strings.Contains(out, "not a known key") {
		t.Errorf("status with nudge_tokens in control.toml:\n%s", out)
	}
	s.spindle("task", "cancel", "export")
	if out := s.spindle("serve", "--once"); !strings.Contains(out, "the pass is complete") {
		t.Errorf("serve --once with nudge_tokens in control.toml:\n%s", out)
	}

	runHook := func(dir, event, stdin string) (int, string, string) {
		t.Helper()
		cmd := s.command(dir, "hook", event)
		cmd.Stdin = strings.NewReader(stdin)
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errs.String()
	}

	// Outside a git repo: always exit 0, quiet.
	nonRepo := t.TempDir()
	for _, ev := range []string{"post-tool-use", "user-prompt-submit"} {
		if code, out, errs := runHook(nonRepo, ev, `{"session_id":"s1"}`); code != 0 || out != "" || errs != "" {
			t.Errorf("%s outside repo: exit %d, %q, %q", ev, code, out, errs)
		}
	}

	// Excluded docs/spindle read produces no nudge.
	bigText := strings.Repeat("x", 400)
	if code, out, errs := runHook(s.dir, "post-tool-use", fmt.Sprintf(
		`{"session_id":"s1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"docs/spindle/spec.md"},"tool_response":%q}`,
		s.dir, bigText)); code != 0 || out != "" || errs != "" {
		t.Errorf("docs/spindle read: exit %d, %q, %q", code, out, errs)
	}

	// Product code read exceeding threshold emits PostToolUse additionalContext JSON, exit 0.
	code, out, errs := runHook(s.dir, "post-tool-use", fmt.Sprintf(
		`{"session_id":"s1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"app.txt"},"tool_response":%q}`,
		s.dir, bigText))
	if code != 0 || errs != "" || !strings.Contains(out, `"hookEventName":"PostToolUse"`) || !strings.Contains(out, "Orchestrator advisory") {
		t.Fatalf("product read nudge: exit %d, out=%q, err=%q", code, out, errs)
	}

	// UserPromptSubmit resets counters cleanly, exit 0.
	if code, out, errs := runHook(s.dir, "user-prompt-submit", fmt.Sprintf(`{"session_id":"s1","cwd":%q}`, s.dir)); code != 0 || out != "" || errs != "" {
		t.Fatalf("user-prompt-submit: exit %d, %q, %q", code, out, errs)
	}

	// Product edit emits edit reminder, exit 0.
	code, out, errs = runHook(s.dir, "post-tool-use", fmt.Sprintf(
		`{"session_id":"s1","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"app.txt"}}`, s.dir))
	if code != 0 || errs != "" || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "app.txt") {
		t.Fatalf("product edit reminder: exit %d, out=%q, err=%q", code, out, errs)
	}
}
