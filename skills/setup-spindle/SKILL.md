---
name: setup-spindle
description: Use when onboarding or configuring a repository for Spindle, or tailoring its gates, capabilities, plugins, and merge rules
---

# Setting up spindle

Onboard a repository in three passes: scaffold the defaults, verify the environment, then tailor `.spindle.toml` to how this repository builds and ships.

## 1. Initialize the repository

Run `spindle init --dry-run` to preview changes, then apply with:

- `spindle init --yes` in non-interactive or agent terminals to scaffold repository files and apply user-level status lines without waiting on a prompt.
- `spindle init --no-user` for repository-only scaffolding without modifying user-level harness settings.
- `spindle init` in an interactive terminal to review and confirm user-level changes.

`spindle init` creates `.spindle.toml` if missing, merges Spindle hooks into the repository hook files without overwriting existing hooks, and adds `.spindle/` to `.gitignore`.

Do not hardcode `max_tasks`, a default `profile`, or specific model names in `.spindle.toml`. Concurrency and profile selection are auto-detected per machine and overridden locally in `.spindle/local.toml`.

## 2. Verify health

Run `spindle doctor` and fix any warnings before starting work. If hooks were just installed in an active agent session, run `spindle session check` and follow its restart command so the session loads the new hooks.

## 3. Tailor `.spindle.toml`

Inspect the repository's CI workflows, build scripts, and sensitive directories, then refine four sections:

- **`[gates]` (`edited`, `affected`, `full`):**
  - `edited`: fast syntax, format, and lint checks scoped to files listed in `SPINDLE_CHANGED`.
  - `affected`: targeted unit tests for packages touched by the change (leave omitted if a plugin resolves affected targets).
  - `full`: the authoritative whole-repository check matching CI.
- **`[capabilities]`:** bind optional repo tools that tasks may declare, such as `browser` for end-to-end UI verification or specialized linters, keeping values concise and executable from the repository root.
- **`[plugins]`:** add `dirs = ["plugins"]` when the repository ships local Spindle plugins (for example custom gate planners or domain checks); omit when unused for zero overhead.
- **`[types.*]`:** keep `merge = "by-type"` at the top level and require human review (`merge = "ask"`) for high-risk change types such as `login`, `payments`, `migrations`, and `gates`. Add path globs matching where auth, billing, schema, and check scripts live.

Finish by re-running `spindle doctor` and committing the repository configuration files.
