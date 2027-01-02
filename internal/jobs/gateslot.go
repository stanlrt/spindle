package jobs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
)

const (
	defaultGateSlotName  = "full"
	smallHostMaxCores    = 4
	smallHostMaxRAMBytes = 12 << 30 // 12 GiB
	ramBytesPerGateSlot  = 8 << 30  // 8 GiB per heavy-gate slot on larger hosts
	coresPerGateSlot     = 4
	maxDefaultGateSlots  = 4
)

// gateSlotPoll is how often AcquireGateSlot retries when all slots are busy.
// Tests shorten it.
var gateSlotPoll = 50 * time.Millisecond

// DefaultGateSlots computes the host-scoped heavy-gate concurrency limit from
// host CPU cores and total RAM. Hosts with <=4 cores or <=12 GiB RAM default
// to 1 slot; larger hosts scale up cleanly up to maxDefaultGateSlots.
func DefaultGateSlots() int {
	ram, ok := hostRAMBytes()
	return gateSlotsForHost(hostNumCPU(), ram, ok)
}

func gateSlotsForHost(numCPU int, totalRAMBytes uint64, hasRAM bool) int {
	if numCPU <= smallHostMaxCores {
		return 1
	}
	if hasRAM && totalRAMBytes > 0 && totalRAMBytes <= smallHostMaxRAMBytes {
		return 1
	}
	slots := min(max(numCPU/coresPerGateSlot, 1), maxDefaultGateSlots)
	if hasRAM && totalRAMBytes > 0 {
		ramSlots := totalRAMBytes / ramBytesPerGateSlot
		if ramSlots < 1 {
			ramSlots = 1
		}
		if ramSlots < uint64(slots) {
			slots = int(ramSlots)
		}
	}
	return slots
}

// gateSlotsDir returns <hostDir>/gateslots (or SPINDLE_GATE_SLOTS_DIR when set
// to an absolute path, for isolated test runs), creating it when missing.
func gateSlotsDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv("SPINDLE_GATE_SLOTS_DIR")); override != "" && filepath.IsAbs(override) {
		if err := os.MkdirAll(override, 0o700); err != nil {
			return "", fmt.Errorf("jobs: gate slot: create %s: %w", override, err)
		}
		return override, nil
	}
	host, err := hostDir()
	if err != nil {
		return "", fmt.Errorf("jobs: gate slot: host directory: %w", err)
	}
	dir := filepath.Join(host, "gateslots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("jobs: gate slot: create %s: %w", dir, err)
	}
	return dir, nil
}

// AcquireGateSlot acquires one host-scoped heavy-gate slot for name out of
// maxSlots (defaulting to DefaultGateSlots when maxSlots <= 0). It waits until
// a slot is free or ctx is cancelled, and returns an idempotent release func.
// Kernel file locks back the slots so contention is enforced across both
// goroutines in one process and separate processes on the same host, and
// crashed holders release automatically.
func AcquireGateSlot(ctx context.Context, name string, maxSlots int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = defaultGateSlotName
	}
	if !exclusiveName.MatchString(name) {
		return nil, fmt.Errorf("jobs: invalid gate slot name %q", name)
	}
	if maxSlots <= 0 {
		maxSlots = DefaultGateSlots()
	}
	dir, err := gateSlotsDir()
	if err != nil {
		return nil, err
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for i := range maxSlots {
			lockPath := filepath.Join(dir, fmt.Sprintf("%s.slot-%d.lock", name, i))
			unlock, ok, err := flock.TryLock(lockPath)
			if err != nil {
				return nil, fmt.Errorf("jobs: gate slot %q: %w", name, err)
			}
			if ok {
				var once sync.Once
				return func() { once.Do(unlock) }, nil
			}
		}
		timer := time.NewTimer(gateSlotPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
