# Run-level statechart (chart-1)

**Spec:** `docs/specs/2026-12-15-dogfood-designs.md` S17 draft 2 (states, events, rows, gap map, decisions D1-D35), S14, S0.1, S8.7, S11.1; roadmap `docs/plans/2026-12-14-roadmap-to-ready.md` §6.2 stages 1-6; `.spindle/notes/bug-classes.md` K1. Gaps: fix-pr F15, F21, F39-F42, F44-F53; seams G3, G4, G22, G24, G27, G31, G33, G48, G51, G56, G62 (ledger part), G66, G69; fuzz check-ask-finish.
**Goal:** The engine runs as an explicit Harel statechart (kernel with hierarchy and orthogonal regions; run chart `main` ‖ `plan` ‖ `planfile` ‖ `plancommit` ‖ `liveness` with the item and parent tables nested), stores its configuration, and fixes every chart gap S17.9 assigns to chart-1.

```spindle-run
type = "feat"
slug = "statechart"
```

Required repo config for this run: `[thresholds] max_files = 6, max_diff_lines = 2000`. No leaf declares more than 6 files.

Rules for every leaf (each leaf repeats the short form in its `Constraints:` line):
- Base: main at `f7b45c3` or later. Engine goldens (`internal/engine/testdata/golden`) and stall expectation files (`internal/engine/testdata/stalls/*/expected.txt`, `plan-drift` included) must not change, and no stall `state.json` is edited. Only the test and diagram changes named in S17.10 are allowed.
- Every engine behaviour added here is a chart row, an activity or an effect in a new file. `internal/graph/rules.go` gains no rule; only 5.2 (rename) and 6.4 (deletion) edit it.
- Several leaves share the `graph`, `engine` and `chart` packages in one shared tree. They are chained by symbol edges; keep the package compiling at your commit, add no exported name another leaf also adds, and never rename an existing name.
- A leaf that adds or changes a switch over an enum runs the exhaustive linter in its test line, as `scripts/check.sh` does (no flags).
- The fuzz World (`internal/fuzz/world.go`) changes in the same leaf as the engine behaviour it mirrors (3.6, the effect plumbing; the switch in 5.2 needs no World change); `TestWorldTracksEngine` stays green at every commit.
- After chart-1 lands, the controller adds `scoped = "..."` (go vet and the exhaustive linter over `{dirs}`, with the Go load prefix) to the `check` gate in `.spindle/spindle.toml`; the binary that runs this plan rejects that key, so no leaf sets it (F52, S17.9).
- Each leaf ends with its exact `spindle run` line; start long commands only with it and wait with `spindle wait`.

| Symbol | Producer |
|---|---|
| `model.Step.Actions` | 1.1 |
| `state.ChartState` | 1.2 |
| `state.RunState.Findings` | 1.2 |
| `state.RunState.Writer` | 1.2 |
| `state.ItemState.Phase` | 1.2 |
| `state.StepRecord.Dispatched` | 1.2 |
| `state.StepRecord.Actions` | 1.2 |
| `state.StepRecord.Action` | 1.2 |
| `state.Store.DispatchPath` | 1.2 |
| `state.Store.ProposedPlanPath` | 1.2 |
| `state.KindPhase` | 1.2 |
| `state.KindRuling` | 1.2 |
| `state.KindAccepted` | 1.2 |
| `state.LedgerEvent.Key` | 1.2 |
| `state.RunState.Waves` | 1.2 |
| `state.ChartState.Review` | 1.2 |
| `report.Skeleton` | 1.3 |
| `report.ParseFileFor` | 1.3 |
| `plan.Classify` | 1.4 |
| `plan.ChangeKind` | 1.4 |
| `plan.UncheckBoxes` | 1.4 |
| `config.Gate.Scoped` | 1.5 |
| `ask.Option.Action` | 1.6 |
| `chart.Spec` | 2.1 |
| `chart.Validate` | 2.1 |
| `chart.Step` | 2.2 |
| `chart.In` | 2.2 |
| `chart.D2` | 2.3 |
| `graph.RunEffect` | 3.1 |
| `graph.RunEvent` | 3.1 |
| `graph.Input.PlanFacts` | 3.1 |
| `graph.Input.ScopeTrees` | 3.1 |
| `graph.Decision.Effects` | 3.1 |
| `graph.Decision.Undispatched` | 3.1 |
| `graph.Action.Base` | 3.1 |
| `graph.FixWavesActions` | 3.1 |
| `graph.runCtx` | 3.1 |
| `graph.Decision.PlanNote` | 3.1 |
| `graph.Input.Head` | 3.1 |
| `graph.ItemChart` | 3.2 |
| `graph.recordFindingsHook` | 3.2 |
| `graph.ParentChart` | 3.3 |
| `graph.ApplyParent` | 3.3 |
| `graph.parentPhaseOf` | 3.3 |
| `graph.CodeCheckCmd` | 3.4 |
| `graph.ParentCheckCmd` | 3.4 |
| `graph.FactEvents` | 3.5 |
| `engine.runEffects` | 3.6 |
| `engine.Options.crashAfterEffects` | 3.6 |
| `engine.RegisterDispatchHarness` | 3.6 |
| `graph.planRegions` | 4.1 |
| `graph.mainRegion` | 4.2 |
| `graph.livenessRegion` | 4.2 |
| `graph.writerActivity` | 4.3 |
| `graph.checkActivity` | 4.4 |
| `graph.finalRegion` | 4.5 |
| `graph.finishRegion` | 4.6 |
| `graph.RunChart` | 4.7 |
| `graph.ChartPass` | 4.7 |
| `graph.decideChart` | 4.7 |
| `graph.Recover` | 5.1 |
| `graph.DecideLegacy` | 5.2 |
| `engine.chartPass` | 5.2 |
| `engine.crashPass` | 5.3 |
| `shellcheck.RegisterAgentDecoder` | 5.4 |
| `claudecode.AgentCall` | 5.5 |
| `engine.readDispatch` | 5.6 |
| `fuzz.legacyMachine` | 5.7 |
| `graph.fngWaveLost` | 7.1 |
| `graph.RunEffect.Suffix` | 7.2 |
| `graph.PlanFacts.AdoptedUnknown` | 7.2 |
| `graph.runCtx.liveWriter` | 7.3 |
| `engine.engineSeeds` | 7.4 |
| `engine.Options.dispatchBlock` | 7.5 |
| `graph.EvAnswered` | 5.7 |
| `engine.briefBase` | 6.1 |
| `engine.phaseSummary` | 6.1 |
| `engine.answerAction` | 6.2 |
| `engine.actionLint` | 6.3 |

## Task 1: Shared vocabulary

```spindle-task
id = "1"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/model ./internal/state ./internal/report ./internal/plan ./internal/config ./internal/ask ./templates'
```

### Task 1.1: Answer actions on steps (F39)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (`internal/model/model.go`):
- `Step.Actions []string` with tag `json:"actions,omitempty"`: the answer actions a human step accepts (S17.5; only `human/fix-waves` sets it, to `wave` with `stop` or `abandon`). Nil for every other step, so `next --json` output does not change.
- Run mode, outcome and the auto routine stay plain strings (S17.12 D9).
Tests (`model_test.go`): `TestStepActionsOmitEmpty` (a step without actions marshals with no `actions` key; set actions round-trip).
Review Focus: JSON of an existing step unchanged; no import of another package.

```spindle-task
id = "1.1"
files = ["internal/model/model.go", "internal/model/model_test.go"]
produces = ["model.Step.Actions"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/model -run "TestStepActions"'
risk = []
```

spindle run --step task-1.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/model -run "TestStepActions"'

### Task 1.2: State schema 2, chart state, findings, keyed ledger

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/state/state.go`: `Schema = 2`. `Load` reads schema 0 as 1 (as today), accepts 1 and 2, and returns `SchemaError` for any other value. For a newer schema the message is `run <id> was last written by spindle <Writer> (schema <n>); use that version or later` (`Writer` empty: `a newer spindle`). A schema-1 state loads with `Chart == nil`. `Save` of a run whose file on disk has schema 1 first copies it to `state.schema1.json` (only when that backup does not exist), then writes schema 2. `RunState.Writer string` (`json:"writer,omitempty"`): the version of the binary that last saved (the engine sets it).
- `RunState.Chart *ChartState` (`json:"chart,omitempty"`). `RunState.Findings []Finding` and `RunState.Waves []Wave` (both `omitempty`): report-derived facts kept outside `Chart` (S17.8). `ItemState.Phase string` (`json:"phase,omitempty"`). `StepRecord.Dispatched *time.Time`, `StepRecord.Actions []string`, `StepRecord.Action string` (all `omitempty`).
- New file `internal/state/chart.go`, plain data, no logic beyond `Clone`:
  - `ChartState{Config []string; Seen ChartSeen; Review ReviewEpisode; GatesHead string; Entered map[string]time.Time; Pass int64}`.
  - `ChartSeen{Done map[string]time.Time; ReplanSteps []string}`.
  - `ReviewEpisode{Episode, Round, Interruptions int; Interrupted bool}` (`Interruptions` counts the replans that interrupted this episode, for the `__e<episode>i<k>` rename).
  - `Wave{N int; Inputs, After []string}` (finding ids and `gate/<name>@<scope tree>` entries given to the wave; ids reported after it).
  - `Finding{ID, Severity, Report, Path, Summary, State string}` with `FindingOpen = "open"`, `FindingFixed = "fixed"`, `FindingAccepted = "accepted"`.
  - `func (c *ChartState) Clone() *ChartState` (deep copy; nil gives nil).
  - JSON tags in snake_case; every slice and map `omitempty`.
- `Store.DispatchPath(step string, attempt int) string` returns `<run dir>/dispatch/<FileName(step, attempt)>`; `Store.ProposedPlanPath(step string, attempt int) string` returns `<run dir>/steps/<FileName(step, attempt)>/plan.proposed.md` (the S11.1 step dir). Neither creates anything.
- `internal/state/ledger.go`: `KindPhase = "phase"`, `KindRuling = "ruling"`, `KindAccepted = "accepted"` (documented, added to `ledgerKinds`). `LedgerEvent.Key string` (`json:"key,omitempty"`); `AppendLedger` skips an event whose non-empty `Key` the ledger already holds (S17.8 crash replay).
- `internal/engine/schema_start_test.go` ("other schema" case) and `TestLoadRefusesUnknownSchema` use schema 3 as the unknown schema (S17.10); the engine case replaces `"schema": 2` and checks the new message.
Tests (all in `schema_test.go`): `TestSchemaUpgradesOne` (a schema-1 file loads with `Chart == nil`; after `Save`, `schema` is 2 and `state.schema1.json` holds the old bytes), `TestSchemaBackupOnce`, `TestSchemaRejectsThree` (message names the writer), `TestChartStateRoundTrip`, `TestChartStateClone`, `TestFindingsOutsideChart`, `TestDispatchPath`, `TestProposedPlanPath`, `TestLedgerKindsKnown`, `TestLedgerKeySkipsDuplicate`, `TestRecordChartFieldsOmitEmpty`.
Review Focus: an existing state.json reads and writes back with only `schema` and `writer` changed; the backup is never overwritten; `Clone` of nil maps; a keyed append under concurrent writers (the ledger is appended under the engine lock).

```spindle-task
id = "1.2"
files = ["internal/state/state.go", "internal/state/chart.go", "internal/state/ledger.go", "internal/state/schema_test.go", "internal/engine/schema_start_test.go"]
produces = ["state.ChartState", "state.RunState.Findings", "state.RunState.Writer", "state.ItemState.Phase", "state.StepRecord.Dispatched", "state.StepRecord.Actions", "state.StepRecord.Action", "state.Store.DispatchPath", "state.Store.ProposedPlanPath", "state.KindPhase", "state.KindRuling", "state.KindAccepted", "state.LedgerEvent.Key", "state.RunState.Waves", "state.ChartState.Review"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state ./internal/engine -run "TestSchema|TestLoadRefusesUnknownSchema|TestSaveWritesSchema|TestLoadAbsentSchema|TestChartState|TestFindingsOutsideChart|TestDispatchPath|TestProposedPlanPath|TestLedger|TestRecordChartFieldsOmitEmpty|TestStart"'
risk = ["cross-module-invariant", "concurrency"]
```

spindle run --step task-1.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/state ./internal/engine -run "TestSchema|TestLoadRefusesUnknownSchema|TestSaveWritesSchema|TestLoadAbsentSchema|TestChartState|TestFindingsOutsideChart|TestDispatchPath|TestProposedPlanPath|TestLedger|TestRecordChartFieldsOmitEmpty|TestStart"'

### Task 1.3: Report errors with a TOML skeleton; `tests` as a list (F53, F41)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (`internal/report/report.go`):
- `func Skeleton(role model.Role, statuses []model.Status) string`: `+++`, then one line per key the role must give (writers: `status`, `files_changed`, `tests`, `concerns`; reviewers: `status` and one `[[finding]]` example with `severity`, `path`, `line`, `summary`, `id`), `status` shows the allowed statuses joined with ` | `, then `+++`.
- `Parse` errors for a missing first `+++` line, an unterminated front matter, and a TOML decode error end with `\nexpected front matter:\n<Skeleton>`. New `ParseFor(name string, src []byte, role model.Role, statuses []model.Status)` and `ParseFileFor(path string, role model.Role, statuses []model.Status)` print the role's skeleton; `Parse` and `ParseFile` keep their signatures and print the writer skeleton.
- A file whose first line is `---` gets the message `<name>:1: front matter is YAML; use TOML between +++ lines`, then the skeleton.
- `tests` accepts a TOML string or a list of strings; a list is joined with `; `. Any other type gives `<name>:<line>: tests must be a string or a list of strings`.
Tests (`report_test.go`): `TestSkeletonWriter`, `TestSkeletonReviewer`, `TestYAMLFrontMatterNamed`, `TestTestsListJoined`, `TestTestsWrongType`, and the existing `TestParse` cases unchanged.
Review Focus: an empty statuses list; a list with one item; CRLF line endings; the decode error line number still points at the right line.

```spindle-task
id = "1.3"
files = ["internal/report/report.go", "internal/report/report_test.go"]
produces = ["report.Skeleton", "report.ParseFileFor"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report -run "TestParse|TestSkeleton|TestTestsList|TestTestsWrongType|TestYAMLFrontMatter"'
risk = ["parsing-semantics"]
```

spindle run --step task-1.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/report -run "TestParse|TestSkeleton|TestTestsList|TestTestsWrongType|TestYAMLFrontMatter"'

### Task 1.4: Plan change classifier (F48, F50)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/plan/diff.go`):
- `type ChangeKind string`: `ChangeNone`, `ChangeBookkeeping`, `ChangeFilesAdded`, `ChangeStructural`.
- `type Change struct { Kind ChangeKind; Added map[model.TaskID][]string; Tasks []model.TaskID }`.
- `func Classify(old, new *Plan) Change`:
  - `ChangeNone`: equal task trees and equal text outside the symbol table and the task blocks.
  - `ChangeBookkeeping`: the same task ids, parents, files, tests, integration tests and risk tags, and the same prose, but some task `produces` or `consumes` lists or rows of the shared-symbols table differ (S17.12 D11).
  - `ChangeFilesAdded`: the only differences are new entries in some tasks' `files` (no removal, nothing else); `Added` lists them per task (D12).
  - Otherwise `ChangeStructural`; `Tasks` lists the task ids whose block or section text differs, plus added and removed ids, sorted.
- Prose comparison uses each task's section text with its `spindle-task` block removed and the preamble with the symbol table removed; whitespace-only differences count as equal.
Tests (`diff_test.go`): `TestClassifyNone`, `TestClassifyBookkeeping` (a consumes edge and a symbol row), `TestClassifyFilesAdded`, `TestClassifyFileRemovedIsStructural`, `TestClassifyProseIsStructural`, `TestClassifyMixedIsStructural`.
Review Focus: a reordered `files` list; a task added under a parent; the symbol table moved; a checkbox tick (hash already normalizes it).

```spindle-task
id = "1.4"
files = ["internal/plan/diff.go", "internal/plan/diff_test.go", "internal/engine/engine.go"]
produces = ["plan.Classify", "plan.ChangeKind", "plan.UncheckBoxes"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan -run "TestClassify" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/plan'
risk = ["parsing-semantics"]
```

spindle run --step task-1.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan -run "TestClassify" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/plan'

### Task 1.5: Scoped gate commands (F52)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/config/config.go`: `Gate.Scoped string` (`toml:"scoped"`): an optional command template. Doc: `{dirs}` expands to the shell-quoted, `./`-prefixed directories of the leaf's files (S17.11).
- `internal/config/load.go`: a `scoped` value without `{dirs}` is a config error naming the gate and the key. Gates layer as today.
- The `max_fix_waves` default stays 3 here; 5.3 raises it once the chart runs.
Tests (`config_test.go`): `TestGateScopedLoads`, `TestGateScopedNeedsDirs`.
Review Focus: a repo layer overriding a user gate keeps `scoped`; an empty `scoped`; the models/defaults printers.

```spindle-task
id = "1.5"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/config_test.go"]
produces = ["config.Gate.Scoped"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config -run "TestGateScoped|TestDefaultsLoad|TestLayering"'
risk = []
```

spindle run --step task-1.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/config -run "TestGateScoped|TestDefaultsLoad|TestLayering"'

### Task 1.6: Question option actions (F39)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (`internal/ask/ask.go`):
- `Option.Action string` (`toml:"action"`): optional, lower-case letters and `-` only; another value is a validation error naming the option.
- `func (q *Question) Actions() []string` returns the options' actions in order (empty strings kept).
- Rendering does not show the action.
- Which steps require actions is the engine's rule (6.1); this package only parses and validates the shape.
Tests (`ask_test.go`): `TestOptionActionParsed`, `TestOptionActionInvalid`, `TestValidate` (existing cases unchanged).
Review Focus: an option without action; two options with the same action (allowed here, the engine refuses); rendering unchanged.

```spindle-task
id = "1.6"
files = ["internal/ask/ask.go", "internal/ask/ask_test.go"]
produces = ["ask.Option.Action"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/ask -run "TestOptionAction|TestValidate"'
risk = []
```

spindle run --step task-1.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/ask -run "TestOptionAction|TestValidate"'

### Task 1.7: Template text (F45, F46, F49, F51)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (text only, plain short sentences like the existing templates):
- `templates/plan-reviewer.md`: on `fixed`, write the full fixed plan to the proposed-plan path the brief names (`plan.proposed.md` in the step dir), run `spindle plan check <that path>` until it prints `ok`, then report `fixed`. Never edit the live plan. A `fixed` with no change is refused. Check that leaves sharing one Go package keep it compiling at every commit: a rename needs an alias or an order edge (F51).
- `templates/task-reviewer.md`, `templates/final-reviewer.md`, `templates/refactor-reviewer.md`: a finding you verified as fixed is not a finding; mention it in the body. Echo the `id` of an open finding you judge again (the brief lists open ids) (F49, S17.5).
- `templates/implementer.md`: never end your turn while a job of your step runs or is queued; wait with `spindle wait` (F46).
Tests: `go test ./templates` (existing checks).
Review Focus: no template contradicts another; no raw `flock`, `&` or sleep loop taught; the proposed-plan wording matches S11.1.

```spindle-task
id = "1.7"
files = ["templates/plan-reviewer.md", "templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md", "templates/implementer.md"]
produces = []
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'
risk = []
```

spindle run --step task-1.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates'

## Task 2: Chart kernel

```spindle-task
id = "2"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/chart'
```

### Task 2.1: Chart spec, builder and validation (D1)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new package `internal/chart`, pure, no I/O, generic over a context type `C`):
- `type Kind int`: `Atomic`, `Compound`, `Parallel`, `Final` (with `String()`).
- `type Guard[C any] struct { Name string; Fn func(C) bool }`, `type Action[C any] struct { Name string; Fn func(C) }`.
- `type State[C any] struct { ID, Parent, Initial string; Kind Kind; Entry, Exit []Action[C]; Activity Action[C] }`. IDs are dotted paths (`main.final.reviewing`).
- `type Transition[C any] struct { Source, Event, Target string; Guard Guard[C]; Actions []Action[C]; Internal bool }`. Empty `Event` is a completion transition. `Internal` runs actions without exit or entry. One target per row: conditional targets are separate guarded rows.
- `type Spec[C any] struct { States []State[C]; Transitions []Transition[C]; Events []string; Ignored map[string][]string }` with a small builder (`AddState`, `AddTransition`, `Ignore(state, events...)`).
- `func Validate[C any](s Spec[C]) []error` reports every problem: unknown parent, initial or target; a compound without initial; a state unreachable from the root; a non-final state with no outgoing transition in itself or an ancestor; two unguarded transitions with the same source and event; an unnamed guard or action; an event in `Events` with neither a row nor an `Ignored` entry for some state (an entry or row on an ancestor covers its descendants).
Tests (`chart_test.go`, `validate_test.go`): `TestSpecBuilder`, one `TestValidate...` per problem kind, and a valid two-region spec that passes.
Review Focus: the root has no parent; ignored events on a parent cover children; dotted ids with a common prefix (`a.b` vs `a.bc`).

```spindle-task
id = "2.1"
files = ["internal/chart/chart.go", "internal/chart/validate.go", "internal/chart/chart_test.go", "internal/chart/validate_test.go"]
produces = ["chart.Spec", "chart.Validate"]
consumes = []
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestSpec|TestValidate" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/chart'
risk = []
```

spindle run --step task-2.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestSpec|TestValidate" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/chart'

### Task 2.2: Kernel step with hierarchy and orthogonal regions (D2, S17.1)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/chart/kernel.go`):
- `type Machine[C any] struct` built by `New[C any](s Spec[C]) (*Machine[C], error)`; `New` calls `Validate`.
- `Config` is a sorted `[]string` of active atomic states. `(*Machine[C]).Initial(ctx C) []string` enters the root.
- `(*Machine[C]).Step(cfg []string, event string, ctx C) (next []string, trace []string, err error)` runs one macrostep (S17.1):
  - selection inner first, document order within a state; in a parallel state each region selects;
  - every guard of a microstep reads the configuration and context at the start of that microstep; the selected transitions fire in the document order of their source states; of two whose exit sets overlap, the earlier wins;
  - targets: equal to the source is a self-transition (exit and re-enter the source only); a descendant of the source exits the source's active children and enters down to the target (the source is neither exited nor entered); an ancestor of the source exits up to and re-enters that ancestor;
  - firing: exit deepest first, transition actions, entry down to the target and its initial children;
  - then completion transitions and raised events (in raise order) until none is enabled.
- `Step` with event `""` runs only completion transitions (settle).
- A `Machine` holds no per-call state after `New`. An action raises an internal event through its context: when `C` implements `interface{ TakeRaised() []string }` (returns the raised events in raise order and clears the list), `Step` calls it after each microstep and processes those events in the current macrostep only. `runCtx` (3.1) implements it.
- More than 64 microsteps returns an error that holds the trace.
- `func In(cfg []string, state string) bool` is true when `state` or a descendant is active.
- `(*Machine[C]).Activities(cfg []string, ctx C)` runs the activity of every active state, root first, in document order.
Tests (`kernel_test.go`): `TestStepInnerFirst`, `TestStepExitEntryOrder`, `TestStepSelfTransitionReenters`, `TestStepDescendantTarget` (source not exited), `TestStepAncestorTarget` (ancestor entry runs), `TestParallelRegionsBothFire`, `TestParallelGuardsSeeStartConfig`, `TestParallelConflictEarlierWins`, `TestCompletionSettles`, `TestCompletionBound`, `TestRaiseInOrder`, `TestInDescendant`, `TestConfigSorted`, `TestActivitiesOrder`.
Review Focus: a transition from a parent while a child is active; a target inside another region of a parallel state; an internal transition keeps the configuration; deterministic order.

```spindle-task
id = "2.2"
files = ["internal/chart/kernel.go", "internal/chart/kernel_test.go"]
produces = ["chart.Step", "chart.In"]
consumes = ["chart.Spec", "chart.Validate"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestStep|TestParallel|TestCompletion|TestRaise|TestIn|TestConfig|TestActivities" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/chart'
risk = ["cross-module-invariant"]
```

spindle run --step task-2.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestStep|TestParallel|TestCompletion|TestRaise|TestIn|TestConfig|TestActivities" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/chart'

### Task 2.3: D2 diagrams

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/chart/d2.go`):
- `func D2[C any](s Spec[C]) string` starts with `vars: {d2-config: {layout-engine: tala; pad: 10}}`, then `direction: right`, then nested containers for compound and parallel states (parallel regions drawn with `style.stroke-dash: 2`), then one edge per transition, ids written with `%q`, labelled as `ItemLifecycleD2` labels today: the event, then `\n[guard]` when named, then `\n/ ` and the action names joined by `, ` (completion edges have no event), in spec order. Output is deterministic.
Tests (`d2_test.go`): `TestD2Nested` and `TestD2Labels` on a small spec.
Review Focus: quoting of ids with dots; empty guard and action lists; stable order.

```spindle-task
id = "2.3"
files = ["internal/chart/d2.go", "internal/chart/d2_test.go"]
produces = ["chart.D2"]
consumes = ["chart.Step"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestD2"'
risk = []
```

spindle run --step task-2.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/chart -run "TestD2"'

## Task 3: Graph vocabulary, item and parent charts, effect plumbing

```spindle-task
id = "3"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... ./internal/engine && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine'
```

### Task 3.1: Run effects, run events, plan facts

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/graph.go` (all additive, `omitempty` where JSON applies, so `next --json` is unchanged): `Action.Base string` (review base of a final re-review after the gates, F44); `Decision.Effects []RunEffect`; `Decision.PlanNote string` (the `planfile.invalid` `plan:` line); `Decision.Undispatched []string` (candidates for the dispatch block, F47); `Input.PlanFacts PlanFacts`; `Input.Head string` (HEAD's commit); `Input.ScopeTrees map[string]string` (step id → tree of its stamp scope). `apply.go` already declares `Effect` and `Events`: the names below must not clash.
- New `internal/graph/effects.go`:
  - `type RunEffectKind string`: `RunEffectAdoptPlan`, `RunEffectArchiveStep`, `RunEffectWriteQuestion`, `RunEffectRetryPlanCommit`, `RunEffectLedger`. `type RunEffect struct { Kind RunEffectKind; Step string; Hash string; Proposed string; Rename, Remove, Stale bool; Question []string; Event state.LedgerEvent }` (`Rename`: also rename the record's brief and report files; `Remove`: delete the record instead of archiving it; `Stale`: set `StalePlanReview` and end its moot chase; `Question`: the option actions). Doc: each effect is idempotent (S17.8); the engine keys ledger effects.
  - `type RunEvent struct { Name string; Step string; Status model.Status; Kind plan.ChangeKind; Grantable, Changed, Valid bool }` and the event name consts of S17.3: `EvEditStepStarted`, `EvPlanEdited`, `EvEditStepDone`, `EvStepDone`, `EvPlanAdopted`, `EvEmitted`, and the condition events `EvDispatch`, `EvCheckStale`, `EvReviewStale`, `EvContextCap`, `EvCapAgain`, `EvStepLost`, `EvChildrenDone`, `EvChildrenPending`.
  - `type PlanFacts struct { LiveHash string; Live *plan.Plan; LiveErrs []error; ProposedPath, ProposedHash string; Proposed *plan.Plan; ProposedErrs []error }`. Doc: `Input.Plan` is the adopted plan; `Live` is the plan file as it is now.
  - `ActionWave = "wave"`, `ActionStop = "stop"`, `ActionAbandon = "abandon"`; `func FixWavesActions(gateCause bool) []string` returns `[wave stop]`, or `[wave abandon]` when a red gate is among the causes (D17).
- New `internal/graph/runctx.go`: `type runCtx struct` embeds `*walker` and holds the chart state (`*state.ChartState`), the raised events and the effects; helpers `effect(RunEffect)` and `ledger(kind, step, text)`. No behaviour yet.
- `go build ./...` must pass.
Tests (`effects_test.go`): `TestFixWavesActions`, `TestRunEffectKindsDistinct`, `TestRunEventNamesDistinct`; the existing `TestDecide*`, goldens and `TestWorldTracksEngine` stay green.
Review Focus: `Decision` and `Action` JSON unchanged when the new fields are empty; no import cycle.

```spindle-task
id = "3.1"
files = ["internal/graph/graph.go", "internal/graph/effects.go", "internal/graph/runctx.go", "internal/graph/effects_test.go"]
produces = ["graph.RunEffect", "graph.RunEvent", "graph.Input.PlanFacts", "graph.Input.ScopeTrees", "graph.Decision.Effects", "graph.Decision.Undispatched", "graph.Action.Base", "graph.FixWavesActions", "graph.runCtx", "graph.Decision.PlanNote", "graph.Input.Head"]
consumes = ["chart.Step", "state.ChartState", "plan.ChangeKind", "model.Step.Actions"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz/... -run "TestFixWavesActions|TestRunEffectKinds|TestRunEventNames|TestDecide|TestQuickRunGolden|TestPlanRunGolden|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-3.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz/... -run "TestFixWavesActions|TestRunEffectKinds|TestRunEventNames|TestDecide|TestQuickRunGolden|TestPlanRunGolden|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 3.2: Item lifecycle on the kernel, phase stored (D5, S17.7)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- New `internal/graph/items.go`: `ItemChart` is a `chart.Spec[*applyCtx]` of flat states, one per `ItemPhase`, `committed` as `chart.Final`, built from the existing lifecycle rows in the same order (same guards and effects, same names), plus the S17.7 item rows: condition events `dispatch`, `context-cap`, `cap-again`, `check-stale`, `review-stale`, `step-lost` (names from 3.1) with the guards and targets of S17.7, and every ignored pair listed with `Ignore`. Their guards read facts the run chart passes in (`applyCtx` gains a `facts` field); the run chart fires them in Task 4.
- `internal/graph/apply.go`: `Apply` and `Promote` fire through the kernel machine and write `ItemState.Phase` after each transition. `lookup`, `fire` and the `rejected` map are replaced by the kernel and `ItemChart`'s ignored entries (the rejected pairs); `RejectedError` keeps its message; `Lifecycle()` returns the rows as today. `PhaseOf` and `phaseAfter` stay unchanged (recovery uses them). `ItemLifecycleD2` renders `chart.D2(ItemChart)` keeping today's header; `deciderMoves` goes (they are rows now).
- `var recordFindingsHook func(run *state.RunState, rec *state.StepRecord, rep *report.Report)` in `apply.go`, nil by default, called at the end of `recordMinor` and for every final and task review record `Apply` sees, when set (4.5 sets it).
- Regenerate `docs/diagrams/item-lifecycle.d2` with `spindle run --step task-3.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run TestItemLifecycleD2Golden -update'` (S17.10 allows it).
- Behaviour of `Decide` (still the old rules) must not change: `Phase` is written but nothing reads it yet.
Tests: `items_test.go`: `TestItemChartValid`, `TestItemChartRowsMatchLifecycle`, one test per new row, `TestItemChartCommittedFinal`. `apply_test.go`: `TestApplyStoresPhase` (after each table row, `Phase` equals `PhaseOf` of the same run), existing `TestLifecycle*`, `TestRejected*`, `TestItemLifecycleD2Golden`.
Review Focus: guard order within one (phase, event) group; `Promote` from a phase with no row logs the same note as today; `Phase` written for an item created by `itemOf`; the `item-lifecycle.d2` diff only adds the S17.7 edges and changes no existing edge.

```spindle-task
id = "3.2"
files = ["internal/graph/items.go", "internal/graph/apply.go", "internal/graph/items_test.go", "internal/graph/apply_test.go", "docs/diagrams/item-lifecycle.d2", "internal/graph/fix1_test.go"]
produces = ["graph.ItemChart", "graph.recordFindingsHook"]
consumes = ["graph.RunEffect", "chart.Step", "chart.D2", "state.ItemState.Phase"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... -run "TestItemChart|TestApply|TestLifecycle|TestItemLifecycleD2Golden|TestRejected|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-3.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... -run "TestItemChart|TestApply|TestLifecycle|TestItemLifecycleD2Golden|TestRejected|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 3.3: Parent chart (S17.7, D35)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/parents.go`):
- `ParentChart` is a `chart.Spec[*applyCtx]` with states `waiting` (initial), `checking`, `fixing`, `committing`, `needs-human`, `committed`, and exactly the rows and ignored pairs of the S17.7 parent table, including the `children-pending` row back to `waiting` (a replan or edit added a leaf to the subtree; it archives a running `parent-<id>/check`). `Rounds` of the parent's `ItemState` counts fix rounds; the cap is `Thresholds.MaxFixRounds`.
- `func ApplyParent(run *state.RunState, rec *state.StepRecord, cfg *config.Config) []state.LedgerEvent` fires `step-done` rows for records of `parent-<id>/...` and `human/parent-<id>` and writes the parent's `ItemState.Phase`; the accept row logs nothing, because `applyRunLevel` keeps today's `human/parent-*` accept note; 3.6 wires `ApplyParent` into the engine's and the World's `finishRecord`; nothing reads a parent's phase until the chart runs (5.2).
- `func parentPhaseOf(in Input, p *plan.Task) string` derives a parent's phase from records with the rules of today's `parentDone()` (used only by recovery, 5.1).
- `func ParentLifecycleD2() string` and the new diagram golden `docs/diagrams/parent-lifecycle.d2`, written with `spindle run --step task-3.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run TestParentLifecycleD2Golden -update'`.
Tests (`parents_test.go`): `TestParentChartValid`, one test per row (pass without fixes, pass after a fix, fail with rounds left, fail at the cap, human accept, human retry, stale before and after the final stage, children pending from `committed` and from `checking`), `TestParentPhaseOfMatchesParentDone` (on the inputs of today's parent tests in `graph_test.go`), `TestParentLifecycleD2Golden`.
Review Focus: a parent with no integration test; a parent of parents; the cap counted across a human retry.

```spindle-task
id = "3.3"
files = ["internal/graph/parents.go", "internal/graph/parents_test.go", "docs/diagrams/parent-lifecycle.d2"]
produces = ["graph.ParentChart", "graph.ApplyParent", "graph.parentPhaseOf"]
consumes = ["graph.ItemChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestParent" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-3.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestParent" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 3.4: Code-check and parent-check commands with scoped gates (F52)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/gatecmd.go`):
- `func CodeCheckCmd(cfg *config.Config, t *plan.Task) string`: `t.Test`, then for each gate of the classes of `t.Files` (the `always` class included, gate order as `gates()` lists them) that has `Scoped`, ` && ` plus `Scoped` with `{dirs}` replaced. With no scoped gate the result is exactly `t.Test`, so goldens hold.
- `func ParentCheckCmd(cfg *config.Config, p *plan.Task, leafFiles []string) string`: the same over `p.IntegrationTest` and the files of every leaf under `p`.
- `{dirs}`: the sorted unique `path.Dir` of each file, `./`-prefixed, each shell-quoted with the rule of `shellLine` (plain when it holds only `[A-Za-z0-9_./=:-]`), joined by spaces.
- The old rules in `rules.go` keep calling `t.Test`; the chart activities (4.4) call these functions.
Tests (`gatecmd_test.go`): `TestCodeCheckCmdNoScoped` (equals `t.Test`), `TestCodeCheckCmdScoped`, `TestCodeCheckCmdQuotesDirs` (a dir with a space), `TestParentCheckCmd`.
Review Focus: a file at the repo root (`./.`); duplicate dirs; a class with no gates; gate order.

```spindle-task
id = "3.4"
files = ["internal/graph/gatecmd.go", "internal/graph/gatecmd_test.go"]
produces = ["graph.CodeCheckCmd", "graph.ParentCheckCmd"]
consumes = ["config.Gate.Scoped", "graph.ParentChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestCodeCheckCmd|TestParentCheckCmd"'
risk = []
```

spindle run --step task-3.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestCodeCheckCmd|TestParentCheckCmd"'

### Task 3.5: Facts to run events (S17.3, D31)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/events.go`):
- `func FactEvents(in Input, seen state.ChartSeen) (evs []RunEvent, next state.ChartSeen)` (`Events` is taken by `apply.go`). Pure. Returned in the S17.3 order: `edit-step-started` (by step id), `plan-edited`, `edit-step-done` (by step id), `step-done` (by end time, then id).
  - `edit-step-started`: a `task-<id>/replan` record that is running, or done and not in `seen.Done`, and is not in `seen.ReplanSteps` (it joins `next.ReplanSteps`); `edit-step-done`: an id of `next.ReplanSteps` (including one added earlier in this call) whose record is no longer running, with `Changed` set when the live hash differs from `Run.PlanHash` and `Valid` when the live plan has no problems. So a replan finished by `done` with no pass in between yields `edit-step-started`, `plan-edited`, `edit-step-done` in one call (S17.3, N1).
  - `plan-edited` is level-triggered: it is returned on every call while the live plan is known (`PlanFacts.LiveHash` non-empty and `Live` non-nil; graph tests and the fuzz World pass neither, so they never fire it), `PlanFacts.LiveErrs` is empty, `PlanFacts.LiveHash != Run.PlanHash`, and `plan.Classify(in.Plan, Live)` is not `none`; `Kind` from `Classify`; `Grantable` set when every added file of a `files-added` change meets the S11.4 grant cases (tests-trait, or same directory as a declared file of that task; no other unfinished leaf declares it; no `schema` trait; use `pathclass` and the config traits). It never touches `next`.
  - `step-done`: every done, non-archived record whose id is not in `seen.Done` or whose `Ended` differs; `next.Done` gains it.
- Staleness, dirty paths, plan problems and the plan-commit failure are not events (S17.3): the region guards read them.
- A first call with an empty `seen` returns `step-done` for every done record: callers pass a `seen` from recovery (5.1). Document it.
Tests (`events_test.go`): one `TestFactEvents...` per event kind, `TestFactEventsOrder`, `TestFactEventsIdempotent` (a second call with `next` returns only a still-pending `plan-edited`), `TestFactEventsPlanEditedLevel` (returned again while the edit is not adopted), `TestFactEventsNoneFiresNothing`, `TestFactEventsEmptyPlanFactsFireNothing`, `TestFactEventsReplanDoneUnseen` (started, edited, done in one call), `TestFactEventsGrantable`.
Review Focus: an archived record never fires; a re-run record (same id, later `Ended`) fires again; an invalid live plan never fires `plan-edited`.

```spindle-task
id = "3.5"
files = ["internal/graph/events.go", "internal/graph/events_test.go"]
produces = ["graph.FactEvents"]
consumes = ["graph.RunEvent", "plan.Classify", "graph.CodeCheckCmd"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestFactEvents" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-3.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestFactEvents" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 3.6: Engine and World effect plumbing, inactive until the switch (D7, D34, S17.8)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (the old `Decide` returns no effects, so behaviour does not change in this leaf):
- New `internal/engine/chart.go`:
  - `func (p *pass) runEffects(effs []graph.RunEffect) error` runs each effect idempotently: adopt (copy a proposed plan over the live file when `Proposed` is set, saving a differing live text as `plans/plan-<n>.dropped.md` with the ruling `live edit replaced by the proposed plan of <step>`; then today's `adoptPlan` body; set mode `plan` for a multi-leaf plan; adopting the current hash does nothing; log `plan-drift` `plan changed; now version <n>` for a live edit, `replan` `replanned task <id>` for a replan (the only writer of that line; the chart row names it for reference), `replan` `plan review fixes` for a review fix); archive (`p.archive`; with `Rename`, rename the brief and report files of every attempt 1..n of the step that carry no suffix to `<name>__e<episode>` (or to `<name>__e<episode>i<k>` with `Stale`, k = `Review.Interruptions`); a rename never replaces an existing file (an existing target while the source exists is an error, never an overwrite); with `Remove`, delete the record instead of archiving it; with `Stale`, set `StalePlanReview` and run `endMootChase`; a rename whose source is gone and whose target exists counts as done); write question (the S17.5 engine question for the step's current attempt at a path keyed by attempt, then the record's `Question`; same content does nothing); retry plan commit; ledger. Every ledger effect gets `Key = <Chart.Pass>/<n>`, n counting every ledger effect of the pass across all its `Decide` calls. A commit that finds nothing to commit succeeds.
  - `func (p *pass) planFacts() graph.PlanFacts`: the live plan (parse, hash, problems) and the proposed plan at `Store.ProposedPlanPath("plan-review", attempt)` of the latest plan-review attempt.
  - Test hook `Options.crashAfterEffects`: return an error after effects and before save.
  - `func RegisterDispatchHarness(name string)` and `func dispatchHarnessRegistered(name string) bool`: a harness adapter declares the `pre-tool-agent-call` feature (S5); 5.5 registers Claude Code and 5.6 reads it.
- `internal/engine/engine.go`: `facts()` fills `Input.PlanFacts`, `Input.Head` and `Input.ScopeTrees` (the tree of each stamped record's scope, from the stamp package's scope listing); `runPass` runs `runEffects(d.Effects)` after each `Decide`, and when they include an adoption it reloads the plan and decides again before `markRunning`, printing only the second decision (D34); each locked save increments `Chart.Pass` (when `Chart` is set) and sets `RunState.Writer`; `finishRecord` also calls `graph.ApplyParent`. `Check` never runs effects or saves.
- `internal/fuzz/world.go`: `Next` runs the same effects on its in-memory run (archive and remove, ledger with keys; adopt and question are no-ops at graph level); `finishRecord` calls `graph.ApplyParent`.
Tests (`chart_test.go`): `TestRunEffectsIdempotent` (each effect kind twice equals once: state, files, ledger), `TestRunEffectsRenameEveryAttempt` (two episodes, each with a `fixed` re-review: four reports survive; and an episode interrupted by a replan, resumed with a new attempt 1, then followed by a new episode: every report survives, none is overwritten), `TestRunEffectsLedgerKeysAcrossDecides`, `TestRunEffectsProposedDropsLiveEdit`; goldens, `TestStall*`, `TestWorldTracksEngine` unchanged.
Review Focus: nothing changes while the old `Decide` runs; a rename replayed after a crash; `Pass` untouched by `check`.

```spindle-task
id = "3.6"
files = ["internal/engine/chart.go", "internal/engine/chart_test.go", "internal/engine/engine.go", "internal/fuzz/world.go"]
produces = ["engine.runEffects", "engine.Options.crashAfterEffects", "engine.RegisterDispatchHarness"]
consumes = ["graph.FactEvents", "graph.RunEffect", "graph.ParentChart", "state.LedgerEvent.Key", "state.RunState.Writer", "state.Store.ProposedPlanPath", "plan.UncheckBoxes"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz/... -run "TestRunEffects|TestQuickRunGolden|TestPlanRunGolden|TestStall|TestWorldTracksEngine|TestKnownFailing|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine ./internal/fuzz/...'
risk = ["cross-module-invariant", "concurrency"]
```

spindle run --step task-3.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz/... -run "TestRunEffects|TestQuickRunGolden|TestPlanRunGolden|TestStall|TestWorldTracksEngine|TestKnownFailing|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine ./internal/fuzz/...'

## Task 4: Run chart regions

```spindle-task
id = "4"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
```

### Task 4.1: The `plan`, `planfile` and `plancommit` regions (S17.4, D32, D33)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/runplan.go`):
- `func planRegions(b *chart.Spec[*runCtx])` adds the three regions of S17.4 with every row and every `Ignored` pair of its tables, the guards and actions named as there, and the `done` final states entered on `In(main.finished)`.
- `plan.reviewing` entry (from outside `plan.reviewing` only): when `Review.Interrupted` is set, clear it and keep the episode and round (a replan interrupted it); else start an episode (`Review.Episode + 1`, `Round = 0`), and when a finished `plan-review` record of the previous episode exists, return `RunEffectArchiveStep{Step: "plan-review", Rename: true, Remove: true}`: rename the brief and report files of every attempt of that episode to `<name>__e<episode>` and remove the record from `Steps` (as today's drift does), so attempt 1 of the new episode reuses the plain paths (D33; `TestStallPlanDrift` pins them, `d2_test.go` `finished` expects the record gone). (`RunEffect.Remove` comes from 3.1; the engine side is 3.6.)
- The `fixed` re-review row targets `reviewing.agent` itself (self-transition): `reviewing`'s entry does not run, so `Round` survives; `Round + 1 < 2` re-reviews, `>= 2` is the cap (G4 note via `RunEffectLedger` and `Decision.PlanNote` on that pass). `RunState.PlanReviews` keeps counting every review (stall tests read it).
- Activities: `plan.reviewing.agent` emits `plan-review` only while no `plan-review` record of this episode is running, `main.planning.checking` is not active and every leaf passes its size check; `plan.reviewing.human` emits `human/plan-review` as today; `planfile.invalid` sets `Decision.PlanNote` and emits `human/plan-errors` only when no other region emitted a step and no work other than `human/*` steps is in flight; `plancommit.failed` emits `human/auto-plan-commit` (`HumanAutoStep(PlanCommitStep)`) with today's reason, and while it is active the `main` and `plan` activities emit nothing.
- Adoption is `RunEffectAdoptPlan` with the hash (and `Proposed` when a proposed plan wins, D10); every adopt action raises `plan-adopted` with the kind. The `edit-step-done` adopt rows also archive the replanned task's records (archive effects) and mark a multi-leaf plan for mode `plan` (the effect body does it, 3.6). Rulings use `KindRuling`.
- Hold rows (`reviewing`, `editing` on `plan-edited`) adopt nothing and change no `Seen` field.
- `reviewing` on `edit-step-started` returns `RunEffectArchiveStep{Step: "plan-review", Rename: true, Stale: true}` for a running `plan-review` (D2: the engine sets `StalePlanReview` and ends its moot chase, as `archiveRunningPlanReview` does; its files go to `__e<episode>i<k>`), sets `Interrupted` and adds 1 to `Review.Interruptions` before the effect.
- The "plan unchanged" `edit-step-done` rows write the one `replan-kept` ledger line (kind `KindReplanKept`, today's text); the `replanned task <id>` line comes from the adopt effect only (3.6).
- The `edit-step-done` rows adopt only a changed and valid live plan; with an invalid live plan they adopt nothing and go to the state the episode implies (three rows, S17.4). The adopt rows set `PlanReviews = 0` (the adopt effect writes `replanned task <id>`), recompute the start tier of a kept leaf that has not started writing (`StartTier`), and mark a multi-leaf plan for mode `plan` (all as today's `replanned()`).
- `planfile` treats an unknown live plan (empty `PlanFacts`) as valid.
- runctx.go (added by replan): runCtx gains `ev RunEvent` (the external event of the current macrostep; 4.7 sets it before `chart.Step`), `pending []string`, `raise(RunEvent)` (appends to `raised` and `pending`) and `TakeRaised() []string` (returns `pending`, then clears it). Plan-region guards read the event payload from `c.ev`; a row that needs the kind of a raised `plan-adopted` reads the last entry of `c.raised`.
Tests (`runplan_test.go`, on a test chart with these regions and a stub `main`): `TestPlanRegionPassApproves`, `TestPlanRegionFixedReReviewsOnce` (the round survives the self-transition), `TestPlanRegionCapNote`, `TestPlanRegionBookkeepingNoReview`, `TestPlanRegionFilesAddedGrantable`, `TestPlanRegionFilesAddedNotGrantableReviews`, `TestPlanRegionStructuralReviews`, `TestPlanRegionHeldEditAdoptedAfterPass` (C2), `TestPlanRegionReplanDuringPlanning` (from `unreviewed`), `TestPlanRegionReplanInterruptsReview` (resume keeps the round), `TestPlanRegionNewEpisodeRemovesRenamed`, `TestPlanRegionReplanAdoptResetsReviews`, `TestPlanRegionReplanFinishedUnseen` (one call: started, held edit, done adopts with the replan actions), `TestPlanRegionReplanInvalidAdoptsNothing`, `TestPlanfileUnknownIsValid`, `TestPlanfileInvalidAndRevert`, `TestPlancommitFailedKeepsReviewState`, `TestPlanRegionsValid` (`chart.Validate` empty).
Review Focus: hold then release adopts once; the episode starts only from outside `reviewing`; `human/plan-errors` never while work runs; a commit failure during a review resumes the review.

```spindle-task
id = "4.1"
files = ["internal/graph/runplan.go", "internal/graph/runplan_test.go", "internal/graph/runctx.go"]
produces = ["graph.planRegions"]
consumes = ["graph.FactEvents", "chart.In", "state.KindRuling", "graph.ParentChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestPlanRegion|TestPlanfile|TestPlancommit" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestPlanRegion|TestPlanfile|TestPlancommit" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.2: `main.planning`, `main.executing` and the `liveness` region (S17.5, S17.6)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/runmain.go`):
- `func mainRegion(b *chart.Spec[*runCtx])` adds `main` (compound, initial `planning`), `main.planning` (`checking` initial, `reviewing`, `scheduling`), `main.executing`, and the S17.5 rows whose source is one of them (including both `plan-adopted` rows and the guard `every top-level task done; In(plan.approved)` into `final.reviewing`), with their `Ignored` pairs.
- Activities: `planning.checking` emits `size-check` (auto routine `size-check`) until done, then `task-<id>/replan` for each failing leaf, exactly as `sizeCheck()`; `planning.scheduling` emits `batches`; `executing` emits `size-check` and `batches` autos when their records are missing, `task-<id>/replan` for each unstarted leaf whose size check fails, and calls the item and parent activities (4.3, 4.4) through function variables those leaves set (nil emits nothing, so this leaf compiles alone).
- `func livenessRegion(b *chart.Spec[*runCtx])`: `ok` (initial), `stuck`, `done` and the S17.6 rows. "In flight" counts running agent, control, command, finish and human steps other than `human/stuck`, and alive jobs (never the `human/stuck` record, so the region does not flap); the `ok → stuck` guard also requires `!In(main.finishing.dirty)`, which owns its own `human/stuck`. The `stuck` activity emits `human/stuck` with the reason `result()` builds today; its exit returns `RunEffectArchiveStep` for a running `human/stuck` and a `stuck cleared` ledger effect.
- The `run` activity (control steps and question waits) calls `w.control()` and `w.questions()` unchanged; register it as `runActivity`, with a comment naming the recorded exception of S17.2.
- Phase entry and exit on each `main` state return a `KindPhase` ledger effect and set `Chart.Entered` (G62).
Tests (`runmain_test.go`, on a test chart with these regions, stub `plan` states and a stub `main.final.reviewing`): `TestMainRegionPlanningOrder`, `TestMainRegionReplanOnSizeFail`, `TestMainRegionAdoptionRestartsChecking`, `TestMainRegionExecutingRunsAutosAgain`, `TestMainRegionExecutingReplansNewOversizeLeaf` (I6), `TestMainRegionFinalWaitsForPlanApproved` (I24), `TestLivenessStuckAndClear`, `TestLivenessDoesNotFlap` (I5), `TestLivenessAnsweredClears`, `TestMainRegionPhaseLedger`.
Review Focus: phase effects idempotent on a replayed pass (keys); size-check failure text unchanged; the question wait of a pending `human/*` step keeps liveness `ok`.

```spindle-task
id = "4.2"
files = ["internal/graph/runmain.go", "internal/graph/runmain_test.go"]
produces = ["graph.mainRegion", "graph.livenessRegion"]
consumes = ["graph.planRegions", "state.KindPhase"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestMainRegion|TestLiveness" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestMainRegion|TestLiveness" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.3: Item activities, writer side (S17.7)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/itememit.go`):
- `writerActivity(c *runCtx, id model.TaskID, t *plan.Task)` emits, from the stored `ItemState.Phase`, what today's `leaf()`, `consultantResult()`, `capHit()`, `consultant()` and `writerStep()` emit for `pending`, `implementing`, `fixing`, `consulting`, `replanning`, `needs-human`: the same step ids, roles, tiers, models, inputs, resume values, reasons and statuses. Reuse the `walker` helpers; add no method whose name `rules.go` already uses.
- Before emitting, fire the item condition events while their condition holds: `dispatch` per item in scheduling order (critical path, then plan order; each guard sees the holds of items dispatched earlier in the pass; guard: producers committed, no held file, `!chart.In(cfg, "plan.reviewing")`, this leaf passes its size check), `context-cap`, `cap-again`, `step-lost` (a writer archived by a chase).
- Set the function variable of 4.2 for the writer phases.
Tests (`itememit_test.go`): table tests that put an item in each writer phase with the records today's tests use (copy the inputs of `TestDecide` cases for implement, fix, consultant, context and replan) and assert the same `Ready` as the old `Decide` on the same input; `TestWriterActivityWaitsDuringPlanReview` (unstarted waits, started continues); `TestDispatchOrderSeesEarlierHolds`. Expected `Ready` ids (and phases) are literals in the test table, copied from the old `Decide` output when the leaf is written; no test calls `Decide` or `DecideLegacy` as the oracle (the differential fuzz of 5.7 is the live comparison).
Review Focus: tier and resume of a re-emitted writer; a consultant newer than the latest writer; the order of `Ready`.

```spindle-task
id = "4.3"
files = ["internal/graph/itememit.go", "internal/graph/itememit_test.go"]
produces = ["graph.writerActivity"]
consumes = ["graph.mainRegion", "graph.ItemChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestWriterActivity|TestDispatchOrder" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestWriterActivity|TestDispatchOrder" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.4: Item activities, check side; parent activities (S17.7, F52, D35)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/itemcheck.go`):
- `checkActivity(c *runCtx, id model.TaskID, t *plan.Task)` emits for `checking`, `reviewing`, `committing` what `checks()` and `fixRound()` emit today, with the code-check command from `CodeCheckCmd` (equal to `t.Test` without scoped gates).
- Before emitting, fire `check-stale` and `review-stale` on the item while the result is stale (level; S17.3).
- `parentActivity(c *runCtx, p *plan.Task)`: fire `children-done` while every child is done, `children-pending` while a leaf of the subtree is not committed, and `check-stale` while the parent's check is stale, then emit per the parent phase (S17.7 parent activities): `parent-<id>/check` with `ParentCheckCmd`, `parent-<id>/fix-<n>` (scope: leaf files; inputs: the failed check log) or the shared-file wait, `parent-<id>/commit`, `human/parent-<id>` with today's reason.
- Set the function variables of 4.2 for these phases and for parents.
- parents.go (added by replan, review F-1/F-2 and spec commit): `commitDone()`; pass-no-fix guard = pass && (Rounds==0 || commitDone()); pass-after-fix = pass && Rounds>0 && !commitDone(); new rows `fixing`/`committing` --check-stale--> `checking`; regenerate parent-lifecycle.d2; emitParentCommit emits while the commit is not done (no time comparison). Drop EvCheckStale from the Ignore entries of ParentFixing and ParentCommitting. Regenerate the golden with spindle run --step task-4.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run TestParentLifecycleD2Golden -update'; this parent-lifecycle.d2 change is the one golden change this leaf may make.
Tests (`itemcheck_test.go`): the same-`Ready`-as-old-`Decide` table for code check, review, fix rounds, commit, stale review at commit (as `TestStaleReviewAtCommitIsReemitted` sets it up), parent check pass, fail, fix, commit, cap and accept (copy today's parent cases from `graph_test.go`); `TestCheckActivityScopedGate`. Expected `Ready` ids (and phases) are literals in the test table, copied from the old `Decide` output when the leaf is written; no test calls `Decide` or `DecideLegacy` as the oracle (the differential fuzz of 5.7 is the live comparison).
Review Focus: a stale code check during `committing`; a parent fix running while a sibling commits; the parent stays committed once the final stage started.

```spindle-task
id = "4.4"
files = ["internal/graph/itemcheck.go", "internal/graph/itemcheck_test.go", "internal/graph/parents.go", "internal/graph/parents_test.go", "docs/diagrams/parent-lifecycle.d2"]
produces = ["graph.checkActivity"]
consumes = ["graph.writerActivity", "graph.CodeCheckCmd", "graph.ParentChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestCheckActivity|TestParent" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestCheckActivity|TestParent" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.5: `main.final`: reviews, waves, convergence, finding ledger (F40, F42)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/runfinal.go`):
- `func finalRegion(b *chart.Spec[*runCtx])` adds `main.final` (`reviewing` initial, `fixing`, `committing`, `escalated`) and the S17.5 rows whose source is `final.reviewing`, `final.fixing` or `final.committing`, with their `Ignored` pairs. Every `final.reviewing` guard starts with "all final reviews current" (C5).
- Activities: `reviewing` emits each final review that is not current, inputs the reports with an open minor (as `finalStage()`); `fixing` emits `final/fix-<FixWaves+1>` with every open finding report and red gate log, or waits while it runs; `committing` emits `final/commit-<n>` (auto routine `commit`) named after the latest pending wave (`PendingWaves`).
- `main.final` entry and exit return the `KindPhase` ledger effect and set `Chart.Entered`, with the helper of 4.2.
- `final.fixing` on `step-done(final/fix-<n>)` with any status but done or done-with-concerns goes to `final.reviewing` and records the wave as ended not done; the `final.reviewing` row "last wave ended not done" then escalates before another wave, after the re-reviews and the commit of its partial edits ran, as today (I9; `TestRetriedBlockedWaveCommitsAgain` keeps its flow).
- Convergence: `func stalled(c *runCtx) (bool, []string)` over `RunState.Waves` and `RunState.Findings` exactly as S17.5 defines it: a red gate enters a wave's `Inputs` as `gate/<name>@<scope tree>` from `Input.ScopeTrees`; it stalls when it fails again on the same scope tree, or when it has no log and fails again; minors never stall; records without ids count as converged. The ceiling is `Thresholds.MaxFixWaves` (the Go field; the key becomes `fix_wave_ceiling` in 5.3).
- `recordFindings(run, rec, rep)` set as `recordFindingsHook` in this file's `init`: assigns `<step id>__a<attempt>#<n>` ids to findings without one (I2), adds open entries to `RunState.Findings`, fills the latest wave's `After`, marks input minors `fixed` when re-reviews after a done wave do not report their id, and keeps `RunState.MinorFindings` equal to the reports with an open minor.
- internal/state/chart.go (added by replan, review F-1): `Wave` gains `Severe []string` (`json:"severe,omitempty"`), the ids of the wave's critical and important inputs as they were when `fnaRecordWave` recorded the wave; `stalled()` compares against that snapshot, not the ledger's current severities (a minors-only wave stays auto-granted when a re-review echoes a minor as important; an important echoed as minor still counts in the before set). The no-log gate rule reads the input failure's log (D14).
Tests (`runfinal_test.go`, on a test chart with stub `main.final.escalated`, `main.gates` and the 4.2 regions): `TestFinalRegionWaitsForCurrentReviews` (no wave, commit or gates before every review is current), `TestFinalRegionWaveConverges`, `TestConvergenceSameIDStalls`, `TestConvergenceIDsCarryAttempt`, `TestConvergenceCountGrowthStalls`, `TestConvergenceMinorsNeverStall`, `TestConvergenceNoIDsConverge`, `TestConvergenceGateNewTreeGranted`, `TestConvergenceGateSameTreeStalls`, `TestConvergenceGateNoLogOnce`, `TestFinalRegionCeiling`, `TestFindingsFixedAfterCleanReReview`, `TestFinalRegionNotDoneWaveAsksBeforeNext` (blocked and needs-context).
Review Focus: a finding echoed with a new severity; `MinorFindings` order stable; a blocked wave does not increment `FixWaves`.

```spindle-task
id = "4.5"
files = ["internal/graph/runfinal.go", "internal/graph/runfinal_test.go", "internal/state/chart.go"]
produces = ["graph.finalRegion"]
consumes = ["graph.checkActivity", "state.RunState.Findings"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/state -run "TestFinalRegion|TestConvergence|TestFindings|TestChartState" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/state -run "TestFinalRegion|TestConvergence|TestFindings|TestChartState" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.6: Escalation, gates and finishing (F39, F42, F44, D17)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/runfinish.go`):
- `func finishRegion(b *chart.Spec[*runCtx])` adds `main.final.escalated`, `main.gates`, `main.finishing` (`ready` initial, `dirty`, `abandon`), `main.finished` and the S17.5 rows whose source is one of them, plus the two `plan-adopted` rows from `final`, `gates` and `finishing`, with their `Ignored` pairs.
- `escalated`: entry returns `RunEffectWriteQuestion` for `human/fix-waves` with `Question = FixWavesActions(gateCause)`; the activity emits `human/fix-waves` with `Step.Actions` set the same and the reason (stalled ids, the ceiling, or the ended wave). Rows: `wave` → `final.fixing`; `stop` → `final.committing` or `gates` (two guarded rows), marking every open finding and open minor `accepted` (one `KindAccepted` ledger effect each); `abandon` → `finishing.abandon`. An `Accept` answer with no action counts as `stop`. An answer with neither field whose record has an empty `Actions` (written before records carried actions) counts as `wave` (S17.5).
- `gates`: emits every gate that is not current, as `finalStage()`; rows: a final review not current → `final.reviewing`; all passed → `finishing`; a failed gate with the not-done, ceiling and stall guards of S17.5 (four rows). No red gate is ever accepted.
- `finishing`: entry sets `Chart.GatesHead = Input.Head` and logs the phase. Rows: not abandoning and a final review not current → `final.reviewing`, and the re-review's `Action.Base = Chart.GatesHead` (F44; the engine builds the first-parent, remerge package from it, 6.1); not abandoning and a gate not current → `gates`; `ready ⇄ dirty` on `DirtyPaths`; `dirty` exit archives `human/stuck` and logs `stuck cleared` (G66, G69). Activities: `ready` emits `finish` (merged, abandoned); `dirty` emits `human/stuck` with today's dirty-paths text; `abandon` emits `finish` with `abandoned` only.
- `step-done(finish)` → `finished`.
- `main.gates` and `main.finishing` entry and exit, and `main.finished` entry, return the `KindPhase` ledger effect and set `Chart.Entered`, with the helper of 4.2.
Tests (`runfinish_test.go`, on a test chart composed from the regions of 4.1-4.5): `TestEscalationWritesQuestion`, `TestEscalationGateCauseOffersAbandon`, `TestEscalationWaveAction`, `TestEscalationStopAccepts`, `TestEscalationAcceptWithoutActionIsStop`, `TestEscalationOldRecordEmptyIsWave`, `TestGatesRegionCeiling`, `TestGatesRegionStaleReviewGoesBack`, `TestFinishRegionPostGateBase`, `TestFinishRegionStaleGateGoesBack`, `TestFinishRegionDirtyClears`, `TestFinishRegionAbandonOnly`, `TestFinishRegionNewLeafBackToExecuting`.
Review Focus: `stop` with pending waves commits first; `Base` only after the gates passed once; the abandon path never re-reviews.

```spindle-task
id = "4.6"
files = ["internal/graph/runfinish.go", "internal/graph/runfinish_test.go"]
produces = ["graph.finishRegion"]
consumes = ["graph.finalRegion", "state.KindAccepted", "graph.FixWavesActions"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestEscalation|TestGatesRegion|TestFinishRegion" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestEscalation|TestGatesRegion|TestFinishRegion" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 4.7: Compose the run chart and the chart pass (S17.2, S17.3, S17.8)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (new `internal/graph/run.go`):
- `var RunChart` builds `run` (parallel) from `mainRegion`, `finalRegion`, `finishRegion`, `planRegions` and `livenessRegion`; `chart.Validate` must return nothing (a test, and a panic at init).
- The builder adds `emitted` to the ignored list of every state without a row for it, and `plan-adopted` to every state outside `main` (S17.1).
- `func decideChart(in Input) Decision`: return `Done` (as today's early return, with full progress) when `Run.Finished` is set or `main.finished` is active; return today's immediate `human/plan-errors` (phase `planning`) when `Input.PlanErrors` is set (problems of the adopted plan copy, S17.8), and today's `human/stuck` when `Input.Plan` is nil. Otherwise: (1) when `in.Run.Chart` is nil, call the recovery function variable (set by 5.1; until then start from `Initial(ctx)` with `Seen` from the current facts); (2) settle; (3) for each `FactEvents(in, Chart.Seen)` event in order, one macrostep; (4) settle; (5) run activities into a `walker` result (activities fire the item and parent condition events); (6) raise `emitted` to `liveness` and run its activity; (7) build `Decision` with `Phase` from `main` (`planning`, `tasks` for `executing`, `final`, `gates`, `finishing`, `finished`), `Alert`, `Progress`, `JobLines`, `Effects`, `PlanNote`, `Undispatched`; store `Config` and `Seen`. A kernel error becomes `human/stuck` with the trace.
- `Undispatched`: running agent records with no `Dispatched`, when some record of the run has `Dispatched` set; never a controller-role step or a step whose `Resume` is set (D20). The engine applies the harness scope and the block cap (5.6).
- `func ChartPass(in Input) Decision`: steps (1)-(4) and the effects of `decideChart` only (recovery when `Chart` is nil, settle, fact events, settle). It runs no activity, raises no `emitted`, returns no `Ready` and stores `Config` and `Seen` in `in.Run.Chart`; `done` uses it (S17.8). Test `TestChartPassNoActivities`.
- `func RunChartD2() string` and the new diagram golden `docs/diagrams/run-chart.d2`, written with `spindle run --step task-4.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run TestRunChartD2Golden -update'`.
- `Decide` still runs the old rules; nothing calls `decideChart` outside tests yet.
Tests (`run_test.go`): `TestRunChartValid`, `TestRunChartD2Golden`, `TestDecideChartQuickPath` and `TestDecideChartPlanPath` (drive a run through every `main` state with records put in order and compare `Ready` ids with the old `Decide` at each pass), `TestDecideChartSettlesWithoutEvents`, `TestDecideChartDoneShortCircuit`, `TestDecideChartUndispatched`, `TestDecideChartIdempotent`, `TestChartPassNoActivities`. Expected `Ready` ids (and phases) are literals in the test table, copied from the old `Decide` output when the leaf is written; no test calls `Decide` or `DecideLegacy` as the oracle (the differential fuzz of 5.7 is the live comparison).
Review Focus: `Phase` strings equal the old ones; effects not duplicated by a second call; kernel error path.

```spindle-task
id = "4.7"
files = ["internal/graph/run.go", "internal/graph/run_test.go", "docs/diagrams/run-chart.d2"]
produces = ["graph.RunChart", "graph.ChartPass", "graph.decideChart"]
consumes = ["graph.planRegions", "graph.mainRegion", "graph.writerActivity", "graph.checkActivity", "graph.finalRegion", "graph.finishRegion", "chart.D2"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestRunChart|TestRunChartD2Golden|TestDecideChart|TestChartPass" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-4.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestRunChart|TestRunChartD2Golden|TestDecideChart|TestChartPass" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

## Task 5: Switch to the chart

```spindle-task
id = "5"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz/... ./internal/shellcheck ./internal/harness/... ./internal/config ./hooks && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'
```

### Task 5.1: Recovery of schema-1 runs (D6, D29, S17.8)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- New `internal/graph/recover.go`: `func Recover(in Input) *state.ChartState`, pure. Item phases: `PhaseOf` per leaf; parent phases: `parentPhaseOf` (3.3); both written into `ItemState.Phase`. `main`: the first unmet step of today's chain (`sizeCheck`, `planReview`, `batchesStep`, `tasks`, then inside `finalStage`: running wave → `final.fixing`; reviews pending → `final.reviewing`; blocked wave or a spent cap → `final.escalated`; pending waves → `final.committing`; gates pending or failed → `gates`; else `finishing.ready` or `finishing.dirty`; `finish` done → `finished`). `plan`: `unreviewed` before the size check passed, `reviewing.agent` when the plan review is not passed, `reviewing.human` after `needs-human`, `editing` while a replan runs, else `approved`; `Review.Episode` 1 once a plan review exists. `planfile`, `plancommit`, `liveness` by their guards. `Seen.Done` = every done record; `Seen.ReplanSteps` = the running replan steps. `Review.Round = RunState.PlanReviews` (a run-wide count that equals today's per-run cap). When `RunState.Findings` is empty and `MinorFindings` is not, add one `open` minor entry per path (id `<report path>#legacy`); `Waves` stays as stored. Then the chart settles.
- Set `decideChart`'s recovery variable to `Recover`.
- `Recover` and `parentPhaseOf` (3.3) read records with their own predicates. They call no walker method that 6.4 deletes (`sizeCheck`, `planReview`, `batchesStep`, `tasks`, `finalStage`, `parentDone`, `leaf`, `checks`).
- `internal/graph/helpers_test.go`: `put` and `setItem` set `in.Run.Chart = nil` (S17.10, D29); `Findings` and `Waves` are untouched.
- Review fixes (added by replan): apply.go: in Apply's done branch for a final fix, mark a `#legacy` finding fixed when the fix's Inputs contain its report (Waves stays as stored). recover.go: a replan running while the plan review has not passed is left out of `Seen.ReplanSteps` and `plan` recovers to its review state (spec S17.8 exception, commit a2dc4ad), so the first pass fires edit-step-started and the interrupt archives the running review; Recover returns nil for a run with no records and no run-level state so begin falls through to Initial (enter main.planning logged, Entered set); recovered charts set `Chart.Entered` for the active states. runmain.go: an activity on main.planning.reviewing waits on each running replan step while the plan is in editing (no human/stuck while the replan runs).
Tests (`recover_test.go`): `TestRecoverStallFixtures` (each `../engine/testdata/stalls/*/state.json` with its plan gives the state the old `Decide` phase implies), `TestRecoverItemPhases`, `TestRecoverParentPhases`, `TestRecoverPlanRegion`, `TestRecoverStuck`, `TestRecoverFinalSubstates`, `TestRecoverLegacyMinors`, `TestRecoverStaleResultStillActs` (an item in `committing` with a stale review: the next `Decide` emits the review again, C7); `TestRecoverLegacyFixClosed` (a recovered `<report>#legacy` minor is `fixed` after `Apply` records a done final fix whose Inputs contain that report; `Waves` unchanged; F-1), `TestRecoverReplanDuringReview` (a replan running while the plan review has not passed: `plan` recovers to its review state, the replan is not in `Seen.ReplanSteps`, the first pass fires `edit-step-started` and archives the running plan review; F-2), `TestRecoverReplanWaits` (main.planning.reviewing with plan.editing emits a wait on each running replan step, and liveness does not enter stuck; F-3), `TestRecoverFreshRunNil` (no records and no run-level state: `Recover` returns nil, begin logs `enter main.planning` and sets `Chart.Entered`; F-4), `TestRecoverEntered` (a recovered chart has `Chart.Entered` set for each active main state, with no ledger line; F-5). New tests live in `recover_test.go`. Existing `TestDecide*`, `TestApply*`, `TestMainRegion*` and `TestLiveness*` stay green. Expected `Ready` ids (and phases) are literals in the test table, copied from the old `Decide` output when the leaf is written; no test calls `Decide` or `DecideLegacy` as the oracle (the differential fuzz of 5.7 is the live comparison).
Review Focus: a run with a running plan review; a final stage with a gate failure and a running wave; recovery is pure (no effect).

```spindle-task
id = "5.1"
files = ["internal/graph/recover.go", "internal/graph/recover_test.go", "internal/graph/helpers_test.go", "internal/graph/apply.go", "internal/graph/runmain.go"]
produces = ["graph.Recover"]
consumes = ["graph.RunChart"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestRecover|TestDecide|TestApply|TestMainRegion|TestLiveness" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-5.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestRecover|TestDecide|TestApply|TestMainRegion|TestLiveness" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 5.2: `Decide` becomes the chart (D27, D30, D34, N5)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/rules.go`: rename the old `Decide` to `DecideLegacy` (doc: kept for the differential fuzz, deleted in 6.4) and add `func Decide(in Input) Decision { return decideChart(in) }`. No other edit.
- `internal/engine/engine.go`: recovery (`graph.Recover`) runs right after `Load`, before job collection, when `Chart` is nil (S17.8); `runPass` drops `drift()`; `p.plan` (and so `Input.Plan`) is the adopted plan from the latest plan copy; when the copy is missing, the text among the live file, HEAD and `BaseCommit` whose hash is `PlanHash`; when none matches, the live file with `PlanFacts.AdoptedUnknown` (set by 7.2 in chart.go) (S17.8); `p.errs` (`Input.PlanErrors`) holds only problems of that adopted copy, and the live file's problems go to `PlanFacts.LiveErrs` (S17.8, D24). `func (p *pass) chartPass() error` builds the same `Input` as `next` (`facts()`), calls `graph.ChartPass`, runs `runEffects`, and saves (incrementing `Chart.Pass`).
- `internal/engine/record.go`: when `Chart` is nil, `done` runs `graph.Recover` before it writes the record; after it records the result, `done` calls `chartPass()`, so a replan's and a plan-review fix's adoption, archiving and ledger lines land within `done` as today (`TestReplanArchivesRecords` and `TestQuickReplanNeedsPlanAndSwitchesMode` read state right after `done`; the replan fires `edit-step-started`, the held `plan-edited` and `edit-step-done` in that one pass, S17.3); `done plan-review fixed` no longer calls `planReviewFixed`; `replanned` keeps its validation and today's early return for an unchanged plan (G56), but that early return writes no ledger line (the chart row writes the one `replan-kept` line, 4.1), and it leaves adoption, archiving and the `replanned task <id>` line (written by the adopt effect) to the `edit-step-done` rows; the "result dropped: the plan changed its task" check drops a result only when the task's files no longer cover `rec.Scope` (F48, D12).
- Round 2 (after 7.1-7.4, triage `/tmp/claude-1000/s/320547470578/scratchpad/triage-5.2.md`): `done` saves the record before its chart pass with a save that does not move `Pass`; on `errRenameCollision` it saves nothing more (every in-memory change of the pass, chart and records alike, is dropped), prints a warning and returns success, so the next `next` turns the collision into `human/stuck` (S17.8). `markRunning` drops `Seen.Done[id]` when a new record of `id` opens, replacing `endStamp` (one site for every writer). A new plan-review record starts at attempt 1 only when the plain brief and report paths are free; otherwise numbering continues (D33). Fix the stale engine.go comment "since the old Decide emits none". These changes can alter engine trajectories after 7.4 measured `engineSeeds`. If `TestEngineProperty` then fails with `no seed hit feature`, do not work around it: report done-with-concerns with the fewest seeds that hit drop, narrow and undeclared, because `internal/engine/fuzz_test.go` is 7.4's file. Your earlier edits are in the tree uncommitted; a copy is at `/tmp/claude-1000/s/320547470578/scratchpad/5.2.patch`.
- Delete `drift`, `planReviewFixed`, `archiveRunningPlanReview` and every helper only they used; keep `adoptPlan` (the adopt effect calls it).
- `internal/engine/d2_test.go` `TestReplanArchivesRunningPlanReview/running` (S17.10): first assert that an edit made during the replan emits no `plan-review` and logs no `plan-drift` before the replan's `done`; then set up the D2 case with a plan review that runs when the replan step starts; its late result is still `ErrResultDropped`; after the replan the review is a new record at attempt 1 and the archived record's files carry the `__e<episode>` names. The `finished` and `seed 41` subtests stay as they are.
- `internal/engine/pass_gaps_test.go` `TestPassGapsParentCheckCollectedWithBrokenPlan` (S17.10): for the broken live plan it expects the `plan:` note (`Decision.PlanNote`), and `human/plan-errors` only when no other step is ready; keep its parent-check collection, gap-57 scope and no-re-issue assertions.
- Every golden, stall test and `TestWorldTracksEngine` stays green (the World needs no change: it runs effects since 3.6 and its next `Decide` reaches the state `done`'s pass reaches). If an engine test outside these files breaks, the change is wrong unless S17.10 names it.
Tests: the existing suites of the test line: `TestStall*` (`TestStallPlanDrift` keeps `plan-review.md` paths and the `version 2` ledger text; `TestStallPlanReviewFixedBounded` reaches attempt 2 and stops after it), goldens, `TestWorldTracksEngine`, `TestReplan*`, `TestDrift*`, `TestPassGaps*`, `TestKnownFailingStillFail`, graph `TestDecide*`, `TestGraphProperty`.
Review Focus: adoption happens once per change; a replan that kept the plan archives nothing; a proposed plan with problems is never adopted; `check` leaves state.json byte-identical; `done`'s pass increments `Pass`.

```spindle-task
id = "5.2"
files = ["internal/graph/rules.go", "internal/engine/engine.go", "internal/engine/record.go", "internal/engine/d2_test.go", "internal/engine/pass_gaps_test.go"]
produces = ["graph.DecideLegacy", "engine.chartPass"]
consumes = ["graph.Recover", "engine.runEffects", "graph.ChartPass", "graph.PlanFacts.AdoptedUnknown", "engine.engineSeeds"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz/... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'
risk = ["cross-module-invariant", "concurrency"]
```

spindle run --step task-5.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/engine ./internal/fuzz/... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'

### Task 5.3: Crash-replay test; `fix_wave_ceiling` (roadmap §6.1, F40, D13)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- New `internal/engine/crash_test.go`, test only. For each of: a plan adoption, a `human/stuck` clear, an escalation question write, a final wave record, a new plan-review episode (finished record removed, every attempt's files renamed): run a pass with `Options.crashAfterEffects` set, then a normal pass; assert state.json, the ledger (no duplicated keyed line), the plan copies and the renamed files equal a run without the crash. Also `TestCrashReplayDonePass`: `done`'s chart pass increments `Pass`, so the next `next` pass's ledger lines are not skipped. Helper `crashPass(t, e, at)`.
- `internal/config/config.go`: `Thresholds.MaxFixWaves` keeps its Go name; its TOML key becomes `fix_wave_ceiling` (doc: ceiling on fix waves while every wave converges; a stalled wave escalates earlier, S17.11).
- `internal/config/load.go`: a `max_fix_waves` key in any layer is ignored with one warning naming `fix_wave_ceiling` (meaning changed; the value does not carry), as for `max_diff_lines`.
- `internal/config/defaults.toml`: `fix_wave_ceiling = 5` with that comment; `max_fix_waves` removed.
- `internal/config/config_test.go`: the defaults expectation becomes `MaxFixWaves: 5`; `TestFixWaveCeilingDefault`, `TestMaxFixWavesIgnoredWithWarning`.
Tests: `TestCrashReplayAdopt`, `TestCrashReplayStuckClear`, `TestCrashReplayQuestion`, `TestCrashReplayWave`, `TestCrashReplayEpisodeRename`, `TestCrashReplayDonePass`, `TestFixWaveCeilingDefault`, `TestMaxFixWavesIgnoredWithWarning`, `TestDefaultsLoad`.
Review Focus: ledger keys survive the crash (same `Pass`); a repo file with `max_fix_waves` loads; the defaults printer.

```spindle-task
id = "5.3"
files = ["internal/engine/crash_test.go", "internal/config/config.go", "internal/config/load.go", "internal/config/defaults.toml", "internal/config/config_test.go"]
produces = ["engine.crashPass"]
consumes = ["engine.chartPass", "config.Gate.Scoped"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/config -run "TestCrashReplay|TestFixWaveCeilingDefault|TestMaxFixWavesIgnored|TestDefaultsLoad"'
risk = ["cross-module-invariant"]
```

spindle run --step task-5.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/config -run "TestCrashReplay|TestFixWaveCeilingDefault|TestMaxFixWavesIgnored|TestDefaultsLoad"'

### Task 5.4: Dispatch facts in `check-shell` (F47, D20)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (`internal/shellcheck/command.go`):
- `RegisterAgentDecoder(harness string, d func(payload []byte) (step string, ok bool))` adds a harness adapter's agent-call decoder, as `RegisterCallDecoder` does for shell calls.
- `check-shell` tries the agent decoders first; for an agent call whose step names a running agent step of the bound run it writes `{"dispatched": "<RFC3339 time>", "harness": "<name>"}` to `Store.DispatchPath(step, attempt)` (temp file, then rename; an existing file is kept), and always allows the call. No lock, fails open.
Tests (`command_test.go`): `TestDispatchFactWritten`, `TestDispatchFactUnknownStepIgnored`, `TestDispatchFactNeverDenies`, `TestDispatchFactKeepsFirst`, `TestDispatchFactNoRun`.
Review Focus: a prompt whose first line is not a step id; a second dispatch of the same attempt keeps the first time; shell calls unchanged.

```spindle-task
id = "5.4"
files = ["internal/shellcheck/command.go", "internal/shellcheck/command_test.go"]
produces = ["shellcheck.RegisterAgentDecoder"]
consumes = ["state.Store.DispatchPath"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck -run "TestDispatchFact|TestCheckShell|TestCall"'
risk = ["security", "concurrency"]
```

spindle run --step task-5.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck -run "TestDispatchFact|TestCheckShell|TestCall"'

### Task 5.5: Claude Code `Agent` pre-tool decoder and hook (F47, D20)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/harness/claudecode/pretool.go`: `const Name = "claude-code"` if no such name exists yet (reuse an existing one), and `func AgentCall(payload []byte) (step string, ok bool)` decodes a `PreToolUse` payload with `tool_name` `Agent` and returns the first line of `tool_input.prompt`, trimmed; ok is false for any other tool or an empty first line.
- `internal/harness/harness.go` `Install`: `shellcheck.RegisterAgentDecoder(claudecode.Name, claudecode.AgentCall)` and `engine.RegisterDispatchHarness(claudecode.Name)` (both registrations live here, so `harness.go` has one owner).
- `hooks/hooks.json`: a `PreToolUse` entry with matcher `Agent` running `run-hook check-shell`, after the `Bash` entry.
- `hooks/hooks_test.go` `TestHooksJSON`: the expected list gains `{"Agent", "check-shell"}`.
Tests: `pretool_test.go` `TestAgentCall` (Agent payload, Bash payload, empty prompt, prompt with leading spaces); `TestHooksJSON`.
Review Focus: `ShellCall` still rejects an `Agent` payload; the matcher order.

```spindle-task
id = "5.5"
files = ["internal/harness/claudecode/pretool.go", "internal/harness/claudecode/pretool_test.go", "internal/harness/harness.go", "hooks/hooks.json", "hooks/hooks_test.go"]
produces = ["claudecode.AgentCall"]
consumes = ["shellcheck.RegisterAgentDecoder", "engine.RegisterDispatchHarness"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/... ./hooks -run "TestAgentCall|TestShellCall|TestHooksJSON|TestCheckShell|TestInstall"'
risk = []
```

spindle run --step task-5.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/harness/... ./hooks -run "TestAgentCall|TestShellCall|TestHooksJSON|TestCheckShell|TestInstall"'

### Task 5.6: Dispatch facts in the engine; check and next lines (F47, S8.7, S17.5, D20)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- New `internal/engine/dispatch.go`: `func (p *pass) readDispatch()` runs before `facts()`: a dispatch fact at `DispatchPath(id, attempt)` of a running agent record sets `rec.Dispatched` once. `func (p *pass) dispatchBlocks(d *graph.Decision) []string` keeps the `Undispatched` ids only when the active harness (`cfg.Harness`, as `NextFormat` uses) is registered and a fact of this run carries that harness's name, and drops an id whose block count (`<DispatchPath>.blocks`, the one file `check` writes) reached 2; it increments the count of each id it keeps (the only file `check` writes, and only for a step it blocks, so `TestCheckWritesNothing` stays green); a ledger note at the next locked pass names each step whose cap was reached. `spindle wait`'s read-only evaluation never calls it, so it never increments a counter. `cfg.Harness` is configuration: a session of another harness in this repo can be blocked at most twice per step (D20).
- `internal/engine/output.go`: `WriteCheck` prints after the ready ids one line per kept id, `dispatch <id>: issued, no agent started (spindle next <id> reprints it)`, and the check command exits 2 when that list is non-empty (S2.3 as amended). `WriteNext` prints `Decision.PlanNote` as its own line when set, and for a human step with `Actions` the line `actions: <a> <b> (set action in each question option)`. Output without these fields is byte-identical (goldens).
Tests (`dispatch_test.go`): `TestDispatchSetsRecord`, `TestUndispatchedBlocksCheck`, `TestUndispatchedNeedsHarnessFact` (no fact, or a fact of another harness: check unchanged), `TestUndispatchedCapTwo`, `TestUndispatchedSkipsResumedAndController`, `TestWriteNextPlanNote`, `TestHumanActionsLine`; goldens.
Review Focus: an archived step's fact file; attempt 2 with only an attempt-1 fact; check exit code with ready and undispatched both set.

```spindle-task
id = "5.6"
files = ["internal/engine/dispatch.go", "internal/engine/dispatch_test.go", "internal/engine/output.go"]
produces = ["engine.readDispatch"]
consumes = ["engine.crashPass", "graph.Decision.Undispatched", "claudecode.AgentCall", "shellcheck.RegisterAgentDecoder"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/graph ./internal/harness -run "TestDispatch|TestUndispatched|TestWriteCheck|TestWriteNext|TestHumanActionsLine|TestCheckWritesNothing|TestQuickRunGolden|TestPlanRunGolden" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine ./internal/graph'
risk = ["concurrency"]
```

spindle run --step task-5.6/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/graph ./internal/harness -run "TestDispatch|TestUndispatched|TestWriteCheck|TestWriteNext|TestHumanActionsLine|TestCheckWritesNothing|TestQuickRunGolden|TestPlanRunGolden" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine ./internal/graph'

### Task 5.7: Differential fuzz, old against new; the item phase follows the human answer (roadmap §6.2 stage 6, D5, S17.7)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17 (the `answered` row, D5 and S17.8 as ruled 2026-12-14). Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`. Your first attempt's `diff_test.go` passes; keep it. This is attempt 2 after the consult of 2026-12-14; the first attempt's report is `.spindle/runs/20261214-024710-statechart/reports/task-5.7__implement.md`. Read `.spindle/runs/20261214-024710-statechart/reports/task-5.7__consultant.md`.

Decisions:
- The S17.5 `stop` path is an intended divergence (S17.10): legacy blocks gates after a failed final review that a `stop` answer accepted; the chart runs them. Exclude it from the equivalence check and assert it separately.
- New `internal/fuzz/diff_test.go`: `legacyMachine` wraps `graph.DecideLegacy` and `graph.Apply`; the chart machine is `GraphMachine`. `TestDifferential` runs the committed seed corpus and 200 generated scripts at graph level on both and compares, per pass, the ready ids, the waiting lines and the violations. Accepted divergences are listed in the test with the S17 row that causes each: a stalled wave escalates earlier (F40), minors-only waves are granted past the old cap and the ceiling is 5, started items continue during a plan review (D23), `human/stuck` clears (G66), bookkeeping and grantable files-added adoptions skip review (F48, F50), an oversize new leaf is replanned during `executing` (I6), final waits for plan approval (I24), a gate-cause `human/fix-waves` answered with accept waves on the chart where legacy accepts (D17; the World derives the action from the step's actions, 6.2). Any other mismatch fails with the script and the first differing pass.
- `internal/fuzz/graph_fuzz_test.go` `TestGraphProperty` (permanent, D5): after each `Apply`, the stored `ItemState.Phase` of every item equals the phase `graph.Recover` stores for it on a copy of the run (a JSON round trip of `state.RunState` with `Chart` set to nil and every `ItemState.Phase` blanked, so an item `Recover` does not set cannot compare its stored phase with itself; the same plan and config); skip an item the copy holds no phase for, and log the checked and skipped counts. Do not compare with bare `PhaseOf`: the four cap-spent rows send a leaf to `consulting`, which `PhaseOf` cannot see (it has no config) and `Recover` maps (S17.8).
- Exempt an item until its own next `Apply` (the record's `Task`) when a `Decide` moved its stored phase (the S17.7 condition rows, `answered` included), or when a `chase/<step>` record of one of its steps is applied with status `stopped`: the engine archives the stopped step between passes and `step-lost` (a self-transition, invisible to a phase diff) fires at the next `Decide`. A chase that ends `answered` exempts nothing.
- `internal/graph/items.go`: add `EvAnswered = "answered"` and append it to `itemConditionEvents`; `itemFacts` gains `Answered bool`; add `guardAnswered` ("the human answered; the activity emits a fresh writer", reads `c.facts.Answered`); add the condition row `add(PhaseNeedsHuman, EvAnswered, guardAnswered, PhaseImplementing)` right after the `cap-again` row; every other phase ignores `EvAnswered` in `ItemChart.Ignored`.
- `internal/graph/itememit.go` `fireWriterConditions`: after the `step-lost` check, `if c.itemPhase(id) == PhaseNeedsHuman && mv.writer != "" { c.fireItemEvent(id, t, EvAnswered, itemFacts{Answered: true}) }`, with the `nextWriterMove` result already computed there. It returns a writer in `needs-human` only once `human/consultant-<id>` or `human/context-<id>` is answered after the cap hit. The emission is unchanged: `emitWriterPhase` handles `implementing` and `needs-human` alike.
- Keep the lifecycle row `needs-human` to `pending` on `human-answered`, `effHumanAnswered` and `stepPart`'s human branch unchanged (S17.7 moves the table unchanged). Do not set `Task` on human steps and do not make `stepPart` parse the id: the answer would then reset `Rounds`, `FailedAtTier` and `Tier` for the first time (a behaviour change that `TestDifferential` cannot see, since both machines share `graph.Apply`), and `Apply` takes its from-phase from the record's part, so an answer to a repeated question while `consulting` would store `pending` (seed 21).
- Regenerate `docs/diagrams/item-lifecycle.d2` with `spindle run --step task-5.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run TestItemLifecycleD2Golden -update'` (S17.10: the new item rows).
- `consumes` drops `engine.readDispatch`: the graph-level World models no dispatch facts.
Tests: `TestDifferential`, `TestStopPathDiverges`, `TestGraphProperty` (800 seeds; without the `answered` row it fails on seeds 54, 125, 230, 268 and 773). In `items_test.go`: `TestItemChartAnswered` (with the fact `needs-human` goes to `implementing`; without it, it stays; every other phase ignores the event) and `TestWriterActivityAnswered` (a consultant `needs-human` result, then `human/consultant-<id>` answered: one pass stores `implementing` and `Ready` is `task-<id>/implement` with the answer as input, literal ids; the same after `context-cap` and an answered `human/context-<id>`); `TestItemChartValid`, `TestItemLifecycleD2Golden`, the engine goldens and stall tests unchanged.
Review Focus: a divergence allowed too broadly (match the step id and the rule); an exemption wider than the two named; `Ready` and waiting lines identical with and without the `answered` row; the diagram diff adds one edge and changes none; runtime: `-run TestDifferential` under 60 s on this host.

```spindle-task
id = "5.7"
files = ["internal/fuzz/diff_test.go", "internal/fuzz/graph_fuzz_test.go", "internal/graph/items.go", "internal/graph/itememit.go", "internal/graph/items_test.go", "docs/diagrams/item-lifecycle.d2"]
produces = ["fuzz.legacyMachine", "graph.EvAnswered"]
consumes = ["graph.DecideLegacy", "graph.Recover", "graph.runCtx.liveWriter"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestItemChart|TestWriterActivity|TestItemLifecycleD2Golden|TestApply|TestRecover" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz -run "TestDifferential|TestStopPathDiverges|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestEngineProperty"'
risk = ["cross-module-invariant"]
```

spindle run --step task-5.7/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestItemChart|TestWriterActivity|TestItemLifecycleD2Golden|TestApply|TestRecover" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz -run "TestDifferential|TestStopPathDiverges|TestGraphProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestQuickRunGolden|TestPlanRunGolden|TestStall|TestEngineProperty"'

## Task 7: Fixes the switch exposed (task 5.2 triage)

The chart switch (5.2) exposed defects in reviewed leaves and tests that S17.10 now names. Leaves 7.1-7.4 run on the tree that carries 5.2's uncommitted switch; 5.2 finishes after them. Leaf 7.5 runs after 5.6, when 5.2 is committed, and owns `engine.go` from then on.

```spindle-task
id = "7"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestRunEffects|TestReplan|TestStall|TestW1b|TestStalePlanReview|TestEngineProperty|TestReEmittedFixWaveKeepsBaseTree"'
```

### Task 7.1: Final region: echoed findings, lost wave, oracle stop path (F40, S17.5)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17 (rulings commit 946b050). The tree carries task 5.2's uncommitted switch (`Decide` is the chart); never edit or revert its files (`internal/graph/rules.go`, `internal/engine/engine.go`, `internal/engine/record.go`, `internal/engine/d2_test.go`, `internal/engine/pass_gaps_test.go`). Read `/tmp/claude-1000/s/320547470578/scratchpad/triage-5.2.md` for the diagnosis; a prototype of some fixes is in `/tmp/claude-1000/s/320547470578/scratchpad/dbg/repo` (read only; reimplement, do not copy debug prints). Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/runfinal.go` `recordFindings` (around line 486): a wave input stays open when any final re-review reports its id (`slices.Contains(w.After, f.ID)`), not only the review being recorded (S17.5 "unless a re-review reports their id again"). Prototyped.
- `internal/graph/runfinal.go`: add the S17.5 lost-wave completion row `final.fixing -> final.reviewing`, guard `fngWaveLost`: no `final/fix-<FixWaves+1>` record runs and a final review is not current. Prototyped after line 427.
- `docs/diagrams/run-chart.d2`: regenerate with the golden's `-update` flag.
- `internal/fuzz/oracle/oracle.go` `finalBlockers`: a new helper `acceptedFail` accepts a current failed final review once a `human/fix-waves` `stop` answer (or `accept` with no action) ended after it and no critical or important finding is open; never accept a red gate (S17.10).
- `internal/graph/w1_test.go` `TestFixWaveCapIsMaxFixWaves`: set `in.Run.Chart = nil` after it sets `FixWaves` by hand (S17.10, D29); the expectation stays.
Tests: `TestFindingsNotFixedWhenOtherReviewEchoes` and `TestFinalRegionLostWaveReReviews` in runfinal_test.go; an oracle_test case for the stop path and one proving a red gate stays a blocker. `TestGraphProperty` (800 seeds) and `FuzzGraph` pass.
Review Focus: the lost-wave row never fires on entry or while a wave runs; the oracle relaxation admits nothing but the S17.5 stop path.

```spindle-task
id = "7.1"
files = ["internal/graph/runfinal.go", "internal/graph/runfinal_test.go", "docs/diagrams/run-chart.d2", "internal/fuzz/oracle/oracle.go", "internal/fuzz/oracle/oracle_test.go", "internal/graph/w1_test.go"]
produces = ["graph.fngWaveLost", "oracle.acceptedFail"]
consumes = ["graph.ChartPass"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestFinalRegion|TestFindings|TestConvergence|TestFixWave|TestRunChartD2" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz/... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/fuzz/...'
risk = ["cross-module-invariant"]
```

spindle run --step task-7.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestFinalRegion|TestFindings|TestConvergence|TestFixWave|TestRunChartD2" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz/... && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/fuzz/...'

### Task 7.2: Plan facts: D33 rename suffix, derive, unknown adopted text, effect fixture (D33, S17.8)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17 (rulings commit 946b050). The tree carries task 5.2's uncommitted switch (`Decide` is the chart); never edit or revert its files (`internal/graph/rules.go`, `internal/engine/engine.go`, `internal/engine/record.go`, `internal/engine/d2_test.go`, `internal/engine/pass_gaps_test.go`). Read `/tmp/claude-1000/s/320547470578/scratchpad/triage-5.2.md` for the diagnosis; a prototype of some fixes is in `/tmp/claude-1000/s/320547470578/scratchpad/dbg/repo` (read only; reimplement, do not copy debug prints). Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/effects.go`: `RunEffect` gains `Suffix` (the rename suffix, computed when the effect is emitted); `PlanFacts` gains `AdoptedUnknown`.
- `internal/graph/runplan.go`: `plaReviewingEntry` captures `__e<episode>` before `Episode++`; `plaInterrupt` captures `__e<ep>i<k>` after `Interruptions++`; `liveChange` gives `structural` when `AdoptedUnknown` is set and the live hash differs from `PlanHash` (S17.8).
- `internal/graph/events.go`: `plan-edited` fires as `structural` under `AdoptedUnknown`.
- `internal/engine/chart.go`: `effArchive` uses `e.Suffix` and no longer reads `Chart.Review`; `parsePlan` calls `derive(pl, p.cfg)` (F5, prototyped); `planFacts` sets `AdoptedUnknown` when `hashText` of the text `p.adoptedPlan()` returns (engine.go:195) differs from `PlanHash`; reuse that function and do not repeat its search, so engine.go needs no edit.
- `internal/engine/chart_test.go` (S17.10): `newEffFx` keeps the stored chart and its `Pass`; keys are relative to it; `keysOf` filters the test's own texts; `TestRunEffectsRenameEveryAttempt` and `TestRunEffectsRenameCollisionStuck` pass an explicit `Suffix`; add an assertion that episode 1's files end as `__e1` after a second episode starts.
Tests: runplan_test.go cases for the suffix captured before `Episode++` and for `AdoptedUnknown` giving `structural`; engine `TestRunEffects*`, `TestW1bQuickModeWithoutPlanZeroNotesOnly` (unchanged expectation), `TestStall*` pass. `TestReplanRecomputesStartTierOfKeptLeaf` also needs 7.3's dispatch gate, so Task 7's integration test runs it, not this leaf.
Review Focus: no effect reads chart fields at run time that an action changed in the same pass; outside a hold, an unknown adopted text fires `plan-edited` as `structural` and is adopted in the same pass, before any step is marked running (I26); only while `plan.reviewing` or `plan.editing` holds the edit, or the live text is invalid, is `Input.Plan` that live text.

```spindle-task
id = "7.2"
files = ["internal/graph/effects.go", "internal/graph/runplan.go", "internal/graph/events.go", "internal/graph/runplan_test.go", "internal/engine/chart.go", "internal/engine/chart_test.go"]
produces = ["graph.RunEffect.Suffix", "graph.PlanFacts.AdoptedUnknown"]
consumes = ["graph.ChartPass"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestPlanRegion|TestPlanfile|TestPlancommit|TestFactEvents" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestRunEffects|TestW1bQuickModeWithoutPlanZeroNotesOnly|TestStall" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine'
risk = ["cross-module-invariant"]
```

spindle run --step task-7.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestPlanRegion|TestPlanfile|TestPlancommit|TestFactEvents" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestRunEffects|TestW1bQuickModeWithoutPlanZeroNotesOnly|TestStall" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine'

### Task 7.3: D23 dispatch gate counts live writers; consultant-path test (D23, S17.7)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17 (rulings commit 946b050). The tree carries task 5.2's uncommitted switch (`Decide` is the chart); never edit or revert its files (`internal/graph/rules.go`, `internal/engine/engine.go`, `internal/engine/record.go`, `internal/engine/d2_test.go`, `internal/engine/pass_gaps_test.go`). Read `/tmp/claude-1000/s/320547470578/scratchpad/triage-5.2.md` for the diagnosis; a prototype of some fixes is in `/tmp/claude-1000/s/320547470578/scratchpad/dbg/repo` (read only; reimplement, do not copy debug prints). Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/itememit.go` (`writerActivity`, `dispatchFacts`, around lines 54 and 113-116): for the plan-review fact, a task is started only when it has a live (not archived) writer record: `PlanReviewing: c.active(statePlanReviewing) && !c.liveWriter(id)`. Keep the rest of the `hasWork` bypass (producers, holds, size). A pending leaf held this way gets the `waits for the plan review` wait line. Prototyped.
- `internal/graph/apply_test.go` (routed minor): `TestApplyFindingsHook` saves and restores the previous `recordFindingsHook` instead of setting it to nil.
- `internal/engine/engine_test.go` `TestReplanArchivesConsultantAndContextRecords` (S17.10): reach the second replan through the consultant's `replan` result, not by setting `Items.Replan` by hand.
Tests: `TestReplannedLeafWaitsForPlanReview` in itememit_test.go; the existing writer-activity and apply tests; engine `TestReplanArchivesConsultantAndContextRecords`.
Review Focus: a replanned leaf whose records are archived waits for the plan review; started leaves keep running (D23).

```spindle-task
id = "7.3"
files = ["internal/graph/itememit.go", "internal/graph/itememit_test.go", "internal/graph/apply_test.go", "internal/engine/engine_test.go"]
produces = ["graph.runCtx.liveWriter"]
consumes = ["graph.ChartPass"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestWriterActivity|TestDispatch|TestApply|TestReplannedLeaf" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplanArchivesConsultantAndContextRecords" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'
risk = ["cross-module-invariant"]
```

spindle run --step task-7.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph -run "TestWriterActivity|TestDispatch|TestApply|TestReplannedLeaf" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestReplanArchivesConsultantAndContextRecords" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph'

### Task 7.4: Engine tests the switch changes (S17.10)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17 (rulings commit 946b050). The tree carries task 5.2's uncommitted switch (`Decide` is the chart); never edit or revert its files (`internal/graph/rules.go`, `internal/engine/engine.go`, `internal/engine/record.go`, `internal/engine/d2_test.go`, `internal/engine/pass_gaps_test.go`). Read `/tmp/claude-1000/s/320547470578/scratchpad/triage-5.2.md` for the diagnosis; a prototype of some fixes is in `/tmp/claude-1000/s/320547470578/scratchpad/dbg/repo` (read only; reimplement, do not copy debug prints). Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/engine/record_minors_test.go` `TestStalePlanReviewClearedByNewReview`: set up the D2 case as d2_test's `running` subtest does (the review runs when the replan starts; an edit during the replan is held, S8.7); keep the `StalePlanReview` and stray-result assertions.
- `internal/engine/w1b_test.go` `TestW1bKeptFileLeavesKeptWhenAnotherLeafDeclaresIt` and `TestW1bClaimantAlreadyWrites`: finish the plan review the first edit starts before the second edit (S17.4 holds it).
- `internal/engine/fuzz_test.go`: re-measure `engineSeeds` last (the fewest seeds that hit drop, narrow and undeclared on the chart); record the measurement in the report.
Tests: the three named tests and `TestEngineProperty` pass. Change no other expectation.
Review Focus: each changed expectation is the one S17.10 names, nothing wider.

```spindle-task
id = "7.4"
files = ["internal/engine/record_minors_test.go", "internal/engine/w1b_test.go", "internal/engine/fuzz_test.go"]
produces = ["engine.engineSeeds"]
consumes = ["graph.fngWaveLost", "graph.RunEffect.Suffix", "graph.runCtx.liveWriter"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestStalePlanReviewClearedByNewReview|TestW1b|TestEngineProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'
risk = []
```

spindle run --step task-7.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestStalePlanReviewClearedByNewReview|TestW1b|TestEngineProperty" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'

### Task 7.5: Wire dispatch facts into the pass and `check` (F47, D20)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17, S2.3. Task 5.6 built `readDispatch` and `dispatchBlocks` but no leaf owned the call sites (`engine.go` belongs to 5.2, `command.go` had no owner). Read `.spindle/runs/20261214-024710-statechart/reports/task-5.6__implement.md` ("Wiring" lines 31-32). Goldens, stall expectations and stall fixtures do not change. Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/engine/engine.go` `runPass`: call `p.readDispatch()` right after the `p.rs.Finished` early return and before `p.recoverChart()` (the first `facts()` call); a locked pass persists it at the existing `p.save()`.
- `dispatchBlocks` never runs in `Check()`: `wait`, `reprint` and check-ask use `Check()` and must never count a block. Add an unexported `Options.dispatchBlock bool`; at the end of `runPass`, `if !mark && o.dispatchBlock { d.Undispatched = p.dispatchBlocks(&d) }`.
- `internal/engine/command.go`: `CheckCommand` sets `dispatchBlock` and passes `d.Undispatched` to `WriteCheck`; `decide` exits 2 when `exitReady && (len(d.Ready) > 0 || len(d.Undispatched) > 0)`. Update `decide`'s doc comment and `CheckCommand`'s `Summary`, which says `(writes nothing)`: `check` now writes the `.blocks` counter of a step it blocks (S17.8).
Tests (`internal/engine/dispatch_wire_test.go`, new): `TestDispatchWireCheckExits2` (an issued step with no dispatch fact under a registered harness makes `check` exit 2 and print the dispatch line between the ids and `run spindle next`), `TestDispatchWireWaitNeverCounts` (`wait`'s and `Check()`'s evaluation never write a `.blocks` file), `TestDispatchWirePassReadsFact` (a dispatch fact sets `Dispatched` in the next locked pass). `TestCheckWritesNothing` and the goldens stay green.
Review Focus: no read-only command increments a block counter; exit 2 only from `check`.

```spindle-task
id = "7.5"
files = ["internal/engine/engine.go", "internal/engine/command.go", "internal/engine/dispatch_wire_test.go"]
produces = ["engine.Options.dispatchBlock"]
consumes = ["engine.readDispatch"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDispatch|TestUndispatched|TestWriteCheck|TestCheckWritesNothing|TestCheckNoRun|TestCheckAsk|TestWait|TestReprint|TestStall|TestQuickRunGolden|TestPlanRunGolden" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'
risk = ["cross-module-invariant", "concurrency"]
```

spindle run --step task-7.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDispatch|TestUndispatched|TestWriteCheck|TestCheckWritesNothing|TestCheckNoRun|TestCheckAsk|TestWait|TestReprint|TestStall|TestQuickRunGolden|TestPlanRunGolden" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'

## Task 6: Done path, differential fuzz, cleanup

```spindle-task
id = "6"
integration_test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/fuzz/... ./internal/graph ./internal/review ./skills && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'
```

### Task 6.1: Post-gate review package; phase summary (F44, G62, D19)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/review/package.go`: `PackageOptions.FirstParent bool`: the package covers only the first-parent commits of `Base..Head`; each non-merge commit contributes its own diff and each merge commit its `git show --remerge-diff` (the conflict resolution only); the changed-file list is their union. Unset: today's tree diff.
- New `internal/engine/brief.go`: `func briefBase(a graph.Action, rs *state.RunState) (base string, firstParent bool)` returns `a.Base, true` when `a.Base` is set, else `rs.BaseCommit, false`. `func phaseSummary(evs []state.LedgerEvent, end time.Time) []string` turns `KindPhase` entry and exit events into one line per `main` phase, `<phase>: <duration>` (minutes, run order), plus `elapsed: <total>`.
Tests: `package_test.go` `TestPackageFirstParentSkipsTrunk` (a merge of a trunk commit shows only the conflict resolution), `TestPackageFirstParentLinear`; `brief_test.go` `TestBriefBaseDefault`, `TestBriefBaseAfterGates`, `TestPhaseSummary`, `TestPhaseSummaryOpenPhase`.
Review Focus: git versions without `--remerge-diff` (it needs git 2.36: fail with a clear error naming the version); a run with no phase events gives no lines.

```spindle-task
id = "6.1"
files = ["internal/review/package.go", "internal/review/package_test.go", "internal/engine/brief.go", "internal/engine/brief_test.go"]
produces = ["engine.briefBase", "engine.phaseSummary"]
consumes = ["graph.Action.Base", "state.KindPhase", "engine.readDispatch"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/review -run "TestBriefBase|TestPhaseSummary|TestPackage|TestBuildPackage|TestReviewPackage"'
risk = ["platform-specific"]
```

spindle run --step task-6.1/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine ./internal/review -run "TestBriefBase|TestPhaseSummary|TestPackage|TestBuildPackage|TestReviewPackage"'

### Task 6.2: `done` refusals and answers (F39, F42, F45, F53, G66)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (`internal/engine/record.go`):
- `done plan-review fixed` is refused, before anything is written, when no proposed plan differs from the adopted plan and the live plan hash is unchanged since the review started: `plan review reported fixed but the plan did not change: write <proposed path>, then run done again` (F45). A proposed plan that fails `plan check` is refused with every problem.
- Reports parse with `report.ParseFileFor(path, rec.Role, rec.Statuses)` (F53).
- Human answers: `func answerAction(rec *state.StepRecord, q *ask.Question, choice int, accept bool) (string, error)` returns the chosen option's action for a step with `Actions`; `accept = true` with no action gives `stop`; neither is refused when `rec.Actions` is non-empty (`answer needs an option with an action: <list>`). `done` stores it in `rec.Action` and sets `rec.Accept` for `stop`. Only a question recorded during the step's current attempt counts (F39). A step with no question and no actions accepts an answer with only `note` (G66).
- `internal/engine/multiwave_test.go` `TestRetriedBlockedWaveCommitsAgain`: the question's options get `action = "wave"` (first) and `action = "abandon"` (a red gate is among the causes, D17); the flow is unchanged.
- `internal/engine/fuzz_backend_test.go` `Ask`: for a step with `Actions`, write a question whose options carry them in order; `Finish` chooses the `stop` option when the outcome accepts and the step offers `stop`, else `choice = 1`.
- `recordDispatch` also copies `Step.Actions` into `rec.Actions`, so a human step's record carries the actions it accepts.
- `done finish merged` is refused while `RunState.Findings` has an `open` minor, naming each id and report; `abandoned` is always accepted (F42, I10).
- `writeBrief`: the plan-review brief names the proposed-plan path (`Store.ProposedPlanPath`; create its directory); re-review briefs list open finding ids; a review package uses `briefBase` (6.1) for its base and first-parent mode; `writeSummary` appends `phaseSummary`.
Tests (new `done_chart_test.go`): `TestDoneChartFixedWithoutChangeRefused`, `TestDoneChartFixedProposedAdopted`, `TestDoneChartOldAttemptQuestionIgnored`, `TestDoneChartStopAction`, `TestDoneChartAcceptMeansStop`, `TestDoneChartNoActionRefused`, `TestDoneChartNoteOnlyAnswer`, `TestDoneChartMergedRefusesOpenMinors`, `TestDoneChartAbandonedAllowed`, `TestDoneChartSkeletonError`, `TestDoneChartRecordCarriesActions`; plus `TestStallPlanReviewFixedBounded`.
Review Focus: a refusal writes nothing (state, ledger); accepted minors do not block merged; the brief of a new episode names a new proposed path.

- Review round 1 (plan defects F-1, F-2, files granted by replan): `internal/metrics/summary.go`: `RunSummary` gains `Phases []string` (`json:"phases,omitempty"`), the lines of `phaseSummary` (spec S17.8: the run summary prints the time spent per phase; D26); `writeSummary` fills it in place of the `phases:` ledger note. `internal/fuzz/world.go`: the World's dispatch copies `Step.Actions` into the record, as `recordDispatch` does; its answer sets `rec.Action` by the backend's rule (`stop` when the outcome accepts and the step offers `stop`, else the first action) and `rec.Accept = rec.Action == stop`; a step with no actions keeps `rec.Accept = o.Accept`. So a gate-cause escalation (wave, abandon) answered with accept waves in both the World and the engine, and the stop path stays reachable (`TestStopPathDiverges`, 5.7). Tests: `TestDoneChartSummaryPhases` (the summary file carries the phase lines); the `internal/fuzz` World, run, graph-property and stop-path tests.

```spindle-task
id = "6.2"
files = ["internal/engine/record.go", "internal/engine/done_chart_test.go", "internal/engine/multiwave_test.go", "internal/engine/fuzz_backend_test.go", "internal/fuzz/world.go", "internal/metrics/summary.go"]
produces = ["engine.answerAction"]
consumes = ["engine.runEffects", "engine.readDispatch", "engine.briefBase", "engine.phaseSummary", "ask.Option.Action", "report.Skeleton"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneChart|TestStallPlanReviewFixedBounded|TestDone|TestQuickRunGolden|TestPlanRunGolden|TestRetriedBlockedWaveCommitsAgain|TestSecondFinalCommit|TestEngineProperty|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz -run "TestWorld|TestRun|TestGraphProperty|TestStopPathDiverges"'
risk = ["cross-module-invariant"]
```

spindle run --step task-6.2/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestDoneChart|TestStallPlanReviewFixedBounded|TestDone|TestQuickRunGolden|TestPlanRunGolden|TestRetriedBlockedWaveCommitsAgain|TestSecondFinalCommit|TestEngineProperty|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/fuzz -run "TestWorld|TestRun|TestGraphProperty|TestStopPathDiverges"'

### Task 6.3: `ask` lint, `--file`, check-ask during finish (F39, check-ask-finish)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/engine/ask.go`: `ask --step <id>` refuses a question for a step with `Actions` unless every option has an action from that list and each action appears once (`option <n> needs action = one of wave, stop`). `ask` accepts `--file <question>` as well as the positional file. `CheckAsk` treats a running `finish` step as in flight.
- `internal/engine/testdata/known-failing.txt`: delete the `check-ask-finish` line (it stops reproducing).
Tests (new `ask_chart_test.go`): `TestAskActionsLint`, `TestAskActionsDuplicate`, `TestAskFileFlag`, `TestCheckAskFinishRunning`; plus `TestKnownFailingStillFail`, `TestRetriedBlockedWaveCommitsAgain`, `TestEngineProperty`, `TestWorldTracksEngine`.
Review Focus: a step without actions keeps today's ask rules; the positional and flag forms together; check-ask still allows when only human steps wait.

- Attempt 2 (file granted): `internal/engine/knownfail_test.go` drops the pinned `check-ask-finish` scenario (lines 129-134) together with its `known-failing.txt` line, since the defect is fixed.

```spindle-task
id = "6.3"
files = ["internal/engine/ask.go", "internal/engine/ask_chart_test.go", "internal/engine/testdata/known-failing.txt", "internal/engine/knownfail_test.go"]
produces = ["engine.actionLint"]
consumes = ["engine.answerAction"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestAsk|TestCheckAsk|TestKnownFailing|TestRetriedBlockedWaveCommitsAgain|TestSecondFinalCommit|TestEngineProperty|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'
risk = ["cross-module-invariant"]
```

spindle run --step task-6.3/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine -run "TestAsk|TestCheckAsk|TestKnownFailing|TestRetriedBlockedWaveCommitsAgain|TestSecondFinalCommit|TestEngineProperty|TestWorldTracksEngine" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/engine'

### Task 6.4: Delete the old rules (roadmap §6.2 stage 6)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions:
- `internal/graph/rules.go`: delete `DecideLegacy`, `walker.main`, `sizeCheck`, `planReview`, `batchesStep`, `tasks`, `scheduleLeaves`, `leaf`, `consultantResult`, `checks`, `fixRound`, `capHit`, `consultant`, `finalStage`, `wave`, `parentDone`, and then every helper that no kept code calls. Kept code is `progress()` and its helpers (`planReviewPassed` and `parentCheckPassed` stay), the chart activities, `Recover` and `parentPhaseOf`. The file may shrink to helpers only; do not move kept code.
- `internal/graph/apply.go`: drop what only the deleted rules used. `PhaseOf` and `phaseAfter` stay for `Recover`.
- `internal/fuzz/diff_test.go`: delete (its legacy side is gone).
- `internal/graph/apply.go`: the lifecycle row `needs-human` to `pending` on `human-answered`, `effHumanAnswered` and `stepPart`'s human-consultant and human-context branch never fire, because human task steps carry no `Task`. Keep them (S17.7 pins the table, and `PhaseOf` keeps `partPhase` for recovery); say so in the comment above the row. This is the one kept dead path; the S17.7 `answered` row (5.7) moves the item.
- Behaviour unchanged: every test of the test line passes as at 5.7.
Tests: the test line (graph, fuzz, engine suites, goldens, stall, World).
Review Focus: no dead code left (`go vet` and the linter clean); recovery still compiles its chain; nothing exported is removed that another package uses.

- Attempt 2 (file granted): `internal/graph/schedule_test.go` `walkLines` stops calling `walker.main()` and reads `c.ready` and `c.waiting` after `c := writerCtx(in); c.schedule()` (attempt 1's scratch patch); delete `internal/fuzz/diff_test.go` as planned.

```spindle-task
id = "6.4"
files = ["internal/graph/rules.go", "internal/graph/apply.go", "internal/fuzz/diff_test.go", "internal/graph/schedule_test.go"]
produces = []
consumes = ["fuzz.legacyMachine", "engine.actionLint", "graph.Recover"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... ./internal/engine -run "TestDecide|TestRecover|TestWorldTracksEngine|TestGraphProperty|TestQuickRunGolden|TestPlanRunGolden|TestStall" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'
risk = ["cross-module-invariant"]
```

spindle run --step task-6.4/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph ./internal/fuzz/... ./internal/engine -run "TestDecide|TestRecover|TestWorldTracksEngine|TestGraphProperty|TestQuickRunGolden|TestPlanRunGolden|TestStall" && PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go run github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0 ./internal/graph ./internal/engine ./internal/fuzz/...'

### Task 6.5: Skill text (F39, F45, F47, F51)

Constraints: spec `docs/specs/2026-12-15-dogfood-designs.md` S17. Goldens, stall expectations and stall fixtures do not change (only S17.10 changes are allowed). Keep your Go package compiling; add no rule to `internal/graph/rules.go`. Start long commands only with the run line at the end and wait with `spindle wait`.

Decisions (text only):
- `skills/spindle/SKILL.md` (the loop): a plan reviewer's fix arrives as a proposed plan, never apply it by hand; `human/fix-waves` options need an `action` from the step's `actions:` line (`wave` with `stop` or `abandon`); when `check` says `dispatch <id>`, dispatch it from `spindle next <id>`; the `plan:` line means an edit was not adopted.
- `skills/writing-plans/SKILL.md`: leaves that share a Go package keep it compiling at every commit; a rename needs an alias in the producer or an order edge (F51).
Tests: `go test ./skills`.
Review Focus: no numbers or limits restated; wording matches the templates of 1.7.

```spindle-task
id = "6.5"
files = ["skills/spindle/SKILL.md", "skills/writing-plans/SKILL.md"]
produces = []
consumes = ["graph.finishRegion"]
test = 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills'
risk = []
```

spindle run --step task-6.5/implement -- sh -c 'PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./skills'
