package trunk

import (
	"context"
	"errors"
	"slices"
	"strings"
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

func TestReviewKeyWithPatchHash(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("seed"), draft("a"), draft("b"))

	// Seed a shared text file, a non-shared text file, a space-path shared file,
	// and a binary file matching the shared predicate.
	seedLines := "line01\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10\n"
	seedWork := c.builder("seed", map[string]string{
		"shared/flags.go":         seedLines,
		"shared/dir with/f 1.txt": seedLines,
		"shared/bin.dat":          "abc\x00\xff\x00def",
		"nonshared/app.go":        seedLines,
	})
	seedCand := c.candidate("seed", seedWork)
	if err := c.PushTrunk(ctx, seedCand); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}

	isShared := func(p string) bool {
		return p == "shared/flags.go" || p == "shared/dir with/f 1.txt" || p == "shared/bin.dat"
	}

	base1 := c.state().Commit
	// Task b edits line10 of shared/flags.go and shared/dir with/f 1.txt.
	editedB := "line01\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10-from-b\n"
	workB := c.builder("b", map[string]string{
		"shared/flags.go":         editedB,
		"shared/dir with/f 1.txt": editedB,
	})
	candB1 := c.candidate("b", workB)
	key1, stats1, err := c.ReviewKeyWithPatchHash(ctx, base1, candB1, "b", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if key1 == "" || len(stats1) != 2 {
		t.Fatalf("key1=%q stats1=%+v", key1, stats1)
	}
	for _, st := range stats1 {
		if st.PatchHash == "" {
			t.Errorf("expected non-empty PatchHash for %s", st.Path)
		}
	}
	if got := HashDiffStats(stats1); got != key1 {
		t.Errorf("HashDiffStats(stats1) = %s, want %s", got, key1)
	}

	// 1. Trunk moves on BOTH shared files in non-overlapping regions (top of file,
	// adding extra lines so hunk line numbers shift!). Clean 3-way merge ->
	// ReviewKeyWithPatchHash stays IDENTICAL!
	trunkEditA := "// header 1\n// header 2\nline01-from-a\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10\n"
	workA := c.builder("a", map[string]string{
		"shared/flags.go":         trunkEditA,
		"shared/dir with/f 1.txt": trunkEditA,
	})
	candA := c.candidate("a", workA)
	if err := c.PushTrunk(ctx, candA); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	base2 := c.state().Commit
	candB2 := c.candidate("b", workB)
	key2, stats2, err := c.ReviewKeyWithPatchHash(ctx, base2, candB2, "b", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if key2 != key1 {
		t.Errorf("ReviewKeyWithPatchHash changed across clean shared-file rebase: %s != %s", key2, key1)
	}
	// Verify blobs actually changed (proving strict ReviewKey would have changed).
	strict1, _, err := c.ReviewKey(ctx, base1, candB1, "b")
	if err != nil {
		t.Fatal(err)
	}
	strict2, _, err := c.ReviewKey(ctx, base2, candB2, "b")
	if err != nil {
		t.Fatal(err)
	}
	if strict1 == strict2 {
		t.Fatalf("expected strict blob-based ReviewKey to differ after shared-file trunk edit")
	}
	if len(stats2) != 2 || stats2[0].OldBlob == stats1[0].OldBlob {
		t.Errorf("expected OldBlob to change across rebase: before=%+v after=%+v", stats1, stats2)
	}

	// 2. Whitespace-only edit on a qualifying shared file MUST change ReviewKey!
	workBWhite := c.builder("b-white", map[string]string{
		"shared/flags.go":         "line01\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10-from-b \n",
		"shared/dir with/f 1.txt": editedB,
	})
	candBWhite := c.candidate("b", workBWhite)
	keyWhite, _, err := c.ReviewKeyWithPatchHash(ctx, base2, candBWhite, "b", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if keyWhite == key1 {
		t.Errorf("whitespace-only edit on shared file did not change ReviewKey (%s)", keyWhite)
	}

	// 3. Missing trailing newline at EOF on a qualifying shared file MUST change ReviewKey!
	workBNoNL := c.builder("b-nonl", map[string]string{
		"shared/flags.go":         "line01\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10-from-b",
		"shared/dir with/f 1.txt": editedB,
	})
	candBNoNL := c.candidate("b", workBNoNL)
	keyNoNL, _, err := c.ReviewKeyWithPatchHash(ctx, base2, candBNoNL, "b", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if keyNoNL == key1 {
		t.Errorf("EOF newline change on shared file did not change ReviewKey (%s)", keyNoNL)
	}

	// 4. Line addition/removal on a qualifying shared file MUST change ReviewKey!
	workBExtra := c.builder("b-extra", map[string]string{
		"shared/flags.go":         editedB + "extra-line\n",
		"shared/dir with/f 1.txt": editedB,
	})
	candBExtra := c.candidate("b", workBExtra)
	keyExtra, _, err := c.ReviewKeyWithPatchHash(ctx, base2, candBExtra, "b", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if keyExtra == key1 {
		t.Errorf("line addition on shared file did not change ReviewKey (%s)", keyExtra)
	}

	// 5. Trunk moves on a non-shared file that task also edited MUST change ReviewKey!
	c.add(draft("c"), draft("d"))
	workD := c.builder("d", map[string]string{
		"nonshared/app.go": editedB,
	})
	candD1 := c.candidate("d", workD)
	keyD1, _, err := c.ReviewKeyWithPatchHash(ctx, base2, candD1, "d", isShared)
	if err != nil {
		t.Fatal(err)
	}
	workC := c.builder("c", map[string]string{
		"nonshared/app.go": trunkEditA,
	})
	candC := c.candidate("c", workC)
	if err := c.PushTrunk(ctx, candC); err != nil {
		t.Fatal(err)
	}
	if err := c.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	base3 := c.state().Commit
	candD2 := c.candidate("d", workD)
	keyD2, _, err := c.ReviewKeyWithPatchHash(ctx, base3, candD2, "d", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if keyD2 == keyD1 {
		t.Errorf("trunk move on non-shared file did not change ReviewKey (%s)", keyD2)
	}

	// 6. Binary file matching usePatchHash MUST still leave PatchHash empty and hash strict blobs!
	c.add(draft("bin"))
	workBin := c.builder("bin", map[string]string{
		"shared/bin.dat": "xyz\x00\xfe\x00uvw",
	})
	candBin := c.candidate("bin", workBin)
	_, binStats, err := c.ReviewKeyWithPatchHash(ctx, base3, candBin, "bin", isShared)
	if err != nil {
		t.Fatal(err)
	}
	if len(binStats) != 1 || !binStats[0].Binary || binStats[0].PatchHash != "" {
		t.Errorf("binary shared file should keep PatchHash empty, got %+v", binStats)
	}
}

func TestPatchHashEdgeCases(t *testing.T) {
	t.Run("needsSingleDiff catches control bytes quotes and backslashes", func(t *testing.T) {
		for _, p := range []string{"a\x00b", "a\x01b", "a\x1fb", "a\x7fb", "a\tb", "a\nb", `a"b`, `a\b`} {
			if !needsSingleDiff(p) {
				t.Errorf("needsSingleDiff(%q) = false, want true", p)
			}
		}
		for _, p := range []string{"normal/path.go", "dir with spaces/file 1.txt", "unicode/café.txt"} {
			if needsSingleDiff(p) {
				t.Errorf("needsSingleDiff(%q) = true, want false", p)
			}
		}
	})

	t.Run("parseBatchPatchTokens ignores unrecognized diff header without cross-file leak", func(t *testing.T) {
		out := strings.Join([]string{
			"diff --git a/known1.go b/known1.go",
			"index 111..222 100644",
			"--- a/known1.go",
			"+++ b/known1.go",
			"@@ -1 +1 @@",
			"-old1",
			"+new1",
			"diff --git a/unrecognized.go b/unrecognized.go",
			"index 333..444 100644",
			"--- a/unrecognized.go",
			"+++ b/unrecognized.go",
			"@@ -1 +1 @@",
			"-leaked_old",
			"+leaked_new",
			"diff --git a/known2.go b/known2.go",
			"index 555..666 100644",
			"--- a/known2.go",
			"+++ b/known2.go",
			"@@ -1 +1 @@",
			"-old2",
			"+new2",
		}, "\n")
		headerToIdx := map[string]int{
			"diff --git a/known1.go b/known1.go": 0,
			"diff --git a/known2.go b/known2.go": 1,
		}
		parsed, seen := parseBatchPatchTokens(out, headerToIdx)
		if !seen[0] || !seen[1] {
			t.Fatalf("seen = %+v", seen)
		}
		want0 := []string{"@@", "-old1", "+new1"}
		want1 := []string{"@@", "-old2", "+new2"}
		if !slices.Equal(parsed[0].tokens, want0) {
			t.Errorf("file 0 tokens = %v, want %v (leaked unrecognized section?)", parsed[0].tokens, want0)
		}
		if !slices.Equal(parsed[1].tokens, want1) {
			t.Errorf("file 1 tokens = %v, want %v", parsed[1].tokens, want1)
		}
	})

	t.Run("parseSinglePatchTokens resets inHunk across typechange sections", func(t *testing.T) {
		out := strings.Join([]string{
			"diff --git a/link.txt b/link.txt",
			"deleted file mode 100644",
			"index 111..000",
			"--- a/link.txt",
			"+++ /dev/null",
			"@@ -1 +0,0 @@",
			"-old regular content",
			"diff --git a/link.txt b/link.txt",
			"new file mode 120000",
			"index 000..222",
			"--- /dev/null",
			"+++ b/link.txt",
			"@@ -0,0 +1 @@",
			"+target/path",
			`\ No newline at end of file`,
		}, "\n")
		sec := parseSinglePatchTokens(out)
		want := []string{"@@", "-old regular content", "@@", "+target/path", `\ No newline at end of file`}
		if !slices.Equal(sec.tokens, want) {
			t.Fatalf("typechange tokens = %v, want %v (header leaked into hunk?)", sec.tokens, want)
		}
	})

	t.Run("git diff hardened against diff.noprefix and diff.interHunkContext", func(t *testing.T) {
		ctx := context.Background()
		s := newServer(t)
		c := s.clone()
		c.add(draft("seed"), draft("a"), draft("b"))

		seedLines := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
		seedWork := c.builder("seed", map[string]string{"shared/f.go": seedLines})
		if err := c.PushTrunk(ctx, c.candidate("seed", seedWork)); err != nil {
			t.Fatal(err)
		}
		if err := c.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		base1 := c.state().Commit
		// Edit two separated lines (l5 and l9, 3 lines apart) so interHunkContext=5 would merge them if not overridden.
		editB := "l1\nl2\nl3\nl4\nl5-b\nl6\nl7\nl8\nl9-b\nl10\n"
		workB := c.builder("b", map[string]string{"shared/f.go": editB})
		candB1 := c.candidate("b", workB)
		isShared := func(p string) bool { return p == "shared/f.go" }

		keyClean, _, err := c.ReviewKeyWithPatchHash(ctx, base1, candB1, "b", isShared)
		if err != nil {
			t.Fatal(err)
		}

		// Enable hostile user gitconfig settings.
		if _, err := c.repo.Git(ctx, "config", "diff.noprefix", "true"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.repo.Git(ctx, "config", "diff.interHunkContext", "5"); err != nil {
			t.Fatal(err)
		}

		keyHostile, _, err := c.ReviewKeyWithPatchHash(ctx, base1, candB1, "b", isShared)
		if err != nil {
			t.Fatal(err)
		}
		if keyHostile != keyClean {
			t.Fatalf("hostile gitconfig changed ReviewKey: %s != %s", keyHostile, keyClean)
		}

		// Clean non-overlapping trunk edit still preserves key under hostile gitconfig!
		trunkEdit := "l0-a\nl1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
		workA := c.builder("a", map[string]string{"shared/f.go": trunkEdit})
		if err := c.PushTrunk(ctx, c.candidate("a", workA)); err != nil {
			t.Fatal(err)
		}
		if err := c.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		base2 := c.state().Commit
		candB2 := c.candidate("b", workB)
		keyAfterRebase, _, err := c.ReviewKeyWithPatchHash(ctx, base2, candB2, "b", isShared)
		if err != nil {
			t.Fatal(err)
		}
		if keyAfterRebase != keyClean {
			t.Fatalf("rebase under hostile gitconfig changed ReviewKey: %s != %s", keyAfterRebase, keyClean)
		}
	})
}
