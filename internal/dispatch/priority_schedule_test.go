package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func TestSetTaskTOMLPriority(t *testing.T) {
	orig := "# top comment\ntitle = \"Demo\"\ntouches = [\"a.txt\"]\n\n[[accept]]\nrule = \"ok\"\ncheck = \"true\"\ndeliverable = true\n"

	// Setting normal when absent is a no-op.
	if got := string(setTaskTOMLPriority([]byte(orig), task.PriorityNormal)); got != orig {
		t.Fatalf("normal when absent changed file:\n%s", got)
	}

	// Inserting high preserves top comment and places priority before [[accept]].
	withHigh := string(setTaskTOMLPriority([]byte(orig), task.PriorityHigh))
	wantHigh := "# top comment\ntitle = \"Demo\"\ntouches = [\"a.txt\"]\npriority = \"high\"\n\n[[accept]]\nrule = \"ok\"\ncheck = \"true\"\ndeliverable = true\n"
	if withHigh != wantHigh {
		t.Fatalf("set high =\n%s\nwant:\n%s", withHigh, wantHigh)
	}

	// Replacing high with urgent updates in place.
	withUrgent := string(setTaskTOMLPriority([]byte(withHigh), task.PriorityUrgent))
	if !strings.Contains(withUrgent, "priority = \"urgent\"\n") || strings.Contains(withUrgent, "priority = \"high\"") {
		t.Fatalf("set urgent =\n%s", withUrgent)
	}

	// Demoting back to normal removes the line cleanly, round-tripping to orig.
	backNormal := string(setTaskTOMLPriority([]byte(withUrgent), task.PriorityNormal))
	if backNormal != orig {
		t.Fatalf("back to normal =\n%s\nwant:\n%s", backNormal, orig)
	}

	// Commented priority line is ignored, and no trailing newline still works.
	stub := "# priority = \"high\"\ntitle = \"Stub\""
	gotStub := string(setTaskTOMLPriority([]byte(stub), task.PriorityHigh))
	if wantStub := "# priority = \"high\"\ntitle = \"Stub\"\npriority = \"high\"\n"; gotStub != wantStub {
		t.Fatalf("stub with comment =\n%q\nwant:\n%q", gotStub, wantStub)
	}

	// UTF-8 BOM preserved and priority recognized on line 1.
	bom := "\xef\xbb\xbf"
	bomSrc := bom + "priority = \"high\"\ntitle = \"BOM\"\n"
	if got := string(setTaskTOMLPriority([]byte(bomSrc), task.PriorityUrgent)); got != bom+"priority = \"urgent\"\ntitle = \"BOM\"\n" {
		t.Fatalf("BOM update = %q", got)
	}
	if got := string(setTaskTOMLPriority([]byte(bomSrc), task.PriorityNormal)); got != bom+"title = \"BOM\"\n" {
		t.Fatalf("BOM remove = %q", got)
	}

	// Quoted keys ("priority" and 'priority') are recognized and updated/removed.
	for _, quoted := range []string{
		"title = \"Q\"\n\"priority\" = \"high\"\n",
		"title = \"Q\"\n'priority' = \"high\"\n",
	} {
		if got := string(setTaskTOMLPriority([]byte(quoted), task.PriorityUrgent)); got != "title = \"Q\"\npriority = \"urgent\"\n" {
			t.Errorf("quoted update(%q) = %q", quoted, got)
		}
		if got := string(setTaskTOMLPriority([]byte(quoted), task.PriorityNormal)); got != "title = \"Q\"\n" {
			t.Errorf("quoted remove(%q) = %q", quoted, got)
		}
	}

	// '#' comment containing triple quotes must not corrupt multiline scanning.
	commentTriple := "# note: \"\"\"not a string\ntitle = \"Demo\"\n"
	if got := string(setTaskTOMLPriority([]byte(commentTriple), task.PriorityHigh)); got != "# note: \"\"\"not a string\ntitle = \"Demo\"\npriority = \"high\"\n" {
		t.Fatalf("comment triple quotes = %q", got)
	}

	// Multiline string value: priority inserted AFTER closing line, never inside!
	multiVal := "title = \"\"\"\nLine 1\nLine 2\"\"\"\n\n[[accept]]\nrule = \"ok\"\n"
	wantMultiVal := "title = \"\"\"\nLine 1\nLine 2\"\"\"\npriority = \"high\"\n\n[[accept]]\nrule = \"ok\"\n"
	if got := string(setTaskTOMLPriority([]byte(multiVal), task.PriorityHigh)); got != wantMultiVal {
		t.Fatalf("multiline string insert =\n%s\nwant:\n%s", got, wantMultiVal)
	}

	// Multiline array value: priority inserted AFTER closing bracket.
	multiArr := "title = \"Demo\"\ntouches = [\n  \"a.txt\",\n  \"b.txt\",\n]\n\n[[accept]]\nrule = \"ok\"\n"
	wantMultiArr := "title = \"Demo\"\ntouches = [\n  \"a.txt\",\n  \"b.txt\",\n]\npriority = \"high\"\n\n[[accept]]\nrule = \"ok\"\n"
	if got := string(setTaskTOMLPriority([]byte(multiArr), task.PriorityHigh)); got != wantMultiArr {
		t.Fatalf("multiline array insert =\n%s\nwant:\n%s", got, wantMultiArr)
	}

	// Multiline priority value replaced/deleted across its entire span.
	multiPrio := "title = \"Demo\"\npriority = \"\"\"\nhigh\"\"\"\ntouches = [\"a.txt\"]\n"
	if got := string(setTaskTOMLPriority([]byte(multiPrio), task.PriorityUrgent)); got != "title = \"Demo\"\npriority = \"urgent\"\ntouches = [\"a.txt\"]\n" {
		t.Fatalf("multiline priority replace = %q", got)
	}
	if got := string(setTaskTOMLPriority([]byte(multiPrio), task.PriorityNormal)); got != "title = \"Demo\"\ntouches = [\"a.txt\"]\n" {
		t.Fatalf("multiline priority remove = %q", got)
	}

	// Inline comment preserved when updating a single-line priority entry.
	inlineComment := "title = \"Demo\"\npriority = \"high\"  # customer escalation\n"
	if got := string(setTaskTOMLPriority([]byte(inlineComment), task.PriorityUrgent)); got != "title = \"Demo\"\npriority = \"urgent\"  # customer escalation\n" {
		t.Fatalf("inline comment update = %q", got)
	}
	if got := string(setTaskTOMLPriority([]byte(inlineComment), task.PriorityNormal)); got != "title = \"Demo\"\n" {
		t.Fatalf("inline comment remove = %q", got)
	}
}

func TestScheduleHighTokenCap(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)

	// Alice adds her first high-priority task -> allowed.
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	w.add(plan{id: "alice-one", touches: "a1.txt", more: "priority = \"high\"\n"})

	// Alice tries to add a second high-priority task (--check and real add) -> refused!
	draftTwo := plan{id: "alice-two", touches: "a2.txt", more: "priority = \"high\"\n"}.write(t)
	for _, checkOnly := range []bool{true, false} {
		_, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftTwo}, Check: checkOnly, SkipCheckVerify: true})
		if err == nil || !strings.Contains(err.Error(), "alice-one") || !strings.Contains(err.Error(), `spindle task priority alice-one normal`) {
			t.Fatalf("alice 2nd high (check=%v): err = %v, want cap refusal naming alice-one", checkOnly, err)
		}
	}

	// Bob adds his own high-priority task -> allowed (separate author budget).
	t.Setenv("GIT_AUTHOR_NAME", "Bob")
	t.Setenv("GIT_AUTHOR_EMAIL", "bob@example.com")
	w.add(plan{id: "bob-one", touches: "b1.txt", more: "priority = \"high\"\n"})

	// Alice demotes alice-one to normal via SetPriority -> now Alice can add alice-two as high.
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	if _, changed, err := w.open().SetPriority(ctx, "alice-one", task.PriorityNormal); err != nil || !changed {
		t.Fatalf("SetPriority(alice-one, normal) = changed:%v err:%v", changed, err)
	}
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftTwo}, SkipCheckVerify: true}); err != nil {
		t.Fatalf("alice 2nd high after demote failed: %v", err)
	}

	// Increasing max_high_per_author = 2 allows a 2nd high task, refuses 3rd.
	w.push(controlFile, control+"\n[schedule]\nmax_high_per_author = 2\n")
	w.add(plan{id: "alice-three", touches: "a3.txt", more: "priority = \"high\"\n"})
	draftFour := plan{id: "alice-four", touches: "a4.txt", more: "priority = \"high\"\n"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftFour}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "max_high_per_author (2)") {
		t.Fatalf("alice 3rd high with cap=2: err = %v, want refusal", err)
	}

	// Multi-draft batch exceeding cap when author has 0 existing high tasks gives
	// batch-specific guidance (not telling the user to run `spindle task priority` on unadded drafts).
	t.Setenv("GIT_AUTHOR_NAME", "Carol")
	t.Setenv("GIT_AUTHOR_EMAIL", "carol@example.com")
	w.push(controlFile, control+"\n[schedule]\nmax_high_per_author = 1\n")
	c1 := plan{id: "carol-one", touches: "c1.txt", more: "priority = \"high\"\n"}.write(t)
	c2 := plan{id: "carol-two", touches: "c2.txt", more: "priority = \"high\"\n"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{c1, c2}, SkipCheckVerify: true}); err == nil ||
		!strings.Contains(err.Error(), "mark at most 1 task high in this batch") ||
		strings.Contains(err.Error(), "spindle task priority") {
		t.Fatalf("multi-draft high cap error = %v, want batch guidance without task priority hint", err)
	}

	// SetPriority idempotent short-circuit before caps:
	// 1. Explicit priority = "normal" + SetPriority(..., PriorityNormal) -> changed=false, no commit.
	w.add(plan{id: "carol-norm", touches: "cn.txt", more: "priority = \"normal\"\n"})
	if _, changed, err := w.open().SetPriority(ctx, "carol-norm", task.PriorityNormal); err != nil || changed {
		t.Fatalf("SetPriority(carol-norm, normal) = changed:%v err:%v, want false/nil", changed, err)
	}
	// 2. Alice currently has 2 open high tasks while cap was lowered to 1;
	//    calling SetPriority(..., PriorityHigh) on an already-high task is an idempotent no-op.
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	if _, changed, err := w.open().SetPriority(ctx, "alice-two", task.PriorityHigh); err != nil || changed {
		t.Fatalf("idempotent SetPriority on already-high task = changed:%v err:%v, want false/nil", changed, err)
	}
}

func TestScheduleUrgentGuardrails(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, controlFile, control+`
[schedule]
urgent_authors = ["alice@example.com", "Carol Maintainer"]
max_urgent_files = 2
`)

	// 1. Non-allowlisted author (bob@example.com) is refused.
	t.Setenv("GIT_AUTHOR_NAME", "Bob")
	t.Setenv("GIT_AUTHOR_EMAIL", "bob@example.com")
	draftBob := plan{id: "bob-urg", touches: "b.txt", more: "priority = \"urgent\"\n"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftBob}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "not in [schedule].urgent_authors") {
		t.Fatalf("non-allowlisted urgent: err = %v, want allowlist refusal", err)
	}

	// 2. Allowlisted author (alice@example.com) with wildcard or directory sweep globs is refused.
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	for i, badGlob := range []string{"internal/**", "**", "*", "*.go", "internal/*", "src/"} {
		id := "urg-sweep-" + string(rune('a'+i))
		draftSweep := plan{id: id, touches: badGlob, more: "priority = \"urgent\"\n"}.write(t)
		if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftSweep}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "no wildcard or directory sweeps") {
			t.Fatalf("urgent with %q: err = %v, want sweep refusal", badGlob, err)
		}
	}

	// 3. Allowlisted author with > max_urgent_files touches is refused.
	draftBig := plan{id: "urg-big", touches: "f1.txt", more: "priority = \"urgent\"\n"}.write(t)
	write(t, draftBig+"/task.toml", "title = \"Big urgent\"\ntouches = [\"f1.txt\", \"f2.txt\", \"f3.txt\"]\npriority = \"urgent\"\n\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n")
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftBig}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "exceeding [schedule].max_urgent_files (2)") {
		t.Fatalf("urgent with 3 files (cap 2): err = %v, want max_urgent_files refusal", err)
	}

	// 4. Stub with priority = "urgent" does NOT consume the 1-per-author urgent cap.
	stubDir := t.TempDir() + "/urg-stub"
	write(t, stubDir+"/task.toml", "title = \"Urgent stub\"\npriority = \"urgent\"\n")
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{stubDir}, SkipCheckVerify: true}); err != nil {
		t.Fatalf("urgent stub add failed: %v", err)
	}

	// 5. Bounded hotfix by allowlisted email succeeds even with an urgent stub open.
	w.add(plan{id: "urg-ok", touches: "hotfix.txt", more: "priority = \"urgent\"\n"})

	// 6. Second non-stub urgent task by same author is refused (1-per-author urgent cap).
	draftUrg2 := plan{id: "urg-two", touches: "hotfix2.txt", more: "priority = \"urgent\"\n"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftUrg2}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "urg-ok") || !strings.Contains(err.Error(), "at most 1 open urgent task per author") {
		t.Fatalf("2nd urgent by alice: err = %v, want 1-per-author urgent refusal", err)
	}

	// 7. Allowlisted author matched by display name (case-insensitive) succeeds.
	t.Setenv("GIT_AUTHOR_NAME", "carol maintainer")
	t.Setenv("GIT_AUTHOR_EMAIL", "carol@example.com")
	w.add(plan{id: "carol-urg", touches: "carol.txt", more: "priority = \"urgent\"\n"})

	// 8. Even with max_urgent_files = 0, anti-sweep still rejects "**" and wildcard globs.
	w.push(controlFile, control+"\n[schedule]\nmax_urgent_files = 0\n")
	draftNoCapSweep := plan{id: "urg-nocap-sweep", touches: "**", more: "priority = \"urgent\"\n"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftNoCapSweep}, SkipCheckVerify: true}); err == nil || !strings.Contains(err.Error(), "no wildcard or directory sweeps") {
		t.Fatalf("urgent with max_urgent_files=0 and **: err = %v, want sweep refusal", err)
	}
}

func TestSetPriorityZeroDisruptionRunningAndMergeReady(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)

	// Part 1: Running (Building) task promoted via SetPriority does NOT emit
	// EventSpecChanged and does NOT restart the builder.
	w.add(plan{id: "live-task", touches: "live-task.txt"})
	w.play("live-task", w.held(commit("live-task.txt"), w.finish("live-task.txt")))
	stop := w.serve()
	w.reaches("live-task", lifecycle.Building)

	if _, changed, err := w.open().SetPriority(ctx, "live-task", task.PriorityHigh); err != nil || !changed {
		t.Fatalf("SetPriority(live-task, high) = changed:%v err:%v", changed, err)
	}

	// Wait a couple of serve passes so followSpec observes the new trunk commit.
	time.Sleep(120 * time.Millisecond)

	// Release the builder and wait for MergeReady.
	w.release("live-task")
	rec := w.reaches("live-task", lifecycle.MergeReady)
	if rec.Attempt != 1 {
		t.Errorf("Attempt = %d, want 1 (builder must not restart on priority-only change)", rec.Attempt)
	}
	for _, ev := range w.log("live-task") {
		if strings.Contains(string(ev.With), string(lifecycle.EventSpecChanged)) {
			t.Errorf("unexpected EventSpecChanged in log after priority-only edit: %+v", ev)
		}
	}

	// Part 2: Changing priority on a MergeReady task (high -> normal -> urgent)
	// does NOT emit EventSpecChanged, does NOT trigger a false conflict on
	// task.toml, and does NOT invalidate its review!
	if _, changed, err := w.open().SetPriority(ctx, "live-task", task.PriorityNormal); err != nil || !changed {
		t.Fatalf("SetPriority(live-task, normal) = changed:%v err:%v", changed, err)
	}
	time.Sleep(150 * time.Millisecond)
	if recAfter := w.record("live-task"); recAfter.State != lifecycle.MergeReady {
		t.Errorf("MergeReady task state after priority demote = %s, want merge_ready", recAfter.State)
	}
	if _, changed, err := w.open().SetPriority(ctx, "live-task", task.PriorityUrgent); err != nil || !changed {
		t.Fatalf("SetPriority(live-task, urgent) = changed:%v err:%v", changed, err)
	}
	time.Sleep(150 * time.Millisecond)
	recAfter := w.record("live-task")
	if recAfter.State != lifecycle.MergeReady {
		t.Errorf("MergeReady task state after priority promote = %s, want merge_ready", recAfter.State)
	}
	for _, ev := range w.log("live-task") {
		if strings.Contains(string(ev.With), string(lifecycle.EventSpecChanged)) || strings.Contains(string(ev.With), string(lifecycle.EventConflict)) {
			t.Errorf("unexpected spec_changed/conflict on MergeReady task after priority change: %+v", ev)
		}
	}

	// Verify effectiveReviewBlobs preserves review currency across priority-only TaskBlob change.
	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldBlob := recAfter.Told.Task
	newBlob := v.blobs("live-task").Task
	if oldBlob == newBlob {
		t.Fatalf("expected different task.toml blob OIDs (%s vs %s)", oldBlob, newBlob)
	}
	if !repo.onlyPriorityChanged(ctx, tr, "live-task", oldBlob, newBlob) {
		t.Errorf("onlyPriorityChanged(%s, %s) = false, want true", oldBlob, newBlob)
	}
	mockRec := lifecycle.Record{
		Task: "live-task",
		Review: &lifecycle.ReviewState{
			Passed:   true,
			Key:      "rk1",
			TaskBlob: oldBlob,
			SpecBlob: v.blobs("live-task").Spec,
			Report:   task.Review{Verdict: task.Pass, Coverage: task.CoverageFull},
		},
	}
	eff := repo.effectiveReviewBlobs(ctx, tr, mockRec, v.blobs("live-task"))
	if !isReviewCurrent(mockRec, "rk1", eff, nil, false) {
		t.Errorf("expected review to stay current after priority-only change")
	}

	// Part 3: Contrast — changing a non-priority field in task.toml STILL emits EventSpecChanged.
	draftChanged := plan{id: "live-task", touches: "changed-file.txt"}.write(t)
	if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{draftChanged}, Now: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("non-priority task update failed: %v", err)
	}
	w.until("non-priority task.toml change triggers spec_changed", func() bool {
		for _, ev := range w.log("live-task") {
			if strings.Contains(string(ev.With), string(lifecycle.EventSpecChanged)) {
				return true
			}
		}
		return false
	})
	stop()
}

func TestServeFairSharePicksOtherAuthor(t *testing.T) {
	w := newWorld(t, controlFile, "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n")

	// Alice adds a1 and a2 at T0.
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	t.Setenv("GIT_AUTHOR_DATE", "1700000000 +0000")
	t.Setenv("GIT_COMMITTER_DATE", "1700000000 +0000")
	w.add(
		plan{id: "a1", touches: "a1.txt"},
		plan{id: "a2", touches: "a2.txt"},
	)

	// Bob adds b1 at T0 (same timestamp, lexically after a2 so without fair-share a2 would win).
	t.Setenv("GIT_AUTHOR_NAME", "Bob")
	t.Setenv("GIT_AUTHOR_EMAIL", "bob@example.com")
	w.add(plan{id: "b1", touches: "b1.txt"})

	w.play("a1", w.held(commit("a1.txt"), w.finish("a1.txt")))
	w.play("a2", w.held(commit("a2.txt"), w.finish("a2.txt")))
	w.play("b1", w.held(commit("b1.txt"), w.finish("b1.txt")))

	stop := w.serve()
	// With max_tasks = 2 and fair-share enabled by default:
	// Slot 1 picks a1 (alice, rank 0). Then activeByAuthor[alice]=1, activeByAuthor[bob]=0,
	// so Slot 2 MUST pick b1 (bob, rank 0) ahead of a2 (alice, rank 1)!
	w.reaches("a1", lifecycle.Building)
	w.reaches("b1", lifecycle.Building)

	// Confirm a2 was NOT started while a1 and b1 hold both slots.
	if rec := w.record("a2"); rec.State != lifecycle.Planned {
		t.Errorf("a2 state = %s, want planned while a1 and b1 hold the 2 slots", rec.State)
	}
	stop()
}

func TestServeAgingBeatsFreshHigh(t *testing.T) {
	w := newWorld(t, controlFile, "max_tasks = 1\n\n[profiles.big]\nharness = \"fake\"\n\n[schedule]\naging_window = \"30m\"\n")

	base := time.Now().UTC().Truncate(time.Second)

	// Alice adds old-normal 70 minutes ago (2 aging windows -> effective score 2).
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@example.com")
	oldDate := base.Add(-70 * time.Minute).Format(time.RFC3339)
	t.Setenv("GIT_AUTHOR_DATE", oldDate)
	t.Setenv("GIT_COMMITTER_DATE", oldDate)
	w.add(plan{id: "old-normal", touches: "old-normal.txt"})

	// Bob adds fresh-high 1 minute ago (base high = 1, age boost = 0 -> effective score 1).
	t.Setenv("GIT_AUTHOR_NAME", "Bob")
	t.Setenv("GIT_AUTHOR_EMAIL", "bob@example.com")
	freshDate := base.Add(-1 * time.Minute).Format(time.RFC3339)
	t.Setenv("GIT_AUTHOR_DATE", freshDate)
	t.Setenv("GIT_COMMITTER_DATE", freshDate)
	w.add(plan{id: "fresh-high", touches: "fresh-high.txt", more: "priority = \"high\"\n"})

	w.play("old-normal", w.held(commit("old-normal.txt"), w.finish("old-normal.txt")))
	w.play("fresh-high", w.held(commit("fresh-high.txt"), w.finish("fresh-high.txt")))

	stop := w.serve()
	// With max_tasks = 1, aged old-normal (score 2) MUST start ahead of fresh-high (score 1).
	w.reaches("old-normal", lifecycle.Building)
	if rec := w.record("fresh-high"); rec.State != lifecycle.Planned {
		t.Errorf("fresh-high state = %s, want planned while aged old-normal runs", rec.State)
	}
	stop()
}

type stubOneLaneBackend struct {
	base string
}

func (b stubOneLaneBackend) Lanes() int                                   { return 1 }
func (b stubOneLaneBackend) Base(context.Context) (string, error)         { return b.base, nil }
func (b stubOneLaneBackend) Current(land.Proof, string) bool              { return true }
func (b stubOneLaneBackend) Submit(context.Context, land.Candidate) error { return nil }
func (b stubOneLaneBackend) Lookup(context.Context, land.Candidate) (land.Outcome, string, error) {
	return land.OutcomePending, "", nil
}

func writeRecordForTest(t *testing.T, repo *Repo, r lifecycle.Record) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["schema"] = 1
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo.dir, "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, r.Task+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFollowLanesPriorityAndAgingOrder(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC)

	runOrderCheck := func(t *testing.T, folders []task.Folder, meta map[string]task.TaskMeta, records []lifecycle.Record, wantWinner string) {
		t.Helper()
		w := newWorld(t)
		repo := w.open()
		tr, err := repo.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		baseCommit := w.git("rev-parse", "refs/remotes/origin/main")

		// Seed a candidate commit on trunk's base so candidateReviewInfo succeeds.
		candCommit := w.git("rev-parse", "refs/remotes/origin/main")
		for i := range records {
			r := &records[i]
			r.State = lifecycle.MergeReady
			r.Candidate = &lifecycle.Candidate{Commit: candCommit, Base: baseCommit, Attempt: 1}
		}

		v := &view{
			State: trunk.State{Commit: baseCommit, Folders: folders},
			graph: task.NewGraph(folders, nil),
			control: Control{
				MaxTasks: 4,
				Profile:  "big",
				Profiles: map[string]Profile{"big": {Name: "big", Executor: "big", Harness: "fake"}},
				Policy:   mergepolicy.Policy{Merge: mergepolicy.Auto},
				Schedule: DefaultScheduleConfig(),
			},
			taskMeta: meta,
		}
		s := &server{
			Repo:     repo,
			ctx:      ctx,
			trunk:    tr,
			backend:  stubOneLaneBackend{base: baseCommit},
			now:      now,
			view:     v,
			merges:   map[string]trunk.Merge{},
			faults:   map[string]string{},
			gateKeys: map[string]string{},
		}
		// Force MergeReady records directly into the store for deterministic Phase B testing.
		for _, r := range records {
			// Transition Planned -> Starting -> Building -> Checking -> MergeReady or write directly via store file.
			writeRecordForTest(t, repo, r)
		}
		stored, err := repo.store.Records()
		if err != nil {
			t.Fatal(err)
		}
		s.followLanes(stored)

		after, err := repo.store.Records()
		if err != nil {
			t.Fatal(err)
		}
		var winners []string
		for _, r := range after {
			if r.Lane {
				winners = append(winners, r.Task)
			}
		}
		if len(winners) != 1 || winners[0] != wantWinner {
			t.Fatalf("lane winner = %v, want [%s]", winners, wantWinner)
		}
	}

	makeFolder := func(id, prio string, upkeep bool) task.Folder {
		var toml strings.Builder
		toml.WriteString("title = \"T\"\ntouches = [\"" + id + ".txt\"]\n")
		if prio != "" {
			toml.WriteString("priority = \"" + prio + "\"\n")
		}
		toml.WriteString("[[accept]]\nrule = \"ok\"\ncheck = \"true\"\ndeliverable = true\n")
		spec := "# Spec\n\n## Decisions\n\n- ok.\n"
		if upkeep {
			spec = "# Repair\n\nTrigger: `trunk-broken:lint`\nPriority: `trunk-repair`\n\n## Decisions\n\n- fix.\n"
		}
		return task.Folder{Dir: "docs/spindle/tasks/" + id, TOML: []byte(toml.String()), HasSpec: true, Spec: []byte(spec)}
	}

	t.Run("urgent beats earlier high and normal", func(t *testing.T) {
		folders := []task.Folder{
			makeFolder("norm-first", "", false),
			makeFolder("high-second", "high", false),
			makeFolder("urg-third", "urgent", false),
		}
		meta := map[string]task.TaskMeta{
			"norm-first":  {Author: "alice@example.com", QueuedAt: now.Add(-5 * time.Minute)},
			"high-second": {Author: "bob@example.com", QueuedAt: now.Add(-5 * time.Minute)},
			"urg-third":   {Author: "carol@example.com", QueuedAt: now.Add(-1 * time.Minute)},
		}
		recs := []lifecycle.Record{
			{Task: "norm-first", Attempt: 1, MergeReadyAt: now.Add(-3 * time.Minute)},
			{Task: "high-second", Attempt: 1, MergeReadyAt: now.Add(-2 * time.Minute)},
			{Task: "urg-third", Attempt: 1, MergeReadyAt: now.Add(-1 * time.Minute)},
		}
		runOrderCheck(t, folders, meta, recs, "urg-third")
	})

	t.Run("high beats earlier normal", func(t *testing.T) {
		folders := []task.Folder{
			makeFolder("norm-first", "", false),
			makeFolder("high-second", "high", false),
		}
		meta := map[string]task.TaskMeta{
			"norm-first":  {Author: "alice@example.com", QueuedAt: now.Add(-5 * time.Minute)},
			"high-second": {Author: "bob@example.com", QueuedAt: now.Add(-1 * time.Minute)},
		}
		recs := []lifecycle.Record{
			{Task: "norm-first", Attempt: 1, MergeReadyAt: now.Add(-3 * time.Minute)},
			{Task: "high-second", Attempt: 1, MergeReadyAt: now.Add(-1 * time.Minute)},
		}
		runOrderCheck(t, folders, meta, recs, "high-second")
	})

	t.Run("aged normal beats fresh high", func(t *testing.T) {
		folders := []task.Folder{
			makeFolder("aged-normal", "", false),
			makeFolder("fresh-high", "high", false),
		}
		meta := map[string]task.TaskMeta{
			"aged-normal": {Author: "alice@example.com", QueuedAt: now.Add(-70 * time.Minute)}, // score 2
			"fresh-high":  {Author: "bob@example.com", QueuedAt: now.Add(-1 * time.Minute)},    // score 1
		}
		recs := []lifecycle.Record{
			{Task: "aged-normal", Attempt: 1, MergeReadyAt: now.Add(-1 * time.Minute)},
			{Task: "fresh-high", Attempt: 1, MergeReadyAt: now.Add(-5 * time.Minute)},
		}
		runOrderCheck(t, folders, meta, recs, "aged-normal")
	})

	t.Run("trunk repair beats urgent", func(t *testing.T) {
		folders := []task.Folder{
			makeFolder("urg-first", "urgent", false),
			makeFolder("upkeep-lint-1234567", "", true),
		}
		meta := map[string]task.TaskMeta{
			"urg-first":           {Author: "alice@example.com", QueuedAt: now.Add(-10 * time.Minute)},
			"upkeep-lint-1234567": {Author: "bot@example.com", QueuedAt: now.Add(-1 * time.Minute)},
		}
		recs := []lifecycle.Record{
			{Task: "urg-first", Attempt: 1, MergeReadyAt: now.Add(-5 * time.Minute)},
			{Task: "upkeep-lint-1234567", Attempt: 1, MergeReadyAt: now.Add(-1 * time.Minute)},
		}
		runOrderCheck(t, folders, meta, recs, "upkeep-lint-1234567")
	})
}

func TestTryPublishRebuildsOnPriorityOnlyConflict(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, controlFile, "max_tasks = 2\nmerge = \"ask\"\n\n[profiles.big]\nharness = \"fake\"\n")

	w.add(plan{id: "pr-task", touches: "pr-task.txt"})
	w.play("pr-task", w.builds("pr-task"))
	stop := w.serve()
	// Wait until the task reaches MergeReady and publishes its PR (merge = "ask").
	pull := w.openPull("pr-task")
	stop()

	// Now change ONLY priority on trunk so Candidate.Base != trunk and
	// Candidate.Commit has a modify/delete conflict on docs/spindle/tasks/pr-task/task.toml.
	if _, changed, err := w.open().SetPriority(ctx, "pr-task", task.PriorityHigh); err != nil || !changed {
		t.Fatalf("SetPriority(pr-task, high) = changed:%v err:%v", changed, err)
	}

	// Trigger a re-publish (empty reply on a closed/re-published PR or direct
	// tryPublish call) and verify tryPublish rebuilds cleanly on the new trunk
	// instead of returning a ConflictError.
	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := repo.store.Record("pr-task")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Candidate == nil || rec.Candidate.Base == v.Commit {
		t.Fatalf("expected stale candidate base vs trunk %s: %+v", v.Commit, rec.Candidate)
	}

	// Simulate an active Publish effect on the MergeReady record by calling
	// tryPublish with a matching effect run on a fresh record copy (and verify
	// Serve also stays MergeReady without firing EventConflict).
	stop2 := w.serve()
	time.Sleep(150 * time.Millisecond)
	if cur := w.record("pr-task"); cur.State != lifecycle.MergeReady {
		t.Fatalf("Serve state after priority change on merge=ask PR = %s, want merge_ready", cur.State)
	}
	stop2()

	// Force a Publish effect (as happens on retry after transient publish failure)
	// and execute job.tryPublish directly to prove the priority-only conflict path
	// rebuilds the candidate on v.Commit without returning ConflictError.
	pubRec := w.record("pr-task")
	pubRec.Candidate.Ref = ""
	pubRec.Effects = []lifecycle.Effect{{Kind: lifecycle.Publish, Run: 99}}
	writeRecordForTest(t, repo, pubRec)

	pub, err := repo.Publisher(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	j := &job{
		Repo:      repo,
		trunk:     tr,
		publisher: pub,
		view:      v,
		record:    pubRec,
		effect:    lifecycle.Effect{Kind: lifecycle.Publish, Run: 99},
	}
	chg, err := j.tryPublish(ctx)
	if err != nil {
		t.Fatalf("tryPublish after priority-only change failed: %v", err)
	}
	pubChg, ok := chg.(lifecycle.Published)
	if !ok || pubChg.Ref == "" {
		t.Fatalf("tryPublish returned %T %+v, want Published with Ref", chg, chg)
	}
	if j.record.Candidate.Base != v.Commit {
		t.Errorf("rebuilt Candidate.Base = %s, want %s (PR was %s)", j.record.Candidate.Base, v.Commit, pull.URL)
	}
	for _, ev := range w.log("pr-task") {
		if strings.Contains(string(ev.With), string(lifecycle.EventConflict)) || strings.Contains(string(ev.With), string(lifecycle.EventSpecChanged)) {
			t.Errorf("unexpected conflict/spec_changed event: %+v", ev)
		}
	}
}

func TestIsPriorityOnlyCandidateConflictFailsClosedAndMetaCacheClones(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.add(plan{id: "alpha", touches: "alpha.txt"})
	repo := w.open()
	tr, err := repo.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := repo.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. loadTaskMeta returns a cloned map so caller mutation cannot poison the cache.
	m1, err := repo.loadTaskMeta(ctx, tr, v.Commit, []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	origAuthor := m1["alpha"].Author
	m1["alpha"] = task.TaskMeta{Author: "tampered@example.com"}
	m2, err := repo.loadTaskMeta(ctx, tr, v.Commit, []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if m2["alpha"].Author != origAuthor {
		t.Fatalf("loadTaskMeta cache was mutated by caller: got %q, want %q", m2["alpha"].Author, origAuthor)
	}

	// 2. isPriorityOnlyCandidateConflict fails closed when Accepted is empty,
	//    missing from s.merges, or has a merge error.
	s := &server{Repo: repo, ctx: ctx, trunk: tr, view: v, merges: map[string]trunk.Merge{}}
	conflictOnTask := trunk.Merge{Conflict: true, ConflictFiles: []string{tasksDir + "alpha/task.toml"}}
	baseRec := lifecycle.Record{Task: "alpha", Told: v.blobs("alpha")}
	if s.isPriorityOnlyCandidateConflict(baseRec, conflictOnTask) {
		t.Error("expected false when Accepted is empty")
	}
	baseRec.Accepted = "deadbeef"
	if s.isPriorityOnlyCandidateConflict(baseRec, conflictOnTask) {
		t.Error("expected false when Accepted merge is missing from s.merges")
	}
	s.merges["deadbeef"] = trunk.Merge{Missing: true}
	if s.isPriorityOnlyCandidateConflict(baseRec, conflictOnTask) {
		t.Error("expected false when Accepted merge has an error")
	}
	s.merges["deadbeef"] = trunk.Merge{Conflict: true, ConflictFiles: []string{"alpha.txt"}}
	if s.isPriorityOnlyCandidateConflict(baseRec, conflictOnTask) {
		t.Error("expected false when Accepted merge conflicts")
	}
}
