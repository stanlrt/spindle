+++
status = "pass"

[[declined]]
path = "internal/engine/record.go"
reason = "The brief run line that carries --heavy is built at record.go:262 (leaf.Heavy) and graph.RunLine at internal/graph/rules.go:429. That code is unchanged in this diff (tasks 2.2/2.3). This task only tests it."

[[declined]]
path = "internal/jobs"
reason = "The goal says `spindle run --heavy` applies [machine.heavy]. That behaviour is built in other tasks (1.x/3.x) and this test-only diff cannot show it."
+++

## Spec compliance

The diff adds only `internal/engine/brief_run_test.go` (+47 lines), as the task's `files` requires. I read the whole diff in the review package. No hunk was cut off.

- `TestBriefRunLineHeavy` (brief_run_test.go:92-112) starts the plan with exactly the leaf block the brief gives: `test = "true"\nheavy = true\nrisk = []\n`. It asserts that the `task-1/implement` brief ends with `spindle run --step task-1/implement --heavy -- sh -c 'true'` followed by `Copy this line; never type a step id.`. Then it writes `a.txt`, records the writer as done and asserts that `task-1/code-check`'s `Run` is exactly `spindle run --step task-1/code-check --heavy -- sh -c 'true'`. This matches the brief word for word.
- `TestBriefRunLineNotHeavy` (brief_run_test.go:116-136) uses the same plan without `heavy`. It asserts both lines without `--heavy`, as the brief requires.
- Missing: none. Extra: none (no production files are touched). Misunderstood: none.

Review focus items:
- Implement brief line: covered by an exact `strings.HasSuffix` on the brief's full tail. That tail includes the blank-line framing and the singular copy line.
- Code-check step line: covered by exact equality on `model.Step.Run`.
- Plan without `heavy`: covered by the second test for both lines.

## Evidence

- Controller gate: job `jmxnuhoqe` (`task-2.4/code-check`) ran the brief's exact test command on tree `0f8947339ef3`, which is the package's tree. It exited 0 with clean output (`ok github.com/stanlrt/spindle/internal/engine 2.380s`). The output has no warnings.
- Implementer run `jmxnugzhf` also exited 0. Its `go test -list` output names both new tests, so `-run 'BriefRunLine'` selects them.
- I re-ran no tests. `gofmt -l` on the file prints nothing.

## Strengths

- The tests drive the real engine paths, not mocks. The brief tail comes from `writeBrief` at internal/engine/record.go:262, where `heavy := leaf != nil && leaf.Heavy`. The code-check `Run` comes from `walker.command` at internal/graph/rules.go:415, which calls `w.heavy(task)`. So both places that emit the flag are covered.
- Neither test can pass vacuously. `e.step` (engine_test.go:281-290) calls `t.Fatalf` when the step is not ready, and both assertions compare full exact strings.
- The two tests run on the same code, so together they show the flag follows the plan input. A `RunLine` that ignored `heavy` would fail the first test. A `RunLine` that always added the flag would fail the second.
- The doc comments and structure follow the neighbouring `TestBriefRunLine*` tests.

## Notes (not findings)

- The two test bodies are near-duplicates. They differ only in the plan text and the expected strings, so a table-driven test could hold both. The brief asks for two named tests, so I do not count this as a defect.
- The implement-brief assertion in `TestBriefRunLineNotHeavy` overlaps `TestBriefRunLine` (done_report_test.go:120-131). What it adds is the non-heavy code-check `Run` assertion.
- The implementer did not watch the tests fail first, because tasks 2.2/2.3 had already built the behaviour. For a task that only adds tests, the heavy/not-heavy pair above stands in for that proof.

## Assessment

Task quality: ready. The diff does what the brief asks, with exact and meaningful assertions on both run-line paths.
