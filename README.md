# spindle

A deterministic task-graph dispatcher, gate runner, and skill set for coding
agents across Claude Code, Antigravity (`agy`), and Codex. Every mechanical
choice is made by code (`spindle serve`): worktrees, task dependencies,
deterministic gates, tree-SHA gate receipts, sharded cross-vendor reviews, and
batched landing. Models only brainstorm, write tasks, implement, review, and
decide.

## Benchmarks (`Spindle` vs `Plain` multi-agent lead)

To measure whether deterministic orchestration saves both tokens and wall-clock
time over an LLM coordinator managing parallel worktrees, we ran **3 alternating
paired benchmarks** (`Plain → Spindle`, `Spindle → Plain`, `Plain → Spindle`) on
an 8-task dependent feature DAG against open-source
[`go-task/task`](https://github.com/go-task/task) (`4c185856`).

**Protocol (locked before runs):**
- **Workload:** 8 dependent tasks spanning 3 waves with shared files
  (`internal/flags/flags.go`, `executor.go`, `cmd/task/task.go`, schema),
  scored after landing against **38 held-out verification checks** (32 per-task
  functional checks + 6 cross-task interaction traps).
- **Controls:** Same agent harness (`agy`), same default model, same 3-slot
  concurrency cap, same offline Go check gate (`go build && go vet && go test ./...`),
  sequential runs on a dedicated 4-core host with full CPU isolation, zero human
  interventions.
- **Arms:** `Spindle` (`v0.1.5` deterministic daemon, `spindle serve`) vs `Plain`
  (an LLM lead session managing git worktrees, parallel builder/reviewer sessions,
  interface handoffs, and a serialized `land.sh` merge+check script).

### 3-Pair Aggregate Results (Mean & Median)

Spindle won **3 out of 3 pairs on every measured metric** while matching 100%
(`38 / 38`) correctness on all 6 runs:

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

### Why Spindle is both cheaper and faster

1. **Zero LLM coordinator tax:** Spindle's Go daemon replaces the long-lived
   coordinator session (`0` tokens vs Plain's `255k` billed + `4.58M` cache-read
   tokens and `2,141s` session runtime per run) and dispatches newly unblocked
   waves the millisecond a dependency lands.
2. **No redundant gates or reviews on clean rebases:** Tamper-proof tree-SHA
   gate receipts (`spindle gate run --tier full`), deduplication of `[[accept]]`
   checks matching `[gates].full`, mid-flight pre-review check preservation, and
   whitespace-sensitive hunk hashing on clean shared-file rebases eliminate
   repeated full test runs and second LLM reviews.
3. **Consistent first-pass runs and built-in scaling:** Across all 3 pairs,
   Spindle landed every task on the first review (`16` sessions every run,
   `±3.1%` CV billed tokens vs Plain's `±5.4%`, `±4.5%` CV wall clock). On
   repositories with fast affected-only checks (`[gates].affected`),
   multi-vendor setups (`review.cross_vendor`), or high merge concurrency
   (`BatchBackend` landing with auto-bisection), the gap widens further.

## Install

Spindle needs git 2.41 or newer.

Build from a checkout (needs Go; see `go.mod` for the version):

```sh
git clone https://github.com/stanlrt/spindle && cd spindle && ./install.sh
```

Or install the binary and wire it into your harnesses:

```sh
go install github.com/stanlrt/spindle/cmd/spindle@latest && spindle install
```

`spindle install` shows every change before applying it (or pass `--yes`),
installs the Claude Code plugin, wires status lines for Claude Code, Antigravity
(`agy`), and Codex (wrapping any existing personal status line), installs
Spindle's skills into `~/.agents/skills/`, and disables legacy superpowers
plugins so they do not conflict. Verify everything with `spindle doctor` (and
repair individual items with `spindle doctor --fix <name>`).

To initialize a repository with `.spindle.toml` and non-clobbering repo hooks:

```sh
spindle init
```

## Your own statusline

To show the spindle segment in your own statusline, run `spindle statusline`
inside it. Give it the harness stdin JSON on stdin and the window width in
`COLUMNS`. Empty output means no Spindle repository is active in that
directory. Then set `[statusline] embedded = true` in
`~/.config/spindle/config.toml`: `spindle install` leaves your statusline
command alone and `spindle doctor` accepts it.

## Unified workflow (`spindle serve`)

Spindle runs one unified git-backed task-graph workflow:

`using-spindle` → `brainstorming` (+ active repository `[plugins]` skills) → `writing-tasks` → `spindle task add` → `spindle serve`

Each task is a folder under `docs/spindle/tasks/<id>/` on the default branch
with `task.toml` and `spec.md`, configured by root `.spindle.toml` (`max_tasks`
is derived automatically from machine CPU/RAM and `profile` is auto-detected
from installed harnesses unless overridden).

`spindle serve` dispatches ready, non-colliding tasks into isolated git
worktrees across Claude Code, `agy`, or Codex, enforces pre-review fast/affected
and landing full gates with tamper-proof tree-SHA receipts, runs sharded
cross-vendor end reviews, and lands verified candidates directly (with
`BatchBackend` auto-bisection) or via pull requests.

| Command | What it does |
|---|---|
| `spindle init [--dry-run] [--no-user] [--yes]` | scaffolds `.spindle.toml` and non-clobbering repo hooks for Claude Code, `agy`, and Codex |
| `spindle serve [--once] [--max-tasks N]` | runs the repository task-graph daemon until Ctrl-C (`--once` runs one pass) |
| `spindle task add [--check] [--now] <dir>...` | validates task folders and commits them to the default branch on the remote |
| `spindle task cancel <id>` | closes an open task on the default branch |
| `spindle gate run [--tier edited\|affected\|full]` | runs deterministic repository gates locally and records clean `full` receipts |
| `spindle status [<id>]` | shows the task graph (or one task's detail) |
| `spindle session check [--copy]` | verifies that Spindle hooks loaded in the current agent session |

See the [spec](docs/spindle/2026-12-27-feat-repo-graph-dispatcher/spec.md) for
the full lifecycle, gate, and landing design.

Built on ideas from [obra/superpowers](https://github.com/obra/superpowers)
(MIT, © Jesse Vincent and the superpowers authors).
