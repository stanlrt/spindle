# Open review minors (B0+ follow-up)

**Spec:** open review minors of the B0+ run (`fix/run-traps`, audited at `37d7595`, re-checked on the merge with main `d06480b`): engine groups E-A to E-I, graph, jobs J-A and J-B, state, runbind, shellcheck, harness, refactors R-1 (`templateFor`), R-2 (path-within helper, plus the `waitJobDirs`/`jobDirsAndToken` duplicate), R-3 (typed step ids), and the CI flake in `TestStallAskDoesNotBlock/alive_job`, and the spec's user-only key list (`machine.max_writers`).
**Goal:** Every minor raised during the B0+ run is fixed in the same PR.

```spindle-run
type = "fix"
slug = "run-traps-minors"
```

Required repo config for this run: `[thresholds] max_files = 5, max_diff_lines = 2000`. No leaf has more than 5 files.

Base: `fix/run-traps` merged with `origin/main` (`d06480b`). The merge changed none of the audited files, so the audit line numbers hold. One Go package dir per leaf where possible. Exceptions: 1.1 (state fields that engine leaves consume), 1.2 (the helper plus its one `review` caller), 5.4 (harness test plus the `claudecode` cap), 6.5 (two one-line R-3 sites). Leaves that share a file sit in different parents. Each later leaf consumes a symbol that the earlier leaf on that file produces. Engine goldens (`internal/engine/testdata/golden`) and stall expectation files must not change. Every R-3 leaf keeps behaviour and output byte-identical. Each leaf ends with its exact `spindle run` line.

Folded items: E-F (`cwdRoot` versus `openHere`) is fixed in 5.1 only: `openHere` accepts a found run with a sweep error, and `internal/engine/new.go` does not change. reprint-template-test is folded into 3.4 (R-1). The `waitJobDirs` duplicate is folded into R-2 (5.1 produces `jobs.JobDirs`, 4.1 uses it). R-3 has no site in `internal/state`. Its scope is graph and engine, plus `internal/status/render.go:404` and `internal/bench/bench.go:131` (6.5). Out of R-3 scope: `internal/fuzz` (the World mirrors the engine on purpose), `internal/review/brief.go:197` (a file name, not a step id), wait-message text and `gate/` ids.

| Symbol | Producer |
|---|---|
| `state.KindReplanKept` | 1.1 |
| `state.RunState.StalePlanReview` | 1.1 |
| `state.StepRecord.Effort` | 1.1 |
| `state.StepRecord.Advisor` | 1.1 |
| `state.StepRecord.Resume` | 1.1 |
| `pathclass.Escapes` | 1.2 |
| `graph.TaskStep` | 1.3 |
| `graph.HumanStep` | 1.3 |
| `graph.FinalFixStep` | 1.3 |
| `graph.JobStopStep` | 1.3 |
| `graph.ChaseStep` | 1.3 |
| `graph.ChaseTarget` | 1.3 |
| `graph.IsTaskStep` | 1.3 |
| `graph.IsHumanStep` | 1.3 |
| `graph.FinalReviewStep` | 1.3 |
| `graph.TemplateFor` | 2.1 |
| `engine.DecodeStop` | 3.1 |
| `engine.recordDispatch` | 3.2 |
| `engine.promptNone` | 3.3 |
| `engine.wakeFail` | 4.1 |
| `engine.otherLeafFiles` | 4.2 |
| `engine.planCopyBefore` | 4.3 |
| `engine.inheritInputs` | 6.3 |
| `graph.IsFinalReview` | 1.3 |
| `jobs.JobDirs` | 5.1 |
| `shellcheck.DecodeCall` | 5.3 |

## Task 1: Shared producers

```spindle-task
id = "1"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state ./internal/pathclass ./internal/review ./internal/graph'
```

### Task 1.1: State fields, friction line, ledger docs

Decisions:
- `internal/state/ledger.go`: add `KindReplanKept = "replan-kept"` (doc: the ledger event of a replan that kept the plan) and add it to the list of known kinds (ledger.go:41).
- `--friction` output (ledger.go:255): an event with an empty `Step` prints `<time RFC3339> <text>`, with no `: ` label, as `RenderLedgerMarkdown` does. With a step, the line stays `<time> <step>: <text>`.
- `LedgerCommand` doc becomes `spindle ledger [--md] [--friction] [--run ID]` and names the friction lines. `Summary` becomes `print the run ledger as JSON lines, markdown with --md, or friction lines with --friction`.
- `internal/state/state.go`: `RunState.StalePlanReview bool` with tag `json:"stale_plan_review,omitempty"`. Doc: true while the latest plan-review was archived as it ran (D2) and no plan-review has started since. `StepRecord` gets `Effort string` (`json:"effort,omitempty"`), `Advisor bool` (`json:"advisor,omitempty"`) and `Resume string` (`json:"resume,omitempty"`). Doc: the dispatch facts the step was emitted with. All are `omitempty`, so an existing state.json reads and writes back the same.
- `TestLedgerFrictionWithRun` (ledger_friction_test.go:68): create two runs in one repo with `NewRun`. Only the first gets `frictionEvents`. `NewRun` makes the second current. Pass `--run <first id>` and expect the 2 friction lines. Assert first that `Active` returns the second run.
Tests (`internal/state/minors_test.go`): `TestLedgerFrictionEmptyStep`, `TestKindReplanKeptKnown` (the kind is in the known list), `TestRecordDispatchFieldsOmitEmpty` (a zero record marshals with no `effort`, `advisor`, `resume` or `stale_plan_review` key, and set values round-trip). Also the updated `TestLedgerFrictionWithRun`.
- `docs/specs/2026-12-13-spindle-design.md` (the user-only list near line 1048): the text `[machine] contain`, `[executor] pass_env` (wrapped across lines 1048-1049) becomes `[machine] contain`, `[machine] max_writers`, `[executor] pass_env`, so the list matches the user-only keys in internal/config/load.go:340. Docs only.
Review Focus: an empty step with `--run`; the known-kind list order; omitempty on `Advisor=false`; the second run really is the active one.

```spindle-task
id = "1.1"
files = ["internal/state/ledger.go", "internal/state/state.go", "internal/state/ledger_friction_test.go", "internal/state/minors_test.go", "docs/specs/2026-12-13-spindle-design.md"]
produces = ["state.KindReplanKept", "state.RunState.StalePlanReview", "state.StepRecord.Effort", "state.StepRecord.Advisor", "state.StepRecord.Resume"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger|TestKindReplanKept|TestRecordDispatch"'
risk = []
```

spindle run --step task-1.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state -run "TestLedger|TestKindReplanKept|TestRecordDispatch"'

### Task 1.2: `pathclass.Escapes` (R-2 helper)

Decisions:
- `internal/pathclass/pathclass.go`: `func Escapes(rel string) bool` returns `rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))`. Doc: reports whether a `filepath.Rel` result leaves its base. It checks only `..`. Callers keep their own `err` and `rel == "."` checks, because the four call sites differ there.
- `internal/review/package.go:252`: the condition becomes `err != nil || rel == "." || pathclass.Escapes(rel)`. Behaviour unchanged.
Tests (`pathclass_test.go`): `TestEscapes`: `..` true, `../x` true, `..x` false, `a/../..` as returned by Rel (that is `..`) true, `.` false, `a` false.
Review Focus: `..x` and `...` are not escapes; the review caller still rejects `.`.

```spindle-task
id = "1.2"
files = ["internal/pathclass/pathclass.go", "internal/pathclass/pathclass_test.go", "internal/review/package.go"]
produces = ["pathclass.Escapes"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/pathclass ./internal/review'
risk = []
```

spindle run --step task-1.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/pathclass ./internal/review'

### Task 1.3: Typed step ids (R-3 producer)

Decisions: new file `internal/graph/stepid.go`. Only this leaf defines the names; consumers come in Task 6. `PlanReviewStep` and `PlanCommitStep` stay where they are.
- Prefix consts: `TaskPrefix = "task-"`, `HumanPrefix = "human/"`, `FinalPrefix = "final/"`, `JobPrefix = "job-"`, `ChasePrefix = "chase/"`.
- Fixed ids: `FinalReviewStep = "final/review"`, `FinalRefactorStep = "final/refactor"`, `HumanStuckStep = "human/stuck"`, `HumanFixWavesStep = "human/fix-waves"`, `HumanPlanReviewStep = "human/plan-review"`, `HumanPlanErrorsStep = "human/plan-errors"`.
- Constructors (all plain string concatenation):
  - `TaskStep(task model.TaskID, kind string) string` gives `task-<task>/<kind>`.
  - `TaskStepPrefix(task model.TaskID) string` gives `task-<task>/`.
  - `TaskFixStep(task model.TaskID, round int) string` gives `task-<task>/fix-<round>`.
  - `TaskLabel(task model.TaskID) string` gives `task-<task>`.
  - `HumanStep(name string) string` gives `human/<name>`.
  - `HumanTaskStep(kind string, task model.TaskID) string` gives `human/<kind>-<task>`, for kind `consultant`, `context` or `parent`.
  - `HumanAutoStep(step string) string` gives `human/auto-<step>`.
  - `HumanJobStep(step string) string` gives `human/job-<step>`.
  - `FinalFixStep(n int) string` gives `final/fix-<n>`.
  - `FinalCommitStep(n string) string` gives `final/commit-<n>`.
  - `JobStep(jobID string) string` gives `job-<id>`.
  - `JobStopStep(jobID string) string` gives `job-<id>/stop`.
  - `JobChaseStep(jobID string) string` gives `job-<id>/chase`.
  - `ChaseStep(target string) string` gives `chase/<target>`.
- Parsers:
  - `IsTaskStep(id string) bool`: has the `task-` prefix.
  - `IsHumanStep(id string) bool`: has the `human/` prefix.
  - `IsFinalReview(id string) bool`: `final/review` or `final/refactor`.
  - `ChaseTarget(id string) (string, bool)`: `strings.CutPrefix` on `chase/`.
  - `JobControl(id string) (jobID, action string, ok bool)`: for `job-<id>/stop` or `job-<id>/chase`, action is `stop` or `chase`.
  - `FinalFixRound(id string) (int, bool)`: true only when `id == FinalFixStep(n)` exactly, as rules.go:978 checks today.
- Doc each name with the id it builds. No other file changes in this leaf.
Tests (`internal/graph/stepid_test.go`): `TestStepIDConstructors` (a table of every constructor against its literal), `TestStepIDParsers` (`JobControl("job-j1/stop")` gives `j1, stop, true`; `JobControl("job-j1")` gives false; `FinalFixRound("final/fix-02")` gives false; `ChaseTarget("task-1/implement")` gives false).
Review Focus: `FinalFixRound` round-trip strictness; `JobControl` on a job id that contains `/`; an empty task id.

```spindle-task
id = "1.3"
files = ["internal/graph/stepid.go", "internal/graph/stepid_test.go"]
produces = ["graph.TaskStep", "graph.HumanStep", "graph.FinalFixStep", "graph.JobStopStep", "graph.ChaseStep", "graph.ChaseTarget", "graph.IsTaskStep", "graph.IsHumanStep", "graph.FinalReviewStep"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestStepID"'
risk = []
```

spindle run --step task-1.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestStepID"'

## Task 2: Graph minors and `TemplateFor`

```spindle-task
id = "2"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/...'
```

### Task 2.1: Final-reviewer inputs, minor on pass, JobLines doc, `TemplateFor` (R-1)

Decisions:
- R-1: `func TemplateFor(r model.Role) string` in `internal/graph/rules.go`. It is an explicit switch: implementer `implementer`, fixer `fixer`, plan_reviewer `plan-reviewer`, task_reviewer `task-reviewer`, final_reviewer `final-reviewer`, refactor_reviewer `refactor-reviewer`, plan_consultant `plan-consultant`. The controller and any other role give `""`. `walker.agent` drops its `template` parameter, and its new signature is `agent(id string, role model.Role, task model.TaskID, files []string, tier int, statuses []model.Status) Action`. It sets `Template: TemplateFor(role)`. Remove the local template variables in `writerStep` (rules.go:887-890) and `finalStage` (rules.go:1049-1052). Emitted templates must not change.
- final-reviewer-inputs (rules.go:1053): each final reviewer emitted gets `a.Inputs = slices.Clone(run.MinorFindings)` before `w.emit(a)`, so its brief's `## Inputs` lists the minor findings, as `templates/final-reviewer.md:7` says. The template does not change. The fix wave input is unchanged.
- minor-on-pass (`internal/graph/apply.go:582`): for `final/review` and `final/refactor`, call `c.recordMinor()` for `StatusPass` as well as `StatusPassMinor` and `StatusFail`. `recordMinor` already returns when the report has no minor. Note in a comment that `report.Validate` refuses `pass` with findings, so `done` never delivers this case today. The call only keeps Apply total.
- joblines-doc (`internal/graph/graph.go:70-72`): the `JobLines` doc says it is set wherever a wait line for the job is built. It stays set when `Ready` is non-empty and `Waiting` is cleared, and printers show it only with `WAIT`. No behaviour change.
- joblines-agent-test (`joblines_test.go:42`): the "agent step adds none" case gives the running agent step `task-1/code-review` a live job (`jobAt("j1", "task-1/code-review")`, `JobAlive["j1"] = true`, state running) and still wants nil.
- rerun-test: `TestFinalReReviewAfterWaveHasNoFixedMinors` in `minors_test.go` (written by the first attempt's fix-1; keep it): a final/review that fails with `MinorFindings = ["r1.md"]`, then final/fix-1 done and applied, leaves `MinorFindings` empty, and Decide re-emits final/review with nil Inputs.
- Out of scope: the engine and fuzz Inputs fallback (`markRunning` in `internal/engine/record.go`, its mirror in `internal/fuzz/world.go`) copies the live record's Inputs into a re-run whose Inputs are empty. Task 6.3 fixes it for final reviewers. Do not change those files here, and do not raise it as a finding against this task.
Tests (`internal/graph/minors_test.go`): `TestTemplateFor` (all 8 roles), `TestAgentStepsUseTemplateFor` (every agent `Action` in a plan-review decision and a final-stage decision has `Template == TemplateFor(Role)`), `TestFinalReviewersGetMinorInputs` (a run with `MinorFindings = ["r1.md"]` emits `final/review` and `final/refactor` with `Inputs == ["r1.md"]`), `TestApplyFinalPassRecordsMinor` (Apply over a `final/review` record with status pass and a report that holds a minor adds its path to `MinorFindings`). Also the updated `TestDecideJobLines`.
Review Focus: a replan controller step still has no template; the Inputs slice is a copy, not an alias of RunState; no minor findings gives nil Inputs; the fix wave still deletes the minors it was given.

```spindle-task
id = "2.1"
files = ["internal/graph/rules.go", "internal/graph/apply.go", "internal/graph/graph.go", "internal/graph/joblines_test.go", "internal/graph/minors_test.go"]
produces = ["graph.TemplateFor"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-2.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'

## Task 3: Engine minors, part one

```spindle-task
id = "3"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine'
```

### Task 3.1: Agent-stop guard (E-A)

Decisions (`internal/engine/agentstop.go`):
- stop-guard-validate (agentstop.go:132): after `report.ParseFile` succeeds, call `report.Validate(rep, rec.Role, rec.Statuses)`, as `done` does at record.go:256. A failure adds the reason `report: <err>; fix <path> as your template says`. The controller and empty roles still skip the report check.
- stop-guard-ctx (agentstop.go:70): delete `_ = ctx`. Pass `ctx` to `stopVerdict(ctx, store, step, attempt, reasons, stderr)`. Before `flock.Lock` it returns 0 when `ctx.Err() != nil`. The lock wait is `stopCountLock`, cut to `time.Until(deadline)` when ctx has an earlier deadline, and a wait <= 0 returns 0. `flock` does not change.
- stop-guard-lockfiles: `stopGuardNotes` (it runs inside a pass) also handles names ending `.lock`. When the count file named without `.lock` does not exist, it takes `flock.TryLock` on the lock file. When that succeeds, it removes the file, then unlocks. A held lock is left alone. Comment the trade-off: a stop that opened the old inode just before the removal can count once against a fresh file. That costs one extra count, never a lost block.
- stopguard-name-fallback (agentstop.go:270): drop the `ReplaceAll("__","/")` fallback. A `.gaveup` marker with an empty body gives a note with empty step and task, and the text `stop guard gave up on <marker file name> after <n> blocks`.
- harness-registration-test needs: `func DecodeStop(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool)` calls the registered decoder. It returns ok false when none is registered.
Tests (`agentstop_test.go`): `TestAgentStopBlocksInvalidReport` (front matter parses, status `pass` with a finding), `TestAgentStopSkipsReportForController` (controller role and empty role: no report reason), `TestAgentStopCountKeyedByAttempt` (attempt 2 counts in `<FileName(step, 2)>`, not the attempt-1 file), `TestStopGuardGaveUpEmptyMarker`, `TestStopGuardReapsLockFiles` (orphan lock removed; a lock held by `flock.Lock` in the test stays), `TestAgentStopCancelledCtx` (cancelled ctx returns 0 without waiting), `TestDecodeStop`.
Review Focus: a held count lock is never removed; the attempt suffix in the gave-up note; Validate with the role's own statuses; a ctx deadline shorter than `stopCountLock`.

```spindle-task
id = "3.1"
files = ["internal/engine/agentstop.go", "internal/engine/agentstop_test.go"]
produces = ["engine.DecodeStop"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestAgentStop|TestStopGuard|TestDecodeStop"'
risk = ["concurrency"]
```

spindle run --step task-3.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestAgentStop|TestStopGuard|TestDecodeStop"'

### Task 3.2: Replan kept by kind, stale plan-review archive, dispatch facts on records (E-B)

Decisions (`internal/engine/record.go`):
- replan-kept-by-text: the kept replan (record.go:585) logs `Kind: state.KindReplanKept` with the same text. `planAdoptedSince` (record.go:684) tests `ev.Kind == state.KindPlanDrift || ev.Kind == state.KindReplan`, with no text compare. Keep the `replanKept` const as the text only. `d2_test.go:61` asserts that no `replan` event carries that text, which still holds.
- archived-planreview-stale: `archiveRunningPlanReview` sets `p.rs.StalePlanReview = true` when it archives. `markRunning` sets it to false when it starts a step whose id is `graph.PlanReviewStep`. `archivedRunningPlanReview` returns `p.rs.StalePlanReview && <the current lastArchived stale check>`. A stray `done plan-review` after a later replan then reaches the unknown-step error, not `ErrResultDropped`. A run written before this change has the flag false, so a late result there gets "unknown step". Accept that.
- `d2_test.go:126`: the keep check reads `e.hasLedger(state.KindReplanKept, replanKept)`, since the kept replan now logs that kind.
- reprint-dispatch-facts, writer side: `func recordDispatch(rec *state.StepRecord, s model.Step)` copies `s.Effort`, `s.Advisor` and `s.Resume` onto the record. `markRunning` calls it on every new record (record.go:58).
Tests (`internal/engine/record_minors_test.go`): `TestReplanKeptLoggedByKind` (the kept replan's ledger event has kind `replan-kept`, and `planAdoptedSince` ignores it), `TestStalePlanReviewClearedByNewReview` (archive while running, new plan-review starts and finishes, a replan deletes it, then `done plan-review` returns an error that is not `ErrResultDropped`), `TestRecordDispatchFacts` (a started step with effort `high`, advisor true and a resume id keeps them in state.json).
Review Focus: the original D2 case still drops the result (`TestReplanArchivesRunningPlanReview` passes); a plan-review drift path keeps the flag; attempt numbering unchanged; facts on an attempt-2 record.

```spindle-task
id = "3.2"
files = ["internal/engine/record.go", "internal/engine/record_minors_test.go", "internal/engine/d2_test.go"]
produces = ["engine.recordDispatch"]
consumes = ["state.KindReplanKept", "state.RunState.StalePlanReview", "state.StepRecord.Effort", "state.StepRecord.Advisor", "state.StepRecord.Resume"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplanKept|TestStalePlanReview|TestRecordDispatch|TestReplanArchivesRunningPlanReview|TestReplanSamePlanKeepsDone|TestWorldTracksEngine|TestQuickRunGolden|TestPlanRunGolden"'
risk = ["cross-module-invariant"]
```

spindle run --step task-3.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplanKept|TestStalePlanReview|TestRecordDispatch|TestReplanArchivesRunningPlanReview|TestReplanSamePlanKeepsDone|TestWorldTracksEngine|TestQuickRunGolden|TestPlanRunGolden"'

### Task 3.3: Neutral prompt text and output tests (E-C)

Decisions (`internal/engine/output.go`, `writeNextStep`):
- `const promptNone = "none"`. Inside the prompt block (the text a subagent sees), an empty brief prints `Brief: none`. An empty template prints `Template: none` in place of the `Run spindle template ...` line. An empty report prints `Report: none`. The template, brief and report lines are always present in the prompt.
- The controller field line outside the prompt stays `brief: not built; run spindle next` (output_next_test.go:90 pins it).
Tests:
- `output_next_test.go`: `TestWriteNextEmptyPromptFields` (empty brief, template and report each print their `none` line in the prompt) and `TestWriteNextHeldOnly` (`Held` set, no `Waiting`, no `Ready`: the output is `HELD`, the held line, a blank line, `WAIT`, then the wake line). This case fails if the `|| len(d.Held) > 0` branch at output.go:57 is removed.
- `done_report_test.go`: `TestBriefRunLineFixer`. Drive a task review to `fail` so `task-1/fix-1` is emitted, as the existing fix-round tests do. Its brief must end with `## Run`, the `spindle run --step task-1/fix-1 -- sh -c '<test>'` line and `Copy this line; never type a step id.`
Review Focus: the prompt never contains `run spindle next`; a controller step prints no prompt; goldens unchanged (`WriteText` untouched).

```spindle-task
id = "3.3"
files = ["internal/engine/output.go", "internal/engine/output_next_test.go", "internal/engine/done_report_test.go"]
produces = ["engine.promptNone"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestBrief|TestQuickRunGolden|TestPlanRunGolden"'
risk = []
```

spindle run --step task-3.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWriteNext|TestWriteCheck|TestBrief|TestQuickRunGolden|TestPlanRunGolden"'

### Task 3.4: Reprint errors to stderr, dispatch facts, graph templates (E-D, R-1)

Decisions:
- reprint-errors-stdout: `Reprint(ctx context.Context, root string, ids []string, stdout, stderr io.Writer) int`. Errors from `state.Active`, `Load` and the inner `Check` go to stderr, and step output stays on stdout. `internal/engine/command.go:127` passes its `stderr`.
- reprint-dispatch-facts, reader side: `recordStep` sets `Effort`, `Advisor` and `Resume` from the record (3.2 stores them through `recordDispatch`). The RUNNING block then prints the effort line and the recorded advisor and resume values.
- R-1: delete `templateFor`. `recordStep` uses `graph.TemplateFor(rec.Role)`.
- reprint-template-test (reprint_test.go:181): delete the hand-written role map. Keep the emitted plan-review comparison. Add a running implementer: its reprinted `template:` line equals the `Template` of the step `next` emitted.
Tests (`reprint_test.go`): `TestReprintErrorsToStderr` (no run: stdout empty, stderr has `spindle next:`), `TestReprintDispatchFacts` (record with effort `high`, advisor true and resume `a1` reprints `effort: high`, `advisor: true`, `resume: a1`), `TestReprintTemplateFromGraph`.
Review Focus: `printed:` still goes to stdout; an old record without the facts prints as before; exit codes unchanged.

```spindle-task
id = "3.4"
files = ["internal/engine/reprint.go", "internal/engine/reprint_test.go", "internal/engine/command.go"]
produces = []
consumes = ["engine.recordDispatch", "graph.TemplateFor", "state.StepRecord.Effort", "state.StepRecord.Advisor", "state.StepRecord.Resume"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint"'
risk = []
```

spindle run --step task-3.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReprint"'

## Task 4: Engine minors, part two

```spindle-task
id = "4"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine'
```

### Task 4.1: Wake wait errors, job dirs (E-E, R-2 fold)

Decisions (`internal/engine/jobcmd.go`):
- wake-poll-error: `func wakeFail(stdout, stderr io.Writer, err error) int` prints `spindle wait: <err>` to stderr and `run spindle next` to stdout, then returns 1. Both `runView` error returns in `wakeWait` (the first read and each poll) use it, so the stop-wake hook always wakes.
- Test seam: `var wakeView = runView`. `wakeWait` calls `wakeView`.
- wake on job end: no new wake signal by default. `TestWaitWakesOnJobEnd` pins the existing path (a command step's job ends, so `Check`'s ready set changes). If that test shows that the view does not change on a job end, add to the `runView` summary the count of the run's ended jobs (`Ended != nil`, `jobs.List` over the run's jobs dir). Never add alive or started jobs: a job start must not wake the controller, since each subagent `spindle run --step` starts one.
- R-2 fold: delete `waitJobDirs`. Callers use `jobs.JobDirs(root)` (same layout: run jobs dir first, scratch jobs dir last).
Tests (`jobcmd_test.go`):
- `TestWaitWakePollErrorWakes`: `wakeView` fails on its second call. Exit 1, stdout `run spindle next\n`.
- `TestWaitWakeKilledFreesLock`: re-exec the test binary as a helper process (`os.Args[0]`, `-test.run=TestHelperHoldWaitLock`, env `SPINDLE_TEST_HOLD_LOCK=<run dir>/wait.lock`). The helper takes `flock.TryLock` and sleeps. Send SIGKILL and `Wait`. A wake wait then gets the lock, not `already waiting`. The test skips when `runtime.GOOS == "windows"`.
- `TestWaitWakesOnJobEnd`: a run whose `task-1/code-check` command step runs a short job (`startTracked`, as the stall tests do). Set `wakePoll` small. When the job ends, the wait prints `run spindle next`.
Review Focus: the first-read error also wakes; the helper never outlives the test (`t.Cleanup` kill); `jobs.JobDirs` errors propagate; a job start alone does not wake.

```spindle-task
id = "4.1"
files = ["internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go"]
produces = ["engine.wakeFail"]
consumes = ["jobs.JobDirs"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard|TestHelperHoldWaitLock"'
risk = ["process-control", "concurrency"]
```

spindle run --step task-4.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestWait|TestStepGuard|TestHelperHoldWaitLock"'

### Task 4.2: Promotion counts other leaves' kept files (E-G, R-2)

Decisions (`internal/engine/auto.go`):
- `func (p *pass) otherLeafFiles(tid model.TaskID) []string` returns the declared `Files` plus `ItemState.Kept` of every other leaf that is uncommitted and writing (`BaseTree != ""`), the same filter as auto.go:411-418. The promotion check uses it in place of the inline loop, then appends `p.pendingOutside(t.Files)` as today.
- R-2: `planFile` (auto.go:111) uses `err != nil || rel == "." || pathclass.Escapes(rel)`.
Tests (`internal/engine/promote_kept_test.go`): `TestPromoteIgnoresOtherLeafKept`: leaf 2 keeps `b.txt` with an uncommitted edit (after a narrowing, as in w1b_test.go), and leaf 1 changes only its own files. Leaf 1's size check does not promote it, and no reason names `b.txt` (without the Kept append it would promote with `undeclared files: b.txt`). Also `TestOtherLeafFilesSkipsCommitted`.
Review Focus: a committed leaf's kept file is not counted; this leaf's own kept files are not in `other`; a file kept by a committed leaf is still blamed on this leaf; duplicates are harmless.

```spindle-task
id = "4.2"
files = ["internal/engine/auto.go", "internal/engine/promote_kept_test.go"]
produces = ["engine.otherLeafFiles"]
consumes = ["pathclass.Escapes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPromote|TestOtherLeafFiles|TestW1b"'
risk = []
```

spindle run --step task-4.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestPromote|TestOtherLeafFiles|TestW1b"'

### Task 4.3: W1-b in quick mode (E-H)

Decisions:
- In quick mode `PlanPath` is `PlanCopyPath(1)`, so the first in-place edit diffs the live file against itself (engine.go:803-813 copies the edited file to plan-2.md, and inherit.go:117 reads plan-1.md). Later adoptions are correct.
- `Start` (`internal/engine/engine.go`, after it writes `PlanCopyPath(1)` near line 1137): in quick mode also write the same bytes to `store.PlanCopyPath(0)`, the pristine version 1.
- `func (p *pass) planCopyBefore(v int) string` in `internal/engine/inherit.go` returns `p.store.PlanCopyPath(0)` when `p.rs.Mode == "quick" && v == 1`, else `p.store.PlanCopyPath(v)`. `narrowedFiles` parses `p.planCopyBefore(p.rs.PlanVersion - 1)`. A quick run from before this change has no plan-0.md, and it gets the existing "narrowed files not checked" note.
Tests (`w1b_test.go`): `TestW1bQuickModeNarrowedOnFirstEdit` (quick run, edit plan-1.md in place to drop a file the writing leaf touched, and that file is kept as in `TestW1bNarrowedFileIsCommittedByItsTask`), `TestW1bClaimantAlreadyWrites` (the leaf that newly declares the narrowed file already has a BaseTree: it keeps its own BaseTree, and the file leaves the first leaf's Kept, as documented in `keepNarrowed`).
Review Focus: plan mode never reads plan-0.md; the second quick edit compares plan-2 with the live file; a missing plan-0.md only notes.

```spindle-task
id = "4.3"
files = ["internal/engine/inherit.go", "internal/engine/engine.go", "internal/engine/w1b_test.go"]
produces = ["engine.planCopyBefore"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestW1b|TestQuickRunGolden|TestPlanRunGolden"'
risk = []
```

spindle run --step task-4.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestW1b|TestQuickRunGolden|TestPlanRunGolden"'

### Task 4.4: Bind test without owner, stall flake (E-I, CI flake)

Decisions:
- bind-test-no-owner (`internal/engine/bind_engine_test.go:100-106`): the "without the owner" half only sets `SPINDLE_OWNER` to `""`. It keeps the real `bindEnv` bind dir and no longer replaces `runbind.BindDir`. The binding belongs to the fake owner that `bindEnv` set. With the variable cleared, `jobs.Owner()` resolves to the session owner or to none, and neither has a binding, so `check` exits 0. Comment that reasoning.
- stall flake (`TestStallAskDoesNotBlock/alive_job`, `TempDir RemoveAll cleanup: ... jobs: directory not empty`): `env.stopJobs` (engine_test.go:345) still stops each `jobs.Alive` job. Then, for every job in the list (ended or not), it calls `waitFor` until `!jobs.PIDAlive(j.SupervisorPID, j.SupervisorStart)`, re-reading the record with `jobs.Get` first. Use the supervisor pid, not `jobs.Alive`: `Alive` is false as soon as `Ended` is set, while the supervisor can still write. A record with `SupervisorPID == 0` is skipped. newEnv registers this cleanup after its `t.TempDir`, and cleanups run last-in first-out, so it runs before the directory removal. This covers every newEnv test that starts a job.
Tests: the updated `TestBindEngineCheckFromOtherCheckout`. `TestStallAskDoesNotBlock` passes `-count=5` with no cleanup error.
Review Focus: an ended job whose supervisor still runs is waited for; a job with no supervisor pid is skipped; no new sleep loops beyond `waitFor`; the bind test does not depend on the host's session owner.

```spindle-task
id = "4.4"
files = ["internal/engine/bind_engine_test.go", "internal/engine/engine_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -count=5 -run "TestBindEngine|TestStallAskDoesNotBlock"'
risk = ["process-control"]
```

spindle run --step task-4.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -count=5 -run "TestBindEngine|TestStallAskDoesNotBlock"'

## Task 5: Jobs, runbind, shellcheck, harness

```spindle-task
id = "5"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs ./internal/runbind ./internal/shellcheck ./internal/harness/...'
```

### Task 5.1: Run dedupe under a lock, `openHere`, path helper, reap doc (J-A, J-B, E-F, R-2)

Decisions:
- dedupe-no-lock (`internal/jobs/command.go:139-150`): when `--step` is set, `runMain` runs `os.MkdirAll(dirs[0], 0o755)` and takes `flock.Lock(filepath.Join(dirs[0], ".start.lock"), lockWait)`. It holds the lock across `liveDuplicate` and `StartExclusive`, and unlocks after `StartExclusive` returns. `StartExclusive` records the supervisor pid before it returns, so a second caller sees the first job alive. A leading dot keeps the name off every job id (`validID`). Check that `List` and the sweeps skip it like `<id>.lock`. Without `--step`, nothing changes.
- E-F, openHere-sweep-err (command.go:466): `if root, ok, _ := find(wd); ok {`. A found run with a sweep error counts, as in `engine.cwdRoot`. Update the doc: a finder error with no run, or a root that does not open, falls back to the working directory.
- R-2: `within` (command.go:490) returns `err == nil && !pathclass.Escapes(rel)`, still after `EvalSymlinks`. `signature` (`internal/jobs/jobs.go:797`) uses `err != nil || pathclass.Escapes(rel)`.
- R-2 fold: `func JobDirs(root string) ([]string, error)` in command.go is exported, with doc: the job directories of a repository, new jobs in the first, scratch last. It returns `jobDirs(root)`.
- reap-zombie-doc (`internal/jobs/proc_unix.go:227-233`): add to the `reapRest` comment that orphans that leave the main child's group with setsid or setpgid are not reaped here. They stay zombies until the supervisor exits and count against the scope's pids limit until then. Reaping them would need `wait(-1)`, which would steal other children's exit statuses.
Tests: `TestRunDedupeConcurrent` (`wait_test.go`: two goroutines call `runMain` with the same `--step`, argv and tree, which gives one job record, and one prints `already running`), `TestRunRootAcceptsSweepError` (`runroot_test.go`: a registered finder returns `root, true, errors.New("sweep")`, and the job goes to the found root), `TestJobDirs`.
Review Focus: the lock file is never taken for a job; a different tree still starts a second job; the stale `.start.lock` survives a crash harmlessly; `within` on a symlinked cwd unchanged.

```spindle-task
id = "5.1"
files = ["internal/jobs/command.go", "internal/jobs/jobs.go", "internal/jobs/proc_unix.go", "internal/jobs/wait_test.go", "internal/jobs/runroot_test.go"]
produces = ["jobs.JobDirs"]
consumes = ["pathclass.Escapes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestRunDedupe|TestRunRoot|TestJobDirs|TestRunGuard|TestWaitJobs"'
risk = ["concurrency", "process-control"]
```

spindle run --step task-5.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/jobs -run "TestRunDedupe|TestRunRoot|TestJobDirs|TestRunGuard|TestWaitJobs"'

### Task 5.2: Runbind owner seam, owners dir mode, `Find` doc

Decisions (`internal/runbind`):
- bind-nowner-test: package var `owner = jobs.Owner` in bind.go. `Bind`, `Unbind` and `Find` call `owner()`. `TestBindWithoutOwner` sets `owner` to return `0, ""` (restored by `t.Cleanup`) and drops the `t.Skip`.
- owners-dir-mode: `checkOwnersDir(dir string) error`, called by `defaultBindDir` after `MkdirAll`. In `bind_unix.go` (`//go:build unix`): `os.Lstat`. A symlink or a non-directory is an error (`runbind: <dir> is not a directory`). An owner uid other than `os.Getuid()` is an error (`runbind: <dir> is owned by uid <n>`). Group or other permission bits (`mode&0o077 != 0`) get `os.Chmod(dir, 0o700)`. In `bind_other.go` (`//go:build !unix`): return nil.
- find-doc-ok-err (bind.go:180-184): the `Find` doc says that ok can be true with a non-nil err. The err is then a sweep error and the root is valid.
Tests (`bind_test.go`): `TestBindWithoutOwner` (no skip), `TestCheckOwnersDirTightensMode` (0o755 becomes 0o700), `TestCheckOwnersDirRefusesSymlink`.
Review Focus: `defaultBindDir` still returns "" in a test binary; Chmod error propagates; the owner seam does not change `TestConcurrentBindAndFind`.

```spindle-task
id = "5.2"
files = ["internal/runbind/bind.go", "internal/runbind/bind_unix.go", "internal/runbind/bind_other.go", "internal/runbind/bind_test.go"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/runbind'
risk = ["security", "platform-specific"]
```

spindle run --step task-5.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/runbind'

### Task 5.3: Pipe deny follows indirect readers; `runActive` doc; `DecodeCall`

Decisions (`internal/shellcheck`):
- pipe-deny-indirect: `pipeNext` holds only the direct reader. In `lex.go`, add `pipeTo int` to `command`: the index in `cmds` of the reader, -1 for none. Set it where `pipeNext` is set (lex.go:103). `pipesSpindleOutput` walks the chain from a spindle-output command (`isSpindleOutput`) along `pipeTo`. Any truncator reader in the chain is a hit (`spindle next | cat | head`, `spindle next | tee x | tail`).
- How the lexer behaves today: `(`, `)`, `;` and newline end a command (lex.go:145). `$(...)` and backticks go through `substAt` and `subst`, which lex the body at depth+1 and append its commands. `{` and `}` are plain words. So `{ spindle next; } | head` lexes as `[{ spindle next]`, then `[}]` with reader `head`. `( spindle next; true ) | head` attaches `head` to `true` only. `head <(spindle next)` lexes as `[head <]`, then `[spindle next]`.
- Groups: in `lex.go`, give `command` a `group []int` field: the ids of the groups that enclose it, innermost last. Keep a group counter and stack in `lexCommands`. A `{` word at the start of a command pushes a new id, and a `}` word at the start of a command pops. A `(` at command start (not `((`, `$(`, `<(` or `>(`) pushes, and its matching `)` pops. When a `|` follows a group close (the `}` command, or a `)` that popped), the pipe source is the whole group: set `pipeNext` and `pipeTo` on every command whose `group` contains that id. The existing direct-reader check and the chain walk then cover groups.
- Process substitution: in `lexCommands`, treat `<(` and `>(` like `$(`: lex the body through `substAt` and `subst`, and do not end the outer command. Mark each appended command with `procSub byte` (`<` or `>`) and `outer int`, the index the enclosing command will get. In `pipesSpindleOutput`, a `<` body command that is spindle output inside an outer truncator is a hit (`head <(spindle next)`). So is a `>` body command that is a truncator inside an outer spindle-output command (`spindle next > >(head -3)`).
- runActive-doc-order (command.go:73-75): the doc says the working directory's repo run comes first, then the run bound to the caller, as `runbind.Find` checks them.
- `func DecodeCall(payload []byte) Call` in command.go returns `decodeCall(payload)`, for the harness test.
Tests (`denies_test.go`, `TestPipesSpindleOutput`):
- New yes cases: `spindle next | cat | head`, `spindle status | tee x | tail`, `{ spindle next; } | head`, `( spindle next ) | head`, `head <(spindle next)`, `spindle next > >(head -3)`.
- New no cases: `spindle next | cat | wc -l`, `{ spindle jobs; } | head`, `cat <(spindle next)`, `{ spindle next; }; head x`, `echo "{ spindle next; } | head"`.
- `lex_test.go`: `TestLexPipeTo` (indices for a three-stage pipe).
Review Focus: a quoted `|` or `<(`; nested groups; the depth limit still stops recursion; every existing yes and no case keeps its result.

```spindle-task
id = "5.3"
files = ["internal/shellcheck/lex.go", "internal/shellcheck/shellcheck.go", "internal/shellcheck/command.go", "internal/shellcheck/denies_test.go", "internal/shellcheck/lex_test.go"]
produces = ["shellcheck.DecodeCall"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'
risk = ["parsing-semantics", "security"]
```

spindle run --step task-5.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck'

### Task 5.4: Harness decoder registration test, transcript cap test memory

Decisions:
- harness-registration-test (`internal/harness/harness_test.go`): `TestInstallRegistersDecoders` calls `Install()`, then:
  - `shellcheck.DecodeCall` on a Claude Code PreToolUse Bash payload (`{"tool_name":"Bash","tool_input":{"command":"spindle next","run_in_background":true}}`; copy the exact shape from `internal/harness/claudecode` tests) returns `Command == "spindle next"` and `Background == true`. Only the Claude Code decoder sets that.
  - `engine.DecodeStop` on a SubagentStop payload that points at a transcript file returns the transcript's step and ok true. Build the payload as `claudecode/agentstop_test.go` does (`stopPayload`, `writeTranscript`).
- agentstop-test-memory (`internal/harness/claudecode/agentstop.go:15,61`): `maxTranscriptLine` becomes a package `var` (same value, `64 << 20`). `readTranscript` sizes the initial scanner buffer as `min(64<<10, maxTranscriptLine)`, because `bufio.Scanner` accepts tokens up to the larger of the max and the initial buffer's capacity. `TestAgentStopLineOverCap` sets the cap to `1 << 10` and restores it in `t.Cleanup`. It builds a line of `maxTranscriptLine+1` bytes, which is about 1 KiB, not 64 MiB.
Tests: `TestInstallRegistersDecoders`, the updated `TestAgentStopLineOverCap`.
Review Focus: `Install` called twice leaves decoding correct; the cap var is read at scan time, not captured at init; the test restores the cap.

```spindle-task
id = "5.4"
files = ["internal/harness/harness_test.go", "internal/harness/claudecode/agentstop.go", "internal/harness/claudecode/agentstop_test.go"]
produces = []
consumes = ["engine.DecodeStop", "shellcheck.DecodeCall"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/... -run "TestInstall|TestAgentStop|TestOwnerEnv"'
risk = []
```

spindle run --step task-5.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/... -run "TestInstall|TestAgentStop|TestOwnerEnv"'

## Task 6: Typed step ids (R-3 consumers)

```spindle-task
id = "6"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/status ./internal/bench ./internal/fuzz/...'
```

### Task 6.1: Graph rules

Rules (repeated for each R-3 leaf):
- Replace each step-id string built from `"task-"`, `"human/"`, `"final/"`, `"job-"` or `"chase/"` with the `internal/graph/stepid.go` names. Constructors: `TaskStep(task, kind)`, `TaskStepPrefix(task)`, `TaskFixStep(task, round)`, `TaskLabel(task)`, `HumanStep(name)`, `HumanTaskStep(kind, task)`, `HumanAutoStep(step)`, `HumanJobStep(step)`, `FinalFixStep(n)`, `FinalCommitStep(n)`, `JobStep(id)`, `JobStopStep(id)`, `JobChaseStep(id)`, `ChaseStep(target)`. Parsers: `IsTaskStep`, `IsHumanStep`, `IsFinalReview`, `ChaseTarget`, `JobControl`, `FinalFixRound`. Consts: `TaskPrefix`, `HumanPrefix`, `FinalPrefix`, `JobPrefix`, `ChasePrefix`, `FinalReviewStep`, `FinalRefactorStep`, `HumanStuckStep`, `HumanFixWavesStep`, `HumanPlanReviewStep`, `HumanPlanErrorsStep`. Outside package `graph`, prefix them with `graph.`.
- Use a prefix const with `strings.HasPrefix` or `TrimPrefix` where no helper fits. Where a helper would change a result, keep the old expression on the const.
- Behaviour, output text and goldens stay byte-identical. Leave human-readable message text (for example `task-%s: waits for ...`), `gate/` ids and test files alone.
- Line numbers below are from before Tasks 2 to 4; find the sites by the expressions quoted.
- Done when `grep -nE '"(task-|human/|final/|job-|chase/)' <this leaf's files>` lists only message text that the leaf names as kept.

Decisions: `internal/graph/rules.go` only. Kept message text: the `task-%s: waits for ...` wait lines and the `holder{"task-" + id, ...}` display names (use `TaskLabel(id)` there if output stays identical). Delete the local `finalReview` and `finalRefactor` consts (rules.go:27-28) and use `FinalReviewStep` and `FinalRefactorStep`. `isHuman` (rules.go:251) becomes a call to `IsHumanStep`, or is removed and its callers use it. `fmt.Sscanf` at rules.go:978 becomes `FinalFixRound`.
Tests: the whole graph package, unchanged.
Review Focus: `IdleAlert` still keys `job-<id>`; `final/commit-<n>` built from the fix suffix; no message text changed.

```spindle-task
id = "6.1"
files = ["internal/graph/rules.go"]
produces = []
consumes = ["graph.TaskStep", "graph.HumanStep", "graph.FinalFixStep", "graph.JobStopStep", "graph.ChaseStep", "graph.FinalReviewStep", "graph.TemplateFor"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'
risk = []
```

spindle run --step task-6.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'

### Task 6.2: Graph apply

Rules (repeated for each R-3 leaf):
- Replace each step-id string built from `"task-"`, `"human/"`, `"final/"`, `"job-"` or `"chase/"` with the `internal/graph/stepid.go` names. Constructors: `TaskStep(task, kind)`, `TaskStepPrefix(task)`, `TaskFixStep(task, round)`, `TaskLabel(task)`, `HumanStep(name)`, `HumanTaskStep(kind, task)`, `HumanAutoStep(step)`, `HumanJobStep(step)`, `FinalFixStep(n)`, `FinalCommitStep(n)`, `JobStep(id)`, `JobStopStep(id)`, `JobChaseStep(id)`, `ChaseStep(target)`. Parsers: `IsTaskStep`, `IsHumanStep`, `IsFinalReview`, `ChaseTarget`, `JobControl`, `FinalFixRound`. Consts: `TaskPrefix`, `HumanPrefix`, `FinalPrefix`, `JobPrefix`, `ChasePrefix`, `FinalReviewStep`, `FinalRefactorStep`, `HumanStuckStep`, `HumanFixWavesStep`, `HumanPlanReviewStep`, `HumanPlanErrorsStep`. Outside package `graph`, prefix them with `graph.`.
- Use a prefix const with `strings.HasPrefix` or `TrimPrefix` where no helper fits. Where a helper would change a result, keep the old expression on the const.
- Behaviour, output text and goldens stay byte-identical. Leave human-readable message text (for example `task-%s: waits for ...`), `gate/` ids and test files alone.
- Line numbers below are from before Tasks 2 to 4; find the sites by the expressions quoted.
- Done when `grep -nE '"(task-|human/|final/|job-|chase/)' <this leaf's files>` lists only message text that the leaf names as kept.

Decisions: `internal/graph/apply.go` only: the sites at apply.go:157, 163, 202, 392, 401 and 566-582. `"human/"+kind+"-"` becomes `HumanTaskStep(kind, task)` where the task is known, else `HumanPrefix + kind + "-"`.
Tests: the whole graph package, unchanged.
Review Focus: the `human/parent-` accept note text keeps `parent-<id>`; `human/auto-` trimming keeps the auto-failure key.

```spindle-task
id = "6.2"
files = ["internal/graph/apply.go"]
produces = []
consumes = ["graph.TaskStep", "graph.HumanStep", "graph.IsTaskStep", "graph.FinalReviewStep", "graph.TemplateFor"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'
risk = []
```

spindle run --step task-6.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph'

### Task 6.3: Engine record, ask, jobcmd

Rules (repeated for each R-3 leaf):
- Replace each step-id string built from `"task-"`, `"human/"`, `"final/"`, `"job-"` or `"chase/"` with the `internal/graph/stepid.go` names. Constructors: `TaskStep(task, kind)`, `TaskStepPrefix(task)`, `TaskFixStep(task, round)`, `TaskLabel(task)`, `HumanStep(name)`, `HumanTaskStep(kind, task)`, `HumanAutoStep(step)`, `HumanJobStep(step)`, `FinalFixStep(n)`, `FinalCommitStep(n)`, `JobStep(id)`, `JobStopStep(id)`, `JobChaseStep(id)`, `ChaseStep(target)`. Parsers: `IsTaskStep`, `IsHumanStep`, `IsFinalReview`, `ChaseTarget`, `JobControl`, `FinalFixRound`. Consts: `TaskPrefix`, `HumanPrefix`, `FinalPrefix`, `JobPrefix`, `ChasePrefix`, `FinalReviewStep`, `FinalRefactorStep`, `HumanStuckStep`, `HumanFixWavesStep`, `HumanPlanReviewStep`, `HumanPlanErrorsStep`. Outside package `graph`, prefix them with `graph.`.
- Use a prefix const with `strings.HasPrefix` or `TrimPrefix` where no helper fits. Where a helper would change a result, keep the old expression on the const.
- Behaviour, output text and goldens stay byte-identical. Leave human-readable message text (for example `task-%s: waits for ...`), `gate/` ids and test files alone.
- Line numbers below are from before Tasks 2 to 4; find the sites by the expressions quoted.
- Done when `grep -nE '"(task-|human/|final/|job-|chase/)' <this leaf's files>` lists only message text that the leaf names as kept.

Decisions: sites in `internal/engine/record.go` (`strings.HasPrefix(s.ID, "final/fix-")`, `fmt.Sprintf("task-%s/implement", ...)`, the `chase/`, `job-`, `human/job-` and `human/auto-` cases in `done`, the `task-"+tid+"/` replan sweep, `"chase/" + target` in `endMootChase`; about lines 73-100, 225, 295, 310, 348, 363-378, 608, 662). The job-control case (`job-<id>/stop` or `/chase`) keeps its two `TrimSuffix` calls on `graph.JobPrefix`, `internal/engine/ask.go` (77, 80) and `internal/engine/jobcmd.go` (204, 209).
- final-inputs-fallback (`internal/engine/record.go`, `markRunning`, the fallback `if live != nil && len(rec.Inputs) == 0 { rec.Inputs = live.Inputs }`, about line 67): add `func inheritInputs(id string) bool` in record.go. It returns `!graph.IsFinalReview(id)`. Its doc says: the graph sets a final reviewer's Inputs from `RunState.MinorFindings` on every emission (task 2.1), so a re-run after a fix wave that consumed every minor must start with nil Inputs, not the live record's stale list. The fallback condition becomes `live != nil && len(rec.Inputs) == 0 && inheritInputs(s.ID)`. Every other step, `final/fix-N` included, keeps the fallback.
- fuzz-mirror (`internal/fuzz/world.go`, the same fallback in the World's running loop, about line 664): the condition becomes `live != nil && len(rec.Inputs) == 0 && !graph.IsFinalReview(s.ID)`. The World mirrors the engine, so `TestWorldTracksEngine` keeps agreeing.
- No other change in either file. Do not archive final review records when a wave starts (option B of the task 2.1 fix-1 report).
Also tests (`internal/engine/final_inputs_test.go`): `TestInheritInputs` (false for `final/review` and `final/refactor`, true for `task-1/implement` and `final/fix-1`). `TestFinalRerunDropsFixedMinors`: build the pass as the tests in `record_minors_test.go` do; a RunState holds done `final/review` and `final/refactor` records with Inputs `["r1.md"]` and a done `task-1/code-review` record with Inputs `["x.md"]`; `markRunning` over a Decision that re-emits all three with nil Inputs leaves both final records with nil Inputs and the task record with `["x.md"]`.
Tests: the golden, stall, D2 and world tests.
Review Focus: `chase/` handling in `done` and `endMootChase`; the job-control trim keeps its old result; `human/` question ids from `spindle ask`.

```spindle-task
id = "6.3"
files = ["internal/engine/record.go", "internal/engine/ask.go", "internal/engine/jobcmd.go", "internal/fuzz/world.go", "internal/engine/final_inputs_test.go"]
produces = ["engine.inheritInputs"]
consumes = ["graph.TaskStep", "graph.HumanStep", "graph.ChaseStep", "graph.ChaseTarget", "graph.IsHumanStep", "engine.recordDispatch", "engine.wakeFail", "graph.IsFinalReview"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz/... -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestD2|TestWorldTracksEngine|TestWait|TestAsk|TestDone|TestInheritInputs|TestFinalRerun"'
risk = []
```

spindle run --step task-6.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz/... -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestD2|TestWorldTracksEngine|TestWait|TestAsk|TestDone|TestInheritInputs|TestFinalRerun"'

### Task 6.4: Engine engine, inherit, output, auto

Rules (repeated for each R-3 leaf):
- Replace each step-id string built from `"task-"`, `"human/"`, `"final/"`, `"job-"` or `"chase/"` with the `internal/graph/stepid.go` names. Constructors: `TaskStep(task, kind)`, `TaskStepPrefix(task)`, `TaskFixStep(task, round)`, `TaskLabel(task)`, `HumanStep(name)`, `HumanTaskStep(kind, task)`, `HumanAutoStep(step)`, `HumanJobStep(step)`, `FinalFixStep(n)`, `FinalCommitStep(n)`, `JobStep(id)`, `JobStopStep(id)`, `JobChaseStep(id)`, `ChaseStep(target)`. Parsers: `IsTaskStep`, `IsHumanStep`, `IsFinalReview`, `ChaseTarget`, `JobControl`, `FinalFixRound`. Consts: `TaskPrefix`, `HumanPrefix`, `FinalPrefix`, `JobPrefix`, `ChasePrefix`, `FinalReviewStep`, `FinalRefactorStep`, `HumanStuckStep`, `HumanFixWavesStep`, `HumanPlanReviewStep`, `HumanPlanErrorsStep`. Outside package `graph`, prefix them with `graph.`.
- Use a prefix const with `strings.HasPrefix` or `TrimPrefix` where no helper fits. Where a helper would change a result, keep the old expression on the const.
- Behaviour, output text and goldens stay byte-identical. Leave human-readable message text (for example `task-%s: waits for ...`), `gate/` ids and test files alone.
- Line numbers below are from before Tasks 2 to 4; find the sites by the expressions quoted.
- Done when `grep -nE '"(task-|human/|final/|job-|chase/)' <this leaf's files>` lists only message text that the leaf names as kept.

Decisions: sites in `internal/engine/engine.go` (279, 294, 313, 319, 326, 343, 473, 549, 587, 754, 759), `internal/engine/inherit.go` (223), `internal/engine/output.go` (189-197) and `internal/engine/auto.go` (191, 232, 235, 299-307). engine.go:279 loops over `"task-"` and `"parent-"`: use `TaskPrefix` for the first, and keep `"parent-"` (not a step-id prefix).
Tests: the golden, stall, world, W1-b and output tests.
Review Focus: `final/commit-<n>` to `final/fix-<n>` lookup in auto.go; the `next:` lines for control steps; `stepTask` parsing unchanged.

```spindle-task
id = "6.4"
files = ["internal/engine/engine.go", "internal/engine/inherit.go", "internal/engine/output.go", "internal/engine/auto.go"]
produces = []
consumes = ["graph.TaskStep", "graph.IsTaskStep", "graph.FinalReviewStep", "graph.JobStopStep", "graph.ChaseTarget", "engine.planCopyBefore", "engine.promptNone", "engine.otherLeafFiles"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestWorldTracksEngine|TestW1b|TestWriteNext|TestPromote"'
risk = []
```

spindle run --step task-6.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestWorldTracksEngine|TestW1b|TestWriteNext|TestPromote"'

### Task 6.5: Status and bench step ids

Rules (repeated for each R-3 leaf):
- Replace each step-id string built from `"task-"`, `"human/"`, `"final/"`, `"job-"` or `"chase/"` with the `internal/graph/stepid.go` names. Constructors: `TaskStep(task, kind)`, `TaskStepPrefix(task)`, `TaskFixStep(task, round)`, `TaskLabel(task)`, `HumanStep(name)`, `HumanTaskStep(kind, task)`, `HumanAutoStep(step)`, `HumanJobStep(step)`, `FinalFixStep(n)`, `FinalCommitStep(n)`, `JobStep(id)`, `JobStopStep(id)`, `JobChaseStep(id)`, `ChaseStep(target)`. Parsers: `IsTaskStep`, `IsHumanStep`, `IsFinalReview`, `ChaseTarget`, `JobControl`, `FinalFixRound`. Consts: `TaskPrefix`, `HumanPrefix`, `FinalPrefix`, `JobPrefix`, `ChasePrefix`, `FinalReviewStep`, `FinalRefactorStep`, `HumanStuckStep`, `HumanFixWavesStep`, `HumanPlanReviewStep`, `HumanPlanErrorsStep`. Outside package `graph`, prefix them with `graph.`.
- Use a prefix const with `strings.HasPrefix` or `TrimPrefix` where no helper fits. Where a helper would change a result, keep the old expression on the const.
- Behaviour, output text and goldens stay byte-identical. Leave human-readable message text (for example `task-%s: waits for ...`), `gate/` ids and test files alone.
- Line numbers below are from before Tasks 2 to 4; find the sites by the expressions quoted.
- Done when `grep -nE '"(task-|human/|final/|job-|chase/)' <this leaf's files>` lists only message text that the leaf names as kept.

Decisions: `internal/status/render.go:404` uses `strings.CutPrefix(id, graph.TaskPrefix)`. `internal/bench/bench.go:131` uses `graph.IsHumanStep(e.Step)`. `status` already imports `graph`. Only `cmd/spindle` imports `bench`, so `bench` importing `graph` makes no cycle.
Tests: both packages, unchanged; status goldens do not change.
Review Focus: no import cycle; status line goldens byte-identical.

```spindle-task
id = "6.5"
files = ["internal/status/render.go", "internal/bench/bench.go"]
produces = []
consumes = ["graph.IsTaskStep", "graph.IsHumanStep"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status ./internal/bench'
risk = []
```

spindle run --step task-6.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/status ./internal/bench'
