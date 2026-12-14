# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 2: Plans mark heavy commands; run lines carry `--heavy`

### Task 2.2: A changed `heavy` is a bookkeeping plan change

Decisions:
- `internal/plan/diff.go` `Classify`: when `ot.Heavy != nt.Heavy`, set `bookkeeping = true` and `differ[id] = true`, next to the produces and consumes check (`diff.go:91`). The doc of `ChangeBookkeeping` becomes `only produces, consumes, heavy or shared-symbols rows differ.`
- `internal/plan/diff_test.go`: add the cases below.
Review Focus: only `heavy` toggled gives `ChangeBookkeeping`; `heavy` toggled with a changed `test` gives `ChangeStructural`; `heavy` toggled with an added file gives `ChangeStructural` (bookkeeping with files added); an unchanged `heavy` gives `ChangeNone`.

```spindle-task
id = "2.2"
files = ["internal/plan/diff.go", "internal/plan/diff_test.go"]
produces = []
consumes = ["plan.Task.Heavy"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-2.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/'

Copy this line; never type a step id.
