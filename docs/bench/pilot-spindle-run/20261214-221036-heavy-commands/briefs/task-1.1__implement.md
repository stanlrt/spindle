# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 1: The machine's heavy policy and `spindle run --heavy`

### Task 1.1: Move the exclusive name rule to `model`

Decisions:
- New file `internal/model/exclusive.go` with `func ValidExclusive(arg string) bool`. Move the body, the doc comment and the regexp `^[a-z0-9][a-z0-9._-]{0,63}$` (today `exclusiveName` in `internal/jobs/exclusive.go:33`) unchanged: an absolute path is valid when `filepath.Clean(arg) == arg` and it holds no comma; anything else must match the regexp.
- `internal/jobs/exclusive.go`: delete `exclusiveName`; `ValidExclusive` stays, with the doc comment `// ValidExclusive is model.ValidExclusive.` and the body `return model.ValidExclusive(arg)`. Drop the `regexp` import if nothing else uses it.
- New `internal/model/exclusive_test.go`: the cases of `TestValidExclusive` in `internal/jobs/exclusive_test.go:56`: valid `go-heavy`, `a.b_c`, `9x`, `/tmp/go-heavy.lock`, 64 x `a`; invalid `""`, `-x`, `A`, `a/b`, `rel/x.lock`, `/tmp/../x`, 65 x `a`, `/tmp/a,b.lock`.
Review Focus: a path with a comma; a path that is not clean; 64 and 65 characters; the jobs wrapper keeps every jobs test green.

```spindle-task
id = "1.1"
files = ["internal/model/exclusive.go", "internal/model/exclusive_test.go", "internal/jobs/exclusive.go"]
produces = ["model.ValidExclusive"]
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/model/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run Exclusive ./internal/jobs/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-1.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/model/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run Exclusive ./internal/jobs/'

Copy this line; never type a step id.
