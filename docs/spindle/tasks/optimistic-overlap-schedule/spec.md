# Opt-In `[schedule] overlap = "optimistic"` for High-Throughput Software Factories

Allow repositories to configure `[schedule] overlap = "strict" | "optimistic"` in `.spindle.toml` so large multi-worker teams can run tasks with overlapping `touches` globs in parallel and rely on git 3-way rebase + Spindle's existing builder conflict-resolution loop, while keeping `"strict"` as the safe default.

## Decisions

### 1. Configuration (`internal/dispatch/control.go`)
- Add `Overlap string` (or typed `OverlapMode`: `OverlapStrict = "strict"`, `OverlapOptimistic = "optimistic"`) to `ScheduleConfig` with TOML key `overlap` under `[schedule]`.
- Default when omitted or empty: `"strict"` (100% backwards-compatible).
- Reject any value other than `""`, `"strict"`, or `"optimistic"` in `ParseControl` with a clear error message naming `[schedule] overlap`.

### 2. Scheduler & Graph View (`internal/task/view.go`, `internal/dispatch/board.go`, `internal/dispatch/commands.go`)
- When `control.Schedule.Overlap == "strict"` (default): preserve exact existing behavior — tasks with overlapping `touches` (outside `control.Shared`) are marked `task.Held` and held back while an overlapping task is active.
- When `control.Schedule.Overlap == "optimistic"`:
  - Explicit dependencies (`needs = [...]`) are STILL strictly enforced (a task waiting on `needs` never starts early).
  - File-overlap holdback (`task.Held`) is NOT applied: two independent tasks whose `touches` overlap are both `task.Ready` and can run in parallel when worker slots (`max_tasks`) allow.
  - `spindle task add` / `--check` does not falsely claim `"will not run beside"` when `overlap = "optimistic"` (or clearly notes optimistic overlap is enabled).

### 3. Safe Landing & Conflict Resolution (`internal/dispatch/candidate.go` & tests)
- Verify end-to-end in dispatch tests (`internal/dispatch/priority_schedule_test.go` or a dedicated test file):
  1. Two tasks touching the same file (e.g., `app.go` at different lines) start in parallel under `[schedule] overlap = "optimistic"` with `max_tasks = 2`.
  2. When task A lands first, task B rebases cleanly via git 3-way merge without losing A's changes and lands cleanly.
  3. When task A and task B edit the exact same line (real merge conflict), Spindle routes task B back to its builder session for conflict resolution and lands cleanly once resolved.
  4. Under `"strict"` (default), task B remains `Held` until task A finishes.
  5. Explicit `needs = ["a"]` still blocks task B even under `"optimistic"`.

### 4. Team Onboarding Option (`internal/initcmd/`)
- Add optional `--overlap strict|optimistic` flag to `spindle init` and include `id: "overlap"` in `BuildQuestions(rc)` (with plain, jargon-free English Pros/Cons explaining zero-conflict predictability vs higher factory parallelism with automatic rebase/conflict resolution; defaulting to `"strict"`).
- Render `overlap = "optimistic"` under `[schedule]` in `.spindle.toml` when `"optimistic"` is selected.
