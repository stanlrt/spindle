//go:build unix

package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/sessiontest"
)

// programEnv tells a caller that the contract kills where the stand-in is.
const programEnv = "SPINDLE_STANDIN_PROGRAM"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "claude" {
		os.Exit(standIn(os.Args[1:]))
	}
	closeOnExecExtraFDs()
	if os.Getenv(sessiontest.LaunchEnv) == "" && os.Getenv(liveEnv) != "1" {
		// The tests must see neither the user's configuration nor the session
		// or outer Spindle job/run tags that run them (which would make inner
		// stand-in jobs appear nested under the caller's SPINDLE_JOB/RUN).
		for _, v := range os.Environ() {
			name, _, _ := strings.Cut(v, "=")
			if strings.HasPrefix(name, "CLAUDE") ||
				name == "SPINDLE_JOB" || name == "SPINDLE_STEP" ||
				name == "SPINDLE_RUN" || name == "SPINDLE_EXCLUSIVE" ||
				name == "SPINDLE_OWNER" || strings.HasPrefix(name, "SPINDLE_RUN_") {
				os.Unsetenv(name)
			}
		}
		os.Setenv("CLAUDE_CONFIG_DIR", "/nonexistent")
	}
	os.Exit(sessiontest.Main(m.Run, func() session.Harness {
		if p := os.Getenv(programEnv); p != "" {
			return testHarness(p)
		}
		return New()
	}))
}

func TestContract(t *testing.T) {
	sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
		s := newScene(t)
		s.foreignService()
		_, untrusted := s.repository(filepath.Join(filepath.Dir(s.program), "untrusted"))
		return sessiontest.Subject{
			Harness:        s.harness,
			Launch:         session.Launch{Name: "contract", Dir: s.dir, Model: "model-a", Permission: "auto"},
			Works:          "work",
			Answers:        "answer",
			WritesEnv:      func(file string) string { return "env " + file },
			Asks:           "ask",
			Question:       "input needed",
			OpenName:       func(id string) string { return id[:8] },
			OpenInTerminal: s.openInTerminal,
			// After a launch that is cut off. The trials listed a new session
			// within 0.2 seconds.
			ListDelay: time.Duration(2 * speed() * float64(time.Second)),
			Untrusted: untrusted,
			CallerEnv: []string{programEnv + "=" + s.program},
			Timeout:   20 * time.Second,
			Hooks: []sessiontest.Hook{
				{Event: session.HookStart, Payload: startPayload, Want: session.HookInput{SessionID: fullID, Source: "startup", Dir: "/w"}},
				{Event: session.HookStop, Payload: stopPayload, Want: session.HookInput{
					SessionID: fullID, Dir: "/w", Background: []string{"./slow.sh a 45", "count the files"},
				}},
			},
		}
	})
}

const (
	fullID       = "0a1b2c3d-1111-4222-8333-444455556666"
	startPayload = `{"session_id":"` + fullID + `","cwd":"/w","hook_event_name":"SessionStart","source":"startup"}`
	stopPayload  = `{"session_id":"` + fullID + `","cwd":"/w","hook_event_name":"Stop","stop_hook_active":false,"background_tasks":[` +
		`{"id":"b1","type":"shell","status":"running","description":"Run slow.sh","command":"./slow.sh a 45"},` +
		`{"id":"a1","type":"subagent","status":"running","description":"count the files","agent_type":"general-purpose"},` +
		`{"id":"b2","type":"shell","status":"completed","description":"Has ended","command":"true"}]}`
)

func TestHookOfAnotherEventIsRefused(t *testing.T) {
	h := newHarness("claude")
	if in, err := h.DecodeHook(session.HookStart, []byte(stopPayload)); err == nil {
		t.Errorf("a start hook read the payload of Stop as %+v", in)
	}
	if in, err := h.DecodeHook("tool", []byte(startPayload)); err == nil {
		t.Errorf("an unknown event gives %+v", in)
	}
}

// TestObservation holds the rows of the trials.
func TestObservation(t *testing.T) {
	h := newHarness("claude")
	now := time.Now().UnixMilli()
	const old = 1000
	long := time.Now().Add(-h.settle)
	for _, c := range []struct {
		what string
		row  row
		idle time.Time
		want session.Observation
	}{
		{"no process yet", row{State: "working", StartedAt: now}, time.Time{}, session.Observation{State: session.Working, Detail: noProcess}},
		{"no process for long", row{State: "working", StartedAt: old}, time.Time{}, session.Observation{State: session.Working, Detail: noProcess}},
		{"no process, unknown state", row{State: "respawning", StartedAt: old}, time.Time{}, session.Observation{State: session.Working, Detail: noProcess}},
		{"new, before its prompt", row{PID: 1, Status: "idle", State: "working", StartedAt: now}, time.Now(), session.Observation{State: session.Working}},
		{"at work", row{PID: 1, Status: "busy", State: "working", StartedAt: old}, time.Time{}, session.Observation{State: session.Working}},
		{"turn ended, command runs", row{PID: 1, Status: "busy", State: "done", StartedAt: old}, time.Time{}, session.Observation{State: session.Working}},
		{"turn ended just now", row{PID: 1, Status: "idle", State: "done", StartedAt: old}, time.Now(), session.Observation{State: session.Working}},
		{"turn ended", row{PID: 1, Status: "idle", State: "done", StartedAt: old}, long, session.Observation{State: session.Idle}},
		{"turn ended after a refused stop", row{PID: 1, Status: "idle", State: "working", StartedAt: old}, long, session.Observation{State: session.Idle}},
		{"prompt", row{PID: 1, Status: "waiting", State: "blocked", WaitingFor: "permission prompt", StartedAt: old}, time.Time{},
			session.Observation{State: session.NeedsInput, Detail: "permission prompt"}},
		{"blocked without a reason", row{PID: 1, State: "blocked", StartedAt: old}, time.Time{}, session.Observation{State: session.NeedsInput}},
		{"stopped after its turn", row{State: "done", StartedAt: now}, time.Time{}, session.Observation{State: session.Ended, Detail: "done"}},
		{"stopped at work", row{State: "stopped", StartedAt: now}, time.Time{}, session.Observation{State: session.Ended, Detail: "stopped"}},
		{"ended while blocked", row{State: "blocked", StartedAt: old}, time.Time{}, session.Observation{State: session.Ended, Detail: "blocked"}},
		{"failed", row{State: "failed", StartedAt: old}, time.Time{}, session.Observation{State: session.Ended, Detail: "failed"}},
		{"idle in a terminal", row{PID: 1, Kind: "interactive", Status: "idle", StartedAt: old}, time.Time{},
			session.Observation{State: session.Working, Detail: "a terminal or claude -p runs it"}},
		{"unknown status", row{PID: 1, Status: "dreaming", State: "working", StartedAt: old}, time.Time{},
			session.Observation{State: session.Working, Detail: `claude reports the unknown status "dreaming"`}},
	} {
		t.Run(c.what, func(t *testing.T) {
			c.row.SessionID = fullID
			if c.row.Kind == "" {
				c.row.Kind = background
			}
			h.idle = map[string]time.Time{}
			if !c.idle.IsZero() {
				h.idle[fullID] = c.idle
			}
			if got := h.observation(c.row); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestStandInAnswersAsObserved compares the stand-in with the output of the
// trials, because the other tests are worth no more than it is.
func TestStandInAnswersAsObserved(t *testing.T) {
	s := newScene(t)
	settings := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settings, []byte(`{"env":{"SET":"by the launch"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, starting := s.claude([]string{"FROM=launch"}, s.dir, "--bg", "--name", "a", "--model", "model-a", "--settings", settings, says("answer"))
	if starting != "Starting background service…\n" {
		t.Errorf("the first launch wrote %q to its standard error", starting)
	}
	id := s.jobs().Entries[0].Row.SessionID
	short := id[:8]
	for _, want := range []string{"backgrounded · " + short + " · a\n", "claude attach " + short + " "} {
		if !strings.Contains(out, want) {
			t.Errorf("the launch printed %q without %q", out, want)
		}
	}
	s.until("the turn ends", func() bool { return s.row(id).State == "done" })
	last := func() listed {
		e := s.jobs().Entries
		return e[len(e)-1].Row
	}

	out, _ = s.claude(nil, s.dir, "--resume", id, "--bg", says("work"))
	copy := last().ID
	if want := "note: session " + short + " is already running in the background, so this started a copy as " + copy +
		". `claude attach " + short + "` opens the original.\n"; out != want {
		t.Errorf("a resume of a live session printed %q, want %q", out, want)
	}
	if out, _ := s.claude(nil, s.dir, "stop", short); out != "stopped "+short+"\n" {
		t.Errorf("stop printed %q", out)
	}
	if r := s.row(id); r.PID != 0 || r.State != "done" {
		t.Errorf("after the stop of an idle session the row is %+v", r)
	}

	out, _ = s.claude(nil, s.dir, "--resume", id, "--bg", "--settings", settings, says("work"))
	if want := "note: background session " + short + " keeps its own saved options, so the flags you passed started a copy as " + last().ID +
		". Without flags, the same command continues " + short + " itself.\n"; out != want {
		t.Errorf("a resume with an option printed %q, want %q", out, want)
	}

	file := filepath.Join(t.TempDir(), "env")
	out, _ = s.claude([]string{"FROM=resume"}, s.dir, "--resume", id, "--bg", says("env "+file))
	if want := "note: woke session " + short + " with its saved options (--name, --settings, --model).\n"; out != want {
		t.Errorf("a resume printed %q, want %q", out, want)
	}
	s.until("the session writes its environment", func() bool {
		data, _ := os.ReadFile(file)
		return strings.Contains(string(data), "FROM=launch\n") && strings.Contains(string(data), "SET=by the launch\n") &&
			strings.Contains(string(data), "CLAUDE_CODE_SESSION_ID="+id+"\n")
	})
}

func TestLaunchPassesExactlyWhatWasTried(t *testing.T) {
	for _, name := range nested {
		t.Setenv(name, "outer")
	}
	t.Setenv("FORCE_COLOR", "outer")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	s := newScene(t)
	file := filepath.Join(t.TempDir(), "env")
	l := session.Launch{Name: "a", Model: "model-a", Permission: "auto", Prompt: "env " + file,
		Env: map[string]string{"MINE": "yes"}}
	// This launch starts the service, so its environment would reach the session.
	s.start(l)
	call := s.jobs().Calls[0]
	want := []string{"--bg", "--name", "a", "--model", "model-a", "--permission-mode", "auto", "--settings", "a file", opening + "env " + file}
	if len(call) != len(want) {
		t.Fatalf("the launch was %q", call)
	}
	config := call[8]
	call[8] = "a file"
	if !slices.Equal(call, want) {
		t.Errorf("the launch was %q, want %q", call, want)
	}

	// Every worktree and every resume must find the file, and git must not.
	if want := filepath.Join(s.root, ".git", "spindle", "claude"); filepath.Dir(config) != want {
		t.Errorf("the settings are in %s, want them in %s", config, want)
	}
	data, err := os.ReadFile(config)
	if want := `{"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000","MINE":"yes"}}`; err != nil || string(data) != want {
		t.Errorf("the settings are %s, %v; want %s", data, err, want)
	}
	if info, err := os.Stat(config); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the settings may be read by others: %v, %v", info, err)
	}
	l.Env = nil
	s.start(l)
	if calls := s.jobs().Calls; slices.ContainsFunc(calls[1:], func(c []string) bool { return slices.Contains(c, config) }) {
		t.Error("a launch with another environment has the same settings")
	}
	if again, err := os.ReadFile(config); err != nil || !slices.Equal(again, data) {
		t.Errorf("a later launch turned the settings into %s, %v", again, err)
	}

	s.until("the session writes its environment", func() bool {
		data, _ := os.ReadFile(file)
		return strings.Contains(string(data), "CLAUDE_CODE_SESSION_ID=")
	})
	if data, err = os.ReadFile(file); err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(data), "\n")
	for _, name := range append([]string{"FORCE_COLOR"}, nested...) {
		if slices.Contains(env, name+"=outer") {
			t.Errorf("the session has %s of the session that runs spindle", name)
		}
	}
	if !slices.Contains(env, "CLAUDE_CODE_USE_BEDROCK=1") {
		t.Error("the session lost a variable of the user")
	}
}

func TestLaunchNeedsARepositoryForItsSettings(t *testing.T) {
	s := newScene(t)
	if r, err := s.harness.Start(t.Context(), session.Launch{Dir: t.TempDir(), Prompt: "work"}); err == nil {
		t.Errorf("Start returned %+v", r)
	}
	if calls := s.jobs().Calls; len(calls) > 0 {
		t.Errorf("the adapter ran claude %q", calls)
	}
}

// TestPromptArrivesAsText uses texts that claude could take for an option, a
// command or a line for the shell. The stand-in refuses a prompt that begins
// in a way that was not tried.
func TestPromptArrivesAsText(t *testing.T) {
	s := newScene(t)
	last := func() string {
		calls := s.jobs().Calls
		for i := len(calls) - 1; ; i-- {
			if slices.Contains(calls[i], "--bg") {
				return calls[i][len(calls[i])-1]
			}
		}
	}
	r := s.start(session.Launch{Prompt: "--model model-b\nwork"})
	if got := last(); got != opening+"--model model-b\nwork" {
		t.Errorf("Start passed %q", got)
	}
	if err := s.harness.Stop(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"--model model-b\nwork", "/clear\nwork", "!ls\nwork", "work"} {
		if _, err := s.harness.Send(t.Context(), r, text); err != nil {
			t.Fatal(err)
		}
		if got := last(); got != opening+text {
			t.Errorf("Send passed %q for %q", got, text)
		}
		if err := s.harness.Stop(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}

	before := len(s.jobs().Calls)
	for _, bad := range []string{"", " \n", strings.Repeat("x", 128<<10-len(opening))} {
		if _, err := s.harness.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: bad}); err == nil {
			t.Errorf("Start accepts a prompt of %d bytes", len(bad))
		}
		if _, err := s.harness.Send(t.Context(), r, bad); err == nil {
			t.Errorf("Send accepts a text of %d bytes", len(bad))
		}
	}
	if calls := s.jobs().Calls[before:]; len(calls) > 0 {
		t.Errorf("a refused text ran claude %q", calls)
	}
	if got, err := argument(strings.Repeat("x", 128<<10-1-len(opening))); err != nil || len(got) != 128<<10-1 {
		t.Errorf("the longest prompt has %d bytes: %v", len(got), err)
	}
}

// TestLaunchDoesNotWaitForTheService matters for the first launch only: the
// service that it starts holds its outputs.
func TestLaunchDoesNotWaitForTheService(t *testing.T) {
	s := newScene(t)
	begin := time.Now()
	s.start(session.Launch{Prompt: "work"})
	if took := time.Since(begin); took > sessionLimit/4 {
		t.Errorf("the launch took %s", took)
	}
	if s.jobs().Process == 0 {
		t.Error("the stand-in started no service")
	}
}

// TestRefusedStopIsIdle is the case for which idle exists: a Stop hook refused
// the end of the turn, and the session gave up all the same.
func TestRefusedStopIsIdle(t *testing.T) {
	s := newScene(t)
	r := s.start(session.Launch{Prompt: "refused stop"})
	s.until("the session is idle", func() bool { return s.observe(r).State == session.Idle })
	if state := s.row(r.ID).State; state != "working" {
		t.Errorf("the state in the row is %q", state)
	}
}

func TestPermissionPromptIsNamed(t *testing.T) {
	s := newScene(t)
	r := s.start(session.Launch{Prompt: "permission"})
	want := session.Observation{State: session.NeedsInput, Detail: "permission prompt"}
	s.until("the session needs input", func() bool { return s.observe(r) == want })
}

func TestCommandInTheBackgroundIsWork(t *testing.T) {
	s := newScene(t)
	file := filepath.Join(t.TempDir(), "ended")
	r := s.start(session.Launch{Prompt: "leave " + file})
	s.until("the turn ends", func() bool { return s.row(r.ID).State == "done" })
	if o := s.observe(r); o.State != session.Working {
		t.Errorf("while its command runs the session is %v", o.State)
	}
	s.release(file)
	s.until("the end of the command wakes the session, which then ends its turn", func() bool { return s.observe(r).State == session.Idle })
}

// TestCommandOutlivesItsSession shows what Stop does not do, and that such a
// command can be found by the id of its session.
func TestCommandOutlivesItsSession(t *testing.T) {
	s := newScene(t)
	file := filepath.Join(t.TempDir(), "ended")
	r := s.start(session.Launch{Prompt: "leave " + file})
	s.until("the turn ends", func() bool { return s.row(r.ID).State == "done" })
	if err := s.harness.Stop(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if o := s.observe(r); o.State != session.Ended {
		t.Errorf("after its stop the session is %v", o.State)
	}
	pid := s.jobs().Commands[0]
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid)); err == nil {
		id := s.harness.SessionID(func(name string) string {
			for _, v := range strings.Split(string(data), "\x00") {
				if value, ok := strings.CutPrefix(v, name+"="); ok {
					return value
				}
			}
			return ""
		})
		if id != r.ID {
			t.Errorf("the environment of the command names the session %q, want %q", id, r.ID)
		}
	}
	s.release(file)
	s.until("the command writes after the stop", func() bool {
		data, _ := os.ReadFile(file)
		return string(data) == r.ID+"\n"
	})
}

// wrapped is the adapter behind a script that may do more than the stand-in.
// The script names it with $claude and ends by running it.
func (s *scene) wrapped(script string) *harness {
	s.t.Helper()
	file := filepath.Join(s.t.TempDir(), "wrapped")
	text := fmt.Sprintf("#!/bin/sh\nclaude=%q\n%s\nexec \"$claude\" \"$@\"\n", s.program, script)
	if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
		s.t.Fatal(err)
	}
	return testHarness(file)
}

// noted is a part of a script that counts its runs. The function returns their
// number.
func (s *scene) noted() (script string, count func() int) {
	file := filepath.Join(s.t.TempDir(), "noted")
	return "echo >> " + file, func() int {
		data, _ := os.ReadFile(file)
		return len(data)
	}
}

// hidden is a script that lists no process, as in the first moment of a
// session.
const hidden = `"$claude" "$@" | sed 's/"pid":[0-9]*,//g; s/"status":"[a-z]*",//g'; exit`

// TestStartAndSendWaitForTheProcess hides the process from some listings.
// Without the wait, the new session would look ended to the next caller.
func TestStartAndSendWaitForTheProcess(t *testing.T) {
	s := newScene(t)
	seen := filepath.Join(t.TempDir(), "seen")
	hide := func() {
		if err := os.WriteFile(seen, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := s.wrapped(fmt.Sprintf(`if [ "$1" = agents ] && [ "$(wc -l < %[1]q)" -lt 3 ]; then
	echo >> %[1]q
	%[2]s
fi`, seen, hidden))
	live := func(after string, r session.Ref, err error) {
		t.Helper()
		data, _ := os.ReadFile(seen)
		if err != nil || len(data) != 3 || s.row(r.ID).PID == 0 {
			t.Fatalf("%s returned %+v, %v after %d listings without the process", after, r, err, len(data))
		}
	}
	hide()
	r, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
	live("Start", r, err)
	if err := h.Stop(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	hide()
	r, err = h.Send(t.Context(), r, "work")
	live("Send", r, err)
}

// TestMissingProcessIsNoEnd has a session that works while the list names no
// process for it.
func TestMissingProcessIsNoEnd(t *testing.T) {
	s := newScene(t)
	h := s.wrapped(`if [ "$1" = agents ]; then ` + hidden + `; fi`)
	h.attach = time.Second
	r, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
	if err == nil || r.ID == "" || r.Dir != s.dir {
		t.Fatalf("Start returned %+v, %v; want the session and an error", r, err)
	}
	s.until("the session has a process", func() bool { return s.row(r.ID).PID != 0 })
	if found, err := h.Find(t.Context(), s.dir); err != nil || !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("Find returned %+v, %v", found, err)
	}
	if got, err := h.Observe(t.Context(), []session.Ref{r}); err != nil || got[r] != (session.Observation{State: session.Working, Detail: noProcess}) {
		t.Errorf("Observe returned %+v, %v", got, err)
	}
	if _, err := h.Send(t.Context(), r, "work"); err == nil {
		t.Error("Send resumed the session")
	}
	if err := h.Stop(t.Context(), r); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if x := s.row(r.ID); x.PID != 0 {
		t.Errorf("after Stop the session is %+v", x)
	}

	// If no end state follows, Stop tries claude stop and returns an error.
	t.Run("stop leaves no end state", func(t *testing.T) {
		s := newScene(t)
		note, count := s.noted()
		h := s.wrapped(`if [ "$1" = agents ]; then ` + hidden + `; fi
if [ "$1" = stop ]; then ` + note + `; echo "no process" >&2; exit 1; fi`)
		h.attach = 100 * time.Millisecond
		h.stopping = 50 * time.Millisecond
		r, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
		if err == nil || r.ID == "" {
			t.Fatalf("Start returned %+v, %v", r, err)
		}
		if err := h.Stop(t.Context(), r); err == nil || !strings.Contains(err.Error(), "no process") {
			t.Errorf("Stop returned %v, want error", err)
		}
		if n := count(); n != stopTries {
			t.Errorf("claude stop ran %d times, want %d", n, stopTries)
		}
	})
}

// TestStopWaitsForAProcessThatStarts holds the adapter to what was tried: only
// sessions with a process were stopped.
func TestStopWaitsForAProcessThatStarts(t *testing.T) {
	s := newScene(t)
	s.claude(nil, s.dir, "--bg", says("work"))
	r := session.Ref{Harness: Name, ID: s.jobs().Entries[0].Row.SessionID, Dir: s.dir}
	// Let playSession finish its own startup updates before hiding the pid.
	s.until("the session is busy", func() bool { return s.row(r.ID).Status == "busy" })
	x := s.row(r.ID)
	x.PID, x.Status, x.StartedAt = 0, "", time.Now().UnixMilli()
	if err := updateFile(s.jobsFile(), func(j *jobs) { j.Entries[0].Row = x }); err != nil {
		t.Fatal(err)
	}
	jobsPath := s.jobsFile()
	done := make(chan struct{})
	timer := time.AfterFunc(300*time.Millisecond, func() {
		defer close(done)
		_ = updateFile(jobsPath, func(j *jobs) { j.Entries[0].Row.PID, j.Entries[0].Row.Status = j.Entries[0].Process, "busy" })
	})
	t.Cleanup(func() {
		if !timer.Stop() {
			<-done
		}
	})
	if err := s.harness.Stop(t.Context(), r); err != nil {
		t.Error(err) // The stand-in also reports a stop without a process.
	}
}

// TestUnknownListIsNoAnswer breaks the list in each way that could make a live
// session look ended, or a folder free.
func TestUnknownListIsNoAnswer(t *testing.T) {
	s := newScene(t)
	r := s.start(session.Launch{Prompt: "work"})
	out, _ := s.claude(nil, s.dir, "agents", "--json", "--all")
	raw := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(raw, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	change := func(sed string) string { return fmt.Sprintf(`sed %q %q; exit`, sed, raw) }
	for what, list := range map[string]string{
		"the command fails":      fmt.Sprintf(`cat %q; exit 1`, raw),
		"half a text":            fmt.Sprintf(`head -c 40 %q; exit`, raw),
		"nothing":                `exit`,
		"null":                   `echo null; exit`,
		"an empty row":           `echo '[{}]'; exit`,
		"the process is renamed": change(`s/"pid"/"processId"/`),
		"no session id":          change(`s/"sessionId"/"session"/`),
		"no process, session id": change(`s/"sessionId"/"session"/; s/"pid":[0-9]*,//; s/"status":"[a-z]*",//`),
		"no short id":            change(`s/"id"/"shortId"/`),
		"no folder":              change(`s/"cwd"/"dir"/`),
		"no kind":                change(`s/"kind"/"type"/`),
		"no start":               change(`s/"startedAt"/"started"/`),
		"no state":               change(`s/"state"/"phase"/`),
		"a terminal, no process": change(`s/"background"/"interactive"/; s/"pid":[0-9]*,//; s/"status":"[a-z]*",//`),
	} {
		t.Run(what, func(t *testing.T) {
			h := s.wrapped(`if [ "$1" = agents ]; then ` + list + `; fi`)
			h.attach = 50 * time.Millisecond
			before := len(s.jobs().Calls)
			if err := h.Preflight(t.Context(), s.dir); err == nil {
				t.Error("Preflight accepts the folder")
			}
			if found, err := h.Find(t.Context(), s.dir); err == nil {
				t.Errorf("Find returned %+v", found)
			}
			if got, err := h.Observe(t.Context(), []session.Ref{r}); err == nil {
				t.Errorf("Observe returned %+v", got)
			}
			if err := h.Stop(t.Context(), r); err == nil {
				t.Error("Stop returned no error")
			}
			if next, err := h.Send(t.Context(), r, "work"); err == nil {
				t.Errorf("Send returned %+v", next)
			}
			for _, call := range s.jobs().Calls[before:] {
				if call[0] == "stop" || call[0] == "--resume" {
					t.Errorf("without a list the adapter ran claude %q", call)
				}
			}
			if next, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"}); err == nil {
				t.Errorf("Start returned %+v", next)
			}
		})
	}
}

// TestForeignRowsMayLackWhatOnlyBackgroundSessionsHave keeps the sessions of
// other programs from stopping spindle.
func TestForeignRowsMayLackWhatOnlyBackgroundSessionsHave(t *testing.T) {
	for _, x := range []row{
		{PID: 1, SessionID: fullID, Dir: "/w", Kind: "interactive", StartedAt: 1},
		{ID: "0a1b2c3d", SessionID: fullID, Dir: "/w", Kind: background, StartedAt: 1, State: "blocked"},
	} {
		if err := x.check(); err != nil {
			t.Errorf("%+v: %v", x, err)
		}
	}
}

func TestStopCommandThatFails(t *testing.T) {
	for _, c := range []struct {
		what, answer string
		failures     int // before the stop command works
		runs         int
		want         string // in the error; empty: Stop works
	}{
		{"fails once", "echo no service >&2; exit 1", 1, 2, ""},
		{"fails always", "echo no service >&2; exit 1", 99, stopTries, "no service"},
		{"reports success and does nothing", `echo "stopped $2"; exit`, 99, stopTries, "reported success 3 times"},
	} {
		t.Run(c.what, func(t *testing.T) {
			s := newScene(t)
			r := s.start(session.Launch{Prompt: "work"})
			note, count := s.noted()
			file := strings.TrimPrefix(note, "echo >> ")
			h := s.wrapped(fmt.Sprintf(`if [ "$1" = stop ]; then
	%s
	if [ "$(wc -l < %s)" -le %d ]; then %s; fi
fi`, note, file, c.failures, c.answer))
			h.stopping = 100 * time.Millisecond
			err := h.Stop(t.Context(), r)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("Stop returned %v, want %q", err, c.want)
			}
			if n := count(); n != c.runs {
				t.Errorf("claude stop ran %d times, want %d", n, c.runs)
			}
			if live := s.row(r.ID).PID != 0; live != (c.want != "") {
				t.Errorf("the session lives: %v", live)
			}
		})
	}
}

// rewrite runs claude with stdout in a file rather than a pipe, because a
// launch that starts the background service leaves stdout open, and prints the
// file through sed.
func (s *scene) rewrite(expr string) string {
	out := filepath.Join(s.t.TempDir(), "out")
	return fmt.Sprintf(`"$claude" "$@" > %[1]q; sed %[2]q %[1]q; exit`, out, expr)
}

func TestLaunchThatNamesNoSessionFails(t *testing.T) {
	s := newScene(t)
	h := s.wrapped(`if [ "$1" = --bg ]; then ` + s.rewrite(`s/^backgrounded/launched/`) + `; fi`)
	r, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
	if err == nil || !strings.Contains(err.Error(), "launched · ") || r != (session.Ref{}) {
		t.Errorf("Start returned %+v, %v; want an error with the output", r, err)
	}
}

func TestHangingCommandEnds(t *testing.T) {
	s := newScene(t)
	h := s.wrapped("exec sleep 60")
	h.limit = 200 * time.Millisecond
	begin := time.Now()
	if _, err := h.Find(t.Context(), s.dir); err == nil || !strings.Contains(err.Error(), "claude agents gave no answer within 200ms") {
		t.Errorf("Find returned %v", err)
	}
	if took := time.Since(begin); took > 20*time.Second {
		t.Errorf("the call took %s", took)
	}
}

func TestLiveSessionIsNotEvenAsked(t *testing.T) {
	s := newScene(t)
	r := s.start(session.Launch{Prompt: "work"})
	if _, err := s.harness.Send(t.Context(), r, "work"); err == nil {
		t.Error("Send to a live session gave no error")
	}
	for _, call := range s.jobs().Calls {
		if slices.Contains(call, "--resume") {
			t.Errorf("the adapter ran claude %q, which starts a copy", call)
		}
	}
}

// stopped is a session that has ended.
func (s *scene) stopped() session.Ref {
	s.t.Helper()
	r := s.start(session.Launch{Prompt: "work"})
	if err := s.harness.Stop(context.Background(), r); err != nil {
		s.t.Fatal(err)
	}
	return r
}

// quiet checks that the live sessions of the folder are these, and that no
// other one comes up later.
func (s *scene) quiet(want ...session.Ref) {
	s.t.Helper()
	wait := time.Duration(5 * speed() * float64(time.Second))
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if found, err := s.harness.Find(context.Background(), s.dir); err != nil || !slices.Equal(found, want) {
			s.t.Fatalf("Find returned %+v, %v; want %+v", found, err, want)
		}
	}
}

// otherCaller is a script that wakes the session between the look of the
// adapter and its resume, which then starts a copy.
const otherCaller = `"$claude" --resume "$2" --bg "Another caller says this:
work"`

func TestCopyIsNoResume(t *testing.T) {
	s := newScene(t)
	r := s.start(session.Launch{Prompt: "work"})
	for what, c := range map[string]struct{ sed, quote string }{
		"as observed":     {"", "started a copy as"},
		"in other words":  {"s/this started a copy as/this opened a duplicate,/", "opened a duplicate,"},
		"without a word":  {"d", ""},
		"with other news": {"s/.*/A new version of Claude Code is there./", "A new version of Claude Code is there."},
	} {
		t.Run(what, func(t *testing.T) {
			if err := s.harness.Stop(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			before := len(s.jobs().Entries)
			h := s.wrapped(`if [ "$1" = --resume ]; then ` + otherCaller + ` > /dev/null; ` + s.rewrite(c.sed) + `; fi`)
			next, err := h.Send(t.Context(), r, "work")
			if err == nil || next != (session.Ref{}) {
				t.Fatalf("Send returned %+v and %v, want an error", next, err)
			}
			entries := s.jobs().Entries
			if len(entries) != before+1 {
				t.Fatalf("claude lists %d sessions, want %d", len(entries), before+1)
			}
			if copy := entries[len(entries)-1].Row.SessionID; !strings.Contains(err.Error(), "session "+copy+" came up, and spindle stopped it") {
				t.Errorf("the error does not name the copy %s: %v", copy, err)
			}
			if c.quote != "" && !strings.Contains(err.Error(), c.quote) {
				t.Errorf("the error does not quote claude (%q): %v", c.quote, err)
			}
			s.quiet(r) // which the other caller woke
		})
	}
}

// TestCopyIsStoppedForACallerWhoLeaves ends the context right after the note.
func TestCopyIsStoppedForACallerWhoLeaves(t *testing.T) {
	s := newScene(t)
	r := s.stopped()
	note, count := s.noted()
	h := s.wrapped(`if [ "$1" = --resume ]; then ` + otherCaller + `; "$claude" "$@"; ` + note + `; exec sleep 60; fi`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for count() == 0 && ctx.Err() == nil {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	if next, err := h.Send(ctx, r, "work"); !errors.Is(err, context.Canceled) || next != (session.Ref{}) {
		t.Errorf("Send returned %+v and %v", next, err)
	}
	if n := len(s.jobs().Entries); n != 2 {
		t.Errorf("claude lists %d sessions, want the first one and the copy", n)
	}
	s.quiet(r)
}

// TestResumeThatIsCutOffLeavesNothing ends the context while the resumed
// session has no process yet. Until then its row says that it has ended.
func TestResumeThatIsCutOffLeavesNothing(t *testing.T) {
	t.Setenv(speedEnv, "0.5")
	s := newScene(t)
	r := s.stopped()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cut := make(chan listed, 1)
	go func() {
		defer cancel()
		for ctx.Err() == nil {
			var e entry
			if update(func(j *jobs) { e = *j.Entries[0] }) == nil && e.Process != 0 {
				cut <- e.Row
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	next, err := s.harness.Send(ctx, r, "work")
	if !errors.Is(err, context.Canceled) || next != (session.Ref{}) {
		t.Errorf("Send returned %+v and %v", next, err)
	}
	if x := <-cut; x.PID != 0 || x.State != "stopped" {
		t.Fatalf("the test came too late, the row was %+v", x)
	}
	s.quiet()
}

// TestResumeWithoutAnEffectFails has two answers of claude after which no
// session comes up.
func TestResumeWithoutAnEffectFails(t *testing.T) {
	for what, c := range map[string]struct{ answer, want string }{
		"no process": {`echo "note: woke session $(echo "$2" | head -c 8) with its saved options (--name)."; exit`, "lists no process"},
		"exit code":  {`echo "note: woke session $(echo "$2" | head -c 8) with its saved options (--name)."; echo no service >&2; exit 1`, "no service"},
	} {
		t.Run(what, func(t *testing.T) {
			s := newScene(t)
			r := s.stopped()
			h := s.wrapped(`if [ "$1" = --resume ]; then ` + c.answer + `; fi`)
			h.attach = 200 * time.Millisecond
			next, err := h.Send(t.Context(), r, "work")
			if err == nil || !strings.Contains(err.Error(), c.want) || next != (session.Ref{}) {
				t.Errorf("Send returned %+v and %v, want %q", next, err, c.want)
			}
		})
	}
}

// TestSuccessInOtherWordsIsUndone loses a turn, and starts no second session.
func TestSuccessInOtherWordsIsUndone(t *testing.T) {
	s := newScene(t)
	r := s.stopped()
	h := s.wrapped(`if [ "$1" = --resume ]; then ` + s.rewrite(`s/woke/continued/`) + `; fi`)
	next, err := h.Send(t.Context(), r, "work")
	if err == nil || !strings.Contains(err.Error(), "continued session") || next != (session.Ref{}) {
		t.Errorf("Send returned %+v and %v", next, err)
	}
	s.quiet()
}

func TestSessionThatStillShutsDown(t *testing.T) {
	resumes := func(s *scene) (n int) {
		for _, call := range s.jobs().Calls {
			if call[0] == "--resume" {
				n++
			}
		}
		return n
	}
	t.Run("for a moment", func(t *testing.T) {
		t.Setenv(closingEnv, "1")
		s := newScene(t)
		s.harness.closing = 5 * time.Second
		r := s.stopped()
		if _, err := s.harness.Send(t.Context(), r, "work"); err != nil {
			t.Error(err)
		}
		if n := resumes(s); n != 2 {
			t.Errorf("the adapter tried %d times, want 2", n)
		}
		s.quiet(r)
	})
	t.Run("for ever", func(t *testing.T) {
		t.Setenv(closingEnv, "9999")
		s := newScene(t)
		r := s.start(session.Launch{Prompt: "work"})
		if err := s.harness.Stop(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		s.harness.attach = 100 * time.Millisecond
		if _, err := s.harness.Send(t.Context(), r, "work"); err == nil || !strings.Contains(err.Error(), "still shutting down") {
			t.Errorf("Send returned %v", err)
		}
		if n := resumes(s); n > 15 {
			t.Errorf("the adapter tried %d times", n)
		}
	})
}

// TestSessionGoesOnInATerminal has two rows with one id.
func TestSessionGoesOnInATerminal(t *testing.T) {
	ended := row{SessionID: fullID, Kind: background, State: "stopped"}
	live := row{SessionID: fullID, Kind: "interactive", PID: 1, Status: "idle"}
	for _, rows := range [][]row{{ended, live}, {live, ended}} {
		if x, ok := find(rows, fullID); !ok || x != live {
			t.Errorf("find returned %+v", x)
		}
	}
}

func TestPreflight(t *testing.T) {
	setup := func(t *testing.T, err error, want ...string) {
		t.Helper()
		var e *session.SetupError
		if !errors.As(err, &e) {
			t.Fatalf("got %v, want a *SetupError", err)
		}
		for _, w := range want {
			if !strings.Contains(e.Error(), w) {
				t.Errorf("the error is %q, want %q in it", e, w)
			}
		}
	}
	t.Run("the trust of the main checkout is missing", func(t *testing.T) {
		s := newScene(t)
		s.trust("/elsewhere")
		fix := "run claude once in " + s.root + " and accept the trust prompt, with CLAUDE_CONFIG_DIR=" + os.Getenv("CLAUDE_CONFIG_DIR")
		setup(t, s.harness.Preflight(t.Context(), s.dir), fix)
		_, err := s.harness.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
		setup(t, err, fix)
	})
	t.Run("no trust record at all", func(t *testing.T) {
		s := newScene(t)
		if err := os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json")); err != nil {
			t.Fatal(err)
		}
		setup(t, s.harness.Preflight(t.Context(), s.dir), s.root)
	})
	t.Run("a parent folder is trusted", func(t *testing.T) {
		s := newScene(t)
		s.trust(filepath.Dir(s.root))
		if err := s.harness.Preflight(t.Context(), s.dir); err != nil {
			t.Error(err)
		}
	})
	t.Run("the home folder is trusted", func(t *testing.T) {
		s := newScene(t)
		s.trust(filepath.Dir(s.root))
		t.Setenv("HOME", filepath.Dir(s.root))
		setup(t, s.harness.Preflight(t.Context(), s.dir), s.root)
	})
	t.Run("a record that nobody can read refuses nothing", func(t *testing.T) {
		s := newScene(t)
		if err := os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.harness.Preflight(t.Context(), s.dir); err != nil {
			t.Error(err)
		}
	})
	t.Run("the record is in the home folder", func(t *testing.T) {
		s := newScene(t)
		t.Setenv("HOME", os.Getenv("CLAUDE_CONFIG_DIR"))
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		if err := trusted(s.dir, s.root); err != nil {
			t.Error(err)
		}
		if err := trusted("/elsewhere", "/elsewhere"); err == nil || strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("versions", func(t *testing.T) {
		s := newScene(t)
		// The later ones pass because the list has the known form, see
		// TestUnknownListIsNoAnswer.
		for v, ok := range map[string]bool{"2.1.357": false, "1.9.999": false, "2.1.358": true, "2.1.1000": true, "3.0.0": true} {
			t.Setenv(versionEnv, v)
			err := s.harness.Preflight(t.Context(), s.dir)
			if ok && err != nil {
				t.Errorf("%s: %v", v, err)
			}
			if !ok {
				setup(t, err, v, "run claude update")
			}
		}
	})
	t.Run("not installed", func(t *testing.T) {
		s := newScene(t)
		h := newHarness("no-such-claude")
		setup(t, h.Preflight(t.Context(), s.dir), "not installed")
		_, err := h.Start(t.Context(), session.Launch{Dir: s.dir, Prompt: "work"})
		setup(t, err, "not installed")
	})
}

func TestOpenCommand(t *testing.T) {
	for dir, want := range map[string]string{
		"":              "claude attach 0a1b2c3d",
		"/a b/it's/cfg": `CLAUDE_CONFIG_DIR='/a b/it'\''s/cfg' claude attach 0a1b2c3d`,
	} {
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
		if got := New().OpenCommand(session.Ref{ID: fullID}); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// TestStandInCleanupNoLeakedProcessesOrLockFDs is a regression test verifying
// that stand-in-service and stand-in-session processes never outlive test
// cleanup (including in a TestCopyIsNoResume-style flow) and never inherit
// non-stdio lock file descriptors (such as an outer `flock` lock fd).
func TestStandInCleanupNoLeakedProcessesOrLockFDs(t *testing.T) {
	t.Run("copy-is-no-resume cleanup", func(t *testing.T) {
		var servicePID int
		var sessionPIDs []int
		var allPIDs []int

		t.Run("inner", func(t *testing.T) {
			s := newScene(t)
			r := s.start(session.Launch{Prompt: "work"})
			if err := s.harness.Stop(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			h := s.wrapped(`if [ "$1" = --resume ]; then ` + otherCaller + ` > /dev/null; ` + s.rewrite("") + `; fi`)
			if next, err := h.Send(t.Context(), r, "work"); err == nil || next != (session.Ref{}) {
				t.Fatalf("Send returned %+v and %v, want an error", next, err)
			}
			s.quiet(r)

			j := s.jobs()
			servicePID = j.Process
			if servicePID <= 0 || !pidAlive(servicePID) {
				t.Fatalf("expected live stand-in-service PID before cleanup, got %d", servicePID)
			}
			for _, e := range j.Entries {
				if e.Process > 0 {
					sessionPIDs = append(sessionPIDs, e.Process)
				}
			}
			if len(sessionPIDs) == 0 || !pidAlive(sessionPIDs[0]) {
				t.Fatalf("expected live stand-in-session PID before cleanup, got %v", sessionPIDs)
			}
			seen := map[int]bool{}
			for _, pid := range append(append(slices.Clone(j.Tracked), readPIDs(s.config)...), servicePID) {
				if pid > 0 && !seen[pid] {
					seen[pid] = true
					allPIDs = append(allPIDs, pid)
				}
			}
		})

		ourPGID, _ := syscall.Getpgid(0)
		for _, pid := range allPIDs {
			if pidOrGroupAlive(pid, ourPGID) {
				t.Errorf("stand-in process/group %d remained alive after cleanup (service=%d sessions=%v)", pid, servicePID, sessionPIDs)
			}
		}
	})

	t.Run("no inherited lock fd", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "outer.lock")
		lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		t.Cleanup(func() {
			if !closed {
				_ = lockFile.Close()
			}
		})
		if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatalf("acquire outer flock: %v", err)
		}
		// Simulate flock(1), which clears FD_CLOEXEC so the immediate child inherits it.
		if _, err := unix.FcntlInt(lockFile.Fd(), unix.F_SETFD, 0); err != nil {
			t.Fatalf("clear FD_CLOEXEC on outer lock: %v", err)
		}

		var tracked []int
		t.Run("inner", func(t *testing.T) {
			s := newScene(t)
			r := s.start(session.Launch{Prompt: "work"})
			j := s.jobs()
			if j.Process <= 0 || !pidAlive(j.Process) {
				t.Fatalf("expected live stand-in-service, got %d", j.Process)
			}
			var sessionPID int
			for _, e := range j.Entries {
				if e.Row.SessionID == r.ID {
					sessionPID = e.Process
				}
			}
			if sessionPID <= 0 || !pidAlive(sessionPID) {
				t.Fatalf("expected live stand-in-session, got %d", sessionPID)
			}
			tracked = append(tracked, j.Process, sessionPID)

			// Drop the lock in this test process while stand-in-service and
			// stand-in-session are STILL RUNNING. If either inherited the fd,
			// the probe flock below fails with EWOULDBLOCK.
			if err := lockFile.Close(); err != nil {
				t.Fatal(err)
			}
			closed = true

			probe, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Close()
			if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatalf("outer lock still held while stand-in daemons are running (inherited fd leak): %v", err)
			}
		})

		ourPGID, _ := syscall.Getpgid(0)
		for _, pid := range tracked {
			if pidOrGroupAlive(pid, ourPGID) {
				t.Errorf("stand-in process/group %d remained alive after cleanup", pid)
			}
		}
	})
}

func (s *scene) start(l session.Launch) session.Ref {
	s.t.Helper()
	l.Dir = s.dir
	r, err := s.harness.Start(context.Background(), l)
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

func (s *scene) observe(r session.Ref) session.Observation {
	s.t.Helper()
	got, err := s.harness.Observe(context.Background(), []session.Ref{r})
	if err != nil {
		s.t.Fatal(err)
	}
	return got[r]
}

func (s *scene) row(id string) listed {
	s.t.Helper()
	j := s.jobs()
	e := j.entry(func(r listed) bool { return r.SessionID == id })
	if e == nil {
		s.t.Fatalf("the stand-in lists no session %s", id)
	}
	return e.Row
}

func (s *scene) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("waited 20 s for this: %s; the sessions are %+v", what, s.rows())
		}
	}
}

// release ends the command that an order to leave has started.
func (s *scene) release(file string) {
	s.t.Helper()
	if err := os.WriteFile(file+".go", nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scene) rows() []listed {
	var rows []listed
	for _, e := range s.jobs().Entries {
		rows = append(rows, e.Row)
	}
	return rows
}
