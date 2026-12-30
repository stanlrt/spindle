# final/review

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Open findings

These findings of earlier attempts are open. When you report one again, give it the same id.

- task-2.1/review__a1#1 (minor) internal/plan/heavy_test.go: Still applies: no test sets heavy = true on a task with no test or integration_test, so the brief's 'allowed and has no effect' decision is unpinned.
- F-2 (minor) internal/jobs/heavy_test.go: Still applies (task 1.3): no test of --heavy with no policy (records Heavy, adds no env or locks), of the heavy field in spindle jobs --json, or of a plain run with a broken user config.
- task-2.3/review__a1#2 (minor) internal/graph/joblines_test.go: Still applies: TestCommandHeavy has no heavy parent's parent-check case (ParentStep with Plan.Tasks[parent].Heavy).
- F-3 (minor) internal/jobs/heavy_test.go: Still applies (task 1.3): js[0] is read without a length check (an index panic aborts the package), the ReadFile error at :102 is dropped, and :115 checks only the shared `spindle run: ` prefix.
- task-3.3/review__a2#2 (minor) docs/specs/2026-12-13-spindle-design.md: Still applies (plan-mandated): the command table row is still `spindle run [--exclusive <name>]... -- <cmd>` and does not name --heavy.
- task-3.3/review__a2#3 (minor) docs/specs/2026-12-13-spindle-design.md: Still applies: 'The raw flock form stays only for shells outside spindle' refers to a form the paragraph no longer spells out.
- task-2.2/F-1 (minor) internal/plan/diff_test.go: Still applies: the 'unchanged heavy' case classifies diffBase against itself, so heavy is unset on both sides; a compare such as `nt.Heavy` would still pass.
- task-2.2/F-2 (minor) internal/plan/diff_test.go: Still applies: no case observes differ[id] = true for a heavy-only toggle; in both structural cases the same task already differs by test or files.
- task-1.2/F-1 (minor) internal/model/exclusive.go: Partly fixed, still applies (plan-mandated text): the copy is gone (one model.ExclusiveRule, used at config/load.go:348 and jobs/command.go:119), but the text still omits the leading-character, clean-path and no-comma parts of ValidExclusive, so `/a,b` or `/a/../b` is refused with 'want ... or an absolute path'; the new doc says the text 'describes' ValidExclusive.
- task-1.2/F-2 (minor) internal/config/heavy_test.go: Still applies: the sorted-order stability case uses one two-key Load, so a regression to map-order checking passes about half the time.
- final/review__a1#14 (minor) templates/task-reviewer.md: Still applies (plan defect, R5 names only writer templates): task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while spec:1448-1449 says agents run every Go compile, test or lint run with --heavy.
- final/review__a4#1 (minor) internal/jobs/jobs.go: New with fix-3: the StartWith doc gives the lock timing twice. :169-170 say it 'takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns', and :171-172 say again 'The supervisor takes each lock before Admit and the child, and keeps it until it returns.' Fix: delete the second sentence and keep 'Each name must pass ValidExclusive.'

## Review package

/home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/packages/final__review__a5.md
