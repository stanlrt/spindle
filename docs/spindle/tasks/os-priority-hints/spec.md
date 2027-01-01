# Add language-agnostic heavy-gate slot queueing, OS priority hints, and SPINDLE_WORKERS

Control gate concurrency and OS scheduling priority in core Spindle using strictly language-agnostic OS primitives so repositories do not need hand-rolled `flock` scripts or hardcoded tool flags, and fast checks do not time out while waiting behind heavy full-suite gates.

## Decisions

1. **OS-abstracted priority helper (`internal/jobs/priority*.go`):**
   - Define `PriorityHint` (`"normal"`, `"high"`, `"urgent"`) and `Budget{Priority PriorityHint, Workers int}` with a single `ApplyBudget(cmd *exec.Cmd, b Budget) (cleanup func(), err error)` (or `ApplyProcessPriority(pid int, b Budget) error`) helper implemented via standard Go build tags:
     - `priority_linux.go`: lower `nice` / `ionice` priority (`PRIO_PROCESS` nice +10 for `normal`, +5 for `high`, 0 for `urgent`; best-effort I/O class/level where supported; gracefully ignore permission errors).
     - `priority_darwin.go`: `setpriority` (`PRIO_PROCESS`) + `IOPOL_THROTTLE` for `normal` / `IOPOL_STANDARD` for `high`/`urgent` (best-effort, non-fatal if disallowed).
     - `priority_windows.go`: `SetPriorityClass` (`BELOW_NORMAL_PRIORITY_CLASS` for `normal`, `NORMAL_PRIORITY_CLASS` for `high`, `ABOVE_NORMAL_PRIORITY_CLASS` for `urgent`) + Job Object limit hook where supported (must cross-compile cleanly with `GOOS=windows GOARCH=amd64`).
     - `priority_other.go`: safe no-op fallback.
   - Export `SPINDLE_TASK_PRIORITY=<priority>` and machine-sized `SPINDLE_WORKERS=<N>` (computed from `runtime.NumCPU()` and available memory via `DefaultWorkers()`) into gate and session subprocess environments.

2. **Spindle-owned heavy-gate concurrency slot (`internal/jobs/gateslot.go` & `internal/dispatch/check.go`):**
   - Provide a host-scoped heavy-gate slot pool (`AcquireGateSlot(ctx, name, maxSlots)` sized from machine CPU/RAM, default `1` on <=12 GiB RAM / <=4 cores, scaling up on larger hosts).
   - In `internal/dispatch/check.go`, acquire the heavy-gate slot **before** starting the per-gate execution timeout context for `full`-tier gates, so time spent waiting in queue for a heavy gate slot never counts against the gate's execution budget.
   - Do **not** queue fast `edited` or single-target acceptance checks behind the heavy `full`-tier gate slot.
   - Zero language-specific flags (`GOFLAGS`, `vitest`, `cargo`, `pytest`, etc.) anywhere in `internal/jobs` or `internal/dispatch`.
