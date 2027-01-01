# Add optional remote CI watching for PRs and main before final cleanup

Allow repositories to opt into watching remote GitHub Actions CI checks on open Spindle PRs and post-merge `main` commits before marking work fully settled/cleaned up.

## Decisions

1. **Configuration (`[land]` in `.spindle.toml`, parsed in `internal/dispatch/control.go`):**
   - Add to `LandConfig`:
     - `WatchPRCI bool` (`watch_pr_ci`, default `false`)
     - `WatchMainCI bool` (`watch_main_ci`, default `false`)
     - `CITimeout time.Duration` (`ci_timeout`, default `15m`)
   - Validate `ci_timeout > 0` when set.

2. **Remote CI check watcher (`internal/land/watch.go` & `internal/land/github.go`):**
   - Define `CheckState` (`CheckPending`, `CheckPassed`, `CheckFailed`) and `CheckResult{State CheckState, Failed []FailedCheck}` where `FailedCheck` records `Name`, `Conclusion`, and `URL`.
   - Implement `GitHub.PRChecks(ctx, prRef)` (via `gh pr checks --json name,state,bucket,link`) and `GitHub.CommitChecks(ctx, commitSHA)` (via `gh api repos/{owner}/{repo}/commits/{sha}/check-runs`) plus a `WatchChecks(ctx, pollInterval, fetch)` loop that polls until all checks pass, any check fails, or `ctx` expires.
   - Treat zero registered checks after a short grace period as `CheckPassed` (so repos without GitHub Actions workflows never stall).

3. **Dispatch integration (`internal/dispatch/candidate.go`):**
   - When `Land.WatchPRCI` is true and a task has a published PR, poll PR checks before considering the PR ready/mergeable and report failing check names + URLs in the failure detail.
   - When `Land.WatchMainCI` is true and a task lands on `main`, wait for `CommitChecks` on the landed commit SHA (bounded by `Land.CITimeout`) before finalizing worktree cleanup, surfacing any post-merge `main` CI failure clearly.
   - Keep both flags `false` by default so existing repositories and offline/local-bare-remote tests have zero behavioral change.
