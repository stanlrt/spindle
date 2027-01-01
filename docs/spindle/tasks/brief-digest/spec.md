# Port `spindle brief` Compact Digest to V2

Port Spindle V1's compact `spindle brief` summary command onto the V2 task graph so humans and orchestrator agents can inspect wave progress, active work, blockers/friction, and recently closed tasks in at most 7 concise lines.

## Interfaces

1. **Pure formatter (`internal/taskstatus/brief.go`):**
   - `type BriefInput struct`: wraps `Input` plus `Since time.Time` and `Closed []task.ClosedTask` (or closed entries from `docs/spindle/closed/`) and `Width int`.
   - `func Brief(in BriefInput) string`: pure, deterministic renderer producing at most 7 non-empty lines:
     1. **Summary line:** `spindle: <percent>% (<done>/<total> tasks; <counts>)` (or `spindle: idle (0 open tasks)` when nothing is open and nothing closed since `--since`; or `spindle: <n> done since <window>` when all tasks finished).
     2. **Done line** (when any closed tasks exist, filtered by `Since` if non-zero): `done: <id1>, <id2>, ...` (or `done since <since>: ...`), capped cleanly to width.
     3. **Running line** (when any tasks are starting/building/checking/reviewing/merging/merge-ready): `running: <id> (<state>), ...`
     4. **Next line** (when any tasks are ready/held/waiting): `next: <id1>, <id2>, ...`
     5. **Blockers line** (when any tasks are blocked, refused, unreadable, or waiting on human approval): `blockers: <id>: <one-line reason>; ...`
     6. **Friction line** (when any open task has failed rounds, swings, or retries > 1): `friction: <id> (<rounds> rounds, <failed-rules>); ...`
     7. **Telemetry line** (when `in.Telemetry != nil && in.Telemetry.Overall.Slices > 0`): compact 1-line summary (e.g., `telemetry: r1=... x-vendor=... swings=...`).
   - Every omitted empty line is skipped; total output is strictly `<= 7` lines and each line fits within `Width` when `Width > 0`.

2. **CLI command (`internal/taskcli/brief.go`, `cmd/spindle/cmd_brief.go`):**
   - Register `spindle brief [--since <duration|rfc3339>]` in `cmd/spindle/cmd_brief.go`.
   - `--since` accepts Go durations (e.g., `1h`, `30m`, relative to `Now`) or RFC3339 timestamps (e.g., `2026-01-01T00:00:00Z`). Invalid `--since` exits with misuse code `2` and usage text.
   - Works cleanly in any Spindle repo (uses `r.Board(ctx)` and closed records); exits `0` with clear message if repo has no `.spindle.toml` or 0 tasks.

## Decisions

- **Pure `taskstatus.Brief`:** Keep all formatting pure in `internal/taskstatus` with zero git/filesystem/clock calls so unit tests are fast and deterministic.
- **Strictly <= 7 lines:** Never exceed 7 lines regardless of task count; truncate long task lists with `+N more`.
- **Do not touch existing `cmd/spindle/main.go` or `internal/taskcli/status.go`:** Register via `init()` in a new `cmd/spindle/cmd_brief.go` (matching `cmd_statusline.go` and `cmd_preview.go`).
- **Public repo privacy:** Use only generic test fixtures and IDs.
