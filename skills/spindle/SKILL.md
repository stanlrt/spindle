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

1. Run `spindle next`. `spindle next <id>` reprints a step; it never dispatches.
2. Act on every `STEP` block in order. Run independent steps in parallel.
   - `kind: agent`, role other than `controller`: dispatch one subagent with the printed agent type, `model` and `effort`. Turn on advisor only when `advisor: true`. When `resume` is not `-`, resume that agent. Pass the printed prompt block verbatim.
   - role `controller`: do the step yourself.
   - `kind: command`: run the `run:` line, then `spindle wait <job>`; on exit 124, wait again.
   - `kind: human`: write a question with `spindle template question`, then `spindle ask <file> --step <step id>`. When the answer arrives, run the printed `done` line. Without `--step`, use `spindle done human/<id> answered --file <answer.md>`.
   - `kind: control`: read `reason`. For `job-<id>/stop` or `job-<id>/chase`, run the printed `done` line with `stopped`. For `chase/<step>`, message that agent, then `done` with `answered` or `stopped`.
   - Brief with `## Context (controller search)`: search the code, write the `file:line` findings under that heading in the brief file, then dispatch.
3. `WAIT`: do what the `wake:` line says. Default: run one `spindle wait` as your only background task, then end the turn. Start a new one only after it ended. Then run `spindle next`. A `(idle: ...)` job uses no CPU: tell the user what it waits on. When the lock holder is in this job, run `spindle stop <job>` and report why.
4. `HELD`: the step starts by itself when a writer ends. Do nothing.
5. `DONE`: report the result to the user.

## When an agent returns

1. Read only its short final message.
2. Run `spindle jobs`. Stop any job or process the agent left with `spindle stop --step <step id>`.
3. Run the printed `done` line with the agent id and token counts. When the stop hook recorded them, pass no status and no token flags.
4. Rule on each `[[declined]]` entry: fix it in the next wave, or tell the user when major scope.
5. When the harness says the agent still waits on background work, stop it with the harness stop tool, then `spindle stop --step <step id>` and the `done` line.

## Rules

- Never pipe or truncate spindle output.
- Never end a turn while `spindle check` exits 2 (a step is ready).
- Never block on a question. Record it with `spindle ask`.
- Finish each non-command step with its printed `done` line, or `spindle next` reprints it.
- Stop jobs with `spindle stop`, your own shells by recorded PID; never by name or pattern.
- A `spindle done` refusal names the fix: apply it, then run `done` again.
- Do not commit, pick models, batch or scope tests by hand.
