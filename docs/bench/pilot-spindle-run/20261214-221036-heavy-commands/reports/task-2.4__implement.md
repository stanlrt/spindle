+++
status = "done"
files_changed = ["internal/engine/brief_run_test.go"]
tests = '''
$ spindle run --step task-2.4/implement -- sh -c "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run BriefRunLine ./internal/engine/"
job jmxnugzhf: ok  github.com/stanlrt/spindle/internal/engine 2.107s
$ go test -list BriefRunLine ./internal/engine/
TestBriefRunLineParentFix, TestBriefRunLineFinalFix, TestBriefRunLineHeavy, TestBriefRunLineNotHeavy, TestBriefRunLine, TestBriefRunLineFixer
'''
concerns = ["A raw verbose re-run under flock was refused by the spindle check-shell hook while a run was active, so per-test PASS lines were not printed. The package result is ok and the two new tests are listed by name."]
+++

What: Added TestBriefRunLineHeavy and TestBriefRunLineNotHeavy to internal/engine/brief_run_test.go. Heavy: a leaf with heavy = true gets `spindle run --step task-1/implement --heavy -- sh -c 'true'` at the end of its implement brief, and its task-1/code-check step Run is `spindle run --step task-1/code-check --heavy -- sh -c 'true'`. Not heavy: the same plan without heavy gets the same lines without --heavy.

Test-first: not run red first. The engine already emits the --heavy flag (record.go, graph.RunLine), so the tests were written against the existing behaviour and pass.

Self-review: gofmt -l clean, go vet ./internal/engine/ clean, no production files touched.
