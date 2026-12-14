# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 2: Plans mark heavy commands; run lines carry `--heavy`

### Task 2.4: Engine tests for heavy run lines

Decisions:
- `internal/engine/brief_run_test.go`: add `TestBriefRunLineHeavy`. Start a plan whose leaf block adds `heavy = true` (as `TestBriefRunLine` in `done_report_test.go:122` starts one: `e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nheavy = true\nrisk = []\n"})`). The `task-1/implement` brief ends with `spindle run --step task-1/implement --heavy -- sh -c 'true'` and the copy line; after the writer is done, the `task-1/code-check` step's `Run` is `spindle run --step task-1/code-check --heavy -- sh -c 'true'`.
- Add `TestBriefRunLineNotHeavy`: the same plan without `heavy` gives lines without `--heavy`.
Review Focus: the implement brief line; the code-check step line; a plan without `heavy`.

```spindle-task
id = "2.4"
files = ["internal/engine/brief_run_test.go"]
produces = []
consumes = ["graph.RunLine"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'BriefRunLine' ./internal/engine/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-2.4/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run '\''BriefRunLine'\'' ./internal/engine/'

Copy this line; never type a step id.
