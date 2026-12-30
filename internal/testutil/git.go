// Package testutil holds helpers shared by test files. Only tests import it.
package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fallbackGitEnv supplies config isolation and a deterministic author and
// committer identity for GitEnv and for RunGit when the caller's environment
// leaves those variables unset, so test commands ignore host gitconfig (e.g.
// commit.gpgsign, core.hooksPath) and succeed on CI runners without ~/.gitconfig.
var fallbackGitEnv = []struct{ key, val string }{
	{"GIT_CONFIG_GLOBAL", os.DevNull},
	{"GIT_CONFIG_NOSYSTEM", "1"},
	{"GIT_AUTHOR_NAME", "t"},
	{"GIT_AUTHOR_EMAIL", "t@example.com"},
	{"GIT_COMMITTER_NAME", "t"},
	{"GIT_COMMITTER_EMAIL", "t@example.com"},
}

// GitEnv isolates git from the user's configuration and sets a fixed author
// and committer for the duration of the test.
func GitEnv(t *testing.T) {
	t.Helper()
	for _, kv := range fallbackGitEnv {
		t.Setenv(kv.key, kv.val)
	}
}

// RunGit runs git in dir, fails the test on error, and returns the trimmed
// combined output. Any unset GIT_CONFIG_GLOBAL, GIT_CONFIG_NOSYSTEM,
// GIT_AUTHOR_*, or GIT_COMMITTER_* variables receive default test values for
// the command without overriding explicit environment settings.
func RunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = runGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func runGitEnv() []string {
	var extra []string
	for _, kv := range fallbackGitEnv {
		if _, ok := os.LookupEnv(kv.key); !ok {
			extra = append(extra, kv.key+"="+kv.val)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	return append(os.Environ(), extra...)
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
