package trunk

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
)

// TestGuard has something of others in the way of a change. Each time, trunk
// must stay as it is, and the error must name the path and the reason.
func TestGuard(t *testing.T) {
	add := func(State) (Change, error) { return Add("docs: add", draft("a")), nil }
	cancel := func(s State) (Change, error) { return s.Close("old", task.Cancelled, day) }
	put := func(path string) func(State) (Change, error) {
		return func(State) (Change, error) { return Change{Message: "m", Put: []File{{Path: path}}}, nil }
	}
	for _, tc := range []struct {
		name, mode, path string
		build            func(State) (Change, error)
		reason           string
	}{
		{"symlink", "120000", "docs", put("docs/a/b.txt"), "it is a symlink, and docs/a/b.txt needs a folder there"},
		{"submodule", "160000", "docs", put("docs/a/b.txt"), "it is a submodule, and docs/a/b.txt needs a folder there"},
		{"file", "100644", "docs", put("docs/a/b.txt"), "it is a file, and docs/a/b.txt needs a folder there"},
		{"program", "100755", "docs", put("docs/b.txt"), "it is a file, and docs/b.txt needs a folder there"},
		{"folder", "100644", "docs/a/b.txt", put("docs/a"), "it is in the folder docs/a, and a file must go there"},
		{"last path of trunk", "120000", "zzz", put("zzz/a/b.txt"), "it is a symlink, and zzz/a/b.txt needs a folder there"},
		{"parent of the tasks", "120000", tasksDir, add, "it is a symlink, and " + tasksDir + "/a/task.toml needs a folder there"},
		{"parent of the closed tasks", "160000", closedDir, cancel, "it is a submodule, and " + closedDir + "/old.tsv needs a folder there"},
		{"folder for a closing file", "100644", closedDir + "/old.tsv/x", cancel, "it is in the folder " + closedDir + "/old.tsv, and a file must go there"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			if strings.HasPrefix(tc.path, closedDir) { // there must be a task to close
				c.add(draft("old"))
			}
			c.entry(tc.mode, tc.path)
			hideSubmodule(c, tc.path)
			before := s.tip()
			_, err := c.Commit(context.Background(), tc.build)
			var displaced *DisplacedError
			if !errors.As(err, &displaced) || displaced.Path != tc.path || !strings.HasPrefix(displaced.Reason, tc.reason) {
				t.Errorf("err = %v, want one that names %s and says %q", err, tc.path, tc.reason)
			}
			if s.tip() != before {
				t.Errorf("trunk changed: %s", s.git("diff", "--raw", before, "release/2"))
			}
		})
	}
}

// TestGuardOfCandidate has a builder who put a file where the closing edit
// needs a folder.
func TestGuardOfCandidate(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"))
	work := c.builder("a", map[string]string{closedDir: "x\n"})
	commit, err := c.Candidate(context.Background(), c.state(), Claim{ID: "a", Commit: work, Date: day, Message: "m"})
	var displaced *DisplacedError
	if !errors.As(err, &displaced) || displaced.Path != closedDir {
		t.Errorf("candidate = %s, %v; want an error that names %s", commit, err, closedDir)
	}
}

// TestGuardAllows has changes that name everything they touch.
func TestGuardAllows(t *testing.T) {
	for _, mode := range []string{"120000", "160000", "100644"} {
		s := newServer(t)
		c := s.clone()
		c.entry(mode, "docs")
		if _, err := c.Commit(context.Background(), func(State) (Change, error) {
			return Change{Message: "m", Remove: []string{"docs"}, Put: []File{{Path: "docs/a/b.txt"}}}, nil
		}); err != nil {
			t.Errorf("%s: %v", mode, err)
		}
		if got, want := s.files(), []string{"app.txt", "docs/a/b.txt", "other.txt"}; !slices.Equal(got, want) {
			t.Errorf("%s: files = %q, want %q", mode, got, want)
		}
	}
}

// TestGuardAndLetterCase has paths that differ from those of spindle only in
// upper and lower case. For git they are other paths, so all of them stay.
func TestGuardAndLetterCase(t *testing.T) {
	for _, ignore := range []string{"true", "false"} {
		s := newServer(t)
		c := s.clone()
		c.git("config", "core.ignoreCase", ignore)
		others := []string{"Docs", "docs/Spindle", "docs/spindle/tasks/A/task.toml", "docs/spindle/closed/A.tsv"}
		for _, path := range others {
			c.entry("120000", path)
		}
		before := s.git("ls-tree", "-r", "release/2")
		c.add(draft("a"))
		c.closeTask("a")
		after := s.git("ls-tree", "-r", "release/2")
		for _, row := range lines(before) {
			if !slices.Contains(lines(after), row) {
				t.Errorf("ignoreCase=%s: trunk lost %s", ignore, row)
			}
		}
		if got := len(lines(after)) - len(lines(before)); got != 1 {
			t.Errorf("ignoreCase=%s: trunk has %d more files, want only the closing file:\n%s", ignore, got, after)
		}
	}
}

// TestGuardMatchesLetterCase loses a path whose name differs from the change only
// in upper and lower case. That is not the path that the change names.
func TestGuardMatchesLetterCase(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	c.entry("120000", "Docs")
	c.entry("120000", "Lib/x")
	with, without := c.git("rev-parse", "HEAD^{tree}"), c.git("rev-parse", "HEAD~2^{tree}")
	for _, change := range []Change{
		{Remove: []string{"docs", "Lib"}},
		{Put: []File{{Path: "docs"}}, Remove: []string{"Lib"}},
	} {
		var displaced *DisplacedError
		if err := c.guard(context.Background(), with, without, change); !errors.As(err, &displaced) || displaced.Path != "Docs" {
			t.Errorf("%+v: err = %v, want one that names Docs", change, err)
		}
	}
	if err := c.guard(context.Background(), with, without, Change{Remove: []string{"Docs", "Lib"}}); err != nil {
		t.Errorf("err = %v, want none for paths that the change names", err)
	}
}

// replaceTrunk makes git read trunk without the file other.txt in this clone,
// while the server still has it. kind says which object is replaced.
func (c *clone) replaceTrunk(kind string) {
	c.t.Helper()
	tip := c.git("rev-parse", "origin/release/2")
	c.git("reset", "-q", "--hard", tip)
	c.git("rm", "-q", "--cached", "other.txt")
	tree := c.git("write-tree")
	switch kind {
	case "commit":
		c.git("replace", tip, c.git("commit-tree", tree, "-m", "init"))
	case "tree":
		c.git("replace", tip+"^{tree}", tree)
	default:
		c.t.Fatalf("unknown kind %q", kind)
	}
	if got := c.git("ls-tree", "--name-only", tip); got != "app.txt" {
		c.t.Fatalf("git reads the files %q through the replacement, want app.txt", got)
	}
}

// TestCommitOnReplacedTrunk has a replacement that lacks a file of trunk. The
// commit goes to the server, which knows no replacement, so the file must stay.
func TestCommitOnReplacedTrunk(t *testing.T) {
	for _, kind := range []string{"commit", "tree"} {
		t.Run(kind, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			c.replaceTrunk(kind)
			if _, err := c.Commit(context.Background(), func(State) (Change, error) {
				return Change{Message: "m", Put: []File{{Path: "new.txt"}}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if got, want := s.files(), []string{"app.txt", "new.txt", "other.txt"}; !slices.Equal(got, want) {
				t.Errorf("files on the server = %q, want %q", got, want)
			}
		})
	}
}

// TestChangedOnReplacedTrunk has the same replacements. Changed must say what
// the branch does to the trunk of the server.
func TestChangedOnReplacedTrunk(t *testing.T) {
	for _, kind := range []string{"commit", "tree"} {
		t.Run(kind, func(t *testing.T) {
			c := newServer(t).clone()
			adds := c.builder("a", map[string]string{"mine.txt": "x\n"})
			removes := c.builder("b", nil, "other.txt")
			c.replaceTrunk(kind)
			if m := c.merge(adds); m.Err() != nil || !slices.Equal(m.Changed, []string{"mine.txt"}) {
				t.Errorf("the branch that adds mine.txt changes %q, %v", m.Changed, m.Err())
			}
			if m := c.merge(removes); m.Err() != nil || !slices.Equal(m.Changed, []string{"other.txt"}) {
				t.Errorf("the branch that removes other.txt changes %q, %v", m.Changed, m.Err())
			}
		})
	}
}
