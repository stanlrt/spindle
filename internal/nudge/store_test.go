package nudge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUntrustedSessionIDsAreHashedSafely(t *testing.T) {
	storeDir := t.TempDir()
	tr, err := NewTracker(storeDir, Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     10,
		WarnProductEdit: true,
	})
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	untrustedIDs := []string{
		"../../etc/passwd",
		`..\..\windows\system32\config`,
		"a/b/c/d",
		"session\x00with-null",
		strings.Repeat("x", 1024),
	}
	nudgeDir := tr.Store().Dir()
	for _, id := range untrustedIDs {
		p, err := tr.Store().StatePath(id)
		if err != nil {
			t.Fatalf("StatePath(%q): %v", id, err)
		}
		if filepath.Dir(p) != nudgeDir {
			t.Fatalf("StatePath(%q) = %q escaped %q", id, p, nudgeDir)
		}
		base := filepath.Base(p)
		if len(base) != 64+len(".json") {
			t.Errorf("StatePath(%q) base = %q, want 64-hex + .json", id, base)
		}
		if dec, err := tr.OnObservation(id, Observation{Kind: ObsRead, Path: "a.go", Bytes: 100}); err != nil || !dec.Steer {
			t.Fatalf("OnObservation(%q) = (%+v, %v), want steer", id, dec, err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected state file %q to exist: %v", p, err)
		}
	}
}

func TestCrashResilientEventsTrailingNewlineGuard(t *testing.T) {
	storeDir := t.TempDir()
	tr, err := NewTracker(storeDir, Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     10,
		WarnProductEdit: true,
	}, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	// Simulate an interrupted prior write leaving a partial JSON line without '\n'.
	if err := os.MkdirAll(tr.Store().Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	partial := `{"at":"2026-12-30T00:00:00Z","kind":"read_nud`
	if err := os.WriteFile(tr.Store().EventsPath(), []byte(partial), 0o644); err != nil {
		t.Fatal(err)
	}

	// Next event write must insert a newline before the new line.
	if dec, err := tr.OnObservation("sess-crash", Observation{Kind: ObsRead, Path: "a.go", Bytes: 100}); err != nil || !dec.Steer {
		t.Fatalf("OnObservation after crash = (%+v, %v), want steer", dec, err)
	}

	raw, err := os.ReadFile(tr.Store().EventsPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines after trailing-newline guard, got %d: %q", len(lines), string(raw))
	}

	events, err := tr.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != 1 || events[0].Kind != EventReadNudge {
		t.Fatalf("Events() = %+v, want 1 EventReadNudge skipping partial line", events)
	}
}

func TestCorruptStateRejected(t *testing.T) {
	storeDir := t.TempDir()
	store := OpenStore(storeDir, time.Second)
	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := store.StatePath("sess-corrupt")
	if err != nil {
		t.Fatal(err)
	}

	// Corrupt JSON.
	if err := os.WriteFile(p, []byte("{bad json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadState("sess-corrupt"); err == nil {
		t.Error("LoadState on corrupt JSON should fail")
	}

	// Unsupported schema.
	badSchema := fmt.Sprintf(`{"schema":99,"session_hash":%q}`, SessionHash("sess-corrupt"))
	if err := os.WriteFile(p, []byte(badSchema), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadState("sess-corrupt"); err == nil {
		t.Error("LoadState on unsupported schema should fail")
	}

	// Mismatched hash.
	badHash := `{"schema":1,"session_hash":"0000000000000000000000000000000000000000000000000000000000000000"}`
	if err := os.WriteFile(p, []byte(badHash), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadState("sess-corrupt"); err == nil {
		t.Error("LoadState on mismatched hash should fail")
	}

	// Trailing garbage after valid JSON object.
	for _, suffix := range []string{"corrupt", "{}"} {
		trailing := fmt.Sprintf(`{"schema":1,"session_hash":%q}%s`, SessionHash("sess-corrupt"), suffix)
		if err := os.WriteFile(p, []byte(trailing), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LoadState("sess-corrupt"); err == nil {
			t.Errorf("LoadState on trailing data (%q) should fail", suffix)
		}
	}
}

func TestCrashRetryDuplicateEventsDeduplicated(t *testing.T) {
	storeDir := t.TempDir()
	tr, err := NewTracker(storeDir, Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     10,
		WarnProductEdit: true,
	}, WithClock(fixedClock(time.Unix(1700000000, 0))))
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	// Inject a transient failure in state persistence after events.jsonl is written.
	realWrite := tr.store.write
	failOnce := true
	tr.store.write = func(dir, name string, data []byte, perm os.FileMode) error {
		if failOnce {
			failOnce = false
			return errors.New("simulated crash before state rename")
		}
		return realWrite(dir, name, data, perm)
	}

	if _, err := tr.OnObservation("sess-retry", Observation{Kind: ObsRead, Path: "a.go", Bytes: 100}); err == nil {
		t.Fatal("first OnObservation should fail on simulated write crash")
	}
	// Retry succeeds, appending a second EventReadNudge for the same (session, message).
	if dec, err := tr.OnObservation("sess-retry", Observation{Kind: ObsRead, Path: "a.go", Bytes: 100}); err != nil || !dec.Steer {
		t.Fatalf("retry OnObservation = (%+v, %v), want steer", dec, err)
	}
	if _, err := tr.OnObservation("sess-retry", Observation{Kind: ObsDelegate}); err != nil {
		t.Fatalf("delegate: %v", err)
	}

	m, err := tr.Metrics()
	if err != nil {
		t.Fatalf("Metrics: %v", err)
	}
	if m.ReadNudges != 1 || m.DelegatedAfterNudge != 1 || m.DelegationRate != 1.0 {
		t.Errorf("Metrics after post-append crash retry = %+v, want ReadNudges=1 DelegatedAfterNudge=1 DelegationRate=1.0", m)
	}
}

func TestConcurrentRaceSafety(t *testing.T) {
	storeDir := t.TempDir()
	cfg := Config{
		Role:            RoleOrchestrator,
		NudgeTokens:     25,
		WarnProductEdit: true,
		LockWait:        10 * time.Second,
	}
	tr1, err := NewTracker(storeDir, cfg)
	if err != nil {
		t.Fatalf("NewTracker(1): %v", err)
	}
	tr2, err := NewTracker(storeDir, cfg)
	if err != nil {
		t.Fatalf("NewTracker(2): %v", err)
	}
	trackers := []*Tracker{tr1, tr2}

	const workers = 8
	const iters = 10
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters*2)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			tr := trackers[id%len(trackers)]
			other := trackers[(id+1)%len(trackers)]
			// Half share one session; half use distinct sessions.
			sessID := fmt.Sprintf("shared-%d", id%2)
			for i := 0; i < iters; i++ {
				if err := tr.OnUserMessage(sessID); err != nil {
					errCh <- err
					return
				}
				if _, err := tr.OnObservation(sessID, Observation{Kind: ObsRead, Path: "internal/foo.go", Bytes: 200}); err != nil {
					errCh <- err
					return
				}
				if _, err := tr.OnObservation(sessID, Observation{Kind: ObsEdit, Path: "internal/foo.go"}); err != nil {
					errCh <- err
					return
				}
				if i%2 == 0 {
					if _, err := tr.OnObservation(sessID, Observation{Kind: ObsDelegate}); err != nil {
						errCh <- err
						return
					}
				}
				// Exercise concurrent readers via the second Tracker instance.
				if _, err := other.State(sessID); err != nil {
					errCh <- err
					return
				}
				if _, err := other.Events(); err != nil {
					errCh <- err
					return
				}
				m, err := other.Metrics()
				if err != nil {
					errCh <- err
					return
				}
				if m.DelegatedAfterNudge > m.ReadNudges || m.DelegationRate < 0 || m.DelegationRate > 1 {
					errCh <- fmt.Errorf("invalid concurrent metrics: %+v", m)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent tracker error: %v", err)
	}

	m, err := tr1.Metrics()
	if err != nil {
		t.Fatalf("Metrics: %v", err)
	}
	if m.ReadNudges == 0 || m.EditReminders == 0 {
		t.Errorf("expected non-zero concurrent metrics, got %+v", m)
	}
	if m.DelegatedAfterNudge > m.ReadNudges {
		t.Errorf("DelegatedAfterNudge (%d) must not exceed ReadNudges (%d)", m.DelegatedAfterNudge, m.ReadNudges)
	}
	if m.DelegationRate < 0 || m.DelegationRate > 1 {
		t.Errorf("DelegationRate = %v out of [0, 1]", m.DelegationRate)
	}
}
