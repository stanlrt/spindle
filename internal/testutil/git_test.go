package testutil

import (
	"path/filepath"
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
