package gitx

import (
	"context"
	"testing"

	"github.com/stanlrt/spindle/internal/testutil"
)

// gitIn runs git in dir and fails the test on error.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	testutil.RunGit(t, dir, args...)
}

func TestDefaultBranch(t *testing.T) {
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ctx := context.Background()

	t.Run("no remote, no remote HEAD", func(t *testing.T) {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "trunk")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := r.DefaultBranch(ctx); ok {
			t.Errorf("DefaultBranch = %q, want not ok", name)
		}
	})

	t.Run("init.defaultBranch is not the trunk", func(t *testing.T) {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "trunk")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		gitIn(t, dir, "config", "init.defaultBranch", "develop")
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := r.DefaultBranch(ctx); ok {
			t.Errorf("DefaultBranch = %q, want not ok", name)
		}
		if name, ok := r.InitDefaultBranch(ctx); !ok || name != "develop" {
			t.Errorf("InitDefaultBranch = %q, %v; want develop, true", name, ok)
		}
	})

	t.Run("origin HEAD names the trunk", func(t *testing.T) {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "trunk")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		gitIn(t, dir, "update-ref", "refs/remotes/origin/stable", "HEAD")
		gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/stable")
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := r.DefaultBranch(ctx); !ok || name != "stable" {
			t.Errorf("DefaultBranch = %q, %v; want stable, true", name, ok)
		}
	})

	t.Run("only remote is not origin", func(t *testing.T) {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "main")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		gitIn(t, dir, "remote", "add", "up", "/nonexistent")
		gitIn(t, dir, "update-ref", "refs/remotes/up/trunk", "HEAD")
		gitIn(t, dir, "symbolic-ref", "refs/remotes/up/HEAD", "refs/remotes/up/trunk")
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := r.DefaultBranch(ctx); !ok || name != "trunk" {
			t.Errorf("DefaultBranch = %q, %v; want trunk, true", name, ok)
		}
	})

	t.Run("upstream remote name contains a slash", func(t *testing.T) {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "main")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		gitIn(t, dir, "remote", "add", "team/up", "/nonexistent")
		gitIn(t, dir, "remote", "add", "origin", "/nonexistent")
		gitIn(t, dir, "config", "branch.main.remote", "team/up")
		gitIn(t, dir, "update-ref", "refs/remotes/team/up/trunk", "HEAD")
		gitIn(t, dir, "symbolic-ref", "refs/remotes/team/up/HEAD", "refs/remotes/team/up/trunk")
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := r.DefaultBranch(ctx); !ok || name != "trunk" {
			t.Errorf("DefaultBranch = %q, %v; want trunk, true", name, ok)
		}
	})
}

// Git shortens refs/remotes/origin/main to "remotes/origin/main" when a local
// branch is called "origin/main".
func TestRemoteHeadBesideLookalikeBranch(t *testing.T) {
	testutil.GitEnv(t)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "work")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/release/2", "HEAD")
	gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/release/2")
	gitIn(t, dir, "branch", "origin/release/2")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := r.RemoteHead(context.Background(), "origin"); !ok || name != "release/2" {
		t.Errorf("RemoteHead = %q, %v; want release/2, true", name, ok)
	}
}
