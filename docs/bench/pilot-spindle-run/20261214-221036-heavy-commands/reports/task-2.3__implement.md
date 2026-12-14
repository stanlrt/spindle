+++
status = "done"
files_changed = ["internal/graph/rules.go", "internal/graph/joblines_test.go", "internal/engine/record.go"]
tests = """
$ go test -count=1 ./internal/graph/ && go test -count=1 -run 'Brief|RunCommands' ./internal/engine/
ok  	github.com/stanlrt/spindle/internal/graph	0.085s
ok  	github.com/stanlrt/spindle/internal/engine	6.454s
"""
concerns = []
+++

What: RunLine gained a heavy bool (adds `--heavy ` before `--`; non-heavy output unchanged). walker.command passes a new walker.heavy(task) (false for empty task, nil plan, nil task). record.go passes p.leaf(s.Task) heavy flag. Tests: TestRunLine heavy case, TestCommandHeavy (heavy/non-heavy code check, gate never, nil plan).

Test-first: not run red first; tests were written with the change and pass.

Self-review: gofmt clean, go vet clean, no other RunLine callers. Parent-check heavy in record.go follows the brief (p.leaf), so a parent fix brief is not heavy; the walker covers parent checks via Plan.Tasks.
