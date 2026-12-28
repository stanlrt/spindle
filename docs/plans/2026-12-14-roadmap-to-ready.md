# Roadmap to ready

Date: 2026-12-14. Branch at time of writing: `feat/engine-core` (W1 round 3 in
progress, W4 open).
Inputs: spec `docs/specs/2026-12-13-spindle-design.md` (§5, §9, §10, §13, §14),
plan `docs/plans/2026-12-13-engine-core.md`, ledger `.superpowers/sdd/progress.md`,
`.superpowers/sdd/refactor-report.md`, `.superpowers/sdd/fix-waves.md`, the
review files in `.superpowers/sdd/`, and `docs/bench/2026-12-13-engine-core-run.csv`.

## 0. Summary

1. Finish the engine-core branch with no new scope (W1 round 3, the shrunken
   W4, the final gate, merge).
2. Then run two small PRs in parallel. They touch disjoint files:
   - **fuzz**: the invariant fuzzer against the current engine, behind a
     small adapter seam that the rewrite reuses.
   - **claude-code-min**: 8 templates (most ported from the fork), 3 skills
     (using-spindle, the spindle loop, writing-plans), and Claude Code wiring
     (Stop, PreToolUse and SessionStart hooks, statusline, a build-from-source
     install script).
   This is milestone **R1: usable on Claude Code**.
3. Spindle drives the statechart PR itself (dogfooding). It uses a binary
   pinned to `main`, never a binary built from the tree under rewrite. Every
   stall that dogfooding finds becomes a fixture the rewrite must pass.
4. Stage the statechart. Build the kernel with the typed ids and enums
   (A1/A4), then the run-level chart with the existing item table nested
   under it. Add orthogonal regions only if the fuzzer shows they are
   needed. Move A2 (job lifecycle, kill code) to its own human-reviewed PR
   after ready.

Items 2 (fuzzer as its own PR) and 4 (staged scope, A2 split out) revise
the user's DECIDED next PR in `refactor-report.md`. They are open decisions
7.2 and 7.3, not settled changes.
5. Finish with the GitHub and `none` forge adapters, then Codex and agy.
   This is milestone **R2: ready**. Defer the rest of order-of-work steps 4–8
   past ready: executors other than shared tree, the other forges and
   harnesses, signed releases, estimates, the rest of bench, UI tiers 1–2,
   automated legacy removal, and the archive.

## 1. Where things stand

- Engine core: 24 packages. Production plus test lines: graph 4.7k (2.6k
  test), engine 6.6k (3.5k test), jobs 7.7k (3.9k test). Also 11 stall test
  functions (`internal/engine/stall_test.go`) over 13 fixture directories
  (`testdata/stalls/`), and 11
  golden `next` transcripts (`testdata/golden/plan-*`, `quick-*`). There are
  no fuzz tests yet.
- The engine prints a template name (`template: implementer`), and briefs
  are generated. The repo has no `skills/` or `templates/`. Graph code names
  these templates: implementer, fixer, plan-reviewer, task-reviewer,
  final-reviewer, refactor-reviewer, plan-consultant. Add `question.md`
  (§5.6), for 8 templates in total.
- The forge is not needed to finish a run. The finish step is `spindle done
  finish merged|abandoned` (`quick-6-finish.txt`). CI watching and PR
  creation are not in the engine yet.
- Not built yet: rulings classification (§4.7, so an unclassified ruling
  asks the human), `spindle init`, the installer, harness adapters, forge
  adapters, the hook that calls `check-ask`, the statusline wiring, and a
  run-state schema version.
- Current fallback: the user's work still runs on the `superpowers-custom`
  fork until R1.

## 2. Evidence from this run

### 2.1 Token data (CSV): a floor, not a total

The CSV covers only the 15 tasks that started on Haiku (1–12 and 15–17). It
has no rows for Tasks 13, 14 and 18–20, for F1–F19, for W1–W3, for spec
reviews 2–5, for the decisions review, or for the final reviews. Those are
the costly, Sonnet- and Opus-heavy half of the run. The measured 3.82M
tokens is therefore a floor. The figures are cumulative tokens (most of them
are probably cached input), not cost.

| Bucket (CSV) | Tokens | Share |
|---|---|---|
| Haiku implementers (25 runs, about 71k each) | 1.78M | 47% |
| Opus task reviewers (27 runs, about 55k each) | 1.48M | 39% |
| Opus plan reviewer (3 runs) | 0.30M | 8% |
| Sonnet fixers after escalation (4 runs, 53–69k each) | 0.25M | 7% |

Haiku-start outcomes (n=15):

| Outcome | Tasks | Mean tokens per task (implementation and review) |
|---|---|---|
| Passed the first review | 3, 6, 7, 8, 9, 12, 16 (7) | 184k |
| Passed after 1 resumed fix round | 2, 4, 5, 17 (4) | 217k |
| Escalated to Sonnet | 1, 10, 11, 15 (4) | 340k |

The tasks that passed first were ports and pure functions (review package,
brief, batches, stamping, path classes, bench). Risk tags did not exist for
Tasks 1–17, so any tagging here is after the fact. Tasks that would carry
`concurrency` or `process-control` (10 run-state locks, 11 jobs) escalated 2
of 2. Tasks that would carry `parsing-semantics` (1 glob, 4 plan parser, 17
report schema) split: Task 1 escalated, and Tasks 4 and 17 passed after one
round. Task 15 (history paths) escalated with no obvious tag. A fresh Sonnet
fixer after escalation was cheap: 53–69k tokens and 3–8 tool uses. Its first
round passed in 3 of 4 cases (Tasks 1, 15 and 11; Task 10 took two).

### 2.2 Sonnet-start outcomes (ledger, hard modules)

These counts come from the ledger lines. The CSV has no rows for them. In
the ledger, "clean after N rounds" means N fix rounds (compare Tasks 2 and 4
with the CSV).

| Item (Sonnet start recorded) | Fix rounds | Opus writer needed? |
|---|---|---|
| Task 13 graph | 1 | no |
| F12 tree RSS | 1 | no |
| Task 18 admission | 2 | no |
| F16a tags and kill | 2 (safety) | no |
| Task 14 engine | 2 | yes (round 2) |
| F18 per-leaf readiness | 2 | yes (round 2) |
| F16b reaper | 2 | yes (round 2) |
| F16c systemd scope | 2 | yes (round 2) |

Not in the count: F14 and F17 (start tier not recorded, 1 fix round each,
no Opus) and W1 (a fix wave, not a task; it needed an Opus round 3).

Of the 8 recorded Sonnet starts, none passed its first review, 4 passed with
Sonnet fix rounds, and 4 needed Opus. Add W1, and 5 items needed Opus. Each
Opus case first spent one more Sonnet fixer run and one more Opus re-review
that failed again. From the CSV per-run averages, that costs about 120–200k
tokens per case. All 5 sat in `internal/engine`, `internal/graph` or
`internal/jobs`.

Three of the 5 Opus cases were cross-level graph or engine bugs: Task 14
(archived records shown as running), F18 (scheduler holds and stalls) and W1
(inheritance after drop). Two were OS-layer bugs in jobs: F16b (darwin
`listBelow`) and F16c (self-freeze). The statechart helps with the first
three only.

### 2.3 Reviews

- Task reviews paid off. 8 of 15 Haiku tasks had findings on the first
  review. Review cost is high: Opus review tokens are 84% of Haiku implementer
  tokens. Reviewers also re-ran tests. For example, `f-batch2-review.md` ran
  `go test` on 4 packages and 6 importers. §4.8 says to re-read evidence
  instead, so these runs cost tokens and machine load.
- Combined reviews of small items paid off. 4 reviews (`f-batch1..4`, 678
  lines in total) covered about 11 follow-up items (F2–F11) and found the one
  real Important issue (F8, a lost `Ensure(main)` call).
- Spec and plan reviews found real issues every time. Ledger counts: plan
  review 3C/11I, decisions review 2C/8I, spec-review-2 9I, spec-review-3
  3C/6I, spec-review-4 0C/11I. Spec-review-5 was a narrow verify; its count
  is not in the ledger. Spec-reviews 2 and 3 followed mid-run user decisions
  (risk tags and the installer; the non-blocking ask and process tagging).
  Spec-review-4 reviewed the application of review 3, and spec-review-5
  reviewed the application of review 4. Review 4 still found 11 Important
  issues. Most sat in the applied edits (process-tagging signatures, the
  spare list, the sweep) and in the new F18 design. Two lessons follow:
  - Each mid-run decision starts an apply, review and verify cycle.
  - The people applying the edits introduce defects, so the narrow verify
    pass earns its cost.
  F1–F19 (19 follow-up items) came largely from that churn.
- The final reviews found 1 Critical that process should have caught.
  `check.sh` had been red since Task 17 (the exhaustive linter), and nobody
  ran it per batch. The refactor review found 15C/13A. Most of it was shared
  vocabulary re-declared by independent tasks: step-record states, job
  states, phases, exit codes, the archive marker, atomic write, TOML error
  mapping.

### 2.4 Incidents

- A test leaked an orphan `sleep` that inherited the fd of
  `/tmp/go-heavy.lock`. The machine-wide Go lock was blocked for 12 minutes.
  The fix is CLOEXEC in TestMain plus a survivor check, which is now in
  `framing.md`.
- An agent left a lingering shell (Task 16).
- A blocking question gave an 8-hour gap. Spindle now has a non-blocking
  `ask`, but no harness wiring yet.

## 3. Recommended order, with rough effort

Effort scale, anchored on the measured floor above: **S** is under 0.5M
tokens and a few hours. **M** is 0.5–1.5M tokens and about half a day to a
day. **L** is 1.5–4M tokens and 1–3 days. These are guesses scaled from
2.1 and 2.2, not predictions.

| # | Work | Effort | Depends on | Runs on |
|---|---|---|---|---|
| 0 | Finish engine-core: W1 round 3, W4 (shrunken), final gate, merge | in flight | – | fork flow |
| 1a | **fuzz** PR: adapter seam and invariant fuzzer against the current engine | S | 0 | fork flow |
| 1b | **claude-code-min** PR: 8 templates, 3 skills, CC plugin and hooks, statusline, build-from-source `install.sh`, run-state `schema` field with refuse-on-mismatch, idle-job alert (no CPU and no output for N min sets a `status.json` alert naming what the job waits on) | M | 0 | fork flow, parallel with 1a |
| R1 | **Usable on Claude Code**: install the pinned binary; one quick-mode shakedown run | S | 1a, 1b | spindle |
| 2 | **statechart** PR, staged (section 6) | L | R1 | **spindle** |
| 2b | **skills-rest** PR: brainstorming, finishing, debugging and TDD ports | M | R1 | spindle, separate worktree, parallel with 2 |
| 3 | **forge-github** PR: GitHub and `none` adapters (PR from template, CI by SHA, comments), wired into finishing | M | 2b | spindle |
| 4 | **harness-codex-agy** PR: adapters, installer routes, hooks or fallbacks, minimal `spindle init` (gates detection), smoke tests, enable Codex nested subagents (`max_depth = 2`: per-invocation `-c` override where spindle starts Codex, else the narrowest Codex config scope with a printed notice and a `doctor` revert; verify project-scope support first; bench token cost vs context saved) | M–L | 2, 3 | spindle |
| R2 | **Ready**: Claude Code, Codex and agy; GitHub; shared tree | – | 4 | – |
| 5+ | Post-ready (section 5) | – | R2 | spindle |

### Why this order

- **Skills can run in parallel with the rewrite.** Skills and templates
  depend on the external contract only: the `next` and `done` text, the
  step-id strings, the statuses, the report front matter and the `ask`
  schema. The goldens already pin all of it. A1 (typed step ids) changes the
  internal representation, not the printed `task-1/implement` strings. Make
  that a hard rule of the statechart PR: goldens are not regenerated.
  Templates are mostly ports of the fork's `implementer-prompt.md`,
  `plan-reviewer-prompt.md` and `refactor-reviewer-prompt.md`, plus the
  task-review checklist. They are cheap text work.
- **Ship a minimal Claude Code installer before the multi-harness layer.**
  It is the shortest path to dogfooding. The real test of "no stalls" and
  "questions with consequences" is a live harness: the Stop hook calling
  `spindle check` and the PreToolUse hook calling `spindle check-ask` on the
  blocking question tool. A unit test does not show that. Everything learned
  there shapes the Codex and agy adapters.
- **The statechart is the first dogfooded run.** Dogfooding produces real
  stall reports. By invariant 6 each one becomes a fixture, and the rewrite
  must pass those fixtures. The pinned binary sits outside the rewrite's
  blast radius.
- **The forge comes before Codex and agy.** Finishing with CI watching on the
  user's forge (GitHub) removes a known legacy stall: the CI poll that slept
  forever. It is needed for real work on every harness.

## 4. Process rules for the remaining work

Each rule carries its evidence. Rules that change the spec are marked, and
they also appear in section 7.

1. **Freeze the spec for each PR.** Queue user decisions that arrive
   mid-run in `.superpowers/sdd/decisions-queue.md` (later, in the run
   ledger). Apply them at a batch boundary as one edit. Each edit keeps its
   full Opus review and its narrow verify pass. A decision that blocks a
   running task still goes in at once. Evidence: 4 apply, review and verify
   cycles mid-run (spec-reviews 2–5 and the decisions review), each with
   findings, and 19 follow-up items. Batching cuts the number of cycles.
   It does not cut the depth of each one.
2. **Pick the start tier by tag and path.** `[escalation.start]` maps a tag
   to a rung, and §6 `[[models.override]]` sets the model by path. Neither
   can express "tag AND path". The rules below use only what config can do
   today:
   - `risk = []`, ports and pure functions: **Haiku** (the default). 7 of 15
     passed first, and 11 of 15 passed by fix round 1.
   - `parsing-semantics`, `concurrency`, `process-control`: **Sonnet**, the
     current default of one rung up. After-the-fact tagging supports it:
     tasks 10 and 11 escalated 2 of 2.
   - Paths `internal/{engine,graph,jobs}/**` in this repo: a path override
     with **an Opus implementer**. 5 Sonnet-start items there needed Opus
     anyway, each after 2 failed rounds. A "tag AND path" rule would need a
     spec change (decision 7.5).
3. **Keep D10 (resume for rounds 1–2, fresh agent on escalation).** Resumed
   Haiku rounds passed 4 of 8. Fresh Sonnet escalations passed their first
   round in 3 of 4 cases, at 53–61k tokens. Nothing in the data argues for a
   change. Note that the built-in defaults set `resume = false` and
   `advisor = false`. Any spindle-driven run must set them on, or D10 resume
   and the advisor rung stay off.
4. **Combine reviews of small items.** Group a handful of items with a
   small diff into one review. A starting estimate is up to 7 items and
   about 300 changed lines; it is not measured. Never combine an item that
   touches kill or signal code. That item gets its own safety review.
   Evidence: `f-batch1..4`.
5. **The controller runs the whole gate after each batch commit.** Run
   `scripts/check.sh` on a scratch worktree of HEAD under the Go lock.
   Evidence: CI was red from Task 17 until the final review. This rule is
   the precondition for rule 6.
6. **Once rule 5 holds, reviewers do not re-run tests.** They read the
   implementer's recorded output, the controller's gate result and the diff
   (§4.8). Safety reviews may run the targeted test that proves a kill path.
   This saves reviewer tokens and Go-lock time on a 4-core box. The run's
   only process Critical came from a reviewer who ran `check.sh`, which is
   why rule 5 must come first.
7. **Declare shared vocabulary first.** Every plan starts with a
   shared-symbols table: constants, enums, test helpers and file formats used
   by two or more tasks, each produced by exactly one task. The plan reviewer
   rejects a plan that re-declares a shared symbol. Evidence: the refactor
   review's assessment names C3–C15 (13 of 15 Criticals) as re-declared
   shared vocabulary.
8. **Write decision-only plans (§13.1 B) with a size cap.** The engine-core
   plan is 3,399 lines, and its review took 304k tokens over 3 runs. Target a
   plan under 1.5 times the spec section it implements. Above that, the plan
   reviewer cuts code bodies first.
9. **Turn findings in code that will be replaced into tests, not fixes.**
   Until the statechart lands, a graph or engine bug found by the fuzzer,
   dogfooding or W4 becomes a stall fixture or a fuzz seed. Record it in
   `internal/engine/testdata/known-failing.txt`, which a test reads, so a
   fixed defect leaves the list. Fix it in the old code only if it blocks merging
   engine-core or blocks dogfooding. W1 round 3 is the one exception,
   because it gates the merge. Since the statechart landed (2026-12-28), a
   find is fixed at its cause and its seed joins a regression list. A line
   joins the known-failing list only for a defect that waits for a design
   decision or a later stage, with its cause and a pinned scenario.
10. **Keep fuzzing within the load budget.** Locally run `go test
    -fuzz=. -fuzztime=30s -parallel=1` under `flock /tmp/go-heavy.lock`,
    with `GOFLAGS=-p=1 GOMAXPROCS=2`. Long fuzz runs (10 minutes or more)
    happen in CI only. Commit the seed corpus to `testdata/fuzz/`.
11. **Check process hygiene per agent.** After each agent returns, the
    controller lists the agent's background shells and tagged processes. It
    stops them by recorded PID only. Evidence: the Task 16 shell and the
    leaked `sleep` that held the Go lock. Once spindle drives the work, this
    is `spindle done`'s refusal while tagged processes are alive. Until then,
    it is manual.

## 5. Cuts and deferrals

Each item below shows which stated goal it would hurt, if any.

| Item | Proposal | Goal impact |
|---|---|---|
| Executors: worktree and remote VM (§7, D5) | After ready. Shared tree only. | None of the stated goals. D5 says all three are in scope, so this is open decision 7.4. |
| GitLab, Forgejo and Gitea adapters; SARIF export | After ready | None for this user (GitHub) |
| Copilot CLI, Cursor, OpenCode | After ready (Copilot also needs Pro, open item 2) | Harness-agnostic stays true in design. Only test coverage waits. |
| Signed release pipeline with a built-in key | After ready. R1 and R2 use build-from-source or `go install` plus `checksums.txt`. | Easy install: slightly weaker for strangers, none for the user |
| Automated legacy removal (§9, every route) | After ready. R1 ships a `doctor` check that warns when `superpowers-custom` or `superpowers` is enabled in Claude Code, plus a one-line manual disable. | None |
| Estimates, the rest of `bench`, the controlled B-vs-A bench | After ready. Run history (2b) already logs real runs, which is better data than a synthetic bench. | None |
| UI check tiers 1–2 engine machinery (§5.4) | After ready. Tier 0 runs as class gates. The finishing skill keeps the live-browser check with a human-in-the-loop fallback. | None of the stated goals |
| Rulings classification (§4.7) | After ready. The spec fallback (unclassifiable means ask) applies. | More questions until then, but each still has consequences |
| Push notifications, prompt-submit hook | After ready. The statusline covers "status without asking" on Claude Code and agy (both have a command statusline). | Codex status waits for its provider |
| A2 job lifecycle table, A10 one process walker | Separate, human-reviewed PR after ready. Jobs is safety-reviewed kill code. 2 of the 5 Opus escalations were OS-layer bugs that a graph statechart does not touch. | FSM-structured code: deferred for jobs, not dropped |
| A13 narrower exported surface | Drop. Unexport symbols when a file is next touched. | None |
| Packs | Already after v1 | None |
| Archive the old repo (step 8) | After R2 plus 3 real runs on spindle across at least 2 repos | None |

Kept, because each one serves a stated goal: the statechart and fuzzer
(deterministic engine, FSM-structured code), the stall suite and the Stop and
`check-ask` hooks (no stalls, questions with consequences), jobs and admission
as they are now (no zombies, low load), the statusline (status without
asking), Codex and agy (harness-agnostic for the user's harnesses), and
`install.sh` (easy install).

## 6. Statechart PR plan

### 6.1 Is the decision sound?

Yes, for graph and engine. The evidence is cross-level. 3 of the 5 hardest
failures (Task 14, F18, W1), the fix-wave hold, replan archiving, the parent
check mid-wave and the `phaseAfter` duplicate all involve one level's state
leaking into another level's rules. A hierarchy with exit actions removes
that class of bug. The decision is weaker in one place, and the event layer needs one implementation note:

- **A2 (jobs).** It is kill code, the bugs there were OS-specific, and it
  already has its own safety reviews. Moving it into the same PR raises the
  risk without addressing those bugs. Split it out (section 5).
- **Implementation note on the event layer (not a decision).** The decided
  design compares facts into events each pass. It writes the configuration
  and the last-seen facts atomically, and replays the comparison after a
  crash. It persists no event queue, so it is replayable. One risk needs a
  test: a crash after an exit action ran but before the atomic write
  re-fires that action on replay. Every exit and entry action must
  therefore be idempotent. Stage 5 adds a crash-replay test that proves it.

### 6.2 Cheapest way to do it

**Pre-step, the fuzz PR (1a, S).** It is separate and lands before the
rewrite, so it finds bugs in the current engine now.

- Seam: a test-only `machine` adapter (about 100 lines) with `Decide(facts)
  Decision` and `Apply(event) error`. Today it wraps `graph.Decide` and
  `graph.Apply`, and later the chart. Fuzz at the pure graph level for
  throughput. Add only a small, slow engine-level fuzz (real git and files)
  with a low `-fuzztime`.
- Invariants, from the refactor report. After every step: the decision is
  never empty; the run never finishes with a red gate or an open finding;
  unreviewed hunks are never committed; the run never stalls without
  `human/stuck`; two running leaves never share a file. Add one more: every
  `human/*` step that waits has a question on disk.
- Output: seeds and fixtures for any violations, listed in
  `known-failing.txt` (rule 9).

**Statechart PR (2, L), staged, with each stage green before the next:**

1. **Freeze the contract.** Goldens are not regenerated. Stall fixtures load
   unchanged. Add a `schema` field to `RunState`. The engine refuses a run
   whose schema it does not know, with a message to finish or abandon the
   run on the old binary.
2. **The chart kernel, with A1 and A4.** A pure, hand-rolled hierarchical
   machine: states, parent, entry and exit, and the transition table as
   data. It comes with a completeness test and a D2 generator, following
   the item-lifecycle pattern. It also introduces the typed step id and the
   enums for run mode, outcome and auto routine. Estimate: about 300–400
   lines; Sonnet writer, Opus review. Convert only the engine sites that
   survive the rewrite to the new types. Leave the graph rules that stage 6
   deletes alone, so no work goes into code that is about to be replaced
   (rule 9).
3. **Engine call sites move to the typed ids.** Mechanical; Sonnet writer.
   The oracle is the goldens, the stall tests and the fuzzer.
4. **The run-level chart.** Planning, executing, final, gates and finishing,
   with exit actions (replan exits its children and archives). The existing
   item table nests under it. This replaces `phaseAfter` and the pass
   booleans. Opus writer (rule 2).
5. **Engine integration.** Compare facts into events, run idempotent exit
   and entry actions, and write the configuration and the last-seen facts
   atomically under `engine.lock`. Add a crash-replay test: kill between
   the actions and the write, then re-run. Opus writer.
6. **Differential fuzz, then delete the old code.** Run old and new behind
   the adapter. The invariants are the primary oracle. Each mismatch is
   triaged: an old bug becomes an accepted divergence with a test, and a new
   bug gets fixed. Then delete the old graph rules.
7. **Orthogonal regions (item region and job region in parallel).** Build
   them only if stages 1–6 or the fuzzer show a cross-region bug that the
   run-level chart does not prevent. Otherwise skip them (decision 7.3).

**Reuse of the stall tests.** The 13 stall fixtures are `state.json`
snapshots of `RunState.Steps` plus the expected `next` text. Treat the
step-record schema as the **facts layer**: the chart reads records as facts,
and stores its configuration in a new field. Then every fixture loads
without change. If a record field has to change, write a one-shot converter
run with `-update`, and never hand-edit fixtures. The goldens drive public
commands and carry over as they are.

## 7. Open decisions for the user

### 7.1 What does "ready" mean?

- **Recommended: R1 for Claude Code, then R2 (ready) for Claude Code, Codex
  and agy, with GitHub and the shared tree.** Why: it gets you working on
  spindle soonest, and Claude Code findings shape the other adapters.
  Pros: dogfooding starts after about 2 PRs instead of about 6. Cons: Codex
  and agy users wait 2–3 PRs more. Consequences: the fork stays your
  fallback until R1; Copilot, Cursor and OpenCode come after ready.
- **All six harnesses at ready.** Pros: matches D6 fully. Cons: Copilot
  needs Pro, and Cursor and OpenCode facts are unverified. It adds roughly
  three more M-sized adapter PRs before ready (an estimate).
- **Claude Code only at ready.** Pros: fastest. Cons: misses your other
  harnesses, so it fails the goal as stated.

### 7.2 Fuzzer as its own PR, or inside the statechart PR (as decided)?

- **Recommended: its own PR (1a), in parallel with claude-code-min.** Why:
  it finds bugs in today's engine, which you dogfood on, and it lands the
  oracle before the rewrite starts. Pros: smaller reviews, earlier signal.
  Cons: one more PR to finish. Consequences: the statechart PR starts with a
  green fuzzer and a seed corpus.
- **Inside the statechart PR.** Pros: one branch. Cons: no fuzz signal while
  dogfooding, and a larger PR.

### 7.3 Statechart scope

- **Recommended: staged.** A1/A4, then the kernel, then the run-level chart
  with the nested item table, then integration and differential fuzz.
  Orthogonal regions only if the evidence asks for them; A2 split out. Why:
  most of the cross-level value comes at the lowest risk, and kill code
  stays under its own review. Pros: each stage has an oracle, and it should
  cost fewer tokens than the full scope (a guess; there is no measurement).
  Cons: jobs stays outside the
  chart until a later PR. Consequences: a later "jobs lifecycle" PR (A2 and
  A10) with human review.
- **Full decided scope in one PR** (run > phase > item and job regions,
  event layer, A1/A2/A4). Pros: one consistent model at once. Cons: the
  largest blast radius, kill code mixed with engine logic, and the longest
  time before the fuzzer and goldens can isolate a regression.
- **Run-level table only** (the refactor report's smaller item 2, no generic
  kernel). Pros: cheapest. Cons: no reusable kernel for packs (frontend
  statecharts) or for jobs later.

### 7.4 Executors (D5)

- **Recommended: shared tree only until ready; worktree and VM after.** Why:
  shared tree with the file mutex (F18) and admission already handles your
  parallel work. Pros: removes 1–2 L-sized PRs from the ready path. Cons:
  heavy parallel runs still share one tree. Consequences: D5 changes from
  "all three in scope now" to "after ready".
- **Keep all three before ready.** Pros: matches the spec. Cons: delays
  ready by the largest single block of work.

### 7.5 Start tier for hard core modules

- **Recommended: a path override with an Opus implementer for
  `internal/{engine,graph,jobs}/**` in this repo.** Why: 5 Sonnet-start items
  there needed Opus anyway, each after 2 failed rounds. Pros: saves about
  120–200k tokens per such item and needs no spec change (§6 overrides
  already exist). Cons: every task in those paths pays Opus prices, even easy
  ones. 4 of 8 recorded Sonnet starts there passed without Opus.
- **Keep Sonnet start and the 2-fail ladder.** Pros: cheapest when Sonnet
  succeeds. Cons: the measured waste above.
- **Spec change: start rungs keyed by tag AND path, or escalate after 1
  failed review on hard tags.** Pros: more precise. Cons: changes §4.5 and
  §6 for every repo, based on 8 items.

## 8. Dogfooding

- **When:** right after R1 (fuzz and claude-code-min merged). Start with a
  shakedown: one quick-mode task (a W4 leftover or one skill port from 2b).
  The L-sized statechart PR follows as the first plan-mode run. Do not make
  a rewrite of the engine the first thing the engine drives.
- **Minimum needed:**
  1. Engine-core merged to `main`. Build it into `~/.local/bin/spindle` from
     a pinned commit. Never build from the worktree under rewrite.
  2. Templates: implementer, fixer, plan-reviewer, task-reviewer,
     final-reviewer, refactor-reviewer, plan-consultant, question.
  3. Skills: using-spindle (bootstrap), the spindle loop (`next` and `done`,
     file handoffs, implementer contract), and writing-plans (the
     `spindle-task` format with `risk` tags, so `spindle plan check`
     passes).
  4. Claude Code wiring: a Stop hook that calls `spindle check`, a PreToolUse
     hook on the blocking question tool that calls `spindle check-ask`, a
     SessionStart bootstrap, `statusLine` calling `spindle statusline`, and
     the spindle allow rules (every command except `run`, `install` and `doctor --fix`). Disable `superpowers-custom` for that repo.
  5. A hand-written `.spindle/spindle.toml` with the gates
     (`scripts/check.sh`), `resume = true`, `advisor = true` (only after a
     real advisor call has worked), and the path override from decision 7.5.
     `spindle init` can wait.
  6. Finishing done by hand (`gh pr create`, then `spindle done finish
     merged`) until the forge PR lands.
- **Risks and guards:**
  - Runs must not cross a state-format change. The `schema` field makes the
    engine refuse; finish or abandon the run before upgrading the binary.
  - A spindle bug blocks the run: fall back to the fork for that PR, and
    file the stall as a fixture (invariant 6).
  - Two spindle runs at once (statechart and skills-rest) live in separate
    worktrees with separate `.spindle/` directories. The admission control
    and the machine-wide Go lock keep the load bounded.
- **Not verified:** none of this was smoke-tested for this report. Hook
  behaviour on Claude Code (Stop blocking, PreToolUse on the question tool,
  statusline JSON) is listed as "to confirm" in §10.2. Confirming it is the
  first acceptance check of claude-code-min.

## User decisions (2026-12-14)
1. "Ready" = Claude Code + Codex + agy (users move between them as models ship). Claude Code alone = R1.
2. Remote-VM executor: needed ASAP (target next day), own PR, built with spindle itself (dogfood: controller drives `spindle next/done` on the engine, fork templates as stopgap until the R1 skills land). Worktree executor after.
3. Fuzzer (randomized invariant testing of Decide/Apply) as its own PR, then the staged statechart without the job lifecycle (A2 separate).
4. Strong-tier start rung (Opus on Claude Code) for internal/{engine,graph,jobs} (config path override).
5. Harness primitives only: spindle uses a harness's basic primitives (start an agent, hooks, statusline) and never its orchestration features (Claude Code Workflows, subagent worktree isolation, ultrareview) as transport or gates. Reason: asymmetry across harnesses, and their internals (resume, retry, base branch) are opaque. Users may still wrap such tools in their own merge-gate helpers.
6. UI fidelity (user incident 2026-12-14: throwaway HTML mock plus lossy controller summary cost 2 hours): (a) in a repo with a component library, the approved mock is built from the real components (preview route or story); HTML-only mocks only when the repo has no UI code; (b) task blocks carry `refs = [...]` (approved mock files) passed verbatim by path to implementer and reviewer briefs; `plan check` fails a UI task without refs when the run has an approved mock; (c) UI checks compare against the approved mock (tier 0 pixel diff vs the mock render; tier 2 reviewer lists exact-value mismatches: tokens, radii, colours, reused components). Spec §5.3/§5.4 amendment now; code in a UI PR after forges.
