package land

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

func TestBatchRecordsBoundedFIFOAndPreservesRejected(t *testing.T) {
	bb := &BatchBackend{}
	bb.mu.Lock()
	for i := range maxRecords + 50 {
		key := fmt.Sprintf("task-%04d\x00sha-%04d", i, i)
		bb.putRecordLocked(key, storedRecord{Outcome: OutcomeLanded, Commit: "abc"})
	}
	if got := len(bb.records); got != maxRecords {
		t.Fatalf("len(records) = %d, want %d", got, maxRecords)
	}
	if got := len(bb.recordOrder); got != maxRecords {
		t.Fatalf("len(recordOrder) = %d, want %d", got, maxRecords)
	}
	// Oldest 50 entries were evicted FIFO; newest entry is present.
	if _, exists := bb.records["task-0000\x00sha-0000"]; exists {
		t.Errorf("oldest key should have been evicted")
	}
	newestKey := fmt.Sprintf("task-%04d\x00sha-%04d", maxRecords+49, maxRecords+49)
	if _, exists := bb.records[newestKey]; !exists {
		t.Errorf("newest key %q missing", newestKey)
	}

	// OutcomePending or OutcomeMoved must not overwrite an existing OutcomeRejected.
	rejKey := "culprit\x00sha-bad"
	bb.putRecordLocked(rejKey, storedRecord{Outcome: OutcomeRejected, Detail: "unit test failed"})
	bb.putRecordLocked(rejKey, storedRecord{Outcome: OutcomePending, Detail: "deferred"})
	bb.putRecordLocked(rejKey, storedRecord{Outcome: OutcomeMoved, Detail: "moved"})
	if got := bb.records[rejKey]; got.Outcome != OutcomeRejected || got.Detail != "unit test failed" {
		t.Errorf("rejected record overwritten: %+v", got)
	}
	bb.mu.Unlock()
}

func TestAssembleGroupDefersMidBisectConflictsWithoutRejectingValid(t *testing.T) {
	ctx := context.Background()
	testutil.GitEnv(t)

	remote := filepath.Join(t.TempDir(), "remote.git")
	dir := filepath.Join(t.TempDir(), "clone")
	testutil.RunGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", remote)
	seed := t.TempDir()
	testutil.RunGit(t, seed, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "shared.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, seed, "clone", "-q", remote, dir)

	repo, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := trunk.Open(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Commit(ctx, func(trunk.State) (trunk.Change, error) {
		return trunk.Add("add tasks",
			trunk.Draft{ID: "c", Files: []trunk.File{{Path: "docs/spindle/tasks/c/task.toml", Data: []byte("title = \"C\"\n")}}},
			trunk.Draft{ID: "d", Files: []trunk.File{{Path: "docs/spindle/tasks/d/task.toml", Data: []byte("title = \"D\"\n")}}},
		), nil
	}); err != nil {
		t.Fatal(err)
	}

	readState := func() trunk.State {
		t.Helper()
		if err := tr.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		tips, err := tr.Tips(ctx)
		if err != nil {
			t.Fatal(err)
		}
		st, err := tr.Read(ctx, tips.Trunk)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	makeCand := func(st trunk.State, id, file, content string) Candidate {
		t.Helper()
		wt := filepath.Join(t.TempDir(), "wt")
		testutil.RunGit(t, dir, "worktree", "add", "-q", "--detach", wt, st.Commit)
		if err := os.WriteFile(filepath.Join(wt, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, wt, "add", "-A")
		testutil.RunGit(t, wt, "commit", "-q", "-m", "work "+id)
		work := testutil.RunGit(t, wt, "rev-parse", "HEAD")
		commit, err := tr.Candidate(ctx, st, trunk.Claim{ID: id, Commit: work, Date: time.Now(), Message: id})
		if err != nil {
			t.Fatal(err)
		}
		return Candidate{ID: id, Commit: commit, Title: "Title " + id}
	}

	// Build right-half candidates c (edits shared.txt) and d (edits d.txt) on B0.
	st0 := readState()
	candC := makeCand(st0, "c", "shared.txt", "from c\n")
	candD := makeCand(st0, "d", "d.txt", "from d\n")

	// Advance trunk to B1 with a conflicting edit to shared.txt (simulating an
	// advanced currentBase during mid-bisect right-half replay).
	wt := filepath.Join(t.TempDir(), "b1")
	testutil.RunGit(t, dir, "worktree", "add", "-q", "--detach", wt, st0.Commit)
	if err := os.WriteFile(filepath.Join(wt, "shared.txt"), []byte("from left half\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, wt, "add", "-A")
	testutil.RunGit(t, wt, "commit", "-q", "-m", "left half")
	b1 := testutil.RunGit(t, wt, "rev-parse", "HEAD")
	if err := tr.PushTrunk(ctx, b1); err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(ctx); err != nil {
		t.Fatal(err)
	}

	// Drive landGroup directly with prebuiltTree="" on advanced base b1:
	// c conflicts with b1 and is cleanly deferred while d verifies and lands!
	bb := NewBatchBackend(tr, 4, func(_ context.Context, _ string) error { return nil })
	res := BatchResult{Outcomes: map[string]CandidateOutcome{}, TrunkTip: b1}
	currentBase := b1
	moved, err := bb.landGroup(ctx, repo, &currentBase, []Candidate{candC, candD}, "", &res, func(co CandidateOutcome) {
		res.Outcomes[co.Candidate.ID] = co
	})
	if err != nil || moved {
		t.Fatalf("landGroup = (moved=%v, err=%v), want (false, nil)", moved, err)
	}
	var ce *trunk.ConflictError
	if outC := res.Outcomes["c"]; outC.Outcome != OutcomePending || !errors.As(outC.Err, &ce) {
		t.Fatalf("outcome[c] = %+v, want OutcomePending with ConflictError", outC)
	}
	if outD := res.Outcomes["d"]; outD.Outcome != OutcomeLanded {
		t.Fatalf("outcome[d] = %+v, want OutcomeLanded", outD)
	}

	// Also verify all-conflicting right half returns (false, nil) cleanly with 0 verify runs.
	verifyCalls := 0
	bb2 := NewBatchBackend(tr, 4, func(_ context.Context, _ string) error {
		verifyCalls++
		return nil
	})
	res2 := BatchResult{Outcomes: map[string]CandidateOutcome{}, TrunkTip: currentBase}
	moved2, err := bb2.landGroup(ctx, repo, &currentBase, []Candidate{candC}, "", &res2, func(co CandidateOutcome) {
		res2.Outcomes[co.Candidate.ID] = co
	})
	if err != nil || moved2 || verifyCalls != 0 {
		t.Fatalf("all-conflicting landGroup = (moved=%v, err=%v, verifyCalls=%d), want (false, nil, 0)", moved2, err, verifyCalls)
	}
	if res2.Outcomes["c"].Outcome != OutcomePending {
		t.Fatalf("outcome[c] = %+v, want OutcomePending", res2.Outcomes["c"])
	}
}
