package shellcheck

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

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
