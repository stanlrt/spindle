+++
status = "pass-minor"
friction = [
  "the a5 package is only the final/fix-4 delta (tree 42214d7 to 5745ab8: internal/jobs/jobs.go, comment-only, +3/-4), not the full branch diff the template describes; the full-branch review is final__review.md (a1)",
  "no controller gate result for the final tree 5745ab8 exists at report time (the ledger has no gate entry); the only recorded run on this tree is final/fix-4's go vet ./internal/jobs/ (job jmxnvdbpb, exit 0), which runs no tests and does not compile internal/engine",
  "the installed spindle at armc-bin predates the branch and rejects --heavy (spindle run --help lists only --step, --deadline, --exclusive), so every recorded check used the raw flock form and no recorded run drives the new CLI flag; only the branch's own tests in internal/jobs/heavy_test.go do",
]

[[finding]]
id = "task-1.2/F-1"
severity = "minor"
path = "internal/model/exclusive.go"
line = 13
summary = "Partly fixed, still applies (plan-mandated text): the copy is gone (one model.ExclusiveRule, used at config/load.go:348 and jobs/command.go:119), but the text still omits the leading-character, clean-path and no-comma parts of ValidExclusive, so `/a,b` or `/a/../b` is refused with 'want ... or an absolute path'; the new doc says the text 'describes' ValidExclusive."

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
reason = "build, vet and tests on the final tree 5745ab8: no controller gate result covers it, and I ran none. The only recorded run on this tree is go vet ./internal/jobs/ (jmxnvdbpb, tree 5745ab8, exit 0), which compiles jobs, config and model but runs no tests and does not compile internal/engine. The fix-4 delta changes only `//` lines. I read the one fix-2 code change outside vet's reach (engine/record.go:261) and found it type-consistent. The controller's final gate still has to run on this tree."

[[declined]]
path = "internal"
reason = "a fresh full read of the branch code outside the fix-4 delta: git diff --stat 42214d7 5745ab8 lists only internal/jobs/jobs.go. I rely on the a1 full-branch review and the a2 to a4 delta reviews for the rest, and re-checked only the cited lines of each open finding plus one named risk in engine/record.go."
+++

## Scope of this attempt

This is the fifth final review. The package covers tree `42214d7` to `5745ab8`. In that range only final/fix-4 changed the tree: `internal/jobs/jobs.go` (+3/-4, comment-only, uncommitted). `git diff --stat 5745ab8` against the working tree lists only the untracked `.xiper-keep`, so the working tree matches the package head. HEAD is still `96b3750`. I did not touch the index, HEAD or the branch.

## Strengths

- Fix-4 changes no code. The hunk touches only the `//` doc lines of StartWith. The signatures of Start, StartExclusive and StartWith and the StartWith body (jobs.go:176 on) are unchanged.
- The StartWith doc (jobs.go:169-175) now states the lock timing once: "takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns". It keeps "Each name must pass ValidExclusive", which matches the check at jobs.go:181-185. The inherited-name clause still matches `splitInherited(names, os.Getenv(envExclusive), parent != "")`.
- A recorded run covers this exact tree: job `jmxnvdbpb` (step final/fix-4, `go vet ./internal/jobs/`, tree `5745ab8d8976...`, exit_code 0).

## Earlier findings verified fixed (not reported)

- final/review__a4#1 (StartWith doc repeats the lock timing): fixed at internal/jobs/jobs.go:169-175. The second sentence ("The supervisor takes each lock before Admit and the child, and keeps it until it returns.") is gone, and the paragraph is reflowed.

## Evidence

- One named risk outside the delta: no recorded run after fix-2 compiles `internal/engine` (`go list -deps ./internal/jobs/` does not include it), and fix-2 changed `internal/engine/record.go:261` to `heavy := task != nil && task.Heavy`. `task` is `p.leaf(s.Task)` (record.go:193). That is the same expression and the same `*plan.Task` type that the old `leaf` variable held, so the change compiles. `pass.leaf` (engine/engine.go:369-374) returns `p.plan.Tasks[id]` for any task id, not only leaves. So a parent task's `heavy = true` reaches its writer briefs' Run lines too, as plan.go:18 describes ("a leaf's Test, a parent's IntegrationTest").
- The other 11 open findings are in files that did not change since a4. I re-read the cited lines on the final tree:
  - model/exclusive.go:13 `ExclusiveRule` is still "want a name of 1-64 characters of [a-z0-9._-] or an absolute path". ValidExclusive (:19-24) also refuses a leading `.`/`_`/`-`, an unclean path and a path with a comma.
  - plan/heavy_test.go sets `heavy = true` only next to `test` (:25) or `integration_test` (:36).
  - jobs/heavy_test.go still has only TestRunHeavyAppliesPolicy (:43), TestRunWithoutHeavyGetsNoPolicyEnv (:86), TestRunHeavyBadConfigStartsNoJob (:108) and TestWithEnv (:123). :96 reads `js[0]` with no length check, :102 is `log, _ := os.ReadFile(got.Log)`, and :115 checks only `strings.HasPrefix(errOut.String(), "spindle run: ")`.
  - joblines_test.go:110-118 (TestCommandHeavy) sets only `Plan.Tasks["1"].Heavy` and checks only the code check and the gate.
  - diff_test.go:209 classifies `diffParse(t, diffBase)` against `base`. :200-206 change `test` or `files` together with `heavy`.
  - config/heavy_test.go:58 is one two-key case.
  - spec:88 still reads `spindle run [--exclusive <name>]... -- <cmd>`. spec:1449 says "The raw `flock` form stays only for shells outside spindle" and spells out no form.
  - task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 still say `spindle run --step <step id> -- <cmd>`. The writer templates (implementer.md:13, fixer.md:20) name `--heavy`.
- Severity of final/review__a1#14: I keep it minor, as a1 to a4 did. The reviewer rail is incomplete, not wrong: `spindle run --step` still works, reviewers run at most one focused test, and run spec R5 scopes the change to writer templates.
- Installed binary: `spindle run --help` from `/home/devs/work/bench-runner/armc-bin/spindle` lists no `--heavy`, but the branch source defines it (internal/jobs/command.go:97). This is a bench-environment gap, not a branch defect. It is why the parent checks (`jmxnulk4s`, `jmxnuk67v`, `jmxnuqe2z`, all exit 0 on the older tree `a8175393`) used the raw `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock` form.
- I ran no tests or builds and started no jobs. `spindle jobs` lists 31 jobs, and every one has an exit code.
- The package names no instruction files, and the repo has none, so no instruction-file rule applies.

## Assessment

The branch is ready to ship after optional polish, once the controller's final gate passes on tree `5745ab8`. Fix-4 closes final/review__a4#1 with a comment-only change and no regression. 11 minor findings remain, all carried over unchanged: test coverage gaps, spec wording, the narrowed ExclusiveRule text, and the reviewer-template gap, which is outside the plan's scope. None of them blocks the branch.
