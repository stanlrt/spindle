---
name: spindle
description: Use when a spindle run is active, after spindle start, or when spindle next prints steps
---

# Spindle loop

spindle decides order, models, batches, test scope, commits and escalation. Follow it.

## Start

1. Run `spindle plan check <plan>` until it prints `ok`, fixing what it names.
2. Run `spindle start <plan>`. Add `--quick` for a one-task plan.

## Loop

1. Run `spindle next`. `spindle next <id>` reprints a step; it never dispatches. On `spindle check`'s `dispatch <id>`, dispatch from `spindle next <id>`.
2. Act on each `STEP` block in order; run independent steps in parallel.
   - `kind: agent`, role other than `controller`: dispatch one subagent with the printed agent type, `model` and `effort`. Turn on advisor only for `advisor: true`. Resume that agent when `resume` is not `-`. Pass the printed prompt block verbatim.
   - role `controller`: do the step yourself.
   - `kind: command`: run the `run:` line, then `spindle wait <job>`; on exit 124, wait again.
   - `kind: human`: write a question with `spindle template question`, then `spindle ask <file> --step <step id>`. When the answer arrives, run the printed `done` line. Without `--step`, answer with `spindle done human/<id> answered --file <answer.md>`. For `human/fix-waves`, options take `action`s from the step's `actions:` line: `wave`, with `stop`, or with `abandon` when a gate is red.
   - `kind: control`: read `reason`. For `job-<id>/stop` or `job-<id>/chase`, run the printed `done` line with `stopped`. For `chase/<step>`, message that agent, then `done` with `answered` or `stopped`.
   - Brief with `## Context (controller search)`: search the code, record `file:line` findings, then dispatch.
3. `WAIT`: do what the `wake:` line says. Default: run one `spindle wait` as your only background task, then end the turn. When the wait ends, run `spindle next`. Start a new `spindle wait` only after the last one ended. Tell the user what an `(idle: ...)` job waits on. If this job holds the lock, run `spindle stop <job>` and report why.
4. `HELD`: the step starts when a writer ends. Do nothing.
5. `DONE`: report the result to the user.

## Agent returns

1. Read only its short final message.
2. Run `spindle jobs`. Stop what the agent left with `spindle stop --step <step id>`; background work it still waits on needs the harness stop tool first.
3. Run the printed `done` line with agent id and token counts; omit status and token flags the stop hook recorded.
4. Rule on each `[[declined]]` entry: fix it next wave, or tell the user if scope is major.

## Rules

- Never pipe or truncate spindle output.
- Never end a turn while `spindle check` exits 2.
- Never block on a question. Record it with `spindle ask`.
- Finish each non-command step with its printed `done` line; `spindle next` reprints it.
- Stop jobs with `spindle stop`, your own shells by recorded PID; never by name or pattern.
- Apply the fix a refused `done` names, then run it again.
- Never apply a plan reviewer's `fixed` by hand: the engine adopts that proposed plan.
- The `plan:` line from `spindle next` means an edit was not adopted.
- Do not commit, pick models, batch or scope tests by hand.
