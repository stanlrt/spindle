# Churn hotfix

**Spec:** `docs/spindle/2026-12-14-fix-churn-hotfix/spec.md` (R1-R14)
**Goal:** Cut wasted agent tokens and controller wake-ups: parent checks and fix rounds stop reacting to other writers and stale trees, stale jobs and status need no controller step, prose plan edits and final re-reviews stop costing full reviews, and every fixer gets a run line.

```spindle-run
type = "fix"
slug = "churn-hotfix"
```

Rules for every leaf:
- Base: main at `3483a45` or later. The run uses `max_writers = 1`, so leaves run one at a time, in plan order. Leaves under different parents share `internal/engine/engine.go`, `internal/engine/record.go`, `internal/engine/stall_test.go` and `internal/graph/rules.go`; each leaf edits only the functions its decisions name.
- Every graph behaviour change is a chart row, an activity, an effect or a helper they call, in the existing chart files; `internal/graph/rules.go` gains no rule. R5 is an engine pass step (`internal/engine/engine.go`) that runs only in the locked pass (`p.mark`), never in `Check` or `spindle wait`, which must stay read-only. R2 lives in `collect`, which runs in every pass (`engine.go:1010`); it is not gated on `p.mark`, so `spindle check` sees the same re-check `next` issues. Without `p.mark`, `save` (`engine.go:278`) and `ledger` (`engine.go:310`) write nothing, so `Check` stays read-only.
- A leaf that changes a switch over an enum runs the exhaustive linter; the scoped gate does this for the leaf's directories.
- Each leaf lists the existing tests that assert on the output it changes. Update those assertions to the new behaviour; never delete a case to make it pass, and never leave a negative assertion that the change makes vacuous. Update the engine goldens (`internal/engine/testdata/golden`) and stall expectation files (`internal/engine/testdata/stalls`) only where the leaf's own requirement changes their text, and say which in the report.
- Start long commands only with the leaf's `spindle run` line and wait with `spindle wait`.

| Symbol | Producer |
|---|---|
| (none shared) | |

## Task 1: Graph and engine: checks, fixes, writer slots, alerts

```spindle-task
id = "1"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/engine/ ./internal/status/ ./internal/fuzz/..."
```

### Task 1.1: Parent checks wait for writers; resumed fix prints the writer's model (R1, R3)

Decisions:
- R1: `emitParentCheck` (`internal/graph/itemcheck.go:254`) issues no parent check while a running writer record (`state.StepRunning`, role implementer or fixer, `IsWriter` in `internal/graph/admitw.go:12`) has a file in the parent's scope (`c.leafFiles(p)`). A writer's files are its record's `Scope`, else the plan files of its task. Instead it adds one wait line in the shape `emitParentFix` already uses (`itemcheck.go:278-280`): `parent-<id>: check waits for <writer step> (shared file <path>)`. Do not reuse `c.held`/`sharedFile` as is: `runningFiles` (`rules.go:884`) also holds tasks whose writer has ended, which R1 must not hold. The check is issued on the first pass after that writer ends. A passed parent check is not re-opened by a scope change made while it was held; it is re-checked once, after the writer ends.
- R3: when `fixMove` (`internal/graph/itememit.go:379`) sets `resume`, the emitted step's `Model` (set by `modelFor` from the fixer rung in `writerStep`, `rules.go:606`) is replaced by the recorded `Model` of the leaf's writer record whose `AgentID` equals `it.LastWriter`. `ItemState.LastWriter` holds an agent id, not a step id (`effRecordWriter`, `internal/graph/apply.go`). Make the change at the emit site (`itememit.go:265`), not in `writerStep`. When no such record exists, keep the rung model.
- A change to a parent row or guard in `parents.go` changes the golden `docs/diagrams/parent-lifecycle.d2` (`parents_test.go:370`); regenerate it with `go test ./internal/graph/ -update`.
- Tests that assert on the changed output: none pin a parent check issued during a running writer (`internal/graph/itemcheck_test.go:310-314` and `parents_test.go:298` already expect a wait), or the model of a resumed fix; add the cases below.
Review Focus: a writer that ends while a parent check is held; a writer with no file in the parent's scope (the check is not held); a held check prints its wait line; a resumed fix whose writer model differs from the fixer rung; a resumed fix with no matching writer record (rung model).

```spindle-task
id = "1.1"
files = ["internal/graph/itemcheck.go", "internal/graph/itememit.go", "internal/graph/parents.go", "internal/graph/churn_check_test.go", "internal/graph/parents_test.go", "internal/graph/itememit_test.go", "docs/diagrams/parent-lifecycle.d2"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/"
risk = ["concurrency", "cross-module-invariant"]
```

### Task 1.2: Stale failures re-check without a fix round; undispatched writers stop holding a slot (R2, R4)

Decisions:
- R2: the fix round is charged when the result is recorded, not when the fix is emitted: `collect` (`internal/engine/engine.go:606`) calls `finishRecord`, whose `graph.Apply` runs `effCheckFail` (`Rounds++`, `internal/graph/apply.go:160,289-290`) and whose `graph.ApplyParent` moves the parent to fixing. `failedResult` already ignores a stale result (`current`, `rules.go:118`), and a parent in fixing already returns to checking on check-stale (`parents.go:195`). So the stale test belongs in `collect`, not in `failedResult` or `emitParentFix`.
- R2: in `collect`, for a failed result (`ExitCode != 0`) of a `task-*/code-check` or `parent-*/check`, compute `stamp.Stale` for the job's tree (`res.Tree`) and the step's scope against the current snapshot, as `facts` does for done records (`engine.go:798-808`). When stale, store the record archived (`p.archive`, as `record.go:398-401` does for a dropped result), so `collectedIdx` (`engine.go:581`) counts the job and neither `Apply` nor `ApplyParent` runs: no fix step, `Rounds` and `Tier` unchanged. Add a note naming the step and "stale failure, re-check". The existing rules re-issue the check, because the step has no live record. A passed result and a current failed result are recorded as today.
- R2: the fuzz model mirrors `collect`: `World.collect` (`internal/fuzz/world.go:506-536`) applies every failed result today. Give it the same stale rule, with its own staleness (`w.stale()`).
- R4: no undispatched age threshold exists today: `undispatched` (`internal/graph/run.go:415`) has no clock, and the dispatch block cap (`internal/engine/dispatch.go`) counts turn ends. Add one constant in `internal/graph/admitw.go`: `undispatchedHold = 5 * time.Minute`.
- R4: `HoldWriters` (`internal/graph/admitw.go:21`) gains a `now time.Time` parameter. A running writer record counts when it is dispatched (`StepRecord.Dispatched` set), or resumed (`Resume` set; resumed steps get no dispatch fact), or issued (`Started`) less than `undispatchedHold` before `now`. Apply the age rule only when some record of the run has `Dispatched` set, the same gate `undispatched` uses (`run.go:416`); a harness that writes no dispatch facts keeps today's count. Update every caller in this leaf, so each package compiles: `internal/engine/engine.go:1087` (`p.now`), `internal/fuzz/world.go:389` (`w.now`), and the six calls in `internal/graph/admitw_test.go`. The HELD line keeps its text format.
- Tests that assert on the changed output: the six `HoldWriters` calls in `admitw_test.go`. No test writes an in-scope file while a check job runs and then expects a fix (`internal/fuzz/world_test.go:54-80` has no concurrent write); add the cases below.
Review Focus: a failed check whose tree is current (fix opens as before); a stale failed leaf code check (re-check, `Rounds` unchanged); a stale failed parent check (re-check, no parent fix, no climb); the stale job is collected once, not on every pass; a dispatched writer (counts); an undispatched writer inside the hold (counts); one past it (does not count); a resumed writer (counts); a run with no dispatch fact (every running writer counts); two writers issued in the same pass with `max_writers = 1` (only one is issued).

```spindle-task
id = "1.2"
files = ["internal/engine/engine.go", "internal/engine/churn_stale_test.go", "internal/fuzz/world.go", "internal/graph/admitw.go", "internal/graph/admitw_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/engine/ ./internal/fuzz/..."
risk = ["concurrency", "cross-module-invariant"]
```

### Task 1.3: The status line does not alarm for controller work (R9)

Decisions:
- The needs-you alert comes from two places: `alertKind` (`internal/graph/rules.go:331`) returns needs-you for every human step, and `humanAlert` (`internal/status/status.go:214`) does the same for status writes without a decision. Both return no alert for `human/fix-waves` and `human/parent-*`. In `internal/status` rendering these steps show as controller work, in the same style as other controller steps. Other human steps keep the alert. `internal/statusline` holds no human-step logic and needs no change.
- Tests that assert on the changed output: the needs-you cases in `internal/status/status_test.go` use `human/approve` and `human/a|b`, which keep the alert; the alert cases in `internal/graph/control_test.go`, `idle_test.go` and `w1_test.go` use no `human/fix-waves` or `human/parent-*` step.
Review Focus: a `human/context-*` step (still "needs you"); `human/fix-waves` and `human/parent-1` (controller work, no alert); a lower alert (late, queued) still shows while `human/fix-waves` runs.

```spindle-task
id = "1.3"
files = ["internal/graph/rules.go", "internal/graph/alert_test.go", "internal/status/status.go", "internal/status/render.go", "internal/status/status_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/status/ ./internal/statusline/"
risk = []
```

## Task 2: Engine output: stale jobs, status, check, wait, run lines

```spindle-task
id = "2"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/graph/ ./internal/status/ ./internal/metrics/ ./internal/fuzz/..."
```

### Task 2.1: Engine stops stale jobs; status reads live jobs; metrics dispatch time (R5, R6, R14)

Decisions:
- R5: the graph no longer emits `JobStopStep` control actions for stale jobs: remove the stale case of `walker.control` (`internal/graph/rules.go:463-465`). That is the one rule edit this leaf makes. In the locked pass only (`p.mark`, after `collect`, before the `Decide` loop at `engine.go:1018`), the engine stops each alive, non-queued, stale job with `jobs.Stop` (the call `spindle done job-<id>/stop` makes at `record.go:460`) and adds a note in the shape `finishRun` uses (`record.go:930`): `stopped job <id>: stale: files in the job's scope changed since its tree <short tree>`. A stop that fails gets a note with the error. Compute staleness as `facts` does (`engine.go:843-855`); the `Decide` that follows sees the job as stopped. A stopped job is neither a result nor an infrastructure exit (`jobResult`, `engine.go:570`), so the existing rules re-issue its step.
- R6: `writeStatus` (`internal/engine/status.go:56`) builds the live job set itself (`jobs.List` and `p.liveSteps`, as `engine.go:1093` does) when its caller passes none, so writes from `done` and `ask` count steps with live jobs as running.
- R14: `metrics.Entry` (`internal/metrics/metrics.go:32`) gains `Dispatched time.Time` with the tag `json:"dispatched,omitzero"` (as `internal/model/model.go:183` does); `pass.metric` (`internal/engine/engine.go:692`) fills it from `StepRecord.Dispatched`. `duration_s` keeps its meaning.
- Tests that assert on the changed output, to update: `internal/graph/control_test.go` cases "stale alive job is stopped" and "control steps join ready work" (lines 29-39, 122-125); `TestStaleStopReason` (`internal/graph/joblines_test.go:83-93`, move the reason check to the engine note); `internal/graph/graph_test.go:841-848` ("a question never holds human or control steps": use a chase control step) and `:696-699` ("control steps do not move the phase": its stale job emits no control step after R5; use a deadline-missed job, which emits a chase); `internal/engine/pass_gaps_test.go:68` and `:113` (their "no job-<id>/stop" checks become vacuous: assert instead that the queued job is still alive and no stop note was written).
Review Focus: a stale queued job (not stopped); a stale running job (stopped once, step re-issued); a stale job whose stop fails (note names the error, no control step); `spindle check` with a stale job (stops nothing); a `done` write while a command job runs (status shows it running); a metrics entry for a step that was never dispatched (no `dispatched` key).

```spindle-task
id = "2.1"
files = ["internal/engine/engine.go", "internal/engine/status.go", "internal/graph/rules.go", "internal/metrics/metrics.go", "internal/metrics/metrics_test.go", "internal/engine/churn_engine_test.go", "internal/graph/control_test.go", "internal/graph/joblines_test.go", "internal/graph/graph_test.go", "internal/engine/pass_gaps_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/graph/ ./internal/metrics/"
risk = ["process-control", "cross-module-invariant"]
```

### Task 2.2: `spindle wait` wakes only on new work (R8)

Decisions:
- `wakeWait`/`runView` (`internal/engine/jobcmd.go:87,165`) wake when a step id enters the ready set or the human set that was not in it at the start of the wait, when a job of the run that was alive at the start of the wait is no longer alive (the spec's "a waited job ends"), when the run finishes or the current run changes, or on timeout. Ledger length and ids that leave a set no longer wake it. `spindle wait <job>` is unchanged. The view becomes sets compared by membership, not one string.
- Tests that assert on the changed output: `TestWaitWakesOnReadyChange`, `TestWaitWakesOnJobEnd` and `TestWaitIgnoresUnrelatedJobStart` (`internal/engine/jobcmd_test.go:77,340,367`) must still pass unchanged; `internal/engine/dispatch_wire_test.go:82` calls `runView` and must still compile. Add a case where only the ledger grows (no wake).
Review Focus: a wait that starts while a step is already ready (does not wake at once for it); a step that leaves and re-enters the ready set; a job alive at the start that ends (wakes); ledger growth alone (no wake); run finish during a wait.

```spindle-task
id = "2.2"
files = ["internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/"
risk = []
```

### Task 2.3: `spindle check` lists only issued steps (R7)

Decisions:
- `WriteCheck` (`internal/engine/output.go:251`) prints only ready steps that are issued (a running record in the run state) and the `dispatch <id>: issued, no agent started` lines. When ready steps exist that `next` has not issued, it prints one line: `run spindle next`. It never prints an unissued step id. `WriteCheck` gets the issued ids from its caller (`CheckCommand`, `internal/engine/command.go:157`); the JSON output and exit codes stay as they are.
- Tests that assert on the changed output, to update: `TestWriteCheck` (`internal/engine/output_next_test.go:220`), `internal/engine/dispatch_test.go:182` and `TestWriteCheckDispatchLines` (`:310-330`), and the check output in `internal/engine/stall_test.go:220` (`task-1/code-check` is ready but not issued there, so the expected text becomes `run spindle next\n`).
Review Focus: check with only unissued ready steps (one line); issued and unissued together; undispatched lines kept; exit codes unchanged.

```spindle-task
id = "2.3"
files = ["internal/engine/output.go", "internal/engine/command.go", "internal/engine/output_next_test.go", "internal/engine/dispatch_test.go", "internal/engine/stall_test.go", "internal/engine/bind_engine_test.go", "internal/engine/engine_test.go", "internal/engine/dispatch_wire_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/"
risk = []
```

### Task 2.4: Run lines in every fixer brief (R12)

Decisions:
- `writeBrief` (`internal/engine/record.go:176`) adds the `## Run` section, built with `graph.RunLine` and the configured shell (`p.cfg.Commands.ShellArgv(runtime.GOOS)`), as the leaf line at `record.go:235-238` does; never a hand-built `sh -c`. Every line uses the fix step's id as `--step`. Leaf briefs keep today's line.
- A parent fix brief gets one line for the command the parent check runs: `graph.ParentCheckCmd(cfg, parent, rec.Scope)` (`internal/graph/gatecmd.go:25`; the integration test plus scoped gates), not the bare `integration_test`. A parent with no integration test gets no line.
- A `final/fix-N` brief gets one line per gate that applies to the branch, in `walker.gates` order (`rules.go:698`): export a small helper in `internal/graph/gatecmd.go` over `classGates` and the branch classes (computed as `facts` does, `engine.go:818-822`).
Review Focus: a parent with no integration test (no run line); a parent whose files have a scoped gate (the line holds it); a run with two gates (two lines); a leaf fix brief (unchanged).

```spindle-task
id = "2.4"
files = ["internal/engine/record.go", "internal/graph/gatecmd.go", "internal/engine/brief_run_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/graph/"
risk = []
```

## Task 3: Reviews

```spindle-task
id = "3"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/config/ ./internal/graph/ ./internal/engine/ ./internal/fuzz/... ./templates/ ./skills/"
```

### Task 3.1: Prose plan edits adopt without review; scoped plan review; `[review] plan` setting (R10)

Decisions:
- `plan.Classify` (`internal/plan/diff.go:43`) returns a new kind `ChangeProse` (`"prose"`) when the only differences are in task body text outside `spindle-task` blocks and outside `##`/`###` heading lines, and outside the preamble (`**Spec:**`, `**Goal:**`, the `spindle-run` block and the symbol table). Any other difference keeps today's kind. Prose together with bookkeeping is `bookkeeping`; prose with files-added is `files-added`.
- `internal/graph/runplan.go`: `prose` is handled wherever `bookkeeping` is: the live-edit guard and row (`plgEditBookkeeping`, row at `runplan.go:487`), the plan-review `fixed` guards (`plgFixBookkeeping`, `plgFixReReview`, `plgFixCap`, `runplan.go:228-242`, which today send any non-bookkeeping fix to a re-review), the replan guards, and the ruling switches (`plaRulingEdit` at `runplan.go:318`, `plaRulingEditUnrev`, `plaRulingFix`). A prose change is adopted with a ruling and opens no plan review. The "replan guards" are `editGrantable` (`runplan.go:142`), which `plgChangedGrantable` and `plgChangedOther` use. Guard and action names that say "bookkeeping" are printed in the golden `docs/diagrams/run-chart.d2` (`internal/graph/run_test.go:63`); when a name or row changes, regenerate it with `go test ./internal/graph/ -update`.
- A plan review that is still opened gets the previous adopted plan file as an input: in the plan-reviewer brief (`writeBrief`, `internal/engine/record.go:187-195`), when `PlanVersion >= 2`, add `Previous plan: <path>` with the copy from `planCopyBefore(PlanVersion - 1)` (`internal/engine/inherit.go:112`). `templates/plan-reviewer.md` says: on a re-review, diff the plan against that input and review only the changed tasks and their edges.
- `[review] plan` (new key in `internal/config/config.go` `Review` and the layering in `internal/config/load.go`, default `plan = "always"` in the `[review]` table of `internal/config/defaults.toml`): `"always"` (default, today's behaviour), `"initial"` or `"never"`. With `"initial"`, the run-start plan review runs as today, and every later plan edit or `fixed` proposal that plan check accepts is adopted with a ruling and opens no plan review. With `"never"`, the run-start plan review is skipped too, with a ruling. Any other value is a config error. The guards in `runplan.go` read the setting through the config the pass already holds.
Review Focus: `[review] plan = "initial"` with a structural mid-run edit (adopted, no review); `plan = "never"` at run start (no review); an unknown value (config error); a prose-only change inside a leaf's text (adopted, no review); a prose-only `fixed` proposal (adopted, no re-review); a change to a `test` key (structural); a heading text change (structural); prose plus a files-added grant; the first plan review (no previous plan line).

```spindle-task
id = "3.1"
files = ["internal/plan/diff.go", "internal/plan/diff_test.go", "internal/config/config.go", "internal/config/load.go", "internal/config/defaults.toml", "internal/config/config_test.go", "internal/graph/runplan.go", "internal/graph/runplan_test.go", "internal/engine/record.go", "internal/engine/plan_brief_test.go", "templates/plan-reviewer.md", "docs/diagrams/run-chart.d2", "internal/engine/d2_test.go", "internal/engine/done_chart_test.go", "internal/engine/record_minors_test.go", "internal/engine/engine_test.go", "internal/engine/stall_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/config/ ./internal/graph/ ./internal/engine/ ./templates/"
risk = ["parsing-semantics"]
```

### Task 3.2: Final re-reviews scoped to the fix wave (R11)

Decisions:
- Final fix waves are not committed before the re-review (final fixing goes straight back to reviewing, `internal/graph/runfinal.go:468-469`), so a head commit cannot scope the package to a wave. Every record already stores the tree it started on (`BaseTree`, `internal/engine/record.go:69`). In `fnaActReviewing` (`runfinal.go:369`), a final review emitted after a done wave, with no `GatesHead`, gets `a.Base` = the `BaseTree` of `final/fix-<FixWaves>`. `GatesHead` keeps precedence. No new state field.
- `briefBase` (`internal/engine/brief.go:16`) returns `firstParent = true` only when `a.Base` equals `rs.Chart.GatesHead`; a wave base is a tree, so it gets a plain tree diff (`review.PackageOptions`, `internal/review/package.go:39-46`). The open findings stay inputs. The first final review and a review after the gates keep today's base.
- A refactor re-review runs only when the last refactor attempt failed or left open findings. Make this rule in `finalCurrent` (`internal/graph/rules.go:686`): a done `final/refactor` whose status is pass, or pass-minor with no open finding from its report, stays current after a later wave even when its stamp is stale. Do not put the rule only in `fnaActReviewing`: `finalCurrent` also gates the commit, gates and recovery (`runfinal.go:47,91,117`, `runfinish.go:39,326`, `recover.go:328,345`), which would otherwise wait for a refactor that is never issued.
- The fuzz oracle must agree: `finalBlockers` (`internal/fuzz/oracle/oracle.go:202-211`) requires a live refactor that is a non-stale current pass. Apply the same rule there.
- Tests that assert on the changed output, to update: `TestBriefBase*` (`internal/engine/brief_test.go:14,22`); `waveThenReviews` and its users (`internal/graph/runfinal_test.go:715-760`); the gates-before-rereview case (`internal/graph/recover_test.go:432-459`); `TestStallGatesBeforeRereview` (`internal/engine/stall_test.go:175-183`) and its golden `internal/engine/testdata/stalls/gates-before-rereview/expected.txt` (today `STEP final/refactor` after a done wave with a passed refactor); `internal/engine/engine_test.go:845-851` and `:2041-2044`; the `finalReviews` helper of `internal/engine/multiwave_test.go:23-36` (it requires a ready `final/refactor` on every call; callers at 87, 89, 135, 140). Cases where the wave was lost or blocked, not done (`runfinal_test.go:776-840`, `engine_test.go:2021-2024`, `multiwave_test.go:100,154,181`), keep today's result.
Review Focus: the first final review (whole branch); a re-review after wave 1 (wave tree diff only); a re-review after wave 2 (wave 2 only); a refactor that passed in attempt 1 (no re-issue, commit still reached); a refactor with open minors (re-issued); a re-review after the gates (gates base, first-parent).

```spindle-task
id = "3.2"
files = ["internal/graph/runfinal.go", "internal/graph/rules.go", "internal/graph/runfinal_test.go", "internal/graph/recover_test.go", "internal/engine/brief.go", "internal/engine/brief_test.go", "internal/engine/multiwave_test.go", "internal/engine/testdata/stalls/gates-before-rereview/expected.txt", "internal/fuzz/oracle/oracle.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/engine/ ./internal/fuzz/..."
risk = ["cross-module-invariant"]
```

### Task 3.3: Reviewers rate wrong instructions as important (R13)

Decisions:
- `templates/task-reviewer.md`, `templates/final-reviewer.md` and `templates/refactor-reviewer.md` each gain one sentence in their severity guidance: a wrong or ambiguous instruction in a skill, template, prompt or hook message is important, because agents follow it.
- Tests that assert on the changed output: `templates/templates_test.go` (required phrases, banned names, one report block per template) must still pass. Templates have no word limit; only skills do (`skills/skills_test.go`).
Review Focus: the sentence sits in each template's severity guidance; required phrases kept.

```spindle-task
id = "3.3"
files = ["templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./templates/"
risk = []
```
