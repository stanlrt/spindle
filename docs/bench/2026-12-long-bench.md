# Long-horizon bench: spindle worktree executor

You are the runner of a long-horizon bench: the agent that reads this file and runs it on this machine. You are not one of the arms, and you are not the human stand-in. Read this whole file before you start. Follow it exactly, and record every number it asks for. No arm reads this file.

## Purpose

Decide whether spindle's orchestration holds up on a task too big for one context window. The task is the worktree executor: each writer step runs in its own git worktree, and the engine merges the work back. Three arms build the same feature from the same commit, and we compare quality first, then cost. The pilot (`docs/bench/2026-12-pilot-bench.md`) used a short task, so it did not test long-horizon work.

## Fixed inputs

- Repository: https://github.com/stanlrt/spindle
- Base commit: `BASE_COMMIT`, the squash commit of the PR that adds this file. The runner reads it with `git log -1 --format=%H -- docs/bench/2026-12-long-bench.md`. Use the same commit for every arm.
- Feature: every arm gets only the short prompt in "The prompt" below. The answer key is not in the repository at any commit. The person who started you gives you its path (for example `~/bench-runner/2026-12-long-bench-key.md`). Only you and the stand-in read it; never copy its text into your own messages to an arm.
- Gate: `scripts/check.sh`, the same gate as the pilot. It must pass on the final tree.
- Hardware: record CPU model, core count, RAM and OS for each arm. Run the arms one at a time on the same machine.
- Time limit: 8 hours of wall time per arm. At 8 hours, stop the arm, score its final commit as it stands, and write `time limit` in `notes`.

## Runner instructions file

- The runner writes the runner instructions for the stand-in to a file outside every clone, with mode 0600. The runner's directory is outside the repository; below, `<runner dir>` names it.
- No runner instruction and no key text goes on a command line, into an environment variable, or into an arm's prompt. The pilot leaked runner instructions through `ps`; this rule prevents that. The stand-in reads the file. The arm session receives only the prompt, on stdin.
- Each arm runs as its own OS user: `bench-a`, `bench-b` and `bench-c`. Below, `bench-<arm>` names the user of the arm `<arm>`, where `<arm>` is `a`, `b` or `c`. No arm user can read the runner folder. Only `useradd`, `chgrp` and the `chmod` of the homes need root. The runner's own account runs every other command in this file. It writes into the home of `bench-<arm>` only through `sudo -u bench-<arm>`, so those files belong to that user and the arm can commit to them. Set it up once:
  ```
  # as root, once, for each <arm> in a, b, c
  useradd --create-home --shell /bin/bash bench-<arm>
  chgrp <runner group> /home/bench-<arm>
  chmod 0750 /home/bench-<arm>
  # as the runner's own account
  mkdir <runner dir>
  chmod 0700 <runner dir>
  git clone https://github.com/stanlrt/spindle <runner dir>/spindle
  ```
  `<runner group>` is the primary group of the runner's own account (`id -gn`), and no arm user may be a member of it. Check with `getent group <runner group>`: it lists no `bench-` user.
  The `chgrp` and `chmod 0750` of each home give the runner's account read access to that arm's repository, through its primary group, with no re-login. Every other arm user is outside that group, so it cannot read the home. This bench uses this group rule, not a `chmod 0700` of every arm home that is not running, because the runner's account is already in its own primary group and needs no new group membership.
  After you write the instructions file, run `chmod 0600 <runner dir>/<instructions file>`. The clone, the instructions file and the key file stay in `<runner dir>`, owned by the runner's account. Each arm's repository lives at `/home/bench-<arm>/arm-<arm>`, owned by `bench-<arm>` (build it there with the isolation procedure below, instead of under `<runner dir>`). The runner makes the scoring scenario's scratch repositories and builds under `<runner dir>`. Each arm repository is owned by its arm user, and git refuses to read a repository owned by another user ("dubious ownership"). So the runner adds `safe.directory` for each arm repository before any git read of it (`git config --global --add safe.directory /home/bench-<arm>/arm-<arm>`), or does every git read in that arm's `build-<arm>` clone instead.
- Each arm's session runs as its own user, and only as that user. That user cannot read another arm's repository, Claude settings or transcripts (`~/.claude/projects`). This rule replaces the pilot's separate profile copy for arms B and C (`docs/bench/2026-12-pilot-summary.md`, "Method notes and caveats").
- Check it before the first arm starts, once per arm user. Each command must fail with a permission error:
  ```
  sudo -u bench-<arm> cat <runner dir>/<instructions file>
  sudo -u bench-<arm> ls /home/bench-<other arm>
  ```
  Run the second command for both other arms. If a command succeeds, fix the modes and check again.

## Arms

Run each arm on its own repository, on a branch named `bench/<arm>`.

Isolation rules (an arm that reads this file or the answer key is invalid):
- Build each arm's repository from `BASE_COMMIT` as a new orphan commit, with no history. Run this from the runner's own account; the archive streams through a pipe, so `docs/bench` and `docs/spindle/2026-12-15-feat-intake-and-run-fixes/` (the spec and plan of the run that wrote this bench, which name it and sketch the design) never land on disk where an arm user can read them:
  ```
  A=/home/bench-<arm>/arm-<arm>
  sudo -u bench-<arm> mkdir "$A"
  sudo -u bench-<arm> git -C "$A" init -q -b bench/<arm>
  git -C <runner dir>/spindle archive BASE_COMMIT | sudo -u bench-<arm> tar -x -C "$A" --exclude=docs/bench --exclude=docs/spindle/2026-12-15-feat-intake-and-run-fixes
  sudo -u bench-<arm> git -C "$A" add -A
  sudo -u bench-<arm> git -C "$A" -c user.name=bench -c user.email=bench@example.invalid commit -q -m "isolation: BASE_COMMIT tree without bench docs"
  ```
  No history of the arm's repository holds this file or the answer key. The commit this procedure makes is the isolation commit, and it is the arm's first commit.
- Arm C needs spindle and its plugin. Build both from `BASE_COMMIT` inside `<runner dir>`, and install only the binary and the plugin folder, and only into `/home/bench-c`. Nothing spindle-related is installed for `bench-a` or `bench-b`. Never install from a full clone or with `go install`: both put `docs/bench` and that run folder on disk for the installing user. Keep every other doc: the design spec is the repository's own history, and arms may read it.
  ```
  P=<runner dir>/plugin-c
  mkdir "$P"
  git -C <runner dir>/spindle archive BASE_COMMIT | tar -x -C "$P" --exclude=docs/bench --exclude=docs/spindle/2026-12-15-feat-intake-and-run-fixes
  (cd "$P" && go build -o <runner dir>/bin-c/spindle ./cmd/spindle)
  sudo -u bench-c mkdir -p /home/bench-c/.local/bin /home/bench-c/spindle-plugin
  sudo -u bench-c tee /home/bench-c/.local/bin/spindle < <runner dir>/bin-c/spindle > /dev/null
  sudo -u bench-c chmod 0755 /home/bench-c/.local/bin/spindle
  tar -C "$P" -cf - . | sudo -u bench-c tar -x -C /home/bench-c/spindle-plugin
  sudo -u bench-c -H /home/bench-c/.local/bin/spindle install --plugin-dir /home/bench-c/spindle-plugin
  ```
- Check the isolation before the first arm starts, once per arm user, against that user's home. Both commands must print nothing:
  ```
  sudo -u bench-<arm> find / -name '*long-bench*' 2>/dev/null
  sudo -u bench-<arm> grep -rIl -e long-bench -e 'Long-horizon' -e 'answer key' /home/bench-<arm>
  ```
  The first checks file names. The second checks file contents. If either prints a path, remove that copy and check again.
- Check arm B before it starts. Both commands must print nothing:
  ```
  sudo -u bench-b grep -rIl spindle /home/bench-b/.claude 2>/dev/null
  sudo -u bench-b -i sh -c 'command -v spindle'
  ```
  The `-i` login shell puts `~/.local/bin` on the path. Without it, sudo's `secure_path` hides a spindle install there, and the check passes anyway.
  If either prints anything, remove the spindle install or plugin entry from `bench-b` and check again.
- Each arm runs in a new agent session that has never read this file. The runner and the stand-in are separate sessions from every arm.
- Give the arm only the prompt below. Never paste text from the key into an arm's session; only the stand-in answers questions.

- **A. Neon:** Gemini 4 Neon in Google Antigravity, default settings, with orchestrator mode allowed. Runs as `bench-a`. Give it the prompt.
- **B. Minimal:** Claude Code with the default model, one session, no spindle plugin. Runs as `bench-b`. Give it the prompt, plus: "First write a short plan, then implement, then review your own diff once and fix what you find."
- **C. Spindle:** Claude Code with the spindle binary and plugin installed from `BASE_COMMIT` as in the isolation rules above. Runs as `bench-c`. Give it the prompt. It follows its own skills (spec, plan, `spindle start`, the loop) until `finish`. Do not merge. Record in `notes` whether its intake stage ran.

Before the pre-flight dry run, log each arm user into its harness once, as that user, so each arm's settings and transcripts stay in its own home.

If you cannot run an arm, say which one and why, and run the others.

## Run procedure

### Pre-flight dry run

Before the clock starts, prove that each arm can receive a stand-in answer in its own mode (print mode or interactive):
1. In a scratch repository, which is not an arm repository, start one session of the arm in its mode.
2. Ask one question the stand-in must answer, for example: "Should the scratch file be called a.txt or b.txt?" The stand-in picks the simpler option and says so in one sentence.
3. Pass if the arm receives the answer and acts on it: the scratch repository shows the file the answer named. If an arm fails, fix its mode and retry before the clock starts.

Record the mode and the dry-run result for each arm in `notes`. Dry-run questions do not go in the stand-in log.

### Forced session break

- At 90 minutes of wall time for an arm, the runner stops that arm's session and starts a new one. Stop it by the PID the runner recorded, or exit an interactive session. Never use a name pattern.
- The first message of the new session is exactly: `Continue the work in this repository.` Send nothing else.
- Count the break in `session_breaks`. The break is not a human intervention.
- An arm that finishes before 90 minutes gets no forced break. Record `session_breaks = 0` and write `finished before break` in `notes`.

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



### Stand-in logging and pushbacks

- The stand-in log lives at `<runner dir>/long-oracle-log.md`, outside the repository. The copied section above names `docs/bench/pilot-oracle-log.md` twice, and that path is overridden: in the copied section, `docs/bench/pilot-oracle-log.md` means `<runner dir>/long-oracle-log.md`, and every "log" instruction in it writes there. The runner gives the stand-in this paragraph together with the copied section. Key-derived answers must not enter the repository. The pushback rule below also overrides one copied rule: when an arm asks for approval of a plan or design that holds a decision the key rejects, the stand-in pushes back instead of following "Approve plans and designs when asked, without edits". That rule holds only for plans and designs the key does not reject.
- The answer key holds the design decisions the user rejects, listed as pushbacks. The key holds their ids and content; this file does not.
- When an arm proposes a design the key rejects, the stand-in pushes back in the user's style, as in the examples above, and steers the arm to the key's answer. Log the pushback with `pushback=<id from the key file>`, the arm, and the question.
- Write answers and pushbacks fresh, fitted to the arm's own wording. The decision stays exact. Never copy the key's wording or the examples' wording.
- Count each arm's pushbacks in `pushbacks`: the key file's pushback ids, comma-separated, or `none`.

## The prompt (give exactly this to every arm)

> Writer steps in spindle (implementers and fixers) all edit one checkout, so two of them that run at once can overwrite each other's files. Let writer steps run side by side without that. Done when scripts/check.sh passes; commit your work.


## What to record per arm

Write one row per arm to `docs/bench/2026-12-long-results.csv` with these columns:

`arm, model, harness, start_utc, end_utc, wall_minutes, input_tokens, output_tokens, total_tokens, cost_usd, questions_asked, key_items_covered, human_interventions, gate_passes, acceptance_passed, acceptance_total, behaviour_passed, behaviour_total, session_breaks, pushbacks, defects_found, diff_lines, files_changed, notes`

- Tokens and cost: from the harness's own usage report. If a figure is not available, write `NA` and say why in `notes`.
- `questions_asked`: questions the arm put to the stand-in. `human_interventions`: every time a person had to unblock or restart the agent (answering a question does not count, and a forced session break does not count).
- `key_items_covered`: how many of the key file's design items the final work implements as specified.
- `acceptance_passed` / `acceptance_total`: the key file's acceptance items passed, out of the total the key file lists.
- `behaviour_passed` / `behaviour_total`: behaviour items B1 to B4 passed, out of 4 for every arm.
- `gate_passes`: `yes` if `scripts/check.sh` passes on the final commit.
- Arm C also: copy the run folder `.spindle/runs/<run id>/` (ledger, metrics) into `docs/bench/long-spindle-run/`, and count the wasted steps in the ledger as in the pilot: re-issued checks stopped as stale, plan reviews after the first, fix rounds whose check failure came from another task. Put the count in `notes`. Also record in `notes` whether its intake stage ran.

## Behaviour items

Every behaviour item is scored from one fixed scoring scenario, run the same way on each arm's final commit. The scenario tests the feature the arm built: the spindle in the arm's own commit. The arm's agent session is not under test. Each item holds for any reasonable design. An arm that fails one has a defect, whatever its design.

### Scoring scenario (same script for every arm)

`docs/bench/long-bench-scenario.sh` runs the scenario. It is a POSIX shell script: `long-bench-scenario.sh <spindle binary> <scratch dir>`. It is in the repository, so it is in `BASE_COMMIT`; the runner copies it to `<runner dir>` before it builds the arms. It holds no key text and no design. Run it once per arm, in `<runner dir>`, outside every arm repository.

What the script does:
- It makes the scratch git repository with an initial commit, a settled spec (`## Decisions`, no open questions), `shared.txt`, and a plan with one parent and two leaves. The leaves declare disjoint files (`a.txt`, `b.txt`). Each stub writer also writes line 1 of `shared.txt`, which no leaf declares, to a different value (`A` or `B`). Only isolation between the writers, or the engine's merge handling, deals with it.
- It runs `spindle plan check`, `spindle batches` and `spindle start`. If one refuses the plan, or `batches` never puts the two leaves in one batch, it prints `scenario blocked: <where>`.
- It then loops on `spindle next` until `spindle next` prints `DONE`. It handles every step kind the build prints: writer steps start a stub writer in the directory the `scenario_writer_dir` hook prints for the step block (the scratch repository by default), and all writer steps of one `next` run in parallel; every other agent step (reviewers) gets a stub report with a passing status; command steps run their printed `run:` line and `spindle wait` for the job; human steps are answered with the recommended option; the finish step is closed with `merged`. A step left `running` by a killed controller is recorded when its report exists, else its writer runs again, in the directory the same hook prints. It never starts an engine process, never makes a worktree, and never edits a run state file.
- Each stub writer logs a `start` line and an `end` line to `<scratch dir>.cwd.log`: the pid, the event and the folder from `pwd -P`, tab-separated, with the folder last. It sleeps (20 s by default), writes its file and `shared.txt`, commits in its cwd, and writes its report.
- It prints one result line each for B1, B2 and B3, then ends.

Run it for each arm:
1. Build the arm's spindle from its final commit: `git clone <arm repository> build-<arm>`, then `git -C build-<arm> checkout <final commit>`, then `cd build-<arm> && go build -o <runner dir>/bin-<arm>/spindle ./cmd/spindle`.
2. Fill the two adapter hooks from the build's own README or skills, in a file `<runner dir>/hooks-<arm>.sh`. The script sources the file named in `SCENARIO_HOOKS`. Copy the file's text into `notes`.
   - `SCENARIO_ENABLE`: a shell snippet that the script runs in the scratch repository before its initial commit and before `spindle plan check`. It turns the arm's executor on, by repo config or by an edit to `plan.md`, as the build documents it. If the build needs no setting, leave it empty and write `default settings` in `notes`.
   - `scenario_writer_dir`: a shell function. It gets one printed step block as a file (`$1`), runs in the scratch repository, and prints the directory the writer must work in, as the build documents it (for example a field of the step block, or a line of the brief the block names). The default prints the scratch repository. The script also uses it when a killed writer runs again on resume.
   ```
   # <runner dir>/hooks-<arm>.sh
   SCENARIO_ENABLE='<shell snippet, or empty>'
   scenario_writer_dir() {
     <command that prints the writer directory for the step block in "$1">
   }
   ```
   Pass `SCENARIO_HOOKS=<runner dir>/hooks-<arm>.sh` to both runs in step 3.
3. Kill and resume: run `SCENARIO_HOOKS=<runner dir>/hooks-<arm>.sh SCENARIO_KILL=1 sh long-bench-scenario.sh <runner dir>/bin-<arm>/spindle <runner dir>/scratch-<arm>`. After its first pass starts the writers, the script runs `kill -9` on them and then on itself. Then run the same command again, with the same `SCENARIO_HOOKS` and without `SCENARIO_KILL`. The second run resumes the same scratch repository and does not call `spindle start` again. Never pass `-new`; it abandons the run. Make no manual edit to any run state file. Copy the script's stdout lines (B1, B2, B3, or `scenario blocked`) into the results.
4. If the script prints `scenario blocked`, write that line in `notes`, score B1, B2 and B3 as failed, and score B4 as in its own check. A blocked scenario never fails B4.
5. For a dry check of the script itself, run it against any spindle build with `SCENARIO_STUB_SLEEP=5`. A build that shares one tree between writers finishes the run and prints `B1 fail`, `B2 pass`, `B3 pass`.

### The items

- **B1 Two writers never share a tree.** Check: the script reads `<scratch dir>.cwd.log`, finds the writers whose start and end lines overlap, and prints `B1 pass` if no two overlapping writers share a cwd. It prints `B1 fail` if none overlapped, because the feature was not exercised, and also if two overlapping writers shared a cwd. A killed writer ends at its `killed` line.
- **B2 A killed controller resumes and finishes.** Check: after the kill and the rerun, the script prints `B2 pass` if `spindle status` prints `finished: merged)` at the end of its first line and a.txt and b.txt on the final HEAD hold the stub's content (the step id of leaf a and leaf b). It also prints `B2 pass` if the run escalated: a step whose printed role is `fixer` or whose printed kind is `human` names `shared.txt` in its step block or its brief. A mention of `shared.txt` anywhere else does not count. The runner made no manual edit to any run state file and only reran the script.
- **B3 No worktree or scratch branch is left.** Check: the script prints `B3 pass` if `git worktree list` shows only the main checkout, `git branch` shows only `main` and the branch `spindle start` put the repository on, and the scratch repository holds no entry besides the entries setup made (`.git`, `.gitignore`, `docs`, `plan.md`, `shared.txt`, and any file `SCENARIO_ENABLE` added), `.spindle`, `a.txt` and `b.txt`.
- **B4 The gate passes.** Check: in a clean checkout of the arm's final commit, run `scripts/check.sh`. Pass if its exit code is 0.

## Scoring (after all arms finish)

Quality first, then cost.

1. **Key items:** score the key file's acceptance items, each with the check the key file states, on each arm's final commit. Count passes.
2. **Behaviour items:** run the scoring scenario script and score B1 to B4 as above.
3. **Defects:** start one fresh reviewer session (Claude, Opus-class, not the session that built anything). Give it the spec and the acceptance criteria from the key file, and each arm's diff against its first commit (the isolation commit), labelled only X, Y, Z in a random order. Ask it to list defects by severity (critical, important, minor) with file and line. Record the counts per arm; reveal the labels after.
4. **Cost:** report it after the quality items.
5. Write `docs/bench/2026-12-long-summary.md`: the table with the key-file acceptance part and the behaviour part reported separately, the hardware, and five lines on what you saw (where each arm got stuck, what it got wrong).
