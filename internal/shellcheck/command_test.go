package shellcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestDecoderOrder(t *testing.T) {
	saved := decoders
	t.Cleanup(func() { decoders = saved })
	decoders = nil
	RegisterCallDecoder(func([]byte) (Call, bool) { return Call{}, false })
	RegisterCallDecoder(func(p []byte) (Call, bool) {
		if string(p) == "payload" {
			return Call{Command: "flock x y"}, true
		}
		return Call{}, false
	})
	if got := decodeCall([]byte("payload")).Command; got != "flock x y" {
		t.Errorf("decodeCall(payload) = %q", got)
	}
	if got := decodeCall([]byte("raw text")).Command; got != "raw text" {
		t.Errorf("decodeCall(raw text) = %q", got)
	}
}

func sameDecoder([]byte) (Call, bool) { return Call{}, false }

func TestRegisterCallDecoderOnce(t *testing.T) {
	saved := decoders
	t.Cleanup(func() { decoders = saved })
	decoders = nil
	RegisterCallDecoder(sameDecoder)
	RegisterCallDecoder(sameDecoder)
	if len(decoders) != 1 {
		t.Fatalf("len(decoders) = %d after two registrations, want 1", len(decoders))
	}
}

const wantMsg = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>\n"

// runCheck runs the command in dir with in on stdin.
func runCheck(t *testing.T, dir, in string) (int, string) {
	t.Helper()
	t.Chdir(dir)
	savedStdin := stdin
	stdin = strings.NewReader(in)
	t.Cleanup(func() { stdin = savedStdin })
	var out, errb bytes.Buffer
	code := CheckShellCommand().Run(context.Background(), nil, &out, &errb)
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
	return code, errb.String()
}

func newRepo(t *testing.T, finished bool) string {
	t.Helper()
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	rs := state.RunState{ID: "20261213-000000-t"}
	if finished {
		now := time.Now()
		rs.Finished = &now
	}
	if _, err := state.NewRun(dir, &rs); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckShellCommand(t *testing.T) {
	savedBudget := budget
	budget = 10 * time.Second
	t.Cleanup(func() { budget = savedBudget })

	t.Run("active run refuses flock", func(t *testing.T) {
		code, msg := runCheck(t, newRepo(t, false), "flock /tmp/x true")
		if code != 2 || msg != wantMsg {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("finished run allows", func(t *testing.T) {
		if code, msg := runCheck(t, newRepo(t, true), "flock /tmp/x true"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("no run allows", func(t *testing.T) {
		testutil.GitEnv(t)
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-q")
		if code, msg := runCheck(t, dir, "flock /tmp/x true"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("outside a repo allows", func(t *testing.T) {
		t.Setenv("GIT_CEILING_DIRECTORIES", "/")
		if code, _ := runCheck(t, t.TempDir(), "flock /tmp/x true"); code != 0 {
			t.Errorf("code %d", code)
		}
	})
	t.Run("no flock allows", func(t *testing.T) {
		if code, msg := runCheck(t, newRepo(t, false), "go test ./..."); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("unparsable allows", func(t *testing.T) {
		if code, msg := runCheck(t, newRepo(t, false), "flock 'x"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("decoded payload", func(t *testing.T) {
		saved := decoders
		t.Cleanup(func() { decoders = saved })
		decoders = nil
		RegisterCallDecoder(func(p []byte) (Call, bool) {
			if s, ok := strings.CutPrefix(string(p), "json:"); ok {
				return Call{Command: s}, true
			}
			return Call{}, false
		})
		if code, _ := runCheck(t, newRepo(t, false), "json:flock /tmp/x true"); code != 2 {
			t.Errorf("code %d, want 2", code)
		}
	})
	t.Run("oversize input allows unparsed", func(t *testing.T) {
		in := "flock /tmp/x true;" + strings.Repeat(" ", maxInput+1-len("flock /tmp/x true;"))
		if code, msg := runCheck(t, newRepo(t, false), in); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("budget overrun allows", func(t *testing.T) {
		savedActive, savedBudget := activeRun, budget
		release := make(chan struct{})
		t.Cleanup(func() { close(release); activeRun, budget = savedActive, savedBudget })
		activeRun = func() bool { <-release; return true }
		budget = 20 * time.Millisecond
		if code, msg := runCheck(t, newRepo(t, false), "flock /tmp/x true"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
}

// registerAgent registers a decoder that reads "agent:<step>" payloads, for
// the test's lifetime.
func registerAgent(t *testing.T) {
	t.Helper()
	saved := agentDecoders
	t.Cleanup(func() { agentDecoders = saved })
	agentDecoders = nil
	RegisterAgentDecoder("fake", func(p []byte) (string, bool) {
		s, ok := strings.CutPrefix(string(p), "agent:")
		first, _, _ := strings.Cut(s, "\n")
		return first, ok
	})
}

// newStepRepo is a repo whose run has a running agent step and a running
// command step.
func newStepRepo(t *testing.T) (string, *state.Store) {
	t.Helper()
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	rs := state.RunState{ID: "20261213-000000-t", Steps: map[string]*state.StepRecord{
		"task-1/implement": {ID: "task-1/implement", Kind: model.StepKindAgent, State: state.StepRunning, Attempt: 2},
		"task-1/test":      {ID: "task-1/test", Kind: model.StepKindCommand, State: state.StepRunning, Attempt: 1},
	}}
	st, err := state.NewRun(dir, &rs)
	if err != nil {
		t.Fatal(err)
	}
	return dir, st
}

func readFact(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDispatchFactWritten(t *testing.T) {
	registerAgent(t)
	dir, st := newStepRepo(t)
	if code, msg := runCheck(t, dir, "agent:task-1/implement\nrest of prompt"); code != 0 || msg != "" {
		t.Fatalf("code %d msg %q", code, msg)
	}
	m := readFact(t, st.DispatchPath("task-1/implement", 2))
	if m["harness"] != "fake" {
		t.Errorf("harness = %q", m["harness"])
	}
	if _, err := time.Parse(time.RFC3339, m["dispatched"]); err != nil {
		t.Errorf("dispatched %q: %v", m["dispatched"], err)
	}
	if left, _ := filepath.Glob(filepath.Join(st.Dir, "dispatch", ".dispatch-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestDispatchFactUnknownStepIgnored(t *testing.T) {
	registerAgent(t)
	dir, st := newStepRepo(t)
	for _, step := range []string{"nope/implement", "task-1/test", "Please do the thing", ""} {
		if code, _ := runCheck(t, dir, "agent:"+step); code != 0 {
			t.Errorf("%q: code %d", step, code)
		}
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "dispatch")); !os.IsNotExist(err) {
		t.Errorf("dispatch dir exists: %v", err)
	}
}

func TestDispatchFactNeverDenies(t *testing.T) {
	registerAgent(t)
	dir, _ := newStepRepo(t)
	// An agent call whose text would be refused as a shell call still passes.
	if code, msg := runCheck(t, dir, "agent:flock /tmp/x true"); code != 0 || msg != "" {
		t.Errorf("code %d msg %q", code, msg)
	}
	// Shell calls are unchanged.
	if code, msg := runCheck(t, dir, "flock /tmp/x true"); code != 2 || msg != wantMsg {
		t.Errorf("shell call: code %d msg %q", code, msg)
	}
}

func TestDispatchFactKeepsFirst(t *testing.T) {
	registerAgent(t)
	dir, st := newStepRepo(t)
	path := st.DispatchPath("task-1/implement", 2)
	if code, msg := runCheck(t, dir, "agent:task-1/implement"); code != 0 || msg != "" {
		t.Fatalf("first dispatch: code %d msg %q", code, msg)
	}
	first := readFact(t, path)
	first["dispatched"] = "2020-01-02T03:04:05Z"
	raw, _ := json.Marshal(first)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, msg := runCheck(t, dir, "agent:task-1/implement"); code != 0 || msg != "" {
		t.Fatalf("second dispatch: code %d msg %q", code, msg)
	}
	if got := readFact(t, path)["dispatched"]; got != "2020-01-02T03:04:05Z" {
		t.Errorf("dispatched = %q, want the first time kept", got)
	}
}

func TestDispatchFactNoRun(t *testing.T) {
	registerAgent(t)
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	if code, msg := runCheck(t, dir, "agent:task-1/implement"); code != 0 || msg != "" {
		t.Errorf("code %d msg %q", code, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, ".spindle")); !os.IsNotExist(err) {
		t.Errorf(".spindle created: %v", err)
	}
}

// A dispatch temp file a cut-short write left behind is swept by the next
// dispatch write; a fresh one, which may be a write in progress, stays.
func TestDispatchSweepsStaleTemps(t *testing.T) {
	registerAgent(t)
	dir, st := newStepRepo(t)
	path := st.DispatchPath("task-1/implement", 2)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(filepath.Dir(path), ".dispatch-stale")
	fresh := filepath.Join(filepath.Dir(path), ".dispatch-fresh")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	runCheck(t, dir, "agent:task-1/implement")
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale temp kept: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh temp removed: %v", err)
	}
}
