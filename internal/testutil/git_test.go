package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoHelpers(t *testing.T) {
	repo := NewRepo(t)
	if got := RunGit(t, repo, "rev-parse", "--show-toplevel"); got != repo {
		t.Errorf("NewRepo = %s, git reports %s", repo, got)
	}
	WriteFile(t, filepath.Join(repo, "a", "b", "f.txt"), "one\n")
	CommitAll(t, repo, "first")
	if got := RunGit(t, repo, "log", "--format=%s", "main"); got != "first" {
		t.Errorf("log of main = %q, want the one commit", got)
	}
	if got := RunGit(t, repo, "show", "HEAD:a/b/f.txt"); got != "one" {
		t.Errorf("committed content = %q, want %q", got, "one")
	}
	if got := RunGit(t, repo, "status", "--porcelain"); got != "" {
		t.Errorf("CommitAll left changes: %s", got)
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	// Register restoration with t.Setenv (restores prior value or unsets if absent),
	// then actually remove the variable from the environment.
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("os.Unsetenv(%q): %v", key, err)
	}
}

func TestRunGitFallbackIdentity(t *testing.T) {
	t.Run("unset identity uses fallback", func(t *testing.T) {
		for _, kv := range fallbackGitEnv {
			unsetEnv(t, kv.key)
		}
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

		dir := t.TempDir()
		RunGit(t, dir, "init", "-q", "-b", "main")
		WriteFile(t, filepath.Join(dir, "f.txt"), "hello\n")
		RunGit(t, dir, "add", "-A")
		RunGit(t, dir, "commit", "-q", "-m", "fallback commit")

		got := RunGit(t, dir, "log", "-1", "--format=%an <%ae> / %cn <%ce>")
		want := "t <t@example.com> / t <t@example.com>"
		if got != want {
			t.Errorf("commit identity = %q, want %q", got, want)
		}
	})

	t.Run("explicit env overrides fallback", func(t *testing.T) {
		for _, kv := range fallbackGitEnv {
			unsetEnv(t, kv.key)
		}
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		t.Setenv("GIT_AUTHOR_NAME", "Alice")
		t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.org")

		dir := t.TempDir()
		RunGit(t, dir, "init", "-q", "-b", "main")
		WriteFile(t, filepath.Join(dir, "f.txt"), "hello\n")
		RunGit(t, dir, "add", "-A")
		RunGit(t, dir, "commit", "-q", "-m", "explicit author")

		got := RunGit(t, dir, "log", "-1", "--format=%an <%ae> / %cn <%ce>")
		want := "Alice <alice@example.org> / t <t@example.com>"
		if got != want {
			t.Errorf("commit identity = %q, want %q", got, want)
		}
	})

	t.Run("all fallback vars set returns nil env", func(t *testing.T) {
		GitEnv(t)
		if env := runGitEnv(); env != nil {
			t.Errorf("runGitEnv() = non-nil (%d entries), want nil when all fallback vars are set", len(env))
		}
	})

	t.Run("explicit empty value is preserved without duplicate", func(t *testing.T) {
		GitEnv(t)
		t.Setenv("GIT_AUTHOR_NAME", "")
		if env := runGitEnv(); env != nil {
			t.Errorf("runGitEnv() = non-nil, want nil when GIT_AUTHOR_NAME is explicitly empty and other vars are set")
		}

		// Also verify no duplicate GIT_AUTHOR_NAME is appended when another var triggers fallback.
		unsetEnv(t, "GIT_COMMITTER_NAME")
		env := runGitEnv()
		if env == nil {
			t.Fatal("runGitEnv() = nil, want non-nil when GIT_COMMITTER_NAME is unset")
		}
		var matches []string
		for _, entry := range env {
			if strings.HasPrefix(entry, "GIT_AUTHOR_NAME=") {
				matches = append(matches, entry)
			}
		}
		if len(matches) != 1 || matches[0] != "GIT_AUTHOR_NAME=" {
			t.Errorf("GIT_AUTHOR_NAME entries = %q, want [\"GIT_AUTHOR_NAME=\"]", matches)
		}
	})

	t.Run("host gitconfig gpgsign is ignored when GIT_CONFIG_GLOBAL is unset", func(t *testing.T) {
		for _, kv := range fallbackGitEnv {
			unsetEnv(t, kv.key)
		}
		home := t.TempDir()
		t.Setenv("HOME", home)
		WriteFile(t, filepath.Join(home, ".gitconfig"), "[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /bin/false\n")

		dir := t.TempDir()
		RunGit(t, dir, "init", "-q", "-b", "main")
		WriteFile(t, filepath.Join(dir, "f.txt"), "hello\n")
		RunGit(t, dir, "add", "-A")
		RunGit(t, dir, "commit", "-q", "-m", "unsigned commit")

		if got := RunGit(t, dir, "log", "-1", "--format=%s"); got != "unsigned commit" {
			t.Errorf("commit subject = %q, want %q", got, "unsigned commit")
		}
	})
}
