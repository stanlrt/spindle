# Spindle design addendum: dogfood designs

Status: draft 2, 2026-12-13 (after Opus review
`.spindle/notes/review-dogfood-spec.md`). Amends
`docs/specs/2026-12-13-spindle-design.md` ("the main spec"). It uses the
vocabulary of the seams amendment to the main spec (tiers and roles, traits,
harness registry, `check-shell`, `run --exclusive`), because the seams PR
merges before any code from this addendum. After both land, each section
folds into the main spec section it names.

Inputs: `.spindle/notes/progress.md` follow-ups (1)-(22) and handoff items
7-10; `.spindle/notes/seams-dogfood-gaps.md` (gaps from the first run of a
plan with spindle); `.spindle/notes/fix-pr-dogfood-gaps.md`;
`.spindle/notes/triage-fuzz-finds.md`. The item-by-item disposition is
`.spindle/notes/disposition-dogfood.md`. Harness facts:
`.spindle/notes/harness-facts-2026-12-13.md`.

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

Principle 1 of the main spec (no mechanical choice in skill text) and
principle 5 (never idle while work is ready) decide every trade-off here.

### S0. Small CLI surface (user decision, 2026-12-13)

Every command is surface a model can misuse. Misuse is prevented first by
idempotent output, hooks that deny, exact lines printed for the agent to
paste, and the shape of the output; a new command comes last. This
addendum adds two public commands: `spindle wait` (S6.1) and `spindle
verify` (S3, for CI). Everything else is a flag or an argument of an
existing command, a hook mode the adapter calls, or an engine-internal
subcommand that is not in the usage text and that agents never type.

### S0.1 Machine form (user decision, 2026-12-13)

The engine is an explicit Harel statechart at the run level, with the item
lifecycle table nested in it (roadmap §6). A derived rule function over
facts is not the target design. Every engine behaviour in this addendum is
specified as chart states, events, guards and actions in S14, and is built
as chart rows in or after the statechart PR, never as new rules in
`internal/graph/rules.go`. Only the fuzz defect fixes (D1, D2, W1-N3,
W1-b) change the current engine first, because each is a few lines and the
fuzzer pins them (roadmap rule 9).

### S0.2 Observed, not restated (seams session, 2026-12-13)

Every relay of a fact spindle holds or can derive is a place to get it
wrong (seams gaps 1, 2, 3, 13, 17, 18, 25, 31, 33, 34, 39, 41, 48, 54, 55,
60). So the controller makes judgments only: rule on declined items, answer
or relay the human, decide a chase. Every mechanical fact flows from
artefacts and harness events, and chart transitions fire on them:

| Fact | Observed from | Replaces |
|---|---|---|
| a writer or reviewer step finished, its status, concerns, findings | its report file appearing with valid front matter (the engine checks report paths of running agent steps each pass and in the read-only evaluation of `check` and `wait`) | `done <step> <status>`; status mismatches |
| agent id, tokens | the subagent-stop hook payload and the agent transcript's usage records, written by the hook to a per-step fact file; hookless: optional `done --tokens` | typed agent ids and token counts |
| a plan review's or plan fixer's fix | `plan.proposed.md` in the step dir with its base hash | hand-sequenced `done ... fixed` |
| which step a shell command belongs to | the subagent-start hook maps the agent id to the step id from the dispatch prompt's first line (a per-run map file); `check-shell` reads it (UNVERIFIED: whether Claude Code's subagent-start payload carries the transcript path; fallback: the exact run line in the brief) | typed `--step` ids |
| an agent was dispatched | the first fact above, or the subagent-start hook | (no command) |

`spindle done` remains for judgments and for harnesses without the hooks:
controller steps, human answers, chase decisions, and an explicit record
when no report can appear. A `done` that restates an observed fact is
accepted only when it matches and is otherwise refused with the observed
value. In the statechart, observed artefacts are events of the roadmap §6.1
fact-comparison layer; this is chart work (S14), except the parts S14 lists
as outside.

## S1. Automatic plan fix and rebase

Main spec: §3.1, §3.3, §4.2. Closes follow-up (6).

### S1.1 Plan fix

- `spindle start` still refuses a plan that does not parse or whose
  `spindle-run` block is missing or invalid: without a type and slug there
  is no branch name. It prints every problem.
- The quick gate (§4.1) runs before `start`, at `spindle new --quick` and in
  the build path of the brainstorming skill, and routes an oversize task to
  writing-plans. Inside a run, only plan-mode rules emit `plan/fix`.
- A plan that parses but breaks a `plan check` rule (limits, ordering,
  ownership, size check) starts: the run enters `planning.fixing` (S14) and
  emits `plan/fix-1`, an agent step. This is the one path for every
  oversize or invalid leaf before review; the size check no longer emits
  `task-<id>/replan` before any work exists.
- Role `plan_fixer`, default tier `mid`, template `plan-fixer`. The brief
  holds the exact `plan check` output (every problem with its rule, limit
  key and fix, S8.6) and the plan path.
- The fixer writes the full fixed plan to `<step dir>/plan.proposed.md`
  and runs `spindle plan check` on it until it prints `ok`, or until it
  finds a problem it cannot fix without a design choice. It reports `fixed`
  or `needs-human` with the choice as a question draft. The engine adopts
  the proposed plan on `done fixed` after its own `plan check`; nobody
  edits the live plan by hand.
- A proposed plan that still fails emits `plan/fix-<n+1>`. After
  `[planning] plan_fix_rounds` (default 3) rounds, or on `needs-human`, the
  engine emits `human/plan-fix` with the remaining problems. Its answer
  emits `plan/fix-<n+1>` with the answer in the brief; the round cap does
  not apply to that round. §4.3 changes accordingly: reviewers and fixers
  write proposed plans; the controller applies no plan fix by hand, and
  S8.7 drift covers human edits only.
- The plan review runs only on a plan that passes `plan check` (which
  includes the size check).

### S1.2 Trunk sync

The engine keeps the branch on the trunk without asking.

- Trigger: at `spindle start`, and once before the final checks, the
  engine compares the merge base of the branch with the trunk head (the
  protected branch of §4.4; its remote-tracking ref after `git fetch` when a
  remote exists). After that, only a forge report "out of date" (§8)
  triggers it. This bound keeps a busy trunk from re-running strong-tier
  final reviews in a loop.
- The run enters `syncing` (S14) and emits `sync`, a command step that runs
  the engine-internal `spindle internal sync`. `sync` is ready only when no
  other step runs and the tree is clean. A tree that stays dirty emits
  `human/sync-dirty` naming the paths.
- Method, `[integration] sync` (asked at `spindle init` with the
  integration flow and merge policy; init proposes a default from the
  forge's repo settings, for example "squash only" or "linear history
  required"; the answer goes to the user file, and a repo file overrides
  it per repo or team):
  - `"rebase-then-merge"` (default): rebase while the branch has never been
    pushed; once it has been pushed, merge the trunk into the branch. No
    force-push of a shared branch, and review anchors survive.
  - `"rebase"`: always rebase; a pushed branch is updated with
    `--force-with-lease`, only on the run's own branch.
  - `"merge"`: always merge the trunk.
- Conflict check (user report: the legacy flow found PR conflicts only
  after waiting for CI): before every push, and on every CI poll while a
  change request is open, the engine fetches the trunk and runs `git
  merge-tree --write-tree <trunk head> <branch head>` (no checkout, no
  index). A conflict emits `sync` at once and stops waiting on CI for that
  head; it never waits for CI to finish first. Where the forge reports a
  mergeable state (the forge adapter), that state is read on the same poll
  and a "conflicting" state triggers the same step.
- The sync runs in the run worktree (no writer runs during `syncing`), so
  every command finds the run.
- On a conflict, the engine emits `sync/resolve-<n>`, an agent step (role
  `resolver`, default tier `mid`, template `resolver`). The resolver keeps
  both sides' intent and reports `resolved`, or `needs-human` only for a
  genuine choice (both sides change the same behaviour incompatibly), with
  a question draft. After `resolved` the sync continues; a later conflict
  emits the next round.
- Staleness after a sync: a review result stays current when the branch's
  own changes are unchanged (same `git patch-id` set) and the trunk delta
  touches no file the review covered or cited. Gate results never carry
  over: gates run again on the new tree (cheap next to strong-tier reviews,
  and `verify` needs a pass on the exact tree).
- The start sync runs before the plan review, so the plan is reviewed
  against the current trunk.
- A tree that is dirty at two consecutive passes with nothing running emits
  `human/sync-dirty`. The resolver runs any build through `spindle run`,
  which keeps job admission.

## S2. Step output the controller cannot lose

Main spec: §3.1, §3.3. Closes follow-ups (8), (8b), (20), (21); gaps 1, 13,
14, 26, 32, 33.

### S2.1 Reprint by argument

- `spindle next <step id>...` reprints the block of each named step. For a
  running step the block starts with `RUNNING since <time>: do not dispatch
  again unless the agent is lost`. For a ready step it prints only `ready,
  not dispatched: run spindle next`, with no dispatch fields, so it never
  causes a second dispatch. Done and archived steps print their record and
  paths. It issues nothing, takes no engine lock and writes nothing; it
  reads state files that every writer replaces atomically (write a copy,
  then rename).
  `next` with no argument behaves as today: a step is running from the
  pass that prints it.
- `next` ends with one line that lists every step id it printed
  (`printed: task-3/implement task-4/review`), and each running line names
  its step id, so a truncated view still shows which ids to reprint.
- `check-shell` (S6.2) denies piping or truncating `spindle next` or
  `spindle status` output (`| head`, `| tail`, `| cut`, `| grep`), with the
  message `spindle output is short; run it whole`.

### S2.2 Block content

- Key fields first, in this order: step id, kind, role, tier and model,
  effort, the exact dispatch prompt (line 1 the step id, last line the
  `Report:` line of S10), brief, report, the exact `done` line. The
  controller passes the prompt verbatim. The rest follows.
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

`spindle check` prints only the ready step ids and one line: `run spindle
next`. It prints no brief, report or `done` line, so a controller that
reads only the hook text cannot dispatch from it.

## S3. Repository enforcement

Main spec: §3.1, §8.1, §9. Closes handoff item 7. Process evidence, not a
tamper-proof control.

- `spindle init --enforce` writes the committed project settings of each
  wired harness that enable spindle and disable the legacy plugins (on
  Claude Code: the project `settings.json` `enabledPlugins` entries), and
  `[spindle] min_version` in the committed repo file. It shows every change
  first.
- Session check: the session-start hook runs `spindle doctor --session`, a
  quiet mode of the existing doctor. It prints one warning line, and never
  blocks, when spindle is older than `min_version` or a legacy plugin is
  active for the session (the hook script itself warns when spindle is
  missing on PATH). Otherwise it prints nothing.
- Trailers: every engine commit carries `Spindle-Run: <run id>` and
  `Spindle-Step: <step id>`, after the `[commit] trailers`. The plan commit
  at start carries `Spindle-Step: start`.
- Evidence (artifacts `commit` mode only): before every push, the engine
  commits `<change dir>/evidence.json` as the last commit: the run id, the
  covered tree (the tree of the evidence commit's parent), and the passing
  task reviews, final reviews and gates with their stamps. The head-SHA pin
  of §8.1 and the CI watch compare trees with `evidence.json` removed, so
  the evidence commit restarts no gate. §3.4 gains the same exemption: a
  tree that differs from a stamped tree only in the evidence file counts as
  that tree for staleness, finishing and `verify`, and writing the evidence
  never triggers a pass. A later fix and push writes a new evidence commit.
  The evidence commit carries `Spindle-Step: evidence`. Quick mode, which
  has no change dir, writes `.spindle-evidence/<run id>.json` (committed).
  Per-task commits are engine commits, so they carry the trailers.
- `spindle verify [--base <ref>]` (for CI). The default base is the parent
  of the first commit whose `Spindle-Run` equals the run id in HEAD's
  evidence file (in `local` mode, the merge base with the trunk). It checks
  `git rev-list --first-parent <base>..HEAD`, so trunk commits brought in
  by a merge sync are not checked: each carries both trailers (a human
  commit carries `Spindle-Step: human` and counts as a violation unless
  `[spindle] allow_human_commits = true`); the last commit is an evidence
  commit that changes only `evidence.json`; its covered tree equals its
  parent's tree; every configured gate has a pass stamped for that tree.
  It prints every violation and exits non-zero on any. In `local` mode it
  checks trailers only.
- CI wiring (a workflow step that runs `spindle verify`) is offered by
  `spindle init --enforce` once the forge adapter can write it (forges PR).

## S4. Harness todo mirror

Main spec: §10.1 (todo tracking is engine-owned). Closes handoff item 9
(user revision: no hook; a neutral list plus one payload per harness).

- Core computes a neutral item list from run state: one item per top-level
  task, plus the phase items `plan review`, `final checks`, `gates` and
  `finish` (only those the run has). Each item has an id, a title and a
  state: `pending`, `in_progress` or `done`. A task is `in_progress` while
  any of its steps runs.
- `next` and `done` append one `todo:` line only when the list changed
  since the last printed one (the hash is kept in run state). The line
  holds the exact payload of the active harness's todo tool, built by its
  adapter, so the controller copies it into one tool call. No line when the
  adapter declares no todo tool.
- The todo list is display only. The loop skill says: never read it to
  decide anything; `next` decides.
- Each adapter pins its payload schema with a fixture captured from the
  harness in its smoke test.

| Harness | Tool | Payload | Status |
|---|---|---|---|
| Claude Code | `TodoWrite` | `{"todos": [{"content", "status": "pending" \| "in_progress" \| "completed", "activeForm"}]}` | tool present in 2.1.346; field list UNVERIFIED until the smoke test. The `TaskCreate`/`TaskUpdate` tools need harness-assigned ids, so the adapter does not target them. Which set is enabled (`CLAUDE_CODE_ENABLE_TASKS`, `CLAUDE_CODE_ENABLE_TODO_TOOLS`) is UNVERIFIED; until the smoke test settles it, the adapter emits the `TodoWrite` payload and the skill says to skip the line when that tool is absent |
| Codex | `update_plan` | `{"plan": [{"step", "status": "pending" \| "in_progress" \| "completed"}]}` (unknown fields rejected) | verified in source |
| OpenCode | `todowrite` | `{"todos": [{"content", "status"}]}` | verified in source; adapter after ready |
| agy, Cursor, Copilot CLI | none documented | no line | UNVERIFIED |

## S5. Hook capabilities per harness

Main spec: §10.1, §10.2. Closes handoff item 10.

Every guarantee below has an engine-level form that holds on every harness
(deadlines, chases, alerts and `done` refusals). A hook only makes it
immediate. Each harness adapter declares a `hooks` capability: the set of
hook features it wires. `spindle doctor` lists each guarantee as
`enforced` or `degraded`, with the fallback in use.

| Feature | Guarantee it enforces | Fallback without it |
|---|---|---|
| `stop-block` | invariant 5: no idle turn end while a step is ready | invariant 1 and skill text; wake wait (S6.5) |
| `pre-tool-deny` on the question tool | invariant 7 (`check-ask`) | stop hook plus skill text |
| `pre-tool-deny` on the shell tool | `check-shell`: raw `flock`, background and watcher calls, long foreground commands, truncated spindle output (S6.2, S2.1) | implementer contract; `done` refusal on tagged processes and missing reports |
| `pre-tool-agent-id` (the pre-tool payload names the calling subagent) | S6.2 applies to subagents only, so the controller keeps its wake wait | S6.2 applies to every caller except `spindle wait` |
| `subagent-stop-block` with the agent's transcript path | S6.3: an agent cannot hand back with a missing report or live step jobs | `done` refusal, then the `report/<step>` step (S10) |
| `context-inject` (session start, prompt submit) | session check (S3), return digest (§3.9) | `spindle status` on request |
| `async-wake` (a hook can wake an idle session) | S6.5 wake path without a background task | the controller runs `spindle wait` as one bounded background task |

Known facts (2026-12-13). UNVERIFIED items settle in each adapter's smoke
test; until then `doctor` reports the guarantee as `degraded`.

| Harness | stop-block | pre-tool-deny | agent-id | subagent-stop-block | context-inject | async-wake |
|---|---|---|---|---|---|---|
| Claude Code | yes | yes (`Bash` matcher also covers Monitor) | yes (`agent_id`) | yes, with `agent_transcript_path`; for background subagents UNVERIFIED | yes | `asyncRewake` UNVERIFIED in detail; background task completion notifies (observed) |
| Codex | yes (continue with reason) | yes (no `ask`) | UNVERIFIED in pre-tool | yes (transcript path verified; background subagents UNVERIFIED) | yes | UNVERIFIED |
| agy | yes (`continue`) | yes | yes (`rootConversationId`) | no event | session start only | UNVERIFIED |
| Cursor (Grok Build docs) | no (follow-up message only) | yes | no | no | session start, post-tool | UNVERIFIED |
| Copilot CLI | yes (`agentStop`) | yes | yes (`agentId`) | yes (transcript path UNVERIFIED) | session start, subagent start | UNVERIFIED |
| OpenCode | UNVERIFIED | yes (throw) | UNVERIFIED | UNVERIFIED | yes (V2 synthetic message) | UNVERIFIED |

Core names no harness: each adapter registers its payload decoder and
output encoder for every hook feature it declares (the seams harness
registry). This work builds the Claude Code adapter's features; the other
adapters build theirs in their PRs.

## S6. No agent work outlives its step

Main spec: §3.5, §5.2. Closes follow-up (22); gaps 16, 28, 29, 30, 36, 42.

Root cause (gap 29): a long command in the agent's shell moves to a harness
background task at the tool timeout; the agent polls it with a watcher; the
watcher outlives the hand-back; spindle sees none of it. Each link is
removed below.

### S6.1 `spindle wait`

`spindle wait <job>... [--timeout <duration>]` (a Go duration such as
`100s` or `30m`, in both modes) blocks until every named job
ends, then exits with the first non-zero exit code among them (0 when all
passed) and prints each job's exit and log path. On timeout it exits 124
and prints `still running; run spindle wait again`. The default timeout is
the adapter's foreground bound minus 20 s (100 s with the default bound). Claude Code moves a foreground
command to the background at its timeout (seen at 180 s even with a 600 s
tool timeout, gap 42), so its bound is min(`BASH_DEFAULT_TIMEOUT_MS` when
set, 120 s) and the default is 100 s. Templates tell agents to start long
commands with `spindle run` and wait with `spindle wait`, again on 124;
never with a watcher, a `sleep` loop or a background shell. With no job,
`spindle wait` is the wake wait of S6.5.

### S6.2 Shell guard

While a run is active, the adapter's pre-tool hook on the shell tool runs
`spindle check-shell` (seams) with the full tool input. Besides raw
`flock`, it denies, with the replacement in the message
(`spindle run --step <step> -- <cmd>`, then `spindle wait <job>`):

- inside a subagent: a shell call with the harness's background flag set
  (Claude Code `run_in_background: true`), and the harness's watcher tool
  (Claude Code `Monitor`, which the `Bash` matcher covers);
- for any caller: a foreground command outside `spindle run` whose command
  family (§3.5) has a learned median wall time above the adapter's
  foreground bound (the job history already holds it);
- for any caller: `spindle next` or `spindle status` piped into a filter
  (S2.1).

The controller is allowed background calls (it owns the one wake wait,
S6.5). On a harness without `pre-tool-agent-id`, the background rule
applies to every caller except `spindle wait`. `check-shell` rewrites
nothing.

### S6.3 Subagent stop guard

Where the harness has `subagent-stop-block`, the adapter's hook runs
`spindle check --agent-stop` (the existing stop-hook command in a hook
mode; it reads the payload on stdin). It reads the step id from the first
line of the agent's first prompt in `agent_transcript_path` (the dispatch
prompt's line 1 is the step id, S2.2), and blocks the stop with the reason when:

- the step's report file is missing or its front matter does not parse
  (S10); the reason quotes the report path and the template rule;
- a job or tagged process of the step is alive; the reason lists them and
  says `spindle stop --step <step>` or `spindle wait`;
- the payload lists live background tasks of the agent (where the harness
  reports them; Claude Code SubagentStop: UNVERIFIED).

It blocks at most twice per step, counted in its own file
`.spindle/runs/<run>/stop-guard/<step>` (no engine lock), then allows the
stop and writes a ledger note at the next pass, so a confused agent never
loops. An agent with no step, or no run, is allowed; a subagent transcript with
no step id while agent steps run writes a ledger note at the next pass. It
fails open.

### S6.4 Plans and briefs never teach the trap

`plan check` reports an error when a brief or the constraints block (S8.3)
tells agents to run raw `flock`, `nohup`, a trailing `&`, a background
shell, a watcher tool or a `sleep` poll loop. The error names `spindle run`
and `spindle wait`. Test strings are exempt: command steps run them under
the job supervisor.

### S6.5 Wake path

Nothing woke the controller while spindle jobs finished (gap 36): the
harness wakes a session only for its own events.

- `spindle wait` with no job (`[--timeout <duration>]`) records the set of
  ready step ids, `human/*` step ids and the ledger length at start, and
  blocks until that set changes or the run finishes; then it prints `run
  spindle next` and exits 0. On timeout (default 30 min) it exits 0 with
  `no change; run spindle next`. It takes no lock and polls every 5 s with
  the same read-only evaluation as `spindle check`, which reads the job
  table, so a job end shows without an engine pass.
- Primary, where the adapter declares `async-wake`: the harness, not the
  agent, starts the wait. On Claude Code the Stop hook is also registered
  in the async rewake mode: when `spindle check` finds nothing ready but
  work in flight, the async part runs `spindle wait` and exits 2 on a
  change, which wakes the idle session with `run spindle next`. The agent
  never starts a wait. (Documented: an async hook that exits 2 wakes an
  idle session; exact payload and timing UNVERIFIED until the smoke test.)
- Fallback, without `async-wake`: the loop skill says, on `WAIT`, start
  `spindle wait` as the controller's one harness background task, then end
  the turn. Its completion wakes the session (Claude Code notifies on
  background task completion). Start a new one only after the last one
  ended.
- `next`'s `WAIT` line says which applies (`the harness wakes you` or
  `start spindle wait in the background`).
- Core knows only the `async-wake` capability and `spindle wait`. Each
  adapter wires its own mechanism (all UNVERIFIED in detail until the
  adapter's smoke test):

| Harness | Wake mechanism (researched 2026-12-13) |
|---|---|
| Claude Code | Stop hook with `"asyncRewake": true`: runs in the background, exit 2 wakes the idle session and its stderr arrives as a system reminder (documented). The hook `timeout` still applies (default 600 s), so the hook runs `spindle wait --timeout <hook timeout − 30 s>` and the next Stop re-arms it |
| Copilot CLI | `notification` hook on `agent_idle`: runs a bounded `spindle wait`, then returns `additionalContext`, which "can trigger further agent processing if the session is idle" (documented; `timeoutSec` default 30, raised by the adapter). Fallback: `agentStop` `block` (max 8 in a row) |
| OpenCode | V2 server `POST /api/session/{id}/synthetic` "starts the agent" (documented); the adapter's plugin runs `spindle wait` on `session.idle` and posts it. V1: `client.session.prompt` from the plugin (waking an idle session UNVERIFIED) |
| Codex | no async wake (an async hook "doesn't start a new turn"). A blocking Stop hook (`decision: block`) runs `spindle wait` up to its raised `timeout` (default 600 s), then continues the turn with `run spindle next` |
| agy | no async wake. A blocking Stop hook (`decision: continue`, guarded by `continuationActive`) runs `spindle wait` up to its raised timeout (default 30 s) |
| Cursor (Grok Build) | no async wake. A blocking stop hook returns `followup_message` after a bounded `spindle wait`; at most `loop_limit` (default 5) follow-ups per script |
| any other | the fallback above; with no background shells, a foreground `spindle wait` loop under the shell's time bound |

### S6.6 Loop skill

- After a hand-back, when the harness says the agent still waits on its own
  background work, stop the agent with the harness's stop tool, then run
  `spindle stop --step <step>` and the `done` line.

## S7. Admission for agent dispatch and fair job admission

Main spec: §3.5. Closes follow-up (18); gaps 11, 27.

### S7.1 Writer admission

- Writer steps (implement, fix) are admitted before `next` prints them.
  Plan fixer, resolver, reviewer and controller steps run no heavy
  commands (roadmap rule 6) and are not admitted.
- Writers allowed at once = clamp(floor((MemAvailable − admission floor +
  memory reserved by running writers' jobs) / footprint), 1, harness
  concurrency capability; a new §10.1 row, fallback: no cap besides
  memory). Footprint = median peak memory of this run's
  code-check command family, else the repo history for it, else unknown,
  which admits one writer until learned. CPU pressure above
  `[machine] max_cpu_pressure` admits no new writer while a writer runs.
- `[machine] max_writers` (user file only) overrides the computed number
  for a host the measurement misreads. No slot setting is needed.
- A held writer step is not ready. `next` lists it under `HELD` with the
  reason (`writer admission: 2 running, memory fits 2`), and `status` shows
  it as a blocker. `next` prints `WAIT` when no step is ready and every
  held or waiting step names a running step or job that will clear it;
  invariant 1 holds.
- Held steps are admitted in scheduling order (§3.3: critical path, then
  plan order).

### S7.2 Fair job admission

- CPU pressure alone never queues a job longer than `[machine]
  cpu_wait_minutes` (default 10): after that, a job whose learned memory
  fits above the floor starts. Memory pressure has no such bound; it
  protects the host from the out-of-memory killer.
- The queue reason says whether the pressure comes from spindle jobs or
  from other processes (`cpu pressure 89% from non-spindle processes`). The
  `WAIT` line and `status` blockers show it.
- Queued jobs start oldest first within one host.
- `cpu_wait_minutes` fires before the queue chase cap (§3.5); the chase
  still covers memory-bound waits.

## S8. Plan format and size

Main spec: §4.1, §4.2. Closes follow-ups (7), (13)-(17); gaps 6-10, 21
(partly: no estimate before implement), 45-47, 49-52.

### S8.1 Size by change kind, not flat caps

User decision (gap 47): a file count is not a size.

- A `tests` trait joins the closed trait list (seams §3.7: `docs`,
  `schema`, now `tests`). A class named `tests` carries it unless its
  table sets `traits`.
- Each leaf may declare `kind = "logic"` (the default) or `kind =
  "mechanical"`: every hunk follows one stated rule (rename, move,
  signature propagation, generated code, formatting); the brief states the
  rule. The engine derives two more kinds from the traits of the declared
  files: all `tests`-trait files is `tests`, all `docs`-trait files is
  `docs`. A planner never declares them. `spindle init` proposes test globs
  for the `tests` class per stack (the built-in class has none). Test
  files do not count toward `max_modules`.
- Leaf limits in plan mode, under `[thresholds]`:
  - `logic` leaves: at most `max_logic_files` (default 5) declared files
    without the `tests` trait, and at most `max_modules` (default 1) module
    roots.
  - `mechanical`, `tests` and `docs` leaves: no file and no module limit.
  - Every leaf: `max_brief_lines` (default 150) counts only the leaf's own
    lines (not the constraints block, S8.3); a code fence longer than
    `max_code_lines` (default 15) lines that is not a signature list is a
    warning the plan reviewer weighs.
  - `max_leaves` (default 40) counts unfinished leaves. Standalone `plan
    check` counts every leaf; inside a run it reads the run's committed
    leaves.
- The quick-mode gate (§4.1: when a one-task plan goes to plan mode) keeps
  its own keys, `[thresholds] quick_max_files` (default 3) and
  `quick_max_brief_lines` (default 150). It is a threshold for skipping
  planning, not a leaf cap. `max_files` migrates to `quick_max_files` with
  one deprecation warning (seams config migration rule).
- After implement, the diff check:
  - counts changed lines outside `tests`-trait files, minus pure renames
    and moves (`git diff -M`, 100% similarity);
  - `mechanical`: a mean above `mechanical_churn` (default 20) changed
    lines per file means the work was not mechanical; the task review gets
    "declared mechanical, mean churn N" as an important finding to judge;
  - `logic`: above `review_diff_lines` (default 300) the task review is
    told to review in depth. Diff size never promotes a task: the seams run
    raised the cap to 1000, then 2000 lines, and each cap still split
    finished, good work. `max_diff_lines` is removed; its migration warning
    names `review_diff_lines`.
- A task is promoted (§4.1) only when its review fails twice, it reports
  BLOCKED for a design reason, or a human answers a `human/grant` step
  with "replan" (S11.4).

### S8.2 Ordering: `after`

- A task may declare `after = ["<task id>", ...]`: it starts only after
  each named task has committed (for a parent: every leaf under it).
  `after` is an order, not a symbol.
- Siblings may share a declared file when every pair that shares one is
  ordered (by `after` or a produce/consume edge, directly or through a
  chain). File ownership stays exclusive at run time: the dispatch mutex of
  §3.3 still holds.
- `plan check` reports every unordered sharing pair at once, each with the
  fix: `add after = ["<earlier id>"] to task <later id>, or move the shared
  file to one task`.
- An `after` edge into the task's own subtree, or a cycle through `after`
  and symbol edges, is an error.
- A single-child parent is a warning ("a parent with one child adds no
  structure; use after").

### S8.3 Shared constraints and command environment

- The plan preamble may hold one `spindle-constraints` fenced block (plain
  markdown, at most `max_constraint_lines`, default 40). Spindle prepends it
  to every writer and reviewer brief under `## Constraints`. It does not
  count against any leaf's `max_brief_lines`.
- `[commands] env` (a table; repo or user file) is set for every command
  step and every `spindle run` job of the run. Test strings and briefs no
  longer repeat environment prefixes.

### S8.4 Breaking changes stay green (decided 2026-12-13)

Symbol edges keep additive changes green: a consumer starts after its
producer commits. A task that changes or removes a symbol others use
breaks them in its own commit, whatever the order. Example: `Load(path)`
becomes `Load(path, opts)` with ten callers in five packages.

- One rule (a rename, passing a default everywhere): one `mechanical`
  leaf, with no file or module limit.
- Otherwise expand/contract: task A adds `LoadWithOptions` and keeps
  `Load` calling it; tasks B, C, D move callers (each consumes the new
  symbol); task E removes `Load` (`after = [B, C, D]`). Every commit is
  green. writing-plans teaches the pattern.
- Enforcement without a parser (core stays stack-agnostic):
  1. A task that changes an existing symbol declares it:
     `changes = ["config.Load"]` (a new task key, §4.2 and S8.5). Rule:
     every unfinished task that consumes a changed symbol is ordered
     before the changer (an `after` or symbol chain). The pattern meets
     the rule by construction: B, C, D consume the new symbol, and remover
     E is after them.
  2. The plan reviewer greps the references of every changed symbol and
     reports undeclared callers and breaking changes without the pattern.
  3. A task with `changes` runs the repo-wide build or typecheck gate
     (unscoped) as its code check, so a missed caller in another package
     fails that task, not another leaf. Its fix cannot write the callers'
     files, so it becomes a grant request (S11.4).
- Together-groups (children committed as one) are dropped: in the shared
  tree they only move the red window. A per-language references pack may
  automate step 1 later (main spec §13, packs).

### S8.5 Limits are discoverable

- `spindle plan` with no subcommand prints the plan format (task block
  keys, `after`, `kind`, the constraints block) and every limit with its
  effective value and config key.
- The writing-plans skill tells planners to run it first. The skill names no
  numbers.

### S8.6 `plan check` messages

Every problem names the rule, the limit and its config key (when one
applies), the task ids, and the fix. `plan check` reports every problem in
one pass.

### S8.7 Plan adoption

- The engine adopts a changed plan only when the new text passes `plan
  check`. An invalid edit keeps the last valid plan in force; `next`
  prints `plan: edit not adopted: <first problem> (<n> more)`.
- While a plan-editing step runs (`task-<id>/replan`, `plan/fix-<n>`, a
  plan review between its report and its `done`), plan edits are not
  adopted at all: drift is not logged and no plan review starts until that
  step's `done`, which adopts once.
- An invalid edit with no plan-editing step running: when nothing else is
  ready or running, the engine emits `plan/fix-<n>` at once (S1.1); while
  other work runs, the last valid plan stays in force and `next` keeps the
  `plan:` line. No timer, no `human/stuck`.

## S9. Step ids agents never compose

Main spec: §3.5, §5.2. Closes gaps 39, 40, 55.

- Each writer brief ends with the exact run line to paste: `spindle run
  --step task-<id>/<kind> -- <command>`. Templates say to copy it.
- `spindle run --step <id>` refuses at once an id that names no running
  step, and lists the running steps. A job never runs under an unknown
  step.
- A second `spindle run` with the same step, the same argv and the same
  tree SHA while the first is alive starts nothing: it prints the live
  job's id and exits 0.
- No hook rewrites commands (the step of a pre-tool call cannot be mapped
  on Claude Code at dispatch time; UNVERIFIED elsewhere).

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
- A missing or unparsable report makes `done` refuse and records the
  refusal. The next pass emits `report/<step>`, a ready control step whose
  block holds the resume prompt (`Write <report> as the template says;
  change no code.`) and whose statuses are `resumed` (the agent was resumed)
  and `restarted` (resume was unavailable; a fresh agent writes the report
  from the tree). It costs no fix round and repeats at most twice, then
  emits `human/report-<step>`. Invariants 1 and 5 hold after a refused
  `done`; a turn lost before `done` still waits for the agent deadline.
- Tokens: `done --tokens <n>` for a harness that reports one total;
  `--input-tokens/--output-tokens` otherwise. `done <step> --amend-tokens`
  adds counts to a done step (Claude Code delivers the counts after the
  hand-back). The `done` line printed by `next` shows the token flags of
  the active harness.
- Friction channel: writer and reviewer front matter may hold
  `friction = ["<one line>", ...]`: problems with spindle itself. `done`
  writes each to the ledger as a `friction` event; `spindle ledger
  --friction` lists them, and finish appends them to the run summary.

## S11. Plan review and replan loop

Main spec: §3.2, §4.1, §4.3, §4.7. Closes follow-ups (10)-(12); gaps 3-5,
20, 22, 23, 24, 31, 44, 48; fuzz W1-N3, W1-b.

### S11.1 Plan-review rounds

- A plan reviewer that returns `fixed` writes the full proposed plan to
  `<step dir>/plan.proposed.md` and runs `spindle plan check` on it first;
  the template says so. The engine adopts it on `done fixed` after its own
  `plan check`. The controller never edits the plan for a review, so a
  `fixed` with no change cannot happen (gaps 3, 31).
- When the round cap (§3.2: one re-review after `fixed`) is reached, the
  engine still runs `plan check` on the last fix, and `next`, the ledger
  and the PR body record `plan review cap reached: fix of round <n> not
  re-reviewed by an agent`.

### S11.2 Scoped re-review

- A plan review has a scope: the whole plan (first review) or a set of
  task ids. After a replan or drift, the engine diffs the plan trees and
  reviews the changed tasks plus their direct consumers and direct `after`
  successors ("affected tasks").
- At most one plan review runs at a time; scopes that wait merge.
- Leaves outside the affected tasks keep dispatching while a scoped review
  runs; affected leaves that have not started wait for it. This needs the
  orthogonal `plan` region of S14.
- Each scope has its own round cap; a replan does not reset other scopes.
- A replan that only splits one leaf into children with the same union of
  declared files, symbols and test commands needs no agent review: `plan
  check` is its check, and the ledger records it.

### S11.3 Replan step

`task-<id>/replan` (controller) gets a template, `replan`: the uncommitted
work stays in the tree; split or reshape the task within S8 limits; pass
`--plan` only when the plan file moved; run the `done` line, which refuses
a plan that fails `plan check` and names the problems. It says what
happens next (S11.2). Plan edits are held until that `done` (S8.7).

### S11.4 File grants

§4.7 gains two "ruling allowed" cases (user decision 2026-12-13): a
`tests`-trait file that no unfinished leaf declares, and a file in a
directory that holds one of the leaf's declared files and that no
unfinished leaf declares. Files with the `schema` trait (or any trait that
forces plan mode) are never granted. A grant of a file that a finished leaf
declares also adds `after = ["<that leaf>"]`, so the engine's amendment
passes `plan check`. Test files are granted outright. Same-directory
files are granted provisionally: the task review gets one rule for them
("is each granted file needed by the task's own goal?"); scope creep is an
important finding, and its fix reverts the file and emits
`human/grant-<task>`. No extra step or agent runs.

- A writer that needs a file outside its leaf lists it in front matter:
  `needs_files = ["<path>", ...]`, with the reason in `concerns`.
- A grantable file (the cases above) is granted by the engine: it amends the
  plan (one engine commit in `commit` mode), logs a ruling, needs no plan
  review, does not count against `max_logic_files`, and emits
  `grant/<step>`, a ready control step whose block holds the resume prompt
  (the granted paths; statuses `resumed`, `restarted`), at no fix-round
  cost. A grantable file written without a request is granted the same way
  and needs no resume.
- While a plan-editing step runs (S8.7), grants queue and are applied right
  after its adoption. A proposed plan records the plan hash it was based
  on; on adoption, when the live plan changed since, the engine re-applies
  its logged amendments (grants, narrowings) to it, runs `plan check`, then
  adopts.
- Any other file, requested or written undeclared, emits
  `human/grant-<task>`. Its options are: grant, replan the task, or revert
  the write. Requested and written files take the same path. This closes
  W1-N3: a fixer's undeclared write is now always checked.

### S11.5 Narrowed files stay owned

When a plan edit removes a file from a leaf that has pending changes to it,
the leaf keeps the file in its commit set until it commits, and the ledger
records it. A file that no leaf owns and that has pending changes blocks
`finish` with `human/orphan-files` naming each file and the leaf that last
wrote it. This closes W1-b. When a promoted leaf becomes a parent, the first child
in `after` order that declares a file with pending changes commits them,
and its task review covers them; a pending file no child declares falls
under `human/orphan-files`.

## S12. Job tags and tests

Main spec: §3.5. Closes gap 43.

Jobs export `SPINDLE_*` tags to every descendant; the sweep depends on it.
A repository whose own tests inspect process tags (spindle itself) scrubs
`SPINDLE_*` in its test setup. Spindle's `jobs` package tests do so in
`TestMain`. The implementer template mentions the rule for tests that spawn
and inspect processes.

## S13. Advisor and start rungs

Main spec: §4.5, §5.2, §10.1. Closes gaps 35, 37, 53.

- The `advisor` capability declares a mechanism: `per-dispatch` (the
  dispatch can turn the advisor on), `ambient` (every agent always has it;
  observed on Claude Code), or absent.
- With `ambient`, the `advisor` rung is dropped from every ladder (it would
  repeat the base rung). For a `logic` leaf with a risk tag, the engine
  writes one line into the brief: call the advisor before the first edit,
  and when stuck after one failed attempt. §5.2's "advisor only when stuck"
  becomes this rule.
- `spindle start` and `spindle models` print one warning per risk tag whose
  effective start rung differs from what it is under the adapter's declared
  capabilities, naming the capability override that moved it.

## S14. Statechart rows

Run-level states (roadmap §6.2 stage 4) with the substates this addendum
adds:

| State | Substates added | Entry / exit actions |
|---|---|---|
| `planning` | `checking` → `fixing` (S1.1) → `reviewing` → `scheduled` | exit archives running plan steps (closes D2 by construction) |
| `syncing` (between `planning` and `executing`, and before `final`) | `merging` or `rebasing` → `resolving` (S1.2) | exit marks stamps stale by the S1.2 rule |
| `executing` | region `items` (the item table) ‖ region `plan` = `idle` → `fixing` (S8.7; `plan_fix_rounds` resets for each new invalid edit) → `reviewing(scope)` → `idle` | – |
| `final`, `gates`, `finishing` | unchanged; a forge "out of date" report in `finishing` goes to `syncing`, then to `final` so stale checks run again | `finishing` entry checks orphan files (S11.5) |

Scoped re-review needs the two orthogonal regions inside `executing`
(stage 7 of the statechart plan, no longer optional).

Item-table rows added:

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `ready` | `admission-full` | writer step, no headroom (S7.1) | `held` | record reason |
| `held` | `admission-free` | headroom fits | `ready` | – |
| `ready` | `plan-scope-review` | item affected (S11.2) | `waiting-plan` | – |
| `pending` | `deps-met` | item affected by a running scoped review | `waiting-plan` | – |
| `waiting-plan` | `plan-review-pass` or `plan-review-cap` | – | `ready` | cap: ledger and PR note (S11.1) |
| `waiting-plan` | `plan-review-needs-human` | – | `waiting-human` | – |
| `reviewed` | `scope-creep-finding` | granted file judged out of scope (S11.4) | `fixing` | fix reverts the file; emit `human/grant-<task>` |
| `done` | `files-requested` | grantable (S11.4) | `granting` | amend plan, emit `grant/<step>` |
| `granting` | `grant-resumed` | – | `running` | – |
| `done` | `undeclared-write` | grantable | `done` | amend plan, ledger ruling |
| `done` | `files-requested` or `undeclared-write` | not grantable | `waiting-human` | emit `human/grant-<task>` |
| `waiting-human` | `human-answered` (grant, sync-dirty, plan-fix) | – | per answer | grant: amend; plan-fix: emit `plan/fix-<n+1>`; replan: emit `task-<id>/replan` |
| `running` | `report-missing` | (S10) | `running` | emit `report/<step>` |

Run-level events, computed by comparing facts each pass (roadmap §6.1),
including the artefact facts of S0.2 (`report-written`,
`proposed-plan-written`, `agent-started`, `agent-stopped(tokens)`):
`plan-edited(valid|invalid)`, `plan-check(ok|fail)`, `trunk-moved`,
`sync(clean|conflict)`, `resolved`, `plan-edit-step(started|done)`
(adoption is held between them, S8.7), and `chase(stopped)` on a target
that is not running, which is ignored (closes D1 by construction).

Outside the chart, and able to land before it: `next <id>` and output
shape (S2), `spindle wait` (S6.1), hooks and guards (S5, S6), report
contract (S10, except the `report/<step>` row), plan format and checks
(S8, except S8.7 adoption and the S8.1 promotion triggers, which are chart
behaviour), job admission fairness (S7.2), templates and skills.

## S15. Config summary

| Key | Section | Layer | Default | Migration |
|---|---|---|---|---|
| `plan_fixer`, `resolver` | `[roles]` | repo or user | `"mid"` | new |
| `plan_fix_rounds` | `[planning]` | repo or user | 3 | new |
| `sync` | `[integration]` | repo or user | `"rebase-then-merge"` | new |
| `max_logic_files` | `[thresholds]` | repo or user | 5 | new |
| `max_code_lines` | `[thresholds]` | repo or user | 15 | new |
| `max_constraint_lines` | `[thresholds]` | repo or user | 40 | new |
| `mechanical_churn` | `[thresholds]` | repo or user | 20 | new |
| `review_diff_lines` | `[thresholds]` | repo or user | 300 | `max_diff_lines` is ignored with a warning naming `review_diff_lines` (meaning changed; value does not carry) |
| `quick_max_files` | `[thresholds]` | repo or user | 3 | from `max_files` (warning) |
| `quick_max_brief_lines` | `[thresholds]` | repo or user | 150 | new (copies the `max_brief_lines` default) |
| `env` | `[commands]` | repo or user | `{}` | new |
| `max_writers` | `[machine]` | user only | unset | new |
| `cpu_wait_minutes` | `[machine]` | layers like `max_cpu_pressure` | 10 | new |
| `min_version`, `allow_human_commits` | `[spindle]` | repo | unset, false | new |
| `tests` trait | `[classes.<name>] traits` | repo or user | class `tests` carries it | new |

## S16. Questions reach the human, one at a time

Main spec: §5.6. Closes fix-pr gap 7 (user report: rendered questions
printed by `spindle ask` never reached the human, because the harness
collapses command output).

- `spindle ask` is a linter plus a queue. It checks the question (§5.6
  rules), records it, and queues it. It never shows a question by itself.
- The queue presents one question at a time. Questions with `after_question` wait for that answer; others keep their recording order.
  The engine (or, outside a run, the workspace question log) holds which
  question is current.
- Delivery is the controller's job, and the skill and `ask`'s output say
  how: when the invariant 7 condition holds, ask the current question through
  the harness question UI (the adapter maps options to it; check-ask allows
  it then). Otherwise write the rendered text of the current question as a
  plain chat message, alone, and keep working. `ask` prints that text
  between `--- relay to the human verbatim ---` markers.
- While a question is current and unanswered, every `next` prints it: a
  `relay:` block while other work exists, or `ask now through the question
  UI: <id>` when the invariant 7 condition allows the question tool
  (nothing ready, no agent or control step running, no job alive). Engine
  emitted `human/*` steps join the same queue in emission order. §4.3's
  "single batched pre-flight question" becomes queued questions.
- A question's ordering key is `after_question = "<id>"` (not `after`,
  which orders tasks).
- The answer (a choice number, or a note) is recorded with the existing
  `done human/<id> answered`; outside a run, `spindle ask --answer <id>
  <choice>`. Recording an answer makes the next queued question current,
  and `next` prints it as a `relay:` line.

`[planning]` and `[spindle]` join the seams list of sections that layer
like every other key.
