+++
status = "pass-minor"
friction = ["the dispatch named no implementer report path; it was found by name at reports/task-2.1__implement.md"]

[[finding]]
severity = "minor"
path = "internal/plan/heavy_test.go"
line = 23
summary = "The brief's decision that heavy on a task with no command is allowed and has no effect has no test. None of the five tests sets heavy = true on a block without test or integration_test."

[[declined]]
path = "internal/plan/diff.go"
reason = "R1's 'a change of heavy alone is a bookkeeping plan change' belongs to task 2.2 (Classify at diff.go:85-95); this diff cannot show it"

[[declined]]
path = "internal/graph/rules.go"
reason = "the Heavy doc's claim that run lines carry spindle run --heavy is built by task 2.3; this task only produces plan.Task.Heavy"
+++

## Spec compliance

Every decision in the brief is built as written. Nothing is missing and nothing extra was added.

- `internal/plan/plan.go:18-19`: `Task` gains `Heavy bool` right after `IntegrationTest`, with the exact doc text from the brief. gofmt splits `Heavy` and `OpenQuestions` into their own alignment group because of the comment line. That output is valid gofmt.
- `internal/plan/parse.go:53`: `rawTask` gains `Heavy bool` with the tag `toml:"heavy"`. `internal/plan/parse.go:229`: `addTask` copies it into `Task.Heavy`. No new check was added, as the brief requires.
- A non-boolean value goes through the existing `decodeBlock` typed-error path (`internal/plan/parse.go:354-357`). That path returns `plan.md:<key line>: key "heavy": ...`. The test checks exactly this.
- New `internal/plan/heavy_test.go` (97 lines) calls `Parse` on inline plan text, as the brief requires.

Review Focus coverage:
- Leaf with `heavy = true`: `TestHeavyLeafTrue` (heavy_test.go:23).
- Parent with `heavy = true`: `TestHeavyParentTrue` (heavy_test.go:34). It also checks that a child without the key stays false.
- Absent key gives false: `TestHeavyAbsentIsFalse` (heavy_test.go:50).
- `heavy = false`: `TestHeavyExplicitFalse` (heavy_test.go:61).
- `heavy = "yes"` fails with an error that names the plan line: `TestHeavyNotBooleanIsError` (heavy_test.go:72). It works out the expected line from the plan text instead of hard-coding it, then checks the `plan.md:<line>:` prefix and the key name.

## Strengths

- The diff is minimal and adds no extra features.
- The tests check real parsed values through `Parse`, not mocks.
- The parent test also checks that the flag does not leak into the child.
- The error test cannot pass by accident on a wrong line, because the expected line comes from the input text.
- The tests use `~~~` fences. That is a supported plan form (`internal/plan/parse.go:324-326`, and `testdata/ok-risk-declared.md` uses `~~~spindle-task`), so the tests take no unsupported path.

## Evidence

- Implementer run `jmxnu7hdi` (step task-2.1/implement, tree a47d0a8): exit 0. The log is the single line `ok github.com/stanlrt/spindle/internal/plan 0.035s`.
- Controller gate `jmxnu8isu` (step task-2.1/code-check, same tree a47d0a8, same command): exit 0. The log is the single line `ok github.com/stanlrt/spindle/internal/plan 0.032s`. Both outputs are clean, with no warnings.
- I re-ran no tests, because the recorded runs answered every doubt. I started no jobs, and `spindle jobs` shows nothing running.
- The package contained the whole of every hunk, so I read no changed file separately. Outside the package I made these checks: the `decodeBlock` error path (parse.go:350-384), Task field use in `diff.go:85-95` (owned by task 2.2), tilde fence support (parse.go:324-326), and the plan's task ownership (docs/spindle/2026-12-14-feat-heavy-commands/plan.md:108-152). No repo instruction file (AGENTS.md, CLAUDE.md) governs `internal/plan`, and the package lists none.

## Finding evidence

- Minor, `internal/plan/heavy_test.go:23`. The brief's Decisions say: "No other check: `heavy` on a task with no command is allowed and has no effect." The code meets this today by construction, because parse.go and validate.go add no rule. But no test pins it down, so a later Validate rule could break it without any failure. One `Parse` and `Validate` case would close the gap: a parent with no `integration_test` and `heavy = true`, or a leaf with no `test` and `heavy = true`.

## Assessment

Task quality: good. It is ready to proceed. The single minor gap is optional polish.
