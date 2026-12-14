+++
status = "pass"

[[declined]]
path = "internal/jobs/command.go"
reason = "The new message tells agents to use `spindle run --heavy -- <cmd>`. That flag is added by task 1.3 (batch 3), so it is not in the tree yet: runMain at internal/jobs/command.go:85-98 defines only --step, --deadline and --exclusive. Whether the flag works is a cross-task question for the whole-branch review."
+++

## Spec compliance

- Requirement 1 (`internal/shellcheck/command.go:22`, the new `message` text): built. A byte-exact comparison of the brief's backtick text with the Go constant returns equal. The text now reads `... Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>`.
- Requirement 2 (`internal/shellcheck/command_test.go:50`, `wantMsg` follows): built. `wantMsg` equals the brief text plus `\n`, which matches how the hook writes the message.
- Review focus, allow and deny cases unchanged: confirmed. The diff changes only these two string constants (2 insertions, 2 deletions; `git diff --stat` on the working tree matches the package). No branch, matcher or exit code changes.
- Missing: none. Extra: none. Misunderstood: none.

## Evidence read

- Implementer report: test-first is shown. Job jmxnu8m3q (tree 29920e6) failed with exit 1. It failed on exactly the three tests that compare against `wantMsg`: `TestCheckShellBoundRun/flock_from_another_checkout_is_denied` (bind_shell_test.go:79), `TestCheckShellCommand/active_run_refuses_flock` (command_test.go:90) and `TestDispatchFactNeverDenies` (command_test.go:239). Job jmxnu8q94 (tree 42369fd) passed with exit 0.
- Controller gate: job jmxnu8zj5, step `task-3.2/code-check`, tree 42369fd9 (the package end tree), exit 0, output `ok github.com/stanlrt/spindle/internal/shellcheck 0.311s`. The output has no warnings.

## Named-risk checks

- Changed contract (the message text) and its consumers: a repo-wide search for `raw flock is refused` finds the text only in command.go:22 and command_test.go:50 in code. All three test consumers compare against the shared `wantMsg` constant, so no stale copy of the old text remains in a test. The old text still appears in docs/plans/2026-12-14-seams.md:2307, which is a historical plan document and not a consumer.
- Validity of the recommended command form: `--step` is optional in `spindle run` (internal/jobs/command.go:88, guarded by `if *step != ""` at :124 and :139). So `spindle run --heavy -- <cmd>` will be a valid invocation once task 1.3 adds the flag. This matches the existing `--exclusive` form, which also leaves out `--step`.
- Instruction files: the review package lists none, and the repo has no AGENTS.md or CLAUDE.md at the root or under internal/.

## Strengths

- The test-first sequence is real and visible in the job records: the same scoped command failed on the old tree and passed on the new one.
- One shared `wantMsg` constant covers all three deny paths (plain active run, bound run from another checkout, dispatch-fact shell call). This keeps the exact text pinned and avoids duplication.
- The change stays inside the two files the brief names, with no scope creep.

## Assessment

Task quality: ready. The diff matches the brief exactly. One cross-task dependency (the `--heavy` flag from task 1.3) is declined to the whole-branch review.
