+++
status = "done"
files_changed = ["internal/plan/diff.go", "internal/plan/diff_test.go"]
tests = """
$ spindle run --step task-2.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/'
job jmxnuc4f9 exit 0
ok  	github.com/stanlrt/spindle/internal/plan	0.020s
"""
concerns = []
friction = []
+++

What: `internal/plan/diff.go` `Classify` now sets `bookkeeping = true` and `differ[id] = true` when `ot.Heavy != nt.Heavy`, in the same condition as the produces and consumes check. The `ChangeBookkeeping` doc comment now reads `only produces, consumes, heavy or shared-symbols rows differ.` `internal/plan/diff_test.go` gains `TestClassifyHeavy`, which covers the four Review Focus cases: heavy only gives `ChangeBookkeeping`; heavy with a changed `test` gives `ChangeStructural` with task `[1]`; heavy with an added file gives `ChangeStructural`; an unchanged heavy gives `ChangeNone`.

Test-first: before the change, job jmxnubp3f failed with `diff_test.go:198: heavy only: Classify = {Kind:none ...}, want bookkeeping`. After the change, job jmxnuc4f9 passed.

Self-review: the switch in `Classify` routes heavy-only to the `bookkeeping` case, and heavy with an added file to the `structural` case through `bookkeeping && len(added) > 0`, so the existing rules hold. `differ` is set for the heavy task, so the structural branch lists it. `gofmt -l internal/plan/` printed nothing. No other files were touched, nothing was committed, and no jobs of this step remain running.
