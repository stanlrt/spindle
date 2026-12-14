+++
status = "pass-minor"

[[finding]]
id = "F-1"
severity = "minor"
path = "internal/plan/diff_test.go"
line = 209
summary = "The 'unchanged heavy' case compares the base plan with itself, so heavy is unset on both sides. It repeats TestClassifyNone 'same' (diff_test.go:35) and never pins heavy = true on both sides. A wrong compare such as `nt.Heavy` or `ot.Heavy || nt.Heavy` passes all four cases. Fix: classify the heavy-only plan against a fresh parse of the same edit and expect ChangeNone."

[[finding]]
id = "F-2"
severity = "minor"
path = "internal/plan/diff_test.go"
line = 202
summary = "No case observes the brief's `differ[id] = true` for heavy. In both structural cases the same task already differs by test or files, so the result is the same without the heavy flag. Fix: toggle heavy on task 1.1, change task 2's test, and expect Tasks [1.1 2]."
+++

## Spec compliance

- `internal/plan/diff.go:92` adds `ot.Heavy != nt.Heavy` to the produces and consumes condition, so it sets `bookkeeping = true` and `differ[id] = true`, as the brief decides.
- `internal/plan/diff.go:17` now reads `only produces, consumes, heavy or shared-symbols rows differ.`, which matches the brief word for word.
- `internal/plan/diff_test.go:194` `TestClassifyHeavy` covers each Review Focus case:
  - Heavy only gives `ChangeBookkeeping` with nil `Tasks` and nil `Added`.
  - Heavy with a changed `test` gives `ChangeStructural` with `[1]`.
  - Heavy with an added file gives `ChangeStructural`. Without heavy, this edit is files-added, so the case does test the `bookkeeping && len(added) > 0` route.
  - Unchanged heavy gives `ChangeNone`, but it is a weak form of this case (F-1).
- Missing: none. Extra: none. Misunderstood: none.
- Each `edit` anchor in the new test is present exactly as written in `diffBase` (diff_test.go:9-13). The `edit` helper fails on a missing anchor (diff_test.go:26), so no case is a silent no-op.

## Named risk checked

- A changed `ChangeBookkeeping` contract affects its callers. `internal/graph/runplan.go:157-160` adopts a bookkeeping change without a plan review. `runplan.go:372` (`plaAdoptEdit`) adopts the whole live plan by `LiveHash`, so a heavy-only edit does reach the adopted plan, and through it the run lines. The ruling texts (`runplan.go:58-60`) say only "bookkeeping-only", so they stay correct. The design doc sentence for this rule is at `docs/specs/2026-12-13-spindle-design.md:667`, which task 3.3 owns.

## Evidence

- Red run before the change: job jmxnubp3f exited 1 with `diff_test.go:198: heavy only: Classify = {Kind:none ...}, want bookkeeping`. This also shows the parser already reads `heavy` (task 2.1).
- Implementer's green run: job jmxnuc4f9, tree 83bb83e6, exit 0, output `ok github.com/stanlrt/spindle/internal/plan`.
- Controller gate `task-2.2/code-check`: job jmxnucgmk, tree 83bb83e6 (the package end tree), exit 0, same clean output with no warnings.
- The package names no instruction files, and the repo has no AGENTS.md or CLAUDE.md at the root, under `internal/` or under `internal/plan/`.
- I ran no tests and started no jobs.

## Strengths

- The change is minimal and sits where the brief says. It reuses the existing switch, so heavy-only, heavy with structural changes and heavy with added files follow the existing rules with no new branch.
- The test was written first, and the recorded red run shows that it failed before the fix.
- The heavy-only case also asserts nil `Tasks` and nil `Added`, not only the kind.

## Assessment

Task quality: good. Two test-coverage gaps are polish and do not block the task.
