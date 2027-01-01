package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

func countLinesFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

// TestFullGateReceiptReuseAndInvalidation verifies:
//  1. A passing `spindle gate run --tier full` on a clean HEAD writes a 0600
//     receipt under <store>/gate-receipts/ and `j.check` reuses it with 0 extra
//     runs of [gates].full (even if trunk moves with task-only commits).
//  2. Dirty worktree runs never write a receipt.
//  3. Changing [gates].full on trunk invalidates the receipt (cache miss).
//  4. Moving trunk with a real non-task code change invalidates the receipt.
//  5. GateRun always runs trunk's [gates].full, never a branch-edited .spindle.toml.
func TestFullGateReceiptReuseAndInvalidation(t *testing.T) {
	t.Parallel()

	t.Run("hit from clean GateRun --tier full with 0 extra j.check runs", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = "echo run >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		// Builder commits cleanly, runs `spindle gate run --tier full`, then finishes.
		w.play("a", w.script(
			[]fake.Step{
				fake.Commit("a.txt", "work on a\n"),
				fake.Exec(w.spindle("gate", "run", "--tier", "full")...),
			},
			w.finish("a.txt"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()
		w.landed("a")

		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("[gates].full ran %d times, want 1 (j.check must reuse clean GateRun receipt)", got)
		}
		receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
		entries, err := os.ReadDir(receiptDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected persisted gate receipt in %s: entries=%v err=%v", receiptDir, entries, err)
		}
		info, err := entries[0].Info()
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Errorf("receipt file mode = %o, want 0600", mode)
			}
		}
	})

	t.Run("hit across task-only trunk move", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = "echo run >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		hold := filepath.Join(t.TempDir(), "release")
		t.Cleanup(func() { _ = os.WriteFile(hold, []byte("go\n"), 0o644) })
		w.play("a", w.script(
			[]fake.Step{
				fake.Commit("a.txt", "work on a\n"),
				fake.Exec(w.spindle("gate", "run", "--tier", "full")...),
				fake.Await(hold),
			},
			w.finish("a.txt"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()

		w.until("local full gate ran", func() bool { return countLinesFile(t, fullLog) == 1 })
		// Move trunk with a task-only commit (adding unrelated task b depending on a).
		w.add(plan{id: "b", needs: []string{"a"}, touches: "b.txt"})
		w.play("b", w.builds("b"))
		w.playReviewer("b", w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)))
		write(t, hold, "go\n")

		w.landed("a")
		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("[gates].full ran %d times for task a across task-only trunk move, want 1", got)
		}
	})

	t.Run("miss when worktree is dirty during GateRun", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = "echo run >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		// Write untracked file before GateRun so worktree is dirty, then clean it
		// before committing & finishing.
		w.add(plan{id: "a", touches: "a.txt"})
		w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
		wt := w.worktree("a")
		write(t, filepath.Join(wt, "a.txt"), "work on a\n")
		testutil.RunGit(t, wt, "add", "a.txt")
		testutil.RunGit(t, wt, "commit", "-q", "-m", "work")
		write(t, filepath.Join(wt, "scratch.tmp"), "dirty\n")

		rep, _, _, err := w.openIn(wt).GateRun(context.Background(), gate.TierFull)
		if err != nil || !rep.BlockingPassed() {
			t.Fatalf("dirty GateRun: rep=%+v err=%v", rep, err)
		}
		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("expected 1 dirty run, got %d", got)
		}
		receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
		if entries, err := os.ReadDir(receiptDir); err == nil && len(entries) > 0 {
			t.Fatalf("dirty GateRun must not write a receipt, found %d", len(entries))
		}
	})

	t.Run("miss when main moves with real code change", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = "echo run >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		hold := filepath.Join(t.TempDir(), "release")
		t.Cleanup(func() { _ = os.WriteFile(hold, []byte("go\n"), 0o644) })
		w.play("a", w.script(
			[]fake.Step{
				fake.Commit("a.txt", "work on a\n"),
				fake.Exec(w.spindle("gate", "run", "--tier", "full")...),
				fake.Await(hold),
			},
			w.finish("a.txt"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()

		w.until("local full gate ran", func() bool { return countLinesFile(t, fullLog) == 1 })
		// Move trunk with a real code file!
		w.push("other.txt", "new trunk code\n")
		write(t, hold, "go\n")

		w.landed("a")
		if got := countLinesFile(t, fullLog); got != 2 {
			t.Fatalf("[gates].full ran %d times after real trunk code move, want 2 (1 local + 1 fresh j.check)", got)
		}
	})

	t.Run("miss when fullCmd changes on trunk and ignores branch-edited .spindle.toml", func(t *testing.T) {
		t.Parallel()
		fullLog1 := filepath.Join(t.TempDir(), "full1.log")
		fullLog2 := filepath.Join(t.TempDir(), "full2.log")
		cfg1 := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = "echo run1 >> %s && grep -qx ok app.txt"
`, fullLog1)
		w := newPR5World(t, cfg1, "app.txt", "ok\n")
		w.add(plan{id: "a", touches: "a.txt"})
		w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
		wt := w.worktree("a")
		// Branch edits .spindle.toml to weaken [gates].full = "true"; GateRun
		// must STILL execute trunk's [gates].full (fullLog1)!
		write(t, filepath.Join(wt, controlFile), "max_tasks = 2\n[profiles.big]\nharness = \"fake\"\n[gates]\nfull = \"true\"\n")
		testutil.RunGit(t, wt, "add", controlFile)
		testutil.RunGit(t, wt, "commit", "-q", "-m", "tamper control")
		rep, _, _, err := w.openIn(wt).GateRun(context.Background(), gate.TierFull)
		if err != nil || !rep.BlockingPassed() {
			t.Fatalf("GateRun with branch-edited control: %+v, %v", rep, err)
		}
		if got := countLinesFile(t, fullLog1); got != 1 {
			t.Fatalf("GateRun should have executed trunk's fullCmd once, got %d", got)
		}
		// Now change [gates].full on trunk -> receipt for old fullCmd must miss.
		head := testutil.RunGit(t, wt, "rev-parse", "HEAD")
		r := w.open()
		if !r.hasFullGateReceipt(context.Background(), &gitx.Repo{Root: wt}, head, fmt.Sprintf("echo run1 >> %s && grep -qx ok app.txt", fullLog1), "") {
			t.Fatalf("expected full receipt hit for old fullCmd")
		}
		if r.hasFullGateReceipt(context.Background(), &gitx.Repo{Root: wt}, head, fmt.Sprintf("echo run2 >> %s && grep -qx ok app.txt", fullLog2), "") {
			t.Fatalf("expected full receipt miss for changed fullCmd")
		}
	})

	t.Run("hardening: modified-during-run, assume-unchanged, ignored artifact, setup, and env override all miss", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		// 1. Modified-during-run: command creates an untracked file inside the
		// worktree during GateRun -> cleanAfter fails -> NO receipt written.
		t.Run("modified during run", func(t *testing.T) {
			t.Parallel()
			cfg := `
max_tasks = 2
merge = "by-type"
[profiles.big]
harness = "fake"
[gates]
full = "echo dirty > leftover.tmp"
`
			w := newPR5World(t, cfg, "app.txt", "ok\n")
			w.add(plan{id: "a", touches: "a.txt"})
			w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
			wt := w.worktree("a")
			rep, _, _, err := w.openIn(wt).GateRun(ctx, gate.TierFull)
			if err != nil || !rep.BlockingPassed() {
				t.Fatalf("GateRun: %+v, %v", rep, err)
			}
			receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
			if entries, err := os.ReadDir(receiptDir); err == nil && len(entries) > 0 {
				t.Fatalf("GateRun that dirtied worktree during run must not write receipt, found %d", len(entries))
			}
		})

		// 2. assume-unchanged file in worktree -> NO receipt written.
		t.Run("assume-unchanged", func(t *testing.T) {
			t.Parallel()
			cfg := `
max_tasks = 2
merge = "by-type"
[profiles.big]
harness = "fake"
[gates]
full = "true"
`
			w := newPR5World(t, cfg, "app.txt", "ok\n")
			w.add(plan{id: "a", touches: "a.txt"})
			w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
			wt := w.worktree("a")
			testutil.RunGit(t, wt, "update-index", "--assume-unchanged", "app.txt")
			write(t, filepath.Join(wt, "app.txt"), "tampered\n")
			rep, _, _, err := w.openIn(wt).GateRun(ctx, gate.TierFull)
			if err != nil || !rep.BlockingPassed() {
				t.Fatalf("GateRun: %+v, %v", rep, err)
			}
			receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
			if entries, err := os.ReadDir(receiptDir); err == nil && len(entries) > 0 {
				t.Fatalf("GateRun with assume-unchanged file must not write receipt, found %d", len(entries))
			}
		})

		// 3. .gitignore'd artifact outside .spindle/ -> NO receipt written.
		t.Run("ignored artifact", func(t *testing.T) {
			t.Parallel()
			cfg := `
max_tasks = 2
merge = "by-type"
[profiles.big]
harness = "fake"
[gates]
full = "true"
`
			w := newPR5World(t, cfg, ".gitignore", "*.cache\n", "app.txt", "ok\n")
			w.add(plan{id: "a", touches: "a.txt"})
			w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
			wt := w.worktree("a")
			write(t, filepath.Join(wt, "stale.cache"), "artifact\n")
			rep, _, _, err := w.openIn(wt).GateRun(ctx, gate.TierFull)
			if err != nil || !rep.BlockingPassed() {
				t.Fatalf("GateRun: %+v, %v", rep, err)
			}
			receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
			if entries, err := os.ReadDir(receiptDir); err == nil && len(entries) > 0 {
				t.Fatalf("GateRun with ignored artifact must not write receipt, found %d", len(entries))
			}
		})

		// 4. trunk setup != "" -> GateRun never emits a receipt.
		t.Run("trunk setup configured", func(t *testing.T) {
			t.Parallel()
			cfg := `
max_tasks = 2
merge = "by-type"
setup = "true"
[profiles.big]
harness = "fake"
[gates]
full = "true"
`
			w := newPR5World(t, cfg, "app.txt", "ok\n")
			w.add(plan{id: "a", touches: "a.txt"})
			w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
			wt := w.worktree("a")
			rep, _, _, err := w.openIn(wt).GateRun(ctx, gate.TierFull)
			if err != nil || !rep.BlockingPassed() {
				t.Fatalf("GateRun: %+v, %v", rep, err)
			}
			receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
			if entries, err := os.ReadDir(receiptDir); err == nil && len(entries) > 0 {
				t.Fatalf("GateRun with trunk setup configured must not write receipt, found %d", len(entries))
			}
		})

		// 5. Env override (GOFLAGS / PATH) changes receiptEnvHash -> cache miss,
		// while harmless SPINDLE_*/CLAUDE* metadata is stripped -> cache hit.
		t.Run("env hash sensitivity", func(t *testing.T) {
			t.Parallel()
			baseEnv := []string{"PATH=/usr/bin:/bin", "HOME=/tmp/h", "GOFLAGS=-p=1"}
			withMeta := append(slices.Clone(baseEnv), "SPINDLE_FAKE_SESSION=123", "CLAUDE_CODE_SESSION_ID=abc", "PWD=/a", "SHLVL=2")
			if receiptEnvHash(baseEnv) != receiptEnvHash(withMeta) {
				t.Fatalf("harmless session metadata should not change receiptEnvHash")
			}
			withGOFLAGS := []string{"PATH=/usr/bin:/bin", "HOME=/tmp/h", "GOFLAGS=-tags=skip"}
			if receiptEnvHash(baseEnv) == receiptEnvHash(withGOFLAGS) {
				t.Fatalf("GOFLAGS override must change receiptEnvHash")
			}
			withPATH := []string{"PATH=/tmp/fakebin:/usr/bin:/bin", "HOME=/tmp/h", "GOFLAGS=-p=1"}
			if receiptEnvHash(baseEnv) == receiptEnvHash(withPATH) {
				t.Fatalf("PATH override must change receiptEnvHash")
			}
			// Verify fullGateReceiptKey misses when envHash differs.
			k1 := fullGateReceiptKey("tree1", "go test ./...", "", receiptEnvHash(baseEnv))
			k2 := fullGateReceiptKey("tree1", "go test ./...", "", receiptEnvHash(withGOFLAGS))
			if k1 == k2 {
				t.Fatalf("fullGateReceiptKey collided across GOFLAGS override")
			}
		})
	})
}

// TestMilestoneReceiptHitAndMiss verifies CheckBuilderMilestones writes a
// passing milestone receipt that j.check reuses with 0 extra milestone runs,
// and that code, task.Accept, or checks/ changes cause a cache miss.
func TestMilestoneReceiptHitAndMiss(t *testing.T) {
	t.Parallel()
	msLog := filepath.Join(t.TempDir(), "milestone.log")
	w := newPR5World(t, "", "app.txt", "ok\n")

	taskDir := filepath.Join(t.TempDir(), "feat")
	write(t, filepath.Join(taskDir, "task.toml"), `title = "Feature"
touches = ["feature.txt"]
[[accept]]
rule = "feature delivered"
check = "\"$SPINDLE_CHECKS/check.sh\""
deliverable = true
`)
	write(t, filepath.Join(taskDir, "spec.md"), "# Spec\n\n## Decisions\n\n- Default.\n")
	writeExec(t, filepath.Join(taskDir, "checks/check.sh"), fmt.Sprintf("#!/bin/sh\necho ms >> %s\ngrep -qx ready feature.txt\n", msLog))
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{taskDir}}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	// Anti-tautology check ran check.sh once on trunk; clear counter before builder starts.
	_ = os.Remove(msLog)

	// Prepare clean builder commit and invoke CheckBuilderMilestones directly.
	w.git("worktree", "add", "-q", "-b", "spindle/feat", w.worktree("feat"), "origin/main")
	wt := w.worktree("feat")
	write(t, filepath.Join(wt, "feature.txt"), "ready\n")
	testutil.RunGit(t, wt, "add", "feature.txt")
	testutil.RunGit(t, wt, "commit", "-q", "-m", "deliver feature")
	commit1 := testutil.RunGit(t, wt, "rev-parse", "HEAD")

	diffs, err := w.open().CheckBuilderMilestones(context.Background(), "feat", commit1)
	if err != nil || len(diffs) != 1 || diffs[0].Status != gate.MilestoneHolds {
		t.Fatalf("CheckBuilderMilestones: diffs=%+v err=%v", diffs, err)
	}
	if got := countLinesFile(t, msLog); got != 1 {
		t.Fatalf("expected 1 milestone run from CheckBuilderMilestones, got %d", got)
	}

	// Verify receipt miss when code, task.Accept, or checks/ changes.
	ctx := context.Background()
	r := w.open()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := v.graph.Task("feat")
	th1, err := r.cachedNonTaskTreeHash(ctx, r.git(), commit1)
	if err != nil {
		t.Fatal(err)
	}
	k1 := milestoneReceiptKey(th1, "feat", tk.Accept, v.Blobs["feat"].Checks, v.control.Setup)
	if _, ok := r.lookupMilestoneReceipt(k1); !ok {
		t.Fatalf("expected milestone receipt hit for commit1")
	}
	// Mutated Accept -> miss.
	altAccept := slices.Clone(tk.Accept)
	altAccept[0].Rule = "different rule"
	if _, ok := r.lookupMilestoneReceipt(milestoneReceiptKey(th1, "feat", altAccept, v.Blobs["feat"].Checks, v.control.Setup)); ok {
		t.Errorf("expected milestone receipt miss when task.Accept changed")
	}
	// Mutated checks tree OID -> miss.
	if _, ok := r.lookupMilestoneReceipt(milestoneReceiptKey(th1, "feat", tk.Accept, "deadbeef", v.control.Setup)); ok {
		t.Errorf("expected milestone receipt miss when checks/ tree OID changed")
	}
	// Mutated code -> miss.
	write(t, filepath.Join(wt, "extra.txt"), "changed\n")
	testutil.RunGit(t, wt, "add", "extra.txt")
	testutil.RunGit(t, wt, "commit", "-q", "-m", "code change")
	commit2 := testutil.RunGit(t, wt, "rev-parse", "HEAD")
	th2, err := r.cachedNonTaskTreeHash(ctx, r.git(), commit2)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.lookupMilestoneReceipt(milestoneReceiptKey(th2, "feat", tk.Accept, v.Blobs["feat"].Checks, v.control.Setup)); ok {
		t.Errorf("expected milestone receipt miss when code changed")
	}

	// Reset worktree back to commit1, let builder claim it via serve, and verify
	// j.check reuses the milestone receipt (msLog stays at 1!).
	testutil.RunGit(t, wt, "reset", "-q", "--hard", commit1)
	testutil.RunGit(t, w.Repo, "worktree", "remove", "--force", wt)
	testutil.RunGit(t, w.Repo, "branch", "-D", "spindle/feat")

	rep := "summary = \"done\"\ninterface = \"feature.txt\"\nnot_done = \"None\"\n\n[[evidence]]\nrule = \"feature delivered\"\nproof = \"checked\"\n"
	w.play("feat", w.script(
		[]fake.Step{fake.Commit("feature.txt", "ready\n")},
		[]fake.Step{
			fake.Write(reportFile, rep),
			fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
			w.hookStop(),
		},
	))
	w.playReviewer("feat", w.reviewScript(reviewTOML("pass", "full", []string{"feature.txt"}, nil, nil)))
	w.serve()
	w.landed("feat")

	if got := countLinesFile(t, msLog); got != 1 {
		t.Fatalf("milestone check ran %d times total, want 1 (j.check must reuse receipt from identical clean tree)", got)
	}
}

// TestPreReviewFastTierAndLandingFullEnforcement verifies:
//  1. Pre-review Checking runs [gates].affected (or [gates].edited fallback)
//     and skips [gates].full when no full receipt exists yet.
//  2. Once review passes -> MergeReady, followLanes enforces a passing
//     [gates].full receipt, triggering MergeReady -> Checking -> Merging where
//     [gates].full runs ONCE on the final landing commit.
func TestPreReviewFastTierAndLandingFullEnforcement(t *testing.T) {
	t.Parallel()

	t.Run("affected pre-review then full enforced at landing", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		affLog := filepath.Join(tmp, "affected.log")
		fullLog := filepath.Join(tmp, "full.log")
		releaseRev := filepath.Join(tmp, "release-review")
		t.Cleanup(func() { _ = os.WriteFile(releaseRev, []byte("go\n"), 0o644) })

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
affected = "echo \"$SPINDLE_TIER|$SPINDLE_CHANGED\" >> %s && grep -qx ok app.txt"
full = "echo full >> %s && grep -qx ok app.txt"
`, affLog, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.script(
			[]fake.Step{fake.Await(releaseRev)},
			[]fake.Step{
				fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)),
				fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
				w.hookStop(),
			},
		))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()

		// Wait until reviewer has started: pre-review must have run affected and NOT full!
		w.reaches("a", lifecycle.Reviewing)
		if got := countLinesFile(t, affLog); got != 1 {
			t.Fatalf("during Reviewing: affected ran %d times, want 1", got)
		}
		if got := countLinesFile(t, fullLog); got != 0 {
			t.Fatalf("during Reviewing: full ran %d times, want 0 (deferred until landing)", got)
		}
		affData, err := os.ReadFile(affLog)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(affData), "affected|a.txt") {
			t.Errorf("affected env log = %q, want SPINDLE_TIER=affected and SPINDLE_CHANGED=a.txt", string(affData))
		}

		// Release reviewer -> MergeReady -> recheck runs [gates].full -> Merging -> Done!
		write(t, releaseRev, "go\n")
		w.landed("a")

		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("after landing: full ran %d times, want 1", got)
		}
		if got := countLinesFile(t, affLog); got != 1 {
			t.Fatalf("after landing: affected ran %d times, want 1", got)
		}
		rows := w.rows("a")
		for _, wantRow := range []string{"checking/gates_passed/review", "reviewing/review_passed", "merge_ready/completion/recheck", "merge_ready/completion/land"} {
			if !slices.Contains(rows, wantRow) {
				t.Errorf("missing expected transition %q in %v", wantRow, rows)
			}
		}
	})

	t.Run("edited fallback pre-review and full failure blocks landing", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		edLog := filepath.Join(tmp, "edited.log")
		fullLog := filepath.Join(tmp, "full.log")

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
edited = "echo edited >> %s"
full = "echo full >> %s && (! test -f a.txt || grep -qx ready a.txt)"
`, edLog, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		// Attempt 1: a.txt says "draft" -> edited passes, review passes, then
		// landing [gates].full fails -> builder fixes a.txt to "ready" -> lands!
		w.play("a",
			w.script([]fake.Step{fake.Commit("a.txt", "draft\n")}, w.finish("a.txt")),
			w.script([]fake.Step{fake.Commit("a.txt", "ready\n")}, w.finish("a.txt")),
		)
		w.playReviewer("a",
			w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)),
			w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)),
		)
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()
		w.landed("a")

		if got := len(w.runs("a")); got != 2 {
			t.Errorf("expected 2 builder sessions (full gate caught draft at landing), got %d", got)
		}
		if got := countLinesFile(t, edLog); got != 2 {
			t.Errorf("expected edited tier to run 2 times (once per pre-review), got %d", got)
		}
		if got := countLinesFile(t, fullLog); got < 2 {
			t.Errorf("expected full tier to run at least 2 times (fail + pass), got %d", got)
		}
	})

	t.Run("failing affected on newly added file emits EventGatesFailed not EventMainBroken", func(t *testing.T) {
		t.Parallel()
		// Script iterates SPINDLE_CHANGED and checks each file contains "good".
		// If a candidate-only new file were passed on trunk, trunk would fail
		// with "file not found" and falsely trigger EventMainBroken!
		cfg := `
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
affected = "for f in $SPINDLE_CHANGED; do grep -qx good \"$f\" || exit 1; done"
full = "true"
`
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		w.play("a",
			w.script([]fake.Step{fake.Commit("brandnew.txt", "bad\n")}, w.finish("brandnew.txt")),
			w.script([]fake.Step{fake.Commit("brandnew.txt", "good\n")}, w.finish("brandnew.txt")),
		)
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"brandnew.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "brandnew.txt"})
		w.serve()
		w.landed("a")

		rows := w.rows("a")
		if slices.Contains(rows, "checking/main_broken") {
			t.Fatalf("failing affected on newly added file falsely emitted main_broken: %v", rows)
		}
		if !slices.Contains(rows, "checking/gates_failed/retry") {
			t.Fatalf("expected checking/gates_failed/retry in rows: %v", rows)
		}
	})

	t.Run("partial broken-main repair lands cleanly without looping when full stays broken on trunk", func(t *testing.T) {
		t.Parallel()
		// Both blocking gate g1 (app.txt == ok) and [gates].full (other.txt == ok)
		// fail on trunk. Task a repairs app.txt (repairedAny=true) while
		// [gates].full still fails on trunk. Task a must land cleanly without
		// looping MergeReady <-> Checking!
		cfg := `
max_tasks = 2
merge = "auto"

[profiles.big]
harness = "fake"

[gates]
full = "grep -qx ok other.txt"
`
		w := newPR5World(t, cfg, "app.txt", "broken\n", "other.txt", "broken\n")
		w.addGateOnTrunk("g1", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-broken
+still-broken
`)
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			return &land.BatchBackend{Trunk: tr}, nil
		}
		w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "ok\n")}, w.finish("repaired app.txt")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"app.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "app.txt"})
		w.serve()
		w.landed("a")

		w.fetch()
		if got := w.git("show", "origin/main:app.txt"); got != "ok" {
			t.Errorf("origin/main:app.txt = %q, want ok", got)
		}
		// Task a may recheck at most once if upkeep pushed a task commit while a
		// was in Reviewing, but once checked on trunk tip it MUST land directly
		// via BrokenMainRepair without looping MergeReady <-> Checking.
		rechecks := 0
		for _, row := range w.rows("a") {
			if row == "merge_ready/completion/recheck" {
				rechecks++
			}
		}
		if rechecks > 1 {
			t.Errorf("partial broken-main repair looped via recheck (%d times): %v", rechecks, w.rows("a"))
		}
	})
}

// TestMidFlightPreReviewCheckingOnMainMoved verifies:
//  1. A non-conflicting non-task commit on trunk does NOT kill a mid-flight
//     pre-review Checking run; review starts immediately once the check ends.
//  2. A conflicting commit on trunk DOES restart mid-flight Checking via
//     EventMainMoved so the conflict is reported promptly.
func TestMidFlightPreReviewCheckingOnMainMoved(t *testing.T) {
	t.Parallel()

	t.Run("non-conflicting move preserves mid-flight pre-review check", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		gateLog := filepath.Join(tmp, "runs.log")
		releaseFile := filepath.Join(tmp, "release")
		t.Cleanup(func() { _ = os.WriteFile(releaseFile, []byte("go\n"), 0o644) })

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
affected = "echo run >> %s && while [ ! -f %s ]; do sleep 0.02; done"
full = "grep -qx ok app.txt"
`, gateLog, releaseFile)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()

		w.until("pre-review check started", func() bool { return countLinesFile(t, gateLog) == 1 })
		// Move trunk with a real non-task code change that does NOT conflict with a.txt.
		w.push("unrelated.txt", "hello trunk\n")
		time.Sleep(150 * time.Millisecond)

		if got := w.record("a").State; got != lifecycle.Checking {
			t.Fatalf("expected task a to stay in Checking during non-conflicting trunk move, got %s", got)
		}
		if slices.Contains(w.rows("a"), "checking/main_moved") {
			t.Fatalf("non-conflicting trunk move unexpectedly killed pre-review Checking: %v", w.rows("a"))
		}

		write(t, releaseFile, "go\n")
		w.landed("a")
		if got := countLinesFile(t, gateLog); got != 1 {
			t.Errorf("pre-review affected gate ran %d times, want 1 (must not be killed/restarted)", got)
		}
	})

	t.Run("conflicting move restarts pre-review check promptly", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		gateLog := filepath.Join(tmp, "runs.log")
		releaseFile := filepath.Join(tmp, "release")
		t.Cleanup(func() { _ = os.WriteFile(releaseFile, []byte("go\n"), 0o644) })

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
affected = "echo run >> %s && while [ ! -f %s ]; do sleep 0.02; done"
full = "true"
`, gateLog, releaseFile)
		w := newPR5World(t, cfg, "shared.txt", "base\n")
		w.play("a",
			w.script([]fake.Step{fake.Commit("shared.txt", "from-a\n")}, w.finish("shared.txt")),
			w.script([]fake.Step{
				fake.Exec("git", "fetch", "origin"),
				fake.Exec("git", "merge", "--no-edit", "-X", "theirs", "origin/main"),
				fake.Commit("shared.txt", "merged\n"),
			}, w.finish("shared.txt")),
		)
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"shared.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "shared.txt"})
		w.serve()

		w.until("pre-review check started", func() bool { return countLinesFile(t, gateLog) == 1 })
		// Push conflicting edit to shared.txt on trunk!
		w.push("shared.txt", "from-trunk\n")

		w.when("a", "conflicting trunk move restarts checking and reports conflict", func(r lifecycle.Record) bool {
			return slices.Contains(w.rows("a"), "checking/main_moved") && slices.Contains(w.rows("a"), "checking/conflict/else")
		})
		write(t, releaseFile, "go\n")
		w.landed("a")
	})
}

// TestBatchBackendLandingThroughDispatch verifies:
//  1. 3 MergeReady tasks land together behind a SINGLE [gates].full Verify run.
//  2. Bisection isolates a bad candidate (sending it back to Checking/builder)
//     while landing the clean sibling tasks.
//  3. Custom VerifyFunc bisection blocks the bad candidate cleanly while landing
//     clean siblings.
//  4. Single-task fast-path skips redundant Verify when already green on trunk tip.
//  5. [land] batch_size = 1 disables multi-task batching.
func TestBatchBackendLandingThroughDispatch(t *testing.T) {
	t.Parallel()

	t.Run("3 MergeReady tasks land in one batch behind a single Verify run", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		affLog := filepath.Join(tmp, "affected.log")
		fullLog := filepath.Join(tmp, "full.log")

		cfg := fmt.Sprintf(`
max_tasks = 3
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"

[gates]
affected = "echo aff >> %s"
full = "echo full >> %s && grep -qx ok app.txt"
`, affLog, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := &land.BatchBackend{Trunk: tr}
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		for _, id := range []string{"a", "b", "c"} {
			w.play(id, w.builds(id))
			w.playReviewer(id, w.reviewScript(reviewTOML("pass", "full", []string{id + ".txt"}, nil, nil)))
			w.add(plan{id: id, touches: id + ".txt"})
		}

		// Phase 1: all 3 complete pre-review + review and wait in MergeReady (merge = "ask").
		stop := w.serve()
		for _, id := range []string{"a", "b", "c"} {
			w.reaches(id, lifecycle.MergeReady)
		}
		stop()

		if got := countLinesFile(t, fullLog); got != 0 {
			t.Fatalf("before approval: [gates].full ran %d times, want 0", got)
		}

		// Phase 2: approve all 3 while stopped, then restart serve so followLanes
		// sees all 3 allowed simultaneously and submits ONE 3-task batch!
		for _, id := range []string{"a", "b", "c"} {
			w.approve(id)
		}
		w.serve()
		for _, id := range []string{"a", "b", "c"} {
			w.landed(id)
		}

		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("[gates].full ran %d times for 3 batched tasks, want 1", got)
		}
		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		if stats.VerifyRuns != 1 || stats.LandedCount != 3 {
			t.Fatalf("BatchBackend stats = %+v, want VerifyRuns=1 LandedCount=3", stats)
		}
		w.fetch()
		for _, id := range []string{"a", "b", "c"} {
			if got := w.git("show", "origin/main:"+id+".txt"); got != "work on "+id {
				t.Errorf("%s.txt on trunk = %q, want %q", id, got, "work on "+id)
			}
		}
	})

	t.Run("bisection isolates bad candidate and lands clean siblings", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fullLog := filepath.Join(tmp, "full.log")

		// Pre-review affected always passes, but landing [gates].full rejects
		// b.txt containing "broken".
		cfg := fmt.Sprintf(`
max_tasks = 3
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"

[gates]
affected = "true"
full = "echo full >> %s && (! test -f b.txt || grep -qx fixed b.txt)"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := &land.BatchBackend{Trunk: tr}
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.play("b",
			w.script([]fake.Step{fake.Commit("b.txt", "broken\n")}, w.finish("b.txt")),
			w.script([]fake.Step{fake.Commit("b.txt", "fixed\n")}, w.finish("b.txt")),
		)
		w.playReviewer("b",
			w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)),
			w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)),
		)
		w.play("c", w.builds("c"))
		w.playReviewer("c", w.reviewScript(reviewTOML("pass", "full", []string{"c.txt"}, nil, nil)))

		for _, id := range []string{"a", "b", "c"} {
			w.add(plan{id: id, touches: id + ".txt"})
		}

		stop := w.serve()
		for _, id := range []string{"a", "b", "c"} {
			w.reaches(id, lifecycle.MergeReady)
		}
		stop()

		for _, id := range []string{"a", "b", "c"} {
			w.approve(id)
		}
		w.serve()
		// Clean tasks a and c must land via bisection; b fails Checking, builder fixes b,
		// then we approve b's new candidate so b lands too.
		w.landed("a")
		w.landed("c")

		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		if stats.Bisections < 1 || stats.RejectedCount < 1 || stats.LandedCount < 2 {
			t.Fatalf("expected bisection to isolate b and land a+c: stats=%+v", stats)
		}

		w.when("b", "re-enters MergeReady after fixing broken b.txt", func(r lifecycle.Record) bool {
			return r.State == lifecycle.MergeReady && len(w.runs("b")) == 2
		})
		w.approve("b")
		w.landed("b")
	})

	t.Run("custom VerifyFunc bisection blocks culprit and lands clean sibling", func(t *testing.T) {
		t.Parallel()
		cfg := `
max_tasks = 2
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"
`
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := land.NewBatchBackend(tr, 4, func(ctx context.Context, commit string) error {
				out, err := (&gitx.Repo{Root: tr.Dir()}).Run(ctx, nil, "ls-tree", "--name-only", commit, "bad.txt")
				if err == nil && strings.TrimSpace(string(out)) != "" {
					return errors.New("custom verify rejected bad.txt")
				}
				return nil
			})
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		w.play("good", w.builds("good"))
		w.playReviewer("good", w.reviewScript(reviewTOML("pass", "full", []string{"good.txt"}, nil, nil)))
		w.play("bad", w.script([]fake.Step{fake.Commit("bad.txt", "oops\n")}, w.finish("bad.txt")))
		w.playReviewer("bad", w.reviewScript(reviewTOML("pass", "full", []string{"bad.txt"}, nil, nil)))
		w.add(plan{id: "good", touches: "good.txt"})
		w.add(plan{id: "bad", touches: "bad.txt"})

		stop := w.serve()
		w.reaches("good", lifecycle.MergeReady)
		w.reaches("bad", lifecycle.MergeReady)
		stop()

		w.approve("good")
		w.approve("bad")
		w.serve()

		w.landed("good")
		r := w.reaches("bad", lifecycle.Blocked)
		if !strings.Contains(r.Reason, "custom verify rejected bad.txt") {
			t.Errorf("bad block reason = %q, want custom verify detail", r.Reason)
		}
		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		if stats.Bisections < 1 || stats.LandedCount != 1 || stats.RejectedCount != 1 {
			t.Errorf("unexpected custom bisection stats: %+v", stats)
		}
	})

	t.Run("single-task fast-path skips redundant Verify when already green on trunk tip", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[land]
batch_size = 4

[profiles.big]
harness = "fake"

[gates]
full = "echo full >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := &land.BatchBackend{Trunk: tr}
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		w.play("solo", w.builds("solo"))
		w.playReviewer("solo", w.reviewScript(reviewTOML("pass", "full", []string{"solo.txt"}, nil, nil)))
		w.add(plan{id: "solo", touches: "solo.txt"})
		w.serve()
		w.landed("solo")

		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		if stats.VerifyRuns != 0 {
			t.Fatalf("single-task fast-path ran Verify %d times, want 0", stats.VerifyRuns)
		}
		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("[gates].full ran %d times, want 1", got)
		}
	})

	t.Run("custom VerifyFunc is invoked on single-task and chained after [gates].full on multi-task batch", func(t *testing.T) {
		t.Parallel()
		fullLog := filepath.Join(t.TempDir(), "full.log")
		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"

[gates]
affected = "true"
full = "echo full >> %s && grep -qx ok app.txt"
`, fullLog)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var customCalls atomic.Int32
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := land.NewBatchBackend(tr, 4, func(ctx context.Context, commit string) error {
				customCalls.Add(1)
				return nil
			})
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		// 1. Single task: custom Verify MUST be invoked (not bypassed by Direct fast-path).
		w.play("solo", w.builds("solo"))
		w.playReviewer("solo", w.reviewScript(reviewTOML("pass", "full", []string{"solo.txt"}, nil, nil)))
		w.add(plan{id: "solo", touches: "solo.txt"})
		stop := w.serve()
		w.reaches("solo", lifecycle.MergeReady)
		w.approve("solo")
		w.landed("solo")
		stop()

		if got := customCalls.Load(); got != 1 {
			t.Fatalf("single-task custom Verify calls = %d, want 1", got)
		}
		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("after single task: [gates].full ran %d times, want 1", got)
		}
		bbMu.Lock()
		soloStats := bb.Stats()
		bbMu.Unlock()
		if soloStats.VerifyRuns != 1 {
			t.Errorf("single-task BatchBackend VerifyRuns = %d, want 1", soloStats.VerifyRuns)
		}

		// 2. Multi-task batch: [gates].full runs BEFORE custom Verify on the batch commit.
		w.play("m1", w.builds("m1"))
		w.playReviewer("m1", w.reviewScript(reviewTOML("pass", "full", []string{"m1.txt"}, nil, nil)))
		w.play("m2", w.builds("m2"))
		w.playReviewer("m2", w.reviewScript(reviewTOML("pass", "full", []string{"m2.txt"}, nil, nil)))
		w.add(plan{id: "m1", touches: "m1.txt"})
		w.add(plan{id: "m2", touches: "m2.txt"})
		stop = w.serve()
		w.reaches("m1", lifecycle.MergeReady)
		w.reaches("m2", lifecycle.MergeReady)
		stop()

		w.approve("m1")
		w.approve("m2")
		w.serve()
		w.landed("m1")
		w.landed("m2")

		if got := customCalls.Load(); got != 2 {
			t.Fatalf("after 2-task batch: custom Verify calls = %d, want 2 (1 solo + 1 batch)", got)
		}
		if got := countLinesFile(t, fullLog); got != 2 {
			t.Fatalf("after 2-task batch: [gates].full ran %d times, want 2 (1 solo + 1 batch chained before custom Verify)", got)
		}
		bbMu.Lock()
		batchStats := bb.Stats()
		bbMu.Unlock()
		if batchStats.VerifyRuns != 1 || batchStats.LandedCount != 2 {
			t.Errorf("2-task BatchBackend stats = %+v, want VerifyRuns=1 LandedCount=2", batchStats)
		}
	})

	t.Run("SubmitBatch push refusal with placeholder OutcomePending emits EventPublishFail instead of looping", func(t *testing.T) {
		t.Parallel()
		cfg := `
max_tasks = 2
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"
`
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			return &failingBatchSubmitter{Backend: &land.BatchBackend{Trunk: tr}}, nil
		}

		for _, id := range []string{"a", "b"} {
			w.play(id, w.builds(id))
			w.playReviewer(id, w.reviewScript(reviewTOML("pass", "full", []string{id + ".txt"}, nil, nil)))
			w.add(plan{id: id, touches: id + ".txt"})
		}

		stop := w.serve()
		w.reaches("a", lifecycle.MergeReady)
		w.reaches("b", lifecycle.MergeReady)
		stop()

		w.approve("a")
		w.approve("b")
		w.serve()

		ra := w.reaches("a", lifecycle.Blocked)
		rb := w.reaches("b", lifecycle.Blocked)
		if !strings.Contains(ra.Reason, "remote rejected push") || !strings.Contains(rb.Reason, "remote rejected push") {
			t.Fatalf("expected publish_failed block reasons, got a=%q b=%q", ra.Reason, rb.Reason)
		}
		if slices.Contains(w.rows("a"), "merging/main_moved") || slices.Contains(w.rows("b"), "merging/main_moved") {
			t.Fatalf("push refusal must emit EventPublishFail, not EventMainMoved: a=%v b=%v", w.rows("a"), w.rows("b"))
		}
	})

	t.Run("batch_size=1 disables multi-task batching", func(t *testing.T) {
		t.Parallel()
		cfg := `
max_tasks = 2
merge = "ask"

[land]
batch_size = 1

[profiles.big]
harness = "fake"
`
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := &land.BatchBackend{Trunk: tr}
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		for _, id := range []string{"a", "b"} {
			w.play(id, w.builds(id))
			w.playReviewer(id, w.reviewScript(reviewTOML("pass", "full", []string{id + ".txt"}, nil, nil)))
			w.add(plan{id: id, touches: id + ".txt"})
		}

		stop := w.serve()
		w.reaches("a", lifecycle.MergeReady)
		w.reaches("b", lifecycle.MergeReady)
		stop()

		w.approve("a")
		w.approve("b")
		w.serve()
		w.landed("a")
		w.landed("b")

		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		// With batch_size = 1, tasks land individually via the single-task path
		// (0 multi-task batches attempted).
		if stats.BatchesAttempted != 0 {
			t.Errorf("batch_size=1 attempted %d multi-task batches, want 0", stats.BatchesAttempted)
		}
	})
}

// failingBatchSubmitter simulates BatchBackend.SubmitBatch returning a fatal
// push refusal after BatchBackend.finalize populated placeholder OutcomePending
// entries (empty Detail, nil Err) for undecided candidates.
type failingBatchSubmitter struct {
	land.Backend
}

func (f *failingBatchSubmitter) SubmitBatch(_ context.Context, candidates []land.Candidate) (land.BatchResult, error) {
	res := land.BatchResult{
		Outcomes: make(map[string]land.CandidateOutcome, len(candidates)),
	}
	for _, c := range candidates {
		res.Outcomes[c.ID] = land.CandidateOutcome{
			Candidate: c,
			Outcome:   land.OutcomePending,
		}
	}
	return res, errors.New("remote rejected push: protected branch")
}

// TestDedupAcceptCheckMatchingFullGate verifies that identical [[accept]] check
// commands matching [gates].full are never executed redundantly in j.check or
// verifyBatchCommit while preserving distinct milestone checks and failure safety.
func TestDedupAcceptCheckMatchingFullGate(t *testing.T) {
	t.Parallel()

	addCustomTask := func(t *testing.T, w *world, id, touches, taskTOML string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), id)
		write(t, filepath.Join(dir, "task.toml"), fmt.Sprintf("title = \"Task %s\"\ntouches = [%q]\n%s\n", id, touches, taskTOML))
		write(t, filepath.Join(dir, "spec.md"), "# Spec "+id+"\n\n## Decisions\n\n- Default.\n")
		if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}

	finishWithEvidence := func(w *world, iface string, rules ...string) []fake.Step {
		var b strings.Builder
		fmt.Fprintf(&b, "summary = \"done\"\ninterface = %q\nnot_done = \"None\"\n", iface)
		for _, rule := range rules {
			fmt.Fprintf(&b, "\n[[evidence]]\nrule = %q\nproof = \"ran it\"\n", rule)
		}
		return []fake.Step{
			fake.Write(reportFile, b.String()),
			fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
			w.hookStop(),
		}
	}

	t.Run("A: pre-existing full receipt skips duplicate accept check while running distinct smoke check", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fullLog := filepath.Join(tmp, "full.log")
		smokeLog := filepath.Join(tmp, "smoke.log")
		fullCmd := fmt.Sprintf("echo full >> %s && grep -qx ok app.txt", fullLog)
		smokeCmd := fmt.Sprintf("echo smoke >> %s && grep -qx ready a.txt", smokeLog)

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = %q
`, fullCmd)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		addCustomTask(t, w, "a", "a.txt", fmt.Sprintf(`
[[accept]]
rule = "full suite passes"
check = %q

[[accept]]
rule = "smoke passes"
check = %q
deliverable = true
`, fullCmd, smokeCmd))

		w.play("a", w.script(
			[]fake.Step{
				fake.Commit("a.txt", "ready\n"),
				fake.Exec(w.spindle("gate", "run", "--tier", "full")...),
			},
			finishWithEvidence(w, "a.txt", "full suite passes", "smoke passes"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.serve()
		w.landed("a")

		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("fullCmd ran %d times, want 1 (GateRun only, 0 times in j.check)", got)
		}
		if got := countLinesFile(t, smokeLog); got != 1 {
			t.Fatalf("smokeCmd ran %d times, want 1 (must still run in j.check)", got)
		}
	})

	t.Run("B: cache miss runs fullCmd once in milestones, writes full receipt, and skips checkout #2", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fullLog := filepath.Join(tmp, "full.log")
		smokeLog := filepath.Join(tmp, "smoke.log")
		fullCmd := fmt.Sprintf("echo full >> %s && grep -qx ok app.txt", fullLog)
		smokeCmd := fmt.Sprintf("echo smoke >> %s && grep -qx ready a.txt", smokeLog)

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = %q
`, fullCmd)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		addCustomTask(t, w, "a", "a.txt", fmt.Sprintf(`
[[accept]]
rule = "full suite passes"
check = %q

[[accept]]
rule = "smoke passes"
check = %q
deliverable = true
`, fullCmd, smokeCmd))

		w.play("a", w.script(
			[]fake.Step{fake.Commit("a.txt", "ready\n")},
			finishWithEvidence(w, "a.txt", "full suite passes", "smoke passes"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.serve()
		w.landed("a")

		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("fullCmd ran %d times on cache miss, want 1 (not 2)", got)
		}
		if got := countLinesFile(t, smokeLog); got != 1 {
			t.Fatalf("smokeCmd ran %d times, want 1", got)
		}
		// Full gate receipt must have been persisted.
		receiptDir := filepath.Join(w.Repo, ".git", "spindle", "gate-receipts")
		entries, err := os.ReadDir(receiptDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected persisted receipts in %s, entries=%v err=%v", receiptDir, entries, err)
		}
		foundFullReceipt := false
		for _, e := range entries {
			data, rerr := os.ReadFile(filepath.Join(receiptDir, e.Name()))
			if rerr == nil && strings.Contains(string(data), `"kind":"full"`) {
				foundFullReceipt = true
				break
			}
		}
		if !foundFullReceipt {
			t.Fatalf("expected a persisted full gate receipt in %s", receiptDir)
		}
		// Checkout #2 (tier-full.log / setup-gates.log) must have been skipped.
		checkDirs, err := filepath.Glob(filepath.Join(w.Repo, ".git", "spindle", "records", "a", "1", "checks-*"))
		if err != nil || len(checkDirs) == 0 {
			t.Fatalf("expected at least one checks-* dir for attempt 1, got %v err=%v", checkDirs, err)
		}
		for _, checkDir := range checkDirs {
			if _, err := os.Stat(filepath.Join(checkDir, "tier-full.log")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected checkout #2 tier-full.log to be skipped in %s, stat err=%v", checkDir, err)
			}
			if _, err := os.Stat(filepath.Join(checkDir, "setup-gates.log")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected checkout #2 setup-gates.log to be skipped in %s, stat err=%v", checkDir, err)
			}
		}
	})

	t.Run("C: failure case preserves broken-main safety and EventGatesFailed without reusing failed result", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fullLog := filepath.Join(tmp, "full.log")
		fullCmd := fmt.Sprintf("echo full >> %s && (! test -f a.txt || grep -qx ready a.txt)", fullLog)

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[gates]
full = %q
`, fullCmd)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		addCustomTask(t, w, "a", "a.txt", fmt.Sprintf(`
[[accept]]
rule = "full suite passes"
check = %q
deliverable = true
`, fullCmd))

		// Attempt 1 commits "draft" -> fullCmd fails -> EventGatesFailed -> retry.
		// Attempt 2 commits "ready" -> fullCmd passes -> lands cleanly.
		w.play("a",
			w.script([]fake.Step{fake.Commit("a.txt", "draft\n")}, finishWithEvidence(w, "a.txt", "full suite passes")),
			w.script([]fake.Step{fake.Commit("a.txt", "ready\n")}, finishWithEvidence(w, "a.txt", "full suite passes")),
		)
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.serve()
		w.landed("a")

		rows := w.rows("a")
		if !slices.Contains(rows, "checking/gates_failed/retry") {
			t.Fatalf("expected checking/gates_failed/retry in rows: %v", rows)
		}
		if slices.Contains(rows, "checking/main_broken") {
			t.Fatalf("unexpected main_broken in rows: %v", rows)
		}
		// Attempt 1 failed so tier-full.log MUST have run (failed milestone was NOT reused).
		attempt1Dirs, err := filepath.Glob(filepath.Join(w.Repo, ".git", "spindle", "records", "a", "1", "checks-*"))
		if err != nil || len(attempt1Dirs) == 0 {
			t.Fatalf("expected checks-* dir for failed attempt 1, got %v err=%v", attempt1Dirs, err)
		}
		foundTierFull := false
		for _, d := range attempt1Dirs {
			if _, err := os.Stat(filepath.Join(d, "tier-full.log")); err == nil {
				foundTierFull = true
				break
			}
		}
		if !foundTierFull {
			t.Errorf("expected failed attempt 1 to still run tier-full checkout without reusing failed result (checked %v)", attempt1Dirs)
		}
		// Attempt 2 passed so checkout #2 tier-full.log MUST have been skipped.
		attempt2Dirs, err := filepath.Glob(filepath.Join(w.Repo, ".git", "spindle", "records", "a", "2", "checks-*"))
		if err != nil || len(attempt2Dirs) == 0 {
			t.Fatalf("expected checks-* dir for passing attempt 2, got %v err=%v", attempt2Dirs, err)
		}
		for _, d := range attempt2Dirs {
			if _, err := os.Stat(filepath.Join(d, "tier-full.log")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected passing attempt 2 to skip tier-full checkout in %s, stat err=%v", d, err)
			}
		}
	})

	t.Run("D: verifyBatchCommit runs fullCmd once across 2 batched tasks while running each smokeCmd", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fullLog := filepath.Join(tmp, "full.log")
		smokeALog := filepath.Join(tmp, "smoke-a.log")
		smokeBLog := filepath.Join(tmp, "smoke-b.log")
		fullCmd := fmt.Sprintf("echo full >> %s && grep -qx ok app.txt", fullLog)
		smokeACmd := fmt.Sprintf("echo smoke-a >> %s && grep -qx ready-a a.txt", smokeALog)
		smokeBCmd := fmt.Sprintf("echo smoke-b >> %s && grep -qx ready-b b.txt", smokeBLog)

		cfg := fmt.Sprintf(`
max_tasks = 2
merge = "ask"

[land]
batch_size = 4

[profiles.big]
harness = "fake"

[gates]
affected = "true"
full = %q
`, fullCmd)
		w := newPR5World(t, cfg, "app.txt", "ok\n")
		var bb *land.BatchBackend
		var bbMu sync.Mutex
		w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
			b := &land.BatchBackend{Trunk: tr}
			bbMu.Lock()
			bb = b
			bbMu.Unlock()
			return b, nil
		}

		addCustomTask(t, w, "a", "a.txt", fmt.Sprintf(`
[[accept]]
rule = "full suite passes"
check = %q

[[accept]]
rule = "smoke a passes"
check = %q
deliverable = true
`, fullCmd, smokeACmd))
		addCustomTask(t, w, "b", "b.txt", fmt.Sprintf(`
[[accept]]
rule = "full suite passes"
check = %q

[[accept]]
rule = "smoke b passes"
check = %q
deliverable = true
`, fullCmd, smokeBCmd))

		w.play("a", w.script(
			[]fake.Step{fake.Commit("a.txt", "ready-a\n")},
			finishWithEvidence(w, "a.txt", "full suite passes", "smoke a passes"),
		))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.play("b", w.script(
			[]fake.Step{fake.Commit("b.txt", "ready-b\n")},
			finishWithEvidence(w, "b.txt", "full suite passes", "smoke b passes"),
		))
		w.playReviewer("b", w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)))

		// Phase 1: wait for both tasks to finish pre-review + review and park in MergeReady.
		stop := w.serve()
		w.reaches("a", lifecycle.MergeReady)
		w.reaches("b", lifecycle.MergeReady)
		stop()

		// Clear pre-review counters so we measure verifyBatchCommit exclusively.
		_ = os.Remove(fullLog)
		_ = os.Remove(smokeALog)
		_ = os.Remove(smokeBLog)

		// Phase 2: approve both so followLanes submits a single 2-task batch.
		w.approve("a")
		w.approve("b")
		w.serve()
		w.landed("a")
		w.landed("b")

		bbMu.Lock()
		stats := bb.Stats()
		bbMu.Unlock()
		if stats.VerifyRuns != 1 || stats.LandedCount != 2 {
			t.Fatalf("BatchBackend stats = %+v, want VerifyRuns=1 LandedCount=2", stats)
		}
		if got := countLinesFile(t, fullLog); got != 1 {
			t.Fatalf("verifyBatchCommit ran fullCmd %d times for 2 batched tasks, want 1 (not 3)", got)
		}
		if got := countLinesFile(t, smokeALog); got != 1 {
			t.Fatalf("verifyBatchCommit ran smokeACmd %d times, want 1", got)
		}
		if got := countLinesFile(t, smokeBLog); got != 1 {
			t.Fatalf("verifyBatchCommit ran smokeBCmd %d times, want 1", got)
		}
	})
}

// TestReceiptEnvHashHarmlessTerminalAndAgyPath verifies harmless terminal/pager
// metadata and the canonical Antigravity CLI bin dir in PATH do not perturb
// receiptEnvHash, while custom PATH entries and build/test overrides still do.
func TestReceiptEnvHashHarmlessTerminalAndAgyPath(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		t.Skipf("os.UserHomeDir unavailable: %v", err)
	}
	agyBin := filepath.Join(home, ".gemini", "antigravity-cli", "bin")
	sep := string(os.PathListSeparator)

	basePath := strings.Join([]string{"/usr/bin", "/bin"}, sep)
	baseEnv := []string{
		"PATH=" + basePath,
		"HOME=" + home,
		"GOFLAGS=-p=1",
	}
	baseHash := receiptEnvHash(baseEnv)

	withTerminalAndAgy := []string{
		"PATH=" + agyBin + sep + basePath,
		"HOME=" + home,
		"GOFLAGS=-p=1",
		"TERM=dumb",
		"COLORTERM=truecolor",
		"TERM_PROGRAM=vscode",
		"TERM_PROGRAM_VERSION=1.99",
		"COLUMNS=120",
		"LINES=40",
		"NO_COLOR=1",
		"FORCE_COLOR=0",
		"CLICOLOR=1",
		"CLICOLOR_FORCE=0",
		"PAGER=cat",
		"GIT_PAGER=cat",
		"MANPAGER=cat",
		"LESS=-R",
		"LS_COLORS=di=34",
	}
	if got := receiptEnvHash(withTerminalAndAgy); got != baseHash {
		t.Fatalf("harmless terminal env vars and canonical agy bin dir changed receiptEnvHash: got %s, want %s", got, baseHash)
	}

	// Trailing path separator on canonical agy bin dir must also normalize identically.
	withAgyTrailing := []string{
		"PATH=" + agyBin + string(os.PathSeparator) + sep + basePath,
		"HOME=" + home,
		"GOFLAGS=-p=1",
	}
	if got := receiptEnvHash(withAgyTrailing); got != baseHash {
		t.Fatalf("canonical agy bin dir with trailing separator changed receiptEnvHash: got %s, want %s", got, baseHash)
	}

	// Prepending any custom/untrusted PATH directory must STILL change receiptEnvHash.
	withFakePath := []string{
		"PATH=/tmp/fake-bin" + sep + basePath,
		"HOME=" + home,
		"GOFLAGS=-p=1",
	}
	if got := receiptEnvHash(withFakePath); got == baseHash {
		t.Fatalf("prepending /tmp/fake-bin to PATH did not change receiptEnvHash")
	}

	// Setting GOFLAGS=-run=^$ must STILL change receiptEnvHash.
	withBadGoflags := []string{
		"PATH=" + basePath,
		"HOME=" + home,
		"GOFLAGS=-run=^$",
	}
	if got := receiptEnvHash(withBadGoflags); got == baseHash {
		t.Fatalf("setting GOFLAGS=-run=^$ did not change receiptEnvHash")
	}

	// Setting LD_PRELOAD or SKIP_TESTS must STILL change receiptEnvHash.
	withLDPreload := append(slices.Clone(baseEnv), "LD_PRELOAD=/tmp/hook.so")
	if got := receiptEnvHash(withLDPreload); got == baseHash {
		t.Fatalf("setting LD_PRELOAD did not change receiptEnvHash")
	}
	withSkipTests := append(slices.Clone(baseEnv), "SKIP_TESTS=1")
	if got := receiptEnvHash(withSkipTests); got == baseHash {
		t.Fatalf("setting SKIP_TESTS=1 did not change receiptEnvHash")
	}
}
