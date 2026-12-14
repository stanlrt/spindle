# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 2: Plans mark heavy commands; run lines carry `--heavy`

### Task 2.3: Run lines of heavy tasks carry `--heavy`

Decisions:
- `internal/graph/rules.go`: `RunLine(step string, shell []string, cmd string, heavy bool) string`. Not heavy: unchanged output. Heavy: `spindle run --step <step> --heavy -- <shell words> '<cmd>'`. Update its doc comment.
- `walker.command` (`rules.go:413`) keeps its signature and passes `heavy` = the step's plan task is heavy: `task != ""`, `w.in.Plan` not nil, `w.in.Plan.Tasks[task]` not nil and its `Heavy` set. A code check carries its leaf's id, a parent check its parent's id, a gate `""`, so gates are never heavy.
- `internal/engine/record.go` (`record.go:262`): the `## Run` lines of a writer brief pass `heavy` = `p.leaf(s.Task)` is not nil and its `Heavy` is set. A final fix has no task, so its gate lines are not heavy.
- `internal/graph/joblines_test.go`: `TestRunLine` gains the heavy case `spindle run --step task-1/code-check --heavy -- sh -c 'go test ./...'`. Add a test that `w.command("task-1/code-check", "1", "make check")` has `--heavy` in `Step.Run` when `in.Plan.Tasks["1"].Heavy` is set and not otherwise (build the walker as `TestDecideJobLineOncePerStep` does), and that `w.command(GateStep("g"), "", "make gate")` never has it.
Review Focus: a heavy leaf's code check; a heavy parent's parent check; a gate step; a nil plan; a non-heavy step's line is byte-identical to before.

```spindle-task
id = "2.3"
files = ["internal/graph/rules.go", "internal/graph/joblines_test.go", "internal/engine/record.go"]
produces = ["graph.RunLine"]
consumes = ["plan.Task.Heavy"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/graph/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Brief|RunCommands' ./internal/engine/"
risk = ["cross-module-invariant"]
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-2.3/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/graph/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run '\''Brief|RunCommands'\'' ./internal/engine/'

Copy this line; never type a step id.
