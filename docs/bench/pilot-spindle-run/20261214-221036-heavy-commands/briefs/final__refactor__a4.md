# final/refactor

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Open findings

These findings of earlier attempts are open. When you report one again, give it the same id.

- final/refactor__a1#4 (minor) internal/jobs/jobs.go: Still open, narrowed. Fixed: StartWith no longer defines itself through StartExclusive; it carries the lock text and says jobs knows no policy (jobs.go:173-177). Job.Exclusive now says 'see StartWith' (jobs.go:136-137). Not done: the third part of the fix, 'point the wrappers at StartWith'. The StartExclusive doc (jobs.go:164-168) still states the whole lock contract, so the contract now has two doc copies, and they differ. Only the wrapper copy names SPINDLE_EXCLUSIVE, 'with the parent alive in jobsDir', the ValidExclusive pointer and 'so a nested job never waits on its own parent'. That wrapper has no production caller other than Start. Fix: move those details onto StartWith and make the StartExclusive doc read 'StartExclusive is StartWith with only exclusive names.' Doc only, in a branch file. The declined item below would also remove it.

## Review package

/home/devs/work/spindle-bench-arm-c/.spindle/runs/20261214-221036-heavy-commands/packages/final__refactor__a4.md
