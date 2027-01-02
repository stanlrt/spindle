# Fast-Path Squash-Merge Existing Green Approval PR on `spindle task approve`

Eliminate the redundant close-PR → re-run-full-local-gates → reopen/push loop when a human approves a task via `spindle task approve <id>` whose `spindle-ready/<id>` PR is already open on GitHub with green CI on the exact approved commit.

## Decisions

### 1. Fast-Path Eligibility (`internal/dispatch/candidate.go` & `internal/land/github.go`)
- When a task transitions to landing after `spindle task approve` (i.e. `rec.PullRequest` points to an open `spindle-ready/<id>` PR):
  - Check three safety conditions before taking the fast path:
    1. **Exact commit match:** The open PR's head commit/tree matches the approved candidate commit (and already includes the closing `docs/spindle/closed/<id>.tsv` / task deletion, or can be fast-forwarded cleanly).
    2. **Trunk unchanged:** `origin/main` has NOT moved since the PR branch was based/verified (zero rebase needed).
    3. **Green CI:** If remote CI checks exist on the PR (or `watch_pr_ci` is enabled), all PR checks are already green (`pass` / `success`).
  - When ALL three hold:
    - **Do NOT close the `spindle-ready/<id>` PR and do NOT re-run the local `[gates].full` command.**
    - Squash-merge the existing open PR directly via `land.GitHub` (`gh pr merge <num> --squash --delete-branch`), fetch `origin/main`, watch `main` CI if `[land] watch_main_ci = true`, mark the task landed/done, and clean up the worktree!
- When ANY condition does NOT hold (trunk moved so rebase is needed, PR checks are failing/pending, no open PR, or non-GitHub remote):
  - Fall back to the existing safe path (close stale PR if needed, rebase, run local gates, and land cleanly).

### 2. Tests
- Add unit tests in `internal/land/github_test.go` and `internal/dispatch/review_land_test.go` proving:
  1. Approved task with open green `spindle-ready/<id>` PR on current trunk squash-merges that exact PR without closing it and without re-running `[gates].full`.
  2. Approved task whose trunk moved since the PR was opened falls back cleanly to rebase + gate verification.
  3. Approved task whose PR has failing/pending checks does not fast-path merge.
