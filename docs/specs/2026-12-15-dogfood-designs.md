# Spindle design addendum: dogfood designs

Status: draft, 2026-12-13. Amends `docs/specs/2026-12-13-spindle-design.md`
("the main spec"). It uses the vocabulary of the seams amendment to the main
spec (tiers and roles, harness registry, `check-shell`, `run --exclusive`),
because the seams PR merges before any code from this addendum. After both
land, each section here folds into the main spec section it names.

Inputs: `.spindle/notes/progress.md` follow-ups (1)-(22) and handoff items
7-10; `.spindle/notes/seams-dogfood-gaps.md` (gaps from the first run of a
plan with spindle); `.spindle/notes/triage-fuzz-finds.md`. The item-by-item
disposition is `.spindle/notes/disposition-dogfood.md`.

## 0. Why

The first spindle-driven run (the seams plan) showed four failure classes:

1. The controller loses or mistypes engine output: truncated `next` output,
   step ids typed by agents, stop-hook text acted on directly.
2. Agents leave harness work behind that spindle cannot see: background
   shells and watchers that outlive the hand-back.
3. Flat size caps (files, diff lines, brief lines) split plans into many
   small leaves, and every plan edit stalls all work behind a full plan
   review.
4. Mechanical decisions still reach the human or the controller: a plan
   that fails `plan check`, a stale branch base, a replan with no template.

Each section below removes one cause. Principle 1 of the main spec (no
mechanical choice in skill text) and principle 5 (never idle while work is
ready) decide every trade-off here.

### S0. Small CLI surface (user decision, 2026-12-13)

Every command is surface a model can misuse. Misuse is prevented first by
idempotent output, binding by identity, hooks that deny or rewrite, and the
shape of the output, and only last by a new command. This addendum adds two
public commands: `spindle wait` (S6.1) and `spindle verify` (S3, for CI).
Everything else is a flag or an argument of an existing command, a hook
entry point the adapter calls, or an engine-internal subcommand that is not
in the usage text and that agents never type.

## S1. Automatic plan fix and rebase steps

Main spec: §3.1, §3.3, §4.2. Closes follow-up (6).

### S1.1 Plan fix

`spindle start` no longer refuses a plan that fails `plan check`. It creates
the run in the planning phase and emits `plan/fix-1`, an agent step:

- Role `plan_fixer`, default tier `mid`, template `plan-fixer`. The brief
  holds the exact `plan check` output (every problem, each with its rule,
  limit key and fix, S8.6) and the plan path.
- The fixer edits the plan and runs `spindle plan check` until it prints
  `ok`, or until it finds a problem it cannot fix without a design choice.
  It reports `fixed` or `needs-human` (with the choice, as a question
  draft).
- On `fixed`, the engine runs `plan check` itself. A plan that still fails
  emits `plan/fix-<n+1>`. After `[planning] max_fix_rounds` (default 3)
  failed rounds, or on `needs-human`, the engine emits `human/plan-fix`
  with the remaining problems.
- Size check and plan review run only on a plan that passes `plan check`.
- The same step fixes a plan edit that drift found invalid only when the
  invalid edit is stable (S8.7); a plan edit in progress is never "fixed"
  by an agent.

### S1.2 Rebase

The engine keeps the branch on the trunk's current head without asking.

- Trigger: at `spindle start` and before the full gates, the engine
  compares the merge base of the branch with the trunk head (the protected
  branch of §4.4, its remote-tracking ref after a `git fetch` when a remote
  exists). When the trunk moved, it emits `rebase`, a command step that runs
  the engine-internal subcommand `spindle internal rebase` (not in the
  usage text; `next` prints the whole line). A forge that reports the change request out of date
  (§8) emits the same step.
- The rebase runs in a temporary worktree of the branch, never in
  the run's worktree. With no conflict, it moves the branch ref and resets
  the run's worktree to it (the worktree holds no uncommitted work at these
  points; the step is not ready while any writer step runs or the tree is
  dirty).
- On a conflict, the job exits with the conflict list, and the engine emits
  `rebase/resolve-<n>`, an agent step (role `resolver`, default tier `mid`,
  template `resolver`) that works in the temporary worktree. The resolver
  keeps both sides' intent; it reports `resolved`, or `needs-human` only
  for a genuine choice (both sides change the same behaviour in
  incompatible ways), with a question draft. After `resolved`, the
  engine continues the rebase; a later conflict emits the next round.
- After a rebase, the tree changed, so every stamped result is stale by
  construction (§3.4) and the checks whose inputs changed run again.
- No writer step is ready while `rebase` or `rebase/resolve-<n>` runs.
- `[integration] rebase = "auto"` (default) or `"never"` (a repo that
  forbids rewriting branch history; the engine then emits `merge-trunk`,
  which merges the trunk into the branch the same way).

## S2. Step output the controller cannot lose

Main spec: §3.1, §3.3. Closes follow-ups (8), (8b), (20), (21); gaps 1, 13,
14, 26, 32, 33.

### S2.1 Reprint without a new command

The CLI stays small (S0). Losing a block is made harmless with the commands
that exist:

- `spindle next <step id>...` reprints the full block of each named step in
  any state (ready, running, done, archived), with its brief, report and
  job paths. It issues nothing new, takes no engine lock and writes
  nothing. `next` with no argument behaves as today.
- `next` ends with one line that lists every step id it printed
  (`printed: task-3/implement task-4/review`), and each running line names
  its step id, so a truncated view still shows which ids to reprint.
- The shell guard (`check-shell`, S6.2) denies piping or truncating
  `spindle next` or `spindle status` output (`| head`, `| tail`, `| cut`,
  `| grep`), with the message `spindle output is short; run it whole`.
- Where the harness has a pre-tool hook on its subagent tool (S5
  `pre-tool-dispatch`), the adapter records the dispatch from the prompt's
  first line (the step id) and the agent identity. This feeds S6.3 and S9;
  it changes nothing in `next`.

### S2.2 Block content

- Key fields come first, in this order: step id, kind, role, tier and
  model, effort, brief, report, the exact `done` line. The template name and
  the rest follow.
- A step whose brief cannot be built is not printed as ready; `next` fails
  with the exact error and a ledger event. An empty `brief:` value is never
  printed.
- A running command step's line names its job id, its deadline, the queue
  reason when queued, and `spindle wait <job>` and `spindle logs <job>`.
- A control step's block says what each status does next. For a queued
  job's chase: `answered` keeps the job queued and restarts the queue clock;
  `stopped` stops the job, and its step runs again later as an
  infrastructure exit (§3.5).

### S2.3 Stop hook text

`spindle check` prints only the ready step ids and one line:
`run spindle next`. It prints no brief, report or `done` line, so a
controller that reads only the hook text cannot dispatch from it.

## S3. Repository enforcement

Main spec: §3.1, §9. Closes handoff item 7. Process evidence, not a
tamper-proof control.

- `spindle init --enforce` writes the committed project settings of each
  wired harness that enable spindle and disable the legacy plugins (on
  Claude Code: the project `settings.json` `enabledPlugins` entries), and
  `[spindle] min_version` in the committed repo file. It shows every change
  first.
- Session check: the session-start hook runs `spindle doctor --session`,
  a quiet mode of the existing doctor. It prints one warning line, and
  never blocks, when spindle is missing on
  PATH (the hook script itself prints this), older than `min_version`, or
  when a legacy plugin is active for the session. It prints nothing
  otherwise.
- Trailers: every engine commit carries `Spindle-Run: <run id>` and
  `Spindle-Step: <step id>` trailers, after the `[commit] trailers`.
- Evidence: in artifacts `commit` mode, `done finish` commits
  `<change dir>/evidence.json`: the tree SHA it covers, the passing task
  reviews, final reviews and gates with their stamps, and the run id. The
  covered tree is the tree of the commit before the evidence commit.
- `spindle verify [--base <ref>]` (for CI) checks every non-merge commit in
  `<base>..HEAD`: each carries both trailers; the last commit is the
  evidence commit, it changes only `evidence.json`, and its covered tree
  equals the tree of its parent; every configured gate has a pass stamped
  for that tree. It prints every violation and exits non-zero on any. In
  `local` mode it checks trailers only.
- CI wiring (a workflow step that runs `spindle verify`) is offered by
  `spindle init --enforce` once the forge adapter can write it (forges PR).

## S4. Harness todo mirror

Main spec: §10.1 (todo tracking is engine-owned). Closes handoff item 9
(revised by the user: no hook; a neutral list plus one payload per
harness). Facts: `.spindle/notes/harness-facts-2026-12-13.md`.

- Core computes a neutral item list from run state: one item per top-level
  task, plus the phase items `plan review`, `final checks`, `gates` and
  `finish` (only those the run has). Each item has an id, a title and a
  state: `pending`, `in_progress` or `done`. A task is `in_progress` while
  any of its steps is issued or running.
- `next` and `done` append one
  `todo:` line only when the list changed since the last printed one (the
  hash is kept in run state). The line holds the exact payload of the active
  harness's todo tool, built by its adapter, so the controller copies it
  into one tool call. No line when the adapter declares no todo tool.
- The todo list is display only. The loop skill says so: never read it to
  decide anything; `next` decides.
- Payloads (each adapter pins its schema with a fixture captured from the
  harness in its smoke test):

| Harness | Tool | Payload | Status |
|---|---|---|---|
| Claude Code | `TodoWrite` | `{"todos": [{"content", "status": "pending" \| "in_progress" \| "completed", "activeForm"}]}` | tool present in 2.1.346; field list to pin in the smoke test. The newer `TaskCreate`/`TaskUpdate` tools need harness-assigned ids, so the adapter does not target them; with only those tools enabled, no line |
| Codex | `update_plan` | `{"plan": [{"step", "status": "pending" \| "in_progress" \| "completed"}]}` (unknown fields rejected) | verified in source |
| OpenCode | `todowrite` | `{"todos": [{"content", "status"}]}` | verified in source; adapter after ready |
| agy, Cursor, Copilot CLI | none documented | no line | UNVERIFIED |

## S5. Hook capabilities per harness

Main spec: §10.1, §10.2. Closes handoff item 10.

Every guarantee below has an engine-level form that holds on every harness
(the engine's deadlines, chases, alerts and `done` refusals). A hook only
makes it immediate. Each harness adapter declares a `hooks` capability: the
set of hook features it wires. `spindle doctor` lists each guarantee as
`enforced` or `degraded`, with the fallback in use.

| Feature | Guarantee it enforces | Fallback without it |
|---|---|---|
| `stop-block` (block a turn end, with a reason) | invariant 5: no idle turn end while a step is ready | invariant 1 and skill text; wake path (S6.5) |
| `pre-tool-deny` on the question tool | invariant 7 (`check-ask`) | stop hook plus skill text |
| `pre-tool-deny` on the shell tool | raw `flock` refusal (`check-shell`); background and watcher refusal (S6.2) | implementer contract; `done` refusal on tagged processes; S6.3 report check at `done` |
| `pre-tool-agent-id` (the pre-tool payload names the calling subagent) | S6.2 applies to subagents only; S9 binding by identity | S6.2 applies to every caller during a run; S9 falls back to one live writer |
| `pre-tool-rewrite` (the hook may replace the tool input) | S9: `spindle run` without `--step` gets the step added | S9 single-live-writer binding, else refusal |
| `pre-tool-dispatch` (pre-tool hook on the subagent tool) | S2.1 records which agent runs which step (used by S6.3, S9) | S6.3 and S9 fall back as their rows say |
| `subagent-stop-block` | S6.3: an agent cannot hand back with a missing report or live step jobs | `done` refusal, then a resume (S10) |
| `context-inject` (session start, prompt submit) | session check (S3), return digest (§3.9) | `spindle status` on request |
| `async-wake` (a hook or background task can wake an idle session) | S6.5 wake path | the controller runs `spindle wait` (no job) as one bounded background task |

Known per-harness facts (2026-12-13; UNVERIFIED items settle in each
adapter's smoke test):

| Harness | stop-block | pre-tool-deny | agent-id | rewrite | dispatch | subagent-stop-block | context-inject | async-wake |
|---|---|---|---|---|---|---|---|---|
| Claude Code | yes | yes (`Bash` matcher also covers Monitor) | yes (`agent_id`) | yes (`updatedInput`) | yes (`Agent`) | yes | yes | background task completion notifies; `asyncRewake` hook UNVERIFIED in detail |
| Codex | yes (continue with reason) | yes (no `ask`) | UNVERIFIED in pre-tool | yes | yes (`spawn_agent` matches `Agent`) | yes | yes | UNVERIFIED |
| agy | yes (`continue`) | yes | yes (`rootConversationId`) | yes (`overwrite`, shallow merge) | UNVERIFIED | no event | session start only | UNVERIFIED |
| Cursor (Grok Build docs) | no (follow-up message only) | yes | no | yes (`updated_input`) | `subagentStart` can deny | no | session start, post-tool | UNVERIFIED |
| Copilot CLI | yes (`agentStop`) | yes | yes (`agentId`) | yes (`modifiedArgs`) | UNVERIFIED | yes | session start, subagent start | UNVERIFIED |
| OpenCode | UNVERIFIED | yes (throw) | UNVERIFIED | yes | UNVERIFIED | UNVERIFIED | yes (V2 synthetic message) | UNVERIFIED |

Core names no harness: each adapter registers its payload decoder and
output encoder for every hook feature it declares (the seams harness
registry). This PR builds the Claude Code adapter's features; the other
adapters build theirs in their PRs.

## S6. No agent work outlives its step

Main spec: §3.5, §5.2. Closes follow-up (22); gaps 16, 28, 29, 30, 36, 42.

Root cause (gap 29): a long command in the agent's shell moves to a harness
background task (Claude Code does this at the tool timeout); the agent then
polls it with a watcher; the watcher outlives the hand-back; spindle sees
none of it. The fix removes each link.

### S6.1 `spindle wait`

`spindle wait <job>... [--timeout <seconds>]` (one new command; with no
job it is the wake wait of S6.5) blocks until every named job
ends, then exits with the first non-zero exit code among them (0 when all
passed) and prints each job's exit and log path. On timeout it exits 124
and prints `still running; run spindle wait again`. The default timeout is
the active adapter's foreground bound minus a margin (Claude Code: the
shell tool moves a command to the background at its timeout, default
2 minutes, so the default is 100 s). Templates tell agents to start long
commands with `spindle run` and wait with `spindle wait`, called again on
124; never with a watcher, a `sleep` loop or a background shell.

### S6.2 Pre-tool guard on background work

While a run is active, the adapter's pre-tool hook on the shell tool runs
`spindle check-shell` (seams) with the full tool input. Besides raw
`flock`, it now denies, for calls made inside a subagent:

- a shell call with the harness's background flag set (Claude Code
  `run_in_background: true`);
- the harness's watcher tool (Claude Code `Monitor`, which the `Bash`
  matcher covers).

The message names the replacement: `spindle run --step <step> -- <cmd>`,
then `spindle wait <job>`. The controller (a call with no subagent
identity) is allowed, because it owns the one wake task (S6.5). On a
harness without `pre-tool-agent-id`, the guard applies to every caller
except `spindle wait` itself.

Where the harness has `pre-tool-rewrite`, the same hook adds `--step
<step>` to a `spindle run` call that lacks it (S9). It rewrites nothing
else: arbitrary commands are never wrapped.

### S6.3 Subagent stop guard

Where the harness has `subagent-stop-block`, the adapter's hook runs
`spindle check --agent-stop` (the existing stop-hook command, reading the
hook payload on stdin) with the stopping agent's identity. It maps the
agent to its step (the dispatch record of S2.1 holds the identity),
and blocks the stop with the reason when:

- the step's report file is missing or its front matter does not parse
  (S10); the reason quotes the report path and the template rule;
- a job or tagged process of the step is alive; the reason lists them and
  says `spindle stop --step <step>` or `spindle wait`.

It blocks at most twice per step (the harness's `stop_hook_active` flag, or
a counter in the step record), then allows the stop and writes a ledger
note, so a confused agent never loops. An agent with no known step, or no
run, is allowed. It writes only that counter and fails open.

### S6.4 Plans and briefs never teach the trap

`plan check` reports an error when a brief, the constraints block (S8.3) or
a template-like instruction in the plan tells agents to run raw `flock`,
`nohup`, a trailing `&`, a background shell, a watcher tool or a `sleep`
poll loop. The error names `spindle run` and `spindle wait`. Test strings
are exempt: command steps run them under the job supervisor.

### S6.5 Wake path

Nothing woke the controller while spindle jobs finished (gap 36): the
harness wakes a session only for its own events.

- `spindle wait` with no job argument (`[--timeout <minutes>]`) blocks
  until `spindle check`
  would exit 2 (a step is ready), a `human/*` step is emitted, or the run
  finishes; then it prints `run spindle next` and exits 0. On timeout
  (default 30 min) it exits 0 with `no change; run spindle next`. It takes
  no lock and polls run state every 5 s.
- The loop skill: on `WAIT`, start `spindle wait` (no job) as the
  controller's one harness background task, then end the turn. Its
  completion wakes the session (Claude Code notifies on background task
  completion). Start a new one only after the last one ended.
- Where the adapter declares `async-wake` through a hook, the adapter wires
  `spindle wait` there instead, and the skill's background task is skipped
  (`next` prints which one applies).

### S6.6 Loop skill

- After a hand-back, when the harness says the agent still waits on its own
  background work, stop the agent with the harness's stop tool, then run
  `spindle stop --step <step>` and the `done` line.
- `spindle done` refuses while the step's report is missing (S10) or its
  jobs live, on every harness.

## S7. Admission for agent dispatch and fair job admission

Main spec: §3.5. Closes follow-up (18); gaps 11, 27.

### S7.1 Agent admission

Admission today governs jobs only, so a run printed 9 writer steps at once
on a 4-core host, and the agents' commands then queued on one lock.

- Before `next` prints a ready writer step (implement, fix, resolver, plan
  fixer), the engine checks agent admission. A writer agent's footprint is
  the learned cost of the command families its steps ran (median peak
  memory and CPU of the run's code-check family, else the repo history,
  else one "unknown" unit that admits one writer alone until learned).
- The number of writer agents running at once is the largest number whose
  summed footprint fits the host's current headroom (the job admission
  rules of §3.5: memory floor, CPU pressure), at least 1, and at most the
  harness's concurrency capability. No user slot setting; an optional
  `[admission] max_writers` override exists for hosts the measurement
  misreads.
- Reviewer and controller steps are not limited: they run no heavy
  commands (roadmap rule 6).
- A held writer step is not ready. `next` lists it under `HELD` with the
  reason (`agent admission: 2 writers running, headroom fits 2`), and
  `status` shows it as a blocker. Invariant 1 holds: `next` prints `WAIT`
  only when no step is ready and nothing is held for a reason that a
  finishing step will clear.
- Order among held steps is the scheduling order of §3.3 (critical path,
  then plan order).

### S7.2 Fair job admission

- CPU pressure alone never queues a job for longer than `[admission]
  cpu_wait_minutes` (default 10): after that, a job whose learned memory
  fits above the floor starts. Memory pressure has no such bound, because
  it protects the host from the out-of-memory killer.
- The queue reason says whether the pressure comes from spindle jobs or
  from other processes (`cpu pressure 89% from non-spindle processes`). The
  `WAIT` line and `status` blockers show it.
- Queued jobs start oldest first within one host.

## S8. Plan format and size

Main spec: §4.1, §4.2. Closes follow-ups (7), (13)-(17); gaps 6-10, 21,
45-47, 49-52.

### S8.1 Size by change kind, not flat caps

User decision (gap 47): a file count is not a size. A rename touches many
files with tiny diffs; a new algorithm in two files can be large.

- Each leaf declares `kind`, a fact about the work, from a closed list:
  - `logic`: new or changed behaviour (the default when the key is
    missing).
  - `mechanical`: a change whose every hunk follows one stated rule
    (rename, move, signature propagation, generated code, formatting).
    The brief states the rule.
  - `tests`: only test files change.
  - `docs`: only `docs`-trait paths change.
- Leaf limits (plan mode), config keys under `[limits]`:
  - `logic` leaves: at most `max_logic_files` (default 5) declared files
    outside the `tests` class. Test files do not count.
  - `mechanical`, `tests`, `docs` leaves: no file limit.
  - Every leaf: `max_brief_lines` (default 150) counts only the leaf's own
    lines (S8.3); a code fence of more than `max_code_lines` (default 15)
    lines that is not a signature list is a warning the plan reviewer
    weighs, not an error.
  - `max_leaves` (default 40) counts unfinished leaves only.
- The quick-mode gate (§4.1: when a one-task plan goes to plan mode) keeps
  its own keys under `[quick]` (`max_files` 3, `max_brief_lines` 150). It is
  a threshold for skipping planning, not a leaf size cap.
- After implement, the diff check:
  - counts changed lines outside the `tests` class, minus pure renames and
    moves (`git diff -M`, 100% similarity);
  - for `mechanical`: the mean changed lines per file must stay under
    `mechanical_churn` (default 20); above it the work was not mechanical,
    and the task review receives the finding "declared mechanical, mean
    churn N" as an important finding to judge;
  - for `logic`: above `review_diff_lines` (default 300) the task review is
    told to review in depth (a review-depth hint, not a promotion). Diff
    size never promotes a task: the seams run raised the cap to 1000, then
    2000 lines, and each cap still split finished, good work. The task is
    promoted (§4.1) only when its review fails twice, it touches an
    ungrantable file (S11.4), or it reports BLOCKED for a design reason.
    `max_diff_lines` is removed (a config migration warning names
    `review_diff_lines`).
- Promotion keeps finished work: the split leaves inherit the written
  files by S8.2 ordering, not by moving code between files.

### S8.2 Ordering: `after`

- A task may declare `after = ["<task id>", ...]`: it starts only after
  each named task has committed. `after` names an order, not a symbol.
- Siblings may share a declared file when every pair that shares one is
  ordered (by `after` or by a produce/consume edge, directly or through a
  chain). File ownership stays exclusive at run time: the dispatch mutex of
  §3.3 still holds.
- `plan check` reports every unordered sharing pair at once, each with the
  fix: `add after = ["<earlier id>"] to task <later id>, or move the shared
  file to one task`.
- An `after` edge into a task's own subtree, or a cycle through `after`,
  is an error.
- A single-child parent is a warning ("a parent with one child adds no
  structure; use after").

### S8.3 Shared constraints

- The plan preamble may hold one `spindle-constraints` fenced block (plain
  markdown text). Spindle prepends it to every brief under `## Constraints`.
  It does not count against any leaf's `max_brief_lines`.
- `[commands] env` (a table of variables; repo or user file) is set for
  every command step (code checks, parent checks, gates). Test strings no
  longer repeat environment prefixes.
- A constraint block that tells agents to run raw `flock`, background
  shells or watchers is a `plan check` error (S6.4).

### S8.4 Grouped changes

A change that stays red until several leaves land (a cross-package
signature change):

- Prefer one `mechanical` leaf when the change follows one rule: it has no
  file limit.
- Otherwise the parent declares `commit = "together"`. Its children are
  implemented and reviewed as usual, but none commits alone: their code
  checks run build-only (the `[gates] build` command, scoped to the
  children's files), and the parent's `integration_test` runs once after
  the last child passes review. Then one commit holds every child's work.
  A failure of that test opens one fix round for the child that owns the
  failing file, else for every child.
- `commit = "together"` is allowed on parents of at most 7 leaves; a
  together-group counts as one leaf for scheduling.

### S8.5 Limits are discoverable

- `spindle plan` with no subcommand prints the plan format (task block keys, `after`,
  `kind`, constraints block, `commit = "together"`) and every limit with its
  effective value and config key.
- The writing-plans skill tells planners to run it first. The skill names no
  numbers.

### S8.6 `plan check` messages

Every problem names: the rule, the limit and its config key (when one
applies), the task ids, and the fix. `plan check` reports every problem in
one pass; it never stops at the first.

### S8.7 Plan adoption is atomic

- The engine adopts a changed plan only when the new text passes `plan
  check`. An invalid edit keeps the last valid plan in force; `next`
  prints `plan: edit not adopted: <first problem> (<n> more)` and no human
  step.
- An invalid edit that stays unchanged for `[planning] edit_grace_minutes`
  (default 5) while nothing else is ready or running emits `plan/fix-<n>`
  (S1.1).
- While a `task-<id>/replan` step runs, plan edits are held: drift is not
  logged and no plan review starts until the replan's `done`.

## S9. Step binding by identity

Main spec: §3.5, §5.2. Closes gaps 39, 40, 55.

Agents mistype step ids. The engine binds a command to its step without the
agent typing the id.

- `spindle run --step <ref>` resolves `<ref>` to a live step: an exact
  step id, a task id (`18.2`, `task-18.2`), or `<task>/<kind>`. A task has
  at most one live writer step, so a task reference resolves to it. A
  reference that matches no live step, or matches more than one, fails at
  once and lists the live steps.
- Without `--step`, `spindle run` binds to the caller's step when the
  harness adapter can name it (S5: the pre-tool hook on the shell tool knows
  the calling subagent and the step it was dispatched for, and rewrites the
  command to `spindle run --step <step> ...` where the harness supports
  input rewriting). Else, when exactly one writer step is live, it binds to
  that step. Else it fails and lists the live steps.
- Each writer brief ends with the exact run line to paste:
  `spindle run --step task-<id>/<kind> -- <command>`.
- A second `spindle run` with the same step and the same argv while the
  first is alive starts nothing: it prints the live job's id and exits 0.

## S10. Report contract

Main spec: §3.2, §5.2. Closes follow-up (9); gaps 2, 17, 18, 25, 34, 38,
41, 54.

- The report file is mandatory, and it overrides any harness or plugin rule
  that says to return findings in the hand-back. The dispatch prompt's last
  line says so: `Report: <path> (write this file before you hand back)`.
  Every template repeats it once.
- `spindle done <step>` takes the status from the report when the status
  argument is omitted. When both are given and differ, the report wins and
  the ledger records a note.
- A missing or unparsable report makes `done` refuse with the fix: resume
  the agent (or start it again when resume is unavailable) with the prompt
  `Write <report> as the template says; change no code.` That resume costs
  no fix round. `next` shows the step as `report missing` until then.
- Tokens: `done --tokens <n>` for a harness that reports one total;
  `--input-tokens/--output-tokens` otherwise. `spindle done <step>
  --amend-tokens ...` adds counts to an already done step (Claude Code
  delivers the counts after the hand-back). The `done` line printed by
  `next` shows the token flags of the active harness.
- Friction channel: writer and reviewer front matter may hold
  `friction = ["<one line>", ...]`: problems with spindle itself (a
  missing command, an unclear brief, a refused call). `done` writes each to
  the ledger as a `friction` event; `spindle ledger --friction` lists them,
  and finish appends them to the run summary.

## S11. Plan review and replan loop

Main spec: §3.2, §4.1, §4.3. Closes follow-ups (10)-(12); gaps 3-5, 20, 22,
23, 24, 31, 44, 48; fuzz W1-N3, W1-b.

### S11.1 Plan-review rounds

- `done plan-review fixed` is refused while the plan hash equals the hash
  the review ran on ("apply the fixes first").
- The reviewer runs `spindle plan check` on its proposed fix before it
  returns `fixed`; the template says so.
- When the round cap (§3.2: one re-review after `fixed`) is reached, the
  engine still runs `plan check` on the last fix, and `next` prints and the
  ledger and PR body record `plan review cap reached: fix of round <n> not
  re-reviewed by an agent`.

### S11.2 Scoped re-review

- A plan review has a scope: the whole plan (first review) or a set of
  task ids. After a replan or drift, the engine diffs the plan trees and
  reviews only the changed tasks plus the tasks that consume a symbol they
  produce or that are ordered after them ("affected tasks").
- Leaves outside the affected tasks keep dispatching while a scoped review
  runs. Affected leaves that have not started wait for it.
- Each scope has its own round cap; a replan does not reset other scopes.
- A replan that only splits one leaf into children with the same union of
  files, symbols and tests needs no agent review: `plan check` is its
  check, and the ledger records it.

### S11.3 Replan step

- `task-<id>/replan` (controller) gets a template, `replan`. It says: the
  uncommitted work stays in the tree; edit the plan to split or reshape the
  task within S8 limits; pass `--plan` only when the plan file moved; then
  run the `done` line. It also says what happens next (affected tasks are
  re-reviewed, S11.2).

### S11.4 File grants

A writer that needs a file outside its leaf (a test that breaks because a
type widened) asks for it instead of failing:

- Writer front matter: `needs_files = ["<path>", ...]` with the reason in
  `concerns`.
- The engine grants a file automatically when no unfinished leaf declares
  it and it is a `tests`-class file or sits in a directory that holds one of
  the leaf's declared files. A grant amends the plan (one engine commit in
  `commit` mode), logs a ruling, and re-issues the step with the file added.
  Any other request becomes `human/grant-<task>` (§4.7: a file outside the
  task needs the human).
- A writer's undeclared write (implement or fix round) goes through the
  same rule as if it were requested; only an ungrantable write promotes the
  task (§4.1). This closes W1-N3: a fixer's undeclared file is now checked.

### S11.5 Narrowed files stay owned

When a plan edit removes a file from a leaf that has pending changes to
that file, the leaf keeps the file in its commit set until it commits, and
the ledger records it. A file that no leaf owns and that has pending changes
blocks `finish` with `human/orphan-files` naming the files and the leaf
that last wrote each. This closes W1-b.

## S12. Job tags and tests

Main spec: §3.5. Closes gap 43.

Jobs export `SPINDLE_*` tags to every descendant; the sweep depends on it.
A repository whose own tests inspect process tags (spindle itself) must
scrub `SPINDLE_*` in its test setup. Spindle's `jobs` package tests do so in
`TestMain`. The implementer template mentions the rule for tests that spawn
and inspect processes.

## S13. Advisor and start rungs

Main spec: §4.5, §10.1. Closes gaps 35, 37, 53.

- The `advisor` capability declares a mechanism: `per-dispatch` (the
  dispatch can turn the advisor on), `ambient` (every agent always has it;
  observed on Claude Code), or absent.
- With `ambient`, the `advisor` rung is dropped from every ladder (it would
  repeat the base rung), and every writer template says when to call the
  advisor: before the first edit of a `logic` leaf with a risk tag, and when
  stuck after one failed attempt.
- `spindle start` and `spindle models` print one warning per risk tag
  whose effective start rung differs from what it was under the built-in
  capabilities, naming the capability that moved it.
- A step keeps the tier it was issued with until it has a dispatch record
  or a job (S2.1). A ready step with neither re-computes its tier on each
  `next` from the current config, so a config change takes effect without a
  command.

## S14. Machine form (user decision, 2026-12-13)

The engine is an explicit Harel statechart at the run level, with the item
lifecycle table (`graph.Apply`, `docs/diagrams/item-lifecycle.d2`) nested
in it (roadmap §6). A derived rule function over facts is not the target
design. So every engine behaviour in this addendum is specified here as
chart states, events, guards and actions, and is built as chart rows in or
after the statechart PR, never as new rules in `internal/graph/rules.go`.
Only the fuzz defect fixes (D1, D2, W1-N3, W1-b) change the current engine,
because each is a few lines and the fuzzer pins them (roadmap rule 9).

Run-level states (roadmap §6.2 stage 4) with the substates this addendum
adds:

| State | Substates added | Entry / exit actions |
|---|---|---|
| `planning` | `checking` → `fixing` (S1.1) → `reviewing` → `scheduled` | exit archives running plan steps (closes D2 by construction) |
| `syncing` (new, between `planning` and `executing`, and between `final` and `gates`) | `rebasing` → `resolving` (S1.2) | entry snapshots the branch ref; exit marks every stamp stale (§3.4) |
| `executing` | region `items` (the item table) ‖ region `plan` = `idle` / `reviewing(scope)` (S11.2) | – |
| `final`, `gates`, `finishing` | unchanged | `finishing` entry checks orphan files (S11.5) |

Scoped re-review needs the two orthogonal regions inside `executing`
(stage 7 of the statechart plan), because unaffected items keep running
while the plan region reviews. This addendum is that stage's evidence.

Item-table rows added (item lifecycle):

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `ready` | `admission-full` | writer step, no headroom (S7.1) | `held` | record reason |
| `held` | `admission-free` | headroom fits | `ready` | – |
| `ready` | `plan-scope-review` | item affected (S11.2) | `waiting-plan` | – |
| `waiting-plan` | `plan-review-pass` | – | `ready` | – |
| `running` | `files-requested` | grantable (S11.4) | `running` | amend plan, re-issue step |
| `running` | `files-requested` | not grantable | `waiting-human` | emit `human/grant-<task>` |
| `reviewed` | `group-member-passed` | parent `commit = "together"`, not last (S8.4) | `grouped` | – |
| `grouped` | `group-complete` | last member passed | `integrating` | emit parent integration test |
| `running` | `report-missing` | (S10) | `running` | emit resume with the report prompt; no fix round |

Run-level events, computed by comparing facts each pass (roadmap §6.1
event layer): `plan-edited(valid|invalid)`, `plan-check(ok|fail)`,
`plan-edit-stable`, `trunk-moved`, `rebase(clean|conflict)`, `resolved`,
`replan-started`, `replan-done` (plan edits are held while in
`executing.items.<task>.replanning`, S8.7), `chase(stopped)` on a target
that is not running (ignored: closes D1 by construction).

`next <step id>` (S2.1), `spindle wait` (S6), hooks (S5, S6), report
contract (S10), plan format and checks (S8) and job admission fairness
(S7.2) are outside the chart and can land before it.
