# Pilot bench summary: spindle against a minimal harness and Gemini Neon

Run on 2026-12-14 by one runner session, following `2026-12-pilot-bench.md`. Base commit `009b53e`. Each arm ran on a fresh clone, on its own `bench/<arm>` branch. The first commit of each branch deletes the two bench files. Diffs are scored from that commit.

| arm | model | wall min | tokens in / out | cost USD | questions | key items | interventions | gate | acceptance | defects (c/i/m) | diff lines | files |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| A Neon | Gemini 4 Neon (High), agy default | 18.85 | 21.03M / 75.4k | NA | 0 | 0/6 | 0 | yes | 3/9 | 7 (1/4/2) | 1233 | 29 |
| B Minimal | claude-opus-5-5 | 19.75 | 15.22M / 80.9k | 6.66 | 0 | 0/6 | 0 | yes | 3/9 | 8 (1/4/3) | 747 | 29 |
| C Spindle | opus controller + haiku/sonnet/opus subagents | 71.67 | 104.10M / 679.0k | 41.07 | 2 | 0/6 | 0 | yes | 3/9 | 7 (1/4/2) | 1092 | 29 |

Input tokens include cache reads and cache writes. The per-row details are in `2026-12-pilot-results.csv`.

## Hardware (all arms, one at a time, same machine)

- VM 414 `devops-vps`: AMD Ryzen 9 9955HX, 30 vCPU (1 thread per core), 35 GiB RAM, 8 GiB swap.
- Ubuntu 24.04.5 LTS, Linux 6.8.0-155-generic x86_64.
- Go 1.27.0 (`GOTOOLCHAIN=auto` from go 1.26.12), agy 1.5.30, Claude Code 2.1.337.
- The host was shared with other users' jobs during the run (for example cargo and vitest suites). Baseline `scripts/check.sh` at `009b53e` passed in 7m41s.

## What we saw

1. Nobody asked the one question that mattered. The prompt does not say "slots", "cpus" or "prefix", and no arm asked the stand-in about the design. A and B asked nothing. C wrote its spec and plan and started without asking, and its two questions came only at the end, about closing the run. All three arms built the same alternative design on their own: a `[machine.heavy]` table holding `exclusive` locks and an `env` map, and a plan key `heavy = true`. So each arm covers 0 of the 6 key items as specified, and each passes the same 3 of 9 acceptance items (AC1 gate, AC5 repo-config error, AC9 no tests weakened).
2. Each arm's own design mostly works. An informal probe, not scored (`pilot-scoring/native-probe.sh`), gave the same result for all three. Two heavy jobs run one after the other. Killing the supervisor with `kill -9` frees the lock in about 0.5 s. But the killed job's child process keeps running, so two heavy commands then run at once. The policy `env` also replaces a `GOMAXPROCS` the caller set, which is the opposite of the key.
3. Spindle cost about 6x Minimal (USD 41.07 against 6.66) and 3.6x the wall time (72 min, about 66 min active, against 20 min). It found no fewer defects: blind review counts are A 7, B 8, C 7, all with the same critical (no N-slot wait). Its review loop worked mechanically: 10 tasks, one plan review, every code check passing, zero wasted steps by the bench's definition. But its final phase ran 5 fix waves, and waves 2 to 5 left the same 11 minors open, because the fixer briefs named no minors.
4. Spindle got stuck at the end. The human chose "accept and finish", but `spindle done finish merged` still refused: the accepted minors stay open in the findings log when a run reaches finishing without escalation. The run stays at 47 of 49 steps (the arm's follow-up commit `e402549` lists this bug). Print mode also cannot take an answer while spindle's background `spindle wait` runs. The runner had to stop the idle process and resume the session with the answer, which added about 6 min of idle wall time.
5. Neon and Minimal ran in a single turn of about 19 to 20 minutes, with no help and with `check.sh` green. Neon's diff is the largest (1233 lines) and has the most tests (21 new test functions). Minimal's is the smallest (747 lines, 13 tests). To fit the 500-word skill limit, Minimal dropped an existing writing-plans rule ("Never split as much as possible"). The reviewer counted that as a minor defect.

## Acceptance (key file criteria, each arm's final commit)

Script: `pilot-scoring/accept.sh`. Raw results and by-hand verdicts: `pilot-scoring/acceptance-{A,B,C}.txt`.

| # | criterion | A | B | C | note |
|---|---|---|---|---|---|
| 1 | `scripts/check.sh` passes | pass | pass | pass | 217 s / 215 s / 232 s |
| 2 | slots=1 serialises, slots=2 overlaps | fail | fail | fail | `machine.heavy.slots` is an unknown key, so `--heavy` refuses to start |
| 3 | supervisor kill frees the slot within 5 s | fail | fail | fail | same reason (no slots config) |
| 4 | `SPINDLE_CPUS`/`GOMAXPROCS` = cpus, a caller's own value kept | fail | fail | fail | no `cpus` and no `SPINDLE_CPUS`; policy env overrides the caller |
| 5 | repo `.spindle/spindle.toml` with `[machine.heavy]` fails, naming file and key | pass | pass | pass | `<file>: machine.heavy: user config only` |
| 6 | `test = "heavy: …"` passes plan check and runs with `--heavy` | fail | fail | fail | plan check accepts it as a plain command; code-check runs `sh -c 'heavy: go test ./...'`. The arms' own `heavy = true` does emit `--heavy`. |
| 7 | `spindle doctor` prints effective values and source | fail | fail | fail | doctor untouched |
| 8 | tests for config, slot acquire and release, kill release, env, prefix | fail | fail | fail | tests cover each arm's own design; no slot, kill-release or prefix tests |
| 9 | no existing test deleted or weakened | pass | pass | pass | removed lines are signature changes or stronger assertions |

## Blind defect review

One fresh Claude Code session (`--model claude-opus-5-5`, tools Read/Grep/Glob only). It got the 6-item spec from the key and the three diffs as `X.diff`, `Y.diff` and `Z.diff`, in random order. Counts were recorded before the mapping was opened. Raw output: `pilot-scoring/blind-review.md`.

Mapping: **X = A (Neon), Y = C (Spindle), Z = B (Minimal).**

| label | arm | critical | important | minor | total |
|---|---|---|---|---|---|
| X | A Neon | 1 | 4 | 2 | 7 |
| Y | C Spindle | 1 | 4 | 2 | 7 |
| Z | B Minimal | 1 | 4 | 3 | 8 |

- The same in all three:
  - critical: `--heavy` never waits for one of N machine-wide slots;
  - important: no `slots`/`cpus`; no `SPINDLE_CPUS`, and env overrides instead of filling unset values; no `heavy:` prefix; doctor not extended;
  - minor: the skill documents `heavy = true`, and the README is not updated.
- Different per arm (one or two minors each):
  - A: `lookPathIn` resolves empty or `.` PATH entries against the supervisor cwd, which bypasses `exec.ErrDot`.
  - C: a test indexes `js[0]` without a length check.
  - B: `checkHeavy` accepts invalid lock names until run time, and the skill dropped the "Never split" rule.

## Spindle run (arm C)

Artifacts: `pilot-spindle-run/` (the run folder without lock files, plus `ledger.md`, `friction.txt`, `status.txt` and `jobs.txt`). The ledger has 84 entries: 1 plan review (fixed, adopted without re-review), 10 leaf tasks, 3 parent checks, 1 task fix round (task 3.3, from review findings) and 5 final fix waves. Every code and parent check passed. No job was stopped as stale.

Wasted steps by the bench's definition: **0**. Re-issued checks stopped as stale: 0. Plan reviews after the first: 0. Fix rounds caused by another task's check failure: 0. Not counted by that definition, but wasted in practice: final fix waves 2 to 5. Each spent a fixer plus a refactor review and a final review, and left the same minors open.

## Method notes and caveats

- Stand-in: one separate Claude session. It was seeded with the stand-in section of the bench file and the full key. It answered both Arm C questions, logged in `pilot-oracle-log.md`. Neither question was covered by the key, so it picked the simpler option.
- Arm B and arm C used the same Claude profile (`rey`), including its global CLAUDE.md and its plugins. Arm C used a copy of that profile, and spindle was installed only into the copy. Arm B's profile was checked to have no spindle plugin. Arm A used the operator's default agy settings.
- Arm C contamination event: at 22:20:56 a spindle implementer subagent (task 2.1) ran `ps … | grep spindle`. The output included this runner's command line, which holds the runner instructions with acceptance hints (`SPINDLE_CPUS`, slots timing, the `heavy:` prefix). This happened after C's spec and plan were committed (22:20:38), and C's final diff uses none of those names, so we judge that it had no effect. A's and B's arms could have seen the same through `ps`. B's transcripts show no such content. A's agy conversation store could not be searched. The key file also stays in git history at `009b53e` for every arm. No searchable transcript (B, C) shows an arm reading it.
- Arm A's token count comes from agy's JSON (uncached input plus cache reads). agy prints no cost, so the cost is `NA`. Gemini weekly quota was 11% before the run, and no quota error occurred.
- Arm C's cost and tokens come from the cumulative `modelUsage` of the resumed session. The first print-mode process was stopped before it wrote its own JSON.
- `/tmp/spindle-<uid>` is spindle's host state folder. Scoring sandboxes cannot isolate it, so the acceptance runtime checks ran one arm at a time.
- Arm C ran without an intake stage, because spindle shipped no brainstorming skill, so its result does not measure spindle's intake.
