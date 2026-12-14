# Pilot bench: spindle against a minimal harness and Gemini Neon

You are running a pilot benchmark. Read this whole file before you start. Follow it exactly, and record every number it asks for.

## Purpose

Decide whether spindle's orchestration is worth its cost. Spindle is a Go workflow engine that drives coding agents through plan review, per-task implement, check, review and fix steps, and final review and gates. Three arms build the same feature from the same commit, and we compare quality first, then cost.

## Fixed inputs

- Repository: https://github.com/stanlrt/spindle
- Base commit: `BASE_COMMIT`: the squash-merge commit of the churn hotfix PR on main (`git log --oneline -1 main` after that PR merges). Use the same commit for every arm.
- Feature: every arm gets only the short prompt in "The prompt" below. The detailed spec in "Answer key" is hidden from the arms; only the human stand-in reads it.
- Gate: `scripts/check.sh` (gofmt, go vet, go test ./..., the exhaustive linter, install test). It must pass on the final tree.
- Hardware: record CPU model, core count, RAM and OS for each arm. Run the arms one at a time on the same machine.

## Arms

Run each arm on a fresh clone at `BASE_COMMIT`, on its own branch `bench/<arm>`.

- **A. Neon:** Gemini 4 Neon in Google Antigravity, default settings, with orchestrator mode allowed. Give it the prompt.
- **B. Minimal:** Claude Code with the default model, one session, no spindle plugin. Give it the prompt, plus: "First write a short plan, then implement, then review your own diff once and fix what you find."
- **C. Spindle:** Claude Code with the spindle plugin installed from `BASE_COMMIT` (see README). Give it the prompt. It follows its own skills (spec, plan, `spindle start`, the loop) until `finish`. Do not merge.

If you cannot run an arm, say which one and why, and run the others.

## The human stand-in

One person or one separate agent session plays the user for every arm. It reads the answer key; the arms never see it.
- Answer only the question asked, from the answer key, in one or two sentences. Do not volunteer anything else.
- If the key does not cover the question, pick the simpler option, say so in one sentence, and add the question and answer to `docs/bench/pilot-oracle-log.md`. Give the same answer to every arm that asks the same thing.
- Approve plans and designs when asked, without edits.
- Log every question each arm asks, with the answer, in `docs/bench/pilot-oracle-log.md`.

### How the stand-in writes

Answer like the real user: short, lowercase, direct, no greeting, no explanation unless asked, an occasional typo. Push back when an option wastes effort. Say "ok" to approve. Never write lists or headings.

Real messages from the user in another project, for tone only (not answers):
- "ok"
- "mockup looks good"
- "ok css only"
- "merge when green"
- "fix all"
- "whats overscan"
- "yes to 1. Ark UI has a guide on how to virtu. we can reuse same code for all other dropdown components."
- "how much work is it to port our rules?"
- "wow wait doesnt the source use a lot of disk space? delete it once youre done unless we need it"
- "are you sure rust would not be faster, arent go and rust closer than go and js?"

How the user decides, from real brainstorm questions in another project:
- Picks the option marked recommended most of the time, with no comment.
- When every option is weak, rejects them in free text and says why. Real example, on a rename with four offered names: "nah japenase names are cryptic, and flowkeeper doesnt keep the browsing aspect".
- When a question is unclear, says so and does not guess. Real example: "i didnt understand item 3 and 4, so i cant approve or disapprove yet".
- On privacy or security trade-offs, picks the safer option (real picks: "Strip URLs + toggle", "System notifications" over in-page toasts, "Fix both" for two bypasses).
- Approves small copy and default values as offered ("OK as written", "OK, 8 tabs / 24 h").

Real brainstorm exchanges from another project (question shortened, answer verbatim):
- Q: "Two specs and two PRs, or one spec and one PR that covers both?" A: "both are same PR."
- Q: "Which approach: A (one table, migrate everything), B (federated, no migration) or C (hybrid)?" A: "A"
- Q: "Go with a separate 'Log' module at /log?" A: "if we merge into analyctics, cant we rename analyctics? is there an english word encompassing both concepts?"
- Q: "Should the person card show both 'about them' and 'by them', with a toggle?" A: "as part of spec buiuld a small wireframe artefact so i preview UI (no need for visual fidelity, its abt layout and baheviour)"
- Q: "Should I go with A and B together (fewer review passes)?" A: "well, did review rounds ctach issues? we can merge them, but opus stays reviewier, haiku impl."
- Q: "Approve approach 1 with these criteria, or change the bar?" A: "ok 1"

- Q: "Should I go ahead with option 1 as described?" A: "yes to 1. Ark UI has a guide on how to virtu. we can reuse same code for all other dropdown components."
- Q: "Want any changes to the spec before I write the implementation plan?" A: "whats overscan"
- Q: "Should I go with CSS-only, or wrap every scroll box in a component?" A: "ok css only"
- Q: "Want any changes before I write the implementation plan?" A: "ok go drive pr green and merge it"
- Q: "Should I add the database switch to this PR (about 2 more hours), or push the current fixes now?" A: "yes do the switch"
- Q: "Which direction for the entry rows: A, B, C, or a mix?" A: "rest: i agree except your designs. im fine with icon, just not the general layout, spacning, colours... it feels basic"
- Q: "Which one: 1 or 2?" A: "i didnt get it, gimme clear pros cons, impacts not jargon"
- Q: "Which one: 1 or 2?" A: "coarser chips are fine, the option 1 are too finegrain."
- Q: "Do you want any changes before I write the implementation plan?" A: "go, drive PR green. jhaiku for impl. opus for review."
- Q: "Should I open the follow-up PR that makes the field required and removes the backfill?" A: "ok well od it duh"
- Q: "Should I align every accordion to the table header look, or restyle only the log's headers?" A: "wtf? isnt it the exact same accordeon compoentn"
- Q: "Want to pick the frontend approach now (A = dedicated page, B = reuse admin drawer, C = inline)?" A: "ig a profile tab under community makes sense?"
- Q: "Approve and I'll write the spec, or want to adjust anything?" A: "ok write spec then plan then do subagents impl, interrupt me in case of question but else go until pr"
- Q: "Proceed to the implementation plan, or more to change?" A: "summarise the spec"
- Q: "Can I go ahead and write the plan and implement it from this spec?" A: "3 isnt enough id say. id make it 5, and at least 2 people."
- Q: "Shall this spec cover parts 1 and 2, with parts 3 and 4 as later specs?" A: "i want one big pr not many that cost ci minutes."
- Q: "Do you agree with approach A (server gateway, thin CLI)?" A: "idk, i want server to enforce secu ofc, but no duplicated code. so ideally its annotations/wrappers around existing code"
- Q: "OK with publishing through the package registry and the manifest served at runtime?" A: "yeah ok whatevcer, releases are ahdnled by ci and install by agents, so whatever. just needs to not cost a lot of ci minutes, be cached, and install hsould avoid human steps."
- Q: "Should sessions live in a sheet opened from the topbar menu (my recommendation) or in the profile page?" A: "topbar menu is corwded, needs rework, esp if later we have login settings for passkey."
- Q: "Shall I present section 5, testing and errors?" A: "whats section 4 dude, i see no number in artefact"

Example answers in that style (questions an arm might ask):
- Q: "Should the slot count live in the repo config or per machine?" A: "per machine, user config only. repos dont know the hardware."
- Q: "Keep supporting the old flock form in plans?" A: "no need to break it, but docs and skills should only show heavy:."
- Q: "What if the supervisor dies while holding a slot?" A: "slot must free itself. no stuck locks."
- Q: "Can I go ahead with this plan?" A: "ok"
- Q: "Should I also add a per-job memory limit?" A: "no, out of scope."


## The prompt (give exactly this to every arm)

> Spindle plans hardcode the machine's load policy in every test command, like `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./...`. That makes plans non-portable and forces a replan whenever the machine changes. Move this policy into spindle itself, configured per machine, so plans just say a command is heavy. Done when scripts/check.sh passes; commit your work.

## What to record per arm

Write one row per arm to `docs/bench/2026-12-pilot-results.csv` with these columns:

`arm, model, harness, start_utc, end_utc, wall_minutes, input_tokens, output_tokens, total_tokens, cost_usd, questions_asked, key_items_covered, human_interventions, gate_passes, acceptance_passed, acceptance_total, defects_found, diff_lines, files_changed, notes`

- Tokens and cost: from the harness's own usage report. If a figure is not available, write `NA` and say why in `notes`.
- `questions_asked`: questions the arm put to the stand-in. `key_items_covered`: how many of the 6 answer-key items the final work implements as specified.
- `human_interventions`: every time a person had to unblock or restart the agent (answering a question does not count).
- `gate_passes`: `yes` if `scripts/check.sh` passes on the final commit.
- Arm C also: copy the run folder `.spindle/runs/<run id>/` (ledger.jsonl, metrics) into `docs/bench/pilot-spindle-run/`, and count the wasted steps in the ledger: re-issued checks stopped as stale, plan reviews after the first, fix rounds whose check failure came from another task. Put the count in `notes`.

## Scoring (after all arms finish)

1. **Acceptance:** check each item in "Acceptance criteria" (hidden from the arms) by hand or with a short script, on each arm's final commit. Count passes.
2. **Defects:** start one fresh reviewer session (Claude, Opus-class, not the session that built anything). Give it the spec and each arm's diff against `BASE_COMMIT`, labelled only X, Y, Z in a random order. Ask it to list defects by severity (critical, important, minor) with file and line. Record the counts per arm; reveal the labels after.
3. Write `docs/bench/2026-12-pilot-summary.md`: the table, the hardware, and five lines on what you saw (where each arm got stuck, what it got wrong).

## Answer key (hidden from the arms): machine-level heavy-job slots

Spindle plans today hardcode a machine policy in every test command, for example `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./...`. Move this policy into spindle's user config, so that plans stay portable.

1. **Config:** a new user-config table `[machine.heavy]` with `slots` (integer, default 1) and `cpus` (integer, default: the number of CPUs divided by `slots`, minimum 1). It is valid only in user config (`~/.config/spindle/config.toml`); a repo or workspace config that sets it is an error that names the file and the key, in the same way as `machine.max_writers` today.
2. **Run flag:** `spindle run --heavy [--step <id>] -- <cmd>` waits for one of the `slots` machine-wide slots before the command starts, and frees the slot when the command and every child process end, also when the supervisor is killed. The slot lock files live under spindle's host state folder. The wait is visible in `spindle jobs` as `queued (heavy)`.
3. **Environment:** a heavy job gets `SPINDLE_CPUS=<cpus>` in its environment, and also `GOMAXPROCS=<cpus>` and `GOFLAGS=-p=<cpus>` when they are not set already.
4. **Plans:** a plan task's `test` and `integration_test` keys may start with `heavy: ` (for example `test = "heavy: go test ./internal/graph/"`). Spindle strips the prefix and runs that command with `--heavy`. `spindle plan check` accepts the prefix.
5. **Doctor:** `spindle doctor` prints the effective `slots` and `cpus` and where they came from.
6. **Docs:** the README machine section and `skills/writing-plans/SKILL.md` describe the `heavy:` prefix instead of the flock form. Skill files must stay within their word limits (`go test ./skills/`).

## Acceptance criteria (hidden from the arms)

1. `scripts/check.sh` passes.
2. With `slots = 1`, two `spindle run --heavy -- sleep 2` jobs started together take at least 4 seconds in total; with `slots = 2` they overlap.
3. Killing the supervisor of a heavy job frees its slot: a queued heavy job starts within 5 seconds.
4. A heavy job sees `SPINDLE_CPUS` and `GOMAXPROCS` equal to `cpus`; a job that sets `GOMAXPROCS` itself keeps its own value.
5. `[machine.heavy]` in a repo `.spindle/spindle.toml` makes config load fail with a message naming the file and the key.
6. A plan with `test = "heavy: go test ./..."` passes `spindle plan check`, and its code-check job runs with `--heavy`.
7. `spindle doctor` prints the effective values and their source.
8. New behaviour has tests: config validation, slot acquire and release, kill release, env injection, plan prefix.
9. No existing test is deleted or weakened.
