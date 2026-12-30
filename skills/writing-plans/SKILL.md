---
name: writing-plans
description: Use when a change needs more than one task, or spindle sends a quick task to plan mode
---

# Writing plans

## Paths

The spec comes from the brainstorming skill or a fully specified request. Run `spindle new <type> <slug>`. Write the plan to the path it prints. Never pick a path.

## Preamble

Before task 1, write:

- `**Spec:**` pointer and one-line `**Goal:**`.
- One `spindle-run` block with the `type` and `slug` you passed to `spindle new`. `type`: Conventional Commits type; `slug`: kebab-case, at most 5 words.
- A shared-symbols table: every symbol two or more tasks use, and its producer.

## Tasks

- Top-level task: `## Task N: <title>`. Child: `### Task N.M: <title>`. Depth at most 3.
- Every task, parent or leaf, has exactly one `spindle-task` block whose `id` equals the heading number.
- Leaf keys: `files` (repo-relative paths), `produces`, `consumes` (symbols), `test` (scoped command), `risk` (`[]` for none).
- Parent keys: `integration_test` only.
- Siblings own disjoint files; a leaf stays in one module.
- Leaves sharing a Go package keep it compiling at each commit; a rename needs an alias in the producer or an order edge.

Example (four backticks):

````markdown
# Config loader

**Spec:** `docs/specs/2026-01-10-config.md`
**Goal:** Load `spindle.toml` into typed config.

```spindle-run
type = "feat"
slug = "config-loader"
```

| Symbol | Producer |
|---|---|
| `config.Load` | 1.1 |

## Task 1: Config loader

```spindle-task
id = "1"
integration_test = "make test"
```

### Task 1.1: Parse the file

Decisions: `Load(path string) (Config, error)`. Unknown keys are errors.
Review Focus: a missing file, an unknown key, an empty path.

```spindle-task
id = "1.1"
files = ["internal/config/load.go", "internal/config/load_test.go"]
produces = ["config.Load"]
consumes = []
test = "make test"
risk = []
```
````

## Risk tags

Set `risk` on every leaf. Tag only when it holds:

- `concurrency`: two threads, processes or agents touch the same state, lock or file.
- `process-control`: the task starts, signals, waits for or kills processes.
- `security`: the task handles untrusted input, paths, secrets, permissions or authentication.
- `parsing-semantics`: the task parses or emits a format whose edge cases decide correctness.
- `cross-module-invariant`: code outside the declared files relies on a rule the task's tests cannot see.
- `platform-specific`: behaviour differs by OS, architecture or tool version, and the dev host cannot run all of it.

## Content per task

- Record decisions (files, signatures, values, behaviour) and pinning tests.
- Code only for algorithms that signatures, values and tests do not fix.
- The implementer sees only the title, `**Goal:**` line and task section: repeat needed constraints and signatures. No "see Task N" or TBD.
- Add one `Review Focus:` line: at most 5 edge cases, each with a test.
- No commit steps.

## Splitting

Split only when `spindle plan check` reports a leaf size problem. Never split as much as possible. Cut code first when a plan outgrows its spec.

## Finish

Map each requirement to a task. Run `spindle plan check [--quick] <plan>` until `ok`. Then `spindle start [--quick] <plan>` and follow the `spindle` skill. Do not stop for plan approval.
