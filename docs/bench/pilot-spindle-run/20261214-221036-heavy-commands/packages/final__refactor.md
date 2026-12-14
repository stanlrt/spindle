# Review package: 25be19811d2b9a892787a95d1dc95297a83f6091..a81753938933564123f9c95a83ca1e2fc4c2d406
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)
# Context capped (-U10 shown): docs/specs/2026-12-13-spindle-design.md

## Files changed
 .xiper-keep                                        |   0
 docs/specs/2026-12-13-spindle-design.md            |  46 ++++++--
 .../spindle/2026-12-14-feat-heavy-commands/plan.md |   5 +-
 internal/config/config.go                          |  27 +++++
 internal/config/heavy_test.go                      |  76 ++++++++++++
 internal/config/load.go                            |  31 ++++-
 internal/engine/brief_run_test.go                  |  47 ++++++++
 internal/engine/record.go                          |   4 +-
 internal/graph/joblines_test.go                    |  27 ++++-
 internal/graph/rules.go                            |  22 +++-
 internal/jobs/command.go                           |  33 ++++--
 internal/jobs/exclusive.go                         |  14 +--
 internal/jobs/heavy_test.go                        | 129 +++++++++++++++++++++
 internal/jobs/jobs.go                              |  43 ++++++-
 internal/model/exclusive.go                        |  20 ++++
 internal/model/exclusive_test.go                   |  19 +++
 internal/plan/diff.go                              |   4 +-
 internal/plan/diff_test.go                         |  20 ++++
 internal/plan/heavy_test.go                        |  97 ++++++++++++++++
 internal/plan/parse.go                             |   2 +
 internal/plan/plan.go                              |   4 +-
 internal/shellcheck/command.go                     |   2 +-
 internal/shellcheck/command_test.go                |   2 +-
 skills/writing-plans/SKILL.md                      |  37 +++---
 templates/fixer.md                                 |   2 +-
 templates/implementer.md                           |   2 +-
 templates/templates_test.go                        |   4 +-
 27 files changed, 651 insertions(+), 68 deletions(-)

## Diff
diff --git a/.xiper-keep b/.xiper-keep
new file mode 100644
index 0000000..e69de29
# context capped: docs/specs/2026-12-13-spindle-design.md (function context over 400 lines; -U10 shown)
diff --git a/docs/specs/2026-12-13-spindle-design.md b/docs/specs/2026-12-13-spindle-design.md
index d31ade4..1f77bfd 100644
--- a/docs/specs/2026-12-13-spindle-design.md
+++ b/docs/specs/2026-12-13-spindle-design.md
@@ -360,29 +360,43 @@ check. "Gates ran on old code" cannot happen by construction.
     idle_minutes`, the job's idle alert carries the same text. An idle job
     that holds a name lists it (`holds exclusive "go-heavy"`).
   - Nesting: a supervisor puts the names it holds, and the names it
     inherited, in its child's `SPINDLE_EXCLUSIVE` variable. A nested `spindle
     run --exclusive <name>` whose name is in the inherited list, and whose
     parent job (`SPINDLE_PARENT_JOB`) is alive in the same jobs directory,
     runs under the parent's hold: it records the name as inherited and
     takes no lock. Any other nested job takes the lock normally, so a
     nested job of another worktree waits for its parent; the deadline
     chase surfaces that wait.
+- Heavy commands: `spindle run --heavy` applies the machine's `[machine.heavy]`
+  policy: its `exclusive` locks are taken like `--exclusive` names, and its
+  `env` entries are set in the command's environment, replacing inherited
+  values (spindle's job tags always win). Plans and steps say only that a
+  command is heavy; the policy is per machine. No policy: `--heavy` adds
+  nothing. `env` names are shell variable names, `SPINDLE_*` names are
+  reserved, and `exclusive` entries take the `--exclusive` forms; a repo file
+  that sets `[machine.heavy]` is a config error. A config that fails to load
+  refuses the job. The job record keeps
+  `heavy` and the env; `spindle jobs` shows `heavy`. A heavy command must not
+  take a policy lock itself (for example a script that runs `flock` on the
+  same file): the supervisor already holds it, so the command would wait
+  forever.
 - Raw `flock` from the agent's shell is refused while a run is active: a
   forked child of `flock` keeps the lock after its parent is stopped, and
   nothing tracks it. Where the harness has a pre-tool hook on its shell
   tool, the harness adapter passes the command text to `spindle
   check-shell`. It denies the call when the command reaches `flock` in
   command position (also after variable assignments, common wrappers such
   as `env`, `nice`, `nohup`, `timeout`, `sudo`, and inside `sh -c`,
   `$(...)` and backticks) outside the argv of `spindle run`, and a run is
-  active. The message points at `spindle run --exclusive`. A command it
+  active. The message points at `spindle run --heavy` and `spindle run
+  --exclusive`. A command it
   cannot parse, a missing run and any error allow the call. Core names no
   harness: each adapter registers a decoder for its hook payload.
 - Every job and every subagent dispatch has a deadline; a missed deadline
   becomes a "chase" step, never a silent hang.
 
 ### 3.6 Anti-stall invariants
 
 1. `next` never returns `wait` while any step is ready.
 2. Full gates are never ready while a review or UI finding is open.
 3. A UI check, with its fix loop, runs before gates, never after.
@@ -638,25 +652,29 @@ keeping finished work) if the implementer touches undeclared files, the diff
 passes ~300 changed lines, it reports BLOCKED for a design reason, or it fails
 review twice. All thresholds live in `spindle.toml`. Only "two valid designs
 exist" stays a judgment, and brainstorming asks the human about it.
 
 ### 4.2 Recursive plans
 
 writing-plans emits a task tree (depth ≤ 3, ≤ ~7 children per node, a leaf
 cap). Each node declares `files`, `produces` and `consumes` (by symbol).
 Prose stays markdown; each task's data is one fenced `spindle-task` TOML
 block (`id`, `files`, `produces`, `consumes`, `test`, `integration_test`,
-`open_questions`, `risk`, `refs`), and the preamble has one `spindle-run` block (`type`, one of
+`open_questions`, `risk`, `heavy`, `refs`), and the preamble has one `spindle-run` block (`type`, one of
 `[commit] types`, by default the Conventional Commits types `feat`, `fix`,
 `refactor`, `perf`, `docs`, `test`, `chore`; `slug`, kebab-case, at most 5
 words). Siblings,
 including top-level tasks, own disjoint files.
+`heavy = true` marks a leaf's `test` or a parent's `integration_test`; every
+run line of that command (code check, parent check, writer `## Run` lines)
+carries `--heavy`; gates are never heavy. Absent means not heavy. A change of
+`heavy` alone is a bookkeeping plan change (adopted without a plan review).
 `refs = ["<path>", ...]` lists the approved design references of the task
 (for example the approved mock files). Spindle passes each path verbatim to
 the implementer brief and to every reviewer brief of that task.
 `spindle plan check` reports an error for a task that writes UI paths when
 the design doc of the run records an approved mock and the task has no
 `refs`.
 Rules checked by code: leaf criteria (§4.1), unique producer per symbol
 across the whole tree (catches duplication between distant subtrees), no
 cycles, file ownership disjoint among siblings, budgets. Parents fix shared
 interfaces before splitting; a child that wants to change one escalates.
@@ -796,21 +814,23 @@ Skill files stay under ~500 words where possible (compaction re-attaches only
 the first 20 KB of a skill); detail lives in templates the engine points to.
 A CI lint rejects `$<digit>` in skill text (harnesses substitute skill
 arguments).
 
 ### 5.2 Implementer contract
 
 No git writes; own files only; scoped tests only; ask, don't guess; escalate
 with a status (DONE / DONE_WITH_CONCERNS / BLOCKED(reason: context |
 reasoning | design) / NEEDS_CONTEXT); report to a file, return a short form;
 self-review; long commands, browsers and long-lived tools via `spindle run
---step`; serialize with `spindle run --exclusive`, never a raw `flock`;
+--step`; run other heavy commands with `spindle run --heavy`, never with worker
+limits, lock files or a raw `flock`; serialize other commands with `spindle
+run --exclusive`;
 kill only by recorded PID or by tag; no lingering jobs or tagged
 processes at report time; ask the human only through `spindle ask`; read-only search subagents only; advisor only
 when stuck.
 
 ### 5.3 Visual work in brainstorming
 
 Two loops before any code: a **UI mock** (wireframe; the human comments, the
 agent revises) and a **visual preview** (accurate: animation, redesign;
 browser check, then human comments, then revise). In a repo that has UI code
 with reusable components, the agent builds the mock and the preview from the
@@ -1006,20 +1026,23 @@ return_minutes = 10                  # return digest threshold (§3.9)
 [deadlines]
 idle_minutes = 10                    # idle alert; 0 off; Linux only (§3.9)
 
 [notify]                             # user file or SPINDLE_WEBHOOK_URL only
 webhook = ""
 
 [machine]
 contain = "auto"                     # user file only; auto | on | off (§3.5)
 # min_free_mb = 2048                 # overrides the admission floor
 # max_cpu_pressure = 40              # Linux PSI only; elsewhere load is used
+# [machine.heavy]                    # user file only; spindle run --heavy (§3.5)
+# env = { GOFLAGS = "-p=1", GOMAXPROCS = "2" }
+# exclusive = ["/tmp/go-heavy.lock"]
 
 [[processes.shared]]                 # user file only; a user list replaces this one
 helper = "chrome_crashpad_handler"
 users  = ["chrome", "headless_shell", "chromium"]
 
 # [[processes.spare]]                # user file only; processes the step-end sweep spares (§3.5)
 # exe = "/usr/lib/jvm/java-21/bin/java"
 # arg = "GradleDaemon"               # optional: substring of one argv word
 
 # [statusline]
@@ -1038,21 +1061,21 @@ paths = ["internal/engine/**", "internal/graph/**", "internal/jobs/**"]
 implementer = { tier = "strong" }
 ```
 
 An override that sets only `tier` keeps the base `escalate_to`, minus the
 rungs that are not stronger than the new tier. An override may also set
 only `effort` or `escalate_to`.
 
 `[roles]`, `[artifacts]`, `[prices]`, `[commit]`, `[branch]`, `[commands]`,
 `[review]`, `[executor]` (except `pass_env`), `[integration]`, `[merge]`, `[[merge.gate]]`
 and `[status]` layer like every other key, so a repo file overrides the
-user file. `harness`, `[notify]`, `[machine] contain`, `[machine] max_writers`,
+user file. `harness`, `[notify]`, `[machine] contain`, `[machine] max_writers`, `[machine.heavy]`,
 `[executor] pass_env`, `[processes]`, `[statusline] embedded` and
 `[[statusline.wrapped]]` are read only from
 the built-in defaults and the user file (and `SPINDLE_WEBHOOK_URL`); a repo
 file that sets them is a config error.
 
 Config migration: a renamed key keeps working for one release. Spindle
 reads the old key in its own layer, applies it as the new key, and prints
 one deprecation warning that names the new key (`spindle start` and
 `spindle models` print them). Layer order decides across layers, as for
 every key. Within one layer, when the old and the new key set the same
@@ -1413,28 +1436,27 @@ task fails.
 - Go stdlib-first; minimal dependencies.
 - Tests: table tests for every state transition; recorded-state regression
   tests for every stall report (§3.6); golden tests for `next` output; review
   package and brief scripts ported with their existing test cases; CI smoke
   test per tested harness and forge.
 - Shared-machine rules for development (4 cores, 7.6 GB): serialize e2e and
   whole-project checks with `flock /tmp/spindle-<kind>.lock`; cap test
   workers while iterating; no lingering watchers or dev servers; check only
   changed files while iterating.
 - Go builds use RAM and disk heavily, and other projects on the machine run
-  Go too. Every Go compile, test or lint run executes as
-  `flock /tmp/go-heavy.lock <cmd>` with `GOFLAGS=-p=1` and `GOMAXPROCS=2`
-  while iterating. This lock is machine-wide, so other projects that
-  build Go can opt in to the same file. Inside a spindle run, `spindle
-  run --exclusive /tmp/go-heavy.lock -- <cmd>` replaces the raw `flock` (§3.5). With
-  `--exclusive /tmp/go-heavy.lock` the job shares the machine-wide lock
-  file with every other project that takes it with raw `flock`. No
-  gopls daemons or watchers are left running.
+  Go too. This machine's policy is `[machine.heavy]` with `env = { GOFLAGS =
+  "-p=1", GOMAXPROCS = "2" }` and `exclusive = ["/tmp/go-heavy.lock"]`. Plans
+  mark Go builds, tests and lint runs `heavy = true`; agents run every Go
+  compile, test or lint run with `spindle run --heavy`. The raw `flock` form stays only for shells outside spindle
+  (`scripts/check.sh` takes the lock itself, so it never runs with `--heavy`
+  under that policy). The lock is machine-wide, so other projects that build
+  Go can opt in to the same file. No gopls daemons or watchers are left running.
 - Diagrams in D2 with the TALA layout pinned in the file.
 
 ## 12. Research notes behind the design
 
 - Anthropic multi-agent research system: agents ~4× chat tokens, multi-agent
   ~15×; coding is less parallelizable than research.
 - Kim et al. 2025 (Google/MIT, arXiv 2512.08296): multi-agent −39–70% on
   sequential tasks, up to +81% on decomposable ones; independent agents
   amplify errors 17.2×; centralized coordination limits it.
 - Cemri et al. (NeurIPS 2025): failures cluster in spec/design, inter-agent
diff --git a/docs/spindle/2026-12-14-feat-heavy-commands/plan.md b/docs/spindle/2026-12-14-feat-heavy-commands/plan.md
index 3208b70..84fa576 100644
--- a/docs/spindle/2026-12-14-feat-heavy-commands/plan.md
+++ b/docs/spindle/2026-12-14-feat-heavy-commands/plan.md
@@ -52,48 +52,48 @@ risk = []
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
-- `internal/config/load.go`: `layerMachine` gains `Heavy Heavy \`toml:"heavy"\``. Add `{"machine", "heavy"}` to the user-only key list in `apply` (`load.go:361`), so a repo or workspace file that sets it fails with `machine.heavy: user config only`. Then, before the `pick` calls for `[machine]`, validate the layer's values: each `Env` name must match `^[A-Za-z_][A-Za-z0-9_]*$`, else `machine.heavy.env: %q is not a variable name`; a name that starts with `SPINDLE_` fails with `machine.heavy.env: %q: SPINDLE_ variables are reserved`; each `Exclusive` entry must pass `model.ValidExclusive`, else `machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path`. Check env names in sorted order, so the first error is stable. Copy with `pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")` and the same for `exclusive`.
+- `internal/config/load.go`: `layerMachine` gains `Heavy Heavy \`toml:"heavy"\``. Add `{"machine", "heavy"}` to the user-only key list in `apply` (`load.go:347`), so a repo or workspace file that sets it fails with `machine.heavy: user config only`. Then, before the `pick` calls for `[machine]`, validate the layer's values: each `Env` name must match `^[A-Za-z_][A-Za-z0-9_]*$`, else `machine.heavy.env: %q is not a variable name`; a name that starts with `SPINDLE_` fails with `machine.heavy.env: %q: SPINDLE_ variables are reserved`; each `Exclusive` entry must pass `model.ValidExclusive`, else `machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path`. Check env names in sorted order, so the first error is stable. Copy with `pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")` and the same for `exclusive`.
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
-- New `internal/jobs/heavy_test.go` with `//go:build unix`. Use `newRepoHere` (`jobs_test.go:1064`), `withHostDir` and `cleanupJob` (`exclusive_test.go`), `waitEnded` (`jobs_test.go:249`); point the user config at a temp dir with `t.Setenv("XDG_CONFIG_HOME", dir)` and write `dir/spindle/config.toml`.
+- New `internal/jobs/heavy_test.go` with `//go:build unix`. Use `newRepoHere` (`jobs_test.go:1064`), `withHostDir` (`exclusive_test.go:32`), `cleanupJob` (`jobs_test.go:187`), `waitEnded` (`jobs_test.go:249`); point the user config at a temp dir with `t.Setenv("XDG_CONFIG_HOME", dir)` and write `dir/spindle/config.toml`. The policy lock in these tests is a name under `withHostDir` (for example `heavy-t`), never `/tmp/go-heavy.lock`: the leaf's own test command holds that file through `flock`, so the job would queue until the test times out.
 Review Focus: a heavy job's command sees the policy value, not an inherited one (`t.Setenv("GOMAXPROCS", "9")`, policy `"2"`, command `sh -c 'echo "$GOMAXPROCS"'`, log holds `2`); `runMain --heavy` records `Heavy`, the env and the policy's named lock in `Exclusive`; a user config that fails to load exits 1 and starts no job; a job without `--heavy` gets no policy env; `spindle jobs` text shows `heavy`.
 
 ```spindle-task
 id = "1.3"
 files = ["internal/jobs/jobs.go", "internal/jobs/command.go", "internal/jobs/heavy_test.go"]
 produces = []
 consumes = ["config.Machine.Heavy", "config.Heavy.EnvList"]
 test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/"
 risk = ["process-control"]
 ```
@@ -210,20 +210,21 @@ consumes = []
 test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/shellcheck/"
 risk = []
 ```
 
 ### Task 3.3: Design spec and writing-plans skill
 
 Decisions:
 - `docs/specs/2026-12-13-spindle-design.md`:
   - §3.5, after the "Named exclusives" bullet: a new bullet "Heavy commands": `spindle run --heavy` applies the machine's `[machine.heavy]` policy: its `exclusive` locks are taken like `--exclusive` names, and its `env` entries are set in the command's environment, replacing inherited values (spindle's job tags always win). Plans and steps say only that a command is heavy; the policy is per machine. No policy: `--heavy` adds nothing. A config that fails to load refuses the job. The job record keeps `heavy` and the env; `spindle jobs` shows `heavy`. A heavy command must not take a policy lock itself (for example a script that runs `flock` on the same file): the supervisor already holds it, so the command would wait forever.
   - The raw `flock` bullet: the refusal message points at `spindle run --heavy` and `spindle run --exclusive`.
+  - §5.2 Implementer contract: `serialize with \`spindle run --exclusive\`, never a raw \`flock\`;` becomes `run other heavy commands with \`spindle run --heavy\`, never with worker limits, lock files or a raw \`flock\`; serialize other commands with \`spindle run --exclusive\`;`. It is the fallback for harnesses without the check-shell hook (§10.1 capability table, raw `flock` interception row), so it must match the templates of Task 3.1.
   - §4.2: the `spindle-task` key list gains `heavy`, with one sentence: `heavy = true` marks a leaf's `test` or a parent's `integration_test`; every run line of that command (code check, parent check, writer `## Run` lines) carries `--heavy`; gates are never heavy; a change of `heavy` alone is a bookkeeping plan change.
   - §6 config sample, under `[machine]`: `# [machine.heavy]                    # user file only; spindle run --heavy (§3.5)`, `# env = { GOFLAGS = "-p=1", GOMAXPROCS = "2" }`, `# exclusive = ["/tmp/go-heavy.lock"]`; the user-only list after the sample gains `[machine.heavy]`.
   - The shared-machine Go rule (around line 1422): this machine's policy is `[machine.heavy]` with `env = { GOFLAGS = "-p=1", GOMAXPROCS = "2" }` and `exclusive = ["/tmp/go-heavy.lock"]`; plans mark Go builds and tests `heavy = true`; agents run them with `spindle run --heavy`; the raw `flock` form stays only for shells outside spindle (`scripts/check.sh` takes the lock itself, so it never runs with `--heavy` under that policy).
 - `skills/writing-plans/SKILL.md`: leaf keys gain `heavy` and parent keys gain `heavy`, with the rule: set `heavy = true` when the command builds or runs a suite that loads the machine; never write worker limits, locks or `flock` into a command. The body must stay at most 500 words (`skills/skills_test.go`); it is at 500 now, so shorten other lines by as many words as you add, without dropping a rule.
 Review Focus: the skill body word count; every new spec statement matches R1-R5 of the run spec; the config sample stays valid TOML when uncommented.
 
 ```spindle-task
 id = "3.3"
 files = ["docs/specs/2026-12-13-spindle-design.md", "skills/writing-plans/SKILL.md"]
 produces = []
diff --git a/internal/config/config.go b/internal/config/config.go
index 3db8ee8..add9e1f 100644
--- a/internal/config/config.go
+++ b/internal/config/config.go
@@ -1,15 +1,16 @@
 // Package config loads spindle's layered configuration and answers which model
 // a role runs on.
 package config
 
 import (
+	"maps"
 	"slices"
 
 	"github.com/stanlrt/spindle/internal/glob"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/pathclass"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 // Config is the effective configuration after every layer has been applied.
 type Config struct {
@@ -155,22 +156,48 @@ func (c *Config) WritersCap() int {
 // Machine holds the host limits that admission checks before starting work. A
 // nil field means the layers did not set it.
 type Machine struct {
 	MinFreeMB      *int     `toml:"min_free_mb"`
 	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
 	// MaxWriters caps how many writers run at once. Only the built-in and user
 	// layers may set it; it must be positive.
 	MaxWriters *int `toml:"max_writers"`
 	// Contain controls whether a job runs in a resource-contained scope:
 	// auto probes at job start, on probes and warns when containment is
 	// unavailable, off skips it. Only the built-in and user layers may set it.
 	Contain string `toml:"contain"`
+	// Heavy is the load policy for heavy commands. Only the built-in and user
+	// layers may set it.
+	Heavy Heavy `toml:"heavy"`
+}
+
+// Heavy is the machine's load policy for heavy commands: spindle run
+// --heavy applies it. The zero value is no policy.
+type Heavy struct {
+	// Env sets variables in a heavy job's command, replacing inherited values.
+	Env map[string]string `toml:"env"`
+	// Exclusive names the locks a heavy job holds while it runs, in the
+	// forms spindle run --exclusive takes (model.ValidExclusive).
+	Exclusive []string `toml:"exclusive"`
+}
+
+// EnvList returns one NAME=value entry per Env key, sorted by name; nil when
+// Env is empty.
+func (h Heavy) EnvList() []string {
+	if len(h.Env) == 0 {
+		return nil
+	}
+	out := make([]string, 0, len(h.Env))
+	for _, name := range slices.Sorted(maps.Keys(h.Env)) {
+		out = append(out, name+"="+h.Env[name])
+	}
+	return out
 }
 
 // Escalation holds the writer start rungs. Start maps a risk tag to the rung a
 // writer on a leaf with that tag starts at; layers holds the config file that
 // set each entry.
 type Escalation struct {
 	Start  map[model.RiskTag]string
 	layers map[model.RiskTag]string
 }
 
diff --git a/internal/config/heavy_test.go b/internal/config/heavy_test.go
new file mode 100644
index 0000000..1ad9c90
--- /dev/null
+++ b/internal/config/heavy_test.go
@@ -0,0 +1,76 @@
+package config
+
+import (
+	"path/filepath"
+	"reflect"
+	"strings"
+	"testing"
+
+	"github.com/stanlrt/spindle/internal/workspace"
+)
+
+func TestHeavyUserLayerLoads(t *testing.T) {
+	setUser(t, "[machine.heavy]\nenv = { ZETA = \"z\", ALPHA = \"a\" }\nexclusive = [\"gpu\", \"/run/lock/x\"]\n")
+	cfg, _ := mustLoad(t, repoWith(t, ""))
+	h := cfg.Machine.Heavy
+	if got, want := h.EnvList(), []string{"ALPHA=a", "ZETA=z"}; !reflect.DeepEqual(got, want) {
+		t.Errorf("EnvList = %q, want %q", got, want)
+	}
+	if want := []string{"gpu", "/run/lock/x"}; !reflect.DeepEqual(h.Exclusive, want) {
+		t.Errorf("Exclusive = %q, want %q", h.Exclusive, want)
+	}
+}
+
+func TestHeavyDefaultIsNoPolicy(t *testing.T) {
+	setUser(t, "")
+	cfg, _ := mustLoad(t, repoWith(t, ""))
+	if got := cfg.Machine.Heavy.EnvList(); got != nil {
+		t.Errorf("EnvList = %q, want nil", got)
+	}
+	if cfg.Machine.Heavy.Exclusive != nil {
+		t.Errorf("Exclusive = %q, want nil", cfg.Machine.Heavy.Exclusive)
+	}
+}
+
+func TestHeavyRepoFileIsError(t *testing.T) {
+	setUser(t, "")
+	body := "[machine.heavy]\nexclusive = [\"gpu\"]\n"
+	for name, root := range map[string]string{
+		"spindle.toml": repoWith(t, body),
+		"workspace": func() string {
+			r := repoWith(t, "")
+			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
+			return r
+		}(),
+	} {
+		_, _, err := Load(root)
+		if err == nil || !strings.Contains(err.Error(), "machine.heavy: user config only") {
+			t.Errorf("%s: error = %v, want it to contain %q", name, err, "machine.heavy: user config only")
+		}
+	}
+}
+
+func TestHeavyEnvNameErrors(t *testing.T) {
+	cases := []struct{ body, want string }{
+		{"env = { \"1X\" = \"a\" }", "machine.heavy.env: \"1X\" is not a variable name"},
+		{"env = { SPINDLE_RUN = \"x\" }", "machine.heavy.env: \"SPINDLE_RUN\": SPINDLE_ variables are reserved"},
+		// Names are checked in sorted order, so the first error is stable.
+		{"env = { \"b-x\" = \"1\", \"1A\" = \"2\" }", "machine.heavy.env: \"1A\" is not a variable name"},
+	}
+	for _, c := range cases {
+		setUser(t, "[machine.heavy]\n"+c.body+"\n")
+		_, _, err := Load(repoWith(t, ""))
+		if err == nil || !strings.Contains(err.Error(), c.want) {
+			t.Errorf("%s: error = %v, want it to contain %q", c.body, err, c.want)
+		}
+	}
+}
+
+func TestHeavyExclusiveErrors(t *testing.T) {
+	setUser(t, "[machine.heavy]\nexclusive = [\"rel/x.lock\"]\n")
+	_, _, err := Load(repoWith(t, ""))
+	want := "machine.heavy.exclusive: \"rel/x.lock\": want a name of 1-64 characters of [a-z0-9._-] or an absolute path"
+	if err == nil || !strings.Contains(err.Error(), want) {
+		t.Errorf("error = %v, want it to contain %q", err, want)
+	}
+}
diff --git a/internal/config/load.go b/internal/config/load.go
index d0a15b2..d9e89db 100644
--- a/internal/config/load.go
+++ b/internal/config/load.go
@@ -2,20 +2,21 @@ package config
 
 import (
 	"cmp"
 	_ "embed"
 	"errors"
 	"fmt"
 	"io/fs"
 	"maps"
 	"os"
 	"path/filepath"
+	"regexp"
 	"slices"
 	"strings"
 
 	"github.com/BurntSushi/toml"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 //go:embed defaults.toml
 var defaultsTOML []byte
@@ -52,20 +53,21 @@ type layer struct {
 	Capabilities CapOverrides              `toml:"capabilities"`
 }
 
 // layerMachine decodes [machine], with the legacy systemd_scope key.
 type layerMachine struct {
 	MinFreeMB      *int     `toml:"min_free_mb"`
 	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
 	MaxWriters     *int     `toml:"max_writers"`
 	Contain        string   `toml:"contain"`
 	SystemdScope   *bool    `toml:"systemd_scope"`
+	Heavy          Heavy    `toml:"heavy"`
 }
 
 // layerStatusline decodes [[statusline.wrapped]] and statusline.embedded.
 type layerStatusline struct {
 	Wrapped  []WrappedStatusline `toml:"wrapped"`
 	Embedded bool                `toml:"embedded"`
 }
 
 // layerEscalation decodes [escalation]. Tags stay strings until apply checks
 // them against model.RiskTags.
@@ -320,165 +322,192 @@ func (ld *loader) applyData(idx int, name string, data []byte) error {
 // apply warns once per layer, naming the replacement.
 var ignoredKeys = map[string]string{"thresholds.max_fix_waves": "thresholds.fix_wave_ceiling"}
 
 // pick copies src into dst when the layer set the key path.
 func pick[T any](md *toml.MetaData, dst *T, src T, key ...string) {
 	if md.IsDefined(key...) {
 		*dst = src
 	}
 }
 
+// heavyEnvName is a variable name a heavy job may set.
+var heavyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
+
+// checkHeavy validates one layer's [machine.heavy] values. Env names are
+// checked in sorted order so the first error is stable.
+func checkHeavy(h Heavy) error {
+	for _, name := range slices.Sorted(maps.Keys(h.Env)) {
+		if !heavyEnvName.MatchString(name) {
+			return fmt.Errorf("machine.heavy.env: %q is not a variable name", name)
+		}
+		if strings.HasPrefix(name, "SPINDLE_") {
+			return fmt.Errorf("machine.heavy.env: %q: SPINDLE_ variables are reserved", name)
+		}
+	}
+	for _, arg := range h.Exclusive {
+		if !model.ValidExclusive(arg) {
+			return fmt.Errorf("machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path", arg)
+		}
+	}
+	return nil
+}
+
 // capKeys names the capability keys and reaches each field of a CapOverrides.
 var capKeys = []struct {
 	key   string
 	field func(*CapOverrides) **bool
 }{
 	{"advisor", func(o *CapOverrides) **bool { return &o.Advisor }},
 	{"resume", func(o *CapOverrides) **bool { return &o.Resume }},
 	{"nested_search", func(o *CapOverrides) **bool { return &o.NestedSearch }},
 }
 
 func capKey(harness, key string) string {
 	return "harnesses." + harness + ".capabilities." + key
 }
 
 func (ld *loader) apply(idx int, name string, l *layer, md *toml.MetaData) error {
 	c := ld.c
 	if idx > 1 {
-		for _, key := range [][]string{{"processes"}, {"machine", "systemd_scope"}, {"machine", "contain"}, {"machine", "max_writers"}, {"statusline"}, {"harness"}} {
+		for _, key := range [][]string{{"processes"}, {"machine", "systemd_scope"}, {"machine", "contain"}, {"machine", "max_writers"}, {"machine", "heavy"}, {"statusline"}, {"harness"}} {
 			if md.IsDefined(key...) {
 				return fmt.Errorf("%s: user config only", strings.Join(key, "."))
 			}
 		}
 	}
 	if err := checkWrapped(l.Statusline.Wrapped); err != nil {
 		return err
 	}
 	if md.IsDefined("harness") {
 		c.Harness = l.Harness
 		ld.harnessFile = name
 	}
 
 	if err := ld.applyRoles(idx, name, l, md); err != nil {
 		return err
 	}
 	if err := ld.applyHarnesses(idx, l, md); err != nil {
 		return err
 	}
 	if err := ld.collectLegacy(idx, name, l, md); err != nil {
 		return err
 	}
 
 	for _, key := range slices.Sorted(maps.Keys(ignoredKeys)) {
 		if md.IsDefined(strings.Split(key, ".")...) {
 			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s is ignored; use %s (its meaning changed; the value does not carry)", name, key, ignoredKeys[key]))
 		}
 	}
 	pick(md, &c.Thresholds.MaxFiles, l.Thresholds.MaxFiles, "thresholds", "max_files")
 	pick(md, &c.Thresholds.MaxModules, l.Thresholds.MaxModules, "thresholds", "max_modules")
 	pick(md, &c.Thresholds.MaxBriefLines, l.Thresholds.MaxBriefLines, "thresholds", "max_brief_lines")
 	pick(md, &c.Thresholds.MaxDiffLines, l.Thresholds.MaxDiffLines, "thresholds", "max_diff_lines")
 	pick(md, &c.Thresholds.MaxDepth, l.Thresholds.MaxDepth, "thresholds", "max_depth")
 	pick(md, &c.Thresholds.MaxChildren, l.Thresholds.MaxChildren, "thresholds", "max_children")
 	pick(md, &c.Thresholds.MaxLeaves, l.Thresholds.MaxLeaves, "thresholds", "max_leaves")
 	pick(md, &c.Thresholds.MaxFixRounds, l.Thresholds.MaxFixRounds, "thresholds", "max_fix_rounds")
 	pick(md, &c.Thresholds.MaxFixWaves, l.Thresholds.MaxFixWaves, "thresholds", "fix_wave_ceiling")
 	pick(md, &c.Thresholds.MaxContextRounds, l.Thresholds.MaxContextRounds, "thresholds", "max_context_rounds")
 
 	pick(md, &c.Deadlines.AgentMinutes, l.Deadlines.AgentMinutes, "deadlines", "agent_minutes")
 	pick(md, &c.Deadlines.JobMinutes, l.Deadlines.JobMinutes, "deadlines", "job_minutes")
 	pick(md, &c.Deadlines.QueueMinutes, l.Deadlines.QueueMinutes, "deadlines", "queue_minutes")
 	pick(md, &c.Deadlines.IdleMinutes, l.Deadlines.IdleMinutes, "deadlines", "idle_minutes")
 
+	if err := checkHeavy(l.Machine.Heavy); err != nil {
+		return err
+	}
+	pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")
+	pick(md, &c.Machine.Heavy.Exclusive, l.Machine.Heavy.Exclusive, "machine", "heavy", "exclusive")
 	pick(md, &c.Machine.MinFreeMB, l.Machine.MinFreeMB, "machine", "min_free_mb")
 	pick(md, &c.Machine.MaxCPUPressure, l.Machine.MaxCPUPressure, "machine", "max_cpu_pressure")
 	pick(md, &c.Machine.MaxWriters, l.Machine.MaxWriters, "machine", "max_writers")
 	if md.IsDefined("machine", "contain") {
 		switch l.Machine.Contain {
 		case ContainAuto, ContainOn, ContainOff:
 		default:
 			return fmt.Errorf("machine.contain must be %s, %s or %s, got %q", ContainAuto, ContainOn, ContainOff, l.Machine.Contain)
 		}
 		c.Machine.Contain = l.Machine.Contain
 		ld.mark("machine.contain", idx)
 	}
 
 	for _, tag := range slices.Sorted(maps.Keys(l.Escalation.Start)) {
 		if !model.RiskTag(tag).Valid() {
 			return fmt.Errorf("escalation.start: unknown risk tag %q (allowed: %s)", tag, model.RiskTagList())
 		}
 		c.Escalation.Start[model.RiskTag(tag)] = l.Escalation.Start[tag]
 		c.Escalation.layers[model.RiskTag(tag)] = name
 	}
 
 	if md.IsDefined("modules", "markers") && slices.Contains(l.Modules.Markers, "") {
 		return errors.New("modules.markers: empty pattern")
 	}
 	pick(md, &c.Modules.Markers, l.Modules.Markers, "modules", "markers")
 
 	if err := ld.applyClasses(l, md); err != nil {
 		return err
 	}
 	for class, gates := range l.Gates {
 		c.Gates[class] = gates
 	}
 
 	pick(md, &c.Review.ContextCap, l.Review.ContextCap, "review", "context_cap")
 	for _, f := range l.Review.InstructionFiles {
 		if err := CheckInstructionFile(f); err != nil {
 			return err
 		}
 	}
 	pick(md, &c.Review.InstructionFiles, l.Review.InstructionFiles, "review", "instruction_files")
 	if md.IsDefined("review", "plan") {
 		switch l.Review.Plan {
 		case PlanReviewAlways, PlanReviewInitial, PlanReviewNever:
 		default:
 			return fmt.Errorf("review.plan must be %s, %s or %s, got %q", PlanReviewAlways, PlanReviewInitial, PlanReviewNever, l.Review.Plan)
 		}
 	}
 	pick(md, &c.Review.Plan, l.Review.Plan, "review", "plan")
 
 	pick(md, &c.Commit.Trailers, l.Commit.Trailers, "commit", "trailers")
 	if md.IsDefined("commit", "subject") {
 		if err := CheckTemplate("commit.subject", l.Commit.Subject, []string{"type", "slug", "title"}, []string{"title"}); err != nil {
 			return err
 		}
 		c.Commit.Subject = l.Commit.Subject
 	}
 	pick(md, &c.Commit.Types, l.Commit.Types, "commit", "types")
 
 	if md.IsDefined("branch", "name") {
 		if err := CheckTemplate("branch.name", l.Branch.Name, []string{"type", "slug"}, []string{"slug"}); err != nil {
 			return err
 		}
 		c.Branch.Name = l.Branch.Name
 	}
 	pick(md, &c.Branch.Protected, l.Branch.Protected, "branch", "protected")
 
 	if slices.Contains(l.Commands.Shell, "") {
 		return errors.New("commands.shell: empty word")
 	}
 	pick(md, &c.Commands.Shell, l.Commands.Shell, "commands", "shell")
 
 	for key, price := range l.Prices {
 		c.Prices[key] = price
 	}
 
 	pick(md, &c.Artifacts.Mode, l.Artifacts.Mode, "artifacts", "mode")
 	pick(md, &c.Artifacts.Dir, l.Artifacts.Dir, "artifacts", "dir")
 	for _, e := range l.Processes.Spare {
 		if !filepath.IsAbs(e.Exe) {
 			return errors.New("processes.spare: exe must be an absolute path")
 		}
 	}
 	pick(md, &c.Processes.Spare, l.Processes.Spare, "processes", "spare")
 	for i, h := range l.Processes.Shared {
 		if err := CheckSharedHelper(i, h); err != nil {
 			return err
 		}
 	}
 	pick(md, &c.Processes.Shared, l.Processes.Shared, "processes", "shared")
 	return nil
 }
 
 // applyRoles merges [roles] and [[roles.override]].
diff --git a/internal/engine/brief_run_test.go b/internal/engine/brief_run_test.go
index f1baf69..efbb6ae 100644
--- a/internal/engine/brief_run_test.go
+++ b/internal/engine/brief_run_test.go
@@ -81,10 +81,57 @@ func TestBriefRunLineFinalFix(t *testing.T) {
 	b, err := os.ReadFile(e.step(d, "final/fix-1").Brief)
 	if err != nil {
 		t.Fatal(err)
 	}
 	want := "\n\n## Run\n\nspindle run --step final/fix-1 -- sh -c 'make lint'\n" +
 		"spindle run --step final/fix-1 -- sh -c 'make unit'\n\nCopy these lines; never type a step id.\n"
 	if !strings.HasSuffix(string(b), want) {
 		t.Errorf("final fix brief does not end with the gate run lines:\n%s", b)
 	}
 }
+
+// TestBriefRunLineHeavy checks that a heavy leaf's implement brief ends with
+// a run line carrying --heavy, and that its code-check step runs with the
+// same flag.
+func TestBriefRunLineHeavy(t *testing.T) {
+	e := newEnv(t)
+	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nheavy = true\nrisk = []\n"})
+	d := e.next()
+	b, err := os.ReadFile(e.step(d, "task-1/implement").Brief)
+	if err != nil {
+		t.Fatal(err)
+	}
+	want := "\n\n## Run\n\nspindle run --step task-1/implement --heavy -- sh -c 'true'\n\nCopy this line; never type a step id.\n"
+	if !strings.HasSuffix(string(b), want) {
+		t.Errorf("implement brief does not end with the heavy run line:\n%s", b)
+	}
+
+	e.write("a.txt", "1\n")
+	e.agentDone(d, "task-1/implement", writerDone)
+	cc := e.step(e.next(), "task-1/code-check")
+	if wantRun := "spindle run --step task-1/code-check --heavy -- sh -c 'true'"; cc.Run != wantRun {
+		t.Errorf("code-check Run = %q, want %q", cc.Run, wantRun)
+	}
+}
+
+// TestBriefRunLineNotHeavy checks that a leaf without heavy gets run lines
+// with no --heavy flag, in its implement brief and its code-check step.
+func TestBriefRunLineNotHeavy(t *testing.T) {
+	e := newEnv(t)
+	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n"})
+	d := e.next()
+	b, err := os.ReadFile(e.step(d, "task-1/implement").Brief)
+	if err != nil {
+		t.Fatal(err)
+	}
+	want := "\n\n## Run\n\nspindle run --step task-1/implement -- sh -c 'true'\n\nCopy this line; never type a step id.\n"
+	if !strings.HasSuffix(string(b), want) {
+		t.Errorf("implement brief does not end with the run line:\n%s", b)
+	}
+
+	e.write("a.txt", "1\n")
+	e.agentDone(d, "task-1/implement", writerDone)
+	cc := e.step(e.next(), "task-1/code-check")
+	if wantRun := "spindle run --step task-1/code-check -- sh -c 'true'"; cc.Run != wantRun {
+		t.Errorf("code-check Run = %q, want %q", cc.Run, wantRun)
+	}
+}
diff --git a/internal/engine/record.go b/internal/engine/record.go
index a28e623..425d001 100644
--- a/internal/engine/record.go
+++ b/internal/engine/record.go
@@ -188,100 +188,102 @@ func (p *pass) previousReviewedPlan() string {
 // writeBrief writes the brief (and review package) of an agent step and sets
 // the step's brief and report paths.
 func (p *pass) writeBrief(a *graph.Action, rec *state.StepRecord, tree string) error {
 	s := &a.Step
 	var parts []string
 	task := p.leaf(s.Task)
 	switch {
 	case (graph.IsWriter(s.Role) || s.Role == model.RoleTaskReviewer || s.Role == model.RolePlanConsultant) && task != nil:
 		text, err := review.Brief(p.ctx, p.repo, p.plan, s.Task, "", p.cfg.Review.InstructionFiles)
 		if err != nil {
 			return err
 		}
 		parts = append(parts, strings.TrimRight(text, "\n"))
 	case s.Role == model.RolePlanReviewer:
 		// A fixed result arrives as a proposed plan in the step dir of this
 		// attempt (S11.1, S17.4); a new episode or attempt gets a new path.
 		proposed := p.store.ProposedPlanPath(s.ID, rec.Attempt)
 		if err := os.MkdirAll(filepath.Dir(proposed), 0o755); err != nil {
 			return err
 		}
 		text := "# Plan review\n\nPlan: " + p.rs.PlanPath + "\n\nProposed plan: " + proposed
 		if prev := p.previousReviewedPlan(); prev != "" {
 			text += "\n\nPrevious reviewed plan: " + prev
 		}
 		parts = append(parts, text+
 			"\n\nTo report fixed, write the full fixed plan to the proposed plan path and run spindle plan check on it first.")
 	default:
 		parts = append(parts, "# "+s.ID)
 	}
 	if s.Reason != "" {
 		parts = append(parts, "## Reason\n\n"+s.Reason)
 	}
 	if len(rec.Inputs) > 0 {
 		parts = append(parts, "## Inputs\n\n- "+strings.Join(rec.Inputs, "\n- "))
 	}
 	if s.Role != model.RoleController {
 		parts = append(parts, searchSection(p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch))
 	}
 	switch s.Role {
 	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
 		if open := p.openFindingLines(s.ID); len(open) > 0 {
 			parts = append(parts, "## Open findings\n\nThese findings of earlier attempts are open. When you report one again, give it the same id.\n\n- "+
 				strings.Join(open, "\n- "))
 		}
 		base, firstParent := briefBase(*a, p.rs)
 		opts := review.PackageOptions{Base: base, FirstParent: firstParent, Head: tree, Cap: max(p.cfg.Review.ContextCap, 1), InstructionFiles: p.cfg.Review.InstructionFiles}
 		if s.Role == model.RoleTaskReviewer && task != nil {
 			if it := p.rs.Items[s.Task]; it != nil && it.BaseTree != "" {
 				opts.Base, opts.FirstParent = it.BaseTree, false
 			}
 			opts.Paths = lit(task.Files)
 		}
 		text, err := review.BuildPackage(p.ctx, p.repo, opts)
 		if err != nil {
 			return err
 		}
 		pkg := p.store.PackagePath(s.ID, rec.Attempt)
 		if err := os.WriteFile(pkg, []byte(text), 0o644); err != nil {
 			return err
 		}
 		parts = append(parts, "## Review package\n\n"+pkg)
 	case model.RoleImplementer, model.RoleFixer, model.RolePlanReviewer, model.RoleUIText,
 		model.RoleUIVision, model.RolePlanConsultant, model.RoleController:
 		// No review package for these roles.
 	}
 	if graph.IsWriter(s.Role) {
 		cmds, err := p.runCommands(s, rec, tree)
 		if err != nil {
 			return err
 		}
 		if len(cmds) > 0 {
 			shell := p.cfg.Commands.ShellArgv(runtime.GOOS)
 			lines := make([]string, len(cmds))
+			leaf := p.leaf(s.Task)
+			heavy := leaf != nil && leaf.Heavy
 			for i, c := range cmds {
-				lines[i] = graph.RunLine(s.ID, shell, c)
+				lines[i] = graph.RunLine(s.ID, shell, c, heavy)
 			}
 			tail := "Copy this line; never type a step id."
 			if len(lines) > 1 {
 				tail = "Copy these lines; never type a step id."
 			}
 			parts = append(parts, "## Run\n\n"+strings.Join(lines, "\n")+"\n\n"+tail)
 		}
 	}
 	path := p.store.BriefPath(s.ID, rec.Attempt)
 	if err := os.WriteFile(path, []byte(strings.Join(parts, "\n\n")+"\n"), 0o644); err != nil {
 		return err
 	}
 	s.Brief = path
 	if s.Role != model.RoleController {
 		s.Report = p.store.ReportPath(s.ID, rec.Attempt)
 	}
 	return nil
 }
 
 // runCommands lists the commands the Run section of a writer brief offers,
 // each run under the writer's own step id (R12). A final fix wave gets the
 // command of every gate that applies to the branch at tree, in walker.gates
 // order; a parent fix gets the command its parent check runs over the fix's
 // scope, or none when the parent has no integration test; a leaf writer gets
 // its test.
diff --git a/internal/graph/joblines_test.go b/internal/graph/joblines_test.go
index 51badd4..1787111 100644
--- a/internal/graph/joblines_test.go
+++ b/internal/graph/joblines_test.go
@@ -1,13 +1,14 @@
 package graph
 
 import (
+	"strings"
 	"testing"
 
 	"github.com/stanlrt/spindle/internal/jobs"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/state"
 )
 
 func TestDecideJobLines(t *testing.T) {
 	deadline := at(130)
 	tests := []struct {
@@ -89,15 +90,39 @@ func TestStaleJobEmitsNoStop(t *testing.T) {
 	in.Jobs = []jobs.Job{j}
 	in.JobAlive["j1"], in.JobState["j1"] = true, "running"
 	for _, a := range Decide(in).Ready {
 		if a.Step.ID == "job-j1/stop" {
 			t.Errorf("stale job emitted %s", a.Step.ID)
 		}
 	}
 }
 
 func TestRunLine(t *testing.T) {
-	got := RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...")
+	got := RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...", false)
 	if want := "spindle run --step task-1/code-check -- sh -c 'go test ./...'"; got != want {
 		t.Errorf("RunLine = %q, want %q", got, want)
 	}
+	got = RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...", true)
+	if want := "spindle run --step task-1/code-check --heavy -- sh -c 'go test ./...'"; got != want {
+		t.Errorf("heavy RunLine = %q, want %q", got, want)
+	}
+}
+
+func TestCommandHeavy(t *testing.T) {
+	for _, heavy := range []bool{true, false} {
+		in := checkingInput()
+		in.Plan.Tasks["1"].Heavy = heavy
+		w := &walker{in: in, seen: map[string]bool{}}
+		if got := strings.Contains(w.command("task-1/code-check", "1", "make check").Step.Run, " --heavy "); got != heavy {
+			t.Errorf("heavy=%v: code check has --heavy = %v", heavy, got)
+		}
+		if strings.Contains(w.command(GateStep("g"), "", "make gate").Step.Run, "--heavy") {
+			t.Errorf("heavy=%v: gate has --heavy", heavy)
+		}
+	}
+	in := checkingInput()
+	in.Plan = nil
+	w := &walker{in: in, seen: map[string]bool{}}
+	if strings.Contains(w.command("task-1/code-check", "1", "make check").Step.Run, "--heavy") {
+		t.Error("nil plan: --heavy")
+	}
 }
diff --git a/internal/graph/rules.go b/internal/graph/rules.go
index d9a350e..6513a4c 100644
--- a/internal/graph/rules.go
+++ b/internal/graph/rules.go
@@ -405,26 +405,40 @@ func (w *walker) agent(id string, role model.Role, task model.TaskID, files []st
 func (w *walker) human(id, reason string) model.Step {
 	return model.Step{ID: id, Kind: model.StepKindHuman, Statuses: answeredStatus, Reason: reason}
 }
 
 func (w *walker) auto(id, routine string, task model.TaskID) Action {
 	return Action{Step: model.Step{ID: id, Kind: model.StepKindAuto, Task: task}, Auto: routine}
 }
 
 func (w *walker) command(id string, task model.TaskID, cmd string) Action {
 	return Action{Step: model.Step{ID: id, Kind: model.StepKindCommand, Task: task, Statuses: commandStatuses,
-		Run: RunLine(id, w.in.Cfg.Commands.ShellArgv(runtime.GOOS), cmd)}}
+		Run: RunLine(id, w.in.Cfg.Commands.ShellArgv(runtime.GOOS), cmd, w.heavy(task))}}
 }
 
-// RunLine returns the command that runs cmd as step through spindle run.
-func RunLine(step string, shell []string, cmd string) string {
-	return "spindle run --step " + step + " -- " + shellLine(shell, cmd)
+// heavy reports whether the plan task is marked heavy. A gate has no task.
+func (w *walker) heavy(task model.TaskID) bool {
+	if task == "" || w.in.Plan == nil {
+		return false
+	}
+	t := w.in.Plan.Tasks[task]
+	return t != nil && t.Heavy
+}
+
+// RunLine returns the command that runs cmd as step through spindle run. A
+// heavy command carries --heavy, so the machine's load policy applies.
+func RunLine(step string, shell []string, cmd string, heavy bool) string {
+	flag := ""
+	if heavy {
+		flag = "--heavy "
+	}
+	return "spindle run --step " + step + " " + flag + "-- " + shellLine(shell, cmd)
 }
 
 func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
 
 // shellWord returns s as one shell word: as is when it is not empty and holds
 // only plain runes, else single-quoted.
 func shellWord(s string) string {
 	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !isPlainShellRune(r) }) < 0 {
 		return s
 	}
diff --git a/internal/jobs/command.go b/internal/jobs/command.go
index bc1d4ba..b8ead0b 100644
--- a/internal/jobs/command.go
+++ b/internal/jobs/command.go
@@ -3,38 +3,39 @@ package jobs
 import (
 	"bytes"
 	"context"
 	"encoding/json"
 	"errors"
 	"flag"
 	"fmt"
 	"io"
 	"io/fs"
 	"os"
 	"path/filepath"
 	"slices"
 	"sort"
 	"strings"
 	"sync"
 	"text/tabwriter"
 	"time"
 
 	"github.com/stanlrt/spindle/internal/cli"
+	"github.com/stanlrt/spindle/internal/config"
 	"github.com/stanlrt/spindle/internal/flock"
 	"github.com/stanlrt/spindle/internal/gitx"
 	"github.com/stanlrt/spindle/internal/pathclass"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 const superviseName = "__supervise"
 
-// RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD...`.
+// RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD...`.
 func RunCommand() cli.Command {
 	return cli.Command{
 		Name:    "run",
 		Summary: "run a command as a tracked background job",
 		Run:     runMain,
 	}
 }
 
 // SuperviseCommand is the hidden `__supervise <jobs-dir> <id>` command that
 // `spindle run` uses to start a job's supervisor.
@@ -85,96 +86,107 @@ func superviseMain(ctx context.Context, args []string, stdout, stderr io.Writer)
 func runMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
 	flags := flag.NewFlagSet("run", flag.ContinueOnError)
 	flags.SetOutput(stderr)
 	step := flags.String("step", "", "step ID the job belongs to")
 	deadline := flags.Duration("deadline", 20*time.Minute, "time after which a live job reports deadline missed (must be positive)")
 	var exclusive []string
 	flags.Func("exclusive", "name or absolute path of a lock the job holds while it runs (repeatable)", func(v string) error {
 		exclusive = append(exclusive, v)
 		return nil
 	})
+	heavy := flags.Bool("heavy", false, "apply the machine's heavy policy ([machine.heavy] in the user config)")
 	flags.Usage = func() {
-		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD [ARG...]")
+		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD [ARG...]")
 		flags.PrintDefaults()
 	}
 	if err := flags.Parse(args); err != nil {
 		if errors.Is(err, flag.ErrHelp) {
 			return 0
 		}
 		return 2
 	}
 	argv := flags.Args()
 	if len(argv) == 0 {
 		flags.Usage()
 		return 2
 	}
 	if *deadline <= 0 {
 		fmt.Fprintln(stderr, "spindle run: --deadline must be positive; every job has a deadline")
 		return 2
 	}
 	for _, x := range exclusive {
 		if !ValidExclusive(x) {
 			fmt.Fprintf(stderr, "spindle run: exclusive %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path\n", x)
 			return 2
 		}
 	}
 	repo, wd, err := openHere()
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
+	var env []string
+	if *heavy {
+		cfg, _, err := config.Load(repo.Root)
+		if err != nil {
+			fmt.Fprintf(stderr, "spindle run: %v\n", err)
+			return 1
+		}
+		exclusive = append(exclusive, cfg.Machine.Heavy.Exclusive...)
+		env = cfg.Machine.Heavy.EnvList()
+	}
 	if *step != "" {
 		if err := checkStep(ctx, repo.Root, *step); err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 2
 		}
 	}
 	dirs, run, err := jobDirsAndToken(repo.Root)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
 	tree, err := repo.Snapshot(ctx)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
 	if *step != "" {
 		// The start lock spans the duplicate check and the start, so two runs
 		// of one step cannot both miss each other. StartExclusive records the
 		// supervisor pid before it returns, so the next holder sees this job
 		// alive. The leading dot keeps the name off every job id and record.
 		if err := os.MkdirAll(dirs[0], 0o755); err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		unlock, err := flock.Lock(filepath.Join(dirs[0], ".start.lock"), lockWait)
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		dup, ok, err := liveDuplicate(dirs[0], *step, argv, tree)
 		if err != nil {
 			unlock()
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		if ok {
 			unlock()
 			fmt.Fprintf(stdout, "job %s already running for %s; spindle wait %s\n", dup.ID, *step, dup.ID)
 			return 0
 		}
-		job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
+		job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 		unlock()
 		return reportStart(stdout, stderr, dirs[0], job, err)
 	}
-	job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
+	job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 	return reportStart(stdout, stderr, dirs[0], job, err)
 }
 
 // reportStart prints the outcome of a job start: the error, or the job with
 // its child pid once recorded.
 func reportStart(stdout, stderr io.Writer, dir string, job *Job, err error) int {
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
@@ -219,100 +231,105 @@ func stateText(j Job, now time.Time) string {
 	return s
 }
 
 // exclusiveText is `excl=a,^b` for a job that holds names a and inherits b,
 // or "" for a job with none.
 func exclusiveText(j Job) string {
 	names := slices.Clone(j.Exclusive)
 	for _, n := range j.ExclusiveInherited {
 		names = append(names, "^"+n)
 	}
-	if len(names) == 0 {
-		return ""
+	text := ""
+	if j.Heavy {
+		text = "heavy "
+	}
+	if len(names) > 0 {
+		text += "excl=" + strings.Join(names, ",")
 	}
-	return "excl=" + strings.Join(names, ",")
+	return strings.TrimSpace(text)
 }
 
 func jobsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
 	flags := flag.NewFlagSet("jobs", flag.ContinueOnError)
 	flags.SetOutput(stderr)
 	asJSON := flags.Bool("json", false, "print the jobs as JSON")
 	if err := flags.Parse(args); err != nil {
 		if errors.Is(err, flag.ErrHelp) {
 			return 0
 		}
 		return 2
 	}
 	if flags.NArg() != 0 {
 		fmt.Fprintln(stderr, "usage: spindle jobs [--json]")
 		return 2
 	}
 	repo, _, err := openHere()
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	dirs, err := JobDirs(repo.Root)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	var all []Job
 	for _, d := range dirs {
 		js, err := List(d)
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 			return 1
 		}
 		all = append(all, js...)
 	}
 	sort.SliceStable(all, func(i, j int) bool {
 		if !all[i].Started.Equal(all[j].Started) {
 			return all[i].Started.Before(all[j].Started)
 		}
 		return all[i].ID < all[j].ID
 	})
 	now := time.Now()
 
 	if *asJSON {
 		type row struct {
 			ID      string    `json:"id"`
 			Step    string    `json:"step"`
 			State   string    `json:"state"`
 			Reason  string    `json:"queue_reason,omitempty"`
 			Started time.Time `json:"started"`
 			Command []string  `json:"command"`
 			Log     string    `json:"log"`
 
+			Heavy              bool     `json:"heavy,omitempty"`
 			Exclusive          []string `json:"exclusive,omitempty"`
 			ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
 			RestampError       string   `json:"restamp_error,omitempty"`
 		}
 		rows := make([]row, 0, len(all))
 		for _, j := range all {
-			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Exclusive, j.ExclusiveInherited, j.RestampError})
+			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Heavy, j.Exclusive, j.ExclusiveInherited, j.RestampError})
 		}
 		b, err := json.MarshalIndent(rows, "", "  ")
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 			return 1
 		}
 		fmt.Fprintln(stdout, string(b))
 		return 0
 	}
 
 	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
 	fmt.Fprintln(tw, "ID\tSTEP\tSTATE\tAGE\tCOMMAND")
 	for _, j := range all {
 		age := now.Sub(j.Started).Round(time.Second)
 		cmd := strings.Join(j.Argv, " ")
 		if x := exclusiveText(j); x != "" {
 			cmd = x + " " + cmd
 		}
 		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", j.ID, j.Step, stateText(j, now), age, cmd)
 	}
 	if err := tw.Flush(); err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	return 0
 }
diff --git a/internal/jobs/exclusive.go b/internal/jobs/exclusive.go
index 44f7e40..3c0f010 100644
--- a/internal/jobs/exclusive.go
+++ b/internal/jobs/exclusive.go
@@ -1,53 +1,45 @@
 package jobs
 
 import (
 	"context"
 	"crypto/sha256"
 	"encoding/hex"
 	"encoding/json"
 	"fmt"
 	"os"
 	"path/filepath"
-	"regexp"
 	"slices"
 	"strings"
 	"time"
 
 	"github.com/stanlrt/spindle/internal/flock"
+	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/state"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 // envExclusive lists the exclusive names a job holds plus the ones its
 // parent holds: sorted, comma-separated. A nested job reads it to know which
 // of its names are already held by the job that started it.
 const envExclusive = "SPINDLE_EXCLUSIVE"
 
 // hostDir gives the per-user directory that holds the exclusive lock files.
 // Tests replace it.
 var hostDir = workspace.HostDir
 
 // exclusivePoll is how often a job waiting for an exclusive lock tries again.
 var exclusivePoll = 2 * time.Second
 
-var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
-
-// ValidExclusive reports whether arg is a name (1-64 characters of
-// [a-z0-9._-] starting with a letter or digit) or an absolute, clean path
-// without a comma. SPINDLE_EXCLUSIVE splits on commas, so a comma would
-// hide the path from a nested job.
+// ValidExclusive is model.ValidExclusive.
 func ValidExclusive(arg string) bool {
-	if filepath.IsAbs(arg) {
-		return filepath.Clean(arg) == arg && !strings.Contains(arg, ",")
-	}
-	return exclusiveName.MatchString(arg)
+	return model.ValidExclusive(arg)
 }
 
 // exclusivePath maps a name to <hostDir>/exclusive/<name>.lock and returns an
 // absolute path unchanged.
 func exclusivePath(arg string) (string, error) {
 	if !ValidExclusive(arg) {
 		return "", fmt.Errorf("jobs: invalid exclusive name %q", arg)
 	}
 	if filepath.IsAbs(arg) {
 		return arg, nil
diff --git a/internal/jobs/heavy_test.go b/internal/jobs/heavy_test.go
new file mode 100644
index 0000000..0f30f6a
--- /dev/null
+++ b/internal/jobs/heavy_test.go
@@ -0,0 +1,129 @@
+//go:build unix
+
+package jobs
+
+import (
+	"bytes"
+	"context"
+	"os"
+	"path/filepath"
+	"slices"
+	"strings"
+	"testing"
+
+	"github.com/stanlrt/spindle/internal/workspace"
+)
+
+func writeUserConfig(t *testing.T, body string) {
+	t.Helper()
+	dir := t.TempDir()
+	t.Setenv("XDG_CONFIG_HOME", dir)
+	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
+		t.Fatal(err)
+	}
+	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(body), 0o644); err != nil {
+		t.Fatal(err)
+	}
+}
+
+func repoJobs(t *testing.T, repo string) []Job {
+	t.Helper()
+	scratch, err := workspace.Scratch(repo)
+	if err != nil {
+		t.Fatal(err)
+	}
+	dir := filepath.Join(scratch, "jobs")
+	js, err := List(dir)
+	if err != nil {
+		t.Fatal(err)
+	}
+	return js
+}
+
+func TestRunHeavyAppliesPolicy(t *testing.T) {
+	repo := newRepoHere(t)
+	withHostDir(t)
+	writeUserConfig(t, "[machine.heavy]\nexclusive = [\"heavy-t\"]\n[machine.heavy.env]\nGOMAXPROCS = \"2\"\n")
+	t.Setenv("GOMAXPROCS", "9")
+	var out, errOut bytes.Buffer
+	code := RunCommand().Run(context.Background(), []string{"--heavy", "--", "sh", "-c", `echo "$GOMAXPROCS"`}, &out, &errOut)
+	if code != 0 {
+		t.Fatalf("run --heavy exit %d, stderr %q", code, errOut.String())
+	}
+	js := repoJobs(t, repo)
+	if len(js) != 1 {
+		t.Fatalf("got %d jobs, want 1", len(js))
+	}
+	dir := filepath.Dir(js[0].Log)
+	t.Cleanup(func() { cleanupJob(t, dir, js[0].ID) })
+	got := waitEnded(t, dir, js[0].ID)
+	if !got.Heavy {
+		t.Error("Heavy not recorded")
+	}
+	if !slices.Equal(got.Env, []string{"GOMAXPROCS=2"}) {
+		t.Errorf("Env = %v", got.Env)
+	}
+	if !slices.Equal(got.Exclusive, []string{"heavy-t"}) {
+		t.Errorf("Exclusive = %v", got.Exclusive)
+	}
+	log, err := os.ReadFile(got.Log)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if !strings.Contains(string(log), "2\n") || strings.Contains(string(log), "9") {
+		t.Errorf("log %q, want the policy value 2", log)
+	}
+
+	var jobsOut bytes.Buffer
+	if c := JobsCommand().Run(context.Background(), nil, &jobsOut, &errOut); c != 0 {
+		t.Fatalf("jobs exit %d: %s", c, errOut.String())
+	}
+	if !strings.Contains(jobsOut.String(), "heavy excl=heavy-t") {
+		t.Errorf("jobs text lacks heavy: %q", jobsOut.String())
+	}
+}
+
+func TestRunWithoutHeavyGetsNoPolicyEnv(t *testing.T) {
+	repo := newRepoHere(t)
+	withHostDir(t)
+	writeUserConfig(t, "[machine.heavy]\nexclusive = [\"heavy-t\"]\n[machine.heavy.env]\nGOMAXPROCS = \"2\"\n")
+	t.Setenv("GOMAXPROCS", "9")
+	var out, errOut bytes.Buffer
+	if code := RunCommand().Run(context.Background(), []string{"--", "sh", "-c", `echo "$GOMAXPROCS"`}, &out, &errOut); code != 0 {
+		t.Fatalf("run exit %d, stderr %q", code, errOut.String())
+	}
+	js := repoJobs(t, repo)
+	dir := filepath.Dir(js[0].Log)
+	t.Cleanup(func() { cleanupJob(t, dir, js[0].ID) })
+	got := waitEnded(t, dir, js[0].ID)
+	if got.Heavy || len(got.Env) != 0 || len(got.Exclusive) != 0 {
+		t.Errorf("record %+v carries policy", got)
+	}
+	log, _ := os.ReadFile(got.Log)
+	if string(log) != "9\n" {
+		t.Errorf("log %q, want 9", log)
+	}
+}
+
+func TestRunHeavyBadConfigStartsNoJob(t *testing.T) {
+	repo := newRepoHere(t)
+	writeUserConfig(t, "this is = = not toml\n")
+	var out, errOut bytes.Buffer
+	if code := RunCommand().Run(context.Background(), []string{"--heavy", "--", "true"}, &out, &errOut); code != 1 {
+		t.Fatalf("exit %d, want 1 (stderr %q)", code, errOut.String())
+	}
+	if !strings.HasPrefix(errOut.String(), "spindle run: ") {
+		t.Errorf("stderr %q", errOut.String())
+	}
+	if js := repoJobs(t, repo); len(js) != 0 {
+		t.Errorf("%d jobs started", len(js))
+	}
+}
+
+func TestWithEnv(t *testing.T) {
+	got := withEnv([]string{"A=1", "B=2", "C=3"}, []string{"B=x", "D=4"})
+	want := []string{"A=1", "C=3", "B=x", "D=4"}
+	if !slices.Equal(got, want) {
+		t.Errorf("withEnv = %v, want %v", got, want)
+	}
+}
diff --git a/internal/jobs/jobs.go b/internal/jobs/jobs.go
index 8066e9e..617d21b 100644
--- a/internal/jobs/jobs.go
+++ b/internal/jobs/jobs.go
@@ -83,178 +83,198 @@ func defaultSupervisorCommand(jobsDir, id string) (*exec.Cmd, error) {
 // Job is one supervised command. Its record is <jobsDir>/<ID>.json.
 type Job struct {
 	ID              string        `json:"id"`
 	Run             string        `json:"run"`
 	Step            string        `json:"step"`
 	Owner           string        `json:"owner,omitempty"`
 	Argv            []string      `json:"argv"`
 	Signature       string        `json:"signature"`
 	Dir             string        `json:"dir"`
 	Tree            string        `json:"tree"`
 	SupervisorPID   int           `json:"supervisor_pid"`
 	PID             int           `json:"pid"`
 	PGID            int           `json:"pgid"`
 	SupervisorStart string        `json:"supervisor_start"`
 	ChildStart      string        `json:"child_start"`
 	Started         time.Time     `json:"started"`
 	QueuedAt        *time.Time    `json:"queued_at,omitempty"`
 	QueueReason     string        `json:"queue_reason,omitempty"`
 	ChildStarted    *time.Time    `json:"child_started,omitempty"`
 	Budget          time.Duration `json:"budget"`
 	Deadline        time.Time     `json:"deadline"`
 	Ended           *time.Time    `json:"ended,omitempty"`
 	ExitCode        *int          `json:"exit_code,omitempty"`
 	PeakRSSKB       int64         `json:"peak_rss_kb"`
 	// PeakTotalRSSKB is the peak with the nested jobs' trees counted
 	// (PeakRSSKB leaves them out, each nested job records its own). The
 	// admission history learns from it, so a parent's reservation covers the
 	// jobs it starts.
 	PeakTotalRSSKB int64   `json:"peak_total_rss_kb,omitempty"`
 	CPUSeconds     float64 `json:"cpu_seconds"`
 	Stopped        bool    `json:"stopped"`
 	Error          string  `json:"error,omitempty"`
 	// RestampError is set when a queued job could not take a fresh snapshot at
 	// start and keeps the tree it was queued with.
 	RestampError string `json:"restamp_error,omitempty"`
 	Log          string `json:"log"`
 	// Leftovers are the processes the supervisor recorded when the child
 	// exited: the sweep and KillTagged match them by pid and start token.
 	Leftovers []ProcRef `json:"leftovers,omitempty"`
 	// MemoryMaxKB and ScopeMode come from Admit (zero and empty without it):
 	// the scope's memory cap in KB (0 = none) and `auto`, `on` or `off`
 	// (empty = off). Scope is the systemd unit the child runs in, empty
 	// without one. OOMKilled is set when the scope was out-of-memory killed.
 	MemoryMaxKB int64  `json:"memory_max_kb,omitempty"`
 	ScopeMode   string `json:"scope_mode,omitempty"`
 	Scope       string `json:"scope,omitempty"`
 	OOMKilled   bool   `json:"oom_killed,omitempty"`
 	// Parent names the alive job this job was started from (a nested
 	// `spindle run`), as "<id>@<run token>"; empty for a top-level job.
 	Parent string `json:"parent,omitempty"`
 	// Idle is set while the job's processes have been quiet for IdleAfter,
 	// and cleared when they act again or the job ends.
 	Idle *IdleState `json:"idle,omitempty"`
 	// Exclusive names the locks this job takes before its child starts (see
 	// StartExclusive). ExclusiveInherited names the ones its parent holds.
 	Exclusive          []string `json:"exclusive,omitempty"`
 	ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
+	// Heavy is set for a job started with --heavy. Env holds the policy's
+	// NAME=value entries set in the child's environment.
+	Heavy bool     `json:"heavy,omitempty"`
+	Env   []string `json:"env,omitempty"`
+}
+
+// StartOptions are the optional parts of StartWith.
+type StartOptions struct {
+	Exclusive []string
+	Heavy     bool
+	Env       []string
 }
 
 // Start records a new job, starts its supervisor detached and returns at once.
 // deadline is the job's budget. Start itself accepts zero, which means no
 // deadline, but `spindle run` rejects a non-positive deadline. run is the run
 // token (see RunToken); the job's environment carries it, the step, the job id
 // and the owner (see Owner). The record's
 // Deadline stays zero until the child starts; the supervisor then sets it to
 // start + budget, so queue time does not use the budget up.
 func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration) (*Job, error) {
 	return StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, nil)
 }
 
 // StartExclusive is Start with exclusive names: the supervisor takes each
 // lock (see ValidExclusive for the names) before Admit and the child, and
 // keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE,
 // with the parent alive in jobsDir) is not locked again, so a nested job
 // never waits on its own parent.
 func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
+	return StartWith(jobsDir, run, step, argv, dir, tree, deadline, StartOptions{Exclusive: names})
+}
+
+// StartWith is StartExclusive with the machine's heavy policy: o.Heavy and
+// o.Env are recorded, and the child runs with o.Env set.
+func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error) {
+	names := o.Exclusive
 	if len(argv) == 0 {
 		return nil, errors.New("jobs: start needs a command")
 	}
 	for _, n := range names {
 		if !ValidExclusive(n) {
 			return nil, fmt.Errorf("jobs: invalid exclusive name %q", n)
 		}
 	}
 	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
 		return nil, fmt.Errorf("jobs: create %s: %w", jobsDir, err)
 	}
 	owner := ownerString(Owner())
 	parent := aliveParent(jobsDir)
 	names = slices.Compact(slices.Sorted(slices.Values(names)))
 	lock, inherited := splitInherited(names, os.Getenv(envExclusive), parent != "")
 	var passDown []string
 	if parent != "" {
 		passDown = splitNames(os.Getenv(envExclusive))
 	}
 	job, err := createRecord(jobsDir, func(id string) Job {
 		return Job{
 			ID:        id,
 			Run:       run,
 			Owner:     owner,
 			Parent:    parent,
 			Step:      step,
 			Argv:      argv,
 			Signature: signature(argv, dir),
 			Dir:       dir,
 			Tree:      tree,
 			Started:   time.Now(),
 			Budget:    deadline,
 			Log:       filepath.Join(jobsDir, id+logExt),
 
 			Exclusive:          lock,
 			ExclusiveInherited: inherited,
+			Heavy:              o.Heavy,
+			Env:                o.Env,
 		}
 	})
 	if err != nil {
 		return nil, err
 	}
 	id := job.ID
 
 	cmd, err := SupervisorCommand(jobsDir, id)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: supervisor command: %w", err)
 	}
 	null, err := os.Open(os.DevNull)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: open %s: %w", os.DevNull, err)
 	}
 	defer null.Close()
 	// The supervisor carries its own job's tags, so a nested job's supervisor
 	// is never taken for the outer job's process.
 	env := cmd.Env
 	if env == nil {
 		env = os.Environ()
 	}
 	// A live parent's names go on to the supervisor, which hands them to the
 	// child; a stale value from the caller never passes through.
 	cmd.Env = withExclusive(tagEnv(env, job), passDown)
 	cmd.Stdin = null
 	detach(cmd)
 	// The job lock is held from the supervisor's start until its pid is
 	// recorded, so a sweep never sees a starting job as not alive.
 	unlock, err := lockJob(jobsDir, id)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, err
 	}
 	defer unlock()
 	if err := cmd.Start(); err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: start supervisor: %w", err)
 	}
 	pid := cmd.Process.Pid
 	_ = cmd.Process.Release()
 	start := procStart(pid)
 	if startHook != nil {
 		startHook(jobsDir, id)
 	}
 	rec, err := readRecord(jobsDir, id)
 	if err != nil {
 		return nil, err
 	}
 	rec.SupervisorPID = pid
 	rec.SupervisorStart = start
 	if err := writeRecord(jobsDir, rec); err != nil {
 		return nil, err
 	}
 	job.SupervisorPID = pid
 	job.SupervisorStart = start
 	return &job, nil
 }
 
 // Supervise runs the child of job id and records its PID, PGID, exit, output
 // and resource use. It is the body of the hidden __supervise command and
 // returns the exit code to report. ctx ends the wait for admission: when it is
 // cancelled (the binary cancels it on SIGINT or SIGTERM), a queued job ends as
 // stopped.
@@ -312,121 +332,121 @@ func appendLog(path, line string) {
 func supervise(ctx context.Context, jobsDir, id string) (int, error) {
 	job, err := Get(jobsDir, id)
 	if err != nil {
 		return 1, err
 	}
 	log, err := os.OpenFile(job.Log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
 	if err != nil {
 		return 1, fmt.Errorf("open log: %w", err)
 	}
 	defer log.Close()
 
 	if len(job.Exclusive) > 0 {
 		release, code, done, err := takeExclusive(ctx, jobsDir, job, log)
 		defer release()
 		if done {
 			return code, err
 		}
 	}
 
 	var memKB int64
 	var mode string
 	if Admit != nil {
 		now := time.Now()
 		// An exclusive wait already set QueuedAt; keep it so the queue cap
 		// counts the whole wait.
 		if err := update(jobsDir, id, func(j *Job) {
 			if j.QueuedAt == nil {
 				j.QueuedAt = &now
 			}
 		}); err != nil {
 			return 1, err
 		}
 		snapshot, err := Get(jobsDir, id)
 		if err != nil {
 			return 1, err
 		}
 		if err := Admit(ctx, &snapshot); err != nil {
 			// A stopped job, or a cancelled supervisor, takes the stopped path
 			// below: startChild sees Stopped and records 143, never 125.
 			stopped, serr := markStoppedIfCancelled(ctx, jobsDir, id)
 			if serr != nil {
 				return 1, serr
 			}
 			if !stopped {
 				fmt.Fprintf(log, "spindle: admit: %v\n", err)
 				msg := err.Error()
 				if err := update(jobsDir, id, func(j *Job) { j.Error = msg }); err != nil {
 					return 1, err
 				}
 				return admitDeniedExitCode, endJob(jobsDir, id, admitDeniedExitCode, 0, 0)
 			}
 		}
 		memKB, mode = snapshot.MemoryMaxKB, snapshot.ScopeMode
 	}
 	restampQueued(ctx, jobsDir, id, &job, log)
 
 	// The child is built before the job lock is taken: the scope probe may
 	// take seconds, and a Stop must not wait on it.
 	cmd, unit := buildChild(ctx, job, mode, memKB, log)
-	cmd.Env = withExclusive(tagEnv(os.Environ(), job), job.Exclusive, job.ExclusiveInherited, splitNames(os.Getenv(envExclusive)))
+	cmd.Env = withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), job.Exclusive, job.ExclusiveInherited, splitNames(os.Getenv(envExclusive)))
 	cmd.Stdout = log
 	cmd.Stderr = log
 	ownGroup(cmd)
 	// The supervisor adopts double-forked and setsid descendants, so Stop and
 	// the sampler find them.
 	if supervisorAdopts {
 		if err := setSubreaper(true); err != nil {
 			fmt.Fprintf(log, "spindle: subreaper: %v\n", err)
 		}
 	}
 	started, code, err := startChild(jobsDir, id, cmd, unit, memKB, mode, log)
 	if err != nil || !started {
 		return code, err
 	}
 
 	var stats *scopeStats
 	if unit != "" {
 		stats = newScopeStats(cmd.Process.Pid, unit)
 	}
 	stopSampler := startSupervisorSampler(os.Getpid(), id, stats)
 	stopIdle := startIdleWatch(jobsDir, id, os.Getpid(), job.Log)
 	stopReaper := func() {}
 	if supervisorAdopts {
 		stopReaper = startReaper(cmd.Process.Pid)
 	}
 	waitErr := cmd.Wait()
 	stopIdle()
 	stopReaper()
 	var leftovers []ProcRef
 	if supervisorAdopts {
 		reapRest(cmd.Process.Pid)
 		leftovers = listLeftovers(job, cmd.Process.Pid)
 	}
 	sampled, sampledTotal := stopSampler()
 	code = exitStatus(cmd.ProcessState)
 	if waitErr != nil && cmd.ProcessState == nil {
 		fmt.Fprintf(log, "spindle: wait: %v\n", waitErr)
 	}
 	peak, cpu := usage(cmd.ProcessState)
 	peak = max(peak, sampled)
 	if unit != "" {
 		if finishScope(unit, stats.oomKill, memKB, log) {
 			if err := update(jobsDir, id, func(j *Job) { j.OOMKilled = true }); err != nil {
 				return code, err
 			}
 		}
 	}
 	if sampledTotal > peak {
 		if err := update(jobsDir, id, func(j *Job) { j.PeakTotalRSSKB = sampledTotal }); err != nil {
 			return code, err
 		}
 	}
 	return code, endJob(jobsDir, id, code, peak, cpu, leftovers...)
 }
 
 // restampQueued sets the record's Tree to a fresh snapshot of the job's dir
 // when the job waited in the queue (QueuedAt set), so the job is keyed to the
 // tree it runs against rather than the one it was queued with. A job marked
 // Stopped, or a cancelled supervisor, is skipped: its child never starts. On a
 // snapshot error the old tree stays, and the failure goes to the job log and
 // to the record's RestampError, where `spindle jobs --json` shows it.
@@ -950,10 +970,31 @@ func aliveParent(jobsDir string) string {
 	for _, a := range ancestorsOf(os.Getpid()) {
 		if a == rec.SupervisorPID && procStart(a) == rec.SupervisorStart {
 			isAncestor = true
 		}
 	}
 	if !isAncestor {
 		return ""
 	}
 	return id + "@" + run
 }
+
+// withEnv returns base without every entry whose name (the text before the
+// first "=") is set in set, then set appended in order.
+func withEnv(base, set []string) []string {
+	if len(set) == 0 {
+		return base
+	}
+	names := make(map[string]bool, len(set))
+	for _, e := range set {
+		name, _, _ := strings.Cut(e, "=")
+		names[name] = true
+	}
+	out := make([]string, 0, len(base)+len(set))
+	for _, e := range base {
+		name, _, _ := strings.Cut(e, "=")
+		if !names[name] {
+			out = append(out, e)
+		}
+	}
+	return append(out, set...)
+}
diff --git a/internal/model/exclusive.go b/internal/model/exclusive.go
new file mode 100644
index 0000000..d55409e
--- /dev/null
+++ b/internal/model/exclusive.go
@@ -0,0 +1,20 @@
+package model
+
+import (
+	"path/filepath"
+	"regexp"
+	"strings"
+)
+
+var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
+
+// ValidExclusive reports whether arg is a name (1-64 characters of
+// [a-z0-9._-] starting with a letter or digit) or an absolute, clean path
+// without a comma. SPINDLE_EXCLUSIVE splits on commas, so a comma would
+// hide the path from a nested job.
+func ValidExclusive(arg string) bool {
+	if filepath.IsAbs(arg) {
+		return filepath.Clean(arg) == arg && !strings.Contains(arg, ",")
+	}
+	return exclusiveName.MatchString(arg)
+}
diff --git a/internal/model/exclusive_test.go b/internal/model/exclusive_test.go
new file mode 100644
index 0000000..3ce6b2d
--- /dev/null
+++ b/internal/model/exclusive_test.go
@@ -0,0 +1,19 @@
+package model
+
+import (
+	"strings"
+	"testing"
+)
+
+func TestValidExclusive(t *testing.T) {
+	for _, ok := range []string{"go-heavy", "a.b_c", "9x", "/tmp/go-heavy.lock", strings.Repeat("a", 64)} {
+		if !ValidExclusive(ok) {
+			t.Errorf("ValidExclusive(%q) = false, want true", ok)
+		}
+	}
+	for _, bad := range []string{"", "-x", "A", "a/b", "rel/x.lock", "/tmp/../x", strings.Repeat("a", 65), "/tmp/a,b.lock"} {
+		if ValidExclusive(bad) {
+			t.Errorf("ValidExclusive(%q) = true, want false", bad)
+		}
+	}
+}
diff --git a/internal/plan/diff.go b/internal/plan/diff.go
index 57d5c0c..1f55015 100644
--- a/internal/plan/diff.go
+++ b/internal/plan/diff.go
@@ -7,22 +7,22 @@ import (
 
 	"github.com/stanlrt/spindle/internal/model"
 )
 
 // ChangeKind classifies the difference between two versions of a plan.
 type ChangeKind string
 
 const (
 	// ChangeNone: the plans mean the same.
 	ChangeNone ChangeKind = "none"
-	// ChangeBookkeeping: only produces, consumes or shared-symbols rows differ.
+	// ChangeBookkeeping: only produces, consumes, heavy or shared-symbols rows differ.
 	ChangeBookkeeping ChangeKind = "bookkeeping"
 	// ChangeFilesAdded: the only difference is new entries in tasks' files.
 	ChangeFilesAdded ChangeKind = "files-added"
 	// ChangeProse: only task body text differs, outside spindle-task blocks
 	// and heading lines. The preamble is never prose.
 	ChangeProse ChangeKind = "prose"
 	// ChangeStructural: any other difference.
 	ChangeStructural ChangeKind = "structural"
 )
 
 // Change is the result of Classify.
@@ -48,91 +48,91 @@ func UncheckBoxes(s string) string { return checkedBoxRE.ReplaceAllString(s, "${
 // Classify compares an adopted plan with a live plan. A nil plan counts as an
 // empty one. Prose with bookkeeping is bookkeeping; prose with files-added is
 // files-added.
 func Classify(old, next *Plan) Change {
 	if old == nil {
 		old = &Plan{}
 	}
 	if next == nil {
 		next = &Plan{}
 	}
 	oldProse, oldRows := splitPreamble(old.Preamble)
 	newProse, newRows := splitPreamble(next.Preamble)
 	structural := oldProse != newProse
 	bookkeeping := !slices.Equal(oldRows, newRows)
 	prose := false
 	added := map[model.TaskID][]string{}
 	differ := map[model.TaskID]bool{}
 
 	for id := range old.Tasks {
 		if next.Tasks[id] == nil {
 			structural = true
 			differ[id] = true
 		}
 	}
 	for id, nt := range next.Tasks {
 		ot := old.Tasks[id]
 		if ot == nil {
 			structural = true
 			differ[id] = true
 			continue
 		}
 		oldHeads, oldBody := taskProse(ot)
 		newHeads, newBody := taskProse(nt)
 		if oldBody != newBody {
 			prose = true
 			differ[id] = true
 		}
 		if oldHeads != newHeads || ot.Title != nt.Title || ot.Parent != nt.Parent ||
 			ot.Test != nt.Test || ot.IntegrationTest != nt.IntegrationTest ||
 			ot.RiskDeclared != nt.RiskDeclared ||
 			!sameSet(ot.OpenQuestions, nt.OpenQuestions) || !sameSet(ot.Risk, nt.Risk) {
 			structural = true
 			differ[id] = true
 		}
-		if !sameSet(ot.Produces, nt.Produces) || !sameSet(ot.Consumes, nt.Consumes) {
+		if !sameSet(ot.Produces, nt.Produces) || !sameSet(ot.Consumes, nt.Consumes) || ot.Heavy != nt.Heavy {
 			bookkeeping = true
 			differ[id] = true
 		}
 		if !sameSet(ot.Files, nt.Files) {
 			differ[id] = true
 			for _, f := range nt.Files {
 				if !slices.Contains(ot.Files, f) {
 					added[id] = append(added[id], f)
 				}
 			}
 			for _, f := range ot.Files {
 				if !slices.Contains(nt.Files, f) {
 					structural = true
 				}
 			}
 		}
 	}
 	if !structural && !slices.Equal(old.Order, next.Order) {
 		structural = true
 		for i, id := range next.Order {
 			if old.Order[i] != id {
 				differ[id] = true
 			}
 		}
 	}
 
 	switch {
 	case structural, bookkeeping && len(added) > 0:
 		tasks := make([]model.TaskID, 0, len(differ))
 		for id := range differ {
 			tasks = append(tasks, id)
 		}
 		slices.Sort(tasks)
 		return Change{Kind: ChangeStructural, Tasks: tasks}
 	case len(added) > 0:
 		return Change{Kind: ChangeFilesAdded, Added: added}
 	case bookkeeping:
 		return Change{Kind: ChangeBookkeeping}
 	case prose:
 		return Change{Kind: ChangeProse}
 	default:
 		return Change{Kind: ChangeNone}
 	}
 }
 
 // sameSet reports whether a and b hold the same values, ignoring order.
diff --git a/internal/plan/diff_test.go b/internal/plan/diff_test.go
index 3439ac2..32a3c28 100644
--- a/internal/plan/diff_test.go
+++ b/internal/plan/diff_test.go
@@ -183,10 +183,30 @@ func TestClassifySymbolTableForms(t *testing.T) {
 	}
 }
 
 // A CRLF plan's closing fence closes its block: the carriage return is not
 // part of the fence.
 func TestIsClosingIgnoresCarriageReturn(t *testing.T) {
 	if !isClosing("```\r", "```") || !isClosing("~~~ \t\r", "~~~") {
 		t.Error("a closing fence with a trailing carriage return does not close")
 	}
 }
+
+func TestClassifyHeavy(t *testing.T) {
+	base := diffParse(t, diffBase)
+	heavy := edit(t, "id = \"1.1\"", "id = \"1.1\"\nheavy = true")
+	if got := Classify(base, heavy); got.Kind != ChangeBookkeeping || got.Tasks != nil || got.Added != nil {
+		t.Fatalf("heavy only: Classify = %+v, want bookkeeping", got)
+	}
+	testChanged := edit(t, "produces = [\"A\"]\nconsumes = []\ntest = \"go test\"",
+		"produces = [\"A\"]\nconsumes = []\nheavy = true\ntest = \"go test -race\"")
+	if got := Classify(base, testChanged); got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[1]" {
+		t.Fatalf("heavy with test change: Classify = %+v, want structural [1]", got)
+	}
+	filesAdded := edit(t, "id = \"1\"\nfiles = [\"a.go\", \"b.go\"]", "id = \"1\"\nfiles = [\"a.go\", \"b.go\", \"x.go\"]\nheavy = true")
+	if got := Classify(base, filesAdded); got.Kind != ChangeStructural {
+		t.Fatalf("heavy with files added: Classify = %+v, want structural", got)
+	}
+	if got := Classify(base, diffParse(t, diffBase)); got.Kind != ChangeNone {
+		t.Fatalf("unchanged heavy: Classify = %+v, want none", got)
+	}
+}
diff --git a/internal/plan/heavy_test.go b/internal/plan/heavy_test.go
new file mode 100644
index 0000000..158c2ab
--- /dev/null
+++ b/internal/plan/heavy_test.go
@@ -0,0 +1,97 @@
+package plan
+
+import (
+	"fmt"
+	"strings"
+	"testing"
+)
+
+// heavyPreamble is a valid spindle-run block. Fences use ~~~ so the test
+// text needs no backticks.
+const heavyPreamble = "~~~spindle-run\ntype = \"feature\"\nslug = \"heavy-commands\"\n~~~\n\n"
+
+// heavyBlock is a spindle-task block for task id with extra TOML lines.
+func heavyBlock(id, extra string) string {
+	return "~~~spindle-task\nid = \"" + id + "\"\n" + extra + "~~~\n"
+}
+
+func parseHeavy(t *testing.T, sections string) (*Plan, error) {
+	t.Helper()
+	return Parse("plan.md", []byte(heavyPreamble+sections))
+}
+
+func TestHeavyLeafTrue(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = true\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if !p.Tasks["1"].Heavy {
+		t.Fatal("leaf with heavy = true: Task.Heavy is false")
+	}
+}
+
+func TestHeavyParentTrue(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Group\n\n"+
+		heavyBlock("1", "integration_test = \"go test ./...\"\nheavy = true\n")+
+		"\n### Task 1.1: Leaf\n\n"+
+		heavyBlock("1.1", "test = \"go test ./x/\"\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if !p.Tasks["1"].Heavy {
+		t.Fatal("parent with heavy = true: Task.Heavy is false")
+	}
+	if p.Tasks["1.1"].Heavy {
+		t.Fatal("child without heavy key: Task.Heavy is true")
+	}
+}
+
+func TestHeavyAbsentIsFalse(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if p.Tasks["1"].Heavy {
+		t.Fatal("absent heavy key: Task.Heavy is true")
+	}
+}
+
+func TestHeavyExplicitFalse(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = false\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if p.Tasks["1"].Heavy {
+		t.Fatal("heavy = false: Task.Heavy is true")
+	}
+}
+
+func TestHeavyNotBooleanIsError(t *testing.T) {
+	sections := "## Task 1: Build\n\n" +
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = \"yes\"\n")
+	_, err := parseHeavy(t, sections)
+	if err == nil {
+		t.Fatal("heavy = \"yes\": want a parse error, got none")
+	}
+
+	// The error must name the plan line of the heavy key.
+	want := 0
+	for i, line := range strings.Split(heavyPreamble+sections, "\n") {
+		if strings.TrimSpace(line) == `heavy = "yes"` {
+			want = i + 1
+		}
+	}
+	if want == 0 {
+		t.Fatal("test setup: heavy line not found")
+	}
+	prefix := fmt.Sprintf("plan.md:%d:", want)
+	if !strings.HasPrefix(err.Error(), prefix) {
+		t.Fatalf("error %q does not name the heavy line; want prefix %q", err, prefix)
+	}
+	if !strings.Contains(err.Error(), "heavy") {
+		t.Fatalf("error %q does not name the heavy key", err)
+	}
+}
diff --git a/internal/plan/parse.go b/internal/plan/parse.go
index 0a7d536..a22c8ef 100644
--- a/internal/plan/parse.go
+++ b/internal/plan/parse.go
@@ -43,20 +43,21 @@ type rawRun struct {
 	Slug string `toml:"slug"`
 }
 
 type rawTask struct {
 	ID              string    `toml:"id"`
 	Files           []string  `toml:"files"`
 	Produces        []string  `toml:"produces"`
 	Consumes        []string  `toml:"consumes"`
 	Test            string    `toml:"test"`
 	IntegrationTest string    `toml:"integration_test"`
+	Heavy           bool      `toml:"heavy"`
 	OpenQuestions   []string  `toml:"open_questions"`
 	Risk            *[]string `toml:"risk"`
 }
 
 // Parse parses a plan. name is used in error messages as name:line.
 func Parse(name string, src []byte) (*Plan, error) {
 	lines := strings.Split(string(src), "\n")
 	if n := len(lines); n > 0 && lines[n-1] == "" {
 		lines = lines[:n-1] // the final newline ends the last line; it is not an empty line
 	}
@@ -142,105 +143,106 @@ func headingEnd(headings []heading, hi, n int) int {
 func addTask(p *Plan, name string, lines []string, h heading, end int, fences []fence) error {
 	line := h.idx + 1
 	parts := strings.Split(h.number, ".")
 	depth := len(parts)
 	id := model.TaskID(h.number)
 
 	if depth > maxDepth {
 		return errAt(name, line, fmt.Sprintf("task %s: depth %d exceeds %d", id, depth, maxDepth))
 	}
 	if _, dup := p.Tasks[id]; dup {
 		return errAt(name, line, fmt.Sprintf("duplicate task id %s", id))
 	}
 	var parent model.TaskID
 	if depth > 1 {
 		parent = model.TaskID(strings.Join(parts[:depth-1], "."))
 		if _, ok := p.Tasks[parent]; !ok {
 			return errAt(name, line, fmt.Sprintf("task %s: parent %s is not declared above", id, parent))
 		}
 	}
 
 	var blocks []fence
 	for _, f := range fences {
 		if f.start >= h.idx && f.start < end && f.info == taskInfo {
 			blocks = append(blocks, f)
 		}
 	}
 	switch {
 	case len(blocks) == 0:
 		return errAt(name, line, fmt.Sprintf("task %s: no spindle-task block", id))
 	case len(blocks) > 1:
 		return errAt(name, blocks[1].start+1, fmt.Sprintf("task %s: more than one spindle-task block", id))
 	}
 
 	var raw rawTask
 	if err := decodeBlock(name, lines, blocks[0], &raw); err != nil {
 		return err
 	}
 	bl := blocks[0].start + 1
 	switch {
 	case raw.ID == "":
 		return errAt(name, bl, fmt.Sprintf("task %s: missing id", id))
 	case raw.ID != h.number:
 		return errAt(name, bl, fmt.Sprintf("task %s: block id %q differs from heading number", id, raw.ID))
 	}
 	fields := []struct {
 		name string
 		list []string
 	}{{"files", raw.Files}, {"produces", raw.Produces}, {"consumes", raw.Consumes}}
 	for _, f := range fields {
 		for _, v := range f.list {
 			if strings.TrimSpace(v) == "" {
 				return errAt(name, bl, fmt.Sprintf("task %s: empty string in %s", id, f.name))
 			}
 		}
 	}
 
 	var rawRisk []string
 	if raw.Risk != nil {
 		rawRisk = *raw.Risk
 	}
 	risk, err := parseRisk(name, lines, blocks[0], rawRisk)
 	if err != nil {
 		return err
 	}
 
 	var files []string
 	for _, f := range raw.Files {
 		c, bad := cleanFile(f)
 		if bad != "" {
 			return errAt(name, bl, fmt.Sprintf("task %s: %s", id, bad))
 		}
 		if !slices.Contains(files, c) { // "a.go" and "./a.go" are one file
 			files = append(files, c)
 		}
 	}
 
 	t := &Task{
 		ID:              id,
 		Title:           h.title,
 		Depth:           depth,
 		Parent:          parent,
 		Files:           files,
 		Produces:        raw.Produces,
 		Consumes:        raw.Consumes,
 		Test:            raw.Test,
 		IntegrationTest: raw.IntegrationTest,
+		Heavy:           raw.Heavy,
 		OpenQuestions:   raw.OpenQuestions,
 		Risk:            risk,
 		RiskDeclared:    raw.Risk != nil,
 		Section:         strings.Join(lines[h.idx:end], "\n"),
 		SectionLines:    end - h.idx,
 		HeadingLine:     line,
 		BlockLine:       bl,
 	}
 	p.Tasks[id] = t
 	p.Order = append(p.Order, id)
 	if depth > 1 {
 		pt := p.Tasks[parent]
 		pt.Children = append(pt.Children, id)
 	}
 	return nil
 }
 
 // parseRisk checks the risk tags of one spindle-task block against the fixed
 // vocabulary and rejects repeats. Errors point at the risk key's line.
diff --git a/internal/plan/plan.go b/internal/plan/plan.go
index d35f9e2..c81dfff 100644
--- a/internal/plan/plan.go
+++ b/internal/plan/plan.go
@@ -6,29 +6,31 @@ import "github.com/stanlrt/spindle/internal/model"
 // Task is one node of a plan's task tree.
 type Task struct {
 	ID              model.TaskID
 	Title           string
 	Depth           int
 	Parent          model.TaskID
 	Children        []model.TaskID
 	Files           []string
 	Produces        []string
 	Consumes        []string
 	Test            string
 	IntegrationTest string
-	OpenQuestions   []string
+	// Heavy marks the task's command heavy: a leaf's Test, a parent's IntegrationTest. Its run lines carry spindle run --heavy.
+	Heavy         bool
+	OpenQuestions []string
 	// Risk lists the risk tags a leaf declares; empty when the key is absent.
 	Risk []model.RiskTag
 	// RiskDeclared reports whether the block sets the risk key, even as [].
 	RiskDeclared bool
 	// Section is the raw text of the task's own section: the heading and the
 	// spindle-task block, up to the next task heading of any depth.
 	Section string
 	// SectionLines is the number of lines in Section.
 	SectionLines int
 	// HeadingLine is the 1-based line of the task heading.
 	HeadingLine int
 	// BlockLine is the 1-based line of the spindle-task block's opening fence.
 	BlockLine int
 }
 
 // Plan is a parsed plan file.
diff --git a/internal/shellcheck/command.go b/internal/shellcheck/command.go
index c4c96fe..f388c49 100644
--- a/internal/shellcheck/command.go
+++ b/internal/shellcheck/command.go
@@ -12,21 +12,21 @@ import (
 	"time"
 
 	"github.com/stanlrt/spindle/internal/cli"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/runbind"
 	"github.com/stanlrt/spindle/internal/state"
 )
 
 const (
 	maxInput = 1 << 20
-	message  = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>"
+	message  = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>"
 
 	backgroundMessage = "spindle: a run is active, so a background or watcher command is refused here: it outlives the step and nothing reads its result. Use: spindle run --step <step> -- <cmd>, then spindle wait <job>"
 	pipeMessage       = "spindle output is short; run it whole"
 )
 
 // Test seams: the input stream, the time budget and the run probe.
 var (
 	stdin     io.Reader = os.Stdin
 	budget              = 200 * time.Millisecond
 	activeRun           = runActive
diff --git a/internal/shellcheck/command_test.go b/internal/shellcheck/command_test.go
index bb78d82..9d26ffe 100644
--- a/internal/shellcheck/command_test.go
+++ b/internal/shellcheck/command_test.go
@@ -40,21 +40,21 @@ func TestRegisterCallDecoderOnce(t *testing.T) {
 	saved := decoders
 	t.Cleanup(func() { decoders = saved })
 	decoders = nil
 	RegisterCallDecoder(sameDecoder)
 	RegisterCallDecoder(sameDecoder)
 	if len(decoders) != 1 {
 		t.Fatalf("len(decoders) = %d after two registrations, want 1", len(decoders))
 	}
 }
 
-const wantMsg = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>\n"
+const wantMsg = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>\n"
 
 // runCheck runs the command in dir with in on stdin.
 func runCheck(t *testing.T, dir, in string) (int, string) {
 	t.Helper()
 	t.Chdir(dir)
 	savedStdin := stdin
 	stdin = strings.NewReader(in)
 	t.Cleanup(func() { stdin = savedStdin })
 	var out, errb bytes.Buffer
 	code := CheckShellCommand().Run(context.Background(), nil, &out, &errb)
diff --git a/skills/writing-plans/SKILL.md b/skills/writing-plans/SKILL.md
index d7740a1..163a298 100644
--- a/skills/writing-plans/SKILL.md
+++ b/skills/writing-plans/SKILL.md
@@ -1,40 +1,41 @@
 ---
 name: writing-plans
 description: Use when a change needs more than one task, or spindle sends a quick task to plan mode
 ---
 
 # Writing plans
 
 ## Paths
 
-Run `spindle new <type> <slug>`. Write the plan to the path it prints. Never pick a path.
+Run `spindle new <type> <slug>`; write the plan where it prints. Never pick a path.
 
 ## Preamble
 
 Before the first task, write:
 
 - `**Spec:**` pointer.
 - `**Goal:**` one line.
-- One `spindle-run` block with the `type` and `slug` you passed to `spindle new`. `type`: Conventional Commits type; `slug`: kebab-case, at most 5 words.
+- One `spindle-run` block with the `type` and `slug` passed to `spindle new`. `type`: Conventional Commits type; `slug`: kebab-case, at most 5 words.
 - A shared-symbols table: every symbol two or more tasks use, with its one producer.
 
 ## Tasks
 
 - Top-level task: `## Task N: <title>`. Child: `### Task N.M: <title>`. Depth at most 3.
-- Every task, parent or leaf, has exactly one `spindle-task` block whose `id` equals the heading number.
-- Leaf keys: `files` (repo-relative paths), `produces`, `consumes` (symbols), `test` (scoped command), `risk` (`[]` for none).
-- Parent keys: `integration_test` only.
-- Siblings own disjoint files. Keep each leaf to one module.
-- Leaves sharing a Go package keep it compiling at each commit; a rename needs an alias in the producer or an order edge.
+- Every task has one `spindle-task` block whose `id` equals the heading number.
+- Leaf keys: `files` (repo-relative paths), `produces`, `consumes` (symbols), `test` (scoped command), `risk` (`[]` for none), `heavy`.
+- Parent keys: `integration_test`, `heavy`.
+- Set `heavy = true` when the command builds or runs a suite that loads the machine. Never write worker limits, locks or `flock` into a command.
+- Siblings own disjoint files. Keep leaves to one module.
+- Leaves sharing a Go package keep it compiling at each commit; a rename needs a producer alias or an order edge.
 
-Example (four-backtick fence):
+Example:
 
 ````markdown
 # Config loader
 
 **Spec:** `docs/specs/2026-01-10-config.md`
 **Goal:** Load `spindle.toml` into typed config.
 
 ```spindle-run
 type = "feat"
 slug = "config-loader"
@@ -64,31 +65,31 @@ consumes = []
 test = "make test"
 risk = []
 ```
 ````
 
 ## Risk tags
 
 Set `risk` on every leaf. Tag only when its test holds:
 
 - `concurrency`: two threads, processes or agents touch the same state, lock or file.
-- `process-control`: the task starts, signals, waits for or kills processes.
-- `security`: the task handles untrusted input, paths, secrets, permissions or authentication.
-- `parsing-semantics`: the task parses or emits a format whose edge cases decide correctness.
+- `process-control`: starts, signals, waits for or kills processes.
+- `security`: handles untrusted input, paths, secrets, permissions or authentication.
+- `parsing-semantics`: parses or emits a format whose edge cases decide correctness.
 - `cross-module-invariant`: code outside the declared files relies on a rule the task's tests cannot see.
-- `platform-specific`: behaviour differs by OS, architecture or tool version, and the dev host cannot run all of it.
+- `platform-specific`: behaviour differs by OS, architecture or tool version, and the dev host cannot run it all.
 
 ## Content per task
 
-- Record decisions (files, signatures, values, behaviour) and the tests that pin them.
+- Record decisions (files, signatures, values, behaviour) and their pinning tests.
 - Code only for algorithms that signatures, values and tests do not fix.
-- The implementer sees only the title, `**Goal:**` line and task section: repeat needed constraints and signatures. No "see Task N" or TBD.
-- Add one `Review Focus:` line: at most 5 edge cases, each with a test.
-- No commit steps. The engine commits.
+- The implementer sees only the title, `**Goal:**` line and task section: repeat constraints and signatures. No "see Task N" or TBD.
+- One `Review Focus:` line: at most 5 edge cases, each with a test.
+- No commit steps; the engine commits.
 
 ## Splitting
 
-Split only when `spindle plan check` reports a leaf size problem. Never split as much as possible. Cut code first when a plan outgrows its spec.
+Split only when `spindle plan check` reports a leaf size problem. Never split maximally. Cut code first when a plan outgrows its spec.
 
 ## Finish
 
-Map each spec requirement to a task. Run `spindle plan check <plan>` until it prints `ok`. Then run `spindle start <plan>` and follow the `spindle` skill. Do not stop for plan approval.
+Map each spec requirement to a task. Run `spindle plan check <plan>` until `ok`. Run `spindle start <plan>` and follow the `spindle` skill. Do not stop for approval.
diff --git a/templates/fixer.md b/templates/fixer.md
index 53ab326..21e5a78 100644
--- a/templates/fixer.md
+++ b/templates/fixer.md
@@ -10,21 +10,21 @@ You fix review findings on one task. The dispatch gives two paths: the brief, wh
 - A finding you judge wrong is never skipped silently. Report `done-with-concerns` and give the reason in `concerns`.
 
 ## Rails
 
 Every rail is binding. A dispatch that breaks one is wrong.
 
 - **Do not commit.** Do not commit, stage, stash, push or change git state. Read-only inspection (`git status`, `git diff`) is fine. The controller commits each task after review.
 - **Own files only.** Edit only the files the findings cite and the files the task owns. If another file needs a change, stop and report it.
 - **Scoped tests only.** Run the tests that cover the amended code and the tests a change could plausibly break. Never run the whole suite or whole-repo lint. If you cannot tell which tests cover a file, name that in the report.
 - **Ask, don't guess.** If a finding is unclear, stop and report `needs-context` with the exact question. Ask the human only through `spindle ask` (template `question`).
-- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Serialize heavy commands with `spindle run --exclusive <name> -- <cmd>`, never with a raw `flock`.
+- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Run any other heavy command (a build, or tests beyond the brief's scope) with `--heavy` after the step id; spindle applies this machine's load policy. Never add worker limits, lock files or a raw `flock` yourself; serialize other commands with `spindle run --exclusive <name> -- <cmd>`.
 - **No watchers.** Never use a watcher tool, a `sleep` loop, a background shell or a trailing `&`. Wait only with `spindle wait`.
 - **Kill by PID only.** Stop a process only by the PID you recorded, or with `spindle stop`. Never use `pkill`, `killall`, or a name pattern.
 - **No lingering work.** Before you report, stop every job, shell and tagged process you started, and check with `spindle jobs` that none still runs.
 - **Read-only helpers.** Search subagents you start are read-only.
 - **Advisor only when stuck.** When the step sets `advisor: true`, consult the advisor only for a decision you cannot make, a recurring error, or real doubt about correctness. Routine steps do not need it.
 
 ## Verify the fix
 
 For a behavior bug, add or extend a test that fails before the fix, when the brief has test steps. Re-run the tests that cover the amended code. Append the commands and the tail of their output to the report file. Reviewers do not re-run tests, so your report is the evidence.
 
diff --git a/templates/implementer.md b/templates/implementer.md
index 9f92a19..de03d62 100644
--- a/templates/implementer.md
+++ b/templates/implementer.md
@@ -3,21 +3,21 @@
 You implement one task. The dispatch gives two paths: the brief, which holds your requirements, and the report file you write. The brief holds the exact values; use them verbatim. Its instruction-files section binds you: follow those rules like the task text, and cite the rule (path:line) in your report when it shapes a decision.
 
 ## Rails
 
 Every rail is binding. A dispatch that breaks one is wrong.
 
 - **Do not commit.** Do not commit, stage, stash, push or change git state. Read-only inspection (`git status`, `git diff`) is fine. The controller commits each task after review.
 - **Own files only.** Edit only the files the brief lists. If another file needs a change, stop and report it.
 - **Scoped tests only.** Run the tests that cover your changed files and the tests a change could plausibly break. Never run the whole suite or whole-repo lint. If you cannot tell which tests cover a file, name that in the report.
 - **Ask, don't guess.** If anything is unclear, stop and report `needs-context` with the exact question. Ask the human only through `spindle ask` (template `question`).
-- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Serialize heavy commands with `spindle run --exclusive <name> -- <cmd>`, never with a raw `flock`.
+- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Run any other heavy command (a build, or tests beyond the brief's scope) with `--heavy` after the step id; spindle applies this machine's load policy. Never add worker limits, lock files or a raw `flock` yourself; serialize other commands with `spindle run --exclusive <name> -- <cmd>`.
 - **Finish your jobs.** Never end your turn while a job of your step runs or is queued. Keep waiting with `spindle wait <job>` until each job ends.
 - **No watchers.** Never use a watcher tool, a `sleep` loop, a background shell or a trailing `&`. Wait only with `spindle wait`.
 - **Kill by PID only.** Stop a process only by the PID you recorded, or with `spindle stop`. Never use `pkill`, `killall`, or a name pattern.
 - **No lingering work.** Before you report, stop every job, shell and tagged process you started, and check with `spindle jobs` that none still runs.
 - **Read-only helpers.** Search subagents you start are read-only.
 - **Advisor only when stuck.** When the step sets `advisor: true`, consult the advisor only for a decision you cannot make, a recurring error, or real doubt about correctness. Routine steps do not need it.
 
 ## Test-first work
 
 When the brief has test steps, follow them: write the failing test, run it and see it fail for the expected reason, implement, then run it and see it pass. Record the failing and passing output in the report.
diff --git a/templates/templates_test.go b/templates/templates_test.go
index 6e9c73a..4be1688 100644
--- a/templates/templates_test.go
+++ b/templates/templates_test.go
@@ -15,22 +15,22 @@ import (
 )
 
 var (
 	writer   = []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext, model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
 	reviewer = []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
 	roles    = map[string]struct {
 		role     model.Role
 		statuses []model.Status
 		phrases  []string
 	}{
-		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive"}},
-		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive"}},
+		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--heavy", "--exclusive"}},
+		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--heavy", "--exclusive"}},
 		"task-reviewer":     {model.RoleTaskReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
 		"final-reviewer":    {model.RoleFinalReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
 		"refactor-reviewer": {model.RoleRefactorReviewer, reviewer, []string{"[[declined]]"}},
 		"plan-reviewer":     {model.RolePlanReviewer, []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}, []string{"risk", "produces"}},
 		"plan-consultant":   {model.RolePlanConsultant, []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}, []string{"replan", "guidance"}},
 	}
 )
 
 // fenced returns the bodies of fenced blocks whose info string is info. A
 // fence of 3+ backticks closes only on a line of the same backtick run.
