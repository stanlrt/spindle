# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 3: Agents and docs learn `--heavy`

### Task 3.3: Design spec and writing-plans skill

Decisions:
- `docs/specs/2026-12-13-spindle-design.md`:
  - §3.5, after the "Named exclusives" bullet: a new bullet "Heavy commands": `spindle run --heavy` applies the machine's `[machine.heavy]` policy: its `exclusive` locks are taken like `--exclusive` names, and its `env` entries are set in the command's environment, replacing inherited values (spindle's job tags always win). Plans and steps say only that a command is heavy; the policy is per machine. No policy: `--heavy` adds nothing. A config that fails to load refuses the job. The job record keeps `heavy` and the env; `spindle jobs` shows `heavy`. A heavy command must not take a policy lock itself (for example a script that runs `flock` on the same file): the supervisor already holds it, so the command would wait forever.
  - The raw `flock` bullet: the refusal message points at `spindle run --heavy` and `spindle run --exclusive`.
  - §5.2 Implementer contract: `serialize with \`spindle run --exclusive\`, never a raw \`flock\`;` becomes `run other heavy commands with \`spindle run --heavy\`, never with worker limits, lock files or a raw \`flock\`; serialize other commands with \`spindle run --exclusive\`;`. It is the fallback for harnesses without the check-shell hook (§10.1 capability table, raw `flock` interception row), so it must match the templates of Task 3.1.
  - §4.2: the `spindle-task` key list gains `heavy`, with one sentence: `heavy = true` marks a leaf's `test` or a parent's `integration_test`; every run line of that command (code check, parent check, writer `## Run` lines) carries `--heavy`; gates are never heavy; a change of `heavy` alone is a bookkeeping plan change.
  - §6 config sample, under `[machine]`: `# [machine.heavy]                    # user file only; spindle run --heavy (§3.5)`, `# env = { GOFLAGS = "-p=1", GOMAXPROCS = "2" }`, `# exclusive = ["/tmp/go-heavy.lock"]`; the user-only list after the sample gains `[machine.heavy]`.
  - The shared-machine Go rule (around line 1422): this machine's policy is `[machine.heavy]` with `env = { GOFLAGS = "-p=1", GOMAXPROCS = "2" }` and `exclusive = ["/tmp/go-heavy.lock"]`; plans mark Go builds and tests `heavy = true`; agents run them with `spindle run --heavy`; the raw `flock` form stays only for shells outside spindle (`scripts/check.sh` takes the lock itself, so it never runs with `--heavy` under that policy).
- `skills/writing-plans/SKILL.md`: leaf keys gain `heavy` and parent keys gain `heavy`, with the rule: set `heavy = true` when the command builds or runs a suite that loads the machine; never write worker limits, locks or `flock` into a command. The body must stay at most 500 words (`skills/skills_test.go`); it is at 500 now, so shorten other lines by as many words as you add, without dropping a rule.
Review Focus: the skill body word count; every new spec statement matches R1-R5 of the run spec; the config sample stays valid TOML when uncommented.

```spindle-task
id = "3.3"
files = ["docs/specs/2026-12-13-spindle-design.md", "skills/writing-plans/SKILL.md"]
produces = []
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./skills/"
risk = []
```

## Inputs

- /home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/reports/task-3.3__review.md

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-3.3/fix-1 -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./skills/'

Copy this line; never type a step id.
