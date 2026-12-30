package shellcheck

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

// bindOwner points runbind.BindDir at a temp dir and makes a live process the
// owner for this test.
func bindOwner(t *testing.T) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "owners")
	old := runbind.BindDir
	runbind.BindDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { runbind.BindDir = old })
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	start := jobs.ProcStart(cmd.Process.Pid)
	if start == "" {
		t.Skip("no process start token on this platform")
	}
	t.Setenv("SPINDLE_OWNER", fmt.Sprintf("%d:%s", cmd.Process.Pid, start))
}

// boundRun makes a checkout with a run and binds it to the owner.
func boundRun(t *testing.T, finished bool) {
	t.Helper()
	testutil.GitEnv(t)
	root := t.TempDir()
	testutil.RunGit(t, root, "init", "-q")
	rs := state.RunState{ID: "20261213-000000-b", Mode: "run", Created: time.Now()}
	s, err := state.NewRun(root, &rs)
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(root, ".spindle", "runs", filepath.Base(s.Dir))
	if err := runbind.Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	if finished {
		now := time.Now()
		if err := s.Update(func(rs *state.RunState) error { rs.Finished = &now; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func plainRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	return dir
}

func TestCheckShellBoundRun(t *testing.T) {
	savedBudget := budget
	budget = 10 * time.Second
	t.Cleanup(func() { budget = savedBudget })

	t.Run("flock from another checkout is denied", func(t *testing.T) {
		bindOwner(t)
		boundRun(t, false)
		if code, msg := runCheck(t, plainRepo(t), "flock /tmp/x true"); code != 2 || msg != wantMsg {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("finished bound run allows", func(t *testing.T) {
		bindOwner(t)
		boundRun(t, true)
		if code, msg := runCheck(t, plainRepo(t), "flock /tmp/x true"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
	t.Run("no binding allows", func(t *testing.T) {
		bindOwner(t)
		if code, msg := runCheck(t, plainRepo(t), "flock /tmp/x true"); code != 0 || msg != "" {
			t.Errorf("code %d msg %q", code, msg)
		}
	})
}
