package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/trunk"
)

func (w *world) waitTrunk(what string, check func(trunk.State) bool) trunk.State {
	w.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		r := w.open()
		tr, err := r.openTrunk(context.Background())
		if err == nil {
			_ = tr.Fetch(context.Background())
			if tips, terr := tr.Tips(context.Background()); terr == nil {
				if st, rerr := tr.Read(context.Background(), tips.Trunk); rerr == nil && check(st) {
					return st
				}
			}
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("timed out waiting for trunk: %s", what)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func findUpkeepFolder(st trunk.State, kind UpkeepKind, gateName string) (task.Folder, bool) {
	want := string(kind) + ":" + gateName
	for _, f := range st.Folders {
		if meta, ok := parseUpkeepSpec(f); ok && meta.triggerKey() == want {
			return f, true
		}
	}
	return task.Folder{}, false
}

// TestPR8PackClosedInServeZeroConflict verifies that serve automatically packs
// docs/spindle/closed/<id>.tsv into docs/spindle/closed.tsv in one commit once
// Limits.PackClosedThreshold is reached, causing ZERO conflict with an already
// open candidate, and preserving closed/<id>.tsv precedence over closed.tsv.
func TestPR8PackClosedInServeZeroConflict(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.PackClosedThreshold = 5
	w.save()

	// Seed 4 closed files first (below threshold 5) + open task "feat".
	date := time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)
	blob := strings.Repeat("b", 40)
	closedLine := func(id string, out task.Outcome) string {
		line, err := (task.Closing{
			Date: date, ID: id, Outcome: out,
			TaskBlob: blob, SpecBlob: blob, Title: "Closed " + id,
		}).Line()
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	var files []string
	for i := range 4 {
		id := fmt.Sprintf("old-%02d", i)
		files = append(files, task.ClosedFile{ID: id}.Path(), closedLine(id, task.Done))
	}
	w.push(files...)

	w.play("feat", w.builds("feat"))
	w.add(plan{id: "feat"})
	w.serve()
	// Wait for "feat" to publish its candidate BEFORE packing triggers.
	w.openPull("feat")

	// Push a 5th closed file to cross PackClosedThreshold = 5 while "feat" PR is open.
	w.push(task.ClosedFile{ID: "old-04"}.Path(), closedLine("old-04", task.Done))

	// serve must pack all 5 files into docs/spindle/closed.tsv automatically.
	packedState := w.waitTrunk("5 closed files packed into closed.tsv", func(st trunk.State) bool {
		return len(st.UnpackedClosed) == 0 && len(st.Closed) == 5 && len(st.PackedClosed) > 0
	})
	if len(packedState.Closed) != 5 {
		t.Fatalf("Closed after pack = %d, want 5", len(packedState.Closed))
	}

	// Merge the pre-pack "feat" PR onto the post-pack trunk: must merge with ZERO conflict!
	w.merge("feat")
	w.gone("feat")

	finalState := w.waitTrunk("feat closed beside closed.tsv", func(st trunk.State) bool {
		return len(st.Closed) == 6 && len(st.UnpackedClosed) == 1 && st.UnpackedClosed[0].ID == "feat"
	})
	if len(finalState.PackedClosed) == 0 {
		t.Fatal("docs/spindle/closed.tsv lost after merging open candidate")
	}

	// Verify closed/<id>.tsv takes precedence over an older line in closed.tsv.
	w.push(task.ClosedFile{ID: "old-00"}.Path(), closedLine("old-00", task.Cancelled))
	overState := w.waitTrunk("closed/old-00.tsv overrides packed line", func(st trunk.State) bool {
		for _, f := range st.Closed {
			if f.ID == "old-00" {
				lines, err := f.Closings()
				return err == nil && len(lines) == 2 && lines[1].Outcome == task.Cancelled
			}
		}
		return false
	})
	if len(overState.Closed) != 6 {
		t.Fatalf("expected 6 closed tasks, got %d", len(overState.Closed))
	}
}

// TestPR8UpkeepBrokenTrunkCreateDedupSecondAndAutoCancel covers the full PR 8
// upkeep lifecycle for a broken blocking gate on trunk:
//  1. auto-creation of valid upkeep-<gate>-<short7> task on trunk,
//  2. trunk-repair highest priority and never-held behavior in Graph.Views,
//  3. deduplication (at most one open task per trigger),
//  4. opening a second task after the first closes if the problem persists on a newer commit,
//  5. auto-cancellation when the trigger disappears on trunk.
func TestPR8UpkeepBrokenTrunkCreateDedupSecondAndAutoCancel(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "broken\n")
	w.addGateOnTrunk("must-ok", `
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
	// Script upkeep sessions to stay busy via Ask so they don't exit/fail while
	// we inspect dedup and cancellation.
	w.fake.Play(fake.Rule{Prompt: "Repair broken gate must-ok", Scripts: []fake.Script{
		w.script([]fake.Step{fake.Ask("waiting on trunk repair")}),
	}})
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	stop := w.serve()

	// Task a hits main_broken -> serve opens upkeep-must-ok-<short7> on trunk.
	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventMainBroken {
		t.Fatalf("a BlockedBy = %q, want main_broken", r.BlockedBy)
	}
	st1 := w.waitTrunk("first upkeep task opened for must-ok", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "must-ok")
		return ok
	})
	firstFolder, _ := findUpkeepFolder(st1, UpkeepTrunkBroken, "must-ok")
	firstID := firstFolder.ID()
	if !strings.HasPrefix(firstID, "upkeep-must-ok-") {
		t.Fatalf("first upkeep ID = %q, want prefix upkeep-must-ok-", firstID)
	}
	tk, probs := task.Parse(firstFolder)
	if len(probs) != 0 {
		t.Fatalf("upkeep task %s invalid: %v", firstID, probs)
	}
	if !tk.TrunkRepair {
		t.Fatalf("expected TrunkRepair=true on %s", firstID)
	}

	// Verify trunk-repair priority: even beside a running sweep ("**"), the
	// upkeep task sorts first and is Ready (never Held).
	g := task.NewGraph(append(st1.Folders,
		task.Folder{
			Dir:     "docs/spindle/tasks/sweep",
			TOML:    []byte("title = \"Sweep\"\ntouches = [\"**\"]\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n"),
			HasSpec: true,
			Spec:    []byte("# Sweep\n"),
		},
	), st1.Closed)
	views := g.Views(task.Live{Running: []task.Running{{ID: "sweep"}}})
	if len(views) == 0 || views[0].ID != firstID || views[0].View != task.Ready {
		t.Fatalf("views[0] = %+v, want %s Ready (trunk-repair goes first and never held)", views[0], firstID)
	}

	// Deduplication: re-recording the same trigger while firstID is open must NOT
	// create a second open upkeep task for must-ok.
	w.open().recordUpkeepTrigger(upkeepTrigger{
		Kind: UpkeepTrunkBroken, Gate: "must-ok", Commit: st1.Commit, Detail: "duplicate trigger",
	})
	time.Sleep(250 * time.Millisecond)
	stDedup := w.waitTrunk("still one open upkeep task", func(st trunk.State) bool {
		return true
	})
	openCount := 0
	for _, f := range stDedup.Folders {
		if meta, ok := parseUpkeepSpec(f); ok && meta.triggerKey() == "trunk-broken:must-ok" {
			openCount++
		}
	}
	if openCount != 1 {
		t.Fatalf("open upkeep tasks for must-ok = %d, want 1", openCount)
	}

	// Close the first upkeep task (advancing trunk to a newer commit where
	// app.txt is STILL broken) and re-trigger: serve MUST open a second upkeep
	// task with a new short commit suffix!
	stop()
	if _, err := w.open().Cancel(context.Background(), firstID); err != nil {
		t.Fatalf("cancel first upkeep task %s: %v", firstID, err)
	}
	stAfterClose := w.waitTrunk("first upkeep task closed", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "must-ok")
		return !ok
	})
	w.open().recordUpkeepTrigger(upkeepTrigger{
		Kind: UpkeepTrunkBroken, Gate: "must-ok", Commit: stAfterClose.Commit, Detail: "still broken after close",
	})
	w.serve()

	st2 := w.waitTrunk("second upkeep task opened after first closed", func(st trunk.State) bool {
		f, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "must-ok")
		return ok && f.ID() != firstID
	})
	secondFolder, _ := findUpkeepFolder(st2, UpkeepTrunkBroken, "must-ok")
	secondID := secondFolder.ID()
	if secondID == firstID {
		t.Fatalf("second upkeep task reused ID %s", firstID)
	}

	// Now fix trunk so must-ok turns green: serve MUST auto-cancel secondID!
	w.push("app.txt", "ok\n")
	w.waitTrunk("second upkeep task auto-cancelled when trunk fixed", func(st trunk.State) bool {
		if _, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "must-ok"); ok {
			return false
		}
		return closedOutcome(st, secondID) == task.Cancelled
	})
}

// TestPR8UpkeepProofFailedAndAutoCancel verifies that a failed blocking gate
// proof opens an upkeep task and auto-cancels it when the proof recovers.
func TestPR8UpkeepProofFailedAndAutoCancel(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	w.addGateOnTrunk("weak-gate", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "true"
inputs = ["app.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.fake.Play(fake.Rule{Prompt: "Repair proof for gate weak-gate", Scripts: []fake.Script{
		w.script([]fake.Step{fake.Ask("waiting on proof repair")}),
	}})

	// Prove weak-gate: fails because cmd="true" doesn't catch the plant.
	proof, err := w.open().GateProve(context.Background(), "weak-gate")
	if err != nil {
		t.Fatalf("GateProve: %v", err)
	}
	if proof.Proven() {
		t.Fatal("expected weak-gate proof to fail")
	}

	w.serve()
	st := w.waitTrunk("proof-failed upkeep opened", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepProofFailed, "weak-gate")
		return ok
	})
	upkeepFolder, _ := findUpkeepFolder(st, UpkeepProofFailed, "weak-gate")
	upkeepID := upkeepFolder.ID()
	if !strings.HasPrefix(upkeepID, "upkeep-proof-weak-gate-") {
		t.Fatalf("upkeep ID = %q, want prefix upkeep-proof-weak-gate-", upkeepID)
	}

	// Fix weak-gate's cmd on trunk so its proof passes -> serve auto-cancels upkeepID!
	w.push("docs/spindle/gates/weak-gate/gate.toml", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "yes"
`)
	w.waitTrunk("proof-failed upkeep auto-cancelled when proof recovers", func(st trunk.State) bool {
		if _, ok := findUpkeepFolder(st, UpkeepProofFailed, "weak-gate"); ok {
			return false
		}
		return closedOutcome(st, upkeepID) == task.Cancelled
	})
}

// TestPR8UpkeepFlakyGateAndAutoCancel verifies that a gate both passing and
// failing for the same result key opens a flaky upkeep task and auto-cancels it
// when the gate definition changes on trunk.
func TestPR8UpkeepFlakyGateAndAutoCancel(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	w.addGateOnTrunk("flaky-lint", `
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
-ok
+bad
`)
	w.fake.Play(fake.Rule{Prompt: "Fix flaky gate flaky-lint", Scripts: []fake.Script{
		w.script([]fake.Step{fake.Ask("investigating flakiness")}),
	}})

	repo := w.open()
	tip := w.git("rev-parse", "origin/main")
	g := gate.Gate{Name: "flaky-lint", Blocks: gate.Yes}
	if repo.RecordGateOutcome(g, "same-result-key-123", gate.Passed, tip) {
		t.Fatal("single pass should not be flaky")
	}
	if !repo.RecordGateOutcome(g, "same-result-key-123", gate.Failed, tip) {
		t.Fatal("same result key pass + fail must be detected as flaky")
	}

	w.serve()
	st := w.waitTrunk("flaky upkeep opened", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepFlakyGate, "flaky-lint")
		return ok
	})
	upkeepFolder, _ := findUpkeepFolder(st, UpkeepFlakyGate, "flaky-lint")
	upkeepID := upkeepFolder.ID()
	if !strings.HasPrefix(upkeepID, "upkeep-flaky-flaky-lint-") {
		t.Fatalf("upkeep ID = %q, want prefix upkeep-flaky-flaky-lint-", upkeepID)
	}

	// Modify flaky-lint on trunk -> flaky trigger disappears -> auto-cancel!
	w.push("docs/spindle/gates/flaky-lint/gate.toml", `
rule   = "app.txt must say ok deterministically"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "yes"
`)
	w.waitTrunk("flaky upkeep auto-cancelled when gate updated on trunk", func(st trunk.State) bool {
		if _, ok := findUpkeepFolder(st, UpkeepFlakyGate, "flaky-lint"); ok {
			return false
		}
		return closedOutcome(st, upkeepID) == task.Cancelled
	})
}

// TestPR8DailyFullGateCheckOpensUpkeep verifies that serve's periodic daily
// full-gate trunk check detects a broken blocking gate on trunk even when no
// task candidate runs, and opens a trunk-repair upkeep task.
func TestPR8DailyFullGateCheckOpensUpkeep(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "broken\n")
	w.Limits.DailyGateCheck = time.Hour
	w.save()
	w.addGateOnTrunk("daily-lint", `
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
+bad
`)
	w.fake.Play(fake.Rule{Prompt: "Repair broken gate daily-lint", Scripts: []fake.Script{
		w.script([]fake.Step{fake.Ask("repairing trunk")}),
	}})
	w.serve()
	w.until("serve started", func() bool {
		serving, err := w.open().Serving()
		return err == nil && serving
	})
	// Advance virtual clock past DailyGateCheck (1h) so the daily trunk check runs.
	w.later(2 * time.Hour)

	st := w.waitTrunk("daily full-gate check opened upkeep task", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "daily-lint")
		return ok
	})
	f, _ := findUpkeepFolder(st, UpkeepTrunkBroken, "daily-lint")
	if !strings.HasPrefix(f.ID(), "upkeep-daily-lint-") {
		t.Fatalf("daily upkeep ID = %q, want prefix upkeep-daily-lint-", f.ID())
	}
}

// TestPR8TelemetryEmittedOnLifecycleAndRenderedInStatus verifies that real task
// lifecycle transitions (done, blocked, cancelled) emit validated behavioral
// telemetry records into <storeDir>/telemetry.jsonl and surface cleanly in
// spindle status (taskstatus.Overview).
func TestPR8TelemetryEmittedOnLifecycleAndRenderedInStatus(t *testing.T) {
	t.Parallel()
	revHarness := fake.Start(t, testLimit)
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"

[review]
cross_vendor = "prefer"

[profiles.big]
harness = "fake"
vendor  = "vendor-a"

[profiles.rev]
harness = "fake-rev"
vendor  = "vendor-b"
`, "app.txt", "ok\n")
	w.extraHarnesses = map[string]session.Harness{"fake-rev": revHarness.Harness()}
	w.ExtraHarnesses = map[string]string{"fake-rev": revHarness.Address()}
	w.save()

	w.addGateOnTrunk("must-ok", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt", "done.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)

	// 1. Task "done-task" completes build -> gate -> cross-vendor review -> auto-land.
	w.play("done-task", w.script([]fake.Step{fake.Commit("done.txt", "line1\nline2\nline3\n")}, w.finish("done")))
	revHarness.Play(fake.Rule{
		Prompt: `read-only end reviewer for task "done-task"`,
		Scripts: []fake.Script{
			w.reviewScript(reviewTOML("pass", "full", []string{"done.txt"}, nil, nil)),
		},
	})
	// 2. Task "block-task" blocks with a question.
	w.play("block-task", w.script(nil, w.block("need product decision")))
	// 3. Task "cancel-task" starts and is cancelled on trunk.
	w.play("cancel-task", w.held(commit("cancel.txt")))

	w.add(
		plan{id: "done-task", touches: "done.txt"},
		plan{id: "block-task", touches: "block.txt"},
		plan{id: "cancel-task", touches: "cancel.txt"},
	)
	w.serve()

	w.landed("done-task")
	w.reaches("block-task", lifecycle.Blocked)
	w.reaches("cancel-task", lifecycle.Building)
	if _, err := w.open().Cancel(context.Background(), "cancel-task"); err != nil {
		t.Fatalf("cancel cancel-task: %v", err)
	}
	w.gone("cancel-task")

	// Read telemetry.jsonl and verify all 3 outcomes were emitted cleanly.
	repo := w.open()
	deadline := time.Now().Add(10 * time.Second)
	var readRes telemetry.ReadResult
	for {
		var err error
		readRes, err = telemetry.Open(repo.dir).ReadAll()
		if err != nil {
			t.Fatalf("ReadAll telemetry: %v", err)
		}
		seen := map[telemetry.Outcome]bool{}
		for _, rec := range readRes.Records {
			seen[rec.Outcome] = true
		}
		if seen[telemetry.OutcomeDone] && seen[telemetry.OutcomeBlocked] && seen[telemetry.OutcomeCancelled] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing expected telemetry outcomes; got records: %+v", readRes.Records)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if readRes.CorruptLines != 0 {
		t.Fatalf("CorruptLines = %d, want 0", readRes.CorruptLines)
	}

	var doneRec telemetry.Record
	foundDone := false
	for _, rec := range readRes.Records {
		if rec.TaskID == "done-task" && rec.Outcome == telemetry.OutcomeDone {
			doneRec = rec
			foundDone = true
		}
	}
	if !foundDone {
		t.Fatalf("done-task telemetry record missing from %+v", readRes.Records)
	}
	if doneRec.DiffAdded < 3 {
		t.Errorf("doneRec.DiffAdded = %d, want >= 3", doneRec.DiffAdded)
	}
	if doneRec.ReviewFirstPass == nil || !*doneRec.ReviewFirstPass {
		t.Errorf("doneRec.ReviewFirstPass = %v, want true", doneRec.ReviewFirstPass)
	}
	if !doneRec.ReviewCrossVendor {
		t.Errorf("doneRec.ReviewCrossVendor = false, want true")
	}
	if doneRec.ReviewCoverage == nil || *doneRec.ReviewCoverage != 1.0 {
		t.Errorf("doneRec.ReviewCoverage = %v, want 1.0", doneRec.ReviewCoverage)
	}
	if doneRec.ReviewShards != 1 || doneRec.ReviewRounds != 1 {
		t.Errorf("doneRec review shards/rounds = %d/%d, want 1/1", doneRec.ReviewShards, doneRec.ReviewRounds)
	}
	if doneRec.GateRuns < 1 || doneRec.BlockingChecks < 1 {
		t.Errorf("doneRec gate_runs=%d blocking_checks=%d, want >= 1", doneRec.GateRuns, doneRec.BlockingChecks)
	}
	if doneRec.Profile != "big" || doneRec.Harness != "fake" || doneRec.Vendor != "vendor-a" {
		t.Errorf("doneRec identity = (%q, %q, %q), want (big, fake, vendor-a)", doneRec.Profile, doneRec.Harness, doneRec.Vendor)
	}

	// Verify spindle status renders the rolling behavioral telemetry summary
	// alongside Bayesian-blended priors wired through Board().
	board, err := repo.Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	if board.BlendedTelemetry == nil || !board.BlendedTelemetry.Overall.HasPrior {
		t.Fatalf("Board().BlendedTelemetry missing priors: %+v", board.BlendedTelemetry)
	}
	overview := taskstatus.Overview(board.Input)
	for _, want := range []string{
		"Telemetry (",
		"overall:",
		"Groups:",
		"big / fake / vendor-a",
		"blended:",
	} {
		if !strings.Contains(overview, want) {
			t.Errorf("status Overview missing telemetry %q:\n%s", want, overview)
		}
	}
}

// TestPR8PruneRawRecords90DaysInServe verifies that serve automatically runs
// 90-day raw-record pruning on <storeDir>/records/, deleting expired raw record
// directories while retaining recent ones.
func TestPR8PruneRawRecords90DaysInServe(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.PruneRecordsEvery = 50 * time.Millisecond
	w.save()

	repo := w.open()
	oldDir := filepath.Join(repo.dir, "records", "ancient-task", "1")
	recentDir := filepath.Join(repo.dir, "records", "recent-task", "1")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(recentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(oldDir, "gate.log")
	recentFile := filepath.Join(recentDir, "gate.log")
	if err := os.WriteFile(oldFile, []byte("old output\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recentFile, []byte("recent output\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-95 * 24 * time.Hour)
	if err := os.Chtimes(oldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	w.serve()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(oldDir); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expired raw record dir %s was not pruned by serve", oldDir)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if _, err := os.Stat(recentFile); err != nil {
		t.Fatalf("recent raw record %s should have been retained: %v", recentFile, err)
	}
}

// TestPR8UpkeepIDCollisionAndOverwriteProtection verifies C1: distinct triggers
// never collide on upkeepTaskID (multi-word collapse, prefix ambiguity, long
// names), and createUpkeepTask never overwrites an unrelated open task folder.
func TestPR8UpkeepIDCollisionAndOverwriteProtection(t *testing.T) {
	t.Parallel()
	const commit = "abcdef1234567890abcdef1234567890abcdef12"

	pairs := [][2]struct {
		kind UpkeepKind
		gate string
	}{
		{
			{UpkeepTrunkBroken, "a-b-c-d"},
			{UpkeepTrunkBroken, "a-b-cd"},
		},
		{
			{UpkeepTrunkBroken, "proof-lint"},
			{UpkeepProofFailed, "lint"},
		},
		{
			{UpkeepTrunkBroken, "flaky-lint"},
			{UpkeepFlakyGate, "lint"},
		},
		{
			{UpkeepTrunkBroken, "very-long-gate-name-with-identical-prefix-part-one-alpha"},
			{UpkeepTrunkBroken, "very-long-gate-name-with-identical-prefix-part-one-bravo"},
		},
	}
	for _, pair := range pairs {
		idA := upkeepTaskID(pair[0].kind, pair[0].gate, commit)
		idB := upkeepTaskID(pair[1].kind, pair[1].gate, commit)
		if idA == idB {
			t.Errorf("upkeepTaskID collision: (%s,%q) and (%s,%q) both produced %q",
				pair[0].kind, pair[0].gate, pair[1].kind, pair[1].gate, idA)
		}
		for _, id := range []string{idA, idB} {
			draft := buildUpkeepDraftWithID(id, upkeepTrigger{Kind: pair[0].kind, Gate: pair[0].gate, Commit: commit}, nil, commit)
			if _, probs := task.Parse(draft.Folder()); len(probs) > 0 {
				t.Errorf("upkeep draft %q failed task.Parse: %v", id, probs)
			}
		}
	}

	// Verify upkeepTaskIDWithSalt disambiguates colliding open IDs into valid task folders.
	w := newWorld(t, "app.txt", "broken\n")
	w.addGateOnTrunk("lint", `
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
+worse
`)
	r := w.open()
	tr, err := r.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseID := upkeepTaskID(UpkeepTrunkBroken, "lint", v.Commit)
	saltedID := upkeepTaskIDWithSalt(UpkeepTrunkBroken, "lint", v.Commit, "open-1")
	if baseID == saltedID {
		t.Fatalf("salted ID did not disambiguate: %q", baseID)
	}
	if _, probs := task.Parse(buildUpkeepDraftWithID(saltedID, upkeepTrigger{Kind: UpkeepTrunkBroken, Gate: "lint", Commit: v.Commit}, v.gates, v.Commit).Folder()); len(probs) > 0 {
		t.Fatalf("salted upkeep draft invalid: %v", probs)
	}
}

// TestPR8StaleClearedIgnoredAndVerifiedPruned verifies I4 (lagging clear from
// an ancestor commit does not cancel a newer upkeep task) and M2 (stale
// Verified entries for closed upkeep tasks are pruned).
func TestPR8StaleClearedIgnoredAndVerifiedPruned(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "broken\n")
	c0 := w.git("rev-parse", "origin/main")
	w.addGateOnTrunk("must-ok", `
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
+worse
`)
	c1 := w.git("rev-parse", "origin/main")
	repo := w.open()
	// Record trigger on c1 and a stale clear from ancestor commit c0.
	repo.recordUpkeepTrigger(upkeepTrigger{Kind: UpkeepTrunkBroken, Gate: "must-ok", Commit: c1, Detail: "broken at c1"})
	repo.clearUpkeepTrigger(UpkeepTrunkBroken, "must-ok", c0)

	unlock, ok := repo.lockUpkeepChecked()
	if !ok {
		t.Fatal("failed to lock upkeep state")
	}
	st := repo.loadUpkeepStateLocked()
	// Also seed a stale Verified entry for an already-closed upkeep task (M2).
	st.Verified["upkeep-stale-0000000"] = c0
	repo.saveUpkeepStateLocked(st)
	unlock()

	// Stale clear from ancestor c0 must NOT have erased the pending trigger for c1!
	if _, ok := st.Pending["trunk-broken:must-ok"]; !ok {
		t.Fatalf("stale clear at ancestor %s erased pending trigger at %s", c0, c1)
	}

	w.fake.Play(fake.Rule{Prompt: "Repair broken gate must-ok", Scripts: []fake.Script{
		w.script([]fake.Step{fake.Ask("working")}),
	}})
	w.serve()
	// Upkeep task opens on c1 and is NOT spuriously cancelled by stale Cleared=c0.
	opened := w.waitTrunk("upkeep opened despite stale ancestor clear", func(st trunk.State) bool {
		_, ok := findUpkeepFolder(st, UpkeepTrunkBroken, "must-ok")
		return ok
	})
	f, _ := findUpkeepFolder(opened, UpkeepTrunkBroken, "must-ok")
	time.Sleep(250 * time.Millisecond)
	stillOpen := w.waitTrunk("upkeep remains open", func(st trunk.State) bool { return true })
	if _, ok := findUpkeepFolder(stillOpen, UpkeepTrunkBroken, "must-ok"); !ok {
		t.Fatalf("upkeep task %s was spuriously cancelled by stale clear from ancestor %s", f.ID(), c0)
	}
	// Stale Verified entry must have been pruned during runUpkeepPass.
	unlock, ok = repo.lockUpkeepChecked()
	if !ok {
		t.Fatal("failed to lock upkeep state")
	}
	stAfter := repo.loadUpkeepStateLocked()
	unlock()
	if _, exists := stAfter.Verified["upkeep-stale-0000000"]; exists {
		t.Errorf("stale Verified entry was not pruned: %+v", stAfter.Verified)
	}
}

// TestPR8TelemetryNoDoubleCountAndCrashRecovery verifies C2, I1, and M7:
//   - stale From==State or non-advancing Step emits no duplicate record,
//   - EventMainBroken does not emit OutcomeBlocked,
//   - Blocked -> Done resets per-slice counters (zero double-counting),
//   - partial review coverage without file count reports nil (not fabricated 0.5),
//   - recoverPendingTelemetry recovers a missed record after a simulated crash.
func TestPR8TelemetryNoDoubleCountAndCrashRecovery(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	repo := w.open()
	tr, err := repo.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := repo.Now().UTC()
	repo.noteTaskStart("t1", Profile{Name: "big", Harness: "fake", Vendor: "vendor-a"}, now.Add(-10*time.Second))
	repo.noteCheckMetrics("t1", 3, 1, 2, 10, 2, 1)
	repo.noteReviewMetrics("t1", false)

	// 1. EventMainBroken must NOT emit OutcomeBlocked.
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Checking, 1, lifecycle.Record{
		Task: "t1", State: lifecycle.Blocked, Step: 2, Attempt: 1, Harness: "fake", BlockedBy: lifecycle.EventMainBroken,
	})
	if res, err := telemetry.Open(repo.dir).ReadAll(); err != nil || len(res.Records) != 0 {
		t.Fatalf("EventMainBroken emitted telemetry: %+v, err=%v", res.Records, err)
	}

	// 2. Real Blocked emits slice #1 with GateRuns=3, LocalMisses=1, ReviewRounds=1.
	revAt := now.Add(-2 * time.Second)
	blockedRec := lifecycle.Record{
		Task: "t1", State: lifecycle.Blocked, Step: 3, Attempt: 1, Harness: "fake", BlockedBy: lifecycle.EventBlock,
		Review: &lifecycle.ReviewState{
			Key: "k1", Passed: false, SameVendor: false, Shards: 1, At: revAt,
			Report: task.Review{Verdict: task.Fail, Coverage: task.CoveragePartial},
		},
	}
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Building, 2, blockedRec)
	// Duplicate call for same step/state (C2 race guard) must be a no-op!
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Building, 2, blockedRec)
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Blocked, 3, blockedRec)

	// R1: Internal steps while staying in Blocked (Step 3 -> 4 -> 5, e.g.
	// Begin{Stop}, Withdraw retries, spec_changed) must emit 0 extra records.
	srv := &server{Repo: repo, ctx: context.Background(), trunk: tr, view: v}
	blockedStep4 := blockedRec
	blockedStep4.Step = 4
	blockedStep5 := blockedRec
	blockedStep5.Step = 5
	srv.recoverPendingTelemetry([]lifecycle.Record{blockedStep4})
	srv.recoverPendingTelemetry([]lifecycle.Record{blockedStep5})
	if resMid, err := telemetry.Open(repo.dir).ReadAll(); err != nil || len(resMid.Records) != 1 {
		t.Fatalf("internal Blocked steps emitted duplicate records: count=%d err=%v", len(resMid.Records), err)
	}

	// R1: Leaving Blocked -> Starting (simulating out-of-process CLI reply via
	// recoverPendingTelemetry) clears EmittedState so re-entering Blocked emits
	// a new OutcomeBlocked slice.
	repliedRec := blockedStep5
	repliedRec.State, repliedRec.Step, repliedRec.BlockedBy = lifecycle.Starting, 6, ""
	srv.recoverPendingTelemetry([]lifecycle.Record{repliedRec})
	reblockedRec := repliedRec
	reblockedRec.State, reblockedRec.Step, reblockedRec.Attempt, reblockedRec.BlockedBy = lifecycle.Blocked, 7, 2, lifecycle.EventBlock
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Building, 6, reblockedRec)
	if resReblock, err := telemetry.Open(repo.dir).ReadAll(); err != nil || len(resReblock.Records) != 2 {
		t.Fatalf("re-entering Blocked after leaving Blocked did not emit record: count=%d err=%v", len(resReblock.Records), err)
	}
	// Leaving Blocked via in-process transition clears EmittedState cleanly too.
	resumedRec := reblockedRec
	resumedRec.State, resumedRec.Step, resumedRec.BlockedBy = lifecycle.Starting, 8, ""
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Blocked, 7, resumedRec)

	// 3. Task resumes, runs 1 gate, and lands (Done) without double-counting slice #1!
	repo.noteCheckMetrics("t1", 1, 0, 2, 15, 2, 1)
	doneRec := resumedRec
	doneRec.State, doneRec.Step, doneRec.Attempt, doneRec.BlockedBy = lifecycle.Done, 9, 3, ""
	repo.emitTelemetryIfTerminal(context.Background(), tr, v, nil, lifecycle.Merging, 8, doneRec)

	res, err := telemetry.Open(repo.dir).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 3 {
		t.Fatalf("expected exactly 3 telemetry records (blocked1 + blocked2 + done), got %d: %+v", len(res.Records), res.Records)
	}
	bSlice, bSlice2, dSlice := res.Records[0], res.Records[1], res.Records[2]
	if bSlice.Outcome != telemetry.OutcomeBlocked || bSlice.GateRuns != 3 || bSlice.LocalMisses != 1 {
		t.Errorf("blocked slice #1 = %+v, want gate_runs=3 local_misses=1", bSlice)
	}
	if bSlice2.Outcome != telemetry.OutcomeBlocked || bSlice2.GateRuns != 0 || bSlice2.LocalMisses != 0 {
		t.Errorf("blocked slice #2 = %+v, want gate_runs=0 local_misses=0", bSlice2)
	}
	if dSlice.Outcome != telemetry.OutcomeDone || dSlice.GateRuns != 1 || dSlice.LocalMisses != 0 {
		t.Errorf("done slice double-counted previous slice: %+v, want gate_runs=1 local_misses=0", dSlice)
	}
	// Same Review.At was already counted in blocked slice, so done slice must not double-count ReviewFirstPass.
	if dSlice.ReviewFirstPass != nil {
		t.Errorf("done slice double-counted previously emitted review: %+v", dSlice)
	}
	// M7: Partial coverage with 0 diffFiles returns nil (never fabricated 0.5).
	if cov, ok := reviewCoverageFraction(task.Review{Coverage: task.CoveragePartial}, 0); ok || cov != 0 {
		t.Errorf("reviewCoverageFraction(partial, 0) = (%v, %t), want (0, false)", cov, ok)
	}

	// 4. Crash recovery: simulate crash where store has terminal record & metrics/<id>.json
	// exists with EmittedState == "". recoverPendingTelemetry must emit it once and remove metrics file.
	repo.noteTaskStart("crashed", Profile{Name: "big", Harness: "fake", Vendor: "vendor-a"}, now.Add(-5*time.Second))
	crashedRec := lifecycle.Record{Task: "crashed", State: lifecycle.Done, Step: 5, Attempt: 1, Harness: "fake"}
	srv.recoverPendingTelemetry([]lifecycle.Record{crashedRec})
	// Calling recoverPendingTelemetry again must not duplicate.
	srv.recoverPendingTelemetry([]lifecycle.Record{crashedRec})

	res2, err := telemetry.Open(repo.dir).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	crashedCount := 0
	for _, r := range res2.Records {
		if r.TaskID == "crashed" && r.Outcome == telemetry.OutcomeDone {
			crashedCount++
		}
	}
	if crashedCount != 1 {
		t.Fatalf("expected 1 crash-recovered telemetry record, got %d", crashedCount)
	}
}

// TestPR8DailyCheckRestartPersistenceProposedNoUpkeepAndVersionedFlaky verifies
// I2 (persisted LastDailyCheck honored across restarts) and I7 (non-blocking
// proposed gates never open upkeep tasks; versioned gates detect flakiness).
func TestPR8DailyCheckRestartPersistenceProposedNoUpkeepAndVersionedFlaky(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	w.addGateOnTrunk("prop-weak", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "true"
inputs = ["app.txt"]
blocks = "proposed"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.addGateOnTrunk("ver-gate", `
rule     = "app.txt must say ok"
source   = "test"
owner    = "team"
cmd      = "grep -qx ok app.txt"
versions = "echo v1"
inputs   = ["app.txt"]
blocks   = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)

	repo := w.open()
	// I7: GateProve on a proposed gate must NOT record a proof-failed upkeep trigger.
	proof, err := repo.GateProve(context.Background(), "prop-weak")
	if err != nil {
		t.Fatalf("GateProve(prop-weak): %v", err)
	}
	if proof.Proven() {
		t.Fatal("expected prop-weak proof to fail")
	}
	unlock, ok := repo.lockUpkeepChecked()
	if !ok {
		t.Fatal("failed to lock upkeep state")
	}
	st := repo.loadUpkeepStateLocked()
	unlock()
	if _, has := st.Pending["proof-failed:prop-weak"]; has {
		t.Fatalf("proposed gate opened proof-failed upkeep trigger: %+v", st.Pending)
	}

	// I7: Versioned gate computes a non-empty ResultKey and detects flakiness.
	tr, err := repo.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	var verGate gate.Gate
	for _, g := range v.gates {
		if g.Name == "ver-gate" {
			verGate = g
		}
	}
	rk := computeGateResultKey(context.Background(), repo.gateRunner(), gate.Checkout{Dir: repo.main, Commit: v.Commit}, verGate, v.gateEntries, "", filepath.Join(t.TempDir(), "ver.log"))
	if rk == "" {
		t.Fatal("computeGateResultKey returned empty key for versioned gate")
	}
	if repo.RecordGateOutcome(verGate, rk, gate.Passed, v.Commit) {
		t.Fatal("single pass should not be flaky")
	}
	if !repo.RecordGateOutcome(verGate, rk, gate.Failed, v.Commit) {
		t.Fatal("versioned gate pass + fail for same key must detect flakiness")
	}

	// I2: Persisted LastDailyCheck older than DailyGateCheck must be honored
	// across a fresh server boot (not wiped by s.startedAt = r.Now()).
	oldCheck := repo.Now().Add(-25 * time.Hour)
	srv := &server{Repo: repo, view: v, startedAt: repo.Now()}
	if !srv.dailyGateCheckDue(repo.Now(), oldCheck) {
		t.Fatal("dailyGateCheckDue ignored persisted LastDailyCheck older than 24h after restart")
	}
	// Fresh repo with zero persistedLast waits DailyGateCheck from boot time.
	if srv.dailyGateCheckDue(repo.Now(), time.Time{}) {
		t.Fatal("dailyGateCheckDue fired immediately at boot with zero persistedLast")
	}
}

// TestPR8OwnsGlobAuthorizedAndClosedProblemsSurfaced verifies I3 (corrupt
// closed.tsv surfaced in Board().Faults and refused by PackClosed) and I6
// (upkeep task touching a gate's owns glob is authorized to edit owned files,
// while catch-all "**" remains refused).
func TestPR8OwnsGlobAuthorizedAndClosedProblemsSurfaced(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n", "scripts/gate/check.sh", "#!/bin/sh\nexit 0\n")
	trunkGates := []gate.Gate{{
		Name:   "custom-lint",
		Inputs: []string{"app.txt"},
		Owns:   []string{"scripts/gate/**"},
		Blocks: gate.Yes,
	}}
	// I6: Upkeep task explicitly listing the gate's owns glob is authorized.
	upkeepTask := task.Task{
		ID:      "upkeep-proof-custom-lint-1234567",
		Touches: []string{"docs/spindle/gates/custom-lint/**", "scripts/gate/**"},
	}
	if bad := unauthorizedProtected(upkeepTask, []string{"scripts/gate/check.sh"}, trunkGates); len(bad) != 0 {
		t.Errorf("upkeep task with gate owns glob was blocked from editing owned file: %+v", bad)
	}
	// Catch-all "**" must still be refused!
	sweepTask := task.Task{ID: "sweep", Touches: []string{"**"}}
	if bad := unauthorizedProtected(sweepTask, []string{"scripts/gate/check.sh"}, trunkGates); len(bad) == 0 {
		t.Errorf("catch-all sweep task was allowed to edit gate owns file")
	}

	// I3: Corrupt docs/spindle/closed.tsv must surface in Board().Faults and be
	// refused by State.PackClosed.
	w.push(task.PackedClosedPath, "corrupt-not-six-columns\n")
	w.git("fetch", "-q")
	board, err := w.open().Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	foundFault := false
	for _, f := range board.Faults {
		if strings.Contains(f, task.PackedClosedPath) {
			foundFault = true
			break
		}
	}
	if !foundFault {
		t.Errorf("Board().Faults missing corrupt closed.tsv problem: %+v", board.Faults)
	}
}
