---
name: writing-tasks
description: Use when a settled spec must become one or more tasks in the task graph of the repository
disable-model-invocation: true
user-invocable: false
---

# Writing tasks

Start from a settled spec. Another session, which has not seen this conversation, builds each task.

## Size

One task is one whole feature for a frontier model. Never split by file, layer or step. Split only when each part can land and be used alone, by a user or by another task.

Leave a stub when the spec still needs the user or the result of another task. A stub has a `task.toml` with a `title`, but no `spec.md`. It never starts.

## Files

Write each task in `.spindle/drafts/<id>/`, never in `docs/spindle/tasks/`. The id is kebab-case, at most five words, never reused.

- `spec.md`: all the builder must know, with exact interfaces and `## Decisions`.
- `checks/`: the check scripts.
- `task.toml`:
  - `needs`: ids of tasks that must land first because this one uses their result. Shared files are no need: spindle holds a task that collides with a running one.
  - `touches`: globs of all files the task will change or create. A glob that starts with a wildcard collides with every task. Use `**` only for a sweep.
  - `accept`: one entry per rule that must hold, in the order the work reaches them.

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

- `check`: a command, run from the repository root. `SPINDLE_CHECKS` is the task's `checks/` folder.
- `question`: for a rule that no command can check. Ask for evidence, not yes or no. Never drop the rule or fake a check.

This version refuses `human` entries and has no gates: use `check` or `question`.

Set `deliverable = true` on exactly one entry. It uses the real result as its user would, such as through the installed command.

## Checks

Write the checks now; the builder must not.

1. Use only interfaces that the spec fixes: a command, a file, a page.
2. Run each check on a clean checkout of trunk. It must fail because the work is missing, not because the check is broken.
3. A check that passes there proves nothing. Sharpen or remove it.

This version only prints checks and questions in the pull request. Tell the user that nothing runs or answers them.

## Add

1. `spindle task add --check <dir>...` prints the collisions.
2. Run `spindle task add <dir>...`. It pushes to trunk. Fix each refusal.
3. Tell the user the ids, needs, stubs and collisions.

To correct an open task, change its draft and add it again.
