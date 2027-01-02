# `spindle task draft` CLI, `.spindle/drafts/` Hook Fix, Live DAG Hooks, and Code-Generated Skills

Eliminate hand-written boilerplate when creating Spindle tasks, fix the false-positive orchestrator advisory on `.spindle/drafts/**`, add structural hook enforcement so agents never defer queuing tasks until a running batch finishes, and **generate Spindle's CLI-facing skills directly from Go code** (`go generate ./skills`) so skills and CLI can never drift.

## Decisions

### 1. Fix `.spindle/drafts/**` False Positive in `internal/nudge/`
- Update `isProductEditWithRoot` (and its path classifier in `internal/nudge/`) so any file under `.spindle/` (specifically `.spindle/drafts/**`, `.spindle/report.toml`, and `.spindle.toml`) is classified as a Spindle planning/control file — NEVER triggering `"Orchestrator advisory: ... is product code rather than a spindle planning/control file"`.
- Add unit tests in `internal/nudge/` proving `.spindle/drafts/foo/task.toml`, `.spindle/drafts/foo/spec.md`, and `.spindle/drafts/foo/checks/verify` do NOT trigger `ObsEdit` reminders, while normal product files (e.g. `internal/foo.go`) still DO.

### 2. Add `spindle task draft <id>` CLI (`internal/taskcli/draft.go`)
- Register `draft` as a subcommand of `spindle task` and export structured command/subcommand metadata (e.g. `TaskSubcommandSpecs()` in `internal/taskcli/`) so both `taskUsage` and the skill generator read from the exact same Go definitions.
- Syntax:
  ```text
  spindle task draft <id> --title "<title>" --touches "<glob1,glob2>" [--needs "<id1,id2>"] [--group "<slug>"] [--priority normal|high|urgent] [--spec "<markdown>" | --spec-file <path>] [--check "<name>=<command>"] [--question "<rule>::<question>"] [--dir <root>] [--overwrite]
  ```
- Behavior:
  - Validates `<id>` matches Spindle's kebab-case task ID rules (max 5 words, lowercase alphanumeric + hyphens; exits `2` on invalid ID or missing `--title` / `--touches`).
  - Creates `.spindle/drafts/<id>/` (or `<dir>/<id>/` when `--dir` is provided), refusing to overwrite an existing draft directory unless `--overwrite` is passed.
  - Writes a clean, schema-valid `task.toml` containing `title`, optional `needs`, optional `group`, optional `priority`, `touches`, and `[[accept]]` entries:
    - If `--check` is provided (repeatable, format `name=command` or just `name` for a stub), writes executable (`0755`) `checks/<name>` script (`#!/usr/bin/env bash\nset -euo pipefail\n...`) and adds `[[accept]]` with `check = "$SPINDLE_CHECKS/<name>"` (marking the first check `deliverable = true`).
    - Always includes `[[accept]]` for `gate = "affected"` when `[gates].affected` or an `affected` plugin is configured (falling back to `gate = "full"` otherwise, or omitted with `--no-full-gate`). Also ensure `spindle task add` accepts `gate = "affected"` whenever a loaded plugin provides `[commands] affected` (not only when `[gates].affected` is explicitly set in `.spindle.toml`).
    - If `--question` is provided (repeatable, format `rule::question`), adds a `question` acceptance entry.
  - Writes `spec.md` from `--spec`, `--spec-file`, or a clean template with `# <title>` and `## Decisions`.
  - Validates the generated draft with Spindle's task graph parser before printing:
    `drafted .spindle/drafts/<id> — run: spindle task add .spindle/drafts/<id>`
  - Never touches trunk or runs `git push`.

### 3. Structural Hook Enforcement for Live DAG Queuing (`internal/taskcli/hook.go`)
- **Live DAG reminder on `user-prompt-submit`:** When inside a Spindle repository that currently has >= 1 open task (read locally via `dispatch.Repo.Board`, bounded and fail-open), append a concise context reminder to `user-prompt-submit` hook output:
  `"Spindle live DAG is active (%d open): queue any new tasks immediately with \`spindle task draft\` + \`spindle task add\` (using --needs for dependencies) — never wait for the current batch to finish before queuing."`
- **Unqueued-draft guard on `stop`:** When `spindle hook stop` runs in the main repo (not inside a builder worktree with `SPINDLE_TASK` set):
  - Check `.spindle/drafts/*/task.toml` for any draft directory whose ID is NOT already present in open tasks (`docs/spindle/tasks/<id>`) AND NOT already closed (`docs/spindle/closed/<id>.tsv`) AND was modified recently (within the last 2 hours).
  - If such unqueued drafts exist, emit a stop advisory/block reminding the agent to either queue them now with `spindle task add .spindle/drafts/<id>` or remove them if intentionally abandoned.
  - Never block when there are no recent unqueued drafts, or when outside a Spindle repo, or inside a builder worktree.

### 4. Generate Skills Directly from Go Code (`skills/gen.go` + `go generate ./skills`)
- Add a `//go:generate go run ./gen` (or `skills/gen/main.go` invoked by `go generate ./skills`) that generates the CLI-derived sections of:
  - `skills/setup-spindle/SKILL.md`: derived directly from `initcmd.BuildQuestions(...)` (same Go structs powering `spindle init`'s `charm.land/huh/v2` wizard — exact option flags, plain-English summaries, and concise pros/cons, while keeping the skill <= 500 words and free of `testutil.BannedNames`). Under `[plugins]`, explicitly note the containment rule: every `[[skills]]` and `[commands]` path in a `plugin.toml` must live inside that plugin's own directory (no `..` or symlinks escaping the plugin folder), so agents wiring repo-local plugins never waste time probing symlink/traversal behavior. Under `[types.*]`, explicitly note that custom change types require `means = "<plain-English description>"` in addition to `paths` and `merge`.
  - `skills/writing-tasks/SKILL.md`: derived directly from `taskcli.TaskSubcommandSpecs()` (covering `spindle task draft`, `spindle task add`, and immediate live DAG queuing with `needs` even while `spindle serve` is running, preserving `TestWritingTasksExample` and <= 500 words).
- Add `TestGeneratedSkillsUpToDate` in `skills/skills_test.go` that runs the generator in-memory (or compares its output against the committed `SKILL.md` files) and fails if any generated skill file is out of date with the Go code — guaranteeing skills are literally generated from code with zero drift.
- Run `go generate ./skills` and commit the generated `SKILL.md` files.
