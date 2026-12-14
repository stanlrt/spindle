+++
status = "pass-minor"
friction = [
  "the a2 package is only the delta since the first final review (tree a817539 to e24422e: one line of skills/writing-plans/SKILL.md), not the full branch diff the template describes; the full-branch review is final__review.md (a1)",
  "no controller gate result for the final tree exists at report time (ledger has no gate entry; state.json has no gate step); the evidence is the recorded parent checks and the fixer's report",
  "final/fix-1 ran `go test ./skills/...` outside `spindle run`, so its only evidence is the fix report; no job record exists for it",
  "the brief's open list omits the final/refactor a1 minor at internal/jobs/jobs.go:173 (StartWith doc names the StartExclusive wrapper), probably because it had no id; it still applies on the final tree, and final/refactor a2 owns it",
]

[[finding]]
id = "task-2.1/review__a1#1"
severity = "minor"
path = "internal/plan/heavy_test.go"
line = 23
summary = "Still applies: no test sets heavy = true on a task with no test or integration_test, so the brief's 'allowed and has no effect' decision is unpinned."

[[finding]]
id = "F-1"
severity = "minor"
path = "internal/jobs/command.go"
line = 234
summary = "Still applies (task 1.3): the exclusiveText doc says it returns `excl=...` or \"\", but it now also returns `heavy` and `heavy excl=...`; the comment at command.go:155 still names StartExclusive."

[[finding]]
id = "F-2"
severity = "minor"
path = "internal/jobs/heavy_test.go"
summary = "Still applies (task 1.3): no test of --heavy with no policy (records Heavy, adds no env or locks), of the heavy field in spindle jobs --json, or of a plain run with a broken user config."

[[finding]]
id = "task-2.3/review__a1#1"
severity = "minor"
path = "internal/engine/record.go"
line = 261
summary = "Still applies: the Run section calls p.leaf(s.Task) again although writeBrief holds it in task (record.go:193), and names it leaf although it can be a parent."

[[finding]]
id = "task-2.3/review__a1#2"
severity = "minor"
path = "internal/graph/joblines_test.go"
line = 110
summary = "Still applies: TestCommandHeavy has no heavy parent's parent-check case (ParentStep with Plan.Tasks[parent].Heavy)."

[[finding]]
id = "F-3"
severity = "minor"
path = "internal/jobs/heavy_test.go"
line = 96
summary = "Still applies (task 1.3): js[0] is read without a length check (an index panic aborts the package), the ReadFile error at :102 is dropped, and :115 checks only the shared `spindle run: ` prefix."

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
id = "task-1.2/F-1"
severity = "minor"
path = "internal/config/load.go"
line = 348
summary = "Still applies (plan-mandated): the exclusive-rule text is a second literal copy of internal/jobs/command.go:118 and omits the leading-character, clean-path and no-comma parts of model.ValidExclusive."

[[finding]]
id = "task-1.2/F-2"
severity = "minor"
path = "internal/config/heavy_test.go"
line = 58
summary = "Still applies: the sorted-order stability case uses one two-key Load, so a regression to map-order checking passes about half the time."

[[finding]]
id = "final/review__a1#14"
severity = "minor"
path = "templates/task-reviewer.md"
line = 18
summary = "Still applies (plan defect, R5 names only writer templates): task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while spec:1448-1449 says agents run every Go compile, test or lint run with --heavy."

[[declined]]
path = "."
reason = "whole-repo build, vet and lint on the final tree: no gate result exists yet, and I ran no tests; the recorded parent checks cover model, config, jobs, plan, graph, fuzz, engine (-run 'Brief|RunCommands|Golden'), templates, skills and shellcheck only"

[[declined]]
path = "internal/jobs/jobs.go"
reason = "the final/refactor a1 minor at jobs.go:173 is not in this brief's open list; I confirmed the text is unchanged but leave its judgment to final/refactor a2"
+++

## Scope of this attempt

This is the second final review. The package covers tree `a817539` to `e24422e`. Since the first final review (final__review.md, `pass-minor`), only final/fix-1 has changed the tree. It changes one line of `skills/writing-plans/SKILL.md`, and the change is uncommitted in the working tree (`git diff --stat`: 1 file, +1/-1). Tree `a817539` is HEAD `96b3750` plus the untracked `.xiper-keep`. The branch's code, tests, templates and design spec are the same as in the first review. I re-checked every listed open finding against the final tree. I also checked the one-line delta for regressions.

## Strengths

- The fix restores the base wording exactly. SKILL.md:95 now ends "Do not stop for plan approval.", the same sentence as base commit `25be198` (line 94 there). The rule once again covers only plan approval. It no longer reads as an override of the `kind: human` stops in the `spindle` skill.
- The fix is within the skill limits. The body has 499 words (`strings.Fields`, as in skills/skills_test.go:46), and the limit is 500. No test or golden file pins the old wording: a repository-wide grep finds "stop for … approval" only at SKILL.md:95.
- The cross-task integration from the first review still holds, because no code changed. `plan.Task.Heavy` goes to `walker.heavy` and the `## Run` lines, then to `graph.RunLine` and `--heavy`, then to `runMain`. `model.ValidExclusive` is the one exclusive rule.

## Earlier findings verified fixed (not reported)

- task-3.3/review__a2#1, which the final/refactor a1 reviewer raised to important: skills/writing-plans/SKILL.md:95 reads "Do not stop for plan approval." again.

## Evidence

- I re-checked each re-reported minor at its cited line on the final tree, and none has moved. Examples:
  - command.go:234-235 still says "`excl=a,^b` … or \"\"", but :241-246 adds "heavy ". :155 still names StartExclusive.
  - record.go:261-262 still calls `leaf := p.leaf(s.Task)` again.
  - joblines_test.go:110 TestCommandHeavy has only a leaf code-check case, a gate case and a nil-plan case.
  - heavy_test.go:96 reads `js[0]` with no length check, :102 drops the ReadFile error, and :115 checks only the `spindle run: ` prefix. No jobs test asserts the JSON `heavy` field, a no-policy `--heavy` run, or a plain run with a broken config.
  - plan/heavy_test.go sets `heavy = true` only next to `test` (:25) or `integration_test` (:36).
  - diff_test.go:209 compares diffBase with itself. :202 and :205 change the test or files too.
  - load.go:348 and command.go:118 carry the same literal.
  - config/heavy_test.go:58 is one two-key case.
  - spec:88 has no `--heavy`, and spec:1449 says "The raw `flock` form" with no form spelled out.
  - The three reviewer templates' run rails (task-reviewer.md:18, final-reviewer.md:17, refactor-reviewer.md:13) have no `--heavy`.
- The recorded runs, all from `spindle jobs`, all exited 0 on the code tree, which this fix does not change: parent-1/check `jmxnulk4s`, parent-2/check `jmxnuk67v` and parent-3/check `jmxnuqe2z`. Every task code-check also exited 0. The fix's only test is `go test ./skills/...`, which is `ok` in the final__fix-1 report.
- I ran no tests and started no jobs. `spindle jobs` shows that every job has ended.
- The repo has no instruction files, and the package names none.

## Assessment

The branch is ready to ship after optional polish. The one important finding of the final phase (the widened "approval" rule) is fixed with no regression. The 13 remaining findings are minors carried over from earlier steps: test coverage, comments, doc wording and a reviewer-template gap that is out of plan scope. None of them blocks the branch. The final gates still have to run on tree `e24422e`.
