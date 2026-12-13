# Run safety (B0+)

**Spec:** `docs/specs/2026-12-15-dogfood-designs.md` S0.2 (`done` reads the report; per-step fact file), S2.1, S2.2, S2.3, S6.1, S6.2 (subagent background and watcher denies, pipe deny), S6.3, S6.5, S6.6, S7.1 (writer cap stopgap only), S9, S10 (outside the chart); run binding by owner (user gap: a controller whose cwd is the main checkout finds no run in a worktree); fuzz defects D1, D2, W1-N3, W1-b (`.spindle/notes/triage-fuzz-finds.md`); seams gaps 56, 57, 58, 65, 68, 72; K8 dispatch agent type (`.spindle/notes/bug-classes.md`); fix-pr gap 1.
**Goal:** The binary built from this plan keeps a run safe to drive: output the controller cannot lose, waits without watchers, step ids nobody types, reports checked when an agent stops, at most a few writers at once, and the four engine defects the fuzzer pins fixed.

```spindle-run
type = "fix"
slug = "run-traps"
```

Required repo config for this run: `[thresholds] max_files = 5, max_diff_lines = 2000`. Leaves above 3 files: 2.2, 2.3, 4.3, 5.1, 6.1, 7.1, 7.2, 7.3, 8.1, 8.2, 9.2.

Base: main at `cfb8378` or later (seams merged). One Go package dir per leaf, except 5.1 (`internal/fuzz/world.go` and `internal/fuzz/run.go` change with the engine, because `TestWorldTracksEngine` compares both levels on chase seeds and the fuzz driver must not finish a chase the engine ended), 5.4 (the stuck-wording guard moves from the fuzz package to the graph package) and leaves that change a testdata file of another package. Leaves that share a file sit in different parents and are ordered by a symbol edge. Engine goldens and stall expectation files do not change: `WriteText` stays the decision dump they pin, and the CLI prints with the new `WriteNext`. Only the CLI assertions that read `check` stdout change (stall_test.go:221 in 2.2, engine_test.go:1188 in 7.4). The binary that runs this plan has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`. Each leaf ends with its exact `spindle run` line.

| Symbol | Producer |
|---|---|
| `jobs.WaitJobs` | 1.1 |
| `jobs.RegisterStepGuard` | 1.1 |
| `engine.WaitCommand` | 1.2 |
| `engine.WriteNext` | 2.1 |
| `engine.NextFormat` | 2.1 |
| `engine.WriteCheck` | 2.1 |
| `engine.writeNextStep` | 2.1 |
| `engine.Reprint` | 2.2 |
| `graph.Decision.JobLines` | 2.3 |
| `graph.Decision.Held` | 2.3 |
| `graph.RunLine` | 2.3 |
| `report.Report.Friction` | 3.1 |
| `state.KindFriction` | 3.2 |
| `state.ItemState.Kept` | 5.3 |
| `state.StepFacts` | 5.3 |
| `engine.endMootChase` | 5.1 |
| `engine.archiveRunningPlanReview` | 6.1 |
| `engine.frictionEvents` | 3.3 |
| `engine.commitPlan` | 6.2 |
| `graph.HoldWriters` | 7.2 |
| `config.Machine.MaxWriters` | 7.3 |
| `config.Config.AgentType` | 7.3 |
| `shellcheck.Call` | 8.1 |
| `shellcheck.RegisterCallDecoder` | 8.1 |
| `claudecode.ShellCall` | 8.2 |
| `claudecode.AgentStop` | 8.2 |
| `engine.AgentStopMain` | 8.3 |
| `engine.RegisterStopDecoder` | 8.3 |
| `engine.stopGuardNotes` | 8.3 |
| `engine.stepLiveWork` | 8.3 |
| `runbind.Bind` | 9.1 |
| `runbind.Unbind` | 9.1 |
| `runbind.Find` | 9.1 |
| `runbind.BindDir` | 9.1 |
| `jobs.RegisterRunRoot` | 9.5 |

## Task 1: Jobs: wait and the run guard

```spindle-task
id = "1"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs ./cmd/spindle'
```

### Task 1.1: `jobs.WaitJobs`, step guard hook, run dedupe

Decisions:
- `WaitJobs(ctx context.Context, dirs []string, ids []string, timeout time.Duration, w io.Writer) int` in `internal/jobs/wait.go`. Polls every 1 s (package var `waitPoll`). When every job has ended it prints one line per job in argument order, `<id> exit <code> log <path>`, and returns the first non-zero exit code in argument order, else 0. A job that ended with no exit code (stopped, lost) prints `<id> <state> log <path>` and counts as exit 1. An unknown id prints `spindle wait: unknown job <id>` and returns 2 at once. On timeout it prints `still running; run spindle wait again: <ids>` and returns 124.
- `type StepGuard func(ctx context.Context, root, step string) error`; `RegisterStepGuard(g StepGuard)` stores one process-wide guard. `runMain` calls it when `--step` is set, before the job starts; an error prints `spindle run: <err>` and exits 2. No guard registered: no check.
- Dedupe: when `--step` is set and a live job in `dirs[0]` has the same step, argv (`slices.Equal`) and tree SHA, start nothing, print `job <id> already running for <step>; spindle wait <id>`, exit 0.
Tests (`wait_test.go`): `TestWaitJobsExitCodes`, `TestWaitJobsTimeout`, `TestWaitJobsUnknown`, `TestRunGuardRefuses` (exit 2, no job record), `TestRunDedupe` (one record).
Review Focus: a job ending between polls; mixed ids at timeout; dedupe on a different tree starts a job; a nil guard; exit-code order.

```spindle-task
id = "1.1"
files = ["internal/jobs/wait.go", "internal/jobs/command.go", "internal/jobs/wait_test.go"]
produces = ["jobs.WaitJobs", "jobs.RegisterStepGuard"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestWaitJobs|TestRunGuard|TestRunDedupe"'
risk = ["process-control", "concurrency"]
```

spindle run --step task-1.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestWaitJobs|TestRunGuard|TestRunDedupe"'

### Task 1.2: `spindle wait` command and the engine step guard

Decisions (`internal/engine/jobcmd.go`):
- `WaitCommand() cli.Command`, name `wait`, summary `wait for jobs, or for the run to change`. Usage `spindle wait [<job>...] [--timeout <duration>]` (Go duration; flags may follow ids, `parseInterspersed`).
- With job ids: `jobs.WaitJobs` over the run's job dirs; default timeout 100 s (const `defaultJobWait`).
- With no id (wake wait, S6.5): default 30 min. Record the ready ids and the `human/*` ids (ready, or running in state) from `Check` (read-only, no lock) and the ledger length (`Store.ReadLedgerTorn`). Every 5 s (var `wakePoll`) evaluate again; on any change or a finished run print `run spindle next`, exit 0. On timeout print `no change; run spindle next`, exit 0. No active run: `noRunMessage`, exit 1.
- Gap 72: one wake wait per run: it holds `<run dir>/wait.lock` (`flock.TryLock`, pid written inside); a second one prints `already waiting: pid <N>; end the turn` and exits 0.
- `func init()` calls `jobs.RegisterStepGuard(stepGuard)`. Allowed: the run is active and unfinished, and the step is a live (not archived) running record, or a command step (`isCommandStep`) that `Check` lists as ready or that has an alive job. Else `step <id> is not running; running steps: <ids, sorted>; copy the run line from your brief`. No run: `no active run; drop --step outside a run`.
Tests (`jobcmd_test.go`): `TestWaitWakesOnReadyChange`, `TestWaitWakeTimeout`, `TestWaitWakeSingleInstance`, `TestWaitNoRun`, `TestStepGuardAllowsRunningAndReadyCommand`, `TestStepGuardRefusesUnknown`.
Review Focus: a ready command step's `run:` line passes; a killed wait frees the lock; an archived id is refused; a job end shows through `Check`; a bad duration exits 2.

```spindle-task
id = "1.2"
files = ["internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go"]
produces = ["engine.WaitCommand"]
consumes = ["jobs.WaitJobs", "jobs.RegisterStepGuard"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard"'
risk = ["process-control", "cross-module-invariant", "concurrency"]
```

spindle run --step task-1.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard"'

### Task 1.3: Register `wait`

Decisions: `cmd/spindle/cmd_wait.go` registers `engine.WaitCommand()` in `init`, like `cmd_next.go`. Add `wait` to the list in `TestRunCommandsAreRegistered`.
Review Focus: the command shows in usage.

```spindle-task
id = "1.3"
files = ["cmd/spindle/cmd_wait.go", "cmd/spindle/main_test.go"]
produces = []
consumes = ["engine.WaitCommand"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./cmd/spindle'
risk = []
```

spindle run --step task-1.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./cmd/spindle'

## Task 2: Step output the controller cannot lose

```spindle-task
id = "2"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/graph'
```

### Task 2.1: `WriteNext` and `WriteCheck`

Decisions (`internal/engine/output.go`; `WriteText` unchanged):
- `type NextFormat struct { AgentType, AgentDoneFlags, Wake string }`. Zero values: no agent-type line, `AgentDoneFlags = "--agent-id <id> --tokens <n>"`, `Wake = "start spindle wait in the background, then end the turn"`. `WriteNext(w io.Writer, d graph.Decision, f NextFormat)`.
- Block order: `STEP <id>`, `kind`, `role`, `model`, `effort` (when set), `agent type: <AgentType>` (non-controller agent steps, when set), then the prompt between `--- prompt (pass verbatim) ---` and `--- end prompt ---`: `<id>`, `Run spindle template <template> and follow it.`, `Brief: <brief>`, `Report: <report> (write this file before you hand back)`. Then `brief`, `report`, `done`, then `advisor`, `resume`, `template`, `run`, `workers`, `reason`, `deadline`, `statuses`.
- The per-step block is `writeNextStep(w io.Writer, s model.Step, f NextFormat)`; `WriteNext` calls it.
- Never an empty `brief:`; an empty brief prints `brief: not built; run spindle next`.
- `done`: non-controller agent `spindle done <id> <AgentDoneFlags>`; controller `spindle done <id> <status>`; human and command lines as today.
- Control steps add `next:` lines per status: queued `job-<id>/chase`: `answered: the job stays queued and its queue clock restarts`, `stopped: the job stops; its step runs again later as an infrastructure exit`; `job-<id>/stop`: `stopped: the job stops; the engine records it`; `chase/<step>`: `answered: the agent keeps its step and gets a new deadline`, `stopped: the step is archived and emitted again`.
- `HELD` section (S7.1) from `d.Held`, one line each, before `WAIT`.
- A `WAIT` line whose step has a `JobLines` entry prints instead: `<step>: job <job> running, deadline <RFC3339 UTC>; spindle wait <job>; spindle logs <job>` (idle adds `(idle: <text>)`); queued `<step>: job <job> queued (<reason>), deadline <RFC3339 UTC>; spindle wait <job>`. Zero deadline: no deadline part. Then `wake: <Wake>`.
- Last line after any steps: `printed: <ids in printed order>`.
- `WriteCheck(w, d)`: one line per ready id, then `run spindle next`; nothing when none is ready.
Tests (`output_next_test.go`): order, prompt text, agent type line, empty brief, `next:` lines, HELD, job lines, `printed:`, `WriteCheck`.
Review Focus: only WAIT prints no `printed:`; a controller step has no prompt; HELD with nothing ready still prints WAIT.

```spindle-task
id = "2.1"
files = ["internal/engine/output.go", "internal/engine/output_next_test.go"]
produces = ["engine.WriteNext", "engine.NextFormat", "engine.WriteCheck", "engine.writeNextStep"]
consumes = ["graph.Decision.JobLines", "graph.Decision.Held"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestQuickRunGolden|TestPlanRunGolden"'
risk = []
```

spindle run --step task-2.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestQuickRunGolden|TestPlanRunGolden"'

### Task 2.2: `next <id>...`, `check` text, `check --agent-stop`

Decisions:
- `next` text output uses `WriteNext` with `NextFormat{AgentType: cfg.AgentType(cfg.Harness)}`; `--json` unchanged. `check` uses `WriteCheck` (exit codes unchanged). `check --agent-stop` calls `AgentStopMain(ctx, agentStopStdin, stderr)` and returns its code. `cli.Command.Run` gets no stdin, so `agentStopStdin` is a package var set to `os.Stdin`, like `stdin` in internal/shellcheck/command.go:22; the test swaps it.
- `next <id>...` (`reprint.go`, `Reprint(ctx context.Context, root string, ids []string, w io.Writer) int`): no lock, writes nothing, reads `state.Active` + `Load`. A live running record prints `RUNNING since <started, RFC3339 UTC>: do not dispatch again unless the agent is lost`, then `writeNextStep` over a `model.Step` built from the record. The template is the role with underscores replaced by hyphens, the brief is `Store.BriefPath(id, attempt)`, and the report and model come from the record. A step `Check` lists as ready prints only `<id>: ready, not dispatched: run spindle next`. A done or archived record prints `STEP <id>`, `state`, `status`, `brief`, `report`, `job` when set. Unknown: `<id>: unknown step`. Ends with `printed:`. Exit 1 when any id is unknown.
- `stall_test.go` `TestStallIdleWhileReady` (:221): the ready-state assertion checks that stdout contains `task-1/code-check\n` (the `WriteCheck` form) in place of `STEP task-1/code-check`. Exit codes stay as asserted.
Tests (`reprint_test.go`): running, ready, done, unknown; a held run lock does not block it; state unchanged; template per role matches the graph's; `check --agent-stop` passes stdin through.
Review Focus: no prompt for a ready step; archived `@r<n>` ids; `--json` with ids exits 2.

```spindle-task
id = "2.2"
files = ["internal/engine/command.go", "internal/engine/reprint.go", "internal/engine/reprint_test.go", "internal/engine/stall_test.go"]
produces = ["engine.Reprint"]
consumes = ["engine.WriteNext", "engine.NextFormat", "engine.WriteCheck", "engine.writeNextStep", "engine.AgentStopMain", "config.Config.AgentType"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint|TestStall"'
risk = ["concurrency"]
```

spindle run --step task-2.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint|TestStall"'

### Task 2.3: Job facts, held steps, stop reason

Decisions (`internal/graph`):
- `type JobLine struct { Step, Job string; Deadline time.Time; Queued bool; Reason, Idle string }`, `Decision.JobLines []JobLine`: the command branch of `emit` appends one wherever it writes a queued, idle or running wait line. `Waiting` strings do not change.
- `Decision.Held []string`: filled by the engine (7.2); graph never sets it.
- Export `RunLine(step string, shell []string, cmd string) string`, which returns `spindle run --step <step> -- ` plus `shellLine`; `walker.command` uses it.
- Gap 58: the stale `job-<id>/stop` reason becomes `stale: files in the job's scope changed since its tree <first 8 of j.Tree>` (update the pin in `control_test.go`).
Tests (`joblines_test.go`): one JobLine each for queued, idle and running jobs; none for agent steps; the stop reason.
Review Focus: a step seen twice adds one JobLine; a dead job adds none; `next --json` gains no field.

```spindle-task
id = "2.3"
files = ["internal/graph/graph.go", "internal/graph/rules.go", "internal/graph/joblines_test.go", "internal/graph/control_test.go"]
produces = ["graph.Decision.JobLines", "graph.Decision.Held", "graph.RunLine"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'
risk = []
```

spindle run --step task-2.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'

## Task 3: Report contract

```spindle-task
id = "3"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report ./internal/state ./internal/engine'
```

### Task 3.1: `friction` front matter

Decisions: `Report.Friction []string` (`toml:"friction"`), every role. Validate: each entry one non-empty line, else `friction entry <n>: one non-empty line`.
Review Focus: absent key is nil; a multi-line entry.

```spindle-task
id = "3.1"
files = ["internal/report/report.go", "internal/report/friction_test.go"]
produces = ["report.Report.Friction"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report'
risk = ["parsing-semantics"]
```

spindle run --step task-3.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report'

### Task 3.2: Friction ledger events

Decisions: `KindFriction = "friction"`. `spindle ledger --friction` prints `<time RFC3339> <step>: <text>` per friction event, combines with `--run`; with `--md` it exits 2 (`--friction and --md do not combine`).
Review Focus: no events prints nothing, exit 0.

```spindle-task
id = "3.2"
files = ["internal/state/ledger.go", "internal/state/ledger_friction_test.go"]
produces = ["state.KindFriction"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger"'
risk = []
```

spindle run --step task-3.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger"'

### Task 3.3: `done` reads the report and the facts; run line in briefs

Decisions (`internal/engine/record.go`):
- Status from the report: unchanged (record.go:229-240 already reads it and refuses a mismatch; keep its message, engine_test.go:897 pins it).
- S0.2: without `--agent-id` or token flags, `done` takes them from `Store.ReadFacts(step)`; a given flag that differs from a stored fact is refused: `--tokens <n> does not match the observed <m>`.
- `frictionEvents(rec *state.StepRecord, rep *report.Report) []state.LedgerEvent`: each `Friction` entry becomes one `state.KindFriction` ledger event; `writeSummary` sets the new field `metrics.RunSummary.Friction []string` (json tag `friction,omitempty`) to `<step>: <text>` per friction event of the run.
- `writeBrief` ends implementer and fixer briefs of a leaf with `## Run` and the exact line `graph.RunLine(<step id>, p.cfg.Commands.ShellArgv(runtime.GOOS), <leaf test>)`, then `Copy this line; never type a step id.`
- `done` replaces its inline job and tagged-process loops (record.go:244-262) with `stepLiveWork`; the messages do not change.
- `markRunning`: a brief that cannot be built writes a ledger note `brief for <id> not built: <err>` before the error returns.
Tests (`done_report_test.go`): facts used and a mismatch refused; friction events and summary; the run line; the brief-failure note.
Review Focus: a controller step still needs a status; single quotes in the test command; facts with split versus total tokens.

```spindle-task
id = "3.3"
files = ["internal/engine/record.go", "internal/engine/done_report_test.go", "internal/metrics/summary.go"]
produces = ["engine.frictionEvents"]
consumes = ["report.Report.Friction", "state.KindFriction", "state.StepFacts", "engine.archiveRunningPlanReview", "graph.RunLine", "engine.stepLiveWork"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneReport|TestBrief"'
risk = ["parsing-semantics"]
```

spindle run --step task-3.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneReport|TestBrief"'

## Task 4: Help and agent text

```spindle-task
id = "4"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli ./templates ./skills'
```

### Task 4.1: `--help`, `-h`, `help`

Decisions: in `cli.Main`, no args, `help`, `--help` and `-h` print usage to stdout and return 0; unknown commands keep exit 2.
Review Focus: `-h` after a command name still goes to that command.

```spindle-task
id = "4.1"
files = ["internal/cli/cli.go", "internal/cli/cli_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli'
risk = []
```

spindle run --step task-4.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli'

### Task 4.2: Loop skill and writer templates

Decisions:
- `skills/spindle/SKILL.md`: dispatch with the printed `agent type` and pass the prompt block verbatim; never pipe or truncate spindle output; `kind: command`: run the `run:` line, then `spindle wait <job>` (again on exit 124); on `WAIT`, do what the `wake:` line says (default: one `spindle wait` as your only background task, then end the turn; a new one only after it ended); `HELD` steps start by themselves when a writer ends; `spindle next <id>` reprints and never dispatches; after a hand-back run `done` with no status and no token flags when the stop hook recorded them; when the harness says the agent still waits on its own background work, stop the agent with the harness stop tool, then `spindle stop --step <step>` and the `done` line.
- `templates/implementer.md`, `templates/fixer.md`: the report file is mandatory and overrides any rule to return findings in the hand-back; start long commands only with the brief's `## Run` line and wait with `spindle wait <job>`, again on 124; never a watcher tool, a `sleep` loop, a background shell or a trailing `&`; optional `friction = ["<one line>"]`. Keep the phrases `templates_test.go` requires; name no harness or product.
Review Focus: skill and templates agree; no banned names; the report example parses.

```spindle-task
id = "4.2"
files = ["skills/spindle/SKILL.md", "templates/implementer.md", "templates/fixer.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates ./skills'
risk = []
```

spindle run --step task-4.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates ./skills'

### Task 4.3: Reviewer templates

Decisions: `templates/task-reviewer.md`, `final-reviewer.md`, `refactor-reviewer.md`, `plan-reviewer.md`, `plan-consultant.md`: add one line saying the report file is mandatory and overrides any rule to return findings in the hand-back. Add an optional `friction = [...]` to the front matter example. Keep the phrases `templates_test.go` requires; name no harness or product.
Review Focus: each report example still parses; no banned names.

```spindle-task
id = "4.3"
files = ["templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md", "templates/plan-reviewer.md", "templates/plan-consultant.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'
risk = []
```

spindle run --step task-4.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'

## Task 5: Chase and minor-finding defects

```spindle-task
id = "5"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz ./internal/graph ./internal/state -short'
```

### Task 5.1: D1: a chase reported after its target finished

Decisions:
- `record.go` `chased(target, stopped)` archives the target only when it is `StepRunning`; else note `<target> already finished; chase ignored`. New `endMootChase(p *pass, target string)`: recording `done` for an agent step archives a running `chase/<target>` (stale); a late `done chase/<target>` fails `step chase/<target> is not running`.
- `internal/fuzz/world.go` mirrors both: `World.chased` and `World.Finish`.
- `internal/fuzz/run.go` `finishInflight` mirrors the engine too (option A of the first attempt): when an agent step (`s.Kind == model.StepKindAgent`, the same gate as the engine and `World.Finish`; graph/rules.go:488 chases only running agent steps) finishes with `err == nil` while `e.d.started["chase/"+s.ID]`, record `FeatResultUnderChase` as today, then `e.release("chase/"+s.ID)` and `delete(e.d.started, "chase/"+s.ID)`. The driver then never finishes a chase the engine ended. Do not make `not running` a sentinel or wrap it in `ErrDropped`; `internal/engine/fuzz_backend_test.go` does not change.
- Delete `D1-stuck`, `D1-finish`, `D1-g153`, `D1-g323`, `D1-g622`, `D1-g975`, `D1-reemit` from `known-failing.txt` and their `pinned` entries in `knownfail_test.go`. `D2` stays listed (6.1 removes it): engine seed 41 must still end in its double-dispatch. If the episode changed, re-pin `D2` in `known-failing.txt` to the new seed or detail; do not delete it.
- Keep the FuzzGraph corpus files `seed-153`, `seed-323`, `seed-622`, `seed-975`: they now replay as clean regression seeds.
Tests (in `knownfail_test.go`, where the D1 pins and `chaseAfterDone` lived at base `cfb8378`; no new test file, to stay at the 5-file cap): `TestChaseAfterDoneWave` and `TestChaseAfterDoneReview` (the `D1-stuck` and `D1-finish` pinned scenarios of base knownfail_test.go:114-141: no archived done wave; no running chase next to `finish`; the late chase result fails as not running). The first attempt left an untracked `internal/engine/d1_test.go` with these tests and `chaseAfterDone`: move them into `knownfail_test.go` unchanged, then delete `d1_test.go` (it is untracked, so the delete leaves no diff). The test command names `TestWorldTracksEngine` and leaves out `TestWorldStuckPathsParse`: that test pins the D1 stuck run and fails until 5.4 retires it. It runs `TestRun` and `TestDriver` because `finishInflight` changes: `TestRunBranches` (internal/fuzz/run_test.go:182) and `TestRunNotesResultUnderChase` (run_test.go:250) drive a chase next to its target.
Review Focus: a chase `answered` after its target finished; `TestWorldTracksEngine` and all `TestGraphProperty` seeds pass; no other known-failing line goes stale.

```spindle-task
id = "5.1"
files = ["internal/engine/record.go", "internal/fuzz/world.go", "internal/fuzz/run.go", "internal/engine/knownfail_test.go", "internal/engine/testdata/known-failing.txt"]
produces = ["engine.endMootChase"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz -short -run "TestChaseAfter|TestKnownFailingStillFail|TestWorldTracksEngine|TestWorldBenignRunsFinish|TestWorldFailedCheckStartsFix|TestGraphProperty|FuzzGraph|TestRun|TestDriver"'
risk = ["cross-module-invariant", "concurrency"]
```

spindle run --step task-5.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz -short -run "TestChaseAfter|TestKnownFailingStillFail|TestWorldTracksEngine|TestWorldBenignRunsFinish|TestWorldFailedCheckStartsFix|TestGraphProperty|FuzzGraph|TestRun|TestDriver"'

### Task 5.2: Gap 68: task-review minor findings are kept

Decisions (`internal/graph/apply.go`): write the regression test first with the seams shape: a task review that reports a minor finding with status `pass`, and one with `pass-minor`, then a final stage. `RunState.MinorFindings` must hold both report paths, and the first `final/fix-<n>` must list them in its inputs. Fix where the test fails (the `EventReviewPass` row has no `effRecordMinor`; also check that a re-review of the same task keeps an earlier path). The new row effect changes the lifecycle golden: regenerate `docs/diagrams/item-lifecycle.d2` with `go test ./internal/graph -run TestItemLifecycleD2Golden -update` and commit it. The test command skips `FuzzGraph` and `TestWorldStuckPathsParse`: they fail on D1 until 5.1 and 5.4 land, and the fuzz driver never sends a `pass` with a minor. Task 5's integration test runs them.
Review Focus: a `fail` review's minors stay recorded; `human/fix-waves` accept still clears them.

```spindle-task
id = "5.2"
files = ["internal/graph/apply.go", "internal/graph/minor_test.go", "docs/diagrams/item-lifecycle.d2"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz -short -skip "FuzzGraph|TestWorldStuckPathsParse"'
risk = ["cross-module-invariant"]
```

spindle run --step task-5.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz -short -skip "FuzzGraph|TestWorldStuckPathsParse"'

### Task 5.3: State: kept files and step facts

Decisions:
- `ItemState.Kept []string` (`json:"kept,omitempty"`): files a plan edit removed from a writing leaf while they hold its pending changes.
- `facts.go`: `type StepFacts struct { AgentID string; InputTokens, OutputTokens, Tokens *int }` (JSON); `Store.FactsPath(step) string` = `<run dir>/facts/<FileName(step, 0) without .md>.json`; `Store.WriteFacts(step string, f StepFacts) error` (atomic, `WriteFileAtomic`); `Store.ReadFacts(step string) (StepFacts, bool, error)`.
Tests (`facts_test.go`): round trip, old state files load, missing facts is `false, nil`.
Review Focus: step ids with `/` and `@` in file names.

```spindle-task
id = "5.3"
files = ["internal/state/state.go", "internal/state/facts.go", "internal/state/facts_test.go"]
produces = ["state.ItemState.Kept", "state.StepFacts"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state'
risk = ["parsing-semantics"]
```

spindle run --step task-5.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state'

### Task 5.4: Retire the D1 stuck-path test; guard the stuck wording in the graph

Decisions:
- Delete `TestWorldStuckPathsParse` from `internal/fuzz/world_test.go`. It replays graph seed 323 as a D1 stuck run, and 5.1 removes that stuck run. Drop imports it alone used.
- Its matching half is already covered by `TestMatchScopesStuckToFaultPaths` (internal/fuzz/oracle/knownfail_test.go:47). Keep its wording half: in `internal/graph/graph_test.go` `TestDecideFinal`, case `dirty tree blocks finish`, assert the `human/stuck` reason ends with `uncommitted paths: x.go, y.go`. Add a comment: the fuzz oracle parses this suffix (`uncommittedMarker`, internal/fuzz/oracle/knownfail.go:156), so rewording it breaks known-failing masking.
- 5.4 does not depend on 5.1: both edits pass before and after the D1 fix. No edge orders it: the leaf tests of 5.1, 5.2 and 7.2 leave out `TestWorldStuckPathsParse`, and only the Task 5 integration test, which runs after every Task 5 leaf, needs it gone.
- Exception to one package per leaf: the guard moves from the fuzz package to the graph package.
Review Focus: no other test in `world_test.go` loses a helper it uses; the asserted suffix matches `uncommittedMarker` exactly.

```spindle-task
id = "5.4"
files = ["internal/fuzz/world_test.go", "internal/graph/graph_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz ./internal/fuzz/oracle ./internal/graph -short -run "TestWorld|TestDecideFinal|TestMatchScopesStuckToFaultPaths"'
risk = []
```

spindle run --step task-5.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz ./internal/fuzz/oracle ./internal/graph -short -run "TestWorld|TestDecideFinal|TestMatchScopesStuckToFaultPaths"'

## Task 6: Replan, promotion and pass defects

```spindle-task
id = "6"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/jobs'
```

### Task 6.1: D2, gap 56 and W1-N3

Decisions (`internal/engine/record.go`):
- D2: `replanned()` archives a running `plan-review` with `archiveRunningPlanReview(p)` instead of deleting it; a finished one is still deleted.
- Gap 56: a replan whose plan hash equals `p.rs.PlanHash` (no `--plan` move) archives nothing, keeps `PlanReviews`, size check and batches, and writes ledger `replan kept the plan; done steps stay`.
- W1-N3: the `done` switch also calls `p.promotion(rec)` for `task-<id>/fix-<n>` with status done or done-with-concerns (today's reasons, the diff size included).
- Delete `D2` and `W1-N3` from `known-failing.txt` and their `pinned` entries.
Tests (`d2_test.go`): `TestReplanArchivesRunningPlanReview`, `TestReplanSamePlanKeepsDone`, `TestFixUndeclaredWritePromotes`.
Review Focus: the late result of the archived plan review is refused; a blocked fix does not promote.

```spindle-task
id = "6.1"
files = ["internal/engine/record.go", "internal/engine/d2_test.go", "internal/engine/knownfail_test.go", "internal/engine/testdata/known-failing.txt"]
produces = ["engine.archiveRunningPlanReview"]
consumes = ["engine.endMootChase"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplan|TestFixUndeclared|TestKnownFailingStillFail"'
risk = ["cross-module-invariant"]
```

spindle run --step task-6.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplan|TestFixUndeclared|TestKnownFailingStillFail"'

### Task 6.2: Gaps 57, 58 and 65 in the pass

Decisions (`internal/engine/engine.go`, `auto.go`):
- Gap 58: an alive job whose state is queued is never stale.
- Gap 57: `scopeOf` already gives `parent-*` the subtree's files, so write the failing test first: after `parent-<id>/check` passes, a change outside the subtree leaves it current, and a queued check job is not stopped as stale. Likely cause: the gap-58 path; other candidate: a record collected while `p.plan` was nil (empty scope). Fix what the test shows, in `engine.go`; a cause in `graph/rules.go` is reported `blocked-design`.
- Gap 65: rename `commitPlanFolder` (auto.go:77; its one caller is auto.go:101) to `commitPlan`. When `changeFolder` finds no folder, it commits the plan file alone (repo-relative `p.rs.PlanPath`, same subject, commit mode only). `commitPlanFolderOrAsk` keeps its failure path to `human/auto-plan-commit`, so `adoptPlan` and the record.go:350 retry both get the change.
Tests (`pass_gaps_test.go`): queued job not stale; parent check stays current; a commit after drift, after `done plan-review fixed`, after a replan, and for a plan outside the artifacts dir.
Review Focus: a job leaving the queue on this pass; nested parents; quick mode.

```spindle-task
id = "6.2"
files = ["internal/engine/engine.go", "internal/engine/auto.go", "internal/engine/pass_gaps_test.go"]
produces = ["engine.commitPlan"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPassGaps|TestStall|TestPlanRunGolden"'
risk = ["cross-module-invariant"]
```

spindle run --step task-6.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPassGaps|TestStall|TestPlanRunGolden"'

### Task 6.3: Gap 58: restamp a queued job at start

Decisions (`internal/jobs/jobs.go`): when admission lets a queued job start, the supervisor sets `Job.Tree` to the current snapshot of the job's dir; on a snapshot error it keeps the old tree and logs a line. `TestMain` in `jobs_test.go` unsets every `SPINDLE_*` variable before `m.Run` (gap 43).
Tests (`restamp_test.go`): a queued job's tree changes at start; a job that never queued keeps its tree.
Review Focus: the record update races no reader (use `update`).

```spindle-task
id = "6.3"
files = ["internal/jobs/jobs.go", "internal/jobs/restamp_test.go", "internal/jobs/jobs_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'
risk = ["process-control", "concurrency", "cross-module-invariant"]
```

spindle run --step task-6.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'

## Task 7: Ownership, writer cap, adapter values

```spindle-task
id = "7"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/config'
```

### Task 7.1: W1-b: narrowed files stay owned

Decisions:
- `inherit.go`: `releaseOrphans(pl)` also compares each writing leaf (item with `BaseTree`, not committed) in the old `p.plan` with `pl`: a file the leaf no longer declares, that changed since its `BaseTree` and differs from HEAD, and that no other leaf of `pl` declares, joins `ItemState.Kept` (ledger note `task <id> keeps <file> until it commits`).
- `keptFiles(t, it)` = declared files plus `Kept`. `auto.go` task commits use it for the review-tree comparison and the commit paths; the commit clears `Kept`. `promotion` passes it as `Declared`.
- Delete `W1-b` from `known-failing.txt` and its `pinned` entry.
Tests (`w1b_test.go`): the shape of the `W1-b` pinned scenario (knownfail_test.go:143-161) commits `a.txt` with task 1.1; an unchanged narrowed file is not kept.
Review Focus: a narrowed file another leaf now declares; a narrowed leaf whose running result is dropped and re-run; quick mode.

```spindle-task
id = "7.1"
files = ["internal/engine/inherit.go", "internal/engine/auto.go", "internal/engine/w1b_test.go", "internal/engine/knownfail_test.go", "internal/engine/testdata/known-failing.txt"]
produces = []
consumes = ["state.ItemState.Kept", "engine.archiveRunningPlanReview", "engine.commitPlan"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestW1|TestKnownFailingStillFail"'
risk = ["cross-module-invariant"]
```

spindle run --step task-7.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestW1|TestKnownFailingStillFail"'

### Task 7.2: Writer cap stopgap

Decisions (`internal/graph/admitw.go`: `HoldWriters(d *Decision, rs *state.RunState, max int)`. `runPass` calls it after `graph.Decide` and before `markRunning`, so `check` sees the same result. The fuzz `World` (internal/fuzz/world.go:355) calls it after its own Decide with `cfg.Machine.MaxWriters`, else 2):
- `HoldWriters`: running writers = live running implement and fix records. Ready writer steps (role implementer or fixer) beyond `max - running`, in printed order, move from `d.Ready` to `d.Held` as `<id>: writer admission: <n> running, max_writers <max>`. `max` = `cfg.Machine.MaxWriters`, else 2.
- `runPass` calls `p.stopGuardNotes()` when `p.mark`, before `graph.Decide`.
- With no ready step left and any held step, `HoldWriters` appends to `d.Waiting` one line per running writer, `<id>: running (holds writer admission)`, sorted by id, so the decision is WAIT (S7.1) and the oracle `non-empty` invariant (internal/fuzz/oracle/oracle.go:100: no ready, no waiting, not done) holds; `check` exits 0.
Tests (`internal/graph/admitw_test.go`): three ready implements with one running and max 2 hold two; held steps are not marked running; WAIT with only held steps and a non-empty `Waiting`; non-writer steps are never held.
Out of scope: engine tests that expect three parallel implements and the `TestWorldTracksEngine` coverage guard are 7.4's (its test skips `TestWorldTracksEngine`, and `TestStallIdleWhileReady`, which 2.2 updates).
Review Focus: a fixer for a task whose writer is running; a held step that becomes ready next pass keeps its order.

```spindle-task
id = "7.2"
files = ["internal/graph/admitw.go", "internal/graph/admitw_test.go", "internal/engine/engine.go", "internal/fuzz/world.go"]
produces = ["graph.HoldWriters"]
consumes = ["graph.Decision.Held", "config.Machine.MaxWriters", "engine.commitPlan", "engine.endMootChase", "engine.stopGuardNotes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz -short -run "TestHoldWriters|TestStall|TestPlanRunGolden|TestWorld" -skip "TestWorldStuckPathsParse|TestWorldTracksEngine|TestStallIdleWhileReady"'
risk = ["concurrency", "cross-module-invariant"]
```

spindle run --step task-7.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz -short -run "TestHoldWriters|TestStall|TestPlanRunGolden|TestWorld" -skip "TestWorldStuckPathsParse|TestWorldTracksEngine|TestStallIdleWhileReady"'

### Task 7.3: `max_writers` and the dispatch agent type

Decisions:
- `Machine.MaxWriters *int` (`toml:"max_writers"`, user layer only like `contain`; positive).
- K8: `HarnessEntry.AgentType string` (`toml:"agent_type"`), merged per layer; `(c *Config) AgentType(harness string) string`. `defaults.toml`: `[harnesses.claude-code] agent_type = "claude"`: the general-purpose type refuses to write `.md` reports. UNVERIFIED beyond one test: the smoke test confirms it.
Tests (`b0_config_test.go`): defaults, a repo layer setting `max_writers` is an error, agent type per layer.
Review Focus: an unknown harness returns ""; models output unchanged.

```spindle-task
id = "7.3"
files = ["internal/config/config.go", "internal/config/sections.go", "internal/config/load.go", "internal/config/defaults.toml", "internal/config/b0_config_test.go"]
produces = ["config.Machine.MaxWriters", "config.Config.AgentType"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'
risk = []
```

spindle run --step task-7.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'

### Task 7.4: Engine tests under the writer cap (tests only)

Decisions (test files only; no production code changes):
- `engine_test.go`: add `userMaxWriters(t *testing.T, n int)`, shaped like `userSpare` (engine_test.go:1678): `t.Setenv("XDG_CONFIG_HOME", t.TempDir())` and write `[machine]\nmax_writers = <n>\n` to `<dir>/spindle/config.toml`. `max_writers` is user layer only (7.3), so a repo `spindle.toml` cannot set it.
- `TestParallelPassesSerialize` (engine_test.go:1344) calls `userMaxWriters(t, 3)` before `startPlan`; the rest is unchanged. It tests the engine lock, not admission.
- `TestCheckWritesNothing` (engine_test.go:1188): the `CheckCommand` assertion checks that stdout contains `task-1/commit\n` (the `WriteCheck` form) in place of `STEP task-1/commit`. Exit code 2 stays.
- `w1r3_test.go`: `dropTask2` calls `userMaxWriters(e.t, 4)` first. After the drift, task-2.1/implement keeps its running record (`drift` does not archive it; only its late result does, record.go:298), so task-1.1 and task-2.1 count as two running writers, and `TestDroppedWorkIsCommittedOncePerFile` needs task-3.1 and task-4.1 ready beside them. `TestInheritorIsNotPromotedForTheDroppedTasksOtherFiles`, `TestPendingFilesCountAsOtherDeclared` and `TestCommittedInheritanceIsRetired` need task-3.1/implement ready. They test inheritance, not admission.
- `world_tracks_test.go` `TestWorldTracksEngine`: run seeds 1..5 twice, as subtests `cap2/<seed>` (default cap: the third leaf is held, so engine and World are compared on held steps) and `cap3/<seed>` (`userMaxWriters(t, 3)` inside the subtest, before `newEngineBackend` and `config.Load`, so the engine and the World read the same cap). The `worldTracksPaths` and `done` guards take the union of both sets. Do not change `engineLeaves`, `enginePasses`, `fuzz.Script` or `HoldWriters`.
- Add `TestWriterCapHoldsThirdImplement` (engine_test.go): three independent leaves, default config: `next` makes two implements ready and lists `task-3/implement` under `d.Held` with `writer admission: 0 running, max_writers 2`; after `task-1/implement` finishes, the next pass makes `task-3/implement` ready.
Review Focus: every test that sets `max_writers` says why it is not about admission; the held-step test pins the default of 2; `t.Setenv` is not used in a parallel test.

```spindle-task
id = "7.4"
files = ["internal/engine/engine_test.go", "internal/engine/w1r3_test.go", "internal/engine/world_tracks_test.go"]
produces = []
consumes = ["graph.HoldWriters", "config.Machine.MaxWriters", "engine.Reprint"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -short -run "TestParallelPassesSerialize|TestCheckWritesNothing|TestInheritorIsNotPromoted|TestPendingFilesCountAsOtherDeclared|TestCommittedInheritanceIsRetired|TestDroppedWorkIsCommittedOncePerFile|TestWorldTracksEngine|TestWriterCapHoldsThirdImplement|TestStall"'
risk = []
```

spindle run --step task-7.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -short -run "TestParallelPassesSerialize|TestCheckWritesNothing|TestInheritorIsNotPromoted|TestPendingFilesCountAsOtherDeclared|TestCommittedInheritanceIsRetired|TestDroppedWorkIsCommittedOncePerFile|TestWorldTracksEngine|TestWriterCapHoldsThirdImplement|TestStall"'

## Task 8: Shell guard and subagent stop guard

```spindle-task
id = "8"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck ./internal/harness/... ./hooks ./internal/engine'
```

### Task 8.1: Subagent background, watcher and pipe denies

Decisions:
- `type Call struct { Command string; Background, Watcher, Subagent, AgentKnown bool }`; `RegisterCallDecoder(func([]byte) (Call, bool))`; the old `RegisterDecoder` wraps into it (`Call{Command: cmd}`).
- While a run is active, deny (exit 2; message names `spindle run --step <step> -- <cmd>`, then `spindle wait <job>`): raw flock (as today); `Background` or `Watcher` when `Subagent`, or for every caller except `spindle wait` when not `AgentKnown`; `spindle next` or `spindle status` piped into `head`, `tail`, `cut`, `grep`, `sed`, `awk`, `less` or `more` (message `spindle output is short; run it whole`). `lex.go` reports pipe boundaries.
Tests (`denies_test.go`): each deny and allow; the controller's background `spindle wait` allowed.
Review Focus: a quoted pipe inside a string; nested `sh -c`; `|&`.

```spindle-task
id = "8.1"
files = ["internal/shellcheck/shellcheck.go", "internal/shellcheck/command.go", "internal/shellcheck/lex.go", "internal/shellcheck/denies_test.go"]
produces = ["shellcheck.Call", "shellcheck.RegisterCallDecoder"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'
risk = ["security", "parsing-semantics"]
```

spindle run --step task-8.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'

### Task 8.2: Claude Code decoders

Decisions:
- `ShellCall(payload []byte) (shellcheck.Call, bool)`: tool `Bash` (command, `run_in_background`) or `Monitor` (`Watcher`); `Subagent` when `agent_id` is set; `AgentKnown` true.
- `AgentStop(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool)`: reads `agent_id` and `agent_transcript_path`; the step is the first line of the first user message of the JSONL transcript; input tokens sum `input_tokens + cache_creation_input_tokens + cache_read_input_tokens` and output tokens `output_tokens` over the assistant `message.usage` records; `background` empty (UNVERIFIED in the payload).
Tests (`pretool_test.go`, `agentstop_test.go` with an inline transcript): both decoders; a missing transcript gives `ok` false.
Review Focus: long transcript lines (raise the scanner buffer); content given as parts.

```spindle-task
id = "8.2"
files = ["internal/harness/claudecode/pretool.go", "internal/harness/claudecode/agentstop.go", "internal/harness/claudecode/pretool_test.go", "internal/harness/claudecode/agentstop_test.go"]
produces = ["claudecode.ShellCall", "claudecode.AgentStop"]
consumes = ["shellcheck.Call", "state.StepFacts"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/claudecode'
risk = ["parsing-semantics", "security"]
```

spindle run --step task-8.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/claudecode'

### Task 8.3: The agent-stop guard

Decisions (`internal/engine/agentstop.go`):
- `type StopDecoder func(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool)`; `RegisterStopDecoder(d StopDecoder)`.
- `AgentStopMain(ctx context.Context, stdin io.Reader, stderr io.Writer) int` reads at most 1 MB. It returns 0 (allow) on any error, no run, no decoder, or a step that is not a running agent step. A payload with no step while agent steps run creates `<run dir>/stop-guard/no-step-<unix nanos>`. With a known step it always writes the facts (`WriteFacts`). It returns 2 with the reason on stderr when the report is missing or does not parse (`write <report> as your template says, front matter first`), when a job or tagged process of the step is alive (lists them; `run spindle stop --step <step> or spindle wait <job>`), or when `background` is non-empty. The count lives in `stop-guard/<step file>`; the third stop is allowed and creates `<step file>.gaveup`. No engine lock.
- `(p *pass) stopGuardNotes()` in agentstop.go: for each `.gaveup` and `no-step-*` file under `<run dir>/stop-guard/`, write one ledger note and remove the file. The notes are `stop guard gave up on <step> after two blocks` and `an agent stopped with no step id while agent steps ran`. It runs only when `p.mark`.
- `stepLiveWork(store *state.Store, root, runID string, cfg *config.Config, step string) (jobIDs []string, pids []int, err error)` holds the step-liveness rule (alive jobs; tagged processes minus spares); `AgentStopMain` uses it.
Tests (`agentstop_test.go`): each block reason, the third stop allowed, fail-open cases, facts written, notes written and files removed by the next marking pass.
Review Focus: a payload for a finished run; bad front matter; two stops at once.

```spindle-task
id = "8.3"
files = ["internal/engine/agentstop.go", "internal/engine/agentstop_test.go"]
produces = ["engine.AgentStopMain", "engine.RegisterStopDecoder", "engine.stopGuardNotes", "engine.stepLiveWork"]
consumes = ["state.StepFacts"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run TestAgentStop'
risk = ["process-control", "concurrency", "security"]
```

spindle run --step task-8.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run TestAgentStop'

### Task 8.4: `SubagentStop` hook entry

Decisions: `hooks.json` adds `SubagentStop` running `run-hook agent-stop` (timeout 30); the `Bash` matcher stays (it covers Monitor). `run-hook agent-stop` passes the payload to `spindle check --agent-stop` and exits 2 only when it does.
Review Focus: a missing binary fails open; the stop hook text stays `run spindle next`.

```spindle-task
id = "8.4"
files = ["hooks/hooks.json", "hooks/run-hook", "hooks/hooks_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./hooks'
risk = ["platform-specific"]
```

spindle run --step task-8.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./hooks'

### Task 8.5: Registry wiring

Decisions: `harness.Install` registers `shellcheck.RegisterCallDecoder(claudecode.ShellCall)` (in place of `RegisterDecoder(claudecode.ShellCommand)`) and `engine.RegisterStopDecoder(claudecode.AgentStop)`.
Review Focus: no import cycle (engine never imports harness).

```spindle-task
id = "8.5"
files = ["internal/harness/harness.go", "internal/harness/harness_test.go"]
produces = []
consumes = ["claudecode.ShellCall", "claudecode.AgentStop", "engine.RegisterStopDecoder", "shellcheck.RegisterCallDecoder"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness'
risk = []
```

spindle run --step task-8.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness'

## Task 9: Run binding by owner

```spindle-task
id = "9"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/runbind ./internal/jobs ./internal/engine ./internal/shellcheck ./internal/status ./internal/statusline'
```

### Task 9.1: `internal/runbind`

Decisions (new package; imports `jobs`, `state`, `gitx`, `workspace`):
- The owner is resolved as jobs resolve it: `jobs.Owner()` (the adapter-registered owner variable, accepted only as an ancestor; then the session leader's parent). The binding file is `<workspace.HostDir()>/owners/<pid>-<start token>`, JSON `{"root": "<worktree root>", "run_dir": "<abs run dir>"}`, written atomically.
- `Bind(root, runDir string) error`: no owner is a no-op. `Unbind(runDir string) error` removes every binding that points at `runDir`.
- `Find(cwd string) (root string, ok bool, err error)`: first the cwd's own repo (`gitx.Open(cwd)` and `workspace.CurrentRunDir`), when it holds a run whose `state.json` has no `finished`. Then the caller's own binding: valid when its run dir exists and the run has no `finished`; an invalid one is removed. The cwd wins, so a session that started a second run still drives the first one from its worktree. Each call removes bindings whose owner is dead (`jobs.PIDAlive` with the start token).
- Bindings live in the dir that the package var `BindDir func() (string, error)` returns: by default `<workspace.HostDir()>/owners`. In a test binary (`testing.Testing()`) the default returns "", and Bind, Unbind and the binding step of Find do nothing. Tests that bind set `BindDir` to a `t.TempDir()`. So a `go test` started from a live session never writes, reads or removes a real binding (engine tests call `Start` through `e.start`; stall_test.go:480 and shellcheck command_test.go:82 expect no run).
Tests (`bind_test.go`): `TestFindFromOtherCwd` (bound owner, cwd in another checkout, finds the run root), `TestFindPrefersCwdRun`, `TestFindIgnoresDeadOwner` (and removes the file), `TestFindIgnoresFinishedRun`, `TestUnbind`, `TestNoBindingInTestBinary` (default `BindDir`).
Review Focus: a pid reused with another start token; HostDir missing; a binding whose worktree was removed; concurrent Bind and Find.

```spindle-task
id = "9.1"
files = ["internal/runbind/bind.go", "internal/runbind/bind_test.go"]
produces = ["runbind.Bind", "runbind.Unbind", "runbind.Find", "runbind.BindDir"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/runbind'
risk = ["concurrency", "security"]
```

spindle run --step task-9.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/runbind'

### Task 9.2: Engine: bind at start, unbind at finish, discovery

Decisions:
- `cwdRoot` (new.go) returns `runbind.Find(cwd)` when it finds a run, else the cwd repo root as today. The run commands that use it (`check`, `next`, `done`, `ask`, `wait`) then reach the bound run from any cwd.
- `start` (command.go:38), `new` (new.go:90) and `plan check` (new.go:245) switch to the new `repoRoot()` (new.go: the cwd repo root, the old `cwdRoot`), so a new run, artifact or plan check stays where it is asked.
- The `start` handler (command.go) calls `runbind.Bind(root, st.Dir)` after `Start` returns; a bind error is a ledger note (`st.AppendLedger`), not a failure. `Start` itself does not bind, so the engine tests that call it bind nothing.
- `finishRun` (record.go) calls `runbind.Unbind(p.store.Dir)`; an abandoned run passes through it (engine.go:1160).
- `func init()` (new.go) calls `jobs.RegisterRunRoot(runbind.Find)`.
Tests (`bind_engine_test.go`, `runbind.BindDir` set to a temp dir): the `start` command writes a binding; `check` from a second checkout with the same owner sees the run; finish removes the binding; `start` and `new` from another checkout ignore the binding.
Review Focus: `start --new` replacing a bound run; quick mode; a test owner env that is not an ancestor binds nothing.

```spindle-task
id = "9.2"
files = ["internal/engine/command.go", "internal/engine/record.go", "internal/engine/new.go", "internal/engine/bind_engine_test.go"]
produces = []
consumes = ["runbind.Bind", "runbind.Unbind", "runbind.Find", "runbind.BindDir", "jobs.RegisterRunRoot", "engine.Reprint", "engine.frictionEvents"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestBindEngine|TestStartQuick|TestStall"'
risk = ["cross-module-invariant"]
```

spindle run --step task-9.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestBindEngine|TestStartQuick|TestStall"'

### Task 9.3: `check-shell` finds the bound run

Decisions: `runActive` (shellcheck/command.go) uses `runbind.Find(cwd)` and the found run's state instead of `gitx.Open(".")` plus `state.Active`.
Tests (`bind_shell_test.go`): a raw flock from another checkout is denied while the bound run is active.
Review Focus: the check stays inside its time budget; no binding and no repo allows.

```spindle-task
id = "9.3"
files = ["internal/shellcheck/command.go", "internal/shellcheck/bind_shell_test.go"]
produces = []
consumes = ["runbind.Find", "runbind.BindDir", "shellcheck.RegisterCallDecoder"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'
risk = ["security"]
```

spindle run --step task-9.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'

### Task 9.4: `status` and the statusline find the bound run

Decisions: `status.FindRoot(dir)` tries `runbind.Find(dir)` first, then its walk-up for a status file; the statusline uses `FindRoot`, so it follows. When `status` finds no run, it prints one line per other active worktree: `run <id> is active in <worktree> (<phase>): cd <worktree>`. `otherRuns(root)` (status/command.go) takes each `git worktree list --porcelain` entry other than `root` and reads its snapshot with `Read` (status.go:289); it lists those with `Active`.
Tests (`bind_status_test.go`): status from another checkout shows the bound run; no run lists the other worktree with the cd hint.
Review Focus: statusline output unchanged when no binding exists; a status file from a finished run.

```spindle-task
id = "9.4"
files = ["internal/status/command.go", "internal/status/bind_status_test.go"]
produces = []
consumes = ["runbind.Find", "runbind.BindDir"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status ./internal/statusline'
risk = []
```

spindle run --step task-9.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status ./internal/statusline'

### Task 9.5: Job commands find the bound run

Decisions: `runbind` imports `jobs`, so jobs cannot call it. `RegisterRunRoot(f func(cwd string) (string, bool, error))` (jobs/command.go) stores the finder; `openHere` (command.go:418) uses the root it finds, else the cwd repo as today. So `run`, `jobs`, `stop` and `logs` (callers at command.go:117, :205, :283, :355) reach the bound run, and the step guard sees it. When the found root does not contain the cwd, `run` starts the job in the root, so a run line typed in the main checkout tests the run's worktree.
Tests (`runroot_test.go`): a registered finder sends `jobs` and `run --step` to the found root; a job started from outside the root runs in the root; no finder keeps today's cwd behavior.
Review Focus: `run` with no `--step` from a cwd inside its own repo is unchanged; a finder error falls back to the cwd.

```spindle-task
id = "9.5"
files = ["internal/jobs/command.go", "internal/jobs/runroot_test.go"]
produces = ["jobs.RegisterRunRoot"]
consumes = ["jobs.WaitJobs"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'
risk = ["process-control", "cross-module-invariant"]
```

spindle run --step task-9.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'
