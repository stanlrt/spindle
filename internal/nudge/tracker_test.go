package nudge

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedClock(start time.Time) func() time.Time {
	cur := start
	return func() time.Time {
		t := cur
		cur = cur.Add(time.Second)
		return t
	}
}

func TestRoleAndThresholdGating(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"builder with high budget", Config{Role: RoleBuilder, NudgeTokens: 10, WarnProductEdit: true}},
		{"reviewer with high budget", Config{Role: RoleReviewer, NudgeTokens: 10, WarnProductEdit: true}},
		{"orchestrator nudge_tokens=0", Config{Role: RoleOrchestrator, NudgeTokens: 0, WarnProductEdit: true}},
		{"orchestrator nudge_tokens=-5", Config{Role: RoleOrchestrator, NudgeTokens: -5, WarnProductEdit: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := NewTracker(t.TempDir(), tc.cfg, WithClock(fixedClock(time.Unix(1700000000, 0))))
			if err != nil {
				t.Fatalf("NewTracker: %v", err)
			}
			if err := tr.OnUserMessage("sess-1"); err != nil {
				t.Fatalf("OnUserMessage: %v", err)
			}
			for _, obs := range []Observation{
				{Kind: ObsRead, Path: "internal/big.go", Bytes: 200000},
				{Kind: ObsCommand, Command: "cat big.go", Bytes: 200000},
				{Kind: ObsWeb, Bytes: 200000},
				{Kind: ObsEdit, Path: "internal/big.go"},
				{Kind: ObsDelegate},
			} {
				dec, err := tr.OnObservation("sess-1", obs)
				if err != nil {
					t.Fatalf("OnObservation(%v): %v", obs.Kind, err)
				}
				if dec.Steer || dec.Kind != KindNone {
					t.Errorf("OnObservation(%v) = %+v, want no steering for %s", obs.Kind, dec, tc.name)
				}
			}
			events, err := tr.Events()
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			if len(events) != 0 {
				t.Errorf("expected 0 events for %s, got %d", tc.name, len(events))
			}
		})
	}
}

func TestReadNudgeOncePerMessageAndReset(t *testing.T) {
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     100,
		WarnProductEdit: true,
	}
	tr, err := NewTracker(t.TempDir(), cfg, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	if err := tr.OnUserMessage("sess-1"); err != nil {
		t.Fatalf("OnUserMessage: %v", err)
	}

	// Exactly at threshold (400 bytes == 100 tokens): must NOT fire yet.
	dec, err := tr.OnObservation("sess-1", Observation{
		Kind:  ObsRead,
		Path:  "internal/app.go",
		Bytes: 400,
	})
	if err != nil {
		t.Fatalf("OnObservation(at threshold): %v", err)
	}
	if dec.Steer {
		t.Fatalf("read at exact threshold (100/100) should not steer: %+v", dec)
	}

	// One more token (4 bytes -> 101 > 100): fires once.
	dec, err = tr.OnObservation("sess-1", Observation{
		Kind:    ObsRead,
		Path:    "internal/app.go",
		Content: "abcd",
	})
	if err != nil {
		t.Fatalf("OnObservation(past threshold): %v", err)
	}
	if !dec.Steer || dec.Kind != KindReadNudge {
		t.Fatalf("got %+v, want Steer=true Kind=KindReadNudge", dec)
	}
	if dec.TokensRead != 101 || dec.Threshold != 100 {
		t.Errorf("TokensRead=%d Threshold=%d, want 101 and 100", dec.TokensRead, dec.Threshold)
	}
	if !strings.Contains(strings.ToLower(dec.Message), "subagent") || !strings.Contains(strings.ToLower(dec.Message), "narrow question") {
		t.Errorf("read nudge message %q should suggest delegating to a subagent with a narrow question", dec.Message)
	}

	// Further reads in the same user message must NOT fire again.
	for _, obs := range []Observation{
		{Kind: ObsRead, Path: "internal/other.go", Bytes: 4000},
		{Kind: ObsWeb, Bytes: 4000},
		{Kind: ObsCommand, Command: "go test ./...", Bytes: 4000},
	} {
		dec, err = tr.OnObservation("sess-1", obs)
		if err != nil {
			t.Fatalf("OnObservation(repeat): %v", err)
		}
		if dec.Steer {
			t.Fatalf("read nudge fired more than once in the same message: %+v", dec)
		}
	}

	st, err := tr.State("sess-1")
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if !st.ReadNudged || st.TokensRead != 3101 {
		t.Errorf("state = %+v, want ReadNudged=true TokensRead=3101", st)
	}

	// New user message via ObsUserMessage resets counter and flags.
	dec, err = tr.OnObservation("sess-1", Observation{Kind: ObsUserMessage})
	if err != nil {
		t.Fatalf("OnObservation(ObsUserMessage): %v", err)
	}
	if dec.Steer {
		t.Fatalf("ObsUserMessage should not steer: %+v", dec)
	}

	st, err = tr.State("sess-1")
	if err != nil {
		t.Fatalf("State after reset: %v", err)
	}
	if st.TokensRead != 0 || st.ReadNudged || st.EditReminded || st.DelegatedAfterNudge || st.MessageIndex != 2 {
		t.Errorf("state after reset = %+v, want zeroed flags and MessageIndex=2", st)
	}

	// Exceeding threshold in message #2 fires once again.
	dec, err = tr.OnObservation("sess-1", Observation{Kind: ObsWeb, Bytes: 500})
	if err != nil {
		t.Fatalf("OnObservation(msg 2 web): %v", err)
	}
	if !dec.Steer || dec.Kind != KindReadNudge || dec.TokensRead != 125 {
		t.Errorf("msg 2 decision = %+v, want KindReadNudge with TokensRead=125", dec)
	}
}

func TestExclusionRulesEndToEnd(t *testing.T) {
	repoRoot := t.TempDir()
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     100,
		WarnProductEdit: true,
		ExcludedGlobs:   []string{"docs/custom/**"},
		RepoRoot:        repoRoot,
	}
	tr, err := NewTracker(t.TempDir(), cfg, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	if err := tr.OnUserMessage("sess-excl"); err != nil {
		t.Fatalf("OnUserMessage: %v", err)
	}

	// None of these excluded sources may add to TokensRead or trigger a nudge.
	excludedObs := []Observation{
		{Kind: ObsRead, Path: "docs/spindle/tasks/a/spec.md", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/spindle/tasks/a/task.toml", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/spindle/gates/g/gate.toml", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/spindle/control.toml", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/spindle/closed/a.tsv", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/spindle/parity.toml", Bytes: 100000},
		{Kind: ObsRead, Path: filepath.Join(repoRoot, "docs", "spindle", "control.toml"), Bytes: 100000},
		{Kind: ObsRead, Path: ".spindle/drafts/a/spec.md", Bytes: 100000},
		{Kind: ObsRead, Path: ".spindle/report.toml", Bytes: 100000},
		{Kind: ObsRead, Path: "docs/custom/plan.md", Bytes: 100000},
		{Kind: ObsCommand, Command: "spindle status", Bytes: 100000},
		{Kind: ObsCommand, Command: "spindle task add .spindle/drafts/a", Bytes: 100000},
		{Kind: ObsCommand, Command: "spindle gate run --tier edited 2>&1", Bytes: 100000},
		{Kind: ObsRead, Path: "internal/big.go", Bytes: 100000, IsSubagentResult: true},
		{Kind: ObsCommand, Command: "cat big.go", Bytes: 100000, IsSubagentResult: true},
		{Kind: ObsWeb, Bytes: 100000, IsSubagentResult: true},
	}
	for i, obs := range excludedObs {
		dec, err := tr.OnObservation("sess-excl", obs)
		if err != nil {
			t.Fatalf("excludedObs[%d]: %v", i, err)
		}
		if dec.Steer {
			t.Fatalf("excludedObs[%d] (%+v) unexpectedly steered: %+v", i, obs, dec)
		}
	}
	st, err := tr.State("sess-excl")
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.TokensRead != 0 {
		t.Fatalf("TokensRead = %d after excluded observations, want 0", st.TokensRead)
	}

	// Compound spindle command MUST count and trigger the nudge!
	dec, err := tr.OnObservation("sess-excl", Observation{
		Kind:    ObsCommand,
		Command: "spindle status && cat big.go",
		Bytes:   404, // 101 tokens > 100
	})
	if err != nil {
		t.Fatalf("compound command: %v", err)
	}
	if !dec.Steer || dec.Kind != KindReadNudge || dec.TokensRead != 101 {
		t.Fatalf("compound command decision = %+v, want KindReadNudge with TokensRead=101", dec)
	}
}

func TestProductEditReminder(t *testing.T) {
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     DefaultNudgeTokens,
		WarnProductEdit: true,
	}
	tr, err := NewTracker(t.TempDir(), cfg, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	if err := tr.OnUserMessage("sess-edit"); err != nil {
		t.Fatalf("OnUserMessage: %v", err)
	}

	// Orchestrator-owned files do not trigger an edit reminder.
	for _, p := range []string{
		".spindle/drafts/foo/spec.md",
		".spindle/drafts/foo/task.toml",
		"docs/spindle/tasks/foo/spec.md",
		"docs/spindle/control.toml",
	} {
		dec, err := tr.OnObservation("sess-edit", Observation{Kind: ObsEdit, Path: p})
		if err != nil {
			t.Fatalf("OnObservation(edit %s): %v", p, err)
		}
		if dec.Steer {
			t.Errorf("edit of %q should not trigger reminder: %+v", p, dec)
		}
	}

	// Subagent edit result does not trigger orchestrator edit reminder.
	dec, err := tr.OnObservation("sess-edit", Observation{
		Kind:             ObsEdit,
		Path:             "internal/app.go",
		IsSubagentResult: true,
	})
	if err != nil {
		t.Fatalf("subagent edit: %v", err)
	}
	if dec.Steer {
		t.Fatalf("subagent edit should not trigger orchestrator reminder: %+v", dec)
	}

	// Direct product edit (even via path traversal from docs/spindle) triggers once.
	dec, err = tr.OnObservation("sess-edit", Observation{
		Kind: ObsEdit,
		Path: "docs/spindle/../internal/app.go",
	})
	if err != nil {
		t.Fatalf("product edit: %v", err)
	}
	if !dec.Steer || dec.Kind != KindEditReminder {
		t.Fatalf("product edit decision = %+v, want Steer=true Kind=KindEditReminder", dec)
	}
	if !strings.Contains(dec.Message, "internal/app.go") {
		t.Errorf("edit reminder message %q should name normalized path internal/app.go", dec.Message)
	}

	// Second product edit in the same user message does NOT re-trigger.
	dec, err = tr.OnObservation("sess-edit", Observation{
		Kind: ObsEdit,
		Path: "cmd/spindle/main.go",
	})
	if err != nil {
		t.Fatalf("second product edit: %v", err)
	}
	if dec.Steer {
		t.Fatalf("second product edit in same message should not re-trigger: %+v", dec)
	}

	// Next user message resets EditReminded.
	if err := tr.OnUserMessage("sess-edit"); err != nil {
		t.Fatalf("OnUserMessage(2): %v", err)
	}
	dec, err = tr.OnObservation("sess-edit", Observation{
		Kind: ObsEdit,
		Path: "cmd/spindle/main.go",
	})
	if err != nil {
		t.Fatalf("msg 2 product edit: %v", err)
	}
	if !dec.Steer || dec.Kind != KindEditReminder {
		t.Fatalf("msg 2 product edit decision = %+v, want KindEditReminder", dec)
	}

	// WarnProductEdit=false suppresses edit reminders while keeping read nudges active.
	cfgNoEdit := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     10,
		WarnProductEdit: false,
	}
	tr2, err := NewTracker(t.TempDir(), cfgNoEdit)
	if err != nil {
		t.Fatalf("NewTracker(no edit): %v", err)
	}
	dec, err = tr2.OnObservation("sess-2", Observation{Kind: ObsEdit, Path: "internal/app.go"})
	if err != nil {
		t.Fatalf("OnObservation(edit disabled): %v", err)
	}
	if dec.Steer {
		t.Errorf("WarnProductEdit=false should not trigger edit reminder: %+v", dec)
	}
	dec, err = tr2.OnObservation("sess-2", Observation{Kind: ObsRead, Path: "internal/app.go", Bytes: 100})
	if err != nil {
		t.Fatalf("OnObservation(read): %v", err)
	}
	if !dec.Steer || dec.Kind != KindReadNudge {
		t.Errorf("read nudge should still fire when WarnProductEdit=false: %+v", dec)
	}
}

func TestDelegationOutcomeTrackingAndMetrics(t *testing.T) {
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     50,
		WarnProductEdit: true,
	}
	tr, err := NewTracker(t.TempDir(), cfg, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	// Message 1: nudge fires, then orchestrator delegates twice -> counted once.
	if err := tr.OnUserMessage("sess-m"); err != nil {
		t.Fatal(err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsRead, Path: "a.go", Bytes: 240}); err != nil || !dec.Steer {
		t.Fatalf("msg 1 read = (%+v, %v), want steer", dec, err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsDelegate}); err != nil || dec.Steer {
		t.Fatalf("msg 1 delegate 1 = (%+v, %v)", dec, err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsDelegate}); err != nil || dec.Steer {
		t.Fatalf("msg 1 delegate 2 = (%+v, %v)", dec, err)
	}

	// Message 2: finalizes msg 1 (delegated=true). Nudge fires, NO delegation.
	if err := tr.OnUserMessage("sess-m"); err != nil {
		t.Fatal(err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsRead, Path: "b.go", Bytes: 240}); err != nil || !dec.Steer {
		t.Fatalf("msg 2 read = (%+v, %v), want steer", dec, err)
	}
	// Also trigger an edit reminder in msg 2.
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsEdit, Path: "b.go"}); err != nil || !dec.Steer {
		t.Fatalf("msg 2 edit = (%+v, %v), want steer", dec, err)
	}

	// Message 3: finalizes msg 2 (delegated=false). Delegate BEFORE nudge, then nudge, then no delegate after.
	if err := tr.OnUserMessage("sess-m"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.OnObservation("sess-m", Observation{Kind: ObsDelegate}); err != nil {
		t.Fatal(err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsRead, Path: "c.go", Bytes: 240}); err != nil || !dec.Steer {
		t.Fatalf("msg 3 read = (%+v, %v), want steer", dec, err)
	}

	// Message 4: finalizes msg 3 (delegated=false). Nudge fires, delegates, session ends WITHOUT a msg 5.
	if err := tr.OnUserMessage("sess-m"); err != nil {
		t.Fatal(err)
	}
	if dec, err := tr.OnObservation("sess-m", Observation{Kind: ObsRead, Path: "d.go", Bytes: 240}); err != nil || !dec.Steer {
		t.Fatalf("msg 4 read = (%+v, %v), want steer", dec, err)
	}
	if _, err := tr.OnObservation("sess-m", Observation{Kind: ObsDelegate}); err != nil {
		t.Fatal(err)
	}

	events, err := tr.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}

	// Verify finalized outcome events for messages 1, 2, 3.
	var outcomes []bool
	for _, ev := range events {
		if ev.Kind == EventNudgeOutcome {
			if ev.Delegated == nil {
				t.Fatalf("EventNudgeOutcome missing Delegated field: %+v", ev)
			}
			outcomes = append(outcomes, *ev.Delegated)
		}
	}
	wantOutcomes := []bool{true, false, false}
	if len(outcomes) != len(wantOutcomes) {
		t.Fatalf("outcomes = %v, want %v", outcomes, wantOutcomes)
	}
	for i := range wantOutcomes {
		if outcomes[i] != wantOutcomes[i] {
			t.Errorf("outcomes[%d] = %v, want %v", i, outcomes[i], wantOutcomes[i])
		}
	}

	m, err := tr.Metrics()
	if err != nil {
		t.Fatalf("Metrics: %v", err)
	}
	if m.ReadNudges != 4 {
		t.Errorf("ReadNudges = %d, want 4", m.ReadNudges)
	}
	if m.DelegatedAfterNudge != 2 {
		t.Errorf("DelegatedAfterNudge = %d, want 2", m.DelegatedAfterNudge)
	}
	if math.Abs(m.DelegationRate-0.5) > 1e-9 {
		t.Errorf("DelegationRate = %v, want 0.5", m.DelegationRate)
	}
	if m.EditReminders != 1 {
		t.Errorf("EditReminders = %d, want 1", m.EditReminders)
	}
}

func TestSummarizeEdgeCases(t *testing.T) {
	// Empty events -> zero Metrics, no NaN.
	zero := Summarize(nil)
	if zero.ReadNudges != 0 || zero.DelegatedAfterNudge != 0 || zero.DelegationRate != 0 || zero.EditReminders != 0 {
		t.Errorf("Summarize(nil) = %+v, want all zeros", zero)
	}

	// Synthetic finalized outcome events without EventDelegatedAfterNudge, plus
	// duplicate EventReadNudge/EventEditReminder from a crash retry.
	yes, no := true, false
	m := Summarize([]Event{
		{Kind: EventReadNudge, SessionHash: "h1", MessageIndex: 1},
		{Kind: EventReadNudge, SessionHash: "h1", MessageIndex: 1}, // crash-retried duplicate
		{Kind: EventNudgeOutcome, SessionHash: "h1", MessageIndex: 1, Delegated: &yes},
		{Kind: EventReadNudge, SessionHash: "h1", MessageIndex: 2},
		{Kind: EventNudgeOutcome, SessionHash: "h1", MessageIndex: 2, Delegated: &no},
		{Kind: EventReadNudge, SessionHash: "h1", MessageIndex: 3},
		{Kind: EventDelegatedAfterNudge, SessionHash: "h1", MessageIndex: 3},
		{Kind: EventNudgeOutcome, SessionHash: "h1", MessageIndex: 3, Delegated: &yes}, // deduplicated with above
		{Kind: EventEditReminder, SessionHash: "h1", MessageIndex: 3},
		{Kind: EventEditReminder, SessionHash: "h1", MessageIndex: 3}, // crash-retried duplicate
	})
	if m.ReadNudges != 3 || m.DelegatedAfterNudge != 2 || m.EditReminders != 1 {
		t.Fatalf("Summarize(synthetic) = %+v, want ReadNudges=3 DelegatedAfterNudge=2 EditReminders=1", m)
	}
	if math.Abs(m.DelegationRate-(2.0/3.0)) > 1e-9 {
		t.Errorf("DelegationRate = %v, want 2/3", m.DelegationRate)
	}

	// Orphaned EventDelegatedAfterNudge and EventNudgeOutcome (preceding
	// EventReadNudge lost to crash) still preserve DelegationRate <= 1.0.
	orphaned := Summarize([]Event{
		{Kind: EventDelegatedAfterNudge, SessionHash: "h2", MessageIndex: 1},
		{Kind: EventNudgeOutcome, SessionHash: "h2", MessageIndex: 2, Delegated: &no},
	})
	if orphaned.ReadNudges != 2 || orphaned.DelegatedAfterNudge != 1 {
		t.Fatalf("Summarize(orphaned) = %+v, want ReadNudges=2 DelegatedAfterNudge=1", orphaned)
	}
	if math.Abs(orphaned.DelegationRate-0.5) > 1e-9 {
		t.Errorf("orphaned DelegationRate = %v, want 0.5", orphaned.DelegationRate)
	}

	// Empty-SessionHash excess delegations clamp DelegationRate to <= 1.0.
	clamped := Summarize([]Event{
		{Kind: EventReadNudge},
		{Kind: EventDelegatedAfterNudge},
		{Kind: EventDelegatedAfterNudge},
	})
	if clamped.DelegationRate > 1.0 {
		t.Errorf("clamped DelegationRate = %v, want <= 1.0", clamped.DelegationRate)
	}
}

func TestInvalidInputsRejected(t *testing.T) {
	for _, badDir := range []string{"", "   "} {
		if _, err := NewTracker(badDir, DefaultConfig(RoleOrchestrator)); err != ErrEmptyStoreDir {
			t.Errorf("NewTracker(%q) = %v, want ErrEmptyStoreDir", badDir, err)
		}
	}

	tr, err := NewTracker(t.TempDir(), DefaultConfig(RoleOrchestrator))
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.OnUserMessage(""); err != ErrEmptySessionID {
		t.Errorf("OnUserMessage(\"\") = %v, want ErrEmptySessionID", err)
	}
	if _, err := tr.OnObservation("", Observation{Kind: ObsRead}); err != ErrEmptySessionID {
		t.Errorf("OnObservation(\"\") = %v, want ErrEmptySessionID", err)
	}
	if _, err := tr.OnObservation("sess", Observation{Kind: ObservationKind("bogus")}); err == nil {
		t.Error("OnObservation with unknown kind should return error")
	}
}

func TestExcludedGlobsClonedOnNewTracker(t *testing.T) {
	globs := []string{"docs/notes/**"}
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     10,
		WarnProductEdit: true,
		ExcludedGlobs:   globs,
	}
	tr, err := NewTracker(t.TempDir(), cfg)
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	// Mutating the caller's slice after NewTracker must not change behavior.
	globs[0] = "**"

	dec, err := tr.OnObservation("sess-clone", Observation{
		Kind:  ObsRead,
		Path:  "internal/app.go",
		Bytes: 100,
	})
	if err != nil {
		t.Fatalf("OnObservation: %v", err)
	}
	if !dec.Steer || dec.Kind != KindReadNudge {
		t.Fatalf("caller slice mutation bypassed exclusions: got %+v, want KindReadNudge", dec)
	}
}

func TestTokensReadSaturatesOnOverflow(t *testing.T) {
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     100,
		WarnProductEdit: true,
	}
	tr, err := NewTracker(t.TempDir(), cfg)
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	for i := 0; i < 6; i++ {
		if _, err := tr.OnObservation("sess-overflow", Observation{
			Kind:  ObsRead,
			Path:  "internal/huge.go",
			Bytes: math.MaxInt,
		}); err != nil {
			t.Fatalf("OnObservation[%d]: %v", i, err)
		}
	}
	st, err := tr.State("sess-overflow")
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.TokensRead != math.MaxInt {
		t.Errorf("TokensRead = %d, want math.MaxInt (%d)", st.TokensRead, math.MaxInt)
	}
}
