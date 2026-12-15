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
- `skills/writing-plans/SKILL.md`: the spec comes from the brainstorming skill or a fully specified request; keep "Do not stop for plan approval". Trim other text so the body stays at most 500 words (it is over the limit today: 523).
- `skills/spindle/SKILL.md`: "Never block on a question" applies inside a run. Add one line: when only `human/*` steps are open, end the turn without a background wait; the answer arrives on resume. Trim so the body stays at most 500 words (517 today).
- `skills/skills_test.go`: no limit is raised. Add a test that the brainstorming skill names `spindle ask`, the builder check, and `## Decisions`.

Review Focus: a word limit passing only by dropping a rule another skill or the engine relies on; routing text that still sends an underspecified request straight to writing-plans; a product name in the new skill; "Never block" wording that still forbids intake questions; the new skill telling the agent to ask questions the code already answers.

```spindle-task
id = "1.1"
files = ["skills/brainstorming/SKILL.md", "skills/using-spindle/SKILL.md", "skills/writing-plans/SKILL.md", "skills/spindle/SKILL.md", "skills/skills_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills/"
risk = []
```

### Task 1.2: Start refuses an unsettled spec

Spec R4.

Decisions:
- New `plan.CheckSpec(repoRoot string, p *Plan) []Problem` (use the package's existing problem type; if none fits, return `[]error`). It reads the plan's `**Spec:**` pointer (the backticked repo-relative path on the line that starts with `**Spec:**`). It reports a problem when the file does not exist, or when it has an `## Open questions` section that contains a list item (`- ` or `* ` or `1. ` at line start, before the next `## ` heading). The problem names the file and the line of the first item, and lists the ways on: answer the questions and move them to `## Decisions`, or remove the section.
- A plan with no `**Spec:**` line passes when it is a quick plan (made by `spindle new --quick`; use the marker the plan package already has for quick plans) and fails otherwise with a problem that says to write a spec with the brainstorming skill.
- Wire it into the validation that both `spindle plan check` and `spindle start` run (`internal/plan/validate.go`), so both refuse. Existing engine tests that start plans without a spec file must keep passing: update their fixtures to write a settled spec file, or mark them quick, whichever matches each test's intent.

Review Focus: a `## Open questions` heading with no items (passes); items under a later section after it (pass); a missing spec file; a quick plan with no spec; a path with spaces or a missing backtick.

```spindle-task
id = "1.2"
files = ["internal/plan/spec.go", "internal/plan/spec_test.go", "internal/plan/validate.go", "internal/plan/parse.go", "internal/plan/plan.go", "internal/plan/plan_test.go"]
produces = ["plan.CheckSpec"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/engine/"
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
- R7: after a final fix wave and its re-reviews, when the set of open finding keys is the same as before the wave, the engine opens no new wave and issues `human/fix-waves` at once. The question text says that the last wave changed no open finding. This is a chart guard on the existing fix-wave transition.
- R8: answering `human/fix-waves` with the accept action marks every open finding accepted in run state and writes a ledger line. After that, `spindle done finish merged` succeeds. Find the check that refused it in the pilot run (open minors in the findings log) and make accepted findings pass it. Add one test that drives the path: open minors, `human/fix-waves` answered with accept, finish step, `finish merged` accepted.

Review Focus: two steps that both report `F-1`; a re-review of the same step that closes `F-1`; a wave that closes one finding and opens another (not "unchanged"); accept with zero open findings; recovery of a run whose state has findings keyed by bare id (old runs must still load).

```spindle-task
id = "2.1"
files = ["internal/graph/runfinal.go", "internal/graph/runfinish.go", "internal/graph/effects.go", "internal/graph/runfinal_test.go", "internal/graph/runfinish_test.go", "internal/graph/minors_test.go", "internal/ask/answer.go", "internal/ask/ask_test.go", "internal/engine/record.go", "internal/engine/record_minors_test.go", "internal/engine/multiwave_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/ask/ ./internal/engine/"
risk = ["cross-module-invariant"]
```

### Task 2.2: Checks beside writers, sibling test files, needs-context slot, test-file grants

Spec R15, R16.

Decisions:
- R15a: a code check is not issued while a running writer step has a declared file in the check's package or test scope. Reuse the hotfix R1 scope test for parent checks (it matches `:(literal)` scopes through `graph.LiteralPathspecs`). It is issued once that writer ends.
- R15b: a finished sibling's declared files do not make plan check or the grant rule refuse a later task that adds a test file (`_test.go`, or a file the path classifier marks as test) in its own directory.
- R15c: a writer re-issued after `needs-context` does not take the writer slot while another writer step is already ready; the ready step goes first.
- R16: adding test files in a task's own directory to an unfinished task's `files` is adopted with a ruling by `editGrantable` (`internal/graph/runplan.go:148`) in every task state before `done`, including a needs-context state with no recorded implement result. Find why the hotfix run (gap 90) issued a full plan review, and pin that case with a test.

Review Focus: a check whose scope is a parent directory of the writer's file; a writer that ends while the check is held (check then issued once, not twice); a test file in a sibling's directory (not granted); needs-context re-issue with no other ready writer (takes the slot at once); a files-added edit that also adds a non-test file (not grantable).

```spindle-task
id = "2.2"
files = ["internal/graph/itememit.go", "internal/graph/admitw.go", "internal/graph/runplan.go", "internal/graph/parents.go", "internal/graph/itememit_test.go", "internal/graph/admitw_test.go", "internal/graph/runplan_test.go", "internal/graph/schedule_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/"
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
- `spindle run --exclusive <absolute path>` takes an exclusive `flock(2)` lock on that path itself (create the file if missing, mode 0666 masked by umask), so it excludes a raw `flock <path>` held by `scripts/check.sh` or a human. Keep `<hostDir>/exclusive/by-path` bookkeeping only if `spindle jobs` needs it for display. A name without a slash keeps the current `<hostDir>/exclusive/<name>.lock` behaviour.
- New `shellcheck.RewriteFlock(cmd string) (rewritten string, lockPath string, ok bool)`: for a command of the form `[VAR=value ...] flock <path> <cmd...>` (also `flock -x <path>`), it returns `env VAR=value ... <cmd...>` (or `<cmd...>` with no assignments) and `<path>`. Any other form returns ok false. Quoting is preserved word for word.
- The check-shell hook's refusal for a raw `flock` prints `spindle run --exclusive <path> -- <rewritten>` built with `RewriteFlock`.

Review Focus: a relative lock path (not rewritten; refusal says to use an absolute path); `flock` with `-n` or `-w` options (not rewritten); assignments with quoted values containing spaces; a `spindle run --exclusive /tmp/x.lock` waiting while `flock /tmp/x.lock sleep` holds it; the lock released when the supervisor is killed.

```spindle-task
id = "3.1"
files = ["internal/shellcheck/flock.go", "internal/shellcheck/flock_test.go", "internal/shellcheck/shellcheck.go", "internal/shellcheck/command.go", "internal/jobs/exclusive.go", "internal/jobs/exclusive_test.go", "internal/jobs/exclusive_cmd_test.go"]
produces = ["shellcheck.RewriteFlock"]
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck/ ./internal/jobs/"
risk = ["concurrency", "parsing-semantics", "platform-specific"]
```

### Task 3.2: Briefs, packages and run lines

Spec R5, R9, R10, R11 (brief wiring), R12 (run lines).

Decisions:
- R5: every `final/fix-N` brief lists every open finding by key (`<step id>/<finding id>`, as task 2.1 keys them), with severity, file and line, and the source report path, under `## Open findings`. Every fix brief, `final/fix-N` included, carries `## Run` lines as hotfix R12 specified. The pilot run's `final__fix-*.md` briefs had no `## Run` line: find why and fix it, with a test on a `final/fix-2` brief.
- R9: a final re-review brief after a fix wave says "Scope: fix-wave delta" and has a `## Inputs` section listing the open findings to re-check. The review package base is a commit id (not a tree id), so `git log` and `git merge-base` work. The package header states whether the changes are committed, from the real tree state.
- R10: the review dispatch names the implementer report path. A brief that names spec requirement ids gives the spec path from the plan's `**Spec:**` line.
- R11: when a brief's run line comes from a plan command that `shellcheck.RewriteFlock` accepts, the line is `spindle run --step <id> --exclusive <path> -- <rewritten>`. No brief contains a raw `flock`.
- R12: no brief run line contains a pipe.

Review Focus: a final fix brief with zero open findings; a finding with no file or line; a plan command with no flock (unchanged); a re-review after a wave whose commits are empty; a brief for a task with no spec R-ids (no spec line needed).

```spindle-task
id = "3.2"
files = ["internal/engine/brief.go", "internal/engine/brief_test.go", "internal/engine/brief_run_test.go", "internal/engine/final_inputs_test.go", "internal/engine/dispatch.go", "internal/engine/dispatch_test.go", "internal/review/brief.go", "internal/review/brief_test.go", "internal/review/package.go", "internal/review/package_test.go"]
produces = []
consumes = ["shellcheck.RewriteFlock"]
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
risk = []
```

### Task 3.4: Tokens at agent stop, idle guard, parent fix commits

Spec R13, R14, R18.

Decisions:
- R13: the agent-stop hook writes `facts/<step>.json` with `input_tokens` and `output_tokens` (the pilot run shows it does). Find why `metrics.jsonl` token fields stay null (statechart run) and fix the path from facts to metrics, so each step's metrics entry has its tokens. When facts hold tokens for a step, the printed `done` line for it has no `--tokens`.
- R14: `spindle check` (the Stop hook, `engine.Check`) also exits 2 when the run is active, no step is ready, no agent step is running, no `spindle wait` is armed, and the open steps are not only `human/*` steps. Its message says to arm `spindle wait` in the background. When only `human/*` steps are open, it exits 0. Use the existing wait-armed record if one exists; otherwise add a small marker that `spindle wait` writes and removes, inside the run folder. `Check` stays read-only.
- R18: a parent fix step's changed files are committed like a leaf fix's, scoped to the files the fixer changed (`commitPaths`, `internal/engine/auto.go:26`). After a parent fix, no path the fix changed is left uncommitted. Pin the gap 93 case with a test.

Review Focus: facts file missing or malformed (done line keeps `--tokens`); a `spindle wait` that crashed and left its marker (stale marker by PID check); only human steps plus a running job (job counts as work, exit 0 not forced); a parent fix that changed no file; a parent fix that changed a file outside the parent's scope.

```spindle-task
id = "3.4"
files = ["internal/engine/agentstop.go", "internal/engine/agentstop_test.go", "internal/harness/claudecode/agentstop.go", "internal/harness/claudecode/agentstop_test.go", "internal/metrics/metrics.go", "internal/metrics/metrics_test.go", "internal/engine/engine.go", "internal/engine/auto.go", "internal/engine/stall_test.go", "internal/engine/engine_test.go", "internal/jobs/wait.go", "internal/jobs/wait_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/harness/... ./internal/metrics/ ./internal/jobs/"
risk = ["process-control", "cross-module-invariant"]
```

### Task 3.5: Disk check

Spec R17.

Decisions:
- Before it starts a job, `spindle run` checks free space (`statfs`, available to unprivileged users) of the file system that holds the job's working directory. Below the floor it refuses with: the mount path, free MiB, and floor MiB, and exits non-zero without starting the job.
- Floor: 2048 MiB by default; `[machine] min_free_disk_mb` (positive int, user config only like the other `[machine]` keys) overrides it. Add it to `defaults.toml` commented, and to config validation.
- `spindle doctor` prints free disk for the repo's file system and the floor, with the floor's source (default or file).
- Non-Linux: use the platform's statfs; where unsupported, skip the check and doctor says "disk check unsupported".

Review Focus: exactly at the floor (allowed); a working directory on a different mount than the repo; a zero or negative config value (refused at load); a statfs error (job starts, warning line in the job log); doctor with no user config.

```spindle-task
id = "3.5"
files = ["internal/jobs/command.go", "internal/jobs/disk.go", "internal/jobs/disk_test.go", "internal/config/config.go", "internal/config/load.go", "internal/config/config_test.go", "internal/config/defaults.toml", "internal/doctor/doctor.go", "internal/doctor/doctor_test.go"]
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
files = ["docs/bench/2026-12-long-bench.md", "docs/bench/2026-12-pilot-summary.md"]
produces = []
consumes = []
test = "test -s docs/bench/2026-12-long-bench.md"
risk = []
```
