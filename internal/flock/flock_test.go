//go:build unix

package flock

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const holdEnv = "SPINDLE_FLOCK_HELPER_HOLD"

// TestHelperProcess is not a test on its own: the cross-process test re-runs
// this test binary with holdEnv set to a lock path; the body takes the lock,
// signals readiness and waits to be killed.
func TestHelperProcess(t *testing.T) {
	path := os.Getenv(holdEnv)
	if path == "" {
		return
	}
	if _, err := Lock(path, 5*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.WriteFile(os.Getenv(holdEnv+"_READY"), []byte("ready"), 0o644)
	time.Sleep(time.Minute)
	os.Exit(0)
}

func TestKilledHolderReleasesLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.lock")
	ready := filepath.Join(dir, "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), holdEnv+"="+path, holdEnv+"_READY="+ready)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { cmd.Process.Kill() }) // only the recorded child
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper pid %d never took the lock", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}

	_, err := Lock(path, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "lock busy for 300ms") {
		t.Fatalf("Lock while child holds it = %v, want lock busy error", err)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	start := time.Now()
	unlock, err := Lock(path, time.Second)
	if err != nil {
		t.Fatalf("Lock after holder was killed: %v", err)
	}
	unlock()
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Errorf("acquire after kill took %s, want at once", elapsed)
	}
}

func TestLockExcludesGoroutines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.lock")
	var wg sync.WaitGroup
	counter := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := Lock(path, 10*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			c := counter
			time.Sleep(5 * time.Millisecond)
			counter = c + 1
			unlock()
		}()
	}
	wg.Wait()
	if counter != 8 {
		t.Errorf("counter = %d, want 8 (lock did not exclude)", counter)
	}
}

func TestLockKeepsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.lock")
	unlock, err := Lock(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("lock file must persist after unlock: %v", err)
	}
}

// Waiting for another goroutine of this process is bounded by the timeout.
func TestLockInProcessWaitTimesOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l")
	unlock, err := Lock(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	if _, err := Lock(path, 200*time.Millisecond); err == nil {
		t.Fatal("second Lock succeeded while the first is held")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("second Lock waited %v, want about 200ms", d)
	}
}

// Two spellings of one path share a gate.
func TestLockSpellingsShareGate(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(filepath.Join(dir, "l"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	other := filepath.Join(dir, "sub", "..", "l")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if u, err := Lock(other, 200*time.Millisecond); err == nil {
		u()
		t.Fatal("second spelling of the same path locked while held")
	}
}

// A zero timeout means try once: an uncontended Lock must succeed every time.
func TestLockZeroTimeoutUncontended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zero.lock")
	for i := 0; i < 1000; i++ {
		unlock, err := Lock(path, 0)
		if err != nil {
			t.Fatalf("iteration %d: uncontended Lock(path, 0) failed: %v", i, err)
		}
		unlock()
	}
}
