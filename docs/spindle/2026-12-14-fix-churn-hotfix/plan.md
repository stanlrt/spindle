# Churn hotfix

**Spec:** `docs/spindle/2026-12-14-fix-churn-hotfix/spec.md` (R1-R14)
**Goal:** Cut wasted agent tokens and controller wake-ups: parent checks and fix rounds stop reacting to other writers and stale trees, stale jobs and status need no controller step, prose plan edits and final re-reviews stop costing full reviews, and every fixer gets a run line.

```spindle-run
type = "fix"
slug = "churn-hotfix"
```

Rules for every leaf:
- Base: main at `3483a45` or later. The run uses `max_writers = 1`, so leaves run one at a time.
- Every behaviour change is a chart row, an activity or an effect in the existing chart files; `internal/graph/rules.go` gains no rule.
- A leaf that changes a switch over an enum runs the exhaustive linter; the scoped gate does this for the leaf's directories.
- Update the engine goldens (`internal/engine/testdata/golden`) and stall expectation files only where the leaf's own requirement changes their text, and say which in the report.
- Start long commands only with the leaf's `spindle run` line and wait with `spindle wait`.

| Symbol | Producer |
|---|---|
| (none shared) | |

## Task 1: Graph: checks, fixes and writer slots

```spindle-task
id = "1"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/engine/ ./internal/fuzz/"
```

### Task 1.1: Parent checks wait; stale failures re-run; resumed model (R1, R2, R3)

Decisions:
- R1: `emitParentCheck` (`internal/graph/itemcheck.go`) issues no parent check while a running writer step (role implementer or fixer, `IsWriter`) has a file in the parent's scope (the subtree's leaf files). The check is issued on the first pass after that writer ends. A passed parent check is not re-opened by a scope change made while it was held; it is re-checked once, after the writer ends.
- R2: before `failedResult` (`internal/graph/itememit.go`) opens a fix round from a failed code check, and before `emitParentFix` (`itemcheck.go`) opens a parent fix, the engine compares the failed job's tree with the scope. When a file in the check's scope changed after the job's tree (the same `stamp.Stale` rule the run already uses for live jobs), the check is re-issued instead. No fix step is opened, `Rounds` and `Tier` do not change, and the ledger gets a line naming the step and "stale failure, re-check".
- R3: when `fixMove` sets `resume` to the last writer, the printed `model` is that writer's recorded model (`StepRecord.Model` of `it.LastWriter`), not the fixer ladder rung.
Review Focus: a writer that ends while a parent check is held; a writer with no file in the parent's scope (the check is not held); a failed check whose tree is current (fix opens as before); a stale failed parent check (re-check, no climb); a resumed fix whose writer model differs from the fixer rung.

```spindle-task
id = "1.1"
files = ["internal/graph/itemcheck.go", "internal/graph/itememit.go", "internal/graph/parents.go", "internal/graph/churn_check_test.go", "internal/graph/parents_test.go", "internal/graph/itememit_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/"
risk = ["concurrency", "cross-module-invariant"]
```

### Task 1.2: Undispatched writers stop holding a slot (R4)

Decisions:
- `HoldWriters` (`internal/graph/admitw.go`) counts a running writer record when it is dispatched (`StepRecord.Dispatched` set), or when it is not dispatched and was issued less than the undispatched threshold ago (the same threshold `undispatched` in `internal/graph/run.go` uses to print `dispatch <id>` lines). An older undispatched writer does not count.
- The HELD line keeps its text format.
Review Focus: a dispatched writer (counts); an undispatched writer inside the threshold (counts); one past the threshold (does not count); two writers issued in the same pass with `max_writers = 1` (only one is issued).

```spindle-task
id = "1.2"
files = ["internal/graph/admitw.go", "internal/graph/admitw_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/"
risk = ["concurrency"]
```

## Task 2: Engine output: stale jobs, status, check, wait

```spindle-task
id = "2"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/graph/ ./internal/status/ ./internal/statusline/ ./internal/metrics/ ./internal/fuzz/"
```

### Task 2.1: Engine stops stale jobs; status reads live jobs; check lists issued steps; metrics dispatch time (R5, R6, R7, R14)

Decisions:
- R5: the graph no longer emits `JobStopStep` control actions for stale jobs (`walker.control`, `internal/graph/rules.go`). In its pass (`internal/engine/engine.go`, where `JobStale` is computed), the engine stops each alive, non-queued, stale job itself through the jobs package (the same stop `spindle stop <job>` uses) and appends a ledger line `job-stopped` with the job id, its step and the reason "stale: files in the job's scope changed". The step whose job was stopped is re-issued by the existing rules. Removing the control emission is the one allowed edit to `rules.go`.
- R6: `writeStatus` builds the live job set itself when its caller passes none, so writes from `done` and `ask` count steps with live jobs as running.
- R7: `WriteCheck` (`internal/engine/output.go`) prints only issued steps that still need action and the `dispatch <id>: issued, no agent started` lines. When ready steps exist that `next` has not issued, it prints one line: `run spindle next`. It never prints an unissued step id. Exit codes stay as they are.
- R14: `metrics.Entry` (`internal/metrics/metrics.go`) gains `Dispatched` (time, omitted when zero); `pass.metric` fills it from `StepRecord.Dispatched`. `duration_s` keeps its meaning.
Review Focus: a stale queued job (not stopped); a stale job whose stop fails (ledger line names the error, no control step); a `done` write while a command job runs (status shows it running); check with only unissued ready steps; a metrics entry for a step that was never dispatched.

```spindle-task
id = "2.1"
files = ["internal/engine/engine.go", "internal/engine/output.go", "internal/graph/rules.go", "internal/metrics/metrics.go", "internal/engine/churn_engine_test.go", "internal/metrics/metrics_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/graph/ ./internal/metrics/"
risk = ["process-control", "cross-module-invariant"]
```

### Task 2.2: `spindle wait` wakes on new work; status line shows controller work (R8, R9)

Decisions:
- R8: `wakeWait`/`runView` (`internal/engine/jobcmd.go`) wake when a step id enters the ready set or the human set that was not in it at the start of the wait, when the run finishes or the current run changes, or on timeout. Ledger length and ids that leave a set no longer wake it. `spindle wait <job>` is unchanged.
- R9: in `internal/status` and `internal/statusline`, a ready or running `human/fix-waves` or `human/parent-*` step is shown as controller work (the same style as other controller steps), not with the "needs you" alert. Other human steps keep the alert.
Review Focus: a wait that starts while a step is already ready (does not wake at once for it); a step that leaves and re-enters the ready set; run finish during a wait; a `human/context-*` step (still "needs you"); `human/fix-waves` (controller work).

```spindle-task
id = "2.2"
files = ["internal/engine/jobcmd.go", "internal/engine/jobcmd_test.go", "internal/status/status.go", "internal/status/render.go", "internal/status/status_test.go", "internal/statusline/statusline.go", "internal/statusline/statusline_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./internal/status/ ./internal/statusline/"
risk = []
```

## Task 3: Reviews and briefs

```spindle-task
id = "3"
integration_test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/graph/ ./internal/engine/ ./templates/ ./skills/"
```

### Task 3.1: Prose plan edits adopt without review; scoped plan review (R10)

Decisions:
- `plan.Classify` (`internal/plan/diff.go`) returns a new kind `prose` when the only differences are in task body text outside `spindle-task` blocks and outside `##`/`###` heading lines, and outside the preamble (`**Spec:**`, `**Goal:**`, the `spindle-run` block and the symbol table). Any other difference keeps today's kind. Prose together with bookkeeping is `bookkeeping`; prose with files-added is `files-added`.
- `internal/graph/runplan.go`: a `prose` change is adopted with a ruling, like `bookkeeping`, and opens no plan review.
- A plan review that is still opened gets the previous adopted plan file as an input. `templates/plan-reviewer.md` says: on a re-review, diff the plan against that input and review only the changed tasks and their edges.
Review Focus: a prose-only change inside a leaf's text; a change to a `test` key (structural); a heading text change (structural); prose plus a files-added grant; the first plan review (no previous plan input).

```spindle-task
id = "3.1"
files = ["internal/plan/diff.go", "internal/plan/diff_test.go", "internal/graph/runplan.go", "internal/graph/runplan_test.go", "templates/plan-reviewer.md"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/plan/ ./internal/graph/ ./templates/"
risk = ["parsing-semantics"]
```

### Task 3.2: Final re-reviews scoped to the fix wave (R11)

Decisions:
- When a final fix wave starts, the run records the head commit (`ChartState` or the existing final-region state). A final re-review after that wave uses it as its review base (`briefBase`, `internal/engine/brief.go`), so the package covers the wave's commits; the open findings stay inputs. The first final review and a review after the gates keep today's base.
- `fnaActReviewing` (`internal/graph/runfinal.go`) issues `final/refactor` again only when its last attempt failed or left open findings; otherwise the refactor result stands and the re-review round is `final/review` alone.
Review Focus: the first final review (whole branch); a re-review after wave 1 (wave commits only); a refactor that passed in attempt 1 (no re-issue); a refactor with open minors (re-issued); a re-review after the gates (gates base).

```spindle-task
id = "3.2"
files = ["internal/graph/runfinal.go", "internal/graph/runfinal_test.go", "internal/engine/brief.go", "internal/engine/brief_test.go"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/graph/ ./internal/engine/"
risk = ["cross-module-invariant"]
```

### Task 3.3: Run lines in every fixer brief; reviewer severity for instruction text (R12, R13)

Decisions:
- R12: `writeBrief` (`internal/engine/record.go`) adds the `## Run` section to parent fix briefs, with the parent's `integration_test` as `spindle run --step <step> -- sh -c '<integration_test>'`, and to `final/fix-N` briefs, with one `spindle run --step <step> -- sh -c '<cmd>'` line per configured gate. Leaf briefs keep today's line.
- R13: `templates/task-reviewer.md`, `templates/final-reviewer.md` and `templates/refactor-reviewer.md` each gain one sentence in their severity guidance: a wrong or ambiguous instruction in a skill, template, prompt or hook message is important, because agents follow it.
Review Focus: a parent with no integration test (no run line); a run with two gates (two lines); a leaf fix brief (unchanged); template word limits in `templates_test.go`.

```spindle-task
id = "3.3"
files = ["internal/engine/record.go", "internal/engine/brief_run_test.go", "templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md"]
produces = []
consumes = []
test = "PATH=/home/stan/.local/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/engine/ ./templates/"
risk = []
```
