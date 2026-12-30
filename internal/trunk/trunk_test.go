package trunk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestOpen(t *testing.T) {
	s := newServer(t)
	open := func(dir string) (*Trunk, error) {
		repo, err := gitx.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return Open(context.Background(), repo)
	}

	c := s.clone()
	if c.Remote != "origin" || c.Branch != "release/2" {
		t.Errorf("trunk = %s %s, want origin release/2", c.Remote, c.Branch)
	}

	// The branch that is checked out follows another remote. That must not
	// change the trunk.
	c.git("remote", "add", "fork", s.dir)
	c.git("checkout", "-q", "-b", "topic")
	c.git("config", "branch.topic.remote", "fork")
	if tr, err := open(c.dir); err != nil || tr.Remote != "origin" {
		t.Errorf("trunk = %+v, %v; want the one of origin", tr, err)
	}

	for _, tc := range []struct {
		name, setup, want string
	}{
		{"no remote", "git remote remove fork; git remote remove origin", "git remote add origin <url>"},
		{"unknown default branch", "git remote remove fork; git remote set-head origin --delete", "git remote set-head origin --auto"},
		{"the only remote has another name", "git remote remove fork; git remote rename origin up; git remote set-head up --delete", "git remote set-head up --auto"},
		{"several remotes without origin", "git remote rename origin up", "git remote rename <name> origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := s.clone()
			c.git("remote", "add", "fork", s.dir)
			for _, cmd := range strings.Split(tc.setup, "; ") {
				c.git(strings.Fields(cmd)[1:]...)
			}
			_, err := open(c.dir)
			var setup *SetupError
			if !errors.As(err, &setup) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want a SetupError with %q", err, tc.want)
			}
		})
	}

	t.Run("the printed command helps", func(t *testing.T) {
		c := s.clone()
		c.git("remote", "set-head", "origin", "--delete")
		if _, err := open(c.dir); err == nil {
			t.Fatal("the default branch is still known")
		}
		c.git("remote", "set-head", "origin", "--auto")
		if tr, err := open(c.dir); err != nil || tr.Branch != "release/2" {
			t.Errorf("trunk = %+v, %v; want release/2", tr, err)
		}
	})
}

func TestOpenChecksGit(t *testing.T) {
	s := newServer(t)
	repo := s.clone().repo
	for version, ok := range map[string]bool{
		"1.99.0": false, "2.9.5": false, "2.40.4": false,
		"2.41.0": true, "2.43.0.windows.1": true, "2.41.2 (Apple Git-146)": true, "3.0.0": true,
	} {
		t.Run(version, func(t *testing.T) {
			wrapGit(t, `case "$1" in version) echo "git version `+version+`"; exit;; esac`)
			_, err := Open(context.Background(), repo)
			var setup *SetupError
			if ok && err != nil || !ok && (!errors.As(err, &setup) || !strings.Contains(err.Error(), "install git 2.41 or newer")) {
				t.Errorf("err = %v, want accepted: %v", err, ok)
			}
		})
	}
}

func TestFetch(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c, other := s.clone(), s.clone()
	want := other.add(draft("a"))
	head := c.git("rev-parse", "HEAD")
	if got := c.state().Commit; got != want {
		t.Errorf("trunk = %s, want %s", got, want)
	}
	if got := c.git("rev-parse", "HEAD"); got != head {
		t.Error("Fetch moved the branch of the user")
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".git", "FETCH_HEAD")); err == nil {
		t.Error("Fetch wrote FETCH_HEAD, which belongs to the user")
	}

	// Tags of others stay on the server.
	s.git("tag", "theirs", want)
	s.git("update-ref", "refs/heads/release/2", want+"^")
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	s.git("update-ref", "refs/heads/release/2", want)
	if err := c.Fetch(ctx); err != nil || c.git("tag") != "" {
		t.Errorf("tags = %q, %v; want none", c.git("tag"), err)
	}

	// A trunk that was rewound is followed too.
	s.git("update-ref", "refs/heads/release/2", want+"^")
	if got := c.state().Commit; got != head {
		t.Errorf("trunk after a rewind = %s, want %s", got, head)
	}

	s.git("branch", "-m", "release/2", "release/3")
	var setup *SetupError
	if err := c.Fetch(ctx); !errors.As(err, &setup) || !strings.Contains(err.Error(), "git remote set-head origin --auto") {
		t.Errorf("renamed trunk: err = %v, want a SetupError", err)
	}
	s.git("branch", "-m", "release/3", "release/2")

	if err := os.Rename(s.dir, s.dir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(ctx); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("no server: err = %v, want ErrNoAnswer", err)
	}
}

// TestFetchBesideAnotherFetch holds the lock of the local copy during the
// first try, as another process does that fetches at the same moment.
func TestFetchBesideAnotherFetch(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	want := s.clone().add(draft("a"))
	lock := filepath.Join(c.dir, ".git", "refs", "remotes", "origin", "release", "2.lock")
	t.Setenv("LOCK", lock)
	t.Setenv("ONCE", filepath.Join(t.TempDir(), "once"))
	wrapGit(t, `case "$1" in fetch) if [ ! -e "$ONCE" ]; then : > "$ONCE"; mkdir -p "${LOCK%/*}"; : > "$LOCK"; "$REAL_GIT" "$@"; code=$?; rm "$LOCK"; exit $code; fi;; esac`)
	if got := c.state().Commit; got != want {
		t.Errorf("trunk = %s, want %s", got, want)
	}
}

// TestFetchWithStaleLock has a lock that a killed git left behind. Waiting does
// not help, so it must not pass for a server that is away.
func TestFetchWithStaleLock(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	s.clone().add(draft("a"))
	lock := filepath.Join(c.dir, ".git", "refs", "remotes", "origin", "release", "2.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(context.Background()); err == nil || errors.Is(err, ErrNoAnswer) || !strings.Contains(err.Error(), "2.lock") || !strings.Contains(err.Error(), "delete the lock file") {
		t.Errorf("err = %v, want one that names the lock and its removal", err)
	}
}

// TestSubmodules has a submodule whose server is gone. Trunk does not need it.
func TestSubmodules(t *testing.T) {
	s := newServer(t)
	lib := filepath.Join(t.TempDir(), "lib")
	testutil.RunGit(t, t.TempDir(), "init", "-q", "-b", "main", lib)
	testutil.RunGit(t, lib, "commit", "-q", "--allow-empty", "-m", "one")
	other, c := s.clone(), s.clone()
	other.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "lib")
	other.git("commit", "-q", "-m", "submodule")
	other.git("push", "-q", "origin", "HEAD:release/2")
	c.git("pull", "-q")
	c.git("-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init")
	c.git("config", "submodule.recurse", "true")

	testutil.RunGit(t, lib, "commit", "-q", "--allow-empty", "-m", "two")
	next := testutil.RunGit(t, lib, "rev-parse", "HEAD")
	other.git("update-index", "--cacheinfo", "160000,"+next+",lib")
	// Submodules where files of spindle belong have no content to read.
	other.git("update-index", "--add", "--cacheinfo", "160000,"+next+","+closedDir+"/x.tsv")
	other.git("commit", "-q", "-m", "new pointer")
	other.git("push", "-q", "origin", "HEAD:release/2")
	if err := os.Rename(lib, lib+".away"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if state := c.state(); state.Commit != s.tip() || len(state.Closed) != 0 {
			t.Errorf("state = %+v, want trunk %s without a closed task", state, s.tip())
		}
	}
	c.add(draft("a"))

	// A closed task leaves nothing in its folder.
	other.git("pull", "-q", "--no-rebase")
	other.git("update-index", "--add", "--cacheinfo", "160000,"+next+","+tasksDir+"/a/checks/lib")
	other.git("commit", "-q", "-m", "submodule in a task")
	other.git("push", "-q", "origin", "HEAD:release/2")
	c.closeTask("a")
	if left := s.git("ls-tree", "-r", "release/2", tasksDir+"/"); left != "" {
		t.Errorf("left in the folder of the closed task: %s", left)
	}
}

func TestTips(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	a, b := c.builder("a", map[string]string{"a.txt": "a"}), c.builder("b", map[string]string{"b.txt": "b"})
	c.git("branch", "unrelated", a)
	tips, err := c.Tips(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tips.Trunk != s.tip() || len(tips.Builders) != 2 || tips.Builders["a"] != a || tips.Builders["b"] != b {
		t.Errorf("tips = %+v, want trunk %s, a %s, b %s", tips, s.tip(), a, b)
	}
	c.git("update-ref", "-d", "refs/remotes/origin/release/2")
	if _, err := c.Tips(context.Background()); err == nil || !strings.Contains(err.Error(), "git fetch origin") {
		t.Errorf("err = %v, want the command that fetches", err)
	}
}

// TestPassProcesses holds the limit on git processes of a pass in which
// nothing changed. A pass that keeps no results between two calls must stay
// below it too, for any number of tasks.
func TestPassProcesses(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	s := newServer(t)
	c := s.clone()
	var drafts []Draft
	for _, id := range strings.Fields("a b c d e f g h i j k l m n o p q r s t") {
		drafts = append(drafts, draft(id))
	}
	c.add(drafts...)
	for _, d := range drafts {
		c.git("update-ref", "refs/heads/"+BuilderBranch(d.ID), testutil.RunGit(t, c.dir, "commit-tree", "-p", "origin/release/2", "-m", d.ID, "origin/release/2^{tree}"))
	}

	t.Setenv("GIT_LOG", log)
	wrapGit(t, `echo "$*" >> "$GIT_LOG"`)
	ctx := context.Background()
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	tips, err := c.Tips(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := c.Read(ctx, tips.Trunk)
	if err != nil {
		t.Fatal(err)
	}
	var commits []string
	for _, commit := range tips.Builders {
		commits = append(commits, commit)
	}
	merges, err := c.Merges(ctx, tips.Trunk, commits)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Folders) != len(drafts) || len(merges) != len(drafts) {
		t.Fatalf("read %d tasks and %d merges, want %d", len(state.Folders), len(merges), len(drafts))
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := lines(string(data)); len(got) == 0 || len(got) > 6 {
		t.Errorf("started %d git processes, want at most 6:\n%s", len(got), data)
	}
}
