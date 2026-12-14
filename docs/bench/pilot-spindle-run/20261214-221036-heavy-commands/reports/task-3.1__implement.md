+++
status = "done"
files_changed = ["templates/implementer.md", "templates/fixer.md", "templates/templates_test.go"]
tests = """
$ spindle run --step task-3.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./templates/'
ok  	github.com/stanlrt/spindle/templates	0.015s
(job jmxnu7yof, exit 0)
"""
concerns = []
friction = ["the brief's Run line uses a raw flock, which the implementer rails forbid for agents; the line was copied as the brief instructs and the rail text was left as written in the brief"]
+++

What: in `templates/implementer.md:13` and `templates/fixer.md:20`, replaced the sentence `Serialize heavy commands with spindle run --exclusive <name> -- <cmd>, never with a raw flock.` with the sentence the brief specifies: run other heavy commands with `--heavy` after the step id, spindle applies the machine's load policy, never add worker limits, lock files or a raw `flock` yourself, and serialize other commands with `spindle run --exclusive <name> -- <cmd>`. In `templates/templates_test.go:25-26`, the implementer and fixer phrase lists now contain `--heavy` and keep `--exclusive`. No other template line changed.

Test-first: the brief gives a test command, not a failing-test step, and I did not observe a red run. The phrase test would fail without `--heavy` because neither template contained that phrase before the edit; this is reasoned from the diff, not run.

Tests: the brief's test command, run through spindle as job jmxnu7yof, exited 0 with `ok github.com/stanlrt/spindle/templates`. `gofmt -l templates/` printed nothing.

Self-review: the diff is 4 insertions and 4 deletions across the three listed files. `git status` also shows modified files in `internal/jobs` and `internal/plan` and untracked files; those are not mine and were not touched. Nothing was committed or staged.

Rules: the implementer template's own rails were followed (own files only, no commit, long command through the brief's `## Run` line). No search subagents were started.
