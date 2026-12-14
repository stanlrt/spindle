+++
status = "done"
files_changed = ["internal/jobs/jobs.go", "internal/jobs/command.go", "internal/jobs/heavy_test.go"]
tests = """
$ spindle run --step task-1.3/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/'
ok  	github.com/stanlrt/spindle/internal/jobs	48.271s
"""
concerns = ["Tests were written together with the code, not strictly failing-first."]
+++

What: Job gains Heavy and Env; StartOptions and StartWith added, StartExclusive delegates; supervise applies withEnv before tagEnv; withEnv added. runMain gets --heavy (loads config after openHere, exit 1 before any job on error, appends policy exclusive names and env, both start calls use StartWith). spindle jobs text shows `heavy ` before `excl=`; JSON row gains heavy.

Tests (heavy_test.go): policy value replaces inherited GOMAXPROCS (log is 2), record holds Heavy, Env, Exclusive, jobs text shows `heavy excl=heavy-t`; no --heavy gives no policy env (log 9); bad user config exits 1 with no job; withEnv unit test. Policy lock is `heavy-t` under withHostDir.

Self-review: withEnv returns base unchanged for empty set; exclusive list is validated by StartWith as before. No extra scope.
