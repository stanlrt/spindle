+++
status = "pass-minor"
friction = [
  "the a3 package is only the final/fix-2 delta (tree e24422e to 83da5e6: 5 Go files), not the full branch diff the template describes; the full-branch review is final__review.md (a1), and outside these 5 files and the fix-1 SKILL.md line the tree is the same as a1's",
  "no controller gate result for the final tree 83da5e6 exists at report time (the ledger has no gate entry), and final/fix-2 ran gofmt, go build, go vet and go test outside spindle run, so no job record covers the changed Go code; only the fix report claims they passed",
]

[[finding]]
id = "task-1.2/F-1"
severity = "minor"
path = "internal/model/exclusive.go"
line = 13
summary = "Partly fixed, still applies (plan-mandated text): the copy is gone (one model.ExclusiveRule, used at config/load.go:348 and jobs/command.go:119), but the text still omits the leading-character, clean-path and no-comma parts of ValidExclusive, so `/a,b` or `/a/../b` is refused with 'want ... or an absolute path'; the new doc says the text 'describes' ValidExclusive."

[[finding]]
severity = "minor"
path = "internal/jobs/wait.go"
line = 100
summary = "Stale name, same drift as F-1's command.go:155 part, which fix-2 fixed only there: 'A record read before StartExclusive wrote the supervisor's pid' names StartExclusive, but the branch moved the start body to StartWith (jobs.go:178), which runMain now calls directly (command.go:179, :183). Fix: say StartWith."

[[finding]]
id = "task-2.1/review__a1#1"
severity = "minor"
path = "internal/plan/heavy_test.go"
line = 23
summary = "Still applies: no test sets heavy = true on a task with no test or integration_test, so the brief's 'allowed and has no effect' decision is unpinned."

[[finding]]
id = "F-2"
severity = "minor"
path = "internal/jobs/heavy_test.go"
summary = "Still applies (task 1.3): no test of --heavy with no policy (records Heavy, adds no env or locks), of the heavy field in spindle jobs --json, or of a plain run with a broken user config."

[[finding]]
id = "F-3"
severity = "minor"
path = "internal/jobs/heavy_test.go"
line = 96
summary = "Still applies (task 1.3): js[0] is read without a length check (an index panic aborts the package), the ReadFile error at :102 is dropped, and :115 checks only the shared `spindle run: ` prefix."

[[finding]]
id = "task-2.3/review__a1#2"
severity = "minor"
path = "internal/graph/joblines_test.go"
line = 110
summary = "Still applies: TestCommandHeavy has no heavy parent's parent-check case (ParentStep with Plan.Tasks[parent].Heavy)."

[[finding]]
id = "task-2.2/F-1"
severity = "minor"
path = "internal/plan/diff_test.go"
line = 209
summary = "Still applies: the 'unchanged heavy' case classifies diffBase against itself, so heavy is unset on both sides; a compare such as `nt.Heavy` would still pass."

[[finding]]
id = "task-2.2/F-2"
severity = "minor"
path = "internal/plan/diff_test.go"
line = 202
summary = "Still applies: no case observes differ[id] = true for a heavy-only toggle; in both structural cases the same task already differs by test or files."

[[finding]]
id = "task-1.2/F-2"
severity = "minor"
path = "internal/config/heavy_test.go"
line = 58
summary = "Still applies: the sorted-order stability case uses one two-key Load, so a regression to map-order checking passes about half the time."

[[finding]]
id = "task-3.3/review__a2#2"
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 88
summary = "Still applies (plan-mandated): the command table row is still `spindle run [--exclusive <name>]... -- <cmd>` and does not name --heavy."

[[finding]]
id = "task-3.3/review__a2#3"
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 1449
summary = "Still applies: 'The raw flock form stays only for shells outside spindle' refers to a form the paragraph no longer spells out."

[[finding]]
id = "final/review__a1#14"
severity = "minor"
path = "templates/task-reviewer.md"
line = 18
summary = "Still applies (plan defect, R5 names only writer templates): task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while spec:1448-1449 says agents run every Go compile, test or lint run with --heavy."

[[declined]]
path = "."
reason = "build, vet and tests on the final tree 83da5e6: no gate result or job record covers the fix-2 Go code, and I ran none; I closed the compile risks by reading (see Evidence), and the controller's final gate still has to run on this tree"

[[declined]]
path = "internal"
reason = "a fresh full read of the branch code outside the fix-2 delta: the tree outside the 6 changed files is the same as at a1 (git diff --stat a8175393 83da5e63), so I rely on the a1 full-branch review for it and re-checked only the cited lines of each open finding"
+++

## Scope of this attempt

This is the third final review. The package covers tree `e24422e` to `83da5e6`. In that range only final/fix-2 changed the tree: 5 Go files, +20/-12, all uncommitted. The working tree is the same as the package head (a temporary-index snapshot gives `83da5e6`). Since a1, the only other change is the fix-1 line in `skills/writing-plans/SKILL.md` (`git diff --stat a8175393 83da5e63`: 6 files).

## Strengths

- The fix-2 delta changes no behaviour, and the error text stays byte-identical. `fmt.Errorf("machine.heavy.exclusive: %q: %s", arg, model.ExclusiveRule)` (load.go:348) and `"spindle run: exclusive %q: %s\n"` (command.go:119) give exactly the literals that config/heavy_test.go:72 and jobs/exclusive_cmd_test.go:21 assert. No user-facing message changed, so there is no compatibility risk.
- The new `jobs` dependency on `model` adds no import cycle. `internal/model` imports no internal package, and `internal/jobs/exclusive.go:16` already imported `model`. No local name `model` shadows the import in the jobs package.
- The rename is complete. `jobMarks` is defined once (command.go:238) and used once (command.go:327). No Go file still names `exclusiveText`. Only the plan's prose names it (plan.md:88), and that is history.
- record.go:261 `heavy := task != nil && task.Heavy` uses the same `p.leaf(s.Task)` result as before (record.go:193). Nothing in `writeBrief` assigns `task` again. The `task :=` at :290 is in `runCommands`. Parent fixes still key on the parent task, and final-wave lines (task "") are still never heavy.
- The cross-task chain from a1 still holds, because no seam changed: `plan.Task.Heavy` goes to `walker.heavy` and the writer `## Run` lines, then to `graph.RunLine` with `--heavy`, then to `runMain`, then to `StartWith`. `model.ValidExclusive` is still the one exclusive rule.
- The final commit will not carry the untracked `.xiper-keep`. The fix-wave commit stages only `DiffNames(base, reviewTree)` (internal/engine/auto.go:324, :351). The base is the first pending wave's base tree (`a8175393`). Both trees hold the same `.xiper-keep`, and `state.json` lists it in `start_dirty`.

## Earlier findings verified fixed (not reported)

- F-1 (task 1.3): command.go:235-237 now documents `jobMarks` as `heavy`, `excl=a,^b`, both joined by a space, or "". command.go:156 now names StartWith.
- task-2.3/review__a1#1: record.go:261 reuses `task`. The second lookup and the `leaf` name are gone.
- final/refactor__a1#4 is in the refactor reviewer's lane, and I only note it here. jobs.go:173-177 now holds the lock semantics on StartWith, and jobs.go:136-137 points Job.Exclusive at StartWith.

## Evidence

- task-1.2/F-1, narrowed. `grep "want a name of 1-64"` finds the text only at model/exclusive.go:13 and in the two test assertions, so the copy is fixed. The part that still applies is the text itself. `ValidExclusive` (exclusive.go:15-24) also refuses a name that starts with `.`, `_` or `-`, an unclean absolute path and an absolute path with a comma. The message names none of these, and for `/a,b` it says "or an absolute path" although the input is one. The new doc comment "Change it with ValidExclusive, which it describes" claims more than the text gives. The plan mandates the literal (plan.md:68), and two tests pin it, so the fix also changes those tests.
- New, wait.go:100. This file is not on the branch (`git diff --stat 25be198 HEAD -- internal/jobs/wait.go` is empty). Its comment named the function that held the start body at base. The branch moved that body to StartWith, and the comment's logic still holds: a record read before the pid is written is a live job. Only the name is stale. It is the same kind of drift that F-1's second part flagged at command.go:155.
- The other 10 re-reported minors are in files that did not change since a2. I re-checked the cited lines on the final tree:
  - plan/heavy_test.go sets `heavy = true` only next to `test` (:25) or `integration_test` (:36).
  - jobs/heavy_test.go:96 reads `js[0]` with no length check, :102 is `log, _ := os.ReadFile`, and :115 checks only the `spindle run: ` prefix.
  - joblines_test.go:110-113 sets only `Plan.Tasks["1"].Heavy`.
  - diff_test.go:209 classifies diffBase against itself, and :200-206 change `test` or `files` together with `heavy`.
  - config/heavy_test.go:58 is one two-key case.
  - spec:88 has no `--heavy`, and spec:1449 says "The raw `flock` form" with no form spelled out.
  - The three reviewer templates (task-reviewer.md:18, final-reviewer.md:17, refactor-reviewer.md:13) say `spindle run --step <step id> -- <cmd>`.
- Severity of final/review__a1#14: I keep it minor, as a1 and a2 did. The rail is incomplete, not wrong: `spindle run --step` is still the right form. The gap is older than the branch (these templates never named `--exclusive`), and the run spec R5 scopes the change to writer templates only.
- Recorded runs: parent-1/check `jmxnulk4s`, parent-2/check `jmxnuk67v` and parent-3/check `jmxnuqe2z` all exited 0 on `a8175393`. That tree predates fix-2's Go changes, so no recorded run covers `83da5e6`. See the first `[[declined]]` entry.
- I ran no tests or builds and started no jobs. `spindle jobs --json` lists 30 jobs, and every one has ended.
- The package names no instruction files, and the repo has none, so no instruction-file rule applies.

## Assessment

Ready to ship after optional polish, once the controller's final gate passes on tree `83da5e6`. Fix-2 cleanly closes two minors and half of a third, with no regression. Error text, contracts and the commit path are all unchanged. 12 minor findings remain:

- 10 carried over unchanged: test coverage, spec wording, and the reviewer-template gap, which is out of plan scope.
- task-1.2/F-1, narrowed to the rule text that does not fully describe `ValidExclusive`.
- 1 new one-word stale comment at wait.go:100.

None of them blocks the branch.
