# final/review

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Open findings

These findings of earlier attempts are open. When you report one again, give it the same id.

- task-2.1/review__a1#1 (minor) internal/plan/heavy_test.go: Still applies: no test sets heavy = true on a task with no test or integration_test, so the brief's 'allowed and has no effect' decision is unpinned.
- F-1 (minor) internal/jobs/command.go: Still applies (task 1.3): the exclusiveText doc says it returns `excl=...` or "", but it now also returns `heavy` and `heavy excl=...`; the comment at command.go:155 still names StartExclusive.
- F-2 (minor) internal/jobs/heavy_test.go: Still applies (task 1.3): no test of --heavy with no policy (records Heavy, adds no env or locks), of the heavy field in spindle jobs --json, or of a plain run with a broken user config.
- task-2.3/review__a1#1 (minor) internal/engine/record.go: Still applies: the Run section calls p.leaf(s.Task) again although writeBrief holds it in task (record.go:193), and names it leaf although it can be a parent.
- task-2.3/review__a1#2 (minor) internal/graph/joblines_test.go: Still applies: TestCommandHeavy has no heavy parent's parent-check case (ParentStep with Plan.Tasks[parent].Heavy).
- F-3 (minor) internal/jobs/heavy_test.go: Still applies (task 1.3): js[0] is read without a length check (an index panic aborts the package), the ReadFile error at :102 is dropped, and :115 checks only the shared `spindle run: ` prefix.
- task-3.3/review__a2#1 (minor) skills/writing-plans/SKILL.md: Still applies: 'Do not stop for approval.' (was 'plan approval') widens the rule to the whole run; restore 'plan' (body is at 498 of 500 words).
- task-3.3/review__a2#2 (minor) docs/specs/2026-12-13-spindle-design.md: Still applies (plan-mandated): the command table row is still `spindle run [--exclusive <name>]... -- <cmd>` and does not name --heavy.
- task-3.3/review__a2#3 (minor) docs/specs/2026-12-13-spindle-design.md: Still applies: 'The raw flock form stays only for shells outside spindle' refers to a form the paragraph no longer spells out.
- task-2.2/F-1 (minor) internal/plan/diff_test.go: Still applies: the 'unchanged heavy' case classifies diffBase against itself, so heavy is unset on both sides; a compare such as `nt.Heavy` would still pass.
- task-2.2/F-2 (minor) internal/plan/diff_test.go: Still applies: no case observes differ[id] = true for a heavy-only toggle; in both structural cases the same task already differs by test or files.
- task-1.2/F-1 (minor) internal/config/load.go: Still applies (plan-mandated): the exclusive-rule text is a second literal copy of internal/jobs/command.go:118 and omits the leading-character, clean-path and no-comma parts of model.ValidExclusive.
- task-1.2/F-2 (minor) internal/config/heavy_test.go: Still applies: the sorted-order stability case uses one two-key Load, so a regression to map-order checking passes about half the time.
- final/review__a1#14 (minor) templates/task-reviewer.md: Plan defect (R5 names only writer templates): task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while spec:1448-1449 says agents run every Go compile, test or lint run with --heavy; a reviewer's one focused Go test runs without the machine policy.

## Review package

/home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/packages/final__review__a2.md
