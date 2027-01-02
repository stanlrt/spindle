# Unify spindle statusline onto dispatch.Repo.Board and update local FSM state on task cancel

Eliminate drift between `spindle status` and `spindle statusline` by making `dispatch.Repo.Board` the single source of truth for both commands, and immediately reconciling local FSM state when `spindle task cancel` closes a task.

## Decisions

1. **Single source of truth in `internal/taskcli/statusline.go`:**
   - Replace the parallel hand-rolled reader over `.git/spindle/tasks/*.json` + `docs/spindle/tasks/` with `r.Board(ctx)` (using a strictly local timeout context `statuslineLocalTimeout` and zero network calls).
   - Map `taskstatus.Board` entries (`Open`, `Closed`, `Blocked`, etc.) directly into the existing V2 statusline summary renderer (`◐◓◑◒`, `▰▰▰▱▱`, `●`/`■`/`◆`/`✓`/`◉`/`⏵⏵`/`○`, ANSI colors, `NO_COLOR`, `SPINDLE_ASCII=1`, `TERM=dumb`, wide/medium/narrow tiers, and live cost segment if present).
   - Return empty output cleanly when the current directory is not a Spindle repository, and preserve the existing V2 idle ready line (`○ spindle ready` / `○ ready`) when a Spindle repository has zero open/active/attention tasks.

2. **Immediate local FSM update on `spindle task cancel` (`internal/dispatch/cancel.go`):**
   - When `spindle task cancel <id>` succeeds on trunk, immediately mark the local store task record as closed/cancelled (or apply the local close transition) so both `spindle status` and `spindle statusline` immediately stop showing the cancelled task as blocked/waiting-on-you even if `spindle serve` is not currently running.
   - Preserve existing cleanup behavior (worktree/branch cleanup still runs via `spindle serve` and never discards unmerged commits).
