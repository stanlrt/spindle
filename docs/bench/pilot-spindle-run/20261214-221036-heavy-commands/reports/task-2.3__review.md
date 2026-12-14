+++
status = "pass-minor"

[[finding]]
severity = "minor"
path = "internal/engine/record.go"
line = 261
summary = "The Run section calls p.leaf(s.Task) again although writeBrief already holds it in task (record.go:193), and names it leaf although for a parent fix it is the parent task. Use heavy := task != nil && task.Heavy."

[[finding]]
severity = "minor"
path = "internal/graph/joblines_test.go"
line = 110
summary = "TestCommandHeavy covers a leaf code check, a gate and a nil plan, but not a heavy parent's parent check, which the Review Focus names. Add a case with a parent task: w.command(ParentStep(\"p\", \"check\"), \"p\", ...) carries --heavy only when Plan.Tasks[\"p\"].Heavy is set."

[[declined]]
path = "internal/jobs/command.go"
reason = "spindle run does not define --heavy yet (the runMain flag set at command.go:86 has only step, deadline and exclusive), so a heavy run line exits 2 until Task 1.3 lands. That flag belongs to Task 1.3, not to this diff."

[[declined]]
path = "internal/engine/brief_run_test.go"
reason = "Tests for the heavy ## Run lines of writer briefs (the record.go change) belong to Task 2.4, which consumes graph.RunLine."
+++

## Spec compliance

- `RunLine(step, shell, cmd, heavy bool)` matches the brief. Heavy output is `spindle run --step <step> --heavy -- <shell words> '<cmd>'` (rules.go:429-434). The doc comment is updated.
- Non-heavy output is byte-identical to before: `flag` is `""`, so the string is `"spindle run --step " + step + " " + "-- " + ...`, the same as the old `" -- "`. TestRunLine (joblines_test.go:99) checks both lines as exact strings.
- `walker.command` keeps its signature and passes `w.heavy(task)` (rules.go:415). `walker.heavy` (rules.go:419) applies the brief's four conditions exactly: `task != ""`, `Plan != nil`, `Tasks[task] != nil`, `Heavy`.
- The call sites match the brief's keying. The code check passes the leaf id (itemcheck.go:101), the parent check passes the parent id (itemcheck.go:271), and gates pass `""` (runfinish.go:331), so a gate is never heavy. Parents are stored in `Plan.Tasks` (parse.go:238-241), and `plan.Task.Heavy` documents that it applies to a parent's IntegrationTest (plan.go:18). So a heavy parent's parent check does get `--heavy`. I verified this by reading the code. No test covers it (F-2).
- record.go sets `heavy` = `p.leaf(s.Task) != nil && .Heavy` (record.go:261-262), as the brief requires. A final fix has no task, so its gate lines are not heavy.
- Tests: TestRunLine has the heavy case the brief requires. TestCommandHeavy (joblines_test.go:110) builds the walker as TestDecideJobLineOncePerStep does. It checks that the code check has `--heavy` when the task is heavy and not otherwise, that the gate never has it, and that a nil plan gives no `--heavy`.
- Missing, extra or misunderstood requirements: none.

Implementer report check: the report says "a parent fix brief is not heavy" because it uses `p.leaf`. That is wrong. `p.leaf` returns `p.plan.Tasks[id]` for any id, parents included (engine.go:369-374). So a heavy parent's fix brief does carry `--heavy`. The code is correct and agrees with the walker's parent check. Only the report's claim is inaccurate. The report also says the tests were not run red first.

## Named risks checked

- Changed `RunLine` contract: the only non-test callers are rules.go:415 and record.go:264. No other callers exist.
- Something that parses `Step.Run` or `spindle run` lines: `check-shell` treats any `spindle run` invocation as safe (shellcheck.go:86), and `stepGuard` uses only the parsed step id (jobcmd.go:247). Neither one is affected by the new boolean flag.
- Test isolation: TestCommandHeavy changes `in.Plan.Tasks["1"].Heavy` in place. `baseInput` builds a new plan with `mkPlan` on each call (helpers_test.go:87), and no graph test calls `t.Parallel`, so the change does not leak into other tests.

## Evidence

- Controller gate `task-2.3/code-check`: status `pass` (job jmxnucrg5, exit 0). Its log shows `ok internal/graph 0.083s` and `ok internal/engine 8.371s`. There are no warnings.
- The implementer's run (job jmxnubr4j) shows the same result.

## Strengths

- The non-heavy path's output is unchanged, and an exact-string test pins it.
- The `heavy` predicate is a small named helper with one doc line. `command` stays a one-liner.
- The nil-plan case is tested, although the brief's test list did not name it.

## Assessment

Task quality: good. Two minor polish and coverage items, no blockers.
