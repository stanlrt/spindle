# Adaptive Agent & Gate Slot Sizing (Language-Agnostic)

Decouple lightweight agent-session concurrency from heavy-gate memory budgets, and let Spindle's host-scoped gate slot manager learn the actual peak memory (`rusage.Maxrss`) of each gate on this machine instead of assuming every gate needs 8 GiB or hardcoding language-specific heuristics.

## Decisions

### 1. Agent Session Concurrency (`internal/dispatch/machine.go`)
- Because heavy builds/tests are already serialized separately by `internal/jobs/gateslot.go`, lower `ramBytesPerTaskSlot` from `4 << 30` (4 GiB) to `2 << 30` (2 GiB) so lightweight LLM/docs/config sessions are not artificially forced down to `1` slot on a 4-vCPU / 7.6 GiB VM:
  - 4 vCPUs, 7.6 GiB RAM → `autoMaxTasks` returns `2` (was `1`).
  - 2 vCPUs, 3 GiB RAM → `1`.
  - 8 vCPUs, 16 GiB RAM → `4`.
  - 16 vCPUs, 32 GiB RAM → `6` (`maxAutoMaxTasks`).
- Update `internal/dispatch/machine_test.go` to cover these host sizes cleanly.

### 2. Observed Gate Peak RSS & Adaptive Slot Admission (`internal/jobs/gateslot.go`)
- Keep `internal/jobs/gateslot.go` 100% language-agnostic (zero hardcoded language, runtime, or compiler names).
- Add persistent, fail-open peak-RSS observation per gate slot name stored at `<hostDir>/gateslots/<name>.mem.json`:
  - `RecordGateMemory(name string, peakRSSBytes uint64) error`: updates an EWMA (or blended recent peak, e.g. `0.7 * prev + 0.3 * sample`, seeded directly on first sample) atomically. Ignores `peakRSSBytes == 0`.
  - `ObservedGateMemory(name string) (uint64, bool)`: reads the recorded byte estimate; returns `(0, false)` on missing/corrupt files.
- Add `GateSlotsForName(name string) int` (and update `AcquireGateSlot` to use `GateSlotsForName(name)` when `maxSlots <= 0`):
  - When no observation exists yet (`ObservedGateMemory` returns `false`), fall back to existing conservative `gateSlotsForHost(numCPU, ram, hasRAM)`.
  - When an observation `obsBytes > 0` exists:
    - Reserve 2 GiB headroom for OS + agent sessions (`usable = max(totalRAM - 2 GiB, totalRAM/2)`).
    - Compute `perSlot = max(obsBytes * 3 / 2, 512 MiB)` (50% safety margin).
    - Compute `ramSlots = max(usable / perSlot, 1)`.
    - Compute `cpuSlots`: for lightweight observed gates (`obsBytes < 1 GiB`), allow up to `max(numCPU/2, 1)`; for heavy gates (`obsBytes >= 1 GiB`), allow `max(numCPU/coresPerGateSlot, 1)`.
    - Return `min(ramSlots, cpuSlots, maxDefaultGateSlots)` clamped to `[1, maxDefaultGateSlots]`.
- Add unit tests in `internal/jobs/gateslot_test.go` verifying cold-start fallback, lightweight observed gate scaling (e.g. 64 MiB check on 4-core/8 GiB host → 2 slots), heavy observed gate throttling (e.g. 5 GiB build on 8-core/12 GiB host → 1 slot), and EWMA persistence.

### 3. Cross-Platform Peak RSS Measurement (`internal/gate/rusage_*.go`, `internal/gate/run.go`)
- Add tiny build-tagged helpers `peakRSSBytes(ps *os.ProcessState) uint64`:
  - `rusage_linux.go`: reads `syscall.Rusage.Maxrss * 1024` (Linux reports KiB).
  - `rusage_darwin.go`: reads `syscall.Rusage.Maxrss` (macOS reports bytes).
  - `rusage_other.go`: returns `0` (safe fallback on Windows/other OSes).
- After a gate command finishes in `internal/gate/run.go`, if `peakRSSBytes(ps) > 0`, best-effort record it via `jobs.RecordGateMemory(slotName, bytes)` (ignoring write errors so gate results are never disrupted).
