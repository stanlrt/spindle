# Engine core (order of work 2 + 2b) Implementation Plan

> **For agentic workers:** this plan is executed task by task by a controller.
> Implementers never commit; the controller commits after review. Steps use
> checkbox (`- [ ]`) syntax for tracking.

**Goal:** A working `spindle` Go binary with config, run state, plan parsing,
report parsing, size check, batches, stamping, jobs, the
`next`/`done`/`check` state machine, ports of the legacy review-context
scripts, per-step metrics with run history and a minimal
`spindle bench compare`.

**Spec:** `docs/specs/2026-12-13-spindle-design.md` (§3, §4, §6, §11, §13.1, §14
steps 2 and 2b). Read the spec sections a task names before you start it.

**Architecture:** One Go module. `cmd/spindle` is a thin dispatcher: each
command's logic lives in its owning internal package as
`func <Name>Command() cli.Command`, and `cmd/spindle/cmd_<name>.go` only
registers it. Each `internal/<pkg>` has one job. The decision logic
(`internal/graph`) is a pure function over state and facts; all I/O lives in
`internal/engine`.

**Tech stack:** Go 1.27 (stdlib first). One dependency:
`github.com/BurntSushi/toml` (Go has no TOML parser in stdlib).

**Plan style:** decisions, not code (spec §13.1). Each task states files,
names, signatures, values and behaviour. You write the code and the tests.
Where a behaviour is ported, the legacy script is the oracle.

## Global constraints

Every task's requirements include this section.

- Repo: `/home/stan/Repos/System/spindle` (absolute path; your shell may start
  elsewhere: always `cd` there or use absolute paths). Branch
  `feat/engine-core`.
- Go binary: `/home/stan/.local/go/bin/go`. Start every shell command with
  `export PATH=/home/stan/.local/go/bin:$PATH`.
- Module path: `github.com/stanlrt/spindle`. `go` directive `1.27`.
- **Go load rule (shared VPS, 4 cores, 7.6 GB):** run every `go build`,
  `go test` and `go vet` as
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go <cmd>`.
- Slow commands (builds, test runs, downloads) run in the background.
- Test only your own packages: `go test ./internal/<pkg>/`. Never
  `go test ./...`: other tasks' packages may be half-written in the shared
  tree.
- **Commands:** a command's logic (flag parsing, output, exit codes) lives in
  its owning internal package as `func <Name>Command() cli.Command` and is
  tested there. `cmd/spindle/cmd_<name>.go` contains only
  `func init() { cli.Register(<pkg>.<Name>Command()) }`. The one exception is
  `cmd/spindle/cmd_admit.go`, which contains only
  `func init() { admit.Install() }` (Task 18). Implementers do not
  build or test `./cmd/spindle/` (other tasks add files to it in parallel);
  after each batch the controller runs `go build ./cmd/spindle/` under the Go
  load rule. Exceptions: Task 1 and Task 14 each run alone and build or test
  `./cmd/spindle/`.
- **Workspace paths:** every path under `.spindle/` comes from
  `internal/workspace` (Task 1) or `internal/state` (Task 10). No other
  package spells `.spindle`, `scratch` or `current` as a literal.
- Machine rules (copy of the user's global rules): serialize browser/e2e runs
  with `flock /tmp/spindle-e2e.lock`; cap test workers while iterating; do not
  start watchers, dev servers or gopls that you leave running; check only the
  files you changed while iterating; serialize whole-project checks with a
  lock.
- Processes: long commands run in the background; stop a process only by the
  PID you recorded; never `pkill`, `killall` or pattern kills; stop every
  background shell you started before you report.
- No git writes: no `git add`, `commit`, `stash`, `checkout`, `reset`. Write
  only the files your task lists.
- No new dependencies except `github.com/BurntSushi/toml` (Task 1 adds it).
  Only Task 1 edits `go.mod` / `go.sum`. After batch 2 the controller runs
  `go mod tidy` once (it marks the require direct).
- Every `switch` over an enum type from `internal/model` covers every value
  (the `exhaustive` linter runs in CI).
- Errors: return wrapped errors (`fmt.Errorf("...: %w", err)`); commands print
  one-line errors to stderr and return a non-zero exit code. No panics on
  user input.
- Text: shipped messages name no framework, forge or harness except inside
  harness-specific config keys.
- Tests: table tests; git tests create temp repos with `t.TempDir()` and set
  `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`,
  `GIT_COMMITTER_NAME`, `GIT_COMMITTER_EMAIL` in the test env. Golden files
  live in `testdata/` and update with `-update`.
- Legacy oracle scripts live in
  `/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/scripts/`
  and their tests in
  `/home/stan/Repos/System/superpowers-custom/tests/claude-code/test-sdd-review-context.sh`.
  Read them; do not modify them.

## Out of scope for this plan

Order-of-work-3 notes (templates are out of scope here, recorded so they
are not lost): the plan-reviewer template checks every leaf's `risk` tags
against the decision tests of spec §4.5 (a missing tag, or a tag the task
does not justify, is a plan finding with the corrected list); the
writing-plans skill emits `risk` on every leaf and never writes
`data-migration` (the engine derives it, Task 14). The question template
(`templates/question.md`) matches the `spindle ask` schema (Task 20). The
implementer template says: start browsers and long-lived tools only through
`spindle run --step`; ask the human only through `spindle ask`.

UI checks, CI watching, forge adapters, executors other than the shared tree,
harness detection (`spindle init`), installer, templates and skills (order of
work 3–6), rulings classification (§4.7, needs structured reports from step
3), estimates (time predictions; no ETA is shown, spec §3.9), the run-flag config layer (§6), and the
schema/infra final checks of §3.3 step 5 (configure them as class gates until
then). Harness capabilities that this slice needs (advisor, resume) come from
config keys with safe defaults.

Status and questions, out of scope here (order of work 6, harness layer):
`spindle statusline` and `--wrapped`, the installer writing statusline
settings and storing `[[statusline.wrapped]]`, the prompt-submit hook and
its session records (`status --brief --hook`), push notifications (OS,
webhook, harness push tool, `notify:` lines), the `[status]` and `[notify]`
config tables, native statusline providers for harnesses without a command
statusline, the `status:` fallback line in `next`/`done` output, the
pre-tool hook that calls `spindle check-ask`, `spindle doctor`'s
weaker-enforcement warning, and harness question-UI rendering.

## Resolved readings of the spec

These settle points the spec leaves open. Code follows them.

1. **Leaves declare, parents integrate.** Only leaf tasks declare `files`,
   `produces`, `consumes` and a test command. A parent may declare only an
   integration test. A parent with field lines is a validation error.
2. **Escalation vs fix rounds.** A failed task review or a failed code check
   starts a fix round and increments `Rounds`. Only failed reviews count
   toward escalation: when 2 reviews have failed at the work item's current
   tier, the item moves to the next rung. A round resumes the previous writer
   when `capabilities.resume` is true, the writer ran at the item's current
   tier, its agent handle is known, and the round number is 1 or 2;
   otherwise the round starts fresh. Total rounds cap: 5
   (`thresholds.max_fix_rounds`). Ladder exhausted or cap hit →
   plan-consultant step → `needs-human`. `graph.Apply` (Task 13) is the only
   code that changes item state.
3. **Promotion.** Automatic promotion only for undeclared files touched or a
   diff over `thresholds.max_diff_lines`. `blocked-design` goes to the plan
   consultant, whose result is `replan`, `guidance` or `needs-human`.
   "Fails review twice" is handled by escalation (reading 2).
4. **Size check, quick mode** sends the task to plan mode when any holds:
   files > `max_files` (3); module roots > `max_modules` (1); `produces`
   non-empty; any file in class `schema`; a non-empty `open_questions`; no test
   command; body lines > `max_brief_lines` (150). **Leaf check in plan mode**
   uses the same rules except `produces` and `schema`.
5. **Command results are automatic.** Command steps (code check, parent
   check, gates) run through `spindle run --step <id>`. The engine records the
   result from the job's exit code; nobody calls `done` for them. A stopped or
   lost job records no result; its step is emitted again. Infrastructure exits
   also record no result: exit 125 (admission error) and a signal exit with
   `Stopped` false (128+9 or 128+15, for example the kernel or earlyoom
   killing the job). Their step is emitted again. After 2 infrastructure
   exits on the same step since its last result, the engine emits
   `human/job-<step id>` (statuses `answered`, reason names the job log)
   instead. Exit 127 (command not found) records a `fail` with the log in
   `Inputs`, as any other non-zero exit.
6. **Commits are engine work, for every writer.** Commit steps are auto
   steps. The engine commits exactly the changed paths with
   `git add -A -- <paths>` then `git commit -m <msg> -- <paths>`, after
   checking those paths still match the reviewed tree. Task work and task
   fixes commit through `task-<id>/commit`; a parent fix commits through
   `parent-<id>/commit` after its re-check passes; a final or gate fix wave
   commits through `final/commit-<wave>` after every review it made stale has
   re-run and passed. `finish` requires a clean tree.
7. **Token numbers come from the controller.** The engine cannot see model
   usage. `spindle done --input-tokens N --output-tokens M` carries the split
   the harness reported for that subagent; `--tokens N` carries a total when
   the harness reports only that. Cost = input × input price + output ×
   output price; a total-only record is priced at the input price and flagged
   `cost_estimated`. No built-in prices (no unverified numbers). Missing
   tokens are recorded as unmeasured. Metric field names follow the
   OpenTelemetry GenAI semantic conventions where they apply.
8. **Minimal bench** compares recorded runs; it does not dispatch models.
   Runs are tagged with `spindle start --label`. Full bench is order of work 7.
9. **Plan review re-runs once after `fixed`.** The controller applies the
   reviewer's evidence-backed fixes to the plan file before it runs
   `spindle done plan-review` (spec §4.3). `Done` for `plan-review` with
   status `fixed` re-hashes the plan; when the hash changed it copies the plan
   to `plans/plan-<PlanVersion+1>.md`, updates `PlanHash` and `PlanVersion`,
   commits the plan in commit mode (reading 12), drops the `size-check` and
   `batches` records, and appends a `replan` ledger event with text
   `plan review fixes`. It keeps the `plan-review` record and `PlanReviews`.
   The engine then re-runs the size check and emits the plan review once more.
   The second plan review's `fixed` counts as passing. Only `replanned`
   resets `PlanReviews`; plan drift (reading 11) never does.
10. **Reports carry the result.** Agent reports are markdown with TOML front
    matter (Task 17). `spindle done` reads the step's report; the status
    argument is optional and, when given, must match the front matter. A
    missing or invalid front matter is rejected. Steps with role
    `controller`, and human, control and finish steps, have no report and
    take the status argument. A review's stamp scope is the set of paths its
    findings cite; a review with no findings is scoped to the task's files
    (spec §3.4).
11. **Plan drift is detected.** `RunState.PlanHash` is the hex sha256 of the
    plan file's bytes after every `- [x]` / `- [X]` checkbox mark is
    normalized to `- [ ]` (so ticking a box is not drift). The engine copies
    the plan to `runs/<id>/plans/plan-<n>.md` at start and after each
    replan. When `next` sees a different hash (and the change did not come
    through `done`), it copies the plan again, commits it in commit mode
    (reading 12), logs a `plan-drift` ledger event, and re-runs validation,
    size check and plan review (committed items are kept; `PlanReviews` is
    kept). Records of steps that are running stay running; when one finishes,
    its result is applied only if its task still exists with the same
    declared files, else the result is logged as a `note` and dropped.
12. **Artifacts and names.** Every plan's preamble has a `spindle-run` block
    with `type` (a Conventional Commits type: feat, fix, refactor, perf,
    docs, test, chore) and `slug` (kebab-case, at most 5 words). The branch
    `spindle start` creates is `<type>/<slug>`; engine commit messages start
    with `<type>: `. `[artifacts] mode = "commit" | "local"` (default
    `"commit"`), `dir = "docs/spindle"`, applies to plan-mode runs only.
    Layout: Spec Kit-style per-change folders, date-prefixed:
    `<dir>/<YYYY-MM-DD>-<type>-<slug>/spec.md` and `plan.md`; a collision
    gets `-2`. In commit mode `spindle start` commits the change's
    uncommitted spec and plan as the run's first commit. In local mode the
    folder is `.spindle/artifacts/<YYYY-MM-DD>-<type>-<slug>/` and is never
    committed. Local mode resolves `.spindle/artifacts/` in the **main
    checkout** (like `HistoryDir`), so local artifacts survive worktree
    removal. Quick mode never writes artifacts: `spindle new --quick <type>
    <slug>` prints the path for the one-task plan
    (`<scratch>/quick-<type>-<slug>.md`), and `spindle start --quick` copies
    it to `runs/<id>/plans/plan-1.md` and runs from that copy, never
    committed (finishing puts it in the PR body later, out of scope). In
    commit mode, whenever the engine copies the plan to a new
    `plans/plan-<n>.md` (plan-review `fixed`, `replanned`, drift), it also
    commits the change folder's changed files with `git add -A -- <folder>` /
    `git commit -m "<type>: update plan for <slug>" -- <folder>` plus
    trailers, so the plan never sits in `DirtyPaths`. Task and wave commits
    never include the change folder. Every `git add` / `git commit` the
    engine runs with explicit paths sets `GIT_LITERAL_PATHSPECS=1`.

## Plan file format (parsed by Task 4)

Spindle plans use this format. The writing-plans skill (order of work 3) will
emit it. Prose stays markdown; each task's machine data is one TOML block.

- The preamble (before the first task heading) contains exactly one fenced
  block with info string `spindle-run`, TOML with keys `type` (a
  `model.ChangeType`) and `slug` (`model.ValidSlug`). Both are required.

- Task heading: a line matching `^#{2,5} Task (\d+(?:\.\d+){0,2}): (.+)$`.
  The dotted number is the task ID; its part count is the depth (1–3). The
  parent ID drops the last part and must already be declared above.
- A task's section runs from its heading to the next task heading of any
  depth, or EOF. Headings inside fenced code blocks (```` ``` ```` or `~~~`)
  are ignored.
- Each task section contains exactly one fenced block with info string
  `spindle-task`. Its content is TOML, decoded with
  `github.com/BurntSushi/toml` (no regex parsing of fields). Keys:
  - `id` (string, required): the dotted task ID; must equal the heading's
    number.
  - `files`, `produces`, `consumes` (string arrays): repo-relative paths;
    symbols.
  - `test` (string): the task's scoped test command.
  - `integration_test` (string): parents only.
  - `open_questions` (string array).
  - `risk` (string array, leaves only; F9, F13): tags from the fixed
    vocabulary `concurrency`, `process-control`, `security`,
    `parsing-semantics`, `cross-module-invariant`, `platform-specific`,
    `data-migration` (spec §4.5). They set the writer's start rung (Task 13).
    The engine adds `data-migration` itself for a leaf with a `schema`-class
    file (Task 14); `spindle plan check` warns about a leaf without the key.
  Unknown keys are errors. Every error names `file:line` (for TOML errors,
  the block's first content line plus the decoder's line offset).
  Example:

  ````
  ```spindle-task
  id = "2.1"
  files = ["internal/config/load.go", "internal/config/load_test.go"]
  produces = ["config.Load"]
  consumes = ["model.Role"]
  test = "go test ./internal/config/"
  ```
  ````
- **Siblings own disjoint files.** Tasks with the same parent are siblings;
  top-level tasks are siblings of each other. No two siblings declare the
  same file.
- Bold field lines (`**Files:**`, `**Produces:**`, `**Consumes:**`,
  `**Test:**`) are not part of the spindle format. This engine-core plan
  still uses them because legacy tooling executes it; it follows the sibling
  rule all the same.

## Run state layout (owned by Task 10; root helpers in Task 1)

```
.spindle/                   (in the current worktree)
  .gitignore            contains "*" (self-ignoring)
  current               the active run id, one line
  status.json           status snapshot, rewritten at the end of each pass (Task 19, Task 14)
  scratch/              review packages, briefs, temp indexes and jobs made outside a run
    questions.jsonl     questions asked outside a run (Task 14 `spindle ask`)
  runs/<run-id>/
    state.json          RunState (below), written atomically
    state.lock          kernel lock for each state write (Task 10)
    engine.lock         kernel lock held for a whole start/next/done pass (Task 14)
    ledger.jsonl        append-only events: {time, kind, step, task, text}
    plans/plan-<n>.md   copy of the plan at start (n=1) and after each replan or drift
    briefs/<step>.md    input files written for agent steps
    reports/<step>.md   reports agents write (TOML front matter, Task 17)
    packages/<step>.md  review packages
    questions/<id>.toml copy of each question recorded by `spindle ask`
    answers/<step>.md   answer files given to `spindle done human/<id> answered`
    jobs/<job-id>.json  job records (written by the supervisor)
    jobs/<job-id>.log   job stdout+stderr

<main checkout>/.spindle/history/   (survives worktree removal; workspace.HistoryDir)
  metrics.jsonl         one JSON object per finished step, all runs (Task 15)
  runs/<run-id>.json    compact run summary written at finish (Task 15)
  costs.jsonl           one JSON object per measured job (Task 18)
<main checkout>/.spindle/artifacts/<date>-<type>-<slug>/   ([artifacts] mode = "local")

<host-wide running dir>   (Task 18; the only state shared across repos)
  unix: /tmp/spindle-<uid>/running/   windows: %LOCALAPPDATA%\spindle\running\
  .lock                 kernel lock held while one job is admitted
  <supervisor pid>-<job id>   one JSON file per admitted, still-running job
```

The main checkout is the parent directory of
`git rev-parse --path-format=absolute --git-common-dir` (non-bare repos; a
bare repo is an error).

Run id: `YYYYMMDD-HHMMSS-<slug>` (UTC; the plan's `spindle-run` slug). Step ids replace `/` with `__`
in file names. A re-emitted step (attempt 2 and later) gets `__a<n>` before
the extension of its brief and report files.

## Step ids

`size-check`, `plan-review`, `batches`, `task-<id>/implement`,
`task-<id>/code-check`, `task-<id>/review`, `task-<id>/fix-<round>`,
`task-<id>/consultant`, `task-<id>/replan`, `task-<id>/commit`,
`parent-<id>/check`, `parent-<id>/fix-<n>`, `parent-<id>/commit`,
`final/review`, `final/refactor`, `final/fix-<wave>`, `final/commit-<wave>`,
`gate/<name>`, `job-<job-id>/stop`, `job-<job-id>/chase`,
`chase/<step id>`, `human/<topic>` (including `human/job-<step id>`),
`finish`.

## Batches

| Batch | Tasks |
|---|---|
| 1 | 1 |
| 2 | 2, 3, 4, 7, 10, 11, 12, 17 |
| 3 | 5, 6, 8, 15 |
| 4a | follow-ups F1–F11 (section "Follow-up fixes to committed tasks"); then Task 11 open round (needs F1); 9, 16. Same-package items run in order: F4 then F9 (`plan`), F3 then F10 (`config`), F7 then F11 (`metrics`); F9 and F10 also need F5 |
| 4 | 13, 18 |
| 4b | F13, F14, F15, F19, 20 (committed); F16a (`jobs`, `config`, `go.mod`) |
| 4b2 | F18 (`graph`, `batches`; after F14), F16b (`jobs`, after F16a) |
| 4b3 | F16c (`jobs`, `config`, after F16b and F13), then F17 (`admit`, after F16c) |
| 4c | 19 |
| 5 | 14 |

Tasks 13 and 18 start only after every 4a item is committed: they consume
F1 (`flock`), F2 (literal pathspecs), F3 (config keys), F4 (`plan.Problem`,
clean paths), F5 (`model.Step.Workers`, `model.RiskTag`), F9 (`Task.Risk`),
F10 (`[escalation.start]`), F11 (`Entry.Risk`) and the Task 11 open round
(`SetQueueReason`, `ChildStarted`).

Batch 4b starts after Tasks 13 and 18 commit (both are committed, as are
F12, F13 and F15). F14 consumes F15 (`StepRecord.Blocks`, `Reason`); F18
changes the same package as F14, so it follows it; F16a, F16b and F16c
change `jobs` in that order, and F16c also needs F13's config key; F17
consumes F16c (`Job.MemoryMaxKB`, `Job.ScopeMode`). Task 20 consumes only
`model.ValidSlug`. Task 19 consumes F14 and F15. Task 14 consumes Tasks 19
and 20, F14, F16a–F16c, F18 and F19.

No batch has two tasks writing the same internal package. Compile overlap
remains: `graph` imports `jobs` and `config`, and `batches` imports
`config`, so F18 compiles the packages F16a and F16b edit. The changes are
additive (`graph` calls no function F16a or F16b changes), but in one
shared tree F18's tests fail while their files are mid-edit: run F18 apart
from F16a and F16b in separate worktrees, or re-run F18's tests after each
of them reports. Several tasks add
one-line files to `cmd/spindle`, which no implementer compiles. Run at most 3
implementers at once (machine load).

---

### Task 1: Module skeleton, CLI registry, shared types, git, glob and workspace helpers

**Files:**
- Create: `go.mod`
- Create: `go.sum`
- Create: `cmd/spindle/main.go`
- Create: `cmd/spindle/cmd_snapshot.go`
- Create: `internal/cli/cli.go`
- Create: `internal/cli/cli_test.go`
- Create: `internal/model/model.go`
- Create: `internal/model/model_test.go`
- Create: `internal/gitx/gitx.go`
- Create: `internal/gitx/snapshot.go`
- Create: `internal/gitx/gitx_test.go`
- Create: `internal/glob/glob.go`
- Create: `internal/glob/glob_test.go`
- Create: `internal/workspace/workspace.go`
- Create: `internal/workspace/workspace_test.go`
- Create: `scripts/check.sh`
- Create: `.github/workflows/ci.yml`

**Test:** `go test ./internal/cli/ ./internal/model/ ./internal/gitx/ ./internal/glob/ ./internal/workspace/`

**Produces:** `cli.Register`, `cli.Command`, `cli.Main`, `model.Role`,
`model.Price`, `model.ChangeType`, `model.ValidSlug`,
`model.StepKind`, `model.Status`, `model.TaskID`, `model.Step`, `gitx.Repo`,
`gitx.Open`, `(*gitx.Repo).Run`, `(*gitx.Repo).Git`, `(*gitx.Repo).Snapshot`,
`(*gitx.Repo).HeadTree`, `(*gitx.Repo).CurrentBranch`,
`(*gitx.Repo).DiffNames`, `(*gitx.Repo).DiffQuiet`,
`(*gitx.Repo).DiffNumstatLines`, `gitx.SnapshotCommand`, `glob.Match`,
`glob.ToPathspec`, `workspace.Ensure`, `workspace.Scratch`,
`workspace.CurrentRunDir`, `workspace.HistoryPath`, `workspace.HistoryDir`,
`workspace.Artifacts`, `workspace.ArtifactDir` (as built; F2 and F8 below
change `glob`, `gitx` and `ArtifactDir`)

**Consumes:** none

Decisions:

- `go.mod`: module `github.com/stanlrt/spindle`, `go 1.27`, and a require of
  `github.com/BurntSushi/toml` (latest v1), added with
  `go get github.com/BurntSushi/toml@<version>` so `go.sum` holds its
  checksums. Do not run `go mod tidy` (nothing imports the module yet; tidy
  would drop it). Run the download in the background.
- `internal/cli`:
  - `type Command struct { Name, Summary string; Hidden bool; Run func(ctx context.Context, args []string, stdout, stderr io.Writer) int }`
  - `func Register(c Command)` (panics on a duplicate name: programmer error,
    at init time only), `func Lookup(name string) (Command, bool)`,
    `func Usage(w io.Writer)` (sorted, hidden commands omitted),
    `func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int`:
    no args or `help` → usage, exit 0; unknown → usage on stderr, exit 2.
  - `main.go` calls `os.Exit(cli.Main(ctx, os.Args[1:], os.Stdout, os.Stderr))`
    with `ctx` cancelled on SIGINT/SIGTERM.
  - Every later command adds its own `cmd/spindle/cmd_<name>.go` (see Global
    constraints: one `init()` calling `cli.Register`). No task edits
    `main.go` after this one.
- `internal/model` (shared enums; string types with exported constants and a
  `Valid() bool` method on each):
  - `TaskID string`.
  - `Role`: `implementer`, `fixer`, `plan_reviewer`, `task_reviewer`,
    `final_reviewer`, `refactor_reviewer`, `ui_text`, `ui_vision`,
    `plan_consultant`, `controller`.
  - `StepKind`: `auto` (engine runs it inside `next`), `agent` (controller
    dispatches a subagent, or does the work itself when the role is
    `controller`), `command` (controller runs via `spindle run`), `human`
    (ask the human), `control` (stop/chase a job or a late agent), `finish`.
  - `Status` (results reported to `done`): `done`, `done-with-concerns`,
    `blocked-context`, `blocked-reasoning`, `blocked-design`,
    `needs-context` (writers); `pass`, `pass-minor`, `fail` (reviewers and
    commands); `fixed`, `needs-human` (plan review); `replan`, `guidance`
    (consultant); `replanned` (replan step); `answered` (human, chase);
    `stopped` (control); `merged`, `abandoned` (finish).
  - `Price{ Input, Output float64 }` (USD per million tokens; TOML keys
    `input`, `output`), shared by config and metrics.
  - `ChangeType`: the Conventional Commits types `feat`, `fix`, `refactor`,
    `perf`, `docs`, `test`, `chore`. `ValidSlug(s string) bool`: kebab-case
    (`^[a-z0-9]+(-[a-z0-9]+){0,4}$`, so at most 5 words).
  - `Step` (one fully specified ready step, the unit `next` prints):
    `ID string; Kind StepKind; Role Role; Task TaskID; Model, Effort string;
    Advisor bool; Resume string; Template string; Brief, Report string;
    Run string; Deadline time.Time; Statuses []Status; Reason string`.
    JSON tags are snake_case; empty fields are omitted.
- `internal/glob` (imports nothing internal). As built, after the
  controller's rulings:
  - `Match(pattern, path string) bool`: slash-separated, repo-relative,
    anchored at the repo root, selecting the same paths git selects for
    `ToPathspec(pattern)`. The empty pattern matches every path (whole tree).
    A pattern without any of `*?[\` names a path and everything under it
    (`sub` matches `sub` and `sub/b.md`; a trailing `/` is trimmed).
    Otherwise `**` as a whole segment matches zero or more segments, except a
    trailing `**`, which needs at least one segment (`docs/**` matches
    `docs/x`, not `docs`); `*` and `?` match within one segment
    (`path.Match` per segment); wildcard patterns do not match below a
    directory (`a*` does not match `ab/c`).
  - `ToPathspec(pattern string) string`: always `":(glob)" + pattern`,
    literal names and the empty pattern included.
  - Tests: each rule above, and `TestPathspecMatchesGit`, which checks
    `git ls-files -- ToPathspec(p)` against `Match` on a fixture repo.
  - Patterns come from config (classes, overrides, gates). File paths
    (declared files, `DiffNames` output, finding paths) are not patterns:
    F2 adds `LiteralPathspec` for them.
- `internal/workspace` (imports only `model`; the single source of
  `.spindle` paths, like legacy `sdd-workspace`):
  - Constants `Dir = ".spindle"`, `CurrentFile = "current"`.
  - `Ensure(root string) (string, error)`: creates `<root>/.spindle/` and
    writes its `.gitignore` (`*\n`) every call; returns the absolute dir.
  - `Scratch(root string) (string, error)`: `Ensure`, then creates and
    returns `.spindle/scratch/`.
  - `CurrentRunDir(root string) (dir string, ok bool, err error)`: reads
    `.spindle/current`; `ok` is false when the file is missing; returns
    `.spindle/runs/<id>/`. Empty content, `.`, `..` or an id with a path
    separator is an error.
  - `HistoryPath(root string) (string, error)` (added by Task 15): runs
    `git -C <root> rev-parse --path-format=absolute --git-common-dir`
    itself (`os/exec`; this package does not import gitx), takes the
    parent directory as the main checkout, and returns
    `<main>/.spindle/history/`. It creates nothing. A bare repository
    (`git rev-parse --is-bare-repository` true) is an error. Readers use it.
  - `HistoryDir(root string) (string, error)`: `HistoryPath`, then `Ensure`
    on the main checkout and `MkdirAll` of the history dir. Writers use it.
  - `type Artifacts struct { Mode, Dir string }` (`Mode` is `commit` or
    `local`; config embeds this type, Task 2).
    `ArtifactDir(root string, a Artifacts, day time.Time, typ
    model.ChangeType, slug string) (string, error)`: the base is
    `<root>/<a.Dir>` in commit mode, `<root>/.spindle/artifacts` in local
    mode; the name is `<YYYY-MM-DD>-<type>-<slug>` (`day` in UTC). When that
    directory already exists, the suffix `-2`, `-3`, … is added (first free).
    The directory is created and returned. An invalid type or slug is an
    error. No sequence numbers (parallel branches would pick the same one).
    Used for plan-mode runs only; quick mode never writes here.
  - Tests also cover `HistoryDir` from a linked worktree (resolves to the
    main checkout) and `ArtifactDir` naming (fresh name; existing name →
    `-2`, then `-3`; local mode path; invalid type; slug with 6 words).
- `internal/gitx` (imports `glob`, `workspace`, `cli`):
  - `type Repo struct { Root string }`; `func Open(dir string) (*Repo, error)`
    via `git rev-parse --show-toplevel`.
  - `func (r *Repo) Run(ctx context.Context, env []string, args ...string) ([]byte, error)`:
    runs git in `Root` with `env` appended to the process env, returns raw
    stdout (untrimmed), wraps stderr, collapsed to one line, into the error;
    no args is an error.
  - `func (r *Repo) Git(ctx context.Context, args ...string) (string, error)`:
    `Run` with no env, stdout trimmed.
  - Helpers: `HeadTree`, `CurrentBranch` (empty when detached),
    `DiffNames(ctx, a, b string, paths ...string) ([]string, error)`,
    `DiffQuiet(ctx, a, b string, paths ...string) (bool, error)` (true when
    equal), `DiffNumstatLines(ctx, a, b string, paths ...string) (int, error)`:
    the sum of added plus deleted lines over every `--numstat --no-renames`
    row; binary rows (`-`) add 0; a malformed row is an error.
    Each path is passed to git through `glob.ToPathspec` (F2: a path that
    already starts with `:(` passes unchanged).
  - `Snapshot(ctx) (string, error)`: port of legacy `snapshot`. Temp index
    file in `workspace.Scratch`, unique per process, seeded by copying the
    real index when it exists (so modes survive `core.fileMode=false`), then
    `git add -A` with `GIT_INDEX_FILE` set (via `Run`), then
    `git write-tree`; the temp index is removed. The real index is never
    touched. Because the workspace self-ignores, the snapshot never
    contains `.spindle/`.
  - `SnapshotCommand() cli.Command`: `spindle snapshot` prints the tree SHA.
  - Test cases: snapshot of clean tree equals `HEAD^{tree}`; an untracked new
    file appears in the snapshot; the real index is byte-identical before and
    after; `.spindle/` content never appears; a deleted tracked file is
    absent; under `core.fileMode=false` an executable file keeps mode
    `100755` and `git diff HEAD^{tree} <snapshot>` shows no `old mode` line
    (legacy `test_snapshot_filemode`).
- `cmd_snapshot.go`: registers `gitx.SnapshotCommand()`.
- `scripts/check.sh`: whole-project gate for the controller (not for
  implementers): `gofmt -l` must print nothing, then `go vet ./...`,
  `go test ./...`, then
  `go run github.com/nishanths/exhaustive/cmd/exhaustive@<tag> ./...` with
  `<tag>` pinned to the latest release at implementation time and written
  into the script; every go command wrapped in the Go load rule.
- `ci.yml`: on push and pull_request; ubuntu-latest; setup-go with
  `go-version-file: go.mod`; runs `bash scripts/check.sh` (flock exists on
  ubuntu runners).

- [ ] Write tests for `cli` (usage, unknown command, dispatch, hidden), `glob`, `workspace` and `gitx` (cases above); run them; see them fail.
- [ ] Implement; run the task's test command until it passes.
- [ ] `go build ./cmd/spindle/` and run `./spindle snapshot` inside the repo; delete the built binary.
- [ ] Write your report.

### Task 2: Config: schema, defaults, layering, `spindle models`

Spec: §6, §3.7, §3.8, §4.1, §4.5.

**Files:**
- Create: `internal/config/config.go`
- Create: `internal/config/defaults.toml`
- Create: `internal/config/load.go`
- Create: `internal/config/models.go`
- Create: `internal/config/config_test.go`
- Create: `internal/config/testdata/*`
- Create: `cmd/spindle/cmd_models.go`

**Test:** `go test ./internal/config/`

**Produces:** `config.Config`, `config.Load`, `config.Source`,
`config.Thresholds`, `config.Gate`, `config.ModelChoice`,
`(*config.Config).ModelFor`, `(*config.Config).Ladder`,
`config.ModelsCommand`

**Consumes:** `model.Role`, `model.Price`, `glob.Match`,
`workspace.Artifacts`, `cli.Command`

Decisions:

- `github.com/BurntSushi/toml` is already in `go.mod` (Task 1). Do not edit
  `go.mod` or `go.sum`.
- `defaults.toml` is embedded (`//go:embed`) and is the first layer. Its
  content:
  - `harness = "claude-code"`
  - `[capabilities]` `advisor = false`, `resume = false`,
    `nested_search = false` (safe until `spindle init` confirms them).
  - `[models.claude-code]`, `[models.codex]`, `[models.agy]`: exactly the
    spec §6 table. Codex: implementer and fixer `gpt-6.1-terra` effort
    `high`; all reviewers, `plan_consultant`, `ui_vision` `gpt-6.2-sol`
    effort `max`; `ui_text` `gpt-6.1-terra` effort `medium`. agy: writers
    and `ui_text` `flash`; the rest `pro`. Codex and agy writers have
    `escalate_to = []` until model lists are validated by init.
  - `[thresholds]` `max_files = 3`, `max_modules = 1`,
    `max_brief_lines = 150`, `max_diff_lines = 300`, `max_depth = 3`,
    `max_children = 7`, `max_leaves = 40`, `max_fix_rounds = 5`,
    `max_fix_waves = 3`, `max_context_rounds = 2`.
  - `[deadlines]` `agent_minutes = 30`, `job_minutes = 20`.
  - `[modules]` `markers = ["go.mod", "package.json", "Cargo.toml", "pyproject.toml", "pom.xml", "build.gradle", "build.gradle.kts", "*.csproj", "mix.exs", "Gemfile"]`.
  - `[classes]` `docs = ["docs/**", "**/*.md"]`; other classes
    (`ui`, `backend`, `schema`, `infra`, `tests`) empty lists.
  - `[gates]` empty; `[review]` `context_cap = 400`; `[commit]`
    `trailers = []`; `[prices]` empty; `[artifacts]` `mode = "commit"`,
    `dir = "docs/spindle"`.
- Types (`config.go`): `Config{ Harness string; Capabilities Capabilities;
  Models map[string]map[string]ModelChoice; Overrides []Override;
  Thresholds Thresholds; Deadlines Deadlines; Modules Modules;
  Classes map[string][]string; Gates map[string][]Gate; Review Review;
  Commit Commit; Prices map[string]model.Price; Artifacts
  workspace.Artifacts }`. Go field names follow the
  TOML keys in CamelCase: `Thresholds{ MaxFiles, MaxModules, MaxBriefLines,
  MaxDiffLines, MaxDepth, MaxChildren, MaxLeaves, MaxFixRounds, MaxFixWaves,
  MaxContextRounds int }`, `Deadlines{ AgentMinutes, JobMinutes int }`,
  `Capabilities{ Advisor, Resume, NestedSearch bool }`,
  `Modules{ Markers []string }`, `Review{ ContextCap int }`,
  `Commit{ Trailers []string }`.
  `ModelChoice{ Model, Effort string; EscalateTo []string }` decodes from
  either a bare string (`"opus"`) or an inline table (implement
  `toml.Unmarshaler` / `UnmarshalTOML`). `Override{ Paths []string; Roles
  map[string]ModelChoice }` from `[[models.override]]` where every key other
  than `paths` is a role. `Gate{ Name, Cmd string }`; `[gates]` keys are
  class names plus `always`. `Prices` are USD per million tokens, keyed by
  model name, each an inline table `{ input = 3.0, output = 15.0 }`
  (`model.Price`). `[artifacts]` layers like every other key, so a repo file
  overrides the user file; `mode` must be `commit` or `local`.
- `Load(repoRoot string) (*Config, []Source, error)`. Layers, last wins:
  embedded defaults → `$XDG_CONFIG_HOME/spindle/config.toml` (fallback
  `~/.config/spindle/config.toml`) → `<repo>/spindle.toml` →
  `<repo>/.spindle/spindle.toml`. Missing files are skipped.
  Decoding requirements (the mechanism within them is yours):
  - Each layer is read separately into a per-layer struct whose `models`
    field is `map[string]toml.Primitive`, so the `override` key and the
    harness tables decode apart (`md.PrimitiveDecode`): `override` into
    `[]Override`, each harness key into `map[string]ModelChoice`.
  - Any key that `md.Undecoded()` still reports after every primitive is
    decoded is an error `<file>: unknown key <key>`.
  - Layers merge in Go, in order, on the decoded structs: map entries merge
    key by key (a user layer that sets one role keeps the other default
    roles); scalars, lists and the override list replace; a thresholds,
    deadlines, capabilities or review field replaces only when that layer
    set it (`md.IsDefined`).
  - `Source{ Role, Harness, Layer string }` records the last layer that set
    `models.<harness>.<role>`, for `spindle models`.
- `ModelFor(role model.Role, paths []string) ModelChoice`: from
  `Models[Harness][role]`; then the last override whose `Paths` globs match
  any of `paths` (`glob.Match`) and that names `role`. Override fields merge
  field by field: an override that sets only `model` keeps the base
  `effort` and `escalate_to`.
- `Ladder(role model.Role, paths []string) []string`: `[ModelFor(...).Model]
  + EscalateTo`, with `advisor` removed when `Capabilities.Advisor` is false.
- Validation in `Load`: a role name outside `model.Role` values is an error;
  thresholds must be positive; each gate needs a name and a command; gate
  names unique.
- `ModelsCommand()`: `spindle models [--json]`: one line per role: role,
  model, effort, ladder, source layer. `cmd_models.go` registers it.

- [ ] Write table tests: defaults load; string vs table model; layering order; a user-layer role keeps the other default roles; unknown key error names its file; an inline-table model choice is not an unknown key; override by path; an override that sets only `model` keeps `escalate_to`; ladder with and without advisor; invalid role; a repo-layer `[artifacts] mode = "local"` overrides the user layer; invalid artifacts mode; prices as `{input, output}` tables; `models` output golden.
- [ ] Run; see them fail. Implement. Run until pass.
- [ ] Write your report.

### Task 3: Path classes

Spec: §3.7.

**Files:**
- Create: `internal/pathclass/pathclass.go`
- Create: `internal/pathclass/pathclass_test.go`

**Test:** `go test ./internal/pathclass/`

**Produces:** `pathclass.Classify`, `pathclass.CodeChanged`,
`pathclass.ModuleRoots`

**Consumes:** `glob.Match`

Decisions:

- Glob matching is `glob.Match` (Task 1); this package adds no matcher.
- `Classify(classes map[string][]string, paths []string) map[string][]string`:
  class → matching paths, a path may be in several classes; classes with no
  match are absent. Also return a path in pseudo-class `unclassified` when it
  matched nothing. Output lists sorted.
- `CodeChanged(classified map[string][]string) bool`: true when any path is
  outside class `docs`.
- `ModuleRoots(root string, markers []string, paths []string) []string`: for
  each path, the nearest ancestor directory (path's own dir upward, the repo
  root included) containing a file matching a marker (markers may be
  globs, matched against base names with `path.Match`); no marker found →
  the first path segment (or `.` for root files). Returns sorted unique
  roots, with the repo root as `.`. Paths need not exist (walk up from the
  nearest existing ancestor).

- [ ] Table tests for Classify, CodeChanged, ModuleRoots (temp dirs with markers, a marker in the repo root, missing paths, root files).
- [ ] Run; fail; implement; pass.
- [ ] Write your report.

### Task 4: Plan parser and tree validation

Spec: §4.2 and the "Plan file format" section above.

**Files:**
- Create: `internal/plan/plan.go`
- Create: `internal/plan/parse.go`
- Create: `internal/plan/validate.go`
- Create: `internal/plan/plan_test.go`
- Create: `internal/plan/testdata/*.md`

**Test:** `go test ./internal/plan/`

**Produces:** `plan.Plan`, `plan.Task`, `plan.Parse`, `plan.ParseFile`,
`(*plan.Plan).Leaves`, `(*plan.Plan).Validate`, `plan.Limits`,
`plan.VagueSymbol`

**Consumes:** `model.TaskID`, `model.ChangeType`, `model.ValidSlug` (and
the toml module from Task 1)

Decisions:

- `Task{ ID model.TaskID; Title string; Depth int; Parent model.TaskID;
  Children []model.TaskID; Files, Produces, Consumes []string; Test,
  IntegrationTest string; OpenQuestions []string; Section string;
  SectionLines int; HeadingLine int; BlockLine int }`. `Section` is the raw
  text of the task's own section (heading included, children excluded,
  the `spindle-task` block included). `BlockLine` is the line of the block's
  opening fence.
- `Plan{ Path string; Preamble string; Type model.ChangeType; Slug string;
  Tasks map[model.TaskID]*Task; Order []model.TaskID }` (document order).
  `Type` and `Slug` come from the preamble's `spindle-run` block.
- `Parse(name string, src []byte) (*Plan, error)` and
  `ParseFile(path string) (*Plan, error)`. The parser scans lines only to
  find task headings and fences (fence-aware: a heading inside any other
  fence is ignored); it decodes each `spindle-task` block with
  `toml.Decode` into a struct with keys `id`, `files`, `produces`,
  `consumes`, `test`, `integration_test`, `open_questions`. Parse errors
  carry `name:line`. Errors: no `spindle-run` block in the preamble, or two;
  a `spindle-run` block after the first task heading; `type` not a
  `model.ChangeType` (message lists the allowed types); `slug` failing
  `model.ValidSlug`; duplicate ID; parent not declared above;
  depth > 3; a task section with no `spindle-task` block, or with two; a
  block outside any task section; a block `id` that differs from the
  heading number; missing `id`; a TOML syntax or type error (line = block's
  first content line + the decoder's line − 1); an unknown key
  (`md.Undecoded()`, naming the key); an empty string in `files`,
  `produces` or `consumes`.
- `Leaves() []model.TaskID` in document order.
- `Limits{ MaxDepth, MaxChildren, MaxLeaves int }` (plain ints so the
  package does not import config).
- `Validate(l Limits) []error` returns every problem, each naming task IDs:
  depth over limit; a node with more than `MaxChildren` children; leaf count
  over `MaxLeaves`; a parent declaring files/produces/consumes/test
  (reading 1); a symbol produced by two leaves (name both); two siblings
  declaring the same file (top-level tasks are siblings; name both tasks and
  the file); a cycle in the leaf graph (edge: consumer → the leaf producing
  the symbol; name the cycle); a vague symbol in produces or consumes. A
  consumed symbol no leaf produces is external (existing code): not an
  error, no edge.
- `VagueSymbol(s string) bool`: port of legacy `is_vague` in
  `plan-batches`: remove `-` and `_`, split on whitespace; true when no word
  is real. A word is real when its lowercase form is not in the legacy
  `VAGUE` set (copy it verbatim) and it has 2 or more characters.
- Fixtures (all in the spindle format): a valid 3-level plan; a quick
  one-task plan; one fixture per parse error and per validation error
  (including a missing `spindle-run` block, an invalid type, a 6-word slug,
  two top-level tasks sharing a file, a block id that differs
  from its heading, a TOML syntax error whose reported line is checked, an
  unknown key); a plan whose prose contains a heading and a
  `spindle-task`-looking example inside a ```` ```markdown ```` fence
  (ignored); a plan whose prose has bold `**Files:**` lines (ignored: not
  part of the format).
- `VagueSymbol` tests: `related theme`, `a`, `same-area` are vague;
  `RouteTable enum`, `cli.Register` are not.

- [ ] Table tests over fixtures; run; fail; implement; pass.
- [ ] Write your report.

### Task 5: Size check and promotion rules

Spec: §4.1; resolved readings 3 and 4.

**Files:**
- Create: `internal/sizecheck/sizecheck.go`
- Create: `internal/sizecheck/sizecheck_test.go`

**Test:** `go test ./internal/sizecheck/`

**Produces:** `sizecheck.Quick`, `sizecheck.Leaf`, `sizecheck.Promote`,
`sizecheck.Facts`, `sizecheck.Verdict`

**Consumes:** `plan.Task`, `config.Config`, `config.Thresholds`,
`pathclass.Classify`, `pathclass.ModuleRoots`

Decisions:

- `Verdict{ OK bool; Reasons []string }`; reasons are short fixed phrases
  with numbers, e.g. `files 5 > 3`, `module roots 2 > 1 (cmd, internal)`,
  `produces declared`, `schema files: db/0001.sql`, `open question`,
  `no test command`, `brief 210 lines > 150`.
- `Quick(root string, t *plan.Task, cfg *config.Config) Verdict` applies
  reading 4 (quick rules), using `cfg.Thresholds`, `cfg.Classes` and
  `cfg.Modules.Markers`. `Leaf(root string, t *plan.Task, cfg
  *config.Config) Verdict` applies the leaf rules.
- `Facts{ ChangedFiles []string; Declared []string; OtherDeclared []string;
  DiffLines int }`. `Promote(f Facts, th config.Thresholds) Verdict`:
  `OK=false` when a changed file is in neither `Declared` nor
  `OtherDeclared` (reason lists the files) or `DiffLines > MaxDiffLines`.
- All rules are pure except `ModuleRoots`, which reads the file system.

- [ ] Table tests: each rule alone, several at once, boundary values (= threshold passes), promotion cases.
- [ ] Run; fail; implement; pass.
- [ ] Write your report.

### Task 6: Batches (port of plan-batches)

Spec: §3.3 step 3.

**Files:**
- Create: `internal/batches/batches.go`
- Create: `internal/batches/batches_test.go`
- Create: `internal/batches/testdata/*`
- Create: `cmd/spindle/cmd_batches.go`

**Test:** `go test ./internal/batches/`

**Produces:** `batches.Compute`, `batches.Result`, `batches.BatchesCommand`

**Consumes:** `plan.Plan`, `plan.ParseFile`, `(*plan.Plan).Leaves`,
`(*plan.Plan).Validate`, `plan.Limits`, `config.Load`, `cli.Command`

Decisions:

- Port the layering and file-collision split of legacy `plan-batches`
  exactly, with one change: edges come from the plan (a leaf consuming a
  symbol depends on the leaf producing it), not from a deps file.
- `Result{ Batches [][]model.TaskID; Splits []string }`; `Splits` holds the
  legacy split-reason lines.
- `Compute(p *plan.Plan) (Result, error)`: calls nothing that validates; the
  caller validates first. A cycle still returns an error (defensive).
- Oracle: write 6+ legacy `deps.txt` fixtures (independent tasks, a chain, a
  diamond, a file collision inside one layer, a collision across layers, a
  mixed case) and the equivalent plan `.md` fixtures in the spindle format
  (`spindle-run` and `spindle-task` blocks). File collisions are
  only legal between non-siblings, so the collision fixtures use a 2-level
  plan whose colliding leaves have different parents. Run the legacy script
  (`python3 <legacy>/plan-batches <deps.txt>`) once per fixture, in the
  background, and commit its stdout as `testdata/<name>.legacy.txt`. The Go
  test asserts the same batches and split reasons. Note in the test file how
  the goldens were made.
- `BatchesCommand()`: `spindle batches <plan.md> [--json]` prints batches,
  one per line (`batch 1: 1.1 1.2`), then split reasons; validation errors
  (limits from `config.Load` thresholds) exit 3. `cmd_batches.go` registers
  it.

- [ ] Make fixtures and legacy goldens; write tests; fail; implement; pass.
- [ ] Write your report.

### Task 7: Instruction files (port)

Spec: §4.8.

**Files:**
- Create: `internal/review/instructions.go`
- Create: `internal/review/instructions_test.go`
- Create: `internal/review/testdata/instructions/*`
- Create: `cmd/spindle/cmd_instruction_files.go`

**Test:** `go test ./internal/review/`

**Produces:** `review.File`, `review.InstructionFiles`,
`review.RenderInstructions`, `review.InstructionFilesCommand`

**Consumes:** `gitx.Repo`, `gitx.Open`, `(*gitx.Repo).Run`, `cli.Command`

Decisions:

- Port legacy `instruction-files` behaviour exactly (read its header and
  code): which files govern a path (repo root and each directory down to the
  path's directory; names `AGENTS.md` and `CLAUDE.md`), ordering (by depth,
  then byte order of the path, unique), byte-identical dedupe heading,
  line-numbered content (`%6d  %s`), section heading
  `## Instruction files (binding)` and its two intro lines, empty output when
  none, `./`-prefixed paths, nonexistent paths still get existing
  ancestors, `--tree TREEISH` reads from a git tree instead of the working
  tree (symlink entries followed up to 10 hops), the working-tree symlink
  escape guard (physical directory resolution).
- `InstructionFiles(ctx, r *gitx.Repo, tree string, paths []string)
  ([]File, error)` where `File{ Path string; Content []byte; DuplicateOf
  string; Outside bool; LinkTarget string }`; `tree == ""` means working
  tree. `Outside` renders `### <path> — symlink outside the repository (not
  read)`; a non-empty `LinkTarget` with no `Content` renders
  `### <path> — symlink to <LinkTarget>`. Blob bytes come from `r.Run`
  (untrimmed). `RenderInstructions(files []File) string` gives the exact
  legacy text.
- Port every `instruction-files` case from `test-sdd-review-context.sh` to Go
  tests; compare output text to the legacy script's output on the same
  fixture repo (run legacy in the test only to make goldens; commit
  goldens under `testdata/instructions/`).
- `InstructionFilesCommand()`: `spindle instruction-files [--tree T] [--]
  PATH...`, same output and exit codes (2 for usage, bad TREEISH, outside a
  git repo). `cmd_instruction_files.go` registers it.

- [ ] Port the cases; fail; implement; pass.
- [ ] Write your report.

### Task 8: Review package (port)

Spec: §4.8, §3.4.

**Files:**
- Create: `internal/review/package.go`
- Create: `internal/review/package_test.go`
- Create: `internal/review/testdata/package/*`
- Create: `cmd/spindle/cmd_review_package.go`

**Test:** `go test ./internal/review/`

**Produces:** `review.BuildPackage`, `review.PackageOptions`,
`review.ReviewPackageCommand`

**Consumes:** `review.InstructionFiles`, `review.RenderInstructions`,
`gitx.Repo`, `gitx.Open`, `(*gitx.Repo).Run`, `config.Load`,
`workspace.Scratch`, `cli.Command`

Decisions:

- Port legacy `review-package` exactly: header lines, stat summary,
  instruction files read from the HEAD tree argument, per-file
  `git diff --function-context -U10` with the per-file cap fallback to
  `-U10` and the `# context capped:` marker and header line, name pairing
  for renames, copies and typechanges (a typechange lists its name twice),
  newline in a path shown as `\n`, path scoping after `--`. Every diff call
  uses `git -c diff.relative=false diff --no-color --no-ext-diff
  --submodule=short` (this is how legacy stays working on git < 2.28) and,
  for patches, `--src-prefix=a/ --dst-prefix=b/`. Diff text and the
  `--name-status -z` list come from `r.Run` (raw bytes).
- `PackageOptions{ Base, Head string; Paths []string; Cap int }`;
  `BuildPackage(ctx, r *gitx.Repo, o PackageOptions) (string, error)` returns
  the package text and uses `o.Cap` as given (must be > 0). The command
  resolves the cap: `SPINDLE_CONTEXT_CAP` env, else
  `config.Review.ContextCap`; a value of 0 or a non-number exits 2.
- Output file: `<run>/packages/<step>.md` when a run is active is the
  engine's job. The command writes
  `<scratch>/review-<base7>..<head7>[-<crc32 of the pathspecs joined by \n,
  8 hex>].md` (scratch = `workspace.Scratch`; suffix only when pathspecs are
  given) and prints `wrote <path>: N file(s) changed, B bytes`, or with
  `--print-path` the absolute path only. Bad BASE or HEAD exits 2.
- Port every `review-package` case from `test-sdd-review-context.sh`
  (renaming `SDD_CONTEXT_CAP` to `SPINDLE_CONTEXT_CAP`), with goldens from
  the legacy script under `testdata/package/`.
- `ReviewPackageCommand()`: `spindle review-package [--print-path] BASE HEAD
  [-- PATHSPEC...]`. `cmd_review_package.go` registers it.

- [ ] Port the cases; fail; implement; pass.
- [ ] Write your report.

### Task 9: Task brief (port)

**Files:**
- Create: `internal/review/brief.go`
- Create: `internal/review/brief_test.go`
- Create: `cmd/spindle/cmd_brief.go`

**Test:** `go test ./internal/review/`

**Produces:** `review.Brief`, `review.BriefCommand`

**Consumes:** `plan.ParseFile`, `plan.Plan`, `plan.Task`,
`review.InstructionFiles`, `review.RenderInstructions`, `gitx.Repo`,
`gitx.Open`, `workspace.Scratch`, `cli.Command`

Decisions:

- `Brief(ctx, r *gitx.Repo, p *plan.Plan, id model.TaskID, context string)
  (string, error)`: the plan's preamble header line (`# ...` title and the
  `**Goal:**` line if present), the task's `Section`, the sections of its
  ancestors' headings only (one line each, for orientation), a
  `## Context` section when `context` is non-empty, then the instruction
  files governing the task's `Files` (working tree). Files come from
  `Task.Files`, which Task 4 decodes from the `spindle-task` block; this
  task parses nothing. `r == nil` (no git repo) → no instruction section.
  Legacy `task-brief` is the oracle for the instruction-files tail; port its
  brief cases from `test-sdd-review-context.sh` (task text kept, brief stops
  at the next task, path with a line range, root-level file, no files → no
  section, file in a new directory, outside a git repo) with the fixture
  plans rewritten in the spindle format (dotted IDs, `files` arrays). The
  legacy Files-block parsing cases do not apply: `files` is explicit.
- `BriefCommand()`: `spindle brief [--print-path] PLAN TASK_ID [OUTFILE]`;
  default OUTFILE `<scratch>/task-<id>-brief.md` (scratch =
  `workspace.Scratch`); passes `r = nil` when `gitx.Open` fails; prints
  `wrote <path>: N lines`, or with `--print-path` the absolute path (a
  relative OUTFILE printed absolute); unknown task exits 3; usage exits 2.
  `cmd_brief.go` registers it.

- [ ] Port cases; fail; implement; pass.
- [ ] Write your report.

### Task 10: Run state

Spec: §3.2; "Run state layout" above.

**Files:**
- Create: `internal/state/state.go`
- Create: `internal/state/lock.go`
- Create: `internal/state/lock_unix.go`
- Create: `internal/state/lock_windows.go`
- Create: `internal/state/ledger.go`
- Create: `internal/state/state_test.go`
- Create: `internal/state/testdata/*`
- Create: `cmd/spindle/cmd_ledger.go`

**Test:** `go test ./internal/state/`

**Produces:** `state.Store`, `state.Open`, `state.Active`, `state.NewRun`,
`state.ErrNoRun`, `state.RunState`, `state.StepRecord`, `state.ItemState`,
`state.FileName`, `(*state.Store).Load`, `(*state.Store).Update`,
`state.LedgerEvent`, `state.Kind*` constants, `(*state.Store).AppendLedger`,
`(*state.Store).ReadLedger`, `(*state.Store).ReadLedgerTorn`,
`state.RenderLedgerMarkdown`,
`state.LedgerCommand`, `(*state.Store).BriefPath`,
`(*state.Store).ReportPath`, `(*state.Store).PackagePath`,
`(*state.Store).PlanCopyPath`, `(*state.Store).JobsDir`

**Consumes:** `model.*`, `workspace.Ensure`, `workspace.CurrentRunDir`,
`cli.Command`

Decisions:

- `RunState{ ID, PlanPath, Mode ("quick"|"plan"), Label, BaseCommit,
  Branch string; Created time.Time; Finished *time.Time; Outcome string;
  Steps map[string]*StepRecord; Items map[model.TaskID]*ItemState;
  Batches [][]model.TaskID; CurrentBatch int; Jobs []string;
  FixWaves int; PlanReviews int; MinorFindings []string; StartDirty
  []string; PlanHash string; PlanVersion int; Answers map[string]string;
  Version int64 }`. JSON keys are the snake_case field names (`plan_hash`,
  `fix_waves`, `version`, ...), as built; `StepRecord` and `ItemState`
  likewise.
  `StartDirty` = paths dirty when the run started (excluded from the
  clean-tree check at finish). `PlanHash` = the normalized plan hash of
  reading 11 (the engine computes it; this package stores it);
  `PlanVersion` = the highest `plans/plan-<n>.md` copy. `Version` counts
  successful `Update` calls (incremented after `fn` succeeds, before the
  save); it is informational only, and no code makes decisions from it.
- `StepRecord{ ID string; Kind model.StepKind; Role model.Role; Task
  model.TaskID; State string ("running"|"done"|"stale"); Status
  model.Status; Statuses []model.Status; Model string; Tier int; Round int;
  Attempt int; AgentID string; BaseTree, Tree string; Scope []string;
  Inputs []string; Started, Ended, Deadline time.Time; Report string;
  InputTokens, OutputTokens, Tokens *int; JobID string }`. `Inputs` =
  report and log paths the step
  was given (failed reviews, check logs, minor findings). A finished record
  with `Tree` and `Scope` is the stamped result; there is no separate result
  type.
- `ItemState{ Tier int; FailedAtTier int; Rounds int; ContextRounds int;
  Committed bool; CommitSHA string; LastWriter string; LastWriterTier int;
  BaseTree string; Replan string }`. `BaseTree` is set once, when the item's
  first implement step is emitted, and cleared on commit. `Replan` is a
  reason; empty means none.
- `Store{ Root, Dir string }` (repo root, run dir).
  `Open(repoRoot, runID string) *Store` (does not create anything);
  `Active(repoRoot string) (*Store, error)` uses `workspace.CurrentRunDir`
  (`ErrNoRun` sentinel when there is no current run).
- `NewRun(repoRoot string, rs *RunState) (*Store, error)` calls
  `workspace.Ensure`, creates the run directory tree, writes `state.json`,
  sets `current`.
- `Load() (*RunState, error)`; `Update(fn func(*RunState) error) error`:
  takes the lock, loads, calls `fn`, increments `Version`, writes atomically
  (temp file in the same dir, fsync, `os.Rename`, best-effort fsync of the
  dir), releases. `fn` error → nothing written.
- Lock (`lock.go`, `lock_unix.go`, `lock_windows.go`), as built: an exclusive
  kernel advisory lock on `<run>/state.lock` (`flock(LOCK_EX|LOCK_NB)` on
  unix; `LockFileEx` with `LOCKFILE_EXCLUSIVE_LOCK|LOCKFILE_FAIL_IMMEDIATELY`
  on 1 byte at offset 0 on windows). The file is created once and never
  removed. A per-path `sync.Mutex` serializes goroutines of one process
  (the kernel lock is per open file description). Waiters retry every
  50 ms (`lockRetry`) up to 10 s (`lockTimeout`), then fail with
  `state: lock busy for 10s (another spindle process holds <path>)`. The
  kernel drops the lock when its holder dies, so no stale-lock rule exists.
  F1 moves this helper into `internal/flock` so `jobs`, `admit` and
  `engine` share it.
- Ledger (`ledger.go`): `LedgerEvent{ Time time.Time; Kind, Step string;
  Task model.TaskID; Text string }` with JSON keys `time`, `kind`, `step`,
  `task`, `text`. Kind constants: `escalation`, `promotion`, `consultant`,
  `minor`, `replan`, `plan-drift`, `commit`, `note`.
  The constants are untyped strings named `KindEscalation`, `KindPromotion`,
  `KindConsultant`, `KindMinor`, `KindReplan`, `KindPlanDrift`,
  `KindCommit`, `KindNote`.
  `AppendLedger(ev LedgerEvent) error` appends one JSON line to
  `ledger.jsonl` (`O_APPEND`, single write; zero `Time` filled with now);
  when the file does not end with `\n` (a torn line after a crash), it
  writes one first. `ReadLedgerTorn() ([]LedgerEvent, int, error)` skips
  and counts every malformed line; `ReadLedger()` wraps it. `spindle ledger`
  warns on stderr when lines were skipped. Kinds outside the constant list
  render after the known sections, sorted by name.
  `RenderLedgerMarkdown(evs []LedgerEvent) string`: one `## <Kind>` section
  per kind present, in the constant order above, each line
  `- <RFC3339> <task or step>: <text>`; empty input → empty string. The
  output is for people and for the PR body.
- `LedgerCommand()`: `spindle ledger [--md] [--run ID]`: the active run's
  ledger (or the given run's) as JSON lines, or as markdown with `--md`; no
  run → exit 1 with a one-line error. `cmd_ledger.go` registers it.
- Path helpers: `FileName(step string, attempt int) string` maps `/` → `__`
  and adds `__a<n>` for attempt ≥ 2; `BriefPath(step, attempt)`,
  `ReportPath(step, attempt)`, `PackagePath(step, attempt)`,
  `PlanCopyPath(n int)` (`plans/plan-<n>.md`), `JobsDir()`.
- Tests (as built): round trip; concurrent `Update` from 8 goroutines ends
  at 8; 4 processes × 25 cross-process `Update`s; `fn` error leaves the file
  unchanged and releases the lock; a killed holder's lock is acquired at
  once; `Version` increments only on success; `NewRun` writes `.gitignore`
  and `current` and rejects a bad or existing id; `Active` returns
  `ErrNoRun` without `current`; ledger append and read back; torn final and
  middle lines skipped; append after a torn line; ledger markdown golden;
  `ledger --md` and `--run` output; no run → exit 1.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 11: Jobs: `run`, `jobs`, `stop`, `logs`

Spec: §3.5, D15.

Status: implemented (uncommitted) through fix round 1; one open round
remains ("Task 11 open round" below). The text describes the code as built,
then the open round.

**Files:**
- Create: `internal/jobs/jobs.go`
- Create: `internal/jobs/proc_unix.go`
- Create: `internal/jobs/proc_windows.go`
- Create: `internal/jobs/command.go`
- Create: `internal/jobs/jobs_test.go`
- Create: `cmd/spindle/cmd_run.go`
- Create: `cmd/spindle/cmd_jobs.go`

**Test:** `go test ./internal/jobs/`

**Produces:** `jobs.Job`, `jobs.Start`, `jobs.Supervise`,
`jobs.SupervisorCommand`, `jobs.Admit`, `jobs.OnExit`, `jobs.List`,
`jobs.Get`, `jobs.Stop`, `jobs.Alive`, `jobs.State`, `jobs.RunCommand`,
`jobs.JobsCommand`, `jobs.StopCommand`, `jobs.LogsCommand`,
`jobs.SuperviseCommand`; open round adds `jobs.SetQueueReason`

**Consumes:** `gitx.Open`, `(*gitx.Repo).Snapshot`, `workspace.Scratch`,
`workspace.CurrentRunDir`, `cli.Command` (does not import state); open
round adds `flock.Lock` (F1)

Decisions (as built):

- `Job{ ID, Step string; Argv []string; Signature string; Dir string; Tree
  string; SupervisorPID, PID, PGID int; SupervisorStart, ChildStart string;
  Started time.Time; QueuedAt *time.Time; Budget time.Duration; Deadline
  time.Time; Ended *time.Time; ExitCode *int; PeakRSSKB int64; CPUSeconds
  float64; Stopped bool; Error string; Log string }`, JSON snake_case,
  stored as `<jobsDir>/<id>.json` (atomic writes). Every write is
  read-modify-write under `<jobsDir>/<id>.lock` (`os.Mkdir`, retry 50 ms up
  to 5 s; the open round replaces it with F1's kernel lock), so `Stop` and
  `Supervise` never drop each other's fields. ID: `j<unix-millis-base36>`,
  claimed with the lock so two starts in one millisecond get different ids.
- `Signature`: argv joined with spaces; an absolute argument inside the
  repository that holds `Dir` is written relative to its root. Task 18 keys
  learned costs by it.
- `var SupervisorCommand func(jobsDir, id string) (*exec.Cmd, error)`; its
  default resolves `os.Executable()` and returns
  `exe __supervise <jobsDir> <id>`. Production code never reassigns it.
- `var Admit func(ctx context.Context, j *Job) error` (nil by default): the
  supervisor sets `QueuedAt`, calls `Admit` with a copy of the record, and
  starts the child only after it returns nil. An error is written to the
  log and `Error`, and ends the job with exit 125 (no child).
- `var OnExit func(j *Job)` (nil by default): called by the supervisor after
  `Ended`, `ExitCode`, `PeakRSSKB` and `CPUSeconds` are recorded. A panic is
  recovered; a call longer than 2 s is abandoned, so recording never blocks.
- `Start(jobsDir, step string, argv []string, dir, tree string, deadline
  time.Duration) (*Job, error)`: writes the record (`Budget = deadline`),
  starts `SupervisorCommand(jobsDir, id)` detached (unix: `Setsid`; windows:
  `CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS`) with stdin from the null
  device, records `SupervisorPID` and `SupervisorStart`, returns at once.
- `Supervise(jobsDir, id string) int` (hidden command `__supervise`,
  `SuperviseCommand()`): after admission, starts the child (`Setpgid` on
  unix) under the job lock with stdout+stderr to `<id>.log`; a record already
  `Stopped` ends the job with 143 and no child; a child that cannot start
  ends it with 127. Records `PID`, `PGID`, `ChildStart`, and restarts
  `Deadline = now + Budget`. Waits, then records `Ended`, `ExitCode`
  (signal exit → 128+signal) and usage from `ProcessState.SysUsage()`:
  `PeakRSSKB` = `ru_maxrss` (KB; darwin bytes / 1024; windows 0),
  `CPUSeconds` = user + system time.
- Process start time `procStart(pid)`: linux field 22 of `/proc/<pid>/stat`;
  darwin/bsd `ps -o lstart= -p <pid>`; windows empty. Zombies count as gone.
  `Alive(job)`: no `Ended`, and the supervisor **or** the child is alive with
  a matching start time (pid reuse guard).
- `State(job Job, now time.Time) string`, checked in this order: `stopped`
  (ended or not); `exit N`; `lost` (no `Ended`, supervisor and child gone);
  `queued` (`PID == 0` and `QueuedAt` set); `deadline missed` (alive past
  `Deadline`); `running`.
- `Stop(jobsDir, id string) error`: already ended → no-op. A job whose child
  has not started (`PID == 0`) is marked `Stopped` and its live supervisor
  is terminated, then the end (143) is recorded. Otherwise only through the
  recorded PGID/PID, and only while the child's start time equals
  `ChildStart` (else the job is only marked): unix SIGTERM to `-PGID`, wait
  up to 5 s, then SIGKILL `-PGID`; windows `taskkill /T /F /PID <PID>` while
  the child is alive. Sets `Stopped`; records `Ended` 143 when no supervisor
  is left to do it. A test greps the package sources for `pkill`,
  `killall` and process-name matching and fails if found.
- Commands (`command.go`):
  - `RunCommand()`: `spindle run [--step ID] [--deadline 20m] -- CMD...`;
    `--deadline` must be positive. Jobs dir is `<run dir>/jobs/` when
    `workspace.CurrentRunDir` reports a run, else `<scratch>/jobs/`; `Dir`
    is the working directory; tree = `(*gitx.Repo).Snapshot`. Waits up to
    1 s for the child pid and prints `job <id> started (pid <n>), log
    <path>`, else a line naming the supervisor pid.
  - `JobsCommand()`: `spindle jobs [--json]`: id, step, state, age, command,
    from both the run's and the scratch jobs dirs.
  - `StopCommand()`: `spindle stop <job-id>`; `LogsCommand()`:
    `spindle logs <job-id> [--tail N]`; both search both dirs.
  - `cmd_run.go` registers `RunCommand` and the hidden `SuperviseCommand`;
    `cmd_jobs.go` registers `JobsCommand`, `StopCommand`, `LogsCommand`.
- Tests (unix only, `//go:build unix`) use the helper-process pattern of the
  stdlib `os/exec` tests; no test builds `cmd/spindle`. `TestMain` checks
  `SPINDLE_TEST_SUPERVISE=1`: when set, it calls `Supervise` with the last
  two args and exits with its result, running no tests; otherwise it points
  `SupervisorCommand` at `os.Args[0] -test.run=^$ -- <jobsDir> <id>` with
  that variable in the env. As built: exit code and usage recorded; 127 on a
  missing program; running and deadline missed; `Stop` ends the child tree
  (`sh -c 'sleep 30 & wait'`) with 143 and `Stopped` survives the final
  write; reused child and supervisor pids left alone; a lost job with a live
  child is alive and stoppable; stop before the child starts; `lost`;
  `Admit` gates the child; `Admit` error → 125; `OnExit` sees the recorded
  end, survives a panic and a stuck call; signature relativizes repo paths;
  no pattern kills; `run` rejects a zero deadline; commands read jobs.

**Task 11 open round** (sonnet; folds review findings R1–R7 and decisions
review I2, I3, M6):

- **R1 / I3, queued stop.** `superviseMain` passes its `ctx` (the binary's
  `signal.NotifyContext` on SIGINT/SIGTERM) to `Supervise(ctx, jobsDir, id)`;
  the supervisor runs `Admit(ctx, ...)` with it. When `Admit` returns
  `ctx.Err()` or the record is `Stopped`, the job takes the normal stopped
  path: `startChild` sees `Stopped` and records 143 under the lock; never
  125. Tests: an in-process `Admit` blocking on `ctx.Done()`, cancelled after
  `Stop` marked the record → exit 143, `PID == 0`; one detached-supervisor
  test whose supervisor installs a SIGTERM `NotifyContext` and an `Admit`
  that blocks (test-only env switch in `TestMain`), then `Stop` returns nil
  within 5 s, the supervisor is gone, `Ended` is 143.
- **R2 / I2, queue reason.** Add `QueueReason string`
  (`json:"queue_reason,omitempty"`) and
  `func SetQueueReason(j *Job, reason string) error`, which resolves the jobs
  dir as `filepath.Dir(j.Log)` and sets the field through the locked update.
  `jobs` prints `queued (<reason>)` for queued jobs. Test: a fake `Admit`
  calls `SetQueueReason`; `Get` shows it while queued.
- **R2, OnExit contract.** Call `OnExit` only when `PID > 0` (the child ran).
  Test: an admit-denied job does not call `OnExit`.
- **R3 / I3, deadline.** `Start` leaves `Deadline` zero; only `startChild`
  sets it (`now + Budget`). Test: a job queued longer than its budget has a
  zero `Deadline` and state `queued`.
- **I5, wall time.** Add `ChildStarted *time.Time`
  (`json:"child_started,omitempty"`), set in `startChild`. Task 18 computes
  wall seconds as `Ended − ChildStarted`.
- **M6, locks.** Replace the mkdir job lock with `flock.Lock(<jobsDir>/<id>.lock,
  5s)` (F1); the id claim keeps its exclusive-create of the record. Test: a
  killed holder of a job lock does not block the next write.
- **R4–R7.** `run` returns at once for a queued job and prints
  `job <id> queued (supervisor pid <n>), log <path>`; correct the windows
  `terminateChild` guard to require `supervisorAlive(job)`; document
  `Start` with a zero deadline; redirect the panic message in
  `TestOnExitPanicDoesNotBlockRecording`.

- [ ] Open round: write tests; fail; implement; pass. Ensure no test leaves a process running (check in a `t.Cleanup`).
- [ ] Write your report.

### Task 12: Stamping

Spec: §3.4.

**Files:**
- Create: `internal/stamp/stamp.go`
- Create: `internal/stamp/stamp_test.go`

**Test:** `go test ./internal/stamp/`

**Produces:** `stamp.Stamp`, `stamp.Stale`

**Consumes:** `gitx.Repo`, `(*gitx.Repo).DiffQuiet`, `(*gitx.Repo).Snapshot`

Decisions:

- `Stamp{ Tree string; Scope []string }` (scope = config globs, or file
  paths already formed as `glob.LiteralPathspec(p)` after F2; empty = whole
  tree).
- `Stale(ctx, r *gitx.Repo, s Stamp, currentTree string) (bool, error)`:
  false when `s.Tree == currentTree`; else true iff `r.DiffQuiet(s.Tree,
  currentTree, scope...)` reports a difference. `DiffQuiet` turns globs into
  `:(glob)` pathspecs, so git matches with the same rules as `glob.Match`.
- Current tree and touched paths come from `(*gitx.Repo).Snapshot` and
  `DiffNames` directly; this package adds no wrappers for them.
- Tests (trees from `Snapshot`): unchanged tree; change outside scope (not
  stale); change inside; empty scope; deleted file inside scope; scope
  `**/*.md` goes stale when root `README.md` changes.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 13: Step graph (pure decision and transition functions)

Spec: §3.3, §3.5, §3.6, §3.7, §3.8, §4.5, §4.6; resolved readings 2–6, 9.

**Files:**
- Create: `internal/graph/graph.go`
- Create: `internal/graph/rules.go`
- Create: `internal/graph/apply.go`
- Create: `internal/graph/graph_test.go`
- Create: `internal/graph/apply_test.go`

**Test:** `go test ./internal/graph/`

**Produces:** `graph.Input`, `graph.Decision`, `graph.Action`, `graph.Decide`,
`graph.Apply`, `graph.StartTier`, `graph.Promote` (F14 later adds
`Decision.Phase`, `Alert`, `Progress`, question blocking and the fixer-tier
clamp; F18 replaces rule 6's batch barrier with per-leaf readiness)

**Consumes:** `state.RunState`, `state.StepRecord`, `state.ItemState`,
`plan.Plan`, `config.Config`, `(*config.Config).ModelFor`,
`(*config.Config).Ladder`, `sizecheck.Verdict`, `batches.Result`,
`jobs.Job` (including `QueuedAt`, `QueueReason`), `pathclass.CodeChanged`,
`report.Report`, `report.Severity`, `(*report.Report).Has`,
`state.LedgerEvent`, `state.Kind*`, `config.Deadlines` (`QueueMinutes`, F3),
`config.Escalation` (`Start`, F10), `plan.Task.Risk` (F9), `model.RiskTag`
(F5), `model.*`

Decisions:

- Item lifecycle (user decision): `Apply` drives every item through one
  explicit transition table; a completeness test covers every (state,
  event) pair, and a golden test regenerates
  `docs/diagrams/item-lifecycle.d2` from the table (`go test
  ./internal/graph/ -update`).
- No I/O in this package. `Input{ Run *state.RunState; Plan *plan.Plan;
  Cfg *config.Config; Now time.Time; Stale map[string]bool (step id →
  stale, computed by the engine via stamping); BranchClasses
  map[string][]string; Jobs []jobs.Job; JobAlive map[string]bool;
  JobStale map[string]bool (job id → stale: `Job.Tree` vs the current
  snapshot within the job's step scope); JobState map[string]string (job
  id → `jobs.State(job, Now)`, computed by the engine); InfraExits
  map[string]int (step id → infrastructure exits of its jobs since the
  step's last result, reading 5, computed by the engine); LeafChecks
  map[model.TaskID]sizecheck.Verdict; QuickCheck *sizecheck.Verdict;
  Batches *batches.Result; PlanErrors []error; DirtyPaths []string
  (uncommitted paths outside `Run.StartDirty`) }`.
- `Action{ Step model.Step; Auto string }`: `Auto` names the engine routine
  for auto steps (`size-check`, `batches`, `commit`); for other kinds the
  `Step` is ready to print.
- `Decision{ Ready []Action; Waiting []string; Done bool }`.
  `Decide(in Input) Decision`. Invariant: `Waiting` is non-empty only when
  `Ready` is empty (anti-stall invariant 1); when both are empty and the run
  is not done, return a `human/stuck` step naming the state — never an empty
  decision. A step whose record is `running` is never in `Ready`; it is in
  `Waiting`.
- `Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report,
  cfg *config.Config, files []string) []state.LedgerEvent` (files: the leaf's plan task Files, nil without a leaf): the only code that changes
  `ItemState`, `MinorFindings`, `FixWaves` and `PlanReviews`. `rep` is the
  parsed report (nil for command, auto, human, control and finish steps).
  Pure; returns ledger events (kinds `escalation`, `consultant`, `minor`)
  without times (the store fills them). The engine calls it after storing each finished
  record. Rules:
  - review `fail`: `Rounds++`, `FailedAtTier++`.
  - code-check `fail`: `Rounds++` only (escalation counts failed reviews
    only).
  - `FailedAtTier >= 2`: `Tier++`, `FailedAtTier = 0`, `escalation` event.
  - writer `blocked-reasoning`: `Tier++`, `FailedAtTier = 0`, `escalation`
    event.
  - writer `blocked-context`/`needs-context`: `ContextRounds++`.
  - writer `done`/`done-with-concerns`: `LastWriter = AgentID`,
    `LastWriterTier = Tier`.
  - consultant `replan`: `Replan = "consultant"`.
  - the second consecutive code-check `fail` at the same tier: a `note`
    event `code check failed twice at tier <n>` (data for judging the
    human's I3(a) choice; no state change).
  - a task or final review whose report has a minor finding
    (`rep.Has(minor)`, status `pass-minor` or `fail`): append the report
    path to `MinorFindings`, `minor` event.
  - `final/fix-<wave>` done: `FixWaves++`; remove from `MinorFindings` the
    entries listed in the step's `Inputs` (findings added later stay).
  - `plan-review` finished: `PlanReviews++`.
  - task commit: `Tier`, `FailedAtTier`, `Rounds`, `ContextRounds` reset,
    `Committed = true`, `BaseTree = ""`.
- Rules of `Decide`, in this order (each yields zero or more actions; all
  non-conflicting ready actions are returned together so independent work
  runs in parallel):
  1. Control:
     - every job whose `JobState` is `deadline missed` → `job-<id>/chase`
       (kind control, statuses `stopped`). A queued job is never chased for
       its deadline (its `Deadline` is zero until the child starts);
     - every job whose `JobState` is `queued` and whose queue clock is
       older than `Deadlines.QueueMinutes` → `job-<id>/chase` (kind control,
       statuses `stopped answered`, reason `queued <N> min: <QueueReason>`).
       The queue clock starts at `QueuedAt`, or at the `Ended` time of the
       latest `answered` record of that `job-<id>/chase` step when later
       (so `answered` restarts it without touching the job record);
     - every alive job with `JobStale[id]` → `job-<id>/stop` (kind control,
       statuses `stopped`, reason `stale`);
     - a command step whose job (`Job.Step == step id`) is alive → `Waiting`,
       never `Ready`; the `Waiting` line is `<step id>: queued
       (<QueueReason>)` when the job is queued, else `<step id>: job <id>
       running`;
     - a command step with `InfraExits[step] >= 2` → `human/job-<step id>`
       (kind human, statuses `answered`, reason names the latest job log);
       `answered` clears the count (the engine ignores older jobs);
     - every running agent step past its `Deadline` → `chase/<step id>`
       (kind control, statuses `stopped answered`; the engine re-emits the
       step fresh on `stopped` and moves its deadline by `agent_minutes` on
       `answered`).
  2. Plan errors → `human/plan-errors` (reason lists them; statuses
     `answered`).
  3. No `size-check` record → auto `size-check`. Quick mode verdict not OK →
     `task-<id>/replan` for the plan's single leaf (kind agent, role
     controller, statuses `replanned`, reason = the verdict reasons; the
     controller turns the run into plan mode with writing-plans). Plan
     mode: any leaf verdict not OK → `task-<id>/replan` per failing leaf.
  4. Plan review (reading 9): no `plan-review` record, or its status is
     `fixed` and `PlanReviews < 2` → agent `plan-review` (role
     plan_reviewer, template `plan-reviewer`, statuses
     `pass fixed needs-human`). `pass`, or `fixed` with `PlanReviews >= 2`,
     counts as passing. `needs-human` → `human/plan-review`.
  5. No `batches` record → auto `batches`.
  6. Per leaf of the current batch (a batch is current when every leaf of
     earlier batches is committed; F18 replaces this barrier with per-leaf
     readiness). A committed leaf is terminal: no rule in
     6 fires for it; the final reviews own later changes to its files. A
     writer record that ended after the item's latest review or check record
     supersedes that record (the stale-or-superseded check runs before the
     `fail` → fix rule). By item state:
     - `Items[id].Replan != ""` → `task-<id>/replan` (kind agent, role
       controller, statuses `replanned`, reason = `Replan`).
     - no implement attempt → agent `task-<id>/implement` (role
       implementer, template `implementer`, statuses the writer set). Model:
       rung `Items[id].Tier` of `Ladder`; on the `advisor` rung `Model` is
       the ladder's base model (rung 0) and `Advisor` is true. An item with
       no `ItemState` yet starts at `StartTier` (below).
     - last writer `done`/`done-with-concerns`, no current code check →
       command `task-<id>/code-check` with `Run` =
       `spindle run --step task-<id>/code-check -- sh -c '<task Test>'`
       (the Test single-quote escaped).
     - code check `fail` → fix round (below) with the check log in `Inputs`.
     - code check `pass`, no current review → agent `task-<id>/review`
       (role task_reviewer, template `task-reviewer`, statuses
       `pass pass-minor fail`).
     - review `fail` → fix round with the review report in `Inputs`.
     - Fix round: if no rung is left or `Rounds > max_fix_rounds` → agent
       `task-<id>/consultant` (role plan_consultant, statuses
       `replan guidance needs-human`). Else agent
       `task-<id>/fix-<Rounds>` (role fixer, model from the fixer ladder at
       the item's tier, same advisor-rung rule). `Resume` = `LastWriter`
       when `Cfg.Capabilities.Resume` is true, `LastWriterTier == Tier`,
       `LastWriter != ""` and `Rounds <= 2`; else empty (fresh).
     - writer `blocked-reasoning` → fresh implement attempt at the new tier;
       no rung left → consultant. `blocked-design` → consultant.
       `blocked-context`/`needs-context` → a fresh implement attempt at the
       same tier with reason `add context to brief` (the controller adds the
       missing context to the brief's Context section); once `ContextRounds
       > max_context_rounds` → `human/context-<id>`.
     - consultant `guidance` → fresh implement attempt at the same tier with
       the consultant report in `Inputs`; `replan` → handled by `Replan`;
       `needs-human` → `human/consultant-<id>`.
     - review `pass`/`pass-minor` and current → auto `task-<id>/commit`.
     - a stale review → re-review. Staleness comes from `Input.Stale`; the
       engine stamps a review with its cited finding paths, or with the
       task's files when the review has no findings (reading 10).
  7. Parent with all children done (a leaf child committed, a parent child
     with a passing current check) and an integration test, no current
     result → command `parent-<id>/check`; `fail` → agent
     `parent-<id>/fix-<n>` (role fixer, scope = union of children files)
     then re-check; re-check `pass` after a fix → auto `parent-<id>/commit`.
  8. All leaves committed and parent checks pass → final stage, all ready
     together on the same tree:
     - plan mode only: agent `final/review` (role final_reviewer, template
       `final-reviewer`).
     - when `pathclass.CodeChanged(BranchClasses)`: agent `final/refactor`
       (role refactor_reviewer, template `refactor-reviewer`).
     Any `fail` (or open `MinorFindings` once all final reviews are in) →
     agent `final/fix-<FixWaves+1>` (role fixer, model = fixer ladder rung
     0, all findings at once: failed reports and every `MinorFindings`
     entry in `Inputs`). After a wave, only stale reviews re-run; when they
     pass → auto `final/commit-<wave>`. `FixWaves >= max_fix_waves` →
     `human/fix-waves`.
  9. Gates: only when no review is open or stale and no fix wave is
     uncommitted (invariant 2). One command step `gate/<name>` per gate in
     `Gates["always"]` plus `Gates[class]` for every class in
     `BranchClasses`, with `Run` = `spindle run --step gate/<name> --
     sh -c '<gate cmd>'`; all ready together. A gate `fail` →
     `final/fix-<wave>` with the gate log in `Inputs`; its stamp makes gates
     stale and they re-run.
  10. Every configured gate and every final review has a current passing
      result, and `DirtyPaths` is empty → `finish` (kind finish, statuses
      `merged abandoned`). A non-empty `DirtyPaths` with every check green →
      `human/stuck` naming the dirty paths.
- `StartTier(cfg *config.Config, t *plan.Task) int`, pure: for each tag in
  `t.Risk`, the rung is the index in `cfg.Ladder(implementer, t.Files)` of
  the name `cfg.Escalation.Start[tag]`; a tag not in the table, or whose
  rung name is not in this ladder (for example `advisor` removed because
  the capability is off), gives rung 1. The start tier is the maximum over
  the tags, 0 with no tags, clamped to `len(ladder) − 1`. The engine stores
  it as `ItemState.Tier` when it creates the item's state (Task 14);
  escalation (reading 2) continues from it; commit resets it as before.
  The fixer uses the item's tier as now.
- Deadlines: agent steps `Now + agent_minutes`; command steps carry no
  deadline here (the job carries it).
- Tests: table tests with hand-built `Input`s for every rule and every
  `Apply` transition, including: a `fail` review with a minor finding adds
  to `MinorFindings`; escalation after two failed reviews at a
  tier; a failed code check increments `Rounds` but not `FailedAtTier`;
  resume on round 1; resume on round 2 when round 1 was a code-check
  failure; fresh after an escalation and on round 3; fresh when
  `Capabilities.Resume` is false; the `advisor` rung prints the base model
  with `Advisor` true; cap → consultant; `fixed` plan review re-runs once,
  then counts as passing; `pass-minor` then one wave clears the covered
  minors and reaches gates; gates absent while a review is stale; final
  review and refactor ready together; docs-only branch has no refactor
  step; quick mode has no final review; a stale job → stop step; a missed
  job deadline → chase step; a queued job past its original budget is not
  chased; a job queued longer than `QueueMinutes` → queue chase; a queued
  job's `Waiting` line carries its reason; `StartTier`: no tags → 0, one
  unlisted tag → 1, a tag mapped to the top rung → top, two tags → the
  higher, a mapped rung absent from the ladder → 1, a one-rung ladder → 0;
  the first implement of a `security` leaf uses rung 1; `InfraExits` 2 →
  `human/job-<step>`; two code-check fails at one tier emit a `note`; a late
  agent step → `chase/<step id>`; a command step with an alive job is
  waiting, not ready; a dirty tree blocks `finish`; never an empty
  decision.

- [ ] Write the table tests; fail; implement; pass.
- [ ] Write your report.

### Task 18: Admission control (machine headroom)

Spec: §3.5 (admission).

**Files:**
- Create: `internal/admit/admit.go`
- Create: `internal/admit/family.go`
- Create: `internal/admit/host_linux.go`
- Create: `internal/admit/host_darwin.go`
- Create: `internal/admit/host_windows.go`
- Create: `internal/admit/host_other.go`
- Create: `internal/admit/admit_test.go`
- Create: `cmd/spindle/cmd_admit.go`

**Test:** `go test ./internal/admit/`

**Produces:** `admit.Host`, `admit.Sample`, `admit.Cost`, `admit.Running`,
`admit.Limits`, `admit.Family`, `admit.Decide`, `admit.Floor`,
`admit.Workers`, `admit.Wait`, `admit.Record`, `admit.Costs`,
`admit.RunningDir`, `admit.Install`

**Consumes:** `jobs.Job` (fields `Signature`, `Argv`, `Dir`, `Log`, `PID`,
`Stopped`, `ExitCode`, `ChildStarted`, `Ended`, `PeakRSSKB`, `CPUSeconds`),
`jobs.Admit`, `jobs.OnExit`, `jobs.SetQueueReason`, `jobs.Get` (Task 11
open round), `flock.Lock` (F1), `config.Load` (`[machine]`, F3),
`workspace.HistoryDir`, `workspace.HistoryPath`

Decisions:

- Boundary: the engine on each host decides only whether a command starts
  now. Agents shape commands (test scope, and the stack's worker flag set
  from the `workers` number the engine prints, Task 14). Users configure
  nothing; `[machine]` (F3) holds only optional overrides, absent by
  default.
- `Sample{ Cores int; Load1 float64; MemTotalKB, MemAvailableKB int64;
  CPUPressure10, MemPressure10 float64 }`; every unknown value is -1.
  `Host() (Sample, error)` (`hostAt(root string)` reads under an injectable
  root for tests):
  - linux: `/proc/loadavg`, `/proc/meminfo` (`MemTotal`, `MemAvailable`),
    `/proc/pressure/cpu` and `/proc/pressure/memory` (`some avg10`; missing
    files → -1). With cgroup v2, read `memory.max` and `memory.current` of
    the process's own cgroup (`/proc/self/cgroup` → `/sys/fs/cgroup/<path>/`);
    when `memory.max` is a number, `MemTotalKB = min(MemTotalKB, max)` and
    `MemAvailableKB = min(MemAvailableKB, max − current)`.
  - darwin: `sysctl -n hw.ncpu hw.memsize vm.loadavg` and `vm_stat`
    (free + inactive pages × page size).
  - windows: `GlobalMemoryStatusEx` via stdlib `syscall` (`kernel32.dll`
    lazy proc) for total and available; `runtime.NumCPU`; load -1.
  - other: cores only.
- `Floor(s Sample) int64` (KB), the memory that must stay free:
  - linux, earlyoom running: find it by reading `/proc/*/comm` for
    `earlyoom` (read-only; this never signals anything) and its
    `/proc/<pid>/cmdline` `-m <percent>` (first number; default 10); floor =
    `percent% × MemTotalKB + 256 MB`.
  - otherwise: `max(1 GB, MemTotalKB / 10)`; with `MemTotalKB` unknown, 1 GB.
  - `[machine] min_free_mb`, when set, replaces the computed floor.
- `Cost{ Signature string; PeakRSSKB int64; CPUSeconds, WallSeconds float64;
  Runs int }`. History file `<HistoryDir>/costs.jsonl`, one line per measured
  job: `{signature, family, peak_rss_kb, cpu_seconds, wall_seconds, time}`.
  `Record(histDir string, j *jobs.Job) error` appends one line, and skips a
  job that never ran or did not finish normally: `PID == 0`, `Stopped`,
  `ChildStarted` nil, exit 125 or 127, or a signal exit (≥ 128).
  `Costs(histDir string) (exact, family map[string]Cost, err error)` folds
  lines per signature and per family: max `PeakRSSKB` of the last 5 runs,
  median `CPUSeconds` and `WallSeconds` of those runs; malformed lines are
  skipped. A missing file is empty. The file stays per repo and per host:
  never merge another host's `costs.jsonl` (handoff bundles do not carry it).
- `Family(argv []string) string` (`family.go`), deterministic:
  1. If `argv[0]`'s base name is `sh`, `bash`, `zsh` or `dash` and
     `argv[1] == "-c"`, the tokens are `strings.Fields(argv[2])`, cut at the
     first `&&`, `||`, `;` or `|` token; else the tokens are `argv`.
  2. Drop leading `NAME=value` tokens (env assignments).
  3. The first token becomes its base name (`/usr/bin/go` → `go`).
  4. Walk the rest left to right: a flag token (starts with `-`) is
     skipped, and when it has no `=` it also skips the next token (its
     value); a path-like token (contains `/` or `.`, or starts with `~`) is
     skipped; any other token is a word.
  5. The family is the first token plus the following words, at most 3
     tokens in all, joined by one space.
  Table tests (exact outputs): `go test ./internal/x/` → `go test`;
  `sh -c 'GOFLAGS=-p=1 flock /tmp/go-heavy.lock go test ./internal/x/'` →
  `flock go test`; `sh -c 'go test -run TestX ./pkg && echo ok'` →
  `go test`; `npx vitest run src/a.test.ts --maxWorkers=1` →
  `npx vitest run`; `cargo test -p foo` → `cargo test`; `pytest -x tests/`
  → `pytest`; `make -j4 test` → `make`; `/usr/bin/python3 -m pytest` →
  `python3`.
- `Running{ PID int; Start string; JobID string; ReservedKB int64;
  CoresNeeded float64; Unknown bool; Admitted time.Time }`.
  `RunningDir() (string, error)`: unix `/tmp/spindle-<uid>/running/`
  (literal `/tmp`, not `TMPDIR` or `XDG_RUNTIME_DIR`, which differ between
  harness sessions); windows `%LOCALAPPDATA%\spindle\running\`. Created on
  demand.
- `Limits{ Floor int64; MaxCPUPressure float64 }`; `MaxCPUPressure` is 40
  unless `[machine] max_cpu_pressure` sets it.
- `Decide(s Sample, c *Cost, run []Running, l Limits) (ok bool, reason
  string)`, pure, rules in order. "Recent" = admitted less than 60 s ago
  (named constant `reserveWindow`, a proposal; PSI and load lag that much):
  1. any `run` entry with `Unknown` → deny, `waiting for an unknown-cost job
     to finish`.
  2. `c == nil` (no exact and no family history) → ok only when `run` is
     empty; reason `unknown cost, running alone`.
  3. memory, skipped when `MemAvailableKB < 0`: ok only when
     `MemAvailableKB − Σ ReservedKB of recent entries − PeakRSSKB×1.2 >
     l.Floor`; reason e.g. `need 1.1 GB, have 0.4 GB free above the 1.0 GB
     floor`.
  4. memory pressure: deny when `MemPressure10 ≥ 10` (named constant, a
     proposal).
  5. CPU: `need = max(1, CPUSeconds / WallSeconds)` (1 when `WallSeconds`
     is 0). When `CPUPressure10 ≥ 0`: deny when `CPUPressure10 ≥
     l.MaxCPUPressure`. Else when `Load1 ≥ 0`: deny when `Load1 + Σ
     CoresNeeded of recent entries + need > Cores`. Else ok.
  Reasons carry the numbers, e.g. `cpu pressure 62% >= 40%`.
- A cost that can never fit (`PeakRSSKB×1.2 + l.Floor > MemTotalKB`, total
  known) is decided as unknown cost: it runs alone instead of waiting
  forever.
- `Workers(s Sample, l Limits) int`: `max(1, floor(Cores − max(Load1, 0)))`,
  further capped at `max(1, (MemAvailableKB − l.Floor) / 1 GB)` when memory
  is known. Task 14 prints it.
- `Wait(ctx context.Context, histDir, runDir string, j *jobs.Job, l Limits)
  error`: the admission loop. Every 2 s:
  1. return `ctx.Err()` when `ctx` is done; re-read the record
     (`jobs.Get(filepath.Dir(j.Log), j.ID)`) and return `context.Canceled`
     when it is `Stopped`;
  2. take `flock.Lock(<runDir>/.lock, 10s)`; list the running files and
     delete dead ones (pid not alive, or its start token differs); sample
     `Host`; look up the cost (exact signature, else `Family(j.Argv)`, else
     nil); call `Decide`;
  3. on ok, write `<runDir>/<os.Getpid()>-<job id>` holding the `Running`
     JSON (`ReservedKB = PeakRSSKB×1.2`, `Unknown` when the cost was nil),
     release the lock, return nil;
  4. else release the lock, `jobs.SetQueueReason(j, reason)`, sleep.
  `Wait` never gives up on its own; the engine's queue chase (Task 13)
  reports a long wait.
- Failure handling: any error reading costs, history or the running dir is
  written to the job log, and the job is decided as unknown cost (rule 2).
  A broken admission layer never denies a job by itself.
- `Install()`: sets `jobs.Admit` to a function that resolves
  `histDir` with `workspace.HistoryPath(j.Dir)`, `runDir` with
  `RunningDir()`, `Limits` from `config.Load(<repo root of j.Dir>)` and
  `Floor(Host())`, then calls `Wait`; and sets `jobs.OnExit` to call
  `Record(workspace.HistoryDir(j.Dir), j)` and remove the job's running
  file. `Record` errors go to the job log, never fatal.
  `cmd/spindle/cmd_admit.go` contains only `func init() { admit.Install() }`.
- Tests: `Decide` table (unknown alone / not alone; a known job denied while
  an unknown one runs; RAM short; a recent reservation blocks a second
  admit, an old one does not; memory unknown skips rule 3; memory PSI high;
  CPU PSI high; PSI unknown with load and `need` high and low; all unknown);
  never-fit cost runs alone; `Floor` with an earlyoom fixture (`-m 15`, and
  no `-m`), without earlyoom, and with `min_free_mb`; `Family` table above;
  `Costs` folding (last-5 max, medians, fewer than 5 runs, family fold,
  malformed line skipped); `Record` skips the six excluded cases; linux
  `Host` parses fixture files (with and without PSI files, with a cgroup
  limit); running-dir cleanup of a dead pid and of a reused pid (start token
  mismatch); two concurrent `Wait` calls for unknown costs on one
  `t.TempDir()` running dir → exactly one admitted until it exits; `Wait`
  with a fake `Host` that flips to ok; `Wait` returns on `Stopped`; a
  costs-read error falls back to unknown cost; `Install` sets both hooks;
  `ru_maxrss` scope check (a parent forking two ~100 MB children at once,
  documenting whether the peak is per process or per tree; the 1.2 factor
  is the only margin either way).

- [ ] Write the tests; fail; implement; pass.
- [ ] Write your report.

### Task 19: Status snapshot and `spindle status --line|--brief`

Spec: §3.9 (status part); §3.1 `spindle status`.

**Files:**
- Create: `internal/status/status.go`
- Create: `internal/status/render.go`
- Create: `internal/status/command.go`
- Create: `internal/status/status_test.go`
- Create: `internal/status/testdata/golden/*`
- Create: `cmd/spindle/cmd_status.go`

**Test:** `go test ./internal/status/`

**Produces:** `status.Snapshot`, `status.Alert`, `status.Cost`, `status.Schema`,
`status.Build`, `status.Write`, `status.Read`, `status.RenderLine`,
`status.RenderBrief`, `status.StatusCommand`

**Consumes:** `state.RunState`, `state.StepRecord`, `state.Open`,
`(*state.Store).ReadLedger`, `state.LedgerEvent`, `state.KindCommit`,
`state.WriteFileAtomic`, `workspace.StatusFile` (F15), `graph.Decision`
(`Ready`, `Phase`, `Alert`, `Progress`; F14), `model.Step`, `model.StepKind`,
`cli.Command`

Decisions:

- `const Schema = 1`. `Snapshot` JSON keys, in this order: `schema int`;
  `run string`; `active bool`; `outcome string` (omitted when empty);
  `updated time.Time` (RFC 3339, UTC); `phase string`; `alert *Alert`
  (`{"kind","step","reason"}`, null when none; `kind` is `needs-you`,
  `late` or `queued`); `percent int`; `done int`; `total int`; `batch
  string` (`"<k>/<n>"`, omitted when there are no batches or every batch is
  committed); `running []string`; `next []string`; `cost_usd *float64`
  (null when no step is priced); `cost_estimated bool`. Lists are never
  null (`[]`). There is no ETA key (spec §3.9). The file is a public
  contract: adding a key keeps `Schema`; renaming or removing one bumps it.
- `Cost{ USD *float64; Estimated bool }`.
- `Build(prev *Snapshot, rs *state.RunState, d *graph.Decision, live
  []string, c Cost, now time.Time) Snapshot`, pure. The renderers hold no
  logic: every value is decided here or in the graph.
  - With `d` non-nil: `phase` = `d.Phase`; `alert` = `d.Alert`; `done`,
    `total` = `d.Progress`; `next` = ids of `d.Ready`, in order, excluding
    kind `auto` and any id whose record is `running`.
  - With `d` nil (`start`, `done`, `ask` passes): `phase`, `alert`, `done`,
    `total` come from `prev`; `next` = `prev.Next` minus ids whose record is
    now `done` or `running`. With no `prev`: phase `planning`, no alert,
    zeros. A carried alert whose step record is now `done` is dropped. A
    running `human/*` record always yields at least an alert of kind
    `needs-you` (the first by id, `reason` = its `Reason`) when the
    carried alert is empty.
  - `percent` = `100*done/total` (floor), capped at 99 until `rs.Finished`
    is set; a finished run gives 100 and phase `finished`; `total == 0`
    gives 0.
  - `batch`: `k` = 1 + index of the first entry of `rs.Batches` with an
    uncommitted leaf; `n` = `len(rs.Batches)`.
  - `running` = sorted ids of records with `State == "running"` and kind
    `agent`, plus `live` (command steps with an alive job), no duplicates.
  - `active` = `rs.Finished == nil`; `outcome` = `rs.Outcome`; `cost_usd`,
    `cost_estimated` from `c`; `updated` = `now`.
- `Write(root string, s Snapshot) error`: compares with the file on disk
  ignoring `updated`; equal → writes nothing. Otherwise marshals with
  two-space indent and a trailing newline and calls
  `state.WriteFileAtomic(dir, "status.json", b)` for
  `workspace.StatusFile(root)`. The caller holds `engine.lock`; this
  package takes no lock.
- `Read(root string) (*Snapshot, error)`: missing file → `nil, nil`; bad JSON
  or a `schema` above `Schema` → error. No lock, no git.
- `RenderLine(s *Snapshot, env LineEnv) string` (implemented, 73fff9a):
  the spec §3.9 statusline layout, with width tiers (`env.Width`; 0 =
  narrow), the ASCII fallback (`env.ASCII`) and colour on alert lines only
  (`env.Color`). `LineEnvFor(lookup, tty) LineEnv` reads `COLUMNS`,
  `SPINDLE_ASCII`, `TERM` and `NO_COLOR`. `""` outside a run; a finished
  run shows the done line.
- `RenderBrief(s *Snapshot, evs []state.LedgerEvent, since time.Time)
  string`, at most 7 lines:
  ```
  spindle run <run>: <percent>% (<done>/<total> steps, <phase>[, batch <batch>])
  done since <since RFC3339>: <task ids of commit events after since, max 10, then +N>
  running: <ids> | none
  next: <ids> | none
  blockers: <kind> <step>: <reason> | none
  cost so far: $<cost>[ (estimated)] | unpriced
  updated: <RFC3339> (<m> min ago)
  ```
  With a zero `since`, line 2 is `done: <done> of <total> steps`. A finished
  run prints only line 1 with `finished: <outcome>` in place of the phase.
  `""` when `s` is nil.
- `StatusCommand()`: `spindle status [--line | --brief] [--since RFC3339]`;
  bare `status` = `--brief`. It finds `<root>` by walking up from the cwd to
  the first directory with a status file (`workspace.StatusFile`); it runs
  no git. `--line` always exits 0 and prints nothing for a missing,
  malformed or inactive snapshot (a statusline never shows an error).
  `--brief` reads the ledger of the snapshot's run (`state.Open`; missing =
  empty); a missing snapshot prints nothing, exit 0; a malformed one prints
  a one-line error to stderr, exit 1. `cmd_status.go` registers it.
- Tests: `Build` table cases (decision path; nil-decision carry-over; no
  `prev`; percent floor and cap; second batch current; finished run; `auto`
  and running ids excluded from `next`; running human record gives a
  `needs-you` alert; a carried `needs-you` alert drops once its human
  record is `done`); `Write` skips identical content (mtime unchanged) and
  rewrites on change; `Read` with missing file, bad JSON, future schema;
  `RenderLine` goldens (normal, alert, empty next, cost estimated,
  truncation, inactive → empty); `RenderBrief` goldens (with and without
  `--since`, finished); the command walks up from a subdirectory; `--line`
  on a malformed file prints nothing and exits 0.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 20: Question schema (`internal/ask`) — committed

Spec: §5.6.

**Files:**
- Create: `internal/ask/ask.go`
- Create: `internal/ask/render.go`
- Create: `internal/ask/answer.go`
- Create: `internal/ask/ask_test.go`
- Create: `internal/ask/testdata/*`

**Test:** `go test ./internal/ask/`

**Produces:** `ask.Question`, `ask.Option`, `ask.Consequences`, `ask.Answer`,
`ask.Parse`, `ask.ParseFile`, `ask.Validate`, `ask.Render`,
`ask.ParseAnswerFile`, `ask.CheckAnswer`

**Consumes:** `model.ValidSlug`

The `spindle ask` and `spindle check-ask` commands live in Task 14: recording
a question changes run state under `engine.lock` and interacts with the step
graph. This task is the pure schema: parse, check, render.

Decisions:

- Question file: TOML, decoded with `github.com/BurntSushi/toml`; undecoded
  keys are errors.
  ```toml
  id = "storage-choice"          # required; model.ValidSlug
  question = "..."               # required
  context = "..."                # required: the facts the human needs
  [[option]]                     # none (open question) or two or more
  label = "..."                  # required, unique
  summary = "..."                # required: what it means for the human
  pros = ["..."]                 # required, non-empty
  cons = ["..."]                 # required, non-empty
  recommended = true             # exactly one option, the first
  why = "..."                    # required on the recommended option only
  [option.consequences]          # at least one key
  user_experience = "..."        # also: security, performance, cost, maintenance, reversibility
  ```
- `Validate(q *Question) []error` collects every problem; exact texts:
  `missing id`; `id "<x>" is not kebab-case (at most 5 words)`;
  `missing question`; `missing context`;
  `one option only: give two or more, or none for an open question`;
  `option <n>: missing label` (likewise `summary`, `pros`, `cons`);
  `option <n>: duplicate label "<l>"`;
  `option <n>: no consequences (give at least one of: user_experience,
  security, performance, cost, maintenance, reversibility)`;
  `no recommended option`; `more than one recommended option`;
  `the recommended option must come first`; `option 1: missing why`;
  `option <n>: why on an option that is not recommended`;
  `<field>: sentence over 25 words: "<first 8 words>..."`, where `<field>`
  is `question`, `context`, `option <n> summary`, `option <n> why`,
  `option <n> pros <m>`, `option <n> cons <m>` or `option <n>
  <dimension>`. A sentence ends at `.`, `!` or `?` followed by a space or
  the end; words are `strings.Fields`. Option numbers count from 1.
  Decoder errors read `question: <decoder message>` with the file line.
- `Render(q *Question, width int) string`, plain text wrapped at `width`
  columns (`width <= 0` means 80), golden-tested:
  ```
  Question <id>: <question>

  <context>

  1. <label> (recommended)
     <summary>
     Why: <why>
     Pros: <p1>; <p2>
     Cons: <c1>; <c2>
     User experience: <text>
     (other given dimensions in the order security, performance, cost,
     maintenance, reversibility)

  2. <label>
     ...
  ```
  An open question prints the first three lines only.
- Answer file (`answers/<step>.md`): markdown with TOML front matter between
  `+++` lines: `choice` (int, the option number; absent for an open
  question), `note` (string). `ParseAnswerFile(path) (*Answer, error)`:
  missing or invalid front matter → `answer: <reason>`.
  `CheckAnswer(q *Question, a *Answer) error`, exact texts:
  `answer: choice <n> out of range (1-<len>)`;
  `answer: choice required (the question has options)`;
  `answer: open question needs a note`;
  `answer: an open question takes no choice`.
- Tests: a valid two-option question renders to its golden; an open
  question golden; one fixture per error with its exact text; a long
  sentence in an option's cons; an unknown key; answers: valid choice, out
  of range, missing choice, open with and without note.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 14: Engine: `start`, `next`, `done`, `check`

Spec: §3.1–§3.6, §4.4; resolved readings 2 and 5–12.

**Files:**
- Create: `internal/engine/engine.go`
- Create: `internal/engine/auto.go`
- Create: `internal/engine/record.go`
- Create: `internal/engine/output.go`
- Create: `internal/engine/command.go`
- Create: `internal/engine/engine_test.go`
- Create: `internal/engine/stall_test.go`
- Create: `internal/engine/testdata/golden/*`
- Create: `internal/engine/testdata/stalls/*`
- Create: `cmd/spindle/cmd_start.go`
- Create: `cmd/spindle/cmd_next.go`
- Create: `cmd/spindle/cmd_done.go`
- Create: `cmd/spindle/cmd_check.go`
- Create: `internal/engine/new.go`
- Create: `cmd/spindle/cmd_new.go`
- Create: `cmd/spindle/cmd_plan.go`
- Create: `internal/engine/ask.go`
- Create: `internal/engine/status.go`
- Create: `cmd/spindle/cmd_ask.go`
- Create: `cmd/spindle/cmd_check_ask.go`

**Test:** `go test ./internal/engine/ ./cmd/spindle/`

**Produces:** `engine.Start`, `engine.Next`, `engine.Done`, `engine.Check`,
`engine.Options`, `engine.DoneOpts`, `engine.StartCommand`,
`engine.NextCommand`, `engine.DoneCommand`, `engine.CheckCommand`,
`engine.NewCommand`, `engine.PlanCheckCommand`, `engine.Ask`,
`engine.AskOpts`, `engine.CheckAsk`, `engine.AskCommand`,
`engine.CheckAskCommand`

Lock discipline: every `Start`, `Next` and `Done` call holds
`<run>/engine.lock` for its whole pass: `flock.Lock(<run>/engine.lock,
10*time.Minute)` (F1, the same kernel-lock mechanism as `state.lock`).
Engine passes are therefore serial; slow work (snapshots, review packages,
commits, brief writing, plan copies) runs inside the pass, and nothing is
recomputed or retried. `state.Store.Update` still takes `state.lock` for
each write. Supervisors and `spindle run` never take `engine.lock`.
`Check` takes no lock and writes nothing (below). `RunState.Version` is
informational; no engine code reads it. Cost of this choice: a second
`done` waits for a long `next` (tens of seconds on a large repo). A test
runs 3 `Done` calls and 1 `Next` in parallel goroutines and asserts all 4
succeed, every update is present, the ledger has no duplicate line, and
each commit exists once.

Agents never pick artifact paths (spec §1.1 principle 1):

- `spindle new <type> <slug>` (`new.go`): validates type (`model.ChangeType`)
  and slug (`model.ValidSlug`), and computes the directory from the loaded
  config's `[artifacts]` (commit mode: `<root>/<dir>/<YYYY-MM-DD>-<type>-<slug>/`;
  local mode: `<main checkout>/.spindle/artifacts/<YYYY-MM-DD>-<type>-<slug>/`,
  F8). Idempotent: when today's folder for that type and slug exists (the
  highest `-N` suffix), git tracks none of its files, and no run summary in
  history or active run has its `plan.md` as `PlanPath`, `new` prints that
  folder again; otherwise it calls `workspace.ArtifactDir` (which adds
  `-2`, `-3`, …). It prints two lines: `spec: <abs path>/spec.md` and
  `plan: <abs path>/plan.md`, and creates no files inside. `--json` prints
  `{"dir","spec","plan"}`. `spindle new --quick <type> <slug>` creates no
  folder and prints one line `plan: <scratch>/quick-<type>-<slug>.md` (the
  one-task plan path, reading 12). Uses `Options.Now` for the date. Tests:
  both modes; a second call prints the same folder; a folder with a tracked
  file → `-2`; `--quick` path; invalid type/slug exit 2.
- `spindle plan check <plan.md>`: `plan.ParseFile` + `Validate` with limits
  from config + the size check on every leaf: `sizecheck.Quick` when the
  plan has exactly one task (a quick plan), else `sizecheck.Leaf`. Prints
  every problem as `file:line: message` (or `ok: N tasks, M leaves`), exit 3
  on any problem. Lines: a parse error carries its own; a validation error
  is a `*plan.Problem` (F4) and prints at the `HeadingLine` of its first
  task; a size verdict prints each reason at the leaf's `HeadingLine`. It
  also rejects a plan inside an artifacts change folder whose `spindle-run`
  type or slug differs from the folder name (`<date>-<type>-<slug>[-N]`).
  A leaf whose `spindle-task` block has no `risk` key prints the warning
  `<file>:<line>: task <id>: no risk key (write risk = [] for none)` at the
  leaf's `HeadingLine` and does not change the exit code (the parser keeps
  absent = empty; committed fixtures stay valid). A leaf that lists
  `data-migration` prints the warning `<file>:<line>: task <id>:
  data-migration is derived; remove it` (the engine adds it, spec §4.5),
  also without changing the exit code. The writing-plans skill
  runs it before `spindle start`. Tests: a valid
  fixture, a parse error, a validation error with its line, a failing leaf
  with its line, a quick plan checked with the quick rules (`produces`
  declared fails), a folder/slug mismatch, a leaf without `risk` warns and
  exits 0, a leaf listing `data-migration` warns and exits 0.

**Consumes:** everything above: `state.*`, `graph.Decide`, `graph.Apply`,
`plan.*`, `config.Load`, `sizecheck.*`, `batches.Compute`, `jobs.*`,
`stamp.Stale`, `pathclass.Classify`, `review.Brief`, `review.BuildPackage`,
`gitx.*`, `workspace.*`, `report.ParseFile`, `report.Validate`,
`(*report.Report).CitedPaths`, `metrics.Record`, `metrics.WriteRunSummary`,
`metrics.ReadRunSummaries`, `flock.Lock` (F1), `glob.LiteralPathspec` (F2),
`plan.Problem` (F4), `model.Step.Workers` (F5), `jobs.State`,
`graph.Decision.Phase`/`Alert`/`Progress` (F14), `state.StepRecord.Reason`/`Blocks`/`Question`,
`state.KindQuestion`, `state.KindAnswer`, `(*state.Store).QuestionPath`,
`(*state.Store).AnswerPath`, `workspace.StatusFile`, `workspace.QuestionLog` (F15),
`status.Build`, `status.Write`, `status.Read`, `status.Cost` (Task 19), `ask.ParseFile`,
`ask.Validate`, `ask.Render` (with a width), `ask.ParseAnswerFile`,
`ask.CheckAnswer` (Task 20), `metrics.ReadAll`, `pathclass.Classify`,
`jobs.Tagged`, `jobs.SweepTagged`, `jobs.Unspared`, `jobs.Selector`,
`jobs.StepEnd`, `jobs.Spare`, `jobs.RunToken`, `config.Processes`,
`config.SpareEntry` (F16a, with its final signatures), `jobs.Stop`,
`(*state.Store).AnswerPath` with an attempt (F19), `graph.Promote`, `graph.Action.Inputs`, `graph.Action.Scope`
(Task 13), per-leaf readiness (F18),
`jobs.SetQueueReason`, `admit.Host`, `admit.Floor`, `admit.Workers`,
`admit.Limits`
(Task 15), `cli.Command`

Decisions:

- `Options{ Now func() time.Time }` (nil `Now` = `time.Now`) is the last
  parameter of every exported function, so tests control deadlines and run
  ids.
- `Start(ctx, repoRoot, planPath string, quick bool, label string, replace
  bool, o Options) (*state.Store, error)`: holds `engine.lock` of the new
  run once its directory exists; refuses when a run is active and
  unfinished (`replace`, flag `--new`, overrides and marks the old one
  `abandoned`). Parses the plan first (its `Type` and `Slug` name the
  branch and commits). Branch guard (§4.4): if the current branch is
  `main` or `master` or detached, run `git switch -c <type>/<slug>` (append
  `-2`, `-3` when taken); working-tree changes carry over. Plan copy
  (reading 11): copies the plan to `plans/plan-1.md`, sets `PlanHash` and
  `PlanVersion = 1`. Quick mode (reading 12): `PlanPath` is the copy, and
  nothing is committed. Plan mode with `[artifacts] mode = "commit"`: when
  the plan sits in a change folder under `artifacts.dir` and that folder's
  `spec.md` and `plan.md` (those that exist) are uncommitted, commit them
  first with `git add -A -- <paths>` / `git commit -m "<type>: spec and plan
  for <slug>" -- <paths>` plus trailers (`GIT_LITERAL_PATHSPECS=1`). A plan
  in a change folder whose type or slug differs from the folder name is
  refused (same rule as `plan check`). Then records `StartDirty` (dirty
  paths after that commit) and `BaseCommit` = HEAD. `PlanHash` is the
  normalized hash of reading 11.
- `Next(ctx, repoRoot string, o Options) (graph.Decision, error)` and
  `Check(ctx, repoRoot string, o Options) (graph.Decision, error)` share one
  pass with a `mark` switch (`Next`: true; `Check`: false). With `mark`
  false the pass takes no lock, writes nothing (no state, ledger, metrics,
  plan copy, commit, brief or job change) and runs no auto action: it works
  on an in-memory copy, computes facts the same way, and reports. A ready
  auto action counts as a ready step for `check`'s exit code (it is printed
  as `STEP <id>` with `kind: auto`). The pass (writes only with `mark`
  true):
  1. loads state, config, plan; plan drift (reading 11): when the plan's
     normalized hash differs from `PlanHash`, it copies the plan to
     `plans/plan-<PlanVersion+1>.md`, updates `PlanHash` and `PlanVersion`,
     commits the plan in commit mode (reading 12), drops the batches and the
     `size-check` and `plan-review` records, keeps `PlanReviews` and
     committed items, and appends a `plan-drift` ledger event (validation
     runs on every pass anyway). `Check` decides as if those records were
     dropped;
  2. sweeps leftovers (with `mark` true): `jobs.SweepTagged(store.JobsDir(),
     jobs.RunToken(repoRoot, rs.ID), <StepEnd per step id from its latest live
     record: Running = State running, Ended; a step id whose only records
     sit under `@r<n>` keys gets `{Running: false, Ended: <latest Ended
     among them>}`>, Finished != nil, <cfg.Processes.Spare as
     []jobs.Spare>)`, and counts each kill in a `note` ledger event `killed
     <n> leftover processes of <step>` (spec §3.5: never a process of an
     alive job; a leftover dies when its step has no running record and no
     alive job and its job started before the record ended, when the run
     finished, or when its owner is dead; never by age); then collects finished jobs into step records: exit 0 → `pass`, else
     `fail`, stamped with the job's tree and the step scope, then
     `graph.Apply` and `metrics.Record`; a job with `Stopped` or state
     `lost`, or an infrastructure exit (reading 5: 125, or a signal exit with
     `Stopped` false), writes no result (its step is emitted again) and
     counts toward `InfraExits`;
  3. computes facts: current snapshot tree; staleness of every finished
     step with a stamp (`stamp.Stale`) and of every alive job
     (`JobStale`); branch classes from `git diff --name-only BaseCommit
     <tree>`; `DirtyPaths` = `DiffNames(HEAD^{tree}, snapshot)` minus
     `StartDirty`; jobs, liveness and `JobState` (`jobs.State`);
     `InfraExits`; size-check verdicts; batches; the host sample, its floor
     and `admit.Workers` (for the `workers` line);
  4. calls `graph.Decide`; runs auto actions in place (size-check, batches,
     commits; each records a step, calls `graph.Apply` and
     `metrics.Record`) and recomputes until no auto action is ready (cap 20
     loops, then an error);
  5. when `mark` is true, marks every emitted step of kind agent, human,
     control or finish as `running` with `Started`, `Deadline`,
     `Statuses`, `Inputs` = `Action.Inputs` (a re-emitted step keeps its
     earlier `Inputs` when `Action.Inputs` is empty, never overwritten with
     nil), `Scope` = `Action.Scope` when non-empty (parent fix steps),
     `Attempt` (previous attempt + 1) and `BaseTree` (snapshot); a writer
     step (implement, fix, parent fix) also gets `Tier` =
     `Items[id].Tier` (the graph's repeated-check-failure note compares the
     previous fix record's `Tier`). It sets `Items[id].BaseTree` on the
     item's first implement, and writes briefs for agent steps:
     - implement / fix: `review.Brief` plus the paths in `Action.Inputs`
       (fix inputs, an answered consultant or human file, failed logs);
     - task review: a review package from `Items[id].BaseTree` to the
       current snapshot, scoped to the task's declared files, plus the
       brief;
     - final review / refactor: a package of `BaseCommit` → current
       snapshot;
     - plan review: the plan path.
  Already-running steps are not re-emitted; they appear in `Waiting`.
- Scopes: implement/fix/code-check = task's declared files; task, final and
  refactor reviews = the report's `CitedPaths()` when it has findings, else
  the task's declared files (final reviews: the branch diff paths); parent
  check = children's files (`Action.Scope` when the graph sets it, as for
  parent fix steps); gates =
  the class globs of the gate's class, `always` = whole tree. File paths
  (declared files, cited paths, diff paths) go into stamps and `gitx`
  calls as `glob.LiteralPathspec(p)`; only class globs go in as patterns
  (F2). Test: a declared file `app/[id]/page.tsx` next to a changed
  `app/i/page.tsx` → the task commit holds only `app/[id]/page.tsx`.
- Commits (auto), one routine for all three kinds: verify
  `DiffQuiet(reviewTree, currentSnapshot, paths)`; if different → mark the
  review stale (do not commit). Changed paths:
  - task: `DiffNames(Items[id].BaseTree, reviewTree, declared files)`;
    message `<type>: <task title>` + blank line + `Spindle-Task: <id>`;
  - parent: `DiffNames(fix BaseTree, re-check tree, children files)`;
    message `<type>: parent <id> fix` + blank line + `Spindle-Task: <id>`;
  - final wave: `DiffNames(wave BaseTree, re-reviewed tree)`; message
    `<type>: fix wave <n>` + blank line + `Spindle-Wave: <n>`.
  `<type>` is the plan's `Type`. Each message ends with the configured
  trailers. `git add -A -- <paths>` and `git commit -- <paths>` run with
  `GIT_LITERAL_PATHSPECS=1`. Wave commits exclude the artifacts change
  folder. Then `graph.Apply` and a `commit` ledger event.
- Plan update commit (commit mode, reading 12): after every new plan copy
  (`fixed`, `replanned`, drift) the engine commits the change folder's
  changed files with message `<type>: update plan for <slug>` plus trailers,
  and a `commit` ledger event.
- Promotion check after implement `done`: `sizecheck.Promote` with
  `ChangedFiles` = `DiffNames(BaseTree, snapshot)` ∩
  `DiffNames(HEAD^{tree}, snapshot)` (changes other items already committed
  are not this task's), `Declared` = task files, `OtherDeclared` = declared
  files of every other leaf not yet committed (running, in review or in a
  fix round), `DiffLines` = `DiffNumstatLines(BaseTree, snapshot, <declared
  files as literal pathspecs>)`; not OK → `graph.Promote(run, id,
  strings.Join(<verdict reasons>, "; "))` (never set `Replan` directly: `Promote` fires the lifecycle
  table's promote event) and its ledger events plus a `promotion` ledger
  event. Tests: a 2-task batch where B
  commits before A reports `done` → A is not promoted; a task whose declared
  diff exceeds `max_diff_lines` is promoted.
- `Done(ctx, repoRoot, stepID string, status model.Status, opts DoneOpts,
  o Options) error`: `status` may be empty. `DoneOpts{ ReportFile, AgentID,
  PlanPath string; InputTokens, OutputTokens, Tokens *int }`. Report rule
  (reading 10): for agent steps whose role is not `controller`, the report
  (`ReportFile`, else the step's `ReportPath`) is read with
  `report.ParseFile` and checked with `report.Validate(rep, role,
  Statuses)`; its status is the result; a non-empty `status` argument that
  differs is an error `status <a> does not match report status <b>`; a
  missing or invalid front matter is rejected with the parser's message.
  Other steps need the `status` argument and read no report. Errors also:
  unknown step; step not running; status not in the record's `Statuses`; a
  live job whose `Step` is this step (D15 / §3.5); a live unspared process
  of this step (`jobs.Unspared(jobs.Tagged(store.JobsDir(),
  jobs.Selector{Run: jobs.RunToken(repoRoot, rs.ID), Step: step}), <spare>)`
  non-empty, `<spare>` = `cfg.Processes.Spare` as `[]jobs.Spare`, which includes untagged leftovers its jobs recorded: `step <id>
  still has processes: <pid list> (spindle stop --step <id>)`;
  spare-listed processes and shared helpers do not block `done`, and the
  sweep kills them at run end or when their owner dies). Records `Ended`,
  `Status`, `Tree` (snapshot), `Scope` (rule above) and the token fields;
  calls `graph.Apply(run, rec, rep, cfg, files)` (files = the leaf's plan task `Files`, nil when the step has no leaf) and appends its ledger events;
  runs the promotion check after implement `done`. When it first creates
  an item's `ItemState` (at the item's first implement emission, with
  `BaseTree`), it sets `Tier = graph.StartTier(cfg, task')`, where `task'`
  is a copy of the leaf whose `Risk` also holds `data-migration` when
  `pathclass.Classify` puts any declared file in class `schema` (spec §4.5;
  `StartTier` stays pure and unchanged). The metrics `Risk` field carries
  the same derived list. Every
  `metrics.Record` entry for a task step carries `Risk` = the leaf's tags.
  Status handling:
  - plan-review `fixed`: reading 9 (re-hash; when changed, copy, commit in
    commit mode, drop `size-check` and `batches`, keep the `plan-review`
    record and `PlanReviews`, `replan` event `plan review fixes`).
  - `replanned`: require `PlanPath` when `Mode == "quick"`; set `PlanPath`;
    set `Mode = "plan"` when the new plan has more than one leaf; re-parse;
    copy the plan to `plans/plan-<PlanVersion+1>.md` and update `PlanHash`;
    keep committed items; clear `Replan` (Apply does too); drop the batches
    and the `size-check` and `plan-review` records (and reset
    `PlanReviews`) so size check and plan review run again; for every
    replanned leaf `<id>`, move its records out of the live set to
    `Steps["<step id>@r<n>"]` (`n` = 1 + the highest `@r` suffix already
    used for that step id, so 1 on the first replan): every
    `task-<id>/*` record and also `human/consultant-<id>` and
    `human/context-<id>` (their keys do not start with `task-<id>/`; left
    live, the first cap hit after the replan skips the consultant and a
    stale context answer skips the context-cap question). The graph ignores
    keys containing `@r`. Commit the plan in commit mode (reading 12);
    `replan` ledger event.
  - any `human/*` step (status `answered`): `--file` is required. The
    record must have a `Question` (attached by `spindle ask`), else the error
    `human step <id> has no question (ask with spindle ask --step <id>)`.
    The answer file is parsed with `ask.ParseAnswerFile` and checked with
    `ask.CheckAnswer` against the question copy; its errors print as given.
    The engine copies the file to `AnswerPath(step, rec.Attempt)` (F19),
    sets the record's `Report` to that copy (the graph passes an answered
    `human/consultant-<id>` or `human/context-<id>` file as the next
    writer's input), sets `RunState.Answers[step]` = `<choice label or
    "open">[ — <note>]`, appends an `answer` ledger event (`Step` = the step
    id, `Text` = `<question id>: ` plus that text), and the step's `Blocks`
    stop applying.
  - `human/job-<step id>` `answered`: the engine ignores that step's earlier
    jobs when counting `InfraExits`.
  - chase `stopped`: drop the chased agent step's record so it is emitted
    fresh; chase `answered`: move its `Deadline` by `agent_minutes`.
  - `merged`/`abandoned`: set `Finished`/`Outcome`, write the run
    summary with `metrics.WriteRunSummary`, then `jobs.Stop` every alive
    job of the run (one `note` ledger event `stopped job <id> at run end`
    each; the sweep never touches alive jobs, and no pass runs after the
    finish), then `jobs.SweepTagged(store.JobsDir(), jobs.RunToken(repoRoot,
    rs.ID), nil, true, nil)`, all before releasing the lock. `Start` with `replace` stops and
    sweeps the replaced run the same way. Every `Start` also sweeps the
    scratch jobs (`<workspace.Scratch>/jobs`, token `jobs.RunToken(repoRoot,
    "")`) with `steps` nil and `runFinished` false, so only the owner-dead
    clause applies (for an ownerless scratch job, the job's own end
    replaces it, F16a; leftovers still governed by a live step record are kept until that record ends).
  Calls `metrics.Record` with the token split and `config.Prices`.
- Status snapshot (`status.go`): when a pass marks a step running, it
  copies `Step.Reason` into `StepRecord.Reason`. At the end of every
  `Start`, `Next`, `Done` and recording `Ask` pass, after the last state
  write and still under `engine.lock`, the engine writes `status.json` with
  `status.Write(repoRoot, status.Build(prev, run, decision, live, cost,
  now))`, only when the run is the current run (`state.Active`). `prev` =
  `status.Read(repoRoot)` (nil on any error). `Next` passes its final decision and the
  command steps with an alive job; `Start`, `Done` and `Ask` pass a nil
  decision (Task 19 carries phase, alert, progress and `next` from `prev`).
  `cost` = `status.Cost{USD, Estimated}`: `USD` points to the sum of
  `CostUSD` over `metrics.ReadAll` entries of this run (nil when none is
  priced), and `Estimated` is true when any is estimated. The engine never
  renders the statusline: `spindle status --line` calls
  `status.RenderLine(s, status.LineEnvFor(os.LookupEnv, <stdout is a tty>))`
  (Task 19). `Check` and `CheckAsk`
  never write it. A write error prints `spindle: status.json: <err>` to
  stderr and changes neither the exit code nor the pass result.
- `Ask(ctx, repoRoot, file string, opts AskOpts, o Options) (string,
  error)` (`ask.go`), `AskOpts{ Step string; Blocks []string }`. It parses
  and validates the question (`ask.ParseFile`, `ask.Validate`; all errors
  returned, one per line) and returns `ask.Render(q, width)`, `width` =
  the `COLUMNS` environment variable as an integer (unset or invalid → 0,
  which `Render` treats as 80). With no active run it
  appends `{"time","kind":"question","id","text"}` to
  `workspace.QuestionLog` and records nothing else. With an active run it
  holds `engine.lock` and, in one `Update`:
  - without `--step`: creates the record `human/<id>` (kind human, role
    controller, `State` running, `Statuses` `answered`, `Reason` = the
    question text, `Started` = now, `Blocks`, `Question` = the copy path);
    an existing record with that id is the error `step human/<id> exists`;
  - with `--step`: the step must be a running `human/*` record, else
    `--step <s>: not a running human step`; it sets `Question` and appends
    `Blocks`;
  - each `Blocks` entry is a step id or a task id of the plan, else
    `--blocks <x>: unknown step or task`;
  - copies the file to `QuestionPath(id)` and appends a `question` ledger
    event (`Step` = the human step id, `Text` = `<id>: <question>`), then
    writes the status snapshot. It never waits for an answer.
- `CheckAsk(ctx, repoRoot string, o Options) ([]string, error)` (spec §3.6
  invariant 7) takes no lock and writes nothing. It returns the ids that let
  the run progress without the human. Fast path: from `state.json` and the
  job records, every running agent or control record and every step with
  an alive job (no snapshot, no git). Only when that list is empty does it
  run the `Check` pass and return its ready step ids (auto actions
  included, `human/*` steps excluded). The `Check` pass is bounded at 200
  ms: `checkAskPass` (a package variable, default the `Check` pass) runs
  under `context.WithTimeout(ctx, checkAskBudget)` (package variable,
  default 200 ms) in a goroutine, and when the budget passes first
  `CheckAsk` returns `errCheckAskTimeout` (fail open, as for any internal
  error; a pre-tool hook must stay fast, user decision).
  `CheckAskCommand()`: `spindle check-ask` exits 2 when the list is non-empty and prints to stderr `ask
  through spindle ask; the run can still progress:` then one id per line;
  exits 0 when the list is empty, the run is finished, or there is no run.
  On any internal error it prints `spindle check-ask: <err>` to stderr
  (for the timeout: `spindle check-ask: check exceeded 200ms; allowing`) and
  exits 0 (fail open: a broken engine never blocks the human). It never
  writes.
- `AskCommand()`: `spindle ask <question.toml> [--step S] [--blocks
  ID[,ID...]]`: prints the rendered question and exits 0; validation errors
  go to stderr, exit 3; other errors exit 1.
- Output (`output.go`), text default, one block per step, golden-tested:
  ```
  STEP task-2/implement
  kind: agent
  role: implementer
  model: haiku
  advisor: false
  resume: -
  template: implementer
  brief: /abs/.spindle/runs/<id>/briefs/task-2__implement.md
  report: /abs/.spindle/runs/<id>/reports/task-2__implement.md
  deadline: 2026-12-13T01:20:00Z
  done: spindle done task-2/implement --agent-id <id> --input-tokens <n> --output-tokens <n>
  statuses: done done-with-concerns blocked-context blocked-reasoning blocked-design needs-context
  ```
  Command steps print `run: <cmd>` instead of brief/report. Command,
  implement and fix steps also print `workers: <N>` (`model.Step.Workers`,
  from `admit.Workers`): the number of parallel workers the agent passes to
  the stack's own worker flag. `WAIT` block lists what is waited on, one
  `Waiting` line each (`<step id>: queued (<reason>)` for a queued job).
  `--json` prints `{"ready":[Step...], "waiting":[...], "done":bool}`.
- Commands (`command.go`; `cmd_<name>.go` registers each):
  - `CheckCommand()`: `spindle check` runs `Check`; exit 2 and prints the
    ready steps (auto actions included) when any are ready; exit 0 when
    waiting, finished or no run (stop hook entry). It never writes.
  - `DoneCommand()`: `spindle done <step> [<status>] [--file F]
    [--agent-id ID] [--input-tokens N] [--output-tokens N] [--tokens N]
    [--plan P]`.
  - `StartCommand()`: `spindle start <plan.md> [--quick] [--label L]
    [--new]`.
  - `NextCommand()`: `spindle next [--json]`.
  - `NewCommand()`: `spindle new [--quick] [--json] <type> <slug>`;
    `PlanCheckCommand()`: `spindle plan check <plan.md>` (`cmd_plan.go`
    registers a `plan` command whose only subcommand is `check`).
- Tests: `engine_test.go` overrides `jobs.SupervisorCommand` with the same
  `TestMain` helper-process pattern as Task 11 (no test builds
  `cmd/spindle`). Goldens use a fixed `Options.Now` and replace the temp
  repo root with `<root>` before comparing.
- Golden tests: a full quick run and a 2-batch plan run, driven by calling
  `Next`/`Done` in a temp repo with a fake implementer (the test writes the
  files and reports with front matter itself) and command steps run for
  real (`true`/`false`). The plan run starts in commit mode from a change
  folder `docs/spindle/2026-12-13-feat-demo/` with an uncommitted
  `spec.md` and `plan.md`, and asserts the first commit holds them with
  message `feat: spec and plan for demo` on branch `feat/demo`. A quick run
  asserts no artifact folder is written. The plan
  run includes one final fix wave and asserts its commit exists and the tree
  is clean at `finish`. A blocked-context retry asserts that task 2's review
  package still contains the first attempt's diff.
- Stall regression tests (`stall_test.go`), each a recorded state in
  `testdata/stalls/<name>/` plus the expected `next` text:
  1. `gates-before-rereview`: a fix wave finished and the refactor review is
     stale → `next` shows the re-review and no gate.
  2. `endless-wait`: a job past its deadline → `chase` step, not `WAIT`.
  3. `skipped-repo-gate`: a gate `icons` in class `ui`, UI files in the
     diff, every other check green → `next` shows `gate/icons`, not
     `finish`.
  4. `sequential-final-checks`: all leaves committed in plan mode → one
     `next` shows `final/review` and `final/refactor` together.
  5. `idle-while-ready`: any state with a ready step → `check` exits 2; a
     state whose only open step is a command with an alive job → `check`
     exits 0 and `next` shows `WAIT`.
  6. `check-does-not-mark`: two `check` calls, then `next` → `next` still
     shows the ready steps.
  7. `plan-drift`: the plan file changed after batches → `next` shows the
     plan review again, `plans/plan-2.md` exists, the ledger has a
     `plan-drift` event; ticking a `- [ ]` box is not drift.
  8. `plan-review-fixed-bounded`: a plan review reports `fixed` after the
     test edited the plan → `next` emits exactly one more `plan-review`; the
     test edits the plan again and reports `fixed` → `next` moves on to
     `batches`.
  9. `queued-job-waits`: a command step whose job is queued past its budget
     → `next` shows `WAIT` with `<step>: queued (<reason>)`, no chase; past
     `queue_minutes` → `job-<id>/chase`.
  10. `infra-exit`: a code-check job ended with exit 125 → no result, the
      step is ready again, `Rounds` unchanged; after a second one →
      `human/job-<step>`.
  11. `ask-does-not-block`: ready steps plus a pending `human/<id>` question
      (no `Blocks`) → `next` lists the ready steps and the question in
      `WAIT` lines only if nothing else is ready; `check-ask` exits 2 and
      prints the ready steps. A review agent step is running and nothing is
      ready → `check-ask` exits 2 and prints the review step (fast path, no
      snapshot). Only a pending question open → `check-ask` exits 0. A
      `Check` pass slower than the budget (the test replaces `checkAskPass`
      with one that blocks) → `check-ask` prints `spindle check-ask: check
      exceeded 200ms; allowing` and exits 0.
      (Evidence: on 2026-12-13 a blocking question froze the controller for
      8 hours while independent review results waited.)
- `Done` tests: status from the report; mismatching status argument
  rejected; missing front matter rejected; a human step without a status
  rejected; a review with findings is stamped with the cited paths, and a
  fix touching only an uncited file leaves it current.
- `Check` tests: with a ready auto commit, `check` exits 2, and afterwards
  HEAD, `state.json`, the ledger, `metrics.jsonl` and `status.json` are
  byte-identical. The same holds for `check-ask`.
- Status tests: in the plan golden run, `status.json` after the first
  `next` (`phase` `planning`, `percent` 0), after the first task commit
  (`done` grows) and at `finish` (`active` false, `outcome` `merged`,
  `percent` 100); an emitted `human/plan-review` gives `alert.kind`
  `needs-you`.
- Ask tests: a recorded question creates a running `human/<id>` record and
  a ledger event and returns at once; `--blocks 2` holds every step of task
  2 while task 3's steps stay ready; `--step` attaches to an emitted
  `human/plan-review`; `done human/<id> answered` without `--file`, without
  a question, or with an out-of-range choice is rejected; a valid answer
  releases the blocked steps; outside a run only the question log grows.
- Derived risk: a leaf declaring a `schema` file with no tags starts at the
  `data-migration` rung.
- Tagging (linux): `done` on a step whose job ended but left a `setsid`
  sleeper (the supervisor kills nothing at job end, F16b) is refused with
  the PID; after `spindle stop --step`, `done` succeeds; a `next` pass after
  a step finished kills its leftover and logs the `note`; a gate re-run
  started after its old record ended survives the next pass; `done finish
  merged` kills a leftover of the run; `done finish merged` with an alive
  job stops it and kills its `setsid` leftover; `done` succeeds while a
  spare-listed leftover lives, and `done finish merged` then kills it; a
  leftover of a step whose records moved to `@r1` dies on the next pass.
  Sweep tests use `Options.Now` = `time.Now` (or a clock offset from it),
  since the sweep compares `Job.Started` (real time) with
  `StepRecord.Ended` (from `Options.Now`).
- Task 13 consumer notes: after `replanned`, the leaf's old records
  (including `human/consultant-<id>`) sit under `@r1` keys and the next cap
  hit emits the consultant again; a fix step's record carries `Tier` and
  its `Inputs`; an answered `human/consultant-<id>` file reaches the next
  implement brief; a promotion goes through `graph.Promote`.
- Scheduling (F18): `RunState.Batches` is written by the `batches` auto
  step for display only (`CurrentBatch` is unused); a test shows a layer-2 leaf
  emitted while an unrelated layer-1 leaf is still in review.
- Commit-mode plan run (golden): a plan-review `fixed` edits `plan.md`;
  the `update plan for demo` commit exists and the tree is clean at
  `finish`.

- [ ] Write the golden and stall tests; fail; implement; pass.
- [ ] Write your report.

### Task 15: Step metrics and run history (2b)

Spec: §3.9 (logging part), §13.1; resolved reading 7.

**Files:**
- Create: `internal/metrics/metrics.go`
- Create: `internal/metrics/summary.go`
- Create: `internal/metrics/metrics_test.go`

**Test:** `go test ./internal/metrics/`

**Produces:** `metrics.Entry`, `metrics.Record`, `metrics.ReadAll`,
`metrics.RunSummary`, `metrics.WriteRunSummary`, `metrics.ReadRunSummaries`

**Consumes:** `model.*`, `model.Price`, `workspace.HistoryDir`,
`workspace.HistoryPath`

Decisions:

- Storage: `<history>/metrics.jsonl` and `<history>/runs/<run-id>.json`,
  where `<history>` = `workspace.HistoryDir(repoRoot)` (the main
  checkout's `.spindle/history/`, so history survives worktree removal).
  Writers use `HistoryDir` (creates it); readers use `HistoryPath` and never
  create directories (a missing history reads as empty).
- `Entry` — one JSON line, appended with `O_APPEND` in a single `write`.
  Field names follow the OpenTelemetry GenAI semantic conventions
  (Development status) where they apply; JSON keys in parentheses:
  `Run` (`run`), `Label` (`label`), `Mode` (`mode`), `Step` (`step`),
  `Kind model.StepKind` (`kind`), `Role model.Role`
  (`gen_ai.agent.name`), `Task model.TaskID` (`task`), `Model string`
  (`gen_ai.request.model`), `Tier`, `Round int` (`tier`, `round`),
  `Status model.Status` (`status`), `InputTokens *int`
  (`gen_ai.usage.input_tokens`), `OutputTokens *int`
  (`gen_ai.usage.output_tokens`), `TotalTokens *int` (`total_tokens`, for
  harnesses that report only a total), `CostUSD *float64` (`cost_usd`),
  `CostEstimated bool` (`cost_estimated`), `Started`, `Ended time.Time`,
  `DurationS float64` (`duration_s`), `Unmeasured bool` (`unmeasured`).
  Agent, command and auto steps are all recorded (the engine calls
  `Record` for each).
- `Record(repoRoot string, e Entry, prices map[string]model.Price) error`:
  fills `DurationS` from the times; when both split counts exist,
  `TotalTokens` = their sum and `CostUSD` = `in/1e6 × Input + out/1e6 ×
  Output`; when only `TotalTokens` exists, `CostUSD` = `total/1e6 × Input`
  and `CostEstimated = true`; no price for the model → `CostUSD` nil;
  `Unmeasured` = agent step without any token count. The caller passes
  `config.Config.Prices`; this package does not import config.
- `ReadAll(repoRoot string) ([]Entry, int, error)`: the int is the count of
  malformed lines, which are skipped.
- `RunSummary{ Run, Label, Mode, PlanPath, Branch, Outcome string; Started,
  Finished time.Time; Tasks, Steps, FixRounds, Escalations int;
  InputTokens, OutputTokens, TotalTokens int; CostUSD *float64 }` (JSON
  snake_case). `WriteRunSummary(repoRoot string, s RunSummary) error`
  writes `runs/<run-id>.json` atomically; the engine calls it at finish.
  `ReadRunSummaries(repoRoot string) ([]RunSummary, int, error)`: name
  order; a file that does not parse is skipped and counted in the int.
- Tests: append and read back (JSON keys checked against the names above);
  split cost math; total-only cost uses the input price and sets
  `cost_estimated`; unmeasured flag; malformed line skipped and counted;
  concurrent appends from 4 goroutines give 4 whole lines; a write from a
  linked worktree lands in the main checkout's history; run summary round
  trip.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 16: `spindle bench compare` (minimal, 2b)

Spec: §13.1; resolved reading 8.

**Files:**
- Create: `internal/bench/bench.go`
- Create: `internal/bench/bench_test.go`
- Create: `cmd/spindle/cmd_bench.go`

**Test:** `go test ./internal/bench/`

**Produces:** `bench.Summary`, `bench.Summarize`, `bench.Compare`,
`bench.BenchCommand`

**Consumes:** `metrics.Entry`, `metrics.ReadAll`, `cli.Command`

Decisions:

- Entries come from `metrics.ReadAll`, which reads the main checkout's
  history (`.spindle/history/metrics.jsonl`), so runs from removed
  worktrees count.
- A selector is a run id or a label; a label selects every run with it.
- `Summary{ Selector string; Runs, Tasks int; FirstPassRate float64;
  FixRounds, Escalations, NeedsHuman int; InputTokens, OutputTokens,
  Tokens int; CostUSD *float64; CostEstimated bool;
  WallS float64; Unmeasured int }`. Definitions: tasks = distinct task ids
  with an implement entry; first-pass rate = tasks whose first review was
  `pass`/`pass-minor` ÷ tasks; fix rounds = count of `fix-*` steps;
  escalations = count of `implementer`/`fixer` entries whose tier is higher
  than the previous `implementer`/`fixer` entry for the same task;
  needs-human = `needs-human` statuses plus `human/*` steps; wall = per run,
  last `Ended` − first `Started`, summed; tokens = sum of `TotalTokens`,
  with the split sums alongside; cost = nil when any agent entry has no
  cost; `CostEstimated` when any entry is estimated.
- `Summarize(entries []metrics.Entry, selector string) (Summary, error)`;
  unknown selector → error.
- `Compare(a, b Summary) string`: a fixed-width table, one metric per row,
  columns A, B, delta (B−A, and % where A ≠ 0).
- `BenchCommand()`: `spindle bench compare <A> <B> [--json]`; prints the
  malformed-line count from `ReadAll` to stderr when non-zero.
  `cmd_bench.go` registers it.
- Tests: hand-built entries for two labels; every metric definition (a
  reviewer entry between two writer entries is not an escalation); nil cost
  propagation; unknown selector.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 17: Report schema

Spec: §3.2, §3.4, §4.8, §5.2; resolved reading 10.

**Files:**
- Create: `internal/report/report.go`
- Create: `internal/report/report_test.go`
- Create: `internal/report/testdata/*.md`

**Test:** `go test ./internal/report/`

**Produces:** `report.Report`, `report.Finding`, `report.Severity`,
`report.Parse`, `report.ParseFile`, `report.Validate`,
`(*report.Report).CitedPaths`, `(*report.Report).Has`

**Consumes:** `model.Role`, `model.Status` (and the toml module from Task 1)

Decisions:

- A report is markdown with TOML front matter: the first line is exactly
  `+++`, the front matter runs to the next line that is exactly `+++`, the
  rest is the body. Decoded with `toml.Decode`. CRLF line ends are accepted
  (a trailing `\r` is trimmed from front-matter lines). A type-mismatch
  decode error (not a `toml.ParseError`) is parsed from its
  `toml: line N (last key ...): msg` text so the reported line is exact.
- `Severity` string type: `critical`, `important`, `minor` (with `Valid()`).
- `Finding{ Severity Severity; Path string; Line *int; Summary string }`
  (TOML `[[finding]]`, keys `severity`, `path`, `line`, `summary`). `Line`
  is nil when the key is absent; a non-nil value below 1 is a validation
  error (controller ruling). F6 adds `ID` and `[[declined]]`.
- `Report{ Status model.Status; FilesChanged []string; Tests string;
  Concerns []string; Findings []Finding; Body string }` (TOML keys `status`,
  `files_changed`, `tests`, `concerns`, `finding`).
- `Parse(name string, src []byte) (*Report, error)`;
  `ParseFile(path string) (*Report, error)`. Errors, exact text, each
  prefixed `<name>:<line>: ` (line of the offending key when known, else 1):
  - `missing front matter (first line must be +++)`
  - `unterminated front matter (no closing +++)`
  - `front matter: <toml decoder message>`
  - `unknown key <key>` (`md.Undecoded()`)
  - `missing status`
- `Validate(r *Report, role model.Role, allowed []model.Status) error`:
  writer roles (`implementer`, `fixer`) and reviewer roles
  (`plan_reviewer`, `task_reviewer`, `final_reviewer`, `refactor_reviewer`,
  `plan_consultant`) use different fields. Errors, exact text:
  - `status <s> not allowed for this step (allowed: <list>)` (`(allowed:
    none)` for an empty list)
  - `writer report has findings` / `reviewer report has <field>` for
    `files_changed`, `tests` or `concerns`
  - `writer report needs tests` (empty `tests` with status `done` or
    `done-with-concerns`)
  - `finding <n>: severity <s> is not critical|important|minor`
  - `finding <n>: missing path` / `missing summary` / `line must be >= 1`
    (a present `line` below 1, including 0)
  - `status pass with findings` (a `pass` report must have no findings);
    `status pass-minor needs a minor finding and no critical or important
    one`; `status fail needs a critical or important finding`
  - roles outside both sets (`controller`, `ui_text`, `ui_vision`) →
    `role <r> has no report schema`.
- `CitedPaths() []string`: sorted unique finding paths.
  `Has(sev Severity) bool`.
- Tests: one fixture per error above (asserting the exact message and line),
  a valid writer report, valid reviewer reports for `pass`, `pass-minor` and
  `fail`, a report with a body containing `+++` after the front matter
  (body kept as is), `CitedPaths` dedupe.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

---

## Follow-up fixes to committed tasks

Changes to code that is already committed. Each item is one small dispatch
(F1–F11: batch 4a; F13–F19: batches 4b, 4b2 and 4b3, in the order of the
batch table): it
names its files, the decision and the test. F12 (job tree RSS sampling) is
recorded in the progress ledger. Items in one batch touch disjoint packages
and may run in parallel (at most 3 at once); same-package items run in
table order. The
`internal/jobs` items live in Task 11's section as "Task 11 open round",
which starts after F1. Each item follows the global constraints and runs
only its own package tests.

### F1. Shared kernel lock package (from Task 10)

**Files:** Create `internal/flock/flock.go`, `internal/flock/flock_unix.go`,
`internal/flock/flock_windows.go`, `internal/flock/flock_test.go`; Modify
`internal/state/lock.go`, delete `internal/state/lock_unix.go` and
`internal/state/lock_windows.go`, Modify `internal/state/state_test.go`.

**Test:** `go test ./internal/flock/ ./internal/state/`

**Produces:** `flock.Lock`

- Move Task 10's lock helper unchanged in behaviour into
  `internal/flock` (imports nothing internal):
  `Lock(path string, timeout time.Duration) (unlock func(), err error)`:
  creates the file once (never removes it), per-path in-process
  `sync.Mutex`, `flock(LOCK_EX|LOCK_NB)` / `LockFileEx`, retry every 50 ms
  until `timeout`, then `flock: lock busy for <timeout> (another process
  holds <path>)`.
- `state` calls `flock.Lock(<run>/state.lock, lockTimeout)` and wraps the
  error as `state: ...`; `lockTimeout` stays a package variable.
- Tests: move the killed-holder and cross-process tests to `flock`
  (helper-process pattern); `state` keeps its concurrent `Update`,
  cross-process `Update` and error-release tests.

### F2. Literal pathspecs for file paths (from Task 1)

**Files:** Modify `internal/glob/glob.go`, `internal/glob/glob_test.go`,
`internal/gitx/gitx.go`, `internal/gitx/gitx_test.go`.

**Test:** `go test ./internal/glob/ ./internal/gitx/`

**Produces:** `glob.LiteralPathspec`

- `LiteralPathspec(path string) string` returns `":(literal)" + path`. File
  paths (declared files, `DiffNames` output, finding paths) use it; config
  patterns keep `ToPathspec`.
- `gitx` `pathArgs`: an argument that already starts with `:(` is passed
  unchanged; any other goes through `glob.ToPathspec`, as now.
- `glob.Match`: a pattern equal to the path, or to one of its leading
  directories, matches it before wildcard rules apply (git checks the
  literal name first; `:(glob)app/[id]/page.tsx` selects the file named
  `app/[id]/page.tsx`).
- Tests: `Match("app/[id]/page.tsx", "app/[id]/page.tsx")` is true;
  `TestPathspecMatchesGit` gains an `app/[id]/page.tsx` + `app/i/page.tsx`
  fixture; `DiffNames` with `LiteralPathspec("app/[id]/page.tsx")` lists
  only that file.

### F3. Config keys for admission and queueing; empty globs (from Task 2)

**Files:** Modify `internal/config/config.go`, `internal/config/defaults.toml`,
`internal/config/load.go`, `internal/config/config_test.go`.

**Test:** `go test ./internal/config/`

**Produces:** `config.Deadlines.QueueMinutes`, `config.Machine`

- `[deadlines] queue_minutes = 30` (`Deadlines.QueueMinutes int`, positive,
  layered like the other deadline fields).
- `[machine]` table, absent by default: `Machine{ MinFreeMB *int;
  MaxCPUPressure *float64 }` (TOML `min_free_mb`, `max_cpu_pressure`); each
  replaces only when its layer sets it; values must be positive
  (`max_cpu_pressure` ≤ 100). `Config.Machine Machine`.
- `Load` rejects an empty string in any glob list: `[classes]` entries,
  override `paths`, `modules.markers` (`<file>: <key>: empty pattern`),
  since the empty pattern means the whole tree.
- Tests: default `queue_minutes`; a repo layer overriding it; `[machine]`
  absent → nil fields; set → values; negative rejected; empty class glob
  rejected.

### F4. Plan problems carry task ids; clean paths at parse (from Task 4)

**Files:** Modify `internal/plan/plan.go`, `internal/plan/parse.go`,
`internal/plan/validate.go`, `internal/plan/plan_test.go`,
`internal/plan/testdata/*`.

**Test:** `go test ./internal/plan/ ./internal/batches/`

**Produces:** `plan.Problem`

- `Problem{ Tasks []model.TaskID; Msg string }` implements `error`
  (`Error()` returns `Msg`, unchanged text). `Validate` still returns
  `[]error`; every element is a `*Problem` naming the tasks in the order its
  message names them.
- `Parse` normalizes every `files` entry with `path.Clean`; an absolute
  path, a path that cleans to `.` or starts with `../`, or one containing
  `\` is a parse error naming `file:line`.
- Tests: each validation fixture asserts `Tasks`; `./a.go` parses as
  `a.go`; `../x.go` and `/abs.go` are errors; batches tests still pass.

### F5. `model.Step.Workers` and `model.RiskTag` (from Task 1)

**Files:** Modify `internal/model/model.go`, `internal/model/model_test.go`.

**Test:** `go test ./internal/model/`

- Add `Workers int` with JSON tag `workers,omitempty` to `model.Step`.
  Test: JSON round trip; zero omitted.
- `RiskTag` string type with constants `concurrency`, `process-control`,
  `security`, `parsing-semantics`, `cross-module-invariant`,
  `data-migration`, a `Valid() bool` method and `RiskTags()` returning them
  in this order (used in error messages). Test: each valid, `""` and
  `perf` invalid.

### F6. Report: declined items and finding ids (from Task 17)

**Files:** Modify `internal/report/report.go`, `internal/report/report_test.go`,
`internal/report/testdata/*`.

**Test:** `go test ./internal/report/`

**Produces:** `report.Declined`

- `Finding` gains `ID string` (TOML `id`, optional): re-reviews echo the id
  of an open finding they re-judge.
- `Declined{ Path, Reason string }` (TOML `[[declined]]`, both required);
  `Report.Declined []Declined`. Reviewers list what they declined to judge
  (spec §4.8). Validate errors, exact text: `declined <n>: missing path` /
  `missing reason`; `writer report has declined`.
- Tests: one fixture per new error; a reviewer report with ids and
  declined entries validates.

### F7. Metrics schema marker (from Task 15)

**Files:** Modify `internal/metrics/metrics.go`, `internal/metrics/metrics_test.go`.

**Test:** `go test ./internal/metrics/`

- `const Schema = "otel-genai-semconv-<version>"`, where `<version>` is the
  OpenTelemetry semantic-conventions release whose GenAI registry the
  implementer checks the four `gen_ai.*` names against (write the release
  and the check into the report). `Entry.Schema string` (`schema`);
  `Record` fills it. Test: the written line has `schema` equal to the
  constant.

### F8. Local-mode artifacts in the main checkout (from Task 1)

**Files:** Modify `internal/workspace/workspace.go`,
`internal/workspace/workspace_test.go`.

**Test:** `go test ./internal/workspace/`

- Extract `mainCheckout(root string) (string, error)` (bare check +
  `--git-common-dir` parent), used by `HistoryPath` (removes the
  `Dir(Dir(hist))` coupling).
- `ArtifactDir` in local mode uses `<main checkout>/.spindle/artifacts`
  (and `Ensure` there); commit mode is unchanged (`<root>/<a.Dir>`).
- Tests: local mode from a linked worktree lands in the main checkout;
  commit mode from a worktree stays in the worktree.

### F9. `risk` key in `spindle-task` (from Task 4; after F4 and F5)

**Files:** Modify `internal/plan/plan.go`, `internal/plan/parse.go`,
`internal/plan/validate.go`, `internal/plan/plan_test.go`,
`internal/plan/testdata/*`.

**Test:** `go test ./internal/plan/ ./internal/batches/`

**Produces:** `plan.Task.Risk`

- `Task.Risk []model.RiskTag`, decoded from the `risk` string array of the
  `spindle-task` block (absent = empty).
- Parse errors, exact text, at the block's line of the `risk` key
  (`name:line: `): `risk: unknown tag "<t>" (allowed: concurrency,
  process-control, security, parsing-semantics, cross-module-invariant,
  data-migration)`; `risk: duplicate tag "<t>"`.
- Validate (a `*Problem` naming the task): `task <id>: parent declares
  risk` (leaves declare, parents integrate; reading 1).
- Tests: a leaf with two tags; an unknown tag with its exact message and
  line; a duplicate tag; a parent with `risk`; no key → empty.

### F10. `[escalation.start]` config table (from Task 2; after F3 and F5)

**Files:** Modify `internal/config/config.go`, `internal/config/defaults.toml`,
`internal/config/load.go`, `internal/config/models.go`,
`internal/config/config_test.go`, `internal/config/testdata/*`.

**Test:** `go test ./internal/config/`

**Produces:** `config.Escalation`

- `[escalation.start]` maps a risk tag to a rung name; empty by default
  (every tag then starts one rung above the base, Task 13 `StartTier`).
  `Config.Escalation Escalation{ Start map[model.RiskTag]string }`; map
  entries merge key by key across layers, like the models tables.
- Validation, exact text: `escalation.start: unknown risk tag "<t>"
  (allowed: ...)` for a key outside `model.RiskTags()`; `escalation.start.<t>:
  rung "<r>" is not in the implementer ladder (<ladder>)` when the value is
  neither `advisor` nor a model named in the effective harness's
  `implementer` choice (`model` or `escalate_to`).
- `spindle models` prints one extra line per configured tag:
  `start <tag>: <rung> (<layer>)`; the golden updates.
- Tests: default empty; a user layer sets `security = "opus"` and a repo
  layer sets `concurrency = "sonnet"` (both kept); unknown tag; rung not in
  the ladder; `models` golden.

### F11. `risk` field on metrics entries (from Task 15; after F7)

**Files:** Modify `internal/metrics/metrics.go`, `internal/metrics/metrics_test.go`.

**Test:** `go test ./internal/metrics/`

- `Entry.Risk []string` (JSON `risk`, omitted when empty): the leaf's risk
  tags, filled by the engine for task steps. `metrics` stays free of
  `plan` and `config` imports. First-pass rates per risk tag and module
  come from these entries (bench and finishing read them; out of scope
  here). Test: an entry with two tags round-trips; an entry without tags
  has no `risk` key.

### F13. `platform-specific` risk tag; `[machine] systemd_scope` (from Task 1 / F5 and Task 2 / F3) — committed f444a62

**Files:** Modify `internal/model/model.go`, `internal/model/model_test.go`,
`internal/plan/plan_test.go`, `internal/plan/testdata/*`,
`internal/config/config_test.go`, `internal/config/testdata/*`.

**Test:** `go test ./internal/model/ ./internal/plan/ ./internal/config/`

- Add `RiskPlatformSpecific RiskTag = "platform-specific"` ("code paths
  that differ by OS, architecture or tool version and cannot all run on the
  dev host", spec §4.5). `RiskTags()` order: `concurrency`,
  `process-control`, `security`, `parsing-semantics`,
  `cross-module-invariant`, `platform-specific`, `data-migration`.
- The plan parser and config validation build their `(allowed: ...)` text
  from `RiskTags()`; only tests and fixtures holding the old six-tag text
  change. Tests: `platform-specific` valid; the exact allowed-list messages
  in plan and config tests list seven tags.
- Config: `[machine] systemd_scope` (bool, default false; `spindle init`
  sets it later when a systemd user session exists), read by F16c (which
  makes it `*bool`, user file only). Files:
  also `internal/config/config.go`, `internal/config/defaults.toml`,
  `internal/config/load.go`. Test: default false; a user layer sets true.
- `spindle models` prints, for every risk tag, its effective start rung on
  the effective implementer ladder (`start <tag>: <rung> (<layer or
  default>)`; an unlisted tag shows rung 1, so on a ladder without
  `advisor` it shows the next model; spec §4.5). The `models` golden
  updates. Also `internal/config/models.go`.

### F14. Run phase, alert, progress, question blocking, fixer clamp (from Task 13) — committed d395852

**Files:** Modify `internal/graph/graph.go`, `internal/graph/rules.go`,
`internal/graph/graph_test.go`, `internal/graph/control_test.go`,
`internal/graph/apply.go`, `internal/graph/apply_test.go`,
`docs/diagrams/item-lifecycle.d2` (the fixer clamp is a lifecycle-table
effect; regenerate the diagram with `go test ./internal/graph/ -update`).

**Test:** `go test ./internal/graph/`

**Produces:** `graph.RunPhase`, `graph.Run*` phase constants, `graph.Alert`,
`graph.Progress`, `Decision.Phase`, `Decision.Alert`, `Decision.Progress`

**Consumes:** `state.StepRecord.Blocks` (F15)

- `Decision` gains `Phase RunPhase`, `Alert *Alert`, `Progress Progress`.
- `RunPhase` (string; constants `RunPlanning` `planning`, `RunTasks`
  `tasks`, `RunFinal` `final`, `RunGates` `gates`, `RunFinishing`
  `finishing`, `RunFinished` `finished`): the stage of the earliest
  main-path rule (3–10, as `main()` numbers them) whose condition is not
  yet met; rules 3–5 are `planning`, 6–7 `tasks`, 8 `final`, 9 `gates`, 10
  `finishing`; plan errors (rule 2) and a missing plan are also `planning`;
  `Done` → `finished`. Control steps never set it.
- `Alert{ Kind, Step, Reason string }`, the most urgent nested state, by
  priority: `needs-you` (a ready `human/*` step, or a running `human/*`
  record, reason from `Step.Reason` or `StepRecord.Reason`), then `late` (a
  ready `chase/<id>` or a running `chase/<id>` record, or a
  `job-<id>/chase` whose reason is a missed deadline), then `queued` (a
  command step waiting on a queued job, reason = its `QueueReason`; a
  `job-<id>/chase` for a long queue also counts as `queued`). Within a
  kind, the first by step id. Nil when none. Compute it from the walker's
  state before `result()` drops `Waiting`.
- `Progress{ Done, Total int }`: one unit per planned step, equal weights
  (estimate weights come in order of work 7): `size-check`, `plan-review`,
  `batches`; per leaf `implement`, `code-check`, `review`, `commit`; per
  parent with an integration test its `check`; `final/review` in plan mode;
  `final/refactor` when code changed; one per configured gate of the
  current branch classes; `finish`. A unit is done when its latest record
  is current and passing (a committed leaf counts all four units). Fix
  rounds, chases and human steps are not units. `Total` may grow during a
  run (`final/refactor` once code changes, gates as branch classes appear);
  that is expected, and Task 19 caps percent at 99 before finish.
- Question blocking: every running `human/*` record appears in `Waiting` as
  `human/<id>: waiting for answer`. A step is held (in `Waiting` as `<step
  id>: waits for human/<id>`, never in `Ready`) when a running `human/*`
  record's `Blocks` names its id, or names a task id that is the step's
  task or an ancestor of it. Steps not held are emitted as before; a pending
  question never empties `Ready` on its own and never yields `human/stuck`.
- Fixer clamp (spec §4.5): a fix step's tier is clamped to the fixer
  ladder's last rung; "no rung left" means a failure on the fixer ladder's
  last rung.
- Tests: one case per phase (plan errors → `planning`); alert priority
  (needs-you over late over queued; first by id; a running chase record
  stays `late`; a queue chase is `queued`); progress counts on a fresh plan, after a commit, at
  finish; a question blocking task 2 holds task 2's steps while task 3's are
  ready; a question with no `Blocks` holds nothing; a fixer ladder shorter
  than the item's tier clamps.

### F15. State and workspace helpers for status and questions (from Tasks 1 and 10) — committed 7629768

**Files:** Modify `internal/state/state.go`, `internal/state/ledger.go`,
`internal/state/state_test.go`, `internal/workspace/workspace.go`,
`internal/workspace/workspace_test.go`.

**Test:** `go test ./internal/state/ ./internal/workspace/`

**Produces:** `state.WriteFileAtomic`, `StepRecord.Reason`,
`StepRecord.Blocks`, `StepRecord.Question`, `state.KindQuestion`,
`state.KindAnswer`, `(*state.Store).QuestionPath`, `(*state.Store).AnswerPath`,
`workspace.StatusFile`, `workspace.QuestionLog`

- `state.WriteFileAtomic(dir, name string, data []byte) error`: the existing
  private `writeAtomic`, exported; `save` calls it. On Windows the rename is
  retried 3 times at 20 ms before the error is returned (a reader may hold
  the file open).
- `StepRecord` gains `Reason string`, `Blocks []string`, `Question string`
  (JSON `reason`, `blocks`, `question`, each omitted when empty).
- Ledger kinds `KindQuestion` = `question` and `KindAnswer` = `answer`,
  appended to the render order after `note`.
- `QuestionPath(id string) string` = `questions/<id>.toml`;
  `AnswerPath(step string) string` = `answers/<FileName(step, 1)>.md`.
  Neither creates directories (callers `MkdirAll`).
- `workspace.StatusFile(root string) string` = `<root>/.spindle/status.json`
  (creates nothing); `workspace.QuestionLog(root string) (string, error)` =
  `Scratch(root)` + `questions.jsonl`.
- Tests: atomic write replaces a file and leaves no temp file; record JSON
  round trip with the new fields, empty omitted; ledger markdown golden
  with the two new kinds; path helpers.

### F16a. Process tags, owner, identity, guard, kill and sweep (from Task 11; after F12)

**Files:** Modify `internal/jobs/jobs.go`, `internal/jobs/command.go`,
`internal/jobs/jobs_test.go`, `internal/config/config.go`,
`internal/config/load.go`, `internal/config/config_test.go`, `go.mod`,
`go.sum` (adds `golang.org/x/sys`, for `unix.Prctl`, `unix.Getsid` and
`unix.SysctlRaw`); create `internal/jobs/tag.go`, `internal/jobs/tag_linux.go`,
`internal/jobs/tag_darwin.go`, `internal/jobs/tag_other.go`,
`internal/jobs/tag_test.go`.

**Test:** `go test ./internal/jobs/ ./internal/config/`

**Produces:** `jobs.Owner`, `jobs.ProcRef`, `jobs.TagProc`, `jobs.Selector`,
`jobs.StepEnd`, `jobs.Spare`, `jobs.Tagged`, `jobs.KillTagged`,
`jobs.SweepTagged`, `jobs.Unspared`, `jobs.SharedHelper`, `jobs.RunToken`,
`jobs.Job.Run`, `jobs.Job.Owner`, `jobs.Job.Leftovers`, `config.Processes`,
`config.SpareEntry`

Spec: §3.5 (process identity, sweep, spare list). Never select a process
for a kill by its name. Prior art: the user's `chrome-run` and
`chrome-reaper` (github.com/stanlrt/linux-configs/axi, MIT): owner-based,
never age-based; never signal the agent.

Final signatures (every consumer, Task 14 included, uses these; `jobs` does
not import `config`):

```go
func RunToken(root, runID string) string // "run-<runID>-<h>" or "scratch-<h>", h = first 12 hex of sha256(resolved root)
type Selector struct{ Run, Step, Job string }
type Spare struct{ Exe, Arg string }     // Arg optional: argv word substring
func Tagged(jobsDir string, sel Selector) ([]TagProc, error)
func KillTagged(jobsDir string, sel Selector, grace time.Duration) (int, error)
func SweepTagged(jobsDir, run string, steps map[string]StepEnd, runFinished bool, spare []Spare) (map[string]int, error)
func Unspared(procs []TagProc, spare []Spare) []TagProc

// config
type SpareEntry struct{ Exe, Arg string } // [[processes.spare]] exe = "...", arg = "..."
type Processes struct{ Spare []SpareEntry }
```

- Tag. `Start(jobsDir, run, step string, argv []string, dir, tree string,
  deadline time.Duration)` gains `run`, the run token: `RunCommand` passes
  `RunToken(root, <base name of workspace.CurrentRunDir, or "" outside a
  run>)`. `h` = first 12 hex of sha256 of
  `filepath.EvalSymlinks(filepath.Abs(root))` (on error, of the `Abs`
  path), so a root reached through a symlink gives the same token;
  `RunToken` returns `"run-<runID>-<h>"`, or `"scratch-<h>"` when `runID` is
  empty (a run id `scratch` cannot collide with the scratch token). The
  worktree hash keeps two worktrees with the same run id apart (spec
  §3.5). The only callers are `command.go` and `jobs_test.go`; Task 14
  does not call `Start`. The child's environment is the inherited one with
  `SPINDLE_RUN=<run>`, `SPINDLE_STEP=<step>` (empty without `--step`),
  `SPINDLE_JOB=<job id>` and `SPINDLE_OWNER=<pid>:<start token>`; inherited
  `SPINDLE_RUN`, `SPINDLE_STEP` and `SPINDLE_JOB` are replaced (a nested
  `spindle run`). `Start` sets the same four values on the supervisor
  command's environment as well (`SupervisorCommand`'s `cmd.Env`), so a
  nested job's supervisor carries its own job's tag, not the outer job's.
  `Job.Run`, `Job.Owner` (`"<pid>:<start>"`, empty when none) are stored.
- Owner. `Owner() (pid int, start string)`, computed in `Start` (the
  `spindle run` process), in order:
  1. `SPINDLE_OWNER` from the environment (a job started from inside a
     job), accepted when that pid is alive with that start token, else
     ignored;
  2. the pid in the harness owner variable (`CLAUDE_PID` for Claude Code;
     the list is a package variable `ownerVars`, extended by harness
     adapters later), accepted only when that pid is an ancestor of the
     current process (walk `/proc/<pid>/stat` field 4);
  3. the parent of the current process's session leader (`unix.Getsid(0)`,
     then that pid's parent);
  4. none.
  A candidate that is PID 1, or a process named `systemd` with the user's
  uid (the user manager), or a session leader that is the current process,
  gives none (`0, ""`); this name check only refuses an owner, it never
  selects a kill. No shell-name list. `start` is `ProcStart(pid)`. An owner
  is dead when its pid is gone or its start token differs. For a job with
  no owner, the job's own end (supervisor and child both gone) replaces
  the owner-dead clause: its tagged leftovers are swept once the job has
  ended, and never while the job is alive. Windows: none.
- `ProcRef{ PID int; Start string }`. `TagProc{ PID, PPID int; Start, Run,
  Step, Job, Owner, Exe string; Argv []string }` (`Exe` = resolved
  `/proc/<pid>/exe`; `Argv` from `/proc/<pid>/cmdline`, darwin
  `kern.procargs2`).
- `Tagged(jobsDir, sel)`: processes of the same uid that belong to the
  selection, judged from the job records in `jobsDir`. A selector with an
  empty `Step` and an empty `Job` is an error (`jobs: selector needs a step
  or a job`). A process belongs to job J when its environ holds
  `SPINDLE_JOB=<J>` and `SPINDLE_RUN=<run>`, or it is in J's `Leftovers`
  with the same start token, or (F16b) it descends from J's live supervisor
  or from a live leftover of J, or (F16c) it is in J's scope. A process
  belongs to step S when it belongs to a job of S (jobs listed from
  `jobsDir`) or its environ holds `SPINDLE_RUN=<run>` and
  `SPINDLE_STEP=<S>`. Own tags win: a process whose readable environ holds
  a `SPINDLE_JOB` other than J, or a `SPINDLE_RUN` other than the
  selection's run, is not J's, even when it is in J's `Leftovers` or
  descends from J's supervisor or leftover, and the descent walk does not
  pass through such a process (a nested job's supervisor and child belong
  to the nested job only). Linux reads `/proc/<pid>/environ` (unreadable entries
  skipped) and `/proc/<pid>/stat`; darwin reads
  `unix.SysctlRaw("kern.procargs2", pid)` (argv and env apart; never parse
  `ps eww`); windows returns an empty list and a nil error. Zombies are
  skipped.
- Hard guard. No function in this package signals the owner pid or any of
  its ancestors, or the current process or its ancestors, whatever the tags
  say; such a target is skipped and logged `refused to signal <pid> (owner
  or ancestor)`.
- Shared helpers. `SharedHelper{ Helper string; Users []string }`, a fixed
  built-in table of executable base names, initially `{Helper:
  "chrome_crashpad_handler", Users: ["chrome", "headless_shell",
  "chromium"]}` (shared when Chrome instances use one profile). In the
  sweep, a helper process whose step finished is spared while any live
  process of another unfinished step has one of `Users` as its executable
  base name. Names here only spare, never select.
- Spare list. `config.Processes{ Spare []SpareEntry }` from
  `[[processes.spare]]` tables (`exe` an absolute executable path, `arg`
  optional). `validate` rejects an entry whose `exe` is empty or not
  absolute (`processes.spare: exe must be an absolute path`). It is read
  only from the user file: `applyData` gets a `user bool` (true only for the `userConfigPath()` layer), and `apply` returns
  `processes: user config only` when `!user` and `processes` is defined
  (the error reads `<path>: processes: user config only`). Default empty.
  A process matches an entry when its `Exe` equals `Exe` and, when `Arg` is
  set, one of its `Argv` words contains `Arg` (a `java` daemon is named by
  its main class, not by the shared interpreter). A live descendant of a
  spared process (parent chain, start tokens re-checked) is spared on the
  same terms, so a spared build daemon's workers that serve a later step
  survive; `Unspared` and `SweepTagged` apply this rule alike. Entries only
  spare, never select. Callers convert `config.SpareEntry` to `jobs.Spare`.
- `Unspared(procs, spare)` drops processes that match a `spare` entry and
  every `SharedHelper` helper process. `Done` (Task 14) refuses only on
  what it returns; the sweep kills the spared processes at run end or when
  their owner dies.
- `KillTagged(jobsDir, sel, grace)`: SIGTERM each process of
  `Tagged(jobsDir, sel)` by PID (re-checking its start token, applying the
  guard, and skipping a process whose `SPINDLE_JOB` names an alive job
  outside the selection), waits up to `grace`, then SIGKILL; returns how many it signalled.
- `StepEnd{ Running bool; Ended time.Time }`. `SweepTagged(jobsDir, run,
  steps, runFinished, spare)`, never age-based. It lists the jobs in
  `jobsDir` and decides each job's liveness under that job's lock
  (`lockJob`), so a starting child is either not started or recorded. A
  process of an alive job is never killed, and neither is a process whose
  `SPINDLE_JOB` names an alive job in `jobsDir` (whatever `Leftovers` list
  it). Any other process of the run
  (env tag, or a leftover of an ended or lost job) is killed when:
  `runFinished`; or its step is in `steps` with `Running` false, no alive
  job of that step exists, its job's `Started` is before `Ended` (a process
  whose job record is missing uses its own start time: Linux field 22 plus
  `btime` from `/proc/stat`, darwin `kinfo_proc` `p_starttime`), and neither
  a `spare` entry nor the shared-helper rule spares it; or its owner is
  dead. `Job.Started` and `StepRecord.Ended` read the same wall clock. It
  returns kills per step (`""` for processes without a step).
- `StopCommand` gains `spindle stop --step <id>`: stops every alive job of
  that step, then `KillTagged(dirs[0], Selector{Run: <run token>, Step:
  id}, 5*time.Second)` (`dirs` from `jobDirs`).
- Tests (linux; darwin where possible; skipped elsewhere):
  - a job whose launcher runs `setsid sleep 300 &` and exits →
    `Tagged(dir, Selector{Run, Step})` finds the sleeper with its job and
    owner;
  - two jobs of one step: `Tagged(dir, Selector{Job: a})` excludes job b's
    processes; an empty selector is an error; `RunToken` of two roots with
    the same run id differ;
  - owner: `TestMain` gains a helper mode (`SPINDLE_TEST_PRINT_OWNER=1`)
    that prints `Owner()` and exits. Owner tests run it with an
    environment stripped of every `SPINDLE_*` variable and every
    `ownerVars` entry, then set only the variable under test (the
    development host runs tests under Claude Code, which sets
    `CLAUDE_PID`). With `CLAUDE_PID` set to an ancestor it wins; set to a
    non-ancestor it is ignored; started as `setsid sh -c 'flock <tmp>
    <test binary>'` it gets the session leader's parent, not `flock`; a
    session leader that is the process itself gives none; a stale
    `SPINDLE_OWNER` (dead pid) is ignored. Skip when `flock` or `setsid` is
    missing;
  - `SweepTagged`: kills a tagged process of an ended job that started
    before its step's record ended; spares a process of a re-run job
    started after the step's record ended; spares every process of an
    alive job, even with a dead owner; kills a process of an ended job with
    a dead owner; spares a spare-listed process (`Exe` plus `Arg`) until
    `runFinished`; a process with the same `Exe` but without the `Arg` word
    is killed; a spare-listed fake daemon that forks a child: after its
    step ends, both survive until `runFinished`;
  - `Unspared` drops a spare-listed process, its descendant and a helper,
    keeps the rest;
  - nested job: a job runs `sh -c '<test binary> run --step Y -- sleep
    300'` and exits; after its step ends, `SweepTagged` kills nothing of
    the alive inner job, and `KillTagged(dir, Selector{Run, Job: outer})`
    signals neither the inner supervisor nor the inner child;
  - `RunToken`: a symlink to a root and the root itself give one token;
    an empty run id gives `scratch-<h>`, run id `scratch` gives
    `run-scratch-<h>`;
  - ownerless scratch job, sweep with `steps` nil and `runFinished`
    false: its tagged leftover survives while the job is alive and is
    killed once the job has ended (supervisor and child both gone);
  - the guard refuses the owner pid and the test process;
  - a tagged `chrome_crashpad_handler` (fake process table) of a finished
    step is spared while another unfinished step has a live `chrome`, then
    killed; an untagged process with the same name survives;
  - `stop --step` kills a tagged leftover;
  - config: `[[processes.spare]]` in the user file loads; in a repo file
    it is the config error; an empty or relative `exe` is the config error
    `processes.spare: exe must be an absolute path`.

### F16b. Subreaper, reaping, leftovers and stop order (from Task 11; after F16a)

**Files:** Modify `internal/jobs/jobs.go`, `internal/jobs/proc_unix.go`,
`internal/jobs/proc_windows.go`, `internal/jobs/rss.go`,
`internal/jobs/tag.go`, `internal/jobs/tag_linux.go`,
`internal/jobs/jobs_test.go`, `internal/jobs/tag_test.go`.

**Test:** `go test ./internal/jobs/`

**Produces:** subreaper supervisor, `Job.Leftovers` filled, descendant
identity in `Tagged`, Stop's kill order.

- Subreaper (Linux): the supervisor calls `unix.Prctl(unix.PR_SET_CHILD_SUBREAPER,
  1, 0, 0, 0)` before starting the child, so double-forked and `setsid`
  descendants reparent to it.
- Reaping without racing the main child: on SIGCHLD the supervisor scans
  `/proc/*/stat` (the existing `readStat` and `zombie` helpers) for zombies
  whose parent is itself, other than the main child, and calls
  `Wait4(pid, WNOHANG)` on each. It never calls `Wait4(-1, ...)` while the
  main child runs. After `cmd.Wait()` returns it reaps the rest with
  `Wait4(-1, WNOHANG)` until 0 or ECHILD.
- Descendants: `Tagged` also returns live processes whose parent chain
  (`/proc/<pid>/stat` field 4) reaches an alive job's `SupervisorPID` with
  a matching `SupervisorStart`, or reaches a live leftover of the job (same
  start token; a browser kept as a leftover spawns renderers after its ref
  was recorded). This finds programs that rewrite their process title over
  their environment (Chrome through its wrapper script; measured on the
  development host, spec §12). The walk follows F16a's own-tags rule: it
  does not pass through a process carrying another job's `SPINDLE_JOB`.
- Sampler: with the subreaper, double-forked descendants reparent to the
  supervisor, not the child, so the sampler's descendant walk starts at the
  supervisor (`os.Getpid()`) and excludes the supervisor's own RSS. The
  walk also stops at a process carrying another job's `SPINDLE_JOB` (a
  nested job's supervisor), so a nested job's RSS is not counted twice.
- Leftovers: when the main child exits, the supervisor lists its remaining
  descendants and stores them as `Job.Leftovers []ProcRef` in the record
  (under the job lock, in the same update as the exit), then ends the job.
  It kills nothing: leftovers stay for `done` (refused while any unspared
  process of the step lives) and for the sweep.
- Stop and a deadline stop kill the job's own processes only, in order:
  the scope's `cgroup.kill` (F16c adds this step), the process group, live
  descendants, `Leftovers`, then `KillTagged(jobsDir, Selector{Run:
  rec.Run, Job: id}, 5*time.Second)`. Processes whose `SPINDLE_JOB` names
  another alive job (a nested `spindle run` whose supervisor reparented to
  this one; F16a tags that supervisor with its own job) are skipped.
- Tests (linux):
  - a child that double-forks a short grandchild and exits 3 records exit
    3 and a non-zero peak (no lost exit status);
  - the orphan of a `setsid` double-fork has the supervisor as parent
    (`/proc/<pid>/stat` field 4) while the job runs;
  - a job runs `sh -c 'setsid env -i sleep 300 & exit 0'`: the sleeper has
    no tag, yet after the job ends `Tagged(dir, Selector{Run, Step})` lists it
    through `Leftovers`;
  - a second job of the same step is untouched when the first ends;
  - Stop kills the job's descendants and leftovers and nothing of a sibling
    job or of a nested alive job (the outer Stop leaves the inner job
    alive);
  - a reparented double-forked grandchild that allocates 100 MB raises the
    job's `PeakRSSKB` above 100 MB.

### F16c. systemd scope and memory cap plumbing (from Task 11; after F16b and F13)

**Files:** Modify `internal/jobs/jobs.go`, `internal/jobs/rss.go`,
`internal/jobs/rss_linux.go`, `internal/jobs/rss_darwin.go`,
`internal/jobs/rss_other.go`, `internal/jobs/jobs_test.go`, `internal/config/config.go`,
`internal/config/load.go`, `internal/config/defaults.toml`,
`internal/config/config_test.go`; create `internal/jobs/scope_linux.go`,
`internal/jobs/scope_other.go`, `internal/jobs/scope_test.go`.

**Test:** `go test ./internal/jobs/ ./internal/config/`

**Produces:** `jobs.Job.MemoryMaxKB`, `jobs.Job.ScopeMode`, `jobs.Job.Scope`,
`jobs.Job.OOMKilled`, `config.Machine.SystemdScope` as `*bool`

- Config: `Machine.SystemdScope` becomes `*bool` (`nil` = probe at job
  start, `true` = probe and warn when the scope is unavailable, `false` =
  skip); the `systemd_scope` line leaves `defaults.toml`; a repo file that
  sets it is the config error `machine.systemd_scope: user config only`
  (the `user` flag of F16a's `applyData`). Test: unset → nil; a user
  layer sets true; a repo layer is an error.
- `Job` gains `MemoryMaxKB int64`, `ScopeMode string` (`auto`, `on`, `off`;
  empty = `off`), `Scope string` (the unit name, empty without a scope),
  `OOMKilled bool`. After `Admit` returns nil, `supervise` copies
  `snapshot.MemoryMaxKB` and `snapshot.ScopeMode` into the record inside
  `startChild` (under the job lock) and builds the child from them; today
  the snapshot is dropped. With `Admit` nil both stay zero (no scope).
  F17 sets them.
- Scope start (Linux, `ScopeMode` `auto` or `on`): resolve `argv[0]` with
  `exec.LookPath` (not found → exit 127 as today, no scope); probe the user
  manager once with `systemd-run --user --scope --quiet --unit <unit>-probe
  -- true` (5 s timeout). A failed probe means tag plus subreaper and one
  log line (`on` logs it as a warning). `systemd-run` exits 1 both when it
  fails and when the command exits 1, so the probe is the only failure
  test. The unit is `spindle-<first 8 hex of sha256(run token)>-<job id>`
  (job ids are `j[0-9a-z]+`, valid unit characters). The child argv is
  built as an argument list (no shell, no quoting): `systemd-run --user
  --scope --quiet --unit <unit> [-p MemoryMax=<MemoryMaxKB>K] -p
  MemorySwapMax=0 -p OOMPolicy=stop -- <absolute argv0> <args...>`
  (`MemoryMax` left out when `MemoryMaxKB` is 0). `Job.Scope` = the unit.
- While the job runs, the sampler (its inputs in `rss.go` gain the scope's
  cgroup path) also reads the scope's `memory.stat` (`anon`, `shmem`) and
  `memory.events` (`oom_kill`) on every sample and keeps the last values:
  the scope's cgroup is removed when its last process exits, so nothing can
  be read after exit (measured, spec §12). With a scope, `PeakRSSKB` =
  max(sampled tree RSS, max over samples of (`anon` + `shmem`) / 1024).
  `memory.peak` is not used: it counts page cache, so a job that reads
  many files would learn a peak of gigabytes.
- At exit: `systemctl --user show -p Result --value <unit>.scope`;
  `oom-kill`, or a sampled `oom_kill > 0`, sets `OOMKilled` and logs
  `oom-killed at <MemoryMaxKB> KB`. Then `systemctl --user reset-failed
  <unit>.scope` (a failed scope stays loaded until then). With
  `OOMPolicy=stop` an out-of-memory kill stops the scope and the main
  child exits 143, a signal exit with `Stopped` false, which reading 5
  already treats as an infrastructure exit; `OOMKilled` is for the log and
  the human question only.
- Stop writes `1` to `/sys/fs/cgroup<path>/cgroup.kill` only when `<path>`
  (the `0::` line of `/proc/<child pid>/cgroup`) ends in `/<unit>.scope`;
  otherwise it writes nothing (after a fallback the child's cgroup is the
  harness's own unit). Without `cgroup.kill` (Linux < 5.14): `systemctl
  --user kill --signal=SIGKILL <unit>.scope`. `Tagged` also returns the
  processes whose `/proc/<pid>/cgroup` path ends in `/<Job.Scope>.scope`.
- Tests: argv built without running systemd (absolute command, the three
  `-p` properties, `MemoryMax` omitted at 0); a failed probe falls back
  (fake `systemd-run` on `PATH` exiting 1); a cgroup path that does not end
  in the job's unit is never written (fake `/proc` and `/sys/fs/cgroup`
  roots); `MemoryMaxKB` and `ScopeMode` set by a test `Admit` reach the
  record; a fake cgroup dir with `anon 100M`, `shmem 50M` and a large
  `file` value gives a 150 MB peak; on a host with a user manager (skipped
  otherwise), a 300 MB allocation under a 50 MB cap ends with exit 143 and
  `OOMKilled`.

### F17. Memory cap from admission (from Task 18; after F16c)

**Files:** Modify `internal/admit/admit.go`, `internal/admit/admit_test.go`.

**Test:** `go test ./internal/admit/`

**Consumes:** `jobs.Job.MemoryMaxKB`, `jobs.Job.ScopeMode` (F16c),
`config.Machine.SystemdScope` (F16c)

- Containment and admission are one mechanism (spec §3.5). `tryAdmit`
  returns the admitted `*Cost` and `Sample` with its verdict; `Wait`
  passes them back to `admitJob`, which before returning nil sets
  `j.MemoryMaxKB` = max(1.5 × the learned peak, the peak + 512 MB) of the
  command (or its family), clamped to `MemTotalKB − Floor`; a family with
  no history gets `MemTotalKB − Floor`; zero when total memory is unknown.
  The clamp uses total memory, not available memory: admission, not the
  cap, protects current free memory. A never-fits job admitted to run
  alone gets `MemTotalKB − Floor`; when its peak exceeds that, the scope's
  out-of-memory kill is intended (otherwise earlyoom picks a victim), and
  reading 5 asks the human after 2.
- `admitJob` sets `j.ScopeMode` from the loaded config:
  `Machine.SystemdScope` nil → `auto`, true → `on`, false → `off`. When the
  admission layer is broken (the "starting without admission" paths), both
  fields stay zero.
- Tests: known peak 1 GB → 1.5 GB; known peak 200 MB → 712 MB; clamp at
  total − floor; a never-fits job → total − floor; unknown family → total −
  floor; unknown host memory → 0; the three `ScopeMode` mappings.

### F18. Per-leaf readiness instead of the batch barrier (from Task 13; after F14)

**Files:** Modify `internal/graph/rules.go`, `internal/graph/graph.go`,
`internal/graph/graph_test.go`, `internal/batches/batches.go`,
`internal/batches/batches_test.go`; create
`internal/graph/schedule_test.go`.

**Test:** `go test ./internal/graph/ ./internal/batches/`

**Produces:** `batches.Deps`

**Consumes:** `plan.Plan` (leaf `Files`, `Produces`, `Consumes`),
`batches.Result` (unchanged)

Spec: §3.3 step 3.

- `batches.Deps(p *plan.Plan) map[model.TaskID][]model.TaskID`: the
  producer/consumer loop now inside `Compute` (which calls it), each list
  in plan order. The graph uses it for readiness, the `Waiting` producer
  line and the chain length; it never re-derives edges.
- Rule 6 no longer walks "the current batch". For each uncommitted leaf,
  these checks apply in this order:
  - a leaf with `Replan` set gets its `task-<id>/replan` step first, before
    any readiness gate (as `leaf()` does today);
  - the producer gate applies only to emitting a leaf's first implement
    step: every leaf producing a symbol it consumes (`batches.Deps`) must
    be committed. A leaf that already has an implement record proceeds
    through check, review and commit whatever its producers' state (they
    were committed at dispatch; a replan that adds a producer must not
    freeze it);
  - the file mutex: a leaf without an implement record does not start
    while a *running* leaf declares a file it declares. A leaf is running
    when it has an implement record and is not committed; a running
    `parent-<id>/fix-<n>` step holds the files of its `Scope` (the union of
    its children's files) the same way. File overlap is a dispatch-time
    mutex, not a layer: when two leaves that share a file are both ready
    and neither is running, only the first in the ready order (next bullets:
    longest chain, then plan order, even when that reverses plan order;
    user decision) starts; the other is in `Waiting` as
    `task-<id>: waits for task-<other> (shared file <path>)`, first shared
    path in sorted order.
- A leaf held by the producer gate is in `Waiting` as `task-<id>: waits for
  task-<producer> (consumes <symbol>)`, first missing producer in plan
  order only.
- Ready leaves are ordered deterministically: longest remaining dependency
  chain first (the number of uncommitted leaves on the longest
  produce/consume path from the leaf, itself included), then plan order
  (`Plan.Leaves()` order). `Ready` keeps that order.
- Rule 5 still runs `batches` (it validates edges and gives `spindle
  batches` its display). `RunState.Batches` becomes informational: no rule
  reads it; `CurrentBatch` is unused. Task 19 keeps showing `batch` from
  `RunState.Batches`.
- Same guarantees as before: producers are committed before a consumer's
  first implement, and running leaves have disjoint files.
- Tests:
  - a slow leaf in layer 1 does not delay an unrelated layer-2 leaf whose
    producer committed;
  - a consumer waits until its producer commits, with the `Waiting` line;
  - two file-overlapping ready leaves run one at a time (the second starts
    once the first commits);
  - critical-path tie-break: of two ready leaves, the one heading the
    longer chain comes first; equal chains follow plan order;
  - two ready leaves share `x.go` and the later one in plan order heads the
    longer chain: the later one starts first, the earlier one waits with
    the shared-file line;
  - after a replan adds a producer of a symbol an in-flight leaf consumes,
    sharing one file with it, the in-flight leaf still gets its review and
    commit, and the new producer starts after that commit;
  - a promoted leaf whose producer is uncommitted still gets its replan
    step;
  - a running `parent-<id>/fix-<n>` step holds its `Scope` files;
  - `batches.Deps` lists edges in plan order and `Compute` is unchanged;
  - quick mode (one leaf) is unchanged.

**F18 fix round (spec-review-5 M1–M4).** These amend the rules above. The
fix round applies them to the implementation under review:

- M1, the file mutex is greedy: walk the ready leaves in ready order. A
  leaf starts unless a running leaf, or a leaf already started earlier in
  this walk, declares one of its files. Test: ready leaves A, B, C in that
  order, where A and B share `x.go`, B and C share `y.go`, and A and C are
  disjoint. A and C start; B waits.
- M2, the `<symbol>` in `task-<id>: waits for task-<producer> (consumes
  <symbol>)` is the first entry of the consumer's `Consumes` that the
  producer's `Produces` holds.
- M3, a leaf is running when it is not committed and has a live
  `task-<id>/implement` or `task-<id>/fix-*` record, or an `ItemState`
  with a `BaseTree`. A `chase stopped` that drops the implement record
  therefore keeps the leaf's files held. Test: after the implement record
  is dropped, a leaf that shares one of its files still waits.
- M4, a `parent-<id>/fix-<n>` step is not emitted while a running leaf
  declares a file of its `Scope`. It is in `Waiting` with the shared-file
  line. Test: a running leaf that shares a file with a parent's `Scope`
  holds back that parent's fix step.

**F18 fix round 2 (applied in code):** a leaf that has writer work (a live
or archived `implement`/`fix-*` record, or a `BaseTree`) skips the producer
gate. A task dropped from the plan holds no files. When Ready is empty and
nothing is in flight (no live running non-command record, no alive job),
Decide emits `human/stuck` with "blocked by: <waiting lines>" naming each
file hold and awaited producer; a pending question or an alive job is in
flight and does not trigger it.

### F19. `AnswerPath` takes the attempt (from Task 10 / F15) — committed c1874d8

**Files:** Modify `internal/state/state.go`, `internal/state/state_test.go`.

**Test:** `go test ./internal/state/`

**Produces:** `(*state.Store).AnswerPath(step string, attempt int) string`

- `AnswerPath(step, attempt)` = `answers/<FileName(step, attempt)>.md`, so
  a re-emitted human step (a second `human/job-<step>`) keeps the earlier
  answer. No caller exists yet (Task 14 is the first).
- Test: attempt 1 and attempt 2 give different paths; `/` maps as
  `FileName` does.
