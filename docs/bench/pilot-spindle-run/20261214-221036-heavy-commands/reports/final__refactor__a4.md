+++
status = "pass-minor"
friction = [
  "the a4 package covers only the fix-3 delta (tree 83da5e6..42214d7, 2 files, comments only); the declined item was judged again on the working tree, which equals the package head tree (git diff --stat 42214d7 is empty apart from the untracked .xiper-keep)",
]

[[finding]]
severity = "minor"
path = "internal/jobs/jobs.go"
line = 169
summary = "A regression from the a1#4 fix: the StartWith doc now states one claim twice. jobs.go:169-170 reads 'takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns.' jobs.go:171-172 reads 'The supervisor takes each lock before Admit and the child, and keeps it until it returns.' The fix put the wrapper's text in front of the existing clause and did not remove the clause. Fix (doc only, in a branch file): keep one copy, for example 'StartWith records a new job like Start and takes each lock o.Exclusive names. Each name must pass ValidExclusive. The supervisor takes each lock before Admit and the child ...', and keep the rest unchanged."

[[declined]]
path = "internal/jobs"
reason = "major scope: StartExclusive is a pass-through whose only production caller is Start (jobs.go:161); Start has no production caller (callers: internal/engine/engine_test.go:115 and jobs tests; StartExclusive also at exclusive_test.go:46). jobs.ValidExclusive (exclusive.go:34) is a pure alias of model.ValidExclusive, called only inside internal/jobs (command.go:118, exclusive.go:41, jobs.go:183). Folding them into StartWith and model.ValidExclusive removes exported functions. Carried from final/refactor a1, a2 and a3; unchanged."
+++

## Fixed since the earlier attempt

- final/refactor__a1#4 is fixed. The fix did all three parts:
  - The `StartExclusive` doc now reads "StartExclusive is StartWith with only exclusive names." (internal/jobs/jobs.go:164). This is the text the finding asked for.
  - The full lock contract now sits only on `StartWith` (jobs.go:169-176). This includes the `ValidExclusive` pointer, `SPINDLE_EXCLUSIVE`, "with the parent alive in jobsDir" and "so a nested job never waits on its own parent".
  - `Job.Exclusive` says "see StartWith" (jobs.go:136-137).
  - `git grep -n StartExclusive -- '*.go'` finds no other doc copy of the contract. The only hits are the wrapper itself, its one caller `Start` (jobs.go:161) and one test (exclusive_test.go:46).
  - The fix also changed internal/jobs/wait.go:100, the comment that a3 had dropped as out of scope. It now reads "before StartWith wrote the supervisor's pid". That is the function that writes the pid. So no stale `StartExclusive` reference remains in Go comments. The remaining hits are in historical plan documents under docs/, which describe the code as it was when they were written.

## Well-shaped

- The delta is comments only. It adds no symbol, no logic and no literal, and it changes no exported interface.
- The wrapper docs now point one way: `Start` -> `StartExclusive` -> `StartWith`. Each wrapper says what it fixes, and the body that does the work owns the contract. A later change to the lock rules touches one comment.
- The `StartWith` doc keeps the split of responsibility clear. jobs records `Heavy` and `Env` as values and resolves no policy. `runMain` resolves the policy at the CLI edge.
- The rest of the branch is the same as at a3, so the earlier assessment still holds. That code has one exclusive rule (`model.ValidExclusive` with `model.ExclusiveRule` next to it), one place where the policy is resolved and recorded, env layers that nest with no special cases, `Task.Heavy` as one bool, one `graph.RunLine` formatter, `jobMarks` named for what it shows, and `checkHeavy` as a pure check.

## Mechanical checks (fix-3 delta)

- Dead code: none. The delta adds no symbol.
- Duplication: none in code. The one repeated text is inside the new `StartWith` doc (the minor finding above).
- Hardcodes: none. The delta adds no literal.

## Evidence

- Minor finding. Lines 169-172 of internal/jobs/jobs.go:
  - 169: "StartWith records a new job like Start, and takes the locks o.Exclusive"
  - 170: "names before Admit and the child, keeping each until the supervisor returns."
  - 171: "Each name must pass ValidExclusive. The supervisor takes each lock before"
  - 172: "Admit and the child, and keeps it until it returns. A name the parent job"
  
  The package diff shows that lines 169-170 are the old `StartWith` text, and that lines 171-172 came from the old `StartExclusive` doc ("the supervisor takes each lock ... before Admit and the child, and keeps it until it returns").
- Declined item. A non-test search for `\bStart\(` in internal/jobs finds only the definition (jobs.go:160) and `cmd.Start()` calls. `jobs.Start(` appears only at internal/engine/engine_test.go:115. `exclusive.go:33-36` is `func ValidExclusive(arg string) bool { return model.ValidExclusive(arg) }`.

## Refactor verdict

Fix the local item and triage the declined one. The open item a1#4 is fixed. The fix left one sentence repeated in the `StartWith` doc. Removing it is a one-line doc edit in a branch file, and it does not block the merge. The declined item goes to the human: remove the exported pass-throughs `StartExclusive` and `jobs.ValidExclusive`. I started no jobs. `spindle jobs` shows no running job.
