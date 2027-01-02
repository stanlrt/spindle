package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func writeLocalTaskRecord(t *testing.T, repo *Repo, rec lifecycle.Record) {
	t.Helper()
	tasksDir := filepath.Join(repo.StoreDir(), "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec.Schema == 0 {
		rec.Schema = 1
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, rec.Task+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCancelImmediatelyUpdatesLocalFSMWithoutServe(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})

	repo := w.open()
	writeLocalTaskRecord(t, repo, lifecycle.Record{
		Task:      "a",
		State:     lifecycle.Blocked,
		BlockedIn: lifecycle.Building,
		Reason:    "waiting for human input",
		Worktree:  w.worktree("a"),
		Branch:    "spindle/a",
	})

	// Before cancel, Board sees the task as Blocked.
	before, err := repo.Board(context.Background())
	if err != nil {
		t.Fatalf("Board before cancel: %v", err)
	}
	if len(before.Records) != 1 || before.Records[0].State != lifecycle.Blocked {
		t.Fatalf("before cancel records = %+v, want 1 Blocked record", before.Records)
	}

	// Cancel without spindle serve running.
	outcome, err := repo.Cancel(context.Background(), "a")
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if outcome != CancelledOnTrunk {
		t.Fatalf("Cancel outcome = %v, want CancelledOnTrunk", outcome)
	}

	// Local store record must immediately be Cancelled with Reason cleared and Cleanup queued.
	rec, err := repo.Store().Record("a")
	if err != nil {
		t.Fatalf("Store().Record: %v", err)
	}
	if rec.State != lifecycle.Cancelled {
		t.Fatalf("record state = %q, want %q", rec.State, lifecycle.Cancelled)
	}
	if rec.Reason != "" || rec.BlockedIn != "" {
		t.Fatalf("expected cleared block reason, got Reason=%q BlockedIn=%q", rec.Reason, rec.BlockedIn)
	}
	if _, hasCleanup := rec.Effect(lifecycle.Cleanup); !hasCleanup {
		t.Fatalf("expected Cleanup effect queued for spindle serve, got %+v", rec.Effects)
	}

	// Board immediately reflects the cancelled state and no longer lists the task as open.
	after, err := repo.Board(context.Background())
	if err != nil {
		t.Fatalf("Board after cancel: %v", err)
	}
	if after.Graph != nil {
		if _, open := after.Graph.Task("a"); open {
			t.Fatalf("cancelled task still open in Board.Graph")
		}
	}
	if len(after.Records) != 1 || after.Records[0].State != lifecycle.Cancelled {
		t.Fatalf("after cancel records = %+v, want 1 Cancelled record", after.Records)
	}
}

func TestCancelPreservesUnmergedCommitsForServeCleanup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("wip.txt"), w.block("need help?")))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	w.release("a")
	w.reaches("a", lifecycle.Blocked)
	stop()

	// Cancel while serve is stopped.
	repo := w.open()
	if _, err := repo.Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	rec, err := repo.Store().Record("a")
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if rec.State != lifecycle.Cancelled {
		t.Fatalf("state = %q, want Cancelled", rec.State)
	}
	// Worktree with unmerged commit must still exist (not deleted by Cancel).
	if _, err := os.Stat(filepath.Join(w.worktree("a"), "wip.txt")); err != nil {
		t.Fatalf("expected unmerged worktree file to be preserved before serve cleanup: %v", err)
	}

	// When serve runs later, cleanup detects and keeps the unmerged commit.
	w.serve()
	kept := w.when("a", "keeps unmerged commit", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Cancelled && strings.Contains(r.Kept, "commits that are not on trunk")
	})
	if kept.Kept == "" {
		t.Fatalf("expected Kept to explain unmerged commit, got %+v", kept)
	}
}

func TestCancelPlannedTaskDoesNotCreateSpuriousRecord(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})

	repo := w.open()
	if _, err := repo.Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	// No task record file should exist on disk for a task that never started.
	if _, err := os.Stat(filepath.Join(repo.StoreDir(), "tasks", "a.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no record file for never-started task, stat err = %v", err)
	}
	var refusal *lifecycle.Refusal
	if _, err := repo.Cancel(context.Background(), "a"); !errors.As(err, &refusal) {
		t.Fatalf("second Cancel = %v, want *lifecycle.Refusal", err)
	}
}

func TestCancelAlreadyClosedOnTrunkReconcilesLocalRecord(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})

	// Close "a" directly on trunk as Done (simulating out-of-band merge while serve is down).
	repo := w.open()
	tr, err := repo.openTrunk(context.Background())
	if err != nil {
		t.Fatalf("openTrunk: %v", err)
	}
	if _, err := tr.Commit(context.Background(), func(st trunk.State) (trunk.Change, error) {
		ch, cerr := st.Close("a", task.Done, repo.Now())
		ch.Message = "close a as done"
		return ch, cerr
	}); err != nil {
		t.Fatalf("tr.Commit close done: %v", err)
	}
	writeLocalTaskRecord(t, repo, lifecycle.Record{
		Task:      "a",
		State:     lifecycle.Blocked,
		BlockedIn: lifecycle.Checking,
		Reason:    "stale block",
	})

	outcome, err := repo.Cancel(context.Background(), "a")
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if outcome != AlreadyDoneOnTrunk {
		t.Fatalf("outcome = %v, want AlreadyDoneOnTrunk", outcome)
	}
	rec, err := repo.Store().Record("a")
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if rec.State != lifecycle.Done {
		t.Fatalf("state = %q, want Done", rec.State)
	}
}

func TestCancelUnreadableRecordSetsAsideImmediately(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})

	repo := w.open()
	tasksDir := filepath.Join(repo.StoreDir(), "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "a.json"), []byte(`{"schema":999,"task":"a","state":"building"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := repo.Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	rec, err := repo.Store().Record("a")
	if err != nil {
		t.Fatalf("Record after cancel: %v", err)
	}
	if rec.State != lifecycle.Cancelled {
		t.Fatalf("state = %q, want Cancelled", rec.State)
	}
	board, err := repo.Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	if len(board.Unreadable) != 0 {
		t.Fatalf("expected 0 unreadable records after cancel, got %d", len(board.Unreadable))
	}
}
