package stamp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
)

func gitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repo with a.txt, README.md and sub/b.md committed, and
// returns it with the snapshot tree of that clean state.
func newRepo(t *testing.T) (*gitx.Repo, string) {
	t.Helper()
	gitEnv(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, "a.txt"), "alpha\n")
	writeFile(t, filepath.Join(dir, "README.md"), "root readme\n")
	writeFile(t, filepath.Join(dir, "sub", "b.md"), "beta\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := gitx.Open(resolved)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r, tree
}

func TestStale(t *testing.T) {
	cases := []struct {
		name   string
		scope  []string
		change func(t *testing.T, root string)
		want   bool
	}{
		{
			name:   "unchanged tree is not stale",
			scope:  nil,
			change: func(t *testing.T, root string) {},
			want:   false,
		},
		{
			name:  "change outside scope is not stale",
			scope: []string{"a.txt"},
			change: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "sub", "b.md"), "changed\n")
			},
			want: false,
		},
		{
			name:  "change inside scope is stale",
			scope: []string{"a.txt"},
			change: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "a.txt"), "changed\n")
			},
			want: true,
		},
		{
			name:  "empty scope is the whole tree",
			scope: nil,
			change: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "sub", "b.md"), "changed\n")
			},
			want: true,
		},
		{
			name:  "deleted file inside scope is stale",
			scope: []string{"a.txt"},
			change: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, "a.txt")); err != nil {
					t.Fatal(err)
				}
			},
			want: true,
		},
		{
			name:  "glob scope goes stale when root README.md changes",
			scope: []string{"**/*.md"},
			change: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "README.md"), "changed\n")
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, base := newRepo(t)
			tc.change(t, r.Root)
			current, err := r.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got, err := Stale(context.Background(), r, Stamp{Tree: base, Scope: tc.scope}, current)
			if err != nil {
				t.Fatalf("Stale: %v", err)
			}
			if got != tc.want {
				t.Errorf("Stale = %v, want %v", got, tc.want)
			}
		})
	}
}
