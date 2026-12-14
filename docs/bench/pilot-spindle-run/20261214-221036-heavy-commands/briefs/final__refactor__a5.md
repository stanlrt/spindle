# final/refactor

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Open findings

These findings of earlier attempts are open. When you report one again, give it the same id.

- final/refactor__a4#1 (minor) internal/jobs/jobs.go: A regression from the a1#4 fix: the StartWith doc now states one claim twice. jobs.go:169-170 reads 'takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns.' jobs.go:171-172 reads 'The supervisor takes each lock before Admit and the child, and keeps it until it returns.' The fix put the wrapper's text in front of the existing clause and did not remove the clause. Fix (doc only, in a branch file): keep one copy, for example 'StartWith records a new job like Start and takes each lock o.Exclusive names. Each name must pass ValidExclusive. The supervisor takes each lock before Admit and the child ...', and keep the rest unchanged.

## Review package

/home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/packages/final__refactor__a5.md
