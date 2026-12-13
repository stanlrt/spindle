# Fix the dogfood gaps outside the statechart

Re-cut against the statechart before running; see .spindle/notes/bug-classes.md

**Spec:** `docs/specs/2026-12-15-dogfood-designs.md` S5, S6.2 (long-command check), S6.4, S6.5 (Claude Code async wake hook), S7.2, S8.1 to S8.6, S11.1, S11.3, S11.5, S12, S13, S15 (keys of these sections), S16 (relay markers, lint, skill text); seams gaps 12 (converting-plans), 61, 62, 64, 67 (interim finish steps), 70; fix-pr gaps 5, 6, 8. The fuzz defects, gaps 56, 57, 58, 65, 68, 72, the agent-stop guard, the subagent shell denies, the dispatch agent type and the writer cap are in plan `2026-12-13-fix-run-traps` (B0+).
**Goal:** Close the dogfood gaps the spec places outside the statechart that B0+ leaves open.

```spindle-run
type = "fix"
slug = "dogfood-gaps"
```

Requires repo config: `[thresholds] max_files = 5, max_diff_lines = 2000`. Leaves above 3 files: 2.3, 4.3, 4.6, 5.1, 5.2, 6.2, 6.4, 6.5, 7.1, 7.2, 7.3 (every other leaf has at most 3).

Base: main after plan `2026-12-13-fix-run-traps` (B0+) merged (`WriteNext` with `NextFormat`, `spindle wait`, the run guard, the agent-stop guard and `<run dir>/stop-guard`, `state.StepFacts`, `state.ItemState.Kept`, `shellcheck.Call` exist). One Go package dir per leaf, except 4.6 (`cmd/spindle/main_test.go` pins `spindle plan` exit code) and 6.2 (`templates/question.md`). Leaves that share a file sit in different parents and are ordered by a symbol edge. Each leaf ends with its exact `spindle run` line.

Out of scope (chart or later plans): S1, S3, S4, S7.1, S8.7, S11.2, S11.4 grants, S10 `report/<step>`, the S16 question queue and `relay:` block, every S14 row, the S11.5 `human/orphan-files` check (a chart `finishing` entry action, S14; adding it to the current graph would end the W1-a and W1-N1 fuzz episodes at a human step instead of the stuck violation their known-failing lines pin), the S8.1 promotion triggers (size promotion and `max_diff_lines` stay as they are; S14 lists them as chart behaviour), install follow-ups (1) to (5), and everything in B0+.

| Symbol | Producer |
|---|---|
| `state.Store.StepDir` | 1.2 |
| `plan.Task.Kind` | 4.1 |
| `plan.Task.After` | 4.1 |
| `plan.Task.Changes` | 4.1 |
| `plan.Plan.Constraints` | 4.1 |
| `plan.Problem.Rule` | 4.2 |
| `plan.Limits.Done` | 4.2 |
| `config.Thresholds.QuickMaxFiles` | 4.3 |
| `pathclass.Tests` | 4.4 |
| `sizecheck.KindOf` | 4.5 |
| `sizecheck.ReviewHints` | 4.5 |
| `engine.PlanProblems` | 4.6 |
| `gitx.Repo.DiffNumstat` | 4.7 |
| `config.HarnessCaps.AdvisorMode` | 5.1 |
| `config.HarnessCaps.Hooks` | 5.1 |
| `config.StartRungWarnings` | 5.1 |
| `shellcheck.RegisterLongCheck` | 5.2 |
| `shellcheck.Traps` | 5.2 |
| `jobs.RegisterEnvSource` | 6.1 |
| `ask.RequireExample` | 6.2 |
| `config.Commands.Env` | 6.4 |
| `config.Machine.CPUWaitMinutes` | 6.4 |

## Task 1: State and graph rules

```spindle-task
id = "1"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/state ./internal/graph'
```

### Task 1.2: Step dirs

Decisions:
- `Store.StepDir(step string, attempt int) string` = `<run dir>/steps/<FileName(step, attempt) without .md>`; the proposed plan path is `StepDir(...)/plan.proposed.md`.
Tests (`stepdir_test.go`): path shapes.
Review Focus: step ids with `/` and `@` in file names.

```spindle-task
id = "1.2"
files = ["internal/state/state.go", "internal/state/stepdir_test.go"]
produces = ["state.Store.StepDir"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state'
risk = ["parsing-semantics"]
```

spindle run --step task-1.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state'

### Task 1.3: Graph rules: `after`, `changes` check, replan template

Decisions (`internal/graph/rules.go`):
- `after`: a leaf is not scheduled until every task in `t.After` is done (a leaf: committed; a parent: every leaf under it committed). Wait line `task-<id>: waits for task-<a> (after)`.
- A leaf with `Changes` runs its test, then each `[gates] always` gate command unscoped, joined with ` && `, as its code check.
- `task-<id>/replan` steps carry `Template: "replan"`.
Tests (`rules_b1_test.go`): after on a leaf and on a parent, the code-check command of a `changes` leaf, replan template.
Review Focus: an `after` naming a finished parent; an `after` naming a parent whose leaves are partly committed; no always gate configured; the World runs plans without `after` unchanged.

```spindle-task
id = "1.3"
files = ["internal/graph/rules.go", "internal/graph/rules_b1_test.go"]
produces = []
consumes = ["plan.Task.After", "plan.Task.Changes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz -short'
risk = ["cross-module-invariant"]
```

spindle run --step task-1.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz -short'

## Task 2: Engine passes, briefs and output

```spindle-task
id = "2"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz ./internal/engine'
```

### Task 2.1: Pass: leaf count, env, stop-guard notes

Decisions:
- `loadPlan` validates with `plan.Limits.Done` = committed leaves, so `max_leaves` counts unfinished leaves.
- `env.go`: `func init()` calls `jobs.RegisterEnvSource(func(root string) []string)`, which loads config and returns `[commands] env` as sorted `K=V` pairs (nil on error).
- Each pass notes stop-guard events once: for each `<run dir>/stop-guard` file (written by B0+) `<step>.gaveup` or `no-step-<n>` without a `.noted` twin, write a ledger note (`stop guard allowed <step> after 2 blocks`, `subagent stopped with no step id`) and create the twin.
Tests (`pass_b1_test.go`): `max_leaves` with committed leaves, env source output, notes written once.
Review Focus: env with an invalid key ignored; notes on a finished run.

```spindle-task
id = "2.1"
files = ["internal/engine/engine.go", "internal/engine/env.go", "internal/engine/pass_b1_test.go"]
produces = []
consumes = ["jobs.RegisterEnvSource", "plan.Limits.Done", "config.Commands.Env"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPassB1|TestStall|TestPlanRunGolden"'
risk = ["cross-module-invariant"]
```

spindle run --step task-2.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPassB1|TestStall|TestPlanRunGolden"'

### Task 2.2: Proposed plans, brief sections, review package

Decisions (`internal/engine/record.go`):
- S11.1: `done plan-review fixed` reads `<StepDir>/plan.proposed.md`. Missing: refuse `fixed needs <path>; write the full proposed plan there`. Byte-equal to the live plan: refuse `the proposed plan equals the live plan; report pass`. `PlanProblems` errors: refuse with every problem. Else write it over the live plan atomically and adopt as today.
- Round cap: when the cap stops a re-review, ledger note and step note `plan review cap reached: fix of round <n> not re-reviewed by an agent`.
- The plan-review brief names the proposed path and says `run spindle plan check <path> until it prints ok`.
- Writer and reviewer briefs start with `## Constraints` and `plan.Plan.Constraints` when set.
- With `AdvisorMode == "ambient"`, a `logic` leaf with a risk tag gets `## Advisor`: `Call the advisor before your first edit, and when stuck after one failed attempt.`
- Gap 61: the task-review package covers every file the task's implement and fix rounds wrote: declared files, `ItemState.Kept`, and each file changed between the item's `BaseTree` and the review tree that no other uncommitted leaf declares (the live plan file excluded).
- Task-review briefs add `## Review depth` with `sizecheck.ReviewHints` over `gitx.Repo.DiffNumstat(BaseTree, tree, files)`: lines outside `tests`-trait files, pure renames excluded.
Tests (`record_b1_test.go`): the review package lists an undeclared file a fixer wrote; the three refusals and adoption, cap note, constraints and advisor sections, review depth text.
Review Focus: a proposed plan that changes the plan path folder; constraints absent; a kept file in the package.

```spindle-task
id = "2.2"
files = ["internal/engine/record.go", "internal/engine/record_b1_test.go"]
produces = []
consumes = ["state.ItemState.Kept", "engine.PlanProblems", "plan.Plan.Constraints", "sizecheck.ReviewHints", "gitx.Repo.DiffNumstat", "state.Store.StepDir", "config.HarnessCaps.AdvisorMode"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestRecordB1|TestStallPlanReviewFixedBounded|TestBrief"'
risk = ["parsing-semantics", "concurrency"]
```

spindle run --step task-2.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestRecordB1|TestStallPlanReviewFixedBounded|TestBrief"'

### Task 2.3: Start warnings, output by capability, finish steps

Decisions:
- `start` prints each `config.StartRungWarnings` line after `started run`.
- `command.go` builds the `engine.NextFormat` that `WriteNext` takes: with `subagent-stop-block` in `HarnessCaps.Hooks` the agent done flags are empty; else they are `--tokens <n>` or `--input-tokens <n> --output-tokens <n>` per caps `tokens`. The wake line is `wake: the harness wakes you; end the turn` with `async-wake`, else `wake: start spindle wait in the background, then end the turn`.
- Gap 70 (`output.go`): a human step's block adds the answer format after its `done` line: `answer file: +++ TOML front matter: choice = <option number> (omit for an open answer), note = "<text>", accept = false (true accepts open findings), then +++; see spindle template question`.
- Gap 67 (interim until the forges PR): the `finish` block prints numbered integration steps as exact commands, built in `command.go` into `NextFormat.Finish`: (1) sync onto the base branch: `git rebase <base>` when the branch has no upstream, else `git merge <base>`; (2) each configured `[gates]` command, unscoped; (3) `git push -u origin <branch>`; (4) write `<run dir>/change-body.md` from the repo template (`.github/pull_request_template.md` when present) and the run summary, then, when the `origin` URL is on GitHub, `gh pr create --body-file <run dir>/change-body.md`, else `open the change request with your forge's tool; spindle has no command for this forge yet`; (5) watch the checks of the head SHA (`git rev-parse HEAD`; on GitHub `gh pr checks --watch`); (6) `merge: ask the human (merge policy ask)`. The GitHub detection lives only here and moves to the forge adapter later.
- `jobcmd.go`: the default job wait is caps `foreground_bound` minus 20 s (100 s when unset).
Tests (`output_caps_test.go`): the finish steps for a pushed and an unpushed branch, a GitHub and a non-GitHub remote, the human answer-format lines, done line per caps, wait default.
Review Focus: caps unset; no gates configured in the finish steps; a non-GitHub remote.

```spindle-task
id = "2.3"
files = ["internal/engine/output_caps_test.go", "internal/engine/command.go", "internal/engine/jobcmd.go", "internal/engine/output.go"]
produces = []
consumes = ["config.HarnessCaps.Hooks", "config.StartRungWarnings"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestOutputCaps|TestWriteNext|TestWait"'
risk = []
```

spindle run --step task-2.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestOutputCaps|TestWriteNext|TestWait"'

## Task 4: Plan format and checks

```spindle-task
id = "4"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan ./internal/config ./internal/pathclass ./internal/sizecheck ./internal/gitx ./cmd/spindle'
```

### Task 4.1: Parse `kind`, `after`, `changes`, constraints

Decisions: `Task.Kind string` (`logic` default, or `mechanical`; any other value is a parse error naming both), `Task.After []model.TaskID`, `Task.Changes []string`; leaf keys, except `after`, which parents may set. `Plan.Constraints string`: the body of one `spindle-constraints` fence in the preamble; a second fence, or one after the first task heading, is a parse error.
Tests (`parse_b1_test.go`): each key, defaults, the errors.
Review Focus: `kind` on a parent is an error; constraints fence inside a four-backtick example is ignored.

```spindle-task
id = "4.1"
files = ["internal/plan/parse.go", "internal/plan/plan.go", "internal/plan/parse_b1_test.go"]
produces = ["plan.Task.Kind", "plan.Task.After", "plan.Task.Changes", "plan.Plan.Constraints"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan'
risk = ["parsing-semantics"]
```

spindle run --step task-4.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan'

### Task 4.2: Validate order, sharing and changes

Decisions (`validate.go`):
- `Problem` gains `Rule`, `Key` (config key or empty), `Fix`, `Warning bool`; `Error()` stays `Msg` (tests pin it); `plan check` prints the fields. Every existing check sets them (depth `max_depth`, children `max_children`, leaves `max_leaves`).
- `Limits.Done map[model.TaskID]bool`: leaves in it do not count toward `max_leaves`.
- Order = symbol edges plus `after` (a parent in `after` stands for its leaves), transitive. Errors: unknown `after` id; `after` into the task's own subtree; any cycle through both edge kinds.
- Siblings may share a file when the pair is ordered; every unordered pair is reported at once with fix `add after = ["<earlier id>"] to task <later id>, or move the shared file to one task`.
- Warning: a parent with one child (`a parent with one child adds no structure; use after`).
- `changes`: each unfinished leaf that consumes a changed symbol must be ordered before the changer; else error with fix `order task <consumer> before task <changer> (after or a symbol chain), or use expand/contract`.
Tests (`validate_b1_test.go`): every rule, all collisions in one call, warning not counted as an error by callers, `Done` and `max_leaves`.
Review Focus: a three-sibling share where only one pair is ordered; after through a parent; a changes task that consumes its own symbol.

```spindle-task
id = "4.2"
files = ["internal/plan/validate.go", "internal/plan/validate_b1_test.go"]
produces = ["plan.Problem.Rule", "plan.Limits.Done"]
consumes = ["plan.Task.After", "plan.Task.Changes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan'

### Task 4.3: Threshold keys and migration

Decisions: `Thresholds` gains `MaxLogicFiles` 5, `MaxCodeLines` 15, `MaxConstraintLines` 40, `MechanicalChurn` 20, `ReviewDiffLines` 300, `QuickMaxFiles` 3, `QuickMaxBriefLines` 150 (`defaults.toml`, `load.go` picks, positive-value checks). A layer that sets `max_files` sets `quick_max_files` and adds one warning `thresholds.max_files is deprecated; use quick_max_files`. `MaxFiles` stays as a deprecated mirror of `QuickMaxFiles` (existing tests read it). `max_diff_lines` keeps working (S8.1 promotion is chart work). `CheckTraits` accepts every name in `pathclass.Traits`.
Tests (`thresholds_test.go`): defaults, override per layer, the warning once per layer, the trait check.
Review Focus: both `max_files` and `quick_max_files` set in one layer (quick wins, warning still shown); user versus repo layer order.

```spindle-task
id = "4.3"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/checks.go", "internal/config/defaults.toml", "internal/config/thresholds_test.go"]
produces = ["config.Thresholds.QuickMaxFiles"]
consumes = ["pathclass.Tests"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'
risk = []
```

spindle run --step task-4.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'

### Task 4.4: `tests` trait

Decisions: `pathclass.Tests = "tests"`; `pathclass.Traits = []string{Docs, Schema, Tests}` (the closed list). The built-in `tests` class carries the trait through the existing rule (a class named like a trait carries it unless its table sets `traits`).
Review Focus: Docs and Schema behaviour unchanged.

```spindle-task
id = "4.4"
files = ["internal/pathclass/pathclass.go", "internal/pathclass/pathclass_test.go"]
produces = ["pathclass.Tests"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/pathclass'
risk = []
```

spindle run --step task-4.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/pathclass'

### Task 4.5: Size by change kind

Decisions (`sizecheck.go`):
- `KindOf(cfg *config.Config, t *plan.Task) string`: `tests` when every file has the tests trait, `docs` when every file has the docs trait, else `t.Kind`.
- `Leaf`: `logic` counts files without the tests trait against `max_logic_files` and their module roots against `max_modules`; `mechanical`, `tests`, `docs` have no file or module limit. Every kind: brief lines against `max_brief_lines`. `Verdict.Warnings []string`: a code fence longer than `max_code_lines` whose lines are not all signatures (`func`, `type`, a method line or a blank line) warns.
- `Quick` uses `quick_max_files` and `quick_max_brief_lines`.
- `ReviewHints(kind string, lines, files int, th config.Thresholds) []string`: logic above `review_diff_lines` gives `review in depth: <n> changed lines > review_diff_lines <limit>`; mechanical with mean above `mechanical_churn` gives `important: declared mechanical, mean churn <m> lines per file`.
- `Promote` is unchanged.
Tests (`sizecheck_kind_test.go`; `sizecheck_test.go` moves from `MaxFiles` to the new keys): each kind, warnings, quick keys, both hints and their absence.
Review Focus: a leaf with only test files; zero files; a fence of signatures only.

```spindle-task
id = "4.5"
files = ["internal/sizecheck/sizecheck.go", "internal/sizecheck/sizecheck_kind_test.go", "internal/sizecheck/sizecheck_test.go"]
produces = ["sizecheck.KindOf", "sizecheck.ReviewHints"]
consumes = ["plan.Task.Kind", "pathclass.Tests", "config.Thresholds.QuickMaxFiles"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/sizecheck'
risk = []
```

spindle run --step task-4.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/sizecheck'

### Task 4.6: `plan check` messages, traps, `spindle plan`

Decisions:
- `PlanProblems(root string, cfg *config.Config, pl *plan.Plan, done map[model.TaskID]bool) (errs, warns []string)`: `Validate` problems as `<msg> (rule <rule>; limit <key>); fix: <fix>`, size reasons with their limit key and fix, constraints longer than `max_constraint_lines`, `shellcheck.Traps` over each leaf `Section` with its `spindle-task` block removed and over the constraints (error: `brief tells agents to run <trap>; use spindle run and spindle wait`; `test` strings are not checked), and a warning for a `changes` leaf when `[gates] always` is empty. `planCheckMain` prints every error and warning in one pass (`warning:` prefix; warnings alone exit 0).
- `spindle plan` with no subcommand prints the format (`planformat.go`: task block keys, `kind`, `after`, `changes`, the constraints block) and each limit as `<key> = <effective value>`, exit 0. `TestRunCommandsAreRegistered` expects exit 0.
Tests (`plancheck_b1_test.go`): one plan with several problems lists all with keys, traps found and test strings exempt, a flock inside a `spindle run` argv is not a trap, format output.
Review Focus: warnings never fail start; trap text inside a fenced example in a brief still counts; quick mode keys.

```spindle-task
id = "4.6"
files = ["internal/engine/new.go", "internal/engine/planformat.go", "internal/engine/plancheck_b1_test.go", "cmd/spindle/main_test.go"]
produces = ["engine.PlanProblems"]
consumes = ["plan.Problem.Rule", "sizecheck.KindOf", "shellcheck.Traps"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./cmd/spindle -run "TestPlanCheck|TestPlanFormat|TestRunCommandsAreRegistered"'
risk = ["parsing-semantics"]
```

spindle run --step task-4.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./cmd/spindle -run "TestPlanCheck|TestPlanFormat|TestRunCommandsAreRegistered"'

### Task 4.7: Numstat with renames

Decisions: `type NumStat struct { Path string; Added, Deleted int; Renamed bool }`; `(r *Repo) DiffNumstat(ctx context.Context, a, b string, paths ...string) ([]NumStat, error)` runs `git diff --numstat -z -M100% a b -- <literal paths>`; a pure rename is one entry with `Renamed` and 0/0; binary files count 0.
Review Focus: paths with spaces and tabs; rename with edits (not pure).

```spindle-task
id = "4.7"
files = ["internal/gitx/numstat.go", "internal/gitx/numstat_test.go"]
produces = ["gitx.Repo.DiffNumstat"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/gitx -run TestDiffNumstat'
risk = ["parsing-semantics"]
```

spindle run --step task-4.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/gitx -run TestDiffNumstat'

## Task 5: Harness capabilities, guards and admission

```spindle-task
id = "5"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config ./internal/shellcheck ./hooks ./internal/doctor ./internal/admit'
```

### Task 5.1: Capabilities: advisor mechanism, hooks, bound, tokens

Decisions:
- `HarnessCaps` gains `AdvisorMode` (`""`, `per-dispatch`, `ambient`; `Advisor` stays true when set), `Hooks []string` (closed list: `stop-block`, `pre-tool-deny-ask`, `pre-tool-deny-shell`, `pre-tool-agent-id`, `subagent-stop-block`, `context-inject`, `async-wake`), `ForegroundBound` seconds, `Tokens` (`split` default, or `total`). Capability key `advisor` takes `true` (per-dispatch), `false` or a mode string.
- `defaults.toml` claude-code: `advisor = "ambient"`, `hooks` = every feature except `async-wake` (the async Stop hook of 5.4 is wired, but the capability is declared only after its smoke test passes), `foreground_bound = 120`, `tokens = "total"`.
- Ladder: with `ambient` the advisor rung is dropped.
- `StartRungWarnings(c *Config) []string`: one line per risk tag whose start rung differs from the rung without capability overrides, naming the override (`start rung of concurrency: mid, not advisor (capabilities.advisor = ambient)`).
Tests (`caps_test.go`, `models.golden` regenerated): decoding, ladder, warnings.
Review Focus: an unknown hook name is a config error; a repo layer overriding the mode; rung warnings with an explicit `[escalation.start]`.

```spindle-task
id = "5.1"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/defaults.toml", "internal/config/testdata/models.golden", "internal/config/caps_test.go"]
produces = ["config.HarnessCaps.AdvisorMode", "config.HarnessCaps.Hooks", "config.StartRungWarnings"]
consumes = ["config.Thresholds.QuickMaxFiles"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'
risk = []
```

spindle run --step task-5.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config'

### Task 5.2: Long-command check and trap finder

Decisions:
- `RegisterLongCheck(func(cmd string) (family string, median, bound time.Duration, ok bool))`.
- While a run is active, deny (exit 2, message names `spindle run --step <step> -- <cmd>`, then `spindle wait <job>`) a foreground command outside `spindle run` whose long check reports a median above the bound.
- `Traps(text string) []string`: raw flock outside a `spindle run` argv, `nohup`, a trailing `&`, `run_in_background`, a watcher tool name from a package list, `while`/`until` loops with `sleep`.
Tests (`shellcheck_b1_test.go`): the long-command deny and allow, traps.
Review Focus: `&&` is not a trailing `&`; a long command inside `spindle run` is allowed; no history.

```spindle-task
id = "5.2"
files = ["internal/shellcheck/shellcheck.go", "internal/shellcheck/command.go", "internal/shellcheck/traps.go", "internal/shellcheck/shellcheck_b1_test.go"]
produces = ["shellcheck.RegisterLongCheck", "shellcheck.Traps"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'
risk = ["security", "parsing-semantics"]
```

spindle run --step task-5.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'

### Task 5.4: Async wake hook

Decisions:
- S6.5 wake: a second `Stop` entry in async rewake mode runs `run-hook stop-wake`. That mode exits 0 when `spindle check` exits 2 (the blocking entry handles ready steps) or when no run is active; otherwise it runs `spindle wait --timeout 30m` and exits 2 with `run spindle next` on stderr only when the wait printed `run spindle next`. The async key names come from the hook docs; the payload and timing are UNVERIFIED: add a comment in `run-hook` and a skipped test `TestStopWakeSmoke` naming the manual smoke test (end a turn while a job runs; the session must wake).
Review Focus: missing binary fails open; the B0+ `SubagentStop` entry stays; the stop hook text stays `run spindle next`; stop-wake never blocks a ready run twice; no wait starts when no run is active.

```spindle-task
id = "5.4"
files = ["hooks/hooks.json", "hooks/run-hook", "hooks/hooks_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./hooks'
risk = ["platform-specific"]
```

spindle run --step task-5.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./hooks'

### Task 5.6: Doctor guarantees

Decisions: `guarantees.go` holds the S5 table (feature, guarantee, fallback). `doctor` loads config and prints, per guarantee, `enforced: <guarantee>` or `degraded: <guarantee> (fallback: <fallback>)` from `HarnessCaps(cfg.Harness).Hooks`.
Review Focus: config load failure prints a warning and skips the section.

```spindle-task
id = "5.6"
files = ["internal/doctor/doctor.go", "internal/doctor/guarantees.go", "internal/doctor/guarantees_test.go"]
produces = []
consumes = ["config.HarnessCaps.Hooks"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/doctor'
risk = []
```

spindle run --step task-5.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/doctor'

### Task 5.7: Fair admission and the long-command check

Decisions:
- CPU pressure alone queues a job at most `cpu_wait_minutes` (from its `QueuedAt`); after that a job whose memory fits above the floor starts. Memory pressure has no bound.
- The reason names the source: `cpu pressure 89% from non-spindle processes` when no spindle job runs on the host, else `cpu pressure 89% from spindle jobs (<n> running) and other processes`.
- Oldest first: queued jobs write `<running dir>/queued/<id>` with `QueuedAt`; a job does not start while an older queued job that fits waits (reason `older job <id> queued first`); the entry goes when the job starts or ends.
- `Install` also calls `shellcheck.RegisterLongCheck`: family by `Family`, median `WallSeconds` of that family from history, bound = caps `foreground_bound`.
Tests (`fair_test.go`): the bound, both reasons, oldest first, long check values.
Review Focus: a stale queued entry from a dead job; clock skew between QueuedAt and now; no history.

```spindle-task
id = "5.7"
files = ["internal/admit/admit.go", "internal/admit/family.go", "internal/admit/fair_test.go"]
produces = []
consumes = ["config.Machine.CPUWaitMinutes", "shellcheck.RegisterLongCheck"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/admit'
risk = ["concurrency", "platform-specific"]
```

spindle run --step task-5.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/admit'

## Task 6: Jobs, questions, command environment, status

```spindle-task
id = "6"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs ./internal/ask ./internal/config ./internal/status ./templates'
```

### Task 6.1: Job env

Decisions: `RegisterEnvSource(func(root string) []string)`; `StartExclusive` appends its pairs to the job environment (the job's `SPINDLE_*` tags win).
Tests (`env_test.go`): env reaches the child, tags win.
Review Focus: an empty source; a source that panics is not called twice.

```spindle-task
id = "6.1"
files = ["internal/jobs/jobs.go", "internal/jobs/env.go", "internal/jobs/env_test.go"]
produces = ["jobs.RegisterEnvSource"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'
risk = ["process-control"]
```

spindle run --step task-6.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs'

### Task 6.2: Question lint and rendering

Decisions: fix-pr gap 8: `Option.Example` and `Question.Example`; new `RequireExample(q *Question) error` (`question <id>: give an example in context or in each option`). `Validate` does not call it, so stored questions and answers keep parsing; `spindle ask` calls it (6.3). Gap 6: list items render one per line (`- <item>`), never joined with `; `. `templates/question.md` gets examples so its block still validates.
Tests (`example_test.go`): `RequireExample` refuses a missing example and accepts either place; list rendering.
Review Focus: an existing answered question file without examples still parses for `CheckAnswer`.

```spindle-task
id = "6.2"
files = ["internal/ask/ask.go", "internal/ask/render.go", "internal/ask/example_test.go", "templates/question.md"]
produces = ["ask.RequireExample"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/ask ./templates'
risk = ["parsing-semantics"]
```

spindle run --step task-6.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/ask ./templates'

### Task 6.3: `spindle ask` relay and repo root

Decisions: `Ask` also calls `ask.RequireExample`; the question fixtures in `engine_test.go` gain examples. `ask` prints the rendered question between `--- relay to the human verbatim ---` and `--- end relay ---`, then `write this text alone as a chat message; ask through the question tool only when spindle next says so`. Gap 5: the repo comes from the cwd, not the question file; outside a repo it prints `spindle ask: not in a git repository` and exits 1.
Review Focus: a question file outside the repo; `--step` output.

```spindle-task
id = "6.3"
files = ["internal/engine/ask.go", "internal/engine/ask_relay_test.go", "internal/engine/engine_test.go"]
produces = []
consumes = ["ask.RequireExample"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run TestAsk'
risk = []
```

spindle run --step task-6.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run TestAsk'

### Task 6.4: `[commands] env`, `cpu_wait_minutes`, models warnings

Decisions: `Commands.Env map[string]string` (`env`; keys match `[A-Za-z_][A-Za-z0-9_]*` and never start with `SPINDLE_`, else a config error); `Machine.CPUWaitMinutes *int` (layers like `max_cpu_pressure`, default 10, positive). `spindle models` prints `config.StartRungWarnings`.
Tests (`env_machine_test.go`): decoding, key errors, default, models output.
Review Focus: env in the user layer and the repo layer merge per key.

```spindle-task
id = "6.4"
files = ["internal/config/config.go", "internal/config/sections.go", "internal/config/load.go", "internal/config/models.go", "internal/config/env_machine_test.go"]
produces = ["config.Commands.Env", "config.Machine.CPUWaitMinutes"]
consumes = ["config.HarnessCaps.AdvisorMode", "sizecheck.KindOf"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config ./internal/sizecheck'
risk = []
```

spindle run --step task-6.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config ./internal/sizecheck'

### Task 6.5: Status: elapsed time, percent never falls

Decisions (`internal/status`):
- Gap 62: `Snapshot` gains `Started time.Time` (the run's `Created`), `PhaseSince time.Time` and `PhaseSeconds map[string]int64`. `Build` carries them from `prev` (same run); when the phase changes it adds `now - PhaseSince` to the old phase and resets `PhaseSince`. `RenderBrief` adds `elapsed <total> (<phase> <d>, ...)` in phase order, durations as `1h02m`/`12m`/`40s`; nothing when `Started` is zero.
- Gap 64: within a run the shown `Percent` is `max(prev.Percent, computed)` until the run finishes (100); a new run starts from the computed value.
Tests (`status_b1_test.go`; regenerate `brief-since.txt` and `snapshot.json`): phase durations across three builds, a percent that would fall is held, another run resets it.
Review Focus: a snapshot from an older schema without the new fields; `RenderLine` unchanged; other goldens stay byte-identical.

```spindle-task
id = "6.5"
files = ["internal/status/status.go", "internal/status/render.go", "internal/status/status_b1_test.go", "internal/status/testdata/golden/brief-since.txt", "internal/status/testdata/golden/snapshot.json"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status'
risk = []
```

spindle run --step task-6.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status'

## Task 7: Skills and templates

```spindle-task
id = "7"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills ./templates'
```

### Task 7.1: Skills

Decisions: `writing-plans`: run `spindle plan` first (it prints the format and limits; the skill names no numbers); `kind`, `after`, `changes`, the constraints block; expand/contract for breaking changes (add the new symbol, move callers, remove the old after them). New `converting-plans` skill (gap 12): drop process and command rules the templates own (raw flock, background shells, commit steps), move shared rules to the constraints block, split to the limits, order shared files with `after`, run `spindle plan check`. `spindle` loop skill: for `finish`, run the printed integration steps in order without asking; only the merge waits for the human; for a human step, write the answer file in the format the block prints (`spindle template question` shows it); one question at a time; write the relay text alone in plain chat and keep working; use the question tool only when `next` says so. `skills_test.go` covers the new skill.
Review Focus: no harness names; no numbers in writing-plans.

```spindle-task
id = "7.1"
files = ["skills/writing-plans/SKILL.md", "skills/converting-plans/SKILL.md", "skills/spindle/SKILL.md", "skills/skills_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills'
risk = []
```

spindle run --step task-7.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills'

### Task 7.2: Replan template and implementer note

Decisions: `templates/replan.md` (controller, no report block): the uncommitted work stays in the tree; split or reshape the task within the limits `spindle plan` prints; pass `--plan` only when the plan file moved; run the `done` line, which refuses a plan that fails `plan check`. Add `replan` to `Names`; `templates_test.go` skips the report checks for it. `implementer.md`: tests that spawn and inspect processes unset `SPINDLE_*` in their setup; a task with `changes` gets the repo-wide build as its code check.
Review Focus: `TestAllNamesPresentAndNoExtras` passes; no banned names.

```spindle-task
id = "7.2"
files = ["templates/replan.md", "templates/templates.go", "templates/templates_test.go", "templates/implementer.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'
risk = []
```

spindle run --step task-7.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'

### Task 7.3: Reviewer templates

Decisions: every template states once that the report file is mandatory and overrides any rule to return findings in the hand-back. `plan-reviewer.md`: for `fixed`, write the full proposed plan to the path in the brief and run `spindle plan check <path>` until it prints `ok`; grep the references of every `changes` symbol and report undeclared callers and breaking changes without expand/contract. `task-reviewer.md`: follow a `## Review depth` section.
Review Focus: the required phrases of `templates_test.go` stay; report examples still parse.

```spindle-task
id = "7.3"
files = ["templates/plan-reviewer.md", "templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md", "templates/plan-consultant.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'
risk = []
```

spindle run --step task-7.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'
