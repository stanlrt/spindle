Build the task "Export reports as CSV" (id export-csv, attempt 3).

Read these files first:

- docs/spindle/tasks/export-csv/spec.md: what to build
- docs/spindle/tasks/export-csv/task.toml: the conditions that must hold at the end, and the files that the task is expected to touch

Build the whole task in this session. Plan it, split it and delegate parts of it as you like. Leave nothing for a later task: what is missing goes into the report with the reason. Nobody reads along, so do not end your turn with a question or a summary. Claim the end as described below.

## Where you work

- Worktree: /work/repo.spindle/export-csv
- Branch: spindle/export-csv, started from 0123456789abcdef0123456789abcdef01234567 on origin/main

Work only in this worktree and on this branch. An attempt before this one may have left commits or changed files here; look at them first and build on them. Commit all your work. Do not push, and do not merge into origin/main: that happens after your claim. Do not change a task folder that is on origin/main, this task's included, or a closing line under docs/spindle/. You may add a folder with a new stub task for work that you find.

## What you can use

The tasks that this one needs are done. Their builders name these interfaces:

<interface task="report-model">
report.Rows(ctx) ([]Row, error)
type Row struct
</interface>

## Messages

These came after the spec was written, or after an earlier attempt. Follow them. Where one contradicts the spec, the message counts, and a later message counts before an earlier one. One of them may repeat what you already did.

<message>
Use a semicolon as the separator.
</message>

<message>
The claim was refused: the worktree is not clean.
</message>

## Long commands

If your harness tells you when a background command ends, start a long command in the background and wait for that notice, also by ending your turn. Otherwise wait for it with one long wait. Never check it again and again in short steps. A command in the background is stopped after 10 minutes, so split longer work.

A subagent must wait for its own commands before it answers, because they end with it.

## How to end

There are two ways, and both are commands. A turn that ends without one of them counts as a failure, unless a command still runs in the background and will wake you.

1. The task is done: commit everything, verify with `spindle gate run` (`--tier edited` or `--tier affected` while iterating, and `spindle gate run --tier full` on the clean final commit—Spindle reuses a green `full` receipt on the identical clean tree), write the report to .spindle/report.toml, and run

       spindle task finish --report .spindle/report.toml

   If it refuses, it says why. Fix that and run it again. A commit after the claim needs a new claim.

2. You cannot go on without a person:

       spindle task block "<reason or question>"

   This is right when two rules cannot both hold, when a check is wrong, or when the spec leaves a choice open that changes the result. Do not weaken a rule or a check to get past it. Say what you tried and what you need to know.

## The report

Fill in every field of this form. Write "None" where there is nothing to say.

- summary: what the change does. It becomes the message of the commit on origin/main.
- interface: the exact names, signatures or formats that other work can use.
- not_done: what was asked for and is missing, with the reason.
- evidence: for each rule, the test, command or place that proves it. Keep the text of the rule as it is.

```toml
summary = ""
interface = ""
not_done = ""

[[evidence]]
  rule = "An export read back gives the same rows"
  proof = ""

[[evidence]]
  rule = "The header says \"id\", then \\name\nin this order"
  proof = ""
```
