// Package sessiontest is the contract test that every adapter of a harness
// must pass. It uses only session.Harness. Only tests import it.
package sessiontest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// Subject is one harness with what the contract needs to drive it.
type Subject struct {
	Harness session.Harness
	// Launch is a valid launch without a prompt. Its folder is new, and no
	// session runs there.
	Launch session.Launch
	// Works is a prompt with which a session works until it is stopped.
	Works string
	// Answers is a prompt with which the turn ends by itself.
	Answers string
	// WritesEnv returns a prompt with which a session writes the output of the
	// command `env` to the file.
	WritesEnv func(file string) string
	// DropsEnv says that the harness does not pass Launch.Env on to the
	// commands of a session, and skips that check.
	DropsEnv bool
	// Asks is a prompt with which a session asks the person a question. Empty
	// means that the harness reports no such state, and skips the part.
	Asks string
	// Question is a text that the detail holds then. Empty means that the
	// harness does not tell the question.
	Question string
	// OpenName is how the open command names the session with this id. Nil
	// means by the id itself.
	OpenName func(id string) string
	// OpenInTerminal opens a session in the folder as a person does in a
	// terminal, and ends it with the test. Nil means that the harness does not
	// know such sessions, and skips the part.
	OpenInTerminal func(t *testing.T, dir string)
	// ListDelay is the longest time until Find lists a session that has
	// started. The contract holds the harness to it, and waits as long before
	// it believes that there is no session.
	ListDelay time.Duration
	// Untrusted is a folder where the harness starts nothing until the user
	// changes something. Empty means that the harness knows no such folder,
	// and skips the part.
	Untrusted string
	// Hooks holds payloads of the harness, at least one for each event.
	Hooks []Hook
	// CallerEnv is added to the environment of the process that calls the
	// connect function of Main.
	CallerEnv []string
	// Timeout limits each wait and each call.
	Timeout time.Duration
}

// Hook is a payload and what it means.
type Hook struct {
	Event   string
	Payload string
	Want    session.HookInput
}

// LaunchEnv holds a launch and makes the test binary a caller of the harness.
const LaunchEnv = "SPINDLE_CONTRACT_LAUNCH"

// Main lets the test binary play a caller that the contract kills. TestMain
// calls it. connect returns the adapter in that new process.
func Main(run func() int, connect func() session.Harness) int {
	data := os.Getenv(LaunchEnv)
	if data == "" {
		return run()
	}
	var l session.Launch
	if err := json.Unmarshal([]byte(data), &l); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r, err := connect().Start(context.Background(), l)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return 1
	}
	_, _ = io.Copy(io.Discard, os.Stdin) // waits to be killed
	return 0
}

// Run runs the contract. subject is called once for each part.
func Run(t *testing.T, subject func(*testing.T) Subject) {
	for _, part := range []struct {
		name string
		run  func(contract)
	}{
		{"a started session is found and works", contract.start},
		{"a session is found only in its own folder", contract.otherFolders},
		{"a folder is the same under each of its paths", contract.linkedFolder},
		{"two sessions in one folder are both found", contract.twoSessions},
		{"a turn that ends is seen", contract.turnEnds},
		{"a session that asks needs input", contract.asks},
		{"a session in a terminal is not stopped", contract.terminal},
		{"a stopped session has ended", contract.stop},
		{"a stopped session can be resumed", contract.resume},
		{"a live or unknown session is not resumed", contract.refuseSend},
		{"an unknown session is missing", contract.unknown},
		{"a session outlives a caller that is killed", contract.callerDies},
		{"a command knows its session", contract.sessionID},
		{"a folder that is not set up is refused", contract.untrusted},
		{"a call that is cancelled fails", contract.cancelled},
		{"a call that is cut off hides no session", contract.cutOff},
		{"hook payloads are read", contract.hooks},
	} {
		t.Run(part.name, func(t *testing.T) {
			s := subject(t)
			ctx, cancel := context.WithTimeout(context.Background(), 4*(s.Timeout+s.ListDelay))
			defer cancel()
			c := contract{T: t, Subject: s, ctx: ctx}
			t.Cleanup(func() {
				if t.Failed() {
					c.sweep()
				}
			})
			part.run(c)
		})
	}
}

type contract struct {
	*testing.T
	Subject
	ctx context.Context
}

func (c contract) start() {
	r := c.launch(c.Works)
	if r.Harness == "" || r.ID == "" || r.Dir != c.Launch.Dir {
		c.Errorf("Start returned %+v for the folder %s", r, c.Launch.Dir)
	}
	c.waitLive(r)
	if got := c.state(r); got != session.Working {
		c.Errorf("the session is %v, want working", got)
	}
	name := r.ID
	if c.OpenName != nil {
		name = c.OpenName(r.ID)
	}
	if cmd := c.Harness.OpenCommand(r); name == "" || !strings.Contains(cmd, name) {
		c.Errorf("the open command %q does not name the session %s", cmd, r.ID)
	}
}

func (c contract) otherFolders() {
	r := c.launch(c.Works)
	c.waitLive(r)
	sibling, child := c.Launch.Dir+"-2", filepath.Join(c.Launch.Dir, "sub")
	for _, dir := range []string{sibling, child} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			c.Fatal(err)
		}
	}
	for _, dir := range []string{sibling, child, filepath.Dir(c.Launch.Dir)} {
		if found := c.find(dir); slices.Contains(found, r) || slices.ContainsFunc(found, func(f session.Ref) bool { return f.ID == r.ID }) {
			c.Errorf("the session of %s is found in %s", r.Dir, dir)
		}
	}
}

// linkedFolder uses a folder through a symbolic link. A harness may list the
// path to which it leads.
func (c contract) linkedFolder() {
	real := c.Launch.Dir
	c.Launch.Dir += "-link"
	if err := os.Symlink(real, c.Launch.Dir); err != nil {
		c.Skipf("this machine makes no symbolic link: %v", err)
	}
	r := c.launch(c.Works)
	c.waitLive(r)
	link := r.Dir
	r.Dir = real
	if found := c.find(real); !slices.Equal(found, []session.Ref{r}) {
		c.Errorf("Find in %s returned %+v for a session that was started through a link, want %+v", real, found, r)
	}
	for _, dir := range []string{real, link} {
		r.Dir = dir
		c.halt(r)
		r = c.resumed(r)
	}
}

func (c contract) twoSessions() {
	a, b := c.launch(c.Works), c.launch(c.Works)
	c.waitLive(a, b)
	c.halt(a)
	if s := c.state(b); s != session.Working {
		c.Errorf("after the stop of its neighbour the session is %v, want working", s)
	}
	c.waitLive(b)
}

func (c contract) turnEnds() {
	r := c.launch(c.Answers)
	c.eventually("the turn ends", func() error {
		// A harness without open sessions ends the session with its turn.
		if s := c.state(r); s != session.Idle && s != session.Ended {
			return fmt.Errorf("the session is %v", s)
		}
		return nil
	})
	if c.state(r) == session.Ended {
		c.wantEnded(r)
		c.resumed(r)
		return
	}
	if !slices.Contains(c.find(r.Dir), r) {
		c.Errorf("Find leaves out session %s, which waits for its next message", r.ID)
	}
	if next, err := c.Harness.Send(c.ctx, r, c.Works); err == nil {
		c.stopLater(next)
		c.Error("Send to a session that waits for its next message gave no error")
	}
	// A nudge does this.
	c.halt(r)
	c.resumed(r)
}

func (c contract) asks() {
	if c.Asks == "" {
		c.Skip("the subject has no prompt that makes a session ask, so nothing shows that a question is seen")
	}
	r := c.launch(c.Asks)
	var o session.Observation
	c.eventually("the session needs input", func() error {
		if o = c.observe(r); o.State != session.NeedsInput {
			return fmt.Errorf("the session is %v", o.State)
		}
		return nil
	})
	if !strings.Contains(o.Detail, c.Question) {
		c.Errorf("the detail is %q, want the question %q in it", o.Detail, c.Question)
	}
	if !slices.Contains(c.find(r.Dir), r) {
		c.Errorf("Find leaves out session %s, which waits for an answer", r.ID)
	}
	c.halt(r)
}

func (c contract) terminal() {
	if c.OpenInTerminal == nil {
		c.Skip("the subject opens no session in a terminal, so nothing shows that Stop leaves it alone")
	}
	c.OpenInTerminal(c.T, c.Launch.Dir)
	var r session.Ref
	c.eventually("the session of the person is listed", func() error {
		found := c.find(c.Launch.Dir)
		if len(found) != 1 {
			return fmt.Errorf("Find returned %+v, want one session", found)
		}
		r = found[0]
		return nil
	})
	if err := c.Harness.Stop(c.ctx, r); !errors.Is(err, session.ErrInTerminal) {
		c.Errorf("Stop of a session in a terminal returned %v, want ErrInTerminal", err)
	}
	if !slices.Contains(c.find(r.Dir), r) {
		c.Errorf("Stop ended session %s, which a person runs in a terminal", r.ID)
	}
}

func (c contract) stop() {
	r := c.launch(c.Works)
	c.halt(r) // perhaps before it is listed
	c.whileListing(func() { c.wantEnded(r) })
	c.halt(r) // once more, as after a crash
}

func (c contract) resume() {
	r := c.launch(c.Works)
	c.waitLive(r)
	c.halt(r)
	next := c.resumed(r)
	if next != r {
		c.wantEnded(r)
	}
	c.halt(next)

	// Now its commands must see the id that Send returns, which also proves
	// that the text has arrived.
	file := filepath.Join(c.TempDir(), "env")
	last, err := c.Harness.Send(c.ctx, next, c.WritesEnv(file))
	if err != nil {
		c.Fatalf("Send: %v", err)
	}
	c.stopLater(last)
	c.waitEnv(file, last, nil)
}

// resumed resumes a session that has ended and returns it at work.
func (c contract) resumed(r session.Ref) session.Ref {
	c.Helper()
	next, err := c.Harness.Send(c.ctx, r, c.Works)
	if err != nil {
		c.Fatalf("Send: %v", err)
	}
	c.stopLater(next)
	if next.Harness != r.Harness || next.Dir != r.Dir || next.ID == "" {
		c.Errorf("Send turned %+v into %+v", r, next)
	}
	c.waitLive(next)
	if s := c.state(next); s != session.Working {
		c.Errorf("the resumed session is %v, want working", s)
	}
	return next
}

func (c contract) refuseSend() {
	r := c.launch(c.Works)
	c.waitLive(r)
	if next, err := c.Harness.Send(c.ctx, r, c.Works); err == nil {
		c.stopLater(next)
		c.Error("Send to a live session gave no error")
	}
	if next, err := c.Harness.Send(c.ctx, c.nobody(r), c.Works); err == nil {
		c.stopLater(next)
		c.Error("Send to an unknown session gave no error")
	}
	c.whileListing(func() {
		if found := c.find(r.Dir); !slices.Equal(found, []session.Ref{r}) {
			c.Errorf("after two refused messages Find returned %+v, want only %+v", found, r)
		}
	})
}

func (c contract) unknown() {
	r := c.launch(c.Works)
	c.waitLive(r)
	nobody := c.nobody(r)
	got, err := c.Harness.Observe(c.ctx, []session.Ref{nobody, r})
	if err != nil {
		c.Fatalf("Observe: %v", err)
	}
	if len(got) != 2 || got[nobody].State != session.Missing || got[r].State != session.Working {
		c.Errorf("Observe returned %+v, want one missing and one working session", got)
	}
	if err := c.Harness.Stop(c.ctx, nobody); err != nil {
		c.Errorf("Stop of an unknown session: %v", err)
	}
	if got, err := c.Harness.Observe(c.ctx, nil); err != nil || len(got) != 0 {
		c.Errorf("Observe of nothing returned %v, %v", got, err)
	}
}

// callerDies starts a session from another process, kills that process and
// goes on here, as serve does after a restart.
func (c contract) callerDies() {
	l := c.Launch
	l.Prompt = c.Works
	data, err := json.Marshal(l)
	if err != nil {
		c.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		c.Fatal(err)
	}
	// Without Main, the program must not run the tests once more.
	caller := exec.CommandContext(c.ctx, program, "-test.run=^$")
	caller.Env = append(append(os.Environ(), c.CallerEnv...), LaunchEnv+"="+string(data))
	caller.WaitDelay = time.Second
	var stderr strings.Builder
	caller.Stderr = &stderr
	if _, err := caller.StdinPipe(); err != nil {
		c.Fatal(err)
	}
	stdout, err := caller.StdoutPipe()
	if err != nil {
		c.Fatal(err)
	}
	if err := caller.Start(); err != nil {
		c.Fatal(err)
	}
	line, readErr := bufio.NewReader(stdout).ReadBytes('\n')
	_ = caller.Process.Kill()
	_ = caller.Wait()
	var r session.Ref
	if err := json.Unmarshal(line, &r); readErr != nil || err != nil {
		c.Fatalf("the caller wrote %q (%v) instead of a session; does TestMain call sessiontest.Main?\n%s", line, readErr, &stderr)
	}
	c.stopLater(r)
	c.waitLive(r)
	if s := c.state(r); s != session.Working {
		c.Errorf("after the death of its caller the session is %v, want working", s)
	}
	c.halt(r)
}

func (c contract) sessionID() {
	if id := c.Harness.SessionID(func(string) string { return "" }); id != "" {
		c.Errorf("an empty environment gives the session %q", id)
	}
	file := filepath.Join(c.TempDir(), "env")
	var want map[string]string
	if !c.DropsEnv {
		want = map[string]string{"SPINDLE_CONTRACT_VARIABLE": "two words=one value"}
		all := maps.Clone(want)
		maps.Copy(all, c.Launch.Env)
		c.Launch.Env = all
	}
	c.waitEnv(file, c.launch(c.WritesEnv(file)), want)
	if c.DropsEnv {
		c.Skip("the subject says that the harness drops Launch.Env, so nothing shows that a variable arrives")
	}
}

// waitEnv waits until the session has written an environment that names it and
// holds the variables in want.
func (c contract) waitEnv(file string, r session.Ref, want map[string]string) {
	c.Helper()
	c.eventually("the session writes its environment", func() error {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		env := map[string]string{}
		for line := range strings.Lines(string(data)) {
			name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			env[name] = value
		}
		if id := c.Harness.SessionID(func(name string) string { return env[name] }); id != r.ID {
			return fmt.Errorf("its commands see the session %q, want %q", id, r.ID)
		}
		for name, value := range want {
			if env[name] != value {
				return fmt.Errorf("its commands see %s=%q, want %q", name, env[name], value)
			}
		}
		return nil
	})
}

func (c contract) untrusted() {
	if err := c.Harness.Preflight(c.ctx, c.Launch.Dir); err != nil {
		c.Errorf("Preflight refuses the good folder: %v", err)
	}
	if c.Untrusted == "" {
		c.Skip("the subject has no folder that the harness refuses, so nothing shows a setup error")
	}
	if err := c.Harness.Preflight(c.ctx, c.Untrusted); err == nil {
		c.Error("Preflight accepts the folder")
	}
	l := c.Launch
	l.Dir, l.Prompt = c.Untrusted, c.Works
	r, err := c.Harness.Start(c.ctx, l)
	if err == nil {
		c.stopLater(r)
	}
	var setup *session.SetupError
	if !errors.As(err, &setup) {
		c.Fatalf("Start returned the error %v, want a *SetupError", err)
	}
	if setup.Reason == "" || setup.Fix == "" {
		c.Errorf("the setup error %#v lacks a reason or a fix", setup)
	}
	c.whileListing(func() {
		if found := c.find(c.Untrusted); len(found) > 0 {
			c.Errorf("a refused start left %+v", found)
		}
	})
}

func (c contract) cancelled() {
	r := c.launch(c.Works)
	c.waitLive(r)
	ctx, cancel := context.WithCancel(c.ctx)
	cancel()
	if refs, err := c.Harness.Find(ctx, r.Dir); err == nil {
		c.Errorf("Find returned %v and no error", refs)
	}
	if got, err := c.Harness.Observe(ctx, []session.Ref{r}); err == nil {
		c.Errorf("Observe returned %v and no error", got)
	}
	if err := c.Harness.Stop(ctx, r); err == nil {
		c.Error("Stop returned no error")
	}
	c.halt(r)
	if next, err := c.Harness.Send(ctx, r, c.Works); err == nil {
		c.stopLater(next)
		c.Error("Send returned no error")
	}
	l := c.Launch
	l.Prompt = c.Works
	if other, err := c.Harness.Start(ctx, l); err == nil {
		c.stopLater(other)
		c.Error("Start returned no error")
	}
	c.sweep() // Send and Start may have started a session all the same
}

// cutOff ends the context in the middle of a call. A session that has started
// by then must be found within the delay of the harness, or never come up.
func (c contract) cutOff() {
	cut := func(call func(context.Context) (session.Ref, error)) (session.Ref, bool) {
		for _, after := range []time.Duration{50 * time.Millisecond, 200 * time.Millisecond} {
			ctx, cancel := context.WithTimeout(c.ctx, after)
			r, err := call(ctx)
			cancel()
			if err == nil { // It was faster.
				c.stopLater(r)
				return r, true
			}
			c.sweep()
			for end := time.Now().Add(lateSession); time.Now().Before(end); time.Sleep(pollEvery) {
				if found := c.find(c.Launch.Dir); len(found) > 0 {
					c.Fatalf("more than %v after a call that was cut off, %+v came up", c.ListDelay, found)
				}
			}
		}
		return session.Ref{}, false
	}
	l := c.Launch
	l.Prompt = c.Works
	r, ok := cut(func(ctx context.Context) (session.Ref, error) { return c.Harness.Start(ctx, l) })
	if !ok {
		r = c.launch(c.Works)
		c.waitLive(r)
	}
	c.halt(r)
	cut(func(ctx context.Context) (session.Ref, error) { return c.Harness.Send(ctx, r, c.Works) })
	c.sweep()
}

// lateSession is how long the contract looks for a session that comes up after
// the delay of the harness.
const lateSession = 500 * time.Millisecond

func (c contract) hooks() {
	for _, event := range []string{session.HookStart, session.HookStop} {
		if !slices.ContainsFunc(c.Hooks, func(h Hook) bool { return h.Event == event }) {
			c.Errorf("the subject has no payload for %s", event)
		}
		for _, bad := range []string{"", "no json", "{}"} {
			if in, err := c.Harness.DecodeHook(event, []byte(bad)); err == nil {
				c.Errorf("the payload %q of %s gives %+v and no error", bad, event, in)
			}
		}
	}
	for _, h := range c.Hooks {
		got, err := c.Harness.DecodeHook(h.Event, []byte(h.Payload))
		if err != nil {
			c.Errorf("the payload %s of %s: %v", h.Payload, h.Event, err)
		} else if !reflect.DeepEqual(got, h.Want) {
			c.Errorf("the payload %s of %s gives %+v, want %+v", h.Payload, h.Event, got, h.Want)
		}
	}
}

// launch starts a session that ends with the test.
func (c contract) launch(prompt string) session.Ref {
	c.Helper()
	l := c.Launch
	l.Prompt = prompt
	r, err := c.Harness.Start(c.ctx, l)
	if err != nil {
		c.Fatalf("Start: %v", err)
	}
	c.stopLater(r)
	return r
}

func (c contract) stopLater(r session.Ref) {
	c.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
		defer cancel()
		if err := c.Harness.Stop(ctx, r); err != nil {
			c.Errorf("Stop of %s at the end of the test: %v", r.ID, err)
		}
	})
}

// sweep stops every session in the folders of the subject, also one that is
// listed late and one that no Ref names.
func (c contract) sweep() {
	ctx, cancel := context.WithTimeout(context.Background(), c.ListDelay+c.Timeout)
	defer cancel()
	c.whileListing(func() {
		for _, dir := range []string{c.Launch.Dir, c.Untrusted} {
			if dir == "" {
				continue
			}
			found, err := c.Harness.Find(ctx, dir)
			if err != nil {
				c.Errorf("Find at the end of the test: %v", err)
			}
			for _, r := range found {
				if err := c.Harness.Stop(ctx, r); err != nil && !errors.Is(err, session.ErrInTerminal) {
					c.Errorf("Stop of %s at the end of the test: %v", r.ID, err)
				}
			}
		}
	})
}

// halt stops the session and checks at once that it has ended.
func (c contract) halt(r session.Ref) {
	c.Helper()
	if err := c.Harness.Stop(c.ctx, r); err != nil {
		c.Fatalf("Stop: %v", err)
	}
	c.wantEnded(r)
}

func (c contract) wantEnded(r session.Ref) {
	c.Helper()
	s, found := c.state(r), slices.Contains(c.find(r.Dir), r)
	if s != session.Ended && s != session.Missing || found {
		c.Errorf("session %s has not ended: it is %v, and Find lists it: %v", r.ID, s, found)
	}
}

// waitLive waits until these are the live sessions of their folder, in any
// order, and gives them no longer than the harness needs to list them.
func (c contract) waitLive(want ...session.Ref) {
	c.Helper()
	byID := func(a, b session.Ref) int { return strings.Compare(a.ID, b.ID) }
	slices.SortFunc(want, byID)
	c.within(c.ListDelay, "the harness lists what is live", func() error {
		found := c.find(want[0].Dir)
		slices.SortFunc(found, byID)
		if !slices.Equal(found, want) {
			return fmt.Errorf("Find returned %+v, want %+v", found, want)
		}
		return nil
	})
}

func (c contract) find(dir string) []session.Ref {
	c.Helper()
	found, err := c.Harness.Find(c.ctx, dir)
	if err != nil {
		c.Fatalf("Find: %v", err)
	}
	return found
}

func (c contract) state(r session.Ref) session.State {
	c.Helper()
	return c.observe(r).State
}

func (c contract) observe(r session.Ref) session.Observation {
	c.Helper()
	got, err := c.Harness.Observe(c.ctx, []session.Ref{r})
	if err != nil {
		c.Fatalf("Observe: %v", err)
	}
	o, ok := got[r]
	if !ok {
		c.Fatalf("Observe returned %+v without %+v", got, r)
	}
	return o
}

func (c contract) nobody(r session.Ref) session.Ref {
	r.ID = "00000000-0000-4000-8000-000000000000"
	return r
}

func (c contract) eventually(what string, check func() error) {
	c.Helper()
	c.within(c.Timeout, what, check)
}

const pollEvery = 20 * time.Millisecond

// within repeats check until it passes. The last check begins after the limit,
// so a slow machine does not shorten the wait.
func (c contract) within(limit time.Duration, what string, check func() error) {
	c.Helper()
	for end := time.Now().Add(limit); ; time.Sleep(pollEvery) {
		last := !time.Now().Before(end)
		err := check()
		if err == nil {
			return
		}
		if last {
			c.Fatalf("waited %v for this: %s; %v", limit, what, err)
		}
	}
}

// whileListing repeats check until a session that has started would be listed.
// It ends early when the test has failed.
func (c contract) whileListing(check func()) {
	c.Helper()
	failed := c.Failed()
	for end := time.Now().Add(c.ListDelay); ; time.Sleep(pollEvery) {
		last := !time.Now().Before(end)
		check()
		if last || c.Failed() && !failed {
			return
		}
	}
}
