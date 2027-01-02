# `spindle task draft` CLI, `.spindle/drafts/` Hook Fix, and Live DAG Queuing Enforcement

Eliminate hand-written boilerplate when creating Spindle tasks, fix the false-positive orchestrator advisory on `.spindle/drafts/**`, and add structural hook enforcement so agents never defer queuing tasks until a running batch finishes or stop with unqueued drafts sitting on disk.

## Decisions

### 1. Fix `.spindle/drafts/**` False Positive in `internal/nudge/`
- Update `isProductEditWithRoot` (and its path classifier in `internal/nudge/`) so any file under `.spindle/` (specifically `.spindle/drafts/**`, `.spindle/report.toml`, and `.spindle.toml`) is classified as a Spindle planning/control file — NEVER triggering `"Orchestrator advisory: ... is product code rather than a spindle planning/control file"`.
- Add unit tests in `internal/nudge/` proving `.spindle/drafts/foo/task.toml`, `.spindle/drafts/foo/spec.md`, and `.spindle/drafts/foo/checks/verify` do NOT trigger `ObsEdit` reminders, while normal product files (e.g. `internal/foo.go`) still DO.

### 2. Add `spindle task draft <id>` CLI (`internal/taskcli/draft.go`)
- Register `draft` as a subcommand of `spindle task` (and document it in `taskUsage` in `internal/taskcli/taskcli.go`).
- Syntax:
  ```text
  spindle task draft <id> --title "<title>" --touches "<glob1,glob2>" [--needs "<id1,id2>"] [--group "<slug>"] [--priority normal|high|urgent] [--spec "<markdown>" | --spec-file <path>] [--check "<name>=<command>"] [--question "<rule>::<question>"] [--dir <root>] [--overwrite]
  ```
- Behavior:
  - Validates `<id>` matches Spindle's kebab-case task ID rules (max 5 words, lowercase alphanumeric + hyphens; exits `2` on invalid ID or missing `--title` / `--touches`).
  - Creates `.spindle/drafts/<id>/` (or `<dir>/<id>/` when `--dir` is provided), refusing to overwrite an existing draft directory unless `--overwrite` is passed.
  - Writes a clean, schema-valid `task.toml` containing `title`, optional `needs`, optional `group`, optional `priority`, `touches`, and `[[accept]]` entries:
    - If `--check` is provided (repeatable, format `name=command` or just `name` for a stub), writes executable (`0755`) `checks/<name>` script (`#!/usr/bin/env bash\nset -euo pipefail\n...`) and adds `[[accept]]` with `check = "$SPINDLE_CHECKS/<name>"` (marking the first check `deliverable = true`).
    - Always includes `[[accept]]` for `gate = "full"` unless `--no-full-gate` is passed.
    - If `--question` is provided (repeatable, format `rule::question`), adds a `question` acceptance entry.
  - Writes `spec.md` from `--spec`, `--spec-file`, or a clean template with `# <title>` and `## Decisions`.
  - Validates the generated draft with Spindle's task graph parser before printing:
    `drafted .spindle/drafts/<id> — run: spindle task add .spindle/drafts/<id>`
  - Never touches trunk or runs `git push` (drafting stays strictly local until `spindle task add`).

### 3. Structural Hook Enforcement for Live DAG Queuing (`internal/taskcli/hook.go`)
- **Live DAG reminder on `user-prompt-submit`:** When inside a Spindle repository that currently has >= 1 open task (read locally via `dispatch.Repo.Board`, bounded and fail-open), append a concise context reminder to `user-prompt-submit` hook output:
  `"Spindle live DAG is active (%d open): queue any new tasks immediately with \`spindle task draft\` + \`spindle task add\` (using --needs for dependencies) — never wait for the current batch to finish before queuing."`
- **Unqueued-draft guard on `stop`:** When `spindle hook stop` runs in the main repo (not inside a builder worktree with `SPINDLE_TASK` set):
  - Check `.spindle/drafts/*/task.toml` for any draft directory whose ID is NOT already present in open tasks (`docs/spindle/tasks/<id>`) AND NOT already closed (`docs/spindle/closed/<id>.tsv`) AND was modified recently (within the last 2 hours).
  - If such unqueued drafts exist, emit a stop advisory/block reminding the agent to either queue them now with `spindle task add .spindle/drafts/<id>` or remove them if intentionally abandoned.
  - Never block when there are no recent unqueued drafts, or when outside a Spindle repo, or inside a builder worktree.

### 4. Update `skills/writing-tasks/SKILL.md` & Add CLI-to-Skill Drift Test
- Mention `spindle task draft <id> ...` as the fast way to scaffold `.spindle/drafts/<id>/` with executable `checks/` and valid `task.toml`.
- Explicitly state: **Queue new tasks immediately into the live DAG with `needs = [...]` even while `spindle serve` is already running — never wait for an in-progress batch to finish before adding follow-up tasks.**
- Preserve `TestSkills` word limit (<= 500 words), `BannedNames`, and `TestWritingTasksExample`.
- Add a CLI-to-skill parity test (`TestSkillsCLICommandsExist` in `cmd/spindle/main_test.go` or `internal/taskcli/draft_test.go`) that scans every `` `spindle <cmd> [subcmd]` `` reference across all embedded `skills.All()` and fails if any referenced command or `task` subcommand does not exist in the real registered CLI — guaranteeing zero CLI/skill drift in CI.
