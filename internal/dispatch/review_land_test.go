package dispatch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/trunk"
)

// newPR5World creates a test world with real end review and direct landing
// enabled (matching production PR 5 defaults).
func newPR5World(t *testing.T, controlTOML string, extraFiles ...string) *world {
	t.Helper()
	if controlTOML == "" {
		controlTOML = "max_tasks = 2\nmerge = \"by-type\"\n\n[profiles.big]\nharness = \"fake\"\n"
	}
	files := append([]string{controlFile, controlTOML}, extraFiles...)
	w := newWorld(t, files...)
	w.EnableReview = true
	w.EnableDirectLand = true
	w.save()
	return w
}

// reviewTOML constructs a valid reviewer TOML report answering standing
// questions plus any additional type or rule answers.
func reviewTOML(verdict, coverage string, reviewedFiles []string, extraAnswers map[string]string, findings []task.Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "verdict = %q\nnot_checked = \"None\"\n", verdict)
	if coverage != "" {
		fmt.Fprintf(&b, "coverage = %q\n", coverage)
	}
	if len(reviewedFiles) > 0 {
		var quoted []string
		for _, f := range reviewedFiles {
			quoted = append(quoted, fmt.Sprintf("%q", f))
		}
		fmt.Fprintf(&b, "reviewed_files = [%s]\n", strings.Join(quoted, ", "))
	}
	answers := map[string]string{
		"reached":         "yes",
		"unguarded-rule":  "no",
		"type/gates":      "no",
		"type/login":      "no",
		"type/migrations": "no",
		"type/payments":   "no",
	}
	for k, v := range extraAnswers {
		if v == "" {
			delete(answers, k)
		} else {
			answers[k] = v
		}
	}
	keys := make([]string, 0, len(answers))
	for k := range answers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "\n[[answers]]\nquestion = %q\nanswer = %q\nevidence = \"checked %s\"\n", k, answers[k], k)
	}
	for _, f := range findings {
		fmt.Fprintf(&b, "\n[[findings]]\nrule = %q\nplace = %q\nreason = %q\n", f.Rule, f.Place, f.Reason)
		if len(f.Questions) > 0 {
			var qs []string
			for _, q := range f.Questions {
				qs = append(qs, fmt.Sprintf("%q", q))
			}
			fmt.Fprintf(&b, "questions = [%s]\n", strings.Join(qs, ", "))
		}
	}
	return b.String()
}

func (w *world) reviewScript(reportText string) fake.Script {
	return w.script([]fake.Step{
		fake.Write(reviewReportFile, reportText),
		fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
		w.hookStop(),
	})
}

func (w *world) playReviewer(id string, scripts ...fake.Script) {
	w.t.Helper()
	w.fake.Play(fake.Rule{
		Prompt:  fmt.Sprintf("You are the read-only end reviewer for task %q", id),
		Scripts: scripts,
	})
}

func (w *world) approve(id string) {
	w.t.Helper()
	if _, err := w.open().Approve(context.Background(), id); err != nil {
		w.t.Fatalf("Approve(%s): %v", id, err)
	}
}

// landed waits until task id is closed on the remote trunk AND its local
// worktree/record have been cleaned up.
func (w *world) landed(id string) {
	w.t.Helper()
	w.until(id+" is closed on trunk", func() bool {
		w.fetch()
		out := w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/closed/"+id+".tsv")
		return strings.TrimSpace(out) != ""
	})
	w.gone(id)
}

func reportWithAnswers(interfaceText string, answers []task.FindingAnswer) string {
	var b strings.Builder
	b.WriteString(report(interfaceText))
	for _, a := range answers {
		fmt.Fprintf(&b, "\n[[answers]]\nrule = %q\nplace = %q\nanswer = %q\nreason = %q\n", a.Rule, a.Place, a.Resolution, a.Reason)
	}
	return b.String()
}

func (w *world) finishWithAnswers(interfaceText string, answers []task.FindingAnswer) []fake.Step {
	return []fake.Step{
		fake.Write(reportFile, reportWithAnswers(interfaceText, answers)),
		fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
		w.hookStop(),
	}
}

// Done when #1: A task lands on a scratch remote without a human.
func TestPR5DirectLandWithoutHuman(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	w.play("a", w.builds("a"))
	w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
	w.add(plan{id: "a"})
	w.serve()

	w.landed("a")
	w.fetch()
	if got := w.git("show", "origin/main:a.txt"); got != "work on a" {
		t.Errorf("a.txt on trunk = %q, want %q", got, "work on a")
	}
	rows := w.rows("a")
	for _, wantRow := range []string{"checking/gates_passed/review", "reviewing/review_passed", "merge_ready/completion/land", "merging/closed_on_main/done"} {
		if !slices.Contains(rows, wantRow) {
			t.Errorf("missing expected row %q in %v", wantRow, rows)
		}
	}
}

// Done when #1 (crash test): Crash recovery across gates, review, and landing.
func TestPR5CrashRecoveryGatesReviewLand(t *testing.T) {
	if testing.Short() {
		t.Skip("crash recovery test skipped in -short mode")
	}
	t.Parallel()
	for _, killPoint := range []string{
		"before check: build candidate #1",
		"after review: start reviewer #1",
		"before land: submit to backend #1",
		"after land: submit to backend #1",
	} {
		t.Run(killPoint, func(t *testing.T) {
			t.Parallel()
			w := newPR5World(t, "")
			w.play("a", w.builds("a"))
			w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
			w.add(plan{id: "a"})

			p := w.spawn(killPoint)
			if !p.reached() {
				p.kill()
				t.Fatalf("serve never reached %q", killPoint)
			}
			p.kill()

			// Restart serve cleanly; task must recover and land on trunk.
			w.serve()
			w.landed("a")
			w.fetch()
			if got := w.git("show", "origin/main:a.txt"); got != "work on a" {
				t.Errorf("after crash at %q: a.txt on trunk = %q", killPoint, got)
			}
		})
	}
}

// Done when #2: Stale tree, stale review, whitespace-only change, correction
// without code change, old attempt, and malformed gate each prevent landing.
func TestPR5StaleProofsPreventLanding(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC)
	blobs := lifecycle.Blobs{Task: "t1", Spec: "s1"}
	qs := task.StandingQuestions()
	passingRep := task.Review{
		Verdict:  task.Pass,
		Coverage: task.CoverageFull,
		Answers: []task.Answer{
			{Question: "reached", Text: qs[0].Text, Reply: task.Yes, Evidence: "main.go"},
			{Question: "unguarded-rule", Text: qs[1].Text, Reply: task.No, Evidence: "none"},
		},
	}
	baseRec := lifecycle.Record{
		Task:  "a",
		State: lifecycle.MergeReady,
		Review: &lifecycle.ReviewState{
			Key: "rk1", TaskBlob: "t1", SpecBlob: "s1", Passed: true, Report: passingRep, At: t0,
		},
	}

	if !isReviewCurrent(baseRec, "rk1", blobs, qs, false) {
		t.Fatal("baseline review should be current")
	}
	// Whitespace-only edit changes review key -> review stale!
	if isReviewCurrent(baseRec, "rk2-whitespace", blobs, qs, false) {
		t.Error("different review key should make review stale")
	}
	// Correction arriving after review without code change -> review stale!
	afterCorr := baseRec
	afterCorr.Corrections = []lifecycle.Message{{Kind: lifecycle.FromReply, Text: "clarification", At: t0.Add(time.Second), Delivered: true}}
	if isReviewCurrent(afterCorr, "rk1", blobs, qs, false) {
		t.Error("correction after review should make review stale")
	}
	// Spec blob changed -> review stale!
	if isReviewCurrent(baseRec, "rk1", lifecycle.Blobs{Task: "t1", Spec: "s2"}, qs, false) {
		t.Error("spec change should make review stale")
	}
	// New question added -> review stale!
	qsMore := append(slices.Clone(qs), task.RuleQuestion("accept/1", "extra", "proven?"))
	if isReviewCurrent(baseRec, "rk1", blobs, qsMore, false) {
		t.Error("unanswered new question should make review stale")
	}
	// Dual vendor required with only 1 vendor -> review not current!
	oneVendor := baseRec
	oneVendor.Review = &lifecycle.ReviewState{Key: "rk1", TaskBlob: "t1", SpecBlob: "s1", Passed: true, Report: passingRep, Vendors: []string{"anthropic"}, At: t0}
	if isReviewCurrent(oneVendor, "rk1", blobs, qs, true) {
		t.Error("single vendor review should not satisfy dual-vendor requirement")
	}
	twoVendor := baseRec
	twoVendor.Review = &lifecycle.ReviewState{Key: "rk1", TaskBlob: "t1", SpecBlob: "s1", Passed: true, Report: passingRep, Vendors: []string{"anthropic", "openai"}, At: t0}
	if !isReviewCurrent(twoVendor, "rk1", blobs, qs, true) {
		t.Error("two distinct vendor review should satisfy dual-vendor requirement")
	}

	// End-to-end: correction without code change after approval voids approval and triggers re-review.
	w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.login]
paths = ["auth/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
	w.play("a",
		w.script([]fake.Step{fake.Commit("auth/a.go", "package auth\n")}, w.finish("auth")),
		// Second session makes no code change (just re-claims on same commit after correction).
		w.script(w.finish("auth")),
	)
	w.playReviewer("a",
		w.reviewScript(reviewTOML("pass", "full", []string{"auth/a.go"}, map[string]string{"type/login": ""}, nil)),
		w.reviewScript(reviewTOML("pass", "full", []string{"auth/a.go"}, map[string]string{"type/login": ""}, nil)),
	)
	w.add(plan{id: "a", touches: "auth/**"})
	w.serve()
	w.reaches("a", lifecycle.MergeReady)
	// Send a reply correction without changing code -> goes back to Starting, re-reviews, waits for fresh approval!
	w.reply("a", lifecycle.Reply{Text: "double check error message"})
	w.when("a", "re-reviewed after correction", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Attempt >= 2 && r.Review != nil && r.Review.Passed
	})
	w.approve("a")
	w.landed("a")
}

// Done when #3: Two disjoint tasks finish together; first lands, second keeps
// its review and approval without re-reviewing, and both land.
func TestPR5TwoDisjointTasksKeepReviewAndApproval(t *testing.T) {
	t.Parallel()
	// Done when #3: Two disjoint tasks finish together; first lands, second keeps
	// its review AND its approval (granted before the first landed!) without re-reviewing.
	w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.payments]
paths = ["pay/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
	// Hold a's first land submit until b reaches MergeReady and is approved!
	bApproved := make(chan struct{})
	var closeApproved sync.Once
	t.Cleanup(func() { closeApproved.Do(func() { close(bApproved) }) })
	var holdOnce sync.Once
	w.probe = func(point string) {
		if point == "before land: submit to backend" {
			holdOnce.Do(func() { <-bApproved })
		}
	}
	w.play("a", w.builds("a"))
	w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
	w.play("b", w.script([]fake.Step{fake.Commit("pay/charge.go", "package pay\n")}, w.finish("pay")))
	w.playReviewer("b", w.reviewScript(reviewTOML("pass", "full", []string{"pay/charge.go"}, map[string]string{"type/payments": ""}, nil)))

	w.add(plan{id: "a", touches: "a.txt"}, plan{id: "b", touches: "pay/**"})
	w.serve()

	// Wait for b to finish review and wait in MergeReady (holding neither slot nor lane),
	// then approve b BEFORE a finishes landing!
	rB := w.reaches("b", lifecycle.MergeReady)
	if rB.Lane || rB.Slot {
		t.Errorf("waiting task b should hold neither slot nor lane: slot=%v lane=%v", rB.Slot, rB.Lane)
	}
	reviewRunsBefore := 0
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "b-review-") {
			reviewRunsBefore++
		}
	}
	w.approve("b")
	// Now release a's landing! a lands first, then b rebuilds on new trunk and
	// KEEPS BOTH its review AND its approval without re-reviewing or re-approving!
	closeApproved.Do(func() { close(bApproved) })
	w.landed("a")
	w.landed("b")

	reviewRunsAfter := 0
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "b-review-") {
			reviewRunsAfter++
		}
	}
	if reviewRunsAfter != reviewRunsBefore || reviewRunsBefore != 1 {
		t.Errorf("task b ran %d reviews before approval and %d after; want exactly 1 (review kept across disjoint trunk move)", reviewRunsBefore, reviewRunsAfter)
	}
}

// Done when #3 (hanging backend): A landing backend that never answers ends in Blocked.
func TestPR5HangingBackendBlocks(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	fb := &landtest.FakeBackend{Hang: true}
	w.backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
		fb.Real = land.Direct{Trunk: tr}
		return fb, nil
	}
	// Shorten ServerRun (still plenty for local git fetch) and Retry so a
	// hanging backend hits PublishTries within a few seconds.
	w.Limits.ServerRun = time.Second
	w.Limits.Retry = 10 * time.Millisecond
	w.Limits.PublishTries = 3
	w.save()

	w.play("a", w.builds("a"))
	w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
	w.add(plan{id: "a"})
	w.serve()

	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventPublishFail {
		t.Errorf("blocked_by = %s, want publish_failed (reason: %s)", r.BlockedBy, r.Reason)
	}
}

// Done when #4: A builder that answers findings without a code change gets a
// second review, and unresolved findings do not land.
func TestPR5BuilderAnswersFindingsWithoutCodeChange(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	finding := task.Finding{Rule: "wrap errors", Place: "a.txt:1", Reason: "explain why plain text is fine"}
	ans := []task.FindingAnswer{{Rule: "wrap errors", Place: "a.txt:1", Resolution: task.Rebutted, Reason: "a.txt is plain data, not code"}}

	// Turn 1: commits a.txt and claims finish -> review 1 finds an issue.
	// Turn 2: tries to finish WITHOUT answering finding (refused!), then answers
	//         finding WITHOUT changing any code -> gets review 2!
	// Review 2 still rejects -> builder answers again -> Review 3 passes -> lands!
	w.play("a",
		w.builds("a"),
		w.script(
			// First attempt without answers is refused by task finish; second with answers succeeds.
			[]fake.Step{
				fake.Write(reportFile, report("a.txt")),
				fake.Exec(w.spindle("task", "finish", "--report", reportFile)...),
			},
			w.finishWithAnswers("a.txt", ans),
		),
		w.script(w.finishWithAnswers("a.txt", ans)),
	)
	w.playReviewer("a",
		w.reviewScript(reviewTOML("fail", "full", []string{"a.txt"}, nil, []task.Finding{finding})),
		w.reviewScript(reviewTOML("fail", "full", []string{"a.txt"}, nil, []task.Finding{finding})),
		w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)),
	)
	w.add(plan{id: "a"})
	w.serve()

	w.landed("a")
	reviewCount := 0
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "a-review-") {
			reviewCount++
		}
	}
	if reviewCount != 3 {
		t.Errorf("expected 3 reviews (2 findings + 1 pass), got %d", reviewCount)
	}
	// Landing commit message includes the builder's finding answers!
	w.fetch()
	msg := w.git("log", "-1", "--format=%B", "origin/main")
	if !strings.Contains(msg, "## Finding answers") || !strings.Contains(msg, "rebutted") {
		t.Errorf("landing commit message missing finding answers:\n%s", msg)
	}
}

// Done when #5: With two broken gates on trunk, two repair tasks land one after
// the other, and no other builder is blamed.
func TestPR5TwoBrokenGatesRepairedSequentially(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "", "f1.txt", "bad\n", "f2.txt", "bad\n")
	w.addGateOnTrunk("g1", `
rule   = "f1.txt must be ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok f1.txt"
inputs = ["**"]
blocks = "yes"
`, `diff --git a/f1.txt b/f1.txt
--- a/f1.txt
+++ b/f1.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.addGateOnTrunk("g2", `
rule   = "f2.txt must be ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok f2.txt"
inputs = ["**"]
blocks = "yes"
`, `diff --git a/f2.txt b/f2.txt
--- a/f2.txt
+++ b/f2.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.play("unrelated", w.builds("unrelated"))
	w.playReviewer("unrelated", w.reviewScript(reviewTOML("pass", "full", []string{"unrelated.txt"}, nil, nil)))
	// PR 8 automatically opens upkeep tasks for broken trunk gates g1 and g2;
	// yield their slots/footprints so this PR 5 test's manual fix1/fix2 tasks run.
	w.fake.Play(fake.Rule{Prompt: "Repair broken gate g1", Scripts: []fake.Script{w.script(nil, w.block("deferred to fix1"))}})
	w.fake.Play(fake.Rule{Prompt: "Repair broken gate g2", Scripts: []fake.Script{w.script(nil, w.block("deferred to fix2"))}})
	w.play("fix1", w.script([]fake.Step{fake.Commit("f1.txt", "ok\n")}, w.finish("fixed f1")))
	w.playReviewer("fix1", w.reviewScript(reviewTOML("pass", "full", []string{"f1.txt"}, nil, nil)))
	w.play("fix2", w.script([]fake.Step{fake.Commit("f2.txt", "ok\n")}, w.finish("fixed f2")))
	w.playReviewer("fix2", w.reviewScript(reviewTOML("pass", "full", []string{"f2.txt"}, nil, nil)))

	w.add(plan{id: "unrelated", touches: "unrelated.txt"})
	w.serve()
	// Unrelated task hits main_broken and is NOT blamed (0 gate-failed rounds).
	rU := w.reaches("unrelated", lifecycle.Blocked)
	if rU.BlockedBy != lifecycle.EventMainBroken || len(rU.Rounds) != 0 {
		t.Fatalf("unrelated: blocked_by=%s rounds=%d, want main_broken with 0 rounds", rU.BlockedBy, len(rU.Rounds))
	}

	// Repair task 1 fixes g1 (while g2 is still broken on trunk) and lands!
	w.add(plan{id: "fix1", touches: "f1.txt"})
	w.landed("fix1")

	// Repair task 2 fixes g2 and lands!
	w.add(plan{id: "fix2", touches: "f2.txt"})
	w.landed("fix2")

	// Now trunk is green, so unrelated task automatically unblocks and lands!
	w.landed("unrelated")
}

// Done when #6: On each sample repository layout (board, program, scripts), a
// change of a declared type waits, holds neither slot nor lane, and lands after
// approval; if trunk touches one of its files first, the approval is void.
func TestPR5DeclaredTypeWaitsAndApprovalVoidedByTrunk(t *testing.T) {
	t.Parallel()
	samples := []struct {
		name     string
		typeName string
		typeCfg  string
		file     string
		touches  string
	}{
		{
			name:     "program",
			typeName: "login",
			typeCfg:  "[types.login]\npaths = [\"auth/**\"]\nmerge = \"ask\"\n",
			file:     "auth/session.go",
			touches:  "auth/**",
		},
		{
			name:     "board",
			typeName: "hardware",
			typeCfg:  "[types.hardware]\nmeans = \"Board layout and CAD constraints\"\npaths = [\"board/**\"]\nmerge = \"ask\"\n",
			file:     "board/layout.txt",
			touches:  "board/**",
		},
		{
			name:     "scripts",
			typeName: "shell-lib",
			typeCfg:  "[types.shell-lib]\nmeans = \"Shared shell helpers\"\npaths = [\"lib/**\"]\nmerge = \"ask\"\n",
			file:     "lib/slug.sh",
			touches:  "lib/**",
		},
	}
	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := fmt.Sprintf("max_tasks = 2\nmerge = \"by-type\"\n%s[profiles.big]\nharness = \"fake\"\n", tc.typeCfg)
			baseContent := "// line 1\n// line 2\n// line 3\n// line 4\n// line 5\n"
			w := newPR5World(t, ctrl, tc.file, baseContent)
			w.play("a", w.script([]fake.Step{
				fake.Commit(tc.file, baseContent+"// added by a\n"),
			}, w.finish(tc.name)))
			omitMatchedType := map[string]string{"type/" + tc.typeName: ""}
			w.playReviewer("a",
				w.reviewScript(reviewTOML("pass", "full", []string{tc.file}, omitMatchedType, nil)),
				w.reviewScript(reviewTOML("pass", "full", []string{tc.file}, omitMatchedType, nil)),
			)
			w.add(plan{id: "a", touches: tc.touches})
			w.serve()

			r := w.reaches("a", lifecycle.MergeReady)
			if r.Slot || r.Lane {
				t.Fatalf("waiting %s task holds slot=%v lane=%v", tc.typeName, r.Slot, r.Lane)
			}
			firstKey := r.Candidate.ReviewKey
			// Push a non-conflicting edit to the top of the same file on trunk!
			w.push(tc.file, "// trunk header\n"+baseContent)
			w.approve("a")

			// Base is stale -> rechecks -> rebuilds candidate on new trunk -> file
			// blob changed -> ReviewKey changed -> approval bound to firstKey is
			// VOID -> must re-review and wait for fresh approval!
			r2 := w.when("a", "re-reviewed with new review key and waiting again", func(r lifecycle.Record) bool {
				return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.ReviewKey != "" && r.Candidate.ReviewKey != firstKey
			})
			if approvalCurrent(r2, r2.Candidate.ReviewKey) {
				t.Fatalf("old approval %q should be void for new review key %q", r2.Approval.ReviewKey, r2.Candidate.ReviewKey)
			}
			// Re-approve for new key -> lands cleanly!
			w.approve("a")
			w.landed("a")
		})
	}
}

// Done when #7: Reviewer type recognition, missing-paths status warnings,
// newly added type after review, and merge = "auto" on day one.
func TestPR5ReviewerTypeRecognitionAndAutoMode(t *testing.T) {
	t.Parallel()
	t.Run("reviewer names payments outside paths and status warns on missing paths", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.payments]
paths = ["billing/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
		// File is outside billing/**, but reviewer answers "yes" to type/payments!
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, map[string]string{"type/payments": "yes"}, nil)))
		w.add(plan{id: "a"})
		w.serve()

		r := w.reaches("a", lifecycle.MergeReady)
		if r.Lane {
			t.Errorf("reviewer-identified payments change should wait without a lane")
		}
		// Status board reports matched type AND missing paths warning for login/migrations.
		board, err := w.open().Board(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		overview := taskstatus.Overview(board.Input)
		if !strings.Contains(overview, "payments") || !strings.Contains(overview, "spindle task approve a") {
			t.Errorf("overview missing payments approval details:\n%s", overview)
		}
		if !strings.Contains(overview, "login") || !strings.Contains(overview, "migrations") {
			t.Errorf("overview missing PolicyWarnings for types without paths:\n%s", overview)
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("type added after review makes change wait", func(t *testing.T) {
		t.Parallel()
		// Start with merge = "ask" so task pauses in MergeReady, then switch to
		// by-type with a brand-new type "public-api" that the review never answered.
		w := newPR5World(t, `
max_tasks = 2
merge = "ask"
[profiles.big]
harness = "fake"
`)
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.add(plan{id: "a"})
		w.serve()
		w.reaches("a", lifecycle.MergeReady)

		// Update trunk control.toml to by-type + a brand-new type "public-api".
		w.push(controlFile, `
max_tasks = 2
merge = "by-type"
[types.public-api]
means = "Public HTTP endpoints"
merge = "ask"
[profiles.big]
harness = "fake"
`)
		w.until("serve sees new control.toml", func() bool {
			return strings.Contains(w.git("show", "origin/main:"+controlFile), "public-api")
		})
		// Give serve a couple passes; task must STILL wait because public-api has no answer!
		time.Sleep(150 * time.Millisecond)
		if r := w.record("a"); r.State != lifecycle.MergeReady {
			t.Fatalf("task should still wait in merge_ready after new type added, got %s", r.State)
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("reviewer unsure about type makes change wait", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.payments]
paths = ["billing/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, map[string]string{"type/payments": "unsure"}, nil)))
		w.add(plan{id: "a"})
		w.serve()

		r := w.reaches("a", lifecycle.MergeReady)
		if r.Lane {
			t.Errorf("unsure payments change should wait without a lane")
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("merge auto lands everything automatically", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[types.payments]
paths = ["pay/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
		w.play("a", w.script([]fake.Step{fake.Commit("pay/invoice.go", "package pay\n")}, w.finish("pay")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"pay/invoice.go"}, map[string]string{"type/payments": ""}, nil)))
		w.add(plan{id: "a", touches: "pay/**"})
		w.serve()
		w.landed("a")
	})
}

// Done when #8: A branch that opens its own type in control.toml still waits.
// So does a loosened gate.
func TestPR5BranchCannotLoosenPolicyOrGate(t *testing.T) {
	t.Parallel()
	t.Run("branch opening control.toml still waits under trunk policy", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.payments]
paths = ["pay/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`)
		// Builder edits docs/spindle/control.toml (trying to set merge = "auto").
		w.play("a", w.script([]fake.Step{
			fake.Commit(controlFile, "max_tasks = 2\nmerge = \"auto\"\n[profiles.big]\nharness = \"fake\"\n"),
		}, w.finish("opened policy")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{controlFile}, map[string]string{"type/gates": ""}, nil)))
		w.add(plan{id: "a", touches: controlFile})
		w.serve()

		r := w.reaches("a", lifecycle.MergeReady)
		if r.Lane {
			t.Fatalf("branch that opened control.toml must still wait without a lane")
		}
		// Must wait until human approves.
		time.Sleep(150 * time.Millisecond)
		if got := w.record("a"); got.State != lifecycle.MergeReady {
			t.Fatalf("branch editing control.toml auto-landed! state=%s", got.State)
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("branch loosening an existing gate still waits under type gates", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, "", "app.txt", "ok\n")
		w.addGateOnTrunk("strict", `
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
		// Builder loosens the gate cmd to "true" while keeping app.txt valid.
		w.play("a", w.script([]fake.Step{
			fake.Commit("docs/spindle/gates/strict/gate.toml", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "true"
inputs = ["app.txt"]
blocks = "yes"
`),
		}, w.finish("loosened gate")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"docs/spindle/gates/strict/gate.toml"}, map[string]string{"type/gates": ""}, nil)))
		w.add(plan{id: "a", touches: "docs/spindle/gates/strict/**"})
		w.serve()

		r := w.reaches("a", lifecycle.MergeReady)
		if r.Lane {
			t.Fatalf("loosened gate must still wait for approval under type gates")
		}
		if r.Candidate == nil || len(r.Candidate.GateDualNotes) == 0 {
			t.Errorf("expected Candidate.GateDualNotes to record trunk + candidate results, got %+v", r.Candidate)
		}
		time.Sleep(150 * time.Millisecond)
		if got := w.record("a"); got.State != lifecycle.MergeReady {
			t.Fatalf("loosened gate auto-landed! state=%s", got.State)
		}
		w.approve("a")
		w.landed("a")
	})
}

// Done when #9: A planted task whose tests pass but whose new part is never
// reached is stopped by its deliverable entry / reached question.
func TestPR5DeliverableUnreachedStoppedByReviewer(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	unreached := task.Finding{
		Questions: []string{"reached"},
		Rule:      "Each requested part is reached from the real entry point, and none is missing or never used",
		Place:     "dead.go:1",
		Reason:    "Export() is never called from main.go",
	}
	w.play("a",
		w.script([]fake.Step{fake.Commit("dead.go", "package main\nfunc Export() {}\n")}, w.finish("Export")),
		w.script(
			[]fake.Step{fake.Commit("main.go", "package main\nfunc main() { Export() }\n")},
			w.finishWithAnswers("main calls Export", []task.FindingAnswer{{
				Rule:       unreached.Rule,
				Place:      unreached.Place,
				Resolution: task.Fixed,
				Reason:     "wired Export() into main.go",
			}}),
		),
	)
	w.playReviewer("a",
		w.reviewScript(reviewTOML("fail", "full", []string{"dead.go"}, map[string]string{"reached": "no"}, []task.Finding{unreached})),
		w.reviewScript(reviewTOML("pass", "full", []string{"dead.go", "main.go"}, nil, nil)),
	)
	w.add(plan{id: "a", touches: "**"})
	w.serve()

	w.landed("a")
	if len(w.runs("a")) != 2 {
		t.Errorf("expected 2 builder sessions (stopped by deliverable, then wired), got %d", len(w.runs("a")))
	}
}

// Done when #10: Final review not current.
// A review ends with findings. The next session commits a file that no finding
// names, and blocks. The user replies, and the task is finished. It does not
// land until a review has passed for a key with that file. A reply to a task
// blocked after failed reviews is not a pass.
func TestPR5FinalReviewNotCurrent(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, "")
	f1 := task.Finding{Rule: "handle nil", Place: "a.txt:1", Reason: "nil check missing"}
	ans := []task.FindingAnswer{{Rule: "handle nil", Place: "a.txt:1", Resolution: task.Fixed, Reason: "added nil check"}}

	// Session 1: commits a.txt, finishes -> Review 1 fails with f1.
	// Session 2: commits unrelated extra.txt (not named in f1) and blocks!
	// User replies -> Session 3: answers f1 and finishes -> MUST get Review 2
	// covering BOTH a.txt and extra.txt before landing!
	w.play("a",
		w.builds("a"),
		w.script([]fake.Step{fake.Commit("extra.txt", "unreviewed code\n")}, w.block("should I keep extra.txt?")),
		w.script(w.finishWithAnswers("a and extra", ans)),
	)
	w.playReviewer("a",
		w.reviewScript(reviewTOML("fail", "full", []string{"a.txt"}, nil, []task.Finding{f1})),
		w.reviewScript(reviewTOML("pass", "full", []string{"a.txt", "extra.txt"}, nil, nil)),
	)
	w.add(plan{id: "a", touches: "**"})
	w.serve()

	w.reaches("a", lifecycle.Blocked)
	w.reply("a", lifecycle.Reply{Text: "yes keep extra.txt and finish"})
	w.landed("a")

	var reviewPrompts []string
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "a-review-") {
			reviewPrompts = append(reviewPrompts, run.Texts[0])
		}
	}
	if len(reviewPrompts) != 2 {
		t.Fatalf("expected 2 reviews (before and after extra.txt), got %d", len(reviewPrompts))
	}
	if !strings.Contains(reviewPrompts[1], "extra.txt") {
		t.Errorf("second review prompt did not include extra.txt:\n%s", reviewPrompts[1])
	}
}

// Audit A: Cross-vendor selection (prefer, require, off) and dual-vendor review.
func TestPR5CrossVendorAndDualVendorSelection(t *testing.T) {
	t.Parallel()
	// Unit tests for selectReviewerProfiles (strictly model-agnostic).
	pA := Profile{Name: "a", Harness: "claude-code", Executor: "big"} // vendor: anthropic
	pB := Profile{Name: "b", Harness: "codex", Executor: "big"}       // vendor: openai
	pCustom := Profile{Name: "c", Harness: "fake", Vendor: "vendor-c", Executor: "big"}

	// prefer with 2 vendors picks cross-vendor.
	c2 := Control{Profiles: map[string]Profile{"a": pA, "b": pB}, Review: DefaultReviewConfig()}
	profs, same, err := selectReviewerProfiles(c2, pA, false)
	if err != nil || same || len(profs) != 1 || profs[0].Name != "b" {
		t.Fatalf("prefer 2 vendors: profs=%+v same=%v err=%v", profs, same, err)
	}

	// prefer with 1 vendor falls back to same vendor and flags sameVendor=true.
	c1 := Control{Profiles: map[string]Profile{"a": pA}, Review: DefaultReviewConfig()}
	profs, same, err = selectReviewerProfiles(c1, pA, false)
	if err != nil || !same || len(profs) != 1 || profs[0].Name != "a" {
		t.Fatalf("prefer 1 vendor: profs=%+v same=%v err=%v", profs, same, err)
	}

	// require with 1 vendor fails with clear remediation message.
	c1Req := c1
	c1Req.Review.CrossVendor = CrossVendorRequire
	if _, _, err := selectReviewerProfiles(c1Req, pA, false); err == nil || !strings.Contains(err.Error(), "cross_vendor = \"require\"") {
		t.Fatalf("require 1 vendor: err=%v, want cross_vendor remediation", err)
	}

	// dual-vendor picks 2 distinct vendors.
	c3 := Control{Profiles: map[string]Profile{"a": pA, "b": pB, "c": pCustom}, Review: DefaultReviewConfig()}
	profs, same, err = selectReviewerProfiles(c3, pA, true)
	if err != nil || same || len(profs) != 2 || profs[0].EffectiveVendor() == profs[1].EffectiveVendor() {
		t.Fatalf("dual vendor: profs=%+v same=%v err=%v", profs, same, err)
	}

	// End-to-end dual-vendor review using two distinct fake harnesses!
	fakeB := fake.Start(t, testLimit)
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[review]
cross_vendor = "require"
dual_vendor = true
[profiles.big]
harness = "fake"
vendor = "vendor-a"
[profiles.other]
harness = "fake-b"
vendor = "vendor-b"
`)
	w.ExtraHarnesses = map[string]string{"fake-b": fakeB.Address()}
	w.save()

	w.play("a", w.builds("a"))
	// Pass 0 runs on fake-b (cross-vendor), pass 1 runs on fake (distinct vendor from pass 0).
	revScript := w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil))
	fakeB.Play(fake.Rule{Prompt: `You are the read-only end reviewer for task "a"`, Scripts: []fake.Script{revScript}})
	w.playReviewer("a", revScript)
	w.add(plan{id: "a"})
	w.serve()

	w.landed("a")
	if len(fakeB.Runs()) != 1 {
		t.Errorf("expected 1 cross-vendor review run on fake-b, got %d", len(fakeB.Runs()))
	}
}

// Audit B: Sharded review over large diffs and validate-not-detect coverage refusal.
func TestPR5ShardedReviewAndCoverageRefusal(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[review]
shard_lines = 5
[profiles.big]
harness = "fake"
`)
	// Two files, 4 lines each -> total 8 lines > shard_lines (5) -> 2 disjoint shards!
	fourLines := "1\n2\n3\n4\n"
	w.play("a", w.script([]fake.Step{
		fake.Commit("f1.txt", fourLines),
		fake.Commit("f2.txt", fourLines),
	}, w.finish("two files")))

	// Shard 1 tries omitted coverage, omitted reviewed_files, and partial coverage (ALL refused!), then submits full coverage for f1.txt.
	w.fake.Play(fake.Rule{
		Prompt: "This is shard 1 of 2",
		Scripts: []fake.Script{w.script([]fake.Step{
			fake.Write(reviewReportFile, reviewTOML("pass", "", []string{"f1.txt"}, nil, nil)),
			fake.Exec(w.spindle("task", "finish", "--report", reviewReportFile)...), // refused: missing coverage
			fake.Write(reviewReportFile, reviewTOML("pass", "full", nil, nil, nil)),
			fake.Exec(w.spindle("task", "finish", "--report", reviewReportFile)...), // refused: missing reviewed_files
			fake.Write(reviewReportFile, reviewTOML("pass", "partial", []string{"f1.txt"}, nil, nil)),
			fake.Exec(w.spindle("task", "finish", "--report", reviewReportFile)...), // refused: partial coverage
			fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"f1.txt"}, nil, nil)),
			fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...), // accepted!
			w.hookStop(),
		})},
	})
	w.fake.Play(fake.Rule{
		Prompt:  "This is shard 2 of 2",
		Scripts: []fake.Script{w.reviewScript(reviewTOML("pass", "full", []string{"f2.txt"}, nil, nil))},
	})

	w.add(plan{id: "a", touches: "**"})
	w.serve()
	w.landed("a")

	var shardRuns int
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "a-review-") {
			shardRuns++
		}
	}
	if shardRuns != 2 {
		t.Errorf("expected 2 sharded reviewer sessions, got %d", shardRuns)
	}
}

// Audit F: Optional tiny surgical fast-path skips LLM review only when opted in
// and every safety guard holds.
func TestPR5FastPath(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.login]
paths = ["auth/**"]
merge = "ask"
[types.payments]
paths = []
merge = "ask"
[types.migrations]
paths = []
merge = "ask"
[review.fast_path]
enabled = true
max_lines = 20
require_test = true
[profiles.big]
harness = "fake"
`)
	// Tiny change WITH a test file -> skips review and lands directly!
	w.play("tiny", w.script([]fake.Step{
		fake.Commit("util.go", "package main\nfunc add(a, b int) int { return a + b }\n"),
		fake.Commit("util_test.go", "package main\nfunc TestAdd() {}\n"),
	}, w.finish("add")))
	w.add(plan{id: "tiny", touches: "**"})
	w.serve()
	w.landed("tiny")

	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "tiny-review-") {
			t.Errorf("fast-path should have skipped LLM review, but ran %s", run.Launch.Name)
		}
	}
}

// PR 4 follow-up: Verify gate.LoadFromTrunk is cached by trunk commit SHA.
func TestPR5GateCacheReusesByTrunkSHA(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	r := w.open()
	ctx := context.Background()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tips, err := tr.Tips(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := r.loadTrunkGates(ctx, tr, tips.Trunk)
	if err != nil {
		t.Fatal(err)
	}
	r.gateCache.mu.Lock()
	_, cached := r.gateCache.byCommit[tips.Trunk]
	r.gateCache.mu.Unlock()
	if !cached {
		t.Fatal("expected trunk commit to be cached in gateCache")
	}
	c2, err := r.loadTrunkGates(ctx, tr, tips.Trunk)
	if err != nil {
		t.Fatal(err)
	}
	if c1.gateKey != c2.gateKey || len(c1.gates) != len(c2.gates) {
		t.Errorf("cache mismatch: %+v vs %+v", c1, c2)
	}
}

// Done when #3 extras: cancelling a task in the lane hands the lane to the
// waiting task, and adding a new task during a gate run does not restart gates.
func TestPR5LaneHandoffAndGateRunUnaffectedByNewTask(t *testing.T) {
	t.Parallel()
	t.Run("cancel in lane lets second task land", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "ask"
[profiles.big]
harness = "fake"
`)
		inLaneCheck := make(chan struct{})
		release := make(chan struct{})
		var closeRelease sync.Once
		t.Cleanup(func() { closeRelease.Do(func() { close(release) }) })
		var pauseNextBuild sync.Once
		armPause := make(chan struct{})
		w.probe = func(point string) {
			if point == "before check: build candidate" {
				select {
				case <-armPause:
					pauseNextBuild.Do(func() {
						close(inLaneCheck)
						<-release
					})
				default:
				}
			}
		}
		w.play("a", w.builds("a"))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, nil, nil)))
		w.play("b", w.builds("b"))
		w.playReviewer("b", w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "a.txt"}, plan{id: "b", touches: "b.txt"})
		w.serve()

		// Both finish review and wait in MergeReady.
		w.reaches("a", lifecycle.MergeReady)
		w.reaches("b", lifecycle.MergeReady)
		// Move trunk on an unrelated file so approving a forces a to acquire the
		// single lane AND enter Checking (recheck) while holding r.Lane == true!
		w.push("unrelated.txt", "moved\n")
		close(armPause)
		w.approve("a")

		// Wait until a actually holds the lane in Checking, then approve b and cancel a!
		<-inLaneCheck
		w.approve("b")
		rA := w.record("a")
		if !rA.Lane || rA.State != lifecycle.Checking {
			t.Errorf("expected a to hold lane in Checking before cancel, got state=%s lane=%v", rA.State, rA.Lane)
		}
		if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
			t.Fatalf("Cancel(a) in lane: %v", err)
		}
		closeRelease.Do(func() { close(release) })
		// b must acquire the freed lane and land cleanly.
		w.landed("b")
	})

	t.Run("adding a task during a gate run does not restart gates", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, "", "app.txt", "ok\n")
		tmp := w.t.TempDir()
		gateLog := tmp + "/runs.log"
		releaseFile := tmp + "/release"
		// Ensure the gate never hangs if the test fails early.
		t.Cleanup(func() { _ = os.WriteFile(releaseFile, []byte("go\n"), 0o644) })
		// Pre-create releaseFile during GateProve so the trunk proof does not wait.
		if err := os.WriteFile(releaseFile, []byte("go\n"), 0o644); err != nil {
			t.Fatalf("write releaseFile: %v", err)
		}
		w.addGateOnTrunk("slow", fmt.Sprintf(`
rule   = "app.txt must contain ok"
source = "test"
owner  = "team"
cmd    = "echo run >> %s && while [ ! -f %s ]; do sleep 0.02; done && grep -q ok app.txt"
inputs = ["app.txt"]
blocks = "yes"
`, gateLog, releaseFile), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
		// Pre-prove slow gate on trunk so proof runs don't write to gateLog during task a's check.
		if _, err := w.open().GateProve(context.Background(), "slow"); err != nil {
			t.Fatalf("GateProve(slow): %v", err)
		}
		_ = os.Remove(gateLog)
		_ = os.Remove(releaseFile)

		w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "ok\nmore\n")}, w.finish("ok")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"app.txt"}, nil, nil)))
		w.play("b", w.builds("b"))
		w.playReviewer("b", w.reviewScript(reviewTOML("pass", "full", []string{"b.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "app.txt"})
		w.serve()

		// Wait until task a is genuinely inside its slow gate run (gateLog created),
		// then add task b on trunk with needs:["a"] so trunk moves only with task files.
		w.until("slow gate starts for a", func() bool {
			_, err := os.Stat(gateLog)
			return err == nil
		})
		w.add(plan{id: "b", needs: []string{"a"}, touches: "b.txt"})
		// Wait for serve to run multiple passes observing b on trunk while the slow
		// gate is still blocked, verifying a stays in Checking without restart.
		time.Sleep(150 * time.Millisecond)
		if got := w.record("a").State; got != lifecycle.Checking {
			t.Errorf("expected task a to stay in Checking while slow gate is blocked, got %s", got)
		}
		if err := os.WriteFile(releaseFile, []byte("go\n"), 0o644); err != nil {
			t.Fatalf("release slow gate: %v", err)
		}
		w.landed("a")
		w.landed("b")

		// Verify slow gate actually ran ONLY ONCE for a (adding b neither restarted
		// the running gate nor re-executed it when a rebased onto b's task folder!).
		rows := w.rows("a")
		if slices.Contains(rows, "checking/main_moved") {
			t.Errorf("adding task b during gate run unexpectedly emitted checking/main_moved: %v", rows)
		}
		data, err := os.ReadFile(gateLog)
		if err != nil {
			t.Fatalf("read gateLog: %v", err)
		}
		runs := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(runs) != 1 {
			t.Errorf("slow gate executed %d times, want 1 (adding task b must not restart or rerun gate)", len(runs))
		}
	})
}

// Shard B C2 + Done When #2: An unproven blocking gate prevents auto-landing
// even under merge = "auto".
func TestPR5UnprovenGatePreventsAutoLanding(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[profiles.big]
harness = "fake"
`, "app.txt", "ok\n")
	// Add a blocking gate whose command ALWAYS passes ("true") so its plant does
	// NOT fail -> gate is UNPROVEN!
	w.addGateOnTrunk("broken-proof", `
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
	w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "ok\nmore\n")}, w.finish("ok")))
	w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"app.txt"}, nil, nil)))
	w.add(plan{id: "a", touches: "app.txt"})
	w.serve()

	// Task must WAIT in MergeReady (not auto-land!) because broken-proof is unproven.
	r := w.reaches("a", lifecycle.MergeReady)
	if r.Lane {
		t.Fatalf("task with unproven blocking gate acquired a lane under merge=auto")
	}
	time.Sleep(150 * time.Millisecond)
	if got := w.record("a"); got.State != lifecycle.MergeReady {
		t.Fatalf("task with unproven gate auto-landed! state=%s", got.State)
	}
	board, err := w.open().Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(taskstatus.Overview(board.Input), "unproven blocking gate") {
		t.Errorf("status overview missing unproven blocking gate warning:\n%s", taskstatus.Overview(board.Input))
	}
	// Explicit human approval still lets the user land it.
	w.approve("a")
	w.landed("a")
}

// Shard B C5: cross_vendor = "require" with only 1 vendor refuses cleanly via
// LaunchRefused WITHOUT poisoning or stopping the healthy builder harness.
func TestPR5CrossVendorRequireRefusesWithoutPoisoningHarness(t *testing.T) {
	t.Parallel()
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[review]
cross_vendor = "require"
[profiles.big]
harness = "fake"
vendor = "only-vendor"
`)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()

	r := w.when("a", "reviewing with refusal", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Reviewing && strings.Contains(r.Refusal.Reason, `cross_vendor = "require"`)
	})
	if r.Slot {
		t.Errorf("refused Reviewing task should not hold a slot")
	}
	if h := w.harness(); h.Stopped() || len(h.Failures) > 0 {
		t.Errorf("cross_vendor config error poisoned builder harness: %+v", h)
	}
}

// Shard B C9: Reviewer-recognized dual_vendor type dynamically triggers Pass 1
// on a second distinct vendor even when no declared path matched.
func TestPR5ReviewerTriggeredDualVendor(t *testing.T) {
	t.Parallel()
	fakeB := fake.Start(t, testLimit)
	w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[types.payments]
paths = ["billing/**"]
merge = "auto"
dual_vendor = true
[profiles.big]
harness = "fake"
vendor = "vendor-a"
[profiles.other]
harness = "fake-b"
vendor = "vendor-b"
`)
	w.ExtraHarnesses = map[string]string{"fake-b": fakeB.Address()}
	w.save()

	// File a.txt is outside billing/**, so upfront path check says dual=false.
	// Pass 0 on fake-b recognizes type/payments = "yes" -> dynamically triggers Pass 1 on fake!
	w.play("a", w.builds("a"))
	payPass := w.reviewScript(reviewTOML("pass", "full", []string{"a.txt"}, map[string]string{"type/payments": "yes"}, nil))
	fakeB.Play(fake.Rule{Prompt: `You are the read-only end reviewer for task "a"`, Scripts: []fake.Script{payPass}})
	w.playReviewer("a", payPass)
	w.add(plan{id: "a"})
	w.serve()

	w.landed("a")
	if len(fakeB.Runs()) != 1 {
		t.Errorf("expected 1 review on fake-b, got %d", len(fakeB.Runs()))
	}
	var fakeAReviews int
	for _, run := range w.fake.Runs() {
		if strings.Contains(run.Launch.Name, "a-review-") {
			fakeAReviews++
		}
	}
	if fakeAReviews != 1 {
		t.Errorf("expected dynamically triggered 2nd vendor review on fake, got %d", fakeAReviews)
	}
}

// Shard B C4 negative tests + I1 shell tokenizer tests.
func TestPR5FastPathNegativeAndShellTokenizer(t *testing.T) {
	t.Parallel()
	// Verify fastPathEligible rejects every disqualified case.
	w := newPR5World(t, `
max_tasks = 2
merge = "by-type"
[types.login]
paths = ["auth/**"]
merge = "ask"
[types.payments]
paths = []
merge = "ask"
[types.migrations]
paths = []
merge = "ask"
[review.fast_path]
enabled = true
max_lines = 10
require_test = true
[profiles.big]
harness = "fake"
`)
	repo := w.open()
	tr, err := repo.openTrunk(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	bp := v.control.Profiles["big"]
	tk := task.Task{ID: "t"}
	rec := lifecycle.Record{Task: "t"}
	goodStats := []trunk.DiffStat{
		{Path: "a.go", Added: 3, Deleted: 1},
		{Path: "a_test.go", Added: 2, Deleted: 0},
	}
	goodFiles := []string{"a.go", "a_test.go", "docs/spindle/closed/t.tsv"}

	if !fastPathEligible(v, tk, bp, goodStats, goodFiles, rec, true) {
		t.Fatal("baseline fast-path should be eligible")
	}
	// 1. Not all gates green -> false
	if fastPathEligible(v, tk, bp, goodStats, goodFiles, rec, false) {
		t.Error("fast-path must be false when gates are not green")
	}
	// 2. Over max_lines -> false
	bigStats := []trunk.DiffStat{{Path: "a.go", Added: 20}, {Path: "a_test.go", Added: 2}}
	if fastPathEligible(v, tk, bp, bigStats, goodFiles, rec, true) {
		t.Error("fast-path must be false over max_lines")
	}
	// 3. Missing test file -> false
	noTestStats := []trunk.DiffStat{{Path: "a.go", Added: 3}}
	if fastPathEligible(v, tk, bp, noTestStats, []string{"a.go"}, rec, true) {
		t.Error("fast-path must be false without a test file")
	}
	// 4. Binary file -> false
	binStats := []trunk.DiffStat{{Path: "a_test.go", Added: 1}, {Path: "img.png", Binary: true}}
	if fastPathEligible(v, tk, bp, binStats, []string{"a_test.go", "img.png"}, rec, true) {
		t.Error("fast-path must be false with binary file")
	}
	// 5. Prior failed review (even with 0 findings) -> false
	failedRec := rec
	failedRec.Review = &lifecycle.ReviewState{Passed: false}
	if fastPathEligible(v, tk, bp, goodStats, goodFiles, failedRec, true) {
		t.Error("fast-path must be false after prior failed review")
	}
	// 6. Sensitive path -> false
	authStats := []trunk.DiffStat{{Path: "auth/a.go", Added: 1}, {Path: "auth/a_test.go", Added: 1}}
	if fastPathEligible(v, tk, bp, authStats, []string{"auth/a.go", "auth/a_test.go"}, rec, true) {
		t.Error("fast-path must be false on sensitive path")
	}
	// 7. Task question -> false
	tkQ := task.Task{ID: "t", Accept: []task.Accept{{Rule: "r", Question: "proven?"}}}
	if fastPathEligible(v, tkQ, bp, goodStats, goodFiles, rec, true) {
		t.Error("fast-path must be false when task has questions")
	}

	// I1: privilegedSpindleCommand catches shell separators and quoting bypasses.
	for _, cmd := range []string{
		"spindle task approve a",
		";spindle task approve a",
		"(spindle task approve a)",
		"true && spindle \"task\" 'approve' a",
		"/usr/local/bin/spindle gate approve x",
		"echo hi | spindle task add dir",
	} {
		if got := privilegedSpindleCommand(cmd); got == "" {
			t.Errorf("privilegedSpindleCommand(%q) = \"\", want refusal", cmd)
		}
	}
	for _, safe := range []string{
		"spindle task finish --report .spindle/report.toml",
		"spindle status",
		"go test ./...",
	} {
		if got := privilegedSpindleCommand(safe); got != "" {
			t.Errorf("privilegedSpindleCommand(%q) = %q, want \"\"", safe, got)
		}
	}
}

// R-I1: prover.Prove error (e.g. broken versions command) fails closed, and
// (commit, gateName) proof results persist on disk across fresh Repo instances
// even for gates with versions/env.
func TestPR5GateProofErrorFailsClosedAndPersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	t.Run("prover error fails closed under merge auto", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[profiles.big]
harness = "fake"
`, "app.txt", "ok\n")
		// Blocking gate whose versions command exits non-zero -> prover.Prove returns error -> must fail closed!
		w.addGateOnTrunk("bad-versions", `
rule     = "app.txt must contain ok"
source   = "test"
owner    = "team"
cmd      = "grep -q ok app.txt"
versions = "false"
inputs   = ["app.txt"]
blocks   = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
		w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "ok\nmore\n")}, w.finish("ok")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"app.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "app.txt"})
		w.serve()

		r := w.reaches("a", lifecycle.MergeReady)
		if r.Lane {
			t.Fatalf("task with failed gate prover should not acquire lane")
		}
		time.Sleep(150 * time.Millisecond)
		if got := w.record("a"); got.State != lifecycle.MergeReady {
			t.Fatalf("task auto-landed despite prover error! state=%s", got.State)
		}
		// A brand-new Repo instance (fresh empty in-memory cache, simulating restart / spindle status)
		// must still read the persisted unproven status from <store>/gate-proofs/commits/.
		board, err := w.open().Board(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(taskstatus.Overview(board.Input), "unproven blocking gate(s): bad-versions") {
			t.Errorf("fresh Repo Board missing persisted unproven gate:\n%s", taskstatus.Overview(board.Input))
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("versions gate unproven state persists across fresh Repo", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[profiles.big]
harness = "fake"
`, "app.txt", "ok\n")
		// Blocking gate with versions = "echo v1" and useless cmd = "true" -> unproven!
		w.addGateOnTrunk("versioned-unproven", `
rule     = "app.txt must say ok"
source   = "test"
owner    = "team"
cmd      = "true"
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
		w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "ok\nmore\n")}, w.finish("ok")))
		w.playReviewer("a", w.reviewScript(reviewTOML("pass", "full", []string{"app.txt"}, nil, nil)))
		w.add(plan{id: "a", touches: "app.txt"})
		w.serve()

		w.reaches("a", lifecycle.MergeReady)
		// Open a fresh Repo (empty in-memory cache!) and verify Board still sees versioned-unproven as unproven!
		board, err := w.open().Board(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(taskstatus.Overview(board.Input), "unproven blocking gate(s): versioned-unproven") {
			t.Errorf("fresh Repo Board did not persist versioned gate proof across restart:\n%s", taskstatus.Overview(board.Input))
		}
		w.approve("a")
		w.landed("a")
	})

	t.Run("versions gate unproven state fails closed across uncarried task-only trunk move", func(t *testing.T) {
		t.Parallel()
		w := newPR5World(t, `
max_tasks = 2
merge = "auto"
[profiles.big]
harness = "fake"
`, "app.txt", "ok\n")
		w.addGateOnTrunk("bad-versions", `
rule     = "app.txt must contain ok"
source   = "test"
owner    = "team"
cmd      = "grep -q ok app.txt"
versions = "false"
inputs   = ["app.txt"]
blocks   = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
		w.add(plan{id: "a", touches: "app.txt"})
		ctx := context.Background()
		repo := w.open()
		tr, err := repo.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tr.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		baseView, err := repo.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		baseCommit := baseView.Commit
		// Record an unproven proof at baseCommit (simulating failed versions prover on candidate check).
		repo.saveCachedGateProof(baseCommit, "bad-versions", gate.Proof{Faults: []string{"versions command exited 1"}})

		// Advance trunk with a task-only commit WITHOUT calling carryForwardGateProofs,
		// simulating Serve fetching the upkeep commit in the window before carryForwardGateProofs runs.
		w.add(plan{id: "other-task", touches: "other.txt"})
		if err := tr.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		taskMoveView, err := repo.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		if taskMoveView.Commit == baseCommit {
			t.Fatal("expected trunk to advance on task-only add")
		}
		if _, ok := repo.lookupCommitGateProof(taskMoveView.Commit, "bad-versions"); ok {
			t.Fatal("precondition failed: new task-only commit should not have carried proof yet")
		}
		tk, ok := taskMoveView.graph.Task("a")
		if !ok {
			t.Fatal("task a not found on trunk")
		}
		s := &server{Repo: repo, ctx: ctx, trunk: tr, view: taskMoveView}
		if got := s.unprovenBlockingGates(taskMoveView, tk, []string{"app.txt"}, baseCommit); !slices.Equal(got, []string{"bad-versions"}) {
			t.Fatalf("unprovenBlockingGates across task-only move = %v, want [bad-versions]", got)
		}

		// A non-task code commit must NOT carry forward baseCommit's unproven status.
		w.push("app.txt", "ok\nupdated\n")
		if err := tr.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		codeMoveView, err := repo.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.view = codeMoveView
		if got := s.unprovenBlockingGates(codeMoveView, tk, []string{"app.txt"}, baseCommit); len(got) != 0 {
			t.Fatalf("unprovenBlockingGates across non-task code move = %v, want empty", got)
		}
	})
}
