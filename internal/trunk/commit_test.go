package trunk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

// oddNames are paths that git quotes or that a shell or a line based format
// would split.
var oddNames = []string{
	"with space.txt",
	`with "quotes" and 'more'.txt`,
	"ünï/ćödé 日本.txt",
	"tab\there.txt",
	"line\nbreak.txt",
	`back\slash.txt`,
	"-leading-dash",
	":colon",
	"star*[x].txt",
}

func TestCommitTouchesNoCheckout(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	// The user is in the middle of something on another branch.
	c.git("checkout", "-q", "-b", "topic")
	write(t, c.dir, "app.txt", "half done\n")
	write(t, c.dir, "staged.txt", "staged\n")
	c.git("add", "staged.txt")
	write(t, c.dir, "untracked.txt", "untracked\n")
	look := func() string {
		return c.git("status", "--porcelain=v2", "--branch") + "\n" + c.git("diff") + c.git("for-each-ref", "refs/heads", "refs/stash")
	}
	before, old := look(), s.tip()

	commit := c.add(draft("a"))

	if after := look(); after != before {
		t.Errorf("the checkout changed from\n%s\nto\n%s", before, after)
	}
	if s.tip() != commit || s.git("rev-parse", commit+"^@") != old {
		t.Errorf("trunk is %s, want %s on top of %s", s.tip(), commit, old)
	}
	if got := s.git("log", "-1", "--format=%B", commit); got != "docs: add tasks" {
		t.Errorf("message = %q", got)
	}
	want := []string{"app.txt", tasksDir + "/a/checks/run.sh", tasksDir + "/a/spec.md", tasksDir + "/a/task.toml", "other.txt"}
	if got := s.files(); !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
	if got := s.git("ls-tree", commit, tasksDir+"/a/checks/run.sh"); !strings.HasPrefix(got, "100755 ") {
		t.Errorf("the check is not executable: %s", got)
	}

	// The same change again is already there.
	again, err := c.Commit(ctx, func(State) (Change, error) { return Add("docs: add tasks", draft("a")), nil })
	if err != nil || again != commit || s.tip() != commit {
		t.Errorf("repeated commit = %s, %v; want %s", again, err, commit)
	}
}

func TestAddReplacesTheFolder(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("a-b"))
	smaller := draft("a")
	smaller.Files = smaller.Files[:1]
	c.add(smaller)
	want := []string{"app.txt", tasksDir + "/a-b/checks/run.sh", tasksDir + "/a-b/spec.md", tasksDir + "/a-b/task.toml", tasksDir + "/a/task.toml", "other.txt"}
	if got := s.files(); !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

func TestOddNames(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	d := draft("a")
	theirs := Change{Message: "theirs"}
	mine := map[string]string{}
	var want []string
	for _, name := range oddNames {
		d.Files = append(d.Files, File{Path: d.dir() + "/checks/" + name, Data: []byte(name)})
		theirs.Put = append(theirs.Put, File{Path: name, Data: []byte("theirs\n")})
		mine[name] = "mine\n"
		want = append(want, name)
	}
	slices.Sort(want)
	c.add(d)
	for _, name := range oddNames {
		if got := s.git("cat-file", "blob", "release/2:"+d.dir()+"/checks/"+name); got != strings.TrimSpace(name) {
			t.Errorf("content of %q = %q", name, got)
		}
	}

	work := c.builder("a", mine)
	if m := c.merge(work); m.Conflict || !slices.Equal(m.Changed, want) {
		t.Errorf("merge = %+v, want the changed files %q", m, want)
	}

	// Closing the task removes its files, whatever their names.
	candidate := c.candidate("a", work)
	c.git("push", "-q", "origin", candidate+":release/2")
	if got := s.git("ls-tree", "-r", "release/2", tasksDir); got != "" {
		t.Errorf("left in the task folders: %s", got)
	}

	// The same names in a conflict.
	c.add(draft("b"))
	other := c.builder("b", map[string]string{oddNames[0]: "x\n"})
	for _, name := range oddNames[1:] {
		theirs.Remove = append(theirs.Remove, name)
	}
	if _, err := c.Commit(ctx, func(State) (Change, error) { return theirs, nil }); err != nil {
		t.Fatal(err)
	}
	if m := c.merge(other); !m.Conflict || !slices.Equal(m.ConflictFiles, oddNames[:1]) {
		t.Errorf("merge = %+v, want a conflict in %q", m, oddNames[0])
	}
}

// TestCommitWhenTrunkMoved lets another clone push just before each of the
// first pushes, so that they are no fast-forward.
func TestCommitWhenTrunkMoved(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ moves, builds int }{{1, 2}, {3, 4}, {9, 4}} {
		t.Run(fmt.Sprint(tc.moves, " moves"), func(t *testing.T) {
			s := newServer(t)
			c, other := s.clone(), s.clone()
			builds := 0
			commit, err := c.Commit(ctx, func(state State) (Change, error) {
				if len(state.Folders) != builds {
					t.Errorf("build %d saw %d tasks, want the newest trunk with %d", builds+1, len(state.Folders), builds)
				}
				builds++
				if builds <= tc.moves {
					other.add(draft(fmt.Sprintf("other-%d", builds)))
				}
				return Add("docs: add mine", draft("mine")), nil
			})
			if builds != tc.builds {
				t.Errorf("built %d times, want %d", builds, tc.builds)
			}
			if tc.moves >= tc.builds {
				if !errors.Is(err, ErrMoved) || strings.Contains(strings.Join(s.files(), " "), "mine") {
					t.Errorf("err = %v, want ErrMoved and nothing on trunk", err)
				}
				return
			}
			if err != nil || s.tip() != commit {
				t.Fatalf("commit = %s, %v; trunk is %s", commit, err, s.tip())
			}
			if got := len(c.state().Folders); got != tc.moves+1 {
				t.Errorf("trunk has %d tasks, want the ones of both sides", got)
			}
		})
	}
}

func TestCommitStopsWhenTheChangeIsRefused(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	before, refusal := s.tip(), errors.New("no longer valid")
	if _, err := c.Commit(context.Background(), func(State) (Change, error) { return Change{}, refusal }); !errors.Is(err, refusal) {
		t.Errorf("err = %v, want %v", err, refusal)
	}
	if s.tip() != before {
		t.Error("trunk moved")
	}
}

// TestClosingsAtOnce closes tasks at the same moment, from one clone, as serve
// and a command do, and from several.
func TestClosingsAtOnce(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		shared bool
	}{{"one clone", true}, {"several clones", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			first := s.clone()
			ids := []string{"a", "b", "c"}
			var drafts []Draft
			for _, id := range ids {
				drafts = append(drafts, draft(id))
			}
			first.add(drafts...)
			var ready, done sync.WaitGroup
			ready.Add(len(ids))
			errs := make([]error, len(ids))
			for i, id := range ids {
				c := first
				if !tc.shared {
					c = s.clone()
				}
				waited := false
				done.Go(func() {
					defer func() {
						if !waited { // it failed early; do not hold up the others
							ready.Done()
						}
					}()
					_, errs[i] = c.Commit(ctx, func(state State) (Change, error) {
						if !waited { // all of them build on the same trunk first
							waited = true
							ready.Done()
							ready.Wait()
						}
						change, err := state.Close(id, task.Cancelled, day)
						change.Message = "docs: cancel " + id
						return change, err
					})
				})
			}
			done.Wait()
			for i, err := range errs {
				if err != nil {
					t.Errorf("%s: %v", ids[i], err)
				}
			}
			state := first.state()
			if len(state.Folders) != 0 || len(state.Closed) != len(ids) {
				t.Errorf("trunk has %d open and %d closed tasks, want 0 and %d", len(state.Folders), len(state.Closed), len(ids))
			}
			if got := lines(s.git("log", "--format=%s", "--grep=cancel", "release/2")); len(got) != len(ids) {
				t.Errorf("trunk has the closings %q, want one for each task", got)
			}
		})
	}
}

func TestCommitRefusedByServer(t *testing.T) {
	ctx := context.Background()
	add := func(id string) func(State) (Change, error) {
		return func(State) (Change, error) { return Add("docs: add", draft(id)), nil }
	}

	s := newServer(t)
	c := s.clone()
	before := s.tip()
	s.hook(`[ "$1" = refs/heads/release/2 ]`)
	_, err := c.Commit(ctx, add("a"))
	var refused *RefusedError
	if !errors.As(err, &refused) || !strings.HasPrefix(refused.Reason, "[remote rejected] (hook declined): protected by the rules") {
		t.Fatalf("err = %v, want the refusal of the server", err)
	}
	if s.tip() != before {
		t.Error("trunk moved")
	}
	// The branch for the pull request has exactly this change.
	if refused.Branch == "" || s.git("rev-parse", refused.Branch+"^") != before || s.git("ls-tree", "-r", refused.Branch, tasksDir+"/a") == "" {
		t.Errorf("branch %q does not carry the change", refused.Branch)
	}

	// The same change a second later meets the same branch, and the work on
	// it stays. On a trunk that moved, it needs another branch.
	first := refused.Branch
	fix := s.git("commit-tree", "-p", first, "-m", "fix", first+"^{tree}")
	s.git("update-ref", "refs/heads/"+first, fix)
	t.Setenv("GIT_COMMITTER_DATE", "2027-01-08T00:00:00Z")
	if _, err = c.Commit(ctx, add("a")); !errors.As(err, &refused) || refused.Branch != first || s.git("rev-parse", first) != fix {
		t.Errorf("err = %v with branch %q, want %q with its last commit", err, refused.Branch, first)
	}
	s.git("update-ref", "refs/heads/release/2", s.git("commit-tree", "-p", before, "-m", "theirs", before+"^{tree}"))
	if _, err = c.Commit(ctx, add("a")); !errors.As(err, &refused) || refused.Branch == first || refused.Branch == "" {
		t.Errorf("err = %v with branch %q, want a new branch", err, refused.Branch)
	}

	s.hook("true")
	refused = nil
	if _, err = c.Commit(ctx, add("b")); !errors.As(err, &refused) || refused.Branch != "" {
		t.Errorf("err = %v, want a refusal without a branch", err)
	}
}

func TestCommitWithoutAnswer(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	_, err := c.Commit(context.Background(), func(State) (Change, error) {
		if err := os.Rename(s.dir, s.dir+".away"); err != nil {
			t.Fatal(err)
		}
		return Add("docs: add", draft("a")), nil
	})
	if !errors.Is(err, ErrNoAnswer) {
		t.Errorf("err = %v, want ErrNoAnswer", err)
	}
}

func TestCommitIgnoresIndexSettings(t *testing.T) {
	tmp := t.TempDir()
	s := newServer(t)
	c := s.clone()
	c.git("config", "core.splitIndex", "true")
	c.git("config", "splitIndex.maxPercentChange", "0")
	t.Setenv("TMPDIR", tmp)
	c.add(draft("a"))
	if shared, _ := filepath.Glob(filepath.Join(c.dir, ".git", "sharedindex.*")); len(shared) != 0 {
		t.Errorf("left in the repository: %q", shared)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left in the temporary folder: %v", left)
	}
}

// TestCommitRunsNoIndexHooks has hooks that are about the index of the user,
// which a commit to trunk never changes.
func TestCommitRunsNoIndexHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs shell scripts as hooks")
	}
	s := newServer(t)
	c := s.clone()
	log := filepath.Join(t.TempDir(), "log")
	for _, name := range []string{"post-index-change", "fsmonitor", "pre-push"} {
		p := filepath.Join(c.dir, ".git", "hooks", name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho "+name+" >> "+log+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.git("config", "core.fsmonitor", filepath.Join(c.dir, ".git", "hooks", "fsmonitor"))
	c.add(draft("a"))
	if got, err := os.ReadFile(log); err != nil || string(got) != "pre-push\n" {
		t.Errorf("hooks = %q, %v; want only pre-push", got, err)
	}
}

// TestCommitDropsNothing has paths that git refuses with a warning only.
func TestCommitDropsNothing(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	before := s.tip()
	for _, name := range []string{"x/.git/config", "x/.GIT/config"} {
		_, err := c.Commit(context.Background(), func(State) (Change, error) {
			return Change{Message: "m", Put: []File{{Path: "fine.txt"}, {Path: name}}}, nil
		})
		if err == nil || !strings.Contains(err.Error(), name) || s.tip() != before {
			t.Errorf("err = %v, want a refusal that names %s", err, name)
		}
	}
}

func TestReadDraft(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	dir := filepath.Join(c.dir, ".spindle", "drafts", "a")
	want := draft("a")
	for _, f := range want.Files {
		rel := strings.TrimPrefix(f.Path, tasksDir+"/a/")
		write(t, dir, rel, string(f.Data))
		if f.Exec {
			if err := os.Chmod(filepath.Join(dir, rel), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	// "." has no name of its own.
	t.Chdir(dir)
	got, err := ReadDraft(".")
	if err != nil {
		t.Fatal(err)
	}
	byPath := func(a, b File) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(want.Files, byPath)
	slices.SortFunc(got.Files, byPath)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("draft = %v, want %v", got, want)
	}
	if parsed, problems := task.Parse(got.Folder()); len(problems) != 0 || parsed.ID != "a" || parsed.Stub {
		t.Errorf("task = %+v with %v, want a valid task with a spec", parsed, problems)
	}
	if err := os.Remove("spec.md"); err != nil {
		t.Fatal(err)
	}
	if got, err = ReadDraft(dir); err != nil || got.Folder().HasSpec {
		t.Errorf("draft without spec.md = %+v, %v; want a stub", got.Folder(), err)
	}

	if _, err := ReadDraft(filepath.Join(dir, "task.toml")); err == nil {
		t.Error("a file was read as a draft")
	}
	if _, err := ReadDraft(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing folder was read as a draft")
	}
	// A small repository that a check uses. Git would drop its .git folder.
	write(t, dir, "checks/fixture/.git/HEAD", "ref: refs/heads/main\n")
	if _, err := ReadDraft(dir); err == nil || !strings.Contains(err.Error(), filepath.Join("fixture", ".git")) {
		t.Errorf("err = %v, want a refusal of the .git folder", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "checks", "fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("task.toml", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if _, err := ReadDraft(dir); err == nil || !strings.Contains(err.Error(), "link") {
		t.Errorf("err = %v, want a refusal of the link", err)
	}
}

// killEnv makes the helper process below add a task to the clone it names.
const killEnv = "SPINDLE_TEST_COMMIT_IN"

func TestHelperProcess(t *testing.T) {
	dir := os.Getenv(killEnv)
	if dir == "" {
		t.Skip("only runs as a child of TestKill")
	}
	(&server{t: t}).open(dir).add(draft("a"))
}

// TestKill kills the process that writes to trunk right before and right after
// its push, and runs it again.
func TestKill(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		pushed       bool
	}{
		{"between commit and push", `case " $* " in *" push "*) kill -9 $PPID; exit 1;; esac`, false},
		{"after the push", `case " $* " in *" push "*) "$REAL_GIT" "$@"; kill -9 $PPID; exit 1;; esac`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			before := s.tip()
			look := func() string {
				return c.git("status", "--porcelain") + c.git("for-each-ref", "refs/heads")
			}
			checkout := look()
			t.Run("kill", func(t *testing.T) {
				t.Setenv("TMPDIR", t.TempDir()) // a killed process leaves its index there
				wrapGit(t, tc.script)
				killHelper(t, c.dir)
			})
			if moved := s.tip() != before; moved != tc.pushed {
				t.Fatalf("trunk moved: %v, want %v", moved, tc.pushed)
			}
			if got := look(); got != checkout {
				t.Errorf("the checkout changed from\n%s\nto\n%s", checkout, got)
			}
			if locks, _ := filepath.Glob(filepath.Join(c.dir, ".git", "*.lock")); len(locks) != 0 {
				t.Errorf("left in the repository: %q", locks)
			}

			commit := c.add(draft("a"))
			if s.tip() != commit || s.git("rev-parse", commit+"^") != before {
				t.Errorf("trunk is %s, want one commit %s on top of %s", s.tip(), commit, before)
			}
		})
	}
}

// TestCommitLosesRaceOnServer moves trunk while the server handles the push.
// The server then refuses, in the same way as for a protected branch.
func TestCommitLosesRaceOnServer(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	other := testutil.RunGit(t, s.dir, "commit-tree", "-p", "release/2", "-m", "theirs", "release/2^{tree}")
	// The hook runs with the objects of the push in quarantine, where git
	// refuses to change a ref.
	s.hook(`[ ! -e raced ] && : > raced && env -u GIT_QUARANTINE_PATH git update-ref refs/heads/release/2 ` + other)
	commit := c.add(draft("a"))
	if s.tip() != commit || s.git("rev-parse", commit+"^") != other {
		t.Errorf("trunk is %s, want %s on top of %s", s.tip(), commit, other)
	}
}
