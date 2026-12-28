package trunk

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestCandidate(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))
	work := c.builder("a", map[string]string{"new.txt": "new\n", tasksDir + "/follow-up/task.toml": "title = \"Later\"\n"}, "other.txt")
	// Trunk moves on after the builder started.
	base := c.add(draft("c"))
	head := c.git("status", "--porcelain=v2", "--branch")

	state := c.state()
	commit, err := c.Candidate(ctx, state, Claim{ID: "a", Commit: work, Date: day, Message: "feat: a\n\nBody with\n# a heading\n"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.git("rev-parse", commit+"^@"); got != base {
		t.Errorf("parents = %s, want only trunk %s", got, base)
	}
	if got := c.git("log", "-1", "--format=%B", commit); got != "feat: a\n\nBody with\n# a heading" {
		t.Errorf("message = %q", got)
	}
	got := lines(c.git("diff", "--name-status", "--no-renames", base, commit))
	want := []string{
		"A\tdocs/spindle/closed/a.tsv",
		"D\t" + tasksDir + "/a/checks/run.sh",
		"D\t" + tasksDir + "/a/spec.md",
		"D\t" + tasksDir + "/a/task.toml",
		"A\t" + tasksDir + "/follow-up/task.toml",
		"A\tnew.txt",
		"D\tother.txt",
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes = %q, want %q", got, want)
	}

	// Its closing line leads to the closed spec.
	after, err := c.Read(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	closed, err := after.Closed[0].Closings()
	if err != nil {
		t.Fatal(err)
	}
	if l := closed[0]; len(closed) != 1 || l.ID != "a" || l.Outcome != task.Done || !l.Date.Equal(day) || l.Title != "Title of a" ||
		c.git("show", l.SpecBlob) != "# Spec of a" || !strings.Contains(c.git("show", l.TaskBlob), "Title of a") {
		t.Errorf("closing line = %+v", closed)
	}

	if c.git("status", "--porcelain=v2", "--branch") != head || c.git("rev-parse", BuilderBranch("a")) != work {
		t.Error("the checkout or the builder's branch changed")
	}
}

// TestCandidatesLandWithoutRebuild lands two candidates that were built on the
// same trunk one after the other.
func TestCandidatesLandWithoutRebuild(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))
	first := c.candidate("a", c.builder("a", map[string]string{"app.txt": "ONE\ntwo\nthree\n"}))
	second := c.candidate("b", c.builder("b", map[string]string{"b.txt": "b\n"}))
	c.git("push", "-q", "origin", first+":release/2")

	m := c.merge(second)
	if m.Conflict {
		t.Fatalf("the second candidate conflicts in %q", m.ConflictFiles)
	}
	want := []string{"b.txt", "docs/spindle/closed/b.tsv", tasksDir + "/b/checks/run.sh", tasksDir + "/b/spec.md", tasksDir + "/b/task.toml"}
	if !slices.Equal(m.Changed, want) {
		t.Errorf("it changes %q, want %q", m.Changed, want)
	}
	state, err := c.Read(context.Background(), m.Tree)
	if err != nil || len(state.Folders) != 0 || len(state.Closed) != 2 {
		t.Errorf("after both: %+v, %v; want two closed tasks", state, err)
	}
}

func TestConflict(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"), draft("c"))
	mine := c.builder("a", map[string]string{"app.txt": "mine\ntwo\nthree\n", "mine.txt": "x\n"})
	fine := c.builder("b", map[string]string{"b.txt": "b\n"})
	landed := c.builder("c", map[string]string{"app.txt": "theirs\ntwo\nthree\n"})
	open := c.candidate("a", mine)
	c.git("push", "-q", "origin", c.candidate("c", landed)+":release/2")
	before := s.tip()

	state := c.state()
	merges, err := c.Merges(context.Background(), state.Commit, []string{mine, fine, open})
	if err != nil {
		t.Fatal(err)
	}
	if m := merges[0]; !m.Conflict || !slices.Equal(m.ConflictFiles, []string{"app.txt"}) || !slices.Equal(m.Changed, []string{"app.txt", "mine.txt"}) {
		t.Errorf("branch = %+v, want a conflict in app.txt", m)
	}
	if m := merges[1]; m.Conflict || !slices.Equal(m.Changed, []string{"b.txt"}) {
		t.Errorf("other branch = %+v, want a clean merge", m)
	}
	if m := merges[2]; !m.Conflict || !slices.Equal(m.ConflictFiles, []string{"app.txt"}) {
		t.Errorf("open candidate = %+v, want a conflict in app.txt", m)
	}

	_, err = c.Candidate(context.Background(), state, Claim{ID: "a", Commit: mine, Date: day, Message: "m"})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || !slices.Equal(conflict.Files, []string{"app.txt"}) {
		t.Errorf("err = %v, want a conflict in app.txt", err)
	}
	if s.tip() != before {
		t.Error("trunk moved")
	}
}

// TestChangedSubmodule has a builder who moved a submodule that is hidden from a
// plain diff.
func TestChangedSubmodule(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.entry("160000", "lib")
	base := c.git("rev-parse", "HEAD")
	c.git("update-index", "--cacheinfo", "160000,"+base+",lib")
	c.git("commit", "-q", "-m", "new pointer")
	work := c.git("rev-parse", "HEAD")
	hideSubmodule(c, "lib")
	if m := c.merge(work); m.Conflict || !slices.Equal(m.Changed, []string{"lib"}) {
		t.Errorf("merge = %+v, want the changed submodule", m)
	}
}

// TestDeletedHereChangedThere is a conflict in which the merged tree equals
// trunk, so a comparison of trees alone would miss the file.
func TestDeletedHereChangedThere(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	work := c.builder("a", nil, "other.txt")
	if _, err := c.Commit(context.Background(), func(State) (Change, error) {
		return Change{Message: "m", Put: []File{{Path: "other.txt", Data: []byte("changed\n")}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if m := c.merge(work); !m.Conflict || !slices.Equal(m.Changed, []string{"other.txt"}) {
		t.Errorf("merge = %+v, want a conflict in other.txt that counts as changed", m)
	}
}

// TestOddCommits checks that one odd commit does not hide the others.
func TestOddCommits(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	fine := c.builder("a", map[string]string{"a.txt": "a\n"})
	odd := testutil.RunGit(t, c.dir, "commit-tree", "-m", "no parent", fine+"^{tree}")
	const missing = "0123456789abcdef0123456789abcdef01234567"
	commits := []string{odd, fine, missing, missing, odd, fine, missing}
	merges, err := c.Merges(context.Background(), c.state().Commit, commits)
	if err != nil {
		t.Fatal(err)
	}
	if len(merges) != len(commits) {
		t.Fatalf("got %d merges, want %d", len(merges), len(commits))
	}
	want := map[string]error{odd: ErrUnrelated, missing: ErrMissing, fine: nil}
	for i, m := range merges {
		if m.Err() != want[commits[i]] {
			t.Errorf("merge %d = %+v, want %v", i, m, want[commits[i]])
		}
		if m.Err() == nil && !slices.Equal(m.Changed, []string{"a.txt"}) {
			t.Errorf("merge %d changes %q, want a.txt", i, m.Changed)
		}
	}
	if _, err := c.Merges(context.Background(), missing, []string{fine}); err == nil {
		t.Error("a missing trunk counts as merged")
	}
}

// TestShallowClone has a clone that lost sight of the common commit. A file
// that trunk deleted meanwhile must not come back.
func TestShallowClone(t *testing.T) {
	s := newServer(t)
	s.clone().add(draft("a"))
	dir := filepath.Join(t.TempDir(), "shallow")
	testutil.RunGit(t, t.TempDir(), "clone", "-q", "--depth=1", "file://"+filepath.ToSlash(s.dir), dir)
	c := s.open(dir)
	work := c.builder("a", map[string]string{"a.txt": "a\n"})
	if _, err := s.clone().Commit(context.Background(), func(State) (Change, error) {
		return Change{Message: "m", Remove: []string{"other.txt"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	c.git("fetch", "-q", "--depth=1")
	claim := Claim{ID: "a", Commit: work, Date: day, Message: "m"}
	if commit, err := c.Candidate(context.Background(), c.state(), claim); !errors.Is(err, ErrUnrelated) {
		t.Fatalf("candidate = %s, %v; want ErrUnrelated", commit, err)
	}
	// The printed command helps.
	c.git("fetch", "-q", "--unshallow")
	commit := c.candidate("a", work)
	if got := c.git("ls-tree", "--name-only", commit, "other.txt", "a.txt"); got != "a.txt" {
		t.Errorf("files = %q, want only a.txt", got)
	}
}

// TestMergedByHand is a user who merges the builder's branch instead of the
// candidate. The task must still close.
func TestMergedByHand(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"))
	work := c.builder("a", map[string]string{"a.txt": "a\n"})
	old := c.candidate("a", work)
	c.git("checkout", "-q", "-B", "by-hand", "origin/release/2")
	c.git("merge", "-q", "--no-ff", "-m", "by hand", work)
	c.git("push", "-q", "origin", "HEAD:release/2")

	closing := []string{"docs/spindle/closed/a.tsv", tasksDir + "/a/checks/run.sh", tasksDir + "/a/spec.md", tasksDir + "/a/task.toml"}
	if m := c.merge(old); m.Conflict || !slices.Equal(m.Changed, closing) {
		t.Errorf("open candidate = %+v, want only the closing edit", m)
	}
	if m := c.merge(work); m.Conflict || len(m.Changed) != 0 {
		t.Errorf("builder's branch = %+v, want nothing left to change", m)
	}
	if m := c.merge(c.candidate("a", work)); m.Conflict || !slices.Equal(m.Changed, closing) {
		t.Errorf("new candidate = %+v, want only the closing edit", m)
	}
}

// TestMergeRulesOfTrunk checks that the rules come from trunk, not from the
// files that the user has checked out.
func TestMergeRulesOfTrunk(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	commit := func(files ...File) {
		if _, err := c.Commit(context.Background(), func(State) (Change, error) { return Change{Message: "m", Put: files}, nil }); err != nil {
			t.Fatal(err)
		}
	}
	commit(File{Path: ".gitattributes", Data: []byte("*.log merge=union\n")}, File{Path: "x.log", Data: []byte("1\n")})
	work := c.builder("a", map[string]string{"x.log": "1\nmine\n"})
	commit(File{Path: "x.log", Data: []byte("1\ntheirs\n")})
	m := c.merge(work)
	if m.Conflict || c.git("show", m.Tree+":x.log") != "1\ntheirs\nmine" {
		t.Errorf("merge = %+v, want both lines", m)
	}
}

func TestClose(t *testing.T) {
	blob := strings.Repeat("0a", 20)
	s := State{
		Folders: []task.Folder{{Dir: tasksDir + "/stub", TOML: []byte(`title = "A stub"`)}, {Dir: tasksDir + "/broken", TOML: []byte("title =")}, {Dir: tasksDir + "/again"}, {Dir: tasksDir + "/empty"},
			{Dir: tasksDir + "/split", TOML: []byte(`title = "a\tb\nc"`)}, {Dir: tasksDir + "/blank", TOML: []byte(`title = "\t\n"`)}},
		Closed: []task.ClosedFile{{ID: "again"}},
		Blobs:  map[string]Blobs{"stub": {Task: blob}, "broken": {Task: blob, Spec: blob}, "again": {Task: blob}, "split": {Task: blob}, "blank": {Task: blob}},
	}
	for id, want := range map[string]string{
		"stub":   "2027-01-08\tstub\tcancelled\t" + blob + "\t-\tA stub\n",
		"broken": "2027-01-08\tbroken\tcancelled\t" + blob + "\t" + blob + "\tbroken\n",
		"empty":  "2027-01-08\tempty\tcancelled\t-\t-\tempty\n",
		"split":  "2027-01-08\tsplit\tcancelled\t" + blob + "\t-\ta b c\n",
		"blank":  "2027-01-08\tblank\tcancelled\t" + blob + "\t-\tblank\n",
	} {
		got, err := s.Close(id, task.Cancelled, day)
		if err != nil || len(got.Put) != 1 || string(got.Put[0].Data) != want || !slices.Equal(got.Remove, []string{tasksDir + "/" + id}) {
			t.Errorf("%s: change = %+v, %v; want the line %q", id, got, err, want)
		}
	}
	if _, err := s.Close("gone", task.Cancelled, day); !errors.Is(err, ErrNotOpen) {
		t.Errorf("err = %v, want ErrNotOpen", err)
	}
	if _, err := s.Close("empty", task.Done, day); err == nil || !strings.Contains(err.Error(), "can only be cancelled") {
		t.Errorf("err = %v, want a task without task.toml never done", err)
	}
	for id, want := range map[string]string{"again": "never reused", "gone": "no folder on trunk"} {
		if _, err := s.Close(id, task.Cancelled, day); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", id, err, want)
		}
	}
}
