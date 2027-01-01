package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/telemetry"
)

func TestGateFlakeRetriesEnvParsing(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", 1},
		{"0", 0},
		{"-3", 0},
		{"1", 1},
		{"2", 2},
		{"5", 2},
		{"not-a-number", 1},
		{" 2 ", 2},
	}
	for _, tc := range cases {
		t.Run("env="+tc.env, func(t *testing.T) {
			t.Setenv("SPINDLE_GATE_FLAKE_RETRIES", tc.env)
			if got := gateFlakeRetries(); got != tc.want {
				t.Fatalf("gateFlakeRetries() = %d, want %d", got, tc.want)
			}
		})
	}

	if got := retryLogPath("/tmp/checks/gate-lint.log", 1); got != "/tmp/checks/gate-lint-retry.log" {
		t.Fatalf("retryLogPath(1) = %q, want /tmp/checks/gate-lint-retry.log", got)
	}
	if got := retryLogPath("/tmp/checks/tier-full.log", 2); got != "/tmp/checks/tier-full-retry-2.log" {
		t.Fatalf("retryLogPath(2) = %q, want /tmp/checks/tier-full-retry-2.log", got)
	}
}

func waitTelemetryRecord(t *testing.T, repo *Repo, taskID string, outcome telemetry.Outcome) telemetry.Record {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		res, err := telemetry.Open(repo.dir).ReadAll()
		if err != nil {
			t.Fatalf("ReadAll telemetry: %v", err)
		}
		for _, rec := range res.Records {
			if rec.TaskID == taskID && rec.Outcome == outcome {
				return rec
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for telemetry record (%s, %s); got %+v", taskID, outcome, res.Records)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func findCheckLog(t *testing.T, repo *Repo, taskID, baseName string) string {
	t.Helper()
	pattern := filepath.Join(repo.recordsOf(taskID, 1), "checks-*", baseName)
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %q: %v", pattern, err)
	}
	if len(matches) == 0 {
		t.Fatalf("expected check log matching %q, found none", pattern)
	}
	return matches[0]
}

// TestCheckingBlockingGateFlakeRetriesOnceInSameCheckout verifies that a
// transient single-run failure on a blocking trunk gate is retried once in the
// exact same clean checkout, succeeds without blaming the builder, preserves
// both the initial failure log and the sibling retry log, and increments flake
// telemetry.
func TestCheckingBlockingGateFlakeRetriesOnceInSameCheckout(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")

	stateDir := t.TempDir()
	marker := filepath.Join(stateDir, "flaked")
	dirsLog := filepath.Join(stateDir, "dirs.log")

	// Flake once on the candidate (where a.txt exists), then pass on immediate
	// retry. On unmodified trunk (no a.txt), check app.txt deterministically so
	// gate proving passes.
	cmd := fmt.Sprintf(
		`if [ -f a.txt ]; then pwd >> %q; if [ ! -f %q ]; then touch %q; echo "transient flake"; exit 1; fi; fi; grep -qx ok app.txt`,
		dirsLog, marker, marker,
	)
	w.addGateOnTrunk("flaky-check", fmt.Sprintf(`
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = %q
inputs = ["a.txt", "app.txt"]
blocks = "yes"
`, cmd), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)

	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	w.merge("a")
	w.gone("a")

	if runs := w.runs("a"); len(runs) != 1 {
		t.Fatalf("builder was blamed/restarted despite 1x flake retry: got %d sessions", len(runs))
	}
	if slices.Contains(w.rows("a"), "checking/gates_failed/retry") {
		t.Fatalf("expected no EventGatesFailed row after flake retry, rows=%v", w.rows("a"))
	}

	// Verify both attempts ran in the exact same clean checkout directory.
	rawDirs, err := os.ReadFile(dirsLog)
	if err != nil {
		t.Fatalf("read dirs log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawDirs)), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 gate invocations (initial + retry), got %d: %v", len(lines), lines)
	}
	if lines[0] != lines[1] {
		t.Fatalf("retry ran in a different checkout: initial=%q retry=%q", lines[0], lines[1])
	}

	// Verify initial failure log and sibling retry log are both preserved.
	repo := w.open()
	initLog := findCheckLog(t, repo, "a", "gate-flaky-check.log")
	retryLog := findCheckLog(t, repo, "a", "gate-flaky-check-retry.log")
	if data, err := os.ReadFile(initLog); err != nil || !strings.Contains(string(data), "transient flake") {
		t.Fatalf("initial failure log missing expected output: err=%v content=%q", err, string(data))
	}
	if _, err := os.Stat(retryLog); err != nil {
		t.Fatalf("retry log missing: %v", err)
	}

	// Verify telemetry recorded GateFlakes == 1.
	rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeDone)
	if rec.GateFlakes != 1 {
		t.Fatalf("telemetry GateFlakes = %d, want 1", rec.GateFlakes)
	}
}

// TestCheckingFullTierFlakeRetriesOnceAndPersistsReceipt verifies that a
// transient single-run failure on [gates].full is retried once in the same
// clean checkout, succeeds without blaming the builder, preserves both logs,
// persists the passing full-gate receipt on candCodeTree, and records flake
// telemetry.
func TestCheckingFullTierFlakeRetriesOnceAndPersistsReceipt(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	marker := filepath.Join(stateDir, "full-flaked")
	dirsLog := filepath.Join(stateDir, "full-dirs.log")

	fullCmd := fmt.Sprintf(
		`pwd >> %q; if [ ! -f %q ]; then touch %q; echo "full tier transient flake"; exit 1; fi; echo "full tier passed"`,
		dirsLog, marker, marker,
	)
	cfg := control + fmt.Sprintf("\n[gates]\nfull = %q\n", fullCmd)
	w := newWorld(t, controlFile, cfg, "app.txt", "ok\n")

	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	w.merge("a")
	w.gone("a")

	if runs := w.runs("a"); len(runs) != 1 {
		t.Fatalf("expected 1 builder session, got %d", len(runs))
	}

	rawDirs, err := os.ReadFile(dirsLog)
	if err != nil {
		t.Fatalf("read dirs log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawDirs)), "\n")
	if len(lines) != 2 || lines[0] != lines[1] {
		t.Fatalf("expected 2 runs in same checkout, got %v", lines)
	}

	repo := w.open()
	initLog := findCheckLog(t, repo, "a", "tier-full.log")
	retryLog := findCheckLog(t, repo, "a", "tier-full-retry.log")
	if data, err := os.ReadFile(initLog); err != nil || !strings.Contains(string(data), "full tier transient flake") {
		t.Fatalf("tier-full.log missing initial output: err=%v content=%q", err, string(data))
	}
	if data, err := os.ReadFile(retryLog); err != nil || !strings.Contains(string(data), "full tier passed") {
		t.Fatalf("tier-full-retry.log missing retry output: err=%v content=%q", err, string(data))
	}

	// Verify the passing full-gate receipt was persisted on the landed tree.
	w.git("fetch", "-q")
	headCommit := w.git("rev-parse", "origin/main")
	treeHash, err := repo.cachedNonTaskTreeHash(context.Background(), &gitx.Repo{Root: w.Repo}, headCommit)
	if err != nil || treeHash == "" {
		t.Fatalf("cachedNonTaskTreeHash: %q, %v", treeHash, err)
	}
	fullKey := fullGateReceiptKey(treeHash, fullCmd, "", receiptEnvHash(os.Environ()))
	cached, ok := repo.lookupFullGateReceipt(fullKey)
	if !ok || cached.Outcome != gate.Passed {
		t.Fatalf("expected passing full-gate receipt after flake retry, got ok=%v outcome=%v", ok, cached.Outcome)
	}

	rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeDone)
	if rec.GateFlakes != 1 {
		t.Fatalf("telemetry GateFlakes = %d, want 1", rec.GateFlakes)
	}
}

// TestCheckingModifiedCandidateGateFlakeRetriesOnce verifies that a transient
// failure on a candidate version of a modified gate is retried once in the same
// clean checkout and increments flake telemetry.
func TestCheckingModifiedCandidateGateFlakeRetriesOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")

	w.addGateOnTrunk("mod-gate", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt", "a.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)

	stateDir := t.TempDir()
	marker := filepath.Join(stateDir, "mod-flaked")
	dirsLog := filepath.Join(stateDir, "mod-dirs.log")
	newCmd := fmt.Sprintf(
		`pwd >> %q; if [ ! -f %q ]; then touch %q; echo "mod candidate flake"; exit 1; fi; grep -qx ok app.txt`,
		dirsLog, marker, marker,
	)
	newGateTOML := fmt.Sprintf(`
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = %q
inputs = ["app.txt", "a.txt"]
blocks = "yes"
`, newCmd)

	gatePath := gate.Dir + "/mod-gate/gate.toml"
	w.play("a", w.script([]fake.Step{
		fake.Commit(gatePath, newGateTOML),
	}, w.finish("updated gate")))
	w.add(plan{id: "a", touches: gatePath})
	w.serve()

	// Wait for MergeReady (checking passed without blaming the builder).
	w.reaches("a", lifecycle.MergeReady)
	if runs := w.runs("a"); len(runs) != 1 {
		t.Fatalf("expected 1 builder session, got %d", len(runs))
	}

	rawDirs, err := os.ReadFile(dirsLog)
	if err != nil {
		t.Fatalf("read dirs log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawDirs)), "\n")
	if len(lines) < 2 || lines[0] != lines[1] {
		t.Fatalf("expected initial + retry candidate gate runs in same checkout, got %v", lines)
	}

	repo := w.open()
	_ = findCheckLog(t, repo, "a", "gate-candidate-mod-gate.log")
	_ = findCheckLog(t, repo, "a", "gate-candidate-mod-gate-retry.log")

	if _, err := repo.Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeCancelled)
	if rec.GateFlakes != 1 {
		t.Fatalf("telemetry GateFlakes = %d, want 1", rec.GateFlakes)
	}
}

// TestCheckingDeterministicFailureStillFailsAndRunsBrokenMain verifies that
// deterministic failures (failing both initial run and retry) never silently
// pass, still emit EventGatesFailed when candidate-introduced, and still run
// broken-main attribution (EventMainBroken) when trunk also fails.
func TestCheckingDeterministicFailureStillFailsAndRunsBrokenMain(t *testing.T) {
	t.Run("candidate deterministic failure emits EventGatesFailed", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "app.txt", "ok\n")
		countFile := filepath.Join(t.TempDir(), "runs.log")
		cmd := fmt.Sprintf(`echo run >> %q; grep -qx ok app.txt`, countFile)
		w.addGateOnTrunk("det-gate", fmt.Sprintf(`
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = %q
inputs = ["app.txt"]
blocks = "yes"
`, cmd), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
		w.play("a",
			w.script([]fake.Step{fake.Commit("app.txt", "broken\n")}, w.finish("bad")),
			w.script([]fake.Step{fake.Commit("app.txt", "ok\n"), fake.Commit("a.txt", "fixed\n")}, w.finish("fixed")),
		)
		w.add(plan{id: "a", touches: "app.txt, a.txt"})
		w.serve()
		w.merge("a")
		w.gone("a")

		if runs := w.runs("a"); len(runs) != 2 {
			t.Fatalf("expected 2 builder sessions (fail then fix), got %d", len(runs))
		}
		if !slices.Contains(w.rows("a"), "checking/gates_failed/retry") {
			t.Fatalf("expected EventGatesFailed row, got %v", w.rows("a"))
		}
		repo := w.open()
		rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeDone)
		if rec.GateFlakes != 0 {
			t.Fatalf("deterministic failure should not record flakes, got %d", rec.GateFlakes)
		}
	})

	t.Run("trunk deterministic failure runs broken-main attribution", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "app.txt", "broken\n")
		w.addGateOnTrunk("det-trunk", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt", "a.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-broken
+worse
`)
		w.play("a", w.builds("a"))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()

		r := w.reaches("a", lifecycle.Blocked)
		if r.BlockedBy != lifecycle.EventMainBroken {
			t.Fatalf("BlockedBy = %q, want main_broken (reason: %s)", r.BlockedBy, r.Reason)
		}
		if runs := w.runs("a"); len(runs) != 1 {
			t.Fatalf("builder should not be blamed on broken main, got %d sessions", len(runs))
		}
	})
}

// TestCheckingCouldNotRunNotRetriedAndRetryCouldNotRunKeepsFailure verifies:
//  1. gate.CouldNotRun (exit 75) on initial run is NOT retried and routes to EventGateError.
//  2. gate.Failed on initial run followed by gate.CouldNotRun on retry keeps the
//     initial failure and emits EventGatesFailed (not EventGateError).
func TestCheckingCouldNotRunNotRetriedAndRetryCouldNotRunKeepsFailure(t *testing.T) {
	t.Run("initial CouldNotRun is not retried", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		runsLog := filepath.Join(stateDir, "runs.log")
		// Exit 75 on first run; if it were retried in the same check it would
		// pass on run 2. Because CouldNotRun is never retried, EventGateError
		// must fire on the first check.
		cmd := fmt.Sprintf(`echo run >> %q; if [ "$(wc -l < %q)" -eq 1 ]; then exit 75; fi; exit 0`, runsLog, runsLog)
		cfg := control + fmt.Sprintf("\n[gates]\nfull = %q\n", cmd)
		w := newWorld(t, controlFile, cfg, "app.txt", "ok\n")

		w.play("a", w.builds("a"))
		w.add(plan{id: "a", touches: "a.txt"})
		w.serve()
		w.merge("a")
		w.gone("a")

		if !slices.Contains(w.rows("a"), "checking/gate_error/first") {
			t.Fatalf("expected EventGateError row when initial run returned CouldNotRun, got %v", w.rows("a"))
		}
		repo := w.open()
		rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeDone)
		if rec.GateFlakes != 0 {
			t.Fatalf("CouldNotRun should not increment GateFlakes, got %d", rec.GateFlakes)
		}
	})

	t.Run("retry CouldNotRun keeps initial failure", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		marker := filepath.Join(stateDir, "ran-once")
		// Run 1: exit 1 (gate.Failed) when app.txt != ok.
		// Run 2 (retry): exit 75 (gate.CouldNotRun).
		// Must keep initial gate.Failed and emit EventGatesFailed, not EventGateError.
		cmd := fmt.Sprintf(
			`if grep -qx ok app.txt; then exit 0; fi; if [ ! -f %q ]; then touch %q; exit 1; fi; exit 75`,
			marker, marker,
		)
		cfg := control + fmt.Sprintf("\n[gates]\nfull = %q\n", cmd)
		w := newWorld(t, controlFile, cfg, "app.txt", "ok\n")

		w.play("a",
			w.script([]fake.Step{fake.Commit("app.txt", "bad\n")}, w.finish("bad")),
			w.script([]fake.Step{fake.Commit("app.txt", "ok\n"), fake.Commit("a.txt", "fixed\n")}, w.finish("fixed")),
		)
		w.add(plan{id: "a", touches: "app.txt, a.txt"})
		w.serve()
		w.merge("a")
		w.gone("a")

		rows := w.rows("a")
		if !slices.Contains(rows, "checking/gates_failed/retry") {
			t.Fatalf("expected EventGatesFailed when retry returned CouldNotRun, got rows=%v", rows)
		}
		if slices.Contains(rows, "checking/gate_error/first") {
			t.Fatalf("expected no EventGateError when initial failure kept, got rows=%v", rows)
		}
	})
}

// TestCheckingMilestoneCheckNeverRetried verifies that [[accept]] MilestoneCheck
// entries are never retried on failure, even if a second run would pass.
func TestCheckingMilestoneCheckNeverRetried(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")

	marker := filepath.Join(t.TempDir(), "milestone-ran")
	taskDir := filepath.Join(t.TempDir(), "ms-task")
	write(t, filepath.Join(taskDir, "task.toml"), `title = "Milestone no-retry"
touches = ["feature.txt"]
[[accept]]
rule = "feature delivered"
check = "\"$SPINDLE_CHECKS/check.sh\""
deliverable = true
`)
	write(t, filepath.Join(taskDir, "spec.md"), "# Spec\n\n## Decisions\n\n- Default.\n")
	// Fails on trunk (no feature.txt). On candidate: fails on first run, passes on second run.
	writeExec(t, filepath.Join(taskDir, "checks/check.sh"), fmt.Sprintf(`#!/bin/sh
test -f feature.txt || exit 1
if [ ! -f %q ]; then
	touch %q
	exit 1
fi
exit 0
`, marker, marker))
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{taskDir}}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	rep := "summary = \"done\"\ninterface = \"feature.txt\"\nnot_done = \"None\"\n\n[[evidence]]\nrule = \"feature delivered\"\nproof = \"checked\"\n"
	finishSteps := []fake.Step{
		fake.Write(reportFile, rep),
		fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
		w.hookStop(),
	}
	w.play("ms-task",
		w.script([]fake.Step{fake.Commit("feature.txt", "v1\n")}, finishSteps),
		w.script([]fake.Step{fake.Commit("feature.txt", "v2\n")}, finishSteps),
	)
	w.serve()
	w.merge("ms-task")
	w.gone("ms-task")

	if runs := w.runs("ms-task"); len(runs) != 2 {
		t.Fatalf("MilestoneCheck must not be retried automatically: expected 2 builder sessions, got %d", len(runs))
	}
	repo := w.open()
	rec := waitTelemetryRecord(t, repo, "ms-task", telemetry.OutcomeDone)
	if rec.GateFlakes != 0 {
		t.Fatalf("MilestoneCheck failure must not increment GateFlakes, got %d", rec.GateFlakes)
	}
}

// TestCheckingFlakeRetryDisabledViaEnv verifies that SPINDLE_GATE_FLAKE_RETRIES=0
// disables automatic 1x flake retries.
func TestCheckingFlakeRetryDisabledViaEnv(t *testing.T) {
	t.Setenv("SPINDLE_GATE_FLAKE_RETRIES", "0")

	stateDir := t.TempDir()
	marker := filepath.Join(stateDir, "flaked")
	fullCmd := fmt.Sprintf(`if [ ! -f %q ]; then touch %q; exit 1; fi; exit 0`, marker, marker)
	cfg := control + fmt.Sprintf("\n[gates]\nfull = %q\n", fullCmd)
	w := newWorld(t, controlFile, cfg, "app.txt", "ok\n")

	w.play("a",
		w.script([]fake.Step{fake.Commit("a.txt", "v1\n")}, w.finish("v1")),
		w.script([]fake.Step{fake.Commit("a.txt", "v2\n")}, w.finish("v2")),
	)
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	w.merge("a")
	w.gone("a")

	if runs := w.runs("a"); len(runs) != 2 {
		t.Fatalf("with SPINDLE_GATE_FLAKE_RETRIES=0, expected 2 builder sessions, got %d", len(runs))
	}
	repo := w.open()
	rec := waitTelemetryRecord(t, repo, "a", telemetry.OutcomeDone)
	if rec.GateFlakes != 0 {
		t.Fatalf("with retries disabled, GateFlakes = %d, want 0", rec.GateFlakes)
	}
}
