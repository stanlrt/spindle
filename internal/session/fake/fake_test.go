package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/sessiontest"
	"github.com/stanlrt/spindle/internal/testutil"
)

const (
	// addressEnv tells a second process where the harness is.
	addressEnv = "SPINDLE_FAKE_TEST_ADDRESS"
	// ownerEnv makes the test binary a test that starts a harness and is killed.
	ownerEnv = "SPINDLE_FAKE_TEST_OWNER"

	deadline = time.Minute
	limit    = 10 * time.Second
	// short is how long a call is given that must not return by itself.
	short = time.Second
)

func TestMain(m *testing.M) {
	if os.Getenv(brokenEnv) == noFakeMain {
		os.Exit(m.Run())
	}
	os.Exit(Main(func() int {
		if dir := os.Getenv(ownerEnv); dir != "" {
			return own(dir)
		}
		if os.Getenv(brokenEnv) == noContractMain {
			return m.Run()
		}
		return sessiontest.Main(m.Run, func() session.Harness { return maybeBroken(Connect(os.Getenv(addressEnv))) })
	}))
}

// TestContract also runs the contract on what a real harness may do: it lists
// a session late, goes on under a new id, and starts a session although the
// caller has given up.
func TestContract(t *testing.T) {
	const late = 150 * time.Millisecond
	same := func(h session.Harness) session.Harness { return h }
	for name, mode := range map[string]struct {
		quirks Script
		wrap   func(session.Harness) session.Harness
	}{
		"plain":             {Script{}, same},
		"lists late":        {Script{ListAfter: late}, same},
		"copies on resume":  {Script{Copy: true}, same},
		"as bad as allowed": {Script{ListAfter: late, Copy: true}, func(h session.Harness) session.Harness { return hasty{h} }},
	} {
		t.Run(name, func(t *testing.T) {
			sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
				s := subject(t, mode.quirks)
				s.Harness = maybeBroken(mode.wrap(s.Harness))
				return s
			})
		})
	}
}

func subject(t *testing.T, quirks Script) sessiontest.Subject {
	f := Start(t, deadline)
	t.Cleanup(func() {
		for _, r := range f.Runs() {
			if r.Ended.IsZero() {
				t.Errorf("the contract left session %s in %s", r.Ref.ID, r.Ref.Dir)
			}
		}
	})
	play := func(prompt string, steps ...Step) {
		script := quirks
		script.Steps = steps
		f.Play(Rule{Prompt: prompt, Scripts: []Script{script}})
	}
	play("work", HangForever())
	play("answer")
	play("ask", Ask("tabs or spaces?"))
	untrusted := t.TempDir()
	f.Play(Rule{Dir: untrusted, Scripts: []Script{{Preflight: "the folder is not trusted", Setup: "the folder is not trusted"}}})
	play("stray", HangForever()) // also in the folder that is not trusted
	timeout := limit
	if os.Getenv(brokenEnv) != "" {
		timeout = brokenTimeout
	}
	s := sessiontest.Subject{
		Harness: f.Harness(),
		Launch:  session.Launch{Name: "contract", Dir: newDir(t)},
		Works:   "work",
		Answers: "answer",
		WritesEnv: func(path string) string {
			play("write env", Exec("sh", "-c", `env > "$0"`, path))
			return "write env"
		},
		Asks:     "ask",
		Question: "tabs or spaces?",
		OpenInTerminal: func(t *testing.T, dir string) {
			r := f.OpenInTerminal(dir)
			t.Cleanup(func() { f.Kill(r) })
		},
		ListDelay: quirks.ListAfter,
		Untrusted: untrusted,
		CallerEnv: []string{addressEnv + "=" + f.Address()},
		Timeout:   timeout,
		Hooks: []sessiontest.Hook{
			{Event: session.HookStart, Payload: `{"session_id":"a","source":"compact","cwd":"/w"}`,
				Want: session.HookInput{SessionID: "a", Source: "compact", Dir: "/w"}},
			{Event: session.HookStop, Payload: `{"session_id":"a","cwd":"/w","background":["sleep 9"]}`,
				Want: session.HookInput{SessionID: "a", Dir: "/w", Background: []string{"sleep 9"}}},
		},
	}
	if os.Getenv(brokenEnv) == bareSubject {
		s.Asks, s.OpenInTerminal, s.Untrusted, s.DropsEnv = "", nil, "", true
	}
	return s
}

// self is this test binary in another role, which the variable names. It runs
// the tests that match and no others: a role that it does not know must not
// make it run all tests, and start itself again without end.
func self(tests, variable string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run="+tests)
	cmd.Env = append(os.Environ(), variable)
	return cmd
}

const noTests = "^$"

func newDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	dir := newDir(t)
	testutil.RunGit(t, dir, "init", "-q")
	return dir
}

// world is a harness with one folder.
type world struct {
	*testing.T
	*Fake
	h   session.Harness
	dir string
}

func newWorld(t *testing.T, scripts ...Script) world {
	t.Helper()
	w := world{T: t, Fake: Start(t, deadline), dir: newDir(t)}
	w.h = w.Harness()
	w.script(scripts...)
	return w
}

func (w world) script(scripts ...Script) {
	w.T.Helper()
	if len(scripts) > 0 {
		w.Play(Rule{Dir: w.dir, Scripts: scripts})
	}
}

func (w world) try(limit time.Duration) (session.Ref, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return w.h.Start(ctx, session.Launch{Name: "n", Dir: w.dir, Prompt: "do it", Env: map[string]string{"COLOUR": "red"}})
}

func (w world) start() session.Ref {
	w.T.Helper()
	r, err := w.try(limit)
	if err != nil {
		w.Fatal(err)
	}
	return r
}

func (w world) stop(r session.Ref) {
	w.T.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if err := w.h.Stop(ctx, r); err != nil {
		w.Fatal(err)
	}
}

func (w world) state(r session.Ref) session.Observation {
	w.T.Helper()
	got, err := w.h.Observe(context.Background(), []session.Ref{r})
	if err != nil {
		w.Fatal(err)
	}
	return got[r]
}

func (w world) wait(what string, check func() bool) {
	w.T.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if check() {
			return
		}
	}
	w.Fatalf("waited %v for this: %s", limit, what)
}

func (w world) waitState(r session.Ref, want session.State) {
	w.T.Helper()
	w.wait(want.String(), func() bool { return w.state(r).State == want })
}

func (w world) path(name string) string { return filepath.Join(w.dir, name) }

// waitFile returns what the file holds when it appears. A command must write
// it under another name first, because a shell creates a file before it writes.
func (w world) waitFile(name string) string {
	w.T.Helper()
	w.wait("file "+name, func() bool { return exists(w.path(name)) })
	data, err := os.ReadFile(w.path(name))
	if err != nil {
		w.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStepsCommitAndClaimUntilAccepted(t *testing.T) {
	w := world{T: t, dir: newRepo(t)}
	w.Fake = Start(t, deadline)
	w.h = w.Harness()
	w.script(Script{Steps: []Step{
		Commit("a.txt", "one"), Commit("a.txt", "one"), Commit("b/c.txt", "two"), Write("dirty.txt", "x"),
		Claim("sh", "-c", `echo try >> tries; test -e accepted && echo "$COLOUR" > claimed.new && mv claimed.new claimed`), End(),
	}})
	r := w.start()
	w.wait("two refused claims", func() bool {
		data, _ := os.ReadFile(w.path("tries"))
		return strings.Count(string(data), "try") >= 2
	})
	if s := w.state(r).State; s != session.Working {
		t.Errorf("while the claim is refused the session is %v, want working", s)
	}
	touch(t, w.path("accepted"))
	if got := w.waitFile("claimed"); got != "red\n" {
		t.Errorf("the variable of the launch is %q in a command", got)
	}
	w.waitState(r, session.Ended)
	if got := testutil.RunGit(t, w.dir, "log", "--format=%s"); got != "fake: b/c.txt\nfake: a.txt" {
		t.Errorf("the commits are %q", got)
	}
	if got := testutil.RunGit(t, w.dir, "status", "--porcelain", "dirty.txt"); got != "?? dirty.txt" {
		t.Errorf("the status of the written file is %q", got)
	}
}

func TestQuestionWaitsForAnAnswer(t *testing.T) {
	w := newWorld(t, Script{Steps: []Step{Ask("tabs or spaces?"), Write("answered", "")}})
	w.Play(Rule{Prompt: "once more", Scripts: []Script{{Steps: []Step{Write("again", ""), End()}}}})
	r := w.start()
	w.waitState(r, session.NeedsInput)
	if got := w.state(r).Detail; got != "tabs or spaces?" {
		t.Errorf("the detail is %q", got)
	}
	if exists(w.path("answered")) {
		t.Error("the session went on without an answer")
	}
	w.Type(r, "tabs")
	w.waitFile("answered")
	w.waitState(r, session.Idle)
	w.Type(r, "once more")
	w.waitFile("again")
	w.waitState(r, session.Ended)
	if got := w.Runs()[0].Texts; !slices.Equal(got, []string{"do it", "tabs", "once more"}) {
		t.Errorf("the session got %q", got)
	}
}

func TestHooksGetThePayload(t *testing.T) {
	w := newWorld(t,
		Script{Steps: []Step{Hook(session.HookStart, "sh", "-c", "cat > start1"), Background("sleep", "60"), Hook(session.HookStop, "sh", "-c", "cat > stop1")}},
		Script{Steps: []Step{Hook(session.HookStart, "sh", "-c", "cat > start2"), Hook(session.HookStop, "sh", "-c", "cat > stop2"), Write("done", "")}},
	)
	r := w.start()
	w.waitState(r, session.Idle)
	w.stop(r)
	if _, err := w.h.Send(context.Background(), r, "go on"); err != nil {
		t.Fatal(err)
	}
	w.waitFile("done")
	for _, tc := range []struct {
		file, event string
		want        session.HookInput
	}{
		{"start1", session.HookStart, session.HookInput{Source: "startup"}},
		{"stop1", session.HookStop, session.HookInput{Background: []string{"sleep 60"}}},
		{"start2", session.HookStart, session.HookInput{Source: "resume"}},
		{"stop2", session.HookStop, session.HookInput{}},
	} {
		got, err := w.h.DecodeHook(tc.event, []byte(w.waitFile(tc.file)))
		if err != nil {
			t.Fatal(err)
		}
		if got.SessionID != r.ID || got.Dir != w.dir || got.Source != tc.want.Source || !slices.Equal(got.Background, tc.want.Background) {
			t.Errorf("%s holds %+v, want %+v of session %s", tc.file, got, tc.want, r.ID)
		}
	}
}

func TestLaunchesAreRefusedAsScripted(t *testing.T) {
	w := newWorld(t, Script{Refuse: "no capacity"}, Script{Setup: "the folder is not trusted"}, Script{})
	if _, err := w.try(limit); err == nil || !strings.Contains(err.Error(), "no capacity") {
		t.Errorf("the first launch gives %v", err)
	}
	_, err := w.try(limit)
	if setup := (*session.SetupError)(nil); !errors.As(err, &setup) {
		t.Errorf("the second launch gives %v, want a setup error", err)
	}
	if runs := w.Runs(); len(runs) != 0 {
		t.Errorf("refused launches left %+v", runs)
	}
	w.start()
	w.start() // the last script repeats
	if runs := w.Runs(); len(runs) != 2 {
		t.Errorf("there are %d runs, want 2", len(runs))
	}
}

func TestPollsFailAsOftenAsAsked(t *testing.T) {
	w := newWorld(t)
	r := w.start()
	w.FailPolls(2)
	if refs, err := w.h.Find(context.Background(), w.dir); err == nil {
		t.Errorf("Find gave %v and no error", refs)
	}
	if got, err := w.h.Observe(context.Background(), []session.Ref{r}); err == nil {
		t.Errorf("Observe gave %v and no error", got)
	}
	if s := w.state(r).State; s != session.Working {
		t.Errorf("the third poll says %v, want working", s)
	}
}

func TestStartHangs(t *testing.T) {
	for _, tc := range []struct {
		hang Hang
		runs int
	}{{HangBefore, 0}, {HangAfter, 1}} {
		t.Run(string(tc.hang), func(t *testing.T) {
			w := newWorld(t, Script{Hang: tc.hang, Steps: []Step{HangForever()}})
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()
			returned := make(chan error, 1)
			go func() {
				_, err := w.h.Start(ctx, session.Launch{Dir: w.dir})
				returned <- err
			}()
			w.wait("the session", func() bool { return len(w.Runs()) == tc.runs })
			select {
			case err := <-returned:
				t.Errorf("Start returned %v before its caller gave up", err)
			case <-time.After(short):
				cancel()
				if err := <-returned; !errors.Is(err, context.Canceled) {
					t.Errorf("Start returned %v when its caller gave up", err)
				}
			}
			found, err := w.h.Find(context.Background(), w.dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != tc.runs || len(w.Runs()) != tc.runs {
				t.Errorf("Find gives %v and there are %d runs, want %d", found, len(w.Runs()), tc.runs)
			}
		})
	}
}

// TestSessionSurvivesCallerKilledInStart kills a caller that never learned
// the id of its session.
func TestSessionSurvivesCallerKilledInStart(t *testing.T) {
	w := newWorld(t, Script{Hang: HangAfter, Steps: []Step{Write("begun", ""), Await("go"), Write("done", "")}})
	launch, err := json.Marshal(session.Launch{Dir: w.dir, Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	caller := self(noTests, sessiontest.LaunchEnv+"="+string(launch))
	caller.Env = append(caller.Env, addressEnv+"="+w.Address())
	if err := caller.Start(); err != nil {
		t.Fatal(err)
	}
	w.waitFile("begun")
	_ = caller.Process.Kill()
	_ = caller.Wait()
	touch(t, w.path("go"))
	w.waitFile("done")
	found, err := w.h.Find(context.Background(), w.dir)
	if err != nil || len(found) != 1 {
		t.Errorf("Find gives %v, %v, want the session of the dead caller", found, err)
	}
}

func TestClaimsBeforeItIsListed(t *testing.T) {
	w := newWorld(t, Script{ListAfter: time.Hour, Steps: []Step{Claim("touch", "claimed")}})
	r := w.start()
	w.waitFile("claimed")
	found, err := w.h.Find(context.Background(), w.dir)
	if err != nil || len(found) != 0 || w.state(r).State != session.Missing {
		t.Errorf("Find gives %v, %v, and the session is %v; want it unlisted", found, err, w.state(r).State)
	}
	if runs := w.Runs(); len(runs) != 1 || !runs[0].Ended.IsZero() {
		t.Errorf("the runs are %+v, want one live run", runs)
	}
	w.stop(r)
	if w.Runs()[0].Ended.IsZero() {
		t.Error("Stop did not end the unlisted session")
	}
}

func TestWritesAfterItsEnd(t *testing.T) {
	late := []Step{Await("go"), Write("late", "")}
	for name, script := range map[string]Script{
		"ended itself": {Steps: []Step{End()}, Linger: late},
		"was stopped":  {Steps: []Step{HangForever()}, Linger: late},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, script)
			r := w.start()
			if name == "was stopped" {
				w.stop(r)
			}
			w.waitState(r, session.Ended)
			if exists(w.path("late")) {
				t.Error("the file was written before the end")
			}
			touch(t, w.path("go"))
			w.waitFile("late")
			if s := w.state(r).State; s != session.Ended {
				t.Errorf("after the late write the session is %v, want ended", s)
			}
		})
	}
}

func TestSessionThatCannotBeStopped(t *testing.T) {
	w := newWorld(t, Script{NoStop: true, Steps: []Step{Await("go"), Write("done", "")}})
	r := w.start()
	ctx, cancel := context.WithTimeout(context.Background(), short)
	defer cancel()
	if err := w.h.Stop(ctx, r); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop returned %v before its time was up", err)
	}
	touch(t, w.path("go"))
	w.waitFile("done")
	w.Kill(r)
	if s := w.state(r).State; s != session.Ended {
		t.Errorf("after Kill the session is %v, want ended", s)
	}
}

func TestStopRefusesASessionInATerminal(t *testing.T) {
	w := newWorld(t)
	r := w.OpenInTerminal(w.dir)
	if err := w.h.Stop(context.Background(), r); !errors.Is(err, session.ErrInTerminal) {
		t.Errorf("Stop returned %v", err)
	}
	if found, err := w.h.Find(context.Background(), w.dir); err != nil || !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("Find gives %v, %v, want the session of the person", found, err)
	}
	w.Kill(r)
	if s := w.state(r).State; s != session.Ended {
		t.Errorf("after Kill the session is %v, want ended", s)
	}
}

func TestNewestMatchingRuleCounts(t *testing.T) {
	w := newWorld(t, Script{Steps: []Step{Write("old", ""), End()}})
	w.Play(Rule{Dir: w.dir, Prompt: "something else", Scripts: []Script{{Refuse: "wrong text"}}})
	w.Play(Rule{Dir: t.TempDir(), Scripts: []Script{{Refuse: "wrong folder"}}})
	w.waitState(w.start(), session.Ended)
	if !exists(w.path("old")) {
		t.Error("the only rule that matches was not played")
	}
	w.Play(Rule{Scripts: []Script{{Refuse: "newest"}}})
	if _, err := w.try(limit); err == nil || !strings.Contains(err.Error(), "newest") {
		t.Errorf("the launch gives %v, want the refusal of the newest rule", err)
	}
}

// spy is a test whose failures are expected.
type spy struct {
	testing.TB
	errors   []string
	cleanups []func()
}

// newSpy also cleans up when t fails before finish.
func newSpy(t *testing.T) *spy {
	s := &spy{TB: t}
	t.Cleanup(s.cleanUp)
	return s
}

func (s *spy) cleanUp() {
	for _, f := range slices.Backward(s.cleanups) {
		f()
	}
	s.cleanups = nil
}

// TempDir works also without a test, for own.
func (s *spy) TempDir() string {
	if s.TB == nil {
		return ""
	}
	return s.TB.TempDir()
}

func (s *spy) Helper()                        {}
func (s *spy) Failed() bool                   { return len(s.errors) > 0 }
func (s *spy) Cleanup(f func())               { s.cleanups = append(s.cleanups, f) }
func (s *spy) Errorf(format string, a ...any) { s.errors = append(s.errors, fmt.Sprintf(format, a...)) }

func (s *spy) finish(t *testing.T, want string) {
	t.Helper()
	s.cleanUp()
	if got := strings.Join(s.errors, "\n"); !strings.Contains(got, want) {
		t.Errorf("the test reports %q, want %q in it", got, want)
	}
}

func TestDeadlineEndsTheHarnessAndFailsTheTest(t *testing.T) {
	t.Parallel() // it only waits
	s := newSpy(t)
	f := Start(s, limit/2) // enough for the start of a session on a slow machine
	f.Play(Rule{Scripts: []Script{{Steps: []Step{Exec("sleep", "60")}}}})
	if _, err := f.Harness().Start(context.Background(), session.Launch{Dir: newDir(t)}); err != nil {
		t.Fatal(err)
	}
	w := world{T: t}
	w.wait("the harness to end by itself", func() bool {
		_, err := call[[]Run](context.Background(), f.address, "runs", nil)
		return err != nil
	})
	s.finish(t, "the deadline has passed")
	if exists(filepath.Dir(f.address)) {
		t.Error("the folder of the harness is left")
	}
}

// TestSessionEndsBeforeItsFolderIsRemoved starts a session that still writes
// when the harness ends.
func TestSessionEndsBeforeItsFolderIsRemoved(t *testing.T) {
	var dir string
	t.Run("the user of the harness", func(t *testing.T) {
		f := Start(t, deadline)
		dir = t.TempDir()
		f.Play(Rule{Scripts: []Script{{Steps: []Step{HangForever()}, Linger: []Step{Write("late", "")}}}})
		if _, err := f.Harness().Start(context.Background(), session.Launch{Dir: dir}); err != nil {
			t.Fatal(err)
		}
	})
	if exists(dir) {
		t.Error("the session wrote after its folder was removed")
	}
}

func TestKilledHarnessLeavesNoFolder(t *testing.T) {
	s := newSpy(t)
	f := Start(s, deadline)
	if err := f.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	s.finish(t, "the harness did not end well")
	if exists(filepath.Dir(f.address)) {
		t.Error("the folder of the harness is left")
	}
}

func TestBackgroundCommandWakesTheSession(t *testing.T) {
	command := []string{"sh", "-c", "until test -e go; do sleep 0.01; done"}
	for _, busy := range []bool{false, true} {
		w := newWorld(t, Script{Wake: true, Busy: busy, Steps: []Step{Background(command...), Write("turn over", "")}})
		w.Play(Rule{Prompt: Notice(command...), Scripts: []Script{{Steps: []Step{Claim("touch", "claimed"), End()}}}})
		r := w.start()
		w.waitFile("turn over")
		if busy {
			// The turn is over, but nothing outside the log shows it.
			w.wait("the end of the last step", func() bool { return len(w.Runs()[0].Log) == 2 })
			if s := w.state(r).State; s != session.Working {
				t.Errorf("while the command runs the session is %v, want working", s)
			}
		} else {
			w.waitState(r, session.Idle)
		}
		if exists(w.path("claimed")) {
			t.Error("the session woke before the command ended")
		}
		touch(t, w.path("go"))
		w.waitState(r, session.Ended)
		if !exists(w.path("claimed")) {
			t.Error("the session ended without its claim")
		}
		if got := w.Runs()[0].Texts; !slices.Equal(got, []string{"do it", Notice(command...)}) {
			t.Errorf("the session got %q", got)
		}
	}
}

// TestBusySessionBecomesIdle uses a harness that says working until the
// command ends, and does not wake the session then.
func TestBusySessionBecomesIdle(t *testing.T) {
	w := newWorld(t, Script{Busy: true, Steps: []Step{Background("sh", "-c", "until test -e go; do sleep 0.01; done")}})
	r := w.start()
	w.wait("the only step", func() bool { return len(w.Runs()[0].Log) == 1 })
	for range 20 {
		if s := w.state(r).State; s != session.Working {
			t.Fatalf("while the command runs the session is %v, want working", s)
		}
	}
	touch(t, w.path("go"))
	w.waitState(r, session.Idle)
	if got := w.Runs()[0].Texts; len(got) != 1 {
		t.Errorf("the session got %q", got)
	}
}

func TestStopHookSendsTheSessionOn(t *testing.T) {
	const refuse = `cat > /dev/null; echo "claim first"; exit 2`
	for _, heeds := range []bool{true, false} {
		w := newWorld(t, Script{HeedStop: heeds, Steps: []Step{Hook(session.HookStop, "sh", "-c", refuse), Write("not heeded", "")}})
		w.Play(Rule{Prompt: "claim first", Scripts: []Script{{Steps: []Step{Write("claimed", "")}}}})
		r := w.start()
		w.waitState(r, session.Idle)
		if exists(w.path("claimed")) != heeds || exists(w.path("not heeded")) == heeds {
			t.Errorf("a harness that heeds the hook (%v) gives the texts %q", heeds, w.Runs()[0].Texts)
		}
	}
}

func TestSessionGoesOnUnderANewID(t *testing.T) {
	const seen = `cat > hook; echo "$` + sessionEnv + `" > id`
	w := newWorld(t, Script{Steps: []Step{Await("go"), ChangeID(), StartHook("compact", "sh", "-c", seen), Write("done", "")}})
	old := w.start()
	touch(t, w.path("go"))
	w.waitFile("done")
	found, err := w.h.Find(context.Background(), w.dir)
	if err != nil || len(found) != 1 || found[0].ID == old.ID {
		t.Fatalf("Find gives %v, %v, want one session that is not %s", found, err, old.ID)
	}
	next := found[0]
	in, err := w.h.DecodeHook(session.HookStart, []byte(w.waitFile("hook")))
	if err != nil || in.SessionID != next.ID || in.Source != "compact" {
		t.Errorf("the hook got %+v, %v, want the source compact and the session %s", in, err, next.ID)
	}
	if id := strings.TrimSpace(w.waitFile("id")); id != next.ID {
		t.Errorf("a command sees the session %s, want %s", id, next.ID)
	}
	if s := w.state(old).State; s != session.Missing {
		t.Errorf("under its old id the session is %v, want missing", s)
	}
	w.stop(old) // it is unknown, so this ends nothing
	w.waitState(next, session.Idle)
	if other := w.start(); other.ID == next.ID || other.ID == old.ID {
		t.Errorf("the id %s is used twice", other.ID)
	}
	w.stop(next)
	if got := w.Runs()[0]; got.Ref != next || got.Ended.IsZero() {
		t.Errorf("the run is %+v, want an ended one of %s", got, next.ID)
	}
}

func TestCommandsAndHooksMaySeeLess(t *testing.T) {
	const seen = `cat > "$0"; echo "$COLOUR,$` + sessionEnv + `" >> "$0"`
	script := Script{HideID: true, DropEnv: true, HideBackground: true}
	script.Steps = []Step{Background("sleep", "60"), Hook(session.HookStop, "sh", "-c", seen, "seen")}
	w := newWorld(t, script)
	w.waitState(w.start(), session.Idle)
	if got := w.waitFile("seen"); strings.Contains(got, "background") || !strings.HasSuffix(got, "}\n,\n") && !strings.HasSuffix(got, "},\n") {
		t.Errorf("the hook saw %q, want no background, variable or id", got)
	}
}

func TestRefusedSendTakesNoScript(t *testing.T) {
	step := func(name string) Script { return Script{Steps: []Step{Write(name, ""), HangForever()}} }
	w := newWorld(t, step("first"), step("second"), step("third"))
	r := w.start()
	if _, err := w.h.Send(context.Background(), r, "too early"); err == nil {
		t.Error("Send to a live session gave no error")
	}
	unknown := r
	unknown.ID = "nobody"
	if _, err := w.h.Send(context.Background(), unknown, "to nobody"); err == nil {
		t.Error("Send to an unknown session gave no error")
	}
	w.stop(r)
	if _, err := w.h.Send(context.Background(), r, "now"); err != nil {
		t.Fatal(err)
	}
	w.wait("the next script", func() bool { return exists(w.path("second")) || exists(w.path("third")) })
	if exists(w.path("third")) {
		t.Error("a refused Send used up a script")
	}
}

func TestTypedMessageCannotBeStopped(t *testing.T) {
	w := newWorld(t, Script{})
	w.Play(Rule{Prompt: "go on", Scripts: []Script{{NoStop: true, Steps: []Step{HangForever()}}}})
	r := w.start()
	w.waitState(r, session.Idle)
	w.Type(r, "go on")
	ctx, cancel := context.WithTimeout(context.Background(), short)
	defer cancel()
	if err := w.h.Stop(ctx, r); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop returned %v before its time was up", err)
	}
	w.Kill(r)
}

// TestLaunchScriptsAreForLaunches gives scripts with fields that only a launch
// can have to other turns.
func TestLaunchScriptsAreForLaunches(t *testing.T) {
	for name, script := range map[string]Script{
		"Preflight": {Preflight: "no"}, "Refuse": {Refuse: "no"}, "Setup": {Setup: "no"},
		"Hang": {Hang: HangAfter}, "ListAfter": {ListAfter: time.Hour}, "Copy": {Copy: true},
	} {
		w := newWorld(t, Script{})
		r := w.start()
		w.waitState(r, session.Idle)
		w.script(script)
		if _, err := call[none](context.Background(), w.Address(), "type", message{Ref: r, Text: "go on"}); err == nil {
			t.Errorf("a typed message accepts a script with %s", name)
		}
		if s := w.state(r).State; s != session.Idle {
			t.Errorf("after the refusal the session is %v, want idle", s)
		}
	}

	s := newSpy(t)
	f := Start(s, deadline)
	f.Play(Rule{Scripts: []Script{{Wake: true, Steps: []Step{Background("true")}}, {Refuse: "no"}}})
	w := world{T: t, Fake: f, h: f.Harness(), dir: newDir(t)}
	w.waitState(w.start(), session.Ended)
	s.finish(t, "gets a script for a launch or resume")
}

func TestPreflightInARuleWithAPromptIsRefused(t *testing.T) {
	s := newLocal(t, Script{})
	scripts := []Script{{}, {Preflight: "no trust"}}
	if _, err := s.play(context.Background(), Rule{Prompt: "do it", Scripts: scripts}); err == nil || !strings.Contains(err.Error(), "Preflight knows no prompt") {
		t.Errorf("a rule with a prompt that refuses Preflight gives the error %v", err)
	}
	dir := t.TempDir()
	if _, err := s.play(context.Background(), Rule{Dir: dir, Scripts: scripts[1:]}); err != nil {
		t.Fatal(err)
	}
	var setup *session.SetupError
	if _, err := s.preflight(context.Background(), dir); !errors.As(err, &setup) || setup.Reason != "no trust" {
		t.Errorf("Preflight returned %v, want its scripted reason", err)
	}
}

// newLocal is a harness in this process, so that a test can look at it
// between two calls.
func newLocal(t *testing.T, scripts ...Script) *server {
	ctx, cancel := context.WithCancel(context.Background())
	s := newServer(ctx, "local")
	t.Cleanup(func() { cancel(); s.work.Wait() })
	if _, err := s.play(ctx, Rule{Scripts: scripts}); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *server) launch(t *testing.T) session.Ref {
	t.Helper()
	r, err := s.start(context.Background(), session.Launch{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *server) stateOf(r session.Ref) session.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[r.ID].State
}

func TestSessionWorksWhenTypeReturns(t *testing.T) {
	s := newLocal(t, Script{Steps: []Step{Ask("which?")}}, Script{Steps: []Step{HangForever()}})
	r := s.launch(t)
	for _, waits := range []session.State{session.NeedsInput, session.Idle} {
		world{T: t}.wait(waits.String(), func() bool { return s.stateOf(r) == waits })
		s.mu.Lock()
		x := s.sessions[r.ID]
		s.mu.Unlock()
		if _, err := s.typeText(context.Background(), message{Ref: r, Text: "this"}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		if x.State == waits {
			t.Errorf("after Type the session is still %v", waits)
		}
		s.mu.Unlock()
	}
}

func TestFindKeepsTheOrderOfStart(t *testing.T) {
	s := newLocal(t, Script{Steps: []Step{HangForever()}})
	dir := t.TempDir()
	var want []session.Ref
	for range 12 {
		r, err := s.start(context.Background(), session.Launch{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, r)
	}
	if got, err := s.find(context.Background(), dir); err != nil || !slices.Equal(got, want) {
		t.Errorf("Find gives %v, %v, want %v", got, err, want)
	}
}

// TestKillBesideSend needs the race detector to show a fault.
func TestKillBesideSend(t *testing.T) {
	s := newLocal(t, Script{Steps: []Step{HangForever()}})
	r := s.launch(t)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	killed := make(chan struct{})
	go func() {
		defer close(killed)
		for ctx.Err() == nil {
			_, _ = s.kill(ctx, r)
		}
	}()
	for sent := 0; sent < 100 && ctx.Err() == nil; {
		// Refused while the session lives.
		if _, err := s.send(ctx, message{Ref: r, Text: "go on"}); err == nil {
			sent++
		}
	}
	cancel()
	<-killed
}

// own is a test process that starts a harness with a busy session and is
// killed before it can clean up.
func own(dir string) int {
	f := Start(&spy{}, deadline)
	f.Play(Rule{Scripts: []Script{{Steps: []Step{Write("begun", f.mark+" "+filepath.Dir(f.address)), Exec("sleep", "60")}}}})
	if _, err := f.Harness().Start(context.Background(), session.Launch{Dir: dir}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}
