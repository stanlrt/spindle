---
name: writing-tasks
description: Use when a settled spec must become one or more tasks in the task graph of the repository
---

# Writing tasks

Start from a settled spec. Another session, which has not seen this conversation, builds each task.

## Size

One task is one bounded feature one session can build and verify end to end. Never split by file, layer or step, and avoid packing unrelated features together. Split only when parts can run in parallel and land alone. Do not split serial-coupled work: `spindle task add` refuses serial-only batches unless `--allow-serial` is passed for oversized (>3k-line) chains.

Leave a stub (`task.toml` with `title`, no `spec.md`) when the spec still needs the user or another task's result. It never starts.

## Files

Write each task in `.spindle/drafts/<id>/`, never in `docs/spindle/tasks/`. The id is kebab-case, at most five words, never reused.

- `spec.md`: all the builder must know, with exact interfaces and `## Decisions`.
- `checks/`: the check scripts.
- `task.toml`:
  - `needs`: tasks that must land first because this one uses their result. Shared files are no need; spindle holds colliding tasks.
  - `touches`: globs of files changed or created. A leading wildcard collides with every task; use `**` only for a sweep.
  - `group`: optional kebab-case slug to combine parallel tasks into one PR.
  - `priority`: optional `"normal"`, `"high"`, or `"urgent"` (bounded hotfix); change live via `spindle task priority`.
  - `accept`: one entry per rule, in order.

Example, `export-csv`:

```toml
title   = "Export reports as CSV"
needs   = ["report-model"]
touches = ["src/report/**", "docs/export.md"]

[[accept]]
rule        = "The installed command exports a report that reads back unchanged"
check       = "$SPINDLE_CHECKS/export-roundtrip"
deliverable = true

[[accept]]
rule     = "The guide explains every column to a new user"
question = "Which sentence explains each column?"
```

```markdown
# Export reports as CSV

`report export <id>` prints a header, then one line per row.

## Decisions

- Columns, explained in `docs/export.md`: `date`, `name`, `total`.
- An unknown id exits with 1.
```

## Judges

Give each entry one judge:

- `check`: a command from repo root (`SPINDLE_CHECKS` is `checks/`).
- `gate`: a trunk gate. Lasting rules become gates via the `metrics` skill.
- `question`: for a rule no command can check. Ask for evidence, not yes or no. Never drop the rule or fake a check.

This version refuses `human` entries; use `check`, `gate` or `question`.

Set `deliverable = true` on exactly one entry. It uses the real result as its user would, such as through the installed command.

## Checks

Write checks now; the builder must not.

1. Use only interfaces fixed by the spec: a command, file, or page.
2. Run each check on clean trunk; `spindle task add` refuses checks that already pass there.
3. Sharpen or remove any check that passes on trunk.

## Add

1. `spindle task add --check <dir>...` prints collisions.
2. Run `spindle task add <dir>...` (pushes to trunk) and fix refusals.
3. Run `spindle serve --until-done` (or `spindle serve`) to execute tasks.
4. Report ids, needs, stubs, and collisions.

To update an open task, edit its draft and re-add it.
