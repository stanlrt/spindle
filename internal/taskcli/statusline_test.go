package taskcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/testutil"
)

func writeTaskRecord(t *testing.T, repoDir, taskID string, state lifecycle.State) {
	t.Helper()
	tasksDir := filepath.Join(repoDir, ".git", "spindle", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := lifecycle.Record{
		Schema: 1,
		Task:   taskID,
		State:  state,
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, taskID+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStatuslineSegment(t *testing.T) {
	lookup := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	t.Run("non-git directory prints nothing", func(t *testing.T) {
		if got := StatuslineSegment(context.Background(), t.TempDir(), lookup(nil)); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("git repo without control.toml prints nothing", func(t *testing.T) {
		repo := initNudgeRepo(t)
		if got := StatuslineSegment(context.Background(), repo, lookup(nil)); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("spindle repo with no active records prints ready", func(t *testing.T) {
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"claude\"\n")
		if got := StatuslineSegment(context.Background(), repo, lookup(nil)); got != "spindle: ready" {
			t.Fatalf("got %q, want %q", got, "spindle: ready")
		}
	})

	t.Run("spindle repo with active tasks formats compact counts", func(t *testing.T) {
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"claude\"\n")
		writeTaskRecord(t, repo, "t1", lifecycle.Building)
		writeTaskRecord(t, repo, "t2", lifecycle.Building)
		writeTaskRecord(t, repo, "t3", lifecycle.Reviewing)
		writeTaskRecord(t, repo, "t4", lifecycle.Done)

		if got := StatuslineSegment(context.Background(), repo, lookup(nil)); got != "spindle: 2 building · 1 review" {
			t.Fatalf("got %q, want %q", got, "spindle: 2 building · 1 review")
		}
		if got := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"SPINDLE_ASCII": "1"})); got != "spindle: 2 building | 1 review" {
			t.Fatalf("ascii got %q, want %q", got, "spindle: 2 building | 1 review")
		}
	})

	t.Run("spindle repo with merge-ready blocked and unreadable records", func(t *testing.T) {
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"claude\"\n")
		writeTaskRecord(t, repo, "m1", lifecycle.MergeReady)
		writeTaskRecord(t, repo, "b1", lifecycle.Blocked)
		writeTestFile(t, filepath.Join(repo, ".git/spindle/tasks/broken.json"), `{"schema":999,"task":"broken","state":"building"}`)

		want := "spindle: 1 merge-ready · 1 blocked · 1 unreadable"
		if got := StatuslineSegment(context.Background(), repo, lookup(nil)); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("linked worktree reads shared task store", func(t *testing.T) {
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, "docs/spindle/control.toml"), "[profiles.big]\nharness = \"claude\"\n")
		testutil.RunGit(t, repo, "add", "-A")
		testutil.RunGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
		wt := filepath.Join(t.TempDir(), "wt")
		testutil.RunGit(t, repo, "worktree", "add", "-q", "-b", "task-wt", wt)
		writeTaskRecord(t, repo, "t1", lifecycle.Checking)

		if got := StatuslineSegment(context.Background(), wt, lookup(nil)); got != "spindle: 1 checking" {
			t.Fatalf("worktree got %q, want %q", got, "spindle: 1 checking")
		}
	})
}
