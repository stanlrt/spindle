package trunk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/testutil"
)

func TestBranches(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	one, two := c.builder("a", map[string]string{"x": "1"}), c.builder("b", map[string]string{"x": "2"})
	branch := CandidateBranch("a")
	tip := func() string { return s.git("for-each-ref", "--format=%(objectname)", "refs/heads/"+branch) }

	// The second commit does not follow from the first, and each step repeats.
	for _, commit := range []string{one, one, two, two, one} {
		if err := c.PushBranch(ctx, branch, commit); err != nil || tip() != commit {
			t.Fatalf("branch is %s, %v; want %s", tip(), err, commit)
		}
	}
	if c.git("rev-parse", BuilderBranch("a")) != one || c.git("branch", "--list", branch) != "" {
		t.Error("a local branch changed")
	}

	for _, theirs := range []string{"release/2", BuilderBranch("a")} {
		if c.PushBranch(ctx, theirs, two) == nil || c.DeleteBranch(ctx, theirs) == nil {
			t.Errorf("%s may be overwritten or deleted", theirs)
		}
	}

	s.hook("true")
	var refused *RefusedError
	if err := c.PushBranch(ctx, branch, two); !errors.As(err, &refused) || !strings.Contains(refused.Reason, "protected by the rules") {
		t.Errorf("err = %v, want the refusal", err)
	}
	if err := c.DeleteBranch(ctx, branch); !errors.As(err, &refused) || tip() != one {
		t.Errorf("err = %v, want the refusal", err)
	}
	s.hook("false")
	for range 2 {
		if err := c.DeleteBranch(ctx, branch); err != nil || tip() != "" {
			t.Errorf("branch is %q, %v; want it gone", tip(), err)
		}
	}
	if err := os.Rename(s.dir, s.dir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := c.PushBranch(ctx, branch, two); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("err = %v, want ErrNoAnswer", err)
	}
}

// TestBranchMovedByOthers changes the branch between the look at it and the
// first push.
func TestBranchMovedByOthers(t *testing.T) {
	for _, tc := range []struct {
		name string
		ours bool
	}{{"a person", false}, {"an earlier try", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			one, two := c.builder("a", map[string]string{"x": "1"}), c.builder("b", map[string]string{"x": "2"})
			branch := CandidateBranch("a")
			c.git("push", "-q", "origin", one+":refs/heads/held")
			if tc.ours {
				c.git("update-ref", keptPrefix+"a/"+one, one)
			}
			log := filepath.Join(t.TempDir(), "log")
			t.Setenv("GIT_LOG", log)
			t.Setenv("SERVER", s.dir)
			wrapGit(t, `case " $* " in *" push "*) if [ ! -e "$GIT_LOG" ]; then "$REAL_GIT" -C "$SERVER" update-ref refs/heads/`+branch+` `+one+`; fi; echo push >> "$GIT_LOG";; esac`)
			err := c.PushBranch(context.Background(), branch, two)
			data, _ := os.ReadFile(log)
			got, pushes := s.git("rev-parse", branch), len(lines(string(data)))
			if tc.ours {
				if err != nil || got != two || pushes != 2 {
					t.Errorf("branch = %s after %d pushes, %v; want %s after 2", got, pushes, err, two)
				}
				return
			}
			var taken *TakenError
			if !errors.As(err, &taken) || taken.Commit != one || got != one || pushes != 1 {
				t.Errorf("branch = %s after %d pushes, %v; want the commit %s to stay and to be named", got, pushes, err, one)
			}
		})
	}
}

// TestBranchKeepsWorkOfOthers has a person who pushes a fix to the branch of a
// candidate.
func TestBranchKeepsWorkOfOthers(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	mine, next := c.builder("a", map[string]string{"x": "1"}), c.builder("b", map[string]string{"x": "2"})
	branch := CandidateBranch("a")
	if err := c.PushBranch(ctx, branch, mine); err != nil {
		t.Fatal(err)
	}
	fix := testutil.RunGit(t, s.dir, "commit-tree", "-p", mine, "-m", "fix", mine+"^{tree}")
	s.git("update-ref", "refs/heads/"+branch, fix)
	for name, err := range map[string]error{"push": c.PushBranch(ctx, branch, next), "delete": c.DeleteBranch(ctx, branch)} {
		var taken *TakenError
		if !errors.As(err, &taken) || !strings.Contains(err.Error(), fix) || !strings.Contains(err.Error(), "git push origin --delete "+branch) {
			t.Errorf("%s: err = %v, want one that names %s and the way out", name, err, fix)
		}
	}
	if got := s.git("rev-parse", branch); got != fix {
		t.Errorf("branch = %s, want %s", got, fix)
	}
	// The printed command helps.
	c.git("push", "-q", "origin", "--delete", branch)
	if err := c.PushBranch(ctx, branch, next); err != nil || s.git("rev-parse", branch) != next {
		t.Errorf("err = %v, want the new candidate", err)
	}
}

// TestBranchWithLandedCommit has a person who adds a commit to the branch of a
// candidate and then brings both to trunk. Nothing is left to protect.
func TestBranchWithLandedCommit(t *testing.T) {
	ctx := context.Background()
	branch := CandidateBranch("a")
	for name, change := range map[string]func(c *clone, next string) error{
		"push":   func(c *clone, next string) error { return c.PushBranch(ctx, branch, next) },
		"delete": func(c *clone, _ string) error { return c.DeleteBranch(ctx, branch) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			c.add(draft("a"))
			mine, next := c.builder("a", map[string]string{"x": "1"}), c.builder("b", map[string]string{"x": "2"})
			if err := c.PushBranch(ctx, branch, mine); err != nil {
				t.Fatal(err)
			}
			fix := testutil.RunGit(t, s.dir, "commit-tree", "-p", mine, "-m", "fix", mine+"^{tree}")
			s.git("update-ref", "refs/heads/"+branch, fix)
			s.git("update-ref", "refs/heads/release/2", fix)
			// The local copy of trunk is still the old one.
			if err := change(c, next); err != nil {
				t.Errorf("err = %v, want a branch that is free", err)
			}
		})
	}
}

// TestBranchAfterLostAnswer pushes a candidate whose arrival nobody hears of,
// as after a crash, and then the next one. Every candidate stays known until
// the task is closed.
func TestBranchAfterLostAnswer(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"))
	branch := CandidateBranch("a")
	var commits []string
	for _, id := range []string{"a", "b", "c"} {
		commits = append(commits, c.builder(id, map[string]string{"x": id}))
	}
	if err := c.PushBranch(ctx, branch, commits[0]); err != nil {
		t.Fatal(err)
	}
	t.Run("lost", func(t *testing.T) {
		wrapGit(t, `case " $* " in *" push "*) "$REAL_GIT" "$@" > /dev/null; exit 1;; esac`)
		if err := c.PushBranch(ctx, branch, commits[1]); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("err = %v, want ErrNoAnswer", err)
		}
	})
	if got := s.git("rev-parse", branch); got != commits[1] {
		t.Fatalf("branch = %s, want %s", got, commits[1])
	}
	if err := c.PushBranch(ctx, branch, commits[2]); err != nil || s.git("rev-parse", branch) != commits[2] {
		t.Errorf("err = %v, want the last candidate", err)
	}
	if err := c.DeleteBranch(ctx, branch); err != nil {
		t.Fatal(err)
	}
	slices.Sort(commits)
	if kept, err := c.kept(ctx, "a"); err != nil || !slices.Equal(kept, commits) {
		t.Errorf("kept = %q, %v; want all candidates %q of the open task", kept, err, commits)
	}
	c.closeTask("a")
	if err := c.DeleteBranch(ctx, branch); err != nil {
		t.Fatal(err)
	}
	if left := c.git("for-each-ref", "refs/spindle"); left != "" {
		t.Errorf("left after the deletion: %s", left)
	}
}

// TestBranchArrivesAfterDeletion has an interrupted push that reaches the
// server only after the branch was deleted.
func TestBranchArrivesAfterDeletion(t *testing.T) {
	ctx := context.Background()
	branch := CandidateBranch("a")
	for name, next := range map[string]func(c *clone, commit string) error{
		"push":   func(c *clone, commit string) error { return c.PushBranch(ctx, branch, commit) },
		"delete": func(c *clone, _ string) error { return c.DeleteBranch(ctx, branch) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			c := s.clone()
			c.add(draft("a"))
			one, two := c.builder("a", map[string]string{"x": "1"}), c.builder("b", map[string]string{"x": "2"})
			c.git("push", "-q", "origin", one+":refs/heads/held") // the server has its objects
			t.Run("interrupted", func(t *testing.T) {
				wrapGit(t, `case " $* " in *" push "*) exit 1;; esac`)
				if err := c.PushBranch(ctx, branch, one); !errors.Is(err, ErrNoAnswer) {
					t.Fatalf("err = %v, want ErrNoAnswer", err)
				}
			})
			if err := c.DeleteBranch(ctx, branch); err != nil {
				t.Fatal(err)
			}
			s.git("update-ref", "refs/heads/"+branch, one)
			if err := next(c, two); err != nil {
				t.Errorf("err = %v, want the late commit to count as ours", err)
			}
		})
	}
}

// TestCandidateOutlivesGC has a clone that fetches only trunk, so no ref of git
// itself keeps a pushed candidate.
func TestCandidateOutlivesGC(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.git("config", "remote.origin.fetch", "+refs/heads/release/2:refs/remotes/origin/release/2")
	c.add(draft("a"))
	fine := c.builder("b", map[string]string{"b": "b"})
	candidate := c.candidate("a", c.builder("a", map[string]string{"x": "1"}))
	if err := c.PushBranch(ctx, CandidateBranch("a"), candidate); err != nil {
		t.Fatal(err)
	}
	c.git("reflog", "expire", "--expire=now", "--all")
	c.git("gc", "-q", "--prune=now")
	merges, err := c.Merges(ctx, c.state().Commit, []string{candidate, fine})
	if err != nil || merges[0].Err() != nil || merges[1].Err() != nil {
		t.Errorf("merges = %+v, %v; want two clean ones", merges, err)
	}
}

func TestCandidates(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	if got, err := c.Candidates(ctx); err != nil || len(got) != 0 {
		t.Errorf("candidates = %v, %v; want none", got, err)
	}
	one := c.builder("a", map[string]string{"x": "1"})
	c.git("push", "-q", "origin", one+":refs/heads/"+CandidateBranch("a"), one+":refs/heads/x/"+CandidateBranch("b"), one+":refs/heads/c")
	if got, err := c.Candidates(ctx); err != nil || len(got) != 1 || got["a"] != one {
		t.Errorf("candidates = %v, %v; want only a", got, err)
	}
}
