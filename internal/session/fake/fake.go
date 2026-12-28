// Package fake is a harness for tests. It is a program of its own that runs
// scripted sessions and misbehaves on request. Only tests import it.
//
// The program is the test binary itself, started a second time, so a package
// that uses it needs
//
//	func TestMain(m *testing.M) { os.Exit(fake.Main(m.Run)) }
//
// It belongs to the test that called Start and not to the callers of the
// harness: a caller can be killed and another one can Connect to the same
// address. It ends with its test, when the test process dies and at its
// deadline, and takes its sessions with it.
//
// It plays the possible answers to the trials that the design of the
// dispatcher asks of a real harness:
//
//   - The state while a background command runs: idle, or working with Busy.
//   - Whether the stop hook sees that command: HideBackground if not.
//   - Whether its end wakes the session: Wake if so.
//   - Whether a stop hook that exits with 2 sends the session on: HeedStop if so.
//   - Whether settings reach the session: DropEnv, or Ask for a permission.
//   - Whether commands know the id of the session: HideID if not.
//   - Whether the list shows a linked worktree, and how soon: ListAfter.
//   - Whether a resume starts a copy: Copy if so.
//   - Whether the id survives a compaction or clear: StartHook, after ChangeID
//     if not.
//   - Whether a new worktree is trusted: Preflight and Setup if not.
//   - Whether the agent may claim without a question: Ask before Claim if not.
//   - What is seen in an outage: Refuse, Setup, Hang, Ask with an empty text,
//     HangForever, End and FailPolls.
//
// One answer is left to PR 2, which holds the trials: whether a hook after a
// tool call can add a text for the agent. session.Harness has no such event yet.
package fake

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// Name is the name of the harness in a Ref.
const Name = "fake"

const (
	// serveEnv holds the deadline and makes the test binary act as the harness.
	serveEnv = "SPINDLE_FAKE_DEADLINE"
	// dirEnv is the folder of the socket. The test makes and removes it,
	// because the harness may be killed.
	dirEnv    = "SPINDLE_FAKE_DIR"
	dirPrefix = "fake-"
	// markEnv marks every process that a fake started, directly or not.
	markEnv = "SPINDLE_FAKE_MARK"
	// sessionEnv tells a command in which session it runs.
	sessionEnv = "SPINDLE_FAKE_SESSION"
)

// runMark begins the mark of every fake that this process starts.
var runMark = fmt.Sprintf("%d-%s-", os.Getpid(), rand.Text()[:8])

// exitTimeout is how long the harness may take to end with its sessions.
const exitTimeout = 15 * time.Second

// Main plays the harness if this process was started as one. Otherwise it
// calls run and then fails the run if a process of any fake is left.
func Main(run func() int) int {
	if deadline := os.Getenv(serveEnv); deadline != "" {
		return serve(deadline, os.Getenv(dirEnv))
	}
	code := run()
	if left := reap(runMark); len(left) > 0 {
		fmt.Fprintf(os.Stderr, "fake: these processes outlived the tests and were killed:\n%s\n", strings.Join(left, "\n"))
		return 1
	}
	return code
}

type leftover struct {
	pid  int
	what string
}

// reap waits a moment for the marked processes to end, kills those that are
// left and names them.
func reap(mark string) []string {
	left := marked(mark)
	for end := time.Now().Add(2 * time.Second); len(left) > 0 && time.Now().Before(end); left = marked(mark) {
		time.Sleep(20 * time.Millisecond)
	}
	var out []string
	for _, l := range left {
		out = append(out, l.what)
		if p, err := os.FindProcess(l.pid); err == nil {
			_ = p.Kill()
		}
	}
	return out
}

// Fake is a running harness, seen by the test that started it.
type Fake struct {
	t       testing.TB
	address string
	mark    string
	cmd     *exec.Cmd
	stdin   io.Closer
	stderr  bytes.Buffer
}

// Start starts a harness that ends with the test, and after the deadline at
// the latest. To reach the deadline fails the test.
func Start(t testing.TB, deadline time.Duration) *Fake {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatalf("fake: %v", err)
	}
	// The first call of TempDir decides when the folders of the test are
	// removed. This one makes it after the end of the harness, because the
	// sessions write there until then.
	t.TempDir()
	// A socket needs a short path, which the folder of a test may not have.
	dir, err := os.MkdirTemp("", dirPrefix)
	if err != nil {
		t.Fatalf("fake: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("fake: %v", err)
		}
	})
	// The argument matters only when TestMain forgets Main: the program would
	// run all tests and start itself again without end.
	f := &Fake{t: t, mark: runMark + rand.Text()[:8], cmd: exec.Command(program, "-test.run=^$")}
	f.cmd.Env = append(os.Environ(), serveEnv+"="+deadline.String(), dirEnv+"="+dir, markEnv+"="+f.mark)
	f.cmd.Stderr = &f.stderr
	f.cmd.WaitDelay = time.Second
	stdin, err := f.cmd.StdinPipe()
	if err != nil {
		t.Fatalf("fake: %v", err)
	}
	stdout, err := f.cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("fake: %v", err)
	}
	if err := f.cmd.Start(); err != nil {
		t.Fatalf("fake: %v", err)
	}
	f.stdin = stdin
	line, err := bufio.NewReader(stdout).ReadString('\n')
	address, ok := strings.CutPrefix(line, ready)
	if err != nil || !ok {
		stdin.Close()
		_ = f.cmd.Process.Kill()
		_ = f.cmd.Wait()
		t.Fatalf("fake: the harness said %q (%v) instead of its address; does TestMain call fake.Main?\n%s", line, err, &f.stderr)
	}
	f.address = strings.TrimSpace(address)
	t.Cleanup(f.end)
	return f
}

// end stops the harness and checks that nothing of it is left.
func (f *Fake) end() {
	if f.t.Failed() {
		f.logRuns()
	}
	f.stdin.Close()
	kill := time.AfterFunc(exitTimeout, func() { _ = f.cmd.Process.Kill() })
	err := f.cmd.Wait()
	kill.Stop()
	if err != nil {
		f.t.Errorf("fake: the harness did not end well: %v\n%s", err, &f.stderr)
	}
	if left := reap(f.mark); len(left) > 0 {
		f.t.Errorf("fake: these processes outlived the harness and were killed:\n%s", strings.Join(left, "\n"))
	}
}

func (f *Fake) logRuns() {
	runs, err := call[[]Run](context.Background(), f.address, "runs", nil)
	if err != nil {
		f.t.Logf("fake: no log: %v", err)
		return
	}
	for _, r := range runs {
		f.t.Logf("fake: session %s in %s, texts %q, ended %v:\n%s", r.Ref.ID, r.Ref.Dir, r.Texts, !r.Ended.IsZero(), strings.Join(r.Log, "\n"))
	}
}

// Address is what another process needs to Connect.
func (f *Fake) Address() string { return f.address }

// Harness is a new caller of the harness.
func (f *Fake) Harness() session.Harness { return Connect(f.address) }

// Play adds a rule. It counts before every older one.
func (f *Fake) Play(r Rule) { f.t.Helper(); f.control("play", r) }

// FailPolls makes the next n calls of Find and Observe fail.
func (f *Fake) FailPolls(n int) { f.t.Helper(); f.control("fail-polls", n) }

// Type plays a person who opens the session and types. It answers a question,
// or gives a session that ended its turn a new message. The session works
// when Type returns.
func (f *Fake) Type(r session.Ref, text string) {
	f.t.Helper()
	f.control("type", message{Ref: r, Text: text})
}

// Kill ends a session without a request from its caller, as a crash does.
func (f *Fake) Kill(r session.Ref) { f.t.Helper(); f.control("kill", r) }

// OpenInTerminal plays a person who starts a session in a terminal. Stop
// refuses it, and Kill ends it.
func (f *Fake) OpenInTerminal(dir string) session.Ref {
	f.t.Helper()
	r, err := call[session.Ref](context.Background(), f.address, "open", dir)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// Run is one start or resume of a session.
type Run struct {
	Ref     session.Ref    // with the last id
	Launch  session.Launch // what the session was started with
	Resumed bool
	// Texts are the prompt or the sent message, then what a person typed and
	// what the harness itself told the session.
	Texts   []string
	Started time.Time
	Ended   time.Time // when the harness reported the end; zero while it is live
	Log     []string  // one entry for each step that was done
}

// Runs lists all runs, listed or not, in the order of their start.
func (f *Fake) Runs() []Run {
	f.t.Helper()
	runs, err := call[[]Run](context.Background(), f.address, "runs", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return runs
}

func (f *Fake) control(method string, in any) {
	f.t.Helper()
	if _, err := call[struct{}](context.Background(), f.address, method, in); err != nil {
		f.t.Fatal(err)
	}
}
