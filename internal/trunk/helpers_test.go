package trunk

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

var day = time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)

// server is a bare repository that plays the remote.
type server struct {
	t   *testing.T
	dir string
}

// newServer makes a remote. The name of its trunk has a slash, which code that
// splits refs gets wrong.
func newServer(t *testing.T) *server {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	s := &server{t: t, dir: filepath.Join(t.TempDir(), "remote.git")}
	testutil.RunGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "release/2", s.dir)
	seed := t.TempDir()
	testutil.RunGit(t, seed, "init", "-q", "-b", "release/2")
	write(t, seed, "app.txt", "one\ntwo\nthree\n")
	write(t, seed, "other.txt", "other\n")
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", s.dir, "release/2")
	return s
}

func (s *server) git(args ...string) string {
	s.t.Helper()
	return testutil.RunGit(s.t, s.dir, args...)
}

func (s *server) tip() string { s.t.Helper(); return s.git("rev-parse", "release/2") }

// files lists the files of trunk on the server.
func (s *server) files() []string {
	s.t.Helper()
	return splitNUL([]byte(s.git("ls-tree", "-r", "-z", "--name-only", "release/2")))
}

// hook makes the server refuse pushes for which the shell condition holds. It
// sees the full name of the ref as $1.
func (s *server) hook(condition string) {
	s.t.Helper()
	script := "#!/bin/sh\nif " + condition + "; then echo 'protected by the rules' >&2; exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(s.dir, "hooks", "update"), []byte(script), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

// clone is a clone of the server with its trunk.
type clone struct {
	*Trunk
	t   *testing.T
	dir string
}

func (s *server) clone() *clone {
	s.t.Helper()
	dir := filepath.Join(s.t.TempDir(), "clone")
	testutil.RunGit(s.t, s.t.TempDir(), "clone", "-q", s.dir, dir)
	return s.open(dir)
}

func (s *server) open(dir string) *clone {
	s.t.Helper()
	repo, err := gitx.Open(dir)
	if err != nil {
		s.t.Fatal(err)
	}
	tr, err := Open(context.Background(), repo)
	if err != nil {
		s.t.Fatal(err)
	}
	return &clone{Trunk: tr, t: s.t, dir: repo.Root}
}

func (c *clone) git(args ...string) string {
	c.t.Helper()
	return testutil.RunGit(c.t, c.dir, args...)
}

// builder commits files on the builder branch of a task, which starts from the
// newest trunk, and returns the commit. The checkout of the clone stays as it
// is.
func (c *clone) builder(id string, files map[string]string, remove ...string) string {
	c.t.Helper()
	c.git("fetch", "-q")
	wt := filepath.Join(c.t.TempDir(), "wt")
	c.git("worktree", "add", "-q", "-b", BuilderBranch(id), wt, "origin/release/2")
	for name, data := range files {
		write(c.t, wt, name, data)
	}
	for _, name := range remove {
		if err := os.RemoveAll(filepath.Join(wt, name)); err != nil {
			c.t.Fatal(err)
		}
	}
	testutil.RunGit(c.t, wt, "add", "-A")
	testutil.RunGit(c.t, wt, "commit", "-q", "-m", "work on "+id)
	commit := testutil.RunGit(c.t, wt, "rev-parse", "HEAD")
	c.git("worktree", "remove", wt)
	return commit
}

// entry puts one path of any mode on trunk, as a person may.
func (c *clone) entry(mode, path string) {
	c.t.Helper()
	c.git("fetch", "-q")
	c.git("reset", "-q", "--hard", "origin/release/2")
	object := c.git("rev-parse", "HEAD")
	if mode != "160000" {
		object = c.git("rev-parse", "HEAD:app.txt")
	}
	c.git("update-index", "--add", "--cacheinfo", mode+","+object+","+path)
	c.git("commit", "-q", "-m", "add "+path)
	c.git("push", "-q", "origin", "HEAD:release/2")
}

// hideSubmodule has settings by which a plain diff leaves out the submodule.
func hideSubmodule(c *clone, path string) {
	write(c.t, c.dir, ".gitmodules", "[submodule \"x\"]\n\tpath = "+path+"\n\turl = x\n\tignore = all\n")
}

// add puts tasks on trunk.
func (c *clone) add(drafts ...Draft) string {
	c.t.Helper()
	commit, err := c.Commit(context.Background(), func(State) (Change, error) { return Add("docs: add tasks", drafts...), nil })
	if err != nil {
		c.t.Fatal(err)
	}
	return commit
}

// closeTask cancels a task on trunk.
func (c *clone) closeTask(id string) {
	c.t.Helper()
	if _, err := c.Commit(context.Background(), func(s State) (Change, error) { return s.Close(id, task.Cancelled, day) }); err != nil {
		c.t.Fatal(err)
	}
}

// state fetches and reads trunk.
func (c *clone) state() State {
	c.t.Helper()
	ctx := context.Background()
	if err := c.Fetch(ctx); err != nil {
		c.t.Fatal(err)
	}
	tips, err := c.Tips(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	s, err := c.Read(ctx, tips.Trunk)
	if err != nil {
		c.t.Fatal(err)
	}
	return s
}

// candidate builds the candidate of a task on the newest trunk.
func (c *clone) candidate(id, commit string) string {
	c.t.Helper()
	got, err := c.Candidate(context.Background(), c.state(), Claim{ID: id, Commit: commit, Date: day, Message: "feat: " + id})
	if err != nil {
		c.t.Fatal(err)
	}
	return got
}

// merge joins trunk with one commit.
func (c *clone) merge(commit string) Merge {
	c.t.Helper()
	got, err := c.Merges(context.Background(), c.state().Commit, []string{commit})
	if err != nil {
		c.t.Fatal(err)
	}
	return got[0]
}

const taskTOML = `title = "Title of %s"
touches = ["app.txt"]

[[accept]]
rule = "r"
check = "$SPINDLE_CHECKS/run.sh"
deliverable = true
`

// draft is a valid task with a spec and a check.
func draft(id string) Draft {
	dir := tasksDir + "/" + id
	return Draft{ID: id, Files: []File{
		{Path: dir + "/task.toml", Data: fmt.Appendf(nil, taskTOML, id)},
		{Path: dir + "/spec.md", Data: []byte("# Spec of " + id + "\n")},
		{Path: dir + "/checks/run.sh", Data: []byte("#!/bin/sh\n"), Exec: true},
	}}
}

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wrapGit puts a script called git before the real one, which the script finds
// in $REAL_GIT. The text runs before each command of git.
func wrapGit(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script in place of git")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script+"\nexec \"$REAL_GIT\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", git)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func lines(s string) []string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
