+++
status = "done"
files_changed = ["internal/model/exclusive.go", "internal/model/exclusive_test.go", "internal/jobs/exclusive.go"]
tests = """
$ spindle run --step task-1.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/model/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run Exclusive ./internal/jobs/'
ok  	github.com/stanlrt/spindle/internal/model	0.004s
ok  	github.com/stanlrt/spindle/internal/jobs	6.640s
(job jmxnu706d, exit 0)

Red run before the implementation (job jmxnu6r7x, same model package):
internal/model/exclusive_test.go:10:7: undefined: ValidExclusive
internal/model/exclusive_test.go:15:6: undefined: ValidExclusive
FAIL	github.com/stanlrt/spindle/internal/model [build failed]
(the job itself reports exit 0 because its command piped through tail; the log carries the failure)
"""
concerns = []
friction = ["the brief's Run line exits 0 when its command is piped through tail, so the exit code hides test failures; the brief's test command was used unpiped for the green run"]
+++

What: moved the exclusive name rule from `internal/jobs/exclusive.go` to `internal/model/exclusive.go` as `model.ValidExclusive`, with the regexp `^[a-z0-9][a-z0-9._-]{0,63}$` and the doc comment unchanged. `jobs.ValidExclusive` is now a one-line wrapper (`return model.ValidExclusive(arg)`) with the doc comment `// ValidExclusive is model.ValidExclusive.`. Deleted `exclusiveName` and the `regexp` import from `jobs/exclusive.go`, and added the `model` import. The `TestValidExclusive` cases moved to `internal/model/exclusive_test.go` (valid: go-heavy, a.b_c, 9x, /tmp/go-heavy.lock, 64 x a; invalid: empty, -x, A, a/b, rel/x.lock, /tmp/../x, 65 x a, /tmp/a,b.lock). The jobs-side `TestValidExclusive` is kept untouched, so the jobs wrapper stays covered by the `-run Exclusive` filter.

Test-first: wrote `internal/model/exclusive_test.go` first and ran it. It failed to build with `undefined: ValidExclusive`, as expected. Then added the model file and the wrapper, and the brief's test line passed.

Self-review: `internal/model` imports only the standard library, so the new `model` import in `jobs` creates no cycle. `gofmt -l` and `go vet` on both packages are clean. No other `regexp` use remained in `internal/jobs`. The two callers of `ValidExclusive` (`jobs/jobs.go:163`, `jobs/command.go:115`) still call the jobs wrapper and are unchanged. Nothing new is added beyond the brief.

Out of scope, not touched: `git status` also shows `internal/plan/parse.go` and `internal/plan/plan.go` as modified. I did not edit them; they belong to another worker in this checkout. Nothing was committed or staged.
