# Intake stage and run fixes

Goal: give spindle the intake stage it was designed with (brainstorming), and fix the run bugs found in the churn hotfix run and the pilot bench. Gap numbers refer to `.spindle/notes/fix-pr-dogfood-gaps.md`. Friction items refer to `docs/bench/pilot-spindle-run/friction.txt`.

Background: the design spec (`docs/specs/2026-12-13-spindle-design.md` §5.1) lists a rewritten brainstorming skill. The port was planned as roadmap PR 2b and was never built. In the pilot bench, the spindle arm wrote its spec and plan without one question to the human (gap 94).

## Requirements

### Intake

R1. Brainstorming skill (gap 94, dogfood N8/K10). Add `skills/brainstorming/SKILL.md`, at most 500 words, following design spec §5.1 and the upstream 7.x question rules:
- Read the project first: code, docs, config and earlier specs on the subject.
- Route the request on one of three paths: (a) the request decides everything that changes the build: write the spec at once; (b) small, with obvious defaults: write the spec and list the defaults in it; (c) something that changes the build is missing: ask.
- Ask only questions whose answer changes what gets built. Ask them through `spindle ask` with the `question` template, several at once when they are independent. Each question recommends one option.
- Then propose one design that the human can approve in one reply.
- Before the spec is final, start one builder-check subagent. It reads the spec as its builder and lists what it would still need to ask. Each item is either answered in the spec or asked.
- Write the spec to the path from `spindle new`. The spec has a `## Decisions` section that records each answer and each default taken, and no open questions.
- Then follow the writing-plans skill.
- Visual work follows design spec §5.3 in at most two sentences, with a pointer to it.

R2. Routing (gap 94). `using-spindle` sends every change that is not fully specified to the brainstorming skill before writing-plans or quick mode. "Fully specified" means that every choice that changes the build is stated in the request or fixed by the code. The skill stays within its 250-word limit.

R3. Skill rules that suppress intake questions (gap 94). In the `spindle` skill, the rule "Never block on a question" applies inside a run. Intake questions before `spindle start` are allowed and expected. writing-plans keeps "Do not stop for plan approval", and says that the spec must come from the brainstorming skill or a fully specified request. Both skills stay within their word limits; trim other text to fit.

R4. Start refuses an unsettled spec (gap 94, validate-not-detect). `spindle start <plan>` and `spindle plan check` refuse a plan when:
- its `**Spec:**` file does not exist; or
- that file has an `## Open questions` section that contains a list item.
The refusal names the file and line, and lists the valid ways on: answer the questions and move them to `## Decisions`, or remove the section. A plan made with `spindle new --quick` needs no spec file. Tests cover each case.

### Fix waves and findings

R5. Fix briefs name the open findings (gaps 95, 98). Every `final/fix-N` brief lists every open finding by its key (R6), with severity, file and line, and the source report. Every fix brief, including `final/fix-N`, carries the run lines from hotfix R12. The pilot run shows that `final/fix-N` briefs had no `## Run` line; find why R12 did not reach them and fix it. Every fixer brief says that minors are in scope.

R6. Finding keys are unique per run (gap 96). The engine keys findings by step id plus report finding id (for example `task-1.2/F-1`), never by the report id alone. An earlier record of the same step still matches by that key.

R7. A fix wave that changes nothing ends the loop (gap 95). When a fix wave closes no open finding, the engine does not open another wave. It issues `human/fix-waves` at once and states in the question that the last wave changed nothing.

R8. Accepting the findings lets the run finish (gap 97). When the human answers `human/fix-waves` with the accept action, the engine marks every open finding accepted in state and the ledger. `spindle done finish merged` then succeeds. A test drives the whole path from the answer to `finish merged`.

R9. Re-review packages match their templates (gap 99, friction). A final re-review after a fix wave gets a package and a brief that say "fix-wave delta" plainly. The brief has a `## Inputs` section with the open findings it must re-check. The template describes that scope, not the full-branch scope. The package base is a commit, so `git log` and `git merge-base` work on it. The package header says whether the changes are committed.

R10. Briefs give the paths they refer to (friction). The review dispatch names the implementer report path. A brief that names spec requirements (R-numbers) gives the spec path.

### Commands, jobs and hooks

R11. One lock for heavy commands (gaps 84, 87). `spindle run --exclusive <absolute path>` takes an exclusive `flock` on that path itself, so it excludes a raw `flock <path>` held by `scripts/check.sh` or a human. A name without a slash keeps the current behaviour. When a brief's run line comes from a plan command that starts with optional `VAR=value` assignments followed by `flock <path> <cmd>`, the engine rewrites it to `spindle run --step <id> --exclusive <path> -- env VAR=value <cmd>`. So no brief tells an agent to use a raw `flock`. The check-shell hook refusal for raw `flock` prints the rewritten command.

R12. Piped run lines keep the exit code (friction). The implementer and fixer templates say: never pipe a test command; read the job log instead. A brief's run line is never piped.

R13. Tokens recorded at agent stop (gap 88a). The agent-stop hook (`internal/harness/claudecode/agentstop.go`) records each subagent's input and output tokens for its step. The pilot run's `facts/*.json` files hold these numbers, but the statechart run's `metrics.jsonl` has null token fields. Find the break between the facts and metrics, and fix it. When the hook records tokens, the printed `done` line has no `--tokens`.

R14. Stop hook idle guard (gaps 88b, 100). The Stop hook refuses to end the turn when:
- the run is active; and
- no step is ready; and
- no agent step is running; and
- no `spindle wait` is armed; and
- the run is not waiting only on `human/*` steps.
When only `human/*` steps are open, the hook allows the turn to end and does not ask for a background wait, so a print-mode session can end and take the answer on resume. The `spindle` skill says the same in one line.

R15. Checks do not run beside writers in their scope (gaps 89, 91). A code check is not issued while a running writer has a file in the check's package or test scope (as hotfix R1 does for parent checks). A finished sibling's declared files do not block a later task's edit of a test file. A writer re-issued after `needs-context` does not take the writer slot from a step that is already ready.

R16. Files-added test edits need no plan review (gap 90). Adding test files in a task's own directory to an unfinished task's `files` is adopted with a ruling by the `editGrantable` rule, in every task state before `done`. Find why the hotfix run refused it, and pin the case with a test. Exception (ruling 2026-12-15): when another unfinished task also declares that test file, the edit is not granted, because two unfinished writers would own one file; the plan review it opens is correct, and its message names the owning task.

R17. Disk check (gap 92). Before it starts a job, `spindle run` checks the free space of the file system that holds the job's working directory. Below the floor (default 2 GiB; `[machine] min_free_disk_mb` overrides it) it refuses with a message that names the file system, the free space and the floor. `spindle doctor` reports free disk and the floor.

R18. Parent fixes are committed (gap 93). A parent fix step's changed files are committed like a leaf fix's, scoped to the files the fixer changed. After a parent fix, the tree has no uncommitted path that the fix made, except a path that another uncommitted task declares: that path waits for its owner's commit (ruling 2026-12-15).

### Bench

R19. Long-horizon bench prompt (pilot lessons). Add `docs/bench/2026-12-long-bench.md`, the runner instructions for a second bench, written for a separate runner session at the user's company. It keeps the pilot's structure (fixed inputs, arms A Neon, B minimal Claude Code, C spindle, a human stand-in, isolation rules, results CSV, scoring), and changes these points:
- The task is long-horizon: a feature in this repository sized for several hours of agent work, that does not fit one context window. The task is the worktree executor: each writer step runs in its own git worktree, and the engine merges the work back. The prompt for every arm is short, human-like and underspecified, like the pilot prompt.
- The answer key is not in the repository at any commit. The runner gets it as a separate file from the user and gives it only to the stand-in. The bench file says so. For isolation, each arm's repository is a new orphan commit of BASE_COMMIT's tree with `docs/bench/` removed, so no history in the arm's repository holds the bench file (ruling 2026-12-15).
- Each arm gets one forced session break. At 90 minutes of wall time, the runner ends the arm's session and starts a new session with the line "Continue the work in this repository." This tests resume from the repository state.
- Pre-flight: before the clock starts, the runner proves that each arm can receive a stand-in answer in its mode (print mode or interactive), with a one-question dry run on a scratch repo.
- Acceptance has two parts: key items (matches the hidden design) and behaviour items that hold for any reasonable design (for example, two writers in parallel never write the same tree; a killed run resumes with its worktrees; finished worktrees are removed; `scripts/check.sh` passes). The summary reports both parts separately.
- The runner's command line must not carry runner instructions or key text (the pilot leaked them through `ps`). The runner passes instructions through a file that the arms cannot read.
- Time limit per arm: 8 hours wall time.
- The stand-in section, tone guide and examples are copied from the pilot bench file.

R20. Pilot summary note. Add one line under "Method notes and caveats" in `docs/bench/2026-12-pilot-summary.md`: arm C ran without an intake stage, because spindle shipped no brainstorming skill, so its result does not measure spindle's intake.

## Decisions

- The brainstorming skill is a rewrite on the 7.x rules, not a copy of the 1581-word fork skill (design spec §5.1).
- Quick-mode plans need no spec file. They still go through brainstorming routing (R2) when the request is not fully specified.
- R11 rewrites flock run lines in the engine rather than allowing raw `flock` in agent rails, so one lock rule holds for every agent.
- The long-bench answer key is written by the controller after this run and given to the user out of band (R19). It is not part of this change.
- The long bench is not run on this machine.

## Out of scope

The v2 cuts, chart-2, forges, the worktree executor itself (it is the long-bench task), and machine policy as config (gap 67, the pilot bench task).
