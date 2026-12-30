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
| an agent was dispatched | the pre-tool hook on the harness's agent tool, where the adapter declares `pre-tool-agent-call` (S17.8, D20) | (no command) |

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
  the proposed plan after `done fixed` and its own `plan check`, on the
  next pass (S17.4); nobody edits the live plan by hand. (`plan/fix` is
  chart-2; for plan reviews, S17.4 and D10 also accept a live edit.)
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

`spindle check` prints only the ids of the steps that `spindle next` has
issued and that still run, and one line: `run spindle next`. It prints no brief, report or `done` line, so a controller that
reads only the hook text cannot dispatch from it. The one addition is
S17.8's line per issued agent step with no dispatch fact: `dispatch <id>:
issued, no agent started (spindle next <id> reprints it)`.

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
| `pre-tool-agent-call` (a pre-tool hook on the agent tool sees the dispatch prompt) | S17.8 dispatch facts: `check` blocks a turn end while an issued agent step has no agent (F47) | none: no dispatch block; the agent deadline chase |

Known facts (2026-12-13). UNVERIFIED items settle in each adapter's smoke
test; until then `doctor` reports the guarantee as `degraded`.

| Harness | stop-block | pre-tool-deny | agent-id | subagent-stop-block | context-inject | async-wake | agent-call |
|---|---|---|---|---|---|---|---|
| Claude Code | yes | yes (`Bash` matcher also covers Monitor) | yes (`agent_id`) | yes, with `agent_transcript_path`; for background subagents UNVERIFIED | yes | `asyncRewake` UNVERIFIED in detail; background task completion notifies (observed) | yes (`Agent` matcher; `tool_input.prompt`) |
| Codex | yes (continue with reason) | yes (no `ask`) | UNVERIFIED in pre-tool | yes (transcript path verified; background subagents UNVERIFIED) | yes | UNVERIFIED | UNVERIFIED |
| agy | yes (`continue`) | yes | yes (`rootConversationId`) | no event | session start only | UNVERIFIED | UNVERIFIED |
| Cursor (Grok Build docs) | no (follow-up message only) | yes | no | no | session start, post-tool | UNVERIFIED | UNVERIFIED |
| Copilot CLI | yes (`agentStop`) | yes | yes (`agentId`) | yes (transcript path UNVERIFIED) | session start, subagent start | UNVERIFIED | UNVERIFIED |
| OpenCode | UNVERIFIED | yes (throw) | UNVERIFIED | UNVERIFIED | yes (V2 synthetic message) | UNVERIFIED | UNVERIFIED |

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

- `spindle wait` with no job (`[--timeout <duration>]`) records the ready
  step ids, the `human/*` step ids (ready, or running) and the ids of the
  alive jobs at start, and blocks until a step id enters the ready or human
  set, an alive job at start ends, or the run finishes; ids that leave a set
  and jobs that start do not wake it. Then it prints `run spindle next` and
  exits 0. On timeout (default 30 min) it exits 0 with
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
- While a plan-editing step runs (`task-<id>/replan`, `plan/fix-<n>`), or
  a plan review runs (S17.4 holds edits for the whole `plan.reviewing`
  state, a wider window than "between its report and its `done`"), plan
  edits are not adopted at all: drift is not logged and no plan review
  starts until that step ends, which adopts once (S17.4; the held edit
  fires again on the first pass after the hold, D31).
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
  `<step dir>/plan.proposed.md` (the step dir is
  `<run dir>/steps/<FileName(step, attempt)>/`, S17.4) and runs `spindle
  plan check` on it first; the template says so. The engine adopts it
  after `done fixed` and its own `plan check`, on the next pass (S17.4).
  A live edit is still accepted (D10), and `done fixed` with no change is
  refused (gaps 3, 31).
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

Change of 2026-12-28 (pending user review). The task review covers the kept
files as well as the declared ones, since the commit takes both. A file that
the edit gives to another uncommitted leaf is not kept: it is that leaf's from
then on. When a later edit leaves it with no leaf, it falls under the human
stop above. It never goes back to the first leaf on its own; an edit can give
it back.

**A commit takes only what a review has seen** (decision of the user of
2026-12-28; it changes D12). The record of a task or final review keeps what its
package showed: the tree the package was built from, which holds the contents,
and for a task review the names of the files. Before a commit, one check
(`unseen`, `internal/engine/unseen.go`) compares that with what the commit would
take. When a file was not shown, or its content differs, the review is stale and
runs again:

- Task commit: the declared and kept files that changed since the task's base
  tree and differ from HEAD. This covers a file that an edit moves to a task
  under review, a file that is given away and back, a dropped task that is
  declared again with one more file, and a write while the review runs.
- Final commit: the edits of every wave since the last final commit (S17.5). A
  final commit without a finished review record is refused.

The package hides nothing in its base either. A commit takes a file as a whole,
so the package shows it from a content that is committed, or that the same
review was shown before:

- Task review: a file that already had an edit when the task started is shown
  from HEAD at that start (`ItemState.BaseHead`), not from the task's base tree,
  which holds that edit.
- Final re-review after a done wave: from the tree that the review was shown
  before, not from the base tree of the wave. So it shows an edit made between
  the review and the wave too.

The commit of a parent takes the edits of the parent's fixer after a command
check only. No review comes before it: the final review sees that work. So a
final review is not current once a task or a parent committed after it started,
as when a plan edit adds a task to a run whose final review passed, and the
review after that commit covers the whole branch.

A git hook can rewrite files inside a commit, and a write can land between the
check and the commit. The engine cannot prevent either. It compares each commit
with the tree it checked. On a difference it writes a ledger note and records the
files (`StepRecord.Unreviewed`), and the next final review covers the commit; a
final review that came before it runs again.

A review whose files did not change never runs again for this reason: not when a
shown file goes to another task, nor when an edit adds a file that nobody wrote
or that another task committed. A file that is again as the package showed it is
reviewed, whatever was written while the review ran. A failed task review is not
checked, since no commit follows it: its findings go to the fixer, and the review
after the fix sees the write. A failed final review is not checked either, until
a wave ends after it or the answer `stop` accepts it: its findings need a wave,
and the package after that wave shows the write. A record that an older binary
wrote has no list of files, so only the contents are compared, with the tree at
the end of that review.

A step that writes a reviewed file each time, such as a generator that a test or
a gate starts, would repeat the review without end. So every rerun counts that
follows no fix, wave or commit, whatever made the review stale; a review that
takes the place of one a chase ended keeps its count. After two reruns in a row
the run asks `human/review-<task>` or `human/review-final`, and names the files
and the gates that started before they changed. Each answer allows one more
review. A fix, a wave or a commit starts a new count. The question closes by
itself when the review stands again, and when the task commits or leaves the
plan.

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

Superseded for chart-1 by S17 (D3, D4, D23, D25, D32): the `plan` region
sits at run level beside `main`, `planfile`, `plancommit` and `liveness`;
started items keep running during a plan review instead of a
`waiting-plan` state; the item rows `held`, `waiting-plan` and `granting`,
the `report/<step>` row and the run events `trunk-moved`, `sync` and
`resolved` are chart-2; S17 has no `chase` event (the D1 chase rule stays
in the `run` activity). The tables below remain the target for chart-2.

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
| `fix_wave_ceiling` | `[thresholds]` | repo or user | 5 | `max_fix_waves` is ignored with a warning naming `fix_wave_ceiling` (meaning changed; value does not carry) (S17.11) |
| `scoped` | `[[gates.<class>]]` | layers like `[gates]` | unset | new (S17.11) |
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

## S17. Statechart PR decisions (chart-1)

Status: draft 2, 2026-12-14, after the Opus review
(`spec-review-s17.md`: 8 critical, 27 important, 16 minor, 9 user
decisions). Written for the statechart PR
(`docs/spindle/2026-12-14-feat-statechart/plan.md`). It turns S14 into the
states, events, guards and actions that PR builds, maps each dogfood gap
to a row, and lists every trade-off (S17.12). Decisions marked "pending
user review" were taken on the reviewer's recommended option while the
user was away; the user reviews them before the plan starts.

Gap ids in this section carry a prefix, because the two gap lists reuse
numbers: **F**n is item n of `.spindle/notes/fix-pr-dogfood-gaps.md`, **G**n
is item n of `.spindle/notes/seams-dogfood-gaps.md` (the "gap n" of the
rest of this addendum). Fuzz ids are those of
`internal/engine/testdata/known-failing.txt` and
`.spindle/notes/triage-fuzz-finds.md`.

Staging (roadmap §6.2, `.spindle/notes/bug-classes.md` §3.4; the split is
D25, pending user review):

- **chart-1, this PR:** roadmap stages 1-6 (contract freeze, kernel,
  run-level chart with the item table and the parent table nested, engine
  integration with crash replay, differential fuzz, deletion of the old
  rules), the orthogonal regions of S17.2, and every row below. This
  supersedes the bug-classes §3.4 acceptance for W1-a and W1-N1, which
  move to chart-2 with the attribution design.
- **chart-2, the next PR:** the S11.2 scoped re-review (affected tasks
  only), `held` writer admission as a state (S7.1; the B0+ `HoldWriters`
  filter stays until then), grants and write attribution (S11.4, S11.5,
  `human/orphan-files`), `report/<step>` (S10), `plan/fix` (S1.1), `syncing`
  and `sync` (S1.2), and the S8.1 promotion triggers.
- **After chart-2, already sequenced:** forges PR (G67, G73-G75, F28),
  B1 rest (status display, S8.1-S8.6 format and limits, S16 queue,
  capabilities and doctor), bench.

### S17.1 Kernel

Package `internal/chart`, pure, no I/O, generic over a context type.

- A chart is a tree of states. Each state is `atomic`, `compound` (one
  active child; an `initial` child), `parallel` (every child region
  active) or `final` (atomic; it ends its parent compound). A state has
  entry actions, exit actions and at most one activity (the steps it
  wants while active; S17.8).
- A transition has a source, an event (or none: a completion transition),
  a named guard, one target and named actions. Conditional targets are
  written as separate guarded rows. `In(<state>)` is a guard helper over
  the whole configuration, so one region can read another.
- Targets: a target equal to the source exits and re-enters the source
  only (a self-transition). A target that is a descendant of the source
  exits the source's active children and enters down to the target; the
  source itself is neither exited nor entered. A target that is an
  ancestor of the source exits up to and re-enters that ancestor, running
  its exit and entry actions. An `internal` row runs its actions with no
  exit or entry.
- Selection: for an event, each active atomic state looks for an enabled
  transition from itself up to the root; the first found wins (inner
  first; document order inside one state). In a parallel state each
  region selects. Every guard of one microstep is evaluated against the
  configuration and context at the start of that microstep. The selected
  transitions then fire in the document order of their source states; of
  two selected transitions whose exit sets overlap, the one whose source
  is a descendant of the other's source wins (inner wins, D2); between
  unrelated sources the earlier in document order wins.
- Initial: entering the root at a fresh run runs the entry actions of
  every state entered (`Initial(ctx)`), as any other entry does.
- Firing: exit the states below the least common compound ancestor of
  source and target (deepest first, running exit actions), run the
  transition actions, enter down to the target and its initial children
  (running entry actions).
- A macrostep processes one external event, then completion transitions
  and raised internal events until none is enabled. Raised events are
  processed in raise order before the macrostep ends. More than 64
  microsteps is an error, which the engine turns into `human/stuck` with
  the event trace. No event queue is persisted (roadmap §6.1).
- Every chart pass settles (runs completion transitions only) once before
  its first fact event and once after its last, even when no fact event
  fired. So completion rows whose guards read per-pass conditions fire on
  every pass where their condition holds.
- The configuration is the sorted list of active atomic states. It is the
  only kernel state stored.
- Every entry and exit action must be idempotent: a crash after an action
  and before the atomic save re-runs it (S17.8).
- A chart's spec lists every ignored (state, event) pair. Validation (a
  test helper and a check at package init in each chart): every state is
  reachable; every non-final atomic state has an outgoing transition in itself
  or an ancestor; no two transitions from one state on one event are both
  unguarded; every guard and action has a name; every event of the event
  enum has a row or an ignored entry for each state that can be active
  when it arrives (an entry on an ancestor covers its descendants). S17.4
  to S17.7 show the ignored pairs in an `Ignored:` line under each table;
  in addition, `emitted` is ignored by every state without a row for it,
  and `plan-adopted` by every state outside `main`.
- `D2(chart)` renders the chart, as `ItemLifecycleD2` does today.

### S17.2 Run chart: states

`run` is a parallel state with five regions: `main` ‖ `plan` ‖ `planfile`
‖ `plancommit` ‖ `liveness`. Quick mode uses the same chart; its
`main.final.reviewing` emits no `final/review` (the task review covers the
diff), as today.

| State | Kind | Entry / exit | Activity (steps it wants) |
|---|---|---|---|
| `run` | parallel | – | control steps (job chase, agent chase) and pending-question waits, every pass, unchanged. Recorded exception: these stay an activity in chart-1 because the job lifecycle (A2) is its own human-reviewed PR (roadmap §6.1); the D1 chase rule already ignores a chase whose target is not running. Change of 2026-12-28 (pending user review): with `deadlines.agent_minutes = 0` a running step has no deadline, so a step of a task the plan dropped gets its agent chase at once; checks and `finish` wait for such a step and nothing else would end it. Any other running agent step without a deadline that holds `finish` (a plan review) is chased once it ran 30 minutes. After `answered` a step is chased again in 30 minutes |
| `main.planning` | compound: `checking` (initial), `reviewing`, `scheduling` | entry and exit log the phase | – |
| `main.planning.checking` | atomic | – | `size-check` auto until done; then `task-<id>/replan` for each leaf that fails its size check (unchanged) |
| `main.planning.reviewing` | atomic | – | none: waits for `In(plan.approved)` |
| `main.planning.scheduling` | atomic | – | `batches` auto |
| `main.executing` | atomic; owns one item-chart instance per leaf and one parent-chart instance per parent (S17.7) | entry and exit log the phase | `size-check` and `batches` autos when their records are missing (archived by an adoption); scheduling of uncommitted leaves (§3.3); each item's and parent's activity; `task-<id>/replan` for each unstarted leaf whose size check fails (as `planning.checking` does) |
| `main.final` | compound: `reviewing` (initial), `fixing`, `committing`, `escalated` | entry and exit log the phase | – |
| `main.final.reviewing` | atomic | – | every final review that is not current; inputs: the reports with an open minor; re-review briefs list the open finding ids |
| `main.final.fixing` | atomic | – | `final/fix-<FixWaves+1>` with every open finding report and red gate log, or a wait while it runs |
| `main.final.committing` | atomic | – | `final/commit-<n>` auto, named after the latest pending wave |
| `main.final.escalated` | atomic | entry: write the engine question of `human/fix-waves` for this attempt (S17.5) | `human/fix-waves` with `Actions`: `wave`, `stop` when the cause is review findings; `wave`, `abandon` when a red gate is among the causes |
| `main.gates` | atomic | entry and exit log the phase | every gate that is not current |
| `main.finishing` | compound: `ready` (initial), `dirty`, `abandon` | entry: `Chart.GatesHead = Input.Head`; entry and exit log the phase | – |
| `main.finishing.ready` | atomic | – | `finish` with statuses `merged`, `abandoned`; while an agent or control step is ready or runs (a step of a task the plan dropped, a plan review that a late edit opened), a wait line for each running one instead: such an agent can still write to the tree that `finish` would merge (core spec §3.4, §3.6 rule 4). Human steps do not hold `finish` |
| `main.finishing.dirty` | atomic | exit: archive the running `human/stuck` record, ledger `stuck cleared` | `human/stuck` with today's text (`every check is green but the tree has uncommitted paths: ...`) |
| `main.finishing.abandon` | atomic | – | `finish` with the status `abandoned` only |
| `main.finished` | final | entry logs the phase | – |
| `plan.unreviewed` | atomic, initial | – | – |
| `plan.reviewing` | compound: `agent` (initial), `human` | entry, only when entered from outside `plan.reviewing`: when `Review.Interrupted` is set, clear it and keep the episode and its round (a replan interrupted it); else start a review episode (`Review.Episode + 1`, `Round = 0`). A new episode removes a finished `plan-review` record of the previous episode from `Steps`, as today's drift does, after renaming the brief and report files of every attempt 1..n of that step, and the step's `plan.proposed.md`, that carry no suffix to `<name>__e<episode>` (files an interruption already renamed to `__e<episode>i<k>` stay); a rename never replaces an existing file, so the new episode's attempt 1 uses the plain paths without overwriting any report (F15, D33) | – |
| `plan.reviewing.agent` | atomic | – | `plan-review` (role plan_reviewer, statuses pass, fixed, needs-human), only while no `plan-review` record of this episode is running, `main.planning.checking` is not active, and every leaf passes its size check (S1.1) |
| `plan.reviewing.human` | atomic | – | `human/plan-review` as today |
| `plan.approved` | atomic | – | – |
| `plan.editing` | atomic | – | none (a `task-<id>/replan` step runs) |
| `plan.done`, `planfile.done`, `plancommit.done`, `liveness.done` | final | – | – |
| `planfile.valid` | atomic, initial | – | – |
| `planfile.invalid` | atomic | exit: clear the `plan:` note | `Decision.PlanNote` = `plan: edit not adopted: <first problem> (<n> more)`; `human/plan-errors` only when no other region emitted a step and no work other than `human/*` steps is in flight |
| `plancommit.ok` | atomic, initial | – | – |
| `plancommit.failed` | atomic | – | `human/auto-plan-commit` with today's reason; while it is active the `main` and `plan` activities emit nothing (today's behaviour) |
| `liveness.ok` | atomic, initial | – | – |
| `liveness.stuck` | atomic | exit: archive the running `human/stuck` record, ledger `stuck cleared` | `human/stuck` with the reason `result()` builds today |

### S17.3 Events and conditions

Conditions are level guards, evaluated on every pass: staleness, a live
plan that differs from the adopted plan, dirty paths, problems in the live
plan, a recorded plan-commit failure, size-check verdicts. Events are only
for occurrences: a record finished, an edit step started or ended. The
one exception is `plan-edited`, a fact event that is level-triggered: it
fires on every pass while its condition holds, so a held edit is never
lost (S8.7).

| Event | Source | Payload |
|---|---|---|
| `edit-step-started` | fact: a `task-<id>/replan` record that is running, or done and not in `Seen.Done`, and is not in `Seen.ReplanSteps` | the step |
| `plan-edited` | fact, level: on every pass while the live plan is known (an empty live hash or no parsed live plan, as in graph tests and the fuzz World, fires nothing), parses and validates, its hash (checkbox marks normalized) differs from the adopted hash (`RunState.PlanHash`), and `plan.Classify(adopted, live)` is not `none` | kind: `bookkeeping`, `files-added` or `structural`; for `files-added`, whether every added file is grantable (D12) |
| `edit-step-done` | fact: a step of `Seen.ReplanSteps` (including one that `edit-step-started` added earlier in this pass) whose record is no longer running | the step; whether the live plan differs from the adopted plan; whether the live plan is valid |
| `step-done` | fact: a done, non-archived record not in `Seen.Done` (or with a later end time), whoever wrote it (`done`, job collection, a test) | step id, status, answer action, `Accept` |
| `plan-adopted` | internal, raised by every adopt action of the `plan` region | kind |
| `emitted` | internal, raised after the activities ran | ready, waiting and in-flight sets |

A replan that finished without any pass seeing it running (the usual
`next`, edit, `done ... replanned` path) fires `edit-step-started`, then
`plan-edited` (held by `editing`), then `edit-step-done` in one pass, so
its edit is adopted by the replan row with the replan's actions. The
first pass that sees a replan running still fires `edit-step-started`
before `plan-edited` (the G24 hold).

Order within one pass: settle; `edit-step-started` (by step id);
`plan-edited`; `edit-step-done` (by step id); `step-done` (by end time,
then step id); settle; activities; `emitted`. Each fact event is one
macrostep, and the internal events it raises are processed in that
macrostep, before the next fact event. A plan change classified `none`
(checkbox marks, whitespace) fires nothing (G56).

Item and parent instances (S17.7) receive condition events from `Decide`
on every pass while their condition holds (`dispatch`, `check-stale`,
`review-stale`, `context-cap`, `cap-again`, `answered`, `step-lost`,
`children-done`, `children-pending`); a state with no row for one
ignores it.

### S17.4 Rows: `plan`, `planfile` and `plancommit` regions

`plan` region. "Adopt" is the `adopt` effect (S17.8) with the change kind;
every adopt action raises `plan-adopted`. "Grantable" follows the S11.4
grant cases: a `tests`-trait file, or a file in a directory that holds one
of the task's declared files; in both cases no other unfinished leaf
declares it, and it has no `schema` trait (D12).

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `unreviewed` | – | `In(main.planning.reviewing)` | `reviewing.agent` | – |
| `unreviewed` | `edit-step-started` | – | `editing` | – |
| `unreviewed` | `plan-edited` | – | `unreviewed` (internal) | adopt; ruling for `bookkeeping` and `files-added`, worded as adopted before the first plan review, which covers the edit (no episode: the first review has not started) |
| `reviewing.agent` | `step-done(plan-review, pass)` | – | `approved` | – |
| `reviewing.agent` | `step-done(plan-review, fixed)` | change is `bookkeeping` | `approved` | adopt; ruling `bookkeeping-only plan fix adopted without re-review` (F50) |
| `reviewing.agent` | `step-done(plan-review, fixed)` | change valid and not `none` (an empty fix is no fix); `Round + 1 < 2` | `reviewing.agent` (self-transition; `reviewing`'s entry does not run) | adopt; `Round + 1` |
| `reviewing.agent` | `step-done(plan-review, fixed)` | change valid and not `none`; `Round + 1 >= 2` | `approved` | adopt; `Round + 1`; ledger, `next` note and PR-body line `plan review cap reached: fix of round <n> not re-reviewed by an agent` (G4, S11.1) |
| `reviewing.agent` | `step-done(plan-review, needs-human)` | – | `reviewing.human` | `Round + 1` |
| `reviewing.human` | `step-done(human/plan-review, answered)` | – | `approved` | – |
| `reviewing` | `plan-edited` | – | `reviewing` (internal) | hold: adopt nothing, change no `Seen` field (the edit fires again after the hold) |
| `reviewing` | `edit-step-started` | – | `editing` | archive the running `plan-review` record (D2: set `StalePlanReview`, end its moot chase, rename the brief and report files of every attempt of this episode, and the step's `plan.proposed.md`, that carry no suffix to `<name>__e<episode>i<k>`, k counting this episode's interruptions from 1; a rename never replaces an existing file); mark the episode interrupted |
| `approved` | `plan-edited(bookkeeping)` | – | `approved` (internal) | adopt; ruling (F50) |
| `approved` | `plan-edited(files-added)` | every added file grantable | `approved` (internal) | adopt; ruling naming task and files; running and finished steps of those tasks stay (F48) |
| `approved` | `plan-edited(files-added)` | a file not grantable | `reviewing` | adopt |
| `approved` | `plan-edited(structural)` | – | `reviewing` | adopt |
| `approved` | `edit-step-started` | – | `editing` | – |
| `editing` | `plan-edited` | – | `editing` (internal) | hold (G24, G51) |
| `editing` | `edit-step-done` | plan unchanged and valid; episode interrupted | `reviewing.agent` | ledger `replan kept the plan; done steps stay`; the interrupted episode resumes with its round (a new `plan-review` record at the next attempt, D33) |
| `editing` | `edit-step-done` | plan unchanged and valid; not interrupted; `Review.Episode == 0` | `unreviewed` | ledger `replan kept the plan; done steps stay` (G56) |
| `editing` | `edit-step-done` | plan unchanged and valid; not interrupted; `Review.Episode > 0` | `approved` | the same ledger line |
| `editing` | `edit-step-done` | plan changed and valid; `Review.Episode == 0` | `unreviewed` | adopt once; archive the replanned task's records; ledger `replanned task <id>`; `PlanReviews = 0`; recompute the start tier of a kept leaf that has not started writing; set mode `plan` when the adopted plan has more than one leaf (all as today) |
| `editing` | `edit-step-done` | plan changed and valid; episode interrupted | `reviewing` | the same actions |
| `editing` | `edit-step-done` | plan changed and valid; `Review.Episode > 0`; change `bookkeeping`, or `files-added` with every file grantable | `approved` | the same actions |
| `editing` | `edit-step-done` | plan changed and valid; `Review.Episode > 0`; any other change | `reviewing` | the same actions |
| `editing` | `edit-step-done` | live plan invalid; episode interrupted | `reviewing.agent` | adopt nothing (`planfile.invalid` shows the note) |
| `editing` | `edit-step-done` | live plan invalid; not interrupted; `Review.Episode == 0` | `unreviewed` | adopt nothing |
| `editing` | `edit-step-done` | live plan invalid; not interrupted; `Review.Episode > 0` | `approved` | adopt nothing |
| `unreviewed`, `reviewing`, `approved`, `editing` | – | `In(main.finished)` | `done` | – |

Ignored: `unreviewed` ignores `step-done` and `edit-step-done`;
`reviewing.agent` ignores `edit-step-done` and every `step-done` except
`plan-review`; `reviewing.human` ignores `edit-step-done` and every
`step-done` except `human/plan-review`; `approved` ignores `step-done` and
`edit-step-done`; `editing` ignores `step-done` and `edit-step-started`;
`done` ignores every event.

`planfile` region:

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `valid` | – | the live plan is known and does not parse or fails `plan check` (an unknown live plan counts as valid) | `invalid` | keep the last valid plan in force |
| `invalid` | – | the live plan parses and passes `plan check` (including a revert to the adopted text) | `valid` | – |
| `valid`, `invalid` | – | `In(main.finished)` | `done` | – |

Ignored: every event in every `planfile` state.

`plancommit` region:

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `ok` | – | `AutoFailures["plan-commit"]` is set | `failed` | – |
| `failed` | `step-done(human/auto-plan-commit, answered)` | – | `ok` | retry the plan-folder commit (effect) |
| `ok`, `failed` | – | `In(main.finished)` | `done` | – |

Ignored: `ok` ignores every event; `failed` ignores every `step-done`
except `human/auto-plan-commit`, and `edit-step-*` and `plan-edited`.

The proposed plan (S11.1) lives in the step dir
`<run dir>/steps/<FileName(step, attempt)>/plan.proposed.md`. `done
plan-review fixed` is refused, before anything is written, when the change
is empty: no proposed plan that differs from the adopted plan and no live
plan edit since the review started. The message is `plan review reported
fixed but the plan did not change: write <proposed path>, then run done
again` (F45, G3, G31). A proposed or edited plan that fails `plan check` is
refused with every problem. A proposed plan wins over a live edit (D10);
when both exist and differ, the adopt effect saves the overwritten live
text as `plans/plan-<n>.dropped.md`, logs the ruling `live edit replaced by
the proposed plan of <step>`, and `next` prints the `plan:` line once.
`done task-<id>/replan replanned` keeps today's early return for an
unchanged plan (no record is archived; G56), but the early return writes
no ledger line: the `edit-step-done` "plan unchanged" rows write the one
`replan-kept` line. The `replanned task <id>` line of the "plan changed"
rows is written by the adopt effect alone (S17.8); the row's action list
names it for reference.

### S17.5 Rows: `main` region

Open findings are the critical and important findings of failed final
reviews and the open minors of the finding ledger (S17.8); red gates are
listed separately. "All final reviews current" means every final review
the run needs (`final/review` outside quick mode, `final/refactor` when
code changed) is done and not stale, and no task or parent committed after it
started (S11.5). A quick run that changed only documents needs no final review
for its task. It needs `final/refactor` before the commit of a wave that changed
a file, and after a commit that a git hook changed.

A final review is stale also when the next final commit would take work it has
not seen (S11.5; decision of the user of 2026-12-28). So a later wave that
changed the branch, a blocked one included, sends the review back, whatever
paths it cited, and also when it passed or the human accepted its failure. A
wave that changed no file sends nothing back. A failed review that nobody
accepted does not go back for an edit that no wave made: its findings need the
next wave first.

The answer `stop` accepts the branch as it is at the answer, not edits made
later. So the tree at the answer is the one that both staleness checks compare
with, for a cited file too. The reason of `human/fix-waves` names the files whose
current content no final review has seen.

`final/refactor` may still stand after done waves as it did before (R11), since
`final/review` sees them; in quick mode, which has no `final/review`, it does
not.

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `planning.checking` | – | `size-check` done; every leaf passes | `planning.reviewing` | – |
| `planning.reviewing` | – | `In(plan.approved)` | `planning.scheduling` | – |
| `planning.scheduling` | – | `batches` done | `executing` | – |
| `planning` | `plan-adopted` | – | `planning.checking` | archive `size-check` and `batches` (today's drift deletes them) |
| `executing` | `plan-adopted` | – | `executing` (internal) | archive `size-check` and `batches` (the activity runs them again) |
| `executing` | – | every top-level task done; `In(plan.approved)` | `final.reviewing` | – |
| `final`, `gates`, `finishing` | `plan-adopted` | an uncommitted leaf exists | `executing` | – |
| `final`, `gates`, `finishing` | `plan-adopted` | no uncommitted leaf | (internal) | – (reviews and gates go stale by their stamps) |
| `final.reviewing` | – | all final reviews current; open findings; the last wave ended not done (blocked, needs-context) | `final.escalated` | reason `final/fix-<n> ended <status>` (today's rule) |
| `final.reviewing` | – | all final reviews current; open findings; the last wave did not stall; waves below the ceiling | `final.fixing` | record the wave's input finding ids |
| `final.reviewing` | – | all final reviews current; open findings; the last wave stalled | `final.escalated` | reason names the surviving ids (F40) |
| `final.reviewing` | – | all final reviews current; open findings; waves at the ceiling | `final.escalated` | reason `wave ceiling <n> reached; every wave converged` |
| `final.reviewing` | – | all final reviews current; no open finding; waves not committed | `final.committing` | – |
| `final.reviewing` | – | all final reviews current; no open finding; nothing to commit | `gates` | – |
| `final.fixing` | `step-done(final/fix-<n>, done or done-with-concerns)` | – | `final.reviewing` | fill the wave's `After` ids (`Apply` already counted `FixWaves`); the input minors become `fixed` unless a re-review reports their id again |
| `final.fixing` | `step-done(final/fix-<n>, any other status)` | – | `final.reviewing` | the wave is recorded as ended not done; when it changed the branch, every final review runs again before the commit of its partial edits, and the next wave asks the human first (I9) |
| `final.fixing` | – | a `final/fix-<FixWaves+1>` record started after the last `human/fix-waves` answer and none runs (`waveStartedAndGone`); a final review is not current (a chase stopped the wave after it edited) | `final.reviewing` | – (after the re-reviews the wave runs again and replaces wave `n` in place; it keeps its `BaseTree`) |
| `final.committing` | `step-done(final/commit-<n>)` | – | `gates` | – |
| `final.committing` | – | waves not committed; a final review is not current (a file changed after the answer `stop`) | `final.reviewing` | – |
| `final.escalated` | `step-done(human/fix-waves, answered)` | action `wave` | `final.fixing` | – |
| `final.escalated` | `step-done(human/fix-waves, answered)` | action `stop`; waves not committed | `final.committing` | every open finding and open minor becomes `accepted` (ledger `accepted`, PR body); `rec.Accept` is set, so `Apply` keeps today's accept path |
| `final.escalated` | `step-done(human/fix-waves, answered)` | action `stop`; nothing to commit | `gates` | the same actions |
| `final.escalated` | `step-done(human/fix-waves, answered)` | action `abandon` | `finishing.abandon` | ledger `abandon chosen at human/fix-waves` |
| `gates` | – | a final review is not current | `final.reviewing` | – |
| `gates` | – | every gate current and passed | `finishing` | – |
| `gates` | – | a current gate failed; the last wave ended not done | `final.escalated` | reason `final/fix-<n> ended <status>` |
| `gates` | – | a current gate failed; the last wave did not stall; waves below the ceiling | `final.fixing` | wave inputs: gate logs and their scope trees |
| `gates` | – | a current gate failed; the last wave stalled | `final.escalated` | reason names the gate |
| `gates` | – | a current gate failed; waves at the ceiling | `final.escalated` | reason `wave ceiling <n> reached` |
| `finishing` | – | not `In(finishing.abandon)`; a final review is not current | `final.reviewing` | the re-review's package covers the branch's first-parent commits since `GatesHead`, with each merge commit shown as its `--remerge-diff` (F44, D19) |
| `finishing` | – | not `In(finishing.abandon)`; a gate is not current | `gates` | – |
| `finishing.ready` | – | `DirtyPaths` non-empty | `finishing.dirty` | – |
| `finishing.dirty` | – | `DirtyPaths` empty | `finishing.ready` | – (the exit archives `human/stuck`; G66, G69) |
| `finishing` | `step-done(finish, merged or abandoned)` | – | `finished` | finish the run as today (`done` has already refused `merged` with an open minor) |

Ignored: `planning.*` and `executing` ignore `step-done`,
`edit-step-started`, `edit-step-done` and `plan-edited` (the `plan` region
owns them); `final.reviewing` and `gates` ignore `step-done` (their
guards read records); `final.fixing` ignores every `step-done` except
`final/fix-<n>`; `final.committing` every `step-done` except
`final/commit-<n>`; `final.escalated` every `step-done` except
`human/fix-waves`; `finishing.*` every `step-done` except `finish`; every
`main` state ignores `edit-step-*` and `plan-edited`; `finished` ignores
every event.

Convergence (F40). A wave **stalls** when, after it:

- a critical or important finding id that was its input is reported
  again as critical or important; or
- the number of open critical and important findings is higher than
  before it; or
- a red gate that was its input fails again on a scope tree (the tree of
  the gate's stamp scope) unchanged since the failure the wave got: the
  wave changed nothing the gate reads; or
- a red gate with no log or report that was its input fails again.

A red gate with a log is a clear cause and is granted whenever its scope
tree changed. Minor findings never make a wave stall; a wave with only
minors as input is always granted. Escalation happens on the first
stalled wave, or at the ceiling `[thresholds] fix_wave_ceiling` (default
5; S17.11), which bounds every path into `final.fixing`, gates included.
Records without reports (no ids) count as converged.

Finding identity: the finding's `id` when the reviewer echoes one; else
`<step id>__a<attempt>#<n>` (the raw step id with its `/` kept, then
`__a<attempt>`, not the report's file name; n counts from 1 in report order), assigned by `Apply` when it records the report. Re-review
briefs list open findings with their ids, so a reviewer can echo them. A
re-review that does not echo an id gets a new one, which only grants a
wave (bounded by the ceiling).

Engine questions (F39, G66). On entering `final.escalated` the engine
writes the question of `human/fix-waves` for the current attempt: option
1 `wave` (run one more fix wave), option 2 `stop` (accept the open
findings and minors and finish) when the cause is review findings, or
option 2 `abandon` (abandon the run) when a red gate is among the causes;
a red gate is never accepted (D17). Each option carries `action =
"<name>"`. A controller may replace the question with `spindle ask --step
human/fix-waves`; `ask` refuses a question for a step with actions unless
every option has an action from the step's list and each appears once.
`done` reads the chosen option's action into `rec.Action`; `stop` also
sets `rec.Accept`. An answer with `accept = true` and no action counts as
`stop` (today's accept path). An answer with neither, on a step with
actions, is read as `wave` only for records written before schema 2;
`done` refuses it for new records. Questions and answers bind to one step
attempt: a question recorded for an earlier attempt of the same step id is
never reused. A human step with no actions and no question accepts an
answer with only a `note` (G66). `spindle ask` accepts `--file
<question>` as well as the positional file, as `done` does (F39).

### S17.6 Rows: `liveness` region

"In flight" is today's `anyInFlight` (rules.go) minus the `human/stuck`
record itself; "waiting" likewise skips `human/stuck`'s own wait line.
Neither ever counts `human/stuck`, so the region does not flap (I5).

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `ok` | `emitted` | not `In(main.finishing.dirty)` (that state owns its `human/stuck`); nothing ready, and nothing waiting or nothing in flight ("in flight" is today's `anyInFlight` minus the `human/stuck` record, as the S17.6 prose says) | `stuck` | – (the activity emits `human/stuck` with today's reason text) |
| `stuck` | `emitted` | a step other than `human/stuck` is ready, or something is waiting while something is in flight (the exact negation of the `ok` → `stuck` guard, so the two never hold together) | `ok` | – (the exit archives `human/stuck`; ledger `stuck cleared`; G66, G69) |
| `stuck` | `step-done(human/stuck, answered)` | – | `ok` | the note goes to the ledger |
| `ok`, `stuck` | – | `In(main.finished)` | `done` | – |

Ignored: `ok` ignores every event but `emitted`; `stuck` ignores every
`step-done` except `human/stuck`, and `edit-step-*` and `plan-edited`;
`done` ignores every event.

A running `finish` step counts as in flight for `check-ask`
(check-ask-finish).

### S17.7 Item and parent charts (nested in `main.executing`)

`main.executing` owns one item-chart instance per leaf and one
parent-chart instance per parent task. An instance's configuration is
`ItemState.Phase` of its task id; leaving and re-entering `executing`
keeps every instance's phase.

**Item chart.** The item lifecycle table of `internal/graph/apply.go`
moves onto the kernel unchanged; `committed` is its `final` state.
`PhaseOf` and `phaseAfter` remain only inside recovery (S17.8). The
decider moves of the diagram become rows, and the implicit `current()`
reads of `checks()` become condition rows:

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `pending` | `dispatch` | producers committed, no file held, not `In(plan.reviewing)`, this leaf passes its size check | `implementing` | set `BaseTree` as today |
| `implementing` | `context-cap` | context rounds over the cap | `needs-human` | `human/context-<id>` |
| `fixing` | `cap-again` | cap hit again after guidance | `needs-human` | `human/consultant-<id>` |
| `needs-human` | `answered` | the human answered `human/consultant-<id>` or `human/context-<id>` after the cap hit, so the activity emits a fresh writer (today's `leaf()`) | `implementing` | – |
| `consulting` | `answered` | the same, for a cap hit from `implementing`, whose stored phase stays `consulting` | `implementing` | – |
| `reviewing`, `committing` | `check-stale` | – | `checking` | – |
| `committing` | `review-stale` | – | `reviewing` | – |
| `implementing`, `fixing`, `checking`, `reviewing`, `consulting` | `step-lost` (a chase stopped the step and archived it) | – | same state (self-transition) | the activity emits the step again |

Ignored: every state ignores the condition events it has no row for;
`committed` ignores every event.

A repeated cap hit asks `human/consultant-<id>` again. The leaf waits while
that question is open: it does not go back to the consultant.

A replan that the consultant asked for can keep the plan (S17.4). Then the leaf
asks `human/consultant-<id>` instead of issuing the same replan again (decision
of the user of 2026-12-28). The writer after the answer gets the report of the
consultant and the answer as inputs.

Human task steps carry no task, so `Apply` never routes their records and
the lifecycle row `needs-human` to `pending` on `human-answered` does not
fire; `answered` moves the stored phase with the writer the activity emits
(decision 2026-12-14, task 5.7 consult: recommended option, taken under the
standing rule; the PR body lists it).

Decision (5.7-a2): the writer that `answered` re-emits takes its inputs from
the blocked writer's findings alone (its own report, its inputs, the failed
review and check logs, `findings()`). The `human/context-<id>` answer report
is not an input of that writer, and the item chart does not read it.
`TestWriterActivityAnswered` pins that the inputs are empty when the blocked
writer has no findings.

`dispatch` fires per item in scheduling order (critical path, then plan
order), and each guard sees the file holds of items dispatched earlier in
the same pass. It fires in `next` and in `check` alike; `check` saves
nothing. Started items keep running while `In(plan.reviewing)`: their
checks, reviews, fixes and commits continue; unstarted items wait (D23).
Each phase's activity reproduces today's emission from `leaf()`,
`checks()`, `fixRound()` and `capHit()`; the graph tests (through
recovery, D29), the region tests and the goldens pin it. The code check
of a leaf runs the scoped commands of the gates of its files' classes
after the test (F52, S17.11).

**Parent chart** (the parent lifecycle of today's `parentDone()`, now
rows; D35). `Rounds` of the parent's `ItemState` counts its fix rounds.

| From | Event | Guard | To | Actions |
|---|---|---|---|---|
| `waiting` | `children-done` | the parent has an integration test | `checking` | – |
| `waiting` | `children-done` | no integration test | `committed` | – |
| `checking` | `step-done(parent-<id>/check, pass)` | no fix round ran, or a `parent-<id>/commit` is already done (today's `parentDone()`) | `committed` | – |
| `checking` | `step-done(parent-<id>/check, pass)` | a fix round ran and no `parent-<id>/commit` is done | `committing` | – |
| `checking` | `step-done(parent-<id>/check, fail)` | `Rounds + 1 <= max_fix_rounds` | `fixing` | `Rounds + 1` |
| `checking` | `step-done(parent-<id>/check, fail)` | the cap is spent | `needs-human` | – |
| `checking` | `check-stale` | – | `checking` (self-transition) | the activity emits the check again |
| `fixing` | `step-done(parent-<id>/fix-<n>)` | – | `checking` | – |
| `committing` | `step-done(parent-<id>/commit)` | – | `committed` | – |
| `needs-human` | `step-done(human/parent-<id>, answered)` | `Accept` | `committed` | – (`applyRunLevel` keeps today's note `accepted the failing integration check of parent-<id>`) |
| `needs-human` | `step-done(human/parent-<id>, answered)` | not `Accept` | `fixing` | one more round |
| `committed` | `check-stale` | the final stage has not started | `checking` | – |
| `fixing`, `committing` | `check-stale` | – | `checking` | – (today re-runs the stale check before the fix or commit) |
| `checking`, `fixing`, `committing`, `committed` | `children-pending` | a leaf of the subtree is not committed (a replan or an edit added one) | `waiting` | archive a running `parent-<id>/check` |

Ignored: `waiting` ignores every `step-done`; each other state ignores
the `step-done` events of steps it does not name; `committed` ignores
`check-stale` once the final stage started (the final reviews and gates
own the files, as today).

Activities: `checking` emits `parent-<id>/check` with the scoped commands
(F52) while it is not current; `fixing` emits `parent-<id>/fix-<n>` (scope:
the parent's leaf files; inputs: the failed check log), or waits on a
shared file as today; `committing` emits `parent-<id>/commit`;
`needs-human` emits `human/parent-<id>` with today's reason.

### S17.8 Facts, effects, persistence, recovery

- `RunState.Schema` becomes 2. The new binary writes `RunState.Writer`
  (its version). A schema-1 state loads; before its first schema-2 save
  the engine copies `state.json` to `state.schema1.json`, so a rollback
  can restore it (D6). A newer schema is refused with `run <id> was last
  written by spindle <version> (schema <n>); use that version or later`.
  An older binary's own refusal text cannot change. Operational rule:
  install the chart binary only when no other run is active (bug-classes
  §3.4), because older-binary sessions refuse a schema-2 run and their
  hooks then fail open. Binaries built before 64fbddc (2026-12-13) have no
  schema check: they would load a schema-2 file, drop the new fields and
  save it; the same rule covers them, and the next new-binary pass reads
  the missing schema as 1 and recovers (an answer action recorded in
  between is lost, and the S17.5 schema-1 reading of an empty action then
  applies).
- `RunState.Chart` holds chart data only: `Config` (sorted active
  states), `Seen` (`Done`: id and end time of every applied done record;
  `ReplanSteps`: the running replan steps), `Review` (episode, round,
  interrupted), `GatesHead`, `Entered` (entry time of each active `main`
  state) and `Pass` (the ledger-key epoch; it moves on as described in S17.8's effect rules).
- Report-derived facts live outside `Chart`, so no recovery and no test
  helper loses them: `RunState.Findings` (one entry per finding: id,
  severity, report, path, summary, state `open`, `fixed` or `accepted`)
  and `RunState.Waves` (per wave: input ids with gate scope trees, ids
  reported after it). `Apply` writes both. `RunState.MinorFindings` keeps
  its meaning: the reports that hold an open minor.
- `ItemState.Phase` stores each item's and parent's state.
  `StepRecord.Dispatched` holds the dispatch time; `StepRecord.Actions` the
  answer actions of a human step; `StepRecord.Action` the chosen one.
  `StepRecord.Shown` holds what the package of a task or final review showed,
  `StepRecord.Reruns` its reruns in a row, `StepRecord.Unreviewed` the files a
  commit took with content that no review has seen, and `ItemState.BaseHead` the
  tree of HEAD when the task started (S11.5).
- Recovery (`graph.Recover`) runs right after `Load`, before job
  collection, and only when `Chart` is nil: item phases from the old
  `PhaseOf`, except that a leaf whose last result spent its ladder or fix
  rounds (a writer blocked for reasoning with no rung left, a failed code
  check or review with no fix round left) recovers to `consulting`, as the
  cap rows send it; parent phases from the old `parentDone` rules; the `main`
  state from the old rule chain (size check, plan review, batches, tasks,
  final stage); `plan` from the plan-review record; `planfile`,
  `plancommit` and `liveness` by their guards; `Seen.Done` = every done
  record, `Seen.ReplanSteps` = the running replan steps (so no old record
  fires `step-done`), except a replan running while the plan review has
  not passed: recovery leaves it out of `Seen.ReplanSteps` and recovers
  `plan` to its review state, so the first pass fires `edit-step-started`
  and the interrupt row archives the running plan review; `Review.Round = RunState.PlanReviews` (a run-wide
  count, which equals today's per-run cap because today's cap is per run).
  When `Findings` is empty and `MinorFindings` is not, recovery creates one
  `open` minor entry per path (id `<report path>#legacy`); `Waves` stays as
  stored (empty for schema-1 runs). Then the chart settles. Recovery is
  the only code that still derives state from records.
- `done` on a run whose `Chart` is nil runs recovery before it writes the
  record. After it records the result, `done` runs one chart pass (fact
  events, macrosteps, effects, save; it runs no activity, marks nothing
  running and prints nothing), so a replan's or a plan-review fix's
  adoption, archiving and ledger lines land within `done`, as today. That
  pass builds the same `Input` as `next` (plan facts, `Head`,
  `ScopeTrees`, staleness, jobs, size-check verdicts, dirty paths) and
  increments `Chart.Pass` on its save like any locked pass. The fuzz World
  skips it; its next `Decide` reaches the same chart state.
- `Input.PlanErrors` now holds only the problems of the adopted plan copy
  (it cannot be loaded or validated). `Decide` keeps today's immediate
  `human/plan-errors` with phase `planning` for it, before the chart
  pass, like a missing plan. Live-plan problems are `PlanFacts.LiveErrs`
  (`planfile`, D24).
- Activities return `graph.Action`s as today. Actions that need I/O return
  `graph.RunEffect`s that the engine runs after the macrosteps and before
  the atomic save: adopt plan (copy a proposed plan over the live file,
  then copy, hash, release orphans, commit folder; set mode `plan` for a
  multi-leaf plan), archive step (optionally renaming its brief and report
  files, removing a finished record instead of archiving it, or marking a
  stale plan review as D2 does), write engine question, retry plan commit, ledger. Each effect is
  idempotent (a rename whose source is gone and whose target exists counts
  as done; a rename never replaces an existing file, and a target that
  exists while the source also exists is an engine error that becomes
  `human/stuck`, never an overwrite): adopting the current hash, archiving an archived step or
  writing the same question changes nothing; a commit that finds nothing to
  commit succeeds. Every ledger effect carries a key `<Pass>/<n>`; a line
  that helper code writes during an effect gets `<effect key>.<j>`. n
  counts the ledger effects since `Pass` last moved on. `Pass` moves on
  at the pass's last save, and at any earlier save of the pass that
  follows keyed effects (the auto loop's mid-pass saves); the save before
  `Decide` leaves it alone. The ledger writer skips a key it already
  holds. A replay after a crash starts from the last saved `Pass` and runs
  the same effects in the same order, so it gets the same keys.
  Limit: a rename collision that turns into `human/stuck` keeps `Pass` where
  it was, so a replay after the person answers can reuse keys of the lines
  that collided. The ledger writer then skips a line whose key it already
  holds, so a reused key with different text is dropped silently. Only a
  collision with a changed effect list after the answer reaches this.
- A rename collision inside `done`'s chart pass loses no result: `done`
  saves the record first, with a save that does not move `Pass`, then runs
  the pass. On the collision it saves nothing more: every in-memory change of the pass (chart, records, archives) is dropped; it prints a warning and returns success. The next `next` replays the pass
  (the crash-replay path) and turns the collision into `human/stuck`.
- When a pass's effects include an adoption, the engine reloads the
  adopted plan and runs `Decide` again before it marks any step running;
  only the second decision is printed (I26).
- The engine saves `Config`, `Seen`, `Pass` and the records in one atomic
  write under `engine.lock`. A crash between effects and the save replays
  the comparison and the effects on the next pass, with the same `Pass`
  and so the same ledger keys; a crash-replay test proves the second pass
  ends in the same state and ledger.
- `graph.Decide(in)` keeps its signature. It returns `Done` without
  running the chart when `Run.Finished` is set or `main.finished` is
  active. Otherwise it runs the chart pass (S17.3 order). It writes the
  chart into `in.Run` in memory; `check` never saves it. The fuzz
  `Machine` seam does not change.
- Each finished record is applied once per chart. `graph.Apply` (called by
  `done` and job collection, as today) fires the item and parent rows on
  `step-done` and records what needs the parsed report: counters,
  `FixWaves`, finding and wave entries with ids. `Decide` fires the
  run-level `step-done` rows for every done record not yet in `Seen.Done`,
  then adds it there, and fires the condition events of S17.3 on item and
  parent instances. Run-level actions never repeat an `Apply` counter.
- `graph.Input.Plan` is the adopted plan (the latest plan copy; when no
  copy exists, the text among the live file, HEAD and `BaseCommit` whose
  hash is `PlanHash`), so a held or invalid edit never schedules. When no such text exists, the adopted text is unknown: PlanFacts.AdoptedUnknown is set, Input.Plan is the live file, and plan-edited fires as structural while the live hash differs from PlanHash (today's drift behaviour). Outside a hold this adopts in the same pass, before any step is marked running (I26). While plan.reviewing or plan.editing holds the edit, or while the live file is invalid, Input.Plan is that live text: the one exception to the rule above. The adoption writes the copy, so this happens at most once.
  `graph.Input` gains the plan facts (the live plan parsed, its hash and
  problems; the proposed plan of the latest plan-review attempt, parsed,
  hash, problems), `Input.Head` (HEAD's commit) and `Input.ScopeTrees`
  (the tree of each stamped step's scope).
- Phase entry and exit go to the ledger (`phase` events), and the run
  summary prints the time spent per phase (G62, ledger part).
- Dispatch facts (F47, D20). The active harness is `cfg.Harness` (as
  `next` uses for the agent type). Where the active harness's adapter declares
  the `pre-tool-agent-call` hook feature (S5), its pre-tool hook on the
  agent tool writes a dispatch fact for the step on the prompt's first
  line, with the harness name. `spindle check` blocks a turn end while an
  issued agent step has no dispatch fact, only when the active adapter
  declares that feature and a fact of this run was written by that
  harness; never for controller-role steps (`task-<id>/replan`) or resumed
  steps (`Resume` set: the harness resumes them without its agent tool).
  `spindle wait`'s read-only evaluation never increments the counter.
  `cfg.Harness` is configuration, not the session's harness: a Codex
  session in a repo configured for Claude Code can still be blocked, at
  most twice per step. It blocks at most twice per step, counted in
  `<run dir>/dispatch/<file>.blocks` (the only file `check` writes, as
  S6.3's counter, and only for a step it blocks), then a ledger note at the next pass. A pre-tool hook
  fires before the harness's permission decision, so a denied agent call
  can leave a fact; the agent deadline chase covers that step.

### S17.9 Gap map

| Gap | Row or leaf | PR |
|---|---|---|
| F39 answer choice ignored; stale question reused; ask/done file flags | S17.5 engine questions | chart-1 |
| F40 escalation by count | S17.5 convergence, ceiling on every wave path | chart-1 |
| F41 `tests` as a list | report parser (S17.11) | chart-1 |
| F42 open minors | `RunState.Findings`, `finish merged` refusal | chart-1 |
| F43 `alive_job` flake | fixed in PR #9 | done |
| F44 post-gate re-review scope | S17.5 `finishing` rows, first-parent and remerge diff | chart-1 |
| F45 `fixed` without a change | S17.4 refusal, proposed plan | chart-1 |
| F46 agents end the turn with a queued job | `spindle wait` and writer cap (B0+, PR #9); one implementer template line | chart-1 (template line) |
| F47 undispatched running step | S17.8 dispatch facts, D20 | chart-1 |
| F48 additive files drop results | S17.4 `files-added` (grantable files) | chart-1 |
| F49 verified fixes listed as findings | reviewer templates | chart-1 |
| F50 bookkeeping fixes re-reviewed | S17.4 `bookkeeping` rows | chart-1 |
| F51 per-file leaves break the package | writing-plans skill, plan-reviewer template | chart-1 |
| F52 linters only at the gate | scoped gate commands (S17.7, S17.11); closed for this repo once the controller adds `scoped` to the `check` gate after chart-1 lands (the current binary rejects the key) | chart-1 |
| F53 YAML front matter | report error with a TOML skeleton | chart-1 |
| F15 plan-review report overwritten | S17.2 `plan.reviewing` entry, D33 | chart-1 |
| F21 result dropped for a grown file list | S17.4 `files-added` | chart-1 |
| G3, G31 | S17.4 refusal | chart-1 |
| G4 | S17.4 cap row | chart-1 |
| G22, G48 | S17.4 episodes; adoption once at `edit-step-done` | chart-1 (G22 fully with chart-2 split-without-review) |
| G24, G51 | S17.4 `editing`, `planfile`; S17.3 event order | chart-1 |
| G56 | no change, no event; kept replan | chart-1 |
| G62 | phase ledger and summary; status display | chart-1 (ledger), B1 rest (status) |
| G66, G69 | S17.6, `main.finishing.dirty` | chart-1 |
| G27, G33 (parent checks re-issued) | S17.7 parent chart | chart-1 |
| check-ask-finish | S17.6 | chart-1 |
| G44 (scoped re-review) | S11.2 | chart-2 |
| G11 (held writers) | S7.1 `held` | chart-2 |
| G23, G59, G60, G61, G65, G71, W1-a, W1-N1, W1-N3 promotion | S11.4, S11.5 attribution and grants | chart-2 |
| G21, G49, F4 (size promotion) | S8.1 promotion triggers | chart-2 |
| P6, S1.1 `plan/fix`, S1.2 `sync` | S1 | chart-2 |
| G64 (progress) | status | B1 rest |
| G67, G73-G75, F28 | finishing steps, conflict check | forges |

### S17.10 Pinned outputs

- The `next` goldens (`internal/engine/testdata/golden`) and the stall
  expectation files do not change, `plan-drift/expected.txt` included
  (D33). No fixture is edited; schema-1 fixtures load through recovery.
- Engine tests that change because the spec asks for it:
  `internal/engine/multiwave_test.go` `TestRetriedBlockedWaveCommitsAgain`
  gives its `human/fix-waves` question options `action = "wave"` and
  `action = "abandon"` (a red gate is among the causes there); its flow is
  unchanged (the blocked wave's re-reviews and commit run, the gate fails,
  then the question), and its `choice = 1` is `wave`, so the retried
  `final/fix-1` follows as today; `internal/engine/d2_test.go`
  `TestReplanArchivesRunningPlanReview/running` sets up the D2 case with a
  plan review that runs when the replan starts (an edit during the replan
  is now held and starts no review, S8.7), and the review after the
  replan is a new record at the next attempt (D33, change of 2026-12-28)
  whose archived predecessor's files were renamed; the subtest also asserts that the edit made during
  the replan emits no `plan-review` and logs no `plan-drift` before the
  replan's `done`; `internal/engine/pass_gaps_test.go`
  `TestPassGapsParentCheckCollectedWithBrokenPlan` expects the `plan:`
  note for the broken live plan, and `human/plan-errors` only when no
  other step is ready (D24), and keeps its gap-57 scope and re-issue
  assertions; the engine fuzz backend
  (`internal/engine/fuzz_backend_test.go`) asks a step that has actions
  with options that carry them; `internal/engine/schema_start_test.go` and
  `internal/state/schema_test.go` use schema 3 as the unknown schema;
  `internal/config/config_test.go` expects `fix_wave_ceiling = 5`.
- The graph tests and the fuzz World pass no live plan facts, so they
  never fire `plan-edited`; the region tests of the `plan` regions and the
  engine tests carry that coverage. The graph tests that set
  `Input.PlanErrors` ("plan errors stop everything", `TestDecidePhase`
  "plan errors") keep their meaning (S17.8).
- The graph tests keep calling `Decide` and run against the chart from the
  switch on. Their config sets `MaxFixWaves` (the Go field keeps its name)
  to 3, so the ceiling keeps their expected ids. Any other changed
  expectation is a defect unless a decision here names it.
- `known-failing.txt` loses `check-ask-finish` in the leaf that fixes it.
  W1-a, W1-N1 and W1-N2 stay (chart-2, and W1-N2 needs a replay). Since
  2026-12-28 W1-N1 is split by the leaf that wrote the pending path: what the
  dropped leaf wrote is W1-a, declared or not, and what an open leaf wrote
  undeclared is `undeclared-orphan`. What an open leaf wrote and an edit then
  gave to a leaf that lost it before it started is `handed-orphan`.
- `docs/diagrams/item-lifecycle.d2` changes (the new item rows; it is the
  diagram golden of `TestItemLifecycleD2Golden`), and
  `docs/diagrams/run-chart.d2` and `docs/diagrams/parent-lifecycle.d2` are
  new.
- The graph test helpers that edit records by hand (`put`, `setItem` in
  `internal/graph/helpers_test.go`) clear `in.Run.Chart`, so the next
  `Decide` recovers (D29). `Findings` and `Waves` live outside `Chart`, so
  the minor tests keep their data.
- Test changes ruled after the switch (task 5.2 triage, 2026-12-14):
  `internal/graph/w1_test.go` `TestFixWaveCapIsMaxFixWaves` clears
  `in.Run.Chart` after it sets `FixWaves` by hand (D29);
  `internal/fuzz/oracle` `finalBlockers` accepts a current failed final
  review once a `human/fix-waves` `stop` answer (or `accept` with no
  action) ended after it and no critical or important finding is open
  (S17.5; the ledger's `accepted` state shows it, since a later answer about
  a red gate replaces the answer record); a red gate is never accepted; `internal/engine/chart_test.go`
  `TestRunEffects*` keep the stored chart and its `Pass` and expect keys
  relative to it, since `Decide` now writes keyed phase lines (S17.8); the
  replay test calls `next` once to settle before it reads the base `Pass`,
  since the planning-exit pass moves `Pass` twice;
  `internal/engine/engine_test.go`
  `TestReplanArchivesConsultantAndContextRecords` reaches its second
  replan through the consultant's `replan` result, not by setting
  `Items.Replan` by hand (S17.7); `internal/engine/record_minors_test.go`
  `TestStalePlanReviewClearedByNewReview` sets up the D2 case as
  d2_test's `running` subtest does (S8.7) and keeps its `StalePlanReview`
  and stray-result assertions; `internal/engine/w1b_test.go`
  `TestW1bKeptFileLeavesKeptWhenAnotherLeafDeclaresIt` and
  `TestW1bClaimantAlreadyWrites` finish the plan review that their first
  edit starts before they make the second edit (S17.4 holds it);
  `internal/engine/fuzz_test.go` `engineSeeds` is re-measured (the fewest
  seeds that hit drop, narrow and undeclared on the chart).
- The differential fuzz (5.7) treats the S17.5 `stop` path as an intended
  divergence: legacy blocks gates after a failed final review that a
  `stop` answer accepted; the chart runs them.

### S17.11 Config and formats

| Key or format | Change |
|---|---|
| `[thresholds] fix_wave_ceiling` | new, default 5: a ceiling on fix waves when every wave converges; a stalled wave escalates earlier. `max_fix_waves` is ignored with a warning naming `fix_wave_ceiling` (its meaning changed; the value does not carry), as `max_diff_lines` → `review_diff_lines` (D13) |
| `[[gates.<class>]] scoped` | new, optional: a command template with `{dirs}` (the shell-quoted `./`-prefixed directories of the leaf's files, or of the parent's leaves). The code check runs `<test> && <scoped>` for each gate of the files' classes that has one; the parent check likewise. `{dirs}` is the directories of all the leaf's files for every scoped gate, whatever class the gate is in, so a per-class template must accept the directories of other classes. Unset: commands unchanged, so goldens hold. A value without `{dirs}` is a config error |
| question option `action` | new, optional string (lower-case letters and `-`); required for steps with actions (S17.5) |
| report `tests` | a string or a list of strings (joined with `; `) |
| report front matter errors | a missing or unparsable front matter prints a TOML skeleton for the role: `+++`, the keys the role must give, the allowed statuses, `+++` (F53). YAML front matter is named: `front matter is YAML; use TOML between +++ lines` |

### S17.12 Decisions

D1. Decision: a hand-rolled kernel in `internal/chart` (recommended).
Alternatives: `qmuntal/stateless`; `looplab/fsm`. Reason: the run chart
needs orthogonal regions, a persisted multi-state configuration and a pure
step function. `stateless` stores one current state through its storage
callbacks and has substates but no orthogonal regions; `looplab/fsm` is
flat. Roadmap §6.2 already sized a hand-rolled kernel at 300-400 lines.

D2. Decision: SCXML-style selection, inner transitions first, guards read
the configuration at the start of each microstep (recommended).
Alternatives: outer first (STATEMATE priority); a flat event-to-row map.
Reason: a substate overrides its parent's row (`editing` holds
`plan-edited` without a guard on every parent row); UML 2 also gives
substates priority.

D3. Decision: orthogonal regions in chart-1: `run` = `main` ‖ `plan` ‖
`planfile` ‖ `plancommit` ‖ `liveness` (recommended). Alternatives:
kernel support only, regions in chart-2 (bug-classes §3.4); the S14 layout
with `plan` inside `executing`. Reason: regions are part of the user's
binding requirement, which supersedes roadmap §7.3 ("regions only if
evidence") and stage 7's optional status; the adoption hold (G24, G51),
the invalid-edit note, the plan-commit failure and `human/stuck` with an
exit (G66, G69) each need their own region.

D4. Decision: the `plan` region sits at run level, not inside `executing`
as S14 drew it (recommended). Alternatives: S14's layout plus a separate
`planning.reviewing` and a rule for edits during `final`. Reason: plan edits
and adoption holds happen in every phase; one region gives one rule. S14's
`planning.reviewing` becomes a wait on `In(plan.approved)`.

D5. Decision: `ItemState.Phase` is stored; `PhaseOf` survives only in
recovery. The fuzz property test checks the stored phase against the phase
`Recover` stores on a copy of the run with no chart (`PhaseOf` plus the
cap-spent rows, S17.8) after each `Apply`, for items that no `Decide`-fired
row (`dispatch`, `check-stale`, `review-stale`, `step-lost`, `context-cap`,
`cap-again`, `answered`) moved since their last `Apply`; an item whose step a
chase stopped is exempt until its next `Apply` (the archive lands between
passes; `step-lost` fires at the next `Decide`); the check stays in `TestGraphProperty`
after the differential test is deleted (recommended). Alternative: keep
deriving the phase. Reason: derivation is the K1 root cause.

D6. Decision (recommended, pending user review; U1): state schema 2;
schema-1 states are upgraded in place on their first save, after a
`state.schema1.json` backup; the new binary writes its version in
`RunState.Writer` and names it when it refuses a newer schema; install the
chart binary only when no other run is active. Alternatives: upgrade with
no backup (a rollback bricks the run); runs keep their schema (recovery
becomes a permanent derived-state engine, against S0.1). Reason: older
binaries must refuse, fixtures must load, and a rollback stays possible.

D7. Decision: pure chart actions plus engine-run idempotent effects, with
keyed ledger effects and commits that accept "nothing to commit"
(recommended). Alternative: actions that do I/O. Reason: the graph package
stays pure, the fuzz World runs the same chart, and crash replay is
testable.

D8. Decision (recommended, pending user review; U8): the PR #9 step-id
constructors and parsers are A1; no named `StepID` type. This changes
roadmap §6.2 stage 2. Alternative: a `StepID` type through state maps and
records. Reason: large churn, no bug class removed, and the printed ids
must not change.

D9. Decision (recommended, pending user review; U8): A4 is met by the new
chart enums (states, run events, effect kinds, change kinds); run mode,
outcome and the auto routine stay plain strings. This changes roadmap
§6.2 stage 2. Alternative: named types for them. Reason: retyping
`RunState.Mode`, `Outcome` and `Action.Auto` breaks callers in `metrics`,
`status`, `engine` and `fuzz` that pass them as strings, for no bug class.

D10. Decision: `fixed` is accepted with a proposed plan or a live edit;
the proposed plan wins, and an overwritten live edit is saved and logged
(recommended). Alternatives: proposed plan only (S11.1 as first written;
breaks `TestStallPlanReviewFixedBounded` and today's controllers); print an
apply step. Reason: the refusal on no change closes F45, G3 and G31 either
way; the template moves reviewers to the proposed plan.

D11. Decision: `bookkeeping` means the plans differ only in task
`produces` and `consumes` lists and the shared-symbols table rows; it is
adopted without review for reviewer fixes and controller edits alike
(recommended). Alternative: prose changes count too. Reason: F50 asks for
exactly this; a prose fix changes what implementers build and keeps its
re-review.

D12. Decision (recommended, pending user review; U4): a `files-added`
change is adopted without plan review only when every added file meets the
S11.4 grant cases (a `tests`-trait file, or a file in a directory of the
task's declared files; no other unfinished leaf declares it; no `schema`
trait); any other added file is treated as structural. A step's result is
dropped only when the task's files no longer cover its scope. Changed by the
user on 2026-12-28: a kept review result does not cover an added file. When the
commit would take a file or a content that the review was not shown, the review
runs again (S11.5).
Alternative: every files-added change without review. Reason: it matches
the 2026-12-13 user decision on grants; F48 and F21 added files in the
task's own package, so both stay fixed.

D13. Decision (recommended, pending user review; U3): escalate on the
first stalled wave; minors-only waves never stall; a new key
`fix_wave_ceiling`, default 5, bounds every path into a wave (reviews and
gates); `max_fix_waves` is ignored with a warning. Alternatives: keep
`max_fix_waves` with default 10; keep it with default 5. Reason: each wave
costs a strong-tier final review; the old key's meaning changes, so it
gets a new name as `max_diff_lines` did; 5 is a first guess to revise from
the wave counts the phase ledger records. The reviewer recommended the rename and left the
number to the user; 5 is this draft's pick, within the reviewer's "5 or 6"
first guess.

D14. Decision: a red gate with a log is granted whenever its scope tree
changed since its last failure; it stalls on an unchanged scope tree; a
red gate with no log stalls on its second failure (recommended).
Alternatives: identity `gate/<name>` (this repo has one gate, `check`, so
any second red run with a new cause would escalate: the F38 incident
again); a fingerprint of the failing log lines (log text varies). Reason:
a log is a clear cause (F40); an unchanged scope tree proves the wave did
nothing for the gate.

D15. Decision: finding ids are the reviewer's echoed `id`, else
`<step id>__a<attempt>#<n>`; re-review briefs list open ids (recommended).
Alternative: `<step id>#<n>` (collides across attempts and stalls every
re-review); a hash of path and summary (summaries are reworded). Reason: a
missed echo counts as a new finding, which only grants a wave under the
ceiling.

D16. Decision: answer actions on question options, an engine-written
question for `human/fix-waves`, and an `ask` lint; `stop` maps onto the
existing `accept` path (recommended). Alternatives: map the choice number
(the F39 bug); engine-only questions with no controller override. Reason:
the meaning of an answer must not depend on option order written by the
controller, and today's accept path stays the one way minors are
accepted.

D17. Decision (recommended, pending user review; U2): `stop` accepts the
open findings and minors only; when a red gate is among the causes, the
question offers `wave` or `abandon`, never acceptance. Alternatives:
accept red gates too (contradicts core §3.4, S3 `verify` and the fuzz
invariant "the run never finishes with a red gate"); a per-gate accept
recorded in the PR body and evidence. Reason: core §3.4 holds by
construction.

D18. Decision: a per-finding ledger in `RunState.Findings` (outside the
chart); `done finish merged` refuses open minors; `abandoned` is always
accepted (recommended). Alternatives: keep the report-path list; keep the
ledger in `Chart` (lost on every recovery). Reason: the user rule (every
minor fixed in the PR) needs a check, waves need ids, and abandoning must
never need fixes.

D19. Decision: a re-review after the gates passed covers the branch's
first-parent commits since `GatesHead`, with merge commits shown as their
`--remerge-diff`; before that, whole-branch scope (recommended).
Alternatives: a plain `GatesHead..HEAD` diff (reviews the whole trunk delta
of a merge); S1.2's patch-id staleness rule. Reason: S1.2 is chart-2; this
covers F44's hand merge now and reviews only what the branch did.

D20. Decision (recommended, pending user review; U9): dispatch facts come
from the pre-tool hook on the harness's agent tool (Claude Code: an
`Agent` matcher running the existing `check-shell`, which writes the fact
and never denies). `spindle check` blocks a turn end at once while an
issued agent step has no fact, only on a harness whose adapter declares
`pre-tool-agent-call` and after that harness wrote a fact for this run;
never for controller-role or resumed steps; at most twice per step.
Alternatives: the `SubagentStart` hook (whether its Claude Code payload
carries the prompt is UNVERIFIED); a timer with a new `dispatch_minutes`
key. Reason: the `Agent` matcher and its `prompt` input are researched
(harness-facts 2026-12-13); the harness scope keeps a run that moves to
Codex or agy unaffected once its config names that harness (until then
the cap bounds the cost: at most two blocks per step); the cap removes the
lock-in risk; no new command
and no timer.

D21. Decision: optional `scoped` gate commands with `{dirs}` (recommended).
Alternatives: run the full gate in every code check (slow on a shared
host); hard-code a linter. Reason: core stays stack-agnostic; the repo
opts in.

D22. Decision: report errors print a TOML skeleton; `tests` takes a list
(recommended). Alternative: parse YAML front matter too. Reason: one
grammar; the skeleton fixes the mistake on the agent's next try.

D23. Decision: during a whole-plan review, started items continue and
unstarted ones wait (recommended). Alternatives: block every item (today);
the S11.2 affected-task scope now. Reason: core §3.3 already says a
started leaf runs through review and commit; chart-2 narrows the wait to
affected tasks in the same region.

D24. Decision: an invalid edit is not adopted (`planfile.invalid`);
`human/plan-errors` appears only when nothing else can run (recommended).
Alternative: today's immediate `human/plan-errors`. Reason: S8.7; chart-2
swaps the human step for `plan/fix`.

D25. Decision (recommended, pending user review; U6): the chart-1 /
chart-2 split of the staging list above; orphan files, the S8.1 promotion
triggers, `held`, grants, `report/<step>`, `plan/fix`, `sync` and scoped
review go to chart-2, and W1-a and W1-N1 leave chart-1's acceptance.
Alternatives: all of S14 in one PR; pull `held` (G11) into chart-1.
Reason: the `human/orphan-files` answer needs the K2 attribution design,
which does not exist yet, and chart-1 stays within the 40-leaf limit.

D26. Decision: phase times go to the ledger and the run summary; the
status display waits for B1 rest (recommended). Alternative: a status line
now. Reason: status goldens are pinned.

D27. Decision: `graph.Decide` stays the entry point and becomes the chart
pass; the old implementation is renamed `DecideLegacy` for the
differential fuzz and then deleted (recommended). Alternative: a new entry
point and rewritten graph tests. Reason: the graph tests keep calling one
name.

D28. Decision: chart-1 is 35 leaves; no cut (recommended). Alternative:
split the run chart into two PRs. Reason: within the 40-leaf limit.

D29. Decision: graph tests that edit records between `Decide` calls get a
recovered chart each time (the helpers clear `Chart`) (recommended).
Alternatives: rewrite the graph tests as event scripts; let `Decide`
re-apply hand-put records (it would repeat `Apply` counters the tests
already set). Reason: those tests then pin recovery plus the activities,
which is the emission oracle; the transitions are pinned by the chart and
region tests, the engine tests, the goldens and the differential fuzz.

D30. Decision: run-level rows fire in `Decide` from the done-record diff;
item and parent rows fire in `Apply` on `step-done` and in `Decide` on
condition events; report-derived data stays in `Apply` (recommended).
Alternative: `done` fires every chart event. Reason: the fuzz `Machine`
seam and the World keep their two calls, a record put by any path is seen
exactly once, and `Decide` needs no report parsing.

D31. Decision: conditions are level guards and only occurrences are
events; `plan-edited` is the one level-triggered fact event (recommended).
Alternative: edge events against `Seen` for every fact. Reason: an
edge-triggered held edit is lost when the hold ends (review C2), and a
result already stale at recovery never fires (C7).

D32. Decision: plan-commit failure, the invalid-edit note and the plan
review each get their own region (`plancommit`, `planfile`, `plan`)
(recommended). Alternatives: one `plan` region with a `commit-failed`
state and shallow history; `invalid` as a `plan` state. Reason: a commit
failure or an invalid edit must not drop the review state (review I1, C1),
and separate regions need no history states.

D33. Decision (recommended, pending user review; U7): a new plan-review
episode removes the previous episode's finished record (as today's drift
does) after renaming the brief and report files of every attempt of that
episode to `<name>__e<episode>`; a running one interrupted by a replan
is archived with its files renamed to `<name>__e<episode>i<k>` (k counts
the episode's interruptions), so a resumed episode's later rename never
targets them; a rename never replaces an existing file (D2). A new episode of
a run whose plan reviews were never interrupted starts at attempt 1 and reuses
the plain paths; no report is overwritten. Change of 2026-12-28 (pending user
review): after a review that a replan archived while it ran, the attempt
number goes on, in the resumed episode and in every later one, since the
archived record stays. So no later review reuses the report path of an
interrupted agent, which can still write its report there; with a reused
attempt `done plan-review` took that report, on the old plan, as the result of
the new review (core spec §3.6 rule 4). `done` also refuses every `--file` in
the run's reports directory but the report of the running attempt: the plain
and the episode names of earlier attempts, the report of another step, and a
link to one of them.
Alternative: continue attempts across episodes
and change `plan-drift/expected.txt`. Reason: it closes F15 and keeps the
pinned stall expectation unchanged.

D34. Decision: after an adoption the engine reloads the plan and decides
again before it marks any step running (recommended). Alternative:
schedule on the old plan for one pass. Reason: `next` must never issue a
step for a task the new plan removed or reshaped.

D35. Decision (recommended, pending user review; U5): parent tasks get a
parent chart in chart-1 (states, rows, activities); control steps stay a
`run` activity as a recorded exception until the job-lifecycle PR (A2).
Alternative: keep `parentDone()` as an activity until chart-2. Reason:
the user's requirement that every engine behaviour be chart rows; parent
checks caused the G27 and G33 stalls.
