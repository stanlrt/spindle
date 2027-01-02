package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func withTestGateSlotEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	origHostDir := hostDir
	origPoll := gateSlotPoll
	hostDir = func() (string, error) { return dir, nil }
	gateSlotPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		hostDir = origHostDir
		gateSlotPoll = origPoll
	})
}

func TestGateSlotDefaultSizing(t *testing.T) {
	t.Parallel()
	const gib = uint64(1 << 30)
	cases := []struct {
		name   string
		cpus   int
		ram    uint64
		hasRAM bool
		want   int
	}{
		{"4 cores 32 GiB stays 1", 4, 32 * gib, true, 1},
		{"8 cores 12 GiB stays 1", 8, 12 * gib, true, 1},
		{"8 cores 8 GiB stays 1", 8, 8 * gib, true, 1},
		{"8 cores 16 GiB scales to 2", 8, 16 * gib, true, 2},
		{"12 cores 24 GiB scales to 3", 12, 24 * gib, true, 3},
		{"16 cores 32 GiB scales to 4", 16, 32 * gib, true, 4},
		{"32 cores 64 GiB capped at 4", 32, 64 * gib, true, 4},
		{"8 cores unknown ram scales to 2", 8, 0, false, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gateSlotsForHost(tc.cpus, tc.ram, tc.hasRAM); got != tc.want {
				t.Errorf("gateSlotsForHost(%d, %d, %v) = %d, want %d", tc.cpus, tc.ram, tc.hasRAM, got, tc.want)
			}
		})
	}
	if s := DefaultGateSlots(); s < 1 {
		t.Fatalf("DefaultGateSlots() = %d, want >= 1", s)
	}
}

func TestGateSlotSerializesSingleSlot(t *testing.T) {
	withTestGateSlotEnv(t)

	ctx := context.Background()
	release1, err := AcquireGateSlot(ctx, "full", 1)
	if err != nil {
		t.Fatalf("AcquireGateSlot #1: %v", err)
	}

	var acquired atomic.Bool
	done := make(chan error, 1)
	go func() {
		release2, err := AcquireGateSlot(ctx, "full", 1)
		if err != nil {
			done <- err
			return
		}
		acquired.Store(true)
		release2()
		done <- nil
	}()

	time.Sleep(30 * time.Millisecond)
	if acquired.Load() {
		t.Fatal("second waiter acquired slot while first holder still held it")
	}

	// Release is idempotent.
	release1()
	release1()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AcquireGateSlot #2: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second AcquireGateSlot after release")
	}
	if !acquired.Load() {
		t.Fatal("second waiter never marked acquired")
	}
}

func TestGateSlotMultipleSlotsAndCancel(t *testing.T) {
	withTestGateSlotEnv(t)

	ctx := context.Background()
	r1, err := AcquireGateSlot(ctx, "full", 2)
	if err != nil {
		t.Fatalf("AcquireGateSlot #1: %v", err)
	}
	defer r1()

	r2, err := AcquireGateSlot(ctx, "full", 2)
	if err != nil {
		t.Fatalf("AcquireGateSlot #2: %v", err)
	}
	defer r2()

	waitCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	_, err = AcquireGateSlot(waitCtx, "full", 2)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireGateSlot #3 = %v, want context.DeadlineExceeded", err)
	}
}

func TestGateSlotInvalidName(t *testing.T) {
	withTestGateSlotEnv(t)

	if _, err := AcquireGateSlot(context.Background(), "../escape", 1); err == nil {
		t.Fatal("expected invalid gate slot name to fail")
	}
}

func TestGateSlotEnvOverrideIsolatesLocks(t *testing.T) {
	withTestGateSlotEnv(t)

	ctx := context.Background()
	outerRelease, err := AcquireGateSlot(ctx, "full", 1)
	if err != nil {
		t.Fatalf("outer AcquireGateSlot: %v", err)
	}
	defer outerRelease()

	// Isolating SPINDLE_GATE_SLOTS_DIR prevents inner test suites from
	// deadlocking against an outer full.slot-0.lock held by spindle serve.
	t.Setenv("SPINDLE_GATE_SLOTS_DIR", t.TempDir())
	innerCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	innerRelease, err := AcquireGateSlot(innerCtx, "full", 1)
	if err != nil {
		t.Fatalf("inner AcquireGateSlot with SPINDLE_GATE_SLOTS_DIR: %v", err)
	}
	innerRelease()
}
