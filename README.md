# spindle

Spindle runs your agents across all harnesses, without burning tokens on an LLM coordinator. It handles worktrees, task
dependencies (DAG), deterministic gates, cross-vendor reviews, and landing. 

Models handle only what they do best: brainstorm, implementation, and review.

Spindle auto-adapts to your machine's performance, and the strength of the models you use.

## Why: Instantly cut down token usage, and speed up development

Across 3 alternating paired runs of an 8-task feature DAG against an LLM
multi-agent lead, Spindle matched **100% correctness (38/38 held-out checks)**
and won **3/3 pairs on every metric**:

| Metric | Spindle vs. LLM lead (mean) |
|---|---:|
| Correctness (held-out checks) | **38 / 38** (100% on all runs) |
| Billed tokens (`in + out`) | **-17.8%** (1.46M vs 1.78M) |
| Cache-read tokens | **-28.2%** (10.4M vs 14.5M) |
| Total agent runtime | **-45.4%** (2,969s vs 5,442s) |
| Wall-clock time | **-6.5%** (33m 24s vs 35m 43s) |

<details>
<summary>Full aggregate and per-pair benchmark tables</summary>

### 3-Pair Aggregate (Mean & Median)

| Metric | Spindle `v0.1.5` (mean) | Plain lead (mean) | Mean delta | Median delta |
|---|---:|---:|---:|---:|
| Held-out checks passed | **38 / 38** (100%) | **38 / 38** (100%) | Tie | Tie |
| Wall-clock time | **33m 24s** (`2,004s`) | 35m 43s (`2,143s`) | **-6.5%** (`-2m 19s`) | **-6.7%** (`-2m 25s`) |
| Agent sessions | **16.0** (`0` coord) | 17.7 (`1` coord + `16.7` workers) | **-9.4%** | **-5.9%** |
| Billed tokens (`in + out`) | **1,460,307** | 1,776,855 *(coord: 255,244)* | **-17.8%** (`-317k`) | **-16.1%** |
| Input tokens | **1,191,388** | 1,446,460 | **-17.6%** | **-15.9%** |
| Output tokens | **268,919** | 330,395 | **-18.6%** | **-17.1%** |
| Cache-read tokens | **10.42M** | 14.51M *(coord: 4.58M)* | **-28.2%** (`-4.09M`) | **-27.5%** |
| Sum of agent-seconds | **2,968.9s** | 5,442.0s *(coord: 2,141.2s)* | **-45.4%** | **-41.7%** |
| Human interventions | **0** | **0** | Tie | Tie |

### Per-Pair Breakdown

| Pair (order) | Arm | Checks | Wall clock | Sessions | Billed tokens | Cache reads | Agent-s |
|---|---|---:|---:|---:|---:|---:|---:|
| Pair 1 (`P → S`) | **Spindle** | 38/38 | **33m 30s** (`-3.6%`) | **16** | **1,455,462** (`-16.1%`) | **10.33M** (`-27.5%`) | **3,090s** (`-40.5%`) |
| Pair 1 (`P → S`) | Plain | 38/38 | 34m 44s | 17 | 1,734,880 | 14.25M | 5,197s |
| Pair 2 (`S → P`) | **Spindle** | 38/38 | **34m 51s** (`-4.5%`) | **16** | **1,507,913** (`-20.1%`) | **11.56M** (`-23.1%`) | **3,029s** (`-49.5%`) |
| Pair 2 (`S → P`) | Plain | 38/38 | 36m 29s | 19 | 1,886,112 | 15.03M | 5,998s |
| Pair 3 (`P → S`) | **Spindle** | 38/38 | **31m 51s** (`-11.3%`) | **16** | **1,417,547** (`-17.1%`) | **9.38M** (`-34.2%`) | **2,788s** (`-45.7%`) |
| Pair 3 (`P → S`) | Plain | 38/38 | 35m 55s | 17 | 1,709,572 | 14.26M | 5,131s |

</details>

<details>
<summary>Benchmark methodology and why it saves tokens & time</summary>

- **Repo & workload:** 8 dependent tasks across 3 waves with shared files
  (`internal/flags/flags.go`, `executor.go`, `cmd/task/task.go`, schema) on
  open-source [`go-task/task`](https://github.com/go-task/task) (`4c185856`),
  scored after landing against **38 held-out checks** (32 functional + 6
  cross-task interaction traps).
- **Controls:** Alternating order (`P → S`, `S → P`, `P → S`), same harness
  (`agy`), same default model, 3-slot concurrency cap, identical offline Go gate
  (`go build && go vet && go test ./...`), dedicated 4-core host, zero human
  interventions.
- **Arms:** `Spindle` (`v0.1.5` deterministic `spindle serve`) vs `Plain` (an
  LLM lead managing git worktrees, parallel builder/reviewer sessions, interface
  handoffs, and a serialized merge+check script).
- **Why it wins:**
  1. **Zero LLM coordinator tax** (`0` coord tokens vs Plain's `255k` billed +
     `4.58M` cache-read tokens) and instant wave dispatch when dependencies land.
  2. **No redundant checks or reviews** thanks to tree-SHA gate receipts,
     pre-review affected/fast gates, and patch-hunk review caching across clean
     rebases.
  3. **Consistent first-pass landing** (`16` sessions on every run vs Plain's
     `17–19`).

</details>

## How: Quick start

### 1. Install

Requires Git 2.41+. Sets up skills, hooks, and the live statusline automatically for Claude Code, `agy`, and Codex):

```sh
curl -fsSL [https://raw.githubusercontent.com/stanlrt/spindle/main/install.sh](https://raw.githubusercontent.com/stanlrt/spindle/main/install.sh) | bash
```

<details>
<summary>Windows (PowerShell)</summary>

```powershell
irm [https://raw.githubusercontent.com/stanlrt/spindle/main/install.ps1](https://raw.githubusercontent.com/stanlrt/spindle/main/install.ps1) | iex
```

</details>

### 2. Enable in your repo

`cd` into the repo root and run:

```sh
spindle init
```

Or simply open your coding agent in the repo and tell it:

> Set up Spindle in this repository.

### 3. Build features normally

Just open Claude Code, `agy`, or Codex and ask for a feature. Spindle supports
two ways to run — pick whichever fits your flow:

| Mode | Agent-driven (default) | Standing queue (`spindle serve`) |
|---|---|---|
| **Use case** | Open your agent and ask for a feature — no extra terminals needed. | Keep `spindle serve` running in one terminal tab (or shared server). |
| **Best for** | Single users building features once in a while. | Software factories and multi-human teams on 1 shared server |
| **Workflow** | 1. **Brainstorm:** Agent settles requirements (and previews live HTML mockups via `spindle preview` for UI work).<br>2. **Queue & run:** Agent adds tasks (`spindle task add`) and runs `spindle serve --until-done`.<br>3. **Finish:** Exits and wakes your agent when everything lands or needs a decision. | 1. **Continuous queue:** Any number of agent sessions (or teammates) can `spindle task add` tasks at any time.<br>2. **Dynamic DAG:** Spindle recalculates dependencies, file collisions, priority, and per-author fair-share live.<br>3. **Auto-land:** Dispatches parallel worktrees, verifies gates, runs cross-vendor review, and lands or opens PRs continuously. |

In both workflows, progress shows live in your agent's statusline, and **Spindle
automatically cleans up worktrees, branches, and temp checkouts once merged** so
your disk never slowly fills up.

<details>
<summary>Statusline legend</summary>

```ansi
[36m◐[0m   active spinner
[32m●[0m   building (agent implementing)
[33m■[0m   checking (running tests & gates)
[34m◆[0m   reviewing (independent reviewer)
[1;32m✓[0m   merge-ready / landing
[31m◉[0m   needs you (blocked on human input)
[2m⏵⏵[0m  [33mqueued[0m (waiting for a worker slot)
[90m○[0m   idle / ready
[36m▰[0m[90m▱[0m  weighted progress of the current active batch
```

ASCII fallback (`SPINDLE_ASCII=1`): `*` building, `%` checking, `#` reviewing, `+` landing, `!` blocked, `=` queued, `o` idle.

</details>

## More

### Everyday commands

| Command | What it does |
|---|---|
| `spindle status [<id>]` | Show queued, running, and blocked tasks (or one task's full detail) |
| `spindle task priority <id> <normal\|high\|urgent>` | Promote or demote an open task without restarting running work |
| `spindle task reply <id> ["<text>"]` | Unblock a waiting task (empty reply retries checks/review without rebuilding) |
| `spindle preview <dir>` | Serve and verify interactive HTML mockups locally or over a remote tunnel |
| `spindle doctor [--fix <name>]` | Check your install, hooks, harnesses, and statusline |

### And more

- **Machine-aware auto-sizing & headroom guards:** Auto-derives concurrency (`max_tasks`) from host CPU/RAM, detects installed harnesses (Claude Code, `agy`, Codex), and checks disk headroom before creating worktrees.
- **Model-agnostic cross-vendor & sharded reviews:** Pairs builders with a reviewer from a different vendor (`prefer` / `require`, optional dual-vendor), shards large diffs automatically, and offloads huge diffs to `.spindle/review-diff.patch`.
- **Tamper-proof gate & browser evidence receipts:** Tree-SHA receipts prevent re-running identical full test suites across rebases; `spindle gate evidence` binds live browser verification screenshots and zero-error checks to exact commit trees.
- **Abuse-proof priority & fair-share scheduling:** Per-author `high` token cap, round-robin cross-author fairness, wait-time aging (no starvation), and bounded hotfix `urgent` overrides.
- **Batched landing & grouped PRs:** Combines disjoint `MergeReady` tasks into one verified batch commit with automatic bisection on failure, or groups parallel tasks into a single PR (`group = "<slug>"`).
- **Automatic cleanup:** Stops finished sessions and deletes worktrees, branches, and temp checkouts once merged — flagging dirty leftovers instead of silently deleting them.
- **Composable repo plugins:** Stage-aware skills (`brainstorming`, `planning`, `building`, `reviewing`), custom admission hooks, and built-in `ci-design`, `frontend`, and `ux` plugins (including `spindle preview` for verified local/remote HTML mockups).
- **Rich live statusline & rolling telemetry:** Color-coded, width-adaptive progress bar out of the box, plus first-pass review rate, cross-vendor rate, wall time, and swing tracking.

See the [design spec](docs/spindle/2026-12-27-feat-repo-graph-dispatcher/spec.md)
for architecture, gates, and merge-policy details.

Built on ideas from [obra/superpowers](https://github.com/obra/superpowers)
(MIT, © Jesse Vincent and the superpowers authors).
