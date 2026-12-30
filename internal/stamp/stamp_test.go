package stamp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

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
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, "a.txt"), "alpha\n")
	writeFile(t, filepath.Join(dir, "README.md"), "root readme\n")
	writeFile(t, filepath.Join(dir, "sub", "b.md"), "beta\n")
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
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
