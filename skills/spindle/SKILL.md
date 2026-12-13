---
name: spindle
description: Use when a spindle run is active, after spindle start, or when spindle next prints steps
---

# Spindle loop

spindle decides step order, models, batches, test scope, commits and escalation. Follow its output.

## Start

1. Run `spindle plan check <plan>` until it prints `ok`. Fix the problems it names.
2. Run `spindle start <plan>`. Add `--quick` for a one-task plan.

## Loop

1. Run `spindle next`.
2. Act on every `STEP` block, in the printed order. Run independent steps in parallel.
   - `kind: agent`, role other than `controller`: dispatch one subagent with the printed `model` and `effort`. Turn on advisor only when `advisor: true`. When `resume` is not `-`, resume that agent instead of starting a new one. The prompt is exactly these four lines, with nothing added:
     ```
     <step id>
     Run spindle template <template> and follow it.
     Brief: <brief>
     Report: <report>
     ```
   - role `controller`: do the step yourself, as the brief says.
   - `kind: command`: run the `run:` line as printed. The engine records the result.
   - `kind: human`: write a question with `spindle template question`, then record it with `spindle ask <file> --step <step id>`. When the answer arrives, run the printed `done` line. Without `--step`, answer with `spindle done human/<id> answered --file <answer.md>`.
   - `kind: control`: read `reason`. For `job-<id>/stop` or `job-<id>/chase`, run the printed `done` line with `stopped` in place of `<status>`; the engine stops the job. For `chase/<step>`, message that agent. Run `done` with `answered` when it replies, or with `stopped` to drop it.
   - Brief with a `## Context (controller search)` heading: search the code first. Write the `file:line` findings under that heading in the brief file. Then dispatch.
3. `WAIT`: wait for the named agents or jobs, then run `spindle next` again. A line marked `(idle: ...)` names a job that uses no CPU and prints nothing. Tell the user what it waits on. When the lock holder is in this job, run `spindle stop <job>` and report why.
4. `DONE`: report the result to the user.

## When an agent returns

1. Read only its short final message.
2. Run `spindle jobs`. Stop any job or process the agent left with `spindle stop --step <step id>`.
3. Run the printed `done` line with the agent id and token counts.
4. When the short message lists `[[declined]]` entries, rule on each one. Fix it in the next fix wave, or tell the user when it is major scope.

## Rules

- Never end a turn while `spindle check` exits 2. It exits 2 while a step is ready.
- Never wait for an answer while a step is ready. Record questions with `spindle ask`, not a blocking tool.
- Every step you finish, except `kind: command`, gets its `done` line with a printed status. Otherwise `spindle next` prints it again.
- Never stop a process by name or pattern. Stop jobs with `spindle stop`, your own shells by recorded PID.
- A `spindle done` refusal names the fix: apply it, then run `done` again.
- Do not commit, pick models, batch or scope tests by hand.
