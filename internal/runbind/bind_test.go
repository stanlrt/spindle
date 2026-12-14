package runbind

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

// useBindDir points BindDir at a fresh temp dir for the test.
func useBindDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "owners")
	old := BindDir
	BindDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { BindDir = old })
	return dir
}

// startOwner starts a process and makes it the owner for this test. It
// returns the owner's pid and start token.
func startOwner(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	pid := cmd.Process.Pid
	start := jobs.ProcStart(pid)
	if start == "" {
		t.Skip("no process start token on this platform")
	}
	t.Setenv("SPINDLE_OWNER", fmt.Sprintf("%d:%s", pid, start))
	return pid, start
}

// newRepo makes a git checkout with one run, current; it returns the root and run dir.
func newRepo(t *testing.T, runID string) (root, runDir string) {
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

func finish(t *testing.T, runDir string) {
	t.Helper()
	err := (&state.Store{Dir: runDir}).Update(func(rs *state.RunState) error {
		now := time.Now()
		rs.Finished = &now
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bindingFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestFindFromOtherCwd(t *testing.T) {
	useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	got, ok, err := Find(other)
	if err != nil || !ok || got != root {
		t.Fatalf("Find = %q, %v, %v; want %q, true, nil", got, ok, err, root)
	}
}

func TestFindPrefersCwdRun(t *testing.T) {
	useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	second, _ := newRepo(t, "r2")
	got, ok, err := Find(second)
	if err != nil || !ok || got != second {
		t.Fatalf("Find = %q, %v, %v; want %q, true, nil", got, ok, err, second)
	}
}

func TestFindIgnoresDeadOwner(t *testing.T) {
	dir := useBindDir(t)
	root, runDir := newRepo(t, "r1")
	// A pid that ran and is gone.
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%d-12345", cmd.Process.Pid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf(`{"root":%q,"run_dir":%q}`, root, runDir)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	startOwner(t) // a live owner with no binding of its own
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, err := Find(other); ok || err != nil {
		t.Fatalf("Find = %v, %v; want false, nil", ok, err)
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("dead binding kept: %v", got)
	}
}

func TestFindIgnoresReusedPid(t *testing.T) {
	dir := useBindDir(t)
	root, runDir := newRepo(t, "r1")
	pid, _ := startOwner(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%d-not-the-start-token", pid)
	content := fmt.Sprintf(`{"root":%q,"run_dir":%q}`, root, runDir)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, _ := Find(other); ok {
		t.Fatal("binding with a stale start token was used")
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("stale binding kept: %v", got)
	}
}

func TestFindIgnoresFinishedRun(t *testing.T) {
	dir := useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	finish(t, runDir)
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, err := Find(other); ok || err != nil {
		t.Fatalf("Find = %v, %v; want false, nil", ok, err)
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("invalid binding kept: %v", got)
	}
}

func TestFindIgnoresRemovedWorktree(t *testing.T) {
	dir := useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, err := Find(other); ok || err != nil {
		t.Fatalf("Find = %v, %v; want false, nil", ok, err)
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("invalid binding kept: %v", got)
	}
}

func TestFindHostDirMissing(t *testing.T) {
	dir := useBindDir(t)
	startOwner(t)
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, err := Find(other); ok || err != nil {
		t.Fatalf("Find = %v, %v; want false, nil", ok, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Find created the bind dir: %v", err)
	}
}

func TestUnbind(t *testing.T) {
	dir := useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	if len(bindingFiles(t, dir)) != 1 {
		t.Fatalf("Bind wrote %v", bindingFiles(t, dir))
	}
	if err := Unbind(filepath.Join(t.TempDir(), "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if len(bindingFiles(t, dir)) != 1 {
		t.Fatal("Unbind of another run removed the binding")
	}
	if err := Unbind(runDir); err != nil {
		t.Fatal(err)
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("binding kept: %v", got)
	}
}

func TestBindWithoutOwner(t *testing.T) {
	dir := useBindDir(t)
	prev := owner
	owner = func() (int, string) { return 0, "" }
	t.Cleanup(func() { owner = prev })
	if err := Bind("/r", "/r/.spindle/runs/x"); err != nil {
		t.Fatal(err)
	}
	if got := bindingFiles(t, dir); len(got) != 0 {
		t.Fatalf("bound without owner: %v", got)
	}
}

func TestConcurrentBindAndFind(t *testing.T) {
	useBindDir(t)
	startOwner(t)
	root, runDir := newRepo(t, "r1")
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	done := make(chan error, 2)
	go func() {
		for range 50 {
			if err := Bind(root, runDir); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	go func() {
		for range 50 {
			if _, _, err := Find(other); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, err := Find(other); err != nil || !ok || got != root {
		t.Fatalf("Find = %q, %v, %v after the race", got, ok, err)
	}
}

func TestNoBindingInTestBinary(t *testing.T) {
	startOwner(t)
	dir, err := BindDir()
	if err != nil || dir != "" {
		t.Fatalf("default BindDir = %q, %v; want empty", dir, err)
	}
	root, runDir := newRepo(t, "r1")
	if err := Bind(root, runDir); err != nil {
		t.Fatal(err)
	}
	if err := Unbind(runDir); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	if _, ok, err := Find(other); ok || err != nil {
		t.Fatalf("Find = %v, %v; want false, nil", ok, err)
	}
}

func TestCheckOwnersDirTightensMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permission bits")
	}
	dir := filepath.Join(t.TempDir(), "owners")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkOwnersDir(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("mode = %o, want 700", got)
	}
}

func TestCheckOwnersDirRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix symlink semantics")
	}
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "owners")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	err := checkOwnersDir(link)
	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("err = %v, want not-a-directory", err)
	}
}
