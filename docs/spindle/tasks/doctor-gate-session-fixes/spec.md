# Onboarding Polish: Gate Wait Visibility, Session Check Output, and Doctor Resilience

Fix four real-world onboarding friction points surfaced during fresh repository setup on `v0.1.12`:

## Decisions

### 1. `spindle gate run` Visibility (`cmd/spindle/cmd_gate.go`)
- When `spindle gate run --tier full` (or any heavy gate) has to wait for a host-scoped gate slot (`jobs.AcquireGateSlot`), emit a concise progress line to stderr after a short grace period (e.g. 500ms, or immediately when the first try-lock is busy):
  `spindle gate run: waiting for host gate slot "full" (another Spindle gate is running on this machine)...`
  so users/agents never think `spindle gate run --tier full` is hung!
- When `spindle gate run --tier edited` (or `--tier affected`) has `no matching gates`, append a concise plain-English hint explaining why (e.g. no changed files or no matching `[gates].edited` / `.spindle/gates/*` rules; use `--tier full` to test `[gates].full`).

### 2. `spindle session check` Post-Init Output (`internal/taskcli/session.go`)
- When `spindle session check` runs inside an active harness session (e.g. `agy`, `claude`, `codex` detected via env) in a Spindle-managed repo whose hook files (`.agents/hooks.json`, `.claude/settings.json`, `.codex/hooks.json`) exist on disk, and **no hook marker has been recorded yet for the current session**:
  - Do NOT exit 0 silently with empty stdout!
  - Print a clear actionable message explaining that hooks are configured in this repo but have not fired in this session yet, along with the restart/resume command (and exit non-zero or with the standard restart-needed status matching existing session-check conventions).
- Preserve all existing passing tests in `internal/taskcli/session_test.go` (outside a Spindle repo or when hooks have already fired for this session, exit 0 cleanly).

### 3. `spindle doctor` Profile Resilience on `[types.*]` Warnings (`internal/doctor/taskgraph.go`)
- When `.spindle.toml` has a non-fatal validation warning (such as a custom `[types.<name>]` missing `means`), `spindle doctor` must STILL decode and inspect `[profiles.*]` (falling back to partial TOML decoding of `[profiles.*]` if `ParseControl` fails on `[types.*]`), so a minor `[types.*]` warning NEVER causes configured harnesses (like `codex` or `agy`) to be misreported as `(not configured)`!
- Add a regression test in `internal/doctor/taskgraph_test.go` with a `.spindle.toml` containing a custom `[types.installers]` without `means` plus configured profiles, verifying the missing-`means` warning is reported AND the configured profiles are still recognized.

### 4. `spindle doctor` Exit Code on Optional/Inactive Harness Warnings (`internal/doctor/doctor.go`, `internal/harness/claudecode/doctor.go`)
- Add an informational/advisory distinction (or `Optional bool` on `doctor.Finding`, or check whether the warning belongs to a harness NOT used by the active profile or its reviewer):
  - When the active profile and its reviewer are both ready and repo config has no errors, a warning on an **inactive/optional** harness (such as `Claude Code does not trust ...` when the active profile is `agy` + `codex`) is still printed as `warn:` (or `note:`) for visibility, but MUST NOT cause `spindle doctor` to exit `1`!
  - Warnings on the **active** profile's executor or reviewer (or real config/hook errors) still cause `spindle doctor` to exit `1`.
- Preserve existing `internal/harness/claudecode/doctor_test.go` expectations and add a regression test in `internal/doctor/doctor_test.go` verifying exit `0` when only an optional/inactive harness warns.
