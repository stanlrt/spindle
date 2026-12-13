# Fix the traps that hurt a spindle run

**Spec:** `docs/specs/2026-12-15-dogfood-designs.md` S0.2 (`done` part), S2.1, S2.2, S2.3, S6.1, S6.5, S6.6, S9, S10 (outside the chart: no `report/<step>` step), plus fix-pr gap 1 (`.spindle/notes/fix-pr-dogfood-gaps.md`).
**Goal:** The binary built from this plan prints step output the controller cannot lose, lets agents wait on jobs without watchers, refuses unknown step ids, and takes step facts from the report file, so it can drive the next plan.

```spindle-run
type = "fix"
slug = "run-traps"
```

Base: main after the seams PR merged. Every leaf has at most 3 files and one Go package dir. Goldens and stall expectations do not change: `WriteText` stays the dump they pin; the CLI prints with the new `WriteNext`.

| Symbol | Producer |
|---|---|
| `jobs.WaitJobs` | 1.1 |
| `jobs.RegisterStepGuard` | 1.1 |
| `engine.WaitCommand` | 1.2 |
| `graph.Decision.JobLines` | 2.3 |
| `engine.WriteNext` | 2.1 |
| `engine.NextFormat` | 2.1 |
| `engine.WriteCheck` | 2.1 |
| `report.Report.Friction` | 3.1 |
| `state.KindFriction` | 3.2 |
| `engine.AmendTokens` | 3.3 |

## Task 1: Jobs: wait and the run guard

```spindle-task
id = "1"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs ./cmd/spindle'
```

### Task 1.1: `jobs.WaitJobs`, step guard hook, run dedupe

Decisions:
- `WaitJobs(ctx context.Context, dirs []string, ids []string, timeout time.Duration, w io.Writer) int` in `internal/jobs/wait.go`. Polls every 1 s (package var `waitPoll` for tests). When every job has ended, it prints one line per job in argument order, `<id> exit <code> log <path>`, and returns the first non-zero exit code in argument order, else 0. A job that ended with no exit code (stopped, lost) prints `<id> <state> log <path>` and counts as exit 1. An unknown id prints `spindle wait: unknown job <id>` and returns 2 at once. On timeout it prints `still running; run spindle wait again: <ids>` and returns 124.
- `type StepGuard func(ctx context.Context, root, step string) error`; `RegisterStepGuard(g StepGuard)` stores one process-wide guard (nil allowed). `runMain` calls it when `--step` is set, before the job starts; a non-nil error prints `spindle run: <err>` and exits 2. No guard registered: no check (jobs tests stay as they are).
- Dedupe in `runMain`: when `--step` is set and a live job (`Alive`) in `dirs[0]` has the same step, the same argv (`slices.Equal`) and the same tree SHA, start nothing, print `job <id> already running for <step>; spindle wait <id>` and exit 0.
Tests (`wait_test.go`): `TestWaitJobsExitCodes` (0, first non-zero, stopped counts 1), `TestWaitJobsTimeout` (124 and the message), `TestWaitJobsUnknown`, `TestRunGuardRefuses` (guard error, exit 2, no job record), `TestRunDedupe` (second identical run prints the live id, one record).
Review Focus: a job ending between polls; mixed ids at timeout; dedupe on a different tree starts a job; a nil guard; exit-code order.

```spindle-task
id = "1.1"
files = ["internal/jobs/wait.go", "internal/jobs/command.go", "internal/jobs/wait_test.go"]
produces = ["jobs.WaitJobs", "jobs.RegisterStepGuard"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestWaitJobs|TestRunGuard|TestRunDedupe"'
risk = ["process-control", "concurrency"]
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-1.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestWaitJobs|TestRunGuard|TestRunDedupe"'

### Task 1.2: `spindle wait` command and the engine step guard

Decisions (`internal/engine/jobcmd.go`):
- `WaitCommand() cli.Command`, name `wait`, summary `wait for jobs, or for the run to change`. Usage: `spindle wait [<job>...] [--timeout <duration>]` (Go duration). Flags may follow job ids (use `parseInterspersed`).
- With job ids: `jobs.WaitJobs` over the run's job dirs; default timeout 100 s (const `defaultJobWait`; the adapter bound arrives in a later plan).
- With no id (wake wait, S6.5): default timeout 30 min. At start record the ready step ids and the `human/*` ids (ready, or running in state) from `Check` (read-only, no lock) and the ledger length (`len` of `Store.ReadLedgerTorn` events). Every 5 s (package var `wakePoll`) evaluate again; on any change, or when the run is finished, print `run spindle next` and exit 0. On timeout print `no change; run spindle next` and exit 0. No active run: `noRunMessage`, exit 1.
- Gap 72: one wake wait per run: it holds `<run dir>/wait.lock` (`flock.Lock(path, 0)`, pid inside); a second one prints `already waiting: pid <N>; end the turn` and exits 0.
- `func init()` calls `jobs.RegisterStepGuard(stepGuard)`. `stepGuard` allows the step when the active run is unfinished and the step is a live (not archived) running record, or a command step id (`isCommandStep`) that `Check` lists as ready or that has an alive job. Otherwise: `step <id> is not running; running steps: <ids, sorted, comma-separated>; copy the run line from your brief`. No active run: `no active run; drop --step outside a run`.
Tests (`jobcmd_test.go`, use the existing engine test env): `TestWaitWakesOnReadyChange`, `TestWaitWakeTimeout` (short poll and timeout), `TestWaitWakeSingleInstance` (a second wait exits at once with the pid), `TestWaitNoRun`, `TestStepGuardAllowsRunningAndReadyCommand`, `TestStepGuardRefusesUnknown` (message lists running steps).
Review Focus: a ready command step's `run:` line passes the guard; a killed wait frees the lock; an archived id is refused; wake wait sees a job end through `Check` without a pass; timeout parse error exits 2.

```spindle-task
id = "1.2"
files = ["internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go"]
produces = ["engine.WaitCommand"]
consumes = ["jobs.WaitJobs", "jobs.RegisterStepGuard"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard"'
risk = ["process-control", "cross-module-invariant", "concurrency"]
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-1.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard"'

### Task 1.3: Register `wait`

Decisions: `cmd/spindle/cmd_wait.go` registers `engine.WaitCommand()` in `init`, like `cmd_next.go`. Add `wait` to the name list of `TestRunCommandsAreRegistered`.
Review Focus: the command shows in usage; no other registration changes.

```spindle-task
id = "1.3"
files = ["cmd/spindle/cmd_wait.go", "cmd/spindle/main_test.go"]
produces = []
consumes = ["engine.WaitCommand"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./cmd/spindle'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-1.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./cmd/spindle'

## Task 2: Step output the controller cannot lose

```spindle-task
id = "2"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/graph'
```

### Task 2.1: `WriteNext` and `WriteCheck`

Decisions (`internal/engine/output.go`; `WriteText` stays unchanged):
- `type NextFormat struct { AgentDoneFlags string; Wake string }`; the zero value means `AgentDoneFlags = "--agent-id <id> --tokens <n>"` and `Wake = "start spindle wait in the background, then end the turn"` (a later plan fills them from adapter capabilities). `WriteNext(w io.Writer, d graph.Decision, f NextFormat)`. Each block, in this order: `STEP <id>`, `kind`, `role`, `model`, `effort` (when set), then for a non-controller agent step the dispatch prompt between `--- prompt (pass verbatim) ---` and `--- end prompt ---`, four lines: `<id>`, `Run spindle template <template> and follow it.`, `Brief: <brief>`, `Report: <report> (write this file before you hand back)`. Then `brief`, `report`, `done`, then the rest (`advisor`, `resume`, `template`, `run`, `workers`, `reason`, `deadline`, `statuses`).
- Never print `brief:` with an empty value; an agent step with an empty brief prints `brief: not built; run spindle next`.
- `done` line: non-controller agent `spindle done <id> <AgentDoneFlags>` (status comes from the report); controller `spindle done <id> <status>`; human and command lines as today.
- Control steps add one `next:` line per status: for `job-<id>/chase` with a queued job, `answered: the job stays queued and its queue clock restarts` and `stopped: the job stops; its step runs again later as an infrastructure exit`; for `job-<id>/stop` `stopped: the job stops; the engine records it`; for `chase/<step>` `answered: the agent keeps its step and gets a new deadline` and `stopped: the step is archived and emitted again`.
- A `WAIT` line whose step has a `graph.Decision.JobLines` entry prints instead: running `<step>: job <job> running, deadline <RFC3339 UTC>; spindle wait <job>; spindle logs <job>` (idle adds `(idle: <text>)` after `running`); queued `<step>: job <job> queued (<reason>), deadline <RFC3339 UTC>; spindle wait <job>`. A zero deadline prints no deadline part.
- After the `WAIT` lines: `wake: <Wake>`.
- Last line, after any output with steps: `printed: <id> <id> ...` (ready ids in printed order).
- `WriteCheck(w io.Writer, d graph.Decision)`: one line per ready id, then `run spindle next`. No brief, report or done line. Prints nothing when no step is ready.
Tests (`output_next_test.go`): field order of an agent block, the prompt block text, empty brief text, control `next:` lines, the job lines, the `printed:` line, `WriteCheck` output.
Review Focus: a decision with only WAIT prints no `printed:` line; a controller step has no prompt; human steps keep their done line; WAIT plus ready never prints the wake line.

```spindle-task
id = "2.1"
files = ["internal/engine/output.go", "internal/engine/output_next_test.go"]
produces = ["engine.WriteNext", "engine.NextFormat", "engine.WriteCheck"]
consumes = ["graph.Decision.JobLines"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestQuickRunGolden|TestPlanRunGolden"'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-2.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestQuickRunGolden|TestPlanRunGolden"'

### Task 2.2: `next <id>...`, `check` text, `done` flags

Decisions:
- `next` text output uses `WriteNext` with a zero `NextFormat`; `--json` is unchanged. `check` uses `WriteCheck` (exit codes unchanged).
- `next <id>...` (`internal/engine/reprint.go`, `Reprint(ctx context.Context, root string, ids []string, w io.Writer) int`): takes no lock, writes nothing, reads `state.Active` + `Load`. Per id: a live running record prints `RUNNING since <started, RFC3339 UTC>: do not dispatch again unless the agent is lost`, then its block from the record (model, the prompt with template `strings.ReplaceAll(role, "_", "-")`, brief `Store.BriefPath(id, attempt)`, report, done line). A step that `Check` lists as ready prints `<id>: ready, not dispatched: run spindle next` and nothing else. A done or archived record prints `STEP <id>`, `state`, `status`, `brief`, `report`, and `job` when set. An unknown id prints `<id>: unknown step`. Ends with the `printed:` line. Exit 1 when any id is unknown, else 0.
- `done --amend-tokens` (with `--tokens` or `--input-tokens/--output-tokens`, no status) calls `AmendTokens` and prints `amended <step>`. Without token flags it exits 2 with usage. A recorded `done` with tokens prints `recorded <step> (tokens <n>)`.
Tests (`reprint_test.go`): running, ready, done and unknown ids; no lock taken (a held run lock does not block it); state file unchanged; amend usage errors; template name per role matches the graph's emitted template for every agent role.
Review Focus: no prompt for a ready step; archived `@r<n>` ids; mixed known and unknown ids; `--json` with ids exits 2.

```spindle-task
id = "2.2"
files = ["internal/engine/command.go", "internal/engine/reprint.go", "internal/engine/reprint_test.go"]
produces = []
consumes = ["engine.WriteNext", "engine.WriteCheck", "engine.AmendTokens"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint|TestDoneAmend|TestStall"'
risk = ["concurrency"]
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-2.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint|TestDoneAmend|TestStall"'

### Task 2.3: Job facts for running command steps

Decisions (`internal/graph`): `type JobLine struct { Step, Job string; Deadline time.Time; Queued bool; Reason, Idle string }` and `Decision.JobLines []JobLine`. The command branch of `emit` appends one `JobLine` wherever it writes a queued, idle or running wait line (Reason = queue reason, Idle = `idleWaitsOn` text, Deadline = `j.Deadline`). The `Waiting` strings do not change, so no existing test or golden changes.
Tests (`joblines_test.go`): one JobLine each for a queued, an idle and a running job, with the job id and deadline; none for an agent step.
Review Focus: a step seen twice adds one JobLine; a dead job adds none; JSON output of `next --json` gains no field.

```spindle-task
id = "2.3"
files = ["internal/graph/graph.go", "internal/graph/rules.go", "internal/graph/joblines_test.go"]
produces = ["graph.Decision.JobLines"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-2.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'

## Task 3: Report contract

```spindle-task
id = "3"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report ./internal/state ./internal/engine'
```

### Task 3.1: `friction` front matter

Decisions: `Report.Friction []string` (`toml:"friction"`), allowed for every role. Validate: each entry is one non-empty line, else `friction entry <n>: one non-empty line`.
Review Focus: absent key is nil; a multi-line entry; unknown-key handling unchanged.

```spindle-task
id = "3.1"
files = ["internal/report/report.go", "internal/report/friction_test.go"]
produces = ["report.Report.Friction"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report'
risk = ["parsing-semantics"]
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-3.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report'

### Task 3.2: Friction ledger events

Decisions: `KindFriction = "friction"`. `spindle ledger --friction` prints one line per friction event, `<time RFC3339> <step>: <text>`, and combines with `--run`; with `--md` it exits 2 (`--friction and --md do not combine`). Markdown rendering lists friction events under their kind like other events.
Review Focus: no friction events prints nothing, exit 0; torn lines still warn.

```spindle-task
id = "3.2"
files = ["internal/state/ledger.go", "internal/state/ledger_friction_test.go"]
produces = ["state.KindFriction"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger"'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-3.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger"'

### Task 3.3: `done` reads the report; amend tokens; run line in briefs

Decisions (`internal/engine/record.go`):
- With no status argument, status and concerns come from the report (as today). A restated status that differs is refused: `status <given> does not match the report (<report status>); run done without a status`.
- Each `Friction` entry becomes one `state.KindFriction` ledger event (step and task set). `writeSummary` appends a `## Friction` list when any exist.
- `AmendTokens(ctx context.Context, root, step string, in, out, total *int, o Options) error`: the live record must be done (`step <id> is not done; amend adds tokens to a done step`); at least one count (`amend needs --tokens or --input-tokens/--output-tokens`). Each given count adds to the stored one (nil counts as 0). Ledger note `tokens amended`. Takes the engine lock like `Done`.
- `writeBrief` ends implementer and fixer briefs of a leaf with `## Run` and the exact line `spindle run --step <step id> -- <shell argv of [commands] shell, each word single-quoted> '<leaf test>'`, plus `Copy this line; never type a step id.`
- `markRunning`: a brief that cannot be built writes a ledger note `brief for <id> not built: <err>` before the error returns.
Tests (`done_report_test.go`): status omitted, matching and mismatched restated status, friction events and summary section, amend on running/done steps and sums, the run line text in an implement brief, the ledger note on a brief failure.
Review Focus: a controller step still needs a status; amend on an archived id; single quotes inside the test command; tokens nil versus 0.

```spindle-task
id = "3.3"
files = ["internal/engine/record.go", "internal/engine/done_report_test.go"]
produces = ["engine.AmendTokens"]
consumes = ["report.Report.Friction", "state.KindFriction"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneReport|TestAmendTokens|TestBriefRunLine|TestBrief"'
risk = ["parsing-semantics"]
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-3.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneReport|TestAmendTokens|TestBriefRunLine|TestBrief"'

## Task 4: Help and agent text

```spindle-task
id = "4"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli ./templates ./skills'
```

### Task 4.1: `--help`, `-h`, `help`

Decisions: in `cli.Main`, no args, `help`, `--help` and `-h` print usage to stdout and return 0. Unknown commands keep exit 2.
Review Focus: `-h` after a command name still goes to that command.

```spindle-task
id = "4.1"
files = ["internal/cli/cli.go", "internal/cli/cli_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-4.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/cli'

### Task 4.2: Loop skill and writer templates

Decisions:
- `skills/spindle/SKILL.md`: pass the printed prompt block verbatim (its last line is the `Report:` line); never pipe or truncate spindle output; for `kind: command`, run the `run:` line, then `spindle wait <job>` (again on exit 124); on `WAIT`, do what the `wake:` line says: by default start one `spindle wait` as your only background task and end the turn, and start a new one only after it ended; `spindle next <id>` reprints a step and never dispatches; when an agent returns, run `done` without a status (the report gives it); when the harness says the agent still waits on its own background work, stop the agent with the harness stop tool, then run `spindle stop --step <step>` and the `done` line; record late token counts with `done <step> --amend-tokens --tokens <n>`.
- `templates/implementer.md`, `templates/fixer.md`: the report file is mandatory and overrides any rule to return findings in the hand-back; start long commands only with the `## Run` line of the brief (copy it, never type a step id) and wait with `spindle wait <job>`, again on exit 124; never a watcher tool, a `sleep` loop, a background shell or a trailing `&`; optional `friction = ["<one line>"]` for problems with spindle itself. Keep the phrases `templates_test.go` requires; name no harness or product.
Review Focus: skill and templates agree; no banned names; the report example parses.

```spindle-task
id = "4.2"
files = ["skills/spindle/SKILL.md", "templates/implementer.md", "templates/fixer.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates ./skills'
risk = []
```

This run has no `spindle wait`: check `spindle jobs` in the foreground, then read `spindle logs <job>`.

spindle run --step task-4.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates ./skills'
