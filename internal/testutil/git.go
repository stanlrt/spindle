// Package testutil holds helpers shared by test files. Only tests import it.
package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GitEnv isolates git from the user's configuration and sets a fixed author
// and committer for the duration of the test.
func GitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

// RunGit runs git in dir, fails the test on error, and returns the trimmed
// combined output.
func RunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// NewRepo isolates git with GitEnv, makes an empty repository on branch main
// and returns its physical path, as git reports it. The repository is one
// level below its temporary directory, so a test may write files beside it.
func NewRepo(t *testing.T) string {
	t.Helper()
	GitEnv(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	RunGit(t, repo, "init", "-q", "-b", "main")
	return repo
}

// WriteFile writes content to path and makes the missing directories above it.
func WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// CommitAll commits every change in repo, untracked files included.
func CommitAll(t *testing.T, repo, msg string) {
	t.Helper()
	RunGit(t, repo, "add", "-A")
	RunGit(t, repo, "commit", "-q", "-m", msg)
}
