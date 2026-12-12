# Engine core (order of work 2 + 2b) Implementation Plan

> **For agentic workers:** this plan is executed task by task by a controller.
> Implementers never commit; the controller commits after review. Steps use
> checkbox (`- [ ]`) syntax for tracking.

**Goal:** A working `spindle` Go binary with config, run state, plan parsing,
size check, batches, stamping, jobs, the `next`/`done`/`check` state machine,
ports of the legacy review-context scripts, per-step metrics and a minimal
`spindle bench compare`.

**Spec:** `docs/specs/2026-12-13-spindle-design.md` (§3, §4, §6, §11, §13.1, §14
steps 2 and 2b). Read the spec sections a task names before you start it.

**Architecture:** One Go module. `cmd/spindle` is a thin dispatcher; each
command lives in its own file and registers itself. Each `internal/<pkg>` has
one job. The decision logic (`internal/graph`) is a pure function over state
and facts; all I/O lives in `internal/engine`.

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
- Test only your own packages: `go test ./internal/<pkg>/` (and
  `./cmd/spindle/` if you added a command). Never `go test ./...`: other
  tasks' packages may be half-written in the shared tree.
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
- No new dependencies except `github.com/BurntSushi/toml` (Task 2 adds it).
  Only Task 2 edits `go.mod` / `go.sum`.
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
3), estimates (`spindle status` ETA). Harness capabilities that this slice
needs (advisor, resume) come from config keys with safe defaults.

## Resolved readings of the spec

These settle points the spec leaves open. Code follows them.

1. **Leaves declare, parents integrate.** Only leaf tasks declare `files`,
   `produces`, `consumes` and a test command. A parent may declare only an
   integration test. A parent with field lines is a validation error.
2. **Escalation vs fix rounds.** A failed task review starts a fix round.
   When 2 reviews have failed at the work item's current tier, the item moves
   to the next rung and the next round starts fresh. Rounds resume the
   previous writer when it ran at the same tier, its agent handle is known,
   and the round number is 1 or 2; otherwise fresh. Total rounds cap: 5
   (`thresholds.max_fix_rounds`). Ladder exhausted or cap hit →
   plan-consultant step → `needs-human`.
3. **Promotion.** Automatic promotion only for undeclared files touched or a
   diff over `thresholds.max_diff_lines`. `blocked-design` goes to the plan
   consultant, whose result is `replan`, `guidance` or `needs-human`.
   "Fails review twice" is handled by escalation (reading 2).
4. **Size check, quick mode** sends the task to plan mode when any holds:
   files > `max_files` (3); module roots > `max_modules` (1); `produces`
   non-empty; any file in class `schema`; an `Open question:` line; no test
   command; body lines > `max_brief_lines` (150). **Leaf check in plan mode**
   uses the same rules except `produces` and `schema`.
5. **Command results are automatic.** Command steps (code check, parent
   check, gates) run through `spindle run --step <id>`. The engine records the
   result from the job's exit code; nobody calls `done` for them.
6. **Commits are engine work.** The commit step is an auto step: the engine
   commits exactly the task's changed paths with `git add -A -- <paths>` then
   `git commit -m <msg> -- <paths>`, after checking those paths still match
   the reviewed tree.
7. **Token numbers come from the controller.** The engine cannot see model
   usage. `spindle done --tokens N` carries the total the harness reported for
   that subagent. Cost = tokens × configured price; no built-in prices (no
   unverified numbers). Missing tokens are recorded as unmeasured.
8. **Minimal bench** compares recorded runs; it does not dispatch models.
   Runs are tagged with `spindle start --label`. Full bench is order of work 7.

## Plan file format (parsed by Task 4)

Spindle plans use this format. The writing-plans skill (order of work 3) will
emit it.

- Task heading: a line matching `^#{2,5} Task (\d+(?:\.\d+){0,2}): (.+)$`.
  The dotted number is the task ID; its part count is the depth (1–3). The
  parent ID drops the last part and must already be declared above.
- A task's section runs from its heading to the next task heading of any
  depth, or EOF. Headings and field lines inside fenced code blocks
  (```` ``` ```` or `~~~`) are ignored.
- `**Files:**` block: the list lines after it. Each backticked path on a list
  line is a file; a trailing `:N` or `:N-M` is stripped; words like `Create:`
  are ignored; an indented line continues the item; the block ends at the
  first blank line after a list item. (Same rules as legacy `task-brief`.)
- `**Produces:** `A`, `B`` and `**Consumes:** `C`` — backticked symbols on the
  same line, or the word `none`.
- `**Test:** `<command>`` — the task's scoped test command.
- `**Integration test:** `<command>`` — parents only.
- Any line starting with `Open question:` inside the section.

## Run state layout (owned by Task 10)

```
.spindle/
  .gitignore            contains "*" (self-ignoring)
  current               the active run id, one line
  metrics.jsonl         one JSON object per finished step, all runs (Task 15)
  scratch/              review packages and briefs made outside a run
  runs/<run-id>/
    state.json          RunState (below), written atomically
    ledger.md           append-only: minor findings, escalations, promotions
    briefs/<step>.md    input files written for agent steps
    reports/<step>.md   reports agents write
    packages/<step>.md  review packages
    jobs/<job-id>.json  job records (written by the supervisor)
    jobs/<job-id>.log   job stdout+stderr
```

Run id: `YYYYMMDD-HHMMSS-<plan-slug>` (UTC). Step ids replace `/` with `__`
in file names.

## Step ids

`size-check`, `plan-review`, `batches`, `task-<id>/implement`,
`task-<id>/code-check`, `task-<id>/review`, `task-<id>/fix-<round>`,
`task-<id>/consultant`, `task-<id>/replan`, `task-<id>/commit`,
`parent-<id>/check`, `final/review`, `final/refactor`, `final/fix-<wave>`,
`gate/<name>`, `job-<job-id>/stop`, `job-<job-id>/chase`, `human/<topic>`,
`finish`.

## Batches

| Batch | Tasks |
|---|---|
| 1 | 1 |
| 2 | 2, 3, 4, 7, 10, 11, 12 |
| 3 | 5, 6, 8, 9, 15 |
| 4 | 13, 16 |
| 5 | 14 |

Run at most 3 implementers at once (machine load).

---

### Task 1: Module skeleton, CLI registry, shared types, git helpers

**Files:**
- Create: `go.mod`
- Create: `cmd/spindle/main.go`
- Create: `cmd/spindle/cmd_snapshot.go`
- Create: `internal/cli/cli.go`
- Create: `internal/cli/cli_test.go`
- Create: `internal/model/model.go`
- Create: `internal/model/model_test.go`
- Create: `internal/gitx/gitx.go`
- Create: `internal/gitx/snapshot.go`
- Create: `internal/gitx/gitx_test.go`
- Create: `scripts/check.sh`
- Create: `.github/workflows/ci.yml`

**Test:** `go test ./internal/cli/ ./internal/model/ ./internal/gitx/ ./cmd/spindle/`

**Produces:** `cli.Register`, `cli.Command`, `model.Role`, `model.StepKind`,
`model.Status`, `model.TaskID`, `model.Step`, `gitx.Repo`, `gitx.Open`,
`gitx.Snapshot`

**Consumes:** none

Decisions:

- `go.mod`: module `github.com/stanlrt/spindle`, `go 1.27`, no requires.
- `internal/cli`:
  - `type Command struct { Name, Summary string; Hidden bool; Run func(ctx context.Context, args []string, stdout, stderr io.Writer) int }`
  - `func Register(c Command)` (panics on a duplicate name: programmer error,
    at init time only), `func Lookup(name string) (Command, bool)`,
    `func Usage(w io.Writer)` (sorted, hidden commands omitted),
    `func Main(args []string, stdout, stderr io.Writer) int`: no args or
    `help` → usage, exit 0; unknown → usage on stderr, exit 2.
  - `main.go` calls `os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))`
    with a context cancelled on SIGINT/SIGTERM.
  - Every later command adds its own `cmd/spindle/cmd_<name>.go` with an
    `init()` calling `cli.Register`. No task edits `main.go` after this one.
- `internal/model` (shared enums; string types with exported constants and a
  `Valid() bool` method on each):
  - `TaskID string`.
  - `Role`: `implementer`, `fixer`, `plan_reviewer`, `task_reviewer`,
    `final_reviewer`, `refactor_reviewer`, `ui_text`, `ui_vision`,
    `plan_consultant`, `controller`.
  - `StepKind`: `auto` (engine runs it inside `next`), `agent` (controller
    dispatches a subagent), `command` (controller runs via `spindle run`),
    `human` (ask the human), `control` (stop/chase a job), `finish`.
  - `Status` (results reported to `done`): `done`, `done-with-concerns`,
    `blocked-context`, `blocked-reasoning`, `blocked-design`,
    `needs-context` (writers); `pass`, `pass-minor`, `fail` (reviewers and
    commands); `fixed`, `needs-human` (plan review); `replan`, `guidance`
    (consultant); `replanned` (replan step); `answered` (human);
    `stopped` (control); `merged`, `abandoned` (finish).
  - `Step` (one fully specified ready step, the unit `next` prints):
    `ID string; Kind StepKind; Role Role; Task TaskID; Model, Effort string;
    Advisor bool; Resume string; Template string; Brief, Report string;
    Run string; Deadline time.Time; Statuses []Status; Reason string`.
    JSON tags are snake_case; empty fields are omitted.
- `internal/gitx`:
  - `type Repo struct { Root string }`; `func Open(dir string) (*Repo, error)`
    via `git rev-parse --show-toplevel`.
  - `func (r *Repo) Git(ctx context.Context, args ...string) (string, error)`
    runs git in `Root`, returns trimmed stdout, wraps stderr into the error.
  - Helpers: `HeadTree`, `CurrentBranch` (empty when detached), `DiffNames(ctx, a, b string, paths ...string) ([]string, error)`,
    `DiffQuiet(ctx, a, b string, paths ...string) (bool, error)` (true when
    equal), `DiffNumstatLines(ctx, a, b string, paths ...string) (int, error)`.
  - `Snapshot(ctx) (string, error)`: port of legacy `snapshot`. Temp index
    file under `.spindle/scratch/`, unique per process, seeded by copying the
    real index (so modes survive `core.fileMode=false`), then `git add -A`
    with `GIT_INDEX_FILE` set, then `git write-tree`; the temp index is
    removed. The real index is never touched. Create `.spindle/` with its
    self-ignoring `.gitignore` (`*`) if missing, so the snapshot never
    contains `.spindle/`.
  - Test cases: snapshot of clean tree equals `HEAD^{tree}`; an untracked new
    file appears in the snapshot; the real index is byte-identical before and
    after; `.spindle/` content never appears; a deleted tracked file is
    absent.
- `cmd_snapshot.go`: `spindle snapshot` prints the tree SHA.
- `scripts/check.sh`: whole-project gate for the controller (not for
  implementers): `gofmt -l` must print nothing, then `go vet ./...`,
  `go test ./...`, then
  `go run github.com/nishanths/exhaustive/cmd/exhaustive@latest ./...`; every
  go command wrapped in the Go load rule.
- `ci.yml`: on push and pull_request; ubuntu-latest; setup-go with
  `go-version-file: go.mod`; runs `bash scripts/check.sh` (flock exists on
  ubuntu runners).

- [ ] Write tests for `cli` (usage, unknown command, dispatch, hidden) and `gitx` (cases above); run them; see them fail.
- [ ] Implement; run the task's test command until it passes.
- [ ] `go build ./cmd/spindle/` and run `./spindle snapshot` inside the repo; delete the built binary.
- [ ] Write your report.

### Task 2: Config: schema, defaults, layering, `spindle models`

Spec: §6, §3.7, §3.8, §4.1, §4.5.

**Files:**
- Modify: `go.mod`, `go.sum`
- Create: `internal/config/config.go`
- Create: `internal/config/defaults.toml`
- Create: `internal/config/load.go`
- Create: `internal/config/models.go`
- Create: `internal/config/config_test.go`
- Create: `internal/config/testdata/*`
- Create: `cmd/spindle/cmd_models.go`

**Test:** `go test ./internal/config/ ./cmd/spindle/`

**Produces:** `config.Config`, `config.Load`, `config.Thresholds`,
`config.Gate`, `config.ModelChoice`, `(*config.Config).ModelFor`,
`(*config.Config).Ladder`

**Consumes:** `model.Role`

Decisions:

- Add `github.com/BurntSushi/toml` (latest v1) with `go get`, then
  `go mod tidy`.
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
    `trailers = []`; `[prices]` empty.
- Types (`config.go`): `Config{ Harness string; Capabilities Capabilities;
  Models map[string]map[string]ModelChoice; Overrides []Override;
  Thresholds Thresholds; Deadlines Deadlines; Modules Modules;
  Classes map[string][]string; Gates map[string][]Gate; Review Review;
  Commit Commit; Prices map[string]float64 }`.
  `ModelChoice{ Model, Effort string; EscalateTo []string }` decodes from
  either a bare string (`"opus"`) or an inline table (implement
  `toml.Unmarshaler` / `UnmarshalTOML`). `Override{ Paths []string; Roles
  map[string]ModelChoice }` from `[[models.override]]` where every key other
  than `paths` is a role. `Gate{ Name, Cmd string }`; `[gates]` keys are
  class names plus `always`. `Prices` are USD per million tokens, keyed by
  model name.
- `Load(repoRoot string) (*Config, []Source, error)`. Layers, last wins:
  embedded defaults → `$XDG_CONFIG_HOME/spindle/config.toml` (fallback
  `~/.config/spindle/config.toml`) → `<repo>/spindle.toml` →
  `<repo>/.spindle/spindle.toml`. Missing files are skipped. Merge is per
  key: maps merge by key, scalars and lists replace. Unknown keys are an
  error naming file and key (use toml metadata `Undecoded()`). `Source`
  records which layer set each role's model, for `spindle models`.
- `ModelFor(role model.Role, paths []string) ModelChoice`: from
  `Models[Harness][role]`; then the last override whose `Paths` globs match
  any of `paths` (glob matching rules: same as Task 3; implement a private
  matcher here with the same semantics, or call `pathclass.Match` if Task 3
  has landed — it has not in batch 2, so implement privately and keep the
  semantics: `**` any number of segments, `*` and `?` within a segment).
- `Ladder(role model.Role, paths []string) []string`: `[base model] +
  EscalateTo`, with `advisor` removed when `Capabilities.Advisor` is false.
- Validation in `Load`: a role name outside `model.Role` values is an error;
  thresholds must be positive; each gate needs a name and a command; gate
  names unique.
- `spindle models [--json]`: one line per role: role, model, effort, ladder,
  source layer.

- [ ] Write table tests: defaults load; string vs table model; layering order; unknown key error; override by path; ladder with and without advisor; invalid role; `models` output golden.
- [ ] Run; see them fail. Implement. Run until pass.
- [ ] Write your report.

### Task 3: Path classes

Spec: §3.7.

**Files:**
- Create: `internal/pathclass/pathclass.go`
- Create: `internal/pathclass/pathclass_test.go`

**Test:** `go test ./internal/pathclass/`

**Produces:** `pathclass.Match`, `pathclass.Classify`, `pathclass.ModuleRoots`

**Consumes:** none

Decisions:

- `Match(glob, path string) bool`: slash-separated, repo-relative paths.
  `**` matches zero or more whole segments; `*` and `?` match within one
  segment (use `path.Match` per segment); a glob with no `/` matches the
  base name at any depth only when it starts with `**/` — otherwise it is
  anchored at the repo root (so `*.md` matches only root files and
  `**/*.md` matches all).
- `Classify(classes map[string][]string, paths []string) map[string][]string`:
  class → matching paths, a path may be in several classes; classes with no
  match are absent. Also return a path in pseudo-class `unclassified` when it
  matched nothing. Output lists sorted.
- `CodeChanged(classified map[string][]string) bool`: true when any path is
  outside class `docs`.
- `ModuleRoots(root string, markers []string, paths []string) []string`: for
  each path, the nearest ancestor directory (path's own dir upward, stopping
  at the repo root) containing a file matching a marker (markers may be
  globs); no marker found → the first path segment (or `.` for root files).
  Returns sorted unique roots. Paths need not exist (walk up from the
  nearest existing ancestor).

- [ ] Table tests for every glob rule above, Classify, CodeChanged, ModuleRoots (temp dirs with markers, missing paths, root files).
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

**Consumes:** `model.TaskID`

Decisions:

- `Task{ ID model.TaskID; Title string; Depth int; Parent model.TaskID;
  Children []model.TaskID; Files, Produces, Consumes []string; Test,
  IntegrationTest string; OpenQuestions []string; Section string;
  SectionLines int; HeadingLine int }`. `Section` is the raw text of the
  task's own section (heading included, children excluded).
- `Plan{ Path string; Preamble string; Tasks map[model.TaskID]*Task;
  Order []model.TaskID }` (document order).
- `Parse(name string, src []byte) (*Plan, error)` and
  `ParseFile(path string) (*Plan, error)`. Parse errors carry `name:line`.
  Errors: duplicate ID; parent not declared above; depth > 3; malformed field
  line (e.g. `**Produces:**` without backticks and not `none`).
- `Leaves() []model.TaskID` in document order.
- `Limits{ MaxDepth, MaxChildren, MaxLeaves int }` (plain ints so the
  package does not import config).
- `Validate(l Limits) []error` returns every problem, each naming task IDs:
  depth over limit; a node with more than `MaxChildren` children; leaf count
  over `MaxLeaves`; a parent declaring files/produces/consumes/test
  (reading 1); a symbol produced by two leaves (name both); two sibling
  leaves declaring the same file; a cycle in the leaf graph (edge: consumer
  → the leaf producing the symbol; name the cycle); a vague symbol in
  produces or consumes. A consumed symbol no leaf produces is external
  (existing code): not an error, no edge.
- `VagueSymbol(s string) bool`: true for the legacy `VAGUE` set (copy it
  verbatim from legacy `plan-batches`), compared case-insensitively after
  stripping punctuation and spaces.
- Fixtures: a valid 3-level plan; a quick one-task plan; one fixture per
  validation error; a plan with a `**Files:**` and a heading inside a code
  fence (ignored).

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

**Consumes:** `plan.Task`, `config.Thresholds`, `config.Config.Classes`,
`config.Config.Modules`, `pathclass.Classify`, `pathclass.ModuleRoots`

Decisions:

- `Verdict{ OK bool; Reasons []string }`; reasons are short fixed phrases
  with numbers, e.g. `files 5 > 3`, `module roots 2 > 1 (cmd, internal)`,
  `produces declared`, `schema files: db/0001.sql`, `open question`,
  `no test command`, `brief 210 lines > 150`.
- `Quick(root string, t *plan.Task, cfg *config.Config) Verdict` applies
  reading 4 (quick rules). `Leaf(root string, t *plan.Task, cfg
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

**Test:** `go test ./internal/batches/ ./cmd/spindle/`

**Produces:** `batches.Compute`, `batches.Result`

**Consumes:** `plan.Plan`, `(*plan.Plan).Leaves`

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
  mixed case) and the equivalent plan `.md` fixtures. Run the legacy script
  (`python3 <legacy>/plan-batches <deps.txt>`) once per fixture and commit
  its stdout as `testdata/<name>.legacy.txt`. The Go test asserts the same
  batches and split reasons. Note in the test file how the goldens were made.
- `spindle batches <plan.md> [--json]` prints batches, one per line
  (`batch 1: 1.1 1.2`), then split reasons; validation errors exit 3.

- [ ] Make fixtures and legacy goldens; write tests; fail; implement; pass.
- [ ] Write your report.

### Task 7: Instruction files (port)

Spec: §4.8.

**Files:**
- Create: `internal/review/instructions.go`
- Create: `internal/review/instructions_test.go`
- Create: `cmd/spindle/cmd_instruction_files.go`

**Test:** `go test ./internal/review/ ./cmd/spindle/`

**Produces:** `review.InstructionFiles`, `review.RenderInstructions`

**Consumes:** `gitx.Repo`

Decisions:

- Port legacy `instruction-files` behaviour exactly (read its header and
  code): which files govern a path (repo root and each directory down to the
  path's directory; names `AGENTS.md` and `CLAUDE.md`), ordering (root first,
  then by depth), byte-identical dedupe heading, line-numbered content,
  section heading `## Instruction files (binding)`, empty output when none,
  nonexistent paths still get existing ancestors, `--tree TREEISH` reads
  from a git tree instead of the working tree, symlink escape guard.
- `InstructionFiles(ctx, r *gitx.Repo, tree string, paths []string)
  ([]File, error)` where `File{ Path string; Content []byte; DuplicateOf
  string }`; `tree == ""` means working tree.
  `RenderInstructions(files []File) string` gives the exact legacy text.
- Port every `instruction-files` case from `test-sdd-review-context.sh` to Go
  tests; compare output text to the legacy script's output on the same
  fixture repo (run legacy in the test only to make goldens; commit
  goldens).
- `spindle instruction-files [--tree T] [--] PATH...`, same output.

- [ ] Port the cases; fail; implement; pass.
- [ ] Write your report.

### Task 8: Review package (port)

Spec: §4.8, §3.4.

**Files:**
- Create: `internal/review/package.go`
- Create: `internal/review/package_test.go`
- Create: `cmd/spindle/cmd_review_package.go`

**Test:** `go test ./internal/review/ ./cmd/spindle/`

**Produces:** `review.BuildPackage`, `review.PackageOptions`

**Consumes:** `review.InstructionFiles`, `review.RenderInstructions`,
`gitx.Repo`

Decisions:

- Port legacy `review-package` exactly: stat summary, instruction files read
  from HEAD tree argument, per-file `git diff --function-context` with the
  per-file cap fallback to `-U10` and the `# context capped:` marker, path
  scoping after `--`, behaviour on git < 2.28 as the legacy handles it,
  `--print-path`.
- `PackageOptions{ Base, Head string; Paths []string; Cap int }`;
  `BuildPackage(ctx, r *gitx.Repo, o PackageOptions) (string, error)` returns
  the package text. Cap source: `SPINDLE_CONTEXT_CAP` env, else
  `config.Review.ContextCap` passed by the caller, else 400.
- Output file: `<run>/packages/<name>.md` when a run is active is the
  engine's job; the CLI writes to `.spindle/scratch/review-<base7>-<head7>.md`
  and prints `wrote <path>: N lines` or, with `--print-path`, the path only.
  Do not import `internal/state` (it may not exist yet): resolve
  `.spindle/scratch/` from the repo root directly.
- Port every `review-package` case from `test-sdd-review-context.sh`, with
  goldens from the legacy script.
- `spindle review-package [--print-path] BASE HEAD [-- PATHSPEC...]`.

- [ ] Port the cases; fail; implement; pass.
- [ ] Write your report.

### Task 9: Task brief (port)

**Files:**
- Create: `internal/review/brief.go`
- Create: `internal/review/brief_test.go`
- Create: `cmd/spindle/cmd_brief.go`

**Test:** `go test ./internal/review/ ./cmd/spindle/`

**Produces:** `review.Brief`

**Consumes:** `plan.ParseFile`, `plan.Task`, `review.InstructionFiles`,
`review.RenderInstructions`

Decisions:

- `Brief(ctx, r *gitx.Repo, p *plan.Plan, id model.TaskID, context string)
  (string, error)`: the plan's preamble header line (`# ...` title and the
  `**Goal:**` line if present), the task's `Section`, the sections of its
  ancestors' headings only (one line each, for orientation), a
  `## Context` section when `context` is non-empty, then the instruction
  files governing the task's `Files` (working tree). Legacy `task-brief`
  is the oracle for the Files-block rules and the instruction-files tail;
  port its cases from `test-sdd-review-context.sh` (adapt numbering to
  dotted IDs).
- `spindle brief [--print-path] PLAN TASK_ID [OUTFILE]`; default OUTFILE
  `.spindle/scratch/task-<id>-brief.md`.

- [ ] Port cases; fail; implement; pass.
- [ ] Write your report.

### Task 10: Run state

Spec: §3.2; "Run state layout" above.

**Files:**
- Create: `internal/state/state.go`
- Create: `internal/state/lock.go`
- Create: `internal/state/state_test.go`

**Test:** `go test ./internal/state/`

**Produces:** `state.Store`, `state.Open`, `state.RunState`,
`state.StepRecord`, `state.ItemState`, `state.Result`, `(*state.Store).Update`,
`(*state.Store).Load`, `state.NewRun`, `state.Active`

**Consumes:** `model.*`

Decisions:

- `RunState{ ID, PlanPath, Mode ("quick"|"plan"), Label, BaseCommit,
  Branch string; Created time.Time; Finished *time.Time; Outcome string;
  Steps map[string]*StepRecord; Items map[model.TaskID]*ItemState;
  Batches [][]model.TaskID; CurrentBatch int; Jobs []string;
  FixWaves int; MinorFindings []string; Answers map[string]string }`.
- `StepRecord{ ID string; Kind model.StepKind; Role model.Role; Task
  model.TaskID; State string ("running"|"done"|"stale"); Status
  model.Status; Model string; Tier int; Round int; Attempt int; AgentID
  string; BaseTree, Tree string; Scope []string; Started, Ended time.Time;
  Report string; Tokens *int; JobID string }`.
- `ItemState{ Tier int; FailedAtTier int; Rounds int; ContextRounds int;
  Committed bool; CommitSHA string; LastWriter string }`.
- `Result` is not a separate type: a finished `StepRecord` with `Tree` and
  `Scope` is the stamped result.
- `Store{ Root, Dir string }`; `Open(repoRoot string) *Store` (does not
  create anything); `Active(repoRoot) (*Store, error)` reads `current`
  (`ErrNoRun` sentinel when missing).
- `NewRun(repoRoot string, rs *RunState) (*Store, error)` creates the run
  directory tree, `.spindle/.gitignore` (`*`), writes `state.json`, sets
  `current`.
- `Load() (*RunState, error)`; `Update(fn func(*RunState) error) error`:
  takes the lock, loads, calls `fn`, writes atomically (temp file in the same
  dir + `os.Rename`), releases. `fn` error → nothing written.
- Lock (`lock.go`): portable, no syscalls: `os.Mkdir(<run>/lock)`; holder
  writes `pid` and start time inside; waiters retry every 50 ms up to 10 s;
  a lock older than 60 s whose pid is not alive is broken (log one line to
  stderr). Liveness check: `os.FindProcess` + signal 0 on unix; on windows
  treat as alive until 60 s pass.
- `AppendLedger(line string) error` appends `- <RFC3339> <line>\n` to
  `ledger.md`.
- `Path helpers`: `BriefPath(step)`, `ReportPath(step)`, `PackagePath(step)`,
  `JobsDir()`; step ids map `/` → `__`.
- Tests: round trip; concurrent `Update` from 8 goroutines incrementing a
  counter ends at 8; `fn` error leaves file unchanged; stale lock is broken;
  `NewRun` writes `.gitignore` and `current`.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 11: Jobs: `run`, `jobs`, `stop`, `logs`

Spec: §3.5, D15.

**Files:**
- Create: `internal/jobs/jobs.go`
- Create: `internal/jobs/proc_unix.go`
- Create: `internal/jobs/proc_windows.go`
- Create: `internal/jobs/jobs_test.go`
- Create: `cmd/spindle/cmd_run.go`
- Create: `cmd/spindle/cmd_jobs.go`

**Test:** `go test ./internal/jobs/ ./cmd/spindle/`

**Produces:** `jobs.Job`, `jobs.Start`, `jobs.Supervise`, `jobs.List`,
`jobs.Get`, `jobs.Stop`, `jobs.Alive`

**Consumes:** none (takes a directory path; does not import state)

Decisions:

- `Job{ ID, Step string; Argv []string; Dir string; Tree string;
  SupervisorPID, PID, PGID int; ProcStart string; Started time.Time;
  Deadline time.Time; Ended *time.Time; ExitCode *int; Stopped bool;
  Log string }` stored as `<jobsDir>/<id>.json` (atomic writes). ID:
  `j<unix-millis-base36>`.
- `Start(jobsDir, step string, argv []string, dir, tree string, deadline
  time.Duration) (*Job, error)`: writes the record, then starts
  `os.Executable() __supervise <jobsDir> <id>` detached (unix: `Setsid`;
  windows: `CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS`) with stdin from
  `/dev/null` (or `NUL`), and returns at once.
- `Supervise(jobsDir, id string) int` (hidden command `__supervise`): starts
  the child (`Setpgid` on unix) with stdout+stderr to `<id>.log`, records
  `PID`, `PGID` and `ProcStart`, waits, records `Ended` and `ExitCode`
  (signal exit → 128+signal).
- `ProcStart(pid)`: linux: field 22 of `/proc/<pid>/stat`; darwin/bsd:
  `ps -o lstart= -p <pid>`; windows: empty. `Alive(job)`: no `Ended`, and the
  supervisor pid is alive with the same `ProcStart` (pid reuse guard).
- `Stop(jobsDir, id string) error`: only through the recorded PGID/PID:
  unix SIGTERM to `-PGID`, wait up to 5 s, then SIGKILL `-PGID`; windows
  `taskkill /T /F /PID <PID>`. Sets `Stopped`. Already ended → no-op.
  No code path uses `pkill`, `killall` or process-name matching; add a test
  that greps the package sources for those words and fails if found.
- Commands:
  - `spindle run [--step ID] [--deadline 20m] -- CMD...`: jobs dir is the
    active run's `jobs/` if `.spindle/current` exists, else
    `.spindle/scratch/jobs/`; tree = `gitx.Snapshot`. Prints
    `job <id> started (pid <n>), log <path>`. (Read `.spindle/current`
    directly; do not import `internal/state`.)
  - `spindle jobs [--json]`: id, step, state (running/exit N/stopped/
    deadline missed), age, command.
  - `spindle stop <job-id>`; `spindle logs <job-id> [--tail N]`.
- Tests (unix only, `//go:build unix`): run `sh -c 'exit 3'` → exit code 3
  recorded; a `sleep 30` job is alive, `Stop` ends it and its child
  (spawn `sh -c 'sleep 30 & wait'`, assert both pids gone); deadline missed
  reported; pid reuse guard (fake record with a live pid and wrong
  `ProcStart` → not alive). Tests build the binary once in `TestMain` into
  `t.TempDir()` so `__supervise` exists.

- [ ] Write tests; fail; implement; pass. Ensure no test leaves a process running (check in a `t.Cleanup`).
- [ ] Write your report.

### Task 12: Stamping

Spec: §3.4.

**Files:**
- Create: `internal/stamp/stamp.go`
- Create: `internal/stamp/stamp_test.go`

**Test:** `go test ./internal/stamp/`

**Produces:** `stamp.Stamp`, `stamp.Stale`, `stamp.Current`

**Consumes:** `gitx.Repo`, `gitx.Snapshot`, `gitx.DiffQuiet`

Decisions:

- `Stamp{ Tree string; Scope []string }` (scope = pathspecs; empty = whole
  tree).
- `Current(ctx, r) (string, error)` = `r.Snapshot(ctx)`.
- `Stale(ctx, r, s Stamp, currentTree string) (bool, error)`: false when
  `s.Tree == currentTree`; else true iff `git diff --quiet s.Tree
  currentTree -- <scope>` reports a difference.
- `Touched(ctx, r, from, to string, scope []string) ([]string, error)`:
  changed paths between two trees inside scope.
- Tests: unchanged tree; change outside scope (not stale); change inside;
  empty scope; deleted file inside scope.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 13: Step graph (pure decision function)

Spec: §3.3, §3.6, §3.7, §3.8, §4.5, §4.6; resolved readings 2–6.

**Files:**
- Create: `internal/graph/graph.go`
- Create: `internal/graph/rules.go`
- Create: `internal/graph/graph_test.go`

**Test:** `go test ./internal/graph/`

**Produces:** `graph.Input`, `graph.Decision`, `graph.Action`, `graph.Decide`

**Consumes:** `state.RunState`, `state.StepRecord`, `plan.Plan`,
`config.Config`, `(*config.Config).ModelFor`, `(*config.Config).Ladder`,
`sizecheck.Verdict`, `batches.Result`, `jobs.Job`, `model.*`

Decisions:

- No I/O in this package. `Input{ Run *state.RunState; Plan *plan.Plan;
  Cfg *config.Config; Now time.Time; Stale map[string]bool (step id →
  stale, computed by the engine via stamping); BranchClasses
  map[string][]string; Jobs []jobs.Job; JobAlive map[string]bool;
  LeafChecks map[model.TaskID]sizecheck.Verdict; QuickCheck
  *sizecheck.Verdict; Batches *batches.Result; PlanErrors []error }`.
- `Action{ Step model.Step; Auto string }`: `Auto` names the engine routine
  for auto steps (`size-check`, `batches`, `commit`); for other kinds the
  `Step` is ready to print.
- `Decision{ Ready []Action; Waiting []string; Done bool }`.
  `Decide(in Input) Decision`. Invariant: `Waiting` is non-empty only when
  `Ready` is empty (anti-stall invariant 1); when both are empty and the run
  is not done, return a `human/stuck` step naming the state — never an empty
  decision.
- Rules, in this order (each yields zero or more actions; all non-conflicting
  ready actions are returned together so independent work runs in
  parallel):
  1. Control: every job past its deadline and alive → `job-<id>/chase`
     (kind control, statuses `stopped`); every alive job whose step's stamp
     is stale → `job-<id>/stop` (reason `stale`).
  2. Plan errors → `human/plan-errors` (reason lists them; statuses
     `answered`).
  3. No `size-check` record → auto `size-check`. Quick mode verdict not OK →
     `task-1/replan` (role controller, statuses `replanned`, reason = the
     verdict reasons; the controller turns the run into plan mode with
     writing-plans). Plan mode: any leaf verdict not OK →
     `task-<id>/replan` per failing leaf.
  4. No passing `plan-review` → agent `plan-review` (role plan_reviewer,
     template `plan-reviewer`, statuses `pass fixed needs-human`). `fixed`
     → the engine re-parses and re-runs size check (the record is replaced);
     `needs-human` → `human/plan-review`.
  5. No `batches` record → auto `batches`.
  6. Per leaf of the current batch (a batch is current when every leaf of
     earlier batches is committed), by item state:
     - no implement attempt → agent `task-<id>/implement` (role
       implementer, model = rung `Items[id].Tier` of `Ladder`, `Advisor`
       true when that rung is `advisor`, template `implementer`, statuses
       the writer set).
     - last writer `done`/`done-with-concerns`, no current code check →
       command `task-<id>/code-check` with `Run` =
       `spindle run --step task-<id>/code-check -- <task Test>`.
     - code check `fail` → fix round (below) with the check log as input.
     - code check `pass`, no current review → agent `task-<id>/review`
       (role task_reviewer, template `task-reviewer`, statuses
       `pass pass-minor fail`).
     - review `fail` → fix round: increment `Rounds`, `FailedAtTier`; if
       `FailedAtTier >= 2` → next rung (`Tier+1`, `FailedAtTier = 0`); if
       no rung left or `Rounds > max_fix_rounds` → agent
       `task-<id>/consultant` (role plan_consultant, statuses
       `replan guidance needs-human`). Else agent `task-<id>/fix-<round>`
       (role fixer, model from the fixer ladder at the item's tier,
       `Resume` = `LastWriter` when reading 2 allows resume, else empty).
       (The engine mutates `ItemState` when it records `done`; `Decide`
       reads it.)
     - writer `blocked-reasoning` → next rung, fresh implement attempt.
       `blocked-design` → consultant. `blocked-context`/`needs-context` →
       a fresh implement attempt at the same tier with reason
       `add context to brief` (the controller adds the missing context to
       the brief's Context section); once `ContextRounds >
       max_context_rounds` → `human/context-<id>`.
     - consultant `guidance` → fresh writer at same tier with the
       consultant report as input; `replan` → `task-<id>/replan`;
       `needs-human` → `human/consultant-<id>`.
     - review `pass`/`pass-minor` and current → auto `task-<id>/commit`.
     - a stale review (task paths changed since) → re-review.
  7. Parent with all children committed and an integration test, no current
     result → command `parent-<id>/check`; `fail` → agent fix step for the
     parent (`parent-<id>/fix-<n>`, role fixer, scope = union of children
     files) then re-check.
  8. All leaves committed and parent checks pass → final stage, all ready
     together on the same tree:
     - plan mode only: agent `final/review` (role final_reviewer, template
       `final-reviewer`).
     - when `pathclass.CodeChanged(BranchClasses)`: agent `final/refactor`
       (role refactor_reviewer, template `refactor-reviewer`).
     Any `fail` (or open minors from `Run.MinorFindings` once all final
     reviews are in) → agent `final/fix-<wave>` (role fixer, all findings at
     once). After a wave, only stale reviews re-run. `FixWaves >
     max_fix_waves` → `human/fix-waves`.
  9. Gates: only when no review is open or stale (invariant 2). One command
     step `gate/<name>` per gate in `Gates["always"]` plus `Gates[class]`
     for every class in `BranchClasses`; all ready together. A gate `fail`
     → `final/fix-<wave>` with the gate log; its stamp makes gates stale and
     they re-run.
  10. Every configured gate and every final review has a current passing
      result → `finish` (kind finish, statuses `merged abandoned`).
- Deadlines: agent steps `Now + agent_minutes`; command steps carry no
  deadline here (the job carries it).
- Tests: table tests with hand-built `Input`s for every rule and transition,
  including: escalation after two failed reviews at a tier; resume on round
  1 and 2, fresh on 3; cap → consultant; gates absent while a review is
  stale; final review and refactor ready together; docs-only branch has no
  refactor step; quick mode has no final review; a stale job → stop step;
  a missed deadline → chase step; never an empty decision.

- [ ] Write the table tests; fail; implement; pass.
- [ ] Write your report.

### Task 14: Engine: `start`, `next`, `done`, `check`

Spec: §3.1–§3.6, §4.4; resolved readings 5–7.

**Files:**
- Create: `internal/engine/engine.go`
- Create: `internal/engine/auto.go`
- Create: `internal/engine/record.go`
- Create: `internal/engine/output.go`
- Create: `internal/engine/engine_test.go`
- Create: `internal/engine/stall_test.go`
- Create: `internal/engine/testdata/golden/*`
- Create: `internal/engine/testdata/stalls/*`
- Create: `cmd/spindle/cmd_start.go`
- Create: `cmd/spindle/cmd_next.go`
- Create: `cmd/spindle/cmd_done.go`
- Create: `cmd/spindle/cmd_check.go`

**Test:** `go test ./internal/engine/ ./cmd/spindle/`

**Produces:** `engine.Start`, `engine.Next`, `engine.Done`, `engine.Check`

**Consumes:** everything above; `metrics.Record` (Task 15)

Decisions:

- `Start(ctx, repoRoot, planPath string, quick bool, label string)
  (*state.Store, error)`: refuses when a run is active and unfinished
  (`--new` flag overrides and marks the old one `abandoned`). Branch guard
  (§4.4): if the current branch is `main` or `master` or detached, run
  `git switch -c spindle/<plan-slug>` (append `-2`, `-3` when taken);
  working-tree changes carry over. Records `BaseCommit` = HEAD.
- `Next(ctx, repoRoot) (graph.Decision, error)`: loads state, config, plan;
  computes facts (current snapshot tree; staleness of every finished step
  with a stamp; branch classes from `git diff --name-only BaseCommit
  <tree>`; jobs and liveness; size-check verdicts; batches); calls
  `graph.Decide`; runs auto actions in place (size-check, batches, commit)
  and recomputes until no auto action is ready (cap 20 loops, then an
  error); collects finished command jobs into step records (exit 0 →
  `pass`, else `fail`, stamped with the job's tree and the step scope);
  marks emitted agent steps `running` with `Started`, `BaseTree`
  (snapshot) and writes their briefs:
  - implement / fix: `review.Brief` plus, for fixes, the paths of the
    review reports and logs that failed;
  - task review: a review package of `BaseTree` → current snapshot scoped
    to the task's declared files, plus the brief;
  - final review / refactor: a package of `BaseCommit` → current snapshot;
  - plan review: the plan path.
  Already-running steps are not re-emitted; they appear in `Waiting`.
- Scopes: implement/fix/review = task's declared files; parent check =
  children's files; final reviews and gates = the branch diff paths (gates:
  the class globs of the gate's class, `always` = whole tree).
- Commit (auto): verify `DiffQuiet(reviewTree, currentSnapshot, task paths)`;
  if different → mark the review stale (do not commit). Changed paths =
  `DiffNames(BaseTree of the first implement, reviewTree, declared files)`.
  Message: `<task title>` + blank line + `Spindle-Task: <id>` + configured
  trailers. Then `Items[id].Committed = true`, tier reset.
  Promotion check after implement `done`: `sizecheck.Promote` with
  `ChangedFiles` = `DiffNames(BaseTree, snapshot)`, `Declared` = task files,
  `OtherDeclared` = files of other running leaves; not OK →
  `task-<id>/replan` and a ledger line.
- `Done(ctx, repoRoot, stepID string, status model.Status, opts DoneOpts)`:
  `DoneOpts{ ReportFile, AgentID string; Tokens *int }`. Errors: unknown
  step; step not running; status not in the step's `Statuses`; a live job
  whose `Step` is this step (D15 / §3.5). Records `Ended`, `Status`,
  `Tree` (snapshot) and `Scope`; updates `ItemState` per reading 2; on
  `pass-minor` appends the report path to `MinorFindings`; on writer
  statuses stores `AgentID` as `LastWriter`; on `replanned` re-parses the
  plan, keeps committed items, drops batches; on `merged`/`abandoned` sets
  `Finished`/`Outcome`. Calls `metrics.Record`.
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
  done: spindle done task-2/implement <status> --agent-id <id> --tokens <n>
  statuses: done done-with-concerns blocked-context blocked-reasoning blocked-design needs-context
  ```
  Command steps print `run: <cmd>` instead of brief/report. `WAIT` block
  lists what is waited on. `--json` prints `{"ready":[Step...],
  "waiting":[...], "done":bool}`.
- `spindle check`: runs `Next`; exit 2 and prints the ready steps when any
  are ready; exit 0 when waiting, finished or no run (stop hook entry).
- `spindle done <step> <status> [--file F] [--agent-id ID] [--tokens N]`.
- `spindle start <plan.md> [--quick] [--label L] [--new]`.
- Golden tests: a full quick run and a 2-batch plan run, driven by calling
  `Next`/`Done` in a temp repo with a fake implementer (the test writes the
  files itself) and command steps run for real (`true`/`false`).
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
  5. `idle-while-ready`: any state with a ready step → `check` exits 2.

- [ ] Write the golden and stall tests; fail; implement; pass.
- [ ] Write your report.

### Task 15: Step metrics (2b)

Spec: §3.9 (logging part), §13.1; resolved reading 7.

**Files:**
- Create: `internal/metrics/metrics.go`
- Create: `internal/metrics/metrics_test.go`

**Test:** `go test ./internal/metrics/`

**Produces:** `metrics.Entry`, `metrics.Record`, `metrics.ReadAll`

**Consumes:** `config.Config.Prices`, `model.*`

Decisions:

- `Entry{ Run, Label, Mode, Step string; Kind model.StepKind; Role
  model.Role; Task model.TaskID; Model string; Tier, Round int; Status
  model.Status; Tokens *int; CostUSD *float64; Started, Ended time.Time;
  DurationS float64; Unmeasured bool }` — one JSON line in
  `.spindle/metrics.jsonl`, appended with `O_APPEND` in a single `write`.
- `Record(repoRoot string, e Entry, prices map[string]float64) error`:
  fills `DurationS` from the times; `CostUSD` = `Tokens/1e6 × price` when
  both exist; `Unmeasured` = agent step without tokens.
- `ReadAll(repoRoot string) ([]Entry, error)`; malformed lines are skipped
  with a count returned in a second value.
- Tests: append and read back; cost math; unmeasured flag; malformed line
  skipped; concurrent appends from 4 goroutines give 4 whole lines.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.

### Task 16: `spindle bench compare` (minimal, 2b)

Spec: §13.1; resolved reading 8.

**Files:**
- Create: `internal/bench/bench.go`
- Create: `internal/bench/bench_test.go`
- Create: `cmd/spindle/cmd_bench.go`

**Test:** `go test ./internal/bench/ ./cmd/spindle/`

**Produces:** `bench.Summary`, `bench.Summarize`, `bench.Compare`

**Consumes:** `metrics.Entry`, `metrics.ReadAll`

Decisions:

- A selector is a run id or a label; a label selects every run with it.
- `Summary{ Selector string; Runs, Tasks int; FirstPassRate float64;
  FixRounds, Escalations, NeedsHuman int; Tokens int; CostUSD *float64;
  WallS float64; Unmeasured int }`. Definitions: tasks = distinct task ids
  with an implement entry; first-pass rate = tasks whose first review was
  `pass`/`pass-minor` ÷ tasks; fix rounds = count of `fix-*` steps;
  escalations = count of entries whose tier is higher than the previous
  entry for the same task; needs-human = `needs-human` statuses plus
  `human/*` steps; wall = per run, last `Ended` − first `Started`, summed;
  cost = nil when any agent entry has no cost.
- `Summarize(entries []metrics.Entry, selector string) (Summary, error)`;
  unknown selector → error.
- `Compare(a, b Summary) string`: a fixed-width table, one metric per row,
  columns A, B, delta (B−A, and % where A ≠ 0).
- `spindle bench compare <A> <B> [--json]`.
- Tests: hand-built entries for two labels; every metric definition; nil
  cost propagation; unknown selector.

- [ ] Write tests; fail; implement; pass.
- [ ] Write your report.
