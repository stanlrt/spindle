package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/trunk"
)

func (w *world) addRaw(id, tomlContent, specContent string) {
	w.t.Helper()
	dir := filepath.Join(w.Repo, ".spindle", "drafts", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "task.toml"), []byte(tomlContent), 0o644); err != nil {
		w.t.Fatal(err)
	}
	if specContent != "" {
		if !strings.Contains(strings.ToLower(specContent), "## decisions") {
			specContent = strings.TrimRight(specContent, "\n") + "\n\n## Decisions\n\n- Default.\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "spec.md"), []byte(specContent), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
		w.t.Fatalf("Add(%s): %v", id, err)
	}
}

func (w *world) writeAndFinish(files map[string]string, reportText string) fake.Script {
	var steps []fake.Step
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		steps = append(steps, fake.Commit(p, files[p]))
	}
	steps = append(steps,
		fake.Write(reportFile, reportText),
		fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
		w.hookStop(),
	)
	return w.script(steps)
}

func reportForRules(iface string, rules ...string) string {
	var b strings.Builder
	b.WriteString("summary = \"done\"\n")
	b.WriteString("interface = \"" + iface + "\"\n")
	b.WriteString("not_done = \"None\"\n")
	for _, r := range rules {
		b.WriteString("\n[[evidence]]\nrule = \"" + r + "\"\nproof = \"verified\"\n")
	}
	return b.String()
}

func (w *world) trunkFileExists(path string) bool {
	w.fetch()
	out := w.git("ls-tree", "--name-only", "origin/main", path)
	return strings.TrimSpace(out) != ""
}

func (w *world) trunkFileContent(path string) string {
	w.fetch()
	return w.git("show", "origin/main:"+path)
}

// TestPR9ApproveOneOfThreePartsLandsOnlyItsFilesAndStartsDependents verifies:
//   - End review skips files of a part (reviewing only non-part files).
//   - Human wait in merge_ready holds no slot and has no timeout.
//   - Approving 1 of 3 parts lands ONLY that part's files + approved closing line.
//   - serve merges trunk into the builder branch after the part lands.
//   - Landed part leaves parent's footprint and immediately starts its dependent,
//     delivering the approved part's files in Assignment.Inputs / prompt.
//   - Files of no part land with the last part when all parts are approved.
func TestPR9ApproveOneOfThreePartsLandsOnlyItsFilesAndStartsDependents(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "max_tasks = 2\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")

	parentTOML := `title = "Three parts plus core"
touches = ["parts/p1/**", "parts/p2/**", "parts/p3/**", "shared/**"]

[[accept]]
rule = "Part 1 looks right"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "Part 2 looks right"
human = "p2"
files = ["parts/p2/**"]

[[accept]]
rule = "Part 3 looks right"
human = "p3"
files = ["parts/p3/**"]
`
	depTOML := `title = "Consumer of part 1"
needs = ["design-pkg/p1"]
touches = ["parts/p1/**", "consumer/**"]

[[accept]]
rule = "Consumer works"
question = "Does consumer use part 1?"
deliverable = true
`
	w.addRaw("design-pkg", parentTOML, "# Design package\n")
	w.addRaw("use-p1", depTOML, "# Use part 1\n")

	w.play("design-pkg", w.writeAndFinish(map[string]string{
		"parts/p1/a.txt":  "part1-v1\n",
		"parts/p2/b.txt":  "part2-v1\n",
		"parts/p3/c.txt":  "part3-v1\n",
		"shared/core.txt": "core-v1\n",
	}, reportForRules("design-pkg iface", "Part 1 looks right", "Part 2 looks right", "Part 3 looks right")))

	// End reviewer for design-pkg MUST only review shared/core.txt (part files skipped!).
	w.playReviewer("design-pkg", w.reviewScript(reviewTOML("pass", "full", []string{"shared/core.txt"}, nil, nil)))

	// Dependent use-p1 writes consumer/out.txt and finishes.
	w.play("use-p1", w.writeAndFinish(map[string]string{
		"consumer/out.txt": "used p1\n",
	}, reportForRules("consumer iface", "Consumer works")))
	w.playReviewer("use-p1", w.reviewScript(reviewTOML("pass", "full", []string{"consumer/out.txt"}, map[string]string{"accept/1": "yes"}, nil)))

	w.serve()

	// Wait until design-pkg passes gates & review on shared/core.txt and waits in merge_ready.
	w.until("design-pkg in merge_ready", func() bool {
		r := w.record("design-pkg")
		return r.State == lifecycle.MergeReady && r.Review != nil && r.Review.Passed
	})

	// Verify end review covered ONLY shared/core.txt, skipping all 3 part files.
	rec := w.record("design-pkg")
	if !slices.Equal(rec.Review.Report.ReviewedFiles, []string{"shared/core.txt"}) {
		t.Fatalf("reviewer reviewed %v, want only [shared/core.txt] (part files skipped)", rec.Review.Report.ReviewedFiles)
	}
	if rec.Slot || rec.Lane {
		t.Fatalf("merge_ready human wait should hold no slot/lane: slot=%v lane=%v", rec.Slot, rec.Lane)
	}

	// Verify NO timeout ends the human-approval wait (advance clock by 48h).
	w.later(48 * time.Hour)
	time.Sleep(120 * time.Millisecond)
	if got := w.record("design-pkg").State; got != lifecycle.MergeReady {
		t.Fatalf("state after 48h wait = %s, want merge_ready (no timeout)", got)
	}

	// Verify spindle status surfaces pending human conditions and approve commands.
	board, err := w.open().Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	ov := taskstatus.Overview(board.Input)
	for _, want := range []string{"spindle task approve design-pkg/p1", "spindle task approve design-pkg/p2", "spindle task approve design-pkg/p3"} {
		if !strings.Contains(ov, want) {
			t.Errorf("status overview missing %q:\n%s", want, ov)
		}
	}

	// Approve ONLY part 1 of 3!
	w.approve("design-pkg/p1")

	// Wait for part 1 to land and design-pkg to return to merge_ready with p1 in LandedParts.
	w.until("part 1 landed on trunk", func() bool {
		r := w.record("design-pkg")
		return r.State == lifecycle.MergeReady && slices.Contains(r.LandedParts, "p1")
	})

	// Verify ONLY parts/p1/a.txt landed on trunk; p2, p3, shared/core.txt did NOT land yet.
	if !w.trunkFileExists("parts/p1/a.txt") {
		t.Fatal("parts/p1/a.txt missing on trunk after approving p1")
	}
	for _, notYet := range []string{"parts/p2/b.txt", "parts/p3/c.txt", "shared/core.txt"} {
		if w.trunkFileExists(notYet) {
			t.Errorf("%s landed prematurely when only p1 was approved", notYet)
		}
	}
	if !w.trunkFileExists("docs/spindle/tasks/design-pkg/task.toml") {
		t.Fatal("design-pkg task folder should remain open on trunk while p2 and p3 are pending")
	}
	closedText := w.trunkFileContent("docs/spindle/closed/design-pkg.tsv")
	if !strings.Contains(closedText, "\tdesign-pkg/p1\tapproved\t") {
		t.Fatalf("closing file missing design-pkg/p1 approved line:\n%s", closedText)
	}

	// Verify serve merged trunk into spindle/design-pkg.
	w.fetch()
	trunkTip := strings.TrimSpace(w.git("rev-parse", "origin/main"))
	builderTip := strings.TrimSpace(w.git("rev-parse", "refs/heads/spindle/design-pkg"))
	if _, err := w.open().git().Git(context.Background(), "merge-base", "--is-ancestor", trunkTip, builderTip); err != nil {
		t.Fatalf("trunk %s was not merged into builder branch %s: %v", trunkTip, builderTip, err)
	}

	// Dependent use-p1 MUST start immediately (even though its touches overlap parts/p1/**)
	// and receive parts/p1/a.txt in its prompt, then land while design-pkg still waits!
	w.landed("use-p1")
	depRuns := w.runs("use-p1")
	if len(depRuns) == 0 || !strings.Contains(depRuns[0].Launch.Prompt, "parts/p1/a.txt") {
		t.Fatalf("use-p1 prompt did not include approved part file parts/p1/a.txt:\n%v", depRuns)
	}

	// Approve part 2 -> lands ONLY parts/p2/b.txt.
	w.approve("design-pkg/p2")
	w.until("part 2 landed on trunk", func() bool {
		r := w.record("design-pkg")
		return r.State == lifecycle.MergeReady && slices.Contains(r.LandedParts, "p2")
	})
	if !w.trunkFileExists("parts/p2/b.txt") {
		t.Fatal("parts/p2/b.txt missing on trunk after approving p2")
	}
	if w.trunkFileExists("parts/p3/c.txt") || w.trunkFileExists("shared/core.txt") {
		t.Fatal("parts/p3/c.txt or shared/core.txt landed before p3 was approved")
	}

	// Approve part 3 (the last part!) -> lands parts/p3/c.txt AND shared/core.txt and closes design-pkg!
	w.approve("design-pkg/p3")
	w.landed("design-pkg")
	if !w.trunkFileExists("parts/p3/c.txt") || !w.trunkFileExists("shared/core.txt") {
		t.Fatal("parts/p3/c.txt and shared/core.txt must both be on trunk after final part approval")
	}
	finalClosed := w.trunkFileContent("docs/spindle/closed/design-pkg.tsv")
	for _, want := range []string{"\tdesign-pkg/p1\tapproved\t", "\tdesign-pkg/p2\tapproved\t", "\tdesign-pkg/p3\tapproved\t", "\tdesign-pkg\tdone\t"} {
		if !strings.Contains(finalClosed, want) {
			t.Errorf("final closing file missing %q:\n%s", want, finalClosed)
		}
	}
}

// gatePartBackend wraps land.Direct to pause Submit of a specific candidate ID
// so a test can deterministically send approve and reply commands while a part
// is actively landing in Merging.
type gatePartBackend struct {
	land.Backend
	mu        sync.Mutex
	blockID   string
	entered   chan struct{}
	release   chan struct{}
	triggered bool
}

func (g *gatePartBackend) Submit(ctx context.Context, c land.Candidate) error {
	g.mu.Lock()
	shouldBlock := g.blockID != "" && c.ID == g.blockID && !g.triggered
	if shouldBlock {
		g.triggered = true
	}
	g.mu.Unlock()
	if shouldBlock {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.Backend.Submit(ctx, c)
}

// TestPR9ApprovalsAndRepliesDuringLandingAndWorkAllTakeEffect verifies:
//   - Approving p2 and p3 AND sending a reply while p1 is actively landing in Merging
//     all take effect (nothing dropped!).
//   - After p1 lands, the queued reply restarts the builder.
//   - Editing p3 voids p3's earlier approval, while untouched p2 keeps its earlier
//     approval and lands automatically without re-approval!
func TestPR9ApprovalsAndRepliesDuringLandingAndWorkAllTakeEffect(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "max_tasks = 2\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")

	taskTOML := `title = "Three concurrent parts"
touches = ["parts/p1/**", "parts/p2/**", "parts/p3/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["parts/p2/**"]

[[accept]]
rule = "P3 ok"
human = "p3"
files = ["parts/p3/**"]
`
	w.addRaw("multi", taskTOML, "# Multi parts\n")

	// Attempt 1 writes all 3 parts; Attempt 2 (after queued reply) edits ONLY p3!
	w.play("multi",
		w.writeAndFinish(map[string]string{
			"parts/p1/a.txt": "p1-v1\n",
			"parts/p2/b.txt": "p2-v1\n",
			"parts/p3/c.txt": "p3-v1\n",
		}, reportForRules("multi v1", "P1 ok", "P2 ok", "P3 ok")),
		w.writeAndFinish(map[string]string{
			"parts/p3/c.txt": "p3-v2-updated\n",
		}, reportForRules("multi v2", "P1 ok", "P2 ok", "P3 ok")),
	)

	gateBE := &gatePartBackend{
		blockID: "multi/p1",
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}

	// Start serve with the gated backend.
	w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
		gateBE.Backend = land.Direct{Trunk: tr}
		return gateBE, nil
	}
	w.serve()

	w.until("multi in merge_ready", func() bool {
		return w.record("multi").State == lifecycle.MergeReady
	})

	// Approve p1 -> triggers part landing and blocks inside Submit("multi/p1") in Merging.
	w.approve("multi/p1")
	select {
	case <-gateBE.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for multi/p1 to enter Merging Submit")
	}

	// Verify state is Merging with LandingPart == "p1".
	rec := w.record("multi")
	if rec.State != lifecycle.Merging || rec.LandingPart != "p1" {
		t.Fatalf("expected Merging(p1), got %s (%q)", rec.State, rec.LandingPart)
	}

	// WHILE p1 is landing: approve p2, approve p3, AND send a reply!
	w.approve("multi/p2")
	w.approve("multi/p3")
	if _, err := w.open().Reply(context.Background(), "multi", lifecycle.Reply{Text: "update p3 wording"}); err != nil {
		t.Fatalf("Reply while part landing: %v", err)
	}

	// Release p1 landing!
	close(gateBE.release)

	// After p1 lands, the queued reply runs Attempt 2 (which edits ONLY p3).
	// Then p2 (whose approval remained valid because p2 didn't change!) MUST land automatically,
	// while p3 (whose content changed!) MUST wait in merge_ready for fresh approval!
	w.until("p2 auto-landed and multi waits for fresh p3 approval", func() bool {
		r := w.record("multi")
		return r.State == lifecycle.MergeReady && r.Attempt >= 2 &&
			slices.Contains(r.LandedParts, "p1") && slices.Contains(r.LandedParts, "p2")
	})

	if !w.trunkFileExists("parts/p1/a.txt") || !w.trunkFileExists("parts/p2/b.txt") {
		t.Fatal("expected both p1 and p2 on trunk")
	}
	if w.trunkFileExists("parts/p3/c.txt") {
		t.Fatal("p3 landed despite its content changing after earlier approval (approval should have been voided!)")
	}

	// Freshly approve p3 -> lands p3-v2-updated and closes multi!
	w.approve("multi/p3")
	w.landed("multi")
	if got := w.trunkFileContent("parts/p3/c.txt"); got != "p3-v2-updated" {
		t.Fatalf("parts/p3/c.txt = %q, want %q", got, "p3-v2-updated")
	}
}

// TestPR9ReopenOpenAndClosedPartsNotifiesRunningAndRechecksClosed verifies:
//   - Reopening a landed part while the task is still open withdraws approval,
//     re-runs the builder without conflict (trunk was merged into builder branch),
//     notifies a running dependent (making its review stale), and queues an upkeep
//     recheck task for a closed dependent.
//   - Reopening a part AFTER the task has closed as done restores the task folder
//     on trunk with only that condition open, re-runs, and lands again without
//     needing re-approval of untouched parts.
func TestPR9ReopenOpenAndClosedPartsNotifiesRunningAndRechecksClosed(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "max_tasks = 3\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")

	designTOML := `title = "Design assets"
touches = ["parts/p1/**", "parts/p2/**"]

[[accept]]
rule = "P1 approved"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "P2 approved"
human = "p2"
files = ["parts/p2/**"]
`
	depClosedTOML := `title = "Closed dependent of p1"
needs = ["design/p1"]
touches = ["closeddep/**"]

[[accept]]
rule = "Closed dep works"
question = "Does closed dep work?"
deliverable = true
`
	// dep-running also has a human condition so it waits in merge_ready WITH a
	// passing review when we reopen design/p1!
	depRunningTOML := `title = "Running dependent of p1"
needs = ["design/p1"]
touches = ["runningdep/**"]

[[accept]]
rule = "Running dep checked"
human = "signoff"
deliverable = true
`
	w.addRaw("design", designTOML, "# Design assets\n")
	w.addRaw("dep-closed", depClosedTOML, "# Closed dependent\n")
	w.addRaw("dep-running", depRunningTOML, "# Running dependent\n")

	// design: attempt 1 writes p1 v1 & p2 v1; attempt 2 (after open reopen) updates p1 to v2;
	// attempt 3 (after closed reopen) updates p1 to v3!
	w.play("design",
		w.writeAndFinish(map[string]string{
			"parts/p1/a.txt": "p1-v1\n",
			"parts/p2/b.txt": "p2-v1\n",
		}, reportForRules("design v1", "P1 approved", "P2 approved")),
		w.writeAndFinish(map[string]string{
			"parts/p1/a.txt": "p1-v2\n",
		}, reportForRules("design v2", "P1 approved", "P2 approved")),
		w.writeAndFinish(map[string]string{
			"parts/p1/a.txt": "p1-v3\n",
		}, reportForRules("design v3", "P1 approved", "P2 approved")),
	)

	w.play("dep-closed", w.writeAndFinish(map[string]string{
		"closeddep/ok.txt": "v1\n",
	}, reportForRules("dep-closed iface", "Closed dep works")))
	w.playReviewer("dep-closed", w.reviewScript(reviewTOML("pass", "full", []string{"closeddep/ok.txt"}, map[string]string{"accept/1": "yes"}, nil)))

	w.play("dep-running",
		w.writeAndFinish(map[string]string{
			"runningdep/ok.txt": "run-v1\n",
		}, reportForRules("dep-running v1", "Running dep checked")),
		w.writeAndFinish(map[string]string{
			"runningdep/ok.txt": "run-v2\n",
		}, reportForRules("dep-running v2", "Running dep checked")),
	)
	w.playReviewer("dep-running",
		w.reviewScript(reviewTOML("pass", "full", []string{"runningdep/ok.txt"}, nil, nil)),
		w.reviewScript(reviewTOML("pass", "full", []string{"runningdep/ok.txt"}, nil, nil)),
	)

	w.serve()

	// Wait for design to reach merge_ready, then approve p1.
	w.until("design in merge_ready", func() bool {
		return w.record("design").State == lifecycle.MergeReady
	})
	w.approve("design/p1")

	// Wait for dep-closed to finish & close as done, and dep-running to pass review & wait in merge_ready.
	w.landed("dep-closed")
	w.until("dep-running passed review and waits in merge_ready", func() bool {
		r := w.record("dep-running")
		return r.State == lifecycle.MergeReady && r.Review != nil && r.Review.Passed
	})
	firstReviewAt := w.record("dep-running").Review.At

	// REOPEN design/p1 WHILE design IS STILL OPEN!
	reopenRes, err := w.open().Reopen(context.Background(), "design", "p1", "increase contrast")
	if err != nil {
		t.Fatalf("Reopen(design/p1): %v", err)
	}
	if reopenRes.WasClosed {
		t.Fatal("expected WasClosed=false when design is still open")
	}
	if !slices.Contains(reopenRes.NotifiedRunning, "dep-running") {
		t.Errorf("NotifiedRunning = %v, want dep-running", reopenRes.NotifiedRunning)
	}
	if !slices.Contains(reopenRes.QueuedRechecks, "dep-closed") {
		t.Errorf("QueuedRechecks = %v, want dep-closed", reopenRes.QueuedRechecks)
	}

	// Verify dep-running got the reopen message and re-ran review (previous review became stale!).
	w.until("dep-running re-reviewed after reopen notification", func() bool {
		r := w.record("dep-running")
		return r.State == lifecycle.MergeReady && r.Attempt >= 2 && r.Review != nil && r.Review.Passed && r.Review.At.After(firstReviewAt)
	})
	if got := w.trunkFileContent("docs/spindle/closed/design.tsv"); !strings.Contains(got, "\tdesign/p1\treopened\t") || !strings.Contains(got, "\tdesign\treopened\t") {
		t.Fatalf("design.tsv missing reopened lines:\n%s", got)
	}

	// Verify upkeep recheck task for dep-closed is created on trunk with needs = ["design/p1"].
	var recheckID string
	var lastCheckedTip string
	w.until("upkeep recheck task opened on trunk", func() bool {
		w.fetch()
		tip := strings.TrimSpace(w.git("rev-parse", "refs/remotes/origin/main"))
		if tip == lastCheckedTip {
			return false
		}
		tr, err := w.open().openTrunk(context.Background())
		if err != nil {
			return false
		}
		st, err := tr.Read(context.Background(), tip)
		if err != nil {
			return false
		}
		lastCheckedTip = tip
		for _, f := range st.Folders {
			if strings.HasPrefix(f.ID(), "upkeep-recheck-") {
				tk, _ := task.Parse(f)
				if slices.Contains(tk.Needs, "design/p1") {
					recheckID = f.ID()
					return true
				}
			}
		}
		return false
	})

	// Register scripts for the waiting recheck task BEFORE re-approving design/p1
	// so it runs cleanly the moment design/p1 is approved again.
	w.play(recheckID, w.writeAndFinish(map[string]string{
		"closeddep/recheck.txt": "rechecked against p1-v2\n",
	}, reportForRules("recheck iface", "dep-closed holds with the updated design/p1")))
	w.playReviewer(recheckID, w.reviewScript(reviewTOML("pass", "full", []string{"closeddep/recheck.txt"}, map[string]string{"accept/1": "yes"}, nil)))

	// Wait for design attempt 2 (p1-v2) to reach merge_ready (no merge conflict!).
	w.until("design attempt 2 in merge_ready", func() bool {
		r := w.record("design")
		return r.State == lifecycle.MergeReady && r.Attempt >= 2
	})

	// Approve design/p1 again -> p1-v2 lands!
	w.approve("design/p1")
	w.until("design/p1 v2 landed", func() bool {
		return w.trunkFileContent("parts/p1/a.txt") == "p1-v2"
	})

	// Verify the upkeep recheck task for dep-closed unblocked and landed!
	w.landed(recheckID)

	// Now approve design/p2 -> design closes as done!
	w.approve("design/p2")
	w.landed("design")
	if w.trunkFileExists("docs/spindle/tasks/design/task.toml") {
		t.Fatal("design folder should be removed after closing as done")
	}

	// REOPEN design/p1 AFTER design CLOSED AS DONE!
	reopenClosed, err := w.open().Reopen(context.Background(), "design", "p1", "fix border after close")
	if err != nil {
		t.Fatalf("Reopen after close: %v", err)
	}
	if !reopenClosed.WasClosed {
		t.Fatal("expected WasClosed=true when reopening a closed task")
	}
	if !w.trunkFileExists("docs/spindle/tasks/design/task.toml") || !w.trunkFileExists("docs/spindle/tasks/design/spec.md") {
		t.Fatal("reopening closed task did not restore task.toml and spec.md on trunk")
	}

	// design starts again from planned, edits ONLY p1 to v3, and waits in merge_ready.
	w.until("reopened closed design reaches merge_ready", func() bool {
		r := w.record("design")
		return r.State == lifecycle.MergeReady && r.Accepted != ""
	})

	// Verify ONLY p1 is pending (p2 stayed approved on trunk and untouched!).
	board, err := w.open().Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	var p1Status, p2Status string
	for _, c := range board.Conditions["design"] {
		switch c.Name {
		case "p1":
			p1Status = c.Status
		case "p2":
			p2Status = c.Status
		}
	}
	if p1Status != "pending" || p2Status != "landed" {
		t.Fatalf("after closed reopen: p1=%q p2=%q, want p1=pending p2=landed", p1Status, p2Status)
	}

	// Approving ONLY design/p1 closes design again with p1-v3 (no re-approval of p2 needed!).
	w.approve("design/p1")
	w.landed("design")
	if got := w.trunkFileContent("parts/p1/a.txt"); got != "p1-v3" {
		t.Fatalf("parts/p1/a.txt after closed reopen = %q, want %q", got, "p1-v3")
	}
	if got := w.trunkFileContent("parts/p2/b.txt"); got != "p2-v1" {
		t.Fatalf("parts/p2/b.txt should remain %q, got %q", "p2-v1", got)
	}

	// Clean up dep-running by approving its signoff so world shuts down cleanly.
	w.approve("dep-running/signoff")
	w.landed("dep-running")
}

// TestPR9BuilderCannotApproveOrReopen verifies that builder/reviewer sessions
// are refused by both PreToolUse and forUser when attempting task approve
// <id>/<name> or task reopen <id>/<name> "<reason>".
func TestPR9BuilderCannotApproveOrReopen(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	w.play("a", w.held())
	w.add(plan{id: "a"})
	w.serve()
	w.until("a building", func() bool { return w.record("a").State == lifecycle.Building })
	rec := w.record("a")

	wtRepo, err := Open(context.Background(), rec.Worktree, w.options())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtRepo.Approve(context.Background(), "a/p1"); err == nil {
		t.Error("Approve(a/p1) inside task worktree succeeded, want refusal")
	}
	if _, err := wtRepo.Reopen(context.Background(), "a", "p1", "nope"); err == nil {
		t.Error("Reopen(a/p1) inside task worktree succeeded, want refusal")
	}

	mainRepo := w.open()
	getenv := func(k string) string {
		if k == "SPINDLE_SESSION_ID" {
			return rec.Session.ID
		}
		return ""
	}
	for _, cmd := range []string{
		`spindle task approve a/p1`,
		`spindle task reopen a/p1 "reason"`,
	} {
		refusal, err := mainRepo.PreToolUse(context.Background(), getenv, cmd, nil)
		if err != nil || refusal == "" {
			t.Errorf("PreToolUse(%q) = (%q, %v), want refusal", cmd, refusal, err)
		}
	}
}

// TestPR9MixedPartAndNonPartHumanConditionByType verifies Shard B C1:
// a task with BOTH a file-backed part AND a non-part human condition under
// merge = "by-type" binds the non-part condition to reviewDiffKey (non-part
// files only), so approving the non-part condition either before or after the
// sibling part lands stays valid and closes the task without deadlocking.
func TestPR9MixedPartAndNonPartHumanConditionByType(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[types.api-break]
means = "Public API signature changed"
merge = "ask"
`)

	mixedTOML := `title = "Mixed part and non-part human conditions"
touches = ["parts/p1/**", "core/**"]

[[accept]]
rule = "Part 1 looks right"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "Core signoff"
human = "signoff"
`
	w.addRaw("mixed", mixedTOML, "# Mixed task\n")
	w.play("mixed", w.writeAndFinish(
		map[string]string{
			"parts/p1/a.txt": "p1-v1\n",
			"core/app.txt":   "core-v1\n",
		},
		reportForRules("MixedAPI", "Part 1 looks right", "Core signoff"),
	))
	w.playReviewer("mixed", w.reviewScript(reviewTOML("pass", "full", []string{"core/app.txt"}, map[string]string{"type/api-break": "no"}, nil)))
	w.serve()

	w.until("mixed waits in merge_ready", func() bool {
		r := w.record("mixed")
		return r.State == lifecycle.MergeReady && r.Candidate != nil
	})

	// Approve the non-part human condition FIRST, BEFORE p1 lands!
	w.approve("mixed/signoff")
	// Now approve part p1: p1 lands alone, merges trunk into builder branch
	// (clearing Candidate), and mixed/signoff MUST stay valid and allow the
	// final task commit (core/app.txt + closing lines) to land cleanly!
	w.approve("mixed/p1")
	w.landed("mixed")

	if got := w.trunkFileContent("parts/p1/a.txt"); got != "p1-v1" {
		t.Errorf("parts/p1/a.txt = %q, want p1-v1", got)
	}
	if got := w.trunkFileContent("core/app.txt"); got != "core-v1" {
		t.Errorf("core/app.txt = %q, want core-v1", got)
	}
}

// TestPR9PartsOnlyTaskClosesUnderByType verifies Shard B C2:
// a parts-only task (zero non-part files) under default merge = "by-type" with
// reviewer-only change types closes cleanly once its parts are approved,
// without failing mergepolicy with "the reviewer has not answered".
func TestPR9PartsOnlyTaskClosesUnderByType(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[types.behavior-change]
means = "Changes observable runtime behavior"
merge = "ask"
`)

	partsOnlyTOML := `title = "Parts only task"
touches = ["parts/p1/**", "parts/p2/**"]

[[accept]]
rule = "P1 looks right"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "P2 looks right"
human = "p2"
files = ["parts/p2/**"]
`
	w.addRaw("parts-only", partsOnlyTOML, "# Parts only\n")
	w.play("parts-only", w.writeAndFinish(
		map[string]string{
			"parts/p1/a.txt": "p1\n",
			"parts/p2/b.txt": "p2\n",
		},
		reportForRules("PartsOnly", "P1 looks right", "P2 looks right"),
	))
	w.serve()

	w.until("parts-only reaches merge_ready", func() bool {
		r := w.record("parts-only")
		return r.State == lifecycle.MergeReady && r.Candidate != nil
	})

	// Approve both parts (NO bare `approve parts-only` needed!).
	w.approve("parts-only/p1")
	w.until("p1 lands", func() bool { return w.trunkFileExists("parts/p1/a.txt") })
	w.approve("parts-only/p2")
	w.landed("parts-only")

	if got := w.trunkFileContent("parts/p2/b.txt"); got != "p2" {
		t.Errorf("parts/p2/b.txt = %q, want p2", got)
	}
}

// TestPR9DirtyWorktreeRefusesMergeTrunk verifies Shard B C3:
// mergeTrunkIntoBuilder must refuse to advance the builder branch (never
// falling through to git update-ref) when the builder worktree has uncommitted
// changes.
func TestPR9DirtyWorktreeRefusesMergeTrunk(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "max_tasks = 2\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")
	taskTOML := `title = "Dirty merge guard"
touches = ["parts/p1/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["parts/p1/**"]
deliverable = true
`
	w.addRaw("dirty-wt", taskTOML, "# Dirty\n")
	w.play("dirty-wt", w.writeAndFinish(
		map[string]string{"parts/p1/a.txt": "v1\n"},
		reportForRules("DirtyAPI", "P1 ok"),
	))
	w.serve()

	w.until("dirty-wt in merge_ready", func() bool {
		r := w.record("dirty-wt")
		return r.State == lifecycle.MergeReady && r.Worktree != ""
	})
	rec := w.record("dirty-wt")
	beforeHead := strings.TrimSpace(w.git("-C", rec.Worktree, "rev-parse", "HEAD"))

	// Advance trunk with an unrelated commit so mergeTrunkIntoBuilder has real work to do.
	r := w.open()
	tr, err := r.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Commit(context.Background(), func(trunk.State) (trunk.Change, error) {
		return trunk.Change{
			Message: "advance trunk",
			Put:     []trunk.File{{Path: "unrelated.txt", Data: []byte("moved\n")}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Dirty the builder worktree with an untracked/modified file.
	if err := os.WriteFile(filepath.Join(rec.Worktree, "parts/p1/a.txt"), []byte("uncommitted edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := r.mergeTrunkIntoBuilder(context.Background(), tr, rec, "p1"); err == nil {
		t.Fatal("mergeTrunkIntoBuilder succeeded on dirty worktree, want error")
	}
	if afterHead := strings.TrimSpace(w.git("-C", rec.Worktree, "rev-parse", "HEAD")); afterHead != beforeHead {
		t.Errorf("builder HEAD moved on dirty worktree: %s -> %s", beforeHead, afterHead)
	}
}

// TestPR9ReopenEdgeCases verifies Shard B C4, I2, I3, and I4:
//   - Reopen is refused while the task is in Merging (even with LandingPart != "").
//   - Reopen of a closed task with an unknown condition returns *lifecycle.Refusal
//     with State == lifecycle.Done and the real reason (not State == Planned).
//   - Reopen while a dependent is in Merging queues an UpkeepRecheck trigger.
//   - Conflict detection in MergeReady when Candidate == nil after a part landed.
func TestPR9ReopenEdgeCases(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "max_tasks = 2\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n")

	parentTOML := `title = "Parent parts"
touches = ["parts/p1/**", "parts/p2/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["parts/p2/**"]
`
	depTOML := `title = "Dependent in merging"
needs = ["parent/p1"]
touches = ["dep/**"]

[[accept]]
rule = "Dep ok"
human = "signoff"
deliverable = true
`
	w.addRaw("parent", parentTOML, "# Parent\n")
	w.addRaw("dep-merging", depTOML, "# Dep\n")

	w.play("parent", w.writeAndFinish(
		map[string]string{"parts/p1/a.txt": "p1\n", "parts/p2/b.txt": "p2\n"},
		reportForRules("ParentAPI", "P1 ok", "P2 ok"),
	))
	w.play("dep-merging", w.writeAndFinish(
		map[string]string{"dep/d.txt": "d1\n"},
		reportForRules("DepAPI", "Dep ok"),
	))
	w.playReviewer("dep-merging", w.reviewScript(reviewTOML("pass", "full", []string{"dep/d.txt"}, nil, nil)))
	stop := w.serve()

	w.until("parent reaches merge_ready", func() bool {
		r := w.record("parent")
		return r.State == lifecycle.MergeReady && r.Candidate != nil
	})
	w.approve("parent/p1")
	w.until("p1 lands and dep-merging reaches merge_ready", func() bool {
		return w.trunkFileExists("parts/p1/a.txt") && w.record("dep-merging").State == lifecycle.MergeReady
	})
	stop()

	repo := w.open()
	saveRec := func(rec lifecycle.Record) {
		t.Helper()
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo.dir, "tasks", rec.Task+".json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Shard B C4: Reopen refused while parent is in Merging with LandingPart != "".
	parentRec := w.record("parent")
	parentRec.State = lifecycle.Merging
	parentRec.LandingPart = "p2"
	saveRec(parentRec)
	var ref *lifecycle.Refusal
	if _, err := repo.Reopen(context.Background(), "parent", "p1", "too late"); !errors.As(err, &ref) || ref.State != lifecycle.Merging {
		t.Fatalf("Reopen during Merging(LandingPart=p2) = %v, want *lifecycle.Refusal in Merging", err)
	}
	// Restore parent to MergeReady.
	parentRec.State = lifecycle.MergeReady
	parentRec.LandingPart = ""
	saveRec(parentRec)

	// 2. Shard B I3: Conflict detection in MergeReady with Candidate == nil on Accepted.
	if parentRec.Candidate != nil {
		parentRec.Candidate = nil
		saveRec(parentRec)
	}
	tr, err := repo.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Commit a conflicting change to parts/p2/b.txt on trunk.
	if _, err := tr.Commit(context.Background(), func(trunk.State) (trunk.Change, error) {
		return trunk.Change{
			Message: "conflict with p2",
			Put:     []trunk.File{{Path: "parts/p2/b.txt", Data: []byte("trunk conflict\n")}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	s, done, err := repo.newServer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.note()
	done()
	if got := w.record("parent").State; got != lifecycle.Starting {
		t.Errorf("conflict with Candidate==nil in MergeReady led to %s, want Starting", got)
	}

	// 3. Shard B I4: Reopen while dependent is in Merging queues an UpkeepRecheck trigger.
	depRec := w.record("dep-merging")
	depRec.State = lifecycle.Merging
	depRec.LandingPart = ""
	saveRec(depRec)
	reopenRes, err := repo.Reopen(context.Background(), "parent", "p1", "reopen while dep merging")
	if err != nil {
		t.Fatalf("Reopen(parent/p1): %v", err)
	}
	if !slices.Contains(reopenRes.QueuedRechecks, "dep-merging") {
		t.Errorf("QueuedRechecks = %v, want dep-merging queued for upkeep recheck", reopenRes.QueuedRechecks)
	}

	// 4. Shard B I2: Reopen of a closed done task with an invalid condition name
	// returns *lifecycle.Refusal with State == lifecycle.Done and the real reason.
	if _, err := tr.Commit(context.Background(), func(st trunk.State) (trunk.Change, error) {
		ch, cerr := st.Close("parent", task.Done, repo.Now())
		ch.Message = "close parent done"
		return ch, cerr
	}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Drop parent's store record to simulate pruned closed task.
	_ = os.Remove(filepath.Join(repo.dir, "tasks", "parent.json"))
	ref = nil
	if _, err := repo.Reopen(context.Background(), "parent", "bogus", "bad cond"); !errors.As(err, &ref) {
		t.Fatalf("Reopen(closed parent/bogus) = %v, want *lifecycle.Refusal", err)
	} else if ref.State != lifecycle.Done || !strings.Contains(ref.Why, "has no human condition") {
		t.Errorf("Reopen(closed parent/bogus) refusal = (state=%s, why=%q), want (done, contains 'has no human condition')", ref.State, ref.Why)
	}
}

// TestPR9IdlePassWithHumanPartsStartsFewProcesses verifies Shard B I1:
// idle passes with 1 vs 10 MergeReady tasks that have pending AND approved
// human parts start the same constant (<= 6) number of git processes.
func TestPR9IdlePassWithHumanPartsStartsFewProcesses(t *testing.T) {
	counts := map[int]int{}
	for _, n := range []int{1, 10} {
		w := newPR5World(t, fmt.Sprintf("max_tasks = %d\nmerge = \"auto\"\n\n[profiles.big]\nharness = \"fake\"\n", n))
		for i := range n {
			id := fmt.Sprintf("hp%d", i)
			tomlText := fmt.Sprintf(`title = "Parts %d"
touches = ["p%d/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["p%d/a/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["p%d/b/**"]

[[accept]]
rule = "Signoff ok"
human = "signoff"
`, i, i, i, i)
			w.addRaw(id, tomlText, "# Spec\n")
			w.play(id, w.writeAndFinish(
				map[string]string{
					fmt.Sprintf("p%d/a/f.txt", i): "a\n",
					fmt.Sprintf("p%d/b/f.txt", i): "b\n",
				},
				reportForRules("API", "P1 ok", "P2 ok", "Signoff ok"),
			))
		}
		stop := w.serve()
		for i := range n {
			id := fmt.Sprintf("hp%d", i)
			w.until(id+" waits in merge_ready", func() bool {
				r := w.record(id)
				return r.State == lifecycle.MergeReady && r.Candidate != nil && len(r.Effects) == 0
			})
		}
		stop()

		// Approve the non-part signoff condition on half the tasks while p1
		// stays pending, so followLanes + isAllowedToLand + evaluateConditions
		// run with s.backend != nil across BOTH pending parts and approved
		// conditions without transitioning out of MergeReady.
		repo := w.open()
		for i := range n {
			if i%2 == 0 {
				if _, err := repo.Approve(context.Background(), fmt.Sprintf("hp%d/signoff", i)); err != nil {
					t.Fatalf("Approve(hp%d/signoff): %v", i, err)
				}
			}
		}

		calls := countGit(t)
		s, done, err := repo.newServer(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// Warm up caches on the first pass, then measure a true idle pass with
		// s.backend != nil.
		s.note()
		before := calls()
		s.note()
		counts[n] = calls() - before
		// Also verify cachedPartKey hits cache (0 git processes on second call).
		tk, _ := s.view.graph.Task("hp0")
		part1, _ := tk.HumanCondition("p1")
		rec0 := w.record("hp0")
		if _, err := repo.partContentKey(context.Background(), s.trunk, s.view, rec0, tk, part1, nil); err != nil {
			t.Fatalf("first partContentKey: %v", err)
		}
		beforePart := calls()
		if _, err := repo.partContentKey(context.Background(), s.trunk, s.view, rec0, tk, part1, nil); err != nil {
			t.Fatalf("second partContentKey: %v", err)
		}
		if got := calls() - beforePart; got != 0 {
			t.Errorf("second partContentKey spawned %d git processes, want 0 (cached)", got)
		}
		done()
	}
	if counts[1] != counts[10] || counts[1] > 6 {
		t.Errorf("git processes on idle pass with human parts: %v, want equal and <= 6", counts)
	}
}

func TestRecordUpkeepTriggerReturnsErrorUnderLockContention(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	repo := w.open()
	repo.Limits.LockWait = 30 * time.Millisecond

	if err := os.MkdirAll(repo.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.Lock(filepath.Join(repo.dir, upkeepLockFile), time.Second)
	if err != nil {
		t.Fatalf("flock.Lock: %v", err)
	}
	trig := upkeepTrigger{
		Kind:   UpkeepRecheck,
		Gate:   "dep-closed@design/p1",
		Commit: "abcdef1",
		Detail: "reopened under lock contention",
	}
	if err := repo.recordUpkeepTrigger(trig); err == nil {
		unlock()
		t.Fatal("recordUpkeepTrigger returned nil while upkeep.lock was held; want lock error")
	}
	unlock()

	if err := repo.recordUpkeepTrigger(trig); err != nil {
		t.Fatalf("recordUpkeepTrigger after unlock: %v", err)
	}
	u, ok := repo.lockUpkeepChecked()
	if !ok {
		t.Fatal("lockUpkeepChecked failed after unlock")
	}
	st := repo.loadUpkeepStateLocked()
	u()
	if got, exists := st.Pending[trig.triggerKey()]; !exists || got.Commit != trig.Commit {
		t.Fatalf("upkeep state Pending[%q] = %+v (exists=%v), want commit %q", trig.triggerKey(), got, exists, trig.Commit)
	}
}
