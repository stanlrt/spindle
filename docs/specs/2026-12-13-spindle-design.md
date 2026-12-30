# Spindle design

Status: approved design, 2026-12-13.
Diagram: `docs/diagrams/spindle-flow.d2` (render: `d2 docs/diagrams/spindle-flow.d2 out.svg`).
Upstream input: `docs/specs/upstream-analysis-2026-12.json` (obra/superpowers v6.0.3 → v7.1.0, item by item).

## 1. Purpose

Spindle is a workflow engine plus a small skill set for coding agents. It
replaces the `superpowers-custom` fork (a fork of obra/superpowers) with a
standalone project, written from scratch and porting only what makes sense.

Spindle's core idea: **code makes every mechanical decision; models only
judge.** A Go engine (`spindle`) owns state, ordering, batching, model
choice, escalation, which checks run, job control, CI watching and
transport. Models plan, implement, review, fix, and talk to the human.

### 1.1 Principles

1. **No mechanical choice in skill text.** If a decision can be computed from
   facts (files, diff paths, counts, config, harness capabilities), the
   engine computes it. Skill text has one path and no branching rules.
2. **State on disk.** The engine keeps all run state in files, so it survives
   compaction, crashes and resumed sessions.
3. **One controller commits.** Implementers and fixers never commit; the
   controller commits after review. Reviews diff git trees.
4. **Evidence is stamped.** Every review verdict, gate result and CI result
   records the git tree SHA it checked. A changed tree makes it stale.
5. **Never idle while work is ready.** The engine never says "wait" while a
   step is ready, and a stop hook blocks idle turn ends where the harness has
   one.
6. **Plan recursively, execute flat.** Planning may split work into a tree;
   execution is one dependency graph of leaves (research: §12).
7. **Ask the human only real decisions.** Everything else is a ruling by a
   code-checked rule, written to the ledger and the PR body.
8. **Stack-, forge- and harness-agnostic text.** Skill text names no
   framework, forge or harness. Harness and forge specifics live in engine
   adapters and capability detection.
9. **Defaults, not lock-in.** Models per role, thresholds, gates, path
   classes and escalation ladders are configuration with sensible defaults.
   Engine code reads harness, model and platform specifics from config
   defaults or from adapters; it hardcodes none of them.
10. **Spindle sends nothing.** Spindle itself opens a network connection
    only for: the forge adapter, git remote operations on the user's
    remotes, the user's notification webhook (§3.9), the binary download by
    the installer and the plugin shim (§9), and tool installs the user
    consents to (§5.5). Commands the user configures (gates, executor and
    merge-gate helpers, the harness) open their own connections. Spindle
    has no telemetry. Bench data stays local in the run ledger and the run
    history. A future `spindle bench export` writes a redacted file (numbers,
    model names, step kinds; no paths, code or prompts) that the user may
    share by hand.

## 2. Decision log

| # | Decision |
|---|---|
| D1 | Standalone project named **spindle**, new public repo `github.com/stanlrt/spindle`. The old repo `stanlrt/cc-superpowers-parallelised` is archived with a large README banner pointing here. No fixes go into the old repo. |
| D2 | Full rewrite from scratch; port only what makes sense. Upstream (obra/superpowers) is an optional idea source, not a merge target. |
| D3 | Engine language: **Go** (typed; trivial cross-compiling; light builds on a shared 4-core VPS). No Python. State-machine `switch` statements use the `exhaustive` linter. |
| D4 | Architecture: a `spindle next` / `spindle done` state machine (§3). |
| D5 | Executors: shared tree, worktree per implementer, and remote VM, all three, via one handoff contract (§7). A remote executor is a user-supplied helper executable that speaks a versioned JSON protocol; core has no cloud adapters. |
| D6 | Harness tiers: tested in CI — Claude Code, Codex, Antigravity CLI (agy), GitHub Copilot CLI. Best effort — Cursor, OpenCode. Others: skills only via `npx skills add`. Gemini CLI is dropped (dead for consumers since 2026-06). |
| D7 | Install like caveman (JuliusBrussee/caveman): one installer, then each agent's native route. Written from facts, not copied code (§9). |
| D8 | Forge-agnostic: GitHub, GitLab, Forgejo/Gitea/Codeberg adapters plus `none` (§8). |
| D9 | Models per role are configurable; built-in defaults below (§6). |
| D10 | Fix rounds resume the same implementer for rounds 1–2 on the same tier; round 3 or any escalation starts a fresh agent with a summary; hard cap of 5 rounds (§4.6). |
| D11 | Rulings follow a code-checked rule; anything outside it asks the human (§4.7). |
| D12 | Subagents: implementers and reviewers may spawn read-only search subagents only; never writers or reviewers. Where the harness cannot nest, the controller searches before dispatch (§10.3). |
| D13 | Visual design uses the harness's artifact system, or a plain HTML file. Wireframes (layout, information architecture, flows) are cheap; accurate previews (animation, redesign) get browser review loops. The legacy visual-companion server is dropped. |
| D14 | Worktree is removed only after its PR merges, or after a local merge; a sweep removes merged worktrees before a new one is created. |
| D15 | Process rules: kill only by recorded PID; long commands run in the background; no lingering shells at report time — enforced by `spindle run` (§3.5). |
| D16 | The browser is a detected capability, never bundled (§5.5). |
| D17 | Merge gates: core holds the merge policy, polling, timeouts, head-SHA pin and fix loop. The forge adapter supplies only forge-universal gates and the merge call. Every other gate is a user helper with a versioned JSON protocol (§8.1). |
| D18 | Model rungs are abstract capability tiers (`fast`, `mid`, `strong`). Each harness maps tiers to its own model names (§6). |

## 3. Engine

### 3.1 Commands (initial set)

| Command | Purpose |
|---|---|
| `spindle init` | Detect harness, forge, browser, capabilities, path classes and gates; write config; ask the human only what it cannot detect. Onboarding asks the global questions once and writes the answers to the user file: the integration flow (§8; detected default) and the merge policy (§8.1; default `ask`; options `auto`, `ask`, `never`). Each question lists pros, cons and consequences per option (§5.6). A repo file may override both. |
| `spindle new [--quick] <type> <slug>` | Create the change's artifact directory and print the spec and plan paths (idempotent within a day until the folder is committed or run); `--quick` prints the one-task plan path. Agents never pick artifact paths. |
| `spindle plan check <plan.md>` | Parse and validate a plan (tree rules, leaf size checks); writing-plans runs it before `start`. |
| `spindle next` | Print every ready step, fully specified (step id, role, model, effort, template, brief path, return channel). Prints `wait` only when nothing is ready, naming the jobs or agents waited on. |
| `spindle done <step-id> <status> [--file report.md]` | Record a step result. Refuses while jobs the step started are still alive. |
| `spindle run [--exclusive <name>]... -- <cmd>` | Launch a background job; record PID, start time, tree SHA, deadline. `--exclusive` holds a named machine-wide lock for the job's whole life (§3.5). |
| `spindle jobs` / `spindle stop <job>` | List jobs; stop one by its recorded PID. |
| `spindle check` | Stop-hook entry point: non-zero with the ready steps if the agent must not end its turn. Reports only: writes nothing and runs no step. |
| `spindle status [--line \| --brief]` | Progress as percent of weighted steps, running and next steps, the most urgent alert, cost so far; one line or a digest (§3.9). |
| `spindle statusline [--wrapped --settings <path>]` | Statusline renderer, or the wrapper around the user's own command statusline for that settings file (§3.9). |
| `spindle template <name>` | Print an agent prompt template embedded in the binary. |
| `spindle ask <question.toml> [--step human/<topic>] [--blocks <ids>]` | Check and render a question to the human and record it as a `human/*` step; never blocks (§5.6). |
| `spindle check-shell` | Pre-tool-hook entry point for the shell tool: non-zero with a message when the command calls `flock` outside `spindle run` while a run is active (§3.5). Writes nothing; fails open. |
| `spindle check-ask` | Pre-tool-hook entry point: non-zero with the step ids while the run can progress without the human (a step ready, an agent or control step running, or a job alive), so the harness's blocking question tool is refused (§3.6). Writes nothing; fails open. |
| `spindle models` | Effective model per role and the config layer that set it. |
| `spindle bench` | Run the same plan under two configurations and compare tokens, cost, fix rounds, wall time (§13.1). |
| `spindle handoff-out` / `spindle integrate <task>` | Implementer side / controller side of the handoff contract (§7). |
| `spindle executor drive <step>` / `spindle executor test <helper>` | Run a remote writer step through the executor helper, as the step's job / check a helper against the protocol (§7.1). |
| `spindle gate drive <name>` / `spindle gate test <cmd>` | Run one merge gate as its step's job / check a gate command against the protocol (§8.1). |
| `spindle install` | Wire every detected harness and remove legacy installs with consent (§9). |
| `spindle doctor [--fix <name>]` | Report broken or conflicting installs, including active legacy installs (§9), and weaker enforcement where a hook capability is missing (§10.1). `--fix` runs a named repair that a harness adapter offers. |

### 3.2 State

All run state lives under `.spindle/` in the repository root (git-ignored),
one directory per run: plan pointer, task tree, `deps`, ledger, per-step
records, job table, escalation tiers, stamped results, estimates. User-level
config lives in `~/.config/spindle/config.toml`; repo config in
`.spindle/spindle.toml` (committable copy at `spindle.toml` in the repo root
if the user wants it shared). Keeping state inside the workspace keeps it
writable in sandboxed harnesses (Codex default sandbox).

- Engine passes (`start`, `next`, `done`, and `ask` inside a run) run one
  at a time per run: each
  holds a kernel lock on the run for its whole pass. Job supervisors (job
  records, cost history, the host's running files) never take this lock.
- The ledger is `ledger.jsonl`, one JSON event per line (time, kind, step,
  task, text); `spindle ledger --md` renders it for people and the PR body.
- Agent reports are markdown with TOML front matter between `+++` lines.
  Writers give `status`, `files_changed`, `tests`, `concerns`; reviewers
  give `status`, `[[finding]]` entries (`severity` critical | important
  | minor, `path`, optional `line`, optional `id`, `summary`) and
  `[[declined]]` entries (`path`, `reason`). `spindle done` reads the
  status from the report and rejects a missing or invalid front matter.
- Each run keeps a copy of its plan at start and after each replan, and
  `RunState` stores the plan's sha256 (checkbox marks normalized, so ticking
  a box is not a change). A hash changed outside the engine re-runs
  validation, size check and plan review, and logs a ledger event. The
  plan review re-runs at most once after a `fixed` result; drift does not
  reset that count.
- Run history (`metrics.jsonl` and a per-run summary written at finish)
  lives in the main checkout's `.spindle/history/`, so it survives worktree
  removal.
- Plan-mode spec and plan live in Spec Kit-style per-change folders,
  date-prefixed: `<artifacts.dir>/<YYYY-MM-DD>-<type>-<slug>/` (`-2` on a
  collision). In `commit` mode `spindle start` commits them as the run's
  first commit, and the engine commits every later plan change (review
  fixes, replans, drift) so the plan never blocks finishing; in `local`
  mode they live in the main checkout's `.spindle/artifacts/` and are never
  committed. Quick mode keeps its one-task plan in the run directory only.
  The branch name comes from the `[branch] name` template (default
  `{type}/{slug}`), and every engine commit subject comes from the
  `[commit] subject` template (default `{type}: {title}`, Conventional
  Commits).

### 3.3 Step graph

The run is a dependency graph of steps. Each step type declares its inputs,
an activation condition, and its stamping rule. The engine marks a step ready
when its inputs are satisfied and its condition holds.

Main path (plan mode):

1. **Size check** (code) — §4.1.
2. **Plan review** (strong tier) — checks the plan against the codebase
   for duplication of existing code, duplication across tasks, defects the
   plan mandates, wrong boundaries, gaps.
3. **Scheduling** (code) — from declared files and real produce/consume
   edges (port of `plan-batches`; phantom "related" edges are rejected).
   There is no batch barrier: a leaf may start when every leaf producing a
   symbol it consumes has committed and no running leaf declares a file it
   declares (file overlap is a dispatch-time mutex, not a layer). Once
   started, a leaf runs through review and commit whatever happens to its
   producers later (a replan may add one). Ready leaves start longest
   remaining dependency chain first, then in plan order, also when two of
   them share a file (so the later one in the plan may go first). Batches
   are still computed, for display (`spindle batches`); they never hold a
   leaf back.
4. **Per task:** pre-review code check (scoped tests, lint, typecheck on the
   task's files) → implement (fast tier, returns a patch) → task review
   (strong tier; spec compliance + quality; plus a per-task UI check if
   the task's acceptance is visual) → fix rounds → controller commit.
   **Parent check** (code): when the last child of a parent node commits,
   run the parent's integration test.
5. **Final checks, in parallel on the same tree:** correctness review;
   refactor review (code diffs only); UI tier 0 (if UI paths); migration
   up/down (if schema paths); config lint / dry run (if infra paths).
6. **Fix wave:** all findings at once; then re-run only the checks the fix
   made stale.
7. **UI tiers 1–2** (if UI paths), after the fix waves converge (§5.4).
8. **Full gates** once, on the final tree, scoped by path class.
9. **Finishing:** integrate the branch with no question to the human and
   drive it to green. Run the configured `[integration] flow` (§8): by
   default open the change request from the repo template. Watch the checks
   by head SHA, run the merge gates (§8.1) and handle review comments and
   gate findings in the fix loop. Only the final merge into the trunk
   follows `[merge] policy` (default `ask`). Sweep the worktree after merge.

Quick mode is the same graph with one task, no batching, and no separate
final correctness review (the task review covers the same diff). The refactor
review still runs.

### 3.4 Stamping and staleness

Every result records the tree SHA it ran on. When the tree changes, results
whose stamped tree differs become stale, and the engine re-schedules exactly
the checks whose inputs changed: a UI re-check only if the fix touched UI
paths; a review re-run only if the fix touched files it cited, or if the next
commit would take work that the review has not seen (addendum S11.5). The finishing
step requires a passing, current-SHA result for every configured gate and
check. "Gates ran on old code" cannot happen by construction.

### 3.5 Jobs and processes

- Long commands run through `spindle run`, never as bare background shells.
- The engine stops jobs only by recorded PID; it never pattern-kills.
- A job whose tree SHA went stale is stopped by the engine in its locked pass, with a ledger note that names the job and the reason; no `job-<id>/stop` control step appears in `next`.
- Admission: the engine on each host decides only whether a heavy command
  starts now, from measured facts: CPU and memory pressure (PSI where
  available, else load and free memory, within a container's memory
  limit) and each command's learned peak memory and CPU time from history.
  A command with no history uses the learned cost of its command family
  (a deterministic prefix of the command line); only a family with no
  history runs alone, then is learned. A cost that can never fit also runs
  alone. Admission keeps a host-derived memory floor free: above the
  out-of-memory killer's threshold when it is detectable, else the larger
  of 1 GB and 10% of RAM. Detection is a platform detail: on Linux the
  engine reads the thresholds of a running earlyoom from the process
  table; other platforms and other killers use the generic floor, and
  `[machine] min_free_mb` overrides the floor. Each admission is atomic across the host and
  reserves the admitted cost until pressure readings catch up, so queued
  jobs do not start in a burst. A queued job shows its reason in `next`;
  queue time does not count against its deadline, and a job queued longer
  than a configured cap becomes a chase step. An admission failure, or a
  job killed by the system, is not a code failure: its step runs again,
  and the human is asked after a repeat. Agents shape commands (test scope,
  and the stack's worker flag, set to the worker count the engine prints);
  users set nothing (optional overrides only). Each host, including a
  remote VM, admits its own jobs and keeps its own cost history; nothing
  coordinates CPU across machines.
- `spindle done` refuses while jobs started by that step are alive.
- Process identity: no process outlives its step, and no process is ever
  chosen for a kill by its name. Every job runs with `SPINDLE_RUN=<run
  token>` (`run-<run id>-<first 12 hex of sha256(resolved worktree
  root)>` inside a run, `scratch-<same 12 hex>` outside; the root is made
  absolute and its symlinks resolved, so two worktrees with the same run id
  never share a token and one worktree reached two ways keeps one),
  `SPINDLE_STEP=<step id>` (empty without `--step`), `SPINDLE_JOB=<job id>` and `SPINDLE_OWNER=<pid>:<start token>` in its
  environment; descendants inherit the tag through `setsid`, double-fork
  and reparenting. A job's processes are found by four means: membership
  of the job's systemd scope (its cgroup, when it has one); descent from
  the job's live supervisor; the descendants the supervisor records (pid
  and start token) when the job's main child exits, and their later
  descendants; and the env tag (Linux `/proc/<pid>/environ`, macOS
  `kern.procargs2`; Windows has no sweep). A step's processes are those of
  its jobs plus those carrying its tag. A process's own tags win: one that
  carries another job's or another run's tag is not this job's, even when
  this job recorded it as a leftover or it descends from this job's
  supervisor.
  - Owner, in order: `SPINDLE_OWNER` inherited from the environment (a job
    started from inside a job), when that pid is still alive with that
    start token; the pid in an owner variable that a harness adapter
    registers, accepted only when it is an ancestor of `spindle run`
    (§10.2; core knows no owner variable itself); the parent of
    `spindle run`'s session leader (harness tool shells run
    as session leaders, and wrappers such as `flock` stay inside the
    session); else none. A candidate that is PID 1 or the user's `systemd
    --user`, or a session leader that is `spindle run` itself, gives no
    owner. No name list decides the owner. For a job with no owner, the
    job's own end (supervisor and child both gone) replaces the owner-dead
    clause below: its tagged leftovers are swept once the job has ended,
    and never while the job is alive.
  - On Linux the supervisor is a child subreaper, so double-forked and
    `setsid` descendants stay under it; it reaps them without racing the
    wait on the main child. When the main child exits, the supervisor
    records the exit and the remaining descendants and kills nothing.
    Stop and a deadline stop kill the job's own processes only (scope,
    process group, descendants, recorded leftovers, `SPINDLE_JOB` tag),
    never a process of another alive job. A nested `spindle run` replaces
    the inherited run, step and job tags, on its child and on its own
    supervisor, so the nested job's processes carry only its own tags.
  - Containment and admission are one mechanism. `[machine] contain`
    (user file only) is `auto` (the default: probe at job start), `on`
    (probe and warn when containment is unavailable) or `off` (skip). The
    platform picks the backend. On Linux, where a systemd user manager
    answers the probe, each job runs in its own user scope with
    `MemoryMax` = max(1.5 × the learned peak of its command family, that
    peak + 512 MB), clamped to
    total memory minus the admission floor (a family with no history gets
    total memory minus the floor), `MemorySwapMax=0` and `OOMPolicy=stop`,
    so a leak kills the job's scope, not the host. Admission, not the cap,
    protects current free memory. With a scope, the learned peak also
    counts the scope's anonymous and shared memory (`memory.stat` `anon +
    shmem`, sampled with the tree; `memory.peak` counts page cache, so it
    is not used). Stop writes `cgroup.kill` of the job's own scope only. An
    out-of-memory kill of a scope is an infrastructure exit (no
    fix round; the human is asked after a repeat). Tag plus subreaper is
    the fallback.
  - `spindle done` refuses while any process of that step is alive
    (extends D15), except processes the spare list or the shared-helper
    table spares; those die at run end or when their owner dies. `spindle
    stop --step <id>` kills the step's processes.
  - Every `next` pass, `done finish` and `start --new` sweep leftovers,
    never by age. A process of an alive job is never swept: a live job ends
    only by its exit, `spindle stop`, or its deadline chase. A process of an
    ended or lost job is a leftover and is killed when its run has
    finished; or its step has no running record and no alive job, and the
    process's job started before that step's latest record ended (job
    start and record end read one wall clock); or its owner is dead (pid
    gone, or the start token differs). A process whose job tag names an
    alive job is never swept, whatever leftover list holds it. At run end (finish or replacement)
    spindle first stops the run's alive jobs, then sweeps. Every `start`
    also sweeps jobs started outside a run, by the owner-dead clause only
    (for an ownerless job, by its own end, unless a live step record still governs its leftovers).
  - Spindle never signals the owner process or its ancestors (the agent and
    the harness), nor its own process or its ancestors, whatever the tags
    say.
  - Spare list: the user config's `[[processes.spare]]` entries (`exe`, an
    absolute executable path, and an optional `arg`, a substring of one
    argv word) name processes the step-end sweep and `done` spare, together
    with their descendants (build daemons shared by later steps and the
    workers they fork; `arg` tells a daemon from other processes of a
    shared interpreter such as `java` or `node`); they die at run end or
    when their owner dies. An `exe` that is empty or not absolute is a
    config error. Entries only spare, never select,
    and a repo config file that sets the key is a config error. Shared
    helpers are a second list, `[[processes.shared]]` (`helper`, an
    executable base name, and `users`, the executable base names that use
    it; user file only; the built-in list holds one browser's crash
    handler, shared when instances use one profile): `done` ignores them,
    and the sweep spares one while another unfinished step still runs a
    process that uses it. A user list replaces the built-in list. Entries
    only spare, never select.
  - Limits: processes launched outside spindle stay invisible. Without a
    scope and after the supervisor is gone, only the env tag and recorded
    leftovers remain: the tag misses programs that rewrite their process
    title over their environment (Chrome launched through its wrapper
    script), non-dumpable programs, and programs started through `sudo`.
  - Implementers start browsers and long-lived tools only through `spindle
    run --step`.
- Named exclusives: `spindle run --exclusive <name> -- <cmd>` serializes
  jobs that must not run at the same time, across every repository and
  worktree of the host. The job supervisor itself takes a kernel lock on
  `<host state dir>/exclusive/<name>.lock` (unix
  `/tmp/spindle-<uid>/`, Windows `%LOCALAPPDATA%\spindle\`) before it
  starts the command, and holds it until the job ends. The lock file is
  open close-on-exec, so no child inherits it; the kernel drops the lock
  when the supervisor exits for any reason (exit, crash, deadline stop,
  `spindle stop`, a killed supervisor). A child that forks and lives on
  never holds the lock.
  - The argument is a name or an absolute path. A name is 1 to 64
    characters of `[a-z0-9._-]`, starting with a letter or digit, and maps
    to spindle's own lock file above. An absolute path
    (`--exclusive /tmp/go-heavy.lock`) is locked as that exact file, so
    spindle jobs interoperate with tools and agents that take raw `flock`
    on it; the supervisor creates it when missing (it must be creatable by
    the user) and holds it close-on-exec like a named lock. A relative path
    is an error. A job may name several (`--exclusive a --exclusive b`); the
    supervisor takes them in sorted order, so two jobs never deadlock on
    each other.
  - A busy name queues the job like admission does: the supervisor takes
    the names first, then asks admission, so a waiting job reserves no
    memory. Its queue reason names the name and the holding job
    (`waiting for exclusive "go-heavy" held by job j7, step task-2/code-check`),
    read from a holder note the supervisor writes next to the lock; the
    note only informs and never decides. Queue time does not count against
    the job's deadline, and the queue cap's chase step applies (§3.5
    admission). When the wait lasts longer than `[deadlines]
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
- Raw `flock` from the agent's shell is refused while a run is active: a
  forked child of `flock` keeps the lock after its parent is stopped, and
  nothing tracks it. Where the harness has a pre-tool hook on its shell
  tool, the harness adapter passes the command text to `spindle
  check-shell`. It denies the call when the command reaches `flock` in
  command position (also after variable assignments, common wrappers such
  as `env`, `nice`, `nohup`, `timeout`, `sudo`, and inside `sh -c`,
  `$(...)` and backticks) outside the argv of `spindle run`, and a run is
  active. The message points at `spindle run --exclusive`. A command it
  cannot parse, a missing run and any error allow the call. Core names no
  harness: each adapter registers a decoder for its hook payload.
- Every job and every subagent dispatch has a deadline; a missed deadline
  becomes a "chase" step, never a silent hang.

### 3.6 Anti-stall invariants

1. `next` never returns `wait` while any step is ready.
2. Full gates are never ready while a review or UI finding is open.
3. A UI check, with its fix loop, runs before gates, never after.
4. A result is never trusted for a tree it did not run on.
5. The stop hook (`spindle check`) blocks a turn end while a step is ready,
   on harnesses that support a blocking stop hook.
6. Every reported stall becomes a regression test: a recorded state plus the
   expected `next` output.
7. The harness's blocking question tool is never used while the run can
   make progress without the human: while any step is ready, any agent or
   control step is running, or any job is alive. A pre-tool hook runs
   `spindle check-ask` before that tool: it denies the call with those step
   ids and "ask through spindle ask" in that case, and allows it only when
   every open step waits for the human, the run is finished, or there is no
   run. It takes no lock, writes nothing, and fails open on its own errors.
   Running work denies without a snapshot; the full check behind an allow
   is bounded at 200 ms, and past that bound the call is allowed (a
   pre-tool hook must stay fast).
   Questions go through `spindle ask`, which never blocks (§5.6).

Known legacy failures that become tests: gates launched before a re-review
found more fixes, then the controller idled; a CI poll that slept forever on
"no checks reported"; a repo-specific gate (`icons:check`) skipped; review
and checks run strictly in sequence while CI waited; a blocking question
froze the controller for 8 hours while independent review results waited
(2026-12-13); leaked headless Chrome processes outlived their sessions and
needed a cron cleaner on the development host.

### 3.7 Path classes and conditional steps

`spindle.toml` maps path globs to classes. Class names are the user's:
the defaults are `ui`, `backend`, `schema`, `infra`, `docs`, `tests`.
Behaviour keys on a class's **traits**, never on its name. A class is a
glob list (`docs = ["docs/**"]`) or a table
(`[classes.migrations] globs = [...]`, `traits = ["schema"]`). The traits
are a closed list: `docs` (paths that are not code changes) and `schema`
(forces plan mode and adds the `data-migration` risk tag). A class named
`docs` or `schema` carries the trait of its name unless its table sets
`traits`. `spindle init` proposes globs from the repo layout; the human
confirms once. Classification runs per task (declared files) and per branch
(actual diff, recomputed on every tree change).

| Step | Runs when |
|---|---|
| Plan review, implement, task review, commit, final correctness review | always |
| Refactor review | any path outside the `docs`-trait classes |
| UI checks | a UI class in the diff (the `ui` trait arrives with UI checks) |
| Migration up/down/reapply | a `schema`-trait class in the diff (also forces plan mode); runs as a class gate |
| Config lint / dry run | runs as a class gate of the infrastructure class |
| Full gates | always, scoped by class |

### 3.8 Gates and CI

- Gates are configuration: `[gates]` per path class, proposed at init from
  what CI actually runs (the forge adapter reads its CI configuration) plus
  the repo's task runners (a stack-detector table built into `spindle
  init`; it has no config key), so local gates match CI. A configured gate cannot be
  skipped: finishing needs its current-SHA pass.
- Command steps (code checks, parent checks, gates) run their command
  through the shell in `[commands] shell`, an argv prefix. Unset, it is
  `["sh", "-c"]` on unix and `["cmd", "/C"]` on Windows.
- Implementers run only tests covering their files; the full suite runs once
  on the final tree (shared-machine rule).
- CI is watched by head SHA through the forge adapter, with hard timeouts:
  no run within N minutes → check whether CI exists for the branch → report
  "no CI" or "CI did not start" as a finding. A run that never finishes hits
  a cap. Never an endless sleep.
- Independent tail steps (real-app check, dev migration) run while CI runs;
  merge waits for every stamped pass.

### 3.9 Progress, estimates, cost

Each step is sized from plan facts (declared files and their size, brief
steps, produced/consumed symbols, path classes) and priced from this repo's
logged history (median of similar steps by type, size, module), plus
expected fix rounds from first-pass review rates. Remaining time follows the
critical path of the step graph, not the sum. The estimate is re-computed
after every step. Status output shows percent of work (each step weighted
by its estimated size; equal weights at cold start) and cost so far. No ETA
is shown: step times vary too much (fix rounds, escalations, human and
queue waits) for a time prediction to be trusted. Time estimates stay
internal (critical path, bench) until logged predicted-vs-actual error
shows they are reliable.

Per-step metrics use OpenTelemetry GenAI semantic-convention names where
they apply (`gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`,
`gen_ai.request.model`, `gen_ai.agent.name` for the role), plus a total for
harnesses that report only a total, and a schema marker naming the
semantic-conventions release the names were checked against. The
controller passes the counts with
`spindle done --input-tokens/--output-tokens` (or `--tokens`). Cost uses
per-model input and output prices; a total-only count is priced at the
input price and flagged as estimated.

Status reaches the human without being asked, driven by events and by the
human's return, never by a timer:

- **Status file:** at the end of every `start`, `next` and `done` pass,
  under the run's engine lock, the engine rewrites `.spindle/status.json`
  (temp file and rename; skipped when only the time would change) with
  `schema`, `run`, `active`, `outcome`, `updated`, `phase`, `alert`,
  `percent`, `done`, `total`, `batch`, `running` (agent and job steps),
  `jobs` (the live command steps among `running`; left out when there are
  none), `next` and `cost_usd`.
  `phase` is the run's top-level state; `alert` is the most urgent nested
  state (needs-you, then an idle job, then a late step, then a queued
  job). The step graph computes both, so renderers hold no logic. `total` may grow as the
  branch's classes become known (refactor review, gates), so `percent` can
  drop; it never shows 100 before finish. `check` and `status` never write
  the file. Every write of the file, by a pass or a supervisor, takes the
  status lock (`status.json.lock`): a pass waits up to 2 s for it. A job
  supervisor patches only `alert`, for an idle job; it waits up to 500 ms
  for the lock to set the alert and up to 2 s to clear it. The job record is the source of truth, and every pass
  derives the same alert from it. A supervisor writes no other key, so a
  job that ended since the last pass may still show as running. The patch
  is best effort and the next pass is authoritative: a pass can overwrite
  a patch, and a clear can drop a lower alert until the next pass. A
  failed write never fails the pass. After a finish or a replaced run the file keeps the last state with `active`
  false; a crash leaves it as it was until the next pass. The file is a
  public contract: `schema` changes only when a key is renamed or removed;
  readers ignore unknown keys and refuse a `schema` they do not know.
  Readers find it through the run binding: `runbind.Find` maps the session's
  working directory to the run bound to its checkout, so a session in another
  checkout of the same repository finds the run too. Without a binding, a
  reader walks up from the working directory to the first
  `.spindle/status.json`.
- **Statusline:** `spindle status --line` renders the file as one line and
  reads no other file. It runs git only through `runbind.Find`, which locates
  the bound run and sweeps dead owner bindings. Spindle never replaces an existing
  statusline. `spindle install`: with no statusline, installs `spindle
  statusline` (minimal renderer). Where the harness statusline is a shell
  command, it offers to wrap it: the installer stores the original command
  in the user config (`[[statusline.wrapped]]`, keyed by the settings file
  path) and sets the statusline to `<absolute spindle binary> statusline
  --wrapped --settings <settings path>`. The wrapper reads stdin to EOF
  (cap 1 MB, 500 ms), runs the stored command through the harness's shell with those bytes, in its own
  process group and with `SPINDLE_STATUS_WRAPPED=1` in its environment,
  prints its output unchanged, and appends the spindle segment to the last
  line after an ANSI reset, only inside a run. On its timeout, or when the
  harness stops it, it stops the child's process group by the recorded PID.
  It exits 0 whenever it printed anything. A reinstall that finds the
  wrapper does nothing. The wrapper uses the last stored entry for its
  settings path and reads only the user file. Where the harness statusline
  re-renders only on events, the installer sets a refresh interval when the
  user has none (default 15 s), and says so. `spindle doctor --fix
  statusline-refresh` removes it while it still holds the installed value.
  Uninstall restores the stored command only while the setting still holds
  the wrapper, else it warns and drops the stored entry. The installer never points a statusline at the download shim. A
  statusline that reads `status.json` itself (the harness adapter keeps a
  list of known renderers) is left as is, and it skips its own spindle
  segment when `SPINDLE_STATUS_WRAPPED` is set. A harness whose statusline
  is not a shell command gets a native provider from its harness adapter
  (§10). No tokens. A user statusline that runs `spindle statusline` itself
  declares `[statusline] embedded = true` in the user config; then install
  leaves the command alone and doctor accepts it.
- **Return digest:** where the harness has a prompt-submit hook that can
  add context, the hook runs `spindle status --brief --hook`. It reads the
  harness session id from the hook input, records the prompt time in
  `.spindle/sessions/<session id hash>` (atomic; never in run state), and
  prints the digest only when a run is active and either the session's
  previous prompt was more than `status.return_minutes` (default 10) ago or
  this is the session's first prompt. It passes the previous prompt time as
  `--since`, so "done" lists what finished while the human was away. The
  reply opens with done / running / next / blockers. It always exits 0 and
  prints nothing on any error. Nothing runs while the human is away.
- **Push:** the engine sends one notification when a pass first emits a
  `human/*` step or `spindle ask` records one (once per step id and attempt, recorded in the step
  record) and when a run finishes. Channels: an OS notification when the
  host has one, and a webhook whose URL comes only from the user config or
  the `SPINDLE_WEBHOOK_URL` environment variable; a webhook in a repo
  config file is a config error. The payload names the repository
  directory, the run slug, the event and the step id; it carries no file
  paths, findings or reasons. The engine sends after releasing the engine
  lock, with a 5 s timeout and no retry; a failure is a ledger `note` and
  never fails the pass. The URL never appears in output, ledger, metrics or
  the PR body. Where the harness has a push tool, `next` prints a `notify:`
  line and skill text says to send it. Nothing else pushes.
- **Fallback:** without a statusline, `spindle next` and `spindle done` end
  their output with a `status: <line>` line; skill text says to show the
  human that line when one is printed. Without a prompt-submit hook there is
  no digest: `spindle status` prints it on request.

Statusline layout (`spindle status --line`), width from `COLUMNS`
(unknown means narrow):

- wide (>= 120): `◐ spindle ▰▰▰▰▰▰▰▰▱▱ 82% · ◆ batch 3/5 · ●●■ · → implement task 2.1 · $0.41`
- medium (80-119): `◐ ▰▰▰▰▱ 82% · ◆ b3/5 · ●●■ · → implement 2.1`
- narrow (< 80): `◐ 82% ●2 ■1`
- Spinner: frames `◐ ◓ ◑ ◒`; the frame is the clock's Unix seconds mod 4,
  so it turns between refreshes.
- Bar: 10 cells wide, 5 cells medium, none narrow; filled cells are
  round(percent / 10) (wide) or round(percent / 20) (medium); `▰` filled,
  `▱` empty.
- Running: agents and jobs show apart. An agent is a running agent step
  (`●`, green); a job is a live command step such as tests or lint (`■`,
  yellow). For each kind with 1 to 5 running, outside narrow, the glyph
  repeats once per step (`●●■`). With more than 5 of a kind, and always in
  narrow, that kind shows as glyph and count (`●7`, `■2`). A kind with none
  is left out; with nothing running at all, `○` (grey). No word follows.
- Alerts replace the normal line at every width, highest first:
  done `✓ spindle done` / `✓ done`; abandoned `✕ spindle abandoned` /
  `✕ abandoned`; needs-you `◉ spindle needs you: <reason>` / `◉ needs you`;
  idle `⧗ idle: <reason>` / `⧗ idle`; late `⧗ chase: <reason>` / `⧗ late`;
  queued `⏵⏵ queued: <reason>` / `⏵⏵ <short>`. No glyph has an emoji form.
- Colours (colour off: no escape codes): spinner cyan (36); filled cells and
  percent grey (90) below 25 %, cyan (36) from 25 % to 89 %, green (32) from
  90 %; empty cells grey; `◆` batch blue (34); agents green (32); jobs yellow
  (33); `→` next dim (2); cost magenta (35); `·` separators grey (90). Done
  bold green (`1;32`); abandoned grey; needs-you red; idle, late and queued
  yellow.
- Drop order as width shrinks: cost, next, batch, bar. Percent, running and
  alerts always stay. Reasons collapse to one line. Width fitting measures
  the text without colour codes.
- ASCII fallback (`SPINDLE_ASCII=1`, or `TERM` is `linux` or `dumb`): spinner
  `| / - \`, bar `#` and `-`, separator `|`, agent `*`, job `%`, nothing running `o`, batch
  `#`, next `>`, needs-you `!`, done `+`, abandoned `x`, idle and late `~`,
  queued `=`.
- `--color=auto|always|never` (default auto: colour only when stdout is a
  terminal); statusline wiring passes `always`, because harness
  statuslines render ANSI colour through a pipe. `NO_COLOR` always wins.
  Outside a run: no output.

Idle (`alert` kind `idle`): an idle job uses no CPU time and prints no
output for `[deadlines] idle_minutes` (default 10, 0 off; Linux only). Its
reason names what the job waits on: a lock wait and its holder (inside or
outside the job), or each leaf process's kernel wait channel.

The digest reads run state, not the agent's memory.

### 3.10 Speed without lowering the bar

- Scoped code check before any strong-tier review.
- Re-reviews read only the fix diff against open findings.
- Minor findings collect for the final fix wave; they never cost a per-task
  round.
- Parallel fixers produce one combined re-review.
- First-pass review rate is logged per start tier, module and risk tag;
  finishing suggests raising the implementer tier, or a risk tag's start
  rung (§4.5), where it is low, and lists each leaf with no tags that
  escalated as a possible missing tag. The engine never changes config
  itself.

## 4. Planning and control rules

### 4.1 Task size (no model judgment)

Every task starts as a one-task plan (quick mode). The size check sends it to
plan mode (writing-plans) if any holds: more than 3 files declared; more than
one module/package root; a new public interface, schema or migration
(declared in `produces`); an `Open question:` line; no test command; brief
over N lines. While running, the engine promotes a task (re-splits that node,
keeping finished work) if the implementer touches undeclared files, the diff
passes ~300 changed lines, it reports BLOCKED for a design reason, or it fails
review twice. All thresholds live in `spindle.toml`. Only "two valid designs
exist" stays a judgment, and brainstorming asks the human about it.

### 4.2 Recursive plans

writing-plans emits a task tree (depth ≤ 3, ≤ ~7 children per node, a leaf
cap). Each node declares `files`, `produces` and `consumes` (by symbol).
Prose stays markdown; each task's data is one fenced `spindle-task` TOML
block (`id`, `files`, `produces`, `consumes`, `test`, `integration_test`,
`open_questions`, `risk`, `refs`), and the preamble has one `spindle-run` block (`type`, one of
`[commit] types`, by default the Conventional Commits types `feat`, `fix`,
`refactor`, `perf`, `docs`, `test`, `chore`; `slug`, kebab-case, at most 5
words). Siblings,
including top-level tasks, own disjoint files.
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
Parents become integration-check steps. Splitting is adaptive (ADaPT-style):
split only on failed leaf criteria or executor failure, never "as much as
possible".

### 4.3 Plan review

Strong tier, before any implementer, in both modes. Template is a port of
the fork's `plan-reviewer-prompt.md`. Evidence-backed plan fixes are applied
to the plan by the controller and logged; questions that need the human join
the single batched pre-flight question.

### 4.4 Branch guard

Before the first edit, if the current branch is protected, the engine
creates a branch or worktree. The protected branches are `[branch]
protected` when it is set. Else, when the remote's `HEAD` is known, the
protected branch is its target. The remote is the current branch's upstream
remote, else the only remote, else `origin`. Else the protected branches
are the union of git's `init.defaultBranch` (when set), `main` and
`master`: `init.defaultBranch` is a preference for new repositories, not
this repository's trunk, so it never replaces the fallback. A detached HEAD
also counts as protected. Protecting one branch too many costs only a new
branch. "Go ahead" is not consent to commit
on a protected branch.

### 4.5 Escalation

Only writer roles (implementer, fixer) escalate, through a configured ladder.
Rungs are capability tiers, `fast` < `mid` < `strong`, plus the `advisor`
rung (§6). Default writer ladder: `fast`, then `advisor`, then each stronger
tier. The `advisor` rung retries on the same model with the harness advisor
on; it is used only when the active harness has the advisor capability
(§10.1; `spindle init` confirms it with a real call that returned an
answer). Later tier rungs must be strictly stronger tiers; a rung that is
not stronger than the base is dropped from the ladder, and so is a tier
rung that resolves to the same model and effort as the previous tier rung
(on a harness that maps two tiers to one model, one rung, not two).
Triggers: two failed reviews on the same work item → next rung; BLOCKED for a
reasoning reason → next rung; BLOCKED for a design reason → plan consultant
immediately; last rung fails → plan consultant, then `needs-human`.
Reviewers never escalate. Tier is stored per work item, survives compaction,
resets when the item commits. Escalations are reported at finish.

Risk tags set the start rung. Every leaf declares `risk = [...]` (`[]`
means no risk; `spindle plan check` warns when the key is missing) from a
fixed vocabulary. Each tag has one decision test:

- `concurrency`: two threads, processes or agents touch the same state,
  lock or file.
- `process-control`: the task starts, signals, waits for or kills
  processes.
- `security`: the task handles untrusted input, paths, secrets,
  permissions or authentication.
- `parsing-semantics`: the task parses or emits a format whose edge cases
  decide correctness.
- `cross-module-invariant`: the task must keep a rule that code outside its
  declared files relies on and that its own tests cannot see.
- `platform-specific`: code paths that differ by OS, architecture or tool
  version and cannot all run on the dev host.
- `data-migration`: the engine adds it whenever a leaf declares a file in
  a `schema`-trait path class; planners do not write it.

The list is closed. A new tag needs a decision test and a spec change.

The plan reviewer checks each leaf's tags against these tests; a missing or
unjustified tag is a plan finding with the corrected list. The engine maps
tags to the writer's start rung through `[escalation.start]` (tag → tier, or
`advisor`); a tag not listed starts one rung above the base. A tier that is
not on the leaf's ladder maps to the first rung of that tier or stronger,
else the last rung. On a ladder without the `advisor` rung, one rung up is
the next tier; `spindle models` prints
each tag's effective start rung. A leaf starts at the highest rung its tags
give, clamped to the ladder; escalation continues from there. A fixer tier
past the fixer ladder is clamped to its last rung. Models never pick
models: the planner states facts about the work, and the engine computes
the rung.

### 4.6 Fix rounds

Rounds 1–2 resume the implementer on the same tier (it keeps its files and
reasoning; cheaper, cache-friendly). Round 3, or any escalation, starts a
fresh agent with a short summary of what was tried (breaks anchoring on its
own mistake). Hard cap: 5 rounds, then plan consultant / `needs-human`.
Resume uses the harness adapter's resume mechanism (§10.2), where the
harness has the `resume` capability.

### 4.7 Rulings

The engine classifies each plan conflict by what the ruling would change:

- **Ruling allowed:** names or file placement inside the task's declared
  files; an internal helper not exported and not in `produces`; which
  existing utility to reuse; making the plan match a fact in the code ("plan
  says `foo()`, the code has `fooBar()`"). Logged to the ledger and the PR
  body.
- **Human required:** anything in `produces`/`consumes`, a public interface,
  a schema or migration, user-visible behaviour, an acceptance criterion or
  spec line, a new dependency, a file outside the task.

Unclassifiable → ask.

### 4.8 Review rules

- Reviewers judge unspecified behaviour by what a reasonable user would
  expect (a crash on an unnamed input is not Minor).
- Reviewers list what they declined to judge, with a reason (`[[declined]]`
  in the report); the controller rules on each.
- Reviewers re-read evidence they cannot read instead of re-running tests.
- Reviews and briefs carry the instruction files governing the changed
  files, as binding rules. The file names are `[review] instruction_files`
  (default `["AGENTS.md", "CLAUDE.md"]`), checked in each directory from
  the repo root down to each file; hunks are widened to their enclosing
  function (port of the fork's review-context scripts).
- Final fix wave clears every severity.

## 5. Workflow skills (judgment)

### 5.1 Skill set

| Skill | Fate |
|---|---|
| using-spindle (bootstrap) | rewrite, ~200 words; no "1% chance / MUST" shouting |
| brainstorming | rewrite: upstream 7.x question rules (read the project first, ask only questions that change what gets built, one-reply design approval), builder-check subagent, visual guidance (D13). Every build path goes to the engine (quick mode). |
| writing-plans | rewrite: task tree, `Spec:` pointer, Review Focus (≤5 implied edge cases, each pinned by a test), path-only file names, no "commit" step, proportion check (plan much longer than spec = warning). Code detail per §13.1. |
| spindle (the loop) | new: the `next`/`done` loop, the implementer contract, file handoffs. Replaces subagent-driven-development. |
| finishing | rewrite on top of the forge layer and engine; keeps the PR-template body via file, CI and comment handling, refactor-report triage. |
| systematic-debugging | port, trimmed; the fix runs as a quick-mode task; upstream fixes (no secret echo, working find-polluter, scenario files removed). |
| test-driven-development | port trimmed + upstream writing-good-tests rules; implementers run scoped tests only. |
| requesting / receiving code review | fold into the engine's review templates; receiving keeps "verify before changing, push back with evidence, thread replies". |
| using-git-worktrees | absorbed into the engine (detection, creation keeping local commits, issue→branch, sweep). |
| executing-plans, dispatching-parallel-agents, verification-before-completion, writing-skills | dropped (all supported harnesses dispatch subagents; the engine enforces verification; `skill-creator` covers skill authoring). |

Skill files stay under ~500 words where possible (compaction re-attaches only
the first 20 KB of a skill); detail lives in templates the engine points to.
A CI lint rejects `$<digit>` in skill text (harnesses substitute skill
arguments).

### 5.2 Implementer contract

No git writes; own files only; scoped tests only; ask, don't guess; escalate
with a status (DONE / DONE_WITH_CONCERNS / BLOCKED(reason: context |
reasoning | design) / NEEDS_CONTEXT); report to a file, return a short form;
self-review; long commands, browsers and long-lived tools via `spindle run
--step`; serialize with `spindle run --exclusive`, never a raw `flock`;
kill only by recorded PID or by tag; no lingering jobs or tagged
processes at report time; ask the human only through `spindle ask`; read-only search subagents only; advisor only
when stuck.

### 5.3 Visual work in brainstorming

Two loops before any code: a **UI mock** (wireframe; the human comments, the
agent revises) and a **visual preview** (accurate: animation, redesign;
browser check, then human comments, then revise). In a repo that has UI code
with reusable components, the agent builds the mock and the preview from the
real components of the repo (a preview route or a component story). The
approved mock then is the start of the implementation. A standalone mock
(artifact or HTML) is allowed only when the repo has no UI code. The approved
mock or preview goes back into the design, and the design doc records the
approved mock files by path.

### 5.4 UI checks after code

Ladders, cheapest first; tokens only where scripts cannot judge:

| Tier | What | When |
|---|---|---|
| 0 scripted | page loads, console clean, no failed requests, key selectors present, pixel diff vs base and, when an approved mock exists, vs a render of the mock | every UI diff; runs with the final checks |
| 1 text | accessibility-tree snapshot read by the fast tier against acceptance | UI diff with behavioural acceptance |
| 2 vision | cropped, downscaled screenshots of affected views, strong tier | visual-accuracy tasks, or pixel changes outside the expected area |

When an approved mock exists, UI checks compare against it. Tier 0 runs the
pixel diff against a render of the mock, not only against base. Tier 2 gets
the mock and the screenshots of the implementation. It lists each mismatch by
exact value: token, radius, colour, spacing, and which component the
implementation reused or rebuilt. A reviewer that cannot open a ref reports
`needs-human`. It never approves from a summary.

Tiers 1–2 run once after fix waves converge; re-checks are scoped to views
mapped from the files a fix touched; tier-2 rounds capped at 3; a per-run UI
token budget in config (exceeded → `needs-human`).

### 5.5 Browser

Detected at init, recorded in config: harness browser tool → chrome-devtools-axi
→ Chrome DevTools MCP → Playwright → none. The installer offers to install
axi (needs Node and Chrome) with consent. Without any browser, accurate
previews and UI checks fall back to human-in-the-loop confirmation; never
silently skipped.

### 5.6 Questions to the human

Every question to the human (brainstorming, pre-flight, needs-human
steps, finishing triage) goes through `spindle ask`. The agent writes the
question as TOML following the shared template (`templates/question.md`);
the engine checks its structure, refuses a question with a missing required
field with an exact error, and renders it as plain text. Integration with a
harness's own question UI belongs to the harness layer.

`spindle ask` never blocks. Inside a run it records the question as a
running `human/<id>` step in run state (or attaches it to a `human/*` step
the engine already emitted, with `--step`), adds a ledger event, and
returns at once. The step graph keeps emitting every ready step; only the
steps named by `--blocks` (step ids, or task ids covering every step of
that task and its subtasks; default none) wait for the answer. A step the
engine emitted for the human blocks what its own rule blocks. The answer
comes back with `spindle done human/<id> answered --file <answer.md>`; a
`human/*` step is done only with an attached question and an answer that
names one of its options (or a note, for an open question). Outside a run,
`spindle ask` checks and renders the question and appends it to the
workspace's question log; the human's reply in chat is the answer.

- Ask only real decisions (§1.1 principle 7). A question carries its
  context in plain words, so it reads alone.
- An open question (no options) is allowed. A question with options has at
  least two.
- Each option states what it means for the human (summary), its pros, its
  cons, and its consequences per dimension that applies: user experience,
  security, performance, cost, maintenance, reversibility. At least one
  dimension is required. Technical detail appears only when the question is
  about that detail.
- Exactly one option is recommended; it comes first and says why.
- Wording follows the ASD-STE100 writing rules (one meaning per word, active
  voice, one idea per sentence, short sentences), adapted from
  danyuchn/asd-ste100-skill (MIT, credited in the README); the rules are
  paraphrased and no ASD-STE100 dictionary content is shipped. The engine
  checks sentence length (at most 25 words); the asking model judges the
  rest of the content.

## 6. Models and configuration

Config layers, last wins: built-in defaults → user file → repo file →
per-module path overrides → run flag. `spindle init` validates every tier's
model against the harness model list; `spindle models` shows effective
values.

Roles name capability tiers, never models: `fast`, `mid` and `strong`, in
that order. Each harness entry maps the tiers to its own model names. So
roles, `[[roles.override]]` and `[escalation.start]` are harness-agnostic,
and a committed repo file works for a teammate on another harness. A model
name appears only in a `[harnesses.<name>.tiers]` table. A tier that a
harness does not map uses the next stronger mapped tier, else the next
weaker one. A role's `effort` applies on the rungs of its base tier
(including the `advisor` rung); escalated rungs use their tier's effort.

Harness entries come from config. The built-in entries are defaults only;
a user may add an entry for any harness name. `harness` names the active
entry, and that entry needs a `tiers` table. `harness` is read only from
the built-in defaults and the user file (later also from detection by
`spindle init`); a repo file that sets it is a config error, so a committed
repo file never forces a harness on a teammate. A repo file may still set
`[harnesses.<name>.*]`, which is keyed per harness. Capabilities
(`advisor`, `resume`, `nested_search`, headless run) are per harness: the
harness adapter declares them (until each adapter package owns its
declaration, the built-in `[harnesses.<name>.capabilities]` rows hold it),
and a user or repo `[harnesses.<name>.capabilities]` table holds only
overrides (§10.1).

Built-in defaults:

```toml
harness = "claude-code"              # built-in and user file only

[roles]
implementer       = { tier = "fast", escalate_to = ["advisor", "mid", "strong"] }
fixer             = { tier = "fast", escalate_to = ["advisor", "mid", "strong"] }
plan_reviewer     = "strong"
task_reviewer     = "strong"
final_reviewer    = "strong"
refactor_reviewer = "strong"
ui_text           = "fast"
ui_vision         = "strong"
plan_consultant   = "strong"

[harnesses.claude-code.tiers]
fast   = "haiku"
mid    = "sonnet"
strong = "opus"

[harnesses.claude-code.capabilities] # the adapter's declaration
nested_search = true

# Unvalidated until the Codex adapter PR (Artificial Analysis, 2026-12).
[harnesses.codex.tiers]
fast   = { model = "gpt-6.1-terra", effort = "high" }   # gpt-6-luna codes below the fast tier
mid    = { model = "gpt-6.2-sol",   effort = "high" }
strong = { model = "gpt-6.2-sol",   effort = "max" }    # gpt-6.3-astra: stronger, 2x the price

# Unvalidated until the agy adapter PR. Agent files accept only flash | pro | inherit.
[harnesses.agy.tiers]
fast   = "flash"
strong = "pro"                       # mid is unmapped: it uses pro

[harnesses.agy.capabilities]
nested_search = true

[escalation.start]                   # risk tag → tier or "advisor"
# concurrency = "mid"

[commit]
subject  = "{type}: {title}"         # placeholders: {type} {slug} {title}
types    = ["feat", "fix", "refactor", "perf", "docs", "test", "chore"]
trailers = []

[branch]
name      = "{type}/{slug}"          # placeholders: {type} {slug}; must hold {slug}
protected = []                       # empty: the detected trunk (§4.4)

[commands]
# shell = ["sh", "-c"]               # unset: sh -c on unix, cmd /C on Windows (§3.8)

[review]
context_cap       = 400
instruction_files = ["AGENTS.md", "CLAUDE.md"]

[executor]                           # §7, §7.1
kind = "shared"                      # shared | worktree | remote
# helper       = "/abs/path/spindle-exec-ssh"   # remote only
# pass_env     = ["CLOUD_TOKEN"]     # user file only: variables passed to the remote run
# max_parallel = 4                   # optional; the helper's exit 75 is the real limit

[integration]                        # §8
flow = "change-request"              # change-request | merge | push
                                     # init default: forge remote -> change-request, none -> merge

[merge]                              # §8.1
policy     = "ask"                   # ask | auto | never
on_timeout = "fail"                  # fail | ask

# [[merge.gate]]                     # user merge gates; layer like [gates]
# name    = "review-bot"
# cmd     = ["/abs/path/review-gate"]
# timeout = 30                       # minutes

[artifacts]
mode = "commit"                      # or "local": never committed
dir  = "docs/spindle"

[prices]                             # USD per million tokens; no built-in values
# "model-name" = { input = 0.0, output = 0.0 }

[status]
return_minutes = 10                  # return digest threshold (§3.9)

[deadlines]
idle_minutes = 10                    # idle alert; 0 off; Linux only (§3.9)

[notify]                             # user file or SPINDLE_WEBHOOK_URL only
webhook = ""

[machine]
contain = "auto"                     # user file only; auto | on | off (§3.5)
# min_free_mb = 2048                 # overrides the admission floor
# max_cpu_pressure = 40              # Linux PSI only; elsewhere load is used

[[processes.shared]]                 # user file only; a user list replaces this one
helper = "chrome_crashpad_handler"
users  = ["chrome", "headless_shell", "chromium"]

# [[processes.spare]]                # user file only; processes the step-end sweep spares (§3.5)
# exe = "/usr/lib/jvm/java-21/bin/java"
# arg = "GradleDaemon"               # optional: substring of one argv word

# [statusline]
# embedded = false  # your statusline runs spindle statusline itself; user file only
# [[statusline.wrapped]]             # written by the installer, user file only
# settings = "/abs/path/settings.json"
# command  = "<the user's original statusline command>"
```

A path override, for example this repository's own repo file (user
decision 4 of the roadmap: strong start rung for its core modules):

```toml
[[roles.override]]
paths = ["internal/engine/**", "internal/graph/**", "internal/jobs/**"]
implementer = { tier = "strong" }
```

An override that sets only `tier` keeps the base `escalate_to`, minus the
rungs that are not stronger than the new tier. An override may also set
only `effort` or `escalate_to`.

`[roles]`, `[artifacts]`, `[prices]`, `[commit]`, `[branch]`, `[commands]`,
`[review]`, `[executor]` (except `pass_env`), `[integration]`, `[merge]`, `[[merge.gate]]`
and `[status]` layer like every other key, so a repo file overrides the
user file. `harness`, `[notify]`, `[machine] contain`, `[machine] max_writers`,
`[executor] pass_env`, `[processes]`, `[statusline] embedded` and
`[[statusline.wrapped]]` are read only from
the built-in defaults and the user file (and `SPINDLE_WEBHOOK_URL`); a repo
file that sets them is a config error.

Config migration: a renamed key keeps working for one release. Spindle
reads the old key in its own layer, applies it as the new key, and prints
one deprecation warning that names the new key (`spindle start` and
`spindle models` print them). Layer order decides across layers, as for
every key. Within one layer, when the old and the new key set the same
value, the new key wins and the warning names both. Old keys:
`[models.<harness>]` role entries and `[[models.override]]` (model names map
back to tiers through the active harness's `tiers` table; an entry with no
model keeps no tier; a model in no tier is an error that says "add it to
`[harnesses.<h>.tiers]` or use a tier name"), model names in
`[escalation.start]`, the global `[capabilities]` table (applied to the
active harness as overrides) and `[machine] systemd_scope` (`true` is `on`,
`false` is `off`).

Benchmark note (Artificial Analysis, 2026-12): Haiku 5.5 index 37, $1.87 per
task; Opus 5.5 index 59; gpt-6.1-terra index 51 (38 at medium effort), $0.96
per task; gpt-6.2-sol index 57, $1.01 per task; gpt-6-luna index 28.

## 7. Executors and handoff contract

One contract for every executor:

- **Input:** a base commit (pushed to a scratch ref, or a `git bundle`) and the
  brief.
- **Output:** a patch against the base (`git diff --binary`) plus the report,
  returned via file, scratch branch (`spindle/<run>/task-N`), or bundle.
- **Controller:** `spindle integrate` applies with `git apply --3way`,
  snapshots, builds the review package, reviews, commits.

Executors (config value, all three in scope now): **shared tree** (today's
model, cheapest); **worktree per implementer** (no collisions; per-worktree
install cost); **remote** (no CPU contention; setup cost, secrets, needs a
pushed base; provided by an executor helper, §7.1). Implementers never
commit to the feature branch; scratch commits on scratch refs are allowed
as transport.

### 7.1 Executor helper protocol

A remote executor is a user-supplied helper executable (`[executor]
helper`, §6). Core has no cloud or provider adapters. Core owns the
handoff contract, deadlines, local admission and the fix loop; the helper
owns the provider (cloud, hypervisor, SSH host, container). A reference
helper, `spindle-exec-ssh` (a pool of SSH hosts), ships as a sample, not as
part of core.

**Step mapping.** With `[executor] kind = "remote"`, the engine emits each
writer step (`task-<id>/implement`, `task-<id>/fix-<n>`) as a command step
(an existing kind). `next` prints
`spindle run --step <step id> -- spindle executor drive <step id>`. The
driver, `spindle executor drive`, is the job; every helper call is a child
process of the driver. So the job's tags, the sweep and the deadline apply
to the helper calls, and there is no new step kind and no second
supervisor. The driver job's deadline is `deadlines.agent_minutes`, since
it stands in for an agent. The driver writes `patch.diff` and `report.md`
into the step's handoff directory; then the controller runs
`spindle done <step id> <status> --file <report>`, which runs
`spindle integrate` (§7).

**Calling convention** (shared with merge gates, §8.1). The driver runs
`<helper> <verb>` with `SPINDLE_EXECUTOR_VERSION=1` in its environment,
writes one JSON object to the helper's stdin and closes it, and reads one
JSON object (at most 1 MB) from its stdout. Unknown reply keys are
ignored. Stderr goes to the job log. Exit codes:

- 0: the reply is valid.
- 3: the helper does not support the protocol version. It names the
  versions it supports on one stderr line; the run stops with an exact
  error that quotes that line.
- 75: no capacity now. The step is queued with the helper's message as its
  reason (as admission queues jobs, §3.5); this is not a failure and uses
  no retry.
- Any other code: an infrastructure failure. The step runs again, and the
  human is asked after a repeat (§3.5).

On a non-zero exit, stdout holds `{"error": {"message": "<text>"}}`.

**Verbs.** Times are RFC 3339 UTC; paths are absolute local paths.

| Verb | Request | Reply | Bound |
|---|---|---|---|
| `acquire` | `{"key": "<run>/<task>/<n>", "run": "<run id>", "task": "<task id>"}` | `{"handle": "<opaque>", "spindle": "<version on the host>"}` | 10 min |
| `run` | `{"handle", "base": {"sha": "<40 hex>", "bundle": "<path>"}, "brief": "<path>", "argv": ["..."], "env": {"K": "V"}, "deadline": "<time>"}` | `{}` | 60 s |
| `status` | `{"handle"}` | `{"state": "running" \| "done" \| "failed" \| "lost", "exit": <int, when done or failed>}` | 60 s |
| `fetch` | `{"handle", "dest": "<dir>"}` | `{"base": "<sha>"}`; writes `dest/patch.diff` (`git diff --binary` against `base.sha`, may be empty) and `dest/report.md`. The driver calls `fetch` after `done` and after `failed` (a report may exist); a missing `report.md` is an infrastructure failure | 60 s |
| `release` | `{"handle"}` | `{}` | 60 s |

- `argv` and `env`: the driver resolves the role, tier, model and effort as
  `next` does (§6), then asks the active harness adapter for the argv of a
  headless run (capability "headless run", §10.1). `env` holds the job's
  tags plus the variables named in `[executor] pass_env`, which is read
  only from the user file, so secrets never come from a repo file.
- `base`: the driver writes a `git bundle` of the base commit locally; the
  helper uploads it. Spindle needs no push. `brief` is a local path the
  helper copies.
- Idempotency: in the `acquire` key, `n` counts the task's handles that
  were released or lost (it starts at 0), not the step attempt. A driver
  that crashes after `acquire` replies but before it records the handle
  therefore gets the same handle back on the re-run, and a lost handle
  still gets a fresh one. `acquire` with a key it has seen returns the same
  handle.
  `run` on a handle that is already running is a no-op. `fetch` may be
  repeated. `status` on an unknown handle replies `lost`, which is an
  infrastructure failure. `release` on a released or unknown handle exits
  0.
- Handles: the driver records the handle in the task's item state (which
  survives across fix rounds, not in one step's record) before it calls
  `run`. The handle lives until the task commits, fails, or the run ends; a fix round calls `run` again on the same handle with the new base.
  `resume` is off on the remote executor, so each round is a fresh agent
  with a summary (§4.6). These events call `release` for every recorded
  handle with no recorded release: the commit or failure of its task, the
  sweep of an ended or lost driver job (§3.5), `spindle stop`, a deadline
  stop, and run end. A driver or helper crash therefore leaks nothing.
  On task commit, task failure, the sweep and run end, the engine pass
  calls `release` after it releases the engine lock (as the webhook is
  sent, §3.9), so a slow helper never stalls a pass. A failed `release` is
  a ledger `note`; the handle stays recorded as unreleased, and the next
  pass retries it until it succeeds. `spindle stop` and a deadline stop
  call it from their own process, under the same retry rule.
- Polling: the driver polls `status` every 15 s and prints one line per
  poll, so the idle watcher (§3.9) does not flag it.
- Deadlines: the helper enforces `deadline` on the remote side, because the
  local deadline stops only local processes.
- Head-SHA pin: `fetch` echoes `base`. `spindle integrate` refuses a patch
  whose base differs from the recorded one, as an infrastructure failure.
- Remote host: `acquire` delivers a host with git, the same spindle version
  as the driver (the driver compares the `spindle` reply field and refuses
  a mismatch), and the harness CLI with its credentials. The remote host's
  own `spindle run` admits the implementer's jobs (§3.5).
- `[executor] max_parallel` (optional) caps the drivers alive at once; the
  helper's exit 75 is the real limit.

**Conformance.** `spindle executor test <helper>` makes a throwaway repo
and runs, with argv `["sh", "-c", "echo spindle-test > SPINDLE_TEST"]`:
`acquire` twice with one key (same handle); `run`, then `status` until
`done`; `fetch` (the patch applies to the base and adds `SPINDLE_TEST`;
the reply echoes the base); `status` on an unknown handle (`lost`);
`release` twice (exit 0 both times); one call with
`SPINDLE_EXECUTOR_VERSION=999` (exit 3 and one stderr line). Every reply
must parse. It reports each violation and exits non-zero on any.

## 8. Forge layer

The core is plain git. A Go `forge` interface covers: create change request
from the repo's template (`.github/`, `.gitlab/merge_request_templates/`,
`.gitea/`, fallback body), CI status by SHA, review comments (list, reply,
resolve), merge state, the merge call, issue → branch, and the CI
configuration files it reads for gate proposals at init. Adapters: GitHub
(API / `gh`), GitLab (API / `glab`), Forgejo/Gitea/Codeberg (API / `tea`),
`none` (local merge; CI = local gates). Detected from the remote at init.

Finishing runs the flow that `[integration] flow` names. It needs no
question to the human. The values are:

- `change-request`: open a PR or MR through the forge adapter, then drive it
  to green and merge it as `[merge] policy` allows.
- `merge`: integrate the branch into the trunk directly. Merge locally,
  then push when a remote exists. `[merge] policy` still governs the merge
  step.
- `push`: push the branch only. Spindle does not merge.

Forge `none` supports `merge` and `push` only. A repo or user file that
sets `change-request` with forge `none` is a config error. `spindle init`
sets the default: a forge remote means `change-request`, no remote means
`merge`.
Jujutsu colocated repos work through their git backend. Tested in CI:
GitHub, GitLab, Forgejo. Review findings export to SARIF 2.1.0 for forge
code scanning (a forge step).

### 8.1 Merge gates

Core decides when a change request merges. Finishing integrates the
branch and drives it to green on its own (§8). Only the final merge into
the trunk follows the merge policy. Core holds the merge policy,
polling, timeouts, the head-SHA pin, the fix loop and the merge decision.

- `[merge] policy` is `ask` (the default: ask the human through `spindle
  ask` once every gate passes), `auto` (merge when every gate passes) or
  `never` (stop at a green change request). `[merge] on_timeout` names what
  a gate that is still `pending` at its timeout does: `fail` (the default:
  one important finding in the fix loop) or `ask`.
- **Built-in gates** come from the forge adapter and are forge-universal
  only: CI checks green on the head SHA, and every review thread resolved.
  Forge `none` has no built-in remote gates: the local full gates (§3.8)
  are its checks, and the merge is a local merge. User gates still run
  there, with an empty `change_id`.
- **User gates** are helpers: `[[merge.gate]]` with `name`, `cmd` (an argv
  array) and `timeout` (minutes). They layer like `[gates]`. Each gate runs
  as one command step, `spindle run --step gate/merge-<name> -- spindle
  gate drive <name>`; the driver is the job, the helper its child, as in
  §7.1. The driver job's deadline is the gate's `timeout`.
- Calling convention: the §7.1 convention, with
  `SPINDLE_GATE_VERSION=1`, verbs `check` and `reply`, and the same exit
  codes (3 version, other non-zero infrastructure; 75 is not used).
  - `check`: request `{"change_id", "head_sha", "repo"}` (`repo` is the
    absolute repo path); reply `{"state": "pending" | "pass" | "fail",
    "head_sha": "<sha judged>", "findings": [{"id", "severity", "file",
    "line", "body"}]}`. `id` and `body` are required, and `id` stays the
    same across polls. `severity` is `critical`, `important` (the default)
    or `minor`. `file` and `line` are optional. A reply whose `head_sha` is
    not the current head counts as `pending`.
  - `reply`: request `{"id", "text", "resolve": true | false}`; reply
    `{}`. It answers a finding, and resolves it when `resolve` is true.
  - The driver polls `check` every 60 s and prints one line per poll.
- Findings from every gate feed the normal fix loop in the `report.Finding`
  shape (§3.2): `id`, `severity`, `file` as the path, `line`, `body` as the
  summary. A fixer's thread reply goes through the gate's `reply` verb, or
  through the forge adapter for a built-in gate. Spindle records each
  `(gate, id, head_sha)` reply in the ledger and never sends it twice.
- Head-SHA pin: every gate result is stamped with the head SHA it judged.
  A new push restarts every gate; a result for an old SHA never counts
  (§3.4).
- `spindle gate test <cmd>` runs `check` with a fixture change id and head
  SHA, checks the reply against the protocol (including the echoed
  `head_sha`), calls `reply` once, and calls `check` with
  `SPINDLE_GATE_VERSION=999` (exit 3).
- Core text and core code name no review service. A hosted review service
  is a user gate whose helper speaks this protocol.

## 9. Distribution and install

- Go binaries for darwin/linux amd64+arm64 and windows amd64 (arm64 later),
  built in CI and attached to a GitHub release with `checksums.txt` and a
  signature checked by a key built into the binary.
- `install.sh` / `install.ps1` download the binary at install time (outside
  any agent sandbox), verify, then run `spindle install`, which wires each
  detected harness through its native route (plugin marketplace, plugin,
  agent files, hooks) and shows every change before applying.
- `npx skills add stanlrt/spindle -g` gets the skills into 30+ agents.
- Native plugin installs (e.g. `/plugin install spindle@spindle`) work; the
  shim `bin/spindle` (+ `bin/spindle.cmd`) fetches the binary on first call
  when missing (fine on Claude Code; Codex users are pointed to the
  installer because of the sandbox).
- Pickup: skill descriptions (all harnesses with skills); session-start
  bootstrap via hooks where supported (Claude Code; Codex hook trusted once
  via `/hooks`; Cursor; OpenCode plugin); opt-in marker-fenced block in the
  project's `AGENTS.md`.
- The installer adds permission allow rules, with consent, only for the
  spindle commands that act on spindle's own run state and jobs (`status`,
  `next`, `done`, `check`, `check-ask`, `template`, `ask`, `jobs`, `doctor`
  without `--fix`, `plan check`, `statusline`, `start`, `new`, `stop`,
  `logs`). `spindle run` is not allowed, because
  it runs any command; `spindle install` and `doctor --fix` edit settings.
  The consent line lists every rule.
- Target detection and flags follow cache-aware-status-line's installer
  (native routes follow caveman, D7): detect each CLI on PATH or by its
  settings file, honour `CLAUDE_CONFIG_DIR` / `CODEX_HOME` and per-harness
  settings-path overrides, `--dry-run`, `--agent <name|all>` (repeatable).
- The installer wires status (§3.9) with consent: the statusline (minimal
  renderer, or the wrapper around a command statusline), the prompt-submit
  hook where it can add context, and nothing else.
- Legacy removal: `spindle install` finds every install of
  `superpowers-custom` and of the official `superpowers`, by every route:
  plugin marketplace entries (`extraKnownMarketplaces`), enabled-plugin keys,
  plugin cache and marketplace clones, symlinks in any harness skills or
  agents directory that point into a superpowers checkout, copied skill
  directories, hook entries, and instruction-file blocks. It scans every
  harness config root, not only the default one: `CLAUDE_CONFIG_DIR` and
  similar variables, profile or alternate config directories that symlink
  into the default root, and every `installPath` in `installed_plugins.json`
  (an alternate profile can hold an older cached version). It lists each find
  with its path and removes it only with consent. A symlink is removed as a
  link; its target checkout is never deleted. The same check runs in
  `spindle doctor` and warns when a legacy install is still active.
- License: MIT, crediting obra/superpowers. Install design credited to
  caveman in the README; no caveman code is copied.

## 10. Harness layer

### 10.1 Capability table (filled by `spindle init`)

Capabilities are per harness. Each harness adapter declares what its
harness supports; `spindle init` confirms what needs a real call (the
advisor). `[harnesses.<name>.capabilities]` holds only optional overrides,
and an unset key keeps the adapter's value. A harness entry with no adapter
declares nothing: every capability is off until an override sets it. The
adapter also supplies the harness's owner variables (§3.5) and its model
list; core holds the generic rules.

| Capability | Fallback when missing |
|---|---|
| model per dispatch | role-named agent files; else inherit and tell the human once |
| available models | next tier from the model list |
| non-blocking subagents | one blocking parallel call per batch |
| concurrency / turn / time limits | cap batch size; adjust deadlines; split long tasks |
| nested subagents | controller pre-search (§10.3) |
| blocking stop hook | invariant 1 plus skill text |
| session-start injection | skill descriptions + AGENTS.md block |
| sandbox / network | state in `.spindle/`; network steps emitted as "needs approval" with the exact command |
| permission prompts | allow rules for spindle commands except `run`, `install` and `doctor --fix` |
| harness-owned worktree / detached HEAD | no branch creation; hand branch/PR to the harness UI |
| artifacts | plain HTML file |
| browser | §5.5 ladder |
| advisor | rung skipped |
| resume a running subagent | fresh agent each round |
| headless run (a non-interactive CLI run with model and effort; the adapter builds its argv) | the remote executor (§7.1) is unavailable on that harness; `spindle init` says so |
| statusline as a shell command | native provider from the harness adapter; else `status:` line in `next`/`done` output |
| prompt-submit hook that adds context | none; `spindle status` on request |
| push tool | OS notification or configured webhook; else none |
| question UI | plain-text rendering from `spindle ask` |
| pre-tool hook on the shell tool (raw `flock` interception) | skill text and the implementer contract (§5.2) |
| pre-tool hook (blocking-question interception) | stop hook plus skill text; `spindle doctor` warns that enforcement is weaker |
| process tagging / subreaper / cgroup scope | tag sweep without subreaper (macOS); no sweep, PID-only stop (Windows); tag plus subreaper without a systemd user session |

Engine-owned regardless of harness: background jobs, state, instruction-file
injection into briefs, shell (single binary), todo tracking.

### 10.2 Known per-harness facts (to verify in CI smoke tests)

- Claude Code: per-dispatch `model`; resume by messaging a running agent;
  nested subagents up to 3 layers
  (`CLAUDE_CODE_MAX_SUBAGENT_SPAWN_DEPTH`); advisor (`advisorModel`, must be
  ≥ main model; works in subagents: UNVERIFIED); SessionStart and blocking
  Stop hooks; `statusLine.command` with JSON on stdin; `UserPromptSubmit`
  stdout added to context (both to confirm in the smoke test); Bash tool
  commands carry `CLAUDE_PID` (the harness process; the Claude Code adapter
  registers it as an owner variable, §3.5) and run as session leaders
  (observed 2026-12-13).
- Harness sandboxes: a sandbox that uses a PID namespace makes recorded
  PIDs namespace-local and may end a detached supervisor with the sandbox
  (UNVERIFIED for every harness's sandbox mode).
- Codex: `spawn_agent` with `model` and `reasoning_effort`, `fork_turns:
  "none"`; role files in `.codex/agents/*.toml`; `[agents]`
  `default_subagent_model`, `max_threads` (default 6), `max_depth` (default
  1: children cannot spawn — installer offers `2` with consent);
  `followup_task` to resume (the adapter's resume mechanism, §4.6); `wait_agent` in 5–10 minute stretches; default
  sandbox blocks network; statusline is built-in items plus
  `status_line_provider` (an MCP server tool), not a shell command;
  prompt-submit context injection UNVERIFIED.
- agy: `invoke_subagent`; custom agents in `.agents/agents/<name>.md`
  (global `~/.gemini/config/agents/`), frontmatter `model: inherit|flash|pro`;
  nesting up to 10 levels (grant mechanism UNVERIFIED); artifacts built in;
  `statusLine.command` in `~/.gemini/antigravity-cli/settings.json`;
  prompt-submit context injection UNVERIFIED.
- Copilot CLI: custom agents in `.github/agents` / `~/.copilot/agents`;
  `/fleet`; nesting undocumented; Copilot Free includes the CLI but only auto
  model selection — testing model-per-role needs Copilot Pro.
- Cursor: nesting main → L1 → L2 (staff forum reply).
- OpenCode: children denied the `task` tool by default (UNVERIFIED, conflicting
  reports); plugin can inject system prompt.
- Copilot CLI, Cursor, OpenCode: statusline and prompt-submit context
  injection UNVERIFIED.

### 10.3 Nested search

`nested_search` is a capability the harness adapter declares, like
`advisor` and `resume`; config holds only an optional override (§10.1). The
Codex adapter derives it from the Codex `max_depth` setting; offering that
setting is the Codex adapter's job. True (Claude Code, agy, Cursor; Codex
with `max_depth = 2`): implementers and reviewers keep the subagent tool for
read-only search returning `file:line` findings. False (OpenCode, Copilot,
Codex default): the controller searches before dispatch and puts findings in
the brief's context slot. Everywhere: a step that changed files outside its
task fails.

## 11. Repository and development

- Repo: `github.com/stanlrt/spindle` (public). Layout (initial):
  `cmd/spindle/`, `internal/{engine,state,graph,steps,jobs,forge,harness,config,estimate,review,report,metrics,workspace}/`,
  `skills/`, `templates/`, `docs/`, `install/`.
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
  Go too. Every Go compile, test or lint run executes as
  `flock /tmp/go-heavy.lock <cmd>` with `GOFLAGS=-p=1` and `GOMAXPROCS=2`
  while iterating. This lock is machine-wide, so other projects that
  build Go can opt in to the same file. Inside a spindle run, `spindle
  run --exclusive /tmp/go-heavy.lock -- <cmd>` replaces the raw `flock` (§3.5). With
  `--exclusive /tmp/go-heavy.lock` the job shares the machine-wide lock
  file with every other project that takes it with raw `flock`. No
  gopls daemons or watchers are left running.
- Diagrams in D2 with the TALA layout pinned in the file.

## 12. Research notes behind the design

- Anthropic multi-agent research system: agents ~4× chat tokens, multi-agent
  ~15×; coding is less parallelizable than research.
- Kim et al. 2025 (Google/MIT, arXiv 2512.08296): multi-agent −39–70% on
  sequential tasks, up to +81% on decomposable ones; independent agents
  amplify errors 17.2×; centralized coordination limits it.
- Cemri et al. (NeurIPS 2025): failures cluster in spec/design, inter-agent
  misalignment, verification.
- Cognition: parallel writers make conflicting decisions; single-threaded
  writes work.
- ADaPT (NAACL Findings 2024): decompose as needed, on executor failure.
- Plan detail vs cheap executors (2026-12 survey):
  - Aider architect/editor (2024-09): prose plans from a strong architect plus
    a cheaper editor beat the editor alone (o1-preview + Sonnet 82.7% vs Sonnet
    alone 77.4%).
  - Anthropic advisor strategy (2026-04): Haiku with an Opus advisor scored
    41.2% vs 19.7% for Haiku alone on BrowseComp; advice is short plans of
    400-700 tokens.
  - obra/superpowers v6.4.2: decision-only plans took about 1/4 of the time
    and 1/3 of the tokens to write, and executed 9/9 on planted-defect probes on
    Sonnet 5, the same as full-code plans.
  - arXiv 2611.04320 (2026-11): prose plans with code excluded lifted small
    coders; 61% of cross-model pairs matched or beat same-model pairs.
  - arXiv 2603.26458 (2026-03): strong manager plus weak worker resolved 62%
    vs 60% for a strong single agent, using a fraction of the strong-model
    tokens. A weak manager adds nothing.
  - Gap: no study varies code in the plan with the executor held fixed, and
    none uses Haiku-class executors on repo tasks.
- Process containment prior art: the author's `chrome-run` and
  `chrome-reaper` (github.com/stanlrt/linux-configs, `axi/`, MIT): one
  memory-capped systemd scope per headless Chrome, and a reaper that judges
  by owner rather than age, treats adoption by PID 1 or `systemd --user` as
  orphaning, spares the crash handler while any browser lives, and never
  signals the agent process. Measured on the development host
  (2026-12-13): Chrome started through its wrapper script rewrites its
  process title over its environment, so `/proc/<pid>/environ` loses the
  tag in every Chrome process but the crash handler; instances with
  separate profiles each start their own crash handlers; an out-of-memory
  kill inside a scope stops the scope (main process exit 143), and the
  scope's cgroup is gone after exit.
- Standards: there is no workflow-format standard. Spindle follows
  AGENTS.md, Agent Skills, Spec Kit-style per-change folders, date-prefixed,
  OpenTelemetry GenAI field names and SARIF export.

## 13. Open items

1. **Plan code detail — decided: B, measured early.** Plans record decisions
   (files, signatures, values, Review Focus); code bodies appear only for
   algorithms the signature, spec values and tests do not determine. Evidence
   (§12) supports strong-planner prose plans for cheaper coders; none supports
   full-code plans; no study tests Haiku-class executors on multi-file agentic
   work, and none decomposes total cost. So `spindle bench` is built early
   (order of work, step 2b) to compare B against A (full code for non-trivial
   logic) on the fast tier (Haiku on Claude Code) on real repos, measuring pass rate, fix rounds, escalations,
   total tokens, cost and wall time. The escalation ladder (§4.5) and
   per-module tier overrides (§6) are the safety net if the fast tier struggles under B.
2. Copilot Pro subscription needed to test model-per-role on Copilot CLI.
3. UNVERIFIED harness facts in §10.2, settled by CI smoke tests.

- **Packs (after v1).** Use-case packs (frontend, backend, infra/CI, later
  library and data) add to the one core flow, never fork it. The engine
  activates a pack from path classes in the diff, never a model choice. A
  pack is data plus text: extra planning artifacts (frontend: user flows as
  statecharts, which UI checks test against), extra graph steps and gates,
  template fragments, config defaults. v1 builds no pack code; it keeps the
  seams pack-ready: path classes, gates per class, templates resolved by
  name, layered config. Start with two packs before any general plugin API.
- **Design principles (v1, order of work 3).** A repo design-principles
  file, on by default and tunable per repo, tells the planner to model
  stateful behaviour explicitly (FSM or statechart for lifecycles, Petri
  nets for concurrency and shared resources, transition tables as data)
  and to keep code highly structured. The plan reviewer and the refactor
  reviewer flag implicit state machines (boolean-flag soup, status strings
  compared across files). Implementer briefs carry the chosen structure;
  implementers do not choose it. Spindle's own item lifecycle (transition
  table, completeness test, generated diagram) is the reference example.

## 14. Order of work

1. This spec (done).
2. Go engine core: config, state, step graph, `next`/`done`, `run`/jobs,
   stamping, path classes, size check; ports of `plan-batches`, snapshot,
   review-package, task-brief, instruction-files.
   2b. Token/cost/time logging per step and a minimal `spindle bench`
   (§13.1), early enough to measure plan styles before the skills harden.
3. Skills rewritten on the engine (using-spindle, brainstorming,
   writing-plans, spindle loop, finishing, debugging, TDD) and templates
   (implementer, plan reviewer, task reviewer, final reviewer, refactor
   reviewer, UI checks).
4. Executors: shared tree, worktree, remote VM; handoff contract.
5. Forge adapters: GitHub, GitLab, Forgejo, none.
6. Harness layer: capability detection, adapters, installer, release
   pipeline, CI smoke tests per tested harness.
7. Estimates, the full stall-regression suite, and the rest of `spindle bench`.
8. Archive the old repo with a banner.
