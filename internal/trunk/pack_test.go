package trunk

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

// TestPackClosed200FilesZeroConflictWithOpenCandidate verifies the PR 8 Done
// When criterion: packing 200 docs/spindle/closed/<id>.tsv files into
// docs/spindle/closed.tsv in one trunk commit causes ZERO merge conflict with
// an open candidate built before packing, and a newer line in closed/<id>.tsv
// takes precedence over an older packed line in closed.tsv.
func TestPackClosed200FilesZeroConflictWithOpenCandidate(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()

	// Seed 200 closed task files plus one open task ("open-feat").
	const count = task.DefaultPackClosedThreshold
	date := time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)
	blob := strings.Repeat("a", 40)

	seed := Add("docs: add open-feat", draft("open-feat"))
	for i := range count {
		id := fmt.Sprintf("old-%03d", i)
		line, err := (task.Closing{
			Date: date, ID: id, Outcome: task.Done,
			TaskBlob: blob, SpecBlob: blob, Title: fmt.Sprintf("Old task %d", i),
		}).Line()
		if err != nil {
			t.Fatal(err)
		}
		seed.Put = append(seed.Put, File{
			Path: task.ClosedFile{ID: id}.Path(),
			Data: []byte(line),
		})
	}
	baseCommit, err := c.Commit(ctx, func(State) (Change, error) { return seed, nil })
	if err != nil {
		t.Fatalf("seed 200 closed files: %v", err)
	}

	// Build an open candidate for "open-feat" BEFORE packing happens.
	beforePack := c.state()
	if len(beforePack.UnpackedClosed) != count {
		t.Fatalf("UnpackedClosed before pack = %d, want %d", len(beforePack.UnpackedClosed), count)
	}
	builderCommit := c.builder("open-feat", map[string]string{"open.txt": "open feature work\n"})
	candCommit, err := c.Candidate(ctx, beforePack, Claim{
		ID:      "open-feat",
		Commit:  builderCommit,
		Date:    date,
		Message: "Open feature candidate",
	})
	if err != nil {
		t.Fatalf("build candidate before pack: %v", err)
	}

	// Pack all 200 files into docs/spindle/closed.tsv in ONE commit.
	packCommit, packed, err := c.PackClosed(ctx, count)
	if err != nil {
		t.Fatalf("PackClosed: %v", err)
	}
	if packed != count {
		t.Fatalf("packed = %d, want %d", packed, count)
	}
	if packCommit == "" || packCommit == baseCommit {
		t.Fatalf("expected new pack commit, got %q (base %q)", packCommit, baseCommit)
	}
	// Verify it was a single commit on top of baseCommit.
	if parent := c.git("rev-parse", packCommit+"^"); parent != baseCommit {
		t.Fatalf("packCommit parent = %s, want %s (one commit)", parent, baseCommit)
	}

	// Verify trunk state after packing: 0 unpacked files, 200 merged closed records.
	afterPack := c.state()
	if len(afterPack.UnpackedClosed) != 0 {
		t.Fatalf("UnpackedClosed after pack = %d, want 0", len(afterPack.UnpackedClosed))
	}
	if len(afterPack.Closed) != count {
		t.Fatalf("Closed after pack = %d, want %d", len(afterPack.Closed), count)
	}
	if len(afterPack.PackedClosed) == 0 {
		t.Fatal("PackedClosed is empty after packing")
	}

	// Verify ClosingMessage still finds the original closing commit for a packed task!
	if msg, err := c.ClosingMessage(ctx, packCommit, "old-000"); err != nil || !strings.Contains(msg, "add open-feat") {
		t.Errorf("ClosingMessage after pack = %q, %v; want original closing commit message", msg, err)
	}

	// CRITICAL PR 8 Done When: merging the pre-pack open candidate onto post-pack trunk
	// must cause ZERO merge conflicts!
	merges, err := c.Merges(ctx, packCommit, []string{candCommit})
	if err != nil {
		t.Fatalf("Merges(packCommit, candCommit): %v", err)
	}
	if merges[0].Conflict || merges[0].Err() != nil {
		t.Fatalf("open candidate conflicted with PackClosed commit! conflict=%t files=%v err=%v",
			merges[0].Conflict, merges[0].ConflictFiles, merges[0].Err())
	}

	// Verify that merging the candidate's tree preserves BOTH docs/spindle/closed.tsv
	// AND docs/spindle/closed/open-feat.tsv!
	mergedState, err := c.Read(ctx, merges[0].Tree)
	if err != nil {
		t.Fatalf("Read merged tree: %v", err)
	}
	if len(mergedState.Closed) != count+1 {
		t.Fatalf("merged Closed = %d, want %d", len(mergedState.Closed), count+1)
	}
	if len(mergedState.UnpackedClosed) != 1 || mergedState.UnpackedClosed[0].ID != "open-feat" {
		t.Fatalf("merged UnpackedClosed = %+v, want only open-feat", mergedState.UnpackedClosed)
	}

	// Verify closed/<id>.tsv precedence over packed closed.tsv: write a newer
	// cancelled line in closed/old-000.tsv and verify Read returns [done, cancelled].
	overrideLine, err := (task.Closing{
		Date: date.AddDate(0, 0, 5), ID: "old-000", Outcome: task.Cancelled,
		TaskBlob: blob, SpecBlob: blob, Title: "Old task 0",
	}).Line()
	if err != nil {
		t.Fatal(err)
	}
	overrideCommit, err := c.Commit(ctx, func(State) (Change, error) {
		return Change{
			Message: "chore: override old-000",
			Put:     []File{{Path: task.ClosedFile{ID: "old-000"}.Path(), Data: []byte(overrideLine)}},
		}, nil
	})
	if err != nil {
		t.Fatalf("commit closed/ override: %v", err)
	}
	overState, err := c.Read(ctx, overrideCommit)
	if err != nil {
		t.Fatalf("Read override state: %v", err)
	}
	for _, f := range overState.Closed {
		if f.ID == "old-000" {
			lines, err := f.Closings()
			if err != nil {
				t.Fatalf("old-000 Closings: %v", err)
			}
			if len(lines) != 2 || lines[0].Outcome != task.Done || lines[1].Outcome != task.Cancelled {
				t.Fatalf("old-000 lines = %+v, want [done, cancelled]", lines)
			}
			return
		}
	}
	t.Fatal("old-000 missing from overState.Closed")
}

func TestPackClosedSkipsNonClosedConditionFiles(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	blob := strings.Repeat("b", 40)

	// Commit three unpacked closing files:
	// 1. open-part: has an open folder + part approved line (must NOT be packed)
	// 2. orphan-reopened: no open folder, only approved + reopened lines (must NOT be packed)
	// 3. really-done: no open folder, task done line (MUST be packed)
	if _, err := c.Commit(context.Background(), func(State) (Change, error) {
		return Change{
			Message: "seed unpacked closing files",
			Put: []File{
				{Path: tasksDir + "/open-part/task.toml", Data: []byte("title = \"Open\"\ntouches = [\"a/**\"]\n[[accept]]\nrule = \"P1\"\nhuman = \"p1\"\nfiles = [\"a/**\"]\ndeliverable = true\n")},
				{Path: tasksDir + "/open-part/spec.md", Data: []byte("# Spec\n")},
				{Path: "docs/spindle/closed/open-part.tsv", Data: []byte("2027-01-08\topen-part/p1\tapproved\t" + blob + "\t" + blob + "\tOpen\n")},
				{Path: "docs/spindle/closed/orphan-reopened.tsv", Data: []byte(
					"2027-01-08\torphan-reopened/p1\tapproved\t" + blob + "\t" + blob + "\tOrphan\n" +
						"2027-01-09\torphan-reopened/p1\treopened\t" + blob + "\t" + blob + "\tredo\n" +
						"2027-01-09\torphan-reopened\treopened\t" + blob + "\t" + blob + "\tredo\n",
				)},
				{Path: "docs/spindle/closed/really-done.tsv", Data: []byte("2027-01-08\treally-done\tdone\t" + blob + "\t" + blob + "\tDone\n")},
			},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	commit, n, err := c.PackClosed(context.Background(), 1)
	if err != nil {
		t.Fatalf("PackClosed: %v", err)
	}
	if commit == "" || n != 1 {
		t.Fatalf("PackClosed = (%q, %d), want non-empty commit and n=1", commit, n)
	}
	if err := c.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := c.state()
	var unpacked []string
	for _, f := range after.UnpackedClosed {
		unpacked = append(unpacked, f.ID)
	}
	if !slices.Equal(unpacked, []string{"open-part", "orphan-reopened"}) {
		t.Errorf("remaining UnpackedClosed = %v, want [open-part orphan-reopened]", unpacked)
	}
	if !strings.Contains(string(after.PackedClosed), "\treally-done\tdone\t") {
		t.Errorf("PackedClosed missing really-done:\n%s", after.PackedClosed)
	}
	if strings.Contains(string(after.PackedClosed), "open-part") || strings.Contains(string(after.PackedClosed), "orphan-reopened") {
		t.Errorf("PackedClosed unexpectedly packed non-closed task:\n%s", after.PackedClosed)
	}
}
