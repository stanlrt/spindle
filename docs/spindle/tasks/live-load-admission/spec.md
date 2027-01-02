# Live RAM & CPU Load-Based Task Admission

Replace purely static startup `autoMaxTasks` caps with live machine-pressure admission so Spindle automatically scales up concurrency when the machine has headroom (no manual `.spindle/local.toml` tuning needed) and automatically pauses new admissions when available RAM drops or CPU load spikes.

## Decisions

### 1. Live Host Pressure Probes (`internal/dispatch/machine.go`)
- Add OS-abstracted, fail-open probes on `MachineEnv` (injectable for deterministic unit tests):
  - `availRAMBytes() (uint64, bool)`: reads `MemAvailable:` from `/proc/meminfo` on Linux (falling back cleanly to `(0, false)` on other OSes or unreadable procfs).
  - `loadAvg1() (float64, bool)`: reads 1-minute load average from `/proc/loadavg` on Linux (falling back cleanly to `(0, false)` on other OSes).
- Add `CanAdmitTask(running int) (ok bool, reason string)` on `MachineEnv`:
  - Always returns `(true, "")` when `running == 0` so at least 1 task can always make forward progress even on a busy machine.
  - When `running > 0`:
    - If `availRAMBytes` is known and `< 1536 MiB` (`1.5 GiB`), return `(false, "low available memory")` so the box never thrashes swap/OOMs.
    - If `loadAvg1` is known and `> float64(numCPU) * 1.5`, return `(false, "high CPU load")`.
    - Otherwise return `(true, "")`.
- Raise the soft auto-ceiling (`autoMaxTasks`) when `max_tasks` is NOT explicitly set in `.spindle.toml` / `.spindle/local.toml` / `SPINDLE_MAX_TASKS`:
  - Allow up to `min(max(numCPU, 2), maxAutoMaxTasks)` (so a 4-vCPU / 7.6 GiB box can naturally run up to 4 lightweight/LLM tasks when RAM & CPU are plentiful, while `CanAdmitTask` dynamically throttles if pressure rises, and `gateslot.go` serializes heavy builds!).
  - Preserve explicit `max_tasks` overrides verbatim whenever `control.MaxTasksSet` or local/env override is set.

### 2. Scheduler Admission Hook (`internal/dispatch/admission.go` / `board.go`)
- Before starting a ready task in `spindle serve`, check `CanAdmitTask(activeCount)` (when `max_tasks` is auto-sized, or always as a safety guard when `activeCount > 0`).
- If throttled by live pressure, hold the ready task briefly (it retries automatically on the next serve tick once RAM/CPU headroom returns) without marking it blocked or failed.
- Add unit tests in `internal/dispatch/machine_test.go` and `internal/dispatch/admission_test.go` covering:
  - Plentiful RAM + low load → admits up to auto-ceiling (`4` on 4-vCPU host).
  - Low `MemAvailable` (< 1.5 GiB) with `running >= 1` → throttles new admissions, still admits when `running == 0`.
  - High 1-min loadavg (> `1.5 * numCPU`) with `running >= 1` → throttles new admissions.
  - Explicit `max_tasks` override respected.
