# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 3: Agents and docs learn `--heavy`

### Task 3.2: `check-shell` names `--heavy`

Decisions:
- `internal/shellcheck/command.go:22`: `message` becomes `spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>`.
- `internal/shellcheck/command_test.go:50`: `wantMsg` follows.
Review Focus: the exact message text; the allow and deny cases do not change.

```spindle-task
id = "3.2"
files = ["internal/shellcheck/command.go", "internal/shellcheck/command_test.go"]
produces = []
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/shellcheck/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-3.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/shellcheck/'

Copy this line; never type a step id.
