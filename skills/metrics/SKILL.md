---
name: metrics
description: Use when turning a stated repository rule into a gate, proving plants, comparing overlapping rules, or configuring gate tiers
---

# Metrics and gates

A metric is a standing rule; a gate checks it. One-task rules go in `task.toml` (`writing-tasks`); lasting rules become gates.

## Folder and `gate.toml`

Draft in `.spindle/drafts/<name>/`, never under `docs/spindle/gates/` (kebab-case, <= 60 chars). Builders cannot run `gate add`; commit `blocks = "proposed"` under `docs/spindle/gates/<name>/` on the branch.

- Required: `rule`, `source`, `owner`, `inputs` (governed/read globs), and one judge:
  - `cmd`: from repo root (`SPINDLE_COMMIT`); exit `0` pass, `75` could not run, other non-zero fail. Wrap external checks or numeric bounds in `cmd`.
  - `question`: end-reviewer question asking for evidence when no command fits.
- Optional: `owns` (check files), `versions` (stdout tool versions), `env` (var names), `budget` (`"60s"`; killed at 3x), `when` (`"edit"` or `"land"`), `blocks` (`"proposed"`, `"yes"`, `"no"`). New `cmd` gates start `"proposed"`; `question` gates default `"yes"`.

Example, `core-imports`:

```toml
rule     = "Core modules never import legacy packages"
source   = "architecture decision, 2026-12-27"
owner    = "maintainers"
cmd      = "scripts/check-imports"
inputs   = ["src/**"]
owns     = ["scripts/check-imports"]
versions = "scripts/tool-version"
env      = ["BUILD_MODE"]
budget   = "60s"
when     = "edit"
blocks   = "proposed"
```

## Plants

Every `cmd` gate needs at least one plant in `plants/`:

- `plants/<name>.patch`: patch on trunk.
- `plants/<name>/run`: executable in a folder (for binaries).

Plants must apply on trunk, touch `inputs`, touch no `owns`, and fail with a normal non-zero exit (not signal, `126`, `127`, `75`, or timeout); clean trunk passes without mutating inputs.

## Overlaps

When `inputs` overlap an active trunk gate, add `compared.toml` with one `[[compared]]` entry per overlap (exact `rule` text; stale counts as missing). Delegate comparison to a fresh subagent.

```toml
[[compared]]
with    = "public-exports"
rule    = "Every exported symbol is listed in the manifest"
verdict = "compatible"
reason  = "Import direction does not restrict exported symbols."
```

Verdicts: `"compatible"`, `"conflict"`, `"unsure"`.

## Lifecycle

1. `spindle gate add <dir>`: validates, proves plants and overlapping blocking gates on trunk, commits `cmd` gate as `blocks = "proposed"`. Change blocking gates via a reviewed task whose `touches` explicitly targets `docs/spindle/gates/<name>/**` (no catch-all globs). Commit `question` gates directly on trunk (neither `gate add` nor builder branches activate them).
2. `spindle gate prove <name>`: re-proves a trunk gate.
3. Human approval sets `blocks = "yes"`: `spindle gate approve <name>` or `spindle task approve gate/<name>`. Never set `blocks = "yes"` on a branch.
4. Refuse or withdraw: `spindle gate withdraw <name> "<reason>"`.

## Running gates and tiers

`spindle gate run [--tier edited|affected|full] [--all]`:

- `edited` (default): changes since last green run (or merge base); `[gates].edited` if set, else matching `when = "edit"` gates.
- `affected`: `[gates].affected` if set, else falls back to matching `when = "edit"` gates (edited-file selection, not `[gates].edited`) with a note.
- `full` (`--all`): uncached whole-repo authority; all active gates (including `when = "land"`) plus `[gates].full`.

Optional `[gates]` (`edited`, `affected`, `full`) in `docs/spindle/control.toml` receive `SPINDLE_COMMIT` and `SPINDLE_TIER`, plus newline-separated `SPINDLE_CHANGED` during `spindle gate run` when files changed (unset when unchanged or during `spindle serve` landing runs). On a swing, run `spindle task block "<reason>"`.
