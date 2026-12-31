package dispatch

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/agy"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// One bad task is blocked and stops nobody. The second one in a row stops the
// harness, also for the next serve.
func TestTwoBadTasksStopTheHarness(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, "max_tasks = 3\n\n[profiles.big]\nharness = \"fake\"\n")
	dies := fake.Script{Steps: []fake.Step{fake.End()}}
	w.play("bad-1", dies)
	w.play("bad-2", dies)
	w.play("good-1", w.builds("good-1"))
	w.play("good-2", w.held(commit("good-2.txt"), w.finish("x")))
	w.play("late", w.builds("late"))
	w.add(plan{id: "bad-1"}, plan{id: "good-1"})
	stop := w.serve()
	w.reaches("bad-1", lifecycle.Blocked)
	w.merge("good-1") // the bad task does not stop the good one
	w.gone("good-1")

	w.add(plan{id: "good-2"})
	w.reaches("good-2", lifecycle.Building)
	// The claim of good-1 may have come after the first bad task. It ended the
	// row then.
	bad := []string{"bad-1", "bad-2"}
	w.add(plan{id: "bad-2"})
	w.reaches("bad-2", lifecycle.Blocked)
	if !w.harness().Stopped() {
		w.reply("bad-1", lifecycle.Reply{})
		w.until("the harness stops", func() bool { return w.harness().Stopped() })
	}
	stop()
	w.serve()
	w.add(plan{id: "late"})
	w.release("good-2")
	w.openPull("good-2") // a session at work goes on
	var named []string
	for _, f := range w.harness().Failures {
		named = append(named, f.Task)
		if !strings.Contains(f.Reason, "no session came up") {
			t.Errorf("the reason of %s is %q", f.Task, f.Reason)
		}
	}
	if slices.Sort(named); !slices.Equal(named, bad) {
		t.Errorf("the stop names %v, want %v", named, bad)
	}
	time.Sleep(5 * w.Limits.Pass)
	if n := len(w.runs("late")); n != 0 {
		t.Errorf("%d sessions started on the stopped harness", n)
	}

	// A reply starts only its own task. Its commit ends the stop.
	w.play("bad-2", w.builds("bad-2"))
	before := len(w.runs("bad-1"))
	w.reply("bad-2", lifecycle.Reply{})
	w.openPull("bad-2")
	w.openPull("late")
	if n := len(w.runs("bad-1")); n != before {
		t.Errorf("bad-1 started again without a reply")
	}
}

// The closing of all bad tasks ends the stop too.
func TestCancellingTheBadTasksEndsTheStop(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, id := range []string{"bad-1", "bad-2"} {
		w.play(id, fake.Script{Steps: []fake.Step{fake.End()}})
	}
	w.play("late", w.builds("late"))
	w.add(plan{id: "bad-1"}, plan{id: "bad-2"})
	w.serve()
	w.until("the harness stops", func() bool { return w.harness().Stopped() })
	w.add(plan{id: "late"})
	for _, id := range []string{"bad-1", "bad-2"} {
		if _, err := w.open().Cancel(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		w.gone(id)
	}
	w.openPull("late")
}

// A harness that refuses is no failure of a task. It is asked again.
func TestARefusedPreflight(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.fake.Play(fake.Rule{Scripts: []fake.Script{{Preflight: "the folder is not trusted"}}})
	w.add(plan{id: "a"})
	w.serve()
	w.until("the refusal is known", func() bool { return w.harness().Refusal.Reason != "" })
	if got, want := w.harness().Refusal.Reason, "the folder is not trusted; run fake trust "+w.Repo; got != want {
		t.Errorf("refusal %q, want %q", got, want)
	}
	w.fake.Play(fake.Rule{Scripts: []fake.Script{w.builds("a")}})
	w.openPull("a")
	if r, h := w.record("a"), w.harness(); r.Counts != (lifecycle.Counts{}) || h.Refusal.Reason != "" || len(h.Failures) > 0 {
		t.Errorf("counts %+v, harness %+v", r.Counts, h)
	}
}

// Only the start finds that the folder is not trusted.
func TestAStartThatNeedsASetup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", fake.Script{Setup: "the folder is not trusted"}, fake.Script{Setup: "the folder is not trusted"}, fake.Script{Setup: "the folder is not trusted"}, w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	r := w.when("a", "shows the refusal", func(r lifecycle.Record) bool { return r.Refusal.Reason != "" })
	if !strings.Contains(r.Refusal.Reason, "run fake trust") || r.Counts != (lifecycle.Counts{}) {
		t.Errorf("record %+v", r)
	}
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

// The profile of a task can be gone from .spindle.toml by the time of a launch.
func TestAnUnknownProfile(t *testing.T) {
	t.Parallel()
	w := newWorld(t, controlFile, control+"\n[profiles.other]\nharness = \"fake\"\n")
	w.play("a", w.script([]fake.Step{fake.HangForever()}))
	w.add(plan{id: "a", more: "profile = \"other\"\n"})
	stop := w.serve()
	w.reaches("a", lifecycle.Building)
	stop()
	w.push(controlFile, control)
	w.git("fetch", "-q")
	w.serve()
	w.reply("a", lifecycle.Reply{Text: correction, Now: true})
	// The slot is free once the old session has ended.
	r := w.when("a", "shows the refusal", func(r lifecycle.Record) bool { return r.Refusal.Reason != "" && !r.Slot })
	if !strings.Contains(r.Refusal.Reason, `has no profile "other"`) {
		t.Errorf("record %+v", r)
	}
	w.push(controlFile, control+"\n[profiles.other]\nharness = \"fake\"\n")
	w.when("a", "works again", func(r lifecycle.Record) bool { return r.State == lifecycle.Building && r.Attempt == 2 })
}

// A start that hangs ends after its limit, and the session that it brought up
// all the same is stopped before the next one.
func TestAStartThatHangs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	hangs := fake.Script{Steps: []fake.Step{fake.HangForever()}, Hang: fake.HangAfter}
	w.play("a", hangs, w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	w.when("a", "is launched", func(r lifecycle.Record) bool { return r.Launched })
	w.until("the session is there", func() bool { return len(w.runs("a")) == 1 })
	w.later(w.Limits.StartWait + time.Second)
	w.openPull("a")
	w.checkSessions("a")
	if rows := w.rows("a"); !slices.Contains(rows, "starting/launch_failed/first") {
		t.Errorf("rows %v", rows)
	}
}

// The hook proof of a start that hangs is enough to go on with its session.
func TestAStartThatHangsButProves(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	hangs := w.builds("a")
	hangs.Hang = fake.HangAfter
	w.play("a", hangs)
	w.add(plan{id: "a"})
	w.serve()
	w.until("the hook wrote its proof", func() bool { return exists(inWorkspace(w.worktree("a"), seenFile)) })
	w.later(w.Limits.StartWait + time.Second)
	w.openPull("a")
	if n := len(w.runs("a")); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

type permPreflightHarness struct {
	session.Harness
	mu    sync.Mutex
	calls []string
}

func (p *permPreflightHarness) Preflight(_ context.Context, _ string) error {
	return errors.New("plain Preflight should not be called when PermissionPreflighter is implemented")
}

func (p *permPreflightHarness) PreflightPermission(_ context.Context, _, permission string) error {
	p.mu.Lock()
	p.calls = append(p.calls, permission)
	p.mu.Unlock()
	if permission == "workspace-write" {
		return &session.SetupError{Reason: "bwrap blocked", Fix: "use danger-full-access"}
	}
	return nil
}

func TestPreflightPermissionInterfaceAndCacheKey(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.open()
	ph := &permPreflightHarness{Harness: r.Harnesses[fake.Name]}
	r.Harnesses["perm-fake"] = ph

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &server{
		Repo:  r,
		ctx:   ctx,
		looks: newLooks(),
		mail:  make(chan func(), 8),
	}

	callAndWait := func(perm string) error {
		why, ok := s.mayPreflight("perm-fake", perm)
		if !ok {
			(<-s.mail)()
			why, ok = s.mayPreflight("perm-fake", perm)
			if !ok {
				t.Fatalf("expected cached preflight result for %q", perm)
			}
		}
		return why
	}

	if err := callAndWait("workspace-write"); err == nil || !strings.Contains(err.Error(), "bwrap blocked") {
		t.Fatalf("workspace-write preflight = %v, want bwrap error", err)
	}
	// Different permission on the same harness must NOT reuse the workspace-write error cache entry.
	if err := callAndWait("danger-full-access"); err != nil {
		t.Fatalf("danger-full-access preflight = %v, want nil", err)
	}
	// Repeat call uses cache.
	if err := callAndWait("danger-full-access"); err != nil {
		t.Fatalf("cached danger-full-access preflight = %v, want nil", err)
	}

	ph.mu.Lock()
	defer ph.mu.Unlock()
	wantCalls := []string{"workspace-write", "danger-full-access"}
	if !slices.Equal(ph.calls, wantCalls) {
		t.Errorf("PreflightPermission calls = %v, want %v", ph.calls, wantCalls)
	}
}

func TestSessionStartIdempotentProofAndPreToolUseConversationID(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.open()
	if err := os.MkdirAll(inWorkspace(r.here), 0o755); err != nil {
		t.Fatal(err)
	}
	a := attempt{Task: "t1", Attempt: 1, Harness: fake.Name, Role: roleBuilder, Nonce: "nonce-1"}
	if err := writeFile(r.here, attemptFile, a); err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{"session_id":"sess-1","hook_event_name":"SessionStart","source":"startup","cwd":"` + r.here + `"}`)
	if _, err := r.SessionStart(context.Background(), payload); err != nil {
		t.Fatalf("first SessionStart: %v", err)
	}
	if _, err := r.SessionStart(context.Background(), payload); err != nil {
		t.Fatalf("second SessionStart: %v", err)
	}
	proofs, err := readProofs(r.here, "nonce-1")
	if err != nil {
		t.Fatalf("readProofs: %v", err)
	}
	if len(proofs) != 1 || proofs[0].Session != "sess-1" {
		t.Errorf("proofs = %+v, want single proof for sess-1", proofs)
	}

	// PreToolUse fallback extracts camelCase conversationId when DecodeHook cannot.
	refusal, err := r.PreToolUse(context.Background(), nil, "echo hi", []byte(`{"conversationId":"stale-conv"}`))
	if err != nil {
		t.Fatalf("PreToolUse: %v", err)
	}
	if !strings.Contains(refusal, "stale-conv") || !strings.Contains(refusal, "no hook proof") {
		t.Errorf("PreToolUse refusal = %q, want stale-conv proof refusal", refusal)
	}
	refusal, err = r.PreToolUse(context.Background(), nil, "echo hi", []byte(`{"conversationId":"sess-1"}`))
	if err != nil || refusal != "" {
		t.Errorf("PreToolUse with proven conversationId = %q, %v; want allowed", refusal, err)
	}

	// Subagent with a proven parent rootConversationId must be allowed even when
	// DecodeHook returns the subagent's own conversationId (as agy does).
	r.Harnesses[agy.Name] = agy.New()
	agyAttempt := attempt{Task: "t1", Attempt: 1, Harness: agy.Name, Role: roleBuilder, Nonce: "nonce-1"}
	if err := writeFile(r.here, attemptFile, agyAttempt); err != nil {
		t.Fatal(err)
	}
	subAllowed := []byte(`{"conversationId":"subagent-conv","rootConversationId":"sess-1","hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"echo hi"}}}`)
	refusal, err = r.PreToolUse(context.Background(), nil, "echo hi", subAllowed)
	if err != nil || refusal != "" {
		t.Errorf("PreToolUse for subagent of proven root = %q, %v; want allowed", refusal, err)
	}
	subDenied := []byte(`{"conversationId":"subagent-conv","rootConversationId":"unproven-root","hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"echo hi"}}}`)
	refusal, err = r.PreToolUse(context.Background(), nil, "echo hi", subDenied)
	if err != nil || !strings.Contains(refusal, "no hook proof") {
		t.Errorf("PreToolUse for subagent of unproven root = %q, %v; want proof refusal", refusal, err)
	}
}

func TestPermissionPreflightFailureDoesNotStallOtherPermission(t *testing.T) {
	t.Parallel()
	cfg := `
max_tasks = 2
profile = "restricted"

[profiles.restricted]
harness = "perm-fake"
permission = "workspace-write"

[profiles.bypass]
harness = "perm-fake"
permission = "danger-full-access"
`
	w := newWorld(t, controlFile, cfg)
	r := w.open()
	ph := &permPreflightHarness{Harness: r.Harnesses[fake.Name]}
	r.Harnesses["perm-fake"] = ph

	w.add(
		plan{id: "t-restricted", more: "profile = \"restricted\"\n"},
		plan{id: "t-bypass", more: "profile = \"bypass\"\n"},
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tRepo, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(ctx, tRepo, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{
		Repo:   r,
		ctx:    ctx,
		trunk:  tRepo,
		view:   v,
		looks:  newLooks(),
		mail:   make(chan func(), 16),
		faults: map[string]string{},
	}

	runMayStart := func(taskID string) (string, bool) {
		rec, err := r.store.Record(taskID)
		if err != nil {
			t.Fatal(err)
		}
		h, ok := s.mayStart(rec)
		if !ok && s.pending > 0 {
			(<-s.mail)()
			rec, err = r.store.Record(taskID)
			if err != nil {
				t.Fatal(err)
			}
			h, ok = s.mayStart(rec)
		}
		return h, ok
	}

	// workspace-write task is refused at the task level, NOT harness-wide.
	if _, ok := runMayStart("t-restricted"); ok {
		t.Fatal("t-restricted unexpectedly allowed to start under failing workspace-write")
	}
	f, err := r.store.Facts()
	if err != nil {
		t.Fatal(err)
	}
	if f.Harnesses["perm-fake"].Refusal.Reason != "" {
		t.Fatalf("permission-scoped preflight poisoned harness-wide refusal: %+v", f.Harnesses["perm-fake"].Refusal)
	}
	recRestricted, err := r.store.Record("t-restricted")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recRestricted.Refusal.Reason, "bwrap blocked") {
		t.Errorf("t-restricted task refusal = %+v, want bwrap blocked", recRestricted.Refusal)
	}

	// danger-full-access task on the exact same harness is NOT stalled and may start!
	if h, ok := runMayStart("t-bypass"); !ok || h != "perm-fake" {
		t.Fatalf("t-bypass mayStart = (%q, %v), want (perm-fake, true)", h, ok)
	}

	// Verify reviewer preflight uses reviewerPermission(rp) (not raw rp.Permission).
	recRev, err := r.store.Record("t-restricted")
	if err != nil {
		t.Fatal(err)
	}
	recRev.State = lifecycle.Reviewing
	// Switch t-restricted's profile in view to a claude-style harness using perm-fake
	// with Permission="danger-full-access" so reviewerPermission returns "plan"
	// (distinct from "danger-full-access").
	v2 := *v
	v2.control.Profiles = map[string]Profile{
		"restricted": {Name: "restricted", Executor: "big", Harness: "perm-fake", Permission: "danger-full-access", Lease: time.Hour},
	}
	s.view = &v2
	ph.mu.Lock()
	ph.calls = nil
	ph.mu.Unlock()
	if h, ok := s.mayStart(recRev); !ok {
		if s.pending > 0 {
			(<-s.mail)()
		}
		h, ok = s.mayStart(recRev)
		if !ok || h != "perm-fake" {
			t.Fatalf("review mayStart = (%q, %v), want (perm-fake, true)", h, ok)
		}
	}
	ph.mu.Lock()
	defer ph.mu.Unlock()
	if !slices.Equal(ph.calls, []string{"plan"}) {
		t.Errorf("reviewer PreflightPermission calls = %v, want [plan] from reviewerPermission()", ph.calls)
	}
}

func TestReviewerPermissionAndGatePolicyHooks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		p    Profile
		want string
	}{
		{Profile{Harness: "codex", Permission: "danger-full-access"}, "danger-full-access"},
		{Profile{Harness: "codex"}, "workspace-write"},
		{Profile{Harness: "agy", Permission: "dangerously-skip-permissions"}, "dangerously-skip-permissions"},
		{Profile{Harness: "agy"}, "dangerously-skip-permissions"},
		{Profile{Harness: "claude-code", Permission: "auto"}, "plan"},
		{Profile{Harness: "fake", Permission: "auto"}, "plan"},
	}
	for _, tc := range cases {
		if got := reviewerPermission(tc.p); got != tc.want {
			t.Errorf("reviewerPermission(%+v) = %q, want %q", tc.p, got, tc.want)
		}
	}

	globs := gateFilesForPolicy(&view{})
	for _, want := range []string{".agents/hooks.json", ".codex/hooks.json", ".codex/config.toml", ".claude/settings.json"} {
		if !slices.Contains(globs, want) {
			t.Errorf("gateFilesForPolicy missing %q (got %v)", want, globs)
		}
	}
}
