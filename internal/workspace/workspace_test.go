package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
)

// newRepo returns a non-bare repo with one commit.
func newRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	testutil.RunGit(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestEnsureWritesGitignore(t *testing.T) {
	root := t.TempDir()
	dir, err := Ensure(root)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(dir) {
		t.Errorf("Ensure returned non-absolute %q", dir)
	}
	if filepath.Base(dir) != Dir {
		t.Errorf("Ensure dir = %q, want base %q", dir, Dir)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "*\n" {
		t.Errorf(".gitignore = %q, want %q", b, "*\n")
	}
	// rewritten on every call
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, ".gitignore"))
	if string(b) != "*\n" {
		t.Errorf("Ensure did not rewrite .gitignore, got %q", b)
	}
}

func TestScratchCreatesDirUnderWorkspace(t *testing.T) {
	root := t.TempDir()
	scratch, err := Scratch(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, Dir, "scratch")
	if scratch != want {
		t.Errorf("Scratch = %q, want %q", scratch, want)
	}
	if fi, err := os.Stat(scratch); err != nil || !fi.IsDir() {
		t.Errorf("scratch dir not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, Dir, ".gitignore")); err != nil {
		t.Errorf("Scratch did not Ensure the workspace: %v", err)
	}
}

func TestCurrentRunDir(t *testing.T) {
	root := t.TempDir()

	dir, ok, err := CurrentRunDir(root)
	if err != nil || ok || dir != "" {
		t.Errorf("missing current file: dir=%q ok=%v err=%v, want \"\" false nil", dir, ok, err)
	}

	if _, err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, Dir, CurrentFile), []byte("20261213-000000-x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, ok, err = CurrentRunDir(root)
	if err != nil || !ok {
		t.Fatalf("CurrentRunDir: ok=%v err=%v", ok, err)
	}
	want := filepath.Join(root, Dir, "runs", "20261213-000000-x")
	if dir != want {
		t.Errorf("CurrentRunDir = %q, want %q", dir, want)
	}
}

func TestCurrentRunDirRejectsBadID(t *testing.T) {
	tests := []struct {
		name, content string
	}{
		{"empty", "\n"},
		{"dot", "."},
		{"dotdot", ".."},
		{"parent escape", "../../x"},
		{"nested", "a/b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if _, err := Ensure(root); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, Dir, CurrentFile), []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if dir, ok, err := CurrentRunDir(root); err == nil {
				t.Errorf("content %q: want error, got dir=%q ok=%v", tt.content, dir, ok)
			}
		})
	}
}

func TestHistoryDirFromLinkedWorktreeResolvesToMain(t *testing.T) {
	main := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, main, "worktree", "add", "-q", "-b", "side", wt)
	wt, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}

	got, err := HistoryDir(wt)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(main, Dir, "history")
	if got != want {
		t.Errorf("HistoryDir(worktree) = %q, want %q", got, want)
	}
	if fi, err := os.Stat(got); err != nil || !fi.IsDir() {
		t.Errorf("history dir not created in main checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, Dir)); !os.IsNotExist(err) {
		t.Errorf("worktree got its own %s dir: %v", Dir, err)
	}
}

func TestHistoryDirFromMainCheckout(t *testing.T) {
	main := newRepo(t)
	got, err := HistoryDir(main)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(main, Dir, "history"); got != want {
		t.Errorf("HistoryDir = %q, want %q", got, want)
	}
}

func TestHistoryPathCreatesNothingHistoryDirCreates(t *testing.T) {
	main := newRepo(t)
	want := filepath.Join(main, Dir, "history")

	got, err := HistoryPath(main)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("HistoryPath = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(main, Dir)); !os.IsNotExist(err) {
		t.Errorf("HistoryPath created %s (err=%v)", Dir, err)
	}

	dir, err := HistoryDir(main)
	if err != nil {
		t.Fatal(err)
	}
	if dir != want {
		t.Errorf("HistoryDir = %q, want %q", dir, want)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("HistoryDir did not create history dir: %v", err)
	}
}

func TestHistoryDirEnsuresWorkspaceGitignoreInMain(t *testing.T) {
	main := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, main, "worktree", "add", "-q", "-b", "side", wt)
	wt, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{main, wt} {
		if _, err := HistoryDir(from); err != nil {
			t.Fatalf("HistoryDir(%s): %v", from, err)
		}
		if _, err := os.Stat(filepath.Join(main, Dir, ".gitignore")); err != nil {
			t.Errorf("HistoryDir(%s) did not Ensure main .gitignore: %v", from, err)
		}
	}
	if _, err := os.Stat(filepath.Join(wt, Dir)); !os.IsNotExist(err) {
		t.Errorf("worktree got its own %s dir: %v", Dir, err)
	}
	status := testutil.RunGit(t, main, "status", "--porcelain")
	for _, line := range strings.Split(status, "\n") {
		if strings.Contains(line, Dir) {
			t.Errorf("git status in main shows %q", line)
		}
	}
}

func TestHistoryPathBareRepoIsError(t *testing.T) {
	testutil.GitEnv(t)
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "-q", "--bare")
	if _, err := HistoryPath(bare); err == nil {
		t.Errorf("HistoryPath(bare) = nil error, want error")
	}
}

func TestHistoryDirBareRepoIsError(t *testing.T) {
	testutil.GitEnv(t)
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "-q", "--bare")
	if _, err := HistoryDir(bare); err == nil {
		t.Errorf("HistoryDir(bare) = nil error, want error")
	}
}

func TestStatusFileCreatesNothing(t *testing.T) {
	root := t.TempDir()
	got := StatusFile(root)
	if want := filepath.Join(root, Dir, "status.json"); got != want {
		t.Errorf("StatusFile = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(root, Dir)); !os.IsNotExist(err) {
		t.Errorf("StatusFile created the workspace: %v", err)
	}
}

func TestQuestionLogUnderScratch(t *testing.T) {
	root := t.TempDir()
	got, err := QuestionLog(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, Dir, "scratch", "questions.jsonl")
	if got != want {
		t.Errorf("QuestionLog = %q, want %q", got, want)
	}
	if fi, err := os.Stat(filepath.Join(root, Dir, "scratch")); err != nil || !fi.IsDir() {
		t.Errorf("scratch not created: %v", err)
	}
}

func TestEnsureSteadyStateWritesNothing(t *testing.T) {
	root := t.TempDir()
	dir, err := Ensure(root)
	if err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(dir, ".gitignore")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(gi, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(gi)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(old) {
		t.Errorf(".gitignore rewritten: mtime %v, want %v", fi.ModTime(), old)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temp file left: %s", e.Name())
		}
	}
}

func TestEnsureRepairsWrongGitignore(t *testing.T) {
	root := t.TempDir()
	dir, err := Ensure(root)
	if err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(dir, ".gitignore")
	if err := os.WriteFile(gi, []byte("junk\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(gi); string(b) != "*\n" {
		t.Errorf(".gitignore = %q", b)
	}
}

func TestHistoryPathFromWorktreeOfBareRepo(t *testing.T) {
	testutil.GitEnv(t)
	src := newRepo(t)
	bare := filepath.Join(t.TempDir(), "r.git")
	testutil.RunGit(t, src, "clone", "-q", "--bare", src, bare)
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, bare, "worktree", "add", "-q", wt, "HEAD")
	got, err := HistoryPath(wt)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(bare)
	gotDir, _ := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(got)))
	if gotDir != want || filepath.Base(got) != "history" {
		t.Errorf("HistoryPath = %q, want under %q", got, want)
	}
}

func TestHistoryPathInSubmoduleStaysInWorkTree(t *testing.T) {
	testutil.GitEnv(t)
	sub := newRepo(t)
	super := newRepo(t)
	testutil.RunGit(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "mod")
	got, err := HistoryPath(filepath.Join(super, "mod"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(super, "mod", Dir, "history")
	if g, _ := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(got))); g != filepath.Join(super, "mod") || filepath.Base(got) != "history" {
		t.Errorf("HistoryPath = %q, want %q (not inside .git)", got, want)
	}
}
