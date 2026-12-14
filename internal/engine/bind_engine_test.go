package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
)

// bindEnv points runbind.BindDir at a temp dir and makes a live process the
// owner for this test. It returns the bind dir.
func bindEnv(t *testing.T) string {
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
	return dir
}

// bindings returns the run dirs the binding files in dir point at.
func bindings(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var b struct {
			RunDir string `json:"run_dir"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatalf("binding %s: %v", e.Name(), err)
		}
		out = append(out, b.RunDir)
	}
	return out
}

// startIn runs `spindle start <quick plan> --quick` from e.root.
func startIn(t *testing.T, e *env, extra ...string) *state.Store {
	t.Helper()
	plan := e.quickPlan()
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	args := append([]string{plan, "--quick"}, extra...)
	if code := StartCommand().Run(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("start: %d %q %q", code, out.String(), errb.String())
	}
	st, err := state.Active(e.root)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestBindEngineStartBinds(t *testing.T) {
	dir := bindEnv(t)
	a := newEnv(t)
	st := startIn(t, a)
	if got := bindings(t, dir); len(got) != 1 || got[0] != st.Dir {
		t.Fatalf("bindings %v, want [%s]", got, st.Dir)
	}
}

func TestBindEngineCheckFromOtherCheckout(t *testing.T) {
	bindEnv(t)
	a := newEnv(t)
	startIn(t, a)
	b := newEnv(t)
	t.Chdir(b.root)
	var out, errb bytes.Buffer
	if code := CheckCommand().Run(context.Background(), nil, &out, &errb); code != 2 || !strings.Contains(out.String(), "size-check\n") {
		t.Fatalf("check from second checkout: %d %q %q", code, out.String(), errb.String())
	}
	// Without the owner the second checkout has no run. The bind dir stays
	// the bindEnv one: the binding there belongs to the fake owner bindEnv
	// set. With SPINDLE_OWNER cleared, jobs.Owner() resolves to the session
	// owner or to none, and neither has a binding in this dir, so check
	// finds no run and exits 0 whatever the host's session owner is.
	t.Setenv("SPINDLE_OWNER", "")
	out.Reset()
	errb.Reset()
	if code := CheckCommand().Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("check with no binding: %d %q %q", code, out.String(), errb.String())
	}
}

func TestBindEngineFinishUnbinds(t *testing.T) {
	dir := bindEnv(t)
	a := newEnv(t)
	old := startIn(t, a)
	// start --new abandons the bound run and binds the new one.
	cur := startIn(t, a, "--new")
	if cur.Dir == old.Dir {
		t.Fatal("start --new kept the run dir")
	}
	if got := bindings(t, dir); len(got) != 1 || got[0] != cur.Dir {
		t.Fatalf("after start --new: bindings %v, want [%s]", got, cur.Dir)
	}
	if err := abandon(context.Background(), a.root, a.opts()); err != nil {
		t.Fatal(err)
	}
	if got := bindings(t, dir); len(got) != 0 {
		t.Fatalf("after finish: bindings %v, want none", got)
	}
}

func TestBindEngineStartAndNewIgnoreBinding(t *testing.T) {
	dir := bindEnv(t)
	a := newEnv(t)
	sa := startIn(t, a)
	b := newEnv(t)
	sb := startIn(t, b)
	if !strings.HasPrefix(sb.Dir, b.root+string(filepath.Separator)) {
		t.Fatalf("start from second checkout made %s, want under %s", sb.Dir, b.root)
	}
	if cur, err := state.Active(a.root); err != nil || cur.Dir != sa.Dir {
		t.Fatalf("first run: %v %v", cur, err)
	}
	if got := bindings(t, dir); len(got) != 1 || got[0] != sb.Dir {
		t.Fatalf("bindings %v, want [%s]", got, sb.Dir)
	}

	// new from a third checkout, bound to b's run, stays in the third.
	c := newEnv(t)
	t.Chdir(c.root)
	var out, errb bytes.Buffer
	if code := NewCommand().Run(context.Background(), []string{"feat", "other"}, &out, &errb); code != 0 {
		t.Fatalf("new: %d %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "spec: "+c.root+string(filepath.Separator)) {
		t.Fatalf("new printed %q, want paths under %s", out.String(), c.root)
	}
}
