# Heavy commands

**Spec:** `docs/spindle/2026-12-14-feat-heavy-commands/spec.md` (R1-R5)
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

```spindle-run
type = "feat"
slug = "heavy-commands"
```

Rules for every leaf:
- Base: `bench/spindle` at `baa3df1` or later. Go module `github.com/stanlrt/spindle`; Go code is `gofmt`-clean.
- Start long commands only with the leaf's `spindle run` line and wait with `spindle wait`. Never run `go test ./...`.
- Edit only the functions and lines the decisions name. Update existing assertions the change breaks; never delete a test case to make it pass.
- `heavy` never changes what a command does, only how it runs: no golden file under `internal/engine/testdata/` changes, because no existing plan sets `heavy`.

| Symbol | Producer |
|---|---|
| `model.ValidExclusive` | 1.1 |
| `config.Heavy` | 1.2 |
| `config.Machine.Heavy` | 1.2 |
| `config.Heavy.EnvList` | 1.2 |
| `plan.Task.Heavy` | 2.1 |
| `graph.RunLine` | 2.3 |

## Task 1: The machine's heavy policy and `spindle run --heavy`

```spindle-task
id = "1"
integration_test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/model/ ./internal/config/ ./internal/jobs/"
```

### Task 1.1: Move the exclusive name rule to `model`

Decisions:
- New file `internal/model/exclusive.go` with `func ValidExclusive(arg string) bool`. Move the body, the doc comment and the regexp `^[a-z0-9][a-z0-9._-]{0,63}$` (today `exclusiveName` in `internal/jobs/exclusive.go:33`) unchanged: an absolute path is valid when `filepath.Clean(arg) == arg` and it holds no comma; anything else must match the regexp.
- `internal/jobs/exclusive.go`: delete `exclusiveName`; `ValidExclusive` stays, with the doc comment `// ValidExclusive is model.ValidExclusive.` and the body `return model.ValidExclusive(arg)`. Drop the `regexp` import if nothing else uses it.
- New `internal/model/exclusive_test.go`: the cases of `TestValidExclusive` in `internal/jobs/exclusive_test.go:56`: valid `go-heavy`, `a.b_c`, `9x`, `/tmp/go-heavy.lock`, 64 x `a`; invalid `""`, `-x`, `A`, `a/b`, `rel/x.lock`, `/tmp/../x`, 65 x `a`, `/tmp/a,b.lock`.
Review Focus: a path with a comma; a path that is not clean; 64 and 65 characters; the jobs wrapper keeps every jobs test green.

```spindle-task
id = "1.1"
files = ["internal/model/exclusive.go", "internal/model/exclusive_test.go", "internal/jobs/exclusive.go"]
produces = ["model.ValidExclusive"]
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/model/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run Exclusive ./internal/jobs/"
risk = []
```

### Task 1.2: `[machine.heavy]` in the user config

Decisions:
- `internal/config/config.go`: new type

  ```go
  // Heavy is the machine's load policy for heavy commands: spindle run
  // --heavy applies it. The zero value is no policy.
  type Heavy struct {
  	// Env sets variables in a heavy job's command, replacing inherited values.
  	Env map[string]string `toml:"env"`
  	// Exclusive names the locks a heavy job holds while it runs, in the
  	// forms spindle run --exclusive takes (model.ValidExclusive).
  	Exclusive []string `toml:"exclusive"`
  }
  ```

  and `func (h Heavy) EnvList() []string`: one `NAME=value` entry per `Env` key, sorted by name; nil for an empty map. `Machine` gains the field `Heavy Heavy` with the doc `// Heavy is the load policy for heavy commands. Only the built-in and user layers may set it.`
- `internal/config/load.go`: `layerMachine` gains `Heavy Heavy \`toml:"heavy"\``. Add `{"machine", "heavy"}` to the user-only key list in `apply` (`load.go:347`), so a repo or workspace file that sets it fails with `machine.heavy: user config only`. Then, before the `pick` calls for `[machine]`, validate the layer's values: each `Env` name must match `^[A-Za-z_][A-Za-z0-9_]*$`, else `machine.heavy.env: %q is not a variable name`; a name that starts with `SPINDLE_` fails with `machine.heavy.env: %q: SPINDLE_ variables are reserved`; each `Exclusive` entry must pass `model.ValidExclusive`, else `machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path`. Check env names in sorted order, so the first error is stable. Copy with `pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")` and the same for `exclusive`.
- `defaults.toml` does not change: the default is no policy.
- New `internal/config/heavy_test.go`, using `setUser` and `repoWith` from `config_test.go:26,50`.
Review Focus: a user file with env and exclusive loads them, `EnvList` is sorted; no policy gives an empty `EnvList` and nil `Exclusive`; a repo `spindle.toml` with `[machine.heavy]` fails with `machine.heavy: user config only`; `env = { "1X" = "a" }` and `env = { SPINDLE_RUN = "x" }` fail with their messages; `exclusive = ["rel/x.lock"]` fails.

```spindle-task
id = "1.2"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/heavy_test.go"]
produces = ["config.Heavy", "config.Machine.Heavy", "config.Heavy.EnvList"]
consumes = ["model.ValidExclusive"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/"
risk = []
```

### Task 1.3: `spindle run --heavy`

Decisions:
- `internal/jobs/jobs.go`: `Job` gains `Heavy bool \`json:"heavy,omitempty"\`` (started with `--heavy`) and `Env []string \`json:"env,omitempty"\`` (the policy's `NAME=value` entries set in the child's environment). New `type StartOptions struct { Exclusive []string; Heavy bool; Env []string }` and `func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error)`: the body of today's `StartExclusive` moves into it, with `names` read from `o.Exclusive`, and the record also sets `Heavy` and `Env`. `StartExclusive` keeps its signature and returns `StartWith(..., StartOptions{Exclusive: names})`.
- In `supervise` (`jobs.go:371`) the child gets the policy env before the tags: `cmd.Env = withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), ...)` with the same `withExclusive` arguments as today. New `func withEnv(base, set []string) []string`: `base` without every entry whose name (text before the first `=`) is set in `set`, then `set` appended in order. So a policy value replaces an inherited one, and spindle's tags always win.
- `internal/jobs/command.go` `runMain`: new flag `heavy := flags.Bool("heavy", false, "apply the machine's heavy policy ([machine.heavy] in the user config)")`; the usage line becomes `usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD [ARG...]`. After `openHere`, when `*heavy` is set: `cfg, _, err := config.Load(repo.Root)`; on error print `spindle run: <err>` and return 1 before any job starts. Append `cfg.Machine.Heavy.Exclusive` to the exclusive names and use `cfg.Machine.Heavy.EnvList()` as the env. Both start calls become `StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})`. With no policy set, `--heavy` adds nothing and still records `Heavy`.
- `spindle jobs`: the text command column starts with `heavy ` for a heavy job, before the `excl=` part (`exclusiveText`, `command.go:223`); the JSON row gains `Heavy bool \`json:"heavy,omitempty"\``.
- New `internal/jobs/heavy_test.go` with `//go:build unix`. Use `newRepoHere` (`jobs_test.go:1064`), `withHostDir` (`exclusive_test.go:32`), `cleanupJob` (`jobs_test.go:187`), `waitEnded` (`jobs_test.go:249`); point the user config at a temp dir with `t.Setenv("XDG_CONFIG_HOME", dir)` and write `dir/spindle/config.toml`. The policy lock in these tests is a name under `withHostDir` (for example `heavy-t`), never `/tmp/go-heavy.lock`: the leaf's own test command holds that file through `flock`, so the job would queue until the test times out.
Review Focus: a heavy job's command sees the policy value, not an inherited one (`t.Setenv("GOMAXPROCS", "9")`, policy `"2"`, command `sh -c 'echo "$GOMAXPROCS"'`, log holds `2`); `runMain --heavy` records `Heavy`, the env and the policy's named lock in `Exclusive`; a user config that fails to load exits 1 and starts no job; a job without `--heavy` gets no policy env; `spindle jobs` text shows `heavy`.

```spindle-task
id = "1.3"
files = ["internal/jobs/jobs.go", "internal/jobs/command.go", "internal/jobs/heavy_test.go"]
produces = []
consumes = ["config.Machine.Heavy", "config.Heavy.EnvList"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/"
risk = ["process-control"]
```

## Task 2: Plans mark heavy commands; run lines carry `--heavy`

```spindle-task
id = "2"
integration_test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/ ./internal/graph/ ./internal/fuzz/... && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Brief|RunCommands|Golden' ./internal/engine/"
```

### Task 2.1: The `heavy` key of a `spindle-task` block

Decisions:
- `internal/plan/plan.go`: `Task` gains `Heavy bool` after `IntegrationTest`, with the doc `// Heavy marks the task's command heavy: a leaf's Test, a parent's IntegrationTest. Its run lines carry spindle run --heavy.`
- `internal/plan/parse.go`: `rawTask` gains `Heavy bool \`toml:"heavy"\``; `addTask` copies it to `Task.Heavy`. A value that is not a boolean is a parse error through the existing `decodeBlock` path. No other check: `heavy` on a task with no command is allowed and has no effect.
- New `internal/plan/heavy_test.go`, using `Parse` on inline plan text.
Review Focus: a leaf with `heavy = true`; a parent with `heavy = true`; an absent key gives false; `heavy = "yes"` fails with an error that names the plan line; `heavy = false`.

```spindle-task
id = "2.1"
files = ["internal/plan/plan.go", "internal/plan/parse.go", "internal/plan/heavy_test.go"]
produces = ["plan.Task.Heavy"]
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/"
risk = []
```

### Task 2.2: A changed `heavy` is a bookkeeping plan change

Decisions:
- `internal/plan/diff.go` `Classify`: when `ot.Heavy != nt.Heavy`, set `bookkeeping = true` and `differ[id] = true`, next to the produces and consumes check (`diff.go:91`). The doc of `ChangeBookkeeping` becomes `only produces, consumes, heavy or shared-symbols rows differ.`
- `internal/plan/diff_test.go`: add the cases below.
Review Focus: only `heavy` toggled gives `ChangeBookkeeping`; `heavy` toggled with a changed `test` gives `ChangeStructural`; `heavy` toggled with an added file gives `ChangeStructural` (bookkeeping with files added); an unchanged `heavy` gives `ChangeNone`.

```spindle-task
id = "2.2"
files = ["internal/plan/diff.go", "internal/plan/diff_test.go"]
produces = []
consumes = ["plan.Task.Heavy"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/plan/"
risk = []
```

### Task 2.3: Run lines of heavy tasks carry `--heavy`

Decisions:
- `internal/graph/rules.go`: `RunLine(step string, shell []string, cmd string, heavy bool) string`. Not heavy: unchanged output. Heavy: `spindle run --step <step> --heavy -- <shell words> '<cmd>'`. Update its doc comment.
- `walker.command` (`rules.go:413`) keeps its signature and passes `heavy` = the step's plan task is heavy: `task != ""`, `w.in.Plan` not nil, `w.in.Plan.Tasks[task]` not nil and its `Heavy` set. A code check carries its leaf's id, a parent check its parent's id, a gate `""`, so gates are never heavy.
- `internal/engine/record.go` (`record.go:262`): the `## Run` lines of a writer brief pass `heavy` = `p.leaf(s.Task)` is not nil and its `Heavy` is set. A final fix has no task, so its gate lines are not heavy.
- `internal/graph/joblines_test.go`: `TestRunLine` gains the heavy case `spindle run --step task-1/code-check --heavy -- sh -c 'go test ./...'`. Add a test that `w.command("task-1/code-check", "1", "make check")` has `--heavy` in `Step.Run` when `in.Plan.Tasks["1"].Heavy` is set and not otherwise (build the walker as `TestDecideJobLineOncePerStep` does), and that `w.command(GateStep("g"), "", "make gate")` never has it.
Review Focus: a heavy leaf's code check; a heavy parent's parent check; a gate step; a nil plan; a non-heavy step's line is byte-identical to before.

```spindle-task
id = "2.3"
files = ["internal/graph/rules.go", "internal/graph/joblines_test.go", "internal/engine/record.go"]
produces = ["graph.RunLine"]
consumes = ["plan.Task.Heavy"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/graph/ && GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Brief|RunCommands' ./internal/engine/"
risk = ["cross-module-invariant"]
```

### Task 2.4: Engine tests for heavy run lines

Decisions:
- `internal/engine/brief_run_test.go`: add `TestBriefRunLineHeavy`. Start a plan whose leaf block adds `heavy = true` (as `TestBriefRunLine` in `done_report_test.go:122` starts one: `e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nheavy = true\nrisk = []\n"})`). The `task-1/implement` brief ends with `spindle run --step task-1/implement --heavy -- sh -c 'true'` and the copy line; after the writer is done, the `task-1/code-check` step's `Run` is `spindle run --step task-1/code-check --heavy -- sh -c 'true'`.
- Add `TestBriefRunLineNotHeavy`: the same plan without `heavy` gives lines without `--heavy`.
Review Focus: the implement brief line; the code-check step line; a plan without `heavy`.

```spindle-task
id = "2.4"
files = ["internal/engine/brief_run_test.go"]
produces = []
consumes = ["graph.RunLine"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'BriefRunLine' ./internal/engine/"
risk = []
```

## Task 3: Agents and docs learn `--heavy`

```spindle-task
id = "3"
integration_test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./templates/ ./skills/ ./internal/shellcheck/"
```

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

### Task 3.2: `check-shell` names `--heavy`

Decisions:
- `internal/shellcheck/command.go:22`: `message` becomes `spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>`.
- `internal/shellcheck/command_test.go:50`: `wantMsg` follows.
Review Focus: the exact message text; the allow and deny cases do not change.

```spindle-task
id = "3.2"
files = ["internal/shellcheck/command.go", "internal/shellcheck/command_test.go"]
produces = []
consumes = []
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/shellcheck/"
risk = []
```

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
