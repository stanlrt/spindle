# Review package: a47d0a8dacd525b6aaf430b5fe1cdb3f0238478a..a81753938933564123f9c95a83ca1e2fc4c2d406
# Scoped to: :(literal)docs/specs/2026-12-13-spindle-design.md :(literal)skills/writing-plans/SKILL.md
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)
# Context capped (-U10 shown): docs/specs/2026-12-13-spindle-design.md

## Files changed
 docs/specs/2026-12-13-spindle-design.md | 46 ++++++++++++++++++++++++---------
 skills/writing-plans/SKILL.md           | 37 +++++++++++++-------------
 2 files changed, 53 insertions(+), 30 deletions(-)

## Diff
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
