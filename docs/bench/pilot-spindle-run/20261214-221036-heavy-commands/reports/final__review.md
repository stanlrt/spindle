+++
status = "pass-minor"
friction = [
  "the brief's Inputs list report paths, not finding ids; reviewers of tasks 1.2, 1.3 and 2.2 all used F-1/F-2, and recordFindings (internal/graph/runfinal.go:526-552) keys findings by id across the whole run, so task-1.3's F-1/F-2 replaced task-1.2's and task-2.2's in state.json; those four minors are re-reported here as task-1.2/F-1, task-1.2/F-2, task-2.2/F-1 and task-2.2/F-2",
  "no controller gate result for the final tree existed at report time (ledger has no gate entry; phase just entered main.final); the evidence is the three parent checks",
  "the review package lists the untracked environment file .xiper-keep; no task commit carries it (engine stages declared paths only, internal/engine/auto.go:30), so it is not a branch change",
]

[[finding]]
id = "task-2.1/review__a1#1"
severity = "minor"
path = "internal/plan/heavy_test.go"
line = 23
summary = "Still applies: no test sets heavy = true on a task with no test or integration_test, so the brief's 'allowed and has no effect' decision is unpinned."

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
id = "F-3"
severity = "minor"
path = "internal/jobs/heavy_test.go"
line = 96
summary = "Still applies (task 1.3): js[0] is read without a length check (an index panic aborts the package), the ReadFile error at :102 is dropped, and :115 checks only the shared `spindle run: ` prefix."

[[finding]]
id = "task-3.3/review__a2#1"
severity = "minor"
path = "skills/writing-plans/SKILL.md"
line = 95
summary = "Still applies: 'Do not stop for approval.' (was 'plan approval') widens the rule to the whole run; restore 'plan' (body is at 498 of 500 words)."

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
severity = "minor"
path = "templates/task-reviewer.md"
line = 18
summary = "Plan defect (R5 names only writer templates): task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while spec:1448-1449 says agents run every Go compile, test or lint run with --heavy; a reviewer's one focused Go test runs without the machine policy."

[[declined]]
path = "."
reason = "whole-repo build, vet and lint: no recorded run covers packages outside the parent checks (for example internal/admit, which reads config.Machine, and the rest of internal/engine beyond -run 'Brief|RunCommands|Golden'); the final gates have not run yet and I ran none"

[[declined]]
path = "internal/jobs/scope_linux.go"
reason = "policy env delivery in systemd scope mode: I did not read buildChild; the task-1.3 review read it (scope_linux.go:60) and found cmd.Env carried through"
+++

## Strengths

- The cross-task contracts line up. `plan.Task.Heavy` (task 2.1, parse.go) feeds `walker.heavy` (task 2.3, rules.go:419) and the writer `## Run` lines (record.go:261-264). Both go through `graph.RunLine`, which prints `--heavy`. `runMain` parses that flag (task 1.3, command.go:128). All callers of the changed `RunLine` signature are updated (rules.go:415, record.go:264).
- One exclusive rule serves both sides. `model.ValidExclusive` (task 1.1) checks config entries in `checkHeavy` (task 1.2, load.go:348) and CLI/job names through `jobs.ValidExclusive`. `exclusiveName` now exists only in `internal/model`.
- Step identity is safe. Graph and engine never parse a job's argv or the Run string. A command step's job is matched by step id, and `liveDuplicate` compares argv after flag parsing (wait.go:158-169). So `--heavy`, or a bookkeeping toggle of `heavy` that changes a Run line mid-run, does not orphan a job.
- Error path: a config load error under `--heavy` returns 1 before the `.start.lock` and before any record is written (command.go:128-134).
- Nesting: the policy's locks join `job.Exclusive`, so they pass to nested jobs through `SPINDLE_EXCLUSIVE`. A nested `spindle run --heavy` inherits them and does not wait on its own parent. Names are deduplicated (`slices.Compact`). Policy env is applied before the tags (jobs.go:391), so spindle's tags win.
- Parent fix briefs key `heavy` on the parent task (record.go:303-307; `p.leaf` returns any task, engine.go:369-374). That matches the walker's parent check. Final-fix gate lines are never heavy.
- Design spec, writer templates and check-shell message agree with each other (spec:370-392, 823-826; templates/implementer.md:13, templates/fixer.md:20; internal/shellcheck/command.go:22).
- Plan completeness: R1-R5 of the run spec are each built. The plan edits shown in the package (load.go line ref, helper refs, §5.2 decision) are prose corrections that the tasks then followed.

## Earlier findings verified fixed (not reported)

- task-3.3 F-1 (important): SKILL.md:74 says "the same state" again, and SKILL.md:78 says "a rule the task's tests cannot see" again.
- task-3.3 F-2: spec:670 adds "(adopted without a plan review)".
- task-3.3 F-3: spec:375-377 states the R2 validation rules, and spec:669 says "Absent means not heavy."
- task-3.3 F-4: spec:1448-1449 covers "Go builds, tests and lint runs".

## Evidence

- Re-reported minors: I re-checked each one against the final working tree at the cited lines with grep. Line numbers moved only for task-1.2/F-1's CLI copy (command.go:116 to 118).
- New minor (reviewer templates): the run spec R5 (docs/spindle/2026-12-14-feat-heavy-commands/spec.md) names "implementer and fixer templates" only. The three reviewer templates still say "Run long commands through `spindle run --step <step id> -- <cmd>`". The design spec now tells agents to run every Go test with `--heavy` (spec:1448-1449). check-shell refuses a raw `flock` outside `spindle run`, so a reviewer has no documented way to apply the policy. This is not a regression: the reviewer templates did not name `--exclusive` before the branch either. Fix: add "add `--heavy` after the step id for a heavy command" to the three rails.
- Recorded runs on the final tree, all exit 0, all from `spindle jobs`:
  - parent-1/check `jmxnulk4s`: model, config, jobs.
  - parent-2/check `jmxnuk67v`: plan, graph, fuzz, and engine `-run 'Brief|RunCommands|Golden'`.
  - parent-3/check `jmxnuqe2z`: templates, skills, shellcheck.
  - Every task code-check also exited 0.
- I ran no tests and started no jobs. `spindle jobs` shows every job ended.
- The repo has no instruction files (AGENTS.md, CLAUDE.md), and the package names none, so no instruction-file rule applies.

## Assessment

Ready to ship after optional polish. The tasks integrate correctly, every run-spec requirement is built, and the one important finding of the run (task-3.3 F-1) is fixed. What remains is 13 carried-over minors (test coverage, comments, doc wording) and one minor plan-scope gap in the reviewer templates. None of them blocks the branch. The final gates still have to pass.
