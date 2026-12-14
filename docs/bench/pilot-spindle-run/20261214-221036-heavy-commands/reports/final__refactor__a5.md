+++
status = "pass"
friction = [
  "the a5 package covers only the fix-4 delta (tree 42214d7..5745ab8, internal/jobs/jobs.go, comments only); the working tree equals the package head tree apart from the empty untracked .xiper-keep (git diff --stat 5745ab8 shows only .xiper-keep)",
]

[[declined]]
path = "internal/jobs"
reason = "major scope: StartExclusive is a pass-through whose only production caller is Start (jobs.go:161); Start has no production caller (callers: internal/engine/engine_test.go:115, jobs_test.go:156 and :719); StartExclusive is also called at exclusive_test.go:46. jobs.ValidExclusive (exclusive.go:34) is a pure alias of model.ValidExclusive, called only inside internal/jobs (command.go:118, exclusive.go:41, jobs.go:182). Folding them into StartWith and model.ValidExclusive removes exported functions. Carried from final/refactor a1 to a4; unchanged."
+++

## Fixed since the earlier attempt

- final/refactor__a4#1 is fixed. The `StartWith` doc (internal/jobs/jobs.go:169-175) now says once when the locks are taken and how long they are kept: "takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns" (jobs.go:169-170). The repeated sentence "The supervisor takes each lock before Admit and the child, and keeps it until it returns." is gone. The rest of the contract stays: "Each name must pass ValidExclusive" (jobs.go:171), the `SPINDLE_EXCLUSIVE` inheritance rule with "with the parent alive in jobsDir" and "so a nested job never waits on its own parent" (jobs.go:171-173), the `o.Heavy` / `o.Env` value clause (jobs.go:173-174), and "jobs knows no policy; the caller resolves it" (jobs.go:175).
- No regression from the fix. `git grep -n -e 'before Admit' -e 'supervisor returns' -e 'keeps it until' -- '*.go'` finds the claim once in a doc comment (jobs.go:170). The other hits are internal/jobs/exclusive.go:177, which is the doc of the unexported `takeExclusive`, and a test message at jobs_test.go:631. The exclusive.go:177 doc tells how `release` holds the locks. It does not repeat the public contract. Commit cfb8378c wrote it before this run, and this branch does not change those lines, so it is out of scope. The wrapper and field docs still point to the one owner: `StartExclusive is StartWith with only exclusive names.` (jobs.go:164), `Job.Exclusive ... (see StartWith)` (jobs.go:136-137), `StartOptions are the optional parts of StartWith.` (jobs.go:146). `gofmt -l internal/jobs/` prints nothing.

## Well-shaped

- The delta is comments only. It adds no symbol, no logic and no literal, and it changes no exported interface.
- The lock contract now lives in one doc comment, on the function that does the work. `Start` -> `StartExclusive` -> `StartWith` each say what they fix and point down the chain. A later change to the lock rules touches one comment.
- The `StartWith` doc keeps the split of responsibility clear. jobs records `Heavy` and `Env` as values and resolves no policy. The CLI edge resolves the policy (command.go:179 and :183 pass the resolved `StartOptions`).
- The rest of the branch is the same as at a4, so the earlier assessment still holds. The branch has one exclusive rule (`model.ValidExclusive` with `model.ExclusiveRule` next to it) and one place that resolves and records the policy. The env layers nest with no special cases. `Task.Heavy` is one bool. `graph.RunLine` is the one formatter. `jobMarks` is named for what it shows, and `checkHeavy` is a pure check.

## Mechanical checks (fix-4 delta)

- Dead code: none. The delta adds no symbol.
- Duplication: none. The repeated sentence that a4#1 flagged is gone. The lock-timing claim now appears once in the public docs (search above).
- Hardcodes: none. The delta adds no literal.

## Evidence

- a4#1 fix. jobs.go lines 169-175 as they are now:
  - 169: "StartWith records a new job like Start, and takes the locks o.Exclusive"
  - 170: "names before Admit and the child, keeping each until the supervisor returns."
  - 171: "Each name must pass ValidExclusive. A name the parent job holds"
  - 172: "(SPINDLE_EXCLUSIVE, with the parent alive in jobsDir) is not locked again,"
  - 173: "so a nested job never waits on its own parent. o.Heavy and o.Env are"
  - 174: "recorded as values: Env entries are set in the child's environment."
  - 175: "jobs knows no policy; the caller resolves it."
- Declined item, checked again on the current tree. Apart from its definition (jobs.go:160), `Start(` is called only at internal/engine/engine_test.go:115, internal/jobs/jobs_test.go:156 and jobs_test.go:719. `StartExclusive` is called at jobs.go:161 (from `Start`) and exclusive_test.go:46. `StartWith` has two production callers, command.go:179 and :183. `func ValidExclusive` is at exclusive.go:34. Its callers are command.go:118, exclusive.go:41 and jobs.go:182, all inside internal/jobs. `git grep jobs.ValidExclusive` finds no caller outside the package. The jobs.go caller moved from line 183 to 182 because the doc is one line shorter. Nothing else changed.

## Refactor verdict

Clean for this merge. The one open item, a4#1, is fixed, and the fix adds no regression. One major item goes to the human: remove the exported pass-throughs `StartExclusive` and `jobs.ValidExclusive`. I started no jobs. `spindle jobs` shows no running job: all five listed jobs have exited, and none is mine.
