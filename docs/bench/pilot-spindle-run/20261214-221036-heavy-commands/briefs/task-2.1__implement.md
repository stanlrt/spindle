# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 2: Plans mark heavy commands; run lines carry `--heavy`

### Task 2.1: The `heavy` key of a `spindle-task` block

Decisions:
- `internal/plan/plan.go`: `Task` gains `Heavy bool` after `IntegrationTest`, with the doc `// Heavy marks the task's command heavy: a leaf's Test, a parent's IntegrationTest. Its run lines carry spindle run --heavy.`
- `internal/plan/parse.go`: `rawTask` gains `Heavy bool \`toml:"heavy"\``; `addTask` copies it to `Task.Heavy`. A value that is not a boolean is a parse error through the existing `decodeBlock` path. No other check: `heavy` on a task with no command is allowed and has no effect.
- New `internal/plan/heavy_test.go`, using `Parse` on inline plan text.
Review Focus: a leaf with `heavy = true`; a parent with `heavy = true`; an absent key gives false; `heavy = "yes"` fails with an error that names the plan line; `heavy = false`.

```spindle-task
id = "2.1"
files = ["internal/plan/plan.go", "internal/plan/parse.go", "internal/plan/heavy_test.go"]
produces = ["plan.Task.Heavy"]
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-2.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/'

Copy this line; never type a step id.
