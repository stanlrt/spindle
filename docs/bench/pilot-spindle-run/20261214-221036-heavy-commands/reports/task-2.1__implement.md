+++
status = "done"
files_changed = ["internal/plan/plan.go", "internal/plan/parse.go", "internal/plan/heavy_test.go"]
tests = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/ : pass (job jmxnu7hdi, exit 0); five Heavy tests pass"
concerns = []
+++

# Task 2.1: the `heavy` key of a spindle-task block

## Changed
- `internal/plan/plan.go`: `Task` gains `Heavy bool` after `IntegrationTest`, with the doc comment from the brief.
- `internal/plan/parse.go`: `rawTask` gains `Heavy bool \`toml:"heavy"\``; `addTask` copies it to `Task.Heavy`. No other check was added.
- `internal/plan/heavy_test.go` (new): five tests on inline plan text through `Parse`:
  - leaf `heavy = true` gives `Heavy` true
  - parent `heavy = true` gives `Heavy` true, and its child without the key stays false
  - absent key gives false
  - `heavy = false` gives false
  - `heavy = "yes"` fails, and the error starts with `plan.md:<line of the heavy key>:` and names the heavy key

## Verified
- `gofmt -l internal/plan/` prints nothing.
- `spindle run --step task-2.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/'`: job `jmxnu7hdi` exited 0 (`ok github.com/stanlrt/spindle/internal/plan`).
- `go test -count=1 -v -run Heavy ./internal/plan/`: all five Heavy tests PASS.

## Not touched
- Other modified files in the tree (`internal/jobs/exclusive.go`, `templates/*`, `internal/model/exclusive*.go`) belong to other tasks. This task did not change them and did not commit.
- `scripts/check.sh` was not run. The brief's test command is the gate for this step.

## Notes
- The `heavy` doc comment sits above the field, so gofmt puts `Heavy` and `OpenQuestions` in their own alignment block in `plan.go`. gofmt accepts it.
- Before the run, `task-1.1/implement` had a job (`jmxnu6r7x`) fail with `undefined: ValidExclusive` in `internal/model/exclusive_test.go`. That is task 1.1's work and does not affect `internal/plan`.
