+++
status = "pass-minor"
friction = [
  "the a2 package covers only the fix delta (tree a817539..e24422e, one line of skills/writing-plans/SKILL.md); the four open minors live outside it, so they were judged again on the working tree, which outside that line equals the a1 package head tree (git diff --stat a817539 against HEAD tree fc35383 shows only the untracked .xiper-keep)",
]

[[finding]]
id = "task-1.2-F-1"
severity = "minor"
path = "internal/config/load.go"
line = 348
summary = "Still open. Repeated policy literal. The description of the exclusive forms, 'want a name of 1-64 characters of [a-z0-9._-] or an absolute path', is a second copy of the literal at internal/jobs/command.go:118. The rule itself has one home (model.ValidExclusive, internal/model/exclusive.go:15), but its human text now has two. Fix: name the text once next to model.ValidExclusive (a new file on this branch) and use it in both messages, so a later change to the rule changes one place."

[[finding]]
id = "task-1.3-F-1"
severity = "minor"
path = "internal/jobs/command.go"
line = 234
summary = "Still open. Naming drift. exclusiveText now also returns `heavy` and `heavy excl=...`, but its name and doc (command.go:234-235) say it returns only `excl=...` or empty. The start-lock comment at command.go:155 still names StartExclusive, but the calls below it (command.go:178, :182) are now StartWith. Fix: rename the function to match what it shows (for example jobMarks), and update both comments."

[[finding]]
id = "final/refactor__a1#4"
severity = "minor"
path = "internal/jobs/jobs.go"
line = 173
summary = "Still open. Inverted doc. StartWith holds the whole start body, but its doc defines it as 'StartExclusive with the machine's heavy policy'. The lock semantics are documented only on the StartExclusive wrapper (jobs.go:163-167), and Job.Exclusive still says 'see StartExclusive' (jobs.go:136-137). jobs knows no policy: it gets a Heavy flag and Env entries. Fix: move the lock text onto StartWith, describe o.Heavy and o.Env as recorded values that set the child env, and point the wrappers at StartWith."

[[finding]]
id = "final/refactor__a1#5"
severity = "minor"
path = "internal/engine/record.go"
line = 261
summary = "Still open. Repeated lookup with a misleading name. The Run section calls p.leaf(s.Task) again although writeBrief already holds the result in `task` (record.go:193, not reassigned before :261). It names the result `leaf`, but for a parent fix it is the parent task. Fix: heavy := task != nil && task.Heavy."

[[declined]]
path = "internal/jobs"
reason = "major scope: StartExclusive is now a pass-through whose only production caller is Start, and Start has only test callers; jobs.ValidExclusive is a pure alias of model.ValidExclusive. Folding them into StartWith and model.ValidExclusive removes exported functions. Carried from final/refactor a1; unchanged."
+++

## Fixed since the earlier attempt

- final/refactor__a1#1 (important) is fixed. skills/writing-plans/SKILL.md:95 reads "Do not stop for plan approval." again, which is the base wording. The scoped rule no longer conflicts with the `kind: human` stops in skills/spindle/SKILL.md:22. The body has 499 words (split on whitespace after the front matter, as `strings.Fields` does in skills/skills_test.go:46), within the default limit of 500 (skills/skills_test.go:16).

## Well-shaped

The fix delta is one word on one line, restoring the base text. It adds no symbol, no logic and no literal. The rest of the branch is the same as at attempt a1, so the a1 assessment still holds:

- One exclusive rule, moved and not copied: `model.ValidExclusive` (internal/model/exclusive.go:15) is called by config validation (internal/config/load.go:347) and by jobs (internal/jobs/exclusive.go:35).
- The heavy policy is resolved once, at the CLI edge, then recorded in the job. The supervisor reads only the record and loads no config. This is the right seam.
- Env layering follows from how the calls nest (`withExclusive(tagEnv(withEnv(...)))`), with no special-case code.
- `plan.Task.Heavy` is one bool, handled by the existing bookkeeping condition (internal/plan/diff.go:92). Every run line comes from one formatter, `graph.RunLine`.
- `checkHeavy` is a pure check that runs before any `pick` and follows the `checkWrapped` pattern.
- The instruction text agrees across the templates, the design spec and the check-shell message.

## Mechanical checks

- Delta (a817539..e24422e): no new symbols, no new logic, no new literals. Nothing to flag.
- Whole branch: unchanged since a1 (see friction). The a1 results stand: no dead code, no copy of logic. The only repeated policy text is task-1.2-F-1.

## Evidence

- task-1.2-F-1: `grep -n "want a name of 1-64"` finds internal/config/load.go:348 and internal/jobs/command.go:118 in production code, and both tests assert it as a literal (internal/config/heavy_test.go:72, internal/jobs/exclusive_cmd_test.go:21).
- task-1.3-F-1: command.go:234-235 reads "exclusiveText is `excl=a,^b` ... or \"\" for a job with none". The body at :241-243 prepends "heavy ". command.go:155 says "StartExclusive records the supervisor pid", but the calls at :178 and :182 are `StartWith`.
- final/refactor__a1#4: jobs.go:173 reads "StartWith is StartExclusive with the machine's heavy policy". jobs.go:169-170 shows that `StartExclusive` only calls `StartWith`. jobs.go:136-137 reads "(see StartExclusive)".
- final/refactor__a1#5: record.go:193 is `task := p.leaf(s.Task)` and record.go:261 is `leaf := p.leaf(s.Task)`, in the same function (`writeBrief`, record.go:190). Nothing between the two lines assigns `task` again.

## Refactor verdict

Fix the local items and triage the declined one. The only important item (the skill wording) is fixed. Four minor doc and naming touch-ups remain, all in files this branch changed. The declined item (removing the exported pass-throughs in `internal/jobs`) goes to the human. I started no jobs, and `spindle jobs` shows none running.
