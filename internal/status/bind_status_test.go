package status

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

// useBindDir points runbind.BindDir at a fresh temp dir for the test.
func useBindDir(t *testing.T) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "owners")
	old := runbind.BindDir
	runbind.BindDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { runbind.BindDir = old })
}

// startOwner makes a live process the owner for this test.
func startOwner(t *testing.T) {
	t.Helper()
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

// newCheckout makes a git checkout with a run dir for runID and returns the
// resolved root and the run dir.
func newCheckout(t *testing.T, runID string) (root, runDir string) {
	t.Helper()
	testutil.GitEnv(t)
	root = t.TempDir()
	testutil.RunGit(t, root, "init", "-q")
	s, err := state.NewRun(root, &state.RunState{ID: runID, Mode: "run", Created: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, ".spindle", "runs", filepath.Base(s.Dir))
}

// plainCheckout makes a git checkout with no run and returns its resolved root.
func plainCheckout(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	root := t.TempDir()
	testutil.RunGit(t, root, "init", "-q")
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestStatusFromOtherCheckoutShowsBoundRun(t *testing.T) {
	useBindDir(t)
	startOwner(t)
	root, runDir := newCheckout(t, "r1")
	if err := Write(root, Snapshot{Schema: Schema, Run: "r1", Active: true, Phase: "gates"}); err != nil {
		t.Fatal(err)
	}
	if err := runbind.Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	other := plainCheckout(t)
	t.Chdir(other)
	got, ok := FindRoot(other)
	if !ok || got != root {
		t.Fatalf("FindRoot from other checkout = %q, %v; want %q, true", got, ok, root)
	}
	snap, err := Read(got)
	if err != nil || snap == nil || snap.Run != "r1" {
		t.Fatalf("Read bound root = %+v, %v; want run r1", snap, err)
	}
}

func TestStatusNoRunListsOtherWorktree(t *testing.T) {
	useBindDir(t)
	main := plainCheckout(t)
	testutil.RunGit(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, main, "worktree", "add", "-q", "--detach", wt)
	wt, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(wt, Snapshot{Schema: Schema, Run: "r2", Active: true, Phase: "gates"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(main)
	var out, errb bytes.Buffer
	if code := StatusCommand().Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("status exit %d: %s", code, errb.String())
	}
	want := fmt.Sprintf("run r2 is active in %s (gates): cd %s", wt, wt)
	if !strings.Contains(out.String(), want) {
		t.Errorf("status output = %q; want a line %q", out.String(), want)
	}
	var line bytes.Buffer
	StatusCommand().Run(context.Background(), []string{"--line"}, &line, &errb)
	if strings.Contains(line.String(), "cd ") {
		t.Errorf("--line printed the other worktree: %q", line.String())
	}
}

func TestStatusFinishedRunListsOtherWorktree(t *testing.T) {
	useBindDir(t)
	main := plainCheckout(t)
	testutil.RunGit(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, main, "worktree", "add", "-q", "--detach", wt)
	wt, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(main, Snapshot{Schema: Schema, Run: "old", Active: false, Phase: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := Write(wt, Snapshot{Schema: Schema, Run: "r2", Active: true, Phase: "gates"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(main)
	var out, errb bytes.Buffer
	if code := StatusCommand().Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("status exit %d: %s", code, errb.String())
	}
	want := fmt.Sprintf("run r2 is active in %s (gates): cd %s", wt, wt)
	if !strings.Contains(out.String(), want) {
		t.Errorf("finished-run status output = %q; want a line %q", out.String(), want)
	}
}

func TestStatusLineNoBindingUnchanged(t *testing.T) {
	useBindDir(t)
	root := plainCheckout(t)
	snap := Snapshot{Schema: Schema, Run: "r1", Active: true, Phase: "gates", Running: []string{}, Next: []string{}}
	if err := Write(root, snap); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	// Pin the clock: the spinner frame is derived from it, and both renders
	// below must see the same frame.
	savedClock := clock
	clock = func() time.Time { return time.Unix(6, 0) }
	t.Cleanup(func() { clock = savedClock })
	env := LineEnvFor(os.LookupEnv, false)
	env.Color = false
	want := RenderLine(&snap, env)
	var out, errb bytes.Buffer
	if code := StatusCommand().Run(context.Background(), []string{"--line", "--color=never"}, &out, &errb); code != 0 {
		t.Fatalf("status --line exit %d: %s", code, errb.String())
	}
	if got := strings.TrimSuffix(out.String(), "\n"); got != want {
		t.Errorf("--line with no binding = %q; want %q", got, want)
	}
}
