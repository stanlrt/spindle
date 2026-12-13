package jobs

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// idleScript builds a shell script that runs each sleep (seconds) in turn,
// writing "wake" to the log between them. The shell and every sleep append
// their pid to a file, and a cleanup kills, by recorded pid, those still
// running below this test process.
func idleScript(t *testing.T, sleeps ...string) []string {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pids")
	q := "'" + pidFile + "'"
	parts := []string{"echo $$ >> " + q}
	for i, s := range sleeps {
		if i > 0 {
			parts = append(parts, "echo wake")
		}
		parts = append(parts, "sleep "+s+" & echo $! >> "+q+"; wait")
	}
	t.Cleanup(func() { killRecordedBelow(t, pidFile) })
	return []string{"sh", "-c", strings.Join(parts, "; ")}
}

// killRecordedBelow kills the pids listed in pidFile that still run as
// descendants of this test process (so a reused pid is never hit).
func killRecordedBelow(t *testing.T, pidFile string) {
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	recorded := map[int]bool{}
	for _, f := range strings.Fields(string(b)) {
		if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
			recorded[pid] = true
		}
	}
	procs, _ := listBelow(os.Getpid())
	for _, p := range procs {
		if recorded[p.PID] && procStart(p.PID) == p.Start {
			syscall.Kill(p.PID, syscall.SIGKILL)
			if !waitPIDGone(p.PID, 5*time.Second) {
				t.Errorf("recorded process %d remains", p.PID)
			}
		}
	}
}

// saveIdleHooks restores the idle hooks and timings after the test.
func saveIdleHooks(t *testing.T) {
	oldEvery, oldAfter, oldHook, oldWait := idleSampleEvery, IdleAfter, OnIdle, onExitWait
	t.Cleanup(func() { idleSampleEvery, IdleAfter, OnIdle, onExitWait = oldEvery, oldAfter, oldHook, oldWait })
}

func TestIdleSetThenClearedOnExit(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 20 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { return 150 * time.Millisecond }
	var mu sync.Mutex
	var calls []*IdleState
	OnIdle = func(j *Job) { mu.Lock(); calls = append(calls, j.Idle); mu.Unlock() }

	dir := newJobsDir(t)
	id, done := superviseInProcess(t, dir, idleScript(t, "2"), time.Minute)
	waitFor(t, "idle recorded", func() bool { j, err := Get(dir, id); return err == nil && j.Idle != nil })
	j, _ := Get(dir, id)
	if !strings.Contains(j.Idle.WaitsOn, "(sleep)") {
		t.Errorf("WaitsOn = %q, want the sleeping leaf", j.Idle.WaitsOn)
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if j, _ = Get(dir, id); j.Idle != nil {
		t.Fatalf("Idle kept after the job ended: %+v", j.Idle)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 2 || calls[0] == nil || calls[len(calls)-1] != nil {
		t.Fatalf("OnIdle calls = %v, want set first and cleared last", calls)
	}
}

func TestNoWatchWithoutIdleAfter(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 10 * time.Millisecond
	IdleAfter = nil
	var called atomic.Bool
	OnIdle = func(*Job) { called.Store(true) }
	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, idleScript(t, "0.3"), time.Minute)
	<-done
	if called.Load() {
		t.Fatal("OnIdle called with no IdleAfter")
	}
}

// TestIdleClearedByActivity checks that output while the job is idle clears
// Idle (record and hook), and that the job then goes idle again.
func TestIdleClearedByActivity(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 20 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { return 150 * time.Millisecond }
	var mu sync.Mutex
	var calls []*IdleState
	OnIdle = func(j *Job) { mu.Lock(); calls = append(calls, j.Idle); mu.Unlock() }

	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, idleScript(t, "1", "1"), time.Minute)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	mu.Lock()
	defer mu.Unlock()
	// Expect set..., nil, set..., nil: at least two idle spells (activity
	// inside the job may add more), each cleared exactly once.
	var spells, clears int
	prevSet := false
	for _, c := range calls {
		if c != nil && !prevSet {
			spells++
		}
		if c == nil {
			if !prevSet {
				t.Fatalf("OnIdle cleared twice in a row: %v", calls)
			}
			clears++
		}
		prevSet = c != nil
	}
	if spells < 2 || clears != spells || prevSet {
		t.Fatalf("OnIdle calls = %v, want at least two idle spells each cleared once", calls)
	}
}

func TestIdleAfterPanicMeansNoWatch(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 10 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { panic("boom") }
	var logged bytes.Buffer
	onExitLog = &logged
	t.Cleanup(func() { onExitLog = os.Stderr })
	var called atomic.Bool
	OnIdle = func(*Job) { called.Store(true) }
	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, idleScript(t, "0.3"), time.Minute)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if called.Load() {
		t.Fatal("OnIdle called after IdleAfter panicked")
	}
	if !strings.Contains(logged.String(), "boom") {
		t.Errorf("panic message %q not sent to onExitLog", logged.String())
	}
}

// blockingIdleHook returns an OnIdle whose first call blocks for block. It
// records the order in which calls return and the most calls in flight.
func blockingIdleHook(block time.Duration) (hook func(*Job), finished func() []*IdleState, maxInFlight, inFlightNow *atomic.Int32) {
	var mu sync.Mutex
	var ended []*IdleState
	var inFlight, peak atomic.Int32
	var first atomic.Bool
	hook = func(j *Job) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if first.CompareAndSwap(false, true) {
			time.Sleep(block)
		}
		mu.Lock()
		ended = append(ended, j.Idle)
		mu.Unlock()
	}
	finished = func() []*IdleState {
		mu.Lock()
		defer mu.Unlock()
		return append([]*IdleState(nil), ended...)
	}
	return hook, finished, &peak, &inFlight
}

// settledIdleCalls waits until no OnIdle call runs and the last one to
// return was a clear, then checks that this stays so (a queued call would
// land within the pause), and returns the calls in the order they returned.
// Activity inside the job may add idle spells, so the count is not fixed.
func settledIdleCalls(t *testing.T, finished func() []*IdleState, inFlight *atomic.Int32) []*IdleState {
	t.Helper()
	settled := func() bool {
		got := finished()
		return inFlight.Load() == 0 && len(got) > 0 && got[len(got)-1] == nil
	}
	waitFor(t, "the OnIdle calls to settle on a clear", settled)
	time.Sleep(200 * time.Millisecond)
	if !settled() {
		t.Fatalf("OnIdle returns = %v after settling, want a clear last", finished())
	}
	return finished()
}

// TestIdleHookSerialized: a slow OnIdle holds back the periodic calls (one
// in flight, no call piling up per sample), and the clear call runs after
// it, so the clear is the last call to return.
func TestIdleHookSerialized(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 20 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { return 100 * time.Millisecond }
	// Shorter than the block: an abandoned call must still hold back the
	// next ones.
	onExitWait = 50 * time.Millisecond
	hook, finished, peak, inFlight := blockingIdleHook(500 * time.Millisecond)
	OnIdle = hook

	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, idleScript(t, "1"), time.Minute)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := settledIdleCalls(t, finished, inFlight)
	if p := peak.Load(); p != 1 {
		t.Errorf("OnIdle calls in flight peaked at %d, want 1", p)
	}
	if len(got) < 2 || got[0] == nil || got[len(got)-1] != nil {
		t.Fatalf("OnIdle returns = %v, want the blocked set first and the clear last", got)
	}
}

// TestIdleClearQueuedAfterStuckHook: when the running call outlasts
// onExitWait at the job's end, the clear call is queued behind it, so a
// late "set" never returns after the clear.
func TestIdleClearQueuedAfterStuckHook(t *testing.T) {
	saveIdleHooks(t)
	idleSampleEvery = 20 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { return 100 * time.Millisecond }
	onExitWait = 50 * time.Millisecond
	hook, finished, peak, inFlight := blockingIdleHook(time.Second)
	OnIdle = hook

	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, idleScript(t, "0.5"), time.Minute)
	start := time.Now()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if inFlight.Load() == 0 {
		t.Fatalf("the stuck call ended before the job (after %v); the test checks nothing", time.Since(start))
	}
	got := settledIdleCalls(t, finished, inFlight)
	if got[0] == nil {
		t.Fatalf("OnIdle returns = %v, want the stuck set first and the clear last", got)
	}
	if p := peak.Load(); p != 1 {
		t.Errorf("OnIdle calls in flight peaked at %d, want 1", p)
	}
}
