package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
)

func (w *world) addGateOnTrunk(name, tomlBody string, plantPatch string) {
	w.t.Helper()
	dir := filepath.Join(w.t.TempDir(), name)
	write(w.t, filepath.Join(dir, "gate.toml"), tomlBody)
	write(w.t, filepath.Join(dir, "plants/bad.patch"), plantPatch)
	w.push(
		gate.Dir+"/"+name+"/gate.toml", tomlBody,
		gate.Dir+"/"+name+"/plants/bad.patch", plantPatch,
	)
	w.fetch()
}

// TestCheckingBlockingGateFails3xTriggersRedesignThenBlocks verifies that
// repeated blocking gate failures transition:
//
//	round 1 -> retry (resumed session)
//	round 2 -> redesign (fresh session)
//	round 3 -> blocked with rounds.Decision.Text
func TestCheckingBlockingGateFails3xTriggersRedesignThenBlocks(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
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
-ok
+bad
`)
	badTurn := func(v string) fake.Script {
		return w.script([]fake.Step{fake.Commit("app.txt", v+"\n")}, w.finish("app"))
	}
	w.play("a", badTurn("bad1"), badTurn("bad2"), badTurn("bad3"))
	w.add(plan{id: "a", touches: "app.txt"})
	w.serve()

	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "The same rule failed again after a redesign") ||
		!strings.Contains(r.Reason, "gate must-ok: failed in rounds 1, 2 and 3") {
		t.Fatalf("unexpected block reason:\n%s", r.Reason)
	}
	runs := w.runs("a")
	if len(runs) != 3 {
		t.Fatalf("expected 3 builder sessions, got %d", len(runs))
	}
	if !runs[1].Resumed {
		t.Error("round 1 retry should resume session")
	}
	if runs[2].Resumed {
		t.Error("round 2 redesign must start a fresh session")
	}
}

// TestCheckingSwingAndAutoUnblock verifies that an A->B->A contradiction blocks
// immediately with both clashing gates named, and withdrawing one of the
// clashing gates on trunk automatically unblocks the task into Checking -> MergeReady.
func TestCheckingSwingAndAutoUnblock(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "out.txt", "ab\n")
	w.addGateOnTrunk("need-a", `
rule   = "out.txt must contain a"
source = "test"
owner  = "team"
cmd    = "grep -q a out.txt"
inputs = ["out.txt"]
blocks = "yes"
`, `diff --git a/out.txt b/out.txt
--- a/out.txt
+++ b/out.txt
@@ -1 +1 @@
-ab
+b
`)
	w.addGateOnTrunk("need-b", `
rule   = "out.txt must contain b"
source = "test"
owner  = "team"
cmd    = "grep -q b out.txt"
inputs = ["out.txt"]
blocks = "yes"
`, `diff --git a/out.txt b/out.txt
--- a/out.txt
+++ b/out.txt
@@ -1 +1 @@
-ab
+a
`)
	// Round 1: write "b" (need-a fails, need-b passes).
	// Round 2: write "a" (need-a passes, need-b fails).
	// Round 3: write "b" (need-a fails, need-b passes) -> SWING!
	turn := func(content string) fake.Script {
		return w.script([]fake.Step{fake.Commit("out.txt", content+"\n")}, w.finish("out"))
	}
	w.play("a", turn("b"), turn("a"), turn("b"))
	w.add(plan{id: "a", touches: "out.txt"})
	w.serve()

	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, "seem to contradict each other") ||
		!strings.Contains(r.Reason, "gate need-a") ||
		!strings.Contains(r.Reason, "gate need-b") {
		t.Fatalf("expected swing reason naming both gates, got:\n%s", r.Reason)
	}

	// Withdraw need-a on trunk; serve fetches trunk, sees need-a changed,
	// clears swing rounds, re-checks candidate (which has "b", so need-b passes!),
	// and opens the PR!
	if _, err := w.open().GateWithdraw(context.Background(), "need-a", "contradicts need-b"); err != nil {
		t.Fatalf("GateWithdraw: %v", err)
	}
	w.openPull("a")
	if rec := w.record("a"); len(rec.Rounds) != 0 {
		t.Errorf("rounds were not cleared after swing resolution: %+v", rec.Rounds)
	}
}

// TestCheckingMilestoneAntiTautologyAndTamperProtection verifies:
// 1. task add refuses milestone checks that already pass on trunk.
// 2. Valid milestone checks run using trunk's checks/ (not builder-edited copies).
// 3. Builders cannot activate blocks = "yes" or weaken trunk gates in their branch.
func TestCheckingMilestoneAntiTautologyAndTamperProtection(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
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
-ok
+bad
`)

	// 1. Tautology task check (passes on trunk) is refused by Add.
	tautDir := filepath.Join(t.TempDir(), "taut")
	write(t, filepath.Join(tautDir, "task.toml"), `title = "Tautology"
touches = ["app.txt"]
[[accept]]
rule = "app exists"
check = "\"$SPINDLE_CHECKS/check.sh\""
deliverable = true
`)
	write(t, filepath.Join(tautDir, "spec.md"), "# Spec\n\n## Decisions\n\n- Default.\n")
	writeExec(t, filepath.Join(tautDir, "checks/check.sh"), "#!/bin/sh\ntest -f app.txt\n")
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{tautDir}}); err == nil || !strings.Contains(err.Error(), "already passes on trunk") {
		t.Fatalf("expected anti-tautology refusal, got %v", err)
	}

	// 2. Valid milestone check (fails on trunk, passes on branch).
	goodDir := filepath.Join(t.TempDir(), "feat")
	write(t, filepath.Join(goodDir, "task.toml"), `title = "Feature"
touches = ["feature.txt"]
[[accept]]
rule = "feature delivered"
check = "\"$SPINDLE_CHECKS/check.sh\""
deliverable = true
`)
	write(t, filepath.Join(goodDir, "spec.md"), "# Spec\n\n## Decisions\n\n- Default.\n")
	writeExec(t, filepath.Join(goodDir, "checks/check.sh"), "#!/bin/sh\ngrep -qx ready feature.txt\n")
	if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{goodDir}}); err != nil {
		t.Fatalf("Add valid milestone task: %v", err)
	}

	// Builder first commits wrong content, fails milestone check, then fixes it and passes!
	rep := "summary = \"done\"\ninterface = \"feature.txt\"\nnot_done = \"None\"\n\n[[evidence]]\nrule = \"feature delivered\"\nproof = \"checked\"\n"
	finishFeat := []fake.Step{
		fake.Write(reportFile, rep),
		fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
		w.hookStop(),
	}
	w.play("feat",
		w.script([]fake.Step{fake.Commit("feature.txt", "wrong\n")}, finishFeat),
		w.script([]fake.Step{fake.Commit("feature.txt", "ready\n")}, finishFeat),
	)
	w.serve()
	w.openPull("feat")
	if len(w.runs("feat")) != 2 {
		t.Errorf("expected 2 sessions (fail milestone then pass), got %d", len(w.runs("feat")))
	}

	// 3. Branch tampering with trunk gate (weakening cmd) is refused by checkFinish!
	w.git("worktree", "add", "-q", "-b", "spindle/tamper", w.worktree("tamper"), "origin/main")
	dir := w.worktree("tamper")
	at := func(args ...string) string { return testutil.RunGit(t, dir, args...) }
	write(t, filepath.Join(dir, gate.Dir+"/must-ok/gate.toml"), `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "true"
inputs = ["app.txt"]
blocks = "yes"
`)
	at("add", "-A")
	at("commit", "-q", "-m", "weaken gate")

	w.add(plan{id: "tamper", touches: "**"})
	r := w.open()
	ctx := context.Background()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := claim{Claim: lifecycle.Claim{Commit: at("rev-parse", "HEAD")}, Kind: finishes, Report: report("x")}
	why, err := r.checkFinish(ctx, tr, v, lifecycle.Record{Task: "tamper"}, dir, c)
	if err != nil || !strings.Contains(why, `existing gate "must-ok"`) {
		t.Errorf("expected tamper refusal, got %q, %v", why, err)
	}
}

// TestCheckingBrokenMainWaitsForTrunk verifies that when a failing gate also
// fails on trunk, the task enters Blocked (EventMainBroken) instead of blaming
// the builder, and unblocks automatically when trunk is fixed.
func TestCheckingBrokenMainWaitsForTrunk(t *testing.T) {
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
+still-broken
`)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()

	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventMainBroken {
		t.Fatalf("BlockedBy = %q, want main_broken (reason: %s)", r.BlockedBy, r.Reason)
	}
	// Fix trunk!
	w.push("app.txt", "ok\n")
	w.openPull("a")
	if len(w.runs("a")) != 1 {
		t.Errorf("builder should not have been blamed/restarted: got %d sessions", len(w.runs("a")))
	}
}

// TestCheckingProposedGateIsInformational verifies that a proposed gate failing
// on a candidate does not block the task from reaching MergeReady.
func TestCheckingProposedGateIsInformational(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	w.addGateOnTrunk("advisory", `
rule   = "advisory check"
source = "test"
owner  = "team"
cmd    = "false"
inputs = ["**"]
blocks = "proposed"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	w.openPull("a")
	if !slices.Contains(w.rows("a"), "checking/gates_passed/else") {
		t.Errorf("expected checking/gates_passed/else in rows %v", w.rows("a"))
	}
}

// TestCheckingGatesChangedInMergeReady verifies that approving a new blocking
// gate on trunk while a task is in MergeReady triggers gates_changed and
// re-checks the candidate.
func TestCheckingGatesChangedInMergeReady(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	w.openPull("a")

	// Now push a new blocking gate on trunk that passes on trunk (when a.txt
	// does not exist yet) and fails on a.txt until it contains "verified"!
	w.addGateOnTrunk("no-a", `
rule   = "a.txt must contain verified"
source = "test"
owner  = "team"
cmd    = "! test -f a.txt || grep -q verified a.txt"
inputs = ["a.txt"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	// Builder fixes a.txt on retry and passes!
	w.fake.Play(fake.Rule{
		Dir: w.worktree("a"),
		Scripts: []fake.Script{
			w.script([]fake.Step{fake.Commit("a.txt", "verified\n")}, w.finish("the file a.txt")),
		},
	})
	w.when("a", "re-checked after gates_changed", func(r lifecycle.Record) bool {
		return slices.Contains(w.rows("a"), "merge_ready/gates_changed") && r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
}

func writeExec(t *testing.T, path, text string) {
	t.Helper()
	write(t, path, text)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestCheckingPreservesCandidateWithoutSpuriousWithdraw (C1) verifies that
// Checking -> MergeReady preserves the verified Candidate commit without
// emitting a spurious remote Withdraw, and that serve --once publishes it.
func TestCheckingPreservesCandidateWithoutSpuriousWithdraw(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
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
-ok
+bad
`)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	if err := w.open().Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.until("claim written", func() bool { return w.claims() == 1 })
	if err := w.open().Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := w.record("a")
	if r.State != lifecycle.MergeReady || r.Candidate == nil || r.Candidate.Ref == "" {
		t.Fatalf("after second --once: state=%s candidate=%+v", r.State, r.Candidate)
	}
	for _, e := range w.log("a") {
		if strings.Contains(string(e.With), `"kind":"withdraw"`) {
			t.Errorf("spurious Withdraw found in log: %+v", e)
		}
	}
}

// TestProtectedFilesRefusedInFinishAndChecking (C3) verifies builders cannot
// tamper with gate owns scripts, .spindle.toml, parity.toml, or CI workflows.
func TestProtectedFilesRefusedInFinishAndChecking(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n", "scripts/check-ok.sh", "#!/bin/sh\ngrep -qx ok app.txt\n")
	w.addGateOnTrunk("must-ok", `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "sh scripts/check-ok.sh"
inputs = ["app.txt"]
owns   = ["scripts/check-ok.sh"]
blocks = "yes"
`, `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	w.add(plan{id: "t1", touches: "**"})
	w.git("worktree", "add", "-q", "-b", "spindle/t1", w.worktree("t1"), "origin/main")
	dir := w.worktree("t1")
	at := func(args ...string) string { return testutil.RunGit(t, dir, args...) }
	base := at("rev-parse", "HEAD")

	for _, tc := range []struct {
		name, file, body, want string
	}{
		{"owns script", "scripts/check-ok.sh", "#!/bin/sh\nexit 0\n", `owned by gate "must-ok"`},
		{".spindle.toml", ".spindle.toml", "max_tasks = 9\n", ".spindle.toml"},
		{"ci workflow", ".github/workflows/ci.yml", "name: fake\n", "CI workflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, filepath.Join(dir, tc.file), tc.body)
			at("add", "-A")
			at("commit", "-q", "-m", "tamper")
			defer func() {
				at("reset", "-q", "--hard", base)
				at("clean", "-q", "-f", "-d")
			}()
			r := w.open()
			ctx := context.Background()
			tr, err := r.openTrunk(ctx)
			if err != nil {
				t.Fatal(err)
			}
			v, err := r.readView(ctx, tr, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := claim{Claim: lifecycle.Claim{Commit: at("rev-parse", "HEAD")}, Kind: finishes, Report: report("x")}
			why, err := r.checkFinish(ctx, tr, v, lifecycle.Record{Task: "t1"}, dir, c)
			if err != nil || !strings.Contains(why, tc.want) {
				t.Errorf("checkFinish(%s) = %q, %v; want %q", tc.name, why, err, tc.want)
			}
		})
	}
}

// TestCheckingFullTierCommandEnforcedAtLanding (I3) verifies [gates].full in
// .spindle.toml runs in Checking and blocks candidates that fail it.
func TestCheckingFullTierCommandEnforcedAtLanding(t *testing.T) {
	t.Parallel()
	w := newWorld(t,
		controlFile, control+"\n[gates]\nfull = \"grep -qx ok app.txt\"\n",
		"app.txt", "ok\n",
	)
	w.play("a",
		w.script([]fake.Step{fake.Commit("app.txt", "broken\n")}, w.finish("app")),
		w.script([]fake.Step{fake.Commit("a.txt", "work\n"), fake.Commit("app.txt", "ok\n")}, w.finish("app")),
	)
	w.add(plan{id: "a", touches: "**"})
	w.serve()
	w.openPull("a")
	if len(w.runs("a")) != 2 {
		t.Errorf("expected [gates].full to reject first attempt and pass second, got %d sessions", len(w.runs("a")))
	}
}

// TestBuilderSessionConfinementAndPreToolUse (I2) verifies a builder session
// cannot bypass forUser by cd-ing to the main checkout, and PreToolUse refuses
// stale sessions without a hook proof and privileged commands.
func TestBuilderSessionConfinementAndPreToolUse(t *testing.T) {
	w := newWorld(t, "app.txt", "ok\n")
	w.play("a", w.held(commit("1.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	w.serve()
	r := w.reaches("a", lifecycle.Building)

	// Builder session ID set in env, but Repo opened in main checkout (cd outside worktree)!
	t.Setenv("CLAUDE_CODE_SESSION_ID", r.Session.ID)
	mainRepo := w.open()
	err := mainRepo.forUserNamed(context.Background(), os.Getenv, "gate approve", "")
	if err == nil || !strings.Contains(err.Error(), "gate approve is for the user only") {
		t.Fatalf("expected refusal naming gate approve even from main checkout, got %v", err)
	}
	if _, err := mainRepo.GateAdd(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "gate add is for the user only") {
		t.Fatalf("expected GateAdd refusal from builder session, got %v", err)
	}

	// PreToolUse refuses privileged command from builder session in main checkout.
	refusal, err := mainRepo.PreToolUse(context.Background(), os.Getenv, "spindle gate approve foo", nil)
	if err != nil || !strings.Contains(refusal, "cannot run") {
		t.Fatalf("PreToolUse privileged cmd: refusal=%q err=%v", refusal, err)
	}

	// PreToolUse in task worktree refuses stale session without hook proof for current nonce.
	wtRepo := w.openIn(r.Worktree)
	staleEnv := func(k string) string {
		if k == "FAKE_SESSION_ID" {
			return "stale-session-999"
		}
		return ""
	}
	// Fake harness uses FAKE_SESSION_ID? Check via fake.SessionID env: test with payload or registered env.
	refusal, err = wtRepo.PreToolUse(context.Background(), func(k string) string {
		if k == "SPINDLE_FAKE_SESSION" {
			return "stale-session-999"
		}
		return staleEnv(k)
	}, "ls", []byte(`{"session_id":"stale-session-999"}`))
	if err != nil || !strings.Contains(refusal, "no hook proof") {
		t.Fatalf("PreToolUse stale session: refusal=%q err=%v", refusal, err)
	}
	// Proven session IS allowed for ordinary commands.
	refusal, err = wtRepo.PreToolUse(context.Background(), os.Getenv, "go test ./...", []byte(`{"session_id":"`+r.Session.ID+`"}`))
	if err != nil || refusal != "" {
		t.Fatalf("PreToolUse proven session ordinary cmd: refusal=%q err=%v", refusal, err)
	}
}

// TestBrokenMainAutoUnblocksAcrossRestart (I5) verifies that a task blocked by
// EventMainBroken remembers BlockedCommit and unblocks automatically when trunk
// is fixed while serve is stopped and then restarted.
func TestBrokenMainAutoUnblocksAcrossRestart(t *testing.T) {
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
+bad
`)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	stop := w.serve()
	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventMainBroken || r.BlockedCommit == "" {
		t.Fatalf("expected main_broken with BlockedCommit, got %+v", r)
	}
	stop()
	// Fix trunk while serve is down!
	w.push("app.txt", "ok\n")
	w.serve()
	w.openPull("a")
}

// TestUnrelatedGateDoesNotRestartMergeReady (M3) verifies that approving a
// blocking gate whose inputs do not match a MergeReady candidate does NOT
// trigger gates_changed.
func TestUnrelatedGateDoesNotRestartMergeReady(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n", "docs/readme.txt", "hi\n")
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", touches: "a.txt"})
	w.serve()
	firstPR := w.openPull("a")

	// Add a blocking gate that only watches docs/readme.txt (unrelated to a.txt).
	w.addGateOnTrunk("docs-only", `
rule   = "docs/readme.txt must say hi"
source = "test"
owner  = "team"
cmd    = "grep -qx hi docs/readme.txt"
inputs = ["docs/readme.txt"]
blocks = "yes"
`, `diff --git a/docs/readme.txt b/docs/readme.txt
--- a/docs/readme.txt
+++ b/docs/readme.txt
@@ -1 +1 @@
-hi
+bye
`)
	w.fetch()
	w.when("a", "stays in MergeReady with original PR", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref == firstPR.URL
	})
	if slices.Contains(w.rows("a"), "merge_ready/gates_changed") {
		t.Errorf("unrelated gate triggered gates_changed: %v", w.rows("a"))
	}
}

// TestGateRunDoesNotDirtyWorkingTree (M1) verifies GateRun stores last-green
// under <git-dir>/spindle/ rather than creating untracked .spindle/ files in
// the main checkout.
func TestGateRunDoesNotDirtyWorkingTree(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "app.txt", "ok\n")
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
-ok
+bad
`)
	rep, _, _, err := w.open().GateRun(context.Background(), gate.TierFull)
	if err != nil || !rep.BlockingPassed() {
		t.Fatalf("GateRun: %+v, %v", rep, err)
	}
	if statusOut := strings.TrimSpace(w.git("status", "--porcelain")); statusOut != "" {
		t.Errorf("GateRun dirtied working tree:\n%s", statusOut)
	}
}

type recordingGateRunner struct {
	run func(ctx context.Context, c gate.Command) (gate.Exit, error)
}

func (r recordingGateRunner) Run(ctx context.Context, c gate.Command) (gate.Exit, error) {
	return r.run(ctx, c)
}

// TestFullTierQueuesBehindHeavyGateSlotWithoutBurningTimeout verifies that
// full-tier gates acquire the Spindle-owned heavy-gate slot BEFORE starting
// the per-gate execution timer/timeout, and receive SPINDLE_TASK_PRIORITY and
// SPINDLE_WORKERS.
func TestFullTierQueuesBehindHeavyGateSlotWithoutBurningTimeout(t *testing.T) {
	origAcquire := acquireHeavyGateSlot
	t.Cleanup(func() { acquireHeavyGateSlot = origAcquire })

	slotEntered := make(chan struct{})
	slotReleaseWait := make(chan struct{})
	var slotName string
	slotReleased := false

	acquireHeavyGateSlot = func(ctx context.Context, name string, maxSlots int) (func(), error) {
		slotName = name
		close(slotEntered)
		select {
		case <-slotReleaseWait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return func() { slotReleased = true }, nil
	}

	var (
		gotCmd  gate.Command
		ranWhen time.Time
	)
	runner := withGateBudget(recordingGateRunner{
		run: func(ctx context.Context, c gate.Command) (gate.Exit, error) {
			ranWhen = time.Now()
			gotCmd = c
			return gate.Exit{Code: 0}, nil
		},
	}, jobs.Budget{Priority: jobs.PriorityHigh, Workers: 3})

	logPath := filepath.Join(t.TempDir(), "tier-full.log")
	checkout := gate.Checkout{Dir: t.TempDir(), Commit: "deadbeef"}

	done := make(chan struct{})
	var (
		res gate.Result
		err error
	)
	go func() {
		defer close(done)
		res, err = runTierGateCmd(context.Background(), runner, checkout, gate.TierFull, "echo ok", nil, logPath)
	}()

	<-slotEntered
	// Hold the slot for 120ms; r.Run must not start while queued and res.Took
	// must not include this queue wait time.
	waitStart := time.Now()
	time.Sleep(120 * time.Millisecond)
	if !ranWhen.IsZero() {
		t.Fatal("gate runner started before heavy-gate slot was acquired")
	}
	releaseTime := time.Now()
	close(slotReleaseWait)
	<-done

	if err != nil {
		t.Fatalf("runTierGateCmd: %v", err)
	}
	if slotName != "full" {
		t.Errorf("slotName = %q, want full", slotName)
	}
	if !slotReleased {
		t.Error("heavy-gate slot was not released after full-tier gate finished")
	}
	if ranWhen.Before(releaseTime) {
		t.Errorf("gate ran at %v before slot release at %v", ranWhen, releaseTime)
	}
	if queueWait := releaseTime.Sub(waitStart); res.Took >= queueWait {
		t.Errorf("res.Took (%v) appears to include queue wait (%v); execution timer must start after slot acquisition", res.Took, queueWait)
	}
	if gotCmd.Limit != 30*time.Minute {
		t.Errorf("gotCmd.Limit = %v, want 30m", gotCmd.Limit)
	}
	if !slices.Contains(gotCmd.Env, jobs.EnvTaskPriority+"=high") {
		t.Errorf("missing %s=high in %v", jobs.EnvTaskPriority, gotCmd.Env)
	}
	if !slices.Contains(gotCmd.Env, jobs.EnvWorkers+"=3") {
		t.Errorf("missing %s=3 in %v", jobs.EnvWorkers, gotCmd.Env)
	}
}

// TestFastTierBypassesHeavyGateSlot verifies that fast edited and affected
// tiers do not queue behind the heavy full-tier gate slot.
func TestFastTierBypassesHeavyGateSlot(t *testing.T) {
	origAcquire := acquireHeavyGateSlot
	t.Cleanup(func() { acquireHeavyGateSlot = origAcquire })

	acquireHeavyGateSlot = func(ctx context.Context, name string, maxSlots int) (func(), error) {
		t.Fatalf("fast tier unexpectedly acquired heavy-gate slot %q", name)
		return func() {}, nil
	}

	runner := withGateBudget(recordingGateRunner{
		run: func(ctx context.Context, c gate.Command) (gate.Exit, error) {
			if !slices.Contains(c.Env, jobs.EnvTaskPriority+"=normal") {
				t.Errorf("missing %s=normal in %v", jobs.EnvTaskPriority, c.Env)
			}
			wantWorkers := jobs.EnvWorkers + "=" + strconv.Itoa(jobs.DefaultWorkers())
			if !slices.Contains(c.Env, wantWorkers) {
				t.Errorf("missing %s in %v", wantWorkers, c.Env)
			}
			return gate.Exit{Code: 0}, nil
		},
	}, jobs.DefaultBudget(jobs.PriorityNormal))

	checkout := gate.Checkout{Dir: t.TempDir(), Commit: "deadbeef"}
	for _, tier := range []gate.Tier{gate.TierEdited, gate.TierAffected} {
		logPath := filepath.Join(t.TempDir(), "tier-"+string(tier)+".log")
		res, err := runTierGateCmd(context.Background(), runner, checkout, tier, "echo fast", []string{"a.go"}, logPath)
		if err != nil || res.Outcome != gate.Passed {
			t.Fatalf("tier %s: res=%+v err=%v", tier, res, err)
		}
	}
}

// verifyFullTierGateContract checks the three observable invariants for a
// full-tier gate invocation:
//  1. Heavy-gate slot "full" is acquired before runner execution and released after.
//  2. Execution duration (res.Took) excludes queue wait time.
//  3. Task priority and machine-sized workers reach the subprocess environment.
func verifyFullTierGateContract(
	t *testing.T,
	taskBudget jobs.Budget,
	invoke func(ctx context.Context, r gate.Runner, c gate.Checkout, logPath string) (gate.Result, error),
) error {
	t.Helper()
	origAcquire := acquireHeavyGateSlot
	defer func() { acquireHeavyGateSlot = origAcquire }()

	slotAcquired := false
	slotReleased := false
	slotEntered := make(chan struct{})
	slotReleaseWait := make(chan struct{})
	acquireHeavyGateSlot = func(ctx context.Context, name string, maxSlots int) (func(), error) {
		if name != "full" {
			return nil, fmt.Errorf("unexpected slot name %q", name)
		}
		slotAcquired = true
		close(slotEntered)
		select {
		case <-slotReleaseWait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return func() { slotReleased = true }, nil
	}

	var (
		gotCmd  gate.Command
		ranWhen time.Time
	)
	runner := withGateBudget(recordingGateRunner{
		run: func(ctx context.Context, c gate.Command) (gate.Exit, error) {
			ranWhen = time.Now()
			gotCmd = c
			return gate.Exit{Code: 0}, nil
		},
	}, taskBudget)

	checkout := gate.Checkout{Dir: t.TempDir(), Commit: "deadbeef"}
	logPath := filepath.Join(t.TempDir(), "tier-full.log")

	const queueHold = 100 * time.Millisecond
	done := make(chan struct{})
	var (
		res gate.Result
		err error
	)
	go func() {
		defer close(done)
		res, err = invoke(context.Background(), runner, checkout, logPath)
	}()

	var waitStart, releaseTime time.Time
	select {
	case <-slotEntered:
		waitStart = time.Now()
		time.Sleep(queueHold)
		if !ranWhen.IsZero() {
			close(slotReleaseWait)
			<-done
			return fmt.Errorf("gate runner started before heavy-gate slot was acquired")
		}
		releaseTime = time.Now()
		close(slotReleaseWait)
		<-done
	case <-done:
		return fmt.Errorf("heavy-gate slot was not acquired before gate execution")
	}

	if err != nil {
		return fmt.Errorf("invoke returned error: %w", err)
	}
	if !slotAcquired || !slotReleased {
		return fmt.Errorf("slot lifecycle broken: acquired=%v released=%v", slotAcquired, slotReleased)
	}
	if ranWhen.Before(releaseTime) {
		return fmt.Errorf("gate ran before slot release")
	}
	if queueWait := releaseTime.Sub(waitStart); res.Took >= queueWait {
		return fmt.Errorf("res.Took (%v) includes queue wait (%v)", res.Took, queueWait)
	}
	wantPrio := jobs.EnvTaskPriority + "=" + string(taskBudget.Priority)
	if !slices.Contains(gotCmd.Env, wantPrio) {
		return fmt.Errorf("missing %s in %v", wantPrio, gotCmd.Env)
	}
	wantWorkers := jobs.EnvWorkers + "=" + strconv.Itoa(taskBudget.Workers)
	if !slices.Contains(gotCmd.Env, wantWorkers) {
		return fmt.Errorf("missing %s in %v", wantWorkers, gotCmd.Env)
	}
	return nil
}

// TestFullTierGateContractPositiveAndPlantedNegativeControls verifies both the
// positive control (real runTierGateCmd with an urgent task when parent env has
// SPINDLE_TASK_PRIORITY=normal) and preserved planted negative controls
// proving the contract fails when slot queueing, priority propagation, or
// post-slot timing is broken.
func TestFullTierGateContractPositiveAndPlantedNegativeControls(t *testing.T) {
	t.Setenv(jobs.EnvTaskPriority, string(jobs.PriorityNormal))
	urgentBudget := jobs.Budget{Priority: jobs.PriorityUrgent, Workers: 3}

	// Positive control: real dispatch wiring must pass.
	if err := verifyFullTierGateContract(t, urgentBudget, func(ctx context.Context, r gate.Runner, c gate.Checkout, logPath string) (gate.Result, error) {
		return runTierGateCmd(ctx, r, c, gate.TierFull, "echo ok", nil, logPath)
	}); err != nil {
		t.Fatalf("positive control failed: %v", err)
	}

	// Planted negative control 1: slot acquisition omitted.
	errNoSlot := verifyFullTierGateContract(t, urgentBudget, func(ctx context.Context, r gate.Runner, c gate.Checkout, logPath string) (gate.Result, error) {
		exit, err := r.Run(ctx, gate.Command{Line: "echo ok", Dir: c.Dir, Limit: 30 * time.Minute, Log: logPath})
		return gate.Result{Outcome: gate.Passed, Exit: exit}, err
	})
	if errNoSlot == nil || !strings.Contains(errNoSlot.Error(), "heavy-gate slot was not acquired") {
		t.Fatalf("planted negative control (missing slot) = %v, want slot-not-acquired failure", errNoSlot)
	}

	// Planted negative control 2: task priority overwritten with parent env normal.
	errBadPrio := verifyFullTierGateContract(t, urgentBudget, func(ctx context.Context, r gate.Runner, c gate.Checkout, logPath string) (gate.Result, error) {
		release, err := acquireHeavyGateSlot(ctx, "full", 0)
		if err != nil {
			return gate.Result{}, err
		}
		defer release()
		start := time.Now()
		// Bypass budgetGateRunner and hardcode normal priority.
		inner := r.(budgetGateRunner).inner
		exit, err := inner.Run(ctx, gate.Command{
			Line:  "echo ok",
			Dir:   c.Dir,
			Env:   jobs.ApplyEnv(nil, jobs.Budget{Priority: jobs.PriorityNormal, Workers: 3}),
			Limit: 30 * time.Minute,
			Log:   logPath,
		})
		return gate.Result{Outcome: gate.Passed, Exit: exit, Took: time.Since(start)}, err
	})
	if errBadPrio == nil || !strings.Contains(errBadPrio.Error(), "missing "+jobs.EnvTaskPriority+"=urgent") {
		t.Fatalf("planted negative control (overwritten priority) = %v, want priority-mismatch failure", errBadPrio)
	}

	// Planted negative control 3: execution timer started before slot acquisition.
	errBurnedTimer := verifyFullTierGateContract(t, urgentBudget, func(ctx context.Context, r gate.Runner, c gate.Checkout, logPath string) (gate.Result, error) {
		start := time.Now() // planted defect: timer started before slot wait
		release, err := acquireHeavyGateSlot(ctx, "full", 0)
		if err != nil {
			return gate.Result{}, err
		}
		defer release()
		exit, err := r.Run(ctx, gate.Command{Line: "echo ok", Dir: c.Dir, Limit: 30 * time.Minute, Log: logPath})
		return gate.Result{Outcome: gate.Passed, Exit: exit, Took: time.Since(start)}, err
	})
	if errBurnedTimer == nil || !strings.Contains(errBurnedTimer.Error(), "includes queue wait") {
		t.Fatalf("planted negative control (timer before slot) = %v, want queue-wait failure", errBurnedTimer)
	}
}
