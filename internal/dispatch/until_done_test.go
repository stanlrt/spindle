package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

func TestServeUntilDoneExitsWhenAllTasksLandIncludingDependents(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 2\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")
	w.EnableDirectLand = true
	w.save()

	w.play("first", w.builds("first"))
	w.play("second", w.builds("second"))
	w.addSerial(
		plan{id: "first"},
		plan{id: "second", needs: []string{"first"}},
	)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := w.open().ServeUntilDone(ctx); err != nil {
		t.Fatalf("ServeUntilDone: %v", err)
	}

	// Both tasks must have landed (not exited prematurely after `first` finished!).
	w.fetch()
	for _, id := range []string{"first", "second"} {
		if got := w.git("show", "origin/main:"+id+".txt"); got != "work on "+id {
			t.Errorf("%s.txt on trunk = %q, want %q", id, got, "work on "+id)
		}
	}
	if left := w.git("ls-tree", "-r", "--name-only", "origin/main", "docs/spindle/tasks/"); left != "" {
		t.Errorf("open tasks remain after ServeUntilDone: %s", left)
	}
	b, err := w.open().Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if b.Busy() {
		t.Errorf("expected empty/settled board after all tasks landed, got open=%d records=%d", b.open, len(b.Records))
	}
}

func TestServeUntilDoneExitsWhenRemainingWaitForPerson(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	// One task will publish a PR (MergeReady waiting for human merge),
	// one task will block asking a person, and one is a Stub.
	w.play("pr-task", w.held(commit("pr-task.txt"), w.finish("pr-task.txt")))
	w.play("ask-task", w.script(w.block("which API version?")))

	stubDir := filepath.Join(t.TempDir(), "future-stub")
	write(t, filepath.Join(stubDir, "task.toml"), "title = \"Future stub\"\n")

	w.add(plan{id: "pr-task"}, plan{id: "ask-task"})
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{stubDir}, SkipCheckVerify: true}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- w.open().ServeUntilDone(ctx)
	}()

	// Wait until pr-task is actively Building and ask-task is Blocked.
	w.reaches("pr-task", lifecycle.Building)
	w.reaches("ask-task", lifecycle.Blocked)

	// ServeUntilDone MUST NOT exit while pr-task is still Building!
	select {
	case err := <-doneCh:
		t.Fatalf("ServeUntilDone exited prematurely while pr-task was Building: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	// Release pr-task so it finishes and publishes its PR.
	w.release("pr-task")

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("ServeUntilDone returned error: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ServeUntilDone did not exit after all tasks settled on human waits")
	}

	recPR := w.record("pr-task")
	if recPR.State != lifecycle.MergeReady || recPR.Candidate == nil || recPR.Candidate.Ref == "" {
		t.Errorf("pr-task state = %s candidate = %+v, want published MergeReady", recPR.State, recPR.Candidate)
	}
	recAsk := w.record("ask-task")
	if recAsk.State != lifecycle.Blocked {
		t.Errorf("ask-task state = %s, want Blocked", recAsk.State)
	}
}

func TestServeUntilDoneDoesNotExitBeforeDependentStartsAfterDirectLand(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 1\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")
	w.EnableDirectLand = true
	w.save()

	w.play("a", w.builds("a"))
	w.play("b", w.script(w.block("need confirm")))
	w.addSerial(plan{id: "a"}, plan{id: "b", needs: []string{"a"}})

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := w.open().ServeUntilDone(ctx); err != nil {
		t.Fatalf("ServeUntilDone: %v", err)
	}
	if recB := w.record("b"); recB.State != lifecycle.Blocked {
		t.Fatalf("task b state = %s, want Blocked (must have run after a landed)", recB.State)
	}
	if len(w.runs("a")) != 1 || len(w.runs("b")) != 1 {
		t.Errorf("runs: a=%d b=%d, want 1 and 1", len(w.runs("a")), len(w.runs("b")))
	}
	_ = fake.Step{}
}

func TestServeUntilDoneExitsWithPlannedRecordHoldingCorrections(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	w.play("parent", w.script(w.block("need human answer")))
	w.addSerial(
		plan{id: "parent"},
		plan{id: "child", needs: []string{"parent"}},
	)

	// Seed a Planned record for `child` that holds Corrections (e.g., a pre-start
	// note/correction) with empty Refusal while `child` waits on `parent`.
	recDir := filepath.Join(w.Repo, ".git", "spindle", "tasks")
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planned := lifecycle.Record{
		Schema: 1,
		Task:   "child",
		State:  lifecycle.Planned,
		Corrections: []lifecycle.Message{
			{Kind: lifecycle.FromReply, Text: "use v2 schema", At: time.Now()},
		},
	}
	data, err := json.Marshal(planned)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "child.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.open().ServeUntilDone(ctx); err != nil {
		t.Fatalf("ServeUntilDone hung or failed with Planned+Corrections record: %v", err)
	}
	if rec := w.record("parent"); rec.State != lifecycle.Blocked {
		t.Fatalf("parent state = %s, want Blocked", rec.State)
	}
	if rec := w.record("child"); rec.State != lifecycle.Planned {
		t.Fatalf("child state = %s, want Planned", rec.State)
	}
}
