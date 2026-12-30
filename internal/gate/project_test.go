package gate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// project is a clone of a remote whose trunk holds the files of a folder.
type project struct {
	t      *testing.T
	dir    string
	trunk  *trunk.Trunk
	commit string
}

// newProject puts the content of the folder src on the trunk of a new remote.
func newProject(t *testing.T, src string) *project {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	temp := t.TempDir()
	seed, remote, dir := filepath.Join(temp, "seed"), filepath.Join(temp, "remote.git"), filepath.Join(temp, "clone")
	if err := os.CopyFS(seed, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, seed, "init", "-q", "-b", "main")
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, temp, "clone", "-q", "--bare", seed, remote)
	testutil.RunGit(t, temp, "clone", "-q", remote, dir)
	repo, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := trunk.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return &project{t: t, dir: repo.Root, trunk: tr, commit: testutil.RunGit(t, dir, "rev-parse", "HEAD")}
}

// smallProject is a project with the given files.
func smallProject(t *testing.T, files map[string]string) *project {
	t.Helper()
	src := t.TempDir()
	for name, data := range files {
		write(t, filepath.Join(src, name), data)
	}
	return newProject(t, src)
}

func write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (p *project) checkout() Checkout { return Checkout{Dir: p.dir, Commit: p.commit} }

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
