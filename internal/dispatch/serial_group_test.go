package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
)

func writeStubDraft(t *testing.T, id string, needs ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	var b strings.Builder
	b.WriteString("title = \"Stub " + id + "\"\n")
	if len(needs) > 0 {
		b.WriteString("needs = [")
		for i, n := range needs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(`"` + n + `"`)
		}
		b.WriteString("]\n")
	}
	write(t, filepath.Join(dir, "task.toml"), b.String())
	return dir
}

func TestSerialSplitGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("needs chain refused by default and allowed with AllowSerial", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := plan{id: "alpha", touches: "a.txt"}.write(t)
		b := plan{id: "beta", needs: []string{"alpha"}, touches: "b.txt"}.write(t)

		for _, checkOnly := range []bool{true, false} {
			_, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, Check: checkOnly, SkipCheckVerify: true})
			var draftErr *DraftError
			if !errors.As(err, &draftErr) {
				t.Fatalf("check=%v: err = %T (%v), want *DraftError", checkOnly, err, err)
			}
			for _, want := range []string{"parallel width = 1", "beta needs alpha", "--allow-serial"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("check=%v: err = %q, want %q", checkOnly, err.Error(), want)
				}
			}
		}

		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, Check: true, AllowSerial: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("--check --allow-serial failed: %v", err)
		}
		added, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, AllowSerial: true, SkipCheckVerify: true})
		if err != nil || added.Commit == "" {
			t.Fatalf("add --allow-serial = (%+v, %v)", added, err)
		}
	})

	t.Run("condition need serializes pair", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := filepath.Join(t.TempDir(), "alpha")
		write(t, filepath.Join(a, "task.toml"), `title = "Alpha"
touches = ["a.txt"]

[[accept]]
rule = "looks right"
human = "ui"
files = ["a.txt"]
deliverable = true
`)
		write(t, filepath.Join(a, "spec.md"), "# Alpha\n\n## Decisions\n\n- Default.\n")
		b := plan{id: "beta", needs: []string{"alpha/ui"}, touches: "b.txt"}.write(t)

		_, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, Check: true, SkipCheckVerify: true})
		var draftErr *DraftError
		if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "beta needs alpha") {
			t.Fatalf("condition need err = %v, want *DraftError naming beta needs alpha", err)
		}
	})

	t.Run("overlapping touches refused by default and allowed with AllowSerial", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := plan{id: "alpha", touches: "src/**"}.write(t)
		b := plan{id: "beta", touches: "src/api.go"}.write(t)

		for _, checkOnly := range []bool{true, false} {
			_, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, Check: checkOnly, SkipCheckVerify: true})
			var draftErr *DraftError
			if !errors.As(err, &draftErr) {
				t.Fatalf("check=%v: err = %T (%v), want *DraftError", checkOnly, err, err)
			}
			for _, want := range []string{"parallel width = 1", "collide on touches", "--allow-serial"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("check=%v: err = %q, want %q", checkOnly, err.Error(), want)
				}
			}
		}

		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, AllowSerial: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("add --allow-serial with overlapping touches failed: %v", err)
		}
	})

	t.Run("parallel width >= 2 accepted without AllowSerial", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := plan{id: "alpha", touches: "a.txt"}.write(t)
		b := plan{id: "beta", touches: "b.txt"}.write(t)
		c := plan{id: "gamma", needs: []string{"alpha", "beta"}, touches: "c.txt"}.write(t)

		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b, c}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("check width=2 batch failed: %v", err)
		}
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b, c}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("add width=2 batch failed: %v", err)
		}
	})

	t.Run("stubs do not trigger serial guard", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := plan{id: "alpha", touches: "a.txt"}.write(t)
		sWithNeed := writeStubDraft(t, "stub-after-a", "alpha")
		s1 := writeStubDraft(t, "stub-one")
		s2 := writeStubDraft(t, "stub-two", "stub-one")

		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, sWithNeed}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("1 non-stub + 1 stub failed: %v", err)
		}
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{s1, s2}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("2 stubs failed: %v", err)
		}
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, sWithNeed, s1, s2}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("add 1 non-stub + stubs failed: %v", err)
		}
	})

	t.Run("transitive need through existing open task refused", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()
		a := plan{id: "alpha", touches: "a.txt"}.write(t)
		x := plan{id: "middle", needs: []string{"alpha"}, touches: "m.txt"}.write(t)
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, x}, AllowSerial: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("seed alpha -> middle: %v", err)
		}
		// Now add updated alpha + new beta (needs middle). Even though middle is
		// not in this add batch, beta transitively needs alpha via middle!
		aUpdated := plan{id: "alpha", touches: "a.txt", spec: "# Updated alpha\n\n## Decisions\n\n- Updated.\n"}.write(t)
		b := plan{id: "beta", needs: []string{"middle"}, touches: "b.txt"}.write(t)
		_, err := r.Add(ctx, AddRequest{Dirs: []string{aUpdated, b}, Check: true, SkipCheckVerify: true})
		var draftErr *DraftError
		if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "beta needs alpha") {
			t.Fatalf("transitive via existing open task: err = %v, want *DraftError naming beta needs alpha", err)
		}
	})

	t.Run("shared-only touches overlap is allowed", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, controlFile, "max_tasks = 2\nshared = [\"bun.lock\"]\n\n[profiles.big]\nharness = \"fake\"\n")
		r := w.open()
		a := filepath.Join(t.TempDir(), "alpha")
		write(t, filepath.Join(a, "task.toml"), "title = \"Alpha\"\ntouches = [\"a.txt\", \"bun.lock\"]\n\n[[accept]]\nrule = \"works\"\ncheck = \"true\"\ndeliverable = true\n")
		write(t, filepath.Join(a, "spec.md"), "# Alpha\n\n## Decisions\n\n- Default.\n")
		b := filepath.Join(t.TempDir(), "beta")
		write(t, filepath.Join(b, "task.toml"), "title = \"Beta\"\ntouches = [\"b.txt\", \"bun.lock\"]\n\n[[accept]]\nrule = \"works\"\ncheck = \"true\"\ndeliverable = true\n")
		write(t, filepath.Join(b, "spec.md"), "# Beta\n\n## Decisions\n\n- Default.\n")

		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("shared-only touches overlap should be allowed: %v", err)
		}
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{a, b}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("add with shared-only touches overlap failed: %v", err)
		}
	})
}

func TestGroupedPRPublishesOnePRAndClosesBoth(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save()

	goB := filepath.Join(t.TempDir(), "go-b")
	w.play("a", w.builds("a"))
	w.play("b", w.script(
		[]fake.Step{fake.Await(goB), fake.Commit("b.txt", "work on b\n")},
		w.finish("the file b.txt"),
	))
	w.add(
		plan{id: "a", touches: "a.txt", more: "group = \"auth-v2\"\n"},
		plan{id: "b", touches: "b.txt", more: "group = \"auth-v2\"\n"},
	)
	w.serve()

	// Wait until A is published on spindle-group/auth-v2.
	recA := w.when("a", "a published in group", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 1 {
		t.Fatalf("pulls after A = %d (%v), want 1", len(pulls), err)
	}
	prURL := pulls[0].URL
	if pulls[0].Branch != "spindle-group/auth-v2" || recA.Candidate.Ref != prURL || recA.Candidate.Group != "auth-v2" {
		t.Fatalf("after A: pr=%+v recA.Candidate=%+v", pulls[0], recA.Candidate)
	}

	// Let B finish while A's group PR is open.
	if err := os.WriteFile(goB, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recB := w.when("b", "b published in same group", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recB.Candidate.Ref != prURL || recB.Candidate.Group != "auth-v2" {
		t.Fatalf("B candidate = %+v, want Ref=%s Group=auth-v2", recB.Candidate, prURL)
	}

	// Still ONE open PR on spindle-group/auth-v2 containing both A and B.
	pulls, err = w.Server.Pulls()
	if err != nil || len(pulls) != 1 {
		t.Fatalf("pulls after A+B = %d (%v), want 1", len(pulls), err)
	}
	if pulls[0].State != landtest.Open {
		t.Fatalf("PR state = %s, want open", pulls[0].State)
	}
	if !strings.Contains(pulls[0].Body, "Task: a") || !strings.Contains(pulls[0].Body, "Task: b") {
		t.Errorf("group PR body missing a or b:\n%s", pulls[0].Body)
	}

	// Merging that single PR closes BOTH tasks and cleans up both worktrees!
	if err := w.Server.Merge(prURL); err != nil {
		t.Fatalf("merge group PR: %v", err)
	}
	w.gone("a")
	w.gone("b")

	w.fetch()
	for _, id := range []string{"a", "b"} {
		if got := w.git("show", "origin/main:"+id+".txt"); got != "work on "+id {
			t.Errorf("%s.txt on trunk = %q, want %q", id, got, "work on "+id)
		}
	}
}

func TestGroupedPRMergedBeforeSiblingOpensFreshPR(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save()

	goB := filepath.Join(t.TempDir(), "go-b")
	w.play("a", w.builds("a"))
	w.play("b", w.script(
		[]fake.Step{fake.Await(goB), fake.Commit("b.txt", "work on b\n")},
		w.finish("the file b.txt"),
	))
	w.add(
		plan{id: "a", touches: "a.txt", more: "group = \"feat-seq\"\n"},
		plan{id: "b", touches: "b.txt", more: "group = \"feat-seq\"\n"},
	)
	w.serve()

	recA := w.when("a", "a published", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	firstURL := recA.Candidate.Ref
	if err := w.Server.Merge(firstURL); err != nil {
		t.Fatalf("merge first PR: %v", err)
	}
	w.gone("a")

	// Now let B finish; it must open a fresh spindle-group/feat-seq PR with only B.
	if err := os.WriteFile(goB, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recB := w.when("b", "b opens fresh group PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recB.Candidate.Ref == firstURL {
		t.Fatalf("B reused merged PR %s", firstURL)
	}
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 2 {
		t.Fatalf("pulls = %d (%v), want 2 (1 merged + 1 open)", len(pulls), err)
	}
	if pulls[1].Branch != "spindle-group/feat-seq" || pulls[1].State != landtest.Open {
		t.Fatalf("second PR = %+v, want open spindle-group/feat-seq", pulls[1])
	}
	if strings.Contains(pulls[1].Body, "Task: a") || !strings.Contains(pulls[1].Body, "Task: b") {
		t.Errorf("second PR body should contain only b:\n%s", pulls[1].Body)
	}
	if err := w.Server.Merge(pulls[1].URL); err != nil {
		t.Fatalf("merge second PR: %v", err)
	}
	w.gone("b")
}

func TestGroupedPRConflictFallsBackToIndividualPR(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 2\nshared = [\"shared.txt\"]\n\n[profiles.big]\nharness = \"fake\"\n")
	w.save()

	goB := filepath.Join(t.TempDir(), "go-b")
	w.play("a", w.script(
		[]fake.Step{fake.Commit("a.txt", "a\n"), fake.Commit("shared.txt", "from a\n")},
		w.finish("a and shared"),
	))
	w.play("b", w.script(
		[]fake.Step{fake.Await(goB), fake.Commit("b.txt", "b\n"), fake.Commit("shared.txt", "from b\n")},
		w.finish("b and shared"),
	))
	dirA := filepath.Join(t.TempDir(), "a")
	write(t, filepath.Join(dirA, "task.toml"), "title = \"Title of a\"\ntouches = [\"a.txt\", \"shared.txt\"]\ngroup = \"conflict-grp\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	write(t, filepath.Join(dirA, "spec.md"), "# Spec of a\n\n## Decisions\n\n- Default.\n")
	dirB := filepath.Join(t.TempDir(), "b")
	write(t, filepath.Join(dirB, "task.toml"), "title = \"Title of b\"\ntouches = [\"b.txt\", \"shared.txt\"]\ngroup = \"conflict-grp\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	write(t, filepath.Join(dirB, "spec.md"), "# Spec of b\n\n## Decisions\n\n- Default.\n")
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dirA, dirB}, SkipCheckVerify: true}); err != nil {
		t.Fatalf("add conflict-grp tasks: %v", err)
	}
	w.serve()

	recA := w.when("a", "a published in group", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recA.Candidate.Group != "conflict-grp" {
		t.Fatalf("A Candidate.Group = %q, want conflict-grp", recA.Candidate.Group)
	}

	if err := os.WriteFile(goB, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recB := w.when("b", "b falls back to individual PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recB.Candidate.Group != "" || recB.Candidate.Ref == recA.Candidate.Ref {
		t.Fatalf("B did not fall back to individual PR: recB=%+v recA=%+v", recB.Candidate, recA.Candidate)
	}
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 2 {
		t.Fatalf("pulls = %d (%v), want 2 (1 group + 1 individual fallback)", len(pulls), err)
	}
	if pulls[0].Branch != "spindle-group/conflict-grp" || pulls[1].Branch != "spindle-ready/b" {
		t.Errorf("branches = (%s, %s), want (spindle-group/conflict-grp, spindle-ready/b)", pulls[0].Branch, pulls[1].Branch)
	}
}

func TestGroupedPRWithdrawRepublishesAndClosesLast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save()

	goB := filepath.Join(t.TempDir(), "go-b")
	w.play("a",
		w.builds("a"),
		w.script([]fake.Step{fake.Await(filepath.Join(t.TempDir(), "hold-a"))}),
	)
	w.play("b",
		w.script([]fake.Step{fake.Await(goB), fake.Commit("b.txt", "work on b\n")}, w.finish("the file b.txt")),
		w.script([]fake.Step{fake.Await(filepath.Join(t.TempDir(), "hold-b"))}),
	)
	w.add(
		plan{id: "a", touches: "a.txt", more: "group = \"wd-grp\"\n"},
		plan{id: "b", touches: "b.txt", more: "group = \"wd-grp\"\n"},
	)
	w.serve()

	w.when("a", "a published", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if err := os.WriteFile(goB, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recB := w.when("b", "b published", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	prURL := recB.Candidate.Ref

	// Reply to A -> A withdraws; group PR stays open with ONLY B.
	w.reply("a", lifecycle.Reply{Text: "revise a"})
	w.when("a", "a withdrew and returned to work", func(r lifecycle.Record) bool {
		_, wd := r.Effect(lifecycle.Withdraw)
		return !wd && (r.State == lifecycle.Starting || r.State == lifecycle.Building)
	})
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 1 || pulls[0].State != landtest.Open || pulls[0].URL != prURL {
		t.Fatalf("after withdrawing A: pulls = %+v, err=%v", pulls, err)
	}
	if strings.Contains(pulls[0].Body, "Task: a") || !strings.Contains(pulls[0].Body, "Task: b") {
		t.Errorf("after withdrawing A, PR body should list only B:\n%s", pulls[0].Body)
	}

	// Reply to B (last task in group) -> withdraws and closes group PR.
	w.reply("b", lifecycle.Reply{Text: "revise b"})
	w.when("b", "b withdrew", func(r lifecycle.Record) bool {
		_, wd := r.Effect(lifecycle.Withdraw)
		return !wd && (r.State == lifecycle.Starting || r.State == lifecycle.Building)
	})
	pulls, err = w.Server.Pulls()
	if err != nil || len(pulls) != 1 || pulls[0].State != landtest.Closed {
		t.Fatalf("after withdrawing last task B: pulls = %+v, err=%v", pulls, err)
	}
}

func TestGroupedPRByTypeDoesNotStealAutoLandableTask(t *testing.T) {
	t.Parallel()
	ctrl := `max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[types.payments]
means = "Payment logic"
paths = ["pay/**"]
merge = "ask"
`
	w := newPR5World(t, ctrl)

	w.play("a", w.script(
		[]fake.Step{fake.Commit("pay/charge.txt", "charge\n")},
		w.finish("pay/charge.txt"),
	))
	revA := w.reviewScript(reviewTOML("pass", "full", []string{"pay/charge.txt"}, map[string]string{"type/payments": ""}, nil))
	w.playReviewer("a", revA, revA)
	w.play("b", w.builds("b"))
	revB := w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil))
	w.playReviewer("b", revB, revB)
	w.add(
		plan{id: "a", touches: "pay/**", more: "group = \"mixed-grp\"\n"},
		plan{id: "b", touches: "b.txt", more: "group = \"mixed-grp\"\n"},
	)
	w.serve()

	// Task B is auto-landable under merge = "by-type" and must land directly
	// on trunk without being pulled into spindle-group/mixed-grp.
	w.landed("b")
	recA := w.when("a", "a published to group PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 1 {
		t.Fatalf("pulls = %d (%v), want 1", len(pulls), err)
	}
	if pulls[0].Branch != "spindle-group/mixed-grp" || pulls[0].URL != recA.Candidate.Ref {
		t.Fatalf("unexpected PR: %+v", pulls[0])
	}
	if strings.Contains(pulls[0].Body, "Task: b") || !strings.Contains(pulls[0].Body, "Task: a") {
		t.Errorf("group PR stole auto-landable task b or missed a:\n%s", pulls[0].Body)
	}
}

func TestGroupedPRAutoLandableExcludedFromTryPublishAndCollect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ctrl := `max_tasks = 2
merge = "auto"

[profiles.big]
harness = "fake"
`
	w := newPR5World(t, ctrl)
	w.play("a", w.builds("a"))
	w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
	w.add(
		plan{id: "a", touches: "a.txt", more: "group = \"auto-grp\"\n"},
		plan{id: "b", touches: "b.txt", more: "group = \"auto-grp\"\n"},
	)

	// Run serve until a reaches MergeReady with a verified Candidate, or build
	// its candidate directly via Once; here we pause landing by running without
	// backend first, then attach land.Direct to the job to test the exact
	// tryPublish / collectGroupMembers race window (including RetryAfter set).
	w.EnableDirectLand = false
	w.save()
	stop := w.serve()
	recA := w.when("a", "a published in group without backend", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != "" && r.Candidate.Group == "auto-grp"
	})
	stop()

	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an auto-landable task in RetryAfter backoff when Publish runs.
	recWithRetry := recA
	recWithRetry.RetryAfter = time.Now().Add(time.Hour)
	j := &job{
		Repo:      repo,
		trunk:     tr,
		publisher: land.PullRequests{Trunk: tr, Server: w.Server},
		backend:   land.Direct{Trunk: tr},
		view:      v,
		record:    recWithRetry,
		effect:    lifecycle.Effect{Kind: lifecycle.Publish, Run: 99},
	}
	if !j.autoLandable(ctx, v, recWithRetry) {
		t.Fatalf("expected task a to be autoLandable under merge = \"auto\" with backend")
	}
	if _, err := j.tryPublish(ctx); !errors.Is(err, errNoReport) {
		t.Fatalf("tryPublish on auto-landable task = %v, want errNoReport", err)
	}
	members, err := j.collectGroupMembers(ctx, v, "auto-grp", "b", nil, "")
	if err != nil {
		t.Fatalf("collectGroupMembers: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("collectGroupMembers included auto-landable sibling(s): %+v", members)
	}
}

func TestGroupedPRThreeTasksOnlyConflictingFallsBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 3\nshared = [\"shared.txt\"]\n\n[profiles.big]\nharness = \"fake\"\n")
	w.save()

	goB := filepath.Join(t.TempDir(), "go-b")
	goC := filepath.Join(t.TempDir(), "go-c")
	w.play("a", w.script(
		[]fake.Step{fake.Commit("a.txt", "a\n"), fake.Commit("shared.txt", "from a\n")},
		w.finish("a and shared"),
	))
	w.play("b", w.script(
		[]fake.Step{fake.Await(goB), fake.Commit("b.txt", "b\n")},
		w.finish("b only"),
	))
	w.play("c", w.script(
		[]fake.Step{fake.Await(goC), fake.Commit("c.txt", "c\n"), fake.Commit("shared.txt", "from c\n")},
		w.finish("c and shared"),
	))

	dirA := filepath.Join(t.TempDir(), "a")
	write(t, filepath.Join(dirA, "task.toml"), "title = \"Title of a\"\ntouches = [\"a.txt\", \"shared.txt\"]\ngroup = \"tri-grp\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	write(t, filepath.Join(dirA, "spec.md"), "# Spec of a\n\n## Decisions\n\n- Default.\n")
	dirB := filepath.Join(t.TempDir(), "b")
	write(t, filepath.Join(dirB, "task.toml"), "title = \"Title of b\"\ntouches = [\"b.txt\"]\ngroup = \"tri-grp\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	write(t, filepath.Join(dirB, "spec.md"), "# Spec of b\n\n## Decisions\n\n- Default.\n")
	dirC := filepath.Join(t.TempDir(), "c")
	write(t, filepath.Join(dirC, "task.toml"), "title = \"Title of c\"\ntouches = [\"c.txt\", \"shared.txt\"]\ngroup = \"tri-grp\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	write(t, filepath.Join(dirC, "spec.md"), "# Spec of c\n\n## Decisions\n\n- Default.\n")
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dirA, dirB, dirC}, SkipCheckVerify: true}); err != nil {
		t.Fatalf("add tri-grp: %v", err)
	}
	w.serve()

	recA := w.when("a", "a published", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if err := os.WriteFile(goB, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recB := w.when("b", "b published in same group PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recB.Candidate.Ref != recA.Candidate.Ref || recB.Candidate.Group != "tri-grp" {
		t.Fatalf("B did not join A's group PR: recA=%+v recB=%+v", recA.Candidate, recB.Candidate)
	}

	// Now let C finish: C conflicts with A on shared.txt, so ONLY C falls back
	// to spindle-ready/c while A and B stay together on spindle-group/tri-grp.
	if err := os.WriteFile(goC, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	recC := w.when("c", "c falls back to individual PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if recC.Candidate.Group != "" || recC.Candidate.Ref == recA.Candidate.Ref {
		t.Fatalf("C should have fallen back to individual PR: recC=%+v", recC.Candidate)
	}
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 2 {
		t.Fatalf("pulls = %d (%v), want 2", len(pulls), err)
	}
	if pulls[0].Branch != "spindle-group/tri-grp" || !strings.Contains(pulls[0].Body, "Task: a") || !strings.Contains(pulls[0].Body, "Task: b") || strings.Contains(pulls[0].Body, "Task: c") {
		t.Errorf("group PR should contain a and b only: %+v", pulls[0])
	}
	if pulls[1].Branch != "spindle-ready/c" {
		t.Errorf("fallback PR branch = %s, want spindle-ready/c", pulls[1].Branch)
	}
}

func TestGroupedPRDelayedNonFinalWithdrawDoesNotClobberNewerPR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	w.save()

	w.play("c", w.builds("c"))
	w.add(
		plan{id: "a", touches: "a.txt", more: "group = \"delay-grp\"\n"},
		plan{id: "c", touches: "c.txt", more: "group = \"delay-grp\"\n"},
	)
	// Let C publish an open PR on spindle-group/delay-grp (containing only C).
	w.play("a", w.script([]fake.Step{fake.Await(filepath.Join(t.TempDir(), "hold-a"))}))
	w.serve()
	recC := w.when("c", "c published", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	prC := recC.Candidate.Ref

	// Now simulate a delayed non-final Withdraw job for task A targeting
	// group "delay-grp" (with an old Ref from a previously closed PR).
	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	j := &job{
		Repo:      repo,
		trunk:     tr,
		publisher: land.PullRequests{Trunk: tr, Server: w.Server},
		view:      v,
		record:    lifecycle.Record{Task: "a", State: lifecycle.Building},
		effect:    lifecycle.Effect{Kind: lifecycle.Withdraw, Ref: "https://pulls.example/old", Group: "delay-grp"},
	}
	if err := j.takeBack(ctx); err != nil {
		t.Fatalf("delayed takeBack for A: %v", err)
	}
	pulls, err := w.Server.Pulls()
	if err != nil || len(pulls) != 1 || pulls[0].URL != prC || pulls[0].State != landtest.Open {
		t.Fatalf("C's PR was clobbered by A's delayed Withdraw: pulls=%+v err=%v", pulls, err)
	}
}

func TestGroupedPRCleanupWithUnfetchedRemoteBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	w.save()

	// Push a commit to spindle-group/remote-only from a separate clone so its
	// SHA does not exist in w.Repo's local object store (and no PR is open).
	other := filepath.Join(t.TempDir(), "other")
	testutil.RunGit(t, t.TempDir(), "clone", "-q", w.Server.Repo, other)
	write(t, filepath.Join(other, "remote.txt"), "from elsewhere\n")
	testutil.RunGit(t, other, "add", "remote.txt")
	testutil.RunGit(t, other, "commit", "-q", "-m", "remote group commit")
	testutil.RunGit(t, other, "push", "-q", "origin", "HEAD:refs/heads/spindle-group/remote-only")

	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	j := &job{
		Repo:      repo,
		trunk:     tr,
		publisher: land.PullRequests{Trunk: tr, Server: w.Server},
		view:      v,
		record:    lifecycle.Record{Task: "a", State: lifecycle.Done},
		effect:    lifecycle.Effect{Kind: lifecycle.Cleanup, Ref: "https://pulls.example/1", Group: "remote-only"},
	}
	if err := j.takeBack(ctx); err != nil {
		t.Fatalf("Cleanup with unfetched remote group branch failed: %v", err)
	}
	// The unknown remote branch must remain untouched.
	groups, err := tr.GroupCandidates(ctx)
	if err != nil {
		t.Fatalf("GroupCandidates: %v", err)
	}
	if groups["remote-only"] == "" {
		t.Errorf("Cleanup deleted unfetched remote branch spindle-group/remote-only")
	}
}
