+++
status = "pass-minor"
friction = [
  "the a3 package covers only the fix-2 delta (tree e24422e..83da5e6, 5 files, +20/-12); the declined item and the wrapper docs sit outside the changed hunks, so they were judged on the working tree, which equals the package head apart from the untracked .xiper-keep",
]

[[finding]]
id = "final/refactor__a1#4"
severity = "minor"
path = "internal/jobs/jobs.go"
line = 164
summary = "Still open, narrowed. Fixed: StartWith no longer defines itself through StartExclusive; it carries the lock text and says jobs knows no policy (jobs.go:173-177). Job.Exclusive now says 'see StartWith' (jobs.go:136-137). Not done: the third part of the fix, 'point the wrappers at StartWith'. The StartExclusive doc (jobs.go:164-168) still states the whole lock contract, so the contract now has two doc copies, and they differ. Only the wrapper copy names SPINDLE_EXCLUSIVE, 'with the parent alive in jobsDir', the ValidExclusive pointer and 'so a nested job never waits on its own parent'. That wrapper has no production caller other than Start. Fix: move those details onto StartWith and make the StartExclusive doc read 'StartExclusive is StartWith with only exclusive names.' Doc only, in a branch file. The declined item below would also remove it."

[[declined]]
path = "internal/jobs"
reason = "major scope: StartExclusive is a pass-through whose only production caller is Start (jobs.go:161); Start has no production caller (callers are tests; StartExclusive also at exclusive_test.go:46). jobs.ValidExclusive (exclusive.go:34) is a pure alias of model.ValidExclusive; since fix-2, command.go:118-119 checks with the alias and prints model.ExclusiveRule, so two names for one rule sit on adjacent lines. Folding them into StartWith and model.ValidExclusive removes exported functions. Carried from final/refactor a1 and a2."
+++

## Fixed since the earlier attempt

- task-1.2-F-1 is fixed. The text is named once: `model.ExclusiveRule`, at internal/model/exclusive.go:13, next to `ValidExclusive` (:19). Both messages use it: internal/config/load.go:348 and internal/jobs/command.go:119. `grep -rn "want a name of"` finds no other production copy. The rest are test assertions that pin the output on purpose (internal/config/heavy_test.go:72, internal/jobs/exclusive_cmd_test.go:21) and plan and spec documents.
- task-1.3-F-1 is fixed. `exclusiveText` is now `jobMarks` (internal/jobs/command.go:238). Its doc (:235-237) names both marks and the empty case, and it matches the body. The start-lock comment names `StartWith` (command.go:155), which the calls at :178 and :182 use. `grep -rn exclusiveText --include='*.go'` finds no match. internal/jobs/wait.go:100 still says "before StartExclusive wrote the supervisor's pid", but this branch did not change wait.go (not in `git diff --stat 009b53e HEAD`). The comment also stays true through the wrapper, so I dropped it as out of scope.
- final/refactor__a1#5 is fixed. internal/engine/record.go:261 is `heavy := task != nil && task.Heavy`. It reuses `task` from record.go:193, and nothing in `writeBrief` assigns `task` again. The misleading `leaf` name is gone.
- final/refactor__a1#4 is partly fixed. The finding above lists what remains.

## Well-shaped

- `model.ExclusiveRule` is in the right place. It sits in the file that owns the rule, its doc says to change it together with `ValidExclusive`, and it adds no package dependency (internal/jobs/exclusive.go already imports `model`).
- Fix-2 kept the error text unchanged, so the tests that pin the output still assert the same string.
- The new `StartWith` doc names the correct split of responsibility. jobs records `Heavy` and `Env` as values and resolves no policy, and `runMain` resolves the policy at the CLI edge.
- The record.go change removes a second lookup with no new logic.
- The a1 assessment of the rest of the branch still holds. That code is unchanged:
  - One exclusive rule.
  - The policy is resolved once and recorded.
  - The env layers nest with no special cases.
  - `Task.Heavy` is one bool.
  - One `graph.RunLine` formatter.
  - `checkHeavy` is a pure check.

## Mechanical checks (fix-2 delta)

- Dead code: none.
  - `model.ExclusiveRule` has two consumers: load.go:348 and command.go:119.
  - `jobMarks` has one consumer: command.go:327, in `jobsMain`.
  - The delta adds no other symbol.
- Duplication: none in the code. The only repeated text is the lock-contract doc on `StartExclusive` and `StartWith`, which is final/refactor__a1#4.
- Hardcodes: the delta adds one literal, the `ExclusiveRule` value. That value replaces two inline copies, and no older named constant has the same meaning.

## Evidence

- final/refactor__a1#4. The `StartExclusive` doc at jobs.go:164-168 reads: "the supervisor takes each lock (see ValidExclusive for the names) before Admit and the child, and keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE, with the parent alive in jobsDir) is not locked again, so a nested job never waits on its own parent." The `StartWith` doc at jobs.go:173-175 reads: "takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns. A name the parent job holds is not locked again." The fix-2 report confirms: "The StartExclusive wrapper's doc was left as it was."
- Declined item. `grep -rn "StartExclusive(" --include='*.go' internal` outside jobs.go finds only internal/jobs/exclusive_test.go:46. `Start` (jobs.go:160) has no production caller; `engine.Start` is a different function. The non-test callers of `jobs.ValidExclusive` are command.go:118, exclusive.go:41 and jobs.go:184, all in its own package.

## Not judged here

- `ExclusiveRule` describes less than `ValidExclusive` checks. It leaves out the first-character rule, the clean-path rule and the no-comma rule. Fix-2 also noted this in its concerns. This is message correctness, which the final reviewer owns. The text is the same as before the fix.
- These items in the fix-2 concerns belong to the final reviewer, or to test review: the test-gap minors, the two design-spec lines, and the missing `--heavy` in the reviewer templates.

## Refactor verdict

Fix the local item and triage the declined one. Three of the four open minors are fixed. One doc touch-up remains, in a branch file: point `StartExclusive` at `StartWith`, and keep one copy of the lock contract. The declined item goes to the human: remove the exported pass-throughs in `internal/jobs`. If the human accepts it, the remaining minor goes away too. I started no jobs. `spindle jobs` shows 30 jobs, all exited, none running.
