# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 3: Agents and docs learn `--heavy`

### Task 3.1: Writer templates

Decisions:
- `templates/implementer.md:13` and `templates/fixer.md:20`: replace the sentence `Serialize heavy commands with \`spindle run --exclusive <name> -- <cmd>\`, never with a raw \`flock\`.` with `Run any other heavy command (a build, or tests beyond the brief's scope) with \`--heavy\` after the step id; spindle applies this machine's load policy. Never add worker limits, lock files or a raw \`flock\` yourself; serialize other commands with \`spindle run --exclusive <name> -- <cmd>\`.`
- `templates/templates_test.go:25-26`: the implementer and fixer phrase lists gain `--heavy` and keep `--exclusive`.
Review Focus: both templates carry the same sentence; the phrase test fails without `--heavy`; no other template line changes.

```spindle-task
id = "3.1"
files = ["templates/implementer.md", "templates/fixer.md", "templates/templates_test.go"]
produces = []
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./templates/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-3.1/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./templates/'

Copy this line; never type a step id.
