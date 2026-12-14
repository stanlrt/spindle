+++
status = "fixed"
friction = []

[[finding]]
severity = "minor"
path = "docs/spindle/2026-12-14-feat-heavy-commands/plan.md"
line = 50
summary = "Task 1.2 points at the wrong line: the user-only key list in `apply` is at `internal/config/load.go:347`; line 361 is the `applyRoles` call. Replace `user-only key list in `apply` (`load.go:361`)` with `user-only key list in `apply` (`load.go:347`)`."

[[finding]]
severity = "minor"
path = "docs/spindle/2026-12-14-feat-heavy-commands/plan.md"
line = 82
summary = "Task 1.3 helper pointers are wrong, and nothing keeps the test policy lock off `/tmp/go-heavy.lock`. `cleanupJob` is in `internal/jobs/jobs_test.go:187`, not `exclusive_test.go`. The leaf's own test command runs under `flock /tmp/go-heavy.lock` (plan line 97), so a heavy_test policy that names that path makes the job queue until the test times out. Replace `withHostDir` and `cleanupJob` (`exclusive_test.go`), with `withHostDir` (`exclusive_test.go:32`), `cleanupJob` (`jobs_test.go:187`), and append to that bullet: `The policy lock in these tests is a name under withHostDir (for example heavy-t), never /tmp/go-heavy.lock: the leaf's own test command holds that file through flock, so the job would queue until the test times out.`"

[[finding]]
severity = "minor"
path = "docs/spindle/2026-12-14-feat-heavy-commands/plan.md"
line = 214
summary = "Task 3.3 does not update the design spec §5.2 Implementer contract (`docs/specs/2026-12-13-spindle-design.md:806`, `serialize with spindle run --exclusive, never a raw flock`). The §10.1 capability table (line 1353) names §5.2 as the raw-flock fallback for harnesses without the check-shell hook, so §5.2 would lag the templates Task 3.1 changes. Add after the raw `flock` bullet: `- §5.2 Implementer contract: serialize with `spindle run --exclusive`, never a raw `flock`; becomes run other heavy commands with `spindle run --heavy`, never with worker limits, lock files or a raw `flock`; serialize other commands with `spindle run --exclusive`;. It is the fallback for harnesses without the check-shell hook (§10.1 capability table, raw flock interception row), so it must match the templates of Task 3.1.`"
+++

Full review of all 10 leaves against spec R1-R5 and the code at 25be198. Every finding is minor. The proposed plan at `.spindle/runs/20261214-221036-heavy-commands/steps/plan-review/plan.proposed.md` carries all three fixes as task-body prose only: no `spindle-task` block changes. `spindle plan check` prints `ok: 13 tasks, 10 leaves` on it.

Checked and clean:

- Import graph. `config` does not depend on `jobs` (`go list -deps ./internal/config/`), so `jobs` -> `config` (1.3) and `config` -> `model` (1.2) add no cycle. The hook pattern (`jobs.Admit`, `RegisterRunRoot`, `RegisterStepGuard`) exists only to break real cycles; no rule or test forbids `jobs` importing `config`.
- Shared vocabulary. Each shared symbol has one producer. Every `consumes` edge names a produced symbol, so there is no phantom edge. Batches order 1.1 -> 1.2 -> 1.3 and 2.1 -> 2.2/2.3 -> 2.4.
- Package breaks. 1.1 and 1.3 (package `jobs`) rename nothing the other uses: `ValidExclusive` and `StartExclusive` stay. Every `RunLine` caller (`rules.go:415`, `record.go:262`, `joblines_test.go:99`) is in 2.3. `config.Machine`, `jobs.Job` and `plan.Task` have no positional literals or `==` comparisons.
- R4 coverage. Run lines come only from `walker.command` and `record.go`. Final fixes are emitted with task "" (`runfinal.go:455`), so their gate lines are never heavy. A parent fix carries the parent id, so `p.leaf` returns the parent. `check-shell` allows any `spindle run ...` without parsing its flags (`shellcheck.go:86`). Fuzz and oracle never parse run lines. No engine golden or other test copies the changed template or message text.
- R1 bookkeeping. `Classify` compares named fields, not block text, and bookkeeping adoption takes the whole live plan (`runplan.go`).
- Risk tags. 1.3 `process-control` fits. 2.3 `cross-module-invariant` fits: the engine goldens outside its files depend on non-heavy lines staying byte-identical, and its leaf test does not run `Golden`. The other leaves correctly have `[]`.
- Not raised. Keeping `StartExclusive` as a thin wrapper and duplicating the `TestValidExclusive` cases are both forced by `max_files = 3`. Size is 2504 words for a 395-word spec, in line with earlier plans in this repo, and the only code body is the small `Heavy` type.
