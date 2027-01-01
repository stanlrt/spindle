package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Crash #1: A spec change arriving while setup runs must be written to
// .spindle/task/ before the session starts and never be marked delivered with
// the old spec on disk.
func TestStaleSpecDuringSlowSetup(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"while [ ! -e ../go ]; do sleep 0.02; done\"\n"+control)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", spec: "# OLD spec\n\n## Decisions\n\n- Old.\n"})
	w.serve()
	w.when("a", "runs setup", func(r lifecycle.Record) bool { return r.Setup.Group != 0 })
	// Replace spec.md while setup is still running.
	w.add(plan{id: "a", spec: "# NEW spec\n\n## Decisions\n\n- New.\n"})
	w.when("a", "notes the new spec", func(r lifecycle.Record) bool { return len(r.Undelivered()) == 1 })
	write(t, filepath.Join(filepath.Dir(w.worktree("a")), "go"), "")
	w.openPull("a")
	got, err := os.ReadFile(inWorkspace(w.worktree("a"), taskCopy, "spec.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# NEW spec\n\n## Decisions\n\n- New.\n" {
		t.Errorf(".spindle/task/spec.md = %q, want # NEW spec", got)
	}
}

// Crash #2: Refusing a retry launch (e.g. profile vanished after a crash before
// hook proof) must still stop the old session and keep the slot until stopped.
func TestRefusedLaunchStopsOldSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 1\n\n[profiles.big]\nharness = \"fake\"\n[profiles.special]\nharness = \"fake\"\n")
	w.play("a", fake.Script{Steps: []fake.Step{fake.HangForever()}})
	w.play("b", w.builds("b"))
	w.add(plan{id: "a", more: "profile = \"special\"\n"})
	p := w.spawn("after launch: start the session #1")
	if !p.reached() {
		t.Fatal("serve did not start a")
	}
	p.kill()
	// Remove profile "special" from .spindle.toml while serve is down, and add b.
	w.push(controlFile, "max_tasks = 1\n\n[profiles.big]\nharness = \"fake\"\n")
	w.git("fetch", "-q")
	w.add(plan{id: "b"})
	w.serve()
	w.openPull("b")
	runsA := w.runs("a")
	if len(runsA) != 1 || runsA[0].Ended.IsZero() {
		t.Fatalf("old session of a still lives: %+v", runsA)
	}
	runsB := w.runs("b")
	if len(runsB) != 1 || runsA[0].Ended.After(runsB[0].Started) {
		t.Errorf("b started at %v before a ended at %v", runsB[0].Started, runsA[0].Ended)
	}
}

// Crash #3: Existing sessions must be stopped before setup runs, and
// setup_failed must never leave a live session unwatched.
func TestSetupStopsOldSessionFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	// Add a failing setup command and send reply --now.
	w.push(controlFile, "setup = \"exit 7\"\n"+control)
	w.fetch()
	w.reply("a", lifecycle.Reply{Text: "redo", Now: true})
	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventSetupFailed {
		t.Fatalf("blocked by %s: %s", r.BlockedBy, r.Reason)
	}
	w.when("a", "has no pending effects", func(r lifecycle.Record) bool { return len(r.Effects) == 0 })
	if runs := w.runs("a"); len(runs) != 1 || runs[0].Ended.IsZero() {
		t.Errorf("old session survived setup_failed: %+v", runs)
	}
}

// Crash #4: A daemon started with setsid by setup or a git hook must not
// inherit the child lock fd and block later setup/cleanup.
func TestDaemonStartedBySetupDoesNotBlockCleanup(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"setsid sleep 30 >/dev/null 2>&1 </dev/null &\"\n"+control)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.merge("a")
	w.gone("a")
}

func TestDaemonStartedByGitHookDoesNotBlockSetup(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "setup = \"echo ok\"\n"+control)
	hook := filepath.Join(w.Repo, ".git", "hooks", "post-checkout")
	write(t, hook, "#!/bin/sh\nsetsid sleep 30 >/dev/null 2>&1 </dev/null &\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.merge("a")
	w.gone("a")
}

// Crash #5: A failed fetch at startup is no answer from the server, so serve
// must not dispatch tasks from a stale local trunk during an outage.
func TestStartDuringServerOutageWaitsForFirstFetch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	// Take the git remote offline before serve starts.
	off := w.Server.Repo + ".off"
	if err := os.Rename(w.Server.Repo, off); err != nil {
		t.Fatal(err)
	}
	w.serve()
	time.Sleep(5 * w.Limits.Server)
	if n := len(w.runs("a")); n != 0 {
		t.Fatalf("a started %d sessions during server outage", n)
	}
	w.mu.Lock()
	logged := strings.Join(w.logs, "\n")
	w.mu.Unlock()
	if !strings.Contains(logged, "waits for the first answer of the server") {
		t.Errorf("log missing outage wait reason:\n%s", logged)
	}
	// Restore remote; task starts and finishes.
	if err := os.Rename(off, w.Server.Repo); err != nil {
		t.Fatal(err)
	}
	w.openPull("a")
}

// Crash #6: Deleting a task folder from trunk without a closing line blocks the
// task with folder_gone, and Cancel closes it cleanly with NoBlob.
func TestFolderVanishedWithoutClosingLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.openPull("a")
	// Remove docs/spindle/tasks/a without writing a closing line.
	other := filepath.Join(t.TempDir(), "other")
	testutil.RunGit(t, w.Repo, "clone", "-q", w.Server.Repo, other)
	testutil.RunGit(t, other, "rm", "-q", "-r", "docs/spindle/tasks/a")
	testutil.RunGit(t, other, "commit", "-q", "-m", "drop task folder")
	testutil.RunGit(t, other, "push", "-q", "origin", "HEAD:main")
	r := w.reaches("a", lifecycle.Blocked)
	if r.BlockedBy != lifecycle.EventFolderGone || !strings.Contains(r.Reason, "spindle task cancel a") {
		t.Fatalf("blocked by %s: %q", r.BlockedBy, r.Reason)
	}
	// Cancel must write a cancelled closing line without blobs; cleanup keeps
	// the unlanded commit until the user drops the branch and cancels again.
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel vanished task: %v", err)
	}
	r = w.when("a", "is cancelled and keeps unlanded commits", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Cancelled && strings.Contains(r.Kept, "commits that are not on trunk")
	})
	w.git("worktree", "remove", "--force", w.worktree("a"))
	w.git("branch", "-q", "-D", "spindle/a")
	if out, err := w.open().Cancel(context.Background(), "a"); err != nil || out != CleanupQueued {
		t.Fatalf("retry cleanup = %v, %v", out, err)
	}
	w.gone("a")
}

// Crash #7: Stopping serve in the middle of removing a large worktree must not
// leave a half-deleted worktree that looks like uncommitted work on restart.
func TestStopDuringWorktreeRemoval(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.openPull("a")
	stop()
	// Simulate an interrupted removal after atomic rename: move worktree to .removing.
	wt := w.worktree("a")
	trash := wt + removingSuffix
	if err := os.Rename(wt, trash); err != nil {
		t.Fatal(err)
	}
	w.merge("a")
	w.serve()
	w.gone("a")
	if exists(trash) {
		t.Errorf("trash folder %s still exists after cleanup", trash)
	}
}

// Crash #8: Cancelling a task with an unreadable record sets it aside, stops
// its live session, cleans up, and frees its slot.
func TestUnreadableRecordCancelledCleansUpAndFreesSlot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 1\n\n[profiles.big]\nharness = \"fake\"\n")
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.play("b", w.builds("b"))
	w.add(plan{id: "a"}, plan{id: "b"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	stop()
	// Corrupt a's record to schema 99.
	recPath := filepath.Join(w.Repo, ".git", "spindle", "tasks", "a.json")
	if err := os.WriteFile(recPath, []byte(`{"schema":99,"task":"a"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatalf("Cancel unreadable: %v", err)
	}
	w.serve()
	w.gone("a")
	w.openPull("b")
	if runs := w.runs("a"); len(runs) != 1 || runs[0].Ended.IsZero() {
		t.Errorf("session of cancelled unreadable task still lives: %+v", runs)
	}
	copies, err := w.open().store.SetAside()
	if err != nil || len(copies) != 1 || copies[0].Task != "a" {
		t.Errorf("set aside = %+v, %v", copies, err)
	}
}

// Crash #9: A transient git error during lease expiry check must neither expire
// the lease nor kill the session.
func TestLeaseCheckSurvivesTransientGitError(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.Retry = time.Minute
	w.save()
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	// Make .git/index temporarily unreadable so git status fails once.
	gitDir := strings.TrimSpace(testutil.RunGit(t, w.worktree("a"), "rev-parse", "--git-dir"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(w.worktree("a"), gitDir)
	}
	idx := filepath.Join(gitDir, "index")
	if err := os.Chmod(idx, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(idx, 0o644) })
	w.later(time.Hour + time.Second)
	w.until("git error is logged", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.ContainsFunc(w.logs, func(l string) bool { return strings.Contains(l, "files of a:") })
	})
	time.Sleep(5 * w.Limits.Pass)
	if r := w.record("a"); r.State != lifecycle.Building || r.Attempt != 1 {
		t.Fatalf("transient git error ended lease: state=%s attempt=%d", r.State, r.Attempt)
	}
	// Restore readability and touch a file: after Retry, lease renews cleanly.
	if err := os.Chmod(idx, 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(w.worktree("a"), "alive.txt"), "still working\n")
	w.later(w.Limits.Retry + time.Second)
	w.when("a", "renews its lease", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Building && r.Lease.Ends.After(w.open().Now())
	})
	if len(w.runs("a")) != 1 {
		t.Errorf("expected 1 session, got %d", len(w.runs("a")))
	}
}

// Crash #10: A cut line without a trailing newline in seen.jsonl must not spoil
// the next hook proof written by appendProof.
func TestCutProofLineHealedByAppendProof(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ws := filepath.Join(dir, ".spindle")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write a partial JSON line with no trailing newline.
	if err := os.WriteFile(filepath.Join(ws, seenFile), []byte(`{"nonce":"old","sess`), 0o644); err != nil {
		t.Fatal(err)
	}
	want := lifecycle.Proof{Nonce: "n1", Session: "s1"}
	if err := appendProof(dir, proof{Proof: want, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err := readProofs(dir, "n1")
	if err != nil || !slices.Equal(got, []lifecycle.Proof{want}) {
		t.Errorf("readProofs = %+v, %v; want [%+v]", got, err, want)
	}
}

// Spec #2: followSpec runs before noteClaim so a same-pass spec change + block
// claim or finish claim (with a new accept rule) routes to correction, and
// closed_on_main runs across all tasks before harness failures.
func TestPassOrderingSpecBeforeClaim(t *testing.T) {
	t.Run("spec change and block claim in same pass", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.play("a", w.held(commit("a.txt"), w.block("stuck?")), w.builds("a"))
		w.add(plan{id: "a", spec: "# V1\n\n## Decisions\n\n- V1.\n"})
		stop := w.serve()
		w.reaches("a", lifecycle.Building)
		stop()
		// Both a block claim and a spec change happen while serve is down.
		w.release("a")
		w.until("a claims block", func() bool { return w.claims() == 1 })
		w.add(plan{id: "a", spec: "# V2\n\n## Decisions\n\n- V2.\n"})
		w.git("fetch", "-q")
		w.serve()
		// followSpec must run before noteClaim, routing to block_claimed/correction
		// (Starting -> second session -> MergeReady), NOT stranding in Blocked.
		w.openPull("a")
		if !slices.Contains(w.rows("a"), "building/block_claimed/correction") {
			t.Errorf("rows = %v, want building/block_claimed/correction", w.rows("a"))
		}
	})

	t.Run("new accept rule and finish claim in same pass", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		report2 := "summary = \"does it\"\ninterface = \"x\"\nnot_done = \"None\"\n\n" +
			"[[evidence]]\nrule = \"it works\"\nproof = \"ran it\"\n\n" +
			"[[evidence]]\nrule = \"new rule\"\nproof = \"checked\"\n"
		w.play("a",
			w.held(commit("a.txt"), w.finish("x")),
			w.script([]fake.Step{fake.Write(reportFile, report2), fake.Claim(w.spindle("task", "finish", "--report", reportFile)...), w.hookStop()}),
		)
		w.add(plan{id: "a"})
		stop := w.serve()
		w.reaches("a", lifecycle.Building)
		stop()
		// Builder finishes under old spec; user adds a new [[accept]] rule before serve returns.
		w.release("a")
		w.until("a claims finish", func() bool { return w.claims() == 1 })
		dir := plan{id: "a"}.write(t)
		tomlPath := filepath.Join(dir, "task.toml")
		orig, err := os.ReadFile(tomlPath)
		if err != nil {
			t.Fatal(err)
		}
		write(t, tomlPath, string(orig)+"\n[[accept]]\nrule = \"new rule\"\ncheck = \"true\"\n")
		if _, err := w.open().Add(context.Background(), AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
			t.Fatal(err)
		}
		w.git("fetch", "-q")
		w.serve()
		w.openPull("a")
		if !slices.Contains(w.rows("a"), "building/finish_claimed/correction") {
			t.Errorf("rows = %v, want building/finish_claimed/correction (no nudge burned)", w.rows("a"))
		}
		if slices.Contains(w.rows("a"), "building/claim_rejected/nudge") {
			t.Errorf("rows = %v: burned a nudge on newly added accept rule", w.rows("a"))
		}
	})
}

func TestPassOrderingClosedBeforeHarnessFailure(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a-bad"}, plan{id: "z-bad"})
	w.play("a-bad", w.script([]fake.Step{fake.HangForever()}))
	w.play("z-bad", w.script([]fake.Step{fake.HangForever()}))
	stop := w.serve()
	w.reaches("a-bad", lifecycle.Building)
	w.reaches("z-bad", lifecycle.Building)
	stop()
	// Put z-bad into Blocked (1 failure in Harnesses.Failures) and a-bad at Losses=1.
	store := w.open().store
	rZ, err := store.Record("z-bad")
	if err != nil {
		t.Fatal(err)
	}
	rZ.Counts.Losses = 1
	dataZ, _ := json.MarshalIndent(rZ, "", "  ")
	write(t, filepath.Join(w.Repo, ".git", "spindle", "tasks", "z-bad.json"), string(dataZ))
	if _, err := store.Apply("z-bad", lifecycle.Input{Event: lifecycle.EventSessionLost, Attempt: rZ.Attempt}); err != nil {
		t.Fatal(err)
	}
	if h := w.harness(); len(h.Failures) != 1 || h.Stopped() {
		t.Fatalf("expected 1 failure for z-bad, got %+v", h)
	}
	rA, _ := store.Record("a-bad")
	rA.Counts.Losses = 1
	dataA, _ := json.MarshalIndent(rA, "", "  ")
	write(t, filepath.Join(w.Repo, ".git", "spindle", "tasks", "a-bad.json"), string(dataA))
	// Cancel z-bad on trunk and fetch, then run ONE single note() pass where
	// both z-bad's closed_on_main and a-bad's session_lost arrive together.
	if _, err := w.open().Cancel(context.Background(), "z-bad"); err != nil {
		t.Fatal(err)
	}
	w.git("fetch", "-q")
	s, done, err := w.open().newServer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	s.looks.seen["a-bad"] = sighting{attempt: rA.Attempt, ref: ref(rA), Observation: session.Observation{State: session.Ended}, at: s.Now()}
	s.note()
	if h := w.harness(); h.Stopped() {
		t.Errorf("harness falsely stopped even though z-bad was closed in the same pass: %+v", h)
	}
}

// Spec #4: task add must validate profiles even when the binary has no adapter
// for the configured harness (as in the PR 1 binary with claude-code).
func TestAddValidatesProfileWithoutHarnessAdapter(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "") // defaults to claude-code, which is not registered
	o := w.options()
	o.Harnesses = map[string]session.Harness{} // no adapters registered
	r, err := Open(context.Background(), w.Repo, o)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Add(context.Background(), AddRequest{Dirs: []string{plan{id: "a", more: "profile = \"typo\"\n"}.write(t)}})
	var invalid *InvalidError
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), `"typo" is not in .spindle.toml`) {
		t.Errorf("got %v, want InvalidError for unknown profile", err)
	}
}

// Spec #6: Unknown harness in valid JSON attempt.json must not wedge launches
// or cleanup.
func TestCorruptAttemptHarnessDoesNotWedge(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{
		fake.Write(".spindle/attempt.json", `{"task":"a","attempt":1,"harness":"bogus","nonce":"x"}`),
		fake.End(),
	}), w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.merge("a")
	w.gone("a")
}

// Spec #7: A Planned task with an unknown profile records a Refusal and retries
// once per Retry, starting once the profile exists.
func TestPlannedUnknownProfileRecordsRefusal(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n[profiles.gpu]\nharness = \"fake\"\n")
	w.play("a", w.builds("a"))
	w.add(plan{id: "a", more: "profile = \"gpu\"\n"})
	// Remove profile "gpu" before serve runs.
	w.push(controlFile, control)
	w.git("fetch", "-q")
	w.serve()
	r := w.when("a", "records refusal on Planned", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Planned && strings.Contains(r.Refusal.Reason, `no profile "gpu"`)
	})
	f, err := w.open().store.Facts()
	if err != nil {
		t.Fatal(err)
	}
	if wait := r.Waiting(f); wait.For != lifecycle.ForPerson {
		t.Errorf("wait = %+v, want ForPerson", wait)
	}
	// Restore profile "gpu"; task dispatches and finishes after Retry.
	w.push(controlFile, "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n[profiles.gpu]\nharness = \"fake\"\n")
	w.later(w.Limits.Retry + time.Second)
	w.openPull("a")
}

// Spec #8: A Prepare refusal before Launched must not increment Attempt or set
// Repeated on messages.
func TestPrepareRefusalDoesNotCorruptRepeated(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	var failPrepare atomic.Bool
	failPrepare.Store(true)
	o := w.options()
	origBig := o.Executors["big"]
	o.Executors["big"] = func(p Profile) executor.Executor {
		return failingExecutor{base: origBig(p), fail: &failPrepare}
	}
	r, err := Open(context.Background(), w.Repo, o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	w.when("a", "records Prepare refusal", func(r lifecycle.Record) bool {
		return strings.Contains(r.Refusal.Reason, "prepare refused")
	})
	if rec := w.record("a"); rec.Attempt != 0 {
		t.Errorf("Attempt = %d after Prepare refusal, want 0", rec.Attempt)
	}
	failPrepare.Store(false)
	w.later(w.Limits.Retry + time.Second)
	w.openPull("a")
}

type failingExecutor struct {
	base executor.Executor
	fail *atomic.Bool
}

func (f failingExecutor) Prepare(a executor.Assignment) (session.Launch, error) {
	if f.fail.Load() {
		return session.Launch{}, errors.New("prepare refused")
	}
	return f.base.Prepare(a)
}

func (f failingExecutor) MayFinish(a executor.Assignment) error { return f.base.MayFinish(a) }

// Spec #9: Retried Publish checks whether an already-built Candidate now
// conflicts with trunk instead of pushing a broken PR.
func TestPublishChecksConflictOnStaleCandidate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.script([]fake.Step{fake.Commit("app.txt", "mine\n")}, w.finish("x")))
	w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: "git merge", Scripts: []fake.Script{w.script([]fake.Step{
		fake.Exec("git", "merge", "-q", "origin/main"), fake.Write("app.txt", "both\n"),
		fake.Exec("git", "commit", "-q", "-a", "-m", "merge"),
	}, w.finish("x"))}})
	w.add(plan{id: "a", touches: "app.txt"})
	p := w.spawn("before publish: publish the candidate #1")
	if !p.reached() {
		t.Fatal("serve did not reach publish")
	}
	p.kill()
	// Trunk moves into conflict after Built was recorded but before Publish ran.
	w.push("app.txt", "theirs\n")
	w.serve()
	w.when("a", "resolves conflict and publishes", func(r lifecycle.Record) bool {
		return r.Attempt == 2 && r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	if pulls := w.pulls("a"); len(pulls) != 1 {
		t.Errorf("pushed conflicting stale candidate: %d pulls, want 1", len(pulls))
	}
}

// Spec #10: endSessions stops background sessions even when a human's terminal
// session is also in the worktree and returns ErrInTerminal.
func TestEndSessionsStopsBackgroundAlongsideTerminal(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	wt := t.TempDir()
	h := fake.Connect(w.Harness)
	w.fake.Play(fake.Rule{Dir: wt, Scripts: []fake.Script{
		{Steps: []fake.Step{fake.HangForever()}},
	}})
	termRef := w.fake.OpenInTerminal(wt)
	bgRef, err := h.Start(context.Background(), session.Launch{Dir: wt, Prompt: "bg"})
	if err != nil {
		t.Fatal(err)
	}
	j := &job{
		Repo:   w.open(),
		record: lifecycle.Record{Task: "a", Harness: fake.Name, Worktree: wt, Session: lifecycle.Session{Harness: fake.Name, ID: termRef.ID}},
	}
	err = j.endSessions(context.Background(), wt)
	var busy busyError
	if !errors.As(err, &busy) {
		t.Fatalf("endSessions = %v, want busyError", err)
	}
	obs, err := h.Observe(context.Background(), []session.Ref{bgRef, termRef})
	if err != nil {
		t.Fatal(err)
	}
	if obs[bgRef].State != session.Ended && obs[bgRef].State != session.Missing {
		t.Errorf("background session still running: %+v", obs[bgRef])
	}
}

// Spec #11: Open defaults nil Now & zero Limits without panicking, and Once
// does not execute passes after ctx cancellation.
func TestOpenDefaultsAndOnceCancelled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r, err := Open(context.Background(), w.Repo, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Now().IsZero() || r.Limits.Pass <= 0 {
		t.Errorf("defaults not populated: now=%v limits=%+v", r.Now(), r.Limits)
	}
	if err := r.Serve(context.Background()); err == nil || !strings.Contains(err.Error(), "Publisher") {
		t.Errorf("Serve without Publisher = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.open().Once(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Once on cancelled ctx = %v, want context.Canceled", err)
	}
}

// Spec #14: Unknown claim kind in claim.json is ignored rather than treated as
// block_claimed.
func TestUnknownClaimKindIgnored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(inWorkspace(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(dir, claimFile, claim{Claim: lifecycle.Claim{ID: "c1", Nonce: "n1", Session: "s1"}, Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := readClaim(dir); err != nil || ok {
		t.Errorf("unknown claim kind accepted: ok=%v err=%v", ok, err)
	}
	if err := writeFile(dir, claimFile, claim{Claim: lifecycle.Claim{ID: "c2", Nonce: "n1", Session: "s1"}, Kind: blocks, Text: "   "}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := readClaim(dir); err != nil || ok {
		t.Errorf("blank block claim accepted: ok=%v err=%v", ok, err)
	}
}

// Spec #15: SessionStart rejects empty SessionID and includes role and state.
func TestSessionStartRoleStateAndEmptyID(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})
	w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
	if err := os.MkdirAll(inWorkspace(w.worktree("a")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(w.worktree("a"), attemptFile, attempt{
		Task: "a", Attempt: 1, Harness: fake.Name, Role: "reviewer", Nonce: "n1",
	}); err != nil {
		t.Fatal(err)
	}
	r := w.openIn(w.worktree("a"))
	if _, err := r.SessionStart(context.Background(), []byte(`{"session_id":""}`)); err == nil {
		t.Error("empty session_id accepted")
	}
	text, err := r.SessionStart(context.Background(), []byte(`{"session_id":"s1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "reviewer of the task a (planned)") {
		t.Errorf("SessionStart text = %q, want role and state", text)
	}
}

// Spec #16: forUser refuses commands in a task worktree even before
// attempt.json exists or when damaged, and Cancel on a cleaned-up closed task
// returns *lifecycle.Refusal.
func TestForUserBeforeAttemptJSONAndCancelClosedRefusal(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.add(plan{id: "a"})
	w.git("worktree", "add", "-q", "-b", "spindle/a", w.worktree("a"), "origin/main")
	// Before attempt.json exists:
	inWT := w.openIn(w.worktree("a"))
	var refusal *lifecycle.Refusal
	if _, err := inWT.Cancel(context.Background(), "a"); !errors.As(err, &refusal) {
		t.Errorf("Cancel in worktree before attempt.json: got %v, want *lifecycle.Refusal", err)
	}
	// With damaged attempt.json:
	write(t, inWorkspace(w.worktree("a"), attemptFile), "{bad")
	if _, err := inWT.Reply(context.Background(), "a", lifecycle.Reply{Text: "x"}); !errors.As(err, &refusal) {
		t.Errorf("Reply in worktree with damaged attempt.json: got %v, want *lifecycle.Refusal", err)
	}
	// Clean up worktree and cancel a cleanly, then cancel again once cleaned up.
	w.git("worktree", "remove", "--force", w.worktree("a"))
	w.git("branch", "-D", "spindle/a")
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	_, err := w.open().Cancel(context.Background(), "a")
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Why, "the task is closed") {
		t.Errorf("Cancel on cleaned-up closed task: got %v, want *lifecycle.Refusal", err)
	}
}

// Spec #17: Waiting tasks in Starting get free slots before Planned tasks;
// NoPrompt needs_input stops the harness; a held sweep is not starved when its
// holder finishes.
func TestSlotPriorityAndSweepAndNoPrompt(t *testing.T) {
	t.Run("waiting task takes slot before planned", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, controlFile, "max_tasks = 1\n\n[profiles.big]\nharness = \"fake\"\n")
		w.play("a", w.held(commit("a.txt"), w.block("question?")), w.builds("a"))
		w.play("b", w.held(commit("b.txt"), w.finish("b")))
		w.play("c", w.builds("c"))
		w.add(plan{id: "a"})
		w.serve()
		w.reaches("a", lifecycle.Building)
		w.release("a")
		w.reaches("a", lifecycle.Blocked)
		// Start b (takes the only slot), add c (Planned), and reply to a (waits in Starting).
		w.add(plan{id: "b"})
		w.reaches("b", lifecycle.Building)
		w.add(plan{id: "c"})
		w.reply("a", lifecycle.Reply{Text: "go"})
		w.reaches("a", lifecycle.Starting)
		// Release b -> slot frees -> a (waiting in Starting) must start before c (Planned)!
		w.release("b")
		w.openPull("b")
		w.openPull("a")
		runsA, runsC := w.runs("a"), w.runs("c")
		if len(runsA) < 2 {
			t.Fatalf("a runs = %d", len(runsA))
		}
		if len(runsC) > 0 && runsC[0].Started.Before(runsA[1].Started) {
			t.Errorf("planned c started at %v before waiting a resumed at %v", runsC[0].Started, runsA[1].Started)
		}
	})

	t.Run("needs_input without prompt stops harness", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.play("a", w.script([]fake.Step{fake.Ask("")}))
		w.play("b", w.script([]fake.Step{fake.Ask("")}))
		w.add(plan{id: "a"}, plan{id: "b"})
		w.serve()
		w.reaches("a", lifecycle.Blocked)
		w.reaches("b", lifecycle.Blocked)
		if h := w.harness(); !h.Stopped() {
			t.Errorf("two NoPrompt needs_input did not stop harness: %+v", h)
		}
	})

	t.Run("held sweep is not starved when holder finishes", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.play("a", w.script([]fake.Step{fake.HangForever()}))
		w.play("sweep", w.held(commit("sweep.txt"), w.finish("sweep")))
		w.play("z", w.builds("z"))
		w.add(plan{id: "a"})
		w.serve()
		w.reaches("a", lifecycle.Building)
		w.addSerial(plan{id: "sweep", touches: "**"}, plan{id: "z"})
		time.Sleep(4 * w.Limits.Pass)
		if len(w.runs("z")) != 0 {
			t.Fatal("z started while sweep was reserved")
		}
		// Close holder a without pausing in merge_ready; sweep must run before z.
		if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		w.gone("a")
		w.reaches("sweep", lifecycle.Building)
		time.Sleep(4 * w.Limits.Pass)
		if len(w.runs("z")) != 0 {
			t.Error("z started while sweep was building")
		}
		w.release("sweep")
		w.merge("sweep")
		w.gone("sweep")
		w.openPull("z")
	})
}

// Spec #20: realPath("") returns "".
func TestRealPathEmpty(t *testing.T) {
	if got := realPath(""); got != "" {
		t.Errorf("realPath(\"\") = %q, want \"\"", got)
	}
	if samePath(".", "") {
		t.Error("samePath(\".\", \"\") = true, want false")
	}
}

// Ensure land.ErrMerged during Withdraw fetches trunk and closes cleanly
// instead of blocking or leaving Kept.
func TestWithdrawErrMergedClosesCleanly(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	stop := w.serve()
	pull := w.openPull("a")
	stop()
	// Merge the PR and also reply to trigger Withdraw while serve was away.
	if err := w.Server.Merge(pull.URL); err != nil {
		t.Fatal(err)
	}
	w.reply("a", lifecycle.Reply{Text: "late comment"})
	w.serve()
	r := w.when("a", "closes as Done with undelivered correction", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Done && len(r.Effects) == 0
	})
	if r.Kept != "" {
		t.Errorf("Kept = %q, want empty (ErrMerged should not be kept)", r.Kept)
	}
	_ = land.ErrMerged
	_ = trunk.ErrNotOpen
}
