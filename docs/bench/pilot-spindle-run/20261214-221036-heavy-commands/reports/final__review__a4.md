+++
status = "pass-minor"
friction = [
  "the a4 package is only the final/fix-3 delta (tree 83da5e6 to 42214d7: 2 Go files, comment-only), not the full branch diff the template describes; the full-branch review is final__review.md (a1), and the a3 report covers the fix-2 delta",
  "no controller gate result for the final tree 42214d7 exists at report time (the ledger has no gate entry), and final/fix-3 ran gofmt, go vet and go test outside spindle run, so no job record covers this tree; only the fix report claims they passed",
]

[[finding]]
severity = "minor"
path = "internal/jobs/jobs.go"
line = 171
summary = "New with fix-3: the StartWith doc gives the lock timing twice. :169-170 say it 'takes the locks o.Exclusive names before Admit and the child, keeping each until the supervisor returns', and :171-172 say again 'The supervisor takes each lock before Admit and the child, and keeps it until it returns.' Fix: delete the second sentence and keep 'Each name must pass ValidExclusive.'"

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
reason = "build, vet and tests on the final tree 42214d7: no gate result or job record covers it, and I ran none. The fix-3 delta changes only `//` comment lines, and I read every changed line as a well-formed comment, so it has no compile or behaviour risk. The controller's final gate still has to run on this tree."

[[declined]]
path = "internal"
reason = "a fresh full read of the branch code outside the fix-3 delta: the tree outside internal/jobs/jobs.go and internal/jobs/wait.go is the same as at a3 (git diff --stat 83da5e6 42214d7 lists only these two files). I rely on the a1 full-branch review and the a3 delta review for the rest, and re-checked only the cited lines of each open finding."
+++

## Scope of this attempt

This is the fourth final review. The package covers tree `83da5e6` to `42214d7`. In that range only final/fix-3 changed the tree: `internal/jobs/jobs.go` (+5/-6) and `internal/jobs/wait.go` (+1/-1). Both changes are comment-only and uncommitted. A temporary-index snapshot of the working tree gives `42214d767b1d6c4121f979dbe4577b401b8df996`, so the working tree is the same as the package head. The real index was not touched. HEAD is still `96b3750`.

## Strengths

- Fix-3 changes no code. Both hunks touch only `//` lines. The signatures of `Start`, `StartExclusive` and `StartWith` are unchanged, so callers (command.go:179, :183; exclusive_test.go) are not affected.
- The moved lock contract is accurate on its new owner. StartWith checks each name with `ValidExclusive` (jobs.go:182-185). It splits inherited names with `splitInherited(names, os.Getenv(envExclusive), parent != "")` (jobs.go:193), and `envExclusive` is `"SPINDLE_EXCLUSIVE"` (exclusive.go:24). This matches the doc's "SPINDLE_EXCLUSIVE, with the parent alive in jobsDir" clause.
- The StartExclusive doc is now one line ("StartExclusive is StartWith with only exclusive names", jobs.go:164), which is true: the body is a single call to StartWith with `StartOptions{Exclusive: names}`. Job.Exclusive (jobs.go:136-137) already points at StartWith, so the record docs and the function docs agree.
- No non-test Go comment still names StartExclusive as the start body. `grep -rn StartExclusive` outside tests finds only the wrapper itself (jobs.go:164-165) and its caller Start (jobs.go:161).

## Earlier findings verified fixed (not reported)

- final/review__a3#2 (wait.go stale name): internal/jobs/wait.go:100 now reads "A record read before StartWith wrote the supervisor's pid is a live job, not an ended one." The logic still holds: StartWith writes the record and then the supervisor's pid, and `settle` treats a fresh record with no Ended and a live process as running (wait.go:102-104).
- final/refactor__a1#4 (refactor reviewer's lane, noted only): the full lock contract now sits on StartWith (jobs.go:169-175), and the StartExclusive doc no longer repeats it. The exported pass-throughs stay. Fix-3 left their removal to a human as a scope decision, and this report does not judge it.

## Evidence

- New, jobs.go:171. Fix-3 joined the old StartExclusive text onto the existing StartWith text without merging them. The first sentence (:169-170) already says the locks are taken "before Admit and the child, keeping each until the supervisor returns". The added sentence (:171-172) says the same thing again in other words. The content is not wrong, just repeated. Minor polish.
- The other 11 open findings are in files that did not change since a3 (`git diff --stat 83da5e6 42214d7` lists only jobs.go and wait.go). I re-read the cited lines on the final tree:
  - model/exclusive.go:13 `ExclusiveRule` is still "want a name of 1-64 characters of [a-z0-9._-] or an absolute path". ValidExclusive (:19-24) also refuses a leading `.`/`_`/`-`, an unclean path and a path with a comma.
  - plan/heavy_test.go sets `heavy = true` only next to `test` (:25) or `integration_test` (:36).
  - jobs/heavy_test.go has four tests: TestRunHeavyAppliesPolicy (:43), TestRunWithoutHeavyGetsNoPolicyEnv (:86), TestRunHeavyBadConfigStartsNoJob (:108) and TestWithEnv (:123). None covers --heavy with no policy, the `jobs --json` heavy field, or a plain run with a broken config. :96 reads `js[0]` with no length check, :102 is `log, _ := os.ReadFile`, and :115 checks only the `spindle run: ` prefix.
  - joblines_test.go:110-113 sets only `Plan.Tasks["1"].Heavy` and checks only the code check and the gate.
  - diff_test.go:209 classifies diffBase against itself. :200-206 change `test` or `files` together with `heavy`.
  - config/heavy_test.go:58 is one two-key case.
  - spec:88 has no `--heavy`. spec:1449 says "The raw `flock` form stays only for shells outside spindle" and spells out no form.
  - The three reviewer templates (task-reviewer.md:18, final-reviewer.md:17, refactor-reviewer.md:13) say `spindle run --step <step id> -- <cmd>`.
- Severity of final/review__a1#14: I keep it minor, as a1 to a3 did. The rail is incomplete, not wrong: `spindle run --step` is still a working form. The gap is older than the branch, and run spec R5 scopes the change to writer templates.
- Recorded runs: parent-1/check `jmxnulk4s`, parent-2/check `jmxnuk67v` and parent-3/check `jmxnuqe2z` all exited 0 on tree `a8175393`. That tree is older than fix-2 and fix-3. Fix-3 says `go test ./internal/jobs/` passed in 52.272 s, but it ran outside `spindle run`, so no job record exists for it. See the first `[[declined]]` entry.
- I ran no tests or builds and started no jobs. `spindle jobs` lists 30 jobs, and every one has an exit code.
- The package names no instruction files, and the repo has none, so no instruction-file rule applies.

## Assessment

The branch is ready to ship after optional polish, once the controller's final gate passes on tree `42214d7`. Fix-3 closes the a3 stale-name finding (wait.go:100) and moves the lock contract onto StartWith, with no code change and no regression. 12 minor findings remain:

- 11 carried over unchanged: test coverage, spec wording, the narrowed ExclusiveRule text, and the reviewer-template gap, which is outside the plan's scope.
- 1 new: the StartWith doc says the lock timing twice (jobs.go:171).

None of them blocks the branch.
