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
  `func init() { cli.Register(<pkg>.<Name>Command()) }`. Implementers do not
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

UI checks, CI watching, forge adapters, executors other than the shared tree,
harness detection (`spindle init`), installer, templates and skills (order of
work 3–6), rulings classification (§4.7, needs structured reports from step
3), estimates (`spindle status` ETA), the run-flag config layer (§6), and the
schema/infra final checks of §3.3 step 5 (configure them as class gates until
then). Harness capabilities that this slice needs (advisor, resume) come from
config keys with safe defaults.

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
   lost job records no result; its step is emitted again.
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
9. **Plan review re-runs once after `fixed`.** A `fixed` result makes the
   engine re-parse the plan, re-run the size check and emit the plan review
   once more. The second plan review's `fixed` counts as passing.
10. **Reports carry the result.** Agent reports are markdown with TOML front
    matter (Task 17). `spindle done` reads the step's report; the status
    argument is optional and, when given, must match the front matter. A
    missing or invalid front matter is rejected. Steps with role
    `controller`, and human, control and finish steps, have no report and
    take the status argument. A review's stamp scope is the set of paths its
    findings cite; a review with no findings is scoped to the task's files
    (spec §3.4).
11. **Plan drift is detected.** `RunState.PlanHash` is the sha256 of the plan
    file. The engine copies the plan to `runs/<id>/plans/plan-<n>.md` at
    start and after each replan. When `next` sees a different hash, it
    copies the plan again, logs a `plan-drift` ledger event, and re-runs
    validation, size check and plan review (committed items are kept).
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
    committed. Quick mode never writes artifacts: `spindle start --quick`
    copies the one-task plan to `runs/<id>/plans/plan-1.md` and runs from
    that copy, never committed (finishing puts it in the PR body later, out
    of scope).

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
  scratch/              review packages, briefs, temp indexes and jobs made outside a run
  artifacts/<date>-<type>-<slug>/  spec.md and plan.md (plan mode, [artifacts] mode = "local")
  runs/<run-id>/
    state.json          RunState (below), written atomically
    ledger.jsonl        append-only events: {time, kind, step, task, text}
    plans/plan-<n>.md   copy of the plan at start (n=1) and after each replan or drift
    briefs/<step>.md    input files written for agent steps
    reports/<step>.md   reports agents write (TOML front matter, Task 17)
    packages/<step>.md  review packages
    jobs/<job-id>.json  job records (written by the supervisor)
    jobs/<job-id>.log   job stdout+stderr

<main checkout>/.spindle/history/   (survives worktree removal; workspace.HistoryDir)
  metrics.jsonl         one JSON object per finished step, all runs (Task 15)
  runs/<run-id>.json    compact run summary written at finish (Task 15)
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
`chase/<step id>`, `human/<topic>`, `finish`.

## Batches

| Batch | Tasks |
|---|---|
| 1 | 1 |
| 2 | 2, 3, 4, 7, 10, 11, 12, 17 |
| 3 | 5, 6, 8, 15 |
| 4 | 9, 13, 16, 18 |
| 5 | 14 |

No batch has two tasks writing the same internal package. Several tasks add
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
`(*gitx.Repo).DiffNames`, `(*gitx.Repo).DiffQuiet`,
`(*gitx.Repo).DiffNumstatLines`, `gitx.SnapshotCommand`, `glob.Match`,
`glob.ToPathspec`, `workspace.Ensure`, `workspace.Scratch`,
`workspace.CurrentRunDir`, `workspace.HistoryDir`, `workspace.Artifacts`,
`workspace.ArtifactDir`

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
- `internal/glob` (imports nothing internal):
  - `Match(pattern, path string) bool`: slash-separated, repo-relative.
    Patterns are anchored at the repo root. `**` as a whole segment matches
    zero or more segments; `*` and `?` match within one segment
    (`path.Match` per segment). So `*.md` matches root files only,
    `**/*.md` matches at every depth, `docs/**` matches everything under
    `docs/`. These are git's `:(glob)` pathspec semantics.
  - `ToPathspec(pattern string) string`: `":(glob)" + pattern` when the
    pattern contains `*`, `?` or `[`; else the pattern unchanged.
  - Tests: each rule above, including `**` matching zero segments and `*`
    not matching across `/`.
- `internal/workspace` (imports only `model`; the single source of
  `.spindle` paths, like legacy `sdd-workspace`):
  - Constants `Dir = ".spindle"`, `CurrentFile = "current"`.
  - `Ensure(root string) (string, error)`: creates `<root>/.spindle/` and
    writes its `.gitignore` (`*\n`) every call; returns the absolute dir.
  - `Scratch(root string) (string, error)`: `Ensure`, then creates and
    returns `.spindle/scratch/`.
  - `CurrentRunDir(root string) (dir string, ok bool, err error)`: reads
    `.spindle/current`; `ok` is false when the file is missing; returns
    `.spindle/runs/<id>/`.
  - `HistoryDir(root string) (string, error)`: runs
    `git -C <root> rev-parse --path-format=absolute --git-common-dir`
    itself (`os/exec`; this package does not import gitx), takes the
    parent directory as the main checkout, calls `Ensure` there, and
    creates and returns `<main>/.spindle/history/`. A bare repository
    (`git rev-parse --is-bare-repository` true) is an error.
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
    stdout (untrimmed), wraps stderr into the error.
  - `func (r *Repo) Git(ctx context.Context, args ...string) (string, error)`:
    `Run` with no env, stdout trimmed.
  - Helpers: `HeadTree`, `CurrentBranch` (empty when detached),
    `DiffNames(ctx, a, b string, paths ...string) ([]string, error)`,
    `DiffQuiet(ctx, a, b string, paths ...string) (bool, error)` (true when
    equal), `DiffNumstatLines(ctx, a, b string, paths ...string) (int, error)`.
    Each path is passed to git through `glob.ToPathspec`.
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
- Create: `internal/state/ledger.go`
- Create: `internal/state/state_test.go`
- Create: `internal/state/testdata/*`
- Create: `cmd/spindle/cmd_ledger.go`

**Test:** `go test ./internal/state/`

**Produces:** `state.Store`, `state.Open`, `state.Active`, `state.NewRun`,
`state.ErrNoRun`, `state.RunState`, `state.StepRecord`, `state.ItemState`,
`state.FileName`, `(*state.Store).Load`, `(*state.Store).Update`,
`state.LedgerEvent`, `(*state.Store).AppendLedger`,
`(*state.Store).ReadLedger`, `state.RenderLedgerMarkdown`,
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
  []string; PlanHash string; PlanVersion int; Answers map[string]string }`.
  `StartDirty` = paths dirty when the run started (excluded from the
  clean-tree check at finish). `PlanHash` = hex sha256 of the plan file;
  `PlanVersion` = the highest `plans/plan-<n>.md` copy.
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
  takes the lock, loads, calls `fn`, writes atomically (temp file in the same
  dir + `os.Rename`), releases. `fn` error → nothing written.
- Lock (`lock.go`): `os.Mkdir(<run>/lock)`; the holder writes `pid` and
  start time inside; waiters retry every 50 ms up to 10 s. On unix, a lock
  whose pid is not alive (`os.FindProcess` + signal 0) is broken at once; on
  windows, where liveness is unknown, a lock older than 60 s is broken. Log
  one line to stderr when breaking a lock.
- Ledger (`ledger.go`): `LedgerEvent{ Time time.Time; Kind, Step string;
  Task model.TaskID; Text string }` with JSON keys `time`, `kind`, `step`,
  `task`, `text`. Kind constants: `escalation`, `promotion`, `consultant`,
  `minor`, `replan`, `plan-drift`, `commit`, `note`.
  `AppendLedger(ev LedgerEvent) error` appends one JSON line to
  `ledger.jsonl` (`O_APPEND`, single write; zero `Time` filled with now).
  `ReadLedger() ([]LedgerEvent, error)`.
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
- Tests: round trip; concurrent `Update` from 8 goroutines incrementing a
  counter ends at 8; `fn` error leaves file unchanged; a lock with a dead pid
  is broken at once; `NewRun` writes `.gitignore` and `current`; `Active`
  returns `ErrNoRun` without `current`; ledger append and read back;
  ledger markdown golden; `ledger --md` command output.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 11: Jobs: `run`, `jobs`, `stop`, `logs`

Spec: §3.5, D15.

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
`jobs.SupervisorCommand`, `jobs.List`, `jobs.Get`, `jobs.Stop`,
`jobs.Alive`, `jobs.State`, `jobs.RunCommand`, `jobs.JobsCommand`,
`jobs.StopCommand`, `jobs.LogsCommand`, `jobs.SuperviseCommand`

**Consumes:** `gitx.Open`, `(*gitx.Repo).Snapshot`, `workspace.Scratch`,
`workspace.CurrentRunDir`, `cli.Command` (does not import state)

Decisions:

- `Job{ ID, Step string; Argv []string; Dir string; Tree string;
  SupervisorPID, PID, PGID int; SupervisorStart, ChildStart string;
  Started time.Time; Deadline time.Time; Ended *time.Time; ExitCode *int;
  Stopped bool; Log string }` stored as `<jobsDir>/<id>.json` (atomic
  writes). Every write is read-modify-write under `<jobsDir>/<id>.lock`
  (`os.Mkdir`, retry 50 ms up to 5 s), so `Stop` and `Supervise` never drop
  each other's fields. ID: `j<unix-millis-base36>`.
- `var SupervisorCommand func(jobsDir, id string) (*exec.Cmd, error)`; its
  default resolves `os.Executable()` and returns
  `exe __supervise <jobsDir> <id>`. Production code never reassigns it.
- `Start(jobsDir, step string, argv []string, dir, tree string, deadline
  time.Duration) (*Job, error)`: writes the record, starts
  `SupervisorCommand(jobsDir, id)` detached (unix: `Setsid`; windows:
  `CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS`) with stdin from
  `/dev/null` (or `NUL`), records `SupervisorPID` and `SupervisorStart`,
  and returns at once.
- `Supervise(jobsDir, id string) int` (hidden command `__supervise`,
  `SuperviseCommand()`): starts the child (`Setpgid` on unix) with
  stdout+stderr to `<id>.log`, records `PID`, `PGID` and `ChildStart`,
  waits, records `Ended` and `ExitCode` (signal exit → 128+signal).
- Process start time `procStart(pid)`: linux: field 22 of
  `/proc/<pid>/stat`; darwin/bsd: `ps -o lstart= -p <pid>`; windows: empty.
  `Alive(job)`: no `Ended`, and the supervisor pid is alive with the same
  `SupervisorStart` (pid reuse guard).
- `State(job Job, now time.Time) string`: `running`, `exit N`, `stopped`,
  `deadline missed` (alive past `Deadline`), or `lost` (no `Ended` and the
  supervisor is gone).
- `Stop(jobsDir, id string) error`: only through the recorded PGID/PID, and
  only when the child's start time still equals `ChildStart`: unix SIGTERM
  to `-PGID`, wait up to 5 s, then SIGKILL `-PGID`; windows
  `taskkill /T /F /PID <PID>`. Sets `Stopped`. Already ended → no-op.
  No code path uses `pkill`, `killall` or process-name matching; add a test
  that greps the package sources for those words and fails if found.
- Commands (`command.go`):
  - `RunCommand()`: `spindle run [--step ID] [--deadline 20m] -- CMD...`:
    jobs dir is `<run dir>/jobs/` when `workspace.CurrentRunDir` reports a
    run, else `<scratch>/jobs/`; tree = `(*gitx.Repo).Snapshot`. Prints
    `job <id> started (pid <n>), log <path>`.
  - `JobsCommand()`: `spindle jobs [--json]`: id, step, state, age,
    command.
  - `StopCommand()`: `spindle stop <job-id>`; `LogsCommand()`:
    `spindle logs <job-id> [--tail N]`.
  - `cmd_run.go` registers `RunCommand` and the hidden `SuperviseCommand`;
    `cmd_jobs.go` registers `JobsCommand`, `StopCommand`, `LogsCommand`.
- Tests (unix only, `//go:build unix`) use the helper-process pattern of the
  stdlib `os/exec` tests; no test builds `cmd/spindle`. `TestMain` checks
  `SPINDLE_TEST_SUPERVISE=1`: when set, it calls `Supervise` with the last
  two args and exits with its result, running no tests; otherwise it points
  `SupervisorCommand` at `os.Args[0] -test.run=^$ -- <jobsDir> <id>` with
  that variable in the env, then runs the tests. Temp dirs in `TestMain` use
  `os.MkdirTemp` and are removed after `m.Run()`. Cases: run
  `sh -c 'exit 3'` → exit code 3 recorded; a `sleep 30` job is alive, `Stop`
  ends it and its child (spawn `sh -c 'sleep 30 & wait'`, assert both pids
  gone) and `Stopped` survives the supervisor's final write; deadline missed
  reported; pid reuse guard (fake record with a live pid and wrong
  `SupervisorStart` → not alive); a record whose supervisor is gone →
  `lost`.

- [ ] Write tests; fail; implement; pass. Ensure no test leaves a process running (check in a `t.Cleanup`).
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

- `Stamp{ Tree string; Scope []string }` (scope = paths or globs; empty =
  whole tree).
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
`graph.Apply`

**Consumes:** `state.RunState`, `state.StepRecord`, `state.ItemState`,
`plan.Plan`, `config.Config`, `(*config.Config).ModelFor`,
`(*config.Config).Ladder`, `sizecheck.Verdict`, `batches.Result`,
`jobs.Job`, `pathclass.CodeChanged`, `report.Report`, `report.Severity`,
`(*report.Report).Has`, `state.LedgerEvent`, `model.*`

Decisions:

- No I/O in this package. `Input{ Run *state.RunState; Plan *plan.Plan;
  Cfg *config.Config; Now time.Time; Stale map[string]bool (step id →
  stale, computed by the engine via stamping); BranchClasses
  map[string][]string; Jobs []jobs.Job; JobAlive map[string]bool;
  JobStale map[string]bool (job id → stale: `Job.Tree` vs the current
  snapshot within the job's step scope); LeafChecks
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
  cfg *config.Config) []state.LedgerEvent`: the only code that changes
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
     - every alive job past its deadline → `job-<id>/chase` (kind control,
       statuses `stopped`);
     - every alive job with `JobStale[id]` → `job-<id>/stop` (kind control,
       statuses `stopped`, reason `stale`);
     - a command step whose job (`Job.Step == step id`) is alive → `Waiting`,
       never `Ready`;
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
     earlier batches is committed). A committed leaf is terminal: no rule in
     6 fires for it; the final reviews own later changes to its files. A
     writer record that ended after the item's latest review or check record
     supersedes that record (the stale-or-superseded check runs before the
     `fail` → fix rule). By item state:
     - `Items[id].Replan != ""` → `task-<id>/replan` (kind agent, role
       controller, statuses `replanned`, reason = `Replan`).
     - no implement attempt → agent `task-<id>/implement` (role
       implementer, template `implementer`, statuses the writer set). Model:
       rung `Items[id].Tier` of `Ladder`; on the `advisor` rung `Model` is
       the ladder's base model (rung 0) and `Advisor` is true.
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
     pass → auto `final/commit-<wave>`. `FixWaves > max_fix_waves` →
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
  job deadline → chase step; a late agent step → `chase/<step id>`; a
  command step with an alive job is waiting, not ready; a dirty tree blocks
  `finish`; never an empty decision.

- [ ] Write the table tests; fail; implement; pass.
- [ ] Write your report.

### Task 18: Admission control (machine headroom)

Spec: §3.5 (admission).

**Files:**
- Create: `internal/admit/admit.go`
- Create: `internal/admit/host_linux.go`
- Create: `internal/admit/host_darwin.go`
- Create: `internal/admit/host_windows.go`
- Create: `internal/admit/host_other.go`
- Create: `internal/admit/admit_test.go`
- Create: `cmd/spindle/cmd_admit.go`

**Test:** `go test ./internal/admit/`

**Produces:** `admit.Host`, `admit.Sample`, `admit.Cost`, `admit.Decide`,
`admit.Wait`, `admit.Record`, `admit.Costs`

**Consumes:** `jobs.Job` (fields `Signature`, `PeakRSSKB`, `CPUSeconds`,
hooks `jobs.Admit`, `jobs.OnExit`), `workspace.HistoryDir`

Decisions:

- Boundary: the engine on each host decides only whether a command starts
  now. Agents shape commands (framework worker flags, test scoping). Users
  configure nothing; `[machine]` holds only optional overrides
  (`max_cpu_pressure`, `min_free_mb`), both absent by default.
- `Sample{ Cores int; Load1 float64; MemAvailableKB int64;
  CPUPressure10 float64 (PSI some avg10, -1 if unknown);
  MemPressure10 float64 }`. `Host() (Sample, error)`: linux reads
  `/proc/loadavg`, `/proc/meminfo` (`MemAvailable`), `/proc/pressure/cpu`
  and `/proc/pressure/memory` (missing PSI → -1); darwin uses
  `sysctl -n hw.ncpu vm.loadavg` and `vm_stat` (free+inactive pages ×
  page size); windows uses `GlobalMemoryStatusEx` via stdlib `syscall`
  (`kernel32.dll` lazy proc) and `runtime.NumCPU`, load unknown (-1);
  other OS: cores only, rest -1.
- `Cost{ Signature string; PeakRSSKB int64; CPUSeconds float64; Runs int }`.
  History file `<HistoryDir>/costs.jsonl`, one line per finished job.
  `Record(histDir string, j *jobs.Job) error` appends; `Costs(histDir)
  (map[string]Cost, error)` folds lines per signature keeping the max
  peak RSS of the last 5 runs and their median CPU seconds.
- `Decide(s Sample, c *Cost, running int) (ok bool, reason string)`, pure:
  - unknown cost (`c == nil`): ok only when `running == 0` (no other
    spindle heavy job on this host); reason `unknown cost, running alone`.
  - known cost: ok when `MemAvailableKB - PeakRSSKB*1.2 > 256 MB` and CPU
    is not saturated: `CPUPressure10 < 40` when PSI is known, else
    `Load1 < Cores` when load is known, else ok.
  - reason strings carry the numbers, e.g.
    `need 1.1 GB, have 0.4 GB` / `cpu pressure 62% >= 40%`.
- "running" = spindle jobs on this host with state running: counted from
  a host-wide directory `$XDG_RUNTIME_DIR/spindle/running/` (fallback
  `os.TempDir()/spindle-<uid>/running/`), one file per running job named
  `<pid>-<job id>` and removed on exit; entries whose pid is dead are
  ignored and deleted. This is the only cross-repo shared state.
- `Wait(ctx, histDir string, j *jobs.Job) error`: polls `Host` every 2 s,
  writes the latest reason into the job record field the queue reports,
  returns nil when `Decide` is ok (and registers the running file), or
  `ctx.Err()`. Never gives up on its own; the engine shows the reason.
- `cmd_admit.go`: `init()` sets `jobs.Admit` to call `Wait` with the
  current repo's `HistoryDir`, and `jobs.OnExit` to call `Record` and
  remove the running file. Errors from Record are written to the job log,
  never fatal.
- Tests: `Decide` table (unknown alone / not alone, RAM short, PSI high,
  PSI unknown with load high and low, all unknown); `Costs` folding
  (last-5 max, median); linux `Host` parses fixture files through an
  injectable root path; running-dir stale-pid cleanup; `Wait` with a fake
  `Host` that flips to ok.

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

**Test:** `go test ./internal/engine/ ./cmd/spindle/`

**Produces:** `engine.Start`, `engine.Next`, `engine.Done`, `engine.Check`,
`engine.Options`, `engine.DoneOpts`, `engine.StartCommand`,
`engine.NextCommand`, `engine.DoneCommand`, `engine.CheckCommand`,
`engine.NewCommand`, `engine.PlanCheckCommand`

Lock discipline: `Next` and `Done` never hold the state lock during slow
work (snapshots, review packages, commits, brief writing). Pattern: load
under the lock, release, do the work, then re-acquire and apply the result
only if `state.json` is unchanged since the load (compare a `Version`
counter in `RunState`, incremented by every `Update`); on a mismatch,
recompute once, then fail with a clear error. A test runs `Next` and `Done`
concurrently and asserts neither hits the lock timeout.

Agents never pick artifact paths (spec §1.1 principle 1):

- `spindle new <type> <slug>` (`new.go`): validates type (`model.ChangeType`)
  and slug (`model.ValidSlug`), computes the directory with
  `workspace.ArtifactDir` from the loaded config's `[artifacts]` (commit
  mode: `<dir>/<YYYY-MM-DD>-<type>-<slug>/`; local mode:
  `.spindle/artifacts/<YYYY-MM-DD>-<type>-<slug>/`), creates it, and prints
  two lines: `spec: <abs path>/spec.md` and `plan: <abs path>/plan.md`.
  It creates no files inside. `--json` prints `{"dir","spec","plan"}`.
  Uses `Options.Now` for the date. Tests: both modes, `-2` suffix on a
  collision, invalid type/slug exit 2.
- `spindle plan check <plan.md>`: `plan.ParseFile` + `Validate` with limits
  from config + `sizecheck.Leaf` on every leaf; prints every problem as
  `file:line: message` (or `ok: N tasks, M leaves`), exit 3 on any problem.
  The writing-plans skill runs it before `spindle start`. Tests: a valid
  fixture, a fixture with a parse error, one with a validation error, one
  with a failing leaf.

**Consumes:** everything above: `state.*`, `graph.Decide`, `graph.Apply`,
`plan.*`, `config.Load`, `sizecheck.*`, `batches.Compute`, `jobs.*`,
`stamp.Stale`, `pathclass.Classify`, `review.Brief`, `review.BuildPackage`,
`gitx.*`, `workspace.*`, `report.ParseFile`, `report.Validate`,
`(*report.Report).CitedPaths`, `metrics.Record`, `metrics.WriteRunSummary`
(Task 15), `cli.Command`

Decisions:

- `Options{ Now func() time.Time }` (nil `Now` = `time.Now`) is the last
  parameter of every exported function, so tests control deadlines and run
  ids.
- `Start(ctx, repoRoot, planPath string, quick bool, label string, replace
  bool, o Options) (*state.Store, error)`: refuses when a run is active and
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
  for <slug>" -- <paths>` plus trailers. Then records `StartDirty` (dirty
  paths after that commit) and `BaseCommit` = HEAD.
- `Next(ctx, repoRoot string, o Options) (graph.Decision, error)` and
  `Check(ctx, repoRoot string, o Options) (graph.Decision, error)` share one
  pass with a `mark` switch (`Next`: true; `Check`: false). The pass:
  1. loads state, config, plan; plan drift (reading 11): when the plan
     file's sha256 differs from `PlanHash`, it copies the plan to
     `plans/plan-<PlanVersion+1>.md`, updates `PlanHash` and `PlanVersion`,
     drops the batches and the `size-check` and `plan-review` records,
     resets `PlanReviews`, keeps committed items, and appends a
     `plan-drift` ledger event (validation runs on every pass anyway). With
     `mark` false (`Check`), nothing is written: the pass decides as if
     those records were dropped;
  2. collects finished jobs into step records: exit 0 → `pass`, else
     `fail`, stamped with the job's tree and the step scope, then
     `graph.Apply` and `metrics.Record`; a job with `Stopped` or state
     `lost` writes no result (its step is emitted again);
  3. computes facts: current snapshot tree; staleness of every finished
     step with a stamp (`stamp.Stale`) and of every alive job
     (`JobStale`); branch classes from `git diff --name-only BaseCommit
     <tree>`; `DirtyPaths` = `DiffNames(HEAD^{tree}, snapshot)` minus
     `StartDirty`; jobs and liveness; size-check verdicts; batches;
  4. calls `graph.Decide`; runs auto actions in place (size-check, batches,
     commits; each records a step, calls `graph.Apply` and
     `metrics.Record`) and recomputes until no auto action is ready (cap 20
     loops, then an error);
  5. when `mark` is true, marks every emitted step of kind agent, human,
     control or finish as `running` with `Started`, `Deadline`,
     `Statuses`, `Inputs`, `Attempt` (previous attempt + 1) and `BaseTree`
     (snapshot), sets `Items[id].BaseTree` on the item's first implement,
     and writes briefs for agent steps:
     - implement / fix: `review.Brief` plus, for fixes, the paths in
       `Inputs`;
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
  check = children's files; gates =
  the class globs of the gate's class, `always` = whole tree.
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
  trailers. Then `graph.Apply` and a `commit` ledger event.
- Promotion check after implement `done`: `sizecheck.Promote` with
  `ChangedFiles` = `DiffNames(BaseTree, snapshot)`, `Declared` = task files,
  `OtherDeclared` = files of other running leaves; not OK →
  `Items[id].Replan = <verdict reasons>` and a `promotion` ledger event.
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
  live job whose `Step` is this step (D15 / §3.5). Records `Ended`,
  `Status`, `Tree` (snapshot), `Scope` (rule above) and the token fields;
  calls `graph.Apply(run, rec, rep, cfg)` and appends its ledger events;
  runs the promotion check after implement `done`. Status handling:
  - `replanned`: require `PlanPath` when `Mode == "quick"`; set `PlanPath`;
    set `Mode = "plan"` when the new plan has more than one leaf; re-parse;
    copy the plan to `plans/plan-<PlanVersion+1>.md` and update `PlanHash`;
    keep committed items; clear `Replan`; drop the batches and the
    `size-check` and `plan-review` records (and reset `PlanReviews`) so size
    check and plan review run again; `replan` ledger event.
  - chase `stopped`: drop the chased agent step's record so it is emitted
    fresh; chase `answered`: move its `Deadline` by `agent_minutes`.
  - `merged`/`abandoned`: set `Finished`/`Outcome` and write the run
    summary with `metrics.WriteRunSummary`.
  Calls `metrics.Record` with the token split and `config.Prices`.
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
  Command steps print `run: <cmd>` instead of brief/report. `WAIT` block
  lists what is waited on. `--json` prints `{"ready":[Step...],
  "waiting":[...], "done":bool}`.
- Commands (`command.go`; `cmd_<name>.go` registers each):
  - `CheckCommand()`: `spindle check` runs `Check`; exit 2 and prints the
    ready steps when any are ready; exit 0 when waiting, finished or no run
    (stop hook entry).
  - `DoneCommand()`: `spindle done <step> [<status>] [--file F]
    [--agent-id ID] [--input-tokens N] [--output-tokens N] [--tokens N]
    [--plan P]`.
  - `StartCommand()`: `spindle start <plan.md> [--quick] [--label L]
    [--new]`.
  - `NextCommand()`: `spindle next [--json]`.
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
     `plan-drift` event.
- `Done` tests: status from the report; mismatching status argument
  rejected; missing front matter rejected; a human step without a status
  rejected; a review with findings is stamped with the cited paths, and a
  fix touching only an uncited file leaves it current.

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

**Consumes:** `model.*`, `model.Price`, `workspace.HistoryDir`

Decisions:

- Storage: `<history>/metrics.jsonl` and `<history>/runs/<run-id>.json`,
  where `<history>` = `workspace.HistoryDir(repoRoot)` (the main
  checkout's `.spindle/history/`, so history survives worktree removal).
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
  `ReadRunSummaries(repoRoot string) ([]RunSummary, error)`.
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
  rest is the body. Decoded with `toml.Decode`.
- `Severity` string type: `critical`, `important`, `minor` (with `Valid()`).
- `Finding{ Severity Severity; Path string; Line int; Summary string }`
  (TOML `[[finding]]`, keys `severity`, `path`, `line` (optional, ≥ 1 when
  set), `summary`).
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
  - `status <s> not allowed for this step (allowed: <list>)`
  - `writer report has findings` / `reviewer report has <field>` for
    `files_changed`, `tests` or `concerns`
  - `writer report needs tests` (empty `tests` with status `done` or
    `done-with-concerns`)
  - `finding <n>: severity <s> is not critical|important|minor`
  - `finding <n>: missing path` / `missing summary` / `line must be >= 1`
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
