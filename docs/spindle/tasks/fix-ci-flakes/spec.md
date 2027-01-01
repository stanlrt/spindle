# Fix Flaky Dispatch CI Tests and Group-PR Auto-Land Race

Eliminate three recurring CI flakes in `internal/dispatch` that randomly fail `main` and PR builds:

## Scope

1. **Group-PR auto-land race (`TestGroupedPRByTypeDoesNotStealAutoLandableTask`):**
   - Root cause: under `merge = "by-type"` with a landing backend, an auto-landable task with `group = "..."` can emit `Effect{Kind: Publish}` on `EventGatesPassed` before `followLanes` acquires a landing lane, causing `tryPublishGroup` to publish it into `spindle-group/<group>` (or a sibling's `tryPublishGroup` to include it while it is briefly in `MergeReady` with `Ref != ""`).
   - Fix in `internal/dispatch/candidate.go` / `pass.go`: do not publish an auto-landable task into a group PR (check whether the task is allowed to auto-land with a backend configured before `tryPublishGroup` / starting group publish, and exclude auto-landable siblings in `collectGroupMembers`).

2. **Git ref lock race in `internal/dispatch/check_test.go` (`TestCheckingGatesChangedInMergeReady`, `TestUnrelatedGateDoesNotRestartMergeReady`):**
   - Root cause: `check_test.go` calls raw `w.git("fetch", "-q")` while `serve` is concurrently fetching `refs/remotes/origin/main`, producing `error: cannot lock ref 'refs/remotes/origin/main'`.
   - Fix: replace raw `w.git("fetch", "-q")` calls in `check_test.go` with the existing lock-race-safe `w.fetch()` helper from `helpers_test.go`.

3. **Upkeep recheck flake (`TestPR9ReopenOpenAndClosedPartsNotifiesRunningAndRechecksClosed` in `human_parts_test.go`):**
   - Investigate why `upkeep recheck task opened on trunk` (`human_parts_test.go:513`) intermittently times out after ~90s under `-race` on CI (for example, `upkeep.go` queue/lock/commit conflict or `pass.go` not triggering upkeep after `Reopen` / `w.fetch()` timing).
   - Fix the underlying race cleanly so `TestPR9ReopenOpenAndClosedPartsNotifiesRunningAndRechecksClosed` passes reliably every run under `-race`.

## Decisions

- Fix real production races (not just sleep/timeout hacks).
- Verify all three tests pass 10 consecutive runs under `go test -race -count=10`.
- Keep changes scoped to `internal/dispatch/` and maintain 100% public-repo privacy.
