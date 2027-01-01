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

func TestPartCandidateAndReopen(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	taskTOML := `title = "Parts task"
touches = ["p1/**", "p2/**", "core/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["p1/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["p2/**"]
`
	d := Draft{
		ID: "parts-task",
		Files: []File{
			{Path: tasksDir + "/parts-task/task.toml", Data: []byte(taskTOML)},
			{Path: tasksDir + "/parts-task/spec.md", Data: []byte("# Spec\n")},
		},
	}
	c.add(d)
	work := c.builder("parts-task", map[string]string{
		"p1/a.txt":   "one\n",
		"p2/b.txt":   "two\n",
		"core/c.txt": "core\n",
	})

	st := c.state()
	tk, _ := task.Parse(st.Folders[0])
	part1, _ := tk.HumanCondition("p1")
	p1Commit, err := c.PartCandidate(context.Background(), st, Claim{ID: "parts-task", Commit: work, Date: day, Message: "land p1"}, part1)
	if err != nil {
		t.Fatalf("PartCandidate: %v", err)
	}
	// Part commit has ONLY p1/a.txt and docs/spindle/closed/parts-task.tsv, and keeps the task folder open!
	if got := c.git("ls-tree", "--name-only", p1Commit, "p1/a.txt", "p2/b.txt", "core/c.txt"); got != "p1/a.txt" {
		t.Fatalf("part commit files = %q, want only p1/a.txt", got)
	}
	if got := c.git("ls-tree", "--name-only", p1Commit, tasksDir+"/parts-task/task.toml"); got == "" {
		t.Fatal("part commit removed open task folder")
	}
	if err := c.PushTrunk(context.Background(), p1Commit); err != nil {
		t.Fatalf("PushTrunk(p1): %v", err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// PartKey changes when p1/a.txt changes, and stays identical when unrelated files change.
	k1, err := c.PartKey(context.Background(), p1Commit, "p1", part1.Files)
	if err != nil || k1 == "" {
		t.Fatalf("PartKey: %q, %v", k1, err)
	}
	fullCommit := c.candidate("parts-task", work)
	k2, err := c.PartKey(context.Background(), fullCommit, "p1", part1.Files)
	if err != nil || k2 != k1 {
		t.Fatalf("PartKey changed across unrelated files: %q vs %q (%v)", k2, k1, err)
	}
	if err := c.PushTrunk(context.Background(), fullCommit); err != nil {
		t.Fatalf("PushTrunk(full): %v", err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Reopening after close restores task.toml + spec.md and appends two reopened lines!
	reopenCommit, err := c.Commit(context.Background(), func(cur State) (Change, error) {
		ch, wasClosed, err := c.Reopen(context.Background(), cur, "parts-task", "p1", "fix contrast", day)
		if err != nil {
			return Change{}, err
		}
		if !wasClosed {
			t.Error("expected wasClosed=true")
		}
		return ch, nil
	})
	if err != nil {
		t.Fatalf("Commit Reopen: %v", err)
	}
	if got := c.git("ls-tree", "--name-only", reopenCommit, tasksDir+"/parts-task/task.toml", tasksDir+"/parts-task/spec.md"); !strings.Contains(got, "task.toml") || !strings.Contains(got, "spec.md") {
		t.Fatalf("reopen did not restore task folder: %q", got)
	}
	closedContent := c.git("show", reopenCommit+":docs/spindle/closed/parts-task.tsv")
	for _, want := range []string{"\tparts-task/p1\tapproved\t", "\tparts-task/p2\tapproved\t", "\tparts-task\tdone\t", "\tparts-task/p1\treopened\t", "\tparts-task\treopened\t"} {
		if !strings.Contains(closedContent, want) {
			t.Errorf("closed file missing %q:\n%s", want, closedContent)
		}
	}
}

func TestPartCandidateSymlinkAndDeletion(t *testing.T) {
	s := newServer(t)
	c := s.clone()

	// Seed an existing file in p1/ that the builder will delete, plus a task with part p1.
	taskTOML := `title = "Symlink and delete part"
touches = ["p1/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["p1/**"]
deliverable = true
`
	if _, err := c.Commit(context.Background(), func(State) (Change, error) {
		return Change{
			Message: "seed old file and task",
			Put: []File{
				{Path: "p1/obsolete.txt", Data: []byte("old\n")},
				{Path: tasksDir + "/sym-part/task.toml", Data: []byte(taskTOML)},
				{Path: tasksDir + "/sym-part/spec.md", Data: []byte("# Spec\n")},
			},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Build a builder commit that deletes p1/obsolete.txt and adds a symlink p1/link -> target.txt.
	st := c.state()
	base := st.Commit
	work, err := c.commitOn(context.Background(), base, base, Change{
		Message: "builder adds symlink and deletes obsolete",
		Remove:  []string{"p1/obsolete.txt"},
		Put: []File{
			{Path: "p1/target.txt", Data: []byte("hello\n")},
			{Path: "p1/link", Data: []byte("target.txt"), Mode: "120000"},
			{Path: "p1/run.sh", Data: []byte("#!/bin/sh\n"), Mode: "100755"},
		},
	})
	if err != nil {
		t.Fatalf("commitOn builder work: %v", err)
	}

	tk, _ := task.Parse(st.Folders[0])
	part1, _ := tk.HumanCondition("p1")
	partCommit, err := c.PartCandidate(context.Background(), st, Claim{
		ID: "sym-part", Commit: work, Date: day, Message: "land p1 with symlink and delete",
	}, part1)
	if err != nil {
		t.Fatalf("PartCandidate: %v", err)
	}

	// Verify p1/obsolete.txt is gone, p1/link is mode 120000, p1/run.sh is mode 100755.
	if got := c.git("ls-tree", partCommit, "p1/obsolete.txt"); got != "" {
		t.Errorf("deleted file still present in part commit: %q", got)
	}
	if got := c.git("ls-tree", partCommit, "p1/link"); !strings.HasPrefix(got, "120000 blob ") {
		t.Errorf("symlink mode not preserved in part commit: %q", got)
	}
	if got := c.git("ls-tree", partCommit, "p1/run.sh"); !strings.HasPrefix(got, "100755 blob ") {
		t.Errorf("exec mode not preserved in part commit: %q", got)
	}

	// PartKey on the landed part commit must match PartKey on the builder commit!
	branchKey, err := c.PartKey(context.Background(), work, "p1", part1.Files)
	if err != nil {
		t.Fatal(err)
	}
	landedKey, err := c.PartKey(context.Background(), partCommit, "p1", part1.Files)
	if err != nil {
		t.Fatal(err)
	}
	if branchKey != landedKey {
		t.Errorf("PartKey mismatch: branch=%q landed=%q", branchKey, landedKey)
	}
}

func TestReopenChecksTwicePackedCloseMissingAndClosingMessage(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	taskTOML := `title = "Checks and multi reopen"
touches = ["p1/**", "p2/**"]

[[accept]]
rule = "Verify check"
check = "$SPINDLE_CHECKS/verify.sh"

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["p1/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["p2/**"]
`
	c.add(Draft{
		ID: "multi",
		Files: []File{
			{Path: tasksDir + "/multi/task.toml", Data: []byte(taskTOML)},
			{Path: tasksDir + "/multi/spec.md", Data: []byte("# Spec\n")},
			{Path: tasksDir + "/multi/checks/verify.sh", Data: []byte("#!/bin/sh\nexit 0\n"), Exec: true},
		},
	})
	work := c.builder("multi", map[string]string{"p1/a.txt": "v1\n", "p2/b.txt": "v1\n"})
	st := c.state()
	tk, _ := task.Parse(st.Folders[0])
	part1, _ := tk.HumanCondition("p1")

	// Land part p1 with a distinctive message.
	p1Commit, err := c.PartCandidate(context.Background(), st, Claim{
		ID: "multi", Commit: work, Date: day, Message: "p1 approved summary\n\nInterface:\nP1API",
	}, part1)
	if err != nil {
		t.Fatalf("PartCandidate(p1): %v", err)
	}
	if err := c.PushTrunk(context.Background(), p1Commit); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Land full task (closes multi as done, recording p2 approved + multi done).
	fullCommit := c.candidate("multi", work)
	if err := c.PushTrunk(context.Background(), fullCommit); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Pack closed files into docs/spindle/closed.tsv before reopening!
	if _, n, err := c.PackClosed(context.Background(), 1); err != nil || n != 1 {
		t.Fatalf("PackClosed = (%d, %v), want (1, nil)", n, err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Reopen p2 after PackClosed: restores task.toml, spec.md, AND executable checks/verify.sh!
	reopen1, err := c.Commit(context.Background(), func(cur State) (Change, error) {
		ch, wasClosed, err := c.Reopen(context.Background(), cur, "multi", "p2", "fix p2", day)
		if err != nil {
			return Change{}, err
		}
		if !wasClosed {
			t.Error("expected wasClosed=true on first reopen")
		}
		return ch, nil
	})
	if err != nil {
		t.Fatalf("first Reopen after pack: %v", err)
	}
	if got := c.git("ls-tree", reopen1, tasksDir+"/multi/checks/verify.sh"); !strings.HasPrefix(got, "100755 blob ") {
		t.Fatalf("reopen did not restore executable checks/verify.sh: %q", got)
	}

	// ClosingMessage for sibling multi/p1 must STILL find the p1 approval commit,
	// NOT the later multi/p2 reopen commit!
	msg, err := c.ClosingMessage(context.Background(), reopen1, "multi/p1")
	if err != nil {
		t.Fatalf("ClosingMessage(multi/p1): %v", err)
	}
	if !strings.Contains(msg, "P1API") {
		t.Errorf("ClosingMessage(multi/p1) = %q, want message containing P1API (not shadowed by p2 reopen)", msg)
	}

	// Reopen a second condition (p1) while task is already open!
	if _, err := c.Commit(context.Background(), func(cur State) (Change, error) {
		ch, wasClosed, err := c.Reopen(context.Background(), cur, "multi", "p1", "also fix p1", day)
		if err != nil {
			return Change{}, err
		}
		if wasClosed {
			t.Error("expected wasClosed=false on open task reopen")
		}
		return ch, nil
	}); err != nil {
		t.Fatalf("second Reopen while open: %v", err)
	}

	// CloseMissing on a task whose folder vanished while it has reopened/approved lines
	// must preserve the earlier unpacked lines and append cancelled.
	stNow := c.state()
	stMissing := stNow
	stMissing.Folders = nil // simulate folder deleted without closing
	ch, err := stMissing.CloseMissing("multi", day)
	if err != nil {
		t.Fatalf("CloseMissing with reopened lines: %v", err)
	}
	gotData := string(ch.Put[0].Data)
	if !strings.Contains(gotData, "\tmulti/p2\treopened\t") || !strings.Contains(gotData, "\tmulti/p1\treopened\t") || !strings.Contains(gotData, "\tmulti\tcancelled\t") {
		t.Errorf("CloseMissing did not preserve prior lines + append cancelled:\n%s", gotData)
	}
}

func TestCombineCandidates(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	base := c.add(draft("a"), draft("b"))
	workA := c.builder("a", map[string]string{"a.txt": "from a\n"})
	workB := c.builder("b", map[string]string{"b.txt": "from b\n"})
	head := c.git("status", "--porcelain=v2", "--branch")

	state := c.state()
	commit, err := c.CombineCandidates(ctx, state, []Claim{
		{ID: "a", Commit: workA, Date: day, Message: "a"},
		{ID: "b", Commit: workB, Date: day, Message: "b"},
	}, "Group auth: a; b\n\nTask: a\nTask: b\n")
	if err != nil {
		t.Fatalf("CombineCandidates: %v", err)
	}
	if got := c.git("rev-parse", commit+"^@"); got != base {
		t.Errorf("parents = %s, want only trunk %s", got, base)
	}
	if got := c.git("show", commit+":a.txt"); got != "from a" {
		t.Errorf("a.txt = %q, want %q", got, "from a")
	}
	if got := c.git("show", commit+":b.txt"); got != "from b" {
		t.Errorf("b.txt = %q, want %q", got, "from b")
	}
	after, err := c.Read(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Folders) != 0 || len(after.Closed) != 2 {
		t.Fatalf("after CombineCandidates: folders=%d closed=%d, want 0 and 2", len(after.Folders), len(after.Closed))
	}
	ids, err := c.GroupCommitTasks(ctx, commit)
	if err != nil {
		t.Fatalf("GroupCommitTasks: %v", err)
	}
	if !slices.Equal(ids, []string{"a", "b"}) {
		t.Errorf("GroupCommitTasks = %v, want [a b]", ids)
	}
	if c.git("status", "--porcelain=v2", "--branch") != head {
		t.Error("checkout changed during CombineCandidates")
	}

	// Conflicting candidates in the same group return *ConflictError cleanly.
	s2 := newServer(t)
	c2 := s2.clone()
	c2.add(draft("x"), draft("y"))
	workX := c2.builder("x", map[string]string{"app.txt": "from x\ntwo\nthree\n"})
	workY := c2.builder("y", map[string]string{"app.txt": "from y\ntwo\nthree\n"})
	_, err = c2.CombineCandidates(ctx, c2.state(), []Claim{
		{ID: "x", Commit: workX, Date: day, Message: "x"},
		{ID: "y", Commit: workY, Date: day, Message: "y"},
	}, "combined")
	var conflict *ConflictError
	if !errors.As(err, &conflict) || !slices.Equal(conflict.Files, []string{"app.txt"}) {
		t.Fatalf("conflict err = %v, want *ConflictError in app.txt", err)
	}
}

func TestGroupBranchPushDeleteLookup(t *testing.T) {
	ctx := context.Background()
	if got := GroupCandidateBranch("auth-v2"); got != "spindle-group/auth-v2" {
		t.Fatalf("GroupCandidateBranch = %q", got)
	}
	if g, ok := GroupCandidateID("spindle-group/auth-v2"); !ok || g != "auth-v2" {
		t.Fatalf("GroupCandidateID = (%q, %v)", g, ok)
	}
	if _, ok := GroupCandidateID("spindle-ready/auth-v2"); ok {
		t.Fatal("GroupCandidateID matched spindle-ready/")
	}

	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))
	workA := c.builder("a", map[string]string{"a.txt": "a\n"})
	workB := c.builder("b", map[string]string{"b.txt": "b\n"})
	gCommit, err := c.CombineCandidates(ctx, c.state(), []Claim{
		{ID: "a", Commit: workA, Date: day},
		{ID: "b", Commit: workB, Date: day},
	}, "group commit")
	if err != nil {
		t.Fatal(err)
	}

	branch := GroupCandidateBranch("auth-v2")
	if err := c.PushBranch(ctx, branch, gCommit); err != nil {
		t.Fatalf("PushBranch(%s): %v", branch, err)
	}
	groups, err := c.GroupCandidates(ctx)
	if err != nil {
		t.Fatalf("GroupCandidates: %v", err)
	}
	if groups["auth-v2"] != gCommit {
		t.Fatalf("GroupCandidates = %+v, want auth-v2 -> %s", groups, gCommit)
	}
	if err := c.DeleteBranch(ctx, branch); err != nil {
		t.Fatalf("DeleteBranch(%s): %v", branch, err)
	}
	groups, err = c.GroupCandidates(ctx)
	if err != nil {
		t.Fatalf("GroupCandidates after delete: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("GroupCandidates after delete = %+v, want empty", groups)
	}

	// IsAncestor on an unfetched/nonexistent commit SHA must return (false, nil),
	// never git exit 128.
	missingSHA := strings.Repeat("f", 40)
	anc, err := c.IsAncestor(ctx, missingSHA, c.state().Commit)
	if err != nil || anc {
		t.Fatalf("IsAncestor(missing) = (%v, %v), want (false, nil)", anc, err)
	}
}
