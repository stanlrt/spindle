# final/refactor

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Open findings

These findings of earlier attempts are open. When you report one again, give it the same id.

- final/refactor__a1#1 (important) skills/writing-plans/SKILL.md: A word cut widens an agent rule. Base: 'Do not stop for plan approval.' Now: 'Do not stop for approval.' It follows 'follow the `spindle` skill', whose `kind: human` steps stop for a human decision (skills/spindle/SKILL.md:22, e.g. human/fix-waves: wave, stop or abandon). An agent can read the new sentence as overriding them. Fix: restore 'plan' (+1 word; the body is 498 of 500 words). Judged again from the task-3.3 a2 review (minor there, no id); a wrong or ambiguous skill instruction is important.
- task-1.2-F-1 (minor) internal/config/load.go: Repeated policy literal. The description of the exclusive forms, 'want a name of 1-64 characters of [a-z0-9._-] or an absolute path', is a second copy of the literal at internal/jobs/command.go:118. The rule itself has one home (model.ValidExclusive, internal/model/exclusive.go:15), but its human text now has two. Fix: name the text once next to model.ValidExclusive (a new file on this branch) and use it in both messages, so a later change to the rule changes one place.
- task-1.3-F-1 (minor) internal/jobs/command.go: Naming drift. exclusiveText now also returns `heavy` and `heavy excl=...`, but its name and doc (command.go:234-235) say it returns only `excl=...` or empty. The start-lock comment at command.go:155 still names StartExclusive, but the call below it is now StartWith. Fix: rename the function to match what it shows (for example jobMarks), and update both comments.
- final/refactor__a1#4 (minor) internal/jobs/jobs.go: Inverted doc. StartWith holds the whole start body, but its doc defines it as 'StartExclusive with the machine's heavy policy'. The lock semantics are documented only on the StartExclusive wrapper (jobs.go:163-167), and Job.Exclusive still says 'see StartExclusive' (jobs.go:136-137). jobs knows no policy: it gets a Heavy flag and Env entries. Fix: move the lock text onto StartWith, describe o.Heavy and o.Env as recorded values that set the child env, and point the wrappers at StartWith.
- final/refactor__a1#5 (minor) internal/engine/record.go: Repeated lookup with a misleading name. The Run section calls p.leaf(s.Task) again although writeBrief already holds the result in `task` (record.go:193). It names the result `leaf`, but for a parent fix it is the parent task. Fix: heavy := task != nil && task.Heavy. Judged again from the task-2.3 review (minor, no id).

## Review package

/home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/packages/final__refactor__a2.md
