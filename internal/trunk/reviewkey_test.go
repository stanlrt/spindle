package trunk

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestReviewKeyProperties(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))

	// Build candidate for task a modifying app.txt.
	workA := c.builder("a", map[string]string{"app.txt": "line1\nline2\n"})
	base1 := c.state().Commit
	cand1 := c.candidate("a", workA)
	key1, stats1, err := c.ReviewKey(ctx, base1, cand1, "a")
	if err != nil {
		t.Fatal(err)
	}
	if key1 == "" {
		t.Fatal("ReviewKey returned empty key")
	}
	// Closing edit paths must be excluded from stats.
	if len(stats1) != 1 || stats1[0].Path != "app.txt" {
		t.Fatalf("stats1 = %+v, want only app.txt", stats1)
	}

	// 1. Trunk moves on an unrelated file -> ReviewKey stays IDENTICAL!
	workB := c.builder("b", map[string]string{"unrelated.txt": "hello\n"})
	candB := c.candidate("b", workB)
	if err := c.PushTrunk(ctx, candB); err != nil {
		t.Fatalf("PushTrunk(b): %v", err)
	}
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	base2 := c.state().Commit
	cand2 := c.candidate("a", workA)
	key2, stats2, err := c.ReviewKey(ctx, base2, cand2, "a")
	if err != nil {
		t.Fatal(err)
	}
	if key2 != key1 {
		t.Errorf("ReviewKey changed after unrelated trunk move: %s != %s", key2, key1)
	}
	if len(stats2) != 1 || stats2[0].Path != "app.txt" {
		t.Errorf("stats2 = %+v", stats2)
	}

	// 2. Whitespace-only edit changes ReviewKey!
	workAWhite := c.builder("a-white", map[string]string{"app.txt": "line1 \nline2\n"})
	candWhite := c.candidate("a", workAWhite)
	keyWhite, _, err := c.ReviewKey(ctx, base2, candWhite, "a")
	if err != nil {
		t.Fatal(err)
	}
	if keyWhite == key1 {
		t.Errorf("whitespace-only edit did not change ReviewKey (%s)", keyWhite)
	}

	// 3. Adding an extra file changes ReviewKey!
	workAExtra := c.builder("a-extra", map[string]string{"app.txt": "line1\nline2\n", "extra.txt": "x\n"})
	candExtra := c.candidate("a", workAExtra)
	keyExtra, statsExtra, err := c.ReviewKey(ctx, base2, candExtra, "a")
	if err != nil {
		t.Fatal(err)
	}
	if keyExtra == key1 {
		t.Errorf("extra file did not change ReviewKey")
	}
	var paths []string
	for _, st := range statsExtra {
		paths = append(paths, st.Path)
	}
	if !slices.Equal(paths, []string{"app.txt", "extra.txt"}) {
		t.Errorf("paths = %v, want [app.txt extra.txt]", paths)
	}
}

func TestPushTrunkMoved(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))

	// Build both candidates against the same base.
	workA := c.builder("a", map[string]string{"a.txt": "a\n"})
	workB := c.builder("b", map[string]string{"b.txt": "b\n"})
	candA := c.candidate("a", workA)
	candB := c.candidate("b", workB)

	// First push succeeds.
	if err := c.PushTrunk(ctx, candA); err != nil {
		t.Fatalf("PushTrunk(a): %v", err)
	}
	// Second push against stale base returns ErrMoved (non-force).
	if err := c.PushTrunk(ctx, candB); !errors.Is(err, ErrMoved) {
		t.Fatalf("PushTrunk(b) on stale base = %v, want ErrMoved", err)
	}
	// Empty commit must be refused (never delete remote trunk!).
	if err := c.PushTrunk(ctx, ""); err == nil {
		t.Fatalf("PushTrunk(\"\") succeeded, want error")
	}
	// Parent returns error on unknown commit, and non-empty parent on candA.
	if _, err := c.Parent(ctx, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"); err == nil {
		t.Errorf("Parent(unknown) = nil error, want error")
	}
	if p, err := c.Parent(ctx, candA); err != nil || p == "" {
		t.Errorf("Parent(candA) = %q, %v; want non-empty parent", p, err)
	}
}

func TestReviewKeyEdgeCasesAndRawDiff(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))

	// Seed a file with spaces and a binary file on trunk via task b.
	workB := c.builder("b", map[string]string{
		"dir with space/f 1.txt": "hello\n",
		"bin.dat":                "abc\x00\xff\x00def",
		"keep.txt":               "keep\n",
	})
	candB := c.candidate("b", workB)
	if err := c.PushTrunk(ctx, candB); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	base := c.state().Commit

	// Task a modifies space-path, modifies binary file, and adds a new file.
	workA := c.builder("a", map[string]string{
		"dir with space/f 1.txt": "hello world\n",
		"bin.dat":                "xyz\x00\xfe\x00uvw",
		"added.txt":              "new\n",
	})
	candA := c.candidate("a", workA)
	key1, stats, err := c.ReviewKey(ctx, base, candA, "a")
	if err != nil {
		t.Fatal(err)
	}
	if key1 == "" || len(stats) != 3 {
		t.Fatalf("key=%q stats=%+v", key1, stats)
	}
	foundBin := false
	foundSpace := false
	for _, st := range stats {
		if st.Path == "bin.dat" && st.Binary {
			foundBin = true
		}
		if st.Path == "dir with space/f 1.txt" {
			foundSpace = true
		}
	}
	if !foundBin || !foundSpace {
		t.Errorf("expected binary and space-path stats, got %+v", stats)
	}

	// RawDiff with empty paths excludes closing edit paths for taskID.
	diff, err := c.RawDiff(ctx, base, candA, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(diff, "added.txt") || contains(diff, "docs/spindle/closed/a.tsv") || contains(diff, "docs/spindle/tasks/a/") {
		t.Errorf("RawDiff with empty paths did not exclude closing edit:\n%s", diff)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
