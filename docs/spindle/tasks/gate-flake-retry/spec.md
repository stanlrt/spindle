# Automatic 1x Gate Flake Retry and Flake Telemetry

Prevent transient test flakes (for example, CPU-contention timeouts on unrelated tests) from burning extra builder retries, triggering false "redesign" prompts, or hitting the 3-round `BlockedByRule` limit during `Checking`.

## Scope

1. **1x in-checkout flake retry in `internal/dispatch/check.go`:**
   - During `j.check`, when a blocking trunk gate (`extraGates` with `Blocks == gate.Yes`), a candidate version of a modified gate, or a tier gate (`[gates].full`, `[gates].affected`, `[gates].edited`) returns `gate.Failed` (exit non-zero — NOT `gate.CouldNotRun`), re-run that exact command **once** inside the same clean checkout before accepting the failure.
   - Write the retry output to a sibling log file (e.g. `gate-<name>-retry.log` or `tier-<tier>-retry.log`) and preserve the initial failure log so debugging remains possible.
   - If the immediate retry returns `gate.Passed`:
     - Use the passing result (do NOT emit `EventGatesFailed`, do NOT blame the builder, do NOT run the broken-main trunk comparison for that gate).
     - Increment a per-task flake counter so telemetry records that a flake occurred.
     - For `[gates].full`, persist the passing full-gate receipt on `candCodeTree` just like a first-try pass.
   - If the immediate retry ALSO fails (or `CouldNotRun`):
     - Keep the failure result and proceed through the exact existing `EventGatesFailed` / `EventMainBroken` / `rounds.Decide` flow unchanged.
   - Never retry `[[accept]]` task milestone checks (`MilestoneCheck`) — only trunk/tier gates (`extraGates`, modified candidate gates, and `[gates]` tiers) are retried once.
   - Allow disabling retries via environment variable `SPINDLE_GATE_FLAKE_RETRIES=0` (default `1`; values `< 0` clamped to `0`, values `> 2` clamped to `2`) so tests or strict CI environments can opt out or tune it cleanly.

2. **Flake telemetry in `internal/telemetry` and `internal/dispatch/telemetry.go`:**
   - Add `GateFlakes int` (`json:"gate_flakes,omitempty"`) to `telemetry.Record` in `internal/telemetry/record.go` (validate `GateFlakes >= 0`).
   - Aggregate total/weighted `GateFlakes` in `internal/telemetry/aggregate.go` (`GroupSummary.GateFlakes int`, `Summary.Overall.GateFlakes int`) and display `flakes=<n>` in `FormatSummary` when `GateFlakes > 0` (leaving existing output unchanged when `GateFlakes == 0`).
   - Track per-task flake count in `internal/dispatch/telemetry.go` (`noteTaskGateFlake(taskID string)`) and write it into the emitted `telemetry.Record.GateFlakes` when the task slice closes/blocks/cancels.

## Decisions

- **Same clean checkout for the 1x retry:** Running the retry inside the same clean checkout allows incremental/cached test runners to re-run only the failed subset quickly (often 1–2s) instead of paying a second full setup + clean-checkout cost.
- **Only retry `gate.Failed`, never `gate.CouldNotRun`:** Infrastructure/setup/timeout errors (`CouldNotRun`) already route to `EventGateError` with its own retry row.
- **Zero-change default formatting when no flakes occur:** `FormatSummary` omits `flakes=...` when `GateFlakes == 0` so all existing golden/status tests stay unchanged.
- **Public repo privacy:** Use only generic test names and commands (no personal paths, emails, private repo names, or hardcoded model names).
