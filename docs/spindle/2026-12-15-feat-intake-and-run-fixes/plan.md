# Intake stage and run fixes

**Spec:** `docs/spindle/2026-12-15-feat-intake-and-run-fixes/spec.md` (R1-R20)
**Goal:** Add the brainstorming intake stage and its start guard, fix the run bugs from the churn hotfix run and the pilot bench (gaps 84-100 and the bench friction items), and write the long-horizon bench prompt.

```spindle-run
type = "feat"
slug = "intake-and-run-fixes"
```

Rules for every leaf:
- Base: main at `1eec62a` or later. Read the spec requirements your task names; the spec path is above. Gap numbers refer to `.spindle/notes/fix-pr-dogfood-gaps.md`; friction items refer to `docs/bench/pilot-spindle-run/friction.txt`; the pilot run's state, briefs and reports are under `docs/bench/pilot-spindle-run/20261214-221036-heavy-commands/`.
- Every graph behaviour change is a chart row, an activity, an effect or a helper they call, in the existing chart files; `internal/graph/rules.go` gains no rule. `Check` and `spindle wait` stay read-only.
- A leaf that changes a switch over an enum runs the exhaustive linter; the scoped gate does this for the leaf's directories.
- Each leaf lists the existing tests that assert on the output it changes. Update those assertions to the new behaviour; never delete a case to make it pass, and never leave a negative assertion that the change makes vacuous. Update the engine goldens (`internal/engine/testdata/golden`) and stall files (`internal/engine/testdata/stalls`) only where the leaf's own requirement changes their text, and say which in the report.
- Skill and template text follows the existing writing rules: short sentences, one idea per sentence, active voice, no product or harness names (the skills test enforces names and word limits).
- Start long commands only with the leaf's `spindle run` line and wait with `spindle wait`. Never pipe a test command.

| Symbol | Producer |
|---|---|
| `shellcheck.RewriteFlock` | 3.1 |
| `plan.CheckSpec` | 1.2 |
| `plan.Plan.SpecPath` | 1.2 |
| `state.Finding.Line` | 2.1 |
| `plan.Limits.Finished` | 2.2 |

## Task 1: Intake

```spindle-task
id = "1"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills/ ./internal/plan/ ./internal/engine/"
```

### Task 1.1: Brainstorming skill and routing

Spec R1, R2, R3, and the skill line of R14.

Decisions:
- New `skills/brainstorming/SKILL.md`, front matter `name: brainstorming`, description starting "Use when ", at most 500 words. Content per R1: read the project first; route on three paths; ask only questions that change the build, through `spindle ask` with the `question` template, independent questions together, one recommended option each; propose one design that one reply can approve; one builder-check subagent reads the spec as its builder and lists what it would still need to ask, and each item is answered in the spec or asked; spec at the `spindle new` path with a `## Decisions` section and no open questions; then the writing-plans skill. Visual work: at most two sentences pointing to design spec §5.3.
- `skills/using-spindle/SKILL.md` (limit 250 words): every change that is not fully specified goes to the brainstorming skill first, before writing-plans or quick mode. Define "fully specified" in one sentence: every choice that changes the build is stated in the request or fixed by the code.
- `skills/writing-plans/SKILL.md`: the spec comes from the brainstorming skill or a fully specified request; keep "Do not stop for plan approval". Trim other text so the body stays at most 500 words (it is at the limit today: 500 words as `skills_test.go` counts them).
- `skills/spindle/SKILL.md`: "Never block on a question" applies inside a run. Add one line: when only `human/*` steps are open, end the turn without a background wait; the answer arrives on resume. Trim so the body stays at most 500 words (496 today).
- `skills/skills_test.go`: no limit is raised. Add a test that the brainstorming skill names `spindle ask`, the builder check, and `## Decisions`.

Review Focus: a word limit passing only by dropping a rule another skill or the engine relies on; routing text that still sends an underspecified request straight to writing-plans; a product name in the new skill; "Never block" wording that still forbids intake questions; the new skill telling the agent to ask questions the code already answers.

```spindle-task
id = "1.1"
files = ["skills/brainstorming/SKILL.md", "skills/using-spindle/SKILL.md", "skills/writing-plans/SKILL.md", "skills/spindle/SKILL.md", "skills/skills_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills/"
risk = ["cross-module-invariant"]
```

### Task 1.2: Start refuses an unsettled spec

Spec R4.

Decisions:
- The parser records the plan's `**Spec:**` pointer as `Plan.SpecPath`: the backticked repo-relative path on the line that starts with `**Spec:**`, empty when there is none. Task 3.2 reads this field for R10; nothing else parses the line.
- New `plan.CheckSpec(repoRoot string, p *Plan, quick bool) []error`, returning `*Problem` values (`internal/plan/plan.go:73`). It reports a problem when the spec file does not exist, or when it has an `## Open questions` section that contains a list item (`- ` or `* ` or `1. ` at line start, before the next `## ` heading). The problem names the file and the line of the first item, and lists the ways on: answer the questions and move them to `## Decisions`, or remove the section.
- A plan with an empty `SpecPath` passes when `quick` is true and fails otherwise with a problem that says to write a spec with the brainstorming skill. The plan package has no quick marker: quick is a caller fact.
- Do not call it from `Plan.Validate`: that method has no repo root, and fuzz (`internal/fuzz/world.go:138`), replans (`internal/engine/record.go:859,883`) and proposed-plan parsing (`internal/engine/chart.go:400`) also call it. Call `CheckSpec` in exactly two places. `engine.Start` (`internal/engine/engine.go:1311`, after `Validate`) passes its `quick` argument. `spindle plan check` (`internal/engine/new.go:284`) passes `len(pl.Tasks) == 1`, the same quick test it uses for `sizecheck.Quick` at `new.go:298`. It prints each problem through its `say` line.
- Existing engine tests start plans from two generators: `planText` (`internal/engine/engine_test.go:211`) and `fuzz.Scenario.PlanText` (`internal/fuzz/scenario.go:116`). The second is used by `newEngineBackend` (`internal/engine/fuzz_backend_test.go:95`) and by the plan rewrites at `fuzz_backend_test.go:352,475` and `w1b_test.go:72`. Make both generators emit ``**Spec:** `spec.md` ``. `newEnv` (`engine_test.go:176`) writes a settled `spec.md` into its init commit, so no start sees an untracked file. Quick-mode tests pass `quick` and need nothing.

Review Focus: a `## Open questions` heading with no items (passes); items under a later section after it (pass); a missing spec file; a quick plan with no spec; a path with spaces or a missing backtick.

```spindle-task
id = "1.2"
files = ["internal/plan/spec.go", "internal/plan/spec_test.go", "internal/plan/parse.go", "internal/plan/plan.go", "internal/plan/plan_test.go", "internal/engine/engine.go", "internal/engine/new.go", "internal/engine/engine_test.go", "internal/fuzz/scenario.go"]
produces = ["plan.CheckSpec", "plan.Plan.SpecPath"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/engine/ ./internal/fuzz/"
risk = ["parsing-semantics", "cross-module-invariant"]
```

## Task 2: Graph: findings, fix waves, scheduling, grants

```spindle-task
id = "2"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/ask/ ./internal/engine/ ./internal/fuzz/..."
```

### Task 2.1: Finding keys, fix-wave convergence, accept and finish

Spec R6, R7, R8.

Decisions:
- R6: `recordFindings` (`internal/graph/runfinal.go:529`) keys each finding by `<step id>/<report finding id>`, for example `task-1.2/F-1`. A later record of the same step (re-review a2, a3) still matches its earlier findings by that key. Every reader of the finding map (open-finding lists, re-review inputs, `human/fix-waves` question text) uses the same key. In the pilot run, task-1.3's `F-1`/`F-2` replaced task-1.2's and task-2.2's (friction 22:41:03Z); pin that case with a test.
- R5 support: add `Line *int` (`json:"line,omitempty"`) to `state.Finding` (`internal/state/chart.go:58`), and have `recordFindings` copy `report.Finding.Line` into it. Task 3.2 lists it in fix briefs.
- R7: after a final fix wave and its re-reviews, when the set of open finding keys is the same as before the wave, the engine opens no new wave and issues `human/fix-waves` at once. The question text says that the last wave changed no open finding. This is a chart guard on the existing fix-wave transition.
- R8: answering `human/fix-waves` with the accept action marks every open finding accepted in run state and writes a ledger line. After that, `spindle done finish merged` succeeds. Find the check that refused it in the pilot run (open minors in the findings log) and make accepted findings pass it. Add one test that drives the path: open minors, `human/fix-waves` answered with accept, finish step, `finish merged` accepted.

Review Focus: two steps that both report `F-1`; a re-review of the same step that closes `F-1`; a wave that closes one finding and opens another (not "unchanged"); accept with zero open findings; recovery of a run whose state has findings keyed by bare id (old runs must still load).

```spindle-task
id = "2.1"
files = ["internal/graph/runfinal.go", "internal/graph/runfinish.go", "internal/graph/effects.go", "internal/graph/runfinal_test.go", "internal/graph/runfinish_test.go", "internal/graph/minors_test.go", "internal/ask/answer.go", "internal/ask/ask_test.go", "internal/engine/record.go", "internal/engine/record_minors_test.go", "internal/engine/multiwave_test.go", "internal/state/chart.go", "internal/graph/recover.go", "internal/graph/recover_test.go", "internal/graph/apply.go", "internal/engine/ask.go", "internal/graph/fix1_test.go", "internal/engine/chart.go", "internal/engine/chart_test.go"]
produces = ["state.Finding.Line"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/ask/ ./internal/engine/"
risk = ["cross-module-invariant"]
```

### Task 2.2: Checks beside writers, sibling test files, needs-context slot, test-file grants

Spec R15, R16.

Decisions:
- R15a: a leaf code check (emitted at `internal/graph/itemcheck.go:101`) is not issued while a running writer step has a declared file in the check's package or test scope. Reuse the hotfix R1 hold for parent checks: `runCtx.runningWriterOn` (`internal/graph/itemcheck.go:280`) and its `c.wait` line (`itemcheck.go:266`). Widen the match from equal files to the check's package or test scope in that one helper, so parent and leaf checks share it. The check is issued once that writer ends.
- R15b: a finished sibling is one whose item is `Committed`. Both rules below use only this definition.
- R15b, grant rule: `grantable` (`internal/graph/events.go:137`) already skips a `Committed` sibling (`events.go:172`). Keep it, and pin with a test that such a sibling does not block a test file (a file the path classifier marks as test) in the editing task's own directory.
- R15b, plan check: the sibling-file rule in `Plan.Validate` (`internal/plan/validate.go:93-99`) has no run state. Add `Finished map[model.TaskID]bool` to `plan.Limits` (`internal/plan/plan.go:46`); nil outside a run. The rule does not refuse a pair in which one sibling is finished. The engine sets it from the run's `Committed` items where it validates an edited plan (`parsePlan`, `internal/engine/chart.go:393`). `spindle plan check` outside a run passes nil and stays strict.
- R15c: a writer re-issued after `needs-context` does not take the writer slot while another writer step is already ready; the ready step goes first.
- Tests: R15a and R15c cases go in `schedule_test.go`, R15b grant cases in `events_test.go`, R16 in `runplan_test.go`, and the `Limits.Finished` rule in `plan_test.go`.
- R16: adding test files in a task's own directory to an unfinished task's `files` is adopted with a ruling by `editGrantable` (`internal/graph/runplan.go:148`) in every task state before `done`, including a needs-context state with no recorded implement result. Find why the hotfix run (gap 90) issued a full plan review, and pin that case with a test.

Review Focus: a check whose scope is a parent directory of the writer's file; a writer that ends while the check is held (check then issued once, not twice); a test file in a sibling's directory (not granted); needs-context re-issue with no other ready writer (takes the slot at once); a files-added edit that also adds a non-test file (not grantable).

```spindle-task
id = "2.2"
files = ["internal/graph/itememit.go", "internal/graph/itemcheck.go", "internal/graph/events.go", "internal/graph/admitw.go", "internal/graph/runplan.go", "internal/graph/events_test.go", "internal/graph/runplan_test.go", "internal/graph/schedule_test.go", "internal/plan/validate.go", "internal/plan/plan.go", "internal/plan/plan_test.go", "internal/graph/churn_check_test.go", "internal/engine/brief_run_test.go", "internal/engine/churn_engine_test.go", "internal/engine/churn_stale_test.go", "internal/engine/dispatch_wire_test.go", "internal/engine/pass_gaps_test.go", "docs/diagrams/run-chart.d2"]
produces = ["plan.Limits.Finished"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/plan/ ./internal/engine/"
risk = ["concurrency", "cross-module-invariant"]
```

## Task 3: Engine, jobs and hooks

```spindle-task
id = "3"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/review/ ./internal/jobs/ ./internal/shellcheck/ ./internal/harness/... ./internal/metrics/ ./internal/config/ ./internal/doctor/ ./templates/"
```

### Task 3.1: One lock for heavy commands

Spec R11 (lock and rewrite; the brief wiring is task 3.2).

Decisions:
- `spindle run --exclusive <absolute path>` already locks that path itself: `exclusivePath` returns an absolute path unchanged (`internal/jobs/exclusive.go:48-53`), and `takeExclusive` takes `flock.TryLock` on it (`exclusive.go:230`), which is `flock(2)` (`internal/flock/flock_unix.go:15`). The `by-path` file is only the holder note (`exclusive.go:142`). Do not rewrite the lock code. Pin the behaviour with one test: `spindle run --exclusive /tmp/x.lock` waits while a raw `flock /tmp/x.lock sleep` holds it.
- New `shellcheck.RewriteFlock(cmd string) (rewritten string, lockPath string, ok bool)`: for a command of the form `[VAR=value ...] flock <path> <cmd...>` (also `flock -x <path>`), it returns `env VAR=value ... <cmd...>` (or `<cmd...>` with no assignments) and `<path>`. Any other form returns ok false. Find the form with the package's lexer and prefix walk (`lex`, `skipPrefix`, as `CallsFlock` uses them at `internal/shellcheck/shellcheck.go:52-84`); `lex` unquotes words and keeps no positions, so re-quoting lexed words would turn `PATH=/x:$PATH` into a literal. Record each word's start and end byte offset in the lexer (`internal/shellcheck/lex.go`, `lexBody` scans the input by index), and cut each assignment and `<cmd...>` from the original string, so quoting and `$VAR` text stay word for word.
- The check-shell hook's refusal for a raw `flock` prints `spindle run --exclusive <path> -- <rewritten>` built with `RewriteFlock`.

Review Focus: a relative lock path (not rewritten; refusal says to use an absolute path); `flock` with `-n` or `-w` options (not rewritten); assignments with quoted values containing spaces; a `spindle run --exclusive /tmp/x.lock` waiting while `flock /tmp/x.lock sleep` holds it; the lock released when the supervisor is killed.

```spindle-task
id = "3.1"
files = ["internal/shellcheck/flock.go", "internal/shellcheck/flock_test.go", "internal/shellcheck/shellcheck.go", "internal/shellcheck/lex.go", "internal/shellcheck/command.go", "internal/shellcheck/command_test.go", "internal/jobs/exclusive.go", "internal/jobs/exclusive_test.go", "internal/jobs/exclusive_cmd_test.go"]
produces = ["shellcheck.RewriteFlock"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck/ ./internal/jobs/"
risk = ["concurrency", "parsing-semantics", "platform-specific"]
```

### Task 3.2: Briefs, packages and run lines

Spec R5, R9, R10, R11 (brief wiring), R12 (run lines).

Decisions:
- Brief assembly lives in `internal/engine/record.go`: `writeBrief` (`:190`), the `## Run` section (`:253-268`), `runCommands` (`:288`) and `openFindingLines` (`:315`). `internal/engine/brief.go` holds only `briefBase` and `phaseSummary`. Make the R5, R9, R10, R11 and R12 brief changes there.
- R5: every `final/fix-N` brief lists every open finding by key (`<step id>/<finding id>`, as task 2.1 keys them), with severity, file and line (`state.Finding.Line`, from task 2.1), and the source report path, under `## Open findings`. Every fix brief, `final/fix-N` included, carries `## Run` lines as hotfix R12 specified. The pilot run's `final__fix-*.md` briefs had no `## Run` line: find why and fix it, with a test on a `final/fix-2` brief.
- R9: a final re-review brief after a fix wave says "Scope: fix-wave delta" and has a `## Inputs` section listing the open findings to re-check. The review package base is a commit id (not a tree id), so `git log` and `git merge-base` work. The package header states whether the changes are committed, from the real tree state.
- R10: the review dispatch names the implementer report path. A brief that names spec requirement ids gives the spec path from `plan.Plan.SpecPath` (task 1.2); do not parse the `**Spec:**` line again.
- R11: when a brief's run line comes from a plan command that `shellcheck.RewriteFlock` accepts, the line is `spindle run --step <id> --exclusive <path> -- <shell> <rewritten>`, built in the `record.go` run-line loop around `graph.RunLine` (`internal/graph/rules.go:419`), which stays unchanged. No brief contains a raw `flock`.
- R12: no brief run line contains a pipe.

Review Focus: a final fix brief with zero open findings; a finding with no file or line; a plan command with no flock (unchanged); a re-review after a wave whose commits are empty; a brief for a task with no spec R-ids (no spec line needed).

```spindle-task
id = "3.2"
files = ["internal/engine/record.go", "internal/engine/brief.go", "internal/engine/brief_test.go", "internal/engine/brief_run_test.go", "internal/engine/final_inputs_test.go", "internal/engine/dispatch.go", "internal/engine/dispatch_test.go", "internal/review/brief.go", "internal/review/brief_test.go", "internal/review/package.go", "internal/review/package_test.go", "internal/engine/done_chart_test.go"]
produces = []
consumes = ["shellcheck.RewriteFlock", "state.Finding.Line", "plan.Plan.SpecPath"]
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/review/"
risk = ["cross-module-invariant"]
```

### Task 3.3: Template text

Spec R5, R9, R12 (template side).

Decisions:
- `templates/fixer.md`: minors are in scope; fix every finding listed under `## Open findings`; use the brief's `## Run` lines.
- `templates/final-reviewer.md` and `templates/refactor-reviewer.md`: describe both scopes, full branch (first review) and fix-wave delta (re-review, with `## Inputs` findings to re-check), so the template matches the package (gap 99).
- `templates/implementer.md`, `templates/fixer.md`, `templates/task-reviewer.md`: never pipe a test command; read the job log with the printed command instead.
- `templates/templates_test.go`: assert each new rule's key phrase is present.

Review Focus: a template rule that contradicts a skill rule; the delta-scope text still asking for a full-branch verdict; template length growth beyond what the rule needs; a rule naming a product or harness.

```spindle-task
id = "3.3"
files = ["templates/fixer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md", "templates/implementer.md", "templates/task-reviewer.md", "templates/templates_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates/"
risk = ["cross-module-invariant"]
```

### Task 3.4: Idle guard, parent fix commits

Spec R14, R18.

Decisions:
- R14: `spindle check` (the Stop hook) also exits 2 when the run is active, no step is ready, no agent step is running, no `spindle wait` is armed, and the open steps are not only `human/*` steps. Its message says to arm `spindle wait` in the background. When only `human/*` steps are open, it exits 0. The exit mapping is `decide` (`internal/engine/command.go:93`), called from `CheckCommand` (`command.go:141`).
- R14, armed wait: reuse the existing record. The run-level wait (`wakeWait`, `internal/engine/jobcmd.go:85`) holds `<run dir>/wait.lock` and writes its pid into it. The pid stays in the file after the wait ends. Write the pid with its start token from `jobs.ProcStart` (`internal/jobs/jobs.go:627`), so a reused pid does not count. Check reads both and calls `jobs.PIDAlive(pid, start)` (`jobs.go:621`), so a crashed wait reads as not armed. The "already waiting: pid" reader in `wakeWait` (`jobcmd.go:104-108`) reads the new format and prints only the pid. Never probe with `flock.TryLock`: it creates and takes the lock, so a wait that starts at that moment would see "already waiting" and end at once. `Check` stays read-only. `internal/jobs/wait.go` is the job wait and does not change.
- R18: a parent fix step's changed files are committed like a leaf fix's, scoped to the files the fixer changed (`commitPaths`, `internal/engine/auto.go:26`, as the leaf fix commits at `auto.go:260,295`). After a parent fix, the tree has no uncommitted path that the fix made, except a path that another uncommitted task declares: that path waits for its owner's commit (ruling 2026-12-15). Pin the gap 93 case with a test.

Review Focus: a `spindle wait` that crashed and left its pid (stale, not armed); a pid reused by another process; only human steps plus a running job (job counts as work, exit 0 not forced); a parent fix that changed no file; a parent fix that changed a file outside the parent's scope.

```spindle-task
id = "3.4"
files = ["internal/engine/command.go", "internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go", "internal/engine/auto.go", "internal/engine/stall_test.go", "internal/engine/engine_test.go", "hooks/run-hook", "hooks/hooks_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/"
risk = ["process-control", "concurrency", "cross-module-invariant"]
```

### Task 3.5: Disk check

Spec R17.

Decisions:
- Before it starts a job, `spindle run` checks free space (`statfs`, available to unprivileged users) of the file system that holds the job's working directory. Below the floor it refuses with: the mount path, free MiB, and floor MiB, and exits non-zero without starting the job.
- Floor: 2048 MiB by default; `[machine] min_free_disk_mb` (positive int) overrides it. Make it user config only: add it to the user-only key list (`internal/config/load.go:347`), which holds `machine.max_writers` and `machine.contain` but not `min_free_mb`. Validate it beside `min_free_mb` (`load.go:937`). It is not `min_free_mb`, which is the free-memory floor of the admit package. Add it to `defaults.toml` commented, and to config validation.
- `spindle doctor` prints free disk for the repo's file system and the floor, with the floor's source (default or file).
- Platforms: `internal/jobs` already builds on Windows (`proc_windows.go`, `cloexec_windows.go`), so the statfs call cannot sit in one untagged file. Split it like `rss_linux.go` and `rss_other.go`: `disk_unix.go` (`//go:build unix`, `syscall.Statfs`) and `disk_other.go` (reports unsupported). `disk.go` keeps the floor logic and message. Where unsupported, skip the check and doctor says "disk check unsupported".

Review Focus: exactly at the floor (allowed); a working directory on a different mount than the repo; a zero or negative config value (refused at load); a statfs error (job starts, warning line in the job log); doctor with no user config.

```spindle-task
id = "3.5"
files = ["internal/jobs/command.go", "internal/jobs/disk.go", "internal/jobs/disk_unix.go", "internal/jobs/disk_other.go", "internal/jobs/disk_test.go", "internal/config/config.go", "internal/config/load.go", "internal/config/config_test.go", "internal/config/defaults.toml", "internal/doctor/doctor.go", "internal/doctor/doctor_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs/ ./internal/config/ ./internal/doctor/"
risk = ["platform-specific"]
```

## Task 4: Bench documents

```spindle-task
id = "4"
integration_test = "test -s docs/bench/2026-12-long-bench.md"
```

### Task 4.1: Long-horizon bench prompt and pilot note

Spec R19, R20.

Decisions:
- `docs/bench/2026-12-long-bench.md`, runner instructions for a separate runner session at the user's company, following the structure of `docs/bench/2026-12-pilot-bench.md` (read it first) and every point of R19: the worktree-executor task with a short, human-like, underspecified prompt (same style as the pilot prompt: what hurts today, what to build, "Done when scripts/check.sh passes; commit your work."); the answer key is delivered separately by the user and never enters the repo; one forced session break at 90 minutes; a pre-flight dry run proving each arm can receive a stand-in answer in its mode; acceptance in two parts (key items, scored from the separate key file; behaviour items listed in this file, design-independent, each with how to check it); runner instructions passed through a file the arms cannot read, never on a command line; 8-hour limit per arm; results CSV with the pilot columns plus `session_breaks` and `behaviour_passed`; scoring order as in the pilot (quality first, then cost).
- Copy the pilot's stand-in section, tone guide, decision habits and the 26 example exchanges verbatim.
- BASE_COMMIT: "the squash commit of the PR that adds this file (the runner reads it with `git log -1 --format=%H -- docs/bench/2026-12-long-bench.md`)".
- `docs/bench/2026-12-pilot-summary.md`: add the R20 line under "Method notes and caveats".
- Do not write any answer-key content in either file.

Review Focus: any design decision of the worktree executor leaking into the prompt or the behaviour items (behaviour items must hold for any reasonable design); a behaviour item with no concrete check; missing isolation rule from the pilot; key text anywhere in the repo.

```spindle-task
id = "4.1"
files = ["docs/bench/2026-12-long-bench.md", "docs/bench/2026-12-pilot-summary.md", "docs/bench/long-bench-scenario.sh"]
produces = []
consumes = []
test = "test -s docs/bench/2026-12-long-bench.md"
risk = []
```

## Task 5: Token metrics

```spindle-task
id = "5"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/harness/... ./internal/metrics/"
```

### Task 5.1: Tokens at agent stop

Spec R13. This leaf sits under its own parent because it edits `internal/engine/command.go`, which task 3.4, a child of Task 3, also declares; the engine serialises the two by their shared file.

Decisions:
- The agent-stop hook writes `facts/<step>.json` with `input_tokens` and `output_tokens` (the pilot run shows it does). Find why `metrics.jsonl` token fields stay null (statechart run). The metrics entry is built at `internal/engine/engine.go:741` from the record's tokens, which `done` merges from facts. Fix the path from facts to metrics, so each step's metrics entry has its tokens.
- Which harness records tokens: `RegisterStopDecoder` (`internal/engine/agentstop.go:35`) takes the harness name with the decoder, as `RegisterDispatchHarness` does (`internal/engine/chart.go:454`). `harness.Install` (`internal/harness/harness.go:35`) passes `claudecode.Name`. Update the test helper at `agentstop_test.go:41-43`.
- The done line: add a `NextFormat` field (`internal/engine/output.go:28`) that `nextFormat` (`internal/engine/command.go:106`) sets when `cfg.Harness` is the registered stop harness. When it is set, the agent done line (`agentDoneFlags`, `output.go:18,162`) has no `--tokens`. Update the assertions at `internal/engine/output_next_test.go:46,67`. The engine goldens and stall files do not change: they print the test-local `writeText` line (`internal/engine/output_text_test.go:76`), not `agentDoneFlags`.

Review Focus: facts file missing or malformed (metrics fields stay null, no crash); a harness that records no tokens (done line keeps `--tokens`); tokens given on the command line and in facts that differ.

```spindle-task
id = "5.1"
files = ["internal/engine/agentstop.go", "internal/engine/agentstop_test.go", "internal/harness/harness.go", "internal/harness/claudecode/agentstop.go", "internal/harness/claudecode/agentstop_test.go", "internal/metrics/metrics.go", "internal/metrics/metrics_test.go", "internal/engine/engine.go", "internal/engine/output.go", "internal/engine/output_next_test.go", "internal/engine/command.go", ".claude-plugin/plugin.json", ".claude-plugin/marketplace.json", "internal/harness/harness_test.go", "internal/harness/claudecode/doctor.go", "internal/harness/claudecode/doctor_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/harness/... ./internal/metrics/"
risk = ["cross-module-invariant"]
```
